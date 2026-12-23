package run

import (
	"strconv"
	"strings"
)

// withGitConfigEntry appends one key/value to the child's Git configuration through the
// GIT_CONFIG_COUNT / GIT_CONFIG_KEY_<n> / GIT_CONFIG_VALUE_<n> environment protocol (git
// 2.31+). Git reads these as command-scope configuration, so every Git process the worker
// starts, direct or as a subprocess, inherits it without any repository or worktree config
// being written. Entries the caller already supplied are kept in order: the new entry takes
// the next free index, and a later entry overrides an earlier one for the same key.
func withGitConfigEntry(env []string, key, value string) ([]string, error) {
	count := 0
	if raw := lookupEnvValue(env, "GIT_CONFIG_COUNT"); raw != "" {
		// Git parses the count with leading C-space skipped (" 1" is valid); trailing
		// bytes are an error in Git too, so only the leading run is trimmed here.
		n, err := strconv.Atoi(strings.TrimLeft(raw, " \t\n\v\f\r"))
		if err != nil || n < 0 {
			return nil, Usagef("GIT_CONFIG_COUNT=%q is not a count of Git configuration entries", raw)
		}
		count = n
	}
	env = withoutEnv(env, "GIT_CONFIG_COUNT")
	idx := strconv.Itoa(count)
	env = append(env,
		"GIT_CONFIG_KEY_"+idx+"="+key,
		"GIT_CONFIG_VALUE_"+idx+"="+value,
		"GIT_CONFIG_COUNT="+strconv.Itoa(count+1),
	)
	return env, nil
}
