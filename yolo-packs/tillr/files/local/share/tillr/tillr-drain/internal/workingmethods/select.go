package workingmethods

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// MaxBriefMethodsBytes caps the rendered ### Recorded working methods subsection in {{METHOD}} (D-WM3).
const MaxBriefMethodsBytes = 2048

// StageContext holds the item/run attributes used by SelectForStage.
type StageContext struct {
	ItemID         string
	RunID          string
	EffectiveFence []string
	TaskPaths      []string
	SiblingItemIDs map[string]bool
	ReportSources  map[string]map[string]bool
	ContestedKeys  map[string]bool
	// Quote formats untrusted recipe text as a blockquote; the drain passes quoteBriefLines.
	Quote func(string) string
}

// SelectResult is the output of SelectForStage.
type SelectResult struct {
	Rendered      string
	FullDelivered []Method
	OverBudget    bool
	OverflowKeys  []string
}

var taskPathPattern = regexp.MustCompile(`(?:^|[\s` + "`" + `"'(\[])([a-zA-Z0-9._-]+(?:/[a-zA-Z0-9._-]+)+)`)

// ExtractTaskPaths extracts repo-relative path-like tokens from request title/words.
func ExtractTaskPaths(texts ...string) []string {
	seen := map[string]bool{}
	var out []string
	for _, t := range texts {
		for _, m := range taskPathPattern.FindAllStringSubmatch(t, -1) {
			p := filepath.ToSlash(filepath.Clean(m[1]))
			if p == "." || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "..") {
				continue
			}
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	sort.Strings(out)
	return out
}

// SelectForStage selects, orders, and renders active/pinned working methods within MaxBriefMethodsBytes (D-WM3, §4).
func SelectForStage(methods []Method, pinnedKeys map[string]bool, ctx StageContext, scope string) SelectResult {
	if scope == "" {
		scope = settings.BriefScopeAll
	}
	ctxPaths := make([]string, 0, len(ctx.EffectiveFence)+len(ctx.TaskPaths))
	ctxPaths = append(ctxPaths, ctx.EffectiveFence...)
	ctxPaths = append(ctxPaths, ctx.TaskPaths...)

	type candidate struct {
		m      Method
		pinned bool
		tier   int
	}
	var selected []candidate
	for _, m := range methods {
		if m.State == item.WorkingMethodStateRetired {
			continue
		}
		pinned := pinnedKeys[m.MethodKey]
		if !pinned && m.State != item.WorkingMethodStateActive {
			continue
		}
		if !pinned {
			switch scope {
			case settings.BriefScopeObstacleOnly:
				continue
			case settings.BriefScopeSameParent:
				sameParent := false
				for src := range ctx.ReportSources[m.MethodKey] {
					if ctx.SiblingItemIDs[src] {
						sameParent = true
						break
					}
				}
				trackedMatch := m.Origin == item.WorkingMethodOriginTracked && (len(m.Paths) == 0 || pathsOverlap(m.Paths, ctxPaths))
				if !sameParent && !trackedMatch {
					continue
				}
			default: // "all"
				if len(m.Paths) > 0 && !pathsOverlap(m.Paths, ctxPaths) {
					continue
				}
			}
		}
		tier := methodTier(m, pinned)
		selected = append(selected, candidate{m: m, pinned: pinned, tier: tier})
	}
	if len(selected) == 0 {
		return SelectResult{}
	}
	sort.SliceStable(selected, func(i, j int) bool {
		if selected[i].tier != selected[j].tier {
			return selected[i].tier < selected[j].tier
		}
		return selected[i].m.MethodKey < selected[j].m.MethodKey
	})

	const header = "### Recorded working methods\n\n"
	var b strings.Builder
	b.WriteString(header)
	var full []Method
	var overflow []Method
	for i, c := range selected {
		contested := c.m.Origin == item.WorkingMethodOriginTracked && ctx.ContestedKeys[c.m.MethodKey]
		block := renderBriefMethod(c.m, c.pinned, contested, ctx.Quote)
		if i > 0 && b.Len()+len(block) > MaxBriefMethodsBytes {
			for _, rem := range selected[i:] {
				overflow = append(overflow, rem.m)
			}
			break
		}
		if i == 0 && b.Len()+len(block) > MaxBriefMethodsBytes {
			overflow = append(overflow, c.m)
			for _, rem := range selected[i+1:] {
				overflow = append(overflow, rem.m)
			}
			break
		}
		b.WriteString(block)
		full = append(full, c.m)
	}
	var overflowKeys []string
	if len(overflow) > 0 {
		if b.Len()+len("\nAdditional matching methods (summarized):\n") <= MaxBriefMethodsBytes {
			b.WriteString("\nAdditional matching methods (summarized):\n")
		}
		for _, m := range overflow {
			overflowKeys = append(overflowKeys, m.MethodKey)
			suffix := ""
			if m.Origin == item.WorkingMethodOriginTracked && ctx.ContestedKeys[m.MethodKey] {
				suffix = " [contested]"
			}
			line := fmt.Sprintf("- `%s`: %s%s\n", m.MethodKey, m.Summary, suffix)
			if b.Len()+len(line) <= MaxBriefMethodsBytes {
				b.WriteString(line)
			}
		}
	}
	return SelectResult{
		Rendered:      "\n\n" + strings.TrimRight(b.String(), "\n"),
		FullDelivered: full,
		OverBudget:    len(overflow) > 0,
		OverflowKeys:  overflowKeys,
	}
}

func methodTier(m Method, pinned bool) int {
	if pinned {
		return 0
	}
	if m.Origin == item.WorkingMethodOriginTracked {
		if len(m.Paths) > 0 {
			return 1
		}
		return 2
	}
	if len(m.Paths) > 0 {
		return 3
	}
	return 4
}

func renderBriefMethod(m Method, pinned, contested bool, quote func(string) string) string {
	if quote == nil {
		quote = quoteLines
	}
	var b strings.Builder
	switch {
	case pinned && contested:
		fmt.Fprintf(&b, "- **`%s`** (pinned from obstacle answer; **contested**: a prior informed run still failed with this tracked method) — %s\n", m.MethodKey, m.Summary)
	case pinned:
		fmt.Fprintf(&b, "- **`%s`** (pinned from obstacle answer) — %s\n", m.MethodKey, m.Summary)
	case contested:
		fmt.Fprintf(&b, "- **`%s`** (**contested**: a prior informed run still failed with this tracked method) — %s\n", m.MethodKey, m.Summary)
	default:
		fmt.Fprintf(&b, "- **`%s`** — %s\n", m.MethodKey, m.Summary)
	}
	fmt.Fprintf(&b, "  Commands: %s\n", joinInlineCode(m.Commands))
	if m.Symptom != "" {
		fmt.Fprintf(&b, "  Symptom: `%s`\n", m.Symptom)
	}
	b.WriteString("  Recipe:\n")
	b.WriteString(quote(m.Recipe))
	b.WriteString("\n")
	return b.String()
}

func joinInlineCode(items []string) string {
	out := make([]string, len(items))
	for i, s := range items {
		out[i] = "`" + s + "`"
	}
	return strings.Join(out, ", ")
}

// quoteLines formats untrusted recipe text as a Markdown blockquote so embedded
// headings or template braces cannot alter brief structure.
func quoteLines(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.Trim(s, "\n")
	if s == "" {
		return "> (empty)"
	}
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if line == "" {
			lines[i] = ">"
		} else {
			lines[i] = "> " + line
		}
	}
	return strings.Join(lines, "\n")
}

// RecordBriefDeliveries records staged-brief deliveries for every full recipe rendered and
// emits drain.working-methods-over-budget when overflow summarization occurred.
func RecordBriefDeliveries(ctx context.Context, dbPath, runID, itemID string, res SelectResult, at time.Time) error {
	if dbPath == "" || (len(res.FullDelivered) == 0 && !res.OverBudget) {
		return nil
	}
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		return err
	}
	defer s.Close()
	now := at.UTC()
	nowMS := now.UnixMilli()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, m := range res.FullDelivered {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO working_method_deliveries (run_id, item_id, method_key, content_hash, delivery_kind, delivered_at) VALUES (?,?,?,?,?,?)`,
				runID, itemID, m.MethodKey, m.ContentHash, "staged-brief", nowMS); err != nil {
				return err
			}
		}
		if res.OverBudget {
			payload, _ := json.Marshal(map[string]any{
				"item_id":       itemID,
				"run_id":        runID,
				"full_count":    len(res.FullDelivered),
				"overflow_keys": res.OverflowKeys,
				"budget_bytes":  MaxBriefMethodsBytes,
			})
			var objID *string
			if itemID != "" {
				objID = &itemID
			}
			if _, err := tx.Append(event.Event{
				Kind:       WorkingMethodsOverBudgetKind,
				ObjectType: "item",
				ObjectID:   objID,
				Payload:    payload,
				At:         now,
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

// StageMethodText loads active and pinned methods from dbPath, selects for ctx, and returns
// the rendered suffix for {{METHOD}} alongside the SelectResult.
func StageMethodText(ctx context.Context, dbPath string, ctxStage StageContext, scope string) (string, SelectResult, error) {
	if dbPath == "" {
		return "", SelectResult{}, nil
	}
	s, err := store.Open(ctx, dbPath, false)
	if err != nil {
		return "", SelectResult{}, err
	}
	defer s.Close()
	var methods []Method
	var pinned map[string]bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var rErr error
		methods, rErr = ListMethods(r, "")
		if rErr != nil {
			return rErr
		}
		pinned, rErr = PinnedKeysForItem(r, ctxStage.ItemID)
		if rErr != nil {
			return rErr
		}
		ctxStage.ContestedKeys, rErr = LoadContestedMethodKeys(r)
		if rErr != nil {
			return rErr
		}
		if scope == settings.BriefScopeSameParent {
			ctxStage.SiblingItemIDs, rErr = LoadSiblingItemIDs(r, ctxStage.ItemID)
			if rErr != nil {
				return rErr
			}
			ctxStage.ReportSources, rErr = LoadMethodReportSources(r)
			if rErr != nil {
				return rErr
			}
		}
		return nil
	})
	if err != nil {
		return "", SelectResult{}, err
	}
	res := SelectForStage(methods, pinned, ctxStage, scope)
	return res.Rendered, res, nil
}
