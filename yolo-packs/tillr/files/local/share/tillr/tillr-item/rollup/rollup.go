// Package rollup counts a routed design's companion tasks (landed, draining, waiting on an
// open question) and formats the one-line summary every surface shows. It is pure: it reads
// no store, so a program that must not register tillr-item's tables can import it.
//
// Architecture and invariants: docs/reference/tillr-per-step-question-holds.md Section 4
package rollup

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

// Item is the part of a store item a design roll-up reads.
type Item struct {
	ItemID    string
	Kind      string
	State     string
	DesignDoc string
}

// BlockerDetail is the structured representation of a vantage.Blocker preserved across
// CLI and HTTP faces (docs/design/tillr-document-dependencies-and-question-blockers.md D-DDQ1).
type BlockerDetail struct {
	Kind     string `json:"kind"`
	Target   string `json:"target,omitempty"`
	Fragment string `json:"fragment,omitempty"`
	Name     string `json:"name,omitempty"`
	Display  string `json:"display"`
}

// DependencyNotice is one advisory notice recorded when a whole-document
// dependency changes substantively on trunk (D-DDQ3, D-DDQ5).
type DependencyNotice struct {
	NoticeID       string `json:"notice_id"`
	DependentDoc   string `json:"dependent_doc"`
	DependencyDoc  string `json:"dependency_doc"`
	TrunkSHA       string `json:"trunk_sha"`
	OldBlob        string `json:"old_blob"`
	NewBlob        string `json:"new_blob"`
	Summary        string `json:"summary"`
	CreatedAt      string `json:"created_at"`
	DeliveredRunID string `json:"delivered_run_id,omitempty"`
	AcknowledgedAt string `json:"acknowledged_at,omitempty"`
}

// Question is one open question a task waits on: its canonical `<doc>#<id>`
// reference, the question's title from Vantage's index (empty when unknown), the
// planner's one-clause reason the task depends on it (empty when none was recorded),
// and any structured blockers or dependency diagnostics.
type Question struct {
	Ref           string          `json:"ref"`
	Title         string          `json:"title,omitempty"`
	Reason        string          `json:"reason,omitempty"`
	BlockedOn     []BlockerDetail `json:"blocked_on,omitempty"`
	CyclePath     []string        `json:"cycle_path,omitempty"`
	MissingTarget string          `json:"missing_target,omitempty"`
}

// Task is one companion task of a design with the open questions it waits on.
type Task struct {
	ItemID    string     `json:"item_id"`
	State     string     `json:"state"`
	Questions []Question `json:"questions,omitempty"`
}

// Design counts a routed design's companion tasks: landed, draining (unfinished and
// not held on an open question) and waiting (held on at least one open question).
type Design struct {
	Design   string `json:"design"`
	Total    int    `json:"total"`
	Landed   int    `json:"landed"`
	Draining int    `json:"draining"`
	Waiting  int    `json:"waiting"`
	Tasks    []Task `json:"tasks"`
}

// CompanionTaskPrefix is the id stem every companion task of a design carries.
func CompanionTaskPrefix(design string) string { return "item-" + CompanionSlug(design) + "-" }

var slugRun = regexp.MustCompile(`[^a-z0-9]+`)

// CompanionSlug is a design's id stem: its path without docs/, design/ or .md, lowercased
// with runs of other characters made one dash. tillr-item's companionSlug is the same rule.
func CompanionSlug(design string) string {
	slug := strings.TrimPrefix(path.Clean(design), "docs/")
	slug = strings.TrimPrefix(slug, "design/")
	slug = strings.TrimSuffix(slug, ".md")
	return strings.Trim(slugRun.ReplaceAllString(strings.ToLower(slug), "-"), "-")
}

// IsCompanionTask reports whether the item is a companion task of the design: it names the
// design, carries the design's `item-<slug>-` id stem and is not a design-seat item.
func IsCompanionTask(it Item, design string) bool {
	isDesign := strings.HasPrefix(it.ItemID, "item-design-")
	if it.Kind != "" {
		isDesign = it.Kind == "design"
	}
	return it.DesignDoc == design && strings.HasPrefix(it.ItemID, CompanionTaskPrefix(design)) && !isDesign
}

func rollupLanded(state string) bool { return state == "landed" }

func rollupCancelled(state string) bool { return state == "closed" || state == "resolved-elsewhere" }

// Up counts the design's companion tasks among items. open answers the questions a
// task is held on right now, in the task's own order; it is called once per unfinished task.
// A cancelled task (closed or resolved elsewhere) is not part of the total.
func Up(design string, items []Item, open func(Item) []Question) Design {
	out := Design{Design: design, Tasks: []Task{}}
	for _, it := range items {
		if !IsCompanionTask(it, design) || rollupCancelled(it.State) {
			continue
		}
		task := Task{ItemID: it.ItemID, State: it.State}
		out.Total++
		switch {
		case rollupLanded(it.State):
			out.Landed++
		default:
			if open != nil {
				task.Questions = open(it)
			}
			if len(task.Questions) > 0 {
				out.Waiting++
			} else {
				out.Draining++
			}
		}
		out.Tasks = append(out.Tasks, task)
	}
	return out
}

// Partly reports whether the design has tasks and at least one is not finished.
func (r Design) Partly() bool { return r.Total > 0 && r.Landed < r.Total }

// ShortTask is a task id without its design's stem: `item-<slug>-t4` reads `t4`.
func (r Design) ShortTask(id string) string {
	return strings.TrimPrefix(id, CompanionTaskPrefix(r.Design))
}

// ShortRef is a canonical `<doc>#<id>` reference without its document: `OQ-NLW2`.
func ShortRef(ref string) string {
	if _, id, ok := strings.Cut(ref, "#"); ok {
		return id
	}
	return ref
}

// Summary is the one-line roll-up every surface shows for a partly built design, for
// example `2/5 landed, 1 draining (t3), 2 waiting on questions (t4 -> OQ-NLW2, t5 -> OQ-NLW1)`.
// Clauses with a zero count are left out.
func (r Design) Summary() string {
	parts := []string{fmt.Sprintf("%d/%d landed", r.Landed, r.Total)}
	var draining, waiting []string
	for _, t := range r.Tasks {
		if rollupLanded(t.State) {
			continue
		}
		if len(t.Questions) == 0 {
			draining = append(draining, r.ShortTask(t.ItemID))
			continue
		}
		var refs []string
		for _, q := range t.Questions {
			refs = append(refs, ShortRef(q.Ref))
		}
		waiting = append(waiting, r.ShortTask(t.ItemID)+" -> "+strings.Join(refs, ", "))
	}
	if len(draining) > 0 {
		parts = append(parts, fmt.Sprintf("%d draining (%s)", len(draining), strings.Join(draining, ", ")))
	}
	if len(waiting) > 0 {
		parts = append(parts, fmt.Sprintf("%d waiting on questions (%s)", len(waiting), strings.Join(waiting, ", ")))
	}
	return strings.Join(parts, ", ")
}
