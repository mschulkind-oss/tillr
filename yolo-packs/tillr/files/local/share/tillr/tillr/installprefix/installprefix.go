// Package installprefix assembles the standard tillr <prefix> tree: the eleven compiled
// programs under <prefix>/bin and their read-only sidecar files under <prefix>/share/tillr.
// One builder serves `just install` and any later release archive, so the two never diverge.
package installprefix

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/mschulkind-oss/tillr/packmirror"
)

// Program is one compiled executable: the Go module under tools/ that builds it and the
// name it takes in <prefix>/bin.
type Program struct {
	Name   string
	Module string
}

// Programs lists the eleven executables, in install order. The dispatcher named tillr is
// built from the tillr-cli module; the shared tillr module is a library, not a program.
var Programs = []Program{
	{"tillr", "tillr-cli"},
	{"tillr-drain", "tillr-drain"},
	{"tillr-gate", "tillr-gate"},
	{"tillr-item", "tillr-item"},
	{"tillr-land", "tillr-land"},
	{"tillr-loop", "tillr-loop"},
	{"tillr-run", "tillr-run"},
	{"tillr-store", "tillr-store"},
	{"tillr-trace", "tillr-trace"},
	{"tillr-view", "tillr-view"},
	{"tillr-watch", "tillr-watch"},
}

const (
	shareRel         = "share/tillr"
	manifestRel      = "share/tillr/INSTALL_MANIFEST"
	supportRevRel    = "share/tillr/tillr/buildstamp/support-revision"
	viewDistIndexRel = "tools/tillr-view/web/dist/index.html"
	supportRevVar    = "github.com/mschulkind-oss/tillr/buildstamp.supportRevision"
)

// Options say what to install and from where.
type Options struct {
	// Root is the tillr source checkout.
	Root string
	// Prefix is the install prefix; a leading "~/" is the user's home directory.
	Prefix string
	// Programs overrides the executables to build; nil builds all of Programs.
	Programs []Program
	// Stdout receives progress lines; nil discards them.
	Stdout io.Writer
}

// ExpandPrefix resolves a leading "~" to the home directory. A relative prefix is refused:
// `just install` runs the installer from tools/tillr, so "relative" would not mean what
// the person typing it meant.
func ExpandPrefix(prefix string) (string, error) {
	if prefix == "" {
		return "", errors.New("install prefix is empty")
	}
	if prefix == "~" || strings.HasPrefix(prefix, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("expand %s: %w", prefix, err)
		}
		prefix = filepath.Join(home, strings.TrimPrefix(prefix, "~"))
	}
	if !filepath.IsAbs(prefix) {
		return "", fmt.Errorf("install prefix %q must be absolute or start with ~/", prefix)
	}
	return filepath.Clean(prefix), nil
}

// Install builds every program and assembles the prefix. The whole tree is staged inside the
// prefix first; the share tree and then each binary are renamed into place only after every
// build and copy succeeded, so a failed build leaves an existing install untouched.
func Install(opts Options) error {
	out := opts.Stdout
	if out == nil {
		out = io.Discard
	}
	root, err := filepath.Abs(opts.Root)
	if err != nil {
		return err
	}
	prefix, err := ExpandPrefix(opts.Prefix)
	if err != nil {
		return err
	}
	programs := opts.Programs
	if programs == nil {
		programs = Programs
	}
	revision, err := packmirror.ComputeSupportRevision(root)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(prefix, 0o755); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(prefix, ".tillr-install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)

	binStage := filepath.Join(stage, "bin")
	if err := os.MkdirAll(binStage, 0o755); err != nil {
		return err
	}
	if err := buildAll(root, programs, revision, binStage, out); err != nil {
		return err
	}

	shareStage := filepath.Join(stage, "share", "tillr")
	if err := stageShare(root, shareStage, revision); err != nil {
		return err
	}
	if err := writeManifest(stage, programs); err != nil {
		return err
	}

	// The share tree swaps in as one rename; the old one is renamed aside first.
	shareDir := filepath.Join(prefix, filepath.FromSlash(shareRel))
	if err := os.MkdirAll(filepath.Dir(shareDir), 0o755); err != nil {
		return err
	}
	old := filepath.Join(stage, "old-share")
	if err := os.Rename(shareDir, old); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Rename(shareStage, shareDir); err != nil {
		_ = os.Rename(old, shareDir)
		return err
	}
	binDir := filepath.Join(prefix, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return err
	}
	for _, program := range programs {
		if err := os.Rename(filepath.Join(binStage, program.Name), filepath.Join(binDir, program.Name)); err != nil {
			return err
		}
		fmt.Fprintf(out, "install-prefix: %s\n", filepath.Join(binDir, program.Name))
	}
	fmt.Fprintf(out, "install-prefix: %s\n", shareDir)
	return nil
}

func buildAll(root string, programs []Program, revision, binStage string, out io.Writer) error {
	if len(programs) == 0 {
		return nil
	}
	workers := 4
	if len(programs) < workers {
		workers = len(programs)
	}
	type buildResult struct {
		log string
		err error
	}
	results := make([]buildResult, len(programs))
	jobs := make(chan int, len(programs))
	for i := range programs {
		jobs <- i
	}
	close(jobs)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				var buf bytes.Buffer
				p := programs[idx]
				err := build(root, p, revision, filepath.Join(binStage, p.Name), &buf)
				results[idx] = buildResult{log: buf.String(), err: err}
			}
		}()
	}
	wg.Wait()
	for _, res := range results {
		if res.log != "" {
			_, _ = io.WriteString(out, res.log)
		}
		if res.err != nil {
			return res.err
		}
	}
	return nil
}

func build(root string, program Program, revision, output string, out io.Writer) error {
	moduleDir := filepath.Join(root, "tools", program.Module)
	args := []string{"build", "-buildvcs=true", "-trimpath"}
	if program.Module == "tillr-view" {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(viewDistIndexRel))); err == nil {
			args = append(args, "-tags", "observatory")
		} else {
			fmt.Fprintf(out, "install-prefix: %s carries no front end (%s is absent); pass --web-dist to its serve face for external assets\n", program.Name, viewDistIndexRel)
		}
	}
	// Stamping the revision into each binary makes it equal the sidecar file by construction.
	args = append(args, "-ldflags", "-X "+supportRevVar+"="+revision, "-o", output, ".")
	cmd := exec.Command("go", args...)
	cmd.Dir = moduleDir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if combined, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("build %s: %w\n%s", program.Name, err, bytes.TrimSpace(combined))
	}
	return nil
}

// stageShare writes every sidecar file under dir, the future <prefix>/share/tillr.
func stageShare(root, dir, revision string) error {
	if err := writeFile(filepath.Join(dir, "tillr", "buildstamp", "support-revision"), []byte(revision+"\n"), 0o644); err != nil {
		return err
	}
	workflows, err := filepath.Glob(filepath.Join(root, "config", "tillr", "workflows", "*.json"))
	if err != nil {
		return err
	}
	if len(workflows) == 0 {
		return errors.New("no workflow definitions under config/tillr/workflows")
	}
	for _, src := range workflows {
		if err := copyFile(src, filepath.Join(dir, "workflows", filepath.Base(src))); err != nil {
			return err
		}
	}
	if err := copyBackends(root, dir); err != nil {
		return err
	}
	for _, pair := range [][2]string{
		{"tools/tillr-trace/bash-shim.sh", "tillr-trace/bash-shim.sh"},
		{"config/tillr/backend-policy.json", "examples/backend-policy.json"},
		{"yolo-packs/tillr/skills/tillr-operating/SKILL.md", "skills/tillr-operating/SKILL.md"},
		{"yolo-packs/tillr/skills/tillr-designs/SKILL.md", "skills/tillr-designs/SKILL.md"},
	} {
		if err := copyFile(filepath.Join(root, filepath.FromSlash(pair[0])), filepath.Join(dir, filepath.FromSlash(pair[1]))); err != nil {
			return err
		}
	}
	return nil
}

// copyBackends copies tools/tillr-run/backends with the same filter the support revision
// hashes (no READMEs, no testdata), so the shipped set is the hashed set.
func copyBackends(root, dir string) error {
	srcRoot := filepath.Join(root, "tools", "tillr-run", "backends")
	return filepath.WalkDir(srcRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return fs.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		logical, ok := packmirror.SupportFileLogicalPath(rel)
		if !ok {
			return nil
		}
		return copyFile(path, filepath.Join(dir, filepath.FromSlash(logical)))
	})
}

// writeManifest lists every file of the staged tree, prefix-relative and sorted, one per
// line, the manifest itself included.
func writeManifest(stage string, programs []Program) error {
	files := []string{manifestRel}
	for _, program := range programs {
		files = append(files, "bin/"+program.Name)
	}
	shareRoot := filepath.Join(stage, "share", "tillr")
	err := filepath.WalkDir(shareRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(stage, path)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(files)
	var text strings.Builder
	for i, f := range files {
		if i > 0 && f == files[i-1] {
			continue
		}
		text.WriteString(f + "\n")
	}
	return writeFile(filepath.Join(stage, filepath.FromSlash(manifestRel)), []byte(text.String()), 0o644)
}

func writeFile(path string, data []byte, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, mode)
}

// copyFile copies src to dst keeping the executable bits.
func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	mode := fs.FileMode(0o644)
	if info.Mode()&0o111 != 0 {
		mode = 0o755
	}
	return writeFile(dst, data, mode)
}
