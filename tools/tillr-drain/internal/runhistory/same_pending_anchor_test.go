package runhistory

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// TestSamePendingAnchorComparesObjectIdentity pins D-RHV2: an anchor matches its stored event only
// when Seq, At, Kind, Payload, ObjectType and ObjectID all agree, and a nil ObjectID matches only
// a stored NULL.
func TestSamePendingAnchorComparesObjectIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	at := time.UnixMilli(1_800_000_000_000).UTC()
	id := "run-anchor-1"
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Append(event.Event{Kind: CandidateCarriedKind, ObjectType: "run", ObjectID: &id, Payload: []byte(`{"a":1}`), At: at}); err != nil {
			return err
		}
		_, err := tx.Append(event.Event{Kind: CandidateCarriedKind, ObjectType: "run", ObjectID: nil, Payload: []byte(`{"a":2}`), At: at})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		events, err := r.Events(0)
		if err != nil {
			return err
		}
		if len(events) != 2 {
			t.Fatalf("stored %d events, want 2", len(events))
		}
		withID, nullID := events[0], events[1]
		if same, err := SamePendingAnchor(r, withID); err != nil || !same {
			t.Fatalf("exact anchor with id: same=%v err=%v", same, err)
		}
		if same, err := SamePendingAnchor(r, nullID); err != nil || !same {
			t.Fatalf("exact anchor with nil id: same=%v err=%v", same, err)
		}

		typeMismatch := withID
		typeMismatch.ObjectType = "item"
		if same, _ := SamePendingAnchor(r, typeMismatch); same {
			t.Fatal("ObjectType mismatch accepted")
		}

		otherID := "run-other"
		idMismatch := withID
		idMismatch.ObjectID = &otherID
		if same, _ := SamePendingAnchor(r, idMismatch); same {
			t.Fatal("ObjectID value mismatch accepted")
		}

		nilAgainstValue := withID
		nilAgainstValue.ObjectID = nil
		if same, _ := SamePendingAnchor(r, nilAgainstValue); same {
			t.Fatal("nil ObjectID anchor matched a stored value")
		}

		valueAgainstNull := nullID
		valueAgainstNull.ObjectID = &id
		if same, _ := SamePendingAnchor(r, valueAgainstNull); same {
			t.Fatal("ObjectID value anchor matched a stored NULL")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
