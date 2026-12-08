package itemmeta

import "testing"

func TestShouldPromoteFeatureRequest(t *testing.T) {
	cases := []struct {
		name       string
		in         PrincipleZeroInput
		want       bool
		wantReason string
	}{
		{
			name: "misfiled feature request promotes",
			in: PrincipleZeroInput{
				ItemID:       "item-request-abc123",
				Title:        "Add observatory milestone filter",
				Seat:         "build",
				Workflow:     "single-worker@v1",
				IntakeSource: "request",
			},
			want:       true,
			wantReason: "category=feature",
		},
		{
			name: "tactical fix stays fast",
			in: PrincipleZeroInput{
				ItemID:       "item-request-fix1",
				Title:        "fix: handle nil store in sync",
				Seat:         "build",
				Workflow:     "single-worker@v1",
				IntakeSource: "request",
			},
			want: false,
		},
		{
			name: "small doc request stays fast",
			in: PrincipleZeroInput{
				ItemID:       "item-request-doc1",
				Title:        "docs: clarify tillr-item sync flags",
				Seat:         "build",
				Workflow:     "single-worker@v1",
				IntakeSource: "request",
				WritePaths:   []string{"docs/reference/sync.md"},
			},
			want: false,
		},
		{
			name: "untagged doc-only edit stored as feature at filing time stays fast after classify",
			in: PrincipleZeroInput{
				ItemID:       "item-request-doc2",
				Title:        "Update reference guide for auth",
				Category:     CategoryFeature,
				Seat:         "design",
				Workflow:     "single-worker@v1",
				IntakeSource: "request",
				WritePaths:   []string{"docs/reference/auth.md", "docs/design/existing.md"},
			},
			want: false,
		},
		{
			name: "single-scope maintenance chore stays fast",
			in: PrincipleZeroInput{
				ItemID:       "item-request-chore1",
				Title:        "chore: tighten lint check in tillr-item",
				Seat:         "build",
				Workflow:     "single-worker@v1",
				IntakeSource: "request",
				WritePaths:   []string{"tools/tillr-item/item/sync.go", "tools/tillr-item/item/sync_test.go"},
			},
			want: false,
		},
		{
			name: "pack mirror copy alone does not count as multi-package",
			in: PrincipleZeroInput{
				ItemID:       "item-request-chore2",
				Title:        "chore: update request helper",
				Seat:         "build",
				Workflow:     "single-worker@v1",
				IntakeSource: "request",
				WritePaths: []string{
					"tools/tillr-item/item/request.go",
					"yolo-packs/tillr/files/local/share/tillr/tillr-item/item/request.go",
				},
			},
			want: false,
		},
		{
			name: "multi-package chore promotes onto roadmap-backed design path",
			in: PrincipleZeroInput{
				ItemID:       "item-request-multi1",
				Title:        "refactor: wire milestone tracking across item and drain",
				Seat:         "build",
				Workflow:     "single-worker@v1",
				IntakeSource: "request",
				WritePaths: []string{
					"tools/tillr-item/item/sync.go",
					"tools/tillr-drain/internal/planner/plan.go",
				},
			},
			want:       true,
			wantReason: "multi-package scope",
		},
		{
			name: "new-surface workflow addition promotes",
			in: PrincipleZeroInput{
				ItemID:       "item-request-wf1",
				Title:        "chore: add intake workflow",
				Seat:         "build",
				Workflow:     "single-worker@v1",
				IntakeSource: "request",
				WritePaths:   []string{"config/tillr/workflows/intake@v1.json"},
			},
			want:       true,
			wantReason: "new-surface scope",
		},
		{
			name: "already milestoned does not promote",
			in: PrincipleZeroInput{
				ItemID:           "item-plan-1",
				Title:            "Implement feature X",
				RoadmapMilestone: "M2: Intake",
				IntakeSource:     "sync-plan",
			},
			want: false,
		},
		{
			name: "trunk repair and triage filings stay fast",
			in: PrincipleZeroInput{
				ItemID:       "item-request-tr1",
				Title:        "Repair red trunk check",
				TrunkRepair:  true,
				IntakeSource: "request",
			},
			want: false,
		},
		{
			name: "tillr-triage and mechanic filings stay fast",
			in: PrincipleZeroInput{
				ItemID:       "item-request-triage1",
				Title:        "Investigate watch alert",
				FiledBy:      "tillr-triage",
				IntakeSource: "request",
			},
			want: false,
		},
		{
			name: "mechanic filing stays fast",
			in: PrincipleZeroInput{
				ItemID:       "item-request-mech1",
				Title:        "Repair broken build",
				FiledBy:      "mechanic",
				IntakeSource: "request",
			},
			want: false,
		},
		{
			name: "tillr-alert-route filing stays fast even with feature category",
			in: PrincipleZeroInput{
				ItemID:       "item-request-alert1",
				Title:        "Investigate resolved watch alert from rule drain-run-failed",
				Category:     CategoryFeature,
				Seat:         "build",
				Workflow:     "single-worker@v1",
				FiledBy:      "tillr-alert-route",
				IntakeSource: "request",
			},
			want: false,
		},
		{
			name: "alert-investigation title stays fast without filed_by",
			in: PrincipleZeroInput{
				ItemID:       "item-request-alert2",
				Title:        "Investigate resolved watch alert from rule drain-run-failed",
				Seat:         "build",
				Workflow:     "single-worker@v1",
				IntakeSource: "request",
			},
			want: false,
		},
		{
			name: "imperative do not fail stays on build",
			in: PrincipleZeroInput{
				ItemID:       "item-request-bug1",
				Title:        "Do not fail when store is empty",
				Seat:         "build",
				Workflow:     "single-worker@v1",
				IntakeSource: "request",
				WritePaths:   []string{"tools/tillr-drain/drain/pass.go"},
			},
			want: false,
		},
		{
			name: "imperative use configured stays on build",
			in: PrincipleZeroInput{
				ItemID:       "item-request-bug2",
				Title:        "Use configured backend timeout",
				Seat:         "build",
				Workflow:     "single-worker@v1",
				IntakeSource: "request",
				WritePaths:   []string{"tools/tillr-run/run/exec.go"},
			},
			want: false,
		},
		{
			name: "explicit feature category promotes even without title signal",
			in: PrincipleZeroInput{
				ItemID:       "item-request-feat-explicit",
				Title:        "Support custom export",
				Category:     CategoryFeature,
				Seat:         "build",
				Workflow:     "single-worker@v1",
				IntakeSource: "request",
				WritePaths:   []string{"tools/tillr-view/serve.go"},
			},
			want:       true,
			wantReason: "category=feature",
		},
		{
			name: "positively signaled feature request promotes",
			in: PrincipleZeroInput{
				ItemID:       "item-request-feat-signal",
				Title:        "Implement milestone export endpoint",
				Seat:         "build",
				Workflow:     "single-worker@v1",
				IntakeSource: "request",
				WritePaths:   []string{"tools/tillr-view/serve.go"},
			},
			want:       true,
			wantReason: "category=feature",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := ShouldPromoteFeatureRequest(tc.in)
			if got != tc.want {
				t.Fatalf("ShouldPromoteFeatureRequest() = (%v, %q), want (%v, %q)", got, reason, tc.want, tc.wantReason)
			}
			if tc.want && reason != tc.wantReason {
				t.Fatalf("reason = %q, want %q", reason, tc.wantReason)
			}
		})
	}
}
