#!/usr/bin/env bash
# =====================================================================
# Fake gotohp-cli for tests. Nothing is sent anywhere.
#   creds list         -> one active account
#   upload [opts] FILE -> like the real CLI, reads each file twice in this process
#                         (hash pass, then a throttled "send" pass) and prints the JSON
#                         summary with per-file results[]
# File names select outcomes: "known" = already in the library (read once),
# "skipme" = refused with a skipCode, "failme" = error, "hangme" = never finishes.
# Environment: FAKE_GOTOHP_LOG (one line per call: the arguments),
#   FAKE_HASH_SLEEP / FAKE_SEND_SLEEP (seconds per 64 KB chunk), FAKE_PAUSE.
# =====================================================================
set -u

if [ "${1:-}" = "--config" ]; then
    shift 2
fi
case "${1:-}" in
    creds)
        [ "${2:-}" = "list" ] && echo "* test@example.invalid"
        exit 0
        ;;
    upload) shift ;;
    *) echo "fake gotohp"; exit 0 ;;
esac

files=()
while [ $# -gt 0 ]; do
    case "$1" in
        --no-tui|--force) ;;
        --threads|--album|--account) shift ;;
        *) [ -f "$1" ] && files+=("$1") ;;
    esac
    shift
done
if [ -n "${FAKE_GOTOHP_LOG:-}" ]; then
    printf '%s\n' "${#files[@]} ${files[*]}" >> "$FAKE_GOTOHP_LOG"
fi

read_file() {  # read_file FILE SLEEP_PER_CHUNK
    local chunk
    while IFS= read -r -N 65536 chunk; do
        [ "$2" != "0" ] && sleep "$2"
    done < "$1"
}

for f in "${files[@]}"; do
    case "$f" in *hangme*) while :; do sleep 1; done ;; esac
done

for f in "${files[@]}"; do                       # hash pass
    read_file "$f" "${FAKE_HASH_SLEEP:-0}"
done
sleep "${FAKE_PAUSE:-0.3}"
for f in "${files[@]}"; do                       # "send" pass, skipped for known files
    case "${f##*/}" in *known*|*skipme*|*failme*) continue ;; esac
    read_file "$f" "${FAKE_SEND_SLEEP:-0}"
done
sleep "${FAKE_PAUSE:-0.3}"

esc() { local s="${1//\\/\\\\}"; printf '%s' "${s//\"/\\\"}"; }
out="{\"total\": ${#files[@]}, \"results\": ["
sep=""
for f in "${files[@]}"; do
    name="${f##*/}"
    case "$name" in
        *skipme*) r="{\"path\": \"$(esc "$f")\", \"paths\": [\"$(esc "$f")\"], \"success\": false, \"skipCode\": \"UNSUPPORTED\", \"skipReason\": \"unsupported file\"}" ;;
        *failme*) r="{\"path\": \"$(esc "$f")\", \"success\": false, \"error\": \"boom\"}" ;;
        *) r="{\"path\": \"$(esc "$f")\", \"success\": true, \"mediaKey\": \"fake-$(esc "$name")\"}" ;;
    esac
    out="$out$sep$r"
    sep=", "
done
printf '%s]}\n' "$out"
