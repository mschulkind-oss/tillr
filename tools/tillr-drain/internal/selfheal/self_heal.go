package selfheal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// RetryBy marks retry authorizations recorded automatically by the drain
// self-healer for interrupted run-unjudged and run-link-missing runs.
const RetryBy = "drain:self-heal"

const drainBuildHashField = "drain_build_hash"

// MarshalItemFaultPayload marshals f as JSON and stamps drain_build_hash on
// settle-failed faults when buildHash is non-empty.
func MarshalItemFaultPayload(f runhistory.ItemFault, buildHash string) ([]byte, error) {
	raw, err := json.Marshal(f)
	if err != nil {
		return nil, err
	}
	if f.Reason != runhistory.ReasonSettleFailed || buildHash == "" {
		return raw, nil
	}
	fields := map[string]any{}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	fields[drainBuildHashField] = buildHash
	return json.Marshal(fields)
}

func shortBuildHash(h string) string {
	if h == "" {
		return "unknown"
	}
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// isInfraSettleFault reports whether a settle-failed fault is an infrastructure
// settlement error eligible for automatic clearing when the tillr-drain binary
// build hash changes (as opposed to an explicit worker/content boundary violation).
func isInfraSettleFault(f runhistory.ItemFault) bool {
	if f.Reason != runhistory.ReasonSettleFailed {
		return false
	}
	if strings.Contains(f.Detail, "violated its read_only worktree boundary twice") {
		return false
	}
	return true
}

func preUpgradeInfraSettleFaults(r *store.Reader, currentHash string, named bool) ([]struct {
	fault        runhistory.ItemFault
	recordedHash string
}, error) {
	faults, err := runhistory.ReadItemFaults(r)
	if err != nil {
		return nil, err
	}
	var out []struct {
		fault        runhistory.ItemFault
		recordedHash string
	}
	for _, f := range faults {
		if !isInfraSettleFault(f) {
			continue
		}
		var recordedHash string
		if f.Seq > 0 {
			_ = r.QueryRow(
				`SELECT COALESCE(json_extract(payload, '$.`+drainBuildHashField+`'), '') FROM events WHERE seq = ?`,
				f.Seq,
			).Scan(&recordedHash)
		}
		if recordedHash == currentHash {
			continue
		}
		if recordedHash == "" && !named {
			continue
		}
		out = append(out, struct {
			fault        runhistory.ItemFault
			recordedHash string
		}{fault: f, recordedHash: recordedHash})
	}
	return out, nil
}

// ReleasePreUpgradeSettleFaults clears infra settle-failed holds recorded under an
// earlier tillr-drain binary build hash so upgraded loops automatically re-settle
// without requiring manual clear-fault loops.
func ReleasePreUpgradeSettleFaults(ctx context.Context, storePath, currentHash string, named bool, at time.Time, reportf func(string, ...any)) error {
	if storePath == "" || currentHash == "" {
		return nil
	}
	r, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return err
	}
	toClear, err := func() (int, error) {
		var n int
		err := r.ReadTx(ctx, func(rd *store.Reader) error {
			list, err := preUpgradeInfraSettleFaults(rd, currentHash, named)
			if err != nil {
				return err
			}
			n = len(list)
			return nil
		})
		return n, err
	}()
	r.Close()
	if err != nil || toClear == 0 {
		return err
	}
	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		return err
	}
	defer st.Close()
	var cleared []struct {
		fault        runhistory.ItemFault
		recordedHash string
	}
	err = st.WriteTx(ctx, func(tx *store.Tx) error {
		current, err := preUpgradeInfraSettleFaults(tx.Reader(), currentHash, named)
		if err != nil {
			return err
		}
		for _, entry := range current {
			if err := runhistory.ClearItemFaultWithTx(tx, entry.fault, at, "drain", map[string]any{
				"cleared_by_build_hash": currentHash,
				"previous_build_hash":   entry.recordedHash,
			}); err != nil {
				return err
			}
			cleared = append(cleared, entry)
		}
		return nil
	})
	if err == nil && reportf != nil {
		for _, entry := range cleared {
			reportf("loop: cleared pre-upgrade %s hold on %s (build %s -> %s)\n",
				entry.fault.Reason, entry.fault.ItemID, shortBuildHash(entry.recordedHash), shortBuildHash(currentHash))
		}
	}
	return err
}

func isInterruptedEndCause(endCause string) bool {
	switch endCause {
	case run.EndSignal, run.EndLeaseReclaimed, run.EndRestart, run.EndInterrupted, run.EndFailedToStart:
		return true
	default:
		return false
	}
}

type selfHealCandidate struct {
	itemID      string
	runID       string
	ack         string
	reasonClass string
	why         string
}

// countSelfHealRetriesSinceReset counts automatic RetryBy authorizations for
// itemID recorded after the latest non-self-heal reset (human retry or item amendment),
// ensuring automatic self-healing stays bounded by the attempt circuit breaker even
// though AuthorizeRetry writes a retries row.
func countSelfHealRetriesSinceReset(r *store.Reader, itemID string) (int, error) {
	var lastResetMS int64
	if hasRetries, err := runhistory.TableExists(r, "retries"); err == nil && hasRetries {
		var ts sql.NullInt64
		if err := r.QueryRow(
			`SELECT MAX(requested_at) FROM retries WHERE item_id = ? AND requested_by != ?`,
			itemID, RetryBy,
		).Scan(&ts); err != nil {
			return 0, err
		}
		if ts.Valid && ts.Int64 > lastResetMS {
			lastResetMS = ts.Int64
		}
	}
	if hasAmends, err := runhistory.TableExists(r, "request_amendments"); err == nil && hasAmends {
		var ts sql.NullInt64
		if err := r.QueryRow(
			`SELECT MAX(created_at) FROM request_amendments WHERE item_id = ?`,
			itemID,
		).Scan(&ts); err != nil {
			return 0, err
		}
		if ts.Valid && ts.Int64 > lastResetMS {
			lastResetMS = ts.Int64
		}
	}
	var evTS sql.NullInt64
	if err := r.QueryRow(
		`SELECT MAX(ts) FROM events WHERE object_id = ? AND kind IN ('item.request-amended', 'item.edited', ?)`,
		itemID, item.VerdictsWithdrawnKind,
	).Scan(&evTS); err != nil {
		return 0, err
	}
	if evTS.Valid && evTS.Int64 > lastResetMS {
		lastResetMS = evTS.Int64
	}
	hasRetries, err := runhistory.TableExists(r, "retries")
	if err != nil || !hasRetries {
		return 0, err
	}
	var count int
	if err := r.QueryRow(
		`SELECT COUNT(*) FROM retries WHERE item_id = ? AND requested_by = ? AND requested_at > ?`,
		itemID, RetryBy, lastResetMS,
	).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

// InterruptedHealHost supplies loop callbacks needed by SelfHealInterruptedRuns.
type InterruptedHealHost struct {
	Now               func() time.Time
	ReadActivePending func(*store.Reader) (map[string]bool, error)
	AuthorizeRetry    func(ctx context.Context, tx *store.Tx, itemID, runID, by, why, ack string, at time.Time) error
	Reportf           func(string, ...any)
}

// SelfHealInterruptedRuns automatically authorizes retries for open in-queue items
// whose latest terminal run was interrupted, and for run-unjudged runs that need another
// attempt before they can be judged. It skips runs with a refusal, landing, or gate
// verdict and respects the per-item attempt circuit breaker.
func SelfHealInterruptedRuns(ctx context.Context, s *store.Store, at time.Time, host InterruptedHealHost) (int, error) {
	if s == nil {
		return 0, nil
	}
	var candidates []selfHealCandidate
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		iRows, err := r.Query(`SELECT item_id FROM items WHERE state = ? ORDER BY item_id`, drainmodel.StateInQueue)
		if err != nil {
			return err
		}
		var queued []string
		for iRows.Next() {
			var id string
			if err := iRows.Scan(&id); err != nil {
				iRows.Close()
				return err
			}
			queued = append(queued, id)
		}
		if err := iRows.Err(); err != nil {
			iRows.Close()
			return err
		}
		iRows.Close()
		if len(queued) == 0 {
			return nil
		}

		faults, err := runhistory.ReadItemFaults(r)
		if err != nil {
			return err
		}
		activePending, err := host.ReadActivePending(r)
		if err != nil {
			return err
		}
		cbStates, err := runhistory.ReadCircuitBreakerStatesForItems(r, queued)
		if err != nil {
			return err
		}
		hasRetries, err := runhistory.TableExists(r, "retries")
		if err != nil {
			return err
		}
		hasLandings, err := runhistory.TableExists(r, "landings")
		if err != nil {
			return err
		}

		for _, itemID := range queued {
			if _, held := faults[itemID]; held {
				continue
			}
			if activePending[itemID] {
				continue
			}
			// Skip if item still has any non-terminal run row.
			var activeCount int
			if err := r.QueryRow(
				`SELECT COUNT(*) FROM runs WHERE item_id = ? AND state = ?`,
				itemID, run.StateRunning,
			).Scan(&activeCount); err != nil {
				return err
			}
			if activeCount > 0 {
				continue
			}

			var (
				rec      run.Record
				exitCode sql.NullInt64
				refs     string
			)
			err := r.QueryRow(
				`SELECT run_id, backend, state, COALESCE(end_cause, ''), exit_code, COALESCE(artifact_refs, '[]')
				   FROM runs
				  WHERE item_id = ? AND state IN (?, ?, ?)
				  ORDER BY started_at DESC, event_seq DESC, rowid DESC LIMIT 1`,
				itemID, run.StateExited, run.StateFailedToStart, run.StateTimedOut,
			).Scan(&rec.RunID, &rec.Backend, &rec.State, &rec.EndCause, &exitCode, &refs)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			if exitCode.Valid {
				code := int(exitCode.Int64)
				rec.ExitCode = &code
			}
			// Command workflow nodes failing to start are deterministic command-faults
			// (e.g. missing executable), not interrupted agent runs.
			if rec.Backend == "command" {
				continue
			}

			// Skip if already authorized for retry on this latest run.
			if hasRetries {
				var exists bool
				if err := r.QueryRow(
					`SELECT EXISTS(SELECT 1 FROM retries WHERE item_id = ? AND supersedes_run_id = ?)`,
					itemID, rec.RunID,
				).Scan(&exists); err != nil {
					return err
				}
				if exists {
					continue
				}
			}

			// Skip if the run already has a refusal, landing, or gate verdict.
			var hasRefusal bool
			if err := r.QueryRow(
				`SELECT EXISTS(SELECT 1 FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ?)`,
				storelog.RefusalKind, rec.RunID,
			).Scan(&hasRefusal); err != nil {
				return err
			}
			if hasRefusal {
				continue
			}
			if hasLandings {
				var hasLanding bool
				if err := r.QueryRow(
					`SELECT EXISTS(SELECT 1 FROM landings WHERE run_id = ?)`,
					rec.RunID,
				).Scan(&hasLanding); err != nil {
					return err
				}
				if hasLanding {
					continue
				}
			}
			judged, _, err := runhistory.RunGateResult(r, rec.RunID)
			if err != nil {
				return err
			}
			if judged {
				continue
			}

			interrupted := isInterruptedEndCause(rec.EndCause)
			if !interrupted {
				var lastKind string
				if err := r.QueryRow(
					`SELECT kind FROM events WHERE object_type = 'run' AND object_id = ? AND kind IN (?, ?) ORDER BY seq DESC LIMIT 1`,
					rec.RunID, runhistory.LoopOrphanedKind, run.ResumeKind,
				).Scan(&lastKind); err == nil && lastKind == runhistory.LoopOrphanedKind {
					interrupted = true
				}
			}
			var artifactRefs []run.ArtifactRef
			if refs != "" {
				_ = json.Unmarshal([]byte(refs), &artifactRefs)
			}
			class := policy.ClassifyAttempt(rec, policy.LogTail(artifactRefs))
			var nodeUnjudged bool
			if err := r.QueryRow(`SELECT EXISTS(
 SELECT 1 FROM node_runs WHERE item_id=? AND attempt=(SELECT MAX(attempt) FROM node_runs WHERE item_id=?) AND outcome='unjudged'
)`, itemID, itemID).Scan(&nodeUnjudged); err != nil {
				return err
			}
			if !interrupted && class != policy.AttemptUnjudged && !nodeUnjudged {
				continue
			}

			// Respect the per-item attempt circuit breaker and bound automatic self-heals.
			if cb := cbStates[itemID]; cb.Tripped {
				continue
			}
			selfHeals, err := countSelfHealRetriesSinceReset(r, itemID)
			if err != nil {
				return err
			}
			if selfHeals >= runhistory.DefaultCircuitBreakerMaxFailedAttempts {
				continue
			}

			if class == policy.AttemptUnjudged || nodeUnjudged {
				why := "automatic self-heal: retrying interrupted run-unjudged run"
				if !interrupted {
					why = "automatic judging: retrying run-unjudged run to produce judgeable work"
				}
				ack := ""
				if class == policy.AttemptUnjudged {
					ack = runhistory.RetryAckUnjudged
				}
				candidates = append(candidates, selfHealCandidate{
					itemID:      itemID,
					runID:       rec.RunID,
					ack:         ack,
					reasonClass: drainmodel.ReasonRunUnjudged,
					why:         why,
				})
			} else {
				candidates = append(candidates, selfHealCandidate{
					itemID:      itemID,
					runID:       rec.RunID,
					ack:         "",
					reasonClass: drainmodel.ReasonRunLinkMissing,
					why:         "automatic self-heal: retrying interrupted run-link-missing run",
				})
			}
		}
		return nil
	}); err != nil {
		return 0, err
	}
	if len(candidates) == 0 {
		return 0, nil
	}

	if at.IsZero() && host.Now != nil {
		at = host.Now().UTC()
	}
	healed := 0
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, c := range candidates {
			if err := host.AuthorizeRetry(ctx, tx, c.itemID, c.runID, RetryBy, c.why, c.ack, at); err != nil {
				// Best-effort: if state changed concurrently or AuthorizeRetry refuses
				// (e.g. already authorized or state moved), skip without failing the pass.
				continue
			}
			healed++
			if host.Reportf != nil {
				host.Reportf("loop: self-healed %s on %s (run %s): authorized automatic retry\n", c.reasonClass, c.itemID, c.runID)
			}
		}
		return nil
	}); err != nil {
		return 0, err
	}
	return healed, nil
}
