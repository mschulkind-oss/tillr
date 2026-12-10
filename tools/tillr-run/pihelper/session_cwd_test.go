package pihelper

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureSessionHeaderCwd(t *testing.T) {
	t.Run("rewrites missing cwd and preserves body and mode", func(t *testing.T) {
		dir := t.TempDir()
		fallback := filepath.Join(dir, "current-worktree")
		if err := os.MkdirAll(fallback, 0o755); err != nil {
			t.Fatal(err)
		}
		missing := filepath.Join(dir, ".pool-lanes", "slot-6")
		sessionFile := filepath.Join(dir, "session.jsonl")
		body := `{"type":"message","id":"m1","text":"keep <verbatim> & untouched"}` + "\n"
		initial := `{"type":"session","version":3,"id":"abc","timestamp":"2026-01-01T00:00:00.000Z","cwd":"` + missing + `"}` + "\n" + body
		if err := os.WriteFile(sessionFile, []byte(initial), 0o600); err != nil {
			t.Fatal(err)
		}

		if err := ensureSessionHeaderCwd(sessionFile, fallback); err != nil {
			t.Fatalf("ensureSessionHeaderCwd: %v", err)
		}

		fi, err := os.Stat(sessionFile)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %o, want 0600", fi.Mode().Perm())
		}

		raw, err := os.ReadFile(sessionFile)
		if err != nil {
			t.Fatal(err)
		}
		parts := strings.SplitN(string(raw), "\n", 2)
		if len(parts) != 2 {
			t.Fatalf("unexpected lines: %q", string(raw))
		}
		if parts[1] != body {
			t.Fatalf("body changed:\ngot:  %q\nwant: %q", parts[1], body)
		}
		var hdr map[string]any
		if err := json.Unmarshal([]byte(parts[0]), &hdr); err != nil {
			t.Fatalf("unmarshal header: %v", err)
		}
		if hdr["cwd"] != fallback {
			t.Fatalf("cwd = %v, want %q", hdr["cwd"], fallback)
		}
		if hdr["version"] != float64(3) || hdr["id"] != "abc" || hdr["type"] != "session" {
			t.Fatalf("header metadata changed: %v", hdr)
		}
	})

	t.Run("preserves existing cwd directory untouched", func(t *testing.T) {
		dir := t.TempDir()
		existing := filepath.Join(dir, ".pool-lanes", "slot-1")
		fallback := filepath.Join(dir, "current-worktree")
		if err := os.MkdirAll(existing, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(fallback, 0o755); err != nil {
			t.Fatal(err)
		}
		sessionFile := filepath.Join(dir, "session.jsonl")
		initial := `{"type":"session","version":3,"id":"abc","cwd":"` + existing + `"}` + "\n"
		if err := os.WriteFile(sessionFile, []byte(initial), 0o644); err != nil {
			t.Fatal(err)
		}

		if err := ensureSessionHeaderCwd(sessionFile, fallback); err != nil {
			t.Fatalf("ensureSessionHeaderCwd: %v", err)
		}
		got, err := os.ReadFile(sessionFile)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != initial {
			t.Fatalf("file was modified when cwd exists:\ngot:  %q\nwant: %q", string(got), initial)
		}
	})

	t.Run("rewrites cwd when path is a regular file not a directory", func(t *testing.T) {
		dir := t.TempDir()
		notADir := filepath.Join(dir, "not-a-dir")
		if err := os.WriteFile(notADir, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		fallback := filepath.Join(dir, "current-worktree")
		if err := os.MkdirAll(fallback, 0o755); err != nil {
			t.Fatal(err)
		}
		sessionFile := filepath.Join(dir, "session.jsonl")
		initial := `{"type":"session","id":"abc","cwd":"` + notADir + `"}`
		if err := os.WriteFile(sessionFile, []byte(initial), 0o644); err != nil {
			t.Fatal(err)
		}

		if err := ensureSessionHeaderCwd(sessionFile, fallback); err != nil {
			t.Fatalf("ensureSessionHeaderCwd: %v", err)
		}
		got, err := os.ReadFile(sessionFile)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(string(got), "\n") {
			t.Fatalf("unexpected trailing newline added to single-line file: %q", string(got))
		}
		var hdr map[string]any
		if err := json.Unmarshal(got, &hdr); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if hdr["cwd"] != fallback {
			t.Fatalf("cwd = %v, want %q", hdr["cwd"], fallback)
		}
	})

	t.Run("ignores empty cwd and non-session files", func(t *testing.T) {
		dir := t.TempDir()
		fallback := filepath.Join(dir, "current-worktree")
		for name, content := range map[string]string{
			"no-cwd.jsonl":      `{"type":"session","id":"abc"}` + "\n",
			"non-session.jsonl": `{"type":"message","cwd":"/does/not/exist"}` + "\n",
			"malformed.jsonl":   "not-json\n",
		} {
			p := filepath.Join(dir, name)
			if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := ensureSessionHeaderCwd(p, fallback); err != nil {
				t.Fatalf("%s: unexpected error: %v", name, err)
			}
			got, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != content {
				t.Fatalf("%s: content modified:\ngot:  %q\nwant: %q", name, string(got), content)
			}
		}
	})
}
