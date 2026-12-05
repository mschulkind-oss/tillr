// Package scenario implements throwaway worlds, hermetic isolation,
// backend-neutral seat-profile compilation, declarative scenario execution,
// and event/dialect assertions for driving tillr end to end with scripted fakes
// (docs/design/tillr-scripted-fakes.md §3, §4, §7).
package scenario

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	// TestGitUserName is the global-only Git author/committer name inside a throwaway world.
	TestGitUserName = "Tillr Scenario Runner"
	// TestGitUserEmail is the global-only Git author/committer email inside a throwaway world.
	TestGitUserEmail = "scenario@example.invalid"
	// FakeClaudeToken is the synthetic local-only OAuth token written to CLAUDE_CONFIG_DIR.
	FakeClaudeToken = "fake-loopback-token"
)

// IsSecretOrHostEnvKey reports whether key must be scrubbed before entering a
// throwaway world (docs/design/tillr-scripted-fakes.md §7.1).
func IsSecretOrHostEnvKey(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	if upper == "" {
		return false
	}
	switch {
	case strings.HasPrefix(upper, "AWS_"),
		strings.HasPrefix(upper, "ANTHROPIC_"),
		strings.HasPrefix(upper, "CLAUDE_CODE_"),
		upper == "CLAUDE_SECURESTORAGE_CONFIG_DIR",
		upper == "CLAUDE_CONFIG_DIR",
		strings.HasPrefix(upper, "GITHUB_"),
		strings.HasPrefix(upper, "GH_"),
		strings.HasPrefix(upper, "COPILOT_"),
		strings.HasPrefix(upper, "OPENAI_"),
		strings.HasPrefix(upper, "GEMINI_"),
		strings.HasPrefix(upper, "TILLR_"),
		strings.HasPrefix(upper, "BOARD_"),
		strings.Contains(upper, "_API_KEY"),
		strings.Contains(upper, "_SECRET"),
		strings.Contains(upper, "_TOKEN"),
		strings.Contains(upper, "_PASSWORD"):
		return true
	}
	switch upper {
	case "PI_CODING_AGENT_DIR",
		"TILLR_DEPLOYED_PI_AGENT_DIR",
		"TILLR_PI_BUILDS_DIR",
		"TILLR_PI_AGENT_DIRS_DIR",
		"YOLO_SESSION_HOMES",
		"YOLO_DURABLE_DIR",
		"BOARD_DB",
		"TILLR_NATIVE_MOCK_URL",
		"TILLR_BEDROCK_MOCK_URL",
		"TILLR_COPILOT_MOCK_URL",
		"TILLR_CLAUDE_QUOTA_URL",
		"GIT_CONFIG_GLOBAL",
		"GIT_CONFIG_NOSYSTEM",
		"GIT_CEILING_DIRECTORIES",
		"GIT_AUTHOR_NAME",
		"GIT_AUTHOR_EMAIL",
		"GIT_COMMITTER_NAME",
		"GIT_COMMITTER_EMAIL",
		"HTTP_PROXY",
		"HTTPS_PROXY",
		"NO_PROXY":
		return true
	}
	return false
}

// ValidateLoopbackURL checks that raw is an http:// loopback URL with a port
// and no userinfo.
func ValidateLoopbackURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("invalid loopback URL %q: %w", raw, err)
	}
	if u.Scheme != "http" {
		return fmt.Errorf("loopback URL %q must use http scheme", raw)
	}
	if u.User != nil {
		return fmt.Errorf("loopback URL %q must not carry credentials", raw)
	}
	host := u.Hostname()
	port := u.Port()
	if host == "" || port == "" {
		return fmt.Errorf("loopback URL %q must specify host and port", raw)
	}
	if host == "localhost" {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("loopback URL %q host %q is not loopback", raw, host)
	}
	return nil
}

// SandboxEnvOptions configures the hermetic environment for a throwaway world.
type SandboxEnvOptions struct {
	WorldDir      string
	BinDir        string
	FakeStateDir  string
	PolicyDir     string
	InstallRoot   string
	TargetBackend string
	ProviderURL   string
	QuotaURL      string
}

// BuildSandboxEnv returns a scrubbed copy of base with all sandbox isolation
// variables, fail-closed proxies, and target-specific loopback mock hooks set.
func BuildSandboxEnv(base []string, opts SandboxEnvOptions) ([]string, error) {
	if opts.ProviderURL != "" {
		if err := ValidateLoopbackURL(opts.ProviderURL); err != nil {
			return nil, err
		}
	}
	if opts.QuotaURL != "" {
		if err := ValidateLoopbackURL(opts.QuotaURL); err != nil {
			return nil, err
		}
	}

	out := make([]string, 0, len(base)+24)
	origPATH := ""
	origGOCACHE := ""
	origXDGCache := ""
	origHOME := ""
	for _, entry := range base {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if k == "PATH" {
			origPATH = v
			continue
		}
		if k == "GOCACHE" {
			origGOCACHE = v
		}
		if k == "XDG_CACHE_HOME" {
			origXDGCache = v
		}
		if k == "HOME" {
			origHOME = v
		}
		if IsSecretOrHostEnvKey(k) {
			continue
		}
		switch k {
		case "HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "TILLR_CONFIG_DIR":
			continue
		}
		out = append(out, entry)
	}

	// Preserve the host's Go build cache when GOCACHE was not explicitly set in
	// base; otherwise rewriting HOME to FakeStateDir forces any go subprocess
	// in a scenario world to recompile the Go standard library from scratch.
	if strings.TrimSpace(origGOCACHE) == "" {
		if gocache := resolveGoCache(origXDGCache, origHOME); gocache != "" {
			out = append(out, "GOCACHE="+gocache)
		}
	}

	pathVal := opts.BinDir
	if origPATH != "" {
		pathVal = opts.BinDir + string(filepath.ListSeparator) + origPATH
	}
	out = append(out,
		"PATH="+pathVal,
		"HOME="+filepath.Join(opts.FakeStateDir, "home"),
		"XDG_CONFIG_HOME="+filepath.Join(opts.FakeStateDir, "xdg-config"),
		"XDG_STATE_HOME="+filepath.Join(opts.FakeStateDir, "xdg-state"),
		"PI_CODING_AGENT_DIR="+filepath.Join(opts.FakeStateDir, "pi-agent"),
		"TILLR_PI_BUILDS_DIR="+filepath.Join(opts.FakeStateDir, "pi-builds"),
		"TILLR_PI_AGENT_DIRS_DIR="+filepath.Join(opts.FakeStateDir, "pi-agent-dirs"),
		"CLAUDE_CONFIG_DIR="+filepath.Join(opts.FakeStateDir, "claude"),
		"GIT_CEILING_DIRECTORIES="+opts.WorldDir,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+filepath.Join(opts.WorldDir, "git-global.gitconfig"),
		"HTTP_PROXY=http://127.0.0.1:1",
		"HTTPS_PROXY=http://127.0.0.1:1",
		"NO_PROXY=127.0.0.1,localhost,::1",
		"http_proxy=http://127.0.0.1:1",
		"https_proxy=http://127.0.0.1:1",
		"no_proxy=127.0.0.1,localhost,::1",
		"TILLR_FAKE_STATE_DIR="+opts.FakeStateDir,
		"TILLR_FAKE_SCRIPT_DIR="+filepath.Join(opts.FakeStateDir, "scripts"),
	)
	if opts.PolicyDir != "" {
		out = append(out, "TILLR_CONFIG_DIR="+opts.PolicyDir)
	}
	if opts.InstallRoot != "" {
		out = append(out, "TILLR_INSTALL_ROOT="+opts.InstallRoot)
	}

	if opts.ProviderURL != "" {
		switch opts.TargetBackend {
		case "native-bedrock":
			out = append(out,
				"TILLR_BEDROCK_MOCK_URL="+opts.ProviderURL,
				"AWS_ACCESS_KEY_ID=AKIAFAKELOCALTEST001",
				"AWS_SECRET_ACCESS_KEY=fake-local-secret-key-for-loopback-only",
				"AWS_REGION=us-east-1",
			)
		case "native", "mixed":
			out = append(out, "TILLR_NATIVE_MOCK_URL="+opts.ProviderURL)
		}
	}
	if opts.QuotaURL != "" {
		out = append(out, "TILLR_CLAUDE_QUOTA_URL="+opts.QuotaURL)
	}
	return out, nil
}

func resolveGoCache(xdgCacheHome, home string) string {
	if xdg := strings.TrimSpace(xdgCacheHome); xdg != "" {
		return filepath.Join(xdg, "go-build")
	}
	h := strings.TrimSpace(home)
	if h == "" {
		h, _ = os.UserHomeDir()
	}
	if h == "" {
		return ""
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(h, "Library", "Caches", "go-build")
	}
	return filepath.Join(h, ".cache", "go-build")
}
