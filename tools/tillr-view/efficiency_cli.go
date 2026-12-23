package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// efficiencyFace is the `tillr-view efficiency` face (D-EF6). It prints a compact text report
// by default and one view.efficiency record with --json. An omitted --store takes the
// repository's .tillr/state.db (storepath). Exit 0 on success and --help, 2 on invalid flags,
// ranges, a bucket count above the cap, or a missing store (including a missing repository
// store, named in the refusal), and 3 when the store cannot be read.
func efficiencyFace(args []string, out io.Writer) int {
	fs := newFlagSet("efficiency")
	storeFlag := fs.String("store", "", "the store to read (default <repo-root>/.tillr/state.db)")
	window := fs.String("window", "", "rolling window, e.g. 24h, 7d, 2d12h (default 24h)")
	since := fs.String("since", "", "window start, RFC 3339 (half-open [since, until))")
	until := fs.String("until", "", "window end, RFC 3339 (default now; needs --since)")
	bucket := fs.String("bucket", "", "optional bucket: 1h, 6h or 1d")
	top := fs.Int("top", efficiencyDefaultTop, "how many non-landed leak rows to list (1..50)")
	nowFlag := fs.String("now", "", "the observation clock, RFC 3339 (default: now)")
	asJSON := fs.Bool("json", false, "print the view.efficiency record instead of text")
	if code := parseStoreFlags(fs, args); code != record.ExitOK {
		if code == helpExit {
			return record.ExitOK
		}
		return code
	}
	now := time.Now().UTC()
	if *nowFlag != "" {
		parsed, err := time.Parse(time.RFC3339, *nowFlag)
		if err != nil {
			return usagef("--now %q is not an RFC 3339 timestamp: %v", *nowFlag, err)
		}
		now = parsed.UTC()
	}
	w, err := resolveEfficiencyWindow(efficiencyWindowInput{
		Window: *window, Since: *since, Until: *until, Bucket: *bucket, Top: *top,
	}, now)
	if err != nil {
		return usagef("%v", err)
	}
	s, err := store.OpenRead(context.Background(), *storeFlag)
	if err != nil {
		return exitFor(err)
	}
	defer s.Close()
	if err := efficiencySchemaGate(s); err != nil {
		var mismatch schemaMismatch
		if errors.As(err, &mismatch) {
			fmt.Fprintf(os.Stderr, "tillr-view: %v\n", err)
			if *asJSON {
				raw, encErr := record.Encode(envelope("view.efficiency", refusal{
					GeneratedAt: time.Now().UTC(),
					Snapshot:    snapshot{SchemaVersion: mismatch.version, Source: sourceStore},
				}))
				if encErr == nil {
					fmt.Fprintln(out, string(raw))
				}
			}
			return record.ExitIncompatible
		}
		return exitFor(err)
	}
	rep, err := computeEfficiency(s, w, now.UnixMilli())
	if err != nil {
		return storeFailure(err)
	}
	if *asJSON {
		raw, err := record.Encode(envelope("view.efficiency", rep))
		if err != nil {
			fmt.Fprintf(os.Stderr, "tillr-view: %v\n", err)
			return record.ExitInternal
		}
		fmt.Fprintln(out, string(raw))
		return record.ExitOK
	}
	fmt.Fprint(out, efficiencyText(rep))
	return record.ExitOK
}

// efficiencySchemaGate answers schemaMismatch for a store whose schema this binary does not
// read, the same refusal openStore gives the other read-only faces (§5.1 exit 3).
func efficiencySchemaGate(s *store.Store) error {
	return s.ReadTx(context.Background(), func(r *store.Reader) error {
		version, err := r.SchemaVersion()
		if err != nil {
			return err
		}
		if !schemaSupported(version) {
			return schemaMismatch{version: version}
		}
		return nil
	})
}

// efficiencyText is the human report: the window, the summary, the leaks, and the buckets.
func efficiencyText(rep efficiencyReport) string {
	var b strings.Builder
	s := rep.Summary
	fmt.Fprintf(&b, "window %s -> %s (%.2f h)\n", time.UnixMilli(rep.FromMs).UTC().Format(time.RFC3339), time.UnixMilli(rep.ToMs).UTC().Format(time.RFC3339), s.WallHours)
	capText := "unrecorded"
	if s.Capacity.Lanes != nil {
		capText = fmt.Sprintf("%d (%s)", *s.Capacity.Lanes, s.Capacity.Source)
	}
	fmt.Fprintf(&b, "lane capacity %s; partial=%v\n\n", capText, s.Partial)
	fmt.Fprintf(&b, "landing rate     %s items/h  (%d landed items, %d landed events, %d landing attempts)\n",
		fmtF(s.Landing.DistinctLandedPerHour, "%.2f"), s.Landing.DistinctLandedItems, s.Landing.LandedEvents, s.Landing.TotalLandingEvents)
	fmt.Fprintf(&b, "utilization      %s  (run-hours %.2f)\n", fmtPct(s.Util.LaneUtilization), s.Util.TotalRunHours)
	fmt.Fprintf(&b, "median build     %s  (%d samples)\n", fmtMs(s.Cycle.MedianBuildMs), s.Cycle.BuildSamples)
	fmt.Fprintf(&b, "retry multiplier %s  (%d build attempts / %d items)\n", fmtF(s.Cycle.RetryMultiplier, "%.2fx"), s.Cycle.BuildAttempts, s.Cycle.Items)
	fmt.Fprintf(&b, "spend goodput    %s  overhead %s  per landing %s\n", fmtPct(s.Spend.GoodputRatio), fmtF(s.Spend.OverheadMultiple, "%.2fx"), fmtF(s.Spend.PerLanding, "$%.2f"))
	fmt.Fprintf(&b, "token goodput    %s  overhead %s  tokens/landing %s", fmtPct(s.Tokens.GoodputRatio), fmtF(s.Tokens.OverheadMultiple, "%.2fx"), fmtF(s.Tokens.PerLanding, "%.0f"))
	if s.Tokens.LowerBound {
		b.WriteString("  (lower bound)")
	}
	b.WriteString("\n\n")
	fmt.Fprintf(&b, "top non-landed leaks (%d of %d)\n", len(rep.Leaks), rep.LeakCnt)
	for _, l := range rep.Leaks {
		fmt.Fprintf(&b, "  %-36s $%s tokens %s run-hrs %.2f runs %d items %d\n", l.Bucket, fmtF(l.CostUSD, "%.2f"), fmtI(l.Tokens), l.RunHours, l.RunCount, l.DistinctItm)
	}
	if len(rep.Buckets) > 0 {
		b.WriteString("\nbucket                  landed  items/h  util    retry    spend-goodput  token-goodput\n")
		for _, bk := range rep.Buckets {
			fmt.Fprintf(&b, "%-22s %6d  %7s  %6s  %7s  %13s  %13s\n", bk.From, bk.Landed, fmtF(bk.LandedPerHr, "%.2f"),
				fmtPct(bk.Util.LaneUtilization), fmtF(bk.Cycle.RetryMultiplier, "%.2fx"), fmtPct(bk.Spend.GoodputRatio), fmtPct(bk.Tokens.GoodputRatio))
		}
	}
	return b.String()
}

func fmtF(v *float64, layout string) string {
	if v == nil {
		return "n/a"
	}
	return fmt.Sprintf(layout, *v)
}

func fmtPct(v *float64) string {
	if v == nil {
		return "n/a"
	}
	return fmt.Sprintf("%.1f%%", *v*100)
}

func fmtMs(v *int64) string {
	if v == nil {
		return "n/a"
	}
	return (time.Duration(*v) * time.Millisecond).Round(time.Second).String()
}

func fmtI(v *int64) string {
	if v == nil {
		return "n/a"
	}
	return fmt.Sprintf("%d", *v)
}
