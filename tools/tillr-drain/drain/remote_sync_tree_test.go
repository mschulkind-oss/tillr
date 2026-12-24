package drain

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func checkRemoteSyncCandidate(t *testing.T, p *pushFixture, st remoteSyncState, wt, laneFence, want string) {
	t.Helper()
	fenceFile := filepath.Join(t.TempDir(), "fence.txt")
	writeForkFile(t, fenceFile, laneFence)
	candidate := Candidate{ItemID: st.ItemID, Worktree: wt, BaseSHA: st.BaseSHA, HeadSHA: runGit(t, wt, "rev-parse", "HEAD")}
	msg, err := p.l.fenceViolationAt(context.Background(), candidate, fenceFile)
	if err != nil || (want == "" && msg != "") || (want != "" && !strings.Contains(msg, want)) {
		t.Fatalf("pre-gate check = %q, %v; want %q", msg, err, want)
	}
}

func remoteSyncMechanicalTree(t *testing.T, root string, st remoteSyncState) string {
	t.Helper()
	cmd := exec.Command("git", "-C", root, "merge-tree", "--write-tree", "--merge-base="+st.ConflictParent, st.BaseSHA, st.ConflictCommit)
	out, err := cmd.Output()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
		t.Fatalf("expected mechanical conflict, got %q, %v", out, err)
	}
	tree, _, _ := strings.Cut(string(out), "\n")
	return tree
}

func fileTreeCheckRepair(t *testing.T, p *pushFixture, name string) (remoteSyncState, string) {
	t.Helper()
	root := p.f.root
	remote := p.remoteCommit(t, name, "remote version\n")
	runGit(t, root, "fetch", "-q", "origin")
	st := remoteSyncFilingFixture(t, p, remote, remote, runGit(t, root, "rev-parse", "HEAD"))
	if _, err := p.l.fileOrUpdateRemoteSyncItem(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(t.TempDir(), "repair")
	runGit(t, root, "worktree", "add", "-q", "--detach", wt, st.BaseSHA)
	return st, wt
}

func TestRemoteSyncPreGateTreeCheck(t *testing.T) {
	p := newPushFixture(t)
	st, wt := fileTreeCheckRepair(t, p, "three.txt")
	writeForkFile(t, filepath.Join(wt, "three.txt"), "resolved\n")
	writeForkFile(t, filepath.Join(wt, "one.txt"), "tampered\n")
	runGit(t, wt, "add", ".")
	runGit(t, wt, "commit", "-qm", "tampered")
	// A legacy list cannot override the mechanical merge invariant.
	checkRemoteSyncCandidate(t, p, st, wt, "three.txt\none.txt\n", "one.txt")

	runGit(t, wt, "reset", "--hard", "-q", st.BaseSHA)
	writeForkFile(t, filepath.Join(wt, "three.txt"), "resolved\n")
	runGit(t, wt, "add", "three.txt")
	tree := runGit(t, wt, "write-tree")
	merge := runGit(t, wt, "commit-tree", tree, "-p", st.BaseSHA, "-p", st.ConflictCommit, "-m", "two-parent repair")
	runGit(t, wt, "reset", "--hard", "-q", merge)
	checkRemoteSyncCandidate(t, p, st, wt, "three.txt\n", "single linear commit")

	linear := runGit(t, wt, "commit-tree", tree, "-p", st.BaseSHA, "-m", "linear repair")
	runGit(t, wt, "reset", "--hard", "-q", linear)
	checkRemoteSyncCandidate(t, p, st, wt, "three.txt\n", "")

	// An empty legacy list does not bar the actual conflicting path.
	fixtureWrite(t, p.f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET allowed_paths='[]' WHERE item_id=?`, st.ItemID)
		return err
	})
	checkRemoteSyncCandidate(t, p, st, wt, "", "")
}

func TestRemoteSyncPreGateRefusesReplayAdvancedFromStaleBase(t *testing.T) {
	ctx := context.Background()
	p := newPushFixture(t)
	st, wt := fileTreeCheckRepair(t, p, "three.txt")

	// The repair itself is clean, but it sits on a commit the stage never recorded.
	writeForkFile(t, filepath.Join(wt, "upstream.txt"), "advanced past the staged base\n")
	runGit(t, wt, "add", "upstream.txt")
	runGit(t, wt, "commit", "-qm", "advance replay past the staged base")
	advanced := runGit(t, wt, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(wt, "three.txt"), "resolved\n")
	runGit(t, wt, "add", "three.txt")
	runGit(t, wt, "commit", "-qm", "resolve advanced replay conflict")
	candidate := Candidate{ItemID: st.ItemID, Worktree: wt, HeadSHA: runGit(t, wt, "rev-parse", "HEAD")}
	for base, want := range map[string]string{
		st.BaseSHA: "single linear commit atop",
		advanced:   "does not match staged conflict base",
	} {
		candidate.BaseSHA = base
		if detail, err := p.l.fenceViolationAt(ctx, candidate, ""); err != nil || !strings.Contains(detail, want) {
			t.Errorf("advanced replay at candidate base %s = %q, %v; want %q", base, detail, err, want)
		}
	}
}

// The mechanical-merge check accepts or reports each of these candidates in its own
// words, so the ordinary boundary checks have to answer first.
func TestRemoteSyncPreGateKeepsOrdinaryBoundaryChecks(t *testing.T) {
	const denyList = "config/tillr/deny-list.json"
	for _, tc := range []struct {
		name, path, body, seat, want string
		mode                         os.FileMode
		owns                         []string
		deny                         string
	}{
		{name: "deny-list", deny: "three.txt", want: "matches denied entry"},
		{name: "tools-binary", path: "tools/x/x", body: "\x7fELF\x00\x00", mode: 0o755, want: "is an executable binary under tools/"},
		{name: "mechanic-boundary", path: "tools/gate/checks/fake.json", body: "{}\n", mode: 0o644, seat: "mechanic", want: "mechanic boundary"},
		{name: "scope-owns", owns: []string{"one.txt"}, want: "outside the drain's [scope] owns"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPushFixture(t)
			st, wt := fileTreeCheckRepair(t, p, "three.txt")
			write := func(root, path, body string, mode os.FileMode) {
				t.Helper()
				full := filepath.Join(root, path)
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(body), mode); err != nil {
					t.Fatal(err)
				}
				runGit(t, root, "add", path)
			}
			if tc.deny != "" {
				write(p.f.root, denyList, `{"entries":[{"path":"`+tc.deny+`","reason":"fixture"}]}`+"\n", 0o644)
				runGit(t, p.f.root, "commit", "-qm", "deny a path")
			}
			p.l.cfg.PostLanding.Scope.Owns = tc.owns
			write(wt, "three.txt", "resolved\n", 0o644)
			if tc.path != "" {
				write(wt, tc.path, tc.body, tc.mode)
			}
			runGit(t, wt, "commit", "-qm", "resolve conflict")
			c := Candidate{ItemID: st.ItemID, Worktree: wt, BaseSHA: st.BaseSHA, HeadSHA: runGit(t, wt, "rev-parse", "HEAD"), Seat: tc.seat}
			if detail, err := p.l.fenceViolationAt(context.Background(), c, ""); err != nil || !strings.Contains(detail, tc.want) {
				t.Fatalf("pre-gate check = %q, %v; want %q", detail, err, tc.want)
			}
		})
	}
}

func TestRemoteSyncPreservesMechanicalNonConflictingChanges(t *testing.T) {
	p := newPushFixture(t)
	root := p.f.root
	writeForkFile(t, filepath.Join(root, "unrelated.txt"), "keep this change\n")
	runGit(t, root, "add", "unrelated.txt")
	runGit(t, root, "commit", "--amend", "--no-edit", "-q")
	st, wt := fileTreeCheckRepair(t, p, "three.txt")
	writeForkFile(t, filepath.Join(wt, "three.txt"), "resolved\n")
	runGit(t, wt, "add", ".")
	runGit(t, wt, "commit", "-qm", "omitted the mechanical addition")
	checkRemoteSyncCandidate(t, p, st, wt, "three.txt\n", "unrelated.txt")

	writeForkFile(t, filepath.Join(wt, "unrelated.txt"), "keep this change\n")
	runGit(t, wt, "add", ".")
	runGit(t, wt, "commit", "--amend", "--no-edit", "-q")
	checkRemoteSyncCandidate(t, p, st, wt, "three.txt\n", "")

	runGit(t, wt, "update-index", "--chmod=+x", "unrelated.txt")
	runGit(t, wt, "commit", "--amend", "--no-edit", "-q")
	checkRemoteSyncCandidate(t, p, st, wt, "three.txt\n", "unrelated.txt")
}
