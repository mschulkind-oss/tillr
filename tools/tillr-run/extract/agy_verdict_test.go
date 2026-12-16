package extract_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/extract"
)

// agyVerdictStream is a successful agy envelope whose prose omits the RESULT footer.
const agyVerdictStream = `{"status":"SUCCESS","response":"Verdict written to the artifact.","usage":{"input_tokens":4}}` + "\n"

func writeVerdictFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "verdict.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func runAgyVerdict(t *testing.T, exitCode, verdictPath string) (int, string, string) {
	t.Helper()
	outPath := filepath.Join(t.TempDir(), "report.md")
	args := []string{"--dialect", "agy", "--backend", "agy", "--exit-code", exitCode, "--out", outPath}
	if verdictPath != "" {
		args = append(args, "--verdict-file", verdictPath)
	}
	var stdout, stderr bytes.Buffer
	code := extract.RunCLI(args, strings.NewReader(agyVerdictStream), &stdout, &stderr)
	report, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("reading the report: %v", err)
	}
	return code, string(report), stderr.String()
}

func TestAgyJudgeVerdictCertifiesMissingFooter(t *testing.T) {
	t.Run("exit 0 with a verdict object is complete", func(t *testing.T) {
		code, report, _ := runAgyVerdict(t, "0", writeVerdictFile(t, `{"outcome":"pass"}`))
		if code != extract.ExitDone {
			t.Fatalf("exit = %d, want %d:\n%s", code, extract.ExitDone, report)
		}
		if !strings.Contains(report, "complete: yes\n") || !strings.Contains(report, "result: done\n") {
			t.Fatalf("report not complete:\n%s", report)
		}
		if !strings.Contains(report, "Verdict written to the artifact.") {
			t.Fatalf("report lost the prose:\n%s", report)
		}
	})

	t.Run("workflow judge verdict key is accepted", func(t *testing.T) {
		code, report, _ := runAgyVerdict(t, "0", writeVerdictFile(t, `{"verdict":"pass","read_paths":[]}`))
		if code != extract.ExitDone || !strings.Contains(report, "complete: yes\n") {
			t.Fatalf("exit = %d, want done:\n%s", code, report)
		}
	})
}

func TestAgyJudgeVerdictNegativeControls(t *testing.T) {
	cases := []struct {
		name        string
		exitCode    string
		verdictPath func(t *testing.T) string
	}{
		{"non-zero exit with a valid verdict", "1", func(t *testing.T) string { return writeVerdictFile(t, `{"outcome":"pass"}`) }},
		{"no verdict file", "0", func(t *testing.T) string { return filepath.Join(t.TempDir(), "absent.json") }},
		{"malformed verdict", "0", func(t *testing.T) string { return writeVerdictFile(t, `{"outcome":`) }},
		{"verdict is not an object", "0", func(t *testing.T) string { return writeVerdictFile(t, `["pass"]`) }},
		{"object without a verdict key", "0", func(t *testing.T) string { return writeVerdictFile(t, `{"result":"pass"}`) }},
		{"no verdict flag given", "0", func(t *testing.T) string { return "" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, report, _ := runAgyVerdict(t, tc.exitCode, tc.verdictPath(t))
			if code != extract.ExitIncomplete {
				t.Fatalf("exit = %d, want incomplete (%d):\n%s", code, extract.ExitIncomplete, report)
			}
			if !strings.Contains(report, "complete: no\n") {
				t.Fatalf("report not marked incomplete:\n%s", report)
			}
		})
	}
}

func TestAgyVerdictDoesNotOverrideDeclaredResult(t *testing.T) {
	stream := `{"status":"SUCCESS","response":"Work finished.\nRESULT: blocked\n"}` + "\n"
	outPath := filepath.Join(t.TempDir(), "report.md")
	var stdout, stderr bytes.Buffer
	code := extract.RunCLI([]string{"--dialect", "agy", "--backend", "agy", "--exit-code", "0", "--out", outPath, "--verdict-file", writeVerdictFile(t, `{"outcome":"pass"}`)}, strings.NewReader(stream), &stdout, &stderr)
	if code != extract.ExitBlocked {
		t.Fatalf("exit = %d, want blocked (%d)", code, extract.ExitBlocked)
	}
}

func TestAgyJudgeVerdictRejectsUnhealthyRuns(t *testing.T) {
	cases := []struct {
		name   string
		stream string
	}{
		{"quota error envelope", `{"status":"ERROR","response":"","error":"Individual quota reached. Resets in 4h.","usage":{"input_tokens":0}}` + "\n"},
		{"non-quota ERROR envelope", `{"status":"ERROR","response":"partial work","error":"internal failure"}` + "\n"},
		{"print timeout with zero tokens", `{"status":"SUCCESS","response":"","usage":{"input_tokens":0,"output_tokens":0}}` + "\n"},
		{"denied actions envelope", `{"status":"SUCCESS","response":"Wrote the verdict.","denied_actions":["write_file"]}` + "\n"},
		{"unparseable non-JSON stream", "the agent printed plain text, not an envelope\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			outPath := filepath.Join(t.TempDir(), "report.md")
			var stdout, stderr bytes.Buffer
			code := extract.RunCLI([]string{"--dialect", "agy", "--backend", "agy", "--exit-code", "0", "--out", outPath, "--verdict-file", writeVerdictFile(t, `{"outcome":"pass"}`)}, strings.NewReader(tc.stream), &stdout, &stderr)
			report, err := os.ReadFile(outPath)
			if err != nil {
				t.Fatalf("reading the report: %v", err)
			}
			if code != extract.ExitIncomplete {
				t.Fatalf("exit = %d, want incomplete (%d):\n%s", code, extract.ExitIncomplete, report)
			}
			if !strings.Contains(string(report), "complete: no\n") {
				t.Fatalf("report not marked incomplete:\n%s", report)
			}
		})
	}
}

func TestAgyJudgeVerdictRejectsInvalidValues(t *testing.T) {
	values := []string{`""`, `"   "`, `null`, `123`, `[]`, `{}`, `"garbage"`}
	for _, key := range []string{"outcome", "verdict"} {
		for _, value := range values {
			t.Run(key+" "+value, func(t *testing.T) {
				code, report, _ := runAgyVerdict(t, "0", writeVerdictFile(t, `{"`+key+`":`+value+`}`))
				if code != extract.ExitIncomplete || !strings.Contains(report, "complete: no\n") {
					t.Fatalf("exit = %d, want incomplete (%d):\n%s", code, extract.ExitIncomplete, report)
				}
			})
		}
	}
}

func TestAgyJudgeVerdictTrimsAndAcceptsSchemaValues(t *testing.T) {
	code, report, _ := runAgyVerdict(t, "0", writeVerdictFile(t, `{"outcome":"  cannot-judge  "}`))
	if code != extract.ExitDone || !strings.Contains(report, "complete: yes\n") {
		t.Fatalf("exit = %d, want done:\n%s", code, report)
	}
}

func TestNonAgyDialectIgnoresVerdictFile(t *testing.T) {
	stream := `{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"No footer."}]}}` + "\n"
	outPath := filepath.Join(t.TempDir(), "report.md")
	var stdout, stderr bytes.Buffer
	code := extract.RunCLI([]string{"--dialect", "pi", "--backend", "pi", "--exit-code", "0", "--out", outPath, "--verdict-file", writeVerdictFile(t, `{"outcome":"pass"}`)}, strings.NewReader(stream), &stdout, &stderr)
	report, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("reading the report: %v", err)
	}
	if code != extract.ExitIncomplete || !strings.Contains(string(report), "complete: no\n") {
		t.Fatalf("pi dialect settled on a verdict file: exit = %d\n%s", code, report)
	}
}
