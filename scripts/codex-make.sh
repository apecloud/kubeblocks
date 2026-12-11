#!/usr/bin/env bash
set -euo pipefail

targets='help all fmt vet goimports generate manifests test-go-generate manager-go-generate client-sdk-gen mod-download mod-vendor module doc api-doc manager dataprotection kbagent helmhook build-checks test test-fast race cover-report check-license-header lint'
if [[ "${1:-}" == -h || "${1:-}" == --help ]]; then
  echo 'Usage: scripts/codex-make.sh [--dry-run] [--log /tmp/file.log] <target>...'
  printf 'Supported targets: %s\n' "$targets"
  exit 0
fi

source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/codex-validation-common.sh"
shift "$wrapper_argc"
if (( $# == 0 )); then
  echo 'Specify at least one make target' >&2
  exit 2
fi
for target in "$@"; do
  case " $targets " in
    *" $target "*) ;;
    *) printf 'Unsupported make target or option: %s\n' "$target" >&2; exit 2 ;;
  esac
done
if [[ "$dry_run" == 1 ]]; then
  printf 'make'
  printf ' %q' "$@"
  printf '\n'
  [[ -z "$log_file" ]] || printf 'Log: %s\n' "$log_file"
  exit 0
fi
prepare_log
exec make "$@"
