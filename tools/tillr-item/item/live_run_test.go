package item_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func init() {
	_ = event.Register("drain.live-run", "test")
	_ = event.Register("run.finish", "test")
}

func openLiveRunStore(t *testing.T) *store.Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS landings (
			landing_id TEXT PRIMARY KEY,
			item_id TEXT NOT NULL,
			run_id TEXT NOT NULL,
			result TEXT NOT NULL,
			trunk_after TEXT NOT NULL,
			event_seq INTEGER NOT NULL DEFAULT 0,
			kind TEXT NOT NULL DEFAULT 'final'
		)`)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`CREATE TABLE IF NOT EXISTS runs (
			run_id TEXT PRIMARY KEY,
			item_id TEXT
		)`)
		return err
	}); err != nil {
		t.Fatalf("create test tables: %v", err)
	}
	return s
}

func writeLiveRunItem(t *testing.T, s *store.Store, itemID string, criteria []map[string]any) {
	t.Helper()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	raw, err := json.Marshal(map[string]any{
		"item_id":  itemID,
		"title":    "Live run item",
		"state":    "in-queue",
		"criteria": criteria,
	})
	if err != nil {
		t.Fatal(err)
	}
	env := record.Envelope{
		RecordVersion: 1,
		Kind:          item.RecordKind,
		ID:            "rec-" + itemID,
		CreatedAt:     now,
		Payload:       raw,
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Apply(context.Background(), tx, env)
		return err
	}); err != nil {
		t.Fatalf("apply %s: %v", itemID, err)
	}
}

func recordTestVerdict(t *testing.T, s *store.Store, payload map[string]any) error {
	t.Helper()
	now := time.Date(2026, 12, 2, 12, 5, 0, 0, time.UTC)
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	env := record.Envelope{
		RecordVersion: 1,
		Kind:          item.VerdictRecordKind,
		ID:            "verdict-test",
		CreatedAt:     now,
		Payload:       raw,
	}
	return s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.RecordVerdict(context.Background(), tx, env)
		return err
	})
}

func TestLiveRunSchemaMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.Exec(`
		CREATE TABLE items (
			item_id TEXT PRIMARY KEY,
			title TEXT NOT NULL,
			body_ref TEXT,
			state TEXT NOT NULL,
			design_doc TEXT,
			updated_at INTEGER NOT NULL,
			event_seq INTEGER NOT NULL DEFAULT 0
		);
		CREATE TABLE item_criteria (
			item_id TEXT NOT NULL REFERENCES items(item_id),
			criterion_id TEXT NOT NULL,
			text TEXT NOT NULL,
			state TEXT NOT NULL,
			PRIMARY KEY(item_id, criterion_id)
		);
		INSERT INTO items(item_id, title, state, updated_at) VALUES('item-legacy', 'Legacy', 'in-queue', 1);
		INSERT INTO item_criteria(item_id, criterion_id, text, state) VALUES('item-legacy', 'c1', 'Legacy crit', '');
	`)
	if err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()

	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatalf("reopen legacy store: %v", err)
	}
	defer s.Close()

	if got := column(t, s, `SELECT live_check FROM item_criteria WHERE item_id='item-legacy' AND criterion_id='c1'`); got != "" {
		t.Fatalf("legacy live_check = %q, want empty", got)
	}

	writeLiveRunItem(t, s, "item-new-live", []map[string]any{
		{"criterion_id": "c1", "text": "Live smoke passes", "claim_class": item.ClaimLiveRun, "live_check": "product-live-smoke"},
	})
	if got := column(t, s, `SELECT claim_class || '|' || live_check FROM item_criteria WHERE item_id='item-new-live' AND criterion_id='c1'`); got != "live-run|product-live-smoke" {
		t.Fatalf("new live_check = %q, want live-run|product-live-smoke", got)
	}
}

func TestLiveRunMonotonicHardening(t *testing.T) {
	allClasses := []string{item.ClaimVerification, item.ClaimLiveRun, item.ClaimRedGateTriage, item.ClaimDirection, item.ClaimOwnerOnly}
	for _, from := range allClasses {
		for _, to := range allClasses {
			t.Run(from+"/"+to, func(t *testing.T) {
				s := syncStore(t)
				runSync(t, s, "", doc("docs/claims.md", claimBlock("item-claims", from)))
				report := runSync(t, s, "", doc("docs/claims.md", claimBlock("item-claims", to)))
				allowed := from == to ||
					from == item.ClaimVerification ||
					(to == item.ClaimOwnerOnly && (from == item.ClaimLiveRun || from == item.ClaimDirection || from == item.ClaimRedGateTriage))
				want := from
				if allowed {
					want = to
					if len(report.Findings) != 0 {
						t.Fatalf("expected allowed move %s->%s, got findings: %+v", from, to, report.Findings)
					}
				} else {
					if len(report.Findings) != 1 || report.Findings[0].Rule != "claim-class-weakened" {
						t.Fatalf("expected claim-class-weakened for %s->%s, got: %+v", from, to, report.Findings)
					}
				}
				if got := column(t, s, `SELECT claim_class FROM item_criteria WHERE criterion_id='c1'`); got != want {
					t.Fatalf("claim_class = %q, want %q", got, want)
				}
			})
		}
	}

	// Omitting an unjudged live-run criterion is also refused as claim-class-weakened.
	s := openLiveRunStore(t)
	writeLiveRunItem(t, s, "item-omit", []map[string]any{
		{"criterion_id": "c1", "text": "Build passes", "claim_class": item.ClaimVerification},
		{"criterion_id": "c2", "text": "Live smoke", "claim_class": item.ClaimLiveRun, "live_check": "product-live-smoke"},
	})
	raw, _ := json.Marshal(map[string]any{
		"item_id": "item-omit",
		"title":   "Live run item",
		"state":   "in-queue",
		"criteria": []map[string]any{
			{"criterion_id": "c1", "text": "Build passes", "claim_class": item.ClaimVerification},
		},
	})
	err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Apply(context.Background(), tx, record.Envelope{
			RecordVersion: 1, Kind: item.RecordKind, ID: "rec-omit-2",
			CreatedAt: time.Date(2026, 12, 2, 12, 1, 0, 0, time.UTC), Payload: raw,
		})
		return err
	})
	rej, ok := item.RejectionOf(err)
	if !ok || rej.Rule != "claim-class-weakened" {
		t.Fatalf("omitting live-run criterion: got %v, want claim-class-weakened", err)
	}
}

func TestCheckLandedCriteriaWithLiveRun(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 10, 0, 0, time.UTC)

	seedLanding := func(t *testing.T, s *store.Store, itemID, sha string, seq int64) {
		t.Helper()
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := tx.Exec(
				`INSERT INTO landings(landing_id, item_id, run_id, result, trunk_after, event_seq, kind) VALUES(?,?,?,?,?,?,?)`,
				"land-"+itemID+"-"+sha, itemID, "run-worker-1", "landed", sha, seq, "final",
			)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	moveToLanded := func(s *store.Store, itemID string) error {
		return s.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := item.SetStateWithReceipt(context.Background(), tx, itemID, "landed", now, item.MoveReceipt{
				By: "tillr-drain", Reason: "landed",
			})
			return err
		})
	}

	t.Run("zero live-run requires all done", func(t *testing.T) {
		s := openLiveRunStore(t)
		writeLiveRunItem(t, s, "item-zero", []map[string]any{
			{"criterion_id": "c1", "text": "Build passes", "claim_class": item.ClaimVerification},
		})
		seedLanding(t, s, "item-zero", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", 1)
		err := moveToLanded(s, "item-zero")
		rej, ok := item.RejectionOf(err)
		if !ok || rej.Rule != "landed-criteria-unmet" {
			t.Fatalf("got %v, want landed-criteria-unmet", err)
		}
	})

	t.Run("all live-run enters landed", func(t *testing.T) {
		s := openLiveRunStore(t)
		writeLiveRunItem(t, s, "item-all", []map[string]any{
			{"criterion_id": "c1", "text": "Live smoke", "claim_class": item.ClaimLiveRun, "live_check": "smoke"},
		})
		seedLanding(t, s, "item-all", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", 1)
		if err := moveToLanded(s, "item-all"); err != nil {
			t.Fatalf("all live-run item refused landing: %v", err)
		}
	})

	t.Run("mixed verification done and live-run unjudged enters landed", func(t *testing.T) {
		s := openLiveRunStore(t)
		writeLiveRunItem(t, s, "item-mix", []map[string]any{
			{"criterion_id": "c1", "text": "Unit tests", "claim_class": item.ClaimVerification},
			{"criterion_id": "c2", "text": "Live smoke", "claim_class": item.ClaimLiveRun, "live_check": "smoke"},
		})
		if err := recordTestVerdict(t, s, map[string]any{
			"item_id": "item-mix", "criterion_id": "c1", "criterion_hash": item.CriterionHash("Unit tests"),
			"verdict": item.VerdictDone, "claim_class": item.ClaimVerification,
			"reason": "gate passed", "evidence": []string{"gate-verdict-1"}, "actor_kind": item.ActorMechanical,
		}); err != nil {
			t.Fatal(err)
		}
		seedLanding(t, s, "item-mix", "cccccccccccccccccccccccccccccccccccccccc", 1)
		if err := moveToLanded(s, "item-mix"); err != nil {
			t.Fatalf("mixed live-run item refused landing: %v", err)
		}
	})

	t.Run("live-run blocked or defective refuses landing", func(t *testing.T) {
		for _, v := range []string{item.VerdictBlocked, item.VerdictDefective} {
			s := openLiveRunStore(t)
			writeLiveRunItem(t, s, "item-bad", []map[string]any{
				{"criterion_id": "c1", "text": "Live smoke", "claim_class": item.ClaimLiveRun},
			})
			if err := recordTestVerdict(t, s, map[string]any{
				"item_id": "item-bad", "criterion_id": "c1", "criterion_hash": item.CriterionHash("Live smoke"),
				"verdict": v, "claim_class": item.ClaimLiveRun,
				"reason": "bad", "evidence": []string{"owner:note"}, "actor_kind": item.ActorHuman,
			}); err != nil {
				t.Fatal(err)
			}
			seedLanding(t, s, "item-bad", "dddddddddddddddddddddddddddddddddddddddd", 1)
			err := moveToLanded(s, "item-bad")
			rej, ok := item.RejectionOf(err)
			if !ok || rej.Rule != "landed-criteria-unmet" {
				t.Fatalf("%s: got %v, want landed-criteria-unmet", v, err)
			}
		}
	})
}

func TestLandingWatermarkProjectionAcrossRelandings(t *testing.T) {
	s := openLiveRunStore(t)
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	l1 := strings.Repeat("1", 40)
	l2 := strings.Repeat("2", 40)

	writeLiveRunItem(t, s, "item-wm", []map[string]any{
		{"criterion_id": "c1", "text": "Unit tests", "claim_class": item.ClaimVerification},
		{"criterion_id": "c2", "text": "Live smoke", "claim_class": item.ClaimLiveRun, "live_check": "product-live-smoke"},
	})
	if err := recordTestVerdict(t, s, map[string]any{
		"item_id": "item-wm", "criterion_id": "c1", "criterion_hash": item.CriterionHash("Unit tests"),
		"verdict": item.VerdictDone, "claim_class": item.ClaimVerification,
		"reason": "ok", "evidence": []string{"gate-verdict-1"}, "actor_kind": item.ActorMechanical,
	}); err != nil {
		t.Fatal(err)
	}

	// Land L1 using the current event_seq watermark.
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var seq int64
		if err := tx.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&seq); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT INTO landings(landing_id, item_id, run_id, result, trunk_after, event_seq, kind) VALUES(?,?,?,?,?,?,?)`,
			"land-1", "item-wm", "run-1", "landed", l1, seq+1, "final",
		); err != nil {
			return err
		}
		_, err := item.SetStateWithReceipt(context.Background(), tx, "item-wm", "landed", now, item.MoveReceipt{
			By: "tillr-drain", Reason: "landed L1",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// c2 is owed on L1.
	var owed []item.OwedLiveProof
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		owed, err = item.OwedLiveProofs(r, "item-wm")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(owed) != 1 || owed[0].CriterionID != "c2" || owed[0].LandedSHA != l1 {
		t.Fatalf("after L1: owed = %+v, want c2 on %s", owed, l1)
	}

	// Live run fails on L1: record not-done and reopen to in-queue.
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		evPayload, _ := json.Marshal(map[string]any{
			"check_id": "product-live-smoke", "environment": "staging", "result": "fail",
			"evaluated_commit": l1, "covered_items": []string{"item-wm"},
		})
		oid := "live-run-fail-1"
		if _, err := tx.Append(event.Event{
			Kind: "drain.live-run", ObjectType: "live-run", ObjectID: &oid, Payload: evPayload, At: now,
		}); err != nil {
			return err
		}
		vRaw, _ := json.Marshal(map[string]any{
			"item_id": "item-wm", "criterion_id": "c2", "criterion_hash": item.CriterionHash("Live smoke"),
			"verdict": item.VerdictNotDone, "claim_class": item.ClaimLiveRun,
			"reason": "live fail", "evidence": []string{"live-run:live-run-fail-1"},
			"actor_kind": item.ActorAgent, "actor": "eval-1", "judged_actor": "run-1",
		})
		if _, err := item.RecordVerdict(context.Background(), tx, record.Envelope{
			RecordVersion: 1, Kind: item.VerdictRecordKind, ID: "v-fail", CreatedAt: now, Payload: vRaw,
		}); err != nil {
			return err
		}
		_, err := item.SetStateWithReceipt(context.Background(), tx, "item-wm", "in-queue", now, item.MoveReceipt{
			By: "tillr-drain", Reason: "live fail",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// While in-queue, no owed live proof is projected.
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		owed, err = item.OwedLiveProofs(r, "item-wm")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(owed) != 0 {
		t.Fatalf("while in-queue: owed = %+v, want empty", owed)
	}

	// Re-land L2 at a higher event_seq than L1's not-done verdict.
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var seq int64
		if err := tx.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&seq); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT INTO landings(landing_id, item_id, run_id, result, trunk_after, event_seq, kind) VALUES(?,?,?,?,?,?,?)`,
			"land-2", "item-wm", "run-2", "landed", l2, seq+1, "final",
		); err != nil {
			return err
		}
		_, err := item.SetStateWithReceipt(context.Background(), tx, "item-wm", "landed", now, item.MoveReceipt{
			By: "tillr-drain", Reason: "landed L2",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// c2 is now projected as owed on L2 despite L1's not-done row in item_criteria.
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		owed, err = item.OwedLiveProofs(r, "item-wm")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(owed) != 1 || owed[0].CriterionID != "c2" || owed[0].LandedSHA != l2 {
		t.Fatalf("after L2: owed = %+v, want c2 on %s", owed, l2)
	}

	// Passing live run on L2 clears owed proof.
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		evPayload, _ := json.Marshal(map[string]any{
			"check_id": "product-live-smoke", "environment": "staging", "result": "pass",
			"evaluated_commit": l2, "covered_items": []string{"item-wm"},
		})
		oid := "live-run-pass-2"
		if _, err := tx.Append(event.Event{
			Kind: "drain.live-run", ObjectType: "live-run", ObjectID: &oid, Payload: evPayload, At: now,
		}); err != nil {
			return err
		}
		vRaw, _ := json.Marshal(map[string]any{
			"item_id": "item-wm", "criterion_id": "c2", "criterion_hash": item.CriterionHash("Live smoke"),
			"verdict": item.VerdictDone, "claim_class": item.ClaimLiveRun,
			"reason": "live pass", "evidence": []string{"live-run:live-run-pass-2"},
			"actor_kind": item.ActorAgent, "actor": "eval-2", "judged_actor": "run-2",
		})
		_, err := item.RecordVerdict(context.Background(), tx, record.Envelope{
			RecordVersion: 1, Kind: item.VerdictRecordKind, ID: "v-pass", CreatedAt: now, Payload: vRaw,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		owed, err = item.OwedLiveProofs(r, "item-wm")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(owed) != 0 {
		t.Fatalf("after L2 pass: owed = %+v, want empty", owed)
	}
}

func TestEvaluatorExcludesLiveRunFromPreMergeJudgeClasses(t *testing.T) {
	s := openLiveRunStore(t)
	graph := `{"stages":[{"id":"verify","kind":"agent","access":"read_only","judge_classes":["live-run"]}],"exit":{"evaluator_slot":"verify","requires_nodes":["verify"]}}`
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS workflow_selections (item_id TEXT PRIMARY KEY, workflow TEXT, source TEXT, graph TEXT)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO workflow_selections(item_id, workflow, source, graph) VALUES('item-ev', 'review@v1', 'policy', ?)`, graph)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var err error
	_ = s.ReadTx(context.Background(), func(r *store.Reader) error {
		_, err = item.ReadEvaluatorBinding(r, "item-ev")
		return nil
	})
	rej, ok := item.RejectionOf(err)
	if !ok || rej.Rule != "evaluator-selection" {
		t.Fatalf("got %v, want evaluator-selection", err)
	}
}

func TestRecordVerdictLiveRunProvenance(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	lSHA := strings.Repeat("a", 40)
	tipSHA := strings.Repeat("b", 40)
	workerSession := "11111111-1111-4111-8111-111111111111"

	setup := func(t *testing.T) *store.Store {
		t.Helper()
		s := openLiveRunStore(t)
		writeLiveRunItem(t, s, "item-prov", []map[string]any{
			{"criterion_id": "c1", "text": "Live smoke", "claim_class": item.ClaimLiveRun, "live_check": "product-live-smoke"},
		})
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			if _, err := tx.Exec(
				`INSERT INTO landings(landing_id, item_id, run_id, result, trunk_after, event_seq, kind) VALUES(?,?,?,?,?,?,?)`,
				"land-1", "item-prov", "run-worker-1", "landed", lSHA, 5, "final",
			); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id) VALUES('run-worker-2', 'item-prov')`); err != nil {
				return err
			}
			// Record a run event carrying the authoring worker session_id.
			if _, err := tx.Exec(
				`INSERT INTO events(ts, kind, session_id, object_type, object_id, payload) VALUES(?,?,?,?,?,?)`,
				now.UnixMilli(), "run.finish", workerSession, "run", "run-worker-1", `{"item_id":"item-prov"}`,
			); err != nil {
				return err
			}
			evPass, _ := json.Marshal(map[string]any{
				"check_id": "product-live-smoke", "environment": "staging", "result": "pass",
				"evaluated_commit": lSHA, "covered_items": []string{"item-prov"},
			})
			oid := "lr-pass"
			if _, err := tx.Append(event.Event{
				Kind: "drain.live-run", ObjectType: "live-run", ObjectID: &oid, Payload: evPass, At: now,
			}); err != nil {
				return err
			}
			evBatch, _ := json.Marshal(map[string]any{
				"check_id": "product-live-smoke", "environment": "staging", "result": "pass",
				"evaluated_commit": tipSHA,
				"covered_items":    []map[string]any{{"item_id": "item-prov", "landed_sha": lSHA}},
			})
			oidBatch := "lr-batch"
			if _, err := tx.Append(event.Event{
				Kind: "drain.live-run", ObjectType: "live-run", ObjectID: &oidBatch, Payload: evBatch, At: now,
			}); err != nil {
				return err
			}
			evTip, _ := json.Marshal(map[string]any{
				"check_id": "product-live-smoke", "environment": "staging", "result": "pass",
				"evaluated_commit": tipSHA, "covered_items": []string{"item-prov"},
				"landed_shas": map[string]string{"item-prov": lSHA},
			})
			oidTip := "lr-tip"
			if _, err := tx.Append(event.Event{
				Kind: "drain.live-run", ObjectType: "live-run", ObjectID: &oidTip, Payload: evTip, At: now,
			}); err != nil {
				return err
			}
			evFail, _ := json.Marshal(map[string]any{
				"check_id": "product-live-smoke", "environment": "staging", "result": "fail",
				"evaluated_commit": lSHA, "item_id": "item-prov", "covered_items": []string{"item-prov"},
			})
			oidFail := "lr-fail"
			if _, err := tx.Append(event.Event{
				Kind: "drain.live-run", ObjectType: "live-run", ObjectID: &oidFail, Payload: evFail, At: now,
			}); err != nil {
				return err
			}
			evWrongCheck, _ := json.Marshal(map[string]any{
				"check_id": "other-check", "environment": "staging", "result": "pass",
				"evaluated_commit": lSHA, "covered_items": []string{"item-prov"},
			})
			oidWrong := "lr-wrong-check"
			_, err := tx.Append(event.Event{
				Kind: "drain.live-run", ObjectType: "live-run", ObjectID: &oidWrong, Payload: evWrongCheck, At: now,
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return s
	}

	base := func() map[string]any {
		return map[string]any{
			"item_id": "item-prov", "criterion_id": "c1", "criterion_hash": item.CriterionHash("Live smoke"),
			"verdict": item.VerdictDone, "claim_class": item.ClaimLiveRun,
			"reason": "verified", "evidence": []string{"live-run:lr-pass"},
			"actor_kind": item.ActorAgent, "actor": "run-eval-1", "judged_actor": "run-worker-1",
		}
	}

	assertRule := func(t *testing.T, err error, wantRule string) {
		t.Helper()
		rej, ok := item.RejectionOf(err)
		if !ok || rej.Rule != wantRule {
			t.Fatalf("got %v, want rule %q", err, wantRule)
		}
	}

	mechanical := func() map[string]any {
		p := base()
		p["actor_kind"] = item.ActorMechanical
		p["actor"] = "drain/live-run"
		delete(p, "judged_actor")
		return p
	}

	t.Run("mechanical citing matching live-run event accepted", func(t *testing.T) {
		s := setup(t)
		if err := recordTestVerdict(t, s, mechanical()); err != nil {
			t.Fatalf("mechanical verdict refused: %v", err)
		}
	})

	t.Run("mechanical citing tip run with landed_shas accepted", func(t *testing.T) {
		s := setup(t)
		p := mechanical()
		p["evidence"] = []string{"live-run:lr-tip"}
		if err := recordTestVerdict(t, s, p); err != nil {
			t.Fatalf("mechanical tip verdict refused: %v", err)
		}
	})

	t.Run("mechanical not-done citing failing live-run event accepted", func(t *testing.T) {
		s := setup(t)
		p := mechanical()
		p["verdict"] = item.VerdictNotDone
		p["evidence"] = []string{"live-run:lr-fail"}
		if err := recordTestVerdict(t, s, p); err != nil {
			t.Fatalf("mechanical not-done verdict refused: %v", err)
		}
	})

	t.Run("mechanical done citing failing live-run event refused", func(t *testing.T) {
		s := setup(t)
		p := mechanical()
		p["evidence"] = []string{"live-run:lr-fail"}
		assertRule(t, recordTestVerdict(t, s, p), "live-evidence-missing")
	})

	t.Run("mechanical citing only gate.verdict.json refused", func(t *testing.T) {
		s := setup(t)
		p := mechanical()
		p["evidence"] = []string{"gate.verdict.json"}
		assertRule(t, recordTestVerdict(t, s, p), "live-evidence-missing")
	})

	t.Run("mechanical citing wrong check_id refused", func(t *testing.T) {
		s := setup(t)
		p := mechanical()
		p["evidence"] = []string{"live-run:lr-wrong-check"}
		assertRule(t, recordTestVerdict(t, s, p), "live-evidence-missing")
	})

	t.Run("mechanical blocked or defective refused", func(t *testing.T) {
		for _, v := range []string{item.VerdictBlocked, item.VerdictDefective} {
			s := setup(t)
			p := mechanical()
			p["verdict"] = v
			assertRule(t, recordTestVerdict(t, s, p), "claim-class-actor")
		}
	})

	t.Run("human empty evidence refused", func(t *testing.T) {
		s := setup(t)
		p := base()
		p["actor_kind"] = item.ActorHuman
		p["evidence"] = []string{}
		delete(p, "actor")
		delete(p, "judged_actor")
		assertRule(t, recordTestVerdict(t, s, p), "verdict-evidence")
	})

	t.Run("human with evidence accepted", func(t *testing.T) {
		s := setup(t)
		p := base()
		p["actor_kind"] = item.ActorHuman
		p["evidence"] = []string{"commit:" + lSHA, "external-build:123"}
		delete(p, "actor")
		delete(p, "judged_actor")
		if err := recordTestVerdict(t, s, p); err != nil {
			t.Fatalf("human verdict refused: %v", err)
		}
	})

	t.Run("agent citing only gate.verdict.json refused", func(t *testing.T) {
		s := setup(t)
		p := base()
		p["evidence"] = []string{"gate.verdict.json"}
		assertRule(t, recordTestVerdict(t, s, p), "live-evidence-missing")
	})

	t.Run("agent citing wrong check_id refused", func(t *testing.T) {
		s := setup(t)
		p := base()
		p["evidence"] = []string{"live-run:lr-wrong-check"}
		assertRule(t, recordTestVerdict(t, s, p), "live-evidence-missing")
	})

	t.Run("agent self-judging authoring run refused even with spoofed judged_actor", func(t *testing.T) {
		s := setup(t)
		p := base()
		p["actor"] = "run-worker-2"
		p["judged_actor"] = "unrelated-run"
		assertRule(t, recordTestVerdict(t, s, p), "self-judging")
	})

	t.Run("agent self-judging authoring session refused", func(t *testing.T) {
		s := setup(t)
		p := base()
		p["actor"] = "run=run-eval-1;session=" + workerSession
		p["judged_actor"] = "unrelated-run"
		assertRule(t, recordTestVerdict(t, s, p), "self-judging")
	})

	t.Run("independent agent citing matching live-run event accepted", func(t *testing.T) {
		s := setup(t)
		p := base()
		if err := recordTestVerdict(t, s, p); err != nil {
			t.Fatalf("independent agent verdict refused: %v", err)
		}
	})

	t.Run("independent agent citing coalesced batch live-run event accepted", func(t *testing.T) {
		s := setup(t)
		p := base()
		p["evidence"] = []string{"live-run:lr-batch"}
		if err := recordTestVerdict(t, s, p); err != nil {
			t.Fatalf("coalesced batch agent verdict refused: %v", err)
		}
	})
}
