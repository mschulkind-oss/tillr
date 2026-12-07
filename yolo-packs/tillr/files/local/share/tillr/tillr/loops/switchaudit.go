package loops

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// SwitchAuditFinding records one hand-rolled Go routing switch statement
// awaiting migration onto tools/statemap.
type SwitchAuditFinding struct {
	ID          string `json:"id"`
	Fingerprint string `json:"fingerprint"`
	Package     string `json:"package"`
	File        string `json:"file"`
	Line        int    `json:"line"`
	Function    string `json:"function"`
	SwitchExpr  string `json:"switch_expr"`
	CaseCount   int    `json:"case_count"`
	Kind        string `json:"kind"`
	Severity    string `json:"severity"`
	Title       string `json:"title"`
	Summary     string `json:"summary"`
	ItemID      string `json:"item_id,omitempty"`
	Resolution  string `json:"resolution,omitempty"` // "linked-existing", "filed-new", ""
}

// SwitchAuditResults is the typed switch_audit_results evidence payload.
type SwitchAuditResults struct {
	Status          string               `json:"status"` // "ok", "findings", "na"
	NAReason        string               `json:"na_reason,omitempty"`
	PackagesScanned []string             `json:"packages_scanned"`
	FilesScanned    int                  `json:"files_scanned"`
	SwitchesFlagged int                  `json:"switches_flagged"`
	Findings        []SwitchAuditFinding `json:"findings"`
}

var (
	routingTagKeywords = []string{
		"state", "status", "outcome", "route", "verdict", "decision",
		"action", "phase", "step", "transition", "stage", "triage",
		"lifecycle", "mode", "reason", "kind", "result", "seat", "hold", "footer",
	}

	routingCasePrefixes = []string{
		"State", "Outcome", "Route", "Decision", "Action", "Hold",
		"Land", "Step", "Mode", "Phase", "Status", "Verdict",
		"Seat", "Stage", "Triage", "Reason",
	}

	routingActionHints = []string{
		"hold", "refuse", "settle", "dispatch", "route", "escalate",
		"triage", "stage", "land", "reopen", "close", "defer", "retry",
		"decision", "step",
	}
)

func runSwitchAudit(repoRoot string, packages []string) SwitchAuditResults {
	if len(packages) == 0 {
		return SwitchAuditResults{
			Status:          "na",
			NAReason:        "no switch_audit packages configured for target scope",
			PackagesScanned: []string{},
			FilesScanned:    0,
			SwitchesFlagged: 0,
			Findings:        []SwitchAuditFinding{},
		}
	}

	scannedPkgs := make([]string, 0, len(packages))
	seenFiles := map[string]bool{}
	var findings []SwitchAuditFinding

	for _, rawPkg := range packages {
		pkgNorm := filepath.ToSlash(strings.TrimSpace(rawPkg))
		if pkgNorm == "" {
			continue
		}
		scannedPkgs = append(scannedPkgs, pkgNorm)
		recursive := strings.HasSuffix(pkgNorm, "/...")
		pkgRel := strings.TrimSuffix(pkgNorm, "/...")
		pkgAbs := resolveRepoPath(repoRoot, pkgRel)

		info, err := os.Stat(pkgAbs)
		if err != nil || !info.IsDir() {
			continue
		}

		var dirs []string
		if recursive {
			_ = filepath.WalkDir(pkgAbs, func(p string, d fs.DirEntry, walkErr error) error {
				if walkErr != nil {
					return nil
				}
				if d.IsDir() {
					base := d.Name()
					if base == "testdata" || strings.HasPrefix(base, ".") {
						return filepath.SkipDir
					}
					dirs = append(dirs, p)
				}
				return nil
			})
		} else {
			dirs = []string{pkgAbs}
		}

		for _, dir := range dirs {
			dirFindings, filesCount := scanPackageDirSwitches(repoRoot, dir, pkgNorm, seenFiles)
			findings = append(findings, dirFindings...)
			_ = filesCount
		}
	}

	sort.Slice(findings, func(i, j int) bool {
		if findings[i].File != findings[j].File {
			return findings[i].File < findings[j].File
		}
		if findings[i].Line != findings[j].Line {
			return findings[i].Line < findings[j].Line
		}
		return findings[i].ID < findings[j].ID
	})
	if findings == nil {
		findings = []SwitchAuditFinding{}
	}

	status := "ok"
	if len(findings) > 0 {
		status = "findings"
	}
	return SwitchAuditResults{
		Status:          status,
		PackagesScanned: scannedPkgs,
		FilesScanned:    len(seenFiles),
		SwitchesFlagged: len(findings),
		Findings:        findings,
	}
}

func scanPackageDirSwitches(repoRoot, dirAbs, pkgLabel string, seenFiles map[string]bool) ([]SwitchAuditFinding, int) {
	entries, err := os.ReadDir(dirAbs)
	if err != nil {
		return nil, 0
	}

	hasGeneratedTransitions := false
	var goFiles []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name == "zz_generated_transitions.go" {
			hasGeneratedTransitions = true
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, "zz_generated_") {
			continue
		}
		goFiles = append(goFiles, filepath.Join(dirAbs, name))
	}
	sort.Strings(goFiles)

	fset := token.NewFileSet()
	var findings []SwitchAuditFinding
	scanned := 0
	for _, absPath := range goFiles {
		relPath, err := filepath.Rel(repoRoot, absPath)
		if err != nil {
			relPath = absPath
		}
		relSlash := filepath.ToSlash(relPath)
		if seenFiles[relSlash] {
			continue
		}

		fileAST, err := parser.ParseFile(fset, absPath, nil, parser.ParseComments)
		if err != nil {
			continue
		}
		if isGeneratedGoFile(fileAST) {
			continue
		}
		seenFiles[relSlash] = true
		scanned++

		fileFindings := inspectFileSwitches(fset, fileAST, relSlash, pkgLabel, hasGeneratedTransitions)
		findings = append(findings, fileFindings...)
	}
	return findings, scanned
}

func isGeneratedGoFile(f *ast.File) bool {
	for _, cg := range f.Comments {
		txt := cg.Text()
		if strings.Contains(txt, "Code generated") && strings.Contains(txt, "DO NOT EDIT") {
			return true
		}
	}
	return false
}

func inspectFileSwitches(fset *token.FileSet, f *ast.File, fileRel, pkgLabel string, hasGeneratedTransitions bool) []SwitchAuditFinding {
	var findings []SwitchAuditFinding

	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		fnName := funcDisplayName(fn)

		ast.Inspect(fn.Body, func(n ast.Node) bool {
			sw, ok := n.(*ast.SwitchStmt)
			if !ok || sw.Body == nil {
				return true
			}
			finding, flagged := classifySwitchStmt(fset, sw, fileRel, pkgLabel, fnName, hasGeneratedTransitions)
			if flagged {
				findings = append(findings, finding)
			}
			return true
		})
	}
	return findings
}

func classifySwitchStmt(
	fset *token.FileSet,
	sw *ast.SwitchStmt,
	fileRel, pkgLabel, fnName string,
	hasGeneratedTransitions bool,
) (SwitchAuditFinding, bool) {
	if sw.Body == nil {
		return SwitchAuditFinding{}, false
	}

	var nonDefaultCases []*ast.CaseClause
	for _, stmt := range sw.Body.List {
		cc, ok := stmt.(*ast.CaseClause)
		if !ok || len(cc.List) == 0 {
			continue
		}
		nonDefaultCases = append(nonDefaultCases, cc)
	}
	if len(nonDefaultCases) < 2 {
		return SwitchAuditFinding{}, false
	}

	tagExpr := "<tagless>"
	if sw.Tag != nil {
		tagExpr = renderNode(fset, sw.Tag)
	}

	// Skip switches dispatching on a statemap-generated Step() result (<step>.To).
	if sw.Tag != nil && isStatemapStepResultTag(tagExpr, nonDefaultCases, fset) {
		return SwitchAuditFinding{}, false
	}

	// In packages that already have zz_generated_transitions.go, skip pure enum
	// visitors/mappers (e.g., StateFromLaneRow, Visit) whose case bodies only return.
	if hasGeneratedTransitions && isPureMapperSwitch(sw.Body.List) {
		return SwitchAuditFinding{}, false
	}

	// Skip pure boolean/constant predicates (e.g. IsTransientRetryFault).
	if isPurePredicateSwitch(sw.Body.List) {
		return SwitchAuditFinding{}, false
	}

	// Check whether the switch performs routing/control-flow actions in its cases.
	if !hasRoutingAction(nonDefaultCases, fset) {
		return SwitchAuditFinding{}, false
	}

	isRouting := false
	if sw.Tag != nil {
		if containsAnyFold(tagExpr, routingTagKeywords) || casesHaveRoutingConstants(fset, nonDefaultCases) {
			isRouting = true
		}
	} else {
		// Tagless switch: require >= 2 case predicates referencing routing/state identifiers.
		if taglessCasesAreRouting(fset, nonDefaultCases) {
			isRouting = true
		}
	}
	if !isRouting {
		return SwitchAuditFinding{}, false
	}

	pos := fset.Position(sw.Pos())
	f := normalizeSwitchFinding(SwitchAuditFinding{
		Package:    pkgLabel,
		File:       fileRel,
		Line:       pos.Line,
		Function:   fnName,
		SwitchExpr: tagExpr,
		CaseCount:  len(nonDefaultCases),
		Kind:       "hand-rolled-routing-switch",
		Severity:   "medium",
		Title:      fmt.Sprintf("Migrate hand-rolled routing switch in %s (%s)", fnName, fileRel),
		Summary:    fmt.Sprintf("Hand-rolled Go routing switch on %q (%d cases) at %s:%d in %s awaits statemap migration", tagExpr, len(nonDefaultCases), fileRel, pos.Line, fnName),
	})
	return f, true
}

func normalizeSwitchFinding(f SwitchAuditFinding) SwitchAuditFinding {
	f.Package = filepath.ToSlash(strings.TrimSpace(f.Package))
	f.File = filepath.ToSlash(strings.TrimSpace(f.File))
	f.Function = strings.TrimSpace(f.Function)
	f.SwitchExpr = strings.TrimSpace(f.SwitchExpr)
	if f.Kind == "" {
		f.Kind = "hand-rolled-routing-switch"
	}
	if f.Severity == "" {
		f.Severity = "medium"
	}
	if f.Title == "" {
		f.Title = fmt.Sprintf("Migrate hand-rolled routing switch in %s (%s)", f.Function, f.File)
	}
	if f.Fingerprint == "" {
		sum := sha256.Sum256([]byte("switch-audit|" + f.File + "|" + f.Function + "|" + f.SwitchExpr))
		f.Fingerprint = hex.EncodeToString(sum[:8])
	}
	if strings.TrimSpace(f.ID) == "" {
		f.ID = "sa-" + f.Fingerprint[:8]
	}
	return f
}

func makeSwitchAuditItemID(fingerprint string) string {
	sum := sha256.Sum256([]byte("switch-audit-item|" + fingerprint))
	return "sa-" + hex.EncodeToString(sum[:6])
}

func isStatemapStepResultTag(tagExpr string, cases []*ast.CaseClause, fset *token.FileSet) bool {
	if strings.HasSuffix(tagExpr, ".To") {
		return true
	}
	// Qualified <pkg>.State* case expressions indicate consuming a generated statemap enum.
	for _, cc := range cases {
		for _, expr := range cc.List {
			if sel, ok := expr.(*ast.SelectorExpr); ok {
				if strings.HasPrefix(sel.Sel.Name, "State") {
					return true
				}
			}
			_ = fset
		}
	}
	return false
}

func isPurePredicateSwitch(clauses []ast.Stmt) bool {
	for _, stmt := range clauses {
		cc, ok := stmt.(*ast.CaseClause)
		if !ok {
			continue
		}
		if len(cc.Body) != 1 {
			return false
		}
		ret, ok := cc.Body[0].(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 1 {
			return false
		}
		ident, ok := ret.Results[0].(*ast.Ident)
		if !ok || (ident.Name != "true" && ident.Name != "false") {
			return false
		}
	}
	return true
}

func isPureMapperSwitch(clauses []ast.Stmt) bool {
	for _, stmt := range clauses {
		cc, ok := stmt.(*ast.CaseClause)
		if !ok {
			continue
		}
		hasCall := false
		for _, bodyStmt := range cc.Body {
			ast.Inspect(bodyStmt, func(n ast.Node) bool {
				if _, ok := n.(*ast.CallExpr); ok {
					hasCall = true
					return false
				}
				return true
			})
		}
		if hasCall {
			return false
		}
	}
	return true
}

func hasRoutingAction(cases []*ast.CaseClause, fset *token.FileSet) bool {
	for _, cc := range cases {
		for _, bodyStmt := range cc.Body {
			switch s := bodyStmt.(type) {
			case *ast.ReturnStmt:
				if len(s.Results) > 0 {
					return true
				}
			case *ast.AssignStmt:
				lhs := renderNode(fset, s.Lhs[0])
				if containsAnyFold(lhs, routingTagKeywords) {
					return true
				}
			}
			foundCall := false
			ast.Inspect(bodyStmt, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				callTxt := renderNode(fset, call.Fun)
				// Ignore pure formatting/logging calls.
				if strings.HasPrefix(callTxt, "fmt.") || strings.HasPrefix(callTxt, "strings.") || strings.HasPrefix(callTxt, "strconv.") {
					return true
				}
				foundCall = true
				return false
			})
			if foundCall {
				return true
			}
		}
	}
	return false
}

func casesHaveRoutingConstants(fset *token.FileSet, cases []*ast.CaseClause) bool {
	for _, cc := range cases {
		for _, expr := range cc.List {
			txt := renderNode(fset, expr)
			for _, prefix := range routingCasePrefixes {
				if strings.HasPrefix(txt, prefix) || strings.Contains(txt, "."+prefix) {
					return true
				}
			}
		}
	}
	return false
}

func taglessCasesAreRouting(fset *token.FileSet, cases []*ast.CaseClause) bool {
	matches := 0
	for _, cc := range cases {
		matched := false
		for _, expr := range cc.List {
			txt := renderNode(fset, expr)
			if containsAnyFold(txt, routingActionHints) || containsAnyFold(txt, routingTagKeywords) {
				matched = true
				break
			}
		}
		if matched {
			matches++
		}
	}
	return matches >= 2
}

func containsAnyFold(s string, keywords []string) bool {
	lower := strings.ToLower(s)
	for _, kw := range keywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func funcDisplayName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	var buf bytes.Buffer
	_ = printer.Fprint(&buf, token.NewFileSet(), fn.Recv.List[0].Type)
	return fmt.Sprintf("(%s).%s", buf.String(), fn.Name.Name)
}

func renderNode(fset *token.FileSet, n ast.Node) string {
	if n == nil {
		return ""
	}
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, fset, n); err != nil {
		return ""
	}
	return buf.String()
}

// TrackSwitchAuditFindings links each unlinked switch-audit finding to an
// existing open item in s matching its fingerprint or title, or files a newly
// deduplicated item in items.
func TrackSwitchAuditFindings(ctx context.Context, s *store.Store, findings []SwitchAuditFinding, now time.Time) ([]SwitchAuditFinding, error) {
	if s == nil {
		return nil, errors.New("loops: store is required")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	out := make([]SwitchAuditFinding, len(findings))
	copy(out, findings)

	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		r := tx.Reader()
		if !tableExists(r, "items") {
			return errors.New("loops: items table does not exist in store; cannot track switch-audit findings")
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
			f := normalizeSwitchFinding(out[i])
			if strings.TrimSpace(f.ItemID) != "" {
				out[i] = f
				continue
			}

			marker := "switch-audit:" + f.Fingerprint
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

			itemID := makeSwitchAuditItemID(f.Fingerprint)
			var collision int
			if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id = ?`, itemID).Scan(&collision); err == nil && collision > 0 {
				itemID = makeSwitchAuditItemID(fmt.Sprintf("%s:%d", f.Fingerprint, now.UnixMilli()))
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
				return fmt.Errorf("loops: filing switch-audit item for %s: %w", f.ID, err)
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

func evalDeepDiveSwitchAuditRecorded(triggerObj map[string]any, latestByKind map[string]map[string]any) (bool, string, string) {
	saObj, ok := latestByKind["switch_audit_results"]
	if !ok {
		return false,
			"switch_audit_results evidence is not recorded",
			"scan core drain packages for hand-rolled Go routing switches and record switch_audit_results evidence"
	}

	status, _ := saObj["status"].(string)
	status = strings.TrimSpace(status)
	switch status {
	case "ok", "findings", "na":
	default:
		return false,
			fmt.Sprintf("switch_audit_results.status %q must be one of ok, findings, na", status),
			"set switch_audit_results.status to ok, findings, or na"
	}

	var declaredPkgs []string
	if scopeObj, ok := latestByKind["audit_scope"]; ok {
		declaredPkgs = extractStringSlice(scopeObj["switch_packages"])
	}
	if len(declaredPkgs) == 0 {
		declaredPkgs = extractStringSlice(triggerObj["switch_packages"])
	}

	if status == "na" {
		if len(declaredPkgs) > 0 {
			return false,
				fmt.Sprintf("switch_audit_results.status is \"na\" despite %d declared switch_audit packages (%s)", len(declaredPkgs), strings.Join(declaredPkgs, ", ")),
				"scan all declared switch_audit packages and record switch_audit_results"
		}
		reason, _ := saObj["na_reason"].(string)
		if strings.TrimSpace(reason) == "" {
			return false,
				"switch_audit_results.status is \"na\" without an explicit na_reason",
				"provide a non-empty na_reason explaining why no switch_audit packages are configured"
		}
		return true, "", ""
	}

	pkgsScanned := extractStringSlice(saObj["packages_scanned"])
	if len(pkgsScanned) == 0 {
		return false,
			"switch_audit_results.packages_scanned must be a non-empty array when status is not \"na\"",
			"record scanned package paths in switch_audit_results.packages_scanned"
	}
	seenPkgs := map[string]bool{}
	for _, p := range pkgsScanned {
		seenPkgs[filepath.ToSlash(strings.TrimSpace(p))] = true
	}
	var missingPkgs []string
	for _, p := range declaredPkgs {
		norm := filepath.ToSlash(strings.TrimSpace(p))
		if !seenPkgs[norm] {
			missingPkgs = append(missingPkgs, norm)
		}
	}
	if len(missingPkgs) > 0 {
		return false,
			fmt.Sprintf("switch_audit_results missing declared package(s): %s", strings.Join(missingPkgs, ", ")),
			"scan every declared switch_audit package and record it in switch_audit_results.packages_scanned"
	}

	filesScanned, ok := saObj["files_scanned"].(float64)
	if !ok || filesScanned < 0 {
		return false,
			"switch_audit_results.files_scanned must be a non-negative number",
			"record files_scanned count in switch_audit_results"
	}
	switchesFlagged, ok := saObj["switches_flagged"].(float64)
	if !ok || switchesFlagged < 0 {
		return false,
			"switch_audit_results.switches_flagged must be a non-negative number",
			"record switches_flagged count in switch_audit_results"
	}

	rawFindings, ok := saObj["findings"].([]any)
	if !ok {
		return false,
			"switch_audit_results.findings must be a JSON array",
			"record switch_audit_results.findings as an array (empty [] when no hand-rolled routing switches remain)"
	}
	if len(rawFindings) != int(switchesFlagged) {
		return false,
			fmt.Sprintf("switch_audit_results.switches_flagged (%d) does not match len(findings) (%d)", int(switchesFlagged), len(rawFindings)),
			"ensure switches_flagged equals len(findings)"
	}
	if status == "ok" && len(rawFindings) > 0 {
		return false,
			fmt.Sprintf("switch_audit_results.status is \"ok\" despite %d flagged switch finding(s)", len(rawFindings)),
			"set switch_audit_results.status to \"findings\" and link every finding to an open item_id"
	}
	if status == "findings" && len(rawFindings) == 0 {
		return false,
			"switch_audit_results.status is \"findings\" despite empty findings",
			"set switch_audit_results.status to \"ok\" when no hand-rolled routing switches are flagged"
	}

	for i, raw := range rawFindings {
		m, ok := raw.(map[string]any)
		if !ok {
			return false,
				fmt.Sprintf("switch_audit_results.findings[%d] must be a JSON object", i),
				"record structured switch-audit finding objects"
		}
		for _, reqField := range []string{"id", "file", "function", "switch_expr"} {
			v, _ := m[reqField].(string)
			if strings.TrimSpace(v) == "" {
				return false,
					fmt.Sprintf("switch_audit_results.findings[%d].%s is missing", i, reqField),
					fmt.Sprintf("include %s on every switch-audit finding", reqField)
			}
		}
		lineNum, ok := m["line"].(float64)
		if !ok || lineNum <= 0 {
			return false,
				fmt.Sprintf("switch_audit_results.findings[%d].line must be > 0", i),
				"include the 1-based line number on every switch-audit finding"
		}
	}
	return true, "", ""
}

func evalDeepDiveSwitchFindingsTracked(
	r *store.Reader,
	latestByKind map[string]map[string]any,
	allByKind map[string][]map[string]any,
) (bool, string, string) {
	saObj, ok := latestByKind["switch_audit_results"]
	if !ok {
		return false,
			"switch_audit_results evidence is not recorded",
			"record switch_audit_results evidence before closing cycle"
	}
	rawFindings, ok := saObj["findings"].([]any)
	if !ok {
		return false,
			"switch_audit_results.findings must be a JSON array",
			"record findings as an array (empty [] when no hand-rolled routing switches remain)"
	}
	if len(rawFindings) == 0 {
		return true, "", ""
	}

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
			problems = append(problems, fmt.Sprintf("switch_finding[%d] is not a JSON object", i))
			continue
		}
		fid, _ := m["id"].(string)
		fid = strings.TrimSpace(fid)
		if fid == "" {
			fid = fmt.Sprintf("switch_finding[%d]", i)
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
			fmt.Sprintf("untracked or invalid switch-audit finding(s): %s", strings.Join(problems, "; ")),
			"link every surfaced unmigrated switch finding to an existing open item_id or file a deduplicated item in .tillr/state.db before closing"
	}
	return true, "", ""
}
