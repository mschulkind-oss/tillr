package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/store"
)

// revertSteps supplies the common heavy-proof fixture steps used by drain tests.
type revertSteps struct {
	heavyTestSteps
	root, store string
	gate        string
	onGate      func(Candidate)
	onGateCtx   func(context.Context, Candidate) (GateOutcome, error)
	mu          *sync.Mutex
	gated       *[]Candidate
	returned    *[]string
	required    map[string]string
	requiredLog string
}

func (s revertSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	s.mu.Lock()
	*s.gated = append(*s.gated, c)
	s.mu.Unlock()
	if s.onGateCtx != nil {
		return s.onGateCtx(ctx, c)
	}
	if s.onGate != nil {
		s.onGate(c)
	}
	if s.gate != "" {
		return GateOutcome{Outcome: s.gate, FailingChecks: []string{"fast"}}, nil
	}
	return GateOutcome{Outcome: GatePassed}, nil
}
func (s revertSteps) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	trunk, err := land.OpenTrunk(s.root)
	if err != nil {
		return LandOutcome{}, err
	}
	tree, err := heavyGitOutput(ctx, s.root, "rev-parse", c.HeadSHA+"^{tree}")
	if err != nil {
		return LandOutcome{}, err
	}
	db, err := store.Open(ctx, s.store, true)
	if err != nil {
		return LandOutcome{}, err
	}
	defer db.Close()
	out, err := land.Land(ctx, db, trunk, land.LandingRequest{
		ItemID: c.ItemID, RunID: c.RunID, BaseRef: TrunkRef, BaseSHA: c.BaseSHA, HeadSHA: c.HeadSHA,
		ObservedTrunk: c.ObservedTrunk, At: time.Now().UTC(),
		Verdict: land.Verdict{VerdictID: c.RunID + "-gate", BaseSHA: c.BaseSHA, TreeSHA: tree, Result: land.VerdictPass},
	})
	if err != nil {
		return LandOutcome{}, err
	}
	return LandOutcome{Result: out.Result, Reason: out.Reason, TrunkAfter: out.TrunkAfter, ConflictPaths: out.ConflictPaths}, nil
}
func (s revertSteps) ReturnLanded(ctx context.Context, itemID, runID, reason string) error {
	s.mu.Lock()
	*s.returned = append(*s.returned, itemID+": "+reason)
	s.mu.Unlock()
	return writeFixture(s.store, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, StateInQueue, itemID)
		return err
	})
}
func (s revertSteps) JudgeRequired(_ context.Context, _ string, id, _ string) (HeavyCheck, error) {
	return HeavyCheck{CheckID: id, Result: s.required[id], Detail: "required output", LogPath: s.requiredLog}, nil
}

func writeFixture(path string, fn func(*store.Tx) error) error {
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(context.Background(), fn)
}

// revertHarness is a repository whose pointer is green at base, a store, and a loop with
// heavy proof disabled auto-remediation.
type revertHarness struct {
	t                *testing.T
	root, base, path string
	loop             *Loop
	steps            *revertSteps
	report           *bytes.Buffer
	seq              int
}

// fileRed judges "unit" red while any of the named files exists in the checkout.
func fileRed(names ...string) func(context.Context, string, string) ([]HeavyCheck, error) {
	return func(_ context.Context, dir, only string) ([]HeavyCheck, error) {
		result := "pass"
		for _, name := range names {
			if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
				result = "fail"
			}
		}
		return []HeavyCheck{{CheckID: "unit", Result: result, Detail: "unit output: " + result, Reads: []string{"a", "b"}}}, nil
	}
}

func newRevertHarness(t *testing.T, judge func(context.Context, string, string) ([]HeavyCheck, error)) *revertHarness {
	t.Helper()
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	s, err := store.InitFixture(context.Background(), filepath.Join(scratchUnderDurable(t), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	path := s.Path()
	s.Close()
	steps := &revertSteps{heavyTestSteps: heavyTestSteps{judge: judge}, root: root, store: path, mu: &sync.Mutex{}, gated: &[]Candidate{}, returned: &[]string{}}
	report := &bytes.Buffer{}
	l := &Loop{gatePolicy: GatePolicy{LandingStrategy: "before-merge"}, cfg: LoopConfig{Root: root, Store: path, LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: report}}
	return &revertHarness{t: t, root: root, base: base, path: path, loop: l, steps: steps, report: report}
}

// land commits one file as a recorded landing of item.
func (h *revertHarness) land(item, name, content string) string {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.root, name), []byte(content), 0644); err != nil {
		h.t.Fatal(err)
	}
	heavyGit(h.t, h.root, "add", ".")
	heavyGit(h.t, h.root, "commit", "-qm", "feat: "+item)
	sha := heavyGit(h.t, h.root, "rev-parse", "HEAD")
	h.seq++
	if err := writeFixture(h.path, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO items(item_id,title,state,rank,updated_at) VALUES(?,?,?,?,0)`, item, item, StateInQueue, item); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ? AND state != ?`, StateLanded, item, StateLanded); err != nil {
			return err
		}
		return recordFixtureLanding(tx, item, "run-"+item, sha, h.seq)
	}); err != nil {
		h.t.Fatal(err)
	}
	return sha
}

func (h *revertHarness) proof() {
	h.t.Helper()
	tip := heavyGit(h.t, h.root, "rev-parse", TrunkRef)
	h.loop.heavyState.Attempted = ""
	if err := h.loop.startHeavy(context.Background(), tip); err != nil {
		h.t.Fatal(err)
	}
	h.loop.heavyState.WG.Wait()
}

func (h *revertHarness) query(q string, args ...any) []string {
	h.t.Helper()
	s, err := store.OpenRead(context.Background(), h.path)
	if err != nil {
		h.t.Fatal(err)
	}
	defer s.Close()
	var out []string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		rows, err := r.Query(q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				return err
			}
			out = append(out, v)
		}
		return rows.Err()
	}); err != nil {
		h.t.Fatal(err)
	}
	return out
}

func (h *revertHarness) reverts() []revertPayload {
	h.t.Helper()
	var out []revertPayload
	for _, raw := range h.query(`SELECT payload FROM events WHERE kind=? ORDER BY seq`, RevertKind) {
		var p revertPayload
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			h.t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

func (h *revertHarness) fixers() []string {
	return h.query(`SELECT item_id FROM items WHERE item_id LIKE 'fixer-main-%' ORDER BY item_id`)
}

func (h *revertHarness) replay() func(context.Context, string, string) (bool, error) {
	runner := HeavyRunner{
		Root:  h.root,
		Work:  filepath.Join(h.loop.cfg.LaneRoot, ".rolling", "worktree-revert-replay"),
		Trunk: TrunkRef,
		Judge: func(ctx context.Context, dir, only string) ([]HeavyCheck, error) {
			return h.steps.JudgeHeavy(ctx, dir, only)
		},
		WithWorktreeRegistryLock: withWorktreeRegistryLock,
		UnlockRegisteredWorktree: unlockRegisteredWorktree,
	}
	return func(ctx context.Context, sha, id string) (bool, error) {
		return runner.Replay(ctx, sha, id, "revert-check")
	}
}
func (h *revertHarness) fixerText(id string) string {
	return strings.Join(h.query(`SELECT text FROM item_criteria WHERE item_id=?`, id), "\n")
}

func awaitPipeDriver(t *testing.T, driverDone <-chan error, once, inFIFO, outFIFO string) {
	t.Helper()
	if _, err := os.Stat(once); err == nil {
		select {
		case err := <-driverDone:
			if err != nil {
				t.Fatalf("update-ref driver: %v", err)
			}
			return
		case <-time.After(hangGuard):
			releasePipeDriver(inFIFO, outFIFO)
			<-driverDone
			t.Fatal("update-ref driver did not finish after the armed checkout ran")
		}
	}
	releasePipeDriver(inFIFO, outFIFO)
	<-driverDone
	t.Fatal("armed checkout was never reached: the stand-in git never opened the update-ref pipe")
}

// releasePipeDriver opens the far ends of both pipes so a driver blocked in open returns,
// then closes them so the driver sees end of input and exits.
func releasePipeDriver(inFIFO, outFIFO string) {
	in, err := os.OpenFile(inFIFO, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return
	}
	defer in.Close()
	deadline := time.Now().Add(hangGuard)
	for time.Now().Before(deadline) {
		out, err := os.OpenFile(outFIFO, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err == nil {
			_ = out.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}
