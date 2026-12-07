package fixerloop

import (
	"sync"
	"time"
)

// DefectProbeCooldown bounds how often the same defect command is re-probed on an
// unchanged trunk tip when it keeps failing.
const DefectProbeCooldown = 5 * time.Minute

// DefectProbeState tracks the last trunk tip and timestamp probed per defect item.
type DefectProbeState struct {
	mu     sync.Mutex
	byItem map[string]defectProbeRecord
}

type defectProbeRecord struct {
	tipSHA   string
	probedAt time.Time
}

// ShouldProbe reports whether defectID should be re-probed on tipSHA at now.
func (s *DefectProbeState) ShouldProbe(defectID, tipSHA string, now time.Time) bool {
	if s == nil || defectID == "" || tipSHA == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.byItem[defectID]
	if !ok {
		return true
	}
	if rec.tipSHA != tipSHA {
		return true
	}
	return now.Sub(rec.probedAt) >= DefectProbeCooldown
}

// Record records that defectID was probed on tipSHA at now.
func (s *DefectProbeState) Record(defectID, tipSHA string, now time.Time) {
	if s == nil || defectID == "" || tipSHA == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byItem == nil {
		s.byItem = map[string]defectProbeRecord{}
	}
	s.byItem[defectID] = defectProbeRecord{tipSHA: tipSHA, probedAt: now}
}
