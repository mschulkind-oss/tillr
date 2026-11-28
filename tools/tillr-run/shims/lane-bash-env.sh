#!/usr/bin/env bash
#
# lane-bash-env.sh — the lane shim layer for every non-interactive bash a run spawns.
#
# tillr-run names this file in TILLR_SEAT_BASH_ENV (which tools/tillr-trace/bash-shim.sh
# sources) and, when nothing wraps the adapter in bash-shim.sh, in BASH_ENV. It sits next
# to the read-only config.env the runner wrote and:
#   1. returns at once when this shell already ran it (the PID sentinel), so the two
#      routes in never double-source it;
#   2. re-reads config.env, so the pinned boundary paths cannot be edited from the shell;
#   3. puts $TILLR_SHIM_BIN back on PATH if a startup file dropped it (behind any
#      read-only triage-guard bin directory);
#   4. runs the hooks it displaced: TILLR_PREV_SEAT_BASH_ENV (the triage guard's) and
#      TILLR_PREV_BASH_ENV (the caller's BASH_ENV, usually bash-shim.sh), each once.

if [ "${__TILLR_LANE_BASH_ENV_PID:-}" = "$$" ]; then
    return 0 2>/dev/null || exit 0
fi
__TILLR_LANE_BASH_ENV_PID=$$
export __TILLR_LANE_BASH_ENV_PID

__tillr_lane_self=${BASH_SOURCE[0]:-}
__tillr_lane_caller=${BASH_SOURCE[1]:-}
__tillr_lane_dir=
if [ -n "$__tillr_lane_self" ]; then
    __tillr_lane_dir=$(cd "$(dirname "$__tillr_lane_self")" 2>/dev/null && pwd -P)
fi

if [ -n "$__tillr_lane_dir" ] && [ -r "$__tillr_lane_dir/config.env" ]; then
    . "$__tillr_lane_dir/config.env"
fi

if [ -n "${TILLR_SHIM_BIN:-}" ]; then
    case ":$PATH:" in
        *":$TILLR_SHIM_BIN:"*) ;;
        *)
            if [ -n "${TILLR_TRIAGE_GUARD_BIN:-}" ] && [ "${PATH%%:*}" = "$TILLR_TRIAGE_GUARD_BIN" ]; then
                PATH=$TILLR_TRIAGE_GUARD_BIN:$TILLR_SHIM_BIN${PATH#"$TILLR_TRIAGE_GUARD_BIN"}
            else
                PATH=$TILLR_SHIM_BIN${PATH:+:$PATH}
            fi
            export PATH
            ;;
    esac
fi

__tillr_lane_prev_seat=${TILLR_PREV_SEAT_BASH_ENV:-}
if [ -n "$__tillr_lane_prev_seat" ] && [ "$__tillr_lane_prev_seat" != "$__tillr_lane_self" ] && [ -r "$__tillr_lane_prev_seat" ]; then
    . "$__tillr_lane_prev_seat"
fi

# Sourced from bash-shim.sh, the tracer is already running: chain to nothing.
__tillr_lane_prev=
case $__tillr_lane_caller in
    */bash-shim.sh) ;;
    *)
        __tillr_lane_prev=${TILLR_PREV_BASH_ENV:-}
        if [ -z "$__tillr_lane_prev" ] && [ -n "${TILLR_TRACE_DIR:-}" ] && [ -n "${TILLR_BASH_SHIM:-}" ]; then
            __tillr_lane_prev=$TILLR_BASH_SHIM
        fi
        if [ "$__tillr_lane_prev" = "$__tillr_lane_self" ] || [ "$__tillr_lane_prev" = "$__tillr_lane_prev_seat" ] ||
            [ ! -r "$__tillr_lane_prev" ]; then
            __tillr_lane_prev=
        fi
        ;;
esac

# Everything but __tillr_lane_prev is cleaned up before the tracer is sourced: bash-shim.sh
# installs its DEBUG trap as its last statement, so any command after it would be recorded
# as work the run did.
unset __tillr_lane_self __tillr_lane_caller __tillr_lane_dir __tillr_lane_prev_seat
if [ -n "$__tillr_lane_prev" ]; then
    . "$__tillr_lane_prev"
fi
