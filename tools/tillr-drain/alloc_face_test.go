package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
)

func runAllocFace(t *testing.T, args ...string) (int, string) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	done := make(chan string)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	code := allocFace(args)
	os.Stdout = old
	_ = w.Close()
	return code, <-done
}

// allocFixture is a checkout whose policy file declares two backends, two seats and the fixer
// work kind, with baseline caps: first=3 on backends, build=2 on seats, fixer=1 on work.
func allocFixture(t *testing.T) (root, storePath string) {
	t.Helper()
	isolateTillrConfigDir(t)
	root, storePath = configFixture(t)
	writeAllocPolicy(t, root, map[string]any{
		"backend_caps": map[string]int{"first": 3},
		"seat_caps":    map[string]int{"build": 2},
		"work_caps":    map[string]int{"fixer": 1},
	})
	return root, storePath
}

// isolateTillrConfigDir points the user config dir at an empty directory, so the policy rung
// walk cannot pick up a profile from the machine running the tests.
func isolateTillrConfigDir(t *testing.T) {
	t.Helper()
	t.Setenv("TILLR_CONFIG_DIR", t.TempDir())
}

func writeAllocPolicy(t *testing.T, root string, caps map[string]any) {
	t.Helper()
	doc := map[string]any{
		"default_backend": "first",
		"seats":           map[string]string{"build": "first", "design": "second"},
		"backends": map[string]any{
			"first":  map[string]any{"adapter": "/bin/true", "model": "m1", "timeout_seconds": 60},
			"second": map[string]any{"adapter": "/bin/true", "model": "m2", "timeout_seconds": 60},
		},
	}
	for k, v := range caps {
		doc[k] = v
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "config", "tillr")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "backend-policy.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func allocJSON(t *testing.T, args ...string) allocResult {
	t.Helper()
	code, out := runAllocFace(t, append(args, "--json")...)
	if code != 0 {
		t.Fatalf("alloc %v exit %d: %s", args, code, out)
	}
	var res allocResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("alloc --json: %v\n%s", err, out)
	}
	return res
}

func findCapKey(t *testing.T, keys []capKeyView, mapName, name string) capKeyView {
	t.Helper()
	for _, k := range keys {
		if k.Map == mapName && k.Name == name {
			return k
		}
	}
	t.Fatalf("no %s %s in %+v", mapName, name, keys)
	return capKeyView{}
}

func allocNow() time.Time { return time.Now().UTC() }

func sourcePolicy() string { return runtimeconfig.CapSourcePolicy }

func storedRows(t *testing.T, storePath string) map[string]runtimeconfig.Row {
	t.Helper()
	rows, err := runtimeconfig.Read(context.Background(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestAllocSetReplaceNoneAndResetShowTheRightSource(t *testing.T) {
	root, storePath := allocFixture(t)

	res := allocJSON(t, "--root", root, "--store", storePath, "--backend", "first=0")
	if k := findCapKey(t, res.Keys, runtimeconfig.BackendCaps, "first"); k.Cap == nil || *k.Cap != 0 || k.Source != "operator" {
		t.Fatalf("zero set = %+v, want cap 0 from operator", k)
	}
	if !reflect.DeepEqual(res.ChangedMaps, []string{runtimeconfig.BackendCaps}) {
		t.Fatalf("changed maps = %v", res.ChangedMaps)
	}

	res = allocJSON(t, "--root", root, "--store", storePath, "--backend", "first=5")
	if k := findCapKey(t, res.Keys, runtimeconfig.BackendCaps, "first"); k.Cap == nil || *k.Cap != 5 {
		t.Fatalf("replace = %+v, want 5", k)
	}

	res = allocJSON(t, "--root", root, "--store", storePath, "--backend", "first=none")
	if k := findCapKey(t, res.Keys, runtimeconfig.BackendCaps, "first"); k.Cap != nil || k.Source != "operator" {
		t.Fatalf("none = %+v, want no cap from operator", k)
	}

	res = allocJSON(t, "--root", root, "--store", storePath, "--backend", "first=reset")
	if k := findCapKey(t, res.Keys, runtimeconfig.BackendCaps, "first"); k.Cap == nil || *k.Cap != 3 || k.Source != "policy" {
		t.Fatalf("reset = %+v, want the policy baseline 3", k)
	}
	if _, ok := storedRows(t, storePath)[runtimeconfig.BackendCaps]; ok {
		t.Fatal("reset of the only key left a backend_caps row behind")
	}
}

func TestAllocTextPrintsEachKeyWithItsSourceAndNoneForARemovedCap(t *testing.T) {
	root, storePath := allocFixture(t)
	code, out := runAllocFace(t, "--root", root, "--store", storePath, "--seat", "build=none", "--backend", "first=0")
	if code != 0 {
		t.Fatalf("alloc exit %d: %s", code, out)
	}
	for _, want := range []string{"seat_caps build: build=none (operator)", "backend_caps first: first=0 (operator)", "zero cap pauses new claims", "next start applies it"} {
		if !strings.Contains(out, want) {
			t.Errorf("alloc text missing %q:\n%s", want, out)
		}
	}
}

func TestAllocRefusalsLeaveTheStoreAndItsEventsUnchanged(t *testing.T) {
	root, storePath := allocFixture(t)
	allocJSON(t, "--root", root, "--store", storePath, "--backend", "first=1")
	before := storedRows(t, storePath)
	eventsBefore := len(configEvents(t, storePath))

	refused := map[string][]string{
		"no option":          {},
		"undeclared backend": {"--backend", "ghost=1"},
		"undeclared seat":    {"--seat", "ghost=1"},
		"undeclared work":    {"--work", "nope=1"},
		"bare workflow name": {"--work", "scouted-design=1"},
		"workflow not here":  {"--work", "scouted-design@v1=1"},
		"bad value":          {"--backend", "first=many"},
		"negative value":     {"--backend", "first=-1"},
		"repeated key":       {"--backend", "first=1", "--backend", "first=2"},
		"empty name":         {"--backend", "=1"},
		"good plus bad":      {"--backend", "second=2", "--seat", "ghost=1"},
	}
	for name, extra := range refused {
		args := append([]string{"--root", root, "--store", storePath}, extra...)
		if code, out := runAllocFace(t, args...); code != 2 {
			t.Errorf("%s: exit %d, want 2: %s", name, code, out)
		}
	}
	if after := storedRows(t, storePath); !reflect.DeepEqual(before, after) {
		t.Fatalf("refusals changed the store:\nbefore %+v\nafter  %+v", before, after)
	}
	if got := len(configEvents(t, storePath)); got != eventsBefore {
		t.Fatalf("refusals wrote %d events", got-eventsBefore)
	}
}

func TestAllocResetAcceptsAnUndeclaredNameSoAStaleOverrideCanGo(t *testing.T) {
	root, storePath := allocFixture(t)
	if _, err := runtimeconfig.MergeCaps(context.Background(), storePath, []runtimeconfig.CapOp{
		{Map: runtimeconfig.SeatCaps, Name: "retired", Kind: runtimeconfig.CapSetNumber, Cap: 1},
	}, "op", allocNow(), false); err != nil {
		t.Fatal(err)
	}
	res := allocJSON(t, "--root", root, "--store", storePath, "--seat", "retired=reset")
	if k := findCapKey(t, res.Keys, runtimeconfig.SeatCaps, "retired"); k.Cap != nil {
		t.Fatalf("stale override reset = %+v, want no cap", k)
	}
	if _, ok := storedRows(t, storePath)[runtimeconfig.SeatCaps]; ok {
		t.Fatal("reset of the stale override left seat_caps behind")
	}
}

func TestAllocTwoCommandsChangingDifferentKeysOfOneMapKeepBoth(t *testing.T) {
	root, storePath := allocFixture(t)
	allocJSON(t, "--root", root, "--store", storePath, "--backend", "first=1")
	allocJSON(t, "--root", root, "--store", storePath, "--backend", "second=0")
	rows := storedRows(t, storePath)
	raw, ok := rows[runtimeconfig.BackendCaps].Value.(map[string]any)
	if !ok || raw["first"] != float64(1) || raw["second"] != float64(0) {
		t.Fatalf("backend_caps = %+v, want both keys", rows[runtimeconfig.BackendCaps].Value)
	}
}

func TestAllocEmitsOneChangedEventPerChangedMap(t *testing.T) {
	root, storePath := allocFixture(t)
	before := len(configEvents(t, storePath))
	res := allocJSON(t, "--root", root, "--store", storePath, "--backend", "first=1", "--seat", "build=0")
	if !reflect.DeepEqual(res.ChangedMaps, []string{runtimeconfig.BackendCaps, runtimeconfig.SeatCaps}) {
		t.Fatalf("changed maps = %v", res.ChangedMaps)
	}
	events := configEvents(t, storePath)[before:]
	if len(events) != 2 {
		t.Fatalf("events = %v, want one per changed map", events)
	}
	for i, want := range []string{runtimeconfig.BackendCaps, runtimeconfig.SeatCaps} {
		if events[i]["key"] != want || events[i]["source"] != "operator" {
			t.Errorf("event %d = %v, want %s from operator", i, events[i], want)
		}
	}
}

func TestAllocNoChangeWritesNoEvent(t *testing.T) {
	root, storePath := allocFixture(t)
	allocJSON(t, "--root", root, "--store", storePath, "--backend", "first=1")
	before := len(configEvents(t, storePath))
	res := allocJSON(t, "--root", root, "--store", storePath, "--backend", "first=1")
	if len(res.ChangedMaps) != 0 || len(configEvents(t, storePath)) != before {
		t.Fatalf("same value again changed maps %v or wrote events", res.ChangedMaps)
	}
}

func TestConfigShowsCapsThroughTheResolverBeforeAndAfterReset(t *testing.T) {
	root, storePath := allocFixture(t)
	by := configJSON(t, root, storePath)
	if got := by[runtimeconfig.BackendCaps]; got.Source != sourcePolicy() || len(got.Caps) != 1 || *got.Caps[0].Cap != 3 {
		t.Fatalf("baseline backend_caps = %+v, want first=3 from policy", got)
	}

	allocJSON(t, "--root", root, "--store", storePath, "--backend", "first=none", "--seat", "build=0")
	by = configJSON(t, root, storePath)
	if got := by[runtimeconfig.BackendCaps]; got.Source != "operator" || got.Caps[0].Cap != nil || got.Value.(map[string]any)["first"] != nil {
		t.Fatalf("removed backend cap = %+v, want none from operator", got)
	}
	if got := by[runtimeconfig.SeatCaps]; got.Caps[0].Cap == nil || *got.Caps[0].Cap != 0 {
		t.Fatalf("zero seat cap = %+v", got)
	}

	if code, out := runConfigFace(t, "--root", root, "--store", storePath, "--reset", "alloc"); code != 0 {
		t.Fatalf("config --reset alloc exit %d: %s", code, out)
	}
	by = configJSON(t, root, storePath)
	if got := by[runtimeconfig.BackendCaps]; got.Source != sourcePolicy() || *got.Caps[0].Cap != 3 {
		t.Fatalf("backend_caps after reset = %+v, want the baseline 3", got)
	}
	if got := by[runtimeconfig.SeatCaps]; got.Source != sourcePolicy() || *got.Caps[0].Cap != 2 {
		t.Fatalf("seat_caps after reset = %+v, want the baseline 2", got)
	}
	code, text := runConfigFace(t, "--root", root, "--store", storePath)
	if code != 0 || !strings.Contains(text, "first=3 (policy)") || !strings.Contains(text, "build=2 (policy)") {
		t.Fatalf("text config after reset exit %d:\n%s", code, text)
	}
}

func TestConfigStillWorksWhenThePolicyCannotLoad(t *testing.T) {
	isolateTillrConfigDir(t)
	root, storePath := configFixture(t)
	// With no policy file, alloc refuses a set; the override is stored directly to model one
	// left behind by an earlier policy.
	if _, err := runtimeconfig.Set(context.Background(), storePath, runtimeconfig.BackendCaps, map[string]any{"first": 2}, "op", allocNow(), false); err != nil {
		t.Fatal(err)
	}
	code, text := runConfigFace(t, "--root", root, "--store", storePath)
	if code != 0 || !strings.Contains(text, "first=2 (operator)") || !strings.Contains(text, "baseline missing") {
		t.Fatalf("config without a policy exit %d:\n%s", code, text)
	}
	by := configJSON(t, root, storePath)
	if got := by[runtimeconfig.BackendCaps]; got.Source != "operator" || !strings.Contains(got.Detail, "baseline missing") {
		t.Fatalf("backend_caps without a policy = %+v", got)
	}
	if code, out := runAllocFace(t, "--root", root, "--store", storePath, "--backend", "first=1"); code != 2 {
		t.Fatalf("set without a readable policy exit %d, want 2: %s", code, out)
	}
	if code, _ := runAllocFace(t, "--root", root, "--store", storePath, "--backend", "first=reset"); code != 0 {
		t.Fatalf("reset without a readable policy exit %d, want 0", code)
	}
}

func TestAllocWorkCapsUseTheCheckoutsWorkflows(t *testing.T) {
	root, storePath := allocFixture(t)
	wfDir := filepath.Join(root, "config", "tillr", "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wfDir, "scouted-design@v1.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := allocJSON(t, "--root", root, "--store", storePath, "--work", "scouted-design@v1=2", "--work", "mechanic=0")
	if k := findCapKey(t, res.Keys, runtimeconfig.WorkCaps, "scouted-design@v1"); k.Cap == nil || *k.Cap != 2 {
		t.Fatalf("work cap = %+v, want 2", k)
	}
	if k := findCapKey(t, res.Keys, runtimeconfig.WorkCaps, "mechanic"); k.Cap == nil || *k.Cap != 0 {
		t.Fatalf("mechanic cap = %+v, want 0", k)
	}
}

func TestAllocWithStoreOnlyDerivesTheCheckoutFromThePath(t *testing.T) {
	_, storePath := allocFixture(t)
	// The policy is read from the checkout the store implies, so a valid set succeeds.
	if code, out := runAllocFace(t, "--store", storePath, "--backend", "first=1"); code != 0 {
		t.Fatalf("alloc --store only exit %d: %s", code, out)
	}
}

func TestAllocNeedsAStoreOrRoot(t *testing.T) {
	// The store flag falls back to TILLR_LOOP_STORE and to the repository the working
	// directory is in. Clear the first and leave the second, so no default names a store and
	// the face refuses on its own check, wherever the test runs (a sandbox may not read the
	// enclosing checkout's .tillr.toml).
	t.Setenv("TILLR_LOOP_STORE", "")
	t.Chdir(t.TempDir())
	if code, _ := runAllocFace(t, "--backend", "first=1"); code != 2 {
		t.Fatalf("alloc with no root or store exit %d, want 2", code)
	}
}

// TestAllocAndConfigPrintTheSameCapAndSource runs alloc, then config, after an override, a
// removed cap, a reset of a baseline key and a reset of an override. Each key alloc prints must
// match config's entry for it: the same cap (or none) and the same source.
func TestAllocAndConfigPrintTheSameCapAndSource(t *testing.T) {
	root, storePath := allocFixture(t)
	steps := [][]string{
		{"--backend", "first=0"},
		{"--seat", "build=none"},
		{"--work", "fixer=reset"},
		{"--backend", "first=reset"},
	}
	for _, step := range steps {
		res := allocJSON(t, append([]string{"--root", root, "--store", storePath}, step...)...)
		if len(res.Keys) == 0 {
			t.Fatalf("alloc %v printed no keys", step)
		}
		by := configJSON(t, root, storePath)
		for _, k := range res.Keys {
			if got := findCapKey(t, by[k.Map].Caps, k.Map, k.Name); !reflect.DeepEqual(got, k) {
				t.Fatalf("after alloc %v: alloc prints %+v, config prints %+v", step, k, got)
			}
		}
	}
}
