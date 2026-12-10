package drain

import (
	"context"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	boundaryPkg "github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/store"
)

// ReasonTrunkRewritten holds landings until the trunk contains its lost history again.
const ReasonTrunkRewritten = fixer.ReasonTrunkRewritten
const observedTrunkRef = fixer.ObservedTrunkRef
const lostTrunkRef = fixer.LostTrunkRef
const trunkHistoryDDL = fixer.TrunkHistoryDDL

var errTrunkRewritten = fixer.ErrTrunkRewritten

type trunkHistory = fixer.TrunkHistory

func readTrunkHistory(r *store.Reader) (trunkHistory, error) {
	return fixer.ReadTrunkHistory(r)
}

func trunkAncestor(ctx context.Context, root, old, tip string) (bool, error) {
	ok, err := fixer.TrunkAncestor(ctx, root, old, tip)
	return ok, wrapFixerError(err)
}

// Every pass persists observation before it considers candidates. Landing workers
// recheck the read snapshot in the write transaction so replacing a loop cannot
// forget a candidate-free rewrite. Git work finishes before that transaction.
// expected additionally preserves a rewrite the lander caught under its lock.
func (l *Loop) observeTrunk(ctx context.Context, expected string) (trunkHistory, error) {
	return l.observeTrunkWith(ctx, expected, nil)
}

// observeTrunkWith uses the pairs built by the replay under land.lock only if
// ordinary rewrite matching cannot explain the lost history.
func (l *Loop) observeTrunkWith(ctx context.Context, expected string, known *rewriteAbsorption) (trunkHistory, error) {
	if l.nonLanding {
		return trunkHistory{}, nil
	}
	registerRewriteStore(l.cfg.Root, l.cfg.Store)
	l.trunkState.Observe.Lock()
	defer l.trunkState.Observe.Unlock()
	ready := l.trunkState.Pinned()
	if ready && known == nil {
		// Commit ancestry is immutable. An unchanged observed tip cannot restore
		// a lost tip or introduce a rewrite. Do not migrate or take the writer
		// lock merely to record the same row again while runs write their records.
		r, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			return trunkHistory{}, err
		}
		var h trunkHistory
		err = r.ReadTx(ctx, func(tx *store.Reader) error { var err error; h, err = readTrunkHistory(tx); return err })
		r.Close()
		if err != nil {
			return trunkHistory{}, err
		}
		tip, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
		if err != nil {
			return trunkHistory{}, err
		}
		if h.Observed == tip && (expected == "" || expected == tip) {
			return h, nil
		}
	}
	// The lander also writes these refs and this row. Its existing repository
	// lock serializes the whole observation across processes, without holding
	// the SQLite writer during Git work. Keep the unchanged-tip path lock-free.
	release, err := l.lockTrunkHistory(ctx)
	if err != nil {
		return trunkHistory{}, err
	}
	defer release()
	return l.observeTrunkLocked(ctx, expected, known)
}

// observeTrunkLocked persists trunk history while the caller holds land.lock.
func (l *Loop) observeTrunkLocked(ctx context.Context, expected string, known *rewriteAbsorption) (trunkHistory, error) {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return trunkHistory{}, err
	}
	defer s.Close()
	var h trunkHistory
	for {
		var absorb *rewriteAbsorption
		err = s.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			h, err = readTrunkHistory(r)
			return err
		})
		if err != nil {
			return h, err
		}
		before := h
		var tip string
		tip, err = l.revParse(ctx, l.cfg.Root, l.trunkRef())
		if err != nil {
			return h, err
		}
		if h.Lost == "" {
			for _, old := range []string{h.Observed, expected} {
				if old == "" {
					continue
				}
				ancestor, err := trunkAncestor(ctx, l.cfg.Root, old, tip)
				if err != nil {
					return h, err
				}
				if !ancestor {
					h.Lost = old
					break
				}
			}
		}
		if h.Lost != "" {
			restored, err := trunkAncestor(ctx, l.cfg.Root, h.Lost, tip)
			if err != nil {
				return h, err
			}
			if !restored {
				t, err := land.OpenTrunk(l.cfg.Root)
				if err != nil {
					return h, err
				}
				t.SetContext(ctx)
				var mapped map[string]string
				var same bool
				// A repair just published under this lock knows every pair, even
				// where patch matching could find a different equivalent commit.
				exactReplay := known != nil && known.GreenOverride != "" && known.Lost == h.Lost && known.Tip == tip
				if !exactReplay {
					mapped, same, err = t.IdentityRewrite(h.Lost, tip)
					if err != nil {
						return h, err
					}
				}
				if exactReplay {
					absorb = known
				} else if same {
					absorb = &rewriteAbsorption{Lost: h.Lost, Tip: tip, Pairs: map[string]string{}, Evidence: "each replaced commit has the same tree and message; only authorship or dates differ"}
					for old, now := range mapped {
						if old != now {
							absorb.Pairs[old] = now
							absorb.Order = append(absorb.Order, old)
						}
					}
					sort.Strings(absorb.Order)
				} else if absorb, err = l.proveRewrite(ctx, h.Lost, tip); err != nil {
					return h, err
				}
				if !absorb.Proved() {
					if _, err := l.absorbRoutineDivergence(ctx, s, h.Lost, tip, absorb); err != nil {
						return h, err
					}
				}
				acceptedTip := h.Lost
				if !absorb.Proved() && known != nil {
					// The tip may have advanced since the replay released land.lock.
					// Use its map only if it still covers the entire lost range.
					covers := known.Pairs[h.Lost] != ""
					for _, old := range absorb.Order {
						covers = covers && known.Pairs[old] != ""
					}
					if covers {
						onTrunk, err := trunkAncestor(ctx, l.cfg.Root, known.Tip, tip)
						if err != nil {
							return h, err
						}
						if onTrunk {
							acceptedTip = known.Lost
							adopted := *known
							adopted.Lost, adopted.Tip = h.Lost, tip
							absorb = &adopted
						}
					}
				}
				if absorb.Proved() {
					// Carry green to its replacement before clearing the lost-history hold.
					green, err := l.git(ctx, l.cfg.Root, "for-each-ref", "--format=%(objectname)", GreenRef)
					if err != nil {
						return h, err
					}
					green = strings.TrimSpace(green)
					replacement := absorb.Pairs[green]
					if absorb.GreenOverride != "" {
						replacement = absorb.GreenOverride
					}
					if green != "" && replacement != "" && replacement != green {
						if _, err := l.git(ctx, l.cfg.Root, "update-ref", GreenRef, replacement, green); err != nil {
							return h, err
						}
					}
					markers, err := l.git(ctx, l.cfg.Root, "for-each-ref", "--format=%(refname) %(objectname)", land.LandedRefPrefix)
					if err != nil {
						return h, err
					}
					for _, line := range strings.Split(markers, "\n") {
						f := strings.Fields(line)
						if len(f) != 2 {
							continue
						}
						if replacement := absorb.Pairs[f[1]]; replacement != "" {
							if _, err := l.git(ctx, l.cfg.Root, "update-ref", f[0], replacement, f[1]); err != nil {
								return h, err
							}
						}
					}
					// Keep the replaced history readable once the lost ref goes.
					if _, err := l.git(ctx, l.cfg.Root, "update-ref", acceptedTrunkPrefix+acceptedTip, acceptedTip); err != nil {
						return h, err
					}
					restored = true
				}
			}
			if restored {
				h.Lost = ""
			}
		}
		h.Observed = tip
		// Ref updates precede the row. On a rewrite pin the lost commit before
		// replacing the observed ref; on restoration it remains reachable from
		// the new observed tip. A crash cannot leave a stored tip collectible.
		if h.Lost != "" {
			if _, err := l.git(ctx, l.cfg.Root, "update-ref", lostTrunkRef, h.Lost); err != nil {
				return h, err
			}
		}
		if obsOut, obsErr, obsHandled := boundaryPkg.RevParseFast(l.cfg.Root, "rev-parse", "--verify", "--quiet", observedTrunkRef); !obsHandled || obsErr != nil || strings.TrimSpace(obsOut) != tip {
			if _, err := l.git(ctx, l.cfg.Root, "update-ref", observedTrunkRef, tip); err != nil {
				return h, err
			}
		}
		if h.Lost == "" {
			if _, lostErr, lostHandled := boundaryPkg.RevParseFast(l.cfg.Root, "rev-parse", "--verify", "--quiet", lostTrunkRef); !lostHandled || lostErr == nil {
				if _, err := l.git(ctx, l.cfg.Root, "update-ref", "-d", lostTrunkRef); err != nil {
					return h, err
				}
			}
		}
		// Git and ref pins are complete before acquiring the SQLite writer.
		// Recheck the read snapshot under that lock: a replacement observer
		// must not have its history overwritten by this observation.
		changed := false
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			current, err := readTrunkHistory(tx.Reader())
			if err != nil {
				return err
			}
			if current != before {
				changed = true
				return nil
			}
			if absorb != nil {
				if err := absorb.Record(tx, l.cfg.Now()); err != nil {
					return err
				}
			}
			_, err = tx.Exec(`INSERT INTO trunk_history(id,observed_tip,lost_tip) VALUES(1,?,?) ON CONFLICT(id) DO UPDATE SET observed_tip=excluded.observed_tip,lost_tip=excluded.lost_tip`, h.Observed, h.Lost)
			return err
		})
		if err != nil || !changed {
			break
		}
		if err := ctx.Err(); err != nil {
			return h, err
		}
	}
	if err == nil {
		l.trunkState.MarkPinned()
	}
	return h, err
}

func (l *Loop) holdRewrite(ctx context.Context, c Candidate, h trunkHistory) error {
	// Check in a read transaction first so repeated identical trunk-rewritten
	// holds do not open a writer transaction or flood WAL/logs.
	sr, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var alreadyHeld bool
	err = sr.ReadTx(ctx, func(r *store.Reader) error {
		if err := refuseTerminalItem(r, c.ItemID, "trunk-rewritten"); err != nil {
			return err
		}
		same, _, err := latestHoldMatches(r, c.ItemID, rewriteReason(r, h))
		if err != nil {
			return err
		}
		alreadyHeld = same
		return nil
	})
	sr.Close()
	if err != nil {
		return err
	}
	if alreadyHeld {
		return errTrunkRewritten
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	wrote := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), c.ItemID, "trunk-rewritten"); err != nil {
			return err
		}
		reason := rewriteReason(tx.Reader(), h)
		same, _, err := latestHoldMatches(tx.Reader(), c.ItemID, reason)
		if err != nil {
			return err
		}
		if same {
			return nil
		}
		d := Decision{ItemID: c.ItemID, LaneID: c.LaneID, RunRequest: c.Request, Seat: c.Seat, From: "candidate", Action: ActionHold, Reason: reason, PassID: c.TickID}
		identifyDecision(&d)
		wrote = true
		return recordDirtyDecision(tx, d, l.cfg.Now().UTC())
	})
	if err != nil {
		return err
	}
	if wrote {
		l.reportf("loop: holding %s (%s); restore the trunk's history\n", c.ItemID, h.Reason())
	}
	return errTrunkRewritten
}
