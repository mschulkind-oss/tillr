package workflow

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// errLayerEscape marks a path that a layer refuses: an invalid or absolute
// relative path, a symlink that leaves the layer, a dangling symlink, or an
// entry of the wrong kind. Callers fail at once and never try a lower layer.
var errLayerEscape = errors.New("path escapes its layer")

// readLayerFile is the only function in this package that reads bytes from a
// Layer. It returns the bytes and the resolved path that was read.
//
// An error matching fs.ErrNotExist means this layer does not hold rel, so the
// caller may try the next layer. An error matching errLayerEscape means the
// path is refused, so the caller fails at once. Any other error also fails at
// once. When both FS and Root are set, FS is used.
func readLayerFile(layer Layer, rel string) ([]byte, string, error) {
	if !fs.ValidPath(rel) || rel == "." {
		return nil, "", fmt.Errorf("%w: %q", errLayerEscape, rel)
	}
	switch {
	case layer.FS != nil:
		return readFSLayerFile(layer, rel)
	case layer.Root != "":
		return readRootLayerFile(layer, rel)
	default:
		return nil, "", fmt.Errorf("workflow-layer-config: layer %q has neither FS nor Root", layer.Name)
	}
}

// readFSLayerFile refuses every symlink. An fs.FS exposes no real root to
// compare a symlink target against, and fs.ReadFile on an os.DirFS follows
// symlinks out of the tree. Each component is checked before any byte is read.
func readFSLayerFile(layer Layer, rel string) ([]byte, string, error) {
	parts := strings.Split(rel, "/")
	parent := "."
	for i, name := range parts {
		entries, err := fs.ReadDir(layer.FS, parent)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil, "", fmt.Errorf("%s: %w", rel, fs.ErrNotExist)
			}
			// A file system that cannot list a directory is refused, not read unchecked.
			return nil, "", fmt.Errorf("%w: cannot list %q: %v", errLayerEscape, parent, err)
		}
		entry, ok := findDirEntry(entries, name)
		if !ok {
			return nil, "", fmt.Errorf("%s: %w", rel, fs.ErrNotExist)
		}
		mode := entry.Type()
		if mode&fs.ModeSymlink != 0 {
			return nil, "", fmt.Errorf("%w: %q is a symlink", errLayerEscape, rel)
		}
		if i == len(parts)-1 {
			if !mode.IsRegular() {
				return nil, "", fmt.Errorf("%w: %q is not a regular file", errLayerEscape, rel)
			}
		} else if !mode.IsDir() {
			return nil, "", fmt.Errorf("%w: %q is not a directory", errLayerEscape, parent)
		}
		parent = path.Join(parent, name)
	}
	raw, err := fs.ReadFile(layer.FS, rel)
	if err != nil {
		return nil, "", err
	}
	resolved := rel
	if layer.Name != "" {
		resolved = layer.Name + ":" + rel
	}
	return raw, resolved, nil
}

func findDirEntry(entries []fs.DirEntry, name string) (fs.DirEntry, bool) {
	for _, e := range entries {
		if e.Name() == name {
			return e, true
		}
	}
	return nil, false
}

// readRootLayerFile follows a symlink only when its real target stays inside
// the layer root. It checks every component from the root down, so a symlinked
// directory that leaves the root is refused even when the file is absent there.
func readRootLayerFile(layer Layer, rel string) ([]byte, string, error) {
	realRoot, err := filepath.EvalSymlinks(layer.Root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, "", fmt.Errorf("%s: %w", rel, fs.ErrNotExist)
		}
		return nil, "", err
	}
	parts := strings.Split(rel, "/")
	cur := realRoot
	for i, name := range parts {
		candidate := filepath.Join(cur, filepath.FromSlash(name))
		info, err := os.Lstat(candidate)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil, "", fmt.Errorf("%s: %w", rel, fs.ErrNotExist)
			}
			return nil, "", err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			target, err := filepath.EvalSymlinks(candidate)
			if err != nil {
				// A dangling or looping symlink is refused, not treated as missing.
				return nil, "", fmt.Errorf("%w: %q: symlink does not resolve: %v", errLayerEscape, rel, err)
			}
			if !withinRoot(realRoot, target) {
				return nil, "", fmt.Errorf("%w: %q: symlink target leaves the layer", errLayerEscape, rel)
			}
			candidate = target
			info, err = os.Stat(candidate)
			if err != nil {
				return nil, "", fmt.Errorf("%w: %q: %v", errLayerEscape, rel, err)
			}
		}
		if i == len(parts)-1 {
			if !info.Mode().IsRegular() {
				return nil, "", fmt.Errorf("%w: %q is not a regular file", errLayerEscape, rel)
			}
		} else if !info.IsDir() {
			return nil, "", fmt.Errorf("%w: %q is not a directory", errLayerEscape, candidate)
		}
		cur = candidate
	}
	raw, err := os.ReadFile(cur)
	if err != nil {
		return nil, "", err
	}
	return raw, cur, nil
}

// withinRoot reports whether target (already symlink-resolved) lies inside root (also resolved).
func withinRoot(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
