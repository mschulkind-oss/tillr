package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/whyview"
	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func whySummaryFace(ctx context.Context, path, root, nowArg string, all, asJSON bool) int {
	wall := time.Now().UTC()
	now := wall
	if nowArg != "" {
		var err error
		now, err = time.Parse(time.RFC3339, nowArg)
		if err != nil {
			return fail(drain.Usagef("why --now needs RFC3339: %v", err))
		}
	}
	cfg, err := settings.Read(root)
	if err != nil {
		return fail(drain.Usagef("%v", err))
	}
	limit, set, _, _, err := resolveExpressLaneOption(cfg)
	if err != nil {
		return fail(err)
	}
	var expressDefault *int
	if set {
		expressDefault = &limit
	}
	s, err := store.OpenRead(ctx, path)
	if err != nil {
		return fail(openFailure(err))
	}
	defer s.Close()
	if err := checkStoreSchemaVersion(s, path); err != nil {
		return fail(err)
	}
	var answer whyview.WhyCachedSummary
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		answer, err = whyview.ReadWhyCachedSummary(r, path, now, wall, expressDefault, all)
		return err
	}); err != nil {
		return fail(err)
	}
	if status, err := heavy.ReadStatus(ctx, root, path); err == nil {
		answer.RedEvidence = status.RedEvidence
	}
	if _, dirErr := heavy.Directory(ctx, root); dirErr == nil {
		health, err := heavy.ReadTrunkHealth(ctx, root, path, "")
		if err != nil {
			return fail(err)
		}
		answer.Trunk = &whyview.WhyTrunk{State: "unproved"}
		if health.Green {
			answer.Trunk.State = "green"
		} else if age, observed := health.RedAge(now); observed {
			answer.Trunk.State = "red"
			ms := age.Milliseconds()
			answer.Trunk.RedAgeMS = &ms
		}
	}
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(answer); err != nil {
			return fail(err)
		}
	} else {
		printWhyCachedSummary(os.Stdout, answer)
	}
	return record.ExitOK
}

func printWhyCachedSummary(w io.Writer, answer whyview.WhyCachedSummary) {
	loop := "loop status unknown"
	if answer.LoopLive != nil {
		loop = "LOOP STOPPED"
		if *answer.LoopLive {
			loop = "loop live"
		}
	}
	ordinary, express := answer.Capacity.Ordinary, answer.Capacity.Express
	fmt.Fprintf(w, "capacity: ordinary %s | express %s | %s | active alarms: %d\n",
		whyPoolLine(ordinary), whyPoolLine(express), loop, len(answer.Alarms))
	if answer.Trunk != nil {
		if answer.Trunk.State == "red" && answer.Trunk.RedAgeMS != nil {
			fmt.Fprintf(w, "trunk: ✗ red %s\n", whySummaryDuration(answer.Trunk.RedAgeMS))
		} else {
			fmt.Fprintf(w, "trunk: %s\n", answer.Trunk.State)
		}
	}
	for _, evidence := range answer.RedEvidence {
		fmt.Fprintf(w, "trunk evidence: %s: %s\n", evidence.State, evidence.CheckID)
	}
	if c := answer.Cutoff; c != nil {
		scope := "admitted items only"
		if !c.AdmittedOnly {
			scope = "all in-queue items"
		}
		fmt.Fprintf(w, "cutoff: %s | past-cutoff: %d | %s\n", c.Name, c.PastCutoff, scope)
	} else {
		fmt.Fprintln(w, "cutoff: none")
	}
	if d := answer.Disposition; d != nil {
		cacheState := d.CacheStatus
		if cacheState == "stale" {
			cacheState = "STALE"
		}
		fmt.Fprintf(w, "disposition: %s | input_seq: %d | age: %s | complete: %t | coverage: %d/%d in-queue (all)\n",
			cacheState, d.InputSeq, whySummaryDuration(d.AgeMS), d.Complete, d.Covered, d.Total)
		fmt.Fprintf(w, "buckets (cached):")
		for _, bucket := range holdrules.Buckets {
			fmt.Fprintf(w, " %s=%d", bucket, answer.Buckets[bucket])
		}
		fmt.Fprintln(w)
		if len(answer.HoldsByReason) > 0 {
			fmt.Fprintln(w, "holds by reason (cached):")
			const textLimit = 10
			for _, h := range answer.HoldsByReason[:min(textLimit, len(answer.HoldsByReason))] {
				fmt.Fprintf(w, "  %d  %s  [%s]  %s\n", h.Count, h.Reason, h.Bucket, strings.Join(h.Examples, ", "))
			}
			if extra := len(answer.HoldsByReason) - textLimit; extra > 0 {
				fmt.Fprintf(w, "  %d more reasons; use --json for the full list\n", extra)
			}
		}
	} else {
		fmt.Fprintln(w, "disposition: unavailable (no cached plan yet)")
	}
	m := answer.Maintenance
	fmt.Fprintf(w, "queue groups: milestone %d | maintenance %d (heavy-repair/slow-check/defect), oldest %s\n",
		m.MilestoneCount, m.MaintenanceCount, whySummaryDuration(m.OldestAgeMS))
	if c := answer.HighLeaseEpoch; c.Lanes > 0 {
		fmt.Fprintf(w, "warning: %d lane(s) with high cumulative lease epoch (lease_epoch >= %d, max %d)\n", c.Lanes, whyview.HighLeaseEpochThreshold, c.MaxEpoch)
	}
	if f := answer.DominantFault; f != nil {
		fmt.Fprintf(w, "faulted: %d %s | %s\n", f.Count, f.Reason, f.Detail)
	}
	if len(answer.Running) > 0 {
		fmt.Fprintln(w, "running:")
		for _, r := range answer.Running {
			seat := r.Seat
			if seat == "" {
				seat = "seat unknown"
			}
			fmt.Fprintf(w, "  %s  %s  %s\n", r.ItemID, seat, whySummaryDuration(r.ElapsedMS))
		}
	}
}

func whyPoolLine(p readiness.CapacityPool) string {
	return fmt.Sprintf("%d/%d active (%d workers, %d gating), %d free, %d warm reserved",
		p.Workers+p.Examining, p.Limit, p.Workers, p.Examining, max(0, p.Limit-p.Workers-p.Examining), p.Reserved)
}

func whySummaryDuration(ms *int64) string {
	if ms == nil {
		return "unknown"
	}
	return (time.Duration(*ms) * time.Millisecond).Round(time.Second).String()
}
