package main_test

// The drain's contract with the repository roller (tools/tillr-roll): the faces the roller
// runs in place of opening the store, the records they print, and the names both programs
// type (docs/design/tillr-utility-contracts/tillr-roll.md, RI-51 to RI-54).

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/restart"
	"github.com/mschulkind-oss/tillr-roll/roll"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func publishFixtureBuild(t *testing.T, path, role, revision string) {
	t.Helper()
	fact := restart.BuildFact{Role: role, Revision: revision, Digest: strings.Repeat(string(role[0]), 64), PID: 1, At: time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)}
	if err := restart.PublishBuild(context.Background(), path, fact); err != nil {
		t.Fatal(err)
	}
}

// build-facts answers the newest build of each role as one array, ordered by role.
func TestContractBuildFactsFace(t *testing.T) {
	path := filepath.Join(scratch(t, "build-facts"), "state.db")
	const rev = "0123456789abcdef0123456789abcdef01234567"
	publishFixtureBuild(t, path, "view", rev)
	publishFixtureBuild(t, path, "drain", "ffffffffffffffffffffffffffffffffffffffff")
	publishFixtureBuild(t, path, "drain", rev)
	code, out := invoke(t, "build-facts", "--store", path)
	if code != record.ExitOK {
		t.Fatalf("build-facts exit %d:\n%s", code, out)
	}
	checkContractFile(t, "build-facts/facts.json", out)

	code, out = invoke(t, "build-facts", "--store", filepath.Join(filepath.Dir(path), "missing.db"))
	if code == record.ExitOK {
		t.Fatalf("build-facts of a missing store exited 0:\n%s", out)
	}
}

// roll-failed writes the one drain.roll-failed event; the mover is the operator only for the
// store check; a store that cannot be opened is a nonzero exit, never a created store.
func TestContractRollFailedFace(t *testing.T) {
	dir := scratch(t, "roll-failed")
	path := filepath.Join(dir, "state.db")
	publishFixtureBuild(t, path, "drain", "0123456789abcdef0123456789abcdef01234567")
	const commit = "0123456789abcdef0123456789abcdef01234567"
	payloadOf := func(step string) string {
		t.Helper()
		code, out := invoke(t, "roll-failed", "--store", path, "--commit", commit, "--step", step, "--detail", "schema  mismatch\nat 3")
		if code != record.ExitOK {
			t.Fatalf("roll-failed exit %d:\n%s", code, out)
		}
		s, err := store.OpenRead(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		var payload, objectID string
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			return r.QueryRow(`SELECT payload, object_id FROM events WHERE kind = 'drain.roll-failed' ORDER BY seq DESC LIMIT 1`).Scan(&payload, &objectID)
		}); err != nil {
			t.Fatal(err)
		}
		if objectID != commit {
			t.Fatalf("object_id = %q, want %q", objectID, commit)
		}
		return payload
	}
	checkContractFile(t, "roll-failed/store-check.json", []byte(payloadOf("store check")+"\n"))
	checkContractFile(t, "roll-failed/build.json", []byte(payloadOf("build tillr-view")+"\n"))

	missing := filepath.Join(dir, "missing.db")
	if code, out := invoke(t, "roll-failed", "--store", missing, "--commit", commit, "--step", "test"); code == record.ExitOK {
		t.Fatalf("roll-failed on a missing store exited 0:\n%s", out)
	}
	if _, err := os.Stat(missing); err == nil {
		t.Fatal("roll-failed created a store")
	}
}

// restart --wait --json prints the restart package's Answer record; the roller reads its
// answer field. The examples are that record, built here.
func TestContractRestartAnswerRecords(t *testing.T) {
	at := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	for rel, answer := range map[string]restart.Answer{
		"restart/answer-restarted.json": {RequestID: "restart-drain-1", Role: restart.RoleDrain, Answer: restart.AnswerRestarted, FromBuild: "0123456789ab", ToBuild: "fedcba987654", ToDigest: strings.Repeat("c", 64), At: at},
		"restart/answer-refused.json":   {RequestID: "restart-drain-2", Role: restart.RoleDrain, Answer: restart.AnswerRefused, FromBuild: "0123456789ab", ToBuild: "0123456789ab", Detail: "the staged build failed its check", At: at},
	} {
		body, err := json.Marshal(answer)
		if err != nil {
			t.Fatal(err)
		}
		checkContractFile(t, rel, append(body, '\n'))
	}
}

// The names the roller and the drain both type, and the exit codes the roller copies.
func TestContractRollPlacesAndExitCodes(t *testing.T) {
	checkContractFile(t, "names/roll-places.txt", nameSet([]string{
		roll.Rolled, roll.WatchRetire, roll.SchemaStage + "<digest>", "roll.json",
		"<store>.roll-alarm.json", "<store>.roll-side-duty-alarm.json",
	}))
	if roll.ExitIncompatible != record.ExitIncompatible || roll.ExitUsage != record.ExitUsage {
		t.Fatalf("the roller copies exit codes %d and %d; the library has %d and %d", roll.ExitIncompatible, roll.ExitUsage, record.ExitIncompatible, record.ExitUsage)
	}

	// The staged directory and roll.json the roller writes are the ones the drain finds.
	dir := scratch(t, "roll-places")
	stage, live := filepath.Join(dir, "stage"), filepath.Join(dir, "bin")
	for _, d := range []string{stage, live} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range roll.Modules {
		n := "tillr-" + name
		if name == "cli" {
			n = "tillr"
		}
		for _, d := range []string{stage, live} {
			if err := os.WriteFile(filepath.Join(d, n), []byte("x"+n), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	digest, err := roll.Digest(filepath.Join(stage, "tillr-drain"))
	if err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(dir, "state.db")
	pending, err := roll.StageSchemaRoll(stage, live, "abc123", storePath)
	if err != nil {
		t.Fatal(err)
	}
	if want := storelog.SchemaRollDir(filepath.Join(live, "tillr-drain"), digest); pending != want {
		t.Fatalf("roller staged %s, the drain looks in %s", pending, want)
	}
	got, err := storelog.ReadSchemaRoll(pending)
	if err != nil || got.Commit != "abc123" || got.Store != storePath {
		t.Fatalf("ReadSchemaRoll = %+v, %v", got, err)
	}

	// The fallback files the roller leaves beside an unrecordable store are the ones the
	// drain's alarms package reads back.
	refuse := &roll.Deps{Stderr: os.Stderr, Run: func([]string, roll.RunOpts) (roll.CmdResult, error) {
		return roll.CmdResult{}, &roll.ExitError{ExitCode: 1}
	}}
	roll.RecordFailure(refuse, storePath, "abc123", "store check", "schema mismatch")
	if a, err := alarms.ReadStoreRollFallback(storePath); err != nil || a == nil {
		t.Fatalf("ReadStoreRollFallback = %v, %v; the roller's roll-alarm file was not read", a, err)
	}
	roll.RecordFailure(refuse, storePath, "abc123", "test", "go test failed")
	if a, err := alarms.ReadSideDutyFallbacks(storePath); err != nil || len(a) != 1 {
		t.Fatalf("ReadSideDutyFallbacks = %v, %v; the roller's side-duty file was not read", a, err)
	}
}
