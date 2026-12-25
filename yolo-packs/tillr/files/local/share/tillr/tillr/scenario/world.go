package scenario

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/fakes"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// ScenarioBundle is the declarative, backend-independent specification of a
// throwaway scenario (docs/design/tillr-scripted-fakes.md §4.1).
type ScenarioBundle struct {
	RecordVersion int               `json:"record_version"`
	Name          string            `json:"name"`
	Description   string            `json:"description,omitempty"`
	Seed          SeedSpec          `json:"seed"`
	SeatProfile   SeatProfile       `json:"seat_profile"`
	Items         []ItemSpec        `json:"items"`
	Scripts       map[string]string `json:"scripts"`
	Expect        ExpectSpec        `json:"expect"`
}

// SeedSpec describes the initial throwaway repository contents and gate checks.
type SeedSpec struct {
	Files           map[string]string  `json:"files,omitempty"`
	FastChecks      []CheckSpec        `json:"fast_checks,omitempty"`
	HeavyChecks     []CheckSpec        `json:"heavy_checks,omitempty"`
	Roadmaps        []string           `json:"roadmaps,omitempty"`
	DefaultWorkflow string             `json:"default_workflow,omitempty"`
	CandidateSize   *CandidateSizeSpec `json:"candidate_size,omitempty"`
}

// CandidateSizeSpec overrides [candidate_size] in .tillr.toml.
type CandidateSizeSpec struct {
	FileLimit      int `json:"file_limit"`
	AddedLineLimit int `json:"added_line_limit"`
}

// CheckSpec describes one fast or heavy gate check in tools/gate/checks/.
type CheckSpec struct {
	ID            string   `json:"id"`
	Label         string   `json:"label,omitempty"`
	Scope         string   `json:"scope"`
	Offer         *bool    `json:"offer,omitempty"`
	Reads         []string `json:"reads"`
	OutsideInputs []string `json:"outside_inputs,omitempty"`
	// LaneGateSelects names paths whose change runs this heavy check in the
	// candidate's gate as well as in the trunk proof.
	LaneGateSelects []string `json:"lane_gate_selects,omitempty"`
	Command         []string `json:"command"`
	TimeoutMS       *int     `json:"timeout_ms,omitempty"`
}

// ItemSpec describes one queued item intaken into the throwaway store.
type ItemSpec struct {
	ID        string          `json:"id,omitempty"`
	IDAlias   string          `json:"id_alias"`
	Intake    string          `json:"intake"` // "apply", "request", or "roadmap"
	Seat      string          `json:"seat,omitempty"`
	Category  string          `json:"category,omitempty"`
	Workflow  string          `json:"workflow,omitempty"`
	Title     string          `json:"title,omitempty"`
	Paths     []string        `json:"paths,omitempty"`
	BlockedBy []string        `json:"blocked_by,omitempty"`
	Criteria  []CriterionSpec `json:"criteria,omitempty"`
	Words     string          `json:"words,omitempty"`
	Roadmap   string          `json:"roadmap,omitempty"`
}

// CriterionSpec is one acceptance criterion on an ItemSpec.
type CriterionSpec struct {
	ID         string `json:"id"`
	Text       string `json:"text"`
	ClaimClass string `json:"claim_class,omitempty"`
}

// ExpectSpec defines the declarative assertions checked after a scenario runs.
type ExpectSpec struct {
	Items                map[string]ItemExpectSpec       `json:"items,omitempty"`
	Trunk                *TrunkExpectSpec                `json:"trunk,omitempty"`
	EventsInOrder        []string                        `json:"events_in_order,omitempty"`
	WhenEndingCapability map[string]CapabilityExpectSpec `json:"when_ending_capability,omitempty"`
	WhenPauseKind        map[string]CapabilityExpectSpec `json:"when_pause_kind,omitempty"`
}

// ItemExpectSpec asserts the final state of a queued item.
type ItemExpectSpec struct {
	State           string `json:"state"`
	AllCriteriaDone bool   `json:"all_criteria_done,omitempty"`
}

// TrunkExpectSpec asserts properties of the throwaway repository's main branch.
type TrunkExpectSpec struct {
	CommitsAdded     int               `json:"commits_added,omitempty"`
	GreenMatchesHead bool              `json:"green_matches_head,omitempty"`
	FileContains     map[string]string `json:"file_contains,omitempty"`
	NoTrailers       []string          `json:"no_trailers,omitempty"`
}

// CapabilityExpectSpec asserts capability-scoped event orderings.
type CapabilityExpectSpec struct {
	EventsInOrder []string `json:"events_in_order,omitempty"`
}

// WorldOptions configures CreateWorld.
type WorldOptions struct {
	Dir           string
	BundlePath    string
	TargetBackend string
	SourceRoot    string // Outer repository root containing tools/tillr*, config/tillr/.
	BinDir        string // Optional pre-built binary directory (e.g. from TestMain).
	Now           time.Time
}

// World represents an isolated throwaway world on disk.
type World struct {
	Dir           string
	RepoDir       string
	StorePath     string
	LaneRoot      string
	BinDir        string
	PolicyDir     string
	PolicyPath    string
	FakeStateDir  string
	EnvPath       string
	GitGlobalPath string
	SourceRoot    string
	BackendsDir   string
	TargetBackend string
	Bundle        *ScenarioBundle
	BundleDir     string
	ItemAliases   map[string]string
}

// LoadScenarioBundle reads and validates a ScenarioBundle from a directory
// containing scenario.json or a direct JSON file path.
func LoadScenarioBundle(path string) (*ScenarioBundle, string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, "", fmt.Errorf("scenario %q: %w", path, err)
	}
	bundleFile := path
	bundleDir := filepath.Dir(path)
	if info.IsDir() {
		bundleFile = filepath.Join(path, "scenario.json")
		bundleDir = path
	}
	raw, err := os.ReadFile(bundleFile)
	if err != nil {
		return nil, "", fmt.Errorf("reading %s: %w", bundleFile, err)
	}
	var b ScenarioBundle
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, "", fmt.Errorf("parsing %s: %w", bundleFile, err)
	}
	if b.RecordVersion != 1 {
		return nil, "", fmt.Errorf("%s: record_version %d, want 1", bundleFile, b.RecordVersion)
	}
	if strings.TrimSpace(b.Name) == "" {
		return nil, "", fmt.Errorf("%s: name is required", bundleFile)
	}
	if len(b.Items) == 0 {
		return nil, "", fmt.Errorf("%s: at least one item is required", bundleFile)
	}
	for seat, rel := range b.Scripts {
		p := rel
		if !filepath.IsAbs(p) {
			p = filepath.Join(bundleDir, rel)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, "", fmt.Errorf("%s: script for seat %q (%s): %w", bundleFile, seat, p, err)
		}
		if _, err := fakes.ParseScript(data); err != nil {
			return nil, "", fmt.Errorf("%s: script for seat %q (%s): %w", bundleFile, seat, p, err)
		}
	}
	return &b, bundleDir, nil
}

// FindRepoRoot walks upward from start until it finds go.mod or .tillr.toml
// alongside tools/tillr/eventcontract/contract.json.
func FindRepoRoot(start string) (string, error) {
	if start == "" {
		var err error
		start, err = os.Getwd()
		if err != nil {
			return "", err
		}
	}
	cur, err := filepath.Abs(start)
	if err != nil {
		return "", err
	}
	for {
		marker := filepath.Join(cur, "tools", "tillr", "eventcontract", "contract.json")
		if _, err := os.Stat(marker); err == nil {
			return cur, nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", fmt.Errorf("cannot locate tillr repository root from %s", start)
		}
		cur = parent
	}
}

type binaryTarget struct {
	module string
	pkg    string
	name   string
}

var scenarioBinaries = []binaryTarget{
	{module: "tools/tillr-cli", pkg: ".", name: "tillr"},
	{module: "tools/tillr-store", pkg: ".", name: "tillr-store"},
	{module: "tools/tillr-item", pkg: ".", name: "tillr-item"},
	{module: "tools/tillr-land", pkg: ".", name: "tillr-land"},
	{module: "tools/tillr-drain", pkg: ".", name: "tillr-drain"},
	{module: "tools/tillr-run", pkg: ".", name: "tillr-run"},
	{module: "tools/tillr-gate", pkg: ".", name: "tillr-gate"},
	{module: "tools/tillr-view", pkg: ".", name: "tillr-view"},
	{module: "tools/tillr-watch", pkg: ".", name: "tillr-watch"},
	{module: "tools/tillr-trace", pkg: ".", name: "tillr-trace"},
	{module: "tools/tillr-loop", pkg: ".", name: "tillr-loop"},
	{module: "tools/tillr", pkg: "./cmd/tillr-fake-harness", name: "tillr-fake-harness"},
}

// BuildBinaries compiles the real tillr binaries and tillr-fake-harness into
// outDir and links pi, claude, agy, and muse to tillr-fake-harness.
func BuildBinaries(repoRoot, outDir string) error {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	for _, b := range scenarioBinaries {
		modDir := filepath.Join(repoRoot, b.module)
		outPath := filepath.Join(outDir, b.name)
		cmd := exec.Command("go", "build", "-C", modDir, "-o", outPath, b.pkg)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("building %s (%s): %w\n%s", b.name, b.module, err, out)
		}
	}
	harness := filepath.Join(outDir, "tillr-fake-harness")
	for _, alias := range []string{"pi", "claude", "agy", "muse"} {
		link := filepath.Join(outDir, alias)
		_ = os.Remove(link)
		if err := os.Symlink(harness, link); err != nil {
			return fmt.Errorf("symlink %s -> tillr-fake-harness: %w", link, err)
		}
	}
	return nil
}

// BuildMissingBinaries populates outDir with binaries from prebuiltDir (when present)
// and compiles any remaining scenario binaries from repoRoot.
func BuildMissingBinaries(repoRoot, prebuiltDir, outDir string) error {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	for _, b := range scenarioBinaries {
		outPath := filepath.Join(outDir, b.name)
		if prebuiltDir != "" {
			srcPath := filepath.Join(prebuiltDir, b.name)
			if info, err := os.Stat(srcPath); err == nil && info.Mode().IsRegular() {
				if err := linkOrCopyBinary(srcPath, outPath); err != nil {
					return fmt.Errorf("stage %s -> %s: %w", srcPath, outPath, err)
				}
				continue
			}
		}
		modDir := filepath.Join(repoRoot, b.module)
		cmd := exec.Command("go", "build", "-C", modDir, "-o", outPath, b.pkg)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("building %s (%s): %w\n%s", b.name, b.module, err, out)
		}
	}
	harness := filepath.Join(outDir, "tillr-fake-harness")
	for _, alias := range []string{"pi", "claude", "agy", "muse"} {
		link := filepath.Join(outDir, alias)
		_ = os.Remove(link)
		if err := os.Symlink(harness, link); err != nil {
			return fmt.Errorf("symlink %s -> tillr-fake-harness: %w", link, err)
		}
	}
	return nil
}

// linkOrCopyBinary places a regular file at dstPath from srcPath (resolving any
// symlink first) via hard link, falling back to a copy across filesystems.
// Using a regular file rather than a symlink into prebuiltDir keeps siblings.Resolve
// anchored to outDir so prebuilt binaries can find binaries compiled into outDir.
func linkOrCopyBinary(srcPath, dstPath string) error {
	if real, err := filepath.EvalSymlinks(srcPath); err == nil {
		srcPath = real
	}
	_ = os.Remove(dstPath)
	if err := os.Link(srcPath, dstPath); err == nil {
		return nil
	}
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		_ = os.Remove(dstPath)
		return err
	}
	return dst.Close()
}

// CreateWorld constructs a complete throwaway world at opts.Dir (or a fresh
// temporary directory when opts.Dir is empty).
func CreateWorld(ctx context.Context, opts WorldOptions) (*World, error) {
	if !IsValidTargetBackend(opts.TargetBackend) {
		return nil, fmt.Errorf("invalid target backend %q", opts.TargetBackend)
	}
	sourceRoot := opts.SourceRoot
	if sourceRoot == "" {
		var err error
		sourceRoot, err = FindRepoRoot("")
		if err != nil {
			return nil, err
		}
	}
	bundle, bundleDir, err := LoadScenarioBundle(opts.BundlePath)
	if err != nil {
		return nil, err
	}
	if len(bundle.Expect.EventsInOrder) > 0 {
		contractPath := filepath.Join(sourceRoot, "tools", "tillr", "eventcontract", "contract.json")
		if err := ValidateEventContract(bundle.Expect.EventsInOrder, contractPath); err != nil {
			return nil, err
		}
	}

	dir := opts.Dir
	if dir == "" {
		dir, err = os.MkdirTemp("", "tillr-world-*")
		if err != nil {
			return nil, err
		}
	} else {
		dir, err = filepath.Abs(dir)
		if err != nil {
			return nil, err
		}
	}

	w := &World{
		Dir:           dir,
		RepoDir:       filepath.Join(dir, "repo"),
		StorePath:     filepath.Join(dir, "repo", ".tillr", "state.db"),
		LaneRoot:      filepath.Join(dir, "repo", ".tillr", "lanes"),
		BinDir:        filepath.Join(dir, "bin"),
		PolicyDir:     filepath.Join(dir, "policy"),
		PolicyPath:    filepath.Join(dir, "policy", "backend-policy.primary.json"),
		FakeStateDir:  filepath.Join(dir, "fake-state"),
		EnvPath:       filepath.Join(dir, "env.sh"),
		GitGlobalPath: filepath.Join(dir, "git-global.gitconfig"),
		SourceRoot:    sourceRoot,
		BackendsDir:   filepath.Join(sourceRoot, "tools", "tillr-run", "backends"),
		TargetBackend: opts.TargetBackend,
		Bundle:        bundle,
		BundleDir:     bundleDir,
		ItemAliases:   make(map[string]string),
	}

	for _, sub := range []string{
		w.RepoDir,
		filepath.Join(w.RepoDir, ".tillr"),
		w.LaneRoot,
		w.BinDir,
		w.PolicyDir,
		filepath.Join(w.FakeStateDir, "home"),
		filepath.Join(w.FakeStateDir, "xdg-config"),
		filepath.Join(w.FakeStateDir, "xdg-state"),
		filepath.Join(w.FakeStateDir, "cursors"),
		filepath.Join(w.FakeStateDir, "barriers"),
		filepath.Join(w.FakeStateDir, "captures"),
		filepath.Join(w.FakeStateDir, "pi-agent"),
		filepath.Join(w.FakeStateDir, "pi-agent", "yolo-patched", "pi-subagents"),
		filepath.Join(w.FakeStateDir, "pi-agent", "yolo-patched", "pi-background-tasks"),
		filepath.Join(w.FakeStateDir, "claude"),
		filepath.Join(w.FakeStateDir, "scripts"),
	} {
		if err := os.MkdirAll(sub, 0o755); err != nil {
			return nil, err
		}
	}

	if err := os.Symlink(w.LaneRoot, filepath.Join(w.Dir, "lanes")); err != nil && !os.IsExist(err) {
		return nil, err
	}

	if err := w.populateBinaries(opts.BinDir); err != nil {
		return nil, err
	}

	// Synthetic local Claude credentials for loopback claude-quota calls.
	credsRaw, _ := json.Marshal(map[string]any{
		"claudeAiOauth": map[string]any{"accessToken": FakeClaudeToken},
	})
	if err := os.WriteFile(filepath.Join(w.FakeStateDir, "claude", ".credentials.json"), append(credsRaw, '\n'), 0o600); err != nil {
		return nil, err
	}

	// Global-only test Git identity; local and worktree scopes stay empty so
	// Trunk.LandingIdentity succeeds.
	gitCfg := fmt.Sprintf("[user]\n\tname = %s\n\temail = %s\n", TestGitUserName, TestGitUserEmail)
	if err := os.WriteFile(w.GitGlobalPath, []byte(gitCfg), 0o644); err != nil {
		return nil, err
	}

	// Compile and write backend-policy.primary.json.
	policyDoc, err := CompileSeatProfile(bundle.SeatProfile, opts.TargetBackend)
	if err != nil {
		return nil, err
	}
	policyBytes, err := json.MarshalIndent(policyDoc, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(w.PolicyPath, append(policyBytes, '\n'), 0o644); err != nil {
		return nil, err
	}

	// Copy seat scripts into fake-state/scripts/<seat>.json.
	for seat, rel := range bundle.Scripts {
		src := rel
		if !filepath.IsAbs(src) {
			src = filepath.Join(bundleDir, rel)
		}
		if err := copyFile(src, filepath.Join(w.FakeStateDir, "scripts", seat+".json")); err != nil {
			return nil, err
		}
	}
	// The default seat map routes the compaction scout to a read-only scout seat. A bundle
	// that scripts no scout gets the default read-only script, so that side run has a model
	// to answer instead of a missing-script failure. Explicit bundle scripts are not replaced.
	if err := provisionDefaultScout(w.FakeStateDir, bundle.Scripts); err != nil {
		return nil, err
	}

	if err := w.initRepo(ctx); err != nil {
		return nil, err
	}
	if err := w.initStore(ctx); err != nil {
		return nil, err
	}

	now := opts.Now
	if now.IsZero() {
		now = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	}
	if err := w.intakeItems(ctx, now); err != nil {
		return nil, err
	}

	if err := w.writeScenarioMeta(); err != nil {
		return nil, err
	}
	if err := w.WriteEnvFile("", ""); err != nil {
		return nil, err
	}
	return w, nil
}

// OpenWorld loads an existing throwaway world from dir.
func OpenWorld(dir string) (*World, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	metaPath := filepath.Join(abs, "fake-state", "scenario.json")
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, fmt.Errorf("open world %s: %w", abs, err)
	}
	var bundle ScenarioBundle
	if err := json.Unmarshal(raw, &bundle); err != nil {
		return nil, fmt.Errorf("parse %s: %w", metaPath, err)
	}
	aliases := make(map[string]string)
	if aliasRaw, err := os.ReadFile(filepath.Join(abs, "fake-state", "item-aliases.json")); err == nil {
		_ = json.Unmarshal(aliasRaw, &aliases)
	}
	target := ""
	if tRaw, err := os.ReadFile(filepath.Join(abs, "fake-state", "target-backend")); err == nil {
		target = strings.TrimSpace(string(tRaw))
	}
	sourceRoot, _ := FindRepoRoot("")
	return &World{
		Dir:           abs,
		RepoDir:       filepath.Join(abs, "repo"),
		StorePath:     filepath.Join(abs, "repo", ".tillr", "state.db"),
		LaneRoot:      filepath.Join(abs, "repo", ".tillr", "lanes"),
		BinDir:        filepath.Join(abs, "bin"),
		PolicyDir:     filepath.Join(abs, "policy"),
		PolicyPath:    filepath.Join(abs, "policy", "backend-policy.primary.json"),
		FakeStateDir:  filepath.Join(abs, "fake-state"),
		EnvPath:       filepath.Join(abs, "env.sh"),
		GitGlobalPath: filepath.Join(abs, "git-global.gitconfig"),
		SourceRoot:    sourceRoot,
		BackendsDir:   filepath.Join(sourceRoot, "tools", "tillr-run", "backends"),
		TargetBackend: target,
		Bundle:        &bundle,
		ItemAliases:   aliases,
	}, nil
}

// SandboxEnv returns the isolated environment slice for running commands inside
// this world.
func (w *World) SandboxEnv(providerURL, quotaURL string) ([]string, error) {
	return BuildSandboxEnv(os.Environ(), SandboxEnvOptions{
		WorldDir:      w.Dir,
		BinDir:        w.BinDir,
		FakeStateDir:  w.FakeStateDir,
		PolicyDir:     w.PolicyDir,
		InstallRoot:   filepath.Join(w.SourceRoot, "tools"),
		TargetBackend: w.TargetBackend,
		ProviderURL:   providerURL,
		QuotaURL:      quotaURL,
	})
}

// WriteEnvFile writes <dir>/env.sh so an operator or test can source it and run
// ordinary tillr read faces against <dir>/repo.
func (w *World) WriteEnvFile(providerURL, quotaURL string) error {
	var b strings.Builder
	b.WriteString("# Sourceable environment for throwaway world at " + w.Dir + "\n")
	b.WriteString("export PATH=" + shellQuote(w.BinDir+string(filepath.ListSeparator)+os.Getenv("PATH")) + "\n")
	b.WriteString("export HOME=" + shellQuote(filepath.Join(w.FakeStateDir, "home")) + "\n")
	b.WriteString("export XDG_CONFIG_HOME=" + shellQuote(filepath.Join(w.FakeStateDir, "xdg-config")) + "\n")
	b.WriteString("export XDG_STATE_HOME=" + shellQuote(filepath.Join(w.FakeStateDir, "xdg-state")) + "\n")
	b.WriteString("export PI_CODING_AGENT_DIR=" + shellQuote(filepath.Join(w.FakeStateDir, "pi-agent")) + "\n")
	b.WriteString("export CLAUDE_CONFIG_DIR=" + shellQuote(filepath.Join(w.FakeStateDir, "claude")) + "\n")
	b.WriteString("export GIT_CEILING_DIRECTORIES=" + shellQuote(w.Dir) + "\n")
	b.WriteString("export GIT_CONFIG_NOSYSTEM=1\n")
	b.WriteString("export GIT_CONFIG_GLOBAL=" + shellQuote(w.GitGlobalPath) + "\n")
	b.WriteString("export TILLR_CONFIG_DIR=" + shellQuote(w.PolicyDir) + "\n")
	if w.SourceRoot != "" {
		b.WriteString("export TILLR_INSTALL_ROOT=" + shellQuote(filepath.Join(w.SourceRoot, "tools")) + "\n")
	}
	b.WriteString("export TILLR_FAKE_STATE_DIR=" + shellQuote(w.FakeStateDir) + "\n")
	b.WriteString("export TILLR_FAKE_SCRIPT_DIR=" + shellQuote(filepath.Join(w.FakeStateDir, "scripts")) + "\n")
	b.WriteString("export HTTP_PROXY='http://127.0.0.1:1'\n")
	b.WriteString("export HTTPS_PROXY='http://127.0.0.1:1'\n")
	b.WriteString("export NO_PROXY='127.0.0.1,localhost,::1'\n")
	if providerURL != "" {
		switch w.TargetBackend {
		case "native-bedrock":
			b.WriteString("export TILLR_BEDROCK_MOCK_URL=" + shellQuote(providerURL) + "\n")
			b.WriteString("export AWS_ACCESS_KEY_ID='AKIAFAKELOCALTEST001'\n")
			b.WriteString("export AWS_SECRET_ACCESS_KEY='fake-local-secret-key-for-loopback-only'\n")
			b.WriteString("export AWS_REGION='us-east-1'\n")
		case "native", "mixed":
			b.WriteString("export TILLR_NATIVE_MOCK_URL=" + shellQuote(providerURL) + "\n")
		}
	}
	if quotaURL != "" {
		b.WriteString("export TILLR_CLAUDE_QUOTA_URL=" + shellQuote(quotaURL) + "\n")
	}
	return os.WriteFile(w.EnvPath, []byte(b.String()), 0o644)
}

func (w *World) populateBinaries(prebuiltDir string) error {
	if prebuiltDir == "" {
		return BuildBinaries(w.SourceRoot, w.BinDir)
	}
	for _, b := range scenarioBinaries {
		src := filepath.Join(prebuiltDir, b.name)
		dst := filepath.Join(w.BinDir, b.name)
		_ = os.Remove(dst)
		if err := os.Symlink(src, dst); err != nil {
			return fmt.Errorf("symlink %s -> %s: %w", dst, src, err)
		}
	}
	harness := filepath.Join(w.BinDir, "tillr-fake-harness")
	for _, alias := range []string{"pi", "claude", "agy", "muse"} {
		link := filepath.Join(w.BinDir, alias)
		_ = os.Remove(link)
		if err := os.Symlink(harness, link); err != nil {
			return fmt.Errorf("symlink %s -> tillr-fake-harness: %w", link, err)
		}
	}
	return nil
}

func (w *World) initRepo(ctx context.Context) error {
	if err := w.runGit(ctx, w.RepoDir, "init", "-q", "-b", "main"); err != nil {
		return err
	}
	if err := writeRepoFile(filepath.Join(w.RepoDir, ".gitignore"), ".tillr/\n"); err != nil {
		return err
	}
	var tomlBuf strings.Builder
	tomlBuf.WriteString("[brief]\ntemplate = \"config/tillr/brief-template.md\"\n\n")
	tomlBuf.WriteString("[lanes]\nexpress = 1\n\n")
	tomlBuf.WriteString("[gate]\nchecks_dir = \"tools/gate/checks\"\n\n")
	// [workflows.default] maps seats to workflow references, so a bundle default is written
	// once per known seat; an absent default leaves every seat on the implicit single-worker@v1.
	if defaultWF := w.Bundle.Seed.DefaultWorkflow; defaultWF != "" {
		seats := make([]string, 0, len(defaultSeatPurposes))
		for seat := range defaultSeatPurposes {
			seats = append(seats, seat)
		}
		sort.Strings(seats)
		tomlBuf.WriteString("[workflows.default]\n")
		for _, seat := range seats {
			fmt.Fprintf(&tomlBuf, "%s = %q\n", seat, defaultWF)
		}
	}
	if cs := w.Bundle.Seed.CandidateSize; cs != nil {
		fmt.Fprintf(&tomlBuf, "\n[candidate_size]\nfile_limit = %d\nadded_line_limit = %d\n", cs.FileLimit, cs.AddedLineLimit)
	}
	if len(w.Bundle.Seed.Roadmaps) > 0 {
		quoted := make([]string, 0, len(w.Bundle.Seed.Roadmaps))
		for _, r := range w.Bundle.Seed.Roadmaps {
			quoted = append(quoted, fmt.Sprintf("%q", r))
		}
		tomlBuf.WriteString("\n[sync]\nroadmaps = [" + strings.Join(quoted, ", ") + "]\n")
	}
	if err := writeRepoFile(filepath.Join(w.RepoDir, ".tillr.toml"), tomlBuf.String()); err != nil {
		return err
	}

	gatePolicy := `{
  "landing_strategy": "after-merge",
  "budget_ms": 10000,
  "lane_base": "tip"
}
`
	if err := writeRepoFile(filepath.Join(w.RepoDir, "config", "tillr", "gate-policy.json"), gatePolicy); err != nil {
		return err
	}

	// Copy deny-list.json, brief-template.md, and workflows/*.json from SourceRoot.
	if err := copyFile(
		filepath.Join(w.SourceRoot, "config", "tillr", "deny-list.json"),
		filepath.Join(w.RepoDir, "config", "tillr", "deny-list.json"),
	); err != nil {
		return err
	}
	if err := copyFile(
		filepath.Join(w.SourceRoot, "config", "tillr", "brief-template.md"),
		filepath.Join(w.RepoDir, "config", "tillr", "brief-template.md"),
	); err != nil {
		return err
	}
	wfSrcDir := filepath.Join(w.SourceRoot, "config", "tillr", "workflows")
	wfEntries, err := os.ReadDir(wfSrcDir)
	if err != nil {
		return err
	}
	for _, e := range wfEntries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if err := copyFile(
			filepath.Join(wfSrcDir, e.Name()),
			filepath.Join(w.RepoDir, "config", "tillr", "workflows", e.Name()),
		); err != nil {
			return err
		}
	}

	// Write fast and heavy gate checks.
	for _, c := range w.Bundle.Seed.FastChecks {
		if err := w.writeCheckFile(c, "fast"); err != nil {
			return err
		}
	}
	for _, c := range w.Bundle.Seed.HeavyChecks {
		if err := w.writeCheckFile(c, "heavy"); err != nil {
			return err
		}
	}

	// Write scenario seed files (sorted for determinism).
	paths := make([]string, 0, len(w.Bundle.Seed.Files))
	for p := range w.Bundle.Seed.Files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, rel := range paths {
		if err := writeRepoFile(filepath.Join(w.RepoDir, rel), w.Bundle.Seed.Files[rel]); err != nil {
			return err
		}
	}

	if err := w.runGit(ctx, w.RepoDir, "add", "."); err != nil {
		return err
	}
	if err := w.runGit(ctx, w.RepoDir, "commit", "-qm", "chore: seed scenario repository"); err != nil {
		return err
	}
	headOut, err := w.runGitOut(ctx, w.RepoDir, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	headSHA := strings.TrimSpace(headOut)
	return w.runGit(ctx, w.RepoDir, "update-ref", "refs/remotes/origin/main", headSHA)
}

func (w *World) writeCheckFile(c CheckSpec, tier string) error {
	label := c.Label
	if label == "" {
		label = c.ID
	}
	doc := map[string]any{
		"id":      c.ID,
		"label":   label,
		"command": c.Command,
		"scope":   c.Scope,
		"tier":    tier,
		"reads":   c.Reads,
		"tools":   []string{"sh"},
	}
	if c.Offer != nil {
		doc["offer"] = *c.Offer
	}
	if len(c.OutsideInputs) > 0 {
		doc["outside_inputs"] = c.OutsideInputs
	}
	if len(c.LaneGateSelects) > 0 {
		doc["lane_gate_selects"] = c.LaneGateSelects
	}
	if tier == "fast" {
		doc["budget_ms"] = 10000
	} else if c.TimeoutMS == nil {
		doc["timeout_ms"] = 60000
	}
	if c.TimeoutMS != nil {
		doc["timeout_ms"] = *c.TimeoutMS
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return writeRepoFile(filepath.Join(w.RepoDir, "tools", "gate", "checks", c.ID+".json"), string(raw)+"\n")
}

func (w *World) initStore(ctx context.Context) error {
	defSrc := filepath.Join(w.SourceRoot, "tools", "tillr", "definition", "builtin", "git-lean", "definition.json")
	raw, err := os.ReadFile(defSrc)
	if err != nil {
		return err
	}
	var def map[string]any
	if err := json.Unmarshal(raw, &def); err != nil {
		return err
	}
	delete(def, "intake_sources")
	def["hooks"] = map[string]any{
		"argv":  []string{"tillr-loop"},
		"names": []string{"gate", "land", "verdict", "fixer-gate", "replay", "rolling"},
	}
	defBytes, err := json.MarshalIndent(def, "", "  ")
	if err != nil {
		return err
	}
	defPath := filepath.Join(w.FakeStateDir, "definition.json")
	if err := os.WriteFile(defPath, append(defBytes, '\n'), 0o644); err != nil {
		return err
	}
	_, err = w.runBin(ctx, w.RepoDir, "tillr", "store", "init", "--store", w.StorePath, "--definition", defPath)
	return err
}

func (w *World) intakeItems(ctx context.Context, now time.Time) error {
	nowStr := now.UTC().Format(time.RFC3339)
	for i, it := range w.Bundle.Items {
		intake := it.Intake
		if intake == "" {
			intake = "apply"
		}
		switch intake {
		case "apply":
			itemID := it.ID
			if itemID == "" {
				itemID = fmt.Sprintf("item-scen-%02d", i+1)
			}
			criteria := make([]map[string]any, 0, len(it.Criteria))
			for _, c := range it.Criteria {
				cc := c.ClaimClass
				if cc == "" {
					cc = "verification-only"
				}
				criteria = append(criteria, map[string]any{
					"criterion_id": c.ID,
					"text":         c.Text,
					"state":        "not-done",
					"claim_class":  cc,
				})
			}
			seat := it.Seat
			if seat == "" {
				seat = "build"
			}
			category := it.Category
			if category == "" && seat != "design" {
				category = "fix"
			}
			paths := it.Paths
			if paths == nil {
				paths = []string{}
			}
			blockedBy := make([]string, 0, len(it.BlockedBy))
			for _, b := range it.BlockedBy {
				if resolved := w.ItemAliases[b]; resolved != "" {
					blockedBy = append(blockedBy, resolved)
				} else {
					blockedBy = append(blockedBy, b)
				}
			}
			payload := map[string]any{
				"item_id":       itemID,
				"title":         it.Title,
				"task":          it.Words,
				"state":         "in-queue",
				"blocked_by":    blockedBy,
				"rank":          "",
				"allowed_paths": paths,
				"criteria":      criteria,
				"seat":          seat,
				"workflow":      it.Workflow,
			}
			if category != "" {
				payload["category"] = category
			}
			payloadRaw, err := json.Marshal(payload)
			if err != nil {
				return err
			}
			env := record.Envelope{
				RecordVersion: record.SupportedVersion,
				Kind:          "item.record",
				ID:            "apply-" + itemID,
				Producer:      record.Producer{System: record.System, Utility: "scenario", Version: "0.1.0"},
				CreatedAt:     now.UTC(),
				Payload:       payloadRaw,
			}
			recBytes, err := json.MarshalIndent(env, "", "  ")
			if err != nil {
				return err
			}
			recPath := filepath.Join(w.FakeStateDir, fmt.Sprintf("apply-%02d.json", i+1))
			if err := os.WriteFile(recPath, append(recBytes, '\n'), 0o644); err != nil {
				return err
			}
			if _, err := w.runBin(ctx, w.RepoDir, "tillr", "item", "apply",
				"--store", w.StorePath,
				"--root", w.RepoDir,
				"--input", recPath,
				"--now", nowStr,
			); err != nil {
				return fmt.Errorf("intake apply %q: %w", it.IDAlias, err)
			}
			if it.IDAlias != "" {
				w.ItemAliases[it.IDAlias] = itemID
			}

		case "request":
			args := []string{
				"item", "request",
				"--store", w.StorePath,
				"--root", w.RepoDir,
				"--title", it.Title,
				"--now", nowStr,
			}
			if it.Seat != "" {
				args = append(args, "--seat", it.Seat)
			}
			for _, c := range it.Criteria {
				args = append(args, "--criterion", c.Text)
			}
			out, err := w.runBinStdin(ctx, w.RepoDir, strings.NewReader(it.Words), "tillr", args...)
			if err != nil {
				return fmt.Errorf("intake request %q: %w", it.IDAlias, err)
			}
			if it.IDAlias != "" {
				if id := extractItemIDFromOutput(out); id != "" {
					w.ItemAliases[it.IDAlias] = id
					if it.Workflow != "" {
						s, serr := store.Open(ctx, w.StorePath, false)
						if serr != nil {
							return fmt.Errorf("opening store to set request workflow: %w", serr)
						}
						err = s.WriteTx(ctx, func(tx *store.Tx) error {
							_, uerr := tx.Exec(`UPDATE items SET workflow = ? WHERE item_id = ?`, it.Workflow, id)
							return uerr
						})
						_ = s.Close()
						if err != nil {
							return fmt.Errorf("setting request workflow %q on %s: %w", it.Workflow, id, err)
						}
					}
				}
			}

		case "roadmap":
			args := []string{
				"item", "sync",
				"--store", w.StorePath,
				"--root", w.RepoDir,
				"--now", nowStr,
				"--json",
			}
			if it.Roadmap != "" {
				args = append(args, "--roadmap", it.Roadmap)
			}
			out, err := w.runBin(ctx, w.RepoDir, "tillr", args...)
			if err != nil {
				return fmt.Errorf("intake roadmap %q: %w", it.IDAlias, err)
			}
			if it.IDAlias != "" {
				if id := extractItemIDFromOutput(out); id != "" {
					w.ItemAliases[it.IDAlias] = id
				}
			}

		default:
			return fmt.Errorf("item %q: unknown intake %q (want apply, request, or roadmap)", it.IDAlias, intake)
		}
	}
	return nil
}

func extractItemIDFromOutput(out []byte) string {
	var env struct {
		Payload struct {
			ItemID  string   `json:"item_id"`
			Created []string `json:"created"`
		} `json:"payload"`
		Data struct {
			ItemID  string   `json:"item_id"`
			Created []string `json:"created"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &env); err == nil {
		if env.Payload.ItemID != "" {
			return env.Payload.ItemID
		}
		if len(env.Payload.Created) > 0 {
			return env.Payload.Created[0]
		}
		if env.Data.ItemID != "" {
			return env.Data.ItemID
		}
		if len(env.Data.Created) > 0 {
			return env.Data.Created[0]
		}
	}
	return ""
}

func (w *World) writeScenarioMeta() error {
	raw, err := json.MarshalIndent(w.Bundle, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(w.FakeStateDir, "scenario.json"), append(raw, '\n'), 0o644); err != nil {
		return err
	}
	aliasRaw, err := json.MarshalIndent(w.ItemAliases, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(w.FakeStateDir, "item-aliases.json"), append(aliasRaw, '\n'), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(w.FakeStateDir, "target-backend"), []byte(w.TargetBackend+"\n"), 0o644)
}

func (w *World) runGit(ctx context.Context, dir string, args ...string) error {
	_, err := w.runGitOut(ctx, dir, args...)
	return err
}

func (w *World) runGitOut(ctx context.Context, dir string, args ...string) (string, error) {
	env, err := w.SandboxEnv("", "")
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("git %s: %w\n%s", strings.Join(args, " "), err, out)
	}
	return string(out), nil
}

func (w *World) runBin(ctx context.Context, dir, bin string, args ...string) ([]byte, error) {
	return w.runBinStdin(ctx, dir, nil, bin, args...)
}

func (w *World) runBinStdin(ctx context.Context, dir string, stdin io.Reader, bin string, args ...string) ([]byte, error) {
	env, err := w.SandboxEnv("", "")
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, filepath.Join(w.BinDir, bin), args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdin = stdin
	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w\n%s", bin, strings.Join(args, " "), err, out)
	}
	return out, nil
}

func writeRepoFile(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

// Cleanup removes the world directory when it was created as a temporary directory.
func (w *World) Cleanup() error {
	if w == nil || w.Dir == "" {
		return nil
	}
	return errors.Join(os.RemoveAll(w.Dir))
}

// defaultScoutScript is the read-only model.script a world gets for the scout seat when its
// bundle scripts none: one turn that answers with a short digest and ends.
const defaultScoutScript = `{
  "record_version": 1,
  "seat": "scout",
  "rules": [
    {
      "id": "scout-default-digest",
      "when": {
        "turn": 1
      },
      "text": "Digest: no changes to report.",
      "end": {
        "kind": "done",
        "summary": "Digest: no changes to report."
      },
      "usage": {
        "input": 100,
        "output": 20,
        "cache_read": 0,
        "cost_usd": 0.0005
      }
    }
  ]
}
`

// provisionDefaultScout writes the default read-only scout script into stateDir/scripts when
// the bundle's scripts do not declare one. An explicit scout script is left untouched.
func provisionDefaultScout(stateDir string, scripts map[string]string) error {
	if _, ok := scripts["scout"]; ok {
		return nil
	}
	return os.WriteFile(filepath.Join(stateDir, "scripts", "scout.json"), []byte(defaultScoutScript), 0o644)
}
