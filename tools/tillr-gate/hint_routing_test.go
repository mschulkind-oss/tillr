package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/shards"
)

// hintTestEnv is the process environment with the four hint names removed and the
// given entries appended, so the test never mutates the real process environment.
func hintTestEnv(extra map[string]string) []string {
	hint := map[string]bool{
		shards.FailFastEnv: true, shards.PriorityUnitsEnv: true,
		shards.HintChecksEnv: true, shards.PriorityUnitsByCheckEnv: true,
	}
	var env []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !hint[name] {
			env = append(env, entry)
		}
	}
	for name, value := range extra {
		env = append(env, name+"="+value)
	}
	return env
}

func TestCheckEnvRoutesHintsPerCheck(t *testing.T) {
	t.Setenv("GOCACHE", t.TempDir())
	dir := t.TempDir()
	write := func(name string, v any) string {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	unitsA := write("a.json", []string{"pkg/x:TestBroken"})
	unitsB := write("b.json", []string{"tests/x.py::test_broken"})
	shared := write("shared.json", []string{"shared"})
	byCheck := write("by-check.json", map[string]string{"suite-a": unitsA, "suite-b": unitsB})
	malformed := filepath.Join(dir, "malformed.json")
	if err := os.WriteFile(malformed, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}

	const unset = "\x00unset"
	type want struct{ failFast, units string }
	for _, tc := range []struct {
		name            string
		filter, byCheck string
		want            map[string]want
	}{
		{"filter unset passes through", unset, unset, map[string]want{
			"suite-a": {"1", shared}, "suite-d": {"1", shared}}},
		{"empty filter fails closed", "", byCheck, map[string]want{
			"suite-a": {unset, unset}, "suite-d": {unset, unset}}},
		{"separator-only filter fails closed", " , ", byCheck, map[string]want{
			"suite-a": {unset, unset}}},
		{"each recipient gets only its own units", "suite-a, suite-b,suite-c", byCheck, map[string]want{
			"suite-a": {"1", unitsA}, "suite-b": {"1", unitsB}, "suite-c": {"1", unset}, "suite-d": {unset, unset}}},
		{"malformed map keeps fail-fast only", "suite-a", malformed, map[string]want{
			"suite-a": {"1", unset}, "suite-d": {unset, unset}}},
		{"missing map file keeps fail-fast only", "suite-a", filepath.Join(dir, "absent.json"), map[string]want{
			"suite-a": {"1", unset}}},
		{"map unset drops the shared file", "suite-a", unset, map[string]want{
			"suite-a": {"1", unset}, "suite-d": {unset, unset}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			extra := map[string]string{
				shards.FailFastEnv:      "1",
				shards.PriorityUnitsEnv: shared,
			}
			if tc.filter != unset {
				extra[shards.HintChecksEnv] = tc.filter
			}
			if tc.byCheck != unset {
				extra[shards.PriorityUnitsByCheckEnv] = tc.byCheck
			}
			for id, w := range tc.want {
				env := shards.EnvSliceToMap(func() []string {
					out, _ := checkEnvFrom(PlanCheck{CheckID: id}, hintTestEnv(extra))
					return out
				}())
				got := func(name string) string {
					if v, ok := env[name]; ok {
						return v
					}
					return unset
				}
				if g := (want{got(shards.FailFastEnv), got(shards.PriorityUnitsEnv)}); g != w {
					t.Errorf("%s hints = %q, want %q", id, g, w)
				}
				for _, name := range []string{shards.HintChecksEnv, shards.PriorityUnitsByCheckEnv} {
					if got(name) != unset {
						t.Errorf("%s inherited %s", id, name)
					}
				}
			}
		})
	}
}
