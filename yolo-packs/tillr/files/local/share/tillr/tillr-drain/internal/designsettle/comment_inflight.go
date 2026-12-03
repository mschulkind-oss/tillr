package designsettle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
)

// The owner's ruling on OQ-DT1 (2026-12-03) fixes what happens to a design's pieces when a
// review comment arrives on the design:
//
//   - the piece's worker is still running: the comments are forwarded to the worker;
//   - the piece is in the gate (a candidate waiting to land): it is sent back to the worker
//     with the comments for rework instead of landing, but only when the settled comment
//     changed a requirement; a prose-only comment lets it land, so no work is wasted;
//   - the piece already landed: main is never rewritten; a follow-up item is filed instead.
//
// Pieces hold their landing, with no refusal, while a comment batch on the design is queued,
// running or settling; consecutive batches keep the hold until the last one settles (D-DT8).
const (
	PieceForward  = "forward"
	PieceRework   = "rework"
	PieceFollowup = "followup"
	PieceNone     = "none"

	LandingHold   = "hold"
	LandingRework = "rework"
	LandingLand   = "land"

	// OwnerCommentsFile is the note forwarded into a running piece's scratch directory.
	OwnerCommentsFile = "owner_review_comments.md"
)

// PieceActionFor names what the ruling does to one piece of the commented design.
func PieceActionFor(state string, liveRun bool) string {
	switch {
	case state == "landed":
		return PieceFollowup
	case liveRun:
		return PieceForward
	case state == "in-progress":
		return PieceRework
	default:
		return PieceNone
	}
}

// IsPieceID reports whether id is a companion piece `item-<slug>-*` of docPath. The design
// item, needs-help items, comment items and follow-ups are not pieces.
func IsPieceID(docPath, id string) bool {
	slug := CompanionSlug(docPath)
	if slug == "" || !strings.HasPrefix(id, "item-"+slug+"-") {
		return false
	}
	return id != DesignItemID(docPath)
}

// RequirementChanged reports whether a settled comment changed a requirement: the design
// moved to planning with its plan demoted (SKETCH or unstamped). An absent plan stage is
// treated as unchanged, because no plan exists to have been demoted.
func RequirementChanged(planStage string) bool {
	stage := strings.TrimSpace(planStage)
	return stage != "" && !strings.EqualFold(stage, "DECIDED")
}

// LandingVerdict decides whether a piece's candidate may land now. A live batch on the
// design holds it; a settled batch that demoted the plan sends it back; otherwise it lands.
func LandingVerdict(batchActive bool, planStage string) string {
	switch {
	case batchActive:
		return LandingHold
	case RequirementChanged(planStage):
		return LandingRework
	default:
		return LandingLand
	}
}

// ReworkDetail is the refusal text that sends a candidate back with the owner's comments.
func ReworkDetail(docPath, planStage string, comments []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "owner review comments on %s changed its requirements (its plan is now stage %s); rework this candidate against the settled design on the current trunk instead of landing it. Landed commits stay; only this candidate is redone.\n", docPath, strings.ToUpper(strings.TrimSpace(planStage)))
	for _, c := range comments {
		fmt.Fprintf(&b, "Comment: %s\n", strings.TrimSpace(c))
	}
	return b.String()
}

// ForwardNote is the text forwarded to a running piece so it can fold the comments in place.
func ForwardNote(docPath string, comments []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Owner review comments on %s\n\nThe owner commented on the design this piece builds. Read the design again before you finish, and incorporate anything that changes your task. The design may be revised while you work.\n\n", docPath)
	for _, c := range comments {
		fmt.Fprintf(&b, "- %s\n", strings.TrimSpace(c))
	}
	return b.String()
}

// FollowupItemID is the deterministic id of the follow-up filed for one landed piece and one
// comment batch, so a repeated settlement files nothing new.
func FollowupItemID(docPath, pieceID, batchID string) string {
	slug := CompanionSlug(docPath)
	if slug == "" {
		slug = "design"
	}
	h := sha256.Sum256([]byte(filepath.ToSlash(filepath.Clean(docPath)) + "\x00" + pieceID + "\x00" + batchID))
	return "item-followup-" + slug + "-" + hex.EncodeToString(h[:4])
}

// PlanStageAtRef reads the stage of docPath's companion plan at ref ("" when it has none).
func PlanStageAtRef(ctx context.Context, rootDir, docPath, ref string, git GitRunner) string {
	planPath := strings.TrimSuffix(filepath.ToSlash(filepath.Clean(docPath)), ".md") + "-plan.md"
	text, err := git(ctx, rootDir, "show", ref+":"+planPath)
	if err != nil {
		return ""
	}
	stage, _, _ := parseFrontmatterStageAndStatus(text)
	return stage
}
