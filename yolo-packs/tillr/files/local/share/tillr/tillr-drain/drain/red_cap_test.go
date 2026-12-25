package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/redcap"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// redCapSteps models the locked lander's refusal after checking for an empty
// squash. The real Git/lock behavior is covered by tillr-land's cap tests.
type redCapSteps struct {
	*dirtyPathSteps
	now func() time.Time
}

func (s *redCapSteps) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	tip := runGit(s.t, s.root, "rev-parse", TrunkRef)
	tree := strings.Split(runGit(s.t, s.root, "merge-tree", "--write-tree", "--merge-base="+c.BaseSHA, tip, c.HeadSHA), "\n")[0]
	if tree != runGit(s.t, s.root, "rev-parse", tip+"^{tree}") {
		reader := openFixture(s.t, s.store)
		var cap *redcap.Hold
		err := reader.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			scope := strings.Fields(runGit(s.t, s.root, "diff-tree", "--no-commit-id", "--name-only", "-r", c.BaseSHA, c.HeadSHA))
			cap, err = redcap.CheckRepo(ctx, s.root, s.store, TrunkRef, tip, scope, nil, c.ItemID, s.now())
			return err
		})
		reader.Close()
		if err != nil {
			return LandOutcome{}, err
		}
		if cap != nil {
			s.lands++
			return LandOutcome{Result: LandRefused, Reason: ReasonRedCap, RedCap: cap}, nil
		}
	}
	return s.dirtyPathSteps.Land(ctx, c)
}

func prepareCapCandidate(t *testing.T, f refusalLoopFixture, l *Loop, p plannedApplication, path string) Candidate {
	t.Helper()
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	ok, _, err := l.applyPlan(context.Background(), p, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("dispatch %v / %v", ok, err)
	}
	lane := l.lanePath(p.decision.LaneID)
	if _, err := os.Stat(lane); os.IsNotExist(err) {
		if err := os.MkdirAll(l.laneDirPath(p.decision.LaneID), 0755); err != nil {
			t.Fatal(err)
		}
		runGit(t, f.root, "worktree", "add", "-B", LaneBranch(l.cfg.LaneRoot, p.decision.LaneID), lane, base)
	}
	runGit(t, lane, "reset", "--hard", base)
	writeForkFile(t, filepath.Join(l.laneDirPath(p.decision.LaneID), FenceFile), path+"\n")
	seedRunRecordFiles(t, f.root, l.laneDirPath(p.decision.LaneID), p.decision.RunRequest.RunID, "", base)
	writeForkFile(t, filepath.Join(lane, path), "candidate\n")
	runGit(t, lane, "add", path)
	runGit(t, lane, "commit", "-qm", "candidate")
	c := Candidate{ItemID: p.decision.ItemID, RunID: p.decision.RunRequest.RunID, LaneID: p.decision.LaneID, Worktree: lane, BaseSHA: base, HeadSHA: runGit(t, lane, "rev-parse", "HEAD"), Request: p.decision.RunRequest}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{RunID: c.RunID, ItemID: c.ItemID, LaneID: c.LaneID, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), ArtifactRefs: []run.ArtifactRef{}})
	})
	if err := appendJudgment(context.Background(), f.storePath, candidateReadyKind, "run", c.RunID, c, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRedCapSupersededCandidateSettlesWithoutGreenMovement(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(strconv.FormatBool(held), func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			steps := &redCapSteps{dirtyPathSteps: &dirtyPathSteps{t: t, root: f.root, store: f.storePath}, now: func() time.Time { return l.cfg.Now() }}
			l.cfg.Steps = steps
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET allowed_paths='["ordinary.txt"]' WHERE item_id='item-a'`)
				return err
			})
			c := prepareCapCandidate(t, f, l, mustPlan(t, l)[0], "ordinary.txt")
			green := runGit(t, f.root, "rev-parse", TrunkRef)
			runGit(t, f.root, "update-ref", GreenRef, green)
			writeForkFile(t, filepath.Join(f.root, "red.txt"), "red\n")
			runGit(t, f.root, "add", "red.txt")
			runGit(t, f.root, "commit", "-qm", "red landing")
			seconds, err := strconv.ParseInt(runGit(t, f.root, "show", "-s", "--format=%ct", green), 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			l.cfg.Now = func() time.Time { return time.Unix(seconds+121, 0).UTC() }
			if err := os.MkdirAll(filepath.Join(f.root, "config/tillr"), 0755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, filepath.Join(f.root, "config/tillr/gate-policy.json"), `{"landing_strategy":"after-merge","red_cap":{"landings":0,"minutes":1}}`)
			var result LoopResult
			if held {
				if stop, err := l.pass(context.Background(), &result); err != nil || stop != "" {
					t.Fatalf("pass: %s / %v", stop, err)
				}
				drainOwned(t, l, &result)
				if steps.lands != 1 || steps.verdicts != 1 {
					t.Fatalf("did not land without cap: %+v", steps)
				}
				return
			}
			// The owner applies the exact change while the proof pointer stays behind.
			runGit(t, f.root, "cherry-pick", c.HeadSHA)
			if stop, err := l.pass(context.Background(), &result); err != nil || stop != "" {
				t.Fatalf("supersession: %s / %v", stop, err)
			}
			drainOwned(t, l, &result)
			if result.Rejected != 0 || result.Landed != 0 || steps.gates != 0 || steps.lands != 0 || steps.verdicts != 1 || itemStateOf(t, f.storePath, c.ItemID) != StateResolvedElsewhere {
				t.Fatalf("superseded work did not settle: %+v / %+v", result, steps)
			}
			if runGit(t, f.root, "rev-parse", GreenRef) != green {
				t.Fatal("settlement required proof movement")
			}
			reader := openFixture(t, f.storePath)
			err = reader.ReadTx(context.Background(), func(r *store.Reader) error {
				var pointer, reason, by string
				if err := r.QueryRow(`SELECT resolves_via, lifecycle_reason, lifecycle_by FROM items WHERE item_id=?`, c.ItemID).Scan(&pointer, &reason, &by); err != nil {
					return err
				}
				if pointer != "commit:"+c.HeadSHA || reason == "" || by != Utility {
					t.Fatalf("resolution receipt: %q %q %q", pointer, reason, by)
				}
				works, err := readPending(r)
				if err == nil && !works[c.ItemID].Done {
					t.Fatal("settled work still occupies its lane")
				}
				return err
			})
			reader.Close()
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRedCapRetainsCandidateAndLandsAfterFixerWithEveryOfferedLaneOccupied(t *testing.T) {
	f, l := passFixture(t, "item-a", "spare")
	l.cfg.Lanes = []string{"lane-1"}
	steps := &redCapSteps{dirtyPathSteps: &dirtyPathSteps{t: t, root: f.root, store: f.storePath}, now: func() time.Time { return l.cfg.Now() }}
	l.cfg.Steps = steps
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET allowed_paths='["ordinary.txt"]' WHERE item_id='item-a'; UPDATE items SET state='closed' WHERE item_id='spare'`)
		return err
	})
	c := prepareCapCandidate(t, f, l, mustPlan(t, l)[0], "ordinary.txt")
	green := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, green)
	writeForkFile(t, filepath.Join(f.root, "red.txt"), "red\n")
	runGit(t, f.root, "add", "red.txt")
	runGit(t, f.root, "commit", "-qm", "red landing")
	red := runGit(t, f.root, "rev-parse", TrunkRef)
	seconds, err := strconv.ParseInt(runGit(t, f.root, "show", "-s", "--format=%ct", green), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	l.cfg.Now = func() time.Time { return time.Unix(seconds+121, 0).UTC() }
	if err := os.MkdirAll(filepath.Join(f.root, "config/tillr"), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "config/tillr/gate-policy.json"), `{"landing_strategy":"after-merge","red_cap":{"landings":0,"minutes":1}}`)
	common := runGit(t, f.root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err := os.MkdirAll(filepath.Join(common, "tillr-gate"), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(common, "tillr-gate/heavy.json"), `{"tip_sha":"`+red+`","result":"red","checks":[{"check_id":"unit","result":"fail","first_red_landing":"`+red+`"}]}`)
	fixer := TrunkFixerID(red)
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	seedRefusalItem(t, s, fixer)
	s.Close()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET allowed_paths='["fixer.txt"]',state='blocked' WHERE item_id=?`, fixer)
		return err
	})
	var result LoopResult
	// Without red_cap, the ordinary candidate lands immediately despite elapsed time and red trunk.
	if stop, err := l.pass(context.Background(), &result); err != nil || stop != "" {
		t.Fatalf("pass %s / %v", stop, err)
	}
	drainOwned(t, l, &result)
	if result.Rejected != 0 || result.Landed != 1 || steps.gates != 1 || steps.lands != 1 || steps.verdicts != 1 || itemStateOf(t, f.storePath, c.ItemID) != StateLanded {
		raw, _ := json.Marshal(result)
		t.Fatalf("candidate did not land when red cap removed: %s / %+v", raw, steps)
	}
}

func TestRedCapHoldLiftsWhenOverlappingChecksTurnGreen(t *testing.T) {
	f, l := passFixture(t, "item-a")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	if err := os.MkdirAll(filepath.Join(f.root, "pkg/a"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "pkg/a/a.go"), "package a\n")
	runGit(t, f.root, "add", "pkg/a/a.go")
	runGit(t, f.root, "commit", "-qm", "seed pkg/a")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)

	if err := os.MkdirAll(filepath.Join(f.root, "config/tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "config/tillr/gate-policy.json"), `{"landing_strategy":"after-merge","red_cap":{"enabled":true,"landings":1,"minutes":30}}`)
	common := runGit(t, f.root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	gateDir := filepath.Join(common, "tillr-gate")
	if err := os.MkdirAll(gateDir, 0o755); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	writeWM := func(aStatus, bStatus string) {
		wm := heavy.CheckWatermarks{
			Version:   heavy.CheckWatermarksVersion,
			UpdatedAt: now,
			Checks: map[string]heavy.CheckWatermark{
				"check-a": {
					CheckID:        "check-a",
					Status:         aStatus,
					GreenCommit:    base,
					RedSinceCommit: tip,
					RedSinceAt:     now.Add(-45 * time.Minute),
					EffectiveReads: []string{"pkg/a/"},
					FixerItem:      "fixer-main-a",
				},
				"check-b": {
					CheckID:        "check-b",
					Status:         bStatus,
					GreenCommit:    base,
					RedSinceCommit: tip,
					RedSinceAt:     now.Add(-45 * time.Minute),
					EffectiveReads: []string{"pkg/b/"},
					FixerItem:      "fixer-main-b",
				},
			},
		}
		raw, err := json.Marshal(wm)
		if err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(gateDir, heavy.CheckWatermarksFile), string(raw))
	}

	// Both check-a and check-b are red; candidate only touches pkg/a/a.go.
	writeWM("red", "red")

	// Prepare candidate touching pkg/a/a.go with ObservedTrunk = tip.
	lane := l.lanePath("lane-1")
	if _, err := os.Stat(lane); os.IsNotExist(err) {
		if err := os.MkdirAll(l.laneDirPath("lane-1"), 0o755); err != nil {
			t.Fatal(err)
		}
		runGit(t, f.root, "worktree", "add", "-B", LaneBranch(l.cfg.LaneRoot, "lane-1"), lane, tip)
	} else {
		runGit(t, lane, "reset", "--hard", tip)
	}
	if err := os.MkdirAll(filepath.Join(lane, "pkg/a"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane, "pkg/a/a.go"), "package a\n// changed\n")
	runGit(t, lane, "add", "pkg/a/a.go")
	runGit(t, lane, "commit", "-qm", "change pkg/a")
	head := runGit(t, lane, "rev-parse", "HEAD")

	c := Candidate{
		ItemID:        "item-a",
		RunID:         "run-a1",
		LaneID:        "lane-1",
		Worktree:      lane,
		BaseRef:       TrunkRef,
		BaseSHA:       tip,
		ObservedTrunk: tip,
		HeadSHA:       head,
	}

	// Evaluate CheckRepo -> holds on check-a only, with OverlappingChecks/OverlappingPaths/FixerItems.
	capHold, err := redcap.CheckRepo(context.Background(), f.root, f.storePath, TrunkRef, tip, []string{"pkg/a/a.go"}, nil, c.ItemID, now)
	if err != nil || capHold == nil {
		t.Fatalf("expected redcap hold, got hold=%+v err=%v", capHold, err)
	}
	if len(capHold.OverlappingChecks) != 1 || capHold.OverlappingChecks[0] != "check-a" {
		t.Fatalf("OverlappingChecks = %v, want [check-a]", capHold.OverlappingChecks)
	}
	if len(capHold.OverlappingPaths) != 1 || capHold.OverlappingPaths[0] != "pkg/a/a.go" {
		t.Fatalf("OverlappingPaths = %v, want [pkg/a/a.go]", capHold.OverlappingPaths)
	}
	if len(capHold.FixerItems) != 1 || capHold.FixerItems[0] != "fixer-main-a" {
		t.Fatalf("FixerItems = %v, want [fixer-main-a]", capHold.FixerItems)
	}

	hold := &redCapHold{Root: f.root, Store: f.storePath, Candidate: c, Cap: *capHold}
	// While check-a is still red, hold remains active.
	cur, err := hold.Current(context.Background(), nil, now)
	if err != nil || cur == nil {
		t.Fatalf("expected hold to remain while check-a is red, got cur=%+v err=%v", cur, err)
	}

	// Verify tillr drain why displays check IDs, intersecting paths, and active fixer(s).
	d := Decision{ItemID: "item-a", Action: ActionHold, Reason: capHold.Reason(), DeferredBy: capDeferredBy(capHold)}
	class, where, mover := whyPresentation(d)
	if class != "waits on work" || where != "land" || mover == "" {
		t.Fatalf("whyPresentation = (%q, %q, %q)", class, where, mover)
	}
	if !strings.Contains(d.Reason, "check-a") || !strings.Contains(d.Reason, "pkg/a/a.go") || !strings.Contains(d.Reason, "fixer-main-a") {
		t.Fatalf("why reason missing check/path/fixer: %q", d.Reason)
	}

	// Turn check-a green while unrelated check-b remains red -> hold lifts immediately!
	writeWM("green", "red")
	cur, err = hold.Current(context.Background(), nil, now)
	if err != nil || cur != nil {
		t.Fatalf("expected hold to lift when check-a turned green (even with check-b red), got cur=%+v err=%v", cur, err)
	}

	// Re-arm hold with check-a red again, then disable red_cap.enabled -> hold lifts immediately!
	writeWM("red", "red")
	writeForkFile(t, filepath.Join(f.root, "config/tillr/gate-policy.json"), `{"landing_strategy":"after-merge","red_cap":{"enabled":false,"landings":1,"minutes":30}}`)
	cur, err = hold.Current(context.Background(), nil, now)
	if err != nil || cur != nil {
		t.Fatalf("expected hold to lift when red_cap.enabled=false, got cur=%+v err=%v", cur, err)
	}
}
