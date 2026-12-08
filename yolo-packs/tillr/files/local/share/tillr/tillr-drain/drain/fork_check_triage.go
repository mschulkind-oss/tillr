package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr/store"
)

func (s *LaneStager) prepareTrunkFixerFacts(ctx context.Context, recorded stagedItem, spec StageSpec) (string, []pendingLogCopy, error) {
	if !(IsTrunkFixer(spec.ItemID) || IsDisabledRepair(spec.ItemID)) || s.Store == "" {
		return "", nil, nil
	}
	r, err := store.OpenRead(ctx, s.Store)
	if err != nil {
		return "", nil, err
	}
	defer r.Close()
	recordedLogs := map[string]string{}
	var latestTipCheck *fixer.TipCheckPayload
	var crossEntries []fixer.CrossFixerEntry
	var criteriaText string
	for _, c := range recorded.Criteria {
		if c.CriterionID == "trunk-green" {
			criteriaText = c.Text
			break
		}
	}
	err = r.ReadTx(ctx, func(reader *store.Reader) error {
		rows, qErr := reader.Query(`SELECT payload FROM events WHERE kind = ? AND object_id = ? ORDER BY seq ASC`, FixerLogsKind, spec.ItemID)
		if qErr != nil {
			return qErr
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			if sErr := rows.Scan(&raw); sErr != nil {
				return sErr
			}
			var p struct {
				CheckLogs map[string]string      `json:"check_logs"`
				TipCheck  *fixer.TipCheckPayload `json:"tip_check"`
			}
			if json.Unmarshal([]byte(raw), &p) == nil {
				for id, ref := range p.CheckLogs {
					if id != "" && ref != "" {
						recordedLogs[id] = ref
					}
				}
				if p.TipCheck != nil && p.TipCheck.CheckedTip != "" {
					latestTipCheck = p.TipCheck
				}
			}
		}
		if rErr := rows.Err(); rErr != nil {
			return rErr
		}
		if criteriaText == "" {
			_ = reader.QueryRow(`SELECT COALESCE(text, '') FROM item_criteria WHERE item_id = ? AND criterion_id = 'trunk-green'`, spec.ItemID).Scan(&criteriaText)
		}
		now := time.Now().UTC()
		if s.Now != nil {
			now = s.Now()
		}
		var cErr error
		crossEntries, cErr = fixer.QueryCrossFixerEntries(ctx, reader, fixer.CrossFixerQuery{
			Root:         s.Root,
			ItemID:       spec.ItemID,
			CriteriaText: criteriaText,
			AllowedPaths: recorded.AllowedPaths,
			Now:          now,
		})
		return cErr
	})
	if err != nil {
		return "", nil, err
	}
	seen := map[string]bool{}
	var ordered []string
	var allChecksAndSelectors []string
	addCheckOrSelector := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			ordered = append(ordered, id)
			allChecksAndSelectors = append(allChecksAndSelectors, id)
		}
	}
	for _, id := range fixer.FixerNamedChecksAndSelectors(criteriaText) {
		addCheckOrSelector(id)
	}
	for _, c := range recorded.Criteria {
		if c.CriterionID == "trunk-green" {
			for _, id := range fixerChecks(c.Text) {
				addCheckOrSelector(id)
			}
		}
	}
	var extra []string
	for id := range recordedLogs {
		if !seen[id] {
			extra = append(extra, id)
		}
	}
	if len(extra) > 0 {
		// Preserve deterministic ordering across any check ids not listed in trunk-green.
		for i := 0; i < len(extra); i++ {
			for j := i + 1; j < len(extra); j++ {
				if extra[j] < extra[i] {
					extra[i], extra[j] = extra[j], extra[i]
				}
			}
		}
		ordered = append(ordered, extra...)
	}
	logsDir := filepath.Join(RunDir(s.Root, spec.RunID), "fixer.logs")
	if absDir, absErr := filepath.Abs(logsDir); absErr == nil {
		logsDir = absDir
	}
	var (
		checks    []EndingCheck
		excerpts  = map[string]string{}
		copies    []pendingLogCopy
		seenNames = map[string]bool{}
	)
	for idx, id := range ordered {
		src := recordedLogs[id]
		if src == "" {
			checks = append(checks, EndingCheck{CheckID: id})
			continue
		}
		resolvedSrc := src
		body, readErr := os.ReadFile(resolvedSrc)
		if readErr != nil && s.Root != "" && !filepath.IsAbs(resolvedSrc) {
			resolvedSrc = filepath.Join(s.Root, resolvedSrc)
			body, readErr = os.ReadFile(resolvedSrc)
		}
		if readErr != nil {
			checks = append(checks, EndingCheck{CheckID: id, LogRef: src})
			continue
		}
		dstName := filepath.Base(resolvedSrc)
		if dstName == "" || dstName == "." || dstName == "/" || seenNames[dstName] {
			suffix := ".log"
			if strings.HasSuffix(resolvedSrc, ".triage.log") {
				suffix = ".triage.log"
			}
			dstName = fmt.Sprintf("%02d-%s%s", idx, sanitizeLogComponent(id), suffix)
		}
		seenNames[dstName] = true
		dst := filepath.Join(logsDir, dstName)
		wholeBody := body
		if strings.HasSuffix(resolvedSrc, ".triage.log") && strings.HasSuffix(dstName, ".triage.log") {
			srcWhole := strings.TrimSuffix(resolvedSrc, ".triage.log") + ".log"
			if wBody, wErr := os.ReadFile(srcWhole); wErr == nil {
				dstWhole := strings.TrimSuffix(dst, ".triage.log") + ".log"
				copies = append(copies, pendingLogCopy{Path: dstWhole, Body: wBody})
				body = []byte(strings.ReplaceAll(string(body), srcWhole, dstWhole))
				wholeBody = wBody
			}
		}
		copies = append(copies, pendingLogCopy{Path: dst, Body: body})
		failing := readTriageString(string(wholeBody))
		if len(failing) == 0 && len(wholeBody) != len(body) {
			failing = readTriageString(string(body))
		}
		if len(failing) == 0 {
			excerpts[id] = fixerLogExcerpt(wholeBody)
		}
		checks = append(checks, EndingCheck{CheckID: id, LogRef: dst, Failing: failing})
	}
	tipSummary := ""
	if latestTipCheck != nil {
		tipSummary = fixer.FormatTipCheckSummary(*latestTipCheck)
	}
	reproSection := fixer.FormatNarrowReproSection(allChecksAndSelectors)
	crossFixerSection := fixer.FormatCrossFixerSection(crossEntries)

	var sections []string
	if tipSummary != "" {
		sections = append(sections, tipSummary)
	}
	if reproSection != "" {
		sections = append(sections, reproSection)
	}
	if crossFixerSection != "" {
		sections = append(sections, crossFixerSection)
	}
	if len(checks) > 0 {
		var fb strings.Builder
		fb.WriteString(strings.TrimRight(fixerFailureSummary(checks, excerpts), "\n"))
		fb.WriteString("\n\nFailing trunk checks, with each one's output kept with this run:\n")
		for _, c := range checks {
			if c.LogRef != "" {
				fmt.Fprintf(&fb, "- `%s`: %s\n", c.CheckID, c.LogRef)
			}
		}
		sections = append(sections, strings.TrimRight(fb.String(), "\n"))
	}
	if len(sections) == 0 {
		return "", nil, nil
	}
	return strings.Join(sections, "\n\n"), copies, nil
}
