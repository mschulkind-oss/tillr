package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func TestSubscribeCLIValidation(t *testing.T) {
	ctx := context.Background()
	s, _ := fixture(t, false)

	for _, tc := range []struct {
		name string
		args []string
		want int
	}{
		{"help", []string{"subscribe", "--help"}, 0},
		{"missing_target", []string{"subscribe", "--consumer", "c1"}, record.ExitUsage},
		{"missing_consumer", []string{"subscribe", "--store", s.Path()}, record.ExitUsage},
		{"conflict_target", []string{"subscribe", "--store", s.Path(), "--state", filepath.Join(t.TempDir(), "s.db"), "--consumer", "c1"}, record.ExitUsage},
		{"bad_timeout", []string{"subscribe", "--store", s.Path(), "--consumer", "c1", "--timeout", "0s"}, record.ExitUsage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			if code := run(ctx, tc.args, &out, &errBuf); code != tc.want {
				t.Fatalf("run(%v) = %d, want %d (stderr=%q)", tc.args, code, tc.want, errBuf.String())
			}
		})
	}
}

func TestSubscribeStoreStreamAndRestart(t *testing.T) {
	s, rules := fixture(t, false)

	// Establish rule load baseline before writing facts.
	var baseOut, baseErr bytes.Buffer
	if code := run(context.Background(), []string{"eval", "--once", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, &baseOut, &baseErr); code != 0 {
		t.Fatalf("baseline eval --once failed: %d %q", code, baseErr.String())
	}

	// Stream in background, then produce an alert transition.
	ctx, cancel := context.WithCancel(context.Background())
	output := make(outputChunks, 16)
	done := make(chan int, 1)
	var stderr bytes.Buffer
	go func() {
		defer close(done)
		done <- run(ctx, []string{"subscribe", "--store", s.Path(), "--consumer", "sub-a", "--fallback-poll", "20ms"}, output, &stderr)
	}()

	// Trigger an alert via eval --once.
	fact(t, s, `{"item_id":"item-a"}`)
	fact(t, s, `{"item_id":"item-a"}`)
	var evalOut, evalErr bytes.Buffer
	if code := run(context.Background(), []string{"eval", "--once", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, &evalOut, &evalErr); code != 0 {
		cancel()
		<-done
		t.Fatalf("eval --once failed: %d %q", code, evalErr.String())
	}

	line := awaitChunk(t, output)
	cancel()
	if code := <-done; code != 0 {
		t.Fatalf("subscribe exit = %d, want 0 (stderr=%q)", code, stderr.String())
	}

	var tr1 watch.ConsumerTransition
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &tr1); err != nil {
		t.Fatalf("unmarshal transition %q: %v", line, err)
	}
	if tr1.Kind != "watch.alert.opened" || tr1.RuleID != "refusals" || tr1.Subject != "item-a" {
		t.Fatalf("unexpected first transition: %+v", tr1)
	}

	// Verify cursor persisted in watch_consumers.
	var storedSeq int64
	if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT last_seq FROM watch_consumers WHERE consumer_id='sub-a'`).Scan(&storedSeq)
	}); err != nil {
		t.Fatal(err)
	}
	if storedSeq != tr1.Seq {
		t.Fatalf("stored last_seq = %d, want %d", storedSeq, tr1.Seq)
	}

	// Ack the alert, then restart subscribe --once: must emit only the ack, not the opened transition.
	var ackOut, ackErr bytes.Buffer
	if code := run(context.Background(), []string{"ack", tr1.AlertID, "--store", s.Path(), "--by", "tester"}, &ackOut, &ackErr); code != 0 {
		t.Fatalf("ack failed: %d %q", code, ackErr.String())
	}
	var restartOut, restartErr bytes.Buffer
	if code := run(context.Background(), []string{"subscribe", "--store", s.Path(), "--consumer", "sub-a", "--once"}, &restartOut, &restartErr); code != 0 {
		t.Fatalf("restart subscribe --once failed: %d %q", code, restartErr.String())
	}
	lines := strings.Split(strings.TrimSpace(restartOut.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("restart emitted %d lines, want 1: %q", len(lines), restartOut.String())
	}
	var tr2 watch.ConsumerTransition
	if err := json.Unmarshal([]byte(lines[0]), &tr2); err != nil {
		t.Fatalf("unmarshal restart transition: %v", err)
	}
	if tr2.Kind != "watch.alert.acknowledged" || tr2.Seq <= tr1.Seq {
		t.Fatalf("unexpected restart transition: %+v (prev seq=%d)", tr2, tr1.Seq)
	}
}

func TestSubscribeStateStreamAndRestart(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "events.jsonl")
	statePath := filepath.Join(dir, "watch-state.db")
	rulesDir := filepath.Join(dir, "rules")
	if err := os.MkdirAll(rulesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ruleTOML := `[[rule]]
id = "state-sub-rule"
scope = "*"
severity = "warning"
[rule.reads]
events = ["line"]

[rule.source]
type = "jsonl"
path = "` + filepath.ToSlash(logPath) + `"

[rule.when]
pattern = "predicate_match"
group_by = "subject"
window = "5m"
match = 'event.kind == "line"'

[rule.guidance]
summary = "saw {{subject}}"
check = ["check {{subject}}"]
do = ["inspect {{subject}}"]

[rule.delivery]
remediation = "auto-item"
`
	if err := os.WriteFile(filepath.Join(rulesDir, "r.toml"), []byte(ruleTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	// Initialize state and establish baseline before appending event.
	var evalOut, evalErr bytes.Buffer
	if code := run(context.Background(), []string{"eval", "--once", "--state", statePath, "--rules", rulesDir}, &evalOut, &evalErr); code != 0 {
		t.Fatalf("baseline state eval --once failed: %d %q", code, evalErr.String())
	}

	logLine := `{"kind":"line","subject":"s1","ts":"` + time.Now().UTC().Format(time.RFC3339) + `"}` + "\n"
	if err := os.WriteFile(logPath, []byte(logLine), 0o644); err != nil {
		t.Fatal(err)
	}
	evalOut.Reset()
	evalErr.Reset()
	if code := run(context.Background(), []string{"eval", "--once", "--state", statePath, "--rules", rulesDir}, &evalOut, &evalErr); code != 0 {
		t.Fatalf("state eval --once failed: %d %q", code, evalErr.String())
	}

	// First subscribe --once delivers opened transition and persists cursor.
	var subOut1, subErr1 bytes.Buffer
	if code := run(context.Background(), []string{"subscribe", "--state", statePath, "--consumer", "state-c", "--once"}, &subOut1, &subErr1); code != 0 {
		t.Fatalf("state subscribe --once failed: %d %q", code, subErr1.String())
	}
	var tr1 watch.ConsumerTransition
	if err := json.Unmarshal([]byte(strings.TrimSpace(subOut1.String())), &tr1); err != nil {
		t.Fatalf("unmarshal state transition %q: %v", subOut1.String(), err)
	}
	if tr1.Kind != "watch.alert.opened" || tr1.RuleID != "state-sub-rule" || tr1.Subject != "s1" {
		t.Fatalf("unexpected state transition: %+v", tr1)
	}

	// Restarting with no new transitions emits nothing.
	var subOut2, subErr2 bytes.Buffer
	if code := run(context.Background(), []string{"subscribe", "--state", statePath, "--consumer", "state-c", "--once"}, &subOut2, &subErr2); code != 0 {
		t.Fatalf("second state subscribe --once failed: %d %q", code, subErr2.String())
	}
	if strings.TrimSpace(subOut2.String()) != "" {
		t.Fatalf("expected empty output on restart with no new events, got %q", subOut2.String())
	}

	// Stream in background, ack alert, and verify live delivery.
	ctx, cancel := context.WithCancel(context.Background())
	output := make(outputChunks, 8)
	done := make(chan int, 1)
	var subErr3 bytes.Buffer
	go func() {
		defer close(done)
		done <- run(ctx, []string{"subscribe", "--state", statePath, "--consumer", "state-c", "--fallback-poll", "20ms"}, output, &subErr3)
	}()

	var ackOut, ackErr bytes.Buffer
	if code := run(context.Background(), []string{"ack", tr1.AlertID, "--state", statePath, "--by", "tester"}, &ackOut, &ackErr); code != 0 {
		cancel()
		<-done
		t.Fatalf("state ack failed: %d %q", code, ackErr.String())
	}
	line := awaitChunk(t, output)
	cancel()
	if code := <-done; code != 0 {
		t.Fatalf("state subscribe stream exit = %d, want 0 (stderr=%q)", code, subErr3.String())
	}
	var tr2 watch.ConsumerTransition
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &tr2); err != nil {
		t.Fatalf("unmarshal streamed state transition: %v", err)
	}
	if tr2.Kind != "watch.alert.acknowledged" || tr2.Seq <= tr1.Seq {
		t.Fatalf("unexpected streamed state transition: %+v", tr2)
	}
}
