package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeEdgeFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, body := range files {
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

func TestGoEdgesParityRefusesKeysWithoutAnEdgeInputsTest(t *testing.T) {
	t.Parallel()
	root := writeEdgeFixture(t, map[string]string{
		"tools/gate/go-test-edges.json": `{
  "github.com/mschulkind-oss/tillr-x/good": {"reads": ["a"]},
  "github.com/mschulkind-oss/tillr-x/bare": {"reads": ["a"]},
  "github.com/mschulkind-oss/tillr-x/notest": {"reads": ["a"]},
  "github.com/mschulkind-oss/tillr-x/missing": {"reads": ["a"]},
  "example.com/other": {"reads": ["a"]}
}`,
		"tools/tillr-x/go.mod":           "module github.com/mschulkind-oss/tillr-x\n",
		"tools/tillr-x/good/e_test.go":   "package good\nvar _ = \"TILLR_GATE_EDGE_INPUTS\"\n",
		"tools/tillr-x/bare/b_test.go":   "package bare\n",
		"tools/tillr-x/notest/notest.go": "package notest\n",
	})
	got, err := edgeParityFindings(root)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(got, "\n")
	for _, want := range []string{
		"tillr-x/bare: no *_test.go file in tools/tillr-x/bare reads TILLR_GATE_EDGE_INPUTS",
		"tillr-x/notest: tools/tillr-x/notest holds no *_test.go file",
		"tillr-x/missing: key does not resolve to a tools/ Go test package",
		"example.com/other: key does not resolve to a tools/ Go package",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("findings missing %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "tillr-x/good") {
		t.Errorf("good package flagged:\n%s", joined)
	}
}

func TestGoEdgesParityRefusesUndeclaredChildGoBuild(t *testing.T) {
	t.Parallel()
	const crossBuild = "package a\nvar _ = \"TILLR_GATE_EDGE_INPUTS\"\nfunc f() {\n\tcmd := exec.Command(\"go\", \"build\", \"-o\", \"x\", \".\")\n\tcmd.Dir = filepath.Join(\"..\", \"..\", \"tillr-y\")\n}\n"
	const selfBuild = "package b\nvar _ = \"TILLR_GATE_EDGE_INPUTS\"\nfunc f() {\n\tcmd := exec.Command(\"go\", \"build\", \"-o\", \"x\", \".\")\n\tgit := exec.Command(\"git\", \"-C\", d)\n\tgit.Dir = other\n\t_ = cmd\n}\n"
	const dashC = "package e\nvar _ = \"TILLR_GATE_EDGE_INPUTS\"\nfunc f() {\n\tcmd := exec.Command(\"go\", \"-C\", \"../tillr-z\", \"test\", \"./pkg\")\n\t_ = cmd\n}\n"
	root := writeEdgeFixture(t, map[string]string{
		"tools/gate/go-test-edges.json": `{
  "github.com/mschulkind-oss/tillr-x/a": {"reads": ["r"]},
  "github.com/mschulkind-oss/tillr-x/b": {"reads": ["r"]},
  "github.com/mschulkind-oss/tillr-x/c": {"builds": ["github.com/mschulkind-oss/tillr-y"]},
  "github.com/mschulkind-oss/tillr-x/d": {"builds": ["github.com/mschulkind-oss/tillr-z"]},
  "github.com/mschulkind-oss/tillr-x/e": {"builds": ["github.com/mschulkind-oss/tillr-z/pkg"]}
}`,
		"tools/tillr-x/go.mod":      "module github.com/mschulkind-oss/tillr-x\n",
		"tools/tillr-y/go.mod":      "module github.com/mschulkind-oss/tillr-y\n",
		"tools/tillr-z/go.mod":      "module github.com/mschulkind-oss/tillr-z\n",
		"tools/tillr-x/a/a_test.go": crossBuild,
		"tools/tillr-x/b/b_test.go": selfBuild,
		"tools/tillr-x/c/c_test.go": strings.Replace(crossBuild, "package a", "package c", 1),
		// d declares one target but builds another: declaring any build is not enough.
		"tools/tillr-x/d/d_test.go": strings.Replace(crossBuild, "package a", "package d", 1),
		"tools/tillr-x/e/e_test.go": dashC,
	})
	got, err := edgeParityFindings(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 ||
		!strings.Contains(got[0], "tillr-x/a: a_test.go runs go build or go test on github.com/mschulkind-oss/tillr-y without declaring") ||
		!strings.Contains(got[1], "tillr-x/d: d_test.go runs go build or go test on github.com/mschulkind-oss/tillr-y without declaring") {
		t.Fatalf("findings = %q, want the undeclared target in a and the mismatched target in d", got)
	}
}

func TestGoEdgesRefusesABuildTargetThatIsNotAPackage(t *testing.T) {
	t.Parallel()
	root := writeEdgeFixture(t, map[string]string{
		"tools/gate/go-test-edges.json": `{
  "github.com/mschulkind-oss/tillr-x/a": {"builds": ["github.com/mschulkind-oss/tillr-y", "github.com/mschulkind-oss/tillr-y/cmd/tool", "github.com/mschulkind-oss/tillr-y/onlytests", "example.com/other"]}
}`,
		"tools/tillr-y/go.mod":              "module github.com/mschulkind-oss/tillr-y\n",
		"tools/tillr-y/cmd/tool/main.go":    "package main\n",
		"tools/tillr-y/onlytests/x_test.go": "package onlytests\n",
	})
	got, err := buildTargetFindings(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"github.com/mschulkind-oss/tillr-x/a: builds target example.com/other is not a Go package under tools/",
		"github.com/mschulkind-oss/tillr-x/a: builds target github.com/mschulkind-oss/tillr-y is not a Go package under tools/",
		"github.com/mschulkind-oss/tillr-x/a: builds target github.com/mschulkind-oss/tillr-y/onlytests is not a Go package under tools/",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("findings = %q, want %q", got, want)
	}
}

func TestGoEdgesParityHoldsForTheRepository(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	got, err := edgeParityFindings(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("edge parity findings: %q", got)
	}
	if got, err := buildTargetFindings(root); err != nil || len(got) != 0 {
		t.Fatalf("build target findings: %q (%v)", got, err)
	}
}

func TestGoEdgesParityIgnoresSyntheticTestModules(t *testing.T) {
	t.Parallel()
	const syntheticBuild = "package a\nvar _ = \"TILLR_GATE_EDGE_INPUTS\"\nfunc f() {\n\tcmd := exec.Command(\"go\", \"test\", \"-C\", filepath.Join(repo, \"tools\", \"tillr-moda\", \"pkgbad\"), \".\")\n\t_ = cmd\n}\n"
	root := writeEdgeFixture(t, map[string]string{
		"tools/gate/go-test-edges.json": `{
  "github.com/mschulkind-oss/tillr-x/a": {"reads": ["r"]}
}`,
		"tools/tillr-x/go.mod":      "module github.com/mschulkind-oss/tillr-x\n",
		"tools/tillr-x/a/a_test.go": syntheticBuild,
	})
	got, err := edgeParityFindings(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("findings = %q, want synthetic module ignored", got)
	}
}

func TestGoEdgesRootIsFoundFromInsideTheGateModule(t *testing.T) {
	t.Parallel()
	root := writeEdgeFixture(t, map[string]string{
		"tools/gate/go-test-edges.json": "{}\n",
		"tools/gate/go.mod":             "module example\n",
	})
	// `go run . go-edges` runs in tools/gate; the manifest lives at the repository root.
	if got := edgeRepoRoot(filepath.Join(root, "tools", "gate")); got != root {
		t.Fatalf("edgeRepoRoot from tools/gate = %q, want %q", got, root)
	}
	if got := edgeRepoRoot(root); got != root {
		t.Fatalf("edgeRepoRoot from the root = %q, want %q", got, root)
	}
}

func TestGoEdgesRootFallsBackToTheStartWithoutAManifest(t *testing.T) {
	t.Parallel()
	start := t.TempDir()
	if got := edgeRepoRoot(start); got != start {
		t.Fatalf("edgeRepoRoot without a manifest = %q, want the start %q", got, start)
	}
}
