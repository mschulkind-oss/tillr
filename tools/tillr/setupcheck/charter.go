package setupcheck

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/settings"
)

// WorkflowOrigin identifies which lookup tier resolved a workflow file.
type WorkflowOrigin string

const (
	// WorkflowOriginCharter means a repository-configured charter workflows directory on disk.
	WorkflowOriginCharter WorkflowOrigin = "charter"
	// WorkflowOriginBuiltinCharter means an embedded workflow bundled with a built-in charter.
	WorkflowOriginBuiltinCharter WorkflowOrigin = "builtin-charter"
	// WorkflowOriginRepo means <root>/config/tillr/workflows/<ref>.json.
	WorkflowOriginRepo WorkflowOrigin = "repo"
	// WorkflowOriginInstall means the installed or checkout workflows fallback directory.
	WorkflowOriginInstall WorkflowOrigin = "install"
)

// CharterSearchDir describes one directory in the charter bundle search path.
type CharterSearchDir struct {
	Dir    string
	Origin string
}

// CharterOverride overrides repository .tillr.toml charter settings for a root
// during a process run (e.g. from CLI --charter / --workflows-dir flags or store fallback).
type CharterOverride struct {
	CharterRef      string
	WorkflowsDir    string
	FallbackCharter string
}

var (
	charterOverridesMu sync.RWMutex
	charterOverrides   = map[string]CharterOverride{}
)

func charterOverrideKey(root string) string {
	trimmed := strings.TrimSpace(root)
	if trimmed == "" {
		return ""
	}
	if abs, err := filepath.Abs(trimmed); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(trimmed)
}

// RegisterCharterOverride registers runtime charter overrides for root and returns
// a restore function that reverts to the previous override (if any).
func RegisterCharterOverride(root string, ov CharterOverride) func() {
	key := charterOverrideKey(root)
	charterOverridesMu.Lock()
	prev, had := charterOverrides[key]
	charterOverrides[key] = ov
	charterOverridesMu.Unlock()
	return func() {
		charterOverridesMu.Lock()
		if had {
			charterOverrides[key] = prev
		} else {
			delete(charterOverrides, key)
		}
		charterOverridesMu.Unlock()
	}
}

func lookupCharterOverride(root string) (CharterOverride, bool) {
	key := charterOverrideKey(root)
	charterOverridesMu.RLock()
	defer charterOverridesMu.RUnlock()
	ov, ok := charterOverrides[key]
	return ov, ok
}

// CharterSearchDirs returns the ordered charter search directories:
//  1. <root>/config/tillr/charters (origin: "repo", when root != "")
//  2. $TILLR_CHARTER_PATH entries (origin: "env")
//  3. ${XDG_DATA_HOME:-$HOME/.local/share}/tillr/charters (origin: "xdg-data-home")
//  4. ${XDG_DATA_DIRS:-/usr/local/share:/usr/share}/tillr/charters (origin: "xdg-data-dirs")
func CharterSearchDirs(root string) []CharterSearchDir {
	var dirs []CharterSearchDir
	if strings.TrimSpace(root) != "" {
		dirs = append(dirs, CharterSearchDir{
			Dir:    filepath.Join(root, "config", "tillr", "charters"),
			Origin: "repo",
		})
	}
	if envPath := os.Getenv("TILLR_CHARTER_PATH"); envPath != "" {
		for _, entry := range filepath.SplitList(envPath) {
			entry = strings.TrimSpace(entry)
			if entry == "" {
				continue
			}
			dirs = append(dirs, CharterSearchDir{Dir: entry, Origin: "env"})
		}
	}
	dataHome := strings.TrimSpace(os.Getenv("XDG_DATA_HOME"))
	if dataHome == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			dataHome = filepath.Join(home, ".local", "share")
		}
	}
	if dataHome != "" {
		dirs = append(dirs, CharterSearchDir{
			Dir:    filepath.Join(dataHome, "tillr", "charters"),
			Origin: "xdg-data-home",
		})
	}
	dataDirs := strings.TrimSpace(os.Getenv("XDG_DATA_DIRS"))
	if dataDirs == "" {
		dataDirs = "/usr/local/share:/usr/share"
	}
	for _, entry := range filepath.SplitList(dataDirs) {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		dirs = append(dirs, CharterSearchDir{
			Dir:    filepath.Join(entry, "tillr", "charters"),
			Origin: "xdg-data-dirs",
		})
	}
	return dirs
}

// ResolvedCharter describes how a repository's [charter] settings resolve.
type ResolvedCharter struct {
	Configured     bool
	Builtin        bool
	Origin         string
	Name           string
	CharterDir     string
	DefinitionPath string
	WorkflowsDir   string
	CommandsPath   string
}

func isCharterPathRef(ref string) bool {
	return strings.ContainsAny(ref, "/\\") || strings.EqualFold(filepath.Ext(ref), ".json")
}

func existingRegularFile(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func commandsPathIn(charterDir string) string {
	if charterDir == "" {
		return ""
	}
	candidate := filepath.Join(charterDir, "commands.json")
	if existingRegularFile(candidate) {
		return candidate
	}
	return ""
}

// ResolveCharterRef resolves an explicit charter name or bundle path against root
// and the XDG/$TILLR_CHARTER_PATH search path.
func ResolveCharterRef(root, ref string) (ResolvedCharter, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ResolvedCharter{}, fmt.Errorf("charter reference must not be empty")
	}
	var cfg settings.Settings
	if isCharterPathRef(ref) {
		cfg.CharterPath = ref
	} else {
		cfg.CharterName = ref
	}
	return resolveCharterSettings(root, cfg)
}

// ResolveCharter resolves a repository's [charter] settings against local files first,
// then $TILLR_CHARTER_PATH / XDG data directories, falling back to embedded built-in
// charters (such as git-lean). Runtime overrides registered via RegisterCharterOverride
// take precedence over cfg.
func ResolveCharter(root string, cfg settings.Settings) (ResolvedCharter, error) {
	effective := cfg
	ov, hasOv := lookupCharterOverride(root)
	if hasOv {
		if strings.TrimSpace(ov.CharterRef) != "" {
			ref := strings.TrimSpace(ov.CharterRef)
			effective.CharterName = ""
			effective.CharterPath = ""
			if isCharterPathRef(ref) {
				effective.CharterPath = ref
			} else {
				effective.CharterName = ref
			}
		}
		if strings.TrimSpace(ov.WorkflowsDir) != "" {
			effective.CharterWorkflowsDir = strings.TrimSpace(ov.WorkflowsDir)
		}
	}
	if strings.TrimSpace(effective.CharterName) == "" && strings.TrimSpace(effective.CharterPath) == "" && hasOv && strings.TrimSpace(ov.FallbackCharter) != "" {
		fb := strings.TrimSpace(ov.FallbackCharter)
		fbCfg := effective
		if isCharterPathRef(fb) {
			fbCfg.CharterPath = fb
		} else {
			fbCfg.CharterName = fb
		}
		res, err := resolveCharterSettings(root, fbCfg)
		if err == nil && (res.Builtin || existingRegularFile(res.DefinitionPath)) {
			return res, nil
		}
	}
	return resolveCharterSettings(root, effective)
}

func resolveCharterSettings(root string, cfg settings.Settings) (ResolvedCharter, error) {
	name := strings.TrimSpace(cfg.CharterName)
	charterPath := strings.TrimSpace(cfg.CharterPath)
	workflowsDir := strings.TrimSpace(cfg.CharterWorkflowsDir)

	resolveWF := func(charterDir string) string {
		if workflowsDir != "" {
			if filepath.IsAbs(workflowsDir) {
				return workflowsDir
			}
			return filepath.Join(root, filepath.FromSlash(workflowsDir))
		}
		if charterDir != "" {
			return filepath.Join(charterDir, "workflows")
		}
		return ""
	}

	if name == "" && charterPath == "" {
		return ResolvedCharter{
			Configured:   false,
			WorkflowsDir: resolveWF(""),
		}, nil
	}

	if charterPath != "" {
		resolved := charterPath
		if !filepath.IsAbs(resolved) && root != "" {
			resolved = filepath.Join(root, filepath.FromSlash(resolved))
		}
		var charterDir, definitionPath string
		if info, err := os.Stat(resolved); err == nil && info.IsDir() {
			charterDir = resolved
			definitionPath = filepath.Join(charterDir, "definition.json")
		} else if err == nil {
			definitionPath = resolved
			charterDir = filepath.Dir(resolved)
		} else if filepath.Ext(resolved) == "" {
			charterDir = resolved
			definitionPath = filepath.Join(charterDir, "definition.json")
		} else {
			definitionPath = resolved
			charterDir = filepath.Dir(resolved)
		}
		return ResolvedCharter{
			Configured:     true,
			Builtin:        false,
			Origin:         "path",
			Name:           name,
			CharterDir:     charterDir,
			DefinitionPath: definitionPath,
			WorkflowsDir:   resolveWF(charterDir),
			CommandsPath:   commandsPathIn(charterDir),
		}, nil
	}

	if name == "." || name == ".." || strings.Contains(name, "..") {
		return ResolvedCharter{}, fmt.Errorf("invalid charter name %q", name)
	}

	localDir := filepath.Join(root, "config", "tillr", "charters", filepath.FromSlash(name))
	localDef := filepath.Join(localDir, "definition.json")
	if root != "" {
		if _, err := os.Stat(localDir); err == nil {
			return ResolvedCharter{
				Configured:     true,
				Builtin:        false,
				Origin:         "repo",
				Name:           name,
				CharterDir:     localDir,
				DefinitionPath: localDef,
				WorkflowsDir:   resolveWF(localDir),
				CommandsPath:   commandsPathIn(localDir),
			}, nil
		}
	}

	for _, sd := range CharterSearchDirs(root) {
		if sd.Origin == "repo" {
			continue
		}
		candidateDir := filepath.Join(sd.Dir, filepath.FromSlash(name))
		candidateDef := filepath.Join(candidateDir, "definition.json")
		if existingRegularFile(candidateDef) {
			return ResolvedCharter{
				Configured:     true,
				Builtin:        false,
				Origin:         sd.Origin,
				Name:           name,
				CharterDir:     candidateDir,
				DefinitionPath: candidateDef,
				WorkflowsDir:   resolveWF(candidateDir),
				CommandsPath:   commandsPathIn(candidateDir),
			}, nil
		}
	}

	if definition.IsBuiltin(name) {
		dir, hasDir, err := definition.BuiltinAssetsDir(name)
		if err != nil {
			return ResolvedCharter{}, err
		}
		defPath := ""
		if hasDir {
			defPath = filepath.Join(dir, "definition.json")
		}
		return ResolvedCharter{
			Configured:     true,
			Builtin:        true,
			Origin:         "builtin",
			Name:           name,
			CharterDir:     dir,
			DefinitionPath: defPath,
			WorkflowsDir:   resolveWF(dir),
			CommandsPath:   commandsPathIn(dir),
		}, nil
	}

	return ResolvedCharter{
		Configured:     true,
		Builtin:        false,
		Origin:         "repo",
		Name:           name,
		CharterDir:     localDir,
		DefinitionPath: localDef,
		WorkflowsDir:   resolveWF(localDir),
		CommandsPath:   commandsPathIn(localDir),
	}, nil
}

// ListCharters discovers all charter bundles across the search path (first match wins)
// plus embedded built-in charters, sorted by name.
func ListCharters(root string) ([]ResolvedCharter, error) {
	seen := map[string]bool{}
	var out []ResolvedCharter
	for _, sd := range CharterSearchDirs(root) {
		entries, err := os.ReadDir(sd.Dir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			continue
		}
		for _, entry := range entries {
			name := entry.Name()
			if seen[name] {
				continue
			}
			cDir := filepath.Join(sd.Dir, name)
			info, err := os.Stat(cDir)
			if err != nil || !info.IsDir() {
				continue
			}
			defPath := filepath.Join(cDir, "definition.json")
			if !existingRegularFile(defPath) {
				continue
			}
			seen[name] = true
			out = append(out, ResolvedCharter{
				Configured:     true,
				Builtin:        false,
				Origin:         sd.Origin,
				Name:           name,
				CharterDir:     cDir,
				DefinitionPath: defPath,
				WorkflowsDir:   filepath.Join(cDir, "workflows"),
				CommandsPath:   commandsPathIn(cDir),
			})
		}
	}
	for _, name := range definition.BuiltinNames() {
		if seen[name] {
			continue
		}
		dir, hasDir, err := definition.BuiltinAssetsDir(name)
		if err != nil {
			return nil, err
		}
		defPath := ""
		wfDir := ""
		if hasDir {
			defPath = filepath.Join(dir, "definition.json")
			wfDir = filepath.Join(dir, "workflows")
		}
		seen[name] = true
		out = append(out, ResolvedCharter{
			Configured:     true,
			Builtin:        true,
			Origin:         "builtin",
			Name:           name,
			CharterDir:     dir,
			DefinitionPath: defPath,
			WorkflowsDir:   wfDir,
			CommandsPath:   commandsPathIn(dir),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// ResolveCharterBriefTemplate resolves the brief template bundled with the repository's
// configured charter (local file first, then embedded built-in brief template).
func ResolveCharterBriefTemplate(root string, cfg settings.Settings) (string, bool, error) {
	res, err := ResolveCharter(root, cfg)
	if err != nil {
		return "", true, err
	}
	if !res.Configured {
		return "", false, nil
	}
	if res.Builtin {
		return definition.BuiltinBriefTemplateFile(res.Name)
	}
	if res.DefinitionPath == "" {
		return "", false, nil
	}
	def, err := definition.Load(res.DefinitionPath)
	if err != nil {
		return "", false, nil
	}
	tpl := strings.TrimSpace(def.BriefTemplate)
	if tpl == "" {
		if def.Completes == "hook" {
			tpl = "brief-template-non-landing.md"
		} else {
			return "", false, nil
		}
	}
	if filepath.IsAbs(tpl) {
		if existingRegularFile(tpl) {
			return tpl, true, nil
		}
	} else {
		if res.CharterDir != "" {
			bundleCandidate := filepath.Join(res.CharterDir, filepath.FromSlash(tpl))
			if existingRegularFile(bundleCandidate) {
				return bundleCandidate, true, nil
			}
		}
		if root != "" {
			rootCandidate := filepath.Join(root, filepath.FromSlash(tpl))
			if existingRegularFile(rootCandidate) {
				return rootCandidate, true, nil
			}
		}
		if !strings.Contains(tpl, "/") && !strings.Contains(tpl, "\\") {
			if modDir, modErr := resolveRunModuleDir("brief template"); modErr == nil {
				shipped := filepath.Join(modDir, "backends", tpl)
				if existingRegularFile(shipped) {
					return shipped, true, nil
				}
			}
		}
	}
	if definition.IsBuiltin(def.Name) {
		return definition.BuiltinBriefTemplateFile(def.Name)
	}
	return "", false, nil
}

// ResolveCharterCommandsFile returns the active commands.json path:
// <root>/config/tillr/commands.json (repo override) first, then <charter-dir>/commands.json.
func ResolveCharterCommandsFile(root string) (string, bool, error) {
	if root != "" {
		repoCmds := filepath.Join(root, "config", "tillr", "commands.json")
		if existingRegularFile(repoCmds) {
			return repoCmds, true, nil
		}
	}
	var cfg settings.Settings
	if root != "" {
		if readCfg, err := settings.Read(root); err == nil {
			cfg = readCfg
		}
	}
	res, err := ResolveCharter(root, cfg)
	if err != nil {
		return "", false, err
	}
	if res.Configured && res.CharterDir != "" {
		bundleCmds := filepath.Join(res.CharterDir, "commands.json")
		if existingRegularFile(bundleCmds) {
			return bundleCmds, true, nil
		}
	}
	return "", false, nil
}

// ResolveHookArgv resolves a relative hooks.argv[0] containing a path separator against
// charterDir (the directory of definition.json). Bare executable names (for PATH) and
// absolute paths are returned unchanged.
func ResolveHookArgv(charterDir string, hooks *definition.Hooks) *definition.Hooks {
	if hooks == nil {
		return nil
	}
	cloned := *hooks
	cloned.Argv = slices.Clone(hooks.Argv)
	cloned.Names = slices.Clone(hooks.Names)
	if charterDir != "" && len(cloned.Argv) > 0 {
		arg0 := cloned.Argv[0]
		if !filepath.IsAbs(arg0) && (strings.ContainsRune(arg0, '/') || strings.ContainsRune(arg0, filepath.Separator)) {
			candidate := filepath.Join(charterDir, filepath.FromSlash(arg0))
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				cloned.Argv[0] = candidate
			}
		}
	}
	return &cloned
}

// ResolveCharterWorkflowFile checks the repository's configured or built-in charter
// workflows directory for <ref>.json. It returns found=false when no charter workflows
// directory is configured or when <ref>.json does not exist there.
func ResolveCharterWorkflowFile(root, ref string) (string, WorkflowOrigin, bool, error) {
	if !workflowRefShape.MatchString(ref) {
		return "", "", false, fmt.Errorf("workflow-reference: %q", ref)
	}
	var cfg settings.Settings
	if root != "" {
		if readCfg, err := settings.Read(root); err == nil {
			cfg = readCfg
		}
	}
	res, err := ResolveCharter(root, cfg)
	if err != nil {
		return "", "", false, err
	}
	if res.WorkflowsDir == "" {
		return "", "", false, nil
	}
	candidate := filepath.Join(res.WorkflowsDir, ref+".json")
	info, err := os.Stat(candidate)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", "", false, nil
		}
		return "", "", false, err
	}
	if info.IsDir() {
		return "", "", false, nil
	}
	ov, hasOv := lookupCharterOverride(root)
	overrideWF := hasOv && strings.TrimSpace(ov.WorkflowsDir) != ""
	origin := WorkflowOriginCharter
	if res.Builtin && strings.TrimSpace(cfg.CharterWorkflowsDir) == "" && !overrideWF {
		origin = WorkflowOriginBuiltinCharter
	}
	return candidate, origin, true, nil
}

// CheckWorkflowGitTracked verifies that a repository-local workflow file is tracked by Git.
// Built-in charter workflows, installed workflows, and charter workflow files outside root
// are not subject to Git tracking checks.
func CheckWorkflowGitTracked(root, wfPath string, origin WorkflowOrigin) (string, error) {
	switch origin {
	case WorkflowOriginBuiltinCharter, WorkflowOriginInstall:
		return "", nil
	case WorkflowOriginRepo:
		rel := filepath.Join("config", "tillr", "workflows", filepath.Base(wfPath))
		if err := exec.Command("git", "-C", root, "ls-files", "--error-unmatch", "--", rel).Run(); err != nil {
			return rel, err
		}
		return rel, nil
	case WorkflowOriginCharter:
		absRoot, err := filepath.Abs(root)
		if err != nil {
			return wfPath, err
		}
		absWF, err := filepath.Abs(wfPath)
		if err != nil {
			return wfPath, err
		}
		rel, err := filepath.Rel(absRoot, absWF)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", nil
		}
		if err := exec.Command("git", "-C", root, "ls-files", "--error-unmatch", "--", rel).Run(); err != nil {
			return rel, err
		}
		return rel, nil
	default:
		return "", nil
	}
}
