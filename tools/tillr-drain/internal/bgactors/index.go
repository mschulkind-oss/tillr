package bgactors

import (
	"time"

	"github.com/mschulkind-oss/tillr/vantage"
)

// IndexSnapshot is the questions index the loop last read successfully, with the trunk
// commit it was read at and the moment the read finished. The scheduling pass plans with
// it and never runs the index command itself.
type IndexSnapshot struct {
	Questions *vantage.VantageQuestions
	TrunkSHA  string
	ReadAt    time.Time
}

// LastGoodIndex answers the last successfully read questions index, and whether one exists.
func (s *State) LastGoodIndex() (IndexSnapshot, bool) {
	s.cacheMu.RLock()
	defer s.cacheMu.RUnlock()
	return s.lastIndex, s.lastIndex.Questions != nil
}

// SetLastGoodIndex replaces the last good index. A snapshot without questions is ignored,
// so a failed read can never displace the index a pass is planning with.
func (s *State) SetLastGoodIndex(snap IndexSnapshot) {
	if snap.Questions == nil {
		return
	}
	s.cacheMu.Lock()
	s.lastIndex = snap
	s.cacheMu.Unlock()
}

// BeginIndexRefresh claims the single refresh slot. It answers false when a refresh is
// already running, so a hung refresh is never joined by a second one.
func (s *State) BeginIndexRefresh(now time.Time) bool {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if s.refreshing {
		return false
	}
	s.refreshing = true
	s.refreshSince = now
	return true
}

// EndIndexRefresh releases the refresh slot.
func (s *State) EndIndexRefresh() {
	s.cacheMu.Lock()
	s.refreshing = false
	s.cacheMu.Unlock()
}

// IndexRefreshSince answers when the running refresh started, and whether one is running.
func (s *State) IndexRefreshSince() (time.Time, bool) {
	s.cacheMu.RLock()
	defer s.cacheMu.RUnlock()
	return s.refreshSince, s.refreshing
}
