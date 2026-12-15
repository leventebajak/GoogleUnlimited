#!/usr/bin/env bash
# =====================================================================
# Regression Test Suite: fast startup scan + parallel upload pool (Unix)
#   - last_write_ticks is stored in the Windows (.NET UTC ticks) format
#   - unchanged files (path + size + timestamp) are skipped without hashing
#   - missing timestamps are backfilled after one hash, in one transaction
#   - dedup rules: path match, size change, name+size+hash dual-boot match
#   - up to UPLOAD_JOBS uploads run at once; one path is never uploaded twice at once
# =====================================================================
set -uo pipefail

REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=../google-unlimited.sh
source "$REPO_DIR/google-unlimited.sh"
set +e

TEMP_DIR="$(mktemp -d -t gotohp_test_scan_XXXXXX)"
cleanup_test() {
    rm -rf "$TEMP_DIR" 2>/dev/null || true
}
trap cleanup_test EXIT

DB="$TEMP_DIR/gphotos.db"
UPLOAD_SLOT_DIR="$TEMP_DIR/slots"
init_db >/dev/null 2>&1
# Silence DB-backed logging output from the code under test
write_log() { :; }

echo "=========================================================="
echo "  TEST SUITE: Parallel Scan & Upload Pool (Bash/Unix)"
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

q() { escape_sqlite_literal "$1"; }
db_value() { sqlite3 "$DB" "$1"; }
make_file() {  # make_file PATH SIZE CHAR
    mkdir -p "$(dirname "$1")"
    head -c "$2" < /dev/zero | tr '\0' "$3" > "$1"
}
add_row() {  # add_row PATH NAME SIZE HASH TICKS  (empty HASH/TICKS -> NULL)
    local h="NULL" t="NULL"
    [ -n "$4" ] && h="'$(q "$4")'"
    [ -n "$5" ] && t="$5"
    sqlite3 "$DB" "INSERT OR REPLACE INTO uploads(path, media_key, file_name, file_size, content_hash, last_write_ticks) VALUES ('$(q "$1")', 'KEY', '$(q "$2")', $3, $h, $t);"
}
ticks_of() { db_value "SELECT IFNULL(last_write_ticks, '') FROM uploads WHERE path = '$(q "$1")';"; }

# ---------------------------------------------------------------------
echo ""
echo "--- 1. Timestamp format (shared with Windows) ---"
assert_equal "Unix epoch is 621355968000000000 ticks" "$(epoch_to_ticks 0)" "621355968000000000"
assert_equal "Sub-second precision kept to 100 ns" "$(epoch_to_ticks 1700000000.123456789)" "638355968001234567"
assert_equal "Whole seconds normalise to 7 digits" "$(normalize_epoch 5)" "5.0000000"

TS_FILE="$TEMP_DIR/ts/stamp.jpg"
make_file "$TS_FILE" 10 T
if touch -d '@1700000000.5' "$TS_FILE" 2>/dev/null; then
    assert_equal "get_file_ticks reads the file's mtime as .NET ticks" "$(get_file_ticks "$TS_FILE")" "638355968005000000"
elif touch -t 202311142213.20 "$TS_FILE" 2>/dev/null; then
    t="$(get_file_ticks "$TS_FILE")"
    assert_true "get_file_ticks returns an 18-digit tick count" [ "${#t}" -eq 18 ]
fi

save_upload "$TS_FILE" "KEY_TS" "stamp.jpg" 10
assert_equal "save_upload records last_write_ticks" "$(ticks_of "$TS_FILE")" "$(get_file_ticks "$TS_FILE")"

# ---------------------------------------------------------------------
echo ""
echo "--- 2. is_uploaded uses the timestamp before hashing ---"
FAST="$TEMP_DIR/single/fast.jpg"
make_file "$FAST" 300 F
add_row "$FAST" "fast.jpg" 300 "not-the-real-hash" "$(get_file_ticks "$FAST")"
is_uploaded "$FAST" "fast.jpg" 300; r=$?
assert_equal "Matching size+timestamp counts as uploaded without hashing" "$r" 0

BACK="$TEMP_DIR/single/backfill.jpg"
make_file "$BACK" 300 B
add_row "$BACK" "backfill.jpg" 300 "$(compute_content_hash "$BACK")" ""
is_uploaded "$BACK" "backfill.jpg" 300; r=$?
assert_equal "Missing timestamp + same hash counts as uploaded" "$r" 0
assert_equal "...and backfills last_write_ticks" "$(ticks_of "$BACK")" "$(get_file_ticks "$BACK")"

# ---------------------------------------------------------------------
echo ""
echo "--- 3. Upload pool ---"
UPLOAD_JOBS=3
POOL_LOG="$TEMP_DIR/pool.log"
: > "$POOL_LOG"
invoke_upload() {
    local active
    active="$(find "$UPLOAD_SLOT_DIR" -mindepth 1 -maxdepth 1 -type d | wc -l | tr -d ' ')"
    printf '%s %s %s\n' "$active" "$2" "$1" >> "$POOL_LOG"
    sleep 1
}
for i in 1 2 3 4 5 6 7; do
    make_file "$TEMP_DIR/pool/img$i.jpg" 50 "$i"
done
pool_start=$(date +%s)
for i in 1 2 3 4 5 6 7; do
    request_upload "$TEMP_DIR/pool/img$i.jpg"
done
# (section 4 later replaces request_upload with a recording stub; these calls use the real one)
# shellcheck disable=SC2218
request_upload "$TEMP_DIR/pool/img7.jpg"   # still running: must not start twice
# shellcheck disable=SC2218
request_upload "$TEMP_DIR/pool/notes.txt"  # not media: ignored
upload_pool_wait
pool_secs=$(( $(date +%s) - pool_start ))
max_active="$(awk 'BEGIN { m = 0 } $1 > m { m = $1 } END { print m }' "$POOL_LOG")"
assert_equal "All 7 files uploaded exactly once" "$(wc -l < "$POOL_LOG" | tr -d ' ')" "7"
assert_true "Never more than 3 uploads at once (max seen: $max_active)" [ "$max_active" -le 3 ]
assert_true "Uploads actually overlap (max seen: $max_active)" [ "$max_active" -ge 2 ]
assert_true "7 one-second uploads finish well under 7s (took ${pool_secs}s)" [ "$pool_secs" -le 5 ]
assert_equal "All slots released" "$(find "$UPLOAD_SLOT_DIR" -mindepth 1 -maxdepth 1 -type d | wc -l | tr -d ' ')" "0"

# A slot left by a killed job (dead pid) is reclaimed
mkdir -p "$UPLOAD_SLOT_DIR/1"
sh -c 'exit 0' & dead_pid=$!
wait "$dead_pid"
echo "$dead_pid" > "$UPLOAD_SLOT_DIR/1/pid"
printf '%s' "$TEMP_DIR/pool/img1.jpg" > "$UPLOAD_SLOT_DIR/1/path"
upload_slots_reclaim
assert_true "Stale slot of a dead job is reclaimed" [ ! -d "$UPLOAD_SLOT_DIR/1" ]

# ---------------------------------------------------------------------
echo ""
echo "--- 4. Batched startup scan ---"
ROOT="$TEMP_DIR/watch"
REQ_LOG="$TEMP_DIR/requests.log"
: > "$REQ_LOG"
request_upload() { printf '%s|%s\n' "$1" "${2:-}" >> "$REQ_LOG"; }

A="$ROOT/a_unchanged.jpg";     make_file "$A" 100 A
B="$ROOT/b_no_ticks.jpg";      make_file "$B" 100 B
C="$ROOT/c_size_changed.jpg";  make_file "$C" 150 C
D="$ROOT/sub/d_edited.jpg";    make_file "$D" 100 D
E="$ROOT/e_dualboot.jpg";      make_file "$E" 120 E
F="$ROOT/f_legacy.mp4";        make_file "$F" 130 F
G="$ROOT/g_name_clash.jpg";    make_file "$G" 140 G
H="$ROOT/h_brand_new.HEIC";    make_file "$H" 160 H
QUOTE="$ROOT/mom's photo.jpg"; make_file "$QUOTE" 90 Q
make_file "$ROOT/readme.txt" 10 R
make_file "$ROOT/Modules/lib.jpg" 10 M

# A: bogus hash proves the timestamp short-circuit never hashes it
add_row "$A" "a_unchanged.jpg" 100 "bogus-hash" "$(get_file_ticks "$A")"
add_row "$B" "b_no_ticks.jpg" 100 "$(compute_content_hash "$B")" ""
add_row "$C" "c_size_changed.jpg" 100 "whatever" "$(get_file_ticks "$C")"
add_row "$D" "d_edited.jpg" 100 "hash-before-edit" ""
add_row 'C:\Users\me\Pictures\e_dualboot.jpg' "e_dualboot.jpg" 120 "$(compute_content_hash "$E")" "638000000000000000"
add_row 'C:\Users\me\Videos\f_legacy.mp4' "f_legacy.mp4" 130 "" ""
add_row 'C:\Users\me\Pictures\g_name_clash.jpg' "g_name_clash.jpg" 140 "some-other-content" ""

run_media_scan startup "$ROOT" "$ROOT/sub"
assert_equal "Counts every media file once (nested root, no .txt, no Modules/)" "$SCAN_MEDIA" "9"
assert_equal "Hashes only files the timestamp can't settle (B, D, E, F, G)" "$SCAN_HASHED" "5"
assert_equal "Finds 5 files to upload" "$SCAN_NEW" "5"

expected_new="$(printf '%s\n' "$C" "$D" "$G" "$H" "$QUOTE" | sort)"
actual_new="$(cut -d'|' -f1 "$REQ_LOG" | sort)"
assert_equal "Uploads: size change, edited content, name clash, new file, quoted name" "$actual_new" "$expected_new"
assert_equal "Scan results are passed on as pre-checked" "$(cut -d'|' -f2 "$REQ_LOG" | sort -u)" "prechecked"

assert_equal "Timestamp backfilled for same-content file B" "$(ticks_of "$B")" "$(get_file_ticks "$B")"
assert_equal "Timestamp not written for edited file D" "$(ticks_of "$D")" ""
assert_equal "Dual-boot match E recorded under its local path" \
    "$(db_value "SELECT media_key || '|' || last_write_ticks FROM uploads WHERE path = '$(q "$E")';")" \
    "DUAL_BOOT_SYNC|$(get_file_ticks "$E")"
assert_equal "Legacy dual-boot row F gets its hash backfilled" \
    "$(db_value "SELECT content_hash FROM uploads WHERE path = 'C:\Users\me\Videos\f_legacy.mp4';")" \
    "$(compute_content_hash "$F")"
assert_equal "Legacy dual-boot match F recorded under its local path" \
    "$(db_value "SELECT COUNT(*) FROM uploads WHERE path = '$(q "$F")' AND media_key = 'DUAL_BOOT_SYNC';")" "1"
assert_equal "Name clash G with different content is not recorded" \
    "$(db_value "SELECT COUNT(*) FROM uploads WHERE path = '$(q "$G")';")" "0"

echo ""
echo "--- 5. Second scan (safety sweep) ---"
: > "$REQ_LOG"
run_media_scan sweep "$ROOT"
assert_equal "Recorded files (A, B, E, F) are not hashed again; only D and G are" "$SCAN_HASHED" "2"
assert_equal "Still-missing files are requested again" "$SCAN_NEW" "5"

echo ""
echo "--- 6. Empty history (first run) ---"
rm -f "$DB" "$DB"-wal "$DB"-shm
init_db >/dev/null 2>&1
: > "$REQ_LOG"
run_media_scan startup "$ROOT"
assert_equal "Every media file is new when the history is empty" "$SCAN_NEW" "9"
assert_equal "Nothing is hashed when the history is empty" "$SCAN_HASHED" "0"

echo "=========================================================="
echo "  RESULTS: $PASSED Passed, $FAILED Failed"
echo "=========================================================="
[ "$FAILED" -eq 0 ]
