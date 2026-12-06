// Package contracts holds the executable DialectContract validators that bind
// every scripted fake to the real backend output tillr has recorded
// (docs/design/tillr-scripted-fakes.md, "Two-way DialectContract
// verification"). A validator accepts every recorded stream of its dialect and
// rejects structural, event-order, ID-pairing, non-JSON-line and CRC32
// corruptions of one.
package contracts

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Summary describes what a validator saw in an accepted stream.
type Summary struct {
	// Terminal names how the stream ended ("result", "agent_end", "parked",
	// "completed", "SUCCESS", "deferred", ...). It is empty when the stream is a
	// truncated prefix of a valid run, which is accepted because a crashed
	// backend leaves exactly that behind.
	Terminal string
	// Records counts the structured records (lines, frames or documents) read.
	Records int
}

// Contract validates one dialect's captured output.
type Contract interface {
	// Dialect is the backend name: native, pi, claude, agy or muse.
	Dialect() string
	// Name is the contract's name, for example "PiDialectContract".
	Name() string
	// Validate checks one captured stream and reports why it is not valid.
	Validate(data []byte) (Summary, error)
}

// All returns the contracts that validate a captured backend output stream.
// LoopbackContract also offers ValidateRequest and ValidateSession for the
// request and transcript halves of a loopback exchange.
func All() []Contract {
	return []Contract{
		LoopbackContract{}, BedrockEventStreamContract{},
		PiDialectContract{}, ClaudeDialectContract{}, AgyDialectContract{}, MuseDialectContract{},
	}
}

var (
	uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	// nonJSON marks a line that is not a JSON object.
	errNonJSON = errors.New("line is not a JSON object")
)

type object = map[string]any

// jsonLine is one parsed line of a JSON-lines stream.
type jsonLine struct {
	n   int
	obj object
}

// parseJSONLines parses every non-empty line as a JSON object. A line for
// which skip returns true is passed over unparsed; any other non-JSON line is
// an error, because a reader that tolerated one would hide a parser bug.
func parseJSONLines(data []byte, skip func(string) bool) ([]jsonLine, error) {
	var out []jsonLine
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	n := 0
	for sc.Scan() {
		n++
		text := strings.TrimRight(sc.Text(), "\r")
		if strings.TrimSpace(text) == "" {
			continue
		}
		if skip != nil && skip(text) {
			continue
		}
		var obj object
		if err := json.Unmarshal([]byte(text), &obj); err != nil || obj == nil {
			return nil, fmt.Errorf("line %d: %w: %.60q", n, errNonJSON, text)
		}
		out = append(out, jsonLine{n: n, obj: obj})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errors.New("stream holds no JSON records")
	}
	return out, nil
}

func isUUID(v any) bool {
	s, ok := v.(string)
	return ok && uuidPattern.MatchString(s)
}

func isRFC3339(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, s)
	return err == nil
}

func nonEmptyString(v any) bool {
	s, ok := v.(string)
	return ok && s != ""
}

func isNumber(v any) bool {
	_, ok := v.(float64)
	return ok
}

func isInteger(v any) bool {
	f, ok := v.(float64)
	return ok && f == float64(int64(f))
}

// child returns obj[key] as an object, or nil.
func child(obj object, key string) object {
	m, _ := obj[key].(object)
	return m
}

// require checks that obj[key] is present and satisfies ok.
func require(where string, obj object, key string, ok func(any) bool, want string) error {
	v, present := obj[key]
	if !present {
		return fmt.Errorf("%s: missing required key %q", where, key)
	}
	if !ok(v) {
		return fmt.Errorf("%s: key %q must be %s, got %v", where, key, want, v)
	}
	return nil
}

func isString(v any) bool { _, ok := v.(string); return ok }
func isBool(v any) bool   { _, ok := v.(bool); return ok }
func isArray(v any) bool  { _, ok := v.([]any); return ok }
func isObject(v any) bool { _, ok := v.(object); return ok }

type keyRule struct {
	key  string
	ok   func(any) bool
	want string
}

func requireAll(where string, obj object, rules ...keyRule) error {
	for _, r := range rules {
		if err := require(where, obj, r.key, r.ok, r.want); err != nil {
			return err
		}
	}
	return nil
}

// SharedFixtures is the tools/tillr-run/contract/ directory read into memory,
// keyed by slash-separated path relative to that directory.
type SharedFixtures map[string][]byte

// providesKinds are the entry kinds a provides manifest may hold: the example and name
// entries the adapters read, and the package, table and write-function entries the drain
// links (docs/design/tillr-utility-contracts-plan.md, task t13).
var providesKinds = map[string]bool{"record": true, "name-list": true, "name-set": true, "package": true, "table": true, "write-functions": true, "seed": true}

// ValidateSharedFixtures checks the shared contract fixtures the drain and the
// run adapters both read: every "provides" entry names a file that exists,
// every run-report example carries the header keys in the listed order, every
// footer example parses to the result it claims, and the obstacle, place and
// exit-code lists are well formed.
func ValidateSharedFixtures(fx SharedFixtures) error {
	text := func(name string) (string, error) {
		b, ok := fx[name]
		if !ok {
			return "", fmt.Errorf("shared fixture %q is missing", name)
		}
		return string(b), nil
	}
	provides, err := text("provides")
	if err != nil {
		return err
	}
	for _, l := range dataLines(provides) {
		f := strings.Fields(l)
		if len(f) != 3 || !providesKinds[f[0]] {
			return fmt.Errorf("provides: malformed entry %q", l)
		}
		if _, ok := fx[f[2]]; !ok {
			return fmt.Errorf("provides: %s names %q, which is not a shared fixture", f[1], f[2])
		}
	}
	keysText, err := text("report/header-keys.txt")
	if err != nil {
		return err
	}
	wantKeys := dataLines(keysText)
	if len(wantKeys) == 0 {
		return errors.New("report/header-keys.txt is empty")
	}
	reports := 0
	for name, b := range fx {
		if !strings.HasPrefix(name, "report/") || !strings.HasSuffix(name, ".md") {
			continue
		}
		reports++
		if err := checkReport(name, string(b), wantKeys); err != nil {
			return err
		}
	}
	if reports == 0 {
		return errors.New("no report/*.md examples")
	}
	namesText, err := text("footer/names.txt")
	if err != nil {
		return err
	}
	names := map[string]bool{}
	for _, n := range dataLines(namesText) {
		names[n] = true
	}
	if len(names) == 0 {
		return errors.New("footer/names.txt is empty")
	}
	examples, err := text("footer/examples.txt")
	if err != nil {
		return err
	}
	for _, l := range dataLines(examples) {
		in, want, ok := strings.Cut(l, " ->")
		if !ok {
			return fmt.Errorf("footer example %q lacks ` ->`", l)
		}
		input, err := strconv.Unquote(in)
		if err != nil {
			return fmt.Errorf("footer example input %s is not a Go quoted string", in)
		}
		want = strings.TrimSpace(want)
		if want != "" && !names[want] {
			return fmt.Errorf("footer example %s expects %q, which is not a result name", in, want)
		}
		if got := parseFooter(input, names); got != want {
			return fmt.Errorf("footer example %s parses to %q, the fixture says %q", in, got, want)
		}
	}
	fields, err := text("obstacle/fields.txt")
	if err != nil {
		return err
	}
	for _, l := range dataLines(fields) {
		kind, rest, ok := strings.Cut(l, ": ")
		req, _, _ := strings.Cut(rest, ";")
		if !ok || kind == "" || len(strings.Fields(req)) == 0 {
			return fmt.Errorf("obstacle/fields.txt: malformed entry %q", l)
		}
	}
	for _, p := range []struct{ file, must string }{
		{"places/ending-capability.txt", "call-suspends"},
		{"places/pause-kind.txt", "cannot-resume"},
	} {
		body, err := text(p.file)
		if err != nil {
			return err
		}
		if !slices.Contains(dataLines(body), p.must) {
			return fmt.Errorf("%s does not list %q", p.file, p.must)
		}
	}
	codes, err := text("exit-codes.txt")
	if err != nil {
		return err
	}
	for _, l := range dataLines(codes) {
		code, desc, _ := strings.Cut(l, " ")
		if n, err := strconv.Atoi(code); err != nil || n < 0 || n > 255 || strings.TrimSpace(desc) == "" {
			return fmt.Errorf("exit-codes.txt: malformed entry %q", l)
		}
	}
	return nil
}

// dataLines returns the non-blank, non-comment lines of a fixture list.
func dataLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimRight(l, "\r")
		if strings.TrimSpace(l) == "" || strings.HasPrefix(l, "#") {
			continue
		}
		out = append(out, l)
	}
	return out
}

func checkReport(name, body string, wantKeys []string) error {
	head, _, ok := strings.Cut(body, "\n---\n")
	lines := strings.Split(head, "\n")
	if !ok || lines[0] != "# run report" {
		return fmt.Errorf("%s: not a run report (needs `# run report` and a `---` rule)", name)
	}
	var got []string
	for _, l := range lines[1:] {
		if strings.TrimSpace(l) == "" {
			continue
		}
		k, v, ok := strings.Cut(l, ": ")
		if !ok || strings.TrimSpace(v) == "" {
			return fmt.Errorf("%s: malformed header line %q", name, l)
		}
		got = append(got, k)
	}
	if !slices.Equal(got, wantKeys) {
		return fmt.Errorf("%s: header keys %v, want %v", name, got, wantKeys)
	}
	return nil
}

// parseFooter returns the result a report's closing `RESULT: <name>` line
// names, or "" when the last non-blank line is not such a footer.
func parseFooter(report string, names map[string]bool) string {
	lines := strings.Split(strings.TrimRight(report, " \r\n"), "\n")
	name, ok := strings.CutPrefix(strings.TrimRight(lines[len(lines)-1], " "), "RESULT: ")
	if !ok || !names[name] {
		return ""
	}
	return name
}
