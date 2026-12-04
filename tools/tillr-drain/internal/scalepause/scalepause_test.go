package scalepause

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestIntentsAndAcknowledgementsRoundTrip(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	at := time.Now()
	if err := RequestPause(ctx, path, Express, at); err != nil {
		t.Fatal(err)
	}
	if err := Acknowledge(ctx, path, Ordinary, 4, at); err != nil {
		t.Fatal(err)
	}
	acks, intents, err := ReadAcks(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if !intents[Express] || intents[Ordinary] || acks[Ordinary].Value != 4 {
		t.Fatalf("acks=%v intents=%v", acks, intents)
	}
	w, err := store.Open(ctx, path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := w.WriteTx(ctx, func(tx *store.Tx) error { return ClearIntent(tx, Express) }); err != nil {
		t.Fatal(err)
	}
	if _, intents, _ = ReadAcks(ctx, path); len(intents) != 0 {
		t.Fatalf("intents after clear = %v", intents)
	}
	if err := Acknowledge(ctx, path, Ordinary, 4, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if acks, _, _ = ReadAcks(ctx, path); acks[Ordinary].AckedAt.UnixMilli() != at.UnixMilli() {
		t.Errorf("an unchanged value moved its acknowledgement time: %v", acks[Ordinary].AckedAt)
	}
}

func TestAMissingStoreReadsEmpty(t *testing.T) {
	acks, intents, err := ReadAcks(context.Background(), filepath.Join(t.TempDir(), "none.db"))
	if err != nil || len(acks) != 0 || len(intents) != 0 {
		t.Fatalf("missing store: %v %v %v", acks, intents, err)
	}
}
