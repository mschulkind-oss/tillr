package shards

import (
	"slices"
	"testing"
)

func TestSelfBuildPathsGrantTheOwnDependencyClosureOnly(t *testing.T) {
	pkgInfo := map[string]PkgInfo{
		"example.com/app":       {ImportPath: "example.com/app", Module: "tools/app", DirRel: "tools/app", Deps: map[string]struct{}{"example.com/lib/event": {}, "fmt": {}}},
		"example.com/lib/event": {ImportPath: "example.com/lib/event", Module: "tools/lib", DirRel: "tools/lib/event"},
		"example.com/lib/other": {ImportPath: "example.com/lib/other", Module: "tools/lib", DirRel: "tools/lib/other"},
	}
	dirs, mods := SelfBuildPaths("example.com/app", pkgInfo)
	if !slices.Equal(dirs, []string{"tools/lib/event"}) || !slices.Equal(mods, []string{"tools/lib"}) {
		t.Fatalf("SelfBuildPaths = %v, %v; want [tools/lib/event], [tools/lib]", dirs, mods)
	}
	if dirs, mods := SelfBuildPaths("example.com/missing", pkgInfo); dirs != nil || mods != nil {
		t.Fatalf("unknown package granted %v, %v", dirs, mods)
	}
}
