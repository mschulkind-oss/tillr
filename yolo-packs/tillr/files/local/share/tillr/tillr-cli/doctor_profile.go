package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr/settings"
)

// resolveDoctorPolicyPath chooses the seat policy doctor checks. An explicit --policy path
// and a --profile name are mutually exclusive. --profile names <config-dir>/backend-policy.<name>.json.
// With neither, the repo-local policy is used when it exists; otherwise the per-user config
// directory supplies one: the profile named by <config-dir>/drain.json, else the only
// backend-policy.<name>.json there. When none applies the repo-local path is returned so the
// policy check reports it as missing.
func resolveDoctorPolicyPath(root, policyFlag, profileFlag string) (string, error) {
	repoPolicy := filepath.Join(root, "config", "tillr", "backend-policy.json")
	if profileFlag != "" {
		if policyFlag != "" {
			return "", errors.New("--policy and --profile are mutually exclusive")
		}
		if !settings.ValidProfileName(profileFlag) {
			return "", fmt.Errorf("profile %q: invalid profile name (must match [a-z0-9][a-z0-9_-]*)", profileFlag)
		}
		configDir, err := doctorConfigDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(configDir, "backend-policy."+profileFlag+".json"), nil
	}
	if policyFlag != "" {
		return policyFlag, nil
	}
	if _, err := os.Stat(repoPolicy); err == nil {
		return repoPolicy, nil
	}
	configDir, err := doctorConfigDir()
	if err != nil {
		return repoPolicy, nil
	}
	if name := doctorDrainJSONProfile(configDir); name != "" {
		return filepath.Join(configDir, "backend-policy."+name+".json"), nil
	}
	if name, ok := doctorSoleProfile(configDir); ok {
		return filepath.Join(configDir, "backend-policy."+name+".json"), nil
	}
	return repoPolicy, nil
}

// doctorConfigDir mirrors the per-user tillr configuration directory: $TILLR_CONFIG_DIR (must
// be absolute), else $XDG_CONFIG_HOME/tillr (when absolute), else $HOME/.config/tillr.
func doctorConfigDir() (string, error) {
	if dir := os.Getenv("TILLR_CONFIG_DIR"); dir != "" {
		if !filepath.IsAbs(dir) {
			return "", fmt.Errorf("TILLR_CONFIG_DIR=%q must be an absolute path", dir)
		}
		return filepath.Clean(dir), nil
	}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "tillr"), nil
	}
	home := os.Getenv("HOME")
	if home == "" {
		return "", errors.New("cannot resolve tillr configuration directory: HOME is not set")
	}
	return filepath.Join(home, ".config", "tillr"), nil
}

// doctorDrainJSONProfile returns the valid profile name in <config-dir>/drain.json, or "" when
// the file is absent, unreadable, or does not name one.
func doctorDrainJSONProfile(configDir string) string {
	raw, err := os.ReadFile(filepath.Join(configDir, "drain.json"))
	if err != nil {
		return ""
	}
	var doc struct {
		Profile string `json:"profile"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || !settings.ValidProfileName(doc.Profile) {
		return ""
	}
	return doc.Profile
}

// doctorSoleProfile reports the name of the only backend-policy.<name>.json file in configDir.
func doctorSoleProfile(configDir string) (string, bool) {
	entries, err := os.ReadDir(configDir)
	if err != nil {
		return "", false
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, "backend-policy.") || !strings.HasSuffix(name, ".json") {
			continue
		}
		mid := strings.TrimSuffix(strings.TrimPrefix(name, "backend-policy."), ".json")
		if settings.ValidProfileName(mid) {
			names = append(names, mid)
		}
	}
	if len(names) != 1 {
		return "", false
	}
	return names[0], true
}
