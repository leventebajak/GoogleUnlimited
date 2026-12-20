# Vendored gotohp

Upload library of [xob0t/gotohp](https://github.com/xob0t/gotohp), MIT licensed (see LICENSE).

- Tag: v0.11.1
- Commit: 1ca29b157a286f0910b05c5f41c93c156b3340f3
- Copied: `core/` and `generated/`, without tests
- Changed: only the import path `app/generated` -> `googleunlimited/third_party/gotohp/generated`
  (gotohp's go.mod declares `module app`, so it cannot be imported with go get)

Do not edit these files. Update with `scripts/vendor-gotohp.sh <tag>` and review the diff;
CI runs `scripts/vendor-gotohp.sh --check`.
