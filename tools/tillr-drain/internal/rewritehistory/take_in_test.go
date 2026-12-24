package rewritehistory

import (
	"context"
	"testing"
)

// A rewrite flattens a loop-owned take-in merge, so the replayed worker commit must keep the
// worker's message and the carried record must not name the pre-rewrite take-in.
func TestReplayedTakeInKeepsWorkerMessage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := newRepo(t)
	fork := commitFile(t, dir, "a.txt", "one\n", "base")
	tip := commitFile(t, dir, "doc.txt", "block\n", "document")
	gitIn(t, dir, "checkout", "-q", "-b", "lane", fork)
	worker := commitFile(t, dir, "w.txt", "work\n", "feat: the worker's message")
	gitIn(t, dir, "merge", "-q", "--no-edit", tip)
	merge := gitIn(t, dir, "rev-parse", "HEAD")
	head := commitFile(t, dir, "doc.txt", "retired\n", "retire")
	gitIn(t, dir, "checkout", "-q", "-b", "rewritten", tip)
	baseNew := commitFile(t, dir, "c.txt", "scrub\n", "base2")
	repo := Repo{Dir: dir}

	for name, c := range map[string]Candidate{
		"retired":     {BaseOld: tip, HeadOld: head, WorkerHeadOld: merge, BaseNew: baseNew, MessageFrom: worker},
		"not retired": {BaseOld: tip, HeadOld: merge, BaseNew: baseNew, MessageFrom: worker},
	} {
		got, err := repo.ReplayCandidate(ctx, nil, c)
		if err != nil || got.Conflict != nil {
			t.Fatalf("%s: %+v %v", name, got, err)
		}
		source := got.WorkerHeadNew
		if source == "" {
			source = got.HeadNew
		} else if s := gitIn(t, dir, "show", "-s", "--format=%s", got.HeadNew); s != "retire" {
			t.Errorf("%s: retirement subject = %q", name, s)
		}
		if s := gitIn(t, dir, "show", "-s", "--format=%s", source); s != "feat: the worker's message" {
			t.Errorf("%s: worker subject = %q", name, s)
		}
		raw := map[string]any{takeInHeadKey: worker, takeInTipKey: tip}
		if err := translateCarriedRaw(ctx, repo, raw, got); err != nil {
			t.Fatal(err)
		}
		if rawString(raw, takeInHeadKey) != "" || rawString(raw, takeInTipKey) != "" {
			t.Errorf("%s: carried record kept the old take-in: %v", name, raw)
		}
	}
}

// A later record with a new head and no take-in supersedes the recorded one.
func TestCandidateMapDropsSupersededTakeIn(t *testing.T) {
	t.Parallel()
	info := &pendingCandidateInfo{}
	applyCandidateMap(info, map[string]any{"head_sha": "m", takeInHeadKey: "w", takeInTipKey: "t"})
	applyCandidateMap(info, map[string]any{"head_sha": "m", "observed_trunk": "t"})
	if rawString(info.CandidateRaw, takeInHeadKey) != "w" {
		t.Fatalf("partial record dropped the take-in: %v", info.CandidateRaw)
	}
	applyCandidateMap(info, map[string]any{"head_sha": "rebased"})
	if rawString(info.CandidateRaw, takeInHeadKey) != "" || rawString(info.CandidateRaw, takeInTipKey) != "" {
		t.Fatalf("superseded take-in kept: %v", info.CandidateRaw)
	}
}
