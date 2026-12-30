package drain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/postgatereview"
	"github.com/mschulkind-oss/tillr-drain/internal/reviewcheck"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/reviewrules"
	"github.com/mschulkind-oss/tillr/store"
)

// The routing fixture's two policies: one a designer repairs, one the worker repairs.
func postGateBooks() []reviewrules.Rulebook {
	return []reviewrules.Rulebook{
		{ID: "doc-style", Include: []string{"docs/**/*.md"}, RepairActor: "designer",
			Rules: []reviewrules.Rule{{ID: "title", Text: "Every document opens with a title line."}}},
		{ID: "notes-style", Include: []string{"notes/**"},
			Rules: []reviewrules.Rule{{ID: "no-todo", Text: "Do not leave TODO lines."}}},
	}
}

const (
	pgCompliancePass = `{"outcome":"pass","findings":[]}`
	pgNotesObjection = `{"outcome":"objection","findings":[{"policy":"notes-style","heading":"no-todo","rule_quote":"Do not leave TODO lines.","file":"notes/a.txt","place":"line 1","line_quote":"TODO fix","why":"a TODO line is left"}]}`
	pgDocObjection   = `{"outcome":"objection","findings":[{"policy":"doc-style","heading":"title","rule_quote":"opens with a title line","file":"docs/guide.md","place":"line 1","line_quote":"no title here","why":"the document has no title"}]}`
	pgAuditPass      = `{"outcome":"pass","findings":[]}`
	liveDesignDoc    = "---\nstage: DESIGN\n---\n# A design\n"
)

func pgLandingPass(paths ...string) string {
	return pgLanding("pass", "", paths...)
}

func pgLanding(outcome, finding string, paths ...string) string {
	var read []string
	for _, p := range paths {
		read = append(read, `{"path":"`+p+`","read":true}`)
	}
	findings := "[]"
	if finding != "" {
		findings = "[" + finding + "]"
	}
	return `{"outcome":"` + outcome + `","criteria":[{"id":"c1","status":"met"}],"findings":` + findings + `,"paths":[` + strings.Join(read, ",") + `]}`
}

func pgWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, path, body)
}

type pgFixture struct {
	f        refusalLoopFixture
	l        *Loop
	worktree string
	base     string
}

func newPGFixture(t *testing.T, ids ...string) *pgFixture {
	t.Helper()
	f := newRefusalLoopFixture(t, ids...)
	// The fixture store defaults to git-lean, which omits the post-gate loop; the readers under
	// test run only under a charter that carries it.
	installWorkflowDefinition(t, f)
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	l.cfg.reviewBooks, l.cfg.reviewBooksLoaded = postGateBooks(), true
	wt := filepath.Join(f.laneRoot, "lane-1", WorktreeDir)
	return &pgFixture{f: f, l: l, worktree: wt, base: runGit(t, wt, "rev-parse", "HEAD")}
}

// commit writes files in the lane worktree and commits them, answering the new head.
func (p *pgFixture) commit(t *testing.T, msg string, files map[string]string) string {
	t.Helper()
	for name, body := range files {
		pgWrite(t, filepath.Join(p.worktree, filepath.FromSlash(name)), body)
		runGit(t, p.worktree, "add", "--", name)
	}
	runGit(t, p.worktree, "commit", "-qm", msg)
	return runGit(t, p.worktree, "rev-parse", "HEAD")
}

func (p *pgFixture) candidate(itemID, runID, base, head string) Candidate {
	return Candidate{ItemID: itemID, LaneID: "lane-1", RunID: runID, Worktree: p.worktree, BaseSHA: base, HeadSHA: head}
}

// routes reads the loop's recorded routing decisions for one item, oldest first.
func (p *pgFixture) routes(t *testing.T, itemID string) []postGateRoute {
	t.Helper()
	var out []postGateRoute
	fixtureRead(t, p.f, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE kind=? AND object_id=? ORDER BY seq`, postGateRouteKind, itemID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var route postGateRoute
			if err := json.Unmarshal(raw, &route); err != nil {
				return err
			}
			out = append(out, route)
		}
		return rows.Err()
	})
	return out
}

func (p *pgFixture) eventKinds(t *testing.T, itemID string) []string {
	t.Helper()
	var out []string
	fixtureRead(t, p.f, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT kind FROM events WHERE object_type='item' AND object_id=? AND kind LIKE 'review.%' ORDER BY seq`, itemID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				return err
			}
			out = append(out, k)
		}
		return rows.Err()
	})
	return out
}

func (p *pgFixture) refusal(t *testing.T, itemID, step string) string {
	t.Helper()
	var detail string
	fixtureRead(t, p.f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COALESCE(json_extract(payload,'$.detail'),'') FROM events WHERE kind=? AND json_extract(payload,'$.item_id')=? AND json_extract(payload,'$.step')=? ORDER BY seq DESC LIMIT 1`, RefusalKind, itemID, step).Scan(&detail)
	})
	return detail
}

func (p *pgFixture) requireClean(t *testing.T, head string) {
	t.Helper()
	if got := runGit(t, p.worktree, "rev-parse", "HEAD"); got != head {
		t.Fatalf("worktree HEAD = %s, want the gated head %s", got, head)
	}
	if st := runGit(t, p.worktree, "status", "--porcelain", "--untracked-files=all"); st != "" {
		t.Fatalf("worktree left dirty:\n%s", st)
	}
}

// launcher answers each session from a table keyed by reader name and attempt
// ("name" or "name#2"); a missing entry is a test failure.
type launcher struct {
	t        *testing.T
	mu       sync.Mutex
	verdicts map[string]string
	before   func(s postgatereview.Session)
	sessions []postgatereview.Session
}

func (ln *launcher) run(_ context.Context, _ Candidate, s postgatereview.Session) ([]byte, error) {
	ln.mu.Lock()
	ln.sessions = append(ln.sessions, s)
	ln.mu.Unlock()
	if ln.before != nil {
		ln.before(s)
	}
	key := s.Reader
	if s.Attempt > 1 {
		key += "#2"
	}
	if v, ok := ln.verdicts[key]; ok {
		return []byte(v), nil
	}
	if v, ok := ln.verdicts[s.Reader]; ok {
		return []byte(v), nil
	}
	ln.t.Errorf("unexpected reader session %s attempt %d", s.Reader, s.Attempt)
	return nil, os.ErrNotExist
}

func (ln *launcher) readers() []string {
	ln.mu.Lock()
	defer ln.mu.Unlock()
	var out []string
	for _, s := range ln.sessions {
		if !slices.Contains(out, s.Reader) {
			out = append(out, s.Reader)
		}
	}
	slices.Sort(out)
	return out
}

type postGateQuotaSteps struct {
	*recordingSteps
	t     *testing.T
	dir   string
	reset time.Time
	mu    sync.Mutex
	seq   int
}

func (s *postGateQuotaSteps) Run(_ context.Context, req run.Request) (run.Record, string, error) {
	s.mu.Lock()
	s.seq++
	seq := s.seq
	s.mu.Unlock()
	report := filepath.Join(s.dir, fmt.Sprintf("quota-%d.md", seq))
	pgWrite(s.t, report, fmt.Sprintf("# run report\nrate limit kind: seven_day\nfraction: 1\nstatus: rejected\nreset: %d\n---\nquota exhausted\n", s.reset.Unix()))
	// Claude's stream-json error can be terminal while the process still exits 0.
	exit := 0
	return run.Record{
		RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend,
		State: run.StateExited, ExitCode: &exit, ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: report}},
	}, report, nil
}

func TestPostGateReviewQuotaRefusalIsBackendWindow(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ name, kind string }{{"5-hour", "five_hour"}, {"7-day", "seven_day"}} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPGFixture(t, "item-a")
			head := p.commit(t, "add notes", map[string]string{"notes/a.txt": "TODO fix\n"})
			p.l.cfg.PostGateReaders = func(ctx context.Context, _ Candidate, _ postgatereview.Session) ([]byte, error) {
				report := filepath.Join(t.TempDir(), "quota-report.md")
				reset := p.l.cfg.Now().Add(time.Hour).Unix()
				pgWrite(t, report, fmt.Sprintf("# run report\nrate limit kind: %s\nfraction: 1\nstatus: rejected\nreset: %d\n---\n", tc.kind, reset))
				rec := run.Record{RunID: "review-run", ItemID: "item-a", LaneID: "lane-1", Backend: "claude-build", State: run.StateExited, ExitCode: code(1), ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: report}}}
				if err := p.l.recordBackendWindow(ctx, rec); err != nil {
					return nil, err
				}
				return nil, &postGateQuotaError{backend: rec.Backend, runID: rec.RunID}
			}
			result := &LoopResult{}
			advance, err := p.l.postGateReview(ctx, p.candidate("item-a", "run-item-a-1", p.base, head), result)
			if !errors.Is(err, errPostGateBackendHeld) || advance {
				t.Fatalf("postGateReview = %v, %v; want the post-gate backend hold", advance, err)
			}
			p.requireClean(t, head)
			if len(result.RefusedSteps) != 0 {
				t.Fatalf("refusal counts = %v, want none: a quota hold is not a refused candidate", result.RefusedSteps)
			}
			if routes := p.routes(t, "item-a"); len(routes) != 0 {
				t.Fatalf("quota refusal recorded verdict route: %+v", routes)
			}
			if events := p.eventKinds(t, "item-a"); slices.Contains(events, postgatereview.EventRetry) || slices.Contains(events, postgatereview.EventUnreadable) {
				t.Fatalf("quota refusal charged a review retry: %v", events)
			}
			p.l.scale.mu.Lock()
			defer p.l.scale.mu.Unlock()
			if len(p.l.scale.extraRuns) != 0 {
				t.Fatalf("review capacity not released: %+v", p.l.scale.extraRuns)
			}
		})
	}
}

func TestPostGateReviewQuotaCandidatePreservationAndResume(t *testing.T) {
	ctx := context.Background()
	p := newPGFixture(t, "item-a", "item-b")
	p.l.cfg.Policy.Seats = map[string]string{
		reviewcheck.ReaderCompliance: "fixture",
		reviewcheck.ReaderReview:     "fixture",
	}
	steps := &postGateQuotaSteps{
		recordingSteps: &recordingSteps{},
		t:              t,
		dir:            t.TempDir(),
		reset:          p.l.cfg.Now().Add(time.Hour),
	}
	p.l.cfg.Steps = steps
	p.l.cfg.PostGateReaders = nil

	headA := p.commit(t, "add item-a notes", map[string]string{"notes/a.txt": "clean a\n"})
	candidateA := p.candidate("item-a", "run-item-a-writer", p.base, headA)
	if advance, err := p.l.postGateReview(ctx, candidateA, &LoopResult{}); advance || !errors.Is(err, errPostGateBackendHeld) {
		t.Fatalf("item-a postGateReview = (%v, %v), want retained backend hold", advance, err)
	}
	p.requireClean(t, headA)
	if held, keep := retainLane(errPostGateBackendHeld); !held || keep {
		t.Fatalf("quota hold retention = (%v, %v), want held/releasable", held, keep)
	}

	// A later reset (and a different owner run) is already present before item-b's
	// refusal. The mutable backend row must not hide item-b's refusal request.
	fixtureWrite(t, p.f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE backend_windows SET reset_at=?, run_id='pre-existing-later-run', window_gen=window_gen+1 WHERE backend='fixture'`,
			p.l.cfg.Now().Add(2*time.Hour).UnixMilli())
		return err
	})
	headB := p.commit(t, "add item-b notes", map[string]string{"notes/b.txt": "clean b\n"})
	candidateB := p.candidate("item-b", "run-item-b-writer", headA, headB)
	if advance, err := p.l.postGateReview(ctx, candidateB, &LoopResult{}); advance || !errors.Is(err, errPostGateBackendHeld) {
		t.Fatalf("item-b postGateReview = (%v, %v), want retained backend hold", advance, err)
	}
	p.requireClean(t, headB)

	// Materialize the real reader runs so the circuit breaker sees the same terminal
	// records that the post-gate runner produced, including every request for both items.
	fixtureWrite(t, p.f, func(tx *store.Tx) error {
		rows, err := tx.Query(`SELECT object_id,json_extract(payload,'$.item_id') FROM events
			WHERE kind=? AND json_extract(payload,'$.writer_run_id') IN (?,?)`,
			judgeRequestKind, candidateA.RunID, candidateB.RunID)
		if err != nil {
			return err
		}
		var readers [][2]string
		for rows.Next() {
			var runID, itemID string
			if err := rows.Scan(&runID, &itemID); err != nil {
				rows.Close()
				return err
			}
			readers = append(readers, [2]string{runID, itemID})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		at := p.l.cfg.Now().UnixMilli()
		for _, reader := range readers {
			if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,exit_code,started_at,finished_at,artifact_refs,event_seq)
				VALUES(?,?,'lane-1','fixture',?,1,?,?,'[]',0)`, reader[0], reader[1], run.StateExited, at, at); err != nil {
				return err
			}
		}
		return nil
	})

	assertResume := func(label string, shut map[string]bool, held bool) {
		t.Helper()
		for _, c := range []Candidate{candidateA, candidateB} {
			work := &pendingWork{Decision: Decision{ItemID: c.ItemID}, Candidate: &c}
			fixtureRead(t, p.f, func(r *store.Reader) error {
				reason, backend, got, err := candidateReviewBackendHold(r, work, "agent", p.l.cfg.Policy, shut)
				if err != nil {
					return err
				}
				if got != held || (held && (reason != ReasonBackendWindow || backend != "fixture")) {
					t.Errorf("%s %s hold = (%q,%q,%v), want held=%v", label, c.ItemID, reason, backend, got, held)
				}
				return nil
			})
		}
	}
	fixtureRead(t, p.f, func(r *store.Reader) error {
		shut, err := readShutBackends(r, p.l.cfg.Now())
		if err != nil {
			return err
		}
		assertResume("closed", shut, true)
		states, err := runhistory.ReadCircuitBreakerStatesForItems(r, []string{"item-a", "item-b"})
		if err != nil {
			return err
		}
		for _, itemID := range []string{"item-a", "item-b"} {
			if state := states[itemID]; state.Tripped || state.FailedAttempts != 0 {
				t.Errorf("%s circuit breaker = %+v, want quota refusals acquitted", itemID, state)
			}
		}
		return nil
	})

	fixtureWrite(t, p.f, func(tx *store.Tx) error {
		return reopenBackendWindow(tx, "fixture", 2, p.l.cfg.Now())
	})
	fixtureRead(t, p.f, func(r *store.Reader) error {
		shut, err := readShutBackends(r, p.l.cfg.Now())
		if err != nil {
			return err
		}
		assertResume("reopened", shut, false)
		return nil
	})

	fixtureWrite(t, p.f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE backend_windows SET closure_state='closed' WHERE backend='fixture'`)
		return err
	})
	p.l.cfg.Policy.Backends["alternate"] = Backend{Adapter: "alternate"}
	p.l.cfg.Policy.Seats[reviewcheck.ReaderCompliance] = "alternate"
	p.l.cfg.Policy.Seats[reviewcheck.ReaderReview] = "alternate"
	fixtureRead(t, p.f, func(r *store.Reader) error {
		shut, err := readShutBackends(r, p.l.cfg.Now())
		if err != nil {
			return err
		}
		assertResume("failed over", shut, false)
		return nil
	})
}

func TestPostGateReviewRouting(t *testing.T) {
	ctx := context.Background()
	for _, kind := range postGateEventKinds {
		if _, err := event.Lookup(kind); err != nil {
			t.Fatalf("post-gate review event kind is not registered: %v", err)
		}
	}

	t.Run("final_merge triggers compliance and landing concurrently and a clean verdict advances", func(t *testing.T) {
		p := newPGFixture(t, "item-a")
		head := p.commit(t, "add notes", map[string]string{"notes/a.txt": "TODO fix\n"})
		var started sync.WaitGroup
		started.Add(2)
		release := make(chan struct{})
		go func() { started.Wait(); close(release) }()
		ln := &launcher{t: t, verdicts: map[string]string{"compliance": pgCompliancePass, "landing": pgLandingPass("notes/a.txt")}}
		ln.before = func(s postgatereview.Session) {
			if !s.ReadOnly || s.HeadSHA != head {
				t.Errorf("reader %s must be a read-only session on the gated head: %+v", s.Reader, s)
			}
			started.Done()
			select {
			case <-release:
			case <-time.After(hangGuard):
				t.Errorf("reader %s waited alone: the readers did not run concurrently", s.Reader)
			}
		}
		p.l.cfg.PostGateReaders = ln.run
		advance, err := p.l.postGateReview(ctx, p.candidate("item-a", "run-item-a-1", p.base, head), &LoopResult{})
		if err != nil || !advance {
			t.Fatalf("postGateReview = %v, %v; want a clean advance", advance, err)
		}
		if got := ln.readers(); !slices.Equal(got, []string{"compliance", "landing"}) {
			t.Fatalf("readers = %v, want compliance and landing", got)
		}
		routes := p.routes(t, "item-a")
		if len(routes) != 1 || routes[0].Action != postgatereview.ActionAdvance || routes[0].Stage != reviewrules.StageFinalMerge {
			t.Fatalf("routes = %+v, want one final_merge advance", routes)
		}
		// A replayed pass on the same head does not read twice.
		ln.verdicts = nil
		if advance, err := p.l.postGateReview(ctx, p.candidate("item-a", "run-item-a-1", p.base, head), &LoopResult{}); err != nil || !advance {
			t.Fatalf("replayed postGateReview = %v, %v", advance, err)
		}
	})

	t.Run("after an objection only changed reader inputs rerun", func(t *testing.T) {
		for _, tc := range []struct {
			name           string
			secondFiles    map[string]string
			wantCompliance bool
		}{
			{"unrelated repair keeps the passing compliance reader", map[string]string{"tools/x.go": "package x\n"}, false},
			{"changed compliance input invalidates the passing reader", map[string]string{"notes/a.txt": "done\n"}, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				p := newPGFixture(t, "item-a")
				head := p.commit(t, "add note and code", map[string]string{
					"notes/a.txt": "TODO fix\n",
					"tools/x.go":  "package broken\n",
				})
				bug := `{"category":"bug","path":"tools/x.go","line":1,"what":"broken package","why":"needs repair"}`
				ln := &launcher{t: t, verdicts: map[string]string{
					"compliance": pgCompliancePass,
					"landing":    pgLanding("objection", bug, "notes/a.txt", "tools/x.go"),
				}}
				p.l.cfg.PostGateReaders = ln.run
				if advance, err := p.l.postGateReview(ctx, p.candidate("item-a", "run-item-a-1", p.base, head), &LoopResult{}); err != nil || advance {
					t.Fatalf("first postGateReview = %v, %v; want a return", advance, err)
				}

				head2 := p.commit(t, "repair the landing objection", tc.secondFiles)
				ln.mu.Lock()
				ln.verdicts = map[string]string{
					"compliance": pgCompliancePass,
					"landing":    pgLandingPass("notes/a.txt", "tools/x.go"),
				}
				ln.mu.Unlock()
				if advance, err := p.l.postGateReview(ctx, p.candidate("item-a", "run-item-a-2", p.base, head2), &LoopResult{}); err != nil || !advance {
					t.Fatalf("second postGateReview = %v, %v; want advance", advance, err)
				}
				routes := p.routes(t, "item-a")
				if len(routes) != 2 || routes[1].Action != postgatereview.ActionAdvance {
					t.Fatalf("routes = %+v, want the repaired head to advance", routes)
				}
				var complianceRuns, landingRuns int
				ln.mu.Lock()
				for _, s := range ln.sessions {
					switch s.Reader {
					case "compliance":
						complianceRuns++
					case "landing":
						landingRuns++
					}
				}
				ln.mu.Unlock()
				wantRuns := 1
				if tc.wantCompliance {
					wantRuns = 2
				}
				if complianceRuns != wantRuns {
					t.Fatalf("compliance runs = %d, want %d; routes=%+v", complianceRuns, wantRuns, routes)
				}
				if landingRuns != 2 {
					t.Fatalf("landing runs = %d, want 2 because the candidate diff changed; routes=%+v", landingRuns, routes)
				}
				var wantReused []string
				if !tc.wantCompliance {
					wantReused = []string{"compliance"}
				}
				if !slices.Equal(routes[1].Reused, wantReused) {
					t.Fatalf("reused readers = %v, want %v", routes[1].Reused, wantReused)
				}
			})
		}
	})

	t.Run("a rebase invalidates passing readers even when the candidate diff is identical", func(t *testing.T) {
		p := newPGFixture(t, "item-a")
		head1 := p.commit(t, "add note", map[string]string{"notes/a.txt": "done\n"})
		ln := &launcher{t: t, verdicts: map[string]string{"compliance": pgCompliancePass, "landing": pgLandingPass("notes/a.txt")}}
		p.l.cfg.PostGateReaders = ln.run
		if advance, err := p.l.postGateReview(ctx, p.candidate("item-a", "run-item-a-1", p.base, head1), &LoopResult{}); err != nil || !advance {
			t.Fatalf("first postGateReview = %v, %v; want advance", advance, err)
		}
		firstDiff := runGit(t, p.worktree, "diff", "--binary", p.base, head1)

		runGit(t, p.worktree, "reset", "--hard", p.base)
		base2 := p.commit(t, "move the base", map[string]string{"base-only.txt": "base\n"})
		runGit(t, p.worktree, "cherry-pick", head1)
		head2 := runGit(t, p.worktree, "rev-parse", "HEAD")
		if secondDiff := runGit(t, p.worktree, "diff", "--binary", base2, head2); secondDiff != firstDiff {
			t.Fatalf("fixture diffs differ after rebase:\nfirst: %s\nsecond: %s", firstDiff, secondDiff)
		}
		if advance, err := p.l.postGateReview(ctx, p.candidate("item-a", "run-item-a-2", base2, head2), &LoopResult{}); err != nil || !advance {
			t.Fatalf("rebased postGateReview = %v, %v; want advance", advance, err)
		}
		ln.mu.Lock()
		runs := len(ln.sessions)
		ln.mu.Unlock()
		if runs != 4 {
			t.Fatalf("reader sessions = %d, want both readers rerun after BaseSHA changed", runs)
		}
		if routes := p.routes(t, "item-a"); len(routes) != 2 || len(routes[1].Reused) != 0 {
			t.Fatalf("rebased routes = %+v, want no reused readers", routes)
		}
	})

	t.Run("criteria changes invalidate a previously passing landing reader", func(t *testing.T) {
		p := newPGFixture(t, "item-a")
		head1 := p.commit(t, "add note", map[string]string{"notes/a.txt": "TODO fix\n"})
		ln := &launcher{t: t, verdicts: map[string]string{"compliance": pgNotesObjection, "landing": pgLandingPass("notes/a.txt")}}
		p.l.cfg.PostGateReaders = ln.run
		if advance, err := p.l.postGateReview(ctx, p.candidate("item-a", "run-item-a-1", p.base, head1), &LoopResult{}); err != nil || advance {
			t.Fatalf("first postGateReview = %v, %v; want repair", advance, err)
		}
		fixtureWrite(t, p.f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE item_criteria SET text='revised criterion' WHERE item_id='item-a' AND criterion_id='c1'`)
			return err
		})
		head2 := p.commit(t, "repair note", map[string]string{"notes/a.txt": "done\n"})
		ln.mu.Lock()
		ln.verdicts = map[string]string{"compliance": pgCompliancePass, "landing": pgLandingPass("notes/a.txt")}
		ln.mu.Unlock()
		if advance, err := p.l.postGateReview(ctx, p.candidate("item-a", "run-item-a-2", p.base, head2), &LoopResult{}); err != nil || !advance {
			t.Fatalf("criteria-changed postGateReview = %v, %v; want advance", advance, err)
		}
		var landingRuns int
		ln.mu.Lock()
		for _, s := range ln.sessions {
			if s.Reader == "landing" {
				landingRuns++
			}
		}
		ln.mu.Unlock()
		if landingRuns != 2 {
			t.Fatalf("landing runs = %d, want 2 after criteria changed", landingRuns)
		}
	})

	t.Run("an objection supersedes a prior pass so reverting to its key reruns", func(t *testing.T) {
		p := newPGFixture(t, "item-a")
		first := p.candidate("item-a", "run-item-a-1", p.base, "head-1")
		if err := p.l.recordPostGate(ctx, first, postGateRoute{
			ItemID: "item-a", RunID: first.RunID, HeadSHA: first.HeadSHA, Action: postgatereview.ActionAdvance,
			Readers: []string{"landing"}, ReaderPasses: map[string]string{"landing": "prior-key"},
		}, nil); err != nil {
			t.Fatal(err)
		}
		second := p.candidate("item-a", "run-item-a-2", p.base, "head-2")
		if err := p.l.recordPostGate(ctx, second, postGateRoute{
			ItemID: "item-a", RunID: second.RunID, HeadSHA: second.HeadSHA, Action: postgatereview.ActionReturn,
			Readers: []string{"landing"}, Keys: []string{"landing:changed"},
		}, nil); err != nil {
			t.Fatal(err)
		}
		third := p.candidate("item-a", "run-item-a-3", p.base, "head-3")
		_, passes, _, err := p.l.postGateHistory(ctx, third)
		if err != nil {
			t.Fatal(err)
		}
		pending, reused := reusablePostGateReaders([]postgatereview.Reader{{Name: "landing", InputKey: "prior-key"}}, passes)
		if len(pending) != 1 || len(reused) != 0 {
			t.Fatalf("reverted key produced pending=%d reused=%v, want rerun", len(pending), reused)
		}
	})

	t.Run("early_cut runs compliance and the design fact audit without landing review", func(t *testing.T) {
		p := newPGFixture(t, "item-design-x")
		head := p.commit(t, "design", map[string]string{"docs/design/x.md": liveDesignDoc})
		ln := &launcher{t: t, verdicts: map[string]string{"compliance": pgCompliancePass, "audit:docs/design/x.md": pgAuditPass}}
		p.l.cfg.PostGateReaders = ln.run
		advance, err := p.l.postGateReview(ctx, p.candidate("item-design-x", "run-item-design-x-1", p.base, head), &LoopResult{})
		if err != nil || !advance {
			t.Fatalf("postGateReview = %v, %v", advance, err)
		}
		if got := ln.readers(); !slices.Equal(got, []string{"audit:docs/design/x.md", "compliance"}) {
			t.Fatalf("readers = %v, want compliance and the fact audit only", got)
		}
		if routes := p.routes(t, "item-design-x"); len(routes) != 1 || routes[0].Stage != reviewrules.StageEarlyCut {
			t.Fatalf("routes = %+v, want one early_cut route", routes)
		}
	})

	t.Run("skips run no reader", func(t *testing.T) {
		p := newPGFixture(t, "item-a")
		stamp := func(s string) string {
			return "---\nstage: DECIDED\n---\n# Plan\n\n**Design stamped at:** `" + s + "`\n\n## Tasks\n\n### Task a1: do it\n"
		}
		planBase := p.commit(t, "plan", map[string]string{"docs/design/x-plan.md": stamp(strings.Repeat("a", 40))})
		planHead := p.commit(t, "restamp", map[string]string{"docs/design/x-plan.md": stamp(strings.Repeat("b", 40))})
		notesHead := p.commit(t, "notes", map[string]string{"notes/b.txt": "x\n"})
		ln := &launcher{t: t}
		p.l.cfg.PostGateReaders = ln.run
		cases := []struct {
			name, itemID, base, head, want string
		}{
			{"automatic revert", RevertItemPrefix + "abc", planHead, notesHead, postgatereview.SkipRevert},
			{"stamp refresh", "item-a", planBase, planHead, postgatereview.SkipStampRefresh},
		}
		// D-BRF4 seam 3: an empty diff is refused before post-gate review with zero reader sessions.
		if advance, err := p.l.postGateReview(ctx, p.candidate("item-a", "run-skip-empty-diff", notesHead, notesHead), &LoopResult{}); err != nil || advance {
			t.Fatalf("empty diff: postGateReview = %v, %v; want refused without advancing", advance, err)
		}
		if len(ln.sessions) != 0 {
			t.Fatalf("an empty diff ran readers: %+v", ln.sessions)
		}
		for _, tc := range cases {
			advance, err := p.l.postGateReview(ctx, p.candidate(tc.itemID, "run-skip-"+strings.ReplaceAll(tc.name, " ", "-"), tc.base, tc.head), &LoopResult{})
			if err != nil || !advance {
				t.Fatalf("%s: postGateReview = %v, %v", tc.name, advance, err)
			}
			routes := p.routes(t, tc.itemID)
			if len(routes) == 0 || routes[len(routes)-1].Skipped != tc.want || routes[len(routes)-1].Action != postgatereview.ActionAdvance {
				t.Fatalf("%s: routes = %+v, want an advance skipped as %q", tc.name, routes, tc.want)
			}
		}
		if len(ln.sessions) != 0 {
			t.Fatalf("a skipped candidate ran readers: %+v", ln.sessions)
		}
	})

	t.Run("a passing conflict-answer check artifact on head keeps review from running twice", func(t *testing.T) {
		p := newPGFixture(t, "item-design-y")
		p.l.cfg.reviewBooks = nil
		head := p.commit(t, "answer", map[string]string{"docs/design/y.md": liveDesignDoc})
		ln := &launcher{t: t, verdicts: map[string]string{"audit:docs/design/y.md": pgAuditPass}}
		p.l.cfg.PostGateReaders = ln.run
		c := p.candidate("item-design-y", "run-item-design-y-1", p.base, head)
		if advance, err := p.l.postGateReview(ctx, c, &LoopResult{}); err != nil || !advance {
			t.Fatalf("postGateReview = %v, %v", advance, err)
		}
		if got := ln.readers(); !slices.Equal(got, []string{"audit:docs/design/y.md"}) {
			t.Fatalf("without an artifact the fact audit runs: readers = %v", got)
		}
		// The conflict-answer@v1 check ran after the answer and passed.
		fixtureWrite(t, p.f, func(tx *store.Tx) error {
			at := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
			for _, n := range []struct{ node, run string }{{"answer", "run-ans"}, {"check", "run-chk"}} {
				body, _ := json.Marshal(map[string]any{"decision": map[string]any{"item_id": "item-design-y", "node_base_sha": head, "run_request": map[string]any{"run_id": n.run, "workflow": reviewrules.ConflictAnswerWorkflow, "node_id": n.node}}})
				id := n.run
				if _, err := tx.Append(event.Event{Kind: dispatchStartedKind, ObjectType: "run", ObjectID: &id, Payload: body, At: at}); err != nil {
					return err
				}
			}
			return nil
		})
		pgWrite(t, filepath.Join(nodeOutputsDir(p.f.root, "run-chk"), "verdict"), `{"verdict":"pass","read_paths":[],"contradictions":[]}`)
		head2 := p.commit(t, "answer again", map[string]string{"docs/design/y.md": liveDesignDoc + "\nMore.\n"})
		ln.sessions = nil
		if advance, err := p.l.postGateReview(ctx, p.candidate("item-design-y", "run-item-design-y-2", p.base, head), &LoopResult{}); err != nil || !advance {
			t.Fatalf("postGateReview on the checked head = %v, %v", advance, err)
		}
		if len(ln.sessions) != 0 {
			t.Fatalf("review ran twice after a passing conflict-answer@v1 check: %+v", ln.sessions)
		}
		// A later head was never audited by that check, so its fact audit runs.
		if advance, err := p.l.postGateReview(ctx, p.candidate("item-design-y", "run-item-design-y-3", p.base, head2), &LoopResult{}); err != nil || !advance {
			t.Fatalf("postGateReview on a later head = %v, %v", advance, err)
		}
		if got := ln.readers(); !slices.Contains(got, "audit:docs/design/y.md") {
			t.Fatalf("a head the check never read skipped its fact audit: readers = %v", got)
		}
	})

	t.Run("a reader that dirties the worktree is restored and retried in a fresh session", func(t *testing.T) {
		p := newPGFixture(t, "item-a")
		head := p.commit(t, "add notes", map[string]string{"notes/a.txt": "TODO fix\n"})
		ln := &launcher{t: t, verdicts: map[string]string{"compliance": pgCompliancePass, "landing": pgLandingPass("notes/a.txt")}}
		ln.before = func(s postgatereview.Session) {
			if s.Reader == "compliance" && s.Attempt == 1 {
				if err := os.WriteFile(filepath.Join(p.worktree, "stray.txt"), []byte("x"), 0o644); err != nil {
					t.Error(err)
				}
			}
		}
		p.l.cfg.PostGateReaders = ln.run
		advance, err := p.l.postGateReview(ctx, p.candidate("item-a", "run-item-a-1", p.base, head), &LoopResult{})
		if err != nil || !advance {
			t.Fatalf("postGateReview = %v, %v", advance, err)
		}
		p.requireClean(t, head)
		kinds := p.eventKinds(t, "item-a")
		if !slices.Contains(kinds, postgatereview.EventTainted) || !slices.Contains(kinds, postgatereview.EventRetry) {
			t.Fatalf("events = %v, want the taint and the retry recorded by the loop", kinds)
		}
		second := 0
		for _, s := range ln.sessions {
			if s.Attempt == 2 {
				second++
			}
		}
		if second != 2 {
			t.Fatalf("readers sharing the worktree retry together: %d second attempts, want 2", second)
		}
	})

	t.Run("negative control: malformed verdict without quota evidence stays judge-unreadable", func(t *testing.T) {
		p := newPGFixture(t, "item-a")
		head := p.commit(t, "add notes", map[string]string{"notes/a.txt": "TODO fix\n"})
		ln := &launcher{t: t, verdicts: map[string]string{"compliance": pgCompliancePass, "landing": "not json"}}
		ln.before = func(s postgatereview.Session) {
			if s.Reader == "compliance" {
				runGit(t, p.worktree, "commit", "-q", "--allow-empty", "-m", "a reader moved HEAD")
			}
		}
		p.l.cfg.PostGateReaders = ln.run
		advance, err := p.l.postGateReview(ctx, p.candidate("item-a", "run-item-a-1", p.base, head), &LoopResult{})
		if err != nil || advance {
			t.Fatalf("postGateReview = %v, %v; want a hold", advance, err)
		}
		p.requireClean(t, head)
		if detail := p.refusal(t, "item-a", ReasonJudgeUnreadable); !strings.Contains(detail, "compliance") || !strings.Contains(detail, "landing") {
			t.Fatalf("judge-unreadable hold detail = %q, want both unreadable readers", detail)
		}
		if routes := p.routes(t, "item-a"); len(routes) != 1 || routes[0].Action != postgatereview.ActionUnreadable {
			t.Fatalf("routes = %+v", routes)
		}
	})

	t.Run("objections from one writer return in one joined turn", func(t *testing.T) {
		p := newPGFixture(t, "item-a")
		head := p.commit(t, "add notes", map[string]string{"notes/a.txt": "TODO fix\n"})
		bug := `{"category":"bug","path":"notes/a.txt","line":1,"what":"wrong note","why":"it says the opposite"}`
		ln := &launcher{t: t, verdicts: map[string]string{"compliance": pgNotesObjection, "landing": pgLanding("objection", bug, "notes/a.txt")}}
		p.l.cfg.PostGateReaders = ln.run
		advance, err := p.l.postGateReview(ctx, p.candidate("item-a", "run-item-a-1", p.base, head), &LoopResult{})
		if err != nil || advance {
			t.Fatalf("postGateReview = %v, %v; want a return", advance, err)
		}
		routes := p.routes(t, "item-a")
		if len(routes) != 1 || routes[0].Action != postgatereview.ActionReturn || len(routes[0].Turns) != 1 || len(routes[0].Keys) != 2 {
			t.Fatalf("routes = %+v, want one joined return turn with both keys", routes)
		}
		detail := p.refusal(t, "item-a", RefusalVerifyNotDone)
		if !strings.Contains(detail, "no-todo") || !strings.Contains(detail, "wrong note") {
			t.Fatalf("returned turn = %q, want both objections", detail)
		}
	})

	t.Run("a designer objection is staged before the worker's return", func(t *testing.T) {
		p := newPGFixture(t, "item-a")
		head := p.commit(t, "guide and notes", map[string]string{"docs/guide.md": "no title here\n", "notes/a.txt": "TODO fix\n"})
		ln := &launcher{t: t, verdicts: map[string]string{"compliance": strings.Replace(pgDocObjection, `]}`, `,`+strings.TrimSuffix(strings.TrimPrefix(pgNotesObjection, `{"outcome":"objection","findings":[`), `]}`)+`]}`, 1), "landing": pgLandingPass("docs/guide.md", "notes/a.txt")}}
		p.l.cfg.PostGateReaders = ln.run
		if advance, err := p.l.postGateReview(ctx, p.candidate("item-a", "run-item-a-1", p.base, head), &LoopResult{}); err != nil || advance {
			t.Fatalf("postGateReview = %v, %v; want a hold for the designer", advance, err)
		}
		routes := p.routes(t, "item-a")
		if len(routes) != 1 || len(routes[0].Turns) != 2 {
			t.Fatalf("routes = %+v, want a designer turn staged ahead of a worker turn", routes)
		}
		var conflict item.Conflict
		fixtureRead(t, p.f, func(r *store.Reader) error {
			all, err := item.ReadConflicts(r)
			conflict = all["item-a"]
			return err
		})
		if conflict.WaitingOn != "design" || conflict.Status != "raised" || !strings.Contains(conflict.Text, "title") {
			t.Fatalf("conflict = %+v, want the designer's objection raised to the design seat", conflict)
		}
		if strings.Contains(conflict.Text, "TODO fix") && strings.Contains(conflict.Text, "no-todo\n") {
			t.Fatalf("conflict text carries the worker's batch: %q", conflict.Text)
		}
		if routes[0].Keys == nil || len(routes[0].Keys) != 1 {
			t.Fatalf("recorded keys = %v, want only the designer reader's key", routes[0].Keys)
		}
	})

	t.Run("a designer objection on a build item's conflict-answer@v1 candidate returns via RefusalVerifyNotDone", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			setup func(c *Candidate, orig *item.Conflict)
		}{
			{
				name: "with BlockConflict",
				setup: func(c *Candidate, orig *item.Conflict) {
					c.BlockConflict = orig
					c.Workflow = reviewrules.ConflictAnswerWorkflow
				},
			},
			{
				name: "with BlockConflict only",
				setup: func(c *Candidate, orig *item.Conflict) {
					c.BlockConflict = orig
				},
			},
			{
				name: "with ConflictAnswerWorkflow only",
				setup: func(c *Candidate, _ *item.Conflict) {
					c.Workflow = reviewrules.ConflictAnswerWorkflow
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				p := newPGFixture(t, "item-a")
				orig := item.Conflict{
					ConflictID:      "orig-conflict-1",
					ItemID:          "item-a",
					RunID:           "run-item-a-worker",
					DesignRunID:     "run-item-a-design",
					Text:            "original worker definition conflict",
					BlockedCriteria: []string{"c1"},
					WaitingOn:       "design",
					Status:          "awaiting",
				}
				fixtureWrite(t, p.f, func(tx *store.Tx) error {
					return item.RecordConflict(tx, orig, p.l.cfg.Now())
				})
				head := p.commit(t, "answer conflict", map[string]string{"docs/guide.md": "no title here\n"})
				ln := &launcher{t: t, verdicts: map[string]string{
					"compliance": pgDocObjection,
					"landing":    pgLandingPass("docs/guide.md"),
				}}
				p.l.cfg.PostGateReaders = ln.run
				cand := p.candidate("item-a", "run-item-a-design", p.base, head)
				tc.setup(&cand, &orig)
				if advance, err := p.l.postGateReview(ctx, cand, &LoopResult{}); err != nil || advance {
					t.Fatalf("postGateReview = %v, %v; want a return", advance, err)
				}
				routes := p.routes(t, "item-a")
				if len(routes) != 1 || routes[0].Action != postgatereview.ActionReturn || len(routes[0].Turns) != 1 {
					t.Fatalf("routes = %+v, want one direct return turn", routes)
				}
				detail := p.refusal(t, "item-a", RefusalVerifyNotDone)
				if !strings.Contains(detail, "title") {
					t.Fatalf("RefusalVerifyNotDone detail = %q, want designer objection", detail)
				}
				var conflict item.Conflict
				fixtureRead(t, p.f, func(r *store.Reader) error {
					all, err := item.ReadConflicts(r)
					conflict = all["item-a"]
					return err
				})
				if conflict.ConflictID != orig.ConflictID || conflict.Status != orig.Status || conflict.Text != orig.Text {
					t.Fatalf("active conflict = %+v, want original conflict %+v preserved (not overwritten with post-gate-*)", conflict, orig)
				}
			})
		}
	})

	t.Run("an identical repeat stops for the owner with the objection and the writer's response", func(t *testing.T) {
		p := newPGFixture(t, "item-a")
		head := p.commit(t, "add notes", map[string]string{"notes/a.txt": "TODO fix\n"})
		ln := &launcher{t: t, verdicts: map[string]string{"compliance": pgNotesObjection, "landing": pgLandingPass("notes/a.txt")}}
		p.l.cfg.PostGateReaders = ln.run
		if advance, err := p.l.postGateReview(ctx, p.candidate("item-a", "run-item-a-1", p.base, head), &LoopResult{}); err != nil || advance {
			t.Fatalf("first postGateReview = %v, %v", advance, err)
		}
		head2 := p.commit(t, "keep the TODO: it tracks the open question", map[string]string{"notes/c.txt": "y\n"})
		ln.verdicts["landing"] = pgLandingPass("notes/a.txt", "notes/c.txt")
		if advance, err := p.l.postGateReview(ctx, p.candidate("item-a", "run-item-a-2", p.base, head2), &LoopResult{}); err != nil || advance {
			t.Fatalf("repeat postGateReview = %v, %v", advance, err)
		}
		routes := p.routes(t, "item-a")
		last := routes[len(routes)-1]
		if last.Action != postgatereview.ActionOwnerStop || len(last.Repeats) == 0 || !strings.Contains(last.WriterResponse, "keep the TODO") || !strings.Contains(last.Objection, "no-todo") {
			t.Fatalf("last route = %+v, want an owner stop keeping objection and response", last)
		}
		var state, waiting string
		fixtureRead(t, p.f, func(r *store.Reader) error {
			if err := r.QueryRow(`SELECT state FROM items WHERE item_id='item-a'`).Scan(&state); err != nil {
				return err
			}
			w, _, err := item.ReadWaitingOn(r, "item-a")
			if w != nil {
				waiting = w.Waiter + ": " + w.Reason
			}
			return err
		})
		if state != StateBlocked || !strings.Contains(waiting, postGateOwnerWaiter) || !strings.Contains(waiting, "keep the TODO") || !strings.Contains(waiting, "no-todo") {
			t.Fatalf("item state = %q waiting_on %q, want blocked on the owner with both texts", state, waiting)
		}
		if p.refusal(t, "item-a", ReasonJudgeBlocked) == "" {
			t.Fatal("the owner stop records no judge-blocked hold")
		}
	})

	t.Run("[review] and the compliance directory reload on trunk landings", func(t *testing.T) {
		p := newPGFixture(t, "item-a")
		root := p.f.root
		pgWrite(t, filepath.Join(root, "config/tillr/compliance/notes.toml"), "id = \"repo-notes\"\nsummary = \"notes\"\ninclude = [\"notes/**\"]\nsources = [\"base.txt\"]\n\n[[rules]]\nid = \"short\"\ntext = \"Keep notes short.\"\n")
		runGit(t, root, "add", "config/tillr/compliance")
		runGit(t, root, "commit", "-qm", "add a compliance rulebook")
		p.l.reloadSettingsOnLanding(ctx, runGit(t, root, "rev-parse", "HEAD"))
		books, _, err := p.l.reviewRules()
		if err != nil || !slices.ContainsFunc(books, func(b reviewrules.Rulebook) bool { return b.ID == "repo-notes" }) {
			t.Fatalf("rulebooks after a compliance landing = %v, %v; want repo-notes", books, err)
		}
		pgWrite(t, filepath.Join(root, ".tillr.toml"), "[review]\nin_scope = [\"notes/\"]\n")
		runGit(t, root, "add", ".tillr.toml")
		runGit(t, root, "commit", "-qm", "scope review")
		p.l.reloadSettingsOnLanding(ctx, runGit(t, root, "rev-parse", "HEAD"))
		if _, scope, _ := p.l.reviewRules(); !slices.Equal(scope.InScope, []string{"notes/"}) {
			t.Fatalf("review scope after a .tillr.toml landing = %+v", scope)
		}
	})

	t.Run("without a compliance seat or launcher no reader runs", func(t *testing.T) {
		p := newPGFixture(t, "item-a")
		head := p.commit(t, "add notes", map[string]string{"notes/a.txt": "TODO fix\n"})
		if advance, err := p.l.postGateReview(ctx, p.candidate("item-a", "run-item-a-1", p.base, head), &LoopResult{}); err != nil || !advance {
			t.Fatalf("postGateReview = %v, %v", advance, err)
		}
		if routes := p.routes(t, "item-a"); len(routes) != 0 {
			t.Fatalf("routes = %+v, want none", routes)
		}
	})

	t.Run("Principle-Zero-promoted request includes promotion context and saved words in landing brief", func(t *testing.T) {
		p := newPGFixture(t, "item-a")
		var reqID string
		title := "Add tools/tillr-gate/ to tools/gate/checks/go-shard-helpers-test.json reads"
		words := "Add tools/tillr-gate/ to tools/gate/checks/go-shard-helpers-test.json reads"
		s, err := store.Open(ctx, p.l.cfg.Store, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			env, fErr := item.FileRequest(ctx, tx, item.RequestFiling{
				Words:       []byte(words),
				Title:       title,
				Seat:        "design",
				Category:    "feature",
				Workflow:    "single-worker@v1",
				Destination: item.Destination{To: "last"},
				At:          time.Now(),
				By:          "owner",
			})
			if fErr != nil {
				return fErr
			}
			reqID = env.ID
			return nil
		}); err != nil {
			s.Close()
			t.Fatal(err)
		}
		s.Close()

		head := p.commit(t, "docs(design): add go-shard-helpers-test reads design, plan, and roadmap entry", map[string]string{
			"docs/design/go-shard-helpers-reads.md":      "---\nstage: DESIGN\n---\n# Go shard helpers reads\n",
			"docs/design/go-shard-helpers-reads-plan.md": "---\nstage: DESIGN\n---\n# Plan\n",
			"docs/tillr/roadmap.md":                      "# Roadmap\n\n## M1\n- [go-shard-helpers-reads](../design/go-shard-helpers-reads.md)\n",
		})

		cand := p.candidate(reqID, "run-"+reqID+"-a2-n2", p.base, head)
		cand.Seat = "design"

		refusal, err := p.l.validateRequest(ctx, cand)
		if err != nil {
			t.Fatal(err)
		}
		if refusal != "" {
			t.Fatalf("validateRequest = %q, want empty", refusal)
		}

		var landingBrief string
		landingPassAll := `{"outcome":"pass","criteria":[{"id":"c1","status":"met"},{"id":"c2","status":"met"},{"id":"c3","status":"met"},{"id":"c4","status":"met"}],"findings":[],"paths":[{"path":"docs/design/go-shard-helpers-reads.md","read":true},{"path":"docs/design/go-shard-helpers-reads-plan.md","read":true},{"path":"docs/tillr/roadmap.md","read":true}]}`
		ln := &launcher{
			t: t,
			verdicts: map[string]string{
				"compliance": pgCompliancePass,
				"audit:docs/design/go-shard-helpers-reads.md": pgAuditPass,
				"landing": landingPassAll,
			},
			before: func(s postgatereview.Session) {
				if s.Reader == "landing" {
					landingBrief = s.Brief
				}
			},
		}
		p.l.cfg.PostGateReaders = ln.run
		advance, err := p.l.postGateReview(ctx, cand, &LoopResult{})
		if err != nil || !advance {
			t.Fatalf("postGateReview = %v, %v (routes=%+v); want advance", advance, err, p.routes(t, reqID))
		}
		for _, want := range []string{
			"Principle Zero",
			"NOT to implement the feature code directly in this run",
			"docs/tillr/roadmap.md",
			"c1",
			"## Saved request words (verbatim;",
			words,
		} {
			if !strings.Contains(landingBrief, want) {
				t.Fatalf("landing brief missing %q:\n%s", want, landingBrief)
			}
		}
	})

	t.Run("Principle-Zero-promoted request defers custom criteria c5+ out of landing judge criteria", func(t *testing.T) {
		p := newPGFixture(t, "item-a")
		var promotedID, buildID string
		title := "Add CLI export subcommand"
		words := "Add a CLI export subcommand with JSON output and tests."
		customCriteria := []string{
			"CLI export subcommand prints valid JSON",
			"Unit tests cover CLI export edge cases",
			"goldfish check passes",
		}
		s, err := store.Open(ctx, p.l.cfg.Store, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			env, fErr := item.FileRequest(ctx, tx, item.RequestFiling{
				Words:       []byte(words),
				Title:       title,
				Seat:        "design",
				Category:    "feature",
				Workflow:    "single-worker@v1",
				Criteria:    customCriteria,
				Destination: item.Destination{To: "last"},
				At:          time.Now(),
				By:          "owner",
			})
			if fErr != nil {
				return fErr
			}
			promotedID = env.ID

			buildEnv, bErr := item.FileRequest(ctx, tx, item.RequestFiling{
				Words:       []byte(words + "\n"),
				Title:       "Build CLI export subcommand",
				Seat:        "build",
				Category:    "feature",
				Workflow:    "single-worker@v1",
				Criteria:    customCriteria,
				Destination: item.Destination{To: "last"},
				At:          time.Now().Add(time.Second),
				By:          "owner",
			})
			if bErr != nil {
				return bErr
			}
			buildID = buildEnv.ID
			return nil
		}); err != nil {
			s.Close()
			t.Fatal(err)
		}
		s.Close()

		head := p.commit(t, "docs(design): add CLI export design, plan, and roadmap entry", map[string]string{
			"docs/design/cli-export.md":      "---\nstage: DESIGN\n---\n# CLI export\n",
			"docs/design/cli-export-plan.md": "---\nstage: DESIGN\n---\n# Plan\n",
			"docs/tillr/roadmap.md":          "# Roadmap\n\n## M1\n- [cli-export](../design/cli-export.md)\n",
		})

		cand := p.candidate(promotedID, "run-"+promotedID+"-a2-n2", p.base, head)
		cand.Seat = "design"

		var landingBrief string
		// Landing judge passes with ONLY c1..c4; c5..c7 must NOT be required.
		landingPassFixedOnly := `{"outcome":"pass","criteria":[{"id":"c1","status":"met"},{"id":"c2","status":"met"},{"id":"c3","status":"met"},{"id":"c4","status":"met"}],"findings":[],"paths":[{"path":"docs/design/cli-export.md","read":true},{"path":"docs/design/cli-export-plan.md","read":true},{"path":"docs/tillr/roadmap.md","read":true}]}`
		ln := &launcher{
			t: t,
			verdicts: map[string]string{
				"compliance":                      pgCompliancePass,
				"audit:docs/design/cli-export.md": pgAuditPass,
				"landing":                         landingPassFixedOnly,
			},
			before: func(s postgatereview.Session) {
				if s.Reader == "landing" {
					landingBrief = s.Brief
				}
			},
		}
		p.l.cfg.PostGateReaders = ln.run
		advance, err := p.l.postGateReview(ctx, cand, &LoopResult{})
		if err != nil || !advance {
			t.Fatalf("postGateReview = %v, %v (routes=%+v); want advance", advance, err, p.routes(t, promotedID))
		}

		// Split the brief at "## Criteria" and "## Commit message" to check the pass/fail list directly.
		beforeCriteria, afterCriteria, ok := strings.Cut(landingBrief, "\n## Criteria\n")
		if !ok {
			t.Fatalf("landing brief missing ## Criteria section:\n%s", landingBrief)
		}
		criteriaSection, _, ok := strings.Cut(afterCriteria, "\n## Commit message\n")
		if !ok {
			t.Fatalf("landing brief missing ## Commit message section:\n%s", landingBrief)
		}

		for _, id := range []string{"**c1:**", "**c2:**", "**c3:**", "**c4:**"} {
			if !strings.Contains(criteriaSection, id) {
				t.Fatalf("criteria section missing %s:\n%s", id, criteriaSection)
			}
		}
		for _, id := range []string{"**c5:**", "**c6:**", "**c7:**"} {
			if strings.Contains(criteriaSection, id) {
				t.Fatalf("criteria section must NOT include deferred runtime criterion %s:\n%s", id, criteriaSection)
			}
		}
		for _, want := range []string{
			"Deferred implementation criteria",
			"follow-on implementation slices",
			"cannot-judge",
			"**c5:** CLI export subcommand prints valid JSON",
			"**c6:** Unit tests cover CLI export edge cases",
			"**c7:** goldfish check passes",
		} {
			if !strings.Contains(beforeCriteria, want) {
				t.Fatalf("item context missing deferred-criteria note %q:\n%s", want, beforeCriteria)
			}
		}

		// Non-promoted build-seat request keeps custom criteria c5..c7 in brief.Criteria.
		buildCand := p.candidate(buildID, "run-"+buildID+"-a1-n1", p.base, head)
		buildCand.Seat = "build"
		buildBrief, _, err := p.l.postGateLandingBrief(ctx, buildCand)
		if err != nil {
			t.Fatalf("postGateLandingBrief(build): %v", err)
		}
		if len(buildBrief.Criteria) != 7 {
			t.Fatalf("non-promoted build request criteria count = %d, want 7 (%+v)", len(buildBrief.Criteria), buildBrief.Criteria)
		}
	})

	t.Run("prose-only design-doc-tradeoffs stops for owner on repeat and degrades on landed doc in build phase", func(t *testing.T) {
		tradeoffsBook := reviewrules.Rulebook{
			ID:          reviewrules.DesignDocumentStyleID,
			Include:     []string{"docs/**/*.md"},
			DocStages:   []string{"DESIGN", "DECIDED"},
			RepairActor: "designer",
			Rules: []reviewrules.Rule{{
				ID:   "design-doc-tradeoffs",
				Text: "A design document names what it rejected beside what it chose, so a reader can tell a decision from a default.",
			}},
		}
		tradeoffsObj := func(file, place, line string) string {
			return `{"outcome":"objection","findings":[{"policy":"design-document-style","heading":"design-doc-tradeoffs","rule_quote":"names what it rejected beside what it chose","file":"` + file + `","place":"` + place + `","line_quote":"` + line + `","why":"missing rejected alternative"}]}`
		}

		t.Run("brand-new design doc returns new findings and stops for owner on repeat", func(t *testing.T) {
			p := newPGFixture(t, "design-spin")
			p.l.cfg.reviewBooks = []reviewrules.Rulebook{tradeoffsBook}
			doc := "docs/design/spin.md"
			head1 := p.commit(t, "draft design", map[string]string{
				doc: "---\nstage: DESIGN\n---\n# Spin\n\n## Section 2\nWe choose A.\n\n## Section 4\nWe choose B.\n",
			})
			ln := &launcher{t: t, verdicts: map[string]string{
				"compliance":   tradeoffsObj(doc, "Section 2", "We choose A."),
				"audit:" + doc: pgAuditPass,
				"landing":      pgLandingPass(doc),
			}}
			p.l.cfg.PostGateReaders = ln.run
			c1 := p.candidate("design-spin", "run-design-spin-1", p.base, head1)
			c1.Kind = "design"
			advance, err := p.l.postGateReview(ctx, c1, &LoopResult{})
			if err != nil || advance {
				t.Fatalf("attempt 1 postGateReview = %v, %v; want return for 1st repair round", advance, err)
			}

			// A different line under the same rule and file is a new finding, not a repeat.
			head2 := p.commit(t, "add rejected alternative in section 2", map[string]string{
				doc: "---\nstage: DESIGN\n---\n# Spin\n\n## Section 2\nWe choose A and reject Z.\n\n## Section 4\nWe choose B.\n",
			})
			ln.verdicts["compliance"] = tradeoffsObj(doc, "Section 4", "We choose B.")
			c2 := p.candidate("design-spin", "run-design-spin-2", p.base, head2)
			c2.Kind = "design"
			advance, err = p.l.postGateReview(ctx, c2, &LoopResult{})
			if err != nil || advance {
				t.Fatalf("attempt 2 postGateReview = %v, %v; want return for the new finding", advance, err)
			}

			// Leave the same finding untouched in the next candidate.
			head3 := p.commit(t, "add design context", map[string]string{
				doc: "---\nstage: DESIGN\n---\n# Spin\n\nDesign context.\n\n## Section 2\nWe choose A and reject Z.\n\n## Section 4\nWe choose B.\n",
			})
			c3 := p.candidate("design-spin", "run-design-spin-3", p.base, head3)
			c3.Kind = "design"
			advance, err = p.l.postGateReview(ctx, c3, &LoopResult{})
			if err != nil || advance {
				t.Fatalf("attempt 3 postGateReview = %v, %v; want owner stop", advance, err)
			}
			routes := p.routes(t, "design-spin")
			if len(routes) != 3 || routes[0].Action != postgatereview.ActionReturn || routes[1].Action != postgatereview.ActionReturn || len(routes[1].Repeats) != 0 || routes[2].Action != postgatereview.ActionOwnerStop || len(routes[2].Repeats) != 1 || len(routes[2].Advisory) != 0 {
				t.Fatalf("routes = %+v, want [return, return, owner-stop+1 repeat]", routes)
			}
			if p.refusal(t, "design-spin", ReasonJudgeBlocked) == "" {
				t.Fatal("repeat owner stop recorded no judge-blocked hold")
			}
		})

		t.Run("already-landed design doc in build phase degrades to advisory immediately without staging design", func(t *testing.T) {
			p := newPGFixture(t, "build-landed-doc")
			p.l.cfg.reviewBooks = []reviewrules.Rulebook{tradeoffsBook}
			doc := "docs/design/landed.md"
			// Land the design doc onto base (trunk) before the build candidate starts.
			landedBase := p.commit(t, "land design doc", map[string]string{
				doc: "---\nstage: DECIDED\n---\n# Landed\n\n## Section 2\nWe choose A.\n",
			})
			head := p.commit(t, "update status note in landed design doc", map[string]string{
				doc:          "---\nstage: DECIDED\n---\n# Landed\n\n## Section 2\nWe choose A.\n\nImplemented.\n",
				"notes/b.go": "package b\n",
			})
			ln := &launcher{t: t, verdicts: map[string]string{
				"compliance":   tradeoffsObj(doc, "Section 2", "We choose A."),
				"audit:" + doc: pgAuditPass,
				"landing":      pgLandingPass(doc, "notes/b.go"),
			}}
			p.l.cfg.PostGateReaders = ln.run
			c := p.candidate("build-landed-doc", "run-build-1", landedBase, head)
			advance, err := p.l.postGateReview(ctx, c, &LoopResult{})
			if err != nil || !advance {
				t.Fatalf("build phase landed doc postGateReview = %v, %v; want immediate advance", advance, err)
			}
			routes := p.routes(t, "build-landed-doc")
			if len(routes) != 1 || routes[0].Action != postgatereview.ActionAdvance || len(routes[0].Advisory) != 1 {
				t.Fatalf("routes = %+v, want immediate advance with 1 advisory", routes)
			}
			var conflicts map[string]item.Conflict
			fixtureRead(t, p.f, func(r *store.Reader) error {
				var err error
				conflicts, err = item.ReadConflicts(r)
				return err
			})
			if _, raised := conflicts["build-landed-doc"]; raised {
				t.Fatalf("unexpected design conflict staged on build item: %+v", conflicts["build-landed-doc"])
			}
		})

		t.Run("functional landing objection alongside repeated prose-only objection still blocks", func(t *testing.T) {
			p := newPGFixture(t, "build-mixed")
			p.l.cfg.reviewBooks = []reviewrules.Rulebook{tradeoffsBook}
			doc := "docs/design/landed-mixed.md"
			landedBase := p.commit(t, "land design doc", map[string]string{
				doc: "---\nstage: DECIDED\n---\n# Landed\n\n## Section 2\nWe choose A.\n",
			})
			head := p.commit(t, "touch doc and code with bug", map[string]string{
				doc:           "---\nstage: DECIDED\n---\n# Landed\n\n## Section 2\nWe choose A.\n\nUpdated.\n",
				"notes/a.txt": "bad\n",
			})
			bug := `{"category":"bug","path":"notes/a.txt","line":1,"what":"wrong value","why":"breaks contract"}`
			ln := &launcher{t: t, verdicts: map[string]string{
				"compliance":   tradeoffsObj(doc, "Section 2", "We choose A."),
				"audit:" + doc: pgAuditPass,
				"landing":      pgLanding("objection", bug, doc, "notes/a.txt"),
			}}
			p.l.cfg.PostGateReaders = ln.run
			c := p.candidate("build-mixed", "run-build-mixed-1", landedBase, head)
			advance, err := p.l.postGateReview(ctx, c, &LoopResult{})
			if err != nil || advance {
				t.Fatalf("mixed postGateReview = %v, %v; want return for functional bug", advance, err)
			}
			routes := p.routes(t, "build-mixed")
			if len(routes) != 1 || routes[0].Action != postgatereview.ActionReturn || len(routes[0].Advisory) != 1 {
				t.Fatalf("routes = %+v, want ActionReturn + 1 advisory", routes)
			}
			if detail := p.refusal(t, "build-mixed", RefusalVerifyNotDone); !strings.Contains(detail, "wrong value") {
				t.Fatalf("RefusalVerifyNotDone detail = %q, want functional bug returned to worker", detail)
			}
		})
	})
}

func TestPostGateSupersededConflictClearedOnLanding(t *testing.T) {
	ctx := context.Background()
	const itemID = "item-request-534cee3641"
	const a3Run = "run-item-request-534cee3641-a3-n2"
	const a4Run = "run-item-request-534cee3641-a4"

	t.Run("landing a4 clears stale post-gate-* conflict from a3 so next attempt advances to build", func(t *testing.T) {
		p := newPGFixture(t, itemID)

		// 1. Attempt a3 raises a post-gate-run-... conflict via designer objection.
		headA3 := p.commit(t, "a3 guide without title", map[string]string{"docs/guide.md": "no title here\n"})
		ln := &launcher{t: t, verdicts: map[string]string{
			"compliance": pgDocObjection,
			"landing":    pgLandingPass("docs/guide.md"),
		}}
		p.l.cfg.PostGateReaders = ln.run
		if advance, err := p.l.postGateReview(ctx, p.candidate(itemID, a3Run, p.base, headA3), &LoopResult{}); err != nil || advance {
			t.Fatalf("a3 postGateReview = (%v, %v), want (false, nil)", advance, err)
		}

		var raised item.Conflict
		fixtureRead(t, p.f, func(r *store.Reader) error {
			all, err := item.ReadConflicts(r)
			raised = all[itemID]
			return err
		})
		if !strings.HasPrefix(raised.ConflictID, "post-gate-"+a3Run+"-") || raised.Status != "raised" || raised.WaitingOn != "design" {
			t.Fatalf("a3 conflict = %+v, want raised post-gate-%s-* waiting on design", raised, a3Run)
		}

		// 2. Attempt a4 lands the repair/design commit on main (early-cut landing without BlockConflict,
		// reproducing the exact path that previously skipped answerBlock and left the conflict open).
		headA4 := p.commit(t, "a4 repair doc title", map[string]string{"docs/guide.md": "# Guide\n\nRepaired.\n"})
		candA4 := p.candidate(itemID, a4Run, p.base, headA4)
		candA4.LandingKind = "early"
		if _, landed, err := p.l.landCandidate(ctx, candA4, &LoopResult{}, nil); err != nil || !landed {
			t.Fatalf("a4 landCandidate = (%v, %v), want (true, nil)", landed, err)
		}

		// 3. Verify the stale post-gate-* conflict from a3 is cleared and item is back in-queue.
		var after item.Conflict
		var state string
		fixtureRead(t, p.f, func(r *store.Reader) error {
			all, err := item.ReadConflicts(r)
			if err != nil {
				return err
			}
			after = all[itemID]
			return r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, itemID).Scan(&state)
		})
		if after.ConflictID != raised.ConflictID || after.Status != "closed" || after.WaitingOn != "build" {
			t.Fatalf("conflict after a4 landing = %+v, want status=closed waiting_on=build", after)
		}
		if state != StateInQueue {
			t.Fatalf("item state after a4 landing = %q, want %q", state, StateInQueue)
		}

		// 4. Next planning pass must dispatch build (NOT loop in design with the stale conflict).
		next := decisionFor(t, p.l, itemID).decision
		if next.Action != ActionDispatch || next.Seat != "build" || next.BlockConflict != nil || next.ConflictID != "" {
			t.Fatalf("next plan = %+v, want ActionDispatch on build with no BlockConflict or stale ConflictID", next)
		}
	})

	t.Run("planner ignores pre-existing stale open post-gate-* conflict superseded by later landing", func(t *testing.T) {
		p := newPGFixture(t, itemID)
		staleConflictID := "post-gate-" + a3Run + "-07592d235dd8"
		fixtureWrite(t, p.f, func(tx *store.Tx) error {
			if err := item.RecordConflict(tx, item.Conflict{
				ConflictID:      staleConflictID,
				ItemID:          itemID,
				RunID:           a3Run,
				Text:            "Post-gate review objections the designer repairs before the worker is returned",
				BlockedCriteria: []string{},
				WaitingOn:       "whale",
				Status:          "whale",
			}, p.l.cfg.Now().UTC()); err != nil {
				return err
			}
			_, err := tx.Exec(
				`INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq)
				 VALUES('land-a4', ?, ?, 'v-a4', 'landed', ?, ?, ?, ?, 999)`,
				itemID, a4Run, p.base, p.base, p.base, p.base,
			)
			return err
		})

		// conflictRaisedForDesign must also treat the superseded post-gate-* conflict as inactive.
		var raisedForDesign, heldForEscalation bool
		fixtureRead(t, p.f, func(r *store.Reader) error {
			var err error
			raisedForDesign, err = conflictRaisedForDesign(r, itemID)
			if err != nil {
				return err
			}
			heldForEscalation, err = conflictHeldForEscalation(r, itemID)
			return err
		})
		if raisedForDesign {
			t.Fatalf("conflictRaisedForDesign = true, want false for superseded post-gate-* conflict")
		}
		if heldForEscalation {
			t.Fatalf("conflictHeldForEscalation = true, want false for superseded post-gate-* conflict")
		}

		// Even though the store still has state='blocked' and a stale open whale conflict,
		// the planner must skip that superseded post-gate-* conflict and advance the item to build.
		next := decisionFor(t, p.l, itemID).decision
		if next.Action != ActionDispatch || next.Seat != "build" || next.BlockConflict != nil || next.ConflictID != "" {
			t.Fatalf("next plan = %+v, want ActionDispatch on build with no BlockConflict or stale ConflictID", next)
		}
	})

	t.Run("clean post-gate review on a4 clears open post-gate-* conflict from a3", func(t *testing.T) {
		p := newPGFixture(t, itemID)
		headA3 := p.commit(t, "a3 guide without title", map[string]string{"docs/guide.md": "no title here\n"})
		ln := &launcher{t: t, verdicts: map[string]string{
			"compliance": pgDocObjection,
			"landing":    pgLandingPass("docs/guide.md"),
		}}
		p.l.cfg.PostGateReaders = ln.run
		if advance, err := p.l.postGateReview(ctx, p.candidate(itemID, a3Run, p.base, headA3), &LoopResult{}); err != nil || advance {
			t.Fatalf("a3 postGateReview = (%v, %v), want (false, nil)", advance, err)
		}

		headA4 := p.commit(t, "a4 fixed guide", map[string]string{"docs/guide.md": "# Guide\n\nFixed.\n"})
		ln.verdicts["compliance"] = pgCompliancePass
		if advance, err := p.l.postGateReview(ctx, p.candidate(itemID, a4Run, p.base, headA4), &LoopResult{}); err != nil || !advance {
			t.Fatalf("a4 postGateReview = (%v, %v), want (true, nil)", advance, err)
		}

		var after item.Conflict
		fixtureRead(t, p.f, func(r *store.Reader) error {
			all, err := item.ReadConflicts(r)
			after = all[itemID]
			return err
		})
		if after.Status != "closed" || after.WaitingOn != "build" {
			t.Fatalf("conflict after clean a4 post-gate review = %+v, want status=closed waiting_on=build", after)
		}
	})

	t.Run("postGateLandingBrief populates PassingChecks from pre-gate verdict", func(t *testing.T) {
		p := newPGFixture(t, itemID)
		head := p.commit(t, "add code", map[string]string{"tools/a.go": "package a\n"})
		cand := p.candidate(itemID, "run-pgr-checks", p.base, head)
		runDir := RunDir(p.f.root, cand.RunID)
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestRecordEnvelope(t, filepath.Join(runDir, GateVerdictRecord), "gate.verdict", "v-pgr", map[string]any{
			"result": "pass",
			"checks": []map[string]any{
				{"check_id": "go-test", "result": "pass", "duration_ms": 100},
				{"check_id": "go-vet", "result": "pass", "duration_ms": 50},
			},
		})
		brief, _, err := p.l.postGateLandingBrief(ctx, cand)
		if err != nil {
			t.Fatalf("postGateLandingBrief: %v", err)
		}
		if len(brief.PassedChecks) != 2 || brief.PassedChecks[0] != "go-test" || brief.PassedChecks[1] != "go-vet" {
			t.Fatalf("PassedChecks = %v, want [go-test go-vet]", brief.PassedChecks)
		}
	})
}
