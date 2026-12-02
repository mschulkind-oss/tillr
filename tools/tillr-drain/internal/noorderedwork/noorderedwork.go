package noorderedwork

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-item/rollup"
)

// Blocker describes one open question or owner hold blocking ordered work when no ready
// work remains.
type Blocker struct {
	ItemID    string `json:"item_id"`
	Kind      string `json:"kind"` // "open-question" or "owner-hold"
	Ref       string `json:"ref,omitempty"`
	Title     string `json:"title,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Mover     string `json:"mover,omitempty"`
	DesignDoc string `json:"design_doc,omitempty"`
}

// Status describes the OQ-OD2 Option A idle empty-queue state when no ready ordered work
// remains.
type Status struct {
	Idle              bool      `json:"idle"`
	Summary           string    `json:"summary"`
	BlockingEntries   int       `json:"blocking_entries"`
	OpenQuestionLinks []string  `json:"open_question_links,omitempty"`
	Blockers          []Blocker `json:"blockers,omitempty"`
}

// SummaryInput holds the queue-wide counts needed to decide whether any ordered work is
// running, ready, or moving without owner intervention.
type SummaryInput struct {
	LanesBusy    int
	Running      int
	CouldRun     int
	NotDue       int
	DrainNext    int
	DesignNext   int
	OperatorNext int
}

// RowInput is the subset of a planner row needed to extract blocking open questions and
// owner holds.
type RowInput struct {
	ItemID        string
	DesignDoc     string
	Class         string
	Why           string
	Mover         string
	WaitingOn     []string
	QuestionHolds []rollup.Question
}

var questionRefPattern = regexp.MustCompile(`[A-Za-z0-9_./-]+\.md#[A-Za-z0-9][A-Za-z0-9_.-]*`)

// Evaluate reports whether no ready ordered work remains and, when idle, collects the
// blocking open questions and owner holds.
func Evaluate(summary SummaryInput, rows []RowInput) Status {
	if summary.LanesBusy > 0 || summary.Running > 0 || summary.CouldRun > 0 ||
		summary.NotDue > 0 || summary.DrainNext > 0 || summary.DesignNext > 0 || summary.OperatorNext > 0 {
		return Status{Idle: false}
	}

	blockingItems := map[string]bool{}
	linkSet := map[string]bool{}
	var blockers []Blocker

	addLink := func(ref string) {
		ref = strings.TrimSpace(ref)
		if ref != "" {
			linkSet[ref] = true
		}
	}

	for _, row := range rows {
		if len(row.QuestionHolds) > 0 {
			blockingItems[row.ItemID] = true
			for _, q := range row.QuestionHolds {
				addLink(q.Ref)
				blockers = append(blockers, Blocker{
					ItemID:    row.ItemID,
					Kind:      "open-question",
					Ref:       q.Ref,
					Title:     q.Title,
					Reason:    q.Reason,
					Mover:     row.Mover,
					DesignDoc: row.DesignDoc,
				})
			}
			continue
		}
		if isOwnerHeld(row) {
			blockingItems[row.ItemID] = true
			extracted := extractQuestionRefs(row)
			if len(extracted) > 0 {
				for _, ref := range extracted {
					addLink(ref)
					blockers = append(blockers, Blocker{
						ItemID:    row.ItemID,
						Kind:      "open-question",
						Ref:       ref,
						Reason:    row.Why,
						Mover:     row.Mover,
						DesignDoc: row.DesignDoc,
					})
				}
			} else {
				blockers = append(blockers, Blocker{
					ItemID:    row.ItemID,
					Kind:      "owner-hold",
					Reason:    row.Why,
					Mover:     row.Mover,
					DesignDoc: row.DesignDoc,
				})
			}
		}
	}

	links := make([]string, 0, len(linkSet))
	for ref := range linkSet {
		links = append(links, ref)
	}
	sort.Strings(links)

	sort.Slice(blockers, func(i, j int) bool {
		if blockers[i].ItemID != blockers[j].ItemID {
			return blockers[i].ItemID < blockers[j].ItemID
		}
		if blockers[i].Kind != blockers[j].Kind {
			return blockers[i].Kind < blockers[j].Kind
		}
		return blockers[i].Ref < blockers[j].Ref
	})

	n := len(blockingItems)
	var msg string
	switch n {
	case 0:
		msg = "no ordered work remains: queue is idle"
	case 1:
		msg = "no ordered work: 1 entry waits on your rulings"
	default:
		msg = fmt.Sprintf("no ordered work: %d entries wait on your rulings", n)
	}

	return Status{
		Idle:              true,
		Summary:           msg,
		BlockingEntries:   n,
		OpenQuestionLinks: links,
		Blockers:          blockers,
	}
}

func isOwnerHeld(row RowInput) bool {
	return row.Mover == "owner" ||
		strings.HasPrefix(row.Mover, "owner;") ||
		strings.HasPrefix(row.Mover, "owner:")
}

func extractQuestionRefs(row RowInput) []string {
	seen := map[string]bool{}
	var out []string
	add := func(ref string) {
		if !seen[ref] {
			seen[ref] = true
			out = append(out, ref)
		}
	}
	for _, w := range row.WaitingOn {
		for _, m := range questionRefPattern.FindAllString(w, -1) {
			add(m)
		}
	}
	for _, m := range questionRefPattern.FindAllString(row.Mover, -1) {
		add(m)
	}
	return out
}

// FormatLines formats the idle status and its blocking open questions / owner holds for
// CLI text output. It returns nil when not idle.
func (s Status) FormatLines() []string {
	if !s.Idle {
		return nil
	}
	lines := []string{s.Summary}
	for _, b := range s.Blockers {
		if b.Kind == "open-question" && b.Ref != "" {
			line := "  open question: " + b.Ref
			if b.Title != "" {
				line += fmt.Sprintf(" (%q)", b.Title)
			}
			if b.ItemID != "" {
				line += " — " + b.ItemID
			}
			lines = append(lines, line)
		} else {
			detail := b.Mover
			if detail == "" {
				detail = b.Reason
			}
			if detail != "" {
				lines = append(lines, fmt.Sprintf("  owner hold: %s — %s", b.ItemID, detail))
			} else {
				lines = append(lines, fmt.Sprintf("  owner hold: %s", b.ItemID))
			}
		}
	}
	return lines
}
