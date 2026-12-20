package drain

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// seededReceipt is one landings row a land program left behind before it answered exit 4.
type seededReceipt struct {
	kind, result, base, head string
	trunkAfter               *string
}

// receiptThenBusySteps is a lander whose store write failed with SQLITE_BUSY (exit 4) after
// it had recorded a landing receipt for the candidate. The receipt is what the store holds
// when the lander's answer is lost; the candidate's own head and base are what it binds.
type receiptThenBusySteps struct {
	dirtyPathSteps
	f        refusalLoopFixture
	receipt  func(c Candidate) *seededReceipt
	failure  func(c Candidate) error
	mu       sync.Mutex
	received Candidate
}

func (s *receiptThenBusySteps) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	s.lands++
	s.mu.Lock()
	s.received = c
	s.mu.Unlock()
	if r := s.receipt(c); r != nil {
		trunk := runGit(s.t, s.root, "rev-parse", "HEAD")
		trunkAfter := trunk
		if r.trunkAfter != nil {
			trunkAfter = *r.trunkAfter
		}
		fixtureWrite(s.t, s.f, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO landings (landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,kind) VALUES (?,?,?,'verdict',?,?,?,?,?,?)`,
				"landing-"+c.RunID, c.ItemID, c.RunID, r.result, r.base, r.head, trunk, trunkAfter, r.kind)
			return err
		})
	}
	if s.failure != nil {
		return LandOutcome{}, s.failure(c)
	}
	return LandOutcome{}, Externalf("the land program answered exit 4 for %s: store is busy", c.ItemID)
}

// A final landed receipt that names this candidate's run, head and base is durable proof the
// lander delivered it, so a lost answer closes the item rather than holding it as a land
// fault; a second land would spend the candidate again.
func TestALandExitAfterMatchingFinalReceiptClosesWithoutRelanding(t *testing.T) {
	emptyTrunk := ""
	cases := []struct {
		name       string
		receipt    func(c Candidate) *seededReceipt
		design     bool
		failure    func(c Candidate) error
		wantClosed bool
	}{
		{
			name: "matching final receipt with untyped sqlite busy",
			receipt: func(c Candidate) *seededReceipt {
				return &seededReceipt{kind: "final", result: "landed", base: c.BaseSHA, head: c.HeadSHA}
			},
			failure: func(Candidate) error {
				return errors.New("land harness: database is locked (5) (SQLITE_BUSY)")
			},
			wantClosed: true,
		},

		{
			name: "matching final landed receipt",
			receipt: func(c Candidate) *seededReceipt {
				return &seededReceipt{kind: "final", result: "landed", base: c.BaseSHA, head: c.HeadSHA}
			},
			wantClosed: true,
		},
		{
			name: "intermediate early landing receipt",
			receipt: func(c Candidate) *seededReceipt {
				return &seededReceipt{kind: "early", result: "landed", base: c.BaseSHA, head: c.HeadSHA}
			},
		},
		{
			name: "intermediate squash-conflict receipt",
			receipt: func(c Candidate) *seededReceipt {
				return &seededReceipt{kind: "final", result: "squash-conflict", base: c.BaseSHA, head: c.HeadSHA}
			},
		},
		{
			name: "receipt for another candidate head",
			receipt: func(c Candidate) *seededReceipt {
				return &seededReceipt{kind: "final", result: "landed", base: c.BaseSHA, head: "0000000000000000000000000000000000000000"}
			},
		},
		{
			name: "receipt for another candidate base",
			receipt: func(c Candidate) *seededReceipt {
				return &seededReceipt{kind: "final", result: "landed", base: "1111111111111111111111111111111111111111", head: c.HeadSHA}
			},
		},
		{
			name: "matching final landed receipt with empty trunk_after",
			receipt: func(c Candidate) *seededReceipt {
				return &seededReceipt{kind: "final", result: "landed", base: c.BaseSHA, head: c.HeadSHA, trunkAfter: &emptyTrunk}
			},
		},
		{
			name: "matching final landed receipt for design item",
			receipt: func(c Candidate) *seededReceipt {
				return &seededReceipt{kind: "final", result: "landed", base: c.BaseSHA, head: c.HeadSHA}
			},
			design:     true,
			wantClosed: true,
		},
		{
			name:    "no receipt",
			receipt: func(Candidate) *seededReceipt { return nil },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			l.cfg.Lanes = []string{"lane-1"}
			steps := &receiptThenBusySteps{dirtyPathSteps: dirtyPathSteps{t: t, root: f.root, store: f.storePath}, f: f, receipt: tc.receipt, failure: tc.failure}
			l.cfg.Steps = steps
			cand := historyCandidate(t, f, l, runGit(t, f.root, "rev-parse", "HEAD"))
			if tc.design {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(`UPDATE items SET kind = 'design', seat = 'design', intake_source = 'sync-design' WHERE item_id = 'item-a'`)
					return err
				})
				cand.Kind = "design"
				cand.IntakeSource = "sync-design"
				fixtureWrite(t, f, func(tx *store.Tx) error {
					return appendEffect(tx, candidateReadyKind, cand.RunID, cand, l.cfg.Now())
				})
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(`INSERT INTO comment_needs_help (help_item_id,design_item_id,document,question_id,kind,title,prompt,status) VALUES ('help-a','item-a','doc','q','comment','title','prompt','done')`)
					return err
				})
			}
			var result LoopResult
			historyPass(t, l, &result)
			if steps.lands != 1 {
				t.Fatalf("the land ran %d times, want once", steps.lands)
			}
			steps.mu.Lock()
			got := steps.received
			steps.mu.Unlock()
			if isDesignItemWithSource(got.Kind, got.IntakeSource, got.ItemID) != tc.design {
				t.Fatalf("isDesignItemWithSource(%q, %q, %q) = %v, want %v", got.Kind, got.IntakeSource, got.ItemID, !tc.design, tc.design)
			}
			if tc.design {
				fixtureRead(t, f, func(r *store.Reader) error {
					var status string
					if err := r.QueryRow(`SELECT status FROM comment_needs_help WHERE help_item_id = 'help-a'`).Scan(&status); err != nil {
						return err
					}
					if status != "consumed" {
						t.Fatalf("needs_help help-a status = %q, want %q after the design landing", status, "consumed")
					}
					return nil
				})
			}
			gotState := itemStateOf(t, f.storePath, "item-a")
			if tc.wantClosed {
				if gotState != StateLanded {
					t.Fatalf("item-a state = %q, want %q", gotState, StateLanded)
				}
				if result.Landed != 1 {
					t.Fatalf("result.Landed = %d, want 1", result.Landed)
				}
			} else {
				if gotState == StateLanded {
					t.Fatalf("item-a state = %q, want not %q", gotState, StateLanded)
				}
				if result.Landed != 0 {
					t.Fatalf("result.Landed = %d, want 0", result.Landed)
				}
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				faults, err := ReadItemFaults(r)
				if err != nil {
					return err
				}
				fault, held := faults["item-a"]
				if tc.wantClosed {
					if held {
						t.Fatalf("a durable final receipt was held as %q, want the item closed", fault.Reason)
					}
					return nil
				}
				if !held || fault.Reason != ReasonLandHarnessError {
					t.Fatalf("fault on item-a = (%v, %+v), want %q", held, fault, ReasonLandHarnessError)
				}
				return nil
			})
		})
	}
}
