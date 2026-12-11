#!/usr/bin/env bash
set -euo pipefail

# Backward-compatible entry point. New Git operations belong in
# codex-safe-git.sh so the project policy only needs one narrow wrapper.
exec "$(dirname "$0")/codex-safe-git.sh" push "$@"
