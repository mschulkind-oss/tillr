package fakes

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const sampleScript = `{
  "record_version": 1,
  "seat": "build",
  "rules": [
    {"id": "first", "when": {"node": "work", "turn": 1}, "tool_calls": [{"tool": "bash", "command": "true"}]},
    {"id": "second", "when": {"turn": 2, "last_tool_is_error": false}, "end": {"kind": "done", "summary": "ok"}},
    {"id": "again", "when": {"prompt_contains": "again"}, "max_matches": "unbounded", "text": "more"},
    {"id": "twice", "when": {"prompt_contains": "twice"}, "max_matches": 2, "text": "two"}
  ]
}`

func TestParseScriptStrict(t *testing.T) {
	if _, err := ParseScript([]byte(sampleScript)); err != nil {
		t.Fatalf("valid script refused: %v", err)
	}
	for name, doc := range map[string]string{
		"unknown key":      `{"record_version":1,"rules":[{"id":"a","when":{},"bogus":1}]}`,
		"wrong version":    `{"record_version":2,"rules":[{"id":"a","when":{}}]}`,
		"no rules":         `{"record_version":1,"rules":[]}`,
		"missing id":       `{"record_version":1,"rules":[{"when":{}}]}`,
		"duplicate id":     `{"record_version":1,"rules":[{"id":"a","when":{}},{"id":"a","when":{}}]}`,
		"unknown tool":     `{"record_version":1,"rules":[{"id":"a","when":{},"tool_calls":[{"tool":"rm_rf"}]}]}`,
		"unknown end":      `{"record_version":1,"rules":[{"id":"a","when":{},"end":{"kind":"win"}}]}`,
		"bad footer":       `{"record_version":1,"rules":[{"id":"a","when":{},"end":{"kind":"footer","footer":"yay"}}]}`,
		"bad stall":        `{"record_version":1,"rules":[{"id":"a","when":{},"stall":{"phase":"never"}}]}`,
		"bad max_matches":  `{"record_version":1,"rules":[{"id":"a","when":{},"max_matches":0}]}`,
		"bad barrier name": `{"record_version":1,"rules":[{"id":"a","when":{},"pause_barrier":{"barrier":"../x"}}]}`,
		"trailing data":    sampleScript + `{}`,
		"bad session mode": `{"record_version":1,"rules":[{"id":"a","when":{"session_mode":"old"}}]}`,
		"zero repeat":      `{"record_version":1,"rules":[{"id":"a","when":{},"repeat_call":{"tool_call":{"tool":"bash"},"count":0}}]}`,
	} {
		if _, err := ParseScript([]byte(doc)); err == nil {
			t.Errorf("%s: script accepted, want refusal", name)
		}
	}
}

func TestEngineMatchesFirstRuleAndFailsClosed(t *testing.T) {
	s, err := ParseScript([]byte(sampleScript))
	if err != nil {
		t.Fatal(err)
	}
	e, err := NewEngine(s, "", "")
	if err != nil {
		t.Fatal(err)
	}
	e.ItemID, e.RunID = "item-x", "run-x"
	r, err := e.Next(TurnContext{Node: "work"})
	if err != nil || r.ID != "first" {
		t.Fatalf("turn 1 = %v, %v; want first", r, err)
	}
	r, err = e.Next(TurnContext{LastToolIsError: false})
	if err != nil || r.ID != "second" {
		t.Fatalf("turn 2 = %v, %v; want second", r, err)
	}
	// Turn 3 matches nothing: it fails closed and names the turn.
	_, err = e.Next(TurnContext{Seat: "build", Node: "work", SessionMode: "new"})
	var um *UnmatchedError
	if !errors.As(err, &um) {
		t.Fatalf("turn 3 err = %v, want *UnmatchedError", err)
	}
	for _, want := range []string{"item_id=item-x", "run_id=run-x", "seat=build", "node=work", "session_mode=new", "turn=3"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("unmatched error %q lacks %q", err, want)
		}
	}
}

func TestEngineMaxMatchesPerInvocation(t *testing.T) {
	s, err := ParseScript([]byte(`{"record_version":1,"rules":[
	  {"id":"again","when":{"prompt_contains":"again"},"max_matches":"unbounded","text":"more"},
	  {"id":"twice","when":{"prompt_contains":"twice"},"max_matches":2,"text":"two"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	e, _ := NewEngine(s, "", "")
	for i := 0; i < 5; i++ {
		if r, err := e.Next(TurnContext{Prompt: "again"}); err != nil || r.ID != "again" {
			t.Fatalf("unbounded match %d = %v, %v", i, r, err)
		}
	}
	for i := 0; i < 2; i++ {
		if r, err := e.Next(TurnContext{Prompt: "twice"}); err != nil || r.ID != "twice" {
			t.Fatalf("bounded match %d = %v, %v", i, r, err)
		}
	}
	if _, err := e.Next(TurnContext{Prompt: "twice"}); err == nil {
		t.Fatal("third match of a max_matches 2 rule succeeded")
	}
	if err := e.BeginInvocation(); err != nil {
		t.Fatal(err)
	}
	if r, err := e.Next(TurnContext{Prompt: "twice"}); err != nil || r.ID != "twice" {
		t.Fatalf("after a new invocation the budget did not reset: %v, %v", r, err)
	}
	if inv, turn := e.Position(); inv != 2 || turn != 1 {
		t.Fatalf("position = (%d, %d), want (2, 1)", inv, turn)
	}
}

func TestEngineCursorPersistsAcrossRestart(t *testing.T) {
	s, _ := ParseScript([]byte(sampleScript))
	dir := t.TempDir()
	e, err := NewEngine(s, dir, "build")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Next(TurnContext{Node: "work"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "cursors", "build.json")); err != nil {
		t.Fatalf("cursor not persisted: %v", err)
	}
	e2, err := NewEngine(s, dir, "build")
	if err != nil {
		t.Fatal(err)
	}
	if _, turn := e2.Position(); turn != 1 {
		t.Fatalf("restarted turn = %d, want 1", turn)
	}
	// "first" was spent in the persisted invocation, so turn 2 cannot match it.
	if r, err := e2.Next(TurnContext{Node: "work", LastToolIsError: false}); err != nil || r.ID != "second" {
		t.Fatalf("restarted turn 2 = %v, %v; want second", r, err)
	}
	if _, err := NewEngine(s, dir, "../escape"); err == nil {
		t.Fatal("a path-like cursor key was accepted")
	}
}

func TestWorktreeFileContainsPredicate(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello world"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := ParseScript([]byte(`{"record_version":1,"rules":[
	  {"id":"has","when":{"worktree_file_contains":{"path":"a.txt","contains":"world"}},"max_matches":"unbounded"},
	  {"id":"none","when":{},"max_matches":"unbounded"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	e, _ := NewEngine(s, "", "")
	if r, _ := e.Next(TurnContext{WorkDir: dir}); r.ID != "has" {
		t.Fatalf("matched %q, want has", r.ID)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("bye"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r, _ := e.Next(TurnContext{WorkDir: dir}); r.ID != "none" {
		t.Fatalf("matched %q, want none", r.ID)
	}
}

func TestBarriersRendezvous(t *testing.T) {
	b := Barriers{Dir: filepath.Join(t.TempDir(), "barriers")}
	if b.Reached("mid-work") {
		t.Fatal("barrier reached before the fake arrived")
	}
	if err := b.Reach("mid-work"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := b.WaitReached(ctx, "mid-work"); err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 1)
	go func() {
		r, _ := b.Wait(ctx, "mid-work", "")
		got <- r
	}()
	select {
	case r := <-got:
		t.Fatalf("Wait returned %q before release", r)
	case <-time.After(30 * time.Millisecond):
	}
	if err := b.Release("mid-work"); err != nil {
		t.Fatal(err)
	}
	if r := <-got; r != "release" {
		t.Fatalf("Wait = %q, want release", r)
	}
	pause := filepath.Join(t.TempDir(), "pause")
	if err := os.WriteFile(pause, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if r, err := b.Wait(ctx, "other", pause); err != nil || r != "pause" {
		t.Fatalf("Wait on a pause request = %q, %v; want pause", r, err)
	}
	if err := b.Reach("../x"); err == nil {
		t.Fatal("a path-like barrier name was accepted")
	}
}

func TestWorkspaceTools(t *testing.T) {
	dir := t.TempDir()
	out := t.TempDir()
	progress := filepath.Join(t.TempDir(), "progress")
	w := Workspace{Dir: dir, OutputsDir: out, ProgressFile: progress}
	ctx := context.Background()
	ok := func(c ToolCall) string {
		t.Helper()
		r := w.Run(ctx, c)
		if r.IsError {
			t.Fatalf("%s failed: %s", c.Tool, r.Text)
		}
		return r.Text
	}
	ok(ToolCall{Tool: "write_file", Path: "pkg/a.go", Content: "one\ntwo\nthree\n"})
	ok(ToolCall{Tool: "edit_file", Path: "pkg/a.go", OldString: "two", NewString: "TWO"})
	if got := ok(ToolCall{Tool: "read_file", Path: "pkg/a.go", Offset: 2, Limit: 1}); got != "TWO" {
		t.Fatalf("read_file = %q, want TWO", got)
	}
	if got := ok(ToolCall{Tool: "list_files", Path: "pkg"}); got != "a.go" {
		t.Fatalf("list_files = %q", got)
	}
	if got := ok(ToolCall{Tool: "list_files", Glob: "*.go"}); got != "pkg/a.go" {
		t.Fatalf("list_files glob = %q", got)
	}
	if got := ok(ToolCall{Tool: "search_files", Pattern: "TWO", Literal: true}); got != "pkg/a.go:2:TWO" {
		t.Fatalf("search_files = %q", got)
	}
	if got := ok(ToolCall{Tool: "bash", Command: "cat pkg/a.go | wc -l"}); strings.TrimSpace(got) != "3" {
		t.Fatalf("bash = %q", got)
	}
	ok(ToolCall{Tool: "write_output", Name: "proposal", Content: "p"})
	if raw, _ := os.ReadFile(filepath.Join(out, "proposal")); string(raw) != "p" {
		t.Fatalf("write_output wrote %q", raw)
	}
	ok(ToolCall{Tool: "report_progress", Criteria: []string{"c1", "c2"}})
	if raw, _ := os.ReadFile(progress); string(raw) != "c1\nc2\n" {
		t.Fatalf("progress file = %q", raw)
	}

	for name, c := range map[string]ToolCall{
		"escape write":    {Tool: "write_file", Path: "../x", Content: "x"},
		"escape read":     {Tool: "read_file", Path: "/etc/passwd"},
		"missing edit":    {Tool: "edit_file", Path: "pkg/a.go", OldString: "absent", NewString: "x"},
		"ambiguous edit":  {Tool: "edit_file", Path: "pkg/a.go", OldString: "e", NewString: "x"},
		"failing bash":    {Tool: "bash", Command: "exit 3"},
		"bad output name": {Tool: "write_output", Name: "../x", Content: "x"},
		"unknown tool":    {Tool: "nope"},
	} {
		if r := w.Run(ctx, c); !r.IsError {
			t.Errorf("%s: succeeded (%q), want an error result", name, r.Text)
		}
	}
	if r := w.Run(ctx, ToolCall{Tool: "bash", Command: "exit 3"}); !strings.Contains(r.Text, "exit status 3") {
		t.Errorf("bash failure text = %q", r.Text)
	}
}

func TestWorkspaceBashHonorsBashEnv(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, "trace.sh")
	if err := os.WriteFile(envFile, []byte("export TRACED=yes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w := Workspace{Dir: dir, Env: append(os.Environ(), "BASH_ENV="+envFile)}
	if r := w.Run(context.Background(), ToolCall{Tool: "bash", Command: "echo $TRACED"}); strings.TrimSpace(r.Text) != "yes" {
		t.Fatalf("bash did not source BASH_ENV: %q", r.Text)
	}
}
