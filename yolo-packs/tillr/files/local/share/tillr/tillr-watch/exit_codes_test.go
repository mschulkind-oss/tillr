package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// The exit-code contract, asserted for every code in both backends: 0 success or
// pending notices, 1 quiet timeout or lint findings, 2 usage, 3 incompatible
// schema or a store failure that stopped wait, 4 missing rules or external I/O,
// 5 a bug.

// exitBackend is one way to run the faces: a --store fixture or a --state file.
type exitBackend struct {
	name string
	// target is the backend flags; rules is the rules directory.
	target []string
	rules  string
	// fire makes one alert pending, as the backend's own fixture does.
	fire func()
}

func exitBackends(t *testing.T) []exitBackend {
	t.Helper()
	s, storeRules := fixture(t, false)
	storeBackend := exitBackend{
		name:   "store",
		target: []string{"--store", s.Path(), "--rules", storeRules, "--no-shipped-rules"},
		rules:  storeRules,
		fire: func() {
			fact(t, s, `{"item_id":"item-a"}`)
			fact(t, s, `{"item_id":"item-a"}`)
		},
	}
	src := useStateSource(t)
	dir := t.TempDir()
	stateRulesDir := stateRules(t, dir)
	state := filepath.Join(dir, "watch.db")
	stateBackend := exitBackend{
		name:   "state",
		target: []string{"--state", state, "--rules", stateRulesDir},
		rules:  stateRulesDir,
		fire:   func() { src.add("test.failed", "pkg-a") },
	}
	return []exitBackend{storeBackend, stateBackend}
}

// runExit runs one command with a bounded context and answers its code and stderr.
func runExit(t *testing.T, hooks *waitTestHooks, args ...string) (int, string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	var out, errOut bytes.Buffer
	code := runWithWaitHooks(ctx, args, &out, &errOut, nil, hooks)
	return code, out.String(), errOut.String()
}

func TestExitCodesAcrossBackends(t *testing.T) {
	for _, b := range exitBackends(t) {
		t.Run(b.name, func(t *testing.T) {
			with := func(face ...string) []string { return append(append([]string(nil), face...), b.target...) }

			// 1: a quiet wait --timeout has no pending notice and no decision to report.
			if code, out, _ := runExit(t, nil, with("eval", "--once")...); code != record.ExitOK {
				t.Fatalf("eval --once: %d %q", code, out)
			}
			if code, out, _ := runExit(t, nil, with("wait", "--timeout", "30ms")...); code != record.ExitNegative || !strings.Contains(out, "timed out with no pending notices") {
				t.Fatalf("quiet wait: code=%d out=%q, want %d", code, out, record.ExitNegative)
			}

			// 0: wait that emits pending notices.
			b.fire()
			if code, out, errOut := runExit(t, nil, with("eval", "--once")...); code != record.ExitOK {
				t.Fatalf("eval --once after fire: %d %q %q", code, out, errOut)
			}
			if code, out, errOut := runExit(t, nil, with("wait", "--timeout", "5s")...); code != record.ExitOK || !strings.Contains(out, "WATCH_NOTICE 1 pending") {
				t.Fatalf("wait with a pending notice: code=%d out=%q err=%q, want %d", code, out, errOut, record.ExitOK)
			}

			// 2: usage errors.
			for _, bad := range [][]string{
				with("eval"), // missing --once
				with("seen"), // missing --through
				with("wait", "--follow", "--timeout", "1s"), // conflicting flags
				with("wait", "--timeout", "-1s"),
				with("wait", "--bogus-flag"),
				with("ack", "alrt-none"),                       // missing --by
				{"wait", "--store", "a.db", "--state", "b.db"}, // both backends
				{"wait"}, // neither backend
				{"nosuchface"},
			} {
				if code, _, errOut := runExit(t, nil, bad...); code != record.ExitUsage || errOut == "" {
					t.Fatalf("%v: code=%d stderr=%q, want %d", bad, code, errOut, record.ExitUsage)
				}
			}
			if code, _, errOut := runExit(t, nil, with("settle", "alrt-none", "--by", "x", "--outcome", "fix-rule", "--item", "I-1")...); code != record.ExitUsage {
				t.Fatalf("settle of an unknown episode: code=%d stderr=%q, want %d", code, errOut, record.ExitUsage)
			}

			// 4: a rules path that is not there.
			missing := filepath.Join(t.TempDir(), "no-such-rules")
			for _, face := range [][]string{{"eval", "--once"}, {"status"}, {"wait", "--timeout", "30ms"}} {
				args := append(append([]string(nil), face...), b.target...)
				for i, a := range args {
					if a == "--rules" {
						args[i+1] = missing
					}
				}
				if code, _, errOut := runExit(t, nil, args...); code != record.ExitExternal || errOut == "" {
					t.Fatalf("%v with missing rules: code=%d stderr=%q, want %d", face, code, errOut, record.ExitExternal)
				}
			}

			// 3: a store failure that stops wait.
			stop := &waitTestHooks{onEvaluate: func() error { return errors.New("injected store failure") }}
			if code, _, errOut := runExit(t, stop, with("wait", "--timeout", "5s")...); code != record.ExitIncompatible || !strings.Contains(errOut, "alerts are not being delivered") {
				t.Fatalf("wait on a store failure: code=%d stderr=%q, want %d", code, errOut, record.ExitIncompatible)
			}

			// 5: a bug is not an outcome.
			bug := &waitTestHooks{onEvaluate: func() error { panic("injected bug") }}
			if code, _, errOut := runExit(t, bug, with("wait", "--timeout", "5s")...); code != record.ExitInternal || !strings.Contains(errOut, "internal error") {
				t.Fatalf("wait on a panic: code=%d stderr=%q, want %d", code, errOut, record.ExitInternal)
			}
		})
	}
}

// incompatibleBackends answers, per backend, flags naming a database recorded at a
// schema version this watcher does not read.
func incompatibleBackends(t *testing.T) map[string][]string {
	t.Helper()
	broken, rules := fixture(t, false)
	if err := broken.WriteTx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES (?, 0)`, store.SchemaVersion+1)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	useStateSource(t)
	dir := t.TempDir()
	stateRulesDir := stateRules(t, dir)
	bad := filepath.Join(dir, "incompatible.db")
	mustCLI(t, "eval", "--once", "--state", bad, "--rules", stateRulesDir)
	u := url.URL{Scheme: "file", Path: bad}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), `UPDATE watch_meta SET value = ? WHERE key = 'schema_version'`, "999"); err != nil {
		t.Fatal(err)
	}
	return map[string][]string{
		"store": {"--store", broken.Path(), "--rules", rules, "--no-shipped-rules"},
		"state": {"--state", bad, "--rules", stateRulesDir},
	}
}

func TestExitCodeIncompatibleSchema(t *testing.T) {
	for name, target := range incompatibleBackends(t) {
		t.Run(name, func(t *testing.T) {
			// A --store status reads without migrating, so it is not refused.
			faces := [][]string{{"eval", "--once"}, {"wait", "--timeout", "30ms"}, {"seen", "--through", "1"}}
			if name == "state" {
				faces = append(faces, []string{"status"})
			}
			for _, face := range faces {
				args := append(append([]string(nil), face...), target...)
				if face[0] == "seen" {
					args = append(append([]string(nil), face...), target[:2]...)
				}
				if code, out, errOut := runExit(t, nil, args...); code != record.ExitIncompatible || errOut == "" {
					t.Fatalf("%v: code=%d stdout=%q stderr=%q, want %d", face, code, out, errOut, record.ExitIncompatible)
				}
			}
		})
	}
}

func TestExitCodeLintFindingsAndCleanLint(t *testing.T) {
	dir := t.TempDir()
	rulesDir := filepath.Join(dir, "config", "tillr", "watch")
	if err := os.MkdirAll(rulesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runExit(t, nil, "lint", dir, "--no-shipped-rules"); code != record.ExitOK {
		t.Fatalf("clean lint: code=%d stderr=%q, want %d", code, errOut, record.ExitOK)
	}
	bad := `[[rule]]
id = "bad_rule"
scope = "core"
severity = "warning"
[rule.reads]
events = ["not.a.real.event"]
[rule.when]
group_by = "item_id"
pattern = "count_in_window"
threshold = 2
window = "1h"
[rule.guidance]
summary = ""
check = []
do = []
[rule.delivery]
receiver = "drain:build"
`
	if err := os.WriteFile(filepath.Join(rulesDir, "bad.toml"), []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := runExit(t, nil, "lint", dir, "--no-shipped-rules"); code != record.ExitNegative || out == "" {
		t.Fatalf("lint findings: code=%d stdout=%q, want %d", code, out, record.ExitNegative)
	}
	if code, _, _ := runExit(t, nil, "lint", dir, "--bogus"); code != record.ExitUsage {
		t.Fatalf("lint with a bad flag: code=%d, want %d", code, record.ExitUsage)
	}
}

func TestProbeSchemaRelativeStorePath(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	relStore := filepath.Join(".tillr", "state.db")
	s, err := store.Open(t.Context(), relStore, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES (?, 0)`, store.SchemaVersion+1)
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	err = probeSchema(backend{path: relStore})
	var incompat *incompatibleSchemaError
	if !errors.As(err, &incompat) {
		t.Fatalf("probeSchema(%q) = %v, want *incompatibleSchemaError", relStore, err)
	}
}
