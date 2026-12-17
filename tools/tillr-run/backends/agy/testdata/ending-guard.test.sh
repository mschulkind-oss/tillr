#!/bin/sh
# Tests for run-agy's ending-contract guard (TILLR_NODE_ENDING_CONTRACT), via ending-guard.
# Run: sh tools/tillr-run/backends/agy/testdata/ending-guard.test.sh
set -eu

here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
agy_dir=$(CDPATH= cd -- "$here/.." && pwd)
run_agy=$agy_dir/run-agy
ending_guard=$agy_dir/ending-guard
fake_agy=$here/fake-agy.sh
verdict_contract='{"kind":"verdict","required_tools":["verdict","obstacle"],"max_nudges":2}'

root=$(mktemp -d "${TMPDIR:-/tmp}/run-agy-ending.XXXXXX")
trap 'rm -rf -- "$root"' EXIT INT TERM
failures=0

pass() { printf 'ok - %s\n' "$1"; }
fail() { printf 'not ok - %s: %s\n' "$1" "$2"; failures=$((failures + 1)); }

# new_case <name>: a fresh PATH with the fake agy, a target that is the cwd, a durable
# directory, and a staged brief with every section the preflight checks.
new_case() {
    case_dir=$root/$1
    mkdir -p "$case_dir/bin" "$case_dir/work" "$case_dir/durable" "$case_dir/lane" "$case_dir/calls"
    cp "$fake_agy" "$case_dir/bin/agy"
    chmod +x "$case_dir/bin/agy"
    brief=$case_dir/lane/brief.md
    for heading in Header Task 'Scope and boundaries' Seats 'Settled decisions' 'Facts carried' Method 'Verification commands' 'Report shape' 'Stop conditions'; do
        printf '## %s\n\nfilled.\n\n' "$heading"
    done > "$brief"
    printf 'footer\n' > "$case_dir/lane/ending-capability"
    printf '0\n' > "$case_dir/lane/brace-literals"
}

# run_case <record on turn, 0 for never> <contract json>: runs run-agy once, setting rc.
run_case() {
    rc=0
    (cd "$case_dir/work" && env PATH="$case_dir/bin:$PATH" FAKE_AGY_DIR="$case_dir/calls" \
        FAKE_RECORD_ON="$1" FAKE_ENDING_GUARD="$ending_guard" \
        TILLR_NODE_ENDING_CONTRACT="$2" YOLO_DURABLE_DIR="$case_dir/durable" \
        sh "$run_agy" --backend agy --model fake-high --brief "$brief" \
        >"$case_dir/stdout" 2>"$case_dir/stderr") || rc=$?
}

turns() { cat "$case_dir/calls/count" 2>/dev/null || echo 0; }

expect() { # <name> <want> <got>
    if [ "$2" = "$3" ]; then pass "$1"; else fail "$1" "want '$2', got '$3'"; fi
}

expect_grep() { # <name> <pattern> <file>
    if grep -q -- "$2" "$3"; then pass "$1"; else fail "$1" "'$2' not in $3"; fi
}

expect_absent() { # <name> <file>
    if [ -e "$2" ]; then fail "$1" "$2 exists"; else pass "$1"; fi
}

# A missing ending nudges once, naming the ending, and the nudged turn can satisfy it.
new_case missing-ending
run_case 2 "$verdict_contract"
expect "missing ending: run exits 0" 0 "$rc"
expect "missing ending: one nudge, two turns" 2 "$(turns)"
expect_grep "missing ending: nudge names the verdict record" 'record verdict' "$case_dir/calls/prompt-2"
expect_grep "missing ending: nudged turn records the verdict" '"tool":"verdict"' "$case_dir/durable/ending.json"
expect_grep "missing ending: stdout is the final turn's envelope" 'turn 2' "$case_dir/stdout"

# A satisfied ending exits cleanly on the first turn, with no nudge.
new_case satisfied-ending
run_case 1 "$verdict_contract"
expect "satisfied ending: run exits 0" 0 "$rc"
expect "satisfied ending: one turn, no nudge" 1 "$(turns)"
expect_grep "satisfied ending: stdout is the first envelope" 'turn 1' "$case_dir/stdout"

# An ending that never comes stops at max_nudges: the first turn plus two nudges, then a clean exit.
new_case capped-nudges
run_case 0 "$verdict_contract"
expect "capped nudges: run exits 0" 0 "$rc"
expect "capped nudges: first turn plus max_nudges (2)" 3 "$(turns)"
expect_grep "capped nudges: stdout is the last turn's envelope" 'turn 3' "$case_dir/stdout"
expect_absent "capped nudges: no ending record" "$case_dir/durable/ending.json"

# A land node has its own guard, so this adapter does not nudge it.
new_case land-node
run_case 0 '{"kind":"land","required_tools":["land","obstacle"],"max_nudges":2}'
expect "land node: one turn, no nudge" 1 "$(turns)"

# The helper refuses a tool the node's contract does not list, and writes nothing.
new_case helper-refusal
rc=0
(cd "$case_dir/work" && env TILLR_NODE_ENDING_CONTRACT='{"kind":"report","required_tools":["finish_node","obstacle"],"max_nudges":2}' \
    YOLO_DURABLE_DIR="$case_dir/durable" "$ending_guard" record verdict --result done --summary nope) >/dev/null 2>&1 || rc=$?
expect "helper refusal: exit 2" 2 "$rc"
expect_absent "helper refusal: no ending record" "$case_dir/durable/ending.json"

if [ "$failures" -ne 0 ]; then
    printf '%s failure(s)\n' "$failures"
    exit 1
fi
