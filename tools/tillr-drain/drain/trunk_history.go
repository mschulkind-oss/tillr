package drain

import (
	"context"
	"fmt"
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
				fromProve := false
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
				} else {
					absorb, err = l.proveRewrite(ctx, h.Lost, tip)
					if err != nil {
						return h, err
					}
					fromProve = true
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
				// Last, and only for a proof that came from the patch-ID pass with no repair
				// map: absorb commits the new tip already applies (design D-RQR1), then
				// hand-made commits their author amended.
				if fromProve && known == nil && !absorb.Proved() {
					if err := l.absorbAlreadyApplied(ctx, s, absorb, tip); err != nil {
						return h, err
					}
					if err := l.absorbAmended(ctx, s, absorb, tip); err != nil {
						return h, err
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
					// D-RQR2: a pointer off the new trunk has no proof for the tip. Delete it so
					// the after-merge run proves the tip, instead of carrying it.
					if len(absorb.AlreadyApplied)+len(absorb.Amended) > 0 && absorb.GreenOverride == "" && green != "" {
						ancestor, err := trunkAncestor(ctx, l.cfg.Root, green, tip)
						if err != nil {
							return h, err
						}
						if !ancestor {
							if _, err := l.git(ctx, l.cfg.Root, "update-ref", "-d", GreenRef, green); err != nil {
								return h, err
							}
							replacement = ""
						}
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
		l.pinOrphanedHeldCandidates(ctx, h.Observed)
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

// A trunk rewrite orphans a held candidate when the candidate's commit is outside the new
// trunk's ancestry and the candidate's fork point with the new trunk lay on a trunk history a
// recorded rewrite replaced. The predicate is on the candidate's own commit, not on whether
// its base is still on trunk: a sibling commit on a surviving base is the usual incident shape.

// trunkRewriteOldTips lists the trunk tips that recorded trunk rewrites replaced, from the
// absorbed rewrite rows and from a lost tip not yet absorbed.
func (l *Loop) trunkRewriteOldTips(ctx context.Context) ([]string, error) {
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var olds []string
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		h, err := readTrunkHistory(tx)
		if err != nil {
			return err
		}
		if h.Lost != "" {
			olds = append(olds, h.Lost)
		}
		var exists bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='trunk_rewrites')`).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return nil
		}
		rows, err := tx.Query(`SELECT old_sha FROM trunk_rewrites`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var old string
			if err := rows.Scan(&old); err != nil {
				return err
			}
			olds = append(olds, old)
		}
		return rows.Err()
	})
	return olds, err
}

// orphanedByRewrite reports whether head lies outside tip's ancestry because a recorded
// rewrite replaced a trunk that contained head's fork point with tip. A replaced tip whose
// object is no longer present is skipped rather than aborting the scan.
func (l *Loop) orphanedByRewrite(ctx context.Context, head, tip string) (bool, error) {
	if head == "" || tip == "" {
		return false, nil
	}
	onTrunk, err := trunkAncestor(ctx, l.cfg.Root, head, tip)
	if err != nil || onTrunk {
		return false, err
	}
	fork, err := l.git(ctx, l.cfg.Root, "merge-base", head, tip)
	fork = strings.TrimSpace(fork)
	if err != nil || fork == "" {
		return false, nil
	}
	olds, err := l.trunkRewriteOldTips(ctx)
	if err != nil {
		return false, err
	}
	for _, old := range olds {
		if old == "" || old == tip {
			continue
		}
		replaced, err := trunkAncestor(ctx, l.cfg.Root, old, tip)
		if err != nil || replaced {
			continue
		}
		onOld, err := trunkAncestor(ctx, l.cfg.Root, fork, old)
		if err != nil || !onOld {
			continue
		}
		return true, nil
	}
	return false, nil
}

// keepOrphanPin makes the run pin reach the candidate's recorded commit. A pin that already
// contains the candidate is left alone. A pin at an ancestor of the candidate moves forward.
// A pin that diverged from the candidate moves to <pin>-displaced rather than being dropped,
// so no commit it protected becomes unreachable. Nothing is restored, replayed or superseded.
func (l *Loop) keepOrphanPin(ctx context.Context, c Candidate) error {
	ref := pinRef(c.RunID)
	cur, err := l.git(ctx, l.cfg.Root, "rev-parse", "--verify", "--quiet", ref)
	cur = strings.TrimSpace(cur)
	if err == nil && cur != "" && cur != c.HeadSHA {
		if _, aerr := l.git(ctx, l.cfg.Root, "merge-base", "--is-ancestor", c.HeadSHA, cur); aerr == nil {
			return nil
		}
		if _, aerr := l.git(ctx, l.cfg.Root, "merge-base", "--is-ancestor", cur, c.HeadSHA); aerr != nil {
			if _, uerr := l.git(ctx, l.cfg.Root, "update-ref", ref+"-displaced", cur); uerr != nil {
				return uerr
			}
		}
	}
	return l.pinCandidateHead(ctx, c)
}

// orphanNote is the detail for a trunk-rewrite-orphaned candidate. It names the item, run,
// recorded candidate and pin ref, and a restore path that keeps the pinned commit.
func (l *Loop) orphanNote(c Candidate, tip string) string {
	return fmt.Sprintf("trunk rewrite orphaned candidate: item %s, run %s, recorded candidate %s is not on trunk %s; pin ref %s keeps it reachable. Restore it without superseding: git -C %s switch --detach %s, then tillr drain clear-fault. tillr drain retry naming the run supersedes the candidate instead",
		c.ItemID, c.RunID, c.HeadSHA, tip, pinRef(c.RunID), l.laneTarget(c.LaneID), c.HeadSHA)
}

// headMismatchDetail is the candidate-record-mismatch detail for a lane whose HEAD is not the
// recorded candidate. When a trunk rewrite orphaned the candidate it keeps the pin and names
// the non-destructive restore path.
func (l *Loop) headMismatchDetail(ctx context.Context, c Candidate, head string) string {
	detail := fmt.Sprintf("lane HEAD %s differs from recorded candidate %s", head, c.HeadSHA)
	tip, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	if err != nil || tip == "" {
		return detail
	}
	orphan, err := l.orphanedByRewrite(ctx, c.HeadSHA, tip)
	if err != nil || !orphan {
		return detail
	}
	if err := l.keepOrphanPin(ctx, c); err != nil {
		return detail + "; " + fmt.Sprintf("trunk rewrite orphaned candidate: item %s, run %s, recorded candidate %s; pin ref %s could not be kept: %v", c.ItemID, c.RunID, c.HeadSHA, pinRef(c.RunID), err)
	}
	return detail + "; " + l.orphanNote(c, tip)
}

// pinOrphanedHeldCandidates runs when trunk observation records a rewrite. Every held
// candidate the rewrite left outside trunk ancestry keeps its pin and is reported by item,
// run, recorded candidate and pin ref. Failures are reported, never fatal to observation.
func (l *Loop) pinOrphanedHeldCandidates(ctx context.Context, tip string) {
	if l == nil || l.nonLanding || tip == "" {
		return
	}
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return
	}
	var faults map[string]ItemFault
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		var err error
		faults, err = ReadItemFaults(tx)
		return err
	})
	r.Close()
	if err != nil {
		return
	}
	for _, f := range faults {
		if f.RunID == "" || f.HeadSHA == "" {
			continue
		}
		orphan, err := l.orphanedByRewrite(ctx, f.HeadSHA, tip)
		if err != nil || !orphan {
			continue
		}
		c := Candidate{ItemID: f.ItemID, RunID: f.RunID, LaneID: f.LaneID, HeadSHA: f.HeadSHA}
		if err := l.keepOrphanPin(ctx, c); err != nil {
			l.reportf("loop: trunk rewrite orphaned held candidate: item %s, run %s, recorded candidate %s; pin ref %s could not be kept: %v\n", c.ItemID, c.RunID, c.HeadSHA, pinRef(c.RunID), err)
			continue
		}
		l.reportf("loop: trunk rewrite orphaned held candidate: item %s, run %s, recorded candidate %s, pin ref %s; trunk now %s\n", c.ItemID, c.RunID, c.HeadSHA, pinRef(c.RunID), tip)
	}
}
