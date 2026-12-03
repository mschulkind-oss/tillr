package stager

import (
	"sort"
	"testing"
)

// The fence is derived, and the derivation is a rule with cases: a path the rule does not
// cover is a lane refused by `fenceViolation` after the work is done, which on 2026-11-14 cost
// `item-obs-archive` a whole item.
//
// Each case asserts the whole derived SET rather than looking for a member. A member check
// passes when the rule also derives something it should not, so the set is what makes a
// reverted rule fail: drop any one derivation from `FencePaths` and one of these cases stops
// matching.
//
// The last case is the negative control the set comparison needs a partner for: a fence naming
// no derived path derives NOTHING, so `FencePaths` is a rule about the paths it was given and
// not a blanket widening of every fence.
func TestFencePathsDeriveTheGateCompanions(t *testing.T) {
	t.Parallel()
	skill := "yolo-packs/tillr/skills/tillr-operating/SKILL.md"
	docsTest := "tools/tillr/tillrdocs/"
	docsTestMirror := "yolo-packs/tillr/files/local/share/tillr/tillr/tillrdocs/"
	mirror := "yolo-packs/tillr/files/local/share/tillr/"
	stamp := "tools/tillr/buildstamp/support-revision"
	stampMirror := mirror + "tillr/buildstamp/support-revision"

	cases := []struct {
		name    string
		allowed []string
		want    []string
		why     string
	}{
		{
			name:    "a module's own directory",
			allowed: []string{"tools/tillr-drain"},
			want: []string{
				"tools/tillr-drain",
				mirror + "tillr-drain/",
				skill,
				docsTest,
				docsTestMirror,
				stamp,
				stampMirror,
			},
			why: "the module's directory already covers its README, so no README entry is derived",
		},
		{
			name:    "a sub-path inside a module",
			allowed: []string{"tools/tillr-view/web/"},
			want: []string{
				"tools/tillr-view/web/",
				mirror + "tillr-view/",
				"tools/tillr-view/README.md",
				skill,
				docsTest,
				docsTestMirror,
				stamp,
				stampMirror,
			},
			why: "a sub-path does not cover the module's README, which the documentation suite holds",
		},
		{
			name:    "the run adapters",
			allowed: []string{"tools/tillr-run/backends/"},
			want: []string{
				"tools/tillr-run/backends/",
				mirror + "tillr-run/",
				"tools/tillr-run/README.md",
				skill,
				docsTest,
				docsTestMirror,
				stamp,
				stampMirror,
				"tests/tillr-muse-backend.test.py",
			},
			why: "the adapters' suite is derived from the directory that holds them",
		},
		{
			name:    "the loop program inside a module's directory",
			allowed: []string{"tools/tillr-loop/main.go"},
			want: []string{
				"tools/tillr-loop/main.go",
				mirror + "tillr-loop/",
				"tools/tillr-loop/README.md",
				skill,
				docsTest,
				docsTestMirror,
				stamp,
				stampMirror,
				"tools/tillr-loop/",
			},
			why: "a fence naming only the program barred the lane from the test and README judged with it",
		},
		{
			name:    "the tracked workflows",
			allowed: []string{"config/tillr/workflows/planned-build@v1.json"},
			want: []string{
				"config/tillr/workflows/planned-build@v1.json",
				mirror + "workflows/",
				stamp,
				stampMirror,
			},
			why: "pack-sync mirrors the workflows and restamps the support revision",
		},
		{
			name:    "the support revision stamp itself",
			allowed: []string{stamp},
			want:    []string{stamp, stampMirror},
			why:     "the stamp's pack copy is derived without widening into tools/tillr/",
		},
		{
			name:    "a pack program",
			allowed: []string{"yolo-packs/tillr/programs/tillr-example"},
			want:    []string{"yolo-packs/tillr/programs/tillr-example", stamp, stampMirror},
			why:     "pack-sync restamps the support revision when a pack program changes",
		},
		{
			name:    "a path that names none of them",
			allowed: []string{"docs/reference/tillr-muse-backend.md"},
			want:    []string{"docs/reference/tillr-muse-backend.md"},
			why:     "the derivation is a rule about the paths given, not a widening of every fence",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := sortedCopy(FencePaths(c.allowed))
			want := sortedCopy(c.want)
			if len(got) != len(want) {
				t.Fatalf("FencePaths(%v) = %v, want %v: %s", c.allowed, got, want, c.why)
			}
			for i := range want {
				if got[i] != want[i] {
					t.Fatalf("FencePaths(%v) = %v, want %v: %s", c.allowed, got, want, c.why)
				}
			}
			// Staging derives the fence from ScopePaths and then passes that scope to fenceText,
			// so re-expanding a derived module fence must not widen it into tools/tillr/.
			if c.name != "the loop program inside a module's directory" {
				again := sortedCopy(FencePaths(got))
				if len(again) != len(got) {
					t.Fatalf("FencePaths(FencePaths(%v)) = %v, want idempotent %v", c.allowed, again, got)
				}
				for i := range got {
					if again[i] != got[i] {
						t.Fatalf("FencePaths(FencePaths(%v)) = %v, want idempotent %v", c.allowed, again, got)
					}
				}
			}
		})
	}
}

// The fence's derived entries are additions: the item's own paths are the fence's head, in
// the order the item stated them, and a reader of `fence.txt` sees what the item asked for
// before it sees what the derivation added.
func TestFencePathsKeepTheItemsOwnPathsFirst(t *testing.T) {
	t.Parallel()
	allowed := []string{"tools/tillr-drain/", "docs/reference/tillr-muse-backend.md"}
	got := FencePaths(allowed)
	if len(got) < len(allowed) {
		t.Fatalf("fencePaths dropped an item path: %v", got)
	}
	for i, want := range allowed {
		if got[i] != want {
			t.Fatalf("FencePaths(%v)[%d] = %q, want the item's own path %q", allowed, i, got[i], want)
		}
	}
}

func sortedCopy(paths []string) []string {
	out := append([]string(nil), paths...)
	sort.Strings(out)
	return out
}
