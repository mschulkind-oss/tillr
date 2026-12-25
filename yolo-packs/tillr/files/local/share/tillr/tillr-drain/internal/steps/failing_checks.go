package steps

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr/checkresult"
)

// GateFailingChecks answers the failing checks of a run's gate verdicts, each with its log
// and the digest of that log's normalized content, sorted by check id.
func GateFailingChecks(runDir, runID string) []runhistory.EndingCheck {
	return GateFailingChecksWith(runDir, runID, nil)
}

// GateFailingChecksWith is GateFailingChecks with the check classifier named; nil
// means the drain's shared classifier.
func GateFailingChecksWith(runDir, runID string, classify func(checkresult.Observation) checkresult.Result) []runhistory.EndingCheck {
	return GateFailingChecksBound(runDir, runID, classify, nil)
}

// GateFailingChecksBound is GateFailingChecksWith for one candidate. accept, when non-nil,
// judges the base_sha and tree_sha a gate.verdict.json carries; a verdict it rejects is
// ignored, so a run's check logs from another candidate's binding never answer for this one.
// A nil accept reads every verdict, as candidate-less callers expect.
func GateFailingChecksBound(runDir, runID string, classify func(checkresult.Observation) checkresult.Result, accept func(verdictBase, verdictTree string) bool) []runhistory.EndingCheck {
	if classify == nil {
		classify = drainmodel.ClassifyCheck
	}
	byID := map[string]runhistory.EndingCheck{}
	for _, name := range []string{gatespans.GateFastVerdictFile, "gate.verdict.json"} {
		body, err := os.ReadFile(filepath.Join(runDir, name))
		if err != nil {
			continue
		}
		var file struct {
			Payload struct {
				BaseSHA string `json:"base_sha"`
				TreeSHA string `json:"tree_sha"`
				Checks  []struct {
					CheckID       string                    `json:"check_id"`
					Result        string                    `json:"result"`
					LogRef        string                    `json:"log_ref"`
					TestReportRef string                    `json:"test_report_ref"`
					FailingTests  []gatespans.AdapterTestID `json:"failing_tests"`
				} `json:"checks"`
			} `json:"payload"`
		}
		if json.Unmarshal(body, &file) != nil {
			continue
		}
		if name == "gate.verdict.json" && accept != nil && !accept(file.Payload.BaseSHA, file.Payload.TreeSHA) {
			continue
		}
		for _, check := range file.Payload.Checks {
			if check.CheckID == "" || classify(checkresult.Observation{
				Check:  check.CheckID,
				Source: checkresult.ResultWord,
				Word:   check.Result,
			}).Outcome != checkresult.Fail {
				continue
			}
			if _, seen := byID[check.CheckID]; seen {
				continue
			}
			c := runhistory.EndingCheck{CheckID: check.CheckID, LogRef: check.LogRef}
			if output, err := os.ReadFile(check.LogRef); err == nil && check.LogRef != "" {
				c.Digest = runhistory.EvidenceDigest(string(output), runID)
			}
			c.Failing = runhistory.ReadTriageBlock(check.LogRef)
			if len(c.Failing) == 0 {
				c.Failing = gatespans.AdapterEndingCases(runDir, check.CheckID, check.TestReportRef, check.FailingTests)
			}
			byID[check.CheckID] = c
		}
	}
	checks := make([]runhistory.EndingCheck, 0, len(byID))
	for _, c := range byID {
		checks = append(checks, c)
	}
	sort.Slice(checks, func(i, j int) bool { return checks[i].CheckID < checks[j].CheckID })
	return checks
}
