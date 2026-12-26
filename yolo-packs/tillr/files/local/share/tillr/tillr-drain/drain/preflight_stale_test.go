package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// staleScreenFixture is a workflow loop fixture whose verify seat is the read-only claim stub.
// Every preflight-* verify run it sees is recorded with its brief, and the verdict it writes is
// read from mode at the moment the run happens: "" passes every criterion, "unmet" fails the first.
type staleScreenFixture struct {
	t          *testing.T
	f          refusalLoopFixture
	l          *Loop
	steps      *obstacleRequestSteps
	mode       string
	verifyRuns []string
	briefs     []string
}

func newStaleScreenFixture(t *testing.T) *staleScreenFixture {
	t.Helper()
	f, l, _ := workflowLoopFixture(t, "")
	l.cfg.Policy.Seats["design"] = "fixture"
	l.cfg.Policy.Seats["verify"] = "fixture"
	s := &staleScreenFixture{t: t, f: f, l: l}
	s.steps = &obstacleRequestSteps{t: t, f: f, report: func(req run.Request) (string, *landingOffer) {
		if strings.HasPrefix(req.RunID, "preflight-") {
			s.verifyRuns = append(s.verifyRuns, req.RunID)
			s.briefs = append(s.briefs, staleBrief(t, req))
			if s.mode != "no-verdict" {
				writeClaimVerdict(t, f, req, runGit(t, f.root, "rev-parse", TrunkRef), s.mode)
			}
			return "RESULT: done\n", nil
		}
		return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
	}}
	l.cfg.Steps = s.steps
	// The seeded items must not dispatch in these cases; only items the test files may.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id IN ('item-a','item-b')`)
		return err
	})
	return s
}

// staleBrief reads the brief a verify run was given.
func staleBrief(t *testing.T, req run.Request) string {
	t.Helper()
	for i := 1; i < len(req.Command); i++ {
		path := ""
		switch {
		case req.Command[i] == "--brief" && i+1 < len(req.Command):
			path = req.Command[i+1]
		case strings.HasPrefix(req.Command[i], "--brief="):
			path = strings.TrimPrefix(req.Command[i], "--brief=")
		}
		if path != "" {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			return string(raw)
		}
	}
	t.Fatalf("verify run %s has no brief in %v", req.RunID, req.Command)
	return ""
}

func (s *staleScreenFixture) commit(file, subject string) string {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(s.f.root, file), []byte(subject+"\n"), 0o644); err != nil {
		s.t.Fatal(err)
	}
	runGit(s.t, s.f.root, "add", file)
	runGit(s.t, s.f.root, "commit", "-qm", subject)
	return runGit(s.t, s.f.root, "rev-parse", "HEAD")
}

func (s *staleScreenFixture) trunkTip() string {
	s.t.Helper()
	return runGit(s.t, s.f.root, "rev-parse", TrunkRef)
}

func (s *staleScreenFixture) file(words string) string {
	s.t.Helper()
	return fileFixtureRequestWith(s.t, s.f, words, "build", item.SingleWorkerWorkflow, requestFence, false)
}

// pass runs the drain pass n times, the way the loop repeats while work is staged.
func (s *staleScreenFixture) pass(n int) {
	s.t.Helper()
	result := &LoopResult{}
	for i := 0; i < n; i++ {
		if _, err := s.l.pass(context.Background(), result); err != nil {
			s.t.Fatal(err)
		}
		drainOwned(s.t, s.l, result)
	}
}

// workerRuns counts the build runs dispatched for id. Preflight verify runs are not counted.
func (s *staleScreenFixture) workerRuns(id string) int {
	n := 0
	for _, runID := range s.steps.runs {
		if strings.HasPrefix(runID, "run-"+id+"-") {
			n++
		}
	}
	return n
}

// staleDecision is the first-dispatch decision the loop would stage for id.
func staleDecision(id string) Decision {
	return Decision{ItemID: id, RunRequest: &run.Request{RunID: "run-" + id + "-a1-n1", ItemID: id, LaneID: "lane-1"}}
}

type staleItemRow struct {
	state, resolvesVia, reason, by string
}

func (s *staleScreenFixture) row(id string) staleItemRow {
	s.t.Helper()
	var row staleItemRow
	r, err := store.OpenRead(context.Background(), s.f.storePath)
	if err != nil {
		s.t.Fatal(err)
	}
	defer r.Close()
	if err := r.ReadTx(context.Background(), func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT state, COALESCE(resolves_via,''), COALESCE(lifecycle_reason,''), COALESCE(lifecycle_by,'') FROM items WHERE item_id = ?`, id).
			Scan(&row.state, &row.resolvesVia, &row.reason, &row.by)
	}); err != nil {
		s.t.Fatal(err)
	}
	return row
}

// staleEvents returns the decoded drain.preflight-stale-checked payloads recorded for id.
func (s *staleScreenFixture) staleEvents(id string) []preflightStaleChecked {
	s.t.Helper()
	r, err := store.OpenRead(context.Background(), s.f.storePath)
	if err != nil {
		s.t.Fatal(err)
	}
	defer r.Close()
	var payloads []string
	if err := r.ReadTx(context.Background(), func(rd *store.Reader) error {
		rows, err := rd.Query(`SELECT payload FROM events WHERE kind = ? AND object_id = ? ORDER BY seq`, PreflightStaleCheckedKind, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err != nil {
				return err
			}
			payloads = append(payloads, p)
		}
		return rows.Err()
	}); err != nil {
		s.t.Fatal(err)
	}
	var out []preflightStaleChecked
	for _, p := range payloads {
		var ev preflightStaleChecked
		if err := json.Unmarshal([]byte(p), &ev); err != nil {
			s.t.Fatalf("payload %s: %v", p, err)
		}
		out = append(out, ev)
	}
	return out
}

func (s *staleScreenFixture) wantResolved(id, head string) {
	s.t.Helper()
	row := s.row(id)
	if row.state != StateResolvedElsewhere {
		s.t.Fatalf("item state = %q, want %q (reason %q)", row.state, StateResolvedElsewhere, row.reason)
	}
	if want := "commit:" + head; row.resolvesVia != want {
		s.t.Fatalf("resolves_via = %q, want %q", row.resolvesVia, want)
	}
	if !strings.HasPrefix(row.by, "run:preflight-") {
		s.t.Fatalf("lifecycle_by = %q, want the preflight verify run", row.by)
	}
	evs := s.staleEvents(id)
	if len(evs) == 0 || evs[len(evs)-1].Outcome != "resolved" || evs[len(evs)-1].HeadSHA != head {
		s.t.Fatalf("stale-check events = %+v, want a final resolved event at %s", evs, head)
	}
}

// TestPreDispatchStaleScreenPreFilingCommitSettles covers the ct0 shape: the matching commit
// lands before the item is filed, and the item's task prose lives in a companion plan.
func TestPreDispatchStaleScreenPreFilingCommitSettles(t *testing.T) {
	s := newStaleScreenFixture(t)
	if err := os.WriteFile(filepath.Join(s.f.root, "plan.md"), []byte("# Plan\n\n### Task ct0: Add planner pass subphase profiling\n\nProfile the planner pass into subphases.\n\n### Task ct1: Other work\n\nUnrelated.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, s.f.root, "add", "plan.md")
	runGit(t, s.f.root, "commit", "-qm", "docs: plan")
	s.commit("profile.txt", "feat(tillr-drain): add planner pass subphase profiling and attribution boundaries (ct0)")
	head := s.trunkTip()

	id := s.file("Add planner pass subphase profiling\n")
	fixtureWrite(t, s.f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET body_ref='plan.md#task-ct0-add-planner-pass-subphase-profiling' WHERE item_id=?`, id)
		return err
	})
	s.pass(3)

	if len(s.verifyRuns) != 1 {
		t.Fatalf("verify runs = %v, want exactly one preflight run", s.verifyRuns)
	}
	if !strings.Contains(s.briefs[0], "Pre-dispatch trunk screening matched") {
		t.Fatalf("brief does not name the pre-dispatch trigger:\n%s", s.briefs[0])
	}
	if !strings.Contains(s.briefs[0], "Profile the planner pass into subphases.") {
		t.Fatalf("brief lacks the body_ref task prose:\n%s", s.briefs[0])
	}
	if n := s.workerRuns(id); n != 0 {
		t.Fatalf("worker runs = %d (%v), want none after a settled match", n, s.steps.runs)
	}
	s.wantResolved(id, head)
}

// TestPreDispatchStaleScreenPostFilingAncestorSettles covers a commit that lands after the item
// is filed, while it waits unstarted in the queue.
func TestPreDispatchStaleScreenPostFilingAncestorSettles(t *testing.T) {
	s := newStaleScreenFixture(t)
	id := s.file("Remove the index cache\n")
	s.commit("fix.txt", "fix: land "+id)
	head := s.trunkTip()
	s.pass(3)

	if len(s.verifyRuns) != 1 || s.workerRuns(id) != 0 {
		t.Fatalf("verify runs = %v, worker runs = %d; want one verify and no build", s.verifyRuns, s.workerRuns(id))
	}
	s.wantResolved(id, head)
}

// TestPreDispatchStaleScreenStrictAncestorCreditsTip pins the attribution rule: the matching
// commit is a strict ancestor of the verified tip, so the receipt names the tip, not the lead.
func TestPreDispatchStaleScreenStrictAncestorCreditsTip(t *testing.T) {
	s := newStaleScreenFixture(t)
	id := s.file("Remove the index cache\n")
	match := s.commit("fix.txt", "fix: land "+id)
	s.commit("later.txt", "chore: unrelated trailing change")
	head := s.trunkTip()
	if head == match {
		t.Fatal("setup: the match must be a strict ancestor of the tip")
	}
	s.pass(3)

	s.wantResolved(id, head)
	row := s.row(id)
	if row.resolvesVia == "commit:"+match {
		t.Fatalf("resolves_via credits the screening lead %s, want the verified tip", match)
	}
	if !strings.Contains(row.reason, shortSHA(match)) {
		t.Fatalf("lifecycle_reason %q does not cite the screening lead %s", row.reason, shortSHA(match))
	}
	evs := s.staleEvents(id)
	if got := evs[len(evs)-1].CandidateSHAs; len(got) != 1 || got[0] != match {
		t.Fatalf("candidate_shas = %v, want [%s]", got, match)
	}
}

// TestPreDispatchStaleScreenResolvesViaLeads covers verified and invalid `Resolves via:` pointers.
// A verified lead triggers the check and settles; an invalid lead is ignored, so the item
// dispatches its build with no verify run and no stale-check event.
func TestPreDispatchStaleScreenResolvesViaLeads(t *testing.T) {
	cases := []struct {
		name       string
		setup      func(s *staleScreenFixture) (words string)
		wantVerify bool
	}{
		{
			name: "valid-commit-ancestor-triggers-and-settles",
			setup: func(s *staleScreenFixture) string {
				c := s.commit("notes.txt", "docs: unrelated notes change")
				return "Remove the index cache\nResolves via: commit:" + c + "\n"
			},
			wantVerify: true,
		},
		{
			name: "nonexistent-commit-is-ignored",
			setup: func(s *staleScreenFixture) string {
				return "Remove the index cache\nResolves via: commit:0123456789abcdef0123456789abcdef01234567\n"
			},
		},
		{
			name: "non-ancestor-commit-is-ignored",
			setup: func(s *staleScreenFixture) string {
				runGit(s.t, s.f.root, "checkout", "-qb", "side-branch", "HEAD~1")
				side := s.commit("side.txt", "side: not on trunk")
				runGit(s.t, s.f.root, "checkout", "-q", TrunkRef)
				s.commit("later.txt", "chore: advance trunk")
				return "Remove the index cache\nResolves via: commit:" + side + "\n"
			},
		},
		{
			name: "landed-item-lead-triggers-and-settles",
			setup: func(s *staleScreenFixture) string {
				other := s.file("Landed elsewhere work\n")
				c := s.commit("landed.txt", "docs: landed elsewhere")
				fixtureWrite(s.t, s.f, func(tx *store.Tx) error {
					if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id=?`, other); err != nil {
						return err
					}
					_, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES(?,?,'run-other','v','landed','b','h',?,?,1)`, "land-"+other, other, c, c)
					return err
				})
				return "Remove the index cache\nResolves via: item:" + other + "\n"
			},
			wantVerify: true,
		},
		{
			name: "reverted-landed-item-lead-is-ignored",
			setup: func(s *staleScreenFixture) string {
				other := s.file("Reverted elsewhere work\n")
				c := s.commit("reverted.txt", "docs: landed then reverted")
				fixtureWrite(s.t, s.f, func(tx *store.Tx) error {
					if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id=?`, other); err != nil {
						return err
					}
					if _, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES(?,?,'run-other','v','landed','b','h',?,?,1)`, "land-"+other, other, c, c); err != nil {
						return err
					}
					// A drain.revert for this landing removes it from CurrentLanding.
					_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES (2,'drain.revert','landing',?,?)`,
						c, `{"result":"reverted","landing":"`+c+`","item_id":"`+other+`","run_id":"run-other"}`)
					return err
				})
				return "Remove the index cache\nResolves via: item:" + other + "\n"
			},
		},
		{
			name: "queued-item-lead-is-ignored",
			setup: func(s *staleScreenFixture) string {
				other := s.file("Queued elsewhere work\n")
				return "Remove the index cache\nResolves via: item:" + other + "\n"
			},
		},
		{
			name: "missing-item-lead-is-ignored",
			setup: func(s *staleScreenFixture) string {
				return "Remove the index cache\nResolves via: item:item-missing\n"
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newStaleScreenFixture(t)
			words := tc.setup(s)
			id := s.file(words)
			s.pass(3)
			if got := len(s.verifyRuns) == 1; got != tc.wantVerify {
				t.Fatalf("verify runs = %v, want a verify run = %v", s.verifyRuns, tc.wantVerify)
			}
			if tc.wantVerify {
				s.wantResolved(id, s.trunkTip())
				return
			}
			if s.workerRuns(id) == 0 {
				t.Fatalf("worker runs = %v, want the build dispatched directly", s.steps.runs)
			}
			if evs := s.staleEvents(id); len(evs) != 0 {
				t.Fatalf("stale-check events = %+v, want none for an ignored lead", evs)
			}
		})
	}
}

// TestPreDispatchStaleScreenUnmetSuppressesThenReverifiesAdvancedHead drives the loop's repeated
// screening directly, so the item keeps zero dispatched runs between passes. It covers an unmet
// check at H1, a repeat at H1 that launches nothing, and a changed head H2 that re-verifies and
// closes, with the candidate set unchanged.
func TestPreDispatchStaleScreenUnmetSuppressesThenReverifiesAdvancedHead(t *testing.T) {
	s := newStaleScreenFixture(t)
	ctx := context.Background()
	id := s.file("Remove the index cache\n")
	s.commit("fix.txt", "fix: land "+id)
	h1 := s.trunkTip()
	d := staleDecision(id)
	var rep bytes.Buffer
	s.l.cfg.Report = &rep

	s.mode = "unmet"
	if proceed, err := s.l.preflightTrunkBeforeDispatch(ctx, d, h1); err != nil || !proceed {
		t.Fatalf("unmet pass: proceed=%v err=%v, want the build to dispatch", proceed, err)
	}
	if len(s.verifyRuns) != 1 {
		t.Fatalf("verify runs after first pass = %v, want 1", s.verifyRuns)
	}
	evs := s.staleEvents(id)
	if len(evs) != 1 || evs[0].Outcome != "unmet" || evs[0].HeadSHA != h1 || len(evs[0].UnmetCriteria) == 0 {
		t.Fatalf("stale-check events = %+v, want one unmet event at %s with unmet criteria", evs, h1)
	}

	if proceed, err := s.l.preflightTrunkBeforeDispatch(ctx, d, h1); err != nil || !proceed {
		t.Fatalf("repeat at same head: proceed=%v err=%v", proceed, err)
	}
	if len(s.verifyRuns) != 1 {
		t.Fatalf("same-head repeat launched verify runs: %v", s.verifyRuns)
	}

	// Trunk advances to a non-matching commit that now satisfies the missing criterion.
	s.commit("later.txt", "chore: unrelated trailing change")
	h2 := s.trunkTip()
	s.mode = ""
	proceed, err := s.l.preflightTrunkBeforeDispatch(ctx, d, h2)
	if err != nil {
		t.Fatal(err)
	}
	if proceed {
		t.Fatalf("changed head with a passing check: the build dispatched, want the item settled\nreport:\n%s", rep.String())
	}
	if len(s.verifyRuns) != 2 {
		t.Fatalf("verify runs = %v, want a re-verify at the advanced head", s.verifyRuns)
	}
	s.wantResolved(id, h2)
}

// TestPreDispatchStaleScreenOrdinaryItemDispatchesWithoutLLM confirms the common case: no lead
// matches, so no verify run and no stale-check event, and the build dispatches directly.
func TestPreDispatchStaleScreenOrdinaryItemDispatchesWithoutLLM(t *testing.T) {
	s := newStaleScreenFixture(t)
	id := s.file("Remove the index cache\n")
	s.commit("unrelated.txt", "docs: rename the flag in the readme")
	s.pass(3)
	if len(s.verifyRuns) != 0 {
		t.Fatalf("verify runs = %v, want none for an ordinary item", s.verifyRuns)
	}
	if evs := s.staleEvents(id); len(evs) != 0 {
		t.Fatalf("stale-check events = %+v, want none", evs)
	}
	if s.workerRuns(id) == 0 {
		t.Fatal("no build dispatched for an ordinary item")
	}
}

// TestPreDispatchStaleScreenSkipsIneligibleAndUnavailable covers the guards that keep the screen
// from running or from failing dispatch: an item with a prior worker run, an item with no
// criteria, and a missing verify seat. Each proceeds without a verify run or stale-check event.
func TestPreDispatchStaleScreenSkipsIneligibleAndUnavailable(t *testing.T) {
	cases := []struct {
		name  string
		setup func(s *staleScreenFixture, id string)
	}{
		{
			name: "prior-run-skips",
			setup: func(s *staleScreenFixture, id string) {
				fixtureWrite(s.t, s.f, func(tx *store.Tx) error {
					return applyTerminal(tx, run.Record{RunID: "run-" + id + "-prior", ItemID: id, LaneID: "lane-1", Backend: "fixture", State: run.StateExited, ExitCode: countPtr(1), StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:00Z", ArtifactRefs: []run.ArtifactRef{}})
				})
			},
		},
		{
			name: "no-criteria-skips",
			setup: func(s *staleScreenFixture, id string) {
				fixtureWrite(s.t, s.f, func(tx *store.Tx) error {
					_, err := tx.Exec(`DELETE FROM item_criteria WHERE item_id=?`, id)
					return err
				})
			},
		},
		{
			name: "missing-verify-seat-fails-open",
			setup: func(s *staleScreenFixture, id string) {
				delete(s.l.cfg.Policy.Seats, "verify")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newStaleScreenFixture(t)
			id := s.file("Remove the index cache\n")
			s.commit("fix.txt", "fix: land "+id)
			tc.setup(s, id)
			proceed, err := s.l.preflightTrunkBeforeDispatch(context.Background(), staleDecision(id), s.trunkTip())
			if err != nil || !proceed {
				t.Fatalf("proceed=%v err=%v, want dispatch to proceed", proceed, err)
			}
			if len(s.verifyRuns) != 0 {
				t.Fatalf("verify runs = %v, want none", s.verifyRuns)
			}
			if evs := s.staleEvents(id); len(evs) != 0 {
				t.Fatalf("stale-check events = %+v, want none", evs)
			}
		})
	}
}

// TestPreDispatchStaleScreenIgnoresSelfItemLead: an item that names itself in Resolves via: is not
// its own closer, so the screen finds no lead and launches no verify run.
func TestPreDispatchStaleScreenIgnoresSelfItemLead(t *testing.T) {
	s := newStaleScreenFixture(t)
	id := s.file("Remove the index cache\n")
	// The subject must not name the item, or explicit-id would match it without the self lead.
	s.commit("notes.txt", "docs: unrelated notes change")
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE request_words SET words = words || ? WHERE item_id = ?`, "Resolves via: item:"+id+"\n", id)
		return err
	})
	s.pass(3)
	if len(s.verifyRuns) != 0 {
		t.Fatalf("verify runs = %v, want none for a self lead", s.verifyRuns)
	}
	if s.workerRuns(id) == 0 {
		t.Fatalf("worker runs = %v, want the build dispatched directly", s.steps.runs)
	}
	if evs := s.staleEvents(id); len(evs) != 0 {
		t.Fatalf("stale-check events = %+v, want none", evs)
	}
}

// TestPreDispatchStaleScreenNoVerdictFailsOpen: a verify run that finishes without writing a
// verdict settles nothing, records no stale-check event, and lets the build dispatch.
func TestPreDispatchStaleScreenNoVerdictFailsOpen(t *testing.T) {
	s := newStaleScreenFixture(t)
	id := s.file("Remove the index cache\n")
	s.commit("fix.txt", "fix: land "+id)
	s.mode = "no-verdict"
	proceed, err := s.l.preflightTrunkBeforeDispatch(context.Background(), staleDecision(id), s.trunkTip())
	if err != nil || !proceed {
		t.Fatalf("no-verdict pass: proceed=%v err=%v, want the build to dispatch", proceed, err)
	}
	if len(s.verifyRuns) != 1 {
		t.Fatalf("verify runs = %v, want the one closing check to have run", s.verifyRuns)
	}
	if evs := s.staleEvents(id); len(evs) != 0 {
		t.Fatalf("stale-check events = %+v, want none without a verdict", evs)
	}
}

// TestPreDispatchStaleScreenPropagatesCancellationAndRestart pins the error contract: a cancelled
// context and a pending restart come back as errors so the loop pauses, and are not read as an
// unavailable verifier.
func TestPreDispatchStaleScreenPropagatesCancellationAndRestart(t *testing.T) {
	s := newStaleScreenFixture(t)
	id := s.file("Remove the index cache\n")
	s.commit("fix.txt", "fix: land "+id)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	proceed, err := s.l.preflightStaleCommits(ctx, staleDecision(id), "", "")
	if proceed || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled screen: proceed=%v err=%v, want false and context.Canceled", proceed, err)
	}

	// A replaced loop with a restart armed must surface errRestartPending through the whole screen.
	binPath := filepath.Join(t.TempDir(), "tillr-drain.bin")
	if err := os.WriteFile(binPath, []byte("build-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.l.cfg.Restart = fixtureRestartConfig(t, binPath, nil, nil)
	s.l.restartReplaced.Store(true)
	proceed, err = s.l.preflightTrunkBeforeDispatch(context.Background(), staleDecision(id), s.trunkTip())
	if proceed || !errors.Is(err, errRestartPending) {
		t.Fatalf("restart pending screen: proceed=%v err=%v, want false and errRestartPending", proceed, err)
	}
	if len(s.verifyRuns) != 0 {
		t.Fatalf("verify runs = %v, want none while a restart is pending", s.verifyRuns)
	}

	if err := pausedError(context.Background(), errRestartPending); !errors.Is(err, errRestartPending) {
		t.Fatalf("restart pending err = %v, want it propagated", err)
	}
	if err := pausedError(context.Background(), errors.New("verifier unavailable")); err != nil {
		t.Fatalf("ordinary failure err = %v, want it to fail open", err)
	}
}

// TestPreDispatchStaleScreenRestartPendingPausesStaging drives the staging path, not the preflight
// alone: a restart that arrives while a matched first dispatch is being screened must surface
// errRestartPending from stageDispatches and must not record a stage-failed item fault.
func TestPreDispatchStaleScreenRestartPendingPausesStaging(t *testing.T) {
	s := newStaleScreenFixture(t)
	id := s.file("Remove the index cache\n")
	head := s.commit("fix.txt", "fix: land "+id)

	p := decisionFor(t, s.l, id)
	ok, work, err := s.l.applyPlan(context.Background(), p, head, s.l.cfg.Now().UTC())
	if err != nil || !ok || work == nil {
		t.Fatalf("applyPlan: ok=%v work=%v err=%v", ok, work, err)
	}

	binPath := filepath.Join(t.TempDir(), "tillr-drain.bin")
	if err := os.WriteFile(binPath, []byte("build-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.l.cfg.Restart = fixtureRestartConfig(t, binPath, nil, nil)
	s.l.restartReplaced.Store(true)

	staged, err := s.l.stageDispatches(context.Background(), []Decision{work.Decision}, s.trunkTip(), &LoopResult{})
	if len(staged) != 0 || !errors.Is(err, errRestartPending) {
		t.Fatalf("stageDispatches with restart pending: staged=%d err=%v, want none and errRestartPending", len(staged), err)
	}
	if len(s.verifyRuns) != 0 {
		t.Fatalf("verify runs = %v, want none while a restart is pending", s.verifyRuns)
	}
	if n := s.faultCount(id); n != 0 {
		t.Fatalf("drain.item-fault events for %s = %d, want none for a restart pause", id, n)
	}
}

// faultCount counts the drain.item-fault events recorded for id.
func (s *staleScreenFixture) faultCount(id string) int {
	s.t.Helper()
	r, err := store.OpenRead(context.Background(), s.f.storePath)
	if err != nil {
		s.t.Fatal(err)
	}
	defer r.Close()
	var n int
	if err := r.ReadTx(context.Background(), func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'drain.item-fault' AND object_id = ?`, id).Scan(&n)
	}); err != nil {
		s.t.Fatal(err)
	}
	return n
}

// refuseFirstBuildStager refuses the first build staging once, as a lane that holds an unlanded
// change does, and delegates every other stage to the real lane stager.
type refuseFirstBuildStager struct {
	inner   Stager
	refused bool
}

func (s *refuseFirstBuildStager) Stage(ctx context.Context, spec StageSpec) error {
	if !s.refused && strings.HasPrefix(spec.RunID, "run-") {
		s.refused = true
		return unlandedLaneRefusal(spec.LaneID, "0000000000000000000000000000000000000001", spec.BaseSHA)
	}
	return s.inner.Stage(ctx, spec)
}

// TestPreDispatchStaleScreenRefusedStagingStillDispatchesBuild covers a matched item whose check
// leaves no settlement (unmet, or no verdict) and whose first staging is then refused. The preflight
// verify run is not an attempt, so the planner offers the item again and the build dispatches.
func TestPreDispatchStaleScreenRefusedStagingStillDispatchesBuild(t *testing.T) {
	for _, mode := range []string{"unmet", "no-verdict"} {
		t.Run(mode, func(t *testing.T) {
			s := newStaleScreenFixture(t)
			s.l.cfg.Lanes = []string{"lane-1", "lane-2"}
			s.l.cfg.Stage = &refuseFirstBuildStager{inner: s.l.cfg.Stage}
			id := s.file("Remove the index cache\n")
			s.commit("fix.txt", "fix: land "+id)
			s.mode = mode

			s.pass(3)

			if len(s.verifyRuns) == 0 {
				t.Fatalf("no preflight verify run was launched for a matched item")
			}
			if n := s.workerRuns(id); n == 0 {
				t.Fatalf("worker runs = 0 after refused staging (verify runs %v); the build never dispatched", s.verifyRuns)
			}
		})
	}
}
