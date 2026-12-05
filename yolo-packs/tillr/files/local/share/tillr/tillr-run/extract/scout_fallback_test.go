package extract

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractReportReadsScoutFallbackMarker(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	streamPath := filepath.Join(dir, "stream.jsonl")
	stream := `{"type":"message_end","message":{"role":"assistant","model":"m","usage":{"input":10,"output":5,"cost":{"total":0.01}},"content":[{"type":"text","text":"RESULT: done\n"}]}}` + "\n"
	if err := os.WriteFile(streamPath, []byte(stream), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scout-fallback"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(dir, "report.md")
	var stdout, stderr strings.Builder
	rc := RunCLI([]string{"--dialect", "pi", "--backend", "pi", "--exit-code", "0", "--out", outPath, streamPath}, strings.NewReader(""), &stdout, &stderr)
	if rc != ExitDone {
		t.Fatalf("RunCLI exited %d: %s", rc, stderr.String())
	}
	details := readUsageDetails(t, outPath+".usage.json")
	if details == nil || !details.ScoutFallback {
		t.Fatalf("expected ScoutFallback=true in %+v", details)
	}
}
