package main

import (
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/tlog"
)

type gateFakeSink struct {
	mu      sync.Mutex
	records []string
}

func (f *gateFakeSink) sink(b []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records = append(f.records, string(b))
	return nil
}

func (f *gateFakeSink) joined() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.records, "\n")
}

// A gate run that is refused before it runs anything still ends its gate.exec span with
// an error outcome, so the run is visible in the log.
func TestGateRunEmitsExecSpanWhenEnabled(t *testing.T) {
	sink := &gateFakeSink{}
	closeLog, err := tlog.Init(tlog.Config{Levels: "gate.exec=trace,gate.select=trace,gate.shard.result=trace,gate.verdict=trace", Sink: sink.sink})
	if err != nil {
		t.Fatal(err)
	}
	defer closeLog()
	if _, err := RunWith(record.Envelope{}, t.TempDir(), t.TempDir(), RunOptions{StallDetector: "no-such-detector"}); err == nil {
		t.Fatal("unknown stall detector was accepted")
	}
	closeLog()
	out := sink.joined()
	for _, needle := range []string{
		`"module":"gate.exec","msg":"span.start","op":"run"`,
		`"module":"gate.exec","msg":"span.end","op":"run","outcome":"error"`,
		`"dur_ms":`,
	} {
		if !strings.Contains(out, needle) {
			t.Errorf("tlog output missing %s:\n%s", needle, out)
		}
	}
}
