#!/bin/sh
# A stand-in for `tillr-audit verify` in the audit-guard tests. It counts its calls and records
# its arguments in FAKE_AUDIT_DIR. Its verdict is set by the environment:
#   FAKE_AUDIT_SATISFY_AT  the call number from which the cycle is satisfied (0: never);
#   FAKE_AUDIT_OUTPUT      normal (one VerifyResult), multi (two objects, exit 0), or
#                          garbage (non-JSON, exit 0).
# A satisfied cycle exits 0 with ok true; an unsatisfied one prints a VerifyResult with one
# failing checkpoint and exits 1, as the real verifier does.
set -eu

dir=$FAKE_AUDIT_DIR
n=$(($(cat "$dir/count" 2>/dev/null || echo 0) + 1))
printf '%s\n' "$n" > "$dir/count"
printf '%s\n' "$*" >> "$dir/args"

cycle=
while [ $# -gt 0 ]; do
    case $1 in
        --cycle) cycle=$2; shift ;;
    esac
    shift
done

satisfied=0
if [ "${FAKE_AUDIT_SATISFY_AT:-0}" != 0 ] && [ "$n" -ge "$FAKE_AUDIT_SATISFY_AT" ]; then satisfied=1; fi

ok_json="{\"ok\":true,\"cycle_id\":\"$cycle\",\"loop_id\":\"fake-loop\",\"state\":\"satisfied\",\"passed\":[\"checkpoint-a\"],\"failures\":[],\"checked_at\":\"2026-12-23T00:00:00Z\"}"
bad_json="{\"ok\":false,\"cycle_id\":\"$cycle\",\"loop_id\":\"fake-loop\",\"state\":\"open\",\"passed\":[],\"failures\":[{\"id\":\"checkpoint-a\",\"kind\":\"alert-disposition\",\"reason\":\"no disposition recorded for the alert\",\"hint\":\"record the disposition before ending\"}],\"checked_at\":\"2026-12-23T00:00:00Z\"}"

case ${FAKE_AUDIT_OUTPUT:-normal} in
    multi)
        printf '%s\n%s\n' "$bad_json" "$ok_json"
        exit 0
        ;;
    garbage)
        printf 'verifier says: not json\n'
        exit 0
        ;;
esac

if [ "$satisfied" -eq 1 ]; then
    printf '%s\n' "$ok_json"
    exit 0
fi
printf '%s\n' "$bad_json"
exit 1
