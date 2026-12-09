#!/bin/sh
# scratch.sh -- fast whole-tree scratch citation check without repo-gate build.
set -eu

if ! command -v git >/dev/null 2>&1; then
	echo 'scratch: could not judge: git not found' >&2
	exit 4
fi

list_file=$(mktemp "${TMPDIR:-/tmp}/scratch-list.XXXXXX") || {
	echo 'scratch: could not judge: mktemp failed' >&2
	exit 4
}
hits_file=$(mktemp "${TMPDIR:-/tmp}/scratch-hits.XXXXXX") || {
	rm -f "$list_file"
	echo 'scratch: could not judge: mktemp failed' >&2
	exit 4
}
trap 'rm -f "$list_file" "$hits_file"' EXIT

if ! git ls-files -z -- '*.md' >"$list_file"; then
	echo 'scratch: could not judge: git ls-files failed' >&2
	exit 4
fi
[ -s "$list_file" ] || exit 0

rc=0
if command -v rg >/dev/null 2>&1; then
	xargs -0 -r sh -c '
		rg --no-config -a -l -0 -F -e ".yolo/durable" -e "YOLO_DURABLE_DIR" -- "$@"
		grc=$?
		if [ "$grc" -gt 1 ]; then
			exit 255
		fi
		exit 0
	' _ <"$list_file" >"$hits_file" || rc=$?
	if [ "$rc" -ne 0 ]; then
		echo 'scratch: could not judge: rg failed' >&2
		exit 4
	fi
else
	xargs -0 -r sh -c '
		LC_ALL=C grep -a -l -Z -F -e ".yolo/durable" -e "YOLO_DURABLE_DIR" -- "$@"
		grc=$?
		if [ "$grc" -gt 1 ]; then
			exit 255
		fi
		exit 0
	' _ <"$list_file" >"$hits_file" || rc=$?
	if [ "$rc" -ne 0 ]; then
		echo 'scratch: could not judge: grep failed' >&2
		exit 4
	fi
fi
[ -s "$hits_file" ] || exit 0

awk_rc=0
LC_ALL=C awk '
BEGIN {
	RS = "\0"
	n = 0
	while ((rc = (getline path < "-")) > 0) {
		if (path != "") {
			paths[++n] = path
		}
	}
	if (rc < 0) {
		print "scratch: could not judge: cannot read hit list" > "/dev/stderr"
		exit 4
	}
	close("-")

	RS = "\r\n|\r|\n"
	found = 0
	prefix = "yolo-packs/tillr/files/local/share/tillr/"
	for (i = 1; i <= n; i++) {
		path = paths[i]
		in_fence = 0
		excused = path
		if (substr(excused, 1, length(prefix)) == prefix) {
			rest = substr(excused, length(prefix) + 1)
			excused = (substr(rest, 1, 5) == "docs/") ? rest : ("tools/" rest)
		}
		fnr = 0
		while ((rc = (getline line < path)) > 0) {
			fnr++
			if (index(line, "```") > 0 || index(line, "~~~") > 0) {
				trimmed_left = line
				sub(/^[ \t\v\f\r]+/, "", trimmed_left)
				if (substr(trimmed_left, 1, 3) == "```" || substr(trimmed_left, 1, 3) == "~~~") {
					in_fence = !in_fence
					continue
				}
			}
			if (in_fence) continue
			if (index(line, ".yolo/durable") == 0 && index(line, "YOLO_DURABLE_DIR") == 0) continue
			if (excused == "docs/reference/tillr-distribution.md" && index(line, "$YOLO_DURABLE_DIR/bin") > 0) continue
			if (excused == "tools/tillr-view/README.md" && index(line, "tillr-observatory/<key>/`, where `<key>`") > 0) continue
			if (excused == "tools/tillr-view/README.md" && index(line, "`<checkout>/.yolo/durable/tillr-observatory/logs/<hostname>-<port>/` and prints it at") > 0) continue
			trimmed = line
			gsub(/^[ \t\v\f\r]+|[ \t\v\f\r]+$/, "", trimmed)
			printf "%s:%d: %s\n", path, fnr, trimmed
			found = 1
		}
		if (rc < 0) {
			printf "scratch: could not judge: cannot read %s\n", path > "/dev/stderr"
			exit 4
		}
		close(path)
	}
	exit found
}
' <"$hits_file" || awk_rc=$?
exit "$awk_rc"
