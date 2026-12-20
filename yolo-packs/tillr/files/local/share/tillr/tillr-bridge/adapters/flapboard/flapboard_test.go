package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/conformance"
	"github.com/mschulkind-oss/tillr-bridge/contract"
)

func TestAdapterOperationsWithOfflineFlapboardStub(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "argv")
	stdinLog := filepath.Join(dir, "stdin")
	stub := filepath.Join(dir, "flapboard")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$CALL_LOG"
case "$1" in
version) echo '{"version":"1.2.3"}' ;;
list) echo '[{"id":"FB-1","project":"demo","title":"A ticket","body":"body","kind":"bug","status":"open","url":"https://example.test/FB-1","cursor":"1:4"}]' ;;
show) echo '{"ticket":{"id":"FB-1","project":"demo","title":"A ticket","body":"body","status":"open"},"comments":[{"id":"c1","body":"root","actor":"person"},{"id":"c2","parent_comment_id":"c1","body":"reply","actor":"person"}]}' ;;
update) echo '{"id":"FB-1","url":"https://example.test/FB-1","updated_at":"2026-01-01T00:00:00Z"}' ;;
comment) cat > "$STDIN_LOG"; echo '{"id":"c9","created_at":"2026-01-01T00:00:00Z"}' ;;
file) cat >/dev/null; echo '{"id":"FB-2","project":"demo","url":"https://example.test/FB-2","created_at":"2026-01-01T00:00:00Z"}' ;;
watch) echo '{"event_type":"ticket.updated","cursor":"1:5","external_id":"FB-1","timestamp":"2026-01-01T00:00:00Z"}' ;;
*) exit 2;; esac
`
	if err := os.WriteFile(stub, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CALL_LOG", log)
	t.Setenv("STDIN_LOG", stdinLog)
	t.Setenv("FLAPBOARD_TOKEN", "do-not-forward-token")
	cfg := map[string]any{"project": "demo", "inbound_statuses": []any{"open"}, "status_map": map[string]any{"resolved": "done"}}
	tests := []struct {
		name, kind string
		req        any
		dst        any
	}{
		{"capabilities", contract.KindCapabilitiesResult, contract.CapabilitiesRequest{Config: cfg, Actor: "project:demo/agent"}, &contract.CapabilitiesResult{}},
		{"list", contract.KindListResult, contract.ListRequest{Config: cfg, Limit: 5}, &contract.ListResult{}},
		{"get", contract.KindGetResult, contract.GetRequest{Config: cfg, ExternalID: "FB-1", IncludeComments: true, ThreadID: "c1"}, &contract.GetResult{}},
		{"update", contract.KindUpdateResult, contract.UpdateRequest{Config: cfg, Actor: "project:demo/agent", ExternalID: "FB-1", Status: contract.StatusWontfix, Comment: "request body", ReplyToCommentID: "c1", AddLabels: []string{"new"}, RemoveLabels: []string{"old"}, IdempotencyKey: "idem"}, &contract.UpdateResult{}},
		{"file", contract.KindFileResult, contract.FileRequest{Config: cfg, Actor: "project:demo/agent", TargetProject: "demo", Title: "new", Body: "long\nbody", Kind: "bug", Labels: []string{"x"}, Context: map[string]string{"z": "last", "a": "first"}, IdempotencyKey: "file-idem"}, &contract.FileResult{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := contract.EncodeEnvelope(map[string]string{"capabilities": contract.KindCapabilitiesRequest, "list": contract.KindListRequest, "get": contract.KindGetRequest, "update": contract.KindUpdateRequest, "file": contract.KindFileRequest}[tc.name], tc.req, contract.EnvelopeOptions{})
			if err != nil {
				t.Fatal(err)
			}
			var out, stderr bytes.Buffer
			if code := run([]string{tc.name}, bytes.NewReader(raw), &out, &stderr); code != 0 {
				t.Fatalf("exit %d: %s", code, stderr.String())
			}
			if _, err := contract.DecodeEnvelope(out.Bytes(), tc.kind, tc.dst); err != nil {
				t.Fatalf("decode result: %v: %s", err, out.String())
			}
		})
	}
	labelsRaw, err := contract.EncodeEnvelope(contract.KindUpdateRequest, contract.UpdateRequest{Config: cfg, Actor: "project:demo/agent", ExternalID: "FB-1", AddLabels: []string{"labels-only"}, IdempotencyKey: "labels-idem"}, contract.EnvelopeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var labelsOut, labelsErr bytes.Buffer
	if code := run([]string{"update"}, bytes.NewReader(labelsRaw), &labelsOut, &labelsErr); code != contract.ExitOK {
		t.Fatalf("labels-only update exit=%d: %s", code, labelsErr.String())
	}
	var gr contract.GetResult
	getRaw, _ := contract.EncodeEnvelope(contract.KindGetRequest, contract.GetRequest{Config: cfg, ExternalID: "FB-1", IncludeComments: true}, contract.EnvelopeOptions{})
	var out, errout bytes.Buffer
	if code := run([]string{"get"}, bytes.NewReader(getRaw), &out, &errout); code != 0 {
		t.Fatal(errout.String())
	}
	_ = json.Unmarshal(out.Bytes(), new(any))
	if _, err := contract.DecodeEnvelope(out.Bytes(), contract.KindGetResult, &gr); err != nil || len(gr.Comments) != 2 || gr.Comments[1].ParentCommentID != "c1" || gr.Comments[1].ThreadRootID != "c1" {
		t.Fatalf("branch mapping: %#v %v", gr, err)
	}
	logBytes, _ := os.ReadFile(log)
	calls := string(logBytes)
	if strings.Contains(calls, "do-not-forward-token") {
		t.Fatalf("credential leaked into CLI args: %s", calls)
	}
	for _, want := range []string{"--json", "--as project:demo/agent", "--idempotency-key idem", "--reply-to c1", "--body-file -", "--thread c1", "--status wontfix", "--add-label new", "--remove-label old", "--add-label labels-only", "--context a=first --context z=last"} {
		if !strings.Contains(calls, want) {
			t.Errorf("CLI calls missing %q:\n%s", want, calls)
		}
	}
	commentBody, err := os.ReadFile(stdinLog)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(commentBody), "request body"; got != want {
		t.Fatalf("comment stdin=%q, want %q", got, want)
	}
}

func TestWatchCursorExpiredAndSSEData(t *testing.T) {
	dir := t.TempDir()
	stub := filepath.Join(dir, "flapboard")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nif [ -n \"$EXPIRED\" ]; then echo 'cursor_expired: expired' >&2; exit 1; fi\necho 'data: {\"event_type\":\"ticket.opened\",\"cursor\":\"1:2\",\"external_id\":\"FB-2\",\"timestamp\":\"2026-01-01T00:00:00Z\"}'\necho\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	req, _ := contract.EncodeEnvelope(contract.KindWatchRequest, contract.WatchRequest{Config: map[string]any{"project": "demo"}, SinceCursor: "1:1"}, contract.EnvelopeOptions{})
	var out, stderr bytes.Buffer
	if code := run([]string{"watch"}, bytes.NewReader(req), &out, &stderr); code != 0 {
		t.Fatalf("watch: %d %s", code, stderr.String())
	}
	var evt contract.WatchEvent
	if _, err := contract.DecodeEnvelope(bytes.TrimSpace(out.Bytes()), contract.KindEvent, &evt); err != nil || evt.Cursor != "1:2" {
		t.Fatalf("event %#v %v", evt, err)
	}
	t.Setenv("EXPIRED", "1")
	out.Reset()
	stderr.Reset()
	if code := run([]string{"watch"}, bytes.NewReader(req), &out, &stderr); code != contract.ExitNegative {
		t.Fatalf("expired watch exit=%d, want 1", code)
	}
	if e, err := contract.DecodeError(out.Bytes()); err != nil || e.Code != "cursor_expired" {
		t.Fatalf("error %#v %v", e, err)
	}
}

func TestWatchStreamsValidatedEventsBeforeCLICompletes(t *testing.T) {
	dir := t.TempDir()
	stub := filepath.Join(dir, "flapboard")
	gate := filepath.Join(dir, "gate")
	if err := exec.Command("mkfifo", gate).Run(); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
printf '%s\n' 'data: {"event_type":"ticket.updated","cursor":"1:2","external_id":"FB-2"}'
cat "$GATE" >/dev/null
`
	if err := os.WriteFile(stub, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GATE", gate)
	req, _ := contract.EncodeEnvelope(contract.KindWatchRequest, contract.WatchRequest{Config: map[string]any{"project": "demo"}}, contract.EnvelopeOptions{})
	written := make(chan []byte, 1)
	done := make(chan int, 1)
	go func() {
		done <- run([]string{"watch"}, bytes.NewReader(req), watchSignalWriter{written: written}, io.Discard)
	}()
	select {
	case line := <-written:
		var evt contract.WatchEvent
		if _, err := contract.DecodeEnvelope(bytes.TrimSpace(line), contract.KindEvent, &evt); err != nil || evt.Cursor != "1:2" {
			t.Fatalf("streamed event %#v: %v", evt, err)
		}
	case <-time.After(5 * time.Minute):
		t.Fatal("validated event was not written while flapboard was blocked")
	}
	// The child is blocked reading this FIFO, proving the event arrived before cmd.Wait.
	fifo, err := os.OpenFile(gate, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := fifo.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != contract.ExitOK {
			t.Fatalf("watch exit=%d, want success", code)
		}
	case <-time.After(5 * time.Minute):
		t.Fatal("watch did not finish after releasing flapboard")
	}
}

type watchSignalWriter struct{ written chan<- []byte }

func (w watchSignalWriter) Write(p []byte) (int, error) {
	w.written <- append([]byte(nil), p...)
	return len(p), nil
}

func TestWatchFailuresReportDiagnosticsWithoutInvalidOutput(t *testing.T) {
	for _, tc := range []struct {
		name, script, diagnostic string
		wantCode                 int
	}{
		{"malformed-event", "printf '%s\\n' 'data: {'\n", "invalid flapboard watch event", contract.ExitInternal},
		{"nonzero-exit", "echo 'watch transport failed' >&2\nexit 4\n", "watch transport failed", contract.ExitExternal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			stub := filepath.Join(dir, "flapboard")
			if err := os.WriteFile(stub, []byte("#!/bin/sh\n"+tc.script), 0755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			req, _ := contract.EncodeEnvelope(contract.KindWatchRequest, contract.WatchRequest{Config: map[string]any{"project": "demo"}}, contract.EnvelopeOptions{})
			var out, stderr bytes.Buffer
			if code := run([]string{"watch"}, bytes.NewReader(req), &out, &stderr); code != tc.wantCode {
				t.Fatalf("watch exit=%d, want %d: %s", code, tc.wantCode, stderr.String())
			}
			if out.Len() != 0 {
				t.Fatalf("failure emitted invalid output: %s", out.String())
			}
			if !strings.Contains(stderr.String(), tc.diagnostic) {
				t.Fatalf("missing diagnostic %q: %q", tc.diagnostic, stderr.String())
			}
		})
	}
}

func TestMalformedAndEmptyJSONResponsesFailListGetAndUpdate(t *testing.T) {
	for _, tc := range []struct {
		operation, command, response string
	}{
		{"list", "list", "{"}, {"list", "list", ""},
		{"get", "show", "{"}, {"get", "show", ""},
		{"update", "update", "{"}, {"update", "update", ""},
	} {
		t.Run(tc.operation+"-"+map[string]string{"{": "malformed", "": "empty"}[tc.response], func(t *testing.T) {
			dir := t.TempDir()
			stub := filepath.Join(dir, "flapboard")
			script := "#!/bin/sh\ncase \"$1\" in " + tc.command + ") printf '%s' '" + tc.response + "' ;; esac\n"
			if err := os.WriteFile(stub, []byte(script), 0755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			cfg := map[string]any{"project": "demo"}
			var raw []byte
			switch tc.operation {
			case "list":
				raw, _ = contract.EncodeEnvelope(contract.KindListRequest, contract.ListRequest{Config: cfg}, contract.EnvelopeOptions{})
			case "get":
				raw, _ = contract.EncodeEnvelope(contract.KindGetRequest, contract.GetRequest{Config: cfg, ExternalID: "FB-1"}, contract.EnvelopeOptions{})
			case "update":
				raw, _ = contract.EncodeEnvelope(contract.KindUpdateRequest, contract.UpdateRequest{Config: cfg, ExternalID: "FB-1", Status: contract.StatusInProgress}, contract.EnvelopeOptions{})
			}
			var out, stderr bytes.Buffer
			if code := run([]string{tc.operation}, bytes.NewReader(raw), &out, &stderr); code != contract.ExitExternal {
				t.Fatalf("exit=%d, want external: %s", code, stderr.String())
			}
			if out.Len() != 0 || stderr.Len() == 0 {
				t.Fatalf("expected stderr diagnostic and no result, stdout=%q stderr=%q", out.String(), stderr.String())
			}
		})
	}
}

func TestWatchMalformedAndIncompleteEventsFailWithoutOutput(t *testing.T) {
	for _, tc := range []struct {
		name, line string
	}{
		{"malformed-json", "data: {"},
		{"missing-ticket-id", `data: {"event_type":"ticket.updated","cursor":"1:2"}`},
		{"missing-comment-id", `data: {"event_type":"comment.added","cursor":"1:2","external_id":"FB-2"}`},
		{"null-event", "data: null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			stub := filepath.Join(dir, "flapboard")
			if err := os.WriteFile(stub, []byte("#!/bin/sh\nprintf '%s\\n' '"+tc.line+"'\n"), 0755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			req, _ := contract.EncodeEnvelope(contract.KindWatchRequest, contract.WatchRequest{Config: map[string]any{"project": "demo"}}, contract.EnvelopeOptions{})
			var out, stderr bytes.Buffer
			if code := run([]string{"watch"}, bytes.NewReader(req), &out, &stderr); code != contract.ExitInternal {
				t.Fatalf("watch exit=%d, want internal: %s", code, stderr.String())
			}
			if out.Len() != 0 {
				t.Fatalf("invalid event was emitted: %s", out.String())
			}
			if !strings.Contains(stderr.String(), "invalid flapboard watch event") {
				t.Fatalf("unclear event error: %q", stderr.String())
			}
		})
	}
}

func TestDecodeTicketsRejectsEmptyMalformedAndMissingRequiredFields(t *testing.T) {
	for _, tc := range []struct {
		name string
		json []byte
	}{
		{"empty", nil},
		{"malformed", []byte("{")},
		{"missing-array", []byte(`{"unexpected":[]}`)},
		{"null-array", []byte(`{"tickets":null}`)},
		{"missing-ticket-id", []byte(`[ {"title":"no id"} ]`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tickets []contract.ExternalTicket
			if err := decodeTickets(tc.json, &tickets); err == nil {
				t.Fatalf("decodeTickets(%q) unexpectedly succeeded", tc.json)
			}
		})
	}
	var tickets []contract.ExternalTicket
	if err := decodeTickets([]byte(`{"tickets":[{"id":"FB-1","labels":["bug"]}]}`), &tickets); err != nil {
		t.Fatalf("valid wrapped ticket response: %v", err)
	}
	if len(tickets) != 1 || tickets[0].ExternalID != "FB-1" || len(tickets[0].Labels) != 1 {
		t.Fatalf("decoded edge ticket = %#v", tickets)
	}
}

func TestDecodeTicketPreservesTrustAndOrigin(t *testing.T) {
	var ticket contract.ExternalTicket
	if err := decodeTicket([]byte(`{"id":"FB-9","kind":"bug","trust":"untrusted","origin":"external"}`), &ticket); err != nil {
		t.Fatal(err)
	}
	if ticket.Trust != "untrusted" || ticket.Origin != "external" {
		t.Fatalf("ticket metadata = %+v", ticket)
	}
}

func TestNormalizeEventAllowsHeartbeatAndRejectsBadPayloads(t *testing.T) {
	if evt, err := normalizeEvent([]byte(`{"event_type":"heartbeat","cursor":"1:1"}`)); err != nil || evt.Cursor != "1:1" {
		t.Fatalf("heartbeat = %#v, %v", evt, err)
	}
	for _, raw := range []string{"", "null", `{"event_type":"ticket.opened","cursor":"1:2"}`, `{"event_type":"comment.added","cursor":"1:2","external_id":"FB-1"}`} {
		if _, err := normalizeEvent([]byte(raw)); err == nil {
			t.Errorf("normalizeEvent(%q) unexpectedly succeeded", raw)
		}
	}
}

func TestNextCursorUsesNumericComponents(t *testing.T) {
	tickets := []contract.ExternalTicket{{Cursor: "1:9"}, {Cursor: "1:10"}}
	if got := nextCursor(tickets); got != "1:10" {
		t.Fatalf("nextCursor=%q, want 1:10", got)
	}

	older := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	newer := older.Add(time.Hour)
	if got := nextCursor([]contract.ExternalTicket{{UpdatedAt: older}, {UpdatedAt: newer}}); got != newer.Format(time.RFC3339) {
		t.Fatalf("timestamp fallback=%q, want %q", got, newer.Format(time.RFC3339))
	}
}

func TestRejectsMalformedRequest(t *testing.T) {
	var out, stderr bytes.Buffer
	if code := run([]string{"update"}, strings.NewReader("not json"), &out, &stderr); code != contract.ExitUsage {
		t.Fatalf("exit %d, want usage", code)
	}
}

func TestIncompatibleRecordVersionAndOperation(t *testing.T) {
	var out, stderr bytes.Buffer
	if code := run([]string{"unknown"}, strings.NewReader("{}"), &out, &stderr); code != contract.ExitIncompatible {
		t.Fatalf("unknown operation exit=%d, want %d", code, contract.ExitIncompatible)
	}

	raw, err := contract.EncodeEnvelope(contract.KindUpdateRequest, contract.UpdateRequest{}, contract.EnvelopeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var env map[string]any
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatal(err)
	}
	env["record_version"] = contract.RecordVersion + 1
	raw, err = json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	stderr.Reset()
	if code := run([]string{"update"}, bytes.NewReader(raw), &out, &stderr); code != contract.ExitIncompatible {
		t.Fatalf("unsupported version exit=%d, want %d: %s", code, contract.ExitIncompatible, stderr.String())
	}
}

func TestAdapterHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_FLAPBOARD_ADAPTER_HELPER") != "1" {
		return
	}
	sep := 0
	for i, arg := range os.Args {
		if arg == "--" {
			sep = i + 1
			break
		}
	}
	if sep == 0 {
		os.Exit(contract.ExitUsage)
	}
	os.Exit(run(os.Args[sep:], os.Stdin, os.Stdout, os.Stderr))
}

func TestTestAdapterConformanceAgainstStubbedFlapboard(t *testing.T) {
	dir := t.TempDir()
	stub := filepath.Join(dir, "flapboard")
	script := `#!/bin/sh
if [ -n "$UNREFERENCED_SECRET" ]; then echo leaked-secret >&2; exit 5; fi
STATE="$CALL_LOG"
case "$1" in
version) echo '{"version":"stub-1"}' ;;
list) echo '[{"id":"FB-1","project":"demo","title":"Stub","body":"body","status":"open","cursor":"1:1"}]' ;;
show) if [ "$2" = "__tillr_nonexistent_ticket__" ]; then echo '{"code":"not_found","message":"missing"}'; exit 1; fi; echo '{"ticket":{"id":"FB-1","project":"demo","title":"Stub","body":"body","status":"open"},"comments":[]}' ;;
update) echo '{"id":"FB-1","url":"https://example.test/FB-1"}' ;;
comment) KEY=""; while [ "$#" -gt 0 ]; do if [ "$1" = "--idempotency-key" ]; then shift; KEY="$1"; fi; shift; done; cat >/dev/null; if grep -Fqx "$KEY" "$STATE" 2>/dev/null; then DEDUP=true; else echo "$KEY" >> "$STATE"; DEDUP=false; fi; echo "{\"id\":\"comment-1\",\"deduplicated\":$DEDUP}" ;;
file) KEY=""; while [ "$#" -gt 0 ]; do if [ "$1" = "--idempotency-key" ]; then shift; KEY="$1"; fi; shift; done; cat >/dev/null; if grep -Fqx "$KEY" "$STATE" 2>/dev/null; then DEDUP=true; else echo "$KEY" >> "$STATE"; DEDUP=false; fi; echo "{\"id\":\"FB-file\",\"project\":\"demo\",\"url\":\"https://example.test/FB-file\",\"created_at\":\"2026-01-01T00:00:00Z\",\"deduplicated\":$DEDUP}" ;;
watch) case "$*" in *expired*) echo '{"code":"cursor_expired","message":"expired"}'; exit 1;; esac; echo '{"event_type":"ticket.opened","cursor":"1:2","external_id":"FB-1","timestamp":"2026-01-01T00:00:00Z"}' ;;
*) exit 2;; esac
`
	if err := os.WriteFile(stub, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "state")
	t.Setenv("UNREFERENCED_SECRET", "must-not-reach-child")
	if err := os.WriteFile(state, nil, 0600); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"GO_WANT_FLAPBOARD_ADAPTER_HELPER": "1", "PATH": dir + string(os.PathListSeparator) + os.Getenv("PATH"), "CALL_LOG": state}
	report, err := conformance.Run(t.Context(), conformance.Options{Argv: []string{exe, "-test.run=TestAdapterHelperProcess", "--"}, EnvRefs: []string{"GO_WANT_FLAPBOARD_ADAPTER_HELPER", "PATH", "CALL_LOG"}, Config: map[string]any{"project": "demo"}, Actor: "project:demo/agent", TargetProject: "demo", ExpiredCursor: "expired", UnaryTimeout: 5 * time.Minute, WatchTimeout: 5 * time.Minute, LookupEnv: func(k string) (string, bool) { v, ok := env[k]; return v, ok }})
	if err != nil {
		t.Fatal(err)
	}
	if !report.Passed {
		t.Fatalf("conformance failed: %#v", report.Checks)
	}
}

func TestFlapboardExitCodesOneThroughFive(t *testing.T) {
	dir := t.TempDir()
	stub := filepath.Join(dir, "flapboard")
	script := `#!/bin/sh
case "$EXIT_CODE" in 1) echo '{"code":"not_found","message":"missing"}' ;; esac
exit "$EXIT_CODE"
`
	if err := os.WriteFile(stub, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	raw, _ := contract.EncodeEnvelope(contract.KindCapabilitiesRequest, contract.CapabilitiesRequest{}, contract.EnvelopeOptions{})
	for code := 1; code <= 5; code++ {
		t.Run(string(rune('0'+code)), func(t *testing.T) {
			t.Setenv("EXIT_CODE", string(rune('0'+code)))
			var out, stderr bytes.Buffer
			got := run([]string{"capabilities"}, bytes.NewReader(raw), &out, &stderr)
			if got != code {
				t.Fatalf("exit=%d want %d: %s", got, code, stderr.String())
			}
			if code == contract.ExitNegative {
				if e, err := contract.DecodeError(out.Bytes()); err != nil || e.Code != "not_found" {
					t.Fatalf("structured error %#v %v", e, err)
				}
			}
		})
	}
}
