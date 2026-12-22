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
	"github.com/mschulkind-oss/tillr/storepath"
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
	ItemID  string            `json:"item_id,omitempty"`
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

type allMatchingValue struct {
	set   bool
	value string
}

func (v *allMatchingValue) String() string { return v.value }
func (v *allMatchingValue) Set(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "false" {
		v.set = false
		v.value = ""
		return nil
	}
	v.set = true
	if raw == "true" {
		raw = ""
	}
	v.value = raw
	return nil
}
func (v *allMatchingValue) IsBoolFlag() bool { return true }

// normalizeAllMatching preserves the existing --all-matching PATTERN form while
// accepting the ergonomic --all-matching boolean form used with --item.
func normalizeAllMatching(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			out = append(out, args[i:]...)
			break
		}
		if (args[i] == "--all-matching" || args[i] == "-all-matching") && i+1 < len(args) && args[i+1] != "--" && !strings.HasPrefix(args[i+1], "-") {
			out = append(out, "--all-matching="+args[i+1])
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out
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

// clearFaultFace acknowledges one diagnosed fault, or all active faults matching an
// optional reason pattern. With --item, bare --all-matching clears every active fault
// for that item; without --item it retains the pattern-based whole-store form.
func clearFaultFace(args []string) int {
	fs := newFlagSet("clear-fault")
	path := fs.String("store", "", "the store holding the fault")
	itemID := fs.String("item", "", "the item whose fault was diagnosed")
	seq := fs.Int64("fault", 0, "the fault event sequence shown by waiting")
	var allMatching allMatchingValue
	fs.Var(&allMatching, "all-matching", "clear every active fault for --item, or those whose reason matches this optional kind/prefix (e.g. gate-)")
	by := fs.String("by", "operator", "who clears the fault, recorded on the clearing event")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage:")
		fmt.Fprintln(fs.Output(), "  tillr-drain clear-fault --store PATH --item ID --fault SEQ [--by ACTOR]")
		fmt.Fprintln(fs.Output(), "  tillr-drain clear-fault --store PATH --item ID --all-matching [KIND_OR_PREFIX] [--by ACTOR]")
		fmt.Fprintln(fs.Output(), "  tillr-drain clear-fault --store PATH --all-matching KIND_OR_PREFIX [--by ACTOR]")
		fmt.Fprintln(fs.Output(), "\nClear the evidence-bound hold without erasing the fault events. --dry-run reports the plan.")
		fmt.Fprintln(fs.Output(), "\nFlags:")
		fs.PrintDefaults()
	}
	dryRun := fs.Bool("dry-run", false, "report what would be cleared without mutating state.db")
	asJSON := fs.Bool("json", false, "emit the result as JSON")
	if err := parseFlags(fs, normalizeAllMatching(args)); err != nil {
		return fail(err)
	}
	if err := storepath.Require(fs); err != nil {
		return fail(drain.Usagef("%v", err))
	}
	byTrimmed := strings.TrimSpace(*by)
	if byTrimmed == "" {
		return fail(drain.Usagef("clear-fault --by needs who clears the fault"))
	}
	pattern := strings.TrimSpace(allMatching.value)
	bulk := allMatching.set
	if bulk {
		if *path == "" {
			return fail(drain.Usagef("clear-fault --all-matching needs --store <path>"))
		}
		if *seq != 0 {
			return fail(drain.Usagef("clear-fault --all-matching cannot be combined with --fault"))
		}
		if *itemID == "" && pattern == "" {
			return fail(drain.Usagef("clear-fault --all-matching without --item needs a kind or prefix"))
		}
		if pattern == "" {
			pattern = "*"
		}
	} else if *path == "" || *itemID == "" || *seq <= 0 {
		return fail(drain.Usagef("clear-fault needs --store <path>, --item <id> and --fault <sequence> (or --item <id> --all-matching)"))
	}

	ctx := context.Background()
	if _, err := os.Stat(*path); err != nil {
		return fail(openFailure(err))
	}

	rep := clearFaultReport{
		DryRun:  *dryRun,
		Match:   pattern,
		ItemID:  *itemID,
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
			matched, err := matchingAllFaultsSorted(r, *itemID, pattern)
			if err != nil {
				return err
			}
			blocked := map[string]bool{}
			for _, f := range matched {
				if blocked[f.ItemID] {
					rep.Skipped = append(rep.Skipped, clearFaultEntryFrom(f, "newer active fault remains uncleared"))
					continue
				}
				if err := checkFaultClearable(r, f); err != nil {
					rep.Skipped = append(rep.Skipped, clearFaultEntryFrom(f, err.Error()))
					blocked[f.ItemID] = true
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
			matched, err := matchingAllFaultsSorted(tx.Reader(), *itemID, pattern)
			if err != nil {
				return err
			}
			blocked := map[string]bool{}
			for _, f := range matched {
				if blocked[f.ItemID] {
					rep.Skipped = append(rep.Skipped, clearFaultEntryFrom(f, "newer active fault remains uncleared"))
					continue
				}
				if err := checkFaultClearable(tx.Reader(), f); err != nil {
					rep.Skipped = append(rep.Skipped, clearFaultEntryFrom(f, err.Error()))
					blocked[f.ItemID] = true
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

func matchingAllFaultsSorted(r *store.Reader, itemID, pattern string) ([]drain.ItemFault, error) {
	byItem := map[string]map[string]faults.Hold{}
	if err := faults.Fold(r, 0, byItem, nil); err != nil {
		return nil, err
	}
	var out []drain.ItemFault
	for id, reasons := range byItem {
		if itemID != "" && id != itemID {
			continue
		}
		active := make([]drain.ItemFault, 0, len(reasons))
		for _, f := range reasons {
			active = append(active, f)
		}
		sort.Slice(active, func(i, j int) bool {
			return active[i].Seq > active[j].Seq
		})
		for _, f := range active {
			if !faultReasonMatches(f.Reason, pattern) {
				break
			}
			out = append(out, f)
		}
	}
	// Precise fault clearing binds to the currently resolved hold. Clearing the
	// newest sequence first exposes older active reasons for the same item.
	sort.Slice(out, func(i, j int) bool {
		if out[i].ItemID != out[j].ItemID {
			return out[i].ItemID < out[j].ItemID
		}
		if out[i].Seq != out[j].Seq {
			return out[i].Seq > out[j].Seq
		}
		return out[i].Reason < out[j].Reason
	})
	return out, nil
}
