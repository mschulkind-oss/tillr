// Package subprocenv builds the environment of child processes explicitly.
//
// A SubprocessEnvSpec declares which variables a subprocess inherits, which it
// strips, and which it overrides. The zero value is fail-closed: it never reads
// the ambient process environment unless the caller opts in with BaseHost or a
// host-based constructor. See docs/design/subprocess-env-spec.md (D-SE1, D-SE2).
package subprocenv

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr/goflags"
)

// BaseMode selects where a spec starts from.
type BaseMode string

const (
	// BaseHermetic starts from an empty environment and copies only InheritKeys
	// looked up from Base (when non-nil) or os.Environ() (when Base is nil).
	BaseHermetic BaseMode = "hermetic"

	// BaseHost starts from a copy of Base (when non-nil) or os.Environ() (when
	// Base is nil), then applies stripping, PATH edits, and overrides.
	BaseHost BaseMode = "host"
)

// SensitiveGitKeys are ambient Git repository and index overrides.
var SensitiveGitKeys = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
	"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR",
}

// SensitiveShimKeys are lane-shim and shell-startup hooks.
var SensitiveShimKeys = []string{
	"BASH_ENV", "ENV", "TILLR_SEAT_BASH_ENV", "TILLR_PREV_SEAT_BASH_ENV",
	"TILLR_PREV_BASH_ENV", "TILLR_BASH_SHIM", "TILLR_SHIM_BIN", "TILLR_SHIM_DIR",
	"TILLR_SHIM_CONFIG", "TILLR_SHIM_LOG",
}

// SensitiveWorkerKeys are worker-run identity and trace handles.
var SensitiveWorkerKeys = []string{
	"TILLR_RUN_ID", "TILLR_RUN_EXEC_ID", "TILLR_LANE_EXEC_ID", "TILLR_ITEM_ID",
	"TILLR_LANE_ID", "TILLR_LOOP_STORE", "TILLR_NODE_ID", "TILLR_SQLITE_TRACE",
	"BOARD_DRAIN_RUN", "BOARD_DRAIN_SESSION", "BOARD_DRAIN_BRIEF",
}

// SensitivePrefixes are key prefixes stripped when ScrubSensitive is set.
var SensitivePrefixes = []string{"TILLR_SHIM_", "BOARD_DRAIN_"}

// SensitiveKeys is the union of the three exact-key classes.
var SensitiveKeys = func() []string {
	all := make([]string, 0, len(SensitiveGitKeys)+len(SensitiveShimKeys)+len(SensitiveWorkerKeys))
	all = append(all, SensitiveGitKeys...)
	all = append(all, SensitiveShimKeys...)
	return append(all, SensitiveWorkerKeys...)
}()

// SubprocessEnvSpec is a typed description of a child environment.
type SubprocessEnvSpec struct {
	Mode           BaseMode
	Base           []string
	InheritKeys    []string
	StripKeys      []string
	StripPrefixes  []string
	ScrubSensitive bool
	KeepKeys       []string
	StripShimPATH  bool
	PathPrepend    []string
	PathAppend     []string
	Set            map[string]string
	MergeRaw       []string
	GitConfig      [][2]string
	EnsureTrimpath bool
}

// Build returns the deduplicated KEY=VALUE environment. It never mutates the
// receiver and reads os.Environ only when the spec selects a host base.
func (s SubprocessEnvSpec) Build() []string {
	mode := s.Mode
	if mode == "" {
		if s.Base != nil {
			mode = BaseHost
		} else {
			mode = BaseHermetic
		}
	}
	var snapshot []string
	switch {
	case s.Base != nil:
		snapshot = s.Base
	case mode == BaseHost || len(s.InheritKeys) > 0:
		snapshot = os.Environ()
	}
	src := newEnvMap(snapshot)

	env := newEnvMap(nil)
	if mode == BaseHost {
		env = src.clone()
	} else {
		for _, k := range s.InheritKeys {
			if v, ok := src.get(k); ok {
				env.set(k, v)
			}
		}
	}

	for _, k := range s.StripKeys {
		if k != "" {
			env.del(k)
		}
	}
	keep := make(map[string]bool, len(s.KeepKeys))
	for _, k := range s.KeepKeys {
		keep[k] = true
	}
	for _, k := range env.keys() {
		if keep[k] {
			continue
		}
		for _, p := range s.StripPrefixes {
			if p != "" && strings.HasPrefix(k, p) {
				env.del(k)
				break
			}
		}
	}
	if s.ScrubSensitive {
		for _, k := range env.keys() {
			if keep[k] {
				continue
			}
			if contains(SensitiveKeys, k) || hasAnyPrefix(k, SensitivePrefixes) {
				env.del(k)
			}
		}
	}

	for _, kv := range s.MergeRaw {
		if k, v, ok := splitKV(kv); ok {
			env.set(k, v)
		}
	}

	keys := make([]string, 0, len(s.Set))
	for k := range s.Set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		env.set(k, s.Set[k])
	}

	if s.StripShimPATH || len(s.PathPrepend) > 0 || len(s.PathAppend) > 0 {
		applyPath(s, src, env)
	}

	if len(s.GitConfig) > 0 {
		start := 0
		if raw, ok := env.get("GIT_CONFIG_COUNT"); ok {
			if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
				start = n
			}
		}
		for i, kv := range s.GitConfig {
			env.set("GIT_CONFIG_KEY_"+strconv.Itoa(start+i), kv[0])
			env.set("GIT_CONFIG_VALUE_"+strconv.Itoa(start+i), kv[1])
		}
		env.set("GIT_CONFIG_COUNT", strconv.Itoa(start+len(s.GitConfig)))
	}

	out := env.list()
	if s.EnsureTrimpath {
		out = goflags.EnsureTrimpathSlice(out)
	}
	return out
}

// Apply assigns cmd.Env = s.Build(). Apply(nil) is a no-op.
func (s SubprocessEnvSpec) Apply(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.Env = s.Build()
}

// WithSet returns a copy with key overridden to value.
func (s SubprocessEnvSpec) WithSet(key, value string) SubprocessEnvSpec {
	set := make(map[string]string, len(s.Set)+1)
	for k, v := range s.Set {
		set[k] = v
	}
	set[key] = value
	s.Set = set
	return s
}

// WithStrip returns a copy that also strips the given exact keys.
func (s SubprocessEnvSpec) WithStrip(keys ...string) SubprocessEnvSpec {
	s.StripKeys = append(append([]string(nil), s.StripKeys...), keys...)
	return s
}

// WithMergeRaw returns a copy with KEY=VALUE pairs merged in order.
func (s SubprocessEnvSpec) WithMergeRaw(pairs ...string) SubprocessEnvSpec {
	s.MergeRaw = append(append([]string(nil), s.MergeRaw...), pairs...)
	return s
}

// WithPathPrepend returns a copy with directories prepended to PATH.
func (s SubprocessEnvSpec) WithPathPrepend(dirs ...string) SubprocessEnvSpec {
	s.PathPrepend = append(append([]string(nil), s.PathPrepend...), dirs...)
	return s
}

// WithGitCeiling sets GIT_CEILING_DIRECTORIES when dir is non-empty.
func (s SubprocessEnvSpec) WithGitCeiling(dir string) SubprocessEnvSpec {
	if dir == "" {
		return s
	}
	return s.WithSet("GIT_CEILING_DIRECTORIES", dir)
}

// Hermetic starts empty and inherits only the named keys.
func Hermetic(inheritKeys ...string) SubprocessEnvSpec {
	return SubprocessEnvSpec{Mode: BaseHermetic, InheritKeys: append([]string(nil), inheritKeys...)}
}

// FromHost starts from the full ambient environment.
func FromHost() SubprocessEnvSpec {
	return SubprocessEnvSpec{Mode: BaseHost}
}

// FromBase starts from base; a nil base reads os.Environ.
func FromBase(base []string) SubprocessEnvSpec {
	return SubprocessEnvSpec{Mode: BaseHost, Base: base}
}

// Git is FromBase stripping Git repository overrides and setting a ceiling.
func Git(base []string, ceilingDir string) SubprocessEnvSpec {
	return FromBase(base).WithStrip(SensitiveGitKeys...).WithGitCeiling(ceilingDir)
}

// Tool is FromBase stripping lane-shim hooks and shim PATH entries.
func Tool(base []string) SubprocessEnvSpec {
	s := FromBase(base).WithStrip(SensitiveShimKeys...).WithStrip("TILLR_SQLITE_TRACE")
	s.StripPrefixes = []string{"TILLR_SHIM_"}
	s.StripShimPATH = true
	return s
}

// WorkerIsolated is Tool additionally stripping worker identity and trace handles.
func WorkerIsolated(base []string) SubprocessEnvSpec {
	s := Tool(base).WithStrip(SensitiveWorkerKeys...)
	s.StripPrefixes = append(s.StripPrefixes, "BOARD_DRAIN_")
	return s
}

func applyPath(s SubprocessEnvSpec, src, env *envMap) {
	existed := false
	var entries []string
	if raw, ok := env.get("PATH"); ok {
		existed = true
		shimBin, _ := src.get("TILLR_SHIM_BIN")
		for _, dir := range filepath.SplitList(raw) {
			if dir == "" {
				continue
			}
			if s.StripShimPATH && (isShimBinDir(dir, shimBin) || isShimPathEntry(dir)) {
				continue
			}
			entries = append(entries, dir)
		}
	}
	var out []string
	seen := map[string]bool{}
	add := func(dir string) {
		if dir == "" || seen[dir] {
			return
		}
		seen[dir] = true
		out = append(out, dir)
	}
	for _, d := range s.PathPrepend {
		add(d)
	}
	for _, d := range entries {
		add(d)
	}
	for _, d := range s.PathAppend {
		add(d)
	}
	if !existed && len(out) == 0 {
		return
	}
	env.set("PATH", strings.Join(out, string(os.PathListSeparator)))
}

// isShimBinDir reports whether dir names the snapshot's TILLR_SHIM_BIN directory.
func isShimBinDir(dir, shimBin string) bool {
	return shimBin != "" && filepath.Clean(dir) == filepath.Clean(shimBin)
}

// isShimPathEntry reports whether a PATH entry is a lane-shim or triage-guard
// directory: its final two components are shims/bin or its final component is
// triage-bin. Matching is per path component, so /opt/shims/binary is not a
// shim directory.
func isShimPathEntry(dir string) bool {
	clean := filepath.ToSlash(filepath.Clean(dir))
	p := "/" + strings.TrimPrefix(clean, "/") + "/"
	return strings.Contains(p, "/shims/bin/") || strings.Contains(p, "/triage-bin/")
}

// envMap is an ordered, last-write-wins KEY=VALUE table.
type envMap struct {
	order []string
	vals  map[string]string
}

func newEnvMap(entries []string) *envMap {
	m := &envMap{vals: map[string]string{}}
	for _, kv := range entries {
		if k, v, ok := splitKV(kv); ok {
			m.set(k, v)
		}
	}
	return m
}

func (m *envMap) clone() *envMap {
	c := &envMap{order: append([]string(nil), m.order...), vals: make(map[string]string, len(m.vals))}
	for k, v := range m.vals {
		c.vals[k] = v
	}
	return c
}

func (m *envMap) set(k, v string) {
	if _, ok := m.vals[k]; !ok {
		m.order = append(m.order, k)
	}
	m.vals[k] = v
}

func (m *envMap) get(k string) (string, bool) {
	v, ok := m.vals[k]
	return v, ok
}

func (m *envMap) del(k string) {
	if _, ok := m.vals[k]; !ok {
		return
	}
	delete(m.vals, k)
	for i, o := range m.order {
		if o == k {
			m.order = append(m.order[:i], m.order[i+1:]...)
			break
		}
	}
}

func (m *envMap) keys() []string { return append([]string(nil), m.order...) }

func (m *envMap) list() []string {
	out := make([]string, 0, len(m.order))
	for _, k := range m.order {
		out = append(out, k+"="+m.vals[k])
	}
	return out
}

// splitKV parses KEY=VALUE, ignoring entries without "=" or with an empty key.
func splitKV(kv string) (string, string, bool) {
	i := strings.IndexByte(kv, '=')
	if i <= 0 {
		return "", "", false
	}
	return kv[:i], kv[i+1:], true
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if p != "" && strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
