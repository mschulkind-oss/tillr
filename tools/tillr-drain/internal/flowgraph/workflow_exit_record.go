package flowgraph

import (
	"fmt"
	"os"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr/store"
)

const GraphExitFile = "graph-exit.json"

type GraphExitNode struct {
	NodeID  string `json:"node_id"`
	RunID   string `json:"run_id"`
	Outcome string `json:"outcome"`
}

type GraphExitRecord struct {
	ItemID         string          `json:"item_id"`
	Workflow       string          `json:"workflow"`
	WorkflowSHA256 string          `json:"workflow_sha256"`
	Attempt        int             `json:"attempt"`
	BaseSHA        string          `json:"base_sha"`
	Nodes          []GraphExitNode `json:"nodes"`
	Landed         bool            `json:"landed"`
	Reason         string          `json:"reason"`
}

func StampDesignStageBuilt(raw []byte) ([]byte, bool) {
	text := string(raw)
	lines := strings.Split(text, "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "---" {
		return raw, false
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
		if strings.HasPrefix(lines[i], "stage:") {
			if strings.TrimSpace(strings.TrimPrefix(lines[i], "stage:")) == "BUILT" {
				return raw, false
			}
			lines[i] = "stage: BUILT"
			return []byte(strings.Join(lines, "\n")), true
		}
	}
	if end < 0 {
		return raw, false
	}
	updated := make([]string, 0, len(lines)+1)
	updated = append(updated, lines[:end]...)
	updated = append(updated, "stage: BUILT")
	updated = append(updated, lines[end:]...)
	return []byte(strings.Join(updated, "\n")), true
}

const stampGateLogExcerptMax = 4096

func StampGateRefusalDetail(docPath, outcome string, checks []runhistory.EndingCheck) string {
	ids := make([]string, 0, len(checks))
	for _, c := range checks {
		ids = append(ids, c.CheckID)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "stamping %s BUILT failed gate (%s): %s", docPath, outcome, strings.Join(ids, ", "))
	budget := stampGateLogExcerptMax
	for _, c := range checks {
		if len(c.Failing) > 0 || c.LogRef == "" || budget <= 0 {
			continue
		}
		raw, err := os.ReadFile(c.LogRef)
		if err != nil {
			continue
		}
		text := strings.TrimSpace(string(raw))
		if text == "" {
			continue
		}
		if len(text) > budget {
			text = strings.TrimSpace(text[:budget]) + "\n...(truncated; see " + c.LogRef + ")"
		}
		fmt.Fprintf(&b, "\n%s output:\n%s", c.CheckID, text)
		budget -= len(text)
	}
	return b.String()
}

func isStampBuiltGateFailureDetail(detail string) bool {
	return strings.Contains(detail, "stamping ") && strings.Contains(detail, " BUILT failed gate (fail): ")
}

func StampGateSettleFaults(r *store.Reader) ([]runhistory.ItemFault, error) {
	faults, err := runhistory.ReadItemFaults(r)
	if err != nil {
		return nil, err
	}
	var out []runhistory.ItemFault
	for _, f := range faults {
		if f.Reason == runhistory.ReasonSettleFailed && isStampBuiltGateFailureDetail(f.Detail) {
			out = append(out, f)
		}
	}
	return out, nil
}

func LegacyNeedsCompanionPlanSliceFaults(r *store.Reader) ([]runhistory.ItemFault, error) {
	faults, err := runhistory.ReadItemFaults(r)
	if err != nil {
		return nil, err
	}
	var out []runhistory.ItemFault
	for _, f := range faults {
		if f.Reason == drainmodel.ReasonNeedsCompanionPlanSlice {
			out = append(out, f)
		}
	}
	return out, nil
}

const ExaminationReleasedDetailPrefix = "examination released run "
