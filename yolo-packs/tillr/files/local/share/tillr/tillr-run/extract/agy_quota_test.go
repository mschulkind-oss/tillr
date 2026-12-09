package extract

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestAgyDialectParsesQuotaResetWindow(t *testing.T) {
	fixedNow := time.Unix(1796678000, 0).UTC()
	prev := agyNow
	agyNow = func() time.Time { return fixedNow }
	t.Cleanup(func() { agyNow = prev })

	stream := `{"conversation_id":"c40bf139-7125-402d-a44a-e5c230445fc3","status":"ERROR","response":"","error":"Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 4h38m44s.","usage":{"input_tokens":0,"output_tokens":0,"thinking_tokens":0,"cache_read_tokens":0}}`
	var stderr bytes.Buffer
	res := AgyDialect(stream, &stderr)
	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr on quota error: %q", stderr.String())
	}
	if res.Window == nil {
		t.Fatal("Window = nil, want rejected rate limit window")
	}
	if res.Window.Status != "rejected" {
		t.Fatalf("Window.Status = %q, want rejected", res.Window.Status)
	}
	if res.Window.RateLimitType != "five_hour" {
		t.Fatalf("Window.RateLimitType = %q, want five_hour", res.Window.RateLimitType)
	}
	if res.Window.Utilization == nil || *res.Window.Utilization != 1.0 {
		t.Fatalf("Window.Utilization = %v, want 1.0", res.Window.Utilization)
	}
	wantReset := float64(fixedNow.Add(4*time.Hour + 38*time.Minute + 44*time.Second).Unix())
	if got, ok := res.Window.ResetsAt.(float64); !ok || got != wantReset {
		t.Fatalf("Window.ResetsAt = %#v, want %v", res.Window.ResetsAt, wantReset)
	}

	report, _ := Render(RenderInput{
		Backend:     "agy-designer",
		ExitCode:    "3",
		StreamLines: 1,
		Events:      res.Events,
		Unparseable: res.Unparseable,
		Tokens:      res.Tokens,
		Text:        res.Text,
		Window:      res.Window,
	})
	for _, want := range []string{
		"rate limit kind: five_hour\n",
		"fraction: 1\n",
		"status: rejected\n",
		"reset: 1796694724\n",
	} {
		if !strings.Contains(report, want) {
			t.Fatalf("report missing %q:\n%s", want, report)
		}
	}
}

func TestAgyDialectIgnoresNonQuotaErrors(t *testing.T) {
	stream := `{"conversation_id":"abc","status":"ERROR","response":"","error":"connection reset by peer"}`
	var stderr bytes.Buffer
	res := AgyDialect(stream, &stderr)
	if res.Window != nil {
		t.Fatalf("Window = %+v, want nil for non-quota error", res.Window)
	}
}
