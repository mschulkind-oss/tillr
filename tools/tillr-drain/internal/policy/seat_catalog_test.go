package policy

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	workflowir "github.com/mschulkind-oss/tillr/workflow"
)

const catalogDoc = `{"read_only_seats":["triage"],"seat_purposes":{"build":"Build it.","triage":"Triage it."}}`

// catalogPolicyDoc maps the given seats and carries whatever extra top-level JSON it is given.
func catalogPolicyDoc(seats, extra string) string {
	return `{` + extra + `"default_backend":"first","seats":{` + seats + `},"backends":{"first":{"adapter":"true","model":"a","effort":"medium"}}}`
}

func rootWithCatalog(t *testing.T, catalog string) string {
	t.Helper()
	root := t.TempDir()
	if catalog != "" {
		path := SeatCatalogPath(root)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(catalog), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestSeatCatalogBacksAProfileWithNoInlineBlocks(t *testing.T) {
	t.Parallel()
	root := rootWithCatalog(t, catalogDoc)
	p, err := DecodePolicyAt(root, "profile.json", []byte(catalogPolicyDoc(`"build":"first","triage":"first"`, "")))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.ReadOnlySeats, []string{"triage"}) || p.SeatPurposes["build"] != "Build it." || len(p.SeatPurposes) != 2 {
		t.Fatalf("catalog not applied: read_only=%v purposes=%v", p.ReadOnlySeats, p.SeatPurposes)
	}
}

func TestSeatCatalogOverridesInlineBlocks(t *testing.T) {
	t.Parallel()
	root := rootWithCatalog(t, catalogDoc)
	inline := `"read_only_seats":["build"],"seat_purposes":{"build":"inline","ghost":"unmapped"},`
	p, err := DecodePolicyAt(root, "profile.json", []byte(catalogPolicyDoc(`"build":"first","triage":"first"`, inline)))
	if err != nil {
		t.Fatalf("inline blocks must be ignored, not checked: %v", err)
	}
	if !reflect.DeepEqual(p.ReadOnlySeats, []string{"triage"}) || p.SeatPurposes["build"] != "Build it." || len(p.SeatPurposes) != 2 {
		t.Fatalf("inline blocks leaked: read_only=%v purposes=%v", p.ReadOnlySeats, p.SeatPurposes)
	}
}

func TestSeatCatalogRefusesAProfileMissingACatalogSeat(t *testing.T) {
	t.Parallel()
	root := rootWithCatalog(t, catalogDoc)
	_, err := DecodePolicyAt(root, "profile.json", []byte(catalogPolicyDoc(`"build":"first"`, "")))
	if err == nil || !strings.Contains(err.Error(), `"triage"`) {
		t.Fatalf("want a refusal naming the unmapped catalog seat triage, got %v", err)
	}
}

func TestSeatCatalogAcceptsAndReportsAnExtraSeat(t *testing.T) {
	t.Parallel()
	root := rootWithCatalog(t, catalogDoc)
	doc := catalogPolicyDoc(`"build":"first","triage":"first","extra":"other"`, "")
	doc = strings.Replace(doc, `"backends":{`, `"backends":{"other":{"adapter":"true","model":"b","effort":"medium"},`, 1)
	p, err := DecodePolicyAt(root, "profile.json", []byte(doc))
	if err != nil {
		t.Fatalf("an extra seat must be accepted: %v", err)
	}
	if got := p.UnusedSeats(); !reflect.DeepEqual(got, []string{"extra"}) {
		t.Fatalf("unused seats = %v, want [extra]", got)
	}
	if got := ActiveSeatBackends(p); !reflect.DeepEqual(got, []string{"first"}) {
		t.Fatalf("ActiveSeatBackends = %v, want [first]: the unused seat's backend must not count", got)
	}
	show := buildShow(p, "x", "profile.json", ProfileReady)
	var out bytes.Buffer
	show.WriteText(&out)
	if !strings.Contains(out.String(), "extra") || !strings.Contains(out.String(), "unused") {
		t.Fatalf("profile show must mark the extra seat unused:\n%s", out.String())
	}
}

func TestLegacyInlinePolicyLoadsWithoutACatalog(t *testing.T) {
	t.Parallel()
	root := rootWithCatalog(t, "")
	inline := `"read_only_seats":["triage"],"seat_purposes":{"build":"inline build","triage":"inline triage"},`
	p, err := DecodePolicyAt(root, "profile.json", []byte(catalogPolicyDoc(`"build":"first","triage":"first","extra":"first"`, inline)))
	if err != nil {
		t.Fatal(err)
	}
	if p.SeatPurposes["build"] != "inline build" || len(p.UnusedSeats()) != 0 {
		t.Fatalf("legacy policy: purposes=%v unused=%v", p.SeatPurposes, p.UnusedSeats())
	}
	if _, err := DecodePolicyAt(root, "profile.json", []byte(catalogPolicyDoc(`"build":"first"`, inline))); err == nil {
		t.Fatal("a legacy policy missing a seat_purposes seat must still be refused")
	}
}

func TestSeatCatalogMalformedFileIsRefused(t *testing.T) {
	t.Parallel()
	root := rootWithCatalog(t, `{"seat_purposes":{}}`)
	if _, err := LoadSeatCatalog(root); err == nil {
		t.Fatal("a catalog with no seat_purposes must be refused")
	}
}

func TestPilotSeatContract(t *testing.T) {
	catalog, err := LoadSeatCatalog("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	if catalog == nil {
		t.Fatalf("missing pilot seat catalog at %s", SeatCatalogPath("../../../.."))
	}
	p := &Policy{DefaultBackend: "first", Seats: map[string]string{"build": "first"}}
	p.applySeatCatalog(catalog)
	build := &workflowir.SeatFit{Version: 1, Tools: []string{"read", "edit", "run"}, Output: "patch", Proof: []string{"targeted-checks"}}
	tricky := *build
	tricky.Proof = []string{"targeted-checks", "failure-reproduction"}
	paths := []string{"a.go", "b.go", "c.go", "d.go", "e.go"}
	for _, backend := range []string{"first", "second"} {
		p.Seats["build"] = backend
		if err := p.CheckSeatFit("build", "write", 1, paths, build); err == nil {
			t.Fatalf("%s admitted an over-broad build", backend)
		}
		if err := p.CheckSeatFit("tricky", "write", 1, paths, &tricky); err != nil {
			t.Fatal(err)
		}
		if err := p.CheckSeatFit("review", "write", 1, []string{"a.go"}, nil); err == nil {
			t.Fatal("review acquired write access")
		}
	}
}
