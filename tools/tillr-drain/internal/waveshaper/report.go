package waveshaper

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"unicode/utf8"
)

// The four hint kinds. A report may name no other kind.
const (
	KindPathHints        = "path_hints"
	KindAlreadySatisfied = "already_satisfied"
	KindSequenceOrBundle = "sequence_or_bundle"
	KindRiskTier         = "risk_tier"
)

// The two relations of a sequence_or_bundle hint.
const (
	RelationAfter  = "after"
	RelationBundle = "bundle"
)

// MaxReportBytes is the largest report the session may write.
const MaxReportBytes = 64 << 10

const (
	maxReasonRunes = 200
	maxPaths       = 20
	maxHintCommits = 3
	maxBundleItems = 4
)

// Drop reasons. A content error drops one hint and is counted under one of these.
const (
	DropReason   = "reason"
	DropItem     = "item"
	DropPath     = "path"
	DropCommit   = "commit"
	DropSequence = "sequence"
	DropCycle    = "cycle"
	DropTier     = "tier"
)

var validTiers = []string{"fast", "standard", "design"}

// knownKeys is every field name a report may use, at any depth. A key that differs in case from
// one of these is refused, because the JSON decoder would otherwise match it silently.
var knownKeys = []string{"snapshot_id", "hints", "item_id", "kind", "reason", "paths", "commits", "relation", "items", "tier"}

// Hint is one accepted suggestion about one item.
type Hint struct {
	ItemID   string   `json:"item_id"`
	Kind     string   `json:"kind"`
	Reason   string   `json:"reason"`
	Paths    []string `json:"paths,omitempty"`
	Commits  []string `json:"commits,omitempty"`
	Relation string   `json:"relation,omitempty"`
	Items    []string `json:"items,omitempty"`
	Tier     string   `json:"tier,omitempty"`
}

// Report is a parsed, validated report: the hints that survived, and how many were dropped per reason.
type Report struct {
	Hints   []Hint
	Dropped map[string]int
}

type rawReport struct {
	SnapshotID *string    `json:"snapshot_id"`
	Hints      *[]rawHint `json:"hints"`
}

type rawHint struct {
	ItemID   *string   `json:"item_id"`
	Kind     *string   `json:"kind"`
	Reason   *string   `json:"reason"`
	Paths    *[]string `json:"paths"`
	Commits  *[]string `json:"commits"`
	Relation *string   `json:"relation"`
	Items    *[]string `json:"items"`
	Tier     *string   `json:"tier"`
}

// ParseReport validates a session's report against the snapshot it was given. A shape error
// rejects the whole report and returns an error with an empty Report. A content error drops
// only its own hint and counts it. The function is pure: it reads no file, store or clock.
func ParseReport(raw []byte, snap Snapshot) (Report, error) {
	if len(raw) > MaxReportBytes {
		return Report{}, shapeError("the report is over %d bytes", MaxReportBytes)
	}
	if err := checkKeys(raw); err != nil {
		return Report{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var doc rawReport
	if err := dec.Decode(&doc); err != nil {
		return Report{}, shapeError("decoding the report: %v", err)
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return Report{}, shapeError("the report holds more than one JSON document")
	}
	if doc.SnapshotID == nil || *doc.SnapshotID != snap.ID {
		return Report{}, shapeError("the report is not for snapshot %q", snap.ID)
	}
	if doc.Hints == nil {
		return Report{}, shapeError("the report has no hints list")
	}
	seen := map[string]bool{}
	for _, h := range *doc.Hints {
		if err := h.shape(); err != nil {
			return Report{}, err
		}
		key := *h.ItemID + "\x00" + *h.Kind
		if seen[key] {
			return Report{}, shapeError("item %s has two %s hints", *h.ItemID, *h.Kind)
		}
		seen[key] = true
	}
	return judge(*doc.Hints, snap), nil
}

// checkKeys walks the document and refuses any key that is not spelled exactly as a known field,
// and any key that repeats within one object.
func checkKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := walkValue(dec); err != nil {
		return shapeError("decoding the report: %v", err)
	}
	return nil
}

func walkValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := kt.(string)
			if !ok {
				return errors.New("an object key is not a string")
			}
			if !slices.Contains(knownKeys, key) {
				return shapeError("unknown or mis-cased field %q", key)
			}
			if seen[key] {
				return shapeError("duplicate field %q", key)
			}
			seen[key] = true
			if err := walkValue(dec); err != nil {
				return err
			}
		}
	case '[':
		for dec.More() {
			if err := walkValue(dec); err != nil {
				return err
			}
		}
	}
	_, err = dec.Token() // the closing delimiter
	return err
}

// shape checks that a hint has exactly the fields its kind needs, and no others.
func (h rawHint) shape() error {
	if h.ItemID == nil || h.Kind == nil || h.Reason == nil {
		return shapeError("a hint lacks item_id, kind or reason")
	}
	var required []string
	switch *h.Kind {
	case KindPathHints:
		required = []string{"paths"}
	case KindAlreadySatisfied:
		required = []string{"commits"}
	case KindSequenceOrBundle:
		required = []string{"relation", "items"}
	case KindRiskTier:
		required = []string{"tier"}
	default:
		return shapeError("unknown hint kind %q", *h.Kind)
	}
	fields := []struct {
		name    string
		present bool
	}{
		{"paths", h.Paths != nil},
		{"commits", h.Commits != nil},
		{"relation", h.Relation != nil},
		{"items", h.Items != nil},
		{"tier", h.Tier != nil},
	}
	for _, f := range fields {
		want := slices.Contains(required, f.name)
		switch {
		case want && !f.present:
			return shapeError("a %s hint lacks %s", *h.Kind, f.name)
		case !want && f.present:
			return shapeError("a %s hint has field %s, which belongs to another kind", *h.Kind, f.name)
		}
	}
	return nil
}

func shapeError(format string, args ...any) error {
	return fmt.Errorf("wave-shaper report: "+format, args...)
}

// judge applies the content rules to every hint that passed the shape check.
func judge(raw []rawHint, snap Snapshot) Report {
	selected := map[string]bool{}
	for _, it := range snap.Items {
		selected[it.ID] = true
	}
	known := map[string]bool{}
	for id := range selected {
		known[id] = true
	}
	for _, it := range snap.Running {
		known[it.ID] = true
	}
	commits := map[string]bool{}
	for _, c := range snap.Commits {
		commits[c.SHA] = true
	}
	out := Report{Dropped: map[string]int{}}
	var kept []Hint
	for _, r := range raw {
		h := toHint(r)
		if reason := contentDrop(h, selected, known, commits); reason != "" {
			out.Dropped[reason]++
			continue
		}
		kept = append(kept, h)
	}
	// Drop every after hint that lies on a cycle. Each item holds at most one sequence hint, so the
	// after hints form a functional graph and a walk from the named item finds any cycle.
	after := map[string]string{}
	for _, h := range kept {
		if h.Kind == KindSequenceOrBundle && h.Relation == RelationAfter {
			after[h.ItemID] = h.Items[0]
		}
	}
	survivors := kept[:0]
	for _, h := range kept {
		if h.Kind == KindSequenceOrBundle && h.Relation == RelationAfter && onCycle(h.ItemID, after) {
			out.Dropped[DropCycle]++
			continue
		}
		survivors = append(survivors, h)
	}
	out.Hints = survivors
	return out
}

func onCycle(item string, after map[string]string) bool {
	x := after[item]
	for steps := 0; steps <= len(after); steps++ {
		if x == item {
			return true
		}
		next, ok := after[x]
		if !ok {
			return false
		}
		x = next
	}
	return false
}

func toHint(r rawHint) Hint {
	h := Hint{ItemID: *r.ItemID, Kind: *r.Kind, Reason: *r.Reason}
	if r.Paths != nil {
		h.Paths = *r.Paths
	}
	if r.Commits != nil {
		h.Commits = *r.Commits
	}
	if r.Relation != nil {
		h.Relation = *r.Relation
	}
	if r.Items != nil {
		h.Items = *r.Items
	}
	if r.Tier != nil {
		h.Tier = *r.Tier
	}
	return h
}

// contentDrop answers the reason a hint is dropped, or "" when it is kept.
func contentDrop(h Hint, selected, known, commits map[string]bool) string {
	if !selected[h.ItemID] {
		return DropItem
	}
	if n := utf8.RuneCountInString(h.Reason); n == 0 || n > maxReasonRunes {
		return DropReason
	}
	switch h.Kind {
	case KindPathHints:
		if len(h.Paths) == 0 || len(h.Paths) > maxPaths {
			return DropPath
		}
		for _, p := range h.Paths {
			if !validPath(p) {
				return DropPath
			}
		}
	case KindAlreadySatisfied:
		if len(h.Commits) == 0 || len(h.Commits) > maxHintCommits {
			return DropCommit
		}
		for _, sha := range h.Commits {
			if !commits[sha] {
				return DropCommit
			}
		}
	case KindSequenceOrBundle:
		switch h.Relation {
		case RelationAfter:
			if len(h.Items) != 1 {
				return DropSequence
			}
		case RelationBundle:
			if len(h.Items) == 0 || len(h.Items) > maxBundleItems {
				return DropSequence
			}
		default:
			return DropSequence
		}
		for _, id := range h.Items {
			if id == h.ItemID || !known[id] {
				return DropSequence
			}
		}
	case KindRiskTier:
		if !slices.Contains(validTiers, h.Tier) {
			return DropTier
		}
	}
	return ""
}

// validPath accepts a clean, relative, non-glob file path inside the repository. The file need not
// exist yet, because an item may create it. A trailing slash marks a directory, which is refused.
func validPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") || strings.ContainsAny(p, "*?[]{}") {
		return false
	}
	c := path.Clean(p)
	return c == p && c != "." && c != ".." && !strings.HasPrefix(c, "../")
}
