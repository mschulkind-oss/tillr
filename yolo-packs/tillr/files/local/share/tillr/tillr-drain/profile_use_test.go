package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-drain/presence"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func useProfileDoc(t *testing.T, root, extra string) string {
	t.Helper()
	adapter := filepath.Join(root, "adapter")
	if _, err := os.Stat(adapter); os.IsNotExist(err) {
		if err := os.WriteFile(adapter, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	capPath := filepath.Join(root, "ending-capability")
	if _, err := os.Stat(capPath); os.IsNotExist(err) {
		if err := os.WriteFile(capPath, []byte("footer\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return `{` + extra + `"default_backend":"b","seats":{"build":"b"},` +
		`"backends":{"b":{"adapter":"` + adapter + `","model":"m1","effort":"low"}}}`
}

func captureProfileUse(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	rOut, wOut, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	rErr, wErr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = wOut, wErr
	code := profileFace(args)
	_ = wOut.Close()
	_ = wErr.Close()
	os.Stdout, os.Stderr = oldOut, oldErr
	var outBuf, errBuf [8192]byte
	nOut, _ := rOut.Read(outBuf[:])
	nErr, _ := rErr.Read(errBuf[:])
	_ = rOut.Close()
	_ = rErr.Close()
	return code, string(outBuf[:nOut]), string(errBuf[:nErr])
}

func readRuntimeSeatProfileJSON(t *testing.T, storePath string) (string, int) {
	t.Helper()
	ctx := context.Background()
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var val string
	var events int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key='seat_profile'`).Scan(&val); err != nil {
			return err
		}
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='drain.config-changed'`).Scan(&events)
	}); err != nil {
		t.Fatal(err)
	}
	return val, events
}

func TestProfileUseSingleListFileAndRefusals(t *testing.T) {
	root, cfg := rungFixture(t)
	// The fixture root is a plain directory: discovery must not reach an enclosing repository.
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(root))
	storePath := filepath.Join(root, ".tillr", "state.db")
	writeCfg(t, cfg, "backend-policy.alpha.json", useProfileDoc(t, root, `"summary":"alpha",`))
	writeCfg(t, cfg, "backend-policy.beta.json", useProfileDoc(t, root, `"summary":"beta",`))
	writeCfg(t, cfg, "backend-policy.held.json", useProfileDoc(t, root, `"hold":{"reason":"wait for owner","depends_on":["OQ-DSP1"]},`))
	writeCfg(t, cfg, "backend-policy.ex.json", useProfileDoc(t, root, `"example":true,`))
	writeCfg(t, cfg, "backend-policy.bad.json", `{"default_backend":"missing","backends":{}}`)
	writeCfg(t, cfg, "backend-policy.noadapter.json", `{"default_backend":"b","seats":{"build":"b"},"backends":{"b":{"adapter":"/no/such/adapter","model":"m"}}}`)

	// 1. Held refusal before any state.db exists must exit 2 and not create state.db.
	code, _, stderr := captureProfileUse(t, "use", "--root", root, "held")
	if code != 2 {
		t.Fatalf("held code = %d, want 2 (stderr=%q)", code, stderr)
	}
	if !strings.Contains(stderr, "wait for owner") || !strings.Contains(stderr, "OQ-DSP1") || !strings.Contains(stderr, "active profile remains:") {
		t.Fatalf("held stderr = %q", stderr)
	}
	if _, err := os.Stat(storePath); !os.IsNotExist(err) {
		t.Fatalf("held profile use must not create %s", storePath)
	}

	// 2. Example, invalid, and missing-adapter profiles refuse with exit 2 without writing state.db.
	for _, bad := range []string{"ex", "bad", "noadapter", "nosuch"} {
		code, _, stderr := captureProfileUse(t, "use", "--root", root, bad)
		if code != 2 {
			t.Fatalf("%s code = %d, want 2 (stderr=%q)", bad, code, stderr)
		}
		if _, err := os.Stat(storePath); !os.IsNotExist(err) {
			t.Fatalf("%s must not create %s", bad, storePath)
		}
	}

	// 3. Single profile stores {"profile":"alpha"} with no path, appends drain.config-changed.
	code, stdout, stderr := captureProfileUse(t, "use", "--root", root, "alpha")
	if code != 0 {
		t.Fatalf("alpha code = %d, stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "alpha") || !strings.Contains(stdout, "no live loop") {
		t.Fatalf("alpha stdout = %q", stdout)
	}
	raw, evCount := readRuntimeSeatProfileJSON(t, storePath)
	if raw != `{"profile":"alpha"}` || evCount != 1 {
		t.Fatalf("got seat_profile=%s events=%d", raw, evCount)
	}

	// 4. Held refusal after alpha is active leaves alpha untouched in state.db.
	code, _, stderr = captureProfileUse(t, "use", "--root", root, "held")
	if code != 2 || !strings.Contains(stderr, "active profile remains: alpha") {
		t.Fatalf("held after alpha: code=%d stderr=%q", code, stderr)
	}
	raw, evCount = readRuntimeSeatProfileJSON(t, storePath)
	if raw != `{"profile":"alpha"}` || evCount != 1 {
		t.Fatalf("held mutated state.db: seat_profile=%s events=%d", raw, evCount)
	}

	// 5. Ordered list stores {"profiles":["beta","alpha"]} with no path.
	code, stdout, stderr = captureProfileUse(t, "use", "--root", root, "beta", "alpha")
	if code != 0 {
		t.Fatalf("list code = %d, stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "alpha -> beta,alpha") {
		t.Fatalf("list stdout = %q", stdout)
	}
	raw, evCount = readRuntimeSeatProfileJSON(t, storePath)
	if raw != `{"profiles":["beta","alpha"]}` || evCount != 2 {
		t.Fatalf("got seat_profile=%s events=%d", raw, evCount)
	}

	// 6. --file resolves relative path to clean absolute path and stores {"profile":"","path":"..."}.
	custom := filepath.Join(root, "custom.json")
	if err := os.WriteFile(custom, []byte(useProfileDoc(t, root, "")), 0o644); err != nil {
		t.Fatal(err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(wd, custom)
	if err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = captureProfileUse(t, "use", "--root", root, "--file", rel)
	if code != 0 {
		t.Fatalf("--file code = %d, stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, custom) {
		t.Fatalf("--file stdout = %q, want %s", stdout, custom)
	}
	raw, evCount = readRuntimeSeatProfileJSON(t, storePath)
	wantFileJSON, _ := json.Marshal(struct {
		Profile string `json:"profile"`
		Path    string `json:"path"`
	}{Profile: "", Path: custom})
	if raw != string(wantFileJSON) || evCount != 3 {
		t.Fatalf("got seat_profile=%s want=%s events=%d", raw, string(wantFileJSON), evCount)
	}

	// 7. Live loop detection via presence reports next-pass application.
	owner, err := presence.CurrentOwner()
	if err != nil {
		t.Fatal(err)
	}
	ownerRaw, _ := json.Marshal(owner)
	s, err := store.Open(context.Background(), storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at, loop_owner) VALUES ('live-1', 1, 1, ?, ?)`,
			time.Now().Add(time.Minute).UnixMilli(), string(ownerRaw))
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()
	code, stdout, stderr = captureProfileUse(t, "use", "--root", root, "alpha")
	if code != 0 || !strings.Contains(stdout, "live loop detected; will apply on the next pass") {
		t.Fatalf("live loop detection: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestSeatProfileStartupPrecedence(t *testing.T) {
	root, cfg := rungFixture(t)
	storePath := filepath.Join(root, ".tillr", "state.db")
	writeCfg(t, cfg, "backend-policy.op.json", profileDoc(""))
	writeCfg(t, cfg, "backend-policy.cli.json", profileDoc(""))
	writeCfg(t, cfg, "backend-policy.toml.json", profileDoc(""))
	writeCfg(t, cfg, "backend-policy.env.json", profileDoc(""))

	if _, _, err := drain.SaveSeatProfile(context.Background(), storePath, policy.SeatProfileSelection{Profile: "op"}); err != nil {
		t.Fatal(err)
	}
	s := settings.Settings{}
	s.Drain.Profile = "toml"
	t.Setenv("TILLR_DRAIN_PROFILE", "env")

	// 1. Fresh start with explicit --profile wins over seat_profile.
	_, names, _, src, _, _, err := resolvePolicyAndProfileOptionsWithStore(root, storePath, false, map[string]bool{"profile": true}, "", "cli", "", s)
	if err != nil || src != sourceOption || len(names) != 1 || names[0] != "cli" {
		t.Fatalf("fresh explicit CLI: src=%q names=%v err=%v", src, names, err)
	}

	// 2. Unflagged start: seat_profile outranks .tillr.toml, TILLR_DRAIN_*, drain.json, sole-profile.
	_, names, _, src, _, skipped, err := resolvePolicyAndProfileOptionsWithStore(root, storePath, false, map[string]bool{}, "", "", "", s)
	if err != nil || src != sourceOperator || len(names) != 1 || names[0] != "op" || len(skipped) != 1 {
		t.Fatalf("unflagged start: src=%q names=%v skipped=%v err=%v", src, names, skipped, err)
	}

	// 3. In-place exec restart (TILLR_RESTART_REQUEST set): seat_profile outranks inherited boot argv.
	_, names, _, src, _, _, err = resolvePolicyAndProfileOptionsWithStore(root, storePath, true, map[string]bool{"profile": true}, "", "cli", "", s)
	if err != nil || src != sourceOperator || len(names) != 1 || names[0] != "op" {
		t.Fatalf("in-place restart: src=%q names=%v err=%v", src, names, err)
	}
}

// A row cleared by `config --reset policy` must not come back from inherited boot
// argv on an in-place restart that still names the old option.
func TestClearedSeatProfileDoesNotResurrectBootOptionOnRestart(t *testing.T) {
	root, cfg := rungFixture(t)
	storePath := filepath.Join(root, ".tillr", "state.db")
	writeCfg(t, cfg, "backend-policy.cli.json", profileDoc(""))
	writeCfg(t, cfg, "backend-policy.toml.json", profileDoc(""))

	if _, _, err := drain.SaveSeatProfile(context.Background(), storePath, policy.SeatProfileSelection{Profile: "cli"}); err != nil {
		t.Fatal(err)
	}
	if _, err := runtimeconfig.Reset(context.Background(), storePath, runtimeconfig.Groups["policy"], "whale", time.Now().UTC(), false); err != nil {
		t.Fatal(err)
	}
	s := settings.Settings{}
	s.Drain.Profile = "toml"

	_, names, _, src, _, _, err := resolvePolicyAndProfileOptionsWithStore(root, storePath, true, map[string]bool{"profile": true}, "", "cli", "", s)
	if err != nil || src == sourceOption || len(names) != 1 || names[0] != "toml" {
		t.Fatalf("in-place restart after clear: src=%q names=%v err=%v, want lower rung toml", src, names, err)
	}
}
