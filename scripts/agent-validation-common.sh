#!/usr/bin/env bash

# Shared wrapper options; leave the remaining arguments in the caller's argv.
dry_run=0
log_file=""
wrapper_argc=0
while (( wrapper_argc < $# )); do
  args=("$@")
  case "${args[$wrapper_argc]}" in
    --dry-run) dry_run=1; wrapper_argc=$((wrapper_argc + 1)) ;;
    --log)
      if (( wrapper_argc + 1 >= $# )) || [[ -z "${args[$((wrapper_argc + 1))]}" ]]; then
        echo '--log requires a file path' >&2
        exit 2
      fi
      log_file="${args[$((wrapper_argc + 1))]}"
      wrapper_argc=$((wrapper_argc + 2))
      ;;
    --) wrapper_argc=$((wrapper_argc + 1)); break ;;
    *) break ;;
  esac
done

prepare_log() {
  [[ -n "$log_file" ]] || return 0
  local temp_root parent existing_parent target
  temp_root="$(cd -- /tmp && pwd -P)"
  case "$log_file" in
    /tmp/*|"$temp_root"/*) ;;
    *) echo 'Log files must be under /tmp' >&2; exit 2 ;;
  esac
  case "$log_file" in
    */../*|*/..|*/.|*/) echo 'Specify a log file under /tmp without parent traversal' >&2; exit 2 ;;
  esac

  parent="$(dirname -- "$log_file")"
  existing_parent="$parent"
  while [[ ! -d "$existing_parent" ]]; do
    existing_parent="$(dirname -- "$existing_parent")"
  done
  case "$(cd -- "$existing_parent" && pwd -P)/" in
    "$temp_root/"*) ;;
    *) echo 'Log directory resolves outside /tmp' >&2; exit 2 ;;
  esac

  mkdir -p -- "$parent"
  parent="$(cd -- "$parent" && pwd -P)"
  case "$parent/" in
    "$temp_root/"*) ;;
    *) echo 'Log directory resolves outside /tmp' >&2; exit 2 ;;
  esac
  target="$parent/$(basename -- "$log_file")"
  if [[ -L "$target" ]]; then
    echo 'Log file must not be a symbolic link' >&2
    exit 2
  fi
  printf 'Log: %s\n' "$log_file"
  exec >"$target" 2>&1
}
