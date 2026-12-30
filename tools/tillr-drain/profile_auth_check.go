package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/drain"
)

func checkProfileAuth(p *drain.Policy) error {
	if p == nil || len(p.Backends) == 0 {
		return nil
	}
	names := make([]string, 0, len(p.Backends))
	for name := range p.Backends {
		names = append(names, name)
	}
	sort.Strings(names)
	profileName := p.Profile
	if profileName == "" {
		profileName = "default"
	}
	for _, name := range names {
		b := p.Backends[name]
		adapter := filepath.Base(strings.TrimSpace(b.Adapter))
		switch adapter {
		case "run-pi", "pi", "run-native", "native-agent":
			if missing := missingPiProviderAuth(b.Model); missing != "" {
				return drain.Usagef("profile %s backend %s (%s / %s): missing credentials for %s", profileName, name, adapter, b.Model, missing)
			}
		case "run-claude", "claude":
			if !hasClaudeAuth() {
				return drain.Usagef("profile %s backend %s (%s): missing Claude credentials (CLAUDE_CODE_OAUTH_TOKEN, ANTHROPIC_API_KEY, or ~/.claude/.credentials.json)", profileName, name, adapter)
			}
		case "run-agy", "agy":
			if !hasAgyAuth() {
				return drain.Usagef("profile %s backend %s (%s): missing AGY credentials (~/.gemini/antigravity-cli/antigravity-oauth-token)", profileName, name, adapter)
			}
		}
	}
	return nil
}

func missingPiProviderAuth(model string) string {
	provider, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(model)), "/")
	switch provider {
	case "github-copilot":
		if hasAnyEnv("COPILOT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN") || hasPiAuthKey("github-copilot") {
			return ""
		}
		return "github-copilot (set COPILOT_GITHUB_TOKEN/GH_TOKEN/GITHUB_TOKEN or authenticate in ~/.pi/agent/auth.json)"
	case "anthropic":
		if hasAnyEnv("ANTHROPIC_API_KEY", "ANTHROPIC_OAUTH_TOKEN") || hasPiAuthKey("anthropic") {
			return ""
		}
		return "anthropic (set ANTHROPIC_API_KEY/ANTHROPIC_OAUTH_TOKEN or authenticate in ~/.pi/agent/auth.json)"
	case "openai", "openai-codex":
		if hasAnyEnv("OPENAI_API_KEY") || hasPiAuthKey("openai") || hasPiAuthKey("openai-codex") {
			return ""
		}
		return provider + " (set OPENAI_API_KEY or authenticate in ~/.pi/agent/auth.json)"
	case "google", "gemini":
		if hasAnyEnv("GEMINI_API_KEY", "GOOGLE_API_KEY") || hasPiAuthKey("google") || hasPiAuthKey("gemini") {
			return ""
		}
		return provider + " (set GEMINI_API_KEY/GOOGLE_API_KEY or authenticate in ~/.pi/agent/auth.json)"
	case "amazon-bedrock", "bedrock":
		if hasAnyEnv("AWS_BEARER_TOKEN_BEDROCK") || (hasAnyEnv("AWS_ACCESS_KEY_ID") && hasAnyEnv("AWS_SECRET_ACCESS_KEY")) || hasPiAuthKey("amazon-bedrock") {
			return ""
		}
		return provider + " (set AWS_BEARER_TOKEN_BEDROCK or AWS_ACCESS_KEY_ID+AWS_SECRET_ACCESS_KEY)"
	}
	return ""
}

func hasAnyEnv(keys ...string) bool {
	for _, k := range keys {
		if strings.TrimSpace(os.Getenv(k)) != "" {
			return true
		}
	}
	return false
}

func hasPiAuthKey(provider string) bool {
	dir := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR"))
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return false
		}
		dir = filepath.Join(home, ".pi", "agent")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "auth.json"))
	if err != nil {
		return false
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return false
	}
	val, ok := parsed[provider]
	return ok && val != nil
}

func hasClaudeAuth() bool {
	if hasAnyEnv("CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY") {
		return true
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	return regularFileNonEmpty(filepath.Join(home, ".claude", ".credentials.json")) ||
		regularFileNonEmpty(filepath.Join(home, ".claude.json"))
}

func hasAgyAuth() bool {
	if agyHome := strings.TrimSpace(os.Getenv("TILLR_AGY_HOME")); agyHome != "" {
		if regularFileNonEmpty(filepath.Join(agyHome, ".gemini", "antigravity-cli", "antigravity-oauth-token")) {
			return true
		}
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	if regularFileNonEmpty(filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token")) {
		return true
	}
	xdgState := strings.TrimSpace(os.Getenv("XDG_STATE_HOME"))
	if xdgState == "" {
		xdgState = filepath.Join(home, ".local", "state")
	}
	return regularFileNonEmpty(filepath.Join(xdgState, "tillr", "agy-home", ".gemini", "antigravity-cli", "antigravity-oauth-token"))
}

func regularFileNonEmpty(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}
