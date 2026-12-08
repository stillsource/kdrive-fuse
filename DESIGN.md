# Design

How kdrive-fuse is built: layers, package map and data flows. The kDrive API quirks and the build commands live in [`CLAUDE.md`](./CLAUDE.md).

## Architecture

Clean architecture, layered under `pkg/`. Dependencies point inward: `presentation` and `infrastructure` depend on `usecase` + `service` + `domain`; `usecase` depends on `service` + `domain`; `domain` depends on nothing internal.

```
pkg/domain/                     canonical, dependency-free core: imports nothing internal
├── doc.go                      package-level godoc
├── file.go                     FileInfo, FileType (entity types)
├── share.go                    ShareInfo
├── errors.go                   sentinels (ErrNotFound, ErrAuth, ErrConflict, ErrValidation, ErrRateLimit, ErrServer)
│                               + HTTPError, built on scality/go-errors
└── validate.go                 ValidateName / ValidateFolderID / ValidateFileID (reject / NUL ctrl . .. 255-byte cap)
pkg/service/                    the ports: the interfaces the use cases depend on (the "what", not the "how")
├── file.go                     FileReader / FileWriter / FileManager
├── cache.go                    ContentCache (disk-backed file content)
├── sharer.go                   Sharer (public link: create, revoke)
├── upload_input.go             UploadInput (the write request DTO)
└── servicefakes/               in-memory fakes for FileReader/FileWriter/FileManager/Sharer (stub/results/calls)
pkg/usecase/                    application logic: one type per operation, wired over service ports
├── list_dir.go                 ListDir (cache-through directory listing)
├── read_file.go                ReadFile (content-cache read)
├── seed_content.go             SeedContent (lazy pull of remote content for edits)
├── stream_file.go              StreamFile (ranged stream of a big file, no disk cache)
├── commit_write.go             CommitWrite (upload + parent-cache invalidate)
├── delete_entry.go             DeleteEntry, rename_entry.go RenameEntry, make_dir.go MakeDir
└── share_file.go               ShareFile, RevokeShare (the `kdrive share` CLI subcommand)
pkg/appconfig/                  shared KDRIVE_* env loader used by both binaries
└── appconfig.go                Config + Load; Config.DI(logger) produces a di.Config
pkg/infrastructure/             the adapters: concrete implementations of the service ports
├── kdriveapi/                  internal HTTP adapter for the kDrive REST API v2 (NOT a public library)
│   ├── client.go               Client + New(token, driveID, opts ...Option)
│   ├── options.go              WithBaseURL / WithUploadBaseURL / WithLogger / WithRetries / WithHTTPClient / WithUploadTimeout
│   │                           JSON calls use a 60s http client; downloads and uploads use clients with no total timeout (it would also bound the body): 60s / 2m to get the response headers, and a download or upload body that stalls 60s fails; default 5 retries, a per-request timeout included for GET and upload session chunks only (a replayed POST may have been applied; the API accepts a chunk twice)
│   ├── response.go             request / retry / decode plumbing
│   ├── ports.go                the service interfaces the client satisfies
│   ├── files.go                *FilesService (List, Stat, DownloadStream, Upload, Mkdir, Delete, Rename, Move, SetModifiedAt)
│   ├── trash.go                *FilesService trash methods (ListTrash, RestoreTrash, PurgeTrash, EmptyTrash)
│   ├── shares.go               *SharesService (Publish, Revoke)
│   ├── errors.go               HTTP-status → domain-sentinel mapping
│   └── internal/hash/xxh3.go   xxh3-64 + "xxh3:" prefix for upload hashing
├── listingcache/memory.go      DirCache: TTL cache for directory listings; NewDirCache(ttl)
├── contentcache/disk.go        DiskCache: LRU disk cache keyed by (fileID, last_modified_at);
│                               NewDiskCache(dir, maxBytes, files service.FileReader, obs cacheObserver)
│                               obs (optional, nil = off) gets CacheHit/CacheMiss/SetCacheBytes events
├── desktopnotify/progress.go  Progress: upload progress in a notify-send notification (KDRIVE_UPLOAD_NOTIFY),
│                               wired through di.Config.UploadProgress; counts the bytes the server accepted
│                               (UploadInput.Progress)
├── metrics/metrics.go          Registry: stdlib zero-dep Prometheus text-exposition collector
│                               (mutex-guarded counters + cache-bytes gauge) + Handler(); New().
│                               *metrics.Registry satisfies the small metricsSink / cacheObserver
│                               interfaces the kdriveapi client and contentcache define themselves,
│                               so neither imports this package. Enabled via KDRIVE_METRICS_ADDR.
├── manifest/                   sync baseline store
│   ├── manifest.go             Manifest (map[rel]Entry): size, local mtime, remote ID, remote mtime
│   ├── store.go                Load / Save (TSV serialization)
│   └── path.go                 PathFor(localRoot, remoteRoot) → $XDG_STATE_HOME/kdrive/<sha256>.tsv
├── remoteindex/                recursive parallel remote folder snapshot
│   ├── index.go                Build(ctx, Lister, rootID) → map[rel]Entry (id, size, mtime)
│   └── resolver.go             Resolver: Resolve(ctx, relDir) resolves or creates a path to its folder ID
└── di/                         composition root: builds + memoizes the object graph from one Config
    ├── container.go            Config + Container + NewContainer
    ├── client.go               lazy kdriveapi.New (applies base-URL / logger options)
    ├── content_cache.go        lazy contentcache.NewDiskCache
    └── fuse.go                 KDriveFS() + RootNode(): delegates use-case wiring to fuse.NewKDriveFS
pkg/syncer/                     sync engine (push/pull orchestration)
├── plan.go                     PlanPush / Bootstrap: classifies local vs manifest into upload/overwrite/delete
├── plan_pull.go                PlanPull: classifies remote index vs manifest into download/delete-local
├── push.go                     Push(ctx, PushOptions, ...): walk → bootstrap → plan → guard → execute → save
├── pull.go                     Pull(ctx, PullOptions, ...): index → load manifest → plan → guard → execute → save
├── run.go                      RunPush: concurrent executor driver (worker pool, Result)
├── run_pull.go                 RunPull: concurrent pull executor driver
├── executor.go                 PushExecutor: upload/overwrite/delete per item
├── guard.go                    GuardDeletes / GuardPullDeletes: refuse > 20% deletion without --force
├── walk.go                     WalkLocal: recursive local tree walk → []LocalFile; buildIndex skips the same folders remotely
└── verify.go                   Verify: post-sync presence + size comparison via a fresh remote index
pkg/presentation/fuse/          FUSE presentation layer: kernel-driven node/handle state machines
├── doc.go                      package-level godoc
├── fs.go                       KDriveFS (holds the use cases + uid/gid) + NewKDriveFS (FUSE composition root)
│                               + NewRootDirNode constructor
├── dir.go                      DirNode: Lookup / Readdir / Getattr / Create / Mkdir / Unlink / Rmdir / Rename
├── file.go                     FileNode + readHandle (disk-cached) + writeHandle (tempfile + commit-on-close)
│                               FileNode also implements fs.NodeGetxattrer + fs.NodeListxattrer, exposing
│                               user.kdrive.{id,created_at,mime_type} as read-only extended attributes.
├── errno.go                    toErrno: maps the domain sentinels to errnos (ENOENT, EEXIST, EACCES...), EIO otherwise
├── stream.go                   streamHandle: files ≥ 64 MiB read from a ranged HTTP stream, no disk cache
└── xattr.go                    Pure helpers: kdriveXattrs / getXattrValue / listXattrNames
pkg/presentation/cli/           CLI presentation layer: subcommand dispatcher + sync + share commands
├── root.go                     Run(args, version, stdout, stderr): dispatches --help/--version/sync/share
├── sync.go                     runSync: flag parsing + PushOptions/PullOptions → syncer.Push / syncer.Pull
├── share.go                    runShare: resolve REMOTE_PATH read-only via remoteindex.Lister, publish via usecase.ShareFile, print ShareURL
└── trash.go                    runTrash: browse and manage kDrive trash (list/restore/purge/empty); trashBackend seam; trasher interface
cmd/kdrive-fuse/                FUSE daemon entry point
├── main.go                     --version + signal handling; loads appconfig + config.LoadFUSE → di.NewContainer → fs.Mount
└── config/env.go               daemon-only config: FUSE{Mount, UploadNotify} loaded from KDRIVE_MOUNT, KDRIVE_UPLOAD_NOTIFY
cmd/kdrive/                     CLI binary entry point
└── main.go                     os.Args[1:] → cli.Run
```

### Design choices

- **Clean architecture / ports & adapters**: `pkg/usecase` types depend only on the `pkg/service` interfaces (ports), never on `kdriveapi` directly. `pkg/infrastructure/kdriveapi` is one adapter that satisfies those ports; swapping the backend means writing a new adapter, not touching use cases.
- **Composition roots**: `pkg/infrastructure/di` is the application composition root: `NewContainer(Config)` builds and memoizes the whole graph (API client → content cache → FUSE filesystem → root node) with lazy getters. It delegates the use-case wiring to `fuse.NewKDriveFS`, which is the FUSE composition root that constructs the listing cache and every use case over the client + content cache. `main.go` just fills a `di.Config` and asks for `RootNode()`.
- **Shared config**: `pkg/appconfig` provides a single `Load()` function that both `cmd/kdrive-fuse` and `cmd/kdrive` use to read the shared `KDRIVE_*` env vars. `Load()` first auto-loads an env file (`$XDG_CONFIG_HOME/kdrive-fuse/env`, the systemd unit's file, or the path in `KDRIVE_ENV_FILE`; never a working-directory `.env`, which a planted file could use to redirect the token) via a tiny stdlib parser (`dotenv.go`, systemd `EnvironmentFile` style: `KEY=VALUE`, `#` comments, optional `export`/quotes, values literal so no inline-comment stripping), then composes `envconfig.MultiLookuper(OsLookuper(), MapLookuper(fileVars))` so **real env vars always win over the file**. A missing default file is fine; a missing explicit `KDRIVE_ENV_FILE` is an error. `Load` then refuses an empty token and a base URL that is not https (plain http only to a loopback host). The daemon additionally loads `cmd/kdrive-fuse/config.LoadFUSE()` for `KDRIVE_MOUNT` and `KDRIVE_UPLOAD_NOTIFY`, which the CLI does not need.
- **Services pattern** (inspired by `google/go-github`) inside the API adapter: `client.Files.List(ctx, id)`, `client.Shares.Publish(ctx, id)`.
- **Functional options** (inspired by `slack-go`): `kdriveapi.New(token, driveID, WithBaseURL(...), WithLogger(...), ...)`.
- **Typed errors with `scality/go-errors`** in `pkg/domain`: sentinels + automatic stack traces + structured properties. Callers check with `errors.Is(err, domain.ErrNotFound)`.
- **Strict input validation** in `pkg/domain` before any HTTP call (reject `/`, NUL, control bytes, `.`/`..`, 255-byte cap).

The DI container builds the graph once at boot, so every flow below runs through the use cases the FUSE nodes hold (`KDriveFS.ListDir`, `.ReadFile`, `.SeedContent`, `.CommitWrite`, `.DeleteEntry`, `.RenameEntry`, `.MakeDir`), which in turn call the `pkg/service` ports satisfied by the `kdriveapi` / `listingcache` / `contentcache` adapters.

### kdrive CLI / sync / share

`cmd/kdrive` is a command-line companion to the FUSE daemon. `pkg/presentation/cli.Run` dispatches subcommands: `sync`, `share`, `trash` and `search`.

**`kdrive share REMOTE_PATH`** resolves a path under the drive root to a file ID (read-only listing via `remoteindex.Lister`: never creates directories), calls `usecase.NewShareFile(sharer).Execute(ctx, fileID)` which wraps `service.Sharer.Publish`, and prints `domain.ShareInfo.ShareURL` to stdout. The backend seam (`shareBackend` package var) mirrors the `syncBackend` pattern so tests can inject fakes. Intermediate segments must be directories; the final segment must be a non-directory file. With `--revoke`, it calls `usecase.RevokeShare` instead (`Sharer.Revoke`, a `DELETE` on the link; no link counts as done) and prints nothing.

**`kdrive trash`** manages the kDrive trash via four subcommands: `list` (pages all trashed items, prints id/name/size), `restore <FILE_ID>` (POST /trash/{id}/restore), `purge <FILE_ID> --yes` (DELETE /trash/{id}, permanent), `empty --yes` (DELETE /trash, permanent). Destructive operations (`purge`, `empty`) require `--yes` or exit 1 with an irreversibility warning. The `trashBackend` package-var seam and `trasher` interface (in `trash.go`) follow the same pattern as `shareBackend`/`syncBackend`. Backed by four new methods on `*kdriveapi.FilesService`: `ListTrash`, `RestoreTrash`, `PurgeTrash`, `EmptyTrash` (in `pkg/infrastructure/kdriveapi/trash.go`).

**`kdrive search [--path SUBDIR] TERM...`** is a **client-side filename filter**, not a server search: a file matches when its path (folders + name) contains every whitespace-separated term, case-insensitively. It lists the tree (`remoteindex.Build` from the configured root, or from the `--path` subtree resolved read-only via `remoteindex.ResolveDir`: `--path` results stay full, drive-root-relative) and filters locally, prints one line per match sorted by path (`\t{id}\t{path}\t({size} bytes)\n`), "no matches" on zero results, empty query exits 2 with usage. The walk concurrency is `KDRIVE_WALK_PARALLELISM` (default 8); `--path` scopes the walk to a subtree (much faster on a large drive). The `searchBackend` package-var seam (in `search.go`) returns `filesearch.New(client.Files, app.RootFolderID)` as a `service.Searcher`. Backed by `pkg/infrastructure/filesearch`; port `pkg/service/searcher.go` (`Searcher` → `[]service.SearchHit{Path,ID,Size}`); use case `pkg/usecase/search_files.go`. **Why not the API's `/files/search`:** verified live that v2 ignores `q` (returns the whole drive, and trips the API's 10000-element pagination cap) and v3 is an opaque relevance ranking with indexing lag: neither is a reliable filename filter. Trade-off: a search walks the whole drive.

**`kdrive sync [flags] [LOCAL] [REMOTE]`** mirrors a local directory tree and a kDrive folder (push by default; `--pull` for the reverse). It does not require a FUSE mount.

**Data flow: push:**

1. `WalkLocal(localRoot)` → `[]LocalFile` (relative path, size, mtime)
2. `manifest.Load(manifestPath)` → baseline `Manifest` (or empty on first run)
3. If manifest is empty (and not `--assume-new`) or `--refresh`: `remoteindex.Build` walks the remote tree concurrently (bounded to 8 parallel `List` calls) → `map[rel]Entry`; `Bootstrap` seeds the manifest so existing remote files are not re-uploaded
4. `PlanPush` classifies each local file vs the manifest: absent → `OpUpload`, size/mtime changed → `OpOverwrite` (uses the manifest's stored remote ID, no listing needed), manifest entry with no local file → `OpDelete`
5. `GuardDeletes` rejects > 20% deletions of the baseline without `--force`
6. `RunPush` executes the plan with a worker pool (`--jobs`, default 8): uploads via `*FilesService`, directory resolution via `remoteindex.Resolver` (resolve-or-create, cached, serialized); updates the manifest on each success
7. `manifest.Save(manifestPath)` persists the updated baseline

**Manifest location:** `$XDG_STATE_HOME/kdrive/<sha256(absLocal+"\n"+remote)>.tsv` (falls back to `~/.local/state/kdrive/`). One TSV file per (local root, remote root) pair; lives outside the synced tree. A sync holds a `flock` on `<manifest>.lock` for its whole run, so a second sync of the same pair fails at once instead of overwriting the first one's entries.

**Change detection rationale:** the kDrive API exposes no content hash for already-uploaded files, so size + mtime is the change signal. A file present on both sides at the same size is treated as correct (uploads are hash-verified by kDrive on ingest). Use `--verify` for an explicit post-sync check.

**Pull direction:** `PlanPull` classifies the remote index vs the manifest: new remote file → `PullDownload`, remote file gone → `PullDeleteLocal`. A download or a local delete that would lose a locally-modified file (differs from baseline) is skipped with a warning unless `--force`. A skipped local delete also untracks the file, so the next push uploads it as new. Before planning, an untracked local file with the size of its remote twin is adopted into the manifest (`adoptSameSize`), so a pull into an existing tree does not skip it on every run. Each adoption is printed (`adopted (same size)`, or `would adopt` in dry-run), except on a first run, which adopts every same-size file.

### Data flow: read

1. `ls` / `lookup` → `DirNode.list()` → `ListDir` use case → `DirCache` hit OR `FileReader.List(ctx, folderID)` → cache set
2. `cat file` → `FileNode.Open(readonly)` returns `readHandle`
3. First `Read` → `ReadFile` use case → `ContentCache.Open(fileID, last_modified_at, size)`:
   - Cache hit: bump atime, return `*os.File`
   - Cache miss: evict LRU if over budget, download full body to `~/.cache/kdrive-fuse/{id}_{mtime}`, return handle
4. Subsequent `Read(off)` → `ReadAt` on the cached file
5. A file of 64 MiB or more gets a `streamHandle` instead (`stream.go`): no disk cache, one HTTP stream from the read offset (`StreamFile` use case), kept open across sequential reads. The last 2 MiB stay in memory, because kernel read-ahead can arrive out of order. A read outside that window reopens the stream at its offset; a broken stream is reopened once.

Cache invalidation is implicit: a remote mtime change produces a different cache key. Old entries are orphaned and reclaimed by the LRU sweeper.

### Data flow: write

1. `cp src ~/kDrive-vfs/dst` (new file) → `DirNode.Create` returns a `writeHandle` with `existingFileID=0`
2. `echo > existing` → `FileNode.Open(O_WRONLY)` returns a `writeHandle` (`existingFileID=f.info.ID`) over an **empty** working tempfile: no eager seed
3. Kernel sends `Setattr(size=N)` for truncate. It may arrive before or after `Open`; either way it's recorded (the `FileNode.wh` back-reference, or a zero `f.info.Size` seen at `Open`) and keeps the rewrite from bringing back a stale tail: size 0 **suppresses the seed**, size N>0 seeds on the first write and then keeps only the first N bytes
4. `Write(data, off)` → on the **first** write of a non-truncating edit, the `SeedContent` use case pulls the remote content into the working file (`DownloadStream`, lazy seed); then `WriteAt`
5. **Commit** (the `CommitWrite` use case: `FileWriter.Upload` → patch `FileNode.info` → invalidate parent dir cache in `DirCache`) happens once the content is final: on a `Flush` that follows a `Write` (so `close()` surfaces upload errors), or on `Release` as a safety net (writes after the last flush). A handle never written is not uploaded, so `touch new` and `: > existing` do not persist. A `Flush` before any write is a no-op. A write after a commit marks the handle dirty again, and the next commit edits the file by its id (no `name (1)` duplicate)
6. `Release` → commit if still pending, then close + remove the working file

Each commit uploads the whole working file: in one request up to 16 MiB, through a chunked upload session above. Transient failures (429 / 5xx / transport errors) are retried with exponential backoff: the body is an `io.ReadSeeker` rewound before each attempt. A non-transient 4xx (e.g. hash mismatch) fails fast without retry. Because the commit waits for a write (or `Release`), it is immune to the kernel sending FLUSH before the WRITEs on a truncating rewrite.

### Data flow: delete

`rm` / `rmdir` → `DirNode.Unlink` / `Rmdir` → `removeChild` looks up the ID from the cached listing → `DeleteEntry` use case → `FileManager.Delete` (soft-delete, returns `cancel_id` and stays recoverable from kDrive trash) → cache invalidate.

## UploadInput.Conflict: new-file conflict mode

`service.UploadInput.Conflict` selects the `conflict=` query param / start-body field sent on **new** uploads (ignored when `ExistingFileID > 0` / edit mode):

- `""` (zero value) → `conflict=error` (fail on duplicate name; default for sync)
- `"version"` → keep the existing file as a prior version
- `"rename"` → append ` (1)` to the name (used by FUSE new-file creates)

The sanitization is in `kdriveapi.conflictMode(c string)` (in `files.go`); unrecognized values fall back to `"error"`. Both the single-shot path (`files.go`) and the chunked session start (`upload_session.go`) use `conflictMode(in.Conflict)`.

**FUSE vs sync defaults:**
- `pkg/presentation/fuse/file.go` `commitLocked`: sets `Conflict: "rename"` when `existingFileID == 0` (new file) so `cp` of a duplicate name yields `foo (1).txt` instead of an error.
- `pkg/syncer/executor.go`: leaves `Conflict` empty → defaults to `"error"` → `ErrConflict` triggers the existing reconciliation logic (find child by name → overwrite by id).

## POSIX attributes

kDrive has no POSIX ownership. Every node stamps the mounting user's uid/gid (`KDriveFS.Uid`/`Gid`, defaulted from `os.Getuid()`/`os.Getgid()` in `NewKDriveFS`, applied via `applyOwner` in Getattr/Setattr/Lookup/Mkdir/Create). Without it nodes default to root (uid 0); the mounting user then has no write on the parent directory, so `rm` reports "write-protected" and Nautilus refuses to delete/trash (it derives "can delete" from parent-dir write access). The mount sets no `default_permissions`, so the kernel doesn't enforce these bits: they exist so user-space tools and file managers behave.

## Inode numbering

kDrive file/folder IDs are used directly as FUSE inode numbers (`uint64(f.ID)`). Stable across restarts. The kernel can keep an inode for weeks, so `Lookup` refreshes the metadata of the `FileNode` it still holds (unless a write is in progress); otherwise reads would serve the old content.

Exception: `Create` uses a temporary inode (top bit set, plus a counter, so it never matches a kDrive id or another new file) until the first `Flush` completes. A `touch` on that file before its upload is sent with the upload; with no write yet, it only records the time locally. The `FileNode.info` is patched with the real ID via the upload callback, so subsequent `Open(O_WRONLY)` enters edit mode correctly.
