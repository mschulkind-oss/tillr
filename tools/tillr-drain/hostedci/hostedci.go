// Package hostedci reads each hosted CI target's status for read-only surfaces
// (tillr drain why and the Observatory). It writes nothing to the store.
package hostedci

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// ProbeError is an active drain.ci-probe-error state: the latest probe
// transition for the target is an error with no later drain.ci-probe-ok.
type ProbeError struct {
	Reason   string `json:"reason"`
	ExitCode int    `json:"exit_code"`
	Since    string `json:"since,omitempty"`
}

// Target is the read-only hosted CI status of one target, derived from
// the recorded events and the published ref. It writes nothing.
type Target struct {
	Target           string      `json:"target"`
	Configured       bool        `json:"configured"`
	PublishedRef     string      `json:"published_ref,omitempty"`
	Conclusion       string      `json:"conclusion,omitempty"`
	CommitSHA        string      `json:"commit_sha,omitempty"`
	Workflow         string      `json:"workflow,omitempty"`
	URL              string      `json:"url,omitempty"`
	FailureSignature string      `json:"failure_signature,omitempty"`
	ObservedAt       string      `json:"observed_at,omitempty"`
	InFlight         *int        `json:"in_flight_commits"`
	ProbeError       *ProbeError `json:"probe_error,omitempty"`
}

// The event kinds and payload fields below mirror internal/ciwatch; this package keeps
// its own copies so a read-only surface (the Observatory) links no watcher code.
// TestKindsMatchWatcher pins the kind strings to the watcher's constants.
const (
	eventCIRun        = "drain.ci-run"
	eventCIProbeError = "drain.ci-probe-error"
	eventCIProbeOK    = "drain.ci-probe-ok"
)

type runPayload struct {
	PublishedRef     string `json:"published_ref"`
	CommitSHA        string `json:"commit_sha"`
	Workflow         string `json:"workflow"`
	URL              string `json:"url"`
	ObservedAt       string `json:"observed_at"`
	Conclusion       string `json:"conclusion"`
	FailureSignature string `json:"failure_signature"`
}

type probeErrorPayload struct {
	ExitCode   int    `json:"exit_code"`
	Reason     string `json:"reason"`
	ObservedAt string `json:"observed_at"`
}

var hostedKinds = []any{eventCIRun, eventCIProbeError, eventCIProbeOK}

// Read answers one Target per configured [[ci.target]] and per
// target that has CI events, sorted by name. It answers nil when no target is
// configured and no CI event exists, so a repository without hosted CI shows nothing.
// root may be empty: configuration and the in-flight count are then not read.
func Read(ctx context.Context, r *store.Reader, root string) ([]Target, error) {
	configured := map[string]settings.CITarget{}
	if root != "" {
		if s, err := settings.Read(root); err == nil {
			for _, t := range s.CI.Targets {
				configured[t.Name] = t
			}
		}
	}
	names := map[string]bool{}
	for name := range configured {
		names[name] = true
	}
	rows, err := r.Query(`SELECT DISTINCT json_extract(payload,'$.target') FROM events WHERE kind IN (?,?,?)`, hostedKinds...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var name sql.NullString
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return nil, err
		}
		if name.Valid && name.String != "" {
			names[name.String] = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(names) == 0 {
		return nil, nil
	}
	var out []Target
	for _, name := range slices.Sorted(maps.Keys(names)) {
		t := Target{Target: name}
		cfg, isConfigured := configured[name]
		t.Configured = isConfigured
		t.PublishedRef = cfg.PublishedRef
		if err := readLatestRun(r, &t); err != nil {
			return nil, err
		}
		if err := readProbeState(r, &t); err != nil {
			return nil, err
		}
		if isConfigured {
			t.InFlight = unsettledCommits(ctx, root, cfg, t.CommitSHA)
		}
		out = append(out, t)
	}
	return out, nil
}

func readLatestRun(r *store.Reader, t *Target) error {
	var raw string
	err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? AND json_extract(payload,'$.target') = ? ORDER BY seq DESC LIMIT 1`, eventCIRun, t.Target).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	var p runPayload
	if json.Unmarshal([]byte(raw), &p) != nil {
		return nil
	}
	t.Conclusion, t.CommitSHA, t.Workflow = p.Conclusion, p.CommitSHA, p.Workflow
	t.URL, t.FailureSignature, t.ObservedAt = p.URL, p.FailureSignature, p.ObservedAt
	if t.PublishedRef == "" {
		t.PublishedRef = p.PublishedRef
	}
	return nil
}

func readProbeState(r *store.Reader, t *Target) error {
	var kind, raw string
	err := r.QueryRow(`SELECT kind, payload FROM events WHERE kind IN (?,?) AND json_extract(payload,'$.target') = ? ORDER BY seq DESC LIMIT 1`, eventCIProbeError, eventCIProbeOK, t.Target).Scan(&kind, &raw)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if kind != eventCIProbeError {
		return nil
	}
	var p probeErrorPayload
	if json.Unmarshal([]byte(raw), &p) != nil {
		return nil
	}
	t.ProbeError = &ProbeError{Reason: p.Reason, ExitCode: p.ExitCode, Since: p.ObservedAt}
	return nil
}

// unsettledCommits counts the commits on the target's published ref that no recorded
// run covers yet: those after the latest recorded commit, or the tip alone when no run
// is recorded. nil means the ref or its history could not be read.
func unsettledCommits(ctx context.Context, root string, target settings.CITarget, lastSHA string) *int {
	tip, ok, err := resolvePublishedRef(ctx, root, target)
	if err != nil || !ok {
		return nil
	}
	if lastSHA == "" || lastSHA == tip {
		n := 0
		if lastSHA == "" {
			n = 1
		}
		return &n
	}
	out, err := exec.CommandContext(ctx, "git", "-C", gitDir(root, target), "rev-list", "--count", lastSHA+".."+tip).Output()
	if err != nil {
		return nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return nil
	}
	return &n
}

// Line is the one-line human summary of the target's hosted CI status.
func (t Target) Line() string {
	var b strings.Builder
	fmt.Fprintf(&b, "hosted ci %s:", t.Target)
	if t.Conclusion == "" {
		b.WriteString(" no completed run recorded")
	} else {
		b.WriteString(" " + t.Conclusion)
		if t.Workflow != "" {
			b.WriteString(" (" + t.Workflow + ")")
		}
		if sha := t.CommitSHA; sha != "" {
			b.WriteString(" at " + shortSHA(sha))
		}
		if t.FailureSignature != "" {
			b.WriteString(", signature " + t.FailureSignature)
		}
		if t.URL != "" {
			b.WriteString(", " + t.URL)
		}
	}
	if t.InFlight != nil {
		fmt.Fprintf(&b, "; %d commit(s) in flight", *t.InFlight)
	}
	if t.ProbeError != nil {
		fmt.Fprintf(&b, "; probe error: %s (exit %d)", t.ProbeError.Reason, t.ProbeError.ExitCode)
		if t.ProbeError.Since != "" {
			if at, err := time.Parse(time.RFC3339, t.ProbeError.Since); err == nil {
				b.WriteString(" since " + at.UTC().Format(time.RFC3339))
			}
		}
	}
	return b.String()
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func gitDir(root string, target settings.CITarget) string {
	switch {
	case target.GitDir == "":
		return root
	case filepath.IsAbs(target.GitDir):
		return target.GitDir
	}
	return filepath.Join(root, target.GitDir)
}

// resolvePublishedRef resolves the target's published ref to a commit; false when absent.
func resolvePublishedRef(ctx context.Context, root string, target settings.CITarget) (string, bool, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", gitDir(root, target), "rev-parse", "--verify", "--quiet", target.PublishedRef+"^{commit}").Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
			return "", false, nil
		}
		return "", false, err
	}
	sha := strings.TrimSpace(string(out))
	return sha, sha != "", nil
}
