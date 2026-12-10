package pihelper

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// ensureSessionHeaderCwd checks the JSONL session header on line 1 of
// sessionFile. When its recorded "cwd" points to a directory that no longer
// exists (for example a garbage-collected pooled worktree slot), it atomically
// rewrites only the header's "cwd" field to fallbackCwd so Pi can open the
// session in non-interactive RPC mode without failing assertSessionCwdExists.
func ensureSessionHeaderCwd(sessionFile, fallbackCwd string) error {
	if sessionFile == "" || fallbackCwd == "" {
		return nil
	}

	f, err := os.Open(sessionFile)
	if err != nil {
		return err
	}
	closed := false
	defer func() {
		if !closed {
			_ = f.Close()
		}
	}()

	fi, err := f.Stat()
	if err != nil {
		return err
	}

	reader := bufio.NewReader(f)
	firstLine, readErr := reader.ReadBytes('\n')
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return readErr
	}
	trimmed := bytes.TrimSpace(firstLine)
	if len(trimmed) == 0 {
		return nil
	}

	var header map[string]any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&header); err != nil {
		// Leave malformed or non-JSON files untouched so Pi reports its own error.
		return nil
	}
	if typ, _ := header["type"].(string); typ != "session" {
		return nil
	}
	storedCwd, _ := header["cwd"].(string)
	if storedCwd == "" || storedCwd == fallbackCwd {
		return nil
	}
	if info, err := os.Stat(storedCwd); err == nil && info.IsDir() {
		return nil
	}

	header["cwd"] = fallbackCwd
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(header); err != nil {
		return err
	}
	outHeader := buf.Bytes()
	if errors.Is(readErr, io.EOF) && !bytes.HasSuffix(firstLine, []byte("\n")) {
		outHeader = bytes.TrimSuffix(outHeader, []byte("\n"))
	}

	tmp, err := os.CreateTemp(filepath.Dir(sessionFile), ".pi-compact-cwd-*")
	if err != nil {
		return fmt.Errorf("rewrite missing session cwd %q in %s: %w", storedCwd, sessionFile, err)
	}
	tmpPath := tmp.Name()
	keepTmp := false
	defer func() {
		if !keepTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(fi.Mode().Perm()); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("rewrite missing session cwd %q in %s: %w", storedCwd, sessionFile, err)
	}
	if _, err := tmp.Write(outHeader); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("rewrite missing session cwd %q in %s: %w", storedCwd, sessionFile, err)
	}
	if !errors.Is(readErr, io.EOF) {
		if _, err := io.Copy(tmp, reader); err != nil {
			_ = tmp.Close()
			return fmt.Errorf("rewrite missing session cwd %q in %s: %w", storedCwd, sessionFile, err)
		}
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("rewrite missing session cwd %q in %s: %w", storedCwd, sessionFile, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("rewrite missing session cwd %q in %s: %w", storedCwd, sessionFile, err)
	}
	if err := f.Close(); err != nil {
		return err
	}
	closed = true

	if err := os.Rename(tmpPath, sessionFile); err != nil {
		return fmt.Errorf("rewrite missing session cwd %q in %s: %w", storedCwd, sessionFile, err)
	}
	keepTmp = true
	return nil
}
