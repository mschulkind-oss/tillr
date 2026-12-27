package run

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/tlog"
)

type runLogSink struct {
	mu      sync.Mutex
	records []string
}

func (s *runLogSink) sink(b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, string(b))
	return nil
}

func TestRouteLogOnRefusalWithoutPayloadLeak(t *testing.T) {
	sink := &runLogSink{}
	closeLog, err := tlog.Init(tlog.Config{Levels: "run.route=trace", Sink: sink.sink})
	if err != nil {
		t.Fatal(err)
	}
	defer closeLog()
	ctx, span := tlog.Start(context.Background(), tlog.RunAdapter, tlog.Info, "route-test")
	_, _ = Exec(ctx, &store.Store{}, Request{RunID: "run-log", ItemID: "item-log"}, ExecOptions{LaneRoot: t.TempDir()})
	span.End("ok")
	closeLog()
	out := strings.Join(sink.records, "\n")
	if !strings.Contains(out, `"module":"run.route"`) || !strings.Contains(out, `"run_id":"run-log"`) {
		t.Fatalf("missing route log: %s", out)
	}
	if strings.Contains(out, "raw-body-secret") {
		t.Fatalf("raw payload leaked: %s", out)
	}
}
