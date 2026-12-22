package item

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

// Topic sources name who stored a tag. Document sync owns only the "doc" rows: it replaces
// them and compares against them, so tags from other sources survive a sync.
const (
	TopicSourceDoc      = "doc"
	TopicSourceExplicit = "explicit"
	TopicSourceClassify = "classify"
)

// topicPattern is the shape of one topic tag: the same plain tokens the Context DAG router
// derives (`docs:design-pair:<slug>`, `pkg:<name>`, a bare word), with no spaces.
var topicPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]*$`)

func sameTopicValues(a, b *[]string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return slices.Equal(*a, *b)
}

// documentTopics answers a document's inherited topics: its frontmatter tags and epic.
func documentTopics(content []byte) (*[]string, error) {
	return inheritedTopics(content)
}

// frontmatterTopicValues answers a document's frontmatter tags and epic, blank entries dropped.
func frontmatterTopicValues(content []byte) []string {
	var values []string
	for _, key := range []string{"tags", "epic"} {
		v, _ := frontmatterValues(content, key)
		for _, t := range v {
			if strings.TrimSpace(t) != "" {
				values = append(values, t)
			}
		}
	}
	return values
}

// inheritedTopics answers a document's frontmatter tags and epic plus the given slugs, with
// blank slugs dropped. The union is normalized like any other tag set and never nil.
func inheritedTopics(content []byte, slugs ...string) (*[]string, error) {
	return normalizeTopicSet(append(frontmatterTopicValues(content), slugs...))
}

// normalizeTopicSet normalizes a union of tags after dropping blank entries. It never answers nil.
func normalizeTopicSet(values []string) (*[]string, error) {
	var kept []string
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			kept = append(kept, v)
		}
	}
	normalized, err := NormalizeTopics(kept)
	if err != nil {
		return nil, err
	}
	if normalized == nil {
		normalized = []string{}
	}
	return &normalized, nil
}

// milestoneSlug is the ASCII topic slug of a roadmap milestone heading: every run of characters
// outside a-z and 0-9 becomes one hyphen. Empty for no milestone.
func milestoneSlug(milestone string) string {
	return strings.Trim(reconcileSlugRun.ReplaceAllString(strings.ToLower(milestone), "-"), "-")
}

// withMilestoneTopic answers topics with a milestone's slug merged in. It never mutates topics.
// A nil topics pointer, or an empty slug, answers topics unchanged.
func withMilestoneTopic(topics *[]string, milestone string) *[]string {
	slug := milestoneSlug(milestone)
	if topics == nil || slug == "" {
		return topics
	}
	merged, err := normalizeTopicSet(append(append([]string{}, *topics...), slug))
	if err != nil {
		return topics
	}
	return merged
}

// companionTopics answers a companion plan task's inherited topics: the plan's tags and epic, its
// design's tags and epic when the design is present, and the design's slug. The sync merges the
// milestone slug, which only the sync knows once the milestone is finalized.
func companionTopics(plan SyncDocument, byPath map[string]SyncDocument, parent string) (*[]string, error) {
	values := frontmatterTopicValues(plan.Content)
	if doc, ok := byPath[parent]; ok {
		values = append(values, frontmatterTopicValues(doc.Content)...)
	}
	return normalizeTopicSet(append(values, companionSlug(parent)))
}

// designTopics answers a design doc's topics: its tags and epic, its design slug, and the linked
// roadmap milestone slug when one is named.
func designTopics(content []byte, target, milestone string) (*[]string, error) {
	return inheritedTopics(content, companionSlug(target), milestoneSlug(milestone))
}

// NormalizeTopics trims, validates, deduplicates and sorts topic tags. It answers nil for
// no topics; a malformed tag is a usage refusal, never a silent drop.
func NormalizeTopics(raw []string) ([]string, error) {
	var topics []string
	for _, t := range raw {
		t = strings.TrimSpace(t)
		if !topicPattern.MatchString(t) {
			return nil, Rejectionf("topic-invalid", "", "--topic %q must be a plain tag of letters, digits and . _ : / -", t)
		}
		if !slices.Contains(topics, t) {
			topics = append(topics, t)
		}
	}
	slices.Sort(topics)
	return topics, nil
}

// RecordItemTopics stores an item's topic tags from one source inside the caller's write
// transaction. A tag already stored for the item from the same source is kept once.
func RecordItemTopics(ctx context.Context, tx *store.Tx, itemID, source string, topics []string) error {
	for _, t := range topics {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO item_topics(item_id, topic, source) VALUES(?, ?, ?)`, itemID, t, source); err != nil {
			return Internalf("saving topic %s for %s: %v", t, itemID, err)
		}
	}
	return nil
}

// RecordIdeaTopics stores explicit topic tags on the item an idea's words filed as, found by the
// words' hash, so a refiled idea names the same item its first filing created.
func RecordIdeaTopics(ctx context.Context, tx *store.Tx, wordsHash string, topics []string) error {
	var itemID string
	if err := tx.Reader().QueryRow(`SELECT item_id FROM idea_intake WHERE words_hash = ?`, wordsHash).Scan(&itemID); err != nil {
		return Internalf("finding the item of idea %s: %v", wordsHash, err)
	}
	return RecordItemTopics(ctx, tx, itemID, TopicSourceExplicit, topics)
}

// ReplaceItemTopics replaces an item's document-inherited topic tags inside the caller's write
// transaction. Tags from other sources stay.
func ReplaceItemTopics(ctx context.Context, tx *store.Tx, itemID string, topics []string) error {
	if _, err := tx.Exec(`DELETE FROM item_topics WHERE item_id = ? AND source = ?`, itemID, TopicSourceDoc); err != nil {
		return Internalf("clearing topics of %s: %v", itemID, err)
	}
	return RecordItemTopics(ctx, tx, itemID, TopicSourceDoc, topics)
}

// ItemTopics answers an item's topic tags from every source, deduplicated and in sorted order;
// an item with none answers nil. A store without the item_topics table answers nil.
func ItemTopics(r *store.Reader, itemID string) ([]string, error) {
	return readItemTopics(r, itemID, `SELECT DISTINCT topic FROM item_topics WHERE item_id = ? ORDER BY topic`, itemID)
}

// ItemDocTopics answers the topic tags document sync owns (source "doc"), sorted; an item with
// none answers nil. Sync compares a document against these, never against the full union.
func ItemDocTopics(r *store.Reader, itemID string) ([]string, error) {
	return readItemTopics(r, itemID, `SELECT topic FROM item_topics WHERE item_id = ? AND source = ? ORDER BY topic`, itemID, TopicSourceDoc)
}

func readItemTopics(r *store.Reader, itemID, query string, args ...any) ([]string, error) {
	present, err := hasItemTopicsTable(r)
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, nil
	}
	rows, err := r.Query(query, args...)
	if err != nil {
		return nil, Internalf("reading topics of %s: %v", itemID, err)
	}
	defer rows.Close()
	var topics []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, Internalf("reading topics of %s: %v", itemID, err)
		}
		topics = append(topics, t)
	}
	if err := rows.Err(); err != nil {
		return nil, Internalf("reading topics of %s: %v", itemID, err)
	}
	return topics, nil
}

// hasItemTopicsTable reports whether the store has the item_topics table. A store written before
// the table existed has no topics, and a read-only open does not create it.
func hasItemTopicsTable(r *store.Reader) (bool, error) {
	var present bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type='table' AND name='item_topics')`).Scan(&present); err != nil {
		return false, Internalf("checking item_topics table: %v", err)
	}
	return present, nil
}
