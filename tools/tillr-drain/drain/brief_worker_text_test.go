package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
)

// A rendered brief is read by a worker that nobody answers, so everything in it is
// addressed to that worker. Measured on 2026-11-18 by replaying a captured request: the template's
// author notes, an HTML comment describing the template itself, were the first thing in
// every brief, and removing them alone turned a Sol 6.2 stop-point replay from 0 of 8
// continuing to 8 of 8. The brief also has to say that the run is unattended and what
// its goal is, because a run that reports instead of working is read as finished.
func TestARenderedBriefIsAddressedToAnUnattendedWorker(t *testing.T) {
	t.Parallel()
	recorded := refusalStagedItem("item-a")
	spec := refusalSpec(recorded.ItemID)
	values, err := briefValuesFor(recorded, spec, "/wt", "lane worktree", strings.Repeat("0", 40), "/lane/durable", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	template, err := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"))
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := renderBrief(template, recorded.ItemID, values)
	if err != nil {
		t.Fatalf("rendering the tracked template: %v", err)
	}
	if strings.Contains(rendered, "<!--") || strings.Contains(rendered, "-->") {
		t.Fatalf("the rendered brief still carries the template's own comments:\n%s", rendered)
	}
	lines := strings.Split(rendered, "\n")
	if len(lines) < 3 || !strings.HasPrefix(lines[2], "You are running unattended: nobody reads or answers your messages") {
		t.Fatalf("the brief does not open by saying the run is unattended:\n%s", strings.Join(lines[:min(len(lines), 6)], "\n"))
	}
	if strings.Contains(rendered, "paste its output in your report") || strings.Contains(rendered, "each verification command with its output") {
		t.Fatalf("worker brief requests a verification inventory:\n%s", rendered)
	}
	shape := rendered[strings.Index(rendered, "## Report shape"):]
	for _, want := range []string{
		"The goal of this run is one commit in the target",
		"Your final message on success is just `RESULT: done`",
		"The only other ending is an **obstacle**",
		"`OBSTACLE:`",
		"are not obstacles, and are work to continue",
	} {
		if !strings.Contains(shape, want) {
			t.Fatalf("Report shape does not state %q:\n%s", want, shape)
		}
	}
}

func TestStagedWorkerBriefForbidsPollingForMachineOrOutsideCondition(t *testing.T) {
	backends := filepath.Join("..", "..", "tillr-run", "backends")
	wantPhrases := []string{
		"cannot change what other lanes, gates, and proofs are doing",
		"Do not wait or poll for",
		"machine to become idle, for another run to end, or for an outside resource to appear",
		"end at once with the obstacle",
		"`owner`",
		"`definition`",
	}
	for _, capability := range []string{run.EndingFooter, run.EndingCallSuspends} {
		t.Run(capability, func(t *testing.T) {
			ctx := context.Background()
			f := newRefusalLoopFixture(t, "item-a")
			stager := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join(backends, "brief-template.md")}
			l := f.loop(t, &continuationSteps{}, stager)
			d := f.decisions()[0]
			adapter := filepath.Join(backends, "pi", "run-pi")
			d.RunRequest.Command = []string{adapter}
			l.endingCapabilities = map[string]string{adapter: capability}
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			staged, err := l.stageDispatches(ctx, []Decision{d}, base, &LoopResult{})
			if err != nil || len(staged) != 1 {
				t.Fatalf("stage: %v %v", staged, err)
			}
			raw, err := os.ReadFile(filepath.Join(l.laneDirPath(d.LaneID), BriefFile))
			if err != nil {
				t.Fatal(err)
			}
			brief := string(raw)
			for _, want := range wantPhrases {
				if !strings.Contains(brief, want) {
					t.Fatalf("staged %s brief missing %q:\n%s", capability, want, brief)
				}
			}
		})
	}
	t.Run("non-landing", func(t *testing.T) {
		recorded := refusalStagedItem("item-a")
		spec := refusalSpec(recorded.ItemID)
		values, err := briefValuesFor(recorded, spec, "/wt", "plain", strings.Repeat("0", 40), "/lane/durable", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		values = append(values, briefValue{Placeholder: "DURABLE_DIR", Text: "/lane/durable"})
		template, err := filepath.Abs(filepath.Join(backends, "brief-template-non-landing.md"))
		if err != nil {
			t.Fatal(err)
		}
		rendered, err := renderBrief(template, recorded.ItemID, values)
		if err != nil {
			t.Fatalf("rendering non-landing template: %v", err)
		}
		for _, want := range wantPhrases {
			if !strings.Contains(rendered, want) {
				t.Fatalf("rendered non-landing brief missing %q:\n%s", want, rendered)
			}
		}
	})
}
