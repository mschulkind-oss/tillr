package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/mschulkind-oss/tillr/loops"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// auditsPayload is `GET /api/v1/audits`.
func (s *server) auditsPayload(r *store.Reader, req *http.Request) (any, *apiFailure) {
	q := req.URL.Query()
	limit := 50
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			return nil, failure(codeBadQuery, "limit must be a positive integer, got %q", raw)
		}
		limit = parsed
	}
	opts := loops.ReadAuditOptions{
		LoopID:      strings.TrimSpace(q.Get("loop")),
		State:       strings.TrimSpace(q.Get("state")),
		BriefStatus: strings.TrimSpace(q.Get("brief_status")),
		Limit:       limit,
		Now:         s.now().UTC(),
	}
	data, err := loops.ReadAuditSummary(r, opts)
	if err != nil {
		return nil, unreadable(err)
	}
	return data, nil
}

// auditsFace is `tillr-view audits`: read-only composable audit loops and Brainstorm Briefs view.
func auditsFace(args []string) int {
	return auditsFaceTo(args, os.Stdout)
}

func auditsFaceTo(args []string, out io.Writer) int {
	fs := newFlagSet("audits")
	path := fs.String("store", "", "the store to read (required)")
	loopID := fs.String("loop", "", "filter cycles by loop id")
	state := fs.String("state", "", "filter cycles by state (open, verified, closed, escalated)")
	briefStatus := fs.String("brief-status", "", "filter Brainstorm Briefs by status (open, answered, closed)")
	limit := fs.Int("limit", 50, "maximum cycles and briefs to return")
	clock := fs.String("now", "", "observation time in RFC 3339 (default: now)")
	asJSON := fs.Bool("json", false, "print the audit summary as JSON")
	if code := parseStoreFlags(fs, args); code != record.ExitOK {
		if code == helpExit {
			return record.ExitOK
		}
		return code
	}
	if *path == "" {
		return usagef("audits needs --store <path>")
	}
	if *limit <= 0 {
		return usagef("--limit must be positive")
	}
	now := time.Now().UTC()
	if *clock != "" {
		parsed, err := time.Parse(time.RFC3339, *clock)
		if err != nil {
			return usagef("--now %q is not an RFC 3339 timestamp: %v", *clock, err)
		}
		now = parsed.UTC()
	}

	ctx := context.Background()
	s, err := store.OpenRead(ctx, *path)
	if err != nil {
		return exitFor(err)
	}
	defer s.Close()

	var data loops.AuditSummary
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		version, err := r.SchemaVersion()
		if err != nil {
			return err
		}
		if !schemaSupported(version) {
			return schemaMismatch{version: version}
		}
		data, err = loops.ReadAuditSummary(r, loops.ReadAuditOptions{
			LoopID:      strings.TrimSpace(*loopID),
			State:       strings.TrimSpace(*state),
			BriefStatus: strings.TrimSpace(*briefStatus),
			Limit:       *limit,
			Now:         now,
		})
		return err
	})
	if err != nil {
		return exitFor(err)
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		err = enc.Encode(data)
	} else {
		err = printAuditsSummary(out, data)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "tillr-view: writing audits: %v\n", err)
		return record.ExitExternal
	}
	return record.ExitOK
}

func printAuditsSummary(w io.Writer, data loops.AuditSummary) error {
	c := data.Counts
	if _, err := fmt.Fprintf(w, "summary cycles=%d (open=%d unverified=%d verified=%d closed=%d escalated=%d) briefs=%d (open=%d)\n",
		c.TotalCycles, c.OpenCycles, c.UnverifiedCycles, c.VerifiedCycles, c.ClosedCycles, c.EscalatedCycles,
		c.TotalBriefs, c.OpenBriefs); err != nil {
		return err
	}

	if len(data.LoopSummaries) > 0 {
		fmt.Fprintln(w, "\nLOOP HEALTH")
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "LOOP\tTOTAL\tOPEN\tCLOSED\tESCALATED\tLATEST\tPASS/FAIL")
		for _, ls := range data.LoopSummaries {
			fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%s (%s)\t%d/%d\n",
				ls.LoopID, ls.TotalCycles, ls.OpenCount, ls.ClosedCount, ls.EscalatedCount,
				ls.LatestCycleID, ls.LatestState, ls.LatestPassedCount, ls.LatestFailureCount)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}

	fmt.Fprintln(w, "\nRECENT CYCLES")
	if len(data.Cycles) == 0 {
		fmt.Fprintln(w, "  (no audit cycles recorded)")
	} else {
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "CYCLE_ID\tLOOP\tSTATE\tPASSED\tFAILED\tMISSING_CHECKPOINTS\tSTARTED")
		for _, cyc := range data.Cycles {
			failedIDs := make([]string, 0, len(cyc.FailedCheckpoints))
			for _, f := range cyc.FailedCheckpoints {
				failedIDs = append(failedIDs, f.ID)
			}
			missing := "-"
			if len(failedIDs) > 0 {
				missing = strings.Join(failedIDs, ", ")
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%s\t%s\n",
				cyc.CycleID, cyc.LoopID, cyc.State, len(cyc.PassedCheckpoints), len(cyc.FailedCheckpoints),
				missing, time.UnixMilli(cyc.StartedAt).UTC().Format(time.RFC3339))
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}

	fmt.Fprintln(w, "\nOWNER BRAINSTORM BRIEFS")
	if len(data.Briefs) == 0 {
		fmt.Fprintln(w, "  (no brainstorm briefs recorded)")
	} else {
		for _, b := range data.Briefs {
			fmt.Fprintf(w, "- [%s] %s (%s, %d incidents, %.0f%% spend)\n",
				b.Status, b.Title, b.BriefID, b.IncidentCount, b.SpendShare*100)
			if len(b.Options) > 0 {
				optParts := make([]string, 0, len(b.Options))
				for _, opt := range b.Options {
					optParts = append(optParts, fmt.Sprintf("%s: %s (blast=%s, cost=%s, rev=%s)",
						opt.Label, opt.Title, opt.BlastRadius, opt.Cost, opt.Reversibility))
				}
				fmt.Fprintf(w, "  options: %s\n", strings.Join(optParts, " | "))
			}
			if b.DecisionQuestion != "" {
				fmt.Fprintf(w, "  question: %s\n", b.DecisionQuestion)
			}
		}
	}
	return nil
}
