# just.sh — the repository's lifecycle recipes (D-LS7 table row "Root recipes"). POSIX sh.

# shim__just_find <dir>: the justfile just would use from <dir>.
shim__just_find() {
    __jf_d=$1
    while :; do
        for __jf_n in .justfile justfile Justfile .Justfile; do
            if [ -f "$__jf_d/$__jf_n" ]; then
                printf '%s\n' "$__jf_d/$__jf_n"
                return 0
            fi
        done
        [ "$__jf_d" = / ] && return 1
        __jf_d=${__jf_d%/*}
        [ -n "$__jf_d" ] || __jf_d=/
    done
}

# shim__just_judge args...: refuse the root recipes of a justfile inside the repository or worktree.
shim__just_judge() {
    __ju_file= __ju_dir= __ju_names= __ju_end=0
    while [ $# -gt 0 ]; do
        __ju_a=$1
        shift
        if [ "$__ju_end" = 1 ]; then
            __ju_names="$__ju_names $__ju_a"
            continue
        fi
        case $__ju_a in
            --) __ju_end=1 ;;
            -f | --justfile) __ju_file=${1:-}; [ $# -gt 0 ] && shift ;;
            --justfile=*) __ju_file=${__ju_a#*=} ;;
            -d | --working-directory) __ju_dir=${1:-}; [ $# -gt 0 ] && shift ;;
            --working-directory=*) __ju_dir=${__ju_a#*=} ;;
            --set) [ $# -gt 1 ] && shift 2 ;;
            --shell | --shell-arg | --color | --dotenv-filename | --dotenv-path | --chooser | --command-color | --dump-format | --list-heading | --list-prefix | --tempdir | --unstable-format)
                [ $# -gt 0 ] && shift
                ;;
            -l | --list | -s | --show | --summary | --dump | --evaluate | --choose | --init | --fmt | -e | --edit | --completions | --variables | --man | -h | --help | -V | --version | --groups | --changelog)
                return 0
                ;;
            -*) ;;
            *=*) ;;
            *) __ju_names="$__ju_names $__ju_a" ;;
        esac
    done
    [ -n "$__ju_names" ] || return 0
    if [ -n "$__ju_file" ]; then
        __ju_jf=$(shim_phys "$__ju_file" 1)
    else
        __ju_start=$(shim_phys "${__ju_dir:-.}" 1)
        __ju_jf=$(shim__just_find "$__ju_start") || return 0
        __ju_jf=$(shim_phys "$__ju_jf" 1)
    fi
    __ju_in=0
    for __ju_z in "${TILLR_REPO_ROOT:-}" "${TILLR_TARGET_DIR:-}" "${TILLR_LANE_ROOT:-}"; do
        [ -n "$__ju_z" ] && shim_within "$__ju_jf" "$__ju_z" && __ju_in=1
    done
    [ "$__ju_in" = 1 ] || return 0
    for __ju_n in $__ju_names; do
        __ju_r=${__ju_n##*::}
        __ju_r=${__ju_r##*/}
        case $__ju_r in
            done | tillr-build | tillr-roll | tillr-keep | tillr-restart | pack-docs)
                SHIM_HIT=$__ju_r
                SHIM_WHY="just $__ju_r runs the repository's lifecycle recipe from $__ju_jf; it holds the landing lock or rewrites shared tillr state"
                return 1
                ;;
        esac
    done
    return 0
}

shim_main_just() {
    shim__just_judge "$@" && shim_forward just "$@"
    shim_guard just root-recipe "$SHIM_WHY" \
        "run the targeted recipe you need (just pack-sync, just pack-sync-test, just go-test-shards, just format); the loop runs done, tillr-build, tillr-roll, tillr-keep, tillr-restart and pack-docs." "$SHIM_HIT" "$@"
}
