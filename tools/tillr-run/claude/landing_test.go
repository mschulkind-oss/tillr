package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
)

type landingFixture struct {
	t          *testing.T
	root       string
	repo       string
	durable    string
	transcript string
	base       string
}

func newLandingFixture(t *testing.T) *landingFixture {
	t.Helper()
	t.Setenv("BOARD_DRAIN_BRIEF", "")
	t.Setenv("TILLR_PAUSE_REQUEST", "")
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	durable := filepath.Join(root, "durable")
	if err := os.MkdirAll(repo, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(durable, 0755); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(root, "session.jsonl")
	if err := os.WriteFile(transcript, nil, 0644); err != nil {
		t.Fatal(err)
	}
	f := &landingFixture{
		t:          t,
		root:       root,
		repo:       repo,
		durable:    durable,
		transcript: transcript,
	}
	f.sh("git", "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "a"), []byte("1"), 0644); err != nil {
		t.Fatal(err)
	}
	f.sh("git", "add", "a")
	f.sh("git", "commit", "-qm", "base")
	f.base = f.head()
	return f
}

func (f *landingFixture) sh(args ...string) {
	f.t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = f.repo
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t",
		"GIT_AUTHOR_EMAIL=t@t",
		"GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@t",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		f.t.Fatalf("%v: %v\n%s", args, err, out)
	}
}

func (f *landingFixture) head() string {
	f.t.Helper()
	out, err := gitRun(f.repo, "rev-parse", "HEAD")
	if err != nil {
		f.t.Fatalf("rev-parse HEAD: %v", err)
	}
	return strings.TrimSpace(out)
}

func (f *landingFixture) commit(text string) string {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.repo, "a"), []byte(text), 0644); err != nil {
		f.t.Fatal(err)
	}
	f.sh("git", "commit", "-qam", text)
	return f.head()
}

func (f *landingFixture) call(command string, event any, extra ...string) (int, string, string) {
	f.t.Helper()
	var stdin bytes.Buffer
	if event != nil {
		raw, err := json.Marshal(event)
		if err != nil {
			f.t.Fatal(err)
		}
		stdin.Write(raw)
	}
	args := append([]string{command, "--durable", f.durable, "--base", f.base}, extra...)
	var stdout, stderr bytes.Buffer
	code := RunLanding(args, &stdin, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func (f *landingFixture) pre(tool, callID string, toolInput map[string]any, extra ...string) (string, string) {
	f.t.Helper()
	if tool == "" {
		tool = landTool
	}
	if callID == "" {
		callID = "toolu_1"
	}
	if toolInput == nil {
		toolInput = map[string]any{}
	}
	event := map[string]any{
		"tool_name":       tool,
		"tool_use_id":     callID,
		"tool_input":      toolInput,
		"cwd":             f.repo,
		"transcript_path": f.transcript,
	}
	code, stdout, stderr := f.call("pre-tool-use", event, extra...)
	if code != 0 {
		f.t.Fatalf("pre-tool-use exit %d: %s", code, stderr)
	}
	if strings.TrimSpace(stdout) == "" {
		return "", ""
	}
	var body struct {
		HookSpecificOutput struct {
			PermissionDecision       string `json:"permissionDecision"`
			PermissionDecisionReason string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(stdout), &body); err != nil {
		f.t.Fatalf("decode pre-tool-use stdout %q: %v", stdout, err)
	}
	return body.HookSpecificOutput.PermissionDecision, body.HookSpecificOutput.PermissionDecisionReason
}

func (f *landingFixture) offer() map[string]any {
	f.t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.durable, "landing-offer.json"))
	if err != nil {
		f.t.Fatalf("read landing-offer.json: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		f.t.Fatalf("decode landing-offer.json: %v", err)
	}
	return out
}

func (f *landingFixture) serve(messages ...map[string]any) []map[string]any {
	f.t.Helper()
	var stdin bytes.Buffer
	for _, m := range messages {
		raw, err := json.Marshal(m)
		if err != nil {
			f.t.Fatal(err)
		}
		stdin.Write(raw)
		stdin.WriteByte('\n')
	}
	var stdout, stderr bytes.Buffer
	code := RunLanding([]string{"mcp", "--durable", f.durable}, &stdin, &stdout, &stderr)
	if code != 0 {
		f.t.Fatalf("mcp exit %d: %s", code, stderr.String())
	}
	var replies []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			f.t.Fatalf("decode mcp reply %q: %v", line, err)
		}
		replies = append(replies, m)
	}
	return replies
}

func (f *landingFixture) stop() map[string]any {
	f.t.Helper()
	event := map[string]any{"cwd": f.repo, "transcript_path": f.transcript}
	code, stdout, stderr := f.call("stop", event)
	if code != 0 {
		f.t.Fatalf("stop exit %d: %s", code, stderr)
	}
	if strings.TrimSpace(stdout) == "" {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		f.t.Fatalf("decode stop stdout %q: %v", stdout, err)
	}
	return out
}

func TestACommittedCleanOfferIsDeferredAndRecordedAsPiRecordsIt(t *testing.T) {
	f := newLandingFixture(t)
	head := f.commit("2")
	decision, reason := f.pre("", "", nil)
	if decision != "defer" || reason != "" {
		t.Fatalf("got (%q, %q), want (defer, '')", decision, reason)
	}
	want := map[string]any{"call_id": "toolu_1", "tool": "land", "commit": head, "base": f.base, "transcript": f.transcript}
	if got := f.offer(); !reflect.DeepEqual(got, want) {
		t.Fatalf("offer = %#v, want %#v", got, want)
	}
}

func TestExtractorUsesOnlyTheCommitOfferAsTheSuccessEnding(t *testing.T) {
	f := newLandingFixture(t)
	f.commit("2")
	decision, reason := f.pre("", "", nil)
	if decision != "defer" || reason != "" {
		t.Fatalf("got (%q, %q), want (defer, '')", decision, reason)
	}
	offerPath := filepath.Join(f.durable, "landing-offer.json")
	extractor, err := filepath.Abs(filepath.Join("..", "backends", "claude", "extract-report"))
	if err != nil {
		t.Fatal(err)
	}
	for _, legacy := range []bool{false, true} {
		if legacy {
			m := f.offer()
			m["summary"] = "claimed test results"
			raw, _ := json.Marshal(m)
			if err := os.WriteFile(offerPath, raw, 0644); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command(extractor, "--backend", "claude", "--landing-offer", offerPath)
		cmd.Stdin = strings.NewReader("")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("extract-report (legacy=%v): %v\n%s", legacy, err, out)
		}
		text := string(out)
		if !strings.Contains(text, "complete: yes\nresult: done\n") {
			t.Fatalf("legacy=%v: missing complete/done in:\n%s", legacy, text)
		}
		if strings.Contains(text, "claimed test results") {
			t.Fatalf("legacy=%v: leaked summary in:\n%s", legacy, text)
		}
	}
}

func TestChecksAWorkerCanFixReturnAtOnceAndWriteNoOffer(t *testing.T) {
	f := newLandingFixture(t)
	decision, reason := f.pre("", "", nil)
	if decision != "deny" || !strings.Contains(reason, "HEAD is still the staged base") {
		t.Fatalf("base check: got (%q, %q)", decision, reason)
	}
	f.commit("2")
	if err := os.WriteFile(filepath.Join(f.repo, "dirty"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	decision, reason = f.pre("", "", nil)
	if decision != "deny" || !strings.Contains(reason, "dirty") {
		t.Fatalf("dirty check: got (%q, %q)", decision, reason)
	}
	_ = os.Remove(filepath.Join(f.repo, "dirty"))
	f.sh("git", "mv", "a", "renamed_a")
	decision, reason = f.pre("", "", nil)
	if decision != "deny" || !strings.Contains(reason, "renamed_a") || !strings.Contains(reason, "a") {
		t.Fatalf("rename check: got (%q, %q)", decision, reason)
	}
	f.sh("git", "reset", "-q", "--hard", "HEAD")
	if _, err := os.Stat(filepath.Join(f.durable, "landing-offer.json")); !os.IsNotExist(err) {
		t.Fatalf("expected no landing-offer.json, got err=%v", err)
	}
}

func TestUnformattedGoFilesAreDeniedWithFileNamesUntilFormatted(t *testing.T) {
	f := newLandingFixture(t)
	// The real gate runs against this fixture's temporary repository. A lane worker's PATH puts the
	// lane shim first, and the shim refuses a gate run without --root or --store, so the offer check
	// must use the gate binary behind the shim.
	t.Setenv("TILLR_GATE_BIN", unshimmedTillrGate(t))
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	justfileBytes, err := os.ReadFile(filepath.Join(repoRoot, ".justfile"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.repo, ".justfile"), justfileBytes, 0644); err != nil {
		t.Fatal(err)
	}
	checksDir := filepath.Join(f.repo, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0755); err != nil {
		t.Fatal(err)
	}
	formatJSON, err := os.ReadFile(filepath.Join(repoRoot, "tools", "gate", "checks", "format.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checksDir, "format.json"), formatJSON, 0644); err != nil {
		t.Fatal(err)
	}
	exampleDir := filepath.Join(f.repo, "tools", "example")
	if err := os.MkdirAll(exampleDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(exampleDir, "unformatted.go"), []byte("package example\nfunc bad(){println(1)}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	f.sh("git", "add", ".justfile", "tools/gate/checks/format.json", "tools/example/unformatted.go")
	f.sh("git", "commit", "-qm", "unformatted")

	decision, reason := f.pre("", "", nil)
	if decision != "deny" || !strings.Contains(reason, "tools/example/unformatted.go") {
		t.Fatalf("unformatted check: got (%q, %q)", decision, reason)
	}
	if _, err := os.Stat(filepath.Join(f.durable, "landing-offer.json")); !os.IsNotExist(err) {
		t.Fatalf("expected no landing-offer.json, got err=%v", err)
	}
	f.sh("just", "format")
	f.sh("git", "add", "tools/example/unformatted.go")
	f.sh("git", "commit", "-q", "--amend", "--no-edit")
	decision, reason = f.pre("", "", nil)
	if decision != "defer" || reason != "" {
		t.Fatalf("after format: got (%q, %q), want (defer, '')", decision, reason)
	}
}

func TestOfferChecksHandleMissingOrFileTMPDIR(t *testing.T) {
	f := newLandingFixture(t)
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	justfile, err := os.ReadFile(filepath.Join(repoRoot, ".justfile"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.repo, ".justfile"), justfile, 0644); err != nil {
		t.Fatal(err)
	}
	checksDir := filepath.Join(f.repo, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0755); err != nil {
		t.Fatal(err)
	}
	formatJSON, err := os.ReadFile(filepath.Join(repoRoot, "tools", "gate", "checks", "format.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checksDir, "format.json"), formatJSON, 0644); err != nil {
		t.Fatal(err)
	}
	exampleDir := filepath.Join(f.repo, "tools", "example")
	if err := os.MkdirAll(exampleDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(exampleDir, "formatted.go"), []byte("package example\n\nfunc ok() { println(1) }\n"), 0644); err != nil {
		t.Fatal(err)
	}
	f.sh("git", "add", ".justfile", "tools/gate/checks/format.json", "tools/example/formatted.go")
	f.sh("git", "commit", "-qm", "formatted")
	head, err := HeadOf(f.repo)
	if err != nil {
		t.Fatal(err)
	}

	missingTmp := filepath.Join(t.TempDir(), "tr-438667-1")
	t.Setenv("TMPDIR", missingTmp)
	if err := RunOfferChecks(OfferCheckRequest{CWD: f.repo, DurableDir: f.durable, BaseSHA: f.base, HeadSHA: head}); err != nil {
		t.Fatalf("missing TMPDIR: got %v, want nil", err)
	}
	if info, err := os.Stat(missingTmp); err != nil || !info.IsDir() {
		t.Fatalf("expected %s to be created as directory, err=%v", missingTmp, err)
	}

	fileTmp := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(fileTmp, []byte("x\n"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", fileTmp)
	if err := RunOfferChecks(OfferCheckRequest{CWD: f.repo, DurableDir: f.durable, BaseSHA: f.base, HeadSHA: head}); err != nil {
		t.Fatalf("file TMPDIR: got %v, want nil", err)
	}
}

func TestACommitAlreadyRefusedIsDeniedWithTheStoredAnswer(t *testing.T) {
	f := newLandingFixture(t)
	head := f.commit("2")
	state, _ := json.Marshal(map[string]any{
		"refused": []map[string]any{{"commit": head, "answer": "ANSWER: gate said no"}},
	})
	if err := os.WriteFile(filepath.Join(f.durable, "landing-state.json"), state, 0644); err != nil {
		t.Fatal(err)
	}
	decision, reason := f.pre("", "", nil)
	if decision != "deny" || !strings.Contains(reason, "A new commit is required.\nANSWER: gate said no") {
		t.Fatalf("got (%q, %q)", decision, reason)
	}
}

func TestLandIgnoresOldReportOnlyRefusalsButHonorsContentRefusals(t *testing.T) {
	f := newLandingFixture(t)
	commit := f.commit("2")
	if d, _ := f.pre("", "", nil); d != "defer" {
		t.Fatalf("first pre = %q, want defer", d)
	}
	first := f.offer()
	_ = os.Remove(filepath.Join(f.durable, "landing-offer.json"))

	statePath := filepath.Join(f.durable, "landing-state.json")
	report := map[string]any{"commit": commit, "summary": "old summary", "answer": "Criterion c2 (report): missing results", "report_only": true}
	content := map[string]any{"commit": commit, "answer": "Criterion c1 (content): missing test"}
	raw, _ := json.Marshal(map[string]any{"refused": []any{report, content}})
	if err := os.WriteFile(statePath, raw, 0644); err != nil {
		t.Fatal(err)
	}
	decision, reason := f.pre("", "next", nil)
	if decision != "deny" || !strings.Contains(reason, "Criterion c1 (content)") {
		t.Fatalf("got (%q, %q)", decision, reason)
	}

	raw, _ = json.Marshal(map[string]any{"refused": []any{report}})
	if err := os.WriteFile(statePath, raw, 0644); err != nil {
		t.Fatal(err)
	}
	decision, reason = f.pre("", "next", nil)
	if decision != "defer" || reason != "" {
		t.Fatalf("got (%q, %q), want (defer, '')", decision, reason)
	}
	first["call_id"] = "next"
	if got := f.offer(); !reflect.DeepEqual(got, first) {
		t.Fatalf("offer = %#v, want %#v", got, first)
	}
}

func TestASiblingCallIsDeniedWhileAnOfferIsOpenAndAllowedOnceItHasItsResult(t *testing.T) {
	f := newLandingFixture(t)
	f.commit("2")
	if d, _ := f.pre("", "", nil); d != "defer" {
		t.Fatalf("initial pre = %q", d)
	}
	if d, _ := f.pre("Bash", "toolu_2", nil); d != "deny" {
		t.Fatalf("sibling Bash = %q, want deny", d)
	}
	if d, _ := f.pre("", "toolu_3", nil); d != "deny" {
		t.Fatalf("second land = %q, want deny", d)
	}
	if d, _ := f.pre("", "toolu_1", nil); d != "defer" {
		t.Fatalf("replay parked call = %q, want defer", d)
	}
	row, _ := json.Marshal(map[string]any{
		"type":    "user",
		"message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_1", "content": "x"}}},
	})
	if err := os.WriteFile(f.transcript, append(row, '\n'), 0644); err != nil {
		t.Fatal(err)
	}
	if d, r := f.pre("Bash", "toolu_2", nil); d != "" || r != "" {
		t.Fatalf("after result Bash = (%q, %q), want ('', '')", d, r)
	}
	if _, err := os.Stat(filepath.Join(f.durable, "landing-offer.json")); !os.IsNotExist(err) {
		t.Fatalf("expected landing-offer.json removed, err=%v", err)
	}
}

func TestTheStagedAnswerForThisCallIsAllowedThroughToTheServer(t *testing.T) {
	f := newLandingFixture(t)
	f.commit("2")
	raw, _ := json.Marshal(map[string]any{"call_id": "toolu_1", "text": "ANSWER"})
	if err := os.WriteFile(filepath.Join(f.durable, "landing-answer.json"), raw, 0644); err != nil {
		t.Fatal(err)
	}
	if d, _ := f.pre("", "", nil); d != "allow" {
		t.Fatalf("got %q, want allow", d)
	}
}

// newUnresolvableHeadFixture returns a landing fixture whose cwd cannot resolve HEAD: either
// a plain directory (not a repository) or a repository initialised with no commits.
func newUnresolvableHeadFixture(t *testing.T, initRepo bool) *landingFixture {
	t.Helper()
	t.Setenv("BOARD_DRAIN_BRIEF", "")
	t.Setenv("TILLR_PAUSE_REQUEST", "")
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	durable := filepath.Join(root, "durable")
	for _, dir := range []string{repo, durable} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	transcript := filepath.Join(root, "session.jsonl")
	if err := os.WriteFile(transcript, nil, 0644); err != nil {
		t.Fatal(err)
	}
	f := &landingFixture{t: t, root: root, repo: repo, durable: durable, transcript: transcript}
	if initRepo {
		f.sh("git", "init", "-q")
	}
	return f
}

func TestObstacleWithUnresolvableHeadIsJudgedWithoutGitFailure(t *testing.T) {
	for _, tc := range []struct {
		name     string
		initRepo bool
	}{{"non-git-dir", false}, {"unborn-head", true}} {
		t.Run(tc.name+"/owner", func(t *testing.T) {
			f := newUnresolvableHeadFixture(t, tc.initRepo)
			decision, reason := f.pre(obstacleTool, "owner-clean", map[string]any{"kind": "owner", "question": "Which?"})
			if decision != "defer" {
				t.Fatalf("owner obstacle: decision=%q reason=%q, want defer", decision, reason)
			}
			if offer := f.offer(); offer["tool"] != "obstacle" || offer["obstacle"].(map[string]any)["kind"] != "owner" {
				t.Fatalf("owner obstacle offer = %#v", offer)
			}
		})
		t.Run(tc.name+"/seat", func(t *testing.T) {
			f := newUnresolvableHeadFixture(t, tc.initRepo)
			if decision, reason := f.pre(obstacleTool, "seat-clean", map[string]any{"kind": "seat", "tried": "t", "missing": "m"}); decision != "defer" {
				t.Fatalf("seat obstacle: decision=%q reason=%q, want defer (no effectiveBase match without HEAD)", decision, reason)
			}
		})
		t.Run(tc.name+"/invalid-payload", func(t *testing.T) {
			f := newUnresolvableHeadFixture(t, tc.initRepo)
			if decision, reason := f.pre(obstacleTool, "owner-invalid", map[string]any{"kind": "owner"}); decision != "deny" || !strings.Contains(reason, "missing required field(s): question") {
				t.Fatalf("invalid owner obstacle: decision=%q reason=%q, want missing QUESTION denial", decision, reason)
			}
		})
		t.Run(tc.name+"/land", func(t *testing.T) {
			f := newUnresolvableHeadFixture(t, tc.initRepo)
			// Land cannot judge a candidate without HEAD, so the hook fails closed: exit 2 blocks the call.
			event := map[string]any{
				"tool_name":       landTool,
				"tool_use_id":     "land-1",
				"tool_input":      map[string]any{},
				"cwd":             f.repo,
				"transcript_path": f.transcript,
			}
			if code, stdout, _ := f.call("pre-tool-use", event); code != 2 || strings.TrimSpace(stdout) != "" {
				t.Fatalf("land without HEAD: exit=%d stdout=%q, want blocked exit 2 with no decision", code, stdout)
			}
		})
		t.Run(tc.name+"/no-change", func(t *testing.T) {
			f := newUnresolvableHeadFixture(t, tc.initRepo)
			finding := map[string]any{"cause": "sibling fix", "evidence": "go test passed", "why_no_change": "already green"}
			event := map[string]any{
				"tool_name":       noChangeTool,
				"tool_use_id":     "nc-1",
				"tool_input":      finding,
				"cwd":             f.repo,
				"transcript_path": f.transcript,
			}
			if code, stdout, _ := f.call("pre-tool-use", event, "--allow-no-change"); code != 2 || strings.TrimSpace(stdout) != "" {
				t.Fatalf("no_change without HEAD: exit=%d stdout=%q, want blocked exit 2 with no decision", code, stdout)
			}
		})
	}
}

func TestSeatObstacleOnCleanWorktreeAtEffectiveBaseIsDenied(t *testing.T) {
	f := newLandingFixture(t)

	decision, reason := f.pre(obstacleTool, "seat-clean", map[string]any{"kind": "seat", "tried": "t", "missing": "m"})
	if decision != "deny" || !strings.Contains(reason, "needs an attempt") {
		t.Fatalf("seat obstacle on clean worktree at base: decision=%q reason=%q, want attempt denial", decision, reason)
	}
}

func TestObstacleIsValidatedAndDeferredInThePiOfferShape(t *testing.T) {
	f := newLandingFixture(t)
	d, r := f.pre(obstacleTool, "toolu_1", map[string]any{"kind": "fence", "evidence": "e"})
	if d != "deny" || !strings.Contains(r, `Invalid obstacle kind "fence"`) {
		t.Fatalf("bad kind: (%q, %q)", d, r)
	}
	d, r = f.pre(obstacleTool, "toolu_1", map[string]any{"kind": "tooling", "command": "check", "paths": "---, ```", "evidence": "e"})
	if d != "deny" || !strings.Contains(r, "missing required field(s): paths") {
		t.Fatalf("blank paths: (%q, %q)", d, r)
	}
	d, r = f.pre(obstacleTool, "toolu_scratch", map[string]any{"kind": "tooling", "command": `sh -c "check .tillr/items/item-a/scratch/run-1/artifact"`, "paths": "tools/", "evidence": "e"})
	if d != "deny" || !strings.Contains(r, "fresh repo worktree") {
		t.Fatalf("lane-local scratch command: (%q, %q)", d, r)
	}
	d, r = f.pre(obstacleTool, "toolu_1", map[string]any{"kind": "seat", "tried": "t", "missing": "m"})
	if d != "deny" {
		t.Fatalf("seat without attempt: (%q, %q)", d, r)
	}
	if parsed, err := validateObstacle(map[string]any{"kind": "definition", "criteria": "c1", "evidence": "e", "decisions": " D-1, d.md#R-2 "}); err != nil || parsed["fields"].(map[string]string)["DECISIONS"] != "D-1, d.md#R-2" {
		t.Fatalf("decisions not preserved: %v %v", parsed, err)
	}
	if parsed, err := validateObstacle(map[string]any{"kind": "definition", "criteria": "c1", "evidence": "e"}); err != nil || parsed["fields"].(map[string]string)["DECISIONS"] != "" {
		t.Fatalf("omitted decisions: %v %v", parsed, err)
	}
	d, _ = f.pre(obstacleTool, "toolu_1", map[string]any{"kind": "owner", "question": "Which?"})
	if d != "defer" {
		t.Fatalf("owner obstacle: %q, want defer", d)
	}
	offer := f.offer()
	wantObs := map[string]any{"kind": "owner", "fields": map[string]any{"QUESTION": "Which?"}}
	if !reflect.DeepEqual(offer["obstacle"], wantObs) || offer["tool"] != "obstacle" {
		t.Fatalf("offer = %#v", offer)
	}
}

func mcpCallMsg(callID string) map[string]any {
	return map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "land",
			"arguments": map[string]any{},
			"_meta":     map[string]any{"claudecode/toolUseId": callID},
		},
	}
}

func TestMcpListsBothToolsAndCarriesTheNamingInstruction(t *testing.T) {
	f := newLandingFixture(t)
	replies := f.serve(
		map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-03-26"}},
		map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"},
		map[string]any{"jsonrpc": "2.0", "id": 3, "method": "tools/list"},
	)
	if len(replies) != 2 {
		t.Fatalf("got %d replies, want 2", len(replies))
	}
	initRes := replies[0]["result"].(map[string]any)
	if !strings.Contains(strField(initRes, "instructions"), "mcp__tillr__land") {
		t.Fatalf("instructions = %q", initRes["instructions"])
	}
	toolsRes := replies[1]["result"].(map[string]any)["tools"].([]any)
	var names []string
	for _, item := range toolsRes {
		names = append(names, strField(item.(map[string]any), "name"))
	}
	if !reflect.DeepEqual(names, []string{"land", "obstacle", "surface_work", "rebase_trunk"}) {
		t.Fatalf("tools = %v, want [land obstacle surface_work rebase_trunk]", names)
	}
}

func TestMcpTheAnswerIsTheCallsOwnErrorResult(t *testing.T) {
	f := newLandingFixture(t)
	raw, _ := json.Marshal(map[string]any{"call_id": "toolu_1", "text": "ANSWER: refused\ncheck go-test"})
	if err := os.WriteFile(filepath.Join(f.durable, "landing-answer.json"), raw, 0644); err != nil {
		t.Fatal(err)
	}
	replies := f.serve(mcpCallMsg("toolu_1"))
	if len(replies) != 1 {
		t.Fatalf("got %d replies, want 1", len(replies))
	}
	want := map[string]any{
		"content": []any{map[string]any{"type": "text", "text": "ANSWER: refused\ncheck go-test"}},
		"isError": true,
	}
	if !reflect.DeepEqual(replies[0]["result"], want) {
		t.Fatalf("result = %#v, want %#v", replies[0]["result"], want)
	}
}

func TestMcpACallThatWasNotParkedReportsSoAndClearsItsOffer(t *testing.T) {
	f := newLandingFixture(t)
	raw, _ := json.Marshal(map[string]any{"call_id": "toolu_1"})
	if err := os.WriteFile(filepath.Join(f.durable, "landing-offer.json"), raw, 0644); err != nil {
		t.Fatal(err)
	}
	replies := f.serve(mcpCallMsg("toolu_1"))
	res := replies[0]["result"].(map[string]any)
	if res["isError"] != true {
		t.Fatalf("expected isError=true, got %#v", res)
	}
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "by itself") {
		t.Fatalf("text = %q", text)
	}
	if _, err := os.Stat(filepath.Join(f.durable, "landing-offer.json")); !os.IsNotExist(err) {
		t.Fatalf("expected landing-offer.json removed, err=%v", err)
	}
}

func TestTranscriptHeldStates(t *testing.T) {
	f := newLandingFixture(t)
	writeRows := func(rows []map[string]any) {
		var buf bytes.Buffer
		for _, r := range rows {
			raw, _ := json.Marshal(r)
			buf.Write(raw)
			buf.WriteByte('\n')
		}
		if err := os.WriteFile(f.transcript, buf.Bytes(), 0644); err != nil {
			t.Fatal(err)
		}
	}
	deferred := map[string]any{
		"type":       "attachment",
		"attachment": map[string]any{"type": "hook_deferred_tool", "toolUseID": "toolu_1", "toolName": "mcp__tillr__land"},
	}
	result := map[string]any{
		"type":    "user",
		"message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_1", "content": "a"}}},
	}

	// Unresolved deferred call is held (0).
	writeRows([]map[string]any{deferred})
	if code := Held(f.transcript, "toolu_1"); code != 0 {
		t.Fatalf("unresolved deferred = %d, want 0", code)
	}
	// Call with its result saved is reported resolved (3).
	writeRows([]map[string]any{deferred, result})
	if code := Held(f.transcript, "toolu_1"); code != 3 {
		t.Fatalf("resolved = %d, want 3", code)
	}
	// No marker or another call is not held (1).
	writeRows([]map[string]any{{"type": "user"}})
	if code := Held(f.transcript, "toolu_1"); code != 1 {
		t.Fatalf("no marker = %d, want 1", code)
	}
	writeRows([]map[string]any{deferred})
	if code := Held(f.transcript, "toolu_9"); code != 1 {
		t.Fatalf("other call = %d, want 1", code)
	}
	// Marker beyond the tail window is not held (1).
	filler := map[string]any{
		"type":    "assistant",
		"message": map[string]any{"content": []any{map[string]any{"type": "text", "text": strings.Repeat("x", 4096)}}},
	}
	rows := make([]map[string]any, 0, 401)
	rows = append(rows, deferred)
	for i := 0; i < 400; i++ {
		rows = append(rows, filler)
	}
	writeRows(rows)
	if code := Held(f.transcript, "toolu_1"); code != 1 {
		t.Fatalf("beyond tail window = %d, want 1", code)
	}
}

func TestStopPlainStopIsNudgedOncePerState(t *testing.T) {
	f := newLandingFixture(t)
	first := f.stop()
	if first == nil || first["decision"] != "block" || !strings.Contains(strField(first, "reason"), "mcp__tillr__land") {
		t.Fatalf("first stop = %#v", first)
	}
	if second := f.stop(); second != nil {
		t.Fatalf("same state stop = %#v, want nil", second)
	}
	f.commit("2")
	third := f.stop()
	if third == nil || third["decision"] != "block" {
		t.Fatalf("moved state stop = %#v, want block", third)
	}
}

func TestStopSurfacesGitErrorsWithoutSettling(t *testing.T) {
	nonGit := t.TempDir()
	durable := t.TempDir()
	_, err := stopHook(map[string]any{"cwd": nonGit}, durable, "deadbeef", false)
	if err == nil {
		t.Fatal("expected stopHook to return git error for non-git cwd, got nil")
	}
}

func TestStopOnlyACleanUnchangedPieceCanFinishWithADoneReport(t *testing.T) {
	f := newLandingFixture(t)
	brief := filepath.Join(f.root, "brief.md")
	section := "## Workflow node\n\nRun only node work/piece-mirror on the build seat; access: write.\nAn unchanged piece may finish without a commit.\n"
	t.Setenv("BOARD_DRAIN_BRIEF", brief)

	report := func(text string) {
		row, _ := json.Marshal(map[string]any{
			"type":    "assistant",
			"message": map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}},
		})
		if err := os.WriteFile(f.transcript, append(row, '\n'), 0644); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(brief, []byte(section), 0644); err != nil {
		t.Fatal(err)
	}
	report("Verified: pack sync left no diff.\n\nRESULT: done")
	if got := f.stop(); got != nil {
		t.Fatalf("clean unchanged piece with RESULT: done got %#v, want nil", got)
	}

	if err := os.WriteFile(brief, []byte("Brief\n## Saved request words (verbatim; 123 bytes)\n"+section), 0644); err != nil {
		t.Fatal(err)
	}
	if got := f.stop(); got == nil || got["decision"] != "block" {
		t.Fatalf("saved-words spoof got %#v, want block", got)
	}

	if err := os.WriteFile(brief, []byte(section), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.repo, "scratch"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	if got := f.stop(); got == nil || got["decision"] != "block" {
		t.Fatalf("dirty unchanged piece got %#v, want block", got)
	}
	_ = os.Remove(filepath.Join(f.repo, "scratch"))

	report("Still working")
	if got := f.stop(); got == nil || got["decision"] != "block" {
		t.Fatalf("non-done report got %#v, want block", got)
	}

	f.commit("2")
	report("Changed and verified.\n\nRESULT: done")
	if got := f.stop(); got == nil || got["decision"] != "block" {
		t.Fatalf("committed piece got %#v, want block", got)
	}
}

func TestStopARequestedPauseIsNeverNudged(t *testing.T) {
	f := newLandingFixture(t)
	pause := filepath.Join(f.root, "pause")
	if err := os.WriteFile(pause, nil, 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_PAUSE_REQUEST", pause)
	if got := f.stop(); got != nil {
		t.Fatalf("pause stop = %#v, want nil", got)
	}
}

func TestPrepareWritesStdioServerAndTwoHooksMergedOverGivenSettings(t *testing.T) {
	f := newLandingFixture(t)
	extraJSON := filepath.Join(f.root, "policy-settings.json")
	if err := os.WriteFile(extraJSON, []byte(`{"env":{"B":"1"},"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"true"}]}]}}`), 0644); err != nil {
		t.Fatal(err)
	}
	extraList := filepath.Join(f.root, "extra.bin")
	if err := os.WriteFile(extraList, []byte(extraJSON+"\x00"+`{"permissions":{"allow":["Read"]}}`+"\x00"), 0644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := f.call("prepare", nil, "--settings-json", `{"env":{"A":""}}`, "--extra-settings-file", extraList)
	if code != 0 {
		t.Fatalf("prepare exit %d: %s", code, stderr)
	}

	mcpRaw, err := os.ReadFile(filepath.Join(f.durable, "claude-mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	var mcpDoc map[string]any
	if err := json.Unmarshal(mcpRaw, &mcpDoc); err != nil {
		t.Fatal(err)
	}
	mcp := mcpDoc["mcpServers"].(map[string]any)["tillr"].(map[string]any)
	if mcp["type"] != "stdio" {
		t.Fatalf("mcp type = %v", mcp["type"])
	}
	argsRaw := mcp["args"].([]any)
	var args []string
	for _, a := range argsRaw {
		args = append(args, a.(string))
	}
	wantTail := []string{"mcp", "--durable", f.durable}
	if len(args) < 1 || !reflect.DeepEqual(args[1:], wantTail) {
		t.Fatalf("mcp args = %v, want [claude-landing %v]", args, wantTail)
	}

	settingsRaw, err := os.ReadFile(filepath.Join(f.durable, "claude-settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err := json.Unmarshal(settingsRaw, &settings); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(settings["env"], map[string]any{"A": "", "B": "1"}) {
		t.Fatalf("env = %#v", settings["env"])
	}
	if !reflect.DeepEqual(settings["permissions"], map[string]any{"allow": []any{"Read"}}) {
		t.Fatalf("permissions = %#v", settings["permissions"])
	}
	hooks := settings["hooks"].(map[string]any)
	preList := hooks["PreToolUse"].([]any)
	if len(preList) != 2 {
		t.Fatalf("len(PreToolUse) = %d, want 2", len(preList))
	}
	preCmd := preList[1].(map[string]any)["hooks"].([]any)[0].(map[string]any)["command"].(string)
	if !strings.Contains(preCmd, "pre-tool-use") {
		t.Fatalf("PreToolUse command = %q", preCmd)
	}
	stopCmd := hooks["Stop"].([]any)[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)["command"].(string)
	if !strings.Contains(stopCmd, " stop ") {
		t.Fatalf("Stop command = %q", stopCmd)
	}
}

func TestNoChangeToolAllowedOnSingleWorkerBriefAndDefersCleanOffer(t *testing.T) {
	f := newLandingFixture(t)
	brief := filepath.Join(f.root, "brief.md")
	if err := os.WriteFile(brief, []byte("## Finishing\n\nA reproduced no-change finding may finish with no_change.\n"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BOARD_DRAIN_BRIEF", brief)

	code, _, stderr := f.call("prepare", nil)
	if code != 0 {
		t.Fatalf("prepare exit %d: %s", code, stderr)
	}
	mcpRaw, err := os.ReadFile(filepath.Join(f.durable, "claude-mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mcpRaw), "--allow-no-change") {
		t.Fatalf("claude-mcp.json lacks --allow-no-change: %s", mcpRaw)
	}

	finding := map[string]any{"cause": "sibling fix", "evidence": "go test passed", "why_no_change": "already green"}
	if d, _ := f.pre(noChangeTool, "nc-1", finding); d != "deny" {
		t.Fatalf("without --allow-no-change: got %q, want deny", d)
	}
	if d, _ := f.pre(noChangeTool, "nc-1", finding, "--allow-no-change"); d != "defer" {
		t.Fatalf("with --allow-no-change: got %q, want defer", d)
	}
	offer := f.offer()
	if offer["tool"] != "no_change" || !reflect.DeepEqual(offer["finding"], finding) {
		t.Fatalf("offer = %#v", offer)
	}
}

func TestAnswerSplitsCallIDAndText(t *testing.T) {
	f := newLandingFixture(t)
	ansFile := filepath.Join(f.durable, "landing-answer.json")
	idOut := filepath.Join(f.durable, "id")
	textOut := filepath.Join(f.durable, "text")
	if err := os.WriteFile(ansFile, []byte(`{"call_id":"toolu_1","text":"ANSWER: refused"}`), 0644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := RunLanding([]string{"answer", ansFile, idOut, textOut}, nil, &stdout, &stderr); code != 0 {
		t.Fatalf("answer exit %d: %s", code, stderr.String())
	}
	idBytes, _ := os.ReadFile(idOut)
	textBytes, _ := os.ReadFile(textOut)
	if string(idBytes) != "toolu_1" || string(textBytes) != "ANSWER: refused" {
		t.Fatalf("got (%q, %q)", string(idBytes), string(textBytes))
	}
	if err := os.WriteFile(ansFile, []byte(`{"call_id":"","text":"x"}`), 0644); err != nil {
		t.Fatal(err)
	}
	if code := RunLanding([]string{"answer", ansFile, idOut, textOut}, nil, &stdout, &stderr); code != 1 {
		t.Fatalf("empty call_id exit = %d, want 1", code)
	}
}

// lastRunDurable names the scratch directory of a later run of the same attempt, the way the
// runner names a restart's scratch.
func (f *landingFixture) laterRun() {
	f.t.Helper()
	later := filepath.Join(f.root, "scratch", "run-item-a1-n2-restart")
	if err := os.MkdirAll(later, 0755); err != nil {
		f.t.Fatal(err)
	}
	f.durable = later
}

func writeTranscript(t *testing.T, path string, rows ...string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(rows, "\n")+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
}

func toolUseRow(msgID string, ids ...string) string {
	var blocks []string
	for _, id := range ids {
		blocks = append(blocks, `{"type":"tool_use","id":"`+id+`","name":"mcp__tillr__land","input":{}}`)
	}
	return `{"type":"assistant","message":{"id":"` + msgID + `","content":[` + strings.Join(blocks, ",") + `]}}`
}

func (f *landingFixture) fault() map[string]any {
	f.t.Helper()
	rec, err := readRecord(filepath.Join(f.durable, "adapter-fault.json"))
	if err != nil {
		f.t.Fatal(err)
	}
	return rec
}

func TestALoneUnparkedEndingCallIsAnAdapterFaultWithOneRecord(t *testing.T) {
	f := newLandingFixture(t)
	t.Setenv("BOARD_DRAIN_RUN", "run-item-a1-n2-restart")
	writeTranscript(t, f.transcript, toolUseRow("msg_1", "toolu_1"))
	// The hook saw the call and did not defer it (it failed), so the server ran it.
	if err := writeOffer(filepath.Join(f.durable, "landing-seen.json"), map[string]any{
		"call_id": "toolu_1", "transcript": f.transcript, "session_id": "sess-1",
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		res := f.serve(mcpCallMsg("toolu_1"))[0]["result"].(map[string]any)
		text := res["content"].([]any)[0].(map[string]any)["text"].(string)
		if strings.Contains(text, "by itself") || !strings.Contains(text, "adapter fault") {
			t.Fatalf("text = %q", text)
		}
	}
	fault := f.fault()
	for key, want := range map[string]string{"kind": "not-parked", "call_id": "toolu_1", "session_id": "sess-1", "run_id": "run-item-a1-n2-restart"} {
		if strField(fault, key) != want {
			t.Fatalf("fault %s = %q, want %q (%v)", key, strField(fault, key), want, fault)
		}
	}
}

func TestPreToolUseOfferCheckTimeoutDoesNotFaultUnparkedLand(t *testing.T) {
	f := newLandingFixture(t)
	writeTranscript(t, f.transcript, toolUseRow("msg_1", "toolu_1"), toolUseRow("msg_2", "toolu_2"))
	// Like a harness timeout, the call arrives without an offer or answer after
	// the deadline recorded by the hook. The deadline only applies to that call.
	if err := writeOffer(filepath.Join(f.durable, seenFile), map[string]any{
		"call_id": "toolu_1", "transcript": f.transcript, "session_id": "sess-1",
		"offer_check_deadline": time.Now().Add(-time.Minute).Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	result := f.serve(mcpCallMsg("toolu_1"))[0]["result"].(map[string]any)
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	if result["isError"] != true || !strings.Contains(text, "Offer checks timed out") {
		t.Fatalf("MCP result = %v, want retryable offer-check timeout refusal", result)
	}
	if f.fault() != nil {
		t.Fatalf("timed-out call wrote an adapter fault: %v", f.fault())
	}

	// An ordinary unparked call still faults even if a different call timed out.
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	t.Setenv("BOARD_DRAIN_SESSION", "sess-1")
	project := filepath.Join(config, "projects", "fixture")
	if err := os.MkdirAll(project, 0755); err != nil {
		t.Fatal(err)
	}
	writeTranscript(t, filepath.Join(project, "sess-1.jsonl"), toolUseRow("msg_2", "toolu_2"))
	f.serve(mcpCallMsg("toolu_2"))
	if fault := f.fault(); strField(fault, "kind") != "not-parked" || strField(fault, "call_id") != "toolu_2" {
		t.Fatalf("ordinary unparked call wrote %v, want not-parked fault for toolu_2", fault)
	}
}

func TestPreToolUseOfferCheckGateTimeoutDeniesWithoutParking(t *testing.T) {
	if preToolUseOfferCheckTimeout >= 600*time.Second {
		t.Fatal("offer checks must leave time to deliver a verdict before Claude's hook timeout")
	}
	f := newLandingFixture(t)
	checksDir := filepath.Join(f.repo, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checksDir, "fixture.json"), []byte("{}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	f.sh("git", "add", "tools/gate/checks")
	f.sh("git", "commit", "-qm", "configure checks")
	f.base = f.head()
	f.commit("candidate")
	gate := filepath.Join(f.root, "slow-gate")
	if err := os.WriteFile(gate, []byte("#!/bin/sh\nexec sleep 30\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_GATE_BIN", gate)
	old := offerCheckGateTimeout
	offerCheckGateTimeout = 2 * time.Second
	t.Cleanup(func() { offerCheckGateTimeout = old })

	decision, reason := f.pre("", "toolu_1", nil)
	if decision != "deny" || !strings.Contains(reason, "Offer checks timed out") {
		t.Fatalf("PreToolUse = (%q, %q), want structured timeout denial", decision, reason)
	}
	log, err := os.ReadFile(filepath.Join(f.durable, "offer-checks", "1", "tillr-gate.log"))
	if err != nil || !strings.Contains(string(log), "exceeded its") {
		t.Fatalf("expected the running gate to hit its deadline: log=%q, err=%v", log, err)
	}
	writeTranscript(t, f.transcript, toolUseRow("msg_1", "toolu_1"))
	result := f.serve(mcpCallMsg("toolu_1"))[0]["result"].(map[string]any)
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	if result["isError"] != true || text != reason {
		t.Fatalf("MCP result = %v, want the same timeout refusal as PreToolUse", result)
	}
	for _, name := range []string{"landing-offer.json", "landing-state.json", faultFile} {
		if _, err := os.Stat(filepath.Join(f.durable, name)); !os.IsNotExist(err) {
			t.Fatalf("timeout must not write %s: %v", name, err)
		}
	}
}

func TestAnEndingCallSentWithAnotherToolCallKeepsTheNotParkedAnswerAndNoFault(t *testing.T) {
	f := newLandingFixture(t)
	writeTranscript(t, f.transcript, toolUseRow("msg_1", "toolu_1", "toolu_2"))
	if err := writeOffer(filepath.Join(f.durable, "landing-seen.json"), map[string]any{
		"call_id": "toolu_1", "transcript": f.transcript, "session_id": "sess-1",
	}); err != nil {
		t.Fatal(err)
	}
	res := f.serve(mcpCallMsg("toolu_1"))[0]["result"].(map[string]any)
	if text := res["content"].([]any)[0].(map[string]any)["text"].(string); !strings.Contains(text, "by itself") {
		t.Fatalf("text = %q", text)
	}
	if _, err := os.Stat(filepath.Join(f.durable, "adapter-fault.json")); !os.IsNotExist(err) {
		t.Fatalf("a fault record was written: %v", err)
	}
}

// A hook that fails inside must not let the harness run the call: exit 1 is a non-blocking
// error, and the MCP handler would answer "not parked" to every repeat.
func TestAHookThatFailsOnALoneEndingCallBlocksItAndRecordsTheFault(t *testing.T) {
	f := newLandingFixture(t)
	t.Setenv("BOARD_DRAIN_RUN", "run-item-a1-n2-restart")
	writeTranscript(t, f.transcript, toolUseRow("msg_1", "toolu_1"))
	if err := os.WriteFile(filepath.Join(f.durable, "landing-state.json"), []byte("{broken"), 0644); err != nil {
		t.Fatal(err)
	}
	event := map[string]any{
		"tool_name": landTool, "tool_use_id": "toolu_1", "tool_input": map[string]any{},
		"cwd": f.repo, "transcript_path": f.transcript, "session_id": "sess-1",
	}
	code, stdout, _ := f.call("pre-tool-use", event)
	if code != 2 {
		t.Fatalf("exit = %d, want 2 (blocking); stdout %q", code, stdout)
	}
	fault := f.fault()
	for key, want := range map[string]string{"kind": "hook-error", "call_id": "toolu_1", "session_id": "sess-1", "run_id": "run-item-a1-n2-restart"} {
		if strField(fault, key) != want {
			t.Fatalf("fault %s = %q, want %q (%v)", key, strField(fault, key), want, fault)
		}
	}
}

func TestAHookThatFailsOnACallSentWithOthersBlocksItAndRecordsNoFault(t *testing.T) {
	f := newLandingFixture(t)
	writeTranscript(t, f.transcript, toolUseRow("msg_1", "toolu_1", "toolu_2"))
	if err := os.WriteFile(filepath.Join(f.durable, "landing-state.json"), []byte("{broken"), 0644); err != nil {
		t.Fatal(err)
	}
	event := map[string]any{
		"tool_name": landTool, "tool_use_id": "toolu_1", "tool_input": map[string]any{},
		"cwd": f.repo, "transcript_path": f.transcript, "session_id": "sess-1",
	}
	if code, _, _ := f.call("pre-tool-use", event); code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
	if _, err := os.Stat(filepath.Join(f.durable, "adapter-fault.json")); !os.IsNotExist(err) {
		t.Fatalf("a fault record was written: %v", err)
	}
}

// The drain stages a resumed turn with the earlier call still open and its answer in
// landing-answer.json. When the answer reached the session as a message, the transcript
// holds no tool_result for that call, and the worker's next ending call must still park.
func TestAResumedTurnStagedWithTheEarlierCallOpenParksTheNextEndingCall(t *testing.T) {
	f := newLandingFixture(t)
	f.laterRun()
	writeTranscript(t, f.transcript,
		toolUseRow("msg_1", "toolu_old"),
		`{"type":"user","message":{"content":"ANSWER: refused. Fix it and call land again."}}`,
		toolUseRow("msg_2", "toolu_new"),
	)
	f.commit("fix")
	state, _ := json.Marshal(map[string]any{
		"open":    []map[string]any{{"call_id": "toolu_old", "commit": "abc", "base": f.base}},
		"refused": []map[string]any{{"commit": "abc", "answer": "ANSWER: refused"}},
	})
	if err := os.WriteFile(filepath.Join(f.durable, "landing-state.json"), state, 0644); err != nil {
		t.Fatal(err)
	}
	ans, _ := json.Marshal(map[string]any{"call_id": "toolu_old", "text": "ANSWER: refused. Fix it and call land again."})
	if err := os.WriteFile(filepath.Join(f.durable, "landing-answer.json"), ans, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.durable, "landing-delivery"), []byte("message\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if decision, reason := f.pre(landTool, "toolu_new", nil); decision != "defer" {
		t.Fatalf("decision = %q (%s), want defer", decision, reason)
	}
	if got := strField(f.offer(), "call_id"); got != "toolu_new" {
		t.Fatalf("offer call_id = %q", got)
	}
}

func TestAHookThatFailsOnAnotherToolStillExitsNonBlocking(t *testing.T) {
	f := newLandingFixture(t)
	if err := os.WriteFile(filepath.Join(f.durable, "landing-answer.json"), []byte("{broken"), 0644); err != nil {
		t.Fatal(err)
	}
	event := map[string]any{"tool_name": "Bash", "tool_use_id": "toolu_9", "tool_input": map[string]any{}, "cwd": f.repo, "transcript_path": f.transcript}
	if code, _, _ := f.call("pre-tool-use", event); code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
}

func TestBuildEndingOfferLeftUndone(t *testing.T) {
	f := newLandingFixture(t)
	f.commit("2")
	req := EndingOfferRequest{
		Tool:       "land",
		CallID:     "toolu_lu_bad",
		CWD:        f.repo,
		Transcript: f.transcript,
		DurableDir: f.durable,
		BaseSHA:    f.base,
		BriefPath:  writeFiledRequestBrief(t, "Mark slice built."),
		Input: map[string]any{
			"left_undone": []any{
				map[string]any{"quote": "Mark slice built.", "reason": "bogus", "evidence": "ev"},
			},
		},
	}
	_, err := BuildEndingOffer(req)
	var refusal *RefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("invalid left_undone reason: err = %v, want a retryable *RefusalError", err)
	}
	for _, want := range []string{"other-seat", "tree-does-not-establish", "tree-contradicts", "ruling-forbids"} {
		if !strings.Contains(refusal.Error(), want) {
			t.Errorf("refusal %q does not name valid reason %q", refusal.Error(), want)
		}
	}
	if _, statErr := os.Stat(filepath.Join(f.durable, "landing-offer.json")); !os.IsNotExist(statErr) {
		t.Errorf("refused left_undone wrote landing-offer.json (stat err %v)", statErr)
	}
	req.CallID = "toolu_lu_ok"
	req.Input = map[string]any{
		"left_undone": []any{
			map[string]any{"quote": "Mark slice built.", "reason": "other-seat", "evidence": "only design marks slices built"},
			map[string]any{"criterion_id": "c5", "reason": "tree-does-not-establish", "evidence": "missing table"},
		},
	}
	offer, err := BuildEndingOffer(req)
	if err != nil {
		t.Fatalf("BuildEndingOffer(left_undone): %v", err)
	}
	lu, ok := offer["left_undone"].([]map[string]any)
	if !ok || len(lu) != 2 {
		t.Fatalf("offer[left_undone] = %#v, want 2 entries", offer["left_undone"])
	}
}

func TestBuildEndingOfferResolvesRebasedBase(t *testing.T) {
	f := newLandingFixture(t)
	effectiveBase := f.commit("effective-base")

	raw, err := json.Marshal(map[string]any{
		"staged_base_sha":    f.base,
		"previous_base_sha":  f.base,
		"effective_base_sha": effectiveBase,
		"rebased_from_head":  f.base,
		"rebased_to_head":    effectiveBase,
		"trunk_green_seq":    2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.durable, "rebased-base.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	req := EndingOfferRequest{
		Tool:          "land",
		CallID:        "toolu_rb_empty",
		CWD:           f.repo,
		Transcript:    f.transcript,
		DurableDir:    f.durable,
		BaseSHA:       f.base,
		AllowNoChange: true,
	}
	if _, err := BuildEndingOffer(req); err == nil || !strings.Contains(err.Error(), "current base") {
		t.Fatalf("expected HEAD==effective_base_sha refusal, got %v", err)
	}

	// Commit on top of effectiveBase: offer.base must equal effectiveBase.
	head := f.commit("worker-commit")
	req.CallID = "toolu_rb_ok"
	offer, err := BuildEndingOffer(req)
	if err != nil {
		t.Fatalf("BuildEndingOffer(land): %v", err)
	}
	if offer["tool"] != "land" || offer["base"] != effectiveBase || offer["commit"] != head {
		t.Fatalf("unexpected offer: tool=%v base=%v (want %s), commit=%v (want %s)", offer["tool"], offer["base"], effectiveBase, offer["commit"], head)
	}
}

func TestClaudeTrunkGreenPostToolUseRebaseTrunkAndObstacleGuard(t *testing.T) {
	laneDir := t.TempDir()
	worktree := filepath.Join(laneDir, "worktree")
	durable := filepath.Join(laneDir, "scratch", "run-1")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(durable, 0o755); err != nil {
		t.Fatal(err)
	}

	baseSha := "1111111111111111111111111111111111111111"
	target1 := "2222222222222222222222222222222222222222"

	// 1. prepare includes PostToolUse hook.
	paths, err := prepare(durable, baseSha, "", "", false)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	settingsRaw, err := os.ReadFile(paths["claude-settings.json"])
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err := json.Unmarshal(settingsRaw, &settings); err != nil {
		t.Fatal(err)
	}
	hooks, _ := settings["hooks"].(map[string]any)
	if _, ok := hooks["PostToolUse"]; !ok {
		t.Fatalf("expected PostToolUse hook in claude-settings.json: %s", settingsRaw)
	}

	// 2. PostToolUse silent when absent or base-proved.
	runPost := func() string {
		t.Helper()
		var out, errBuf bytes.Buffer
		ev, _ := json.Marshal(map[string]any{"cwd": worktree})
		code := RunLanding([]string{"post-tool-use", "--durable", durable, "--base", baseSha}, bytes.NewReader(ev), &out, &errBuf)
		if code != 0 {
			t.Fatalf("post-tool-use exited %d: %s", code, errBuf.String())
		}
		return out.String()
	}
	if got := runPost(); got != "" {
		t.Fatalf("absent trunk-green.json: got %q, want empty", got)
	}
	writeTG := func(st run.TrunkGreenStatus) {
		raw, _ := json.Marshal(st)
		if err := os.WriteFile(filepath.Join(laneDir, "trunk-green.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeTG(run.TrunkGreenStatus{Seq: 1, State: "base-proved", StagedBaseSHA: baseSha, TargetSHA: target1})
	if got := runPost(); got != "" {
		t.Fatalf("base-proved: got %q, want empty", got)
	}

	// 3. PostToolUse delivers one additionalContext for check-repaired-on-tip, then silent.
	writeTG(run.TrunkGreenStatus{
		Seq:            2,
		State:          "check-repaired-on-tip",
		StagedBaseSHA:  baseSha,
		TargetSHA:      target1,
		RepairedChecks: []string{"go-test-a"},
	})
	got := runPost()
	if !strings.Contains(got, `"hookEventName":"PostToolUse"`) || !strings.Contains(got, "mcp__tillr__rebase_trunk") {
		t.Fatalf("expected PostToolUse additionalContext, got %q", got)
	}
	if repeat := runPost(); repeat != "" {
		t.Fatalf("repeat PostToolUse must be silent, got %q", repeat)
	}

	// 3b. PostToolUse delivers one additionalContext for trunk-overlap.json, then silent.
	toRaw, _ := json.Marshal(run.TrunkOverlapStatus{
		Seq:              1,
		TargetSHA:        target1,
		OverlappingPaths: []string{"pkg/shared.go"},
		UpdatedAt:        "2026-12-08T00:00:00Z",
	})
	if err := os.WriteFile(filepath.Join(laneDir, "trunk-overlap.json"), toRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	gotOverlap := runPost()
	if !strings.Contains(gotOverlap, `"hookEventName":"PostToolUse"`) || !strings.Contains(gotOverlap, "pkg/shared.go") || !strings.Contains(gotOverlap, "mcp__tillr__rebase_trunk") {
		t.Fatalf("expected PostToolUse trunk-overlap additionalContext, got %q", gotOverlap)
	}
	if repeatOverlap := runPost(); repeatOverlap != "" {
		t.Fatalf("repeat PostToolUse trunk-overlap must be silent, got %q", repeatOverlap)
	}

	// 4. PreToolUse on mcp__tillr__obstacle(kind: "trunk") denies immediately when cleared.
	// Initialize a tiny git repo in worktree so BuildEndingOffer's headOf succeeds.
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = worktree
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(worktree, "f"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "f")
	git("-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-qm", "base")

	decision, reason, err := preToolUse(map[string]any{
		"tool_name":   obstacleTool,
		"tool_use_id": "obs-cleared",
		"cwd":         worktree,
		"tool_input":  map[string]any{"kind": "trunk", "checks": "go-test-a", "base": baseSha},
	}, durable, baseSha, false)
	if err != nil {
		t.Fatalf("preToolUse cleared trunk: %v", err)
	}
	if decision != "deny" || !strings.Contains(reason, "mcp__tillr__rebase_trunk") {
		t.Fatalf("got (%q, %q), want deny with mcp__tillr__rebase_trunk", decision, reason)
	}
	if _, err := os.Stat(filepath.Join(durable, "landing-offer.json")); !os.IsNotExist(err) {
		t.Fatal("denied trunk obstacle must not write landing-offer.json")
	}

	// Unrelated check still defers.
	decision, reason, err = preToolUse(map[string]any{
		"tool_name":   obstacleTool,
		"tool_use_id": "obs-unrelated",
		"cwd":         worktree,
		"tool_input":  map[string]any{"kind": "trunk", "checks": "go-test-other", "base": baseSha},
	}, durable, baseSha, false)
	if err != nil || decision != "defer" {
		t.Fatalf("unrelated trunk obstacle: got (%q, %q, %v), want defer", decision, reason, err)
	}

	// 5. MCP tool list includes rebase_trunk, and tools/call invokes tillr-run lane-rebase.
	tools := mcpTools(false, true)
	foundRebase := false
	for _, item := range tools {
		if item["name"] == "rebase_trunk" {
			foundRebase = true
		}
	}
	if !foundRebase {
		t.Fatal("mcpTools must include rebase_trunk")
	}
	stubBin := filepath.Join(t.TempDir(), "tillr-run-stub")
	argsLog := filepath.Join(t.TempDir(), "args.txt")
	stubScript := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + shQuote(argsLog) + "\nprintf '{\"status\":\"rebased\",\"message\":\"rebased ok\"}\\n'\n"
	if err := os.WriteFile(stubBin, []byte(stubScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_RUN_BIN", stubBin)
	t.Setenv("TILLR_GOAL_BASE", baseSha)
	t.Chdir(worktree)

	reqLine, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "rebase_trunk",
			"arguments": map[string]any{"reconcile": true},
		},
	})
	var mcpOut bytes.Buffer
	serveMCP(durable, false, bytes.NewReader(append(reqLine, '\n')), &mcpOut)
	if !strings.Contains(mcpOut.String(), "rebased ok") {
		t.Fatalf("unexpected serveMCP output: %s", mcpOut.String())
	}
	logged, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logged), "lane-rebase") || !strings.Contains(string(logged), "--reconcile") {
		t.Fatalf("expected lane-rebase --reconcile in stub args, got %q", string(logged))
	}
}

func TestLandOffersAnEmptyCommitMadeAfterStagingWhenTheNodeBasePinnedAtIt(t *testing.T) {
	f := newLandingFixture(t)
	staged := f.commit("staged-work")
	f.sh("git", "commit", "-q", "--allow-empty", "-m", "empty post-stage commit")
	postStage := f.head()

	raw, err := json.Marshal(map[string]any{
		"staged_base_sha":         staged,
		"previous_base_sha":       staged,
		"effective_base_sha":      staged,
		"effective_node_base_sha": postStage,
		"rebased_from_head":       staged,
		"rebased_to_head":         "",
		"trunk_green_seq":         1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.durable, "rebased-base.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	// The supplied staged base was pinned at the post-stage commit: the refusal must not
	// report "HEAD is still the staged base" and the offer must name the post-stage commit.
	req := EndingOfferRequest{
		Tool:          "land",
		CallID:        "toolu_postage_empty",
		CWD:           f.repo,
		Transcript:    f.transcript,
		DurableDir:    f.durable,
		BaseSHA:       postStage,
		AllowNoChange: true,
	}
	offer, err := BuildEndingOffer(req)
	if err != nil {
		t.Fatalf("BuildEndingOffer(land) after an empty post-stage commit: %v", err)
	}
	if offer["base"] != staged || offer["commit"] != postStage {
		t.Fatalf("offer base=%v commit=%v, want base %s commit %s", offer["base"], offer["commit"], staged, postStage)
	}
}

func TestLandOffersAnEmptyCommitWhenANoOpRebaseRecordedIt(t *testing.T) {
	f := newLandingFixture(t)
	staged := f.commit("staged-work")
	f.sh("git", "commit", "-q", "--allow-empty", "-m", "empty post-stage commit")
	postStage := f.head()

	// A no-op rebase records the existing post-stage HEAD as both its source and its target.
	raw, err := json.Marshal(map[string]any{
		"staged_base_sha":         staged,
		"previous_base_sha":       staged,
		"effective_base_sha":      postStage,
		"effective_node_base_sha": postStage,
		"rebased_from_head":       postStage,
		"rebased_to_head":         postStage,
		"trunk_green_seq":         1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.durable, "rebased-base.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	req := EndingOfferRequest{
		Tool:          "land",
		CallID:        "toolu_postage_noop",
		CWD:           f.repo,
		Transcript:    f.transcript,
		DurableDir:    f.durable,
		BaseSHA:       postStage,
		AllowNoChange: true,
	}
	offer, err := BuildEndingOffer(req)
	if err != nil {
		t.Fatalf("BuildEndingOffer(land) after a no-op rebase of a post-stage commit: %v", err)
	}
	if offer["base"] != staged || offer["commit"] != postStage {
		t.Fatalf("offer base=%v commit=%v, want base %s commit %s", offer["base"], offer["commit"], staged, postStage)
	}
}

func TestLandStillRefusesAnUnchangedStagedHeadAfterANoOpRebaseRecord(t *testing.T) {
	f := newLandingFixture(t)
	staged := f.head()

	raw, err := json.Marshal(map[string]any{
		"staged_base_sha":         staged,
		"previous_base_sha":       staged,
		"effective_base_sha":      staged,
		"effective_node_base_sha": staged,
		"rebased_from_head":       staged,
		"rebased_to_head":         staged,
		"trunk_green_seq":         1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.durable, "rebased-base.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	req := EndingOfferRequest{
		Tool:          "land",
		CallID:        "toolu_noop_unchanged",
		CWD:           f.repo,
		Transcript:    f.transcript,
		DurableDir:    f.durable,
		BaseSHA:       staged,
		AllowNoChange: true,
	}
	if _, err := BuildEndingOffer(req); err == nil || !strings.Contains(err.Error(), "HEAD is still the staged base") {
		t.Fatalf("BuildEndingOffer(land) on an unchanged staged HEAD: err=%v, want the staged-base refusal", err)
	}
}

func TestLandOffersARefusedCommitWhenTheNodeBaseWasRestagedAtIt(t *testing.T) {
	f := newLandingFixture(t)
	t.Setenv("TILLR_LANE_ROOT", "")
	t.Setenv("TILLR_LANE_ID", "")
	head := f.commit("2")
	origBase := f.base
	f.base = head

	// Without item_base_sha behind HEAD, HEAD == staged base is still rejected.
	if d, reason := f.pre("", "first", nil); d != "deny" || !strings.Contains(reason, "HEAD is still the staged base") {
		t.Fatalf("missing item_base_sha: got (%q, %q)", d, reason)
	}

	// With item_base_sha behind HEAD (e.g. after a between-node rebase or restage),
	// land falls back to item_base_sha and offers HEAD even without a refusal record.
	if err := os.WriteFile(filepath.Join(f.root, "item_base_sha"), []byte(origBase+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if d, reason := f.pre("", "next", nil); d != "defer" || reason != "" {
		t.Fatalf("item_base_sha fallback: got (%q, %q), want defer", d, reason)
	}

	// A non-report-only refusal on HEAD is still enforced.
	_ = os.Remove(filepath.Join(f.durable, "landing-offer.json"))
	statePath := filepath.Join(f.durable, "landing-state.json")
	refusal := map[string]any{"commit": head, "answer": "Criterion c1: failed"}
	raw, _ := json.Marshal(map[string]any{"refused": []any{refusal}})
	if err := os.WriteFile(statePath, raw, 0644); err != nil {
		t.Fatal(err)
	}
	if d, reason := f.pre("", "blocked", nil); d != "deny" || !strings.Contains(reason, "already refused") {
		t.Fatalf("refused commit: got (%q, %q), want already refused", d, reason)
	}
}

func TestOfferCheckRefusalReturnsInSessionWithoutParking(t *testing.T) {
	f := newLandingFixture(t)
	checksDir := filepath.Join(f.repo, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	lintDecl := map[string]any{
		"id":        "lint",
		"label":     "lint",
		"scope":     "tree",
		"tier":      "fast",
		"budget_ms": 5000,
		"command":   []string{"sh", "-c", "test ! -f bad.txt || { echo 'forbidden bad.txt'; exit 1; }"},
	}
	rawDecl, _ := json.Marshal(lintDecl)
	if err := os.WriteFile(filepath.Join(checksDir, "lint.json"), rawDecl, 0o644); err != nil {
		t.Fatal(err)
	}
	f.sh("git", "add", "tools/gate/checks/lint.json")
	f.sh("git", "commit", "-qm", "add lint check")
	var err error
	f.base, err = HeadOf(f.repo)
	if err != nil {
		t.Fatal(err)
	}

	// Commit C1 with bad.txt: PreToolUse must deny in-session without writing landing-offer.json.
	if err := os.WriteFile(filepath.Join(f.repo, "bad.txt"), []byte("bad\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.sh("git", "add", "bad.txt")
	f.sh("git", "commit", "-qm", "c1 bad")
	c1, err := HeadOf(f.repo)
	if err != nil {
		t.Fatal(err)
	}

	d, reason := f.pre("", "call-1", nil)
	if d != "deny" || !strings.Contains(reason, "lint") || !strings.Contains(reason, "forbidden bad.txt") || !strings.Contains(reason, "obstacle") {
		t.Fatalf("C1 PreToolUse = (%q, %q), want deny naming lint, forbidden bad.txt, and obstacle", d, reason)
	}
	if _, err := os.Stat(filepath.Join(f.durable, "landing-offer.json")); !os.IsNotExist(err) {
		t.Fatalf("landing-offer.json must not exist after offer-check refusal")
	}
	logPath := filepath.Join(f.durable, "offer-checks", "1", "lint.log")
	if _, err := os.Stat(logPath); err != nil {
		t.Fatalf("expected per-check log %s: %v", logPath, err)
	}
	jsonlPath := filepath.Join(f.durable, "offer-checks.jsonl")
	rawJSONL, err := os.ReadFile(jsonlPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawJSONL)), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], `"result":"fail"`) || !strings.Contains(lines[0], `"lint"`) {
		t.Fatalf("unexpected offer-checks.jsonl: %s", rawJSONL)
	}

	// Same-SHA offer_refused short-circuit: no second offer-checks.jsonl entry.
	d2, reason2 := f.pre("", "call-1b", nil)
	if d2 != "deny" || !strings.Contains(reason2, "already failed offer checks") {
		t.Fatalf("same-SHA short-circuit = (%q, %q)", d2, reason2)
	}
	rawJSONL2, _ := os.ReadFile(jsonlPath)
	if len(strings.Split(strings.TrimSpace(string(rawJSONL2)), "\n")) != 1 {
		t.Fatalf("same-SHA short-circuit must not re-run offer checks; got %s", rawJSONL2)
	}

	// Stop hook on RESULT: done with C1 also refuses in-session.
	transcript := filepath.Join(f.durable, "transcript.jsonl")
	msg, _ := json.Marshal(map[string]any{
		"type":    "assistant",
		"message": map[string]any{"content": []any{map[string]any{"type": "text", "text": "RESULT: done"}}},
	})
	if err := os.WriteFile(transcript, append(msg, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	stopReason, err := stopHook(map[string]any{"cwd": f.repo, "transcript_path": transcript}, f.durable, f.base, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stopReason, "already failed offer checks") {
		t.Fatalf("stopHook on C1 = %q, want offer-check refusal", stopReason)
	}

	// Unknown outcome from crashed runner on C2 passes through without convicting commit.
	if err := os.Remove(filepath.Join(f.repo, "bad.txt")); err != nil {
		t.Fatal(err)
	}
	f.sh("git", "add", "-A")
	f.sh("git", "commit", "-qm", "c2 fix")

	stubGate := filepath.Join(t.TempDir(), "tillr-gate")
	if err := os.WriteFile(stubGate, []byte("#!/bin/sh\necho 'runner crashed' >&2\nexit 4\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_GATE_BIN", stubGate)

	d3, reason3 := f.pre("", "call-2", nil)
	if d3 != "defer" || reason3 != "" {
		t.Fatalf("unknown pass-through = (%q, %q), want (defer, '')", d3, reason3)
	}
	if _, err := os.Stat(filepath.Join(f.durable, "landing-offer.json")); err != nil {
		t.Fatalf("expected landing-offer.json on unknown pass-through: %v", err)
	}
	rawJSONL3, _ := os.ReadFile(jsonlPath)
	if !strings.Contains(string(rawJSONL3), `"result":"unknown"`) || !strings.Contains(string(rawJSONL3), c1) {
		t.Fatalf("expected unknown entry in offer-checks.jsonl, got %s", rawJSONL3)
	}
}

func TestOfferCheckLowSpaceFailureIsNotCachedAsRefusal(t *testing.T) {
	dir := t.TempDir()
	enospc := filepath.Join(dir, "enospc.log")
	if err := os.WriteFile(enospc, []byte("write /tmp/x: no space left on device\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lowSpace := filepath.Join(dir, "lowspace.log")
	if err := os.WriteFile(lowSpace, []byte("free disk space (1.1 GiB) is below 2.0 GiB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	timeoutPanic := filepath.Join(dir, "timeout.log")
	if err := os.WriteFile(timeoutPanic, []byte("panic: test timed out after 10m0s\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	realFailure := filepath.Join(dir, "real.log")
	if err := os.WriteFile(realFailure, []byte("FAIL TestFoo: assertion mismatch\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if !offerFailureIsTransient([]offerCheckFailureDetail{{ID: "a", LogPath: enospc}}) {
		t.Fatal("ENOSPC log must be treated as transient disk pressure")
	}
	if !offerFailureIsTransient([]offerCheckFailureDetail{{ID: "b", LogPath: lowSpace}}) {
		t.Fatal("low-space log must be treated as transient disk pressure")
	}
	if offerFailureIsTransient([]offerCheckFailureDetail{{ID: "c", LogPath: realFailure}}) {
		t.Fatal("ordinary check failure must remain cacheable as an offer refusal")
	}
	if !offerFailureIsTransient([]offerCheckFailureDetail{{ID: "d", LogPath: realFailure}, {ID: "e", LogPath: enospc}}) {
		t.Fatal("a mixed failure carrying an ENOSPC check must not be cached")
	}
	if !offerFailureIsTransient([]offerCheckFailureDetail{{ID: "f", LogPath: realFailure}, {ID: "g", Cause: "timed out after 900 ms (timeout_ms=500)"}}) {
		t.Fatal("a mixed failure carrying a timed-out check must not be cached")
	}
	if !offerFailureIsTransient([]offerCheckFailureDetail{{ID: "h", LogPath: realFailure}, {ID: "i", LogPath: realFailure, OverBudgetMS: 1200}}) {
		t.Fatal("a mixed failure carrying a budget overrun must not be cached")
	}
	if !offerFailureIsTransient([]offerCheckFailureDetail{{ID: "j", LogPath: timeoutPanic}}) {
		t.Fatal("a check whose output reports a test timeout must not be cached")
	}
	if !offerFailuresAllTransient([]offerCheckFailureDetail{{ID: "timeout", LogPath: timeoutPanic}, {ID: "space", LogPath: enospc}}) {
		t.Fatal("a verdict containing only transient failures must pass through")
	}
	if offerFailuresAllTransient([]offerCheckFailureDetail{{ID: "timeout", LogPath: timeoutPanic}, {ID: "real", LogPath: realFailure}}) {
		t.Fatal("a mixed transient/deterministic verdict must still refuse the deterministic failure")
	}
	if !offerSavedRefusalIsTransient("Log: x\nwrite /tmp/x: no space left on device") {
		t.Fatal("a cached refusal with ENOSPC output must not be replayed")
	}
	if offerSavedRefusalIsTransient("Log: x\nFAIL TestFoo: assertion mismatch") {
		t.Fatal("a cached refusal of a real failure must still be replayed")
	}
}

// offerGateStub stands in for tillr-gate on one `checks --offer` run: it appends one line to runs,
// writes the failing check's log and prints a gate.verdict envelope whose single check failed with
// the given cause and over_budget_ms. Each run rewrites its log, since RunOfferChecks moves it.
func offerGateStub(t *testing.T, logBody, cause string, overBudgetMS int64, runs string) string {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "check.log")
	envelope := `{"record_version":1,"kind":"gate.verdict","id":"v1","producer":{"system":"tillr","utility":"tillr-gate","version":"test"},` +
		`"created_at":"2026-12-17T00:00:00Z","payload":{"tree_sha":"abc","result":"fail","checks":[{"check_id":"lint","result":"fail",` +
		`"duration_ms":5,"cause":` + strconv.Quote(cause) + `,"over_budget_ms":` + strconv.FormatInt(overBudgetMS, 10) +
		`,"log_ref":` + strconv.Quote(logPath) + `}]}}`
	script := "#!/bin/sh\n" +
		"echo run >> " + shQuote(runs) + "\n" +
		"printf '%s\\n' " + shQuote(logBody) + " > " + shQuote(logPath) + "\n" +
		"printf '%s\\n' " + shQuote(envelope) + "\n"
	stub := filepath.Join(t.TempDir(), "tillr-gate")
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return stub
}

// A wholly transient offer-check failure (ENOSPC, a timeout, a budget overrun) is not convicting
// evidence: the offer passes through to the drain, where the ordinary gate and base replay can
// classify a trunk fault. A deterministic failure remains in-session and is cached.
func TestOfferCheckTransientFailurePassesThroughToDrain(t *testing.T) {
	for _, tc := range []struct {
		name, logBody, cause string
		overBudgetMS         int64
		cached               bool
	}{
		{name: "enospc", logBody: "write /tmp/x: no space left on device"},
		{name: "timeout", logBody: "hung", cause: "timed out after 900 ms (timeout_ms=500)"},
		{name: "budget overrun", logBody: "FAIL TestSlow: assertion mismatch", overBudgetMS: 1200},
		{name: "timeout in log output", logBody: "panic: test timed out after 10m0s"},
		{name: "real failure", logBody: "FAIL TestFoo: assertion mismatch", cached: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLandingFixture(t)
			checksDir := filepath.Join(f.repo, "tools", "gate", "checks")
			if err := os.MkdirAll(checksDir, 0o755); err != nil {
				t.Fatal(err)
			}
			rawDecl, _ := json.Marshal(map[string]any{
				"id": "lint", "label": "lint", "scope": "tree", "tier": "fast", "budget_ms": 5000,
				"command": []string{"sh", "-c", "true"},
			})
			if err := os.WriteFile(filepath.Join(checksDir, "lint.json"), rawDecl, 0o644); err != nil {
				t.Fatal(err)
			}
			f.sh("git", "add", "tools/gate/checks/lint.json")
			f.sh("git", "commit", "-qm", "add lint check")
			var err error
			f.base, err = HeadOf(f.repo)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.repo, "bad.txt"), []byte("bad\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			f.sh("git", "add", "bad.txt")
			f.sh("git", "commit", "-qm", "c1")

			runs := filepath.Join(t.TempDir(), "runs")
			t.Setenv("TILLR_GATE_BIN", offerGateStub(t, tc.logBody, tc.cause, tc.overBudgetMS, runs))

			d, reason := f.pre("", "call-1", nil)
			if tc.cached {
				if d != "deny" {
					t.Fatalf("deterministic first offer decision = %q, want deny", d)
				}
				d2, reason2 := f.pre("", "call-1b", nil)
				rawRuns, _ := os.ReadFile(runs)
				gateRuns := strings.Count(string(rawRuns), "run\n")
				if d2 != "deny" || !strings.Contains(reason2, "already failed offer checks") || gateRuns != 1 {
					t.Fatalf("real failure retry = (%q, %q) with %d gate runs; want cached refusal and 1 run", d2, reason2, gateRuns)
				}
				return
			}
			if d != "defer" {
				t.Fatalf("%s offer decision = %q (%q), want defer for drain classification", tc.name, d, reason)
			}
			rawRuns, _ := os.ReadFile(runs)
			if gateRuns := strings.Count(string(rawRuns), "run\n"); gateRuns != 1 {
				t.Fatalf("%s gate runs = %d, want one offer check before pass-through", tc.name, gateRuns)
			}
		})
	}
}

func TestOfferCheckEnvDropsTheLaneShimLayer(t *testing.T) {
	shim := t.TempDir()
	t.Setenv("TILLR_SHIM_BIN", shim)
	t.Setenv("BASH_ENV", "/x/lane-bash-env.sh")
	t.Setenv("TILLR_SEAT_BASH_ENV", "/x/seat.sh")
	t.Setenv("PATH", shim+string(os.PathListSeparator)+"/usr/bin")
	var gotPath string
	for _, entry := range offerCheckEnv() {
		if strings.HasPrefix(entry, "BASH_ENV=") || strings.HasPrefix(entry, "TILLR_SEAT_BASH_ENV=") {
			t.Fatalf("offer-check env still carries %s", entry)
		}
		if strings.HasPrefix(entry, "PATH=") {
			gotPath = entry
		}
	}
	if gotPath != "PATH=/usr/bin" {
		t.Fatalf("offer-check PATH = %q, want PATH=/usr/bin", gotPath)
	}
}

func TestR13TranscriptErrorsAndServeMCP(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.jsonl")
	if _, err := readTranscriptRows(missing, 0); err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("readTranscriptRows(missing) = %v, want error naming %s", err, missing)
	}
	if _, err := answered(missing, "toolu_1"); err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("answered(missing) = %v, want error naming %s", err, missing)
	}

	bad := filepath.Join(t.TempDir(), "bad.jsonl")
	if err := os.WriteFile(bad, []byte(`{"type":"user"}`+"\nnot-json\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readTranscriptRows(bad, 0); err == nil || !strings.Contains(err.Error(), bad) {
		t.Fatalf("readTranscriptRows(bad) = %v, want error naming %s", err, bad)
	}
	if _, err := answered(bad, "toolu_1"); err == nil || !strings.Contains(err.Error(), bad) {
		t.Fatalf("answered(bad) = %v, want error naming %s", err, bad)
	}

	var out strings.Builder
	notifAndPing := strings.NewReader("{\"jsonrpc\":\"2.0\",\"method\":\"notifications/initialized\"}\n{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"ping\"}\n")
	if err := serveMCP(t.TempDir(), false, notifAndPing, &out); err != nil {
		t.Fatalf("serveMCP with notification: %v", err)
	}
	if !strings.Contains(out.String(), `"id":1`) {
		t.Fatalf("serveMCP output = %q, want ping reply", out.String())
	}

	out.Reset()
	if err := serveMCP(t.TempDir(), false, strings.NewReader("not-json\n"), &out); err == nil {
		t.Fatal("serveMCP succeeded on non-JSON line")
	}
}

// writeFiledRequestBrief writes a brief whose saved request words are words, as the drain stages
// a filed request; the returned path is the brief for EndingOfferRequest.BriefPath.
func writeFiledRequestBrief(t *testing.T, words string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "brief.md")
	text := "# Item — Title\n\n## Task\n\nDo the work.\n\n## Saved request words (verbatim; " +
		strconv.Itoa(len(words)) + " bytes)\n" + words
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLeftUndoneRefusedOnNonRequestBrief(t *testing.T) {
	f := newLandingFixture(t)
	f.commit("2")
	brief := filepath.Join(t.TempDir(), "brief.md")
	if err := os.WriteFile(brief, []byte("# Item — Sync plan\n\n## Task\n\nUpdate the plan.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	req := EndingOfferRequest{
		Tool:       "land",
		CallID:     "toolu_lu_sync",
		CWD:        f.repo,
		Transcript: f.transcript,
		DurableDir: f.durable,
		BaseSHA:    f.base,
		BriefPath:  brief,
		Input: map[string]any{
			"left_undone": []any{
				map[string]any{"criterion_id": "c2", "reason": "tree-contradicts", "evidence": "tree disagrees"},
			},
		},
	}
	_, err := BuildEndingOffer(req)
	var refusal *RefusalError
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Error(), "only supported on filed requests") {
		t.Fatalf("BuildEndingOffer(left_undone on sync-plan brief) = %v, want an in-session refusal naming filed requests", err)
	}
	if _, err := os.Stat(filepath.Join(f.durable, "landing-offer.json")); err == nil {
		t.Fatal("a refused land call must not write an offer")
	}
}

func TestLeftUndoneQuoteMustMatchSavedRequestWords(t *testing.T) {
	f := newLandingFixture(t)
	f.commit("2")
	brief := writeFiledRequestBrief(t, "Mark slice built. Keep the table.")
	req := EndingOfferRequest{
		Tool:       "land",
		CallID:     "toolu_lu_paraphrase",
		CWD:        f.repo,
		Transcript: f.transcript,
		DurableDir: f.durable,
		BaseSHA:    f.base,
		BriefPath:  brief,
		Input: map[string]any{
			"left_undone": []any{
				map[string]any{"quote": "sanitizeTicket and the aggregation methods", "reason": "other-seat", "evidence": "sibling part owns it"},
			},
		},
	}
	_, err := BuildEndingOffer(req)
	var refusal *RefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("BuildEndingOffer(paraphrased quote) = %v, want an in-session refusal", err)
	}
	for _, want := range []string{"sanitizeTicket and the aggregation methods", "Saved request words:", "Mark slice built. Keep the table."} {
		if !strings.Contains(refusal.Error(), want) {
			t.Fatalf("refusal %q does not contain %q", refusal.Error(), want)
		}
	}

	req.CallID = "toolu_lu_exact"
	req.Input = map[string]any{
		"left_undone": []any{
			map[string]any{"quote": "Mark slice built.", "reason": "other-seat", "evidence": "design owns slices"},
			map[string]any{"criterion_id": "c5", "reason": "tree-does-not-establish", "evidence": "missing table"},
		},
	}
	if _, err := BuildEndingOffer(req); err != nil {
		t.Fatalf("BuildEndingOffer(exact quote, criterion_id): %v", err)
	}
}

func TestMCPToolsOmitsLeftUndoneOffNonRequestItems(t *testing.T) {
	landProperties := func(tools []map[string]any) map[string]any {
		t.Helper()
		for _, item := range tools {
			if item["name"] == "land" {
				return item["inputSchema"].(map[string]any)["properties"].(map[string]any)
			}
		}
		t.Fatal("mcpTools has no land tool")
		return nil
	}
	if _, ok := landProperties(mcpTools(true, false))["left_undone"]; ok {
		t.Fatal("land schema on a non-request item must omit left_undone")
	}
	if _, ok := landProperties(mcpTools(true, true))["left_undone"]; !ok {
		t.Fatal("land schema on a filed request must keep left_undone")
	}
}

// offerLintFixture commits a lint tree check and one bad commit on top of it, so RunOfferChecks has a
// failing verdict to judge, and returns the fixture with the bad commit's SHA.
func offerLintFixture(t *testing.T) (*landingFixture, string) {
	t.Helper()
	f := newLandingFixture(t)
	checksDir := filepath.Join(f.repo, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rawDecl, _ := json.Marshal(map[string]any{
		"id": "lint", "label": "lint", "scope": "tree", "tier": "fast", "budget_ms": 5000,
		"command": []string{"sh", "-c", "true"},
	})
	if err := os.WriteFile(filepath.Join(checksDir, "lint.json"), rawDecl, 0o644); err != nil {
		t.Fatal(err)
	}
	f.sh("git", "add", "tools/gate/checks/lint.json")
	f.sh("git", "commit", "-qm", "add lint check")
	var err error
	f.base, err = HeadOf(f.repo)
	if err != nil {
		t.Fatal(err)
	}
	head := f.commit("bad")
	return f, head
}

// A refusal cached before transient failures were excluded, or from an ENOSPC, timeout, or budget
// overrun run, is not replayed for the same tree: the retry runs the offer checks again. A real
// failure cached for the same tree is still replayed without a gate run.
func TestOfferCheckStaleTransientRefusalIsRunAgainNotReplayed(t *testing.T) {
	for _, tc := range []struct {
		name, answer string
		replayed     bool
	}{
		{name: "enospc", answer: "Offer checks failed before landing:\n### lint\nLog: x\nwrite /tmp/x: no space left on device"},
		{name: "timeout cause", answer: "Offer checks failed before landing:\n### lint\nCause: timed out after 900 ms (timeout_ms=500)"},
		{name: "budget overrun", answer: "Offer checks failed before landing:\n### lint\nOver budget by 1200 ms (over its budget_ms)"},
		{name: "timeout in log", answer: "Offer checks failed before landing:\n### lint\npanic: test timed out after 10m0s"},
		{name: "real failure", answer: "Offer checks failed before landing:\n### lint\nFAIL TestFoo: assertion mismatch", replayed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, head := offerLintFixture(t)
			state, _ := json.Marshal(map[string]any{
				"offer_refused": []map[string]any{{"commit": head, "call_id": "call-0", "answer": tc.answer}},
			})
			if err := os.WriteFile(filepath.Join(f.durable, "landing-state.json"), state, 0644); err != nil {
				t.Fatal(err)
			}
			runs := filepath.Join(t.TempDir(), "runs")
			t.Setenv("TILLR_GATE_BIN", offerGateStub(t, "FAIL TestFoo: assertion mismatch", "", 0, runs))

			decision, reason := f.pre("", "call-1", nil)
			if decision != "deny" {
				t.Fatalf("retry decision = %q, want deny", decision)
			}
			rawRuns, _ := os.ReadFile(runs)
			gateRuns := strings.Count(string(rawRuns), "run\n")
			if tc.replayed {
				if !strings.Contains(reason, "already failed offer checks") || gateRuns != 0 {
					t.Fatalf("real failure retry = %q with %d gate runs; want replayed refusal and no run", reason, gateRuns)
				}
				return
			}
			if strings.Contains(reason, "already failed offer checks") || gateRuns != 1 {
				t.Fatalf("%s retry = %q with %d gate runs; want checks re-run (1 run), not replayed", tc.name, reason, gateRuns)
			}
		})
	}
}

func TestObstacleToolRefusesAKindSettleRefusesAtCallTime(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"delivery", "fence"} {
		_, err := validateObstacle(map[string]any{"kind": kind, "fork": "pi", "evidence": "e"})
		if err == nil || !strings.Contains(err.Error(), `Invalid obstacle kind "`+kind+`"; expected one of access, definition, owner, seat, tooling, trunk.`) {
			t.Fatalf("kind %q: err = %v", kind, err)
		}
	}
}

func TestAllowsReplyOnlyReadsCommentBriefMarker(t *testing.T) {
	brief := filepath.Join(t.TempDir(), "brief.md")
	if err := os.WriteFile(brief, []byte("Answer the comment.\nA reply-only comment run may finish without a commit.\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if !AllowsReplyOnly(brief) {
		t.Fatal("comment brief with reply-only marker: AllowsReplyOnly = false, want true")
	}
	if err := os.WriteFile(brief, []byte("Answer the comment.\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if AllowsReplyOnly(brief) {
		t.Fatal("brief without reply-only marker: AllowsReplyOnly = true, want false")
	}
}

// unshimmedTillrGate returns the tillr-gate on PATH outside the lane shim directory, so a test that
// runs the real gate is not refused by the lane's shim.
func unshimmedTillrGate(t *testing.T) string {
	t.Helper()
	shim := strings.TrimRight(os.Getenv("TILLR_SHIM_BIN"), "/")
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" || (shim != "" && strings.TrimRight(dir, "/") == shim) {
			continue
		}
		p := filepath.Join(dir, "tillr-gate")
		if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return p
		}
	}
	t.Fatal("no tillr-gate outside the lane shim directory on PATH")
	return ""
}
