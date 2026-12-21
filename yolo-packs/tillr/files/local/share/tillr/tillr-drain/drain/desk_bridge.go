package drain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/desk"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// Type aliases to tools/tillr-drain/internal/desk.
type (
	lastDesigner       = desk.LastDesigner
	commentReply       = desk.CommentReply
	designerCompaction = desk.DesignerCompaction
	compactionJournal  = desk.CompactionJournal
	designUnanswered   = desk.DesignUnanswered
	designFinding      = desk.DesignFinding
	designRefusal      = desk.DesignRefusal
	designEndingFacts  = desk.DesignEndingFacts
)

// Constants re-exported from tools/tillr-drain/internal/desk.
const (
	designerSep                    = desk.DesignerSep
	commentRepliesFile             = desk.CommentRepliesFile
	commentReplyStateKind          = desk.CommentReplyStateKind
	designUnansweredKind           = desk.DesignUnansweredKind
	designCauseMissingActor        = desk.DesignCauseMissingActor
	designCauseBlockRemoved        = desk.DesignCauseBlockRemoved
	designCauseAnswerContradiction = desk.DesignCauseAnswerContradiction
	contradictionCycleCeiling      = desk.ContradictionCycleCeiling
	designProducer                 = desk.DesignProducer
)

func itemIsComment(id string) bool                  { return desk.ItemIsComment(id) }
func commentDesk(doc string) string                 { return desk.CommentDesk(doc) }
func cleanDeskMarkdownPath(p string) (string, bool) { return desk.CleanDeskMarkdownPath(p) }
func readDeskOwners(r *store.Reader, held map[string]bool) (map[string]string, error) {
	return desk.ReadDeskOwners(r, held)
}
func documentDesk(lane string) bool { return desk.DocumentDesk(lane) }

func readDesigner(r *store.Reader, doc string) (*lastDesigner, error) {
	return desk.ReadDesigner(r, doc)
}
func designerKey(doc, backend, route string) string { return desk.DesignerKey(doc, backend, route) }
func readDesignerFor(r *store.Reader, doc, backend, route string) (*lastDesigner, error) {
	return desk.ReadDesignerFor(r, doc, backend, route)
}
func readDesignersFor(r *store.Reader, doc string) ([]*lastDesigner, error) {
	return desk.ReadDesignersFor(r, doc)
}

func chooseDesigner(d *lastDesigner, req *run.Request, at time.Time, previousAdapter string) (string, string) {
	return desk.ChooseDesigner(d, req, at, previousAdapter)
}
func chooseDesignerChecked(d *lastDesigner, req *run.Request, at time.Time, previousAdapter string) (string, string, string) {
	return desk.ChooseDesignerChecked(d, req, at, previousAdapter)
}
func compactStep(req *run.Request) string { return desk.CompactStep(req) }
func compactCommand(req *run.Request, runBin string, getEnv func(string) string) (string, []string) {
	return desk.CompactCommand(req, runBin, getEnv)
}
func writeCompactionJournal(path string, j compactionJournal, exclusive bool) error {
	return desk.WriteCompactionJournal(path, j, exclusive)
}
func recoverCompaction(j *compactionJournal) error { return desk.RecoverCompaction(j) }

func designTranscriptAvailable(rec *run.Record) bool {
	return desk.DesignTranscriptAvailable(rec)
}

func hasPiTransportError(rec run.Record) bool        { return desk.HasPiTransportError(rec) }
func piTransportError(rec run.Record) (string, bool) { return desk.PiTransportError(rec) }
func parsePiTransportError(raw string) (string, bool) {
	return desk.ParsePiTransportError(raw)
}
func blockSection(raw, id string) (string, bool) { return desk.BlockSection(raw, id) }

func designEnding(f designFinding) string      { return desk.DesignEnding(f) }
func designReraiseText(f designFinding) string { return desk.DesignReraiseText(f) }
func readDesignUnanswered(r *store.Reader) (map[string][]designUnanswered, error) {
	return desk.ReadDesignUnanswered(r)
}
func designOutcome(r *store.Reader, runID, state, cause string) (string, designRefusal, error) {
	return desk.DesignOutcome(r, runID, state, cause)
}
func designGateFeedback(dir, runID string, refusal designRefusal) string {
	return desk.DesignGateFeedback(dir, runID, refusal)
}

func designEndingKey(e designEndingFacts) (string, string) { return desk.DesignEndingKey(e) }
func designRepeatOf(marks []designUnanswered, latest designUnanswered) (string, bool) {
	return desk.DesignRepeatOf(marks, latest)
}
func itemDesignMarks(marks map[string][]designUnanswered, itemID string) []designUnanswered {
	return desk.ItemDesignMarks(marks, itemID)
}
func designCauseText(m designUnanswered) string { return desk.DesignCauseText(m) }
func designRepeatQuestion(c item.Conflict, latest designUnanswered, earlier string) string {
	return desk.DesignRepeatQuestion(c, latest, earlier)
}
func contradictionCycles(marks []designUnanswered, latest designUnanswered) int {
	return desk.ContradictionCycles(marks, latest)
}
func designCycleCeilingQuestion(c item.Conflict, latest designUnanswered, cycles int, spend string) string {
	return desk.DesignCycleCeilingQuestion(c, latest, cycles, spend)
}
func conflictDesignMarks(marks []designUnanswered, conflictID string) []designUnanswered {
	return desk.ConflictDesignMarks(marks, conflictID)
}

func retryCommand(itemID, runID, ack string) string { return desk.RetryCommand(itemID, runID, ack) }
func noRetryCommand(mover string) string            { return desk.NoRetryCommand(mover) }
func acceptedAck(judged, gateFailed bool, class AttemptClass) string {
	return desk.AcceptedAck(judged, gateFailed, class)
}
func latestRunCommand(r *store.Reader, itemID string) string {
	var latest string
	if err := r.QueryRow(
		`SELECT run_id FROM runs WHERE item_id = ? AND state IN (?, ?, ?)
		  ORDER BY started_at DESC, event_seq DESC, rowid DESC LIMIT 1`,
		itemID, run.StateExited, run.StateFailedToStart, run.StateTimedOut,
	).Scan(&latest); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return desk.LatestRunCommand(r, itemID)
		}
		return noRetryCommand("the latest run cannot be read, so the loop moves from its recorded state (tillr drain why)")
	}
	answered, retryable, err := answeredDesignRunCircuitRetry(r, itemID, latest)
	if err != nil {
		return noRetryCommand("the latest run's retry state cannot be read, so the loop moves from its recorded state (tillr drain why)")
	}
	if answered && !retryable {
		return fmt.Sprintf("Item %q's latest finished run is %s. %s", itemID, latest,
			noRetryCommand("the loop moves, from the answered conflict's state (tillr drain why)"))
	}
	cmd, err := acceptedBuildRetryCommand(r, itemID, latest)
	if err != nil {
		return noRetryCommand("the latest run's acknowledgment cannot be read, so inspect it before retrying (tillr drain why)")
	}
	return fmt.Sprintf("Item %q's latest finished run is %s. A retry names it: %s", itemID, latest, cmd)
}
func authorizeDesignRetry(ctx context.Context, tx *store.Tx, req RetryRequest, at time.Time) (*Retry, error) {
	return desk.AuthorizeDesignRetry(ctx, tx, req, at, refuseTerminalItem, commandNodeHold, workflowReleasedKind)
}
func designRunsOf(r *store.Reader, itemID string) (map[string]bool, error) {
	return desk.DesignRunsOf(r, itemID)
}

func triageConflictRemedy(r *store.Reader, itemID string) string {
	return desk.TriageConflictRemedy(r, itemID)
}
