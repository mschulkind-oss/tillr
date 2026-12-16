package storelog

import (
	_ "github.com/mschulkind-oss/tillr-drain/schema"
	"github.com/mschulkind-oss/tillr-drain/schema/ddl"

	// The blank imports are the ITEM-PKG precondition made structural. plan writes
	// nothing, but it reads items, lanes and runs, and a store drain opens must carry
	// those tables: the substrate composes its migration list from what was registered
	// at package load, so a store created in drain's process has item's and run's tables
	// only because their packages are linked here. The same imports register their
	// record→row mappings, which is what lets a fixture be seeded in drain's test
	// process. A face that remembered to import them would be a face that could forget.
	_ "github.com/mschulkind-oss/tillr-item/item"
	_ "github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func init() {
	// The index drain's read faces rely on belongs here, with the run package this file
	// links: a process that links only the leaf schema has no runs table to index.
	if err := store.RegisterPostColumnDDL("run-indexes", `
CREATE INDEX IF NOT EXISTS runs_item_started ON runs (item_id, started_at);
CREATE INDEX IF NOT EXISTS runs_live ON runs (state, run_id, item_id, lane_id) WHERE state IN ('staged', 'running', 'stopping');
`); err != nil {
		panic(err)
	}
}

// GraphRevisionDDL is the append-only table of runtime workflow graph revision decisions.
const GraphRevisionDDL = ddl.GraphRevisionDDL

// SessionDDL is the table of live and ended drain loop sessions.
const SessionDDL = ddl.SessionDDL

// RetryDDL is the table of recorded retry authorizations.
const RetryDDL = ddl.RetryDDL

// GateSpanDDL is the table of recorded gate check spans.
const GateSpanDDL = ddl.GateSpanDDL

// RollingDDL is drain's rolling proof watermark state and run log.
const RollingDDL = ddl.RollingDDL

// BackendWindowDDL is the table of persisted backend quota/refusal windows.
const BackendWindowDDL = ddl.BackendWindowDDL

// BackendOutcomesDDL is the table of classified terminal run outcomes per backend.
const BackendOutcomesDDL = ddl.BackendOutcomesDDL

// RuntimeConfigSchema is the table of operator-configured runtime settings.
const RuntimeConfigSchema = ddl.RuntimeConfigSchema

// ScalePauseDDL holds the live-scale pause holds, pause requests and acknowledgements.
const ScalePauseDDL = ddl.ScalePauseDDL

// SeatShareEpochsDDL is the table of per-seat share epochs (D-LD7).
const SeatShareEpochsDDL = ddl.SeatShareEpochsDDL

// ReadyStepHoldsDDL is the current-state projection of ready workflow steps held on a pass.
const ReadyStepHoldsDDL = ddl.ReadyStepHoldsDDL

// DiagnosisDDL is the additive schema for failure observations and diagnosis tickets.
const DiagnosisDDL = ddl.DiagnosisDDL
