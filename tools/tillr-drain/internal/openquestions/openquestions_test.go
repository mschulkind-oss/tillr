package openquestions_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/openquestions"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/vantage"
)

func TestSectionListsOpenMarkedAndProseQuestions(t *testing.T) {
	t.Parallel()
	got := openquestions.Section("docs/design/x.md", []vantage.Question{
		{ID: "OQ-X1", State: "open", Title: "Which store?", Leaning: "sqlite"},
		{ID: "OQ-X2", State: vantage.QuestionAnswered, Title: "Settled one"},
	}, []item.QuestionRef{{DocPath: "docs/design/x.md", HeadingSlug: "open-points", QuotedQuestion: "Should it page?"}})
	for _, want := range []string{
		"Open questions in `docs/design/x.md` — do not guess",
		"`OQ-X1`", "Which store?", "sqlite",
		"`open-points`", "Should it page?",
		"`OBSTACLE: owner`", "`QUESTION: <doc>#<question-id> — <why this task needs it>`",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("section lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "OQ-X2") {
		t.Errorf("answered question listed:\n%s", got)
	}
}

func TestSectionIsEmptyWhenNothingIsOpen(t *testing.T) {
	t.Parallel()
	if got := openquestions.Section("d.md", []vantage.Question{{ID: "OQ-1", State: vantage.QuestionAnswered}}, nil); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestUnreadableSaysSo(t *testing.T) {
	t.Parallel()
	got := openquestions.Unreadable("docs/design/x.md")
	if !strings.Contains(got, "could not be read") || !strings.Contains(got, "docs/design/x.md") {
		t.Fatalf("got %q", got)
	}
}

func TestCitation(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"docs/design/x.md#OQ-X1 — needs the store choice": "docs/design/x.md#OQ-X1",
		"`docs/design/x.md#OQ-X1`: because":               "docs/design/x.md#OQ-X1",
		"Which store should this use?":                    "",
		"see docs/design/x.md for details, no id":         "",
		"./docs/design/x.md#OQ-A.2, and more":             "./docs/design/x.md#OQ-A.2",
	} {
		doc, id, ok := openquestions.Citation(in)
		got := ""
		if ok {
			got = doc + "#" + id
		}
		if got != want {
			t.Errorf("Citation(%q) = %q, want %q", in, got, want)
		}
	}
}

type fakeSource struct {
	doc vantage.DocumentQuestions
	err error
}

func (f fakeSource) Document(string) (vantage.DocumentQuestions, error) { return f.doc, f.err }

func TestBriefOmitsWhenNothingOpenAndReportsAnUnreadableIndex(t *testing.T) {
	t.Parallel()
	open := fakeSource{doc: vantage.DocumentQuestions{Present: true, Questions: []vantage.Question{{ID: "OQ-1", State: "open", Title: "T"}}}}
	if got := openquestions.Brief(open, "d.md", item.QuestionWaits{}); !strings.Contains(got, "`OQ-1`") {
		t.Fatalf("open: %q", got)
	}
	done := fakeSource{doc: vantage.DocumentQuestions{Present: true, Questions: []vantage.Question{{ID: "OQ-1", State: vantage.QuestionAnswered}}}}
	if got := openquestions.Brief(done, "d.md", item.QuestionWaits{}); got != "" {
		t.Fatalf("nothing open: %q", got)
	}
	if got := openquestions.Brief(fakeSource{err: errors.New("no index")}, "d.md", item.QuestionWaits{}); !strings.Contains(got, "could not be read") {
		t.Fatalf("unreadable: %q", got)
	}
	if got := openquestions.Brief(nil, "d.md", item.QuestionWaits{}); got != "" {
		t.Fatalf("no source: %q", got)
	}
}

func TestOpenCitedNeedsAnOpenQuestionOfTheDesignDocument(t *testing.T) {
	t.Parallel()
	src := fakeSource{doc: vantage.DocumentQuestions{Present: true, Questions: []vantage.Question{
		{ID: "OQ-1", State: "open"}, {ID: "OQ-2", State: vantage.QuestionAnswered}}}}
	if ref, ok := openquestions.OpenCited(src, "docs/d.md", "docs/d.md#OQ-1 — needs it"); !ok || ref.Canonical() != "docs/d.md#OQ-1" || ref.Key != "docs/d.md#OQ-1" {
		t.Fatalf("open cited: %+v %v", ref, ok)
	}
	if ref, ok := openquestions.OpenCited(src, "docs/d.md", "Needs owner ruling on OQ-1 before proceeding"); !ok || ref.Canonical() != "docs/d.md#OQ-1" {
		t.Fatalf("bare open id cited: %+v %v", ref, ok)
	}
	for _, q := range []string{"docs/d.md#OQ-2 — answered", "docs/d.md#OQ-9 — unknown", "docs/other.md#OQ-1 — wrong doc", "Which one?", "OQ-2 is already answered", "OQ-10 is a different token"} {
		if _, ok := openquestions.OpenCited(src, "docs/d.md", q); ok {
			t.Errorf("%q must not match", q)
		}
	}
	if _, ok := openquestions.OpenCited(fakeSource{err: errors.New("x")}, "docs/d.md", "docs/d.md#OQ-1"); ok {
		t.Error("an unreadable index must not match")
	}
}

func TestOnlyOpenNeedsExactlyOneOpenQuestion(t *testing.T) {
	t.Parallel()
	one := fakeSource{doc: vantage.DocumentQuestions{Present: true, Questions: []vantage.Question{
		{ID: "OQ-1", State: "open"}, {ID: "OQ-2", State: vantage.QuestionAnswered}}}}
	if ref, ok := openquestions.OnlyOpen(one, "docs/d.md"); !ok || ref.Canonical() != "docs/d.md#OQ-1" {
		t.Fatalf("one open: %+v %v", ref, ok)
	}
	two := fakeSource{doc: vantage.DocumentQuestions{Present: true, Questions: []vantage.Question{{ID: "OQ-1", State: "open"}, {ID: "OQ-3", State: "open"}}}}
	if _, ok := openquestions.OnlyOpen(two, "docs/d.md"); ok {
		t.Error("two open must not match")
	}
	if _, ok := openquestions.OnlyOpen(fakeSource{err: errors.New("x")}, "docs/d.md"); ok {
		t.Error("an unreadable index must not match")
	}
	if _, ok := openquestions.OnlyOpen(one, ""); ok {
		t.Error("no design document must not match")
	}
}

func TestAllOpenReturnsAllUnansweredQuestions(t *testing.T) {
	t.Parallel()
	none := fakeSource{doc: vantage.DocumentQuestions{Present: true, Questions: []vantage.Question{
		{ID: "OQ-1", State: vantage.QuestionAnswered},
	}}}
	if refs := openquestions.AllOpen(none, "docs/d.md"); len(refs) != 0 {
		t.Fatalf("none open = %+v, want empty", refs)
	}
	one := fakeSource{doc: vantage.DocumentQuestions{Present: true, Questions: []vantage.Question{
		{ID: "OQ-1", State: "open"}, {ID: "OQ-2", State: vantage.QuestionAnswered},
	}}}
	if refs := openquestions.AllOpen(one, "docs/d.md"); len(refs) != 1 || refs[0].Canonical() != "docs/d.md#OQ-1" {
		t.Fatalf("one open = %+v, want [docs/d.md#OQ-1]", refs)
	}
	two := fakeSource{doc: vantage.DocumentQuestions{Present: true, Questions: []vantage.Question{
		{ID: "OQ-1", State: "open"}, {ID: "OQ-2", State: vantage.QuestionAnswered}, {ID: "OQ-3", State: "open"},
	}}}
	refs := openquestions.AllOpen(two, "docs/d.md")
	if len(refs) != 2 || refs[0].Canonical() != "docs/d.md#OQ-1" || refs[1].Canonical() != "docs/d.md#OQ-3" {
		t.Fatalf("two open = %+v, want [docs/d.md#OQ-1 docs/d.md#OQ-3]", refs)
	}
	if refs := openquestions.AllOpen(fakeSource{err: errors.New("x")}, "docs/d.md"); len(refs) != 0 {
		t.Fatalf("unreadable index = %+v, want empty", refs)
	}
	if refs := openquestions.AllOpen(two, ""); len(refs) != 0 {
		t.Fatalf("empty designDoc = %+v, want empty", refs)
	}
}
