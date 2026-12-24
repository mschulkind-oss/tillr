package originreconcile

import (
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/settings"
)

// MaxExternalCommitsPerPass is the batch size above which Tier-3 path-overlap candidates are
// suppressed. Tier 1 and Tier 2 still run on a larger batch.
const MaxExternalCommitsPerPass = 50

// Kind names the form that settled an item.
type Kind string

const (
	// KindItemID: an open item's id appears as a whole token in the commit text.
	KindItemID Kind = "item-id"
	// KindExternalTicket: an active inbound external ticket id appears as a whole token and
	// names exactly one open item.
	KindExternalTicket Kind = "external-ticket"
	// KindPlanTask: a sync-plan task id appears in explicit task context and names exactly
	// one open sync-plan item.
	KindPlanTask Kind = "plan-task"
	// KindDocSync: document sync resolved the item during this pass; the commit is the
	// latest batch commit that touched one of its document paths, else the tip.
	KindDocSync Kind = "doc-sync"
)

// Trailer is one git trailer (key and value) of an external commit.
type Trailer struct {
	Key   string
	Value string
}

// Commit is one parsed external origin commit. Commits are given in chronological
// first-parent order.
type Commit struct {
	SHA      string
	Subject  string
	Body     string
	Trailers []Trailer
	Paths    []string
}

// Item is one item in the open-item snapshot. Terminal is set by the caller from the
// item's definition; the matcher ignores terminal items entirely. PlanTaskID is the task
// id of a sync-plan item and is empty for any other item. Fence and Paths are scope
// patterns.
type Item struct {
	ID         string
	Title      string
	State      string
	Terminal   bool
	PlanTaskID string
	Fence      []string
	Paths      []string
}

// Link is one active inbound external ticket link: ExternalID names the external ticket
// that ItemID is linked to.
type Link struct {
	ItemID     string
	ExternalID string
}

// DocSynced is an item that document sync transitioned to resolved-elsewhere during this
// pass, with the document paths (design doc, plan doc, roadmap) that drove the transition.
type DocSynced struct {
	ItemID   string
	DocPaths []string
}

// Settlement says that CommitSHA settles ItemID through Kind.
type Settlement struct {
	CommitSHA string
	ItemID    string
	Kind      Kind
}

// Candidate is a Tier-3 pair: CommitSHA changed paths overlapping ItemID's fence or paths,
// with no explicit match. It never settles anything.
type Candidate struct {
	CommitSHA        string
	ItemID           string
	Subject          string
	OverlappingPaths []string
}

// Result is the decision for one batch. Truncated is set when the batch is larger than
// MaxExternalCommitsPerPass, which suppresses every Tier-3 candidate.
type Result struct {
	Settlements []Settlement
	Candidates  []Candidate
	Truncated   bool
}

// Match decides the settlements and candidates for a batch of external commits.
// tip is the trunk tip the batch ends at, used as the Tier-2 fallback commit.
func Match(batch []Commit, tip string, items []Item, links []Link, synced []DocSynced) Result {
	open := openSorted(items)
	var res Result

	settled := map[string]bool{}
	for _, c := range batch {
		matches := tier1(c, open, links)
		for _, it := range open {
			if kind, ok := matches[it.ID]; ok {
				res.Settlements = append(res.Settlements, Settlement{CommitSHA: c.SHA, ItemID: it.ID, Kind: kind})
				settled[it.ID] = true
			}
		}
	}

	seen := map[string]bool{}
	for _, d := range synced {
		if settled[d.ItemID] || seen[d.ItemID] {
			continue
		}
		seen[d.ItemID] = true
		sha := tip
		for i := len(batch) - 1; i >= 0; i-- {
			if touchesAny(batch[i].Paths, d.DocPaths) {
				sha = batch[i].SHA
				break
			}
		}
		res.Settlements = append(res.Settlements, Settlement{CommitSHA: sha, ItemID: d.ItemID, Kind: KindDocSync})
		settled[d.ItemID] = true
	}

	if len(batch) > MaxExternalCommitsPerPass {
		res.Truncated = true
		return res
	}
	for _, c := range batch {
		for _, it := range open {
			if settled[it.ID] {
				continue
			}
			overlap := overlappingPaths(c.Paths, it)
			if len(overlap) > 0 {
				res.Candidates = append(res.Candidates, Candidate{CommitSHA: c.SHA, ItemID: it.ID, Subject: c.Subject, OverlappingPaths: overlap})
			}
		}
	}
	return res
}

// FilterLocalLandings returns the commits, in order, that are not in landed. landed holds
// the landings.trunk_after values: commits this drain landed itself, which are not external.
func FilterLocalLandings(commits []string, landed []string) []string {
	local := make(map[string]bool, len(landed))
	for _, sha := range landed {
		local[sha] = true
	}
	var out []string
	for _, sha := range commits {
		if !local[sha] {
			out = append(out, sha)
		}
	}
	return out
}

// openSorted returns the non-terminal items sorted by id, so every decision is
// deterministic whatever order the caller listed the snapshot in.
func openSorted(items []Item) []Item {
	open := make([]Item, 0, len(items))
	for _, it := range items {
		if !it.Terminal {
			open = append(open, it)
		}
	}
	sort.SliceStable(open, func(i, j int) bool { return open[i].ID < open[j].ID })
	return open
}

// tier1 returns, for one commit, the open items it settles explicitly and the form that
// settled each. An item reached by several forms keeps the first in the order item-id,
// external-ticket, plan-task.
func tier1(c Commit, open []Item, links []Link) map[string]Kind {
	out := map[string]Kind{}
	text := c.Subject + "\n" + c.Body
	for _, t := range c.Trailers {
		text += "\n" + t.Value
	}

	for _, it := range open {
		if containsToken(text, it.ID) {
			out[it.ID] = KindItemID
		}
	}

	for _, ext := range externalIDs(open, links) {
		if !containsToken(text, ext) {
			continue
		}
		owners := ticketOwners(ext, open, links)
		if len(owners) != 1 {
			continue
		}
		if _, ok := out[owners[0]]; !ok {
			out[owners[0]] = KindExternalTicket
		}
	}

	for _, it := range open {
		if it.PlanTaskID == "" || !taskOwnedOnce(it.PlanTaskID, open) {
			continue
		}
		if !hasTaskContext(c, it.PlanTaskID) {
			continue
		}
		if _, ok := out[it.ID]; !ok {
			out[it.ID] = KindPlanTask
		}
	}
	return out
}

// externalIDs returns the distinct external ticket ids that an open item carries, from its
// active links or from its bracketed title prefix, sorted.
func externalIDs(open []Item, links []Link) []string {
	isOpen := make(map[string]bool, len(open))
	for _, it := range open {
		isOpen[it.ID] = true
	}
	set := map[string]bool{}
	for _, l := range links {
		if isOpen[l.ItemID] && l.ExternalID != "" {
			set[l.ExternalID] = true
		}
	}
	for _, it := range open {
		if id := titleTicket(it.Title); id != "" {
			set[id] = true
		}
	}
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// ticketOwners returns the open item ids an external ticket id names: items with an active
// link to it, and items whose title carries it as a bracketed prefix. Sorted, unique.
func ticketOwners(ext string, open []Item, links []Link) []string {
	isOpen := make(map[string]bool, len(open))
	for _, it := range open {
		isOpen[it.ID] = true
	}
	set := map[string]bool{}
	for _, l := range links {
		if l.ExternalID == ext && isOpen[l.ItemID] {
			set[l.ItemID] = true
		}
	}
	for _, it := range open {
		if titleTicket(it.Title) == ext {
			set[it.ID] = true
		}
	}
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// titleTicket returns the id in a leading bracketed title prefix such as "[ABC-7] ...", or "".
func titleTicket(title string) string {
	if !strings.HasPrefix(title, "[") {
		return ""
	}
	end := strings.Index(title, "]")
	if end <= 1 {
		return ""
	}
	return title[1:end]
}

// taskOwnedOnce reports whether exactly one open item carries the plan task id.
func taskOwnedOnce(task string, open []Item) bool {
	n := 0
	for _, it := range open {
		if it.PlanTaskID == task {
			n++
		}
	}
	return n == 1
}

// hasTaskContext reports whether the commit names the task id in explicit task syntax:
// "task <id>", "(<id>)", "[<id>]", or a Tillr-Task trailer.
func hasTaskContext(c Commit, task string) bool {
	for _, t := range c.Trailers {
		if t.Key == "Tillr-Task" && strings.TrimSpace(t.Value) == task {
			return true
		}
	}
	text := c.Subject + "\n" + c.Body
	if strings.Contains(text, "("+task+")") || strings.Contains(text, "["+task+"]") {
		return true
	}
	return containsToken(text, "task "+task)
}

// containsToken reports whether tok occurs as a whole token: each side is either the edge
// of the text or a byte that cannot appear inside an identifier. An id that is a prefix or
// suffix of a longer token therefore does not match. Identifier bytes are ASCII letters,
// digits, '-', '_' and any non-ASCII byte.
func containsToken(text, tok string) bool {
	if tok == "" {
		return false
	}
	for from := 0; ; {
		i := strings.Index(text[from:], tok)
		if i < 0 {
			return false
		}
		start := from + i
		if boundaryBefore(text, start) && boundaryAfter(text, start+len(tok)) {
			return true
		}
		from = start + 1
	}
}

func boundaryBefore(text string, i int) bool {
	return i == 0 || !isIdentByte(text[i-1])
}

func boundaryAfter(text string, i int) bool {
	return i == len(text) || !isIdentByte(text[i])
}

func isIdentByte(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	case b == '-', b == '_':
		return true
	}
	return b >= 0x80
}

// touchesAny reports whether any commit path is one of the document paths.
func touchesAny(paths, docs []string) bool {
	for _, p := range paths {
		for _, d := range docs {
			if p == d {
				return true
			}
		}
	}
	return false
}

// overlappingPaths returns the commit paths that fall under the item's fence or declared
// paths, in the order given, with duplicates removed.
func overlappingPaths(paths []string, it Item) []string {
	patterns := append(append([]string{}, it.Fence...), it.Paths...)
	if len(patterns) == 0 {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, p := range paths {
		if seen[p] {
			continue
		}
		if settings.MatchScopePaths(patterns, p) {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}
