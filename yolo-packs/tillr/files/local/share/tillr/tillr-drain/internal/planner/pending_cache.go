package planner

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

type pendingHistoryReadOnceKey struct{}

type PendingHistoryCacheEntry struct {
	mu            sync.Mutex
	lastEventHead int64
	lastPending   int64
	anchor        event.Event
	state         *PendingHistoryState
	EventsFolded  atomic.Int64
}

var pendingHistoryCaches sync.Map // cleaned absolute store path -> *PendingHistoryCacheEntry

func PendingHistoryCacheFor(path string) *PendingHistoryCacheEntry {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	entry, _ := pendingHistoryCaches.LoadOrStore(filepath.Clean(path), &PendingHistoryCacheEntry{})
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
	entry.mu.Unlock()

	eventHead, err := r.EventHeadSeq()
	if err != nil {
		return nil, err
	}
	replaced := false
	if cachedState != nil && lastPending > 0 && eventHead >= lastEventHead {
		same, err := runhistory.SamePendingAnchor(r, anchor)
		if err != nil {
			return nil, err
		}
		if same {
			if eventHead == lastEventHead {
				return cachedState, nil
			}
			meta := PendingFoldMeta{COW: true}
			if err := FoldPendingHistoryWithMeta(r, lastEventHead, cachedState, nil, &meta); err != nil {
				return nil, err
			}
			if meta.Count == 0 {
				if readOnly {
					entry.mu.Lock()
					if entry.state == cachedState && eventHead > entry.lastEventHead {
						entry.lastEventHead = eventHead
					}
					entry.mu.Unlock()
				}
				return cachedState, nil
			}
			if readOnly {
				entry.mu.Lock()
				if entry.state == cachedState || eventHead > entry.lastEventHead {
					entry.state = meta.State
					entry.lastEventHead = eventHead
					entry.lastPending = meta.Last.Seq
					entry.anchor = meta.Last
				}
				entry.mu.Unlock()
			}
			return meta.State, nil
		}
		replaced = true
	}

	state := NewPendingHistoryState()
	meta := PendingFoldMeta{}
	if err := FoldPendingHistoryWithMeta(r, 0, state, nil, &meta); err != nil {
		return nil, err
	}
	if readOnly {
		entry.mu.Lock()
		if meta.Count > 0 && (replaced || entry.state == nil || eventHead > entry.lastEventHead) {
			entry.state = state
			entry.lastEventHead = eventHead
			entry.lastPending = meta.Last.Seq
			entry.anchor = meta.Last
		} else if replaced && meta.Count == 0 {
			entry.state = nil
			entry.lastEventHead = 0
			entry.lastPending = 0
			entry.anchor = event.Event{}
		}
		entry.mu.Unlock()
	}
	return state, nil
}

// ClonePendingHistoryForDelta returns a shallow copy of prev with only the
// *PendingWork entries that delta can mutate deep-cloned, so folding delta into
// the returned state leaves prev untouched for concurrent readers.
func ClonePendingHistoryForDelta(prev *PendingHistoryState, delta []event.Event) *PendingHistoryState {
	byParent := make(map[string][]*PendingWork, len(prev.ByParent))
	if prev.ByParent != nil {
		for parent, list := range prev.ByParent {
			byParent[parent] = slices.Clone(list)
		}
	} else {
		for _, w := range prev.Works {
			if w != nil && w.Ready && w.ParentRunID != "" {
				byParent[w.ParentRunID] = append(byParent[w.ParentRunID], w)
			}
		}
	}
	next := &PendingHistoryState{
		Works:              maps.Clone(prev.Works),
		ByRun:              maps.Clone(prev.ByRun),
		ByParent:           byParent,
		Judged:             maps.Clone(prev.Judged),
		Segments:           maps.Clone(prev.Segments),
		Discarded:          maps.Clone(prev.Discarded),
		ClearedSettleFault: maps.Clone(prev.ClearedSettleFault),
	}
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
	}
	for _, e := range delta {
		if e.ObjectID == nil {
			continue
		}
		switch e.Kind {
		case runhistory.DispatchStartedKind, flowgraph.NodeAdvancedKind, flowgraph.GraphChangedKind:
			// Creates a fresh PendingWork.
		case "land.landing":
			var landing struct {
				RunID string `json:"run_id"`
			}
			if json.Unmarshal(e.Payload, &landing) == nil && landing.RunID != "" {
				cloneWork(next.ByRun[landing.RunID])
			}
		case runhistory.ExaminationReleasedKind:
			cloneWork(next.ByRun[*e.ObjectID])
			for _, w := range next.ByParent[*e.ObjectID] {
				if next.Works[w.Decision.ItemID] == w && w.Ready && w.ParentRunID == *e.ObjectID {
					cloneWork(w)
				}
			}
		case storelog.BoundaryCheckKind:
			var check storelog.BoundaryCheckPayload
			if json.Unmarshal(e.Payload, &check) == nil && !check.Clean {
				for _, ref := range check.Runs {
					cloneWork(next.ByRun[ref.RunID])
				}
			}
		case runhistory.ItemFaultClearedKind:
			var fault runhistory.ItemFault
			if json.Unmarshal(e.Payload, &fault) == nil {
				cloneWork(next.ByRun[fault.RunID])
			}
		default:
			cloneWork(next.ByRun[*e.ObjectID])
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
		for _, list := range next.ByParent {
			for i, w := range list {
				if cp, ok := cloned[w]; ok {
					list[i] = cp
				}
			}
		}
	}
	return next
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
