package drain

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/earlycut"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/docquestions"
	"github.com/mschulkind-oss/tillr/store"
)

// settleOwnerAnswers distinguishes publication from a ruling. An absent
// question needs positive evidence of compaction in the index's ledger;
// otherwise the operator must restore it.
func (l *Loop) settleOwnerAnswers(ctx context.Context, sha string) error {
	l.ownerAnswerMu.Lock()
	defer l.ownerAnswerMu.Unlock()
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var conflicts map[string]item.Conflict
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		all, err := readConflictsCached(r)
		if err != nil {
			return err
		}
		conflicts = make(map[string]item.Conflict)
		for id, c := range all {
			if c.QuestionRef == "" || c.Status != "question" {
				continue
			}
			_, ok, err := matchingRecoveryOwnerAnswer(r, c)
			if err != nil {
				return err
			}
			if ok {
				conflicts[id] = c
			}
		}
		return nil
	})
	s.Close()
	if err != nil {
		return err
	}
	if l.ownerAnswerBlobs == nil {
		l.ownerAnswerBlobs = make(map[string]string)
	}
	var committed QuestionSource
	var committedRoot string
	ids := make([]string, 0, len(conflicts))
	for id := range conflicts {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		c := conflicts[id]
		if c.QuestionRef == "" || c.Status != "question" {
			continue
		}
		file, id, _ := strings.Cut(c.QuestionRef, "#")
		blob, e := l.revParse(ctx, l.cfg.Root, sha+":"+file)
		if e != nil || blob == "" || l.ownerAnswerBlobs[c.ConflictID] == blob {
			continue
		}
		if committed == nil {
			tmp, e := os.MkdirTemp("", "tillr-owner-index-*")
			if e != nil {
				return e
			}
			defer os.RemoveAll(tmp)
			root := filepath.Join(tmp, "tree")
			if e := os.Mkdir(root, 0700); e != nil {
				return e
			}
			archive := filepath.Join(tmp, "tree.tar")
			if _, e := l.git(ctx, l.cfg.Root, "archive", "--format=tar", "--output="+archive, sha, "--", "*.md"); e != nil {
				return e
			}
			if out, e := exec.CommandContext(ctx, "tar", "-xf", archive, "-C", root).CombinedOutput(); e != nil {
				return fmt.Errorf("extract trunk archive: %w: %s", e, out)
			}
			committedRoot = root
			if len(l.cfg.QuestionsCmd) > 0 {
				committed = &VantageQuestions{Root: root, Command: l.cfg.QuestionsCmd, Context: ctx}
			} else {
				committed = docquestions.NewTreeQuestions(root)
			}
		}
		doc, e := committed.Document(file)
		if e != nil || !doc.Present {
			continue
		} // Planner reports unknown or missing; never answer on either.
		found, answered := false, false
		for _, q := range doc.Questions {
			if q.ID == id {
				found = true
				answered = q.State == QuestionAnswered
				break
			}
		}
		if !found {
			answered = slices.Contains(doc.LedgerIDs, id)
		}
		removedHead := ""
		if !found && !answered {
			if sha == c.QuestionHead {
				continue
			}
			removedHead = c.QuestionRemovedHead
			if removedHead == "" {
				removedHead = sha
			}
		}
		if !answered && removedHead == c.QuestionRemovedHead {
			l.ownerAnswerBlobs[c.ConflictID] = blob
			continue
		}
		var answerText string
		if answered {
			if rawDoc, readErr := os.ReadFile(filepath.Join(committedRoot, filepath.FromSlash(file))); readErr == nil {
				_, answerText, _ = extractVantageAnswer(rawDoc, id)
			}
		}
		var (
			mergedHead     string
			mergedConflict []string
			didMergeTakeIn bool
		)
		if answered && l.cfg.LaneRoot != "" {
			if target := l.ownerAnswerItemTarget(ctx, c); target != "" {
				var recordedHeads []string
				if c.ObjectorHeadSHA != "" {
					recordedHeads = append(recordedHeads, c.ObjectorHeadSHA)
				}
				if c.DesignBranchHeadSHA != "" && c.DesignBranchHeadSHA != c.ObjectorHeadSHA {
					recordedHeads = append(recordedHeads, c.DesignBranchHeadSHA)
				}
				if c.QuestionHead != "" && c.QuestionHead != sha {
					if err := l.ensureCommitInTarget(ctx, target, c.QuestionHead); err == nil {
						_, _ = earlycut.TakeInMerge(ctx, target, c.QuestionHead, recordedHeads)
					}
				}
				if err := l.ensureCommitInTarget(ctx, target, sha); err == nil {
					if mergeRes, mergeErr := earlycut.TakeInMerge(ctx, target, sha, recordedHeads); mergeErr == nil {
						if mergeRes.Outcome == earlycut.OutcomeMerged {
							if h, hErr := l.revParse(ctx, target, "HEAD"); hErr == nil && h != "" {
								mergedHead = h
								didMergeTakeIn = true
							}
						} else if mergeRes.Outcome == earlycut.OutcomeConflict {
							mergedConflict = mergeRes.ConflictPaths
						}
					}
				}
			}
		}
		// A moved trunk is refreshed on the next pass rather than joining its answer
		// to the revision whose index was just read.
		tip, e := l.revParse(ctx, l.cfg.Root, l.trunkRef())
		if e != nil {
			return e
		}
		if tip != sha {
			return nil
		}
		writer, e := store.Open(ctx, l.cfg.Store, true)
		if e != nil {
			return e
		}
		var landingAnswer *landingAnswerPublication
		e = writer.WriteTx(ctx, func(tx *store.Tx) error {
			current, e := item.ReadConflicts(tx.Reader())
			if e != nil {
				return e
			}
			latest := current[c.ItemID]
			if latest.ConflictID != c.ConflictID || latest.Status != c.Status || latest.QuestionRef != c.QuestionRef || latest.QuestionRunID != c.QuestionRunID || latest.QuestionHead != c.QuestionHead || latest.AnswerHead != c.AnswerHead || latest.QuestionRemovedHead != c.QuestionRemovedHead {
				return nil
			}
			var state string
			if e := tx.Reader().QueryRow(`SELECT state FROM items WHERE item_id=?`, c.ItemID).Scan(&state); e != nil {
				return e
			}
			if state != StateInQueue && state != StateBlocked {
				return nil
			} // An explicit disposition is not undone.
			latest.QuestionRemovedHead = removedHead
			if answered {
				ok, err := consumeRecoveryOwnerAnswer(tx, latest, sha, l.cfg.Now().UTC())
				if err != nil || !ok {
					return err
				}
				latest.AnswerHead = sha
				if answerText != "" {
					latest.AnswerDetail = answerText
				}
				if didMergeTakeIn {
					latest.LastTakeInSHA = sha
					if latest.DesignBranchHeadSHA != "" {
						latest.DesignBranchHeadSHA = mergedHead
					} else if latest.ObjectorHeadSHA != "" {
						latest.ObjectorHeadSHA = mergedHead
					}
				}
				if len(mergedConflict) > 0 {
					latest.Text += fmt.Sprintf("\n\nTake-in merge of %s conflicted on: %s.", shortSHA(sha), strings.Join(mergedConflict, ", "))
				}
				if latest.DesignBranchHeadSHA != "" && latest.DesignRunID != "" && latest.ObjectorHeadSHA != "" {
					latest.Status, latest.WaitingOn = "raised", "design"
					if answerText != "" {
						latest.Text += fmt.Sprintf("\n\nOwner answered %s at %s:\n%s\n\nFold this ruling into the design on the item branch before releasing build.", latest.QuestionRef, shortSHA(sha), answerText)
					} else {
						latest.Text += fmt.Sprintf("\n\nOwner answered %s at %s. Fold this ruling into the design on the item branch before releasing build.", latest.QuestionRef, shortSHA(sha))
					}
				} else {
					latest.Status, latest.WaitingOn = "answered", "build"
				}
			}
			if err := item.RecordConflict(tx, latest, l.cfg.Now().UTC()); err != nil {
				return err
			}
			if latest.Status == "answered" {
				obstacleCall, err := isObstacleCallRun(tx.Reader(), latest.RunID)
				if err != nil {
					return err
				}
				if obstacleCall {
					var err error
					landingAnswer, err = l.answerLandingRefusal(tx, Candidate{RunID: latest.RunID}, refusalPayload{Step: IdenticalRepeatPrefix, Detail: fmt.Sprintf("Owner answered %s at %s", latest.QuestionRef, sha)}, refusalEvidence{}, l.cfg.Now().UTC())
					return err
				}
			}
			return nil
		})
		writer.Close()
		if e != nil {
			return e
		}
		if e := publishLandingAnswer(landingAnswer); e != nil {
			return e
		}
		l.ownerAnswerBlobs[c.ConflictID] = blob
		switch {
		case answered:
			l.recordOwnerAnswerGraph(ctx, c.ItemID, answerText, didMergeTakeIn, mergedConflict)
			l.reportf("loop: %s owner answered %s at %s; conflict %s is answered\n", c.ItemID, c.QuestionRef, sha, c.ConflictID)
		case removedHead != "":
			l.reportf("loop: %s question %s was removed without a ruling at %s\n", c.ItemID, c.QuestionRef, sha)
		default:
			l.reportf("loop: %s question %s was restored at %s\n", c.ItemID, c.QuestionRef, sha)
		}
	}
	return nil
}

// recordOwnerAnswerGraph projects an answer committed on the trunk onto the item graph:
// the owner question ends `answered` with the answer text, and the take-in the answer
// triggered ends clean or in conflict, which leaves the objector's resume (row 13).
func (l *Loop) recordOwnerAnswerGraph(ctx context.Context, itemID, answer string, merged bool, conflicts []string) {
	w := l.graphWriter()
	if w.OwnerQuestionAnswered(ctx, itemID, "", answer) != nil {
		return
	}
	if merged || len(conflicts) > 0 {
		_ = w.TakeInDone(ctx, itemID, "", strings.Join(conflicts, ", "))
	}
}

func (l *Loop) ownerAnswerItemTarget(ctx context.Context, c item.Conflict) string {
	if l.cfg.ItemWorktrees {
		t := l.laneTarget(c.ItemID)
		if _, err := os.Stat(filepath.Join(t, ".git")); err == nil {
			return t
		}
		return ""
	}
	runID := c.DesignRunID
	if runID == "" {
		runID = c.RunID
	}
	if runID != "" && l.cfg.Store != "" {
		var laneID string
		_ = l.readStore(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT lane_id FROM runs WHERE run_id = ?`, runID).Scan(&laneID)
		})
		if laneID != "" {
			t := l.laneTarget(laneID)
			if _, err := os.Stat(filepath.Join(t, ".git")); err == nil {
				return t
			}
		}
	}
	return ""
}
