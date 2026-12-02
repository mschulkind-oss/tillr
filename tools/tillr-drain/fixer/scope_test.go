package fixer

import (
	"slices"
	"strings"
	"testing"
)

func TestGroupFailureScopes_MultiPackageNeverBundles(t *testing.T) {
	scopes := GroupFailureScopes([]FailureInput{
		{CheckID: "go-test:tools/tillr-drain:./drain:TestA", LogText: "helper_test.go:10: boom"},
		{CheckID: "go-test:tools/tillr-drain:./fixer:TestB", LogText: "helper_test.go:10: boom"},
		{CheckID: "tillr-docs", Detail: "broken link"},
	})
	if len(scopes) != 3 {
		t.Fatalf("got %d scopes, want 3: %+v", len(scopes), scopes)
	}
}

func TestGroupFailureScopes_SamePackageSharedVsDistinctSignatures(t *testing.T) {
	// Shared helper failure in same package -> grouped into one scope.
	// Distinct failure in same package -> separate scope.
	scopes := GroupFailureScopes([]FailureInput{
		{
			CheckID: "go-test:tools/tillr-drain:./drain:TestAlpha",
			LogText: "=== RUN   TestAlpha\n    helper_test.go:42: got 1, want 2 (0x1234abcd)\n--- FAIL: TestAlpha (0.01s)\n",
		},
		{
			CheckID: "go-test:tools/tillr-drain:./drain:TestBeta",
			LogText: "=== RUN   TestBeta\n    helper_test.go:42: got 1, want 2 (0xdeadbeef)\n--- FAIL: TestBeta (0.05s)\n",
		},
		{
			CheckID: "go-test:tools/tillr-drain:./drain:TestGamma",
			LogText: "=== RUN   TestGamma\n    gamma_test.go:99: unexpected nil\n--- FAIL: TestGamma (0.02s)\n",
		},
	})
	if len(scopes) != 2 {
		t.Fatalf("got %d scopes, want 2: %+v", len(scopes), scopes)
	}
	var grouped, single *FailureScope
	for i := range scopes {
		if len(scopes[i].Checks) == 2 {
			grouped = &scopes[i]
		} else {
			single = &scopes[i]
		}
	}
	if grouped == nil || !slices.Equal(grouped.Checks, []string{
		"go-test:tools/tillr-drain:./drain:TestAlpha",
		"go-test:tools/tillr-drain:./drain:TestBeta",
	}) {
		t.Fatalf("grouped scope = %+v, want TestAlpha + TestBeta", grouped)
	}
	if single == nil || !slices.Equal(single.Checks, []string{
		"go-test:tools/tillr-drain:./drain:TestGamma",
	}) {
		t.Fatalf("single scope = %+v, want TestGamma", single)
	}
}

func TestScopedTrunkFixerID(t *testing.T) {
	const sha = "ABCDEF1234567890"
	single := ScopedTrunkFixerID(sha, "check:unit", 1)
	if single != "fixer-main-abcdef123456" {
		t.Fatalf("single ID = %q, want fixer-main-abcdef123456", single)
	}
	m1 := ScopedTrunkFixerID(sha, "check:unit", 2)
	m2 := ScopedTrunkFixerID(sha, "check:docs", 2)
	if m1 == single || m2 == single || m1 == m2 {
		t.Fatalf("multi IDs not distinct: single=%q m1=%q m2=%q", single, m1, m2)
	}
	if !strings.HasPrefix(m1, "fixer-main-abcdef123456-") || len(m1) != len("fixer-main-abcdef123456-")+6 {
		t.Fatalf("multi ID format = %q, want fixer-main-<sha12>-<scope6>", m1)
	}
	// Deterministic across calls.
	if again := ScopedTrunkFixerID(sha, "check:unit", 2); again != m1 {
		t.Fatalf("ScopedTrunkFixerID not deterministic: %q != %q", again, m1)
	}
}

func TestExtractFailingLine(t *testing.T) {
	cases := []struct {
		name      string
		logText   string
		detail    string
		firstLine string
		wantOK    bool
	}{
		{name: "all empty", wantOK: false},
		{name: "passing log only", logText: "=== RUN   TestA\n--- PASS: TestA (0.00s)\nPASS\nok  \texample.com/m\t0.01s\n", wantOK: false},
		{name: "fail test line", logText: "--- FAIL: TestA (0.01s)\n", wantOK: true},
		{name: "compiler error", logText: "# pkg\nfoo.go:12:3: undefined: Bar\n", wantOK: true},
		{name: "detail fallback", detail: "check failed: broken", wantOK: true},
		{name: "firstLine fallback", firstLine: "a_test.go:1: broke", wantOK: true},
	}
	for _, tc := range cases {
		line, ok := ExtractFailingLine(tc.logText, tc.detail, tc.firstLine)
		if ok != tc.wantOK {
			t.Errorf("%s: got (%q, %v), want ok=%v", tc.name, line, ok, tc.wantOK)
		}
	}
}

func TestFixerTargetPackagesAndPathsOverlap(t *testing.T) {
	text := "the full gate is green at abc (red: go-test:tools/tillr-drain:./drain:TestA, tillr-docs)\nDisabled test: go-test:tools/tillr-view:.:TestB\n"
	pkgs := FixerTargetPackages(text)
	want := []string{"tools/tillr-drain/drain", "tools/tillr-view"}
	if !slices.Equal(pkgs, want) {
		t.Fatalf("FixerTargetPackages = %v, want %v", pkgs, want)
	}
	if !PathsOverlap([]string{"tools/tillr-drain/drain/"}, []string{"tools/tillr-drain/drain/trunk.go"}) {
		t.Fatal("expected directory and file inside it to overlap")
	}
	if PathsOverlap([]string{"tools/tillr-drain/drain/"}, []string{"tools/tillr-drain/fixer/"}) {
		t.Fatal("expected sibling packages not to overlap")
	}
}
