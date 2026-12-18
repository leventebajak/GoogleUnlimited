#!/usr/bin/env bash
# =====================================================================
# Produces internal/store/testdata/linux_watcher.db: a gphotos.db written by the
# real google-unlimited.sh (with tests/fake_gotohp.sh, nothing is sent to Google).
# Same deterministic media files as tests/make_db_fixture.ps1:
#   file i (1..4) is IMG_000i.jpg, 20000+i*1000 bytes, byte k = (k*7 + i) mod 251
# Needs Linux with sqlite3 and perl. Usage: bash tests/make_db_fixture.sh [OUTPUT.db [MEDIA_DIR]]
# (default internal/store/testdata/linux_watcher.db). With MEDIA_DIR the media files are
# kept there (timestamps preserved) and the DB points at them: CI uses this to check that
# the Go version sees every file as unchanged without hashing it.
# =====================================================================
set -euo pipefail
REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ROOT="$(mktemp -d -t gu_fixture_XXXXXX)"
INSTALL="$ROOT/install"
MEDIA="$ROOT/media"
WATCHER=""
# Every command in the trap must succeed: under set -e a failing one (pkill finding
# nothing) would turn the script's exit status into 1
trap '{ [ -n "$WATCHER" ] && kill -9 "$WATCHER"; } 2>/dev/null || true; pkill -9 -f "$INSTALL/" 2>/dev/null || true; rm -rf "$ROOT"' EXIT

mkdir -p "$INSTALL" "$MEDIA" "$ROOT/bin"
cp "$REPO_DIR/google-unlimited.sh" "$INSTALL/"
cp "$REPO_DIR/tests/fake_gotohp.sh" "$INSTALL/gotohp-cli"
chmod 700 "$INSTALL/gotohp-cli" "$INSTALL/google-unlimited.sh"
printf '# fixture\n%s\n' "$MEDIA" > "$INSTALL/watch_dirs.txt"
export FAKE_SEND_SLEEP=0 FAKE_PAUSE=0 GU_STARTUP_DELAY=0
for i in 1 2 3 4; do
    perl -e '$i=shift; $n=20000+$i*1000; print map { chr(($_*7+$i)%251) } 0..$n-1' "$i" > "$MEDIA/IMG_000$i.jpg"
    touch -d '10 minutes ago' "$MEDIA/IMG_000$i.jpg"
done
if ! command -v inotifywait >/dev/null 2>&1; then
    printf '#!/usr/bin/env bash\nwhile sleep 1; do :; done\n' > "$ROOT/bin/inotifywait"
    chmod 700 "$ROOT/bin/inotifywait"
    export PATH="$ROOT/bin:$PATH"
fi

bash "$INSTALL/google-unlimited.sh" watch > "$ROOT/watcher.log" 2>&1 &
WATCHER=$!
for _ in $(seq 1 120); do
    sleep 0.5
    grep -q '"phase":"watching"' "$INSTALL/watcher_state.json" 2>/dev/null && break
done
kill -TERM "$WATCHER" 2>/dev/null || true
sleep 2

DB="$INSTALL/gphotos.db"
NEWROOT=/gu_fixture
if [ -n "${2:-}" ]; then
    mkdir -p "$2"
    cp -p "$MEDIA"/* "$2"/
    sqlite3 "$DB" "UPDATE uploads SET path = REPLACE(path, '$MEDIA', '$2');" >/dev/null
fi
sqlite3 "$DB" "PRAGMA wal_checkpoint(TRUNCATE);
UPDATE uploads SET path = REPLACE(path, '$ROOT', '$NEWROOT');
UPDATE retry_queue SET path = REPLACE(path, '$ROOT', '/gu_fixture');
UPDATE failed_uploads SET path = REPLACE(path, '$ROOT', '/gu_fixture');
UPDATE logs SET message = REPLACE(REPLACE(message, '$ROOT', '/gu_fixture'), '$HOME', '/home/user');
VACUUM;" >/dev/null
OUT="${1:-$REPO_DIR/internal/store/testdata/linux_watcher.db}"
mkdir -p "$(dirname "$OUT")"
cp "$DB" "$OUT"
sqlite3 "$OUT" "SELECT path, file_name, file_size, content_hash, last_write_ticks FROM uploads"
