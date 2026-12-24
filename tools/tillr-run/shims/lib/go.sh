# go.sh — the whole-suite guardrail (OQ-LS2, OQ-ER2). POSIX sh. Sourced after paths.sh.
#
# go/whole-suite has no bypass variable: only a loop-written suite grant lets a lane run a whole
# module. A grant is the file $TILLR_LOOP_STORE/suite-grants/<run id>/<module with / as __>.json;
# a run spends it once, by renaming it to <name>.used.

# shim__go_count <dir>: how many top-level Test, Fuzz and Example functions the *_test.go files
# directly in <dir> declare.
shim__go_count() {
    __gn=0
    for __gf in "$1"/*_test.go; do
        [ -f "$__gf" ] || continue
        while IFS= read -r __gl || [ -n "$__gl" ]; do
            case $__gl in
                'func Test'* | 'func Fuzz'* | 'func Example'*)
                    __gr=${__gl#func }
                    __gr=${__gr#Test}
                    __gr=${__gr#Fuzz}
                    __gr=${__gr#Example}
                    case $__gr in
                        '(' | '('* | [!a-z]*'('*) __gn=$((__gn + 1)) ;;
                    esac
                    ;;
            esac
        done <"$__gf"
    done
    printf '%s\n' "$__gn"
}

# shim__go_pattern_dir <module dir> <working dir> <ellipsis pattern>: print the local package
# directory before the final /..., or fail when the pattern cannot be mapped locally.
shim__go_pattern_dir() {
    __pd_mod=$1
    __pd_cwd=$2
    __pd_pat=$3
    case $__pd_pat in */...) __pd_base=${__pd_pat%/...} ;; *) return 1 ;; esac
    case $__pd_base in
        /*) __pd_dir=$__pd_base ;;
        . | ./* | ../*) __pd_dir=$__pd_cwd/$__pd_base ;;
        *)
            __pd_path=$(shim__go_mod_path "$__pd_mod/go.mod") || return 1
            case $__pd_base in
                "$__pd_path") __pd_dir=$__pd_mod ;;
                "$__pd_path"/*) __pd_dir=$__pd_mod/${__pd_base#"$__pd_path"/} ;;
                *) return 1 ;;
            esac
            ;;
    esac
    __pd_dir=$(shim_phys "$__pd_dir" 1) || return 1
    [ -d "$__pd_dir" ] || return 1
    printf '%s\n' "$__pd_dir"
}

# shim__go_count_tree <dir>: maximum top-level test count in <dir> or any package below it.
# The policy limit is per package; a narrow subtree with several small packages is still narrow.
shim__go_count_tree() {
    __pt_max=$(shim__go_count "$1")
    for __pt_child in "$1"/*; do
        [ -d "$__pt_child" ] && [ ! -L "$__pt_child" ] || continue
        __pt_n=$(shim__go_count_tree "$__pt_child")
        [ "$__pt_n" -gt "$__pt_max" ] && __pt_max=$__pt_n
    done
    printf '%s\n' "$__pt_max"
}

# shim__go_narrow <pattern>: does a -run pattern select fewer than every test?
shim__go_narrow() {
    __gp=$(printf '%s' "$1" | tr -d '^$()[:space:]')
    case $__gp in
        '' | . | '.*' | '.+' | '.*.*') return 1 ;;
    esac
    return 0
}

# shim__go_module <dir>: the directory holding the go.mod that governs <dir>.
shim__go_module() {
    __gm=$1
    while :; do
        if [ -f "$__gm/go.mod" ]; then
            printf '%s\n' "$__gm"
            return 0
        fi
        [ "$__gm" = / ] && return 1
        __gm=${__gm%/*}
        [ -n "$__gm" ] || __gm=/
    done
}

# shim__go_mod_path <go.mod>: prints the module path from <go.mod> (zero forks).
shim__go_mod_path() {
    [ -r "$1" ] || return 1
    while IFS= read -r __mp_line || [ -n "$__mp_line" ]; do
        case $__mp_line in
            'module '* | 'module	'*)
                __mp_rest=${__mp_line#module}
                while :; do
                    case $__mp_rest in
                        ' '* | '	'*) __mp_rest=${__mp_rest#?} ;;
                        *) break ;;
                    esac
                done
                __mp_rest=${__mp_rest%%//*}
                while :; do
                    case $__mp_rest in
                        *' ' | *'	') __mp_rest=${__mp_rest%?} ;;
                        *) break ;;
                    esac
                done
                case $__mp_rest in
                    \"*\") __mp_rest=${__mp_rest#\"}; __mp_rest=${__mp_rest%\"} ;;
                esac
                [ -n "$__mp_rest" ] || return 1
                printf '%s\n' "$__mp_rest"
                return 0
                ;;
        esac
    done <"$1"
    return 1
}

# shim__go_match_repo_mod <module dir>: if <module dir>/go.mod declares the same module path as
# <root>/go.mod or <root>/tools/*/go.mod under $TILLR_TARGET_DIR or $TILLR_REPO_ROOT, prints its
# repository-relative path and returns 0.
shim__go_match_repo_mod() {
    __gm_target=$(shim__go_mod_path "$1/go.mod") || return 1
    for __gz in "${TILLR_TARGET_DIR:-}" "${TILLR_REPO_ROOT:-}"; do
        [ -n "$__gz" ] || continue
        for __gm_file in "$__gz/go.mod" "$__gz"/tools/*/go.mod; do
            [ -f "$__gm_file" ] || continue
            __gm_cand=$(shim__go_mod_path "$__gm_file") || continue
            if [ "$__gm_cand" = "$__gm_target" ]; then
                if [ "$__gm_file" = "$__gz/go.mod" ]; then
                    __gx=.
                else
                    __gx=${__gm_file#"$__gz/"}
                    __gx=${__gx%/go.mod}
                fi
                printf '%s\n' "${__gx:-.}"
                return 0
            fi
        done
    done
    return 1
}

# shim__go_repo_module <module dir>: is it a module of the repository (including a clone of a
# repository module under $TILLR_SCRATCH_DIR or $TMPDIR, but not a synthetic fixture module)?
# Prints its path relative to the lane target or the repository root.
shim__go_repo_module() {
    __gq=$1
    [ "${TILLR_GIT_LANDING:-}" = 1 ] || return 1
    if shim_within "$__gq" "${TILLR_SCRATCH_DIR:-}"; then
        shim__go_match_repo_mod "$__gq"
        return $?
    fi
    for __gz in "${TILLR_TARGET_DIR:-}" "${TILLR_REPO_ROOT:-}"; do
        [ -n "$__gz" ] || continue
        if shim_within "$__gq" "$__gz"; then
            __gx=${__gq#"$__gz"}
            __gx=${__gx#/}
            printf '%s\n' "${__gx:-.}"
            return 0
        fi
    done
    if [ -n "${TMPDIR:-}" ]; then
        __gt=$(shim_phys "$TMPDIR" 1)
        if shim_within "$__gq" "$__gt"; then
            shim__go_match_repo_mod "$__gq"
            return $?
        fi
    fi
    return 1
}

# shim__go_gate_present: does the repository this lane builds in declare tools/tillr-gate (the
# runner that spends a suite grant)?
shim__go_gate_present() {
    for __gz in "${TILLR_TARGET_DIR:-}" "${TILLR_REPO_ROOT:-}"; do
        [ -n "$__gz" ] && [ -f "$__gz/tools/tillr-gate/go.mod" ] && return 0
    done
    return 1
}

# shim__go_has_grant <rel module>: is a loop suite grant present for this run and module?
shim__go_has_grant() {
    [ -n "${TILLR_LOOP_STORE:-}" ] && [ -n "${TILLR_RUN_ID:-}" ] || return 1
    __gg=$TILLR_LOOP_STORE/suite-grants/$TILLR_RUN_ID/$(printf '%s' "$1" | sed 's|/|__|g').json
    [ -f "$__gg" ]
}

# shim__go_grant <rel module>: spend the loop's suite grant for this run and module, if any.
shim__go_grant() {
    shim__go_has_grant "$1" || return 1
    __gv=$(shim_resolve mv) || return 1
    "$__gv" "$__gg" "$__gg.used" 2>/dev/null
}

# shim__go_edited <module dir>: a `go test ... -run` line per package directory whose *_test.go
# files this lane edited (committed since main, staged, modified or untracked).
shim__go_edited() {
    __ge_git=$(shim_resolve git) || return 0
    __ge_base=$("$__ge_git" -C "$1" merge-base HEAD main 2>/dev/null) || __ge_base=HEAD
    __ge_files=$({
        "$__ge_git" -C "$1" diff --name-only --relative "$__ge_base" 2>/dev/null
        "$__ge_git" -C "$1" ls-files -o --exclude-standard 2>/dev/null
    } | sed -n '/_test\.go$/p' | sort -u)
    __ge_dirs=
    for __ge_f in $__ge_files; do
        case $__ge_f in */*) __ge_d=${__ge_f%/*} ;; *) __ge_d=. ;; esac
        case " $__ge_dirs " in *" $__ge_d "*) ;; *) __ge_dirs="$__ge_dirs $__ge_d" ;; esac
    done
    for __ge_d in $__ge_dirs; do
        __ge_names=
        for __ge_f in $__ge_files; do
            case $__ge_f in */*) __ge_fd=${__ge_f%/*} ;; *) __ge_fd=. ;; esac
            [ "$__ge_fd" = "$__ge_d" ] && [ -f "$1/$__ge_f" ] || continue
            __ge_names="$__ge_names $(sed -n 's/^func \(Test[A-Za-z0-9_]*\)(.*/\1/p' "$1/$__ge_f")"
        done
        __ge_names=$(printf '%s\n' $__ge_names | sort -u | tr '\n' '|')
        __ge_names=${__ge_names%|}
        [ -n "$__ge_names" ] || continue
        case $__ge_d in .) __ge_pkg=. ;; *) __ge_pkg=./$__ge_d ;; esac
        printf '         cd %s && go test %s -run '"'"'^(%s)$'"'"'\n' "$__ge_rel" "$__ge_pkg" "$__ge_names"
    done
}

# shim__go_reproduce: one line per "reproduce" command recorded in the staged evidence snapshot
# ($TILLR_EVIDENCE_FILE, JSON), or nothing when none is staged.
shim__go_reproduce() {
    [ -n "${TILLR_EVIDENCE_FILE:-}" ] && [ -r "$TILLR_EVIDENCE_FILE" ] || return 0
    sed 's/"reproduce"[[:space:]]*:[[:space:]]*"/\
&/g' "$TILLR_EVIDENCE_FILE" |
        sed -n 's/^"reproduce"[[:space:]]*:[[:space:]]*"\(\([^"\\]\|\\.\)*\)".*/\1/p' |
        sed -e 's/\\u0026/\&/g' -e 's/\\u003c/</g' -e 's/\\u003e/>/g' -e 's/\\"/"/g' -e 's/\\\\/\\/g' |
        sort -u | sed 's/^/         /'
}

# shim__go_is_tillr_gate <dir> <pkg>: does <pkg> (resolved from <dir>) name tools/tillr-gate?
shim__go_is_tillr_gate() {
    case $2 in
        github.com/mschulkind-oss/tillr-gate | github.com/mschulkind-oss/tillr-gate/ | tools/tillr-gate | tools/tillr-gate/) return 0 ;;
        /*) __gt_pd=$2 ;;
        . | ./* | ../*) __gt_pd=$1/$2 ;;
        *) return 1 ;;
    esac
    __gt_pd=$(shim_phys "$__gt_pd" 1)
    if __gt_rel=$(shim__go_repo_module "$__gt_pd") && [ "$__gt_rel" = tools/tillr-gate ]; then
        return 0
    fi
    if __gt_mod=$(shim__go_module "$__gt_pd"); then
        __gt_mod=$(shim_phys "$__gt_mod" 1)
        if __gt_rel=$(shim__go_repo_module "$__gt_mod") && [ "$__gt_rel" = tools/tillr-gate ]; then
            return 0
        fi
    fi
    return 1
}

# shim__go_judge_run <dir> args...: 0 passes `go run ...` through; 1 refuses `tillr-gate shards`
# without a suite grant, setting SHIM_HIT, SHIM_WHY and SHIM_EDITED.
shim__go_judge_run() {
    __gr_dir=$1
    shift
    while [ $# -gt 0 ]; do
        __gr_a=$1
        case $__gr_a in
            -C | --C)
                shift
                [ $# -gt 0 ] || return 0
                __gr_dir=$1
                case $__gr_dir in /*) ;; *) __gr_dir=$(pwd -P)/$__gr_dir ;; esac
                shift
                ;;
            -C=* | --C=*)
                __gr_dir=${__gr_a#*=}
                case $__gr_dir in /*) ;; *) __gr_dir=$(pwd -P)/$__gr_dir ;; esac
                shift
                ;;
            -h | -help | --help) return 0 ;;
            -*=*) shift ;;
            -*)
                __gr_f=${__gr_a#-}
                __gr_f=${__gr_f#-}
                shift
                case $__gr_f in
                    p | covermode | coverpkg | asmflags | buildmode | compiler | gccgoflags | gcflags | installsuffix | ldflags | mod | modfile | overlay | pkgdir | tags | toolexec | exec | pgo)
                        [ $# -gt 0 ] && shift
                        ;;
                esac
                ;;
            *) break ;;
        esac
    done
    [ $# -ge 2 ] || return 0
    __gr_pkg=$1
    shift
    [ "${1:-}" = shards ] || return 0
    shift
    [ "${TILLR_GIT_LANDING:-}" = 1 ] || return 0
    shim__go_is_tillr_gate "$__gr_dir" "$__gr_pkg" || return 0
    __gr_mod_arg= __gr_slot= __gr_end=0
    while [ $# -gt 0 ]; do
        __gr_a=$1
        shift
        if [ "$__gr_end" = 0 ]; then
            case $__gr_a in
                --) __gr_end=1; continue ;;
                -h | --help) return 0 ;;
                --cache) continue ;;
                --edge-digest | --edge-digest=*) return 0 ;;
                --slot-class)
                    __gr_slot=${1:-}
                    [ $# -gt 0 ] && shift
                    continue
                    ;;
                --slot-class=*)
                    __gr_slot=${__gr_a#*=}
                    continue
                    ;;
                -k | --shards | --durations | --record | --events | --scratch | --timeout | --shard-timeout | --prove-disabled | --progress-file | --progress-interval)
                    [ $# -gt 0 ] && shift
                    continue
                    ;;
                -k* | -*=*) continue ;;
                -*) continue ;;
            esac
        fi
        if [ -z "$__gr_mod_arg" ]; then
            __gr_mod_arg=$__gr_a
        fi
    done
    if [ -z "$__gr_mod_arg" ]; then
        SHIM_HIT=tools/tillr-gate
        SHIM_WHY="running \`go run ... shards\` in a lane worker bypasses the gate; the gate runs the affected suites once and returns any failing case to this session"
        SHIM_EDITED=
        return 1
    fi
    case $__gr_mod_arg in
        /*) __gr_td=$__gr_mod_arg ;;
        *)
            if [ -e "$__gr_dir/$__gr_mod_arg" ]; then
                __gr_td=$__gr_dir/$__gr_mod_arg
            elif [ -n "${TILLR_TARGET_DIR:-}" ] && [ -e "$TILLR_TARGET_DIR/$__gr_mod_arg" ]; then
                __gr_td=$TILLR_TARGET_DIR/$__gr_mod_arg
            elif [ -n "${TILLR_REPO_ROOT:-}" ] && [ -e "$TILLR_REPO_ROOT/$__gr_mod_arg" ]; then
                __gr_td=$TILLR_REPO_ROOT/$__gr_mod_arg
            else
                __gr_td=$__gr_dir/$__gr_mod_arg
            fi
            ;;
    esac
    __gj_mod=$(shim__go_module "$__gr_td") || return 0
    __gj_mod=$(shim_phys "$__gj_mod" 1)
    __ge_rel=$(shim__go_repo_module "$__gj_mod") || return 0
    # Leave the grant file unspent so `tillr-gate shards` itself spends it once it starts.
    if [ "$__gr_slot" != proof ]; then
        shim__go_has_grant "$__ge_rel" && return 0
    fi
    SHIM_HIT=$__ge_rel
    SHIM_WHY="ungranted \`go run ... shards $__gr_mod_arg\` in \`$__ge_rel\` bypasses the gate; the gate runs the affected suites once and returns any failing case to this session"
    SHIM_EDITED=$(shim__go_edited "$__gj_mod")
    return 1
}

# shim__go_judge args...: 0 passes the command through; 1 refuses with SHIM_WHY and SHIM_HIT.
shim__go_judge() {
    __gj_all=$*
    __gj_dir=$(pwd -P)
    while [ $# -gt 0 ]; do
        case $1 in
            -C) __gj_dir=${2:-.}; shift; [ $# -gt 0 ] && shift ;;
            -C=*) __gj_dir=${1#-C=}; shift ;;
            -*) shift ;;
            *) break ;;
        esac
        case $__gj_dir in /*) ;; *) __gj_dir=$(pwd -P)/$__gj_dir ;; esac
    done
    if [ "${1:-}" = run ]; then
        shift
        shim__go_judge_run "$__gj_dir" "$@"
        return $?
    fi
    [ "${1:-}" = test ] || return 0
    shift
    __gj_run= __gj_pkgs= __gj_pass=0 __gj_runpat= __gj_fuzz=
    while [ $# -gt 0 ]; do
        __gj_a=$1
        shift
        case $__gj_a in
            -args | --args) break ;;
            -c | --c | -list | --list | -list=* | --list=* | -h | -help | --help | -n | --n) __gj_pass=1 ;;
            -exec | --exec)
                [ "${1:-}" = true ] && __gj_pass=1
                [ $# -gt 0 ] && shift
                ;;
            -exec=true | --exec=true) __gj_pass=1 ;;
            -run | --run)
                __gj_runpat=${1:-}
                [ $# -gt 0 ] && shift
                ;;
            -run=* | --run=*)
                __gj_runpat=${__gj_a#*=}
                ;;
            -fuzz | --fuzz)
                __gj_fuzz=${1:-}
                [ $# -gt 0 ] && shift
                ;;
            -fuzz=* | --fuzz=*)
                __gj_fuzz=${__gj_a#*=}
                ;;
            -*=*) ;;
            -*)
                __gj_f=${__gj_a#-}
                __gj_f=${__gj_f#-}
                case $__gj_f in
                    C | run | exec | tags | count | timeout | p | parallel | bench | benchtime | cpu | o | vet | coverprofile | covermode | coverpkg | mod | modfile | ldflags | gcflags | asmflags | gccgoflags | skip | shuffle | blockprofile | blockprofilerate | cpuprofile | memprofile | memprofilerate | mutexprofile | mutexprofilefraction | outputdir | trace | fuzz | fuzztime | fuzzminimizetime | pkgdir | toolexec | overlay | installsuffix | test.*)
                        [ $# -gt 0 ] && shift
                        ;;
                esac
                ;;
            *) __gj_pkgs="$__gj_pkgs $(shim__q "$__gj_a")" ;;
        esac
    done
    [ "$__gj_pass" = 1 ] && return 0
    # Go takes the last -run, so only the final pattern decides whether the run is narrowed.
    if [ -n "$__gj_runpat" ] && shim__go_narrow "$__gj_runpat"; then __gj_run=1; fi
    [ "$__gj_run" = 1 ] && return 0
    # A fuzz-only run: an explicit empty -run ('^$') selects no unit tests, and -fuzz names the target.
    [ "$__gj_runpat" = '^$' ] && [ -n "$__gj_fuzz" ] && return 0
    __gj_mod=$(shim__go_module "$__gj_dir") || return 0
    __gj_mod=$(shim_phys "$__gj_mod" 1)
    __ge_rel=$(shim__go_repo_module "$__gj_mod") || return 0
    [ -n "$__gj_pkgs" ] || __gj_pkgs=" ."
    __gj_total=0 __gj_whole=0
    eval "set -- $__gj_pkgs"
    for __gj_p in "$@"; do
        case $__gj_p in
            *...*)
                if __gj_pd=$(shim__go_pattern_dir "$__gj_mod" "$__gj_dir" "$__gj_p"); then
                    __gj_mod_phys=$(shim_phys "$__gj_mod" 1)
                    if [ "$__gj_pd" = "$__gj_mod_phys" ]; then
                        __gj_whole=1
                    else
                        __gj_count=$(shim__go_count_tree "$__gj_pd")
                        [ "$__gj_count" -gt "$__gj_total" ] && __gj_total=$__gj_count
                    fi
                else
                    # Unknown non-local package patterns stay conservative: they may cover the module.
                    __gj_whole=1
                fi
                ;;
            . | ./* | ../* | /*)
                case $__gj_p in /*) __gj_pd=$__gj_p ;; *) __gj_pd=$__gj_dir/$__gj_p ;; esac
                [ -d "$__gj_pd" ] || continue
                __gj_count=$(shim__go_count "$__gj_pd")
                [ "$__gj_count" -gt "$__gj_total" ] && __gj_total=$__gj_count
                ;;
        esac
    done
    # [lanes] whole_suite_modules (pinned by tillr-run) exempts a small module by exact path.
    for __gj_m in ${TILLR_GO_WHOLE_SUITE_MODULES:-}; do
        [ "$__gj_m" = "$__ge_rel" ] && return 0
    done
    if [ "$__gj_whole" != 1 ] && [ "$__gj_total" -le "${TILLR_GO_WHOLE_SUITE_CEILING:-25}" ]; then
        return 0
    fi
    shim__go_grant "$__ge_rel" && return 0
    SHIM_HIT=$__ge_rel
    if [ "$__gj_whole" = 1 ]; then
        SHIM_WHY="unsharded \`go test ${__gj_all#test }\` in \`$__ge_rel\` was refused by lane policy, not by a test verdict; the gate runs the affected suites once and returns any failing case to this session"
    else
        SHIM_WHY="an unnarrowed \`go test\` of $__gj_total tests in \`$__ge_rel\` was refused by lane policy, not by a test verdict; the gate runs the affected suites once and returns any failing case to this session"
    fi
    SHIM_EDITED=$(shim__go_edited "$__gj_mod")
    return 1
}

shim_main_go() {
    shim__go_judge "$@" && shim_forward go "$@"
    __gw_remedy="run \`cd $SHIM_HIT && go test -exec true ./...\` to compile-check the module"
    if [ -n "$SHIM_EDITED" ]; then
        __gw_remedy="$__gw_remedy, and the tests you edited:
$SHIM_EDITED"
    else
        __gw_remedy="$__gw_remedy, and \`cd $SHIM_HIT && go test ./<pkg> -run '^TestName\$'\` for a named test."
    fi
    __gw_repro=$(shim__go_reproduce)
    if [ -n "$__gw_repro" ]; then
        __gw_remedy="$__gw_remedy
  Or reproduce the failure already recorded in \$TILLR_EVIDENCE_FILE:
$__gw_repro"
    else
        __gw_remedy="$__gw_remedy
  No reproduce command is staged in \$TILLR_EVIDENCE_FILE."
    fi
    __gw_remedy="$__gw_remedy
  If this command came from a declared gate check, this is a declared-gate/lane-shim mismatch: the gate runs without worker shims; do not report this policy refusal in CHECKS as a trunk failure. Run a narrow command in the lane, or use \`land\` / \`offer-check\` to run the declared gate."
    if shim__go_gate_present; then
        __gw_remedy="$__gw_remedy
  For an explicitly granted whole-suite run, the loop stages the grant and you then run \`go run -C tools/tillr-gate . shards $SHIM_HIT -k 6\` from the worktree root."
    else
        __gw_remedy="$__gw_remedy
  This repository has no \`tools/tillr-gate\`, so no whole-suite grant can be staged. To opt this module into whole-suite runs, set \`[lanes] whole_suite_modules = [\"$SHIM_HIT\"]\` in this repository's .tillr.toml; otherwise run the targeted packages (\`go test ./<pkg>\`) and let \`land\` or \`offer-check\` run this repository's gate."
    fi
    # No shim_guard: TILLR_SHIM_BYPASS_GO_WHOLE_SUITE is never honored (OQ-ER2).
    shim_refuse go whole-suite "$SHIM_WHY" "$__gw_remedy" "$SHIM_HIT" "$@"
}
