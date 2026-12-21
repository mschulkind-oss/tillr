package designsettle

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/vantage"
)

func TestSettleDesignAuditCandidate(t *testing.T) {
	ctx := context.Background()

	t.Run("stamps open-role design doc and amends single commit omitting default waiting-on-owner", func(t *testing.T) {
		dir, base := initGitRepo(t)
		doc := `---
title: Example
stage: DESIGN
status: in-review
---

# Example

## Open Questions

1. **OQ-1: Which way?**

   <!-- vantage: question id=OQ-1 -->

   **Answer:**
   > _(empty — fill in when decided)_
`
		head := commitFile(t, dir, "docs/design/ex.md", doc)
		newHead, amended, err := SettleDesignAuditCandidate(ctx, DesignAuditCandidateInput{
			ItemID:   "item-design-ex",
			Seat:     "design",
			Worktree: dir,
			BaseSHA:  base,
			HeadSHA:  head,
			Git:      testGitRunner,
		})
		if err != nil {
			t.Fatalf("SettleDesignAuditCandidate: %v", err)
		}
		if !amended || newHead == head {
			t.Fatalf("expected amended commit, got amended=%v newHead=%s oldHead=%s", amended, newHead, head)
		}
		countOut, err := exec.Command("git", "-C", dir, "rev-list", "--count", base+".."+newHead).CombinedOutput()
		if err != nil {
			t.Fatalf("rev-list: %v\n%s", err, countOut)
		}
		if strings.TrimSpace(string(countOut)) != "1" {
			t.Fatalf("expected 1 commit in %s..%s, got %s", base, newHead, countOut)
		}
		raw, err := os.ReadFile(filepath.Join(dir, "docs/design/ex.md"))
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		if !strings.Contains(text, "design-audit:") || !strings.Contains(text, "OQ-1") {
			t.Fatalf("expected design-audit stamp in doc:\n%s", text)
		}
		if strings.Contains(text, "waiting-on-owner") {
			t.Fatalf("default waiting-on-owner must be omitted from YAML:\n%s", text)
		}
		unanswered, err := CandidateDesignUnanswered(ctx, dir, newHead, "docs/design/ex.md", nil, testGitRunner)
		if err != nil {
			t.Fatalf("CandidateDesignUnanswered: %v", err)
		}
		eval := vantage.EvaluateDesignAudit("docs/design/ex.md", raw, unanswered)
		if !eval.Fresh || eval.Status != vantage.DesignAuditStatusWaitingOnOwner {
			t.Fatalf("EvaluateDesignAudit = %+v, want Fresh=true Status=%q", eval, vantage.DesignAuditStatusWaitingOnOwner)
		}
	})

	t.Run("judge amendment bypasses repository pre-commit hooks", func(t *testing.T) {
		dir, base := initGitRepo(t)
		doc := `---
title: Hook isolated
stage: DESIGN
status: in-review
---

# Hook isolated

## Open Questions

1. **OQ-H1: Which way?**

   <!-- vantage: question id=OQ-H1 -->

   **Answer:**
   > _(empty — fill in when decided)_
`
		head := commitFile(t, dir, "docs/design/hook.md", doc)
		hook := filepath.Join(dir, ".git", "hooks", "pre-commit")
		if err := os.WriteFile(hook, []byte("#!/bin/sh\ntouch judge-hook-ran\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		_, amended, err := SettleDesignAuditCandidate(ctx, DesignAuditCandidateInput{
			ItemID: "item-design-hook", Seat: "design", Worktree: dir, BaseSHA: base, HeadSHA: head, Git: testGitRunner,
		})
		if err != nil || !amended {
			t.Fatalf("judge amendment crossed repository hook: amended=%v err=%v", amended, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "judge-hook-ran")); !os.IsNotExist(err) {
			t.Fatalf("repository pre-commit hook ran during judge amendment: %v", err)
		}
	})

	t.Run("stamps item-comment candidate and clears at zero unanswered OQs", func(t *testing.T) {
		dir, base := initGitRepo(t)
		docOpen := `---
title: Commented
stage: DESIGN
status: in-review
---

# Commented

## Open Questions

1. **OQ-C1: Confirm?**

   <!-- vantage: question id=OQ-C1 -->

   **Answer:**
   > _(empty — fill in when decided)_
`
		head1 := commitFile(t, dir, "docs/design/commented.md", docOpen)
		newHead1, amended1, err := SettleDesignAuditCandidate(ctx, DesignAuditCandidateInput{
			ItemID:   "item-comment-1",
			Seat:     "design",
			Worktree: dir,
			BaseSHA:  base,
			HeadSHA:  head1,
			Git:      testGitRunner,
		})
		if err != nil || !amended1 {
			t.Fatalf("item-comment stamp: amended=%v err=%v", amended1, err)
		}
		stampedRaw, err := os.ReadFile(filepath.Join(dir, "docs/design/commented.md"))
		if err != nil {
			t.Fatal(err)
		}
		docAnswered := strings.ReplaceAll(string(stampedRaw), `stage: DESIGN`, `stage: DECIDED`)
		docAnswered = strings.ReplaceAll(docAnswered, `status: in-review`, `status: accepted`)
		docAnswered = strings.ReplaceAll(docAnswered, `> _(empty — fill in when decided)_`, `Settled.`)
		head2 := commitFile(t, dir, "docs/design/commented.md", docAnswered)
		newHead2, amended2, err := SettleDesignAuditCandidate(ctx, DesignAuditCandidateInput{
			ItemID:   "item-comment-2",
			Seat:     "design",
			Worktree: dir,
			BaseSHA:  newHead1,
			HeadSHA:  head2,
			Git:      testGitRunner,
		})
		if err != nil || !amended2 || newHead2 == head2 {
			t.Fatalf("ClearDesignAudit: amended=%v newHead=%s head=%s err=%v", amended2, newHead2, head2, err)
		}
		clearedRaw, err := os.ReadFile(filepath.Join(dir, "docs/design/commented.md"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(clearedRaw), "design-audit:") {
			t.Fatalf("expected design-audit cleared at zero OQs:\n%s", clearedRaw)
		}
	})

	t.Run("plan-ready written only when eligible and explicitly requested", func(t *testing.T) {
		dir, base := initGitRepo(t)
		doc := `---
title: Plan Ready
stage: DESIGN
status: in-review
---

# Plan Ready

## Open Questions

1. **OQ-P1: Which option?**

   <!-- vantage: question id=OQ-P1 -->

   **Answer:**
   > _(empty — fill in when decided)_
`
		head := commitFile(t, dir, "docs/design/pr.md", doc)
		_, amended, err := SettleDesignAuditCandidate(ctx, DesignAuditCandidateInput{
			ItemID:             "item-design-pr",
			Seat:               "design",
			Worktree:           dir,
			BaseSHA:            base,
			HeadSHA:            head,
			PlanReadyRequested: true,
			Git:                testGitRunner,
		})
		if err != nil || !amended {
			t.Fatalf("SettleDesignAuditCandidate plan-ready: amended=%v err=%v", amended, err)
		}
		raw, _ := os.ReadFile(filepath.Join(dir, "docs/design/pr.md"))
		if !strings.Contains(string(raw), "status: plan-ready") {
			t.Fatalf("expected status: plan-ready when eligible and requested:\n%s", raw)
		}

		// PROVISIONAL is ineligible for plan-ready even when requested.
		dirProv, baseProv := initGitRepo(t)
		provDoc := strings.ReplaceAll(doc, "stage: DESIGN", "stage: PROVISIONAL")
		headProv := commitFile(t, dirProv, "docs/design/prov.md", provDoc)
		_, amendedProv, err := SettleDesignAuditCandidate(ctx, DesignAuditCandidateInput{
			ItemID:             "item-design-prov",
			Seat:               "design",
			Worktree:           dirProv,
			BaseSHA:            baseProv,
			HeadSHA:            headProv,
			PlanReadyRequested: true,
			Git:                testGitRunner,
		})
		if err != nil || !amendedProv {
			t.Fatalf("SettleDesignAuditCandidate provisional: amended=%v err=%v", amendedProv, err)
		}
		rawProv, _ := os.ReadFile(filepath.Join(dirProv, "docs/design/prov.md"))
		if strings.Contains(string(rawProv), "plan-ready") {
			t.Fatalf("PROVISIONAL doc must not receive status: plan-ready:\n%s", rawProv)
		}

		// Touching <doc>-plan.md at DECIDED makes plan-ready ineligible.
		dirPlan, basePlan := initGitRepo(t)
		if err := os.MkdirAll(filepath.Join(dirPlan, "docs/design"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dirPlan, "docs/design/cp.md"), []byte(doc), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dirPlan, "docs/design/cp-plan.md"), []byte("---\nstage: DECIDED\n---\n# Plan\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("git", "-C", dirPlan, "add", "docs/design/cp.md", "docs/design/cp-plan.md").CombinedOutput(); err != nil {
			t.Fatalf("git add: %v\n%s", err, out)
		}
		if out, err := exec.Command("git", "-C", dirPlan, "commit", "-m", "doc and decided plan").CombinedOutput(); err != nil {
			t.Fatalf("git commit: %v\n%s", err, out)
		}
		headPlanOut, _ := exec.Command("git", "-C", dirPlan, "rev-parse", "HEAD").Output()
		headPlan := strings.TrimSpace(string(headPlanOut))
		_, amendedPlan, err := SettleDesignAuditCandidate(ctx, DesignAuditCandidateInput{
			ItemID:             "item-design-cp",
			Seat:               "design",
			Worktree:           dirPlan,
			BaseSHA:            basePlan,
			HeadSHA:            headPlan,
			PlanReadyRequested: true,
			Git:                testGitRunner,
		})
		if err != nil || !amendedPlan {
			t.Fatalf("SettleDesignAuditCandidate with DECIDED plan: amended=%v err=%v", amendedPlan, err)
		}
		rawCP, _ := os.ReadFile(filepath.Join(dirPlan, "docs/design/cp.md"))
		if strings.Contains(string(rawCP), "plan-ready") {
			t.Fatalf("doc with DECIDED companion plan touched must not receive status: plan-ready:\n%s", rawCP)
		}
	})
}

func TestObstacleCitesOpenOQ(t *testing.T) {
	qs := []vantage.Question{{ID: "OQ-1", State: "open", SourceDoc: "docs/design/foo.md"}}
	if !ObstacleCitesOpenOQ("docs/design/foo.md", "docs/design/foo.md#OQ-1", qs) {
		t.Fatal("expected doc#OQ-1 citation to match")
	}
	if !ObstacleCitesOpenOQ("docs/design/foo.md", "Need ruling on OQ-1 before proceeding.", qs) {
		t.Fatal("expected bare OQ-1 token to match")
	}
	if ObstacleCitesOpenOQ("docs/design/foo.md", "Need ruling on OQ-10 before proceeding.", qs) {
		t.Fatal("OQ-10 must not match OQ-1")
	}
	if ObstacleCitesOpenOQ("docs/design/foo.md", "Unrelated owner question.", qs) {
		t.Fatal("unrelated question must not match")
	}
}

func TestStampDesignAuditFile(t *testing.T) {
	dir := t.TempDir()
	docPath := "docs/design/stamp-file.md"
	if err := os.MkdirAll(filepath.Join(dir, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	qs := []vantage.Question{{ID: "OQ-1", State: "open", SourceDoc: docPath}}

	// Non-frontmatter doc returns (false, nil).
	changed, err := StampDesignAuditFile(dir, docPath, []byte("# No Frontmatter\n"), qs)
	if err != nil || changed {
		t.Fatalf("no-frontmatter: changed=%v err=%v, want false, nil", changed, err)
	}

	// Empty unanswered returns (false, nil).
	raw := []byte("---\ntitle: Stamp File\nstage: DESIGN\nstatus: in-review\n---\n\n# Stamp File\n")
	changed, err = StampDesignAuditFile(dir, docPath, raw, nil)
	if err != nil || changed {
		t.Fatalf("empty-unanswered: changed=%v err=%v, want false, nil", changed, err)
	}

	// Valid open-role doc with unanswered OQ is stamped and written to disk.
	changed, err = StampDesignAuditFile(dir, docPath, raw, qs)
	if err != nil || !changed {
		t.Fatalf("stamp: changed=%v err=%v, want true, nil", changed, err)
	}
	onDisk, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(docPath)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(onDisk), "design-audit:") || !strings.Contains(string(onDisk), "OQ-1") {
		t.Fatalf("expected design-audit stamp on disk:\n%s", onDisk)
	}

	// Re-stamping identical state is a no-op.
	changed, err = StampDesignAuditFile(dir, docPath, onDisk, qs)
	if err != nil || changed {
		t.Fatalf("idempotent re-stamp: changed=%v err=%v, want false, nil", changed, err)
	}
}

func TestCandidateDesignUnansweredReadsHeadSHA(t *testing.T) {
	ctx := context.Background()
	dir, _ := initGitRepo(t)
	docPath := "docs/design/head-only.md"
	docWithOQ := `---
title: Head Only
stage: DESIGN
status: in-review
---

# Head Only

## Open Questions

1. **OQ-H1: Which way?**

   <!-- vantage: question id=OQ-H1 -->

   **Answer:**
   > _(empty — fill in when decided)_
`
	head := commitFile(t, dir, docPath, docWithOQ)

	// Overwrite on disk with an answered version (uncommitted) and verify headSHA is used.
	docAnswered := strings.ReplaceAll(docWithOQ, `> _(empty — fill in when decided)_`, `Settled.`)
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(docPath)), []byte(docAnswered), 0o644); err != nil {
		t.Fatal(err)
	}
	qs, err := CandidateDesignUnanswered(ctx, dir, head, docPath, nil, testGitRunner)
	if err != nil {
		t.Fatalf("CandidateDesignUnanswered(headSHA): %v", err)
	}
	if len(qs) != 1 || qs[0].ID != "OQ-H1" {
		t.Fatalf("expected OQ-H1 from headSHA despite disk edit, got %+v", qs)
	}

	// Remove from disk entirely; headSHA still has it.
	if err := os.Remove(filepath.Join(dir, filepath.FromSlash(docPath))); err != nil {
		t.Fatal(err)
	}
	qs, err = CandidateDesignUnanswered(ctx, dir, head, docPath, nil, testGitRunner)
	if err != nil {
		t.Fatalf("CandidateDesignUnanswered(headSHA, missing on disk): %v", err)
	}
	if len(qs) != 1 || qs[0].ID != "OQ-H1" {
		t.Fatalf("expected OQ-H1 from headSHA when absent on disk, got %+v", qs)
	}

	// Absent in headSHA returns nil, nil even if present on disk.
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash("docs/design/disk-only.md")), []byte(docWithOQ), 0o644); err != nil {
		t.Fatal(err)
	}
	qs, err = CandidateDesignUnanswered(ctx, dir, head, "docs/design/disk-only.md", nil, testGitRunner)
	if err != nil {
		t.Fatalf("CandidateDesignUnanswered(absent in headSHA): %v", err)
	}
	if len(qs) != 0 {
		t.Fatalf("expected 0 questions for file absent in headSHA, got %+v", qs)
	}
}
