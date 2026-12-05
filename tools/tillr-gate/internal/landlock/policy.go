// Package landlock builds and applies Linux Landlock filesystem and TCP port
// policies for `go test -exec` invocations in tillr-gate.
package landlock

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

const (
	// ExecFace is the tillr-gate subcommand used as a `go test -exec` wrapper.
	ExecFace = "landlock-exec"
	// PolicyEnv is the environment variable pointing to the serialized Policy JSON.
	PolicyEnv = "TILLR_LANDLOCK_POLICY"
)

// Policy defines the filesystem and TCP port allowlist enforced by landlock-exec.
type Policy struct {
	ReadWrite        []string `json:"read_write"`
	ReadOnly         []string `json:"read_only"`
	AllowLoopbackTCP bool     `json:"allow_loopback_tcp"`
	EphemeralPortMin uint16   `json:"ephemeral_port_min,omitempty"`
	EphemeralPortMax uint16   `json:"ephemeral_port_max,omitempty"`
}

// PolicyOptions describes the inputs needed to construct a Policy for one test invocation.
type PolicyOptions struct {
	RepoRoot         string
	PackageDirs      []string
	ModuleRoots      []string
	ReadPaths        []string
	BuildDirs        []string
	BuildFiles       []string
	ScratchDir       string
	BinCacheDir      string
	GoCacheDir       string
	GoRoot           string
	GoModCache       string
	PathEnv          string
	ExePath          string
	AllowLoopbackTCP bool
}

// BuildPolicy constructs a deduplicated Policy from the given PolicyOptions.
func BuildPolicy(opts PolicyOptions) Policy {
	var rw []string
	rwSeen := make(map[string]bool)
	addRW := func(p string) {
		p = cleanAbs(p)
		if p == "" || rwSeen[p] {
			return
		}
		rwSeen[p] = true
		rw = append(rw, p)
	}

	var ro []string
	roSeen := make(map[string]bool)
	addRO := func(p string) {
		p = cleanAbs(p)
		if p == "" || rwSeen[p] || roSeen[p] {
			return
		}
		roSeen[p] = true
		ro = append(ro, p)
	}

	addRW(opts.ScratchDir)
	if opts.BinCacheDir != "" {
		addRW(opts.BinCacheDir)
	}
	if opts.GoCacheDir != "" && opts.GoCacheDir != "off" {
		addRW(opts.GoCacheDir)
	}

	for _, sys := range []string{
		"/nix/store",
		"/usr",
		"/bin",
		"/sbin",
		"/lib",
		"/lib64",
		"/etc",
		"/proc",
		"/run/current-system",
		"/run/yolo/packages",
		"/mise",
	} {
		addRO(sys)
	}

	addRO(opts.GoRoot)
	addRO(opts.GoModCache)

	repoAbs := cleanAbs(opts.RepoRoot)
	for _, entry := range filepath.SplitList(opts.PathEnv) {
		if entry == "" {
			continue
		}
		abs := cleanAbs(entry)
		if abs == "" {
			continue
		}
		if repoAbs != "" && isSubpath(abs, repoAbs) {
			continue
		}
		addRO(abs)
		if real, err := filepath.EvalSymlinks(abs); err == nil {
			realAbs := cleanAbs(real)
			if repoAbs == "" || !isSubpath(realAbs, repoAbs) {
				addRO(realAbs)
			}
		}
	}

	if opts.ExePath != "" {
		addRO(cleanAbs(opts.ExePath))
	}

	for _, dir := range opts.PackageDirs {
		addRO(resolveRepoPath(repoAbs, dir))
	}
	for _, mod := range opts.ModuleRoots {
		modAbs := resolveRepoPath(repoAbs, mod)
		if modAbs == "" {
			continue
		}
		addRO(filepath.Join(modAbs, "go.mod"))
		addRO(filepath.Join(modAbs, "go.sum"))
	}
	for _, rp := range opts.ReadPaths {
		addRO(resolveRepoPath(repoAbs, rp))
	}
	for _, bd := range opts.BuildDirs {
		addRO(resolveRepoPath(repoAbs, bd))
	}
	for _, bf := range opts.BuildFiles {
		addRO(resolveRepoPath(repoAbs, bf))
	}

	return Policy{
		ReadWrite:        rw,
		ReadOnly:         ro,
		AllowLoopbackTCP: opts.AllowLoopbackTCP,
	}
}

// WritePolicy writes p as JSON to path.
func WritePolicy(path string, p Policy) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// ReadPolicy reads a JSON Policy from path.
func ReadPolicy(path string) (Policy, error) {
	var p Policy
	data, err := os.ReadFile(path)
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return p, err
	}
	return p, nil
}

// QuotedExecCommand formats `<exePath> landlock-exec` for `go test -exec`.
func QuotedExecCommand(exePath string) string {
	if strings.ContainsAny(exePath, " \t\n\"'\\") {
		escaped := strings.ReplaceAll(exePath, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `"`, `\"`)
		return `"` + escaped + `" ` + ExecFace
	}
	return exePath + " " + ExecFace
}

func cleanAbs(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	return abs
}

func resolveRepoPath(repoAbs, p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	if repoAbs == "" {
		return cleanAbs(p)
	}
	return filepath.Join(repoAbs, filepath.FromSlash(p))
}

func isSubpath(child, parent string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
