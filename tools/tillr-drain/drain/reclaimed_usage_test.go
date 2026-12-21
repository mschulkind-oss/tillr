package drain

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPartialUsageForReclaimedRunFindsWorkflowLog(t *testing.T) {
	laneRoot := t.TempDir()
	laneID, runID := "lane-1", "run-work"
	logPath := filepath.Join(laneRoot, laneID, "nodes", "work", runID+".log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	stream := `{"type":"turn_end","message":{"usage":{"input":100,"output":25,"cost":{"total":0.0125}}}}
`
	if err := os.WriteFile(logPath, []byte(stream), 0o600); err != nil {
		t.Fatal(err)
	}
	l := &Loop{cfg: LoopConfig{LaneRoot: laneRoot}}
	usage, err := l.partialUsageForRun(laneID, runID)
	if err != nil {
		t.Fatal(err)
	}
	if usage == nil || usage.Tokens == nil || *usage.Tokens != 125 || usage.CostUSD == nil || *usage.CostUSD != 0.0125 {
		t.Fatalf("usage = %+v, want 125 tokens and 0.0125", usage)
	}
	if !usage.PartialTokens || !usage.PartialCost {
		t.Fatalf("usage = %+v, want partial markers", usage)
	}
}
