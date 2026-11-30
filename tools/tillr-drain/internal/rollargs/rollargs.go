package rollargs

import (
	"encoding/json"
	"path/filepath"
	"strings"
)

// Env names the environment variable that carries the selected arguments, as a JSON array
// of strings, to the roll command. tillr-roll reads the same name.
const Env = "TILLR_ROLL_LOOP_ARGS"

// forwarded maps each flag the check must repeat to whether its value is a path that is
// relative to the running loop's working directory.
var forwarded = map[string]bool{
	"policy":         true,
	"profile":        false,
	"profiles":       false,
	"lanes":          false,
	"max-agents":     false,
	"lane-root":      true,
	"worktree-count": false,
}

// Select returns the forwarded flags of a loop's command line (argv[0] is the program), in
// `--name=value` form, with path values made absolute against cwd.
func Select(argv []string, cwd string) []string {
	var out []string
	args := argv
	if len(args) > 0 {
		args = args[1:]
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		name := strings.TrimLeft(arg, "-")
		value, hasValue := "", false
		if k, v, ok := strings.Cut(name, "="); ok {
			name, value, hasValue = k, v, true
		}
		isPath, ok := forwarded[name]
		if !ok {
			continue
		}
		if !hasValue {
			if i+1 >= len(args) {
				break
			}
			i++
			value = args[i]
		}
		if isPath && value != "" && !filepath.IsAbs(value) && cwd != "" {
			value = filepath.Join(cwd, value)
		}
		out = append(out, "--"+name+"="+value)
	}
	return out
}

// Encode is the value of Env for args, or "" when there are none.
func Encode(args []string) string {
	if len(args) == 0 {
		return ""
	}
	b, err := json.Marshal(args)
	if err != nil {
		return ""
	}
	return string(b)
}
