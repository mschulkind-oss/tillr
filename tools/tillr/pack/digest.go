package pack

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
)

// ComputeTreeSHA256Dir computes the deterministic SHA-256 digest of all
// regular files under dir (excluding .git).
func ComputeTreeSHA256Dir(dir string) (string, error) {
	return ComputeTreeSHA256FS(os.DirFS(dir), ".")
}

// ComputeTreeSHA256FS computes the deterministic SHA-256 digest of all regular
// files under root in fsys (excluding .git).
func ComputeTreeSHA256FS(fsys fs.FS, root string) (string, error) {
	var files []string
	err := fs.WalkDir(fsys, root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel := p
		if root != "." {
			rel = strings.TrimPrefix(p, root)
			rel = strings.TrimPrefix(rel, "/")
		}
		if rel == "" || rel == "." {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		files = append(files, path.Clean(rel))
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("walk pack tree: %w", err)
	}

	sort.Strings(files)

	h := sha256.New()
	for _, rel := range files {
		full := rel
		if root != "." {
			full = path.Join(root, rel)
		}
		data, err := fs.ReadFile(fsys, full)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", rel, err)
		}
		fmt.Fprintf(h, "F %s %d\n", rel, len(data))
		h.Write(data)
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
