package run

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// PreflightRefusedFile is the marker an adapter's brief preflight writes into the side-duty
// directory when it refuses the brief before any provider session starts (refuse_preflight in
// backends/preflight.sh). Its text is the refusal message, kept as the visible evidence.
const PreflightRefusedFile = "preflight-refused"

// preflightRefused reports whether a run was refused by its adapter's brief preflight: the
// marker exists and the run ended as a plain exit 2 with no other ending. Neither the marker
// alone nor an exit 2 alone exempts a run.
func preflightRefused(sideDutyDir, state, endCause string, exitCode *int) bool {
	if state != StateExited || endCause != EndNormalExit || exitCode == nil || *exitCode != 2 {
		return false
	}
	info, err := os.Stat(filepath.Join(sideDutyDir, PreflightRefusedFile))
	return err == nil && info.Mode().IsRegular()
}

// sessionIDCollisionLaunch recognizes Claude's pre-model collision. No stream or usage
// exists in this ending, so extractors have nothing to measure and must not raise alarms
// for an expected launch recovery.
func sessionIDCollisionLaunch(state, endCause string, exitCode *int, stderrTail string) bool {
	if state != StateExited || endCause != EndNormalExit || exitCode == nil || *exitCode == 0 {
		return false
	}
	text := strings.ToLower(stderrTail)
	return strings.Contains(text, "error: session id ") && strings.Contains(text, " is already in use")
}

func wallTimedOut(state, endCause string, exitCode *int) bool {
	if state == StateTimedOut || endCause == EndTimeLimit {
		return true
	}
	return exitCode != nil && *exitCode == 124
}

// recordRunSideDuties records the run's side-duty outcomes. A refused, wall-timed-out, or pre-model
// collision had no complete provider session, so no spend, stream, usage, harness or evidence
// extraction ran for it and none is recorded as failed; only the adapter's own
// failures.tsv entries are kept.
func recordRunSideDuties(ctx context.Context, s *store.Store, at time.Time, backend, state, sideDutyDir string, usage *Usage, spendNote string, reportBody []byte, harnessErr, extSetErr error, refused bool, command ...string) {
	if s == nil {
		return
	}
	failed := map[string]string{}
	if raw, err := os.ReadFile(filepath.Join(sideDutyDir, "failures.tsv")); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			duty, detail, ok := strings.Cut(line, "\t")
			if !ok || duty == "" {
				continue
			}
			if prev := failed[duty]; prev != "" {
				failed[duty] = prev + "; " + detail
			} else {
				failed[duty] = detail
			}
		}
	}

	if !refused {
		if backend != "command" && state != StateFailedToStart {
			agyTokensOnly := isAgyBackend(backend, command...) && usage != nil && usage.Tokens != nil
			if !agyTokensOnly && (spendNote != "" || usage == nil) {
				detail := spendNote
				if detail == "" {
					detail = "backend reported no spend measurement"
				}
				failed["spend-extract"] = detail
			} else {
				failed["spend-extract"] = ""
			}

			if _, exists := failed["shell-trace"]; !exists {
				failed["shell-trace"] = ""
			}
		}

		if state != StateFailedToStart {
			var evidenceErrs []string
			if harnessErr != nil && (!os.IsNotExist(harnessErr) || backend == "pi") {
				evidenceErrs = append(evidenceErrs, fmt.Sprintf("harness: %v", harnessErr))
			}
			if extSetErr != nil && (!os.IsNotExist(extSetErr) || backend == "pi") {
				evidenceErrs = append(evidenceErrs, fmt.Sprintf("extension-set: %v", extSetErr))
			}
			if len(evidenceErrs) > 0 {
				failed["run-evidence"] = strings.Join(evidenceErrs, "; ")
			} else if backend == "pi" {
				failed["run-evidence"] = ""
			}
		}

		if backend == "pi" && state != StateFailedToStart {
			if _, exists := failed["harness-record"]; !exists {
				failed["harness-record"] = ""
			}
			if _, exists := failed["compile-cache"]; !exists {
				failed["compile-cache"] = ""
			}
		}

		if len(reportBody) > 0 {
			unparseable, unknownFields := inspectReportSideDuties(string(reportBody), backend, command...)
			if unparseable > 0 {
				failed["stream-parse"] = fmt.Sprintf("stream had %d unparseable line(s)", unparseable)
			} else {
				failed["stream-parse"] = ""
			}
			if len(unknownFields) > 0 {
				failed["usage-extract"] = fmt.Sprintf("report missing %s", strings.Join(unknownFields, ", "))
			} else if backend != "command" {
				failed["usage-extract"] = ""
			}
		}

	}

	if len(failed) == 0 {
		return
	}
	_ = s.WriteTx(ctx, func(tx *store.Tx) error {
		for duty, detail := range failed {
			if err := appendRunSideDuty(tx, at, duty, detail); err != nil {
				return err
			}
		}
		return nil
	})
}

func isAgyBackend(backend string, command ...string) bool {
	candidates := append([]string{backend}, command...)
	for _, candidate := range candidates {
		name := strings.ToLower(strings.TrimSpace(candidate))
		if name == "agy" || strings.HasPrefix(name, "agy-") {
			return true
		}
		base := strings.ToLower(filepath.Base(strings.TrimSpace(candidate)))
		if base == "run-agy" {
			return true
		}
	}
	return false
}

func inspectReportSideDuties(report, backend string, command ...string) (unparseable int, unknownFields []string) {
	header, _, _ := strings.Cut(report, "\n---")
	reportBackend := ""
	for _, line := range strings.Split(header, "\n") {
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(strings.ToLower(key))
		val = strings.TrimSpace(val)
		switch key {
		case "backend":
			if reportBackend == "" {
				reportBackend = val
			}
		case "unparseable lines":
			if n, err := strconv.Atoi(val); err == nil && n > 0 {
				unparseable = n
			}
		case "tokens", "cost usd":
			if backend != "command" && val == "unknown" {
				unknownFields = append(unknownFields, key)
			}
		}
	}

	agy := isAgyBackend(backend, command...)
	if reportBackend != "" {
		agy = agy || isAgyBackend(reportBackend)
	}
	if agy {
		filtered := unknownFields[:0]
		for _, field := range unknownFields {
			if field != "cost usd" {
				filtered = append(filtered, field)
			}
		}
		unknownFields = filtered
	}
	return unparseable, unknownFields
}

func appendRunSideDuty(tx *store.Tx, at time.Time, duty, detail string) error {
	var activeDetail string
	err := tx.Reader().QueryRow(`SELECT coalesce(json_extract(payload,'$.detail'), '')
FROM events
WHERE kind = ? AND coalesce(object_id, '') = ?
 AND seq > COALESCE((
   SELECT MAX(c.seq) FROM events c
   WHERE c.kind = ? AND coalesce(c.object_id, '') = ?
 ), 0)
ORDER BY seq DESC LIMIT 1`, SideDutyFailedKind, duty, SideDutyClearedKind, duty).Scan(&activeDetail)
	active := err == nil
	if detail == "" {
		if !active {
			return nil
		}
		_, err = tx.Append(event.Event{
			Kind:       SideDutyClearedKind,
			ObjectType: "duty",
			ObjectID:   &duty,
			At:         at,
			Payload:    []byte("{}"),
		})
		return err
	}
	if active && activeDetail == detail {
		return nil
	}
	payload, err := json.Marshal(map[string]any{"duty": duty, "detail": detail})
	if err != nil {
		return err
	}
	_, err = tx.Append(event.Event{
		Kind:       SideDutyFailedKind,
		ObjectType: "duty",
		ObjectID:   &duty,
		At:         at,
		Payload:    payload,
	})
	return err
}
