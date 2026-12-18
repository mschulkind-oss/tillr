// Package bundle exports and verifies the public Yardstick v1 files.
package bundle

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

const manifestName = "manifest.json"

var publicFiles = []string{
	"README.md", "case.schema.json", "result.schema.json", "metrics.json",
	"examples/savings.case.json", "examples/savings.result.json",
	"examples/regression.case.json", "examples/regression.result.json",
	"examples/incomplete.case.json", "examples/incomplete.result.json",
	"examples/retry.case.json", "examples/retry.result.json",
	"examples/fault.case.json", "examples/fault.result.json",
	"examples/recovery.case.json", "examples/recovery.result.json",
	"examples/partial.case.json", "examples/partial.result.json",
	"examples/identical.case.json", "examples/identical.result.json",
}

type manifest struct {
	Version string            `json:"version"`
	Files   map[string]string `json:"files"`
}

func digestOf(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

// Build creates destDir exclusively and returns the SHA256 of manifest.json.
func Build(srcDir, destDir string) (string, error) {
	src, err := openDir(srcDir)
	if err != nil {
		return "", err
	}
	defer src.Close()
	destDir = filepath.Clean(destDir)
	parent, err := openDir(filepath.Dir(destDir))
	if err != nil {
		return "", err
	}
	defer parent.Close()
	name := filepath.Base(destDir)
	if err := parent.Mkdir(name, 0755); err != nil {
		return "", err
	}
	complete := false
	defer func() {
		if !complete {
			_ = parent.RemoveAll(name)
		}
	}()
	dest, err := parent.OpenRoot(name)
	if err != nil {
		return "", err
	}
	defer dest.Close()
	if err := dest.Mkdir("examples", 0755); err != nil {
		return "", err
	}
	data, err := makeManifest(src, dest)
	if err != nil {
		return "", err
	}
	if err := writeNew(dest, manifestName, data); err != nil {
		return "", err
	}
	complete = true
	return digestOf(data), nil
}

// Verify checks the bundle against a trusted manifest digest from Build.
func Verify(dir, digest string) error {
	root, err := openDir(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	raw, err := readRegular(root, manifestName)
	if err != nil {
		return err
	}
	if digestOf(raw) != digest {
		return fmt.Errorf("manifest SHA256 mismatch")
	}
	// Recompute the canonical bytes without interpreting paths from the bundle.
	want, err := makeManifest(root, nil)
	if err != nil {
		return err
	}
	if !bytes.Equal(raw, want) {
		return fmt.Errorf("manifest does not match public files")
	}
	allowed := map[string]bool{".": true, "examples": true, manifestName: true}
	for _, path := range publicFiles {
		allowed[path] = true
	}
	return fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !allowed[path] {
			return fmt.Errorf("unexpected bundle entry %q", path)
		}
		return nil
	})
}

func openDir(path string) (*os.Root, error) {
	if path == "" {
		return nil, fmt.Errorf("directory path is empty")
	}
	path = filepath.Clean(path)
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%q must be a directory, not a link or file", path)
	}
	return os.OpenRoot(path)
}

// makeManifest hashes only allowlisted files, copying the same bytes when dest is set.
func makeManifest(src, dest *os.Root) ([]byte, error) {
	info, err := src.Lstat("examples")
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("examples must be a directory, not a link or file")
	}
	m := manifest{Version: "1", Files: make(map[string]string)}
	for _, path := range publicFiles {
		data, err := readRegular(src, path)
		if err != nil {
			return nil, err
		}
		m.Files[path] = digestOf(data)
		if dest != nil {
			if err := writeNew(dest, path, data); err != nil {
				return nil, err
			}
		}
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

func readRegular(root *os.Root, path string) ([]byte, error) {
	info, err := root.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%q must be a regular file", path)
	}
	return root.ReadFile(path)
}

func writeNew(root *os.Root, path string, data []byte) error {
	f, err := root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
