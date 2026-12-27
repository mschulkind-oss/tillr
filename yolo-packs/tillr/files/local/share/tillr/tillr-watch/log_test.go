package main

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr/tlog"
)

type watchLogSink struct {
	mu      sync.Mutex
	records []string
}

func (s *watchLogSink) sink(b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, string(b))
	return nil
}

func TestWatchLogStartupAndNoRawBody(t *testing.T) {
	sink := &watchLogSink{}
	closeLog, err := tlog.Init(tlog.Config{Levels: "watch.poll=trace,watch.rule=debug,watch.delivery=trace", Root: t.TempDir(), Binary: "tillr-watch", Sink: sink.sink})
	if err != nil {
		t.Fatal(err)
	}
	code := run(context.Background(), []string{"--help"}, &bytes.Buffer{}, &bytes.Buffer{})
	closeLog()
	if code != 0 {
		t.Fatalf("watch help code=%d", code)
	}
	out := strings.Join(sink.records, "\n")
	if strings.Contains(out, "raw-message-body") {
		t.Fatalf("raw payload leaked: %s", out)
	}
}
