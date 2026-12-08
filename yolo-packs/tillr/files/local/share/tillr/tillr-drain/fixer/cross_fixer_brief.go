package fixer

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

const (
	// CrossFixerMaxEntries is the maximum number of earlier overlapping fixers
	// projected into {{FACTS}} (D-TFS4).
	CrossFixerMaxEntries = 5
	// CrossFixerEntryMaxBytes is the per-entry byte cap (D-TFS4).
	CrossFixerEntryMaxBytes = 500
	// CrossFixerSectionMaxBytes is the total byte cap for the cross-fixer section (D-TFS4).
	CrossFixerSectionMaxBytes = 2500
	// CrossFixerDefaultWindow is the lookback window when refs/tillr/green is
	// unavailable or has advanced past the current fixer's filing (D-TFS4).
	CrossFixerDefaultWindow = 24 * time.Hour

	crossFixerSectionHeader = "Earlier fixers on this check or package:\n"
)

// CrossFixerQuery describes the current trunk fixer whose {{FACTS}} brief is
// being prepared.
type CrossFixerQuery struct {
	Root         string
	ItemID       string
	CriteriaText string
	AllowedPaths []string
	Checks       []string
	Now          time.Time
}

// CrossFixerEntry is a structured summary of one earlier overlapping trunk fixer.
type CrossFixerEntry struct {
	ItemID           string
	State            string
	UpdatedAt        int64
	LandedSHA        string
	CommitSubject    string
	ChangedPaths     []string
	PathsUnavailable bool
	ProvedSHA        string
	Reason           string
	Selectors        []string
	RefusalSummary   string
	ObstacleSummary  string
}

type crossFixerCandidate struct {
	itemID          string
	state           string
	updatedAt       int64
	allowedPathsRaw string
	waitingOn       string
	closeReason     string
	lifecycleReason string
	resolvesVia     string
	criteriaText    string
	checks          []string
	packages        map[string]bool
	allowedPaths    []string
	landedSHA       string
	provedSHA       string
	refusalSummary  string
	obstacleSummary string
}

// QueryCrossFixerEntries queries SQLite (read-only) for up to 5 recent
// overlapping trunk fixers within the green-proof / 24h window.
func QueryCrossFixerEntries(ctx context.Context, r *store.Reader, q CrossFixerQuery) ([]CrossFixerEntry, error) {
	if r == nil || q.ItemID == "" {
		return nil, nil
	}
	now := q.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}

	curCriteria := q.CriteriaText
	curAllowed := append([]string(nil), q.AllowedPaths...)
	if curCriteria == "" || len(curAllowed) == 0 {
		var dbCriteria, dbAllowedRaw string
		err := r.QueryRow(
			`SELECT COALESCE(i.allowed_paths, ''), COALESCE(c.text, '')
			 FROM items i
			 LEFT JOIN item_criteria c ON i.item_id = c.item_id AND c.criterion_id = 'trunk-green'
			 WHERE i.item_id = ?`,
			q.ItemID,
		).Scan(&dbAllowedRaw, &dbCriteria)
		if err == nil {
			if curCriteria == "" {
				curCriteria = dbCriteria
			}
			if len(curAllowed) == 0 {
				curAllowed = parseAllowedPathsJSON(dbAllowedRaw)
			}
		}
	}

	curChecks := mergeUniqueStrings(q.Checks, FixerNamedChecksAndSelectors(curCriteria))
	if extraChecks, err := queryFixerLogChecks(r, q.ItemID); err == nil {
		curChecks = mergeUniqueStrings(curChecks, extraChecks)
	}
	curPackages := packageSetFromChecks(curChecks)

	filingMS, err := queryFixerFilingMS(r, q.ItemID)
	if err != nil {
		return nil, err
	}

	rows, err := r.Query(
		`SELECT i.item_id, i.state, i.updated_at, COALESCE(i.allowed_paths, ''),
		        COALESCE(i.waiting_on, ''), COALESCE(i.close_reason, ''),
		        COALESCE(i.lifecycle_reason, ''), COALESCE(i.resolves_via, ''),
		        COALESCE(c.text, '')
		 FROM items i
		 LEFT JOIN item_criteria c ON i.item_id = c.item_id AND c.criterion_id = 'trunk-green'
		 WHERE (i.item_id LIKE 'fixer-main-%' OR i.item_id LIKE 'repair-disabled-%')
		   AND i.item_id != ?
		 ORDER BY i.updated_at DESC, i.item_id DESC`,
		q.ItemID,
	)
	if err != nil {
		return nil, err
	}
	var candidates []crossFixerCandidate
	for rows.Next() {
		var c crossFixerCandidate
		if sErr := rows.Scan(
			&c.itemID, &c.state, &c.updatedAt, &c.allowedPathsRaw,
			&c.waitingOn, &c.closeReason, &c.lifecycleReason, &c.resolvesVia,
			&c.criteriaText,
		); sErr != nil {
			rows.Close()
			return nil, sErr
		}
		c.allowedPaths = parseAllowedPathsJSON(c.allowedPathsRaw)
		c.checks = FixerNamedChecksAndSelectors(c.criteriaText)
		c.packages = packageSetFromChecks(c.checks)
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	// Determine window start: green commit timestamp at filing if refs/tillr/green
	// exists and has not advanced past filing, otherwise now - 24h.
	windowStartMS := now.Add(-CrossFixerDefaultWindow).UnixMilli()
	if q.Root != "" {
		if greenTime, ok := readRefCommitTime(ctx, q.Root, "refs/tillr/green"); ok {
			greenMS := greenTime.UnixMilli()
			if filingMS == 0 || greenMS <= filingMS {
				windowStartMS = greenMS
			}
		}
	}

	var matched []CrossFixerEntry
	for _, c := range candidates {
		if c.updatedAt < windowStartMS {
			continue
		}
		if extraChecks, err := queryFixerLogChecks(r, c.itemID); err == nil {
			c.checks = mergeUniqueStrings(c.checks, extraChecks)
			c.packages = packageSetFromChecks(c.checks)
		}
		if c.state == "landed" {
			_ = r.QueryRow(
				`SELECT COALESCE(trunk_after, '') FROM landings WHERE item_id = ? AND result = 'landed' ORDER BY event_seq DESC LIMIT 1`,
				c.itemID,
			).Scan(&c.landedSHA)
		}
		if c.state == StateResolvedElsewhere {
			var raw string
			if err := r.QueryRow(
				`SELECT payload FROM events WHERE kind = ? AND object_id = ? ORDER BY seq DESC LIMIT 1`,
				FixerProvedKind, c.itemID,
			).Scan(&raw); err == nil {
				var p struct {
					Green string `json:"green"`
				}
				if json.Unmarshal([]byte(raw), &p) == nil {
					c.provedSHA = p.Green
				}
			}
		}

		// Populate landed commit paths before overlap check so non-Go/unpinnable
		// fixers can match on landed commit paths as well as allowed_paths.
		var landedPaths []string
		var commitSubject string
		var pathsUnavailable bool
		if c.state == "landed" && c.landedSHA != "" {
			commitSubject, landedPaths, pathsUnavailable = readLandedCommitMeta(ctx, q.Root, c.landedSHA)
		}

		if !crossFixerOverlaps(q.Root, curChecks, curPackages, curAllowed, c, landedPaths) {
			continue
		}

		refusalSummary := queryLatestRefusalSummary(r, c.itemID)
		obstacleSummary := queryLatestObstacleSummary(r, c.itemID)

		reason := buildCrossFixerReason(c)
		matched = append(matched, CrossFixerEntry{
			ItemID:           c.itemID,
			State:            c.state,
			UpdatedAt:        c.updatedAt,
			LandedSHA:        c.landedSHA,
			CommitSubject:    commitSubject,
			ChangedPaths:     landedPaths,
			PathsUnavailable: pathsUnavailable,
			ProvedSHA:        c.provedSHA,
			Reason:           reason,
			Selectors:        c.checks,
			RefusalSummary:   refusalSummary,
			ObstacleSummary:  obstacleSummary,
		})
		if len(matched) >= CrossFixerMaxEntries {
			break
		}
	}
	return matched, nil
}

// FormatCrossFixerSection formats up to 5 earlier overlapping fixer entries
// with 500-byte per-entry and 2,500-byte total caps, omitting the section
// completely when entries is empty.
func FormatCrossFixerSection(entries []CrossFixerEntry) string {
	if len(entries) == 0 {
		return ""
	}
	if len(entries) > CrossFixerMaxEntries {
		entries = entries[:CrossFixerMaxEntries]
	}
	lines := make([]string, 0, len(entries))
	prefixes := make([]string, 0, len(entries))
	for _, e := range entries {
		prefix, full := formatCrossFixerEntry(e)
		if len(full) > CrossFixerEntryMaxBytes {
			full = truncateEntryPreservingPrefix(full, prefix, CrossFixerEntryMaxBytes)
		}
		prefixes = append(prefixes, prefix)
		lines = append(lines, full)
	}

	render := func(ls []string) string {
		if len(ls) == 0 {
			return ""
		}
		return crossFixerSectionHeader + strings.Join(ls, "\n")
	}

	// Enforce total 2,500-byte cap by truncating oldest entries first while
	// preserving ID, state, and SHA.
	for i := len(lines) - 1; i >= 0; i-- {
		section := render(lines)
		if len(section) <= CrossFixerSectionMaxBytes {
			return section
		}
		excess := len(section) - CrossFixerSectionMaxBytes
		target := len(lines[i]) - excess
		if target >= len(prefixes[i]) {
			lines[i] = truncateEntryPreservingPrefix(lines[i], prefixes[i], target)
		} else {
			lines = append(lines[:i], lines[i+1:]...)
			prefixes = append(prefixes[:i], prefixes[i+1:]...)
		}
	}
	section := render(lines)
	if len(section) > CrossFixerSectionMaxBytes {
		return truncateUTF8(section, CrossFixerSectionMaxBytes)
	}
	return section
}

// FormatNarrowReproSection prints the exact narrow reproduction command for each
// named go-test:<module>:<pkg>:<TestName> selector and explicitly forbids
// whole-module shard runs and broad -run patterns inside a fixer lane.
func FormatNarrowReproSection(checksAndSelectors []string) string {
	var cmds []string
	seen := map[string]bool{}
	for _, id := range checksAndSelectors {
		sel, ok := ParseGoTestSelector(id)
		if !ok {
			continue
		}
		cmd := fmt.Sprintf("go -C %s test %s -count=1 -run '^%s$'", sel.Module, sel.Pkg, sel.TestName)
		if !seen[cmd] {
			seen[cmd] = true
			cmds = append(cmds, cmd)
		}
	}
	var b strings.Builder
	if len(cmds) > 0 {
		b.WriteString("Narrow reproduction commands (run only these targeted selectors):\n")
		for _, cmd := range cmds {
			fmt.Fprintf(&b, "- `%s`\n", cmd)
		}
	}
	b.WriteString("Fixer lane reproduction rule: running whole-module shard suites (`go-test-*`, `tillr-gate shards`, or `go test ./...`) or broad `-run` patterns inside a fixer lane is forbidden.")
	return strings.TrimRight(b.String(), "\n")
}

func formatCrossFixerEntry(e CrossFixerEntry) (prefix string, full string) {
	sha := e.LandedSHA
	if sha == "" {
		sha = e.ProvedSHA
	}
	if len(sha) > 12 {
		sha = sha[:12]
	}
	if sha != "" {
		prefix = fmt.Sprintf("- %s [%s %s]", e.ItemID, e.State, sha)
	} else {
		prefix = fmt.Sprintf("- %s [%s]", e.ItemID, e.State)
	}

	var parts []string
	if e.State == "landed" {
		if e.CommitSubject != "" {
			parts = append(parts, fmt.Sprintf("subject=%q", sanitizeSingleLine(e.CommitSubject)))
		}
		if e.PathsUnavailable {
			parts = append(parts, "paths=(paths unavailable)")
		} else if len(e.ChangedPaths) > 0 {
			parts = append(parts, "paths="+strings.Join(e.ChangedPaths, ","))
		}
	} else if e.Reason != "" {
		parts = append(parts, e.Reason)
	}
	if len(e.Selectors) > 0 {
		parts = append(parts, "selectors="+strings.Join(e.Selectors, ","))
	}
	if e.RefusalSummary != "" {
		parts = append(parts, e.RefusalSummary)
	}
	if e.ObstacleSummary != "" {
		parts = append(parts, e.ObstacleSummary)
	}
	if len(parts) == 0 {
		return prefix, prefix
	}
	return prefix, prefix + ": " + strings.Join(parts, "; ")
}

func truncateEntryPreservingPrefix(entry, prefix string, maxBytes int) string {
	if len(entry) <= maxBytes {
		return entry
	}
	if maxBytes <= len(prefix) {
		return prefix
	}
	const ellipsis = "..."
	if maxBytes <= len(prefix)+len(ellipsis) {
		return prefix
	}
	return truncateUTF8(entry, maxBytes-len(ellipsis)) + ellipsis
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	cut := maxBytes
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut]
}

func sanitizeSingleLine(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

func crossFixerOverlaps(root string, curChecks []string, curPkgs map[string]bool, curPaths []string, c crossFixerCandidate, landedPaths []string) bool {
	for _, a := range curChecks {
		for _, b := range c.checks {
			if a == b || FixerCheckOverlaps(a, b, root, nil) {
				return true
			}
		}
	}
	for pkg := range curPkgs {
		if c.packages[pkg] {
			return true
		}
	}
	if PathsOverlap(curPaths, c.allowedPaths) || PathsOverlap(curPaths, landedPaths) {
		return true
	}
	return false
}

func readRefCommitTime(ctx context.Context, root, ref string) (time.Time, bool) {
	out, err := RawGit(ctx, root, nil, "log", "-1", "--format=%ct", ref)
	if err != nil {
		return time.Time{}, false
	}
	var sec int64
	if _, err := fmt.Sscanf(strings.TrimSpace(out), "%d", &sec); err != nil || sec <= 0 {
		return time.Time{}, false
	}
	return time.Unix(sec, 0).UTC(), true
}

func readLandedCommitMeta(ctx context.Context, root, sha string) (subject string, paths []string, unavailable bool) {
	if root == "" || sha == "" {
		return "", nil, true
	}
	subOut, subErr := RawGit(ctx, root, nil, "log", "-1", "--format=%s", sha)
	if subErr == nil {
		subject = strings.TrimSpace(subOut)
	}
	dtOut, dtErr := RawGit(ctx, root, nil, "diff-tree", "--no-commit-id", "--name-only", "-r", sha)
	if dtErr != nil {
		return subject, nil, true
	}
	for _, line := range strings.Split(strings.TrimSpace(dtOut), "\n") {
		if p := filepath.ToSlash(strings.TrimSpace(line)); p != "" {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	return subject, paths, false
}

func queryFixerFilingMS(r *store.Reader, itemID string) (int64, error) {
	var minTS int64
	err := r.QueryRow(
		`SELECT COALESCE(MIN(ts), 0) FROM events WHERE kind = 'item.add' AND object_id = ?`,
		itemID,
	).Scan(&minTS)
	if err != nil {
		return 0, err
	}
	if minTS > 0 {
		return minTS, nil
	}
	var updatedAt int64
	_ = r.QueryRow(`SELECT COALESCE(updated_at, 0) FROM items WHERE item_id = ?`, itemID).Scan(&updatedAt)
	return updatedAt, nil
}

func queryFixerLogChecks(r *store.Reader, itemID string) ([]string, error) {
	rows, err := r.Query(
		`SELECT payload FROM events WHERE kind = 'drain.fixer-logs' AND object_id = ? ORDER BY seq ASC`,
		itemID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var p struct {
			FailingChecks []string          `json:"failing_checks"`
			CheckLogs     map[string]string `json:"check_logs"`
		}
		if json.Unmarshal([]byte(raw), &p) == nil {
			out = append(out, p.FailingChecks...)
			for k := range p.CheckLogs {
				out = append(out, k)
			}
		}
	}
	return out, rows.Err()
}

func queryLatestRefusalSummary(r *store.Reader, itemID string) string {
	var raw string
	err := r.QueryRow(
		`SELECT payload FROM events WHERE kind = 'drain.refusal' AND json_valid(payload) AND json_extract(payload, '$.item_id') = ? ORDER BY seq DESC LIMIT 1`,
		itemID,
	).Scan(&raw)
	if err != nil || raw == "" {
		return ""
	}
	var p struct {
		Step          string   `json:"step"`
		Detail        string   `json:"detail"`
		FailingChecks []string `json:"failing_checks"`
		Checks        []struct {
			CheckID string          `json:"check_id"`
			Failing json.RawMessage `json:"failing"`
		} `json:"checks"`
	}
	if json.Unmarshal([]byte(raw), &p) != nil {
		return ""
	}
	var parts []string
	seenChecks := map[string]bool{}
	for _, c := range p.Checks {
		if c.CheckID == "" {
			continue
		}
		seenChecks[c.CheckID] = true
		failingNames := parseRefusalFailingNames(c.Failing)
		if len(failingNames) > 0 {
			parts = append(parts, fmt.Sprintf("%s(%s)", c.CheckID, strings.Join(failingNames, ",")))
		} else {
			parts = append(parts, c.CheckID)
		}
	}
	for _, fc := range p.FailingChecks {
		if fc != "" && !seenChecks[fc] {
			seenChecks[fc] = true
			parts = append(parts, fc)
		}
	}
	if len(parts) == 0 && p.Detail != "" {
		parts = append(parts, sanitizeSingleLine(p.Detail))
	}
	if p.Step == "" && len(parts) == 0 {
		return ""
	}
	if len(parts) == 0 {
		return "refusal(" + p.Step + ")"
	}
	return fmt.Sprintf("refusal(%s): %s", p.Step, strings.Join(parts, ", "))
}

func parseRefusalFailingNames(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var checks []struct {
		ID    string `json:"id"`
		Label string `json:"label"`
		Cases []struct {
			Name string `json:"name"`
		} `json:"cases"`
	}
	if json.Unmarshal(raw, &checks) == nil {
		var out []string
		for _, fc := range checks {
			if len(fc.Cases) > 0 {
				for _, cs := range fc.Cases {
					if cs.Name != "" {
						out = append(out, cs.Name)
					}
				}
			} else if fc.ID != "" {
				out = append(out, fc.ID)
			} else if fc.Label != "" {
				out = append(out, fc.Label)
			}
		}
		return out
	}
	var legacy []string
	if json.Unmarshal(raw, &legacy) == nil {
		return legacy
	}
	return nil
}

func queryLatestObstacleSummary(r *store.Reader, itemID string) string {
	var raw string
	err := r.QueryRow(
		`SELECT payload FROM events WHERE kind = 'item.conflict' AND object_id = ? ORDER BY seq DESC LIMIT 1`,
		itemID,
	).Scan(&raw)
	if err != nil || raw == "" {
		return ""
	}
	var c struct {
		ObstacleKind string `json:"obstacle_kind"`
		Kind         string `json:"kind"`
		Status       string `json:"status"`
		WaitingOn    string `json:"waiting_on"`
		Text         string `json:"text"`
	}
	if json.Unmarshal([]byte(raw), &c) != nil {
		return ""
	}
	fields := parseStructuredObstacleFields(c.Text)
	kind := fields["OBSTACLE"]
	if kind == "" {
		kind = c.ObstacleKind
	}
	if kind == "" {
		kind = c.Kind
	}
	if kind == "" && len(fields) == 0 {
		return ""
	}
	var details []string
	for _, key := range []string{"EVIDENCE", "TRIED", "MISSING", "CHECKS", "CRITERIA", "QUESTION"} {
		if v := fields[key]; v != "" {
			details = append(details, key+"="+sanitizeSingleLine(v))
		}
	}
	if len(details) == 0 {
		return "obstacle(" + kind + ")"
	}
	return fmt.Sprintf("obstacle(%s): %s", kind, strings.Join(details, ", "))
}

func parseStructuredObstacleFields(text string) map[string]string {
	out := map[string]string{}
	allowed := map[string]bool{
		"OBSTACLE": true,
		"EVIDENCE": true,
		"TRIED":    true,
		"MISSING":  true,
		"CHECKS":   true,
		"CRITERIA": true,
		"QUESTION": true,
	}
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		k, v, ok := strings.Cut(trimmed, ":")
		if !ok {
			continue
		}
		k = strings.ToUpper(strings.TrimSpace(k))
		if allowed[k] {
			v = strings.TrimSpace(v)
			if v != "" {
				out[k] = v
			}
		}
	}
	return out
}

func buildCrossFixerReason(c crossFixerCandidate) string {
	switch c.state {
	case StateResolvedElsewhere:
		if c.lifecycleReason != "" {
			return "reason=" + sanitizeSingleLine(c.lifecycleReason)
		}
		if c.resolvesVia != "" {
			return "reason=" + sanitizeSingleLine(c.resolvesVia)
		}
		return "reason=resolved-elsewhere"
	case "closed":
		if c.closeReason != "" {
			return "reason=" + sanitizeSingleLine(c.closeReason)
		}
		if c.lifecycleReason != "" {
			return "reason=" + sanitizeSingleLine(c.lifecycleReason)
		}
		return "reason=closed"
	case "blocked":
		var parts []string
		if c.waitingOn != "" {
			parts = append(parts, "waiting_on="+sanitizeSingleLine(c.waitingOn))
		}
		if c.lifecycleReason != "" {
			parts = append(parts, "reason="+sanitizeSingleLine(c.lifecycleReason))
		}
		if len(parts) > 0 {
			return strings.Join(parts, ", ")
		}
		return "reason=blocked"
	default:
		if c.waitingOn != "" {
			return "waiting_on=" + sanitizeSingleLine(c.waitingOn)
		}
		return ""
	}
}

func parseAllowedPathsJSON(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var out []string
	if json.Unmarshal([]byte(raw), &out) != nil {
		return nil
	}
	return out
}

func mergeUniqueStrings(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, list := range [][]string{a, b} {
		for _, s := range list {
			s = strings.TrimSpace(s)
			if s != "" && !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}

func packageSetFromChecks(checks []string) map[string]bool {
	out := map[string]bool{}
	for _, id := range checks {
		if sel, ok := ParseGoTestSelector(id); ok {
			if pkg := TargetGoPackage(sel); pkg != "" {
				out[pkg] = true
			}
		}
	}
	return out
}
