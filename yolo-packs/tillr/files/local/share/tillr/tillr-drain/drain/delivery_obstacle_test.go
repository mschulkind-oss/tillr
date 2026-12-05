package drain

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

const deliveryFooter = "OBSTACLE: delivery\nFORK: pi-min\nRESULT: blocked\n"

// deliveryObstacleRun settles one report the way a worker ends it: as a footer, or as the
// `obstacle` tool call. It answers the fixture's loop, the work and the lane directory.
func deliveryObstacleRun(t *testing.T, forks, report string, tool bool, dirty bool) (refusalLoopFixture, *Loop, *pendingWork) {
	t.Helper()
	f, l, work := obstacleFixture(t, &obstacleSteps{}, "item-a")
	if forks != "" {
		if err := os.MkdirAll(filepath.Join(f.root, "bin"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.root, "bin", "pi-forks.list"), []byte(forks), 0644); err != nil {
			t.Fatal(err)
		}
	}
	d := work.Decision
	target := l.laneTarget(d.LaneID)
	runGit(t, target, "reset", "-q", "--hard", work.BaseSHA)
	if dirty {
		if err := os.WriteFile(filepath.Join(target, "half-done.txt"), []byte("work\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	session := filepath.Join(l.laneDirPath(d.LaneID), SessionIDFile)
	if err := os.WriteFile(session, []byte("11111111-1111-4111-8111-111111111111\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(l.laneDirPath(d.LaneID), FenceFile), []byte(""), 0644); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO workflow_selections(item_id,workflow,source,graph,judge_graph,judge_attempt) VALUES('item-a','single-worker@v1','default','{}','{"x":1}',1)
ON CONFLICT(item_id) DO UPDATE SET judge_graph='{"x":1}'`)
		return err
	})
	if tool {
		obs := parseObstacle(report)
		dir := run.DurableDir(l.laneDirPath(d.LaneID), d.RunRequest.RunID)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(RunDir(f.root, d.RunRequest.RunID), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(RunDir(f.root, d.RunRequest.RunID), endingCapabilityFile), []byte(run.EndingCallSuspends+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		fields := map[string]string{}
		for k, v := range obs.Fields {
			fields[strings.ToLower(k)] = v
		}
		if err := writeLandingArtifact(dir, landingOfferFile, landingOffer{CallID: "call-obs", Tool: "obstacle", Base: work.BaseSHA, Obstacle: &landingOfferObstacle{Kind: obs.Kind, Fields: fields}}); err != nil {
			t.Fatal(err)
		}
		report = ""
	}
	settleReport(t, f, l, work, report)
	return f, l, work
}

func TestDeliveryObstacleRestagesOntoTheFork(t *testing.T) {
	for _, tool := range []bool{false, true} {
		for _, dirty := range []bool{false, true} {
			name := map[bool]string{false: "footer", true: "tool"}[tool] + "/" + map[bool]string{false: "clean", true: "dirty"}[dirty]
			t.Run(name, func(t *testing.T) {
				f, l, work := deliveryObstacleRun(t, "pi-min mschulkind-oss/tillr-pi\n", deliveryFooter, tool, dirty)
				d := work.Decision
				got, err := boundary.RecordedDelivery(context.Background(), f.storePath, "item-a")
				if err != nil {
					t.Fatal(err)
				}
				want := boundary.DeliveryDecision{Kind: "fork", Fork: "pi-min"}
				if dirty {
					want.Kind = "both"
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("delivery %+v, want %+v", got, want)
				}
				if _, err := os.Stat(filepath.Join(l.laneDirPath(d.LaneID), SessionIDFile)); !os.IsNotExist(err) {
					t.Fatalf("the repository session survived: %v", err)
				}
				var judge string
				fixtureWrite(t, f, func(tx *store.Tx) error {
					return tx.QueryRow(`SELECT judge_graph FROM workflow_selections WHERE item_id='item-a'`).Scan(&judge)
				})
				if judge != "" {
					t.Fatalf("judge_graph %q", judge)
				}
				if c, ok := conflictOf(t, f, "item-a"); ok {
					t.Fatalf("a design conflict was opened: %+v", c)
				}
				refs := runGit(t, f.root, "for-each-ref", "refs/tillr/preserved/")
				if dirty != strings.Contains(refs, d.RunRequest.RunID) {
					t.Fatalf("preserved refs %q with dirty=%v", refs, dirty)
				}
			})
		}
	}
}

func TestDeliveryObstacleThatDoesNotApplyGoesBackToItsWorker(t *testing.T) {
	cases := []struct {
		name, forks, report, want string
	}{
		{"unknown fork", "pi-min x\nother y\n", "OBSTACLE: delivery\nFORK: nope\nRESULT: blocked\n", "other, pi-min"},
		{"no forks", "", deliveryFooter, "declares no forks"},
	}
	for _, c := range cases {
		for _, tool := range []bool{false, true} {
			t.Run(c.name, func(t *testing.T) {
				f, _, work := deliveryObstacleRun(t, c.forks, c.report, tool, false)
				p := refusalOf(t, f, work.Decision.RunRequest.RunID)
				if p.Step != RefusalNoOp || !strings.Contains(p.Detail, c.want) {
					t.Fatalf("refusal %+v", p)
				}
				got, err := boundary.RecordedDelivery(context.Background(), f.storePath, "item-a")
				if err != nil || got.Kind != "" {
					t.Fatalf("delivery %+v %v", got, err)
				}
				if conf, ok := conflictOf(t, f, "item-a"); ok {
					t.Fatalf("a design conflict was opened: %+v", conf)
				}
			})
		}
	}
}

func TestDeliveryObstacleCaseProblems(t *testing.T) {
	t.Parallel()
	known := map[string]bool{"pi-min": true}
	for name, c := range map[string]boundary.DeliveryObstacleCase{
		"generated": {Fork: "pi-min", Known: known, GeneratedRepair: true},
		"staged":    {Fork: "pi-min", Known: known, ForkStaged: true},
		"landed":    {Fork: "pi-min", Known: known, Recorded: boundary.DeliveryDecision{Kind: "both", Fork: "pi-min", ForkLanded: "abc"}},
		"unknown":   {Fork: "x", Known: known},
	} {
		if c.Problem() == "" {
			t.Errorf("%s: no problem", name)
		}
	}
	if p := (boundary.DeliveryObstacleCase{Fork: "pi-min", Known: known}).Problem(); p != "" {
		t.Errorf("valid case refused: %s", p)
	}
}

// deliveryNodeSteps runs a classify -> work graph: the classifier records the repository as
// the target, and the writing node commits some work, leaves a file uncommitted, and ends
// with the given report.
type deliveryNodeSteps struct {
	*workflowSteps
	planned *plannedVerifySteps
	report  string
	ended   int
}

func (s *deliveryNodeSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
	write := req.NodeID == "work" || req.NodeID == "work/piece-one"
	if req.NodeID == "classify" || (s.planned != nil && req.NodeID == "plan") {
		dir := nodeOutputsDir(s.f.root, req.RunID)
		if err := os.MkdirAll(dir, 0755); err != nil {
			return run.Record{}, "", err
		}
		writeForkFile(s.t, filepath.Join(dir, deliveryOutput), `{"kind":"repo","write_paths":["a.txt"]}`)
	}
	var rec run.Record
	var report string
	var err error
	if s.planned != nil {
		if write {
			// The planned build's piece commits its work, then ends in the obstacle.
			rec, report, err = s.planned.Run(ctx, req)
		} else {
			return s.planned.Run(ctx, req)
		}
	} else {
		if !write {
			return s.simple(req, "RESULT: done\n")
		}
		if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0755); err != nil {
			return run.Record{}, "", err
		}
		writeForkFile(s.t, filepath.Join(target, "tools/item-a/partial.txt"), "partial\n")
		runGit(s.t, target, "add", "tools/item-a/partial.txt")
		runGit(s.t, target, "commit", "-qm", "partial work")
		return s.simple(req, s.report)
	}
	if err != nil {
		return rec, report, err
	}
	writeForkFile(s.t, filepath.Join(target, "tools/item-a/half-done.txt"), "dirty\n")
	path := filepath.Join(run.DurableDir(filepath.Join(s.f.laneRoot, req.LaneID), req.RunID), "report.md")
	writeForkFile(s.t, path, s.report)
	s.ended++
	return rec, s.report, nil
}

func (s *deliveryNodeSteps) simple(req run.Request, report string) (run.Record, string, error) {
	path := filepath.Join(s.f.laneRoot, req.LaneID, "report.md")
	writeForkFile(s.t, path, report)
	rec := run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:00Z", ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: path}}}
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	if req.NodeID == "work" {
		s.ended++
	}
	return rec, report, nil
}

func TestDeliveryObstacleSettlesOnWorkflowWritingNodes(t *testing.T) {
	for _, workflow := range []string{"single-worker@v1", "planned-build@v1"} {
		for name, c := range map[string]struct{ report, kind string }{
			"restage": {"OBSTACLE: delivery\nFORK: pi\nRESULT: blocked\n", "both"},
			"unknown": {"OBSTACLE: delivery\nFORK: nope\nRESULT: blocked\n", ""},
		} {
			t.Run(workflow+"/"+name, func(t *testing.T) {
				var f refusalLoopFixture
				var l *Loop
				var base *workflowSteps
				if workflow == "planned-build@v1" {
					f, l, base = plannedFixture(t)
					raw, err := os.ReadFile(filepath.Join("..", "..", "..", "config/tillr/plan-guidance.md"))
					if err != nil {
						t.Fatal(err)
					}
					writeForkFile(t, filepath.Join(f.root, "config/tillr/plan-guidance.md"), string(raw))
				} else {
					f, l, base = workflowLoopFixture(t, "")
					l.cfg.Policy.Seats["classify"] = "fixture"
					fixtureWrite(t, f, func(tx *store.Tx) error {
						_, err := tx.Exec(`UPDATE items SET workflow='single-worker@v1',allowed_paths='["tools/item-a/"]' WHERE item_id='item-a'`)
						return err
					})
				}
				if err := os.MkdirAll(filepath.Join(f.root, "bin"), 0755); err != nil {
					t.Fatal(err)
				}
				writeForkFile(t, filepath.Join(f.root, "bin/pi-forks.list"), "upstream/pi patch/pi\n")
				steps := &deliveryNodeSteps{workflowSteps: base, report: c.report}
				if workflow == "planned-build@v1" {
					steps.planned = &plannedVerifySteps{workflowSteps: base}
				}
				l.cfg.Steps = steps
				for i := 0; i < 25 && steps.ended == 0; i++ {
					graphPass(t, l, &LoopResult{})
				}
				if steps.ended == 0 {
					t.Fatalf("the writing node never ran: %+v", steps.runs)
				}
				if c.kind != "" || workflow != singleWorkerWorkflow {
					graphPass(t, l, &LoopResult{})
				}
				got, err := boundary.RecordedDelivery(context.Background(), f.storePath, "item-a")
				if err != nil {
					t.Fatal(err)
				}
				if c.kind != "" && (got.Kind != c.kind || got.Fork != "pi") {
					t.Fatalf("delivery %+v, want %s on pi", got, c.kind)
				}
				if c.kind == "" && got.Kind != "repo" {
					t.Fatalf("an unknown fork changed delivery: %+v", got)
				}
				if conf, ok := conflictOf(t, f, "item-a"); ok {
					t.Fatalf("a design conflict was opened: %+v", conf)
				}
				fixtureRead(t, f, func(r *store.Reader) error {
					var n int
					err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND json_extract(payload,'$.step')=?`, RefusalKind, RefusalNoOp).Scan(&n)
					if err == nil && (n > 0) != (c.kind == "") {
						t.Errorf("no-op refusals=%d for %q", n, c.kind)
					}
					return err
				})
			})
		}
	}
}
