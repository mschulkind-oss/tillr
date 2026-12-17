package claude

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func setupGitRepoForOutsideWork(t *testing.T) (cwd, baseSHA, headSHA, durable, briefPath string) {
	t.Helper()
	cwd = t.TempDir()
	durable = t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = cwd
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	run("config", "user.name", "Test User")
	run("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(cwd, "a.txt"), []byte("base\n"), 0644); err != nil {
		t.Fatal(err)
	}
	run("add", "a.txt")
	run("commit", "-q", "-m", "base")
	baseSHA = run("rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(cwd, "a.txt"), []byte("change\n"), 0644); err != nil {
		t.Fatal(err)
	}
	run("add", "a.txt")
	run("commit", "-q", "-m", "change")
	headSHA = run("rev-parse", "HEAD")

	briefPath = filepath.Join(durable, "brief.md")
	if err := os.WriteFile(briefPath, []byte("# item-demo — Fix `Parser` Bug\n\n## Task\n"), 0644); err != nil {
		t.Fatal(err)
	}
	return cwd, baseSHA, headSHA, durable, briefPath
}

func TestClaudeOutsideWorkAndSurfaceWork(t *testing.T) {
	t.Setenv("BOARD_DRAIN_BRIEF", "")
	t.Setenv("TILLR_ITEM_TITLE", "")

	// Verify mcpTools schema exposes surface_work and outside_work on land/no_change, leaving obstacle unchanged.
	tools := mcpTools(true, true)
	byName := map[string]map[string]any{}
	for _, tool := range tools {
		byName[strField(tool, "name")] = tool
	}
	for _, name := range []string{"land", "no_change", "obstacle", "surface_work"} {
		if _, ok := byName[name]; !ok {
			t.Fatalf("missing tool %q in mcpTools", name)
		}
	}
	for _, name := range []string{"land", "no_change"} {
		schema := byName[name]["inputSchema"].(map[string]any)
		props := schema["properties"].(map[string]any)
		if _, ok := props["outside_work"]; !ok {
			t.Fatalf("%s inputSchema missing outside_work", name)
		}
	}
	obsProps := byName["obstacle"]["inputSchema"].(map[string]any)["properties"].(map[string]any)
	if _, ok := obsProps["outside_work"]; ok {
		t.Fatal("obstacle inputSchema must not accept outside_work")
	}

	cwd, baseSHA, _, durable, briefPath := setupGitRepoForOutsideWork(t)

	// Valid land with outside_work.
	validEntry := map[string]any{
		"title":     "Config loader drops trailing comments",
		"words":     "Repro: run config test. Parser fails on trailing comment.",
		"cause_key": "config/parser.go:trailing-comment",
		"paths":     []any{"config/parser.go", "./config/parser_test.go"},
		"criteria":  []any{"Trailing comments parse cleanly."},
		"seat":      "design",
	}
	offer, err := BuildEndingOffer(EndingOfferRequest{
		Tool:       "land",
		CallID:     "call-land-1",
		CWD:        cwd,
		DurableDir: durable,
		BaseSHA:    baseSHA,
		BriefPath:  briefPath,
		Input:      map[string]any{"outside_work": []any{validEntry}},
	})
	if err != nil {
		t.Fatalf("BuildEndingOffer(land): %v", err)
	}
	if err := WriteLandingOffer(filepath.Join(durable, "landing-offer.json"), offer); err != nil {
		t.Fatalf("WriteLandingOffer: %v", err)
	}
	persisted, err := ReadJSONRecord(filepath.Join(durable, "landing-offer.json"))
	if err != nil {
		t.Fatal(err)
	}
	owList, ok := persisted["outside_work"].([]any)
	if !ok || len(owList) != 1 {
		t.Fatalf("persisted outside_work = %#v, want 1 entry", persisted["outside_work"])
	}
	_ = os.Remove(filepath.Join(durable, "landing-offer.json"))

	// Valid no_change with outside_work on clean base repo.
	ncCwd := t.TempDir()
	ncCmd := exec.Command("git", "init", "-q")
	ncCmd.Dir = ncCwd
	if out, err := ncCmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	for _, args := range [][]string{
		{"config", "user.name", "Test User"},
		{"config", "user.email", "test@example.com"},
		{"commit", "--allow-empty", "-q", "-m", "base"},
	} {
		c := exec.Command("git", args...)
		c.Dir = ncCwd
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	ncBase, _ := headOf(ncCwd)
	ncOffer, err := BuildEndingOffer(EndingOfferRequest{
		Tool:          "no_change",
		CallID:        "call-nc-1",
		CWD:           ncCwd,
		DurableDir:    durable,
		BaseSHA:       ncBase,
		BriefPath:     briefPath,
		AllowNoChange: true,
		Input: map[string]any{
			"cause":         "already fixed",
			"evidence":      "test passes",
			"why_no_change": "no edit needed",
			"outside_work":  []any{validEntry},
		},
	})
	if err != nil {
		t.Fatalf("BuildEndingOffer(no_change): %v", err)
	}
	if _, ok := ncOffer["outside_work"]; !ok {
		t.Fatalf("no_change offer missing outside_work: %#v", ncOffer)
	}

	// Valid surface_work mid-run (continue and block) even at base SHA with dirty worktree.
	if err := os.WriteFile(filepath.Join(ncCwd, "dirty.txt"), []byte("wip\n"), 0644); err != nil {
		t.Fatal(err)
	}
	swOffer, err := BuildEndingOffer(EndingOfferRequest{
		Tool:       "surface_work",
		CallID:     "call-sw-block",
		CWD:        ncCwd,
		DurableDir: durable,
		BaseSHA:    ncBase,
		BriefPath:  briefPath,
		Input: map[string]any{
			"mode":  "block",
			"title": "Broken build helper",
			"words": "build helper fails on clean checkout",
		},
	})
	if err != nil {
		t.Fatalf("BuildEndingOffer(surface_work block): %v", err)
	}
	swPayload := swOffer["surface_work"].(map[string]any)
	if swPayload["mode"] != "block" || swPayload["block_reason"] != "Broken build helper" || swPayload["seat"] != "build" {
		t.Fatalf("unexpected surface_work payload: %#v", swPayload)
	}

	// Pre-park refusal checks.
	cases := []struct {
		name string
		tool string
		in   map[string]any
		want string
	}{
		{
			name: "too many entries",
			tool: "land",
			in:   map[string]any{"outside_work": make([]any, MaxOutsideWorkPerCall+1)},
			want: "at most 16",
		},
		{
			name: "multiline title",
			tool: "surface_work",
			in:   map[string]any{"mode": "continue", "title": "line1\nline2", "words": "details"},
			want: "single line",
		},
		{
			name: "self-title match",
			tool: "surface_work",
			in:   map[string]any{"mode": "continue", "title": "  fix   parser  bug ", "words": "details"},
			want: "current item's own title",
		},
		{
			name: "empty words",
			tool: "surface_work",
			in:   map[string]any{"mode": "continue", "title": "Valid", "words": "   \t\n "},
			want: "words must be non-empty",
		},
		{
			name: "words > 16 KiB",
			tool: "surface_work",
			in:   map[string]any{"mode": "continue", "title": "Valid", "words": strings.Repeat("a", MaxOutsideWorkWordsBytes+1)},
			want: "16384 UTF-8 bytes",
		},
		{
			name: "cause_key non-graphic",
			tool: "surface_work",
			in:   map[string]any{"mode": "continue", "title": "Valid", "words": "ok", "cause_key": "bad key"},
			want: "ASCII graphic",
		},
		{
			name: "path escaping repo",
			tool: "surface_work",
			in:   map[string]any{"mode": "continue", "title": "Valid", "words": "ok", "paths": []any{"../escape.go"}},
			want: "must not escape",
		},
		{
			name: "absolute path",
			tool: "surface_work",
			in:   map[string]any{"mode": "continue", "title": "Valid", "words": "ok", "paths": []any{"/abs/file.go"}},
			want: "repo-relative",
		},
		{
			name: "criteria > 4",
			tool: "surface_work",
			in:   map[string]any{"mode": "continue", "title": "Valid", "words": "ok", "criteria": []any{"1", "2", "3", "4", "5"}},
			want: "at most 4",
		},
		{
			name: "invalid seat",
			tool: "surface_work",
			in:   map[string]any{"mode": "continue", "title": "Valid", "words": "ok", "seat": "owner"},
			want: `must be "build" or "design"`,
		},
		{
			name: "invalid mode",
			tool: "surface_work",
			in:   map[string]any{"mode": "later", "title": "Valid", "words": "ok"},
			want: `must be "continue" or "block"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := BuildEndingOffer(EndingOfferRequest{
				Tool:       tc.tool,
				CallID:     "call-bad",
				CWD:        cwd,
				DurableDir: durable,
				BaseSHA:    baseSHA,
				BriefPath:  briefPath,
				Input:      tc.in,
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got err=%v, want substring %q", err, tc.want)
			}
		})
	}

	// 16-call surface_work bound.
	calls := make([]string, MaxOutsideWorkPerCall)
	for i := range calls {
		calls[i] = "prev-call-" + string(rune('a'+i))
	}
	rawCalls, _ := json.Marshal(calls)
	if err := os.WriteFile(filepath.Join(durable, surfaceWorkCallsFile), rawCalls, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildEndingOffer(EndingOfferRequest{
		Tool:       "surface_work",
		CallID:     "call-17",
		CWD:        cwd,
		DurableDir: durable,
		BaseSHA:    baseSHA,
		BriefPath:  briefPath,
		Input:      map[string]any{"mode": "continue", "title": "Valid", "words": "ok"},
	}); err == nil || !strings.Contains(err.Error(), "at most 16 times") {
		t.Fatalf("17th surface_work call err=%v, want at most 16 times", err)
	}

	// callTool returns isError: false when answer kind == "surfaced" and isError: true when "refused".
	ansPath := filepath.Join(durable, "landing-answer.json")
	if err := os.WriteFile(ansPath, []byte(`{"call_id":"sw-ok","kind":"surfaced","text":"filed item-req-1"}`), 0600); err != nil {
		t.Fatal(err)
	}
	res := callTool(map[string]any{"_meta": map[string]any{"claudecode/toolUseId": "sw-ok"}}, durable)
	if isErr, _ := res["isError"].(bool); isErr {
		t.Fatalf("callTool(surfaced) returned isError=true: %#v", res)
	}
	if err := os.WriteFile(ansPath, []byte(`{"call_id":"sw-ref","kind":"refused","text":"cycle detected"}`), 0600); err != nil {
		t.Fatal(err)
	}
	res = callTool(map[string]any{"_meta": map[string]any{"claudecode/toolUseId": "sw-ref"}}, durable)
	if isErr, _ := res["isError"].(bool); !isErr {
		t.Fatalf("callTool(refused) returned isError=false: %#v", res)
	}

	// Verify obstacle still validates cleanly without outside_work.
	obsOffer, err := BuildEndingOffer(EndingOfferRequest{
		Tool:       "obstacle",
		CallID:     "call-obs",
		CWD:        cwd,
		DurableDir: durable,
		BaseSHA:    baseSHA,
		Input:      map[string]any{"kind": "owner", "question": "Proceed?"},
	})
	if err != nil {
		t.Fatalf("BuildEndingOffer(obstacle): %v", err)
	}
	if _, hasOW := obsOffer["outside_work"]; hasOW {
		t.Fatal("obstacle offer must not carry outside_work")
	}
	_ = bytes.Contains(nil, nil)
}
