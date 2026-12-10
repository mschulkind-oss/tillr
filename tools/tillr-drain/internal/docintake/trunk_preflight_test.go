package docintake

import (
	"strings"
	"testing"
)

func TestEvaluateTrunkPreflight(t *testing.T) {
	t.Parallel()

	docs := map[string]string{
		"docs/design/open.md":               "---\ntitle: Open\nstatus: in-review\nstage: DESIGN\n---\n# Open\n",
		"docs/design/decided.md":            "---\ntitle: Decided\nstatus: accepted\nstage: DECIDED\n---\n# Decided\n",
		"docs/design/decided-built.md":      "---\ntitle: DecidedBuilt\nstatus: accepted\nstage: DECIDED\n---\n# DecidedBuilt\n",
		"docs/design/decided-built-plan.md": "---\ntitle: Plan\nstatus: accepted\nstage: BUILT\n---\n# Plan\n",
		"docs/design/built.md":              "---\ntitle: Built\nstatus: accepted\nstage: BUILT\n---\n# Built\n",
		"docs/design/graduated.md":          "---\ntitle: Grad\nstatus: accepted\nstage: GRADUATED\n---\n# Grad\n",
		"docs/design/superseded.md":         "---\ntitle: Old\nstatus: superseded\nstage: SUPERSEDED\n---\n# Old\n",
		"docs/design/active-plan.md":        "---\ntitle: Active Plan\nstatus: accepted\nstage: DECIDED\n---\n# Active Plan\n",
	}
	readDoc := func(rel string) (string, bool) {
		v, ok := docs[rel]
		return v, ok
	}

	cases := []struct {
		name         string
		in           TrunkPreflightInput
		wantResolved bool
		wantContain  string
	}{
		{
			name:         "open DESIGN doc proceeds",
			in:           TrunkPreflightInput{ItemID: "item-design-open", Seat: "design", DesignDoc: "docs/design/open.md"},
			wantResolved: false,
		},
		{
			name:         "DECIDED doc without BUILT plan proceeds for plan seat",
			in:           TrunkPreflightInput{ItemID: "item-design-decided", Seat: "plan", DesignDoc: "docs/design/decided.md"},
			wantResolved: false,
		},
		{
			name:         "DECIDED doc with BUILT companion plan retires",
			in:           TrunkPreflightInput{ItemID: "item-design-decided-built", Seat: "plan", DesignDoc: "docs/design/decided-built.md"},
			wantResolved: true,
			wantContain:  "companion plan docs/design/decided-built-plan.md is already BUILT",
		},
		{
			name:         "BUILT design doc retires design seat",
			in:           TrunkPreflightInput{ItemID: "item-design-built", Seat: "design", DesignDoc: "docs/design/built.md"},
			wantResolved: true,
			wantContain:  "design doc docs/design/built.md is already BUILT",
		},
		{
			name:         "SUPERSEDED design doc retires plan seat",
			in:           TrunkPreflightInput{ItemID: "item-design-superseded", Seat: "plan", DesignDoc: "docs/design/superseded.md"},
			wantResolved: true,
			wantContain:  "design doc docs/design/superseded.md is already SUPERSEDED",
		},
		{
			name:         "comment item is never short-circuited",
			in:           TrunkPreflightInput{ItemID: "comment-1", Seat: "design", DesignDoc: "docs/design/built.md", IsComment: true},
			wantResolved: false,
		},
		{
			name:         "conflict answer is never short-circuited",
			in:           TrunkPreflightInput{ItemID: "item-design-built", Seat: "design", DesignDoc: "docs/design/built.md", HasBlockConflict: true},
			wantResolved: false,
		},
		{
			name:         "graduation item proceeds on BUILT doc",
			in:           TrunkPreflightInput{ItemID: "item-graduate-built", Seat: "plan", DesignDoc: "docs/design/built.md"},
			wantResolved: false,
		},
		{
			name:         "graduation item retires on GRADUATED doc",
			in:           TrunkPreflightInput{ItemID: "item-graduate-graduated", Seat: "plan", DesignDoc: "docs/design/graduated.md"},
			wantResolved: true,
			wantContain:  "design doc docs/design/graduated.md is already GRADUATED",
		},
		{
			name:         "companion plan task retires when plan is BUILT",
			in:           TrunkPreflightInput{ItemID: "item-feat-t1", Seat: "build", BodyRef: "docs/design/decided-built-plan.md#task-t1"},
			wantResolved: true,
			wantContain:  "companion plan docs/design/decided-built-plan.md is already BUILT",
		},
		{
			name:         "companion plan task proceeds when plan is DECIDED",
			in:           TrunkPreflightInput{ItemID: "item-feat-t1", Seat: "build", BodyRef: "docs/design/active-plan.md#task-t1"},
			wantResolved: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateTrunkPreflight(tc.in, readDoc)
			if got.Resolved != tc.wantResolved {
				t.Fatalf("Resolved = %v, want %v (got %+v)", got.Resolved, tc.wantResolved, got)
			}
			if tc.wantContain != "" && !strings.Contains(got.Reason, tc.wantContain) {
				t.Fatalf("Reason = %q, want substring %q", got.Reason, tc.wantContain)
			}
		})
	}
}
