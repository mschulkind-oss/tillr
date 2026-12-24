package waveshaper

import (
	"fmt"
	"maps"
	"strings"
	"testing"
)

func TestWaveShaperReport(t *testing.T) {
	sha := strings.Repeat("a", 40)
	snap := Snapshot{
		ID:      "ws-20261224T190000Z",
		Items:   []SnapshotItem{{ID: "item-a"}, {ID: "item-b"}, {ID: "item-c"}},
		Running: []SnapshotItem{{ID: "item-r"}},
		Commits: []SnapshotCommit{{SHA: sha}},
	}
	wrap := func(hints string) string {
		return `{"snapshot_id":"ws-20261224T190000Z","hints":[` + hints + `]}`
	}
	path := func(p string) string {
		return `{"item_id":"item-a","kind":"path_hints","paths":["` + p + `"],"reason":"r"}`
	}
	pathsN := func(n int) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = fmt.Sprintf(`"f%d.go"`, i)
		}
		return `{"item_id":"item-a","kind":"path_hints","paths":[` + strings.Join(parts, ",") + `],"reason":"r"}`
	}
	after := func(from, to string) string {
		return `{"item_id":"` + from + `","kind":"sequence_or_bundle","relation":"after","items":["` + to + `"],"reason":"r"}`
	}
	long := strings.Repeat("x", 201)
	exact := strings.Repeat("x", 200)
	for _, tc := range []struct {
		name, raw string
		accepted  int
		// reasons is the exact count of each drop reason. A shape error has none.
		reasons map[string]int
		wantErr bool
	}{
		{"an empty list succeeds", wrap(``), 0, nil, false},
		{"a file that does not exist yet is allowed", wrap(path("tools/new.go")), 1, nil, false},
		{"a directory path drops the hint", wrap(path("tools/tillr-view/")), 0, map[string]int{DropPath: 1}, false},
		{"21 paths drop the hint", wrap(pathsN(21)), 0, map[string]int{DropPath: 1}, false},
		{"20 paths are allowed", wrap(pathsN(20)), 1, nil, false},
		{"an unknown field rejects the report", wrap(`{"item_id":"item-a","kind":"risk_tier","tier":"fast","reason":"r","note":"x"}`), 0, nil, true},
		{"an unknown kind rejects the report", wrap(`{"item_id":"item-a","kind":"priority","reason":"r"}`), 0, nil, true},
		{"a field of another kind rejects the report", wrap(`{"item_id":"item-a","kind":"risk_tier","tier":"fast","paths":["a.go"],"reason":"r"}`), 0, nil, true},
		{"a missing reason field rejects the report", wrap(`{"item_id":"item-a","kind":"risk_tier","tier":"fast"}`), 0, nil, true},
		{"a missing hints field rejects the report", `{"snapshot_id":"ws-20261224T190000Z"}`, 0, nil, true},
		{"a second document rejects the report", wrap(``) + `{}`, 0, nil, true},
		{"another snapshot rejects the report", `{"snapshot_id":"ws-other","hints":[]}`, 0, nil, true},
		{"two hints of one kind for one item reject the report", wrap(path("a.go") + "," + path("b.go")), 0, nil, true},
		{"a key with changed case rejects the report", wrap(`{"Item_id":"item-a","kind":"risk_tier","tier":"fast","reason":"r"}`), 0, nil, true},
		{"a duplicate key rejects the report", wrap(`{"item_id":"item-a","item_id":"item-a","kind":"risk_tier","tier":"fast","reason":"r"}`), 0, nil, true},
		{"more than 64 KiB rejects the report", wrap(``) + strings.Repeat(" ", 64<<10), 0, nil, true},
		{"an empty reason drops one hint", wrap(`{"item_id":"item-b","kind":"risk_tier","tier":"fast","reason":""},` + path("a.go")), 1, map[string]int{DropReason: 1}, false},
		{"a 200-character reason is allowed", wrap(`{"item_id":"item-a","kind":"risk_tier","tier":"fast","reason":"` + exact + `"}`), 1, nil, false},
		{"a 201-character reason drops the hint", wrap(`{"item_id":"item-a","kind":"risk_tier","tier":"fast","reason":"` + long + `"}`), 0, map[string]int{DropReason: 1}, false},
		{"a running item cannot receive a hint", wrap(`{"item_id":"item-r","kind":"risk_tier","tier":"fast","reason":"r"}`), 0, map[string]int{DropItem: 1}, false},
		{"an item outside the snapshot drops the hint", wrap(`{"item_id":"item-z","kind":"risk_tier","tier":"fast","reason":"r"}`), 0, map[string]int{DropItem: 1}, false},
		{"an absolute path drops the hint", wrap(path("/etc/passwd")), 0, map[string]int{DropPath: 1}, false},
		{"a path outside the repository drops the hint", wrap(path("../x.go")), 0, map[string]int{DropPath: 1}, false},
		{"a glob drops the hint", wrap(path("tools/*.go")), 0, map[string]int{DropPath: 1}, false},
		{"a commit outside the window drops the hint", wrap(`{"item_id":"item-a","kind":"already_satisfied","commits":["` + strings.Repeat("b", 40) + `"],"reason":"r"}`), 0, map[string]int{DropCommit: 1}, false},
		{"a valid commit is accepted", wrap(`{"item_id":"item-a","kind":"already_satisfied","commits":["` + sha + `"],"reason":"r"}`), 1, nil, false},
		{"four commits drop the hint", wrap(`{"item_id":"item-a","kind":"already_satisfied","commits":["` + sha + `","` + sha + `","` + sha + `","` + sha + `"],"reason":"r"}`), 0, map[string]int{DropCommit: 1}, false},
		{"no commit drops the hint", wrap(`{"item_id":"item-a","kind":"already_satisfied","commits":[],"reason":"r"}`), 0, map[string]int{DropCommit: 1}, false},
		{"a running item may be named by after", wrap(after("item-a", "item-r")), 1, nil, false},
		{"an after hint may not name itself", wrap(after("item-a", "item-a")), 0, map[string]int{DropSequence: 1}, false},
		{"an after hint naming an unknown item drops the hint", wrap(after("item-a", "item-z")), 0, map[string]int{DropSequence: 1}, false},
		{"an after hint with no item drops the hint", wrap(`{"item_id":"item-a","kind":"sequence_or_bundle","relation":"after","items":[],"reason":"r"}`), 0, map[string]int{DropSequence: 1}, false},
		{"an after hint with two items drops the hint", wrap(`{"item_id":"item-a","kind":"sequence_or_bundle","relation":"after","items":["item-b","item-c"],"reason":"r"}`), 0, map[string]int{DropSequence: 1}, false},
		{"every hint in an after cycle is dropped", wrap(after("item-a", "item-b") + "," + after("item-b", "item-a") + "," + after("item-c", "item-a")), 1, map[string]int{DropCycle: 2}, false},
		{"a bundle with two items is accepted", wrap(`{"item_id":"item-a","kind":"sequence_or_bundle","relation":"bundle","items":["item-b","item-c"],"reason":"r"}`), 1, nil, false},
		{"a bundle with no items drops the hint", wrap(`{"item_id":"item-a","kind":"sequence_or_bundle","relation":"bundle","items":[],"reason":"r"}`), 0, map[string]int{DropSequence: 1}, false},
		{"a bundle with five items drops the hint", wrap(`{"item_id":"item-a","kind":"sequence_or_bundle","relation":"bundle","items":["item-b","item-c","item-r","item-x","item-y"],"reason":"r"}`), 0, map[string]int{DropSequence: 1}, false},
		{"a bundle naming itself drops the hint", wrap(`{"item_id":"item-a","kind":"sequence_or_bundle","relation":"bundle","items":["item-a","item-b"],"reason":"r"}`), 0, map[string]int{DropSequence: 1}, false},
		{"a bundle naming an unknown item drops the hint", wrap(`{"item_id":"item-a","kind":"sequence_or_bundle","relation":"bundle","items":["item-b","item-z"],"reason":"r"}`), 0, map[string]int{DropSequence: 1}, false},
		{"an unknown relation drops the hint", wrap(`{"item_id":"item-a","kind":"sequence_or_bundle","relation":"sometime","items":["item-b"],"reason":"r"}`), 0, map[string]int{DropSequence: 1}, false},
		{"an unknown tier drops the hint", wrap(`{"item_id":"item-a","kind":"risk_tier","tier":"urgent","reason":"r"}`), 0, map[string]int{DropTier: 1}, false},
		{"a risk tier is accepted", wrap(`{"item_id":"item-a","kind":"risk_tier","tier":"design","reason":"r"}`), 1, nil, false},
		{"each bad hint is counted under its own reason", wrap(path("/etc/passwd") + `,{"item_id":"item-b","kind":"risk_tier","tier":"urgent","reason":"r"},{"item_id":"item-b","kind":"path_hints","paths":["a.go"],"reason":"r"}`), 1, map[string]int{DropPath: 1, DropTier: 1}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseReport([]byte(tc.raw), snap)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, want error %v", err, tc.wantErr)
			}
			if tc.wantErr {
				if len(got.Hints) != 0 || len(got.Dropped) != 0 {
					t.Fatalf("a shape error must return an empty report, got %d hints and drops %v", len(got.Hints), got.Dropped)
				}
				return
			}
			if len(got.Hints) != tc.accepted {
				t.Fatalf("accepted %d hints, want %d", len(got.Hints), tc.accepted)
			}
			want := tc.reasons
			if want == nil {
				want = map[string]int{}
			}
			if !maps.Equal(got.Dropped, want) {
				t.Fatalf("dropped %v, want %v", got.Dropped, want)
			}
		})
	}
}
