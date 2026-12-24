package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

const (
	epochOneToOne   = `[{"backend":"builder-a","share":1},{"backend":"builder-b","share":1}]`
	epochThreeToOne = `[{"backend":"builder-a","share":3},{"backend":"builder-b","share":1}]`
	epochDesign     = `[{"backend":"designer-a","share":1},{"backend":"designer-b","share":1}]`
)

// epochPolicy builds a policy whose build and design seats use the given share lists (D-LD7).
func epochPolicy(t *testing.T, build, design string) Policy {
	t.Helper()
	doc := `{
	  "default_backend": "builder-a",
	  "seats": {"build": ` + build + `, "design": ` + design + `},
	  "backends": {
	    "builder-a": {"adapter": "/adapter/a", "model": "model-x"},
	    "builder-b": {"adapter": "/adapter/b", "model": "model-y"},
	    "designer-a": {"adapter": "/adapter/a", "model": "model-z"},
	    "designer-b": {"adapter": "/adapter/b", "model": "model-w"}
	  }
	}`
	var p Policy
	if err := json.Unmarshal([]byte(doc), &p); err != nil {
		t.Fatal(err)
	}
	if err := p.Check(); err != nil {
		t.Fatal(err)
	}
	return p
}

var epochClaimSeq atomic.Int64

// epochDispatch dispatches n claims on seat under p, records each one, and returns
// how many went to each backend.
func epochDispatch(t *testing.T, s *store.Store, p *Policy, seat string, n int) map[string]int {
	t.Helper()
	ctx := context.Background()
	counts := map[string]int{}
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("%s-%d", seat, epochClaimSeq.Add(1))
		err := s.WriteTx(ctx, func(tx *store.Tx) error {
			d := Decision{DecisionID: id, ItemID: "item-" + id, Seat: seat, Action: ActionDispatch, Reason: ReasonReady, SelectSeat: true, RunRequest: p.Request("item-"+id, "lane", "run-"+id, "builder-a")}
			ok, err := selectSeatDispatch(tx, &d, p, map[string]bool{}, time.Now())
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("no open backend for seat %s", seat)
			}
			counts[d.RunRequest.Backend]++
			return recordPassDecision(tx, d, time.Now())
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return counts
}

// epochRow reads seat_share_epochs for seat; ok is false when no row exists.
func epochRow(t *testing.T, s *store.Store, seat string) (since int64, shares string, ok bool) {
	t.Helper()
	err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		err := r.QueryRow(`SELECT since_seq, shares_json FROM seat_share_epochs WHERE seat=?`, seat).Scan(&since, &shares)
		if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, "", false
		}
		t.Fatal(err)
	}
	return since, shares, true
}

// epochNextOrdinal is the ordinal the next dispatch would take. Ordinals are not
// contiguous per claim (an ignored duplicate insert still advances them), so tests
// read the change point from the store rather than counting rows.
func epochNextOrdinal(t *testing.T, s *store.Store) int64 {
	t.Helper()
	var next int64
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT COALESCE(MAX(ordinal),0)+1 FROM seat_dispatches`).Scan(&next)
	}); err != nil {
		t.Fatal(err)
	}
	return next
}

func epochHistoryLen(t *testing.T, s *store.Store) int {
	t.Helper()
	var n int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM seat_dispatches`).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func openEpochStore(t *testing.T, path string, create bool) *store.Store {
	t.Helper()
	var s *store.Store
	var err error
	if create {
		s, err = store.InitFixture(context.Background(), path)
	} else {
		s, err = store.Open(context.Background(), path, true)
	}
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestSeatShareEpochFirstRecordedMap: the first map a seat is seen with has no
// change to count from, so it starts at the beginning of history and records its map.
func TestSeatShareEpochFirstRecordedMap(t *testing.T) {
	t.Parallel()
	path := filepath.Join(scratchUnderDurable(t), "epoch-first.sqlite3")
	s := openEpochStore(t, path, true)
	defer s.Close()
	p := epochPolicy(t, epochOneToOne, epochDesign)

	if _, _, ok := epochRow(t, s, "build"); ok {
		t.Fatal("epoch row exists before any build dispatch")
	}
	counts := epochDispatch(t, s, &p, "build", 4)
	if counts["builder-a"] != 2 || counts["builder-b"] != 2 {
		t.Fatalf("first map counts: %v", counts)
	}
	since, shares, ok := epochRow(t, s, "build")
	if !ok {
		t.Fatal("no epoch row after first build dispatch")
	}
	if since != 0 {
		t.Fatalf("first map since_seq = %d, want 0 (whole history)", since)
	}
	if want := `{"builder-a":0.5,"builder-b":0.5}`; shares != want {
		t.Fatalf("shares_json = %s, want %s", shares, want)
	}
	if n := epochHistoryLen(t, s); n != 4 {
		t.Fatalf("dispatch history = %d, want 4", n)
	}
}

// TestSeatShareEpochChangedRatioOnLongHistory: after a ratio change, the deficit
// counts only dispatches from the change, so 3:1 applies at once; the 200 earlier
// dispatches stay recorded.
func TestSeatShareEpochChangedRatioOnLongHistory(t *testing.T) {
	t.Parallel()
	path := filepath.Join(scratchUnderDurable(t), "epoch-changed.sqlite3")
	s := openEpochStore(t, path, true)
	defer s.Close()

	before := epochPolicy(t, epochOneToOne, epochDesign)
	if counts := epochDispatch(t, s, &before, "build", 200); counts["builder-a"] != 100 {
		t.Fatalf("long 1:1 history counts: %v", counts)
	}

	changeAt := epochNextOrdinal(t, s)
	after := epochPolicy(t, epochThreeToOne, epochDesign)
	counts := epochDispatch(t, s, &after, "build", 40)
	if counts["builder-a"] != 30 || counts["builder-b"] != 10 {
		t.Fatalf("counts after 3:1 change = %v, want builder-a 30 and builder-b 10", counts)
	}
	since, _, ok := epochRow(t, s, "build")
	if !ok || since != changeAt {
		t.Fatalf("epoch after change = (%d, %v), want since_seq %d", since, ok, changeAt)
	}
	if n := epochHistoryLen(t, s); n != 240 {
		t.Fatalf("dispatch history = %d, want 240 (no deletion)", n)
	}
}

// TestSeatShareEpochUnchangedMapAcrossRestart: an unchanged map keeps its point
// across a restart, including a change made before the restart.
func TestSeatShareEpochUnchangedMapAcrossRestart(t *testing.T) {
	t.Parallel()
	path := filepath.Join(scratchUnderDurable(t), "epoch-restart.sqlite3")
	s := openEpochStore(t, path, true)

	p := epochPolicy(t, epochOneToOne, epochDesign)
	epochDispatch(t, s, &p, "build", 20)
	changeAt := epochNextOrdinal(t, s)
	p = epochPolicy(t, epochThreeToOne, epochDesign)
	epochDispatch(t, s, &p, "build", 20)
	since, _, _ := epochRow(t, s, "build")
	if since != changeAt {
		t.Fatalf("epoch after change = %d, want %d", since, changeAt)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s = openEpochStore(t, path, false)
	defer s.Close()
	p = epochPolicy(t, epochThreeToOne, epochDesign)
	counts := epochDispatch(t, s, &p, "build", 20)
	if counts["builder-a"] != 15 || counts["builder-b"] != 5 {
		t.Fatalf("counts after restart = %v, want builder-a 15 and builder-b 5", counts)
	}
	if after, _, _ := epochRow(t, s, "build"); after != changeAt {
		t.Fatalf("epoch after restart with unchanged map = %d, want %d", after, changeAt)
	}
	if n := epochHistoryLen(t, s); n != 60 {
		t.Fatalf("dispatch history = %d, want 60", n)
	}
}

// TestSeatShareEpochSeatsHaveSeparatePoints: changing one seat's map moves only
// that seat's point.
func TestSeatShareEpochSeatsHaveSeparatePoints(t *testing.T) {
	t.Parallel()
	path := filepath.Join(scratchUnderDurable(t), "epoch-seats.sqlite3")
	s := openEpochStore(t, path, true)
	defer s.Close()

	p := epochPolicy(t, epochOneToOne, epochDesign)
	epochDispatch(t, s, &p, "design", 20)
	epochDispatch(t, s, &p, "build", 20)

	changeAt := epochNextOrdinal(t, s)
	p = epochPolicy(t, epochThreeToOne, epochDesign)
	counts := epochDispatch(t, s, &p, "build", 20)
	if counts["builder-a"] != 15 || counts["builder-b"] != 5 {
		t.Fatalf("build counts after its change = %v, want builder-a 15 and builder-b 5", counts)
	}
	if since, _, _ := epochRow(t, s, "build"); since != changeAt {
		t.Fatalf("build epoch = %d, want %d", since, changeAt)
	}
	if since, shares, _ := epochRow(t, s, "design"); since != 0 || shares != `{"designer-a":0.5,"designer-b":0.5}` {
		t.Fatalf("design epoch = (%d, %s), want (0, unchanged 1:1)", since, shares)
	}
}
