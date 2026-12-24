package pathclaims

import (
	"slices"
	"testing"
)

func TestDerivedPathsRemove(t *testing.T) {
	t.Parallel()
	const mirror = "yolo-packs/tillr/files/local/share/tillr/tillr/a.go"
	paths := []string{"tools/tillr/a.go", mirror, "tools/tillr-land/schema/zz_generated_x.go", "tools/tillr-land/schema/land.sm"}
	patterns := []string{"yolo-packs/tillr/**", "tools/tillr-land/schema/zz_generated_*.go"}
	for _, tc := range []struct {
		name            string
		planner, lander string
		patterns        []string
		want            []string
	}{
		{"matching revision keeps sources", "r1", "r1", patterns, []string{"tools/tillr/a.go", "tools/tillr-land/schema/land.sm"}},
		{"middle double star", "r1", "r1", []string{"tools/**/*.go"}, []string{mirror, "tools/tillr-land/schema/land.sm"}},
		{"different revisions remove nothing", "r1", "r2", patterns, paths},
		{"unknown revisions remove nothing", "", "", patterns, paths},
		{"one malformed pattern removes nothing", "r1", "r1", []string{"yolo-packs/tillr/**", "tools/["}, paths},
		{"an escaping pattern removes nothing", "r1", "r1", []string{"../x", "yolo-packs/tillr/**"}, paths},
		{"the repository root removes nothing", "r1", "r1", []string{"**"}, paths},
		{"no patterns", "r1", "r1", nil, paths},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := NewDerivedPaths(tc.planner, tc.lander, tc.patterns).Remove(paths); !slices.Equal(got, tc.want) {
				t.Fatalf("Remove = %v, want %v", got, tc.want)
			}
		})
	}
}
