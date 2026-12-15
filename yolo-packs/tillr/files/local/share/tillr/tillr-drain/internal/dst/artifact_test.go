package dst

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func artifactCase() Case {
	c := fixedCase()
	c.Inputs = []string{"ordinary"}
	c.Scope = "controlled"
	c.Actors = []string{"a", "b"}
	c.Goals = []Goal{{"item", "done"}}
	c.RecoveryRounds = 1
	return c
}

func TestResolveCase(t *testing.T) {
	c, err := ResolveCase(artifactCase())
	if err != nil {
		t.Fatal(err)
	}
	canonical := `{"Schema":1,"FixtureVersion":1,"Scenario":"control","Scope":"controlled","Inputs":["ordinary"],"Actors":["a","b"],"Faults":[],"MaxSteps":2,"RecoveryRounds":1,"Actions":[{"Actor":"a","Op":"start","Arg":"","Round":0},{"Actor":"b","Op":"observe","Arg":"lane","Round":1}],"Checks":["lease"],"Goals":[{"Item":"item","State":"done"}]}`
	if want := fmt.Sprintf("%x", sha256.Sum256([]byte(canonical))); c.ID != want {
		t.Fatalf("id %s, want %s", c.ID, want)
	}
	t.Logf("case %s", c.ID)
	other := artifactCase()
	other.ID = "display"
	other.Faults = []string{}
	if same, err := ResolveCase(other); err != nil || !reflect.DeepEqual(same, c) {
		t.Fatalf("label or empty slice affected case: %+v %v", same, err)
	}
	for name, change := range map[string]func(*Case){
		"variant":  func(c *Case) { c.Inputs[0] = "resume" },
		"action":   func(c *Case) { c.Actions[0].Op = "stop" },
		"argument": func(c *Case) { c.Actions[1].Arg = "other" },
		"order":    func(c *Case) { c.Actions[0], c.Actions[1] = c.Actions[1], c.Actions[0] },
	} {
		t.Run(name, func(t *testing.T) {
			a := artifactCase()
			a.Actions[1].Round = 0
			before, err := ResolveCase(a)
			if err != nil {
				t.Fatal(err)
			}
			change(&a)
			after, err := ResolveCase(a)
			if err != nil || after.ID == before.ID {
				t.Fatalf("changed case: %s %v", after.ID, err)
			}
		})
	}
}

func TestResolveCaseInvalid(t *testing.T) {
	for name, change := range map[string]func(*Case){
		"schema":   func(c *Case) { c.Schema++ },
		"fixture":  func(c *Case) { c.FixtureVersion++ },
		"steps":    func(c *Case) { c.MaxSteps-- },
		"rounds":   func(c *Case) { c.RecoveryRounds = 0 },
		"round":    func(c *Case) { c.Actions[0].Round = -1 },
		"actor":    func(c *Case) { c.Actions[0].Actor = "unknown" },
		"argument": func(c *Case) { c.Actions[0].Arg = "/bin/echo" },
		"checks":   func(c *Case) { c.Checks = nil },
		"goals":    func(c *Case) { c.Goals = nil },
	} {
		t.Run(name, func(t *testing.T) {
			c := artifactCase()
			change(&c)
			if _, err := ResolveCase(c); err == nil {
				t.Fatal("accepted invalid case")
			}
		})
	}
}

func archiveControl(t *testing.T, root string, m Manifest, fail bool) (*Artifact, Result) {
	t.Helper()
	c, err := ResolveCase(artifactCase())
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewArtifact(root, c, m, nil)
	if err != nil {
		t.Fatal(err)
	}
	check := leaseCheck
	if fail {
		check = func(Case, []Turn) []Finding { return []Finding{{"lease", "safety", "wrong owner"}} }
	}
	r := Replay(t.Context(), c, &control{run: "raw-run", seq: 42}, enabled, check)
	if err := a.Record(Turn{Observation: r.Setup}); err != nil {
		t.Fatal(err)
	}
	for _, turn := range r.Turns {
		if err := a.Attempt(turn.Number, turn.Action); err != nil {
			t.Fatal(err)
		}
		if err := a.Record(turn); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Finish(r); err != nil {
		t.Fatal(err)
	}
	return a, r
}

func artifactBytes(t *testing.T, dir, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestArtifactRoundTrip(t *testing.T) {
	root := t.TempDir()
	m := Manifest{Revision: "revision", Diff: "clean", GitVersion: "git version", CorpusDigest: strings.Repeat("a", 64), GeneratorVersion: "v2", Input: "00ff"}
	a, r := archiveControl(t, root, m, false)
	got, saved, err := LoadArtifact(filepath.Join(a.Dir, "case.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(saved, r) {
		t.Fatalf("lost raw evidence: %+v", saved)
	}
	m.Schema = 1
	m.CaseID = r.Case.ID
	m.OS = runtime.GOOS
	m.Arch = runtime.GOARCH
	m.GoVersion = runtime.Version()
	m.Parallelism = runtime.GOMAXPROCS(0)
	m.MaxSteps = 2
	m.RecoveryRounds = 1
	m.Faults = []string{}
	m.Checks = r.Case.Checks
	m.ProvenanceAvailable = true
	if !reflect.DeepEqual(got, m) {
		t.Fatalf("manifest: %+v", got)
	}
	info, err := os.Stat(a.Dir)
	if err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatalf("not private: %v %v", info, err)
	}
	trace := artifactBytes(t, a.Dir, "trace.jsonl")
	raw := artifactBytes(t, a.Dir, "raw.jsonl")
	if bytes.Count(trace, []byte("\n")) != 3 || bytes.Contains(trace, []byte("raw-run")) ||
		!bytes.Contains(trace, []byte(`"Seq":1`)) || !bytes.Contains(trace, []byte(`"Object":"run:1"`)) ||
		!bytes.Contains(raw, []byte(`"Seq":42`)) || !bytes.Contains(raw, []byte("raw-run")) {
		t.Fatalf("trace=%s raw=%s", trace, raw)
	}
}

func TestArtifactFirstFailure(t *testing.T) {
	root := t.TempDir()
	a, first := archiveControl(t, root, Manifest{}, true)
	b, pass := archiveControl(t, root, Manifest{}, false)
	if a.Dir == b.Dir || a.Finish(pass) == nil || a.Attempt(2, pass.Case.Actions[1]) == nil {
		t.Fatal("reopened finalized failure")
	}
	m, saved, err := LoadArtifact(filepath.Join(a.Dir, "case.json"), nil)
	if err != nil || !reflect.DeepEqual(saved, first) || saved.Outcome != "safety" || saved.Turn != 1 || m.ProvenanceAvailable || m.Input != "fixed" {
		t.Fatalf("lost first failure: %+v %+v %v", m, saved, err)
	}
	later := saved
	later.Turn = 2
	if diff := Compare(saved, later, nil); diff.Code != "divergence" || diff.Turn != 1 {
		t.Fatalf("missed changed failure turn: %+v", diff)
	}
}

func TestArtifactInterrupted(t *testing.T) {
	c, err := ResolveCase(artifactCase())
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewArtifact(t.TempDir(), c, Manifest{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"case.json", "manifest.json"} {
		if len(artifactBytes(t, a.Dir, name)) == 0 {
			t.Fatal(name)
		}
	}
	if err := a.Record(Turn{Observation: Observation{Barrier: "ready"}}); err != nil {
		t.Fatal(err)
	}
	if err := a.Attempt(1, c.Actions[0]); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(artifactBytes(t, a.Dir, "raw.jsonl"), []byte(`"Op":"start"`)) {
		t.Fatal("lost attempted action")
	}
	partial := Result{Case: c, Setup: Observation{Barrier: "ready"}, Turn: 1, Outcome: "driver", Code: "context", Reason: "interrupted"}
	if err := a.Finish(partial); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(artifactBytes(t, a.Dir, "result.json"), []byte(`"Reason":"interrupted"`)) {
		t.Fatal("lost interruption reason")
	}
	if _, _, err := LoadArtifact(filepath.Join(a.Dir, "case.json"), nil); err == nil {
		t.Fatal("accepted interruption as completed run")
	}
}

func TestArtifactRejectsCorruption(t *testing.T) {
	for _, tc := range []struct{ name, file, from, to string }{
		{"missing", "trace.jsonl", "", ""},
		{"empty", "raw.jsonl", "*", ""},
		{"malformed", "case.json", "*", "{"},
		{"unknown", "case.json", "{", `{"extra":true,`},
		{"trailing", "case.json", `"State":"done"}]}`, `"State":"done"}]}{}`},
		{"missing argument", "case.json", `"Arg":"",`, ""},
		{"wrong type", "case.json", `"lane"`, "5"},
		{"changed argument", "case.json", "lane", "other"},
		{"fixture", "case.json", `"FixtureVersion":1`, `"FixtureVersion":2`},
		{"case ID", "case.json", `"ID":"`, `"ID":"0`},
		{"manifest ID", "manifest.json", `"CaseID":"`, `"CaseID":"0`},
		{"manifest version", "manifest.json", `"Schema":1`, `"Schema":2`},
		{"manifest bounds", "manifest.json", `"MaxSteps":2`, `"MaxSteps":3`},
		{"fault limit", "manifest.json", `"MaxFaults":0`, `"MaxFaults":-1`},
		{"generator", "manifest.json", "fixed", "zz"},
		{"input", "manifest.json", `"Input":"fixed"`, `"Input":"zz"`},
		{"duplicate key", "manifest.json", `{`, `{"Schema":1,`},
		{"missing metadata", "manifest.json", `"Revision":"",`, ""},
		{"trace", "trace.jsonl", "run:1", "run:2"},
		{"raw", "raw.jsonl", "raw-run", "other-run"},
		{"result", "result.json", "pass", "unknown"},
		{"turn", "result.json", `"Turn":2`, `"Turn":1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := archiveControl(t, t.TempDir(), Manifest{}, false)
			path := filepath.Join(a.Dir, tc.file)
			b := artifactBytes(t, a.Dir, tc.file)
			var err error
			switch tc.from {
			case "":
				err = os.Remove(path)
			case "*":
				err = os.WriteFile(path, []byte(tc.to), 0600)
			default:
				changed := bytes.Replace(b, []byte(tc.from), []byte(tc.to), 1)
				if bytes.Equal(changed, b) {
					t.Fatal("mutation missed")
				}
				err = os.WriteFile(path, changed, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := LoadArtifact(filepath.Join(a.Dir, "case.json"), nil); err == nil {
				t.Fatal("accepted corrupt artifact")
			}
		})
	}
}

func TestArtifactFactsAndFirstWitness(t *testing.T) {
	c, err := ResolveCase(artifactCase())
	if err != nil {
		t.Fatal(err)
	}
	projectOwner := func(aliases Aliases, raw json.RawMessage) (json.RawMessage, error) {
		var owner string
		if err := json.Unmarshal(raw, &owner); err != nil {
			return nil, err
		}
		return json.Marshal(aliases.Name("run", owner))
	}
	a, err := NewArtifact(t.TempDir(), c, Manifest{}, projectOwner)
	if err != nil {
		t.Fatal(err)
	}
	r := Replay(t.Context(), c, &control{run: "raw-owner"}, enabled, func(Case, []Turn) []Finding {
		return []Finding{{"lease", "safety", "first"}, {"other", "safety", "second"}}
	})
	r.Setup.Facts = json.RawMessage(`"prior"`)
	r.Turns[0].Facts = json.RawMessage(`"raw-owner"`)
	if err := a.Record(Turn{Observation: r.Setup}); err != nil {
		t.Fatal(err)
	}
	if err := a.Attempt(1, c.Actions[1]); err == nil {
		t.Fatal("substituted action")
	}
	if err := a.Attempt(1, c.Actions[0]); err != nil {
		t.Fatal(err)
	}
	if err := a.Record(r.Turns[0]); err != nil {
		t.Fatal(err)
	}
	if err := a.Attempt(2, c.Actions[1]); err == nil {
		t.Fatal("accepted suffix after failure")
	}
	if err := a.Finish(r.fail("safety", "other", "second")); err == nil {
		t.Fatal("accepted later failure")
	}
	if err := a.Finish(r); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(a.Dir, "case.json")
	if _, _, err := LoadArtifact(path, nil); err == nil {
		t.Fatal("missing facts projection")
	}
	_, got, err := LoadArtifact(path, projectOwner)
	if err != nil || !reflect.DeepEqual(got, r) {
		t.Fatalf("facts: %+v %v", got, err)
	}
	trace := artifactBytes(t, a.Dir, "trace.jsonl")
	if !bytes.Contains(trace, []byte(`"Facts":"run:2"`)) || bytes.Contains(trace, []byte("raw-owner")) {
		t.Fatalf("bad aliases: %s", trace)
	}
}

func TestArtifactWriteFailure(t *testing.T) {
	c, err := ResolveCase(artifactCase())
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewArtifact(t.TempDir(), c, Manifest{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := Result{Case: c, Setup: Observation{Barrier: "ready"}, Outcome: "driver", Code: "context", Reason: "interrupted"}
	if err := a.Record(Turn{Observation: r.Setup}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(a.Dir, "result.json")
	if err := os.WriteFile(path, []byte("prior evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.Finish(r); err == nil || string(artifactBytes(t, a.Dir, "result.json")) != "prior evidence" {
		t.Fatal("write failure lost or previous evidence replaced")
	}
}

func TestResolveCaseInvalidUTF8(t *testing.T) {
	for name, change := range map[string]func(*Case){
		"label":    func(c *Case) { c.ID = "\xff" },
		"input ff": func(c *Case) { c.Inputs[0] = "\xff" },
		"input fe": func(c *Case) { c.Inputs[0] = "\xfe" },
		"scenario": func(c *Case) { c.Scenario = "\xff" },
		"scope":    func(c *Case) { c.Scope = "\xff" },
		"actor":    func(c *Case) { c.Actors = append(c.Actors, "\xff") },
		"fault":    func(c *Case) { c.Faults = []string{"\xff"} },
		"check":    func(c *Case) { c.Checks[0] = "\xff" },
		"item":     func(c *Case) { c.Goals[0].Item = "\xff" },
		"state":    func(c *Case) { c.Goals[0].State = "\xff" },
		"argument": func(c *Case) { c.Actions[0].Arg = "\xff" },
	} {
		t.Run(name, func(t *testing.T) {
			c := artifactCase()
			change(&c)
			if _, err := ResolveCase(c); err == nil {
				t.Fatal("hashed malformed case string")
			}
		})
	}
}

func TestArtifactManifestBinding(t *testing.T) {
	root := t.TempDir()
	local, first := archiveControl(t, root, Manifest{}, false)
	proven, second := archiveControl(t, root, Manifest{Revision: "rev-a", Diff: "clean", GitVersion: "git version", CorpusDigest: strings.Repeat("a", 64)}, false)
	if first.Case.ID != second.Case.ID {
		t.Fatal("provenance changed case ID")
	}
	manifest := artifactBytes(t, proven.Dir, "manifest.json")
	for _, tc := range []struct {
		name, dir string
		data      []byte
	}{
		{"swap", local.Dir, manifest},
		{"revision", proven.Dir, bytes.Replace(manifest, []byte("rev-a"), []byte("rev-b"), 1)},
		{"exact bytes", proven.Dir, bytes.TrimSpace(manifest)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(tc.dir, "manifest.json"), tc.data, 0600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := LoadArtifact(filepath.Join(tc.dir, "case.json"), nil); err == nil {
				t.Fatal("accepted substituted manifest")
			}
		})
	}
}

func TestArtifactIncompleteFirstFailure(t *testing.T) {
	for _, fault := range []string{"raw.jsonl", "trace.jsonl", "projection", "projection and verdict"} {
		t.Run(fault, func(t *testing.T) {
			c, err := ResolveCase(artifactCase())
			if err != nil {
				t.Fatal(err)
			}
			projectionErr := errors.New("projection failed")
			projectFacts := func(Aliases, json.RawMessage) (json.RawMessage, error) { return nil, projectionErr }
			a, err := NewArtifact(t.TempDir(), c, Manifest{}, projectFacts)
			if err != nil {
				t.Fatal(err)
			}
			r := Replay(t.Context(), c, &control{run: "owner"}, enabled, func(Case, []Turn) []Finding {
				return []Finding{{"lease", "safety", "wrong owner"}, {"other", "progress", "late"}}
			})
			if err := a.Record(Turn{Observation: r.Setup}); err != nil {
				t.Fatal(err)
			}
			if err := a.Attempt(1, c.Actions[0]); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(fault, "projection") {
				r.Turns[0].Facts = json.RawMessage(`{}`)
			} else if err := os.Remove(filepath.Join(a.Dir, fault)); err != nil {
				t.Fatal(err)
			}
			if fault == "projection and verdict" {
				if err := os.WriteFile(filepath.Join(a.Dir, "result.json"), []byte("prior"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err = a.Record(r.Turns[0])
			if err == nil {
				t.Fatal("archive fault did not surface")
			}
			if fault == "projection and verdict" {
				if !errors.Is(err, projectionErr) || !errors.Is(err, os.ErrExist) || !strings.Contains(err.Error(), "wrong owner") || string(artifactBytes(t, a.Dir, "result.json")) != "prior" {
					t.Fatalf("lost failure, archive error, or persistence error: %v", err)
				}
				return
			}
			var v struct {
				Incomplete                          bool
				ArchiveError, Outcome, Code, Reason string
				Turn                                int
			}
			if err := json.Unmarshal(artifactBytes(t, a.Dir, "result.json"), &v); err != nil {
				t.Fatal(err)
			}
			if !v.Incomplete || v.ArchiveError == "" || !strings.Contains(err.Error(), v.ArchiveError) || v.Outcome != "safety" || v.Code != "lease" || v.Reason != "wrong owner" || v.Turn != 1 {
				t.Fatalf("lost first violation: %+v; err=%v", v, err)
			}
			if a.Finish(r) == nil || a.Attempt(2, c.Actions[1]) == nil {
				t.Fatal("reopened incomplete archive")
			}
			if _, _, err := LoadArtifact(filepath.Join(a.Dir, "case.json"), projectFacts); err == nil || !strings.Contains(err.Error(), "incomplete") {
				t.Fatalf("expected explicit incomplete result, got %v", err)
			}
		})
	}
}

func TestArtifactRawSequence(t *testing.T) {
	c, err := ResolveCase(artifactCase())
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name          string
		first, second int64
	}{
		{"duplicate", 42, 42},
		{"decreasing", 42, 41},
		{"repeat across turns", 12, 43},
		{"decrease across turns", 11, 43},
		{"gaps", 42, 43},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Replay(t.Context(), c, &control{run: "owner", seq: 42}, enabled, leaseCheck)
			r.Setup.Events = []Event{{Seq: 4, Kind: "ready"}}
			r.Turns[0].Events = []Event{{Seq: 12, Kind: "start"}}
			a, err := NewArtifact(t.TempDir(), c, Manifest{}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.Record(Turn{Observation: r.Setup}); err != nil {
				t.Fatal(err)
			}
			for _, turn := range r.Turns {
				if err := a.Attempt(turn.Number, turn.Action); err != nil {
					t.Fatal(err)
				}
				if turn.Number == 2 {
					turn.Events[0].Seq, turn.Events[1].Seq = tc.first, tc.second
				}
				err := a.Record(turn)
				if turn.Number == 2 && tc.name != "gaps" {
					if err == nil {
						t.Fatal("projected invalid raw event order")
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := a.Finish(r); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(a.Dir, "case.json")
			if _, _, err := LoadArtifact(path, nil); err != nil {
				t.Fatal(err)
			}
			// Make the raw digest agree with a malformed sequence. Aliases and
			// projected positions alone cannot distinguish it from a valid gap.
			raw := artifactBytes(t, a.Dir, "raw.jsonl")
			bad := bytes.Replace(raw, []byte(`"Seq":42`), []byte(`"Seq":12`), 1)
			summary := bytes.Replace(artifactBytes(t, a.Dir, "result.json"), []byte(digest(raw)), []byte(digest(bad)), 1)
			if err := os.WriteFile(filepath.Join(a.Dir, "raw.jsonl"), bad, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(a.Dir, "result.json"), summary, 0600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := LoadArtifact(path, nil); err == nil || !strings.Contains(err.Error(), "sequence") {
				t.Fatalf("loader missed invalid event sequence: %v", err)
			}
		})
	}
}

// Inject failures after a complete JSON value reaches a real file. A failed
// close can leave every byte intact, so checking the newline is not enough.
type faultyVerdict struct {
	*os.File
	short             bool
	closeErr          error
	validPass         bool
	privateUntilClose bool
}

func (f *faultyVerdict) Write(b []byte) (int, error) {
	if f.short {
		n, err := f.File.Write(b[:len(b)-1])
		if err != nil {
			return n, err
		}
		return n, io.ErrShortWrite
	}
	return f.File.Write(b)
}
func (f *faultyVerdict) Close() error {
	_, statErr := os.Stat(filepath.Join(filepath.Dir(f.Name()), "result.json"))
	f.privateUntilClose = errors.Is(statErr, os.ErrNotExist)
	err := f.File.Close()
	b, readErr := os.ReadFile(f.Name())
	var v verdict
	f.validPass = readErr == nil && json.Unmarshal(b, &v) == nil && v.Outcome == "pass" && !v.Incomplete
	return errors.Join(err, f.closeErr)
}

func TestArtifactFailedVerdictNotPublished(t *testing.T) {
	for _, fault := range []string{"short write", "close"} {
		t.Run(fault, func(t *testing.T) {
			c, a := replayArchive(t)
			f := &faultyVerdict{short: fault == "short write"}
			want := io.ErrShortWrite
			if !f.short {
				f.closeErr = errors.New("failed close")
				want = f.closeErr
			}
			a.openVerdict = func(path string) (io.WriteCloser, error) {
				var err error
				f.File, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
				return f, err
			}
			r, err := ReplayWithArtifact(t.Context(), c, &control{run: "owner", seq: 7}, enabled, leaseCheck, a)
			if !f.privateUntilClose {
				t.Error("published verdict before Close completed")
			}
			if !f.validPass || !errors.Is(err, want) || r.Outcome != "driver" || r.Code != "archive" {
				t.Fatalf("fault after valid pass: valid=%t, got %s/%s, err=%v", f.validPass, r.Outcome, r.Code, err)
			}
			if _, _, err := LoadArtifact(filepath.Join(a.Dir, "case.json"), nil); err == nil {
				t.Error("failed verdict published a replayable pass")
			}
			for _, path := range []string{f.Name(), filepath.Join(a.Dir, "result.json")} {
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("failed verdict remains at %s: %v", path, err)
				}
			}
		})
	}
}
