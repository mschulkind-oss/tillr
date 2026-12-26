package readiness

import (
	"time"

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

// DispositionCacheStatus names the evidence quality of the cached queue projection.
func DispositionCacheStatus(r *store.Reader, now time.Time) (string, *int64, error) {
	p, err := ReadQueueDispositionSnapshot(r)
	if err != nil {
		return "missing", nil, err
	}
	if p == nil {
		return "missing", nil, nil
	}
	if !p.Complete {
		return "partial", nil, nil
	}
	var ageMS *int64
	if p.ReadAtMS != 0 {
		age := now.Sub(time.UnixMilli(p.ReadAtMS)).Milliseconds()
		if age < 0 {
			age = 0
		}
		ageMS = &age
		if age > int64(5*time.Minute/time.Millisecond) {
			return "stale", ageMS, nil
		}
	}
	current, err := QueueDispositionCurrent(r, p.InputSeq)
	if err != nil {
		return "missing", ageMS, err
	}
	if current {
		return "current", ageMS, nil
	}
	return "cached", ageMS, nil
}
