package item

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/disabledtests"
	"github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// DisabledRepairPrefix prefixes the item id of a mechanic repair job filed by tillr item sync
// for uncovered entries in the repository's disabled-tests list.
const DisabledRepairPrefix = "repair-disabled-"

// IsDisabledRepairID reports whether id is a disabled-test repair job filed by sync.
func IsDisabledRepairID(id string) bool {
	return strings.HasPrefix(id, DisabledRepairPrefix)
}

func planDisabledRepair(r *store.Reader, root string, d definition.Definition, writes []fileWrites) (*itemPayload, error) {
	if root == "" {
		return nil, nil
	}
	list, err := loadDisabledListAtHead(root)
	if err != nil {
		return nil, err
	}
	if len(list.Disabled) == 0 {
		return nil, nil
	}
	open, err := readOpenItemsForDisabledCoverage(r, d, writes)
	if err != nil {
		return nil, err
	}
	var uncovered []disabledtests.Entry
	for _, entry := range list.Disabled {
		if !anyItemCoversSelector(open, entry.Selector) {
			uncovered = append(uncovered, entry)
		}
	}
	if len(uncovered) == 0 {
		return nil, nil
	}
	sort.Slice(uncovered, func(i, j int) bool {
		return uncovered[i].Selector < uncovered[j].Selector
	})
	id, err := disabledRepairItemID(r, uncovered)
	if err != nil {
		return nil, err
	}
	title := disabledRepairTitle(uncovered)
	text := disabledRepairCriteriaText(uncovered)
	payload := itemPayload{
		ItemID:       id,
		Title:        title,
		State:        "in-queue",
		Rank:         "000",
		Seat:         SeatBuild,
		AllowedPaths: []string{},
		BlockedBy:    []string{},
		Criteria: []criterion{{
			CriterionID: "trunk-green",
			Text:        text,
			State:       "not-done",
		}},
	}
	return &payload, nil
}

func loadDisabledListAtHead(root string) (disabledtests.List, error) {
	if !gitHasHead(root) {
		return disabledtests.List{Version: disabledtests.Version}, nil
	}
	listPath := settings.DefaultDisabledTests
	hasConfig, err := gitHeadHasPath(root, ".tillr.toml")
	if err != nil {
		return disabledtests.List{}, err
	}
	if hasConfig {
		rawCfg, err := gitShowHead(root, ".tillr.toml")
		if err != nil {
			return disabledtests.List{}, err
		}
		tmpDir, err := os.MkdirTemp("", "tillr-item-sync-cfg-")
		if err != nil {
			return disabledtests.List{}, Internalf("creating temp dir for HEAD:.tillr.toml: %v", err)
		}
		defer os.RemoveAll(tmpDir)
		if err := os.WriteFile(filepath.Join(tmpDir, ".tillr.toml"), rawCfg, 0o644); err != nil {
			return disabledtests.List{}, Internalf("writing temp HEAD:.tillr.toml: %v", err)
		}
		cfg, err := settings.Read(tmpDir)
		if err != nil {
			return disabledtests.List{}, Usagef("HEAD:.tillr.toml: %v", err)
		}
		listPath = filepath.ToSlash(cfg.DisabledTestsPath())
	}
	hasList, err := gitHeadHasPath(root, listPath)
	if err != nil {
		return disabledtests.List{}, err
	}
	if !hasList {
		return disabledtests.List{Version: disabledtests.Version}, nil
	}
	rawList, err := gitShowHead(root, listPath)
	if err != nil {
		return disabledtests.List{}, err
	}
	list, err := disabledtests.Parse(rawList)
	if err != nil {
		return disabledtests.List{}, Usagef("HEAD:%s: %v", listPath, err)
	}
	return list, nil
}

func gitHasHead(root string) bool {
	if _, _, ok := itemResolveLooseRefFast(root, "HEAD"); ok {
		return true
	}
	cmd := exec.Command("git", "-C", root, "rev-parse", "--verify", "-q", "HEAD")
	return cmd.Run() == nil
}

func gitHeadHasPath(root, rel string) (bool, error) {
	commonDir, headSHA, fastOK := itemResolveLooseRefFast(root, "HEAD")
	if fastOK {
		if has, cached := cachedCommitHasPath(commonDir, headSHA, rel); cached {
			return has, nil
		}
	}
	var out []byte
	var err error
	var stderr bytes.Buffer
	if fastOut, ferr, handled := heavy.RevParseFast(root, "ls-tree", "-z", "--name-only", "HEAD", "--", rel); handled {
		out, err = []byte(fastOut), ferr
	} else {
		cmd := exec.Command("git", "-C", root, "ls-tree", "-z", "--name-only", "HEAD", "--", rel)
		cmd.Stderr = &stderr
		out, err = cmd.Output()
	}
	if err != nil {
		return false, Externalf("git ls-tree HEAD -- %s: %v: %s", rel, err, strings.TrimSpace(stderr.String()))
	}
	has := len(bytes.TrimSpace(out)) > 0
	if fastOK {
		storeCommitHasPath(commonDir, headSHA, rel, has)
	}
	return has, nil
}

func gitShowHead(root, rel string) ([]byte, error) {
	cmd := exec.Command("git", "-C", root, "show", "HEAD:"+rel)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, Externalf("git show HEAD:%s: %v: %s", rel, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

type openItemText struct {
	id           string
	title        string
	criteria     []string
	prose        string
	requestWords string
}

func readOpenItemsForDisabledCoverage(r *store.Reader, d definition.Definition, writes []fileWrites) ([]openItemText, error) {
	finished := func(state string) bool { return d.IsFinished(state) || frozenStates[state] }
	var out []openItemText
	seen := map[string]bool{}
	for _, fw := range writes {
		for _, p := range fw.payloads {
			if p.State == "not-started" || finished(p.State) {
				continue
			}
			var crit []string
			for _, c := range p.Criteria {
				crit = append(crit, c.Text)
			}
			out = append(out, openItemText{
				id:       p.ItemID,
				title:    p.Title,
				criteria: crit,
				prose:    p.Prose,
			})
			seen[p.ItemID] = true
		}
	}
	if r == nil {
		return out, nil
	}
	rows, err := r.Query(`SELECT item_id, title, state, COALESCE(prose, '') FROM items ORDER BY rank, item_id`)
	if err != nil {
		return nil, Internalf("reading open items for disabled coverage: %v", err)
	}
	type itemRow struct {
		id, title, state, prose string
	}
	var pending []itemRow
	for rows.Next() {
		var row itemRow
		if err := rows.Scan(&row.id, &row.title, &row.state, &row.prose); err != nil {
			rows.Close()
			return nil, Internalf("scanning open item for disabled coverage: %v", err)
		}
		if seen[row.id] || row.state == "not-started" || finished(row.state) {
			continue
		}
		pending = append(pending, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, Internalf("reading open items for disabled coverage: %v", err)
	}
	rows.Close()

	for _, row := range pending {
		critRows, err := r.Query(`SELECT text FROM item_criteria WHERE item_id = ? ORDER BY `+CriterionOrderSQL("criterion_id"), row.id)
		if err != nil {
			return nil, Internalf("reading criteria for %s: %v", row.id, err)
		}
		var crit []string
		for critRows.Next() {
			var t string
			if err := critRows.Scan(&t); err != nil {
				critRows.Close()
				return nil, Internalf("scanning criterion for %s: %v", row.id, err)
			}
			crit = append(crit, t)
		}
		if err := critRows.Err(); err != nil {
			critRows.Close()
			return nil, Internalf("reading criteria for %s: %v", row.id, err)
		}
		critRows.Close()

		words, err := RequestWords(r, row.id)
		if err != nil {
			return nil, err
		}
		out = append(out, openItemText{
			id:           row.id,
			title:        row.title,
			criteria:     crit,
			prose:        row.prose,
			requestWords: string(words),
		})
	}
	return out, nil
}

func anyItemCoversSelector(open []openItemText, selector string) bool {
	for _, it := range open {
		if itemCoversSelector(it, selector) {
			return true
		}
	}
	return false
}

func itemCoversSelector(it openItemText, selector string) bool {
	if containsSelector(it.title, selector) || containsSelector(it.prose, selector) || containsSelector(it.requestWords, selector) {
		return true
	}
	for _, c := range it.criteria {
		if containsSelector(c, selector) {
			return true
		}
	}
	if g, ok := disabledtests.ParseGoSelector(selector); ok {
		if itemFixesTest(it.title, it.criteria, it.prose, it.requestWords, g.Test) {
			return true
		}
		if g.IsSubtest() && itemFixesTest(it.title, it.criteria, it.prose, it.requestWords, g.Top()) {
			return true
		}
	}
	return false
}

func containsSelector(text, selector string) bool {
	if text == "" || selector == "" {
		return false
	}
	start := 0
	for {
		idx := strings.Index(text[start:], selector)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(selector)
		beforeOK := pos == 0 || !isSelectorIdentByte(text[pos-1])
		afterOK := end == len(text) || (!isSelectorIdentByte(text[end]) && text[end] != '/')
		if beforeOK && afterOK {
			return true
		}
		start = pos + 1
	}
}

func isSelectorIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func disabledRepairItemID(r *store.Reader, entries []disabledtests.Entry) (string, error) {
	sels := make([]string, len(entries))
	for i, e := range entries {
		sels[i] = e.Selector
	}
	sum := sha256.Sum256([]byte(strings.Join(sels, "\n")))
	base := DisabledRepairPrefix + hex.EncodeToString(sum[:])[:12]
	if r == nil {
		return base, nil
	}
	candidate := base
	for n := 2; ; n++ {
		var existing string
		err := r.QueryRow(`SELECT item_id FROM items WHERE item_id = ?`, candidate).Scan(&existing)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return candidate, nil
			}
			return "", Internalf("checking disabled repair id %s: %v", candidate, err)
		}
		candidate = fmt.Sprintf("%s-%d", base, n)
	}
}

func disabledRepairTitle(entries []disabledtests.Entry) string {
	if len(entries) == 1 {
		name := entries[0].Selector
		if g, ok := disabledtests.ParseGoSelector(name); ok {
			name = g.Test
		}
		return "Repair disabled test " + name
	}
	return fmt.Sprintf("Repair %d disabled tests", len(entries))
}

func disabledRepairCriteriaText(entries []disabledtests.Entry) string {
	var b strings.Builder
	b.WriteString("Re-enable the disabled tests listed in the repository's disabled-tests list by fixing each underlying failure and removing its entry in the commit that fixes it.")
	for _, e := range entries {
		b.WriteString("\nDisabled test: ")
		b.WriteString(e.Selector)
		if e.FailedOn != "" {
			b.WriteString("\nFailed on: ")
			b.WriteString(e.FailedOn)
		}
		if e.FirstLine != "" {
			b.WriteString("\nFirst line: ")
			b.WriteString(e.FirstLine)
		}
	}
	return b.String()
}

// itemFixesTest mirrors the repair-intent matching in tillr-drain/drain/test_fix_hold.go
// until D-TRA6 adds structured test_selection.
func itemFixesTest(title string, criteria []string, prose, requestWords, testName string) bool {
	if len(testName) < 2 || strings.ContainsAny(testName, " \t\r\n") {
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

var disabledFixIntentWords = map[string]bool{
	"fix": true, "fixes": true, "fixed": true, "fixing": true,
	"repair": true, "repairs": true, "repaired": true, "repairing": true,
	"pass": true, "passes": true, "passing": true,
	"flaky": true, "flake": true, "deflake": true, "unflake": true,
	"stabilize": true, "stabilise": true, "reliable": true, "reliably": true,
	"resolve": true, "resolves": true, "resolved": true,
	"race": true, "load-sensitive": true, "intermittent": true, "intermittently": true,
}

var disabledDirectFixVerbs = map[string]bool{
	"fix": true, "fixes": true, "fixing": true,
	"repair": true, "repairs": true,
	"stabilize": true, "stabilise": true,
	"deflake": true, "unflake": true,
	"resolve": true, "resolves": true,
}

var disabledTestFixTitlePrefixes = []string{
	"fix ", "make ", "repair ", "stabilize ", "stabilise ",
	"deflake ", "unflake ", "resolve ", "stop ", "prevent ",
	"eliminate ", "remove ", "keep ",
}

func splitFixWords(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_')
	})
}

func hasFixIntent(text string) bool {
	for _, w := range splitFixWords(text) {
		if disabledFixIntentWords[w] {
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
	for _, p := range disabledTestFixTitlePrefixes {
		if strings.HasPrefix(lower, p) {
			hasPrefix = true
			break
		}
	}
	if !hasPrefix {
		return false
	}
	for _, w := range splitFixWords(lower) {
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
	beforeWords := splitFixWords(sentence[:idx])
	afterWords := splitFixWords(sentence[idx+len(testName):])

	start := len(beforeWords) - 4
	if start < 0 {
		start = 0
	}
	for _, w := range beforeWords[start:] {
		if disabledDirectFixVerbs[w] {
			return true
		}
	}
	if len(afterWords) > 0 {
		w := afterWords[0]
		if w == "passes" || w == "pass" || w == "flaky" || w == "flake" || w == "intermittent" {
			return true
		}
	}
	return false
}
