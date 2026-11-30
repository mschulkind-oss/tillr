package tillrdocs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConsumerContractStaticPositiveAndNegative(t *testing.T) {
	root := repoRootForTest(t)

	msg, err := CheckConsumerContractStatic(root)
	if err != nil {
		t.Fatalf("CheckConsumerContractStatic failed on repo contract: %v", err)
	}
	if !strings.Contains(msg, ConsumerContractRelPath) {
		t.Fatalf("unexpected static check message: %q", msg)
	}

	known, err := CodebaseRecordKinds(root)
	if err != nil {
		t.Fatalf("CodebaseRecordKinds: %v", err)
	}
	docBytes, err := os.ReadFile(filepath.Join(root, ConsumerContractRelPath))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	doc := string(docBytes)

	// Negative: unknown record-kind constant.
	badKindDoc := doc + "\n- `item.nonexistent-contract-kind`\n"
	errs := ConsumerContractRecordKindErrors(badKindDoc, known)
	if len(errs) == 0 || !strings.Contains(errs[0], "item.nonexistent-contract-kind") {
		t.Fatalf("expected error for absent record kind, got %v", errs)
	}

	// Negative: missing ## Changes section.
	noChangesDoc := strings.Split(doc, "\n## Changes")[0]
	errs = ConsumerContractChangesErrors(noChangesDoc)
	if len(errs) == 0 || !strings.Contains(errs[0], "## Changes") {
		t.Fatalf("expected error for missing ## Changes, got %v", errs)
	}

	// Negative: ## Changes without a dated YYYY-MM-DD entry.
	undatedChangesDoc := noChangesDoc + "\n## Changes\n\n- Initial entry with no date.\n"
	errs = ConsumerContractChangesErrors(undatedChangesDoc)
	if len(errs) == 0 || !strings.Contains(errs[0], "YYYY-MM-DD") {
		t.Fatalf("expected error for undated ## Changes entry, got %v", errs)
	}

	// Negative: ## Changes with invalid calendar date.
	invalidDateDoc := noChangesDoc + "\n## Changes\n\n- **2026-99-99:** Invalid date.\n"
	errs = ConsumerContractChangesErrors(invalidDateDoc)
	if len(errs) == 0 || !strings.Contains(errs[0], "YYYY-MM-DD") {
		t.Fatalf("expected error for invalid YYYY-MM-DD date, got %v", errs)
	}
}

func TestConsumerContractHelpPositiveAndNegative(t *testing.T) {
	root := repoRootForTest(t)
	scratch := t.TempDir()

	if err := BuildBinariesError(scratch, root); err != nil {
		t.Fatalf("BuildBinariesError: %v", err)
	}

	contractPath := filepath.Join(root, ConsumerContractRelPath)
	if err := ConsumerContractHelpErrors(scratch, root, contractPath); err != nil {
		t.Fatalf("ConsumerContractHelpErrors failed on repo contract: %v", err)
	}

	docBytes, err := os.ReadFile(contractPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	doc := string(docBytes)

	// Negative: named CLI face does not exist on --help.
	badFacePath := filepath.Join(scratch, "bad-face.md")
	if err := os.WriteFile(badFacePath, []byte(doc+"\n- `tillr-item nonexistent-face`\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	err = ConsumerContractHelpErrors(scratch, root, badFacePath)
	if err == nil || !strings.Contains(err.Error(), "tillr-item nonexistent-face") {
		t.Fatalf("expected error for unknown CLI face, got %v", err)
	}

	// Negative: named flag does not appear on --help.
	badFlagDoc := strings.Replace(doc, "\n## Changes", "\n- `--nonexistent-contract-flag`\n\n## Changes", 1)
	badFlagPath := filepath.Join(scratch, "bad-flag.md")
	if err := os.WriteFile(badFlagPath, []byte(badFlagDoc), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	err = ConsumerContractHelpErrors(scratch, root, badFlagPath)
	if err == nil || !strings.Contains(err.Error(), "--nonexistent-contract-flag") {
		t.Fatalf("expected error for unknown flag, got %v", err)
	}
}
