#!/usr/bin/env bash
set -euo pipefail

# Match the branch prefixes in .github/workflows/pull-request-check.yml.
pr_branch_prefixes='feature/|bugfix/|release/|hotfix/|support/|releasing/|dependabot/'

usage() {
  cat >&2 <<USAGE
Usage:
  scripts/agent-safe-git.sh push [branch]
  scripts/agent-safe-git.sh cherry-pick [options] <commit>...
  scripts/agent-safe-git.sh cherry-pick --continue|--skip|--abort|--quit

Set AGENT_SAFE_GIT_DRY_RUN=1 to print the Git command without running it.

Push branch prefixes: $pr_branch_prefixes
Protected branch names, including main, master, and release-1.1, are rejected.

Cherry-pick options:
  -x, -n, --no-commit, --ff, --allow-empty,
  --allow-empty-message, --keep-redundant-commits,
  -m <parent-number>, --mainline <parent-number>
USAGE
}

safe_push() {
  if [[ $# -gt 1 ]]; then
    usage
    return 2
  fi

  local branch="${1:-}"
  if [[ -z "$branch" ]]; then
    branch="$(git branch --show-current)"
  fi

  if [[ -z "$branch" ]]; then
    echo "Refusing to push: current branch could not be determined." >&2
    return 2
  fi

  if ! git check-ref-format --branch "$branch" >/dev/null 2>&1; then
    echo "Refusing to push invalid branch name: $branch" >&2
    return 2
  fi

  if [[ ! "$branch" =~ ^($pr_branch_prefixes) ]]; then
    case "$branch" in
      main*|master*|release*|releasing-*)
        echo "Refusing to push protected branch: $branch" >&2
        return 2
        ;;
    esac
    echo "Refusing to push branch outside allowed prefixes: $branch" >&2
    printf 'Allowed prefixes: %s\n' "$pr_branch_prefixes" >&2
    return 2
  fi

  if [[ "${AGENT_SAFE_GIT_DRY_RUN:-${AGENT_SAFE_PUSH_DRY_RUN:-}}" == "1" ]]; then
    printf 'git push origin %s\n' "$branch"
    return 0
  fi
  exec git push origin "$branch"
}

safe_cherry_pick() {
  if [[ $# -eq 0 ]]; then
    usage
    return 2
  fi

  case "$1" in
    --continue|--skip|--abort|--quit)
      if [[ $# -ne 1 ]]; then
        echo "Refusing cherry-pick: $1 must be used alone." >&2
        return 2
      fi
      if [[ "${AGENT_SAFE_GIT_DRY_RUN:-}" == "1" ]]; then
        printf 'git cherry-pick %s\n' "$1"
        return 0
      fi
      exec env GIT_EDITOR=true git cherry-pick "$1"
      ;;
  esac

  local expect_mainline=0
  local revision_count=0
  local arg
  for arg in "$@"; do
    if [[ "$expect_mainline" == "1" ]]; then
      if [[ ! "$arg" =~ ^[1-9][0-9]*$ ]]; then
        echo "Refusing cherry-pick: mainline parent must be a positive integer." >&2
        return 2
      fi
      expect_mainline=0
      continue
    fi

    case "$arg" in
      -x|-n|--no-commit|--ff|--allow-empty|--allow-empty-message|--keep-redundant-commits)
        ;;
      -m|--mainline)
        expect_mainline=1
        ;;
      --mainline=*)
        local parent="${arg#--mainline=}"
        if [[ ! "$parent" =~ ^[1-9][0-9]*$ ]]; then
          echo "Refusing cherry-pick: mainline parent must be a positive integer." >&2
          return 2
        fi
        ;;
      --*)
        echo "Refusing unsupported cherry-pick option: $arg" >&2
        return 2
        ;;
      -*)
        echo "Refusing unsupported cherry-pick option: $arg" >&2
        return 2
        ;;
      *)
        revision_count=$((revision_count + 1))
        ;;
    esac
  done

  if [[ "$expect_mainline" == "1" ]]; then
    echo "Refusing cherry-pick: missing mainline parent number." >&2
    return 2
  fi

  if [[ "$revision_count" -eq 0 ]]; then
    echo "Refusing cherry-pick: at least one commit or revision is required." >&2
    return 2
  fi

  if [[ "${AGENT_SAFE_GIT_DRY_RUN:-}" == "1" ]]; then
    printf 'git cherry-pick'
    printf ' %q' "$@"
    printf '\n'
    return 0
  fi

  exec env GIT_EDITOR=true git cherry-pick --no-edit "$@"
}

if [[ $# -eq 0 ]]; then
  usage
  exit 2
fi

command="$1"
shift

case "$command" in
  push)
    safe_push "$@"
    ;;
  cherry-pick)
    safe_cherry_pick "$@"
    ;;
  -h|--help|help)
    usage
    ;;
  *)
    echo "Refusing unsupported Git operation: $command" >&2
    usage
    exit 2
    ;;
esac
