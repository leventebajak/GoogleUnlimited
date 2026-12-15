#!/usr/bin/env bash
# =====================================================================
# End-to-end test: runs the real watcher in a throwaway installation with the fake
# gotohp (tests/fake_gotohp.sh: lists an account, reads each file twice like the real
# CLI and prints its JSON summary). Checks the startup scan and uploads, the live state
# shown by `status`, live pickup of a new file and `stop` (including a running upload
# and an orphaned one). Nothing is sent to Google Photos.
# Linux: uses inotifywait, or a polling stand-in when inotify-tools is not installed.
# =====================================================================
set -uo pipefail

REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ROOT="$(mktemp -d -t gu_e2e_XXXXXX)"
INSTALL="$ROOT/install"
MEDIA="$ROOT/media"
WATCHER=""
cleanup_test() {
    [ -n "$WATCHER" ] && kill -9 "$WATCHER" 2>/dev/null
    pkill -9 -f "$INSTALL/" 2>/dev/null
    pkill -9 -f "$ROOT/bin/inotifywait" 2>/dev/null
    rm -rf "$ROOT" 2>/dev/null || true
}
trap cleanup_test EXIT

if [ "$(uname -s)" = "Darwin" ]; then
    echo "  [SKIP] end-to-end test runs on Linux only (needs inotify)"
    exit 0
fi

PASSED=0
FAILED=0
assert_true() {
    local name="$1"
    shift
    if "$@"; then
        echo -e "  \033[0;32m[PASS]\033[0m $name"
        PASSED=$((PASSED + 1))
    else
        echo -e "  \033[0;31m[FAIL]\033[0m $name"
        FAILED=$((FAILED + 1))
    fi
}
contains() { grep -q -- "$2" <<< "$1"; }

mkdir -p "$INSTALL" "$MEDIA/sub" "$ROOT/bin"
cp "$REPO_DIR/google-unlimited.sh" "$INSTALL/"
cp "$REPO_DIR/tests/fake_gotohp.sh" "$INSTALL/gotohp-cli"
chmod 700 "$INSTALL/gotohp-cli" "$INSTALL/google-unlimited.sh"
printf '# test\n%s\n' "$MEDIA" > "$INSTALL/watch_dirs.txt"
export FAKE_SEND_SLEEP=0.03 FAKE_PAUSE=0.3 GU_STARTUP_DELAY=0
for i in 1 2 3 4 5 6 7 8; do
    d="$MEDIA"; [ $((i % 2)) -eq 0 ] && d="$MEDIA/sub"
    head -c 600000 /dev/urandom | base64 > "$d/IMG_$i.jpg"
    touch -d '10 minutes ago' "$d/IMG_$i.jpg"
done

if ! command -v inotifywait >/dev/null 2>&1; then
    # Polling stand-in: prints new files under the watched folders, like --format '%w%f'
    cat > "$ROOT/bin/inotifywait" <<'EOF'
#!/usr/bin/env bash
dirs=()
for a in "$@"; do [ -d "$a" ] && dirs+=("$a"); done
seen="$(find "${dirs[@]}" -type f | sort)"
while sleep 0.5; do
    now="$(find "${dirs[@]}" -type f | sort)"
    comm -13 <(printf '%s\n' "$seen") <(printf '%s\n' "$now")
    seen="$now"
done
EOF
    chmod 700 "$ROOT/bin/inotifywait"
    export PATH="$ROOT/bin:$PATH"
fi

gu() { bash "$INSTALL/google-unlimited.sh" "$@" 2>&1; }
state_field() {
    [ -r "$INSTALL/watcher_state.json" ] || return 0
    (
        # shellcheck source=../google-unlimited.sh
        source "$INSTALL/google-unlimited.sh"
        json_flatten < "$INSTALL/watcher_state.json"
    ) | awk -F '\037' -v k="$1" '$1 == k { print substr($0, length($1) + 2); exit }'
}

echo "=========================================================="
echo "  TEST SUITE: End-to-end watcher run (Bash/Linux)"
echo "=========================================================="

echo ""
echo "Test Set 1: Startup sync through the real watcher"
bash "$INSTALL/google-unlimited.sh" watch --jobs 3 > "$ROOT/watcher.log" 2>&1 < /dev/null &
WATCHER=$!
saw_live=0
status_during=""
for _ in $(seq 1 180); do
    sleep 0.5
    if [ "$saw_live" -eq 0 ] && [ -n "$(state_field uploads.0.name)" ]; then
        status_during="$(gu status)"
        if contains "$status_during" "Upload progress" && contains "$status_during" "    -> "; then
            saw_live=1
        fi
    fi
    [ "$(state_field phase)" = "watching" ] && break
done
assert_true "Watcher reached the watching phase" [ "$(state_field phase)" = "watching" ]
assert_true "status showed live upload progress while uploading" [ "$saw_live" -eq 1 ]
assert_true "State file reports all 8 files uploaded" [ "$(state_field backlog.uploaded)" = "8" ]
assert_true "Scan count reported in the state file" [ "$(state_field scan.checked)" = "8" ]
status_idle="$(gu status)"
assert_true "status shows RUNNING and the watching phase" contains "$status_idle" "RUNNING.*"
assert_true "status says it is watching for new files" contains "$status_idle" "watching for new files"
assert_true "status shows 8 uploads in the database" contains "$status_idle" "Total Uploaded Files : .*8"
assert_true "Startup summary printed" grep -q "Startup sync complete: 8 uploaded" "$ROOT/watcher.log"
assert_true "Plain progress lines only (stdout is not a terminal)" bash -c '! grep -q $'"'"'\033\\[1A'"'"' "$1"' _ "$ROOT/watcher.log"

echo ""
echo "Test Set 2: Live pickup of a new file"
head -c 300000 /dev/urandom | base64 > "$MEDIA/IMG_new.jpg"
picked=0
for _ in $(seq 1 60); do
    sleep 0.5
    if contains "$(gu status)" "Total Uploaded Files : .*9"; then picked=1; break; fi
done
assert_true "New file was uploaded by the live watcher" [ "$picked" -eq 1 ]

echo ""
echo "Test Set 3: Stop"
head -c 300000 /dev/urandom | base64 > "$MEDIA/hangme.jpg"
for _ in $(seq 1 60); do
    sleep 0.5
    [ "$(state_field uploads.0.name)" = "hangme.jpg" ] && break
done
assert_true "A long upload is running" [ "$(state_field uploads.0.name)" = "hangme.jpg" ]
# An upload left behind by an earlier, killed watcher
"$INSTALL/gotohp-cli" upload --no-tui "$MEDIA/hangme.jpg" > /dev/null 2>&1 &
orphan=$!
sleep 0.5
stop_out="$(gu stop)"
sleep 1
assert_true "Watcher process stopped" bash -c '! kill -0 "$1" 2>/dev/null' _ "$WATCHER"
assert_true "Its running gotohp upload was stopped" bash -c '! pgrep -f "[g]otohp-cli upload --no-tui .*hangme" >/dev/null' _
assert_true "The orphaned gotohp upload was stopped" bash -c '! kill -0 "$1" 2>/dev/null' _ "$orphan"
assert_true "stop reported the orphaned upload" contains "$stop_out" "Stopped running gotohp upload PID $orphan"
assert_true "State file says stopped" [ "$(state_field phase)" = "stopped" ]
assert_true "status reports STOPPED afterwards" contains "$(gu status)" "STOPPED"
WATCHER=""

echo "=========================================================="
echo "  RESULTS: $PASSED Passed, $FAILED Failed"
echo "=========================================================="
if [ "$FAILED" -gt 0 ]; then
    echo "--- watcher log (tail) ---"
    tail -n 40 "$ROOT/watcher.log"
fi
[ "$FAILED" -eq 0 ]
