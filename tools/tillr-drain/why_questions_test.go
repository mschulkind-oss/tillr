package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr/docquestions"
)

func TestWhyQuestionSourceReadsOnlyRequestedDocumentsByDefault(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	doc := `---
stage: DESIGN
---
# Design

## Open Questions

1. 💬 **OQ-1: Is the bounded reader correct?**

   <!-- vantage: question id=OQ-1 -->
`
	if err := os.WriteFile(filepath.Join(root, "docs", "target.md"), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	// A full-tree source tries to read this broken Markdown symlink and fails the
	// entire index. The bounded default must never touch unrelated documents.
	if err := os.Symlink("missing.md", filepath.Join(root, "docs", "unrelated.md")); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	answer, err := whyQuestionSource(context.Background(), root, "").Document("docs/target.md")
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("bounded default Document took %v, want <500ms", elapsed)
	}
	if err != nil {
		t.Fatalf("bounded default Document: %v", err)
	}
	if !answer.Present || len(answer.Questions) != 1 || answer.Questions[0].ID != "OQ-1" {
		t.Fatalf("bounded default answer = %+v", answer)
	}
}

func TestWhyQuestionSourceDoesNotRunDefaultExternalCommand(t *testing.T) {
	if _, ok := whyQuestionSource(context.Background(), t.TempDir(), "").(*docquestions.FileQuestions); !ok {
		t.Fatal("why without --questions-cmd did not select the bounded in-process file reader")
	}

	source := whyQuestionSource(context.Background(), t.TempDir(), "echo {}")
	vantage, ok := source.(*drain.VantageQuestions)
	if !ok {
		t.Fatalf("explicit --questions-cmd selected %T, want *drain.VantageQuestions", source)
	}
	if len(vantage.Command) != 2 || vantage.Command[0] != "echo" || vantage.Command[1] != "{}" {
		t.Fatalf("explicit question command = %v", vantage.Command)
	}
}
