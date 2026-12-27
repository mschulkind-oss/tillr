package statedending

import (
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/graphstore"
)

func TestObjectionFromRecordAndMinimalObstacle(t *testing.T) {
	for _, actor := range []string{"tooling", "trunk", "delivery", "design", "owner", "seat", "access", "", "unknown"} {
		t.Run(actor, func(t *testing.T) {
			info, ok := ObjectionFromRecord(run.Record{StatedEnding: &run.StatedEnding{Cause: "objection", NextActor: actor, Evidence: " reason "}})
			if !ok || info.Evidence != "reason" || info.NextActor != actor {
				t.Fatalf("ObjectionFromRecord = (%+v, %v)", info, ok)
			}
			kind, fields := info.MinimalObstacle()
			want := actor
			if want == "design" || want == "" || want == "unknown" {
				want = "definition"
			}
			if kind != want {
				t.Fatalf("MinimalObstacle kind = %q, want %q", kind, want)
			}
			evidenceField := map[string]string{"owner": "QUESTION", "seat": "MISSING", "access": "MISSING"}[want]
			if evidenceField == "" {
				evidenceField = "EVIDENCE"
			}
			if fields[evidenceField] != "reason" {
				t.Fatalf("MinimalObstacle fields = %v, want %s=reason", fields, evidenceField)
			}
		})
	}
	for _, rec := range []run.Record{{}, {StatedEnding: &run.StatedEnding{Cause: "submitted"}}, {StatedEnding: &run.StatedEnding{Cause: "missing-output"}}} {
		if info, ok := ObjectionFromRecord(rec); ok || info != (ObjectionInfo{}) {
			t.Errorf("ObjectionFromRecord(%+v) = (%+v, %v), want empty false", rec, info, ok)
		}
	}
}

func TestValidateEndingClosedCauses(t *testing.T) {
	for _, cause := range []string{"submitted", "backend-closed", "missing-output", "refused-by-check"} {
		if err := ValidateEnding(graphstore.KindWork, graphstore.Ending{Cause: cause}); err != nil {
			t.Errorf("KindWork %s: unexpected error: %v", cause, err)
		}
	}
	if err := ValidateEnding(graphstore.KindWork, graphstore.Ending{Cause: "objection", NextActor: "design", Evidence: "contradicts D-1"}); err != nil {
		t.Errorf("KindWork valid objection: %v", err)
	}
	if err := ValidateEnding(graphstore.KindWork, graphstore.Ending{Cause: "objection"}); err == nil {
		t.Error("KindWork objection without next_actor/evidence should fail")
	}
	if err := ValidateEnding(graphstore.KindWork, graphstore.Ending{Cause: "pass"}); err == nil {
		t.Error("KindWork pass should fail")
	}
	for _, cause := range []string{"pass", "fail"} {
		if err := ValidateEnding(graphstore.KindCommand, graphstore.Ending{Cause: cause}); err != nil {
			t.Errorf("KindCommand %s: %v", cause, err)
		}
	}
	if err := ValidateEnding(graphstore.KindCommand, graphstore.Ending{Cause: "submitted"}); err == nil {
		t.Error("KindCommand submitted should fail")
	}
}

func TestFromStructuredInput(t *testing.T) {
	exit0 := 0
	exit1 := 1
	exit2 := 2

	t.Run("structured stated ending submitted", func(t *testing.T) {
		e, src, ok := FromStructuredInput(StructuredInput{
			Record: run.Record{
				State:        run.StateExited,
				EndCause:     run.EndNormalExit,
				ExitCode:     &exit0,
				StatedEnding: &run.StatedEnding{Cause: "submitted", Source: "tool:land"},
			},
		})
		if !ok || e.Cause != "submitted" || src != "tool:land" {
			t.Fatalf("got (%+v, %q, %v)", e, src, ok)
		}
	})

	t.Run("objection requires next actor and evidence", func(t *testing.T) {
		e, _, ok := FromStructuredInput(StructuredInput{
			Record: run.Record{
				State:        run.StateExited,
				EndCause:     run.EndNormalExit,
				ExitCode:     &exit0,
				StatedEnding: &run.StatedEnding{Cause: "objection", NextActor: "owner", Source: "tool:obstacle"},
			},
		})
		if !ok || e.Cause != "missing-output" {
			t.Fatalf("incomplete objection got (%+v, %v), want missing-output", e, ok)
		}

		valid, _, ok := FromStructuredInput(StructuredInput{
			Record: run.Record{
				State:        run.StateExited,
				EndCause:     run.EndNormalExit,
				ExitCode:     &exit0,
				StatedEnding: &run.StatedEnding{Cause: "objection", NextActor: "owner", Evidence: "#OQ-1", Source: "tool:obstacle"},
			},
		})
		if !ok || valid.Cause != "objection" || valid.NextActor != "owner" || valid.Evidence != "#OQ-1" {
			t.Fatalf("valid objection got (%+v, %v)", valid, ok)
		}
	})

	t.Run("backend-closed missing-output refused-by-check", func(t *testing.T) {
		bc, _, ok := FromStructuredInput(StructuredInput{
			Record: run.Record{State: run.StateExited, EndCause: run.EndProviderError, ProviderError: "quota", ExitCode: &exit1},
		})
		if !ok || bc.Cause != "backend-closed" {
			t.Fatalf("backend-closed got %+v", bc)
		}

		mo, _, ok := FromStructuredInput(StructuredInput{
			Record: run.Record{State: run.StateExited, EndCause: run.EndNormalExit, ExitCode: &exit0},
		})
		if !ok || mo.Cause != "missing-output" {
			t.Fatalf("silent exit got %+v", mo)
		}

		rc, _, ok := FromStructuredInput(StructuredInput{
			Record:       run.Record{State: run.StateExited, EndCause: run.EndNormalExit, ExitCode: &exit2},
			CheckRefusal: "protected path modified",
		})
		if !ok || rc.Cause != "refused-by-check" {
			t.Fatalf("refused-by-check got %+v", rc)
		}
	})

	t.Run("exceptions produce no ending", func(t *testing.T) {
		for _, tc := range []run.Record{
			{State: run.StateExited, EndCause: run.EndSignal, Signal: "SIGTERM"},
			{State: run.StateExited, EndCause: run.EndLeaseReclaimed},
			{State: run.StateTimedOut, EndCause: run.EndTimeLimit},
			{State: run.StateExited, EndCause: run.EndBudgetExhausted},
			{State: run.StateExited, EndCause: run.EndSettledIdle},
			{State: run.StateExited, EndCause: run.EndRepeatingCall},
		} {
			if _, _, ok := FromStructuredInput(StructuredInput{Record: tc}); ok {
				t.Errorf("exception %+v should not produce an ending", tc)
			}
		}
	})
}

func TestClassifyNodeOutcome(t *testing.T) {
	cases := []struct {
		outcome string
		want    string
	}{
		{"running", "running"},
		{"skipped", "skipped"},
		{"passed", "passed"},
		{"handled-fail", "passed"},
		{"failed", "failed"},
		{"evaluated-fail", "failed"},
		{"blocked", "failed"},
		{"refused", "failed"},
		{"fault", "failed"},
		{"repeating-call", "failed"},
		{"superseded", "failed"},
		{"interrupted", "failed"},
		{"", "failed"},
	}
	for _, tc := range cases {
		if got := ClassifyNodeOutcome(tc.outcome); got != tc.want {
			t.Errorf("ClassifyNodeOutcome(%q) = %q, want %q", tc.outcome, got, tc.want)
		}
	}
}

func TestIsExceptionRunBudgetExhausted(t *testing.T) {
	kind, obs, ok := IsExceptionRun(run.Record{State: run.StateExited, EndCause: run.EndBudgetExhausted})
	if !ok || kind != ExceptionStalled || obs != run.EndBudgetExhausted {
		t.Fatalf("IsExceptionRun(EndBudgetExhausted) = (%q, %q, %v), want (%q, %q, true)", kind, obs, ok, ExceptionStalled, run.EndBudgetExhausted)
	}
}

func TestProviderTimeoutExceptionClassification(t *testing.T) {
	exit1 := 1
	timeoutMsgs := []string{
		"request timeout: response headers timed out",
		"request body timeout",
		"request body timeout: modelTimeoutException",
		"UND_ERR_BODY_TIMEOUT",
		"Bedrock stream idle timeout",
		"upstream gateway timeout (504)",
		"Provider stream timed out: no data for 60000ms (streamIdleTimeoutMs)",
	}
	for _, msg := range timeoutMsgs {
		if !IsProviderTimeoutError(msg) {
			t.Errorf("IsProviderTimeoutError(%q) = false, want true", msg)
		}
		rec := run.Record{
			State:         run.StateExited,
			EndCause:      run.EndProviderError,
			ProviderError: msg,
			ExitCode:      &exit1,
		}
		if detail, ok := IsProviderTimeoutRun(rec); !ok || detail != msg {
			t.Errorf("IsProviderTimeoutRun(%q) = (%q, %v), want (%q, true)", msg, detail, ok, msg)
		}
		kind, obs, ok := IsExceptionRun(rec)
		if !ok || kind != ExceptionStalled || obs != "provider-timeout: "+msg {
			t.Errorf("IsExceptionRun(%q) = (%q, %q, %v), want (%q, %q, true)", msg, kind, obs, ok, ExceptionStalled, "provider-timeout: "+msg)
		}
		if _, _, hasEnding := FromStructuredInput(StructuredInput{Record: rec}); hasEnding {
			t.Errorf("FromStructuredInput(%q) returned an ending, want stalled exception", msg)
		}
	}

	// Non-timeout provider errors remain backend-closed endings, not stalled exceptions.
	for _, msg := range []string{"quota", "rate limit", "github-copilot API error (400): invalid_request_body"} {
		if IsProviderTimeoutError(msg) {
			t.Errorf("IsProviderTimeoutError(%q) = true, want false", msg)
		}
		rec := run.Record{
			State:         run.StateExited,
			EndCause:      run.EndProviderError,
			ProviderError: msg,
			ExitCode:      &exit1,
		}
		if _, _, ok := IsExceptionRun(rec); ok {
			t.Errorf("IsExceptionRun(%q) = true, want false for non-timeout provider error", msg)
		}
		ending, src, ok := FromStructuredInput(StructuredInput{Record: rec})
		if !ok || ending.Cause != "backend-closed" || src != "adapter:backend-closed" {
			t.Errorf("FromStructuredInput(%q) = (%+v, %q, %v), want backend-closed", msg, ending, src, ok)
		}
	}
}
