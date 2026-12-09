package rewritehistory

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const zeros = "0000000000000000000000000000000000000000"

func sha(c byte) string { return strings.Repeat(string(c), 40) }

func TestRewriteHistoryParseCommitMap(t *testing.T) {
	t.Parallel()
	in := "old new\n" + sha('a') + " " + sha('b') + "\n\n" + sha('c') + " " + zeros + "\n" + sha('a') + " " + sha('b') + "\n"
	m, err := ParseCommitMap(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	if m.Len() != 2 {
		t.Fatalf("len = %d", m.Len())
	}
	if n, pruned, ok := m.Lookup(sha('a')); n != sha('b') || pruned || !ok {
		t.Errorf("a: %q %v %v", n, pruned, ok)
	}
	if n, pruned, ok := m.Lookup(sha('c')); n != "" || !pruned || !ok {
		t.Errorf("c: %q %v %v", n, pruned, ok)
	}
	for _, bad := range []string{"xyz abc\n", sha('a') + "\n", sha('a') + " " + sha('b') + "\n" + sha('a') + " " + sha('c') + "\n"} {
		if _, err := ParseCommitMap(strings.NewReader(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestRewriteHistoryResolvePrunedAndRoot(t *testing.T) {
	t.Parallel()
	// chain: root(r) <- p <- q ; r pruned to zeros, p pruned onto its parent's replacement.
	parents := map[string]string{sha('3'): sha('2'), sha('2'): sha('1'), sha('1'): ""}
	parentOf := func(_ context.Context, c string) (string, error) { return parents[c], nil }
	m, _ := ParseCommitMap(strings.NewReader(sha('1') + " " + zeros + "\n" + sha('2') + " " + zeros + "\n" + sha('3') + " " + zeros + "\n"))
	got, ev, err := m.Resolve(context.Background(), parentOf, sha('3'))
	if err != nil || got != "" || ev != EvidenceRootless {
		t.Fatalf("root-pruned: %q %q %v", got, ev, err)
	}
	m, _ = ParseCommitMap(strings.NewReader(sha('1') + " " + sha('9') + "\n" + sha('2') + " " + zeros + "\n" + sha('3') + " " + zeros + "\n"))
	got, ev, err = m.Resolve(context.Background(), parentOf, sha('3'))
	if err != nil || got != sha('9') || ev != EvidencePruned {
		t.Fatalf("pruned: %q %q %v", got, ev, err)
	}
	got, ev, _ = m.Resolve(context.Background(), parentOf, sha('1'))
	if got != sha('9') || ev != EvidenceMapped {
		t.Fatalf("mapped: %q %q", got, ev)
	}
	if _, _, err := m.Resolve(context.Background(), parentOf, sha('f')); err == nil {
		t.Fatal("unknown commit resolved")
	}
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=Ann Author", "GIT_AUTHOR_EMAIL=ann@example.test", "GIT_AUTHOR_DATE=1700000000 +0000",
		"GIT_COMMITTER_NAME=Cy Committer", "GIT_COMMITTER_EMAIL=cy@example.test", "GIT_COMMITTER_DATE=1700000100 +0000")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func commitFile(t *testing.T, dir, name, body, msg string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", name)
	gitIn(t, dir, "commit", "-q", "-m", msg)
	return gitIn(t, dir, "rev-parse", "HEAD")
}

func newRepo(t *testing.T) string {
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	return dir
}

func TestRewriteHistoryReplayCleanCandidate(t *testing.T) {
	t.Parallel()
	dir := newRepo(t)
	baseOld := commitFile(t, dir, "a.txt", "one\n", "base")
	headOld := commitFile(t, dir, "b.txt", "feature\n", "add b\n\nbody line")
	// the rewritten trunk: same base content plus an unrelated file.
	gitIn(t, dir, "checkout", "-q", "-b", "rewritten", baseOld)
	baseNew := commitFile(t, dir, "c.txt", "scrub\n", "base2")
	r := Repo{Dir: dir}
	got, err := r.ReplayCandidate(context.Background(), nil, Candidate{BaseOld: baseOld, HeadOld: headOld, BaseNew: baseNew})
	if err != nil || got.Conflict != nil || got.Adopted {
		t.Fatalf("replay: %+v %v", got, err)
	}
	if p := gitIn(t, dir, "rev-parse", got.HeadNew+"^"); p != baseNew {
		t.Errorf("parent = %s", p)
	}
	if gitIn(t, dir, "show", "-s", "--format=%an|%ae|%aI|%cn|%ce|%cI", got.HeadNew) != gitIn(t, dir, "show", "-s", "--format=%an|%ae|%aI|%cn|%ce|%cI", headOld) {
		t.Error("identity or dates not preserved")
	}
	if gitIn(t, dir, "show", "-s", "--format=%B", got.HeadNew) != gitIn(t, dir, "show", "-s", "--format=%B", headOld) {
		t.Error("message not preserved")
	}
	if gitIn(t, dir, "ls-tree", "--name-only", got.HeadNew) != "a.txt\nb.txt\nc.txt" {
		t.Errorf("tree = %q", gitIn(t, dir, "ls-tree", "--name-only", got.HeadNew))
	}
	if gitIn(t, dir, "rev-parse", "main") != headOld || gitIn(t, dir, "rev-parse", "rewritten") != baseNew {
		t.Error("a ref moved")
	}
}

func TestRewriteHistoryReplayPairedRetirement(t *testing.T) {
	t.Parallel()
	dir := newRepo(t)
	baseOld := commitFile(t, dir, "a.txt", "one\n", "base")
	worker := commitFile(t, dir, "w.txt", "work\n", "work")
	head := commitFile(t, dir, "retire.txt", "done\n", "retire")
	gitIn(t, dir, "checkout", "-q", "-b", "rewritten", baseOld)
	baseNew := commitFile(t, dir, "c.txt", "x\n", "base2")
	r := Repo{Dir: dir}
	got, err := r.ReplayCandidate(context.Background(), nil, Candidate{BaseOld: baseOld, HeadOld: head, WorkerHeadOld: worker, BaseNew: baseNew})
	if err != nil || got.Conflict != nil {
		t.Fatalf("%+v %v", got, err)
	}
	if gitIn(t, dir, "rev-parse", got.HeadNew+"^") != got.WorkerHeadNew || gitIn(t, dir, "rev-parse", got.WorkerHeadNew+"^") != baseNew {
		t.Error("worker and head not stacked on the new base")
	}
	if gitIn(t, dir, "show", "-s", "--format=%s", got.WorkerHeadNew) != "work" || gitIn(t, dir, "show", "-s", "--format=%s", got.HeadNew) != "retire" {
		t.Error("messages not preserved")
	}
}

func TestRewriteHistoryReplayConflictIsDeterministic(t *testing.T) {
	t.Parallel()
	dir := newRepo(t)
	baseOld := commitFile(t, dir, "a.txt", "one\n", "base")
	headOld := commitFile(t, dir, "a.txt", "mine\n", "edit")
	gitIn(t, dir, "checkout", "-q", "-b", "rewritten", baseOld)
	baseNew := commitFile(t, dir, "a.txt", "scrubbed\n", "scrub")
	r := Repo{Dir: dir}
	var first *Conflict
	for i := 0; i < 2; i++ {
		got, err := r.ReplayCandidate(context.Background(), nil, Candidate{BaseOld: baseOld, HeadOld: headOld, BaseNew: baseNew})
		if err != nil || got.Conflict == nil || got.HeadNew != "" {
			t.Fatalf("want conflict: %+v %v", got, err)
		}
		if first == nil {
			first = got.Conflict
		} else if first.Commit != got.Conflict.Commit || strings.Join(first.Paths, ",") != strings.Join(got.Conflict.Paths, ",") {
			t.Fatalf("conflict differs: %+v vs %+v", first, got.Conflict)
		}
	}
	if first.Commit != headOld || strings.Join(first.Paths, ",") != "a.txt" {
		t.Errorf("conflict = %+v", first)
	}
}

func TestRewriteHistoryReplayAdoptsMappedHead(t *testing.T) {
	t.Parallel()
	m, err := ParseCommitMap(strings.NewReader(sha('a') + " " + sha('b') + "\n" + sha('c') + " " + sha('d') + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := (Repo{Dir: t.TempDir()}).ReplayCandidate(context.Background(), m, Candidate{BaseOld: sha('1'), HeadOld: sha('a'), WorkerHeadOld: sha('c'), BaseNew: sha('2')})
	if err != nil || !got.Adopted || got.HeadNew != sha('b') || got.WorkerHeadNew != sha('d') {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestRewriteHistoryScanOrphanedDocCitations(t *testing.T) {
	t.Parallel()
	dir := newRepo(t)
	old := commitFile(t, dir, "x.txt", "x\n", "old")
	gitIn(t, dir, "checkout", "-q", "--orphan", "new")
	gitIn(t, dir, "rm", "-rqf", ".")
	body := "see commit " + old[:12] + " here\nfine line\nand `" + old + "` too\n"
	tNew := commitFile(t, dir, "doc.md", body, "doc")
	kept := tNew[:12]
	commitFile(t, dir, "other.md", "cites "+kept+"\n", "other")
	tip := gitIn(t, dir, "rev-parse", "HEAD")
	r := Repo{Dir: dir}
	got, err := r.ScanOrphanedDocCitations(context.Background(), tip, []string{old, tNew})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Path != "doc.md" || got[0].Line != 1 || got[0].Cited != old[:12] || got[1].Line != 3 || got[1].Cited != old {
		t.Fatalf("citations = %+v", got)
	}
	if none, _ := r.ScanOrphanedDocCitations(context.Background(), tip, []string{tNew}); len(none) != 0 {
		t.Errorf("reachable commit reported: %+v", none)
	}
}

func TestRewriteHistoryScanOrphanedDocCitationsBatchedMultipleFiles(t *testing.T) {
	t.Parallel()
	dir := newRepo(t)
	old1 := commitFile(t, dir, "x.txt", "x\n", "old1")
	old2 := commitFile(t, dir, "y.txt", "y\n", "old2")
	gitIn(t, dir, "checkout", "-q", "--orphan", "new")
	gitIn(t, dir, "rm", "-rqf", ".")

	write := func(rel, body string) {
		t.Helper()
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("docs/a.md", "intro\nfirst "+old1[:10]+"\n")
	write("docs/nested/b file.md", "no trailing newline "+old2)
	write("docs/EMPTY.MD", "")
	write("docs/upper.MD", "refs "+old1[:8]+" and "+old2[:9]+"\n")
	write("docs/clean.md", "nothing orphaned here\n")
	write("notes.txt", "non-markdown cites "+old1+" "+old2+"\n")
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-q", "-m", "docs")
	tip := gitIn(t, dir, "rev-parse", "HEAD")

	r := Repo{Dir: dir}
	got, err := r.ScanOrphanedDocCitations(context.Background(), tip, []string{old1, old2, tip})
	if err != nil {
		t.Fatal(err)
	}
	upperPair := []Citation{
		{Path: "docs/upper.MD", Line: 1, Cited: old1[:8], Old: old1},
		{Path: "docs/upper.MD", Line: 1, Cited: old2[:9], Old: old2},
	}
	if upperPair[0].Cited > upperPair[1].Cited {
		upperPair[0], upperPair[1] = upperPair[1], upperPair[0]
	}
	want := []Citation{
		{Path: "docs/a.md", Line: 2, Cited: old1[:10], Old: old1},
		{Path: "docs/nested/b file.md", Line: 1, Cited: old2, Old: old2},
		upperPair[0],
		upperPair[1],
	}
	if len(got) != len(want) {
		t.Fatalf("got %d citations %+v, want %d %+v", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("citation[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}
