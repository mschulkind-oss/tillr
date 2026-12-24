package docquestions

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestReadTreeDefaultStagesWithoutVantageToml(t *testing.T) {
	root := t.TempDir()
	docDir := filepath.Join(root, "docs", "design")
	if err := os.MkdirAll(docDir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("docs/design/sketch.md", "---\nstage: SKETCH\nstatus: draft\n---\n# Sketch\n")
	write("docs/design/decided.md", "---\nstage: DECIDED\nstatus: accepted\ndepends-on:\n  - ./sketch.md#OQ-S1\n---\n# Decided\n")
	write("docs/design/built.md", "---\nstage: BUILT\nstatus: accepted\n---\n# Built\n")
	write("docs/design/graduated.md", "---\nstage: GRADUATED\nstatus: accepted\n---\n# Graduated\n")

	idx := ReadTree(root)
	if err := idx.Err(); err != nil {
		t.Fatalf("ReadTree: %v", err)
	}
	cases := []struct {
		path string
		role string
		done bool
	}{
		{"docs/design/sketch.md", StageRoleOpen, false},
		{"docs/design/decided.md", StageRoleReady, false},
		{"docs/design/built.md", StageRoleBuilt, false},
		{"docs/design/graduated.md", StageRoleDone, true},
	}
	for _, tc := range cases {
		role, err := idx.StageRole(tc.path)
		if err != nil || role != tc.role {
			t.Fatalf("%s StageRole = %q, %v; want %q", tc.path, role, err, tc.role)
		}
		done, err := idx.Done(tc.path)
		if err != nil || done != tc.done {
			t.Fatalf("%s Done = %v, %v; want %v", tc.path, done, err, tc.done)
		}
	}
	deps, err := idx.DependsOn("docs/design/decided.md")
	if err != nil || len(deps) != 1 || deps[0].Target != "docs/design/sketch.md" || deps[0].Fragment != "OQ-S1" {
		t.Fatalf("DependsOn = %+v, %v", deps, err)
	}
}

func TestReadTreeCustomVantageTomlStagesAndExcludes(t *testing.T) {
	root := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".vantage.toml", "[planning]\nexclude = [\"scratch/**\"]\n\n[planning.stages]\nIDEA = \"open\"\nSHIPPED = \"done\"\n")
	write("docs/a.md", "---\nstage: IDEA\nstatus: draft\n---\n# A\n")
	write("docs/b.md", "---\nstage: SHIPPED\nstatus: accepted\n---\n# B\n")
	write("scratch/c.md", "---\nstage: IDEA\n---\n# Scratch\n")

	idx := ReadTree(root)
	if role, err := idx.StageRole("docs/a.md"); err != nil || role != StageRoleOpen {
		t.Fatalf("docs/a.md role = %q, %v", role, err)
	}
	if done, err := idx.Done("docs/b.md"); err != nil || !done {
		t.Fatalf("docs/b.md done = %v, %v", done, err)
	}
	docs, err := idx.Documents()
	if err != nil || len(docs) != 2 {
		t.Fatalf("expected 2 docs (scratch excluded), got %d (%v)", len(docs), err)
	}
}

func TestParseDocumentQuestionsLedgerAndAnswerBlocks(t *testing.T) {
	content := `---
title: Test Doc
stage: DESIGN
status: in-review
depends-on:
  - ./upstream.md#OQ-UP1
---
# Test Doc

## Decision Ledger

| ID | Ruling | Date |
| :--- | :--- | :--- |
| <a id="OQ-D1"></a>[` + "`OQ-D1`" + `](#OQ-D1) | Settled A | 2026-12-01 |
| OQ-D2 | Settled B | 2026-12-01 |

## Open Questions

1. 💬 **OQ-1: Numbered without directive?**

   _Leaning:_ Option A.

   **Answer:**
   > _(empty — fill in when decided)_

- 💬 **OQ-2: Bulleted with directive and filled answer?**

  <!-- vantage: question id=OQ-2 leaning="Option B" -->

  **Answer:**
  Use Option B.

3. 🔒 **OQ-3: Blocked question?**

   <!-- vantage: question id=OQ-3 blocked-on="owner-ready" -->

4. ✅ **OQ-4: Checkmark answered?**
`
	doc := ParseDocument("docs/design/test.md", []byte(content), nil)
	if doc.Stage != "DESIGN" || doc.Status != "in-review" || doc.StageRole != StageRoleOpen {
		t.Fatalf("frontmatter = %+v", doc)
	}
	if !reflect.DeepEqual(doc.LedgerIDs, []string{"OQ-D1", "OQ-D2"}) {
		t.Fatalf("LedgerIDs = %v", doc.LedgerIDs)
	}
	if len(doc.Questions) != 4 {
		t.Fatalf("got %d questions, want 4: %+v", len(doc.Questions), doc.Questions)
	}
	q1, q2, q3, q4 := doc.Questions[0], doc.Questions[1], doc.Questions[2], doc.Questions[3]
	if q1.ID != "OQ-1" || q1.State != "open" || q1.Leaning != "Option A." {
		t.Fatalf("q1 = %+v", q1)
	}
	if q2.ID != "OQ-2" || q2.State != QuestionAnswered || q2.Leaning != "Option B" {
		t.Fatalf("q2 = %+v", q2)
	}
	if q3.ID != "OQ-3" || q3.State != "blocked" || !reflect.DeepEqual(q3.BlockedOn, Blockers{{Kind: BlockerKindExternal, Name: "owner-ready"}}) {
		t.Fatalf("q3 = %+v", q3)
	}
	if q4.ID != "OQ-4" || q4.State != QuestionAnswered {
		t.Fatalf("q4 = %+v", q4)
	}
}

func TestParityWithVantageCheckIndexOnRepository(t *testing.T) {
	if _, err := exec.LookPath("uvx"); err != nil {
		t.Skip("uvx not available; skipping vantage-check parity test")
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("uvx", "vantage-check@0.10.0", "index", "--format", "json")
	cmd.Dir = repoRoot
	raw, err := cmd.Output()
	if err != nil {
		t.Skipf("uvx vantage-check unavailable: %v", err)
	}
	ref := ParseIndexJSON(raw, "uvx vantage-check index --format json")
	if err := ref.Err(); err != nil {
		t.Fatalf("ParseIndexJSON: %v", err)
	}
	got := ReadTree(repoRoot)
	if err := got.Err(); err != nil {
		t.Fatalf("ReadTree: %v", err)
	}

	refDocs, err := ref.Documents()
	if err != nil {
		t.Fatal(err)
	}
	for _, rd := range refDocs {
		gotRole, err := got.StageRole(rd.Path)
		if err != nil {
			t.Fatalf("%s StageRole err: %v", rd.Path, err)
		}
		refRole, _ := ref.StageRole(rd.Path)
		if gotRole != refRole {
			t.Errorf("%s StageRole = %q, vantage-check = %q", rd.Path, gotRole, refRole)
		}
		gotStatus, _ := got.Status(rd.Path)
		if rd.Status != "" && gotStatus != rd.Status {
			t.Errorf("%s Status = %q, vantage-check = %q", rd.Path, gotStatus, rd.Status)
		}
		gotLedger, _ := got.LedgerIDs(rd.Path)
		if len(rd.LedgerIDs) > 0 && !reflect.DeepEqual(gotLedger, rd.LedgerIDs) {
			t.Errorf("%s LedgerIDs = %v, vantage-check = %v", rd.Path, gotLedger, rd.LedgerIDs)
		}
		gotUnanswered, _ := got.DesignUnansweredQuestions(rd.Path)
		refUnanswered, _ := ref.DesignUnansweredQuestions(rd.Path)
		gotIDs := make([]string, len(gotUnanswered))
		for i, q := range gotUnanswered {
			gotIDs[i] = q.ID
		}
		refIDs := make([]string, len(refUnanswered))
		for i, q := range refUnanswered {
			refIDs[i] = q.ID
		}
		gotIDSet := make(map[string]bool, len(gotIDs))
		for _, id := range gotIDs {
			gotIDSet[id] = true
		}
		for _, id := range refIDs {
			if !gotIDSet[id] {
				t.Errorf("%s DesignUnansweredQuestions IDs = %v, vantage-check = %v", rd.Path, gotIDs, refIDs)
				break
			}
		}
		var rawJSON map[string]any
		_ = json.Unmarshal(raw, &rawJSON)
	}
}

func TestDesignAuditCRLFAndFixedPointIdempotency(t *testing.T) {
	lfDoc := "---\ntitle: \"Example\"\nstage: DESIGN\nstatus: in-review\nvantage:\n  status-chip: true\n---\n\n# Example\n\n## Open Questions\n\n1. 💬 **OQ-2: Second?**\n\n   <!-- vantage: question id=OQ-2 -->\n\n2. 💬 **OQ-1: First?**\n\n   <!-- vantage: question id=OQ-1 -->\n"
	crlfDoc := strings.ReplaceAll(lfDoc, "\n", "\r\n")

	shaLF := CanonicalDesignAuditSHA256([]byte(lfDoc))
	shaCRLF := CanonicalDesignAuditSHA256([]byte(crlfDoc))
	if shaLF != shaCRLF {
		t.Fatalf("CRLF SHA mismatch: LF=%s CRLF=%s", shaLF, shaCRLF)
	}
	if len(shaLF) != 64 {
		t.Fatalf("expected 64-char hex SHA, got %q", shaLF)
	}

	qs := []Question{
		{ID: "OQ-2", State: "open", SourceDoc: "docs/design/example.md"},
		{ID: "OQ-1", State: "open", SourceDoc: "docs/design/example.md"},
		{ID: "OQ-1", State: "open", SourceDoc: "docs/design/example.md"},
	}

	stamped1, err := StampDesignAudit("docs/design/example.md", []byte(lfDoc), qs, "")
	if err != nil {
		t.Fatalf("StampDesignAudit: %v", err)
	}
	if CanonicalDesignAuditSHA256(stamped1) != shaLF {
		t.Fatalf("stamped SHA changed: got %s want %s", CanonicalDesignAuditSHA256(stamped1), shaLF)
	}
	if strings.Contains(string(stamped1), "  design-audit:") {
		t.Fatalf("design-audit must be top-level, never indented under vantage:\n%s", stamped1)
	}

	// Fixed-point idempotency: stamping again produces identical bytes.
	stamped2, err := StampDesignAudit("docs/design/example.md", stamped1, qs, "")
	if err != nil {
		t.Fatalf("second StampDesignAudit: %v", err)
	}
	if !bytes.Equal(stamped1, stamped2) {
		t.Fatalf("StampDesignAudit not idempotent:\n--- 1 ---\n%s\n--- 2 ---\n%s", stamped1, stamped2)
	}

	// Reformatting design-audit (flow list, explicit status, CRLF) keeps canonical SHA and Fresh: true.
	reformatted := strings.ReplaceAll(lfDoc, "---\n\n# Example", "design-audit:\n  status: waiting-on-owner\n  open-oqs: [OQ-2, OQ-1]\n  content-sha256: "+shaLF+"\n---\n\n# Example")
	reformattedCRLF := strings.ReplaceAll(reformatted, "\n", "\r\n")
	if got := CanonicalDesignAuditSHA256([]byte(reformattedCRLF)); got != shaLF {
		t.Fatalf("reformatted CRLF SHA = %s, want %s", got, shaLF)
	}
	eval := EvaluateDesignAudit("docs/design/example.md", []byte(reformattedCRLF), qs)
	if !eval.Present || !eval.Fresh || eval.Status != DesignAuditStatusWaitingOnOwner {
		t.Fatalf("EvaluateDesignAudit(reformattedCRLF) = %+v", eval)
	}
	if !reflect.DeepEqual(eval.OpenKeys, []string{"OQ-1", "OQ-2"}) {
		t.Fatalf("OpenKeys = %v, want [OQ-1 OQ-2]", eval.OpenKeys)
	}

	// ClearDesignAudit restores the original LF document and is idempotent.
	cleared, err := ClearDesignAudit(stamped1)
	if err != nil {
		t.Fatalf("ClearDesignAudit: %v", err)
	}
	if string(cleared) != lfDoc {
		t.Fatalf("ClearDesignAudit mismatch:\ngot:\n%s\nwant:\n%s", cleared, lfDoc)
	}
	cleared2, err := ClearDesignAudit(cleared)
	if err != nil || !bytes.Equal(cleared, cleared2) {
		t.Fatalf("ClearDesignAudit second call = %q, %v", cleared2, err)
	}
}

func TestDesignAuditEvaluateCasesAndMalformedStamps(t *testing.T) {
	base := "---\ntitle: \"Audit Cases\"\nstage: DESIGN\nstatus: in-review\n---\n\n# Body\n"
	sha := CanonicalDesignAuditSHA256([]byte(base))
	qs := []Question{{ID: "OQ-1", State: "open", SourceDoc: "docs/design/a.md"}}

	cases := []struct {
		name        string
		doc         string
		live        []Question
		wantPresent bool
		wantFresh   bool
		wantReason  string
		wantStatus  string
	}{
		{
			name:        "missing stamp",
			doc:         base,
			live:        qs,
			wantPresent: false,
			wantFresh:   false,
			wantReason:  "missing-or-invalid",
		},
		{
			name:        "design-audit nested under vantage is ignored",
			doc:         "---\nstage: DESIGN\nvantage:\n  design-audit:\n    content-sha256: \"" + sha + "\"\n    open-oqs:\n      - OQ-1\n---\n\n# Body\n",
			live:        qs,
			wantPresent: false,
			wantFresh:   false,
			wantReason:  "missing-or-invalid",
		},
		{
			name:        "empty open-oqs flow list",
			doc:         "---\ntitle: \"Audit Cases\"\nstage: DESIGN\nstatus: in-review\ndesign-audit:\n  content-sha256: \"" + sha + "\"\n  open-oqs: []\n---\n\n# Body\n",
			live:        qs,
			wantPresent: true,
			wantFresh:   false,
			wantReason:  "missing-or-invalid",
		},
		{
			name:        "invalid hex sha256",
			doc:         "---\ntitle: \"Audit Cases\"\nstage: DESIGN\nstatus: in-review\ndesign-audit:\n  content-sha256: \"not-a-sha\"\n  open-oqs:\n    - OQ-1\n---\n\n# Body\n",
			live:        qs,
			wantPresent: true,
			wantFresh:   false,
			wantReason:  "missing-or-invalid",
		},
		{
			name:        "unknown status",
			doc:         "---\ntitle: \"Audit Cases\"\nstage: DESIGN\nstatus: in-review\ndesign-audit:\n  content-sha256: \"" + sha + "\"\n  open-oqs:\n    - OQ-1\n  status: bogus\n---\n\n# Body\n",
			live:        qs,
			wantPresent: true,
			wantFresh:   false,
			wantReason:  "missing-or-invalid",
		},
		{
			name:        "scalar design-audit",
			doc:         "---\ntitle: \"Audit Cases\"\nstage: DESIGN\ndesign-audit: bad\n---\n\n# Body\n",
			live:        qs,
			wantPresent: true,
			wantFresh:   false,
			wantReason:  "missing-or-invalid",
		},
		{
			name:        "content changed",
			doc:         "---\ntitle: \"Audit Cases\"\nstage: DESIGN\nstatus: in-review\ndesign-audit:\n  content-sha256: \"" + sha + "\"\n  open-oqs:\n    - OQ-1\n---\n\n# Body edited\n",
			live:        qs,
			wantPresent: true,
			wantFresh:   false,
			wantReason:  "content-changed",
			wantStatus:  DesignAuditStatusWaitingOnOwner,
		},
		{
			name:        "open-oqs changed",
			doc:         "---\ntitle: \"Audit Cases\"\nstage: DESIGN\nstatus: in-review\ndesign-audit:\n  content-sha256: \"" + sha + "\"\n  open-oqs:\n    - OQ-1\n    - OQ-2\n---\n\n# Body\n",
			live:        qs,
			wantPresent: true,
			wantFresh:   false,
			wantReason:  "open-oqs-changed",
			wantStatus:  DesignAuditStatusWaitingOnOwner,
		},
		{
			name:        "live zero-OQ overrides fresh stamp",
			doc:         "---\ntitle: \"Audit Cases\"\nstage: DESIGN\nstatus: in-review\ndesign-audit:\n  content-sha256: \"" + sha + "\"\n  open-oqs:\n    - OQ-1\n---\n\n# Body\n",
			live:        nil,
			wantPresent: true,
			wantFresh:   false,
			wantReason:  "no-open-oqs",
		},
		{
			name:        "fresh plan-ready stamp",
			doc:         "---\ntitle: \"Audit Cases\"\nstage: DESIGN\nstatus: in-review\ndesign-audit:\n  content-sha256: \"" + sha + "\"\n  open-oqs:\n    - OQ-1\n  status: plan-ready\n---\n\n# Body\n",
			live:        qs,
			wantPresent: true,
			wantFresh:   true,
			wantStatus:  DesignAuditStatusPlanReady,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateDesignAudit("docs/design/a.md", []byte(tc.doc), tc.live)
			if got.Present != tc.wantPresent || got.Fresh != tc.wantFresh || got.Reason != tc.wantReason || got.Status != tc.wantStatus {
				t.Fatalf("got %+v; want present=%v fresh=%v reason=%q status=%q",
					got, tc.wantPresent, tc.wantFresh, tc.wantReason, tc.wantStatus)
			}
		})
	}
}

func TestDesignAuditDependsOnCanonicalizationAndFrontmatterFreeRefusal(t *testing.T) {
	root := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	write("docs/design/upstream.md", "---\nstage: DESIGN\n---\n# Upstream\n\n## Open Questions\n\n1. 💬 **OQ-UP1: Upstream question?**\n   <!-- vantage: question id=OQ-UP1 -->\n")
	childDoc := "---\nstage: DESIGN\nstatus: in-review\ndepends-on:\n  - ./upstream.md#OQ-UP1\n---\n# Child\n\n## Open Questions\n\n1. 💬 **OQ-C1: Child question?**\n   <!-- vantage: question id=OQ-C1 -->\n"
	write("docs/design/child.md", childDoc)

	idx := ReadTree(root)
	if err := idx.Err(); err != nil {
		t.Fatalf("ReadTree: %v", err)
	}
	live, err := idx.DesignUnansweredQuestions("docs/design/child.md")
	if err != nil {
		t.Fatalf("DesignUnansweredQuestions: %v", err)
	}
	if len(live) != 2 {
		t.Fatalf("got %d unanswered, want 2: %+v", len(live), live)
	}
	keys := CanonicalDesignAuditKeys("docs/design/child.md", live)
	wantKeys := []string{"OQ-C1", "docs/design/upstream.md#OQ-UP1"}
	if !reflect.DeepEqual(keys, wantKeys) {
		t.Fatalf("CanonicalDesignAuditKeys = %v, want %v", keys, wantKeys)
	}

	stamped, err := StampDesignAudit("docs/design/child.md", []byte(childDoc), live, "")
	if err != nil {
		t.Fatalf("StampDesignAudit: %v", err)
	}
	eval := EvaluateDesignAudit("docs/design/child.md", stamped, live)
	if !eval.Present || !eval.Fresh || !reflect.DeepEqual(eval.OpenKeys, wantKeys) {
		t.Fatalf("EvaluateDesignAudit = %+v, want Fresh with %v", eval, wantKeys)
	}

	// Frontmatter-free document: EvaluateDesignAudit returns Present: false, Fresh: false;
	// StampDesignAudit refuses with an explicit error; ClearDesignAudit is a no-op.
	plain := []byte("# Plain Design\n\n## Open Questions\n\n1. 💬 **OQ-P1: Plain?**\n")
	plainEval := EvaluateDesignAudit("docs/design/plain.md", plain, []Question{{ID: "OQ-P1", State: "open"}})
	if plainEval.Present || plainEval.Fresh {
		t.Fatalf("plain EvaluateDesignAudit = %+v, want Present: false, Fresh: false", plainEval)
	}
	if _, err := StampDesignAudit("docs/design/plain.md", plain, []Question{{ID: "OQ-P1", State: "open"}}, ""); err == nil {
		t.Fatal("StampDesignAudit on frontmatter-free doc should fail")
	}
	if cleared, err := ClearDesignAudit(plain); err != nil || !bytes.Equal(cleared, plain) {
		t.Fatalf("ClearDesignAudit on plain doc = %q, %v", cleared, err)
	}
}

func TestPlanningActionsFrontmatterParsing(t *testing.T) {
	doc := ParseDocument("docs/reference/guide.md", []byte("---\ntitle: \"Guide\"\nstage: DESIGN\nstatus: accepted\nplanning-actions: none\ndesign-audit:\n  status: plan-ready\n---\n# Guide\n"), nil)
	if doc.PlanningActions != "none" {
		t.Fatalf("PlanningActions = %q, want \"none\"", doc.PlanningActions)
	}
	if doc.Status != "accepted" {
		t.Fatalf("Status = %q, want \"accepted\" (nested design-audit.status must not clobber)", doc.Status)
	}
	idx := NewIndex(nil, []DocumentInfo{doc})
	got, err := idx.PlanningActions("docs/reference/guide.md")
	if err != nil || got != "none" {
		t.Fatalf("Index.PlanningActions = %q, %v; want \"none\"", got, err)
	}
}

func TestDesignAuditVantageCheckStrictCompatibility(t *testing.T) {
	if _, err := exec.LookPath("uvx"); err != nil {
		t.Skip("uvx not available; skipping vantage-check strict compatibility test")
	}
	root := t.TempDir()
	docPath := filepath.Join(root, "docs", "design", "strict.md")
	if err := os.MkdirAll(filepath.Dir(docPath), 0o755); err != nil {
		t.Fatal(err)
	}
	raw := "---\ntitle: \"Strict check\"\nstatus: in-review\nstage: DESIGN\nvantage:\n  status-chip: true\n---\n\n# Strict check\n\n## Open Questions\n\n1. 💬 **OQ-1: Strict question?**\n\n   <!-- vantage: question id=OQ-1 -->\n\n   **Answer:**\n   > _(empty)_\n"
	stamped, err := StampDesignAudit("docs/design/strict.md", []byte(raw), []Question{{ID: "OQ-1", State: "open", SourceDoc: "docs/design/strict.md"}}, DesignAuditStatusPlanReady)
	if err != nil {
		t.Fatalf("StampDesignAudit: %v", err)
	}
	if err := os.WriteFile(docPath, stamped, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("uvx", "vantage-check", "check", "--strict", ".")
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("uvx vantage-check check --strict failed: %v\n%s", err, out)
	}
}
