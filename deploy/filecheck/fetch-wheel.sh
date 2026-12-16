#!/usr/bin/env bash
# Put the pinned pypdf wheel of the extractor into build/filecheck/wheels (the tests of internal/filecheck and build.sh read it there).
# It is checked against its SHA-256 whatever its source: build/office/wheels, the cache, or PyPI (only when neither has it).
#
#   bash deploy/filecheck/fetch-wheel.sh        prints the path of the wheel; exit 1 when it cannot be had with the pinned hash
#   IDP_SANDBOX_CACHE=dir   the cache (default ~/.cache/idp-sandbox)
set -euo pipefail
cd "$(dirname "$0")/../.."
SHA256=33e4fb41ca352810eb4e9838aa0d82d6888a5f8bf682f43e99cce5faa666255c
FILE=pypdf-6.21.4-py3-none-any.whl   # pypdf 6.21.4 (BSD-3-Clause), the pin of the office image as well
URL=https://files.pythonhosted.org/packages/3f/4b/77e8ad4ac42c9d93600f40541a50e9feb3a61d2bbee2d76f659346072051/$FILE
CACHE="${IDP_SANDBOX_CACHE:-$HOME/.cache/idp-sandbox}"
DEST=build/filecheck/wheels
has() { [[ -f "$2" ]] && echo "$1  $2" | sha256sum -c --quiet - 2>/dev/null; }
mkdir -p "$DEST"
if has "$SHA256" "$DEST/$FILE"; then echo "$PWD/$DEST/$FILE"; exit 0; fi
for cand in "build/office/wheels/$FILE" "$CACHE/$FILE"; do
  if has "$SHA256" "$cand"; then install -m 0644 "$cand" "$DEST/$FILE"; echo "$PWD/$DEST/$FILE"; exit 0; fi
done
rc=0
for _ in 1 2 3 4 5; do
  rc=0; curl -sSL --fail --http1.1 -m 300 -o "$DEST/$FILE.part" "$URL" || rc=$?
  (( rc == 0 )) && break
  sleep 3
done
(( rc == 0 )) || { rm -f "$DEST/$FILE.part"; echo "filecheck: $FILE could not be downloaded" >&2; exit 1; }
has "$SHA256" "$DEST/$FILE.part" || { rm -f "$DEST/$FILE.part"; echo "filecheck: $URL is not the pinned $FILE: its SHA-256 differs" >&2; exit 1; }
mv "$DEST/$FILE.part" "$DEST/$FILE"
echo "$PWD/$DEST/$FILE"
