// Architecture and invariants: docs/reference/tillr-per-step-question-holds.md Section 1.1,
// docs/design/tillr-queue-mirrors-designs.md Section 7
package item

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/vantage"
)

// A companion plan `<dir>/<stem>-plan.md` carries the buildable tasks of the design
// `<dir>/<stem>.md` under `## Tasks`. This file reads and validates that section; sync_design.go
// decides which plans are read and writes what they declare.

var (
	taskHeadingStart = regexp.MustCompile(`^###\s+Task\b`)
	taskHeading      = regexp.MustCompile(`^###\s+Task\s+([^:\s]*)\s*:\s*(.*?)\s*$`)
	localTaskID      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	metaBullet       = regexp.MustCompile(`^[-*+]\s+\*\*(.+?):\*\*[ \t]*(.*)$`)
	questionDirOpen  = regexp.MustCompile(`^\s*<!--\s*vantage:\s*(question|oq)\b`)
	waitRefToken     = regexp.MustCompile("`([^`\\s#]+#[^`\\s]+)`")
	waitQuoted       = regexp.MustCompile(`\(\s*"([^"]*)"\s*\)`)
	waitSectionHash  = regexp.MustCompile(`\[section-sha256:\s*([0-9a-fA-F]*)\s*\]`)
)

const (
	ruleHasQuestion = "plan-has-question"
	ruleTaskInvalid = "plan-task-invalid"
)

// CheckPlanOptions configures CheckCompanionPlanWithOptions.
type CheckPlanOptions struct {
	// TrunkRef is a deprecated no-op retained for caller compatibility.
	TrunkRef string
	// AddedPaths is a deprecated no-op retained for caller compatibility.
	AddedPaths []string
	// FinishedIDs is a deprecated no-op retained for caller compatibility.
	FinishedIDs map[string]bool
	// Index supplies a pre-read VantageIndex for validating question IDs of any prefix.
	Index *vantage.VantageIndex
	// LoadDocument, when set, supplies every document the check resolves by path (the parent
	// design and each prose-wait target) in place of the working tree. ok is false when the
	// document does not exist at relPath.
	LoadDocument func(relPath string) (content string, ok bool, err error)
}

// companionTask is one valid task of a companion plan: the item it declares and the
// question waits it records.
type companionTask struct {
	payload itemPayload
	heading string
	line    int
	local   string
	waits   []QuestionRef
	// conditions are the outside conditions the task declares with `Conditions:`.
	conditions []ConditionRef
}

// cancelledTask is a task the owner's ruling cancels: its plan entry carries a
// `- **Cancelled by ruling:** <doc>#<id> — <reason>` line. Sync closes the item it names
// when the store holds one that has not finished, and never creates one.
type cancelledTask struct {
	itemID  string
	heading string
	line    int
	ref     string
	reason  string
}

// companionPlan is one companion plan read once: the tasks it declares and what is wrong
// with it. A plan with a finding declares no tasks.
type companionPlan struct {
	path      string
	parent    string
	tasks     []companionTask
	cancelled []cancelledTask
	findings  []SyncNote
}

// companionPlanPath is the plan a design pairs with by filename.
func companionPlanPath(parent string) string {
	return strings.TrimSuffix(parent, ".md") + "-plan.md"
}

// CompanionParentPath is the design a plan pairs with by filename, or "".
func CompanionParentPath(plan string) string {
	return companionParentPath(plan)
}

// companionParentPath is the design a plan pairs with by filename, or "".
func companionParentPath(plan string) string {
	if !strings.HasSuffix(plan, "-plan.md") {
		return ""
	}
	return strings.TrimSuffix(plan, "-plan.md") + ".md"
}

// companionPlanHasTask reports whether a companion plan (`*-plan.md`) declares a task
// block under `## Tasks` whose derived or explicit `ID` matches itemID.
func companionPlanHasTask(file, itemID string, raw []byte) bool {
	parent := companionParentPath(file)
	if parent == "" || itemID == "" {
		return false
	}
	lines := splitLines(raw)
	fenced := make([]bool, len(lines))
	fence := fenceState{}
	for i, line := range lines {
		fenced[i] = fence.step(line)
	}
	heading := func(i int) (int, string, bool) {
		if fenced[i] {
			return 0, "", false
		}
		m := headingLine.FindStringSubmatch(lines[i])
		if m == nil {
			return 0, "", false
		}
		return len(m[1]), strings.TrimSpace(strings.TrimRight(m[2], "#")), true
	}
	start, end := -1, len(lines)
	for i := range lines {
		level, title, ok := heading(i)
		switch {
		case !ok:
		case start < 0 && level == 2 && title == "Tasks":
			start = i + 1
		case start >= 0 && level <= 2:
			end = i
		}
		if end != len(lines) {
			break
		}
	}
	if start < 0 {
		return false
	}
	slug := companionSlug(parent)
	for i := start; i < end; i++ {
		level, _, ok := heading(i)
		if !ok || level != 3 || !taskHeadingStart.MatchString(lines[i]) {
			continue
		}
		bodyEnd := end
		for j := i + 1; j < end; j++ {
			if l, _, ok := heading(j); ok && l <= 3 {
				bodyEnd = j
				break
			}
		}
		m := taskHeading.FindStringSubmatch(strings.TrimSpace(lines[i]))
		if m != nil && localTaskID.MatchString(m[1]) && strings.TrimSpace(m[2]) != "" {
			taskItemID := "item-" + slug + "-" + m[1]
			for j := i + 1; j < bodyEnd; j++ {
				if fenced[j] {
					continue
				}
				if mm := metaBullet.FindStringSubmatch(lines[j]); mm != nil && strings.TrimSpace(mm[1]) == "ID" {
					explicit := strings.Trim(strings.TrimSpace(mm[2]), "`")
					if itemIDShape.MatchString(explicit) {
						taskItemID = explicit
					}
				}
			}
			if taskItemID == itemID {
				return true
			}
		}
		i = bodyEnd - 1
	}
	return false
}

// companionSlug is the plan's id stem: its design's path without docs/, design/ or .md.
func companionSlug(parent string) string {
	slug := strings.TrimPrefix(path.Clean(parent), "docs/")
	slug = strings.TrimPrefix(slug, "design/")
	slug = strings.TrimSuffix(slug, ".md")
	return strings.Trim(reconcileSlugRun.ReplaceAllString(strings.ToLower(slug), "-"), "-")
}

// frontmatterValues answers a top-level frontmatter key's scalar or list values.
func frontmatterValues(content []byte, key string) (values []string, present bool) {
	lines := splitLines(content)
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return nil, false
	}
	unquote := func(s string) string {
		s = strings.TrimSpace(s)
		if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
			s = s[1 : len(s)-1]
		}
		return s
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			return nil, false
		}
		if !strings.HasPrefix(lines[i], key+":") {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(lines[i], key+":"))
		if rest != "" {
			rest = strings.TrimSuffix(strings.TrimPrefix(rest, "["), "]")
			for _, v := range strings.Split(rest, ",") {
				if v = unquote(v); v != "" {
					values = append(values, v)
				}
			}
			return values, true
		}
		for j := i + 1; j < len(lines); j++ {
			t := strings.TrimSpace(lines[j])
			if strings.HasPrefix(t, "- ") {
				values = append(values, unquote(strings.TrimPrefix(t, "- ")))
				continue
			}
			if t == "" || t == "---" || !strings.HasPrefix(lines[j], " ") {
				break
			}
		}
		return values, true
	}
	return nil, false
}

// parseCompanionPlan reads one plan's tasks. byPath resolves a prose wait's document,
// and index (when non-nil) resolves indexed question IDs of any prefix.
func parseCompanionPlan(plan SyncDocument, parent string, byPath map[string]SyncDocument, index *vantage.VantageIndex) companionPlan {
	out := companionPlan{path: plan.Path, parent: parent}
	lines := splitLines(plan.Content)
	fenced := make([]bool, len(lines))
	fence := fenceState{}
	for i, line := range lines {
		fenced[i] = fence.step(line)
	}
	bad := func(line int, heading, id, format string, args ...any) {
		out.findings = append(out.findings, SyncNote{File: plan.Path, Heading: heading, Line: line, ItemID: id, Rule: ruleTaskInvalid, Message: fmt.Sprintf(format, args...)})
	}
	if actions, ok := frontmatterValues(plan.Content, "planning-actions"); !ok || len(actions) != 1 || actions[0] != "none" {
		bad(1, "", "", "a companion plan carries `planning-actions: none` in its frontmatter")
	}
	named := false
	deps, _ := frontmatterValues(plan.Content, "depends-on")
	for _, dep := range deps {
		dep, _, _ = strings.Cut(dep, "#")
		if path.Base(dep) == path.Base(parent) {
			named = true
		}
	}
	if _, parentExists := byPath[parent]; !named && !parentExists {
		// The mechanical strip names no document on disk: the plan pairs with the existing design
		// its depends-on or Implementation hand-off declares, not with the missing sibling.
		for _, owner := range companionOwnerDocs(plan.Path, plan.Content) {
			if _, ok := byPath[owner]; ok {
				named = true
				break
			}
		}
	}
	if !named {
		bad(1, "", "", "a companion plan lists %s under `depends-on` in its frontmatter", path.Base(parent))
	}

	heading := func(i int) (int, string, bool) {
		if fenced[i] {
			return 0, "", false
		}
		m := headingLine.FindStringSubmatch(lines[i])
		if m == nil {
			return 0, "", false
		}
		return len(m[1]), strings.TrimSpace(strings.TrimRight(m[2], "#")), true
	}
	start, end := -1, len(lines)
	for i := range lines {
		level, title, ok := heading(i)
		switch {
		case !ok:
		case start < 0 && level == 2 && title == "Tasks":
			start = i + 1
		case start >= 0 && level <= 2:
			end = i
		}
		if end != len(lines) {
			break
		}
	}
	if start < 0 {
		if len(out.findings) == 0 {
			bad(1, "", "", "a DECIDED companion plan has no `## Tasks` section")
		}
		return out
	}

	slug := companionSlug(parent)
	seen := map[string]bool{}
	local := map[string]string{} // local id -> item id
	cancelledLocal := map[string]bool{}
	type pending struct {
		task  companionTask
		after []string
	}
	var tasks []pending
	for i := start; i < end; i++ {
		level, title, ok := heading(i)
		if !ok || level != 3 || !taskHeadingStart.MatchString(lines[i]) {
			continue
		}
		bodyEnd := end
		for j := i + 1; j < end; j++ {
			if l, _, ok := heading(j); ok && l <= 3 {
				bodyEnd = j
				break
			}
		}
		m := taskHeading.FindStringSubmatch(strings.TrimSpace(lines[i]))
		if m == nil {
			bad(i+1, title, "", "a task heading reads `### Task <local_id>: <Title>`")
			i = bodyEnd - 1
			continue
		}
		id, taskTitle := m[1], strings.TrimSpace(m[2])
		fail := func(format string, args ...any) { bad(i+1, title, "", format, args...) }
		if !localTaskID.MatchString(id) {
			fail("task id %q must match ^[a-z0-9][a-z0-9-]*$", id)
		} else if seen[id] {
			fail("task id %q appears twice in this plan", id)
		}
		seen[id] = true
		if taskTitle == "" {
			fail("task %q has an empty title", id)
		}

		// Metadata bullets sit at the left margin; their nested lines belong to them.
		type meta struct {
			inline string
			nested []string
			line   int
		}
		metas := map[string]meta{}
		key := ""
		for j := i + 1; j < bodyEnd; j++ {
			line := lines[j]
			if fenced[j] {
				key = ""
				continue
			}
			if mm := metaBullet.FindStringSubmatch(line); mm != nil {
				key = strings.TrimSpace(mm[1])
				cur := metas[key]
				cur.inline, cur.line = strings.TrimSpace(mm[2]), j+1
				metas[key] = cur
				continue
			}
			if key == "" {
				continue
			}
			if strings.TrimSpace(line) == "" {
				continue
			}
			if line[0] == ' ' || line[0] == '\t' {
				cur := metas[key]
				cur.nested = append(cur.nested, line)
				metas[key] = cur
				continue
			}
			key = ""
		}

		itemID := "item-" + slug + "-" + id
		if v, ok := metas["ID"]; ok {
			explicit := strings.Trim(strings.TrimSpace(v.inline), "`")
			if !itemIDShape.MatchString(explicit) {
				fail("ID %q does not match ^item-[a-z0-9-]+$", explicit)
			} else {
				itemID = explicit
			}
		}
		local[id] = itemID
		payload := itemPayload{ItemID: itemID, Title: taskTitle, DesignDoc: parent, BodyRef: plan.Path + "#" + headingSlug(title), Seat: SeatBuild, JudgeMode: ""}
		docTopics, topicErr := documentTopics(plan.Content)
		if topicErr != nil {
			fail("topics %s", topicErr)
		} else {
			payload.Topics = docTopics
		}
		if v, ok := metas["Seat"]; ok {
			seat := strings.Trim(strings.TrimSpace(v.inline), "`")
			if !ValidSeatName(seat) {
				fail(invalidSeatName, seat)
			}
			payload.Seat = seat
		}
		if v, ok := metas["Workflow"]; ok {
			ref := strings.Trim(strings.TrimSpace(v.inline), "`")
			if !WorkflowRefValid(ref) {
				fail("workflow %q must have the form <name>@v<N>", ref)
			}
			payload.Workflow = ref
		}
		if v, ok := metas["Express"]; ok {
			switch strings.TrimSpace(v.inline) {
			case "true":
				payload.Express = true
			case "false":
			default:
				fail("Express must be true or false")
			}
		}
		if v, ok := metas["Exclusive"]; ok {
			switch strings.TrimSpace(v.inline) {
			case "true":
				payload.Exclusive = true
			case "false":
			default:
				fail("Exclusive must be true or false")
			}
		}
		if v, ok := metas["TrunkRepair"]; ok {
			switch strings.TrimSpace(v.inline) {
			case "true":
				payload.TrunkRepair = true
			case "false":
			default:
				fail("TrunkRepair must be true or false")
			}
		}
		if v, ok := metas["Judge"]; ok {
			switch strings.TrimSpace(v.inline) {
			case "agent":
				payload.JudgeMode = "agent"
			case "mechanical":
			default:
				fail("Judge must be agent or mechanical")
			}
		}
		var after []string
		if v, ok := metas["After"]; ok && strings.TrimSpace(v.inline) != "none" {
			for _, ref := range splitList(strings.ReplaceAll(v.inline, "`", "")) {
				after = append(after, ref)
			}
		}

		// A task the ruling cancels carries a reference and needs no criteria.
		if v, ok := metas["Cancelled by ruling"]; ok {
			text := strings.TrimSpace(v.inline)
			for _, n := range v.nested {
				text += " " + strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(n), "- "))
			}
			loc := waitRefToken.FindStringSubmatchIndex(text)
			if loc == nil {
				fail("Cancelled by ruling %q names no `<doc>#<id>` reference", strings.TrimSpace(text))
			} else {
				reason := strings.Trim(strings.TrimSpace(text[loc[1]:]), " ,;—–-:")
				cancelledLocal[id] = true
				out.cancelled = append(out.cancelled, cancelledTask{itemID: itemID, heading: title, line: i + 1, ref: text[loc[2]:loc[3]], reason: reason})
			}
			i = bodyEnd - 1
			continue
		}

		// Criteria: nested `- **c<N>:**` lines, continued by following plain lines.
		var criteria []criterion
		if v, ok := metas["Criteria"]; ok {
			current := -1
			ids := map[string]bool{}
			for _, raw := range v.nested {
				t := strings.TrimSpace(raw)
				if cm := criterionLine.FindStringSubmatch(t); cm != nil {
					if ids[cm[1]] {
						fail("criterion %q appears twice", cm[1])
						current = -1
						continue
					}
					ids[cm[1]] = true
					criteria = append(criteria, criterion{CriterionID: cm[1], Text: strings.TrimSpace(cm[2])})
					current = len(criteria) - 1
					continue
				}
				if listMarker.MatchString(t) {
					current = -1
					continue
				}
				if current >= 0 {
					criteria[current].Text = strings.TrimSpace(criteria[current].Text + " " + t)
				}
			}
		}
		switch {
		case len(criteria) == 0:
			fail("task %q has no `- **c1:**` criterion under `- **Criteria:**`", id)
		case len(criteria) > 8:
			fail("task %q has %d criteria; a task carries 1 to 8", id, len(criteria))
		}
		for _, c := range criteria {
			if c.Text == "" {
				fail("criterion %q of task %q has no text", c.CriterionID, id)
			}
		}
		if v, ok := metas["Claims"]; ok {
			for _, entry := range splitList(strings.ReplaceAll(v.inline, "`", "")) {
				cid, class, found := strings.Cut(entry, "=")
				if !found {
					cid, class, found = strings.Cut(entry, ":")
				}
				cid, class = strings.TrimSpace(cid), strings.TrimSpace(class)
				if !found || !claimClasses[class] {
					fail("Claims carries %q: name a criterion and a known claim class", entry)
					continue
				}
				hit := false
				for k := range criteria {
					if criteria[k].CriterionID == cid {
						criteria[k].ClaimClass, hit = class, true
					}
				}
				if !hit {
					fail("Claims names criterion %q, which the task does not carry", cid)
				}
			}
		}
		if err := checkCriteria(itemID, criteria); err != nil {
			fail("%s", err)
		}
		sort.Slice(criteria, func(x, y int) bool { return criteria[x].CriterionID < criteria[y].CriterionID })
		payload.Criteria = criteria

		// Waits on questions.
		var waits []QuestionRef
		if v, ok := metas["Waits on questions"]; ok {
			refs, err := parseWaits(v.inline, v.nested, byPath, index)
			if err != "" {
				fail("%s", err)
			}
			waits = refs
		}
		var conditions []ConditionRef
		if v, ok := metas["Conditions"]; ok {
			refs, err := parseConditions(v.inline, v.nested)
			if err != "" {
				fail("%s", err)
			}
			conditions = refs
		}
		tasks = append(tasks, pending{
			task:  companionTask{payload: payload, heading: title, line: i + 1, local: id, waits: waits, conditions: conditions},
			after: after,
		})
		i = bodyEnd - 1
	}

	// Resolve After: against siblings, then check for a cycle among them.
	edges := map[string][]string{}
	for k := range tasks {
		t := &tasks[k]
		for _, ref := range t.after {
			if cancelledLocal[ref] {
				continue // cancelled work blocks nothing
			}
			if full, ok := local[ref]; ok {
				t.task.payload.BlockedBy = append(t.task.payload.BlockedBy, full)
				edges[t.task.local] = append(edges[t.task.local], ref)
				continue
			}
			if itemIDShape.MatchString(ref) {
				t.task.payload.BlockedBy = append(t.task.payload.BlockedBy, ref)
				continue
			}
			bad(t.task.line, t.task.heading, "", "After names %q, which is neither a task of this plan nor an item id", ref)
		}
		sort.Strings(t.task.payload.BlockedBy)
	}
	state := map[string]int{}
	var visit func(string) bool
	visit = func(id string) bool {
		switch state[id] {
		case 1:
			return true
		case 2:
			return false
		}
		state[id] = 1
		for _, next := range edges[id] {
			if visit(next) {
				return true
			}
		}
		state[id] = 2
		return false
	}
	for k := range tasks {
		if visit(tasks[k].task.local) {
			bad(tasks[k].task.line, tasks[k].task.heading, "", "the `After:` references of this plan form a cycle")
			break
		}
	}
	if len(tasks) == 0 && len(out.cancelled) == 0 && len(out.findings) == 0 {
		bad(start, "Tasks", "", "the `## Tasks` section holds no `### Task <local_id>: <Title>` entry")
	}
	for _, t := range tasks {
		out.tasks = append(out.tasks, t.task)
	}
	if len(out.findings) > 0 {
		out.tasks, out.cancelled = nil, nil
	}
	return out
}

// isIndexedQuestionID reports whether id matches a question in doc's Vantage questions[] list.
func isIndexedQuestionID(index *vantage.VantageIndex, doc, id string) (string, bool) {
	if index == nil || doc == "" || id == "" {
		return "", false
	}
	qs, err := index.Questions(doc)
	if err != nil {
		return "", false
	}
	for _, q := range qs {
		if strings.EqualFold(q.ID, id) {
			return q.ID, true
		}
	}
	return "", false
}

// parseWaits reads one `- **Waits on questions:**` bullet. A marked wait names an `OQ-*`
// id or any question ID present in the target document's Vantage `questions[]` list; an
// unmarked prose wait names a heading anchor with its quoted question, and records
// the hash of that section as the document now stands (OQ-PSH1).
func parseWaits(inline string, nested []string, byPath map[string]SyncDocument, index *vantage.VantageIndex) ([]QuestionRef, string) {
	text := strings.TrimSpace(inline)
	if text == "none" && len(nested) == 0 {
		return nil, ""
	}
	for _, n := range nested {
		text += " " + strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(n), "- "))
	}
	text = strings.TrimSpace(text)
	if text == "" || text == "none" {
		return nil, ""
	}
	locs := waitRefToken.FindAllStringSubmatchIndex(text, -1)
	if len(locs) == 0 {
		return nil, fmt.Sprintf("Waits on questions %q names no `<doc>#<id>` reference", text)
	}
	var refs []QuestionRef
	seen := map[string]bool{}
	for k, loc := range locs {
		ref := text[loc[2]:loc[3]]
		endAt := len(text)
		if k+1 < len(locs) {
			endAt = locs[k+1][0]
		}
		rest := text[loc[1]:endAt]
		doc, id, _ := strings.Cut(ref, "#")
		doc = path.Clean(doc)
		q := QuestionRef{Key: doc + "#" + id, DocPath: doc}
		quoted := ""
		if qm := waitQuoted.FindStringSubmatch(rest); qm != nil {
			quoted = qm[1]
		}
		rest = waitQuoted.ReplaceAllString(rest, "")
		rest = waitSectionHash.ReplaceAllString(rest, "")
		q.Reason = strings.Trim(strings.TrimSpace(rest), " ,;—–-:")
		indexedID, isIndexed := isIndexedQuestionID(index, doc, id)
		switch {
		case oqShaped.MatchString(id) && quoted == "":
			q.QuestionID = id
		case isIndexed && quoted == "":
			q.QuestionID = indexedID
		default:
			src, ok := byPath[doc]
			if !ok {
				return nil, fmt.Sprintf("Waits on questions names %q, which is not a tracked document", doc)
			}
			hash, found := SectionSHA256(string(src.Content), id)
			if !found {
				return nil, fmt.Sprintf("%s has no heading with the anchor %q", doc, id)
			}
			if quoted == "" {
				return nil, fmt.Sprintf("the prose wait %q needs the quoted question in parentheses", ref)
			}
			q.HeadingSlug, q.QuotedQuestion, q.SectionSHA256 = id, quoted, hash
		}
		if seen[q.Key] {
			continue
		}
		seen[q.Key] = true
		refs = append(refs, q)
	}
	return refs, ""
}

// parseConditions reads one `- **Conditions:**` bullet: outside condition names separated
// by commas or semicolons, each optionally followed by ` — <reason>`. `none` declares none.
func parseConditions(inline string, nested []string) ([]ConditionRef, string) {
	text := strings.TrimSpace(strings.ReplaceAll(inline, "`", ""))
	for _, n := range nested {
		text += "; " + strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.ReplaceAll(n, "`", "")), "- "))
	}
	text = strings.Trim(strings.TrimSpace(text), ";")
	if text == "" || strings.TrimSpace(text) == "none" {
		return nil, ""
	}
	var refs []ConditionRef
	seen := map[string]bool{}
	for _, entry := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ';' }) {
		name, reason := entry, ""
		for _, sep := range []string{" — ", " – ", " -- "} {
			if n, r, ok := strings.Cut(entry, sep); ok {
				name, reason = n, strings.TrimSpace(r)
				break
			}
		}
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		key, label, err := NormalizeConditionKey(name)
		if err != nil {
			return nil, fmt.Sprintf("Conditions %q: %v", name, err)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		refs = append(refs, ConditionRef{Key: key, Label: label, Reason: reason})
	}
	return refs, ""
}

// planHasQuestionDirective answers the line of the first unfenced `question` or `oq`
// directive in content, or 0.
func planHasQuestionDirective(content []byte) int {
	fence := fenceState{}
	for i, line := range splitLines(content) {
		if fence.step(line) {
			continue
		}
		if questionDirOpen.MatchString(line) {
			return i + 1
		}
	}
	return 0
}

// CheckCompanionPlan validates one companion plan `<plan.md>` against the working tree
// under root and its parent design without opening `.tillr/state.db`.
func CheckCompanionPlan(root, planPath string) (SyncReport, error) {
	return CheckCompanionPlanWithOptions(root, planPath, CheckPlanOptions{})
}

// CheckCompanionPlanWithOptions validates one companion plan `<plan.md>` against the
// working tree under root and its parent design without opening `.tillr/state.db`.
func CheckCompanionPlanWithOptions(root, planPath string, opts CheckPlanOptions) (SyncReport, error) {
	if strings.TrimSpace(planPath) == "" {
		return SyncReport{}, Usagef("--check-plan needs <plan.md>")
	}
	if root == "" {
		root = "."
	}
	relPlan := filepath.ToSlash(filepath.Clean(planPath))
	if filepath.IsAbs(planPath) {
		rootAbs, err := filepath.Abs(root)
		if err != nil {
			return SyncReport{}, Internalf("resolving root %q: %v", root, err)
		}
		planAbs, err := filepath.Abs(planPath)
		if err != nil {
			return SyncReport{}, Internalf("resolving plan path %q: %v", planPath, err)
		}
		if rel, err := filepath.Rel(rootAbs, planAbs); err == nil && !strings.HasPrefix(rel, "..") {
			relPlan = filepath.ToSlash(rel)
		}
	}
	diskPath := planPath
	if !filepath.IsAbs(planPath) {
		diskPath = filepath.Join(root, filepath.FromSlash(relPlan))
	}
	planBytes, err := os.ReadFile(diskPath)
	if err != nil {
		return SyncReport{}, Usagef("reading companion plan %q: %v", planPath, err)
	}
	return checkCompanionPlanBytes(root, relPlan, planBytes, opts)
}

// CheckCompanionPlanContent validates one companion plan whose bytes are supplied by the caller,
// such as a candidate's head commit. Its parent design and prose-wait targets resolve through
// opts.LoadDocument when set, and against the working tree under root when it is nil.
func CheckCompanionPlanContent(root, planPath string, planBytes []byte, opts CheckPlanOptions) (SyncReport, error) {
	return checkCompanionPlanBytes(root, filepath.ToSlash(filepath.Clean(planPath)), planBytes, opts)
}

// checkCompanionPlanBytes validates a companion plan's bytes against its parent design and the
// documents its check resolves by path.
func checkCompanionPlanBytes(root, relPlan string, planBytes []byte, opts CheckPlanOptions) (SyncReport, error) {
	report := SyncReport{
		DryRun:    true,
		Partial:   true,
		Documents: 1,
	}
	parent := companionParentPath(relPlan)
	if parent == "" {
		report.Findings = append(report.Findings, SyncNote{
			File:    relPlan,
			Line:    1,
			Rule:    ruleTaskInvalid,
			Message: "a companion plan path must end in `-plan.md`",
		})
		return finishReport(report), nil
	}

	byPath, err := companionCheckDocuments(root, parent, relPlan, planBytes, opts.LoadDocument)
	if err != nil {
		return SyncReport{}, err
	}
	planDoc := SyncDocument{Path: relPlan, Content: planBytes}
	byPath[relPlan] = planDoc

	if line := planHasQuestionDirective(planBytes); line > 0 {
		report.Findings = append(report.Findings, SyncNote{
			File:    relPlan,
			Line:    line,
			Rule:    ruleHasQuestion,
			Message: "a companion plan carries no `question` or `oq` directive: owner questions live in " + parent,
		})
		return finishReport(report), nil
	}

	stage := ""
	if stages, ok := frontmatterValues(planBytes, "stage"); ok && len(stages) > 0 {
		stage = strings.ToUpper(strings.TrimSpace(stages[0]))
		switch stage {
		case "SKETCH", "DESIGN", "BUILT", "GRADUATED", "SUPERSEDED":
			return finishReport(report), nil
		}
	}

	plan := parseCompanionPlan(planDoc, parent, byPath, opts.Index)
	if len(plan.findings) > 0 {
		report.Findings = append(report.Findings, plan.findings...)
	}
	return finishReport(report), nil
}

// companionHandoffRef matches a Markdown document path named on an `Implementation hand-off:` line.
var companionHandoffRef = regexp.MustCompile(`[A-Za-z0-9_./-]+\.md\b`)

// companionOwnerDocs lists the repo-relative paths a `*-delivery-plan.md` may pair with as its
// owning design when its mechanical strip names no document: the `<stem>.md` sibling named by
// the plan's `depends-on`, and every Markdown path on an `Implementation hand-off:` line. Each
// candidate resolves beside the plan and as written from the repository root. Other
// `depends-on` entries never qualify, so an unrelated dependency cannot stand in for the design.
func companionOwnerDocs(planPath string, planBytes []byte) []string {
	dir := path.Dir(planPath)
	var out []string
	add := func(ref string) {
		if ref == "" || !strings.HasSuffix(ref, ".md") || strings.HasSuffix(ref, "-plan.md") {
			return
		}
		out = append(out, path.Clean(path.Join(dir, ref)), path.Clean(ref))
	}
	if stem, ok := strings.CutSuffix(path.Base(planPath), "-delivery-plan.md"); ok {
		sibling := stem + ".md"
		deps, _ := frontmatterValues(planBytes, "depends-on")
		for _, dep := range deps {
			dep, _, _ = strings.Cut(dep, "#")
			if path.Base(strings.TrimSpace(dep)) == sibling {
				add(strings.TrimSpace(dep))
			}
		}
	}
	for _, line := range splitLines(planBytes) {
		if _, hand, ok := strings.Cut(line, "Implementation hand-off:"); ok {
			for _, ref := range companionHandoffRef.FindAllString(hand, -1) {
				add(ref)
			}
		}
	}
	return out
}

// companionCheckDocuments gathers the documents a companion-plan check resolves by path. With load
// nil, it reads the working tree under root. With load set, it asks load only for the parent design,
// each owning-design candidate of a delivery plan, and each `<doc>#<anchor>` a wait in the plan
// names, so a document load does not return is absent, never read from the working tree.
func companionCheckDocuments(root, parent, planPath string, planBytes []byte, load func(relPath string) (string, bool, error)) (map[string]SyncDocument, error) {
	byPath := map[string]SyncDocument{}
	owners := companionOwnerDocs(planPath, planBytes)
	if load == nil {
		if docs, err := ReadSyncDocuments(root); err == nil {
			for _, doc := range docs {
				byPath[doc.Path] = doc
			}
		}
		for _, p := range append([]string{parent}, owners...) {
			if _, loaded := byPath[p]; loaded {
				continue
			}
			if b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p))); err == nil {
				byPath[p] = SyncDocument{Path: p, Content: b}
			}
		}
		return byPath, nil
	}
	paths := append([]string{parent}, owners...)
	for _, match := range waitRefToken.FindAllStringSubmatch(string(planBytes), -1) {
		doc, _, _ := strings.Cut(match[1], "#")
		paths = append(paths, doc)
	}
	for _, p := range paths {
		p = filepath.ToSlash(filepath.Clean(p))
		content, ok, err := load(p)
		if err != nil {
			return nil, err
		}
		if ok {
			byPath[p] = SyncDocument{Path: p, Content: []byte(content)}
		}
	}
	return byPath, nil
}
