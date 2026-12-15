package dst

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"unicode/utf8"
)

var actionToken = regexp.MustCompile(`^[a-zA-Z0-9_.:-]+$`)

// ResolveCase replaces a display label on a fresh fixture with its content ID.
// Adapters still have to check the scenario's closed action vocabulary. Never
// call this to repair an ID supplied by a replay file.
func ResolveCase(c Case) (Case, error) {
	if c.Schema != 1 || c.FixtureVersion != 1 {
		return Case{}, fmt.Errorf("unsupported case or fixture version: %d/%d", c.Schema, c.FixtureVersion)
	}
	if c.Scenario == "" || c.Scope == "" || len(c.Inputs) == 0 || len(c.Actors) == 0 || len(c.Checks) == 0 || len(c.Goals) == 0 {
		return Case{}, fmt.Errorf("missing fixture inputs, actors, goals or checks")
	}
	if len(c.Actions) == 0 || len(c.Actions) > c.MaxSteps || c.RecoveryRounds < 1 || c.RecoveryRounds > 8 {
		return Case{}, fmt.Errorf("invalid step or recovery bound")
	}
	// encoding/json would silently replace malformed bytes with U+FFFD.
	if !utf8.ValidString(c.ID) {
		return Case{}, fmt.Errorf("invalid UTF-8 case label")
	}
	for _, names := range [][]string{{c.Scenario, c.Scope}, c.Inputs, c.Actors, c.Faults, c.Checks} {
		for _, name := range names {
			if name == "" || !utf8.ValidString(name) {
				return Case{}, fmt.Errorf("empty or invalid UTF-8 fixture name")
			}
		}
	}
	for _, g := range c.Goals {
		if g.Item == "" || g.State == "" || !utf8.ValidString(g.Item) || !utf8.ValidString(g.State) {
			return Case{}, fmt.Errorf("incomplete goal")
		}
	}
	round := 0
	for i, a := range c.Actions {
		if !slices.Contains(c.Actors, a.Actor) || a.Round < round || a.Round > c.RecoveryRounds ||
			!actionToken.MatchString(a.Actor) || !actionToken.MatchString(a.Op) || a.Arg != "" && !actionToken.MatchString(a.Arg) {
			return Case{}, fmt.Errorf("invalid action at turn %d", i+1)
		}
		round = a.Round
	}
	if c.Faults == nil {
		c.Faults = []string{}
	}
	// Shadow Case.ID so even the field name is absent from the hash input.
	b, err := json.Marshal(struct {
		Case
		ID string `json:"ID,omitempty"`
	}{Case: c})
	if err != nil {
		return Case{}, err
	}
	c.ID = digest(b)
	return c, nil
}

func digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func verifyCase(c Case) error {
	resolved, err := ResolveCase(c)
	if err != nil {
		return err
	}
	if c.ID != resolved.ID || c.Faults == nil {
		return fmt.Errorf("noncanonical case or ID mismatch: want %s", resolved.ID)
	}
	return nil
}

// Manifest records only explicit provenance. Callers supply Revision, Diff
// (clean or the diff identity), GitVersion (or "inapplicable"), CorpusDigest,
// GeneratorVersion, Input and MaxFaults. Missing provenance excludes campaign evidence.
type Manifest struct {
	Schema                                int
	CaseID, Revision, Diff, GitVersion    string
	OS, Arch, GoVersion                   string
	Parallelism                           int
	CorpusDigest, GeneratorVersion, Input string
	MaxSteps, MaxFaults, RecoveryRounds   int
	Faults, Checks                        []string
	ProvenanceAvailable                   bool
}

func (m Manifest) available() bool {
	return m.Revision != "" && m.Diff != "" && m.GitVersion != "" && m.CorpusDigest != ""
}

func (m Manifest) validate(c Case) error {
	if m.Schema != 1 || m.CaseID != c.ID || m.MaxSteps != c.MaxSteps || m.RecoveryRounds != c.RecoveryRounds ||
		m.MaxFaults < 0 || m.MaxFaults > c.MaxSteps || m.Faults == nil || !slices.Equal(m.Faults, c.Faults) || !slices.Equal(m.Checks, c.Checks) {
		return fmt.Errorf("unsupported manifest or case mismatch")
	}
	if m.OS == "" || m.Arch == "" || m.GoVersion == "" || m.Parallelism < 1 || m.GeneratorVersion == "" || m.ProvenanceAvailable != m.available() {
		return fmt.Errorf("incomplete or inconsistent manifest")
	}
	if m.CorpusDigest != "" {
		if b, err := hex.DecodeString(m.CorpusDigest); err != nil || len(b) != sha256.Size {
			return fmt.Errorf("invalid corpus digest")
		}
	}
	if (m.GeneratorVersion == "fixed") != (m.Input == "fixed") {
		return fmt.Errorf("inconsistent generator and input")
	}
	if m.Input != "fixed" {
		if _, err := hex.DecodeString(m.Input); err != nil {
			return fmt.Errorf("invalid generator input")
		}
	}
	return nil
}

// Check sequence numbers before project replaces them with relative positions.
// A filtered event stream may have gaps, including between turns.
type traceProjection struct {
	aliases Aliases
	facts   ProjectFacts
	lastSeq int64
}

func (p *traceProjection) apply(o Observation) (Observation, error) {
	for _, e := range o.Events {
		if e.Seq <= p.lastSeq {
			return Observation{}, fmt.Errorf("event sequence %d after %d", e.Seq, p.lastSeq)
		}
		p.lastSeq = e.Seq
	}
	return project(o, p.aliases, p.facts)
}

type Artifact struct {
	Dir               string
	c                 Case
	projection        traceProjection
	manifestDigest    string
	next              int
	pending, finished bool
	firstFailure      *Finding
	openVerdict       func(string) (io.WriteCloser, error)
}

// NewArtifact writes the resolved inputs before setup. The driver is the sole
// writer: Record setup (turn zero), then Attempt before each call and Record
// after its checks. Any write error is a driver failure; retain the directory.
func NewArtifact(root string, c Case, m Manifest, facts ProjectFacts) (*Artifact, error) {
	if err := verifyCase(c); err != nil {
		return nil, err
	}
	if root == "" {
		return nil, fmt.Errorf("missing artifact directory")
	}
	m.Schema, m.CaseID = 1, c.ID
	m.OS, m.Arch, m.GoVersion, m.Parallelism = runtime.GOOS, runtime.GOARCH, runtime.Version(), runtime.GOMAXPROCS(0)
	m.MaxSteps, m.RecoveryRounds, m.Faults, m.Checks = c.MaxSteps, c.RecoveryRounds, c.Faults, c.Checks
	if m.GeneratorVersion == "" && m.Input == "" {
		m.GeneratorVersion, m.Input = "fixed", "fixed"
	}
	m.ProvenanceAvailable = m.available()
	if err := m.validate(c); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(root, "dst-")
	if err != nil {
		return nil, err
	}
	a := &Artifact{Dir: dir, c: c, openVerdict: openPrivateVerdict, projection: traceProjection{aliases: Aliases{}, facts: facts}}
	if err := a.write("manifest.json", m, false); err != nil {
		return nil, err
	}
	if err := a.write("case.json", c, false); err != nil {
		return nil, err
	}
	return a, nil
}

func openPrivateVerdict(path string) (io.WriteCloser, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
}

func (a *Artifact) write(name string, v any, appendLine bool) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if name == "manifest.json" {
		a.manifestDigest = digest(b)
	}
	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if appendLine {
		flags = os.O_WRONLY | os.O_APPEND
	}
	f, err := os.OpenFile(filepath.Join(a.Dir, name), flags, 0600)
	if err != nil {
		return err
	}
	return writeAndClose(f, b)
}

func writeAndClose(f io.WriteCloser, b []byte) error {
	n, err := f.Write(b)
	if err == nil && n != len(b) {
		err = io.ErrShortWrite
	}
	return errors.Join(err, f.Close())
}

// A valid JSON value can reach disk even when Write or Close fails. Only
// link the closed file into place. Unlike Rename, Link cannot replace a verdict.
func (a *Artifact) publishVerdict(v verdict) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := filepath.Join(a.Dir, ".result.tmp")
	f, err := a.openVerdict(tmp)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if err := writeAndClose(f, append(b, '\n')); err != nil {
		return err
	}
	return os.Link(tmp, filepath.Join(a.Dir, "result.json"))
}

type attempt struct {
	Number int
	Action Action
}

func (a *Artifact) Attempt(n int, act Action) error {
	if a.finished || a.firstFailure != nil || a.pending || n != a.next || n < 1 || n > len(a.c.Actions) || act != a.c.Actions[n-1] {
		return fmt.Errorf("unexpected attempt at turn %d", n)
	}
	if err := a.write("raw.jsonl", attempt{n, act}, true); err != nil {
		return a.incomplete(n, err)
	}
	a.pending = true
	return nil
}

// Record seals an incomplete verdict on an archive or projection failure.
// Return the error to the driver; do not call Finish after such a failure.
func (a *Artifact) Record(t Turn) error {
	if a.finished || a.firstFailure != nil || t.Number != a.next || t.Number > 0 && (!a.pending || t.Action != a.c.Actions[t.Number-1]) {
		return fmt.Errorf("unexpected observation at turn %d", t.Number)
	}
	if t.Number == 0 && (t.Action != (Action{}) || t.Checks != nil) {
		return fmt.Errorf("invalid setup")
	}
	for _, f := range t.Checks {
		if f.Outcome != "pass" {
			a.firstFailure = &f
			break
		}
	}
	if err := a.write("raw.jsonl", t, t.Number > 0); err != nil {
		return a.incomplete(t.Number, err)
	}
	var err error
	t.Observation, err = a.projection.apply(t.Observation)
	if err != nil {
		return a.incomplete(t.Number, err)
	}
	if err := a.write("trace.jsonl", t, t.Number > 0); err != nil {
		return a.incomplete(t.Number, err)
	}
	a.next++
	a.pending = false
	return nil
}

type verdict struct {
	CaseID, ManifestDigest, RawDigest string
	Outcome, Code, Reason             string
	Turn                              int
	Incomplete                        bool
	ArchiveError                      string
}

// An append may have failed before the finding reached raw.jsonl. Seal the
// failure directly from memory, without depending on either trace file.
func (a *Artifact) incomplete(turn int, cause error) error {
	v := verdict{Turn: turn, Incomplete: true, ArchiveError: cause.Error(), Outcome: "driver", Code: "archive", Reason: cause.Error()}
	if f := a.firstFailure; f != nil {
		v.Outcome, v.Code, v.Reason = f.Outcome, f.Code, f.Reason
	}
	return errors.Join(cause, a.seal(v))
}

func (a *Artifact) seal(v verdict) error {
	a.finished = true
	v.CaseID, v.ManifestDigest = a.c.ID, a.manifestDigest
	if err := a.publishVerdict(v); err != nil {
		return fmt.Errorf("persist %s/%s at turn %d (%s): %w", v.Outcome, v.Code, v.Turn, v.Reason, err)
	}
	return nil
}

// Finish commits the first verdict exactly once. A failed check is evidence,
// not an error returned by the codec.
func (a *Artifact) Finish(r Result) error {
	if a.finished || a.c.ID != r.Case.ID || a.next != len(r.Turns)+1 {
		return fmt.Errorf("artifact already finalized or incomplete")
	}
	if a.firstFailure != nil && *a.firstFailure != (Finding{r.Code, r.Outcome, r.Reason}) {
		return fmt.Errorf("result would replace first failure")
	}
	// Keep the reason even if an interrupted call never returned an observation.
	// LoadArtifact still requires complete evidence before returning a replay.
	interrupted := a.firstFailure == nil && (r.Outcome == "setup" || r.Outcome == "driver" || r.Outcome == "unverified")
	if interrupted {
		if r.Code == "" || r.Reason == "" || r.Turn < len(r.Turns) || r.Turn > len(r.Turns)+1 {
			return fmt.Errorf("invalid interruption")
		}
	} else if a.pending {
		return fmt.Errorf("missing observation at turn %d", a.next)
	} else if err := validateResult(r); err != nil {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(a.Dir, "raw.jsonl"))
	if err != nil {
		return a.incomplete(r.Turn, err)
	}
	return a.seal(verdict{RawDigest: digest(raw), Outcome: r.Outcome, Code: r.Code, Reason: r.Reason, Turn: r.Turn, Incomplete: interrupted})
}

func validateResult(r Result) error {
	if r.Setup.Barrier == "" || len(r.Turns) > len(r.Case.Actions) || r.Turn != len(r.Turns) {
		return fmt.Errorf("missing setup or incorrect final turn")
	}
	for i, t := range r.Turns {
		if t.Barrier == "" || t.Number != i+1 || t.Action != r.Case.Actions[i] {
			return fmt.Errorf("missing or mismatched observation at turn %d", i+1)
		}
		var first *Finding
		for _, f := range t.Checks {
			if f.Code == "" {
				return fmt.Errorf("unnamed check at turn %d", t.Number)
			}
			switch f.Outcome {
			case "pass":
			case "safety", "progress", "unverified":
				if f.Reason == "" {
					return fmt.Errorf("missing failure reason at turn %d", t.Number)
				}
				if first == nil {
					first = &f
				}
			default:
				return fmt.Errorf("invalid check outcome at turn %d", t.Number)
			}
		}
		if first != nil {
			if t.Number != r.Turn || *first != (Finding{r.Code, r.Outcome, r.Reason}) {
				return fmt.Errorf("first failure mismatch at turn %d", t.Number)
			}
			return nil
		}
		for _, code := range r.Case.Checks {
			if !slices.ContainsFunc(t.Checks, func(f Finding) bool { return f.Code == code }) {
				return fmt.Errorf("missing check %s at turn %d", code, t.Number)
			}
		}
	}
	if r.Outcome != "pass" || r.Turn != len(r.Case.Actions) || r.Code != "" || r.Reason != "" {
		return fmt.Errorf("inconsistent result at turn %d", r.Turn)
	}
	return nil
}

// The archive is an exact encoding/json format. Re-encoding also rejects
// missing, duplicate and mis-cased keys (including zero-valued arguments).
func decodeExact(b []byte, v any) error {
	if err := json.Unmarshal(b, v); err != nil {
		return err
	}
	canonical, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if !bytes.Equal(bytes.TrimSpace(b), canonical) {
		return fmt.Errorf("noncanonical or incomplete JSON")
	}
	return nil
}

// LoadArtifact checks the complete archive before an adapter executes any
// actions. Compare the returned raw result with a fresh Replay using Compare.
func LoadArtifact(casePath string, facts ProjectFacts) (Manifest, Result, error) {
	dir := filepath.Dir(casePath)
	read := func(name string, v any) ([]byte, error) {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		if err := decodeExact(b, v); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		return b, nil
	}
	var c Case
	var m Manifest
	var v verdict
	if filepath.Base(casePath) != "case.json" {
		return Manifest{}, Result{}, fmt.Errorf("expected case.json")
	}
	if _, err := read("case.json", &c); err != nil {
		return Manifest{}, Result{}, err
	}
	if err := verifyCase(c); err != nil {
		return Manifest{}, Result{}, err
	}
	manifest, err := read("manifest.json", &m)
	if err != nil {
		return Manifest{}, Result{}, err
	}
	if err := m.validate(c); err != nil {
		return Manifest{}, Result{}, err
	}
	if _, err := read("result.json", &v); err != nil {
		return Manifest{}, Result{}, err
	}
	if v.ManifestDigest != digest(manifest) {
		return Manifest{}, Result{}, fmt.Errorf("manifest digest mismatch")
	}
	if v.Incomplete || v.ArchiveError != "" {
		return Manifest{}, Result{}, fmt.Errorf("incomplete archive at turn %d: %s", v.Turn, v.Reason)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "raw.jsonl"))
	if err != nil {
		return Manifest{}, Result{}, err
	}
	if v.CaseID != c.ID || v.RawDigest != digest(raw) {
		return Manifest{}, Result{}, fmt.Errorf("case or raw evidence mismatch")
	}
	trace, err := os.ReadFile(filepath.Join(dir, "trace.jsonl"))
	if err != nil {
		return Manifest{}, Result{}, err
	}
	r := Result{Case: c, Outcome: v.Outcome, Code: v.Code, Reason: v.Reason, Turn: v.Turn}
	if err := decodeTrace(&r, raw, trace, facts); err != nil {
		return Manifest{}, Result{}, err
	}
	if err := validateResult(r); err != nil {
		return Manifest{}, Result{}, err
	}
	return m, r, nil
}

func decodeTrace(r *Result, raw, trace []byte, facts ProjectFacts) error {
	lines := bytes.Split(raw, []byte("\n"))
	if r.Turn < 0 || r.Turn > len(r.Case.Actions) || len(lines) != 2*r.Turn+2 || len(lines[len(lines)-1]) != 0 {
		return fmt.Errorf("incomplete raw trace")
	}
	projection := traceProjection{aliases: Aliases{}, facts: facts}
	projected := bytes.Split(trace, []byte("\n"))
	if len(projected) != r.Turn+2 || len(projected[len(projected)-1]) != 0 {
		return fmt.Errorf("incomplete projected trace")
	}
	for n := 0; n <= r.Turn; n++ {
		if n > 0 {
			var got attempt
			if err := decodeExact(lines[2*n-1], &got); err != nil || got.Number != n || got.Action != r.Case.Actions[n-1] {
				return fmt.Errorf("attempt mismatch at turn %d", n)
			}
		}
		var t Turn
		if err := decodeExact(lines[2*n], &t); err != nil {
			return fmt.Errorf("raw turn %d: %w", n, err)
		}
		if string(t.Facts) == "null" {
			t.Facts = nil
		}
		if n == 0 {
			if t.Number != 0 || t.Action != (Action{}) || t.Checks != nil {
				return fmt.Errorf("invalid setup")
			}
			r.Setup = t.Observation
		} else {
			r.Turns = append(r.Turns, t)
		}
		var err error
		t.Observation, err = projection.apply(t.Observation)
		if err != nil {
			return err
		}
		expected, err := json.Marshal(t)
		if err != nil {
			return err
		}
		if !bytes.Equal(projected[n], expected) {
			return fmt.Errorf("projected trace mismatch at turn %d", n)
		}
	}
	return nil
}
