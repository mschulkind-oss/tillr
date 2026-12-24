package reviewcheck

import (
	"fmt"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/reviewrules"
)

// Reader names for Objection.Reader.
const (
	ReaderCompliance = "compliance"
	ReaderReview     = "review"
)

// Repair actors for Objection.Actor.
const (
	ActorDesigner = "designer"
	ActorWorker   = "worker"
)

// Objection is one finding of either reader, reduced to what a writer needs.
type Objection struct {
	Reader    string // compliance or review
	Actor     string // who repairs it; empty means worker
	File      string
	Text      string
	Policy    string // compliance policy id, when Reader == ReaderCompliance
	Heading   string // compliance rule id/heading, when Reader == ReaderCompliance
	Place     string // compliance finding location, when Reader == ReaderCompliance
	LineQuote string // exact offending line, when Reader == ReaderCompliance
	ProseOnly bool   // true for style/prose-only compliance objections
}

// IsProseOnlyCompliance reports whether a compliance policy or rule heading checks
// prose/style rather than functional, correctness, or security defects.
func IsProseOnlyCompliance(policy, heading string) bool {
	switch policy {
	case reviewrules.DesignDocumentStyleID, "reference-document-style":
		return true
	}
	switch heading {
	case "design-doc-tradeoffs", "prose-plain":
		return true
	}
	return false
}

// Batch is one returned turn: the objections one actor repairs together.
type Batch struct {
	Actor      string
	Objections []Objection
}

// CombineReturn merges simultaneous compliance and review objections (D-RJ4). When one
// writer repairs both, the result is one batch sorted by file. Otherwise the objections
// split by repair actor, the designer's batch first, each sorted by file.
func CombineReturn(objs []Objection, sameWriter bool) []Batch {
	sorted := append([]Objection(nil), objs...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Reader != b.Reader {
			return a.Reader < b.Reader
		}
		return a.Text < b.Text
	})
	if len(sorted) == 0 {
		return nil
	}
	if sameWriter {
		return []Batch{{Actor: ActorWorker, Objections: sorted}}
	}
	var designer, worker []Objection
	for _, o := range sorted {
		if o.Actor == ActorDesigner {
			designer = append(designer, o)
		} else {
			worker = append(worker, o)
		}
	}
	var out []Batch
	if len(designer) > 0 {
		out = append(out, Batch{Actor: ActorDesigner, Objections: designer})
	}
	if len(worker) > 0 {
		out = append(out, Batch{Actor: ActorWorker, Objections: worker})
	}
	return out
}

// FormatBatch renders one returned turn.
func FormatBatch(b Batch) string {
	var s strings.Builder
	fmt.Fprintf(&s, "Objections for the %s to repair (%d):\n", b.Actor, len(b.Objections))
	for i, o := range b.Objections {
		fmt.Fprintf(&s, "\n%d. [%s] %s\n   %s\n", i+1, o.Reader, o.File, strings.TrimSpace(o.Text))
	}
	return s.String()
}

// IdenticalRepeats returns the current keys that equal a prior recorded key, sorted. A
// non-empty result is an identical repeat: no dismissal runs and the item stops for the
// owner (OQ-DR2, D-RJ4).
func IdenticalRepeats(prior, current []string) []string {
	seen := map[string]bool{}
	for _, k := range prior {
		seen[k] = true
	}
	var out []string
	for _, k := range current {
		if seen[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
