package definition

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
)

// GitLeanName is the canonical name of the built-in lean Git landing charter, the sole
// embedded Git charter. It is also the declaration a store with none, or a retired
// retired Git-landing one, resolves to.
const GitLeanName = "git-lean"

//go:embed builtin/git-lean/definition.json builtin/git-lean/brief-template.md builtin/git-lean/workflows/*.json
var builtinGitLeanFS embed.FS

var (
	builtinMaterializeMu sync.Mutex
	gitLeanAssetsHash    = computeEmbeddedDirHash(builtinGitLeanFS, "builtin/git-lean")
)

func computeEmbeddedDirHash(fsys embed.FS, root string) string {
	h := sha256.New()
	var paths []string
	_ = fs.WalkDir(fsys, root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		paths = append(paths, p)
		return nil
	})
	sort.Strings(paths)
	for _, p := range paths {
		raw, _ := fsys.ReadFile(p)
		_, _ = fmt.Fprintf(h, "%s\x00%d\x00", p, len(raw))
		_, _ = h.Write(raw)
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// BuiltinNames returns the names of all built-in charters in canonical order.
func BuiltinNames() []string {
	return []string{GitLeanName}
}

// IsBuiltin reports whether name identifies a built-in charter.
func IsBuiltin(name string) bool {
	return name == GitLeanName
}

// GitLean reads the embedded git-lean charter definition anew, so callers cannot
// mutate later reads. It is the fallback definition of a store with no declaration.
func GitLean() (Definition, error) {
	raw, err := builtinGitLeanFS.ReadFile("builtin/git-lean/definition.json")
	if err != nil {
		return Definition{}, fmt.Errorf("embedded %s definition: %w", GitLeanName, err)
	}
	return Read(bytes.NewReader(raw))
}

// BuiltinDefinitionBytes returns a fresh copy of the embedded definition.json bytes
// for a built-in charter name.
func BuiltinDefinitionBytes(name string) ([]byte, bool) {
	switch name {
	case GitLeanName:
		raw, err := builtinGitLeanFS.ReadFile("builtin/git-lean/definition.json")
		if err != nil {
			return nil, false
		}
		return slices.Clone(raw), true
	default:
		return nil, false
	}
}

// BuiltinDefinition reads and validates the embedded definition for a built-in charter name.
func BuiltinDefinition(name string) (Definition, bool, error) {
	raw, ok := BuiltinDefinitionBytes(name)
	if !ok {
		return Definition{}, false, nil
	}
	def, err := Read(bytes.NewReader(raw))
	return def, true, err
}

// BuiltinBriefTemplate returns a fresh copy of the embedded brief-template.md bytes
// for a built-in charter that bundles one (such as git-lean).
func BuiltinBriefTemplate(name string) ([]byte, bool) {
	if name != GitLeanName {
		return nil, false
	}
	raw, err := builtinGitLeanFS.ReadFile("builtin/git-lean/brief-template.md")
	if err != nil {
		return nil, false
	}
	return slices.Clone(raw), true
}

// BuiltinWorkflow returns a fresh copy of the embedded <ref>.json workflow bytes
// for a built-in charter that bundles it.
func BuiltinWorkflow(name, ref string) ([]byte, bool) {
	if name != GitLeanName || ref == "" || strings.Contains(ref, "/") || strings.Contains(ref, "\\") || strings.Contains(ref, "..") {
		return nil, false
	}
	raw, err := builtinGitLeanFS.ReadFile(path.Join("builtin/git-lean/workflows", ref+".json"))
	if err != nil {
		return nil, false
	}
	return slices.Clone(raw), true
}

// BuiltinWorkflowNames returns the sorted workflow refs (without .json) bundled
// with a built-in charter.
func BuiltinWorkflowNames(name string) ([]string, bool) {
	if name != GitLeanName {
		return nil, false
	}
	entries, err := builtinGitLeanFS.ReadDir("builtin/git-lean/workflows")
	if err != nil {
		return nil, false
	}
	var refs []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		refs = append(refs, strings.TrimSuffix(entry.Name(), ".json"))
	}
	sort.Strings(refs)
	return refs, true
}

// BuiltinAssetsDir materializes the embedded charter directory (definition.json,
// brief-template.md, and workflows/*.json) into a deterministic content-addressed
// directory under os.TempDir() so path-based consumers can read regular files with
// zero repository-local files under config/tillr/charters/.
func BuiltinAssetsDir(name string) (string, bool, error) {
	if name != GitLeanName {
		return "", false, nil
	}
	dir := filepath.Join(os.TempDir(), "tillr-builtin-charters", name+"-"+gitLeanAssetsHash)
	builtinMaterializeMu.Lock()
	defer builtinMaterializeMu.Unlock()

	err := fs.WalkDir(builtinGitLeanFS, "builtin/git-lean", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel := strings.TrimPrefix(p, "builtin/git-lean")
		rel = strings.TrimPrefix(rel, "/")
		target := dir
		if rel != "" {
			target = filepath.Join(dir, filepath.FromSlash(rel))
		}
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		want, err := builtinGitLeanFS.ReadFile(p)
		if err != nil {
			return err
		}
		if info, statErr := os.Lstat(target); statErr == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular() && info.Size() == int64(len(want)) {
			if existing, readErr := os.ReadFile(target); readErr == nil && bytes.Equal(existing, want) {
				return nil
			}
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		tmp, err := os.CreateTemp(filepath.Dir(target), ".builtin-*")
		if err != nil {
			return err
		}
		tmpPath := tmp.Name()
		if _, err := tmp.Write(want); err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
			return err
		}
		if err := tmp.Close(); err != nil {
			_ = os.Remove(tmpPath)
			return err
		}
		if err := os.Chmod(tmpPath, 0o644); err != nil {
			_ = os.Remove(tmpPath)
			return err
		}
		if err := os.Rename(tmpPath, target); err != nil {
			_ = os.Remove(tmpPath)
			return err
		}
		return nil
	})
	if err != nil {
		return "", true, fmt.Errorf("materialize built-in charter %q: %w", name, err)
	}
	return dir, true, nil
}

// BuiltinBriefTemplateFile returns a regular-file path to the embedded brief template
// for a built-in charter that bundles one.
func BuiltinBriefTemplateFile(name string) (string, bool, error) {
	if _, ok := BuiltinBriefTemplate(name); !ok {
		return "", false, nil
	}
	dir, ok, err := BuiltinAssetsDir(name)
	if !ok || err != nil {
		return "", ok, err
	}
	return filepath.Join(dir, "brief-template.md"), true, nil
}

// BuiltinWorkflowFile returns a regular-file path to the embedded <ref>.json workflow
// for a built-in charter that bundles it.
func BuiltinWorkflowFile(name, ref string) (string, bool, error) {
	if _, ok := BuiltinWorkflow(name, ref); !ok {
		return "", false, nil
	}
	dir, ok, err := BuiltinAssetsDir(name)
	if !ok || err != nil {
		return "", ok, err
	}
	return filepath.Join(dir, "workflows", ref+".json"), true, nil
}
