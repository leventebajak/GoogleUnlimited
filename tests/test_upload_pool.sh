#!/usr/bin/env bash
# =====================================================================
# Regression Test Suite: upload loop (Unix), driven against tests/fake_gotohp.sh
#   - real progress phases from the read counter (checking / uploading / finishing)
#   - "already in your library" when gotohp only reads a file once
#   - permanent failures (skipCode, 3 failed attempts) in failed_uploads
#   - batching of small files when a backlog is waiting; large files alone
#   - a file still being written does not hold up other uploads
#   - live panel (TTY) and its plain-line fallback, watcher_state.json and `status`
# =====================================================================
set -uo pipefail

REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=../google-unlimited.sh
source "$REPO_DIR/google-unlimited.sh"
set +e

TEMP_DIR="$(mktemp -d -t gotohp_test_pool_XXXXXX)"
FAKE_PIDS=()
cleanup_test() {
    local p
    for p in "${FAKE_PIDS[@]+"${FAKE_PIDS[@]}"}"; do kill "$p" 2>/dev/null; done
    rm -rf "$TEMP_DIR" 2>/dev/null || true
}
trap cleanup_test EXIT

DB="$TEMP_DIR/gphotos.db"
STATE_FILE="$TEMP_DIR/watcher_state.json"
PID_FILE="$TEMP_DIR/.watcher.pid"
init_db >/dev/null 2>&1
cp "$REPO_DIR/tests/fake_gotohp.sh" "$TEMP_DIR/gotohp-cli"
chmod 700 "$TEMP_DIR/gotohp-cli"
GOTOHP_CMD=("$TEMP_DIR/gotohp-cli")
export FAKE_GOTOHP_LOG="$TEMP_DIR/calls.log"
export FAKE_PAUSE=0.1 FAKE_HASH_SLEEP=0 FAKE_SEND_SLEEP=0
OUT="$TEMP_DIR/out.txt"

echo "=========================================================="
echo "  TEST SUITE: Upload loop (Bash/Unix)"
echo "  Temp Directory: $TEMP_DIR"
echo "=========================================================="

PASSED=0
FAILED=0
assert_equal() {
    local name="$1" actual="$2" expected="$3"
    if [ "$actual" = "$expected" ]; then
        echo -e "  \033[0;32m[PASS]\033[0m $name"
        PASSED=$((PASSED + 1))
    else
        echo -e "  \033[0;31m[FAIL]\033[0m $name (expected '$expected', got '$actual')"
        FAILED=$((FAILED + 1))
    fi
}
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
skip() { echo "  [SKIP] $1"; }

q() { escape_sqlite_literal "$1"; }
db_value() { sqlite3 "$DB" "$1"; }
# make_media PATH KB: text content (base64) with a modification time 10 minutes ago
make_media() {
    mkdir -p "$(dirname "$1")"
    head -c $(( $2 * 768 )) /dev/urandom | base64 > "$1"
    touch -d '10 minutes ago' "$1" 2>/dev/null || touch -A -001000 "$1" 2>/dev/null
}
reset_loop() {
    stats_reset
    Q_PATH=(); Q_PRE=(); Q_LEN=(); Q_NB=(); Q_FIRST=(); Q_PREV=(); Q_HEAD=0; Q_N=0
    : > "$FAKE_GOTOHP_LOG"
}
calls() { wc -l < "$FAKE_GOTOHP_LOG" | tr -d ' '; }
has_io=0
io_counters_available && has_io=1

# ---------------------------------------------------------------------
echo ""
echo "--- 1. Progress phases from the read counter ---"
if [ "$has_io" -eq 1 ]; then
    reset_loop
    UPLOAD_JOBS=1
    P1="$TEMP_DIR/m1/IMG_phases.jpg"
    make_media "$P1" 1536
    export FAKE_HASH_SLEEP=0.04 FAKE_SEND_SLEEP=0.04 FAKE_PAUSE=0.6
    request_upload "$P1"
    seen=" "
    max_mid_sent=0
    {
        pool_tick
        while pool_busy; do
            sleep 0.1
            pool_tick
            if [ -n "${J_PID[0]:-}" ]; then
                case "$seen" in *" ${J_PHASE[0]} "*) ;; *) seen="$seen${J_PHASE[0]} " ;; esac
                if [ "${J_PHASE[0]}" = "uploading" ] && [ "${J_SENT[0]}" -lt "${J_BYTES[0]}" ] && [ "${J_SENT[0]}" -gt "$max_mid_sent" ]; then
                    max_mid_sent="${J_SENT[0]}"
                fi
            fi
        done
    } > "$OUT" 2>&1
    export FAKE_HASH_SLEEP=0 FAKE_SEND_SLEEP=0 FAKE_PAUSE=0.1
    assert_true "Hash pass is reported as checking (phases seen:$seen)" bash -c 'case "$1" in *" checking "*) exit 0 ;; esac; exit 1' _ "$seen"
    assert_true "Second read is reported as uploading with partial bytes sent" [ "$max_mid_sent" -gt 0 ]
    assert_true "End of the second read is reported as finishing" bash -c 'case "$1" in *" finishing "*) exit 0 ;; esac; exit 1' _ "$seen"
    assert_equal "Counted as uploaded (not already in library)" "$ST_UPLOADED/$ST_ALREADY" "1/0"
    assert_equal "Media key from the per-file result is saved" \
        "$(db_value "SELECT media_key FROM uploads WHERE path = '$(q "$P1")';")" "fake-IMG_phases.jpg"
    assert_true "Log says SUCCESS" grep -q "SUCCESS | IMG_phases.jpg" "$OUT"
else
    skip "/proc/PID/io not available: progress is estimated on this platform"
fi

echo ""
echo "--- 2. Already in your library ---"
if [ "$has_io" -eq 1 ]; then
    reset_loop
    UPLOAD_JOBS=1
    K1="$TEMP_DIR/m2/known_photo.jpg"
    make_media "$K1" 1024
    export FAKE_PAUSE=0.6
    request_upload "$K1"
    pool_drain > "$OUT" 2>&1
    export FAKE_PAUSE=0.1
    assert_equal "A file read only once counts as already in library" "$ST_ALREADY/$ST_UPLOADED" "1/0"
    assert_true "Log says ALREADY IN LIBRARY" grep -q "ALREADY IN LIBRARY | known_photo.jpg" "$OUT"
    assert_equal "It is still recorded as backed up" \
        "$(db_value "SELECT COUNT(*) FROM uploads WHERE path = '$(q "$K1")';")" "1"
else
    skip "/proc/PID/io not available"
fi

# ---------------------------------------------------------------------
echo ""
echo "--- 3. Permanent failures ---"
reset_loop
UPLOAD_JOBS=2
S1="$TEMP_DIR/m3/skipme_raw.jpg"
make_media "$S1" 100
request_upload "$S1"
pool_drain > "$OUT" 2>&1
assert_equal "skipCode result goes to failed_uploads with its reason" \
    "$(db_value "SELECT reason FROM failed_uploads WHERE path = '$(q "$S1")';")" "UNSUPPORTED: unsupported file"
assert_equal "...and not to the retry queue" "$(db_value "SELECT COUNT(*) FROM retry_queue;")" "0"
assert_true "Log says SKIPPED by gotohp" grep -q "SKIPPED by gotohp: skipme_raw.jpg" "$OUT"
assert_equal "Counted as failed" "$ST_FAILED" "1"
: > "$FAKE_GOTOHP_LOG"
request_upload "$S1"
pool_drain > "$OUT" 2>&1
assert_equal "An unchanged refused file is not sent again" "$(calls)" "0"

F1="$TEMP_DIR/m3/failme.jpg"
make_media "$F1" 100
for attempt in 1 2 3; do
    request_upload "$F1"
    pool_drain > "$OUT" 2>&1
    if [ "$attempt" -eq 1 ]; then
        assert_equal "First failure is queued for retry" "$(db_value "SELECT attempts FROM retry_queue WHERE path = '$(q "$F1")';")" "1"
    fi
done
assert_equal "Third failure goes to failed_uploads" "$(db_value "SELECT reason FROM failed_uploads WHERE path = '$(q "$F1")';")" "boom"
assert_equal "...and leaves the retry queue" "$(db_value "SELECT COUNT(*) FROM retry_queue WHERE path = '$(q "$F1")';")" "0"
assert_true "Log says GAVE UP" grep -q "GAVE UP after 3 upload attempts: failme.jpg" "$OUT"

# ---------------------------------------------------------------------
echo ""
echo "--- 4. Batching ---"
reset_loop
UPLOAD_JOBS=2
BATCH_FILE_MAX_BYTES=300000
for i in 1 2 3 4 5 6 7 8 9 10; do
    make_media "$TEMP_DIR/m4/small_$i.jpg" 20
    request_upload "$TEMP_DIR/m4/small_$i.jpg"
    [ "$i" -eq 3 ] && { make_media "$TEMP_DIR/m4/big_video.mp4" 400; request_upload "$TEMP_DIR/m4/big_video.mp4"; }
done
pool_drain > "$OUT" 2>&1
BATCH_FILE_MAX_BYTES=$((50 * 1048576))
assert_equal "All 11 files recorded" "$(db_value "SELECT COUNT(*) FROM uploads WHERE path LIKE '$TEMP_DIR/m4/%';")" "11"
assert_equal "Every file sent exactly once" "$(awk '{ n += $1 } END { print n }' "$FAKE_GOTOHP_LOG")" "11"
assert_true "Small files go in batches when a backlog waits ($(calls) gotohp calls)" [ "$(calls)" -lt 11 ]
assert_equal "The large file is uploaded on its own" "$(grep "big_video.mp4" "$FAKE_GOTOHP_LOG" | cut -d' ' -f1)" "1"
assert_true "Batch results are logged per file" grep -q "SUCCESS | small_1.jpg (.*, batch)" "$OUT"

# --threads 1 is passed for batches: check with an argument-logging wrapper
reset_loop
cat > "$TEMP_DIR/argwrap" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >> "$TEMP_DIR/args.log"
exec "$TEMP_DIR/gotohp-cli" "\$@"
EOF
chmod 700 "$TEMP_DIR/argwrap"
GOTOHP_CMD=("$TEMP_DIR/argwrap")
for i in 1 2 3 4 5 6; do
    make_media "$TEMP_DIR/m4b/b_$i.jpg" 10
    request_upload "$TEMP_DIR/m4b/b_$i.jpg"
done
pool_drain > "$OUT" 2>&1
GOTOHP_CMD=("$TEMP_DIR/gotohp-cli")
assert_true "Batched calls pass --threads 1" grep -q -- "--threads 1 " "$TEMP_DIR/args.log"

# ---------------------------------------------------------------------
echo ""
echo "--- 5. A file still being written does not block others ---"
reset_loop
UPLOAD_JOBS=2
GROW="$TEMP_DIR/m5/recording.mp4"
mkdir -p "$TEMP_DIR/m5"
( exec 9>>"$GROW"; for _ in 1 2 3 4 5 6 7 8 9 10 11 12; do head -c 20000 /dev/urandom | base64 >&9; sleep 0.5; done ) &
writer=$!
FAKE_PIDS+=("$writer")
sleep 0.3
request_upload "$GROW"
for i in 1 2; do
    make_media "$TEMP_DIR/m5/ready_$i.jpg" 50
    request_upload "$TEMP_DIR/m5/ready_$i.jpg"
done
others_done_while_writing=0
{
    pool_tick
    while pool_busy; do
        sleep 0.2
        pool_tick
        if kill -0 "$writer" 2>/dev/null && [ "$(db_value "SELECT COUNT(*) FROM uploads WHERE path LIKE '$TEMP_DIR/m5/ready_%';")" = "2" ]; then
            others_done_while_writing=1
        fi
    done
} > "$OUT" 2>&1
assert_equal "Ready files finished while the recording was still being written" "$others_done_while_writing" "1"
assert_equal "The recording is uploaded once it stops changing" \
    "$(db_value "SELECT COUNT(*) FROM uploads WHERE path = '$(q "$GROW")';")" "1"
assert_equal "...with its final size" \
    "$(db_value "SELECT file_size FROM uploads WHERE path = '$(q "$GROW")';")" "$(wc -c < "$GROW" | tr -d ' ')"

# ---------------------------------------------------------------------
echo ""
echo "--- 6. Live panel ---"
reset_loop
UPLOAD_JOBS=2
export FAKE_SEND_SLEEP=0.05
for i in 1 2 3; do
    make_media "$TEMP_DIR/m6/panel_$i.jpg" 600
    request_upload "$TEMP_DIR/m6/panel_$i.jpg"
done
PANEL_MODE="tty"; PANEL_WIDTH=120; LAST_RENDER_MS=0
pool_drain > "$TEMP_DIR/tty.txt" 2>&1
PANEL_MODE="plain"; LAST_PLAIN_MS=0; LAST_RENDER_MS=0
reset_loop
for i in 1 2 3; do
    make_media "$TEMP_DIR/m6/plain_$i.jpg" 600
    request_upload "$TEMP_DIR/m6/plain_$i.jpg"
done
pool_drain > "$TEMP_DIR/plain.txt" 2>&1
PANEL_MODE=""
export FAKE_SEND_SLEEP=0
esc=$'\033'
assert_true "TTY panel redraws in place with ANSI cursor movement" grep -q "${esc}\[1A${esc}\[2K" "$TEMP_DIR/tty.txt"
assert_true "TTY panel shows the backlog line" grep -q "Uploading [0-9]* of 3 files |" "$TEMP_DIR/tty.txt"
assert_true "TTY panel shows one bar per upload" grep -q '\[[#-]\{14\}\] *[0-9]*%  panel_' "$TEMP_DIR/tty.txt"
assert_true "Plain fallback has no escape sequences" bash -c '! grep -q "$1" "$2"' _ "$esc" "$TEMP_DIR/plain.txt"
assert_true "Plain fallback prints whole progress lines" grep -q "^  Uploading [0-9]* of 3 files" "$TEMP_DIR/plain.txt"
assert_true "Plain fallback keeps the result lines" grep -q "SUCCESS | plain_1.jpg" "$TEMP_DIR/plain.txt"

# ---------------------------------------------------------------------
echo ""
echo "--- 7. watcher_state.json and status ---"
reset_loop
UPLOAD_JOBS=2
iso_now
WATCHER_STARTED_AT="$ISO_NOW"
WATCHER_PHASE="syncing"
export FAKE_SEND_SLEEP=0.1
make_media "$TEMP_DIR/m7/state_1.jpg" 1200
request_upload "$TEMP_DIR/m7/state_1.jpg"
pool_tick > /dev/null 2>&1
sleep 0.5
pool_tick > /dev/null 2>&1
write_watcher_state force
STATE_DUMP="$(json_flatten < "$STATE_FILE")"
field() { printf '%s\n' "$STATE_DUMP" | awk -F '\037' -v k="$1" '$1 == k { print substr($0, length($1) + 2); exit }'; }
assert_equal "State file has the phase" "$(field phase)" "syncing"
assert_equal "State file lists the running upload" "$(field uploads.0.name)" "state_1.jpg"
assert_equal "State file has the backlog" "$(field backlog.queued_files)" "1"
assert_equal "State file has the slot count" "$(field parallel_slots)" "2"
assert_equal "State file pid is the watcher's" "$(field pid)" "$$"
assert_true "State file is written atomically (no temp file left)" [ ! -e "$STATE_FILE.tmp" ]
perm="$(stat -c '%a' "$STATE_FILE" 2>/dev/null || stat -f '%Lp' "$STATE_FILE")"
assert_equal "State file is readable by the owner only" "$perm" "600"

bash -c "exec -a 'bash google-unlimited.sh watch' sleep 60" &
fake_watcher=$!
FAKE_PIDS+=("$fake_watcher")
sleep 0.2
echo "$fake_watcher" > "$PID_FILE"
status_out="$(do_status 2>&1)"
assert_true "status reports RUNNING" grep -q "RUNNING" <<< "$status_out"
assert_true "status shows the live phase" grep -q "Live activity        : uploading the startup backlog" <<< "$status_out"
assert_true "status shows the running upload" grep -q -- "-> state_1.jpg:" <<< "$status_out"
touch -d '1 minute ago' "$STATE_FILE" 2>/dev/null || touch -A -0100 "$STATE_FILE"
assert_true "status warns when the state file is stale" grep -q "last update [0-9]*s ago" <<< "$(do_status 2>&1)"
pool_drain > /dev/null 2>&1
export FAKE_SEND_SLEEP=0
kill "$fake_watcher" 2>/dev/null
wait "$fake_watcher" 2>/dev/null
status_out="$(do_status 2>&1)"
assert_true "status reports STOPPED without a watcher" grep -q "STOPPED" <<< "$status_out"
assert_true "status lists failed files" grep -q "skipme_raw.jpg - UNSUPPORTED: unsupported file" <<< "$status_out"
assert_true "status counts failed files" grep -q "Failed (not retried) : .*2" <<< "$status_out"
WATCHER_STARTED_AT=""

echo "=========================================================="
echo "  RESULTS: $PASSED Passed, $FAILED Failed"
echo "=========================================================="
[ "$FAILED" -eq 0 ]
