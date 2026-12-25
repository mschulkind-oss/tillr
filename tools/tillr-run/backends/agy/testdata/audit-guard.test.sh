#!/bin/sh
# Tests for run-agy's between-turn audit guard (TILLR_AUDIT_CYCLE): after each SUCCESS turn the
# adapter runs `tillr-audit verify --store ... --cycle ... --json` and continues the run with a
# nudge carrying the checkpoint diagnostics until the verdict is ok, up to max_nudges.
# Run: sh tools/tillr-run/backends/agy/testdata/audit-guard.test.sh
set -eu

here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
agy_dir=$(CDPATH= cd -- "$here/.." && pwd)
run_agy=$agy_dir/run-agy
fake_agy=$here/fake-agy.sh
fake_audit=$here/fake-tillr-audit.sh
ending_guard=$agy_dir/ending-guard
verdict_contract='{"kind":"verdict","required_tools":["verdict","obstacle"],"max_nudges":2}'

root=$(mktemp -d "${TMPDIR:-/tmp}/run-agy-audit.XXXXXX")
trap 'rm -rf -- "$root"' EXIT INT TERM
failures=0

pass() { printf 'ok - %s\n' "$1"; }
fail() { printf 'not ok - %s: %s\n' "$1" "$2"; failures=$((failures + 1)); }

# new_case <name>: a fresh PATH with the fake agy, a target that is the cwd, a durable
# directory, and a staged brief with every section the preflight checks.
new_case() {
    case_dir=$root/$1
    mkdir -p "$case_dir/bin" "$case_dir/work" "$case_dir/durable" "$case_dir/lane" "$case_dir/calls" "$case_dir/audit"
    cp "$fake_agy" "$case_dir/bin/agy"
    chmod +x "$case_dir/bin/agy"
    brief=$case_dir/lane/brief.md
    for heading in Header Task 'Scope and boundaries' Seats 'Settled decisions' 'Facts carried' Method 'Verification commands' 'Report shape' 'Stop conditions'; do
        printf '## %s\n\nfilled.\n\n' "$heading"
    done > "$brief"
    printf 'footer\n' > "$case_dir/lane/ending-capability"
    printf '0\n' > "$case_dir/lane/brace-literals"
}

# run_audit <record on turn> <ending contract> <cycle> <verifier> [VAR=value ...]: runs run-agy
# once in the case, setting rc. The fake verifier is satisfied from FAKE_AUDIT_SATISFY_AT.
run_audit() {
    record_on=$1
    contract=$2
    cycle=$3
    verifier=$4
    shift 4
    rc=0
    (cd "$case_dir/work" && env PATH="$case_dir/bin:$PATH" FAKE_AGY_DIR="$case_dir/calls" \
        FAKE_RECORD_ON="$record_on" FAKE_ENDING_GUARD="$ending_guard" \
        TILLR_NODE_ENDING_CONTRACT="$contract" YOLO_DURABLE_DIR="$case_dir/durable" \
        TILLR_AUDIT_CYCLE="$cycle" TILLR_AUDIT_BIN="$verifier" \
        TILLR_AUDIT_STORE="$case_dir/state.db" FAKE_AUDIT_DIR="$case_dir/audit" \
        "$@" sh "$run_agy" --backend agy --model fake-high --brief "$brief" \
        >"$case_dir/stdout" 2>"$case_dir/stderr") || rc=$?
}

turns() { cat "$case_dir/calls/count" 2>/dev/null || echo 0; }
audits() { cat "$case_dir/audit/count" 2>/dev/null || echo 0; }
envelopes() { grep -c '"status"' "$case_dir/stdout" || true; }

expect() { # <name> <want> <got>
    if [ "$2" = "$3" ]; then pass "$1"; else fail "$1" "want '$2', got '$3'"; fi
}

expect_grep() { # <name> <pattern> <file>
    if grep -Fq -- "$2" "$3"; then pass "$1"; else fail "$1" "'$2' not in $3"; fi
}

expect_absent_text() { # <name> <pattern> <file>
    if grep -Fq -- "$2" "$3"; then fail "$1" "'$2' found in $3"; else pass "$1"; fi
}

# verdict_ok <file> <cycle>: exits 0 when the file is one JSON object with ok false and the cycle.
verdict_is_failing() {
    node -e '
const fs = require("node:fs");
const v = JSON.parse(fs.readFileSync(process.argv[1], "utf8"));
process.exit(v.ok === false && v.cycle_id === process.argv[2] ? 0 : 1);
' "$1" "$2"
}

# With no cycle bound the guard is inactive: one exec'd turn, no verifier call, exit 0.
new_case unbound
run_audit 0 "" "" "$fake_audit" FAKE_AUDIT_SATISFY_AT=0
expect "unbound: run exits 0" 0 "$rc"
expect "unbound: one turn" 1 "$(turns)"
expect "unbound: no verifier call" 0 "$(audits)"

# A cycle satisfied on turn 1 ends after one turn, with the verifier called with the explicit flags.
new_case satisfied-first
run_audit 0 "" c-1 "$fake_audit" FAKE_AUDIT_SATISFY_AT=1
expect "satisfied first: run exits 0" 0 "$rc"
expect "satisfied first: one turn, one verifier call" "1 1" "$(turns) $(audits)"
expect_grep "satisfied first: verifier called with --store, --cycle and --json" "verify --store $case_dir/state.db --cycle c-1 --json" "$case_dir/audit/args"
expect "satisfied first: stdout holds the one envelope" 1 "$(envelopes)"

# A cycle that fails turn 1 and passes turn 2: the nudge carries the checkpoint diagnostics.
new_case satisfied-second
run_audit 0 "" c-2 "$fake_audit" FAKE_AUDIT_SATISFY_AT=2
expect "satisfied second: run exits 0" 0 "$rc"
expect "satisfied second: two turns, two verifier calls" "2 2" "$(turns) $(audits)"
expect_grep "satisfied second: nudge names the checkpoint id" '"id":"checkpoint-a"' "$case_dir/calls/prompt-2"
expect_grep "satisfied second: nudge carries the reason" 'no disposition recorded for the alert' "$case_dir/calls/prompt-2"
expect_grep "satisfied second: nudge carries the hint" 'record the disposition before ending' "$case_dir/calls/prompt-2"
expect "satisfied second: stdout holds both envelopes" 2 "$(envelopes)"

# A cycle that is never satisfied stops at 1 + max_nudges turns and refuses with exit 3.
new_case never-satisfied
run_audit 0 "" c-3 "$fake_audit" FAKE_AUDIT_SATISFY_AT=0
expect "never satisfied: exits 3" 3 "$rc"
expect "never satisfied: first turn plus max_nudges (2)" "3 3" "$(turns) $(audits)"
expect "never satisfied: every turn's envelope on stdout" 3 "$(envelopes)"
expect_grep "never satisfied: stderr names the checkpoint" '"id":"checkpoint-a"' "$case_dir/stderr"
expect_grep "never satisfied: stderr names the cycle" '"cycle_id":"c-3"' "$case_dir/stderr"
if verdict_is_failing "$case_dir/lane/audit-verify.json" c-3; then pass "never satisfied: audit-verify.json is the failing verdict"; else fail "never satisfied: audit-verify.json" "not a failing verdict for c-3"; fi

# A verifier that is missing fails closed: the cap is reached and the run exits 3 with a diagnostic.
new_case missing-verifier
run_audit 0 "" c-4 "$case_dir/no-such-tillr-audit"
expect "missing verifier: exits 3" 3 "$rc"
expect "missing verifier: one turn plus two nudges" 3 "$(turns)"
if verdict_is_failing "$case_dir/lane/audit-verify.json" c-4; then pass "missing verifier: diagnostic names the cycle"; else fail "missing verifier: diagnostic" "not a failing verdict for c-4"; fi

# Several JSON values on stdout are not one verdict, even when the last says ok true.
new_case multiple-values
printf 'keep\n' > "$case_dir/lane/audit-verify.json.tmp"
run_audit 0 "" c-5 "$fake_audit" FAKE_AUDIT_SATISFY_AT=1 FAKE_AUDIT_OUTPUT=multi
expect "multiple values: exits 3" 3 "$rc"
expect "multiple values: not satisfied by the trailing ok true" 3 "$(turns)"
expect_grep "multiple values: diagnostic says no single object" "printed no single JSON object" "$case_dir/lane/audit-verify.json"
expect_grep "multiple values: scratch cleanup leaves lane files alone" "keep" "$case_dir/lane/audit-verify.json.tmp"

# A cycle id with quotes, backslashes and control characters survives the fallback as valid JSON.
new_case hostile-cycle
hostile=$(printf 'c-"\\\b\f\t\001-1')
run_audit 0 "" "$hostile" "$fake_audit" FAKE_AUDIT_SATISFY_AT=0 FAKE_AUDIT_OUTPUT=garbage
expect "hostile cycle: exits 3" 3 "$rc"
if verdict_is_failing "$case_dir/lane/audit-verify.json" "$hostile"; then pass "hostile cycle: fallback is valid JSON with the cycle id preserved"; else fail "hostile cycle: fallback" "cycle id not preserved in valid JSON"; fi

# TILLR_PAUSE_REQUEST stops at once: no nudge, and the run keeps its exit code 0.
new_case paused
: >"$case_dir/pause"
run_audit 0 "" c-6 "$fake_audit" FAKE_AUDIT_SATISFY_AT=0 TILLR_PAUSE_REQUEST="$case_dir/pause"
expect "paused: exits 0" 0 "$rc"
expect "paused: one turn, no extra nudge" "1 1" "$(turns) $(audits)"

# An ending satisfied on turn 1 while the audit fails: the nudge is for the audit only.
new_case ending-and-audit
run_audit 1 "$verdict_contract" c-7 "$fake_audit" FAKE_AUDIT_SATISFY_AT=0
expect "ending and audit: exits 3 while the audit is unsatisfied" 3 "$rc"
expect "ending and audit: three turns" 3 "$(turns)"
expect_absent_text "ending and audit: nudge does not re-ask for the ending" "record verdict" "$case_dir/calls/prompt-2"
expect_grep "ending and audit: nudge asks for the audit" "The audit cycle is not satisfied" "$case_dir/calls/prompt-2"

# Ending and audit both satisfied on turn 2: exit 0 with both turns on stdout.
new_case ending-and-audit-ok
run_audit 1 "$verdict_contract" c-8 "$fake_audit" FAKE_AUDIT_SATISFY_AT=2
expect "ending and audit ok: exits 0" 0 "$rc"
expect "ending and audit ok: two turns" 2 "$(turns)"

if [ "$failures" -ne 0 ]; then
    printf '%s failure(s)\n' "$failures"
    exit 1
fi
