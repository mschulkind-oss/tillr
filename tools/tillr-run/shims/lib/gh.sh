# gh.sh — GitHub CLI write-verb refusal without bypass. POSIX sh. Sourced after shim-lib.sh.

shim__gh_top_cmd() {
    __gh_expect=0
    __gh_idx=0
    for __gh_a in "$@"; do
        __gh_idx=$((__gh_idx + 1))
        if [ "$__gh_expect" = 1 ]; then
            __gh_expect=0
            continue
        fi
        case $__gh_a in
            --) return 1 ;;
            -h | --help | --version) printf '%s\n' "$__gh_a"; return 0 ;;
            -R | --repo | --hostname) __gh_expect=1 ;;
            -*) ;;
            *) printf '%s\n' "$__gh_a"; return 0 ;;
        esac
    done
    return 1
}

shim__gh_sub_cmd() {
    __ghs_target=$1
    shift
    __ghs_seen=0
    __ghs_expect=0
    for __ghs_a in "$@"; do
        if [ "$__ghs_expect" = 1 ]; then
            __ghs_expect=0
            continue
        fi
        if [ "$__ghs_seen" = 0 ]; then
            case $__ghs_a in
                -R | --repo | --hostname) __ghs_expect=1; continue ;;
                -*) continue ;;
            esac
            if [ "$__ghs_a" = "$__ghs_target" ]; then
                __ghs_seen=1
            fi
            continue
        fi
        case $__ghs_a in
            --) return 1 ;;
            -h | --help) printf '%s\n' "$__ghs_a"; return 0 ;;
            -R | --repo | --hostname) __ghs_expect=1 ;;
            -*) ;;
            *) printf '%s\n' "$__ghs_a"; return 0 ;;
        esac
    done
    return 1
}

shim__gh_api_mutates() {
    __gha_method=
    __gha_has_body=0
    __gha_expect=
    for __gha_a in "$@"; do
        if [ -n "$__gha_expect" ]; then
            case $__gha_expect in
                method) __gha_method=$__gha_a ;;
            esac
            __gha_expect=
            continue
        fi
        case $__gha_a in
            -h | --help) return 1 ;;
            -X | --method) __gha_expect=method ;;
            -X*) __gha_method=${__gha_a#-X} ;;
            --method=*) __gha_method=${__gha_a#--method=} ;;
            -f | -F | --field | --field=* | --raw-field | --raw-field=* | --input | --input=*)
                __gha_has_body=1
                ;;
            -f* | -F*)
                __gha_has_body=1
                ;;
        esac
    done
    if [ -n "$__gha_method" ]; then
        __gha_upper=$(printf '%s' "$__gha_method" | tr 'a-z' 'A-Z')
        case $__gha_upper in
            GET | HEAD) return 1 ;;
            *) return 0 ;;
        esac
    fi
    [ "$__gha_has_body" = 1 ]
}

shim_main_gh() {
    __gh_cmd=$(shim__gh_top_cmd "$@") || shim_forward gh "$@"
    case $__gh_cmd in
        -h | --help | --version)
            shim_forward gh "$@"
            ;;
        pr)
            __gh_sub=$(shim__gh_sub_cmd pr "$@") || shim_forward gh "$@"
            case $__gh_sub in
                -h | --help | list | status | view | diff | checks)
                    shim_forward gh "$@"
                    ;;
                *)
                    shim_refuse gh gh-write "gh pr $__gh_sub is a write verb and is forbidden in lane runs" \
                        "use read-only gh pr view/list/status/checks/diff instead." "pr $__gh_sub" "$@"
                    ;;
            esac
            ;;
        issue)
            __gh_sub=$(shim__gh_sub_cmd issue "$@") || shim_forward gh "$@"
            case $__gh_sub in
                -h | --help | list | status | view)
                    shim_forward gh "$@"
                    ;;
                *)
                    shim_refuse gh gh-write "gh issue $__gh_sub is a write verb and is forbidden in lane runs" \
                        "use read-only gh issue view/list/status instead." "issue $__gh_sub" "$@"
                    ;;
            esac
            ;;
        release)
            __gh_sub=$(shim__gh_sub_cmd release "$@") || shim_forward gh "$@"
            case $__gh_sub in
                -h | --help | list | view)
                    shim_forward gh "$@"
                    ;;
                *)
                    shim_refuse gh gh-write "gh release $__gh_sub is a write verb and is forbidden in lane runs" \
                        "use read-only gh release view/list instead." "release $__gh_sub" "$@"
                    ;;
            esac
            ;;
        repo)
            __gh_sub=$(shim__gh_sub_cmd repo "$@") || shim_forward gh "$@"
            case $__gh_sub in
                -h | --help | list | view)
                    shim_forward gh "$@"
                    ;;
                *)
                    shim_refuse gh gh-write "gh repo $__gh_sub is a write verb and is forbidden in lane runs" \
                        "use read-only gh repo view/list instead." "repo $__gh_sub" "$@"
                    ;;
            esac
            ;;
        api)
            if shim__gh_api_mutates "$@"; then
                shim_refuse gh gh-write "mutating gh api calls are forbidden in lane runs" \
                    "use read-only GET/HEAD gh api queries instead." "api" "$@"
            fi
            shim_forward gh "$@"
            ;;
        *)
            shim_forward gh "$@"
            ;;
    esac
}
