package drain

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

type obstacleRequestSteps struct {
	recordingSteps
	t      *testing.T
	f      refusalLoopFixture
	report func(req run.Request) (string, *landingOffer)
	runs   []string
}

func (s *obstacleRequestSteps) Land(_ context.Context, c Candidate) (LandOutcome, error) {
	runGit(s.t, s.f.root, "merge", "--squash", c.HeadSHA)
	runGit(s.t, s.f.root, "commit", "-qm", "land request")
	return LandOutcome{Result: LandLanded}, nil
}

func (s *obstacleRequestSteps) ItemState(ctx context.Context, id, _, state string, waiting ...item.WaitingOn) error {
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return err
	}
	defer st.Close()
	return st.WriteTx(ctx, func(tx *store.Tx) error {
		if state == StateLanded {
			_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, state, id)
			return err
		}
		_, err := item.SetState(ctx, tx, id, state, time.Date(2026, 11, 19, 0, 5, 0, 0, time.UTC), waiting...)
		return err
	})
}

func (s *obstacleRequestSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.runs = append(s.runs, req.RunID)
	laneDir := filepath.Join(s.f.laneRoot, req.LaneID)
	durable := run.DurableDir(laneDir, req.RunID)
	if err := os.MkdirAll(durable, 0o755); err != nil {
		return run.Record{}, "", err
	}
	report, offer := s.report(req)
	if offer != nil {
		logPath := filepath.Join(durable, "run.log")
		if err := os.WriteFile(logPath, []byte("run log\n"), 0o644); err != nil {
			return run.Record{}, "", err
		}
		raw, err := json.Marshal(offer)
		if err != nil {
			return run.Record{}, "", err
		}
		if err := os.WriteFile(filepath.Join(durable, landingOfferFile), raw, 0o644); err != nil {
			return run.Record{}, "", err
		}
	}
	reportPath := filepath.Join(durable, "report.md")
	if err := os.WriteFile(reportPath, []byte(report), 0o644); err != nil {
		return run.Record{}, "", err
	}
	started := time.Date(2026, 11, 19, 0, 0, len(s.runs), 0, time.UTC).Format(time.RFC3339)
	finished := time.Date(2026, 11, 19, 0, 0, len(s.runs)+1, 0, time.UTC).Format(time.RFC3339)
	rec := run.Record{
		RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend,
		State: run.StateExited, ExitCode: countPtr(0),
		StartedAt:  started,
		FinishedAt: finished,
		ArtifactRefs: []run.ArtifactRef{
			{Kind: "lane-root", Ref: laneDir},
			{Kind: "scratch", Ref: durable},
			{Kind: "log", Ref: filepath.Join(durable, "run.log")},
			{Kind: "report", Ref: reportPath},
		},
	}
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return rec, report, err
	}
	defer st.Close()
	return rec, report, st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
}

func wrapExtractedReport(runID, body string) string {
	return "# run report\n\n- run: `" + runID + "`\n- backend: `pi`\n\n---\n\n" + body
}

func putTrunkObstacleChecks(t *testing.T, root string) {
	t.Helper()
	checks := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(checks, 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(checks, "gate-budget-test.json"), `{"id":"gate-budget-test","scope":"tree","tier":"heavy"}`)
	writeForkFile(t, filepath.Join(checks, "go-tool-unit.json"), `{"id":"go-tool/unit","scope":"tree","tier":"heavy"}`)
	writeForkFile(t, filepath.Join(checks, "tillr-docs.json"), `{"id":"tillr-docs","scope":"tree","tier":"landing"}`)
}

func TestObstacleAccessDeclaredProbeAutoResumes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		report string
	}{
		{
			name: "names condition",
			report: "OBSTACLE: access\nCONDITION: VPN ready\n" +
				"MISSING: private subnet SSH is unavailable\nEVIDENCE: ssh timed out\nRESULT: blocked\n",
		},
		{
			name:   "missing exactly matches condition",
			report: "OBSTACLE: access\nMISSING: VPN ready\nEVIDENCE: ssh timed out\nRESULT: blocked\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f, l := passFixture(t, "item-a")
			marker := filepath.Join(f.root, "vpn-ready")
			now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
			l.cfg.Now = func() time.Time { return now }
			l.cfg.PostLanding.Conditions = map[string]settings.Condition{
				"vpn ready": {
					Key: "vpn ready", Label: "VPN ready",
					Probe:    []string{"/bin/test", "-f", marker},
					Interval: 30 * time.Second, Timeout: 5 * time.Second,
				},
			}
			cfgText := "[conditions.\"vpn ready\"]\nlabel = \"VPN ready\"\nprobe = [\"/bin/test\", \"-f\", " + strconv.Quote(marker) + "]\ninterval = \"30s\"\n"
			if err := os.WriteFile(filepath.Join(f.root, ".tillr.toml"), []byte(cfgText), 0o644); err != nil {
				t.Fatal(err)
			}
			const runID = "run-item-a-a1"
			obs := parseObstacle(tc.report)
			if obs.Problem != "" {
				t.Fatalf("parse obstacle: %s", obs.Problem)
			}
			if err := l.recordObstacleHold(ctx, Decision{
				ItemID: "item-a", RunRequest: &run.Request{ItemID: "item-a", RunID: runID},
			}, obs); err != nil {
				t.Fatal(err)
			}

			if err := l.probeConditions(ctx); err != nil {
				t.Fatal(err)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				waits, err := item.ReadConditionWaits(r)
				if err != nil {
					return err
				}
				got := waits["item-a"]
				if len(got) != 1 || got[0].ConditionKey != "vpn ready" || got[0].Source != item.ConditionSourceWorkerObstacle || got[0].HeldRunID != runID {
					t.Fatalf("condition waits while probe fails = %+v", got)
				}
				var obstacleHolds int
				if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = 'item-a'`, obstacles.HeldKind).Scan(&obstacleHolds); err != nil {
					return err
				}
				if obstacleHolds != 0 {
					t.Fatalf("ordinary obstacle holds = %d, want 0 for attached condition", obstacleHolds)
				}
				answer, err := Why(r, Pass{Root: f.root, StorePath: f.storePath}, l.cfg.Policy, nil)
				if err != nil {
					return err
				}
				if len(answer.Conditions) != 1 || answer.Conditions[0].LastProbeStatus != "absent" || answer.Conditions[0].NextProbeAt != now.Add(30*time.Second).Format(time.RFC3339Nano) {
					t.Fatalf("failed probe condition view = %+v", answer.Conditions)
				}
				return nil
			})

			if err := os.WriteFile(marker, []byte("ready\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Minute)
			if err := l.probeConditions(ctx); err != nil {
				t.Fatal(err)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				waits, err := item.ReadConditionWaits(r)
				if err != nil {
					return err
				}
				if len(waits["item-a"]) != 0 {
					t.Fatalf("condition waits after passing probe = %+v", waits["item-a"])
				}
				var releases int
				if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = 'item-a' AND json_extract(payload, '$.run_id') = ?`, item.WaitReleasedKind, runID).Scan(&releases); err != nil {
					return err
				}
				if releases != 1 {
					t.Fatalf("held run releases = %d, want 1", releases)
				}
				return nil
			})
		})
	}
}

// TestRequestObstacleHoldsRecordKindAndFields covers every obstacle kind on a filed
// request whose extracted report begins with `# run report`: access waits on the whale,
// owner waits on the design seat, `fence` names PATHS with mover `operator`, `trunk`
// names CHECKS with mover `drain`, and `seat` and `definition` name
// `operator` with the evidence line. None ever shows `# run report` or missing-document
// triage wording.
func TestRequestObstacleHoldsRecordKindAndFields(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		kind           string
		workflow       string
		useOffer       bool
		body           string
		offerFields    map[string]string
		wantReason     string
		wantWhySub     []string
		wantMoverPref  string
		wantMoverSub   string
		wantClass      string
		wantWherePref  string
		wantWaiter     string
		wantWaitReason string
		wantState      string
		wantOwnerWait  int
		wantDrainNext  int
		wantOpNext     int
	}{
		{
			kind:          ObstacleAccess,
			workflow:      "scout-then-build@v1",
			body:          "OBSTACLE: access\nMISSING: AWS_PROFILE host credential for staging S3 bucket\nEVIDENCE: aws sts get-caller-identity exited 253: Unable to locate credentials\nRESULT: blocked\n",
			wantReason:    "blocked",
			wantWhySub:    []string{"AWS_PROFILE host credential for staging S3 bucket (aws sts get-caller-identity exited 253: Unable to locate credentials)"},
			wantMoverPref: "whale",
			wantMoverSub:  "whale",
			wantClass:     "waits on work",
			wantWherePref: "queue",
			wantWaiter:    "whale",
			wantState:     StateBlocked,
		},
		{
			kind:           ObstacleOwner,
			workflow:       "scout-then-build@v1",
			body:           "OBSTACLE: owner\nQUESTION: Should the CLI print JSON or plain text by default?\nRESULT: blocked\n",
			wantReason:     ReasonConflictDesign,
			wantWhySub:     []string{"conflict-design"},
			wantMoverPref:  "the next pass",
			wantMoverSub:   "the next pass",
			wantClass:      "waits on work",
			wantWherePref:  "queue",
			wantWaiter:     "design",
			wantWaitReason: "Should the CLI print JSON or plain text by default?",
			wantState:      StateBlocked,
		},
		{
			kind:          ObstacleTrunk,
			workflow:      "scout-then-build@v1",
			body:          "OBSTACLE: trunk\nCHECKS: go-tool/unit, gate-budget-test\nBASE: 0123456\nRESULT: blocked\n",
			wantReason:    ReasonObstacleTrunk,
			wantWhySub:    []string{"go-tool/unit, gate-budget-test"},
			wantMoverPref: "drain; ",
			wantMoverSub:  "go-tool/unit, gate-budget-test",
			wantClass:     "waits on work",
			wantWherePref: "trunk",
			wantState:     StateInQueue,
			wantDrainNext: 1,
		},
		{
			kind:          ObstacleSeat,
			workflow:      "scout-then-build@v1",
			body:          "OBSTACLE: seat\nTRIED: two lock-order rewrites\nMISSING: deadlock-free proof across writer and reader\nRESULT: blocked\n",
			wantReason:    ReasonObstacleSeat,
			wantWhySub:    []string{"tried: two lock-order rewrites; missing: deadlock-free proof across writer and reader"},
			wantMoverPref: "operator; ",
			wantMoverSub:  "tried: two lock-order rewrites; missing: deadlock-free proof across writer and reader",
			wantClass:     "needs you",
			wantWherePref: "queue",
			wantState:     StateInQueue,
			wantOpNext:    1,
		},
		{
			kind:          ObstacleDefinition,
			workflow:      item.SingleWorkerWorkflow,
			body:          "OBSTACLE: definition\nCRITERIA: request\nEVIDENCE: the requested --legacy flag was removed\nRESULT: blocked\n",
			wantReason:    ReasonObstacleDefinition,
			wantWhySub:    []string{"the requested --legacy flag was removed"},
			wantMoverPref: "operator; ",
			wantMoverSub:  "the requested --legacy flag was removed",
			wantClass:     "needs you",
			wantWherePref: "queue",
			wantState:     StateInQueue,
			wantOpNext:    1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			f, l, _ := workflowLoopFixture(t, "")
			if tc.kind == ObstacleTrunk {
				putTrunkObstacleChecks(t, f.root)
			}
			if tc.kind != ObstacleDefinition && tc.kind != ObstacleSeat {
				l.cfg.Policy.Seats["design"] = "fixture"
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET state='closed'`)
				return err
			})
			id := fileFixtureRequestWith(t, f, "Request for "+tc.kind+"\n", "build", tc.workflow, requestFence, false)
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			steps := &obstacleRequestSteps{
				t: t, f: f,
				report: func(req run.Request) (string, *landingOffer) {
					if tc.useOffer {
						return wrapExtractedReport(req.RunID, "Inspecting files outside the fence.\n"), &landingOffer{
							CallID:   "call-" + req.RunID,
							Tool:     "obstacle",
							Base:     base,
							Obstacle: &landingOfferObstacle{Kind: tc.kind, Fields: tc.offerFields},
						}
					}
					return wrapExtractedReport(req.RunID, tc.body), nil
				},
			}
			l.cfg.Steps = steps
			result := &LoopResult{}
			for i := 0; i < 4 && len(steps.runs) == 0; i++ {
				if _, err := l.pass(ctx, result); err != nil {
					t.Fatal(err)
				}
				drainOwned(t, l, result)
			}
			if _, err := l.pass(ctx, result); err != nil {
				t.Fatal(err)
			}
			drainOwned(t, l, result)

			fixtureRead(t, f, func(r *store.Reader) error {
				var state string
				if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, id).Scan(&state); err != nil {
					return err
				}
				if state != tc.wantState {
					t.Fatalf("state = %q, want %q", state, tc.wantState)
				}
				waiting, _, err := item.ReadWaitingOn(r, id)
				if err != nil {
					return err
				}
				if tc.wantWaiter == "" {
					if waiting != nil {
						t.Fatalf("non-owner obstacle set waiter %+v, want none", waiting)
					}
				} else {
					wantWaitReason := tc.wantWaitReason
					if wantWaitReason == "" {
						wantWaitReason = tc.wantWhySub[0]
					}
					if waiting == nil || waiting.Waiter != tc.wantWaiter || waiting.Reason != wantWaitReason {
						t.Fatalf("waiting_on = %+v, want waiter=%q reason=%q", waiting, tc.wantWaiter, wantWaitReason)
					}
				}

				answer, err := Why(r, Pass{AvailableLanes: &l.cfg.Lanes}, l.cfg.Policy, nil)
				if err != nil {
					return err
				}
				if answer.Summary.OwnerWaiting != tc.wantOwnerWait || answer.Summary.DrainNext != tc.wantDrainNext+tc.wantOpNext {
					t.Fatalf("summary = %+v, want owner=%d drain=%d", answer.Summary, tc.wantOwnerWait, tc.wantDrainNext+tc.wantOpNext)
				}
				for _, row := range answer.Rows {
					if row.ItemID != id {
						continue
					}
					if row.Reason != tc.wantReason || !strings.HasPrefix(row.Where, tc.wantWherePref) {
						t.Fatalf("row = %+v, want reason=%s where~=%s", row, tc.wantReason, tc.wantWherePref)
					}
					for _, bad := range []string{"# run report", "no document exists", "triage"} {
						if strings.Contains(row.Why, bad) || strings.Contains(row.Mover, bad) {
							t.Fatalf("row leaked %q: why=%q mover=%q", bad, row.Why, row.Mover)
						}
					}
					for _, sub := range tc.wantWhySub {
						if !strings.Contains(row.Why, sub) {
							t.Fatalf("why %q lacks %q", row.Why, sub)
						}
					}
					if !strings.HasPrefix(row.Mover, tc.wantMoverPref) || !strings.Contains(row.Mover, tc.wantMoverSub) {
						t.Fatalf("mover = %q, want prefix %q and %q", row.Mover, tc.wantMoverPref, tc.wantMoverSub)
					}
					return nil
				}
				t.Fatalf("no why row for %s: %+v", id, answer.Rows)
				return nil
			})
		})
	}
}

// A filed request's landing-scope trunk obstacle must use the obstacle route. It must not
// fall through to the default conflict waiting_on=design just because the request has a body_ref.
func TestFiledRequestTrunkObstacleDoesNotDispatchDesign(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	putTrunkObstacleChecks(t, f.root)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	id := fileFixtureRequestWith(t, f, "Implement the filed request cleanly.\n", "build", item.SingleWorkerWorkflow, requestFence, false)
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	steps := &obstacleRequestSteps{t: t, f: f, report: func(req run.Request) (string, *landingOffer) {
		return wrapExtractedReport(req.RunID, "OBSTACLE: trunk\nCHECKS: tillr-docs\nBASE: "+base+"\nRESULT: blocked\n"), nil
	}}
	l.cfg.Steps = steps
	result := &LoopResult{}
	for i := 0; i < 6 && len(steps.runs) == 0; i++ {
		if _, err := l.pass(ctx, result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if len(steps.runs) != 1 {
		t.Fatalf("runs = %v, want one blocked build run", steps.runs)
	}
	if c, ok := conflictOf(t, f, id); ok {
		t.Fatalf("trunk obstacle routed to conflict waiting_on=%s: %+v", c.WaitingOn, c)
	}
	p := refusalOf(t, f, steps.runs[0])
	if p.Step != RefusalNoOp || !strings.Contains(p.Detail, "no replay step") {
		t.Fatalf("refusal %+v, want trunk obstacle returned with no-replay guidance", p)
	}
}

// TestRequestToolingDefect: a filed request ending with a valid tooling obstacle files one
// defect item keyed by (PATHS, COMMAND), holds behind it with a blocked_by edge and no
// operator hold; a second item reporting the same pair attaches without a duplicate.
func TestRequestToolingDefect(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	if err := os.MkdirAll(filepath.Join(f.root, "tools/tillr-drain/drain"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "tools/tillr-drain/drain/slow_test.go"), []byte("package drain\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	id := fileFixtureRequestWith(t, f, "Request for tooling\n", "build", item.SingleWorkerWorkflow, requestFence, false)
	steps := &obstacleRequestSteps{t: t, f: f, report: func(req run.Request) (string, *landingOffer) {
		return wrapExtractedReport(req.RunID, "OBSTACLE: tooling\nCOMMAND: go test ./drain/...\nEVIDENCE:\npanic: timed out\nPATHS: tools/tillr-drain/drain/slow_test.go\nRESULT: blocked\n"), nil
	}}
	l.cfg.Steps = steps
	result := &LoopResult{}
	for i := 0; i < 5 && len(steps.runs) == 0; i++ {
		if _, err := l.pass(ctx, result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if _, err := l.pass(ctx, result); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, result)
	defect := DefectItemIDFor("go test ./drain/...", []string{"tools/tillr-drain/drain/slow_test.go"})
	fixtureRead(t, f, func(r *store.Reader) error {
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, id).Scan(&state); err != nil {
			return err
		}
		waiting, _, err := item.ReadWaitingOn(r, id)
		if err != nil {
			return err
		}
		if state != StateBlocked || waiting == nil || waiting.Waiter != "item:"+defect {
			t.Fatalf("state %q waiting %+v, want blocked on %s", state, waiting, defect)
		}
		var edges, defects, holds int
		if err := r.QueryRow(`SELECT count(*) FROM item_edges WHERE item_id=? AND blocked_by=?`, id, defect).Scan(&edges); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE 'defect-%'`).Scan(&defects); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=?`, obstacles.HeldKind).Scan(&holds); err != nil {
			return err
		}
		if edges != 1 || defects != 1 || holds != 0 {
			t.Fatalf("edges %d defects %d operator holds %d", edges, defects, holds)
		}
		return nil
	})
	// Same command, different paths: a different defect; same pair: the same one.
	same := Obstacle{Kind: ObstacleTooling, Fields: map[string]string{"COMMAND": "go test  ./drain/...", "EVIDENCE": "again", "PATHS": "tools/tillr-drain/drain/slow_test.go"}}
	if got, err := l.fileDefectItem(ctx, "item-other", same); err != nil || got != defect {
		t.Fatalf("same pair: %q %v", got, err)
	}
	if DefectItemIDFor("go test ./drain/...", []string{"x.go"}) == defect {
		t.Fatal("different paths shared a defect item")
	}
}

func TestTrunkObstacleChecksMustAllBeListed(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	putTrunkObstacleChecks(t, root)
	l := &Loop{cfg: LoopConfig{Root: root}}
	for _, tc := range []struct {
		field string
		want  bool
	}{
		{"`go-tool/unit`,\n`gate-budget-test`", true},
		{"go-tool/unit, test/integration/workflow-auto-resume.test.ts", false},
		{"tillr-docs", false}, // Listed by the gate, but never run in a trunk proof.
		{"go-tool/unit gate-budget-test", false},
		{"go-tool/unit passes now, gate-budget-test", false},
	} {
		o := Obstacle{Fields: map[string]string{"CHECKS": tc.field}}
		if got, err := l.trunkProofLists(context.Background(), o.TrunkChecks()); err != nil || got != tc.want {
			t.Errorf("CHECKS %q: listed = %v, error = %v, want %v", tc.field, got, err, tc.want)
		}
	}
}

func TestTrunkObstacleProseReturnsToWorker(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	id := fileFixtureRequestWith(t, f, "Repair the fork test\n", "build", "scout-then-build@v1", requestFence, false)
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	const claim = "test/integration/workflow-auto-resume.test.ts — “resumes a run whose Pi exited once” fails with session start claimed the run on both the base and the candidate."
	var reported bool
	steps := &obstacleRequestSteps{t: t, f: f, report: func(req run.Request) (string, *landingOffer) {
		if req.NodeID == "work" {
			reported = true
			return wrapExtractedReport(req.RunID, "OBSTACLE: trunk\nCHECKS: "+claim+"\nBASE: "+base+"\nRESULT: blocked\n"), nil
		}
		return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
	}}
	l.cfg.Steps = steps
	result := &LoopResult{}
	for i := 0; i < 6 && !reported; i++ {
		if _, err := l.pass(ctx, result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if !reported {
		t.Fatalf("writing node did not dispatch: runs=%v", steps.runs)
	}
	d := planFor(t, l, id)
	if d.Action != ActionDispatch || d.Reason != ReasonReturned || d.Returned == nil {
		t.Fatalf("expected worker continuation, got %+v", d)
	}
	brief := returnedBrief(*d.Returned)
	for _, want := range []string{claim, "did not name only trunk check IDs", "fork checkout", "Continue the work"} {
		if !strings.Contains(brief, want) {
			t.Errorf("returned brief lacks %q: %s", want, brief)
		}
	}
}

// TestTrunkObstacleHoldReturnsByItselfWhenChecksAreGreen verifies that a request held on
// OBSTACLE: trunk with staged, in-fence work remains held on stale or incomplete
// proofs, then dispatches onto the repaired trunk with the saved work in its brief.
func TestTrunkObstacleHoldReturnsByItselfWhenChecksAreGreen(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	putTrunkObstacleChecks(t, f.root)
	id := fileFixtureRequestWith(t, f, "Build after trunk is green\n", "build", "scout-then-build@v1", requestFence, false)
	redBase := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, redBase)

	const work = "tools/item-a/repaired.txt"
	trunkBlocked := true
	var savedRef string
	steps := &obstacleRequestSteps{
		t: t, f: f,
		report: func(req run.Request) (string, *landingOffer) {
			if req.NodeID == "work" {
				lane := filepath.Join(f.laneRoot, req.LaneID)
				target := filepath.Join(lane, WorktreeDir)
				if err := os.MkdirAll(filepath.Dir(filepath.Join(target, work)), 0o755); err != nil {
					t.Error(err)
					return "", nil
				}
				if trunkBlocked {
					writeForkFile(t, filepath.Join(target, work), "staged work\n")
					runGit(t, target, "add", "--", work)
					writeForkFile(t, filepath.Join(target, work), "working copy\n")
					savedRef = preservedPrefix + req.RunID
					return wrapExtractedReport(req.RunID, "OBSTACLE: trunk\nCHECKS: go-tool/unit, gate-budget-test\nBASE: "+redBase+"\nRESULT: blocked\n"), nil
				}
				brief, err := os.ReadFile(filepath.Join(lane, BriefFile))
				if err != nil || !strings.Contains(string(brief), "Earlier work exists at "+savedRef) {
					t.Errorf("worker brief did not offer preserved work %s (read error: %v)", savedRef, err)
				}
				writeForkFile(t, filepath.Join(target, work), "done\n")
				runGit(t, target, "add", "--", work)
				runGit(t, target, "commit", "-qm", "complete after trunk green")
			}
			return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
		},
	}
	l.cfg.Steps = steps
	result := &LoopResult{}
	for i := 0; i < 6 && savedRef == ""; i++ {
		if _, err := l.pass(ctx, result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if savedRef == "" {
		t.Fatalf("writing node did not dispatch: runs=%v", steps.runs)
	}
	if d := planFor(t, l, id); d.Action != ActionHold || d.Reason != ReasonObstacleTrunk {
		t.Fatalf("expected trunk obstacle hold, got %+v", d)
	}
	if got := runGit(t, f.root, "show", savedRef+":"+work); got != "working copy" {
		t.Fatalf("preserved worktree: %q", got)
	}
	if got := runGit(t, f.root, "show", savedRef+"^2:"+work); got != "staged work" {
		t.Fatalf("preserved index: %q", got)
	}

	runGit(t, f.root, "commit", "--allow-empty", "-qm", "trunk fix")
	repaired := runGit(t, f.root, "rev-parse", TrunkRef)
	later := l.cfg.Now().UTC().Add(time.Minute)

	// Older proof does not release.
	writeGreenProof(t, l, repaired, l.cfg.Now().UTC().Add(-time.Minute), []string{"go-tool/unit", "gate-budget-test"})
	if err := l.releaseTrunkAcquittals(ctx); err != nil {
		t.Fatal(err)
	}
	if d := planFor(t, l, id); d.Action != ActionHold || d.Reason != ReasonObstacleTrunk {
		t.Fatalf("stale proof released trunk hold: %+v", d)
	}

	// Partial check list missing gate-budget-test does not release.
	writeGreenProof(t, l, repaired, later, []string{"go-tool/unit"})
	if err := l.releaseTrunkAcquittals(ctx); err != nil {
		t.Fatal(err)
	}
	if d := planFor(t, l, id); d.Action != ActionHold || d.Reason != ReasonObstacleTrunk {
		t.Fatalf("incomplete check proof released trunk hold: %+v", d)
	}

	// Green proof covering both named checks releases the item without operator retry,
	// and the workflow runs from node 0 to landing.
	trunkBlocked = false
	writeGreenProof(t, l, repaired, later, []string{"go-tool/unit", "gate-budget-test"})
	for i := 0; i < 12 && result.Landed == 0; i++ {
		if _, err := l.pass(ctx, result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if result.Landed != 1 {
		t.Fatalf("item did not return and land after green checks: landed=%d runs=%v", result.Landed, steps.runs)
	}
}

// TestOwnerObstacleHoldRedispatchesWhenCleared verifies that answering an owner obstacle
// via AuthorizeRetry unblocks the request and dispatches it without run-link-missing.
func TestOwnerObstacleHoldRedispatchesWhenCleared(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	l.cfg.Policy.Seats["design"] = "fixture"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	id := fileFixtureRequestWith(t, f, "Clarify output format\n", "build", "scout-then-build@v1", requestFence, false)
	steps := &obstacleRequestSteps{
		t: t, f: f,
		report: func(req run.Request) (string, *landingOffer) {
			return wrapExtractedReport(req.RunID, "OBSTACLE: owner\nQUESTION: Use tabwriter or JSON?\nRESULT: blocked\n"), nil
		},
	}
	l.cfg.Steps = steps
	result := &LoopResult{}
	for i := 0; i < 4 && len(steps.runs) == 0; i++ {
		if _, err := l.pass(ctx, result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if _, err := l.pass(ctx, result); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, result)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(ctx, tx, RetryRequest{
			ItemID: id,
			RunID:  steps.runs[0],
			By:     "owner",
			Why:    "Use JSON by default.",
			At:     l.cfg.Now().UTC().Add(time.Minute),
		})
		return err
	})
	if d := planFor(t, l, id); d.Action != ActionDispatch || d.Seat != "design" || d.Reason != ReasonConflictDesign {
		t.Fatalf("owner obstacle did not route to design: %+v", d)
	}
}

// TestTrunkObstacleGateCheckUnknownIDAndPlainCommand covers the three trunk obstacle
// shapes: a named gate check holds on the drain, an unknown check id returns to the
// worker with a loop line naming the checks and rejection reasons, and a plain command
// outside the gate's checks records an operator-alerting obstacle hold without sending
// the worker back.
func TestTrunkObstacleGateCheckUnknownIDAndPlainCommand(t *testing.T) {
	ctx := context.Background()

	runCase := func(t *testing.T, checksField string) (refusalLoopFixture, *Loop, string, string) {
		t.Helper()
		f, l, _ := workflowLoopFixture(t, "")
		var logBuf bytes.Buffer
		l.cfg.Report = &logBuf
		putTrunkObstacleChecks(t, f.root)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state='closed'`)
			return err
		})
		id := fileFixtureRequestWith(t, f, "Run criterion check\n", "build", "scout-then-build@v1", requestFence, false)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		var reported bool
		steps := &obstacleRequestSteps{
			t: t, f: f,
			report: func(req run.Request) (string, *landingOffer) {
				if req.NodeID == "work" {
					reported = true
					return wrapExtractedReport(req.RunID, "OBSTACLE: trunk\nCHECKS: "+checksField+"\nBASE: "+base+"\nRESULT: blocked\n"), nil
				}
				return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
			},
		}
		l.cfg.Steps = steps
		result := &LoopResult{}
		for i := 0; i < 6 && !reported; i++ {
			if _, err := l.pass(ctx, result); err != nil {
				t.Fatal(err)
			}
			drainOwned(t, l, result)
		}
		if !reported {
			t.Fatalf("work node did not report: runs=%v", steps.runs)
		}
		return f, l, id, logBuf.String()
	}

	t.Run("named-gate-check", func(t *testing.T) {
		f, l, id, _ := runCase(t, "go-tool/unit, gate-budget-test")
		if d := planFor(t, l, id); d.Action != ActionHold || d.Reason != ReasonObstacleTrunk {
			t.Fatalf("expected trunk obstacle hold, got %+v", d)
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			active, _, err := obstacles.Read(r)
			if err != nil {
				return err
			}
			h, ok := active[id]
			if !ok {
				t.Fatalf("missing obstacle hold for %s", id)
			}
			if h.Mover != "drain" || len(h.Checks) != 2 {
				t.Fatalf("hold = %+v, want mover=drain and 2 checks", h)
			}
			answer, err := Why(r, Pass{AvailableLanes: &l.cfg.Lanes}, l.cfg.Policy, nil)
			if err != nil {
				return err
			}
			if answer.Summary.DrainNext != 1 {
				t.Fatalf("summary = %+v, want drain=1", answer.Summary)
			}
			return nil
		})
	})

	t.Run("unknown-check-id", func(t *testing.T) {
		_, l, id, logs := runCase(t, "go-tool/unit, no-such-check, tillr-docs")
		d := planFor(t, l, id)
		if d.Action != ActionDispatch || d.Reason != ReasonReturned || d.Returned == nil {
			t.Fatalf("expected worker return for unknown check id, got %+v", d)
		}
		var invalidLine string
		for _, line := range strings.Split(logs, "\n") {
			if strings.Contains(line, "named an invalid trunk obstacle") {
				invalidLine = line
				break
			}
		}
		if invalidLine == "" {
			t.Fatalf("missing invalid trunk obstacle line in logs:\n%s", logs)
		}
		for _, want := range []string{
			"go-tool/unit",
			"no-such-check",
			"unknown check id",
			"tillr-docs",
			"not a trunk proof check",
		} {
			if !strings.Contains(invalidLine, want) {
				t.Errorf("invalid trunk obstacle line %q lacks %q", invalidLine, want)
			}
		}
	})

	t.Run("plain-command", func(t *testing.T) {
		const cmd = "pytest tests/test_api.py -k smoke"
		f, l, id, logs := runCase(t, cmd)
		if strings.Contains(logs, "named an invalid trunk obstacle") {
			t.Fatalf("plain command was rejected as invalid:\n%s", logs)
		}
		if d := planFor(t, l, id); d.Action != ActionHold || d.Reason != ReasonObstacleTrunk {
			t.Fatalf("plain command should hold on trunk obstacle, not return to worker: %+v", d)
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			active, _, err := obstacles.Read(r)
			if err != nil {
				return err
			}
			h, ok := active[id]
			if !ok {
				t.Fatalf("missing obstacle hold for %s", id)
			}
			if h.Kind != ObstacleTrunk || h.Mover != "operator" || len(h.Checks) != 0 {
				t.Fatalf("hold = %+v, want kind=trunk mover=operator checks=nil", h)
			}
			if !strings.Contains(h.Reason, cmd) {
				t.Fatalf("hold reason %q lacks command %q", h.Reason, cmd)
			}
			answer, err := Why(r, Pass{AvailableLanes: &l.cfg.Lanes}, l.cfg.Policy, nil)
			if err != nil {
				return err
			}
			if answer.Summary.DrainNext != 1 {
				t.Fatalf("summary = %+v, want drain=1", answer.Summary)
			}
			for _, row := range answer.Rows {
				if row.ItemID != id {
					continue
				}
				if !strings.HasPrefix(row.Mover, "operator; ") || !strings.Contains(row.Why, cmd) {
					t.Fatalf("why row = %+v, want operator naming %q", row, cmd)
				}
			}
			return nil
		})
		// An unrelated trunk proof pass must not auto-release an operator-held plain command.
		runGit(t, f.root, "commit", "--allow-empty", "-qm", "unrelated trunk fix")
		repaired := runGit(t, f.root, "rev-parse", TrunkRef)
		writeGreenProof(t, l, repaired, l.cfg.Now().UTC().Add(time.Minute), []string{"go-tool/unit", "gate-budget-test"})
		if err := l.releaseTrunkAcquittals(ctx); err != nil {
			t.Fatal(err)
		}
		if d := planFor(t, l, id); d.Action != ActionHold || d.Reason != ReasonObstacleTrunk {
			t.Fatalf("unrelated trunk proof released operator-held plain command: %+v", d)
		}
	})
}

// TestAccessObstacleHoldsForOwnerInSamePassWithNoDesignRun verifies that when a build
// worker reports OBSTACLE: access — whether on a document-backed item (BodyRef != "")
// where OBSTACLE: owner would dispatch a design run, or on a filed request — the item is
// held for the owner in the same pass with the worker's words as the question, the run
// count for the design seat is unchanged (0), and AuthorizeRetry releases the hold with
// the worker's words and the owner's answer quoted in subsequent briefs.
func TestAccessObstacleHoldsForOwnerInSamePassWithNoDesignRun(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		isRequest bool
	}{
		{name: "document-backed-build", isRequest: false},
		{name: "filed-request-build", isRequest: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, _ := workflowLoopFixture(t, "")
			l.cfg.Policy.Backends["design-fixture"] = Backend{
				Adapter: "fixture", Model: "design-model",
			}
			l.cfg.Policy.Seats["design"] = "design-fixture"

			var id string
			if tc.isRequest {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(`UPDATE items SET state='closed'`)
					return err
				})
				id = fileFixtureRequestWith(t, f, "Upload fixture bundle to staging S3\n", "build", item.SingleWorkerWorkflow, requestFence, false)
			} else {
				id = "item-b"
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id!='item-b'`)
					return err
				})
			}

			designRunCount := func(r *store.Reader) (int, error) {
				var count int
				err := r.QueryRow(`SELECT COUNT(*) FROM runs WHERE backend = 'design-fixture'`).Scan(&count)
				return count, err
			}

			var beforeDesignRuns int
			fixtureRead(t, f, func(r *store.Reader) error {
				var err error
				beforeDesignRuns, err = designRunCount(r)
				return err
			})
			if beforeDesignRuns != 0 {
				t.Fatalf("initial design run count = %d, want 0", beforeDesignRuns)
			}

			const (
				missingLine  = "AWS_PROFILE host credential for staging S3 bucket"
				evidenceLine = "aws sts get-caller-identity exited 253: Unable to locate credentials"
				wantQuestion = missingLine + " (" + evidenceLine + ")"
			)
			steps := &obstacleRequestSteps{
				t: t, f: f,
				report: func(req run.Request) (string, *landingOffer) {
					if req.Backend == "design-fixture" {
						t.Errorf("unexpected design-seat run dispatched: %+v", req)
					}
					return wrapExtractedReport(req.RunID, "OBSTACLE: access\nMISSING: "+missingLine+"\nEVIDENCE: "+evidenceLine+"\nRESULT: blocked\n"), nil
				},
			}
			l.cfg.Steps = steps
			result := &LoopResult{}

			// Pass 1 dispatches the build run, and drainOwned settles its completion in that
			// same pass — holding the item for the owner immediately with no design run.
			if _, err := l.pass(ctx, result); err != nil {
				t.Fatal(err)
			}
			drainOwned(t, l, result)
			if len(steps.runs) != 1 {
				t.Fatalf("runs after build dispatch = %v, want 1 build run", steps.runs)
			}

			checkSamePassOwnerHold := func() {
				t.Helper()
				fixtureRead(t, f, func(r *store.Reader) error {
					afterDesignRuns, err := designRunCount(r)
					if err != nil {
						return err
					}
					if afterDesignRuns != beforeDesignRuns {
						t.Fatalf("design-seat run count changed: got %d, want %d", afterDesignRuns, beforeDesignRuns)
					}
					var conflicts int
					if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ?`, item.ConflictKind, id).Scan(&conflicts); err != nil {
						return err
					}
					if conflicts != 0 {
						t.Fatalf("item.conflict count = %d, want 0 (no design conflict)", conflicts)
					}
					var state string
					if err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, id).Scan(&state); err != nil {
						return err
					}
					if state != StateBlocked {
						t.Fatalf("state = %q, want %q", state, StateBlocked)
					}
					waiting, _, err := item.ReadWaitingOn(r, id)
					if err != nil {
						return err
					}
					if waiting == nil || waiting.Waiter != "whale" || waiting.Reason != wantQuestion {
						t.Fatalf("waiting_on = %+v, want waiter=whale reason=%q", waiting, wantQuestion)
					}
					active, _, err := obstacles.Read(r)
					if err != nil {
						return err
					}
					h, ok := active[id]
					if !ok {
						t.Fatalf("missing active obstacle hold for %s", id)
					}
					if h.Kind != ObstacleAccess || h.Mover != "drain" || h.ReasonCode() != ReasonObstacleAccess || h.Reason != wantQuestion {
						t.Fatalf("hold = %+v, want kind=access mover=drain reason=%q", h, wantQuestion)
					}
					answer, err := Why(r, Pass{AvailableLanes: &l.cfg.Lanes}, l.cfg.Policy, nil)
					if err != nil {
						return err
					}
					if answer.Summary.OwnerWaiting != 0 || answer.Summary.DesignNext != 0 || answer.Summary.DrainNext != 0 || answer.Summary.Held["blocked"] != 1 {
						t.Fatalf("why summary = %+v, want obstacle-access hold counted without an owner or seat move", answer.Summary)
					}
					for _, row := range answer.Rows {
						if row.ItemID != id {
							continue
						}
						if row.Reason != "blocked" || row.Mover != "whale" || !strings.Contains(row.Why, wantQuestion) {
							t.Fatalf("why row = %+v, want blocked whale waiter why~=%q", row, wantQuestion)
						}
						return nil
					}
					t.Fatalf("missing why row for %s in %+v", id, answer.Rows)
					return nil
				})
			}

			// Verify immediately after the settlement pass (same pass) and after one more
			// pass to confirm no design run is queued or dispatched later either.
			checkSamePassOwnerHold()
			if _, err := l.pass(ctx, result); err != nil {
				t.Fatal(err)
			}
			drainOwned(t, l, result)
			if len(steps.runs) != 1 {
				t.Fatalf("extra runs dispatched while held on owner: %v", steps.runs)
			}
			checkSamePassOwnerHold()

			// Release the hold via AuthorizeRetry and verify the item re-enters retry and
			// carries the worker's access words and owner answer in itemGuidanceBrief.
			const ownerAnswer = "AWS_PROFILE=staging-ci is now configured on the host."
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := AuthorizeRetry(ctx, tx, RetryRequest{
					ItemID: id,
					RunID:  steps.runs[0],
					By:     "owner",
					Why:    ownerAnswer,
					At:     l.cfg.Now().UTC().Add(time.Minute),
				})
				return err
			})
			fixtureRead(t, f, func(r *store.Reader) error {
				var state string
				var waiting sql.NullString
				if err := r.QueryRow(`SELECT state, waiting_on FROM items WHERE item_id = ?`, id).Scan(&state, &waiting); err != nil {
					return err
				}
				if state != "in-queue" || waiting.String != "" {
					t.Fatalf("after retry: state=%q waiting_on=%q, want in-queue with no waiting_on", state, waiting.String)
				}
				answer, err := Why(r, Pass{AvailableLanes: &l.cfg.Lanes}, l.cfg.Policy, nil)
				if err != nil {
					return err
				}
				for _, row := range answer.Rows {
					if row.ItemID == id && row.Reason == ReasonObstacleAccess {
						t.Fatalf("after retry: why row still reports %s: %+v", ReasonObstacleAccess, row)
					}
				}
				return nil
			})
			if d := planFor(t, l, id); d.Action != ActionRetry {
				t.Fatalf("cleared access obstacle did not retry: %+v", d)
			}
			guidance, err := itemGuidanceBrief(ctx, f.storePath, id, f.root)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"## Answered owner questions", missingLine, ownerAnswer} {
				if !strings.Contains(guidance, want) {
					t.Errorf("guidance brief lacks %q:\n%s", want, guidance)
				}
			}
		})
	}
}

// TestAccessObstacleRejectsRepoPathAndGateCheck verifies that wrong worker use of
// OBSTACLE: access — naming an existing repository path or a declared gate check in
// MISSING: — returns the run to its worker as a no-op refusal without holding the owner
// or dispatching a design-seat run.
func TestAccessObstacleRejectsRepoPathAndGateCheck(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name        string
		missingLine string
		wantReason  string
	}{
		{
			name:        "repo-path",
			missingLine: "briefs/item-a.md",
			wantReason:  "path inside the repository",
		},
		{
			name:        "gate-check-id",
			missingLine: "gate-budget-test",
			wantReason:  "repository gate check",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, _ := workflowLoopFixture(t, "")
			putTrunkObstacleChecks(t, f.root)
			l.cfg.Policy.Backends["design-fixture"] = Backend{
				Adapter: "fixture", Model: "design-model",
			}
			l.cfg.Policy.Seats["design"] = "design-fixture"
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id!='item-b'`)
				return err
			})

			steps := &obstacleRequestSteps{
				t: t, f: f,
				report: func(req run.Request) (string, *landingOffer) {
					return wrapExtractedReport(req.RunID, "OBSTACLE: access\nMISSING: "+tc.missingLine+"\nEVIDENCE: missing file\nRESULT: blocked\n"), nil
				},
			}
			l.cfg.Steps = steps
			result := &LoopResult{}
			if _, err := l.pass(ctx, result); err != nil {
				t.Fatal(err)
			}
			drainOwned(t, l, result)

			d := planFor(t, l, "item-b")
			if d.Action != ActionDispatch || d.Reason != ReasonReturned || d.Returned == nil {
				t.Fatalf("expected worker return, got %+v", d)
			}
			if !strings.Contains(d.Returned.Detail, tc.wantReason) {
				t.Fatalf("returned detail %q lacks %q", d.Returned.Detail, tc.wantReason)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var designRuns, holds, conflicts int
				if err := r.QueryRow(`SELECT COUNT(*) FROM runs WHERE backend = 'design-fixture'`).Scan(&designRuns); err != nil {
					return err
				}
				if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, obstacles.HeldKind).Scan(&holds); err != nil {
					return err
				}
				if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, item.ConflictKind).Scan(&conflicts); err != nil {
					return err
				}
				if designRuns != 0 || holds != 0 || conflicts != 0 {
					t.Fatalf("designRuns=%d holds=%d conflicts=%d, want 0/0/0", designRuns, holds, conflicts)
				}
				return nil
			})
		})
	}
}

func TestTrunkObstacleGateCheckWithProseKeptAsEvidence(t *testing.T) {
	ctx := context.Background()

	runCase := func(t *testing.T, checksField string) (refusalLoopFixture, *Loop, string, string) {
		t.Helper()
		f, l, _ := workflowLoopFixture(t, "")
		var logBuf bytes.Buffer
		l.cfg.Report = &logBuf
		putTrunkObstacleChecks(t, f.root)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state='closed'`)
			return err
		})
		id := fileFixtureRequestWith(t, f, "Run criterion check\n", "build", "scout-then-build@v1", requestFence, false)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		var reported bool
		steps := &obstacleRequestSteps{
			t: t, f: f,
			report: func(req run.Request) (string, *landingOffer) {
				if req.NodeID == "work" {
					reported = true
					return wrapExtractedReport(req.RunID, "OBSTACLE: trunk\nCHECKS: "+checksField+"\nBASE: "+base+"\nRESULT: blocked\n"), nil
				}
				return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
			},
		}
		l.cfg.Steps = steps
		result := &LoopResult{}
		for i := 0; i < 6 && !reported; i++ {
			if _, err := l.pass(ctx, result); err != nil {
				t.Fatal(err)
			}
			drainOwned(t, l, result)
		}
		if !reported {
			t.Fatalf("work node did not report: runs=%v", steps.runs)
		}
		return f, l, id, logBuf.String()
	}

	t.Run("known-id-followed-by-prose", func(t *testing.T) {
		const prose = "passes when run alone"
		f, l, id, logs := runCase(t, "go-tool/unit "+prose)
		if strings.Contains(logs, "named an invalid trunk obstacle") {
			t.Fatalf("known check id with prose was rejected as invalid:\n%s", logs)
		}
		if d := planFor(t, l, id); d.Action != ActionHold || d.Reason != ReasonObstacleTrunk {
			t.Fatalf("expected trunk obstacle hold, got %+v", d)
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			active, _, err := obstacles.Read(r)
			if err != nil {
				return err
			}
			h, ok := active[id]
			if !ok {
				t.Fatalf("missing obstacle hold for %s", id)
			}
			if h.Mover != "drain" || len(h.Checks) != 1 || h.Checks[0] != "go-tool/unit" {
				t.Fatalf("hold = %+v, want mover=drain and checks=[go-tool/unit]", h)
			}
			if !strings.Contains(h.Fields["EVIDENCE"], prose) {
				t.Fatalf("hold.Fields[EVIDENCE] = %q, want %q", h.Fields["EVIDENCE"], prose)
			}
			var noOps int
			if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind = ? AND json_extract(payload, '$.item_id') = ? AND json_extract(payload, '$.step') = ?`,
				RefusalKind, id, RefusalNoOp).Scan(&noOps); err != nil {
				return err
			}
			if noOps != 0 {
				t.Fatalf("recorded %d no-op refusals, want 0", noOps)
			}
			return nil
		})
	})

	t.Run("unknown-first-word-still-rejected", func(t *testing.T) {
		_, l, id, logs := runCase(t, "no-such-check passes when run alone")
		d := planFor(t, l, id)
		if d.Action != ActionDispatch || d.Reason != ReasonReturned || d.Returned == nil {
			t.Fatalf("expected worker return for unknown first word, got %+v", d)
		}
		if !strings.Contains(logs, "named an invalid trunk obstacle") || !strings.Contains(d.Returned.Detail, "not a check id or command") {
			t.Fatalf("expected existing invalid trunk obstacle detail, logs=%q detail=%q", logs, d.Returned.Detail)
		}
	})
}

func TestFiledRequestSeatObstacleDesignSeatRecordsSplit(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	l.cfg.Policy.Seats["design"] = "fixture"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	id := fileFixtureRequestWith(t, f, "Implement feature X and feature Y.\n", "build", item.SingleWorkerWorkflow, requestFence, false)
	base := runGit(t, f.root, "rev-parse", TrunkRef)

	workerReq := run.Request{ItemID: id, RunID: "run-" + id + "-a1", LaneID: "lane-1", Backend: "fixture"}
	workerDec := Decision{ItemID: id, LaneID: "lane-1", Seat: "build", RunRequest: &workerReq, NodeBaseSHA: base}
	if err := l.reportedBlock(ctx, workerDec, "OBSTACLE: seat\nTRIED: combined build\nMISSING: independent verification for X and Y\nRESULT: blocked\n"); err != nil {
		t.Fatalf("reportedBlock: %v", err)
	}

	c, ok := conflictOf(t, f, id)
	if !ok || c.Status != "raised" || c.WaitingOn != "design" || c.ObstacleKind != ObstacleSeat {
		t.Fatalf("conflict after seat obstacle = %+v (ok=%v), want raised/design/seat", c, ok)
	}

	d := planFor(t, l, id)
	if d.Action != ActionDispatch || d.Seat != "design" || d.Reason != ReasonConflictDesign {
		t.Fatalf("planner decision = %+v, want dispatch to design for conflict", d)
	}

	designRunID := "run-" + id + "-a2"
	designReq := run.Request{ItemID: id, RunID: designRunID, LaneID: "lane-1", Backend: "designer"}
	designDec := Decision{ItemID: id, LaneID: "lane-1", Seat: "design", BlockConflict: &c, RunRequest: &designReq, NodeBaseSHA: base}
	durableDir := run.DurableDir(l.laneDirPath("lane-1"), designRunID)
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	reqTrue := true
	splitStmt := item.SplitStatement{
		Parts: []item.SplitPart{
			{Label: "a", Title: "Implement feature X", Share: "Implement feature X.", Required: &reqTrue, Criteria: []string{"Feature X works"}},
			{Label: "b", Title: "Implement feature Y", Share: "Implement feature Y.", Required: &reqTrue, Criteria: []string{"Feature Y works"}},
		},
		Coverage: map[string][]item.SplitCoverage{},
	}
	raw, _ := json.Marshal(splitStmt)
	if err := os.WriteFile(filepath.Join(durableDir, rewriteSplitFile), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	out, handled := l.settleFiledRequestConflictNoCommit(ctx, designDec, designReq, "lane-1", base, base, "RESULT: done\n", l.cfg.Now().UTC())
	if !handled || out.err != nil {
		t.Fatalf("settleFiledRequestConflictNoCommit = (%+v, handled=%v), want handled with no err", out, handled)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		conflicts, err := item.ReadConflicts(r)
		if err != nil {
			return err
		}
		got, ok := conflicts[id]
		if !ok || got.Status != "closed" || got.AnswerDetail != "Split statement filed" {
			t.Fatalf("parent conflict = %+v (ok=%v), want closed split", got, ok)
		}
		var splits int
		if err := r.QueryRow(`SELECT COUNT(*) FROM item_splits WHERE parent_id = ?`, id).Scan(&splits); err != nil {
			return err
		}
		if splits != 1 {
			t.Fatalf("item_splits count = %d, want 1", splits)
		}
		var children int
		if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE state = 'in-queue' AND item_id != ?`, id).Scan(&children); err != nil {
			return err
		}
		if children != 2 {
			t.Fatalf("child items count = %d, want 2", children)
		}
		return nil
	})
}

// A no-op design continuation that emits OBSTACLE: owner names no new commit. When the item's
// design document already has an open Vantage OQ committed on trunk, the item parks on that
// question, even though the questions index cached at an older trunk commit does not list it.
// Without such a question the report still routes to the conflict-whale.
func TestNoOpDesignOwnerObstacleParksOnCommittedOpenQuestion(t *testing.T) {
	const doc = "docs/design/item-a.md"
	const report = "OBSTACLE: owner\nQUESTION: Should resumable runs keep the old checkpoint?\nRESULT: blocked\n"
	cases := []struct {
		name     string
		question string
		parked   bool
	}{
		{name: "open OQ committed on trunk", question: "1. 💬 **OQ-A1: Keep the checkpoint?**\n\n   <!-- vantage: question id=OQ-A1 -->\n", parked: true},
		{name: "no open OQ", question: "# Design\n\nNo questions here.\n", parked: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRefusalLoopFixture(t, "item-a")
			l := f.loop(t, &recordingSteps{}, &itemContentStager{})
			l.cfg.Policy = &Policy{
				Seats:    map[string]string{"build": "fixture", "design": "fixture"},
				Backends: map[string]Backend{"fixture": {Adapter: "fixture"}},
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET seat='design', design_doc=?, body_ref='docs/design/item-a.md#spec' WHERE item_id='item-a'`, doc)
				return err
			})
			older := runGit(t, f.root, "rev-parse", "HEAD")
			trunk := commitFilesForTest(t, f.root, map[string]string{doc: tc.question}, "docs: record open question")
			// The cached index was read at the commit before the question landed: it lags trunk.
			l.actors.SetLastGoodIndex(bgactors.IndexSnapshot{Questions: vantage.Preloaded(f.root, vantage.IndexError(errors.New("index read before the question landed"))), TrunkSHA: older, ReadAt: l.cfg.Now()})
			l.syncedSHA = trunk

			d := Decision{
				ItemID:     "item-a",
				Seat:       "design",
				RunRequest: &run.Request{RunID: "run-item-a-a1", ItemID: "item-a", Backend: "fixture"},
			}
			if err := l.reportedBlock(context.Background(), d, report); err != nil {
				t.Fatalf("reportedBlock: %v", err)
			}

			var parkedOn []string
			fixtureRead(t, f, func(r *store.Reader) error {
				rows, err := r.Query(`SELECT ref_key FROM item_question_waits WHERE item_id='item-a' AND source='worker-obstacle'`)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var key string
					if err := rows.Scan(&key); err != nil {
						return err
					}
					parkedOn = append(parkedOn, key)
				}
				return rows.Err()
			})
			c, hasConflict := conflictOf(t, f, "item-a")
			if tc.parked {
				if len(parkedOn) != 1 || parkedOn[0] != doc+"#OQ-A1" {
					t.Fatalf("worker-obstacle waits = %v, want [%s#OQ-A1]", parkedOn, doc)
				}
				if hasConflict && c.Status == "whale" {
					t.Fatalf("conflict routed to the whale: %+v", c)
				}
				return
			}
			if len(parkedOn) != 0 {
				t.Fatalf("parked with no open question: %v", parkedOn)
			}
			if !hasConflict || c.Status != "whale" || c.WaitingOn != "whale" {
				t.Fatalf("conflict = %+v (ok=%v), want status=whale", c, hasConflict)
			}
		})
	}
}

// When the trunk refresh of the questions index fails, the only index left is the cached one,
// read at an older commit. That cache still lists an open question which trunk has since
// removed, so the no-op design owner obstacle must not park on it: the item routes to the
// conflict-whale as it does without any open question.
func TestNoOpDesignOwnerObstacleDoesNotParkOnStaleCacheAfterFailedRefresh(t *testing.T) {
	const doc = "docs/design/item-a.md"
	const report = "OBSTACLE: owner\nQUESTION: Should resumable runs keep the old checkpoint?\nRESULT: blocked\n"
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	l.cfg.Policy = &Policy{
		Seats:    map[string]string{"build": "fixture", "design": "fixture"},
		Backends: map[string]Backend{"fixture": {Adapter: "fixture"}},
	}
	l.cfg.QuestionsCmd = []string{"false"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET seat='design', design_doc=?, body_ref='docs/design/item-a.md#spec' WHERE item_id='item-a'`, doc)
		return err
	})
	older := runGit(t, f.root, "rev-parse", "HEAD")
	trunk := commitFilesForTest(t, f.root, map[string]string{doc: "# Design\n\nNo questions here.\n"}, "docs: answer the question")
	raw := `{"index": {"documents": [{"path": "` + doc + `", "stage": "DESIGN", "questions": [{"id": "OQ-OLD", "state": "open", "title": "Old question", "blockedOn": []}]}]}}`
	idx := vantage.ParseIndex([]byte(raw), "test-index")
	if err := idx.Err(); err != nil {
		t.Fatal(err)
	}
	l.actors.SetLastGoodIndex(bgactors.IndexSnapshot{Questions: vantage.Preloaded(f.root, idx), TrunkSHA: older, ReadAt: l.cfg.Now()})
	// The pass's own question source still lists the obsolete question too: the fallback must
	// not answer from it either.
	l.questions = vantage.Preloaded(f.root, idx)
	l.syncedSHA = trunk

	d := Decision{
		ItemID:     "item-a",
		Seat:       "design",
		RunRequest: &run.Request{RunID: "run-item-a-a1", ItemID: "item-a", Backend: "fixture"},
	}
	if err := l.reportedBlock(context.Background(), d, report); err != nil {
		t.Fatalf("reportedBlock: %v", err)
	}

	var parkedOn []string
	fixtureRead(t, f, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT ref_key FROM item_question_waits WHERE item_id='item-a' AND source='worker-obstacle'`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				return err
			}
			parkedOn = append(parkedOn, key)
		}
		return rows.Err()
	})
	if len(parkedOn) != 0 {
		t.Fatalf("parked on a stale cached question: %v", parkedOn)
	}
	c, hasConflict := conflictOf(t, f, "item-a")
	if !hasConflict || c.Status != "whale" || c.WaitingOn != "whale" {
		t.Fatalf("conflict = %+v (ok=%v), want status=whale", c, hasConflict)
	}
}

// TestSyncDesignOwnerObstacleParksOnCommittedOpenQuestion verifies that a sync-design
// item (both without a block conflict and with an active block conflict) parks on a
// committed open Vantage OQ cited by bare question ID even when multiple OQs are open.
func TestSyncDesignOwnerObstacleParksOnCommittedOpenQuestion(t *testing.T) {
	const doc = "docs/design/item-sync.md"
	const report = "OBSTACLE: owner\nQUESTION: Owner ruling needed on OQ-TP1 and OQ-TP2.\nRESULT: blocked\n"
	const docBody = "" +
		"1. **OQ-TP1: First open question?**\n\n   <!-- vantage: question id=OQ-TP1 -->\n\n" +
		"2. **OQ-TP2: Second open question?**\n\n   <!-- vantage: question id=OQ-TP2 -->\n"

	for _, withConflict := range []bool{false, true} {
		name := "no-conflict"
		if withConflict {
			name = "with-conflict"
		}
		t.Run(name, func(t *testing.T) {
			f := newRefusalLoopFixture(t, "item-design-sync-a")
			l := f.loop(t, &recordingSteps{}, &itemContentStager{})
			l.cfg.Policy = &Policy{
				Seats:    map[string]string{"build": "fixture", "design": "fixture"},
				Backends: map[string]Backend{"fixture": {Adapter: "fixture"}},
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET seat='design', intake_source='sync-design', design_doc=?, body_ref='docs/design/item-sync.md#spec' WHERE item_id='item-design-sync-a'`, doc)
				return err
			})
			trunk := commitFilesForTest(t, f.root, map[string]string{doc: docBody}, "docs: record multiple open questions")
			l.syncedSHA = trunk

			if withConflict {
				if err := l.saveBlockConflict(context.Background(), item.Conflict{
					ConflictID: "cf-1",
					ItemID:     "item-design-sync-a",
					RunID:      "run-item-design-sync-a-a0",
					Text:       "worker blocked",
					Status:     "raised",
					WaitingOn:  "design",
				}); err != nil {
					t.Fatalf("saveBlockConflict: %v", err)
				}
			}

			d := Decision{
				ItemID:       "item-design-sync-a",
				IntakeSource: "sync-design",
				Seat:         "design",
				RunRequest:   &run.Request{RunID: "run-item-design-sync-a-a1", ItemID: "item-design-sync-a", Backend: "fixture"},
			}
			if err := l.reportedBlock(context.Background(), d, report); err != nil {
				t.Fatalf("reportedBlock: %v", err)
			}

			var parkedOn []string
			fixtureRead(t, f, func(r *store.Reader) error {
				rows, err := r.Query(`SELECT ref_key FROM item_question_waits WHERE item_id='item-design-sync-a' AND source='worker-obstacle'`)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var key string
					if err := rows.Scan(&key); err != nil {
						return err
					}
					parkedOn = append(parkedOn, key)
				}
				return rows.Err()
			})
			if len(parkedOn) != 1 || parkedOn[0] != doc+"#OQ-TP1" {
				t.Fatalf("worker-obstacle waits = %v, want [%s#OQ-TP1]", parkedOn, doc)
			}
			c, hasConflict := conflictOf(t, f, "item-design-sync-a")
			if hasConflict && c.Status == "whale" {
				t.Fatalf("conflict routed to the whale: %+v", c)
			}
		})
	}
}

func TestObstacleAccessConditionKeepsKeyApartFromLabel(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	const key, label = "gpu driver", "GPU Driver Loaded"
	l.cfg.PostLanding.Conditions = map[string]settings.Condition{
		key: {Key: key, Label: label, Probe: []string{"/bin/false"}, Interval: 30 * time.Second, Timeout: 5 * time.Second},
	}
	cfgText := "[conditions.\"gpu driver\"]\nlabel = \"GPU Driver Loaded\"\nprobe = [\"/bin/false\"]\ninterval = \"30s\"\n"
	if err := os.WriteFile(filepath.Join(f.root, ".tillr.toml"), []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}
	obs := parseObstacle("OBSTACLE: access\nCONDITION: GPU driver\nMISSING: no GPU device\nEVIDENCE: nvidia-smi failed\nRESULT: blocked\n")
	if obs.Problem != "" {
		t.Fatalf("parse obstacle: %s", obs.Problem)
	}
	if err := l.recordObstacleHold(ctx, Decision{
		ItemID: "item-a", RunRequest: &run.Request{ItemID: "item-a", RunID: "run-item-a-a1"},
	}, obs); err != nil {
		t.Fatal(err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		waits, err := item.ReadConditionWaits(r)
		if err != nil {
			return err
		}
		if got := waits["item-a"]; len(got) != 1 || got[0].ConditionKey != key || got[0].Label != label {
			t.Fatalf("condition waits = %+v, want key %q with label %q", got, key, label)
		}
		var declared int
		if err := r.QueryRow(`SELECT probe_declared FROM outside_conditions WHERE condition_key = ?`, key).Scan(&declared); err != nil {
			return err
		}
		if declared != 1 {
			t.Fatalf("probe_declared = %d, want 1", declared)
		}
		return nil
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := declareConditionProbe(tx, "no such condition", label); err == nil {
			t.Fatal("declaring a probe for an unrecorded condition succeeded")
		}
		return nil
	})
}

func TestParkOnTrunkOpenQuestionParksAllOpenWhenQuestionOmitted(t *testing.T) {
	const doc = "docs/design/license-transition.md"
	const docBody = "" +
		"1. **OQ-LT1: First open question?**\n\n   <!-- vantage: question id=OQ-LT1 -->\n\n" +
		"2. **OQ-LT2: Second open question?**\n\n   <!-- vantage: question id=OQ-LT2 -->\n"

	f, l := passFixture(t, "item-design-sync-a")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET design_doc = ? WHERE item_id = 'item-design-sync-a'`, doc)
		return err
	})
	trunk := commitFilesForTest(t, f.root, map[string]string{doc: docBody}, "docs: record two open questions")
	l.syncedSHA = trunk

	obs := parseObstacle("OBSTACLE: owner\nMISSING: owner decision on open questions\nEVIDENCE: both OQs open on trunk\nRESULT: blocked\n")
	if obs.Kind != ObstacleOwner || obs.Field("QUESTION") != "" {
		t.Fatalf("parse obstacle: got kind=%q question=%q, want owner with omitted QUESTION", obs.Kind, obs.Field("QUESTION"))
	}
	parked, err := l.parkOnTrunkOpenQuestion(context.Background(), Decision{
		ItemID: "item-design-sync-a",
		Seat:   "design",
	}, obs)
	if err != nil {
		t.Fatalf("parkOnTrunkOpenQuestion: %v", err)
	}
	if !parked {
		t.Fatal("parkOnTrunkOpenQuestion = false, want true when doc has >=2 open OQs and QUESTION is omitted")
	}
	var parkedOn []string
	fixtureRead(t, f, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT ref_key FROM item_question_waits WHERE item_id='item-design-sync-a' AND source='worker-obstacle' ORDER BY ref_key`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				return err
			}
			parkedOn = append(parkedOn, key)
		}
		return rows.Err()
	})
	if len(parkedOn) != 2 || parkedOn[0] != doc+"#OQ-LT1" || parkedOn[1] != doc+"#OQ-LT2" {
		t.Fatalf("worker-obstacle waits = %v, want [%s#OQ-LT1 %s#OQ-LT2]", parkedOn, doc, doc)
	}
}
