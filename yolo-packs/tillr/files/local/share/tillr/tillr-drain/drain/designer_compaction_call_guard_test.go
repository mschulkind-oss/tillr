package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestDesignerCompactionSkipsWhileLandingCallHeld(t *testing.T) {
	const session = "11111111-1111-4111-8111-111111111111"
	steps := []struct {
		name  string
		kinds []string
		skip  bool
	}{
		{"open", nil, true},
		{"landed awaiting proof", []string{callLanded}, true},
		{"answered undelivered", []string{callAnswered}, true},
		{"delivered", []string{callAnswered, callDelivered}, false},
		{"closed", []string{callClosed}, false},
	}
	for _, tc := range steps {
		t.Run(tc.name, func(t *testing.T) {
			f, l, _ := commentFixture(t, "")
			number := 1
			server := stubReview(t, &number)
			defer server.Close()
			id := takeFixtureComment(t, f, server.URL)
			dir := t.TempDir()
			transcript := filepath.Join(dir, "session")
			marker := filepath.Join(dir, "invoked")
			writeForkFile(t, transcript, "{\"type\":\"session\"}\n")
			putDesigner(t, f, lastDesigner{Document: "docs/design/example.md", SessionID: session, RunID: "previous-run", Transcript: transcript})
			writeForkFile(t, filepath.Join(dir, "compact"), "#!/bin/sh\ntouch '"+marker+"'\necho '{\"tokens_before\":5,\"tokens_after\":2}'\n")
			os.Chmod(filepath.Join(dir, "compact"), 0755)
			req := run.Request{RunID: "compacting-run", ItemID: id, LaneID: "desk-example", Command: []string{filepath.Join(dir, "adapter")}}
			if err := os.MkdirAll(RunDir(f.root, req.RunID), 0755); err != nil {
				t.Fatal(err)
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if err := appendLandingCallEvent(tx, callOffered, "call-1", landingCall{landingOffer: landingOffer{CallID: "call-1"}, ItemID: id, SessionID: session}, l.cfg.Now()); err != nil {
					return err
				}
				for _, k := range tc.kinds {
					if err := appendLandingCallEvent(tx, k, "call-1", map[string]string{"call_id": "call-1"}, l.cfg.Now()); err != nil {
						return err
					}
				}
				return nil
			})
			decision := Decision{ItemID: id, LaneID: req.LaneID, DesignerSessionID: session, DesignerReason: "resumed-compacted", RunRequest: &req}
			j, err := l.ensureDesignerCompaction(context.Background(), decision)
			if tc.skip {
				if err != nil || j != nil {
					t.Fatalf("expected skip, got %v %v", j, err)
				}
				if _, e := os.Stat(marker); !os.IsNotExist(e) {
					t.Fatal("compaction ran while call held")
				}
				if err := l.compactDesigner(context.Background(), decision); err != nil {
					t.Fatal(err)
				}
				return
			}
			if _, e := os.Stat(marker); e != nil && err == nil {
				t.Fatal("compaction did not run")
			}
		})
	}
}
