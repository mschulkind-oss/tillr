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

func TestDrainCgroupPidsHighRule(t *testing.T) {
	const ruleID = "drain-cgroup-pids-high"

	allRules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(allRules, func(r watch.Rule) bool { return r.ID == ruleID })
	if idx < 0 {
		t.Fatalf("missing %s rule in rules/", ruleID)
	}
	rule := allRules[idx]
	if rule.Scope != "core" || rule.Severity != "high" || !rule.Enabled ||
		rule.Delivery.Receiver != "operator-session" ||
		!slices.Equal(rule.Delivery.AlsoNotify, []string{"subscribers"}) ||
		!slices.Equal(rule.Reads.Events, []string{wire.CgroupPidsKind}) ||
		len(rule.Reads.Projections) != 0 ||
		rule.When.GroupBy != "cgroup_path" ||
		rule.When.Pattern != watch.PredicateMatch ||
		rule.When.Match == nil ||
		rule.When.ClearWhen == nil {
		t.Fatalf("unexpected %s configuration: %+v", ruleID, rule)
	}
	if strings.Contains(strings.ToLower(rule.Guidance.Summary), "expected") {
		t.Fatalf("guidance summary must not contain 'expected': %q", rule.Guidance.Summary)
	}
	for _, line := range append(slices.Clone(rule.Guidance.Check), rule.Guidance.Do...) {
		if strings.Contains(strings.ToLower(line), "expected") {
			t.Fatalf("guidance line must not contain 'expected': %q", line)
		}
	}

	var lintOut, lintErr bytes.Buffer
	if code := run(t.Context(), []string{"lint", "../.."}, &lintOut, &lintErr); code != 0 {
		t.Fatalf("tillr watch lint failed (%d): stdout=%q stderr=%q", code, lintOut.String(), lintErr.String())
	}

	type harness struct {
		ctx     context.Context
		store   *store.Store
		append  func(fact wire.CgroupPidsFact) int64
		pending func() []watch.Notice
	}
	newHarness := func(t *testing.T) harness {
		t.Helper()
		ctx := context.Background()
		s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
		e := watch.Evaluator{Store: s, Root: t.TempDir(), Rules: allRules, Clock: func() time.Time { return now }}
		if _, err := e.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		appendFact := func(fact wire.CgroupPidsFact) int64 {
			t.Helper()
			now = now.Add(time.Minute)
			body, err := json.Marshal(fact)
			if err != nil {
				t.Fatal(err)
			}
			cgPath := fact.CgroupPath
			var seq int64
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				var err error
				seq, err = tx.Append(event.Event{
					Kind:       wire.CgroupPidsKind,
					ObjectType: "cgroup",
					ObjectID:   &cgPath,
					At:         now,
					Payload:    body,
				})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			return seq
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
			notices, err := e.Pending(ctx, "operator-session")
			if err != nil {
				t.Fatal(err)
			}
			return notices
		}
		return harness{ctx: ctx, store: s, append: appendFact, pending: pending}
	}

	t.Run("silent_at_normal_10_lane_load_and_unlimited_max", func(t *testing.T) {
		h := newHarness(t)
		h.append(wire.CgroupPidsFact{
			SessionID:      "sess-1",
			CgroupPath:     "/sys/fs/cgroup",
			Limited:        true,
			PidsCurrent:    4698,
			PidsMax:        32768,
			PidsPeak:       4698,
			UtilizationPct: 14,
			UtilizationBps: 1433,
		})
		if notices := h.pending(); len(notices) != 0 {
			t.Fatalf("normal 10-lane load (14%%) must stay silent: %+v", notices)
		}

		h.append(wire.CgroupPidsFact{
			SessionID:   "sess-1",
			CgroupPath:  "/sys/fs/cgroup",
			Limited:     false,
			PidsCurrent: 25000,
		})
		if notices := h.pending(); len(notices) != 0 {
			t.Fatalf("unlimited pids.max=max must stay silent: %+v", notices)
		}
	})

	t.Run("opens_at_50_pct_dedups_and_clears_below_50_pct", func(t *testing.T) {
		h := newHarness(t)
		h.append(wire.CgroupPidsFact{
			SessionID:      "sess-1",
			CgroupPath:     "/sys/fs/cgroup",
			Limited:        true,
			PidsCurrent:    16384,
			PidsMax:        32768,
			PidsPeak:       16384,
			UtilizationPct: 50,
			UtilizationBps: 5000,
		})
		notices := h.pending()
		if len(notices) != 1 {
			t.Fatalf("want 1 alert at 50%%, got %d: %+v", len(notices), notices)
		}
		n := notices[0]
		if n.Bundle.RuleID != ruleID || n.Bundle.Severity != "high" || n.Bundle.Subject != "/sys/fs/cgroup" {
			t.Fatalf("unexpected notice metadata: %+v", n.Bundle)
		}
		alertID := n.AlertID

		// Second consecutive high sample deduplicates into the same episode.
		h.append(wire.CgroupPidsFact{
			SessionID:      "sess-1",
			CgroupPath:     "/sys/fs/cgroup",
			Limited:        true,
			PidsCurrent:    20000,
			PidsMax:        32768,
			PidsPeak:       20000,
			UtilizationPct: 61,
			UtilizationBps: 6103,
		})
		notices = h.pending()
		if len(notices) != 1 || notices[0].AlertID != alertID {
			t.Fatalf("expected deduplicated alert %s, got %+v", alertID, notices)
		}

		// Drop below 50% with zero fork failure delta resolves the episode.
		h.append(wire.CgroupPidsFact{
			SessionID:      "sess-1",
			CgroupPath:     "/sys/fs/cgroup",
			Limited:        true,
			PidsCurrent:    16000,
			PidsMax:        32768,
			PidsPeak:       20000,
			UtilizationPct: 48,
			UtilizationBps: 4882,
		})
		if notices := h.pending(); len(notices) != 0 {
			t.Fatalf("expected resolution below 50%%, got %+v", notices)
		}
	})

	t.Run("opens_on_fork_failures_max_delta_spike_and_clears_when_clean", func(t *testing.T) {
		h := newHarness(t)
		h.append(wire.CgroupPidsFact{
			SessionID:            "sess-1",
			CgroupPath:           "/sys/fs/cgroup",
			Limited:              true,
			PidsCurrent:          1200,
			PidsMax:              32768,
			PidsPeak:             32768,
			UtilizationPct:       3,
			UtilizationBps:       366,
			ForkFailuresMax:      2,
			ForkFailuresMaxDelta: 2,
		})
		if notices := h.pending(); len(notices) != 1 {
			t.Fatalf("want 1 alert on fork_failures_max_delta spike, got %d: %+v", len(notices), notices)
		}

		h.append(wire.CgroupPidsFact{
			SessionID:            "sess-1",
			CgroupPath:           "/sys/fs/cgroup",
			Limited:              true,
			PidsCurrent:          1200,
			PidsMax:              32768,
			PidsPeak:             32768,
			UtilizationPct:       3,
			UtilizationBps:       366,
			ForkFailuresMax:      2,
			ForkFailuresMaxDelta: 0,
		})
		if notices := h.pending(); len(notices) != 0 {
			t.Fatalf("expected resolution once fork_failures_max_delta == 0, got %+v", notices)
		}
	})
}
