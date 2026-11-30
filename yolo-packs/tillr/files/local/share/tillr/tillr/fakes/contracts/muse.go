package contracts

import (
	"fmt"
	"regexp"
)

var museBanner = regexp.MustCompile(`^muse: workspace root: \S.* \(explicit\)$`)

// MuseDialectContract validates `muse exec --json` output: the allowed
// "muse: workspace root: <path> (explicit)" banner line plus schema_version 1
// envelopes that share one session stream and one causation id, carry sequence
// numbers 1..N, start with run.lifecycle.started and end with a terminal
// record. A stream cut before the terminal record is a crash and is accepted
// as a prefix.
type MuseDialectContract struct{}

func (MuseDialectContract) Dialect() string { return "muse" }
func (MuseDialectContract) Name() string    { return "MuseDialectContract" }

func (MuseDialectContract) Validate(data []byte) (Summary, error) {
	lines, err := parseJSONLines(data, func(s string) bool { return museBanner.MatchString(s) })
	if err != nil {
		return Summary{}, err
	}
	var stream, causation, terminal string
	for i, l := range lines {
		where := fmt.Sprintf("line %d", l.n)
		if terminal != "" {
			return Summary{}, fmt.Errorf("%s: envelope after the terminal record", where)
		}
		if err := requireAll(where, l.obj,
			keyRule{"schema_version", func(v any) bool { return v == float64(1) }, "1"},
			keyRule{"id", nonEmptyString, "a non-empty string"},
			keyRule{"stream", isObject, "an object"},
			keyRule{"record_type", nonEmptyString, "a non-empty string"},
			keyRule{"payload_type", nonEmptyString, "a non-empty string"},
			keyRule{"payload", isObject, "an object"},
			keyRule{"causation_id", nonEmptyString, "a non-empty string"}); err != nil {
			return Summary{}, err
		}
		st := child(l.obj, "stream")
		if st["kind"] != "session" || !isUUID(st["id"]) {
			return Summary{}, fmt.Errorf("%s: stream must be {kind: session, id: <uuid>}", where)
		}
		if seq, _ := l.obj["sequence"].(float64); seq != float64(i+1) {
			return Summary{}, fmt.Errorf("%s: sequence %v, want %d", where, l.obj["sequence"], i+1)
		}
		sid, _ := st["id"].(string)
		cid, _ := l.obj["causation_id"].(string)
		if i == 0 {
			stream, causation = sid, cid
		} else if sid != stream || cid != causation {
			return Summary{}, fmt.Errorf("%s: stream id or causation_id differs from the first envelope", where)
		}
		payloadType, _ := l.obj["payload_type"].(string)
		if (i == 0) != (payloadType == "run.lifecycle.started") {
			return Summary{}, fmt.Errorf("%s: run.lifecycle.started must be the first envelope and only the first, got %q", where, payloadType)
		}
		switch payloadType {
		case "run.lifecycle.started", "run.usage":
		case "run.output.delta":
			if l.obj["record_type"] != "status" {
				return Summary{}, fmt.Errorf("%s: run.output.delta must have record_type \"status\"", where)
			}
			if err := require(where+" payload", child(l.obj, "payload"), "text", isString, "a string"); err != nil {
				return Summary{}, err
			}
		case "run.terminal.completed", "run.terminal.failed":
			terminal = payloadType[len("run.terminal."):]
		default:
			return Summary{}, fmt.Errorf("%s: unknown payload_type %q", where, payloadType)
		}
	}
	return Summary{Terminal: terminal, Records: len(lines)}, nil
}
