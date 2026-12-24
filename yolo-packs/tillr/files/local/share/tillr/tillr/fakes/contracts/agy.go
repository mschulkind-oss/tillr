package contracts

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// AgyDialectContract validates the single JSON envelope `agy --print
// --output-format json` prints. Exit status is not part of the stream, so a
// non-SUCCESS status is the only failure this contract can see; a crash that
// leaves a half-written document is not valid JSON and is rejected.
type AgyDialectContract struct{}

func (AgyDialectContract) Dialect() string { return "agy" }
func (AgyDialectContract) Name() string    { return "AgyDialectContract" }

func (AgyDialectContract) Validate(data []byte) (Summary, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	var docs []object
	for {
		var doc object
		if err := dec.Decode(&doc); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return Summary{}, fmt.Errorf("agy output is not valid JSON: %w", err)
		}
		if doc == nil {
			return Summary{}, errors.New("agy output contains null JSON value")
		}
		docs = append(docs, doc)
	}
	if len(docs) == 0 {
		return Summary{}, errors.New("agy output is empty")
	}

	// Single legacy JSON envelope (used by historical complete.json fixtures).
	if len(docs) == 1 {
		if _, hasEvent := docs[0]["event"]; !hasEvent {
			if err := validateAgyResultEnvelope(docs[0]); err != nil {
				return Summary{}, err
			}
			return Summary{Terminal: docs[0]["status"].(string), Records: 1}, nil
		}
	}

	var terminal string
	for _, doc := range docs {
		ev, ok := doc["event"].(string)
		if !ok || ev == "" {
			return Summary{}, errors.New("agy stream-json record missing non-empty event")
		}
		if ev == "result" {
			res, ok := doc["result"].(map[string]any)
			if !ok || res == nil {
				return Summary{}, errors.New("agy stream-json result event missing result object")
			}
			if err := validateAgyResultEnvelope(res); err != nil {
				return Summary{}, err
			}
			terminal = res["status"].(string)
		}
	}
	if terminal == "" {
		return Summary{}, errors.New("agy stream-json output missing result event")
	}
	return Summary{Terminal: terminal, Records: len(docs)}, nil
}

func validateAgyResultEnvelope(doc object) error {
	if err := requireAll("agy", doc,
		keyRule{"status", nonEmptyString, "a non-empty string"},
		keyRule{"conversation_id", isUUID, "a UUID"},
		keyRule{"duration_seconds", isNumber, "a number"},
		keyRule{"num_turns", isInteger, "an integer"},
		keyRule{"usage", isObject, "an object"},
		keyRule{"denied_actions", isArray, "an array"},
		keyRule{"response", isString, "a string"}); err != nil {
		return err
	}
	for _, k := range []string{"input_tokens", "output_tokens", "thinking_tokens", "cache_read_tokens"} {
		if err := require("agy usage", child(doc, "usage"), k, isInteger, "an integer"); err != nil {
			return err
		}
	}
	return nil
}
