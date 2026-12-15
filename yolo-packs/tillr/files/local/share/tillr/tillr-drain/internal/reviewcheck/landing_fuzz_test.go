package reviewcheck

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/diffreview"
)

func FuzzValidateLanding(f *testing.F) {
	const pass = `{"outcome":"pass","criteria":[{"id":"c1","status":"met"}],"findings":[],"paths":[{"path":"config/x.toml","read":true},{"path":"main.go","read":true}]}`
	const cannot = `{"outcome":"cannot-judge","criteria":[{"id":"c1","status":"undecided"}],"paths":[{"path":"config/x.toml","read":true},{"path":"main.go","read":false}]}`
	const (
		program byte = 1 << iota
		requiresTest
		configFinding
		goFinding
		bugFinding
		unmet
		cannotJudge
		explicitPass
	)
	f.Add([]byte(pass), explicitPass)
	f.Add([]byte(landingRaw), configFinding)
	f.Add([]byte(landingRaw), program|configFinding)
	f.Add([]byte(landingRaw), requiresTest|configFinding)
	f.Add([]byte(cannot), cannotJudge|unmet)
	f.Add([]byte(strings.Replace(pass, `true`, `false`, 1)), explicitPass|cannotJudge)
	f.Add([]byte(strings.Replace(pass, `"met"`, `"not-met"`, 1)), unmet)
	f.Add([]byte(pass[:len(pass)-1]), configFinding|goFinding|bugFinding)
	f.Add([]byte(`{"summary":"extra",`+pass[1:]), configFinding|bugFinding)

	f.Fuzz(func(t *testing.T, raw []byte, flags byte) {
		if len(raw) > 16<<10 {
			return
		}
		crit := diffreview.Criterion{ID: "c1", Text: "Adds the option."}
		if flags&requiresTest != 0 {
			crit.Text = "Has a test for it."
		}
		in := landingIn(flags&program != 0, crit)
		allowDrop := flags&(program|requiresTest) == 0
		checkLandingInput(t, raw, in, allowDrop, false)

		// Keep exercising validation even when the byte mutation broke JSON syntax.
		v := LandingVerdict{
			Outcome:  "objection",
			Criteria: []CriterionResult{{ID: "c1", Status: "met"}},
			Paths:    []PathRead{{Path: "config/./x.toml", Read: true}, {Path: "main.go", Read: true}},
		}
		if flags&unmet != 0 {
			v.Criteria[0].Status = "not-met"
		}
		if flags&cannotJudge != 0 {
			v.Outcome = "cannot-judge"
			v.Paths[1].Read = false
		}
		if flags&explicitPass != 0 {
			v.Outcome = "pass"
		}
		for _, candidate := range []struct {
			bit            byte
			category, file string
		}{
			{configFinding, "missing-test", "config/x.toml"},
			{goFinding, "missing-test", "yolo-packs/main.go"},
			{bugFinding, "bug", "config/x.toml"},
		} {
			if flags&candidate.bit != 0 {
				v.Findings = append(v.Findings, LandingFinding{Category: candidate.category, Path: candidate.file, What: "missing check", Why: "invalid input slips through"})
			}
		}
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		checkLandingInput(t, data, in, allowDrop, true)
	})
}

func checkLandingInput(t *testing.T, raw []byte, in LandingInput, allowDrop, structured bool) {
	t.Helper()
	original := bytes.Clone(raw)
	criteria, paths := slices.Clone(in.Criteria), slices.Clone(in.ChangedPaths)
	validate := func() (LandingVerdict, []LandingFinding, error) {
		t.Helper()
		v, d, err := ValidateLanding(raw, in)
		if !bytes.Equal(raw, original) || !slices.Equal(in.Criteria, criteria) || !slices.Equal(in.ChangedPaths, paths) {
			t.Fatal("ValidateLanding mutated caller input")
		}
		return v, d, err
	}
	got, dropped, err := validate()
	again, other, secondErr := validate()
	if !reflect.DeepEqual(got, again) || !slices.Equal(dropped, other) || fmt.Sprint(err) != fmt.Sprint(secondErr) {
		t.Fatalf("inconsistent validation: %+v %v %v vs %+v %v %v", got, dropped, err, again, other, secondErr)
	}
	if err != nil && !structured {
		return
	}

	var sent LandingVerdict
	if decodeErr := json.NewDecoder(bytes.NewReader(original)).Decode(&sent); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	var keep, drop []LandingFinding
	for _, finding := range sent.Findings {
		// Generated cases have known classifications, independent of the path helper.
		exempt := finding.Path == "config/x.toml"
		if !structured {
			exempt = ExemptFromMissingTest(finding.Path)
		}
		if allowDrop && finding.Category == "missing-test" && exempt {
			drop = append(drop, finding)
		} else {
			keep = append(keep, finding)
		}
	}
	if structured {
		want := sent.Outcome
		blocked := len(keep) > 0 || sent.Criteria[0].Status != "met"
		if want == "objection" && !blocked {
			want = "pass"
		}
		if want == "pass" && (blocked || !sent.Paths[1].Read) {
			if err == nil {
				t.Fatal("accepted blocked pass")
			}
			return
		}
		if err != nil || got.Outcome != want {
			t.Fatalf("want %s for %s, got %+v: %v", want, raw, got, err)
		}
	}
	if !slices.Equal(got.Findings, keep) || !slices.Equal(dropped, drop) {
		t.Fatalf("findings %v: kept %v, dropped %v", sent.Findings, got.Findings, dropped)
	}
	if got.Outcome != "pass" {
		return
	}
	if len(got.Findings) != 0 {
		t.Fatal("pass retained findings")
	}
	for _, required := range criteria {
		if !slices.Contains(sent.Criteria, CriterionResult{ID: required.ID, Status: "met"}) {
			t.Fatalf("pass missing met criterion %s", required.ID)
		}
	}
	for _, c := range sent.Criteria {
		if c.Status != "met" {
			t.Fatalf("pass with unmet criterion %+v", c)
		}
	}
	for _, changed := range paths {
		// The last marking for a normalized path wins.
		i := len(sent.Paths) - 1
		for i >= 0 && path.Clean(sent.Paths[i].Path) != path.Clean(changed) {
			i--
		}
		if i < 0 || !sent.Paths[i].Read {
			t.Fatalf("pass without reading %s", changed)
		}
	}
}
