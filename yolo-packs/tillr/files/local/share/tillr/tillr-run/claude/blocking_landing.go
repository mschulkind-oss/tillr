package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	LandingOfferFile   = "landing-offer.json"
	LandingAnswerFile  = "landing-answer.json"
	LandingSettledFile = "landing-settled.json"
)

var errBlockingRecordJSON = errors.New("invalid blocking JSON record")

// LandingResponseOutcome identifies the durable record that completed a blocked call.
type LandingResponseOutcome string

const (
	LandingResponseAnswer  LandingResponseOutcome = "answer"
	LandingResponseSettled LandingResponseOutcome = "settled"
)

// LandingResponse is the MCP-facing interpretation of a call's durable terminal record.
type LandingResponse struct {
	CallID  string
	Outcome LandingResponseOutcome
	Text    string
	IsError bool
}

// AwaitLandingResponse waits for an answer or settlement belonging to callID.
// Terminal records for another call remain stale and are not consumed.
func AwaitLandingResponse(ctx context.Context, durableDir, callID string, pollInterval time.Duration) (LandingResponse, error) {
	callID = strings.TrimSpace(callID)
	if callID == "" {
		return LandingResponse{}, errors.New("await landing response: call_id is required")
	}
	if pollInterval <= 0 {
		return LandingResponse{}, errors.New("await landing response: poll interval must be positive")
	}
	if err := ctx.Err(); err != nil {
		return LandingResponse{}, err
	}

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		response, ready, err := landingResponse(durableDir, callID)
		if err != nil {
			return LandingResponse{}, err
		}
		if ready {
			return response, nil
		}

		select {
		case <-ctx.Done():
			return LandingResponse{}, ctx.Err()
		case <-ticker.C:
		}
	}
}

// IsBlockingCallPending implements the wall/idle timer pause predicate for
// call-blocks: an active offer is pending only until its exact call_id terminates.
func IsBlockingCallPending(durableDir string) bool {
	offer, err := readBlockingRecord(filepath.Join(durableDir, LandingOfferFile))
	if err != nil || offer == nil {
		return false
	}
	callID := strings.TrimSpace(strField(offer, "call_id"))
	if callID == "" {
		return false
	}
	for _, name := range []string{LandingAnswerFile, LandingSettledFile} {
		record, err := readBlockingRecord(filepath.Join(durableDir, name))
		if err == nil && record != nil && strField(record, "call_id") == callID {
			return false
		}
	}
	return true
}

func landingResponse(durableDir, callID string) (LandingResponse, bool, error) {
	answer, err := readLandingRecord(filepath.Join(durableDir, LandingAnswerFile))
	if err != nil {
		return LandingResponse{}, false, fmt.Errorf("reading landing answer: %w", err)
	}
	settled, err := readLandingRecord(filepath.Join(durableDir, LandingSettledFile))
	if err != nil {
		return LandingResponse{}, false, fmt.Errorf("reading landing settlement: %w", err)
	}

	answerMatches := strField(answer, "call_id") == callID
	settledMatches := strField(settled, "call_id") == callID
	if answerMatches && settledMatches {
		return LandingResponse{}, false, fmt.Errorf("landing call %q has both answer and settlement records", callID)
	}
	if answerMatches {
		text := strField(answer, "text")
		kind := strField(answer, "kind")
		if strings.TrimSpace(text) == "" {
			return LandingResponse{}, false, fmt.Errorf("landing answer for call %q is malformed", callID)
		}
		return LandingResponse{
			CallID:  callID,
			Outcome: LandingResponseAnswer,
			Text:    text,
			IsError: kind != "surfaced",
		}, true, nil
	}
	if settledMatches {
		return LandingResponse{
			CallID:  callID,
			Outcome: LandingResponseSettled,
			Text:    "Landing settled.",
			IsError: false,
		}, true, nil
	}
	return LandingResponse{}, false, nil
}

func readLandingRecord(path string) (map[string]any, error) {
	record, err := readBlockingRecord(path)
	if errors.Is(err, errBlockingRecordJSON) {
		return nil, nil
	}
	return record, err
}

func readBlockingRecord(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var record map[string]any
	if err := json.Unmarshal(raw, &record); err != nil {
		return nil, fmt.Errorf("%w: %w", errBlockingRecordJSON, err)
	}
	if record == nil {
		return nil, fmt.Errorf("%w: expected a JSON object", errBlockingRecordJSON)
	}
	return record, nil
}
