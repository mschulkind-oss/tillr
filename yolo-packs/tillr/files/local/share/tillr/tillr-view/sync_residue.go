package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mschulkind-oss/tillr/handaction"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// syncResidue is the item writer's last whole sync observation. Reading its table
// directly keeps status independent of the writer's package and of document availability.
type syncResidue struct {
	SyncedAt           string
	UnsharedOpenIDs    []string
	UnsharedOpenOldest string
	StaleDocBlockIDs   []string
}

func readSyncResidue(r *store.Reader) (*syncResidue, error) {
	var s syncResidue
	var open, stale string
	err := r.QueryRow(`SELECT synced_at,unshared_open_ids,unshared_open_oldest,stale_doc_block_ids FROM item_sync_residue WHERE singleton=1`).Scan(&s.SyncedAt, &open, &s.UnsharedOpenOldest, &stale)
	if errors.Is(err, sql.ErrNoRows) || isMissingTable(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if _, err := time.Parse(time.RFC3339Nano, s.SyncedAt); err != nil {
		return nil, fmt.Errorf("sync residue time: %w", err)
	}
	if s.UnsharedOpenOldest != "" {
		if _, err := time.Parse(time.RFC3339Nano, s.UnsharedOpenOldest); err != nil {
			return nil, fmt.Errorf("sync residue oldest write: %w", err)
		}
	}
	if err := json.Unmarshal([]byte(open), &s.UnsharedOpenIDs); err != nil {
		return nil, fmt.Errorf("sync residue open ids: %w", err)
	}
	if err := json.Unmarshal([]byte(stale), &s.StaleDocBlockIDs); err != nil {
		return nil, fmt.Errorf("sync residue stale ids: %w", err)
	}
	return &s, nil
}

func statusText(p statusPayload) string {
	var b strings.Builder
	for _, alarm := range p.Alarms {
		fmt.Fprintln(&b, alarm)
	}
	fmt.Fprintf(&b, "status at %s\n", p.GeneratedAt.UTC().Format(time.RFC3339))
	_ = writeCutoffSplitText(&b, p.CutoffSplit, p.CutoffSplitFault)
	if p.Charter != "" && p.CharterDeclared {
		fmt.Fprintf(&b, "charter: %s\n", p.Charter)
	}
	for _, it := range p.Items {
		fmt.Fprintf(&b, "item: %s [%s] %s\n", it.ItemID, it.State, it.Title)
		writeItemQuestions(&b, it)
	}
	if p.Item != nil {
		fmt.Fprintf(&b, "item: %s [%s] %s\n", p.Item.ItemID, p.Item.State, p.Item.Title)
		writeItemQuestions(&b, *p.Item)
	}
	writeLandingsText(&b, p)
	if p.OriginCursor != nil {
		fmt.Fprintf(&b, "origin cursor: %s at %d\n", p.OriginCursor.CursorSHA, p.OriginCursor.UpdatedAt)
	}
	if p.ExternalLandingsRecent != nil {
		fmt.Fprintf(&b, "external landings recent: %d\n", *p.ExternalLandingsRecent)
	}
	if p.Found != nil && !*p.Found {
		fmt.Fprintf(&b, "item: %s not found\n", p.Subject.ID)
	}
	if p.NoOrderedWork != nil && p.NoOrderedWork.Idle {
		fmt.Fprintln(&b, p.NoOrderedWork.Summary)
		for _, blocker := range p.NoOrderedWork.Blockers {
			if blocker.Kind == "open-question" && blocker.Ref != "" {
				line := "  open question: " + blocker.Ref
				if blocker.Title != "" {
					line += fmt.Sprintf(" (%q)", blocker.Title)
				}
				if blocker.ItemID != "" {
					line += " — " + blocker.ItemID
				}
				fmt.Fprintln(&b, line)
			} else {
				detail := blocker.Mover
				if detail == "" {
					detail = blocker.Reason
				}
				if detail != "" {
					fmt.Fprintf(&b, "  owner hold: %s — %s\n", blocker.ItemID, detail)
				} else {
					fmt.Fprintf(&b, "  owner hold: %s\n", blocker.ItemID)
				}
			}
		}
	}
	fmt.Fprintf(&b, "candidates: %d\nruns: %d\n", len(p.Candidates), len(p.Runs))
	if p.QuestionsState != "" {
		fmt.Fprintf(&b, "questions: %s (%d)\n", p.QuestionsState, len(p.Questions))
		for _, q := range p.Questions {
			if len(q.BlockedOn) > 0 {
				displays := make([]string, 0, len(q.BlockedOn))
				for _, blk := range q.BlockedOn {
					if blk.Display != "" {
						displays = append(displays, blk.Display)
					}
				}
				if len(displays) > 0 {
					fmt.Fprintf(&b, "  %s blocked on: %s\n", q.QuestionID, strings.Join(displays, ", "))
				}
			}
		}
	}
	for _, n := range p.DependencyNotices {
		shortSHA := n.TrunkSHA
		if len(shortSHA) > 7 {
			shortSHA = shortSHA[:7]
		}
		fmt.Fprintf(&b, "notice: dependency %s changed at %s\n", n.DependencyDoc, shortSHA)
	}
	if line := p.Push.text(); line != "" {
		fmt.Fprintln(&b, line)
	}
	for _, ci := range p.HostedCI {
		fmt.Fprintln(&b, ci.Line())
	}
	if p.Profile != nil {
		var parts []string
		if p.Profile.Profile != "" {
			parts = append(parts, p.Profile.Profile)
		} else if p.Profile.Ref != "" {
			parts = append(parts, fmt.Sprintf("custom (%s)", p.Profile.Ref))
		}
		if len(p.Profile.Profiles) > 0 {
			parts = append(parts, fmt.Sprintf("(%d/%d of [%s])", p.Profile.ProfileIndex+1, len(p.Profile.Profiles), strings.Join(p.Profile.Profiles, ", ")))
		}
		if p.Profile.Source != "" {
			parts = append(parts, "source="+p.Profile.Source)
		}
		if p.Profile.Why != "" {
			parts = append(parts, p.Profile.Why)
		}
		if p.Profile.Refusal != "" {
			parts = append(parts, "[reload refused]")
		}
		if len(parts) > 0 {
			fmt.Fprintf(&b, "profile: %s\n", strings.Join(parts, " "))
		}
	}
	if p.HandActions != nil {
		counts := handaction.Counts{}
		for key, n := range p.HandActions {
			if kind, err := handaction.Parse(key); err == nil && kind != 0 {
				counts[kind] = n
			}
		}
		fmt.Fprintf(&b, "operator hand actions today: %s\n", counts.Summary())
	}
	if p.HeavyFault != "" {
		fmt.Fprintf(&b, "heavy status unavailable: %s\n", p.HeavyFault)
	}
	if p.CPU != nil {
		g := p.CPU.Gate
		preShare := "-"
		if g.PreGateSharePct != nil {
			preShare = fmt.Sprintf("%.1f%%", *g.PreGateSharePct)
		}
		postShare := "-"
		if g.PostGateSharePct != nil {
			postShare = fmt.Sprintf("%.1f%%", *g.PostGateSharePct)
		}
		ratio := "-"
		if g.PreToPostRatio != nil {
			ratio = fmt.Sprintf("%.2fx", *g.PreToPostRatio)
		}
		fmt.Fprintf(&b, "cpu: pre-gate %dms (%d runs, %s) vs post-gate %dms (%d runs, %s) total=%dms ratio=%s\n",
			g.PreGateCPUMS, g.PreGateRuns, preShare, g.PostGateCPUMS, g.PostGateRuns, postShare, g.TotalGateCPUMS, ratio)
		if len(p.CPU.Lanes) > 0 {
			fmt.Fprintln(&b, "lane_cpu\tagent_ms\tbuild_ms\tpre_gate_ms\tpost_gate_ms\tstaging_git_ms\ttotal_ms")
			for _, lane := range p.CPU.Lanes {
				fmt.Fprintf(&b, "%s\t%d\t%d\t%d\t%d\t%d\t%d\n",
					lane.LaneID, lane.AgentMS, lane.BuildMS, lane.PreGateMS, lane.PostGateMS, lane.StagingGitMS, lane.TotalMS)
			}
			t := p.CPU.LanesTotal
			fmt.Fprintf(&b, "total\t%d\t%d\t%d\t%d\t%d\t%d\n",
				t.AgentMS, t.BuildMS, t.PreGateMS, t.PostGateMS, t.StagingGitMS, t.TotalMS)
		}
	}
	if p.Heavy != nil {
		green := p.Heavy.GreenCommit
		if len(green) > 12 {
			green = green[:12]
		}
		if green == "" {
			green = "(none)"
		}
		fmt.Fprintf(&b, "refs/tillr/green: %s (result=%s, landings_since=%d)\n", green, p.Heavy.Result, p.Heavy.LandingsSince)
		if len(p.Heavy.Watermarks) > 0 {
			fmt.Fprintln(&b, "check\tstatus\tgreen_commit\tlandings_since\tred_since_at\teffective_reads\tfixer_item")
			for _, w := range p.Heavy.Watermarks {
				gc := w.GreenCommit
				if len(gc) > 12 {
					gc = gc[:12]
				}
				if gc == "" {
					gc = "-"
				}
				redAt := "-"
				if !w.RedSinceAt.IsZero() {
					redAt = w.RedSinceAt.UTC().Format(time.RFC3339)
				}
				fixer := w.FixerItem
				if fixer == "" {
					fixer = "-"
				}
				fmt.Fprintf(&b, "%s\t%s\t%s\t%d\t%s\t%d\t%s\n",
					w.CheckID, w.Status, gc, w.LandingsSince, redAt, w.EffectiveReadsCount, fixer)
			}
		}
	}
	if len(p.DisabledTests) > 0 {
		fmt.Fprintf(&b, "disabled tests: %d\n", len(p.DisabledTests))
		for _, d := range p.DisabledTests {
			covering := "uncovered"
			if d.CoveringItem != nil && *d.CoveringItem != "" {
				covering = *d.CoveringItem
			}
			age := "age=unknown"
			if d.AgeMS != nil {
				age = "age=" + (time.Duration(*d.AgeMS) * time.Millisecond).Round(time.Second).String()
			}
			failedOn := ""
			if d.FailedOn != "" {
				failedOn = " failed_on=" + d.FailedOn
			}
			fmt.Fprintf(&b, "  %s (%s%s, %s) -> %s\n", d.Selector, d.Source, failedOn, age, covering)
		}
	}
	if p.UnsharedOpen == nil || p.StaleDocBlocks == nil || p.SyncedAt == "" {
		b.WriteString("no sync has been recorded\n")
	} else {
		fmt.Fprintf(&b, "sync at %s\n", p.SyncedAt)
		age := ""
		if oldest, err := time.Parse(time.RFC3339Nano, p.UnsharedOpenOldest); err == nil {
			minutes := int64(p.GeneratedAt.Sub(oldest) / time.Minute)
			if minutes < 0 {
				minutes = 0
			}
			age = fmt.Sprintf(" (oldest %dm)", minutes)
		}
		fmt.Fprintf(&b, "unshared_open: %d%s\nstale_doc_blocks: %d\n", *p.UnsharedOpen, age, *p.StaleDocBlocks)
	}
	return b.String()
}

// writeItemQuestions prints the design roll-up or the per-task question holds under an item.
func writeItemQuestions(b *strings.Builder, it itemRecord) {
	if it.Rollup != nil {
		fmt.Fprintf(b, "  partly built: %s\n", it.Rollup.Summary())
	}
	if len(it.QuestionRefs) > 0 {
		fmt.Fprintf(b, "  waits on: %s\n", questionRefsText(it.QuestionRefs))
	}
}
