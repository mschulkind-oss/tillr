package claude

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAwaitLandingResponseIgnoresEarlierCall(t *testing.T) {
	durable := t.TempDir()
	writeBlockingTestRecord(t, durable, LandingOfferFile, map[string]any{"call_id": "C2"})
	writeBlockingTestRecord(t, durable, LandingAnswerFile, map[string]any{
		"call_id": "C1",
		"kind":    "gate",
		"text":    "old refusal",
	})
	if !IsBlockingCallPending(durable) {
		t.Fatal("C2 offer must remain pending after a terminal record for C1")
	}
	if response, ready, err := landingResponse(durable, "C2"); err != nil || ready || response != (LandingResponse{}) {
		t.Fatalf("landingResponse(C2) = (%+v, %v, %v), want not ready", response, ready, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	result := make(chan struct {
		response LandingResponse
		err      error
	}, 1)
	release := make(chan struct{})
	go func() {
		<-release
		response, err := AwaitLandingResponse(ctx, durable, "C2", time.Millisecond)
		result <- struct {
			response LandingResponse
			err      error
		}{response: response, err: err}
	}()
	close(release)
	writeBlockingTestRecord(t, durable, LandingAnswerFile, map[string]any{
		"call_id": "C2",
		"kind":    "surfaced",
		"text":    "surface recorded",
	})

	got := <-result
	if got.err != nil {
		t.Fatalf("AwaitLandingResponse(C2): %v", got.err)
	}
	if got.response.Outcome != LandingResponseAnswer || got.response.CallID != "C2" {
		t.Fatalf("response = %+v, want C2 answer", got.response)
	}
	if got.response.IsError {
		t.Fatal("surfaced answer must not be an MCP error")
	}
	if IsBlockingCallPending(durable) {
		t.Fatal("matching C2 answer must close the pending predicate")
	}
}

func TestAwaitLandingResponseIsErrorByAnswerKind(t *testing.T) {
	for _, tc := range []struct {
		name    string
		kind    string
		isError bool
	}{
		{name: "surface work", kind: "surfaced", isError: false},
		{name: "gate refusal", kind: "gate", isError: true},
		{name: "judge refusal", kind: "judge", isError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			durable := t.TempDir()
			writeBlockingTestRecord(t, durable, LandingAnswerFile, map[string]any{
				"call_id": "C1",
				"kind":    tc.kind,
				"text":    "answer text",
			})
			got, err := AwaitLandingResponse(context.Background(), durable, "C1", time.Millisecond)
			if err != nil {
				t.Fatal(err)
			}
			if got.Outcome != LandingResponseAnswer || got.Text != "answer text" || got.IsError != tc.isError {
				t.Fatalf("response = %+v, want answer text with isError=%v", got, tc.isError)
			}
		})
	}
}

func TestAwaitLandingResponseAcceptsAnswerWithoutKind(t *testing.T) {
	durable := t.TempDir()
	writeBlockingTestRecord(t, durable, LandingAnswerFile, map[string]any{
		"call_id": "C1",
		"text":    "ANSWER: refused",
	})

	got, err := AwaitLandingResponse(context.Background(), durable, "C1", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if got.Outcome != LandingResponseAnswer || got.Text != "ANSWER: refused" || !got.IsError {
		t.Fatalf("response = %+v, want error answer without kind", got)
	}
}

func TestAwaitLandingResponseRejectsWhitespaceOnlyAnswer(t *testing.T) {
	durable := t.TempDir()
	writeBlockingTestRecord(t, durable, LandingAnswerFile, map[string]any{
		"call_id": "C1",
		"kind":    "surfaced",
		"text":    " \t\n ",
	})

	if _, _, err := landingResponse(durable, "C1"); err == nil {
		t.Fatal("whitespace-only answer text should be rejected")
	}
}

func TestAwaitLandingResponseIgnoresTransientPartialJSON(t *testing.T) {
	durable := t.TempDir()
	answerPath := filepath.Join(durable, LandingAnswerFile)
	if err := os.WriteFile(answerPath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if response, ready, err := landingResponse(durable, "C1"); err != nil || ready || response != (LandingResponse{}) {
		t.Fatalf("partial answer = (%+v, %v, %v), want not ready", response, ready, err)
	}

	writeBlockingTestRecord(t, durable, LandingSettledFile, map[string]any{
		"call_id": "C1",
		"outcome": "landed",
	})
	settled, err := AwaitLandingResponse(context.Background(), durable, "C1", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if settled.Outcome != LandingResponseSettled {
		t.Fatalf("response = %+v, want settlement despite partial answer", settled)
	}

	if err := os.Remove(filepath.Join(durable, LandingSettledFile)); err != nil {
		t.Fatal(err)
	}
	writeBlockingTestRecord(t, durable, LandingAnswerFile, map[string]any{
		"call_id": "C1",
		"kind":    "surfaced",
		"text":    "completed after retry",
	})
	answered, err := AwaitLandingResponse(context.Background(), durable, "C1", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if answered.Outcome != LandingResponseAnswer || answered.Text != "completed after retry" {
		t.Fatalf("response = %+v, want recovered answer", answered)
	}

	if err := os.WriteFile(answerPath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	base, cancel := context.WithCancel(context.Background())
	ctx := &controlledContext{
		Context: base,
		done:    make(chan struct{}),
		entered: make(chan struct{}),
		err:     context.Canceled,
	}
	result := make(chan error, 1)
	go func() {
		_, err := AwaitLandingResponse(ctx, durable, "C1", 5*time.Minute)
		result <- err
	}()
	<-ctx.entered
	close(ctx.done)
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("AwaitLandingResponse error = %v, want context.Canceled", err)
	}
	cancel()
}

func TestAwaitLandingResponseIgnoresNonObjectJSON(t *testing.T) {
	for _, raw := range []string{"null", "[]", `"text"`} {
		t.Run(raw, func(t *testing.T) {
			durable := t.TempDir()
			if err := os.WriteFile(filepath.Join(durable, LandingAnswerFile), []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			writeBlockingTestRecord(t, durable, LandingSettledFile, map[string]any{"call_id": "C1"})
			got, err := AwaitLandingResponse(context.Background(), durable, "C1", 5*time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if got.Outcome != LandingResponseSettled {
				t.Fatalf("response = %+v, want settlement", got)
			}
		})
	}
}

func TestAwaitLandingResponseSettled(t *testing.T) {
	durable := t.TempDir()
	writeBlockingTestRecord(t, durable, LandingSettledFile, map[string]any{
		"call_id": "C2",
		"outcome": "landed",
		"commit":  "abc123",
	})
	got, err := AwaitLandingResponse(context.Background(), durable, "C2", time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if got.Outcome != LandingResponseSettled || got.IsError || got.Text != "Landing settled." {
		t.Fatalf("response = %+v, want clean settlement", got)
	}
}

func TestIsBlockingCallPending(t *testing.T) {
	for _, tc := range []struct {
		name    string
		offer   map[string]any
		answer  map[string]any
		settled map[string]any
		want    bool
		noOffer bool
	}{
		{name: "missing offer", noOffer: true, want: false},
		{name: "offer without call id", offer: map[string]any{"tool": "land"}, want: false},
		{name: "open offer", offer: map[string]any{"call_id": "C2"}, want: true},
		{name: "stale answer", offer: map[string]any{"call_id": "C2"}, answer: map[string]any{"call_id": "C1"}, want: true},
		{name: "matching answer", offer: map[string]any{"call_id": "C2"}, answer: map[string]any{"call_id": "C2"}, want: false},
		{name: "matching settlement", offer: map[string]any{"call_id": "C2"}, settled: map[string]any{"call_id": "C2"}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			durable := t.TempDir()
			if !tc.noOffer {
				writeBlockingTestRecord(t, durable, LandingOfferFile, tc.offer)
			}
			if tc.answer != nil {
				writeBlockingTestRecord(t, durable, LandingAnswerFile, tc.answer)
			}
			if tc.settled != nil {
				writeBlockingTestRecord(t, durable, LandingSettledFile, tc.settled)
			}
			if got := IsBlockingCallPending(durable); got != tc.want {
				t.Fatalf("IsBlockingCallPending() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAwaitLandingResponseCancellationAndTimeout(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "cancellation", err: context.Canceled},
		{name: "timeout", err: context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, cancel := context.WithCancel(context.Background())
			ctx := &controlledContext{Context: base, done: make(chan struct{}), err: tc.err}
			durable := t.TempDir()
			result := make(chan error, 1)
			go func() {
				_, err := AwaitLandingResponse(ctx, durable, "C1", 5*time.Minute)
				result <- err
			}()
			close(ctx.done)
			if err := <-result; !errors.Is(err, tc.err) {
				t.Fatalf("AwaitLandingResponse error = %v, want %v", err, tc.err)
			}
			cancel()
		})
	}
}

// controlledContext closes deterministically so cancellation and timeout behavior can be
// tested without a short wall-clock deadline or a sleeping goroutine.
type controlledContext struct {
	context.Context
	done    chan struct{}
	entered chan struct{}
	err     error
}

func (c *controlledContext) Done() <-chan struct{} {
	if c.entered != nil {
		select {
		case <-c.entered:
		default:
			close(c.entered)
		}
	}
	return c.done
}
func (c *controlledContext) Err() error {
	select {
	case <-c.done:
		return c.err
	default:
		return nil
	}
}

func TestAwaitLandingResponseRejectsInvalidInput(t *testing.T) {
	if _, err := AwaitLandingResponse(context.Background(), t.TempDir(), "", time.Millisecond); err == nil {
		t.Fatal("missing call_id should fail")
	}
	if _, err := AwaitLandingResponse(context.Background(), t.TempDir(), "C1", 0); err == nil {
		t.Fatal("non-positive poll interval should fail")
	}
}

func writeBlockingTestRecord(t *testing.T, durable, name string, record map[string]any) {
	t.Helper()
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(durable, name)
	temp := path + ".tmp"
	if err := os.WriteFile(temp, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(temp, path); err != nil {
		t.Fatal(err)
	}
}
