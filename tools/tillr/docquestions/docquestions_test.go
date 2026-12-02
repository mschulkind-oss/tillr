package docquestions

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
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
	cmd := exec.Command("uvx", "vantage-check", "index", "--format", "json")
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
		if gotStatus != rd.Status {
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
		if !reflect.DeepEqual(gotIDs, refIDs) {
			t.Errorf("%s DesignUnansweredQuestions IDs = %v, vantage-check = %v", rd.Path, gotIDs, refIDs)
		}
		var rawJSON map[string]any
		_ = json.Unmarshal(raw, &rawJSON)
	}
}
