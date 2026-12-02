package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHeavyFailureEventsKeepMatchingCheckOutput(t *testing.T) {
	for _, autoRevert := range []bool{true, false} {
		kind := FixerLogsKind
		if autoRevert {
			kind = RevertKind
		}
		t.Run(kind, func(t *testing.T) {
			bodies := map[string]string{
				"unit/TestAlpha": "--- FAIL: TestAlpha\n    alpha_test.go:42: alpha assertion\n",
				"unit/TestBeta":  "--- FAIL: TestBeta\n    beta_test.go:91: beta assertion\n",
			}
			source := t.TempDir()
			h := newRevertHarness(t, func(_ context.Context, dir, only string) ([]HeavyCheck, error) {
				var checks []HeavyCheck
				for _, id := range []string{"unit/TestAlpha", "unit/TestBeta"} {
					if only != "" && id != only {
						continue
					}
					check := HeavyCheck{CheckID: id, Result: "pass", Reads: []string{"a"}}
					if _, err := os.Stat(filepath.Join(dir, "a")); err == nil {
						check.Result = "fail"
						if strings.HasSuffix(id, "Alpha") {
							check.LogPath = filepath.Join(source, "alpha.log")
						} else {
							check.Detail = bodies[id]
						}
					}
					checks = append(checks, check)
				}
				return checks, nil
			})
			writeForkFile(t, filepath.Join(source, "alpha.log"), bodies["unit/TestAlpha"])
			h.loop.gatePolicy.AutoRevert = autoRevert
			culprit := h.land("item-broke", "a", "broken\n")
			if autoRevert {
				checks, err := h.steps.JudgeHeavy(context.Background(), h.root, "")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := h.loop.revertLanding(context.Background(), culprit, culprit, checks, h.replay()); err != nil {
					t.Fatal(err)
				}
			} else {
				h.proof()
			}
			if err := os.RemoveAll(source); err != nil {
				t.Fatal(err)
			}
			payloads := h.query(`SELECT payload FROM events WHERE kind=?`, kind)
			wantPayloads := len(bodies)
			if autoRevert {
				wantPayloads = 1
			}
			if len(payloads) != wantPayloads {
				t.Fatalf("wanted %d %s event(s), got %v\n%s", wantPayloads, kind, payloads, h.report.String())
			}
			mergedLogs := map[string]string{}
			for _, p := range payloads {
				var record struct {
					Checks    []string          `json:"checks"`
					CheckLogs map[string]string `json:"check_logs"`
					Result    string            `json:"result"`
				}
				if err := json.Unmarshal([]byte(p), &record); err != nil {
					t.Fatal(err)
				}
				if autoRevert && (record.Result != "reverted" || strings.Join(record.Checks, ",") != "unit/TestAlpha,unit/TestBeta") {
					t.Fatalf("wrong revert receipt: %s", p)
				}
				for id, path := range record.CheckLogs {
					mergedLogs[id] = path
				}
			}
			if len(mergedLogs) != len(bodies) {
				t.Fatalf("wrong check logs: %v (payloads=%v)", mergedLogs, payloads)
			}
			for id, want := range bodies {
				got, err := os.ReadFile(mergedLogs[id])
				if err != nil || string(got) != want {
					t.Fatalf("%s kept %q, want %q (%v)", id, got, want, err)
				}
			}
		})
	}
}
