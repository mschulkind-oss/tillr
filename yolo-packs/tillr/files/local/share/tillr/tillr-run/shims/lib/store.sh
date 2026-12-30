# store.sh — live store and CLI protection (D-LS7). POSIX sh. Sourced after paths.sh.

# shim__store_deny <why> <target>
shim__store_deny() {
    SHIM_WHY=$1 SHIM_HIT=${2:-}
    return 1
}

# shim__sqlite_judge args...: refuse opening a database in live loop or gate state.
shim__sqlite_judge() {
    for __sq_a in "$@"; do
        case $__sq_a in -* | '') continue ;; esac
        __sq_p=$__sq_a
        case $__sq_p in file:*) __sq_p=${__sq_p#file:}; __sq_p=${__sq_p#//}; __sq_p=${__sq_p%%\?*} ;; esac
        case $__sq_p in *'
'* | :memory:) continue ;; esac
        __sq_phys=$(shim_phys "$__sq_p" 1)
        if shim_live_zone "$__sq_phys"; then
            shim__store_deny "$__sq_phys is the live loop store or gate state" "$__sq_phys"
            return
        fi
    done
    return 0
}

shim_main_sqlite3() {
    shim__sqlite_judge "$@" && shim_forward sqlite3 "$@"
    if [ "${TILLR_SEAT:-}" = mechanic ]; then
        shim_refuse sqlite3 mechanic-live-store "$SHIM_WHY" \
            "the mechanic seat cannot open the live store with sqlite3; use the mediated tillr CLI faces or copy a snapshot to \$TILLR_SCRATCH_DIR." "$SHIM_HIT" "$@"
    fi
    shim_guard sqlite3 live-store "$SHIM_WHY" \
        "copy the database to \$TILLR_SCRATCH_DIR and open the copy; the live store belongs to the loop." "$SHIM_HIT" "$@"
}

# shim__cli_judge args...: tillr and tillr-* against the live store or the repository root.
shim__cli_judge() {
    if [ "${__cli_tool:-}" = tillr-run ] && [ "${1:-}" = lane-rebase ]; then
        return 0
    fi
    for __cj_a in "$@"; do
        case $__cj_a in
            --) break ;;
            -h | --help | --version) return 0 ;;
        esac
    done
    __cj_root= __cj_store= __cj_end=0 __cj_sub= __cj_expect=0
    while [ $# -gt 0 ]; do
        __cj_a=$1
        shift
        [ "$__cj_end" = 1 ] && continue
        if [ "$__cj_expect" = 1 ]; then
            __cj_expect=0
            continue
        fi
        case $__cj_a in
            --) __cj_end=1 ;;
            --root=*) __cj_root=${__cj_a#--root=} ;;
            --store=*) __cj_store=${__cj_a#--store=} ;;
            --root) __cj_root=${1:-}; [ $# -gt 0 ] && shift ;;
            --store) __cj_store=${1:-}; [ $# -gt 0 ] && shift ;;
            --format | --config | --policy | -C) __cj_expect=1 ;;
            -*) ;;
            *) [ -z "$__cj_sub" ] && __cj_sub=$__cj_a ;;
        esac
    done
    if [ -n "$__cj_store" ]; then
        __cj_p=$(shim_phys "$__cj_store" 1)
        if [ -n "${TILLR_LOOP_STORE:-}" ] && shim_within "$__cj_p" "$TILLR_LOOP_STORE" && ! shim__in_allowed "$__cj_p"; then
            shim__store_deny "--store $__cj_p is the live loop store ($TILLR_LOOP_STORE)" "$__cj_p"
            return
        fi
    fi
    case ${__cli_tool:-} in
        tillr)
            case $__cj_sub in
                schema | doctor | version | help) return 0 ;;
            esac
            ;;
        tillr-gate)
            case $__cj_sub in
                plan | change | list | needs | classify | schema | version | help)
                    if [ -z "$__cj_root" ] || [ "$(shim_phys "$__cj_root" 1)" != "${TILLR_REPO_ROOT:-}" ]; then
                        return 0
                    fi
                    ;;
            esac
            ;;
    esac
    [ -n "${TILLR_REPO_ROOT:-}" ] || return 0
    if [ -n "$__cj_root" ]; then
        __cj_p=$(shim_phys "$__cj_root" 1)
        if [ "$__cj_p" = "$TILLR_REPO_ROOT" ]; then
            shim__store_deny "--root $__cj_p is the repository root, whose store is the live one" "$__cj_p"
            return
        fi
    elif [ -z "$__cj_store" ]; then
        __cj_p=$(pwd -P)
        if shim_within "$__cj_p" "$TILLR_REPO_ROOT" && ! shim__in_allowed "$__cj_p"; then
            shim__store_deny "with no --root or --store the command runs against the repository root's live store ($TILLR_REPO_ROOT/.tillr)" "$__cj_p"
            return
        fi
    fi
    return 0
}

# shim__mechanic_first_pos <skip> args...: prints the first non-flag positional after <skip> args,
# or HELP_OR_VERSION if -h/--help/--version appears before it.
shim__mechanic_first_pos() {
    __mp_skip=$1
    shift
    __mp_i=0
    __mp_expect=0
    for __mp_a in "$@"; do
        __mp_i=$((__mp_i + 1))
        [ "$__mp_i" -le "$__mp_skip" ] && continue
        if [ "$__mp_expect" = 1 ]; then
            __mp_expect=0
            continue
        fi
        case $__mp_a in
            --) return 1 ;;
            -h | --help | --version) printf '%s\n' "$__mp_a"; return 0 ;;
            --store | --root | --format | --config | --policy | -C) __mp_expect=1 ;;
            -*) ;;
            *) printf '%s %s\n' "$__mp_i" "$__mp_a"; return 0 ;;
        esac
    done
    return 1
}

shim__mechanic_item_dep_ok() {
    __mid_add=0
    for __mid_a in "$@"; do
        case $__mid_a in
            -h | --help) return 0 ;;
            --remove | --remove=*) return 1 ;;
            --add) __mid_add=1 ;;
        esac
    done
    [ "$__mid_add" = 1 ]
}

# shim__mechanic_cli_allow <tool> args...: returns 0 if TILLR_SEAT=mechanic permits the command
# against the live store; otherwise sets SHIM_WHY and returns 1.
shim__mechanic_cli_allow() {
    __mc_tool=$1
    shift
    __mc_group=
    __mc_offset=0
    case $__mc_tool in
        tillr)
            __mc_hit=$(shim__mechanic_first_pos 0 "$@") || {
                SHIM_WHY="tillr with no subcommand is not permitted on the mechanic seat"
                return 1
            }
            case $__mc_hit in
                -h | --help | --version) return 0 ;;
            esac
            __mc_offset=${__mc_hit%% *}
            __mc_group=${__mc_hit#* }
            ;;
        tillr-*)
            __mc_group=${__mc_tool#tillr-}
            __mc_offset=0
            ;;
        *)
            SHIM_WHY="$__mc_tool is not permitted on the mechanic seat"
            return 1
            ;;
    esac

    __mc_vhit=$(shim__mechanic_first_pos "$__mc_offset" "$@") || __mc_vhit=""
    __mc_verb=${__mc_vhit#* }
    case $__mc_verb in
        -h | --help | --version) return 0 ;;
    esac

    case $__mc_group in
        view)
            if [ "$__mc_verb" = serve ]; then
                SHIM_WHY="tillr view serve is forbidden on the mechanic seat"
                return 1
            fi
            return 0
            ;;
        item)
            case $__mc_verb in
                list | show | request) return 0 ;;
                dep)
                    if shim__mechanic_item_dep_ok "$@"; then
                        return 0
                    fi
                    SHIM_WHY="tillr item dep on the mechanic seat requires --add and forbids --remove"
                    return 1
                    ;;
                *)
                    SHIM_WHY="tillr item $__mc_verb is forbidden on the mechanic seat"
                    return 1
                    ;;
            esac
            ;;
        drain)
            case $__mc_verb in
                why | workers | policy | workflow | mechanic-logs | mechanic-suite | mechanic-revert | mechanic-pause | split | split-call | restart | restage-lane)
                    return 0
                    ;;
                *)
                    SHIM_WHY="tillr drain $__mc_verb is forbidden on the mechanic seat"
                    return 1
                    ;;
            esac
            ;;
        gate)
            case $__mc_verb in
                status | list) return 0 ;;
                *)
                    SHIM_WHY="tillr-gate $__mc_verb is forbidden on the mechanic seat"
                    return 1
                    ;;
            esac
            ;;
        run)
            case $__mc_verb in
                status | lanes | lane-rebase | pi-stop-at-gap | pi-compact | extract-report)
                    return 0
                    ;;
                *)
                    SHIM_WHY="tillr run $__mc_verb is forbidden on the mechanic seat"
                    return 1
                    ;;
            esac
            ;;
        watch)
            case $__mc_verb in
                status | lint) return 0 ;;
                *)
                    SHIM_WHY="tillr watch $__mc_verb is forbidden on the mechanic seat"
                    return 1
                    ;;
            esac
            ;;
        store)
            case $__mc_verb in
                inventory | definition | check | events) return 0 ;;
                *)
                    SHIM_WHY="tillr store $__mc_verb is forbidden on the mechanic seat"
                    return 1
                    ;;
            esac
            ;;
        trace)
            case $__mc_verb in
                tick | audit | run | cost | discrepancies) return 0 ;;
                *)
                    SHIM_WHY="tillr trace $__mc_verb is forbidden on the mechanic seat"
                    return 1
                    ;;
            esac
            ;;
        *)
            SHIM_WHY="$__mc_tool $__mc_group is forbidden on the mechanic seat"
            return 1
            ;;
    esac
}

# shim__triage_cli_allow <tool> args...: returns 0 if TILLR_SEAT=triage permits the command
# against the live store (matching run/triage_guard.go); otherwise sets SHIM_WHY and returns 1.
shim__triage_cli_allow() {
    __tc_tool=$1
    shift
    __tc_group=
    __tc_offset=0
    case $__tc_tool in
        tillr)
            __tc_hit=$(shim__mechanic_first_pos 0 "$@") || {
                SHIM_WHY="tillr with no subcommand is not permitted on the triage seat"
                return 1
            }
            case $__tc_hit in
                -h | --help | --version) return 0 ;;
            esac
            __tc_offset=${__tc_hit%% *}
            __tc_group=${__tc_hit#* }
            ;;
        tillr-*)
            __tc_group=${__tc_tool#tillr-}
            __tc_offset=0
            ;;
        *)
            SHIM_WHY="$__tc_tool is not permitted on the triage seat"
            return 1
            ;;
    esac

    __tc_vhit=$(shim__mechanic_first_pos "$__tc_offset" "$@") || __tc_vhit=""
    __tc_verb=${__tc_vhit#* }
    case $__tc_verb in
        -h | --help | --version) return 0 ;;
    esac

    case $__tc_group in
        view)
            if [ "$__tc_verb" = serve ]; then
                SHIM_WHY="tillr view serve is forbidden on the triage seat"
                return 1
            fi
            return 0
            ;;
        item)
            case $__tc_verb in
                list | show | request) return 0 ;;
                dep)
                    if shim__mechanic_item_dep_ok "$@"; then
                        return 0
                    fi
                    SHIM_WHY="tillr item dep on the triage seat requires --add and forbids --remove"
                    return 1
                    ;;
                *)
                    SHIM_WHY="tillr item $__tc_verb is forbidden on the triage seat"
                    return 1
                    ;;
            esac
            ;;
        run)
            case $__tc_verb in
                status | lanes | pi-stop-at-gap | pi-compact | extract-report)
                    return 0
                    ;;
                *)
                    SHIM_WHY="tillr run $__tc_verb is forbidden on the triage seat"
                    return 1
                    ;;
            esac
            ;;
        drain)
            case $__tc_verb in
                why | workers | policy | workflow) return 0 ;;
                *)
                    SHIM_WHY="tillr drain $__tc_verb is forbidden on the triage seat"
                    return 1
                    ;;
            esac
            ;;
        watch)
            case $__tc_verb in
                status | lint | record-triage) return 0 ;;
                *)
                    SHIM_WHY="tillr watch $__tc_verb is forbidden on the triage seat"
                    return 1
                    ;;
            esac
            ;;
        store)
            case $__tc_verb in
                inventory | charter | definition | check | events) return 0 ;;
                *)
                    SHIM_WHY="tillr store $__tc_verb is forbidden on the triage seat"
                    return 1
                    ;;
            esac
            ;;
        trace)
            case $__tc_verb in
                tick | audit | run | cost | discrepancies | slow) return 0 ;;
                *)
                    SHIM_WHY="tillr trace $__tc_verb is forbidden on the triage seat"
                    return 1
                    ;;
            esac
            ;;
        *)
            SHIM_WHY="$__tc_tool $__tc_group is forbidden on the triage seat"
            return 1
            ;;
    esac
}

shim_main_cli() {
    __cli_tool=$1
    shift
    shim__cli_judge "$@" && shim_forward "$__cli_tool" "$@"
    if [ "${TILLR_SEAT:-}" = mechanic ]; then
        if shim__mechanic_cli_allow "$__cli_tool" "$@"; then
            shim_forward "$__cli_tool" "$@"
        fi
        shim_refuse "$__cli_tool" mechanic-live-store "$SHIM_WHY" \
            "use only the mediated mechanic CLI faces or read-only queries on the mechanic seat." "$SHIM_HIT" "$@"
    fi
    if [ "${TILLR_SEAT:-}" = triage ]; then
        if shim__triage_cli_allow "$__cli_tool" "$@"; then
            shim_forward "$__cli_tool" "$@"
        fi
        shim_refuse "$__cli_tool" triage-live-store "$SHIM_WHY" \
            "use only the allowlisted triage CLI faces or read-only queries on the triage seat." "$SHIM_HIT" "$@"
    fi
    shim_guard "$__cli_tool" live-store "$SHIM_WHY" \
        "point it at a temporary store and root (--store <tmp>/state.db --root <tmp>) built under \$TILLR_SCRATCH_DIR; the live store belongs to the loop." "$SHIM_HIT" "$@"
}
