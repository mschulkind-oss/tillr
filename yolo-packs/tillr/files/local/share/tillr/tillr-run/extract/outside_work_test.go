package extract

import (
	"strings"
	"testing"
)

func TestExtractOutsideWorkAndSurfaceBlock(t *testing.T) {
	t.Run("OUTSIDE-WORK above RESULT: done", func(t *testing.T) {
		report := strings.Join([]string{
			"Finished the change.",
			"OUTSIDE-WORK:",
			"```json",
			`[{"title":"Parser bug","words":"Fails on trailing comment","cause_key":"parser:eof","paths":["a.go"],"criteria":["Passes."],"seat":"build"}]`,
			"```",
			"RESULT: done",
		}, "\n")
		if got := FooterResult(report); got != "done" {
			t.Fatalf("FooterResult = %q, want done", got)
		}
		ow := ExtractOutsideWork(report)
		if !ow.Found || ow.Malformed != "" || len(ow.Entries) != 1 {
			t.Fatalf("ExtractOutsideWork = %+v", ow)
		}
		if ow.Entries[0].Title != "Parser bug" || ow.Entries[0].CauseKey != "parser:eof" {
			t.Fatalf("entry = %+v", ow.Entries[0])
		}
		if sb := ExtractSurfaceBlock(report); sb.Found {
			t.Fatalf("ExtractSurfaceBlock should not match on RESULT: done: %+v", sb)
		}
	})

	t.Run("malformed OUTSIDE-WORK JSON does not invalidate RESULT: done", func(t *testing.T) {
		report := "OUTSIDE-WORK:\n[{\"title\":\"broken\"\nRESULT: done\n"
		if _, result := Render(RenderInput{Backend: "pi", Text: report}); result != "done" {
			t.Fatalf("Render result = %q, want done", result)
		}
		ow := ExtractOutsideWork(report)
		if !ow.Found || ow.Malformed == "" || len(ow.Entries) != 0 {
			t.Fatalf("ExtractOutsideWork(malformed) = %+v, want Malformed error", ow)
		}
	})

	t.Run("SURFACE-BLOCK above RESULT: blocked without OBSTACLE", func(t *testing.T) {
		report := "SURFACE-BLOCK:\n{\"title\":\"Broken prereq\",\"words\":\"Needs fix\",\"block_reason\":\"cannot build\"}\nRESULT: blocked\n"
		if got := FooterResult(report); got != "blocked" {
			t.Fatalf("FooterResult = %q, want blocked", got)
		}
		sb := ExtractSurfaceBlock(report)
		if !sb.Found || sb.Malformed != "" || sb.Entry == nil {
			t.Fatalf("ExtractSurfaceBlock = %+v", sb)
		}
		if sb.Entry.Title != "Broken prereq" || sb.Entry.BlockReason != "cannot build" {
			t.Fatalf("entry = %+v", sb.Entry)
		}
		if ow := ExtractOutsideWork(report); ow.Found {
			t.Fatalf("ExtractOutsideWork should not match on RESULT: blocked: %+v", ow)
		}
	})

	t.Run("OUTSIDE-WORK above OBSTACLE + RESULT: blocked is ignored", func(t *testing.T) {
		report := strings.Join([]string{
			"OUTSIDE-WORK:",
			`[{"title":"Should be ignored","words":"ignored"}]`,
			"OBSTACLE: tooling",
			"COMMAND: go test",
			"EVIDENCE: hung",
			"PATHS: tools/x.go",
			"RESULT: blocked",
		}, "\n")
		if ow := ExtractOutsideWork(report); ow.Found {
			t.Fatalf("ExtractOutsideWork should ignore block above OBSTACLE+blocked, got %+v", ow)
		}
		if sb := ExtractSurfaceBlock(report); sb.Found {
			t.Fatalf("ExtractSurfaceBlock should ignore when OBSTACLE is present, got %+v", sb)
		}
	})
}
