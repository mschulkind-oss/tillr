package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClassifyStepUsesShortBriefWithTaskAndForkList(t *testing.T) {
	for _, tc := range []struct {
		name      string
		withForks bool
	}{
		{name: "with_forks", withForks: true},
		{name: "without_forks", withForks: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l := generatedFixture(t)
			l.cfg.ClassifyUnanchored = true
			if tc.withForks {
				if err := os.MkdirAll(filepath.Join(f.root, "bin"), 0o755); err != nil {
					t.Fatal(err)
				}
				writeForkFile(t, filepath.Join(f.root, "bin/pi-forks.list"), "upstream/pi patch/pi\n")
			}
			id := fileFixtureRequest(t, f, "build", singleWorkerWorkflow, nil)
			d := planFor(t, l, id)
			if d.Action != ActionDispatch || d.Seat != "classify" || d.Workflow == nil || d.Workflow.Stages[d.NodeIndex].ID != "classify" {
				t.Fatalf("expected classify dispatch, got action=%s seat=%s workflow=%+v", d.Action, d.Seat, d.Workflow)
			}
			node := d.Workflow.Stages[d.NodeIndex]
			s := &LaneStager{
				Root:     f.root,
				Store:    f.storePath,
				LaneRoot: f.laneRoot,
				Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
			}
			spec := StageSpec{
				ItemID:     d.ItemID,
				LaneID:     d.LaneID,
				RunID:      d.RunRequest.RunID,
				Backend:    d.RunRequest.Backend,
				WorkingDir: WorktreeDir,
				BaseSHA:    runGit(t, f.root, "rev-parse", TrunkRef),
				Node:       &node,
			}
			if err := s.Stage(context.Background(), spec); err != nil {
				t.Fatal(err)
			}
			briefPath := filepath.Join(f.laneRoot, d.LaneID, BriefFile)
			raw, err := os.ReadFile(briefPath)
			if err != nil {
				t.Fatal(err)
			}
			brief := string(raw)
			if !strings.Contains(brief, "Classify delivery") {
				t.Fatalf("classify brief missing classify task:\n%s", brief)
			}
			if !strings.Contains(brief, "Output delivery (json):") {
				t.Fatalf("classify brief missing delivery output path:\n%s", brief)
			}
			if tc.withForks {
				if !strings.Contains(brief, "Valid forks: pi.") {
					t.Fatalf("classify brief missing fork list:\n%s", brief)
				}
			}
			if strings.Contains(brief, "bin/pi-forks.list") {
				t.Fatalf("classify brief names non-existent bin/pi-forks.list:\n%s", brief)
			}
			for _, unwanted := range []string{
				"commit it in the target worktree",
				"TestArchitecture",
				"just pack-sync",
				"The goal is the commit",
			} {
				if strings.Contains(brief, unwanted) {
					t.Fatalf("classify brief carried build brief text %q:\n%s", unwanted, brief)
				}
			}
			if suffix := requestWordsSuffix([]byte(requestWords)); !strings.HasSuffix(brief, suffix) {
				t.Fatalf("classify brief does not end with saved request words:\n%s", brief)
			}
			if err := probePreflight(t, briefPath); err != nil {
				t.Fatalf("adapter preflight rejected classify brief: %v", err)
			}
		})
	}
}
