package extract

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadPartialUsageFromIncompleteBackendLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.log")
	stream := `{"type":"session","id":"sess-partial"}
{"type":"turn_end","message":{"role":"assistant","usage":{"input":100,"output":25,"cost":{"total":0.0125}}}}
{"type":"message_end","message":{"role":"assistant","content":[{"type":"tool_use","id":"call-1","name":"land"}]}}
`
	if err := os.WriteFile(path, []byte(stream), 0o600); err != nil {
		t.Fatal(err)
	}

	usage, err := ReadPartialUsage(path)
	if err != nil {
		t.Fatal(err)
	}
	if usage == nil || usage.Tokens == nil || *usage.Tokens != 125 {
		t.Fatalf("partial tokens = %+v, want 125", usage)
	}
	if usage.Cost == nil || *usage.Cost != 0.0125 {
		t.Fatalf("partial cost = %+v, want 0.0125", usage)
	}
	if !usage.PartialTokens {
		t.Fatal("partial token flag is false")
	}
}
