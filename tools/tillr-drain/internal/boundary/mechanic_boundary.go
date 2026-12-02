package boundary

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/pelletier/go-toml/v2"
)

const DisabledTestsPath = "tools/gate/disabled-tests.json"

// MechanicBoundaryRequest carries the inputs needed to enforce SeatMechanic
// candidate prohibitions before a candidate enters tillr-gate.
type MechanicBoundaryRequest struct {
	Seat      string
	ItemID    string
	StorePath string
	Worktree  string
	BaseSHA   string
	HeadSHA   string
	Git       func(ctx context.Context, dir string, args ...string) (string, error)
	BlobAt    func(ctx context.Context, worktree, rev, path string) ([]byte, error)
}

type disabledTestsDoc struct {
	Version  int `json:"version"`
	Disabled []struct {
		Selector string `json:"selector"`
	} `json:"disabled"`
}

var (
	oqIDPattern       = regexp.MustCompile(`\bOQ-[A-Za-z0-9_-]+\b`)
	budgetValueRe     = regexp.MustCompile(`\b(budget_ms|tsSizeRefuseLines)\b\s*[:=]\s*([0-9]+)`)
	testSkipDirective = regexp.MustCompile(`(?:\bt\.Skip(?:f|Now)?|\bb\.Skip(?:f|Now)?|\btb\.Skip(?:f|Now)?|\btest\.skip|\bit\.skip|\bdescribe\.skip|\bpytest\.skip)\s*\(|@pytest\.mark\.skip\b|@unittest\.skip\b`)
)

// MechanicBoundaryViolation checks a candidate produced on SeatMechanic against
// the mechanical prohibitions of D-MC7. Non-mechanic seats return ("", nil).
func MechanicBoundaryViolation(ctx context.Context, req MechanicBoundaryRequest) (string, error) {
	seat := req.Seat
	if seat == "" && req.ItemID != "" && req.StorePath != "" {
		if r, err := store.OpenRead(ctx, req.StorePath); err == nil {
			_ = r.ReadTx(ctx, func(rd *store.Reader) error {
				_ = rd.QueryRow(`SELECT COALESCE(seat, '') FROM items WHERE item_id = ?`, req.ItemID).Scan(&seat)
				return nil
			})
			_ = r.Close()
		}
	}
	if seat != item.SeatMechanic {
		return "", nil
	}
	req.Seat = seat
	git := req.Git
	if git == nil {
		git = BoundaryGit
	}
	blobAt := req.BlobAt
	if blobAt == nil {
		blobAt = func(ctx context.Context, worktree, rev, path string) ([]byte, error) {
			out, err := git(ctx, worktree, "show", rev+":"+path)
			if err != nil {
				return nil, err
			}
			return []byte(out), nil
		}
	}

	raw, err := git(ctx, req.Worktree, "diff", "--no-renames", "--name-status", "-z", req.BaseSHA, req.HeadSHA, "--")
	if err != nil {
		return "", err
	}
	entries := strings.Split(raw, "\x00")
	for i := 0; i+1 < len(entries); i += 2 {
		status := entries[i]
		path := filepath.ToSlash(entries[i+1])
		if path == "" {
			continue
		}

		if path == DisabledTestsPath {
			if status == "D" {
				return fmt.Sprintf("mechanic boundary: cannot delete %s", DisabledTestsPath), nil
			}
			baseBytes, err := blobAt(ctx, req.Worktree, req.BaseSHA, path)
			if err != nil {
				return "", fmt.Errorf("reading base %s: %w", path, err)
			}
			headBytes, err := blobAt(ctx, req.Worktree, req.HeadSHA, path)
			if err != nil {
				return "", fmt.Errorf("reading head %s: %w", path, err)
			}
			if reason := checkDisabledTestsEdit(baseBytes, headBytes); reason != "" {
				return reason, nil
			}
			continue
		}

		if path == "tools/gate" || strings.HasPrefix(path, "tools/gate/") {
			return fmt.Sprintf("mechanic boundary: %s is under tools/gate/** and cannot be modified by seat %q (only selector removals in %s are permitted)", path, req.Seat, DisabledTestsPath), nil
		}

		if path == ".tillr.toml" {
			if status == "D" {
				return "mechanic boundary: cannot delete .tillr.toml", nil
			}
			baseBytes, err := blobAt(ctx, req.Worktree, req.BaseSHA, path)
			if err != nil {
				return "", fmt.Errorf("reading base %s: %w", path, err)
			}
			headBytes, err := blobAt(ctx, req.Worktree, req.HeadSHA, path)
			if err != nil {
				return "", fmt.Errorf("reading head %s: %w", path, err)
			}
			if reason := checkTillrTomlEdit(baseBytes, headBytes); reason != "" {
				return reason, nil
			}
		}

		if strings.HasPrefix(path, "docs/") && strings.HasSuffix(path, ".md") {
			var baseBytes, headBytes []byte
			if status != "A" {
				baseBytes, err = blobAt(ctx, req.Worktree, req.BaseSHA, path)
				if err != nil {
					return "", fmt.Errorf("reading base %s: %w", path, err)
				}
			}
			if status != "D" {
				headBytes, err = blobAt(ctx, req.Worktree, req.HeadSHA, path)
				if err != nil {
					return "", fmt.Errorf("reading head %s: %w", path, err)
				}
			}
			if reason := checkDocsRulingEdit(path, baseBytes, headBytes); reason != "" {
				return reason, nil
			}
		}
	}

	diffOut, err := git(ctx, req.Worktree, "diff", "--no-renames", "-U0", req.BaseSHA, req.HeadSHA, "--")
	if err != nil {
		return "", err
	}
	if reason := checkAddedSkipsAndBudgets(diffOut); reason != "" {
		return reason, nil
	}
	return "", nil
}

func checkDisabledTestsEdit(baseBytes, headBytes []byte) string {
	var baseDoc, headDoc disabledTestsDoc
	if err := json.Unmarshal(baseBytes, &baseDoc); err != nil {
		return fmt.Sprintf("mechanic boundary: invalid base %s: %v", DisabledTestsPath, err)
	}
	if err := json.Unmarshal(headBytes, &headDoc); err != nil {
		return fmt.Sprintf("mechanic boundary: invalid JSON in %s: %v", DisabledTestsPath, err)
	}
	if headDoc.Version != baseDoc.Version {
		return fmt.Sprintf("mechanic boundary: cannot change version in %s", DisabledTestsPath)
	}
	allowed := make(map[string]bool, len(baseDoc.Disabled))
	for _, entry := range baseDoc.Disabled {
		allowed[entry.Selector] = true
	}
	for _, entry := range headDoc.Disabled {
		if !allowed[entry.Selector] {
			return fmt.Sprintf("mechanic boundary: cannot add selector %q to %s (only removing repaired selectors is permitted)", entry.Selector, DisabledTestsPath)
		}
	}
	return ""
}

func checkTillrTomlEdit(baseBytes, headBytes []byte) string {
	var baseMap, headMap map[string]any
	if err := toml.Unmarshal(baseBytes, &baseMap); err != nil {
		return fmt.Sprintf("mechanic boundary: invalid base .tillr.toml: %v", err)
	}
	if err := toml.Unmarshal(headBytes, &headMap); err != nil {
		return fmt.Sprintf("mechanic boundary: invalid .tillr.toml: %v", err)
	}
	for _, section := range []string{"gate", "candidate_size", "review"} {
		if !reflect.DeepEqual(baseMap[section], headMap[section]) {
			return fmt.Sprintf("mechanic boundary: cannot edit [%s] in .tillr.toml", section)
		}
	}
	return ""
}

func checkDocsRulingEdit(path string, baseBytes, headBytes []byte) string {
	baseOwnerRows := extractOwnerLedgerRows(string(baseBytes))
	headOwnerRows := extractOwnerLedgerRows(string(headBytes))
	if !stringMultisetContainsAll(headOwnerRows, baseOwnerRows) {
		return fmt.Sprintf("mechanic boundary: cannot edit or delete existing owner rows in Decision Ledger (%s)", path)
	}

	baseAnswers := extractOQAnswers(string(baseBytes))
	headAnswers := extractOQAnswers(string(headBytes))
	for id, baseAns := range baseAnswers {
		headAns, ok := headAnswers[id]
		if !ok || headAns != baseAns {
			return fmt.Sprintf("mechanic boundary: cannot edit Answer: block under %s (%s)", id, path)
		}
	}
	for id, headAns := range headAnswers {
		if _, ok := baseAnswers[id]; !ok && headAns != "" {
			return fmt.Sprintf("mechanic boundary: cannot add Answer: block under %s (%s)", id, path)
		}
	}
	return ""
}

func extractOwnerLedgerRows(md string) []string {
	var rows []string
	inLedger := false
	for _, line := range strings.Split(md, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") || strings.HasPrefix(trimmed, "### ") {
			inLedger = strings.Contains(strings.ToLower(trimmed), "decision ledger")
			continue
		}
		if !inLedger {
			continue
		}
		if !strings.HasPrefix(trimmed, "|") {
			continue
		}
		if isTableSeparator(trimmed) {
			continue
		}
		if isOwnerLedgerRow(trimmed) {
			rows = append(rows, trimmed)
		}
	}
	return rows
}

func isTableSeparator(row string) bool {
	cells := strings.Split(strings.Trim(row, "|"), "|")
	if len(cells) == 0 {
		return false
	}
	for _, c := range cells {
		c = strings.TrimSpace(c)
		c = strings.Trim(c, ":- ")
		if c != "" {
			return false
		}
	}
	return true
}

func isOwnerLedgerRow(row string) bool {
	low := strings.ToLower(row)
	if strings.Contains(low, "**owner ruling:**") {
		return true
	}
	cells := strings.Split(strings.Trim(low, "|"), "|")
	for _, c := range cells {
		c = strings.TrimSpace(c)
		if c == "owner" || strings.HasSuffix(c, ", owner") || strings.HasPrefix(c, "owner,") || strings.Contains(c, ", owner,") {
			return true
		}
	}
	return false
}

func stringMultisetContainsAll(superset, subset []string) bool {
	counts := make(map[string]int, len(superset))
	for _, s := range superset {
		counts[s]++
	}
	for _, s := range subset {
		if counts[s] <= 0 {
			return false
		}
		counts[s]--
	}
	return true
}

func extractOQAnswers(md string) map[string]string {
	out := map[string]string{}
	curOQ := ""
	inAnswer := false
	var buf []string
	flush := func() {
		if curOQ != "" && inAnswer {
			out[curOQ] = strings.TrimSpace(strings.Join(buf, "\n"))
		}
		inAnswer = false
		buf = nil
	}

	for _, line := range strings.Split(md, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") || trimmed == "---" {
			flush()
			curOQ = ""
			continue
		}
		if m := oqIDPattern.FindString(trimmed); m != "" && (strings.Contains(trimmed, "**"+m) || strings.HasPrefix(trimmed, "### ") || strings.Contains(trimmed, "vantage: question")) {
			flush()
			curOQ = m
			continue
		}
		if curOQ == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "**Answer:**") || strings.HasPrefix(trimmed, "Answer:") {
			inAnswer = true
			buf = append(buf, trimmed)
			continue
		}
		if inAnswer {
			if strings.HasPrefix(trimmed, "<!--") || strings.HasPrefix(trimmed, "### ") {
				flush()
				continue
			}
			buf = append(buf, trimmed)
		}
	}
	flush()
	return out
}

func checkAddedSkipsAndBudgets(diff string) string {
	curFile := ""
	removedBudgets := map[string]int64{}
	for _, line := range strings.Split(diff, "\n") {
		if strings.HasPrefix(line, "+++ b/") {
			curFile = strings.TrimPrefix(line, "+++ b/")
			removedBudgets = map[string]int64{}
			continue
		}
		if strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "@@") {
			if strings.HasPrefix(line, "@@") {
				removedBudgets = map[string]int64{}
			}
			continue
		}
		if strings.HasPrefix(line, "-") {
			body := line[1:]
			for _, m := range budgetValueRe.FindAllStringSubmatch(body, -1) {
				if v, err := strconv.ParseInt(m[2], 10, 64); err == nil {
					if prev, ok := removedBudgets[m[1]]; !ok || v > prev {
						removedBudgets[m[1]] = v
					}
				}
			}
			continue
		}
		if !strings.HasPrefix(line, "+") {
			continue
		}
		body := line[1:]
		if testSkipDirective.MatchString(body) {
			return fmt.Sprintf("mechanic boundary: cannot add test-skip directive in %s", curFile)
		}
		for _, m := range budgetValueRe.FindAllStringSubmatch(body, -1) {
			if v, err := strconv.ParseInt(m[2], 10, 64); err == nil {
				if prev, ok := removedBudgets[m[1]]; ok && v > prev {
					return fmt.Sprintf("mechanic boundary: cannot increase %s (%d -> %d) in %s", m[1], prev, v, curFile)
				}
			}
		}
	}
	return ""
}
