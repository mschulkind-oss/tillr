#!/usr/bin/env bash
#
# bash-shim.sh — the fail-open `proc.exec` recorder for a run's child shells.
#
# `run-pi` names this file in `BASH_ENV`, so every non-interactive `bash` a run spawns
# sources it before the command it was asked to run, and each shell command appends one
# line to `$TILLR_TRACE_DIR/proc-exec.jsonl` — the schema
# `tools/tillr-trace/tillr_trace.py` parses (session-recording §4.3 `proc.exec`).
#
# Fail-open, by the four guarantees of session-recording §7.1:
#   1. No daemon, no pipe, no lock: one builtin `printf` appends to a regular file
#      opened O_APPEND, and the command text is capped at `__tillr_proc_cap` bytes, so
#      the line stays under the 4 KiB atomic-append size. Every write is wrapped in
#      `{ ...; } 2>/dev/null || true`: a full, read-only or vanished directory costs one
#      failed `printf` and nothing else.
#   2. Exit-code preservation: `$?` is the trap's first instruction and is what the EXIT
#      trap returns, so nothing here can change the shell's status. Neither trap writes
#      to stdout or to the command's stderr: each one runs as `{ ...; } 2>/dev/null`, so
#      a `bash -x` shell does not gain a line per shim statement and the command's own
#      stderr is untouched. Two limits are stated rather than implied: the statements
#      that run while the shim itself is sourced are traced once per shell (nothing can
#      redirect them from inside), and a shell that points `BASH_XTRACEFD` at a
#      descriptor of its own sends its trace past the redirect.
#   3. Zero lock contention on `.tillr/state.db`: nothing here opens it.
#   4. Bounded memory: only the command text is kept, capped, and no command output is
#      captured, hashed or buffered.
# The §7.2 overhead budget (≤ 1.5 ms per command) is held by using shell builtins only:
# no `date`, no `jq`, and no fork per command.
#
# A shell with no `TILLR_TRACE_DIR` is the "emitter absent" case, not an error: the shim
# installs no trap and the shell behaves exactly as it would without it.
#
# What this record cannot prove: it attests that a shell command ran, not who caused it.
# A run's own shell can append a well-formed `proc.exec` line to the same file, and
# `tillr-trace verify-claims` will read it, so a `claim.verdict` is evidence about an
# honest lane and never evidence about a hostile one. No nonce would help — the run's
# environment is where a nonce would have to live.

# Re-source protection.  Bash can inherit BASH_ENV through a wrapper and source this
# file again in the same shell, or through a shell function/seat shim.  BASHPID differs
# for a nested bash, so nested shells still get their own trap and trace.
__tillr_proc_shell=${BASHPID:-$$}
if [ "${__TILLR_PROC_SHIM_SHELL:-}" = "$__tillr_proc_shell" ]; then
    return 0 2>/dev/null || exit 0
fi
__TILLR_PROC_SHIM_SHELL=$__tillr_proc_shell

if [ -n "${TILLR_SEAT_BASH_ENV:-}" ] && [ -r "${TILLR_SEAT_BASH_ENV:-}" ]; then
    . "$TILLR_SEAT_BASH_ENV"
fi

if [ -z "${TILLR_TRACE_DIR:-}" ]; then
    # `return` when sourced (the normal case), `exit` when someone runs this file.
    return 0 2>/dev/null || exit 0
fi

# Skip proc.exec tracing for Nix store wrapper scripts (cc/ld/rustc/etc.):
# their bash wrappers run hundreds of internal commands per compiler/linker
# invocation, which otherwise fires the DEBUG trap on every line and bloats
# proc-exec.jsonl.  TILLR_SEAT_BASH_ENV above still ran, so lane PATH/kill
# guarantees remain intact.  Do not skip bash/sh binaries themselves (e.g.
# /nix/store/.../bin/bash -c "cargo test").
__tillr_proc_is_nix_wrapper() {
    local target=${0:-} store=${NIX_STORE:-/nix/store}
    store=${store%/}
    if [ -z "$target" ] || [ -z "$store" ]; then
        return 1
    fi
    # A bare name such as 'bash' (macOS /bin/bash 3.2 during BASH_ENV) has no path to
    # resolve, so it is decided here without a readlink fork.
    case $target in
        */*) ;;
        *) return 1 ;;
    esac
    local resolved=$target
    case $target in
        "$store"/*) ;;
        *)
            resolved=$({ command readlink -f "$target"; } 2>/dev/null || true)
            [ -n "$resolved" ] || resolved=$target
            case $resolved in
                "$store"/*) ;;
                *)
                    # The store may be reached through a symlinked alias (macOS /var ->
                    # /private/var), so compare against the store's canonical path too.
                    local cstore=$({ command readlink -f "$store"; } 2>/dev/null || true)
                    cstore=${cstore%/}
                    if [ -z "$cstore" ]; then
                        return 1
                    fi
                    case $resolved in
                        "$cstore"/*) ;;
                        *) return 1 ;;
                    esac
                    ;;
            esac
            ;;
    esac
    case $resolved in
        */bin/bash|*/bin/sh|*/bin/bash-*|*/bin/sh-*) return 1 ;;
    esac
    return 0
}

__tillr_proc_nix_skip=0
__tillr_proc_defer=0
__tillr_proc_source_arg0=
if __tillr_proc_is_nix_wrapper; then
    unset -f __tillr_proc_is_nix_wrapper
    return 0 2>/dev/null || exit 0
fi
# macOS /bin/bash 3.2 sources BASH_ENV before it sets $0 to the script path, so $0 can
# still be 'bash' here. Keep the wrapper decision open: __tillr_proc_begin repeats the
# check once, on the first DEBUG trap that sees $0 change.
__tillr_proc_defer=1
__tillr_proc_source_arg0=${0:-}

__tillr_proc_cap=512
__tillr_proc_pending=0
__tillr_proc_seq=0
__tillr_proc_exit_stderr=

# __tillr_proc_iso <EPOCHREALTIME> — sets __tillr_proc_ts to an ISO-8601 UTC stamp with
# milliseconds, from the builtin clock and integer arithmetic alone. Empty when the shell
# has no EPOCHREALTIME (bash < 5): a missing clock drops the time, never the row.
#
# Arithmetic rather than `printf '%(...)T'`, for two measured reasons: that conversion
# formats in the shell's LOCAL zone, so a ran-on-a-`TZ=America/New_York`-host stamp read
# 01:01:19Z for a command `date -u` printed 06:01:19Z and the §8.3 edit/test join ordered
# a later suite before the edit that preceded it; and the obvious repair — `TZ=UTC0
# printf ...` — costs bash a `tzset` save/restore per call, measured at +0.4 ms per
# command on a 400-command loop, a third of the whole §7.2 overhead budget. The civil-date
# decomposition is Howard Hinnant's `civil_from_days`, valid for epoch seconds ≥ 0.
__tillr_proc_iso() {
    local t=${1:-} whole frac days secs z era doe yoe y doy mp d mon
    __tillr_proc_ts=
    if [ -z "$t" ]; then
        return 0
    fi
    t=${t/[.,]/.}
    whole=${t%%.*}
    frac=${t#*.}
    if [ "$whole" = "$t" ]; then
        return 0
    fi
    case $whole in
        ''|*[!0-9]*) return 0 ;;
    esac
    days=$(( whole / 86400 ))
    secs=$(( whole - days * 86400 ))
    z=$(( days + 719468 ))
    era=$(( (z >= 0 ? z : z - 146096) / 146097 ))
    doe=$(( z - era * 146097 ))
    yoe=$(( (doe - doe / 1460 + doe / 36524 - doe / 146096) / 365 ))
    y=$(( yoe + era * 400 ))
    doy=$(( doe - (365 * yoe + yoe / 4 - yoe / 100) ))
    mp=$(( (5 * doy + 2) / 153 ))
    d=$(( doy - (153 * mp + 2) / 5 + 1 ))
    mon=$(( mp < 10 ? mp + 3 : mp - 9 ))
    if [ "$mon" -le 2 ]; then
        y=$(( y + 1 ))
    fi
    printf -v __tillr_proc_ts '%04d-%02d-%02dT%02d:%02d:%02d' \
        "$y" "$mon" "$d" $(( secs / 3600 )) $(( secs % 3600 / 60 )) $(( secs % 60 ))
    __tillr_proc_ts="${__tillr_proc_ts}.${frac:0:3}Z"
    return 0
}

# __tillr_proc_elapsed <start> <end> — sets __tillr_proc_ms to whole milliseconds, or
# empty when either stamp is unusable. Both stamps are EPOCHREALTIME strings, whose
# digits are microseconds, so the difference divided by 1000 is the duration.
__tillr_proc_elapsed() {
    local s=${1:-} e=${2:-}
    __tillr_proc_ms=
    s=${s/[.,]/}
    e=${e/[.,]/}
    case $s$e in
        *[!0-9]*|'') return 0 ;;
    esac
    if [ "${#s}" -ne "${#e}" ]; then
        return 0
    fi
    __tillr_proc_ms=$(( (e - s) / 1000 ))
    return 0
}

# __tillr_proc_json_str <value> — escapes JSON-forbidden characters in a string field
# using shell builtins only, storing the result in `__tillr_proc_escaped`.
__tillr_proc_json_str() {
    local s=${1:-}
    s=${s//\\/\\\\}
    s=${s//\"/\\\"}
    s=${s//$'\n'/\\n}
    s=${s//$'\t'/\\t}
    s=${s//$'\r'/\\r}
    s=${s//$'\b'/\\b}
    s=${s//$'\f'/\\f}
    s=${s//[$'\001'-$'\037']/}
    __tillr_proc_escaped=$s
}

# __tillr_proc_flush <exit status> — writes the pending command's line, if any.
#
# The guard `__tillr_proc_pending` is cleared first: this function runs inside a trap,
# and a line must never describe the write that writes it.
__tillr_proc_flush() {
    local rc=${1:-0}
    if [ "${__tillr_proc_pending:-0}" != 1 ]; then
        return 0
    fi
    __tillr_proc_pending=0
    local dir=${TILLR_TRACE_DIR:-}
    local cmd=${__tillr_proc_cmd:-}
    local cwd=${PWD:-}
    local raw_cwd=$cwd
    local run_id=${TILLR_RUN_ID:-}
    local lane_id=${TILLR_LANE_ID:-}
    local start=${__tillr_proc_start:-}
    local end=${EPOCHREALTIME:-}
    local rel=
    local rel_json=null
    local ts= ts_end= ms= span=
    local __tillr_proc_escaped=

    __tillr_proc_iso "$start"
    ts=$__tillr_proc_ts
    __tillr_proc_iso "$end"
    ts_end=$__tillr_proc_ts
    __tillr_proc_elapsed "$start" "$end"
    ms=$__tillr_proc_ms

    __tillr_proc_seq=$(( ${__tillr_proc_seq:-0} + 1 ))
    span="sh-${BASHPID:-$$}-${__tillr_proc_seq}"

    # JSON string escaping with parameter expansion only: no `jq`, no subshell per field.
    __tillr_proc_json_str "$cmd"
    cmd=${__tillr_proc_escaped:0:$__tillr_proc_cap}
    case $cmd in
        *\\)
            local bs_tail=${cmd##*[!\\]}
            if [ $(( ${#bs_tail} % 2 )) -eq 1 ]; then
                cmd=${cmd%\\}
            fi
            ;;
    esac

    __tillr_proc_json_str "$cwd"
    cwd=$__tillr_proc_escaped

    __tillr_proc_json_str "$run_id"
    run_id=$__tillr_proc_escaped

    __tillr_proc_json_str "$lane_id"
    lane_id=$__tillr_proc_escaped

    # A repo-relative cwd is what the §8.3 owed-suite join reads: the cwd with the
    # repository root stripped when the run named one, and `null` otherwise — the indexer
    # then falls back to finding the module inside the absolute path.
    if [ -n "${TILLR_REPO_ROOT:-}" ]; then
        rel=${raw_cwd#"${TILLR_REPO_ROOT%/}"/}
        if [ "$rel" != "$raw_cwd" ]; then
            __tillr_proc_json_str "$rel"
            rel_json="\"$__tillr_proc_escaped\""
        fi
    fi

    if [ -n "$dir" ] && [ -d "$dir" ] && [ -w "$dir" ]; then
        {
            printf '{"kind":"proc.exec","seam":"bash-shim","ts":"%s","ts_end":"%s","duration_ms":%s,"run_id":"%s","lane_id":"%s","pid":%d,"ppid":%d,"cwd":"%s","repo_rel_cwd":%s,"exit_code":%d,"span_id":"%s","cmd":"%s"}\n' \
                "$ts" "$ts_end" "${ms:-null}" "$run_id" "$lane_id" \
                "${BASHPID:-$$}" "$PPID" "$cwd" "$rel_json" "$rc" "$span" "$cmd" \
                >>"$dir/proc-exec.jsonl"
        } 2>/dev/null || true
    fi
    return 0
}

# __tillr_proc_skip <cmd> — returns 0 when <cmd> is a shell builtin, keyword/conditional,
# or pure variable assignment so it is not recorded as proc.exec.  Pure builtins only;
# no forks or subshells.
__tillr_proc_skip() {
    local s=${1:-}
    case $s in
        [[:space:]]*)
            while case $s in [[:space:]]*) true ;; *) false ;; esac; do
                s=${s#?}
            done
            ;;
    esac
    case $s in
        ''|'('*|'[['*) return 0 ;;
    esac

    local w=${s%%[[:space:]]*}
    case $w in
        *=*|*\[*)
            while :; do
                case $s in
                    '') return 0 ;;
                    [a-zA-Z_]*=*) ;;
                    *) break ;;
                esac
                local lhs=${s%%=*}
                local after=${s#*=}
                lhs=${lhs%+}
                case $lhs in
                    *[!a-zA-Z0-9_]*)
                        local name=${lhs%%\[*}
                        case $name in
                            ''|[0-9]*|*[!a-zA-Z0-9_]*) break ;;
                        esac
                        local rest_lhs=${lhs#"$name"}
                        case $rest_lhs in
                            \[*\]) ;;
                            *) break ;;
                        esac
                        ;;
                    '') break ;;
                esac
                case $after in
                    '('*) return 0 ;;
                    *[[:space:]]*) ;;
                    *) return 0 ;;
                esac
                local i=0 len=${#after} ch q= depth=0 esc=0
                while [ "$i" -lt "$len" ]; do
                    ch=${after:$i:1}
                    if [ "$esc" -eq 1 ]; then
                        esc=0
                    elif [ -n "$q" ]; then
                        if [ "$q" = "'" ]; then
                            [ "$ch" = "'" ] && q=
                        elif [ "$q" = '"' ]; then
                            if [ "$ch" = '\' ]; then
                                esc=1
                            elif [ "$ch" = '"' ]; then
                                q=
                            fi
                        fi
                    else
                        case $ch in
                            '\') esc=1 ;;
                            "'"|'"') q=$ch ;;
                            '(') depth=$(( depth + 1 )) ;;
                            ')') [ "$depth" -gt 0 ] && depth=$(( depth - 1 )) ;;
                            ' '|$'\t'|$'\n')
                                if [ "$depth" -eq 0 ]; then
                                    break
                                fi
                                ;;
                        esac
                    fi
                    i=$(( i + 1 ))
                done
                s=${after:$i}
                case $s in
                    [[:space:]]*)
                        while case $s in [[:space:]]*) true ;; *) false ;; esac; do
                            s=${s#?}
                        done
                        ;;
                esac
            done
            w=${s%%[[:space:]]*}
            ;;
    esac

    case $w in
        ''|'('*|'[['*) return 0 ;;
        .|':'|'['|alias|bg|bind|break|builtin|caller|case|cd|command|compgen|complete|compopt|continue|coproc|declare|dirs|disown|do|done|echo|elif|else|enable|esac|eval|exec|exit|export|false|fc|fg|fi|for|function|getopts|hash|help|history|if|in|jobs|kill|let|local|logout|mapfile|popd|printf|pushd|pwd|read|readarray|readonly|return|select|set|shift|shopt|source|suspend|test|then|time|times|trap|true|type|typeset|ulimit|umask|unalias|unset|until|wait|while|'{'|'}'|'!')
            return 0 ;;
    esac
    return 1
}

# The DEBUG trap fires before every simple command of the shell, which is the only
# per-command hook a non-interactive bash offers. It records the command that just
# finished (its status is the `$?` on entry) and remembers the one about to start, and
# the EXIT trap writes the last one. Returning 0 matters: a DEBUG trap's status is the
# shell's, and a non-zero one can skip the command it fired for.
__tillr_proc_begin() {
    local rc=${1:-0} cmd=${2:-}
    # The EXIT group's redirection used to be marked by a global stderr variable.
    # Keep the EXIT guard explicit and fail-open here; it only suppresses a flush.
    if [ -n "${__tillr_proc_exit_stderr:-}" ]; then
        return 0
    fi
    # The deferred wrapper check: once, on the first trap that sees $0 differ from its
    # value at BASH_ENV source time. A match is a Nix wrapper: flush the command before
    # it, then leave the handlers to the DEBUG trap body, which removes them.
    if [ "${__tillr_proc_defer:-0}" = 1 ] && [ "${0:-}" != "${__tillr_proc_source_arg0:-}" ]; then
        __tillr_proc_defer=0
        if __tillr_proc_is_nix_wrapper; then
            if [ "${__tillr_proc_pending:-0}" = 1 ]; then
                __tillr_proc_flush "$rc" || true
            fi
            __tillr_proc_pending=0
            __tillr_proc_nix_skip=1
            return 0
        fi
    fi
    if [ "${__tillr_proc_nix_skip:-0}" = 1 ]; then
        return 0
    fi
    case $cmd in
        *'__tillr_proc_'*|*'__TILLR_PROC_'*) return 0 ;;
    esac
    # Flush any pending external command first so its exit_code and ts_end come from
    # this trap entry, even when the next statement is filtered out.
    if [ "${__tillr_proc_pending:-0}" = 1 ]; then
        __tillr_proc_flush "$rc" || true
    fi
    if __tillr_proc_skip "$cmd"; then
        return 0
    fi
    __tillr_proc_cmd=$cmd
    __tillr_proc_start=${EPOCHREALTIME:-}
    __tillr_proc_pending=1
    return 0
}

# The EXIT trap writes the final command and returns the shell's own status unchanged.
__tillr_proc_exit() {
    local rc=${1:-0}
    __tillr_proc_flush "$rc" || true
    return "$rc"
}

# The EXIT trap goes in first, and the DEBUG trap is installed as the file's last
# statement with no `|| true` after it: a list would leave one more command to fire for,
# and that command is the shim's own plumbing, not the shell's work. Both bodies run
# inside `{ ...; } 2>/dev/null` so that even the trap invocation's own `-x` line lands in
# the redirect — a run's shell keeps its stderr byte for byte.
# Capture $? before any trap-internal assignment or builtin.  The active sentinel
# prevents set -T/-E/functrace and BASH_ENV re-entry from tracing the shim itself or
# recursively invoking DEBUG for the trap's helper functions.  DEBUG always ends with
# status 0 so it cannot turn a failing command into a trap failure or skip real work.
trap '{ __tillr_proc_exit_rc=$?; __tillr_proc_exit_stderr=1; __tillr_proc_active=1; __tillr_proc_exit "$__tillr_proc_exit_rc"; __tillr_proc_active=0; } 2>"${__tillr_proc_exit_stderr:=/dev/null}"' EXIT
trap '{ __tillr_proc_debug_rc=$?; __tillr_proc_debug_cmd=${BASH_COMMAND:-}; if [ "${__tillr_proc_active:-0}" = 1 ]; then :; elif [ -n "${__tillr_proc_exit_stderr:-}" ]; then :; else __tillr_proc_active=1; __tillr_proc_begin "$__tillr_proc_debug_rc" "$__tillr_proc_debug_cmd"; __tillr_proc_active=0; if [ "${__tillr_proc_nix_skip:-0}" = 1 ]; then trap - DEBUG EXIT; fi; fi; } 2>/dev/null' DEBUG
