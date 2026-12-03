package fixerloop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestFlakyRepairBaseIDSlugsTheCheck(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"go-test-x":   "flaky-go-test-x",
		" a b/c ":     "flaky-a-b-c",
		"///":         "flaky-check",
		"keep.me_ok1": "flaky-keep.me_ok1",
	} {
		if got := FlakyRepairBaseID(in); got != want {
			t.Errorf("FlakyRepairBaseID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIsSubpathExcludesTheDirectoryItselfAndSiblings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		path, dir string
		want      bool
	}{
		{"/a/b/c", "/a/b", true},
		{"/a/b", "/a/b", false},
		{"/a/bc", "/a/b", false},
		{"/a", "/a/b", false},
	} {
		if got := IsSubpath(tc.path, tc.dir); got != tc.want {
			t.Errorf("IsSubpath(%q, %q) = %v, want %v", tc.path, tc.dir, got, tc.want)
		}
	}
}

func TestFirstLineAndFirstNonEmptyLine(t *testing.T) {
	t.Parallel()
	if got := FirstLine("  one \ntwo"); got != "one" {
		t.Errorf("FirstLine = %q", got)
	}
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, []byte("\n  \n second \nthird\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := FirstNonEmptyLine(p); got != "second" {
		t.Errorf("FirstNonEmptyLine = %q", got)
	}
	if got := FirstNonEmptyLine(filepath.Join(t.TempDir(), "missing")); got != "" {
		t.Errorf("missing file = %q", got)
	}
}

func TestRebaseConflictReportsAndUnwrap(t *testing.T) {
	t.Parallel()
	reports := ConflictReports("a/b.go\n\n c.go \n")
	want := []string{"CONFLICT (content): Merge conflict in a/b.go", "CONFLICT (content): Merge conflict in c.go"}
	if !reflect.DeepEqual(reports, want) {
		t.Fatalf("ConflictReports = %v, want %v", reports, want)
	}
	if got := ConflictReports(""); got == nil || len(got) != 0 {
		t.Fatalf("empty unmerged must be a non-nil empty slice, got %#v", got)
	}
	err := fmt.Errorf("wrapped: %w", &RebaseConflict{ItemID: "item-x", Tip: "0123456789abcdef", Cause: errors.New("boom")})
	c := AsRebaseConflict(err)
	if c == nil || c.ItemID != "item-x" || !strings.Contains(c.Error(), "item-x") || !strings.Contains(c.Error(), "boom") {
		t.Fatalf("AsRebaseConflict = %#v", c)
	}
	if AsRebaseConflict(errors.New("other")) != nil {
		t.Fatal("a plain error is not a rebase conflict")
	}
}

func TestExpandPathsReplacesOnlyDirectoriesHoldingGateCode(t *testing.T) {
	t.Parallel()
	calls := 0
	ls := func(context.Context, string) (string, error) {
		calls++
		return "tools/a.go\x00tools/gate/g.go\x00other/o.go\x00", nil
	}
	got, err := ExpandPaths(context.Background(), "red", []string{"tools", "docs/x.md", "../up", "other"}, []string{"tools/gate/g.go"}, ls)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"tools/a.go", "tools/gate/g.go", "docs/x.md", "../up", "other"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ExpandPaths = %v, want %v", got, want)
	}
	if calls != 1 {
		t.Fatalf("ls-tree ran %d times, want once", calls)
	}
	_, err = ExpandPaths(context.Background(), "red", []string{"."}, nil, func(context.Context, string) (string, error) { return "", errors.New("no git") })
	if err == nil || !strings.Contains(err.Error(), "no git") {
		t.Fatalf("ls-tree failure must surface, got %v", err)
	}
}

func TestDisabledListAtTreatsAnAbsentFileAsEmpty(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("init", "-q")
	run("commit", "-q", "--allow-empty", "-m", "empty")
	list, err := DisabledListAt(context.Background(), dir, "HEAD", "gate/disabled.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Disabled) != 0 {
		t.Fatalf("absent list must be empty, got %v", list.Disabled)
	}
}
