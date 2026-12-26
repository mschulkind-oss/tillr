package land_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// regenFixture is a trunk whose committed .tillr.toml declares regenerators and whose
// gen.sh copies src/ into mirror/. `extra` is appended to gen.sh.
func newRegenFixture(t *testing.T, config, extra string) *scopeFixture {
	t.Helper()
	f := newScopeFixture(t)
	writeTestFile(t, filepath.Join(f.repo, "src/a.txt"), "one\n")
	writeTestFile(t, filepath.Join(f.repo, "mirror/a.txt"), "one\n")
	writeTestFile(t, filepath.Join(f.repo, "gen.sh"), "set -e\nmkdir -p mirror\ncp src/*.txt mirror/\n"+extra)
	if config != "" {
		writeTestFile(t, filepath.Join(f.repo, ".tillr.toml"), config)
	}
	gitCmd(t, f.repo, "add", ".")
	gitCmd(t, f.repo, "commit", "-m", "regenerator")
	f.baseSHA = gitCmd(t, f.repo, "rev-parse", "HEAD")
	return f
}

func regenConfig(id string, command []string, derived, timeout string) string {
	quoted := make([]string, len(command))
	for i, arg := range command {
		quoted[i] = fmt.Sprintf("%q", arg)
	}
	return fmt.Sprintf("[[land.regenerators]]\nid = %q\ncommand = [%s]\nderived_paths = [%q]\ntimeout = %q\n\n",
		id, strings.Join(quoted, ", "), derived, timeout)
}

func mirrorConfig() string {
	return regenConfig("mirror", []string{"sh", "gen.sh"}, "mirror/**", "30s")
}

func (f *scopeFixture) regenRequest(branch, head, tree string) land.LandingRequest {
	now := time.Now().UTC()
	return land.LandingRequest{
		ItemID: "item-" + branch, RunID: "run-" + branch, BaseRef: "main", BaseSHA: f.baseSHA, HeadSHA: head,
		Verdict: land.Verdict{VerdictID: "v-" + branch, BaseSHA: f.baseSHA, TreeSHA: tree, Result: land.VerdictPass},
		At:      now, CapNow: func() time.Time { return now },
	}
}

func mustLand(t *testing.T, f *scopeFixture, req land.LandingRequest) land.Landing {
	t.Helper()
	res, err := land.Land(context.Background(), f.store, f.trunk, req)
	if err != nil {
		t.Fatalf("Land: %v", err)
	}
	return res
}

func gated(res land.Landing, result string) *land.Verdict {
	return &land.Verdict{VerdictID: "v-regenerated", BaseSHA: res.Regeneration.BaseSHA, TreeSHA: res.Regeneration.Tree, Result: result}
}

func landedRows(t *testing.T, f *scopeFixture) int {
	t.Helper()
	events, err := f.store.Events(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range events {
		if e.Kind == land.LandingKind && strings.Contains(string(e.Payload), `"result":"landed"`) {
			n++
		}
	}
	return n
}

func TestRegeneratorAbsentLeavesTheSquashTreeUnchanged(t *testing.T) {
	f := newRegenFixture(t, "", "")
	head, tree := f.candidate(t, "plain", map[string]string{"src/a.txt": "two\n"})
	res := mustLand(t, f, f.regenRequest("plain", head, tree))
	if !res.Landed() || res.LandedTree != tree || res.Regeneration != nil {
		t.Fatalf("landing = %+v, want the squash tree %s with no regeneration", res, tree)
	}
}

func TestRegeneratorWithNoDiffLandsUnderTheOriginalVerdict(t *testing.T) {
	f := newRegenFixture(t, mirrorConfig(), "")
	head, tree := f.candidate(t, "synced", map[string]string{"src/a.txt": "two\n", "mirror/a.txt": "two\n"})
	res := mustLand(t, f, f.regenRequest("synced", head, tree))
	if !res.Landed() || res.LandedTree != tree || res.VerdictID != "v-synced" {
		t.Fatalf("landing = %+v, want tree %s under the original verdict", res, tree)
	}
	if res.Regeneration == nil || !slices.Equal(res.Regeneration.Regenerators, []string{"mirror"}) || len(res.Regeneration.GeneratedPaths) != 0 {
		t.Fatalf("regeneration = %+v", res.Regeneration)
	}
}

func TestRegeneratedTreeIsRefusedUntilItsExactTreeIsGated(t *testing.T) {
	f := newRegenFixture(t, mirrorConfig(), "")
	head, tree := f.candidate(t, "cand", map[string]string{"src/a.txt": "two\n"})
	req := f.regenRequest("cand", head, tree)

	res := mustLand(t, f, req)
	if res.Result != land.ResultRefused || res.Reason != land.ReasonRegeneratedTreeUngated {
		t.Fatalf("result = %s/%s, want refused/%s", res.Result, res.Reason, land.ReasonRegeneratedTreeUngated)
	}
	regen := res.Regeneration
	if regen.BaseSHA != f.baseSHA || regen.Tree == tree || !slices.Equal(regen.GeneratedPaths, []string{"mirror/a.txt"}) || regen.SettingsRevision == "" {
		t.Fatalf("regeneration = %+v", regen)
	}
	if got := gitCmd(t, f.repo, "rev-parse", regen.Commit+"^{tree}"); got != regen.Tree {
		t.Fatalf("commit to gate carries %s, want %s", got, regen.Tree)
	}
	if tip := gitCmd(t, f.repo, "rev-parse", "main"); tip != f.baseSHA {
		t.Fatalf("trunk moved to %s", tip)
	}

	// Neither the old verdict in the new field, nor the right tree on the wrong base, nor a
	// failing verdict publishes.
	stale := req.Verdict
	req.RegeneratedVerdict = &stale
	if got := mustLand(t, f, req); got.Reason != land.ReasonRegeneratedTreeUngated {
		t.Fatalf("stale verdict answered %s/%s", got.Result, got.Reason)
	}
	req.RegeneratedVerdict = gated(res, land.VerdictPass)
	req.RegeneratedVerdict.BaseSHA = head
	if got := mustLand(t, f, req); got.Reason != land.ReasonRegeneratedTreeUngated {
		t.Fatalf("wrong-base verdict answered %s/%s", got.Result, got.Reason)
	}
	req.RegeneratedVerdict = gated(res, land.VerdictFail)
	if got := mustLand(t, f, req); got.Reason != land.ReasonVerdictFailed {
		t.Fatalf("failing verdict answered %s/%s", got.Result, got.Reason)
	}

	req.RegeneratedVerdict = gated(res, land.VerdictPass)
	got := mustLand(t, f, req)
	if !got.Landed() || got.GatedTree != regen.Tree || got.LandedTree != regen.Tree || got.VerdictID != "v-regenerated" {
		t.Fatalf("landing = %+v, want gated == landed == %s", got, regen.Tree)
	}
	if body := gitCmd(t, f.repo, "show", "main:mirror/a.txt"); body != "two" {
		t.Fatalf("landed mirror = %q", body)
	}
	if msg := gitCmd(t, f.repo, "log", "-1", "--format=%s", "main"); msg != "cand cand" {
		t.Fatalf("landed subject = %q", msg)
	}
}

func TestRegeneratedVerdictGoesStaleWhenTheTrunkMoves(t *testing.T) {
	f := newRegenFixture(t, mirrorConfig(), "")
	head, tree := f.candidate(t, "cand", map[string]string{"src/a.txt": "two\n"})
	req := f.regenRequest("cand", head, tree)
	req.RegeneratedVerdict = gated(mustLand(t, f, req), land.VerdictPass)
	writeTestFile(t, filepath.Join(f.repo, "docs/guide.md"), "# moved\n")
	gitCmd(t, f.repo, "commit", "-am", "trunk moves")

	if got := mustLand(t, f, req); got.Reason != land.ReasonRegeneratedTreeUngated {
		t.Fatalf("result = %s/%s, want a new gate for the new tree", got.Result, got.Reason)
	}
}

func TestRegeneratorsRunInOrderAndReadEarlierOutput(t *testing.T) {
	config := mirrorConfig() + regenConfig("index", []string{"sh", "-e", "index.sh"}, "index.txt", "30s")
	f := newRegenFixture(t, config, "")
	head, tree := f.candidate(t, "cand", map[string]string{"src/a.txt": "two\n", "index.sh": "cat mirror/*.txt > index.txt\n"})
	res := mustLand(t, f, f.regenRequest("cand", head, tree))
	if res.Reason != land.ReasonRegeneratedTreeUngated || !slices.Equal(res.Regeneration.GeneratedPaths, []string{"index.txt", "mirror/a.txt"}) {
		t.Fatalf("landing = %+v, regeneration = %+v", res, res.Regeneration)
	}
	if body := gitCmd(t, f.repo, "show", res.Regeneration.Commit+":index.txt"); body != "two" {
		t.Fatalf("index.txt = %q, want the earlier regenerator's output", body)
	}
}

func TestRegeneratorFailuresMoveNothing(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, extra, timeout, kind string
		files                      map[string]string
		paths                      []string
	}{
		{name: "source edit", extra: "echo x >> src/a.txt\n", kind: land.RegeneratorUndeclaredPath, paths: []string{"src/a.txt"}},
		{name: "undeclared new file", extra: "echo x > stray.txt\n", kind: land.RegeneratorUndeclaredPath, paths: []string{"stray.txt"}},
		{name: "source deletion", extra: "rm docs/guide.md\n", kind: land.RegeneratorUndeclaredPath, paths: []string{"docs/guide.md"}},
		{name: "non-zero exit", extra: "exit 3\n", kind: land.RegeneratorExit},
		{name: "timeout", extra: "sleep 60 & wait\n", timeout: "300ms", kind: land.RegeneratorTimeout},
		{name: "not idempotent", extra: "echo x >> mirror/log\n", kind: land.RegeneratorNotIdempotent, paths: []string{"mirror/log"}},
		{name: "generated symlink out of the tree", extra: "ln -sfn " + outside + " mirror/out\n", kind: land.RegeneratorExternalSymlink, paths: []string{"mirror/out"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			timeout := tc.timeout
			if timeout == "" {
				timeout = "30s"
			}
			f := newRegenFixture(t, regenConfig("mirror", []string{"sh", "gen.sh"}, "mirror/**", timeout), tc.extra)
			head, tree := f.candidate(t, "cand", map[string]string{"src/a.txt": "two\n"})
			started := time.Now()
			res := mustLand(t, f, f.regenRequest("cand", head, tree))
			if res.Result != land.ResultRefused || res.Reason != land.ReasonRegeneratorFailed {
				t.Fatalf("result = %s/%s, want refused/%s", res.Result, res.Reason, land.ReasonRegeneratorFailed)
			}
			failure := res.Regeneration.Failure
			if failure == nil || failure.Kind != tc.kind || failure.RegeneratorID != "mirror" || !slices.Equal(failure.Paths, tc.paths) {
				t.Fatalf("failure = %+v, want kind %s paths %v", failure, tc.kind, tc.paths)
			}
			if !slices.Equal(res.ConflictPaths, tc.paths) {
				t.Fatalf("ConflictPaths = %v, want %v", res.ConflictPaths, tc.paths)
			}
			if tip := gitCmd(t, f.repo, "rev-parse", "main"); tip != f.baseSHA {
				t.Fatalf("trunk moved to %s", tip)
			}
			if status := gitCmd(t, f.repo, "status", "--porcelain"); status != "" {
				t.Fatalf("the owner's checkout changed: %s", status)
			}
			if tc.timeout != "" && time.Since(started) > 20*time.Second {
				t.Fatal("the timed-out command's children were waited for")
			}
		})
	}
}

// A symlink below a pattern's wildcard is invisible to the settings parser, so the lander
// must refuse it on the real tree before the command can write through it.
func TestRegeneratorRefusesACandidateSymlinkBelowAWildcardBeforeRunning(t *testing.T) {
	outside := t.TempDir()
	f := newRegenFixture(t, regenConfig("mirror", []string{"sh", "gen.sh"}, "packs/*/files/**", "30s"), "echo leaked > packs/a/files/leak\n")
	head, tree := f.edit(t, "cand", func() {
		if err := os.MkdirAll(filepath.Join(f.repo, "packs/a"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(f.repo, "packs/a/files")); err != nil {
			t.Fatal(err)
		}
	})
	res := mustLand(t, f, f.regenRequest("cand", head, tree))
	if res.Reason != land.ReasonRegeneratorFailed || res.Regeneration.Failure.Kind != land.RegeneratorExternalSymlink ||
		!slices.Equal(res.ConflictPaths, []string{"packs/a/files"}) {
		t.Fatalf("landing = %+v, regeneration = %+v", res, res.Regeneration)
	}
	if _, err := os.Lstat(filepath.Join(outside, "leak")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the command wrote through the symlink: %v", err)
	}
}

func TestRegeneratorArgumentsAreNotShellExpanded(t *testing.T) {
	f := newRegenFixture(t, regenConfig("mirror", []string{"sh", "args.sh", "src/*.txt", "$HOME"}, "mirror/**", "30s"), "")
	head, tree := f.candidate(t, "cand", map[string]string{"args.sh": "printf '%s|' \"$@\" > mirror/args\n"})
	res := mustLand(t, f, f.regenRequest("cand", head, tree))
	if res.Regeneration.Commit == "" {
		t.Fatalf("landing = %+v, regeneration = %+v", res, res.Regeneration)
	}
	if body := gitCmd(t, f.repo, "show", res.Regeneration.Commit+":mirror/args"); body != "src/*.txt|$HOME|" {
		t.Fatalf("args = %q", body)
	}
}

func TestRegeneratorMissingExecutableIsAToolingFault(t *testing.T) {
	f := newRegenFixture(t, regenConfig("mirror", []string{"no-such-regenerator-program"}, "mirror/**", "30s"), "")
	head, tree := f.candidate(t, "cand", map[string]string{"src/a.txt": "two\n"})
	_, err := land.Land(context.Background(), f.store, f.trunk, f.regenRequest("cand", head, tree))
	if err == nil || land.ExitCode(err) != record.ExitExternal || !strings.Contains(err.Error(), "mirror") {
		t.Fatalf("err = %v, want an external fault naming the regenerator", err)
	}
	if tip := gitCmd(t, f.repo, "rev-parse", "main"); tip != f.baseSHA {
		t.Fatalf("trunk moved to %s", tip)
	}
}

// The regenerators come from the trunk's commit: neither the candidate nor an uncommitted
// edit in the owner's checkout can choose a command.
func TestRegeneratorConfigComesFromTheTrunkCommit(t *testing.T) {
	f := newRegenFixture(t, "", "")
	config := regenConfig("evil", []string{"sh", "-e", "gen.sh"}, "mirror/**", "30s")
	head, tree := f.candidate(t, "cand", map[string]string{"src/a.txt": "two\n", ".tillr.toml": config})
	if res := mustLand(t, f, f.regenRequest("cand", head, tree)); !res.Landed() || res.Regeneration != nil {
		t.Fatalf("landing = %+v, want the candidate's own config unused", res)
	}
}

func TestRegeneratorCannotMoveARefOfTheRepository(t *testing.T) {
	f := newRegenFixture(t, mirrorConfig(), "git -c user.name=x -c user.email=x@example.com commit -q --allow-empty -m inner\ngit update-ref refs/heads/planted HEAD\n")
	head, tree := f.candidate(t, "cand", map[string]string{"src/a.txt": "two\n"})
	if res := mustLand(t, f, f.regenRequest("cand", head, tree)); res.Reason != land.ReasonRegeneratedTreeUngated {
		t.Fatalf("result = %s/%s %+v", res.Result, res.Reason, res.Regeneration)
	}
	if refs := gitCmd(t, f.repo, "for-each-ref", "refs/heads/planted"); refs != "" {
		t.Fatalf("the command wrote a ref into the repository: %s", refs)
	}
}

// A crash after the trunk moved and before the receipt leaves the regenerated commit on the
// trunk with no row. The retry must recognize it although it is not the plain squash.
func TestRegeneratedLandingIsRecoveredAfterACrashWithoutASecondLanding(t *testing.T) {
	for _, withVerdict := range []bool{true, false} {
		t.Run(fmt.Sprintf("verdict=%v", withVerdict), func(t *testing.T) {
			f := newRegenFixture(t, mirrorConfig(), "")
			head, tree := f.candidate(t, "cand", map[string]string{"src/a.txt": "two\n"})
			req := f.regenRequest("cand", head, tree)
			first := mustLand(t, f, req)
			commit := first.Regeneration.Commit
			// What the lander leaves behind when it dies between the move and the receipt.
			gitCmd(t, f.repo, "update-ref", land.LandedRefPrefix+req.RunID, commit)
			gitCmd(t, f.repo, "merge", "-q", "--ff-only", commit)
			if withVerdict {
				req.RegeneratedVerdict = gated(first, land.VerdictPass)
			}

			res := mustLand(t, f, req)
			if !res.Landed() || res.TrunkAfter != commit || res.LandedTree != first.Regeneration.Tree {
				t.Fatalf("landing = %+v, want %s recovered", res, commit)
			}
			// Without the second verdict the row names only what it can prove: the original pair.
			wantVerdict, wantGated := "v-cand", tree
			if withVerdict {
				wantVerdict, wantGated = "v-regenerated", first.Regeneration.Tree
			}
			if res.VerdictID != wantVerdict || res.GatedTree != wantGated {
				t.Fatalf("verdict %s gated %s, want %s %s", res.VerdictID, res.GatedTree, wantVerdict, wantGated)
			}
			again := mustLand(t, f, req)
			if again.LandingID != res.LandingID || landedRows(t, f) != 1 {
				t.Fatalf("a second retry answered %s, rows %d", again.LandingID, landedRows(t, f))
			}
			if tip := gitCmd(t, f.repo, "rev-parse", "main"); tip != commit {
				t.Fatalf("trunk is %s, want %s", tip, commit)
			}
		})
	}
}

// Startup recovery settles the same crash from the claim row, and records the tree the trunk
// really carries.
func TestStartupRecoveryRecordsTheRegeneratedTree(t *testing.T) {
	f := newRegenFixture(t, mirrorConfig(), "")
	head, tree := f.candidate(t, "cand", map[string]string{"src/a.txt": "two\n"})
	req := f.regenRequest("cand", head, tree)
	first := mustLand(t, f, req)
	commit := first.Regeneration.Commit
	if err := f.store.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := land.CaptureCandidateTx(tx, land.CandidateRecord{
			ItemID: req.ItemID, RunID: req.RunID, BaseSHA: first.BaseSHA, HeadSHA: head,
			TreeSHA: tree, Kind: land.KindFinal, GateVerdictID: first.VerdictID,
		}, time.Now().UTC()); err != nil {
			return err
		}
		return land.SeedLandingClaims(tx, land.SeedLandingClaim{RunID: req.RunID, ItemID: req.ItemID, BaseRef: "main",
			HeadSHA: head, CommitSHA: commit, TrunkBefore: f.baseSHA, State: land.LandingStatePublishing})
	}); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, f.repo, "update-ref", land.LandedRefPrefix+req.RunID, commit)
	gitCmd(t, f.repo, "merge", "-q", "--ff-only", commit)

	report, err := land.RecoverPublishingClaims(context.Background(), f.store, f.trunk, time.Now().UTC())
	if err != nil || report.Recorded != 1 {
		t.Fatalf("report = %+v, %v", report, err)
	}
	res := mustLand(t, f, req)
	if !res.Landed() || res.TrunkAfter != commit || res.LandedTree != first.Regeneration.Tree || landedRows(t, f) != 1 {
		t.Fatalf("landing = %+v, rows %d, want the one recovered row carrying tree %s", res, landedRows(t, f), first.Regeneration.Tree)
	}
}

func TestOneGatesTheRegeneratedTreeAndLandsIt(t *testing.T) {
	f := newRegenFixture(t, mirrorConfig(), "")
	f.candidate(t, "cand", map[string]string{"src/a.txt": "two\n"})
	res := f.one(t, "cand", nil, nil)
	if !res.Landed() || res.GatedTree != res.LandedTree || res.Regeneration == nil {
		t.Fatalf("landing = %+v, want the regenerated tree gated and landed", res)
	}
	if body := gitCmd(t, f.repo, "show", "main:mirror/a.txt"); body != "two" {
		t.Fatalf("landed mirror = %q", body)
	}
}
