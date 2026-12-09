// Architecture and invariants: docs/reference/tillr-per-step-question-holds.md Section 1.1,
// docs/design/tillr-queue-mirrors-designs.md Section 7
package item

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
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
	ruleHasQuestion     = "plan-has-question"
	ruleTaskInvalid     = "plan-task-invalid"
	ruleTaskMissingPath = "plan-task-missing-path"
)

// CheckPlanOptions configures CheckCompanionPlanWithOptions.
type CheckPlanOptions struct {
	// TrunkRef is an optional git tree/commit ref whose tree is used as the
	// baseline instead of HEAD or the working directory.
	TrunkRef string
	// AddedPaths overlays paths added by a candidate (e.g. base_sha..head_sha)
	// onto the trunk tree.
	AddedPaths []string
	// FinishedIDs skips plan-task-missing-path checks for tasks whose item ID
	// is already in a finished state.
	FinishedIDs map[string]bool
	// Index supplies a pre-read VantageIndex for validating question IDs of any prefix.
	Index *vantage.VantageIndex
}

// companionTask is one valid task of a companion plan: the item it declares and the
// question waits it records.
type companionTask struct {
	payload  itemPayload
	heading  string
	line     int
	startIdx int
	endIdx   int
	local    string
	waits    []QuestionRef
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
			task:  companionTask{payload: payload, heading: title, line: i + 1, startIdx: i, endIdx: bodyEnd, local: id, waits: waits, conditions: conditions},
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

// CheckCompanionPlanWithOptions validates one companion plan `<plan.md>` with optional
// trunk tree ref, candidate-added path overlays, and finished-task exclusions.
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

	byPath := map[string]SyncDocument{}
	if docs, err := ReadSyncDocuments(root); err == nil {
		for _, doc := range docs {
			byPath[doc.Path] = doc
		}
	}
	if parentBytes, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(parent))); err == nil {
		byPath[parent] = SyncDocument{Path: parent, Content: parentBytes}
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
		return finishReport(report), nil
	}
	if stage == "DECIDED" && len(plan.tasks) > 0 {
		tree, err := loadTrunkTree(root, opts.TrunkRef, opts.AddedPaths)
		if err != nil {
			return SyncReport{}, err
		}
		report.Findings = append(report.Findings, checkCompanionPlanPaths(planDoc, plan, tree, opts)...)
	}
	return finishReport(report), nil
}

type trunkTree struct {
	files    map[string]bool
	dirs     map[string]bool
	topDirs  map[string]bool
	allPaths []string
}

func newTrunkTree() *trunkTree {
	return &trunkTree{
		files:   map[string]bool{},
		dirs:    map[string]bool{},
		topDirs: map[string]bool{},
	}
}

func (t *trunkTree) addFile(p string) {
	p = path.Clean(filepath.ToSlash(p))
	if p == "" || p == "." || p == ".." || strings.HasPrefix(p, "../") {
		return
	}
	if !t.files[p] {
		t.files[p] = true
		t.allPaths = append(t.allPaths, p)
	}
	t.addParents(p)
}

func (t *trunkTree) addDir(p string) {
	p = strings.TrimSuffix(path.Clean(filepath.ToSlash(p)), "/")
	if p == "" || p == "." || p == ".." || strings.HasPrefix(p, "../") {
		return
	}
	if !t.dirs[p] {
		t.dirs[p] = true
		t.allPaths = append(t.allPaths, p)
	}
	if first, _, _ := strings.Cut(p, "/"); first != "" {
		t.topDirs[first] = true
	}
	t.addParents(p)
}

func (t *trunkTree) addParents(p string) {
	dir := path.Dir(p)
	for dir != "." && dir != "" && dir != "/" {
		if !t.dirs[dir] {
			t.dirs[dir] = true
			t.allPaths = append(t.allPaths, dir)
		}
		if first, _, _ := strings.Cut(dir, "/"); first != "" {
			t.topDirs[first] = true
		}
		dir = path.Dir(dir)
	}
}

func loadTrunkTree(root, trunkRef string, addedPaths []string) (*trunkTree, error) {
	t := newTrunkTree()
	if trunkRef != "" {
		cmd := exec.Command("git", "-C", root, "ls-tree", "-r", "-z", "--name-only", trunkRef)
		out, err := cmd.Output()
		if err != nil {
			return nil, Usagef("reading git tree %q in %q: %v", trunkRef, root, err)
		}
		for _, raw := range strings.Split(string(out), "\x00") {
			if raw != "" {
				t.addFile(raw)
			}
		}
	} else if err := exec.Command("git", "-C", root, "rev-parse", "--verify", "-q", "HEAD").Run(); err == nil {
		out, err := exec.Command("git", "-C", root, "ls-tree", "-r", "-z", "--name-only", "HEAD").Output()
		if err != nil {
			return nil, Externalf("reading git tree HEAD in %q: %v", root, err)
		}
		for _, raw := range strings.Split(string(out), "\x00") {
			if raw != "" {
				t.addFile(raw)
			}
		}
	} else {
		if err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			name := d.Name()
			if d.IsDir() && (name == ".git" || name == ".tillr") {
				return filepath.SkipDir
			}
			rel, err := filepath.Rel(root, p)
			if err != nil || rel == "." {
				return nil
			}
			slash := filepath.ToSlash(rel)
			if d.IsDir() {
				t.addDir(slash)
			} else {
				t.addFile(slash)
			}
			return nil
		}); err != nil {
			return nil, Externalf("walking %q: %v", root, err)
		}
	}
	for _, p := range addedPaths {
		if strings.HasSuffix(filepath.ToSlash(p), "/") {
			t.addDir(p)
		} else {
			t.addFile(p)
		}
	}
	return t, nil
}

type taskPathMention struct {
	path       string
	line       int
	isDir      bool
	created    bool
	fromBullet bool
}

var (
	inlineCodeSpan  = regexp.MustCompile("`([^`\\s]+)`")
	newAnnotation   = regexp.MustCompile(`(?i)\(\s*(?:new|create|created)\s*\)`)
	creationNoun    = regexp.MustCompile(`(?i)\bnew\s+(?:file|files|package|packages|dir|dirs|directory|directories|helper|helpers|bridge|bridges|rule|rules|check|checks|script|scripts|test|tests|module|modules|command|commands|cmd|tool|tools|type|types|struct|structs|func|funcs|function|functions)\b`)
	creationVerb    = regexp.MustCompile(`(?i)\b(?:create|creates|creating|created|add|adds|adding|added|introduce|introduces|introducing|introduced|ship|ships|shipping|shipped|generate|generates|generating|generated|scaffold|scaffolds|scaffolding)\b`)
	moveVerb        = regexp.MustCompile(`(?i)\b(?:move|moves|moving|extract|extracts|extracting|split|splits|splitting|isolate|isolates|isolating)\b`)
	moveTargetPrep  = regexp.MustCompile(`(?i)\b(?:to|into|in)\b`)
	nonCreationVerb = regexp.MustCompile(`(?i)\b(?:update|updates|updating|modify|modifies|modifying|edit|edits|editing|delete|deletes|deleting|remove|removes|removing|read|reads|reading|check|checks|checking|from)\b`)
	clauseSplit     = regexp.MustCompile(`(?:\.\s+|;\s*|\s+[—–]\s+)`)
)

func checkCompanionPlanPaths(planDoc SyncDocument, plan companionPlan, trunk *trunkTree, opts CheckPlanOptions) []SyncNote {
	lines := splitLines(planDoc.Content)
	fenced := make([]bool, len(lines))
	fence := fenceState{}
	for i, line := range lines {
		fenced[i] = fence.step(line)
	}
	planDir := path.Dir(planDoc.Path)

	type taskCreated struct {
		files      map[string]bool
		dirs       map[string]bool
		parentDirs map[string]bool
	}
	mentionsByTask := make([][]taskPathMention, len(plan.tasks))
	createdByTask := make([]taskCreated, len(plan.tasks))
	taskByItemID := map[string]int{}

	for idx, task := range plan.tasks {
		taskByItemID[task.payload.ItemID] = idx
		mentions := extractTaskPathMentions(lines, fenced, task.startIdx, task.endIdx, planDir, trunk)
		mentionsByTask[idx] = mentions
		cFiles := map[string]bool{}
		cDirs := map[string]bool{}
		cParentDirs := map[string]bool{}
		for _, m := range mentions {
			if !m.created {
				continue
			}
			norm := strings.TrimSuffix(m.path, "/")
			if m.isDir {
				cDirs[norm] = true
			} else {
				cFiles[norm] = true
			}
			// Parent directories of a created path exist as directories themselves,
			// but do not wildcard-match unrelated children beneath them.
			dir := path.Dir(norm)
			for dir != "." && dir != "" && dir != "/" {
				cParentDirs[dir] = true
				dir = path.Dir(dir)
			}
		}
		createdByTask[idx] = taskCreated{files: cFiles, dirs: cDirs, parentDirs: cParentDirs}
	}

	var findings []SyncNote
	for idx, task := range plan.tasks {
		if opts.FinishedIDs[task.payload.ItemID] {
			continue
		}
		effFiles := map[string]bool{}
		effDirs := map[string]bool{}
		effParentDirs := map[string]bool{}
		addCreated := func(tc taskCreated) {
			for k := range tc.files {
				effFiles[k] = true
			}
			for k := range tc.dirs {
				effDirs[k] = true
			}
			for k := range tc.parentDirs {
				effParentDirs[k] = true
			}
		}
		addCreated(createdByTask[idx])

		// BFS over transitive After: predecessors in the same plan.
		visited := map[int]bool{idx: true}
		queue := append([]string(nil), task.payload.BlockedBy...)
		for len(queue) > 0 {
			predID := queue[0]
			queue = queue[1:]
			predIdx, ok := taskByItemID[predID]
			if !ok || visited[predIdx] {
				continue
			}
			visited[predIdx] = true
			addCreated(createdByTask[predIdx])
			queue = append(queue, plan.tasks[predIdx].payload.BlockedBy...)
		}

		seen := map[string]bool{}
		for _, m := range mentionsByTask[idx] {
			norm := strings.TrimSuffix(m.path, "/")
			if seen[norm] {
				continue
			}
			if pathExistsInEffectiveTree(m.path, m.isDir, m.fromBullet, trunk, effFiles, effDirs, effParentDirs) {
				continue
			}
			seen[norm] = true
			findings = append(findings, SyncNote{
				File:    planDoc.Path,
				Heading: task.heading,
				Line:    m.line,
				ItemID:  task.payload.ItemID,
				Path:    m.path,
				Rule:    ruleTaskMissingPath,
				Message: fmt.Sprintf("task %q references %q, which does not exist on the trunk tree (add it to `- **Creates:**` or update the reference)", task.local, m.path),
			})
		}
	}
	return findings
}

func pathExistsInEffectiveTree(raw string, isDir, fromBullet bool, trunk *trunkTree, effFiles, effDirs, effParentDirs map[string]bool) bool {
	norm := strings.TrimSuffix(raw, "/")
	if isDir {
		if trunk.dirs[norm] || effDirs[norm] || effParentDirs[norm] || effFiles[norm] {
			return true
		}
	} else {
		if trunk.files[norm] || trunk.dirs[norm] || effFiles[norm] || effDirs[norm] || effParentDirs[norm] {
			return true
		}
	}
	for d := range effDirs {
		if strings.HasPrefix(norm, d+"/") {
			return true
		}
	}
	if fromBullet {
		return false
	}
	// Suffix-matched shorthand: if first segment is not a top-level trunk directory
	// and `*/<norm>` exists in the effective tree, treat it as resolved.
	firstSeg, _, _ := strings.Cut(norm, "/")
	if firstSeg != "" && !trunk.topDirs[firstSeg] {
		suffix := "/" + norm
		for _, p := range trunk.allPaths {
			if strings.HasSuffix(p, suffix) {
				return true
			}
		}
		for f := range effFiles {
			if strings.HasSuffix(f, suffix) {
				return true
			}
		}
		for d := range effDirs {
			if strings.HasSuffix(d, suffix) {
				return true
			}
		}
		for d := range effParentDirs {
			if strings.HasSuffix(d, suffix) {
				return true
			}
		}
	}
	return false
}

func extractTaskPathMentions(lines []string, fenced []bool, startIdx, endIdx int, planDir string, trunk *trunkTree) []taskPathMention {
	var mentions []taskPathMention
	activeBullet := ""
	for j := startIdx; j < endIdx; j++ {
		if fenced[j] {
			activeBullet = ""
			continue
		}
		line := lines[j]
		lineNum := j + 1

		if j > startIdx {
			if mm := metaBullet.FindStringSubmatch(line); mm != nil {
				activeBullet = strings.TrimSpace(mm[1])
				switch strings.ToLower(activeBullet) {
				case "verify", "waits on questions", "conditions", "cancelled by ruling":
					continue
				case "creates":
					mentions = append(mentions, extractBulletPaths(mm[2], lineNum, true, trunk)...)
					continue
				case "paths", "writes", "scope", "allowed paths":
					mentions = append(mentions, extractBulletPaths(mm[2], lineNum, false, trunk)...)
					continue
				}
			} else if strings.TrimSpace(line) == "" {
				// blank line keeps bullet context only if followed by indented line; handled below
			} else if line[0] == ' ' || line[0] == '\t' {
				switch strings.ToLower(activeBullet) {
				case "verify", "waits on questions", "conditions", "cancelled by ruling":
					continue
				case "creates":
					mentions = append(mentions, extractBulletPaths(line, lineNum, true, trunk)...)
					continue
				case "paths", "writes", "scope", "allowed paths":
					mentions = append(mentions, extractBulletPaths(line, lineNum, false, trunk)...)
					continue
				}
			} else {
				activeBullet = ""
			}
		}

		// Relative Markdown links [label](target)
		for _, loc := range linkTarget.FindAllStringSubmatchIndex(line, -1) {
			rawTarget := line[loc[2]:loc[3]]
			resolved, isDir, ok := normalizeLinkTarget(rawTarget, planDir)
			if !ok {
				continue
			}
			mentions = append(mentions, taskPathMention{
				path:    resolved,
				line:    lineNum,
				isDir:   isDir,
				created: hasCreationWordingNear(line, loc[0], isDir),
			})
		}

		// Whitespace-free inline code spans `...` containing `/` outside parenthetical prose.
		for _, loc := range inlineCodeSpan.FindAllStringSubmatchIndex(line, -1) {
			if insideParens(line, loc[0]) {
				continue
			}
			rawSpan := line[loc[2]:loc[3]]
			cleaned, isDir, ok := normalizeInlineSpan(rawSpan, trunk)
			if !ok {
				continue
			}
			mentions = append(mentions, taskPathMention{
				path:    cleaned,
				line:    lineNum,
				isDir:   isDir,
				created: hasCreationWordingNear(line, loc[0], isDir),
			})
		}
	}
	return mentions
}

func extractBulletPaths(text string, lineNum int, isCreates bool, trunk *trunkTree) []taskPathMention {
	t := strings.TrimSpace(text)
	if t == "" || strings.EqualFold(t, "none") {
		return nil
	}
	// Strip leading nested bullet marker if present.
	t = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(t, "- "), "* "), "+ "))
	var out []taskPathMention
	for _, entry := range splitBulletEntries(t) {
		entry = strings.TrimSpace(entry)
		if entry == "" || strings.EqualFold(entry, "none") {
			continue
		}
		created := isCreates || newAnnotation.MatchString(entry)
		if !created {
			created = hasCreationWordingInClause(entry)
		}
		stripped := strings.TrimSpace(stripParentheticals(entry))
		if stripped == "" {
			continue
		}
		var rawPaths []string
		if matches := inlineCodeSpan.FindAllStringSubmatch(stripped, -1); len(matches) > 0 {
			for _, m := range matches {
				rawPaths = append(rawPaths, m[1])
			}
		} else {
			fields := strings.Fields(stripped)
			if len(fields) > 0 {
				rawPaths = append(rawPaths, strings.Trim(fields[0], "`,;:"))
			}
		}
		for _, rawPath := range rawPaths {
			if rawPath == "" {
				continue
			}
			cleaned, isDir, ok := normalizeExplicitPath(rawPath, trunk)
			if !ok {
				continue
			}
			out = append(out, taskPathMention{
				path:       cleaned,
				line:       lineNum,
				isDir:      isDir,
				created:    created,
				fromBullet: true,
			})
		}
	}
	return out
}

// splitBulletEntries splits a comma-separated bullet value on top-level commas only,
// keeping parenthetical prose annotations such as `(`Foo`, `Bar`)` or `(..., if any)` intact.
func splitBulletEntries(value string) []string {
	var out []string
	depth := 0
	start := 0
	for i := 0; i < len(value); i++ {
		switch value[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				if part := strings.TrimSpace(value[start:i]); part != "" {
					out = append(out, part)
				}
				start = i + 1
			}
		}
	}
	if part := strings.TrimSpace(value[start:]); part != "" {
		out = append(out, part)
	}
	return out
}

func stripParentheticals(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		default:
			if depth == 0 {
				b.WriteByte(s[i])
			}
		}
	}
	return b.String()
}

func insideParens(s string, pos int) bool {
	depth := 0
	for i := 0; i < pos && i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		}
	}
	return depth > 0
}

func normalizeExplicitPath(raw string, _ *trunkTree) (string, bool, bool) {
	s := strings.TrimSpace(raw)
	s, _, _ = strings.Cut(s, "#")
	s = stripLineSuffix(s)
	if s == "" || !strings.Contains(s, "/") || hasDisallowedPathChars(s) {
		return "", false, false
	}
	if strings.HasPrefix(s, "/") || strings.Contains(s, "://") || strings.HasPrefix(s, "mailto:") || strings.HasPrefix(s, "refs/") {
		return "", false, false
	}
	isDir := strings.HasSuffix(s, "/")
	cleaned := path.Clean(s)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false, false
	}
	if isDir {
		return cleaned + "/", true, true
	}
	return cleaned, false, true
}

func normalizeLinkTarget(raw, planDir string) (string, bool, bool) {
	s := strings.TrimSpace(raw)
	s, _, _ = strings.Cut(s, "#")
	if s == "" || hasDisallowedPathChars(s) {
		return "", false, false
	}
	if strings.HasPrefix(s, "/") || strings.Contains(s, "://") || strings.HasPrefix(s, "mailto:") {
		return "", false, false
	}
	isDir := strings.HasSuffix(s, "/")
	resolved := path.Clean(path.Join(planDir, s))
	if resolved == "." || resolved == ".." || strings.HasPrefix(resolved, "../") {
		return "", false, false
	}
	if isDir {
		return resolved + "/", true, true
	}
	return resolved, false, true
}

func normalizeInlineSpan(raw string, trunk *trunkTree) (string, bool, bool) {
	s := strings.TrimSpace(raw)
	if !strings.Contains(s, "/") {
		return "", false, false
	}
	s, _, _ = strings.Cut(s, "#")
	s = stripLineSuffix(s)
	if s == "" || !strings.Contains(s, "/") || hasDisallowedPathChars(s) {
		return "", false, false
	}
	if strings.HasPrefix(s, "/") || strings.Contains(s, "://") || strings.HasPrefix(s, "mailto:") || strings.HasPrefix(s, "refs/") {
		return "", false, false
	}
	hasDotSlash := strings.HasPrefix(s, "./")
	isDir := strings.HasSuffix(s, "/")
	if strings.HasPrefix(s, "../") || strings.Contains(s, "/../") || s == ".." {
		return "", false, false
	}
	cleaned := path.Clean(s)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false, false
	}
	firstSeg, _, _ := strings.Cut(cleaned, "/")
	if strings.Contains(firstSeg, ".") && firstSeg != "." && firstSeg != ".." {
		return "", false, false // domain-prefixed module path e.g. github.com/...
	}
	lastSeg := path.Base(cleaned)
	if !hasDotSlash && !trunk.topDirs[firstSeg] && !isDir && !hasAlnumExt(lastSeg) {
		return "", false, false
	}
	if isDir {
		return cleaned + "/", true, true
	}
	return cleaned, false, true
}

func stripLineSuffix(s string) string {
	for i := 0; i < 2; i++ {
		idx := strings.LastIndexByte(s, ':')
		if idx <= 0 || idx == len(s)-1 {
			break
		}
		if !isLineOrRange(s[idx+1:]) {
			break
		}
		s = s[:idx]
	}
	return s
}

func isLineOrRange(s string) bool {
	start, end, hasDash := strings.Cut(s, "-")
	if !isAllDigits(start) {
		return false
	}
	if hasDash {
		return isAllDigits(end)
	}
	return true
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func hasDisallowedPathChars(s string) bool {
	if strings.Contains(s, "...") {
		return true
	}
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '<', '>', '{', '}', '*', '?', '[', ']', '$', '|', '^', '\\', ';', '"', '\'', '(', ')', '=':
			return true
		}
	}
	return false
}

func hasAlnumExt(base string) bool {
	ext := path.Ext(base)
	if len(ext) < 2 {
		return false
	}
	for i := 1; i < len(ext); i++ {
		c := ext[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}

func hasCreationWordingNear(line string, matchStart int, isDir bool) bool {
	// Find the clause containing matchStart.
	locs := clauseSplit.FindAllStringIndex(line, -1)
	clauseStart, clauseEnd := 0, len(line)
	for _, loc := range locs {
		if loc[1] <= matchStart {
			clauseStart = loc[1]
		} else if loc[0] >= matchStart {
			clauseEnd = loc[0]
			break
		}
	}
	clause := line[clauseStart:clauseEnd]
	relPos := matchStart - clauseStart

	// Check for `(new)` / `(create)` / `(created)` immediately after the match.
	after := clause[relPos:]
	if len(after) > 80 {
		after = after[:80]
	}
	if newAnnotation.MatchString(after) {
		return true
	}

	prefix := clause[:relPos]
	if moveVerb.MatchString(prefix) && moveTargetPrep.MatchString(prefix) {
		// Ensure the last preposition/verb before matchStart is to/into/in rather than from.
		lastTo := lastMatchEnd(moveTargetPrep, prefix)
		lastNon := lastMatchEnd(nonCreationVerb, prefix)
		return lastTo > lastNon
	}
	if creationNoun.MatchString(prefix) || creationVerb.MatchString(prefix) {
		lastCreate := max(lastMatchEnd(creationNoun, prefix), lastMatchEnd(creationVerb, prefix))
		lastNon := lastMatchEnd(nonCreationVerb, prefix)
		return lastCreate > lastNon
	}
	// Also allow "package/directory" right before a directory path with creation wording in the clause.
	if isDir && (creationNoun.MatchString(clause) || creationVerb.MatchString(clause)) {
		return true
	}
	return false
}

func hasCreationWordingInClause(clause string) bool {
	return newAnnotation.MatchString(clause) ||
		creationNoun.MatchString(clause) ||
		creationVerb.MatchString(clause) ||
		(moveVerb.MatchString(clause) && moveTargetPrep.MatchString(clause))
}

func lastMatchEnd(re *regexp.Regexp, s string) int {
	all := re.FindAllStringIndex(s, -1)
	if len(all) == 0 {
		return -1
	}
	return all[len(all)-1][1]
}
