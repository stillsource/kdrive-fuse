# Contributing

Thanks for helping improve kdrive-fuse. It is a self-contained Go application
with two binaries (`cmd/kdrive-fuse`, `cmd/kdrive`); the kDrive REST client is an
**internal** adapter, not a public importable library.

## Dev workflow

```bash
git clone https://github.com/stillsource/kdrive-fuse
cd kdrive-fuse
cp .env.example .env          # fill in KDRIVE_API_TOKEN / KDRIVE_DRIVE_ID / KDRIVE_MOUNT
set -a; source .env; set +a   # load it (`.env` is gitignored)

make build                    # ./bin/kdrive-fuse and ./bin/kdrive
make test                     # unit + integration
make test-race                # with the race detector
make test-coverage            # HTML report + total %
make test-e2e                 # both binaries against a fake kDrive API (needs FUSE)
make test-e2e-live            # same against the real API, see below
make lint                     # golangci-lint
```

`make test-e2e-live` works in a fresh `run-*` folder under `KDRIVE_E2E_FOLDER_ID` and purges it at the end. It needs `KDRIVE_API_TOKEN`, `KDRIVE_DRIVE_ID` and `KDRIVE_E2E_FOLDER_ID` in the environment. Use a dedicated test folder: the token gives access to the whole drive. CI runs it nightly (`.github/workflows/e2e-live.yml`), never on pull requests. Its secrets live in the `live` environment, which only `main` can use.

A FUSE userspace helper is required to run or mount: `fuse3` on Linux, macFUSE on
macOS.

## Architecture

Clean architecture, layered under `pkg/`; dependencies point inward
(`presentation` / `infrastructure` → `usecase` → `service` → `domain`, and
`domain` imports nothing internal):

- `pkg/domain` — entities, typed sentinel errors (`scality/go-errors`), and input
  validation. Imports nothing internal.
- `pkg/service` — the ports (interfaces) the use cases depend on, plus
  `servicefakes` for tests.
- `pkg/usecase` — one type per operation, wired over the ports (never over the
  concrete client).
- `pkg/infrastructure` — adapters: `kdriveapi` (internal HTTP client for the
  kDrive REST API v2), `listingcache`, `contentcache`, `manifest`, `remoteindex`,
  `syncer`, and `di` (the composition root).
- `pkg/presentation` — `fuse` (kernel-driven nodes/handles) and `cli` (the
  `kdrive` subcommand dispatcher + `sync`).
- `pkg/appconfig` — shared `KDRIVE_*` env loader used by both binaries.
- `cmd/kdrive-fuse`, `cmd/kdrive` — thin entry points.

See [`DESIGN.md`](./DESIGN.md) for the full package map and the data flows, and
[`CLAUDE.md`](./CLAUDE.md) for the hard-won kDrive API quirks.

## Conventions

- New code ships with Ginkgo v2 + Gomega specs. A white-box test of a small pure
  helper may stay in plain `testing` (as in `kdriveapi/internal/hash`). The
  coverage gate is **≥ 90 % on `./pkg/...`** (the logic layers; `cmd` is
  composition glue), enforced by CI.
- Use cases depend on `pkg/service` ports, never on `kdriveapi` directly — keep
  the concrete client out of consumer-facing signatures so flows stay mockable.
- Typed errors via `pkg/domain` sentinels; never format an error with a URL that
  carries a token (the API tests assert tokens never leak).
- Validate names and ids at the boundary (`pkg/domain/validate.go`) before any
  HTTP call.

## Manual live test

To try a change against the real API without touching your own mount, run a
second daemon on its own mount point and cache. The cache holds a lock on its
directory, so it can't share the cache of a running daemon.

```bash
make build
mkdir -p /tmp/kd/mnt /tmp/kd/cache
KDRIVE_MOUNT=/tmp/kd/mnt KDRIVE_DISK_CACHE_DIR=/tmp/kd/cache ./bin/kdrive-fuse &
# ... test, then delete what you created and purge it: ./bin/kdrive trash purge <id> --yes
fusermount3 -u /tmp/kd/mnt   # the daemon exits once unmounted
```

Stop it by unmounting. A `pkill` on the binary name also kills the daemon that
serves your real mount.

## Commit messages

Conventional Commits: `feat:`, `fix:`, `docs:`, `chore:`, `refactor:`, `test:`,
`ci:`, `perf:`. The release changelog is grouped from these prefixes. Write commit
messages, docs, and PR descriptions in **English**, and do **not** add a
`Co-Authored-By` trailer.

## Pull requests

1. `make test-race` and `make test-e2e` green
2. `make lint` green (0 issues)
3. Coverage stays ≥ 90 % on `./pkg/...`
4. Update `ROADMAP.md` (and `README.md` / `DESIGN.md` / `CLAUDE.md`) when scope or
   behavior changes
