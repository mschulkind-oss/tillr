package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/faults"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/statepartition"
	"github.com/mschulkind-oss/tillr/store"
)

type clearFaultEntry struct {
	ItemID string `json:"item_id"`
	Fault  int64  `json:"fault"`
	Reason string `json:"reason"`
	Detail string `json:"detail,omitempty"`
	RunID  string `json:"run_id,omitempty"`
	LaneID string `json:"lane_id,omitempty"`
	Skip   string `json:"skip,omitempty"`
}

type clearFaultReport struct {
	DryRun  bool              `json:"dry_run"`
	Match   string            `json:"match,omitempty"`
	By      string            `json:"by"`
	Cleared []clearFaultEntry `json:"cleared"`
	Skipped []clearFaultEntry `json:"skipped,omitempty"`
	Count   int               `json:"count"`
}

func faultReasonMatches(reason, pattern string) bool {
	p := strings.TrimSpace(pattern)
	if p == "" {
		return false
	}
	if p == "*" {
		return true
	}
	if prefix, ok := strings.CutSuffix(p, "*"); ok {
		return strings.HasPrefix(reason, prefix)
	}
	return reason == p || strings.HasPrefix(reason, p)
}

func clearFaultEntryFrom(f drain.ItemFault, skip string) clearFaultEntry {
	return clearFaultEntry{
		ItemID: f.ItemID,
		Fault:  f.Seq,
		Reason: f.Reason,
		Detail: f.Detail,
		RunID:  f.RunID,
		LaneID: f.LaneID,
		Skip:   skip,
	}
}

func checkFaultClearable(r *store.Reader, f drain.ItemFault) error {
	if f.Reason == faults.VerifyTriageReason {
		return drain.Usagef("item %q is held for verifier triage; %s", f.ItemID, f.ClearCommand(""))
	}
	part, err := statepartition.PartitionSnapshotForItems(r, []string{f.ItemID})
	if err != nil {
		return drain.Internalf("reading item partition: %v", err)
	}
	if part.Of(f.ItemID) == statepartition.BucketActive {
		return drain.Usagef("item %q has an active running attempt; wait for it to settle before clearing fault", f.ItemID)
	}
	return nil
}

// clearFaultFace acknowledges one diagnosed fault (or all active faults matching a
// kind/prefix via --all-matching) without erasing their evidence.
func clearFaultFace(args []string) int {
	fs := newFlagSet("clear-fault")
	path := fs.String("store", "", "the store holding the fault")
	itemID := fs.String("item", "", "the item whose fault was diagnosed")
	seq := fs.Int64("fault", 0, "the fault event sequence shown by waiting")
	allMatching := fs.String("all-matching", "", "clear all active faults whose reason matches this kind or prefix (e.g. stage-failed, gate-)")
	by := fs.String("by", "operator", "who clears the fault, recorded on the clearing event")
	dryRun := fs.Bool("dry-run", false, "report what would be cleared without mutating state.db")
	asJSON := fs.Bool("json", false, "emit the result as JSON")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	byTrimmed := strings.TrimSpace(*by)
	if byTrimmed == "" {
		return fail(drain.Usagef("clear-fault --by needs who clears the fault"))
	}
	pattern := strings.TrimSpace(*allMatching)
	bulk := pattern != ""
	if bulk {
		if *path == "" {
			return fail(drain.Usagef("clear-fault --all-matching needs --store <path>"))
		}
		if *itemID != "" || *seq != 0 {
			return fail(drain.Usagef("clear-fault --all-matching cannot be combined with --item or --fault"))
		}
	} else {
		if *path == "" || *itemID == "" || *seq <= 0 {
			return fail(drain.Usagef("clear-fault needs --store <path>, --item <id> and --fault <sequence> (or --all-matching <kind-or-prefix>)"))
		}
	}

	ctx := context.Background()
	if _, err := os.Stat(*path); err != nil {
		return fail(openFailure(err))
	}

	rep := clearFaultReport{
		DryRun:  *dryRun,
		Match:   pattern,
		By:      byTrimmed,
		Cleared: []clearFaultEntry{},
	}

	if *dryRun {
		s, err := store.OpenRead(ctx, *path)
		if err != nil {
			return fail(openFailure(err))
		}
		defer s.Close()
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			active, err := drain.ReadItemFaults(r)
			if err != nil {
				return err
			}
			if !bulk {
				f, ok := active[*itemID]
				if !ok {
					return drain.Usagef("item %q has no fault hold", *itemID)
				}
				if f.Seq != *seq {
					return drain.Usagef("item %q has fault %d, not %d; inspect waiting again", *itemID, f.Seq, *seq)
				}
				if err := checkFaultClearable(r, f); err != nil {
					return err
				}
				rep.Cleared = append(rep.Cleared, clearFaultEntryFrom(f, ""))
				return nil
			}
			matched := matchingFaultsSorted(active, pattern)
			for _, f := range matched {
				if err := checkFaultClearable(r, f); err != nil {
					rep.Skipped = append(rep.Skipped, clearFaultEntryFrom(f, err.Error()))
					continue
				}
				rep.Cleared = append(rep.Cleared, clearFaultEntryFrom(f, ""))
			}
			return nil
		}); err != nil {
			return fail(err)
		}
	} else {
		s, err := store.Open(ctx, *path, true)
		if err != nil {
			return fail(openFailure(err))
		}
		defer s.Close()
		at := time.Now().UTC()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			if !bulk {
				cleared, err := drain.ClearItemFaultHoldBy(tx, *itemID, *seq, at, byTrimmed)
				if err != nil {
					return err
				}
				rep.Cleared = append(rep.Cleared, clearFaultEntryFrom(cleared, ""))
				return nil
			}
			active, err := drain.ReadItemFaults(tx.Reader())
			if err != nil {
				return err
			}
			matched := matchingFaultsSorted(active, pattern)
			for _, f := range matched {
				if err := checkFaultClearable(tx.Reader(), f); err != nil {
					rep.Skipped = append(rep.Skipped, clearFaultEntryFrom(f, err.Error()))
					continue
				}
				cleared, err := drain.ClearItemFaultHoldBy(tx, f.ItemID, f.Seq, at, byTrimmed)
				if err != nil {
					return err
				}
				rep.Cleared = append(rep.Cleared, clearFaultEntryFrom(cleared, ""))
			}
			return nil
		}); err != nil {
			return fail(err)
		}
	}

	rep.Count = len(rep.Cleared)

	if *asJSON {
		raw, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return fail(drain.Internalf("encoding clear-fault report: %v", err))
		}
		fmt.Println(string(raw))
		return record.ExitOK
	}

	verb := "cleared"
	if rep.DryRun {
		verb = "would clear"
	}
	if !bulk {
		e := rep.Cleared[0]
		if e.Reason != "" {
			fmt.Printf("%s fault %d (%s) on %s\n", verb, e.Fault, e.Reason, e.ItemID)
		} else {
			fmt.Printf("%s fault %d on %s\n", verb, e.Fault, e.ItemID)
		}
		return record.ExitOK
	}

	if len(rep.Cleared) == 0 && len(rep.Skipped) == 0 {
		fmt.Printf("no active faults matching %q\n", pattern)
		return record.ExitOK
	}
	for _, e := range rep.Cleared {
		if e.Reason != "" {
			fmt.Printf("%s fault %d (%s) on %s\n", verb, e.Fault, e.Reason, e.ItemID)
		} else {
			fmt.Printf("%s fault %d on %s\n", verb, e.Fault, e.ItemID)
		}
	}
	for _, e := range rep.Skipped {
		fmt.Printf("skipped fault %d (%s) on %s: %s\n", e.Fault, e.Reason, e.ItemID, e.Skip)
	}
	fmt.Printf("clear-fault: %s %d fault(s) matching %q", verb, len(rep.Cleared), pattern)
	if len(rep.Skipped) > 0 {
		fmt.Printf(" (skipped %d)", len(rep.Skipped))
	}
	fmt.Println()
	return record.ExitOK
}

func matchingFaultsSorted(active map[string]drain.ItemFault, pattern string) []drain.ItemFault {
	var out []drain.ItemFault
	for _, f := range active {
		if faultReasonMatches(f.Reason, pattern) {
			out = append(out, f)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ItemID < out[j].ItemID })
	return out
}
