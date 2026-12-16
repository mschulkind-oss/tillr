package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/mschulkind-oss/tillr-watch/internal/wire"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func TestResolvedElsewhereAfterRunRule(t *testing.T) {
	const ruleID = "drain-resolved-elsewhere-after-run"

	allRules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(allRules, func(r watch.Rule) bool { return r.ID == ruleID })
	if idx < 0 {
		t.Fatalf("missing %s rule in config/tillr/watch", ruleID)
	}
	rule := allRules[idx]
	if rule.Scope != "core" || rule.Severity != "warning" || !rule.Enabled ||
		rule.Delivery.Receiver != "triage" ||
		len(rule.Delivery.AlsoNotify) != 0 ||
		!slices.Equal(rule.Reads.Events, []string{wire.AllocateKind, wire.UpdateKind, wire.FixerProvedKind}) ||
		!slices.Equal(rule.Reads.Projections, []string{"items"}) ||
		!slices.Equal(rule.When.GroupByAny, []string{"item_id", "fixer_item", "object_id"}) ||
		rule.When.Pattern != watch.PredicateMatch ||
		rule.When.ClearWhen == nil ||
		rule.When.Window != 24*time.Hour ||
		!rule.When.KeepOnTerminalItem {
		t.Fatalf("unexpected %s configuration: %+v", ruleID, rule)
	}
	for _, text := range append([]string{rule.Guidance.Summary}, append(slices.Clone(rule.Guidance.Check), rule.Guidance.Do...)...) {
		if strings.Contains(strings.ToLower(text), "expected") {
			t.Fatalf("%s guidance calls a firing alarm expected: %q", ruleID, text)
		}
	}

	seedItemWithSource := func(ctx context.Context, t *testing.T, st *store.Store, itemID, state, intakeSource string, at time.Time) {
		t.Helper()
		if err := st.WriteTx(ctx, func(tx *store.Tx) error {
			var hasCol bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('items') WHERE name = 'intake_source')`).Scan(&hasCol); err != nil {
				return err
			}
			if !hasCol {
				if _, err := tx.Exec(`ALTER TABLE items ADD COLUMN intake_source TEXT NOT NULL DEFAULT ''`); err != nil {
					return err
				}
			}
			_, err := tx.Exec(
				`INSERT INTO items (item_id, title, state, intake_source, updated_at) VALUES (?, ?, ?, ?, ?)
				 ON CONFLICT(item_id) DO UPDATE SET state = excluded.state, intake_source = CASE WHEN excluded.intake_source != '' THEN excluded.intake_source ELSE items.intake_source END, updated_at = excluded.updated_at`,
				itemID, itemID, state, intakeSource, at.UnixMilli(),
			)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	seedItem := func(ctx context.Context, t *testing.T, st *store.Store, itemID, state string, at time.Time) {
		t.Helper()
		seedItemWithSource(ctx, t, st, itemID, state, "", at)
	}

	appendFixerProved := func(ctx context.Context, t *testing.T, st *store.Store, fixerID, green string, at time.Time) {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"fixer_item": fixerID,
			"green":      green,
			"proved_at":  at.UTC().Format(time.RFC3339),
			"checks":     []string{"lint-ci"},
		})
		if err != nil {
			t.Fatal(err)
		}
		id := fixerID
		if err := st.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{
				Kind:       wire.FixerProvedKind,
				ObjectType: "run",
				ObjectID:   &id,
				At:         at,
				Payload:    body,
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	appendRunAllocate := func(ctx context.Context, t *testing.T, st *store.Store, runID, itemID, laneID, seat string, at time.Time) {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"run_id":     runID,
			"item_id":    itemID,
			"lane_id":    laneID,
			"backend":    "pi",
			"seat":       seat,
			"node":       seat,
			"started_at": at.UTC().Format(time.RFC3339),
		})
		if err != nil {
			t.Fatal(err)
		}
		id := laneID
		if err := st.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{
				Kind:       wire.AllocateKind,
				ObjectType: "lane",
				ObjectID:   &id,
				At:         at,
				Payload:    body,
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	appendItemUpdateBy := func(ctx context.Context, t *testing.T, st *store.Store, itemID, state, resolvesVia, reason, by string, at time.Time) {
		t.Helper()
		seedItem(ctx, t, st, itemID, state, at)
		payload := map[string]any{
			"item_id":    itemID,
			"title":      itemID,
			"state":      state,
			"updated_at": at.UTC().Format(time.RFC3339),
		}
		if resolvesVia != "" {
			payload["resolves_via"] = resolvesVia
		}
		if reason != "" {
			payload["lifecycle_reason"] = reason
			payload["lifecycle_by"] = by
			payload["lifecycle_action"] = "state"
		}
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		id := itemID
		if err := st.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{
				Kind:       wire.UpdateKind,
				ObjectType: "item",
				ObjectID:   &id,
				At:         at,
				Payload:    body,
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	appendItemUpdate := func(ctx context.Context, t *testing.T, st *store.Store, itemID, state, resolvesVia, reason string, at time.Time) {
		t.Helper()
		appendItemUpdateBy(ctx, t, st, itemID, state, resolvesVia, reason, "tillr-drain", at)
	}

	t0 := time.Date(2026, 11, 23, 17, 35, 0, 0, time.UTC)

	newHarness := func(t *testing.T, rules []watch.Rule) (context.Context, *store.Store, *watch.Evaluator, *time.Time) {
		t.Helper()
		ctx := context.Background()
		st, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		now := t0
		e := &watch.Evaluator{Store: st, Root: t.TempDir(), Rules: rules, Clock: func() time.Time { return now }}
		if _, err := e.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		return ctx, st, e, &now
	}

	t.Run("resolved elsewhere after worker runs opens, stays open, and clears if reopened", func(t *testing.T) {
		ctx, st, e, now := newHarness(t, []watch.Rule{rule})
		const (
			itemID      = "item-request-3a0ae4fd31"
			resolvesVia = "commit:3ed0291d91"
		)
		seedItem(ctx, t, st, itemID, "in-queue", t0)

		appendRunAllocate(ctx, t, st, "run-item-request-3a0ae4fd31-a1-n1", itemID, "lane-1", "plan", t0.Add(time.Minute))
		appendItemUpdate(ctx, t, st, itemID, "blocked", "", "", t0.Add(2*time.Minute))
		appendRunAllocate(ctx, t, st, "run-item-request-3a0ae4fd31-a2-n1", itemID, "lane-2", "build", t0.Add(3*time.Minute))
		appendItemUpdate(ctx, t, st, itemID, "resolved-elsewhere", resolvesVia, "already fixed on base by commit 3ed0291d91", t0.Add(5*time.Minute))

		*now = t0.Add(6 * time.Minute)
		res, err := e.EvaluateRules(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(res) != 1 || res[0].Skipped != 0 {
			t.Fatalf("eval results = %+v, want Skipped=0", res)
		}
		notices, err := e.Pending(ctx, "foreground")
		if err != nil {
			t.Fatal(err)
		}
		if len(notices) != 1 || notices[0].Bundle.Subject != itemID {
			t.Fatalf("pending notices = %+v, want 1 for %s", notices, itemID)
		}
		summary := notices[0].Bundle.Guidance.Summary
		for _, want := range []string{itemID, resolvesVia} {
			if !strings.Contains(summary, want) {
				t.Fatalf("summary %q missing %q", summary, want)
			}
		}

		// Subsequent evaluation keeps the single episode open even though items.state == "resolved-elsewhere".
		*now = t0.Add(15 * time.Minute)
		if _, err := e.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		stSnap, err := e.ReadStatus(ctx, func(string) (bool, error) { return false, nil })
		if err != nil {
			t.Fatal(err)
		}
		if len(stSnap.Alerts) != 1 || stSnap.Alerts[0].State != "open" || stSnap.Alerts[0].Subject != itemID {
			t.Fatalf("status alerts after re-eval = %+v, want 1 open alert for %s", stSnap.Alerts, itemID)
		}

		// Reopening the item clears the alert because item.state is no longer resolved-elsewhere.
		appendItemUpdate(ctx, t, st, itemID, "in-queue", "", "reopened", t0.Add(20*time.Minute))
		*now = t0.Add(21 * time.Minute)
		if _, err := e.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		stSnap, err = e.ReadStatus(ctx, func(string) (bool, error) { return false, nil })
		if err != nil {
			t.Fatal(err)
		}
		if len(stSnap.Alerts) != 0 {
			t.Fatalf("alerts after reopen = %+v, want 0", stSnap.Alerts)
		}
	})

	t.Run("resolved without prior run, normal landings, cross-item events, and reverse order stay quiet", func(t *testing.T) {
		ctx, st, e, now := newHarness(t, []watch.Rule{rule})

		// Resolved elsewhere with no prior worker run.
		seedItem(ctx, t, st, "item-no-run", "in-queue", t0)
		appendItemUpdate(ctx, t, st, "item-no-run", "resolved-elsewhere", "commit:1111111", "fixed before dispatch", t0.Add(time.Minute))

		// Worker ran, then item landed or closed normally.
		seedItem(ctx, t, st, "item-landed", "in-queue", t0)
		appendRunAllocate(ctx, t, st, "run-item-landed-a1-n1", "item-landed", "lane-1", "build", t0.Add(2*time.Minute))
		appendItemUpdate(ctx, t, st, "item-landed", "landed", "", "", t0.Add(3*time.Minute))

		seedItem(ctx, t, st, "item-closed", "in-queue", t0)
		appendRunAllocate(ctx, t, st, "run-item-closed-a1-n1", "item-closed", "lane-2", "build", t0.Add(4*time.Minute))
		appendItemUpdate(ctx, t, st, "item-closed", "closed", "", "superseded", t0.Add(5*time.Minute))

		// Run on item-a must not arm item-b.
		seedItem(ctx, t, st, "item-a", "in-queue", t0)
		seedItem(ctx, t, st, "item-b", "in-queue", t0)
		appendRunAllocate(ctx, t, st, "run-item-a-a1-n1", "item-a", "lane-3", "build", t0.Add(6*time.Minute))
		appendItemUpdate(ctx, t, st, "item-b", "resolved-elsewhere", "commit:2222222", "fixed elsewhere", t0.Add(7*time.Minute))

		// Reverse order: resolved-elsewhere before run.allocate.
		seedItem(ctx, t, st, "item-reverse", "in-queue", t0)
		appendItemUpdate(ctx, t, st, "item-reverse", "resolved-elsewhere", "commit:3333333", "already done", t0.Add(8*time.Minute))
		appendRunAllocate(ctx, t, st, "run-item-reverse-a1-n1", "item-reverse", "lane-4", "build", t0.Add(9*time.Minute))

		*now = t0.Add(10 * time.Minute)
		res, err := e.EvaluateRules(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(res) != 1 || res[0].Skipped != 0 {
			t.Fatalf("eval results = %+v, want Skipped=0", res)
		}
		notices, err := e.Pending(ctx, "foreground")
		if err != nil {
			t.Fatal(err)
		}
		if len(notices) != 0 {
			t.Fatalf("unexpected alerts: %+v", notices)
		}
	})

	t.Run("TILLR-10 sync-design parent resolved by tillr-item/sync doc pointer stays quiet while boundary cases alert", func(t *testing.T) {
		ctx, st, e, now := newHarness(t, []watch.Rule{rule})

		// Exempt: sync-design parent with prior design run, resolved by tillr-item/sync via doc: pointer.
		const syncDesignID = "item-design-design-price-model"
		seedItemWithSource(ctx, t, st, syncDesignID, "in-queue", "sync-design", t0)
		appendRunAllocate(ctx, t, st, "run-item-design-design-price-model-a1-n1", syncDesignID, "lane-1", "design", t0.Add(time.Minute))
		appendItemUpdateBy(ctx, t, st, syncDesignID, "resolved-elsewhere", "doc:docs/design/price-model.md", "design stage reached built", "tillr-item/sync", t0.Add(2*time.Minute))

		// Must still alert: sync-design item resolved by a non-sync actor.
		const syncDesignByDrain = "item-design-by-drain"
		seedItemWithSource(ctx, t, st, syncDesignByDrain, "in-queue", "sync-design", t0)
		appendRunAllocate(ctx, t, st, "run-item-design-by-drain-a1-n1", syncDesignByDrain, "lane-2", "design", t0.Add(3*time.Minute))
		appendItemUpdateBy(ctx, t, st, syncDesignByDrain, "resolved-elsewhere", "doc:docs/design/other.md", "resolved by drain", "tillr-drain", t0.Add(4*time.Minute))

		// Must still alert: sync-design item resolved via commit: pointer.
		const syncDesignByCommit = "item-design-by-commit"
		seedItemWithSource(ctx, t, st, syncDesignByCommit, "in-queue", "sync-design", t0)
		appendRunAllocate(ctx, t, st, "run-item-design-by-commit-a1-n1", syncDesignByCommit, "lane-3", "design", t0.Add(5*time.Minute))
		appendItemUpdateBy(ctx, t, st, syncDesignByCommit, "resolved-elsewhere", "commit:abc1234", "design stage reached built", "tillr-item/sync", t0.Add(6*time.Minute))

		// Must still alert: non-sync-design item resolved via doc: pointer even by tillr-item/sync.
		const reqByDoc = "item-request-doc-resolved"
		seedItemWithSource(ctx, t, st, reqByDoc, "in-queue", "request", t0)
		appendRunAllocate(ctx, t, st, "run-item-request-doc-resolved-a1-n1", reqByDoc, "lane-4", "build", t0.Add(7*time.Minute))
		appendItemUpdateBy(ctx, t, st, reqByDoc, "resolved-elsewhere", "doc:docs/design/foo.md", "already covered", "tillr-item/sync", t0.Add(8*time.Minute))

		*now = t0.Add(10 * time.Minute)
		res, err := e.EvaluateRules(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(res) != 1 || res[0].Skipped != 0 {
			t.Fatalf("eval results = %+v, want Skipped=0", res)
		}
		notices, err := e.Pending(ctx, "foreground")
		if err != nil {
			t.Fatal(err)
		}
		got := make([]string, 0, len(notices))
		for _, n := range notices {
			got = append(got, n.Bundle.Subject)
		}
		slices.Sort(got)
		want := []string{syncDesignByCommit, syncDesignByDrain, reqByDoc}
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("TILLR-10 alert subjects = %v, want %v", got, want)
		}
	})

	t.Run("TILLR-28 pre-dispatch fixer proof stays quiet while unproved fixer resolved-elsewhere still alerts", func(t *testing.T) {
		ctx, st, e, now := newHarness(t, []watch.Rule{rule})

		// Exempt: trunk fixer allocated, then pre-dispatch proof resolves it with drain.fixer-proved.
		const provedFixer = "fixer-main-ba2a02c905b5-4a6d67"
		seedItemWithSource(ctx, t, st, provedFixer, "in-queue", "generated", t0)
		appendRunAllocate(ctx, t, st, "run-fixer-main-ba2a02c905b5-4a6d67-a1-n1", provedFixer, "lane-1", "build", t0.Add(time.Minute))
		appendItemUpdateBy(ctx, t, st, provedFixer, "resolved-elsewhere", "commit:d4170e8d1853", "every check the fixer names (lint-ci) passes on the trunk tip d4170e8d1853: another commit repaired the trunk", "drain", t0.Add(2*time.Minute))
		appendFixerProved(ctx, t, st, provedFixer, "d4170e8d1853", t0.Add(2*time.Minute))

		// Must still alert: trunk fixer resolved-elsewhere after run without drain.fixer-proved.
		const unprovedFixer = "fixer-main-deadbeef0000-111111"
		seedItemWithSource(ctx, t, st, unprovedFixer, "in-queue", "generated", t0)
		appendRunAllocate(ctx, t, st, "run-fixer-main-deadbeef0000-111111-a1-n1", unprovedFixer, "lane-2", "build", t0.Add(3*time.Minute))
		appendItemUpdateBy(ctx, t, st, unprovedFixer, "resolved-elsewhere", "commit:1234567890ab", "resolved without repository diff", "drain", t0.Add(4*time.Minute))

		*now = t0.Add(6 * time.Minute)
		res, err := e.EvaluateRules(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(res) != 1 || res[0].Skipped != 0 {
			t.Fatalf("eval results = %+v, want Skipped=0", res)
		}
		notices, err := e.Pending(ctx, "foreground")
		if err != nil {
			t.Fatal(err)
		}
		if len(notices) != 1 || notices[0].Bundle.Subject != unprovedFixer {
			t.Fatalf("TILLR-28 notices = %+v, want only %s", notices, unprovedFixer)
		}
	})

	t.Run("TILLR-187 sync-design pre-dispatch preflight graduation stays quiet while unexpected resolutions alert", func(t *testing.T) {
		ctx, st, e, now := newHarness(t, []watch.Rule{rule})

		// Exempt: sync-design parent with a prior run, resolved by drain's pre-dispatch trunk preflight via commit:.
		const preflightDesign = "item-design-preflight-graduated"
		seedItemWithSource(ctx, t, st, preflightDesign, "in-queue", "sync-design", t0)
		appendRunAllocate(ctx, t, st, "run-item-design-preflight-graduated-a1-n1", preflightDesign, "lane-1", "design", t0.Add(time.Minute))
		appendItemUpdateBy(ctx, t, st, preflightDesign, "resolved-elsewhere", "commit:5e6f7a8b9c0d", "pre-dispatch trunk preflight: design doc already graduated", "drain", t0.Add(2*time.Minute))

		// Must still alert: sync-design parent resolved by drain via doc: pointer (not the preflight shape).
		const drainDesignDoc = "item-design-drain-doc"
		seedItemWithSource(ctx, t, st, drainDesignDoc, "in-queue", "sync-design", t0)
		appendRunAllocate(ctx, t, st, "run-item-design-drain-doc-a1-n1", drainDesignDoc, "lane-2", "design", t0.Add(3*time.Minute))
		appendItemUpdateBy(ctx, t, st, drainDesignDoc, "resolved-elsewhere", "doc:docs/design/other.md", "pre-dispatch trunk preflight: design doc already graduated", "drain", t0.Add(4*time.Minute))

		// Must still alert: non-sync-design item resolved by drain's preflight via commit:.
		const requestPreflight = "item-request-preflight"
		seedItemWithSource(ctx, t, st, requestPreflight, "in-queue", "request", t0)
		appendRunAllocate(ctx, t, st, "run-item-request-preflight-a1-n1", requestPreflight, "lane-3", "build", t0.Add(5*time.Minute))
		appendItemUpdateBy(ctx, t, st, requestPreflight, "resolved-elsewhere", "commit:6f7a8b9c0d1e", "pre-dispatch trunk preflight: already on trunk", "drain", t0.Add(6*time.Minute))

		// Must still alert: sync-design item resolved by a non-drain actor via commit: (not the preflight).
		const designByOther = "item-design-by-other-commit"
		seedItemWithSource(ctx, t, st, designByOther, "in-queue", "sync-design", t0)
		appendRunAllocate(ctx, t, st, "run-item-design-by-other-commit-a1-n1", designByOther, "lane-4", "design", t0.Add(7*time.Minute))
		appendItemUpdateBy(ctx, t, st, designByOther, "resolved-elsewhere", "commit:7a8b9c0d1e2f", "resolved by hand", "tillr-item/sync", t0.Add(8*time.Minute))

		*now = t0.Add(10 * time.Minute)
		res, err := e.EvaluateRules(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(res) != 1 || res[0].Skipped != 0 {
			t.Fatalf("eval results = %+v, want Skipped=0", res)
		}
		notices, err := e.Pending(ctx, "foreground")
		if err != nil {
			t.Fatal(err)
		}
		got := make([]string, 0, len(notices))
		for _, n := range notices {
			got = append(got, n.Bundle.Subject)
		}
		slices.Sort(got)
		want := []string{drainDesignDoc, requestPreflight, designByOther}
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("TILLR-187 alert subjects = %v, want %v", got, want)
		}
	})

	t.Run("completed split parents are exempt but incomplete parents still alert", func(t *testing.T) {
		for _, tc := range []struct {
			name, partState string
			want            int
		}{{"completed", "landed", 0}, {"incomplete", "in-queue", 1}} {
			t.Run(tc.name, func(t *testing.T) {
				ctx, st, e, now := newHarness(t, []watch.Rule{rule})
				const parent = "item-request-split-rule"
				partID := fmt.Sprintf("item-part-%x", sha256.Sum256([]byte(parent+"\x00"+"part one")))
				if err := st.WriteTx(ctx, func(tx *store.Tx) error {
					if _, err := tx.Exec(`CREATE TABLE item_splits(parent_id TEXT PRIMARY KEY, statement BLOB)`); err != nil {
						return err
					}
					if _, err := tx.Exec(`INSERT INTO item_splits(parent_id, statement) VALUES (?, ?)`, parent, `{"parts":[{"label":"part one","required":true}]}`); err != nil {
						return err
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				seedItem(ctx, t, st, parent, "in-queue", t0)
				seedItem(ctx, t, st, partID, tc.partState, t0)
				appendRunAllocate(ctx, t, st, "run-split-parent-a1", parent, "lane-split", "build", t0.Add(time.Minute))
				appendItemUpdate(ctx, t, st, parent, "resolved-elsewhere", "commit:3ed0291d91", "split completion", t0.Add(2*time.Minute))
				*now = t0.Add(5 * time.Minute)
				if _, err := e.EvaluateRules(ctx); err != nil {
					t.Fatal(err)
				}
				notices, err := e.Pending(ctx, "foreground")
				if err != nil {
					t.Fatal(err)
				}
				if len(notices) != tc.want {
					t.Fatalf("alerts=%+v, want %d", notices, tc.want)
				}
			})
		}
	})

	t.Run("all config rules evaluate cleanly together", func(t *testing.T) {
		ctx, st, e, now := newHarness(t, allRules)
		const itemID = "item-request-all-rules"
		seedItem(ctx, t, st, itemID, "in-queue", t0)
		appendRunAllocate(ctx, t, st, "run-item-request-all-rules-a1-n1", itemID, "lane-1", "build", t0.Add(time.Minute))
		appendItemUpdate(ctx, t, st, itemID, "resolved-elsewhere", "commit:3ed0291d91", "already fixed on base", t0.Add(2*time.Minute))

		*now = t0.Add(5 * time.Minute)
		results, err := e.EvaluateRules(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, res := range results {
			if res.ID == ruleID && res.Diagnostic() != "" {
				t.Fatalf("unexpected diagnostic on %s: %+v", res.ID, res)
			}
			if res.Skipped != 0 {
				t.Fatalf("unexpected skipped events on %s: %+v", res.ID, res)
			}
		}
		notices, err := e.Pending(ctx, "foreground")
		if err != nil {
			t.Fatal(err)
		}
		if len(notices) != 1 || notices[0].Bundle.RuleID != ruleID || notices[0].Bundle.Subject != itemID {
			t.Fatalf("want only %s for %s across config/tillr/watch, got %+v", ruleID, itemID, notices)
		}
	})

	root := filepath.Clean(filepath.Join("..", ".."))
	policies, err := filepath.Glob(filepath.Join(root, "config", "tillr", "backend-policy*.json"))
	if err != nil || len(policies) == 0 {
		t.Fatalf("glob policies: %v (len=%d)", err, len(policies))
	}
	slices.Sort(policies)
	lintArgs := []string{"lint", root}
	for _, p := range policies {
		lintArgs = append(lintArgs, "--policy", p)
	}
	var lintOut, lintErr bytes.Buffer
	if code := run(t.Context(), lintArgs, &lintOut, &lintErr); code != 0 || lintErr.Len() != 0 {
		t.Fatalf("tillr watch lint failed: code=%d stdout=%q stderr=%q", code, lintOut.String(), lintErr.String())
	}
}
