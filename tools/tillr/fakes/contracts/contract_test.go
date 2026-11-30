package contracts

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// runDir is tools/tillr-run, the home of the recorded corpus.
const runDir = "../../../tillr-run"

func readRun(t *testing.T, rel string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(runDir, rel))
	if err != nil {
		t.Fatalf("recorded fixture %s: %v", rel, err)
	}
	return b
}

// recorded lists every stream under backends/*/testdata, the contract that must
// accept it, and how the stream ends ("" is a crash-truncated prefix).
var recorded = []struct {
	file     string
	contract Contract
	terminal string
}{
	{"backends/claude/testdata/complete.jsonl", ClaudeDialectContract{}, "result"},
	{"backends/claude/testdata/rate-limited.jsonl", ClaudeDialectContract{}, "result"},
	{"backends/claude/testdata/truncated.jsonl", ClaudeDialectContract{}, ""},
	{"backends/pi/testdata/complete.jsonl", PiDialectContract{}, "agent_end"},
	{"backends/pi/testdata/truncated.jsonl", PiDialectContract{}, ""},
	{"backends/pi/testdata/repeating-call-request-b13084fe3e.jsonl", PiDialectContract{}, "loop_detected"},
	{"backends/pi/testdata/repeating-call-landing-call-delivery-tests.jsonl", PiDialectContract{}, "loop_detected"},
	{"backends/agy/testdata/complete.json", AgyDialectContract{}, "SUCCESS"},
	{"backends/agy/testdata/truncated.json", AgyDialectContract{}, "SUCCESS"},
	{"backends/muse/testdata/complete.jsonl", MuseDialectContract{}, "completed"},
	{"backends/muse/testdata/truncated.jsonl", MuseDialectContract{}, ""},
}

func sharedFixtures(t *testing.T) SharedFixtures {
	t.Helper()
	root := filepath.Join(runDir, "contract")
	fx := SharedFixtures{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(root, p)
		fx[filepath.ToSlash(rel)] = b
		return err
	})
	if err != nil || len(fx) == 0 {
		t.Fatalf("reading shared contract fixtures: %v (%d files)", err, len(fx))
	}
	return fx
}

// frame encodes one eventstream frame with string headers.
func frame(t *testing.T, headers map[string]string, payload string) []byte {
	t.Helper()
	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	sort.Strings(names)
	var hb bytes.Buffer
	for _, k := range names {
		hb.WriteByte(byte(len(k)))
		hb.WriteString(k)
		hb.WriteByte(7)
		var l [2]byte
		binary.BigEndian.PutUint16(l[:], uint16(len(headers[k])))
		hb.Write(l[:])
		hb.WriteString(headers[k])
	}
	total := 12 + hb.Len() + len(payload) + 4
	var b bytes.Buffer
	var u [4]byte
	binary.BigEndian.PutUint32(u[:], uint32(total))
	b.Write(u[:])
	binary.BigEndian.PutUint32(u[:], uint32(hb.Len()))
	b.Write(u[:])
	binary.BigEndian.PutUint32(u[:], crc32.ChecksumIEEE(b.Bytes()))
	b.Write(u[:])
	b.Write(hb.Bytes())
	b.WriteString(payload)
	binary.BigEndian.PutUint32(u[:], crc32.ChecksumIEEE(b.Bytes()))
	b.Write(u[:])
	return b.Bytes()
}

func event(t *testing.T, name, payload string) []byte {
	return frame(t, map[string]string{":message-type": "event", ":event-type": name, ":content-type": "application/json"}, payload)
}

func bedrockStream(t *testing.T) [][]byte {
	return [][]byte{
		event(t, "messageStart", `{"role":"assistant"}`),
		event(t, "contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"hello"}}`),
		event(t, "contentBlockStop", `{"contentBlockIndex":0}`),
		event(t, "messageStop", `{"stopReason":"end_turn"}`),
		event(t, "metadata", `{"usage":{"inputTokens":3,"outputTokens":2}}`),
	}
}

const (
	sid     = "11111111-1111-4111-8111-111111111111"
	loopReq = `{"session_id":"` + sid + `","model":"m","messages":[` +
		`{"role":"user","content":[{"type":"text","text":"go"}]},` +
		`{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"bash"}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}]}`
	loopSSE = "data: {\"type\":\"delta\",\"delta\":{\"type\":\"text_delta\",\"delta\":\"hi\"}}\n\n" +
		"data: {\"type\":\"response\",\"response\":{\"content\":[{\"type\":\"text\",\"text\":\"hi\"}],\"usage\":{\"input\":1}}}\n\n"
	loopSession = `{"type":"session","session_id":"` + sid + `","started_at":"2026-11-27T10:00:00Z","backend":"native","model":"m"}
{"type":"message","timestamp":"2026-11-27T10:00:01Z","message":{"role":"user","content":[{"type":"text","text":"go"}]}}
{"type":"message","timestamp":"2026-11-27T10:00:02Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"bash"}]}}
{"type":"message","timestamp":"2026-11-27T10:00:03Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}
`
)

func TestDialectContractsAcceptRecordedCorpus(t *testing.T) {
	covered := map[string]bool{}
	for _, c := range recorded {
		covered[c.file] = true
		t.Run(c.file, func(t *testing.T) {
			sum, err := c.contract.Validate(readRun(t, c.file))
			if err != nil {
				t.Fatalf("%s rejects a real recorded stream: %v", c.contract.Name(), err)
			}
			if sum.Terminal != c.terminal {
				t.Fatalf("terminal = %q, want %q", sum.Terminal, c.terminal)
			}
		})
	}
	// A new recorded stream with no contract binding fails here, so the corpus
	// cannot grow past what the contracts are proved against.
	for _, dialect := range []string{"claude", "pi", "agy", "muse"} {
		files, _ := filepath.Glob(filepath.Join(runDir, "backends", dialect, "testdata", "*.json*"))
		for _, f := range files {
			rel, _ := filepath.Rel(runDir, f)
			rel = filepath.ToSlash(rel)
			if !covered[rel] && !strings.HasSuffix(rel, "obstacle-cases.json") {
				t.Errorf("recorded fixture %s is not bound to a DialectContract", rel)
			}
		}
	}

	t.Run("shared contract fixtures", func(t *testing.T) {
		if err := ValidateSharedFixtures(sharedFixtures(t)); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("native loopback", func(t *testing.T) {
		lb := LoopbackContract{}
		if err := lb.ValidateRequest([]byte(loopReq)); err != nil {
			t.Fatalf("request: %v", err)
		}
		if sum, err := lb.Validate([]byte(loopSSE)); err != nil || sum.Terminal != "response" {
			t.Fatalf("sse: %+v %v", sum, err)
		}
		if _, err := lb.Validate([]byte(strings.SplitAfter(loopSSE, "\n\n")[0])); err != nil {
			t.Fatalf("cut sse stream: %v", err)
		}
		if _, err := lb.ValidateSession([]byte(loopSession)); err != nil {
			t.Fatalf("session: %v", err)
		}
	})

	t.Run("native bedrock eventstream", func(t *testing.T) {
		bc := BedrockEventStreamContract{}
		sum, err := bc.Validate(bytes.Join(bedrockStream(t), nil))
		if err != nil || sum.Terminal != "metadata" || sum.Records != 5 {
			t.Fatalf("stream: %+v %v", sum, err)
		}
		exc := frame(t, map[string]string{":message-type": "exception", ":exception-type": "throttlingException"}, `{"message":"Rate exceeded"}`)
		if sum, err := bc.Validate(exc); err != nil || sum.Terminal != "exception:throttlingException" {
			t.Fatalf("exception: %+v %v", sum, err)
		}
		for _, auth := range []string{
			"Bearer tok",
			"AWS4-HMAC-SHA256 Credential=AKID/20261127/us-east-1/bedrock/aws4_request, SignedHeaders=host;x-amz-date, Signature=abc",
		} {
			if err := bc.ValidateHeaders(http.Header{"Authorization": {auth}}); err != nil {
				t.Fatalf("%q: %v", auth, err)
			}
		}
	})

	t.Run("pi landing offer", func(t *testing.T) {
		if err := ValidateLandingOffer([]byte("{\n \"call\": \"land\"\n}\n")); err != nil {
			t.Fatal(err)
		}
	})
}

// A mutation turns one valid artifact into an invalid one.
type mutation struct {
	name string
	fn   func(t *testing.T, data []byte) []byte
}

func splitLines(data []byte) []string {
	return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
}

func joinLines(lines []string) []byte { return []byte(strings.Join(lines, "\n") + "\n") }

// editLine rewrites JSON line i with fn, which may delete or retype keys.
func editLine(i int, fn func(object)) func(*testing.T, []byte) []byte {
	return func(t *testing.T, data []byte) []byte {
		lines := splitLines(data)
		var obj object
		if err := json.Unmarshal([]byte(lines[i]), &obj); err != nil {
			t.Fatalf("line %d is not JSON: %v", i, err)
		}
		fn(obj)
		b, _ := json.Marshal(obj)
		lines[i] = string(b)
		return joinLines(lines)
	}
}

func swapLines(i, j int) func(*testing.T, []byte) []byte {
	return func(_ *testing.T, data []byte) []byte {
		lines := splitLines(data)
		lines[i], lines[j] = lines[j], lines[i]
		return joinLines(lines)
	}
}

func dropLine(i int) func(*testing.T, []byte) []byte {
	return func(_ *testing.T, data []byte) []byte {
		lines := splitLines(data)
		return joinLines(append(lines[:i:i], lines[i+1:]...))
	}
}

func injectJunk(i int) func(*testing.T, []byte) []byte {
	return func(_ *testing.T, data []byte) []byte {
		lines := splitLines(data)
		out := append(append([]string{}, lines[:i]...), "WARNING: not json at all")
		return joinLines(append(out, lines[i:]...))
	}
}

func del(path ...string) func(object) {
	return func(o object) {
		for _, k := range path[:len(path)-1] {
			o = child(o, k)
		}
		delete(o, path[len(path)-1])
	}
}

func set(v any, path ...string) func(object) {
	return func(o object) {
		for _, k := range path[:len(path)-1] {
			o = child(o, k)
		}
		o[path[len(path)-1]] = v
	}
}

func TestDialectContractsRejectMutatedFixtures(t *testing.T) {
	cases := []struct {
		file      string
		contract  Contract
		mutations []mutation
	}{
		{"backends/claude/testdata/complete.jsonl", ClaudeDialectContract{}, []mutation{
			{"structural: init loses session_id", editLine(1, del("session_id"))},
			{"structural: result loses is_error", editLine(8, del("is_error"))},
			{"structural: assistant loses usage", editLine(2, del("message", "usage"))},
			{"structural: rate_limit_event loses resetsAt", editLine(5, del("rate_limit_info", "resetsAt"))},
			{"order: assistant before init", swapLines(1, 2)},
			{"order: record after result", swapLines(7, 8)},
			{"id pairing: tool_result answers an unknown id", editLine(4, func(o object) {
				child(o, "message")["content"].([]any)[0].(object)["tool_use_id"] = "toolu_other"
			})},
			{"id pairing: tool_use never answered before result", dropLine(4)},
			{"id pairing: assistant session_id differs", editLine(2, set("99999999-9999-4999-8999-999999999999", "session_id"))},
			{"non-JSON line", injectJunk(3)},
		}},
		{"backends/pi/testdata/complete.jsonl", PiDialectContract{}, []mutation{
			{"structural: session loses version", editLine(0, del("version"))},
			{"structural: session id is not a UUID", editLine(0, set("nope", "id"))},
			{"structural: turn_end loses cacheRead", editLine(6, del("message", "usage", "cacheRead"))},
			{"structural: turn_end loses cost.total", editLine(7, del("message", "usage", "cost", "total"))},
			{"order: message_end before message_start", swapLines(1, 5)},
			{"order: session record not first", swapLines(0, 1)},
			{"id pairing: message_end names another message", editLine(5, set("m9", "message", "id"))},
			{"id pairing: message never ended", dropLine(5)},
			{"non-JSON line", injectJunk(4)},
		}},
		{"backends/pi/testdata/repeating-call-request-b13084fe3e.jsonl", PiDialectContract{}, []mutation{
			{"order: tool end before its start", swapLines(1, 2)},
			{"id pairing: tool end names another call", editLine(2, set("call_other", "toolCallId"))},
			{"order: record after agent_end", swapLines(19, 20)},
			{"non-JSON line", injectJunk(5)},
		}},
		{"backends/agy/testdata/complete.json", AgyDialectContract{}, []mutation{
			{"structural: conversation_id missing", func(t *testing.T, d []byte) []byte { return jsonDoc(t, d, del("conversation_id")) }},
			{"structural: usage loses cache_read_tokens", func(t *testing.T, d []byte) []byte { return jsonDoc(t, d, del("usage", "cache_read_tokens")) }},
			{"structural: num_turns is a string", func(t *testing.T, d []byte) []byte { return jsonDoc(t, d, set("2", "num_turns")) }},
			{"structural: denied_actions is not an array", func(t *testing.T, d []byte) []byte { return jsonDoc(t, d, set("none", "denied_actions")) }},
			{"non-JSON line after the document", func(_ *testing.T, d []byte) []byte { return append(d, "agy: done\n"...) }},
			{"document cut mid-way", func(_ *testing.T, d []byte) []byte { return d[:len(d)/2] }},
		}},
		{"backends/muse/testdata/complete.jsonl", MuseDialectContract{}, []mutation{
			{"structural: envelope loses sequence", editLine(2, del("sequence"))},
			{"structural: envelope loses schema_version", editLine(0, del("schema_version"))},
			{"structural: unknown payload_type", editLine(2, set("run.mystery", "payload_type"))},
			{"order: output deltas transposed", swapLines(2, 3)},
			{"order: terminal before usage", swapLines(5, 6)},
			{"id pairing: stream id differs", editLine(3, set("22222222-2222-7222-8222-222222222222", "stream", "id"))},
			{"id pairing: causation_id differs", editLine(3, set("018f0000-0000-7000-8000-0000000000aa", "causation_id"))},
			{"non-JSON line", injectJunk(3)},
		}},
	}
	for _, c := range cases {
		original := readRun(t, c.file)
		if _, err := c.contract.Validate(original); err != nil {
			t.Fatalf("%s: unmutated fixture must pass first: %v", c.file, err)
		}
		for _, m := range c.mutations {
			t.Run(c.contract.Name()+"/"+m.name, func(t *testing.T) {
				if _, err := c.contract.Validate(m.fn(t, bytes.Clone(original))); err == nil {
					t.Fatalf("%s accepted a mutated %s", c.contract.Name(), c.file)
				}
			})
		}
	}

	t.Run("claude: non-JSON line is named as such", func(t *testing.T) {
		_, err := ClaudeDialectContract{}.Validate(injectJunk(3)(t, readRun(t, "backends/claude/testdata/complete.jsonl")))
		if err == nil || !strings.Contains(err.Error(), errNonJSON.Error()) {
			t.Fatalf("error %v should name the non-JSON line", err)
		}
	})

	t.Run("shared contract fixtures", func(t *testing.T) {
		base := sharedFixtures(t)
		rewrite := func(file string, fn func(string) string) SharedFixtures {
			fx := SharedFixtures{}
			for k, v := range base {
				fx[k] = v
			}
			fx[file] = []byte(fn(string(base[file])))
			return fx
		}
		cases := map[string]SharedFixtures{
			"header key dropped": rewrite("report/done.md", func(s string) string { return strings.Replace(s, "events: 11\n", "", 1) }),
			"header keys transposed": rewrite("report/done.md", func(s string) string {
				return strings.Replace(s, "model: model-x\nroute: main\n", "route: main\nmodel: model-x\n", 1)
			}),
			"footer example wrong":      rewrite("footer/examples.txt", func(s string) string { return strings.Replace(s, "-> done", "-> blocked", 1) }),
			"footer name unknown":       rewrite("footer/examples.txt", func(s string) string { return strings.Replace(s, "-> done", "-> finished", 1) }),
			"provides names no file":    rewrite("provides", func(s string) string { return strings.Replace(s, "exit-codes.txt", "exit-codez.txt", 1) }),
			"exit code not a number":    rewrite("exit-codes.txt", func(s string) string { return strings.Replace(s, "124", "onetwofour", 1) }),
			"obstacle entry malformed":  rewrite("obstacle/fields.txt", func(s string) string { return strings.Replace(s, "access: MISSING EVIDENCE", "access", 1) }),
			"ending capability emptied": rewrite("places/ending-capability.txt", func(string) string { return "footer\n" }),
		}
		for name, fx := range cases {
			if err := ValidateSharedFixtures(fx); err == nil {
				t.Errorf("%s: mutated shared fixtures were accepted", name)
			}
		}
	})

	t.Run("native loopback", func(t *testing.T) {
		lb := LoopbackContract{}
		reqs := map[string]string{
			"structural: session_id not a UUID":  strings.Replace(loopReq, sid, "abc", 1),
			"structural: model dropped":          strings.Replace(loopReq, `"model":"m",`, "", 1),
			"order: assistant first":             strings.Replace(strings.Replace(loopReq, `"role":"user","content":[{"type":"text"`, `"role":"zzz","content":[{"type":"text"`, 1), `"role":"zzz"`, `"role":"assistant"`, 1),
			"id pairing: tool_result id differs": strings.Replace(loopReq, `"tool_use_id":"t1"`, `"tool_use_id":"t2"`, 1),
			"non-JSON body":                      "model: m",
		}
		for name, body := range reqs {
			if err := lb.ValidateRequest([]byte(body)); err == nil {
				t.Errorf("request %s accepted", name)
			}
		}
		sse := map[string]string{
			"non-JSON data line":               strings.Replace(loopSSE, `{"type":"delta"`, `not json {"type":"delta"`, 1),
			"missing data prefix":              strings.Replace(loopSSE, "data: ", "", 1),
			"order: event after response":      loopSSE + strings.SplitAfter(loopSSE, "\n\n")[0],
			"structural: response loses usage": strings.Replace(loopSSE, `,"usage":{"input":1}`, "", 1),
			"structural: no final blank line":  strings.TrimSuffix(loopSSE, "\n"),
		}
		for name, body := range sse {
			if _, err := lb.Validate([]byte(body)); err == nil {
				t.Errorf("sse %s accepted", name)
			}
		}
		sess := map[string]string{
			"structural: header loses session_id": strings.Replace(loopSession, `"session_id":"`+sid+`",`, "", 1),
			"id pairing: tool_result id differs":  strings.Replace(loopSession, `"tool_use_id":"t1"`, `"tool_use_id":"t9"`, 1),
			"non-JSON line":                       loopSession + "garbage\n",
		}
		for name, body := range sess {
			if _, err := lb.ValidateSession([]byte(body)); err == nil {
				t.Errorf("session %s accepted", name)
			}
		}
	})

	t.Run("native bedrock eventstream", func(t *testing.T) {
		bc := BedrockEventStreamContract{}
		frames := bedrockStream(t)
		join := func(fs ...[]byte) []byte { return bytes.Join(fs, nil) }
		flip := func(b []byte, at int) []byte { b = bytes.Clone(b); b[at] ^= 0xFF; return b }
		bad := map[string][]byte{
			"CRC32: prelude checksum corrupted":       join(flip(frames[0], 9), frames[1]),
			"CRC32: message checksum corrupted":       join(frames[0], flip(frames[1], len(frames[1])-1)),
			"CRC32: payload byte corrupted":           join(frames[0], flip(frames[1], len(frames[1])-8)),
			"structural: frame cut mid-body":          join(frames[0], frames[1][:len(frames[1])-3]),
			"structural: payload not JSON":            join(event(t, "messageStart", "oops")),
			"structural: unknown event type":          join(event(t, "mystery", `{}`)),
			"structural: delta loses its block index": join(frames[0], event(t, "contentBlockDelta", `{"delta":{}}`)),
			"order: messageStop before messageStart":  join(frames[3], frames[0]),
			"order: delta after messageStop":          join(frames[0], frames[3], frames[1]),
			"order: frame after metadata":             join(frames...),
			"non-JSON: raw text":                      []byte("data: hello\n"),
		}
		bad["order: frame after metadata"] = join(append(append([][]byte{}, frames...), frames[1])...)
		for name, data := range bad {
			if _, err := bc.Validate(data); err == nil {
				t.Errorf("%s accepted", name)
			}
		}
		for name, auth := range map[string]string{"": "", "Basic": "Basic x", "bare Bearer": "Bearer ", "SigV4 without signature": "AWS4-HMAC-SHA256 Credential=a, SignedHeaders=b"} {
			if err := bc.ValidateHeaders(http.Header{"Authorization": {auth}}); err == nil {
				t.Errorf("Authorization %q accepted", name)
			}
		}
	})

	t.Run("pi landing offer", func(t *testing.T) {
		for _, bad := range []string{"", "{}", "not json", "[1]"} {
			if ValidateLandingOffer([]byte(bad)) == nil {
				t.Errorf("landing offer %q accepted", bad)
			}
		}
	})

	// Every contract must also refuse empty output.
	for _, c := range All() {
		if _, err := c.Validate(nil); err == nil {
			t.Errorf("%s accepted empty output", c.Name())
		}
	}
}

// jsonDoc applies fn to a single-document JSON fixture.
func jsonDoc(t *testing.T, data []byte, fn func(object)) []byte {
	t.Helper()
	var obj object
	if err := json.Unmarshal(data, &obj); err != nil {
		t.Fatal(err)
	}
	fn(obj)
	b, _ := json.MarshalIndent(obj, "", "  ")
	return b
}
