# GoogleUnlimited in Go: design

Status: **approved and implemented** (see "Implementation notes" at the end for where the code differs from this plan). One Go program replaces `WatchAndUpload.ps1` + `GoogleUnlimited.bat` (Windows) and `google-unlimited.sh` (Linux/macOS), with the same behaviour and the same files on disk.

## 1. How gotohp is used: as a vendored library

**Checked:**
- gotohp's LICENSE is **MIT** (the README calls it GPL-3.0, which is wrong). MIT allows copying the code into this repo, as long as its copyright notice ships with it.
- Since v0.11.1, gotohp's upload code is a public package, `core` (in v0.11.0 it was `backend`). It isn't under `internal/`.
- But gotohp's `go.mod` says `module app`, so `go get github.com/xob0t/gotohp/core` cannot work.
- I diffed v0.11.1 `core` against the v0.11.0 `backend` built into the `gotohp-cli` we pin today. The network code is **identical**: api.go, httpclient.go, googleauth.go, tokenbinding.go, upload.go, sha1calc.go, scotty_token.go, create_media_items.go and album.go. The only change is in configmanager.go: it now also looks for `gotohp.config` in the working directory.

**Plan:**
- Copy `core/` and `generated/` from gotohp tag v0.11.1 (commit `1ca29b1`) into `third_party/gotohp/`.
- Keep its LICENSE and a `VENDORED.md` that records the upstream commit.
- The only edit is rewriting the import path `app/generated`.
- `scripts/vendor-gotohp.sh <tag>` re-does the copy and shows the diff, so a gotohp update is a reviewed, one-command change.
- **No fingerprint spoofing is added.** The request headers stay exactly as gotohp's own; a CI test fails if the vendored files differ from upstream apart from that import line.

**What this gives us:**
- **Progress from inside the upload.** `core.UploadFile(ctx, api, path, opts, worker, reporter)` reports the stages: hashing, then checking, then uploading with `BytesUploaded/BytesTotal`, then finalizing. It also says "Already in library". The read-counter guessing (`/proc/<pid>/io`, the .NET IO counters) and the macOS estimate all go away.
- **One signed-in client per upload worker, reused for every file.** Batching existed to pay the start-up and sign-in cost once per 20 files. That cost is now paid once per worker, so the batching code isn't needed. Throughput for small-file backlogs should be equal or better. I will measure it with the fake uploader, and confirm it against real Google only with your OK.
- **No external binaries.** The `gotohp-cli*` binaries and `gotohp-x64.exe` aren't needed any more. Neither are PSSQLite, sqlite3, inotify-tools, fswatch or curl.
- **`creds add` works the same on every OS.** It is a hidden token prompt calling `core.ConfigManager.AddGoogleAccount`, so the Windows GUI step is gone.
- **Same file.** `gotohp.config` is read and written by gotohp's own config code, so existing accounts keep working.

Fallback if you'd rather not vendor: keep running `gotohp-cli` as a subprocess and keep today's read-counter progress model. The program has an `Uploader` interface either way, which is also how the tests swap in a fake.

## 2. Package layout

```
cmd/googleunlimited/     main: command dispatch, interactive menu
internal/app/            install dir, paths, config (watch_dirs.txt, gotohp.config prefs)
internal/db/             gphotos.db: schema/migrations, uploads, retry, failed, logs
internal/media/          extension rules, eligibility, symlink/junction/cloud-reparse checks, ticks
internal/scan/           parallel startup scan + safety sweep, streaming results
internal/watch/          live watching: fsnotify (Windows/Linux), dir-mtime poller (macOS + fallback)
internal/pool/           upload queue, readiness, workers, retry/failed policy, delete_from_host
internal/uploader/       Uploader interface; gotohp implementation; fake for tests
internal/ui/             live panel (ANSI), plain output, summary, watcher_state.json
internal/service/        start on login: startup_windows.go, systemd_linux.go, launchd_darwin.go
internal/instance/       single-instance lock + stop request
internal/update/         self-update from GitHub releases with SHA256SUMS
third_party/gotohp/      vendored core + generated (MIT)
```

**Dependencies:**
- `modernc.org/sqlite` (pure Go, so no cgo and cross-compiling is trivial; gotohp uses it too)
- `github.com/fsnotify/fsnotify`
- `golang.org/x/sys`
- `golang.org/x/term`
- `github.com/go-ole/go-ole`, Windows only, to create the `.lnk`
- gotohp's own dependencies: protobuf, tink-go and koanf

There is no CLI framework (stdlib `flag`) and no TUI framework.

## 3. Install directory and files (unchanged)

- The install directory is the folder that holds the executable (portable, as today); `--home DIR` overrides it.
- These files stay where and how they are today: `gphotos.db`, `gotohp.config`, `watch_dirs.txt` and `watcher_state.json`.
- Users replace the scripts by dropping the binary into the same folder.
- On Unix, config, DB, WAL/SHM and state files are `0600`. On Windows they get an owner-only ACL, matching `Protect-FileAcl`.

## 4. Database layer (`gphotos.db`, compatible both ways)

**Schema and SQLite settings:**
- The schema and `ALTER TABLE` migrations match the scripts exactly: `uploads` (+ `file_name`, `file_size`, `content_hash`, `last_write_ticks`), `retry_queue`, `logs`, `failed_uploads`, with the same indexes.
- `journal_mode=WAL` and `synchronous=NORMAL`, with a busy timeout of 15 s.
- Writes go through one connection, so the program never fights itself for the lock.
- Old scripts can still open a DB the Go version wrote, and the other way round. The test suite opens DB fixtures created by the real scripts.

**Formats:**
- `content_hash` is lowercase SHA-256 hex, the same in both scripts.
- `last_write_ticks` is `mtime.UnixNano()/100 + 621355968000000000`. That is 100 ns resolution, which matches NTFS and the bash conversion.
- Timestamps are written as `datetime('now','localtime')`.

**Dedup, ported 1:1 from `Test-IsDuplicateUpload`:**
1. **Path match.** If the size differs, re-upload. If the ticks are equal, skip without hashing. Otherwise hash and compare `content_hash`; equal content stores the new ticks.
2. **Dual-boot match:** name + size match an existing row and its SHA-256 matches. A row with no hash yet counts as a match and gets the hash filled in. The file is recorded as `DUAL_BOOT_SYNC`.
3. An in-memory LRU over these rows keeps re-checks cheap, like today.

**`failed_uploads`** is skipped until the file's size or ticks change. `logs` older than 30 days are purged at start-up.

## 5. Behaviour

**Watched folders:**
- Read from `watch_dirs.txt`, with comments, `%VAR%`, `$VAR`, `${VAR}` and `~` expanded. Unknown variables are left as they are, and nothing is executed.
- Paths given on the command line are added.
- With no file, the OS defaults apply, the same lists as today.

**Eligibility:**
- The 39 extensions, case-insensitive. `.svg` and `.ico` are excluded, and so are `.tmp`, `.crdownload`, `.part`, `.db` and `.config`. Files must be at least 10 KB.
- `Modules/` is skipped.
- **Links:** symlinks, junctions and mount points are skipped (`os.Lstat` plus, on Windows, the reparse tag). Cloud placeholders are allowed: OneDrive/iCloud reparse tags that aren't name-surrogates.
- **`.jfif`** is uploaded from a temporary `.jpg` copy.

**Startup scan:**
- One walker per root, and a worker pool for stat and dedup checks (threads = CPU cores, 2–8).
- New files stream into the upload queue, so uploads start during the scan.

**Safety sweep:**
- Every 15 minutes.
- Also straight away when the watcher overflows (fsnotify `ErrEventOverflow`) or loses a directory.

**Live watching:**
- **Windows and Linux:** fsnotify. New subfolders are added as they appear, and a new folder is scanned immediately, because files can land in it before the watch is in place.
- **macOS:** a directory-mtime poller (every 3 s, only changed folders are re-listed). fsnotify on macOS uses kqueue, which needs one open file per photo. A real FSEvents backend needs cgo and a Mac to test on. The poller is pure Go and testable on every OS, and it is also the fallback when inotify's watch limit is hit.

**Upload pool:**
- 3 workers by default (`--jobs 1..8`).
- **Readiness:** a file still being written (size or mtime changed in the last 2 s, or, on Windows, it can't be opened exclusively) is re-checked every 2 s for up to 90 s without blocking other files, then goes to `retry_queue`.
- **Failures:** the retry queue is retried every 30 s. After 3 failures, or a permanent gotohp error, the file goes to `failed_uploads`.
- **Shutdown:** stopping cancels the upload `context`, which ends in-flight uploads cleanly.

**`delete_from_host`:**
- Read from `gotohp.config` preferences.
- We pass `DeleteFromHost=false` to gotohp and delete the file ourselves, and only if its size and mtime are unchanged since the upload started (today's rule).

**Album (`--album NAME`):**
- Uses gotohp's `AlbumManager.AddToAlbum`.
- The album is created once per run and its key is reused, instead of once per gotohp process.

**Live panel:** shown when stdout is a terminal. It has a backlog line (files, size, time left, waiting), one bar per upload (checking, then bytes and speed, then finishing), and scan progress. It is redrawn in place with ANSI codes; VT mode is enabled on Windows consoles.

**Plain output:** used when stdout isn't a terminal. A progress line every 15 s.

**Startup summary:** "N uploaded (size), M already in your library, K failed, S skipped".

**`watcher_state.json`:** written atomically every 2 s with the same fields as today (`pid`, `phase`, `scan`, `backlog`, `uploads`, `retry_queue`, `parallel_slots`). `status` reads it and warns when it is older than 30 s.

**Logs:** the `logs` table as today. Log lines never include tokens, credential strings or config contents, and a unit test enforces this.

## 6. Commands

The binary is `googleunlimited` (`googleunlimited.exe`). Run with no arguments in a terminal, or double-clicked, it opens the menu.

```
googleunlimited                       menu
googleunlimited run [dirs...]         foreground watcher  (--jobs N, --album NAME, --force-resync)
googleunlimited start                 start in background (detached, no window), refuses if running
googleunlimited stop                  stop the watcher of this install (in-flight uploads end with it)
googleunlimited status | logs [-n N]
googleunlimited dirs list|add DIR|remove DIR|reset
googleunlimited creds list|add [-]|set EMAIL|remove EMAIL
googleunlimited resync                same as run --force-resync
googleunlimited enable | disable      start on login
googleunlimited update [--check]
googleunlimited version | help
```

**Single instance:**
- An OS file lock on `.watcher.lock` in the install dir: `LockFileEx` on Windows, `flock` on Unix. A crashed watcher releases it automatically.
- `.watcher.pid` is kept for `stop`.
- **Migration guard:**
  - On Windows the program also takes the old named mutex `Local\GoogleUnlimited_Watcher_<cleanBase>`, so the PowerShell watcher and the Go watcher can never run on the same folder at once.
  - On Unix, if the old `.watcher.pid` points to a running bash watcher, it refuses to start and says to run the old `stop` first.

**`stop`:**
- **Windows:** it writes a stop request (a named event); the watcher exits within about 1 s. If it is still running after 10 s, `stop` falls back to `TerminateProcess`.
- **Unix:** SIGTERM, then SIGKILL after 10 s.

## 7. Start on login

| OS | Mechanism | Runs |
|---|---|---|
| Windows | `%APPDATA%\...\Startup\GoogleUnlimited.lnk` (same name as today, so `enable` replaces the old shortcut) | `googleunlimited.exe start` (detaches with `CREATE_NO_WINDOW`; the shortcut opens minimised, like today's `-WindowStyle Hidden`) |
| Linux | `~/.config/systemd/user/google-unlimited.service` (same name), `Restart=on-failure`, optional `loginctl enable-linger` | `googleunlimited run` |
| macOS | `~/Library/LaunchAgents/com.googleunlimited.watcher.plist` (same label), `KeepAlive` on crash, `launchctl bootstrap gui/$UID` | `googleunlimited run` |

`enable` checks that an account exists first, as today. `disable` removes the entry and stops the service.

## 8. Build, release and update

**CI** (`.github/workflows/go.yml`):
- `go vet`, `staticcheck` and `go test -race ./...` on ubuntu-, windows- and macos-latest.
- The vendored-gotohp check.
- The old script suites keep running until the scripts are removed.

**Release** (`release.yml`, on a `v*` tag):
- `CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X version=… -X updateRepo=${{ github.repository }}"` for windows/amd64, linux/amd64, linux/arm64, darwin/amd64 and darwin/arm64.
- Archives (`.zip` for Windows, `.tar.gz` for the others) that include README, LICENSE notices and the gotohp MIT notice.
- `SHA256SUMS`, attached to a GitHub release. Releases go to whichever repo runs the workflow (your fork for now).

**`update`:**
- Talks to `api.github.com` and the release asset host only, for the repo baked in at build time.
- Picks the asset for this OS/arch and downloads it with `SHA256SUMS`, then verifies the hash before touching anything.
- Unpacks to `*.new` and swaps it in. On Windows: rename the running exe to `.old`, move the new one in, and delete `.old` on the next start. It rolls back on error.
- Restarts the watcher if one was running, and asks for confirmation in a terminal.
- Binaries built from source (version `dev`) refuse and say `git pull && go build`.
- Limit: a checksum from the same release protects against corruption, not against a compromised GitHub account. Signing (for example minisign with a key embedded in the binary) is a possible follow-up.

## 9. Tests

**Go unit tests:**
- ticks conversion
- dedup: every branch of section 4
- DB compatibility: DB fixtures produced by the real `.ps1` and `.sh` (committed, no personal data); the Go version reads them, writes, and the scripts' SQL still works
- eligibility and link rules (Windows junctions in a Windows-only test)
- `watch_dirs.txt` expansion
- scanner streaming
- pool: concurrency limit, readiness timeouts, retry → failed, "already in library", delete_from_host unchanged/changed
- state-file format
- updater: an httptest server with good and bad checksums

**End-to-end test:** builds the binary with a **fake uploader** (selected through a hidden env var that exists only in test builds via a `testfake` build tag), runs `run`, drops files into a watched folder, and checks the DB, `status`, `stop` and the summary.

**No real uploads.** Nothing in CI or in my local runs talks to Google. A real smoke test happens only if you say so, on files you choose.

## 10. Migration

1. The Go program lands next to the scripts. The scripts stay, and their CI stays green.
2. The README gets a "Go version" section: download, drop into the same folder, `googleunlimited disable` on the old one, and `enable` again (or `enable` simply replaces the shortcut or unit, which have the same names).
3. Once parity is confirmed (CI on all three OSes, plus your own run on Windows), I propose a separate PR that removes the scripts, the bundled gotohp binaries and `Modules/PSSQLite`, and rewrites the README around the binary.

## Decisions for you

1. **Vendor gotohp `core` as a library** (recommended), or keep the `gotohp-cli` subprocess?
2. **Drop batching** in favour of one reused signed-in client per worker?
3. **macOS live watching:** a pure-Go directory poller (recommended), or FSEvents through cgo, which is built on a macOS runner and is also untestable here?
4. **Binary/command name** `googleunlimited`, with `run`/`start`/`stop`…?

## Implementation notes

Approved with all four recommended choices: gotohp as a vendored library, no batching, the macOS directory poller, and the `googleunlimited` name and commands. Where the code differs from the plan above:

- **Live watching starts before the startup scan**, so files added during a long first sync are not missed. The scripts only started watching after phase 1.
- **New `albums` table** in `gphotos.db`. It keeps the key of the album made for `--album NAME`, so the album is created once. The scripts created a new same-named album on every gotohp run. The scripts ignore the table.
- **Format pre-check:** files that gotohp's format filter rejects (`.raw`, `.srw`, `.flv`, `.vob`) fail permanently straight away. Before, gotohp silently dropped them and the scripts retried them 3 times.
- **Error text is redacted** (`internal/redact`): credential fields, bearer tokens and upload IDs are removed, and the text is capped at 300 characters before it is logged.
- **Windows readiness check:** the scripts' last fallback (opening with shared read/write) accepted nearly any file. The Go version waits while another program holds the file open for writing, if the file changed in the last minute (the Unix `lsof` rule).
- **10 KB minimum:** the README promised it, but neither script enforced it. The Go version doesn't either, and the README line is fixed.
- **Live photo pairing** (gotohp's `UploadManager`) isn't used. Files are uploaded one by one, as the scripts did.
- **Linux DB fixture:** while the scripts still existed, CI generated it with the real bash script and checked that Go reads its timestamps identically. The Windows fixture, written by the real PowerShell watcher, is committed and still tested.
- **Scripts removed:** once the Go program passed CI on all three OSes, the scripts, the bundled gotohp binaries, PSSQLite and the script tests were removed. The Go program still refuses to run next to a script watcher left running from an older install (PowerShell mutex, `.watcher.pid`).
