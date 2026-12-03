package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-watch/internal/wire"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

type tmpWriterPayload struct {
	Name       string `json:"name"`
	Files      int    `json:"files"`
	Entries    int    `json:"entries"`
	Bytes      int64  `json:"bytes"`
	AllocBytes int64  `json:"alloc_bytes"`
}

type tmpUsagePayload struct {
	SessionID      string             `json:"session_id"`
	WindowMS       int64              `json:"window_ms"`
	TmpPath        string             `json:"tmp_path"`
	FSType         string             `json:"fstype"`
	TmpUsedBytes   int64              `json:"tmp_used_bytes"`
	TreeBytes      int64              `json:"tree_bytes"`
	TreeAllocBytes int64              `json:"tree_alloc_bytes"`
	FSUsedBytes    int64              `json:"fs_used_bytes"`
	FSTotalBytes   int64              `json:"fs_total_bytes"`
	FileCount      int                `json:"file_count"`
	EntryCount     int                `json:"entry_count"`
	TopWriter      string             `json:"top_writer"`
	TopWriterBytes int64              `json:"top_writer_bytes"`
	TopWriters     []tmpWriterPayload `json:"top_writers"`
}

func TestDrainTmpUsageHighRule(t *testing.T) {
	const ruleID = "drain-tmp-usage-high"
	const twoGiB int64 = 2147483648

	allRules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(allRules, func(r watch.Rule) bool { return r.ID == ruleID })
	if idx < 0 {
		t.Fatalf("missing %s rule in rules/", ruleID)
	}
	rule := allRules[idx]
	if rule.Scope != "core" || rule.Severity != "warning" || !rule.Enabled ||
		rule.Delivery.Remediation != watch.RemediationAutoItem ||
		rule.Delivery.Receiver != "triage" ||
		!slices.Equal(rule.Reads.Events, []string{wire.TmpUsageKind}) ||
		len(rule.Reads.Projections) != 0 ||
		rule.When.GroupBy != "global" ||
		rule.When.Pattern != watch.PredicateMatch ||
		rule.When.Match == nil ||
		rule.When.ClearWhen == nil {
		t.Fatalf("unexpected %s configuration: %+v", ruleID, rule)
	}
	if strings.Contains(strings.ToLower(rule.Guidance.Summary), "expected") {
		t.Fatalf("guidance summary must not contain 'expected': %q", rule.Guidance.Summary)
	}

	var lintOut, lintErr bytes.Buffer
	if code := run(t.Context(), []string{"lint", "../.."}, &lintOut, &lintErr); code != 0 {
		t.Fatalf("tillr watch lint failed (%d): stdout=%q stderr=%q", code, lintOut.String(), lintErr.String())
	}

	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Root: t.TempDir(), Rules: allRules, Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	appendFact := func(fact tmpUsagePayload) {
		t.Helper()
		now = now.Add(time.Minute)
		body, err := json.Marshal(fact)
		if err != nil {
			t.Fatal(err)
		}
		sid := fact.SessionID
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{
				Kind:       wire.TmpUsageKind,
				ObjectType: "session",
				ObjectID:   &sid,
				At:         now,
				Payload:    body,
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	pending := func() []watch.Notice {
		t.Helper()
		results, err := e.EvaluateRules(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, res := range results {
			if res.ID == ruleID && (res.Diagnostic() != "" || res.Skipped != 0) {
				t.Fatalf("unexpected %s evaluation result: %+v", ruleID, res)
			}
		}
		notices, err := e.Pending(ctx, "triage")
		if err != nil {
			t.Fatal(err)
		}
		return notices
	}

	episodeStates := func() []string {
		t.Helper()
		var states []string
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			rows, err := r.Query(`SELECT state FROM alert_episodes WHERE rule_id = ? ORDER BY alert_id`, ruleID)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var st string
				if err := rows.Scan(&st); err != nil {
					return err
				}
				states = append(states, st)
			}
			return rows.Err()
		}); err != nil {
			t.Fatal(err)
		}
		return states
	}

	// At exact 2 GiB ceiling (<= 2147483648), no alert opens.
	appendFact(tmpUsagePayload{
		SessionID:      "s1",
		WindowMS:       60000,
		TmpPath:        "/tmp",
		FSType:         "tmpfs",
		TmpUsedBytes:   twoGiB,
		TreeBytes:      twoGiB,
		TreeAllocBytes: twoGiB,
		FSUsedBytes:    twoGiB,
		FileCount:      10,
		EntryCount:     12,
		TopWriter:      "tc-1-1",
		TopWriterBytes: twoGiB,
	})
	if got := pending(); len(got) != 0 {
		t.Fatalf("expected 0 notices at exact 2 GiB ceiling, got %+v", got)
	}

	// Above 2 GiB (> 2147483648), alert opens.
	appendFact(tmpUsagePayload{
		SessionID:      "s1",
		WindowMS:       60000,
		TmpPath:        "/tmp",
		FSType:         "tmpfs",
		TmpUsedBytes:   twoGiB + 1,
		TreeBytes:      1024,
		TreeAllocBytes: 4096,
		FSUsedBytes:    twoGiB + 1,
		FileCount:      3,
		EntryCount:     5,
		TopWriter:      "th-99-2",
		TopWriterBytes: 4096,
	})
	got := pending()
	if len(got) != 1 || got[0].Bundle.RuleID != ruleID {
		t.Fatalf("expected 1 %s notice above 2 GiB, got %+v", ruleID, got)
	}
	if !strings.Contains(got[0].Bundle.Guidance.Summary, "2147483649 B on tmpfs, 3 files") ||
		!strings.Contains(got[0].Bundle.Guidance.Summary, "th-99-2 holds 4096 B") {
		t.Fatalf("unexpected notice summary: %q", got[0].Bundle.Guidance.Summary)
	}

	// Wall-clock advance without a <= 2 GiB sample does not expire the alert.
	now = now.Add(2 * time.Hour)
	if got := pending(); len(got) != 1 {
		t.Fatalf("expected alert to stay open without <= 2 GiB sample, got %+v", got)
	}
	if states := episodeStates(); !slices.Equal(states, []string{"open"}) {
		t.Fatalf("expected episode to remain open after 2h without clear sample, got %v", states)
	}

	// Sample arriving at <= 2 GiB clears the alert.
	appendFact(tmpUsagePayload{
		SessionID:      "s1",
		WindowMS:       60000,
		TmpPath:        "/tmp",
		FSType:         "tmpfs",
		TmpUsedBytes:   twoGiB,
		TreeBytes:      twoGiB,
		TreeAllocBytes: twoGiB,
		FSUsedBytes:    twoGiB,
		FileCount:      2,
		EntryCount:     4,
		TopWriter:      "th-99-2",
		TopWriterBytes: twoGiB,
	})
	_ = pending()
	if states := episodeStates(); !slices.Equal(states, []string{"resolved"}) {
		t.Fatalf("expected episode to clear to resolved at <= 2 GiB, got %v", states)
	}
}
