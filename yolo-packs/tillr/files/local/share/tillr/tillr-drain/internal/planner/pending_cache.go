package planner

import (
	"database/sql"
	"encoding/json"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/pendingprojection"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/stager"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

type pendingHistoryReadOnceKey struct{}

const (
	// defaultPendingHistoryPruneThreshold triggers pruning of ancient Done works
	// belonging to terminal items once ByRun exceeds this count.
	defaultPendingHistoryPruneThreshold = 512
	// defaultPendingHistoryKeepRecentDone retains at least this many most-recent
	// terminal Done works (by ClaimSeq) so in-flight post-landing checks and recent
	// outcome lookups still see them.
	defaultPendingHistoryKeepRecentDone = 256
)

var (
	pendingHistoryPruneThreshold atomic.Int64
	pendingHistoryKeepRecentDone atomic.Int64
)

func init() {
	pendingHistoryPruneThreshold.Store(defaultPendingHistoryPruneThreshold)
	pendingHistoryKeepRecentDone.Store(defaultPendingHistoryKeepRecentDone)
}

// SetPendingHistoryPruneThresholds overrides the terminal Done work pruning
// thresholds for tests, returning a restore function.
func SetPendingHistoryPruneThresholds(threshold, keepRecent int64) func() {
	prevThreshold := pendingHistoryPruneThreshold.Swap(threshold)
	prevKeep := pendingHistoryKeepRecentDone.Swap(keepRecent)
	return func() {
		pendingHistoryPruneThreshold.Store(prevThreshold)
		pendingHistoryKeepRecentDone.Store(prevKeep)
	}
}

func pruneTerminalDoneWorks(r *store.Reader, s *PendingHistoryState, cowShared bool) *PendingHistoryState {
	if r == nil || s == nil {
		return s
	}
	threshold := int(pendingHistoryPruneThreshold.Load())
	if threshold <= 0 || len(s.ByRun) <= threshold {
		return s
	}
	seen := map[*PendingWork]struct{}{}
	var candidates []*PendingWork
	itemIDs := make([]string, 0)
	seenItems := map[string]bool{}
	for _, w := range s.ByRun {
		if w == nil || !w.Done || w.Examining || w.ReopenedPausedJudge {
			continue
		}
		if _, ok := seen[w]; ok {
			continue
		}
		seen[w] = struct{}{}
		candidates = append(candidates, w)
		if id := w.Decision.ItemID; id != "" && !seenItems[id] {
			seenItems[id] = true
			itemIDs = append(itemIDs, id)
		}
	}
	if len(itemIDs) == 0 {
		return s
	}
	terminal := map[string]bool{}
	for start := 0; start < len(itemIDs); start += 500 {
		end := min(start+500, len(itemIDs))
		placeholders := strings.TrimSuffix(strings.Repeat("?,", end-start), ",")
		args := make([]any, 0, end-start)
		for _, id := range itemIDs[start:end] {
			args = append(args, id)
		}
		rows, err := r.Query(`SELECT item_id FROM items WHERE item_id IN (`+placeholders+`) AND state IN ('landed', 'closed', 'resolved-elsewhere', 'completed')`, args...)
		if err != nil {
			return s
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return s
			}
			terminal[id] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return s
		}
		rows.Close()
	}
	var evictable []*PendingWork
	for _, w := range candidates {
		if terminal[w.Decision.ItemID] {
			evictable = append(evictable, w)
		}
	}
	keepRecent := int(pendingHistoryKeepRecentDone.Load())
	if keepRecent < 0 {
		keepRecent = 0
	}
	if len(evictable) <= keepRecent {
		return s
	}
	sort.Slice(evictable, func(i, j int) bool {
		return evictable[i].ClaimSeq < evictable[j].ClaimSeq
	})
	dropList := evictable[:len(evictable)-keepRecent]
	dropSet := make(map[*PendingWork]struct{}, len(dropList))
	for _, w := range dropList {
		dropSet[w] = struct{}{}
	}

	out := s
	if cowShared {
		out = &PendingHistoryState{
			Works:              maps.Clone(s.Works),
			ByRun:              maps.Clone(s.ByRun),
			ByParent:           s.ByParent,
			Judged:             maps.Clone(s.Judged),
			Segments:           s.Segments,
			Discarded:          maps.Clone(s.Discarded),
			ClearedSettleFault: maps.Clone(s.ClearedSettleFault),
		}
	}
	for id, w := range out.Works {
		if _, drop := dropSet[w]; drop {
			delete(out.Works, id)
		}
	}
	for runID, w := range out.ByRun {
		if _, drop := dropSet[w]; drop {
			delete(out.ByRun, runID)
			delete(out.Judged, runID)
			delete(out.Discarded, runID)
			delete(out.ClearedSettleFault, runID)
		}
	}
	return out
}

type PendingHistoryCacheEntry struct {
	mu            sync.Mutex
	lastEventHead int64
	lastPending   int64
	anchor        event.Event
	state         *PendingHistoryState
	active        map[string]bool // items active when state was last extended
	EventsFolded  atomic.Int64
	Folds         atomic.Int64
}

var pendingHistoryCaches sync.Map // cleaned absolute store path -> *PendingHistoryCacheEntry

func PendingHistoryCacheFor(path string) *PendingHistoryCacheEntry {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	clean := filepath.Clean(path)
	// Store paths may reach the planner through both a real path and a symlink.
	// Keep one process-local checkpoint for both spellings when the database exists.
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		clean = resolved
	}
	entry, _ := pendingHistoryCaches.LoadOrStore(clean, &PendingHistoryCacheEntry{})
	return entry.(*PendingHistoryCacheEntry)
}

// ReadPendingHistoryStateCached returns an immutable snapshot of the folded pending
// history for r. Callers must not mutate the returned maps or *PendingWork entries.
// Within a single ReadTx, repeated calls reuse the ReadOnce value with zero queries.
// Across transactions on the same store path, the committed prefix is extended
// incrementally from seq > lastEventHead using copy-on-write on touched work records.
func ReadPendingHistoryStateCached(r *store.Reader) (*PendingHistoryState, error) {
	readOnly := runhistory.IsReadOnlyReader(r)
	if readOnly {
		v, err := r.ReadOnce(pendingHistoryReadOnceKey{}, func() (any, error) {
			return LoadPendingHistoryStateCached(r, true)
		})
		if err != nil {
			return nil, err
		}
		return v.(*PendingHistoryState), nil
	}
	return LoadPendingHistoryStateCached(r, false)
}

// ReadPendingHistoryStateIfCached returns the cached pending history state when an
// incremental snapshot already exists for r's store path, extending it from
// lastEventHead. On a cold store it returns ok=false so scoped callers can read
// only open items instead of scanning the full event log.
func ReadPendingHistoryStateIfCached(r *store.Reader) (*PendingHistoryState, bool, error) {
	path, err := runhistory.ReaderStorePath(r)
	if err != nil || path == "" {
		return nil, false, err
	}
	entry := PendingHistoryCacheFor(path)
	entry.mu.Lock()
	warm := entry.state != nil && entry.lastPending > 0
	entry.mu.Unlock()
	if !warm {
		return nil, false, nil
	}
	state, err := ReadPendingHistoryStateCached(r)
	if err != nil {
		return nil, false, err
	}
	return state, true, nil
}

func LoadPendingHistoryStateCached(r *store.Reader, readOnly bool) (*PendingHistoryState, error) {
	base, err := LoadFoldedPendingHistoryStateCached(r, readOnly)
	if err != nil {
		return nil, err
	}
	if reopenPausedJudgeUnreadableSnapshotFn != nil {
		state, _, err := reopenPausedJudgeUnreadableSnapshotFn(r, base, false)
		if err != nil {
			return nil, err
		}
		return state, nil
	}
	return base, nil
}

// reopenedItemsWithHistory returns item IDs that became active since the cached state
// was extended and have pending events that state may lack. A cold read omits closed
// items, so folding only new events would hide what the item did before it was closed.
func reopenedItemsWithHistory(r *store.Reader, before, now map[string]bool, through int64) ([]string, error) {
	var reopened []string
	for itemID := range now {
		if before[itemID] {
			continue
		}
		found, err := pendingprojection.HasHistory(r, itemID, through)
		if err != nil {
			return nil, err
		}
		if found {
			reopened = append(reopened, itemID)
		}
	}
	sort.Strings(reopened)
	return reopened, nil
}

func LoadFoldedPendingHistoryStateCached(r *store.Reader, readOnly bool) (*PendingHistoryState, error) {
	path, err := runhistory.ReaderStorePath(r)
	if err != nil {
		return nil, err
	}
	if path == "" {
		state := NewPendingHistoryState()
		if err := FoldPendingHistory(r, 0, state, nil); err != nil {
			return nil, err
		}
		return state, nil
	}
	entry := PendingHistoryCacheFor(path)
	entry.mu.Lock()
	lastEventHead := entry.lastEventHead
	lastPending := entry.lastPending
	anchor := entry.anchor
	cachedState := entry.state
	cachedActive := entry.active
	entry.mu.Unlock()

	eventHead, err := r.EventHeadSeq()
	if err != nil {
		return nil, err
	}
	replaced := false
	var active map[string]bool
	if cachedState != nil && lastPending > 0 && eventHead >= lastEventHead {
		if eventHead == lastEventHead {
			return cachedState, nil
		}
		pendingChanged, err := hasPendingHistoryEventsAfter(r, lastEventHead)
		if err != nil {
			return nil, err
		}
		if active, err = pendingprojection.ActiveItems(r); err != nil {
			return nil, err
		}
		reopenedIDs, err := reopenedItemsWithHistory(r, cachedActive, active, lastEventHead)
		if err != nil {
			return nil, err
		}
		if !pendingChanged && len(reopenedIDs) == 0 {
			if readOnly {
				entry.mu.Lock()
				if entry.state == cachedState && eventHead > entry.lastEventHead {
					entry.lastEventHead = eventHead
					entry.active = active
				}
				entry.mu.Unlock()
			}
			return cachedState, nil
		}
		same, err := runhistory.SamePendingAnchor(r, anchor)
		if err != nil {
			return nil, err
		}
		if same {
			nextState := cachedState
			cloned := false
			newAnchor := anchor
			newLastPending := lastPending
			if len(reopenedIDs) > 0 {
				reopenedEvents, err := readProjectedPendingEvents(r, reopenedIDs, nil)
				if err != nil {
					return nil, err
				}
				if len(reopenedEvents) > 0 {
					meta := PendingFoldMeta{COW: true}
					if err := FoldPendingHistoryWithMeta(r, 0, nextState, reopenedEvents, &meta); err != nil {
						return nil, err
					}
					nextState = meta.State
					cloned = true
				}
			}
			if pendingChanged {
				meta := PendingFoldMeta{COW: !cloned}
				if err := FoldPendingHistoryWithMeta(r, lastEventHead, nextState, nil, &meta); err != nil {
					return nil, err
				}
				if meta.Count > 0 {
					nextState = meta.State
					cloned = true
					newLastPending = meta.Last.Seq
					newAnchor = meta.Last
				}
			}
			if !cloned {
				if readOnly {
					entry.mu.Lock()
					if entry.state == cachedState && eventHead > entry.lastEventHead {
						entry.lastEventHead = eventHead
						entry.active = active
					}
					entry.mu.Unlock()
				}
				return cachedState, nil
			}
			nextState = pruneTerminalDoneWorks(r, nextState, false)
			if readOnly {
				entry.mu.Lock()
				if entry.state == cachedState || eventHead > entry.lastEventHead {
					entry.state = nextState
					entry.active = active
					entry.lastEventHead = eventHead
					entry.lastPending = newLastPending
					entry.anchor = newAnchor
				}
				entry.mu.Unlock()
			}
			return nextState, nil
		}
		replaced = true
	}

	if active == nil {
		if active, err = pendingprojection.ActiveItems(r); err != nil {
			return nil, err
		}
	}
	state := NewPendingHistoryState()
	meta := PendingFoldMeta{}
	if err := FoldPendingHistoryWithMeta(r, 0, state, nil, &meta); err != nil {
		return nil, err
	}
	state = pruneTerminalDoneWorks(r, state, false)
	if readOnly {
		entry.mu.Lock()
		if meta.Count > 0 && (replaced || entry.state == nil || eventHead > entry.lastEventHead) {
			entry.state = state
			entry.active = active
			entry.lastEventHead = eventHead
			entry.lastPending = meta.Last.Seq
			entry.anchor = meta.Last
		} else if replaced && meta.Count == 0 {
			entry.state = nil
			entry.active = nil
			entry.lastEventHead = 0
			entry.lastPending = 0
			entry.anchor = event.Event{}
		}
		entry.mu.Unlock()
	}
	return state, nil
}

// hasPendingHistoryEventsAfter is the cheap cache-key check used before any
// pending-history JSON is read or folded. Telemetry and other unrelated events
// may advance EventHeadSeq often, but cannot change the pending projection.
func hasPendingHistoryEventsAfter(r *store.Reader, seq int64) (bool, error) {
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(PendingHistoryKinds)), ",")
	args := make([]any, 0, len(PendingHistoryKinds)+1)
	args = append(args, seq)
	for _, kind := range PendingHistoryKinds {
		args = append(args, kind)
	}
	var found int
	err := r.QueryRow(`SELECT 1 FROM events WHERE seq > ? AND kind IN (`+placeholders+`) LIMIT 1`, args...).Scan(&found)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

// ClonePendingHistoryForDelta returns a shallow copy of prev with only the maps
// and *PendingWork entries that delta can mutate cloned, sharing untouched maps
// read-only so folding delta into the returned state leaves prev untouched for
// concurrent readers while minimizing per-delta allocations.
func ClonePendingHistoryForDelta(prev *PendingHistoryState, delta []event.Event) *PendingHistoryState {
	var (
		mutateWorks              bool
		mutateByRun              bool
		mutateByParent           bool
		mutateJudged             bool
		mutateSegments           bool
		mutateDiscarded          bool
		mutateClearedSettleFault bool
	)
	cloned := map[*PendingWork]*PendingWork{}
	cloneWork := func(w *PendingWork) {
		if w == nil {
			return
		}
		if _, ok := cloned[w]; ok {
			return
		}
		cp := CloneWorkValue(reflect.ValueOf(w)).Interface().(*PendingWork)
		cloned[w] = cp
		mutateWorks = true
		mutateByRun = true
		if w.ParentRunID != "" {
			mutateByParent = true
		}
	}
	for _, e := range delta {
		if e.ObjectID == nil {
			continue
		}
		switch e.Kind {
		case runhistory.DispatchStartedKind, flowgraph.NodeAdvancedKind, flowgraph.GraphChangedKind:
			// Creates a fresh PendingWork.
			mutateWorks = true
			mutateByRun = true
			mutateByParent = true
		case storelog.GateVerdictKind, storelog.LegacyGateVerdictKind:
			if e.ObjectType == "run" {
				mutateJudged = true
				if w := prev.ByRun[*e.ObjectID]; w != nil && w.GateStall != nil {
					cloneWork(w)
				}
			}
		case "land.landing":
			mutateJudged = true
			var landing struct {
				RunID string `json:"run_id"`
			}
			if json.Unmarshal(e.Payload, &landing) == nil && landing.RunID != "" {
				cloneWork(prev.ByRun[landing.RunID])
			}
		case run.ResumeKind:
			mutateSegments = true
			cloneWork(prev.ByRun[*e.ObjectID])
		case runhistory.ExaminationReleasedKind:
			cloneWork(prev.ByRun[*e.ObjectID])
			for _, w := range prev.ByParent[*e.ObjectID] {
				if prev.Works[w.Decision.ItemID] == w && w.Ready && w.ParentRunID == *e.ObjectID {
					cloneWork(w)
				}
			}
		case storelog.BoundaryCheckKind:
			var check storelog.BoundaryCheckPayload
			if json.Unmarshal(e.Payload, &check) == nil && !check.Clean {
				for _, ref := range check.Runs {
					cloneWork(prev.ByRun[ref.RunID])
				}
			}
		case CandidateDiscardedKind:
			mutateDiscarded = true
			cloneWork(prev.ByRun[*e.ObjectID])
		case runhistory.ItemFaultClearedKind:
			mutateClearedSettleFault = true
			var fault runhistory.ItemFault
			if json.Unmarshal(e.Payload, &fault) == nil {
				cloneWork(prev.ByRun[fault.RunID])
			}
		case stager.CandidateAssignedKind:
			mutateByParent = true
			cloneWork(prev.ByRun[*e.ObjectID])
		case runhistory.ExaminationDoneKind:
			mutateClearedSettleFault = true
			if w := prev.ByRun[*e.ObjectID]; w != nil {
				if w.ParentRunID != "" {
					mutateByParent = true
				}
				cloneWork(w)
			}
		case runhistory.CandidateRewriteConflictKind:
			if w := prev.ByRun[*e.ObjectID]; w != nil {
				if w.ParentRunID != "" {
					mutateByParent = true
				}
				cloneWork(w)
			}
		case storelog.CandidateRegateKind:
			mutateWorks = true
			cloneWork(prev.ByRun[*e.ObjectID])
		default:
			cloneWork(prev.ByRun[*e.ObjectID])
		}
	}

	next := &PendingHistoryState{
		Works:              prev.Works,
		ByRun:              prev.ByRun,
		ByParent:           prev.ByParent,
		Judged:             prev.Judged,
		Segments:           prev.Segments,
		Discarded:          prev.Discarded,
		ClearedSettleFault: prev.ClearedSettleFault,
	}
	if mutateWorks {
		next.Works = maps.Clone(prev.Works)
		if next.Works == nil {
			next.Works = map[string]*PendingWork{}
		}
	}
	if mutateByRun {
		next.ByRun = maps.Clone(prev.ByRun)
		if next.ByRun == nil {
			next.ByRun = map[string]*PendingWork{}
		}
	}
	if mutateByParent {
		byParent := make(map[string][]*PendingWork, len(prev.ByParent))
		if prev.ByParent != nil {
			for parent, list := range prev.ByParent {
				byParent[parent] = slices.Clone(list)
			}
		} else {
			for _, w := range prev.Works {
				if w != nil && !w.Done && w.Ready && w.ParentRunID != "" {
					byParent[w.ParentRunID] = append(byParent[w.ParentRunID], w)
				}
			}
		}
		next.ByParent = byParent
	}
	if mutateJudged {
		next.Judged = maps.Clone(prev.Judged)
		if next.Judged == nil {
			next.Judged = map[string]bool{}
		}
	}
	if mutateSegments {
		next.Segments = maps.Clone(prev.Segments)
		if next.Segments == nil {
			next.Segments = map[[32]byte]struct{}{}
		}
	}
	if mutateDiscarded {
		next.Discarded = maps.Clone(prev.Discarded)
		if next.Discarded == nil {
			next.Discarded = map[string]bool{}
		}
	}
	if mutateClearedSettleFault {
		next.ClearedSettleFault = maps.Clone(prev.ClearedSettleFault)
		if next.ClearedSettleFault == nil {
			next.ClearedSettleFault = map[string]bool{}
		}
	}

	if len(cloned) > 0 {
		for id, w := range next.Works {
			if cp, ok := cloned[w]; ok {
				next.Works[id] = cp
			}
		}
		for id, w := range next.ByRun {
			if cp, ok := cloned[w]; ok {
				next.ByRun[id] = cp
			}
		}
		if mutateByParent {
			for _, list := range next.ByParent {
				for i, w := range list {
					if cp, ok := cloned[w]; ok {
						list[i] = cp
					}
				}
			}
		}
	}
	return next
}

// ShallowClonePendingWorksMaps returns a copy of s with fresh Works and ByRun maps
// while sharing all untouched *PendingWork pointers and auxiliary maps read-only.
// Callers that replace a single *PendingWork entry must copy that struct before
// swapping its pointer in the returned Works/ByRun maps.
func ShallowClonePendingWorksMaps(s *PendingHistoryState) *PendingHistoryState {
	if s == nil {
		return NewPendingHistoryState()
	}
	works := maps.Clone(s.Works)
	if works == nil {
		works = map[string]*PendingWork{}
	}
	byRun := maps.Clone(s.ByRun)
	if byRun == nil {
		byRun = map[string]*PendingWork{}
	}
	return &PendingHistoryState{
		Works:              works,
		ByRun:              byRun,
		ByParent:           s.ByParent,
		Judged:             s.Judged,
		Segments:           s.Segments,
		Discarded:          s.Discarded,
		ClearedSettleFault: s.ClearedSettleFault,
	}
}

func ClonePendingHistoryState(s *PendingHistoryState) *PendingHistoryState {
	return s.clone()
}

func (s *PendingHistoryState) clone() *PendingHistoryState {
	if s == nil {
		return NewPendingHistoryState()
	}
	out := &PendingHistoryState{
		Works: make(map[string]*PendingWork, len(s.Works)), ByRun: make(map[string]*PendingWork, len(s.ByRun)),
		ByParent: map[string][]*PendingWork{},
		Judged:   maps.Clone(s.Judged), Segments: maps.Clone(s.Segments), Discarded: maps.Clone(s.Discarded),
		ClearedSettleFault: maps.Clone(s.ClearedSettleFault),
	}
	seen := make(map[*PendingWork]*PendingWork, len(s.ByRun))
	clone := func(w *PendingWork) *PendingWork {
		if w == nil {
			return nil
		}
		if cp := seen[w]; cp != nil {
			return cp
		}
		cp := CloneWorkValue(reflect.ValueOf(w)).Interface().(*PendingWork)
		seen[w] = cp
		return cp
	}
	for id, w := range s.Works {
		cw := clone(w)
		out.Works[id] = cw
		if cw != nil && cw.Ready && cw.ParentRunID != "" {
			out.ByParent[cw.ParentRunID] = append(out.ByParent[cw.ParentRunID], cw)
		}
	}
	for id, w := range s.ByRun {
		out.ByRun[id] = clone(w)
	}
	return out
}

// CloneWorkValue copies exported fields of acyclic pending work value trees
// without a JSON round trip, preserving replay-only fields tagged json:"-".
func CloneWorkValue(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.Interface:
		if !v.IsNil() {
			out := reflect.New(v.Type()).Elem()
			out.Set(CloneWorkValue(v.Elem()))
			return out
		}
	case reflect.Pointer:
		if !v.IsNil() {
			out := reflect.New(v.Type().Elem())
			out.Elem().Set(CloneWorkValue(v.Elem()))
			return out
		}
	case reflect.Struct:
		out := reflect.New(v.Type()).Elem()
		out.Set(v)
		for i := 0; i < out.NumField(); i++ {
			if out.Field(i).CanSet() {
				out.Field(i).Set(CloneWorkValue(v.Field(i)))
			}
		}
		return out
	case reflect.Slice:
		if !v.IsNil() {
			out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
			for i := 0; i < v.Len(); i++ {
				out.Index(i).Set(CloneWorkValue(v.Index(i)))
			}
			return out
		}
	case reflect.Map:
		if !v.IsNil() {
			out := reflect.MakeMapWithSize(v.Type(), v.Len())
			for it := v.MapRange(); it.Next(); {
				out.SetMapIndex(it.Key(), CloneWorkValue(it.Value()))
			}
			return out
		}
	}
	return v
}
