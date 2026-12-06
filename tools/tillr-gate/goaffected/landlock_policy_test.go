package goaffected

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestLandlockPolicyGrantsThePackagesOwnBuildClosure(t *testing.T) {
	repo := t.TempDir()
	graph := &Graph{PkgInfo: map[string]PkgInfo{
		"example.com/app": {ImportPath: "example.com/app", Module: "tools/app", DirRel: "tools/app",
			Deps: map[string]bool{"example.com/lib/event": true, "fmt": true}},
		"example.com/lib/event": {ImportPath: "example.com/lib/event", Module: "tools/lib", DirRel: "tools/lib/event"},
		"example.com/lib/other": {ImportPath: "example.com/lib/other", Module: "tools/lib", DirRel: "tools/lib/other"},
	}}
	items := []SelectedPackage{{ImportPath: "example.com/app", Module: "tools/app", DirRel: "tools/app"}}
	pol := buildInvocationLandlockPolicy(repo, "tools/app", items, map[string]EdgeSpec{}, graph,
		filepath.Join(repo, "scratch"), "", "", "", "", "", "", "")
	if !slices.Contains(pol.ReadOnly, filepath.Join(repo, "tools/lib/event")) {
		t.Fatalf("a test rebuilding its own package cannot read its dependency tools/lib/event: %v", pol.ReadOnly)
	}
	if slices.Contains(pol.ReadOnly, filepath.Join(repo, "tools/lib/other")) {
		t.Fatalf("policy grants tools/lib/other, which the package does not depend on")
	}
}
