package readiness

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestDispositionCacheStatusFlagsStaleAndPartial(t *testing.T) {
	ctx := t.Context()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const readAt = int64(1_000)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE queue_disposition (singleton INTEGER PRIMARY KEY, payload TEXT NOT NULL)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO queue_disposition VALUES (1,?)`, `{"complete":true,"input_seq":0,"read_at_ms":1000,"items":{}}`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		now  time.Time
		want string
	}{
		{name: "current", now: time.UnixMilli(readAt), want: "current"},
		{name: "stale", now: time.UnixMilli(readAt).Add(5*time.Minute + time.Millisecond), want: "stale"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				got, _, err := DispositionCacheStatus(r, tc.now)
				if err != nil {
					return err
				}
				if got != tc.want {
					t.Fatalf("DispositionCacheStatus = %q, want %q", got, tc.want)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCapacityPoolOccupiedIsDisjointSum(t *testing.T) {
	pool := ProjectCapacity(2, 4, 1, 10)
	if pool.Occupied != 7 {
		t.Fatalf("occupied = %d, want workers + examining + reserved = 7", pool.Occupied)
	}
}

func TestQueueBucketsUseClosedFiveBucketProjection(t *testing.T) {
	buckets := QueueBuckets()
	AddQueueBucket(buckets, "ready", 2)
	AddQueueBucket(buckets, "waiting", 1)
	AddQueueBucket(buckets, "unknown", 9)
	if len(buckets) != 5 || buckets["ready"] != 2 || buckets["waiting"] != 1 || buckets["faulted"] != 0 {
		t.Fatalf("queue buckets = %v, want the five canonical buckets with unknown values ignored", buckets)
	}
	if got := PastCutoffCount(7, 4); got != 3 {
		t.Fatalf("past-cutoff = %d, want 3", got)
	}
}
