package land

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestReconcilerPublicationRefusal(t *testing.T) {
	ctx := context.Background()
	globalCfg := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(globalCfg, []byte("[user]\n\tname = Test Lander\n\temail = lander@example.invalid\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", globalCfg)

	repo := t.TempDir()
	runGitTest(t, repo, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "seed.txt"), []byte("seed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "add", "seed.txt")
	runGitTest(t, repo, "commit", "-m", "seed")

	trunk, err := OpenTrunk(repo)
	if err != nil {
		t.Fatal(err)
	}
	baseSHA, err := trunk.Head("refs/heads/main")
	if err != nil {
		t.Fatal(err)
	}

	// Create two candidate commits on separate branches from baseSHA.
	runGitTest(t, repo, "checkout", "-b", "cand-bad", baseSHA)
	if err := os.WriteFile(filepath.Join(repo, "bad.txt"), []byte("bad\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "add", "bad.txt")
	runGitTest(t, repo, "commit", "-m", "bad candidate")
	badHead, err := trunk.Head("refs/heads/cand-bad")
	if err != nil {
		t.Fatal(err)
	}
	badTree, err := trunk.TreeOf(badHead)
	if err != nil {
		t.Fatal(err)
	}

	runGitTest(t, repo, "checkout", "-b", "cand-ok", baseSHA)
	if err := os.WriteFile(filepath.Join(repo, "ok.txt"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "add", "ok.txt")
	runGitTest(t, repo, "commit", "-m", "ok candidate")
	okHead, err := trunk.Head("refs/heads/cand-ok")
	if err != nil {
		t.Fatal(err)
	}
	okTree, err := trunk.TreeOf(okHead)
	if err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "checkout", "main")

	s := openTestStore(t)
	now := time.Unix(1700000500, 0).UTC()

	// Seed items + runs tables and a per-item contradiction on item-bad (blocked + running run).
	// item-ok is independent and in-queue.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, q := range []string{
			`CREATE TABLE IF NOT EXISTS items (item_id TEXT PRIMARY KEY, state TEXT NOT NULL)`,
			`CREATE TABLE IF NOT EXISTS runs (run_id TEXT PRIMARY KEY, item_id TEXT, lane_id TEXT, state TEXT NOT NULL)`,
			`INSERT INTO items (item_id, state) VALUES ('item-bad', 'blocked'), ('item-ok', 'in-queue')`,
			`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES ('run-bad', 'item-bad', 'lane-bad', 'fixture', 'running', 1, 0)`,
		} {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Startup recovery evaluates ReconcileSnapshot and emits land.reconciliation-fault.
	if _, err := RecoverPublishingClaims(ctx, s, trunk, now); err != nil {
		t.Fatalf("RecoverPublishingClaims: %v", err)
	}
	var evCount int
	var rawPayload string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=?`, ReconciliationFaultKind).Scan(&evCount); err != nil {
			return err
		}
		return r.QueryRow(`SELECT payload FROM events WHERE kind=? ORDER BY seq DESC LIMIT 1`, ReconciliationFaultKind).Scan(&rawPayload)
	}); err != nil {
		t.Fatal(err)
	}
	if evCount != 1 {
		t.Fatalf("expected 1 %s event after startup recovery, got %d", ReconciliationFaultKind, evCount)
	}
	var payload struct {
		Source     string `json:"source"`
		GlobalHalt bool   `json:"global_halt"`
	}
	if err := json.Unmarshal([]byte(rawPayload), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Source != "land-startup-recovery" || payload.GlobalHalt {
		t.Fatalf("unexpected recovery payload: %+v", payload)
	}

	// 2. Land refuses quarantined item-bad without moving refs/heads/main.
	refused, err := Land(ctx, s, trunk, LandingRequest{
		ItemID:  "item-bad",
		RunID:   "run-land-bad",
		BaseRef: "refs/heads/main",
		BaseSHA: baseSHA,
		HeadSHA: badHead,
		Verdict: Verdict{VerdictID: "v-bad", Result: VerdictPass, BaseSHA: baseSHA, TreeSHA: badTree},
		At:      now.Add(time.Second),
	})
	if err != nil {
		t.Fatalf("Land item-bad: %v", err)
	}
	if refused.Result != ResultRefused || refused.Reason != ReasonReconciliationFault {
		t.Fatalf("item-bad result = (%q, %q), want (%q, %q)", refused.Result, refused.Reason, ResultRefused, ReasonReconciliationFault)
	}
	tipAfterBad, err := trunk.Head("refs/heads/main")
	if err != nil {
		t.Fatal(err)
	}
	if tipAfterBad != baseSHA {
		t.Fatalf("main moved on refused landing: %s != %s", tipAfterBad, baseSHA)
	}

	// 3. Independent item-ok is allowed to land under OQ-TSM3 Option B.
	landedOK, err := Land(ctx, s, trunk, LandingRequest{
		ItemID:  "item-ok",
		RunID:   "run-land-ok",
		BaseRef: "refs/heads/main",
		BaseSHA: baseSHA,
		HeadSHA: okHead,
		Verdict: Verdict{VerdictID: "v-ok", Result: VerdictPass, BaseSHA: baseSHA, TreeSHA: okTree},
		At:      now.Add(2 * time.Second),
	})
	if err != nil {
		t.Fatalf("Land item-ok: %v", err)
	}
	if landedOK.Result != ResultLanded {
		t.Fatalf("item-ok result = (%q, %q), want landed", landedOK.Result, landedOK.Reason)
	}

	// 4. Shared-state contradiction (trunk_proofs invalid state) halts ALL publications globally until cleared.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, q := range []string{
			`CREATE TABLE IF NOT EXISTS trunk_proofs (trunk_sha TEXT PRIMARY KEY, proof_epoch INTEGER NOT NULL DEFAULT 1, state TEXT NOT NULL DEFAULT 'unproved', updated_at INTEGER NOT NULL DEFAULT 0)`,
			`INSERT INTO trunk_proofs (trunk_sha, proof_epoch, state, updated_at) VALUES ('deadbeef', 0, 'corrupt', 1)`,
		} {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	tipBeforeGlobal, err := trunk.Head("refs/heads/main")
	if err != nil {
		t.Fatal(err)
	}
	globalRefused, err := Land(ctx, s, trunk, LandingRequest{
		ItemID:  "item-ok-2",
		RunID:   "run-land-ok-2",
		BaseRef: "refs/heads/main",
		BaseSHA: baseSHA,
		HeadSHA: badHead,
		Verdict: Verdict{VerdictID: "v-ok-2", Result: VerdictPass, BaseSHA: baseSHA, TreeSHA: badTree},
		At:      now.Add(3 * time.Second),
	})
	if err != nil {
		t.Fatalf("Land under global halt: %v", err)
	}
	if globalRefused.Result != ResultRefused || globalRefused.Reason != ReasonReconciliationFault {
		t.Fatalf("global halt result = (%q, %q), want (%q, %q)", globalRefused.Result, globalRefused.Reason, ResultRefused, ReasonReconciliationFault)
	}
	tipAfterGlobal, err := trunk.Head("refs/heads/main")
	if err != nil {
		t.Fatal(err)
	}
	if tipAfterGlobal != tipBeforeGlobal {
		t.Fatalf("main moved under global halt: %s != %s", tipAfterGlobal, tipBeforeGlobal)
	}

	// 5. Clear the shared-state contradiction and verify item-ok-2 lands cleanly.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM trunk_proofs`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	clearedLand, err := Land(ctx, s, trunk, LandingRequest{
		ItemID:  "item-ok-2",
		RunID:   "run-land-ok-3",
		BaseRef: "refs/heads/main",
		BaseSHA: baseSHA,
		HeadSHA: badHead,
		Verdict: Verdict{VerdictID: "v-ok-3", Result: VerdictPass, BaseSHA: baseSHA, TreeSHA: badTree},
		At:      now.Add(4 * time.Second),
	})
	if err != nil {
		t.Fatalf("Land after clearing global halt: %v", err)
	}
	if clearedLand.Result != ResultLanded {
		t.Fatalf("clearedLand result = (%q, %q), want landed", clearedLand.Result, clearedLand.Reason)
	}
}
