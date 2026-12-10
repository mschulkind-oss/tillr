package drain

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func fixtureRead(t *testing.T, f refusalLoopFixture, read func(*store.Reader) error) {
	t.Helper()
	s, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.ReadTx(context.Background(), read); err != nil {
		t.Fatal(err)
	}
}

func TestAutomaticCommentsOff(t *testing.T) {
	if testing.Short() {
		t.Skip("heavy multi-lane/integration stress test; run without -short")
	}
	f, l, _ := commentFixture(t, "")
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Write([]byte(`{"comments":[]}`))
	}))
	defer server.Close()
	l.cfg.VantageURL = server.URL
	for i := 0; i < 3; i++ {
		result := LoopResult{}
		if _, err := l.pass(context.Background(), &result); err != nil {
			t.Fatal(err)
		}
		if result.Dispatched != 0 {
			t.Fatalf("off dispatched: %+v", result)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("off made %d requests", calls.Load())
	}
	if _, err := os.Stat(filepath.Join(f.laneRoot, "desk-example")); !os.IsNotExist(err) {
		t.Fatalf("off created desk: %v", err)
	}
}

func TestDrainCommentPassesMakeZeroVantageHTTPRequests(t *testing.T) {
	f, l, _ := commentFixture(t, "")
	ctx := context.Background()
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		t.Errorf("unexpected HTTP request to Vantage: %s %s", r.Method, r.URL.String())
		w.WriteHeader(http.StatusGone)
	}))
	defer server.Close()

	l.cfg.VantageURL = server.URL
	l.cfg.VantageRepo = "fixture"
	l.cfg.Comments = &settings.Comments{
		VantageURL:   server.URL,
		Repo:         "fixture",
		Paths:        []string{"docs/design/"},
		QuietSeconds: 60,
		PollSeconds:  15,
	}

	var commentID string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		var err error
		commentID, err = item.TakeCommentsWithSource(ctx, tx, f.root, "docs/design/example.md", "vantage", []item.ReviewComment{
			{ID: "c-1", Comment: "Clarify this section.", CreatedAt: 100},
		}, time.Unix(200, 0).UTC())
		return err
	})
	if commentID == "" {
		t.Fatal("expected comment item id")
	}

	// Sync pass and scheduling pass must make zero HTTP requests to Vantage.
	var syncRes LoopResult
	if err := l.runSyncStep(ctx, &syncRes, false); err != nil {
		t.Fatalf("runSyncStep: %v", err)
	}
	stage := &commentReleaseStager{}
	l.cfg.Stage = stage
	var passRes LoopResult
	if _, err := l.pass(ctx, &passRes); err != nil {
		t.Fatalf("pass: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("expected 0 Vantage HTTP requests, got %d", calls.Load())
	}
}
