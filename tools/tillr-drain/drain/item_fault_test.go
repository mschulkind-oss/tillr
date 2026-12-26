package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/statepartition"
	"github.com/mschulkind-oss/tillr/store"
)

type faultSteps struct {
	recordingSteps
	fault string
}

func (s *faultSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	if c.ItemID == "item-a" && s.fault == "internal" {
		return GateOutcome{}, Internalf("gate could not bind its candidate")
	}
	if c.ItemID == "item-a" && s.fault == "gate-record" {
		return GateOutcome{}, &gateJudgmentRecordError{Err: Externalf("could not read the gate record")}
	}
	if c.ItemID == "item-a" && s.fault == "gate" {
		// The gate STEP failed: the drain could not run the gate or record its answer.
		// That is the operator-held case; a gate that ran and answered "error" is re-gated
		// instead (gate_no_verdict_test.go).
		return GateOutcome{}, Externalf("the gate step could not start")
	}
	return s.recordingSteps.Gate(ctx, c)
}
func (s *faultSteps) Sync(context.Context) (SyncOutcome, error) {
	if s.fault == "sync" {
		return SyncOutcome{Findings: []string{"definition cannot be synced"}, ItemFaults: map[string]string{"item-a": "definition cannot be synced"}}, nil
	}
	return SyncOutcome{}, nil
}

// Every fault has a sibling that reaches a landing in the same loop, not merely
// another hold in a pure plan. Candidates are persisted before restart.
func TestItemFaultHoldsOnlyItsItem(t *testing.T) {
	if testing.Short() {
		t.Skip("heavy multi-lane/integration stress test; run without -short")
	}
	for _, fault := range []string{"gate", "boundary", "candidate", "sync", "mirror", "internal", "delivery"} {
		t.Run(fault, func(t *testing.T) {
			f, l := passFixture(t, "item-a", "item-b")
			l.cfg.Steps = &faultSteps{fault: fault}
			candidatePath := "candidate.txt"
			if fault == "mirror" {
				candidatePath = "tools/tillr-drain/script"
				writePackFixture(t, f.root, "yolo-packs/tillr/pack.json", "{}\n")
				// Block the embedded renderer at its destination, not at a recipe
				// in the candidate tree (which the drain no longer executes).
				if err := os.Symlink("missing", filepath.Join(f.root, "yolo-packs/tillr/files")); err != nil {
					t.Fatal(err)
				}
				runGit(t, f.root, "add", "yolo-packs")
				runGit(t, f.root, "commit", "-qm", "pack with blocked mirror destination")
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET allowed_paths=CASE WHEN item_id='item-a' THEN json_array(?) ELSE '["candidate.txt"]' END`, candidatePath)
				return err
			})
			plans := mustPlan(t, l)
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			for _, p := range plans {
				d := p.decision
				ok, _, err := l.applyPlan(context.Background(), p, base, l.cfg.Now())
				if err != nil || !ok {
					t.Fatalf("dispatch %v/%v", ok, err)
				}
				path := l.lanePath(d.LaneID)
				if fault == "mirror" {
					runGit(t, path, "reset", "--hard", base)
				}
				changed := "candidate.txt"
				if d.ItemID == "item-a" {
					changed = candidatePath
				}
				writePackFixture(t, path, changed, d.ItemID+"\n")
				runGit(t, path, "add", changed)
				runGit(t, path, "commit", "-qm", "candidate")
				head := runGit(t, path, "rev-parse", "HEAD")
				writeForkFile(t, filepath.Join(l.laneDirPath(d.LaneID), FenceFile), changed+"\n")
				writeForkFile(t, filepath.Join(l.laneDirPath(d.LaneID), ItemFenceFile), changed+"\n")
				seedRunRecordFiles(t, f.root, l.laneDirPath(d.LaneID), d.RunRequest.RunID, "", base)
				c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: d.RunRequest.RunID, Worktree: path, BaseSHA: base, HeadSHA: head}
				fixtureWrite(t, f, func(tx *store.Tx) error {
					rec := run.Record{RunID: c.RunID, ItemID: c.ItemID, LaneID: c.LaneID, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"), FinishedAt: l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"), ArtifactRefs: []run.ArtifactRef{}}
					if err := applyTerminal(tx, rec); err != nil {
						return err
					}
					if fault == "delivery" && c.ItemID == "item-a" {
						if err := appendEffectOn(tx, deliveryDecisionKind, "item", c.ItemID, deliveryDecision{Kind: "both", Fork: "pi-fork"}, l.cfg.Now()); err != nil {
							return err
						}
						call := landingCall{landingOffer: landingOffer{CallID: "early-offer", Commit: head, Base: base}, ItemID: c.ItemID, RunID: c.RunID}
						if err := appendLandingCallEvent(tx, callOffered, call.CallID, call, l.cfg.Now()); err != nil {
							return err
						}
					}
					return appendEffect(tx, candidateReadyKind, c.RunID, c, l.cfg.Now())
				})
				if d.ItemID == "item-a" {
					if fault == "candidate" {
						runGit(t, path, "commit", "--allow-empty", "-qm", "unrecorded head")
					}
					if fault == "boundary" {
						if err := l.recordBoundaryCheck(context.Background(), BoundaryScopeRun, "pass", []runRef{{RunID: c.RunID, ItemID: c.ItemID, LaneID: c.LaneID}}, []string{path}, []Violation{{Kind: "scope", Detail: "escaped.txt"}}, l.cfg.Now()); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			if fault == "delivery" {
				result := runOnePass(t, l)
				if result.Landed != 1 || result.Rejected != 1 {
					t.Fatalf("delivery refusal stopped sibling: %+v", result)
				}
				next := mustPlan(t, l)[0].decision
				const order = "land fork pi-fork first"
				if !isDispatch(next) || next.Returned == nil || next.Returned.Cause != RefusalDeliveryOrder || !strings.Contains(next.Returned.Detail, order) {
					t.Fatalf("worker was not told to deliver the fork first: %+v", next)
				}
				fixtureRead(t, f, func(r *store.Reader) error {
					var answer string
					if err := r.QueryRow(`SELECT json_extract(payload,'$.text') FROM events WHERE kind=? AND object_id='early-offer'`, callAnswered).Scan(&answer); err != nil {
						return err
					}
					if !strings.Contains(answer, order) {
						t.Fatalf("landing offer was not answered with the order: %q", answer)
					}
					return nil
				})
				return
			}
			result, err := l.Run(context.Background())
			if err != nil || result.Stop != StopQueueDrained || result.Landed != 1 {
				t.Fatalf("fault %s stopped siblings: %+v / %v", fault, result, err)
			}
			// The admitted investigation may be planned ahead of the faulted item, so pick the
			// faulted item's own decision rather than the first planned one.
			next := planDecisionFor(t, l, "item-a")
			if next.Action != ActionHold || !strings.Contains(next.Reason, map[string]string{"gate": "gate-harness-error", "boundary": "host-boundary-violation", "candidate": "candidate-record-mismatch", "sync": "definition-sync-failed", "mirror": ReasonPackSyncFailed, "internal": ReasonSettleFailed}[fault]) {
				t.Fatalf("fault not held: %+v", next)
			}
			if fault == "candidate" {
				runGit(t, l.lanePath("lane-1"), "reset", "--hard", "HEAD^1")
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				faults, err := ReadItemFaults(tx.Reader())
				if err != nil {
					return err
				}
				f := faults["item-a"]
				if want := map[string]string{"mirror": "pack-sync: refusing symlinked destination ancestor:", "internal": "gate could not bind its candidate"}[fault]; want != "" {
					// A settle-failed hold's mover files a defect item; the others clear the fault.
					wantMover := map[string]string{"internal": "deduplicated defect item"}[fault]
					if wantMover == "" {
						wantMover = "clear-fault"
					}
					if !strings.Contains(f.Detail, want) || !strings.Contains(f.CompleteMover(holdrules.For(f.Reason).Mover, l.cfg.Store), wantMover) {
						t.Fatalf("fault has no diagnostic or mover: %+v", f)
					}
				}
				return ClearItemFault(tx, "item-a", f.Seq, l.cfg.Now())
			})
			l.cfg.Steps = &faultSteps{}
			if _, err := l.refreshDocuments(context.Background(), &result); err != nil {
				t.Fatal(err)
			}
			if next := planDecisionFor(t, l, "item-a"); next.Action != ActionJudge {
				t.Fatalf("diagnosed fault did not release retained candidate: %+v", next)
			}
		})
	}
}

func TestExternalGateRecordingErrorStopsExamination(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Steps = &faultSteps{fault: "gate-record"}
	stageFinishedCandidateWithReport(t, f, l, "item-a", "lane-1")
	result, err := l.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "could not read the gate record") || result.Stop != StopFault {
		t.Fatalf("gate recording error did not stop the loop: %+v / %v", result, err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		if holds := mustFaults(t, r); len(holds) != 0 {
			t.Fatalf("gate recording error was held against the candidate: %+v", holds)
		}
		return nil
	})
}

// stageFinishedCandidateWithReport stages an exited candidate carrying a readable report
// so Loop.Run settles and examines it instead of restarting the node on an unread report.
func stageFinishedCandidateWithReport(t *testing.T, f refusalLoopFixture, l *Loop, itemID, laneID string) Decision {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET allowed_paths = '["candidate.txt"]' WHERE item_id = ?`, itemID)
		return err
	})
	var target *plannedApplication
	plans := mustPlan(t, l)
	for i := range plans {
		if plans[i].decision.ItemID == itemID {
			target = &plans[i]
			break
		}
	}
	if target == nil || target.decision.Action != ActionDispatch || target.decision.LaneID != laneID {
		t.Fatalf("unexpected dispatch plan for %s: %+v", itemID, target)
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	ok, _, err := l.applyPlan(context.Background(), *target, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("dispatch %s: %v / %v", itemID, ok, err)
	}
	lane := l.lanePath(laneID)
	writeForkFile(t, filepath.Join(l.laneDirPath(laneID), FenceFile), "candidate.txt\n")
	writeForkFile(t, filepath.Join(l.laneDirPath(laneID), ItemFenceFile), "candidate.txt\n")
	writeForkFile(t, filepath.Join(l.laneDirPath(laneID), BaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(l.laneDirPath(laneID), ItemBaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(l.laneDirPath(laneID), SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
	runDir := RunDir(f.root, target.decision.RunRequest.RunID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(runDir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
	writeForkFile(t, filepath.Join(runDir, BaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(runDir, ItemBaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(lane, "candidate.txt"), "candidate "+itemID+"\n")
	runGit(t, lane, "add", "candidate.txt")
	runGit(t, lane, "commit", "-qm", "candidate "+itemID)
	reportPath := filepath.Join(runDir, "report.txt")
	writeForkFile(t, reportPath, "RESULT: done\n")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{
			RunID:        target.decision.RunRequest.RunID,
			ItemID:       itemID,
			LaneID:       laneID,
			Backend:      "fixture",
			State:        run.StateExited,
			ExitCode:     countPtr(0),
			StartedAt:    l.cfg.Now().Format(time.RFC3339),
			FinishedAt:   l.cfg.Now().Format(time.RFC3339),
			ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}},
		})
	})
	return target.decision
}

func TestExaminationCannotHoldWithoutStoreOrTrunk(t *testing.T) {
	for _, shared := range []string{"store", "trunk"} {
		t.Run(shared, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			d := mustPlan(t, l)[0].decision
			if shared == "store" {
				l.cfg.Store = filepath.Join(t.TempDir(), "absent.sqlite3")
			} else {
				runGit(t, f.root, "update-ref", "-d", "refs/heads/"+TrunkRef)
			}
			err := l.holdExaminationFailure(context.Background(), d, &pendingWork{Decision: d}, ActionJudge, Internalf("bad candidate"))
			if err == nil || !strings.Contains(err.Error(), "reading "+shared) {
				t.Fatalf("unreadable %s did not escape candidate containment: %v", shared, err)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				if holds := mustFaults(t, r); len(holds) != 0 {
					t.Fatalf("shared failure recorded against the item: %+v", holds)
				}
				return nil
			})
		})
	}
}

func TestFailedStagingCanMoveToAnotherLane(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.Stage = &brokenTemplateStager{template: "broken"}
	var result LoopResult
	if stop, err := l.pass(context.Background(), &result); stop != "" || err != nil {
		t.Fatalf("first pass %s/%v", stop, err)
	}
	l.cfg.Lanes = []string{"lane-2"}
	plans := mustPlan(t, l)
	if plans[0].decision.LaneID != "lane-2" {
		t.Fatalf("different lane not planned: %+v", plans[0].decision)
	}
	if stop, err := l.pass(context.Background(), &result); stop != "" || err != nil {
		t.Fatalf("staging collision stopped loop: %s/%v", stop, err)
	}
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var n int
		err := r.QueryRow(`SELECT count(*) FROM dispatches WHERE action='dispatch'`).Scan(&n)
		if n != 0 {
			t.Errorf("failed staging retained %d dispatch records", n)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRoutineHoldEscalatesToDeduplicatedDefectItem(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	if err := os.MkdirAll(filepath.Join(f.root, "tools", "tillr-drain"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := l.holdItemFault(context.Background(), Candidate{ItemID: "item-a", RunID: "run-a1", LaneID: "lane-1"}, ReasonStageFailed, "broken worktree"); err != nil {
		t.Fatal(err)
	}
	if err := l.holdItemFault(context.Background(), Candidate{ItemID: "item-b", RunID: "run-b1", LaneID: "lane-2"}, ReasonStageFailed, "broken worktree"); err != nil {
		t.Fatal(err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		fa := faults["item-a"]
		fb := faults["item-b"]
		if fa.ClearKind != "item" || fa.ClearItem == "" {
			t.Fatalf("item-a fault = %+v, want ClearKind=item with defect item", fa)
		}
		if fb.ClearKind != "item" || fb.ClearItem != fa.ClearItem {
			t.Fatalf("item-b fault = %+v, want deduplicated ClearItem=%q", fb, fa.ClearItem)
		}
		var count int
		if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id = ?`, fa.ClearItem).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			t.Fatalf("defect item count = %d, want 1", count)
		}
		return nil
	})
}

func TestRoutineHoldDefectDedupScopedByRootCause(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b", "item-c", "item-d")
	if err := os.MkdirAll(filepath.Join(f.root, "tools", "tillr-drain"), 0o755); err != nil {
		t.Fatal(err)
	}
	hold := func(id, detail string) {
		t.Helper()
		if err := l.holdItemFault(context.Background(), Candidate{ItemID: id, RunID: "run-" + id + "1", LaneID: "lane-" + id}, ReasonSettleFailed, detail); err != nil {
			t.Fatal(err)
		}
	}
	hold("item-a", "settle: no document block exists for item-a")
	hold("item-b", `judge: narrowed sync cannot place item "item-b" after its source "item-src": its neighbors "item-1" (key "r-01520") and "item-2" (key "r-01520") left no key gap, and re-keying unread item "item-2" needs a sync of every document`)
	hold("item-c", "settle: no document block exists for item-c")
	hold("item-d", `judge: narrowed sync cannot place item "item-d" after its source "item-other": its neighbors "item-3" (key "r-01600") and "item-4" (key "r-01600") left no key gap, and re-keying unread item "item-4" needs a sync of every document`)
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		a, b, c, d := faults["item-a"].ClearItem, faults["item-b"].ClearItem, faults["item-c"].ClearItem, faults["item-d"].ClearItem
		if a == "" || b == "" || a == b {
			t.Fatalf("distinct root causes share a defect: a=%q b=%q", a, b)
		}
		if c != a {
			t.Fatalf("same missing-block root cause not deduplicated: a=%q c=%q", a, c)
		}
		if d != b {
			t.Fatalf("same rank-gap root cause not deduplicated: b=%q d=%q", b, d)
		}
		var dkA, dkB string
		if err := r.QueryRow(`SELECT dedup_key FROM request_words WHERE item_id = ?`, a).Scan(&dkA); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT dedup_key FROM request_words WHERE item_id = ?`, b).Scan(&dkB); err != nil {
			return err
		}
		if !strings.HasPrefix(dkA, "drain-hold:settle-failed:") || !strings.HasPrefix(dkB, "drain-hold:settle-failed:") || dkA == dkB {
			t.Fatalf("unexpected dedup keys: a=%q b=%q", dkA, dkB)
		}
		return nil
	})
}

func TestRoutineHoldDoesNotEscalateInConsumerRepo(t *testing.T) {
	f, l := passFixture(t, "item-a")
	if err := l.holdItemFault(context.Background(), Candidate{ItemID: "item-a", RunID: "run-a1", LaneID: "lane-1"}, ReasonSettleFailed, "outside-work seat error"); err != nil {
		t.Fatal(err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		fa, ok := faults["item-a"]
		if !ok {
			t.Fatalf("expected active item fault for item-a")
		}
		if fa.ClearKind == "item" || fa.ClearItem != "" {
			t.Fatalf("consumer repo fault = %+v, want no ClearItem escalation", fa)
		}
		var count int
		if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE title LIKE 'Fix drain %'`).Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			t.Fatalf("consumer repo filed %d Fix drain defect item(s), want 0", count)
		}
		return nil
	})
}

func TestAttemptZeroFaultHoldClearedBeforeAttemptOneLaunch(t *testing.T) {
	t.Run("clearItemFault-clears-holds-row", func(t *testing.T) {
		f, l := passFixture(t, "item-a")
		if err := l.holdItemFault(context.Background(), Candidate{ItemID: "item-a", RunID: "run-item-a-a1-n1", LaneID: "lane-1"}, ReasonAdapterRefused, "adapter refused"); err != nil {
			t.Fatal(err)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			faults, err := ReadItemFaults(tx.Reader())
			if err != nil {
				return err
			}
			fault, ok := faults["item-a"]
			if !ok {
				t.Fatalf("expected active item fault")
			}
			var active int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM holds WHERE item_id='item-a' AND cause=? AND state=?`, item.HoldCauseItemFault, item.HoldStateActive).Scan(&active); err != nil {
				return err
			}
			if active != 1 {
				t.Fatalf("active item-fault holds = %d, want 1", active)
			}
			return clearItemFault(tx, fault, l.cfg.Now())
		})
		fixtureRead(t, f, func(r *store.Reader) error {
			var active int
			if err := r.QueryRow(`SELECT COUNT(*) FROM holds WHERE item_id='item-a' AND cause=? AND state=?`, item.HoldCauseItemFault, item.HoldStateActive).Scan(&active); err != nil {
				return err
			}
			if active != 0 {
				t.Fatalf("active item-fault holds after clear = %d, want 0", active)
			}
			return nil
		})
		plans := mustPlan(t, l)
		if len(plans) == 0 || !isDispatch(plans[0].decision) {
			t.Fatalf("expected dispatch plan after fault cleared, got %+v", plans)
		}
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		ok, _, err := l.applyPlan(context.Background(), plans[0], base, l.cfg.Now())
		if err != nil || !ok {
			t.Fatalf("applyPlan = (%v, %v), want (true, nil)", ok, err)
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			fs, err := statepartition.ReconcileSnapshot(r)
			if err != nil {
				return err
			}
			for _, fault := range fs {
				if fault.Kind == statepartition.FaultHoldViolatedByRun {
					t.Fatalf("unexpected %s mismatch: %+v", statepartition.FaultHoldViolatedByRun, fault)
				}
			}
			return nil
		})
	})

	t.Run("stale-holds-row-cleared-on-attempt-launch", func(t *testing.T) {
		f, l := passFixture(t, "item-a")
		plans := mustPlan(t, l)
		if len(plans) == 0 || !isDispatch(plans[0].decision) {
			t.Fatalf("expected dispatch plan, got %+v", plans)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := item.RecordHold(tx, item.HoldRecord{
				ItemID:           "item-a",
				Cause:            item.HoldCauseItemFault,
				AuthorizedMover:  "operator",
				ReleasePredicate: ReasonStageFailed,
			}, l.cfg.Now())
			return err
		})
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		ok, _, err := l.applyPlan(context.Background(), plans[0], base, l.cfg.Now())
		if err != nil || !ok {
			t.Fatalf("applyPlan = (%v, %v), want (true, nil)", ok, err)
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			var active int
			if err := r.QueryRow(`SELECT COUNT(*) FROM holds WHERE item_id='item-a' AND cause=? AND state=?`, item.HoldCauseItemFault, item.HoldStateActive).Scan(&active); err != nil {
				return err
			}
			if active != 0 {
				t.Fatalf("stale active item-fault holds after launch = %d, want 0", active)
			}
			fs, err := statepartition.ReconcileSnapshot(r)
			if err != nil {
				return err
			}
			for _, fault := range fs {
				if fault.Kind == statepartition.FaultHoldViolatedByRun {
					t.Fatalf("unexpected %s mismatch: %+v", statepartition.FaultHoldViolatedByRun, fault)
				}
			}
			return nil
		})
	})

	t.Run("active-fault-blocks-attempt-launch", func(t *testing.T) {
		f, l := passFixture(t, "item-a")
		plans := mustPlan(t, l)
		if len(plans) == 0 || !isDispatch(plans[0].decision) {
			t.Fatalf("expected dispatch plan, got %+v", plans)
		}
		if err := l.holdItemFault(context.Background(), Candidate{ItemID: "item-a", RunID: "run-item-a-a1-n1", LaneID: "lane-1"}, ReasonAdapterRefused, "adapter refused"); err != nil {
			t.Fatal(err)
		}
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		ok, _, err := l.applyPlan(context.Background(), plans[0], base, l.cfg.Now())
		if err != nil || ok {
			t.Fatalf("applyPlan under active fault = (%v, %v), want (false, nil)", ok, err)
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			fs, err := statepartition.ReconcileSnapshot(r)
			if err != nil {
				return err
			}
			for _, fault := range fs {
				if fault.Kind == statepartition.FaultHoldViolatedByRun {
					t.Fatalf("unexpected %s mismatch: %+v", statepartition.FaultHoldViolatedByRun, fault)
				}
			}
			return nil
		})
	})
}

func TestRecoverClearedSettleFaultCandidatesSkipsInertHistory(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "settled", "superseded", "newer-clear", "refused", "recoverable")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`WITH RECURSIVE history(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM history WHERE n<2000)
			INSERT INTO items(item_id,title,state,seat,updated_at)
			SELECT 'history-'||n, 'History', 'in-queue', 'build', 1 FROM history`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id LIKE 'history-%'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,revision,payload)
			SELECT 1, ?, 'item', item_id, 1, json_object('reason', ?, 'run_id', 'run-'||item_id)
			FROM items WHERE state='landed'`, itemFaultClearedKind, ReasonSettleFailed); err != nil {
			return err
		}
		for _, id := range []string{"settled", "superseded", "newer-clear", "refused", "recoverable"} {
			if err := appendEffectOn(tx, itemFaultClearedKind, "item", id, ItemFault{ItemID: id, Reason: ReasonSettleFailed, RunID: "run-" + id}, l.cfg.Now()); err != nil {
				return err
			}
		}
		if err := appendEffectOn(tx, itemFaultClearedKind, "item", "newer-clear", ItemFault{ItemID: "newer-clear", Reason: ReasonStageFailed}, l.cfg.Now()); err != nil {
			return err
		}
		if err := appendEffect(tx, examinationDoneKind, "run-settled", map[string]string{}, l.cfg.Now()); err != nil {
			return err
		}
		if err := appendEffect(tx, RefusalKind, "run-refused", map[string]string{}, l.cfg.Now()); err != nil {
			return err
		}
		return appendEffect(tx, candidateSupersededKind, "run-superseded", map[string]string{}, l.cfg.Now())
	})
	if err := l.readStore(ctx, func(r *store.Reader) error {
		args := []any{itemFaultClearedKind, StateInQueue, ReasonSettleFailed, candidateSupersededKind, examinationDoneKind, RefusalKind, itemTerminalSettledKind}
		plan, err := r.Query("EXPLAIN QUERY PLAN "+recoverableSettleFaultClearsSQL, args...)
		if err != nil {
			return err
		}
		defer plan.Close()
		var readySearch, clearSearch bool
		for plan.Next() {
			var id, parent, unused int
			var detail string
			if err := plan.Scan(&id, &parent, &unused, &detail); err != nil {
				return err
			}
			t.Log(detail)
			readySearch = readySearch || strings.Contains(detail, "SEARCH i USING COVERING INDEX items_state (state=?)")
			clearSearch = clearSearch || strings.Contains(detail, "SEARCH last_clear USING INDEX idx_events_object_kind_seq (object_id=? AND kind=?)")
			if strings.HasPrefix(detail, "SCAN ") {
				t.Errorf("recovery plan scans history: %s", detail)
			}
		}
		if err := plan.Err(); err != nil {
			return err
		}
		if err := plan.Close(); err != nil {
			return err
		}
		if !readySearch || !clearSearch {
			t.Error("recovery must use the ready-state and item-scoped clear indexes")
		}
		rows, err := r.Query(recoverableSettleFaultClearsSQL, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		var candidates []string
		for rows.Next() {
			var id string
			var payload []byte
			if err := rows.Scan(&id, &payload); err != nil {
				return err
			}
			candidates = append(candidates, id)
		}
		if len(candidates) != 1 || candidates[0] != "recoverable" {
			t.Errorf("recoverable clears = %v, want only recoverable", candidates)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, examinationDoneKind, "run-recoverable", map[string]string{}, l.cfg.Now())
	})
	before := pendingHistoryCacheFor(f.storePath).Folds.Load()
	if err := l.recoverClearedSettleFaultCandidates(ctx); err != nil {
		t.Fatal(err)
	}
	if got := pendingHistoryCacheFor(f.storePath).Folds.Load() - before; got != 0 {
		t.Fatalf("recovery entered pending history %d times without an eligible clear", got)
	}
}

// An infrastructure-repeat hold waits for backend recovery, not a filed .tillr/log defect (D-OD21).
func TestInfrastructureRepeatIsNotRoutineDefectEscalatable(t *testing.T) {
	if isRoutineDefectEscalatable(ReasonInfrastructureRepeat) {
		t.Fatalf("%s must not file a routine hold defect", ReasonInfrastructureRepeat)
	}
	if !isRoutineDefectEscalatable(ReasonSettleFailed) {
		t.Fatalf("%s should stay escalatable", ReasonSettleFailed)
	}
}

// planDecisionFor returns the planned decision for itemID.
func planDecisionFor(t *testing.T, l *Loop, itemID string) Decision {
	t.Helper()
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == itemID {
			return p.decision
		}
	}
	t.Fatalf("no planned decision for %s", itemID)
	return Decision{}
}
