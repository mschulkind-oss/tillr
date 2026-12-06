package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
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
	const eightGiB int64 = 8589934592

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
		rule.Thresholds["tmpfs_bytes"] != twoGiB ||
		rule.Thresholds["disk_bytes"] != eightGiB ||
		len(rule.Thresholds) != 2 ||
		rule.When.GroupBy != "global" ||
		rule.When.Pattern != watch.ConsecutiveCount ||
		rule.When.Threshold != 10 ||
		rule.When.Window != 30*time.Minute ||
		rule.When.Match == nil ||
		rule.When.Reset != nil ||
		rule.When.ClearWhen == nil {
		t.Fatalf("unexpected %s configuration: %+v", ruleID, rule)
	}
	if !strings.Contains(rule.Guidance.Summary, "{{count}}") {
		t.Fatalf("guidance summary must contain {{count}}: %q", rule.Guidance.Summary)
	}
	if !strings.Contains(rule.Guidance.Summary, "{{threshold.tmpfs_bytes}}") ||
		!strings.Contains(rule.Guidance.Summary, "{{threshold.disk_bytes}}") {
		t.Fatalf("guidance summary must reference parameterized thresholds: %q", rule.Guidance.Summary)
	}
	if strings.Contains(rule.Guidance.Summary, "2 GiB") {
		t.Fatalf("guidance summary must not hardcode '2 GiB': %q", rule.Guidance.Summary)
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

	// Transient 4-minute and 9-minute /tmp spikes (2.2-4.5 GiB) that return to <= 2 GiB emit zero notices.
	const giB int64 = 1024 * 1024 * 1024
	for _, spikeMinutes := range []int{4, 9} {
		for i := range spikeMinutes {
			used := int64(22*giB/10) + int64(i)*int64(250*1024*1024)
			if used > int64(45*giB/10) {
				used = int64(45 * giB / 10)
			}
			appendFact(tmpUsagePayload{
				SessionID:      "s1",
				WindowMS:       60000,
				TmpPath:        "/tmp",
				FSType:         "tmpfs",
				TmpUsedBytes:   used,
				TreeBytes:      used,
				TreeAllocBytes: used,
				FSUsedBytes:    used,
				FileCount:      120,
				EntryCount:     150,
				TopWriter:      "tc-1277606-1",
				TopWriterBytes: used,
			})
			if got := pending(); len(got) != 0 {
				t.Fatalf("expected 0 notices during %d-minute transient spike (sample %d), got %+v", spikeMinutes, i+1, got)
			}
		}
		appendFact(tmpUsagePayload{
			SessionID:      "s1",
			WindowMS:       60000,
			TmpPath:        "/tmp",
			FSType:         "tmpfs",
			TmpUsedBytes:   twoGiB,
			TreeBytes:      twoGiB,
			TreeAllocBytes: twoGiB,
			FSUsedBytes:    twoGiB,
			FileCount:      5,
			EntryCount:     7,
			TopWriter:      "tc-1277606-1",
			TopWriterBytes: twoGiB,
		})
		if got := pending(); len(got) != 0 {
			t.Fatalf("expected 0 notices after %d-minute transient spike returned to <= 2 GiB, got %+v", spikeMinutes, got)
		}
	}
	if states := episodeStates(); len(states) != 0 {
		t.Fatalf("expected no episodes from transient spikes, got %v", states)
	}

	// 10 consecutive 1-minute samples > 2 GiB (including fs_used_bytes > tree_alloc_bytes) open a warning notice.
	for i := range 9 {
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
		if got := pending(); len(got) != 0 {
			t.Fatalf("expected 0 notices before 10th consecutive sample (sample %d), got %+v", i+1, got)
		}
	}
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
	if len(got) != 1 || got[0].Bundle.RuleID != ruleID || got[0].Bundle.Severity != "warning" {
		t.Fatalf("expected 1 %s warning notice on 10th consecutive sample above 2 GiB, got %+v", ruleID, got)
	}
	if !strings.Contains(got[0].Bundle.Guidance.Summary, "2147483649 B on tmpfs, 3 files") ||
		!strings.Contains(got[0].Bundle.Guidance.Summary, "tmpfs 2147483648 B, disk 8589934592 B") ||
		!strings.Contains(got[0].Bundle.Guidance.Summary, "for 10 consecutive 1-minute samples") ||
		!strings.Contains(got[0].Bundle.Guidance.Summary, "th-99-2 holds 4096 B") {
		t.Fatalf("unexpected notice summary: %q", got[0].Bundle.Guidance.Summary)
	}

	// Advancing within the 30m window without a <= 2 GiB sample does not clear the alert.
	now = now.Add(5 * time.Minute)
	if got := pending(); len(got) != 1 {
		t.Fatalf("expected alert to stay open without <= 2 GiB sample, got %+v", got)
	}
	if states := episodeStates(); !slices.Equal(states, []string{"open"}) {
		t.Fatalf("expected episode to remain open without clear sample, got %v", states)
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

func TestDrainTmpUsageHighRuleDiskBacked(t *testing.T) {
	const ruleID = "drain-tmp-usage-high"
	const twoGiB int64 = 2147483648
	const eightGiB int64 = 8589934592
	const giB int64 = 1024 * 1024 * 1024
	const fourTB int64 = 4 * 1024 * 1024 * 1024 * 1024

	allRules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Date(2026, 12, 3, 11, 0, 0, 0, time.UTC)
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

	// Non-tmpfs disk-backed /tmp (e.g. btrfs): 10+ consecutive samples at 2.4-3.2 GiB
	// and up to the 8 GiB ceiling emit zero notices.
	for i := range 12 {
		used := int64(24*giB/10) + int64(i)*int64(80*1024*1024)
		if i == 11 {
			used = eightGiB
		}
		appendFact(tmpUsagePayload{
			SessionID:      "s1",
			WindowMS:       60000,
			TmpPath:        "/tmp",
			FSType:         "btrfs",
			TmpUsedBytes:   used,
			TreeBytes:      used,
			TreeAllocBytes: used,
			FSTotalBytes:   fourTB,
			FileCount:      450,
			EntryCount:     600,
			TopWriter:      "th-build-1",
			TopWriterBytes: used,
		})
		if got := pending(); len(got) != 0 {
			t.Fatalf("expected 0 notices for btrfs /tmp at %d bytes (<= 8 GiB, sample %d), got %+v", used, i+1, got)
		}
	}
	if states := episodeStates(); len(states) != 0 {
		t.Fatalf("expected no episodes from btrfs <= 8 GiB samples, got %v", states)
	}

	// 10 consecutive samples > 8 GiB on btrfs open a warning notice.
	for i := range 9 {
		appendFact(tmpUsagePayload{
			SessionID:      "s1",
			WindowMS:       60000,
			TmpPath:        "/tmp",
			FSType:         "btrfs",
			TmpUsedBytes:   eightGiB + 1,
			TreeBytes:      eightGiB + 1,
			TreeAllocBytes: eightGiB + 1,
			FSTotalBytes:   fourTB,
			FileCount:      40,
			EntryCount:     50,
			TopWriter:      "th-disk-9",
			TopWriterBytes: eightGiB + 1,
		})
		if got := pending(); len(got) != 0 {
			t.Fatalf("expected 0 notices before 10th consecutive btrfs sample > 8 GiB (sample %d), got %+v", i+1, got)
		}
	}
	appendFact(tmpUsagePayload{
		SessionID:      "s1",
		WindowMS:       60000,
		TmpPath:        "/tmp",
		FSType:         "btrfs",
		TmpUsedBytes:   eightGiB + 1,
		TreeBytes:      eightGiB + 1,
		TreeAllocBytes: eightGiB + 1,
		FSTotalBytes:   fourTB,
		FileCount:      40,
		EntryCount:     50,
		TopWriter:      "th-disk-9",
		TopWriterBytes: eightGiB + 1,
	})
	gotDisk := pending()
	if len(gotDisk) != 1 || gotDisk[0].Bundle.RuleID != ruleID || gotDisk[0].Bundle.Severity != "warning" {
		t.Fatalf("expected 1 %s warning notice on 10th consecutive btrfs sample > 8 GiB, got %+v", ruleID, gotDisk)
	}
	if !strings.Contains(gotDisk[0].Bundle.Guidance.Summary, "8589934593 B on btrfs, 40 files") ||
		!strings.Contains(gotDisk[0].Bundle.Guidance.Summary, "tmpfs 2147483648 B, disk 8589934592 B") ||
		!strings.Contains(gotDisk[0].Bundle.Guidance.Summary, "th-disk-9 holds 8589934593 B") {
		t.Fatalf("unexpected btrfs notice summary: %q", gotDisk[0].Bundle.Guidance.Summary)
	}

	// Sample at <= 8 GiB on btrfs clears the episode.
	appendFact(tmpUsagePayload{
		SessionID:      "s1",
		WindowMS:       60000,
		TmpPath:        "/tmp",
		FSType:         "btrfs",
		TmpUsedBytes:   eightGiB,
		TreeBytes:      eightGiB,
		TreeAllocBytes: eightGiB,
		FSTotalBytes:   fourTB,
		FileCount:      10,
		EntryCount:     12,
		TopWriter:      "th-disk-9",
		TopWriterBytes: eightGiB,
	})
	_ = pending()
	if states := episodeStates(); !slices.Equal(states, []string{"resolved"}) {
		t.Fatalf("expected btrfs episode to clear to resolved at <= 8 GiB, got %v", states)
	}
	_ = twoGiB
}

func TestDrainTmpUsageHighRuleThresholdOverride(t *testing.T) {
	const ruleID = "drain-tmp-usage-high"
	const customTmpfs int64 = 1073741824 // 1 GiB
	const customDisk int64 = 4294967296  // 4 GiB

	overrideDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(overrideDir, "override.toml"), []byte(`
[[override]]
id = "drain-tmp-usage-high"
[override.thresholds]
tmpfs_bytes = 1073741824
disk_bytes = 4294967296
`), 0o644); err != nil {
		t.Fatal(err)
	}
	rules, err := watch.LoadRuleLayers(os.DirFS("rules"), overrideDir)
	if err != nil {
		t.Fatalf("LoadRuleLayers: %v", err)
	}
	idx := slices.IndexFunc(rules, func(r watch.Rule) bool { return r.ID == ruleID })
	if idx < 0 {
		t.Fatalf("missing %s rule", ruleID)
	}
	if rules[idx].Thresholds["tmpfs_bytes"] != customTmpfs || rules[idx].Thresholds["disk_bytes"] != customDisk {
		t.Fatalf("unexpected overridden thresholds: %+v", rules[idx].Thresholds)
	}

	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Root: t.TempDir(), Rules: rules, Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	appendFact := func(fstype string, used int64) {
		t.Helper()
		now = now.Add(time.Minute)
		body, err := json.Marshal(tmpUsagePayload{
			SessionID:      "s1",
			WindowMS:       60000,
			TmpPath:        "/tmp",
			FSType:         fstype,
			TmpUsedBytes:   used,
			TreeBytes:      used,
			TreeAllocBytes: used,
			FileCount:      5,
			EntryCount:     7,
			TopWriter:      "th-ovr-1",
			TopWriterBytes: used,
		})
		if err != nil {
			t.Fatal(err)
		}
		sid := "s1"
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

	// 10 samples > custom 4 GiB disk threshold open a notice with overridden thresholds in summary.
	for range 10 {
		appendFact("btrfs", customDisk+1)
	}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := e.Pending(ctx, "triage")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Bundle.RuleID != ruleID {
		t.Fatalf("expected 1 notice with overridden disk threshold, got %+v", got)
	}
	if !strings.Contains(got[0].Bundle.Guidance.Summary, "tmpfs 1073741824 B, disk 4294967296 B") {
		t.Fatalf("expected overridden thresholds in summary, got %q", got[0].Bundle.Guidance.Summary)
	}

	// Sample at <= custom 4 GiB disk threshold clears the episode.
	appendFact("btrfs", customDisk)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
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
	if !slices.Equal(states, []string{"resolved"}) {
		t.Fatalf("expected episode to clear to resolved at <= custom disk threshold, got %v", states)
	}
}
