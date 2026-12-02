package settleddecisions

import (
	"reflect"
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
	if d := idx["ADR-04"]; d.Authority != AuthorityOwner || d.Source != "docs/a.md#decision-ledger" {
		t.Errorf("duplicate ID: %+v", d)
	}
	if d := idx["OQ-DONE"]; d.Authority != AuthorityOwner || d.Source != "docs/a.md#OQ-DONE" || d.Summary != "Ship it." {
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
