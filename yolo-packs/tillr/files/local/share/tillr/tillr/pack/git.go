package pack

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// materializeRemoteCommit invokes system git to fetch commitSHA from repoURL,
// extracts the pack tree (or subpath within it) into a sibling temp directory
// inside cacheRoot, validates the pack directory and manifest, computes its
// tree_sha256, and atomically renames it into <cacheRoot>/<tree_sha256>.
//
// Only Sync and Lock call this function; Resolve and Check never invoke git.
func materializeRemoteCommit(gitBin, cacheRoot, repoURL, subpath, commitSHA string) (string, string, error) {
	if gitBin == "" {
		gitBin = "git"
	}
	if !hex40Pattern.MatchString(commitSHA) {
		return "", "", fmt.Errorf("invalid commit SHA %q", commitSHA)
	}
	if err := os.MkdirAll(cacheRoot, 0o755); err != nil {
		return "", "", fmt.Errorf("create pack cache root %s: %w", filepath.ToSlash(cacheRoot), err)
	}

	workRoot, err := os.MkdirTemp(cacheRoot, ".tmp-git-*")
	if err != nil {
		return "", "", fmt.Errorf("create temp git dir in %s: %w", filepath.ToSlash(cacheRoot), err)
	}
	defer os.RemoveAll(workRoot)

	repoDir := filepath.Join(workRoot, "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		return "", "", err
	}

	if err := runGit(gitBin, repoDir, "init"); err != nil {
		return "", "", fmt.Errorf("git init: %w", err)
	}
	if err := runGit(gitBin, repoDir, "remote", "add", "origin", repoURL); err != nil {
		return "", "", fmt.Errorf("git remote add: %w", err)
	}

	// Prefer shallow fetch of the exact commit SHA; fall back to full fetch
	// for servers/local bare repos without uploadpack.allowReachableSHA1InWant.
	if err := runGit(gitBin, repoDir, "fetch", "--depth=1", "origin", commitSHA); err != nil {
		if fullErr := runGit(gitBin, repoDir, "fetch", "origin"); fullErr != nil {
			return "", "", fmt.Errorf("git fetch %s (%s): %w (shallow: %v)", repoURL, commitSHA, fullErr, err)
		}
	}
	if err := runGit(gitBin, repoDir, "checkout", "--detach", commitSHA); err != nil {
		return "", "", fmt.Errorf("git checkout %s from %s: %w", commitSHA, repoURL, err)
	}

	srcDir := repoDir
	if subpath != "" {
		srcDir = filepath.Join(repoDir, filepath.FromSlash(subpath))
		info, err := os.Stat(srcDir)
		if err != nil || !info.IsDir() {
			return "", "", fmt.Errorf("subpath %q not found in %s@%s", subpath, repoURL, commitSHA)
		}
	}

	extractDir, err := os.MkdirTemp(cacheRoot, ".tmp-extract-*")
	if err != nil {
		return "", "", fmt.Errorf("create temp extract dir in %s: %w", filepath.ToSlash(cacheRoot), err)
	}
	defer os.RemoveAll(extractDir)

	if err := copyPackTree(srcDir, extractDir); err != nil {
		return "", "", fmt.Errorf("extract %s@%s: %w", repoURL, commitSHA, err)
	}

	if err := ValidatePackDir(extractDir); err != nil {
		return "", "", err
	}
	manifestPath := filepath.Join(extractDir, "pack.toml")
	rawManifest, err := os.ReadFile(manifestPath)
	if err != nil {
		return "", "", fmt.Errorf("read pack.toml in %s@%s: %w", repoURL, commitSHA, err)
	}
	m, err := DecodeManifest(manifestPath, rawManifest)
	if err != nil {
		return "", "", err
	}
	if err := ValidateManifest(manifestPath, m); err != nil {
		return "", "", err
	}

	treeSHA256, err := ComputeTreeSHA256Dir(extractDir)
	if err != nil {
		return "", "", err
	}

	finalDir, err := commitToCache(cacheRoot, extractDir, treeSHA256)
	if err != nil {
		return "", "", err
	}
	return finalDir, treeSHA256, nil
}

func runGit(gitBin, dir string, args ...string) error {
	cmd := exec.Command(gitBin, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
		return err
	}
	return nil
}

func copyPackTree(srcDir, dstDir string) error {
	return filepath.WalkDir(srcDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dstDir, rel), 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		return copyFile(p, filepath.Join(dstDir, rel))
	})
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

	info, err := in.Stat()
	if err != nil {
		return err
	}
	mode := info.Mode().Perm()
	if mode == 0 {
		mode = 0o644
	}

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}
