package contracts

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"net/http"
	"strings"
)

// LoopbackContract validates the native adapter's loopback provider wire: the
// TurnRequest the agent posts, the `data: <event>` SSE stream the provider
// answers with, and the sessions/<session-id>.jsonl transcript the agent
// keeps. Validate checks the SSE stream.
type LoopbackContract struct{}

func (LoopbackContract) Dialect() string { return "native" }
func (LoopbackContract) Name() string    { return "LoopbackContract" }

// ValidateRequest checks one TurnRequest body: a UUID session_id, a model,
// strict user/assistant alternation starting and ending with user, and every
// assistant tool_use answered by a tool_result with the same tool_use_id in the
// very next user message.
func (LoopbackContract) ValidateRequest(body []byte) error {
	var req object
	if err := json.Unmarshal(body, &req); err != nil || req == nil {
		return fmt.Errorf("TurnRequest is not a JSON object: %v", err)
	}
	if err := requireAll("TurnRequest", req,
		keyRule{"session_id", isUUID, "a UUID"},
		keyRule{"model", nonEmptyString, "a non-empty string"},
		keyRule{"messages", isArray, "an array"}); err != nil {
		return err
	}
	var msgs []object
	for _, m := range req["messages"].([]any) {
		mo, _ := m.(object)
		msgs = append(msgs, mo)
	}
	if len(msgs) == 0 || msgs[len(msgs)-1]["role"] != "user" {
		return errors.New("TurnRequest messages must end with a user message")
	}
	return checkTranscript(msgs)
}

// ValidateSession checks a native session transcript: a session header with a
// UUID session_id, then message entries that alternate and pair tool calls the
// way ValidateRequest requires. An assistant tool_use left unanswered at the
// very end is accepted, because the loop writes the answer on resume.
func (LoopbackContract) ValidateSession(data []byte) (Summary, error) {
	lines, err := parseJSONLines(data, nil)
	if err != nil {
		return Summary{}, err
	}
	head := lines[0].obj
	if head["type"] != "session" {
		return Summary{}, errors.New("first session record must have type \"session\"")
	}
	if err := requireAll("session header", head,
		keyRule{"session_id", isUUID, "a UUID"},
		keyRule{"started_at", isRFC3339, "an RFC 3339 timestamp"},
		keyRule{"backend", nonEmptyString, "a non-empty string"},
		keyRule{"model", nonEmptyString, "a non-empty string"}); err != nil {
		return Summary{}, err
	}
	var msgs []object
	for _, l := range lines[1:] {
		if l.obj["type"] != "message" {
			return Summary{}, fmt.Errorf("line %d: entry type must be \"message\"", l.n)
		}
		if err := require(fmt.Sprintf("line %d", l.n), l.obj, "timestamp", isRFC3339, "an RFC 3339 timestamp"); err != nil {
			return Summary{}, err
		}
		m := child(l.obj, "message")
		if m == nil {
			return Summary{}, fmt.Errorf("line %d: missing object key \"message\"", l.n)
		}
		msgs = append(msgs, m)
	}
	if err := checkTranscript(msgs); err != nil {
		return Summary{}, err
	}
	return Summary{Records: len(lines)}, nil
}

// checkTranscript enforces alternation and tool_use/tool_result pairing.
func checkTranscript(msgs []object) error {
	var pending []string
	for i, m := range msgs {
		want := "user"
		if i%2 == 1 {
			want = "assistant"
		}
		if m["role"] != want {
			return fmt.Errorf("message %d: role %v breaks user/assistant alternation, want %s", i, m["role"], want)
		}
		content, ok := m["content"].([]any)
		if !ok {
			return fmt.Errorf("message %d: content must be an array", i)
		}
		if want == "user" {
			answered := map[string]bool{}
			for _, b := range content {
				blk, _ := b.(object)
				if blk["type"] == "tool_result" {
					id, _ := blk["tool_use_id"].(string)
					answered[id] = true
				}
			}
			for _, id := range pending {
				if !answered[id] {
					return fmt.Errorf("message %d: tool_use %q has no tool_result in the next user message", i, id)
				}
				delete(answered, id)
			}
			if len(answered) > 0 {
				return fmt.Errorf("message %d: tool_result answers an id no tool_use asked for: %v", i, keys(answered))
			}
			pending = nil
			continue
		}
		for _, b := range content {
			blk, _ := b.(object)
			if blk["type"] != "tool_use" {
				continue
			}
			id, _ := blk["id"].(string)
			if id == "" {
				return fmt.Errorf("message %d: tool_use needs an id", i)
			}
			pending = append(pending, id)
		}
	}
	return nil
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// Validate checks one loopback SSE response: every record is `data: <event>`
// followed by a blank line, events are delta (with a typed text or thinking
// chunk), response (with content, usage) or error, and nothing follows the
// first response or error. A stream with neither is a cut stream.
func (LoopbackContract) Validate(data []byte) (Summary, error) {
	text := string(data)
	if strings.TrimSpace(text) == "" {
		return Summary{}, errors.New("empty SSE stream")
	}
	if !strings.HasSuffix(text, "\n\n") {
		return Summary{}, errors.New("SSE stream does not end with a blank line after its last record")
	}
	var terminal string
	records := 0
	for i, rec := range strings.Split(strings.TrimSuffix(text, "\n\n"), "\n\n") {
		where := fmt.Sprintf("SSE record %d", i+1)
		if terminal != "" {
			return Summary{}, fmt.Errorf("%s: record after the terminal %s event", where, terminal)
		}
		payload, ok := strings.CutPrefix(rec, "data: ")
		if !ok || strings.Contains(payload, "\n") {
			return Summary{}, fmt.Errorf("%s: not a single `data: <event>` line: %.60q", where, rec)
		}
		var ev object
		if err := json.Unmarshal([]byte(payload), &ev); err != nil || ev == nil {
			return Summary{}, fmt.Errorf("%s: %w: %.60q", where, errNonJSON, payload)
		}
		records++
		switch ev["type"] {
		case "delta":
			d := child(ev, "delta")
			if d == nil || (d["type"] != "text_delta" && d["type"] != "thinking_delta") || !isString(d["delta"]) {
				return Summary{}, fmt.Errorf("%s: delta needs {type: text_delta|thinking_delta, delta: <string>}", where)
			}
		case "response":
			r := child(ev, "response")
			if r == nil {
				return Summary{}, fmt.Errorf("%s: response event needs a response object", where)
			}
			if err := requireAll(where+" response", r,
				keyRule{"content", isArray, "an array"},
				keyRule{"usage", isObject, "an object"}); err != nil {
				return Summary{}, err
			}
			terminal = "response"
		case "error":
			if err := require(where, ev, "error", isString, "a string"); err != nil {
				return Summary{}, err
			}
			terminal = "error"
		default:
			return Summary{}, fmt.Errorf("%s: unknown event type %v", where, ev["type"])
		}
	}
	return Summary{Terminal: terminal, Records: records}, nil
}

// BedrockEventStreamContract validates the AWS application/vnd.amazon.eventstream
// body a Bedrock ConverseStream answer carries: every frame's prelude and
// message CRC32 must match, headers must name a known :event-type (or an
// :exception-type for an exception frame), payloads must be JSON objects, and
// frames must follow messageStart -> content blocks -> messageStop ->
// metadata. ValidateHeaders checks the request's Authorization header.
type BedrockEventStreamContract struct{}

func (BedrockEventStreamContract) Dialect() string { return "native" }
func (BedrockEventStreamContract) Name() string    { return "BedrockEventStreamContract" }

// ValidateHeaders accepts a SigV4 (AWS4-HMAC-SHA256 with Credential,
// SignedHeaders and Signature) or a Bearer Authorization header.
func (BedrockEventStreamContract) ValidateHeaders(h http.Header) error {
	auth := h.Get("Authorization")
	switch {
	case strings.HasPrefix(auth, "Bearer "):
		if strings.TrimSpace(strings.TrimPrefix(auth, "Bearer ")) == "" {
			return errors.New("empty Bearer token")
		}
		return nil
	case strings.HasPrefix(auth, "AWS4-HMAC-SHA256 "):
		for _, part := range []string{"Credential=", "SignedHeaders=", "Signature="} {
			if !strings.Contains(auth, part) {
				return fmt.Errorf("SigV4 Authorization lacks %s", part)
			}
		}
		return nil
	}
	return errors.New("Authorization is neither AWS4-HMAC-SHA256 nor Bearer")
}

var bedrockEvents = map[string]bool{
	"messageStart": true, "contentBlockStart": true, "contentBlockDelta": true,
	"contentBlockStop": true, "messageStop": true, "metadata": true,
}

func (BedrockEventStreamContract) Validate(data []byte) (Summary, error) {
	if len(data) == 0 {
		return Summary{}, errors.New("empty eventstream")
	}
	var (
		frames   int
		started  bool
		stopped  bool
		terminal string
	)
	for off := 0; off < len(data); frames++ {
		headers, payload, n, err := decodeFrame(data[off:])
		if err != nil {
			return Summary{}, fmt.Errorf("frame %d: %w", frames+1, err)
		}
		off += n
		where := fmt.Sprintf("frame %d", frames+1)
		if terminal != "" {
			return Summary{}, fmt.Errorf("%s: frame after the terminal %s frame", where, terminal)
		}
		var body object
		if err := json.Unmarshal(payload, &body); err != nil || body == nil {
			return Summary{}, fmt.Errorf("%s: payload is not a JSON object", where)
		}
		switch headers[":message-type"] {
		case "exception":
			if headers[":exception-type"] == "" {
				return Summary{}, fmt.Errorf("%s: exception frame lacks :exception-type", where)
			}
			terminal = "exception:" + headers[":exception-type"]
			continue
		case "event":
		default:
			return Summary{}, fmt.Errorf("%s: :message-type %q is neither event nor exception", where, headers[":message-type"])
		}
		ev := headers[":event-type"]
		if !bedrockEvents[ev] {
			return Summary{}, fmt.Errorf("%s: unknown :event-type %q", where, ev)
		}
		switch ev {
		case "messageStart":
			if started {
				return Summary{}, fmt.Errorf("%s: second messageStart", where)
			}
			started = true
		case "metadata":
			if !stopped {
				return Summary{}, fmt.Errorf("%s: metadata before messageStop", where)
			}
			terminal = "metadata"
		case "messageStop":
			if !started || stopped {
				return Summary{}, fmt.Errorf("%s: messageStop outside messageStart..", where)
			}
			stopped = true
		default:
			if !started || stopped {
				return Summary{}, fmt.Errorf("%s: %s outside messageStart..messageStop", where, ev)
			}
			if err := require(where, body, "contentBlockIndex", isInteger, "an integer"); err != nil {
				return Summary{}, err
			}
		}
	}
	return Summary{Terminal: terminal, Records: frames}, nil
}

// decodeFrame reads one eventstream frame, verifying both CRC32 checksums, and
// returns its string headers, payload and total length.
func decodeFrame(b []byte) (map[string]string, []byte, int, error) {
	const prelude = 12
	if len(b) < prelude+4 {
		return nil, nil, 0, errors.New("truncated prelude")
	}
	total := int(binary.BigEndian.Uint32(b[0:4]))
	hlen := int(binary.BigEndian.Uint32(b[4:8]))
	if crc32.ChecksumIEEE(b[:8]) != binary.BigEndian.Uint32(b[8:12]) {
		return nil, nil, 0, errors.New("prelude CRC32 mismatch")
	}
	if total < prelude+4 || hlen < 0 || prelude+hlen+4 > total {
		return nil, nil, 0, fmt.Errorf("impossible lengths total=%d headers=%d", total, hlen)
	}
	if len(b) < total {
		return nil, nil, 0, errors.New("truncated body")
	}
	if crc32.ChecksumIEEE(b[:total-4]) != binary.BigEndian.Uint32(b[total-4:total]) {
		return nil, nil, 0, errors.New("message CRC32 mismatch")
	}
	headers, err := decodeHeaders(b[prelude : prelude+hlen])
	if err != nil {
		return nil, nil, 0, err
	}
	return headers, b[prelude+hlen : total-4], total, nil
}

// decodeHeaders reads the typed header block, keeping string-valued headers.
func decodeHeaders(b []byte) (map[string]string, error) {
	out := map[string]string{}
	for len(b) > 0 {
		nl := int(b[0])
		if nl == 0 || len(b) < 1+nl+1 {
			return nil, errors.New("malformed header block")
		}
		name := string(b[1 : 1+nl])
		typ := b[1+nl]
		b = b[2+nl:]
		var size int
		switch typ {
		case 0, 1:
			size = 0
		case 2:
			size = 1
		case 3:
			size = 2
		case 4:
			size = 4
		case 5, 8:
			size = 8
		case 6, 7:
			if len(b) < 2 {
				return nil, errors.New("malformed header block")
			}
			size = 2 + int(binary.BigEndian.Uint16(b[:2]))
		case 9:
			size = 16
		default:
			return nil, fmt.Errorf("unknown header type %d", typ)
		}
		if len(b) < size {
			return nil, errors.New("malformed header block")
		}
		if typ == 7 {
			out[name] = string(bytes.Clone(b[2:size]))
		}
		b = b[size:]
	}
	return out, nil
}
