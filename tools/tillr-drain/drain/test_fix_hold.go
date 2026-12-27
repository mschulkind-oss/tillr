package drain

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-item/itemmeta"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/disabledtests"
	"github.com/mschulkind-oss/tillr/store"
)

// TestFixWaitPrefix prefixes the WaitingOn.Reason when a candidate's gate failed
// only on a test that an open item names as the test it fixes.
const TestFixWaitPrefix = "test-fix-open: "

var (
	unittestFailRe   = regexp.MustCompile(`^(?:FAIL|ERROR):\s+(\S+)\s+\([^)]+\)\s*$`)
	pytestFailRe     = regexp.MustCompile(`^FAILED\s+(\S+?)(?:::(\S+))?(?:\s+-\s+.*)?$`)
	goAffectedLineRe = regexp.MustCompile(`^  \S+:\s+(.+)$`)
	goBuildFailRe    = regexp.MustCompile(`^FAIL\t\S+\s+\[(?:build|setup) failed\]`)
	goTimedOutTestRe = regexp.MustCompile(`^((?:Test|Example|Fuzz)[^\s()]*)\s+\([^)]+\)$`)
)

func testFixHeldWait(wait item.WaitingOn) bool {
	dep, ok := strings.CutPrefix(wait.Waiter, "item:")
	return ok && dep != "" && strings.HasPrefix(wait.Reason, TestFixWaitPrefix)
}

func defectHeldWait(wait item.WaitingOn) bool {
	dep, ok := strings.CutPrefix(wait.Waiter, "item:")
	return ok && IsDefectItem(dep) && strings.HasPrefix(wait.Reason, RefusalToolingDefect+":")
}

func candidateHeldWait(wait item.WaitingOn) bool {
	return trunkAcquittedWait(wait) || testFixHeldWait(wait) || defectHeldWait(wait)
}

// holdForOpenTestFix holds a candidate whose gate failed only on tests that a
// single open item names as tests it fixes. It records no refusal, blocks the
// candidate on that item, and sets candidate.TrunkAcquitted so the loop keeps
// the candidate's commit and releases its lane for re-gating once the fixing
// item lands.
func (l *Loop) holdForOpenTestFix(ctx context.Context, candidate *Candidate, gate GateOutcome, evidence string) (bool, error) {
	groups := failingTestGroups(l.cfg.Root, *candidate, gate)
	if len(groups) == 0 {
		return false, nil
	}
	fixerID, matchedTests, err := l.findOpenTestFixer(ctx, candidate.ItemID, groups)
	if err != nil || fixerID == "" {
		return false, err
	}
	return l.recordOpenTestFixHold(ctx, candidate, fixerID, matchedTests, evidence)
}

func (l *Loop) recordOpenTestFixHold(ctx context.Context, candidate *Candidate, fixerID string, matchedTests []string, evidence string) (bool, error) {
	matchedDesc := strings.Join(matchedTests, ", ")
	reason := TestFixWaitPrefix + matchedDesc + " (fixed by " + fixerID + ")"
	if err := l.cfg.Steps.ItemState(ctx, candidate.ItemID, candidate.RunID, StateBlocked, item.WaitingOn{
		Waiter: "item:" + fixerID,
		Reason: reason,
	}); err != nil {
		return false, err
	}
	l.runLifecycleHooks(context.WithoutCancel(ctx), LifecycleHookBlocked, candidate.ItemID, StateBlocked, "")
	l.reportf("loop: %s held blocked by %s: gate failed only on %s, which %s fixes (trunk evidence: %s)\n",
		candidate.ItemID, fixerID, matchedDesc, fixerID, evidence)
	candidate.TrunkAcquitted = true
	return true, nil
}

// holdForObstacleOpenTestFix checks whether the failing tests for checks (from the
// current run's gate verdict or the item's latest RefusalGate run) are all fixed by
// a single open item. If so, it holds the item behind that open item (same as
// holdForOpenTestFix) and returns true.
func (l *Loop) holdForObstacleOpenTestFix(ctx context.Context, candidate *Candidate, checks []string, replayLogs map[string]string) (bool, error) {
	gate := GateOutcome{
		FailingChecks: checks,
		CheckLogs:     preferReplayCheckLogs(nil, replayLogs),
	}
	if len(failingTestsForGate(l.cfg.Root, *candidate, gate)) > 0 {
		return l.holdForOpenTestFix(ctx, candidate, gate, "trunk obstacle replay")
	}
	prevRunID, err := l.latestGateRefusalRunID(ctx, candidate.ItemID)
	if err != nil || prevRunID == "" || prevRunID == candidate.RunID {
		return false, err
	}
	prev := *candidate
	prev.RunID = prevRunID
	groups := failingTestGroups(l.cfg.Root, prev, GateOutcome{FailingChecks: checks})
	if len(groups) == 0 {
		return false, nil
	}
	fixerID, matchedTests, err := l.findOpenTestFixer(ctx, candidate.ItemID, groups)
	if err != nil || fixerID == "" {
		return false, err
	}
	return l.recordOpenTestFixHold(ctx, candidate, fixerID, matchedTests, "trunk obstacle replay")
}

func (l *Loop) latestGateRefusalRunID(ctx context.Context, itemID string) (string, error) {
	if l.cfg.Store == "" || itemID == "" {
		return "", nil
	}
	var runID string
	err := l.readStore(ctx, func(r *store.Reader) error {
		err := r.QueryRow(
			`SELECT COALESCE(NULLIF(json_extract(payload, '$.run_id'), ''), object_id, '') FROM events WHERE kind = ? AND json_extract(payload, '$.item_id') = ? AND json_extract(payload, '$.step') = ? ORDER BY seq DESC LIMIT 1`,
			RefusalKind, itemID, RefusalGate,
		).Scan(&runID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	return runID, err
}

type failingTestGroup struct {
	root   string
	leaves []string
}

func failingTestGroups(root string, candidate Candidate, gate GateOutcome) []failingTestGroup {
	return groupFailingTests(failingTestsForGate(root, candidate, gate))
}

func groupFailingTests(tests []string) []failingTestGroup {
	if len(tests) == 0 {
		return nil
	}
	index := map[string]int{}
	var groups []failingTestGroup
	for _, name := range tests {
		root := testRootName(name)
		idx, ok := index[root]
		if !ok {
			idx = len(groups)
			index[root] = idx
			groups = append(groups, failingTestGroup{root: root})
		}
		if strings.Contains(name, "/") {
			groups[idx].leaves = append(groups[idx].leaves, name)
		}
	}
	return groups
}

// singleFailingTestNames extracts the single failing test from a gate failure's
// check logs. It returns nil if any failing check has no log or an unnamed/non-test
// failure, or if more than one distinct top-level test failed. For a single
// failing subtest TestFoo/sub, it returns ["TestFoo/sub", "TestFoo"] so an item
// naming either matches; for multiple subtests under TestFoo, it returns ["TestFoo"].
func singleFailingTestNames(root string, candidate Candidate, gate GateOutcome) []string {
	return collapseSingleTest(failingTestsForGate(root, candidate, gate))
}

func failingTestsForGate(root string, candidate Candidate, gate GateOutcome) []string {
	checkLogs := map[string]string{}
	for id, ref := range gate.CheckLogs {
		if id != "" && ref != "" {
			checkLogs[id] = ref
		}
	}
	var verdictChecks []EndingCheck
	if root != "" && candidate.RunID != "" {
		verdictChecks = gateFailingChecksForCandidate(RunDir(root, candidate.RunID), candidate, root)
		for _, vc := range verdictChecks {
			if vc.CheckID != "" && vc.LogRef != "" && checkLogs[vc.CheckID] == "" {
				checkLogs[vc.CheckID] = vc.LogRef
			}
		}
	}
	checkIDs := append([]string(nil), gate.FailingChecks...)
	if len(checkIDs) == 0 {
		for id := range checkLogs {
			checkIDs = append(checkIDs, id)
		}
		sort.Strings(checkIDs)
	}
	if len(checkIDs) == 0 {
		return nil
	}
	seenTests := map[string]bool{}
	var tests []string
	for _, id := range checkIDs {
		var found []string
		var ok bool
		if ref := checkLogs[id]; ref != "" {
			found, ok = failingTestsFromLog(ref)
		}
		if !ok || len(found) == 0 {
			found, ok = adapterSingleFailingTests(root, candidate.RunID, []string{id})
		}
		if !ok || len(found) == 0 {
			return nil
		}
		for _, name := range found {
			if !seenTests[name] {
				seenTests[name] = true
				tests = append(tests, name)
			}
		}
	}
	return tests
}

func collapseSingleTest(tests []string) []string {
	if len(tests) == 0 {
		return nil
	}
	roots := map[string]bool{}
	leaves := map[string]bool{}
	for _, name := range tests {
		root := testRootName(name)
		roots[root] = true
		if strings.Contains(name, "/") {
			leaves[name] = true
		}
	}
	if len(roots) != 1 {
		return nil
	}
	var root string
	for r := range roots {
		root = r
	}
	if len(leaves) == 1 {
		for leaf := range leaves {
			return []string{leaf, root}
		}
	}
	return []string{root}
}

func testRootName(name string) string {
	if idx := strings.IndexByte(name, '/'); idx >= 0 {
		return name[:idx]
	}
	return name
}

// failingTestsFromLog extracts failing test names from a check's log (or its
// whole-log sibling when logRef is a .triage.log). Returns (names, false) if
// the log shows a non-test or unnamed failure.
func failingTestsFromLog(logRef string) ([]string, bool) {
	if triage := readTriageBlock(logRef); len(triage) > 0 {
		seen := map[string]bool{}
		var names []string
		for _, fc := range triage {
			if len(fc.Cases) == 0 {
				return nil, false
			}
			for _, c := range fc.Cases {
				name := strings.TrimSpace(c.Name)
				if !isTestName(name) {
					return nil, false
				}
				if !seen[name] {
					seen[name] = true
					names = append(names, name)
				}
			}
		}
		return names, len(names) > 0
	}

	whole := strings.TrimSuffix(logRef, ".triage.log")
	if whole != logRef {
		whole += ".log"
	}
	f, err := os.Open(whole)
	if err != nil && whole != logRef {
		f, err = os.Open(logRef)
	}
	if err != nil {
		return nil, false
	}
	defer f.Close()

	seen := map[string]bool{}
	var names []string
	add := func(name string) {
		name = strings.TrimSpace(name)
		if isTestName(name) && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}

	inGoAffectedSummary := false
	goTestTimedOut := false
	inGoTimeoutTests := false
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64<<10), triageScanMax)
	for scanner.Scan() {
		line := scanner.Text()
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			inGoAffectedSummary = false
			continue
		}
		if goBuildFailRe.MatchString(trimmed) {
			return nil, false
		}
		if strings.HasPrefix(trimmed, "panic: test timed out after ") {
			goTestTimedOut = true
			continue
		}
		if goTestTimedOut && trimmed == "running tests:" {
			inGoTimeoutTests = true
			continue
		}
		if inGoTimeoutTests {
			if m := goTimedOutTestRe.FindStringSubmatch(trimmed); m != nil {
				add(m[1])
				continue
			}
			inGoTimeoutTests = false
		}
		if trimmed == "go-affected: failing packages and tests:" {
			inGoAffectedSummary = true
			continue
		}
		if inGoAffectedSummary {
			if m := goAffectedLineRe.FindStringSubmatch(line); m != nil {
				for _, part := range strings.Split(m[1], ",") {
					add(part)
				}
				continue
			}
			inGoAffectedSummary = false
		}
		if _, shardNames := parseShardFailureLine(trimmed); len(shardNames) > 0 {
			for _, name := range shardNames {
				add(name)
			}
			continue
		}
		if strings.HasPrefix(trimmed, "--- FAIL:") {
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "--- FAIL:"))
			if fields := strings.Fields(rest); len(fields) > 0 {
				add(fields[0])
			}
			continue
		}
		if m := unittestFailRe.FindStringSubmatch(trimmed); m != nil {
			add(m[1])
			continue
		}
		if m := pytestFailRe.FindStringSubmatch(trimmed); m != nil {
			if m[2] != "" {
				add(m[2])
			} else {
				add(m[1])
			}
		}
	}
	if scanner.Err() != nil {
		return nil, false
	}
	return names, len(names) > 0
}

func isTestName(name string) bool {
	if len(name) < 2 || strings.ContainsAny(name, " \t\r\n") {
		return false
	}
	return true
}

// findOpenTestFixer searches open items in queue order for one that names every
// failing test group in groups as tests it fixes, skipping candidateID and any
// item that already depends on or waits on candidateID.
func (l *Loop) findOpenTestFixer(ctx context.Context, candidateID string, groups []failingTestGroup) (string, []string, error) {
	if len(groups) == 0 || l.cfg.Store == "" {
		return "", nil, nil
	}
	var foundID string
	var foundTests []string
	err := l.readStore(ctx, func(r *store.Reader) error {
		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		rows, err := r.Query(`SELECT item_id, title, state, COALESCE(prose, '') FROM items ORDER BY rank, item_id`)
		if err != nil {
			return err
		}
		type openRow struct {
			id, title, state, prose string
		}
		var open []openRow
		for rows.Next() {
			var row openRow
			if err := rows.Scan(&row.id, &row.title, &row.state, &row.prose); err != nil {
				rows.Close()
				return err
			}
			if row.id == candidateID || IsTrunkFixer(row.id) {
				continue
			}
			if row.state == "not-started" || finishedState(declared.Parsed, row.state) || closedState(declared.Parsed, row.state) {
				continue
			}
			open = append(open, row)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		for _, row := range open {
			criteria, err := readItemCriteriaTexts(r, row.id)
			if err != nil {
				return err
			}
			words, err := item.RequestWords(r, row.id)
			if err != nil {
				return err
			}
			matched, ok := itemFixesTestGroups(row.title, criteria, row.prose, string(words), groups)
			if !ok {
				continue
			}
			cycle, err := wouldCreateWaitCycle(r, candidateID, row.id)
			if err != nil {
				return err
			}
			if cycle {
				continue
			}
			foundID, foundTests = row.id, matched
			return nil
		}
		return nil
	})
	return foundID, foundTests, err
}

func itemFixesTestGroups(title string, criteria []string, prose, requestWords string, groups []failingTestGroup) ([]string, bool) {
	if len(groups) == 0 {
		return nil, false
	}
	var matched []string
	for _, g := range groups {
		if len(g.leaves) == 1 && itemFixesTest(title, criteria, prose, requestWords, g.leaves[0]) {
			matched = append(matched, g.leaves[0])
			continue
		}
		if itemFixesTest(title, criteria, prose, requestWords, g.root) {
			matched = append(matched, g.root)
			continue
		}
		if len(g.leaves) > 1 {
			allLeaves := true
			for _, leaf := range g.leaves {
				if !itemFixesTest(title, criteria, prose, requestWords, leaf) {
					allLeaves = false
					break
				}
			}
			if allLeaves {
				matched = append(matched, g.leaves...)
				continue
			}
		}
		return nil, false
	}
	return matched, true
}

func readItemCriteriaTexts(r *store.Reader, itemID string) ([]string, error) {
	rows, err := r.Query(`SELECT text FROM item_criteria WHERE item_id = ? ORDER BY `+itemmeta.CriterionOrderSQL("criterion_id"), itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			return nil, err
		}
		out = append(out, text)
	}
	return out, rows.Err()
}

// wouldCreateWaitCycle reports whether targetID already depends on or waits on
// candidateID (directly or transitively), so blocking candidateID on targetID
// would form a cycle.
func wouldCreateWaitCycle(r *store.Reader, candidateID, targetID string) (bool, error) {
	visited := map[string]bool{targetID: true}
	queue := []string{targetID}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		wait, _, err := item.ReadWaitingOn(r, cur)
		if err != nil {
			return false, err
		}
		if wait != nil {
			if dep, ok := strings.CutPrefix(wait.Waiter, "item:"); ok && dep != "" {
				if dep == candidateID {
					return true, nil
				}
				if !visited[dep] {
					visited[dep] = true
					queue = append(queue, dep)
				}
			}
		}
		rows, err := r.Query(`SELECT blocked_by FROM item_edges WHERE item_id = ? AND COALESCE(NULLIF(kind, ''), '`+item.EdgeKindBlockedBy+`') != 'derived_from'`, cur)
		if err != nil {
			return false, err
		}
		for rows.Next() {
			var dep string
			if err := rows.Scan(&dep); err != nil {
				rows.Close()
				return false, err
			}
			if dep == candidateID {
				rows.Close()
				return true, nil
			}
			if !visited[dep] {
				visited[dep] = true
				queue = append(queue, dep)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return false, err
		}
		rows.Close()
	}
	return false, nil
}

// itemFixesTest reports whether an open item names testName as the test it fixes.
func itemFixesTest(title string, criteria []string, prose, requestWords, testName string) bool {
	if !isTestName(testName) {
		return false
	}
	inTitle := containsTestIdentifier(title, testName)
	inProse := containsTestIdentifier(prose, testName)
	inWords := containsTestIdentifier(requestWords, testName)
	inCriteria := false
	for _, c := range criteria {
		if containsTestIdentifier(c, testName) {
			inCriteria = true
			if hasFixIntent(c) {
				return true
			}
		}
	}
	if !inTitle && !inProse && !inWords && !inCriteria {
		return false
	}
	if inTitle && hasFixIntent(title) {
		return true
	}
	if isTestFixTitle(title) && (inProse || inWords) {
		return true
	}
	if inProse && textDirectlyFixesTest(prose, testName) {
		return true
	}
	if inWords && textDirectlyFixesTest(requestWords, testName) {
		return true
	}
	return false
}

func containsTestIdentifier(text, testName string) bool {
	if text == "" || testName == "" {
		return false
	}
	start := 0
	for {
		idx := strings.Index(text[start:], testName)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(testName)
		beforeOK := pos == 0 || !isIdentByte(text[pos-1])
		afterOK := end == len(text) || !isIdentByte(text[end])
		if beforeOK && afterOK {
			return true
		}
		start = pos + 1
	}
}

func isIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

var fixIntentWords = map[string]bool{
	"fix":            true,
	"fixes":          true,
	"fixed":          true,
	"fixing":         true,
	"repair":         true,
	"repairs":        true,
	"repaired":       true,
	"repairing":      true,
	"pass":           true,
	"passes":         true,
	"passing":        true,
	"flaky":          true,
	"flake":          true,
	"deflake":        true,
	"unflake":        true,
	"stabilize":      true,
	"stabilise":      true,
	"reliable":       true,
	"reliably":       true,
	"resolve":        true,
	"resolves":       true,
	"resolved":       true,
	"race":           true,
	"load-sensitive": true,
	"intermittent":   true,
	"intermittently": true,
}

var directFixVerbs = map[string]bool{
	"fix":       true,
	"fixes":     true,
	"fixing":    true,
	"repair":    true,
	"repairs":   true,
	"stabilize": true,
	"stabilise": true,
	"deflake":   true,
	"unflake":   true,
	"resolve":   true,
	"resolves":  true,
}

var testFixTitlePrefixes = []string{
	"fix ",
	"make ",
	"repair ",
	"stabilize ",
	"stabilise ",
	"deflake ",
	"unflake ",
	"resolve ",
	"stop ",
	"prevent ",
	"eliminate ",
	"remove ",
	"keep ",
}

func splitWords(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_')
	})
}

func hasFixIntent(text string) bool {
	for _, w := range splitWords(text) {
		if fixIntentWords[w] {
			return true
		}
	}
	return false
}

func isTestFixTitle(title string) bool {
	lower := strings.ToLower(strings.TrimSpace(title))
	if !hasFixIntent(lower) {
		return false
	}
	hasPrefix := false
	for _, p := range testFixTitlePrefixes {
		if strings.HasPrefix(lower, p) {
			hasPrefix = true
			break
		}
	}
	if !hasPrefix {
		return false
	}
	for _, w := range splitWords(lower) {
		if w == "test" || w == "tests" || w == "flaky" || w == "flake" {
			return true
		}
	}
	return false
}

func textDirectlyFixesTest(text, testName string) bool {
	for _, line := range strings.Split(text, "\n") {
		if !containsTestIdentifier(line, testName) {
			continue
		}
		for _, sentence := range strings.Split(line, ". ") {
			if !containsTestIdentifier(sentence, testName) {
				continue
			}
			if sentenceDirectlyFixesTest(sentence, testName) {
				return true
			}
		}
	}
	return false
}

func sentenceDirectlyFixesTest(sentence, testName string) bool {
	lower := strings.ToLower(sentence)
	if strings.Contains(lower, "do not") || strings.Contains(lower, "don't") || strings.Contains(lower, "not fix") {
		return false
	}
	idx := strings.Index(sentence, testName)
	if idx < 0 {
		return false
	}
	beforeWords := splitWords(sentence[:idx])
	afterWords := splitWords(sentence[idx+len(testName):])

	// Pattern 1: "<fix-verb> [up to 3 words] <testName>"
	start := len(beforeWords) - 4
	if start < 0 {
		start = 0
	}
	for _, w := range beforeWords[start:] {
		if directFixVerbs[w] {
			return true
		}
	}

	// Pattern 2: "make ... <testName> ... pass/passes"
	hasMakeBefore := false
	for _, w := range beforeWords[start:] {
		if w == "make" {
			hasMakeBefore = true
			break
		}
	}
	limit := 4
	if len(afterWords) < limit {
		limit = len(afterWords)
	}
	for i, w := range afterWords[:limit] {
		if w == "passes" {
			return true
		}
		if w == "pass" {
			if hasMakeBefore {
				return true
			}
			if i > 0 {
				switch afterWords[i-1] {
				case "to", "must", "should", "will", "can", "does":
					return true
				}
			}
		}
		if hasMakeBefore && (w == "passing" || w == "reliable" || w == "reliably") {
			return true
		}
	}
	return false
}

// resolveProvedTestFixes closes an open test-fix item once a whole green proof of a trunk
// commit, recorded after its latest failure hold, passes the checks that held the candidate.
// The close reason names that commit, which closedBlockerLandedFix reads, so releaseTrunkAcquittals
// can release the candidate. A partial, stale, unrelated, disabled, or pre-base proof resolves nothing.
func (l *Loop) resolveProvedTestFixes(ctx context.Context, proofs []checkProof) error {
	if l.cfg.Root == "" || l.cfg.Store == "" {
		return nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()

	type openFix struct {
		id      string
		seen    int64
		checks  []string
		tests   []string
		bases   []string
		validAt bool
	}
	var open []openFix
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		pending, err := readPending(r)
		if err != nil {
			return err
		}
		rows, err := r.Query(`SELECT item_id FROM items WHERE state = ? ORDER BY item_id`, StateBlocked)
		if err != nil {
			return err
		}
		var holds []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			holds = append(holds, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		byFix := map[string]*openFix{}
		for _, id := range holds {
			waiting, _, err := item.ReadWaitingOn(r, id)
			if err != nil {
				return err
			}
			if waiting == nil || !testFixHeldWait(*waiting) {
				continue
			}
			fixID := strings.TrimPrefix(waiting.Waiter, "item:")
			if IsTrunkFixer(fixID) || IsDefectItem(fixID) {
				continue
			}
			o := byFix[fixID]
			if o == nil {
				var state string
				if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, fixID).Scan(&state); errors.Is(err, sql.ErrNoRows) {
					continue
				} else if err != nil {
					return err
				}
				if finishedState(declared.Parsed, state) {
					continue
				}
				keep, err := fixerKeepsLive(r, fixID)
				if err != nil {
					return err
				}
				if keep {
					continue
				}
				o = &openFix{id: fixID}
				byFix[fixID] = o
				var seen sql.NullInt64
				if err := r.QueryRow(`SELECT MAX(ts) FROM events WHERE object_id=? AND kind=?`, fixID, item.AddKind).Scan(&seen); err != nil {
					return err
				}
				if seen.Valid && seen.Int64 > 0 {
					o.seen, o.validAt = seen.Int64, true
				}
			}
			o.tests = appendUniqueStrings(o.tests, testFixHoldTests(waiting.Reason)...)
			var heldAt sql.NullInt64
			if err := r.QueryRow(
				`SELECT MAX(ts) FROM events WHERE kind=? AND object_id=? AND json_extract(payload, '$.waiting_on.waiter')=? AND json_extract(payload, '$.waiting_on.reason') LIKE ?`,
				item.UpdateKind, id, "item:"+fixID, TestFixWaitPrefix+"%",
			).Scan(&heldAt); err != nil {
				return err
			}
			if heldAt.Valid && heldAt.Int64 > o.seen {
				o.seen = heldAt.Int64
			}
			if work := pending[id]; work != nil {
				base := work.BaseSHA
				if work.Candidate != nil {
					if work.Candidate.BaseSHA != "" {
						base = work.Candidate.BaseSHA
					}
					if work.Candidate.RunID != "" {
						for _, check := range gateFailingChecksForCandidate(RunDir(l.cfg.Root, work.Candidate.RunID), *work.Candidate, l.cfg.Root) {
							if check.CheckID != "" {
								o.checks = appendUniqueStrings(o.checks, check.CheckID)
							}
						}
					}
				}
				if base != "" {
					o.bases = appendUniqueStrings(o.bases, base)
				}
			}
		}
		for _, o := range byFix {
			if o.validAt && o.seen > 0 && (len(o.checks) > 0 || len(o.tests) > 0) {
				sort.Strings(o.checks)
				sort.Strings(o.tests)
				sort.Strings(o.bases)
				open = append(open, *o)
			}
		}
		sort.Slice(open, func(i, j int) bool { return open[i].id < open[j].id })
		return nil
	}); err != nil || len(open) == 0 {
		return err
	}

	mainSHA, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	if err != nil {
		return err
	}
	if mainSHA == "" {
		return nil
	}
	type resolvedFix struct {
		id, commit string
	}
	var resolved []resolvedFix
	disabledPath := l.disabledTestsPath()
	disabledCache := map[string]disabledtests.List{}
	for _, o := range open {
		checks := o.checks
		if len(checks) == 0 {
			checks = o.tests
		}
		for _, proof := range proofs {
			if !proof.Whole || len(proof.At) == 0 || !proof.Passed(checks, o.seen) {
				continue
			}
			onTrunk, err := trunkAncestor(ctx, l.cfg.Root, proof.Commit, mainSHA)
			if err != nil {
				return err
			}
			if !onTrunk {
				continue
			}
			pastBases := true
			for _, base := range o.bases {
				past, err := trunkAncestor(ctx, l.cfg.Root, base, proof.Commit)
				if err != nil {
					return err
				}
				if !past {
					pastBases = false
					break
				}
			}
			if !pastBases || testFixProofDisabled(proof.Disabled, checks, o.tests) {
				continue
			}
			list, ok := disabledCache[proof.Commit]
			if !ok {
				list, err = disabledListAt(ctx, l.cfg.Root, proof.Commit, disabledPath)
				if err != nil {
					return err
				}
				disabledCache[proof.Commit] = list
			}
			if disabledTestsMatch(list, checks, o.tests) {
				continue
			}
			resolved = append(resolved, resolvedFix{id: o.id, commit: proof.Commit})
			break
		}
	}
	if len(resolved) == 0 {
		return nil
	}
	at := l.cfg.Now().UTC()
	var closed []string
	var reports reportBuffer
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		closed = closed[:0]
		declared, err := definition.ForReader(tx.Reader())
		if err != nil {
			return err
		}
		for _, f := range resolved {
			if IsTrunkFixer(f.id) || IsDefectItem(f.id) {
				continue
			}
			var state string
			if err := tx.QueryRow(`SELECT state FROM items WHERE item_id=?`, f.id).Scan(&state); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				return err
			}
			if finishedState(declared.Parsed, state) {
				continue
			}
			keep, err := fixerKeepsLive(tx.Reader(), f.id)
			if err != nil {
				return err
			}
			if keep {
				continue
			}
			reason := "test-fix-open item's named tests passed on trunk commit " + f.commit + " (whole green proof recorded after the latest hold)"
			if _, err := item.Close(ctx, tx, f.id, reason, Utility, at); err != nil {
				if _, rejected := item.RejectionOf(err); rejected {
					reports.addf("loop: %s test-fix proof close skipped: %v\n", f.id, err)
					continue
				}
				return err
			}
			closed = append(closed, f.id)
			reports.addf("loop: %s resolved: %s\n", f.id, reason)
		}
		return nil
	}); err != nil {
		return err
	}
	l.flushReports(reports)
	for _, id := range closed {
		l.runLifecycleHooks(context.WithoutCancel(ctx), LifecycleHookClose, id, "closed", "")
	}
	return nil
}

func testFixHoldTests(reason string) []string {
	body, ok := strings.CutPrefix(reason, TestFixWaitPrefix)
	if !ok {
		return nil
	}
	if before, _, found := strings.Cut(body, " (fixed by "); found {
		body = before
	}
	var tests []string
	for _, name := range strings.Split(body, ",") {
		if name = strings.TrimSpace(name); name != "" {
			tests = appendUniqueStrings(tests, name)
		}
	}
	return tests
}

func appendUniqueStrings(values []string, additions ...string) []string {
	seen := make(map[string]bool, len(values)+len(additions))
	for _, value := range values {
		seen[value] = true
	}
	for _, value := range additions {
		if value != "" && !seen[value] {
			seen[value] = true
			values = append(values, value)
		}
	}
	return values
}

func testFixProofDisabled(disabled map[string]bool, checks, tests []string) bool {
	for selector := range disabled {
		if !disabled[selector] {
			continue
		}
		for _, check := range checks {
			if selector == check {
				return true
			}
		}
		if disabledTestNamesMatch(selector, tests) {
			return true
		}
	}
	return false
}

func disabledTestsMatch(list disabledtests.List, checks, tests []string) bool {
	for _, entry := range list.Disabled {
		for _, check := range checks {
			if entry.Selector == check {
				return true
			}
		}
		if disabledTestNamesMatch(entry.Selector, tests) {
			return true
		}
	}
	return false
}

func disabledTestNamesMatch(selector string, tests []string) bool {
	for _, test := range tests {
		if selector == test {
			return true
		}
		if parsed, ok := disabledtests.ParseGoSelector(selector); ok {
			if parsed.Test == test || parsed.Top() == test || strings.HasPrefix(test, parsed.Test+"/") {
				return true
			}
		}
	}
	return false
}

// landedBlockerSHA answers the trunk_after commit of a landed blocker item when
// recorded in landings, or "" if none is recorded.
func landedBlockerSHA(r *store.Reader, blockerID string) (string, error) {
	var hasKind int
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('landings') WHERE name = 'kind')`).Scan(&hasKind); err != nil {
		return "", err
	}
	finalFilter := ""
	if hasKind != 0 {
		finalFilter = " AND COALESCE(kind, 'final') = 'final'"
	}
	var sha string
	err := r.QueryRow(`SELECT COALESCE(trunk_after, '') FROM landings WHERE item_id = ? AND result = 'landed'`+finalFilter+` ORDER BY rowid DESC LIMIT 1`, blockerID).Scan(&sha)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return sha, err
}
