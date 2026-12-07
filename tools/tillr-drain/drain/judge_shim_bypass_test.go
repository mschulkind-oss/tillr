package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func stagedBrief(t *testing.T, l *Loop, c Candidate, runID string) string {
	t.Helper()
	receipt := JudgeReceipt{Request: run.Request{RunID: runID}, Options: item.JudgeOptions{Head: c.HeadSHA}}
	if err := l.stageJudge(context.Background(), c, &receipt, "judge-session"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(run.DurableDir(l.laneDirPath(c.LaneID), receipt.Request.RunID), BriefFile))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestJudgeBriefRecordedShimBypasses(t *testing.T) {
	_, l, c := heldCandidateFixture(t)
	if got := stagedBrief(t, l, c, "bypass-none"); !strings.Contains(got, "## Recorded shim bypasses\n\n(none)") {
		t.Fatalf("brief lacks the (none) section")
	}

	c.Writers = nil
	other := "bypass-writer-run"
	for id, body := range map[string]string{
		c.RunID: `{"kind":"shim.refusal","tool":"go","rule":"whole-suite"}` + "\n" +
			`{"kind":"shim.bypass","run_id":"` + c.RunID + `","tool":"go","rule":"whole-suite","reason":"shard runner broken"}` + "\n",
		other: `{"kind":"shim.bypass","run_id":"` + other + `","tool":"git","rule":"push","reason":"second run reason"}` + "\n",
	} {
		dir := RunDir(l.cfg.Root, id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "shim-refusals.jsonl"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c.Producers = append(c.Producers, JudgeWriter{NodeID: "n", RunID: other})
	got := stagedBrief(t, l, c, "bypass-some")
	for _, want := range []string{"## Recorded shim bypasses", `reason="shard runner broken"`, `reason="second run reason"`, "shim_bypass_review"} {
		if !strings.Contains(got, want) {
			t.Errorf("brief lacks %q", want)
		}
	}
	if strings.Contains(got, "(none)\n\n## ") && strings.Contains(got, "## Recorded shim bypasses\n\n(none)") {
		t.Error("brief says (none) despite recorded bypasses")
	}
	if n := len(l.shimBypassesFor(c)); n != 2 {
		t.Fatalf("bypasses = %d, want 2 (refusals ignored)", n)
	}
}

func TestLandedShimBypassFilesReviewOnlyWhenJustified(t *testing.T) {
	_, l, c := heldCandidateFixture(t)
	dir := RunDir(l.cfg.Root, c.RunID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	log := `{"kind":"shim.bypass","tool":"go","rule":"whole-suite","reason":"r"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "shim-refusals.jsonl"), []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		db, err := store.OpenRead(context.Background(), l.cfg.Store)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var n int
		if err := db.ReadTx(context.Background(), func(r *store.Reader) error {
			return r.QueryRow(`SELECT COUNT(*) FROM request_words WHERE dedup_key='shim-bypass:go/whole-suite'`).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	c.Judge = &JudgeReceipt{Raw: []byte(`{"shim_bypass_review":[{"tool":"go","rule":"whole-suite","disposition":"unjustified","note":"n"}]}`)}
	l.fileShimBypassReviews(context.Background(), c)
	if count() != 0 {
		t.Fatal("an unjustified bypass filed a review item")
	}
	c.Judge = &JudgeReceipt{Raw: []byte(`{"shim_bypass_review":[{"tool":"go","rule":"whole-suite","disposition":"justified","note":"n"}]}`)}
	l.fileShimBypassReviews(context.Background(), c)
	l.fileShimBypassReviews(context.Background(), c)
	if count() != 1 {
		t.Fatalf("review items = %d, want 1 deduplicated", count())
	}
}
