package native

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/claude"
	"github.com/mschulkind-oss/tillr-run/run"
)

func initNativeGitRepo(t *testing.T) (cwd, baseSHA, durable, briefPath string) {
	t.Helper()
	cwd = t.TempDir()
	durable = t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = cwd
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-q")
	runGit("config", "user.name", "Test User")
	runGit("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(cwd, "f.txt"), []byte("v1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "f.txt")
	runGit("commit", "-q", "-m", "init")
	baseSHA = runGit("rev-parse", "HEAD")

	briefPath = filepath.Join(durable, "brief.md")
	if err := os.WriteFile(briefPath, []byte("# item-native — Native Current Task\n\n## Task\n"), 0644); err != nil {
		t.Fatal(err)
	}
	return cwd, baseSHA, durable, briefPath
}

func TestNativeOutsideWorkAndSurfaceWork(t *testing.T) {
	t.Setenv("BOARD_DRAIN_BRIEF", "")
	t.Setenv("TILLR_ITEM_TITLE", "")

	cwd, baseSHA, durable, briefPath := initNativeGitRepo(t)
	allowNC := true
	ec := resolveEndingConfig(Config{
		EndingCapability: run.EndingCallSuspends,
		WorkDir:          cwd,
		DurableDir:       durable,
		BaseSHA:          baseSHA,
		BriefPath:        briefPath,
		AllowNoChange:    &allowNC,
	})

	// Tool definitions include surface_work and outside_work on land/no_change, not obstacle.
	defs := endingToolDefinitions(ec)
	byName := map[string]ToolDef{}
	for _, d := range defs {
		byName[d.Name] = d
	}
	for _, name := range []string{toolLand, toolNoChange, toolObstacle, toolSurfaceWork} {
		if _, ok := byName[name]; !ok {
			t.Fatalf("missing tool definition %q", name)
		}
	}
	var obsSchema map[string]any
	if err := json.Unmarshal(byName[toolObstacle].InputSchema, &obsSchema); err != nil {
		t.Fatal(err)
	}
	if _, ok := obsSchema["properties"].(map[string]any)["outside_work"]; ok {
		t.Fatal("obstacle tool definition must not include outside_work")
	}

	// Self-title refusal happens synchronously pre-park without writing landing-offer.json.
	resText, isErr, parked := executeEndingTool(ec, nil, ContentBlock{
		ID:   "call-self",
		Name: toolSurfaceWork,
		Input: json.RawMessage(`{
			"mode":"continue",
			"title":"native current task",
			"words":"some words"
		}`),
	}, false)
	if !isErr || parked || !strings.Contains(resText, "current item's own title") {
		t.Fatalf("self-title match got (%q, isErr=%v, parked=%v)", resText, isErr, parked)
	}
	if _, err := os.Stat(filepath.Join(durable, landingOfferFile)); !os.IsNotExist(err) {
		t.Fatalf("landing-offer.json should not exist after pre-park refusal, err=%v", err)
	}

	// Valid mid-run surface_work parks and persists in landing-offer.json.
	resText, isErr, parked = executeEndingTool(ec, nil, ContentBlock{
		ID:   "call-sw-1",
		Name: toolSurfaceWork,
		Input: json.RawMessage(`{
			"mode":"continue",
			"title":"Unrelated lint defect",
			"words":"lint fails on tools/foo.go",
			"cause_key":"tools/foo.go:lint",
			"paths":["tools/foo.go"],
			"criteria":["Lint passes."],
			"seat":"build"
		}`),
	}, false)
	if isErr || !parked {
		t.Fatalf("surface_work park got (%q, isErr=%v, parked=%v)", resText, isErr, parked)
	}
	offer, err := claude.ReadJSONRecord(filepath.Join(durable, landingOfferFile))
	if err != nil || offer["tool"] != "surface_work" {
		t.Fatalf("landing-offer.json = %#v, err=%v", offer, err)
	}
	_ = os.Remove(filepath.Join(durable, landingOfferFile))
	_ = os.Remove(filepath.Join(durable, "landing-state.json"))

	// replayLandingAnswer delivers kind=surfaced with is_error: false.
	sessPath := filepath.Join(durable, "sess.jsonl")
	if err := os.WriteFile(sessPath, nil, 0644); err != nil {
		t.Fatal(err)
	}
	sess := &Session{Path: sessPath}
	if err := sess.AppendMessage(Message{
		Role: RoleAssistant,
		Content: []ContentBlock{{
			Type:  BlockToolUse,
			ID:    "call-sw-1",
			Name:  toolSurfaceWork,
			Input: json.RawMessage(`{"mode":"continue","title":"x","words":"y"}`),
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(durable, landingAnswerFile), []byte(`{"call_id":"call-sw-1","kind":"surfaced","text":"filed item-req-9"}`), 0600); err != nil {
		t.Fatal(err)
	}
	replayed, err := replayLandingAnswer(sess, durable, "")
	if err != nil || !replayed {
		t.Fatalf("replayLandingAnswer = (%v, %v)", replayed, err)
	}
	lastMsg := sess.Messages[len(sess.Messages)-1]
	if len(lastMsg.Content) != 1 || lastMsg.Content[0].IsError {
		t.Fatalf("replayed surfaced tool_result should have IsError=false, got %#v", lastMsg.Content)
	}

	// no_change with outside_work persists outside_work in landing-offer.json.
	_, isErr, parked = executeEndingTool(ec, sess, ContentBlock{
		ID:   "call-nc-1",
		Name: toolNoChange,
		Input: json.RawMessage(`{
			"cause":"already fixed",
			"evidence":"check passes",
			"why_no_change":"nothing to edit",
			"outside_work":[{"title":"Other issue","words":"details here"}]
		}`),
	}, false)
	if isErr || !parked {
		t.Fatalf("no_change park failed: isErr=%v parked=%v", isErr, parked)
	}
	ncOffer, err := claude.ReadJSONRecord(filepath.Join(durable, landingOfferFile))
	if err != nil {
		t.Fatal(err)
	}
	if ow, ok := ncOffer["outside_work"].([]any); !ok || len(ow) != 1 {
		t.Fatalf("no_change offer outside_work = %#v, want 1 entry", ncOffer["outside_work"])
	}
}
