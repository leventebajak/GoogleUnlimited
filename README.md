# GoogleUnlimited

> Automated, cross-platform media synchronization utility for Google Photos.  
> One small program for Windows, macOS and Linux that watches your folders and backs up photos and videos to Google Photos using Google Pixel device emulation powered by [`xob0t/gotohp`](https://github.com/xob0t/gotohp), without virtual machines, Android emulators, Windows Subsystem for Android (WSA), or WSL.

---

## Table of Contents

- [Overview](#overview)
- [Features](#features)
- [Install](#install)
- [Sign in to Google Photos](#sign-in-to-google-photos)
- [Commands](#commands)
- [Folders and Supported Media](#folders-and-supported-media)
- [How Uploads Work](#how-uploads-work)
- [Running in the Background](#running-in-the-background)
- [Upgrading from the Script Version](#upgrading-from-the-script-version)
- [Data Storage, Privacy, and Security](#data-storage-privacy-and-security)
- [Troubleshooting](#troubleshooting)
- [Building from Source](#building-from-source)
- [Limitations and Disclaimer](#limitations-and-disclaimer)
- [Credits and License](#credits-and-license)

---

## Overview

**GoogleUnlimited** watches folders on your computer and uploads new photos and videos to your Google Photos library. It is one program, `googleunlimited` (`googleunlimited.exe` on Windows), that works the same way on every system and needs nothing else installed: no PowerShell modules, `sqlite3`, `inotify-tools`, `fswatch`, `curl` or separate upload tool.

The upload code of [`gotohp`](https://github.com/xob0t/gotohp) (MIT licensed) is built in, unchanged. It talks to Google's mobile upload endpoints as a Google Pixel device, so media backed up this way is processed according to Google Photos' Pixel backup rules. GoogleUnlimited adds no further device or network fingerprint changes of its own.

---

## Features

- **Live folder watching** on every OS: one recursive watch per folder on Windows, inotify on Linux, and on macOS a check of folder timestamps every 3 seconds that re-lists only the folders that changed. Folders added or moved into a watched folder are picked up with everything inside.
- **Fast startup scan** on several threads; uploads start while it is still running. Files whose path, size and timestamp match the upload history are not even read, so after the first run a startup scan only reads folder listings.
- **Safety sweep** every 15 minutes, and sooner if the folder watcher reports it missed events, to catch camera imports and files added while the watcher was stopped.
- **Parallel uploads** (3 by default, up to 16), each worker reusing one signed-in connection.
- **Deduplication** in a local SQLite database (`gphotos.db`): by path, and by name + size + SHA-256 so a dual-boot machine or a shared external drive does not upload the same file twice. Photos Google already has are recognised and only recorded.
- **Waits for files that are still being written** (browser downloads, screen recordings, video exports) without holding up other uploads.
- **Retry queue**: failed uploads are retried every 30 seconds, up to 3 attempts; after that, or if Google refuses the file, it is listed in `status` and skipped until the file changes.
- **Live progress panel** with each running upload, its speed and the time left; `status` shows the same while the watcher runs in the background.
- **Optional album**: `--album NAME` also adds every upload to one album.
- **Optional deletion** of local files after a verified upload (`--delete`).
- **Start on login** via the Windows Startup folder, a systemd user service or a launchd agent.
- **Safe self-update** from GitHub releases, checked against the release's SHA-256 checksums.
- **Owner-only permissions** on credentials, database and state files; tokens are entered with hidden input and removed from any logged error text.

---

## Install

1. Download the archive for your system from the project's **Releases** page, together with `SHA256SUMS`:

   | System | Archive |
   | :--- | :--- |
   | Windows 10/11 (64-bit) | `googleunlimited_windows_amd64.zip` |
   | Linux x86_64 | `googleunlimited_linux_amd64.tar.gz` |
   | Linux ARM64 (Raspberry Pi 4/5, ...) | `googleunlimited_linux_arm64.tar.gz` |
   | macOS Apple Silicon | `googleunlimited_darwin_arm64.tar.gz` |
   | macOS Intel | `googleunlimited_darwin_amd64.tar.gz` |

2. Check the download:
   ```bash
   sha256sum -c SHA256SUMS --ignore-missing        # Linux
   shasum -a 256 -c SHA256SUMS --ignore-missing    # macOS
   ```
   ```powershell
   Get-FileHash googleunlimited_windows_amd64.zip -Algorithm SHA256   # compare with SHA256SUMS
   ```
3. Unpack it into a folder of its own. That folder holds your settings, accounts and upload history, so keep it.
   - **macOS:** the binary is not signed; allow it once with `xattr -d com.apple.quarantine googleunlimited`.
   - **Windows:** SmartScreen may warn about an unknown publisher; choose **More info → Run anyway**.
4. [Sign in](#sign-in-to-google-photos) once, then start it:
   - Double-click it (Windows) or run `./googleunlimited` for the menu.
   - `googleunlimited run` watches in the current window; `googleunlimited start` runs in the background.
   - `googleunlimited enable` starts it whenever you log in.

---

## Sign in to Google Photos

GoogleUnlimited signs in through Google's Embedded Setup page, the one an Android phone uses, with a cookie you copy from your browser.

1. Open [https://accounts.google.com/embedded/setup/v2/android](https://accounts.google.com/embedded/setup/v2/android) and sign in.
2. Click **I agree**. The page keeps loading forever: **this is normal**, the sign-in cookie has already been issued.
3. Open the browser's developer tools (**F12**, or **Option + Command + I** on a Mac) and find the cookie named **`oauth_token`**:
   - **Chrome, Edge, Brave, Opera:** **Application** → **Storage** → **Cookies** → `https://accounts.google.com`
   - **Firefox:** **Storage** → **Cookies** → `https://accounts.google.com`
   - **Safari:** **Storage** → **Cookies** → `accounts.google.com`
4. Copy its whole value and run:
   ```bash
   googleunlimited creds add
   ```
   Paste the token at the hidden prompt. To read it from standard input instead: `echo "<oauth_token>" | googleunlimited creds add -`

### Several accounts

```bash
googleunlimited creds list                    # the active account is marked with *
googleunlimited creds set user@gmail.com      # switch the account uploads go to
googleunlimited creds remove user@gmail.com
```
`run --account EMAIL` uses (and selects) another account for one run. Running `creds` with no arguments in a terminal opens an account menu.

---

## Commands

Running `googleunlimited` without a command, or double-clicking it, opens a menu. The header shows the current state, and the first and seventh choices switch with it (Start/Stop, auto-start on/off):

```text
==========================================================
  Google Unlimited  v1.0.0
  Watcher     stopped
  Account     name@gmail.com
  Folders     3 watched
  Auto-start  off
==========================================================
  [1] Start in the background
  [2] Run in this window
  [3] Backup status
  [4] Activity log
  [5] Watched folders
  [6] Google accounts
  [7] Turn auto-start on
  [8] More: re-scan, preferences
  [0] Exit
==========================================================
```

Move the highlight with the **arrow keys** (or `k`/`j`), choose with **Enter**, and leave with **Esc** (exit on the main menu, back in **More**). The **number keys** still jump straight to a choice. The same keys work in **More**. When the program is not run from an interactive terminal it prints the numbered list and reads a typed number instead.

**More** holds the saved preferences and the rare actions:

| Choice | What it does |
| :--- | :--- |
| Set date from file name | Use the date in names like `IMG_20240131_...` instead of the file's modified time (`set_date_from_filename`). |
| Delete after upload | Remove local files once Google has them (`delete_from_host`; asks before turning on). |
| Parallel uploads | How many files upload at once, 1–16 (`upload_threads`, default 3). |
| Re-scan and upload everything again | Same as `resync`; asks first. |

The preferences are stored under `preferences` in `gotohp.config`. A running watcher picks up a change when it next starts; the menu offers to restart it.

| Command | What it does |
| :--- | :--- |
| `run [dirs...]` | Watch in this window, with the live progress panel. Stop with Ctrl+C. |
| `start [options]` | Run the watcher in the background, without a window. Takes the same options as `run`. |
| `stop` | Stop the background watcher; uploads in progress end with it. |
| `status` | Totals, what the watcher is doing right now (scan progress, each upload with speed, time left), failed files and the retry queue. Warns if the watcher has not updated its state for 30 seconds. |
| `logs [-n N]` | The last N activity log entries (default 30). |
| `dirs` | Folder manager; or `dirs list`, `dirs add DIR`, `dirs remove DIR\|N`, `dirs reset`. |
| `creds` | Accounts; or `creds list`, `creds add [-]`, `creds set EMAIL`, `creds remove EMAIL`. |
| `resync [dirs...]` | Upload everything again, even files already recorded (Google still skips photos it already has). |
| `enable` / `disable` | Start on login on or off (see [Running in the Background](#running-in-the-background)). |
| `update [--check] [--yes]` | Install the latest release from GitHub after checking its SHA-256; a running watcher is stopped and restarted. Settings and history are kept. |
| `version`, `help` | |

Options of `run` and `start`:

| Option | Meaning |
| :--- | :--- |
| `--upload-threads N` | Parallel uploads, 1–16 (default: the saved **Parallel uploads** setting, 3 unless changed). |
| `--album NAME`, `-a NAME` | Also add every upload to this album. It is created once and reused on later runs. |
| `--account EMAIL` | Upload to this account (and make it the active one). |
| `--delete`, `-d` | Delete each file from this computer after its upload is verified (see below). |
| `--force-resync` | Upload every file again, even if recorded. |
| `--scan-threads N` | Folder scanning threads (default: CPU cores, 2–8). |

`--home DIR` before the command uses another install folder.

**Deleting files after upload** (`--delete`, or **More > Delete after upload** / `delete_from_host: true` under `preferences` in `gotohp.config` to make it permanent, including for the start-on-login watcher): each file is deleted from this computer once Google has it (uploaded, or already in your library) and it is recorded in `gphotos.db`. A file that changed while it was uploading is kept and uploaded again, and failed uploads are never deleted. Deleted files do **not** go to the Recycle Bin or Trash.

---

## Folders and Supported Media

### Default folders

Without a `watch_dirs.txt`, GoogleUnlimited watches whichever of these exist:

- **Windows:** your Pictures and Downloads folders, `OneDrive\Pictures`, `OneDrive\Pictures\Camera Roll`, `Pictures\iCloud Photos\Photos`, `Google Drive\Google Photos` and `Google Photos` in your user folder.
- **macOS & Linux:** `~/Pictures`, `~/Downloads`, `~/Google Photos`, `~/OneDrive/Pictures`, `~/Pictures/iCloud Photos/Photos`. If none exists, `~/Pictures` is created and watched.

### Your own folders (`watch_dirs.txt`)

Once `watch_dirs.txt` exists in the install folder, **only** the folders in it are watched (plus any given on the command line). Edit it with `googleunlimited dirs` (a menu with quick toggles for Pictures, Downloads, OneDrive, Videos, Desktop, Documents and Music), with `dirs add` / `dirs remove`, or by hand: one folder per line, `#` starts a comment.

```text
# Standard media folders
%USERPROFILE%\Pictures
D:\Camera_Imports

# macOS / Linux
$HOME/Google Photos
${HOME}/Media
~/Pictures
/Volumes/ExternalSSD/Photos
```

`%VAR%`, `$VAR`, `${VAR}` and a leading `~` work on every OS; unknown variables are left as written and nothing is ever executed. Folders can also be given once: `googleunlimited run "D:\Photos" "E:\Videos"`. `dirs reset` goes back to the default folders.

Links and junctions inside watched folders are not followed; OneDrive and iCloud placeholders are allowed.

### Supported formats (39)

Extensions are matched case-insensitively:

- **Photos (12):** `.jpg`, `.jpeg`, `.png`, `.heic`, `.heif`, `.webp`, `.gif`, `.bmp`, `.tiff`, `.tif`, `.jfif` (uploaded as a `.jpg` copy, since Google Photos rejects the extension), `.avif`
- **Camera RAW (11):** `.dng`, `.raw`, `.cr2`, `.cr3` (Canon), `.nef` (Nikon), `.arw` (Sony), `.orf` (Olympus), `.rw2` (Panasonic), `.pef` (Pentax), `.srw` (Samsung), `.raf` (Fujifilm)
- **Videos (16):** `.mp4`, `.mov`, `.mkv`, `.avi`, `.m4v`, `.3gp`, `.3g2`, `.wmv`, `.webm`, `.mpg`, `.mpeg`, `.mts`, `.m2ts`, `.ts`, `.flv`, `.vob`

`.svg` and `.ico` are skipped (vector graphics and icons). Google Photos does not accept `.raw`, `.srw`, `.flv` and `.vob`: such files are listed as failed in `status` right away instead of being retried.

---

## How Uploads Work

- **Startup:** the live watcher starts first, then every watched folder is scanned. New files are queued as they are found, so uploads begin during the scan. The startup sync ends with a summary such as *"8 uploaded (24.0 MB), 1 already in your library"*; any skipped file has a log line with the reason.
- **Progress:** in a terminal a panel redrawn in place shows the backlog (files, size, time left, files waiting) and one row per upload slot: "checking library", the bytes sent, then "finishing"; idle slots say "waiting for a file". Its height and columns stay fixed, and log lines appear above it without hiding it. When the output is not a terminal (background, systemd, launchd, a log file) a plain progress line is printed every 15 seconds instead.
- **`status` while running:** the watcher rewrites `watcher_state.json` every 2 seconds; `status` shows the current phase, scan progress, running uploads with speed, the backlog and this run's totals.
- **Already in your library:** gotohp checks each file's hash with Google first. Photos Google already has are not sent again (only a small check request) and are recorded as backed up.
- **Files still being written** are checked again every 2 seconds for up to 90 seconds, without holding up other uploads, then go to the retry queue. A file counts as still being written while it is empty, while its size keeps changing in its first 10 seconds, or while another program holds it open for writing during its first minute.
- **Failures:** an upload that fails is retried every 30 seconds, up to 3 attempts. After that, or if Google refuses the file, it is listed under "Failed (not retried)" in `status` and skipped until its size or timestamp changes.
- **One watcher per install folder:** a second `run` or `start` for the same folder exits with *"Another instance is already running"*.

---

## Running in the Background

- **`start`** runs the watcher without a window; `stop` ends it.
- **`enable`** starts it whenever you log in (it requires a signed-in account):
  - **Windows:** a shortcut `GoogleUnlimited.lnk` in your Startup folder (`%APPDATA%\Microsoft\Windows\Start Menu\Programs\Startup`) that runs `googleunlimited start`.
  - **Linux:** a systemd user service `~/.config/systemd/user/google-unlimited.service`, restarted if it fails, with lingering enabled (`loginctl enable-linger`) so it also runs without a graphical login. Check it with `systemctl --user status google-unlimited.service`.
  - **macOS:** a launchd agent `~/Library/LaunchAgents/com.googleunlimited.watcher.plist`, restarted if it exits.
- **`disable`** removes that entry. A watcher running at that moment keeps running until `stop`.

---

## Upgrading from the Script Version

Earlier versions were a PowerShell script (`GoogleUnlimited.bat` / `WatchAndUpload.ps1`) and a bash script (`google-unlimited.sh`). `googleunlimited` uses the same files in the same folder, so nothing is uploaded again:

1. Stop the old watcher: `GoogleUnlimited.bat stop` or `./google-unlimited.sh stop`. `googleunlimited` will not start while an old watcher is still running in the same folder.
2. Put `googleunlimited` into that folder. It uses the existing `gphotos.db`, `gotohp.config` and `watch_dirs.txt`; recorded files are recognised mostly without even being read.
3. If the old version started on login, run `googleunlimited enable`. It replaces the old entry (same shortcut, service and agent names).
4. The old scripts, the bundled `gotohp` binaries and the `Modules` folder can then be deleted.

What is different from the scripts:
- Real upload progress on every OS (macOS showed an estimate before), and no batching: each worker signs in once and reuses the connection.
- Files added during a long first sync are no longer missed, because the watcher starts before the scan.
- `--album NAME` creates the album once; the scripts created a new album with the same name on every upload run.
- Formats Google Photos rejects fail at once instead of after 3 attempts.
- Updates come from GitHub releases with checksums instead of a git pull or a script download.

---

## Data Storage, Privacy, and Security

Everything lives in the install folder:

| File | Contents |
| :--- | :--- |
| `gotohp.config` | Google credentials and settings (owner-only; never share or commit it) |
| `gphotos.db` | Upload history, retry queue, failed files, albums and activity log (owner-only) |
| `watch_dirs.txt` | Your watched folders, if you changed them |
| `watcher_state.json` | What the running watcher is doing (owner-only), for `status` |
| `.watcher.lock` | Makes sure only one watcher runs per folder |

If an older version stored `gotohp.config` in your user configuration folder, it is still found there.

### Database layout (`gphotos.db`)

SQLite in WAL mode:

```sql
-- Uploaded media files
CREATE TABLE uploads (
    path         TEXT PRIMARY KEY,
    media_key    TEXT,
    uploaded_at  TEXT NOT NULL DEFAULT (datetime('now','localtime')),
    file_name    TEXT,
    file_size    INTEGER,
    content_hash TEXT,              -- SHA-256, lowercase hex
    -- Last-modified time when uploaded, in UTC ticks (100 ns since 0001-01-01).
    -- Scans skip files whose path, size and timestamp still match.
    last_write_ticks INTEGER
);

-- Files that failed 3 times or that Google refused; skipped until the file changes
CREATE TABLE failed_uploads (
    path             TEXT PRIMARY KEY,
    file_size        INTEGER,
    last_write_ticks INTEGER,
    reason           TEXT,
    failed_at        TEXT NOT NULL DEFAULT (datetime('now','localtime'))
);

-- Files waiting for another attempt
CREATE TABLE retry_queue (
    path         TEXT PRIMARY KEY,
    attempts     INTEGER NOT NULL DEFAULT 0,
    last_attempt TEXT
);

-- Album made for --album NAME
CREATE TABLE albums (
    name       TEXT PRIMARY KEY,
    album_key  TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now','localtime'))
);

-- Activity log (entries older than 30 days are removed)
CREATE TABLE logs (
    id        INTEGER PRIMARY KEY AUTOINCREMENT,
    timestamp TEXT NOT NULL DEFAULT (datetime('now','localtime')),
    level     TEXT NOT NULL,
    message   TEXT NOT NULL
);
```

Deleting `gphotos.db` resets your upload history: every file is then checked again (Google still recognises photos it already has).

### Privacy and network destinations

- GoogleUnlimited connects only to Google, for sign-in and uploads, and to GitHub, when you run `update`. There is no telemetry and no relay server.
- Credentials stay in `gotohp.config`. Tokens are entered with hidden input, and error text is cleaned of tokens before it is logged or shown.
- On macOS and Linux these files are created with mode `600`; on Windows, only your user account gets access.

---

## Troubleshooting

### "ACTION REQUIRED: No Google Account Logged In!"
No account is configured or none is active. [Sign in](#sign-in-to-google-photos) with `googleunlimited creds add`, then check that `googleunlimited creds list` marks one account with `*`.

### "Another instance is already running"
A watcher already runs for this install folder (possibly an old script watcher). `googleunlimited status` shows it; `googleunlimited stop` ends it. For an old script watcher, use the old `stop` command.

### File locked or still downloading
Nothing to do: such files wait in the queue and are uploaded once the writing program is done. If one keeps waiting for more than 90 seconds it moves to the retry queue and is tried again every 30 seconds.

### macOS: "cannot be opened" or folders not watched
Remove the quarantine flag (`xattr -d com.apple.quarantine googleunlimited`). To watch Downloads, Desktop, Documents or external drives, give your terminal (or the program) **Full Disk Access** in **System Settings → Privacy & Security**.

### Checking what happened
`googleunlimited logs -n 100` shows recent activity, including every skipped file with its reason; `googleunlimited status` lists failed files and the retry queue. Do not delete `gphotos.db` to fix minor problems: it resets your upload history.

### Antivirus warnings
Some antivirus programs flag unsigned programs that talk to Google's mobile upload endpoints as a device would. If yours does, compare the file with `SHA256SUMS` from the release page, or build it yourself from source (see below), and then allow it in your antivirus.

### Video streaming, seeking and Android TV playback
- **Symptom:** when streaming backed-up videos to an external player on Android TV (Kodi, Nova Video Player, VLC), seeking fails or a partly watched video starts from the beginning.
- **Cause:** Google Photos' original-quality download endpoints do not support HTTP `Range:` requests (206 Partial Content). The Google Photos apps can seek because they play lower-resolution transcoded streams (without secondary audio tracks, Dolby/DTS audio or subtitles).
- **Workarounds:**
  - **Rclone WebDAV with a full VFS cache:**
    ```bash
    rclone serve webdav gphotos: --vfs-cache-mode full --vfs-read-chunk-size 32M --vfs-read-chunk-size-limit 2G
    ```
    Rclone downloads the requested chunks itself and answers the player's range requests locally.
  - **[AList](https://github.com/alist-org/alist)** with Google Photos as storage and WebDAV streaming through its local proxy.
  - **Player-side caching:** in Kodi, set `<buffermode>1</buffermode>` in `advancedsettings.xml`; in Nova Video Player, enable **Cache to disk**.

---

## Building from Source

```bash
go build ./cmd/googleunlimited        # needs Go (see go.mod); no C compiler
go test ./...                          # unit tests and an end-to-end test with a fake uploader
```

The tests never contact Google: the end-to-end tests build the program with `-tags testfake`, a fake uploader that only exists in test builds. `internal/store/testdata/windows_watcher.db` was written by the former PowerShell watcher, so databases from older installs stay readable. CI (`.github/workflows/go.yml`) runs everything on Windows, Linux (also with the race detector) and macOS. Binaries built from source cannot update themselves: `update` tells you to rebuild.

Pushing a tag such as `v1.0.0` runs `.github/workflows/release.yml`, which tests, builds the five archives with `SHA256SUMS` and publishes a GitHub release.

The built-in gotohp code is in `third_party/gotohp` (see `VENDORED.md` there). `scripts/vendor-gotohp.sh <tag>` updates it; review the diff before committing. `scripts/vendor-gotohp.sh --check`, which CI runs, fails if the copy differs from upstream. The design is described in `docs/go-design.md`.

---

## Limitations and Disclaimer

- **Unofficial utility:** GoogleUnlimited is an independent open-source project and is **not affiliated with, maintained, sponsored, or endorsed by Google LLC or Alphabet Inc.**
- **Service and policy changes:** the project relies on Google Photos mobile endpoints and the device emulation implemented in `gotohp`. Google may change its APIs, sign-in, device eligibility or storage policies at any time. **No guarantee of permanent, uninterrupted service or indefinite free storage can be made.**
- **Cloud placeholders:** files that exist only in the cloud (OneDrive Files On-Demand, iCloud Optimize Storage) are uploaded only once they are downloaded to the disk.
- **Removable media:** external drives and SD cards in `watch_dirs.txt` are watched while connected and scanned again by the next sweep after they reconnect.
- **Independent backups:** keep independent, permanent backups of your important photos and media.

---

## Credits and License

- **Google Photos engine:** [`xob0t/gotohp`](https://github.com/xob0t/gotohp) by [xob0t](https://github.com/xob0t) (MIT License). The copy built into `googleunlimited` is in `third_party/gotohp` with its license.
- **SQLite:** [`modernc.org/sqlite`](https://gitlab.com/cznic/sqlite), a pure-Go SQLite.
- **Issues and contributions:** report bugs, suggest improvements or submit pull requests on GitHub:  
  👉 **[GoogleUnlimited Issue Tracker](https://github.com/shishir0x/GoogleUnlimited/issues)**
