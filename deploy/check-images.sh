#!/usr/bin/env bash
# Every base image this repository builds on is named by the platform's mirror (ghcr.io/idp-xyz/mirror:<tag>, whose digest releases/mirror-images.yaml pins), not by
# a floating name from Docker Hub or by its source: the FROM lines of the Dockerfiles, the default of every ARG that holds an image, and the BASE defaults of the build scripts
# (delivered-files-design-v2.md appendix 4, 4). CI runs it next to the check of the source registries.
#
#   bash deploy/check-images.sh [DIR]     DIR defaults to the repository; exit 1 and a line for each name that is not the mirror's
set -uo pipefail
root="${1:-$(dirname "$0")/..}"
cd "$root" || exit 2
mirror='ghcr.io/idp-xyz/mirror:'
bad=0
note() { echo "$1: $2" >&2; bad=1; }
while IFS= read -r f; do
  while IFS= read -r line; do
    img="$(sed -E 's/^FROM[[:space:]]+(--platform=[^[:space:]]+[[:space:]]+)?([^[:space:]]+).*/\2/' <<<"$line")"
    case "$img" in scratch|'${'*|"$mirror"*) ;; *) note "$f" "FROM $img is not the mirror's";; esac
  done < <(grep -E '^FROM[[:space:]]' "$f" | grep -vE '^FROM[[:space:]]+(--platform=[^[:space:]]+[[:space:]]+)?[A-Za-z0-9_-]+([[:space:]]+AS[[:space:]]|[[:space:]]*$)' || true)
  while IFS= read -r line; do
    val="${line#*=}"
    case "$val" in "$mirror"*) ;; *[:/]*) note "$f" "ARG default $val is not the mirror's";; esac
  done < <(grep -E '^ARG[[:space:]]+[A-Za-z_]+=' "$f" || true)
done < <(git ls-files 'Dockerfile*' '**/Dockerfile*' 2>/dev/null; find . -name 'Dockerfile*' -not -path './.git/*' -not -path './build/*' 2>/dev/null | sed 's|^\./||')
while IFS= read -r line; do
  f="${line%%:*}"; val="$(sed -E 's/.*BASE:-([^}]*)\}.*/\1/' <<<"$line")"
  case "$val" in "$mirror"*|'$'*) ;; *) note "$f" "BASE default $val is not the mirror's";; esac
done < <(grep -rnE 'BASE="?\$\{BASE:-' --include='*.sh' . 2>/dev/null | grep -v '^./build/')
exit $bad
