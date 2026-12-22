package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestBlockedByWithEnvDefault(t *testing.T) {
	t.Run("env set adds default", func(t *testing.T) {
		t.Setenv("TILLR_ITEM_ID", "item-lane-1")
		got := blockedByWithEnvDefault(nil, false)
		want := []string{"item-lane-1"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("env set with independent leaves empty", func(t *testing.T) {
		t.Setenv("TILLR_ITEM_ID", "item-lane-1")
		got := blockedByWithEnvDefault(nil, true)
		if len(got) != 0 {
			t.Fatalf("got %v, want empty", got)
		}
	})

	t.Run("env unset leaves empty", func(t *testing.T) {
		t.Setenv("TILLR_ITEM_ID", "")
		got := blockedByWithEnvDefault(nil, false)
		if len(got) != 0 {
			t.Fatalf("got %v, want empty", got)
		}
	})

	t.Run("env set and already in blockedBy does not duplicate", func(t *testing.T) {
		t.Setenv("TILLR_ITEM_ID", "item-lane-1")
		got := blockedByWithEnvDefault([]string{"item-lane-1"}, false)
		want := []string{"item-lane-1"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("env set appends alongside other blockedBy", func(t *testing.T) {
		t.Setenv("TILLR_ITEM_ID", "item-lane-1")
		got := blockedByWithEnvDefault([]string{"item-other-2"}, false)
		want := []string{"item-other-2", "item-lane-1"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
}

func TestRequestDefaultBlockedByFromEnv(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")
	root := filepath.Join(dir, "repo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Seed a parent item that represents the currently running lane item.
	var parentID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:       []byte("Parent lane item.\n"),
			Title:       "Parent lane item",
			Seat:        "build",
			Workflow:    item.SingleWorkerWorkflow,
			Destination: item.Destination{To: "last"},
			At:          time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC),
			By:          "owner",
			Via:         "cli",
		})
		if err != nil {
			return err
		}
		var payload struct {
			ItemID string `json:"item_id"`
		}
		raw, err := json.Marshal(env.Payload)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return err
		}
		parentID = payload.ItemID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if parentID == "" {
		t.Fatal("failed to seed parent item")
	}

	parseBlockedBy := func(t *testing.T, out []byte) []string {
		t.Helper()
		var env struct {
			Payload struct {
				BlockedBy []string `json:"blocked_by"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(out, &env); err != nil {
			t.Fatalf("unmarshal envelope: %v\n%s", err, out)
		}
		return env.Payload.BlockedBy
	}

	// (a) TILLR_ITEM_ID set -> auto-adds blocked_by: [$TILLR_ITEM_ID].
	code, out := RunInProcessWithIO(
		[]string{"request", "--store", dbPath, "--root", root, "--title", "Follow-up with env", "--now", "2026-11-18T10:01:00Z"},
		"Follow-up filed from inside a running lane.\n",
		map[string]string{"TILLR_ITEM_ID": parentID},
		false,
	)
	if code != 0 {
		t.Fatalf("(a) TILLR_ITEM_ID set: exit=%d out=%s", code, out)
	}
	if got, want := parseBlockedBy(t, out), []string{parentID}; !reflect.DeepEqual(got, want) {
		t.Fatalf("(a) blocked_by = %v, want %v", got, want)
	}

	// (b) TILLR_ITEM_ID set + --independent -> leaves blocked_by empty.
	code, out = RunInProcessWithIO(
		[]string{"request", "--store", dbPath, "--root", root, "--title", "Independent follow-up", "--independent", "--now", "2026-11-18T10:02:00Z"},
		"Independent follow-up filed from inside a running lane.\n",
		map[string]string{"TILLR_ITEM_ID": parentID},
		false,
	)
	if code != 0 {
		t.Fatalf("(b) TILLR_ITEM_ID set + --independent: exit=%d out=%s", code, out)
	}
	if got := parseBlockedBy(t, out); len(got) != 0 {
		t.Fatalf("(b) blocked_by = %v, want empty", got)
	}

	// (c) TILLR_ITEM_ID unset -> leaves blocked_by empty.
	code, out = RunInProcessWithIO(
		[]string{"request", "--store", dbPath, "--root", root, "--title", "Follow-up without env", "--now", "2026-11-18T10:03:00Z"},
		"Follow-up filed outside a lane.\n",
		map[string]string{"TILLR_ITEM_ID": ""},
		false,
	)
	if code != 0 {
		t.Fatalf("(c) TILLR_ITEM_ID unset: exit=%d out=%s", code, out)
	}
	if got := parseBlockedBy(t, out); len(got) != 0 {
		t.Fatalf("(c) blocked_by = %v, want empty", got)
	}

	// (d) TILLR_ITEM_ID set + explicit --blocked-by $TILLR_ITEM_ID -> single entry.
	code, out = RunInProcessWithIO(
		[]string{"request", "--store", dbPath, "--root", root, "--title", "Explicit blocked-by", "--blocked-by", parentID, "--now", "2026-11-18T10:04:00Z"},
		"Follow-up with explicit blocked-by matching TILLR_ITEM_ID.\n",
		map[string]string{"TILLR_ITEM_ID": parentID},
		false,
	)
	if code != 0 {
		t.Fatalf("(d) explicit --blocked-by: exit=%d out=%s", code, out)
	}
	if got, want := parseBlockedBy(t, out), []string{parentID}; !reflect.DeepEqual(got, want) {
		t.Fatalf("(d) blocked_by = %v, want %v", got, want)
	}
}

func TestReadRequestBody(t *testing.T) {
	dir := t.TempDir()
	bodyPath := filepath.Join(dir, "body.txt")
	if err := os.WriteFile(bodyPath, []byte("Body from file.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	makeStdinFile := func(t *testing.T, content string) *os.File {
		t.Helper()
		f, err := os.CreateTemp(dir, "stdin-*")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		if _, err := f.WriteString(content); err != nil {
			t.Fatal(err)
		}
		if _, err := f.Seek(0, 0); err != nil {
			t.Fatal(err)
		}
		return f
	}

	t.Run("body flag skips stdin even when TTY", func(t *testing.T) {
		got, err := readRequestBody(nil, "Body from flag.\n", true, "", false, func(*os.File) bool { return true })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if string(got) != "Body from flag.\n" {
			t.Fatalf("got %q, want %q", string(got), "Body from flag.\n")
		}
	})

	t.Run("body-file reads file even when TTY", func(t *testing.T) {
		got, err := readRequestBody(nil, "", false, bodyPath, true, func(*os.File) bool { return true })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if string(got) != "Body from file.\n" {
			t.Fatalf("got %q, want %q", string(got), "Body from file.\n")
		}
	})

	t.Run("body-file dash reads stdin", func(t *testing.T) {
		stdin := makeStdinFile(t, "Body from dash stdin.\n")
		got, err := readRequestBody(stdin, "", false, "-", true, func(*os.File) bool { return false })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if string(got) != "Body from dash stdin.\n" {
			t.Fatalf("got %q, want %q", string(got), "Body from dash stdin.\n")
		}
	})

	t.Run("combining body and body-file returns usage error", func(t *testing.T) {
		_, err := readRequestBody(nil, "inline", true, bodyPath, true, nil)
		if err == nil {
			t.Fatal("expected error combining --body and --body-file")
		}
		if !strings.Contains(err.Error(), "cannot combine --body and --body-file") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("TTY stdin without flags refuses immediately", func(t *testing.T) {
		_, err := readRequestBody(nil, "", false, "", false, func(*os.File) bool { return true })
		if err == nil {
			t.Fatal("expected TTY refusal error")
		}
		for _, want := range []string{"--body", "--body-file", "stdin"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("error %q missing %q", err.Error(), want)
			}
		}
	})

	t.Run("non-TTY stdin reads normally", func(t *testing.T) {
		stdin := makeStdinFile(t, "Piped stdin body.\n")
		got, err := readRequestBody(stdin, "", false, "", false, func(*os.File) bool { return false })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if string(got) != "Piped stdin body.\n" {
			t.Fatalf("got %q, want %q", string(got), "Piped stdin body.\n")
		}
	})
}

func TestRequestBodyFlagsAndHelpAndTTYRefusal(t *testing.T) {
	t.Setenv("TILLR_ITEM_ID", "")
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")
	root := filepath.Join(dir, "repo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	// 1. --body files the request with exact body words.
	code, out := RunInProcessWithIO(
		[]string{"request", "--store", dbPath, "--root", root, "--title", "Inline body request", "--body", "Exact inline body.\n", "--now", "2026-11-18T11:00:00Z"},
		"",
		nil,
		false,
	)
	if code != 0 {
		t.Fatalf("--body exit=%d out=%s", code, out)
	}
	var bodyEnv struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(out, &bodyEnv); err != nil {
		t.Fatalf("unmarshal --body output: %v\n%s", err, out)
	}
	s, err = store.Open(ctx, dbPath, false)
	if err != nil {
		t.Fatal(err)
	}
	var words []byte
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var rErr error
		words, rErr = item.RequestWords(r, bodyEnv.ID)
		return rErr
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	if string(words) != "Exact inline body.\n" {
		t.Fatalf("--body stored %q, want %q", string(words), "Exact inline body.\n")
	}

	// 2. --body-file files the request with the file's contents.
	bodyFile := filepath.Join(dir, "req-body.md")
	if err := os.WriteFile(bodyFile, []byte("Body loaded from file.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out = RunInProcessWithIO(
		[]string{"request", "--store", dbPath, "--root", root, "--title", "File body request", "--body-file", bodyFile, "--now", "2026-11-18T11:01:00Z"},
		"",
		nil,
		false,
	)
	if code != 0 {
		t.Fatalf("--body-file exit=%d out=%s", code, out)
	}
	var fileEnv struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(out, &fileEnv); err != nil {
		t.Fatalf("unmarshal --body-file output: %v\n%s", err, out)
	}
	s, err = store.Open(ctx, dbPath, false)
	if err != nil {
		t.Fatal(err)
	}
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var rErr error
		words, rErr = item.RequestWords(r, fileEnv.ID)
		return rErr
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	if string(words) != "Body loaded from file.\n" {
		t.Fatalf("--body-file stored %q, want %q", string(words), "Body loaded from file.\n")
	}

	// 3. --help documents --body, --body-file, and standard input.
	code, out = RunInProcessWithIO([]string{"request", "--help"}, "", nil, true)
	if code != 0 {
		t.Fatalf("--help exit=%d out=%s", code, out)
	}
	helpText := string(out)
	for _, want := range []string{"--body", "--body-file", "standard input"} {
		if !strings.Contains(helpText, want) {
			t.Fatalf("--help output missing %q:\n%s", want, helpText)
		}
	}

	// 4. TTY stdin without --body / --body-file refuses immediately.
	orig := stdinIsTerminal
	stdinIsTerminal = func(*os.File) bool { return true }
	t.Cleanup(func() { stdinIsTerminal = orig })

	code, out = RunInProcessWithIO(
		[]string{"request", "--store", dbPath, "--root", root, "--title", "TTY hang check", "--now", "2026-11-18T11:02:00Z"},
		"",
		nil,
		true,
	)
	if code == 0 {
		t.Fatalf("expected non-zero exit on TTY stdin refusal, got 0: %s", out)
	}
	if !strings.Contains(string(out), "--body") {
		t.Fatalf("expected TTY refusal hint mentioning --body, got: %s", out)
	}
	if code != 2 {
		t.Fatalf("TTY refusal exit=%d, want 2: %s", code, out)
	}
	wantHint := "pipe body on stdin, pass --body/--body-file, or redirect </dev/null"
	if !strings.Contains(string(out), wantHint) {
		t.Fatalf("TTY refusal hint missing %q: %s", wantHint, out)
	}
}

func TestRequestEmptyBodyFlags(t *testing.T) {
	t.Setenv("TILLR_ITEM_ID", "")
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")
	root := filepath.Join(dir, "repo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	// Explicit empty --body-file "" refuses with exit 2 and never reads stdin.
	orig := stdinIsTerminal
	stdinIsTerminal = func(*os.File) bool { return false }
	t.Cleanup(func() { stdinIsTerminal = orig })
	code, out := RunInProcessWithIO(
		[]string{"request", "--store", dbPath, "--root", root, "--title", "Empty file", "--body-file", "", "--now", "2026-11-18T11:03:00Z"},
		"Stdin body that must not be read.\n",
		nil,
		true,
	)
	if code != 2 {
		t.Fatalf("--body-file \"\" exit=%d, want 2: %s", code, out)
	}
	if !strings.Contains(string(out), "--body-file requires a non-empty file path") {
		t.Fatalf("--body-file \"\" missing hint: %s", out)
	}

	// Explicit empty --body "" routes to words-empty and does not fall back to stdin.
	code, out = RunInProcessWithIO(
		[]string{"request", "--store", dbPath, "--root", root, "--title", "Empty body", "--body", "", "--now", "2026-11-18T11:04:00Z"},
		"Stdin body that must not be read.\n",
		nil,
		true,
	)
	if code == 0 {
		t.Fatalf("--body \"\" filed a request: %s", out)
	}
	if !strings.Contains(string(out), "words-empty") {
		t.Fatalf("--body \"\" expected words-empty rejection: %s", out)
	}
}

func TestRequestBodyMutualExclusionExit2(t *testing.T) {
	t.Setenv("TILLR_ITEM_ID", "")
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")
	root := filepath.Join(dir, "repo")
	bodyFile := filepath.Join(dir, "b.txt")
	if err := os.WriteFile(bodyFile, []byte("File body.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out := RunInProcessWithIO(
		[]string{"request", "--store", dbPath, "--root", root, "--title", "Both", "--body", "x", "--body-file", bodyFile},
		"",
		nil,
		true,
	)
	if code != 2 {
		t.Fatalf("--body with --body-file exit=%d, want 2: %s", code, out)
	}
	if !strings.Contains(string(out), "cannot combine --body and --body-file") {
		t.Fatalf("mutual exclusion message missing: %s", out)
	}
}

func TestStdinIsTerminalDevNullIsNotTTY(t *testing.T) {
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Skipf("no %s: %v", os.DevNull, err)
	}
	defer devNull.Close()
	if isTerminalFile(devNull) {
		t.Fatalf("%s reported as a terminal", os.DevNull)
	}
	if isTerminalFile(nil) {
		t.Fatal("nil file reported as a terminal")
	}
}
