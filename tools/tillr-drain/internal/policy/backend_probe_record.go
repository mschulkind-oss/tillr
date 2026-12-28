package policy

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// ProbeOutputLimit bounds the combined stdout and stderr kept from a probe.
	ProbeOutputLimit = 64 << 10
	// ProbeSummaryLimit bounds the one-line summary recorded on the event.
	ProbeSummaryLimit = 512
	redactedMark      = "[REDACTED]"
)

// ProbeProvenance says who ran a probe, why, and how its command was chosen.
type ProbeProvenance struct {
	Actor                   string
	Trigger                 string
	InputsDigest            string
	Route                   string
	LoopSession, LoopDigest string
	now                     func() time.Time
	// ExpectClosingSeq, when set, is the closing outcome the probe was started
	// for. A probe that finds a different (newer) closure at record time is
	// discarded, so a probe older than a newer closure cannot reopen it.
	ExpectClosingSeq int64
}

// ManualProbeProvenance is the provenance of `probe-backend` run by an operator.
func ManualProbeProvenance(argv []string) ProbeProvenance {
	sum := sha256.Sum256([]byte(strings.Join(argv, "\x00")))
	return ProbeProvenance{Actor: "operator", Trigger: "manual", Route: "operator-command", InputsDigest: hex.EncodeToString(sum[:])}
}

// BackendProbePayload is the drain.backend-probe payload. Success stays a top-level
// boolean so every reader of the legacy {"success":bool} payload keeps working.
type BackendProbePayload struct {
	Success           bool   `json:"success"`
	Actor             string `json:"actor,omitempty"`
	Trigger           string `json:"trigger,omitempty"`
	ClosingOutcomeSeq int64  `json:"closing_outcome_seq,omitempty"`
	ClosingRunID      string `json:"closing_run_id,omitempty"`
	InputsDigest      string `json:"inputs_digest,omitempty"`
	Route             string `json:"route,omitempty"`
	LoopSession       string `json:"loop_session,omitempty"`
	LoopDigest        string `json:"loop_digest,omitempty"`
	ExitCode          int    `json:"exit_code"`
	DurationMS        int64  `json:"duration_ms"`
	Summary           string `json:"summary,omitempty"`
	// FailureClass and Guidance are set only on failed authentication probes.
	FailureClass string `json:"failure_class,omitempty"`
	Guidance     string `json:"guidance,omitempty"`
	EvidencePath string `json:"evidence_path,omitempty"`
	// PreviousRunID and PreviousOutcomeSeq name the earlier closure a
	// falsified-by-repeat record compared against.
	PreviousRunID      string `json:"previous_run_id,omitempty"`
	PreviousOutcomeSeq int64  `json:"previous_outcome_seq,omitempty"`
}

var redactionRules = []struct {
	re   *regexp.Regexp
	repl string
}{
	{regexp.MustCompile(`(?i)\b(set-cookie|cookie)\s*:[^\r\n]*`), "${1}: " + redactedMark},
	{regexp.MustCompile(`(?i)\b(proxy-authorization|authorization)\s*:[^\r\n]*`), "${1}: " + redactedMark},
	{regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{4,}`), "${1} " + redactedMark},
	{regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/\s:@]+:[^/\s@]*@`), "${1}" + redactedMark + "@"},
	{regexp.MustCompile(`\b(?:sk-ant-|sk-|pk-|ghp_|gho_|ghs_|github_pat_|xox[abprs]-|AKIA|AIza|glpat-|hf_)[A-Za-z0-9._-]{8,}`), redactedMark},
	{regexp.MustCompile(`(?i)(["']?[A-Za-z0-9_.-]*(?:api[_-]?key|secret|token|passw(?:or)?d|credential|private[_-]?key|auth)[A-Za-z0-9_.-]*["']?\s*[=:]\s*)("[^"]*"|'[^']*'|[^\s,;&}]+)`), "${1}" + redactedMark},
}

// RedactCredentials removes credentials from text that may reach the event log.
func RedactCredentials(s string) string {
	for _, r := range redactionRules {
		s = r.re.ReplaceAllString(s, r.repl)
	}
	return s
}

// ProbeSummary redacts s, folds it to one line and caps it at 512 UTF-8 bytes.
func ProbeSummary(s string) string {
	s = strings.Join(strings.Fields(RedactCredentials(s)), " ")
	if len(s) <= ProbeSummaryLimit {
		return s
	}
	s = s[:ProbeSummaryLimit]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// limitedBuffer keeps at most ProbeOutputLimit bytes and drops the rest.
type limitedBuffer struct {
	buf       bytes.Buffer
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	room := ProbeOutputLimit - b.buf.Len()
	if room < len(p) {
		b.truncated = true
		if room > 0 {
			b.buf.Write(p[:room])
		}
		return len(p), nil
	}
	return b.buf.Write(p)
}

// WriteProbeEvidence writes the redacted, bounded output to an owner-only file in
// an owner-only directory under <root>/.tillr/loop and returns its path.
func WriteProbeEvidence(root, backend string, at time.Time, out []byte) (string, error) {
	dir := filepath.Join(drainmodel.LoopDir(root), "backend-probe")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", err
	}
	safe := strings.Map(func(r rune) rune {
		if r == '-' || r == '_' || r == '.' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			return r
		}
		return '_'
	}, backend)
	path := filepath.Join(dir, fmt.Sprintf("%s-%s.log", safe, at.Format("20060102T150405.000000000Z")))
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	_, werr := f.WriteString(RedactCredentials(string(out)))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return path, werr
}

// closingOutcome finds the run.finish that currently closes the backend: its latest
// non-interrupted, non-exempted ending is a closing one and no successful probe followed it.
func closingOutcome(tx *store.Tx, backend string) (seq int64, runID string, err error) {
	var closes bool
	err = tx.QueryRow(`SELECT e.seq, COALESCE(json_extract(e.payload,'$.run_id'),''), COALESCE(o.closes,0)
		FROM events e LEFT JOIN backend_outcomes o ON o.terminal_seq=e.seq
		WHERE e.kind=? AND json_extract(e.payload,'$.backend')=?
		  AND NOT (o.terminal_seq IS NOT NULL AND o.closes=0 AND o.class IN (?, ?))
		ORDER BY e.seq DESC LIMIT 1`, run.FinishKind, backend, string(AttemptInterrupted), string(AttemptInfrastructure)).Scan(&seq, &runID, &closes)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", nil
	}
	if err != nil || !closes {
		return 0, "", err
	}
	var later int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=? AND seq>? AND json_extract(payload,'$.success')=1`, BackendProbeKind, backend, seq).Scan(&later); err != nil {
		return 0, "", err
	}
	if later > 0 {
		return 0, "", nil
	}
	return seq, runID, nil
}
