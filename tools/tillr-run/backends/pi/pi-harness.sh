#!/bin/sh
# Private pi harness resolution for the drain's pi adapter and compact step.
#
# Resolves the Pi binary from PI_HARNESS_BIN or PATH and refuses clearly when absent.
#
#
# When sourced with PI_HARNESS_SOURCED=1, defines pi_apply_yolo_session_home,
# pi_resolve_harness, and pi_prepare_harness_env. When executed as
# `pi-harness.sh --exec -- <pi-args...>`, resolves and execs pi directly.
set -eu

pi_apply_yolo_session_home() {
    [ -z "${PI_CODING_AGENT_DIR:-}" ] || return 0
    [ -n "${YOLO_SESSION_HOMES:-}" ] || return 0
    _pi_tab=$(printf '\t')
    _pi_old_ifs=$IFS
    while IFS="$_pi_tab" read -r _pi_sh_bin _pi_sh_var _pi_sh_dir; do
        [ "$_pi_sh_bin" = pi ] || continue
        [ "$_pi_sh_var" = PI_CODING_AGENT_DIR ] || continue
        if [ -n "$_pi_sh_dir" ]; then
            [ -d "$_pi_sh_dir" ] ||
                refuse "the session's pi agent directory $_pi_sh_dir (named by YOLO_SESSION_HOMES) does not exist; the pi session home was not provisioned."
            PI_CODING_AGENT_DIR=$_pi_sh_dir
            export PI_CODING_AGENT_DIR
            break
        fi
    done <<EOF
$YOLO_SESSION_HOMES
EOF
    IFS=$_pi_old_ifs
    unset _pi_tab _pi_old_ifs _pi_sh_bin _pi_sh_var _pi_sh_dir
}

_pi_installed_version() {
    _pi_probe=$1
    if [ -f "$_pi_probe" ] && grep -q '^PROGRAM=\.local/bin/pi$' "$_pi_probe" 2>/dev/null && [ -e "${HOME:-}/.local/bin/pi" ]; then
        _pi_probe="$HOME/.local/bin/pi"
    fi
    _pi_real=$(readlink -f "$_pi_probe" 2>/dev/null || printf '%s' "$_pi_probe")
    _pi_walk=$(dirname -- "$_pi_real")
    for _pi_step in 1 2 3 4; do
        if [ -f "$_pi_walk/package.json" ] && grep -q 'pi-coding-agent' "$_pi_walk/package.json" 2>/dev/null; then
            _pi_ver=$(sed -n 's/^[[:space:]]*"version":[[:space:]]*"\([^"]*\)".*/\1/p' "$_pi_walk/package.json" | head -n 1)
            if [ -n "$_pi_ver" ]; then
                printf '%s' "$_pi_ver"
                return 0
            fi
        fi
        _pi_parent=$(dirname -- "$_pi_walk")
        [ "$_pi_parent" != "$_pi_walk" ] || break
        _pi_walk=$_pi_parent
    done
    # Only execute `--version` on compiled binaries or scripts that explicitly handle it,
    # never on minimal test stand-ins that ignore argv and block.
    _pi_head=$(dd if="$1" bs=2 count=1 2>/dev/null || true)
    if [ "$_pi_head" != "#!" ] || grep -Eq -- '["'"'"'( ]--version' "$1" 2>/dev/null; then
        _pi_ver=$(PI_OFFLINE=1 PI_TELEMETRY=0 "$1" --version </dev/null 2>/dev/null | head -n 1 | tr -d '\r' || true)
        if [ -n "$_pi_ver" ]; then
            printf '%s' "$_pi_ver"
            return 0
        fi
    fi
    if command -v sha256sum >/dev/null 2>&1; then
        _pi_sum=$(sha256sum "$_pi_real" 2>/dev/null | awk '{print $1}' || true)
        if [ -n "$_pi_sum" ]; then
            printf 'sha256:%.12s' "$_pi_sum"
            return 0
        fi
    elif command -v shasum >/dev/null 2>&1; then
        _pi_sum=$(shasum -a 256 "$_pi_real" 2>/dev/null | awk '{print $1}' || true)
        if [ -n "$_pi_sum" ]; then
            printf 'sha256:%.12s' "$_pi_sum"
            return 0
        fi
    elif command -v git >/dev/null 2>&1; then
        _pi_sum=$(git hash-object "$_pi_real" 2>/dev/null || true)
        if [ -n "$_pi_sum" ]; then
            printf 'blob:%.12s' "$_pi_sum"
            return 0
        fi
    fi
    return 0
}

pi_resolve_harness() {
    _pi_installed=${PI_HARNESS_BIN:-}
    PI_HARNESS_BIN=
    PI_HARNESS_RECORD=

    if [ -n "$_pi_installed" ]; then
        case $_pi_installed in
            */*) [ -x "$_pi_installed" ] || refuse "PI_HARNESS_BIN is not executable: $_pi_installed" ;;
            *)
                _pi_name=$_pi_installed
                _pi_installed=$(command -v "$_pi_name" 2>/dev/null || true)
                [ -n "$_pi_installed" ] || refuse "PI_HARNESS_BIN names '$_pi_name', which is not on PATH"
                ;;
        esac
    else
        _pi_installed=$(command -v pi 2>/dev/null || true)
        [ -n "$_pi_installed" ] || refuse "required harness 'pi' is not on PATH and PI_HARNESS_BIN is unset; install pi or set PI_HARNESS_BIN"
    fi
    _pi_canon=$(readlink -f "$_pi_installed" 2>/dev/null || true)
    if [ -z "$_pi_canon" ]; then
        case $_pi_installed in
            */*)
                _pi_canon=$(cd "$(dirname -- "$_pi_installed")" 2>/dev/null && pwd -P)/$(basename -- "$_pi_installed") || _pi_canon=$_pi_installed
                ;;
            *)
                _pi_canon=$_pi_installed
                ;;
        esac
    fi
    _pi_ver=$(_pi_installed_version "$_pi_installed" || true)
    PI_HARNESS_BIN=$_pi_installed
    if [ -n "$_pi_ver" ]; then
        PI_HARNESS_RECORD="$_pi_canon (installed $_pi_ver)"
    else
        PI_HARNESS_RECORD="$_pi_canon (installed unversioned)"
    fi
    unset _pi_installed _pi_canon _pi_ver _pi_name
}

# The features of pi that tillr's adapter cannot run without. `parked-tool-calls`: the
# `land` and `obstacle` tools answer `park: true`, pi prints a `{"type":"parked"}` event
# and exits 0 without settling, and a promptless `--session` resume replays the call.
PI_REQUIRED_FEATURES="parked-tool-calls"

# pi_require_features refuses a run on a pi that lacks a required feature. It asks the
# resolved binary itself, `pi --features` (a JSON array of names), so no fork is assumed:
# any pi that lists the feature runs. `TILLR_PI_FEATURES`, a space-separated list, states
# the features instead and skips the probe, for a caller that has already established them.
pi_require_features() {
    _pi_callblocks=0
    if [ "${TILLR_ENDING_CAPABILITY:-}" = call-blocks ] || [ "${TILLR_CALL_BLOCKS:-}" = 1 ]; then
        TILLR_ENDING_CAPABILITY=call-blocks
        export TILLR_ENDING_CAPABILITY
        _pi_callblocks=1
    fi
    # call-blocks answers the land and obstacle tools without parking, so it needs no
    # parked-tool-calls; stock upstream pi then runs without a --features probe.
    _pi_required=
    for _pi_need in $PI_REQUIRED_FEATURES; do
        if [ "$_pi_callblocks" = 1 ] && [ "$_pi_need" = parked-tool-calls ]; then
            continue
        fi
        _pi_required="$_pi_required $_pi_need"
    done
    if [ -z "$_pi_required" ]; then
        unset _pi_callblocks _pi_required _pi_need
        return 0
    fi
    if [ "${TILLR_PI_FEATURES+set}" = set ]; then
        _pi_have=$TILLR_PI_FEATURES
        _pi_source="TILLR_PI_FEATURES states"
    else
        _pi_errfile=$(mktemp "${TMPDIR:-/tmp}/pi-probe.XXXXXX")
        _pi_rc=0
        _pi_attempt=0
        while [ "$_pi_attempt" -lt 2 ]; do
            _pi_attempt=$((_pi_attempt + 1))
            _pi_rc=0
            : > "$_pi_errfile"
            _pi_probe=$(PI_OFFLINE=1 PI_TELEMETRY=0 \
                "$PI_HARNESS_BIN" --features </dev/null 2>"$_pi_errfile") || _pi_rc=$?
            [ "$_pi_rc" -eq 0 ] && break
        done
        _pi_err_line=$(head -n 1 "$_pi_errfile" 2>/dev/null | tr -d '\r' || true)
        rm -f "$_pi_errfile"
        if [ "$_pi_rc" -ne 0 ]; then
            if [ -n "$_pi_err_line" ]; then
                _pi_how="exited with status $_pi_rc: $_pi_err_line"
            else
                _pi_how="exited with status $_pi_rc (no stderr)"
            fi
            refuse "the \`pi --features\` probe for $PI_HARNESS_BIN failed ($_pi_how), so whether it has the feature '$PI_REQUIRED_FEATURES' is unknown."
        fi
        _pi_have=$(printf '%s' "$_pi_probe" | node -e '
const fs = require("node:fs");
try {
    const names = JSON.parse(fs.readFileSync(0, "utf8"));
    if (Array.isArray(names)) {
        process.stdout.write(names.filter(n => typeof n === "string").join(" "));
    }
} catch {}
' 2>/dev/null || true)
        _pi_source="\`pi --features\` lists"
    fi
    for _pi_need in $_pi_required; do
        case " $_pi_have " in
            *" $_pi_need "*) ;;
            *)
                refuse "the pi at $PI_HARNESS_BIN lacks the feature '$_pi_need', which this adapter requires: $_pi_source '${_pi_have:-nothing}'. Install a pi whose \`pi --features\` output names '$_pi_need'."
                ;;
        esac
    done
    unset _pi_callblocks _pi_required _pi_have _pi_probe _pi_source _pi_need _pi_errfile _pi_rc _pi_attempt _pi_err_line _pi_how
}

pi_prepare_harness_env() {
    # Inherited Pi subagent-child markers from an enclosing Pi subagent session would
    # cause pi-subagents to return early without registering --subagents-model-settings
    # (and disable subagent spawning for this worker).
    unset PI_SUBAGENT_CHILD PI_SUBAGENT_PARENT_SESSION PI_SUBAGENT_RUNNER_PID PI_SUBAGENTS_HERDR_BRIDGE
    if [ -n "${TILLR_HARNESS_RECORD_FILE:-}" ]; then
        if ! _harness_err=$( (printf '%s\n' "$PI_HARNESS_RECORD" > "$TILLR_HARNESS_RECORD_FILE") 2>&1 ); then
            if command -v record_side_duty_failure >/dev/null 2>&1; then
                record_side_duty_failure "harness-record" "writing $TILLR_HARNESS_RECORD_FILE failed: ${_harness_err:-write error}"
            else
                printf 'tillr-run: side-duty harness-record failed: writing %s: %s\n' "$TILLR_HARNESS_RECORD_FILE" "${_harness_err:-error}" >&2
            fi
        fi
        unset _harness_err
    fi
    unset TILLR_HARNESS_RECORD_FILE
}

case ${PI_HARNESS_SOURCED:-0} in
    1) ;;
    *)
        PROG=${PROG:-pi-harness}
        _pi_self_dir=$(dirname -- "$0")
        . "$_pi_self_dir/../preflight.sh"
        if [ "${1:-}" = "--exec" ]; then
            shift
            [ "${1:-}" = "--" ] && shift
            pi_apply_yolo_session_home
            pi_resolve_harness
            pi_prepare_harness_env
            exec "$PI_HARNESS_BIN" "$@"
        fi
        refuse "expected --exec -- <args...>"
        ;;
esac
