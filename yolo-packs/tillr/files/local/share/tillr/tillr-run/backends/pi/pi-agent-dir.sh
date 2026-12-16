# Sourced by run-pi after repo_root is resolved.
# Selects the Pi agent directory supplied by the environment. Tillr does not build or
# discover an agent directory from a repository layout.

PI_AGENT_DIR_BUILT=0
ext_record_line=

# The run face supplies TILLR_DEPLOYED_PI_AGENT_DIR from its caller's environment. Fall
# back to the caller's own PI_CODING_AGENT_DIR, never to $HOME/.pi/agent.
_deployed=${TILLR_DEPLOYED_PI_AGENT_DIR:-${PI_CODING_AGENT_DIR:-}}
if [ -z "$_deployed" ]; then
    refuse "agent directory not set: set PI_CODING_AGENT_DIR (or TILLR_DEPLOYED_PI_AGENT_DIR) to the installed Pi agent directory"
fi
if [ ! -d "$_deployed" ] || [ ! -r "$_deployed" ]; then
    refuse "pi agent directory $_deployed does not exist or is not readable; check PI_CODING_AGENT_DIR"
fi
PI_CODING_AGENT_DIR=$_deployed
export PI_CODING_AGENT_DIR
ext_record_line="$_deployed (environment)"

if [ -n "${TILLR_EXTENSION_SET_RECORD_FILE:-}" ]; then
    printf '%s\n' "$ext_record_line" > "$TILLR_EXTENSION_SET_RECORD_FILE"
fi
unset TILLR_EXTENSION_SET_RECORD_FILE TILLR_DEPLOYED_PI_AGENT_DIR
unset _deployed ext_record_line
