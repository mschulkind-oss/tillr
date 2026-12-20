package item

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
)

const bugItemPrefix = "item-bug-"

var bugMetadataPattern = regexp.MustCompile(`(?i)\b(?:bridge|flapboard|scraper|tracker)\b`)
var bugURLPattern = regexp.MustCompile(`(?i)https?://|(?:^|[\s(<])www\.`)

func bugItemID(docPath string) string {
	slug := strings.TrimSuffix(path.Base(filepathSlash(docPath)), ".md")
	return bugItemPrefix + strings.Trim(reconcileSlugRun.ReplaceAllString(strings.ToLower(slug), "-"), "-")
}

func filepathSlash(value string) string {
	return strings.ReplaceAll(value, "\\", "/")
}

func isBugItemID(id string) bool { return strings.HasPrefix(id, bugItemPrefix) }

func bugRoadmapTargets(docs []SyncDocument, selected []string) map[string]string {
	out := map[string]string{}
	for _, doc := range docs {
		if !isRoadmap(doc.Path, selected) {
			continue
		}
		roadmapSections(doc, func(_ int, text string, _ bool, excluded bool) {
			if excluded {
				return
			}
			for _, match := range linkTarget.FindAllStringSubmatch(text, -1) {
				target := roadmapLink(doc.Path, match[1])
				if strings.HasPrefix(target, "docs/bugs/") && strings.HasSuffix(target, ".md") {
					if out[target] == "" {
						out[target] = doc.Path
					}
				}
			}
		})
	}
	return out
}

// parseBugRecords turns only roadmap-linked canonical records into ordinary item blocks.
// The parser stays pure; the regular sync writer owns validation, diffing, and persistence.
func parseBugRecords(docs []SyncDocument, linked map[string]string, parked map[string]bool) ([]syncBlock, []SyncNote) {
	var blocks []syncBlock
	var findings []SyncNote
	for _, doc := range docs {
		if linked[doc.Path] == "" {
			continue
		}
		block, blockFindings := parseBugRecord(doc, parked[doc.Path], linked[doc.Path])
		findings = append(findings, blockFindings...)
		if block != nil && len(blockFindings) == 0 {
			blocks = append(blocks, *block)
		}
	}
	return blocks, findings
}

func parseBugRecord(doc SyncDocument, parked bool, roadmapFile string) (*syncBlock, []SyncNote) {
	lines := splitLines(doc.Content)
	var findings []SyncNote
	fail := func(line int, heading, rule, message string) {
		findings = append(findings, SyncNote{File: doc.Path, Heading: heading, Line: line, Rule: rule, Message: message})
	}

	frontEnd := -1
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		fail(1, "", "invalid-bug-frontmatter", "bug record must begin with YAML frontmatter")
		return nil, findings
	}
	front := map[string]string{}
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			frontEnd = i
			break
		}
		if key, value, ok := strings.Cut(lines[i], ":"); ok {
			value = strings.TrimSpace(value)
			if len(value) >= 2 && ((value[0] == '"' && value[len(value)-1] == '"') || (value[0] == '\'' && value[len(value)-1] == '\'')) {
				value = value[1 : len(value)-1]
			}
			front[strings.TrimSpace(key)] = value
		}
	}
	if frontEnd < 0 {
		fail(1, "", "invalid-bug-frontmatter", "bug record frontmatter has no closing delimiter")
		return nil, findings
	}
	for key, want := range map[string]string{"kind": "bug", "status": "accepted", "stage": "DECIDED"} {
		if got := strings.TrimSpace(front[key]); got != want {
			fail(1, "frontmatter", "invalid-bug-frontmatter", fmt.Sprintf("%s must be %q, got %q", key, want, got))
		}
	}
	title := strings.TrimSpace(front["title"])
	if title == "" {
		fail(1, "frontmatter", "missing-bug-title", "frontmatter title is required")
	}

	required := []string{"Summary", "Evidence", "Affected scope", "Completion criteria", "Dependencies"}
	sections := map[string][]string{}
	sectionLines := map[string]int{}
	current := ""
	fence := fenceState{}
	for i := frontEnd + 1; i < len(lines); i++ {
		if fence.step(lines[i]) {
			continue
		}
		if h := headingLine.FindStringSubmatch(lines[i]); h != nil {
			name := strings.TrimSpace(strings.TrimRight(h[2], "#"))
			if len(h[1]) == 1 && title != "" && name != title {
				fail(i+1, name, "bug-title-mismatch", "record heading must match the frontmatter title")
			}
			if len(h[1]) == 2 {
				current = name
				if _, ok := sections[current]; !ok {
					sections[current] = []string{}
					sectionLines[current] = i + 1
				}
				continue
			}
			if len(h[1]) < 2 {
				current = ""
			}
			continue
		}
		if current != "" {
			sections[current] = append(sections[current], lines[i])
		}
	}
	for _, heading := range required {
		text := strings.TrimSpace(strings.Join(sections[heading], "\n"))
		if text == "" {
			line := sectionLines[heading]
			if line == 0 {
				line = frontEnd + 2
			}
			fail(line, heading, "missing-bug-section", fmt.Sprintf("bug record requires a non-empty ## %s section", heading))
		}
	}

	text := string(doc.Content)
	if bugURLPattern.MatchString(text) {
		fail(1, "", "bug-record-external-url", "bug record Markdown must not contain an external URL; keep tracker lineage in SQLite")
	}
	if bugMetadataPattern.MatchString(text) {
		fail(1, "", "bug-record-tracker-metadata", "bug record Markdown must stay tool-neutral and must not name a bridge or scraper")
	}

	var criteria []criterion
	seen := map[string]bool{}
	for _, raw := range sections["Completion criteria"] {
		trimmed := strings.TrimSpace(raw)
		match := criterionLine.FindStringSubmatch(trimmed)
		if match == nil {
			continue
		}
		if seen[match[1]] {
			fail(sectionLines["Completion criteria"], "Completion criteria", "duplicate-criterion", fmt.Sprintf("criterion %q appears twice", match[1]))
			continue
		}
		seen[match[1]] = true
		criteria = append(criteria, criterion{CriterionID: match[1], Text: strings.TrimSpace(match[2])})
	}
	if !seen["c1"] {
		fail(sectionLines["Completion criteria"], "Completion criteria", "missing-criterion", "bug record carries no `- **c1:**` criterion")
	}
	if err := checkCriteria(bugItemID(doc.Path), criteria); err != nil {
		fail(sectionLines["Completion criteria"], "Completion criteria", "invalid-criteria", err.Error())
	}
	sort.Slice(criteria, func(i, j int) bool { return criteria[i].CriterionID < criteria[j].CriterionID })
	if len(findings) != 0 {
		return nil, findings
	}

	body := strings.TrimSpace(strings.Join(lines[frontEnd+1:], "\n"))
	topics, err := documentTopics(doc.Content)
	if err != nil {
		fail(1, "frontmatter", "topic-invalid", err.Error())
		return nil, findings
	}
	return &syncBlock{
		file:       doc.Path,
		heading:    title,
		line:       frontEnd + 2,
		parked:     parked,
		attributes: map[string]string{},
		payload: itemPayload{
			ItemID:       bugItemID(doc.Path),
			Title:        title,
			Task:         body,
			BodyRef:      doc.Path,
			DesignDoc:    doc.Path,
			RoadmapFile:  roadmapFile,
			Seat:         SeatBuild,
			Topics:       topics,
			Criteria:     criteria,
			BlockedBy:    []string{},
			AllowedPaths: []string{},
		},
	}, nil
}

func planRetiredBugRecords(held map[string]storedState, linked map[string]string, finished func(string) bool) []designMirrorTransition {
	var ids []string
	for id, st := range held {
		if !isBugItemID(id) || finished(st.state) || linked[cleanDocRef(st.designDoc)] != "" {
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]designMirrorTransition, 0, len(ids))
	for _, id := range ids {
		target := cleanDocRef(held[id].designDoc)
		out = append(out, designMirrorTransition{
			id: id, toState: "resolved-elsewhere",
			receipt: MoveReceipt{ResolvesVia: "doc:" + target, By: "tillr-item/sync", Reason: "canonical bug record no longer linked by the roadmap or was retired"},
		})
	}
	return out
}
