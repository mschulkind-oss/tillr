package ciwatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watchlinks"
)

// RuleRunFailed is the shipped watch rule whose episodes a hosted CI repair item links.
const RuleRunFailed = "ci-run-failed"

// LogCopy is one file the stager writes into the worker's run-local durable directory.
type LogCopy struct {
	Path string
	Body []byte
}

// BriefFacts renders the hosted CI failure an item repairs, for the worker's brief
// (D-CI7), and the scrubbed log to copy beside it. Workers may not read .tillr/, so the
// failure log is copied to <logsDir>/<commit_sha>-<run_id>.log. It answers ("", nil, nil)
// when the item is not linked to a failing drain.ci-run event.
//
// The item is linked in either of two ways: an alert_item_links row to a ci-run-failed
// episode, or a request dedup key ci:<target>:<workflow>:<failure_signature>.
func BriefFacts(ctx context.Context, storePath, itemID, logsDir string) (string, []LogCopy, error) {
	if storePath == "" || itemID == "" {
		return "", nil, nil
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return "", nil, err
	}
	defer s.Close()
	var payload *CIRunPayload
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		payload, err = linkedFailure(r, itemID)
		return err
	}); err != nil {
		return "", nil, err
	}
	if payload == nil {
		return "", nil, nil
	}
	return renderBrief(*payload, logsDir)
}

// linkedFailure finds the newest failing drain.ci-run event the item is linked to.
func linkedFailure(r *store.Reader, itemID string) (*CIRunPayload, error) {
	links, err := watchlinks.LinkedAlertsForItem(r, itemID)
	if err != nil {
		return nil, err
	}
	for i := len(links) - 1; i >= 0; i-- {
		if links[i].RuleID != RuleRunFailed {
			continue
		}
		parts := strings.Split(links[i].SubjectKey, "/")
		if len(parts) != 3 {
			continue
		}
		target, workflow, sig := unescapeSubjectPart(parts[0]), unescapeSubjectPart(parts[1]), unescapeSubjectPart(parts[2])
		if p, err := newestFailure(r, target, func(p CIRunPayload) bool {
			return p.Workflow == workflow && p.FailureSignature == sig
		}); err != nil || p != nil {
			return p, err
		}
	}
	var hasTable int
	if err := r.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='request_words'`).Scan(&hasTable); err != nil || hasTable == 0 {
		return nil, err
	}
	var key string
	if err := r.QueryRow(`SELECT dedup_key FROM request_words WHERE item_id = ?`, itemID).Scan(&key); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	rest, ok := strings.CutPrefix(key, "ci:")
	if !ok {
		return nil, nil
	}
	target, _, _ := strings.Cut(rest, ":")
	return newestFailure(r, target, func(p CIRunPayload) bool {
		return DedupKey(p.Target, p.Workflow, p.FailureSignature) == key
	})
}

// DedupKey is the request dedup key a repair item for one failure carries.
func DedupKey(target, workflow, signature string) string {
	return "ci:" + target + ":" + workflow + ":" + signature
}

func newestFailure(r *store.Reader, target string, match func(CIRunPayload) bool) (*CIRunPayload, error) {
	rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? AND json_extract(payload,'$.target') = ? ORDER BY seq DESC`, EventCIRun, target)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var p CIRunPayload
		if json.Unmarshal([]byte(raw), &p) != nil || !isFailureConclusion(p.Conclusion) || !match(p) {
			continue
		}
		return &p, nil
	}
	return nil, rows.Err()
}

func unescapeSubjectPart(s string) string {
	return strings.NewReplacer("%2F", "/", "%25", "%").Replace(s)
}

func renderBrief(p CIRunPayload, logsDir string) (string, []LogCopy, error) {
	var copies []LogCopy
	localLog := ""
	if p.LogPath != "" {
		if body, err := os.ReadFile(p.LogPath); err == nil {
			name := sanitizeFilenamePart(p.CommitSHA) + "-" + sanitizeFilenamePart(p.RunID) + ".log"
			localLog = filepath.Join(logsDir, name)
			copies = append(copies, LogCopy{Path: localLog, Body: []byte(ScrubSecrets(string(body)))})
		}
	}
	var b strings.Builder
	b.WriteString("## Hosted CI failure\n\n")
	b.WriteString("This item repairs a failure the hosted CI run recorded after the commit passed the local proof. ")
	b.WriteString("The two environments disagree; the commit is not reverted.\n\n")
	fmt.Fprintf(&b, "- Target: %s\n- Workflow: %s\n- Commit: %s\n- Conclusion: %s\n", p.Target, p.Workflow, p.CommitSHA, p.Conclusion)
	if p.FailingJob != "" || p.FailingStep != "" {
		fmt.Fprintf(&b, "- Failing job and step: %s / %s\n", p.FailingJob, p.FailingStep)
	}
	for _, fj := range p.FailingJobs {
		fmt.Fprintf(&b, "- Failing job: %s (step %s, %s)\n", fj.Job, fj.Step, fj.Conclusion)
	}
	if p.FailureSignature != "" {
		fmt.Fprintf(&b, "- Failure signature: %s\n", p.FailureSignature)
	}
	if p.URL != "" {
		fmt.Fprintf(&b, "- Run: %s\n", p.URL)
	}
	if p.FailureSummary != "" {
		fmt.Fprintf(&b, "- Failure summary: %s\n", ScrubSecrets(p.FailureSummary))
	}
	if localLog != "" {
		fmt.Fprintf(&b, "- Scrubbed failure log (read it here; do not read .tillr/): %s\n", localLog)
	} else {
		b.WriteString("- Scrubbed failure log: none was readable when this run was staged; use the run URL above.\n")
	}
	b.WriteString("\nBefore changing code, establish why the local and hosted environments disagree: compare tool and language versions, installed dependencies, environment variables, working-directory and path assumptions, and the workflow definition against what the local gate runs. ")
	b.WriteString("Reproduce the failing step the way the hosted runner does where you can, and say in the report which difference caused it. Fix the cause (code, test, workflow or gate parity), not the symptom.\n")
	return b.String(), copies, nil
}
