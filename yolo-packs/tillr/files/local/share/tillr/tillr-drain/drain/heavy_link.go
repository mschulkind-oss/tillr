package drain

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/mechanicjob"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

type trunkFailureLinked struct {
	ItemID      string `json:"item_id"`
	RedSHA      string `json:"red_sha"`
	CheckID     string `json:"check_id"`
	MatchedName string `json:"matched_name"`
	Detail      string `json:"detail,omitempty"`
	LogRef      string `json:"log_ref,omitempty"`
}

// heavyCheckTestNames returns the failing test names a matching open item's
// title, criteria, prose, or words might name for a failing heavy check.
func heavyCheckTestNames(check HeavyCheck) []string {
	seen := map[string]bool{}
	var out []string
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		out = append(out, name)
	}
	if strings.HasPrefix(check.CheckID, goTestPrefix) {
		parts := strings.SplitN(strings.TrimPrefix(check.CheckID, goTestPrefix), ":", 3)
		if len(parts) == 3 && parts[2] != "" {
			add(parts[2])
			if root := testRootName(parts[2]); root != parts[2] {
				add(root)
			}
		}
		return out
	}
	logRef := check.LogPath
	if logRef == "" {
		logRef = check.LogRef
	}
	if logRef != "" {
		if found, ok := failingTestsFromLog(logRef); ok {
			for _, name := range collapseSingleTest(found) {
				add(name)
			}
		}
	}
	return out
}

// itemExplicitlyLinksCheck reports whether an open item has an explicit fixer
// link to checkID (a flaky-<check-id> item or a Disabled test: <checkID>
// selector line in its criteria), rather than a substring mention in prose.
func itemExplicitlyLinksCheck(itemID string, criteria []string, checkID string) bool {
	if checkID == "" {
		return false
	}
	flakyBase := FlakyRepairBaseID(checkID)
	if itemID == flakyBase || strings.HasPrefix(itemID, flakyBase+"-") {
		return true
	}
	for _, c := range criteria {
		if mechanicjob.Covers(c, checkID) {
			return true
		}
	}
	return false
}

type skippedCheckLink struct {
	ItemID      string
	MatchedName string
	Why         string
}

func itemCanProgressOnItsOwn(row WhyRow, policy *Policy) (bool, string) {
	if row.Reason == whyDispatchDeclined {
		return false, collapseSingleLine(row.Why)
	}
	if row.Position == "running" || row.Position == "candidate" || row.Position == "queued" {
		return true, ""
	}
	if policy == nil && row.Reason == ReasonNoPolicy {
		return true, ""
	}
	if row.State == StateInProgress && row.Reason == ReasonNotReady {
		return true, ""
	}
	why := collapseSingleLine(row.Why)
	if why == "" {
		why = row.Reason
	}
	if why == "" {
		why = row.State
	}
	return false, why
}

// findOpenCheckFixer searches open non-fixer items in queue order for one that
// has an explicit fixer link to checkID or whose title, words, criteria, or
// prose names any of searchNames as the failing test it fixes, and that can
// make progress on its own (running, a candidate, or dispatchable). Matching
// items that are held or blocked are skipped and returned so the caller can log
// why their link did not count. When firstInQueueOnly is true, only the first
// active item in queue order (in-queue or in-progress) is checked.
func (l *Loop) findOpenCheckFixer(ctx context.Context, checkID string, searchNames []string, firstInQueueOnly bool) (string, string, []skippedCheckLink, error) {
	checkID = strings.TrimSpace(checkID)
	if (len(searchNames) == 0 && checkID == "") || l.cfg.Store == "" {
		return "", "", nil, nil
	}
	var foundID, foundName string
	var skipped []skippedCheckLink
	now := time.Now().UTC()
	if l.cfg.Now != nil {
		now = l.cfg.Now().UTC()
	}
	policy := l.currentPolicy()
	questions := l.concurrentQuestions(ctx)
	var lanesPtr *[]string
	if len(l.cfg.Lanes) > 0 {
		lanes := append([]string(nil), l.cfg.Lanes...)
		lanesPtr = &lanes
	}
	err := l.readStore(ctx, func(r *store.Reader) error {
		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		rows, err := r.Query(`SELECT item_id, title, state, COALESCE(prose, '') FROM items ORDER BY COALESCE(rank, '') = '', COALESCE(rank, ''), item_id`)
		if err != nil {
			return err
		}
		type openRow struct {
			id, title, state, prose string
		}
		var open []openRow
		for rows.Next() {
			var row openRow
			if err := rows.Scan(&row.id, &row.title, &row.state, &row.prose); err != nil {
				rows.Close()
				return err
			}
			if IsTrunkFixer(row.id) {
				continue
			}
			if row.state == "not-started" || finishedState(declared.Parsed, row.state) || closedState(declared.Parsed, row.state) {
				continue
			}
			if firstInQueueOnly {
				if row.state != StateInQueue && row.state != StateInProgress {
					continue
				}
				open = append(open, row)
				break
			}
			open = append(open, row)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		var whyByID map[string]WhyRow
		for _, row := range open {
			criteria, err := readItemCriteriaTexts(r, row.id)
			if err != nil {
				return err
			}
			words, err := item.RequestWords(r, row.id)
			if err != nil {
				return err
			}
			matchedName := ""
			if itemExplicitlyLinksCheck(row.id, criteria, checkID) {
				matchedName = checkID
			} else {
				for _, name := range searchNames {
					if itemFixesTest(row.title, criteria, row.prose, string(words), name) {
						matchedName = name
						break
					}
				}
			}
			if matchedName == "" {
				continue
			}
			if whyByID == nil {
				tick := Pass{
					Now:            now.Format(time.RFC3339Nano),
					AvailableLanes: lanesPtr,
					ItemWorktrees:  l.cfg.ItemWorktrees,
					StorePath:      l.cfg.Store,
				}
				answer, whyErr := Why(r, tick, policy, questions)
				if whyErr != nil {
					return whyErr
				}
				whyByID = make(map[string]WhyRow, len(answer.Rows))
				for _, wr := range answer.Rows {
					whyByID[wr.ItemID] = wr
				}
			}
			if wr, ok := whyByID[row.id]; ok {
				if canProgress, why := itemCanProgressOnItsOwn(wr, policy); !canProgress {
					skipped = append(skipped, skippedCheckLink{
						ItemID:      row.id,
						MatchedName: matchedName,
						Why:         why,
					})
					continue
				}
			}
			foundID, foundName = row.id, matchedName
			return nil
		}
		return nil
	})
	return foundID, foundName, skipped, err
}

// linkMatchingOpenFixers links trunk proof failures to any open item that
// has an explicit fixer link to the check or already names that check's failing
// test as the thing it fixes, recording the link on the item instead of filing
// a new trunk fixer, provided the item can make progress on its own (running, a
// candidate, or dispatchable). When a check has a single red commit, only the
// open item first in the queue is considered.
func (l *Loop) linkMatchingOpenFixers(ctx context.Context, sha string, checks []HeavyCheck) ([]HeavyCheck, error) {
	var remaining []HeavyCheck
	var linked []trunkFailureLinked
	var skippedLogs []string
	for _, check := range checks {
		searchNames := heavyCheckTestNames(check)
		firstInQueueOnly := check.FirstRedLanding != ""
		itemID, matchedName, skipped, err := l.findOpenCheckFixer(ctx, check.CheckID, searchNames, firstInQueueOnly)
		if err != nil {
			return nil, err
		}
		for _, s := range skipped {
			if itemID == "" {
				skippedLogs = append(skippedLogs, fmt.Sprintf("loop: heavy %s at %s matched open item %s (matches %s), link did not count (%s); filing fixer\n",
					check.CheckID, shortSHA(sha), s.ItemID, s.MatchedName, s.Why))
			} else {
				skippedLogs = append(skippedLogs, fmt.Sprintf("loop: heavy %s at %s matched open item %s (matches %s), link did not count (%s)\n",
					check.CheckID, shortSHA(sha), s.ItemID, s.MatchedName, s.Why))
			}
		}
		if itemID == "" {
			remaining = append(remaining, check)
			continue
		}
		logRef := check.LogRef
		if logRef == "" {
			logRef = check.LogPath
		}
		linked = append(linked, trunkFailureLinked{
			ItemID:      itemID,
			RedSHA:      sha,
			CheckID:     check.CheckID,
			MatchedName: matchedName,
			Detail:      strings.TrimSpace(check.Detail),
			LogRef:      logRef,
		})
	}
	for _, line := range skippedLogs {
		l.reportf("%s", line)
	}
	if len(linked) == 0 {
		return remaining, nil
	}
	now := time.Now().UTC()
	if l.cfg.Now != nil {
		now = l.cfg.Now().UTC()
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return nil, Incompatiblef("%v", err)
	}
	defer s.Close()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, rec := range linked {
			if err := appendEffectOn(tx, TrunkFailureLinkedKind, "item", rec.ItemID, rec, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, classifyWrite(err)
	}
	for _, rec := range linked {
		l.reportf("loop: heavy %s at %s linked to open item %s (matches %s); no fixer filed\n",
			rec.CheckID, shortSHA(rec.RedSHA), rec.ItemID, rec.MatchedName)
	}
	return remaining, nil
}
