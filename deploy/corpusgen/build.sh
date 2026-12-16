#!/usr/bin/env bash
# Build idp-sandbox-corpusgen (the test image of the false-refusal corpus). Unlike the other images it is built WITH network: pip fetches the
# wheels of requirements.txt from PyPI, and refuses any file whose SHA-256 is not the pinned one (--require-hashes).
#
#   bash deploy/corpusgen/build.sh [TAG]    default idp-sandbox-corpusgen:dev
#   BASE=image   the base (default the platform mirror's python:3.12-slim, pinned there by digest)
# Behind a proxy in the environment (https_proxy) the build runs on the host's network, where such a proxy is.
set -euo pipefail
cd "$(dirname "$0")/../.."
TAG="${1:-idp-sandbox-corpusgen:dev}"
BASE="${BASE:-ghcr.io/idp-xyz/mirror:public.ecr.aws__docker__library__python__3.12-slim}"
OUT=build/corpusgen
rm -rf "$OUT" && mkdir -p "$OUT"
install -m 0644 deploy/corpusgen/Dockerfile deploy/corpusgen/requirements.txt deploy/corpusgen/gen_real.py "$OUT/"
bash deploy/pull-image.sh "$BASE" 2>/dev/null || true
args=(--build-arg "BASE=$BASE")
if [[ -n "${https_proxy:-}${HTTPS_PROXY:-}" ]]; then
  args+=(--network host --build-arg "https_proxy=${https_proxy:-${HTTPS_PROXY:-}}" --build-arg "http_proxy=${http_proxy:-${HTTP_PROXY:-}}")
fi
DOCKER_BUILDKIT=1 docker build -q "${args[@]}" -t "$TAG" "$OUT" >/dev/null
v="$(docker run --rm --name "claude-fc-cg-smoke-$$-$RANDOM" --network none --read-only --cap-drop ALL --user 65534:65534 --tmpfs /tmp:rw,size=64m "$TAG" \
  python -I -B -c 'import docx, openpyxl, pptx, matplotlib, reportlab, pypdf, PIL; print(openpyxl.__version__, pptx.__version__, matplotlib.__version__, reportlab.Version, pypdf.__version__)')"
echo "OK: $TAG $(docker image inspect --format '{{.Id}} {{.Size}}' "$TAG" | cut -c1-40)… $v"
