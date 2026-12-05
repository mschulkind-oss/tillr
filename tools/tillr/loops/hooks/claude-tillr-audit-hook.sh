#!/usr/bin/env bash
# Claude Code Stop / PostToolUse hook adapter for tillr composable audit loops.
# Invokes `tillr-audit verify --json` when TILLR_AUDIT_CYCLE is bound to the
# session and blocks completion (exit 2 + structured JSON) if any mechanical
# checkpoint is unsatisfied.

set -euo pipefail

CYCLE_ID="${TILLR_AUDIT_CYCLE:-}"
STORE_PATH="${TILLR_AUDIT_STORE:-.tillr/state.db}"
AUDIT_BIN="${TILLR_AUDIT_BIN:-tillr-audit}"

while [ $# -gt 0 ]; do
  case "$1" in
    --cycle)
      CYCLE_ID="${2:-}"
      shift 2
      ;;
    --store)
      STORE_PATH="${2:-}"
      shift 2
      ;;
    --bin)
      AUDIT_BIN="${2:-}"
      shift 2
      ;;
    -h|--help)
      echo "usage: claude-tillr-audit-hook.sh [--store <path>] [--cycle <id>] [--bin <path>]"
      exit 0
      ;;
    *)
      shift
      ;;
  esac
done

# No active audit cycle bound to this session -> allow turn completion.
if [ -z "$CYCLE_ID" ]; then
  exit 0
fi

set +e
VERIFY_OUT="$("$AUDIT_BIN" verify --store "$STORE_PATH" --cycle "$CYCLE_ID" --json 2>&1)"
VERIFY_RC=$?
set -e

if [ "$VERIFY_RC" -eq 0 ]; then
  exit 0
fi

if command -v jq >/dev/null 2>&1 && printf '%s' "$VERIFY_OUT" | jq -e . >/dev/null 2>&1; then
  BLOCK_JSON="$(printf '%s' "$VERIFY_OUT" | jq -c --arg cid "$CYCLE_ID" '{
    decision: "block",
    hook: "claude-code",
    cycle_id: (.cycle_id // $cid),
    loop_id: (.loop_id // ""),
    state: (.state // "open"),
    reason: (
      "audit cycle " + (.cycle_id // $cid)
      + (if (.loop_id // "") != "" then " (" + .loop_id + ")" else "" end)
      + " has " + ((.failures // []) | length | tostring)
      + " unsatisfied checkpoint(s): "
      + (((.failures // []) | map(.id) | join(", ")))
    ),
    failures: (.failures // [])
  }')"
  REASON="$(printf '%s' "$BLOCK_JSON" | jq -r '.reason')"
  printf '%s\n' "$BLOCK_JSON"
  printf 'claude-tillr-audit-hook: %s\n' "$REASON" >&2
else
  ESCAPED_ERR="$(printf '%s' "$VERIFY_OUT" | tr '\n' ' ' | sed 's/\\/\\\\/g; s/"/\\"/g')"
  printf '{"decision":"block","hook":"claude-code","cycle_id":"%s","reason":"%s","failures":[]}\n' "$CYCLE_ID" "$ESCAPED_ERR"
  printf 'claude-tillr-audit-hook: audit cycle %s failed verification: %s\n' "$CYCLE_ID" "$VERIFY_OUT" >&2
fi

exit 2
