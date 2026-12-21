package itemmeta

import "testing"

func TestValidCategory(t *testing.T) {
	want := []string{"feature", "fix", "doc", "maintenance"}
	got := Categories()
	if len(got) != len(want) {
		t.Fatalf("Categories() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] || !ValidCategory(want[i]) {
			t.Fatalf("category %q invalid", want[i])
		}
	}
	for _, bad := range []string{"", "bug", "chore", "unknown", "FEATURE"} {
		if ValidCategory(bad) {
			t.Fatalf("ValidCategory(%q) = true, want false", bad)
		}
	}
}

func TestClassifyCategory(t *testing.T) {
	cases := []struct {
		name string
		in   CategoryInput
		want string
	}{
		{
			name: "trunk repair flag",
			in:   CategoryInput{ItemID: "item-1", Title: "Build feature", TrunkRepair: true},
			want: CategoryFix,
		},
		{
			name: "fixer prefix",
			in:   CategoryInput{ItemID: "fixer-main-abc123", Title: "Main is red"},
			want: CategoryFix,
		},
		{
			name: "defect prefix",
			in:   CategoryInput{ItemID: "defect-123", Title: "Broken check"},
			want: CategoryFix,
		},
		{
			name: "mechanic seat",
			in:   CategoryInput{ItemID: "item-2", Title: "Investigate", Seat: "mechanic"},
			want: CategoryFix,
		},
		{
			name: "docs seat",
			in:   CategoryInput{ItemID: "item-3", Title: "Update guide", Seat: "docs"},
			want: CategoryDoc,
		},
		{
			name: "doc-triage workflow",
			in:   CategoryInput{ItemID: "item-4", Title: "Triage", Workflow: "doc-triage@v1", IntakeSource: "doc-triage"},
			want: CategoryDoc,
		},
		{
			name: "doc-only allowed paths",
			in:   CategoryInput{ItemID: "item-5", Title: "Add notes", AllowedPaths: []string{"docs/design/foo.md", "README.md"}},
			want: CategoryDoc,
		},
		{
			name: "gate-budget generated",
			in:   CategoryInput{ItemID: "gate-budget-1", Title: "Gate over budget", IntakeSource: "generated"},
			want: CategoryMaintenance,
		},
		{
			name: "refactor title",
			in:   CategoryInput{ItemID: "item-6", Title: "Refactor store reader"},
			want: CategoryMaintenance,
		},
		{
			name: "chore title",
			in:   CategoryInput{ItemID: "item-7", Title: "chore: tidy scripts"},
			want: CategoryMaintenance,
		},
		{
			name: "alert-route filed-by",
			in:   CategoryInput{ItemID: "item-request-alert1", Title: "Operational follow-up", FiledBy: "tillr-alert-route"},
			want: CategoryFix,
		},
		{
			name: "investigate resolved watch alert title",
			in:   CategoryInput{ItemID: "item-request-alert2", Title: "Investigate resolved watch alert from rule drain-run-failed"},
			want: CategoryFix,
		},
		{
			name: "feature positive signal",
			in:   CategoryInput{ItemID: "item-ocr1", Title: "Add closed category column on items"},
			want: CategoryFeature,
		},
		{
			name: "imperative do not fail defaults to fix",
			in:   CategoryInput{ItemID: "item-req-1", Title: "Do not fail when store is empty"},
			want: CategoryFix,
		},
		{
			name: "imperative use configured defaults to fix",
			in:   CategoryInput{ItemID: "item-req-2", Title: "Use configured backend timeout"},
			want: CategoryFix,
		},
		{
			name: "scoped fix prefix classifies as fix",
			in:   CategoryInput{ItemID: "item-req-4", Title: "fix(wharf,write-tiering): support WHARF_FORK_DEST_BLOB_DIR in write_tiering.py"},
			want: CategoryFix,
		},
		{
			name: "feat prefix classifies as feature",
			in:   CategoryInput{ItemID: "item-req-3", Title: "feat: support custom export"},
			want: CategoryFeature,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyCategory(tc.in); got != tc.want {
				t.Fatalf("ClassifyCategory(%+v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestOperationalMilestone(t *testing.T) {
	if got := OperationalMilestone("M1: Core", CategoryFeature, "item-1", "sync-plan", false); got != "M1: Core" {
		t.Fatalf("got %q, want M1: Core", got)
	}
	if got := OperationalMilestone("", CategoryFix, "fixer-main-1", "generated", true); got != MilestoneFixer {
		t.Fatalf("got %q, want %q", got, MilestoneFixer)
	}
	if got := OperationalMilestone("", CategoryFeature, "item-req-1", "request", false); got != MilestoneRequest {
		t.Fatalf("got %q, want %q", got, MilestoneRequest)
	}
	if got := OperationalMilestone("", CategoryFeature, "item-1", "idea", false); got != MilestoneUnmilestoned {
		t.Fatalf("got %q, want %q", got, MilestoneUnmilestoned)
	}
}
