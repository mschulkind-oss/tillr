package run

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestToolCallStallDetectorIdenticalAcrossHarnesses(t *testing.T) {
	t.Parallel()

	t.Run("pi tool_execution_start default threshold 8", func(t *testing.T) {
		t.Parallel()
		d := newToolCallStallDetector(0)
		for i := 1; i <= 7; i++ {
			line := fmt.Sprintf(`{"type":"tool_execution_start","toolCallId":"c%d","toolName":"read","args":{"path":"a.go","offset":1}}`, i)
			if got := d.observeLine([]byte(line)); got != nil {
				t.Fatalf("call %d triggered early: %+v", i, got)
			}
		}
		// Different key order in JSON args must canonicalize to the same signature.
		line8 := `{"type":"tool_execution_start","toolCallId":"c8","toolName":"read","args":{"offset":1,"path":"a.go"}}`
		got := d.observeLine([]byte(line8))
		if got == nil {
			t.Fatal("expected stall on 8th identical call")
		}
		if got.Shape != "identical" || got.Streak != 8 || got.Tool != "read" || got.Action != "ended" {
			t.Fatalf("unexpected stall: %+v", got)
		}
	})

	t.Run("pi assistant toolCall deduplicates by id across update end and agent_end", func(t *testing.T) {
		t.Parallel()
		d := newToolCallStallDetector(4)
		for i := 1; i <= 3; i++ {
			upd := fmt.Sprintf(`{"type":"message_update","message":{"role":"assistant","content":[{"type":"toolCall","id":"id-%d","name":"bash","arguments":{"command":"pwd"}}]}}`, i)
			end := fmt.Sprintf(`{"type":"message_end","message":{"role":"assistant","content":[{"type":"toolCall","id":"id-%d","name":"bash","arguments":{"command":"pwd"}}]}}`, i)
			if got := d.observeLine([]byte(upd)); got != nil {
				t.Fatalf("update %d triggered early: %+v", i, got)
			}
			if got := d.observeLine([]byte(end)); got != nil {
				t.Fatalf("end %d (duplicate id) should not count twice: %+v", i, got)
			}
		}
		agentEnd := `{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"toolCall","id":"id-3","name":"bash","arguments":{"command":"pwd"}}]}]}`
		if got := d.observeLine([]byte(agentEnd)); got != nil {
			t.Fatalf("agent_end duplicate id should not trigger: %+v", got)
		}
		line4 := `{"type":"message_end","message":{"role":"assistant","content":[{"type":"toolCall","id":"id-4","name":"bash","arguments":{"command":"pwd"}}]}}`
		got := d.observeLine([]byte(line4))
		if got == nil || got.Shape != "identical" || got.Streak != 4 || got.Tool != "bash" {
			t.Fatalf("expected stall on 4th unique call, got %+v", got)
		}
	})

	t.Run("claude assistant tool_use skips subagent parent_tool_use_id", func(t *testing.T) {
		t.Parallel()
		d := newToolCallStallDetector(3)
		for i := 1; i <= 2; i++ {
			line := fmt.Sprintf(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t%d","name":"Read","input":{"file_path":"x.go"}}]}}`, i)
			if got := d.observeLine([]byte(line)); got != nil {
				t.Fatalf("call %d triggered early: %+v", i, got)
			}
		}
		subagent := `{"type":"assistant","parent_tool_use_id":"parent-1","message":{"role":"assistant","content":[{"type":"tool_use","id":"s1","name":"Read","input":{"file_path":"x.go"}}]}}`
		if got := d.observeLine([]byte(subagent)); got != nil {
			t.Fatalf("subagent call should be ignored: %+v", got)
		}
		line3 := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t3","name":"Read","input":{"file_path":"x.go"}}]}}`
		got := d.observeLine([]byte(line3))
		if got == nil || got.Shape != "identical" || got.Streak != 3 || got.Tool != "Read" {
			t.Fatalf("expected stall on 3rd parent call, got %+v", got)
		}
	})

	t.Run("generic tool_call", func(t *testing.T) {
		t.Parallel()
		d := newToolCallStallDetector(3)
		for i := 1; i <= 2; i++ {
			if got := d.observeLine([]byte(`{"type":"tool_call","tool":"grep","args":{"q":"foo"}}`)); got != nil {
				t.Fatalf("call %d triggered early: %+v", i, got)
			}
		}
		got := d.observeLine([]byte(`{"type":"tool_call","tool":"grep","args":{"q":"foo"}}`))
		if got == nil || got.Shape != "identical" || got.Streak != 3 || got.Tool != "grep" {
			t.Fatalf("expected generic tool_call stall, got %+v", got)
		}
	})

	t.Run("negative threshold disables detector", func(t *testing.T) {
		t.Parallel()
		d := newToolCallStallDetector(-1)
		if d != nil {
			t.Fatalf("expected nil detector for negative threshold, got %+v", d)
		}
	})
}

func TestToolCallStallDetectorWharfJobWait(t *testing.T) {
	t.Parallel()
	const command = "wharf job wait p1-cen5 --timeout 100s 2>&1 | tail -1; wharf job logs p1-cen5 -n 2 2>&1 | tail -2 | cut -c1-250"
	for _, tc := range []struct {
		name      string
		duration  time.Duration
		wantStall bool
	}{
		{name: "blocking waits", duration: 100 * time.Second},
		{name: "rapid returns", duration: time.Second, wantStall: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log := filepath.Join(t.TempDir(), "run.log")
			f, err := os.Create(log)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			m := settledMonitor{log: log, stallDetector: newToolCallStallDetector(0)}
			at := time.Unix(0, 0)
			emit := func(format string, args ...any) {
				t.Helper()
				if _, err := fmt.Fprintf(f, format+"\n", args...); err != nil {
					t.Fatal(err)
				}
				if err := m.observeAt(at); err != nil {
					t.Fatal(err)
				}
			}
			for i := 1; i <= DefaultToolCallStallThreshold; i++ {
				emit(`{"type":"message_end","message":{"role":"assistant","content":[{"type":"toolCall","id":"wait-%d","name":"bash","arguments":{"command":%q}}]}}`, i, command)
				emit(`{"type":"tool_execution_start","toolCallId":"wait-%d","toolName":"bash","args":{"command":%q}}`, i, command)
				at = at.Add(tc.duration)
				emit(`{"type":"tool_execution_end","toolCallId":"wait-%d","toolName":"bash"}`, i)
				if m.stall != nil && i < DefaultToolCallStallThreshold {
					t.Fatalf("stall on call %d: %+v", i, m.stall)
				}
			}
			if tc.wantStall {
				if m.stall == nil || m.stall.Shape != "identical" || m.stall.Streak != DefaultToolCallStallThreshold {
					t.Fatalf("expected identical-call stall, got %+v", m.stall)
				}
			} else if m.stall != nil {
				t.Fatalf("blocking waits triggered a stall: %+v", m.stall)
			}
		})
	}
}

func TestToolCallStallDetectorCycles(t *testing.T) {
	t.Parallel()

	t.Run("period-2 cycle", func(t *testing.T) {
		t.Parallel()
		d := newToolCallStallDetector(8)
		calls := []string{
			`{"type":"tool_call","tool":"read","args":{"path":"a.go"}}`,
			`{"type":"tool_call","tool":"bash","args":{"command":"go test"}}`,
		}
		var got *toolCallStall
		for i := 0; i < 8; i++ {
			got = d.observeLine([]byte(calls[i%2]))
			if i < 7 && got != nil {
				t.Fatalf("cycle triggered early at step %d: %+v", i, got)
			}
		}
		if got == nil || got.Shape != "cycle" || got.Period != 2 || got.Repetitions != 4 || got.Streak != 8 {
			t.Fatalf("expected period-2 cycle stall, got %+v", got)
		}
	})

	t.Run("period-3 cycle", func(t *testing.T) {
		t.Parallel()
		d := newToolCallStallDetector(8)
		calls := []string{
			`{"type":"tool_call","tool":"read","args":{"path":"a.go"}}`,
			`{"type":"tool_call","tool":"edit","args":{"path":"a.go"}}`,
			`{"type":"tool_call","tool":"bash","args":{"command":"go test"}}`,
		}
		var got *toolCallStall
		for i := 0; i < 9; i++ {
			got = d.observeLine([]byte(calls[i%3]))
			if i < 8 && got != nil {
				t.Fatalf("cycle triggered early at step %d: %+v", i, got)
			}
		}
		if got == nil || got.Shape != "cycle" || got.Period != 3 || got.Repetitions != 3 || got.Streak != 9 {
			t.Fatalf("expected period-3 cycle stall, got %+v", got)
		}
	})
}
