package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// Mid-attempt quota-pause handoff (docs/reference/tillr-quota-profile-switching.md, OQ-QPS1 option A):
// a run paused mid-attempt for quota when the profile switches starts again at
// once in a fresh session on the new profile's backend for its seat, keeping the
// lane's commits and uncommitted files. Every backend here is a fixture script
// and every quota fact is a refusal window written into the store: no provider
// is called and the clock is fixed.

// installQuotaProfiles splits the continuation fixture's one policy into two
// single-backend profiles, written to disk as the loop loads them, and puts
// the profile at index active in force.
func installQuotaProfiles(t *testing.T, root string, l *Loop, order []string, active int) {
	t.Helper()
	dir := t.TempDir()
	base := *l.cfg.Policy
	loaded := make([]*Policy, len(order))
	refs := make([]string, len(order))
	contents := make([][]byte, len(order))
	hashes := make([]string, len(order))
	for i, name := range order {
		p := base
		p.DefaultBackend = name
		p.Backends = map[string]Backend{name: base.Backends[name]}
		raw, err := json.Marshal(&p)
		if err != nil {
			t.Fatal(err)
		}
		refs[i] = filepath.Join(dir, "backend-policy."+name+".json")
		if err := os.WriteFile(refs[i], raw, 0o644); err != nil {
			t.Fatal(err)
		}
		got, content, hash, err := readPolicyContent(refs[i])
		if err != nil {
			t.Fatal(err)
		}
		got.Root = root
		loaded[i], contents[i], hashes[i] = got, content, hash
	}
	l.cfg.Root = root
	l.cfg.PolicyRef, l.cfg.PolicyProfileRefs, l.cfg.PolicyProfiles = refs[0], refs, order
	l.cfg.Policy, l.profilePolicies = loaded[active], loaded
	l.policyState = PolicyState{Ref: refs[active], Profile: order[active], Profiles: order, ProfileIndex: active, Hash: hashes[active], DiskHash: hashes[active], Content: string(contents[active])}
}

func activeProfile(l *Loop) string {
	l.policyMu.RLock()
	defer l.policyMu.RUnlock()
	return l.policyState.Profile
}

func profileSwitchCauses(t *testing.T, f refusalLoopFixture) []string {
	t.Helper()
	var out []string
	fixtureRead(t, f, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE kind='drain.profile-switched' ORDER BY seq`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var ev struct {
				From  string `json:"from_profile"`
				To    string `json:"to_profile"`
				Cause string `json:"cause"`
			}
			if err := json.Unmarshal(raw, &ev); err != nil {
				return err
			}
			out = append(out, ev.From+"->"+ev.To+":"+ev.Cause)
		}
		return rows.Err()
	})
	return out
}

func quotaPauseCount(t *testing.T, f refusalLoopFixture, runID string) int {
	t.Helper()
	var n int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM quota_pauses WHERE run_id=?`, runID).Scan(&n)
	})
	return n
}

// profileHandoffSteps records, when the continuation's candidate is judged, which of
// the paused attempt's files its commit holds and the lane's session-id.
type profileHandoffSteps struct {
	*quotaContinuationSteps
	t         *testing.T
	l         *Loop
	committed []string
	sessions  []string
}

func (s *profileHandoffSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	for _, file := range []string{"one.txt", "two.txt"} {
		if strings.TrimSpace(runGit(s.t, c.Worktree, "show", "HEAD:"+file)) != "" {
			s.committed = append(s.committed, file)
		}
	}
	session, err := ReadSessionID(s.l.laneDirPath(c.LaneID))
	if err != nil {
		return GateOutcome{}, err
	}
	s.sessions = append(s.sessions, session)
	return s.quotaContinuationSteps.Gate(ctx, c)
}

func withProfileHandoffSteps(t *testing.T, l *Loop, steps *quotaContinuationSteps) *profileHandoffSteps {
	h := &profileHandoffSteps{quotaContinuationSteps: steps, t: t, l: l}
	l.cfg.Steps = h
	return h
}

// assertFreshHandoff checks the continuation: the same attempt and lane on the
// new backend in a fresh session under a new session-id, its candidate holding
// the paused attempt's uncommitted files, judged and landed once.
func assertFreshHandoff(t *testing.T, f refusalLoopFixture, h *profileHandoffSteps, d Decision, backend, oldSession string) {
	t.Helper()
	steps := h.quotaContinuationSteps
	if len(steps.requests) != 2 {
		t.Fatalf("requests = %+v, want the paused attempt and one continuation", steps.requests)
	}
	next := steps.requests[1]
	if next.RunID != d.RunRequest.RunID || next.LaneID != d.LaneID || next.Backend != backend || !next.Resume || !next.FreshSession {
		t.Fatalf("continuation = %+v, want run %s on lane %s, backend %s, fresh session", next, d.RunRequest.RunID, d.LaneID, backend)
	}
	if steps.gates != 1 || steps.lands != 1 || len(h.committed) != 2 {
		t.Fatalf("gates=%d lands=%d committed=%v, want one landing holding one.txt and two.txt", steps.gates, steps.lands, h.committed)
	}
	if len(h.sessions) != 1 || h.sessions[0] == "" || h.sessions[0] == oldSession {
		t.Fatalf("session-id at judgment = %v, want a new one in place of %q", h.sessions, oldSession)
	}
	if n := quotaPauseCount(t, f, d.RunRequest.RunID); n != 0 {
		t.Fatalf("quota_pauses still holds the run after the handoff (%d rows)", n)
	}
}

func TestQuotaPausedRunStartsAtOnceOnTheSwitchedAwayProfile(t *testing.T) {
	f, l, steps, d, rec := quotaContinuationFixture(t, true)
	oldSession, err := ReadSessionID(l.laneDirPath(d.LaneID))
	if err != nil || oldSession == "" {
		t.Fatalf("fixture session-id = %q / %v", oldSession, err)
	}
	installQuotaProfiles(t, f.root, l, []string{"alpha", "beta"}, 0)
	h := withProfileHandoffSteps(t, l, steps)

	// alpha's runtime refusal closes the preferred profile mid-attempt with
	// uncommitted files in the lane. Without a later pass or a clock change, the
	// same settle switches to the fallback profile and restarts the attempt there.
	var result LoopResult
	out := l.settle(context.Background(), d, rec, logTail(rec.ArtifactRefs), l.laneBase(d.LaneID), "tick", steps.at, &result, &PassTiming{}, nil, false)
	if out.err != nil || out.stop != "" {
		t.Fatalf("settle: %+v", out)
	}
	if got := activeProfile(l); got != "beta" {
		t.Fatalf("profile in force = %q, want beta", got)
	}
	if got := profileSwitchCauses(t, f); len(got) != 1 || got[0] != "alpha->beta:quota-closed" {
		t.Fatalf("profile switches = %v", got)
	}
	assertFreshHandoff(t, f, h, d, "beta", oldSession)
	moves := readBackendMoves(t, f, "item-a")
	if len(moves) != 1 || moves[0].FromBackend != "alpha" || moves[0].ToBackend != "beta" {
		t.Fatalf("backend moves = %+v, want alpha -> beta", moves)
	}
}

func TestQuotaPausedRunStartsAtOnceOnThePreferredProfileWhenItReopens(t *testing.T) {
	f, l, steps, d, rec := quotaContinuationFixture(t, true)
	oldSession, err := ReadSessionID(l.laneDirPath(d.LaneID))
	if err != nil || oldSession == "" {
		t.Fatalf("fixture session-id = %q / %v", oldSession, err)
	}
	// beta is the preferred profile, closed by a refusal window that resets in
	// 30 minutes, so the run was dispatched on the fallback profile's alpha.
	reopen := steps.at.Add(30 * time.Minute)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO backend_windows(backend,kind,fraction,status,reset_at,run_id) VALUES('beta','five_hour',1,'rejected',?,'earlier')`, reopen.UnixMilli())
		return err
	})
	installQuotaProfiles(t, f.root, l, []string{"beta", "alpha"}, 1)
	h := withProfileHandoffSteps(t, l, steps)

	// alpha refuses with work in the lane. Every profile is now closed, so the
	// loop puts the preferred profile back in force (D-QPS3) and the run waits
	// in quota_pauses: its seat's backend there, beta, is still shut.
	var result LoopResult
	out := l.settle(context.Background(), d, rec, logTail(rec.ArtifactRefs), l.laneBase(d.LaneID), "tick", steps.at, &result, &PassTiming{}, nil, false)
	if out.err != nil || out.stop != "" {
		t.Fatalf("settle: %+v", out)
	}
	if len(steps.requests) != 1 || activeProfile(l) != "beta" || quotaPauseCount(t, f, d.RunRequest.RunID) != 1 {
		t.Fatalf("all-closed hold: requests=%d profile=%s", len(steps.requests), activeProfile(l))
	}

	// beta's window passes while alpha's (one hour) is still shut. The next pass
	// restarts the paused attempt on the reopened preferred backend, beta, in a
	// fresh session, without waiting for alpha.
	steps.at = reopen.Add(time.Minute)
	settleContinuation(t, l, &result)
	if len(steps.requests) != 2 {
		t.Fatalf("the pass after the reopen dispatched %d requests, want the continuation at once", len(steps.requests)-1)
	}
	for i := 0; i < 3 && steps.lands == 0; i++ {
		settleContinuation(t, l, &result)
	}
	if got := activeProfile(l); got != "beta" {
		t.Fatalf("profile in force = %q, want beta", got)
	}
	if got := profileSwitchCauses(t, f); len(got) != 1 || got[0] != "alpha->beta:all-quota-closed" {
		t.Fatalf("profile switches = %v", got)
	}
	assertFreshHandoff(t, f, h, d, "beta", oldSession)
}
