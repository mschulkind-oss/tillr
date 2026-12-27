package loop

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr/tlog"
)

type loopLogSink struct {
	mu      sync.Mutex
	records []string
}

func (s *loopLogSink) sink(b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, string(b))
	return nil
}

func TestLogInvokePreservesTraceAndEmitsStep(t *testing.T) {
	sink := &loopLogSink{}
	closeLog, err := tlog.Init(tlog.Config{Levels: "loop.gate=trace,loop.step.result=trace,loop.decision=trace", Sink: sink.sink})
	if err != nil {
		t.Fatal(err)
	}
	defer closeLog()
	ctx, span := tlog.Start(context.Background(), tlog.LoopGate, tlog.Info, "test")
	step := Step{Argv: []string{"sh", "-c", "echo okay"}, Cwd: "/"}
	code, err := invoke(ctx, step, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{})
	span.End("ok")
	closeLog()
	if err != nil || code != ExitPass {
		t.Fatalf("invoke=%d err=%v", code, err)
	}
	out := strings.Join(sink.records, "\n")
	if !strings.Contains(out, `"module":"loop.step.result"`) || !strings.Contains(out, `"child_bin":"sh"`) {
		t.Fatalf("missing loop step log: %s", out)
	}
	if !strings.Contains(out, `"trace_id":`) {
		t.Fatalf("missing trace context: %s", out)
	}
}
