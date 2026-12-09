#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat >&2 <<'USAGE'
Usage:
  scripts/codex-go-test.sh [--dry-run] [--log /tmp/file.log] [go test args...]

Runs go test with a stable per-user cache. Set GOCACHE to override it.
Set KUBEBUILDER_ASSETS when envtest binaries are outside the default location.

Examples:
  scripts/codex-go-test.sh ./pkg/operations -count=1
  scripts/codex-go-test.sh ./controllers/workloads -run TestAPIs -count=1
  scripts/codex-go-test.sh --log /tmp/task-tests.log ./controllers/workloads -count=1
USAGE
}

if [[ "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then
  usage
  exit 0
fi
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/codex-validation-common.sh"
shift "$wrapper_argc"

gocache="${GOCACHE:-/tmp/kubeblocks-codex-gocache-${UID}}"

if [[ "$dry_run" == "1" ]]; then
  printf 'env GOCACHE=%q' "$gocache"
  if [[ -n "${KUBEBUILDER_ASSETS:-}" ]]; then
    printf ' KUBEBUILDER_ASSETS=%q' "$KUBEBUILDER_ASSETS"
  fi
  printf ' go test'
  if (( $# > 0 )); then
    printf ' %q' "$@"
  fi
  printf '\n'
  [[ -z "$log_file" ]] || printf 'Log: %s\n' "$log_file"
  exit 0
fi

prepare_log
exec env GOCACHE="$gocache" go test "$@"
