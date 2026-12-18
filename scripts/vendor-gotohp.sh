#!/usr/bin/env bash
# Copies gotohp's upload library (core/ and generated/) into third_party/gotohp.
#
#   scripts/vendor-gotohp.sh            re-vendor the pinned tag (see third_party/gotohp/VENDORED.md)
#   scripts/vendor-gotohp.sh v0.12.0    vendor another tag (review the diff before committing!)
#   scripts/vendor-gotohp.sh --check    fail if the vendored files differ from upstream
#
# The only change made to upstream files is the import path of the generated
# protobuf package ("app/generated" -> this module's path). Tests are not copied.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DEST="$ROOT/third_party/gotohp"
REPO="https://github.com/xob0t/gotohp.git"
MODULE_IMPORT="googleunlimited/third_party/gotohp/generated"

CHECK=0
TAG=""
for arg in "$@"; do
    case "$arg" in
        --check) CHECK=1 ;;
        *) TAG="$arg" ;;
    esac
done
if [ -z "$TAG" ]; then
    TAG="$(sed -n 's/^- Tag: *//p' "$DEST/VENDORED.md")"
fi
[ -n "$TAG" ] || { echo "no tag given and none recorded in VENDORED.md" >&2; exit 1; }

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
git -c advice.detachedHead=false clone -q --depth 1 --branch "$TAG" "$REPO" "$WORK/src"
COMMIT="$(git -C "$WORK/src" rev-parse HEAD)"

OUT="$WORK/out"
mkdir -p "$OUT/core" "$OUT/generated"
for pkg in core generated; do
    for f in "$WORK/src/$pkg"/*.go; do
        case "$f" in *_test.go) continue ;; esac
        # Normalise line endings, then rewrite the one import path
        tr -d '\r' < "$f" | sed "s#\"app/generated\"#\"$MODULE_IMPORT\"#" > "$OUT/$pkg/$(basename "$f")"
    done
done
tr -d '\r' < "$WORK/src/LICENSE" > "$OUT/LICENSE"

if [ "$CHECK" -eq 1 ]; then
    rc=0
    for pkg in core generated; do
        diff -r <(cd "$OUT/$pkg" && ls) <(cd "$DEST/$pkg" && ls) >/dev/null || { echo "file list differs in $pkg" >&2; rc=1; }
        for f in "$OUT/$pkg"/*.go; do
            if ! diff -q <(cat "$f") <(tr -d '\r' < "$DEST/$pkg/$(basename "$f")") >/dev/null 2>&1; then
                echo "differs from upstream $TAG: third_party/gotohp/$pkg/$(basename "$f")" >&2
                rc=1
            fi
        done
    done
    [ "$rc" -eq 0 ] && echo "third_party/gotohp matches upstream $TAG ($COMMIT)"
    exit "$rc"
fi

rm -rf "$DEST/core" "$DEST/generated"
mkdir -p "$DEST"
cp -r "$OUT/core" "$OUT/generated" "$DEST/"
cp "$OUT/LICENSE" "$DEST/LICENSE"
cat > "$DEST/VENDORED.md" <<MD
# Vendored gotohp

Upload library of [xob0t/gotohp](https://github.com/xob0t/gotohp), MIT licensed (see LICENSE).

- Tag: $TAG
- Commit: $COMMIT
- Copied: \`core/\` and \`generated/\`, without tests
- Changed: only the import path \`app/generated\` -> \`$MODULE_IMPORT\`
  (gotohp's go.mod declares \`module app\`, so it cannot be imported with go get)

Do not edit these files. Update with \`scripts/vendor-gotohp.sh <tag>\` and review the diff;
CI runs \`scripts/vendor-gotohp.sh --check\`.
MD
echo "vendored gotohp $TAG ($COMMIT) into third_party/gotohp"
