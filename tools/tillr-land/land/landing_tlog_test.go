package land

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr/tlog"
)

type landFakeSink struct {
	mu      sync.Mutex
	records []string
}

func (f *landFakeSink) sink(b []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records = append(f.records, string(b))
	return nil
}

func (f *landFakeSink) joined() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.records, "\n")
}

// A landing that is refused before any git work still ends its land.apply span, with the
// error's kind, so a refused landing reads as a span in the log.
func TestLandEmitsApplySpanWhenEnabled(t *testing.T) {
	sink := &landFakeSink{}
	closeLog, err := tlog.Init(tlog.Config{Levels: "land.apply=trace,land.decision=trace,land.phase=trace,land.result=trace", Sink: sink.sink})
	if err != nil {
		t.Fatal(err)
	}
	defer closeLog()
	if _, err := Land(context.Background(), nil, &Trunk{}, LandingRequest{ItemID: "item-1", RunID: "run-1"}); err == nil {
		t.Fatal("empty landing request was accepted")
	}
	closeLog()
	out := sink.joined()
	for _, needle := range []string{
		`"module":"land.apply","msg":"span.start","op":"land"`,
		`"module":"land.apply","msg":"span.end","op":"land","outcome":"error"`,
		`"item_id":"item-1"`,
		`"run_id":"run-1"`,
		`"dur_ms":`,
	} {
		if !strings.Contains(out, needle) {
			t.Errorf("tlog output missing %s:\n%s", needle, out)
		}
	}
}

// With land.apply off, the refused landing reaches no sink and returns the same error.
func TestLandEmitsNothingWhenTlogDisabled(t *testing.T) {
	// An inherited TILLR_LOG would enable records the Levels below turn off.
	t.Setenv("TILLR_LOG", "")
	sink := &landFakeSink{}
	closeLog, err := tlog.Init(tlog.Config{Levels: "", Sink: sink.sink})
	if err != nil {
		t.Fatal(err)
	}
	defer closeLog()
	if _, err := Land(context.Background(), nil, &Trunk{}, LandingRequest{}); err == nil {
		t.Fatal("empty landing request was accepted")
	}
	closeLog()
	if got := sink.joined(); got != "" {
		t.Fatalf("disabled tlog wrote records: %s", got)
	}
}
