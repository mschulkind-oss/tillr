package main

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr-item/requestmeta"
	"github.com/mschulkind-oss/tillr/disabledtests"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

type disabledTestEntry struct {
	Selector     string  `json:"selector"`
	Source       string  `json:"source"`
	FailedOn     string  `json:"failed_on,omitempty"`
	FirstLine    string  `json:"first_line,omitempty"`
	ListedAt     *string `json:"listed_at"`
	AgeMS        *int64  `json:"age_ms"`
	CoveringItem *string `json:"covering_item"`
}

type disabledTestsPayload struct {
	Entries []disabledTestEntry `json:"entries"`
}

var testIdentifierBoundaryRe = regexp.MustCompile(`[A-Za-z0-9_./-]`)

func readDisabledTests(ctx context.Context, r *store.Reader, root string, now time.Time) []disabledTestEntry {
	if root == "" {
		return []disabledTestEntry{}
	}
	return buildDisabledTests(ctx, root, now, readOpenItemsForCoverage(ctx, r))
}

// buildDisabledTests resolves the disabled-test list and its git history outside any
// SQLite ReadTx, matching selectors against openItems read beforehand.
func buildDisabledTests(ctx context.Context, root string, now time.Time, openItems []openCoverageItem) []disabledTestEntry {
	entries := []disabledTestEntry{}
	if root == "" {
		return entries
	}
	list, relPath, hasHead := loadDisabledListForView(ctx, root)
	if len(list.Disabled) == 0 {
		return entries
	}
	var listedTimes map[string]time.Time
	if hasHead && relPath != "" {
		listedTimes = readDisabledListedTimes(ctx, root, relPath, list.Disabled)
	}
	for _, e := range list.Disabled {
		out := disabledTestEntry{
			Selector:  e.Selector,
			Source:    e.Source,
			FailedOn:  e.FailedOn,
			FirstLine: e.FirstLine,
		}
		if t, ok := listedTimes[e.Selector]; ok {
			formatted := t.UTC().Format(time.RFC3339)
			out.ListedAt = &formatted
			age := now.Sub(t).Milliseconds()
			if age < 0 {
				age = 0
			}
			out.AgeMS = &age
		}
		if itemID := findCoveringOpenItem(openItems, e.Selector); itemID != "" {
			out.CoveringItem = &itemID
		}
		entries = append(entries, out)
	}
	return entries
}

func loadDisabledListForView(ctx context.Context, root string) (disabledtests.List, string, bool) {
	headCmd := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--verify", "--quiet", "HEAD")
	if out, err := headCmd.Output(); err == nil && strings.TrimSpace(string(out)) != "" {
		relPath := (settings.Settings{}).DisabledTestsPath()
		if tomlBytes, terr := exec.CommandContext(ctx, "git", "-C", root, "show", "HEAD:.tillr.toml").Output(); terr == nil {
			if tmpDir, derr := os.MkdirTemp("", "tillr-view-cfg-"); derr == nil {
				if os.WriteFile(filepath.Join(tmpDir, ".tillr.toml"), tomlBytes, 0o644) == nil {
					if cfg, rerr := settings.Read(tmpDir); rerr == nil {
						relPath = cfg.DisabledTestsPath()
					}
				}
				_ = os.RemoveAll(tmpDir)
			}
		}
		blob, berr := exec.CommandContext(ctx, "git", "-C", root, "show", "HEAD:"+filepath.ToSlash(relPath)).Output()
		if berr != nil {
			return disabledtests.List{}, filepath.ToSlash(relPath), true
		}
		list, perr := disabledtests.Parse(blob)
		if perr != nil {
			return disabledtests.List{}, filepath.ToSlash(relPath), true
		}
		return list, filepath.ToSlash(relPath), true
	}

	cfg, err := settings.Read(root)
	if err != nil {
		return disabledtests.List{}, "", false
	}
	relPath := filepath.ToSlash(cfg.DisabledTestsPath())
	list, err := disabledtests.Load(filepath.Join(root, filepath.FromSlash(relPath)))
	if err != nil {
		return disabledtests.List{}, relPath, false
	}
	return list, relPath, false
}

func readDisabledListedTimes(ctx context.Context, root, relPath string, current []disabledtests.Entry) map[string]time.Time {
	out := make(map[string]time.Time, len(current))
	remaining := make(map[string]bool, len(current))
	for _, e := range current {
		remaining[e.Selector] = true
	}
	if len(remaining) == 0 {
		return out
	}
	cmd := exec.CommandContext(ctx, "git", "-C", root, "log", "--format=%H\t%cI", "HEAD", "--", relPath)
	raw, err := cmd.Output()
	if err != nil {
		return out
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	prevTimes := make(map[string]time.Time, len(remaining))
	for _, line := range lines {
		if len(remaining) == 0 {
			break
		}
		parts := strings.SplitN(strings.TrimSpace(line), "\t", 2)
		if len(parts) != 2 {
			continue
		}
		sha := parts[0]
		ct, perr := time.Parse(time.RFC3339, parts[1])
		if perr != nil {
			continue
		}
		blob, berr := exec.CommandContext(ctx, "git", "-C", root, "show", sha+":"+relPath).Output()
		present := make(map[string]bool)
		if berr == nil {
			if list, lerr := disabledtests.Parse(blob); lerr == nil {
				for _, e := range list.Disabled {
					present[e.Selector] = true
				}
			}
		}
		for sel := range remaining {
			if !present[sel] {
				if prev, ok := prevTimes[sel]; ok {
					out[sel] = prev
				}
				delete(remaining, sel)
			} else {
				prevTimes[sel] = ct
			}
		}
	}
	for sel := range remaining {
		if prev, ok := prevTimes[sel]; ok {
			out[sel] = prev
		}
	}
	return out
}

type openCoverageItem struct {
	id           string
	title        string
	prose        string
	criteria     []string
	requestWords string
}

func readOpenItemsForCoverage(ctx context.Context, r *store.Reader) []openCoverageItem {
	if r == nil {
		return nil
	}
	rows, err := r.Query(`SELECT item_id, title, state, COALESCE(prose, '') FROM items WHERE state NOT IN ('not-started', 'done', 'landed', 'closed', 'resolved-elsewhere') ORDER BY rank, item_id`)
	if isMissingColumn(err) {
		rows, err = r.Query(`SELECT item_id, title, state, '' FROM items WHERE state NOT IN ('not-started', 'done', 'landed', 'closed', 'resolved-elsewhere') ORDER BY item_id`)
	}
	if err != nil {
		return nil
	}
	defer rows.Close()
	var items []openCoverageItem
	for rows.Next() {
		var id, title, state, prose string
		if err := rows.Scan(&id, &title, &state, &prose); err != nil {
			continue
		}
		if state == "not-started" || state == "done" || waitingTerminal(state) {
			continue
		}
		items = append(items, openCoverageItem{id: id, title: title, prose: prose})
	}
	if len(items) == 0 {
		return nil
	}
	critByItem := make(map[string][]string)
	ids := make([]any, len(items))
	marks := make([]string, len(items))
	for i := range items {
		ids[i] = items[i].id
		marks[i] = "?"
	}
	if crows, err := r.Query(`SELECT item_id, text FROM item_criteria WHERE item_id IN (`+strings.Join(marks, ",")+`) ORDER BY item_id, `+itemmeta.CriterionOrderSQL("criterion_id"), ids...); err == nil {
		for crows.Next() {
			var id, text string
			if crows.Scan(&id, &text) == nil {
				critByItem[id] = append(critByItem[id], text)
			}
		}
		crows.Close()
	}
	for i := range items {
		items[i].criteria = critByItem[items[i].id]
		if words, err := requestmeta.Words(r, items[i].id); err == nil {
			items[i].requestWords = string(words)
		}
	}
	_ = ctx
	return items
}

func findCoveringOpenItem(items []openCoverageItem, selector string) string {
	g, isGo := disabledtests.ParseGoSelector(selector)
	for _, it := range items {
		if itemMentionsSelector(it, selector) {
			return it.id
		}
		if isGo {
			if itemTargetsGoTestRepair(it, g.Test) || (g.IsSubtest() && itemTargetsGoTestRepair(it, g.Top())) {
				return it.id
			}
		} else if strings.HasPrefix(it.id, "flaky-") || strings.HasPrefix(it.id, "fixer-main-") {
			if itemMentionsWholeCheck(it, selector) {
				return it.id
			}
		}
	}
	return ""
}

func itemMentionsSelector(it openCoverageItem, selector string) bool {
	if strings.Contains(it.title, selector) || strings.Contains(it.prose, selector) || strings.Contains(it.requestWords, selector) {
		return true
	}
	for _, c := range it.criteria {
		if strings.Contains(c, selector) {
			return true
		}
	}
	return false
}

func itemMentionsWholeCheck(it openCoverageItem, checkID string) bool {
	if it.id == "flaky-"+checkID || strings.HasPrefix(it.id, "flaky-"+checkID+"-") {
		return true
	}
	return itemMentionsSelector(it, checkID)
}

func itemTargetsGoTestRepair(it openCoverageItem, testName string) bool {
	if testName == "" {
		return false
	}
	inTitle := containsBoundedIdentifier(it.title, testName)
	inProse := containsBoundedIdentifier(it.prose, testName)
	inWords := containsBoundedIdentifier(it.requestWords, testName)
	inCriteria := false
	for _, c := range it.criteria {
		if containsBoundedIdentifier(c, testName) {
			inCriteria = true
			if textHasFixIntent(c) {
				return true
			}
		}
	}
	if !inTitle && !inProse && !inWords && !inCriteria {
		return false
	}
	if inTitle && textHasFixIntent(it.title) {
		return true
	}
	if inProse && textHasFixIntent(it.prose) {
		return true
	}
	if inWords && textHasFixIntent(it.requestWords) {
		return true
	}
	return false
}

func containsBoundedIdentifier(text, ident string) bool {
	if text == "" || ident == "" {
		return false
	}
	start := 0
	for {
		idx := strings.Index(text[start:], ident)
		if idx < 0 {
			return false
		}
		abs := start + idx
		leftOK := abs == 0 || !testIdentifierBoundaryRe.MatchString(text[abs-1:abs])
		rightPos := abs + len(ident)
		rightOK := rightPos >= len(text) || !testIdentifierBoundaryRe.MatchString(text[rightPos:rightPos+1])
		if leftOK && rightOK {
			return true
		}
		start = abs + len(ident)
	}
}

func textHasFixIntent(text string) bool {
	lower := strings.ToLower(text)
	for _, kw := range []string{"fix", "repair", "re-enable", "reenable", "flak", "broken", "disabled test"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func (s *server) disabledTestsRead(r *store.Reader, req *http.Request) (any, *apiFailure) {
	return readOpenItemsForCoverage(req.Context(), r), nil
}

func (s *server) disabledTestsPost(raw any, req *http.Request) (any, *apiFailure) {
	openItems, _ := raw.([]openCoverageItem)
	entries := buildDisabledTests(req.Context(), s.root, s.clock().UTC(), openItems)
	return disabledTestsPayload{Entries: entries}, nil
}
