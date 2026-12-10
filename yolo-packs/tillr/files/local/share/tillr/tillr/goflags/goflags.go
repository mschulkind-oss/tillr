// Package goflags manages shared Go build/test flags (such as -trimpath) so
// multi-lane worktrees share compiled package artifacts in GOCACHE instead of
// duplicating cache entries per worktree path.
package goflags

import "strings"

// TrimpathEnv disables automatic -trimpath injection when set to "0", "false",
// "off", or "no" (case-insensitive). Default is enabled.
const TrimpathEnv = "TILLR_GATE_TRIMPATH"

// TrimpathEnabled reports whether automatic -trimpath injection is active for
// env. It returns false when TILLR_GATE_TRIMPATH is set to a falsy value
// ("0", "false", "off", "no") or when GOFLAGS already sets -trimpath=false.
func TrimpathEnabled(env map[string]string) bool {
	if isFalsy(env[TrimpathEnv]) {
		return false
	}
	if explicitTrimpathDisabled(env["GOFLAGS"]) {
		return false
	}
	return true
}

// TrimpathEnabledSlice is the []string-environment form of TrimpathEnabled.
func TrimpathEnabledSlice(env []string) bool {
	if isFalsy(lookupEnv(env, TrimpathEnv)) {
		return false
	}
	if explicitTrimpathDisabled(lookupEnv(env, "GOFLAGS")) {
		return false
	}
	return true
}

// EnsureTrimpathMap ensures GOFLAGS in env contains -trimpath unless opted out
// via TILLR_GATE_TRIMPATH or an explicit -trimpath/-trimpath=... flag already
// present in GOFLAGS.
func EnsureTrimpathMap(env map[string]string) {
	if env == nil || !TrimpathEnabled(env) {
		return
	}
	updated := AppendTrimpathValue(env["GOFLAGS"])
	if updated != env["GOFLAGS"] {
		env["GOFLAGS"] = updated
	}
}

// EnsureTrimpathSlice returns a copy of env with -trimpath ensured in GOFLAGS
// unless opted out via TILLR_GATE_TRIMPATH or an explicit -trimpath flag
// already present in GOFLAGS.
func EnsureTrimpathSlice(env []string) []string {
	out := append([]string(nil), env...)
	if !TrimpathEnabledSlice(out) {
		return out
	}
	cur := lookupEnv(out, "GOFLAGS")
	updated := AppendTrimpathValue(cur)
	if updated == cur {
		return out
	}
	return setEnv(out, "GOFLAGS", updated)
}

// AppendTrimpathValue appends -trimpath to a GOFLAGS string unless it already
// specifies -trimpath or -trimpath=....
func AppendTrimpathValue(goflags string) string {
	fields := strings.Fields(goflags)
	for _, f := range fields {
		if f == "-trimpath" || strings.HasPrefix(f, "-trimpath=") {
			return goflags
		}
	}
	fields = append(fields, "-trimpath")
	return strings.Join(fields, " ")
}

func isFalsy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "0", "false", "off", "no":
		return true
	default:
		return false
	}
}

func explicitTrimpathDisabled(goflags string) bool {
	disabled := false
	for _, f := range strings.Fields(goflags) {
		switch {
		case f == "-trimpath":
			disabled = false
		case strings.HasPrefix(f, "-trimpath="):
			val := strings.TrimPrefix(f, "-trimpath=")
			disabled = isFalsy(val)
		}
	}
	return disabled
}

func lookupEnv(env []string, key string) string {
	prefix := key + "="
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], prefix); ok {
			return v
		}
	}
	return ""
}

func setEnv(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			if !replaced {
				out = append(out, prefix+value)
				replaced = true
			}
			continue
		}
		out = append(out, entry)
	}
	if !replaced {
		out = append(out, prefix+value)
	}
	return out
}
