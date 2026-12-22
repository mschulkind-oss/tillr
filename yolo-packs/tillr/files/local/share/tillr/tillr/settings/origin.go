package settings

import (
	"fmt"
	"strings"
	"time"
)

// Default and minimum [[origin.watch]] poll interval (D-HRS3).
const (
	DefaultOriginWatchInterval = 5 * time.Minute
	MinOriginWatchInterval     = 30 * time.Second
)

// Origin configures outbound origin watchers ([[origin.watch]] in .tillr.toml and
// .tillr/local.toml, D-HRS3). Empty means inert: no watcher starts.
type Origin struct {
	Watchers []OriginWatch
}

// OriginWatch configures one tillr-bridge origin-watch child. Each field maps onto
// the command's flags; Interval is zero for adapter mode.
type OriginWatch struct {
	Name     string
	Mode     string
	Owner    string
	Repo     string
	Branch   string
	Interval time.Duration
	Adapter  []string
}

// parseOrigin reads the [origin] table. Only the watch array of tables is known.
func parseOrigin(path string, values map[string]any) (Origin, error) {
	var cfg Origin
	for _, key := range keys(values) {
		if key != "watch" {
			return Origin{}, fmt.Errorf("%s: origin.%s: expected a known origin key (watch)", path, key)
		}
		rawWatchers, ok := values[key].([]any)
		if !ok {
			return Origin{}, fmt.Errorf("%s: origin.watch: expected an array of tables ([[origin.watch]])", path)
		}
		cfg.Watchers = make([]OriginWatch, 0, len(rawWatchers))
		for i, raw := range rawWatchers {
			entry, ok := raw.(map[string]any)
			if !ok {
				return Origin{}, fmt.Errorf("%s: origin.watch[%d]: expected a table", path, i)
			}
			watch, err := parseOriginWatch(path, i, entry)
			if err != nil {
				return Origin{}, err
			}
			for _, prior := range cfg.Watchers {
				if prior.Name == watch.Name {
					return Origin{}, fmt.Errorf("%s: origin.watch[%d].name: duplicate watcher name %q", path, i, watch.Name)
				}
			}
			cfg.Watchers = append(cfg.Watchers, watch)
		}
	}
	return cfg, nil
}

// validateOriginWatchers refuses a watcher name declared in more than one settings
// file. The tracked entries come first, then the local overlay's entries.
func validateOriginWatchers(trackedPath, localPath string, tracked, local []OriginWatch) error {
	for _, b := range local {
		for _, t := range tracked {
			if t.Name == b.Name {
				return fmt.Errorf("%s: origin.watch %q is also declared in %s; a watcher name must be unique across both files", localPath, b.Name, trackedPath)
			}
		}
	}
	return nil
}

func parseOriginWatch(path string, idx int, values map[string]any) (OriginWatch, error) {
	prefix := fmt.Sprintf("origin.watch[%d]", idx)
	if name, ok := values["name"].(string); ok && name != "" {
		prefix = fmt.Sprintf("origin.watch %q", name)
	}
	refuse := func(key, expected string) error {
		return fmt.Errorf("%s: %s.%s: expected %s", path, prefix, key, expected)
	}
	watch := OriginWatch{}
	// Presence, not value, decides the mode-specific rules: an empty string is still
	// a key that the mode forbids.
	present := make(map[string]bool, len(values))
	for _, key := range keys(values) {
		present[key] = true
		val := values[key]
		switch key {
		case "name":
			str, ok := val.(string)
			if !ok || !validTicketBridgeName(str) {
				return OriginWatch{}, refuse(key, "a nonempty lowercase ASCII [a-z0-9-]+ watcher name")
			}
			watch.Name = str
		case "mode":
			str, ok := val.(string)
			if !ok || (str != "gh-poll" && str != "adapter") {
				return OriginWatch{}, refuse(key, `"gh-poll" or "adapter"`)
			}
			watch.Mode = str
		case "owner", "repo", "branch":
			str, ok := val.(string)
			if !ok || strings.TrimSpace(str) == "" || strings.ContainsAny(str, " \t\r\n\x00") {
				return OriginWatch{}, refuse(key, "a nonempty string without whitespace")
			}
			switch key {
			case "owner":
				watch.Owner = str
			case "repo":
				watch.Repo = str
			case "branch":
				watch.Branch = str
			}
		case "interval":
			str, ok := val.(string)
			if !ok {
				return OriginWatch{}, refuse(key, `a duration string of at least 30s, such as "5m"`)
			}
			d, err := time.ParseDuration(str)
			if err != nil || d < MinOriginWatchInterval {
				return OriginWatch{}, refuse(key, `a duration string of at least 30s, such as "5m"`)
			}
			watch.Interval = d
		case "adapter":
			argv, err := parseCIArgv(path, prefix+"."+key, val, false)
			if err != nil {
				return OriginWatch{}, err
			}
			if !validTicketBridgeAdapterProg(argv[0]) {
				return OriginWatch{}, refuse(key, "a command name on PATH or a non-escaping repository-relative adapter path at index 0")
			}
			watch.Adapter = argv
		default:
			return OriginWatch{}, refuse(key, "a known origin.watch key (name, mode, owner, repo, branch, interval or adapter)")
		}
	}
	if watch.Name == "" {
		return OriginWatch{}, refuse("name", "a nonempty lowercase ASCII [a-z0-9-]+ watcher name")
	}
	switch watch.Mode {
	case "":
		return OriginWatch{}, refuse("mode", `"gh-poll" or "adapter"`)
	case "gh-poll":
		if !present["owner"] || watch.Owner == "" {
			return OriginWatch{}, refuse("owner", "a nonempty owner in gh-poll mode")
		}
		if !present["repo"] || watch.Repo == "" {
			return OriginWatch{}, refuse("repo", "a nonempty repository in gh-poll mode")
		}
		if present["adapter"] {
			return OriginWatch{}, refuse("adapter", "unset in gh-poll mode")
		}
		if !present["interval"] {
			watch.Interval = DefaultOriginWatchInterval
		}
	case "adapter":
		if !present["adapter"] || len(watch.Adapter) == 0 {
			return OriginWatch{}, refuse("adapter", "a nonempty argv array in adapter mode")
		}
		if present["owner"] {
			return OriginWatch{}, refuse("owner", "unset in adapter mode")
		}
		if present["repo"] {
			return OriginWatch{}, refuse("repo", "unset in adapter mode")
		}
		if present["interval"] {
			return OriginWatch{}, refuse("interval", "unset in adapter mode")
		}
	}
	return watch, nil
}
