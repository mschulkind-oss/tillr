package export_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/tools/statemap/export"
	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
	"github.com/mschulkind-oss/tillr/tools/statemap/verify"
)

// fixtureSpecs are hermetic canonical machines: they live in a t.TempDir()
// repository, so tests never read the real repository (or its .statemap.json),
// which keeps them passing under go-test-statemap --landlock.
var fixtureSpecs = map[string]string{
	"tools/alpha/alpha.sm": `machine alpha_queue
  package alpha
  rationale:
    Queue lifecycle for fixture tests.

state pending initial
state claimed held
state done terminal

event claim
event finish

from pending on claim -> claimed
    witness "claim_count + 1"
    actor   drain
    code    "claimFixture in tools/alpha/alpha.go"

from claimed on finish -> done
    witness "claim_count"
    actor   drain
    code    "finishFixture in tools/alpha/alpha.go"
`,
	"tools/beta/beta.sm": `machine beta_gate
  package beta
  rationale:
    Gate lifecycle for fixture tests. Display text </script><b>x</b> stays data.

state open initial
state closed terminal

event shut

from open on shut -> closed
    witness "shut_count"
    actor   drain
    code    "shutFixture in tools/beta/beta.go"
`,
}

// fixtureRepo writes the hermetic fixture specs under a fresh temp directory.
func fixtureRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for rel, body := range fixtureSpecs {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func canonicalMachines(t *testing.T) []*spec.Machine {
	t.Helper()
	ms, err := verify.LoadCanonical(fixtureRepo(t), "", nil)
	if err != nil {
		t.Fatalf("LoadCanonical: %v", err)
	}
	if len(ms) != 2 {
		t.Fatalf("expected 2 fixture machines, got %d", len(ms))
	}
	return ms
}

func validOverlay(t *testing.T, ms []*spec.Machine) export.Overlay {
	t.Helper()
	m := ms[0]
	st := m.States[0].Name
	return export.Overlay{
		Version:    1,
		Digest:     export.GraphDigest(ms),
		CapturedAt: "2026-01-01T00:00:00Z",
		Machines: []export.OverlayMachine{{
			Name:   m.Name,
			Counts: []export.OverlayCount{{State: st, Count: intPtr(2)}},
			Traces: []export.OverlayTrace{{ID: "t1", Steps: []export.OverlayStep{{Seq: 1, State: st}, {Seq: 2, State: st}}}},
		}},
	}
}

func intPtr(v int) *int { return &v }

// externalRefs reports external resource references. The SVG namespace URI is
// not a fetch and internal "url(#id)" marker references are local, so both are
// allowed; any other http(s), protocol-relative, CSS-import or script/link
// reference to an outside resource is a leak.
func externalRefs(out []byte) []string {
	s := strings.ReplaceAll(string(out), `xmlns="http://www.w3.org/2000/svg"`, "")
	var found []string
	for _, banned := range []string{"http://", "https://", "<link", " src=", "@import", "url(http", "url(\"http", "url('http", "url(//", "url(\"//", "src=\"//"} {
		if strings.Contains(s, banned) {
			found = append(found, banned)
		}
	}
	return found
}

func TestRenderHTMLIsDeterministicAndSelfContained(t *testing.T) {
	ms := canonicalMachines(t)
	a, err := export.RenderHTML(ms, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := export.RenderHTML(ms, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("export.RenderHTML is not deterministic")
	}
	if refs := externalRefs(a); len(refs) > 0 {
		t.Fatalf("atlas references external resources: %v", refs)
	}
	if !bytes.Contains(a, []byte(`id="composition"`)) {
		t.Fatal("missing composition diagram")
	}
	for _, m := range ms {
		if !bytes.Contains(a, []byte("<h2>"+m.Name+"</h2>")) {
			t.Fatalf("missing machine diagram for %s", m.Name)
		}
	}
	for i := range ms {
		anchor := fmt.Sprintf("diagram-m%d", i)
		if !bytes.Contains(a, []byte(`href="#`+anchor+`"`)) || !bytes.Contains(a, []byte(`id="`+anchor+`"`)) {
			t.Fatalf("machine %d navigation anchor %s has no matching section", i, anchor)
		}
	}
	if !bytes.Contains(a, []byte("count unavailable")) {
		t.Fatal("absent overlay must render counts as unavailable")
	}
}

func TestRenderHTMLIgnoresDeclarationOrder(t *testing.T) {
	ms := canonicalMachines(t)
	rev := []*spec.Machine{ms[1], ms[0]}
	a, err := export.RenderHTML(ms, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := export.RenderHTML(rev, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("reordered canonical machines changed the atlas bytes")
	}
}

func TestRenderHTMLRejectsInvalidSpec(t *testing.T) {
	ms := canonicalMachines(t)
	bad := &spec.Machine{Name: "broken", File: "broken.sm"}
	if _, err := export.RenderHTML(append([]*spec.Machine{bad}, ms...), nil); err == nil {
		t.Fatal("expected invalid machine to be rejected")
	}
}

func TestRenderHTMLEscapesTraceIDsAndDisplayText(t *testing.T) {
	ms := canonicalMachines(t)
	o := validOverlay(t, ms)
	o.Machines[0].Traces[0].ID = "</script><b>x</b>"
	ov, err := export.ParseOverlay(bytes.NewReader(encodeJSON(t, o)), ms)
	if err != nil {
		t.Fatal(err)
	}
	out, err := export.RenderHTML(ms, ov)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte("<b>x</b>")) {
		t.Fatal("trace id leaked unescaped markup")
	}
	if !bytes.Contains(out, []byte("&lt;/script&gt;")) {
		t.Fatal("expected trace id rendered as escaped data")
	}
	if bytes.Contains(out, []byte("Display text </script><b>x</b>")) {
		t.Fatal("rationale leaked unescaped markup")
	}
}

func TestRenderHTMLRendersOverlayCountsAndTraces(t *testing.T) {
	ms := canonicalMachines(t)
	ov, err := export.ParseOverlay(bytes.NewReader(encodeJSON(t, validOverlay(t, ms))), ms)
	if err != nil {
		t.Fatal(err)
	}
	out, err := export.RenderHTML(ms, ov)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out, []byte("count 2")) {
		t.Fatal("overlay count not rendered")
	}
}

func encodeJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
