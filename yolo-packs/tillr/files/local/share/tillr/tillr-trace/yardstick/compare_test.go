package yardstick

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("v1/examples/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestConformance(t *testing.T) {
	for _, name := range []string{"savings", "regression", "incomplete", "retry", "fault", "identical"} {
		t.Run(name, func(t *testing.T) {
			out, err := Compare(fixture(t, name+".case"))
			if err != nil {
				t.Fatal(err)
			}
			var want, got any
			if err = json.Unmarshal(fixture(t, name+".result"), &want); err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal(out, &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got %s, want %v", out, want)
			}
		})
	}
}

func TestMeasuredImprovement(t *testing.T) {
	src := string(fixture(t, "savings.case"))
	src = strings.Replace(src, `"synthetic"`, `"measured"`, 1)
	src = strings.Replace(src, `"decision": "alpha"`, `"decision": "wrong"`, 1)
	data, err := Compare([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	var got result
	if err = json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Units != "measured" || got.Change["correct"] == nil || *got.Change["correct"] != 1 {
		t.Fatal(string(data))
	}
}

func TestInvalid(t *testing.T) {
	src := string(fixture(t, "savings.case"))
	for _, edit := range [][2]string{
		{`"1"`, `"2"`},
		{`"settings"`, `"extra"`},
		{`"version"`, `"version":"1","version"`},
		{`"alpha"`, `""`},
		{`"attempts"`, `"Attempts"`},
		{`"decision": "alpha",`, ``},
		{`"usage"`, `"usages"`},
		{`"b1"`, `"t1"`},
		{`"baseline"`, `"other"`},
		{`"tokens": 100`, `"tokens": null`},
		{`100,`, `2147483648,`},
		{`"input_sha256": "`, `"input_sha256": "z`},
		{`"units": "synthetic"`, `"units": "usd"`},
	} {
		s := strings.Replace(src, edit[0], edit[1], 1)
		if s == src {
			t.Fatal(edit)
		}
		if _, err := Compare([]byte(s)); err == nil {
			t.Errorf("accepted edit %v", edit)
		}
	}
}

func pairCase(attempts ...string) []byte {
	return []byte(`{"version":"1","case_id":"retry","pair_id":"target","revision":"r","units":"synthetic",
		"settings":{"model":"m","backend":"b","effort":"e","tools":"t","policy":"p"},
		"expected":"yes","attempts":[` + strings.Join(attempts, ",") + `]}`)
}

const (
	baseInput  = `"input_sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`
	treatInput = `"input_sha256":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"`
	oldBase    = `{"id":"b1","pair_id":"old","arm":"baseline",` + baseInput + `,"decision":"yes","usage":{"tokens":11}}`
	oldFault   = `{"id":"t1","pair_id":"old","arm":"treatment",` + treatInput + `,"decision":null,"usage":{"tokens":13}}`
	newBase    = `{"id":"b2","pair_id":"target","arm":"baseline",` + baseInput + `,"decision":"yes","usage":{"tokens":7}}`
	newTreat   = `{"id":"t2","pair_id":"target","arm":"treatment",` + treatInput + `,"decision":"yes","usage":{"tokens":5}}`
)

func TestAuthorizedPair(t *testing.T) {
	fault := strings.Replace(newTreat, `"yes"`, `null`, 1)
	oldSuccess := strings.Replace(oldFault, `null`, `"yes"`, 1)
	for _, tc := range []struct {
		name                string
		attempts            []string
		status              string
		baseline, treatment string
		same, change        string
	}{
		{"partial retry", []string{oldBase, newTreat}, "incomplete",
			`{"selected_id":null,"correct":null,"selected":null,"total":{"tokens":11}}`, `{"selected_id":"t2"}`, `null`, `null`},
		{"absent target", []string{oldBase, oldSuccess}, "incomplete",
			`{"selected_id":null}`, `{"selected_id":null,"correct":null,"selected":null,"total":{"tokens":13}}`, `null`, `null`},
		{"no baseline history", []string{fault}, "incomplete",
			`null`, `{"selected_id":"t2"}`, `null`, `null`},
		{"fault before identical", []string{newBase, strings.Replace(fault, treatInput, baseInput, 1)}, "fault",
			`{"selected_id":"b2"}`, `{"selected_id":"t2","correct":null}`, `true`, `null`},
		{"failed run then retry", []string{oldFault, newBase, newTreat}, "compared",
			`{"selected_id":"b2","total":{"tokens":7}}`, `{"selected_id":"t2","correct":true,"selected":{"tokens":5},"total":{"tokens":18}}`, `false`, `{"tokens":11}`},
		{"out of order replay", []string{newTreat, oldFault, newBase, oldFault}, "compared",
			`{"selected_id":"b2","total":{"tokens":7}}`, `{"selected_id":"t2","correct":true,"selected":{"tokens":5},"total":{"tokens":18}}`, `false`, `{"tokens":11}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := Compare(pairCase(tc.attempts...))
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatal(err)
			}
			if got["pair_id"] != "target" || got["status"] != tc.status {
				t.Fatal(string(out))
			}
			for field, src := range map[string]string{"baseline": tc.baseline, "treatment": tc.treatment, "same_input": tc.same, "change": tc.change} {
				var want any
				if err := json.Unmarshal([]byte(src), &want); err != nil {
					t.Fatal(err)
				}
				checkFields(t, field, got, want)
			}
		})
	}
}

func checkFields(t *testing.T, field string, obj map[string]any, want any) {
	t.Helper()
	got, exists := obj[field]
	if fields, ok := want.(map[string]any); ok {
		if nested, ok := got.(map[string]any); ok {
			for k, v := range fields {
				checkFields(t, k, nested, v)
			}
			return
		}
	}
	if !exists || !reflect.DeepEqual(got, want) {
		t.Errorf("%s in %v: want %v", field, obj, want)
	}
}

func TestPairConflicts(t *testing.T) {
	for name, other := range map[string]string{
		"same run different pair":  strings.Replace(oldBase, `"old"`, `"target"`, 1),
		"same historical slot":     strings.Replace(oldBase, `"b1"`, `"b3"`, 1),
		"same run different usage": strings.Replace(oldBase, `11`, `12`, 1),
	} {
		if _, err := Compare(pairCase(oldBase, other)); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	for _, pair := range []string{`"pair_id":"target",`, `"pair_id":"old",`} {
		for _, replacement := range []string{``, `"pair_id":"",`, `"pair_id":null,`, `"pair_id":1,`} {
			src := strings.Replace(string(pairCase(oldBase)), pair, replacement, 1)
			if _, err := Compare([]byte(src)); err == nil {
				t.Errorf("accepted %s", src)
			}
		}
	}
}
