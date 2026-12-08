package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

const (
	landingKindFinal = "final"
	landingKindEarly = "early"

	earlyCutRepairQueuedKind  = "drain.early-cut-repair-queued"
	earlyCutRepairClearedKind = "drain.early-cut-repair-cleared"
)

// landingsHaveKind reports whether the landings table carries the kind column. A store that
// predates the migration, and a minimal test fixture, does not: every landing there is final.
func landingsHaveKind(r *store.Reader) (bool, error) {
	var has bool
	err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('landings') WHERE name = 'kind')`).Scan(&has)
	return has, err
}

// landingKindExpr is the SQL expression that reads a landing's kind, final when unrecorded.
func landingKindExpr(hasKind bool, alias string) string {
	if !hasKind {
		return `'` + landingKindFinal + `'`
	}
	return `COALESCE(` + alias + `kind, '` + landingKindFinal + `')`
}

// earlyLandingView is one early landing of an item: a cut of its design documents that reached
// the trunk ahead of the item's final landing.
type earlyLandingView struct {
	LandingID   string `json:"landing_id"`
	RunID       string `json:"run_id,omitempty"`
	Result      string `json:"result"`
	Reason      string `json:"reason,omitempty"`
	HeadSHA     string `json:"head_sha,omitempty"`
	TrunkBefore string `json:"trunk_before,omitempty"`
	TrunkAfter  string `json:"trunk_after,omitempty"`
	EventSeq    int64  `json:"event_seq"`
	// CutPaths are the paths changed between trunk_before and trunk_after, read from git.
	CutPaths []string `json:"cut_paths"`
	// CutPathsState is "observed" when git answered and "unknown" when it could not.
	CutPathsState string `json:"cut_paths_state"`
}

// earlyCutRepairView is a cut repair waiting on the item's running writer.
type earlyCutRepairView struct {
	Seq           int64    `json:"seq"`
	Kind          string   `json:"kind"`
	RunID         string   `json:"run_id,omitempty"`
	ConflictID    string   `json:"conflict_id,omitempty"`
	Detail        string   `json:"detail,omitempty"`
	ConflictPaths []string `json:"conflict_paths,omitempty"`
	PulledPaths   []string `json:"pulled_paths,omitempty"`
	RevertedSHA   string   `json:"reverted_sha,omitempty"`
}

// readEarlyLandings reads the item's early landings in event order. Cut paths are left for
// fillCutPaths, which needs the checkout.
func readEarlyLandings(r *store.Reader, itemID string) ([]earlyLandingView, error) {
	var hasLandings bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type='table' AND name='landings')`).Scan(&hasLandings); err != nil || !hasLandings {
		return []earlyLandingView{}, err
	}
	hasKind, err := landingsHaveKind(r)
	if err != nil || !hasKind {
		return []earlyLandingView{}, err
	}
	rows, err := r.Query(`SELECT landing_id, COALESCE(run_id, ''), result, COALESCE(reason, ''), COALESCE(head_sha, ''),
 COALESCE(trunk_before, ''), COALESCE(trunk_after, ''), COALESCE(event_seq, 0)
 FROM landings WHERE item_id = ? AND COALESCE(kind, 'final') = 'early' ORDER BY event_seq, landing_id`, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []earlyLandingView{}
	for rows.Next() {
		l := earlyLandingView{CutPaths: []string{}, CutPathsState: "unknown"}
		if err := rows.Scan(&l.LandingID, &l.RunID, &l.Result, &l.Reason, &l.HeadSHA, &l.TrunkBefore, &l.TrunkAfter, &l.EventSeq); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// readFinalLanding reads the item's latest final landing: the one that landed the item itself.
// It is nil when the item has no final landing row.
func readFinalLanding(r *store.Reader, itemID string) (*earlyLandingView, error) {
	var hasLandings bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type='table' AND name='landings')`).Scan(&hasLandings); err != nil || !hasLandings {
		return nil, err
	}
	hasKind, err := landingsHaveKind(r)
	if err != nil {
		return nil, err
	}
	l := earlyLandingView{CutPaths: []string{}, CutPathsState: "unknown"}
	err = r.QueryRow(`SELECT landing_id, COALESCE(run_id, ''), result, COALESCE(reason, ''), COALESCE(head_sha, ''),
 COALESCE(trunk_before, ''), COALESCE(trunk_after, ''), COALESCE(event_seq, 0)
 FROM landings WHERE item_id = ? AND `+landingKindExpr(hasKind, "")+` = '`+landingKindFinal+`'
 ORDER BY event_seq DESC, landing_id DESC LIMIT 1`, itemID).Scan(&l.LandingID, &l.RunID, &l.Result, &l.Reason, &l.HeadSHA, &l.TrunkBefore, &l.TrunkAfter, &l.EventSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &l, nil
}

// fillCutPaths reads each landed cut's paths from git between trunk_before and trunk_after.
func fillCutPaths(root string, landings []earlyLandingView, git gitRunner) {
	for i := range landings {
		l := &landings[i]
		if root == "" || l.TrunkBefore == "" || l.TrunkAfter == "" {
			continue
		}
		out, code := git(root, "diff", "--name-only", "--end-of-options", l.TrunkBefore, l.TrunkAfter)
		if code != 0 {
			continue
		}
		for _, p := range strings.Split(strings.TrimSpace(out), "\n") {
			if p != "" {
				l.CutPaths = append(l.CutPaths, p)
			}
		}
		sort.Strings(l.CutPaths)
		l.CutPathsState = "observed"
	}
}

// readWaitingCutRepairs answers the cut repairs queued for the item after its latest cleared
// event: the repairs still waiting on a running writer.
func readWaitingCutRepairs(r *store.Reader, itemID string) ([]earlyCutRepairView, error) {
	events, err := r.EventsForObjects(0, []string{itemID}, earlyCutRepairQueuedKind, earlyCutRepairClearedKind)
	if err != nil {
		if isMissingTable(err) {
			return []earlyCutRepairView{}, nil
		}
		return nil, err
	}
	out := []earlyCutRepairView{}
	for _, e := range events {
		if e.Kind == earlyCutRepairClearedKind {
			out = out[:0]
			continue
		}
		var p earlyCutRepairView
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			continue
		}
		p.Seq = e.Seq
		out = append(out, p)
	}
	return out, nil
}

// readItemEarlyStore reads an item's early landings and waiting cut repairs from SQLite
// without running git; callers populate CutPaths with fillCutPaths after closing ReadTx.
func readItemEarlyStore(r *store.Reader, itemID string) ([]earlyLandingView, []earlyCutRepairView, error) {
	landings, err := readEarlyLandings(r, itemID)
	if err != nil {
		return nil, nil, err
	}
	repairs, err := readWaitingCutRepairs(r, itemID)
	if err != nil {
		return nil, nil, err
	}
	return landings, repairs, nil
}

// readItemEarly reads an item's early landings (with cut paths) and waiting cut repairs.
func readItemEarly(r *store.Reader, root, itemID string) ([]earlyLandingView, []earlyCutRepairView, error) {
	landings, repairs, err := readItemEarlyStore(r, itemID)
	if err != nil {
		return nil, nil, err
	}
	fillCutPaths(root, landings, runGit)
	return landings, repairs, nil
}

// writeLandingsText prints a subject's waiting cut repairs, then its early landings, then its
// final landing, for the text form of the status report.
func writeLandingsText(b *strings.Builder, p statusPayload) {
	for _, repair := range p.EarlyCutRepairs {
		fmt.Fprintf(b, "early-cut repair waiting on a running writer: %s %s\n", repair.Kind, repair.Detail)
	}
	for _, early := range p.EarlyLandings {
		fmt.Fprintf(b, "early landing %s: %s trunk_after %s cut paths [%s]\n", early.LandingID, early.Result, early.TrunkAfter, strings.Join(early.CutPaths, " "))
	}
	if p.FinalLanding != nil {
		fmt.Fprintf(b, "final landing %s: %s trunk_after %s\n", p.FinalLanding.LandingID, p.FinalLanding.Result, p.FinalLanding.TrunkAfter)
	}
}
