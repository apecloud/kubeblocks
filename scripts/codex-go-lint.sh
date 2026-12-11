#!/usr/bin/env bash
set -euo pipefail

if [[ "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then
  echo 'Usage: scripts/codex-go-lint.sh [--dry-run] [--log /tmp/file.log]'
  echo 'Runs make lint in the current worktree.'
  exit 0
fi

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "$script_dir/codex-validation-common.sh"
if (( $# != wrapper_argc )); then
  echo 'Lint runs the full make lint target; package arguments are not supported.' >&2
  exit 2
fi
exec "$script_dir/codex-make.sh" "$@" lint
