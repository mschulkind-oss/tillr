package loops

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// DocDriftOptions parameterizes one execution of RunDocDriftAudit.
type DocDriftOptions struct {
	RepoRoot         string
	VantageBin       string
	RepoGatePath     string
	CitationBase     string
	CitationHead     string
	AutoFileFindings bool
	RunCmd           CommandRunner
}

// DocDriftCheckResult records the outcome of one underlying doc-drift check.
type DocDriftCheckResult struct {
	CheckID      string `json:"check_id"`
	Status       string `json:"status"` // "ok", "failed", "skipped"
	Command      string `json:"command,omitempty"`
	FindingCount int    `json:"finding_count"`
	Output       string `json:"output,omitempty"`
}

// DocDriftFinding records one surfaced documentation drift, link/anchor,
// commit-SHA citation, or scratch-path hygiene defect.
type DocDriftFinding struct {
	Kind        string `json:"kind"` // "vantage-check", "scratch", "design-citations", "citations"
	Severity    string `json:"severity,omitempty"`
	Path        string `json:"path,omitempty"`
	Line        int    `json:"line,omitempty"`
	Rule        string `json:"rule,omitempty"`
	Title       string `json:"title"`
	Summary     string `json:"summary"`
	Fingerprint string `json:"fingerprint"`
	ItemID      string `json:"item_id,omitempty"`
	Resolution  string `json:"resolution,omitempty"` // "linked-existing", "filed-new"
}

// DocDriftScanReport is the typed doc_drift_scan evidence payload.
type DocDriftScanReport struct {
	ScannedAt      int64                 `json:"scanned_at"`
	TargetsChecked []string              `json:"targets_checked"`
	ChecksRun      []DocDriftCheckResult `json:"checks_run"`
	Findings       []DocDriftFinding     `json:"findings"`
}

// DocDriftRunResult captures a full doc-drift-audit cycle execution.
type DocDriftRunResult struct {
	Cycle  Cycle              `json:"cycle"`
	Report DocDriftScanReport `json:"report"`
	Verify VerifyResult       `json:"verify"`
}

type vantageCheckFinding struct {
	File     string `json:"file"`
	Line     any    `json:"line"`
	Column   any    `json:"column"`
	Severity string `json:"severity"`
	Rule     string `json:"rule"`
	Message  string `json:"message"`
}

type vantageCheckReport struct {
	Tool     string                `json:"tool"`
	Version  string                `json:"version"`
	Findings []vantageCheckFinding `json:"findings"`
	Failures []map[string]any      `json:"failures"`
}

// RunDocDriftAudit executes one full doc-drift-audit cycle: starts the cycle,
// runs vantage-check and configured gate doc checks, optionally links or files
// deduplicated follow-up items for surfaced drift findings, records
// doc_drift_scan evidence, and closes the cycle.
func RunDocDriftAudit(
	ctx context.Context,
	s *store.Store,
	cfg Config,
	opts DocDriftOptions,
	actor string,
	now time.Time,
) (DocDriftRunResult, error) {
	if s == nil {
		return DocDriftRunResult{}, errors.New("loops: store is required")
	}
	if strings.TrimSpace(actor) == "" {
		actor = "tillr-audit"
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	cycle, err := startOrResumeCycle(ctx, s, cfg, json.RawMessage(`{}`), now)
	if err != nil {
		return DocDriftRunResult{}, err
	}

	report, err := ScanDocDrift(ctx, cfg, opts, now)
	if err != nil {
		return DocDriftRunResult{Cycle: cycle}, err
	}

	if opts.AutoFileFindings && len(report.Findings) > 0 {
		tracked, err := TrackDocDriftFindings(ctx, s, report.Findings, now)
		if err != nil {
			return DocDriftRunResult{Cycle: cycle, Report: report}, err
		}
		report.Findings = tracked
	}

	reportBytes, err := json.Marshal(report)
	if err != nil {
		return DocDriftRunResult{Cycle: cycle, Report: report}, fmt.Errorf("loops: encoding doc_drift_scan: %w", err)
	}
	if _, err := RecordEvidence(ctx, s, cycle.CycleID, "doc_drift_scan", reportBytes, now); err != nil {
		return DocDriftRunResult{Cycle: cycle, Report: report}, err
	}

	res, err := CloseCycle(ctx, s, cycle.CycleID, actor, now)
	if err != nil {
		return DocDriftRunResult{Cycle: cycle, Report: report, Verify: res}, err
	}
	cycle.State = res.State
	closedAt := res.CheckedAt
	cycle.ClosedAt = &closedAt
	cycle.ClosedBy = actor
	return DocDriftRunResult{
		Cycle:  cycle,
		Report: report,
		Verify: res,
	}, nil
}

// ScanDocDrift runs vantage-check and configured gate doc checks (scratch,
// design-citations, citations) against repoRoot and returns a structured report.
func ScanDocDrift(ctx context.Context, cfg Config, opts DocDriftOptions, now time.Time) (DocDriftScanReport, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	repoRoot := strings.TrimSpace(opts.RepoRoot)
	if repoRoot == "" {
		repoRoot = "."
	}
	runCmd := opts.RunCmd
	if runCmd == nil {
		runCmd = defaultCommandRunner
	}

	targets := []string{"README.md", "docs"}
	if cfg.DocDriftAudit != nil && len(cfg.DocDriftAudit.Targets) > 0 {
		targets = append([]string(nil), cfg.DocDriftAudit.Targets...)
	}
	gateChecks := []string{"scratch", "design-citations", "citations"}
	if cfg.DocDriftAudit != nil && len(cfg.DocDriftAudit.GateChecks) > 0 {
		gateChecks = append([]string(nil), cfg.DocDriftAudit.GateChecks...)
	}

	vantageBin := strings.TrimSpace(opts.VantageBin)
	if vantageBin == "" && cfg.DocDriftAudit != nil {
		vantageBin = strings.TrimSpace(cfg.DocDriftAudit.VantageBin)
	}
	repoGatePath := strings.TrimSpace(opts.RepoGatePath)
	if repoGatePath == "" && cfg.DocDriftAudit != nil {
		repoGatePath = strings.TrimSpace(cfg.DocDriftAudit.RepoGatePath)
	}
	if repoGatePath == "" {
		repoGatePath = "tools/gate/repo-gate"
	}

	report := DocDriftScanReport{
		ScannedAt:      now.UnixMilli(),
		TargetsChecked: []string{},
		ChecksRun:      []DocDriftCheckResult{},
		Findings:       []DocDriftFinding{},
	}

	var existingTargets []string
	for _, t := range targets {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		report.TargetsChecked = append(report.TargetsChecked, t)
		if _, err := os.Stat(resolveRepoPath(repoRoot, t)); err != nil {
			f := normalizeDocDriftFinding(DocDriftFinding{
				Kind:     "vantage-check",
				Severity: "error",
				Path:     filepath.ToSlash(t),
				Rule:     "missing-target",
				Title:    fmt.Sprintf("Doc target missing: %s", filepath.ToSlash(t)),
				Summary:  sanitizeDocDriftOutput(fmt.Sprintf("Configured doc-drift target %q could not be stat'd: %v", t, err), repoRoot),
			})
			report.Findings = append(report.Findings, f)
			continue
		}
		existingTargets = append(existingTargets, t)
	}

	// 1. Run vantage-check across existing targets.
	vantageRes, vantageFindings := runVantageCheck(ctx, repoRoot, vantageBin, existingTargets, runCmd)
	report.ChecksRun = append(report.ChecksRun, vantageRes)
	report.Findings = append(report.Findings, vantageFindings...)

	// 2. Run gate doc checks (scratch, design-citations, citations).
	for _, chk := range gateChecks {
		chkRes, chkFindings := runGateDocCheck(ctx, repoRoot, repoGatePath, chk, cfg.DocDriftAudit, opts, runCmd)
		report.ChecksRun = append(report.ChecksRun, chkRes)
		report.Findings = append(report.Findings, chkFindings...)
	}

	sort.Slice(report.Findings, func(i, j int) bool {
		if report.Findings[i].Kind != report.Findings[j].Kind {
			return report.Findings[i].Kind < report.Findings[j].Kind
		}
		if report.Findings[i].Path != report.Findings[j].Path {
			return report.Findings[i].Path < report.Findings[j].Path
		}
		return report.Findings[i].Title < report.Findings[j].Title
	})
	return report, nil
}

func runVantageCheck(
	ctx context.Context,
	repoRoot string,
	vantageBin string,
	targets []string,
	runCmd CommandRunner,
) (DocDriftCheckResult, []DocDriftFinding) {
	if len(targets) == 0 {
		return DocDriftCheckResult{
			CheckID: "vantage-check",
			Status:  "skipped",
			Output:  "no existing doc targets to check",
		}, nil
	}
	bin := vantageBin
	var args []string
	if bin == "" {
		bin = "uvx"
		args = append(args, "vantage-check")
	}
	args = append(args, "check", "--format", "json")
	args = append(args, targets...)
	cmdStr := bin + " " + strings.Join(args, " ")

	out, err := runCmd(ctx, repoRoot, bin, args...)
	findings := parseVantageOutput(out, err, repoRoot)
	status := "ok"
	if err != nil || len(findings) > 0 {
		status = "failed"
	}
	return DocDriftCheckResult{
		CheckID:      "vantage-check",
		Status:       status,
		Command:      sanitizeDocDriftOutput(cmdStr, repoRoot),
		FindingCount: len(findings),
		Output:       truncateOutput(sanitizeDocDriftOutput(out, repoRoot)),
	}, findings
}

func parseVantageOutput(out string, runErr error, repoRoot string) []DocDriftFinding {
	trimmed := strings.TrimSpace(out)
	var findings []DocDriftFinding
	if start := strings.Index(trimmed, "{"); start >= 0 {
		if end := strings.LastIndex(trimmed, "}"); end > start {
			var rep vantageCheckReport
			if err := json.Unmarshal([]byte(trimmed[start:end+1]), &rep); err == nil {
				for _, vf := range rep.Findings {
					sev := strings.ToLower(strings.TrimSpace(vf.Severity))
					if runErr == nil && sev == "warning" {
						continue
					}
					if sev == "" {
						sev = "error"
					}
					path := filepath.ToSlash(strings.TrimSpace(vf.File))
					rule := strings.TrimSpace(vf.Rule)
					if rule == "" {
						rule = "vantage-check"
					}
					line := toVantageLine(vf.Line)
					title := fmt.Sprintf("Doc link/anchor drift (%s): %s", rule, path)
					if path == "" {
						title = fmt.Sprintf("Doc link/anchor drift (%s)", rule)
					}
					summary := sanitizeDocDriftOutput(strings.TrimSpace(vf.Message), repoRoot)
					if summary == "" {
						summary = title
					}
					if line > 0 && path != "" {
						summary = fmt.Sprintf("%s:%d: %s", path, line, summary)
					}
					findings = append(findings, normalizeDocDriftFinding(DocDriftFinding{
						Kind:     "vantage-check",
						Severity: sev,
						Path:     path,
						Line:     line,
						Rule:     rule,
						Title:    sanitizeDocDriftOutput(title, repoRoot),
						Summary:  summary,
					}))
				}
				for i, fail := range rep.Failures {
					msg := fmt.Sprintf("%v", fail)
					if m, ok := fail["message"].(string); ok && strings.TrimSpace(m) != "" {
						msg = m
					}
					path, _ := fail["file"].(string)
					path = filepath.ToSlash(strings.TrimSpace(path))
					title := fmt.Sprintf("vantage-check failure: %s", path)
					if path == "" {
						title = fmt.Sprintf("vantage-check failure #%d", i+1)
					}
					findings = append(findings, normalizeDocDriftFinding(DocDriftFinding{
						Kind:     "vantage-check",
						Severity: "error",
						Path:     path,
						Rule:     "failure",
						Title:    sanitizeDocDriftOutput(title, repoRoot),
						Summary:  sanitizeDocDriftOutput(msg, repoRoot),
					}))
				}
				if len(findings) > 0 || runErr == nil {
					return findings
				}
			}
		}
	}
	if runErr != nil {
		summary := sanitizeDocDriftOutput(firstLineOrErr(out, runErr), repoRoot)
		findings = append(findings, normalizeDocDriftFinding(DocDriftFinding{
			Kind:     "vantage-check",
			Severity: "error",
			Rule:     "command-error",
			Title:    "vantage-check execution failed",
			Summary:  summary,
		}))
	}
	return findings
}

func runGateDocCheck(
	ctx context.Context,
	repoRoot string,
	repoGatePath string,
	checkID string,
	cfg *DocDriftAuditConfig,
	opts DocDriftOptions,
	runCmd CommandRunner,
) (DocDriftCheckResult, []DocDriftFinding) {
	gateBin := resolveRepoPath(repoRoot, repoGatePath)
	args := []string{checkID}

	if checkID == "citations" {
		head := strings.TrimSpace(opts.CitationHead)
		if head == "" && cfg != nil {
			head = strings.TrimSpace(cfg.CitationHead)
		}
		if head == "" {
			head = "HEAD"
		}
		base := strings.TrimSpace(opts.CitationBase)
		if base == "" && cfg != nil {
			base = strings.TrimSpace(cfg.CitationBase)
		}
		if base == "" {
			if _, err := runCmd(ctx, repoRoot, "git", "rev-parse", "--verify", "HEAD~50"); err == nil {
				base = "HEAD~50"
			} else if rootOut, err := runCmd(ctx, repoRoot, "git", "rev-list", "--max-parents=0", head); err == nil {
				lines := strings.Fields(rootOut)
				if len(lines) > 0 {
					base = lines[0]
				}
			}
		}
		if base == "" {
			return DocDriftCheckResult{
				CheckID: checkID,
				Status:  "skipped",
				Output:  "no citation base revision available",
			}, nil
		}
		args = append(args, base, head)
	}

	cmdStr := sanitizeDocDriftOutput(repoGatePath+" "+strings.Join(args, " "), repoRoot)
	out, err := runCmd(ctx, repoRoot, gateBin, args...)
	if err == nil {
		return DocDriftCheckResult{
			CheckID: checkID,
			Status:  "ok",
			Command: cmdStr,
			Output:  truncateOutput(sanitizeDocDriftOutput(out, repoRoot)),
		}, nil
	}

	findings := parseGateDocCheckOutput(checkID, out, err, repoRoot)
	return DocDriftCheckResult{
		CheckID:      checkID,
		Status:       "failed",
		Command:      cmdStr,
		FindingCount: len(findings),
		Output:       truncateOutput(sanitizeDocDriftOutput(out, repoRoot)),
	}, findings
}

func parseGateDocCheckOutput(checkID, out string, runErr error, repoRoot string) []DocDriftFinding {
	sanitized := sanitizeDocDriftOutput(out, repoRoot)
	var findings []DocDriftFinding
	for _, rawLine := range strings.Split(sanitized, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		path := extractDocPathFromGateLine(line)
		title := fmt.Sprintf("Gate doc check %s violation", checkID)
		if path != "" {
			title = fmt.Sprintf("Gate doc check %s violation: %s", checkID, path)
		}
		findings = append(findings, normalizeDocDriftFinding(DocDriftFinding{
			Kind:     checkID,
			Severity: "error",
			Path:     path,
			Rule:     checkID,
			Title:    title,
			Summary:  line,
		}))
	}
	if len(findings) == 0 {
		findings = append(findings, normalizeDocDriftFinding(DocDriftFinding{
			Kind:     checkID,
			Severity: "error",
			Rule:     checkID,
			Title:    fmt.Sprintf("Gate doc check %s failed", checkID),
			Summary:  sanitizeDocDriftOutput(firstLineOrErr(sanitized, runErr), repoRoot),
		}))
	}
	return findings
}

func sanitizeDocDriftOutput(out, repoRoot string) string {
	s := sanitizeRepoOutput(out, repoRoot)
	s = strings.ReplaceAll(s, ".yolo/durable/", "<durable-scratch>/")
	s = strings.ReplaceAll(s, ".yolo/durable", "<durable-scratch>")
	s = strings.ReplaceAll(s, "$YOLO_DURABLE_DIR", "<DURABLE_SCRATCH_DIR>")
	return s
}

func extractDocPathFromGateLine(line string) string {
	// Gate outputs commonly begin with "<path>:<line>: ..." or "<path>: ...".
	if idx := strings.Index(line, ":"); idx > 0 {
		cand := strings.TrimSpace(line[:idx])
		if strings.HasSuffix(cand, ".md") || strings.Contains(cand, "/") {
			return filepath.ToSlash(cand)
		}
	}
	for _, tok := range strings.Fields(line) {
		tok = strings.Trim(tok, ":,()[]\"'")
		if strings.HasSuffix(tok, ".md") {
			return filepath.ToSlash(tok)
		}
	}
	return ""
}

// TrackDocDriftFindings links each surfaced doc-drift finding to an existing open
// item or files a deduplicated follow-up item in .tillr/state.db.
func TrackDocDriftFindings(ctx context.Context, s *store.Store, findings []DocDriftFinding, now time.Time) ([]DocDriftFinding, error) {
	if s == nil {
		return nil, errors.New("loops: store is required")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	out := make([]DocDriftFinding, len(findings))
	copy(out, findings)

	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		r := tx.Reader()
		if !tableExists(r, "items") {
			return errors.New("loops: items table does not exist in store; cannot track doc-drift findings")
		}
		defRec, err := definition.ForReader(r)
		if err != nil {
			return fmt.Errorf("loops: loading charter definition: %w", err)
		}
		readyState := defRec.Parsed.Ready
		if strings.TrimSpace(readyState) == "" {
			readyState = "in-queue"
		}

		hasFindingCol := columnExistsReader(r, "items", "finding")
		hasTaskCol := columnExistsReader(r, "items", "task")
		hasIntakeCol := columnExistsReader(r, "items", "intake_source")
		hasUpdatedCol := columnExistsReader(r, "items", "updated_at")

		for i := range out {
			f := normalizeDocDriftFinding(out[i])
			if strings.TrimSpace(f.ItemID) != "" {
				out[i] = f
				continue
			}

			marker := "doc-drift:" + f.Fingerprint
			existingID, found, err := findOpenTrackingItem(r, defRec.Parsed, marker, f.Title, hasFindingCol)
			if err != nil {
				return err
			}
			if found {
				f.ItemID = existingID
				f.Resolution = "linked-existing"
				out[i] = f
				continue
			}

			itemID := makeDocDriftItemID(f.Fingerprint)
			var collision int
			if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id = ?`, itemID).Scan(&collision); err == nil && collision > 0 {
				itemID = makeDocDriftItemID(fmt.Sprintf("%s:%d", f.Fingerprint, now.UnixMilli()))
			}

			cols := []string{"item_id", "title", "state"}
			vals := []any{itemID, f.Title, readyState}
			if hasTaskCol {
				cols = append(cols, "task")
				vals = append(vals, f.Summary)
			}
			if hasFindingCol {
				cols = append(cols, "finding")
				vals = append(vals, marker)
			}
			if hasIntakeCol {
				cols = append(cols, "intake_source")
				vals = append(vals, "generated")
			}
			if hasUpdatedCol {
				cols = append(cols, "updated_at")
				vals = append(vals, now.UnixMilli())
			}

			placeholders := make([]string, len(cols))
			for j := range cols {
				placeholders[j] = "?"
			}
			q := fmt.Sprintf(`INSERT INTO items (%s) VALUES (%s)`, strings.Join(cols, ", "), strings.Join(placeholders, ", "))
			if _, err := tx.Exec(q, vals...); err != nil {
				return fmt.Errorf("loops: filing doc-drift item for %s: %w", f.Title, err)
			}
			f.ItemID = itemID
			f.Resolution = "filed-new"
			out[i] = f
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func evalDocDriftEvidenceValid(latestByKind map[string]map[string]any) (bool, string, string) {
	scanObj, ok := latestByKind["doc_drift_scan"]
	if !ok {
		return false,
			"doc_drift_scan evidence is not recorded",
			"record doc_drift_scan evidence with scanned_at, targets_checked, checks_run, and findings"
	}
	if _, ok := scanObj["targets_checked"].([]any); !ok {
		return false,
			"doc_drift_scan.targets_checked must be a JSON array",
			"record targets_checked as an array of checked Markdown paths"
	}
	if _, ok := scanObj["checks_run"].([]any); !ok {
		return false,
			"doc_drift_scan.checks_run must be a JSON array",
			"record checks_run as an array of check results"
	}
	rawFindings, ok := scanObj["findings"].([]any)
	if !ok {
		return false,
			"doc_drift_scan.findings must be a JSON array",
			"record findings as an array (empty [] when no drift is found)"
	}

	var problems []string
	for i, raw := range rawFindings {
		m, ok := raw.(map[string]any)
		if !ok {
			problems = append(problems, fmt.Sprintf("findings[%d] is not a JSON object", i))
			continue
		}
		kind, _ := m["kind"].(string)
		if strings.TrimSpace(kind) == "" {
			problems = append(problems, fmt.Sprintf("findings[%d] missing kind", i))
		}
		title, _ := m["title"].(string)
		if strings.TrimSpace(title) == "" {
			problems = append(problems, fmt.Sprintf("findings[%d] missing title", i))
		}
		fp, _ := m["fingerprint"].(string)
		if strings.TrimSpace(fp) == "" {
			problems = append(problems, fmt.Sprintf("findings[%d] missing fingerprint", i))
		}
	}
	if len(problems) > 0 {
		return false,
			fmt.Sprintf("invalid doc_drift_scan finding evidence: %s", strings.Join(problems, "; ")),
			"include kind, title, and fingerprint on every doc_drift_scan finding"
	}
	return true, "", ""
}

func evalDocDriftFindingsTracked(
	r *store.Reader,
	latestByKind map[string]map[string]any,
	allByKind map[string][]map[string]any,
) (bool, string, string) {
	scanObj, ok := latestByKind["doc_drift_scan"]
	if !ok {
		return false,
			"doc_drift_scan evidence is not recorded",
			"record doc_drift_scan evidence before closing"
	}
	rawFindings, ok := scanObj["findings"].([]any)
	if !ok {
		return false,
			"doc_drift_scan.findings must be a JSON array",
			"record findings as an array (empty [] when no drift is found)"
	}
	if len(rawFindings) == 0 {
		return true, "", ""
	}

	linkedByFP := map[string]string{}
	for _, linkObj := range allByKind["doc_drift_links"] {
		if m, ok := linkObj["links"].(map[string]any); ok {
			for k, v := range m {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					linkedByFP[strings.TrimSpace(k)] = strings.TrimSpace(s)
				}
			}
		}
	}

	defRec, defErr := definition.ForReader(r)
	hasItems := tableExists(r, "items")

	var problems []string
	for i, raw := range rawFindings {
		m, ok := raw.(map[string]any)
		if !ok {
			problems = append(problems, fmt.Sprintf("findings[%d] is not a JSON object", i))
			continue
		}
		fp, _ := m["fingerprint"].(string)
		fp = strings.TrimSpace(fp)
		label := fp
		if label == "" {
			label = fmt.Sprintf("findings[%d]", i)
		}
		itemID, _ := m["item_id"].(string)
		itemID = strings.TrimSpace(itemID)
		if itemID == "" && fp != "" {
			itemID = linkedByFP[fp]
		}
		if itemID == "" {
			problems = append(problems, fmt.Sprintf("%s has no linked open item_id", label))
			continue
		}
		if !hasItems {
			problems = append(problems, fmt.Sprintf("%s references %s but items table does not exist in store", label, itemID))
			continue
		}
		var state string
		err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, itemID).Scan(&state)
		if errors.Is(err, sql.ErrNoRows) {
			problems = append(problems, fmt.Sprintf("%s references unknown item_id %q", label, itemID))
			continue
		}
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s lookup for %q failed: %v", label, itemID, err))
			continue
		}
		if defErr == nil && isItemTerminalState(defRec.Parsed, state) {
			problems = append(problems, fmt.Sprintf("%s references closed/finished item %q (state=%s)", label, itemID, state))
			continue
		}
		if defErr != nil && isFallbackTerminalState(state) {
			problems = append(problems, fmt.Sprintf("%s references closed/finished item %q (state=%s)", label, itemID, state))
			continue
		}
	}

	if len(problems) > 0 {
		sort.Strings(problems)
		return false,
			fmt.Sprintf("untracked or invalid doc-drift finding(s): %s", strings.Join(problems, "; ")),
			"link every surfaced doc-drift finding to an existing open item_id or file a deduplicated follow-up item in .tillr/state.db before closing"
	}
	return true, "", ""
}

func normalizeDocDriftFinding(f DocDriftFinding) DocDriftFinding {
	f.Kind = strings.TrimSpace(f.Kind)
	f.Path = filepath.ToSlash(strings.TrimSpace(f.Path))
	f.Rule = strings.TrimSpace(f.Rule)
	f.Title = strings.TrimSpace(f.Title)
	f.Summary = strings.TrimSpace(f.Summary)
	if f.Title == "" {
		f.Title = f.Kind
	}
	if f.Summary == "" {
		f.Summary = f.Title
	}
	if f.Fingerprint == "" {
		sum := sha256.Sum256([]byte(f.Kind + "|" + f.Path + "|" + f.Rule + "|" + f.Title))
		f.Fingerprint = hex.EncodeToString(sum[:6])
	}
	return f
}

func makeDocDriftItemID(fingerprint string) string {
	sum := sha256.Sum256([]byte("doc-drift|" + fingerprint))
	return "item-doc-drift-" + hex.EncodeToString(sum[:5])
}

func toVantageLine(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	case string:
		if i, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
			return i
		}
	}
	return 0
}
