#!/usr/bin/env bash
# =====================================================================
# Regression Test Suite: safe updater (Unix)
#   - download mode pins one commit, validates every file, installs them together
#   - a broken download (shell syntax error) changes nothing
#   - git mode only fast-forwards and refuses local edits or diverged history
# Uses local file:// stand-ins for the GitHub API and raw downloads; no network.
# =====================================================================
set -uo pipefail

REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ROOT="$(mktemp -d -t gu_update_XXXXXX)"
trap 'rm -rf "$ROOT" 2>/dev/null || true' EXIT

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

echo "=========================================================="
echo "  TEST SUITE: Updater (Bash/Unix)"
echo "=========================================================="

# publish SHA: makes a "remote" commit whose scripts are the current ones plus a marker
publish() {
    local sha="$1" marker="$2" dir="$ROOT/raw/test/repo/$1"
    mkdir -p "$dir" "$ROOT/api/repos/test/repo/commits"
    { cat "$REPO_DIR/google-unlimited.sh"; echo "# $marker"; } > "$dir/google-unlimited.sh"
    { cat "$REPO_DIR/WatchAndUpload.ps1"; echo "# $marker"; } > "$dir/WatchAndUpload.ps1"
    { printf '@echo off\r\nrem %s\r\n' "$marker"; head -c 200 /dev/zero | tr '\0' 'x'; } > "$dir/GoogleUnlimited.bat"
    printf '{"sha": "%s", "commit": {"message": "%s", "committer": {"date": "2026-12-01T00:00:00Z"}}}\n' \
        "$sha" "$marker" > "$ROOT/api/repos/test/repo/commits/main"
}
export GU_UPDATE_REPO="test/repo" GU_UPDATE_API_BASE="file://$ROOT/api" GU_UPDATE_RAW_BASE="file://$ROOT/raw"

echo ""
echo "--- 1. Download mode ---"
INSTALL="$ROOT/install"
mkdir -p "$INSTALL"
cp "$REPO_DIR/google-unlimited.sh" "$INSTALL/"
echo "old ps1" > "$INSTALL/WatchAndUpload.ps1"
echo "old bat" > "$INSTALL/GoogleUnlimited.bat"
echo "keep me" > "$INSTALL/watch_dirs.txt"
SHA1="1111111111111111111111111111111111111111"
publish "$SHA1" "version-one"
out="$(bash "$INSTALL/google-unlimited.sh" update < /dev/null 2>&1)"
assert_true "Reports the pinned commit" contains "$out" "Latest commit: 1111111"
assert_true "All three scripts come from that commit" bash -c 'grep -q version-one "$1/google-unlimited.sh" && grep -q version-one "$1/WatchAndUpload.ps1" && grep -q version-one "$1/GoogleUnlimited.bat"' _ "$INSTALL"
assert_true "Installed commit is recorded" [ "$(cat "$INSTALL/.installed_commit")" = "$SHA1" ]
assert_true "User files are kept" [ "$(cat "$INSTALL/watch_dirs.txt")" = "keep me" ]
out="$(bash "$INSTALL/google-unlimited.sh" update < /dev/null 2>&1)"
assert_true "Same commit again: already up-to-date" contains "$out" "already up-to-date"

SHA2="2222222222222222222222222222222222222222"
publish "$SHA2" "version-two"
echo 'if then fi (' >> "$ROOT/raw/test/repo/$SHA2/google-unlimited.sh"
out="$(bash "$INSTALL/google-unlimited.sh" update < /dev/null 2>&1)"
assert_true "A script with syntax errors aborts the update" contains "$out" "Update aborted, nothing was changed: google-unlimited.sh has shell syntax errors"
assert_true "...and no file was replaced" bash -c '! grep -q version-two "$1"/*' _ "$INSTALL"
assert_true "...and the installed commit is unchanged" [ "$(cat "$INSTALL/.installed_commit")" = "$SHA1" ]

echo ""
echo "--- 2. Git mode ---"
if command -v git >/dev/null 2>&1; then
    export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid
    ORIGIN="$ROOT/origin"
    git init -q -b main "$ORIGIN" 2>/dev/null || { git init -q "$ORIGIN"; git -C "$ORIGIN" checkout -q -b main; }
    cp "$REPO_DIR/google-unlimited.sh" "$ORIGIN/"
    git -C "$ORIGIN" add . && git -C "$ORIGIN" commit -q -m one
    git clone -q "$ORIGIN" "$ROOT/clone"
    echo "# two" >> "$ORIGIN/google-unlimited.sh"
    git -C "$ORIGIN" commit -q -am two

    echo "# local edit" >> "$ROOT/clone/google-unlimited.sh"
    out="$(bash "$ROOT/clone/google-unlimited.sh" update < /dev/null 2>&1)"
    assert_true "Local edits to tracked files: refuses" contains "$out" "Local changes to tracked files were found"
    assert_true "...and keeps the edit (no stash)" grep -q "# local edit" "$ROOT/clone/google-unlimited.sh"
    git -C "$ROOT/clone" checkout -q -- google-unlimited.sh

    out="$(bash "$ROOT/clone/google-unlimited.sh" update < /dev/null 2>&1)"
    assert_true "Clean checkout: fast-forwards" contains "$out" "Git update completed successfully"
    assert_true "...to origin's commit" [ "$(git -C "$ROOT/clone" rev-parse HEAD)" = "$(git -C "$ORIGIN" rev-parse HEAD)" ]

    echo "# three" >> "$ORIGIN/google-unlimited.sh"
    git -C "$ORIGIN" commit -q -am three
    echo "# mine" >> "$ROOT/clone/google-unlimited.sh"
    git -C "$ROOT/clone" commit -q -am mine
    out="$(bash "$ROOT/clone/google-unlimited.sh" update < /dev/null 2>&1)"
    assert_true "Diverged history: refuses (no rebase)" contains "$out" "not updating automatically (no rebase)"
    assert_true "...and keeps the local commit" [ "$(git -C "$ROOT/clone" log -1 --format=%s)" = "mine" ]
else
    echo "  [SKIP] git not installed"
fi

echo "=========================================================="
echo "  RESULTS: $PASSED Passed, $FAILED Failed"
echo "=========================================================="
[ "$FAILED" -eq 0 ]
