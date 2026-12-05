package native

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
)

func TestNativeWorkingMethods(t *testing.T) {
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

	// Tool definitions expose working_methods on land and no_change, not obstacle.
	defs := endingToolDefinitions(ec)
	byName := map[string]ToolDef{}
	for _, d := range defs {
		byName[d.Name] = d
	}
	for _, name := range []string{toolLand, toolNoChange} {
		var schema map[string]any
		if err := json.Unmarshal(byName[name].InputSchema, &schema); err != nil {
			t.Fatal(err)
		}
		if _, ok := schema["properties"].(map[string]any)["working_methods"]; !ok {
			t.Fatalf("%s tool definition missing working_methods", name)
		}
	}
	var obsSchema map[string]any
	if err := json.Unmarshal(byName[toolObstacle].InputSchema, &obsSchema); err != nil {
		t.Fatal(err)
	}
	if _, ok := obsSchema["properties"].(map[string]any)["working_methods"]; ok {
		t.Fatal("obstacle tool definition must not include working_methods")
	}

	// Invalid working_methods returns synchronous local tool error without parking.
	resText, isErr, parked := executeEndingTool(ec, nil, ContentBlock{
		ID:   "call-wm-bad",
		Name: toolNoChange,
		Input: json.RawMessage(`{
			"cause":"c","evidence":"e","why_no_change":"w",
			"working_methods":[{"method_key":"pip/offline","summary":"item-bad-1","commands":["pip"],"recipe":"pip","retire_when":"never"}]
		}`),
	}, false)
	if !isErr || parked || resText == "" {
		t.Fatalf("expected synchronous error without parking, got text=%q isErr=%v parked=%v", resText, isErr, parked)
	}
	if _, err := os.Stat(filepath.Join(durable, landingOfferFile)); !os.IsNotExist(err) {
		t.Fatalf("landing-offer.json should not exist after rejected working_methods")
	}

	// Valid no_change with working_methods parks and persists into landing-offer.json.
	resText, isErr, parked = executeEndingTool(ec, nil, ContentBlock{
		ID:   "call-wm-nc",
		Name: toolNoChange,
		Input: json.RawMessage(`{
			"cause":"c","evidence":"e","why_no_change":"w",
			"working_methods":[{"method_key":"pip/offline","summary":"Offline wheelhouse","commands":["pip install"],"paths":["python/"],"recipe":"pip install --no-index -r requirements.txt","retire_when":"justfile wraps it"}]
		}`),
	}, false)
	if isErr || !parked || resText != "" {
		t.Fatalf("expected park on valid no_change, got text=%q isErr=%v parked=%v", resText, isErr, parked)
	}
	offerRaw, err := os.ReadFile(filepath.Join(durable, landingOfferFile))
	if err != nil {
		t.Fatal(err)
	}
	var offer map[string]any
	if err := json.Unmarshal(offerRaw, &offer); err != nil {
		t.Fatal(err)
	}
	wm, ok := offer["working_methods"].([]any)
	if !ok || len(wm) != 1 {
		t.Fatalf("no_change offer working_methods = %#v, want 1 entry", offer["working_methods"])
	}

	// Clean up offer/state and make a commit to test land with working_methods.
	_ = os.Remove(filepath.Join(durable, landingOfferFile))
	_ = os.Remove(filepath.Join(durable, "landing-state.json"))
	if err := os.WriteFile(filepath.Join(cwd, "f.txt"), []byte("v2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "f.txt"}, {"commit", "-q", "-m", "v2"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = cwd
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	resText, isErr, parked = executeEndingTool(ec, nil, ContentBlock{
		ID:   "call-wm-land",
		Name: toolLand,
		Input: json.RawMessage(`{
			"working_methods":[{"method_key":"pip/offline","summary":"Offline wheelhouse","commands":["pip install"],"recipe":"pip install --no-index -r requirements.txt","retire_when":"justfile wraps it"}]
		}`),
	}, false)
	if isErr || !parked || resText != "" {
		t.Fatalf("expected park on valid land, got text=%q isErr=%v parked=%v", resText, isErr, parked)
	}
	offerRaw, err = os.ReadFile(filepath.Join(durable, landingOfferFile))
	if err != nil {
		t.Fatal(err)
	}
	offer = nil
	if err := json.Unmarshal(offerRaw, &offer); err != nil {
		t.Fatal(err)
	}
	wm, ok = offer["working_methods"].([]any)
	if !ok || len(wm) != 1 {
		t.Fatalf("land offer working_methods = %#v, want 1 entry", offer["working_methods"])
	}
}
