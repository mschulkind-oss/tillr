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

is_git_guard_script() {
	{
		IFS= read -r line || return 1
		case $line in
		"#!"*) ;;
		*) return 1 ;;
		esac
		case $line in
		*"_yg_tool=git"* | *"YOLO_BLOCK_CONFIG"* | *"tillr-git-guard"*)
			return 0
			;;
		esac
		i=0
		while [ "$i" -lt 20 ] && IFS= read -r line; do
			case $line in
			*"_yg_tool=git"* | *"YOLO_BLOCK_CONFIG"* | *"tillr-git-guard"*)
				return 0
				;;
			esac
			i=$((i + 1))
		done
		return 1
	} <"$1" 2>/dev/null
}

find_real_git() {
	old_ifs=$IFS
	IFS=:
	for dir in $PATH; do
		[ -n "$dir" ] || continue
		cand="$dir/git"
		if [ -x "$cand" ] && [ ! -d "$cand" ]; then
			if is_git_guard_script "$cand"; then
				continue
			fi
			IFS=$old_ifs
			printf '%s\n' "$cand"
			return 0
		fi
	done
	IFS=$old_ifs
	printf '%s\n' git
}

GIT=$(find_real_git)

rc=0
"$GIT" merge-base --is-ancestor "$base^{commit}" "$head^{commit}" >/dev/null 2>&1 || rc=$?
if [ "$rc" -eq 1 ]; then
	echo "provenance: could not judge: base is not an ancestor of head" >&2
	exit 4
elif [ "$rc" -ne 0 ]; then
	echo "provenance: could not judge: git could not read the change" >&2
	exit 4
fi

script_dir=${0%/*}
if [ "$script_dir" = "$0" ]; then
	script_dir=.
fi

export LC_ALL=C.UTF-8
exec awk -b -v GIT="$GIT" -v BASE="$base" -v HEAD="$head" -f "$script_dir/provenance.awk"
