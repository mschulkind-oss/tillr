package export_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/tools/statemap/export"
	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
)

// prototypeSpec names states after Object.prototype members. Path following and
// filtering must treat them as plain data, never as inherited lookups.
const prototypeSpec = `machine proto_probe
  package probe
  rationale:
    Identifiers that collide with Object.prototype keys.

state constructor initial
state toString wait owner=drain timeout=1m escalate=hasOwnProperty
state hasOwnProperty terminal

event step

from constructor on step -> toString
    witness "step_count + 1"
    actor   drain
    code    "stepProbe in tools/probe/probe.go"

from toString on step -> hasOwnProperty
    witness "step_count"
    actor   drain
    code    "finishProbe in tools/probe/probe.go"
`

func TestAtlasEveryDiagramHasOfflineControls(t *testing.T) {
	out, err := export.RenderHTML(canonicalMachines(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	html := string(out)
	machines := strings.Count(html, `data-kind="machine"`)
	if machines != 2 {
		t.Fatalf("want 2 per-machine diagrams, got %d", machines)
	}
	if !strings.Contains(html, `data-kind="composition"`) {
		t.Fatal("composition diagram missing")
	}
	// Every diagram block carries the same control set, and each SVG has an
	// initial viewBox fit so large graphs open visible.
	for _, block := range strings.Split(html, `class="diagram"`)[1:] {
		for _, want := range []string{`type="search"`, `class="fs"`, `class="reset"`, `viewBox="`} {
			if !strings.Contains(block[:min(len(block), 2000)], want) {
				t.Fatalf("diagram missing %s", want)
			}
		}
	}
	// The composition gets a trace selector, and its roots are path starts.
	if !strings.Contains(html, `aria-label="observed machine"`) {
		t.Fatal("composition observed-machine selector missing")
	}
	if !strings.Contains(html, `data-initial="1"`) {
		t.Fatal("composition has no path-following roots")
	}
	if refs := externalRefs(out); len(refs) != 0 {
		t.Fatalf("external resources: %v", refs)
	}
}

func TestAtlasScriptUsesMapForStateLookups(t *testing.T) {
	out, err := export.RenderHTML(canonicalMachines(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	html := string(out)
	for _, want := range []string{"new Map()", "prev.has(", "hit.get("} {
		if !strings.Contains(html, want) {
			t.Fatalf("script lacks %q", want)
		}
	}
	for _, banned := range []string{"in prev", "hit = {}", "prev = {}"} {
		if strings.Contains(html, banned) {
			t.Fatalf("script still uses plain-object lookup %q", banned)
		}
	}
}

func TestAtlasPrototypeKeyIdentifiersRenderAsData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "probe.sm")
	if err := os.WriteFile(path, []byte(prototypeSpec), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := spec.ParseFile(path)
	if err != nil {
		t.Fatalf("ParseFile: %v", err)
	}
	out, err := export.RenderHTML([]*spec.Machine{m}, nil)
	if err != nil {
		t.Fatal(err)
	}
	html := string(out)
	for _, name := range []string{"constructor", "toString", "hasOwnProperty"} {
		if !strings.Contains(html, `data-name="`+name+`"`) {
			t.Fatalf("state %s not rendered as a node", name)
		}
	}
	// Each identifier appears as an edge endpoint, so path following and search
	// see the same names the nodes carry.
	if !strings.Contains(html, `data-from="constructor" data-to="toString"`) {
		t.Fatal("edge endpoints lost for prototype-key states")
	}
}
