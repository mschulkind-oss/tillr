package loops

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// CommandRunner executes a subprocess command and returns its combined output.
type CommandRunner func(ctx context.Context, dir, name string, args ...string) (string, error)

// DeepDiveOptions parameterizes one execution of RunDeepDiveAudit.
type DeepDiveOptions struct {
	RepoRoot         string
	Packages         []string
	ReferenceDocs    []string
	SMSpecs          []SMSpecTarget
	SwitchPackages   []string
	CodeAnchors      []CodeAnchorCheck
	MaxDocAgeDays    int
	StatemapBin      string
	AutoFileFindings bool
	ExtraFindings    []DeepDiveFinding
	CommandRunner    CommandRunner
}

// DeepDiveScope records the target scope declared for a deep-dive-audit cycle.
type DeepDiveScope struct {
	Packages       []string `json:"packages"`
	ReferenceDocs  []string `json:"reference_docs"`
	SMSpecs        []string `json:"sm_specs"`
	SwitchPackages []string `json:"switch_packages,omitempty"`
}

// StatemapSpecResult captures the check and drift outputs for one .sm spec.
type StatemapSpecResult struct {
	Spec           string   `json:"spec"`
	CheckOK        bool     `json:"check_ok"`
	CheckOutput    string   `json:"check_output,omitempty"`
	ExportMDOK     bool     `json:"export_md_ok"`
	ExportMDOut    string   `json:"export_md_out,omitempty"`
	ExportMDOutput string   `json:"export_md_output,omitempty"`
	GenGoOK        bool     `json:"gen_go_ok"`
	GenGoOut       string   `json:"gen_go_out,omitempty"`
	GenGoOutput    string   `json:"gen_go_output,omitempty"`
	Commands       []string `json:"commands,omitempty"`
}

// StatemapResults is the typed statemap_results evidence payload.
type StatemapResults struct {
	Status       string               `json:"status"` // "ok", "drift", "failed", "na"
	NAReason     string               `json:"na_reason,omitempty"`
	SpecsChecked int                  `json:"specs_checked"`
	Results      []StatemapSpecResult `json:"results"`
}

// DocFreshnessResult records existence and frontmatter freshness for one reference doc.
type DocFreshnessResult struct {
	Path    string `json:"path"`
	Exists  bool   `json:"exists"`
	Updated string `json:"updated,omitempty"`
	AgeDays int    `json:"age_days,omitempty"`
	Stale   bool   `json:"stale"`
	Error   string `json:"error,omitempty"`
}

// CodeAnchorResult records verification of symbols shared between a reference doc and source file.
type CodeAnchorResult struct {
	ID            string   `json:"id"`
	Doc           string   `json:"doc"`
	File          string   `json:"file"`
	Symbols       []string `json:"symbols"`
	MissingInFile []string `json:"missing_in_file,omitempty"`
	MissingInDoc  []string `json:"missing_in_doc,omitempty"`
	OK            bool     `json:"ok"`
	Error         string   `json:"error,omitempty"`
}

// DeepDiveFinding is one latent structural defect or drift finding surfaced by deep-dive-audit.
type DeepDiveFinding struct {
	ID          string `json:"id"`
	Fingerprint string `json:"fingerprint"`
	Kind        string `json:"kind"`
	Severity    string `json:"severity"`
	Target      string `json:"target"`
	Title       string `json:"title"`
	Summary     string `json:"summary"`
	ItemID      string `json:"item_id,omitempty"`
	Resolution  string `json:"resolution,omitempty"` // "linked-existing", "filed-new", ""
}

// ReferenceAuditReport is the typed reference_audit evidence payload.
type ReferenceAuditReport struct {
	DocsChecked    []DocFreshnessResult `json:"docs_checked"`
	AnchorsChecked []CodeAnchorResult   `json:"anchors_checked"`
	Findings       []DeepDiveFinding    `json:"findings"`
}

// DeepDiveRunResult captures a full deep-dive-audit cycle execution.
type DeepDiveRunResult struct {
	Cycle          Cycle                `json:"cycle"`
	Scope          DeepDiveScope        `json:"scope"`
	Statemap       StatemapResults      `json:"statemap"`
	SwitchAudit    SwitchAuditResults   `json:"switch_audit"`
	ReferenceAudit ReferenceAuditReport `json:"reference_audit"`
	Verify         VerifyResult         `json:"verify"`
}

var (
	smPackageRe = regexp.MustCompile(`(?m)^\s*package\s+([A-Za-z_][A-Za-z0-9_]*)\s*$`)
	docUpdated  = regexp.MustCompile(`(?m)^updated:\s*"?([0-9]{4}-[0-9]{2}-[0-9]{2})"?\s*$`)
)

// RunDeepDiveAudit executes one full deep-dive-audit cycle: starts the cycle with
// declared scope, runs statemap check/export/gen drift verification (or records N/A),
// verifies reference doc freshness and code anchors, optionally links or files
// deduplicated items for surfaced findings, records all evidence, and closes the cycle.
func RunDeepDiveAudit(
	ctx context.Context,
	s *store.Store,
	cfg Config,
	opts DeepDiveOptions,
	actor string,
	now time.Time,
) (DeepDiveRunResult, error) {
	if s == nil {
		return DeepDiveRunResult{}, errors.New("loops: store is required")
	}
	if strings.TrimSpace(actor) == "" {
		actor = "tillr-audit"
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	repoRoot := strings.TrimSpace(opts.RepoRoot)
	if repoRoot == "" {
		repoRoot = "."
	}
	if absRoot, err := filepath.Abs(repoRoot); err == nil {
		repoRoot = absRoot
	}
	runner := opts.CommandRunner
	if runner == nil {
		runner = defaultCommandRunner
	}

	// Merge options over config defaults.
	var cfgDD DeepDiveAuditConfig
	if cfg.DeepDiveAudit != nil {
		cfgDD = *cfg.DeepDiveAudit
	}

	packages := nonNilStrings(cfgDD.Packages)
	if len(opts.Packages) > 0 {
		packages = nonNilStrings(opts.Packages)
	}
	refDocs := nonNilStrings(cfgDD.ReferenceDocs)
	if len(opts.ReferenceDocs) > 0 {
		refDocs = nonNilStrings(opts.ReferenceDocs)
	}
	smTargets := append([]SMSpecTarget(nil), cfgDD.SMSpecs...)
	if opts.SMSpecs != nil {
		smTargets = append([]SMSpecTarget(nil), opts.SMSpecs...)
	}
	var switchPackages []string
	if cfgDD.SwitchAudit != nil {
		switchPackages = nonNilStrings(cfgDD.SwitchAudit.Packages)
	}
	if opts.SwitchPackages != nil {
		switchPackages = nonNilStrings(opts.SwitchPackages)
	}
	anchors := append([]CodeAnchorCheck(nil), cfgDD.CodeAnchors...)
	if opts.CodeAnchors != nil {
		anchors = append([]CodeAnchorCheck(nil), opts.CodeAnchors...)
	}
	maxDocAgeDays := cfgDD.MaxDocAgeDays
	if opts.MaxDocAgeDays > 0 {
		maxDocAgeDays = opts.MaxDocAgeDays
	}
	statemapBin := strings.TrimSpace(opts.StatemapBin)
	if statemapBin == "" {
		statemapBin = strings.TrimSpace(cfgDD.StatemapBin)
	}

	smPaths := make([]string, 0, len(smTargets))
	for _, t := range smTargets {
		smPaths = append(smPaths, filepath.ToSlash(strings.TrimSpace(t.Spec)))
	}
	scope := DeepDiveScope{
		Packages:       packages,
		ReferenceDocs:  refDocs,
		SMSpecs:        smPaths,
		SwitchPackages: switchPackages,
	}

	triggerBytes, err := json.Marshal(scope)
	if err != nil {
		return DeepDiveRunResult{}, fmt.Errorf("loops: encoding deep-dive scope: %w", err)
	}
	cycle, err := startOrResumeCycle(ctx, s, cfg, triggerBytes, now)
	if err != nil {
		return DeepDiveRunResult{}, err
	}

	if _, err := RecordEvidence(ctx, s, cycle.CycleID, "audit_scope", triggerBytes, now); err != nil {
		return DeepDiveRunResult{Cycle: cycle, Scope: scope}, err
	}

	var findings []DeepDiveFinding

	// 1. Run statemap check, export --md --check, and gen --go --check.
	smRes, smFindings := runStatemapAudit(ctx, repoRoot, smTargets, statemapBin, runner)
	findings = append(findings, smFindings...)

	smBytes, err := json.Marshal(smRes)
	if err != nil {
		return DeepDiveRunResult{Cycle: cycle, Scope: scope}, fmt.Errorf("loops: encoding statemap_results: %w", err)
	}
	if _, err := RecordEvidence(ctx, s, cycle.CycleID, "statemap_results", smBytes, now); err != nil {
		return DeepDiveRunResult{Cycle: cycle, Scope: scope, Statemap: smRes}, err
	}

	// 1b. Scan core drain packages for hand-rolled Go routing switch statements.
	var switchRes SwitchAuditResults
	if len(switchPackages) > 0 || requiresEvidenceKind(cfg, "switch_audit_results") {
		switchRes = runSwitchAudit(repoRoot, switchPackages)
		if opts.AutoFileFindings && len(switchRes.Findings) > 0 {
			trackedSwitches, err := TrackSwitchAuditFindings(ctx, s, switchRes.Findings, now)
			if err != nil {
				return DeepDiveRunResult{
					Cycle:       cycle,
					Scope:       scope,
					Statemap:    smRes,
					SwitchAudit: switchRes,
				}, err
			}
			switchRes.Findings = trackedSwitches
		}
		saBytes, err := json.Marshal(switchRes)
		if err != nil {
			return DeepDiveRunResult{Cycle: cycle, Scope: scope, Statemap: smRes, SwitchAudit: switchRes}, fmt.Errorf("loops: encoding switch_audit_results: %w", err)
		}
		if _, err := RecordEvidence(ctx, s, cycle.CycleID, "switch_audit_results", saBytes, now); err != nil {
			return DeepDiveRunResult{Cycle: cycle, Scope: scope, Statemap: smRes, SwitchAudit: switchRes}, err
		}
	}

	// 2. Check reference doc freshness and code anchors.
	docResults, docFindings := auditReferenceDocs(repoRoot, refDocs, maxDocAgeDays, now)
	findings = append(findings, docFindings...)

	anchorResults, anchorFindings := auditCodeAnchors(repoRoot, anchors)
	findings = append(findings, anchorFindings...)

	for _, extra := range opts.ExtraFindings {
		findings = append(findings, normalizeFinding(extra))
	}

	// 3. Optionally link or deduplicated-file items for surfaced findings.
	if opts.AutoFileFindings && len(findings) > 0 {
		tracked, err := TrackDeepDiveFindings(ctx, s, findings, now)
		if err != nil {
			return DeepDiveRunResult{
				Cycle:    cycle,
				Scope:    scope,
				Statemap: smRes,
			}, err
		}
		findings = tracked
	}

	if findings == nil {
		findings = []DeepDiveFinding{}
	}
	refReport := ReferenceAuditReport{
		DocsChecked:    docResults,
		AnchorsChecked: anchorResults,
		Findings:       findings,
	}
	refBytes, err := json.Marshal(refReport)
	if err != nil {
		return DeepDiveRunResult{Cycle: cycle, Scope: scope, Statemap: smRes}, fmt.Errorf("loops: encoding reference_audit: %w", err)
	}
	if _, err := RecordEvidence(ctx, s, cycle.CycleID, "reference_audit", refBytes, now); err != nil {
		return DeepDiveRunResult{Cycle: cycle, Scope: scope, Statemap: smRes, ReferenceAudit: refReport}, err
	}

	verifyRes, closeErr := CloseCycle(ctx, s, cycle.CycleID, actor, now)
	if updated, err := GetCycle(ctx, s, cycle.CycleID); err == nil {
		cycle = updated
	}
	out := DeepDiveRunResult{
		Cycle:          cycle,
		Scope:          scope,
		Statemap:       smRes,
		SwitchAudit:    switchRes,
		ReferenceAudit: refReport,
		Verify:         verifyRes,
	}
	return out, closeErr
}

// TrackDeepDiveFindings links each unlinked finding to an existing open item in s
// matching its fingerprint or title, or files a newly deduplicated item in items.
func TrackDeepDiveFindings(ctx context.Context, s *store.Store, findings []DeepDiveFinding, now time.Time) ([]DeepDiveFinding, error) {
	if s == nil {
		return nil, errors.New("loops: store is required")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	out := make([]DeepDiveFinding, len(findings))
	copy(out, findings)

	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		r := tx.Reader()
		if !tableExists(r, "items") {
			return errors.New("loops: items table does not exist in store; cannot track deep-dive findings")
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
			f := normalizeFinding(out[i])
			if strings.TrimSpace(f.ItemID) != "" {
				out[i] = f
				continue
			}

			marker := "deep-dive:" + f.Fingerprint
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

			itemID := makeDeepDiveItemID(f.Fingerprint)
			// Avoid primary-key collision if a previously closed item used the same hash.
			var collision int
			if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id = ?`, itemID).Scan(&collision); err == nil && collision > 0 {
				itemID = makeDeepDiveItemID(fmt.Sprintf("%s:%d", f.Fingerprint, now.UnixMilli()))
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
				return fmt.Errorf("loops: filing deep-dive item for %s: %w", f.ID, err)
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

func findOpenTrackingItem(r *store.Reader, defRec definition.Definition, marker, title string, hasFindingCol bool) (string, bool, error) {
	if hasFindingCol {
		rows, err := r.Query(`SELECT item_id, state FROM items WHERE finding = ? ORDER BY item_id ASC`, marker)
		if err != nil {
			return "", false, fmt.Errorf("loops: searching open items by fingerprint: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var id, state string
			if err := rows.Scan(&id, &state); err != nil {
				return "", false, err
			}
			if !isItemTerminalState(defRec, state) {
				return id, true, nil
			}
		}
		if err := rows.Err(); err != nil {
			return "", false, err
		}
	}

	if strings.TrimSpace(title) != "" {
		rows, err := r.Query(`SELECT item_id, state FROM items WHERE title = ? ORDER BY item_id ASC`, title)
		if err != nil {
			return "", false, fmt.Errorf("loops: searching open items by title: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var id, state string
			if err := rows.Scan(&id, &state); err != nil {
				return "", false, err
			}
			if !isItemTerminalState(defRec, state) {
				return id, true, nil
			}
		}
		if err := rows.Err(); err != nil {
			return "", false, err
		}
	}
	return "", false, nil
}

func runStatemapAudit(
	ctx context.Context,
	repoRoot string,
	targets []SMSpecTarget,
	statemapBin string,
	runner CommandRunner,
) (StatemapResults, []DeepDiveFinding) {
	if len(targets) == 0 {
		return StatemapResults{
			Status:       "na",
			NAReason:     "no .sm transition specs declared for target scope",
			SpecsChecked: 0,
			Results:      []StatemapSpecResult{},
		}, nil
	}

	cmdName, baseArgs := resolveStatemapCommand(repoRoot, statemapBin)
	res := StatemapResults{
		Status:       "ok",
		SpecsChecked: len(targets),
		Results:      make([]StatemapSpecResult, 0, len(targets)),
	}
	var findings []DeepDiveFinding
	hasDrift := false
	hasFailed := false

	for _, t := range targets {
		specRel := filepath.ToSlash(strings.TrimSpace(t.Spec))
		specAbs := resolveRepoPath(repoRoot, specRel)
		sr := StatemapSpecResult{
			Spec: specRel,
		}

		// 1. statemap check <spec> --json
		checkArgs := append(append([]string(nil), baseArgs...), "check", specAbs, "--json")
		sr.Commands = append(sr.Commands, fmt.Sprintf("statemap check %s --json", specRel))
		checkOut, checkErr := runner(ctx, repoRoot, cmdName, checkArgs...)
		sr.CheckOutput = truncateOutput(sanitizeRepoOutput(checkOut, repoRoot))
		sr.CheckOK = checkErr == nil
		if checkErr != nil {
			hasFailed = true
			findings = append(findings, normalizeFinding(DeepDiveFinding{
				Kind:     "statemap-check",
				Severity: "high",
				Target:   specRel,
				Title:    fmt.Sprintf("statemap check failed for %s", specRel),
				Summary:  fmt.Sprintf("statemap check failed on %s: %s", specRel, firstLineOrErr(sr.CheckOutput, checkErr)),
			}))
		}

		// 2. statemap export --md <spec> --out <mdOut> --check
		mdOutRel := strings.TrimSpace(t.MdOut)
		if mdOutRel == "" {
			mdOutRel = defaultDocPathForSpec(specRel)
		}
		sr.ExportMDOut = filepath.ToSlash(mdOutRel)
		mdOutAbs := resolveRepoPath(repoRoot, mdOutRel)
		mdArgs := append(append([]string(nil), baseArgs...), "export", "--md", specAbs, "--out", mdOutAbs, "--check")
		mdCmdDisplay := fmt.Sprintf("statemap export --md %s --out %s --check", specRel, sr.ExportMDOut)
		if strings.TrimSpace(t.Template) != "" {
			mdArgs = append(mdArgs, "--template", resolveRepoPath(repoRoot, t.Template))
			mdCmdDisplay += " --template " + filepath.ToSlash(strings.TrimSpace(t.Template))
		}
		sr.Commands = append(sr.Commands, mdCmdDisplay)
		mdOut, mdErr := runner(ctx, repoRoot, cmdName, mdArgs...)
		sr.ExportMDOutput = truncateOutput(sanitizeRepoOutput(mdOut, repoRoot))
		sr.ExportMDOK = mdErr == nil
		if mdErr != nil {
			hasDrift = true
			findings = append(findings, normalizeFinding(DeepDiveFinding{
				Kind:     "statemap-md-drift",
				Severity: "medium",
				Target:   specRel,
				Title:    fmt.Sprintf("statemap Markdown drift for %s", specRel),
				Summary:  fmt.Sprintf("statemap export --md --check failed for %s -> %s: %s", specRel, sr.ExportMDOut, firstLineOrErr(sr.ExportMDOutput, mdErr)),
			}))
		}

		// 3. statemap gen --go <spec> --pkg <pkg> --out <goOut> --check
		goOutRel := strings.TrimSpace(t.GoOut)
		pkg := strings.TrimSpace(t.Package)
		if pkg == "" {
			pkg = detectSMPackage(specAbs)
		}
		if goOutRel == "" {
			defaultGo := filepath.ToSlash(filepath.Join(filepath.Dir(filepath.FromSlash(specRel)), "zz_generated_transitions.go"))
			if _, statErr := os.Stat(resolveRepoPath(repoRoot, defaultGo)); statErr == nil || pkg != "" {
				goOutRel = defaultGo
			}
		}
		if goOutRel != "" {
			sr.GenGoOut = filepath.ToSlash(goOutRel)
			if pkg == "" {
				pkg = filepath.Base(filepath.Dir(filepath.FromSlash(goOutRel)))
			}
			goArgs := append(append([]string(nil), baseArgs...), "gen", "--go", specAbs, "--pkg", pkg, "--out", resolveRepoPath(repoRoot, goOutRel), "--check")
			sr.Commands = append(sr.Commands, fmt.Sprintf("statemap gen --go %s --pkg %s --out %s --check", specRel, pkg, sr.GenGoOut))
			goOut, goErr := runner(ctx, repoRoot, cmdName, goArgs...)
			sr.GenGoOutput = truncateOutput(sanitizeRepoOutput(goOut, repoRoot))
			sr.GenGoOK = goErr == nil
			if goErr != nil {
				hasDrift = true
				findings = append(findings, normalizeFinding(DeepDiveFinding{
					Kind:     "statemap-go-drift",
					Severity: "high",
					Target:   specRel,
					Title:    fmt.Sprintf("statemap Go codegen drift for %s", specRel),
					Summary:  fmt.Sprintf("statemap gen --go --check failed for %s -> %s: %s", specRel, sr.GenGoOut, firstLineOrErr(sr.GenGoOutput, goErr)),
				}))
			}
		} else {
			sr.GenGoOK = true
		}

		res.Results = append(res.Results, sr)
	}

	switch {
	case hasFailed:
		res.Status = "failed"
	case hasDrift:
		res.Status = "drift"
	default:
		res.Status = "ok"
	}
	return res, findings
}

func auditReferenceDocs(repoRoot string, docs []string, maxAgeDays int, now time.Time) ([]DocFreshnessResult, []DeepDiveFinding) {
	results := make([]DocFreshnessResult, 0, len(docs))
	var findings []DeepDiveFinding
	for _, rawPath := range docs {
		docPath := filepath.ToSlash(strings.TrimSpace(rawPath))
		abs := resolveRepoPath(repoRoot, docPath)
		data, err := os.ReadFile(abs)
		if err != nil {
			results = append(results, DocFreshnessResult{
				Path:   docPath,
				Exists: false,
				Error:  err.Error(),
			})
			findings = append(findings, normalizeFinding(DeepDiveFinding{
				Kind:     "doc-missing",
				Severity: "medium",
				Target:   docPath,
				Title:    fmt.Sprintf("Reference doc missing: %s", docPath),
				Summary:  fmt.Sprintf("Declared reference doc %s could not be read: %v", docPath, err),
			}))
			continue
		}

		dr := DocFreshnessResult{
			Path:   docPath,
			Exists: true,
		}
		if updatedStr := parseFrontmatterUpdated(string(data)); updatedStr != "" {
			dr.Updated = updatedStr
			if parsed, err := time.Parse("2006-01-02", updatedStr); err == nil {
				age := int(now.UTC().Sub(parsed).Hours() / 24)
				if age < 0 {
					age = 0
				}
				dr.AgeDays = age
				if maxAgeDays > 0 && age > maxAgeDays {
					dr.Stale = true
					findings = append(findings, normalizeFinding(DeepDiveFinding{
						Kind:     "doc-stale",
						Severity: "low",
						Target:   docPath,
						Title:    fmt.Sprintf("Reference doc stale (%d days): %s", age, docPath),
						Summary:  fmt.Sprintf("Reference doc %s was last updated on %s (%d days old, max %d days)", docPath, updatedStr, age, maxAgeDays),
					}))
				}
			}
		}
		results = append(results, dr)
	}
	return results, findings
}

func auditCodeAnchors(repoRoot string, anchors []CodeAnchorCheck) ([]CodeAnchorResult, []DeepDiveFinding) {
	results := make([]CodeAnchorResult, 0, len(anchors))
	var findings []DeepDiveFinding
	for _, a := range anchors {
		docPath := filepath.ToSlash(strings.TrimSpace(a.Doc))
		filePath := filepath.ToSlash(strings.TrimSpace(a.File))
		res := CodeAnchorResult{
			ID:      a.ID,
			Doc:     docPath,
			File:    filePath,
			Symbols: append([]string(nil), a.Symbols...),
			OK:      true,
		}

		fileBytes, fileErr := os.ReadFile(resolveRepoPath(repoRoot, filePath))
		docBytes, docErr := os.ReadFile(resolveRepoPath(repoRoot, docPath))
		if fileErr != nil || docErr != nil {
			res.OK = false
			var errs []string
			if fileErr != nil {
				errs = append(errs, fmt.Sprintf("source %s: %v", filePath, fileErr))
			}
			if docErr != nil {
				errs = append(errs, fmt.Sprintf("doc %s: %v", docPath, docErr))
			}
			res.Error = strings.Join(errs, "; ")
			findings = append(findings, normalizeFinding(DeepDiveFinding{
				Kind:     "code-anchor-missing",
				Severity: "medium",
				Target:   filePath,
				Title:    fmt.Sprintf("Code anchor %s unreadable", a.ID),
				Summary:  fmt.Sprintf("Code anchor %s (%s <-> %s) failed: %s", a.ID, docPath, filePath, res.Error),
			}))
			results = append(results, res)
			continue
		}

		fileText := string(fileBytes)
		docText := string(docBytes)
		for _, sym := range a.Symbols {
			if !strings.Contains(fileText, sym) {
				res.MissingInFile = append(res.MissingInFile, sym)
			}
			if !strings.Contains(docText, sym) {
				res.MissingInDoc = append(res.MissingInDoc, sym)
			}
		}
		if len(res.MissingInFile) > 0 || len(res.MissingInDoc) > 0 {
			res.OK = false
			var parts []string
			if len(res.MissingInFile) > 0 {
				parts = append(parts, fmt.Sprintf("missing in %s: %s", filePath, strings.Join(res.MissingInFile, ", ")))
			}
			if len(res.MissingInDoc) > 0 {
				parts = append(parts, fmt.Sprintf("missing in %s: %s", docPath, strings.Join(res.MissingInDoc, ", ")))
			}
			findings = append(findings, normalizeFinding(DeepDiveFinding{
				Kind:     "code-anchor-missing",
				Severity: "medium",
				Target:   filePath,
				Title:    fmt.Sprintf("Code anchor drift (%s): %s", a.ID, filePath),
				Summary:  fmt.Sprintf("Code anchor %s drifted between %s and %s (%s)", a.ID, docPath, filePath, strings.Join(parts, "; ")),
			}))
		}
		results = append(results, res)
	}
	return results, findings
}

func populateDeepDiveTriggerDefaults(triggerObj map[string]any, cfg *DeepDiveAuditConfig) bool {
	if cfg == nil {
		return false
	}
	changed := false
	if _, ok := triggerObj["packages"]; !ok {
		triggerObj["packages"] = toAnySlice(cfg.Packages)
		changed = true
	}
	if _, ok := triggerObj["reference_docs"]; !ok {
		triggerObj["reference_docs"] = toAnySlice(cfg.ReferenceDocs)
		changed = true
	}
	if _, ok := triggerObj["sm_specs"]; !ok {
		specs := make([]string, 0, len(cfg.SMSpecs))
		for _, s := range cfg.SMSpecs {
			specs = append(specs, filepath.ToSlash(strings.TrimSpace(s.Spec)))
		}
		triggerObj["sm_specs"] = toAnySlice(specs)
		changed = true
	}
	if _, ok := triggerObj["switch_packages"]; !ok && cfg.SwitchAudit != nil {
		triggerObj["switch_packages"] = toAnySlice(cfg.SwitchAudit.Packages)
		changed = true
	}
	return changed
}

func requiresEvidenceKind(cfg Config, kind string) bool {
	for _, ev := range cfg.Mechanical.EvidenceRequired {
		if ev.Kind == kind {
			return true
		}
	}
	return false
}

func evalDeepDiveScopeDeclared(pre Precondition, triggerObj map[string]any) *CheckpointFailure {
	var missingKeys []string
	for _, key := range []string{"packages", "reference_docs", "sm_specs"} {
		v, ok := triggerObj[key]
		if !ok {
			missingKeys = append(missingKeys, key)
			continue
		}
		if _, isSlice := v.([]any); !isSlice {
			return &CheckpointFailure{
				ID:     pre.ID,
				Kind:   "precondition",
				Reason: fmt.Sprintf("trigger scope field %q must be a JSON array", key),
				Hint:   fmt.Sprintf("provide %q as a JSON array in --trigger-payload or deep_dive_audit config", key),
			}
		}
	}
	if len(missingKeys) > 0 {
		return &CheckpointFailure{
			ID:     pre.ID,
			Kind:   "precondition",
			Reason: fmt.Sprintf("deep-dive target scope missing required key(s): %s", strings.Join(missingKeys, ", ")),
			Hint:   "declare packages, reference_docs, and sm_specs in --trigger-payload or deep_dive_audit config",
		}
	}

	pkgs := extractStringSlice(triggerObj["packages"])
	docs := extractStringSlice(triggerObj["reference_docs"])
	specs := extractStringSlice(triggerObj["sm_specs"])
	if len(pkgs) == 0 && len(docs) == 0 && len(specs) == 0 {
		return &CheckpointFailure{
			ID:     pre.ID,
			Kind:   "precondition",
			Reason: "deep-dive target scope is empty (packages, reference_docs, and sm_specs are all empty)",
			Hint:   "declare at least one target package, reference doc, or .sm spec before starting deep-dive-audit",
		}
	}
	return nil
}

func evalDeepDiveStatemapRecorded(triggerObj map[string]any, latestByKind map[string]map[string]any) (bool, string, string) {
	smObj, ok := latestByKind["statemap_results"]
	if !ok {
		return false,
			"statemap_results evidence is not recorded",
			"run statemap check/export/gen (or record status=\"na\" with na_reason when no .sm specs exist)"
	}

	status, _ := smObj["status"].(string)
	status = strings.TrimSpace(status)
	switch status {
	case "ok", "drift", "failed", "na":
	default:
		return false,
			fmt.Sprintf("statemap_results.status %q must be one of ok, drift, failed, na", status),
			"set statemap_results.status to ok, drift, failed, or na"
	}

	// Determine declared sm_specs from audit_scope or trigger_payload.
	var declaredSpecs []string
	if scopeObj, ok := latestByKind["audit_scope"]; ok {
		declaredSpecs = extractStringSlice(scopeObj["sm_specs"])
	}
	if len(declaredSpecs) == 0 {
		declaredSpecs = extractStringSlice(triggerObj["sm_specs"])
	}

	if status == "na" {
		if len(declaredSpecs) > 0 {
			return false,
				fmt.Sprintf("statemap_results.status is \"na\" despite %d declared sm_specs (%s)", len(declaredSpecs), strings.Join(declaredSpecs, ", ")),
				"run statemap check, export --md --check, and gen --go --check against all declared sm_specs"
		}
		reason, _ := smObj["na_reason"].(string)
		if strings.TrimSpace(reason) == "" {
			return false,
				"statemap_results.status is \"na\" without an explicit na_reason",
				"provide a non-empty na_reason explaining why no .sm specs exist yet"
		}
		return true, "", ""
	}

	rawResults, ok := smObj["results"].([]any)
	if !ok || len(rawResults) == 0 {
		return false,
			"statemap_results.results must be a non-empty array when status is not \"na\"",
			"attach per-spec statemap check/export/gen outputs in statemap_results.results"
	}

	seen := map[string]bool{}
	for i, item := range rawResults {
		m, ok := item.(map[string]any)
		if !ok {
			return false, fmt.Sprintf("statemap_results.results[%d] must be a JSON object", i), "record structured per-spec results"
		}
		specPath, _ := m["spec"].(string)
		if strings.TrimSpace(specPath) == "" {
			return false, fmt.Sprintf("statemap_results.results[%d].spec is missing", i), "include spec path on each statemap result"
		}
		checkOK, hasCheck := m["check_ok"].(bool)
		if !hasCheck {
			return false, fmt.Sprintf("statemap_results.results[%d] (%s) missing boolean check_ok", i, specPath), "include check_ok boolean for each spec"
		}
		exportMDOK, hasExportMD := m["export_md_ok"].(bool)
		if !hasExportMD {
			return false, fmt.Sprintf("statemap_results.results[%d] (%s) missing boolean export_md_ok", i, specPath), "include export_md_ok boolean for each spec"
		}
		genGoOK, hasGenGo := m["gen_go_ok"].(bool)
		if !hasGenGo {
			return false, fmt.Sprintf("statemap_results.results[%d] (%s) missing boolean gen_go_ok", i, specPath), "include gen_go_ok boolean for each spec"
		}
		if status == "ok" && (!checkOK || !exportMDOK || !genGoOK) {
			return false,
				fmt.Sprintf("statemap_results.status is \"ok\" despite failing check/drift on %s", specPath),
				"set statemap_results.status to \"drift\" or \"failed\" and link/file findings"
		}
		seen[filepath.ToSlash(strings.TrimSpace(specPath))] = true
	}

	var missing []string
	for _, spec := range declaredSpecs {
		norm := filepath.ToSlash(strings.TrimSpace(spec))
		if !seen[norm] {
			missing = append(missing, norm)
		}
	}
	if len(missing) > 0 {
		return false,
			fmt.Sprintf("statemap_results missing declared .sm spec(s): %s", strings.Join(missing, ", ")),
			"attach statemap check/export/gen results for every declared sm_spec"
	}
	return true, "", ""
}

func evalDeepDiveFindingsTracked(
	r *store.Reader,
	latestByKind map[string]map[string]any,
	allByKind map[string][]map[string]any,
) (bool, string, string) {
	refObj, ok := latestByKind["reference_audit"]
	if !ok {
		return false,
			"reference_audit evidence is not recorded",
			"record reference_audit evidence with docs_checked, anchors_checked, and findings"
	}
	rawFindings, ok := refObj["findings"].([]any)
	if !ok {
		return false,
			"reference_audit.findings must be a JSON array",
			"record findings as an array (empty [] when no defects were surfaced)"
	}
	if len(rawFindings) == 0 {
		return true, "", ""
	}

	// Collect optional finding_links evidence packets recorded after reference_audit.
	linkedByID := map[string]string{}
	for _, linkObj := range allByKind["finding_links"] {
		if m, ok := linkObj["links"].(map[string]any); ok {
			for k, v := range m {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					linkedByID[strings.TrimSpace(k)] = strings.TrimSpace(s)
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
			problems = append(problems, fmt.Sprintf("finding[%d] is not a JSON object", i))
			continue
		}
		fid, _ := m["id"].(string)
		fid = strings.TrimSpace(fid)
		if fid == "" {
			fid = fmt.Sprintf("finding[%d]", i)
		}
		itemID, _ := m["item_id"].(string)
		itemID = strings.TrimSpace(itemID)
		if itemID == "" {
			itemID = linkedByID[fid]
		}
		if itemID == "" {
			problems = append(problems, fmt.Sprintf("%s has no linked open item_id", fid))
			continue
		}
		if !hasItems {
			problems = append(problems, fmt.Sprintf("%s references %s but items table does not exist in store", fid, itemID))
			continue
		}
		var state string
		err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, itemID).Scan(&state)
		if errors.Is(err, sql.ErrNoRows) {
			problems = append(problems, fmt.Sprintf("%s references unknown item_id %q", fid, itemID))
			continue
		}
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s lookup for %q failed: %v", fid, itemID, err))
			continue
		}
		if defErr == nil && isItemTerminalState(defRec.Parsed, state) {
			problems = append(problems, fmt.Sprintf("%s references closed/finished item %q (state=%s)", fid, itemID, state))
			continue
		}
		if defErr != nil && isFallbackTerminalState(state) {
			problems = append(problems, fmt.Sprintf("%s references closed/finished item %q (state=%s)", fid, itemID, state))
			continue
		}
	}

	if len(problems) > 0 {
		sort.Strings(problems)
		return false,
			fmt.Sprintf("untracked or invalid deep-dive finding(s): %s", strings.Join(problems, "; ")),
			"link every surfaced finding to an existing open item_id or file a deduplicated item in .tillr/state.db before closing"
	}
	return true, "", ""
}

func isItemTerminalState(defRec definition.Definition, state string) bool {
	st := strings.TrimSpace(state)
	if st == "" {
		return false
	}
	if st == defRec.Closed {
		return true
	}
	for _, fin := range defRec.Finished {
		if st == fin {
			return true
		}
	}
	return isFallbackTerminalState(st)
}

func isFallbackTerminalState(state string) bool {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "closed", "landed", "resolved-elsewhere", "done", "cancelled", "canceled", "abandoned":
		return true
	default:
		return false
	}
}

func normalizeFinding(f DeepDiveFinding) DeepDiveFinding {
	f.Kind = strings.TrimSpace(f.Kind)
	if f.Kind == "" {
		f.Kind = "structural-defect"
	}
	f.Severity = strings.TrimSpace(f.Severity)
	if f.Severity == "" {
		f.Severity = "medium"
	}
	f.Target = filepath.ToSlash(strings.TrimSpace(f.Target))
	f.Title = strings.TrimSpace(f.Title)
	f.Summary = strings.TrimSpace(f.Summary)
	if f.Fingerprint == "" {
		sum := sha256.Sum256([]byte(f.Kind + "|" + f.Target + "|" + f.Title))
		f.Fingerprint = hex.EncodeToString(sum[:8])
	}
	if strings.TrimSpace(f.ID) == "" {
		f.ID = "dd-" + f.Fingerprint[:8]
	}
	return f
}

func makeDeepDiveItemID(fingerprint string) string {
	sum := sha256.Sum256([]byte("deep-dive-item|" + fingerprint))
	return "dd-" + hex.EncodeToString(sum[:6])
}

func defaultCommandRunner(ctx context.Context, dir, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	return buf.String(), err
}

func resolveStatemapCommand(repoRoot, explicitBin string) (string, []string) {
	if explicitBin != "" {
		return explicitBin, nil
	}
	if p, err := exec.LookPath("statemap"); err == nil {
		return p, nil
	}
	smDir := filepath.Join(repoRoot, "tools", "statemap")
	if _, err := os.Stat(filepath.Join(smDir, "go.mod")); err == nil {
		return "go", []string{"run", "-C", smDir, "./cmd/statemap"}
	}
	return "statemap", nil
}

func defaultDocPathForSpec(specRel string) string {
	stem := strings.TrimSuffix(filepath.Base(filepath.FromSlash(specRel)), ".sm")
	if strings.HasSuffix(stem, "-transitions") {
		return filepath.ToSlash(filepath.Join("docs", "reference", stem+".md"))
	}
	return filepath.ToSlash(filepath.Join("docs", "reference", stem+"-transitions.md"))
}

func detectSMPackage(specAbs string) string {
	data, err := os.ReadFile(specAbs)
	if err != nil {
		return ""
	}
	m := smPackageRe.FindSubmatch(data)
	if len(m) < 2 {
		return ""
	}
	return string(m[1])
}

func parseFrontmatterUpdated(md string) string {
	if !strings.HasPrefix(md, "---\n") && !strings.HasPrefix(md, "---\r\n") {
		return ""
	}
	rest := md[4:]
	end := strings.Index(rest, "\n---")
	if end == -1 {
		return ""
	}
	frontmatter := rest[:end]
	m := docUpdated.FindStringSubmatch(frontmatter)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

func resolveRepoPath(repoRoot, rel string) string {
	if filepath.IsAbs(rel) {
		return rel
	}
	return filepath.Join(repoRoot, filepath.FromSlash(rel))
}

func sanitizeRepoOutput(out, repoRoot string) string {
	if repoRoot == "" {
		return out
	}
	cleanRoot := filepath.Clean(repoRoot)
	out = strings.ReplaceAll(out, cleanRoot+string(filepath.Separator), "")
	out = strings.ReplaceAll(out, cleanRoot, ".")
	return out
}

func truncateOutput(s string) string {
	s = strings.TrimSpace(s)
	const maxLen = 2000
	if len(s) > maxLen {
		return s[:maxLen] + "...(truncated)"
	}
	return s
}

func firstLineOrErr(out string, err error) string {
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			return line
		}
	}
	if err != nil {
		return err.Error()
	}
	return "unknown error"
}

func nonNilStrings(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out = append(out, filepath.ToSlash(trimmed))
		}
	}
	return out
}

func toAnySlice(in []string) []any {
	out := make([]any, 0, len(in))
	for _, s := range in {
		out = append(out, s)
	}
	return out
}
