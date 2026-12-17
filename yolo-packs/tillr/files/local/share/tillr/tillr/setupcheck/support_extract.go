package setupcheck

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr/buildstamp"
)

// extractEmbeddedSupport unpacks this binary's embedded support archive into
// <cacheHome>/tillr/support/<digest>, where <digest> is the support revision without its
// sha256: prefix. An extraction that already holds this revision is reused. The archive is
// unpacked into a sibling temporary directory and renamed into place, so a partly written
// tree is never visible under the revision's name.
func extractEmbeddedSupport(cacheHome string) (string, error) {
	rev := buildstamp.SupportRevision()
	digest, ok := strings.CutPrefix(rev, "sha256:")
	if !ok || digest == "" {
		return "", fmt.Errorf("binary carries no sha256 support revision (%q)", rev)
	}
	dir := filepath.Join(cacheHome, "tillr", "support", digest)
	if extractedSupportMatches(dir, rev) {
		return dir, nil
	}
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", fmt.Errorf("create support cache %s: %w", parent, err)
	}
	tmp, err := os.MkdirTemp(parent, ".extract-")
	if err != nil {
		return "", fmt.Errorf("create support extraction dir in %s: %w", parent, err)
	}
	defer os.RemoveAll(tmp)
	if err := unpackSupportArchive(buildstamp.SupportArchive(), tmp); err != nil {
		return "", err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dir); err != nil {
		if extractedSupportMatches(dir, rev) {
			return dir, nil
		}
		return "", fmt.Errorf("install embedded support files at %s: %w", dir, err)
	}
	return dir, nil
}

// extractedSupportMatches reports whether dir holds an install root recording rev.
func extractedSupportMatches(dir, rev string) bool {
	data, err := os.ReadFile(filepath.Join(dir, "tillr", "buildstamp", "support-revision"))
	return err == nil && strings.TrimSpace(string(data)) == rev
}

// unpackSupportArchive writes the regular files of a gzip tar archive under dest. Entry
// names must be clean relative paths. Files keep their executable bit.
func unpackSupportArchive(archive []byte, dest string) error {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return fmt.Errorf("read embedded support archive: %w", err)
	}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read embedded support archive: %w", err)
		}
		name := hdr.Name
		if hdr.Typeflag != tar.TypeReg {
			return fmt.Errorf("embedded support archive entry %q is not a regular file", name)
		}
		if name == "" || path.IsAbs(name) || path.Clean(name) != name || strings.HasPrefix(name, "../") {
			return fmt.Errorf("embedded support archive entry %q escapes its root", name)
		}
		target := filepath.Join(dest, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return fmt.Errorf("extract %s: %w", name, err)
		}
		mode := fs.FileMode(0o644)
		if hdr.Mode&0o111 != 0 {
			mode = 0o755
		}
		if err := writeSupportFile(target, tr, mode); err != nil {
			return fmt.Errorf("extract %s: %w", name, err)
		}
	}
}

func writeSupportFile(target string, body io.Reader, mode fs.FileMode) error {
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, body); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Chmod(target, mode)
}
