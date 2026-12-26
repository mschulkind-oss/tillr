package docintake

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/splitclosing"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

const ReasonSplitCallDesign = "split-call-design"

const SplitStatementFile = "split-statement.json"

func ParseSplitStatement(raw []byte) (item.SplitStatement, error) {
	// encoding/json would silently replace invalid bytes and unpaired surrogates.
	if !utf8.Valid(raw) {
		return item.SplitStatement{}, drainmodel.Usagef("invalid split statement: input must be UTF-8")
	}
	if err := CheckSplitJSONSurrogates(raw); err != nil {
		return item.SplitStatement{}, drainmodel.Usagef("invalid split statement: %v", err)
	}
	if err := splitclosing.UniqueJSON(raw); err != nil {
		return item.SplitStatement{}, drainmodel.Usagef("invalid split statement: %v", err)
	}
	var statement item.SplitStatement
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&statement); err != nil {
		return item.SplitStatement{}, drainmodel.Usagef("invalid split statement: %v", err)
	}
	if err := CheckSplitJSONKeys(raw); err != nil {
		return item.SplitStatement{}, drainmodel.Usagef("invalid split statement: %v", err)
	}
	return statement, nil
}

// errSplitDryRunAccepted ends the dry run of a split statement that the store accepts, so its
// write transaction rolls back and nothing is filed.
var errSplitDryRunAccepted = errors.New("split statement accepted by dry run")

// ValidateSplitStatement reports whether the store would file raw as parts of parentID now,
// without writing any of them: ParseSplitStatement, then item.FileSplit inside a write
// transaction that always rolls back (D-WBE7). A refusal of the statement answers true from
// IsStatementRejection; a store or I/O failure does not, and the caller propagates it.
func ValidateSplitStatement(ctx context.Context, dbPath, parentID string, raw []byte, at time.Time) error {
	statement, err := ParseSplitStatement(raw)
	if err != nil {
		return err
	}
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		return err
	}
	defer s.Close()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := item.FileSplit(ctx, tx, parentID, statement, at); err != nil {
			return err
		}
		return errSplitDryRunAccepted
	})
	if errors.Is(err, errSplitDryRunAccepted) {
		return nil
	}
	return err
}

// IsStatementRejection reports whether err is the store refusing a split statement: a usage
// error from ParseSplitStatement, or a rejection or usage error from item.FileSplit. Any other
// error is a store or I/O failure, which says nothing about the statement.
func IsStatementRejection(err error) bool {
	var usage *drainmodel.ExitError
	if errors.As(err, &usage) && usage.Code == record.ExitUsage {
		return true
	}
	var refused *item.ExitError
	return errors.As(err, &refused) && (refused.Code == record.ExitNegative || refused.Code == record.ExitUsage)
}

// CheckSplitJSONSurrogates walks escapes before any JSON decoding can discard
// their original spelling. The JSON decoder still checks all syntax.
func CheckSplitJSONSurrogates(raw []byte) error {
	return splitclosing.CheckSplitJSONSurrogates(raw)
}

// CheckSplitJSONKeys checks exact field spellings after the typed decode checked
// the shape. encoding/json accepts case aliases even with DisallowUnknownFields;
// map keys (criterion IDs and sibling labels) are not struct fields.
func CheckSplitJSONKeys(raw []byte) error {
	var shape struct {
		Donor    map[string]json.RawMessage              `json:"donor"`
		Parts    []map[string]json.RawMessage            `json:"parts"`
		Coverage map[string][]map[string]json.RawMessage `json:"coverage"`
	}
	if err := json.Unmarshal(raw, &shape); err != nil {
		return err
	}
	keys := func(fields map[string]json.RawMessage, allowed ...string) error {
		for key := range fields {
			if !slices.Contains(allowed, key) {
				return fmt.Errorf("unknown field %q", key)
			}
		}
		return nil
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return err
	}
	if err := keys(top, "donor", "parts", "coverage", "failing"); err != nil {
		return err
	}
	if shape.Donor != nil {
		if err := keys(shape.Donor, "run_id", "ref", "sha", "base_sha"); err != nil {
			return err
		}
	}
	for _, part := range shape.Parts {
		if err := keys(part, "label", "title", "share", "leaves", "criteria", "follows", "required", "takes", "paths", "shared_files", "inherited_findings", "failing"); err != nil {
			return err
		}
	}
	for _, entries := range shape.Coverage {
		for _, entry := range entries {
			if err := keys(entry, "clause", "part", "closing_check"); err != nil {
				return err
			}
		}
	}
	return nil
}

func SplitClosingHoldPresentation(held *splitclosing.HeldPayload) (class, mover string) {
	switch {
	case held.Mover == "owner":
		return "needs you", "owner; " + held.Reason
	case held.Mover == "operator" || held.Mover == "" || held.Mover == "review" || held.Mover == "design":
		return "needs you", "drain; " + held.Reason
	default:
		return "waits on work", held.Mover
	}
}

func ReadItemTitles(r *store.Reader) (map[string]string, error) {
	out := map[string]string{}
	rows, err := r.Query(`SELECT item_id, title FROM items`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, title string
		if err := rows.Scan(&id, &title); err != nil {
			return nil, err
		}
		out[id] = title
	}
	return out, rows.Err()
}

func ReadItemTitlesFor(r *store.Reader, itemIDs []string) (map[string]string, error) {
	out := map[string]string{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	const chunk = 400
	for start := 0; start < len(itemIDs); start += chunk {
		end := start + chunk
		if end > len(itemIDs) {
			end = len(itemIDs)
		}
		batch := itemIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT item_id, title FROM items WHERE item_id IN (`+placeholders+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, title string
			if err := rows.Scan(&id, &title); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = title
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

func FormatSplitCounts(total, landed, working, held, queued, closed int) string {
	var parts []string
	if landed > 0 {
		parts = append(parts, fmt.Sprintf("%d landed", landed))
	}
	if working > 0 {
		parts = append(parts, fmt.Sprintf("%d working", working))
	}
	if held > 0 {
		parts = append(parts, fmt.Sprintf("%d held", held))
	}
	if queued > 0 {
		parts = append(parts, fmt.Sprintf("%d queued", queued))
	}
	if closed > 0 {
		parts = append(parts, fmt.Sprintf("%d closed", closed))
	}
	if len(parts) == 0 {
		return fmt.Sprintf("split into %d parts", total)
	}
	return fmt.Sprintf("split into %d parts: %s", total, strings.Join(parts, ", "))
}

func SplitCallWhyText(sc *item.SplitCall) string {
	if sc != nil && sc.Caller != "" {
		if sc.Caller == item.SplitCallerVerifier {
			return "split called by the verifier; waiting on the design seat"
		}
		return "split called by " + sc.Caller + "; waiting on the design seat"
	}
	return "split called by the verifier; waiting on the design seat"
}

func S1Signal(size boundary.CandidateSize) item.SplitSignal {
	return item.SplitSignal{
		Signal:         item.SplitSignalS1,
		Files:          size.Files,
		AddedLines:     size.AddedLines,
		FileLimit:      size.FileLimit,
		AddedLineLimit: size.AddedLineLimit,
	}
}

func S1Holds(size boundary.CandidateSize) bool {
	return size.Files > size.FileLimit || size.AddedLines > size.AddedLineLimit
}

// SplitSignalFor returns the split signal a refused candidate raises: S1 when its size
// exceeds the limits, otherwise S12 once the item reaches item.AttemptSplitLimit attempts.
func SplitSignalFor(size boundary.CandidateSize, attempt int) (item.SplitSignal, bool) {
	if S1Holds(size) {
		return S1Signal(size), true
	}
	if attempt >= item.AttemptSplitLimit {
		return AttemptSignal(size, attempt), true
	}
	return item.SplitSignal{}, false
}

func AttemptSignal(size boundary.CandidateSize, attempt int) item.SplitSignal {
	return item.SplitSignal{
		Signal:         item.SplitSignalS12,
		Files:          size.Files,
		AddedLines:     size.AddedLines,
		FileLimit:      size.FileLimit,
		AddedLineLimit: size.AddedLineLimit,
		Attempt:        int64(attempt),
	}
}

func ReadSplitCallsForPlanner(r *store.Reader) (pending map[string]item.SplitCall, noSplit map[string]item.SplitCall, err error) {
	return ReadSplitCallsForPlannerForItems(r, nil)
}

func ReadSplitCallsForPlannerForItems(r *store.Reader, itemIDs []string) (pending map[string]item.SplitCall, noSplit map[string]item.SplitCall, err error) {
	pending = map[string]item.SplitCall{}
	noSplit = map[string]item.SplitCall{}
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='split_calls')`).Scan(&exists); err != nil {
		return nil, nil, err
	}
	if !exists {
		return pending, noSplit, nil
	}
	query := `SELECT call_id, item_id, caller, run_id, donor_ref, donor_sha, base_sha, signals, status, design_run_id, no_split_reason, last_rejection_reason, created_at, answered_at
		 FROM split_calls WHERE status IN (?,?)`
	args := []any{item.SplitCallStatusPending, item.SplitCallStatusNoSplit}
	if len(itemIDs) > 0 {
		query += ` AND item_id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(itemIDs)), ",") + `)`
		for _, id := range itemIDs {
			args = append(args, id)
		}
	}
	query += ` ORDER BY call_id ASC`
	rows, err := r.Query(query, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c item.SplitCall
		var rawSignals []byte
		var noSplitReason, createdAt, answeredAt string
		if err := rows.Scan(
			&c.CallID, &c.ItemID, &c.Caller, &c.RunID, &c.DonorRef, &c.DonorSHA, &c.BaseSHA,
			&rawSignals, &c.Status, &c.DesignRunID, &noSplitReason, &c.LastRejectionReason,
			&createdAt, &answeredAt,
		); err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal(rawSignals, &c.Signals); err != nil {
			return nil, nil, err
		}
		if createdAt != "" {
			t, err := time.Parse(time.RFC3339Nano, createdAt)
			if err != nil {
				return nil, nil, err
			}
			c.Timestamp = t
		}
		if answeredAt != "" {
			t, err := time.Parse(time.RFC3339Nano, answeredAt)
			if err != nil {
				return nil, nil, err
			}
			c.AnsweredAt = &t
		}
		if c.Status == item.SplitCallStatusNoSplit {
			c.NoSplit = &item.SplitNoSplit{Reason: noSplitReason, Signals: slices.Clone(c.Signals)}
			noSplit[c.ItemID] = c
		} else if c.Status == item.SplitCallStatusPending {
			pending[c.ItemID] = c
		}
	}
	return pending, noSplit, rows.Err()
}

// MechanicProposalHeading opens the cause-to-part section of a mechanic split call's brief.
const MechanicProposalHeading = "Mechanic's proposed cause-to-part map (each cause the mechanic found, and the part it proposes to own it):"

// ReadMechanicProposal reads the cause-to-part map the newest split-item
// drain.mechanic-action of the call's run and item recorded, and renders it as sorted
// `cause -> part` lines under MechanicProposalHeading. A call that is not the
// mechanic's, or has no recorded map, answers "".
func ReadMechanicProposal(ctx context.Context, storePath string, call item.SplitCall) (string, error) {
	if storePath == "" || call.RunID == "" || call.Caller != item.SplitCallerMechanic {
		return "", nil
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return "", err
	}
	defer s.Close()
	var raw []byte
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT json_extract(payload, '$.proposal') FROM events
			WHERE kind='drain.mechanic-action'
			  AND json_extract(payload, '$.mechanic_run_id')=?
			  AND json_extract(payload, '$.item_id')=?
			  AND json_extract(payload, '$.ability')='split-item'
			  AND json_extract(payload, '$.outcome')='ok'
			  AND json_extract(payload, '$.proposal') IS NOT NULL
			ORDER BY seq DESC LIMIT 1`, call.RunID, call.ItemID).Scan(&raw)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var causes map[string]string
	if err := json.Unmarshal(raw, &causes); err != nil {
		return "", err
	}
	keys := make([]string, 0, len(causes))
	for k := range causes {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	b.WriteString(MechanicProposalHeading)
	for _, k := range keys {
		fmt.Fprintf(&b, "\n%s -> %s", k, causes[k])
	}
	return b.String(), nil
}

func ReadSplitCallFindings(ctx context.Context, storePath, runID string) (string, error) {
	if storePath == "" || runID == "" {
		return "", nil
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return "", err
	}
	defer s.Close()
	var raw []byte
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_type='run' AND object_id=? ORDER BY seq DESC LIMIT 1`, storelog.RefusalKind, runID).Scan(&raw)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var p struct {
		Detail         string `json:"detail,omitempty"`
		VerifyFeedback *struct {
			Findings []struct {
				Criterion string               `json:"criterion"`
				Reason    string               `json:"reason"`
				Findings  item.VerdictFindings `json:"findings,omitempty"`
			} `json:"findings"`
		} `json:"verify_feedback,omitempty"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", err
	}
	var b strings.Builder
	if p.Detail != "" {
		b.WriteString(strings.TrimSpace(p.Detail))
	}
	if p.VerifyFeedback != nil {
		for _, f := range p.VerifyFeedback.Findings {
			if len(f.Findings) == 0 {
				continue
			}
			for _, vf := range f.Findings {
				if b.Len() > 0 {
					b.WriteByte('\n')
				}
				fmt.Fprintf(&b, "- %s [%s] (%s; paths: %s): %s", f.Criterion, vf.Kind, vf.Case, strings.Join(vf.Paths, ", "), f.Reason)
			}
		}
	}
	return b.String(), nil
}

func SplitCallOutputPath(durableDir string) string {
	return filepath.Join(durableDir, SplitStatementFile)
}

func SplitCallBriefTask(call item.SplitCall, durableDir string) string {
	outPath := SplitCallOutputPath(durableDir)
	return fmt.Sprintf(
		"Answer split call %d (raised by %s on run %s). No repository edits or commits are required.\n\n"+
			"Either:\n"+
			"1. Write a valid split statement JSON (matching item.SplitStatement: `parts` with 2+ parts and `coverage` assigning every non-standard parent criterion/clause) to `%s` (or include a fenced ```json block in your report). "+
			"When a donor is present, each part may set `takes` (`whole`, `named`, or `nothing`), `paths` and optional `shared_files` (for `named`), and `inherited_findings` (word-for-word findings the part inherits).\n"+
			"2. Answer no-split by ending your report with:\n"+
			"   SPLIT-ANSWER: no-split\n"+
			"   REASON: <non-empty reason why the item should not be split>",
		call.CallID, call.Caller, call.RunID, outPath,
	)
}

// Criterion is one parent criterion a split-call brief lists.
type Criterion struct{ CriterionID, Text string }

func SplitCallBriefCriteria(criteria []Criterion) string {
	var b strings.Builder
	b.WriteString("Answer the split call with either a valid split statement JSON or a no-split decision with a non-empty reason.\n\nParent criteria (use these criterion IDs in `coverage` for non-standard criteria c5+):")
	for _, c := range criteria {
		fmt.Fprintf(&b, "\n- %s: %s", c.CriterionID, c.Text)
	}
	return b.String()
}

func SplitCallBriefFacts(call item.SplitCall, requestWords, findings string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Split call: id=%d caller=%s run=%s\n", call.CallID, call.Caller, call.RunID)
	if call.DonorRef != "" || call.DonorSHA != "" {
		fmt.Fprintf(&b, "Donor: ref=%s sha=%s base=%s\n", call.DonorRef, call.DonorSHA, call.BaseSHA)
	}
	for _, sig := range call.Signals {
		fmt.Fprintf(&b, "Measured signal %s: files=%d (limit %d), added_lines=%d (limit %d)\n", sig.Signal, sig.Files, sig.FileLimit, sig.AddedLines, sig.AddedLineLimit)
	}
	if strings.TrimSpace(call.LastRejectionReason) != "" {
		fmt.Fprintf(&b, "\nPrevious malformed-statement rejection reason (fix this before resubmitting):\n%s\n", strings.TrimSpace(call.LastRejectionReason))
	}
	if strings.TrimSpace(findings) != "" {
		fmt.Fprintf(&b, "\nVerifier findings from %s:\n%s\n", call.RunID, strings.TrimSpace(findings))
	}
	if strings.TrimSpace(requestWords) != "" {
		fmt.Fprintf(&b, "\nOwner's saved request words (verbatim):\n%s\n", strings.TrimSpace(requestWords))
	}
	return strings.TrimSpace(b.String())
}

func SplitCallBriefSettled(durableDir string) string {
	return fmt.Sprintf(
		"This run acts on the design seat for a split call. No repository edits or commits are required.\n"+
			"Write your split statement JSON to `%s`, or answer `SPLIT-ANSWER: no-split` with `REASON: <reason>` in your report.\n"+
			"Every non-standard parent criterion (c5+) or its clauses must be owned in `coverage`.\n"+
			"Donor carving (§8.2): if every finding is a gap and the whole candidate was examined, one part may set `takes: \"whole\"` while another takes `nothing` with `inherited_findings`; "+
			"if regressions or unasked changes sit in separable paths, one part may set `takes: \"named\"` with `paths` (and optional `shared_files`) while another inherits the refused paths and `inherited_findings`; "+
			"if a regression sits in code the rest depends on, answer `no-split`.",
		SplitCallOutputPath(durableDir),
	)
}

type SplitNoSplitJSON struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

func ParseNoSplitReport(log string) (found bool, reason string) {
	hasNoSplit := false
	for _, line := range strings.Split(log, "\n") {
		trimmed := strings.TrimSpace(line)
		if val, ok := strings.CutPrefix(trimmed, "SPLIT-ANSWER:"); ok {
			if strings.EqualFold(strings.TrimSpace(val), "no-split") {
				hasNoSplit = true
			}
		} else if val, ok := strings.CutPrefix(trimmed, "REASON:"); ok {
			if reason == "" {
				reason = strings.TrimSpace(val)
			}
		}
	}
	return hasNoSplit, reason
}

func ExtractFencedJSON(log string) ([]byte, bool) {
	start := strings.Index(log, "```json")
	if start < 0 {
		return nil, false
	}
	rest := log[start+len("```json"):]
	end := strings.Index(rest, "```")
	if end < 0 {
		return nil, false
	}
	return []byte(strings.TrimSpace(rest[:end])), true
}

// DecodeSplitAnswerRaw reads a split call's answer from the first of paths that exists
// (a statement file), else from the run's report log (a no-split line or a fenced JSON
// block). It answers the raw statement, whether it came from a file, and whether the
// answer is a no-split with its reason.
func DecodeSplitAnswerRaw(paths []string, log string) (raw []byte, fromFile bool, noSplit bool, noSplitReason string) {
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err == nil {
			raw = data
			fromFile = true
			break
		}
	}
	if !fromFile {
		if hasNoSplit, reason := ParseNoSplitReport(log); hasNoSplit {
			return nil, false, true, reason
		}
		if fenced, ok := ExtractFencedJSON(log); ok {
			raw = fenced
		} else {
			return nil, false, false, ""
		}
	}
	var ns SplitNoSplitJSON
	if err := json.Unmarshal(raw, &ns); err == nil && strings.EqualFold(strings.TrimSpace(ns.Decision), "no-split") {
		return raw, fromFile, true, strings.TrimSpace(ns.Reason)
	}
	return raw, fromFile, false, ""
}
