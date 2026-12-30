// Architecture and invariants: docs/reference/tillr-queue-persistence.md
package item

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// A roadmap is a tracked docs/**/roadmap.md in the sync input, not a fixed inventory.
func isRoadmap(file string, selected ...[]string) bool {
	if len(selected) > 0 && len(selected[0]) > 0 {
		return containsID(selected[0], file)
	}
	return strings.HasPrefix(file, "docs/") && path.Base(file) == "roadmap.md"
}

var excludedSections = []string{"What this page does not cover", "What this file does not cover", "Reference"}

// roadmapSections visits prose outside code fences, tracking parked and scope-exclusion
// headings and all their descendants until a heading at the same or a higher level ends them.
func roadmapSections(doc SyncDocument, visit func(int, string, bool, bool)) {
	fence := fenceState{}
	parkedDepth, excludedDepth := 0, 0
	for i, line := range splitLines(doc.Content) {
		if fence.step(line) {
			continue
		}
		if h := headingLine.FindStringSubmatch(line); h != nil {
			depth := len(h[1])
			title := strings.TrimSpace(strings.TrimRight(h[2], "#"))
			if parkedDepth != 0 && depth <= parkedDepth {
				parkedDepth = 0
			}
			if excludedDepth != 0 && depth <= excludedDepth {
				excludedDepth = 0
			}
			for _, section := range parkedSections {
				if strings.HasPrefix(title, section) && parkedDepth == 0 {
					parkedDepth = depth
				}
			}
			for _, section := range excludedSections {
				if strings.HasPrefix(title, section) && excludedDepth == 0 {
					excludedDepth = depth
				}
			}
		}
		visit(i+1, line, parkedDepth != 0, excludedDepth != 0)
	}
}

// roadmapLines visits prose outside code fences, tracking a parked heading and
// all its descendants until a heading at the same or a higher level ends it.
func roadmapLines(doc SyncDocument, visit func(int, string, bool)) {
	roadmapSections(doc, func(line int, text string, parked, _ bool) {
		visit(line, text, parked)
	})
}

func roadmapLink(file, target string) string {
	if strings.Contains(target, ":") || strings.HasPrefix(target, "#") || strings.HasPrefix(target, "/") {
		return ""
	}
	target, _, _ = strings.Cut(target, "#")
	return path.Clean(path.Join(path.Dir(file), target))
}

// skippedOpenRoadmapEntries accounts for active roadmap prose that cannot become an item and
// for links that explicitly suppress planning with planning-actions: none. It is diagnostic only.
func skippedOpenRoadmapEntries(docs []SyncDocument, blocks []syncBlock, selected []string) []SyncSkippedRoadmapEntry {
	byPath := make(map[string]SyncDocument, len(docs))
	for _, doc := range docs {
		byPath[doc.Path] = doc
	}
	blockLines := make(map[string]map[int]bool)
	for _, b := range blocks {
		lines := blockLines[b.file]
		if lines == nil {
			lines = make(map[int]bool)
			blockLines[b.file] = lines
		}
		for ln := b.line; ln < b.directiveEnd; ln++ {
			lines[ln] = true
		}
		for _, ln := range b.criterionLines {
			lines[ln] = true
		}
	}
	var out []SyncSkippedRoadmapEntry
	for _, doc := range docs {
		if !isRoadmap(doc.Path, selected) {
			continue
		}
		heading := ""
		inBlock := false
		docBlockLines := blockLines[doc.Path]
		roadmapSections(doc, func(line int, text string, parked, excluded bool) {
			trimmed := strings.TrimSpace(text)
			if strings.HasPrefix(trimmed, "<!-- tillr: item") && !strings.Contains(trimmed, "<!-- /tillr: item -->") {
				inBlock = true
				return
			}
			if strings.Contains(trimmed, "<!-- /tillr: item -->") {
				inBlock = false
				return
			}
			if h := headingLine.FindStringSubmatch(text); h != nil {
				inBlock = false
				depth := len(h[1])
				title := strings.TrimSpace(strings.TrimRight(h[2], "#"))
				if depth == 2 {
					heading = title
				} else if depth < 2 {
					heading = ""
				}
				return
			}
			if inBlock || docBlockLines[line] {
				return
			}
			if parked || excluded || !listMarker.MatchString(trimmed) {
				return
			}
			leading := len(text) - len(strings.TrimLeft(text, " \t"))
			if leading > 2 {
				return
			}
			matches := roadmapLinkEntry.FindAllStringSubmatch(text, -1)
			for _, match := range matches {
				target := roadmapLink(doc.Path, match[2])
				if target == "" {
					continue
				}
				title := strings.TrimSpace(match[1])
				if !strings.HasSuffix(target, ".md") {
					out = append(out, SyncSkippedRoadmapEntry{
						Roadmap: doc.Path, Heading: heading, Line: line, Title: title,
						Path: target, Reason: "unsupported-target",
					})
					continue
				}
				targetDoc, ok := byPath[target]
				if !ok || !isPlanningActionsNone(targetDoc.Content) {
					continue
				}
				out = append(out, SyncSkippedRoadmapEntry{
					Roadmap: doc.Path, Heading: heading, Line: line, Title: title,
					Path: target, Reason: "planning-actions-none",
				})
			}
			if len(matches) != 0 {
				return
			}
			bold := bulletTitle.FindStringSubmatch(text)
			marker := listMarker.FindString(strings.TrimSpace(text))
			title := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), marker))
			if bold != nil {
				title = strings.TrimSpace(strings.TrimSuffix(bold[2], ":"))
			}
			if title != "" {
				out = append(out, SyncSkippedRoadmapEntry{
					Roadmap: doc.Path, Heading: heading, Line: line, Title: title, Reason: "skipped-roadmap-entry",
				})
			}
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Roadmap != out[j].Roadmap {
			return out[i].Roadmap < out[j].Roadmap
		}
		return out[i].Line < out[j].Line
	})
	return out
}

// roadmapBlocks interleaves entries, not individual blocks. A linked document
// belongs to the first roadmap reaching it; its blocks remain together.
func roadmapBlocks(docs []SyncDocument, blocks []syncBlock, selected []string) []syncBlock {
	docs = append([]SyncDocument(nil), docs...)
	sort.SliceStable(docs, func(i, j int) bool {
		if len(selected) > 0 {
			position := func(file string) int {
				for n, p := range selected {
					if p == file {
						return n
					}
				}
				return len(selected)
			}
			if a, b := position(docs[i].Path), position(docs[j].Path); a != b {
				return a < b
			}
		}
		return docs[i].Path < docs[j].Path
	})
	byFile := map[string][]syncBlock{}
	for _, b := range blocks {
		byFile[b.file] = append(byFile[b.file], b)
	}
	scoped := len(selected) > 0
	var parkedTargets map[string]bool
	if scoped {
		parkedTargets = parkedDocuments(docs, selected)
	}
	claimed := map[string]bool{}
	var roadmaps [][][]syncBlock
	for _, d := range docs {
		if !isRoadmap(d.Path, selected) {
			continue
		}
		var entries [][]syncBlock
		sectionHeading := ""
		roadmapSections(d, func(line int, text string, parked, excluded bool) {
			if h := headingLine.FindStringSubmatch(text); h != nil {
				depth := len(h[1])
				title := strings.TrimSpace(strings.TrimRight(h[2], "#"))
				if depth == 2 {
					sectionHeading = title
				} else if depth < 2 {
					sectionHeading = ""
				}
			}
			if parked || (scoped && excluded) {
				return
			}
			for _, b := range byFile[d.Path] {
				if b.line == line {
					b.milestone = sectionHeading
					entries = append(entries, []syncBlock{b})
				}
			}
			for _, m := range linkTarget.FindAllStringSubmatch(text, -1) {
				target := roadmapLink(d.Path, m[1])
				if isRoadmap(target) || (scoped && (isRoadmap(target, selected) || parkedTargets[target])) || claimed[target] || len(byFile[target]) == 0 {
					continue
				}
				claimed[target] = true
				linked := make([]syncBlock, len(byFile[target]))
				for i, b := range byFile[target] {
					b.milestone = sectionHeading
					linked[i] = b
				}
				entries = append(entries, linked)
			}
		})
		roadmaps = append(roadmaps, entries)
	}
	result := []syncBlock{}
	seen := map[string]bool{}
	appendBlocks := func(bs []syncBlock) {
		for _, b := range bs {
			key := fmt.Sprintf("%s:%d", b.file, b.line)
			if !seen[key] {
				result = append(result, b)
				seen[key] = true
			}
		}
	}
	for i := 0; ; i++ {
		any := false
		for _, entries := range roadmaps {
			if i < len(entries) {
				any = true
				appendBlocks(entries[i])
			}
		}
		if !any {
			break
		}
	}
	if !scoped {
		for _, d := range docs {
			appendBlocks(byFile[d.Path])
		}
	}
	return result
}

// appendKeys allocates a batch beyond the old maximum without respacing it.
// One item keeps the familiar suffix m; larger batches use fixed-width base-36
// counters after that suffix instead of growing one digit per imported item.
func appendKeys(last string, n int) []string {
	keys := make([]string, n)
	if n == 1 {
		keys[0] = last + "m"
		return keys
	}
	width, capacity := 1, 36
	for capacity <= n {
		width++
		capacity *= 36
	}
	for i := range keys {
		digits := make([]byte, width)
		value := i + 1
		for j := width - 1; j >= 0; j-- {
			digits[j] = RankAlphabet[value%36]
			value /= 36
		}
		keys[i] = last + "m" + string(digits)
	}
	return keys
}

type roadmapRankPlan struct {
	ranks         map[string]string // active in-order roadmap item_id -> r-00010, r-00020, ...
	governingFile map[string]string // roadmap-backed item_id -> governing roadmap file path
	staleRanks    map[string]string // historical item_id -> former governing roadmap; nil for non-roadmap sync
	orderedIDs    []string          // active in-order roadmap item IDs in interleaved top-to-bottom order
}

func planRoadmapRanks(
	in SyncInput,
	docs []SyncDocument,
	blocks []syncBlock,
	dm designMirrorPlan,
	held map[string]storedState,
	parking map[string]bool,
	payloadStates map[string]string,
) roadmapRankPlan {
	out := roadmapRankPlan{
		ranks:         map[string]string{},
		governingFile: map[string]string{},
	}
	if len(in.Roadmaps) == 0 {
		return out
	}

	sortedDocs := append([]SyncDocument(nil), docs...)
	sort.SliceStable(sortedDocs, func(i, j int) bool {
		position := func(file string) int {
			for n, p := range in.Roadmaps {
				if p == file {
					return n
				}
			}
			return len(in.Roadmaps)
		}
		if a, b := position(sortedDocs[i].Path), position(sortedDocs[j].Path); a != b {
			return a < b
		}
		return sortedDocs[i].Path < sortedDocs[j].Path
	})

	blocksByFile := map[string][]syncBlock{}
	for _, b := range blocks {
		blocksByFile[b.file] = append(blocksByFile[b.file], b)
	}
	designByTarget := map[string]string{}
	for _, e := range dm.entries {
		if !e.parkedOnly {
			designByTarget[e.target] = e.id
		} else if designByTarget[e.target] == "" {
			designByTarget[e.target] = e.id
		}
	}

	scanned := map[string]bool{}
	claimed := map[string]bool{}
	var roadmaps [][][]string
	for _, d := range sortedDocs {
		if !isRoadmap(d.Path, in.Roadmaps) {
			continue
		}
		scanned[d.Path] = true
		var entries [][]string
		roadmapSections(d, func(line int, text string, parked, excluded bool) {
			if excluded {
				return
			}
			if parked {
				for _, b := range blocksByFile[d.Path] {
					if b.line == line && out.governingFile[b.payload.ItemID] == "" {
						out.governingFile[b.payload.ItemID] = d.Path
					}
				}
				for _, m := range linkWithTitle.FindAllStringSubmatch(text, -1) {
					if isReferenceLinkTitle(m) {
						continue
					}
					target := roadmapLink(d.Path, m[1])
					if target == "" || isRoadmap(target) || isRoadmap(target, in.Roadmaps) {
						continue
					}
					for _, b := range blocksByFile[target] {
						if out.governingFile[b.payload.ItemID] == "" {
							out.governingFile[b.payload.ItemID] = d.Path
						}
					}
					if id := designByTarget[target]; id != "" && out.governingFile[id] == "" {
						out.governingFile[id] = d.Path
					}
					for _, tid := range dm.companion.tasksByParent[target] {
						if out.governingFile[tid] == "" {
							out.governingFile[tid] = d.Path
						}
					}
				}
				return
			}

			for _, b := range blocksByFile[d.Path] {
				if b.line == line {
					id := b.payload.ItemID
					if out.governingFile[id] == "" {
						out.governingFile[id] = d.Path
					}
					entries = append(entries, []string{id})
				}
			}
			for _, m := range linkWithTitle.FindAllStringSubmatch(text, -1) {
				if isReferenceLinkTitle(m) {
					continue
				}
				target := roadmapLink(d.Path, m[1])
				if target == "" || isRoadmap(target) || isRoadmap(target, in.Roadmaps) {
					continue
				}
				if claimed[target] {
					continue
				}
				var entry []string
				if len(blocksByFile[target]) > 0 {
					claimed[target] = true
					for _, b := range blocksByFile[target] {
						id := b.payload.ItemID
						if out.governingFile[id] == "" {
							out.governingFile[id] = d.Path
						}
						entry = append(entry, id)
					}
				}
				if id := designByTarget[target]; id != "" {
					claimed[target] = true
					if out.governingFile[id] == "" {
						out.governingFile[id] = d.Path
					}
					entry = append(entry, id)
				}
				if len(dm.companion.tasksByParent[target]) > 0 {
					claimed[target] = true
					for _, tid := range dm.companion.tasksByParent[target] {
						if out.governingFile[tid] == "" {
							out.governingFile[tid] = d.Path
						}
						entry = append(entry, tid)
					}
				}
				if len(entry) > 0 {
					entries = append(entries, entry)
				}
			}
		})
		roadmaps = append(roadmaps, entries)
	}

	out.staleRanks = map[string]string{}
	for id, st := range held {
		if scanned[st.roadmapFile] && out.governingFile[id] == "" {
			out.staleRanks[id] = st.roadmapFile
		}
	}

	seen := map[string]bool{}
	var interleaved []string
	for i := 0; ; i++ {
		any := false
		for _, entries := range roadmaps {
			if i < len(entries) {
				any = true
				for _, id := range entries[i] {
					if !seen[id] {
						seen[id] = true
						interleaved = append(interleaved, id)
					}
				}
			}
		}
		if !any {
			break
		}
	}

	for _, id := range interleaved {
		state := payloadStates[id]
		if state == "" {
			if st, ok := held[id]; ok {
				state = st.state
			}
		}
		if InOrder(state) && !parking[id] {
			out.orderedIDs = append(out.orderedIDs, id)
		}
	}
	for i, id := range out.orderedIDs {
		out.ranks[id] = fmt.Sprintf("r-%05d", (i+1)*10)
	}
	return out
}

func setRoadmapRankAndFile(ctx context.Context, tx *store.Tx, itemID, rank, roadmapFile string, at time.Time) (bool, error) {
	payload, _, err := readStoredItem(tx.Reader(), itemID)
	if err != nil {
		return false, err
	}
	if payload.Rank == rank && payload.RoadmapFile == roadmapFile {
		return false, nil
	}
	if payload.Rank == rank {
		if _, err := tx.Exec(`UPDATE items SET roadmap_file = ? WHERE item_id = ?`, roadmapFile, itemID); err != nil {
			return false, Internalf("recording roadmap_file for %q: %v", itemID, err)
		}
		return false, nil
	}
	if _, err := tx.Exec(`UPDATE items SET rank = ?, roadmap_file = ?, updated_at = ? WHERE item_id = ?`, rank, roadmapFile, at.UnixMilli(), itemID); err != nil {
		return false, Internalf("updating roadmap rank for %q: %v", itemID, err)
	}
	payload.Rank = rank
	payload.RoadmapFile = roadmapFile
	payload.UpdatedAt = at.UTC().Format(time.RFC3339)
	body, err := marshalItemUpdatePayload(payload)
	if err != nil {
		return false, Internalf("encoding roadmap rank update: %v", err)
	}
	seq, err := tx.Append(event.Event{Kind: UpdateKind, ObjectType: "item", ObjectID: &payload.ItemID, Payload: body, At: at})
	if err != nil {
		return false, Internalf("appending roadmap rank update: %v", err)
	}
	if _, err := tx.Exec(`UPDATE items SET event_seq = ? WHERE item_id = ?`, seq, itemID); err != nil {
		return false, Internalf("recording event sequence for %q: %v", itemID, err)
	}
	return true, nil
}

func recomputeAnchoredRanks(ctx context.Context, tx *store.Tx, at time.Time, report *SyncReport) error {
	rows, err := tx.Reader().Query(
		`SELECT item_id, rank, state, rank_before
		   FROM items
		  WHERE rank_before != '' AND roadmap_file = ''
		  ORDER BY CASE WHEN rank = '' THEN 1 ELSE 0 END, rank, item_id`)
	if err != nil {
		return Internalf("reading anchored items: %v", err)
	}
	type anchoredItem struct {
		id, rank, state, target string
	}
	var anchored []anchoredItem
	for rows.Next() {
		var a anchoredItem
		if err := rows.Scan(&a.id, &a.rank, &a.state, &a.target); err != nil {
			rows.Close()
			return Internalf("scanning anchored item: %v", err)
		}
		anchored = append(anchored, a)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if len(anchored) == 0 {
		return nil
	}

	// Group the in-order anchored items by their rank_before target. Each group keeps
	// the query order (rank, then id) and is allocated as one interval, so siblings
	// share the widest window that holds them rather than each consuming the gap.
	type anchoredGroup struct {
		target, targetRank string
		items              []anchoredItem
	}
	var groups []*anchoredGroup
	byTarget := map[string]*anchoredGroup{}
	for _, a := range anchored {
		if !InOrder(a.state) {
			continue
		}
		var targetRank, targetState string
		err := tx.Reader().QueryRow(`SELECT rank, state FROM items WHERE item_id = ?`, a.target).Scan(&targetRank, &targetState)
		if err != nil || !InOrder(targetState) || targetRank == "" {
			// Target is missing, parked, or finished: keep last key.
			continue
		}
		g, ok := byTarget[a.target]
		if !ok {
			g = &anchoredGroup{target: a.target, targetRank: targetRank}
			byTarget[a.target] = g
			groups = append(groups, g)
		}
		g.items = append(g.items, a)
	}

	for _, g := range groups {
		lo, err := anchoredLowerBound(tx, g.target, g.targetRank)
		if err != nil {
			return err
		}
		// Existing keys already strictly ascending inside (lo, targetRank) are kept.
		valid := true
		prev := lo
		for _, a := range g.items {
			if a.rank == "" || a.rank <= prev || a.rank >= g.targetRank {
				valid = false
				break
			}
			prev = a.rank
		}
		if valid {
			continue
		}
		desired, err := anchoredGroupRanks(lo, g.targetRank, len(g.items))
		if err != nil {
			return Internalf("no sparse rank key available between %q and %q for anchored items under %q: %v", lo, g.targetRank, g.target, err)
		}
		for i, a := range g.items {
			if a.rank == desired[i] {
				continue
			}
			if err := writeAnchoredRank(tx, a.id, desired[i], at); err != nil {
				return err
			}
			if !containsID(report.Updated, a.id) {
				report.Updated = append(report.Updated, a.id)
			}
		}
	}
	return nil
}

// anchoredLowerBound is the largest in-order rank below targetRank held by an item
// not anchored to target, clamped up to "r-" for an "r-" roadmap target.
func anchoredLowerBound(tx *store.Tx, target, targetRank string) (string, error) {
	lo := ""
	prevRows, err := tx.Reader().Query(
		`SELECT rank, state FROM items
		  WHERE item_id != ? AND rank_before != ? AND rank != '' AND rank < ?`,
		target, target, targetRank)
	if err != nil {
		return "", Internalf("reading preceding ranks for %q: %v", target, err)
	}
	defer prevRows.Close()
	for prevRows.Next() {
		var r, st string
		if err := prevRows.Scan(&r, &st); err != nil {
			return "", err
		}
		if InOrder(st) && r > lo {
			lo = r
		}
	}
	if err := prevRows.Err(); err != nil {
		return "", err
	}
	if strings.HasPrefix(targetRank, "r-") && lo < "r-" {
		lo = "r-"
	}
	return lo, nil
}

// anchoredGroupRanks allocates n ranks for a group of anchored siblings in the
// interval (lo, hi). A strict allocation is used whenever one exists. In an
// exhausted finite gap (hi == lo + a0^k, or lo >= hi), the first totalAvail items
// take lo + a0^1..a0^totalAvail and the rest take hi, leaving roadmap ranks untouched
// until a full sync separates the anchors.
func anchoredGroupRanks(lo, hi string, n int) ([]string, error) {
	if keys, ok := intervalKeys(lo, hi, n, true); ok {
		return keys, nil
	}
	totalAvail := 0
	a0 := ""
	if lo < hi {
		totalAvail = len(hi) - len(lo) - 1
		a0 = hi[len(lo) : len(lo)+1]
	}
	out := make([]string, n)
	for i := range out {
		if i < totalAvail {
			out[i] = lo + strings.Repeat(a0, i+1)
		} else {
			out[i] = hi
		}
	}
	return out, nil
}

// writeAnchoredRank sets one anchored item's rank and records the update event.
func writeAnchoredRank(tx *store.Tx, id, newRank string, at time.Time) error {
	payload, _, err := readStoredItem(tx.Reader(), id)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE items SET rank = ?, updated_at = ? WHERE item_id = ?`, newRank, at.UnixMilli(), id); err != nil {
		return Internalf("updating anchored rank for %q: %v", id, err)
	}
	payload.Rank = newRank
	payload.UpdatedAt = at.UTC().Format(time.RFC3339)
	body, err := marshalItemUpdatePayload(payload)
	if err != nil {
		return Internalf("encoding anchored rank update: %v", err)
	}
	seq, err := tx.Append(event.Event{Kind: UpdateKind, ObjectType: "item", ObjectID: &payload.ItemID, Payload: body, At: at})
	if err != nil {
		return Internalf("appending anchored rank update: %v", err)
	}
	if _, err := tx.Exec(`UPDATE items SET event_seq = ? WHERE item_id = ?`, seq, id); err != nil {
		return Internalf("recording event sequence for %q: %v", id, err)
	}
	return nil
}
