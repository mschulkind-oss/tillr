package drain

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/reviewcheck"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// leaseClaimingSteps exercises the real run.ClaimLease and run.Apply SQLite
// paths for post-gate review reader sessions without spawning a subprocess.
type leaseClaimingSteps struct {
	recordingSteps
	storePath string
	root      string
	now       func() time.Time

	mu       sync.Mutex
	calls    int
	claimErr []error
	// verdict returns the JSON payload to write for req (empty skips writing).
	verdict func(req run.Request, call int) string
}

func (s *leaseClaimingSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	at := s.now().UTC()
	db, err := store.Open(ctx, s.storePath, true)
	if err != nil {
		return run.Record{}, "", err
	}
	defer db.Close()

	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := run.ClaimLease(ctx, tx, req, req.LaneID, at)
		return err
	}); err != nil {
		s.mu.Lock()
		s.claimErr = append(s.claimErr, err)
		s.mu.Unlock()
		return run.Record{}, "", err
	}

	s.mu.Lock()
	s.calls++
	call := s.calls
	s.mu.Unlock()

	if s.verdict != nil {
		if body := s.verdict(req, call); body != "" {
			verdictPath := filepath.Join(nodeOutputsDir(s.root, req.RunID), postGateVerdictFile)
			if err := os.MkdirAll(filepath.Dir(verdictPath), 0o755); err != nil {
				return run.Record{}, "", err
			}
			if err := os.WriteFile(verdictPath, []byte(body), 0o644); err != nil {
				return run.Record{}, "", err
			}
		}
	}

	exitCode := 0
	rec := run.Record{
		RunID:      req.RunID,
		ItemID:     req.ItemID,
		LaneID:     req.LaneID,
		Backend:    req.Backend,
		Seat:       req.Seat,
		Node:       req.Node,
		State:      run.StateExited,
		ExitCode:   &exitCode,
		StartedAt:  at.Format(time.RFC3339Nano),
		FinishedAt: at.Add(time.Second).Format(time.RFC3339Nano),
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return run.Record{}, "", err
	}
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := run.Apply(ctx, tx, record.Envelope{
			RecordVersion: 1,
			Kind:          run.RecordKind,
			ID:            rec.RunID,
			CreatedAt:     at.Add(time.Second),
			Payload:       raw,
		})
		return err
	}); err != nil {
		return run.Record{}, "", err
	}
	return rec, "", nil
}

func readLaneLease(t *testing.T, f refusalLoopFixture, laneID string) (state, runID string) {
	t.Helper()
	fixtureRead(t, f, func(r *store.Reader) error {
		var rid *string
		if err := r.QueryRow(`SELECT state, run_id FROM lanes WHERE lane_id=?`, laneID).Scan(&state, &rid); err != nil {
			return err
		}
		if rid != nil {
			runID = *rid
		}
		return nil
	})
	return state, runID
}

func leaseLaneForTest(t *testing.T, storePath, laneID, runID string, at time.Time) {
	t.Helper()
	db, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := run.LeaseLane(tx, laneID, runID, nil, at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPostGateReviewLeaseHandoff(t *testing.T) {
	ctx := context.Background()

	policy := &Policy{
		DefaultBackend: "fixture",
		Backends:       map[string]Backend{"fixture": {Adapter: "fixture"}},
		Seats: map[string]string{
			reviewcheck.ReaderCompliance: "fixture",
			reviewcheck.ReaderReview:     "fixture",
		},
	}

	t.Run("concurrent readers succeed when candidate lane is leased to c.RunID and restore lease", func(t *testing.T) {
		p := newPGFixture(t, "item-a")
		head := p.commit(t, "add note", map[string]string{"notes/a.txt": "clean\n"})
		c := p.candidate("item-a", "run-item-a-1", p.base, head)

		steps := &leaseClaimingSteps{
			storePath: p.l.cfg.Store,
			root:      p.l.cfg.Root,
			now:       p.l.cfg.Now,
			verdict: func(req run.Request, _ int) string {
				if req.Seat == reviewcheck.ReaderCompliance {
					return pgCompliancePass
				}
				return pgLandingPass("notes/a.txt")
			},
		}
		p.l.cfg.Steps = steps
		p.l.cfg.Policy = policy
		p.l.cfg.PostGateReaders = nil

		// Candidate examination leases the lane to c.RunID before post-gate review runs.
		leaseLaneForTest(t, p.l.cfg.Store, c.LaneID, c.RunID, p.l.cfg.Now().UTC())

		advance, err := p.l.postGateReview(ctx, c, &LoopResult{})
		if err != nil {
			t.Fatalf("postGateReview error: %v", err)
		}
		if !advance {
			t.Fatalf("postGateReview advance = false, want true (claim errors: %v)", steps.claimErr)
		}
		if len(steps.claimErr) != 0 {
			t.Fatalf("unexpected ClaimLease errors: %v", steps.claimErr)
		}
		if steps.calls != 2 {
			t.Fatalf("reader calls = %d, want 2 (compliance + landing)", steps.calls)
		}
		state, owner := readLaneLease(t, p.f, c.LaneID)
		if state != run.LaneStateLeased || owner != c.RunID {
			t.Fatalf("lane after postGateReview = (%q, %q), want (%q, %q)", state, owner, run.LaneStateLeased, c.RunID)
		}
	})

	t.Run("fresh-session retry succeeds after first reader round settles and restores lease", func(t *testing.T) {
		p := newPGFixture(t, "item-a")
		head := p.commit(t, "add note", map[string]string{"notes/a.txt": "clean\n"})
		c := p.candidate("item-a", "run-item-a-2", p.base, head)

		var mu sync.Mutex
		compAttempts := 0
		steps := &leaseClaimingSteps{
			storePath: p.l.cfg.Store,
			root:      p.l.cfg.Root,
			now:       p.l.cfg.Now,
			verdict: func(req run.Request, _ int) string {
				if req.Seat == reviewcheck.ReaderCompliance {
					mu.Lock()
					compAttempts++
					n := compAttempts
					mu.Unlock()
					if n == 1 {
						return "{malformed"
					}
					return pgCompliancePass
				}
				return pgLandingPass("notes/a.txt")
			},
		}
		p.l.cfg.Steps = steps
		p.l.cfg.Policy = policy
		p.l.cfg.PostGateReaders = nil

		leaseLaneForTest(t, p.l.cfg.Store, c.LaneID, c.RunID, p.l.cfg.Now().UTC())

		advance, err := p.l.postGateReview(ctx, c, &LoopResult{})
		if err != nil {
			t.Fatalf("postGateReview error: %v", err)
		}
		if !advance {
			t.Fatalf("postGateReview advance = false, want true (claim errors: %v)", steps.claimErr)
		}
		if steps.calls != 3 {
			t.Fatalf("reader calls = %d, want 3 (2 initial + 1 retry)", steps.calls)
		}
		state, owner := readLaneLease(t, p.f, c.LaneID)
		if state != run.LaneStateLeased || owner != c.RunID {
			t.Fatalf("lane after retry = (%q, %q), want (%q, %q)", state, owner, run.LaneStateLeased, c.RunID)
		}
	})

	t.Run("does not steal lane leased to an unrelated run", func(t *testing.T) {
		p := newPGFixture(t, "item-a")
		head := p.commit(t, "add note", map[string]string{"notes/a.txt": "clean\n"})
		c := p.candidate("item-a", "run-item-a-3", p.base, head)

		steps := &leaseClaimingSteps{
			storePath: p.l.cfg.Store,
			root:      p.l.cfg.Root,
			now:       p.l.cfg.Now,
			verdict: func(req run.Request, _ int) string {
				if req.Seat == reviewcheck.ReaderCompliance {
					return pgCompliancePass
				}
				return pgLandingPass("notes/a.txt")
			},
		}
		p.l.cfg.Steps = steps
		p.l.cfg.Policy = policy
		p.l.cfg.PostGateReaders = nil

		// Unrelated run holds the lane; postGateReview must not steal it.
		leaseLaneForTest(t, p.l.cfg.Store, c.LaneID, "other-run", p.l.cfg.Now().UTC())

		advance, err := p.l.postGateReview(ctx, c, &LoopResult{})
		if err != nil {
			t.Fatalf("postGateReview error: %v", err)
		}
		if advance {
			t.Fatalf("postGateReview advance = true, want false when lane is leased to another run")
		}
		state, owner := readLaneLease(t, p.f, c.LaneID)
		if state != run.LaneStateLeased || owner != "other-run" {
			t.Fatalf("lane = (%q, %q), want (%q, %q)", state, owner, run.LaneStateLeased, "other-run")
		}
	})
}

func TestPostGateReaderStagedBriefsPassPreflight(t *testing.T) {
	ctx := context.Background()
	preflight, err := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends", "preflight.sh"))
	if err != nil {
		t.Fatal(err)
	}

	p := newPGFixture(t, "item-a")
	head := p.commit(t, "add note", map[string]string{"notes/a.txt": "clean\n"})
	c := p.candidate("item-a", "run-item-a-preflight", p.base, head)

	policy := &Policy{
		DefaultBackend: "fixture",
		Backends:       map[string]Backend{"fixture": {Adapter: "fixture"}},
		Seats: map[string]string{
			reviewcheck.ReaderCompliance: "fixture",
			reviewcheck.ReaderReview:     "fixture",
		},
	}

	var mu sync.Mutex
	var checked []string
	steps := &leaseClaimingSteps{
		storePath: p.l.cfg.Store,
		root:      p.l.cfg.Root,
		now:       p.l.cfg.Now,
		verdict: func(req run.Request, _ int) string {
			var briefPath string
			for i := 0; i+1 < len(req.Command); i++ {
				if req.Command[i] == "--brief" {
					briefPath = req.Command[i+1]
					break
				}
			}
			if briefPath == "" {
				t.Errorf("reader request %s missing --brief flag", req.RunID)
				return ""
			}
			kindBytes, err := os.ReadFile(filepath.Join(filepath.Dir(briefPath), "brief-kind"))
			if err != nil || string(kindBytes) != "post-gate-reader\n" {
				t.Errorf("reader %s brief-kind = (%q, %v), want %q", req.RunID, string(kindBytes), err, "post-gate-reader\n")
			}
			cmd := exec.Command("sh", "-c", `. "$1"; PROG=run-pi; preflight_brief "$2"`, "test", preflight, briefPath)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("preflight_brief rejected staged post-gate reader brief %s: %v: %s", briefPath, err, out)
			}
			if !strings.HasPrefix(req.Node, "post-gate-") || req.Node != req.NodeID {
				t.Errorf("reader %s node = (%q, %q), want matching post-gate-* node and node_id", req.RunID, req.Node, req.NodeID)
			}
			mu.Lock()
			checked = append(checked, req.Seat)
			mu.Unlock()
			if req.Seat == reviewcheck.ReaderCompliance {
				return pgCompliancePass
			}
			return pgLandingPass("notes/a.txt")
		},
	}
	p.l.cfg.Steps = steps
	p.l.cfg.Policy = policy
	p.l.cfg.PostGateReaders = nil

	leaseLaneForTest(t, p.l.cfg.Store, c.LaneID, c.RunID, p.l.cfg.Now().UTC())

	advance, err := p.l.postGateReview(ctx, c, &LoopResult{})
	if err != nil {
		t.Fatalf("postGateReview error: %v", err)
	}
	if !advance {
		t.Fatalf("postGateReview advance = false, want true")
	}
	if len(checked) != 2 {
		t.Fatalf("checked %d reader briefs (%v), want 2", len(checked), checked)
	}
}
