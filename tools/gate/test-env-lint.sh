#!/bin/sh
# test-env-lint.sh -- fast pre-filter for test-env-lint without repo-gate build when no
# changed *_test.go file can contain a banned os.Setenv/os.Unsetenv/os.Chdir call.
set -eu

if [ "$#" -ne 2 ]; then
	echo "test-env-lint: could not judge: missing base and head arguments; supply BASE HEAD" >&2
	exit 4
fi

base=$1
head=$2

case $base in
"" | -*)
	echo "test-env-lint: could not judge: invalid base or head revision" >&2
	exit 4
	;;
esac
case $head in
"" | -*)
	echo "test-env-lint: could not judge: invalid base or head revision" >&2
	exit 4
	;;
esac

find_real_git() {
	old_ifs=$IFS
	IFS=:
	for dir in $PATH; do
		[ -n "$dir" ] || continue
		cand="$dir/git"
		if [ -x "$cand" ] && [ ! -d "$cand" ]; then
			case $(head -c 512 "$cand" 2>/dev/null | tr -d '\0' || :) in
			"#!"*"_yg_tool=git"* | "#!"*"YOLO_BLOCK_CONFIG"* | "#!"*"tillr-git-guard"*)
				continue
				;;
			esac
			IFS=$old_ifs
			printf '%s\n' "$cand"
			return 0
		fi
	done
	IFS=$old_ifs
	printf '%s\n' git
}

GIT=$(find_real_git)

if ! "$GIT" rev-parse "$base^{commit}" "$head^{commit}" >/dev/null 2>&1; then
	echo "test-env-lint: could not judge: git could not read the change" >&2
	exit 4
fi

if ! "$GIT" merge-base --is-ancestor "$base" "$head" >/dev/null 2>&1; then
	echo "test-env-lint: could not judge: base is not an ancestor of head" >&2
	exit 4
fi

changed=$("$GIT" -c core.quotePath=false diff --name-only --diff-filter=ACMR --no-renames "$base" "$head" -- '*_test.go')
[ -n "$changed" ] || exit 0

candidates=
old_ifs=$IFS
IFS='
'
for p in $changed; do
	[ -n "$p" ] || continue
	case $p in
	yolo-packs/*/files/*) continue ;;
	.forks/* | */.forks/* | node_modules/* | */node_modules/* | .yolo/* | */.yolo/*) continue ;;
	*_test.go) ;;
	*) continue ;;
	esac
	if [ -z "$candidates" ]; then
		candidates=$p
	else
		candidates="$candidates
$p"
	fi
done

if [ -z "$candidates" ]; then
	IFS=$old_ifs
	exit 0
fi

# Only invoke repo-gate (which parses Go ASTs) if at least one changed *_test.go file
# in head both imports "os" and mentions Setenv, Unsetenv, or Chdir.
# A banned call is <os alias>.Setenv/Unsetenv/Chdir, so t.Setenv and t.Chdir (common) are
# not candidates. Run repo-gate only when a file spells os.<banned> or imports "os" under
# an alias or dot (where the alias could hide the call from a plain os. match).
if ! "$GIT" grep -q -E 'os[[:space:]]*\.[[:space:]]*(Setenv|Unsetenv|Chdir)' "$head" -- $candidates 2>/dev/null &&
	! "$GIT" grep -q -E '[A-Za-z_.][A-Za-z0-9_]*[[:space:]]+["`]os["`]' "$head" -- $candidates 2>/dev/null; then
	IFS=$old_ifs
	exit 0
fi
IFS=$old_ifs

script_dir=${0%/*}
if [ "$script_dir" = "$0" ]; then
	script_dir=.
fi
exec "$script_dir/repo-gate" test-env-lint "$base" "$head"
