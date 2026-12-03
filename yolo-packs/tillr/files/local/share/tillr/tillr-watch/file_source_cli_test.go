package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fileSourceRules(t *testing.T, dir, source string) string {
	t.Helper()
	rules := filepath.Join(dir, "rules")
	if err := os.MkdirAll(rules, 0o700); err != nil {
		t.Fatal(err)
	}
	doc := strings.Replace(stateRuleHead, "%s", "file-rule", 1) + "[rule.delivery]\nremediation=\"escalate\"\nreceiver=\"*\"\n" + source
	if err := os.WriteFile(filepath.Join(rules, "file.toml"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	return rules
}

func appendTo(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

// runWaitAsync starts `wait` and answers a func that stops it and returns its
// exit code and output.
func runWaitAsync(t *testing.T, args ...string) (ctx context.Context, result func() (int, string, string)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	t.Cleanup(cancel)
	type res struct {
		code     int
		out, err string
	}
	done := make(chan res, 1)
	go func() {
		var out, errOut bytes.Buffer
		code := run(ctx, args, &out, &errOut)
		done <- res{code, out.String(), errOut.String()}
	}()
	return ctx, func() (int, string, string) {
		select {
		case r := <-done:
			return r.code, r.out, r.err
		case <-ctx.Done():
			t.Fatal("wait did not return before the hang guard")
			return 0, "", ""
		}
	}
}

func TestJSONLLiveAppendWakesWait(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "events.jsonl")
	appendTo(t, log, `{"kind":"test.failed","pkg":"old"}`+"\n")
	rules := fileSourceRules(t, dir, "[rule.source]\ntype=\"jsonl\"\npath=\""+log+"\"\n")
	state := filepath.Join(dir, "watch.db")
	mustCLI(t, "eval", "--once", "--state", state, "--rules", rules)

	_, result := runWaitAsync(t, "wait", "--state", state, "--rules", rules, "--no-shipped-rules")
	time.Sleep(300 * time.Millisecond) // let wait go idle
	appendTo(t, log, `{"kind":"test.failed","pkg":"live"}`+"\n")
	code, out, errOut := result()
	if code != 0 || !strings.HasPrefix(out, "WATCH_NOTICE 1 pending") || !strings.Contains(out, "live") || strings.Contains(out, "old failed") {
		t.Fatalf("code=%d out=%q err=%q, want a notice for the appended line only", code, out, errOut)
	}
}

func TestJSONLLateFileCreationWakesWaitFromByteZero(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "later", "events.jsonl")
	if err := os.MkdirAll(filepath.Dir(log), 0o700); err != nil {
		t.Fatal(err)
	}
	rules := fileSourceRules(t, dir, "[rule.source]\ntype=\"jsonl\"\npath=\""+log+"\"\n")
	state := filepath.Join(dir, "watch.db")
	code, out, errOut := cli(t, "status", "--state", state, "--rules", rules)
	if code != 0 || !strings.Contains(out, "source not ready: missing "+log) {
		t.Fatalf("status code=%d out=%q err=%q, want the missing source reported", code, out, errOut)
	}
	mustCLI(t, "eval", "--once", "--state", state, "--rules", rules)

	_, result := runWaitAsync(t, "wait", "--state", state, "--rules", rules, "--no-shipped-rules")
	time.Sleep(300 * time.Millisecond)
	appendTo(t, log, `{"kind":"test.failed","pkg":"first"}`+"\n")
	code, out, errOut = result()
	if code != 0 || !strings.HasPrefix(out, "WATCH_NOTICE 1 pending") || !strings.Contains(out, "first") {
		t.Fatalf("code=%d out=%q err=%q, want the first line of the new file to alert", code, out, errOut)
	}
}

func TestJSONLMidLineFlushAndMalformedCountAreReported(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "events.jsonl")
	rules := fileSourceRules(t, dir, "[rule.source]\ntype=\"jsonl\"\npath=\""+log+"\"\n")
	state := filepath.Join(dir, "watch.db")
	mustCLI(t, "eval", "--once", "--state", state, "--rules", rules)
	appendTo(t, log, "garbage\n"+`{"kind":"test.failed","pkg":"half"`)
	code, _, errOut := cli(t, "eval", "--once", "--state", state, "--rules", rules)
	if code != 0 || !strings.Contains(errOut, log+":1") {
		t.Fatalf("code=%d err=%q, want the malformed line located by file and line", code, errOut)
	}
	if out := mustCLI(t, "status", "--state", state, "--rules", rules); strings.Contains(out, "half") || !strings.Contains(out, "unsettled=0") {
		t.Fatalf("status = %q, want no alert for a half-written line", out)
	}
	appendTo(t, log, "}\n")
	mustCLI(t, "eval", "--once", "--state", state, "--rules", rules)
	if out := mustCLI(t, "status", "--state", state, "--rules", rules); !strings.Contains(out, "unsettled=1") {
		t.Fatalf("status = %q, want the flushed line to open an alert", out)
	}
}

func TestLogRotationAndTruncationReportOnceAndKeepAlerting(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "app.log")
	appendTo(t, log, "boot\n")
	rules := fileSourceRules(t, dir, "[rule.source]\ntype=\"log\"\npath=\""+log+"\"\nmatch='^FAIL (?P<pkg>\\w+)'\nline_kind=\"test.failed\"\n")
	state := filepath.Join(dir, "watch.db")
	mustCLI(t, "eval", "--once", "--state", state, "--rules", rules)
	appendTo(t, log, "FAIL one\n")
	mustCLI(t, "eval", "--once", "--state", state, "--rules", rules)
	if out := mustCLI(t, "status", "--state", state, "--rules", rules); !strings.Contains(out, "unsettled=1") {
		t.Fatalf("status = %q, want an alert from the appended line", out)
	}
	// Truncate and write a new, different failure: a new epoch from byte 0.
	if err := os.WriteFile(log, []byte("FAIL two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := cli(t, "eval", "--once", "--state", state, "--rules", rules)
	if code != 0 || strings.Count(errOut, "source rotated") != 1 {
		t.Fatalf("code=%d err=%q, want one rotation report", code, errOut)
	}
	if out := mustCLI(t, "status", "--state", state, "--rules", rules); !strings.Contains(out, "unsettled=2") {
		t.Fatalf("status = %q, want the post-rotation line to alert too", out)
	}
	if _, _, errOut := cli(t, "eval", "--once", "--state", state, "--rules", rules); strings.Contains(errOut, "source rotated") {
		t.Fatalf("err=%q, a rotation must be reported once", errOut)
	}
}

func TestLogDaemonWakesOnAppend(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "app.log")
	appendTo(t, log, "boot\n")
	rules := fileSourceRules(t, dir, "[rule.source]\ntype=\"log\"\npath=\""+log+"\"\nmatch='^FAIL (?P<pkg>\\w+)'\nline_kind=\"test.failed\"\n")
	state := filepath.Join(dir, "watch.db")
	mustCLI(t, "eval", "--once", "--state", state, "--rules", rules)
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	done := make(chan int, 1)
	go func() {
		var out, errOut bytes.Buffer
		done <- run(ctx, []string{"daemon", "--state", state, "--rules", rules}, &out, &errOut)
	}()
	time.Sleep(300 * time.Millisecond)
	appendTo(t, log, "FAIL wake\n")
	deadline := time.After(hangGuard)
	for {
		out := mustCLI(t, "status", "--state", state, "--rules", rules)
		if strings.Contains(out, "unsettled=1") {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("daemon never evaluated the appended line; status=%q", out)
		case <-time.After(50 * time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(hangGuard):
		t.Fatal("daemon did not stop")
	}
}

func TestLogWindowCountSurvivesNewProcessesWithoutRestamping(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "app.log")
	rules := filepath.Join(dir, "rules")
	if err := os.MkdirAll(rules, 0o700); err != nil {
		t.Fatal(err)
	}
	doc := strings.Replace(strings.Replace(stateRuleHead, "%s", "burst", 1), "threshold=1\nwindow=\"1h\"", "threshold=3\nwindow=\"1s\"", 1) +
		"[rule.delivery]\nremediation=\"escalate\"\nreceiver=\"*\"\n" +
		"[rule.source]\ntype=\"log\"\npath=\"" + log + "\"\nmatch='^FAIL (?P<pkg>\\w+)'\nline_kind=\"test.failed\"\n"
	if err := os.WriteFile(filepath.Join(rules, "burst.toml"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "watch.db")
	mustCLI(t, "eval", "--once", "--state", state, "--rules", rules)
	appendTo(t, log, "FAIL a\nFAIL a\n")
	mustCLI(t, "eval", "--once", "--state", state, "--rules", rules)
	time.Sleep(1500 * time.Millisecond)
	appendTo(t, log, "FAIL a\n")
	mustCLI(t, "eval", "--once", "--state", state, "--rules", rules)
	if out := mustCLI(t, "status", "--state", state, "--rules", rules); !strings.Contains(out, "unsettled=0") {
		t.Fatalf("status = %q, want no alert: the three failures were not within one window", out)
	}
	// A fourth line right away still leaves only two failures in any window.
	appendTo(t, log, "FAIL a\n")
	mustCLI(t, "eval", "--once", "--state", state, "--rules", rules)
	if out := mustCLI(t, "status", "--state", state, "--rules", rules); !strings.Contains(out, "unsettled=0") {
		t.Fatalf("status = %q, want old lines to keep the time of the pass that read them", out)
	}
}
