package extract

import (
	"strings"
	"testing"
)

func TestExtractWorkingMethods(t *testing.T) {
	t.Run("valid WORKING-METHODS above RESULT: done", func(t *testing.T) {
		report := strings.Join([]string{
			"Build complete.",
			"WORKING-METHODS:",
			`[{"method_key":"pip/offline-wheelhouse","summary":"Install from /opt/wheelhouse offline","commands":["pip install"],"paths":["python/"],"symptom":"Temporary failure in name resolution","recipe":"pip install --no-index --find-links /opt/wheelhouse -r requirements.txt","retire_when":"justfile wraps pip install"}]`,
			"RESULT: done",
		}, "\n")
		if got := FooterResult(report); got != "done" {
			t.Fatalf("FooterResult = %q, want done", got)
		}
		wm := ExtractWorkingMethods(report)
		if !wm.Found || wm.Malformed != "" || len(wm.Warnings) != 0 || len(wm.Entries) != 1 {
			t.Fatalf("ExtractWorkingMethods = %+v", wm)
		}
		if wm.Entries[0].MethodKey != "pip/offline-wheelhouse" {
			t.Fatalf("MethodKey = %q, want pip/offline-wheelhouse", wm.Entries[0].MethodKey)
		}
	})

	t.Run("malformed WORKING-METHODS JSON is non-fatal", func(t *testing.T) {
		report := "WORKING-METHODS:\n[{\"method_key\":\"broken\"\nRESULT: done\n"
		if got := FooterResult(report); got != "done" {
			t.Fatalf("FooterResult = %q, want done", got)
		}
		wm := ExtractWorkingMethods(report)
		if !wm.Found || wm.Malformed == "" || len(wm.Warnings) == 0 || len(wm.Entries) != 0 {
			t.Fatalf("ExtractWorkingMethods(malformed) = %+v, want warning", wm)
		}
	})

	t.Run("invalid entries and >3 entries surface non-fatal warnings while keeping valid entries", func(t *testing.T) {
		report := strings.Join([]string{
			"WORKING-METHODS:",
			"```json",
			`[`,
			`  {"method_key":"pip/offline","summary":"Valid one","commands":["pip install"],"recipe":"pip install --no-index","retire_when":"never"},`,
			`  {"method_key":"pip/bad","summary":"Mentions item-xyz-1","commands":["pip"],"recipe":"pip","retire_when":"never"},`,
			`  {"method_key":"pip/offline","summary":"Duplicate key","commands":["pip"],"recipe":"pip","retire_when":"never"},`,
			`  {"method_key":"pip/four","summary":"Fourth entry","commands":["pip"],"recipe":"pip","retire_when":"never"}`,
			`]`,
			"```",
			"RESULT: done",
		}, "\n")
		if got := FooterResult(report); got != "done" {
			t.Fatalf("FooterResult = %q, want done", got)
		}
		wm := ExtractWorkingMethods(report)
		if !wm.Found || len(wm.Entries) != 1 || wm.Entries[0].MethodKey != "pip/offline" {
			t.Fatalf("ExtractWorkingMethods valid entries = %+v, want 1 valid entry", wm)
		}
		if len(wm.Warnings) != 3 || wm.Malformed == "" {
			t.Fatalf("ExtractWorkingMethods warnings = %+v, want 3 warnings", wm.Warnings)
		}
	})

	t.Run("WORKING-METHODS above RESULT: blocked is ignored", func(t *testing.T) {
		report := strings.Join([]string{
			"WORKING-METHODS:",
			`[{"method_key":"pip/offline","summary":"s","commands":["pip"],"recipe":"pip","retire_when":"never"}]`,
			"OBSTACLE: tooling",
			"COMMAND: pip",
			"EVIDENCE: fail",
			"PATHS: python/",
			"RESULT: blocked",
		}, "\n")
		if wm := ExtractWorkingMethods(report); wm.Found {
			t.Fatalf("ExtractWorkingMethods should ignore block on RESULT: blocked, got %+v", wm)
		}
	})
}
