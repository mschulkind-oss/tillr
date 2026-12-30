package export

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
)

func overlayTestMachines() []*spec.Machine {
	return []*spec.Machine{{
		Name: "job_queue",
		States: []spec.State{
			{Name: "pending", Initial: true},
			{Name: "claimed", Held: true},
			{Name: "done", Terminal: true},
		},
		Transitions: []spec.Transition{
			{From: "pending", Event: "claim", To: "claimed"},
			{From: "claimed", Event: "finish", To: "done"},
		},
	}}
}

const overlayTestCaptured = `"2026-12-30T00:00:00Z"`

// overlayJSON builds a snapshot bound to digest with the given body fields.
func overlayJSON(digest, extra string) string {
	s := fmt.Sprintf(`{"version":1,"digest":%q,"captured_at":%s`, digest, overlayTestCaptured)
	if extra != "" {
		s += "," + extra
	}
	return s + "}"
}

func TestGraphDigestIsOrderIndependentAndSensitive(t *testing.T) {
	t.Parallel()
	base := GraphDigest(overlayTestMachines())
	if !strings.HasPrefix(base, "sha256:") {
		t.Fatalf("digest %q lacks sha256 prefix", base)
	}
	m := overlayTestMachines()
	m[0].States[0], m[0].States[2] = m[0].States[2], m[0].States[0]
	m[0].Transitions[0], m[0].Transitions[1] = m[0].Transitions[1], m[0].Transitions[0]
	if got := GraphDigest(m); got != base {
		t.Fatalf("reordering declarations changed digest: %s vs %s", got, base)
	}
	variants := map[string]func(*spec.Machine){
		"initial flag":  func(m *spec.Machine) { m.States[0].Initial = false },
		"terminal flag": func(m *spec.Machine) { m.States[2].Terminal = false },
		"held flag":     func(m *spec.Machine) { m.States[1].Held = false },
		"transition":    func(m *spec.Machine) { m.Transitions[0].To = "done" },
		"spawn": func(m *spec.Machine) {
			m.Transitions[0].Spawns = &spec.SpawnSpec{Machine: "child", Entry: "start", Slot: "s"}
		},
		"await": func(m *spec.Machine) {
			m.Transitions[1].Awaits = &spec.AwaitSpec{Slot: "s", Outcomes: []string{"ok"}}
		},
		"slot": func(m *spec.Machine) {
			m.Slots = []spec.SlotDecl{{Name: "s", Machine: "child", Entry: "start", Outcomes: []string{"ok"}}}
		},
	}
	for name, mutate := range variants {
		v := overlayTestMachines()
		mutate(v[0])
		if GraphDigest(v) == base {
			t.Errorf("%s change did not alter digest", name)
		}
	}
}

func TestParseOverlayAcceptsValidSnapshot(t *testing.T) {
	t.Parallel()
	machines := overlayTestMachines()
	digest := GraphDigest(machines)
	body := `"items":3,"machines":[{"name":"job_queue",` +
		`"counts":[{"state":"pending","count":0},{"state":"claimed","count":2}],` +
		`"traces":[{"id":"t1","steps":[{"seq":1,"state":"pending"},{"seq":4,"state":"claimed"}]}]}]`
	ov, err := ParseOverlay(strings.NewReader(overlayJSON(digest, body)), machines)
	if err != nil {
		t.Fatalf("valid overlay rejected: %v", err)
	}
	if ov.Items == nil || *ov.Items != 3 || ov.Traced != nil {
		t.Fatalf("counts not preserved as unavailable-when-absent: %+v", ov)
	}
	if *ov.Machines[0].Counts[0].Count != 0 {
		t.Fatalf("explicit zero count must read as zero")
	}
}

func TestOverlayRejections(t *testing.T) {
	t.Parallel()
	machines := overlayTestMachines()
	digest := GraphDigest(machines)
	cases := map[string]string{
		"unknown field":        overlayJSON(digest, `"bogus":1`),
		"raw duplicate key":    overlayJSON(digest, `"items":1,"items":2`),
		"duplicate nested key": overlayJSON(digest, `"machines":[{"name":"job_queue","name":"job_queue"}]`),
		"duplicate machine":    overlayJSON(digest, `"machines":[{"name":"job_queue"},{"name":"job_queue"}]`),
		"unknown machine":      overlayJSON(digest, `"machines":[{"name":"ghost"}]`),
		"unknown state":        overlayJSON(digest, `"machines":[{"name":"job_queue","counts":[{"state":"ghost","count":1}]}]`),
		"duplicate count":      overlayJSON(digest, `"machines":[{"name":"job_queue","counts":[{"state":"done","count":1},{"state":"done","count":2}]}]`),
		"omitted count":        overlayJSON(digest, `"machines":[{"name":"job_queue","counts":[{"state":"done"}]}]`),
		"negative count":       overlayJSON(digest, `"machines":[{"name":"job_queue","counts":[{"state":"done","count":-1}]}]`),
		"negative items":       overlayJSON(digest, `"items":-1`),
		"duplicate trace id":   overlayJSON(digest, `"machines":[{"name":"job_queue","traces":[{"id":"t","steps":[]},{"id":"t","steps":[]}]}]`),
		"blank trace id":       overlayJSON(digest, `"machines":[{"name":"job_queue","traces":[{"id":"","steps":[]}]}]`),
		"unknown trace state":  overlayJSON(digest, `"machines":[{"name":"job_queue","traces":[{"id":"t","steps":[{"seq":1,"state":"ghost"}]}]}]`),
		"zero sequence":        overlayJSON(digest, `"machines":[{"name":"job_queue","traces":[{"id":"t","steps":[{"seq":0,"state":"done"}]}]}]`),
		"non-increasing seq":   overlayJSON(digest, `"machines":[{"name":"job_queue","traces":[{"id":"t","steps":[{"seq":2,"state":"done"},{"seq":2,"state":"done"}]}]}]`),
		"digest mismatch":      overlayJSON("sha256:00", ""),
		"version mismatch":     fmt.Sprintf(`{"version":2,"digest":%q,"captured_at":%s}`, digest, overlayTestCaptured),
		"missing version":      fmt.Sprintf(`{"digest":%q,"captured_at":%s}`, digest, overlayTestCaptured),
		"blank captured_at":    fmt.Sprintf(`{"version":1,"digest":%q,"captured_at":"  "}`, digest),
		"invalid captured_at":  fmt.Sprintf(`{"version":1,"digest":%q,"captured_at":"yesterday"}`, digest),
		"trailing object":      overlayJSON(digest, "") + " {}",
		"trailing garbage":     overlayJSON(digest, "") + " x",
		"not json":             "{",
	}
	for name, in := range cases {
		name, in := name, in
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if ov, err := ParseOverlay(strings.NewReader(in), machines); err == nil {
				t.Fatalf("accepted %s: %+v", name, ov)
			}
		})
	}
}

func TestOverlaySizeLimit(t *testing.T) {
	t.Parallel()
	machines := overlayTestMachines()
	base := overlayJSON(GraphDigest(machines), "")
	atLimit := base + strings.Repeat(" ", MaxOverlayBytes-len(base))
	if _, err := ParseOverlay(strings.NewReader(atLimit), machines); err != nil {
		t.Fatalf("overlay of exactly %d bytes rejected: %v", MaxOverlayBytes, err)
	}
	over := atLimit + " "
	if len(over) != MaxOverlayBytes+1 {
		t.Fatalf("setup: got %d bytes", len(over))
	}
	if _, err := ParseOverlay(bytes.NewReader([]byte(over)), machines); err == nil {
		t.Fatalf("accepted %d-byte overlay", len(over))
	}
}
