package amendment

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// ReasonFilingRead holds or dispatches a newly filed request that skips planning
	// for its one-time read-only flaw check before the first build worker starts (OQ-RA1).
	ReasonFilingRead = "filing-read"

	// FilingReadFile is the output filename written by the pre-worker filing reader.
	FilingReadFile = "filing-read.json"
)

// FilingReadResult is the parsed contents of filing-read.json.
type FilingReadResult struct {
	Clean bool               `json:"clean"`
	Flaws []PlannerFlawEntry `json:"flaws,omitempty"`
}

// ParseFilingReadResult decodes and validates filing-read.json against config/tillr/request-flaws.json.
func ParseFilingReadResult(raw []byte) (FilingReadResult, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return FilingReadResult{}, fmt.Errorf("%s: empty output", FilingReadFile)
	}
	var res FilingReadResult
	if err := json.Unmarshal([]byte(trimmed), &res); err != nil {
		return FilingReadResult{}, fmt.Errorf("%s: invalid JSON: %w", FilingReadFile, err)
	}
	if res.Clean && len(res.Flaws) > 0 {
		return FilingReadResult{}, fmt.Errorf("%s: clean=true cannot also list flaws", FilingReadFile)
	}
	if !res.Clean && len(res.Flaws) == 0 {
		return FilingReadResult{}, fmt.Errorf("%s: clean=false must name at least one flaw from config/tillr/request-flaws.json", FilingReadFile)
	}
	for i := range res.Flaws {
		res.Flaws[i].Flaw = strings.TrimSpace(res.Flaws[i].Flaw)
		if _, ok := item.LookupFlaw(res.Flaws[i].Flaw); !ok {
			return FilingReadResult{}, fmt.Errorf("%s: flaws[%d].flaw %q is not a flaw in config/tillr/request-flaws.json", FilingReadFile, i, res.Flaws[i].Flaw)
		}
		res.Flaws[i].Quote = strings.TrimSpace(res.Flaws[i].Quote)
		res.Flaws[i].Evidence = strings.TrimSpace(res.Flaws[i].Evidence)
		if res.Flaws[i].Evidence == "" {
			return FilingReadResult{}, fmt.Errorf("%s: flaws[%d].evidence is required", FilingReadFile, i)
		}
	}
	return res, nil
}

// RecordFilingReadOutcome records the one-time filing read marker and, when flaws are
// reported, records a "filing" rewrite call so the design seat settles them before any
// build worker starts.
func RecordFilingReadOutcome(ctx context.Context, tx *store.Tx, itemID, runID string, res FilingReadResult, at time.Time) (item.RewriteCall, bool, error) {
	if res.Clean {
		if err := item.RecordFilingRead(ctx, tx, item.FilingRead{
			ItemID: itemID,
			RunID:  runID,
			Clean:  true,
			ReadAt: at,
		}); err != nil {
			return item.RewriteCall{}, false, err
		}
		return item.RewriteCall{}, false, nil
	}
	flawIDs := make([]string, 0, len(res.Flaws))
	evLines := make([]string, 0, len(res.Flaws))
	for _, f := range res.Flaws {
		flawIDs = append(flawIDs, f.Flaw)
		if f.Quote != "" {
			evLines = append(evLines, fmt.Sprintf("%s (%q): %s", f.Flaw, f.Quote, f.Evidence))
		} else {
			evLines = append(evLines, fmt.Sprintf("%s: %s", f.Flaw, f.Evidence))
		}
	}
	rc, suppressed, err := RecordRewriteCallIfNew(ctx, tx, item.RewriteCallInput{
		ItemID:   itemID,
		Caller:   item.RewriteCallerFiling,
		Flaws:    flawIDs,
		Evidence: strings.Join(evLines, "\n"),
		At:       at,
	})
	if err != nil {
		return item.RewriteCall{}, false, err
	}
	callID := rc.CallID
	if suppressed {
		callID = ""
	}
	if err := item.RecordFilingRead(ctx, tx, item.FilingRead{
		ItemID: itemID,
		RunID:  runID,
		Clean:  false,
		CallID: callID,
		ReadAt: at,
	}); err != nil {
		return item.RewriteCall{}, false, err
	}
	return rc, suppressed, nil
}

// FilingReadBriefTask returns the task section for the pre-worker filing reader.
func FilingReadBriefTask(outDir string) string {
	outPath := filepath.Join(outDir, FilingReadFile)
	return "Read this filed request against `config/tillr/request-flaws.json` (F1–F7) and `config/tillr/deny-list.json` (for prose instructions targeting denied paths under F7) before its first build worker starts.\n\n" +
		"This is a read-only check: do not modify repository files, do not commit, and do not add, edit or remove any `<!-- tillr: item … -->` comment.\n\n" +
		"Write `" + FilingReadFile + "` at `" + outPath + "`:\n" +
		"- If no flaw in `config/tillr/request-flaws.json` applies: `{\"clean\": true}`\n" +
		"- If one or more flaws apply: `{\"clean\": false, \"flaws\": [{\"flaw\": \"F...\", \"quote\": \"...\", \"evidence\": \"...\"}]}`\n\n" +
		"End with `RESULT: done`.\n"
}

// FilingReadBriefCriteria formats item criteria for the filing reader.
func FilingReadBriefCriteria(criteria []Criterion) string {
	if len(criteria) == 0 {
		return "No item criteria recorded.\n"
	}
	var b strings.Builder
	for _, c := range criteria {
		fmt.Fprintf(&b, "- `%s`: %s\n", c.CriterionID, c.Text)
	}
	return b.String()
}

// FilingReadBriefFacts formats the flaw catalog and declared paths for the filing reader.
func FilingReadBriefFacts(flaws []item.Flaw, allowedPaths []string) string {
	var b strings.Builder
	b.WriteString("Flaw catalog (`config/tillr/request-flaws.json`):\n")
	for _, f := range flaws {
		fmt.Fprintf(&b, "- `%s` (amendable=%t): %s\n", f.ID, f.Amendable, f.Title)
	}
	if len(allowedPaths) > 0 {
		b.WriteString("\nDeclared paths:\n")
		for _, p := range allowedPaths {
			fmt.Fprintf(&b, "- `%s`\n", p)
		}
	}
	return b.String()
}

// FilingReadBriefSettled returns the settled rules governing the filing reader.
func FilingReadBriefSettled() string {
	return "- P1: Saved request words never change.\n" +
		"- P6: Read the whole request against `config/tillr/request-flaws.json`.\n" +
		"- Filing reader is read-only: report flaws or clean; do not edit repository files or author an amendment.\n"
}
