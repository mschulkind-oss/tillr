package docintake

import (
	"fmt"
	"path"
	"strings"
)

// TrunkPreflightInput describes a candidate dispatch checked against trunk before
// staging a worktree or spawning a worker.
type TrunkPreflightInput struct {
	ItemID           string
	Kind             string
	IntakeSource     string
	Seat             string
	NodeID           string
	DesignDoc        string
	BodyRef          string
	IsComment        bool
	HasBlockConflict bool
}

// TrunkPreflightOutcome is the result of EvaluateTrunkPreflight.
type TrunkPreflightOutcome struct {
	Resolved bool
	Reason   string
	DocPath  string
	DocStage string
}

// ParseFrontmatterStageAndStatus extracts YAML frontmatter `stage:` and `status:`
// values from a Markdown document. Returns empty strings when absent.
func ParseFrontmatterStageAndStatus(text string) (stage, status string) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return "", ""
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return "", ""
	}
	for i := 1; i < end; i++ {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "stage:") {
			stage = stripFrontmatterValue(strings.TrimPrefix(trimmed, "stage:"))
		} else if strings.HasPrefix(trimmed, "status:") {
			status = stripFrontmatterValue(strings.TrimPrefix(trimmed, "status:"))
		}
	}
	return stage, status
}

func stripFrontmatterValue(v string) string {
	if idx := strings.Index(v, " #"); idx >= 0 {
		v = v[:idx]
	}
	return strings.Trim(strings.TrimSpace(v), "\"'")
}

func isPostBuiltTerminalStage(stage string) bool {
	switch strings.ToUpper(strings.TrimSpace(stage)) {
	case "GRADUATED", "CURRENT", "SUPERSEDED", "RETIRED", "ARCHIVED", "DEPRECATED":
		return true
	default:
		return false
	}
}

func isBuiltOrTerminalStage(stage string) bool {
	return strings.EqualFold(strings.TrimSpace(stage), "BUILT") || isPostBuiltTerminalStage(stage)
}

func cleanRepoMarkdownPath(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return ""
	}
	if base, _, ok := strings.Cut(p, "#"); ok {
		p = strings.TrimSpace(base)
	}
	p = strings.TrimPrefix(path.Clean(strings.ReplaceAll(p, "\\", "/")), "./")
	if p == "" || p == "." || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "/") {
		return ""
	}
	return p
}

func companionPlanPathForDesign(docPath string) string {
	if !strings.HasSuffix(docPath, ".md") || strings.HasSuffix(docPath, "-plan.md") {
		return ""
	}
	return strings.TrimSuffix(docPath, ".md") + "-plan.md"
}

// EvaluateTrunkPreflight performs a fast, read-only doc-status check against trunk
// before launching a worker. Returning Resolved=true means the target document or
// companion plan is already settled on trunk and the item can retire as
// resolved-elsewhere without burning a dispatch.
func EvaluateTrunkPreflight(in TrunkPreflightInput, readDoc func(relPath string) (string, bool)) TrunkPreflightOutcome {
	if readDoc == nil || in.IsComment || in.HasBlockConflict {
		return TrunkPreflightOutcome{}
	}

	// 1. Graduation items legitimately run on BUILT docs; retire only when already
	//    GRADUATED/CURRENT/SUPERSEDED/RETIRED/ARCHIVED/DEPRECATED on trunk.
	if strings.HasPrefix(in.ItemID, "item-graduate-") {
		docPath := cleanRepoMarkdownPath(in.DesignDoc)
		if docPath == "" {
			return TrunkPreflightOutcome{}
		}
		if raw, ok := readDoc(docPath); ok {
			stage, _ := ParseFrontmatterStageAndStatus(raw)
			if isPostBuiltTerminalStage(stage) {
				return TrunkPreflightOutcome{
					Resolved: true,
					Reason:   fmt.Sprintf("design doc %s is already %s on trunk", docPath, strings.ToUpper(stage)),
					DocPath:  docPath,
					DocStage: strings.ToUpper(stage),
				}
			}
		}
		return TrunkPreflightOutcome{}
	}

	// 2. Companion plan task items (`<planPath>#task-...`): if the companion plan on
	//    trunk is already BUILT or terminal, the task was already resolved on trunk.
	if base, frag, ok := strings.Cut(strings.TrimSpace(in.BodyRef), "#"); ok && strings.HasPrefix(frag, "task-") {
		if planPath := cleanRepoMarkdownPath(base); planPath != "" {
			if raw, ok := readDoc(planPath); ok {
				stage, _ := ParseFrontmatterStageAndStatus(raw)
				if isBuiltOrTerminalStage(stage) {
					return TrunkPreflightOutcome{
						Resolved: true,
						Reason:   fmt.Sprintf("companion plan %s is already %s on trunk", planPath, strings.ToUpper(stage)),
						DocPath:  planPath,
						DocStage: strings.ToUpper(stage),
					}
				}
			}
		}
	}

	// 3. Design / plan seat items (and mirrored item-design-* items): check whether
	//    the target design_doc (or its companion plan) is already BUILT or terminal on trunk.
	effectiveSeat := strings.ToLower(strings.TrimSpace(in.NodeID))
	if effectiveSeat != "design" && effectiveSeat != "plan" {
		effectiveSeat = strings.ToLower(strings.TrimSpace(in.Seat))
	}
	isMirroredDesign := (in.Kind == "design" || in.IntakeSource == "sync-design" ||
		(strings.HasPrefix(in.ItemID, "item-design-") && !strings.Contains(in.ItemID, "-task-")))
	if effectiveSeat != "design" && effectiveSeat != "plan" && !isMirroredDesign {
		return TrunkPreflightOutcome{}
	}

	docPath := cleanRepoMarkdownPath(in.DesignDoc)
	if docPath == "" {
		return TrunkPreflightOutcome{}
	}
	raw, ok := readDoc(docPath)
	if !ok {
		return TrunkPreflightOutcome{}
	}
	stage, status := ParseFrontmatterStageAndStatus(raw)
	if isBuiltOrTerminalStage(stage) {
		return TrunkPreflightOutcome{
			Resolved: true,
			Reason:   fmt.Sprintf("design doc %s is already %s on trunk", docPath, strings.ToUpper(stage)),
			DocPath:  docPath,
			DocStage: strings.ToUpper(stage),
		}
	}
	if strings.EqualFold(stage, "DECIDED") && strings.EqualFold(status, "accepted") {
		if planPath := companionPlanPathForDesign(docPath); planPath != "" {
			if planRaw, planOK := readDoc(planPath); planOK {
				planStage, _ := ParseFrontmatterStageAndStatus(planRaw)
				if isBuiltOrTerminalStage(planStage) {
					return TrunkPreflightOutcome{
						Resolved: true,
						Reason:   fmt.Sprintf("companion plan %s is already %s on trunk", planPath, strings.ToUpper(planStage)),
						DocPath:  planPath,
						DocStage: strings.ToUpper(planStage),
					}
				}
			}
		}
	}
	return TrunkPreflightOutcome{}
}
