#!/usr/bin/env bash
# Every base image this repository builds on is the platform mirror's (see check-images.py for the rules). CI runs it next to the check of the source registries.
#   bash deploy/check-images.sh [DIR]
exec python3 "$(dirname "$0")/check-images.py" "$@"
