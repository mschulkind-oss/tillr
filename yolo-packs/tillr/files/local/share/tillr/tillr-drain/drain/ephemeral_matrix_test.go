package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// ephemeralFourRuleMatrixRows mirrors the triage package table at the store-level entry point.
// Each row names the one route the store must take: "ephemeral" (RefusalNoOp, no defect, no
// hold, no wait), "defect" (one defect item, the item waits on it) or "hold" (one operator hold,
// no defect item).
var ephemeralFourRuleMatrixRows = []struct {
	name    string
	command string
	paths   string // PATHS for the obstacle; "" names no path
	want    string // "ephemeral", "defect" or "hold"
}{
	{name: "rule1 expanded utility", command: "git rev-parse --verify HEAD", want: "ephemeral"},
	{name: "rule2 unquoted compound", command: "go test ./internal/triage | tail -n 3", want: "ephemeral"},
	{name: "rule3 inline interpreter", command: `python3 -c "print('probe')"`, want: "ephemeral"},
	{name: "rule4 tmp script", command: "/tmp/tc-probe/run.sh --check", want: "ephemeral"},
	{name: "rule4 lane scratch script", command: "/workspace/.tillr/lanes/lane-a/scratch/run-1/probe.sh --check", want: "ephemeral"},
	{name: "control quoted pipe in repo tool argument", command: `go test ./internal/triage -run "TestA|TestB"`, want: "defect"},
	{name: "control bare repository CLI", command: "wharf up --level blocks", paths: "wharf/internal/setup/blocks.go", want: "defect"},
	{name: "control repository CLI after cd wrapper", command: "cd /workspace/repo && wharf up --level blocks -v", paths: "wharf/internal/setup/blocks.go", want: "defect"},
	{name: "control plumbing after cd wrapper remains ephemeral", command: "cd /workspace/repo && git status", want: "ephemeral"},
	{name: "control repository script without reproduction", command: "./scripts/ec2-probe.sh --dry-run", want: "hold"},
	{name: "control interpreter -m module without reproduction", command: "python3 -m tillr_probe --check", want: "hold"},
	{name: "control build/test runner", command: "go test ./internal/triage -run TestX", want: "defect"},
	{name: "control out-of-repository path", command: "/opt/vendor/probe --check", paths: "missing/outside-repo", want: "hold"},
	{name: "control unreproducible command held for operator", command: "./scripts/ec2-probe.sh --dry-run", want: "hold"},
}

// storeRoute reads back what holdToolingDefect persisted for one run and item: the latest
// refusal, the defect items, the operator holds, the item_edges rows naming a defect, and
// whether the item's wait names a defect.
type storeRoute struct {
	refusal     refusalPayload
	hasRefusal  bool
	defects     int
	holds       int
	defectEdges int
	waitsOnDef  bool
}

func readStoreRoute(t *testing.T, f refusalLoopFixture, runID, itemID string) storeRoute {
	t.Helper()
	var sr storeRoute
	fixtureRead(t, f, func(r *store.Reader) error {
		var raw []byte
		err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, RefusalKind, runID).Scan(&raw)
		switch {
		case err == sql.ErrNoRows:
		case err != nil:
			return err
		default:
			sr.hasRefusal = true
			if err := json.Unmarshal(raw, &sr.refusal); err != nil {
				return err
			}
		}
		if err := r.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE 'defect-%'`).Scan(&sr.defects); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind='drain.obstacle-hold' AND object_id=?`, itemID).Scan(&sr.holds); err != nil {
			return err
		}
		// Every edge naming a defect counts, whatever its kind: a blocked_by or an after edge.
		if err := r.QueryRow(`SELECT count(*) FROM item_edges WHERE item_id=? AND blocked_by LIKE 'defect-%'`, itemID).Scan(&sr.defectEdges); err != nil {
			return err
		}
		waiting, _, err := item.ReadWaitingOn(r, itemID)
		if err != nil {
			return err
		}
		sr.waitsOnDef = waiting != nil && strings.HasPrefix(waiting.Waiter, "item:defect-")
		return nil
	})
	return sr
}

// TestHoldToolingDefectEphemeralFourRuleMatrixWritesNoDefectHoldOrWait drives every matrix row
// through holdToolingDefect and reads the store back. Each row must take exactly its named route;
// the ephemeral rows persist one RefusalNoOp with the evidence key and write no defect item, no
// obstacle hold, and no blocked-by or after edge or wait naming a defect.
func TestHoldToolingDefectEphemeralFourRuleMatrixWritesNoDefectHoldOrWait(t *testing.T) {
	ctx := context.Background()
	for _, row := range ephemeralFourRuleMatrixRows {
		t.Run(row.name, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			if strings.HasPrefix(row.paths, "wharf/") {
				path := filepath.Join(f.root, filepath.FromSlash(row.paths))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("package setup\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			evidence := "transient probe output: pid=1234"
			runID := "run-eto1-" + strings.ReplaceAll(strings.ReplaceAll(row.name, " ", "-"), "/", "-")
			d := Decision{ItemID: "item-a", RunRequest: &run.Request{RunID: runID, ItemID: "item-a"}}
			fields := map[string]string{"COMMAND": row.command, "EVIDENCE": evidence}
			if row.paths != "" {
				fields["PATHS"] = row.paths
			}
			if err := l.holdToolingDefect(ctx, d, Obstacle{Kind: ObstacleTooling, Fields: fields}); err != nil {
				t.Fatalf("holdToolingDefect: %v", err)
			}

			sr := readStoreRoute(t, f, runID, "item-a")
			wantKey := triage.EphemeralToolingEvidenceKey(row.command, evidence)
			isEphemeral := sr.hasRefusal && sr.refusal.Step == RefusalNoOp && sr.refusal.Evidence == wantKey
			switch row.want {
			case "ephemeral":
				if !isEphemeral || sr.refusal.Detail != triage.EphemeralToolingRefusalDetail(row.command) {
					t.Fatalf("ephemeral refusal = %+v, want RefusalNoOp with EphemeralToolingEvidenceKey and detail", sr.refusal)
				}
				if sr.defects != 0 || sr.holds != 0 || sr.defectEdges != 0 || sr.waitsOnDef {
					t.Fatalf("defects=%d holds=%d defectEdges=%d waitsOnDefect=%v, want 0/0/0/false", sr.defects, sr.holds, sr.defectEdges, sr.waitsOnDef)
				}
			case "defect":
				if isEphemeral {
					t.Fatalf("negative control %q collapsed into the ephemeral route: %+v", row.command, sr.refusal)
				}
				if sr.defects != 1 || sr.holds != 0 || sr.defectEdges != 1 || !strings.HasPrefix(sr.refusal.DefectItem, "defect-") {
					t.Fatalf("defect route: defects=%d holds=%d defectEdges=%d refusal=%+v, want 1/0/1 and a defect-* wait", sr.defects, sr.holds, sr.defectEdges, sr.refusal)
				}
			case "hold":
				if isEphemeral {
					t.Fatalf("negative control %q collapsed into the ephemeral route: %+v", row.command, sr.refusal)
				}
				if sr.defects != 0 || sr.holds != 1 || sr.defectEdges != 0 || sr.waitsOnDef {
					t.Fatalf("hold route: defects=%d holds=%d defectEdges=%d waitsOnDefect=%v, want 0/1/0/false", sr.defects, sr.holds, sr.defectEdges, sr.waitsOnDef)
				}
			}
		})
	}
}

// A recorded working method that matches an ephemeral command answers it in place before the
// ephemeral classification runs: the refusal carries the method's answer, not the ephemeral
// guidance, and no defect item or obstacle hold is written.
func TestHoldToolingDefectPreservesWorkingMethodPrecedence(t *testing.T) {
	ctx := context.Background()
	command := `python3 -c "print('probe')"`
	evidence := "transient probe output: pid=1234"
	steps := &wmTestSteps{}
	f, l, stager := setupWorkingMethodsLoopFixture(t, []string{"lane-1"}, run.EndingFooter, steps, "item-bravo")
	base := wmRevParse(t, f.root, "HEAD")
	runID := "run-item-bravo-a1-n1"
	if err := stager.Stage(ctx, StageSpec{
		ItemID: "item-bravo", LaneID: "lane-1", RunID: runID, WorkingDir: WorktreeDir,
		BaseSHA: base, Backend: "fixture",
	}); err != nil {
		t.Fatalf("Stage: %v", err)
	}
	method := item.WorkingMethodEntry{
		MethodKey:  "python/probe-inline",
		Summary:    "Run the probe from a checked-in script instead of an inline interpreter",
		Commands:   []string{"python3 -c"},
		Symptom:    "probe",
		Recipe:     "python3 tools/probe.py",
		RetireWhen: "probe is wired into the justfile",
	}
	if err := l.settleLandedWorkingMethodsInTxOrDirect(ctx, "item-alpha", "run-alpha-1", base, []item.WorkingMethodEntry{method}); err != nil {
		t.Fatal(err)
	}
	req := run.Request{ItemID: "item-bravo", LaneID: "lane-1", RunID: runID, Backend: "fixture"}
	d := Decision{ItemID: "item-bravo", LaneID: "lane-1", Action: ActionDispatch, RunRequest: &req}
	if err := l.holdToolingDefect(ctx, d, Obstacle{Kind: ObstacleTooling, Fields: map[string]string{
		"COMMAND": command, "EVIDENCE": evidence, "PATHS": "tools/probe.py",
	}}); err != nil {
		t.Fatalf("holdToolingDefect: %v", err)
	}

	p := refusalOf(t, f, runID)
	if p.Detail == triage.EphemeralToolingRefusalDetail(command) || p.Evidence == triage.EphemeralToolingEvidenceKey(command, evidence) {
		t.Fatalf("recorded method did not answer before ephemeral classification: %+v", p)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var defects, holds, answered int
		if err := r.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE 'defect-%'`).Scan(&defects); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind='drain.obstacle-hold' AND object_id=?`, "item-bravo").Scan(&holds); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind = 'drain.tooling-obstacle-answered-by-method'`).Scan(&answered); err != nil {
			return err
		}
		if defects != 0 || holds != 0 || answered != 1 {
			t.Fatalf("defects=%d holds=%d answered=%d, want 0/0/1", defects, holds, answered)
		}
		return nil
	})
}
