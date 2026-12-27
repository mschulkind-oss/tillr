package watch

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"slices"
	"sort"
)

// causeKeyPrefix starts the subject key of a folded cause group, so one unresolved
// episode per rule holds for each cause (D-TW5).
const causeKeyPrefix = "cause:"

// foldDerivedCauses applies each rule's when.fold_by to its judged subjects, using the
// item-terminal lookup that the reconcile pass will use too.
func foldDerivedCauses(rules []Rule, derived []map[string]*condition, lookup itemTerminalChecker) {
	for i := range derived {
		if i < len(rules) && len(rules[i].When.FoldBy) > 0 {
			derived[i] = foldCauseSubjects(rules[i], derived[i], lookup)
		}
	}
}

// foldCauseSubjects regroups judged subjects by causal fingerprint. Each subject is judged
// alone first: only subjects that fire fold. A firing subject whose item is finished leaves its
// group, and a subject whose fold fields are missing or empty keeps its own key. The result
// keys each group as causeKeyPrefix + fingerprint, so a group resolves when no member fires.
func foldCauseSubjects(r Rule, subjects map[string]*condition, lookup itemTerminalChecker) map[string]*condition {
	if len(r.When.FoldBy) == 0 || len(subjects) == 0 {
		return subjects
	}
	keys := make([]string, 0, len(subjects))
	for key := range subjects {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	out := make(map[string]*condition, len(subjects))
	groups := map[string]*condition{}
	for _, key := range keys {
		c := subjects[key]
		if c == nil || !c.fires(r.When) {
			out[key] = c
			continue
		}
		fp, ok := causalFingerprint(r, c)
		if !ok {
			out[key] = c
			continue
		}
		if reason, _ := lookup.reason(&r, key); reason != "" {
			continue
		}
		g := groups[fp]
		if g == nil {
			g = &condition{}
			groups[fp] = g
		}
		mergeCauseMember(g, c)
	}
	for fp, g := range groups {
		out[causeKeyPrefix+fp] = g
	}
	return out
}

// causalFingerprint hashes the rule ID and the values of the fold fields on a subject's
// newest event. A missing or empty field gives no fingerprint, so that subject does not fold.
func causalFingerprint(r Rule, c *condition) (string, bool) {
	if len(c.events) == 0 || c.events[len(c.events)-1].lookup == nil {
		return "", false
	}
	lookup := c.events[len(c.events)-1].lookup
	h := sha256.New()
	write := func(s string) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	write(r.ID)
	for _, name := range r.When.FoldBy {
		text, ok := foldText(lookup(name))
		if !ok {
			return "", false
		}
		write(name)
		write(text)
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

// foldText renders one fold field value. Nil and empty strings do not fold.
func foldText(v any) (string, bool) {
	switch x := v.(type) {
	case nil:
		return "", false
	case string:
		return x, x != ""
	case bool:
		if x {
			return "true", true
		}
		return "false", true
	}
	if text := numberText(v); text != "" {
		return text, true
	}
	return "", false
}

// mergeCauseMember adds a firing member's observations to its cause group, so the group
// fires while any member does.
func mergeCauseMember(g, c *condition) {
	g.events = append(g.events, c.events...)
	sort.SliceStable(g.events, func(i, j int) bool { return g.events[i].Seq < g.events[j].Seq })
	g.clears = append(g.clears, c.clears...)
	slices.Sort(g.clears)
	g.projectionMatch = g.projectionMatch || c.projectionMatch
	g.armed = g.armed || c.armed
	if c.waitAge > g.waitAge {
		g.waitAge = c.waitAge
	}
	if c.subjectSeq > g.subjectSeq {
		g.subjectSeq = c.subjectSeq
	}
	if c.hadPrevious && (!g.hadPrevious || c.previous.Seq > g.previous.Seq) {
		g.previous, g.hadPrevious = c.previous, true
	}
	if g.pair == ([2]string{}) {
		g.pair = c.pair
	}
}
