package originwatch

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestGHPollerConditionalETagFlow(t *testing.T) {
	t.Parallel()

	fixedTime := time.Date(2026, 12, 13, 18, 0, 0, 0, time.UTC)
	var seenArgs [][]string
	responses := [][]byte{
		[]byte("HTTP/2.0 200 OK\r\nETag: \"etag-1\"\r\nContent-Type: application/json\r\n\r\n{\"sha\":\"sha-111\"}\n"),
		[]byte("HTTP/2.0 304 Not Modified\r\nETag: \"etag-1\"\r\n\r\n"),
		[]byte("HTTP/2.0 200 OK\r\nETag: \"etag-1\"\r\n\r\n{\"sha\":\"sha-111\"}\n"),
		[]byte("HTTP/2.0 200 OK\r\nETag: \"etag-2\"\r\n\r\n{\"sha\":\"sha-222\"}\n"),
	}
	callIdx := 0

	poller := NewGHPoller("mschulkind", "tillr", "main")
	poller.Now = func() time.Time { return fixedTime }
	poller.Exec = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name != "gh" {
			return nil, fmt.Errorf("unexpected command %q", name)
		}
		seenArgs = append(seenArgs, append([]string(nil), args...))
		resp := responses[callIdx]
		callIdx++
		return resp, nil
	}

	// 1. First poll returns 200 and emits origin.pushed without If-None-Match.
	ev1, err := poller.Poll(context.Background())
	if err != nil {
		t.Fatalf("poll 1: %v", err)
	}
	if ev1 == nil || ev1.SHA != "sha-111" || ev1.ETag != "\"etag-1\"" || ev1.Kind != KindOriginPushed || ev1.Repo != "mschulkind/tillr" || ev1.Ref != "refs/heads/main" || !ev1.Timestamp.Equal(fixedTime) {
		t.Fatalf("unexpected event 1: %+v", ev1)
	}
	if strings.Contains(strings.Join(seenArgs[0], " "), "If-None-Match") {
		t.Fatalf("poll 1 should not send If-None-Match: %v", seenArgs[0])
	}

	// 2. Second poll sends If-None-Match and receives 304 -> (nil, nil).
	ev2, err := poller.Poll(context.Background())
	if err != nil {
		t.Fatalf("poll 2: %v", err)
	}
	if ev2 != nil {
		t.Fatalf("expected nil event on 304, got %+v", ev2)
	}
	if !strings.Contains(strings.Join(seenArgs[1], " "), "If-None-Match: \"etag-1\"") {
		t.Fatalf("poll 2 missing If-None-Match header: %v", seenArgs[1])
	}

	// 3. Third poll returns 200 with unchanged SHA -> (nil, nil).
	ev3, err := poller.Poll(context.Background())
	if err != nil {
		t.Fatalf("poll 3: %v", err)
	}
	if ev3 != nil {
		t.Fatalf("expected nil event on unchanged SHA, got %+v", ev3)
	}

	// 4. Fourth poll returns 200 with new SHA -> emits new event.
	ev4, err := poller.Poll(context.Background())
	if err != nil {
		t.Fatalf("poll 4: %v", err)
	}
	if ev4 == nil || ev4.SHA != "sha-222" || ev4.ETag != "\"etag-2\"" {
		t.Fatalf("unexpected event 4: %+v", ev4)
	}
}

func TestGHPollerSetLastSHASkipsInitialUnchangedTip(t *testing.T) {
	t.Parallel()

	var seenArgs [][]string
	responses := [][]byte{
		[]byte("HTTP/2.0 200 OK\r\nETag: \"etag-1\"\r\n\r\n{\"sha\":\"sha-111\"}\n"),
		[]byte("HTTP/2.0 304 Not Modified\r\nETag: \"etag-1\"\r\n\r\n"),
		[]byte("HTTP/2.0 200 OK\r\nETag: \"etag-2\"\r\n\r\n{\"sha\":\"sha-222\"}\n"),
	}
	callIdx := 0

	poller := NewGHPoller("mschulkind", "tillr", "main")
	poller.SetLastSHA("sha-111")
	poller.Exec = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		seenArgs = append(seenArgs, append([]string(nil), args...))
		resp := responses[callIdx]
		callIdx++
		return resp, nil
	}

	ev1, err := poller.Poll(context.Background())
	if err != nil {
		t.Fatalf("poll 1: %v", err)
	}
	if ev1 != nil {
		t.Fatalf("expected nil on unchanged seeded tip, got %+v", ev1)
	}

	ev2, err := poller.Poll(context.Background())
	if err != nil {
		t.Fatalf("poll 2: %v", err)
	}
	if ev2 != nil {
		t.Fatalf("expected nil on 304, got %+v", ev2)
	}
	if !strings.Contains(strings.Join(seenArgs[1], " "), "If-None-Match: \"etag-1\"") {
		t.Fatalf("poll 2 missing If-None-Match: %v", seenArgs[1])
	}

	ev3, err := poller.Poll(context.Background())
	if err != nil {
		t.Fatalf("poll 3: %v", err)
	}
	if ev3 == nil || ev3.SHA != "sha-222" {
		t.Fatalf("expected sha-222 event, got %+v", ev3)
	}
}

func TestGHPollerErrorsOnUnexpectedStatus(t *testing.T) {
	t.Parallel()

	poller := NewGHPoller("mschulkind", "tillr", "main")
	poller.Exec = func(_ context.Context, _ string, _ ...string) ([]byte, error) {
		return []byte("HTTP/2.0 500 Internal Server Error\r\n\r\n{}"), nil
	}

	if _, err := poller.Poll(context.Background()); err == nil {
		t.Fatal("expected error for 500 status")
	}
}

func TestAdapterWatcherStream(t *testing.T) {
	watcher := &AdapterWatcher{
		Command: os.Args[0],
		Args:    []string{"-test.run=TestOriginWatchHelperProcess", "--"},
		Source:  "fake-adapter",
	}
	t.Setenv("GO_WANT_ORIGINWATCH_HELPER", "1")

	var got []Event
	err := watcher.Stream(context.Background(), func(ev Event) error {
		got = append(got, ev)
		return nil
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 events, got %d: %+v", len(got), got)
	}
	if got[0].SHA != "abc123" || got[0].Source != "fake-adapter" {
		t.Fatalf("unexpected first event: %+v", got[0])
	}
	if got[1].SHA != "def456" || got[1].Source != "custom-source" {
		t.Fatalf("unexpected second event: %+v", got[1])
	}
}

// TestOriginWatchHelperProcess is a subprocess helper for TestAdapterWatcherStream.
func TestOriginWatchHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_ORIGINWATCH_HELPER") != "1" {
		return
	}
	fmt.Println(`{"kind":"origin.pushed","repo":"mschulkind/tillr","ref":"refs/heads/main","sha":"abc123"}`)
	fmt.Println("")
	fmt.Println(`{"kind":"origin.pushed","repo":"mschulkind/tillr","ref":"refs/heads/main","sha":"def456","source":"custom-source"}`)
	os.Exit(0)
}
