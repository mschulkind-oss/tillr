package setupcheck

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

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

// ResolvedCharter describes how a repository's [charter] settings resolve.
type ResolvedCharter struct {
	Configured     bool
	Builtin        bool
	Name           string
	CharterDir     string
	DefinitionPath string
	WorkflowsDir   string
}

// ResolveCharter resolves a repository's [charter] settings against local files first,
// falling back to embedded built-in charters (such as git-lean) when no local directory
// exists under config/tillr/charters/<name>.
func ResolveCharter(root string, cfg settings.Settings) (ResolvedCharter, error) {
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
		if !filepath.IsAbs(resolved) {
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
			Name:           name,
			CharterDir:     charterDir,
			DefinitionPath: definitionPath,
			WorkflowsDir:   resolveWF(charterDir),
		}, nil
	}

	localDir := filepath.Join(root, "config", "tillr", "charters", filepath.FromSlash(name))
	localDef := filepath.Join(localDir, "definition.json")
	if root != "" {
		if _, err := os.Stat(localDir); err == nil {
			return ResolvedCharter{
				Configured:     true,
				Builtin:        false,
				Name:           name,
				CharterDir:     localDir,
				DefinitionPath: localDef,
				WorkflowsDir:   resolveWF(localDir),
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
			Name:           name,
			CharterDir:     dir,
			DefinitionPath: defPath,
			WorkflowsDir:   resolveWF(dir),
		}, nil
	}

	return ResolvedCharter{
		Configured:     true,
		Builtin:        false,
		Name:           name,
		CharterDir:     localDir,
		DefinitionPath: localDef,
		WorkflowsDir:   resolveWF(localDir),
	}, nil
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
	if err != nil || strings.TrimSpace(def.BriefTemplate) == "" {
		return "", false, nil
	}
	tpl := def.BriefTemplate
	if !filepath.IsAbs(tpl) {
		tpl = filepath.Join(root, filepath.FromSlash(tpl))
	}
	if info, statErr := os.Stat(tpl); statErr == nil && info.Mode().IsRegular() {
		return tpl, true, nil
	}
	if definition.IsBuiltin(def.Name) {
		return definition.BuiltinBriefTemplateFile(def.Name)
	}
	return "", false, nil
}

// ResolveCharterWorkflowFile checks the repository's configured or built-in charter
// workflows directory for <ref>.json. It returns found=false when no charter workflows
// directory is configured or when <ref>.json does not exist there.
func ResolveCharterWorkflowFile(root, ref string) (string, WorkflowOrigin, bool, error) {
	if !workflowRefShape.MatchString(ref) {
		return "", "", false, fmt.Errorf("workflow-reference: %q", ref)
	}
	if root == "" {
		return "", "", false, nil
	}
	cfg, err := settings.Read(root)
	if err != nil {
		return "", "", false, nil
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
	origin := WorkflowOriginCharter
	if res.Builtin && strings.TrimSpace(cfg.CharterWorkflowsDir) == "" {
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
