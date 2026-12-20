package planner

import (
	"path"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
)

const (
	maxTrivialRequestChars = 400
	maxTrivialRequestLines = 8
	maxTrivialTitleChars   = 160
)

type fastPathResult struct {
	// collapseToSingleWorker collapses a default scout/classify-fronted workflow to
	// single-worker@v1 targeting build directly.
	collapseToSingleWorker bool
	// skipClassify suppresses PlanDelivery's prepended classify stage.
	skipClassify bool
}

// evaluateBuildFastPath decides whether an unclassified build item can skip
// scout/classify overhead and route directly to build (single-worker@v1).
//
// It requires no design, dependency, conflict, split/rewrite, or fork-delivery
// ambiguity, and respects explicit block-level non-single-worker workflows.
//   - Express items with a default scout-fronted workflow collapse scout -> single-worker@v1;
//     when they are already path-anchored (allowed_paths), trunk-repair, or non-request
//     express items, they also skip classify.
//   - Trivial/short single-file requests (express or ordinary) whose single concrete file
//     target is named in allowed_paths or the short request text and that do not trigger
//     Principle Zero design promotion skip both scout and classify.
//   - Generic unanchored requests with no concrete file path still run classify (with a
//     finite default lease timeout) so write_paths and Principle Zero remain accurate.
func (p *planner) evaluateBuildFastPath(
	it ItemRow,
	w *flowgraph.Workflow,
	selected, source string,
	known map[string]bool,
	hasDeps bool,
	filedBy string,
) fastPathResult {
	if it.Seat != "build" || it.Delivery.Kind != "" {
		return fastPathResult{}
	}
	isScoutOrClassifyFronted := false
	if selected != "" && selected != flowgraph.SingleWorkerWorkflow {
		if source == "block" {
			return fastPathResult{}
		}
		if w == nil || len(w.Stages) == 0 {
			return fastPathResult{}
		}
		firstSeat := w.Stages[0].Seat
		if firstSeat != "scout" && firstSeat != "classify" {
			return fastPathResult{}
		}
		isScoutOrClassifyFronted = true
	}
	if isDesignItemRow(it) || it.DesignDoc != "" || it.QuestionWaits != nil {
		return fastPathResult{}
	}
	if hasDeps {
		return fastPathResult{}
	}
	if _, waiting := p.waits[it.ItemID]; waiting {
		return fastPathResult{}
	}
	if c, ok := p.Conflicts[it.ItemID]; ok && c.Status != "answered" {
		return fastPathResult{}
	}
	if _, hasSplit := p.splitCalls[it.ItemID]; hasSplit {
		return fastPathResult{}
	}
	if _, hasRewrite := p.rewriteCalls[it.ItemID]; hasRewrite {
		return fastPathResult{}
	}
	// When a fork catalog exists and no explicit repo allowed_paths anchor the item,
	// delivery classification is needed to distinguish repo vs fork delivery.
	if len(known) > 0 && len(it.Allowed) == 0 {
		return fastPathResult{}
	}

	if it.Express {
		anchoredOrNonRequest := len(it.Allowed) > 0 || it.TrunkRepair || (it.IntakeSource != "" && it.IntakeSource != item.IntakeSourceRequest)
		if anchoredOrNonRequest {
			return fastPathResult{collapseToSingleWorker: true, skipClassify: true}
		}
		if p.isTrivialSingleFileRequest(it, selected, filedBy) {
			return fastPathResult{collapseToSingleWorker: true, skipClassify: true}
		}
		if isScoutOrClassifyFronted {
			return fastPathResult{collapseToSingleWorker: true, skipClassify: false}
		}
		return fastPathResult{}
	}

	if p.isTrivialSingleFileRequest(it, selected, filedBy) {
		return fastPathResult{collapseToSingleWorker: true, skipClassify: true}
	}
	return fastPathResult{}
}

func (p *planner) isTrivialSingleFileRequest(it ItemRow, selected, filedBy string) bool {
	if it.IntakeSource != "" && it.IntakeSource != item.IntakeSourceRequest {
		return false
	}
	title := strings.TrimSpace(it.Title)
	if len(title) > maxTrivialTitleChars {
		return false
	}
	words := strings.TrimSpace(p.FiledRequestWords[it.ItemID])
	if len(words) > maxTrivialRequestChars || countNonEmptyLines(words) > maxTrivialRequestLines {
		return false
	}
	singleFile, ok := singleConcreteFileTarget(it.Allowed, title, words)
	if !ok {
		return false
	}
	promote, _ := itemmeta.ShouldPromoteFeatureRequest(itemmeta.PrincipleZeroInput{
		ItemID:           it.ItemID,
		Title:            it.Title,
		Category:         it.Category,
		Seat:             it.Seat,
		Workflow:         selected,
		IntakeSource:     it.IntakeSource,
		RoadmapMilestone: it.RoadmapMilestone,
		TrunkRepair:      it.TrunkRepair,
		FiledBy:          filedBy,
		WritePaths:       []string{singleFile},
	})
	return !promote
}

// fastPathSingleWorkerWorkflow collapses a scout/classify-fronted workflow to
// single-worker@v1 targeting the build work stage directly.
func fastPathSingleWorkerWorkflow(w *flowgraph.Workflow, selected, source string, defaultNodeTimeoutMS int) (*flowgraph.Workflow, string, string) {
	if defaultNodeTimeoutMS <= 0 {
		defaultNodeTimeoutMS = DefaultNodeTimeoutMS
	}
	if selected == flowgraph.SingleWorkerWorkflow {
		if w == nil || len(w.Stages) == 0 {
			return w, selected, source
		}
		if len(w.Stages) == 1 && w.Stages[0].Access == "write" && w.Stages[0].Seat == "build" {
			copy := *w
			copy.Stages = append([]flowgraph.WorkflowStage(nil), w.Stages...)
			if copy.Stages[0].TimeoutMS <= 0 {
				copy.Stages[0].TimeoutMS = defaultNodeTimeoutMS
			}
			return &copy, selected, source
		}
	}
	if w != nil {
		for _, stage := range w.Stages {
			if stage.ID == "work" && stage.Access == "write" && stage.Seat == "build" {
				workStage := stage
				if workStage.TimeoutMS <= 0 {
					workStage.TimeoutMS = defaultNodeTimeoutMS
				}
				return &flowgraph.Workflow{
					Name:    "single-worker",
					Version: 1,
					Stages:  []flowgraph.WorkflowStage{workStage},
				}, flowgraph.SingleWorkerWorkflow, "implicit"
			}
		}
	}
	return &flowgraph.Workflow{
		Name:    "single-worker",
		Version: 1,
		Stages: []flowgraph.WorkflowStage{
			{ID: "work", Kind: "agent", Seat: "build", Access: "write", TimeoutMS: defaultNodeTimeoutMS},
		},
	}, flowgraph.SingleWorkerWorkflow, "implicit"
}

func countNonEmptyLines(s string) int {
	if s == "" {
		return 0
	}
	n := 0
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
}

func singleConcreteFileTarget(allowed []string, title, words string) (string, bool) {
	if len(allowed) > 1 {
		return "", false
	}
	if len(allowed) == 1 {
		cleaned, ok := normalizeConcreteFilePath(allowed[0])
		return cleaned, ok
	}
	found := map[string]struct{}{}
	var only string
	for _, tok := range strings.Fields(title + "\n" + words) {
		cand := strings.Trim(tok, "`'\"()[]{}<>,;:!?")
		cand = strings.TrimRight(cand, ".")
		if cand == "" || strings.Contains(cand, "://") || strings.Contains(cand, "@") {
			continue
		}
		cleaned, ok := normalizeConcreteFilePath(cand)
		if !ok {
			continue
		}
		if !strings.Contains(cleaned, "/") && !hasKnownBareFileExt(cleaned) {
			continue
		}
		if _, exists := found[cleaned]; !exists {
			found[cleaned] = struct{}{}
			only = cleaned
			if len(found) > 1 {
				return "", false
			}
		}
	}
	if len(found) != 1 {
		return "", false
	}
	return only, true
}

func normalizeConcreteFilePath(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasSuffix(s, "/") || strings.HasSuffix(s, `\`) {
		return "", false
	}
	if strings.ContainsAny(s, "*?[]") {
		return "", false
	}
	s = filepath.ToSlash(s)
	if strings.HasPrefix(s, "/") {
		return "", false
	}
	cleaned := path.Clean(s)
	cleaned = strings.TrimPrefix(cleaned, "./")
	if cleaned == "" || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false
	}
	base := path.Base(cleaned)
	if base == "" || base == "." || base == ".." {
		return "", false
	}
	if isKnownExtensionlessFile(base) {
		return cleaned, true
	}
	dot := strings.LastIndexByte(base, '.')
	if dot <= 0 || dot == len(base)-1 {
		return "", false
	}
	ext := base[dot+1:]
	if len(ext) > 8 {
		return "", false
	}
	hasLetter := false
	for i := 0; i < len(ext); i++ {
		c := ext[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			hasLetter = true
			continue
		}
		if c >= '0' && c <= '9' {
			continue
		}
		return "", false
	}
	if !hasLetter {
		return "", false
	}
	return cleaned, true
}

func isKnownExtensionlessFile(base string) bool {
	switch base {
	case "Makefile", "Dockerfile", "justfile", "Justfile", "LICENSE", "Brewfile":
		return true
	default:
		return false
	}
}

func hasKnownBareFileExt(name string) bool {
	if isKnownExtensionlessFile(name) {
		return true
	}
	ext := strings.ToLower(path.Ext(name))
	switch ext {
	case ".go", ".md", ".json", ".toml", ".yaml", ".yml", ".ts", ".tsx", ".js", ".jsx", ".py", ".sh", ".sql", ".txt", ".css", ".html", ".sm":
		return true
	default:
		return false
	}
}
