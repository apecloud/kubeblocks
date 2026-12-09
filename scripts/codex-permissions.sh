#!/usr/bin/env bash
set -euo pipefail

# Print proposals for human review. This script never runs the proposed command
# or reads or changes Codex settings and approval rules.
usage() {
  cat <<'USAGE'
Usage:
  scripts/codex-permissions.sh list
  scripts/codex-permissions.sh <action> [--wrapper-dir /absolute/path/to/scripts]

Actions: test, lint, generate, manifests, push, cherry-pick

Print one narrow prefix_rule proposal for review with a real execution request.
Run the underlying wrapper directly from the target worktree. Approval remains a
user decision; a proposal does not grant permission or bypass the sandbox.

Validation and Git wrappers are local prerequisites, not bundled with this helper.
By default they are looked up beside this script. Use --wrapper-dir to select an
existing installation explicitly. Review its contents before approving it.
USAGE
}

if [[ "${1:-}" == -h || "${1:-}" == --help ]]; then
  usage
  exit 0
fi

if [[ "${1:-}" == list && $# == 1 ]]; then
  cat <<'ACTIONS'
test         Go tests through codex-go-test.sh (test code may run subprocesses).
lint         Full make lint through codex-go-lint.sh (also generates code).
generate     codex-make.sh with generate as its first target.
manifests    codex-make.sh with manifests as its first target.
push         Push through codex-safe-git.sh push (writes to origin).
cherry-pick  Cherry-pick through codex-safe-git.sh (changes the worktree/index).
ACTIONS
  exit 0
fi

action="${1:-}"
case "$action" in
  test) wrapper=codex-go-test.sh; subcommand= ;;
  lint) wrapper=codex-go-lint.sh; subcommand= ;;
  generate|manifests) wrapper=codex-make.sh; subcommand="$action" ;;
  push|cherry-pick) wrapper=codex-safe-git.sh; subcommand="$action" ;;
  *) printf 'Unsupported action: %s\n' "$action" >&2; usage >&2; exit 2 ;;
esac
shift

case "${BASH_SOURCE[0]}" in
  */*) wrapper_dir="${BASH_SOURCE[0]%/*}/" ;;
  *) wrapper_dir=. ;;
esac
if (( $# != 0 )); then
  if [[ $# != 2 || "$1" != --wrapper-dir || "$2" != /* ]]; then
    echo 'Expected only --wrapper-dir /absolute/path/to/scripts after the action.' >&2
    exit 2
  fi
  wrapper_dir="$2"
fi
if [[ ! -d "$wrapper_dir" ]]; then
  printf 'Wrapper directory does not exist: %s\n' "$wrapper_dir" >&2
  exit 2
fi
# A trailing slash preserves directory names ending in a newline across
# command substitution so the control-character check can reject them.
wrapper_dir="$(CDPATH= cd -P -- "$wrapper_dir" && printf '%s/' "${PWD%/}")"
wrapper_path="$wrapper_dir$wrapper"
# Reject control characters so output stays one reviewable JSON record.
if [[ "$wrapper_path" == *[$'\001'-$'\037'$'\177']* ]]; then
  echo 'Wrapper paths must not contain control characters.' >&2
  exit 2
fi
if [[ ! -f "$wrapper_path" || ! -x "$wrapper_path" ]]; then
  printf 'Required executable wrapper is missing: %s\n' "$wrapper_path" >&2
  echo 'Provide an existing reviewed wrapper installation with --wrapper-dir.' >&2
  exit 2
fi
case "$action" in
  test|lint|generate|manifests)
    companion="${wrapper_dir}codex-validation-common.sh"
    if [[ ! -f "$companion" || ! -r "$companion" ]]; then
      echo 'Required companion codex-validation-common.sh is missing.' >&2
      exit 2
    fi
    ;;
esac
if [[ "$action" == lint && ( ! -f "${wrapper_dir}codex-make.sh" || ! -x "${wrapper_dir}codex-make.sh" ) ]]; then
  echo 'Required companion codex-make.sh is missing or not executable.' >&2
  exit 2
fi

json_path="${wrapper_path//\\/\\\\}"
json_path="${json_path//\"/\\\"}"
printf '{"prefix_rule":["%s"' "$json_path"
[[ -z "$subcommand" ]] || printf ',"%s"' "$subcommand"
printf ']}\n'

case "$action" in
  test)
    echo 'Scope: this Go-test wrapper and its arguments; review the test code.'
    echo 'Prerequisites: Go, envtest binaries via KUBEBUILDER_ASSETS, and a writable GOCACHE.'
    ;;
  lint)
    echo 'Scope: the full make lint wrapper; lint also runs code generation and may fetch tools.'
    ;;
  generate|manifests)
    printf 'Scope: codex-make.sh %s and following supported target arguments.\n' "$action"
    echo 'Place the target immediately after the wrapper; --log before the target does not match this prefix.'
    echo 'Generation can update tracked files and fetch build tools.'
    ;;
  push)
    echo 'Scope: safe-git push only; allowed branch prefixes are enforced by that wrapper.'
    echo 'Verify origin and the intended branch before the execution request.'
    ;;
  cherry-pick)
    echo 'Scope: safe-git cherry-pick only, including supported recovery options.'
    echo 'Review the selected commits and worktree state before the execution request.'
    ;;
esac
echo 'Request only the action needed now. This helper does not execute or install approvals.'
