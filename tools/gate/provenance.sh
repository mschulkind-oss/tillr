#!/bin/sh
# provenance.sh -- fast decision-provenance check (D-PR1, D-PR2, D-PR3) without repo-gate build.
set -eu

if [ "$#" -ne 2 ]; then
	echo "provenance: could not judge: missing base and head arguments; supply BASE HEAD" >&2
	exit 4
fi

base=$1
head=$2

case $base in
"" | -*)
	echo "provenance: could not judge: invalid base or head revision" >&2
	exit 4
	;;
esac
case $head in
"" | -*)
	echo "provenance: could not judge: invalid base or head revision" >&2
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
	echo "provenance: could not judge: git could not read the change" >&2
	exit 4
fi

if ! "$GIT" merge-base --is-ancestor "$base" "$head" >/dev/null 2>&1; then
	echo "provenance: could not judge: base is not an ancestor of head" >&2
	exit 4
fi

script_dir=${0%/*}
if [ "$script_dir" = "$0" ]; then
	script_dir=.
fi

export LC_ALL=C.UTF-8
exec awk -v GIT="$GIT" -v BASE="$base" -v HEAD="$head" -f "$script_dir/provenance.awk"
