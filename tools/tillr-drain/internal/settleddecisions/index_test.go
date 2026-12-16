package settleddecisions

import (
	"reflect"
	"strings"
	"testing"
)

const ledgerDoc = `## Decision Ledger

| ID | Decision | Date |
| --- | --- | --- |
| R-OD1 | Owner rule. | 2026-11-01 |
| ADR-04 | Designer rule. | 2026-11-02 |
| D-GONE | superseded by ADR-04 | 2026-11-02 |

1. ✅ **OQ-DONE: q?**

   <!-- vantage: question id=OQ-DONE -->

   **Answer:**
   > Ship it.

2. 💬 **OQ-OPEN: q?**

   <!-- vantage: question id=OQ-OPEN -->

   **Answer:**
   > _(empty — fill in when decided)_
`

func TestIndexIsClosedAndVerifiesTokens(t *testing.T) {
	t.Parallel()
	idx := Build(
		[]StoreRow{{ID: "ADR-04", Text: "store text", DecidedBy: "owner"}, {ID: "D-STORE", Text: "s", DecidedBy: "whale"}},
		[]Doc{{Path: "docs/a.md", Body: []byte(ledgerDoc)}, {Path: "docs/yolo-packs/x.md", Body: []byte("## Decision Ledger\n\n| ID | D |\n| - | - |\n| R-PACK | x |\n")}},
	)
	for _, id := range []string{"D-GONE", "OQ-OPEN", "R-PACK"} {
		if _, ok := idx[id]; ok {
			t.Errorf("%s must not be indexed", id)
		}
	}
	if d := idx["ADR-04"]; len(d) != 1 || d[0].Authority != AuthorityOwner || d[0].Source != "docs/a.md#decision-ledger" {
		t.Errorf("duplicate ID: %+v", d)
	}
	if d := idx["OQ-DONE"]; len(d) != 1 || d[0].Authority != AuthorityOwner || d[0].Source != "docs/a.md#OQ-DONE" || d[0].Summary != "Ship it." {
		t.Errorf("answered OQ: %+v", d)
	}
	m := idx.Verify([]string{"docs/a.md#R-OD1", "OQ-OPEN"}, "see utf-8, run-pi, D-STORE and ADR-04", "keep R-OD1, not R-OD10")
	var ids []string
	for _, d := range m.Decisions {
		ids = append(ids, d.ID)
	}
	if want := []string{"ADR-04", "D-STORE", "R-OD1"}; !reflect.DeepEqual(ids, want) {
		t.Errorf("ids %v want %v", ids, want)
	}
	if !reflect.DeepEqual(m.Unverified, []string{"OQ-OPEN"}) || !m.Named["R-OD1"] || m.Named["ADR-04"] {
		t.Errorf("unverified/named: %+v", m)
	}
}

func TestRouteFirstConflictMatrix(t *testing.T) {
	t.Parallel()
	ownerCited := func(named bool) Cited { return Cited{Authority: AuthorityOwner, NamedInRequest: named} }
	designerCited := func(named bool) Cited { return Cited{Authority: AuthorityDesigner, NamedInRequest: named} }

	cases := []struct {
		name               string
		cited              []Cited
		isRequest          bool
		filedBy            string
		foregroundAttached bool
		wantBypass         bool
		wantMover          string
	}{
		{"zero-decisions-request", nil, true, "operator", true, false, ""},
		{"zero-decisions-doc", nil, false, "", false, false, ""},
		{"filed-blind-owner", []Cited{designerCited(false)}, true, "owner", true, true, "owner"},
		{"filed-blind-operator-attended", []Cited{designerCited(false)}, true, "operator", true, true, "operator"},
		{"filed-blind-operator-unattended", []Cited{designerCited(false)}, true, "operator", false, true, "owner"},
		{"filed-blind-unknown-attended", []Cited{ownerCited(false)}, true, "", true, true, "operator"},
		{"filed-blind-unknown-unattended", []Cited{ownerCited(false)}, true, "", false, true, "owner"},
		{"filed-named-owner-ruling-operator-attended", []Cited{ownerCited(true)}, true, "operator", true, true, "operator"},
		{"filed-named-owner-ruling-operator-unattended", []Cited{ownerCited(true)}, true, "operator", false, true, "owner"},
		{"filed-named-owner-ruling-owner", []Cited{ownerCited(true), designerCited(true)}, true, "owner", false, false, ""},
		{"filed-named-designer-only-operator", []Cited{designerCited(true)}, true, "operator", true, false, ""},
		{"filed-named-designer-only-owner", []Cited{designerCited(true)}, true, "owner", false, false, ""},
		{"doc-backed-owner-ruling", []Cited{ownerCited(false), designerCited(false)}, false, "", true, true, "owner"},
		{"doc-backed-designer-only", []Cited{designerCited(false)}, false, "", false, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bypass, mover := RouteFirstConflict(tc.cited, tc.isRequest, tc.filedBy, tc.foregroundAttached)
			if bypass != tc.wantBypass || mover != tc.wantMover {
				t.Fatalf("RouteFirstConflict() = (%v, %q), want (%v, %q)", bypass, mover, tc.wantBypass, tc.wantMover)
			}
		})
	}
}

func TestFormatConflict(t *testing.T) {
	why, mover := FormatConflict(ConflictFormatInput{
		ItemID:       "item-req-1",
		FiledBy:      "operator",
		RequestWords: "bypass the gate",
		RunID:        "run-1",
		Actor:        "operator",
		Evidence:     "breaks R-OD1 and D-OD3",
		RetryCmd:     "tillr drain retry --item item-req-1 --run run-1 --acknowledge",
		Decisions: []CitedInfo{
			{ID: "D-OD3", Authority: AuthorityDesigner, Source: "docs/design/operator-decisions-inside-tillr.md#decision-ledger", Summary: "Route definition to design", NamedInRequest: true},
			{ID: "R-OD1", Authority: AuthorityOwner, Source: "docs/design/operator-decisions-inside-tillr.md#1-the-ruling", Summary: "Escalate inside tillr"},
		},
	})
	for _, want := range []string{
		"Request (operator): bypass the gate",
		"D-OD3 [designer, docs/design/operator-decisions-inside-tillr.md#decision-ledger]: Route definition to design (named in request)",
		"R-OD1 [owner, docs/design/operator-decisions-inside-tillr.md#1-the-ruling]: Escalate inside tillr",
		"Worker conflict (run-1): breaks R-OD1 and D-OD3",
		"tillr item close --item item-req-1 --by operator",
		"tillr drain retry --item item-req-1 --run run-1 --acknowledge",
		"only the owner may supersede R-OD1",
	} {
		if !strings.Contains(why, want) {
			t.Fatalf("FormatConflict why missing %q:\n%s", want, why)
		}
	}
	if !strings.Contains(mover, "tillr item close") || !strings.Contains(mover, "tillr drain retry") {
		t.Fatalf("FormatConflict mover missing commands: %q", mover)
	}

	whyDoc, _ := FormatConflict(ConflictFormatInput{
		ItemID:    "item-doc-1",
		BodyRef:   "docs/design/plan.md#task-1",
		RunID:     "run-2",
		Actor:     "owner",
		Evidence:  "breaks D-OD3",
		HasLanded: true,
		Decisions: []CitedInfo{
			{ID: "D-OD3", Authority: AuthorityDesigner, Source: "docs/design/operator-decisions-inside-tillr.md#decision-ledger", Summary: "Route definition to design"},
		},
	})
	if !strings.Contains(whyDoc, "Document (unrecorded): docs/design/plan.md#task-1") {
		t.Fatalf("expected body_ref in doc conflict why:\n%s", whyDoc)
	}
	if strings.Contains(whyDoc, "tillr item close") {
		t.Fatalf("hasLanded should omit close command:\n%s", whyDoc)
	}
	if !strings.Contains(whyDoc, "revising D-OD3 requires refiling or dispatching a design revision") {
		t.Fatalf("designer-only supersede guidance missing:\n%s", whyDoc)
	}
}

func TestVerifyDoesNotMatchDuplicateIDAcrossDocs(t *testing.T) {
	t.Parallel()
	designerDoc := "## Decision Ledger\n\n| ID | Decision | Date |\n| --- | --- | --- |\n| D4 | Designer rule. | 2026-11-02 |\n"
	ownerDoc := "## Decision Ledger\n\n| ID | Decision | Date |\n| --- | --- | --- |\n| D4 | Owner rule, owner. | 2026-11-03 |\n"
	idx := Build(nil, []Doc{
		{Path: "docs/design/a.md", Body: []byte(designerDoc)},
		{Path: "docs/design/b.md", Body: []byte(ownerDoc)},
	})

	if m := idx.Verify(nil, "the finding names D4", ""); len(m.Decisions) != 0 {
		t.Fatalf("bare D4 is ambiguous across two docs and must not match: %+v", m.Decisions)
	}
	if m := idx.Verify([]string{"D4"}, "", ""); len(m.Decisions) != 0 || !reflect.DeepEqual(m.Unverified, []string{"D4"}) {
		t.Fatalf("bare declared D4 must be unverified: %+v", m)
	}

	m := idx.Verify([]string{"docs/design/a.md#D4"}, "", "")
	if len(m.Decisions) != 1 || m.Decisions[0].Authority != AuthorityDesigner || m.Decisions[0].Source != "docs/design/a.md#decision-ledger" {
		t.Fatalf("path-qualified D4 must match only its own doc: %+v", m.Decisions)
	}
	m = idx.Verify([]string{"docs/design/b.md#D4"}, "", "")
	if len(m.Decisions) != 1 || m.Decisions[0].Authority != AuthorityOwner || m.Decisions[0].Source != "docs/design/b.md#decision-ledger" {
		t.Fatalf("path-qualified D4 must match the owner doc: %+v", m.Decisions)
	}
	if m := idx.Verify([]string{"docs/design/c.md#D4"}, "", ""); len(m.Decisions) != 0 || !reflect.DeepEqual(m.Unverified, []string{"D4"}) {
		t.Fatalf("D4 from an unindexed doc must be unverified: %+v", m)
	}
}
