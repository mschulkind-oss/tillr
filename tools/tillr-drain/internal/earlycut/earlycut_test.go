package earlycut

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, rel, body string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func commit(t *testing.T, dir, msg string) string {
	t.Helper()
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", msg)
	return gitIn(t, dir, "rev-parse", "HEAD")
}

func newRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	return dir
}

var def = definition.Definition{DocumentPaths: []string{"docs/**/*.md"}}

const lines = "a\nb\nc\nd\ne\nf\ng\n"

func TestSelectPaths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := newRepo(t)
	write(t, repo, "docs/a.md", "a")
	write(t, repo, "docs/gone.md", "x")
	base := commit(t, repo, "base")
	write(t, repo, "docs/a.md", "a2")
	write(t, repo, "docs/new/b.md", "b")
	write(t, repo, "code.go", "package x")
	gitIn(t, repo, "rm", "-q", "docs/gone.md")
	head := commit(t, repo, "head")

	sel, err := SelectPaths(ctx, repo, def, base, head, []string{"docs/extra.md"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"docs/a.md", "docs/extra.md", "docs/gone.md", "docs/new/b.md"}
	if sel.Outcome != OutcomeSelected || !reflect.DeepEqual(sel.Paths, want) {
		t.Fatalf("got %+v want %v", sel, want)
	}

	sel, _ = SelectPaths(ctx, repo, def, base, head, []string{"docs/ok.md", "code.go"})
	if sel.Outcome != OutcomeRefusedByCheck || !reflect.DeepEqual(sel.Refused, []string{"code.go"}) {
		t.Fatalf("got %+v", sel)
	}

	sel, _ = SelectPaths(ctx, repo, def, head, head, nil)
	if sel.Outcome != OutcomeNoDocuments {
		t.Fatalf("got %+v", sel)
	}
}

func TestBuildCut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := newRepo(t)
	write(t, repo, "docs/mod.md", lines)
	write(t, repo, "docs/del.md", "del")
	write(t, repo, "docs/same.md", "same")
	write(t, repo, "docs/clash.md", lines)
	last := commit(t, repo, "base")

	gitIn(t, repo, "checkout", "-q", "-b", "item")
	write(t, repo, "docs/mod.md", "A\n"+lines[2:])
	write(t, repo, "docs/add.md", "new")
	write(t, repo, "docs/clash.md", "X\n"+lines[2:])
	write(t, repo, "docs/same.md", "same2")
	gitIn(t, repo, "rm", "-q", "docs/del.md")
	write(t, repo, "src.go", "package x")
	head := commit(t, repo, "item work")

	gitIn(t, repo, "checkout", "-q", "main")
	write(t, repo, "docs/mod.md", lines[:len(lines)-2]+"G\n") // disjoint edit
	write(t, repo, "docs/same.md", "same2")                   // identical edit
	write(t, repo, "docs/clash.md", "Y\n"+lines[2:])
	write(t, repo, "other.txt", "o")
	tip := commit(t, repo, "trunk moved")
	tipTree := gitIn(t, repo, "rev-parse", tip+"^{tree}")
	statusBefore := gitIn(t, repo, "status", "--porcelain")

	res, err := BuildCut(ctx, repo, def, last, head, tip, []string{"docs/mod.md", "docs/add.md", "docs/del.md", "docs/same.md"}, "cut")
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeCut {
		t.Fatalf("got %+v", res)
	}
	if got := gitIn(t, repo, "rev-parse", res.Commit+"^"); got != tip {
		t.Fatalf("parent %s want %s", got, tip)
	}
	if got := gitIn(t, repo, "show", res.Commit+":docs/mod.md"); got != "A\n"+lines[2:len(lines)-2]+"G" {
		t.Fatalf("merged mod = %q", got)
	}
	gitIn(t, repo, "cat-file", "-e", res.Commit+":docs/add.md")
	if exec.Command("git", "-C", repo, "cat-file", "-e", res.Commit+":docs/del.md").Run() == nil {
		t.Fatal("deleted document still present")
	}
	if gitIn(t, repo, "show", res.Commit+":other.txt") != "o" {
		t.Fatal("trunk file lost")
	}
	if gitIn(t, repo, "status", "--porcelain") != statusBefore || gitIn(t, repo, "rev-parse", "--abbrev-ref", "HEAD") != "main" {
		t.Fatal("checkout was modified")
	}

	conf, err := BuildCut(ctx, repo, def, last, head, tip, []string{"docs/clash.md", "docs/add.md"}, "cut")
	if err != nil || conf.Outcome != OutcomeConflict || !reflect.DeepEqual(conf.ConflictPaths, []string{"docs/clash.md"}) {
		t.Fatalf("got %+v err %v", conf, err)
	}

	empty, err := BuildCut(ctx, repo, def, last, head, tip, []string{"docs/same.md"}, "cut")
	if err != nil || empty.Outcome != OutcomeEmpty {
		t.Fatalf("got %+v err %v", empty, err)
	}
	if gitIn(t, repo, "rev-parse", tip+"^{tree}") != tipTree {
		t.Fatal("tip moved")
	}
}

func TestVerifyCutCandidateRefusesUnselectedAndNonDocument(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := newRepo(t)
	write(t, repo, "docs/a.md", "a")
	tip := commit(t, repo, "tip")
	write(t, repo, "docs/a.md", "b")
	write(t, repo, "code.go", "x")
	cand := commit(t, repo, "cand")
	if err := VerifyCutCandidate(ctx, repo, def, cand, tip, []string{"docs/a.md"}); err == nil {
		t.Fatal("expected refusal of code.go")
	}
	if err := VerifyCutCandidate(ctx, repo, def, cand, tip, []string{"docs/a.md", "code.go"}); err == nil {
		t.Fatal("expected refusal of non-document path")
	}
}

func TestTakeInMergeKeepsHeadsAndDropsLandedDocuments(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := newRepo(t)
	write(t, repo, "docs/d.md", lines)
	write(t, repo, "work.go", "v1")
	last := commit(t, repo, "base")
	gitIn(t, repo, "checkout", "-q", "-b", "item")
	write(t, repo, "docs/d.md", "A\n"+lines[2:])
	head1 := commit(t, repo, "design")
	write(t, repo, "work.go", "v2")
	head2 := commit(t, repo, "work")
	cut, err := BuildCut(ctx, repo, def, last, head2, last, []string{"docs/d.md"}, "cut")
	if err != nil || cut.Outcome != OutcomeCut {
		t.Fatalf("%+v %v", cut, err)
	}
	gitIn(t, repo, "branch", "trunk", cut.Commit)

	res, err := TakeInMerge(ctx, repo, "trunk", []string{head1, head2})
	if err != nil || res.Outcome != OutcomeMerged {
		t.Fatalf("%+v %v", res, err)
	}
	if got := gitIn(t, repo, "diff", "--name-only", "trunk..HEAD"); got != "work.go" {
		t.Fatalf("diff = %q", got)
	}
	gitIn(t, repo, "merge-base", "--is-ancestor", head1, "HEAD")
}

func TestTakeInMergeConflictAbortsWithSortedPaths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := newRepo(t)
	write(t, repo, "b.md", "1\n")
	write(t, repo, "a.md", "1\n")
	write(t, repo, "yolo-packs/tillr/files/local/share/tillr/tillr/x.go", "1\n")
	commit(t, repo, "base")
	gitIn(t, repo, "checkout", "-q", "-b", "item")
	write(t, repo, "b.md", "item\n")
	write(t, repo, "a.md", "item\n")
	write(t, repo, "yolo-packs/tillr/files/local/share/tillr/tillr/x.go", "item\n")
	head := commit(t, repo, "item")
	gitIn(t, repo, "checkout", "-q", "main")
	write(t, repo, "b.md", "trunk\n")
	write(t, repo, "a.md", "trunk\n")
	write(t, repo, "yolo-packs/tillr/files/local/share/tillr/tillr/x.go", "trunk\n")
	tip := commit(t, repo, "trunk")
	gitIn(t, repo, "checkout", "-q", "item")

	res, err := TakeInMerge(ctx, repo, tip, []string{head})
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeConflict || !reflect.DeepEqual(res.ConflictPaths, []string{"a.md", "b.md"}) ||
		len(res.MirrorPaths) != 1 {
		t.Fatalf("got %+v", res)
	}
	if gitIn(t, repo, "rev-parse", "HEAD") != head || gitIn(t, repo, "status", "--porcelain") != "" {
		t.Fatal("merge not aborted cleanly")
	}
}

func TestRestoreRevertedDocuments(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := newRepo(t)
	write(t, repo, "docs/keep.md", "v1")
	commit(t, repo, "base")
	write(t, repo, "docs/keep.md", "v2")
	write(t, repo, "docs/new.md", "n")
	pre := commit(t, repo, "pre-revert")
	write(t, repo, "docs/keep.md", "v1")
	gitIn(t, repo, "rm", "-q", "docs/new.md")
	commit(t, repo, "revert")
	write(t, repo, "docs/extra.md", "e")
	commit(t, repo, "later")

	if err := RestoreRevertedDocuments(ctx, repo, pre, []string{"docs/keep.md", "docs/new.md", "docs/extra.md"}); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{"docs/keep.md": "v2", "docs/new.md": "n"} {
		b, err := os.ReadFile(filepath.Join(repo, p))
		if err != nil || string(b) != want {
			t.Fatalf("%s = %q err %v", p, b, err)
		}
	}
	if _, err := os.Stat(filepath.Join(repo, "docs/extra.md")); err == nil {
		t.Fatal("document absent at pre-revert head must be removed")
	}
}

func TestTakeInMergeIgnoresRecordedHeadAlreadyOffItemHistory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := newRepo(t)
	write(t, repo, "work.go", "v1")
	base := commit(t, repo, "base")
	gitIn(t, repo, "checkout", "-q", "-b", "stale")
	write(t, repo, "work.go", "stale")
	stale := commit(t, repo, "stale head")
	gitIn(t, repo, "checkout", "-q", "-b", "item", base)
	write(t, repo, "item.go", "item")
	commit(t, repo, "item")
	gitIn(t, repo, "checkout", "-q", "-b", "trunk", base)
	write(t, repo, "trunk.go", "trunk")
	tip := commit(t, repo, "trunk moves")
	gitIn(t, repo, "checkout", "-q", "item")

	// stale is not an ancestor of item before the take-in, so no merge can make
	// it one: the take-in must not fail on it.
	res, err := TakeInMerge(ctx, repo, tip, []string{stale})
	if err != nil || res.Outcome != OutcomeMerged {
		t.Fatalf("%+v %v", res, err)
	}
	gitIn(t, repo, "merge-base", "--is-ancestor", tip, "HEAD")
}
