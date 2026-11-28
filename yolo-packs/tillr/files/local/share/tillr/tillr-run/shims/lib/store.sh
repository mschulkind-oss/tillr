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
    shim_guard sqlite3 live-store "$SHIM_WHY" \
        "copy the database to \$TILLR_SCRATCH_DIR and open the copy; the live store belongs to the loop." "$SHIM_HIT" "$@"
}

# shim__cli_judge args...: tillr and tillr-* against the live store or the repository root.
shim__cli_judge() {
    __cj_root= __cj_store= __cj_end=0
    while [ $# -gt 0 ]; do
        __cj_a=$1
        shift
        [ "$__cj_end" = 1 ] && continue
        case $__cj_a in
            --) __cj_end=1 ;;
            --root=*) __cj_root=${__cj_a#--root=} ;;
            --store=*) __cj_store=${__cj_a#--store=} ;;
            --root) __cj_root=${1:-}; [ $# -gt 0 ] && shift ;;
            --store) __cj_store=${1:-}; [ $# -gt 0 ] && shift ;;
        esac
    done
    if [ -n "$__cj_store" ]; then
        __cj_p=$(shim_phys "$__cj_store" 1)
        if [ -n "${TILLR_LOOP_STORE:-}" ] && shim_within "$__cj_p" "$TILLR_LOOP_STORE" && ! shim__in_allowed "$__cj_p"; then
            shim__store_deny "--store $__cj_p is the live loop store ($TILLR_LOOP_STORE)" "$__cj_p"
            return
        fi
    fi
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

shim_main_cli() {
    __cli_tool=$1
    shift
    shim__cli_judge "$@" && shim_forward "$__cli_tool" "$@"
    shim_guard "$__cli_tool" live-store "$SHIM_WHY" \
        "point it at a temporary store and root (--store <tmp>/state.db --root <tmp>) built under \$TILLR_SCRATCH_DIR; the live store belongs to the loop." "$SHIM_HIT" "$@"
}
