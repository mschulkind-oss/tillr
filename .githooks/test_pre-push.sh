#!/bin/sh
set -eu

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT

fail() {
  printf 'test_pre-push: %s\n' "$*" >&2
  exit 1
}

mkdir "$scratch/bin"
export GATE_LOG="$scratch/gate.log"
export GATE_STATUS=0
cat >"$scratch/bin/tillr-gate" <<'SH'
#!/bin/sh
set -eu
printf '%s\n' "$@" >>"$GATE_LOG"
[ "$(git rev-parse HEAD)" = "$EXPECTED_HEAD" ]
[ "$(cat candidate.txt)" = 'pushed bytes' ]
[ -f hidden/tracked ]
if read -r line; then
  echo 'stub gate received push tuples' >&2
  exit 1
fi
if [ "$GATE_STATUS" -ne 0 ]; then
  echo 'FAIL example.test/failing-package'
fi
exit "$GATE_STATUS"
SH
chmod +x "$scratch/bin/tillr-gate"

cd "$scratch"
git init -q -b main repo
cd repo
git config user.name 'Hook Test'
git config user.email 'hook-test@example.invalid'
printf 'base bytes\n' >candidate.txt
mkdir hidden
: >hidden/tracked
git add candidate.txt hidden/tracked
git -c core.hooksPath=/dev/null commit -qm base
base=$(git rev-parse HEAD)
printf 'pushed bytes\n' >candidate.txt
git -c core.hooksPath=/dev/null commit -qam candidate
head=$(git rev-parse HEAD)
git checkout -q --detach "$base"
git sparse-checkout set --no-cone /candidate.txt
printf 'dirty bytes\n' >candidate.txt
zero=$(printf '%s' "$head" | tr 'abcdef0123456789' '0')

# With no git or mktemp on PATH, skipped refs must use only shell builtins.
topic="refs/heads/main $head refs/heads/topic $base"
tag="refs/tags/v1 $head refs/tags/v1 $zero"
delete="(delete) $zero refs/heads/main $base"
printf '%s\n' "$topic" "$tag" | PATH="$scratch/bin" "$root/.githooks/pre-push" || fail 'topic or tag was rejected'
printf '%s\n' "$delete" | PATH="$scratch/bin" "$root/.githooks/pre-push" || fail 'deletion was rejected'
[ ! -e "$GATE_LOG" ] || fail 'a skipped ref ran the gate'

export PATH="$scratch/bin:$PATH" EXPECTED_HEAD="$head"
check_call() {
  set -- "$1" "$(sed -n '3p' "$GATE_LOG")"
  case "$2" in "${TMPDIR:-${YOLO_DURABLE_DIR:-/tmp}}"/tillr-pre-push.*/candidate) ;; *) fail "unexpected candidate path: $2" ;; esac
  expected=$(printf '%s\n' go-affected --root "$2" --base "$1" --head "$head" --shared-verdicts --landlock)
  [ "$(cat "$GATE_LOG")" = "$expected" ] || fail "wrong gate arguments or call count: $(cat "$GATE_LOG")"
  [ "$(git worktree list --porcelain | grep -c '^worktree ')" -eq 1 ] || fail 'candidate worktree is still registered'
  [ ! -e "${2%/candidate}" ] || fail 'candidate scratch directory was left behind'
  [ "$(git rev-parse HEAD)" = "$base" ] && [ "$(cat candidate.txt)" = 'dirty bytes' ] && [ ! -e hidden/tracked ] || fail 'original worktree changed'
  rm "$GATE_LOG"
}

main="refs/heads/topic $head refs/heads/main $base"
printf '%s\n' "$topic" "$main" "$tag" "$delete" | GIT_DIR=.git "$root/.githooks/pre-push" || fail 'passing gate was rejected'
check_call "$base"

if rejected_out=$(printf '%s\n' "$main" | GATE_STATUS=1 "$root/.githooks/pre-push" 2>&1); then
  fail 'failing gate was accepted'
fi
case "$rejected_out" in
  *'FAIL example.test/failing-package'*'pre-push: refused: go-affected --landlock did not pass for refs/heads/main.'*'then retry.'*) ;;
  *) fail "refusal lacked package, check, or remedy: $rejected_out" ;;
esac
check_call "$base"

printf '%s\n' "refs/heads/topic $head refs/heads/main $zero" | "$root/.githooks/pre-push" || fail 'creation of main was rejected'
check_call "$(git hash-object -t tree --stdin </dev/null)"

printf 'test_pre-push: other refs and deletes skipped; main checks the pushed tree and respects the gate verdict\n'
