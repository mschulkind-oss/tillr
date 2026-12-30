package contextdag

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

// NoDecisionOutcome is the explicit bail-out outcome a classify seat emits instead of
// guessing when the preloaded bundle leaves cross-package ambiguity (OQ-PC3).
const (
	NoDecisionOutcome = "no-decision"
	QueryCommand      = "tillr-drain context query <node_id> [--param k=v]"
)

// ExpansionGuidance names the only supported way for a decision seat to request context beyond
// its preloaded bundle. It deliberately does not authorize a blind repository scan.
func ExpansionGuidance(seat string) string {
	return "## Targeted context expansion\n\n" +
		"If this " + seat + " brief leaves a necessary Context DAG fact unresolved, use only `" + QueryCommand + "` to expand it. " +
		"Request the narrow node and parameters; do not fall back to broad repository, store, or log probing.\n"
}

const (
	evidenceMaxEvents       = 15
	evidenceMaxRuns         = 10
	evidenceMaxBytes        = 24 * 1024
	evidenceMaxLogTailBytes = 4 * 1024
)

// ClassifyContextSection renders the "Precomputed context" brief section for the classify seat,
// including tool-free single-shot guidance and the explicit "no-decision" bail-out.
// Expansion guidance remains present when no cached or deterministic context can be built.
func ClassifyContextSection(ctx context.Context, input RouteInput, baseSHA string) string {
	b := SeatBundle(ctx, "classify", input, baseSHA, baseSHA)
	if strings.TrimSpace(b.Rendered) == "" {
		return ExpansionGuidance("classify") + "\n"
	}
	var sb strings.Builder
	sb.WriteString("## Precomputed context\n\n")
	sb.WriteString("The repository digest below was computed deterministically for this base. When the declared targets resolve from it, classify tool-free in one turn: do not re-read files the digest already shows.\n\n")
	sb.WriteString("If cross-package ambiguity remains and the digest cannot settle the delivery, do not guess: write the delivery file as only `{\"outcome\": \"" + NoDecisionOutcome + "\", \"reason\": \"<missing context>\"}` (no `kind`), so the drain refuses the classification; the next attempt must use the targeted expansion command below or fall back to the `plan` seat.\n\n")
	sb.WriteString(ExpansionGuidance("classify"))
	sb.WriteString("\n")
	sb.WriteString(MetricsMarker(b))
	sb.WriteString(b.Rendered)
	if !strings.HasSuffix(b.Rendered, "\n") {
		sb.WriteByte('\n')
	}
	sb.WriteByte('\n')
	return sb.String()
}

// AlertEvidenceInput names one alert episode for the deterministic Alert Evidence Bundle.
type AlertEvidenceInput struct {
	SkipContextDAG bool
	RepoRoot       string
	BaseSHA        string
	StorePath      string
	AlertID        string
	SubjectKey     string
	TrackingItemID string
	VariablesJSON  string
	CacheRoot      string // optional; defaults to RepoRoot
	// EpisodeMetadata is the already-rendered episode summary the triage brief carries.
	EpisodeMetadata string
	ExplicitTags    []string
}

// BuildAlertEvidenceBundle renders bounded episode evidence and the cached triage context.
// Missing sources degrade to omitted sections; it never fails the seat.
func BuildAlertEvidenceBundle(ctx context.Context, in AlertEvidenceInput) string {
	var b strings.Builder
	b.WriteString("## Alert Evidence Bundle\n\n")
	b.WriteString("Deterministic, precomputed evidence for this episode. Use it to reach a decision without broad store or log archaeology.\n\n")
	if !in.SkipContextDAG {
		b.WriteString(ExpansionGuidance("triage"))
		b.WriteString("\n")
	}
	if strings.TrimSpace(in.EpisodeMetadata) != "" {
		b.WriteString("### Episode\n\n" + strings.TrimSpace(in.EpisodeMetadata) + "\n\n")
	}
	b.WriteString(alertStoreExcerpt(ctx, in))
	b.WriteString(recentTrunkCommits(ctx, in.RepoRoot))
	if in.SkipContextDAG {
		return boundedEvidence(b.String(), evidenceMaxBytes)
	}
	body := in.EpisodeMetadata
	if vars := strings.TrimSpace(in.VariablesJSON); vars != "" && !strings.Contains(body, vars) {
		body += "\n" + vars
	}
	evidence := SeatBundle(ctx, "triage", RouteInput{RepoRoot: in.RepoRoot, CacheRoot: in.CacheRoot, Body: body, StorePath: in.StorePath, ExplicitTags: in.ExplicitTags}, in.BaseSHA, in.BaseSHA)
	capBytes := evidence.BudgetBytes
	if capBytes <= 0 {
		capBytes = evidenceMaxBytes
	}
	// The cached topic digest is kept whole; the episode, store and commit prefix yields first,
	// but keeps at least half the cap so a full digest cannot erase the episode.
	digest := ""
	if strings.TrimSpace(evidence.Rendered) != "" {
		digest = MetricsMarker(evidence) + evidence.Rendered + "\n"
	}
	prefixMax := capBytes - len(digest)
	if prefixMax < capBytes/2 {
		prefixMax = capBytes / 2
	}
	digest = boundedEvidence(digest, capBytes-prefixMax)
	return boundedEvidence(b.String(), prefixMax) + digest
}

func alertStoreExcerpt(ctx context.Context, in AlertEvidenceInput) string {
	if in.StorePath == "" {
		return ""
	}
	s, err := store.OpenRead(ctx, in.StorePath)
	if err != nil {
		return ""
	}
	defer func() { _ = s.Close() }()
	var b strings.Builder
	_ = s.ReadTx(ctx, func(r *store.Reader) error {
		if tableExists(r, "runs") {
			rows, err := r.Query(`SELECT run_id, COALESCE(item_id,''), backend, state FROM runs ORDER BY started_at DESC, run_id ASC LIMIT ?`, evidenceMaxRuns)
			if err == nil {
				var lines []string
				for rows.Next() {
					var id, item, backend, state string
					if rows.Scan(&id, &item, &backend, &state) == nil {
						lines = append(lines, fmt.Sprintf("- `%s` item=`%s` backend=`%s` state=%s", id, item, backend, state))
					}
				}
				_ = rows.Close()
				if len(lines) > 0 {
					b.WriteString("### Recent runs\n\n" + strings.Join(lines, "\n") + "\n\n")
				}
			}
		}
		itemID, runID := alertSubjectIDs(r, in)
		if (itemID != "" || runID != "") && tableExists(r, "runs") {
			if itemID != "" {
				var attempts int
				if err := r.QueryRow(`SELECT COUNT(*) FROM runs WHERE item_id=?`, itemID).Scan(&attempts); err == nil && attempts > 0 {
					b.WriteString(fmt.Sprintf("### Subject item attempts\n\n- item=`%s` attempts=%d\n\n", itemID, attempts))
				}
			}
			var selectedRun, refs string
			var exitCode int
			query := `SELECT run_id, COALESCE(artifact_refs,''), COALESCE(exit_code,0) FROM runs WHERE item_id=? AND exit_code IS NOT NULL AND exit_code<>0 ORDER BY started_at DESC, run_id DESC LIMIT 1`
			args := []any{itemID}
			if runID != "" {
				query = `SELECT run_id, COALESCE(artifact_refs,''), COALESCE(exit_code,0) FROM runs WHERE run_id=? AND exit_code IS NOT NULL AND exit_code<>0 LIMIT 1`
				args = []any{runID}
			}
			if err := r.QueryRow(query, args...).Scan(&selectedRun, &refs, &exitCode); err == nil {
				if tail := failingLogTail(in.RepoRoot, refs); tail != "" {
					b.WriteString(fmt.Sprintf("### Failing log tail (`%s`)\n\n```text\n%s\n```\n\n", selectedRun, tail))
				}
			}
		}
		if tableExists(r, "events") {
			rows, err := r.Query(`SELECT seq, ts, kind, COALESCE(object_type,''), COALESCE(object_id,'') FROM events ORDER BY seq DESC LIMIT ?`, evidenceMaxEvents)
			if err == nil {
				var lines []string
				for rows.Next() {
					var seq, ts int64
					var kind, ot, oid string
					if rows.Scan(&seq, &ts, &kind, &ot, &oid) == nil {
						lines = append(lines, fmt.Sprintf("- seq=%d ts=%d kind=%s %s `%s`", seq, ts, kind, ot, oid))
					}
				}
				_ = rows.Close()
				if len(lines) > 0 {
					b.WriteString("### Recent events (newest first)\n\n" + strings.Join(lines, "\n") + "\n\n")
				}
			}
		}
		return nil
	})
	return b.String()
}

// alertSubjectIDs resolves the failing subject: the item whose attempts and failing run the
// evidence describes. TrackingItemID is the remediation item, so it is a last resort only.
func alertSubjectIDs(r *store.Reader, in AlertEvidenceInput) (string, string) {
	var vars map[string]string
	_ = json.Unmarshal([]byte(in.VariablesJSON), &vars)
	itemID := strings.TrimSpace(vars["item_id"])
	runID := strings.TrimSpace(vars["run_id"])
	subject := strings.TrimSpace(in.SubjectKey)
	runsTable := tableExists(r, "runs")
	if itemID == "" && runID == "" && subject != "" {
		// A SubjectKey that resolves to neither an item nor a run (e.g. "global") is not a subject;
		// leaving both empty lets the TrackingItemID fallback below apply.
		if rowExists(r, `SELECT 1 FROM runs WHERE item_id=?`, subject) {
			itemID = subject
		} else if rowExists(r, `SELECT 1 FROM runs WHERE run_id=?`, subject) {
			runID = subject
		} else if tableExists(r, "items") && rowExists(r, `SELECT 1 FROM items WHERE item_id=?`, subject) {
			itemID = subject
		}
	}
	if itemID == "" && runID != "" && runsTable {
		var item string
		if err := r.QueryRow(`SELECT COALESCE(item_id,'') FROM runs WHERE run_id=?`, runID).Scan(&item); err == nil {
			itemID = strings.TrimSpace(item)
		}
	}
	if itemID == "" && runID == "" {
		itemID = strings.TrimSpace(in.TrackingItemID)
	}
	return itemID, runID
}

func rowExists(r *store.Reader, query string, arg string) bool {
	var n int
	return r.QueryRow(query, arg).Scan(&n) == nil
}

func failingLogTail(repoRoot, rawRefs string) string {
	type artifactRef struct {
		Kind string `json:"kind"`
		Ref  string `json:"ref"`
	}
	var refs []artifactRef
	if json.Unmarshal([]byte(rawRefs), &refs) != nil {
		return ""
	}
	for _, ref := range refs {
		if ref.Kind != "log" || strings.TrimSpace(ref.Ref) == "" {
			continue
		}
		name := strings.TrimSpace(ref.Ref)
		if !filepath.IsAbs(name) {
			if strings.TrimSpace(repoRoot) == "" {
				continue
			}
			name = filepath.Join(repoRoot, name)
		}
		if tail := readLogTail(name, evidenceMaxLogTailBytes); tail != "" {
			return tail
		}
	}
	return ""
}

// readLogTail reads only the last maxBytes of a regular file. A missing or unreadable log yields "".
func readLogTail(path string, maxBytes int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	size := info.Size()
	var start int64
	if size > maxBytes {
		start = size - maxBytes
	}
	buf := make([]byte, size-start)
	if n, _ := f.ReadAt(buf, start); n != len(buf) {
		return ""
	}
	data := buf
	if start > 0 {
		// The seek can land inside a multi-byte rune; drop its continuation bytes.
		for len(data) > 0 && data[0]&0xC0 == 0x80 {
			data = data[1:]
		}
	}
	return strings.TrimSpace(string(data))
}

func recentTrunkCommits(ctx context.Context, repoRoot string) string {
	if strings.TrimSpace(repoRoot) == "" {
		return ""
	}
	cmd := exec.CommandContext(ctx, "git", "-C", repoRoot, "log", "-5", "--format=%h %s")
	out, err := cmd.Output()
	if err != nil || len(strings.TrimSpace(string(out))) == 0 {
		return ""
	}
	return "### Recent trunk commits\n\n" + strings.TrimSpace(string(out)) + "\n\n"
}

const evidenceTruncationMarker = "\n[Alert Evidence Bundle truncated to fit triage context budget]\n"

// boundedEvidence cuts value to maxBytes on a line boundary, then drops any section left with an
// open code fence so the truncated bundle never ends inside a ```text block.
func boundedEvidence(value string, maxBytes int) string {
	if len(value) <= maxBytes {
		return value
	}
	limit := maxBytes - len(evidenceTruncationMarker)
	if limit <= 0 {
		return ""
	}
	cut := value[:limit]
	if i := strings.LastIndexByte(cut, '\n'); i >= 0 {
		cut = cut[:i+1]
	} else {
		cut = ""
	}
	for fenceOpen(cut) {
		i := strings.LastIndex(cut, "\n### ")
		if i < 0 {
			cut = ""
			break
		}
		cut = cut[:i+1]
	}
	return cut + evidenceTruncationMarker
}

func fenceOpen(s string) bool {
	open := false
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, "```") {
			open = !open
		}
	}
	return open
}

// SpikeBrief keeps the result body out of the brief and identifies the exact
// retained object, including the child run that produced it.
func SpikeBrief(s *Store, ref SpikeReference, outcome string) string {
	if outcome == "answered" {
		snap, file, err := s.SpikeResultPath(ref)
		if err == nil {
			return fmt.Sprintf("\n## Spike result\n\nQuestion: %s\nEpisode: %s\nChild: %s; run: %s; base: %s; contract v%s.\nRead result: %s (SHA-256 %s)\n", ref.Question, ref.Episode, snap.Params["child"], snap.Params["run"], snap.BaseSHA, snap.Params["contract_version"], file, ref.SHA256)
		}
		outcome = "missing"
	}
	return fmt.Sprintf("\n## Spike outcome\n\nQuestion: %s\nEpisode: %s\nOutcome: %s (no usable result).\n", ref.Question, ref.Episode, outcome)
}
