# Sourced by run-pi after repo_root is resolved.
# Selects a content-keyed trunk-built Pi agent directory for drain workers in a
# matt-pack repository, records the selected extension set, and unsets internal
# selection variables before launching pi.

PI_AGENT_DIR_BUILT=0
ext_record_line=

_pi_use_deployed=0
if [ "${TILLR_NON_LANDING:-}" = "1" ]; then
    _pi_use_deployed=1
elif [ "${TILLR_PI_AGENT_DIRS_DIR+set}" = set ] && [ -z "$TILLR_PI_AGENT_DIRS_DIR" ]; then
    _pi_use_deployed=1
fi

# A plain scratch directory under <repo>/.yolo/ or <repo>/.tillr/ has no .git of its
# own; git rev-parse walks up into the enclosing repo, which does not make the scratch
# directory a checkout of that repo (a real lane worktree has its own .git file, so its
# --show-toplevel is the worktree itself).
_git_toplevel=
if [ "$_pi_use_deployed" -eq 0 ]; then
    case ${target:-} in
        */.yolo/*|*/.tillr/*)
            _git_toplevel=$(git rev-parse --path-format=absolute --show-toplevel 2>/dev/null || true)
            case ${target:-} in
                "$_git_toplevel"/.yolo/*|"$_git_toplevel"/.tillr/*)
                    _pi_use_deployed=1
                    ;;
            esac
            ;;
    esac
fi

# The deployed agent directory is stated by the run face (TILLR_DEPLOYED_PI_AGENT_DIR) or
# is the caller's own PI_CODING_AGENT_DIR. It is never defaulted to $HOME/.pi/agent: unset
# is a refusal.
_deployed=${TILLR_DEPLOYED_PI_AGENT_DIR:-${PI_CODING_AGENT_DIR:-}}

# _pi_err_text FILE prints a captured stderr as one line for a refusal, or a stand-in when
# the command printed nothing.
_pi_err_text() {
    _pi_text=$(tr '\n' ' ' < "$1" 2>/dev/null | sed 's/[[:space:]]*$//' || true)
    [ -n "$_pi_text" ] || _pi_text="the command printed nothing on stderr"
    printf '%s' "$_pi_text"
}

if [ "$_pi_use_deployed" -eq 0 ] && [ -n "${repo_root:-}" ] &&
    [ -f "$repo_root/yolo-packs/matt/pack.json" ] &&
    [ -d "$repo_root/yolo-packs/matt/files/extensions" ] &&
    [ -f "$repo_root/bin/pi-forks.list" ]; then

    [ -n "${TILLR_PI_AGENT_DIRS_DIR:-}" ] ||
        refuse "agent directories root not set: TILLR_PI_AGENT_DIRS_DIR is unset, and the run face passes it; this adapter does not derive one from the durable or repository directory."
    _agent_dirs_root=$TILLR_PI_AGENT_DIRS_DIR
    [ -n "$_deployed" ] ||
        refuse "agent directory not set: neither TILLR_DEPLOYED_PI_AGENT_DIR nor PI_CODING_AGENT_DIR is set, and this adapter does not default to \$HOME/.pi/agent."
    TILLR_DEPLOYED_PI_AGENT_DIR=$_deployed
    export TILLR_DEPLOYED_PI_AGENT_DIR

    _pi_clean_path=$PATH
    if [ -n "${TILLR_SHIM_BIN:-}" ]; then
        _pi_shim_dir=${TILLR_SHIM_BIN%/}
        _pi_clean_path=
        _pi_old_ifs=$IFS
        IFS=:
        for _pi_p in $PATH; do
            case ${_pi_p%/} in
                "$_pi_shim_dir") continue ;;
            esac
            _pi_clean_path=${_pi_clean_path:+$_pi_clean_path:}$_pi_p
        done
        IFS=$_pi_old_ifs
    fi

    _pi_errfile=$(mktemp "${TMPDIR:-/tmp}/pi-agent-dir.XXXXXX") ||
        refuse "cannot create a scratch file under ${TMPDIR:-/tmp} to capture the extension builder's stderr"
    _key_rc=0
    _key=$(
        unset BASH_ENV TILLR_SEAT_BASH_ENV
        PATH=$_pi_clean_path
        export PATH
        "${TILLR_RUN_BIN:-tillr-run}" pi-build-agent-dir --key 2>"$_pi_errfile"
    ) || _key_rc=$?
    if [ "$_key_rc" -ne 0 ] || [ -z "$_key" ]; then
        _pi_detail=$(_pi_err_text "$_pi_errfile")
        rm -f "$_pi_errfile"
        refuse "pi-extensions-key-failed: \`pi-build-agent-dir --key\` exited $_key_rc without a key: $_pi_detail"
    fi
    _verified=
    if [ -r "$_agent_dirs_root/$_key/.verified" ]; then
        _verified=$(tr -d ' \r\n' < "$_agent_dirs_root/$_key/.verified")
    fi
    if [ "$_verified" = "$_key" ] && [ -d "$_agent_dirs_root/$_key/agent" ]; then
        PI_CODING_AGENT_DIR=$_agent_dirs_root/$_key/agent
        export PI_CODING_AGENT_DIR
        PI_AGENT_DIR_BUILT=1
        ext_record_line="$PI_CODING_AGENT_DIR (set $_key)"
    else
        _already_held=0
        if [ -r "$_agent_dirs_root/status.json" ] && command -v node >/dev/null 2>&1; then
            if node -e '
const fs = require("node:fs");
try {
    const data = JSON.parse(fs.readFileSync(process.argv[1], "utf8"));
    if (data && data.state === "held" && data.target_key === process.argv[2]) {
        process.exit(0);
    }
} catch {}
process.exit(1);
' "$_agent_dirs_root/status.json" "$_key"
            then
                _already_held=1
            fi
        fi
        if [ "$_already_held" -eq 1 ]; then
            rm -f "$_pi_errfile"
            refuse "pi-extensions-build-failed for $_key: an earlier build of this set failed and is recorded in $_agent_dirs_root/status.json; mover: land a fix to yolo-packs/matt or patch/<fork> on trunk, or rerun tillr-run pi-build-agent-dir"
        fi
        _build_rc=0
        _built_dir=$(
            unset BASH_ENV TILLR_SEAT_BASH_ENV
            PATH=$_pi_clean_path
            export PATH
            PI_HARNESS_BIN="${PI_HARNESS_BIN:-}" "${TILLR_RUN_BIN:-tillr-run}" pi-build-agent-dir 2>"$_pi_errfile"
        ) || _build_rc=$?
        if [ "$_build_rc" -ne 0 ] || [ -z "$_built_dir" ] || [ ! -d "$_built_dir" ]; then
            _pi_detail=$(_pi_err_text "$_pi_errfile")
            rm -f "$_pi_errfile"
            refuse "pi-extensions-build-failed for $_key (exit $_build_rc): $_pi_detail"
        fi
        PI_CODING_AGENT_DIR=$_built_dir
        export PI_CODING_AGENT_DIR
        PI_AGENT_DIR_BUILT=1
        ext_record_line="$PI_CODING_AGENT_DIR (set $_key)"
    fi
    rm -f "$_pi_errfile"
fi

if [ -z "$ext_record_line" ]; then
    [ -n "$_deployed" ] ||
        refuse "agent directory not set: neither TILLR_DEPLOYED_PI_AGENT_DIR nor PI_CODING_AGENT_DIR is set, and this adapter does not default to \$HOME/.pi/agent."
    PI_CODING_AGENT_DIR=$_deployed
    export PI_CODING_AGENT_DIR
    PI_AGENT_DIR_BUILT=0
    ext_record_line="$_deployed (deployed)"
fi

if [ -n "${TILLR_EXTENSION_SET_RECORD_FILE:-}" ]; then
    printf '%s\n' "$ext_record_line" > "$TILLR_EXTENSION_SET_RECORD_FILE"
fi
unset TILLR_PI_AGENT_DIRS_DIR TILLR_EXTENSION_SET_RECORD_FILE TILLR_DEPLOYED_PI_AGENT_DIR
unset _pi_use_deployed _git_toplevel _agent_dirs_root _key _key_rc _build_rc _verified _already_held _built_dir _deployed _pi_errfile _pi_detail _pi_text _pi_clean_path _pi_shim_dir _pi_old_ifs _pi_p ext_record_line
