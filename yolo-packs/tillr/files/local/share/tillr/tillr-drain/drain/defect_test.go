package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/holdcause"
	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestFileDefectItemDeduplicatesMultipleLanesByNormalizedCommand(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")

	obs1 := Obstacle{
		Kind: ObstacleTooling,
		Fields: map[string]string{
			"COMMAND":  "just check-ci",
			"PATHS":    "tools/gate/checks/ci.json",
			"EVIDENCE": "open /tmp/tc-11111-1: no such file or directory",
		},
	}
	obs2 := Obstacle{
		Kind: ObstacleTooling,
		Fields: map[string]string{
			"COMMAND":  "just  check-ci",
			"PATHS":    "tools/tillr-gate/run.go",
			"EVIDENCE": "open /tmp/tc-22222-3: no such file or directory",
		},
	}
	obs3 := Obstacle{
		Kind: ObstacleTooling,
		Fields: map[string]string{
			"COMMAND":  "just check-ci",
			"PATHS":    "tools/tillr-drain/drain/defect.go",
			"EVIDENCE": "check-ci failed in /lanes/item-lane-3/worktree",
		},
	}

	id1, err := l.fileDefectItem(ctx, "item-lane-1", obs1)
	if err != nil {
		t.Fatalf("first fileDefectItem: %v", err)
	}
	id2, err := l.fileDefectItem(ctx, "item-lane-2", obs2)
	if err != nil {
		t.Fatalf("second fileDefectItem: %v", err)
	}
	id3, err := l.fileDefectItem(ctx, "item-lane-3", obs3)
	if err != nil {
		t.Fatalf("third fileDefectItem: %v", err)
	}
	if id2 != id1 || id3 != id1 {
		t.Fatalf("expected all lanes to attach to %s, got id2=%s id3=%s", id1, id2, id3)
	}

	// Verify only one defect-* item exists and allowed_paths was not widened (OQ-TSM1 / R-VO2).
	fixtureRead(t, f, func(r *store.Reader) error {
		var count int
		if err := r.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE 'defect-%'`).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			t.Fatalf("defect item count = %d, want 1", count)
		}
		var rawPaths string
		if err := r.QueryRow(`SELECT COALESCE(allowed_paths, '[]') FROM items WHERE item_id = ?`, id1).Scan(&rawPaths); err != nil {
			return err
		}
		var paths []string
		if err := json.Unmarshal([]byte(rawPaths), &paths); err != nil {
			return err
		}
		if len(paths) != 1 || paths[0] != "tools/gate/checks/ci.json" {
			t.Fatalf("allowed_paths = %v, want [tools/gate/checks/ci.json] (must not widen)", paths)
		}
		return nil
	})

	// A different normalized command with a different error files a distinct defect-* item.
	other := Obstacle{
		Kind: ObstacleTooling,
		Fields: map[string]string{
			"COMMAND":  "just lint",
			"PATHS":    "tools/tillr-gate/run.go",
			"EVIDENCE": "golangci-lint failed: unused var",
		},
	}
	otherID, err := l.fileDefectItem(ctx, "item-lane-4", other)
	if err != nil {
		t.Fatalf("other command fileDefectItem: %v", err)
	}
	if otherID == id1 {
		t.Fatalf("expected different command to file distinct defect item, got %s", otherID)
	}

	// Once id1 is terminal (landed), a new report for the same command with different PATHS files a new defect item.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, StateLanded, id1)
		return err
	})
	afterLanded := Obstacle{
		Kind: ObstacleTooling,
		Fields: map[string]string{
			"COMMAND":  "just check-ci",
			"PATHS":    "tools/tillr-drain/drain/other.go",
			"EVIDENCE": "open /tmp/tc-33333-1: no such file or directory",
		},
	}
	newID, err := l.fileDefectItem(ctx, "item-lane-5", afterLanded)
	if err != nil {
		t.Fatalf("post-landed fileDefectItem: %v", err)
	}
	if newID == id1 {
		t.Fatalf("expected new defect item after %s landed, got %s", id1, newID)
	}
}

func TestFileDefectItemRejectsLaneLocalScratchCommand(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	obs := Obstacle{Kind: ObstacleTooling, Fields: map[string]string{
		"COMMAND":  `env OUT=.tillr/items/item-a/scratch/run-1 go test ./...`,
		"PATHS":    "tools/tillr-drain/",
		"EVIDENCE": "failed",
	}}
	if id, err := l.fileDefectItem(ctx, "item-a", obs); err == nil || id != "" || !strings.Contains(err.Error(), "fresh repo worktree") {
		t.Fatalf("fileDefectItem = (%q, %v), want reproducibility refusal", id, err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var count int
		if err := r.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE 'defect-%'`).Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			t.Fatalf("defect item count = %d, want 0", count)
		}
		return nil
	})
}

func TestHoldToolingDefectReturnsAdHocShellFailureToWorker(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	command := `python3 -c "print('probe')"`
	evidence := "transient probe output: pid=1234"
	d := Decision{ItemID: "item-a", LaneID: "lane-1", RunRequest: &run.Request{RunID: "run-ad-hoc-shell", ItemID: "item-a"}}
	obs := Obstacle{Kind: ObstacleTooling, Fields: map[string]string{
		"COMMAND": command, "EVIDENCE": evidence, "PATHS": "missing/ad-hoc-path",
	}}
	if err := l.holdToolingDefect(ctx, d, obs); err != nil {
		t.Fatalf("holdToolingDefect: %v", err)
	}

	p := refusalOf(t, f, d.RunRequest.RunID)
	if p.Step != RefusalNoOp || p.Evidence != triage.EphemeralToolingEvidenceKey(command, evidence) || !strings.Contains(p.Detail, "defect-") {
		t.Fatalf("ad-hoc tooling refusal = %+v", p)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var defects, holds int
		if err := r.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE 'defect-%'`).Scan(&defects); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind='drain.obstacle-hold' AND object_id=?`, d.ItemID).Scan(&holds); err != nil {
			return err
		}
		if defects != 0 || holds != 0 {
			t.Fatalf("defects=%d obstacle holds=%d, want 0/0", defects, holds)
		}
		waiting, _, err := item.ReadWaitingOn(r, d.ItemID)
		if err != nil {
			return err
		}
		if waiting != nil && strings.HasPrefix(waiting.Waiter, "item:defect-") {
			t.Fatalf("item unexpectedly blocked behind defect: %+v", waiting)
		}
		return nil
	})
}

// An ad-hoc shell failure returns its run to the worker with the lane's session, as an
// obstacle return does. The run made no commit, so the refusal must carry the lane's head:
// without one, the worker's session capture holds the item candidate-record-incomplete.
func TestEphemeralToolingObstacleReturnsWithoutCandidateRecordFault(t *testing.T) {
	ctx := context.Background()
	f, l := designSeatFixture(t)
	declareWorkerResumeFixture(t, l)
	first := mustPlan(t, l)[0]
	lane := first.decision.LaneID
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	dir := l.laneDirPath(lane)
	writeForkFile(t, filepath.Join(dir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
	writeForkFile(t, filepath.Join(dir, BaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(dir, ItemBaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(dir, FenceFile), "candidate.txt\n")
	writeForkFile(t, filepath.Join(dir, ItemFenceFile), "candidate.txt\n")
	if ok, _, err := l.applyPlan(ctx, first, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan: %v %v", ok, err)
	}
	staged, err := l.stageDispatches(ctx, []Decision{first.decision}, base, &LoopResult{})
	if err != nil || len(staged) != 1 {
		t.Fatalf("stage: %v %+v", err, staged)
	}
	d := staged[0]
	runID := d.RunRequest.RunID
	command := `python3 -c "print('probe')"`
	evidence := "transient probe output: pid=1234"
	obs := Obstacle{Kind: ObstacleTooling, Fields: map[string]string{
		"COMMAND": command, "EVIDENCE": evidence, "PATHS": "missing/ad-hoc-path",
	}}
	if err := l.holdToolingDefect(ctx, d, obs); err != nil {
		t.Fatalf("holdToolingDefect: %v", err)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if fault, ok := faults[d.ItemID]; ok {
			t.Fatalf("ephemeral obstacle raised a fault: %+v", fault)
		}
		return nil
	})
	p := refusalOf(t, f, runID)
	if p.Step != RefusalNoOp || p.Evidence != triage.EphemeralToolingEvidenceKey(command, evidence) {
		t.Fatalf("ephemeral tooling refusal = %+v", p)
	}
	if stop := l.abandon(ctx, lane, runID, runGit(t, l.laneTarget(lane), "rev-parse", "HEAD")); stop != "" {
		t.Fatal(stop)
	}
	if err := l.markExamined(ctx, d); err != nil {
		t.Fatal(err)
	}
	next := mustPlan(t, l)[0].decision
	if next.Action != ActionDispatch || next.LaneID != lane {
		t.Fatalf("returned turn action=%s reason=%s lane=%s, want a dispatch on lane %s", next.Action, next.Reason, next.LaneID, lane)
	}
}

func TestToolingDefectConsumerRepoNeverFilesTillrLandGateDefect(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name            string
		createToolsGate bool
		paths           string
	}{
		{
			name:            "consumer repo without tools/gate",
			createToolsGate: false,
			paths:           "tools/gate",
		},
		{
			name:            "consumer repo with tools/gate checks dir but no tillr source",
			createToolsGate: true,
			paths:           "tools/gate",
		},
		{
			name:            "consumer repo without PATHS on tillr-land command",
			createToolsGate: false,
			paths:           "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			itemID := "item-a"
			if tc.createToolsGate {
				if err := os.MkdirAll(filepath.Join(f.root, "tools", "gate"), 0o755); err != nil {
					t.Fatal(err)
				}
			}

			fields := map[string]string{
				"COMMAND":  "tillr-land pass --store .tillr/state.db",
				"EVIDENCE": "tillr-land: squash failed in consumer repo",
			}
			if tc.paths != "" {
				fields["PATHS"] = tc.paths
			}
			obs := Obstacle{Kind: ObstacleTooling, Fields: fields}
			d := Decision{
				ItemID:     itemID,
				RunRequest: &run.Request{RunID: "run-consumer-land-fault", ItemID: itemID},
			}

			if err := l.holdToolingDefect(ctx, d, obs); err != nil {
				t.Fatalf("holdToolingDefect: %v", err)
			}

			fixtureRead(t, f, func(r *store.Reader) error {
				var defects int
				if err := r.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE 'defect-%'`).Scan(&defects); err != nil {
					return err
				}
				if defects != 0 {
					t.Fatalf("defect item count = %d, want 0 (must not file tillr-land tooling defect with allowed_paths=['tools/gate'] in consumer repo)", defects)
				}
				active, _, err := obstacles.Read(r)
				if err != nil {
					return err
				}
				hold, ok := active[itemID]
				if !ok || hold.ReasonCode() != ReasonObstacleTooling || hold.Mover != "operator" {
					t.Fatalf("active hold = %+v (ok=%v), want %s with mover=operator", hold, ok, ReasonObstacleTooling)
				}
				return nil
			})
		})
	}

	t.Run("unrelated land failure stop in consumer repo does not file repo defect", func(t *testing.T) {
		f, l := passFixture(t, "item-a", "item-b")
		fixtureWrite(t, f, func(tx *store.Tx) error {
			for id, path := range map[string]string{"item-a": "src/a.go", "item-b": "src/b.go"} {
				if _, err := tx.Exec(`UPDATE items SET allowed_paths = ? WHERE item_id = ?`, `["`+path+`"]`, id); err != nil {
					return err
				}
				s := holdcause.Statement{ItemID: id, Reason: ReasonLandHarnessError, Stage: "land", Error: "tillr-land pass answered exit 4"}
				if err := holdcause.Record(tx, "d-"+id, s, l.cfg.Now()); err != nil {
					return err
				}
			}
			return nil
		})
		makeConsumerRepoFixture(t, f)
		if err := l.fileUnrelatedFailureStop(ctx); err != nil {
			t.Fatalf("fileUnrelatedFailureStop: %v", err)
		}
		if n := countDefects(t, f); n != 0 {
			t.Fatalf("unrelated defect items = %d, want 0 in consumer repo for land failure", n)
		}
	})
}

func TestToolingDefectHoldReleasesOnlyWhenDefectCloses(t *testing.T) {
	ctx := context.Background()
	closers := map[string]func(*store.Tx, string) error{
		"closed": func(tx *store.Tx, defect string) error {
			_, err := item.Close(ctx, tx, defect, "cleared manually", "operator", time.Now())
			return err
		},
		StateResolvedElsewhere: func(tx *store.Tx, defect string) error {
			_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, StateResolvedElsewhere, defect)
			return err
		},
	}
	for name, closeDefect := range closers {
		t.Run(name, func(t *testing.T) {
			f, l, _ := workflowLoopFixture(t, "")
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET state='closed'`)
				return err
			})
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			runGit(t, f.root, "update-ref", GreenRef, base)
			l.cfg.Steps = &obstacleRequestSteps{t: t, f: f}

			waiting := fileFixtureRequestWith(t, f, "Item held behind tooling defect\n", "build", item.SingleWorkerWorkflow, requestFence, false)
			defect, err := l.fileDefectItem(ctx, waiting, Obstacle{
				Kind: ObstacleTooling,
				Fields: map[string]string{
					"COMMAND":  "just check-ci",
					"EVIDENCE": "recipe failed",
					"PATHS":    "tools/tillr-drain/drain/defect.go",
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := l.holdBehindDefect(ctx, Candidate{ItemID: waiting, LaneID: "lane-1", RunID: "run-1"}, defect, "just check-ci"); err != nil {
				t.Fatal(err)
			}
			if err := l.releaseTrunkAcquittals(ctx); err != nil {
				t.Fatal(err)
			}
			assertHeld := func(want bool) {
				t.Helper()
				fixtureRead(t, f, func(r *store.Reader) error {
					var state string
					if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, waiting).Scan(&state); err != nil {
						return err
					}
					w, _, err := item.ReadWaitingOn(r, waiting)
					if err != nil {
						return err
					}
					if held := w != nil; held != want || (want && state != StateBlocked) {
						t.Fatalf("held=%t state=%s waiting=%+v, want held=%t", held, state, w, want)
					}
					return nil
				})
			}
			assertHeld(true)
			fixtureWrite(t, f, func(tx *store.Tx) error { return closeDefect(tx, defect) })
			if err := l.releaseTrunkAcquittals(ctx); err != nil {
				t.Fatal(err)
			}
			assertHeld(false)
		})
	}
}

// An external command with no shim-compatible reproduction is escalated to the operator as an
// obstacle hold, and files no defect item a build lane could never satisfy.
func TestHoldToolingDefectEscalatesUnreproducibleExternalCommand(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	d := Decision{ItemID: "item-a", LaneID: "lane-1", RunRequest: &run.Request{RunID: "run-ec2-probe", ItemID: "item-a"}}
	obs := Obstacle{Kind: ObstacleTooling, Fields: map[string]string{
		"COMMAND": "./scripts/ec2-probe.sh", "EVIDENCE": "ssh: connect to live EC2 host timed out",
	}}
	if err := l.holdToolingDefect(ctx, d, obs); err != nil {
		t.Fatalf("holdToolingDefect: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var defects int
		if err := r.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE 'defect-%'`).Scan(&defects); err != nil {
			return err
		}
		if defects != 0 {
			t.Fatalf("defect item count = %d, want 0", defects)
		}
		active, _, err := obstacles.Read(r)
		if err != nil {
			return err
		}
		hold, ok := active[d.ItemID]
		if !ok || hold.ReasonCode() != ReasonObstacleTooling || hold.Mover != "operator" {
			t.Fatalf("active hold = %+v (ok=%v), want %s with mover=operator", hold, ok, ReasonObstacleTooling)
		}
		return nil
	})
}
