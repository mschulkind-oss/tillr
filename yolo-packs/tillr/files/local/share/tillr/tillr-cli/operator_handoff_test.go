package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

var (
	handoffBinsOnce sync.Once
	handoffTillrBin string
	handoffBinsErr  error
)

func buildHandoffBins(t *testing.T) string {
	t.Helper()
	handoffBinsOnce.Do(func() {
		binDir, err := os.MkdirTemp(os.Getenv("TILLR_CLI_TEST_SHARED_ROOT"), "tillr-handoff-bins-*")
		if err != nil {
			handoffBinsErr = err
			return
		}
		tillrBin := filepath.Join(binDir, "tillr")
		watchBin := filepath.Join(binDir, "tillr-watch")
		if out, err := exec.Command("go", "build", "-o", tillrBin, ".").CombinedOutput(); err != nil {
			handoffBinsErr = err
			_ = out
			return
		}
		if out, err := exec.Command("go", "build", "-C", filepath.Join("..", "tillr-watch"), "-o", watchBin, ".").CombinedOutput(); err != nil {
			handoffBinsErr = err
			_ = out
			return
		}
		handoffTillrBin = tillrBin
	})
	if handoffBinsErr != nil {
		t.Fatalf("build handoff binaries: %v", handoffBinsErr)
	}
	return handoffTillrBin
}

func TestFreshWhaleHandoffEndToEnd(t *testing.T) {
	t.Parallel()
	tillrBin := buildHandoffBins(t)

	repo, _ := initBriefGitRepo(t)
	tillrDir := filepath.Join(repo, ".tillr")
	if err := os.MkdirAll(tillrDir, 0o755); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(tillrDir, "state.db")
	seedEmptyBriefStore(t, storePath)

	rulesDir := t.TempDir()
	escalateRule := `[[rule]]
id = "handoff-escalate-test"
scope = "core"
severity = "high"

[rule.reads]
events = ["drain.store-busy"]

[rule.when]
group_by = "global"
pattern = "predicate_match"
window = "1h"
match = 'event.kind == "drain.store-busy"'

[rule.guidance]
summary = "Handoff test store-busy observed."
check = ["Inspect the store-busy event."]
do = ["Clear the fault after verifying."]

[rule.delivery]
remediation = "escalate"
receiver = "operator-session"
`
	if err := os.WriteFile(filepath.Join(rulesDir, "handoff.toml"), []byte(escalateRule), 0o644); err != nil {
		t.Fatal(err)
	}

	runCLI := func(args ...string) (string, error) {
		cmd := exec.Command(tillrBin, args...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	// 1. Fresh whale reads the versioned operating contract.
	contractOut, err := runCLI("operator", "contract", "--json")
	if err != nil {
		t.Fatalf("tillr operator contract --json failed: %v\n%s", err, contractOut)
	}
	var contract struct {
		ContractVersion int               `json:"contract_version"`
		TriageOrder     []json.RawMessage `json:"triage_order"`
	}
	if err := json.Unmarshal([]byte(contractOut), &contract); err != nil {
		t.Fatalf("unmarshal contract: %v\n%s", err, contractOut)
	}
	if contract.ContractVersion != 1 || len(contract.TriageOrder) != 6 {
		t.Fatalf("unexpected contract: %+v", contract)
	}

	// 2. Fresh whale reads initial briefing.
	briefOut, err := runCLI("operator", "brief", "--json", "--root", repo, "--store", storePath, "--rules", rulesDir)
	if err != nil {
		t.Fatalf("tillr operator brief --json failed: %v\n%s", err, briefOut)
	}
	var brief operatorBrief
	if err := json.Unmarshal([]byte(briefOut), &brief); err != nil {
		t.Fatalf("unmarshal brief: %v\n%s", err, briefOut)
	}
	if brief.SchemaVersion != 1 || !brief.Loop.StoreHealthy || brief.Alerts.LiveUnsettledCount != 0 {
		t.Fatalf("unexpected initial brief: %+v", brief)
	}

	// 3. Quiet wait times out cleanly (exit 1) when no alerts are pending.
	quietOut, err := runCLI("watch", "wait", "--store", storePath, "--rules", rulesDir, "--root", repo, "--no-shipped-rules", "--owner", "operator-session", "--timeout", "150ms", "--no-notify")
	if err == nil || !strings.Contains(quietOut, "timed out with no pending notices") {
		t.Fatalf("expected quiet tillr watch wait timeout, got err=%v\n%s", err, quietOut)
	}

	// 4. Emit a store-busy event; tillr watch wait wakes operator-session and brief reflects the alert.
	s, err := store.Open(context.Background(), storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{
			Kind:       "drain.store-busy",
			ObjectType: "session",
			ObjectID:   ptrStr("sess-handoff"),
			At:         time.Now().UTC(),
			Payload:    []byte(`{"detail":"handoff test store busy"}`),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	wakeOut, err := runCLI("watch", "wait", "--store", storePath, "--rules", rulesDir, "--root", repo, "--no-shipped-rules", "--owner", "operator-session", "--timeout", "2s", "--no-notify")
	if err != nil {
		t.Fatalf("wake tillr watch wait failed: %v\n%s", err, wakeOut)
	}
	if !strings.Contains(wakeOut, "handoff-escalate-test") {
		t.Fatalf("expected watch wait output to name handoff-escalate-test, got:\n%s", wakeOut)
	}

	briefAfterOut, err := runCLI("operator", "brief", "--json", "--root", repo, "--store", storePath, "--rules", rulesDir)
	if err != nil {
		t.Fatalf("post-wake tillr operator brief --json failed: %v\n%s", err, briefAfterOut)
	}
	var briefAfter operatorBrief
	if err := json.Unmarshal([]byte(briefAfterOut), &briefAfter); err != nil {
		t.Fatalf("unmarshal post-wake brief: %v\n%s", err, briefAfterOut)
	}
	if briefAfter.Alerts.LiveUnsettledCount != 1 || len(briefAfter.Alerts.Escalated) != 1 || briefAfter.Alerts.Escalated[0].RuleID != "handoff-escalate-test" {
		t.Fatalf("unexpected post-wake alerts: %+v", briefAfter.Alerts)
	}
}
