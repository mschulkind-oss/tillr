package claude

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConflictAnswerDirectoryAsAnswerFileIsRefused(t *testing.T) {
	durable, contract := conflictAnswerRepo(t)
	for _, name := range conflictAnswerFiles {
		if err := os.Mkdir(filepath.Join(durable, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	result := endingTestCall(t, contract, durable, "finish_node", map[string]any{"summary": "Empty dirs."})
	if !endingTestIsError(result) {
		t.Fatalf("directories named as answer files must be refused: %v", result)
	}
}

func TestConflictAnswerEmptyAnswerFileIsRefused(t *testing.T) {
	durable, contract := conflictAnswerRepo(t)
	if err := os.WriteFile(filepath.Join(durable, "split-statement.json"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	result := endingTestCall(t, contract, durable, "finish_node", map[string]any{"summary": "Empty file."})
	if !endingTestIsError(result) {
		t.Fatalf("an empty answer file must be refused: %v", result)
	}
}

func TestConflictAnswerDrainParityLines(t *testing.T) {
	refused := []string{
		"`OBSTACLE: owner`",
		"NO-AMENDMENT:",
		"NEXT-ACTOR: tester",
	}
	for _, line := range refused {
		if hasAnswerLine(line) {
			t.Fatalf("line %q must not be an accepted answer", line)
		}
	}
	accepted := []string{
		"NEXT-ACTOR : build",
		"**NEXT-ACTOR:** build — continue the fix",
		"`NEXT-ACTOR: owner`",
		"**OBSTACLE: owner**",
		"no-amendment: the criterion is met",
	}
	for _, line := range accepted {
		if !hasAnswerLine(line) {
			t.Fatalf("line %q must be an accepted answer", line)
		}
	}
}

func TestConflictAnswerAbsoluteReportPathAccepted(t *testing.T) {
	durable, contract := conflictAnswerRepo(t)
	report := filepath.Join(t.TempDir(), "report.md")
	if err := os.WriteFile(report, []byte("# Report\n\nNEXT-ACTOR: build\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	result := endingTestCall(t, contract, durable, "finish_node", map[string]any{
		"summary":     "See report.",
		"report_path": report,
	})
	if endingTestIsError(result) {
		t.Fatalf("an absolute report path carrying an answer line must be accepted: %v", result)
	}
}
