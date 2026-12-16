package checkloop

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

// TransitionWriter is the one store writer for check-loop round transitions and
// loop.check events. Checker hooks only return values; they never receive a store.
type TransitionWriter struct {
	Store string
	Now   func() time.Time
}

// RecordedRequest supplies drain correlation fields without putting them in the
// engine's checker protocol.
type RecordedRequest struct {
	ItemID string
	RunID  string
	Request
}

// RunRecorded invokes the engine while recording its round through the sole
// drain transition writer.
func RunRecorded(ctx context.Context, writer TransitionWriter, hooks Hooks, req RecordedRequest) (Result, error) {
	prior, round, err := writer.history(ctx, req.ItemID, req.StageID)
	if err != nil {
		return Result{}, err
	}
	req.PriorDigests = prior.digests
	req.PriorFindingKeys = prior.findings
	if err := writer.start(ctx, req.ItemID, req.RunID, req.StageID, round); err != nil {
		return Result{}, err
	}
	result := (Engine{Hooks: hooks}).Run(ctx, req.Request)
	for i := range result.Events {
		result.Events[i].ItemID = req.ItemID
		result.Events[i].RunID = req.RunID
		result.Events[i].Round = round
		result.Events[i].InputDigest = req.InputDigest
	}
	if err := writer.finish(ctx, req.ItemID, req.RunID, req.StageID, round, result); err != nil {
		return Result{}, err
	}
	return result, nil
}

type history struct {
	digests  map[string]bool
	findings map[string]bool
}

func (w TransitionWriter) history(ctx context.Context, itemID, stageID string) (history, int, error) {
	prior := history{digests: map[string]bool{}, findings: map[string]bool{}}
	if w.Store == "" {
		return prior, 1, nil
	}
	s, err := store.OpenRead(ctx, w.Store)
	if err != nil {
		return history{}, 0, err
	}
	defer s.Close()
	round := 1
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE object_type='item' AND object_id=? AND kind GLOB 'loop.check.*' ORDER BY seq`, itemID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var p LoopEvent
			if err := json.Unmarshal(raw, &p); err != nil || p.StageID != stageID {
				continue
			}
			if p.Outcome != OutcomeFindings && p.Kind != EventFindingsKind {
				continue
			}
			if p.InputDigest != "" {
				prior.digests[stageID+"\x00"+p.InputDigest] = true
			}
			for _, finding := range p.Findings {
				if finding.Key != "" {
					prior.findings[finding.Key] = true
				}
			}
			if p.Round >= round {
				round = p.Round + 1
			}
		}
		return rows.Err()
	})
	return prior, round, err
}

func (w TransitionWriter) start(ctx context.Context, itemID, runID, stageID string, round int) error {
	tr, err := Step(ctx, StateRoundClosed, EventBeginRound, BeginRoundInput{Round: round}, checkRoundHandlers{})
	if err != nil {
		return err
	}
	return w.writeTransition(ctx, itemID, runID, stageID, round, tr, nil)
}

func (w TransitionWriter) finish(ctx context.Context, itemID, runID, stageID string, round int, result Result) error {
	tr, err := Step(ctx, StateRoundChecking, EventSettleRound, SettleRoundInput{Outcome: result.Outcome}, checkRoundHandlers{})
	if err != nil {
		return err
	}
	return w.writeTransition(ctx, itemID, runID, stageID, round, tr, result.Events)
}

func (w TransitionWriter) writeTransition(ctx context.Context, itemID, runID, stageID string, round int, tr TransitionResult, events []LoopEvent) error {
	if w.Store == "" {
		return nil
	}
	s, err := store.Open(ctx, w.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	at := time.Now().UTC()
	if w.Now != nil {
		at = w.Now().UTC()
	}
	objectID := itemID
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		payload, err := json.Marshal(map[string]any{
			"item_id": itemID, "run_id": runID, "stage_id": stageID, "round": round,
			"from": tr.From, "to": tr.To, "event": tr.Event, "guard": tr.Guard, "effect": tr.Effect, "actor": tr.Actor,
		})
		if err != nil {
			return err
		}
		if _, err := tx.Append(event.Event{Kind: statemachine.TransitionKind, ObjectType: "item", ObjectID: &objectID, Payload: payload, At: at}); err != nil {
			return err
		}
		for _, checkEvent := range events {
			checkEvent.ItemID = itemID
			checkEvent.RunID = runID
			checkEvent.StageID = stageID
			checkEvent.Round = round
			body, err := json.Marshal(checkEvent)
			if err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{Kind: checkEvent.Kind, ObjectType: "item", ObjectID: &objectID, Payload: body, At: at}); err != nil {
				return err
			}
		}
		return nil
	})
}

type checkRoundHandlers struct{}

func (checkRoundHandlers) IsCheckRound(context.Context, BeginRoundInput) (bool, error) {
	return true, nil
}
func (checkRoundHandlers) IsCheckPass(_ context.Context, in SettleRoundInput) (bool, error) {
	return in.Outcome == OutcomePass, nil
}
func (checkRoundHandlers) IsCheckFindings(_ context.Context, in SettleRoundInput) (bool, error) {
	return in.Outcome == OutcomeFindings, nil
}
func (checkRoundHandlers) IsCheckHold(_ context.Context, in SettleRoundInput) (bool, error) {
	return in.Outcome != "" && in.Outcome != OutcomePass && in.Outcome != OutcomeFindings, nil
}
func (checkRoundHandlers) BeginCheckRound(_ context.Context, in BeginRoundInput) (BeginRoundOutput, error) {
	return BeginRoundOutput{Round: in.Round}, nil
}
func (checkRoundHandlers) SettleCheckRound(_ context.Context, in SettleRoundInput) (SettleRoundOutput, error) {
	if in.Outcome == "" {
		return SettleRoundOutput{}, errors.New("checkloop: empty outcome")
	}
	return SettleRoundOutput{Outcome: in.Outcome}, nil
}

// HoldReason maps a terminal engine outcome to the existing drain hold surface.
func HoldReason(outcome string) (string, bool) {
	switch outcome {
	case OutcomeInfraStalled:
		return "gate-stalled", true
	case OutcomeConfigHold:
		return "settle-failed", true
	case OutcomeJudgeUnreadable:
		return "judge-unreadable", true
	case OutcomeRepeatedFinding:
		return "owner-stop", true
	case OutcomeHardFail:
		return "settle-failed", true
	default:
		return "", false
	}
}
