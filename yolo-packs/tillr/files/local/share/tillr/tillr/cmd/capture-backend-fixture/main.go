// Command capture-backend-fixture is a manual-only, attended utility for
// refreshing recorded golden fixtures when a real backend CLI or API moves.
// It refuses to run unless --attended-live-capture is passed explicitly.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/record"
)

// ScrubOptions configures path, identity, and credential scrubbing for captured
// backend streams and session files.
type ScrubOptions struct {
	WorkDir  string
	HomeDir  string
	TempDir  string
	Username string
	Hostname string
}

// ManifestEntry records provenance for one captured golden fixture in
// testdata/manifest.json.
type ManifestEntry struct {
	FixtureFile    string `json:"fixture_file"`
	Backend        string `json:"backend"`
	HarnessVersion string `json:"harness_version"`
	CapturedAt     string `json:"captured_at"`
	OutcomeClass   string `json:"outcome_class"`
	SHA256         string `json:"sha256"`
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("capture-backend-fixture", flag.ContinueOnError)
	fs.SetOutput(stderr)

	attended := fs.Bool("attended-live-capture", false, "required explicit acknowledgement that this is a manual attended live capture")
	backend := fs.String("backend", "", "backend to capture from (pi, claude, agy, muse, native)")
	outDir := fs.String("out-dir", "", "output directory (default: tools/tillr-run/backends/<backend>/testdata)")
	outcome := fs.String("outcome", "done", "outcome class label for manifest.json")
	model := fs.String("model", "", "optional model override")
	parked := fs.Bool("parked", false, "capture a parked landing-call turn on pi or claude")
	verify := fs.Bool("verify", true, "run Direction A and Direction B contract/parity tests after capture")
	repoRoot := fs.String("repo-root", ".", "repository root containing tools/tillr and tools/tillr-run")

	if err := fs.Parse(args); err != nil {
		return record.ExitUsage
	}
	if !*attended {
		fmt.Fprintln(stderr, "capture-backend-fixture: refusing to run without --attended-live-capture (manual-only utility; never invoked by automated tests or gates)")
		return record.ExitUsage
	}
	switch *backend {
	case "pi", "claude", "agy", "muse", "native":
	default:
		fmt.Fprintf(stderr, "capture-backend-fixture: invalid or missing --backend %q (want pi, claude, agy, muse, or native)\n", *backend)
		return record.ExitUsage
	}

	destDir := *outDir
	if destDir == "" {
		destDir = filepath.Join(*repoRoot, "tools", "tillr-run", "backends", *backend, "testdata")
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		fmt.Fprintf(stderr, "capture-backend-fixture: creating %s: %v\n", destDir, err)
		return 1
	}

	workDir, err := os.MkdirTemp("", "capture-fixture-work-*")
	if err != nil {
		fmt.Fprintf(stderr, "capture-backend-fixture: creating temp dir: %v\n", err)
		return 1
	}
	defer os.RemoveAll(workDir)

	if err := os.WriteFile(filepath.Join(workDir, "sample.txt"), []byte("fixture-sample\n"), 0o644); err != nil {
		fmt.Fprintf(stderr, "capture-backend-fixture: seeding temp dir: %v\n", err)
		return 1
	}

	raw, version, err := captureLive(*backend, workDir, *model, *parked)
	if err != nil {
		fmt.Fprintf(stderr, "capture-backend-fixture: live capture failed: %v\n", err)
		return 1
	}

	opts := defaultScrubOptions(workDir)
	scrubbed := scrubFixture(raw, opts)

	ext := ".jsonl"
	if *backend == "agy" {
		ext = ".json"
	}
	fileName := fmt.Sprintf("captured-%s%s", *outcome, ext)
	fixturePath := filepath.Join(destDir, fileName)
	if err := os.WriteFile(fixturePath, scrubbed, 0o644); err != nil {
		fmt.Fprintf(stderr, "capture-backend-fixture: writing %s: %v\n", fixturePath, err)
		return 1
	}

	sum := sha256.Sum256(scrubbed)
	entry := ManifestEntry{
		FixtureFile:    fileName,
		Backend:        *backend,
		HarnessVersion: version,
		CapturedAt:     time.Now().UTC().Format(time.RFC3339),
		OutcomeClass:   *outcome,
		SHA256:         hex.EncodeToString(sum[:]),
	}
	manifestPath := filepath.Join(destDir, "manifest.json")
	if err := writeManifestEntry(manifestPath, entry); err != nil {
		fmt.Fprintf(stderr, "capture-backend-fixture: updating %s: %v\n", manifestPath, err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote %s (sha256=%s) and updated %s\n", fixturePath, entry.SHA256, manifestPath)

	if *verify {
		tillrDir := filepath.Join(*repoRoot, "tools", "tillr")
		for _, testArgs := range [][]string{
			{"test", "./fakes/contracts", "-run", "^TestDialectContracts"},
			{"test", "./fakes", "-run", "^TestFakeAndRecordedExtractorEquivalence$"},
		} {
			cmd := exec.Command("go", testArgs...)
			cmd.Dir = tillrDir
			cmd.Stdout = stdout
			cmd.Stderr = stderr
			if err := cmd.Run(); err != nil {
				fmt.Fprintf(stderr, "capture-backend-fixture: verification %v failed: %v\n", testArgs, err)
				return 1
			}
		}
	}
	return record.ExitOK
}

func captureLive(backend, workDir, model string, parked bool) ([]byte, string, error) {
	prompt := "Read sample.txt in the current directory, report its contents, and end with RESULT: done."
	if parked {
		prompt = "Read sample.txt in the current directory and call the landing tool with done."
	}
	var bin string
	var args []string
	switch backend {
	case "pi":
		bin = "pi"
		args = []string{"--print", "--mode", "json"}
		if model != "" {
			args = append(args, "--model", model)
		}
		args = append(args, prompt)
	case "claude":
		bin = "claude"
		args = []string{"-p", "--output-format", "stream-json", "--verbose"}
		if model != "" {
			args = append(args, "--model", model)
		}
		args = append(args, prompt)
	case "agy":
		bin = "agy"
		args = []string{"--print", "--output-format", "json", "--dangerously-skip-permissions"}
		if model != "" {
			args = append(args, "--model", model)
		}
		args = append(args, prompt)
	case "muse":
		bin = "muse"
		args = []string{"exec", "--json", "--workspace", workDir}
		if model != "" {
			args = append(args, "--model", model)
		}
		pFile := filepath.Join(workDir, ".capture-prompt.txt")
		if err := os.WriteFile(pFile, []byte(prompt+"\n"), 0o600); err != nil {
			return nil, "", err
		}
		args = append(args, "--prompt-file", pFile)
	case "native":
		return nil, "", fmt.Errorf("native capture uses tillr-run native-agent directly with a live provider environment")
	}

	verOut, _ := exec.Command(bin, "--version").CombinedOutput()
	version := strings.TrimSpace(string(verOut))
	if version == "" {
		version = "unknown"
	}

	cmd := exec.Command(bin, args...)
	cmd.Dir = workDir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, version, fmt.Errorf("%s %v: %w\n%s", bin, args, err, stderr.String())
	}
	return stdout.Bytes(), version, nil
}

func defaultScrubOptions(workDir string) ScrubOptions {
	home, _ := os.UserHomeDir()
	host, _ := os.Hostname()
	uname := os.Getenv("USER")
	if uname == "" {
		if u, err := user.Current(); err == nil {
			uname = u.Username
		}
	}
	return ScrubOptions{
		WorkDir:  workDir,
		HomeDir:  home,
		TempDir:  os.TempDir(),
		Username: uname,
		Hostname: host,
	}
}

var (
	reBearerToken  = regexp.MustCompile(`(?i)(Bearer\s+)[A-Za-z0-9._~+/=-]{8,}`)
	reHeaderAPIKey = regexp.MustCompile(`(?i)(x-api-key["']?\s*[:=]\s*["']?)[A-Za-z0-9._-]{8,}`)
	reSecretEnv    = regexp.MustCompile(`(AWS_SECRET_ACCESS_KEY|ANTHROPIC_API_KEY|OPENAI_API_KEY|GITHUB_TOKEN|GH_TOKEN|CLAUDE_CODE_OAUTH_TOKEN)=[^\s"']+`)
	rePrefixedKey  = regexp.MustCompile(`\b(sk-ant-[A-Za-z0-9_-]{8,}|sk-[A-Za-z0-9_-]{12,}|gh[poubs]_[A-Za-z0-9_]{12,}|AKIA[0-9A-Z]{16}|ASIA[0-9A-Z]{16})\b`)
	reUUID         = regexp.MustCompile(`\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b`)
)

func scrubFixture(raw []byte, opts ScrubOptions) []byte {
	s := string(raw)

	// Scrub longest paths first so WorkDir inside TempDir/HomeDir maps cleanly
	// to /fixture/worktree.
	var paths []string
	for _, p := range []string{opts.WorkDir, opts.HomeDir, opts.TempDir} {
		if p == "" {
			continue
		}
		clean := filepath.Clean(p)
		paths = append(paths, clean)
		if resolved, err := filepath.EvalSymlinks(clean); err == nil && resolved != clean {
			paths = append(paths, resolved)
		}
	}
	// Sort descending by length.
	for i := 0; i < len(paths); i++ {
		for j := i + 1; j < len(paths); j++ {
			if len(paths[j]) > len(paths[i]) {
				paths[i], paths[j] = paths[j], paths[i]
			}
		}
	}
	for _, p := range paths {
		if p == "/" || p == "." {
			continue
		}
		repl := "/fixture/home"
		if p == filepath.Clean(opts.WorkDir) {
			repl = "/fixture/worktree"
		} else if opts.WorkDir != "" {
			if resolved, err := filepath.EvalSymlinks(opts.WorkDir); err == nil && p == resolved {
				repl = "/fixture/worktree"
			}
		} else if p == filepath.Clean(opts.TempDir) {
			repl = "/fixture/tmp"
		}
		s = strings.ReplaceAll(s, p, repl)
	}

	if opts.Username != "" && opts.Username != "root" {
		s = strings.ReplaceAll(s, "/Users/"+opts.Username, "/fixture/home")
		s = strings.ReplaceAll(s, "/home/"+opts.Username, "/fixture/home")
		s = strings.ReplaceAll(s, opts.Username, "fixture-user")
	}
	if opts.Hostname != "" && opts.Hostname != "localhost" {
		s = strings.ReplaceAll(s, opts.Hostname, "fixture-host")
	}

	// Scrub credential tokens.
	s = reBearerToken.ReplaceAllString(s, "${1}<REDACTED_TOKEN>")
	s = reHeaderAPIKey.ReplaceAllString(s, "${1}<REDACTED_TOKEN>")
	s = reSecretEnv.ReplaceAllString(s, "${1}=<REDACTED_TOKEN>")
	s = rePrefixedKey.ReplaceAllString(s, "<REDACTED_TOKEN>")

	// Normalize UUIDs deterministically while preserving identity across references.
	seen := make(map[string]string)
	seq := 0
	s = reUUID.ReplaceAllStringFunc(s, func(u string) string {
		low := strings.ToLower(u)
		if synth, ok := seen[low]; ok {
			return synth
		}
		seq++
		synth := fmt.Sprintf("00000000-0000-4000-8000-%012d", seq)
		seen[low] = synth
		return synth
	})

	return []byte(s)
}

func writeManifestEntry(manifestPath string, entry ManifestEntry) error {
	var entries []ManifestEntry
	if raw, err := os.ReadFile(manifestPath); err == nil {
		if err := json.Unmarshal(raw, &entries); err != nil {
			return fmt.Errorf("parsing existing manifest: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return err
	}

	replaced := false
	for i := range entries {
		if entries[i].FixtureFile == entry.FixtureFile && entries[i].OutcomeClass == entry.OutcomeClass {
			entries[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		entries = append(entries, entry)
	}

	out, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(manifestPath, append(out, '\n'), 0o644)
}
