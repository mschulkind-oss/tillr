package competition

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// The bounds a bundle is held to before anything is hashed.
const (
	// ManifestName is the manifest file every bundle carries at its top level.
	ManifestName = "entry.json"
	// MaxFiles is the most regular files one bundle may hold.
	MaxFiles = 256
	// MaxFileBytes is the largest single file, 2 MiB.
	MaxFileBytes = 2 << 20
	// MaxTotalBytes is the largest sum of file sizes, 16 MiB.
	MaxTotalBytes = 16 << 20
)

// Entry is the content of a bundle's entry.json manifest.
type Entry struct {
	Title      string `json:"title"`
	Summary    string `json:"summary"`
	Entrypoint string `json:"entrypoint"`
}

// BundleFile is one regular file of a bundle with its content digest.
type BundleFile struct {
	Rel    string
	SHA256 string
	Size   int64
}

// Bundle is a validated bundle directory.
type Bundle struct {
	Entry  Entry
	Files  []BundleFile // sorted by Rel
	SHA256 string       // canonical digest, see Digest
}

// Digest is the SHA-256 over the sorted records <relpath>\0<file-sha256>\n, one per file.
func Digest(files []BundleFile) string {
	sorted := append([]BundleFile(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Rel < sorted[j].Rel })
	h := sha256.New()
	for _, f := range sorted {
		h.Write([]byte(f.Rel + "\x00" + f.SHA256 + "\n"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// CheckBundle validates the bundle directory at dir and computes its digest. It walks with
// os.Lstat, so a symlink or special file is refused rather than followed.
func CheckBundle(dir string) (Bundle, error) {
	var b Bundle
	info, err := os.Lstat(dir)
	if err != nil {
		return b, fmt.Errorf("bundle directory is missing: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return b, errors.New("bundle is not a directory")
	}
	var total int64
	var walk func(abs, rel string) error
	walk = func(abs, rel string) error {
		entries, err := os.ReadDir(abs)
		if err != nil {
			return err
		}
		for _, e := range entries {
			name := e.Name()
			if name == ".." || name == "." || strings.ContainsAny(name, "\x00\n") {
				return fmt.Errorf("unsafe path segment %q", name)
			}
			childRel := name
			if rel != "" {
				childRel = rel + "/" + name
			}
			childAbs := filepath.Join(abs, name)
			fi, err := os.Lstat(childAbs)
			if err != nil {
				return err
			}
			switch {
			case fi.Mode()&os.ModeSymlink != 0:
				return fmt.Errorf("%s is a symlink", childRel)
			case fi.IsDir():
				if err := walk(childAbs, childRel); err != nil {
					return err
				}
			case fi.Mode().IsRegular():
				if len(b.Files)+1 > MaxFiles {
					return fmt.Errorf("more than %d files", MaxFiles)
				}
				if fi.Size() > MaxFileBytes {
					return fmt.Errorf("%s is %d bytes, over %d", childRel, fi.Size(), MaxFileBytes)
				}
				total += fi.Size()
				if total > MaxTotalBytes {
					return fmt.Errorf("total size is over %d bytes", MaxTotalBytes)
				}
				raw, err := os.ReadFile(childAbs)
				if err != nil {
					return err
				}
				sum := sha256.Sum256(raw)
				b.Files = append(b.Files, BundleFile{Rel: childRel, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(raw))})
			default:
				return fmt.Errorf("%s is a special file", childRel)
			}
		}
		return nil
	}
	if err := walk(dir, ""); err != nil {
		return Bundle{}, err
	}
	sort.Slice(b.Files, func(i, j int) bool { return b.Files[i].Rel < b.Files[j].Rel })
	raw, err := os.ReadFile(filepath.Join(dir, ManifestName))
	if err != nil {
		return Bundle{}, fmt.Errorf("%s is missing: %w", ManifestName, err)
	}
	if err := json.Unmarshal(raw, &b.Entry); err != nil {
		return Bundle{}, fmt.Errorf("%s is not valid json: %w", ManifestName, err)
	}
	if strings.TrimSpace(b.Entry.Title) == "" || strings.TrimSpace(b.Entry.Summary) == "" {
		return Bundle{}, fmt.Errorf("%s needs a non-empty title and summary", ManifestName)
	}
	ep := b.Entry.Entrypoint
	if ep == "" || path.IsAbs(ep) || path.Clean(ep) != ep || ep == "." || ep == ".." || strings.HasPrefix(ep, "../") || strings.Contains(ep, "\\") {
		return Bundle{}, fmt.Errorf("%s entrypoint %q is not a clean relative path inside the bundle", ManifestName, ep)
	}
	found := false
	for _, f := range b.Files {
		if f.Rel == ep {
			found = true
			break
		}
	}
	if !found {
		return Bundle{}, fmt.Errorf("%s entrypoint %q is not a regular file in the bundle", ManifestName, ep)
	}
	b.SHA256 = Digest(b.Files)
	return b, nil
}

// VerifyBundle checks the bundle at dir against a recorded digest and answers its entry.json
// content. It returns fs.ErrNotExist when the directory is gone.
func VerifyBundle(dir, want string) (Bundle, []byte, error) {
	b, err := CheckBundle(dir)
	if err != nil {
		if _, statErr := os.Lstat(dir); errors.Is(statErr, fs.ErrNotExist) {
			return Bundle{}, nil, fs.ErrNotExist
		}
		return Bundle{}, nil, err
	}
	if want != "" && b.SHA256 != want {
		return b, nil, errors.New("bundle differs from the recorded sha256")
	}
	raw, err := os.ReadFile(filepath.Join(dir, ManifestName))
	return b, raw, err
}
