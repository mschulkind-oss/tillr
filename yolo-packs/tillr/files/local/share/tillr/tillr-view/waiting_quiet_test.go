package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

type stubQuietQuestionSource struct{ err error }

func (s stubQuietQuestionSource) Document(string) (vantage.DocumentQuestions, error) {
	if s.err != nil {
		return vantage.DocumentQuestions{}, s.err
	}
	return vantage.DocumentQuestions{Present: false}, nil
}

func TestPrintWaitingCountsParkedSeparatelyAndRendersQuietStates(t *testing.T) {
	t.Run("parked excluded from owner-waiting and drain", func(t *testing.T) {
		rows := []waitingRow{
			{ItemID: "item-design-a", Class: "parked", Where: "queue", Why: "icebox", Mover: `owner; move "A" out of the Icebox in docs/tillr/roadmap.md`},
			{ItemID: "item-design-b", Class: "needs you", Where: "queue", Why: "question-open", Mover: "owner; answer docs/design/b.md#OQ-1"},
			{ItemID: "item-c", Class: "waits on work", Where: "queue", Why: "capacity", Mover: "drain; the next pass"},
		}
		for i := range rows {
			normalizeWaitingMover(&rows[i])
		}
		if rows[0].Mover != `owner; move "A" out of the Icebox in docs/tillr/roadmap.md` {
			t.Fatalf("normalizeWaitingMover rewrote parked icebox mover to %q", rows[0].Mover)
		}
		var out bytes.Buffer
		if err := printWaiting(&out, rows); err != nil {
			t.Fatal(err)
		}
		want := "summary: owner-waiting 1; parked 1; next [drain=1, design seat=0, operator=0]"
		if !strings.Contains(out.String(), want) {
			t.Fatalf("got:\n%s\nwant substring %q", out.String(), want)
		}
	})

	t.Run("quiet state: queue empty", func(t *testing.T) {
		var out bytes.Buffer
		quiet := waitingQuietState{
			Roadmaps: []string{"docs/tillr/roadmap.md"},
			SyncedAt: time.Date(2026, 12, 2, 17, 54, 0, 0, time.UTC),
		}
		if err := printWaitingWithQuiet(&out, nil, quiet); err != nil {
			t.Fatal(err)
		}
		got := out.String()
		if !strings.Contains(got, "queue empty: every design docs/tillr/roadmap.md routes is finished (synced 5:54 PM UTC). Nothing needs you.") ||
			!strings.Contains(got, "next: link a new design from docs/tillr/roadmap.md.") {
			t.Fatalf("queue empty output:\n%s", got)
		}
	})

	t.Run("quiet state: nothing draining, nothing needs you (parked)", func(t *testing.T) {
		rows := []waitingRow{
			{ItemID: "item-design-a", Class: "parked", Where: "queue", Why: "icebox", Mover: `owner; move "A" out of the Icebox in docs/tillr/roadmap.md`},
			{ItemID: "item-design-b", Class: "parked", Where: "queue", Why: "icebox", Mover: `owner; move "B" out of the Icebox in docs/tillr/roadmap.md`},
		}
		var out bytes.Buffer
		quiet := waitingQuietState{Roadmaps: []string{"docs/tillr/roadmap.md"}}
		if err := printWaitingWithQuiet(&out, rows, quiet); err != nil {
			t.Fatal(err)
		}
		got := out.String()
		if !strings.Contains(got, "summary: owner-waiting 0; parked 2; next [drain=0, design seat=0, operator=0]") ||
			!strings.Contains(got, "nothing draining, nothing needs you; 2 designs parked in the Icebox of docs/tillr/roadmap.md.") ||
			!strings.Contains(got, "next: move an entry out of the Icebox to start it.") {
			t.Fatalf("parked quiet output:\n%s", got)
		}
	})

	t.Run("quiet state: queue state unknown", func(t *testing.T) {
		var out bytes.Buffer
		quiet := waitingQuietState{IndexError: "uvx exited 1"}
		if err := printWaitingWithQuiet(&out, nil, quiet); err != nil {
			t.Fatal(err)
		}
		got := out.String()
		if !strings.Contains(got, "queue state unknown: the last sync could not read the planning index (uvx exited 1).") ||
			!strings.Contains(got, "next: tillr item sync") {
			t.Fatalf("unknown quiet output:\n%s", got)
		}
	})
}

func TestReadWaitingQuietStateFromStore(t *testing.T) {
	ctx := context.Background()
	storePath := t.TempDir() + "/state.db"
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(kind, object_type, object_id, actor, ts, payload) VALUES('item.sync', 'store', 'sync', 'test', '2026-12-02T17:54:00Z', '{"mirrored_roadmaps":["docs/tillr/roadmap.md"]}')`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var okState, errState waitingQuietState
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		okState = readWaitingQuietState(r, stubQuietQuestionSource{}, true)
		errState = readWaitingQuietState(r, stubQuietQuestionSource{err: errors.New("index missing")}, true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if len(okState.Roadmaps) != 1 || okState.Roadmaps[0] != "docs/tillr/roadmap.md" || okState.IndexError != "" {
		t.Fatalf("okState = %+v", okState)
	}
	if errState.IndexError != "index missing" {
		t.Fatalf("errState = %+v, want IndexError='index missing'", errState)
	}
}
