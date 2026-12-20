package goaffected

import (
	"path/filepath"
	"strings"
	"testing"
)

// Every invocation shape that can run one of the doctor charter tests must grant
// read access to the charter tree the test opens (config/tillr/charters/), or the
// test fails with permission denied under the Landlock sandbox.
func TestLandlockPolicyGrantsCharterReadForEveryShapeThatRunsTheReaders(t *testing.T) {
	repo := t.TempDir()
	const pkg = "example.com/cli"
	graph := &Graph{PkgInfo: map[string]PkgInfo{
		pkg: {ImportPath: pkg, Module: "tools/cli", DirRel: "tools/cli"},
	}}
	edges := map[string]EdgeSpec{
		pkg: {
			Reads: []string{"config/tillr/charters/", "tools/watch/rules/"},
			ReadTests: map[string][]string{
				"config/tillr/charters/": {"TestDoctorCharterStoreMismatchWarning", "TestDoctorCharterValidation", "TestDoctorGitLeanCharterEndToEnd"},
				"tools/watch/rules/":     {"TestDoctorAcceptsProducerWatchRules"},
			},
		},
	}
	charters := filepath.Join(repo, "config", "tillr", "charters")
	shapes := map[string]SelectedPackage{
		"whole package":      {ImportPath: pkg, Module: "tools/cli", DirRel: "tools/cli"},
		"scoped top-level":   {ImportPath: pkg, Module: "tools/cli", DirRel: "tools/cli", SelectedTests: []string{"TestDoctorCharterValidation"}},
		"scoped subtest":     {ImportPath: pkg, Module: "tools/cli", DirRel: "tools/cli", SelectedTests: []string{"TestDoctorGitLeanCharterEndToEnd/valid_workflows"}},
		"shard bucket":       {ImportPath: pkg, Module: "tools/cli", DirRel: "tools/cli", SelectedTests: []string{"TestDoctorCharterStoreMismatchWarning"}},
		"priority-front run": {ImportPath: pkg, Module: "tools/cli", DirRel: "tools/cli", SelectedTests: []string{"TestDoctorGitLeanCharterEndToEnd"}},
	}
	for name, item := range shapes {
		pol := buildInvocationLandlockPolicy(repo, "tools/cli", []SelectedPackage{item}, edges, graph,
			filepath.Join(repo, "scratch"), "", "", "", "", "", "", "", "")
		granted := false
		for _, p := range pol.ReadOnly {
			if p == charters || strings.HasPrefix(p, charters+string(filepath.Separator)) {
				granted = true
			}
		}
		if !granted {
			t.Errorf("%s: charter tree %s is not readable under the sandbox; ReadOnly=%v", name, charters, pol.ReadOnly)
		}
	}
}
