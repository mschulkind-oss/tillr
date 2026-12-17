#!/bin/sh
# A stand-in for the agy harness in the ending-guard tests: it reads the prompt on stdin,
# counts its turns, and, on the turn named by FAKE_RECORD_ON, records the node's ending the
# way an AGY seat does, through the ending-guard helper. Its stdout is one envelope, as agy's is.
set -eu

dir=$FAKE_AGY_DIR
turn=$(($(cat "$dir/count" 2>/dev/null || echo 0) + 1))
printf '%s\n' "$turn" > "$dir/count"
cat > "$dir/prompt-$turn"
if [ "${FAKE_RECORD_ON:-0}" = "$turn" ]; then
    "$FAKE_ENDING_GUARD" record verdict --result done --summary "turn $turn judged" >/dev/null
fi
printf '{"status":"SUCCESS","response":"turn %s\\nRESULT: done\\n"}\n' "$turn"
