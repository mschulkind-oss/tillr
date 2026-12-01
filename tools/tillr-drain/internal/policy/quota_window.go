package policy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// Only the pinned report's header supplies window facts. In particular the footer
// tail can exclude the header, and the model's body cannot invent a window.
func RefusedWindow(rec run.Record) (kind string, fraction float64, reset time.Time, ok bool) {
	kind, fraction, reset, ok, _ = readRefusedWindow(rec)
	return kind, fraction, reset, ok
}

func readRefusedWindow(rec run.Record) (kind string, fraction float64, reset time.Time, ok bool, err error) {
	if rec.State != run.StateExited || rec.ExitCode == nil || *rec.ExitCode == 0 || *rec.ExitCode == AdapterWallExit {
		return "", 0, time.Time{}, false, nil
	}
	var reportRef string
	for _, ref := range rec.ArtifactRefs {
		if ref.Kind == "report" {
			reportRef = ref.Ref
			break
		}
	}
	if reportRef == "" {
		return "", 0, time.Time{}, false, nil
	}
	body, readErr := os.ReadFile(reportRef)
	if readErr != nil {
		return "", 0, time.Time{}, false, fmt.Errorf("reading refused-run report %s: %w", reportRef, readErr)
	}
	headerText, _, delimited := strings.Cut(string(body), "\n---\n")
	if !delimited || !strings.HasPrefix(headerText, "# run report\n") {
		return "", 0, time.Time{}, false, fmt.Errorf("refused-run report %s lacks a run report header", reportRef)
	}
	header := map[string]string{}
	for _, line := range strings.Split(headerText, "\n") {
		key, value, found := strings.Cut(line, ": ")
		if found {
			header[key] = strings.TrimSpace(value)
		}
	}
	kind = header["rate limit kind"]
	if kind == "" || kind == "unknown" || header["status"] != "rejected" {
		return kind, 0, time.Time{}, false, nil
	}
	fraction, parseErr := strconv.ParseFloat(header["fraction"], 64)
	if parseErr != nil || math.IsNaN(fraction) || math.IsInf(fraction, 0) || fraction < 0 {
		return kind, 0, time.Time{}, false, nil
	}
	seconds, parseErr := strconv.ParseInt(header["reset"], 10, 64)
	if parseErr != nil || seconds <= 0 || seconds > math.MaxInt64/1000 {
		return kind, fraction, time.Time{}, false, nil
	}
	return kind, fraction, time.Unix(seconds, 0).UTC(), true, nil
}

func RecordBackendWindow(ctx context.Context, storePath string, now func() time.Time, rec run.Record, policies []*Policy, pausePeers func(*store.Tx, string, string) error) error {
	if rec.Backend == "command" {
		return nil
	}
	kind, fraction, reset, ok, reportErr := readRefusedWindow(rec)
	if reportErr != nil {
		s, err := store.Open(ctx, storePath, true)
		if err != nil {
			return err
		}
		defer s.Close()
		payload := struct {
			Backend string `json:"backend"`
			RunID   string `json:"run_id"`
			Detail  string `json:"detail"`
		}{Backend: rec.Backend, RunID: rec.RunID, Detail: reportErr.Error()}
		return s.WriteTx(ctx, func(tx *store.Tx) error {
			return runhistory.AppendEffectOn(tx, alarms.UnknownBackendStateKind, "backend", rec.Backend, payload, now())
		})
	}
	if !ok || !reset.After(now()) {
		return nil
	}
	peers := QuotaPoolPeers(rec.Backend, policies...)
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		// Settling a durable refusal again must not undo a successful probe.
		// Compare finish events, not just run IDs: a continued run can refuse again.
		var reopened bool
		if err := tx.Reader().QueryRow(`SELECT EXISTS (
			SELECT 1 FROM events WHERE object_type='backend' AND object_id=? AND kind=? AND seq > (
				SELECT max(seq) FROM events WHERE object_type='run' AND object_id=? AND kind=?
			))`, rec.Backend, BackendQuotaReopenedKind, rec.RunID, run.FinishKind).Scan(&reopened); err != nil || reopened {
			return err
		}
		for _, peer := range peers {
			if _, err := tx.Exec(`INSERT INTO backend_windows (backend,kind,fraction,status,reset_at,run_id)
   VALUES (?,?,?,'rejected',?,?) ON CONFLICT(backend) DO UPDATE SET
   kind=excluded.kind,fraction=excluded.fraction,status=excluded.status,reset_at=excluded.reset_at,run_id=excluded.run_id
   WHERE excluded.reset_at >= backend_windows.reset_at`, peer, kind, fraction, reset.UnixMilli(), rec.RunID); err != nil {
				return err
			}
			if pausePeers != nil {
				if err := pausePeers(tx, peer, rec.RunID); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

const BackendQuotaReopenedKind = "drain.backend-quota-reopened"

func init() {
	if err := event.Register(BackendQuotaReopenedKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// The probe event and deletion share one write transaction. The window must
// already exist when the success is recorded; a later refusal can close it anew.
func ReopenBackendWindow(tx *store.Tx, backend string, probeSeq int64, at time.Time) error {
	reopened := struct {
		ProbeSeq int64   `json:"probe_seq"`
		RunID    string  `json:"run_id"`
		Kind     string  `json:"kind"`
		Fraction float64 `json:"fraction"`
		ResetAt  int64   `json:"reset_at"`
	}{ProbeSeq: probeSeq}
	err := tx.QueryRow(`DELETE FROM backend_windows WHERE backend=? AND reset_at>?
		RETURNING run_id,kind,fraction,reset_at`, backend, at.UnixMilli()).Scan(&reopened.RunID, &reopened.Kind, &reopened.Fraction, &reopened.ResetAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return runhistory.AppendEffectOn(tx, BackendQuotaReopenedKind, "backend", backend, reopened, at)
}

func ReadShutBackends(r *store.Reader, at time.Time) (map[string]bool, error) {
	windows, err := ReadBackendWindows(r, at)
	shut := map[string]bool{}
	for name := range windows {
		shut[name] = true
	}
	return shut, err
}

func ReadBackendWindows(r *store.Reader, at time.Time) (map[string]time.Time, error) {
	rows, err := r.Query(`SELECT backend, reset_at FROM backend_windows WHERE reset_at > ?`, at.UnixMilli())
	// A read-only planner can inspect stores created before windows were added.
	if err != nil && strings.Contains(err.Error(), "no such table: backend_windows") {
		return map[string]time.Time{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var name string
		var reset int64
		if err := rows.Scan(&name, &reset); err != nil {
			return nil, err
		}
		out[name] = time.UnixMilli(reset).UTC()
	}
	return out, rows.Err()
}

// A preview never changes the named backend. For a fresh shared seat it
// permits a claim to make the actual choice unless every option is shut.
func (p Policy) SeatMayStart(itemID, seat, name string, shut map[string]bool) bool {
	if _, override := p.Overrides[itemID]; !override && len(p.SeatShares[seat]) > 0 {
		for _, candidate := range p.SeatList(seat) {
			if !shut[candidate] {
				return true
			}
		}
		return false
	}
	return name != "" && !shut[name]
}
