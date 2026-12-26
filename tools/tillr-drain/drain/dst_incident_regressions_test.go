package drain

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestDSTIncident_FixerExistingReceiptLaterProofRestart(t *testing.T) {
	for _, receipt := range []bool{true, false} {
		name := "existing-receipt"
		if !receipt {
			name = "missing-receipt"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			f, first, fixer, _ := fixerRoutingFixture(t)
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			a := ownerCommit(t, f.root, "landed.txt")
			if receipt {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES('incident-landing',?,'incident-run','incident-verdict','landed',?,?,?,?,1)`, fixer, base, a, base, a)
					return err
				})
			}
			b := ownerCommit(t, f.root, "later.txt")
			if a == b {
				t.Fatal("proof must be later than receipt")
			}
			at := first.cfg.Now().Add(time.Minute)
			writeGreenProof(t, first, b, at, []string{"go-tool/unit"})
			restarted := f.loop(t, first.cfg.Steps, &itemContentStager{})
			restarted.cfg.Now = func() time.Time { return at }
			for range 2 {
				if err := restarted.resolveProvedFixers(ctx); err != nil {
					t.Fatalf("proof restart (must not exit 5): %v", err)
				}
			}
			want := StateResolvedElsewhere
			if receipt {
				want = StateLanded
			}
			if got := fixerState(t, f, fixer); got != want {
				t.Fatalf("state=%s want %s", got, want)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var rows, settlements int
				if err := r.QueryRow(`SELECT COUNT(*) FROM landings WHERE item_id=?`, fixer).Scan(&rows); err != nil {
					return err
				}
				if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='item.update' AND object_id=? AND json_extract(payload,'$.state')='landed'`, fixer).Scan(&settlements); err != nil {
					return err
				}
				expected := 0
				if receipt {
					expected = 1
				}
				if receipt && settlements != 1 {
					t.Fatalf("landed settlements=%d want 1", settlements)
				}
				if rows != expected {
					t.Fatalf("receipt count=%d want %d", rows, expected)
				}
				return nil
			})
		})
	}
}

func TestDSTIncident_RewrittenTrunkCustodyAcrossRestart(t *testing.T) {
	ctx := t.Context()
	f, first := passFixture(t, "item-a")
	first.cfg.Lanes = []string{"lane-1"}
	// A trunk-rewritten hold idles until a trigger; the 15s fallback poll would
	// otherwise be the only wake, so poll at the interval the other DST tests use.
	first.cfg.StorePollInterval = 5 * time.Millisecond
	steps := &dirtyPathSteps{t: t, root: f.root, store: f.storePath}
	first.cfg.Steps = steps
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	t1 := ownerCommit(t, f.root, "old-trunk.txt")
	candidate := historyCandidate(t, f, first, t1)
	if _, err := steps.Gate(ctx, candidate); err != nil {
		t.Fatal(err)
	}
	if err := appendJudgment(ctx, f.storePath, candidateGatedKind, "run", candidate.RunID, candidate, first.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := first.observeTrunk(ctx, ""); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "reset", "--hard", base)
	t2 := ownerCommit(t, f.root, "new-trunk.txt")
	if t1 == t2 {
		t.Fatal("trunk did not rewrite")
	}
	var result LoopResult
	historyPass(t, first, &result)
	restarted := f.loop(t, steps, &itemContentStager{})
	restarted.cfg.Lanes = first.cfg.Lanes
	restarted.cfg.StorePollInterval = first.cfg.StorePollInterval
	for range 2 {
		historyPass(t, restarted, &result)
		restarted.scanAndLand(ctx, &result)
		drainOwned(t, restarted, &result)
	}
	runGit(t, f.root, "reflog", "expire", "--expire=now", "--all")
	runGit(t, f.root, "gc", "--prune=now")
	if got := runGit(t, f.root, "rev-parse", candidate.HeadSHA+"^{commit}"); got != candidate.HeadSHA {
		t.Fatal("lost original candidate")
	}
	if steps.lands != 0 || result.Landed != 0 {
		t.Fatalf("stale candidate landed: %+v", result)
	}
	d := mustPlan(t, restarted)[0].decision
	if d.Action != ActionHold || !strings.Contains(d.Reason, "trunk-rewritten") {
		t.Fatalf("missing rewrite hold: %+v", d)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var recoveries int
		if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id!='item-a'`).Scan(&recoveries); err != nil {
			return err
		}
		if recoveries > 1 {
			t.Fatalf("duplicate recoveries: %d", recoveries)
		}
		return nil
	})
}

func TestDSTIncident_DeferredLandCrashBeforeTerminalWrite(t *testing.T) {
	ctx := t.Context()
	tools := buildRecoveryLandingTools(t)
	p := newPendingTerminalFixture(t, true, "")
	first := p.recoveryLandingLoop(t, tools)
	var c Candidate
	fixtureRead(t, p.f, func(r *store.Reader) error {
		w, err := recoveryWork(r, p.runID)
		if err != nil {
			return err
		}
		c = *w.Candidate
		return nil
	})
	if g, err := first.cfg.Steps.Gate(ctx, c); err != nil || g.Outcome != GatePassed {
		t.Fatalf("gate: %+v %v", g, err)
	}
	if out, err := first.cfg.Steps.Land(ctx, c); err != nil || out.Result != LandLanded {
		t.Fatalf("land: %+v %v", out, err)
	}
	if runDone(t, p.f.storePath, p.runID) || itemStateOf(t, p.f.storePath, c.ItemID) != StateInQueue {
		t.Fatal("crash boundary already terminal")
	}
	restarted := p.recoveryLandingLoop(t, tools)
	restarted.cfg.Steps = receiptRestartSteps{Steps: restarted.cfg.Steps, p: p, t: t}
	result, err := restarted.Examine(ctx, p.runID)
	if err != nil || result.Landed != 1 {
		t.Fatalf("restart: %+v %v", result, err)
	}
	for range 2 {
		if err := restarted.reconcileLandedItems(ctx, restarted.cfg.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if !runDone(t, p.f.storePath, p.runID) || itemStateOf(t, p.f.storePath, c.ItemID) != StateLanded {
		t.Fatal("missing terminal settlement")
	}
	fixtureRead(t, p.f, func(r *store.Reader) error {
		var receipts, verdicts int
		if err := r.QueryRow(`SELECT COUNT(*) FROM landings`).Scan(&receipts); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='item.verdict'`).Scan(&verdicts); err != nil {
			return err
		}
		if receipts != 1 || verdicts != 1 {
			t.Fatalf("receipts/verdicts=%d/%d", receipts, verdicts)
		}
		return nil
	})
	if state, owner := readLaneLease(t, p.f, c.LaneID); state != run.LaneStateIdle || owner != "" {
		t.Fatalf("leaked berth: %s/%s", state, owner)
	}
}

func TestDSTIncident_NoGhostBerthsAcrossCutoffAndRestart(t *testing.T) {
	ctx := context.Background()
	f, first, _ := milestoneCutoffFixture(t)
	at := first.cfg.Now()
	neighborStore, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	seedRefusalItem(t, neighborStore, "item-live")
	neighborStore.Close()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, id := range []string{"item-post", "item-m2"} {
			req := &run.Request{RunID: "old-" + id, ItemID: id, LaneID: "lane-2", Backend: "fixture", Seat: "build"}
			if err := appendEffect(tx, dispatchStartedKind, req.RunID, pendingWork{Decision: Decision{ItemID: id, LaneID: req.LaneID, RunRequest: req, Workflow: &Workflow{Name: "incident", Version: 1, Stages: []WorkflowStage{{ID: "work", Kind: "agent", Seat: "build", Access: "write"}}}}, Ready: true}, at); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`UPDATE items SET state='blocked',waiting_on='{"waiter":"owner","reason":"decision","source":"state"}' WHERE item_id='item-m2'`)
		return err
	})
	// A live leased neighbor is charged even while all prior attempts are unleased.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		req := run.Request{RunID: "live-neighbor", ItemID: "item-live", Backend: "fixture", LaneID: "lane-1"}
		if _, err := run.ClaimLease(ctx, tx, req, req.LaneID, at); err != nil {
			return err
		}
		start, err := run.ProcessStart(os.Getpid())
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq,runner_pid,runner_start) VALUES(?,?,?,'fixture','running',1,0,'[]',0,?,?)`, req.RunID, req.ItemID, req.LaneID, os.Getpid(), start)
		return err
	})
	restarted := f.loop(t, first.cfg.Steps, &itemContentStager{})
	restarted.cfg.Policy = first.cfg.Policy
	fixtureRead(t, f, func(r *store.Reader) error {
		works, byRun, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		active, err := collectActiveOrdinaryAgents(r, restarted.cfg.Now(), works, byRun, nil)
		if err != nil {
			return err
		}
		if len(active) != 1 {
			t.Fatalf("berths=%v want only live leased neighbor", active)
		}
		return nil
	})
	if state, owner := readLaneLease(t, f, "lane-1"); state != run.LaneStateLeased || owner != "live-neighbor" {
		t.Fatalf("live berth lost: %s/%s", state, owner)
	}
	for _, p := range mustPlan(t, restarted) {
		if p.decision.ItemID == "item-post" && p.decision.Action != ActionHold {
			t.Fatalf("cutoff ignored: %+v", p.decision)
		}
	}
}
