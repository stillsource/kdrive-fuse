# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working in this repository.

## What this is

A self-contained Go **application** with two binaries:

- `cmd/kdrive-fuse` — mounts an Infomaniak kDrive remote as a FUSE filesystem, backed by a disk cache.
- `cmd/kdrive` — a command-line companion for operations that don't require a mount (currently: `kdrive sync`, `kdrive share`, `kdrive trash`).

The kDrive REST API v2 client lives **inside** the application as an internal infrastructure adapter (`pkg/infrastructure/kdriveapi`). It is not a public, importable library — there is no `github.com/stillsource/kdrive-fuse/kdrive` package to depend on. The module is layered under `pkg/` following clean architecture: every other layer depends inward on `pkg/domain`.

Built from scratch because WebDAV is not reliably offered on every kDrive account (the `{driveID}.connect.kdrive.infomaniak.com` endpoint returns 403 on PROPFIND with no `DAV:` header).

## Build / run / ops

```bash
make build                                         # ./bin/kdrive-fuse and ./bin/kdrive
make test                                          # unit + integration tests
make test-race                                     # with race detector
make test-coverage                                 # HTML report + total %
make lint                                          # golangci-lint
make install                                       # install binary to ~/bin

systemctl --user restart kdrive-vfs.service        # apply a new binary
systemctl --user status kdrive-vfs.service
journalctl --user -u kdrive-vfs.service -f         # tail logs
fusermount3 -u ~/kDrive-vfs                        # manual unmount
```

Shared `KDRIVE_*` env (loaded by both binaries via `pkg/appconfig`):
Required: `KDRIVE_API_TOKEN`, `KDRIVE_DRIVE_ID`.
Optional: `KDRIVE_ROOT_FOLDER_ID` (default `1`), `KDRIVE_BASE_URL`, `KDRIVE_UPLOAD_BASE_URL`, `KDRIVE_CACHE_TTL_SECONDS` (default `30`), `KDRIVE_DISK_CACHE_DIR` (default `~/.cache/kdrive-fuse`; forced to `0700` with `0600` files, the daemon refuses to start if it can't; its `uploads/` subdir holds the working files of open writes; the ones a crash left are dropped at start), `KDRIVE_DISK_CACHE_MAX_GB` (default `2`), `KDRIVE_READONLY` (default `false`; set to `1` or `true` to reject all writes with EROFS), `KDRIVE_LOG_FORMAT` (default `text`; set to `json` for structured jq-friendly logs), `KDRIVE_METRICS_ADDR` (default empty/off; set to e.g. `:9090` to serve a Prometheus `/metrics` side-car — daemon only), `KDRIVE_WALK_PARALLELISM` (default `8`; concurrent listings when `kdrive search` walks the tree), `KDRIVE_UPLOAD_PARALLELISM` (default `4`; concurrent chunk uploads for the chunked upload-session path — files > 16 MB; runs on the stdlib default HTTP transport, whose connection pool aggregates bandwidth across the parallel chunk requests — do NOT force HTTP/1.1, it breaks the upload host connection).

Daemon-only env (loaded by `cmd/kdrive-fuse/config`):
Required: `KDRIVE_MOUNT`. Optional: `KDRIVE_UPLOAD_NOTIFY` (default `false`; shows the progress of uploads from 64 MiB in a desktop notification, see `pkg/infrastructure/desktopnotify`).

Binary config for the daemon lives in `~/.config/kdrive-fuse/env` (loaded by systemd `EnvironmentFile`).

Test coverage target: **≥ 90%** on `./pkg/...` (the logic layers; `cmd` is composition glue), enforced by CI. Tests still run on `./pkg/... ./cmd/...`.

See [`DESIGN.md`](./DESIGN.md) for the package map, the data flows (read, write, delete, sync) and the design choices. Read it before changing a flow.

## kDrive API quirks (learned the hard way)

- **Upload uses a DIFFERENT HOST**: `api.kdrive.infomaniak.com/2/drive/{driveID}/upload` (NOT `api.infomaniak.com`). The `api.infomaniak.com/files/{parentID}/file?type=txt` endpoint looks like upload but only creates empty Office documents (3-byte BOM). Source of truth: `Infomaniak/desktop-kDrive` on GitHub, `src/libsyncengine/jobs/network/kDrive_API/upload/uploadjob.cpp`.
- **Upload required query params**: `file_name` + `directory_id` + `conflict=error` + `created_at` + `last_modified_at` + `total_size` + `total_chunk_hash=xxh3:<16hex>`. The hash is xxh3-64 of the full body as 16 lowercase hex chars, prefixed with `xxh3:` (no `XXH3_` prefix — `xxhsum -H3` emits that; strip it).
- **Edit existing file**: same upload endpoint, but replace `file_name` / `directory_id` / `conflict` with `file_id=N`. File ID is preserved.
- **Chunked upload for > 16 MB**: implemented via the upload-session flow on `uploadBaseURL` — `POST /upload/session/start` → `POST /upload/session/{token}/chunk` × N → `POST /upload/session/{token}/finish`, with `DELETE /upload/session/{token}` to cancel. The `finish` response nests the file under `data.file` (not directly under `data` like the single-shot upload). Triggered when `Size > 16 MB`; smaller files stay single-shot. Chunks are uploaded in parallel (`KDRIVE_UPLOAD_PARALLELISM`, default 4) when the body is an `io.ReaderAt`; non-seekable bodies fall back to sequential. The session's `total_chunk_hash` is the hash-of-hashes (xxh3-64 of the concatenated per-chunk xxh3-64 digests — see `ChunkHasher`), assembled in chunk order regardless of parallel upload order.
- **Upload body must have an explicit `Content-Length`** — the server rejects chunked-encoded requests. Set `req.ContentLength`.
- **List pagination default is 10** — loop on `?page=N&per_page=500` until a page returns fewer than 500 entries.
- **Rename and move refuse a used name** with 409 `conflict_error`: there is no overwrite mode. `DirNode.Rename` deletes the target first to give rename(2) semantics.
- **Public links live on `/files/{id}/link`**: `GET` answers 404 while there is none, `POST ?right=public` creates one and replies `data.url`. There is no `/files/{id}/shares` route (`method_not_found`).
- **Delete is soft** — returns `{"cancel_id": "...", "valid_until": ...}`. The file is recoverable from trash until `valid_until`.
- **Truncate-on-open requires Setattr** — the kernel sends `Setattr(size=0)` before `Open` for `O_TRUNC`. Without `NodeSetattrer` the open returns ENOTSUP and userspace sees "Operation not supported".
- **Download redirects to a CDN** at `https://*.download.kdrive.infomaniakusercontent.com` — Go's `http.Client` strips `Authorization` on cross-host redirects, but the redirect URL is pre-signed so this is fine.
- **WebDAV at `{driveID}.connect.kdrive.infomaniak.com` is not really WebDAV** — PROPFIND returns 403 with no `DAV:` header. Don't bother with rclone or davfs2; use this client.

## Tests

Ginkgo v2 + Gomega. Each package has its own `*_suite_test.go` entry point.

- `pkg/infrastructure/kdriveapi/*_test.go` — `httptest.Server` + handler fixtures, white-box. See `kdrive_suite_test.go` for the shared `newTestFixture` helper and `recordingHandler` (token-leak assertions).
- `pkg/domain/*_test.go` — validation + error-mapping unit tests.
- `pkg/usecase/*_test.go` — use cases driven against the `pkg/service/servicefakes` fakes (no HTTP, no mount).
- `pkg/infrastructure/{listingcache,contentcache}/*_test.go` — unit tests for `DirCache` and the LRU `DiskCache`.
- `pkg/presentation/fuse/*_test.go` — unit tests for the pure handle helpers (writeHandle, readHandle) plus real FUSE mount integration tests that exercise `DirNode` / `FileNode` via syscalls on a temp mountpoint. See `node_test.go` `newMountFixture` — the fakes must be fully populated **before** calling `fs.Mount` (concurrent kernel goroutines make mid-test mutation race-prone).

- `e2e/*_test.go` — end-to-end: builds both binaries and runs them, through the full DI graph and HTTP client, against `e2e/fakekdrive`, an in-memory kDrive API that checks the wire contract (routes, xxh3 hashes, `Content-Length`, the `data.file` session finish reply). Daemon specs mount for real. A route the fake doesn't know fails the spec: add it to the fake when the client starts calling a new endpoint. Run with `make test-e2e`.
- `e2e/live_test.go` (build tag `live`): the same binaries against the real API, in a `run-*` folder under `KDRIVE_E2E_FOLDER_ID`, purged at the end. It catches what the fake gets wrong. Run with `make test-e2e-live`.

CI (`.github/workflows/ci.yml`) runs `go vet`, the race detector, coverage gate (≥ 90%), the e2e suite, and `golangci-lint` on every push. `.github/workflows/e2e-live.yml` runs the live suite nightly and on demand, never on pull requests.

## Known gaps

See `ROADMAP.md`. The completion program (data-safety hardening + the FUSE roadmap + bonus extras) is done. The only **deferred** item is **multi-drive mount** (YAGNI for a single drive — revisit if a second drive is added).

Prometheus metrics shipped: set `KDRIVE_METRICS_ADDR` (e.g. `:9090`) to serve a stdlib zero-dep `/metrics` side-car on the daemon (off by default). The `metrics.Registry` (`pkg/infrastructure/metrics`) is wired through `di.Config.Metrics` (nil = off); the kDrive client and disk cache report to it via small self-defined interfaces, so the CLI and all existing tests are unaffected.

`touch` now works: `Setattr` persists mtime via `FileNode.Setattr` → `SetMtime.Execute` → `FilesService.SetModifiedAt` → `POST /3/drive/{drive}/files/{id}/last-modified` (API v3 only, v2 answers `method_not_found`) with body `{"last_modified_at": <unix seconds>}`. On a `ReadOnly` mount, an mtime `Setattr` returns `EROFS`. The parent listing is invalidated on success so subsequent `ls` reflects the new time.

## Agent skills

### Issue tracker

GitHub Issues on `stillsource/kdrive-fuse`, via the `gh` CLI. See `docs/agents/issue-tracker.md`.

### Triage labels

The five default labels: `needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, `wontfix`. See `docs/agents/triage-labels.md`.

### Domain docs

Single-context: `GLOSSARY.md` and `docs/adr/` at the repo root. See `docs/agents/domain.md`.
