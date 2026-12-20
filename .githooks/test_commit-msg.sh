#!/bin/sh
set -eu

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
msg=$(mktemp)
trap 'rm -f "$msg"' EXIT
printf 'test commit message\n' >"$msg"

allowed_out=$(cd "$root" && GIT_AUTHOR_NAME='Matthew Schulkind' GIT_AUTHOR_EMAIL='matt.schulkind@hyperscience.ai' GIT_COMMITTER_NAME='Matthew Schulkind' GIT_COMMITTER_EMAIL='matt.schulkind@hyperscience.ai' .githooks/commit-msg "$msg" 2>&1) || {
  printf 'test_commit-msg: allowed identity was rejected:\n%s\n' "$allowed_out" >&2
  exit 1
}

reject_worker() {
  set +e
  rejected_out=$(cd "$root" && "$@" .githooks/commit-msg "$msg" 2>&1)
  rejected_status=$?
  set -e
  if [ "$rejected_status" -eq 0 ]; then
    printf 'test_commit-msg: disallowed Worker <worker@local> was accepted\n' >&2
    exit 1
  fi
  case "$rejected_out" in
    *"commit-msg: refused: disallowed Git commit identity."*"Worker <worker@local>"*) ;;
    *)
      printf 'test_commit-msg: rejection lacked clear identity detail:\n%s\n' "$rejected_out" >&2
      exit 1
      ;;
  esac
}

reject_worker \
  env GIT_AUTHOR_NAME='Worker' GIT_AUTHOR_EMAIL='worker@local' \
  GIT_COMMITTER_NAME='Matthew Schulkind' GIT_COMMITTER_EMAIL='matt.schulkind@hyperscience.ai'

reject_worker \
  env GIT_AUTHOR_NAME='Matthew Schulkind' GIT_AUTHOR_EMAIL='matt.schulkind@hyperscience.ai' \
  GIT_COMMITTER_NAME='Worker' GIT_COMMITTER_EMAIL='worker@local'

printf 'test_commit-msg: allowed identity accepted; disallowed author and committer rejected\n'
