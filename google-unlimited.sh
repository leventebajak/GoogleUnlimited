#!/usr/bin/env bash
# =====================================================================
# GoogleUnlimited - Native Linux & macOS Unified Manager
# Auto-Sync & Real-Time Watcher with Pixel Unlimited Backup
# =====================================================================
set -u
# Security: Enforce restrictive umask so all created files/directories are accessible only by owner (SEC-03)
umask 077

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DB="$SCRIPT_DIR/gphotos.db"
PID_FILE="$SCRIPT_DIR/.watcher.pid"
SERVICE_NAME="google-unlimited.service"
USER_SYSTEMD_DIR="$HOME/.config/systemd/user"
OS="${OS:-$(uname -s)}"

# Terminal Colors
CYAN='\033[0;36m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
RED='\033[0;31m'
GRAY='\033[0;90m'
NC='\033[0m'

# Upload progress and adaptive speed tracking (BUG-05)
LAST_UPLOAD_SPEED=0
DELETE_FROM_HOST=0

# Parallel uploads: up to UPLOAD_JOBS gotohp processes at once (watch --jobs N)
UPLOAD_JOBS="${GU_UPLOAD_JOBS:-3}"
# SQLite busy timeout, so a status/stop command or a second process waits instead of failing
SQLITE_BUSY_MS=15000
# .NET ticks (100 ns units since 0001-01-01 UTC) at the Unix epoch. Windows stores
# LastWriteTimeUtc.Ticks in uploads.last_write_ticks; we store the same value.
TICKS_EPOCH_OFFSET=621355968000000000
FIND_HAS_PRINTF=""
NL=$'\n'
US=$'\037'

if [ -r "$SCRIPT_DIR/gotohp.config" ] && awk '
    /^[[:space:]]*delete_from_host[[:space:]]*:/ {
        value = $0
        sub(/^[^:]*:[[:space:]]*/, "", value)
        sub(/[[:space:]]*#.*/, "", value)
        enabled = (tolower(value) == "true")
    }
    END { exit !enabled }
' "$SCRIPT_DIR/gotohp.config"; then
    DELETE_FROM_HOST=1
fi

# Supported media extensions regex
MEDIA_EXT_REGEX='^(jpg|jpeg|png|heic|heif|webp|gif|bmp|tiff|tif|jfif|avif|dng|raw|cr2|cr3|nef|arw|orf|rw2|pef|srw|raf|mp4|mov|mkv|avi|m4v|3gp|3g2|wmv|webm|mpg|mpeg|mts|m2ts|ts|flv|vob)$'

is_media_file() {
    local fpath="$1"
    local ext="${fpath##*.}"
    ext="$(echo "$ext" | tr '[:upper:]' '[:lower:]')"
    echo "$ext" | grep -qE "$MEDIA_EXT_REGEX"
}

# Expand shell-style environment variables in a watch_dirs.txt entry without
# using eval (which would execute command substitutions or other shell syntax).
# Supports $VAR, ${VAR}, ~, and ~/... while leaving unknown variables literal.
expand_watch_path() {
    local remaining="$1"
    local expanded=""
    local token name value

    # shellcheck disable=SC2088
    case "$remaining" in
        \~) remaining="$HOME" ;;
        \~/*) remaining="$HOME/${remaining#\~/}" ;;
    esac

    while [ -n "$remaining" ]; do
        if [[ "$remaining" =~ ^\$\{([a-zA-Z_][a-zA-Z0-9_]*)\}(.*)$ ]]; then
            name="${BASH_REMATCH[1]}"
            token="\${${name}}"
            remaining="${BASH_REMATCH[2]}"
        elif [[ "$remaining" =~ ^\$([a-zA-Z_][a-zA-Z0-9_]*)(.*)$ ]]; then
            token="\$${BASH_REMATCH[1]}"
            name="${BASH_REMATCH[1]}"
            remaining="${BASH_REMATCH[2]}"
        else
            expanded="${expanded}${remaining:0:1}"
            remaining="${remaining:1}"
            continue
        fi

        if printenv "$name" >/dev/null 2>&1; then
            value="$(printenv "$name")"
            expanded="${expanded}${value}"
        else
            expanded="${expanded}${token}"
        fi
    done

    printf '%s\n' "$expanded"
}

# ---------------------------------------------------------------------
# UPLOAD PROGRESS TRACKING & FORMATTING (BUG-05)
# ---------------------------------------------------------------------
format_remaining_time() {
    local sec="$1"
    local s
    s=$(awk -v sec="$sec" 'BEGIN { printf "%d", sec + 0.5 }')
    if [ "$s" -ge 3600 ]; then
        local h=$((s / 3600))
        local m=$(((s % 3600) / 60))
        printf "~%dh %dm left" "$h" "$m"
    elif [ "$s" -ge 60 ]; then
        local m=$((s / 60))
        local rem_s=$((s % 60))
        printf "~%dm %ds left" "$m" "$rem_s"
    elif [ "$s" -gt 0 ]; then
        printf "~%ds left" "$s"
    else
        printf "finishing..."
    fi
}

calculate_fallback_ratio() {
    local elapsed="$1"
    local est_total="$2"
    awk -v elapsed="$elapsed" -v est_total="$est_total" 'BEGIN {
        if (elapsed < est_total) {
            r = (elapsed / est_total) * 0.90;
            if (r < 0.01) r = 0.01;
            if (r > 0.90) r = 0.90;
            printf "%.6f", r;
        } else {
            over = elapsed - est_total;
            denom = est_total > 30.0 ? est_total : 30.0;
            r = 0.90 + (0.09 * (1.0 - exp(-over / denom)));
            printf "%.6f", r;
        }
    }'
}

render_progress_bar() {
    local ratio="$1"
    local bar_width="${2:-14}"
    awk -v r="$ratio" -v w="$bar_width" 'BEGIN {
        filled = int(r * w);
        if (filled < 0) filled = 0;
        if (filled > w) filled = w;
        empty = w - filled;
        bar = "";
        for (i = 0; i < filled; i++) bar = bar "#";
        for (i = 0; i < empty; i++) bar = bar "-";
        print bar;
    }'
}

get_process_io_read() {
    local pid="$1"
    local pids=("$pid")
    local children
    children=$(pgrep -P "$pid" 2>/dev/null || true)
    if [ -n "$children" ]; then
        for c in $children; do
            pids+=("$c")
        done
    fi

    local total=0
    for p in "${pids[@]}"; do
        if [ -r "/proc/$p/io" ]; then
            local r rc
            r=$(awk '/^read_bytes:/ {print $2}' "/proc/$p/io" 2>/dev/null || echo 0)
            rc=$(awk '/^rchar:/ {print $2}' "/proc/$p/io" 2>/dev/null || echo 0)
            r="${r:-0}"
            rc="${rc:-0}"
            if [ "$rc" -gt "$r" ]; then
                total=$((total + rc))
            elif [ "$r" -gt 0 ]; then
                total=$((total + r))
            fi
        fi
    done
    echo "$total"
}

# ---------------------------------------------------------------------
# CRYPTOGRAPHIC HASH & BINARY INTEGRITY (BUG-05, SEC-02)
# ---------------------------------------------------------------------
compute_content_hash() {
    local fpath="$1"
    if [ ! -f "$fpath" ]; then
        echo ""
        return 1
    fi
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$fpath" 2>/dev/null | awk '{print $1}'
    elif command -v shasum >/dev/null 2>&1; then
        shasum -a 256 "$fpath" 2>/dev/null | awk '{print $1}'
    else
        echo ""
        return 1
    fi
}

escape_sqlite_literal() {
    printf '%s' "$1" | sed "s/'/''/g"
}

# sqlite3 on the upload DB with a busy timeout (upload jobs write concurrently)
db_sql() {
    sqlite3 -cmd ".timeout $SQLITE_BUSY_MS" "$DB" "$@"
}

# ---------------------------------------------------------------------
# FILE TIMESTAMPS (shared with Windows as .NET UTC ticks)
# ---------------------------------------------------------------------
find_supports_printf() {
    if [ -z "$FIND_HAS_PRINTF" ]; then
        if find / -maxdepth 0 -printf '' >/dev/null 2>&1; then
            FIND_HAS_PRINTF=1
        else
            FIND_HAS_PRINTF=0
        fi
    fi
    [ "$FIND_HAS_PRINTF" -eq 1 ]
}

# "SECONDS[.FRACTION]" -> "SECONDS.FFFFFFF" (7 fractional digits = 100 ns, like NTFS)
normalize_epoch() {
    local s="${1%%.*}" f=""
    case "$1" in *.*) f="${1#*.}" ;; esac
    f="${f}0000000"
    printf '%s.%s\n' "${s:-0}" "${f:0:7}"
}

# "SECONDS[.FRACTION]" -> .NET ticks, the format Windows writes to uploads.last_write_ticks
epoch_to_ticks() {
    local n s f
    n="$(normalize_epoch "$1")"
    s="${n%%.*}"
    f="${n#*.}"
    [[ "$s" =~ ^[0-9]+$ ]] || return 1
    [[ "$f" =~ ^[0-9]{7}$ ]] || return 1
    echo $(( s * 10000000 + 10#$f + TICKS_EPOCH_OFFSET ))
}

# Last-modified time as "SECONDS.FFFFFFF" (sub-second where the platform reports it)
get_file_mtime_epoch() {
    local fpath="$1" t=""
    if find_supports_printf; then
        t="$(find "$fpath" -maxdepth 0 -printf '%T@' 2>/dev/null)"
    else
        t="$(stat -f '%Fm' "$fpath" 2>/dev/null)"
    fi
    [ -z "$t" ] && t="$(stat -c '%Y' "$fpath" 2>/dev/null || stat -f '%m' "$fpath" 2>/dev/null)"
    [ -z "$t" ] && return 1
    normalize_epoch "$t"
}

get_file_ticks() {
    local e
    e="$(get_file_mtime_epoch "$1")" || return 1
    epoch_to_ticks "$e"
}

get_trusted_checksum() {
    local bname="$1"
    # Official trusted SHA-256 checksums from gotohp v0.11.0 release
    case "$bname" in
        gotohp-cli-macos-universal)
            echo "d697e23c648881cf5e7db7b93f815f6d3dcbd9d7718a40d0edffee90456b0557" ;;
        gotohp-cli_amd64)
            echo "945021d5dbc36a96f53121eb4f907ace39d9457cea1b43107ed1986441b29030" ;;
        gotohp-cli-x64.exe)
            echo "c272a285a03aeea02a909f0b74d36f84c4a29c235c8dee47f7de75c83f15d2b1" ;;
        gotohp-x64.exe)
            echo "5c3f757b9e6b2ffd83934b59274136cf4e67c000265e2eaaa4f34dca6a821088" ;;
        *)
            echo "" ;;
    esac
}

verify_binary() {
    local bin_path="$1"
    if [ ! -f "$bin_path" ]; then
        echo -e "${RED}[ERROR] Binary file not found: $bin_path${NC}" >&2
        return 1
    fi
    local bname
    bname="$(basename "$bin_path")"
    local expected
    expected="$(get_trusted_checksum "$bname")"
    if [ -z "$expected" ]; then
        echo -e "${YELLOW}[WARN] No trusted checksum configured for $bname (skipping hash check).${NC}"
        return 0
    fi
    local actual
    actual="$(compute_content_hash "$bin_path")"
    if [ -z "$actual" ]; then
        echo -e "${YELLOW}[WARN] Neither sha256sum nor shasum available to verify binary integrity.${NC}"
        return 0
    fi
    if [ "$actual" = "$expected" ]; then
        echo -e "${GREEN}[OK] Verified $bname integrity (SHA-256: ${actual:0:16}...)${NC}"
        return 0
    else
        echo -e "${RED}[ERROR] Binary integrity verification failed for $bname!${NC}" >&2
        echo -e "${RED}  Expected: $expected${NC}" >&2
        echo -e "${RED}  Actual:   $actual${NC}" >&2
        return 1
    fi
}

do_verify() {
    echo ""
    echo -e "${CYAN}==========================================================${NC}"
    echo -e "${GREEN}  *  GoogleUnlimited - Binary Integrity Check${NC}"
    echo -e "${CYAN}==========================================================${NC}"
    local bin
    bin="$(get_gotohp_bin)"
    if [ -z "$bin" ]; then
        echo -e "${RED}[ERROR] No gotohp-cli binary found in $SCRIPT_DIR${NC}" >&2
        return 1
    fi
    echo "Checking binary: $bin"
    verify_binary "$bin"
}

# ---------------------------------------------------------------------
# BINARY & CONFIG DISCOVERY
# ---------------------------------------------------------------------
get_gotohp_bin() {
    local cands=("$SCRIPT_DIR/gotohp-cli")
    if [ "$OS" = "Darwin" ]; then
        cands+=("$SCRIPT_DIR/gotohp-cli-macos-universal" "$SCRIPT_DIR/gotohp-cli-macos")
    else
        local arch
        arch="$(uname -m)"
        if [ "$arch" = "aarch64" ] || [ "$arch" = "arm64" ]; then
            cands+=("$SCRIPT_DIR/gotohp-cli_arm64")
        else
            cands+=("$SCRIPT_DIR/gotohp-cli_amd64")
        fi
    fi

    for cand in "${cands[@]}"; do
        if [ -s "$cand" ]; then
            chmod +x "$cand" 2>/dev/null || true
            echo "$cand"
            return 0
        fi
    done

    # Fallback to compatible gotohp-cli binary in SCRIPT_DIR (skipping mismatched arch)
    local arch_now=""
    [ "$OS" != "Darwin" ] && arch_now="$(uname -m)"
    for cand in "$SCRIPT_DIR"/gotohp-cli*; do
        if [ -s "$cand" ] && [ "$cand" != "$SCRIPT_DIR/gotohp.config" ]; then
            case "$cand" in
                *.dl|*.new|*.exe) continue ;;
                *_amd64)
                    if [ "$arch_now" = "aarch64" ] || [ "$arch_now" = "arm64" ]; then
                        continue
                    fi ;;
                *_arm64)
                    if [ "$arch_now" != "aarch64" ] && [ "$arch_now" != "arm64" ]; then
                        continue
                    fi ;;
            esac
            chmod +x "$cand" 2>/dev/null || true
            echo "$cand"
            return 0
        fi
    done

    if command -v gotohp-cli >/dev/null 2>&1; then
        command -v gotohp-cli
        return 0
    fi
    echo ""
}

get_gotohp_cmd() {
    local bin
    bin="$(get_gotohp_bin)"
    if [ -z "$bin" ]; then
        echo "ERROR: gotohp-cli binary not found in $SCRIPT_DIR or system PATH." >&2
        echo "Please run: ./google-unlimited.sh setup" >&2
        exit 1
    fi
    if [ -f "$SCRIPT_DIR/gotohp.config" ]; then
        echo "$bin --config $SCRIPT_DIR/gotohp.config"
    else
        echo "$bin"
    fi
}

run_gotohp() {
    local bin
    bin="$(get_gotohp_bin)"
    if [ -z "$bin" ]; then
        echo "ERROR: gotohp-cli binary not found in $SCRIPT_DIR or system PATH." >&2
        echo "Please run: ./google-unlimited.sh setup" >&2
        exit 1
    fi
    if ! verify_binary "$bin" >/dev/null 2>&1; then
        echo -e "${RED}[ERROR] Binary integrity verification failed for $bin. Aborting execution.${NC}" >&2
        exit 1
    fi
    local cmd=("$bin")
    if [ -f "$SCRIPT_DIR/gotohp.config" ]; then
        cmd+=("--config" "$SCRIPT_DIR/gotohp.config")
    fi
    "${cmd[@]}" "$@"
    local ret=$?
    # Security: Ensure gotohp.config retains restrictive 600 permissions
    if [ -f "$SCRIPT_DIR/gotohp.config" ]; then
        chmod 600 "$SCRIPT_DIR/gotohp.config" 2>/dev/null || true
    fi
    return $ret
}

# ---------------------------------------------------------------------
# DATABASE INITIALIZATION & LOGGING
# ---------------------------------------------------------------------
init_db() {
    if ! command -v sqlite3 >/dev/null 2>&1; then
        echo -e "${RED}[ERROR] sqlite3 is not installed. Please run: ./google-unlimited.sh setup${NC}" >&2
        exit 1
    fi

    # Security: Ensure restricted permissions on database, journals, and credentials (SEC-03)
    touch "$DB" 2>/dev/null || true
    chmod 600 "$DB"* 2>/dev/null || true
    if [ -f "$SCRIPT_DIR/gotohp.config" ]; then
        chmod 600 "$SCRIPT_DIR/gotohp.config" 2>/dev/null || true
    fi

    db_sql >/dev/null << 'EOF'
PRAGMA journal_mode=WAL;
PRAGMA synchronous=NORMAL;

CREATE TABLE IF NOT EXISTS uploads (
    path        TEXT PRIMARY KEY,
    media_key   TEXT,
    uploaded_at TEXT NOT NULL DEFAULT (datetime('now','localtime'))
);

CREATE TABLE IF NOT EXISTS retry_queue (
    path         TEXT PRIMARY KEY,
    attempts     INTEGER NOT NULL DEFAULT 0,
    last_attempt TEXT
);

CREATE TABLE IF NOT EXISTS logs (
    id        INTEGER PRIMARY KEY AUTOINCREMENT,
    timestamp TEXT NOT NULL DEFAULT (datetime('now','localtime')),
    level     TEXT NOT NULL,
    message   TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_logs_ts    ON logs(timestamp);
CREATE INDEX IF NOT EXISTS idx_logs_level ON logs(level);
EOF

    # Dual-boot cross-platform tracking and content hash migration (BUG-05)
    db_sql "ALTER TABLE uploads ADD COLUMN file_name TEXT;" 2>/dev/null || true
    db_sql "ALTER TABLE uploads ADD COLUMN file_size INTEGER;" 2>/dev/null || true
    db_sql "ALTER TABLE uploads ADD COLUMN content_hash TEXT;" 2>/dev/null || true
    # Last-modified time at upload, as .NET UTC ticks (same column and format as Windows)
    db_sql "ALTER TABLE uploads ADD COLUMN last_write_ticks INTEGER;" 2>/dev/null || true
    db_sql "CREATE INDEX IF NOT EXISTS idx_uploads_file ON uploads(file_name, file_size);" 2>/dev/null || true
    db_sql "CREATE INDEX IF NOT EXISTS idx_uploads_hash ON uploads(content_hash);" 2>/dev/null || true
    # Files that failed 3 times or that gotohp refused (shared with the Windows script)
    db_sql "CREATE TABLE IF NOT EXISTS failed_uploads (
    path             TEXT PRIMARY KEY,
    file_size        INTEGER,
    last_write_ticks INTEGER,
    reason           TEXT,
    failed_at        TEXT NOT NULL DEFAULT (datetime('now','localtime'))
);" 2>/dev/null || true
}

write_log() {
    local msg="$1"
    local level="${2:-INFO}"
    local ts
    ts="$(date '+%Y-%m-%d %H:%M:%S')"
    local escaped_msg
    escaped_msg="$(escape_sqlite_literal "$msg")"
    local escaped_level
    escaped_level="$(escape_sqlite_literal "$level")"
    db_sql <<EOF 2>/dev/null || true
INSERT INTO logs(level, message) VALUES ('$escaped_level', '$escaped_msg');
EOF
    panel_clear
    echo "[$ts][$level] $msg"
}

# Files that failed 3 times or that gotohp refused: skipped until their size or timestamp changes
save_permanent_failure() {
    local escaped_path escaped_reason fsize="${2:-0}" ticks="${3:-}"
    escaped_path="$(escape_sqlite_literal "$1")"
    escaped_reason="$(escape_sqlite_literal "${4:-}")"
    [[ "$fsize" =~ ^[0-9]+$ ]] || fsize=0
    [[ "$ticks" =~ ^[0-9]+$ ]] || ticks="NULL"
    db_sql "INSERT OR REPLACE INTO failed_uploads(path, file_size, last_write_ticks, reason) VALUES ('$escaped_path', $fsize, $ticks, '$escaped_reason');" 2>/dev/null || true
}

# True when PATH failed permanently and has not changed since (SIZE optional)
is_permanently_failed() {
    local escaped_path row fsize="${2:-}" ticks
    escaped_path="$(escape_sqlite_literal "$1")"
    row="$(db_sql "SELECT COALESCE(file_size, 0) || '|' || COALESCE(last_write_ticks, '') FROM failed_uploads WHERE path = '$escaped_path' LIMIT 1;" 2>/dev/null || true)"
    [ -n "$row" ] || return 1
    if ! [[ "$fsize" =~ ^[0-9]+$ ]]; then
        file_stat "$1" || return 1
        fsize="$FS_SIZE"
    fi
    [ "${row%%|*}" = "$fsize" ] || return 1
    ticks="$(get_file_ticks "$1" 2>/dev/null || true)"
    [ -n "$ticks" ] && [ "${row#*|}" = "$ticks" ]
}

is_uploaded() {
    local fpath="$1"
    local fname="${2:-$(basename "$fpath")}"
    local fsize="${3:-0}"
    local escaped_path
    escaped_path="$(escape_sqlite_literal "$fpath")"
    local escaped_name
    escaped_name="$(escape_sqlite_literal "$fname")"

    # Ensure fsize is numeric to prevent SQL injection
    if ! [[ "$fsize" =~ ^[0-9]+$ ]]; then
        fsize=0
    fi

    # 1. Exact path match: verify file size and hash haven't changed since previous upload
    local exact_row
    exact_row=$(db_sql <<EOF 2>/dev/null || true
SELECT COALESCE(file_size, 0) || '|' || COALESCE(content_hash, '') || '|' || COALESCE(last_write_ticks, '') FROM uploads WHERE path = '$escaped_path' LIMIT 1;
EOF
)
    if [ -n "$exact_row" ]; then
        local prev_size="${exact_row%%|*}"
        local rest="${exact_row#*|}"
        local prev_hash="${rest%%|*}"
        local prev_ticks="${rest#*|}"
        [[ "$prev_size" =~ ^[0-9]+$ ]] || prev_size=0
        if [ "$prev_size" -gt 0 ] && [ "$fsize" -gt 0 ] && [ "$prev_size" -ne "$fsize" ]; then
            return 1
        fi
        # Same size and same last-modified time as when it was uploaded: no need to hash
        local cur_ticks
        cur_ticks="$(get_file_ticks "$fpath" 2>/dev/null || true)"
        if [ -n "$prev_ticks" ] && [ "$prev_ticks" = "$cur_ticks" ]; then
            return 0
        fi
        if [ -n "$prev_hash" ]; then
            local cur_hash
            cur_hash="$(compute_content_hash "$fpath")"
            if [ -n "$cur_hash" ] && [ "$cur_hash" != "$prev_hash" ]; then
                return 1
            fi
            [ -z "$cur_hash" ] && return 0
        fi
        # Same content: remember the timestamp so the next check skips hashing
        if [[ "$cur_ticks" =~ ^[0-9]+$ ]]; then
            db_sql "UPDATE uploads SET last_write_ticks = $cur_ticks WHERE path = '$escaped_path';" 2>/dev/null || true
        fi
        return 0
    fi

    # 2. Dual-boot cross-platform deduplication check with content hash verification (BUG-05)
    if [ "$fsize" -gt 0 ]; then
        local match_row
        match_row=$(db_sql <<EOF 2>/dev/null || true
SELECT content_hash FROM uploads WHERE file_name = '$escaped_name' AND file_size = $fsize AND file_size > 0 LIMIT 1;
EOF
)
        if [ -n "$match_row" ]; then
            local current_hash
            current_hash="$(compute_content_hash "$fpath")"
            if [ -n "$current_hash" ]; then
                local hash_match
                hash_match=$(db_sql <<EOF 2>/dev/null || echo 0
SELECT COUNT(*) FROM uploads WHERE file_name = '$escaped_name' AND file_size = $fsize AND content_hash = '$current_hash';
EOF
)
                if [ -n "$hash_match" ] && [ "$hash_match" -gt 0 ]; then
                    return 0
                fi
                # Check for legacy entry without content_hash
                local legacy_match
                legacy_match=$(db_sql <<EOF 2>/dev/null || echo 0
SELECT COUNT(*) FROM uploads WHERE file_name = '$escaped_name' AND file_size = $fsize AND (content_hash IS NULL OR content_hash = '');
EOF
)
                if [ -n "$legacy_match" ] && [ "$legacy_match" -gt 0 ]; then
                    db_sql <<EOF 2>/dev/null || true
UPDATE uploads SET content_hash = '$current_hash' WHERE file_name = '$escaped_name' AND file_size = $fsize AND (content_hash IS NULL OR content_hash = '');
EOF
                    return 0
                fi
                return 1
            else
                return 0
            fi
        fi
    fi

    return 1
}

save_upload() {
    local fpath="$1"
    local mkey="$2"
    local fname="${3:-$(basename "$fpath")}"
    local fsize="${4:-0}"
    local fticks="${5:-}"
    local escaped_path
    escaped_path="$(escape_sqlite_literal "$fpath")"
    local escaped_mkey
    escaped_mkey="$(escape_sqlite_literal "$mkey")"
    local escaped_name
    escaped_name="$(escape_sqlite_literal "$fname")"
    local chash
    chash="$(compute_content_hash "$fpath")"
    local escaped_hash
    escaped_hash="$(escape_sqlite_literal "$chash")"

    if ! [[ "$fsize" =~ ^[0-9]+$ ]]; then
        fsize=0
    fi
    if [ -z "$fticks" ]; then
        fticks="$(get_file_ticks "$fpath" 2>/dev/null || true)"
    fi
    local ticks_sql="NULL"
    if [[ "$fticks" =~ ^[0-9]+$ ]]; then
        ticks_sql="$fticks"
    fi

    db_sql << EOF
INSERT OR REPLACE INTO uploads(path, media_key, file_name, file_size, content_hash, last_write_ticks) VALUES ('$escaped_path', '$escaped_mkey', '$escaped_name', $fsize, '$escaped_hash', $ticks_sql);
DELETE FROM retry_queue WHERE path = '$escaped_path';
DELETE FROM failed_uploads WHERE path = '$escaped_path';
EOF
}

save_retry() {
    local fpath="$1"
    local attempts="${2:-0}"
    local escaped_path
    escaped_path="$(escape_sqlite_literal "$fpath")"
    if ! [[ "$attempts" =~ ^[0-9]+$ ]]; then
        attempts=0
    fi
    db_sql <<EOF 2>/dev/null || true
INSERT OR REPLACE INTO retry_queue(path, attempts, last_attempt) VALUES ('$escaped_path', $attempts, datetime('now','localtime'));
EOF
}

remove_retry() {
    local fpath="$1"
    local escaped_path
    escaped_path="$(escape_sqlite_literal "$fpath")"
    db_sql <<EOF 2>/dev/null || true
DELETE FROM retry_queue WHERE path = '$escaped_path';
EOF
}

flush_retry_queue() {
    local retry_list
    retry_list=$(db_sql "SELECT path FROM retry_queue WHERE attempts < 3;" 2>/dev/null || true)
    [ -z "$retry_list" ] && return
    while IFS= read -r rfile; do
        [ -z "$rfile" ] && continue
        if [ -f "$rfile" ]; then
            # request_upload skips files already queued or uploading; the upload loop
            # checks the history before sending
            request_upload "$rfile"
        else
            remove_retry "$rfile"
        fi
    done <<< "$retry_list"
}

# ---------------------------------------------------------------------
# ACTION: SETUP & DEPENDENCIES
# ---------------------------------------------------------------------
do_setup() {
    echo ""
    echo -e "${CYAN}==========================================================${NC}"
    echo -e "${GREEN}  *  GoogleUnlimited - Setup & Dependency Installer${NC}"
    echo -e "${GRAY}  Location : $SCRIPT_DIR${NC}"
    echo -e "${GRAY}  Platform : $OS ($(uname -m))${NC}"
    echo -e "${CYAN}==========================================================${NC}"

    if [ "$OS" = "Darwin" ]; then
        local missing=()
        command -v fswatch >/dev/null 2>&1 || missing+=("fswatch")
        command -v sqlite3 >/dev/null 2>&1 || missing+=("sqlite3")
        command -v curl >/dev/null 2>&1 || missing+=("curl")

        if [ ${#missing[@]} -gt 0 ]; then
            echo -e "${YELLOW}[Setup] Missing required macOS tools: ${missing[*]}${NC}"
            if command -v brew >/dev/null 2>&1; then
                echo -e "${YELLOW}[Setup] Installing via Homebrew: brew install ${missing[*]}...${NC}"
                brew install "${missing[@]}"
            else
                echo -e "${RED}[ERROR] Homebrew (brew) is not installed.${NC}"
                echo "Please install Homebrew by running:"
                # shellcheck disable=SC2016
                echo '  /bin/bash -c "$(curl -fsSL https://raw.githubusercontent.com/Homebrew/install/HEAD/install.sh)"'
                echo "Then run: brew install ${missing[*]}"
                exit 1
            fi
        else
            echo -e "${GREEN}[OK] Required packages (fswatch, sqlite3, curl) are already installed.${NC}"
        fi

        local target_bin="$SCRIPT_DIR/gotohp-cli-macos-universal"
        if [ ! -s "$target_bin" ]; then
            echo -e "${YELLOW}[Setup] Downloading gotohp-cli Universal for macOS...${NC}"
            local tmp_bin="$target_bin.dl"
            rm -f "$tmp_bin"
            if curl -fSL "https://github.com/xob0t/gotohp/releases/download/v0.11.0/gotohp-cli-macos-universal" -o "$tmp_bin"; then
                if verify_binary "$tmp_bin"; then
                    mv "$tmp_bin" "$target_bin"
                else
                    echo -e "${RED}[SECURITY ERROR] Downloaded macOS binary failed integrity verification! Removing.${NC}" >&2
                    rm -f "$tmp_bin"
                fi
            else
                echo -e "${RED}[ERROR] Failed to download gotohp-cli Universal for macOS.${NC}" >&2
                rm -f "$tmp_bin"
            fi
        else
            verify_binary "$target_bin" || true
        fi

        if [ -s "$target_bin" ]; then
            xattr -d com.apple.quarantine "$target_bin" 2>/dev/null || true
            chmod 700 "$target_bin" 2>/dev/null || true
        fi

    else
        local missing=()
        command -v inotifywait >/dev/null 2>&1 || missing+=("inotify-tools")
        command -v sqlite3 >/dev/null 2>&1 || missing+=("sqlite3")
        command -v curl >/dev/null 2>&1 || missing+=("curl")

        if [ ${#missing[@]} -gt 0 ]; then
            echo -e "${YELLOW}[Setup] Installing required packages: ${missing[*]}...${NC}"
            if command -v apt-get >/dev/null 2>&1; then
                sudo apt-get update && sudo apt-get install -y "${missing[@]}"
            elif command -v dnf >/dev/null 2>&1; then
                sudo dnf install -y "${missing[@]}"
            elif command -v pacman >/dev/null 2>&1; then
                sudo pacman -Sy --noconfirm "${missing[@]}"
            elif command -v zypper >/dev/null 2>&1; then
                sudo zypper install -y "${missing[@]}"
            else
                echo -e "${RED}[WARN] Could not identify package manager. Please install manually: ${missing[*]}${NC}"
            fi
        else
            echo -e "${GREEN}[OK] Required packages (inotify-tools, sqlite3, curl) are already installed.${NC}"
        fi

        local arch
        arch="$(uname -m)"
        if [ "$arch" = "aarch64" ] || [ "$arch" = "arm64" ]; then
            local target_bin="$SCRIPT_DIR/gotohp-cli_arm64"
            if [ ! -s "$target_bin" ]; then
                echo -e "${YELLOW}[Setup] Upstream gotohp v0.11.0 does not publish a prebuilt Linux ARM64 binary.${NC}"
                echo -e "${YELLOW}[Setup] Building gotohp-cli_arm64 from source (xob0t/gotohp v0.11.0)...${NC}"
                local build_deps=()
                command -v go >/dev/null 2>&1 || build_deps+=("golang")
                command -v git >/dev/null 2>&1 || build_deps+=("git")
                if [ ${#build_deps[@]} -gt 0 ]; then
                    echo -e "${YELLOW}[Setup] Installing build dependencies: ${build_deps[*]}...${NC}"
                    if command -v apt-get >/dev/null 2>&1; then
                        sudo apt-get update && sudo apt-get install -y "${build_deps[@]}"
                    elif command -v dnf >/dev/null 2>&1; then
                        sudo dnf install -y "${build_deps[@]}"
                    elif command -v pacman >/dev/null 2>&1; then
                        sudo pacman -Sy --noconfirm "${build_deps[@]}"
                    elif command -v zypper >/dev/null 2>&1; then
                        sudo zypper install -y "${build_deps[@]}"
                    fi
                fi

                if command -v go >/dev/null 2>&1 && command -v git >/dev/null 2>&1; then
                    local src_tmp
                    src_tmp="$(mktemp -d 2>/dev/null || mktemp -d -t 'gotohp_src')"
                    local tmp_bin="$target_bin.dl"
                    rm -f "$tmp_bin"
                    if git clone --branch v0.11.0 --depth 1 https://github.com/xob0t/gotohp.git "$src_tmp" && \
                       (cd "$src_tmp" && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -tags cli -trimpath -buildvcs=false -ldflags="-w -s" -o "$tmp_bin" .); then
                        mv "$tmp_bin" "$target_bin"
                        echo -e "${GREEN}[OK] Built $target_bin successfully.${NC}"
                    else
                        echo -e "${RED}[ERROR] Failed to build gotohp-cli_arm64 from source.${NC}" >&2
                        rm -f "$tmp_bin"
                    fi
                    rm -rf "$src_tmp" 2>/dev/null || true
                else
                    echo -e "${RED}[ERROR] 'go' and 'git' are required to build gotohp-cli for Linux ($arch).${NC}" >&2
                fi
            else
                echo -e "${GREEN}[OK] Found existing ARM64 binary: $target_bin${NC}"
            fi
            if [ -s "$target_bin" ]; then
                chmod 700 "$target_bin" 2>/dev/null || true
            fi
        else
            local target_bin="$SCRIPT_DIR/gotohp-cli_amd64"
            local dl_url="https://github.com/xob0t/gotohp/releases/download/v0.11.0/gotohp-cli_amd64"

            if [ ! -s "$target_bin" ]; then
                echo -e "${YELLOW}[Setup] Downloading gotohp-cli for Linux ($arch)...${NC}"
                local tmp_bin="$target_bin.dl"
                rm -f "$tmp_bin"
                if curl -fSL "$dl_url" -o "$tmp_bin"; then
                    if verify_binary "$tmp_bin"; then
                        mv "$tmp_bin" "$target_bin"
                    else
                        echo -e "${RED}[SECURITY ERROR] Downloaded Linux binary failed integrity verification! Removing.${NC}" >&2
                        rm -f "$tmp_bin"
                    fi
                else
                    echo -e "${RED}[ERROR] Failed to download gotohp-cli binary.${NC}" >&2
                    rm -f "$tmp_bin"
                fi
            else
                verify_binary "$target_bin" || true
            fi
            if [ -s "$target_bin" ]; then
                chmod 700 "$target_bin" 2>/dev/null || true
            fi
        fi
    fi

    # Set execution permissions on scripts and binaries
    chmod 755 "$SCRIPT_DIR"/*.sh 2>/dev/null || true
    chmod 700 "$SCRIPT_DIR"/gotohp-cli* 2>/dev/null || true

    # Security: Restrict permissions on sensitive configuration files (SEC-03)
    if [ -f "$SCRIPT_DIR/gotohp.config" ]; then
        chmod 600 "$SCRIPT_DIR/gotohp.config" 2>/dev/null || true
    fi
    if [ -f "$DB" ]; then
        chmod 600 "$DB"* 2>/dev/null || true
    fi
    echo -e "${GREEN}[OK] Security permissions hardened (chmod 600 on secrets, 700 on binaries).${NC}"

    # Check credentials
    local creds_out
    creds_out="$(run_gotohp creds list 2>&1 || true)"
    if echo "$creds_out" | grep -q "\*"; then
        echo -e "${GREEN}[OK] Active Google Photos account detected.${NC}"
    else
        echo ""
        echo -e "${YELLOW}==========================================================${NC}"
        echo -e "${YELLOW}  ACTION REQUIRED: Sign In to Google Photos${NC}"
        echo -e "${YELLOW}==========================================================${NC}"
        echo "  1. On any browser, open Google Embedded Setup sign-in."
        echo "  2. Retrieve your 'oauth_token' cookie from DevTools."
        local cfg_hint=""
        if [ -f "$SCRIPT_DIR/gotohp.config" ]; then
            cfg_hint="--config gotohp.config "
        fi
        echo "  3. Run (interactive hidden input - SEC-01):"
        echo "     ./google-unlimited.sh ${cfg_hint}creds add"
        echo "     Or pipe via standard input:"
        echo "     echo \"<oauth_token>\" | ./google-unlimited.sh ${cfg_hint}creds add -"
        echo -e "${YELLOW}==========================================================${NC}"
    fi

    echo ""
    echo -e "${GREEN}[Setup] Complete! You can now run: ./google-unlimited.sh${NC}"
}

# ---------------------------------------------------------------------
# ACTION: STATUS
# ---------------------------------------------------------------------
# PID of this installation's running watcher (from .watcher.pid), in RUNNING_PID
watcher_running_pid() {
    local pid=""
    RUNNING_PID=""
    [ -f "$PID_FILE" ] || return 1
    pid="$(cat "$PID_FILE" 2>/dev/null || true)"
    [[ "$pid" =~ ^[0-9]+$ ]] || return 1
    kill -0 "$pid" 2>/dev/null || return 1
    if [ -r "/proc/$pid/cmdline" ]; then
        grep -qa "google-unlimited" "/proc/$pid/cmdline" 2>/dev/null || return 1
    else
        ps -p "$pid" -o command= 2>/dev/null | grep -q "google-unlimited" || return 1
    fi
    RUNNING_PID="$pid"
}

# Prints what the running watcher is doing, from watcher_state.json
show_live_watcher_state() {
    if [ ! -r "$STATE_FILE" ]; then
        echo -e "  ${GRAY}Live activity        : not available (watcher started by an older version?)${NC}"
        return
    fi
    local k v phase="" sc_active="" sc_checked=0 sc_new=0
    local b_active="" b_done=0 b_queued=0 b_done_bytes=0 b_queued_bytes=0 b_eta="" b_wait=0
    local b_up=0 b_already=0 b_failed=0
    local u_name=() u_phase=() u_sent=() u_total=() u_speed=()
    while IFS="$US" read -r k v; do
        case "$k" in
            phase) phase="$v" ;;
            scan.active) sc_active="$v" ;;
            scan.checked) sc_checked="$v" ;;
            scan.new) sc_new="$v" ;;
            backlog.active) b_active="$v" ;;
            backlog.done_files) b_done="$v" ;;
            backlog.queued_files) b_queued="$v" ;;
            backlog.done_bytes) b_done_bytes="$v" ;;
            backlog.queued_bytes) b_queued_bytes="$v" ;;
            backlog.eta_s) b_eta="$v" ;;
            backlog.waiting) b_wait="$v" ;;
            backlog.uploaded) b_up="$v" ;;
            backlog.already_in_library) b_already="$v" ;;
            backlog.failed) b_failed="$v" ;;
            uploads.*.name) local i="${k#uploads.}"; u_name[${i%%.*}]="$v" ;;
            uploads.*.phase) local i="${k#uploads.}"; u_phase[${i%%.*}]="$v" ;;
            uploads.*.sent_bytes) local i="${k#uploads.}"; u_sent[${i%%.*}]="$v" ;;
            uploads.*.total_bytes) local i="${k#uploads.}"; u_total[${i%%.*}]="$v" ;;
            uploads.*.speed_bps) local i="${k#uploads.}"; u_speed[${i%%.*}]="$v" ;;
        esac
    done < <(json_flatten < "$STATE_FILE")

    local phase_text="$phase"
    case "$phase" in
        scanning) phase_text="scanning watched folders" ;;
        syncing) phase_text="uploading the startup backlog" ;;
        sweeping) phase_text="running the safety sweep" ;;
        watching) phase_text="watching for new files" ;;
    esac
    echo -e "  ${CYAN}Live activity        : $phase_text${NC}"
    local mtime age
    if file_stat "$STATE_FILE"; then
        mtime="$FS_MTIME"
        age=$(( $(date +%s) - mtime ))
        if [ "$age" -gt 30 ]; then
            echo -e "  ${YELLOW}                       (last update ${age}s ago - the watcher may be busy or stuck)${NC}"
        fi
    fi
    if [ "$sc_active" = "true" ]; then
        echo "  Scan progress        : $sc_checked files checked, $sc_new new so far"
    fi
    if [ "$b_active" = "true" ]; then
        local line all="$b_queued_bytes"
        [[ "$b_done_bytes" =~ ^[0-9]+$ ]] || b_done_bytes=0
        [[ "$all" =~ ^[0-9]+$ ]] || all=0
        [ "$b_done_bytes" -gt "$all" ] && all="$b_done_bytes"
        fmt_bytes "$b_done_bytes"; line="$b_done of $b_queued files, $FMT_BYTES of "
        fmt_bytes "$all"; line="$line$FMT_BYTES"
        if [[ "$b_eta" =~ ^[0-9]+$ ]]; then
            fmt_eta "$b_eta"
            line="$line, $FMT_ETA"
        fi
        [ "${b_wait:-0}" -gt 0 ] 2>/dev/null && line="$line, $b_wait waiting"
        echo "  Upload progress      : $line"
        local j detail pct
        [ "${#u_name[@]}" -gt 0 ] && for j in "${!u_name[@]}"; do
            case "${u_phase[$j]:-}" in
                checking) detail="checking library" ;;
                finishing) detail="finishing" ;;
                *)
                    pct=0
                    [ "${u_total[$j]:-0}" -gt 0 ] && pct=$(( ${u_sent[$j]:-0} * 100 / ${u_total[$j]} ))
                    fmt_bytes "${u_sent[$j]:-0}"; detail="$pct%, $FMT_BYTES of "
                    fmt_bytes "${u_total[$j]:-0}"; detail="$detail$FMT_BYTES"
                    if [ "${u_speed[$j]:-0}" -gt 1024 ]; then
                        fmt_bytes "${u_speed[$j]}"
                        detail="$detail, $FMT_BYTES/s"
                    fi
                    ;;
            esac
            echo "    -> ${u_name[$j]}: $detail"
        done
    fi
    if [ "${b_up:-0}" -gt 0 ] || [ "${b_already:-0}" -gt 0 ] || [ "${b_failed:-0}" -gt 0 ]; then
        echo "  This run so far      : $b_up uploaded, $b_already already in library, $b_failed failed"
    fi
}

do_status() {
    init_db
    echo ""
    echo -e "${CYAN}==========================================================${NC}"
    echo -e "${GREEN}  *  Google Photos Sync Status${NC}"
    echo -e "${GRAY}  Database: $DB${NC}"
    echo -e "${CYAN}==========================================================${NC}"

    if watcher_running_pid; then
        echo -e "  ${GREEN}Watcher Service State: RUNNING (PID $RUNNING_PID)${NC}"
        show_live_watcher_state
    else
        echo -e "  ${GRAY}Watcher Service State: STOPPED (Not running)${NC}"
    fi
    echo ""

    local total_count
    total_count=$(db_sql "SELECT COUNT(*) FROM uploads;" 2>/dev/null || echo 0)
    local retry_count
    retry_count=$(db_sql "SELECT COUNT(*) FROM retry_queue;" 2>/dev/null || echo 0)
    local failed_count
    failed_count=$(db_sql "SELECT COUNT(*) FROM failed_uploads;" 2>/dev/null || echo 0)

    echo -e "  Total Uploaded Files : ${YELLOW}$total_count${NC}"
    if [ "$retry_count" -gt 0 ]; then
        echo -e "  Pending Retries      : ${RED}$retry_count${NC}"
    else
        echo -e "  Pending Retries      : ${GREEN}0${NC}"
    fi
    if [ "$failed_count" -gt 0 ]; then
        echo -e "  Failed (not retried) : ${YELLOW}$failed_count${NC}"
    else
        echo -e "  Failed (not retried) : ${GREEN}0${NC}"
    fi

    echo ""
    echo -e "${CYAN}  Last 10 Uploads:${NC}"
    local last_uploads
    last_uploads=$(db_sql "SELECT uploaded_at, path FROM uploads ORDER BY uploaded_at DESC LIMIT 10;" 2>/dev/null || true)
    if [ -n "$last_uploads" ]; then
        while IFS='|' read -r uploaded_at fpath; do
            fname="${fpath##*[/\\]}"
            echo -e "    ${GRAY}[$uploaded_at]${NC} $fname"
        done <<< "$last_uploads"
    else
        echo -e "    ${GRAY}(None yet)${NC}"
    fi

    if [ "$retry_count" -gt 0 ]; then
        echo ""
        echo -e "${YELLOW}  Pending Retries in Queue:${NC}"
        local retries
        retries=$(db_sql "SELECT path, attempts FROM retry_queue;" 2>/dev/null || true)
        while IFS='|' read -r fpath attempts; do
            fname=$(basename "$fpath")
            echo -e "    ${YELLOW}$fname (attempt $attempts)${NC}"
        done <<< "$retries"
    fi

    if [ "$failed_count" -gt 0 ]; then
        echo ""
        echo -e "${YELLOW}  Failed Files (retried automatically once the file changes):${NC}"
        local failed_rows
        failed_rows=$(sqlite3 -cmd ".timeout $SQLITE_BUSY_MS" -separator "$US" "$DB" "SELECT failed_at, path, COALESCE(reason, '') FROM failed_uploads ORDER BY failed_at DESC LIMIT 20;" 2>/dev/null || true)
        while IFS="$US" read -r failed_at fpath reason; do
            [ -n "$fpath" ] || continue
            echo -e "    ${YELLOW}[$failed_at] ${fpath##*[/\\]} - $reason${NC}"
        done <<< "$failed_rows"
        if [ "$failed_count" -gt 20 ]; then
            echo -e "    ${YELLOW}... and $((failed_count - 20)) more${NC}"
        fi
    fi

    echo -e "${CYAN}==========================================================${NC}"
    echo ""
}

# ---------------------------------------------------------------------
# ACTION: ACTIVITY LOGS
# ---------------------------------------------------------------------
do_logs() {
    init_db
    echo ""
    echo -e "${CYAN}==========================================================${NC}"
    echo -e "${GREEN}  *  Google Photos Sync - Activity Logs (Last 30)${NC}"
    echo -e "${GRAY}  Database: $DB${NC}"
    echo -e "${CYAN}==========================================================${NC}"

    local log_rows
    log_rows=$(db_sql "SELECT timestamp, level, message FROM (SELECT id, timestamp, level, message FROM logs ORDER BY id DESC LIMIT 30) ORDER BY id ASC;" 2>/dev/null || true)

    if [ -n "$log_rows" ]; then
        while IFS='|' read -r timestamp level message; do
            local color="$GRAY"
            case "$level" in
                "OK")    color="$GREEN" ;;
                "WARN")  color="$YELLOW" ;;
                "ERROR") color="$RED" ;;
            esac
            echo -e "[$timestamp][${color}$level${NC}] $message"
        done <<< "$log_rows"
    else
        echo -e "  ${GRAY}No activity logs found.${NC}"
    fi

    echo -e "${CYAN}==========================================================${NC}"
    echo ""
}

# ---------------------------------------------------------------------
# ACTION: STOP WATCHER
# ---------------------------------------------------------------------
do_stop() {
    echo -e "${CYAN}Stopping Google Photos background watcher...${NC}"
    local stopped=0

    # 1. Stop via dedicated PID file if present (REL-02)
    if [ -f "$PID_FILE" ]; then
        local pid
        pid="$(cat "$PID_FILE" 2>/dev/null || true)"
        if [ -n "$pid" ] && [ "$pid" -gt 0 ] 2>/dev/null; then
            local is_watcher=0
            if [ -d "/proc/$pid" ]; then
                if grep -qa "google-unlimited" "/proc/$pid/cmdline" 2>/dev/null; then
                    is_watcher=1
                fi
            elif ps -p "$pid" -o command= 2>/dev/null | grep -q "google-unlimited"; then
                is_watcher=1
            fi

            if [ "$is_watcher" -eq 1 ] && [ "$pid" != "$$" ]; then
                kill -TERM "$pid" 2>/dev/null || true
                for ((w=0; w<20; w++)); do
                    if ! kill -0 "$pid" 2>/dev/null; then
                        break
                    fi
                    sleep 0.1
                done
                if kill -0 "$pid" 2>/dev/null; then
                    kill -9 "$pid" 2>/dev/null || true
                fi
                echo -e "${GREEN}[OK] Terminated watcher process PID $pid (from PID file)${NC}"
                stopped=1
            fi
        fi
        rm -f "$PID_FILE" 2>/dev/null || true
    fi

    # 2. Scoped fallback for any background watcher instances running this script
    local pids
    pids=$(pgrep -f "google-unlimited\.sh.*watch" || true)
    if [ -n "$pids" ]; then
        for pid in $pids; do
            if [ "$pid" != "$$" ]; then
                kill "$pid" 2>/dev/null || true
                echo -e "${GREEN}[OK] Terminated watcher PID $pid${NC}"
                stopped=1
            fi
        done
    fi

    if [ "$OS" = "Darwin" ]; then
        launchctl stop com.googleunlimited.watcher 2>/dev/null || true
        local fpids
        fpids=$(pgrep -f "fswatch.*$SCRIPT_DIR" || true)
        if [ -n "$fpids" ]; then
            for fpid in $fpids; do
                kill "$fpid" 2>/dev/null || true
                echo -e "${GREEN}[OK] Stopped fswatch listener PID $fpid${NC}"
                stopped=1
            done
        fi
    else
        local ipids
        ipids=$(pgrep -f "inotifywait -m -r -e close_write,moved_to,create" || true)
        if [ -n "$ipids" ]; then
            for ipid in $ipids; do
                kill "$ipid" 2>/dev/null || true
                echo -e "${GREEN}[OK] Stopped inotifywait listener PID $ipid${NC}"
                stopped=1
            done
        fi

        if command -v systemctl >/dev/null 2>&1; then
            if systemctl --user is-active --quiet "$SERVICE_NAME" 2>/dev/null; then
                systemctl --user stop "$SERVICE_NAME" 2>/dev/null || true
                echo -e "${GREEN}[OK] Stopped systemd user service '$SERVICE_NAME'${NC}"
                stopped=1
            fi
        fi
    fi

    # gotohp uploads of this installation that outlived their watcher (killed, crashed)
    sleep 0.5
    find_install_uploads
    if [ "${#INSTALL_UPLOAD_PIDS[@]}" -gt 0 ]; then
        local upid
        for upid in "${INSTALL_UPLOAD_PIDS[@]}"; do
            kill_tree "$upid" TERM
            echo -e "${GREEN}[OK] Stopped running gotohp upload PID $upid${NC}"
        done
        stopped=1
    fi

    if [ "$stopped" -eq 1 ]; then
        echo -e "${GREEN}All background watcher instances have been stopped.${NC}"
    else
        echo -e "${YELLOW}No active watcher instances were found running.${NC}"
    fi
}

# ---------------------------------------------------------------------
# ACTION: ENABLE STARTUP (launchd on macOS / systemd on Linux)
# ---------------------------------------------------------------------
do_enable_startup() {
    # Verify valid credentials before enabling startup service (REL-01)
    local creds_check
    creds_check="$(run_gotohp creds list 2>&1 || true)"
    if ! echo "$creds_check" | grep -q "\*"; then
        echo -e "${RED}[ERROR] No active Google account logged in!${NC}" >&2
        echo "Please sign in before enabling startup service:" >&2
        echo "  ./google-unlimited.sh creds add" >&2
        return 1
    fi

    if [ "$OS" = "Darwin" ]; then
        echo -e "${CYAN}Enabling Google Photos Auto-Sync on startup (macOS launchd)...${NC}"
        local plist_dir="$HOME/Library/LaunchAgents"
        local plist_file="$plist_dir/com.googleunlimited.watcher.plist"
        mkdir -p "$plist_dir"

        cat << EOF > "$plist_file"
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>com.googleunlimited.watcher</string>
    <key>ProgramArguments</key>
    <array>
        <string>/bin/bash</string>
        <string>$SCRIPT_DIR/google-unlimited.sh</string>
        <string>watch</string>
    </array>
    <key>WorkingDirectory</key>
    <string>$SCRIPT_DIR</string>
    <key>RunAtLoad</key>
    <true/>
    <key>KeepAlive</key>
    <dict>
        <key>SuccessfulExit</key>
        <false/>
        <key>Crashed</key>
        <true/>
    </dict>
    <key>ThrottleInterval</key>
    <integer>30</integer>
    <key>StandardOutPath</key>
    <string>/dev/null</string>
    <key>StandardErrorPath</key>
    <string>/dev/null</string>
</dict>
</plist>
EOF
        chmod 644 "$plist_file"
        if command -v launchctl >/dev/null 2>&1; then
            launchctl unload "$plist_file" 2>/dev/null || true
            launchctl load -w "$plist_file"
        fi

        echo ""
        echo -e "${GREEN}==========================================================${NC}"
        echo -e "${GREEN}  *  Auto-Sync has been enabled for macOS startup!${NC}"
        echo -e "${GREEN}==========================================================${NC}"
        echo "LaunchAgent:     $plist_file"
        echo "Check status:    launchctl list | grep com.googleunlimited"
        echo "View logs:       ./google-unlimited.sh logs"
        echo "Disable anytime: ./google-unlimited.sh disable"
        echo ""
        return 0
    fi

    echo -e "${CYAN}Enabling Google Photos Auto-Sync on startup (Linux systemd)...${NC}"

    if ! command -v systemctl >/dev/null 2>&1; then
        echo -e "${RED}[ERROR] systemctl not found. Your Linux distribution does not appear to use systemd.${NC}"
        echo "You can manually add '$SCRIPT_DIR/google-unlimited.sh watch' to your desktop autostart or cron (@reboot)."
        exit 1
    fi

    mkdir -p "$USER_SYSTEMD_DIR"

    cat << EOF > "$USER_SYSTEMD_DIR/$SERVICE_NAME"
[Unit]
Description=Google Photos Unlimited Auto-Sync Watcher
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
WorkingDirectory=$SCRIPT_DIR
ExecStart=$SCRIPT_DIR/google-unlimited.sh watch
Restart=on-failure
RestartSec=10
KillMode=mixed

[Install]
WantedBy=default.target
EOF

    echo -e "${GREEN}[OK] Service unit created at: $USER_SYSTEMD_DIR/$SERVICE_NAME${NC}"

    systemctl --user daemon-reload
    systemctl --user enable "$SERVICE_NAME"
    systemctl --user restart "$SERVICE_NAME"

    if command -v loginctl >/dev/null 2>&1; then
        local current_user="${USER:-$(id -un 2>/dev/null || whoami 2>/dev/null || echo "")}"
        if [ -n "$current_user" ]; then
            loginctl enable-linger "$current_user" 2>/dev/null || true
        fi
    fi

    echo ""
    echo -e "${GREEN}==========================================================${NC}"
    echo -e "${GREEN}  *  Auto-Sync has been enabled for Linux startup!${NC}"
    echo -e "${GREEN}==========================================================${NC}"
    echo "Status check:    systemctl --user status $SERVICE_NAME"
    echo "View logs:       ./google-unlimited.sh logs"
    echo "Disable anytime: ./google-unlimited.sh disable"
    echo ""
}

# ---------------------------------------------------------------------
# ACTION: DISABLE STARTUP (launchd on macOS / systemd on Linux)
# ---------------------------------------------------------------------
do_disable_startup() {
    echo -e "${CYAN}Disabling Google Photos Auto-Sync startup service...${NC}"

    if [ "$OS" = "Darwin" ]; then
        local plist_file="$HOME/Library/LaunchAgents/com.googleunlimited.watcher.plist"
        if [ -f "$plist_file" ]; then
            launchctl unload -w "$plist_file" 2>/dev/null || true
            rm -f "$plist_file"
            echo -e "${GREEN}[OK] Removed LaunchAgent: $plist_file${NC}"
        fi
        echo ""
        echo -e "${GREEN}==========================================================${NC}"
        echo -e "${GREEN}  *  Google Photos Auto-Sync startup has been disabled.${NC}"
        echo -e "${GREEN}==========================================================${NC}"
        echo ""
        return 0
    fi

    if command -v systemctl >/dev/null 2>&1; then
        systemctl --user stop "$SERVICE_NAME" 2>/dev/null || true
        systemctl --user disable "$SERVICE_NAME" 2>/dev/null || true
        systemctl --user daemon-reload 2>/dev/null || true
    fi

    if [ -f "$USER_SYSTEMD_DIR/$SERVICE_NAME" ]; then
        rm -f "$USER_SYSTEMD_DIR/$SERVICE_NAME"
        echo -e "${GREEN}[OK] Removed service unit: $USER_SYSTEMD_DIR/$SERVICE_NAME${NC}"
    fi

    echo ""
    echo -e "${GREEN}==========================================================${NC}"
    echo -e "${GREEN}  *  Google Photos Auto-Sync startup has been disabled.${NC}"
    echo -e "${GREEN}==========================================================${NC}"
    echo ""
}

# ---------------------------------------------------------------------
# ACTION: CORE WATCHER & UPLOADER
#   One loop in the watcher process owns the upload queue and every running gotohp
#   process (like Update-UploadPool in WatchAndUpload.ps1). It starts up to UPLOAD_JOBS
#   uploads at once, groups small files into batches when a backlog is waiting, samples
#   each gotohp's read counter for real progress, draws the live panel and writes
#   watcher_state.json for `status`.
# ---------------------------------------------------------------------
BATCH_MAX=20                          # files per gotohp process when a backlog is queued
BATCH_FILE_MAX_BYTES=$((50 * 1048576)) # larger files are always uploaded on their own
READY_TIMEOUT_SECS=90                 # how long a growing/locked file may wait before the retry queue
MAX_RETRY=3
BAR_WIDTH=14
STATE_FILE="$SCRIPT_DIR/watcher_state.json"
TICK_TIMEOUT=1
if [ "${BASH_VERSINFO[0]:-3}" -ge 4 ]; then
    TICK_TIMEOUT=0.25
fi

# Upload queue (parallel arrays, consumed from Q_HEAD)
Q_PATH=(); Q_PRE=(); Q_LEN=(); Q_NB=(); Q_FIRST=(); Q_PREV=()
Q_HEAD=0
Q_N=0
# Running jobs, one per slot 0..UPLOAD_JOBS-1 (J_PID empty = free slot). Per-file lists are
# joined with the unit separator, each followed by one.
J_PID=(); J_PATHS=(); J_UPATHS=(); J_LENS=(); J_TICKS=(); J_TMPS=(); J_N=(); J_NAME=()
J_BYTES=(); J_START=(); J_TIMEOUT=(); J_EST=(); J_READ=(); J_SENT=(); J_LASTSENT=(); J_LASTT=()
J_SPEED=(); J_PHASE=(); J_REAL=(); J_TIMEDOUT=()
# Totals for the current burst of uploads (reset when a new burst starts after an idle period)
ST_QUEUED_FILES=0; ST_QUEUED_BYTES=0; ST_DONE_FILES=0; ST_DONE_BYTES=0
ST_UPLOADED=0; ST_UPLOADED_BYTES=0; ST_ALREADY=0; ST_FAILED=0
WATCHER_PHASE="starting"
WATCHER_STARTED_AT=""
SCAN_ACTIVE=0; SCAN_CHECKED=0; SCAN_NEW=0
PANEL_MODE=""; PANEL_LINES=0; PANEL_WIDTH=100
LAST_RENDER_MS=0; LAST_PLAIN_MS=0; LAST_STATE_MS=0
EVENT_FD_OPEN=0
RUN_DIR=""
GOTOHP_CMD=()
IO_COUNTERS=""
NOW_MS=0

# Kill a process and all its descendants
kill_tree() {
    local pid="$1" sig="${2:-TERM}" child
    [ -n "$pid" ] || return 0
    for child in $(pgrep -P "$pid" 2>/dev/null); do
        kill_tree "$child" "$sig"
    done
    kill -"$sig" "$pid" 2>/dev/null || true
}

# Milliseconds since the epoch in NOW_MS (no fork on bash 5)
now_ms() {
    if [ -n "${EPOCHREALTIME:-}" ]; then
        local s="${EPOCHREALTIME%[.,]*}" f="${EPOCHREALTIME#*[.,]}000"
        NOW_MS=$(( s * 1000 + 10#${f:0:3} ))
    else
        NOW_MS=$(( $(date +%s) * 1000 ))
    fi
}

# Human-readable size in FMT_BYTES
fmt_bytes() {
    local b="${1:-0}"
    [[ "$b" =~ ^[0-9]+$ ]] || b=0
    if [ "$b" -ge 1073741824 ]; then
        printf -v FMT_BYTES '%d.%02d GB' $((b / 1073741824)) $(( (b % 1073741824) * 100 / 1073741824 ))
    elif [ "$b" -ge 1048576 ]; then
        printf -v FMT_BYTES '%d.%d MB' $((b / 1048576)) $(( (b % 1048576) * 10 / 1048576 ))
    else
        printf -v FMT_BYTES '%d KB' $(( (b + 512) / 1024 ))
    fi
}

# "~1h 2m left" style text in FMT_ETA
fmt_eta() {
    local s="${1:-0}"
    [[ "$s" =~ ^[0-9]+$ ]] || s=0
    if [ "$s" -ge 3600 ]; then
        FMT_ETA="~$((s / 3600))h $(( (s % 3600) / 60 ))m left"
    elif [ "$s" -ge 60 ]; then
        FMT_ETA="~$((s / 60))m $((s % 60))s left"
    elif [ "$s" -gt 0 ]; then
        FMT_ETA="~${s}s left"
    else
        FMT_ETA="finishing..."
    fi
}

# One-fork file facts: FS_SIZE and FS_MTIME (whole seconds)
file_stat() {
    local out
    out="$(stat -c '%s %Y' "$1" 2>/dev/null || stat -f '%z %m' "$1" 2>/dev/null)" || return 1
    [ -n "$out" ] || return 1
    FS_SIZE="${out%% *}"
    FS_MTIME="${out##* }"
    [[ "$FS_SIZE" =~ ^[0-9]+$ ]] && [[ "$FS_MTIME" =~ ^[0-9]+$ ]]
}

# Total bytes a process has read so far (rchar: every read, cached or not), in PROC_RCHAR.
# Linux only; macOS has no cheap per-process counter, so progress is estimated there.
proc_rchar() {
    local k v
    PROC_RCHAR=-1
    [ -r "/proc/$1/io" ] || return 1
    while read -r k v; do
        if [ "$k" = "rchar:" ]; then
            PROC_RCHAR="$v"
            return 0
        fi
    done < "/proc/$1/io" 2>/dev/null
    return 1
}

io_counters_available() {
    if [ -z "$IO_COUNTERS" ]; then
        IO_COUNTERS=0
        [ -r /proc/self/io ] && IO_COUNTERS=1
    fi
    [ "$IO_COUNTERS" -eq 1 ]
}

# Cheap filters before queueing (same rules as the scan)
is_upload_candidate() {
    local fpath="$1"
    [ -L "$fpath" ] && return 1
    [ -f "$fpath" ] || return 1
    case "$fpath" in
        */Modules/*) return 1 ;;
        *.db|*.db-wal|*.db-shm|*.config|*.tmp|*.crdownload|*.part) return 1 ;;
    esac
    is_media_file "$fpath"
}

# For scan results decided before the upload started: was PATH uploaded since,
# with this size and last-modified time?
is_recorded_unchanged() {
    local fpath="$1" fsize="${2:-0}" ticks escaped_path count
    ticks="$(get_file_ticks "$fpath" 2>/dev/null || true)"
    [[ "$ticks" =~ ^[0-9]+$ ]] || return 1
    [[ "$fsize" =~ ^[0-9]+$ ]] || return 1
    escaped_path="$(escape_sqlite_literal "$fpath")"
    count="$(db_sql "SELECT COUNT(*) FROM uploads WHERE path = '$escaped_path' AND file_size = $fsize AND last_write_ticks = $ticks;" 2>/dev/null || echo 0)"
    [ "${count:-0}" -gt 0 ] 2>/dev/null
}

# ---- JSON (gotohp's --no-tui summary and the state file) ----------------
# Flattens the JSON object found in stdin into "key.path<US>value" lines,
# e.g. "results.0.path<US>/x.jpg". No jq needed.
JSON_FLATTEN_AWK='
function out(v,   p, k) {
    p = ""
    for (k = 1; k <= d; k++) p = (k == 1 ? key[k] : p "." key[k])
    print p US v
}
function hex(h,   i, c, r) {
    r = 0; h = tolower(h)
    for (i = 1; i <= 4; i++) {
        c = index("0123456789abcdef", substr(h, i, 1))
        if (c == 0) return -1
        r = r * 16 + c - 1
    }
    return r
}
BEGIN { RS = "\001"; US = "\037" }
{ doc = doc $0 }
END {
    s = doc; st = index(s, "{")
    if (st == 0) exit
    n = length(s); d = 0; i = st
    while (i <= n) {
        c = substr(s, i, 1)
        if (c == "{") { d++; typ[d] = "o"; wantkey[d] = 1; key[d] = ""; i++; continue }
        if (c == "[") { d++; typ[d] = "a"; idx[d] = 0; key[d] = "0"; i++; continue }
        if (c == "}" || c == "]") { d--; i++; if (d <= 0) break; continue }
        if (c == ",") {
            if (typ[d] == "a") { idx[d]++; key[d] = idx[d] } else wantkey[d] = 1
            i++; continue
        }
        if (c == "\"") {
            i++; v = ""
            while (i <= n) {
                c = substr(s, i, 1)
                if (c == "\\") {
                    e = substr(s, i + 1, 1)
                    if (e == "n" || e == "r" || e == "t") v = v " "
                    else if (e == "u") {
                        h = substr(s, i + 2, 4); cp = hex(h)
                        if (cp >= 32 && cp < 127) v = v sprintf("%c", cp)
                        else if (cp >= 0 && cp < 32) v = v " "
                        else v = v "\\u" h
                        i += 4
                    } else if (e != "b" && e != "f") v = v e
                    i += 2; continue
                }
                if (c == "\"") { i++; break }
                v = v c; i++
            }
            if (typ[d] == "o" && wantkey[d]) { key[d] = v; wantkey[d] = 0 } else out(v)
            continue
        }
        if (c ~ /[-0-9a-zA-Z.+]/) {
            j = i
            while (j <= n && substr(s, j, 1) ~ /[-0-9a-zA-Z.+]/) j++
            out(substr(s, i, j - i)); i = j; continue
        }
        i++
    }
}'

json_flatten() {
    awk "$JSON_FLATTEN_AWK"
}

# gotohp per-file results from its JSON on stdin, one line per path:
# PATH<US>success<US>mediaKey<US>error<US>skipCode<US>skipReason
gotohp_results() {
    json_flatten | awk '
        BEGIN { FS = US = "\037" }
        {
            k = $1; v = substr($0, length($1) + 2)
            if (k !~ /^results\.[0-9]+\./) next
            split(k, parts, "."); r = parts[2]; f = parts[3]
            if (!(r in seen)) { seen[r] = 1; order[++cnt] = r }
            if (f == "paths") { np[r]++; pp[r, np[r]] = v } else val[r, f] = v
        }
        END {
            for (i = 1; i <= cnt; i++) {
                r = order[i]
                rest = US val[r, "success"] US val[r, "mediaKey"] US val[r, "error"] US val[r, "skipCode"] US val[r, "skipReason"]
                if (val[r, "path"] != "") print val[r, "path"] rest
                for (j = 1; j <= np[r]; j++) if (pp[r, j] != val[r, "path"]) print pp[r, j] rest
            }
        }'
}

json_escape() {
    local s="$1"
    s="${s//\\/\\\\}"
    s="${s//\"/\\\"}"
    s="${s//$'\t'/\\t}"
    s="${s//$'\n'/\\n}"
    s="${s//$'\r'/\\r}"
    JE="$s"
}

# Local time in ISO 8601 with a "+01:00" offset, in ISO_NOW
iso_now() {
    local t
    if [ "${BASH_VERSINFO[0]:-3}" -ge 5 ] || { [ "${BASH_VERSINFO[0]:-3}" -eq 4 ] && [ "${BASH_VERSINFO[1]:-0}" -ge 2 ]; }; then
        printf -v t '%(%Y-%m-%dT%H:%M:%S%z)T' -1
    else
        t="$(date '+%Y-%m-%dT%H:%M:%S%z')"
    fi
    ISO_NOW="${t:0:${#t}-2}:${t:${#t}-2}"
}

# ---- Queue ------------------------------------------------------------
queue_waiting() { QW=$((Q_N - Q_HEAD)); }

queue_contains() {
    local i
    for ((i = Q_HEAD; i < Q_N; i++)); do
        [ "${Q_PATH[$i]}" = "$1" ] && return 0
    done
    return 1
}

# Move the head entry to the back of the queue
queue_rotate() {
    local h="$Q_HEAD"
    Q_PATH[Q_N]="${Q_PATH[$h]}"; Q_PRE[Q_N]="${Q_PRE[$h]}"; Q_LEN[Q_N]="${Q_LEN[$h]}"
    Q_NB[Q_N]="${Q_NB[$h]}"; Q_FIRST[Q_N]="${Q_FIRST[$h]}"; Q_PREV[Q_N]="${Q_PREV[$h]}"
    Q_N=$((Q_N + 1))
    Q_HEAD=$((Q_HEAD + 1))
}

# Drop consumed entries once they make up most of the arrays
queue_compact() {
    [ "$Q_HEAD" -ge 1000 ] || return 0
    [ $((Q_HEAD * 2)) -ge "$Q_N" ] || return 0
    if [ "$Q_HEAD" -ge "$Q_N" ]; then
        Q_PATH=(); Q_PRE=(); Q_LEN=(); Q_NB=(); Q_FIRST=(); Q_PREV=()
    else
        Q_PATH=("${Q_PATH[@]:Q_HEAD}"); Q_PRE=("${Q_PRE[@]:Q_HEAD}"); Q_LEN=("${Q_LEN[@]:Q_HEAD}")
        Q_NB=("${Q_NB[@]:Q_HEAD}"); Q_FIRST=("${Q_FIRST[@]:Q_HEAD}"); Q_PREV=("${Q_PREV[@]:Q_HEAD}")
    fi
    Q_N=$((Q_N - Q_HEAD))
    Q_HEAD=0
}

stats_reset() {
    ST_QUEUED_FILES=0; ST_QUEUED_BYTES=0; ST_DONE_FILES=0; ST_DONE_BYTES=0
    ST_UPLOADED=0; ST_UPLOADED_BYTES=0; ST_ALREADY=0; ST_FAILED=0
}

# Number of running jobs in ACTIVE_JOBS
pool_count() {
    local s
    ACTIVE_JOBS=0
    for ((s = 0; s < UPLOAD_JOBS; s++)); do
        [ -n "${J_PID[$s]:-}" ] && ACTIVE_JOBS=$((ACTIVE_JOBS + 1))
    done
}

pool_busy() {
    pool_count
    [ "$ACTIVE_JOBS" -gt 0 ] || [ "$Q_HEAD" -lt "$Q_N" ]
}

path_in_flight() {
    local s
    for ((s = 0; s < UPLOAD_JOBS; s++)); do
        [ -n "${J_PID[$s]:-}" ] || continue
        case "$US${J_PATHS[$s]}" in *"$US$1$US"*) return 0 ;; esac
    done
    return 1
}

# Every queued or uploading path, one per line
pool_dump_paths() {
    local s
    if [ "$Q_HEAD" -lt "$Q_N" ]; then
        printf '%s\n' "${Q_PATH[@]:Q_HEAD}"
    fi
    for ((s = 0; s < UPLOAD_JOBS; s++)); do
        [ -n "${J_PID[$s]:-}" ] || continue
        printf '%s' "${J_PATHS[$s]}" | tr '\037' '\n'
    done
}

# Queue PATH (file or folder) for upload; never blocks.
# "prechecked": the batched scan already decided the file needs uploading (SIZE optional).
request_upload() {
    local fpath="$1" pre="${2:-}" len="${3:-}"
    if [ -d "$fpath" ] && [ ! -L "$fpath" ]; then
        # Subfolder added or moved into watched directory (Issue #13)
        local sub_file
        while IFS= read -r -d '' sub_file; do
            request_upload "$sub_file"
        done < <(find "$fpath" -type f -print0 2>/dev/null)
        return 0
    fi
    if [ "$pre" != "prechecked" ]; then
        is_upload_candidate "$fpath" || return 0
        path_in_flight "$fpath" && return 0
        queue_contains "$fpath" && return 0
    fi
    # A new burst after an idle period starts fresh totals for the backlog line
    if [ "$SCAN_ACTIVE" -eq 0 ] && ! pool_busy; then
        stats_reset
    fi
    if ! [[ "$len" =~ ^[0-9]+$ ]]; then
        len=0
        file_stat "$fpath" && len="$FS_SIZE"
    fi
    Q_PATH[Q_N]="$fpath"; Q_PRE[Q_N]="$pre"; Q_LEN[Q_N]="$len"
    Q_NB[Q_N]=0; Q_FIRST[Q_N]=0; Q_PREV[Q_N]=-1
    Q_N=$((Q_N + 1))
    ST_QUEUED_FILES=$((ST_QUEUED_FILES + 1))
    ST_QUEUED_BYTES=$((ST_QUEUED_BYTES + len))
}

# ---- Readiness (non-blocking, like Get-FileReadiness) --------------------
# Is a writer holding FILE open? (recordings, downloads in progress)
file_locked() {
    if command -v lsof >/dev/null 2>&1; then
        lsof -F a -- "$1" 2>/dev/null | grep -q '^a[wu]'
    elif command -v fuser >/dev/null 2>&1; then
        fuser -s "$1" 2>/dev/null
    else
        return 1
    fi
}

# Probes queue entry I: PROBE is READY, WAIT or NOT_FOUND. A file is ready when it is
# non-empty, not growing (unchanged since the previous probe or untouched for 10s+) and,
# if it changed in the last minute, not held open by a writer.
probe_ready() {
    local i="$1" p="${Q_PATH[$1]}" now_s age
    if ! file_stat "$p"; then
        PROBE="NOT_FOUND"
        return
    fi
    if [ "$FS_SIZE" -le 0 ]; then
        PROBE="WAIT"
        return
    fi
    now_s=$((NOW_MS / 1000))
    age=$((now_s - FS_MTIME))
    if [ "$age" -lt 10 ] && [ "${Q_PREV[$i]}" != "$FS_SIZE" ]; then
        Q_PREV[$i]="$FS_SIZE"
        PROBE="WAIT"
        return
    fi
    if [ "$age" -lt 60 ] && file_locked "$p"; then
        Q_PREV[$i]="$FS_SIZE"
        PROBE="WAIT"
        return
    fi
    PROBE="READY"
}

# Checks queue entry I and prepares it: returns 0 (ready: E_* set), 1 (drop) or 2 (probe later)
prepare_entry() {
    local i="$1" p="${Q_PATH[$1]}"
    E_TMP=""
    case "$p" in */Modules/*) return 1 ;; esac
    if [ -L "$p" ]; then
        return 1
    fi
    if [ ! -f "$p" ]; then
        remove_retry "$p"
        return 1
    fi
    path_in_flight "$p" && return 1

    probe_ready "$i"
    if [ "$PROBE" = "NOT_FOUND" ]; then
        remove_retry "$p"
        return 1
    fi
    if [ "$PROBE" = "WAIT" ]; then
        [ "${Q_FIRST[$i]}" -eq 0 ] && Q_FIRST[$i]="$NOW_MS"
        if [ $(( (NOW_MS - Q_FIRST[i]) / 1000 )) -lt "$READY_TIMEOUT_SECS" ]; then
            return 2
        fi
        local prev
        prev="$(retry_attempts "$p")"
        write_log "File still downloading or locked (${p##*/}) - remaining in queue for completion." "WARN"
        save_retry "$p" "$prev"
        return 1
    fi

    if [ "${Q_PRE[$i]}" = "prechecked" ]; then
        is_recorded_unchanged "$p" "$FS_SIZE" && return 1
    else
        is_uploaded "$p" "${p##*/}" "$FS_SIZE" && return 1
        is_permanently_failed "$p" "$FS_SIZE" && return 1
    fi

    E_PATH="$p"
    E_UPATH="$p"
    E_LEN="$FS_SIZE"
    E_TICKS="$(get_file_ticks "$p" 2>/dev/null || true)"
    # JFIF is plain JPEG, but gotohp/Google Photos reject the extension: upload a .jpg copy
    case "${p##*.}" in
        [jJ][fF][iI][fF])
            E_TMP="$(mktemp -d "${TMPDIR:-/tmp}/gotohp_jfif_XXXXXX")" || return 1
            local base="${p##*/}"
            E_UPATH="$E_TMP/${base%.*}.jpg"
            if ! cp -p "$p" "$E_UPATH" 2>/dev/null; then
                write_log "Could not prepare JPEG copy of $base" "ERROR"
                rm -rf "$E_TMP" 2>/dev/null
                return 1
            fi
            ;;
    esac
    return 0
}

# ---- Jobs -------------------------------------------------------------
# Resolves and verifies the gotohp binary once for the upload loop
pool_init_gotohp() {
    local bin
    bin="$(get_gotohp_bin)"
    [ -n "$bin" ] || return 1
    verify_binary "$bin" >/dev/null 2>&1 || return 2
    GOTOHP_CMD=("$bin")
    if [ -f "$SCRIPT_DIR/gotohp.config" ]; then
        GOTOHP_CMD+=("--config" "$SCRIPT_DIR/gotohp.config")
    fi
    return 0
}

pool_run_dir() {
    if [ -z "$RUN_DIR" ] || [ ! -d "$RUN_DIR" ]; then
        RUN_DIR="$(mktemp -d "${TMPDIR:-/tmp}/gotohp_run_XXXXXX")"
    fi
}

# Launches one gotohp process in slot S for the prepared batch B_*
job_start() {
    local s="$1" n="${#B_PATHS[@]}" total=0 k joined
    for ((k = 0; k < n; k++)); do
        total=$((total + B_LENS[k]))
    done
    pool_run_dir

    # During a large backlog the panel already shows what is being uploaded; only
    # announce individual files when the watcher picks up something new
    if [ "$ST_QUEUED_FILES" -le "$UPLOAD_JOBS" ] && [ "$n" -eq 1 ]; then
        fmt_bytes "${B_LENS[0]}"
        say_plain "[$(date '+%H:%M:%S')] Detected  : ${B_PATHS[0]##*/} ($FMT_BYTES)"
        say_plain "             Path      : ${B_PATHS[0]}"
    fi

    local args=(upload --no-tui)
    if [ "$n" -gt 1 ]; then
        # Concurrency comes from the pool's parallel processes; keep each batch sequential
        args+=(--threads 1)
    fi
    if [ -n "${ALBUM_NAME:-}" ]; then
        args+=(--album "$ALBUM_NAME")
    fi
    "${GOTOHP_CMD[@]}" "${args[@]}" "${B_UPATHS[@]}" > "$RUN_DIR/job$s.out" 2> "$RUN_DIR/job$s.err" < /dev/null &
    J_PID[s]=$!

    printf -v joined "%s$US" "${B_PATHS[@]}"; J_PATHS[s]="$joined"
    printf -v joined "%s$US" "${B_UPATHS[@]}"; J_UPATHS[s]="$joined"
    printf -v joined "%s$US" "${B_LENS[@]}"; J_LENS[s]="$joined"
    printf -v joined "%s$US" "${B_TICKS[@]}"; J_TICKS[s]="$joined"
    printf -v joined "%s$US" "${B_TMPS[@]}"; J_TMPS[s]="$joined"
    J_N[s]="$n"
    if [ "$n" -eq 1 ]; then
        J_NAME[s]="${B_PATHS[0]##*/}"
    else
        J_NAME[s]="batch of $n"
    fi
    now_ms
    J_BYTES[s]="$total"; J_START[s]="$NOW_MS"; J_LASTT[s]="$NOW_MS"
    J_READ[s]=0; J_SENT[s]=0; J_LASTSENT[s]=0; J_SPEED[s]=0
    J_PHASE[s]="checking"; J_REAL[s]=0; J_TIMEDOUT[s]=0

    local timeout_s=0 t
    for ((k = 0; k < n; k++)); do
        t=$(( B_LENS[k] / 51200 ))
        [ "$t" -lt 600 ] && t=600
        timeout_s=$((timeout_s + t))
    done
    J_TIMEOUT[s]=$((timeout_s * 1000))

    # Estimated speed for the fallback progress; parallel uploads share the link
    local est
    if [ "$total" -gt 1073741824 ]; then
        est=2097152
    elif [ "${LAST_UPLOAD_SPEED:-0}" -gt 0 ]; then
        est="$LAST_UPLOAD_SPEED"
    else
        est=3145728
    fi
    pool_count
    est=$(( est / ACTIVE_JOBS ))
    [ "$est" -lt 1 ] && est=1
    J_EST[s]=$(( total * 1000 / est ))
    [ "${J_EST[s]}" -lt 3000 ] && J_EST[s]=3000
}

# Updates slot S's progress. gotohp reads each file twice: once to hash it (checked
# against the library), then again while sending it, in step with the network. So
# for a job of B bytes:  read <= B -> "checking",  B < read < 2B -> "uploading" with
# sent ~ read - B,  read >= 2B -> "finishing". A file already in the library is read once.
job_sample() {
    local s="$1" total="${J_BYTES[$1]}"
    [ "$total" -lt 1 ] && total=1
    now_ms
    if io_counters_available && proc_rchar "${J_PID[$s]}"; then
        [ "$PROC_RCHAR" -gt "${J_READ[$s]}" ] && J_READ[s]="$PROC_RCHAR"
        local read="${J_READ[$s]}" sent dt rate
        sent=$((read - total))
        [ "$sent" -lt 0 ] && sent=0
        [ "$sent" -gt "$total" ] && sent="$total"
        dt=$((NOW_MS - J_LASTT[s]))
        if [ "$dt" -ge 500 ]; then
            rate=$(( (sent - J_LASTSENT[s]) * 1000 / dt ))
            [ "$rate" -lt 0 ] && rate=0
            if [ "${J_SPEED[$s]}" -le 0 ]; then
                J_SPEED[s]="$rate"
            else
                J_SPEED[s]=$(( (J_SPEED[s] * 6 + rate * 4) / 10 ))
            fi
            J_LASTSENT[s]="$sent"
            J_LASTT[s]="$NOW_MS"
        fi
        J_SENT[s]="$sent"
        if [ "$read" -lt "$total" ]; then
            J_PHASE[s]="checking"
        elif [ "$sent" -ge "$total" ]; then
            J_PHASE[s]="finishing"
        else
            J_PHASE[s]="uploading"
        fi
        J_REAL[s]=1
        return
    fi
    # Counter gone (process just exited) after real samples: keep the last values
    [ "${J_REAL[$s]}" -eq 1 ] && return

    # Fallback (macOS): adaptive estimate, monotonic, never stalls below 99%
    local el=$((NOW_MS - J_START[s])) est="${J_EST[$s]}" r over denom x e
    if [ "$el" -lt "$est" ]; then
        r=$(( el * 900 / est ))
        [ "$r" -lt 10 ] && r=10
    else
        over=$((el - est))
        denom="$est"
        [ "$denom" -lt 30000 ] && denom=30000
        x=$(( over * 1000 / denom ))
        e=$(( 1000000000 / (1000000 + x * 1000 + x * x / 2) ))   # ~ 1000 * exp(-x/1000)
        r=$(( 900 + 90 * (1000 - e) / 1000 ))
    fi
    [ "$r" -gt 990 ] && r=990
    J_SENT[s]=$(( total * r / 1000 ))
    if [ "$el" -gt 800 ]; then
        J_SPEED[s]=$(( J_SENT[s] * 1000 / el ))
    else
        J_SPEED[s]=0
    fi
    if [ "$r" -ge 990 ]; then
        J_PHASE[s]="finishing"
    else
        J_PHASE[s]="uploading"
    fi
}

retry_attempts() {
    local escaped a
    escaped="$(escape_sqlite_literal "$1")"
    a="$(db_sql "SELECT attempts FROM retry_queue WHERE path = '$escaped';" 2>/dev/null || true)"
    [[ "$a" =~ ^[0-9]+$ ]] || a=0
    echo "$a"
}

# Handles slot S after its gotohp process exited (or timed out)
job_complete() {
    local s="$1" pid="${J_PID[$1]}" code=0
    wait "$pid" 2>/dev/null || code=$?
    local timed_out="${J_TIMEDOUT[$s]}"
    [ "$timed_out" -eq 1 ] && code=124
    now_ms
    local dur_ms=$((NOW_MS - J_START[s]))
    [ "$dur_ms" -lt 1 ] && dur_ms=1
    local stdout="" stderr=""
    stdout="$(cat "$RUN_DIR/job$s.out" 2>/dev/null)"
    stderr="$(cat "$RUN_DIR/job$s.err" 2>/dev/null)"

    local results=() line
    while IFS= read -r line; do
        results+=("$line")
    done < <(printf '%s' "$stdout" | gotohp_results)

    # A file already in the library is read once (hash) and never sent: tell the user so
    local already=0 total="${J_BYTES[$s]}"
    if [ "${J_REAL[$s]}" -eq 1 ] && [ "$total" -gt 0 ] && [ $((J_READ[s] * 2)) -lt $((total * 3)) ]; then
        already=1
    fi

    # Whole-output interpretation, used when gotohp gives no per-file result for a single file
    local mkey cli_err explicit=0
    mkey="$(printf '%s' "$stdout" | grep -o '"mediaKey": *"[^"]*"' | head -n1 | cut -d'"' -f4)"
    cli_err="$(printf '%s' "$stdout" | grep -o '"error": *"[^"]*"' | head -n1 | cut -d'"' -f4)"
    [ -z "$cli_err" ] && cli_err="$(printf '%s' "$stdout" | grep -o '"message": *"[^"]*"' | head -n1 | cut -d'"' -f4)"
    if [ -z "$cli_err" ] && [ -n "$stderr" ]; then
        cli_err="$(printf '%s' "$stderr" | tr '\n' ' ' | sed 's/^ *//; s/ *$//')"
    fi
    if printf '%s' "$stdout" | grep -q '"success": *true' || [ -n "$mkey" ]; then
        explicit=1
    fi

    local paths=() upaths=() lens=() ticks=() tmps=()
    IFS="$US" read -r -d '' -a paths < <(printf '%s' "${J_PATHS[$s]}")
    IFS="$US" read -r -d '' -a upaths < <(printf '%s' "${J_UPATHS[$s]}")
    IFS="$US" read -r -d '' -a lens < <(printf '%s' "${J_LENS[$s]}")
    IFS="$US" read -r -d '' -a ticks < <(printf '%s' "${J_TICKS[$s]}" | sed "s/$US$US/${US}-$US/g; s/^$US/-$US/")
    IFS="$US" read -r -d '' -a tmps < <(printf '%s' "${J_TMPS[$s]}" | sed "s/$US$US/${US}-$US/g; s/^$US/-$US/")
    local n="${J_N[$s]}" k ok_count=0
    local secs_text
    printf -v secs_text '%d.%d' $((dur_ms / 1000)) $(( (dur_ms % 1000) / 100 ))

    for ((k = 0; k < n; k++)); do
        local p="${paths[$k]}" up="${upaths[$k]}" len="${lens[$k]:-0}" tk="${ticks[$k]:-}" name
        [ "$tk" = "-" ] && tk=""
        name="${p##*/}"
        local found=0 success=0 key="" err="" skip="" r f
        if [ "$timed_out" -eq 0 ]; then
            for r in "${results[@]+"${results[@]}"}"; do
                if [ "${r%%"$US"*}" = "$up" ]; then
                    found=1
                    local fields=()
                    IFS="$US" read -r -d '' -a fields < <(printf '%s%s' "$r" "$US")
                    key="${fields[2]:-}"
                    err="${fields[3]:-}"
                    if [ "${fields[1]:-}" = "true" ] && [ -z "$err" ]; then
                        success=1
                    elif [ -n "${fields[4]:-}" ]; then
                        skip="${fields[4]}"
                        [ -n "${fields[5]:-}" ] && skip="$skip: ${fields[5]}"
                    fi
                    break
                fi
            done
        fi
        if [ "$found" -eq 0 ]; then
            if [ "$n" -eq 1 ]; then
                key="$mkey"
                err="$cli_err"
                if [ "$code" -eq 0 ] && [ "$timed_out" -eq 0 ] && [ -z "$cli_err" ] && [ "$explicit" -eq 1 ]; then
                    success=1
                fi
            elif [ "$timed_out" -eq 1 ]; then
                err="batch timed out"
            elif [ -n "$cli_err" ]; then
                err="$cli_err"
            else
                err="no result reported by gotohp"
            fi
        fi

        ST_DONE_FILES=$((ST_DONE_FILES + 1))
        ST_DONE_BYTES=$((ST_DONE_BYTES + len))
        fmt_bytes "$len"
        local size_text="$FMT_BYTES"

        if [ "$success" -eq 1 ]; then
            ok_count=$((ok_count + 1))
            if [ "$already" -eq 1 ]; then
                ST_ALREADY=$((ST_ALREADY + 1))
                write_log "ALREADY IN LIBRARY | $name ($size_text) - recorded, nothing sent" "OK"
            else
                ST_UPLOADED=$((ST_UPLOADED + 1))
                ST_UPLOADED_BYTES=$((ST_UPLOADED_BYTES + len))
                if [ "$n" -eq 1 ]; then
                    fmt_bytes $(( len * 1000 / dur_ms ))
                    write_log "SUCCESS | $name ($size_text in ${secs_text}s, $FMT_BYTES/s)" "OK"
                else
                    write_log "SUCCESS | $name ($size_text, batch)" "OK"
                fi
            fi
            local changed=0
            if [ "$DELETE_FROM_HOST" -eq 1 ] && [ -f "$p" ]; then
                local cur_ticks=""
                cur_ticks="$(get_file_ticks "$p" 2>/dev/null || true)"
                if ! file_stat "$p" || [ "$FS_SIZE" != "$len" ] || [ -z "$tk" ] || [ "$cur_ticks" != "$tk" ]; then
                    changed=1
                fi
            fi
            if [ "$changed" -eq 1 ]; then
                write_log "Source changed during upload; keeping local file and queueing it again: $name" "WARN"
                save_retry "$p" 0
            else
                save_upload "$p" "$key" "$name" "$len" "$tk"
                if [ "$DELETE_FROM_HOST" -eq 1 ] && [ -f "$p" ]; then
                    if rm -f -- "$p"; then
                        write_log "Deleted source after successful upload: $name" "OK"
                    else
                        write_log "Failed to delete uploaded source: $p" "ERROR"
                    fi
                fi
            fi
            continue
        fi

        ST_FAILED=$((ST_FAILED + 1))
        if [ -n "$skip" ]; then
            # gotohp deliberately refused the file: retrying will not help until it changes
            write_log "SKIPPED by gotohp: $name ($skip) - not retried unless the file changes" "WARN"
            save_permanent_failure "$p" "$len" "$tk" "$skip"
            remove_retry "$p"
            continue
        fi
        if [ "$timed_out" -eq 1 ]; then
            write_log "TIMEOUT | Upload exceeded $((J_TIMEOUT[s] / 1000))s threshold: $name" "ERROR"
        elif [ -n "$err" ]; then
            write_log "CLI error for $name: $err" "WARN"
        fi
        local attempts
        attempts=$(( $(retry_attempts "$p") + 1 ))
        if [ "$attempts" -ge "$MAX_RETRY" ]; then
            write_log "GAVE UP after $attempts upload attempts: $name - not retried unless the file changes" "ERROR"
            local reason="$err"
            [ -z "$reason" ] && reason="upload failed $attempts times"
            save_permanent_failure "$p" "$len" "$tk" "$reason"
            remove_retry "$p"
        else
            local suffix=""
            [ -n "$err" ] && suffix=" ($err)"
            write_log "FAILED upload$suffix (attempt $attempts/$MAX_RETRY) - queued for retry: $name" "WARN"
            save_retry "$p" "$attempts"
        fi
    done

    # Per-stream speed scaled by concurrency approximates total link throughput
    if [ "$ok_count" -gt 0 ] && [ "$dur_ms" -ge 1000 ] && [ "$total" -ge 1048576 ]; then
        pool_count
        local spd=$(( total * 1000 * ACTIVE_JOBS / dur_ms ))
        local cur="${LAST_UPLOAD_SPEED:-0}"
        [ "$cur" -le 0 ] && cur=3145728
        LAST_UPLOAD_SPEED=$(( (cur * 4 + spd * 6) / 10 ))
        [ "$LAST_UPLOAD_SPEED" -lt 204800 ] && LAST_UPLOAD_SPEED=204800
        [ "$LAST_UPLOAD_SPEED" -gt 209715200 ] && LAST_UPLOAD_SPEED=209715200
    fi

    for f in "${tmps[@]+"${tmps[@]}"}"; do
        [ -n "$f" ] && [ "$f" != "-" ] && rm -rf "$f" 2>/dev/null
    done
    rm -f "$RUN_DIR/job$s.out" "$RUN_DIR/job$s.err" 2>/dev/null
    if [ -f "$SCRIPT_DIR/gotohp.config" ]; then
        chmod 600 "$SCRIPT_DIR/gotohp.config" 2>/dev/null || true
    fi
    J_PID[s]=""
    J_PATHS[s]=""
}

# Reap finished or timed-out jobs, sample running ones
pool_poll_jobs() {
    local s
    for ((s = 0; s < UPLOAD_JOBS; s++)); do
        [ -n "${J_PID[$s]:-}" ] || continue
        if kill -0 "${J_PID[$s]}" 2>/dev/null; then
            now_ms
            if [ $((NOW_MS - J_START[s])) -ge "${J_TIMEOUT[$s]}" ]; then
                J_TIMEDOUT[s]=1
                kill_tree "${J_PID[$s]}" KILL
                job_complete "$s"
            else
                job_sample "$s"
            fi
        else
            job_complete "$s"
        fi
    done
}

# Start queued uploads up to the slot limit. When many files are waiting, small files
# are grouped so one gotohp process (one start-up and sign-in) handles several.
pool_fill() {
    [ "${#GOTOHP_CMD[@]}" -gt 0 ] || return 0
    now_ms
    local now="$NOW_MS" budget=$((Q_N - Q_HEAD)) s free
    while [ "$budget" -gt 0 ]; do
        free=""
        for ((s = 0; s < UPLOAD_JOBS; s++)); do
            if [ -z "${J_PID[$s]:-}" ]; then
                free="$s"
                break
            fi
        done
        [ -n "$free" ] || break
        local waiting=$((Q_N - Q_HEAD)) batch=1
        if [ "$waiting" -gt $((UPLOAD_JOBS * 2)) ]; then
            batch=$(( (waiting + UPLOAD_JOBS - 1) / UPLOAD_JOBS ))
            [ "$batch" -gt "$BATCH_MAX" ] && batch="$BATCH_MAX"
        fi
        B_PATHS=(); B_UPATHS=(); B_LENS=(); B_TICKS=(); B_TMPS=()
        while [ "${#B_PATHS[@]}" -lt "$batch" ] && [ "$budget" -gt 0 ] && [ "$Q_HEAD" -lt "$Q_N" ]; do
            local h="$Q_HEAD"
            if [ "${Q_NB[$h]}" -gt "$now" ]; then
                queue_rotate
                budget=$((budget - 1))
                continue
            fi
            # Large files always go alone so one video does not hold back a whole batch
            local large=0
            [ "${Q_LEN[$h]}" -ge "$BATCH_FILE_MAX_BYTES" ] && large=1
            if [ "$large" -eq 1 ] && [ "${#B_PATHS[@]}" -gt 0 ]; then
                break
            fi
            budget=$((budget - 1))
            local rc=0
            prepare_entry "$h" || rc=$?
            if [ "$rc" -eq 2 ]; then
                # Not ready yet: probe again in 2s without blocking other uploads
                Q_NB[h]=$((now + 2000))
                queue_rotate
                continue
            fi
            Q_HEAD=$((Q_HEAD + 1))
            if [ "$rc" -eq 0 ]; then
                B_PATHS+=("$E_PATH"); B_UPATHS+=("$E_UPATH"); B_LENS+=("$E_LEN")
                B_TICKS+=("$E_TICKS"); B_TMPS+=("$E_TMP")
                [ "$large" -eq 1 ] && break
            else
                # Dropped (already uploaded, vanished, still locked...): no longer part of the backlog
                ST_DONE_FILES=$((ST_DONE_FILES + 1))
                ST_DONE_BYTES=$((ST_DONE_BYTES + Q_LEN[h]))
            fi
        done
        if [ "${#B_PATHS[@]}" -gt 0 ]; then
            job_start "$free"
        fi
    done
    queue_compact
}

# ---- Live panel -------------------------------------------------------
panel_init() {
    if [ -t 1 ] && [ "${TERM:-dumb}" != "dumb" ]; then
        PANEL_MODE="tty"
        local w
        w="$(tput cols 2>/dev/null || echo "${COLUMNS:-100}")"
        [[ "$w" =~ ^[0-9]+$ ]] || w=100
        PANEL_WIDTH=$((w - 1))
        [ "$PANEL_WIDTH" -lt 40 ] && PANEL_WIDTH=40
    else
        PANEL_MODE="plain"
        PANEL_WIDTH=200
    fi
}

panel_clear() {
    [ "$PANEL_LINES" -gt 0 ] || return 0
    local i
    printf '\r\033[2K'
    for ((i = 1; i < PANEL_LINES; i++)); do
        printf '\033[1A\033[2K'
    done
    printf '\r'
    PANEL_LINES=0
}

# Permanent console output: clears the live panel first (say: with colour escapes)
say() {
    panel_clear
    echo -e "$@"
}

say_plain() {
    panel_clear
    printf '%s\n' "$*"
}

job_line() {
    local s="$1" total="${J_BYTES[$1]}" ratio filled bar="" i detail name
    [ "$total" -lt 1 ] && total=1
    ratio=$(( J_SENT[s] * 1000 / total ))
    [ "$ratio" -gt 1000 ] && ratio=1000
    filled=$(( ratio * BAR_WIDTH / 1000 ))
    for ((i = 0; i < BAR_WIDTH; i++)); do
        if [ "$i" -lt "$filled" ]; then bar="$bar#"; else bar="$bar-"; fi
    done
    case "${J_PHASE[$s]}" in
        checking) detail="checking library..." ;;
        finishing) detail="finishing..." ;;
        *)
            fmt_bytes "${J_SENT[$s]}"; detail="$FMT_BYTES / "
            fmt_bytes "$total"; detail="$detail$FMT_BYTES"
            if [ "${J_SPEED[$s]}" -gt 1024 ]; then
                fmt_bytes "${J_SPEED[$s]}"
                fmt_eta $(( (total - J_SENT[s]) / J_SPEED[s] ))
                detail="$detail  $FMT_BYTES/s  $FMT_ETA"
            fi
            ;;
    esac
    name="${J_NAME[$s]}"
    [ "${#name}" -gt 28 ] && name="${name:0:25}..."
    printf -v LINE '  [%s] %3d%%  %-28s  %s' "$bar" $((ratio / 10)) "$name" "$detail"
}

backlog_line() {
    local s sent=0 speed=0 done_bytes all left
    for ((s = 0; s < UPLOAD_JOBS; s++)); do
        [ -n "${J_PID[$s]:-}" ] || continue
        sent=$((sent + J_SENT[s]))
        [ "${J_SPEED[$s]}" -gt 0 ] && speed=$((speed + J_SPEED[s]))
    done
    done_bytes=$((ST_DONE_BYTES + sent))
    all="$ST_QUEUED_BYTES"
    [ "$done_bytes" -gt "$all" ] && all="$done_bytes"
    fmt_bytes "$done_bytes"
    LINE="  Uploading $ST_DONE_FILES of $ST_QUEUED_FILES files | $FMT_BYTES of "
    fmt_bytes "$all"
    LINE="$LINE$FMT_BYTES"
    left=$((all - done_bytes))
    if [ "$speed" -gt 1024 ] && [ "$left" -gt 0 ]; then
        fmt_eta $((left / speed))
        LINE="$LINE | $FMT_ETA"
    fi
    queue_waiting
    [ "$QW" -gt 0 ] && LINE="$LINE | $QW waiting"
    BACKLOG_SPEED="$speed"
}

# Lines of the live panel in P_LINES (empty when there is nothing to show)
panel_build() {
    local s
    P_LINES=()
    pool_count
    if [ "$SCAN_ACTIVE" -eq 1 ] && [ "$SCAN_CHECKED" -gt 0 ]; then
        P_LINES+=("  Scanning: $SCAN_CHECKED files checked, $SCAN_NEW new so far")
    fi
    if [ "$ST_QUEUED_FILES" -gt 1 ] && [ "$ACTIVE_JOBS" -gt 0 ]; then
        backlog_line
        P_LINES+=("$LINE")
    fi
    for ((s = 0; s < UPLOAD_JOBS; s++)); do
        [ -n "${J_PID[$s]:-}" ] || continue
        job_line "$s"
        P_LINES+=("$LINE")
    done
}

# Redraws the panel in place (TTY), or prints its first line every 15s (not a TTY)
panel_render() {
    [ -n "$PANEL_MODE" ] || return 0
    now_ms
    if [ "${1:-}" != "force" ] && [ $((NOW_MS - LAST_RENDER_MS)) -lt 250 ]; then
        return 0
    fi
    LAST_RENDER_MS="$NOW_MS"
    panel_build
    if [ "${#P_LINES[@]}" -eq 0 ]; then
        panel_clear
        return 0
    fi
    local i out=""
    for ((i = 0; i < ${#P_LINES[@]}; i++)); do
        if [ "${#P_LINES[$i]}" -gt "$PANEL_WIDTH" ]; then
            P_LINES[i]="${P_LINES[$i]:0:PANEL_WIDTH-3}..."
        fi
    done
    if [ "$PANEL_MODE" != "tty" ]; then
        if [ $((NOW_MS - LAST_PLAIN_MS)) -ge 15000 ]; then
            LAST_PLAIN_MS="$NOW_MS"
            printf '%s\n' "${P_LINES[0]}"
        fi
        return 0
    fi
    panel_clear
    for ((i = 0; i < ${#P_LINES[@]}; i++)); do
        [ "$i" -gt 0 ] && out="$out"$'\n'
        out="$out${P_LINES[$i]}"
    done
    printf '%s' "$out"
    PANEL_LINES="${#P_LINES[@]}"
}

# ---- Live state file (for `status`) -------------------------------------
# Same fields as Get-WatcherStateObject in WatchAndUpload.ps1; rewritten every 2s,
# atomically (temp file + mv) and readable by the owner only.
write_watcher_state() {
    [ -n "$WATCHER_STARTED_AT" ] || return 0
    now_ms
    if [ "${1:-}" != "force" ] && [ $((NOW_MS - LAST_STATE_MS)) -lt 2000 ]; then
        return 0
    fi
    LAST_STATE_MS="$NOW_MS"
    local s ups="" sent=0 speed=0 busy=false scan_active=false eta="null" left retries
    for ((s = 0; s < UPLOAD_JOBS; s++)); do
        [ -n "${J_PID[$s]:-}" ] || continue
        sent=$((sent + J_SENT[s]))
        [ "${J_SPEED[$s]}" -gt 0 ] && speed=$((speed + J_SPEED[s]))
        json_escape "${J_NAME[$s]}"
        [ -n "$ups" ] && ups="$ups,"
        ups="$ups{\"name\":\"$JE\",\"files\":${J_N[$s]},\"phase\":\"${J_PHASE[$s]}\",\"sent_bytes\":${J_SENT[$s]},\"total_bytes\":${J_BYTES[$s]},\"speed_bps\":${J_SPEED[$s]},\"elapsed_s\":$(( (NOW_MS - J_START[s]) / 1000 ))}"
    done
    pool_busy && busy=true
    [ "$SCAN_ACTIVE" -eq 1 ] && scan_active=true
    left=$((ST_QUEUED_BYTES - ST_DONE_BYTES - sent))
    [ "$left" -lt 0 ] && left=0
    if [ "$busy" = true ] && [ "$speed" -gt 1024 ] && [ "$left" -gt 0 ]; then
        eta=$((left / speed))
    fi
    retries="$(db_sql "SELECT COUNT(*) FROM retry_queue;" 2>/dev/null || echo 0)"
    [[ "$retries" =~ ^[0-9]+$ ]] || retries=0
    queue_waiting
    iso_now
    local json
    json="{\"pid\":$$,\"started_at\":\"$WATCHER_STARTED_AT\",\"updated_at\":\"$ISO_NOW\",\"phase\":\"$WATCHER_PHASE\","
    json="$json\"scan\":{\"active\":$scan_active,\"checked\":$SCAN_CHECKED,\"new\":$SCAN_NEW},"
    json="$json\"backlog\":{\"active\":$busy,\"queued_files\":$ST_QUEUED_FILES,\"done_files\":$ST_DONE_FILES,"
    json="$json\"queued_bytes\":$ST_QUEUED_BYTES,\"done_bytes\":$((ST_DONE_BYTES + sent)),\"uploaded\":$ST_UPLOADED,"
    json="$json\"already_in_library\":$ST_ALREADY,\"failed\":$ST_FAILED,\"waiting\":$QW,\"eta_s\":$eta},"
    json="$json\"uploads\":[$ups],\"retry_queue\":$retries,\"parallel_slots\":$UPLOAD_JOBS}"
    if printf '%s\n' "$json" > "$STATE_FILE.tmp" 2>/dev/null; then
        chmod 600 "$STATE_FILE.tmp" 2>/dev/null
        mv -f "$STATE_FILE.tmp" "$STATE_FILE" 2>/dev/null || rm -f "$STATE_FILE.tmp" 2>/dev/null
    fi
}

# ---- Loop -------------------------------------------------------------
# One step of the upload loop
pool_tick() {
    pool_poll_jobs
    pool_fill
    panel_render
    write_watcher_state
}

# Waits up to one tick for file events from the watcher and queues them
pool_wait_event() {
    if [ "$EVENT_FD_OPEN" -ne 1 ]; then
        sleep "$TICK_TIMEOUT"
        return 0
    fi
    local line n=0
    if IFS= read -r -t "$TICK_TIMEOUT" -u 7 line; then
        process_watch_event "$line"
        # Drain a burst (e.g. a folder copied in) without waiting a tick per file
        while [ "$n" -lt 500 ] && IFS= read -r -t 0.01 -u 7 line 2>/dev/null; do
            process_watch_event "$line"
            n=$((n + 1))
        done
    fi
}

process_watch_event() {
    [ -n "$1" ] || return 0
    request_upload "$1"
}

# Run the loop until every queued and running upload has finished
pool_drain() {
    pool_tick
    while pool_busy; do
        pool_wait_event
        pool_tick
    done
    panel_render force
}

# Synchronous single-path upload (kept for callers that need to wait for the result)
invoke_upload() {
    request_upload "$1"
    pool_drain
}

# Stop every running upload of this watcher
pool_stop_all() {
    local s f tmps=()
    for ((s = 0; s < UPLOAD_JOBS; s++)); do
        [ -n "${J_PID[$s]:-}" ] || continue
        kill_tree "${J_PID[$s]}" TERM
        IFS="$US" read -r -d '' -a tmps < <(printf '%s' "${J_TMPS[$s]:-}")
        for f in "${tmps[@]+"${tmps[@]}"}"; do
            [ -n "$f" ] && rm -rf "$f" 2>/dev/null
        done
        J_PID[s]=""
    done
}

# gotohp uploads started from this installation's binaries that are still running
# (e.g. after the watcher was killed): PIDs in INSTALL_UPLOAD_PIDS
find_install_uploads() {
    local pid cmd
    INSTALL_UPLOAD_PIDS=()
    for pid in $(pgrep -f "gotohp" 2>/dev/null); do
        [ "$pid" = "$$" ] && continue
        cmd="$(ps -o command= -p "$pid" 2>/dev/null)" || continue
        case "$cmd" in
            "$SCRIPT_DIR"/gotohp*" upload"*|*" $SCRIPT_DIR"/gotohp*" upload"*) INSTALL_UPLOAD_PIDS+=("$pid") ;;
        esac
    done
}

# ---------------------------------------------------------------------
# BATCHED MEDIA SCAN (startup sync + safety sweep)
#   1. One find lists size + mtime of every file; one sqlite3 call dumps the upload
#      history; awk joins them. Files whose path, size and timestamp match their record
#      are skipped without hashing.
#   2. Files that need a content check are hashed in parallel (xargs -P).
#   3. Timestamp backfills and dual-boot records are written in one transaction.
#   New files go to the upload pool as soon as they are known, while hashing still runs.
# ---------------------------------------------------------------------
detect_scan_jobs() {
    local n
    n="$(getconf _NPROCESSORS_ONLN 2>/dev/null || sysctl -n hw.ncpu 2>/dev/null || echo 4)"
    [[ "$n" =~ ^[0-9]+$ ]] || n=4
    [ "$n" -lt 2 ] && n=2
    [ "$n" -gt 8 ] && n=8
    echo "$n"
}

# "SIZE<TAB>MTIME<TAB>PATH" per regular file (names containing a newline are left out)
list_files_with_stat() {
    if find_supports_printf; then
        find "$@" -type f ! -name "*${NL}*" -printf '%s\t%T@\t%p\n' 2>/dev/null
    else
        find "$@" -type f ! -name "*${NL}*" -print0 2>/dev/null | xargs -0 stat -f '%z%t%Fm%t%N' 2>/dev/null
    fi
}

# Hash every path in LIST (one per line) in parallel; writes "HASH<US>PATH" lines to OUT
# (HASH is empty when the file could not be read).
hash_files_parallel() {
    local list="$1" out="$2" jobs="${3:-2}"
    : > "$out"
    [ -s "$list" ] || return 0
    local hash_cmd="sha256sum"
    if ! command -v sha256sum >/dev/null 2>&1; then
        command -v shasum >/dev/null 2>&1 || return 1
        hash_cmd="shasum -a 256"
    fi
    local count per
    count="$(wc -l < "$list" | tr -d ' ')"
    per=$(( (count + jobs - 1) / jobs ))
    [ "$per" -lt 1 ] && per=1
    [ "$per" -gt 64 ] && per=64
    tr '\n' '\0' < "$list" | GU_HASH_CMD="$hash_cmd" xargs -0 -n "$per" -P "$jobs" sh -c '
        for f do
            h=$($GU_HASH_CMD < "$f" 2>/dev/null) || h=""
            printf "%s\037%s\n" "${h%% *}" "$f"
        done' sh 2>/dev/null | cat > "$out"
}

# Queue each "SIZE<US>PATH" line of FILE for upload (never blocks). A sweep leaves out
# files that are already queued or uploading.
scan_dispatch_new() {
    local mode="$1" list="$2" line f size
    [ -s "$list" ] || return 0
    if [ "$mode" = "sweep" ]; then
        pool_dump_paths > "$list.busy"
        awk -v busy="$list.busy" 'BEGIN { FS = "\037" } FILENAME == busy { b[$0] = 1; next } !($2 in b)' \
            "$list.busy" "$list" > "$list.todo"
        mv -f "$list.todo" "$list"
    fi
    while IFS= read -r line; do
        [ -z "$line" ] && continue
        size="${line%%"$US"*}"
        f="${line#*"$US"}"
        SCAN_NEW=$((SCAN_NEW + 1))
        if [ "$mode" = "sweep" ]; then
            write_log "Sweep detected new file: ${f##*/}" "INFO"
        fi
        request_upload "$f" prechecked "$size"
    done < "$list"
}

# Run the upload loop while background work (PID) is going on
scan_pump_while() {
    local pid="$1" hashlist="$2" hashes="$3" total_hash done_hash=0
    total_hash="$(wc -l < "$hashlist" | tr -d ' ')"
    while kill -0 "$pid" 2>/dev/null; do
        if [ -f "$hashes" ]; then
            done_hash="$(wc -l < "$hashes" | tr -d ' ')"
        fi
        SCAN_CHECKED=$((SCAN_MEDIA - total_hash + done_hash))
        pool_wait_event
        pool_tick
    done
}

# run_media_scan startup|sweep DIR...
# Sets SCAN_MEDIA, SCAN_HASHED, SCAN_NEW, SCAN_FAILED (unchanged files that failed for good
# earlier) and SCAN_SECONDS. While it runs, SCAN_ACTIVE/SCAN_CHECKED drive the live panel.
run_media_scan() {
    local mode="$1"
    shift
    SCAN_MEDIA=0
    SCAN_HASHED=0
    SCAN_NEW=0
    SCAN_FAILED=0
    SCAN_SECONDS=0
    SCAN_CHECKED=0
    [ $# -gt 0 ] || return 0
    SCAN_ACTIVE=1
    local start_ts
    start_ts=$(date +%s)
    local work
    work="$(mktemp -d "${TMPDIR:-/tmp}/gotohp_scan_XXXXXX")" || { SCAN_ACTIVE=0; return 1; }

    list_files_with_stat "$@" > "$work/files"
    # Upload history: path, size, hash, timestamp as SECONDS.FFFFFFF, file name
    sqlite3 -cmd ".timeout $SQLITE_BUSY_MS" -separator "$US" "$DB" "
SELECT path, COALESCE(file_size, 0), COALESCE(content_hash, ''),
       CASE WHEN last_write_ticks IS NULL OR last_write_ticks < $TICKS_EPOCH_OFFSET THEN ''
            ELSE printf('%d.%07d', (last_write_ticks - $TICKS_EPOCH_OFFSET) / 10000000,
                                   (last_write_ticks - $TICKS_EPOCH_OFFSET) % 10000000) END,
       COALESCE(file_name, '')
FROM uploads
WHERE instr(path, char(10)) = 0 AND instr(COALESCE(file_name, ''), char(10)) = 0;" > "$work/db" 2>/dev/null || : > "$work/db"
    # Permanent failures: skipped while size and timestamp are unchanged
    sqlite3 -cmd ".timeout $SQLITE_BUSY_MS" -separator "$US" "$DB" "
SELECT path, COALESCE(file_size, 0),
       CASE WHEN last_write_ticks IS NULL OR last_write_ticks < $TICKS_EPOCH_OFFSET THEN ''
            ELSE printf('%d.%07d', (last_write_ticks - $TICKS_EPOCH_OFFSET) / 10000000,
                                   (last_write_ticks - $TICKS_EPOCH_OFFSET) % 10000000) END
FROM failed_uploads WHERE instr(path, char(10)) = 0;" > "$work/failed" 2>/dev/null || : > "$work/failed"

    # Classify: new -> upload, touch -> same content (record timestamp), check -> hash first
    : > "$work/new"; : > "$work/touch"; : > "$work/check"; : > "$work/hashlist"
    local counts
    counts="$(awk -v extre="$MEDIA_EXT_REGEX" -v dbf="$work/db" -v failf="$work/failed" -v newf="$work/new" \
        -v touchf="$work/touch" -v checkf="$work/check" -v hashf="$work/hashlist" '
        BEGIN { FS = "\037"; US = "\037"; media = 0; failed = 0 }
        FILENAME == failf { fsize[$1] = $2 + 0; ftick[$1] = $3; next }
        FILENAME == dbf {
            p = $1
            indb[p] = 1; dsize[p] = $2 + 0; dhash[p] = $3; dtick[p] = $4
            if ($5 != "" && $2 + 0 > 0) {
                k = $5 SUBSEP ($2 + 0)
                nameany[k] = 1
                if ($3 == "") namelegacy[k] = 1
                else if (index(" " namehashes[k] " ", " " $3 " ") == 0) namehashes[k] = namehashes[k] " " $3
            }
            next
        }
        {
            i = index($0, "\t"); if (i == 0) next
            size = substr($0, 1, i - 1); rest = substr($0, i + 1)
            j = index(rest, "\t"); if (j == 0) next
            mt = substr(rest, 1, j - 1); path = substr(rest, j + 1)
            if (size !~ /^[0-9]+$/ || substr(path, 1, 1) != "/") next
            if (path in seen) next
            seen[path] = 1
            if (index(path, "/Modules/") > 0) next
            name = path; sub(/.*\//, "", name)
            dot = 0
            for (c = length(name); c > 0; c--) if (substr(name, c, 1) == ".") { dot = c; break }
            if (dot == 0) next
            if (tolower(substr(name, dot + 1)) !~ extre) next
            media++
            s = mt; f = ""
            d = index(mt, "."); if (d > 0) { s = substr(mt, 1, d - 1); f = substr(mt, d + 1) }
            mtn = s "." substr(f "0000000", 1, 7)
            size += 0
            if ((path in fsize) && fsize[path] == size && ftick[path] == mtn) { failed++; next }
            if (path in indb) {
                if (dsize[path] > 0 && size > 0 && dsize[path] != size) { print size US path > newf; next }
                if (dtick[path] != "" && dtick[path] == mtn) next
                if (dhash[path] == "") { print path US mtn > touchf; next }
                print "P" US path US size US mtn US dhash[path] > checkf
                print path > hashf
                next
            }
            k = name SUBSEP size
            if (size > 0 && (k in nameany)) {
                print "D" US path US size US mtn US name US namehashes[k] US ((k in namelegacy) ? 1 : 0) > checkf
                print path > hashf
                next
            }
            print size US path > newf
        }
        END { print media, failed }
    ' "$work/failed" "$work/db" "$work/files")"
    SCAN_MEDIA="${counts%% *}"
    SCAN_FAILED="${counts##* }"
    [[ "$SCAN_MEDIA" =~ ^[0-9]+$ ]] || SCAN_MEDIA=0
    [[ "$SCAN_FAILED" =~ ^[0-9]+$ ]] || SCAN_FAILED=0
    SCAN_HASHED="$(wc -l < "$work/hashlist" | tr -d ' ')"

    # Hash in the background while new files start uploading
    local jobs
    jobs="$(detect_scan_jobs)"
    hash_files_parallel "$work/hashlist" "$work/hashes" "$jobs" &
    local hash_pid=$!
    scan_dispatch_new "$mode" "$work/new"
    scan_pump_while "$hash_pid" "$work/hashlist" "$work/hashes"
    wait "$hash_pid" 2>/dev/null || true
    SCAN_CHECKED="$SCAN_MEDIA"
    [ -f "$work/hashes" ] || : > "$work/hashes"

    : > "$work/new2"; : > "$work/dual"
    awk -v hashesf="$work/hashes" -v newf="$work/new2" -v touchf="$work/touch" -v dualf="$work/dual" '
        BEGIN { FS = "\037"; US = "\037" }
        FILENAME == hashesf { hash[$2] = $1; next }
        {
            path = $2
            cur = (path in hash) ? hash[path] : ""
            if (cur == "") next   # unreadable right now: leave it for the next scan
            if ($1 == "P") {
                if (cur != $5) print $3 US path > newf
                else print path US $4 >> touchf
            } else if (index(" " $6 " ", " " cur " ") > 0) {
                print path US $5 US $3 US $4 US cur US 0 > dualf
            } else if ($7 == 1) {
                print path US $5 US $3 US $4 US cur US 1 > dualf
            } else {
                print $3 US path > newf
            }
        }
    ' "$work/hashes" "$work/check"

    # Record timestamps and dual-boot matches in one transaction
    if [ -s "$work/touch" ] || [ -s "$work/dual" ]; then
        awk -v sq="'" -v off="$TICKS_EPOCH_OFFSET" -v touchf="$work/touch" '
            function q(s) { gsub(sq, sq sq, s); return sq s sq }
            function ticks(m,   d, s, f) {
                d = index(m, "."); s = substr(m, 1, d - 1); f = substr(m, d + 1)
                if (s !~ /^[0-9]+$/ || f !~ /^[0-9]+$/) return "NULL"
                sub(/^0+/, "", f); if (f == "") f = "0"
                return "(" off " + " s " * 10000000 + " f ")"
            }
            BEGIN { FS = "\037"; print "BEGIN IMMEDIATE;" }
            FILENAME == touchf {
                print "UPDATE uploads SET last_write_ticks = " ticks($2) " WHERE path = " q($1) ";"
                next
            }
            {
                if ($6 == 1)
                    print "UPDATE uploads SET content_hash = " q($5) " WHERE file_name = " q($2) " AND file_size = " ($3 + 0) " AND (content_hash IS NULL OR content_hash = " q("") ");"
                print "INSERT OR REPLACE INTO uploads(path, media_key, file_name, file_size, content_hash, last_write_ticks) VALUES (" q($1) ", " q("DUAL_BOOT_SYNC") ", " q($2) ", " ($3 + 0) ", " q($5) ", " ticks($4) ");"
            }
            END { print "COMMIT;" }
        ' "$work/touch" "$work/dual" > "$work/apply.sql"
        if ! db_sql < "$work/apply.sql" >/dev/null 2>&1; then
            write_log "Could not record file timestamps (next scan will re-verify by hash)." "WARN"
        fi
    fi

    scan_dispatch_new "$mode" "$work/new2"

    # Rare: names containing a newline can't go through the line-based batch; check them one by one
    local odd
    while IFS= read -r -d '' odd; do
        is_media_file "$odd" || continue
        SCAN_MEDIA=$((SCAN_MEDIA + 1))
        if ! is_uploaded "$odd" "$(basename "$odd")" "$(stat -c%s "$odd" 2>/dev/null || stat -f%z "$odd" 2>/dev/null || echo 0)"; then
            SCAN_NEW=$((SCAN_NEW + 1))
            request_upload "$odd"
        fi
    done < <(find "$@" -type f -name "*${NL}*" -print0 2>/dev/null)

    rm -rf "$work" 2>/dev/null || true
    SCAN_SECONDS=$(( $(date +%s) - start_ts ))
    SCAN_CHECKED="$SCAN_MEDIA"
    SCAN_ACTIVE=0
}

# shellcheck disable=SC2120
do_watch() {
    init_db

    # Check credentials
    local creds_check
    creds_check="$(run_gotohp creds list 2>&1 || true)"
    if ! echo "$creds_check" | grep -q "\*"; then
        # Auto-recovery: If credentials exist but none has '*', activate the first available account
        local first_acc
        first_acc="$(echo "$creds_check" | grep -E -o '[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}' | head -n1 || echo "")"
        if [ -n "$first_acc" ]; then
            echo -e "${YELLOW}  [Auto-Recovery] Activating Google Photos account: $first_acc${NC}"
            run_gotohp creds set "$first_acc" >/dev/null 2>&1 || true
            creds_check="$(run_gotohp creds list 2>&1 || true)"
        fi
    fi

    if ! echo "$creds_check" | grep -q "\*"; then
        echo ""
        echo -e "${RED}==========================================================${NC}"
        echo -e "${YELLOW}  ACTION REQUIRED: No Google Account Logged In!${NC}"
        echo -e "${RED}==========================================================${NC}"
        echo "  Please sign in by running:"
        echo "    ./google-unlimited.sh creds add \"<oauth_token>\""
        echo -e "${RED}==========================================================${NC}"
        exit 1
    else
        local active_acc
        active_acc="$(echo "$creds_check" | grep '\*' | grep -E -o '[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}' | head -n1 || echo "")"
        [ -n "$active_acc" ] && echo -e "  ${GREEN}Active Account: $active_acc${NC}"
    fi

    # Check watcher dependency
    if [ "$OS" = "Darwin" ]; then
        if ! command -v fswatch >/dev/null 2>&1; then
            echo -e "${RED}[ERROR] 'fswatch' is required on macOS for real-time file monitoring.${NC}" >&2
            echo -e "Please install it via Homebrew: ${YELLOW}brew install fswatch${NC}" >&2
            echo "Or run: ./google-unlimited.sh setup" >&2
            exit 1
        fi
    else
        if ! command -v inotifywait >/dev/null 2>&1; then
            echo -e "${RED}[ERROR] 'inotifywait' is required on Linux for real-time file monitoring.${NC}" >&2
            echo -e "Please install inotify-tools or run: ./google-unlimited.sh setup" >&2
            exit 1
        fi
    fi

    # Discover watched folders & optional --album flag
    local watch_dirs=()
    ALBUM_NAME="${ALBUM_NAME:-}"

    # 1. Custom directories and options passed via CLI arguments
    while [ $# -gt 0 ]; do
        case "$1" in
            --album|-a)
                shift
                if [ $# -gt 0 ]; then
                    ALBUM_NAME="$1"
                fi
                ;;
            --album=*)
                ALBUM_NAME="${1#--album=}"
                ;;
            --jobs|-j)
                shift
                if [ $# -gt 0 ]; then
                    UPLOAD_JOBS="$1"
                fi
                ;;
            --jobs=*)
                UPLOAD_JOBS="${1#--jobs=}"
                ;;
            *)
                if [ -d "$1" ]; then
                    watch_dirs+=("$(cd "$1" && pwd)")
                fi
                ;;
        esac
        shift || true
    done

    # 2. Watch directory discovery
    if [ -f "$SCRIPT_DIR/watch_dirs.txt" ]; then
        # When watch_dirs.txt exists, watch ONLY user-configured directories
        while IFS= read -r line || [ -n "$line" ]; do
            line="$(echo "$line" | sed 's/^[[:space:]]*//;s/[[:space:]]*$//')"
            [ -z "$line" ] && continue
            case "$line" in \#*) continue ;; esac
            line="$(expand_watch_path "$line")"
            if [ -d "$line" ]; then
                watch_dirs+=("$(cd "$line" && pwd)")
            fi
        done < "$SCRIPT_DIR/watch_dirs.txt"
    else
        # Default behavior: ONLY image and photo folders (Pictures, Downloads, cloud photos)
        for folder in "$HOME/Pictures" "$HOME/Downloads" "$HOME/Google Photos" "$HOME/OneDrive/Pictures" "$HOME/Pictures/iCloud Photos/Photos"; do
            if [ -d "$folder" ]; then
                watch_dirs+=("$folder")
            fi
        done
    fi

    # Deduplicate watched folders
    local unique_dirs=()
    for d in "${watch_dirs[@]+"${watch_dirs[@]}"}"; do
        local seen=0
        for u in "${unique_dirs[@]+"${unique_dirs[@]}"}"; do
            [ "$u" = "$d" ] && seen=1 && break
        done
        [ $seen -eq 0 ] && unique_dirs+=("$d")
    done
    watch_dirs=("${unique_dirs[@]+"${unique_dirs[@]}"}")

    if [ ${#watch_dirs[@]} -eq 0 ]; then
        mkdir -p "$HOME/Pictures"
        watch_dirs=("$HOME/Pictures")
    fi

    echo ""
    echo -e "${CYAN}==========================================================${NC}"
    echo -e "${GREEN}  *  GoogleUnlimited - Watcher ($OS)${NC}"
    echo -e "${GRAY}  Location: $SCRIPT_DIR${NC}"
    echo -e "${GRAY}  Database: $DB${NC}"
    echo -e "${CYAN}==========================================================${NC}"
    echo "  Watched Folders:"
    for d in "${watch_dirs[@]+"${watch_dirs[@]}"}"; do
        echo "    -> $d"
    done
    if ! [[ "$UPLOAD_JOBS" =~ ^[0-9]+$ ]] || [ "$UPLOAD_JOBS" -lt 1 ]; then
        echo -e "${YELLOW}  [WARN] Invalid --jobs value '$UPLOAD_JOBS', using 3.${NC}"
        UPLOAD_JOBS=3
    fi
    [ "$UPLOAD_JOBS" -gt 16 ] && UPLOAD_JOBS=16
    echo "  Parallel uploads: $UPLOAD_JOBS"
    echo -e "${CYAN}==========================================================${NC}"

    # Give users a moment to review the startup summary before backup begins.
    sleep "${GU_STARTUP_DELAY:-3}"

    if ! pool_init_gotohp; then
        echo -e "${RED}[ERROR] gotohp-cli binary missing or failed its integrity check.${NC}" >&2
        exit 1
    fi
    find_supports_printf || true
    pool_run_dir
    # File events from the real-time watcher arrive through a FIFO, which the upload loop
    # waits on between ticks (kept open read-write so it never reports end-of-file)
    if mkfifo "$RUN_DIR/events" 2>/dev/null && exec 7<>"$RUN_DIR/events"; then
        EVENT_FD_OPEN=1
    fi
    panel_init
    echo "$$" > "$PID_FILE"

    local watcher_pid=""
    cleanup() {
        trap - SIGINT SIGTERM EXIT
        panel_clear
        echo ""
        echo "Stopping watcher..."
        if [ -n "${watcher_pid:-}" ]; then
            kill_tree "$watcher_pid" TERM
        fi
        pool_stop_all
        if [ "$OS" = "Darwin" ]; then
            pkill -f "fswatch.*$SCRIPT_DIR" 2>/dev/null || true
        else
            pkill -f "inotifywait.*${watch_dirs[0]}" 2>/dev/null || true
        fi
        WATCHER_PHASE="stopped"
        write_watcher_state force
        write_log "Watcher stopped cleanly." "INFO" >/dev/null
        rm -f "$PID_FILE" 2>/dev/null || true
        [ -n "$RUN_DIR" ] && rm -rf "$RUN_DIR" 2>/dev/null
        exit 0
    }
    trap cleanup SIGINT SIGTERM EXIT

    iso_now
    WATCHER_STARTED_AT="$ISO_NOW"
    WATCHER_PHASE="scanning"
    write_watcher_state force

    # Phase 1: pending retries go first, then the startup scan; uploads start while it runs
    say "${CYAN}[Phase 1] Scanning for unrecorded files...${NC}"
    SCAN_ACTIVE=1
    flush_retry_queue
    run_media_scan startup "${watch_dirs[@]+"${watch_dirs[@]}"}"
    local failed_note=""
    [ "$SCAN_FAILED" -gt 0 ] && failed_note=", $SCAN_FAILED skipped after earlier permanent failures"
    write_log "Startup scan: $SCAN_MEDIA media file(s) checked in ${SCAN_SECONDS}s ($SCAN_HASHED hashed), $SCAN_NEW new$failed_note."

    if [ "$SCAN_NEW" -eq 0 ] && ! pool_busy; then
        say "${GREEN}[Phase 1] [OK] Everything backed up - zero new files.${NC}"
    else
        WATCHER_PHASE="syncing"
        write_watcher_state force
        pool_drain
        panel_clear
        local parts skipped
        fmt_bytes "$ST_UPLOADED_BYTES"
        parts="$ST_UPLOADED uploaded ($FMT_BYTES)"
        [ "$ST_ALREADY" -gt 0 ] && parts="$parts, $ST_ALREADY already in your library"
        [ "$ST_FAILED" -gt 0 ] && parts="$parts, $ST_FAILED failed (see status)"
        skipped=$((ST_QUEUED_FILES - ST_UPLOADED - ST_ALREADY - ST_FAILED))
        [ "$skipped" -gt 0 ] && parts="$parts, $skipped skipped (duplicates, moved or still in use)"
        say "${GREEN}[Phase 1] [OK] Startup sync complete: $parts.${NC}"
        write_log "Startup sync: $parts." "INFO" >/dev/null
    fi

    # Phase 2: Real-time Watcher (events go to the upload loop through the FIFO)
    WATCHER_PHASE="watching"
    write_watcher_state force
    local fifo="$RUN_DIR/events"
    if [ "$OS" = "Darwin" ]; then
        say ""
        say "${YELLOW}[Phase 2] Real-time watcher active (fswatch).${NC}"
        say "  Waiting for new media... Press Ctrl+C to stop."
        fswatch -r -e "/\\." "${watch_dirs[@]+"${watch_dirs[@]}"}" 2>/dev/null | while IFS= read -r new_path; do
            printf '%s\n' "$new_path"
        done > "$fifo" &
        watcher_pid=$!
    else
        say ""
        say "${YELLOW}[Phase 2] Real-time watcher active (inotifywait).${NC}"
        say "  Waiting for new media... Press Ctrl+C to stop."
        inotifywait -m -r -e close_write,moved_to,create --format '%w%f' "${watch_dirs[@]+"${watch_dirs[@]}"}" 2>/dev/null | while IFS= read -r new_path; do
            printf '%s\n' "$new_path"
        done > "$fifo" &
        watcher_pid=$!
    fi

    # Upload loop with the retry queue every 30s and a safety sweep every 15 minutes.
    # The startup scan just ran, so the first sweep is due 15 minutes from now.
    local last_sweep last_retry now
    last_sweep=$(date +%s)
    last_retry="$last_sweep"
    while kill -0 "$watcher_pid" 2>/dev/null; do
        pool_wait_event
        pool_tick
        now_ms
        now=$((NOW_MS / 1000))
        if [ $((now - last_retry)) -ge 30 ]; then
            last_retry="$now"
            flush_retry_queue
        fi
        if [ $((now - last_sweep)) -ge 900 ]; then
            last_sweep="$now"
            WATCHER_PHASE="sweeping"
            write_watcher_state force
            run_media_scan sweep "${watch_dirs[@]+"${watch_dirs[@]}"}"
            WATCHER_PHASE="watching"
            write_watcher_state force
        fi
    done
}

# ---------------------------------------------------------------------
# SECURE CREDENTIALS HANDLER (SEC-01)
# ---------------------------------------------------------------------
do_creds() {
    local subcmd="${1:-}"
    shift || true

    if [ "$subcmd" = "add" ]; then
        local token="${1:-}"
        if [ -z "$token" ] || [ "$token" = "-" ]; then
            if [ -t 0 ]; then
                local stty_state=""
                stty_state="$(stty -g 2>/dev/null || true)"
                restore_stty() {
                    if [ -n "$stty_state" ]; then
                        stty "$stty_state" 2>/dev/null || true
                    fi
                }
                trap restore_stty INT TERM EXIT
                echo -n "Enter Google OAuth token (hidden): " >&2
                stty -echo 2>/dev/null || true
                read -r token
                stty echo 2>/dev/null || true
                echo "" >&2
                trap - INT TERM EXIT
                restore_stty
            else
                read -r token
            fi

            if [ -z "$token" ]; then
                echo -e "${RED}[ERROR] No OAuth token provided.${NC}" >&2
                return 1
            fi
            printf "%s\n" "$token" | run_gotohp creds add -
        else
            echo -e "${YELLOW}[SECURITY WARNING] Passing OAuth tokens via command-line arguments exposes them in process listings and shell history.${NC}" >&2
            echo -e "${YELLOW}Please use: ./google-unlimited.sh creds add (interactive hidden prompt) or pipe: creds add -${NC}" >&2
            printf "%s\n" "$token" | run_gotohp creds add -
        fi
    else
        run_gotohp creds "$subcmd" "$@"
    fi
}

# ---------------------------------------------------------------------
# APPLICATION UPDATER (SEC-PRESERVE-CONFIGS)
# ---------------------------------------------------------------------
# Git checkout: only clean fast-forwards. Never stashes, rebases or overwrites local work.
update_via_git() {
    local branch dirty local_rev remote_rev
    branch="$(git -C "$SCRIPT_DIR" rev-parse --abbrev-ref HEAD 2>/dev/null)"
    if [ -z "$branch" ] || [ "$branch" = "HEAD" ]; then
        branch="main"
    fi
    dirty="$(git -C "$SCRIPT_DIR" status --porcelain --untracked-files=no 2>/dev/null)"
    if [ -n "$dirty" ]; then
        echo -e "${RED}      [!] Local changes to tracked files were found. Commit or discard them, then update again.${NC}"
        return 1
    fi
    if ! git -C "$SCRIPT_DIR" fetch origin "$branch" >/dev/null 2>&1; then
        echo -e "${RED}      [!] Could not fetch branch '$branch' from origin.${NC}"
        return 1
    fi
    local_rev="$(git -C "$SCRIPT_DIR" rev-parse HEAD 2>/dev/null)"
    remote_rev="$(git -C "$SCRIPT_DIR" rev-parse "origin/$branch" 2>/dev/null)"
    if [ -z "$remote_rev" ]; then
        echo -e "${RED}      [!] Could not fetch branch '$branch' from origin.${NC}"
        return 1
    fi
    if [ "$local_rev" = "$remote_rev" ]; then
        echo -e "${GREEN}      [OK] Application is already up-to-date! Current commit: ${local_rev:0:7}${NC}"
        return 0
    fi
    if git -C "$SCRIPT_DIR" merge-base --is-ancestor "$remote_rev" "$local_rev" 2>/dev/null; then
        echo -e "${GREEN}      [OK] Local branch already contains origin/$branch (${remote_rev:0:7}); nothing to update.${NC}"
        return 0
    fi
    if ! git -C "$SCRIPT_DIR" merge-base --is-ancestor "$local_rev" "$remote_rev" 2>/dev/null; then
        echo -e "${RED}      [!] Local commits are not on origin/$branch; not updating automatically (no rebase).${NC}"
        return 1
    fi
    echo -e "${CYAN}      New version found! Fast-forwarding $branch from ${local_rev:0:7} to ${remote_rev:0:7}...${NC}"
    local out
    if out="$(git -C "$SCRIPT_DIR" merge --ff-only "$remote_rev" 2>&1)"; then
        echo -e "${GREEN}      [OK] Git update completed successfully!${NC}"
        return 0
    fi
    echo -e "${RED}      [!] Fast-forward failed: $out${NC}"
    return 1
}

# Standalone install: pins one immutable commit via the GitHub API, downloads every script
# from that commit, validates all of them, then swaps them in together (rolled back on error).
update_via_download() {
    local backup_dir="$1"
    local repo="${GU_UPDATE_REPO:-shishir0x/GoogleUnlimited}"
    local api="${GU_UPDATE_API_BASE:-https://api.github.com}"
    local raw="${GU_UPDATE_RAW_BASE:-https://raw.githubusercontent.com}"
    local files=("google-unlimited.sh" "WatchAndUpload.ps1" "GoogleUnlimited.bat")
    local version_file="$SCRIPT_DIR/.installed_commit"
    if ! command -v curl >/dev/null 2>&1; then
        echo -e "${RED}      [!] curl is required to update. Nothing was changed.${NC}"
        return 1
    fi
    local meta sha date title
    meta="$(curl -fsSL --max-time 15 -H "Accept: application/vnd.github+json" -H "User-Agent: GoogleUnlimited-Updater" \
        "$api/repos/$repo/commits/main" 2>/dev/null)"
    sha="$(printf '%s' "$meta" | grep -o '"sha": *"[0-9a-f]\{40\}"' | head -n1 | grep -o '[0-9a-f]\{40\}')"
    if [ -z "$sha" ]; then
        echo -e "${YELLOW}      [!] Update aborted, nothing was changed: could not read the latest commit from GitHub.${NC}"
        return 1
    fi
    date="$(printf '%s' "$meta" | grep -o '"date": *"[^"]*"' | head -n1 | cut -d'"' -f4)"
    title="$(printf '%s' "$meta" | grep -o '"message": *"[^"]*"' | head -n1 | cut -d'"' -f4 | sed 's/\\n.*//')"
    echo -e "${CYAN}      Latest commit: ${sha:0:7} ($date) $title${NC}"

    local installed=""
    [ -f "$version_file" ] && installed="$(tr -d '[:space:]' < "$version_file")"
    if [ "$installed" = "$sha" ]; then
        echo -e "${GREEN}      [OK] Application is already up-to-date!${NC}"
        return 0
    fi
    if [ -t 0 ] && [ -t 1 ]; then
        echo -e "${GRAY}      Review: https://github.com/$repo/commit/$sha${NC}"
        local answer=""
        read -rp "      Install this version? [y/N] " answer
        case "$answer" in
            [yY]|[yY][eE][sS]) ;;
            *) echo -e "${YELLOW}      Update cancelled.${NC}"; return 1 ;;
        esac
    fi

    local stage f size
    stage="$(mktemp -d "${TMPDIR:-/tmp}/gotohp_update_stage_XXXXXX")" || return 1
    for f in "${files[@]}"; do
        if ! curl -fsSL --max-time 30 -o "$stage/$f" "$raw/$repo/$sha/$f" 2>/dev/null; then
            echo -e "${YELLOW}      [!] Update aborted, nothing was changed: could not download $f.${NC}"
            rm -rf "$stage"; return 1
        fi
        size="$(wc -c < "$stage/$f" | tr -d ' ')"
        local problem=""
        if [ "$size" -lt 100 ]; then
            problem="$f is unexpectedly small ($size bytes)"
        else
            case "$f" in
                *.sh)
                    if [ "$(head -c 2 "$stage/$f")" != "#!" ]; then
                        problem="$f does not look like a shell script"
                    elif ! bash -n "$stage/$f" 2>/dev/null; then
                        problem="$f has shell syntax errors"
                    fi
                    ;;
                *.bat)
                    head -n 5 "$stage/$f" | tr -d '\r' | grep -qi '^[[:space:]]*@echo off' || problem="$f does not look like the launcher script"
                    ;;
                *.ps1)
                    if head -c 200 "$stage/$f" | grep -qi '<html\|<!doctype'; then
                        problem="$f does not look like a PowerShell script"
                    fi
                    ;;
            esac
        fi
        if [ -n "$problem" ]; then
            echo -e "${YELLOW}      [!] Update aborted, nothing was changed: $problem.${NC}"
            rm -rf "$stage"; return 1
        fi
    done

    # All files validated: back up the current scripts, then swap them in together
    mkdir -p "$backup_dir/scripts"
    for f in "${files[@]}"; do
        [ -f "$SCRIPT_DIR/$f" ] && cp -p "$SCRIPT_DIR/$f" "$backup_dir/scripts/$f"
    done
    local failed=0
    for f in "${files[@]}"; do
        if cp "$stage/$f" "$SCRIPT_DIR/$f.new" && mv -f "$SCRIPT_DIR/$f.new" "$SCRIPT_DIR/$f"; then
            echo -e "${GREEN}      [OK] Updated $f${NC}"
        else
            failed=1
            break
        fi
    done
    if [ "$failed" -eq 1 ]; then
        echo -e "${RED}      [!] Install failed, restoring previous scripts.${NC}"
        for f in "${files[@]}"; do
            rm -f "$SCRIPT_DIR/$f.new" 2>/dev/null
            [ -f "$backup_dir/scripts/$f" ] && cp -p "$backup_dir/scripts/$f" "$SCRIPT_DIR/$f"
        done
        rm -rf "$stage"
        return 1
    fi
    chmod 755 "$SCRIPT_DIR/google-unlimited.sh" 2>/dev/null || true
    printf '%s\n' "$sha" > "$version_file"
    rm -rf "$stage"
    return 0
}

do_update() {
    echo -e "${CYAN}==========================================================${NC}"
    echo -e "${GREEN}  *  GoogleUnlimited - Application Updater ($OS)${NC}"
    echo -e "${CYAN}==========================================================${NC}"
    echo -e "Target directory: ${GRAY}$SCRIPT_DIR${NC}"

    # 1. Protect and back up user configuration files
    local backup_dir
    backup_dir="$(mktemp -d 2>/dev/null || mktemp -d -t 'gotohp_backup')"
    echo -e "${YELLOW}[1/3] Backing up local configuration and database...${NC}"

    local protected_files=("gotohp.config" "watch_dirs.txt" "gphotos.db" "gphotos.db-wal" "gphotos.db-shm" ".env")
    local backed_up=0
    for fn in "${protected_files[@]}"; do
        if [ -f "$SCRIPT_DIR/$fn" ]; then
            cp -p "$SCRIPT_DIR/$fn" "$backup_dir/$fn" 2>/dev/null || cp "$SCRIPT_DIR/$fn" "$backup_dir/$fn"
            ((backed_up++))
        fi
    done
    echo -e "${GREEN}      [OK] Backed up $backed_up configuration/database file(s) to safe temp storage.${NC}"

    # 2. Update via Git if available, or one pinned commit downloaded from GitHub
    local update_succeeded=0
    if [ -e "$SCRIPT_DIR/.git" ] && command -v git >/dev/null 2>&1; then
        echo -e "${YELLOW}[2/3] Checking for updates via Git...${NC}"
        update_via_git && update_succeeded=1
    else
        echo -e "${YELLOW}[2/3] Standalone mode (non-git). Checking the latest published commit...${NC}"
        update_via_download "$backup_dir" && update_succeeded=1
    fi

    # 3. Ensure permissions and restore configs if necessary
    echo -e "${YELLOW}[3/3] Verifying configuration files and permissions...${NC}"
    for fn in "${protected_files[@]}"; do
        if [ -f "$backup_dir/$fn" ] && [ ! -f "$SCRIPT_DIR/$fn" ]; then
            cp "$backup_dir/$fn" "$SCRIPT_DIR/$fn"
            echo -e "${GREEN}      [RESTORED] Restored $fn from pre-update backup.${NC}"
        fi
    done
    rm -rf "$backup_dir" 2>/dev/null || true

    chmod +x "$SCRIPT_DIR/google-unlimited.sh" 2>/dev/null || true
    [ -f "$SCRIPT_DIR/gotohp.config" ] && chmod 600 "$SCRIPT_DIR/gotohp.config" 2>/dev/null || true
    [ -f "$SCRIPT_DIR/gphotos.db" ] && chmod 600 "$SCRIPT_DIR/gphotos.db" 2>/dev/null || true

    echo ""
    if [ "$update_succeeded" -eq 1 ]; then
        echo -e "${CYAN}==========================================================${NC}"
        echo -e "${GREEN}  *  Application is updated and ready to run!${NC}"
        echo -e "${GREEN}     Configurations and upload history database preserved.${NC}"
        echo -e "${CYAN}==========================================================${NC}"
    else
        echo -e "${YELLOW}[WARN] Update could not complete automatically. Your configurations remain intact.${NC}"
    fi
}

# ---------------------------------------------------------------------
# INTERACTIVE TERMINAL MENU
# ---------------------------------------------------------------------
show_menu() {
    clear 2>/dev/null || true
    echo -e "${CYAN}==========================================================${NC}"
    echo -e "${GREEN}  *  GoogleUnlimited - Unix Manager ($OS)${NC}"
    echo -e "${CYAN}==========================================================${NC}"
    echo "  [1] Start Live Watcher (Foreground)"
    echo "  [2] Check Backup Status"
    echo "  [3] View Activity Logs"
    echo "  [4] Run Setup & Dependency Installer"
    if [ "$OS" = "Darwin" ]; then
        echo "  [5] Enable Auto-Start on Boot (macOS launchd)"
    else
        echo "  [5] Enable Auto-Start on Boot (Linux systemd)"
    fi
    echo "  [6] Disable Auto-Start on Boot"
    echo "  [7] Stop Background Watcher"
    echo "  [8] Verify Binary Integrity"
    echo "  [9] Check / Update Application (Keep configs safe)"
    echo "  [0] Exit"
    echo -e "${CYAN}==========================================================${NC}"
    read -rp "Select an option [0-9, Default: 1]: " choice
    choice="${choice:-1}"

    case "$choice" in
        1) do_watch ;;
        2) do_status ;;
        3) do_logs ;;
        4) do_setup ;;
        5) do_enable_startup ;;
        6) do_disable_startup ;;
        7) do_stop ;;
        8) do_verify ;;
        9) do_update ;;
        0) exit 0 ;;
        *) echo "Invalid option"; sleep 1; show_menu ;;
    esac
}

show_help() {
    echo "Usage: ./google-unlimited.sh [COMMAND]"
    echo ""
    echo "Commands:"
    echo "  watch             Start live real-time sync watcher (default)"
    echo "                      --jobs N     parallel uploads (default 3, max 16)"
    echo "                      --album NAME add uploads to an album"
    echo "  status            Check upload count and pending retries"
    echo "  logs              View last 30 sync activity log entries"
    echo "  setup             Install dependencies (fswatch/inotify-tools, sqlite3)"
    echo "  enable            Enable auto-start on boot (launchd on macOS / systemd on Linux)"
    echo "  disable           Disable auto-start service"
    echo "  stop              Stop running background watcher instances"
    echo "  verify            Verify gotohp-cli binary integrity using trusted SHA-256"
    echo "  creds             Manage credentials securely (creds add / creds list)"
    echo "  update            Check and update application safely (preserves configs)"
    echo "  menu              Open interactive terminal menu"
    echo "  help              Show this help message"
}

# ---------------------------------------------------------------------
# CLI DISPATCHER
# ---------------------------------------------------------------------
main() {
local CMD="${1:-}"
case "$CMD" in
    watch|--watch|run|--run)
        shift || true
        do_watch "$@"
        ;;
    status|--status|-s)
        do_status
        ;;
    logs|--logs|-l)
        do_logs
        ;;
    setup|--setup)
        do_setup
        ;;
    enable|enable-startup|--enable)
        do_enable_startup
        ;;
    disable|disable-startup|--disable)
        do_disable_startup
        ;;
    stop|--stop)
        do_stop
        ;;
    verify|--verify)
        do_verify
        ;;
    creds)
        shift
        do_creds "$@"
        ;;
    update|--update|upgrade|--upgrade)
        do_update
        ;;
    menu|--menu)
        show_menu
        ;;
    help|--help|-h)
        show_help
        ;;
    "")
        if [ -t 0 ]; then
            show_menu
        else
            # shellcheck disable=SC2119
            do_watch
        fi
        ;;
    *)
        echo "Unknown command: $CMD"
        show_help
        exit 1
        ;;
esac
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then
    main "$@"
fi
