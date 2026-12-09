package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runProvenanceDecl(t *testing.T, repoDir, base, head string) (int, string, string) {
	t.Helper()
	root, _ := loadTestContext(t)
	raw, err := os.ReadFile(filepath.Join(root, "tools", "gate", "checks", "provenance.json"))
	if err != nil {
		t.Fatal(err)
	}
	var decl struct {
		Command []string `json:"command"`
		Tools   []string `json:"tools"`
	}
	if err := json.Unmarshal(raw, &decl); err != nil {
		t.Fatal(err)
	}
	if len(decl.Command) < 2 {
		t.Fatalf("unexpected provenance command: %v", decl.Command)
	}
	for _, arg := range decl.Command {
		if strings.Contains(arg, "repo-gate") {
			t.Fatalf("provenance command must not invoke repo-gate: %v", decl.Command)
		}
	}
	for _, tool := range decl.Tools {
		if tool == "go" {
			t.Fatalf("provenance tools must not require go: %v", decl.Tools)
		}
	}

	args := append([]string{}, decl.Command...)
	// Resolve relative script path from the repository root so temp-repo tests run the checkout's script.
	if args[0] == "sh" && len(args) >= 2 && !filepath.IsAbs(args[1]) && args[1] != "-c" {
		args[1] = filepath.Join(root, filepath.FromSlash(args[1]))
	}
	args = append(args, base, head)
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = repoDir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("run provenance decl: %v", err)
		}
	}
	return code, stdout.String(), stderr.String()
}

func TestProvenanceDeclMatchesAllRules(t *testing.T) {
	t.Parallel()

	t.Run("ledger rows", func(t *testing.T) {
		t.Parallel()
		f := newChangeFixture(t, true)
		base := f.provenanceDoc(provenanceLedgerHead)
		for _, tc := range []struct {
			name string
			row  string
			rc   int
		}{
			{"quoted and dated", "| OQ-1 | **Owner ruling:** yes. *\"Yes, do it.\"* | 2026-11-20 |\n", 0},
			{"unquoted", "| OQ-1 | **Owner ruling:** yes. | 2026-11-20 |\n", 1},
			{"undated", "| OQ-1 | **Owner ruling:** yes. *\"Yes.\"* | |\n", 1},
			{"curly quotes", "| OQ-1 | The owner ruled: “Yes.” | 2026-11-20 |\n", 0},
			{"ruled without quote", "| OQ-1 | The owner ruled yes | 2026-11-20 |\n", 1},
			{"designer decision", "| D-1 | Designer's decision: the owner may overturn it. | 2026-11-20 |\n", 0},
			{"awaits owner", "| D-2 | Awaits owner. | 2026-11-20 |\n", 0},
			{"withdrawn", "| OQ-1 | Withdrawn. | 2026-11-20 |\n", 0},
			{"operator request", "| D-3 | Operator request: ruled out by the build. | 2026-11-20 |\n", 0},
			{"explicit owner ruling beats mark", "| OQ-1 | Owner ruling, superseded. | 2026-11-20 |\n", 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f.provenanceDoc(provenanceLedgerHead + tc.row)
				code, out, errOut := runProvenanceDecl(t, f.repo, base, "HEAD")
				if code != tc.rc {
					t.Fatalf("code=%d want %d out=%s err=%s", code, tc.rc, out, errOut)
				}
				if tc.rc == 1 && !strings.Contains(out, "docs/tillr/fixture.md:7:") {
					t.Fatalf("finding lacks path:line: %s", out)
				}
			})
		}
	})

	t.Run("fenced and unchanged", func(t *testing.T) {
		t.Parallel()
		f := newChangeFixture(t, true)
		bad := "| OQ-1 | **Owner ruling:** yes. | 2026-11-20 |\n"
		f.provenanceDoc(provenanceLedgerHead + bad)
		base := f.git("rev-parse", "HEAD")
		f.provenanceDoc(provenanceLedgerHead + bad + "\nMore prose.\n\n```\n" + bad + "```\n")
		if code, out, errOut := runProvenanceDecl(t, f.repo, base, "HEAD"); code != 0 {
			t.Fatalf("unchanged and fenced: code=%d out=%s err=%s", code, out, errOut)
		}
		f.provenanceDoc("# Fixture\n\n```\n## Decision Ledger\n" + bad + "```\n")
		if code, out, errOut := runProvenanceDecl(t, f.repo, base, "HEAD"); code != 0 {
			t.Fatalf("fenced ledger: code=%d out=%s err=%s", code, out, errOut)
		}
	})

	t.Run("outside docs ignored", func(t *testing.T) {
		t.Parallel()
		f := newChangeFixture(t, true)
		base := f.git("rev-parse", "HEAD")
		if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte(provenanceLedgerHead+"| OQ-1 | **Owner ruling:** yes. | |\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		f.commit()
		if code, out, errOut := runProvenanceDecl(t, f.repo, base, "HEAD"); code != 0 {
			t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
		}
	})

	t.Run("question closure", func(t *testing.T) {
		t.Parallel()
		ledger := func(rows string) string {
			return "\n## Decision Ledger\n\n| ID | Ruling | Date |\n| :--- | :--- | :--- |\n" + rows
		}
		removeA := strings.Replace(provenanceQuestionDoc, "1. **OQ-A: First?**\n\n   <!-- vantage: question id=OQ-A leaning=\"A\" -->\n\n   **Answer:**\n\n   > _(empty — fill in when decided)_\n\n", "", 1)
		answeredInline := func(answer string) string {
			return strings.Replace(provenanceQuestionDoc, "   **Answer:**\n\n   > _(empty — fill in when decided)_\n\n2.", "   **Answer:**\n\n   > "+answer+"\n\n2.", 1)
		}
		for _, tc := range []struct {
			name string
			head string
			rc   int
		}{
			{"removed, quoted and dated row", removeA + ledger("| OQ-A | Owner ruling: *\"Yes.\"* | 2026-11-20 |\n"), 0},
			{"removed, no row", removeA + ledger(""), 1},
			{"removed, row without date", removeA + ledger("| OQ-A | Owner ruling: *\"Yes.\"* | |\n"), 1},
			{"removed, withdrawn row", removeA + ledger("| OQ-A | Withdrawn: no longer asked. | 2026-11-20 |\n"), 0},
			{"removed, superseded row", removeA + ledger("| OQ-A | Superseded by D-9. | |\n"), 0},
			{"removed, withdrawn but claims owner ruling", removeA + ledger("| OQ-A | Owner ruling, withdrawn. | |\n"), 1},
			{"removed, other id's row does not count", removeA + ledger("| OQ-AB | Owner ruling: *\"Yes.\"* | 2026-11-20 |\n"), 1},
			{"answered inline, quoted and dated", answeredInline("2026-11-20: \"A, go ahead.\""), 0},
			{"answered inline, unquoted", answeredInline("A."), 1},
			{"answered inline, ledger row rescues", answeredInline("A.") + ledger("| OQ-A | Owner ruling: *\"Yes.\"* | 2026-11-20 |\n"), 0},
			{"unchanged questions", provenanceQuestionDoc + "\nExtra line.\n", 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f := newChangeFixture(t, true)
				f.provenanceDoc(provenanceQuestionDoc)
				base := f.git("rev-parse", "HEAD")
				f.provenanceDoc(tc.head)
				code, out, errOut := runProvenanceDecl(t, f.repo, base, "HEAD")
				if code != tc.rc {
					t.Fatalf("code=%d want %d out=%s err=%s", code, tc.rc, out, errOut)
				}
				if tc.rc == 1 && !(strings.Contains(out, "docs/tillr/fixture.md") && strings.Contains(out, "OQ-A")) {
					t.Fatalf("finding lacks path and id: %s", out)
				}
			})
		}
	})

	t.Run("designer decisions disclosed", func(t *testing.T) {
		t.Parallel()
		ledger := "\n## Decision Ledger\n\n| ID | Ruling | Date |\n| :--- | :--- | :--- |\n| D-1 | Designer's decision: x. | 2026-11-20 |\n| D-2 | Designer decision: y. | 2026-11-20 |\n"
		for _, tc := range []struct {
			name string
			doc  string
			rc   int
		}{
			{"none undisclosed", "# Fixture\n\n**Needs your ruling:** None.\n" + ledger, 1},
			{"nothing undisclosed", "# Fixture\n\n**Needs your ruling:** Nothing.\n" + ledger, 1},
			{"no open questions", "# Fixture\n\n**Needs your ruling:** No open questions.\n" + ledger, 1},
			{"none disclosed with count", "# Fixture\n\n**Needs your ruling:** None; the document holds 2 designer's decisions.\n" + ledger, 0},
			{"none disclosed with ids", "# Fixture\n\n**Needs your ruling:** None; D-1 and D-2 are designer decisions.\n" + ledger, 0},
			{"none disclosed without count", "# Fixture\n\n**Needs your ruling:** None; some designer's decisions.\n" + ledger, 1},
			{"open question listed", "# Fixture\n\n**Needs your ruling:** OQ-1.\n" + ledger, 0},
			{"fenced specimen", "# Fixture\n\n```\n**Needs your ruling:** None.\n```\n" + ledger, 0},
			{"ruling heading", "# Ruling on the thing\n" + ledger, 1},
			{"ruling title", "---\ntitle: \"Rulings for the thing\"\n---\n\n# Fixture\n" + ledger, 1},
			{"neutral title", "---\ntitle: \"Decisions for the thing\"\n---\n\n# Fixture\n" + ledger, 0},
			{"no designer rows", "# Fixture\n\n**Needs your ruling:** None.\n\n## Decision Ledger\n\n| ID | Ruling |\n| :--- | :--- |\n| D-1 | Done. |\n", 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f := newChangeFixture(t, true)
				base := f.git("rev-parse", "HEAD")
				f.provenanceDoc(tc.doc)
				code, out, errOut := runProvenanceDecl(t, f.repo, base, "HEAD")
				if code != tc.rc {
					t.Fatalf("code=%d want %d out=%s err=%s", code, tc.rc, out, errOut)
				}
				if tc.rc == 1 && !strings.Contains(out, "docs/tillr/fixture.md:") {
					t.Fatalf("finding lacks path:line: %s", out)
				}
			})
		}
	})

	t.Run("multiple docs and spaces", func(t *testing.T) {
		t.Parallel()
		f := newChangeFixture(t, true)
		writeDoc := func(rel, text string) {
			t.Helper()
			p := filepath.Join(f.repo, rel)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		baseDoc := "# Base\n\n## 2. Questions\n\n1. **OQ-1: First?**\n\n   <!-- vantage: question id=OQ-1 -->\n\n   **Answer:**\n\n   > _(empty)_\n\n## Decision Ledger\n\n| ID | Ruling | Date |\n| :--- | :--- | :--- |\n| OQ-10 | **Owner ruling:** \"other\" | 2026-01-01 |\n"
		writeDoc("docs/tillr/base.md", baseDoc)
		base := f.commit()

		closedBaseDoc := strings.Replace(baseDoc, "> _(empty)_", "> answered without quote", 1)
		writeDoc("docs/tillr/base.md", closedBaseDoc)
		writeDoc("docs/tillr/new doc.md", provenanceLedgerHead+"| D-1 | **Owner ruling:** \"yes\" | 2026-01-02 |\n")
		writeDoc("docs/tillr/another.md", provenanceLedgerHead+"| D-2 | Designer's decision: ok. | 2026-01-02 |\n")
		f.commit()
		code, out, errOut := runProvenanceDecl(t, f.repo, base, "HEAD")
		if code != 1 || !strings.Contains(out, "docs/tillr/base.md: OQ-1:") {
			t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
		}
	})
}
