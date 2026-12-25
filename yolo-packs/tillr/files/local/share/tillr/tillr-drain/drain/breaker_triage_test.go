package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func TestStageBreakerBriefsKeepSavedRequestWordsAtEOF(t *testing.T) {
	for _, tc := range []struct {
		name, trigger, retry, heading string
	}{
		{"mechanic triage", "retry circuit breaker tripped", "", "## Retry breaker diagnosis (read-only)"},
		{"authorized retry", "", "Use the recorded refusal to guide this attempt.", "## Mechanic diagnosis for this one authorized retry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := generatedFixture(t)
			id := fileFixtureRequest(t, f, "build", item.SingleWorkerWorkflow, []string{"docs/notes.md"})
			s := &LaneStager{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
			if err := s.Stage(t.Context(), StageSpec{
				ItemID: id, LaneID: "lane-1", RunID: "run-breaker-brief", Backend: "claude",
				WorkingDir: WorktreeDir, BaseSHA: runGit(t, f.root, "rev-parse", TrunkRef),
				BreakerTrigger: tc.trigger, BreakerRetryBrief: tc.retry, EndingCapability: run.EndingCallSuspends,
			}); err != nil {
				t.Fatal(err)
			}
			brief := filepath.Join(f.laneRoot, "lane-1", BriefFile)
			if err := probePreflight(t, brief); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(brief)
			if err != nil {
				t.Fatal(err)
			}
			prefix, ok := strings.CutSuffix(string(raw), requestWordsSuffix([]byte(requestWords)))
			if !ok || !strings.Contains(prefix, tc.heading) {
				t.Fatalf("brief does not carry %q before the exact saved words suffix:\n%s", tc.heading, raw)
			}
			if tc.trigger != "" {
				if capability, err := stagedEndingCapability(filepath.Dir(brief)); err != nil || capability != run.EndingFooter {
					t.Fatalf("breaker diagnosis staged landing capability %q, err=%v", capability, err)
				}
				for _, want := range []string{"replaces the generic RESULT/OBSTACLE", "summary set to a string containing one JSON object", "file_defect_and_wait", `{"verdict":"escalate_whale","diagnosis":`} {
					if !strings.Contains(prefix, want) {
						t.Errorf("mechanic ending brief missing %q", want)
					}
				}
			}
		})
	}
}

func TestBreakerMechanicSettlement(t *testing.T) {
	for _, tc := range []struct {
		name, verdict, route string
		want                 runrecovery.State
	}{
		{"close on trunk evidence", "close_obsolete", "", runrecovery.StateCloseObsolete},
		{"retry once", "retry_with_brief", "", runrecovery.StateRetryWithBrief},
		{"design amendment", "amend_or_split", "", runrecovery.StateAmendOrSplit},
		{"self-hosted defect", "file_defect_and_wait", settings.BreakerTillrBugFileItem, runrecovery.StateFileDefectAndWait},
		{"consumer defect", "file_defect_and_wait", settings.BreakerTillrBugEscalateWhale, runrecovery.StateEscalateWhale},
		{"explicit escalation", "escalate_whale", "", runrecovery.StateEscalateWhale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f, l := passFixture(t, "item-a")
			l.cfg.Policy.Seats = map[string]string{"build": "fixture", "design": "fixture", item.SeatMechanic: "fixture"}
			if tc.route != "" {
				if err := os.WriteFile(filepath.Join(f.root, ".tillr.toml"), []byte("breaker_tillr_bug_route = \""+tc.route+"\"\n"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			repoSettings, err := settings.Read(f.root)
			if err != nil {
				t.Fatal(err)
			}
			l.cfg.PostLanding = repoSettings
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,usage_tokens) VALUES('failed-run','item-a','lane-1','fixture','exited',1,2,16000000)`)
				return err
			})
			d := decisionFor(t, l, "item-a").decision
			if !d.BreakerTriage || d.RunRequest == nil || d.RunRequest.Seat != item.SeatMechanic || !strings.Contains(d.RunRequest.EndingContract, "finish_node") {
				t.Fatalf("first breaker trip did not dispatch a mechanic: %+v", d)
			}
			if err := os.WriteFile(filepath.Join(f.root, "check-tool.sh"), []byte("#!/bin/sh\nexit 1\n"), 0755); err != nil {
				t.Fatal(err)
			}
			id := d.RunRequest.RunID
			sha := runGit(t, f.root, "rev-parse", TrunkRef)
			v := run.MechanicVerdict{Verdict: tc.verdict, Diagnosis: "Check the previous refusal before changing code.", CommitSHA: sha, Command: "./check-tool.sh", Paths: []string{"check-tool.sh"}}
			summary, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			adapterEnding := map[string]string{"kind": "mechanic", "summary": string(summary)}
			if tc.verdict != "retry_with_brief" { // Pi omits the tool key.
				adapterEnding["tool"] = "finish_node"
			}
			raw, err := json.Marshal(adapterEnding)
			if err != nil {
				t.Fatal(err)
			}
			dir := run.DurableDir(l.laneDirPath(d.LaneID), id)
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, run.EndingRecordFile), raw, 0644); err != nil {
				t.Fatal(err)
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,seat,node,state,started_at,finished_at) VALUES(?,'item-a',?,'fixture','mechanic',?,'exited',3,4)`, id, d.LaneID, internalplanner.BreakerTriageNode)
				return err
			})
			code := 0
			ending := run.ResolveStatedEnding(run.StatedEndingInput{DurableDir: dir, State: run.StateExited, ExitCode: &code, ReportBody: "Verdict: " + tc.verdict + "\nRESULT: done"})
			if err := run.WriteStatedEnding(dir, ending); err != nil {
				t.Fatal(err)
			}
			out := l.settleBreakerTriage(ctx, d, run.Record{RunID: id, State: run.StateExited, ExitCode: &code, StatedEnding: ending}, l.cfg.Now())
			if out.err != nil || out.stop != "" {
				t.Fatalf("settlement: stop=%q err=%v", out.stop, out.err)
			}
			if err := l.readStore(ctx, func(r *store.Reader) error {
				var raw string
				if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id='item-a'`, internalplanner.BreakerTriageKind).Scan(&raw); err != nil {
					return err
				}
				var recorded internalplanner.BreakerTriage
				if err := json.Unmarshal([]byte(raw), &recorded); err != nil {
					return err
				}
				if recorded.Disposition != tc.want {
					t.Fatalf("recorded %+v; want %s", recorded, tc.want)
				}
				if tc.want == runrecovery.StateAmendOrSplit {
					call, err := item.PendingSplitCall(r, "item-a")
					if err != nil || call == nil {
						t.Fatalf("split call = %+v, %v", call, err)
					}
				}
				if tc.want == runrecovery.StateFileDefectAndWait {
					var count int
					if err := r.QueryRow(`SELECT count(*) FROM item_edges WHERE item_id='item-a' AND blocked_by LIKE 'defect-%'`).Scan(&count); err != nil {
						return err
					}
					if count != 1 {
						t.Fatalf("expected one defect dependency, got %d", count)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if tc.want == runrecovery.StateRetryWithBrief {
				retry := decisionFor(t, l, "item-a").decision
				if retry.RunRequest == nil || retry.BreakerTriage || retry.BreakerRetryBrief != v.Diagnosis || retry.RunRequest.Resume {
					t.Fatalf("expected one fresh attempt with the diagnosis, got %+v", retry)
				}
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at) VALUES(?,'item-a',?,'fixture','exited',5,6)`, retry.RunRequest.RunID, retry.LaneID)
					return err
				})
			}
			if tc.want == runrecovery.StateEscalateWhale || tc.want == runrecovery.StateRetryWithBrief {
				next := decisionFor(t, l, "item-a").decision
				if next.Action != ActionHold || next.BreakerTriage || !strings.Contains(next.Reason, v.Diagnosis) {
					t.Fatalf("expected whale hold with diagnosis, got %+v", next)
				}
			}
		})
	}
}
