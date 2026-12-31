// Package ephemeraltag marks ephemeral tillr directories (caches, pool lanes,
// worktree parents, and scratch directories) so backup tools such as restic skip
// them cleanly without relying on brittle path-pattern excludes.
package ephemeraltag

import (
	"os"
	"path/filepath"
	"strings"
)

// CacheDirTagHeader is the Cache Directory Tagging Standard header recognized
// by `restic --exclude-caches`, `tar --exclude-caches`, and similar tools.
const CacheDirTagHeader = "Signature: 8a477f597d28d172789f06886806bc55\n# This file is a cache directory tag created by tillr.\n"

// NoBackupFile is the marker filename recognized by `restic --exclude-if-present .nobackup`.
const NoBackupFile = ".nobackup"

// CacheDirTagFile is the standard cache directory tag filename.
const CacheDirTagFile = "CACHEDIR.TAG"

// MarkNoBackup ensures an empty .nobackup marker exists in dir (best-effort).
func MarkNoBackup(dir string) {
	writeMarker(dir, NoBackupFile, "")
}

// MarkCacheDir ensures a standard CACHEDIR.TAG marker exists in dir (best-effort).
func MarkCacheDir(dir string) {
	writeMarker(dir, CacheDirTagFile, CacheDirTagHeader)
}

func writeMarker(dir, name, content string) {
	dir = strings.TrimSpace(dir)
	if dir == "" || isInsideGitWorktree(dir) {
		return
	}
	path := filepath.Join(dir, name)
	if _, err := os.Stat(path); err == nil {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	if content != "" {
		_, _ = f.WriteString(content)
	}
	_ = f.Close()
}

// isInsideGitWorktree reports whether dir is inside a git checkout/worktree
// (not under an ephemeral .tillr, .yolo, .pool-lanes, or .caches parent root).
func isInsideGitWorktree(dir string) bool {
	cur := filepath.Clean(dir)
	for {
		switch filepath.Base(cur) {
		case ".tillr", ".yolo", ".pool-lanes", ".caches":
			return false
		}
		if _, err := os.Stat(filepath.Join(cur, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}
