package openquestions

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/vantage"
)

// Instruction is the guard text of Section 4.2 Layer 1, quoted from the design.
const Instruction = "This task was planned as independent of the open questions above. If completing any criterion requires assuming an answer to one of them, do not guess: stop with `OBSTACLE: owner` and `QUESTION: <doc>#<question-id> — <why this task needs it>`."

// Open returns the questions the index reports that are not answered.
func Open(questions []vantage.Question) []vantage.Question {
	var out []vantage.Question
	for _, q := range questions {
		if q.State != vantage.QuestionAnswered {
			out = append(out, q)
		}
	}
	return out
}

// Section is the brief section listing every live open question of a design document:
// each open marked question with its title and leaning, and each unmarked prose question
// the item recorded, by heading anchor and quoted question. It is empty when nothing is open.
func Section(doc string, questions []vantage.Question, prose []item.QuestionRef) string {
	open := Open(questions)
	if len(open) == 0 && len(prose) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## Open questions in `%s` — do not guess\n\n", doc)
	for _, q := range open {
		fmt.Fprintf(&b, "- `%s` — %s", q.ID, strings.TrimSpace(q.Title))
		if q.Leaning != "" {
			fmt.Fprintf(&b, " (leaning: %s)", strings.TrimSpace(q.Leaning))
		}
		b.WriteString("\n")
	}
	for _, ref := range prose {
		fmt.Fprintf(&b, "- `%s` — %q (unmarked question under that heading of `%s`)\n", ref.HeadingSlug, ref.QuotedQuestion, ref.DocPath)
	}
	b.WriteString("\n" + Instruction)
	return b.String()
}

// Unreadable is the brief's statement that the questions index could not be read, so a
// worker never takes an empty list for a design with nothing open.
func Unreadable(doc string) string {
	return fmt.Sprintf("## Open questions in `%s` — index unreadable\n\nThe questions index could not be read, so this brief does not list the questions `%s` still asks; that is not a statement that none are open. %s", doc, doc, Instruction)
}

var citation = regexp.MustCompile("([A-Za-z0-9_./-]+\\.md)#([A-Za-z0-9][A-Za-z0-9_.-]*[A-Za-z0-9_])")

// Citation reads the first `<doc>#<question-id>` in an owner obstacle's QUESTION text.
func Citation(question string) (doc, id string, ok bool) {
	m := citation.FindStringSubmatch(question)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// Source is the part of the questions index the guard reads.
type Source interface {
	Document(path string) (vantage.DocumentQuestions, error)
}

// Brief is the guard section for one item: the live open questions of its design document
// and its own recorded unmarked prose references. It is empty when the document is absent
// or nothing is open, and it says so when the index cannot be read, since an empty list
// there would read as a design with nothing open.
func Brief(src Source, doc string, waits item.QuestionWaits) string {
	if src == nil || doc == "" {
		return ""
	}
	answer, err := src.Document(doc)
	if err != nil {
		return Unreadable(doc)
	}
	if !answer.Present {
		return ""
	}
	var prose []item.QuestionRef
	for _, ref := range waits.Refs {
		if ref.QuestionID == "" {
			prose = append(prose, ref)
		}
	}
	return Section(doc, answer.Questions, prose)
}

// OpenCited answers the open question a worker's QUESTION text cites as
// `<doc>#<question-id>` (or by bare open question ID when no `<doc>#<id>` citation is
// present), when the document is the item's design document and the index reports that
// question unanswered right now. ok is false for anything else, including an unreadable
// index, so the ordinary owner-obstacle path stays the default.
func OpenCited(src Source, designDoc, question string) (ref item.QuestionRef, ok bool) {
	if src == nil || designDoc == "" {
		return item.QuestionRef{}, false
	}
	doc, id, cited := Citation(question)
	if cited && path.Clean(doc) != path.Clean(designDoc) {
		return item.QuestionRef{}, false
	}
	answer, err := src.Document(designDoc)
	if err != nil || !answer.Present {
		return item.QuestionRef{}, false
	}
	open := Open(answer.Questions)
	if cited {
		for _, q := range open {
			if q.ID == id {
				return item.QuestionRef{Key: designDoc + "#" + id, DocPath: designDoc, QuestionID: id}, true
			}
		}
		return item.QuestionRef{}, false
	}
	for _, q := range open {
		if containsQuestionIDToken(question, q.ID) {
			return item.QuestionRef{Key: designDoc + "#" + q.ID, DocPath: designDoc, QuestionID: q.ID}, true
		}
	}
	return item.QuestionRef{}, false
}

func isQuestionIDChar(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '.' || b == '-'
}

func containsQuestionIDToken(text, id string) bool {
	if id == "" {
		return false
	}
	for off := 0; off <= len(text)-len(id); {
		idx := strings.Index(text[off:], id)
		if idx < 0 {
			return false
		}
		start := off + idx
		end := start + len(id)
		leftOK := start == 0 || !isQuestionIDChar(text[start-1])
		rightOK := end == len(text) || !isQuestionIDChar(text[end])
		if leftOK && rightOK {
			return true
		}
		off = start + 1
	}
	return false
}

// OnlyOpen answers the one open question of the item's design document when the index
// reports exactly one unanswered question there. ok is false when none or several are
// open, since a worker's stop then names no single question to wait on, and for an
// unreadable index, so the ordinary owner path stays the default.
func OnlyOpen(src Source, designDoc string) (ref item.QuestionRef, ok bool) {
	if src == nil || designDoc == "" {
		return item.QuestionRef{}, false
	}
	answer, err := src.Document(designDoc)
	if err != nil || !answer.Present {
		return item.QuestionRef{}, false
	}
	open := Open(answer.Questions)
	if len(open) != 1 {
		return item.QuestionRef{}, false
	}
	return item.QuestionRef{Key: designDoc + "#" + open[0].ID, DocPath: designDoc, QuestionID: open[0].ID}, true
}

// AllOpen returns every unanswered question of designDoc in document order, or nil
// when the designDoc is empty, absent, unreadable, or has no open questions.
func AllOpen(src Source, designDoc string) []item.QuestionRef {
	if src == nil || designDoc == "" {
		return nil
	}
	answer, err := src.Document(designDoc)
	if err != nil || !answer.Present {
		return nil
	}
	open := Open(answer.Questions)
	if len(open) == 0 {
		return nil
	}
	refs := make([]item.QuestionRef, 0, len(open))
	for _, q := range open {
		refs = append(refs, item.QuestionRef{Key: designDoc + "#" + q.ID, DocPath: designDoc, QuestionID: q.ID})
	}
	return refs
}
