package drain

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestDrainDualMatchReaders(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	for _, verdictKind := range []string{GateVerdictKind, LegacyGateVerdictKind} {
		t.Run(verdictKind, func(t *testing.T) {
			t.Parallel()
			storePath := filepath.Join(t.TempDir(), "tillr.db")
			s, err := store.Open(ctx, storePath, true)
			if err != nil {
				t.Fatalf("open store: %v", err)
			}
			defer s.Close()

			// Seed events covering each dual-matching reader under verdictKind.
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				insert := func(kind, objType, objID, payload string) {
					t.Helper()
					if _, err := tx.Exec(
						`INSERT INTO events(kind, object_type, object_id, payload, ts) VALUES (?, ?, ?, ?, 1)`,
						kind, objType, objID, payload,
					); err != nil {
						t.Fatalf("insert %s for %s: %v", kind, objID, err)
					}
				}

				// For recordKeptCandidateFixerAttached: a stale fixer-attached BEFORE the verdict
				// must not suppress recording a new fixer-attached AFTER the verdict.
				insert(FixerAttachedKind, "run", "run-kept", `{"kept_candidate":true}`)
				insert(verdictKind, "run", "run-kept", `{"result":"fail"}`)

				// For hasLaterGateVerdict: a verdict after fault seq=1.
				insert(verdictKind, "run", "run-fault", `{"result":"pass"}`)

				// For readPending: drain.started then verdict marks the run judged.
				insert(dispatchStartedKind, "run", "run-pending", `{"decision":{"item_id":"item-pending","lane_id":"lane-1","run_request":{"run_id":"run-pending","item_id":"item-pending","lane_id":"lane-1","backend":"fixture"}}}`)
				insert(verdictKind, "run", "run-pending", `{"result":"pass"}`)

				// For readRunHistory & readRunHistoryForItems.
				insert(verdictKind, "run", "run-hist", `{"result":"fail"}`)

				// For refuseJudged.
				insert(verdictKind, "run", "run-refuse", `{"result":"pass"}`)

				// For candidateHasFailedVerdict & appendStoreGateBlockers.
				insert("drain.candidate-ready", "run", "run-cand", `{"item_id":"item-cand","head_sha":"abc123"}`)
				insert(verdictKind, "run", "run-cand", `{"result":"fail"}`)

				// For lane_copy.go: verdict carrying head_sha marks commit recorded.
				insert(verdictKind, "run", "run-lanecopy", `{"head_sha":"deadbeef"}`)
				return nil
			}); err != nil {
				t.Fatalf("seed store: %v", err)
			}

			// 1. recordKeptCandidateFixerAttached (drain/events.go)
			loop := &Loop{cfg: LoopConfig{Store: storePath, Now: time.Now}}
			cand := Candidate{ItemID: "item-kept", RunID: "run-kept", LaneID: "lane-1"}
			hold := trunkFixerHold{FixerID: "fixer-1", RedSHA: "redsha", FailingChecks: []string{"unit"}}
			if err := loop.recordKeptCandidateFixerAttached(ctx, cand, hold); err != nil {
				t.Fatalf("recordKeptCandidateFixerAttached: %v", err)
			}
			var attachedCount int
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				return r.QueryRow(
					`SELECT count(*) FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ?`,
					FixerAttachedKind, "run-kept",
				).Scan(&attachedCount)
			}); err != nil {
				t.Fatalf("count fixer-attached: %v", err)
			}
			if attachedCount != 2 {
				t.Errorf("fixer-attached count = %d, want 2 (stale pre-verdict row must not suppress post-verdict row)", attachedCount)
			}
			// Calling a second time must be idempotent because the post-verdict row now exists.
			if err := loop.recordKeptCandidateFixerAttached(ctx, cand, hold); err != nil {
				t.Fatalf("recordKeptCandidateFixerAttached repeat: %v", err)
			}
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				return r.QueryRow(
					`SELECT count(*) FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ?`,
					FixerAttachedKind, "run-kept",
				).Scan(&attachedCount)
			}); err != nil {
				t.Fatalf("recount fixer-attached: %v", err)
			}
			if attachedCount != 2 {
				t.Errorf("fixer-attached count after repeat = %d, want 2", attachedCount)
			}

			// 2. hasLaterGateVerdict (drain/gate_recovery.go)
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				if !hasLaterGateVerdict(r, ItemFault{RunID: "run-fault", Seq: 0}) {
					t.Errorf("hasLaterGateVerdict = false, want true")
				}
				// 3. readPending (drain/pass.go): judged run is not left as unjudged pending work.
				works, err := readPending(r)
				if err != nil {
					t.Fatalf("readPending: %v", err)
				}
				if w := works["item-pending"]; w != nil && w.GateStall != nil {
					t.Errorf("readPending left GateStall on judged run")
				}
				// 4. readRunHistory & readRunHistoryForItems (drain/plan.go)
				hist, err := readRunHistory(r)
				if err != nil {
					t.Fatalf("readRunHistory: %v", err)
				}
				if !hist.Judged["run-hist"] || hist.GateResults["run-hist"] != "fail" {
					t.Errorf("readRunHistory: judged=%v result=%q, want (true, fail)", hist.Judged["run-hist"], hist.GateResults["run-hist"])
				}
				histFor, err := readRunHistoryForItems(r, []string{"item-hist"}, []string{"run-hist"})
				if err != nil {
					t.Fatalf("readRunHistoryForItems: %v", err)
				}
				if !histFor.Judged["run-hist"] || histFor.GateResults["run-hist"] != "fail" {
					t.Errorf("readRunHistoryForItems: judged=%v result=%q, want (true, fail)", histFor.Judged["run-hist"], histFor.GateResults["run-hist"])
				}
				// 5. candidateHasFailedVerdict (drain/running_agents.go)
				failed, err := candidateHasFailedVerdict(r, "run-cand")
				if err != nil {
					t.Fatalf("candidateHasFailedVerdict: %v", err)
				}
				if !failed {
					t.Errorf("candidateHasFailedVerdict = false, want true")
				}
				// 6. appendStoreGateBlockers (drain/running_agents.go): run with verdict is not a gate blocker.
				var activeExclusive, busyBlockers []exclusiveBlocker
				if err := appendStoreGateBlockers(r, 0, map[string]*pendingWork{}, map[string]bool{}, map[string]bool{}, &activeExclusive, &busyBlockers); err != nil {
					t.Fatalf("appendStoreGateBlockers: %v", err)
				}
				if len(busyBlockers) != 0 || len(activeExclusive) != 0 {
					t.Errorf("appendStoreGateBlockers returned blockers for judged run: active=%+v busy=%+v", activeExclusive, busyBlockers)
				}
				// 7. lane_copy.go query matches verdictKind by head_sha.
				var laneCopyRunID string
				if err := r.QueryRow(
					`SELECT COALESCE(object_id, '') FROM events WHERE kind IN (?, ?) AND json_extract(payload, '$.head_sha') = ? ORDER BY seq DESC LIMIT 1`,
					GateVerdictKind, LegacyGateVerdictKind, "deadbeef",
				).Scan(&laneCopyRunID); err != nil {
					t.Fatalf("lane_copy query: %v", err)
				}
				if laneCopyRunID != "run-lanecopy" {
					t.Errorf("lane_copy runID = %q, want run-lanecopy", laneCopyRunID)
				}
				return nil
			}); err != nil {
				t.Fatalf("ReadTx: %v", err)
			}

			// 8. refuseJudged (drain/resume.go)
			if err := refuseJudged(ctx, storePath, "run-refuse"); err == nil {
				t.Errorf("refuseJudged(run-refuse) = nil, want refusal error")
			}
		})
	}
}
