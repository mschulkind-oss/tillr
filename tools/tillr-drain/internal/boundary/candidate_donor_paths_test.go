package boundary

import (
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestCandidateDonorPathsListsSortedChangedPathsAndSkipsMirror(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(cmd.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run("init", "-q")
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := mkdirAll(filepath.Dir(p)); err != nil {
			t.Fatal(err)
		}
		if err := writeFile(p, body); err != nil {
			t.Fatal(err)
		}
	}
	write("keep.txt", "one\n")
	run("add", "-A")
	run("commit", "-q", "-m", "base")
	base := trimNL(run("rev-parse", "HEAD"))

	write("b.txt", "x\n")
	write("a.txt", "y\n")
	write("yolo-packs/tillr/files/local/share/tillr/mirror.txt", "m\n")
	run("add", "-A")
	run("commit", "-q", "-m", "head")
	head := trimNL(run("rev-parse", "HEAD"))

	got, err := CandidateDonorPaths(context.Background(), dir, base, head, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"a.txt", "b.txt"}
	if !slices.Equal(got, want) {
		t.Fatalf("donor paths = %v, want %v", got, want)
	}
}
