package ciwatch

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

type linkedItemLanding struct {
	ItemID    string
	LandedSHA string
}

type ancestryResult struct {
	RepeatOfUnfixed    bool
	SupersededByCommit string
	SupersededByGreen  bool
	SupersedesFailure  bool
	RecurredAfterItem  string
}

func targetGitDir(root string, target settings.CITarget) string {
	if target.GitDir == "" {
		return root
	}
	if filepath.IsAbs(target.GitDir) {
		return target.GitDir
	}
	return filepath.Join(root, target.GitDir)
}

func isAncestor(ctx context.Context, gitDir, ancestorSHA, descendantSHA string) (bool, error) {
	ancestorSHA = strings.TrimSpace(ancestorSHA)
	descendantSHA = strings.TrimSpace(descendantSHA)
	if ancestorSHA == "" || descendantSHA == "" {
		return false, nil
	}
	if ancestorSHA == descendantSHA {
		return true, nil
	}
	if _, err, handled := heavy.RevParseFast(gitDir, "merge-base", "--is-ancestor", ancestorSHA, descendantSHA); handled {
		return err == nil, nil
	}
	cmd := exec.CommandContext(ctx, "git", "-C", gitDir, "merge-base", "--is-ancestor", ancestorSHA, descendantSHA)
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	if exitErr, ok := err.(*exec.ExitError); ok {
		// Exit 1 means not an ancestor; exit 128 can happen if an object is unknown/pruned.
		if exitErr.ExitCode() == 1 || exitErr.ExitCode() == 128 {
			return false, nil
		}
	}
	return false, fmt.Errorf("git merge-base --is-ancestor %s %s in %s: %w", ancestorSHA, descendantSHA, gitDir, err)
}

func decodeCIRunPayloads(events []event.Event) []CIRunPayload {
	out := make([]CIRunPayload, 0, len(events))
	for _, ev := range events {
		if ev.Kind != EventCIRun {
			continue
		}
		var p CIRunPayload
		if err := json.Unmarshal(ev.Payload, &p); err == nil {
			out = append(out, p)
		}
	}
	return out
}

func storeTableExists(r *store.Reader, name string) bool {
	var count int
	err := r.QueryRow(`SELECT COUNT(1) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&count)
	return err == nil && count > 0
}

func queryLinkedItemLandings(r *store.Reader, dedupKey string) ([]linkedItemLanding, error) {
	if dedupKey == "" || !storeTableExists(r, "request_words") || !storeTableExists(r, "landings") {
		return nil, nil
	}
	rows, err := r.Query(`
		SELECT rw.item_id, l.trunk_after
		FROM request_words rw
		JOIN landings l ON l.item_id = rw.item_id
		WHERE rw.dedup_key = ? AND l.result = 'landed' AND l.trunk_after != ''
		ORDER BY l.event_seq DESC, l.rowid DESC
	`, dedupKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []linkedItemLanding
	for rows.Next() {
		var item linkedItemLanding
		if err := rows.Scan(&item.ItemID, &item.LandedSHA); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func evaluateRunAncestry(
	ctx context.Context,
	gitDir string,
	commitSHA string,
	conclusion string,
	workflow string,
	sig string,
	preSupersededBy string,
	currentTip string,
	priorRuns []CIRunPayload,
	linkedLandings []linkedItemLanding,
) (ancestryResult, error) {
	res := ancestryResult{
		SupersededByCommit: preSupersededBy,
	}

	if conclusion == "cancelled" && res.SupersededByCommit == "" {
		if currentTip != "" && currentTip != commitSHA {
			anc, err := isAncestor(ctx, gitDir, commitSHA, currentTip)
			if err != nil {
				return ancestryResult{}, err
			}
			if anc {
				res.SupersededByCommit = currentTip
			}
		}
		if res.SupersededByCommit == "" {
			for i := len(priorRuns) - 1; i >= 0; i-- {
				pr := priorRuns[i]
				if pr.CommitSHA == "" || pr.CommitSHA == commitSHA {
					continue
				}
				anc, err := isAncestor(ctx, gitDir, commitSHA, pr.CommitSHA)
				if err != nil {
					return ancestryResult{}, err
				}
				if anc {
					res.SupersededByCommit = pr.CommitSHA
					break
				}
			}
		}
	}

	if conclusion == "success" {
		res.SupersedesFailure = true
		for _, pr := range priorRuns {
			if pr.Workflow != workflow || !isFailureConclusion(pr.Conclusion) || pr.CommitSHA == "" || pr.CommitSHA == commitSHA {
				continue
			}
			anc, err := isAncestor(ctx, gitDir, commitSHA, pr.CommitSHA)
			if err != nil {
				return ancestryResult{}, err
			}
			if anc {
				res.SupersedesFailure = false
				break
			}
		}
		return res, nil
	}

	if !isFailureConclusion(conclusion) {
		return res, nil
	}

	// Check if a newer commit on (target, workflow) already succeeded.
	for i := len(priorRuns) - 1; i >= 0; i-- {
		pr := priorRuns[i]
		if pr.Workflow != workflow || pr.Conclusion != "success" || pr.CommitSHA == "" || pr.CommitSHA == commitSHA {
			continue
		}
		anc, err := isAncestor(ctx, gitDir, commitSHA, pr.CommitSHA)
		if err != nil {
			return ancestryResult{}, err
		}
		if anc {
			res.SupersededByGreen = true
			if res.SupersededByCommit == "" {
				res.SupersededByCommit = pr.CommitSHA
			}
			break
		}
	}

	if sig == "" {
		return res, nil
	}

	// Check if a linked item for ci:<target>:<workflow>:<signature> has landed in ancestry.
	var matchedItem linkedItemLanding
	for _, ll := range linkedLandings {
		anc, err := isAncestor(ctx, gitDir, ll.LandedSHA, commitSHA)
		if err != nil {
			return ancestryResult{}, err
		}
		if anc {
			matchedItem = ll
			res.RecurredAfterItem = ll.ItemID
			break
		}
	}

	// Check if an ancestor commit failed with the same (target, workflow, signature)
	// since the last "success" (and since matchedItem.LandedSHA if any).
	for i := len(priorRuns) - 1; i >= 0; i-- {
		pr := priorRuns[i]
		if pr.Workflow != workflow || !isFailureConclusion(pr.Conclusion) || pr.FailureSignature != sig {
			continue
		}
		if pr.CommitSHA == "" || pr.CommitSHA == commitSHA {
			continue
		}
		anc, err := isAncestor(ctx, gitDir, pr.CommitSHA, commitSHA)
		if err != nil {
			return ancestryResult{}, err
		}
		if !anc {
			continue
		}

		// Verify no "success" on (target, workflow) lies between pr.CommitSHA and commitSHA.
		greenBetween := false
		for _, g := range priorRuns {
			if g.Workflow != workflow || g.Conclusion != "success" || g.CommitSHA == "" || g.CommitSHA == pr.CommitSHA {
				continue
			}
			prBeforeGreen, err := isAncestor(ctx, gitDir, pr.CommitSHA, g.CommitSHA)
			if err != nil {
				return ancestryResult{}, err
			}
			if !prBeforeGreen {
				continue
			}
			greenBeforeCommit, err := isAncestor(ctx, gitDir, g.CommitSHA, commitSHA)
			if err != nil {
				return ancestryResult{}, err
			}
			if greenBeforeCommit {
				greenBetween = true
				break
			}
		}
		if greenBetween {
			continue
		}

		// If a linked putative fix landed in ancestry, only suppress if pr itself
		// happened at or after that putative fix's landed_sha.
		if matchedItem.LandedSHA != "" {
			afterFix, err := isAncestor(ctx, gitDir, matchedItem.LandedSHA, pr.CommitSHA)
			if err != nil {
				return ancestryResult{}, err
			}
			if !afterFix {
				continue
			}
		}

		res.RepeatOfUnfixed = true
		break
	}

	return res, nil
}
