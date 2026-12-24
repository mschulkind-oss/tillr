package item_test

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func readItemTopics(t *testing.T, s *store.Store, id string) []string {
	t.Helper()
	var topics []string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		topics, err = item.ItemTopics(r, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return topics
}

// A request's --topic values are stored with the item, sorted and deduplicated, and the
// answer names them.
func TestTopicsRoundTripThroughRequest(t *testing.T) {
	root := requestRoot(t)
	s := syncStore(t)
	filing := item.RequestFiling{
		Words:  []byte("Tag this request with two topics.\n"),
		Title:  "Tagged request",
		Topics: []string{"explicit-topic", "docs:design-pair:x", "explicit-topic"},
	}
	env, err := fileRequest(t, s, root, filing)
	if err != nil {
		t.Fatal(err)
	}
	id := requestID(string(filing.Words), filing.Title)
	want := []string{"docs:design-pair:x", "explicit-topic"}
	if got := readItemTopics(t, s, id); !reflect.DeepEqual(got, want) {
		t.Fatalf("stored topics %v, want %v", got, want)
	}
	if want := `"topics":["docs:design-pair:x","explicit-topic"]`; !strings.Contains(string(env.Payload), want) {
		t.Fatalf("answer lacks %s: %s", want, env.Payload)
	}
}

// An untagged request stores no topic rows and its answer carries no topics key.
func TestTopicsAbsentWhenUntagged(t *testing.T) {
	root := requestRoot(t)
	s := syncStore(t)
	filing := item.RequestFiling{Words: []byte("No topics here.\n"), Title: "Untagged request"}
	env, err := fileRequest(t, s, root, filing)
	if err != nil {
		t.Fatal(err)
	}
	if got := readItemTopics(t, s, requestID(string(filing.Words), filing.Title)); len(got) != 0 {
		t.Fatalf("untagged request stored topics %v", got)
	}
	if strings.Contains(string(env.Payload), `"topics"`) {
		t.Fatalf("untagged answer names topics: %s", env.Payload)
	}
}

// A topic that is not a plain tag refuses the request and writes nothing.
func TestTopicRefusesInvalidTagBeforeWriting(t *testing.T) {
	root := requestRoot(t)
	s := syncStore(t)
	filing := item.RequestFiling{Words: []byte("Bad tag.\n"), Title: "Bad tag", Topics: []string{"has space"}}
	if _, err := fileRequest(t, s, root, filing); err == nil {
		t.Fatal("request with a spaced topic was filed")
	}
	var n int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM items`).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("refused request left %d items", n)
	}
}

// An idea records the topics its CLI face names, within the same write transaction.
func TestTopicsInheritedFromSyncedDocument(t *testing.T) {
	root := scratch(t)
	s := syncStore(t)
	block := "### Good\n<!-- tillr: item id=\"item-good\" paths=\"docs/\" -->\n- **c1:** it holds\n"
	docs := []item.SyncDocument{
		{Path: "docs/tagged.md", Content: []byte("---\ntags:\n  - docs:design-pair:tagged\n  - context-routing\n---\n\n" + block)},
		{Path: "docs/untagged.md", Content: []byte(strings.ReplaceAll(block, "item-good", "item-plain"))},
	}
	ctx := context.Background()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Sync(ctx, tx.Reader(), tx, item.SyncInput{Root: root, Documents: docs, At: time.Now().UTC()})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := readItemTopics(t, s, "item-good"); !reflect.DeepEqual(got, []string{"context-routing", "docs:design-pair:tagged"}) {
		t.Fatalf("synced topics %v", got)
	}
	if got := readItemTopics(t, s, "item-plain"); len(got) != 0 {
		t.Fatalf("untagged document stored topics %v", got)
	}
}

func TestTopicsRoundTripThroughIdea(t *testing.T) {
	ctx := context.Background()
	root := scratch(t)
	s := syncStore(t)
	words := []byte("An idea tagged with a topic.\n")
	hash, err := item.IdeaHash(words)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := item.Idea(ctx, tx, words, hash, filepath.Join(root, "intake"), settings.Intake{Dir: "docs/ideas", Paths: []string{"docs/design/"}}, item.Destination{To: "last"}, time.Now(), "owner", "cli")
		if err != nil {
			return err
		}
		if env.Kind != "item.idea" {
			t.Fatalf("idea answer %s", env.Kind)
		}
		if err := tx.Reader().QueryRow(`SELECT item_id FROM idea_intake WHERE words_hash = ?`, hash).Scan(&id); err != nil {
			return err
		}
		return item.RecordIdeaTopics(ctx, tx, hash, []string{"explicit-topic"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := readItemTopics(t, s, id); !reflect.DeepEqual(got, []string{"explicit-topic"}) {
		t.Fatalf("idea topics %v", got)
	}
}

// A classify-inferred tag is not a document's tag: a judged item's re-sync leaves it in place,
// reports no definition-frozen, and the item still answers the tag beside the document's.
func TestClassifiedTopicsSurviveDocumentSync(t *testing.T) {
	ctx := context.Background()
	s := syncStore(t)
	runSync(t, s, "", doc("docs/a.md", goodBlock))
	exec(t, s, `UPDATE item_criteria SET state = 'done' WHERE item_id = 'item-build-thing'`)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return item.RecordItemTopics(ctx, tx, "item-build-thing", item.TopicSourceClassify, []string{"context-routing"})
	}); err != nil {
		t.Fatal(err)
	}

	report := runSync(t, s, "", doc("docs/a.md", goodBlock))
	if len(report.Frozen) != 0 || len(report.Findings) != 0 {
		t.Fatalf("frozen %+v findings %+v", report.Frozen, report.Findings)
	}
	if got := readItemTopics(t, s, "item-build-thing"); !reflect.DeepEqual(got, []string{"context-routing"}) {
		t.Fatalf("classify topics after sync %v", got)
	}
}

// A document's tag and a classify tag for the same item answer once, sorted, and a document
// that drops its tag removes only its own row.
func TestDocumentTopicsReplaceOnlyDocumentRows(t *testing.T) {
	ctx := context.Background()
	s := syncStore(t)
	tagged := func(tags ...string) string {
		var b strings.Builder
		b.WriteString("---\ntags:\n")
		for _, tag := range tags {
			b.WriteString("  - " + tag + "\n")
		}
		b.WriteString("---\n\n" + goodBlock)
		return b.String()
	}
	runSync(t, s, "", doc("docs/a.md", tagged("shared", "doc-only")))
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return item.RecordItemTopics(ctx, tx, "item-build-thing", item.TopicSourceClassify, []string{"classify-only", "shared"})
	}); err != nil {
		t.Fatal(err)
	}
	if got := readItemTopics(t, s, "item-build-thing"); !reflect.DeepEqual(got, []string{"classify-only", "doc-only", "shared"}) {
		t.Fatalf("union %v", got)
	}

	runSync(t, s, "", doc("docs/a.md", tagged("shared")))
	if got := readItemTopics(t, s, "item-build-thing"); !reflect.DeepEqual(got, []string{"classify-only", "shared"}) {
		t.Fatalf("after the document dropped doc-only: %v", got)
	}
}

// taggedDocument is goodBlock under a front matter that tags the document with the given topics.
func taggedDocument(tags ...string) string {
	var b strings.Builder
	b.WriteString("---\ntags:\n")
	for _, tag := range tags {
		b.WriteString("  - " + tag + "\n")
	}
	b.WriteString("---\n\n" + goodBlock)
	return b.String()
}

// A topic that classify records first and the document then adds is one row per source. The
// judged item's re-sync of the unchanged document reports no topics diff and no definition-frozen,
// and the item keeps the topic from both sources.
func TestTopicSharedClassifyThenDocumentAddSurvivesJudgedResync(t *testing.T) {
	ctx := context.Background()
	s := syncStore(t)
	runSync(t, s, "", doc("docs/a.md", goodBlock))
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return item.RecordItemTopics(ctx, tx, "item-build-thing", item.TopicSourceClassify, []string{"shared"})
	}); err != nil {
		t.Fatal(err)
	}
	runSync(t, s, "", doc("docs/a.md", taggedDocument("shared")))
	exec(t, s, `UPDATE item_criteria SET state = 'done' WHERE item_id = 'item-build-thing'`)

	report := runSync(t, s, "", doc("docs/a.md", taggedDocument("shared")))
	if len(report.Frozen) != 0 || len(report.Findings) != 0 || report.UpdatedCount != 0 {
		t.Fatalf("re-sync frozen %+v findings %+v updated %d", report.Frozen, report.Findings, report.UpdatedCount)
	}
	if got := readItemTopics(t, s, "item-build-thing"); !reflect.DeepEqual(got, []string{"shared"}) {
		t.Fatalf("topics after re-sync %v", got)
	}
}

// A topic the document records, then classify records too, then the document drops it: the
// classify row keeps the item's topic.
func TestTopicSharedDocumentDropKeepsClassifyRow(t *testing.T) {
	ctx := context.Background()
	s := syncStore(t)
	runSync(t, s, "", doc("docs/a.md", taggedDocument("shared")))
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return item.RecordItemTopics(ctx, tx, "item-build-thing", item.TopicSourceClassify, []string{"shared"})
	}); err != nil {
		t.Fatal(err)
	}
	runSync(t, s, "", doc("docs/a.md", goodBlock))
	if got := readItemTopics(t, s, "item-build-thing"); !reflect.DeepEqual(got, []string{"shared"}) {
		t.Fatalf("topics after document drop %v", got)
	}
}

// A roadmap-synced item inherits its document's tags, its epic, and the ASCII slug of its
// finalized milestone; a milestone heading with punctuation and non-ASCII letters still slugs.
func TestTopicsInheritEpicAndMilestoneFromRoadmap(t *testing.T) {
	s := syncStore(t)
	work := "---\ntags:\n  - context-routing\nepic: precomputed-context\n---\n\n" + goodBlock
	runSync(t, s, "", doc("docs/work.md", work), doc("docs/roadmap.md", "## Wave 1: Précomputed context & turns\n[Work](work.md)\n"))
	want := []string{"context-routing", "precomputed-context", "wave-1-pr-computed-context-turns"}
	if got := readItemTopics(t, s, "item-build-thing"); !reflect.DeepEqual(got, want) {
		t.Fatalf("inherited topics %v, want %v", got, want)
	}
}

// A resync replaces only document-sourced rows: a classify-sourced topic survives a document
// that drops its milestone and epic.
func TestTopicResyncKeepsClassifyWhenMilestoneRemoved(t *testing.T) {
	ctx := context.Background()
	s := syncStore(t)
	work := "---\nepic: e1\n---\n\n" + goodBlock
	runSync(t, s, "", doc("docs/work.md", work), doc("docs/roadmap.md", "## Core\n[Work](work.md)\n"))
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return item.RecordItemTopics(ctx, tx, "item-build-thing", item.TopicSourceClassify, []string{"classify-only"})
	}); err != nil {
		t.Fatal(err)
	}
	runSync(t, s, "", doc("docs/work.md", goodBlock), doc("docs/roadmap.md", "## Icebox\n[Work](work.md)\n"))
	if got := readItemTopics(t, s, "item-build-thing"); !reflect.DeepEqual(got, []string{"classify-only"}) {
		t.Fatalf("topics after resync %v", got)
	}
}
