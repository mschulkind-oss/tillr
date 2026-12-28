package readiness

import (
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr/store"
)

// CapacityPool is a disjoint count of worker, examination, and reservation slots.
// Occupied is their sum; no lease or gate is reported as a worker.
type CapacityPool struct {
	Workers   int `json:"workers"`
	Examining int `json:"examining"`
	Reserved  int `json:"reserved"`
	Occupied  int `json:"occupied"`
	Limit     int `json:"limit"`
}

// SetOccupied derives the total from the disjoint slot classes.
func (p *CapacityPool) SetOccupied() {
	p.Occupied = p.Workers + p.Examining + p.Reserved
}

// ProjectCapacity constructs the shared disjoint worker-capacity projection.
func ProjectCapacity(workers, examining, reserved, limit int) CapacityPool {
	pool := CapacityPool{Workers: workers, Examining: examining, Reserved: reserved, Limit: limit}
	pool.SetOccupied()
	return pool
}

// QueueBuckets returns the closed five-bucket queue projection with zeroes included.
func QueueBuckets() map[holdrules.Bucket]int {
	buckets := make(map[holdrules.Bucket]int, len(holdrules.Buckets))
	for _, bucket := range holdrules.Buckets {
		buckets[bucket] = 0
	}
	return buckets
}

// AddQueueBucket adds count to a queue bucket, ignoring values outside the closed vocabulary.
func AddQueueBucket(buckets map[holdrules.Bucket]int, bucket holdrules.Bucket, count int) {
	for _, known := range holdrules.Buckets {
		if bucket == known {
			buckets[bucket] += count
			return
		}
	}
}

// PastCutoffCount returns the queue rows outside the admitted set.
func PastCutoffCount(total, admitted int) int {
	return max(0, total-admitted)
}

// DispositionCacheStatus names the evidence quality of the cached queue projection.
func DispositionCacheStatus(r *store.Reader, now time.Time) (string, *int64, error) {
	p, err := ReadQueueDispositionSnapshot(r)
	if err != nil {
		return "missing", nil, err
	}
	if p == nil {
		return "missing", nil, nil
	}
	var ageMS *int64
	if p.ReadAtMS != 0 {
		age := now.Sub(time.UnixMilli(p.ReadAtMS)).Milliseconds()
		if age < 0 {
			age = 0
		}
		ageMS = &age
	}
	if !p.Complete {
		return "partial", ageMS, nil
	}
	if ageMS != nil && *ageMS > int64(5*time.Minute/time.Millisecond) {
		return "stale", ageMS, nil
	}
	current, err := QueueDispositionCurrent(r, max(p.InputSeq, p.CheckedThroughSeq))
	if err != nil {
		return "missing", ageMS, err
	}
	if current {
		return "current", ageMS, nil
	}
	return "cached", ageMS, nil
}
