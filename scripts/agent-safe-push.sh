#!/usr/bin/env bash
set -euo pipefail

# Keep branch validation in the shared Git wrapper.
exec "$(dirname "$0")/agent-safe-git.sh" push "$@"
