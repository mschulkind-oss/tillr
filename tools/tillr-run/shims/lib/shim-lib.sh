# shim-lib.sh — the shared helper every lane shim sources. POSIX sh, no bashisms.
#
# A shim under <shims>/bin starts with:
#
#     . "$(cd "$(dirname "$0")/.." && pwd -P)/lib/shim-lib.sh"
#
# which locates the staged shim directory from the shim's own path, pins
# TILLR_SHIM_DIR / TILLR_SHIM_BIN, and sources the read-only config.env the runner wrote
# (so a worker's `TILLR_TARGET_DIR=/x shim ...` cannot widen its own boundary).
#
# Functions:
#   shim_resolve <tool>                      next executable on PATH, minus every lane shim dir on PATH
#   shim_forward <tool> [args...]            exec that executable (never a hardcoded /bin path)
#   shim_refuse  <tool> <rule> <why> <remedy> <target> [argv...]
#                                            two-line stderr diagnostic, refusal record, exit 1
#   shim_bypass  <tool> <rule> <target> [argv...]
#                                            0 = a recorded bypass is honored; 1 = not asked for or
#                                            not allowed yet; exits 1 on a bad reason or audit failure
#   shim_guard   <tool> <rule> <why> <remedy> <target> [argv...]
#                                            a bypassable refusal: forwards when a bypass is honored,
#                                            else refuses

__shim_self_dir=$(cd "$(dirname "${__SHIM_LIB:-$0}")/.." 2>/dev/null && pwd -P)
TILLR_SHIM_DIR=$__shim_self_dir
if [ -r "$TILLR_SHIM_DIR/config.env" ]; then
    . "$TILLR_SHIM_DIR/config.env"
elif [ -n "${TILLR_SHIM_CONFIG:-}" ] && [ -r "$TILLR_SHIM_CONFIG" ]; then
    . "$TILLR_SHIM_CONFIG"
fi
TILLR_SHIM_BIN=${TILLR_SHIM_BIN:-$TILLR_SHIM_DIR/bin}
if [ -z "${TILLR_SHIM_LOG:-}" ]; then
    if [ -n "${TILLR_TRACE_DIR:-}" ]; then
        TILLR_SHIM_LOG=$TILLR_TRACE_DIR/shim-refusals.jsonl
    else
        TILLR_SHIM_LOG=$TILLR_SHIM_DIR/../shim-refusals.jsonl
    fi
fi

# shim__lane_dir <dir>: is <dir> the bin directory of a staged lane shim tree (it sits beside a
# lib/shim-lib.sh and the runner's config.env)? A lane started inside a lane puts a second such
# directory on PATH, and a shim that removed only its own would forward to the other shim, which
# would forward back, forever. shim_resolve therefore skips every one.
shim__lane_dir() {
    [ -f "$1/../lib/shim-lib.sh" ] && { [ -f "$1/../config.env" ] || [ -f "$1/../.ready" ]; }
}

# shim__mise_inactive <path> <tool>: is <path> a mise shim (directly or through a symlink chain,
# such as a PATH-filtering shadow directory) for a tool mise has no active version of? Such a shim
# falls back to the next <tool> on PATH, which is the lane shim again, and mise stops with "shim
# fallback recursion detected" (or triggers TILLR_SHIM_HANDOFF); skipping it reaches the real
# program instead.
shim__mise_inactive() {
    [ -L "$1" ] || return 1
    __m_cur=$1
    __m_n=0
    __m_link=
    while [ -L "$__m_cur" ] && [ "$__m_n" -lt 20 ]; do
        __m_link=$(readlink "$__m_cur" 2>/dev/null) || return 1
        case $__m_link in
            mise | */mise) break ;;
            /*) __m_cur=$__m_link ;;
            *) __m_cur=$(dirname "$__m_cur")/$__m_link ;;
        esac
        __m_n=$((__m_n + 1))
    done
    case $__m_link in
        mise | */mise) ;;
        *) return 1 ;;
    esac
    __m_mise=
    case $__m_link in
        /*) [ -x "$__m_link" ] && __m_mise=$__m_link ;;
        *)
            __m_cand=$(dirname "$__m_cur")/$__m_link
            [ -x "$__m_cand" ] && __m_mise=$__m_cand
            ;;
    esac
    if [ -z "$__m_mise" ]; then
        __m_mise=$(command -v mise 2>/dev/null) || return 1
    fi
    "$__m_mise" which "$2" >/dev/null 2>&1 && return 1
    return 0
}

# A shim that handed off to a program which handed back to the same shim (same process id: exec
# carries no new one) is a loop. shim_forward appends "<pid>|<shim>|<program>" to
# TILLR_SHIM_HANDOFF (newline-delimited for the same pid); a shim entered again in that chain
# names both programs and stops. Handing off to a different shim in the same pid (e.g. tillr
# exec-dispatching tillr-drain via PATH) is allowed so the target shim's own policy still runs,
# while any cycle back to an earlier shim is caught. A child process has another pid, so
# legitimate nested calls are untouched.
__h_self=$TILLR_SHIM_BIN/${0##*/}
__h_nl='
'
case ${TILLR_SHIM_HANDOFF:-} in
    "$$|"*)
        __h_rem=$TILLR_SHIM_HANDOFF
        while [ -n "$__h_rem" ]; do
            case $__h_rem in
                *"$__h_nl"*)
                    __h_entry=${__h_rem%%"$__h_nl"*}
                    __h_rem=${__h_rem#*"$__h_nl"}
                    ;;
                *)
                    __h_entry=$__h_rem
                    __h_rem=
                    ;;
            esac
            __h_rest=${__h_entry#*|}
            __h_shim=${__h_rest%%|*}
            __h_prog=${__h_rest#*|}
            if [ "$__h_shim" = "$__h_self" ]; then
                printf 'tillr-shim (%s): entered twice in one call chain: shim %s handed off to %s, which ran the shim again\n' \
                    "${0##*/}" "$__h_shim" "$__h_prog" >&2
                printf '  Remedy: a program placed ahead of the shim on PATH must run the next tool behind the shim, not the shim itself.\n' >&2
                exit 1
            fi
        done
        ;;
esac

# shim_resolve picks the next program behind this shim. When the shim's own directory is on PATH
# it looks only at the entries after it: a program ahead of the shim (a test's stand-in, a wrapper)
# is what called the shim, and handing off to it would hand straight back. Otherwise it skips every
# lane shim directory anywhere on PATH. Every guard behind the shim (# tillr-git-guard, the yolo
# block shims) still runs. It also skips a mise shim whose tool has no active version
# (shim__mise_inactive).
shim_resolve() {
    __r_name=$1
    case ":$PATH:" in
        *":$TILLR_SHIM_BIN:"* | *":$TILLR_SHIM_BIN/:"*) __r_seen=0 ;;
        *) __r_seen=1 ;;
    esac
    __r_ifs=$IFS
    IFS=:
    case $- in *f*) __r_f=1 ;; *) __r_f=0; set -f ;; esac
    for __r_dir in $PATH; do
        [ -n "$__r_dir" ] || __r_dir=.
        case $__r_dir in
            "$TILLR_SHIM_BIN" | "$TILLR_SHIM_BIN"/) __r_seen=1; continue ;;
        esac
        [ "$__r_seen" = 1 ] || continue
        if shim__lane_dir "$__r_dir"; then
            continue
        fi
        if [ -f "$__r_dir/$__r_name" ] && [ -x "$__r_dir/$__r_name" ]; then
            if shim__mise_inactive "$__r_dir/$__r_name" "$__r_name"; then
                continue
            fi
            [ "$__r_f" = 1 ] || set +f
            IFS=$__r_ifs
            printf '%s\n' "$__r_dir/$__r_name"
            return 0
        fi
    done
    [ "$__r_f" = 1 ] || set +f
    IFS=$__r_ifs
    return 1
}

shim_forward() {
    __f_tool=$1
    shift
    __f_real=$(shim_resolve "$__f_tool") || {
        printf 'tillr-shim (%s/forward): no executable named %s behind the shim on PATH\n' "$__f_tool" "$__f_tool" >&2
        printf '  Remedy: install %s or put it on PATH.\n' "$__f_tool" >&2
        exit 1
    }
    __f_hop="$$|$__h_self|$__f_real"
    case ${TILLR_SHIM_HANDOFF:-} in
        "$$|"*) TILLR_SHIM_HANDOFF="${TILLR_SHIM_HANDOFF}${__h_nl}${__f_hop}" ;;
        *) TILLR_SHIM_HANDOFF=$__f_hop ;;
    esac
    export TILLR_SHIM_HANDOFF
    exec "$__f_real" "$@"
}

# shim__esc <string> prints the JSON string body for <string>.
shim__esc() {
    printf '%s' "$1" | LC_ALL=C tr -d '\000-\010\013\014\016-\037' |
        sed -e 's/\\/\\\\/g' -e 's/"/\\"/g' -e 's/	/\\t/g' -e 's/\r/\\r/g' |
        sed -e ':a' -e 'N' -e '$!ba' -e 's/\n/\\n/g'
}

shim__ts() {
    __t_now=$(date +%s.%N 2>/dev/null) || __t_now=$(date +%s)
    case $__t_now in
        *.*) printf '%s.%.3s' "${__t_now%%.*}" "${__t_now#*.}" ;;
        *) printf '%s' "$__t_now" ;;
    esac
}

# shim__record <kind> <tool> <rule> <reason|""> <target> [argv...] appends one line to
# $TILLR_SHIM_LOG. Returns non-zero when the append failed.
shim__record() {
    __k_kind=$1 __k_tool=$2 __k_rule=$3 __k_reason=$4 __k_target=$5
    shift 5
    __k_argv=
    for __k_a in "$@"; do
        __k_argv="$__k_argv${__k_argv:+,}\"$(shim__esc "$__k_a")\""
    done
    __k_extra=
    if [ "$__k_kind" = shim.bypass ]; then
        __k_extra=$(printf ',"reason":"%s"' "$(shim__esc "$__k_reason")")
    fi
    __k_line=$(printf '{"v":1,"kind":"%s","ts":%s,"run_id":"%s","lane_id":"%s","item_id":"%s","tool":"%s","rule":"%s"%s,"cwd":"%s","argv":[%s],"target":"%s"}' \
        "$__k_kind" "$(shim__ts)" "$(shim__esc "${TILLR_RUN_ID:-}")" "$(shim__esc "${TILLR_LANE_ID:-}")" \
        "$(shim__esc "${TILLR_ITEM_ID:-}")" "$__k_tool" "$__k_rule" "$__k_extra" \
        "$(shim__esc "$(pwd 2>/dev/null)")" "$__k_argv" "$(shim__esc "$__k_target")")
    { printf '%s\n' "$__k_line" >>"$TILLR_SHIM_LOG"; } 2>/dev/null
}

shim_refuse() {
    __s_tool=$1 __s_rule=$2 __s_why=$3 __s_remedy=$4 __s_target=${5:-}
    [ $# -ge 5 ] && shift 5 || shift $#
    printf 'tillr-shim (%s/%s): refused in lane worker (%s, %s): %s\n' \
        "$__s_tool" "$__s_rule" "${TILLR_LANE_ID:-?}" "${TILLR_RUN_ID:-?}" "$__s_why" >&2
    printf '  Remedy: %s\n' "$__s_remedy" >&2
    # Fail-open on the log write: the refusal below happens whether or not it landed.
    shim__record shim.refusal "$__s_tool" "$__s_rule" "" "$__s_target" "$@" || true
    exit 1
}

shim__upper() {
    printf '%s' "$1" | tr 'a-z-' 'A-Z_'
}

# shim__prior_refusal <tool> <rule>: has this run already been refused on (tool, rule)?
shim__prior_refusal() {
    [ -r "$TILLR_SHIM_LOG" ] || return 1
    while IFS= read -r __p_line || [ -n "$__p_line" ]; do
        case $__p_line in
            *'"kind":"shim.refusal"'*'"run_id":"'"$(shim__esc "${TILLR_RUN_ID:-}")"'"'*'"tool":"'"$1"'"'*'"rule":"'"$2"'"'*)
                return 0 ;;
        esac
    done <"$TILLR_SHIM_LOG"
    return 1
}

shim_bypass() {
    __b_tool=$1 __b_rule=$2 __b_target=${3:-}
    [ $# -ge 3 ] && shift 3 || shift $#
    __b_var=TILLR_SHIM_BYPASS_$(shim__upper "$__b_tool")_$(shim__upper "$__b_rule")
    eval "__b_isset=\${$__b_var+x}"
    [ -n "$__b_isset" ] || return 1
    eval "__b_reason=\${$__b_var}"
    __b_flat=$(printf '%s' "$__b_reason" | tr -d '[:space:]' | tr 'A-Z' 'a-z')
    case $__b_flat in
        '' | 1 | true | yes | 0 | false | no | y | n | on | off)
            printf 'tillr-shim (%s/%s): bypass rejected: %s needs a prose reason, not an empty or boolean value\n' \
                "$__b_tool" "$__b_rule" "$__b_var" >&2
            printf '  Remedy: set %s to one sentence saying why this shim must be bypassed.\n' "$__b_var" >&2
            exit 1
            ;;
    esac
    # A bypass is honored only after this run was refused on the same (tool, rule).
    shim__prior_refusal "$__b_tool" "$__b_rule" || return 1
    if ! shim__record shim.bypass "$__b_tool" "$__b_rule" "$__b_reason" "$__b_target" "$@"; then
        printf 'tillr-shim (%s/%s): bypass refused: the audit record could not be written to %s\n' \
            "$__b_tool" "$__b_rule" "$TILLR_SHIM_LOG" >&2
        printf '  Remedy: restore write access to the run trace directory, or drop %s.\n' "$__b_var" >&2
        exit 1
    fi
    return 0
}

shim_guard() {
    __g_tool=$1 __g_rule=$2 __g_why=$3 __g_remedy=$4 __g_target=${5:-}
    [ $# -ge 5 ] && shift 5 || shift $#
    if shim_bypass "$__g_tool" "$__g_rule" "$__g_target" "$@"; then
        shim_forward "$__g_tool" "$@"
    fi
    shim_refuse "$__g_tool" "$__g_rule" "$__g_why" "$__g_remedy" "$__g_target" "$@"
}
