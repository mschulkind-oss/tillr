package land_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mschulkind-oss/tillr-land/land"
)

func TestTrunkChangedPathsCanonicalized(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-b", "main")
	if err := os.MkdirAll(filepath.Join(dir, "pkg", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"z.go", "pkg/sub/b.go", "a.go"} {
		if err := os.WriteFile(filepath.Join(dir, rel), []byte("initial\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-m", "base")
	base := git(t, dir, "rev-parse", "HEAD")

	for _, rel := range []string{"z.go", "pkg/sub/b.go", "a.go"} {
		if err := os.WriteFile(filepath.Join(dir, rel), []byte("changed\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-m", "change three files")
	head := git(t, dir, "rev-parse", "HEAD")

	trunk, err := land.OpenTrunk(dir)
	if err != nil {
		t.Fatalf("OpenTrunk: %v", err)
	}
	got, err := trunk.ChangedPaths(base, head)
	if err != nil {
		t.Fatalf("ChangedPaths: %v", err)
	}
	want := []string{"a.go", "pkg/sub/b.go", "z.go"}
	if !slices.Equal(got, want) {
		t.Fatalf("ChangedPaths = %v, want %v", got, want)
	}

	// Verify optional additive changed_paths JSON round-trip on Landing.
	raw, err := json.Marshal(land.Landing{
		Result:       land.ResultLanded,
		ChangedPaths: got,
	})
	if err != nil {
		t.Fatal(err)
	}
	var decoded land.Landing
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(decoded.ChangedPaths, want) {
		t.Fatalf("decoded ChangedPaths = %v, want %v", decoded.ChangedPaths, want)
	}
}
