package statedending

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	pubending "github.com/mschulkind-oss/tillr-drain/statedending"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/graphstore"
	"github.com/mschulkind-oss/tillr/store"
)

const NodeEndingKind = "drain.node-ending"

// ObjectionInfo is the structured routing evidence carried by a stated objection.
type ObjectionInfo struct {
	NextActor string
	Evidence  string
}

// ObjectionFromRecord reports a structured objection without consulting log text.
func ObjectionFromRecord(rec run.Record) (ObjectionInfo, bool) {
	if rec.StatedEnding == nil || rec.StatedEnding.Cause != "objection" {
		return ObjectionInfo{}, false
	}
	return ObjectionInfo{NextActor: strings.TrimSpace(rec.StatedEnding.NextActor), Evidence: strings.TrimSpace(rec.StatedEnding.Evidence)}, true
}

// MinimalObstacle synthesizes the smallest routable obstacle when the named actor is
// known. Unknown actors conservatively route to the definition/design path. The fields
// carry the objection's evidence in the field each kind requires, so the obstacle report
// keeps that evidence.
func (info ObjectionInfo) MinimalObstacle() (kind string, fields map[string]string) {
	evidence := strings.TrimSpace(info.Evidence)
	switch actor := strings.ToLower(strings.TrimSpace(info.NextActor)); actor {
	case "owner":
		return actor, map[string]string{"QUESTION": evidence}
	case "seat":
		return actor, map[string]string{"MISSING": evidence}
	case "access":
		return actor, map[string]string{"MISSING": evidence, "EVIDENCE": evidence}
	case "tooling", "trunk", "delivery":
		return actor, map[string]string{"EVIDENCE": evidence}
	}
	return "definition", map[string]string{"EVIDENCE": evidence}
}

func init() {
	if err := event.Register(NodeEndingKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// NodeKindForStage maps a workflow stage's metadata to its Section 3.1 graphstore.Kind.
func NodeKindForStage(stageKind, seat, access, nodeID string) graphstore.Kind {
	switch stageKind {
	case "command":
		return graphstore.KindCommand
	case "join":
		return graphstore.KindJoin
	case "take-in":
		return graphstore.KindTakeIn
	case "cut":
		return graphstore.KindCut
	case "gate-run":
		return graphstore.KindGateRun
	case "land-attempt":
		return graphstore.KindLandAttempt
	case "owner-question":
		return graphstore.KindOwnerQuestion
	}
	switch nodeID {
	case "rewrite":
		return graphstore.KindRewrite
	case "triage":
		return graphstore.KindTriage
	case "design-answer", "design_answer":
		return graphstore.KindDesignAnswer
	}
	if seat == "rewrite" {
		return graphstore.KindRewrite
	}
	if access == "read-only" && (seat == "review" || seat == "verify" || nodeID == "judge" || nodeID == "verify" || nodeID == "review") {
		return graphstore.KindJudge
	}
	return graphstore.KindWork
}

// ValidateEnding checks that ending is permitted for kind under graphstore's closed
// cause list and objection rules.
func ValidateEnding(kind graphstore.Kind, ending graphstore.Ending) error {
	if !graphstore.KnownKind(kind) {
		return fmt.Errorf("unknown node kind %q", kind)
	}
	g := graphstore.NewGraph("validate")
	g.Nodes["n"] = graphstore.Node{
		ID:    "n",
		Kind:  kind,
		State: graphstore.StateFixed,
	}
	if ref := graphstore.CheckEnd(g, graphstore.EndRequest{
		ItemID: "validate",
		NodeID: "n",
		Ending: ending,
	}); ref != nil {
		return fmt.Errorf("invalid ending for kind %s: %s", kind, ref.Detail)
	}
	return nil
}

// StructuredInput carries the structured adapter records for a finished run.
type StructuredInput struct {
	Record       run.Record
	FooterWord   string
	NextActor    string
	Evidence     string
	CheckRefusal string
}

// FromStructuredInput derives a graphstore.Ending from structured adapter records,
// never from raw log-tail regexes. Returns nil when the run ended due to an exception
// (killed, stopped, stalled, or loop-stopped).
func FromStructuredInput(in StructuredInput) (graphstore.Ending, string, bool) {
	if _, _, isEx := IsExceptionRun(in.Record); isEx {
		return graphstore.Ending{}, "", false
	}
	if strings.TrimSpace(in.CheckRefusal) != "" {
		return graphstore.Ending{
			Cause:    "refused-by-check",
			Evidence: strings.TrimSpace(in.CheckRefusal),
		}, "check", true
	}
	if se := in.Record.StatedEnding; se != nil {
		ending := graphstore.Ending{
			Cause:     se.Cause,
			NextActor: se.NextActor,
			Evidence:  se.Evidence,
		}
		if ending.Cause == "objection" && (strings.TrimSpace(ending.NextActor) == "" || strings.TrimSpace(ending.Evidence) == "") {
			ending.Cause = "missing-output"
		}
		return ending, se.Source, true
	}
	if in.Record.EndCause == run.EndProviderError || in.Record.EndCause == run.EndAdapterFault {
		ev := strings.TrimSpace(in.Record.ProviderError)
		if ev == "" {
			ev = strings.TrimSpace(in.Record.AdapterFault)
		}
		return graphstore.Ending{
			Cause:    "backend-closed",
			Evidence: ev,
		}, "adapter:backend-closed", true
	}
	if in.Record.Backend == "command" && in.Record.State == run.StateExited && in.Record.ExitCode != nil {
		if *in.Record.ExitCode == 0 {
			return graphstore.Ending{Cause: "pass"}, "command", true
		}
		if *in.Record.ExitCode == 1 {
			return graphstore.Ending{Cause: "fail"}, "command", true
		}
	}
	if in.Record.ExitCode != nil && *in.Record.ExitCode == 2 {
		return graphstore.Ending{Cause: "refused-by-check"}, "check", true
	}
	switch in.FooterWord {
	case "done", "no_change":
		return graphstore.Ending{Cause: "submitted", Evidence: strings.TrimSpace(in.Evidence)}, "footer", true
	case "failed":
		return graphstore.Ending{Cause: "fail", Evidence: strings.TrimSpace(in.Evidence)}, "footer", true
	case "blocked":
		if strings.TrimSpace(in.NextActor) == "" || strings.TrimSpace(in.Evidence) == "" {
			return graphstore.Ending{Cause: "missing-output", Evidence: "objection missing next_actor or evidence"}, "footer", true
		}
		return graphstore.Ending{
			Cause:     "objection",
			NextActor: strings.TrimSpace(in.NextActor),
			Evidence:  strings.TrimSpace(in.Evidence),
		}, "footer", true
	}
	if in.Record.State == run.StateExited {
		return graphstore.Ending{Cause: "missing-output"}, "silent-exit", true
	}
	return graphstore.Ending{}, "", false
}

// EndingForOutcome maps a recorded run outcome of the legacy node_runs table to the
// stated ending it stands for, or false when the outcome is not terminal or maps to no
// cause in kind's closed list (a run still running has no ending yet).
func EndingForOutcome(kind graphstore.Kind, outcome string) (graphstore.Ending, bool) {
	return pubending.EndingForOutcome(kind, outcome)
}

// ClassifyNodeOutcome maps a node_runs.outcome value into the observatory's closed
// node state vocabulary ("running", "skipped", "passed", "failed") using
// EndingForOutcome and graphstore's ending causes.
func ClassifyNodeOutcome(outcome string) string {
	return pubending.ClassifyNodeOutcome(outcome)
}

type nodeEndingPayload struct {
	ItemID    string `json:"item_id"`
	Attempt   int    `json:"attempt"`
	NodeID    string `json:"node_id"`
	RunID     string `json:"run_id"`
	NodeKind  string `json:"node_kind"`
	Cause     string `json:"cause"`
	NextActor string `json:"next_actor,omitempty"`
	Evidence  string `json:"evidence,omitempty"`
	Source    string `json:"source,omitempty"`
}

// RecordEndingTx validates ending against kind's closed cause list and records it
// in node_endings and the event log.
func RecordEndingTx(tx *store.Tx, itemID string, attempt int, nodeID, runID string, kind graphstore.Kind, ending graphstore.Ending, source string, at time.Time) error {
	if err := ValidateEnding(kind, ending); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`INSERT INTO node_endings(item_id,attempt,node_id,run_id,node_kind,cause,next_actor,evidence,source,recorded_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(item_id,attempt,node_id) DO UPDATE SET
		   run_id=excluded.run_id, node_kind=excluded.node_kind, cause=excluded.cause,
		   next_actor=excluded.next_actor, evidence=excluded.evidence, source=excluded.source,
		   recorded_at=excluded.recorded_at`,
		itemID, attempt, nodeID, runID, string(kind), ending.Cause, ending.NextActor, ending.Evidence, source, at.UTC().UnixMilli(),
	); err != nil {
		return err
	}
	body, err := json.Marshal(nodeEndingPayload{
		ItemID:    itemID,
		Attempt:   attempt,
		NodeID:    nodeID,
		RunID:     runID,
		NodeKind:  string(kind),
		Cause:     ending.Cause,
		NextActor: ending.NextActor,
		Evidence:  ending.Evidence,
		Source:    source,
	})
	if err != nil {
		return err
	}
	_, err = tx.Append(event.Event{
		Kind:       NodeEndingKind,
		ObjectType: "node",
		ObjectID:   &runID,
		Payload:    body,
		At:         at.UTC(),
	})
	return err
}
