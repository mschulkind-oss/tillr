package watch

import (
	"database/sql"
	"fmt"
	"sync"
)

// ItemRow is the projection of one row in the items table that watch rules,
// episode lifecycle checks, and escalation rungs read.
// Nullable string columns (State, Seat, WaitingOn, Kind, IntakeSource) preserve
// SQL NULL vs empty string via sql.NullString so watch expressions can
// distinguish nil from "".
type ItemRow struct {
	ItemID           string
	State            sql.NullString
	Seat             sql.NullString
	WaitingOn        sql.NullString
	Kind             sql.NullString
	IntakeSource     sql.NullString
	SplitPartsLanded bool
	UpdatedAt        int64
	EventSeq         int64
}

// ItemTableReader reads item rows for watch without tillr/watch embedding SQL
// against tillr-item's items table.
type ItemTableReader interface {
	HasItemsTable(rd StateQuerier) (bool, error)
	ProbeItems(rd StateQuerier) error
	HasItemKind(rd StateQuerier) (bool, error)
	HasItemEventSeq(rd StateQuerier) (bool, error)
	GetItem(rd StateQuerier, itemID string) (ItemRow, bool, error)
	GetItems(rd StateQuerier, itemIDs []string) (map[string]ItemRow, error)
	ListAllItems(rd StateQuerier) (map[string]ItemRow, error)
	ListFixerItems(rd StateQuerier, openOnly bool) ([]ItemRow, error)
	HasActiveTrunkRepair(rd StateQuerier) (bool, error)
}

// WorkflowTableReader reads workflow selection rows for watch without
// tillr/watch embedding SQL against tillr-drain's workflow_selections table.
type WorkflowTableReader interface {
	ProbeWorkflows(rd StateQuerier) error
	GetWorkflow(rd StateQuerier, itemID string) (string, bool, error)
	ListAllWorkflows(rd StateQuerier) (map[string]string, error)
}

var (
	tableReaderMu       sync.RWMutex
	itemReaderOwner     string
	itemTableReader     ItemTableReader
	workflowReaderOwner string
	workflowTableReader WorkflowTableReader
)

// RegisterItemTableReader registers the owner's reader for the items table.
// The same owner registering again is a no-op; a second owner is refused.
func RegisterItemTableReader(owner string, r ItemTableReader) error {
	if owner == "" || r == nil {
		return fmt.Errorf("watch: an item table reader registration needs an owner and a reader")
	}
	tableReaderMu.Lock()
	defer tableReaderMu.Unlock()
	if itemTableReader != nil {
		if itemReaderOwner == owner {
			return nil
		}
		return fmt.Errorf("watch: item table reader is already registered by owner %q", itemReaderOwner)
	}
	itemReaderOwner, itemTableReader = owner, r
	return nil
}

// RegisterWorkflowTableReader registers the owner's reader for workflow_selections.
// The same owner registering again is a no-op; a second owner is refused.
func RegisterWorkflowTableReader(owner string, r WorkflowTableReader) error {
	if owner == "" || r == nil {
		return fmt.Errorf("watch: a workflow table reader registration needs an owner and a reader")
	}
	tableReaderMu.Lock()
	defer tableReaderMu.Unlock()
	if workflowTableReader != nil {
		if workflowReaderOwner == owner {
			return nil
		}
		return fmt.Errorf("watch: workflow table reader is already registered by owner %q", workflowReaderOwner)
	}
	workflowReaderOwner, workflowTableReader = owner, r
	return nil
}

func currentItemTableReader() ItemTableReader {
	tableReaderMu.RLock()
	defer tableReaderMu.RUnlock()
	return itemTableReader
}

func currentWorkflowTableReader() WorkflowTableReader {
	tableReaderMu.RLock()
	defer tableReaderMu.RUnlock()
	return workflowTableReader
}
