#!/usr/bin/env bash
# Build idp-sandbox-filecheck (platform delivered-files design v2 section 2.5): the extractor and a pinned pypdf, built with
# docker build --network none, then a smoke run under the restrictions of a check container (no network, read-only root and input,
# no capabilities, 512 MiB, 16 processes, nofile 64, fsize 0).
#
#   bash deploy/filecheck/build.sh [TAG]    default idp-sandbox-filecheck:dev
#   the pypdf wheel comes from deploy/filecheck/fetch-wheel.sh (build/filecheck/wheels, SHA-256 checked)
#   BASE=image             the base (default the platform mirror's python:3.12-slim, pinned there by digest; the wheel is pure Python)
#
# Then point idp-sandbox at it: IDP_SANDBOX_FILECHECK_IMAGE=<TAG>. The image has no ENTRYPOINT: the service passes the whole fixed
# command, python -I -B /usr/local/bin/filecheck <expected sha256> /in/f.<ext>.
set -euo pipefail
cd "$(dirname "$0")/../.."
SHA256=33e4fb41ca352810eb4e9838aa0d82d6888a5f8bf682f43e99cce5faa666255c   # the pin lives in fetch-wheel.sh too (pypdf 6.21.4, the office image's as well)
FILE=pypdf-6.21.4-py3-none-any.whl
TAG="${1:-idp-sandbox-filecheck:dev}"
BASE="${BASE:-ghcr.io/idp-xyz/mirror:public.ecr.aws__docker__library__python__3.12-slim}"
src="$(bash deploy/filecheck/fetch-wheel.sh)"   # checked against SHA256 there; the build context below holds only what was checked
echo "$SHA256  $src" | sha256sum -c --quiet -
OUT=build/filecheck/ctx
rm -rf "$OUT" && mkdir -p "$OUT/wheels" && chmod -R a+rX "$OUT" 2>/dev/null || true
install -m 0644 "$src" "$OUT/wheels/$FILE"
install -m 0755 deploy/filecheck/filecheck "$OUT/filecheck"
cp deploy/filecheck/Dockerfile "$OUT/"
bash deploy/pull-image.sh "$BASE" 2>/dev/null || true   # with retries, so that docker build does not pull the base (a mirror name)
DOCKER_BUILDKIT=1 docker build --network none -q --build-arg "BASE=$BASE" -t "$TAG" "$OUT" >/dev/null
tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT
chmod 0755 "$tmp"   # the container runs as 65534: what it reads must be readable by others whatever the umask of the caller is
printf 'hello 世界\n' > "$tmp/f.txt"
chmod 0644 "$tmp/f.txt"
want="$(sha256sum "$tmp/f.txt" | cut -d' ' -f1)"
name="claude-fc-smoke-$$-$RANDOM"
got="$(docker run --rm --name "$name" --network none --read-only --cap-drop ALL --security-opt no-new-privileges --user 65534:65534 \
  --memory 512m --memory-swap 512m --cpus 1 --pids-limit 16 --ulimit nofile=64 --ulimit fsize=0 --tmpfs /tmp:rw,noexec,nosuid,nodev,size=8m \
  --log-driver none --mount type=bind,src="$tmp/f.txt",dst=/in/f.txt,readonly "$TAG" python -I -B /usr/local/bin/filecheck "$want" /in/f.txt)"
[[ "$got" == *'"verdict":"ok"'* && "$got" == *"hello 世界"* && "$got" == *"$want"* ]] || { echo "filecheck: the smoke run answered: $got" >&2; exit 1; }
v="$(docker run --rm --name "claude-fc-smoke2-$$-$RANDOM" --network none --read-only --cap-drop ALL --user 65534:65534 --log-driver none "$TAG" python -I -B -c 'import pypdf; print(pypdf.__version__)')"
[[ "$v" == "6.21.4" ]] || { echo "filecheck: pypdf answers '$v', not 6.21.4" >&2; exit 1; }
echo "OK: $TAG $(docker image inspect --format '{{.Id}} {{.Size}}' "$TAG" | cut -c1-40)… pypdf $v sha256 ${SHA256:0:12}…"
