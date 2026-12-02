package bgactors

import (
	"slices"
	"sync"
)

// EarlyCutRequest describes one asynchronous early-landing cut queued after a
// design answer or non-terminal design stage changed document_paths.
type EarlyCutRequest struct {
	ItemID      string
	LaneID      string
	RunID       string
	TickID      string
	BranchHead  string
	LastTakeIn  string
	TriggerBase string
	ConflictID  string
	DesignRunID string
	Paths       []string
}

// EarlyCutRepairKind names why an asynchronous early cut could not land or was reverted.
type EarlyCutRepairKind string

const (
	EarlyCutRepairGateRefusal EarlyCutRepairKind = "gate_refusal"
	EarlyCutRepairConflict    EarlyCutRepairKind = "conflict"
	EarlyCutRepairRevert      EarlyCutRepairKind = "revert"
)

// EarlyCutRepair holds a failed or reverted asynchronous cut's repair until any
// running writer of the item finishes.
type EarlyCutRepair struct {
	Kind          EarlyCutRepairKind
	ItemID        string
	LaneID        string
	RunID         string
	ConflictID    string
	BranchHead    string
	TrunkTip      string
	Detail        string
	ConflictPaths []string
	PulledPaths   []string
	RevertCommit  string
	RevertedSHA   string
}

type itemEarlyCutState struct {
	running bool
	pending *EarlyCutRequest
	repairs []EarlyCutRepair
}

// EarlyCutCoordinator serializes asynchronous early cuts per item (at most one
// gating/landing at a time), cancels unstarted cuts when the item's final
// deliverable is submitted, and queues repairs until any running writer ends.
type EarlyCutCoordinator struct {
	mu    sync.Mutex
	wg    sync.WaitGroup
	items map[string]*itemEarlyCutState
}

func (c *EarlyCutCoordinator) ensureLocked(itemID string) *itemEarlyCutState {
	if c.items == nil {
		c.items = map[string]*itemEarlyCutState{}
	}
	st := c.items[itemID]
	if st == nil {
		st = &itemEarlyCutState{}
		c.items[itemID] = st
	}
	return st
}

// Enqueue records an early-cut request for req.ItemID. It returns true when no
// cut is currently active for the item and the caller must start the worker;
// otherwise the request replaces/merges into the item's unstarted pending slot.
func (c *EarlyCutCoordinator) Enqueue(req EarlyCutRequest) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.ensureLocked(req.ItemID)
	if st.running {
		merged := append([]string(nil), req.Paths...)
		if st.pending != nil {
			for _, p := range st.pending.Paths {
				if !slices.Contains(merged, p) {
					merged = append(merged, p)
				}
			}
		}
		slices.Sort(merged)
		cp := req
		cp.Paths = merged
		st.pending = &cp
		return false
	}
	st.running = true
	st.pending = nil
	c.wg.Add(1)
	return true
}

// Next pops the next queued unstarted cut for itemID, or marks the item idle
// when none is queued.
func (c *EarlyCutCoordinator) Next(itemID string) (EarlyCutRequest, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.items[itemID]
	if st == nil || st.pending == nil {
		if st != nil {
			st.running = false
		}
		return EarlyCutRequest{}, false
	}
	next := *st.pending
	st.pending = nil
	return next, true
}

// Finish marks itemID's cut worker finished and releases Wait.
func (c *EarlyCutCoordinator) Finish(itemID string) {
	c.mu.Lock()
	if st := c.items[itemID]; st != nil {
		st.running = false
	}
	c.mu.Unlock()
	c.wg.Done()
}

// CancelPending removes any unstarted queued cut for itemID (when the item's
// final deliverable candidate is submitted).
func (c *EarlyCutCoordinator) CancelPending(itemID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.items[itemID]
	if st == nil || st.pending == nil {
		return false
	}
	st.pending = nil
	return true
}

// QueueRepair records a repair for itemID to run once no writer is active.
func (c *EarlyCutCoordinator) QueueRepair(r EarlyCutRepair) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.ensureLocked(r.ItemID)
	st.repairs = append(st.repairs, r)
}

// ItemsWithRepairs returns sorted item IDs that currently have pending repairs.
func (c *EarlyCutCoordinator) ItemsWithRepairs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var ids []string
	for id, st := range c.items {
		if len(st.repairs) > 0 {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// DrainRepairs pops and returns all queued repairs for itemID.
func (c *EarlyCutCoordinator) DrainRepairs(itemID string) []EarlyCutRepair {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.items[itemID]
	if st == nil || len(st.repairs) == 0 {
		return nil
	}
	out := append([]EarlyCutRepair(nil), st.repairs...)
	st.repairs = nil
	return out
}

// Wait blocks until all active asynchronous early-cut workers have finished.
func (c *EarlyCutCoordinator) Wait() {
	c.wg.Wait()
}

// EnqueueEarlyCut delegates to EarlyCuts.Enqueue.
func (s *State) EnqueueEarlyCut(req EarlyCutRequest) bool {
	return s.EarlyCuts.Enqueue(req)
}

// NextEarlyCut delegates to EarlyCuts.Next.
func (s *State) NextEarlyCut(itemID string) (EarlyCutRequest, bool) {
	return s.EarlyCuts.Next(itemID)
}

// FinishEarlyCut delegates to EarlyCuts.Finish.
func (s *State) FinishEarlyCut(itemID string) {
	s.EarlyCuts.Finish(itemID)
}

// CancelPendingEarlyCut delegates to EarlyCuts.CancelPending.
func (s *State) CancelPendingEarlyCut(itemID string) bool {
	return s.EarlyCuts.CancelPending(itemID)
}

// QueueEarlyCutRepair delegates to EarlyCuts.QueueRepair.
func (s *State) QueueEarlyCutRepair(r EarlyCutRepair) {
	s.EarlyCuts.QueueRepair(r)
}

// ItemsWithEarlyCutRepairs delegates to EarlyCuts.ItemsWithRepairs.
func (s *State) ItemsWithEarlyCutRepairs() []string {
	return s.EarlyCuts.ItemsWithRepairs()
}

// DrainEarlyCutRepairs delegates to EarlyCuts.DrainRepairs.
func (s *State) DrainEarlyCutRepairs(itemID string) []EarlyCutRepair {
	return s.EarlyCuts.DrainRepairs(itemID)
}

// WaitEarlyCuts delegates to EarlyCuts.Wait.
func (s *State) WaitEarlyCuts() {
	s.EarlyCuts.Wait()
}
