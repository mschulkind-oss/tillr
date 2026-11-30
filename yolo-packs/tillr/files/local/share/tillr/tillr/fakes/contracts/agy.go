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
	var doc object
	if err := dec.Decode(&doc); err != nil {
		return Summary{}, fmt.Errorf("agy output is not one JSON document: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Summary{}, errors.New("agy output holds more than one JSON document or trailing text")
	}
	if err := requireAll("agy", doc,
		keyRule{"status", nonEmptyString, "a non-empty string"},
		keyRule{"conversation_id", isUUID, "a UUID"},
		keyRule{"duration_seconds", isNumber, "a number"},
		keyRule{"num_turns", isInteger, "an integer"},
		keyRule{"usage", isObject, "an object"},
		keyRule{"denied_actions", isArray, "an array"},
		keyRule{"response", isString, "a string"}); err != nil {
		return Summary{}, err
	}
	for _, k := range []string{"input_tokens", "output_tokens", "thinking_tokens", "cache_read_tokens"} {
		if err := require("agy usage", child(doc, "usage"), k, isInteger, "an integer"); err != nil {
			return Summary{}, err
		}
	}
	return Summary{Terminal: doc["status"].(string), Records: 1}, nil
}
