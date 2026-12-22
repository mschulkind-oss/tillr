// Package storepath resolves the default --store of the tillr operator faces. An
// explicit --store is always authoritative. When it is omitted, the store is the
// repository's .tillr/state.db, where the repository is the main checkout: the parent of
// the git common directory, so a linked worktree answers the main checkout's store.
package storepath

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Expected returns the store path a repository root answers.
func Expected(root string) string {
	return filepath.Join(root, ".tillr", "state.db")
}

// Repository answers the main checkout root of the repository holding start (""
// means the working directory). ok is false outside any git repository.
func Repository(start string) (root string, ok bool, err error) {
	if start == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", false, err
		}
		start = wd
	}
	dir, err := filepath.Abs(start)
	if err != nil {
		return "", false, err
	}
	common, ok, err := git(dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || !ok {
		return "", false, err
	}
	if filepath.Base(common) == ".git" {
		return filepath.Dir(common), true, nil
	}
	top, ok, err := git(dir, "rev-parse", "--show-toplevel")
	if err != nil || !ok {
		return "", false, err
	}
	return top, true, nil
}

// git runs one read-only git query in dir. ok is false when git answers that dir is not
// inside a repository; any other failure is an error.
func git(dir string, args ...string) (string, bool, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = withoutGitOverrides(os.Environ())
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return "", false, nil
		}
		return "", false, err
	}
	return strings.TrimSpace(string(out)), true, nil
}

// withoutGitOverrides drops the environment variables that would point git at a
// repository other than the one holding the directory.
func withoutGitOverrides(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR":
			continue
		}
		out = append(out, kv)
	}
	return out
}

// Resolve answers the repository's store for a start directory ("" means the working
// directory). store is Expected(root) when that store exists or the repository has a
// .tillr.toml; it is empty otherwise. root is the repository's main checkout, or empty
// when start is outside any repository.
func Resolve(start string) (store, root string, err error) {
	root, ok, err := Repository(start)
	if err != nil || !ok {
		return "", "", err
	}
	if exists(Expected(root)) || exists(filepath.Join(root, ".tillr.toml")) {
		return Expected(root), root, nil
	}
	return "", root, nil
}

// apply fills an empty "store" flag of a parsed flag set with the repository store,
// starting from the "root" flag when the face has one (else the working directory). It
// sets the flag's value without marking it explicitly set, so a face's own settings
// (a repository's drain.store) still see the flag as defaulted. It answers the flag's
// value after the attempt, the start directory, and the repository root found.
func apply(fs *flag.FlagSet) (value, start, root string, err error) {
	store := fs.Lookup("store")
	if store == nil {
		return "", "", "", nil
	}
	if v := store.Value.String(); v != "" {
		return v, "", "", nil
	}
	if r := fs.Lookup("root"); r != nil {
		start = r.Value.String()
		if start == "" && explicit(fs, "root") {
			// An explicitly empty --root names no repository: nothing is discovered.
			return "", "", "", nil
		}
	}
	if named, ok, err := namedRoot(start); err != nil {
		return "", start, "", err
	} else if ok {
		// A --root that holds its own store (or .tillr.toml) names that repository, even
		// when an enclosing repository would answer discovery differently.
		if err := store.Value.Set(Expected(named)); err != nil {
			return "", start, named, err
		}
		return Expected(named), start, named, nil
	}
	path, root, err := Resolve(start)
	if err != nil {
		return "", start, "", err
	}
	if path == "" {
		return "", start, root, nil
	}
	if err := store.Value.Set(path); err != nil {
		return "", start, root, err
	}
	return path, start, root, nil
}

// Default fills an empty "store" flag when the repository has one and otherwise leaves
// the flag empty, for faces whose own code answers the store when it is missing.
func Default(fs *flag.FlagSet) error {
	_, _, _, err := apply(fs)
	return err
}

// Require is Default for faces that cannot run without a store. When the flag stays
// empty it refuses, naming the expected store path, or the lack of a repository.
func Require(fs *flag.FlagSet) error {
	if fs.Lookup("store") == nil {
		return nil
	}
	path, start, root, err := apply(fs)
	if err != nil {
		return err
	}
	if path != "" {
		return nil
	}
	if root == "" {
		where := start
		if where == "" {
			where = "the working directory"
		}
		return fmt.Errorf("no --store given and %s is not inside a git repository, so no repository .tillr/state.db is expected; pass --store <path>", where)
	}
	return fmt.Errorf("no --store given and no store found; expected %s; pass --store <path>", Expected(root))
}

// namedRoot answers the absolute directory start when it holds the repository's own
// store or .tillr.toml, so a root that names a repository is not overridden by an
// enclosing one. ok is false for an empty start or a directory without either.
func namedRoot(start string) (string, bool, error) {
	if start == "" {
		return "", false, nil
	}
	dir, err := filepath.Abs(start)
	if err != nil {
		return "", false, err
	}
	if exists(Expected(dir)) || exists(filepath.Join(dir, ".tillr.toml")) {
		return dir, true, nil
	}
	return "", false, nil
}

// explicit answers whether a flag was set on the command line.
func explicit(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})
	return set
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
