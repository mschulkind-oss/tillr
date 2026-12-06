package item_test

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

func blobSHA1(content string) string {
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(content))
	h.Write([]byte(content))
	return fmt.Sprintf("%x", h.Sum(nil))
}

func stampDocForTest(t *testing.T, docPath, content string, live []vantage.Question, status string) string {
	t.Helper()
	out, err := vantage.StampDesignAudit(docPath, []byte(content), live, status)
	if err != nil {
		t.Fatalf("StampDesignAudit(%s): %v", docPath, err)
	}
	return string(out)
}

func readDesignRow(t *testing.T, s *store.Store, id string) (state, seat, rank string, waiting *item.WaitingOn) {
	t.Helper()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var rawWait string
		if err := r.QueryRow(`SELECT state, seat, rank, COALESCE(waiting_on, '') FROM items WHERE item_id = ?`, id).Scan(&state, &seat, &rank, &rawWait); err != nil {
			return err
		}
		if rawWait != "" {
			var w item.WaitingOn
			if err := json.Unmarshal([]byte(rawWait), &w); err != nil {
				return err
			}
			waiting = &w
		}
		return nil
	}); err != nil {
		t.Fatalf("readDesignRow(%s): %v", id, err)
	}
	return state, seat, rank, waiting
}

func TestDesignAuditColdSyncAndAutoTransitions(t *testing.T) {
	s := syncStore(t)

	idxJSON := func(oq1State, oq2State, upstreamState, ownStage string) vantage.VantageIndex {
		raw := fmt.Sprintf(`{
			"index": {
				"config": {
					"stages": {"SKETCH": "open", "PROVISIONAL": "open", "DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done"}
				},
				"documents": [
					{
						"path": "docs/design/audited.md",
						"status": "in-review",
						"stage": %q,
						"questions": [
							{"id": "OQ-A1", "state": %q, "title": "First"},
							{"id": "OQ-A2", "state": %q, "title": "Second"}
						]
					},
					{
						"path": "docs/design/prov.md",
						"status": "draft",
						"stage": "PROVISIONAL",
						"questions": [
							{"id": "OQ-P1", "state": "open", "title": "Prov OQ"}
						]
					},
					{
						"path": "docs/design/plan-ready.md",
						"status": "in-review",
						"stage": "DESIGN",
						"questions": [
							{"id": "OQ-R1", "state": "open", "title": "Ready OQ"}
						]
					},
					{
						"path": "docs/design/upstream.md",
						"status": "in-review",
						"stage": "DESIGN",
						"questions": [
							{"id": "OQ-UP1", "state": %q, "title": "Upstream OQ"}
						]
					},
					{
						"path": "docs/design/child.md",
						"status": "in-review",
						"stage": "DESIGN",
						"dependsOn": [
							{"raw": "./upstream.md#OQ-UP1", "target": "docs/design/upstream.md", "fragment": "OQ-UP1", "line": 4}
						],
						"questions": []
					}
				]
			}
		}`, ownStage, oq1State, oq2State, upstreamState)
		return vantage.ParseIndex([]byte(raw), "audit-fixture")
	}

	roadmap := strings.Join([]string{
		"# Roadmap",
		"- [Audited](design/audited.md)",
		"- [Provisional](design/prov.md)",
		"- [Plan Ready](design/plan-ready.md)",
		"- [Child](design/child.md)",
		"- [Upstream](design/upstream.md)",
	}, "\n")

	auditedBase := "---\ntitle: \"Audited\"\nstage: DESIGN\n---\n# Audited\nInitial body.\n"
	auditedStamped := stampDocForTest(t, "docs/design/audited.md", auditedBase, []vantage.Question{
		{ID: "OQ-A1", State: "open", SourceDoc: "docs/design/audited.md"},
		{ID: "OQ-A2", State: "open", SourceDoc: "docs/design/audited.md"},
	}, "")

	// PROVISIONAL doc stamped with plan-ready must still park in blocked (never take plan-ready).
	provBase := "---\ntitle: \"Provisional\"\nstage: PROVISIONAL\n---\n# Prov\n"
	provStamped := stampDocForTest(t, "docs/design/prov.md", provBase, []vantage.Question{
		{ID: "OQ-P1", State: "open", SourceDoc: "docs/design/prov.md"},
	}, vantage.DesignAuditStatusPlanReady)

	planReadyBase := "---\ntitle: \"Plan Ready\"\nstage: DESIGN\n---\n# Plan Ready\n"
	planReadyStamped := stampDocForTest(t, "docs/design/plan-ready.md", planReadyBase, []vantage.Question{
		{ID: "OQ-R1", State: "open", SourceDoc: "docs/design/plan-ready.md"},
	}, vantage.DesignAuditStatusPlanReady)

	upstreamBase := "---\ntitle: \"Upstream\"\nstage: DESIGN\n---\n# Upstream\n"
	childBase := "---\ntitle: \"Child\"\nstage: DESIGN\ndepends-on:\n  - ./upstream.md#OQ-UP1\n---\n# Child\n"
	childStamped := stampDocForTest(t, "docs/design/child.md", childBase, []vantage.Question{
		{ID: "OQ-UP1", State: "open", SourceDoc: "docs/design/upstream.md"},
	}, "")

	idx := idxJSON("open", "open", "open", "DESIGN")
	syncWithIndex(t, s, &idx, syncAt,
		doc("docs/roadmap.md", roadmap),
		doc("docs/design/audited.md", auditedStamped),
		doc("docs/design/prov.md", provStamped),
		doc("docs/design/plan-ready.md", planReadyStamped),
		doc("docs/design/upstream.md", upstreamBase),
		doc("docs/design/child.md", childStamped),
	)

	// Cold sync: audited, prov, and child are created directly in blocked with source=design-audit and rank="".
	for _, tc := range []struct {
		id         string
		wantReason string
	}{
		{"item-design-design-audited", "open-questions: OQ-A1, OQ-A2"},
		{"item-design-design-prov", "open-questions: OQ-P1"},
		{"item-design-design-child", "open-questions: docs/design/upstream.md#OQ-UP1"},
	} {
		st, seat, rank, w := readDesignRow(t, s, tc.id)
		if st != "blocked" || seat != "design" || rank != "" {
			t.Fatalf("%s cold sync = (state=%q seat=%q rank=%q), want blocked/design/\"\"", tc.id, st, seat, rank)
		}
		if w == nil || w.Waiter != "owner" || w.Reason != tc.wantReason || w.Source != item.DesignAuditWaitSource {
			t.Fatalf("%s waiting_on = %+v, want owner/%q/%q", tc.id, w, tc.wantReason, item.DesignAuditWaitSource)
		}
	}

	// plan-ready on DESIGN doc creates in-queue on seat=plan.
	if st, seat, rank, w := readDesignRow(t, s, "item-design-design-plan-ready"); st != "in-queue" || seat != "plan" || rank == "" || w != nil {
		t.Fatalf("plan-ready row = (%q %q %q %+v), want in-queue/plan/ranked/nil", st, seat, rank, w)
	}

	// Unstamped upstream creates in-queue on seat=design.
	if st, seat, rank, w := readDesignRow(t, s, "item-design-design-upstream"); st != "in-queue" || seat != "design" || rank == "" || w != nil {
		t.Fatalf("upstream row = (%q %q %q %+v), want in-queue/design/ranked/nil", st, seat, rank, w)
	}

	// Existing in-queue row auto-parks when design-audit: lands on upstream.
	upstreamStamped := stampDocForTest(t, "docs/design/upstream.md", upstreamBase, []vantage.Question{
		{ID: "OQ-UP1", State: "open", SourceDoc: "docs/design/upstream.md"},
	}, "")
	rep := syncWithIndex(t, s, &idx, syncAt.Add(time.Minute),
		doc("docs/roadmap.md", roadmap),
		doc("docs/design/audited.md", auditedStamped),
		doc("docs/design/prov.md", provStamped),
		doc("docs/design/plan-ready.md", planReadyStamped),
		doc("docs/design/upstream.md", upstreamStamped),
		doc("docs/design/child.md", childStamped),
	)
	if st, _, rank, w := readDesignRow(t, s, "item-design-design-upstream"); st != "blocked" || rank != "" || w == nil || w.Source != item.DesignAuditWaitSource {
		t.Fatalf("upstream auto-park = (%q %q %+v), parked=%v", st, rank, w, rep.Parked)
	}

	// Partial OQ answer: OQ-A1 answered, OQ-A2 still open -> audited auto-unparks to in-queue (seat=design).
	idxPartial := idxJSON("answered", "open", "open", "DESIGN")
	syncWithIndex(t, s, &idxPartial, syncAt.Add(2*time.Minute),
		doc("docs/roadmap.md", roadmap),
		doc("docs/design/audited.md", auditedStamped),
		doc("docs/design/prov.md", provStamped),
		doc("docs/design/plan-ready.md", planReadyStamped),
		doc("docs/design/upstream.md", upstreamStamped),
		doc("docs/design/child.md", childStamped),
	)
	if st, seat, rank, w := readDesignRow(t, s, "item-design-design-audited"); st != "in-queue" || seat != "design" || rank == "" || w != nil {
		t.Fatalf("partial OQ answer unpark = (%q %q %q %+v)", st, seat, rank, w)
	}

	// Re-stamp audited for remaining OQ-A2 -> auto-parks again.
	auditedReStamped := stampDocForTest(t, "docs/design/audited.md", auditedBase, []vantage.Question{
		{ID: "OQ-A2", State: "open", SourceDoc: "docs/design/audited.md"},
	}, "")
	syncWithIndex(t, s, &idxPartial, syncAt.Add(3*time.Minute),
		doc("docs/roadmap.md", roadmap),
		doc("docs/design/audited.md", auditedReStamped),
		doc("docs/design/prov.md", provStamped),
		doc("docs/design/plan-ready.md", planReadyStamped),
		doc("docs/design/upstream.md", upstreamStamped),
		doc("docs/design/child.md", childStamped),
	)
	if st, _, _, _ := readDesignRow(t, s, "item-design-design-audited"); st != "blocked" {
		t.Fatalf("re-stamped audited state = %q, want blocked", st)
	}

	// Full OQ answer + DECIDED stage (even with stale design-audit still in frontmatter) -> unparks to in-queue on seat=plan.
	idxFull := idxJSON("answered", "answered", "answered", "DECIDED")
	syncWithIndex(t, s, &idxFull, syncAt.Add(4*time.Minute),
		doc("docs/roadmap.md", roadmap),
		doc("docs/design/audited.md", auditedReStamped),
		doc("docs/design/prov.md", provStamped),
		doc("docs/design/plan-ready.md", planReadyStamped),
		doc("docs/design/upstream.md", upstreamStamped),
		doc("docs/design/child.md", childStamped),
	)
	if st, seat, rank, w := readDesignRow(t, s, "item-design-design-audited"); st != "in-queue" || seat != "plan" || rank == "" || w != nil {
		t.Fatalf("full OQ answer unpark to plan = (%q %q %q %+v)", st, seat, rank, w)
	}
	// Upstream depends-on OQ answered -> child (whose own bytes did not change) auto-unparks!
	if st, seat, rank, w := readDesignRow(t, s, "item-design-design-child"); st != "in-queue" || seat != "design" || rank == "" || w != nil {
		t.Fatalf("upstream OQ answer unpark on child = (%q %q %q %+v)", st, seat, rank, w)
	}

	// Substantive doc edit unparks prov even while OQ-P1 remains open.
	provEdited := strings.Replace(provStamped, "# Prov\n", "# Prov\nSubstantive edit.\n", 1)
	syncWithIndex(t, s, &idxFull, syncAt.Add(5*time.Minute),
		doc("docs/roadmap.md", roadmap),
		doc("docs/design/audited.md", auditedReStamped),
		doc("docs/design/prov.md", provEdited),
		doc("docs/design/plan-ready.md", planReadyStamped),
		doc("docs/design/upstream.md", upstreamStamped),
		doc("docs/design/child.md", childStamped),
	)
	if st, seat, rank, w := readDesignRow(t, s, "item-design-design-prov"); st != "in-queue" || seat != "design" || rank == "" || w != nil {
		t.Fatalf("substantive edit unpark on prov = (%q %q %q %+v)", st, seat, rank, w)
	}
}

func TestDesignAuditManualHoldPreservedAndIceboxPrecedence(t *testing.T) {
	s := syncStore(t)

	rawIdx := `{
		"index": {
			"config": {"stages": {"DESIGN": "open", "DECIDED": "ready"}},
			"documents": [
				{"path": "docs/design/manual.md", "status": "in-review", "stage": "DESIGN", "questions": []},
				{"path": "docs/design/ice.md", "status": "in-review", "stage": "DESIGN", "questions": [{"id": "OQ-I1", "state": "open", "title": "Ice OQ"}]}
			]
		}
	}`
	idx := vantage.ParseIndex([]byte(rawIdx), "manual-icebox")

	iceBase := "---\ntitle: \"Ice\"\nstage: DESIGN\n---\n# Ice\n"
	iceStamped := stampDocForTest(t, "docs/design/ice.md", iceBase, []vantage.Question{
		{ID: "OQ-I1", State: "open", SourceDoc: "docs/design/ice.md"},
	}, "")

	roadmapSpine := "# Roadmap\n- [Manual](design/manual.md)\n- [Ice](design/ice.md)\n"
	roadmapIcebox := "# Roadmap\n- [Manual](design/manual.md)\n## Icebox\n- [Ice](design/ice.md)\n"

	syncWithIndex(t, s, &idx, syncAt,
		doc("docs/roadmap.md", roadmapSpine),
		doc("docs/design/manual.md", "---\ntitle: \"Manual\"\nstage: DESIGN\n---\n# Manual\n"),
		doc("docs/design/ice.md", iceStamped),
	)

	// Manually block item-design-design-manual with source != design-audit.
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.SetState(context.Background(), tx, "item-design-design-manual", "blocked", syncAt.Add(time.Minute), item.WaitingOn{
			Waiter: "owner",
			Reason: "operator hold",
			Source: "state",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Move ice.md into ## Icebox -> icebox takes precedence over design-audit.
	syncWithIndex(t, s, &idx, syncAt.Add(2*time.Minute),
		doc("docs/roadmap.md", roadmapIcebox),
		doc("docs/design/manual.md", "---\ntitle: \"Manual\"\nstage: DESIGN\n---\n# Manual\n"),
		doc("docs/design/ice.md", iceStamped),
	)
	if st, _, _, w := readDesignRow(t, s, "item-design-design-manual"); st != "blocked" || w == nil || w.Reason != "operator hold" || w.Source != "state" {
		t.Fatalf("manual hold was altered: state=%q waiting=%+v", st, w)
	}
	if st, _, _, w := readDesignRow(t, s, "item-design-design-ice"); st != "blocked" || w == nil || w.Reason != "icebox" {
		t.Fatalf("icebox precedence failed: state=%q waiting=%+v", st, w)
	}

	// Move ice.md back out of ## Icebox while design-audit is still fresh -> stays blocked with source=design-audit.
	syncWithIndex(t, s, &idx, syncAt.Add(3*time.Minute),
		doc("docs/roadmap.md", roadmapSpine),
		doc("docs/design/manual.md", "---\ntitle: \"Manual\"\nstage: DESIGN\n---\n# Manual\n"),
		doc("docs/design/ice.md", iceStamped),
	)
	if st, _, rank, w := readDesignRow(t, s, "item-design-design-ice"); st != "blocked" || rank != "" || w == nil || w.Source != item.DesignAuditWaitSource {
		t.Fatalf("moving out of icebox with fresh audit = (%q %q %+v), want blocked/\"\"/design-audit", st, rank, w)
	}
	// Manual hold still preserved!
	if st, _, _, w := readDesignRow(t, s, "item-design-design-manual"); st != "blocked" || w == nil || w.Reason != "operator hold" {
		t.Fatalf("manual hold unparked or altered: state=%q waiting=%+v", st, w)
	}
}

func TestDesignAuditCompanionPlanPrecedenceAndStandaloneLanding(t *testing.T) {
	s := syncStore(t)

	unheldParent := "---\ntitle: \"Unheld Slice\"\nstage: DESIGN\n---\n# Unheld Slice\n<!-- vantage: question id=OQ-U1 -->\n"
	heldParent := "---\ntitle: \"All Held\"\nstage: DESIGN\n---\n# All Held\n<!-- vantage: question id=OQ-H1 -->\n"

	unheldPlan := fmt.Sprintf(`---
title: "Unheld Plan"
stage: DECIDED
planning-actions: none
depends-on:
  - unheld.md
---
**Design stamped at:** `+"`%s`"+`

## Tasks

### Task u1: Independent slice
- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Works.

### Task u2: Dependent slice
- **After:** none
- **Seat:** build
- **Waits on questions:** `+"`docs/design/unheld.md#OQ-U1`"+`
- **Criteria:**
  - **c1:** Works after OQ-U1.
`, blobSHA1(unheldParent))

	heldPlan := fmt.Sprintf(`---
title: "Held Plan"
stage: DECIDED
planning-actions: none
depends-on:
  - held.md
---
**Design stamped at:** `+"`%s`"+`

## Tasks

### Task h1: Held slice
- **After:** none
- **Seat:** build
- **Waits on questions:** `+"`docs/design/held.md#OQ-H1`"+`
- **Criteria:**
  - **c1:** Works after OQ-H1.
`, blobSHA1(heldParent))

	rawIdx := `{
		"index": {
			"config": {"stages": {"DESIGN": "open", "DECIDED": "ready"}},
			"documents": [
				{"path": "docs/design/unheld.md", "status": "in-review", "stage": "DESIGN", "questions": [{"id": "OQ-U1", "state": "open", "title": "U1"}]},
				{"path": "docs/design/unheld-plan.md", "status": "accepted", "stage": "DECIDED", "questions": []},
				{"path": "docs/design/held.md", "status": "in-review", "stage": "DESIGN", "questions": [{"id": "OQ-H1", "state": "open", "title": "H1"}]},
				{"path": "docs/design/held-plan.md", "status": "accepted", "stage": "DECIDED", "questions": []}
			]
		}
	}`
	idx := vantage.ParseIndex([]byte(rawIdx), "companion-precedence")

	syncWithIndex(t, s, &idx, syncAt,
		doc("docs/roadmap.md", "# Roadmap\n- [Unheld](design/unheld.md)\n- [Held](design/held.md)\n"),
		doc("docs/design/unheld.md", unheldParent),
		doc("docs/design/unheld-plan.md", unheldPlan),
		doc("docs/design/held.md", heldParent),
		doc("docs/design/held-plan.md", heldPlan),
	)

	// Unheld slice keeps parent on in-queue / seat=plan (Row 5).
	if st, seat, rank, w := readDesignRow(t, s, "item-design-design-unheld"); st != "in-queue" || seat != "plan" || rank == "" || w != nil {
		t.Fatalf("unheld companion parent = (%q %q %q %+v), want in-queue/plan/ranked/nil", st, seat, rank, w)
	}
	// All-OQ-held companion plan parks parent in blocked with source=design-audit (Row 6).
	if st, seat, rank, w := readDesignRow(t, s, "item-design-design-held"); st != "blocked" || seat != "design" || rank != "" || w == nil || w.Source != item.DesignAuditWaitSource {
		t.Fatalf("all-held companion parent = (%q %q %q %+v), want blocked/design/\"\"/design-audit", st, seat, rank, w)
	}

	// Standalone SyncDesignLanding with fresh design-audit creates directly in blocked with rank="".
	standaloneBase := "---\ntitle: \"Standalone Audited\"\nstage: DESIGN\n---\n# Standalone\n"
	standaloneStamped := stampDocForTest(t, "docs/design/standalone-audited.md", standaloneBase, []vantage.Question{
		{ID: "OQ-S1", State: "open", SourceDoc: "docs/design/standalone-audited.md"},
	}, "")
	standaloneIdx := vantage.ParseIndex([]byte(`{
		"index": {
			"config": {"stages": {"DESIGN": "open", "DECIDED": "ready"}},
			"documents": [
				{"path": "docs/design/standalone-audited.md", "status": "in-review", "stage": "DESIGN", "questions": [{"id": "OQ-S1", "state": "open", "title": "S1"}]}
			]
		}
	}`), "standalone-audit")

	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		rep, err := item.SyncDesignLanding(context.Background(), tx, item.SyncDesignLandingInput{
			DocPath:    "docs/design/standalone-audited.md",
			DocContent: []byte(standaloneStamped),
			At:         syncAt.Add(time.Minute),
			Index:      &standaloneIdx,
		})
		if err != nil {
			return err
		}
		if len(rep.Created) != 1 || rep.Created[0] != "item-design-design-standalone-audited" {
			t.Fatalf("SyncDesignLanding created = %v", rep.Created)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if st, seat, rank, w := readDesignRow(t, s, "item-design-design-standalone-audited"); st != "blocked" || seat != "design" || rank != "" || w == nil || w.Source != item.DesignAuditWaitSource {
		t.Fatalf("SyncDesignLanding cold audit = (%q %q %q %+v)", st, seat, rank, w)
	}

	// Answering OQ-S1 unparks standalone item via SyncDesignLanding.
	standaloneAnsweredIdx := vantage.ParseIndex([]byte(`{
		"index": {
			"config": {"stages": {"DESIGN": "open", "DECIDED": "ready"}},
			"documents": [
				{"path": "docs/design/standalone-audited.md", "status": "accepted", "stage": "DECIDED", "questions": [{"id": "OQ-S1", "state": "answered", "title": "S1"}]}
			]
		}
	}`), "standalone-answered")
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		rep, err := item.SyncDesignLanding(context.Background(), tx, item.SyncDesignLandingInput{
			DocPath:    "docs/design/standalone-audited.md",
			DocContent: []byte(standaloneStamped),
			At:         syncAt.Add(2 * time.Minute),
			Index:      &standaloneAnsweredIdx,
		})
		if err != nil {
			return err
		}
		if len(rep.Unparked) != 1 || rep.Unparked[0] != "item-design-design-standalone-audited" {
			t.Fatalf("SyncDesignLanding unparked = %v", rep.Unparked)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if st, seat, rank, w := readDesignRow(t, s, "item-design-design-standalone-audited"); st != "in-queue" || seat != "plan" || rank == "" || w != nil {
		t.Fatalf("SyncDesignLanding after answer = (%q %q %q %+v)", st, seat, rank, w)
	}
}
