package drain

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// gatedReport is an operator report stream that blocks its first write until released,
// the way a stalled pipe does. It keeps everything written so a test can read it back.
type gatedReport struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	mu      sync.Mutex
	text    strings.Builder
}

func (g *gatedReport) Write(p []byte) (int, error) {
	g.once.Do(func() { close(g.entered) })
	<-g.release
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.text.Write(p)
}

func (g *gatedReport) String() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.text.String()
}

// A blocked operator report must not hold the store's write lock. releaseGeneratedTriage
// reports a closed triage conflict; with the report stream stalled, a competing control
// write has to commit promptly, and the report line still arrives once the stream drains.
func TestBlockedReportWriterDoesNotStallCompetingControlWrite(t *testing.T) {
	ctx := context.Background()
	f, l, fixer, _ := fixerRoutingFixture(t)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return item.RecordConflict(tx, item.Conflict{
			ConflictID: "triage-" + fixer + "-v1", ItemID: fixer, TriageVersion: "v1", Status: "owner", WaitingOn: "owner",
			BlockedCriteria: []string{},
			Text:            "Request has no repository-relative Markdown document under docs/ in its body reference; sync reads only that document scope. The owner must supply one or close the item.",
		}, l.cfg.Now().UTC())
	})
	gate := &gatedReport{entered: make(chan struct{}), release: make(chan struct{})}
	defer func() {
		select {
		case <-gate.release:
		default:
			close(gate.release)
		}
	}()
	l.cfg.Report = gate

	done := make(chan error, 1)
	go func() { done <- l.releaseGeneratedTriage(ctx) }()
	select {
	case <-gate.entered:
	case <-time.After(5 * time.Minute):
		t.Fatal("releaseGeneratedTriage never reached the report stream")
	}

	written := make(chan error, 1)
	go func() {
		s, err := store.Open(ctx, f.storePath, true)
		if err != nil {
			written <- err
			return
		}
		defer s.Close()
		written <- s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET body_ref=body_ref WHERE item_id=?`, fixer)
			return err
		})
	}()
	select {
	case err := <-written:
		if err != nil {
			t.Fatalf("competing control write: %v", err)
		}
	case <-time.After(5 * time.Minute):
		t.Fatal("competing control write stalled behind a blocked report writer")
	}

	close(gate.release)
	if err := <-done; err != nil {
		t.Fatalf("releaseGeneratedTriage: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		cs, err := item.ReadConflicts(r)
		if err != nil {
			return err
		}
		if cs[fixer].Status != "closed" {
			t.Fatalf("triage conflict not committed: %+v", cs[fixer])
		}
		return nil
	})
	if got := gate.String(); !strings.Contains(got, "triage conflict") || !strings.Contains(got, fixer) {
		t.Fatalf("report line missing after commit: %q", got)
	}
}
