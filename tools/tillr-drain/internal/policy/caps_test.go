package policy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const capsFixture = `{"default_backend":"first","seats":{"build":"first","design":"first"},"backends":{"first":{"adapter":"true","model":"a","effort":"medium"}}`

func decodeCapsPolicy(t *testing.T, extra string) (Policy, error) {
	t.Helper()
	var p Policy
	if err := json.Unmarshal([]byte(capsFixture+extra+`}`), &p); err != nil {
		t.Fatal(err)
	}
	return p, p.Check()
}

func TestPolicyWithoutCapsLoadsUnchanged(t *testing.T) {
	t.Parallel()
	p, err := decodeCapsPolicy(t, "")
	if err != nil {
		t.Fatalf("policy without caps refused: %v", err)
	}
	if p.BackendCaps != nil || p.SeatCaps != nil || p.WorkCaps != nil {
		t.Fatalf("caps = %v %v %v, want all nil", p.BackendCaps, p.SeatCaps, p.WorkCaps)
	}
}

func TestPolicyDeclaredCapsLoad(t *testing.T) {
	t.Parallel()
	p, err := decodeCapsPolicy(t, `,"backend_caps":{"first":0},"seat_caps":{"build":2,"design":3},"work_caps":{"fixer":1,"scouted-design@v1":2,"mechanic":0}`)
	if err != nil {
		t.Fatalf("declared caps refused: %v", err)
	}
	if p.BackendCaps["first"] != 0 || p.SeatCaps["build"] != 2 || p.WorkCaps["scouted-design@v1"] != 2 {
		t.Fatalf("caps not decoded: %v %v %v", p.BackendCaps, p.SeatCaps, p.WorkCaps)
	}
}

func TestPolicyRefusesNegativeAndUndeclaredCaps(t *testing.T) {
	t.Parallel()
	cases := map[string]struct{ extra, want string }{
		"negative backend":   {`,"backend_caps":{"first":-1}`, `backend_caps cap for "first"`},
		"undeclared backend": {`,"backend_caps":{"ghost":1}`, `backend_caps names backend "ghost"`},
		"undeclared seat":    {`,"seat_caps":{"ghost":1}`, `seat_caps names seat "ghost"`},
		"undeclared work":    {`,"work_caps":{"nope":1}`, `work_caps names "nope"`},
		"bare workflow name": {`,"work_caps":{"scouted-design":1}`, `work_caps names "scouted-design"`},
		"negative work":      {`,"work_caps":{"fixer":-2}`, `work_caps cap for "fixer"`},
	}
	for name, tc := range cases {
		_, err := decodeCapsPolicy(t, tc.extra)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want containing %q", name, err, tc.want)
		}
	}
}

func TestCheckCapNameSeatsFromSeatPurposes(t *testing.T) {
	t.Parallel()
	p := Policy{Seats: map[string]string{"build": "first"}, SeatPurposes: map[string]string{"review": "read only"}}
	for _, seat := range []string{"build", "review"} {
		if err := CheckCapName(p, SeatCapsKey, seat, ""); err != nil {
			t.Errorf("seat %q refused: %v", seat, err)
		}
	}
	if err := CheckCapName(p, SeatCapsKey, "ghost", ""); err == nil {
		t.Error("undeclared seat accepted")
	}
}

func TestCheckCapNameWorkflowNeedsCheckout(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	p := Policy{}
	if err := CheckCapName(p, WorkCapsKey, "scouted-design@v1", root); err == nil {
		t.Fatal("workflow absent from the checkout accepted")
	}
	dir := filepath.Join(root, "config", "tillr", "workflows")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scouted-design@v1.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckCapName(p, WorkCapsKey, "scouted-design@v1", root); err != nil {
		t.Fatalf("workflow the checkout defines refused: %v", err)
	}
	// With no root known, only the form of the name is checked.
	if err := CheckCapName(p, WorkCapsKey, "never-defined@v3", ""); err != nil {
		t.Fatalf("form-only check refused a well-formed workflow name: %v", err)
	}
	if err := CheckCapName(p, WorkCapsKey, "fixer", root); err != nil {
		t.Fatalf("built-in fixer kind refused: %v", err)
	}
}
