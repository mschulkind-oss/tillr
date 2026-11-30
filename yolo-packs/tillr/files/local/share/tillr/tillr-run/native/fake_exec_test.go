package native_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/fakes"
	"github.com/mschulkind-oss/tillr/fakes/contracts"
	"github.com/mschulkind-oss/tillr/store"
)

// The scripted fake provider answers the real native adapter over both of its
// loopback seams: TILLR_NATIVE_MOCK_URL (SSE LoopbackProvider) and
// TILLR_BEDROCK_MOCK_URL (SigV4/bearer + binary eventstream). Each case runs
// the real `tillr-run exec` -> backends/native/run-native -> `tillr-run
// native-agent` chain and then checks every captured stream with the Direction
// B DialectContract.

const (
	fakeSession   = "77777777-7777-4777-8777-777777777777"
	commitCommand = "git add -A && git -c user.name=Fake -c user.email=fake@example.invalid commit -qm 'feat: scripted change'"
)

type fakeRun struct {
	t        *testing.T
	dialect  string
	provider *fakes.Provider
	store    *store.Store
	req      run.Request
	laneRoot string
	laneDir  string
	workDir  string
	backends string
	baseSHA  string
	tmp      string
	resumed  bool // the native agent wrote a resume prompt as its own user message
}

type fakeOpts struct {
	footer    bool // stage ending-capability footer instead of call-suspends
	noChange  bool // brief allows no_change
	noGit     bool // plain directory with no ending contract
	timeoutMS int
}

func dialects() []string { return []string{"native", "bedrock"} }

// newFakeRun stages one lane and starts the fake provider for the dialect.
func newFakeRun(t *testing.T, dialect, script string, o fakeOpts) *fakeRun {
	t.Helper()
	parsed, err := fakes.ParseScript([]byte(script))
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	laneRoot := filepath.Join(tmp, "lanes")
	laneDir, workDir, briefPath := stageNativeLane(t, laneRoot, "lane-1", fakeSession)
	f := &fakeRun{t: t, dialect: dialect, laneRoot: laneRoot, laneDir: laneDir, workDir: workDir, tmp: tmp}

	if !o.noGit {
		f.baseSHA = initGitWorktree(t, workDir)
		capability := "call-suspends\n"
		if o.footer {
			capability = "footer\n"
		}
		write(t, filepath.Join(laneDir, "ending-capability"), capability)
		write(t, filepath.Join(laneDir, "base_sha"), f.baseSHA+"\n")
	}
	if !o.noGit && !o.footer {
		raw, _ := os.ReadFile(briefPath)
		finishing := "\n## Finishing\n\nCall `land` once the commit exists, or `obstacle` when a fact blocks the run.\n"
		if o.noChange {
			finishing += "\nA reproduced no-change finding may finish with no_change.\n"
		}
		write(t, briefPath, string(raw)+finishing)
	}

	capability := "call-suspends"
	if o.footer {
		capability = "footer"
	}
	f.provider, err = fakes.NewProvider(fakes.ProviderOptions{
		Script:           parsed,
		StateDir:         filepath.Join(tmp, "fake-state"),
		Seat:             "build",
		Node:             "work",
		ItemID:           "item-native-1",
		RunID:            "run-fake-1",
		EndingCapability: capability,
		WorkDir:          workDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	url, err := f.provider.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.provider.Close)

	t.Setenv("TILLR_RUN_BIN", tillrRunBinary(t))
	// The staged base is this lane's own: never inherit the host lane's pin.
	t.Setenv("TILLR_GOAL_BASE", f.baseSHA)
	// Keep the run's trace outside the lane worktree and out of any outer loop's trace.
	t.Setenv("TILLR_TRACE_DIR", filepath.Join(tmp, "trace"))
	t.Setenv("TILLR_NATIVE_MOCK_URL", "")
	t.Setenv("TILLR_BEDROCK_MOCK_URL", "")
	model := "mock/model-1"
	switch dialect {
	case "native":
		t.Setenv("TILLR_NATIVE_MOCK_URL", url)
	case "bedrock":
		t.Setenv("TILLR_BEDROCK_MOCK_URL", url)
		for _, k := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"} {
			t.Setenv(k, "")
		}
		t.Setenv("AWS_BEARER_TOKEN_BEDROCK", "fake-bearer")
		model = "bedrock/us.anthropic.claude-sonnet-4-20250514-v1:0"
	}

	s, err := store.Open(context.Background(), filepath.Join(tmp, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	f.store = s
	f.backends, _ = filepath.Abs(filepath.Join("..", "backends"))
	adapter := filepath.Join(f.backends, "native", "run-native")
	f.req = run.Request{
		RunID:      "run-fake-1",
		ItemID:     "item-native-1",
		LaneID:     "lane-1",
		Backend:    "native",
		Seat:       "build",
		Command:    []string{adapter, "--backend", "native", "--model", model},
		WorkingDir: run.WorktreeDir,
		TimeoutMS:  o.timeoutMS,
	}
	return f
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// exec runs the staged request once through the real run.Exec.
func (f *fakeRun) exec() run.Record {
	f.t.Helper()
	env, err := run.Exec(context.Background(), f.store, f.req, run.ExecOptions{
		LaneRoot: f.laneRoot, BackendsDir: f.backends, Now: time.Now().UTC(), PausePoll: 20 * time.Millisecond,
	})
	if err != nil {
		f.t.Fatalf("run.Exec: %v", err)
	}
	return decodeRunRecord(f.t, env.Payload)
}

func (f *fakeRun) diagnostics() string {
	if raw, err := os.ReadFile(filepath.Join(f.laneDir, "sessions", fakeSession+".jsonl")); err == nil && !f.resumed {
		return "session:\n" + string(raw)
	}
	errBytes, _ := os.ReadFile(filepath.Join(f.laneDir, "stream.err"))
	var b strings.Builder
	b.WriteString("stderr:\n" + string(errBytes))
	_ = filepath.WalkDir(f.tmp, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !strings.Contains(p, "/.git/") && !strings.Contains(p, "/captures/") {
			if raw, rerr := os.ReadFile(p); rerr == nil && len(raw) < 3000 && !strings.HasSuffix(p, ".db") && !strings.Contains(p, "brief") {
				rel, _ := filepath.Rel(f.tmp, p)
				b.WriteString("\n--- " + rel + "\n" + string(raw))
			}
		}
		return nil
	})
	return b.String()
}

func (f *fakeRun) report() map[string]string {
	f.t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.laneDir, "report.md"))
	if err != nil {
		f.t.Fatal(err)
	}
	head, _, _ := strings.Cut(string(raw), "\n---\n")
	out := map[string]string{}
	for _, line := range strings.Split(head, "\n") {
		if k, v, ok := strings.Cut(line, ": "); ok {
			out[k] = strings.TrimSpace(v)
		}
	}
	return out
}

// checkCaptures is the Direction B check: every request and stream the fake
// saw passes the dialect contract with zero errors, and the native session
// transcript the agent kept passes the loopback session contract.
func (f *fakeRun) checkCaptures() int {
	f.t.Helper()
	caps, err := f.provider.Captures()
	if err != nil {
		f.t.Fatal(err)
	}
	for _, c := range caps {
		req, _ := os.ReadFile(c.RequestPath)
		if c.Dialect == "loopback" {
			merged, merr := fakes.MergeAdjacentRoles(req)
			if merr != nil {
				f.t.Fatal(merr)
			}
			if err := (contracts.LoopbackContract{}).ValidateRequest(merged); err != nil {
				f.t.Errorf("%s: %v", filepath.Base(c.RequestPath), err)
			}
		}
		if c.Status != 200 {
			continue
		}
		resp, _ := os.ReadFile(c.ResponsePath)
		if len(resp) == 0 {
			continue // a crash or stall left nothing complete to judge
		}
		var cerr error
		if c.Dialect == "loopback" {
			_, cerr = (contracts.LoopbackContract{}).Validate(resp)
		} else {
			_, cerr = (contracts.BedrockEventStreamContract{}).Validate(resp)
		}
		if cerr != nil {
			f.t.Errorf("%s: %v", filepath.Base(c.ResponsePath), cerr)
		}
	}
	if raw, err := os.ReadFile(filepath.Join(f.laneDir, "sessions", fakeSession+".jsonl")); err == nil && !f.resumed {
		if _, err := (contracts.LoopbackContract{}).ValidateSession(raw); err != nil {
			f.t.Errorf("session transcript: %v", err)
		}
	}
	return len(caps)
}

func scriptJSON(rules ...string) string {
	return `{"record_version":1,"seat":"build","rules":[` + strings.Join(rules, ",") + `]}`
}

func mustJSON(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func TestLoopbackAndBedrockMockWorkspaceToolsAndFooter(t *testing.T) {
	for _, d := range dialects() {
		t.Run(d, func(t *testing.T) {
			script := scriptJSON(
				`{"id":"work","when":{"turn":1},"thinking":"plan the edit","text":"editing","tool_calls":[
				  {"tool":"write_file","path":"greet/greet.txt","content":"hello\n"},
				  {"tool":"edit_file","path":"greet/greet.txt","old_string":"hello","new_string":"salutations"},
				  {"tool":"read_file","path":"greet/greet.txt"},
				  {"tool":"list_files","path":"greet"},
				  {"tool":"search_files","pattern":"salut","literal":true},
				  {"tool":"report_progress","criterion":"c1"},
				  {"tool":"bash","command":` + mustJSON(commitCommand) + `}],
				  "end":{"kind":"done","summary":"Updated the greeting."},
				  "usage":{"input":1200,"output":180,"cache_read":800,"cost_usd":0.0042}}`,
			)
			f := newFakeRun(t, d, script, fakeOpts{footer: true})
			rec := f.exec()
			if rec.State != run.StateExited || rec.ExitCode == nil || *rec.ExitCode != 0 {
				t.Fatalf("state=%q exit=%v\n%s", rec.State, rec.ExitCode, f.diagnostics())
			}
			if raw, _ := os.ReadFile(filepath.Join(f.workDir, "greet", "greet.txt")); string(raw) != "salutations\n" {
				t.Fatalf("greet.txt = %q", raw)
			}
			if got := f.report()["result"]; got != "done" {
				t.Fatalf("report result = %q, want done", got)
			}
			if n := f.checkCaptures(); n != 2 {
				t.Fatalf("captured %d exchanges, want 2 (tool turn + footer turn)", n)
			}
		})
	}
}

func TestLoopbackAndBedrockMockCallSuspendsEndings(t *testing.T) {
	for _, d := range dialects() {
		t.Run(d+"/land", func(t *testing.T) {
			f := newFakeRun(t, d, scriptJSON(`{"id":"land","when":{},"tool_calls":[
			  {"tool":"write_file","path":"a.txt","content":"v1\n"},
			  {"tool":"bash","command":`+mustJSON(commitCommand)+`}],
			  "end":{"kind":"done","summary":"Offering the commit."}}`), fakeOpts{})
			f.exec()
			assertOffer(t, f, "land")
			f.checkCaptures()
		})
		t.Run(d+"/obstacle", func(t *testing.T) {
			f := newFakeRun(t, d, scriptJSON(`{"id":"obstacle","when":{},
			  "end":{"kind":"obstacle","obstacle_kind":"trunk","fields":{"checks":"go-test-x","base":"abc123"}}}`), fakeOpts{})
			f.exec()
			assertOffer(t, f, "obstacle")
			f.checkCaptures()
		})
		t.Run(d+"/no_change", func(t *testing.T) {
			f := newFakeRun(t, d, scriptJSON(`{"id":"nc","when":{},
			  "end":{"kind":"no_change","cause":"already fixed","evidence":"the test passes","why_no_change":"nothing to change"}}`), fakeOpts{noChange: true})
			f.exec()
			assertOffer(t, f, "no_change")
			f.checkCaptures()
		})
	}
}

// assertOffer finds the landing-offer.json the ending tool parked and checks its tool.
func assertOffer(t *testing.T, f *fakeRun, tool string) {
	t.Helper()
	var found string
	_ = filepath.WalkDir(f.tmp, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "landing-offer.json" {
			found = p
		}
		return nil
	})
	if found == "" {
		t.Fatalf("no landing-offer.json was written\n%s", f.diagnostics())
	}
	raw, _ := os.ReadFile(found)
	var offer map[string]any
	if err := json.Unmarshal(raw, &offer); err != nil {
		t.Fatalf("offer %s: %v", raw, err)
	}
	// A land offer names the commit it offers; the other endings name their tool.
	if tool == "land" {
		if offer["commit"] == nil || offer["base"] != f.baseSHA || offer["call_id"] == nil {
			t.Fatalf("land offer = %s, want commit, call_id and base %s", raw, f.baseSHA)
		}
		return
	}
	if offer["tool"] != tool {
		t.Fatalf("offer = %s, want tool %q", raw, tool)
	}
}

func TestLoopbackAndBedrockMockRepeatCallEndsTheRun(t *testing.T) {
	for _, d := range dialects() {
		t.Run(d, func(t *testing.T) {
			f := newFakeRun(t, d, scriptJSON(`{"id":"loop","when":{},"repeat_call":{"tool_call":{"tool":"read_file","path":"file.txt"},"count":10}}`), fakeOpts{})
			rec := f.exec()
			if rec.EndCause != run.EndRepeatingCall || rec.RepeatingCall == nil || rec.RepeatingCall.Tool != "read_file" || rec.RepeatingCall.Streak != 6 {
				t.Fatalf("cause=%q repeating=%+v\n%s", rec.EndCause, rec.RepeatingCall, f.diagnostics())
			}
			f.checkCaptures()
		})
	}
}

func TestLoopbackAndBedrockMockQuotaWindowRefusesTheRun(t *testing.T) {
	for _, d := range dialects() {
		t.Run(d, func(t *testing.T) {
			f := newFakeRun(t, d, scriptJSON(`{"id":"q","when":{},"quota_window":{"kind":"five_hour","utilization":1,"status":"rejected","reset_after_sec":7200,"terminal":true}}`), fakeOpts{})
			rec := f.exec()
			if rec.State != run.StateExited || rec.ExitCode == nil || *rec.ExitCode == 0 {
				t.Fatalf("state=%q exit=%v, want a non-zero exit\n%s", rec.State, rec.ExitCode, f.diagnostics())
			}
			if got := f.report()["status"]; got != "rejected" {
				t.Fatalf("report status = %q, want rejected", got)
			}
			f.checkCaptures()
		})
	}
}

func TestLoopbackAndBedrockMockStallHitsTheRunWall(t *testing.T) {
	for _, d := range dialects() {
		for _, phase := range []string{"headers", "body"} {
			t.Run(d+"/"+phase, func(t *testing.T) {
				f := newFakeRun(t, d, scriptJSON(`{"id":"s","when":{},"text":"hi","stall":{"phase":"`+phase+`"}}`), fakeOpts{noGit: true, timeoutMS: 3000})
				rec := f.exec()
				if rec.EndCause != run.EndTimeLimit {
					t.Fatalf("cause=%q state=%q, want %q\n%s", rec.EndCause, rec.State, run.EndTimeLimit, f.diagnostics())
				}
				f.checkCaptures()
			})
		}
	}
}

func TestLoopbackAndBedrockMockCrashEndsTheAttempt(t *testing.T) {
	for _, d := range dialects() {
		t.Run(d, func(t *testing.T) {
			f := newFakeRun(t, d, scriptJSON(`{"id":"c","when":{},"crash":{"exit_code":137}}`), fakeOpts{noGit: true})
			rec := f.exec()
			if rec.State != run.StateExited || rec.ExitCode == nil || *rec.ExitCode == 0 {
				t.Fatalf("state=%q exit=%v, want a non-zero exit\n%s", rec.State, rec.ExitCode, f.diagnostics())
			}
			f.checkCaptures()
		})
	}
}

func TestLoopbackAndBedrockMockPauseBarrierThenResume(t *testing.T) {
	for _, d := range dialects() {
		t.Run(d, func(t *testing.T) {
			f := newFakeRun(t, d, scriptJSON(
				`{"id":"before","when":{"invocation":1,"turn":1},"text":"checking","tool_calls":[{"tool":"bash","command":"true"}],"pause_barrier":{"barrier":"mid-work"}}`,
				`{"id":"after","when":{"session_mode":"resume"},"text":"Resumed.\nRESULT: done\n"}`,
			), fakeOpts{noGit: true})
			ctx := context.Background()
			go func() {
				wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
				defer cancel()
				if err := f.provider.Barriers().WaitReached(wctx, "mid-work"); err != nil {
					return
				}
				_ = run.RequestPause(ctx, f.store, f.req.RunID, 30*time.Second, time.Now().UTC())
				time.Sleep(150 * time.Millisecond)
				_ = f.provider.Barriers().Release("mid-work")
			}()
			rec := f.exec()
			if rec.State != run.StatePaused {
				t.Fatalf("first run state=%q, want paused\n%s", rec.State, f.diagnostics())
			}
			if err := f.provider.BeginInvocation(); err != nil {
				t.Fatal(err)
			}
			f.resumed = true
			f.req.Resume = true
			f.req.ResumePrompt = "Continue from where you paused."
			rec = f.exec()
			if rec.State != run.StateExited || rec.ExitCode == nil || *rec.ExitCode != 0 {
				t.Fatalf("resumed state=%q exit=%v\n%s", rec.State, rec.ExitCode, f.diagnostics())
			}
			f.checkCaptures()
		})
	}
}
