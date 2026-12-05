package drain_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-item/item"
)

func TestStageDesignSubagentPolicy(t *testing.T) {
	t.Parallel()
	var pol drain.Policy
	doc := `{"default_backend":"b","seats":{"design":"d","build":"b","scout":"s"},
	"backends":{"b":{"adapter":"run-pi","model":"v/build","effort":"high"},
	"d":{"adapter":"run-pi","model":"v/frontier","effort":"high"},
	"s":{"adapter":"run-pi","model":"v/small","effort":"low"}}}`
	if err := json.Unmarshal([]byte(doc), &pol); err != nil {
		t.Fatal(err)
	}
	for _, seat := range []string{"design", "build"} {
		f := newStageFixture(t, fencedItemRecord("item_041", "in-queue", "docs/"))
		spec := f.spec("lane-1")
		spec.Policy = &pol
		spec.Node = &drain.WorkflowStage{ID: "work", Seat: seat, Access: "write"}
		if err := f.stager().Stage(context.Background(), spec); err != nil {
			t.Fatalf("%s: %v", seat, err)
		}
		raw, err := os.ReadFile(filepath.Join(f.laneRoot, "lane-1", "subagent-policy.json"))
		if seat == "build" {
			if err == nil {
				t.Fatalf("build run staged a subagent policy: %s", raw)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Allowed      []string `json:"allowed_agents"`
			ParentLimits *struct {
				StrippedTools []string `json:"stripped_tools"`
				ShellWarnAt   int      `json:"shell_warn_at"`
				ShellCap      int      `json:"shell_cap"`
				ReadWarnAt    int      `json:"read_warn_at"`
				ReadCap       int      `json:"read_cap"`
			} `json:"parent_limits"`
			Agents map[string]struct {
				Model string `json:"model"`
			} `json:"agents"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Allowed) != 3 || got.Agents["scout"].Model != "v/small" {
			t.Fatalf("staged policy %s", raw)
		}
		if got.ParentLimits == nil || got.ParentLimits.ShellCap != 10 || got.ParentLimits.ReadCap != 30 {
			t.Fatalf("staged parent_limits %s", raw)
		}
	}
}

func TestStageDesignToolLimitsClearsScoutFallback(t *testing.T) {
	t.Parallel()
	var pol drain.Policy
	doc := `{"default_backend":"b","seats":{"design":"d","build":"b","scout":"s"},
	"backends":{"b":{"adapter":"run-pi","model":"v/build","effort":"high"},
	"d":{"adapter":"run-pi","model":"v/frontier","effort":"high"},
	"s":{"adapter":"run-pi","model":"v/small","effort":"low"}}}`
	if err := json.Unmarshal([]byte(doc), &pol); err != nil {
		t.Fatal(err)
	}
	f := newStageFixture(t, fencedItemRecord("item_041", "in-queue", "docs/"))
	laneDir := filepath.Join(f.laneRoot, "lane-1")
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fallbackMarker := filepath.Join(laneDir, "scout-fallback")
	if err := os.WriteFile(fallbackMarker, []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	spec := f.spec("lane-1")
	spec.Policy = &pol
	spec.Node = &drain.WorkflowStage{ID: "work", Seat: "design", Access: "write"}
	if err := f.stager().Stage(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(fallbackMarker); !os.IsNotExist(err) {
		t.Fatalf("stale scout-fallback marker survived staging: err=%v", err)
	}
}

func TestStageConflictDesignTriageBrief(t *testing.T) {
	t.Parallel()
	var pol drain.Policy
	doc := `{"default_backend":"b","seats":{"design":"d","build":"b","scout":"s"},
	"backends":{"b":{"adapter":"run-pi","model":"v/build","effort":"high"},
	"d":{"adapter":"run-pi","model":"v/frontier","effort":"high"},
	"s":{"adapter":"run-pi","model":"v/small","effort":"low"}}}`
	if err := json.Unmarshal([]byte(doc), &pol); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		node *drain.WorkflowStage
	}{
		{"single-turn", nil},
		{"conflict-answer answer stage", &drain.WorkflowStage{ID: "answer", Seat: "design", Access: "write"}},
	}
	for _, tc := range cases {
		f := newStageFixture(t, fencedItemRecord("item_041", "in-queue", "docs/"))
		spec := f.spec("lane-1")
		spec.Policy = &pol
		spec.Node = tc.node
		spec.BlockConflict = &item.Conflict{ConflictID: "c1", ItemID: "item_041", RunID: "run-1", BodyRef: "docs/a.md#x", WaitingOn: "design"}
		if err := f.stager().Stage(context.Background(), spec); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		dir := filepath.Join(f.laneRoot, "lane-1")
		raw, err := os.ReadFile(filepath.Join(dir, "subagent-policy.json"))
		if err != nil || !strings.Contains(string(raw), `"v/small"`) {
			t.Fatalf("%s: subagent policy %s, %v", tc.name, raw, err)
		}
		brief, err := os.ReadFile(filepath.Join(dir, drain.BriefFile))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"zero subagents", "at most four scouts", "go test ./...", "directly before you commit"} {
			if !strings.Contains(string(brief), want) {
				t.Errorf("%s: brief lacks %q", tc.name, want)
			}
		}
	}
}

func TestStageDesignActivitySplitBrief(t *testing.T) {
	t.Parallel()
	var pol drain.Policy
	doc := `{"default_backend":"b","seats":{"design":"d","build":"b","scout":"s"},
	"backends":{"b":{"adapter":"run-pi","model":"v/build","effort":"high"},
	"d":{"adapter":"run-pi","model":"v/frontier","effort":"high"},
	"s":{"adapter":"run-pi","model":"v/small","effort":"low"}}}`
	if err := json.Unmarshal([]byte(doc), &pol); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		seat string
		node *drain.WorkflowStage
		want bool
	}{
		{"single-worker design", "design", nil, true},
		{"write stage design", "design", &drain.WorkflowStage{ID: "write", Seat: "design", Access: "write"}, true},
		{"read-only open design", "design", &drain.WorkflowStage{ID: "open", Seat: "design", Access: "read_only"}, false},
		{"single-worker build", "build", nil, false},
	}
	for _, tc := range cases {
		rec := strings.Replace(fencedItemRecord("item_041", "in-queue", "docs/"), `"state":"in-queue"`, `"state":"in-queue","seat":"`+tc.seat+`"`, 1)
		f := newStageFixture(t, rec)
		spec := f.spec("lane-1")
		spec.Policy = &pol
		spec.Node = tc.node
		if err := f.stager().Stage(context.Background(), spec); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		brief, err := os.ReadFile(filepath.Join(f.laneRoot, "lane-1", drain.BriefFile))
		if err != nil {
			t.Fatal(err)
		}
		hasSplit := strings.Contains(string(brief), "P1") &&
			strings.Contains(string(brief), "P4") &&
			strings.Contains(string(brief), "zero-scout fast path") &&
			strings.Contains(string(brief), "at most four scouts")
		if hasSplit != tc.want {
			t.Errorf("%s: activity split in brief = %v, want %v", tc.name, hasSplit, tc.want)
		}
		if tc.want && strings.Contains(string(brief), "Conflict triage: read first") {
			t.Errorf("%s: non-conflict design brief unexpectedly carried ConflictDesignTriage", tc.name)
		}
	}
}
