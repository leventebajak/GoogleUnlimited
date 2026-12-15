#!/usr/bin/env bash
# =====================================================================
# Regression Test Suite: fast startup scan + parallel upload pool (Unix)
#   - last_write_ticks is stored in the Windows (.NET UTC ticks) format
#   - unchanged files (path + size + timestamp) are skipped without hashing
#   - missing timestamps are backfilled after one hash, in one transaction
#   - dedup rules: path match, size change, name+size+hash dual-boot match
#   - permanently failed files are skipped until they change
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
echo "--- 3. Batched startup scan ---"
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
echo "--- 4. Second scan (safety sweep) ---"
: > "$REQ_LOG"
run_media_scan sweep "$ROOT"
assert_equal "Recorded files (A, B, E, F) are not hashed again; only D and G are" "$SCAN_HASHED" "2"
assert_equal "Still-missing files are requested again" "$SCAN_NEW" "5"

echo ""
echo "--- 4b. Permanent failures ---"
save_permanent_failure "$H" 160 "$(get_file_ticks "$H")" "UNSUPPORTED: test"
: > "$REQ_LOG"
run_media_scan sweep "$ROOT"
assert_equal "Unchanged file in failed_uploads is not requested" "$(grep -c "h_brand_new" "$REQ_LOG")" "0"
assert_equal "...and is counted as skipped after a permanent failure" "$SCAN_FAILED" "1"
assert_true "is_permanently_failed matches the unchanged file" is_permanently_failed "$H"
make_file "$H" 170 H
: > "$REQ_LOG"
run_media_scan sweep "$ROOT"
assert_equal "Once the file changes it is requested again" "$(grep -c "h_brand_new" "$REQ_LOG")" "1"
if is_permanently_failed "$H"; then r=0; else r=1; fi
assert_equal "is_permanently_failed is false after the change" "$r" "1"

echo ""
echo "--- 5. Empty history (first run) ---"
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
