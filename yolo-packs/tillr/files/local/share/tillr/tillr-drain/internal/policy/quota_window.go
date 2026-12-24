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
	"github.com/mschulkind-oss/tillr-drain/schema"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	BackendClosureOpen   = "open"
	BackendClosureClosed = "closed"
)

// DeclaredBackendClosureMachine returns the state machine governing backend_windows.
func DeclaredBackendClosureMachine() statemachine.Declaration {
	return schema.DeclaredBackendClosureMachine()
}

// Only the pinned report's header supplies window facts. In particular the footer
// tail can exclude the header, and the model's body cannot invent a window.
func RefusedWindow(rec run.Record) (kind string, fraction float64, reset time.Time, ok bool) {
	kind, fraction, reset, ok, _ = readRefusedWindow(rec)
	return kind, fraction, reset, ok
}

func readRefusedWindow(rec run.Record) (kind string, fraction float64, reset time.Time, ok bool, err error) {
	// Claude can report an API 429 in stream-json while its CLI still exits 0. The
	// pinned rejected-window headers below are the refusal evidence; process status
	// alone must not turn that into a silent, missing-output answer.
	if rec.State != run.StateExited || rec.ExitCode == nil || *rec.ExitCode == AdapterWallExit {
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
		var finishSeq int64
		if err := tx.Reader().QueryRow(`SELECT coalesce(max(seq), 0) FROM events
			WHERE object_type='run' AND object_id=? AND kind=?`, rec.RunID, run.FinishKind).Scan(&finishSeq); err != nil {
			return err
		}
		var recorded bool
		if err := tx.Reader().QueryRow(`SELECT EXISTS (
			SELECT 1 FROM events WHERE object_type='run' AND object_id=? AND kind=?
			AND json_extract(payload, '$.finish_seq')=?
		)`, rec.RunID, BackendQuotaRefusedKind, finishSeq).Scan(&recorded); err != nil {
			return err
		}
		if !recorded {
			refusal := struct {
				Backend   string `json:"backend"`
				ResetAt   int64  `json:"reset_at"`
				FinishSeq int64  `json:"finish_seq"`
			}{Backend: rec.Backend, ResetAt: reset.UnixMilli(), FinishSeq: finishSeq}
			if err := runhistory.AppendEffectOn(tx, BackendQuotaRefusedKind, "run", rec.RunID, refusal, now()); err != nil {
				return err
			}
		}
		for _, peer := range peers {
			if err := closeBackendWindowTx(tx, peer, kind, fraction, reset, rec.RunID, now()); err != nil {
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

func closeBackendWindowTx(tx *store.Tx, backend, kind string, fraction float64, reset time.Time, runID string, at time.Time) error {
	var state string
	var gen, existingReset int64
	err := tx.QueryRow(`SELECT closure_state, window_gen, reset_at FROM backend_windows WHERE backend=?`, backend).Scan(&state, &gen, &existingReset)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.Exec(`INSERT INTO backend_windows (backend,kind,fraction,status,reset_at,run_id,closure_state,window_gen)
			VALUES (?,?,?,'rejected',?,?,?,1)`, backend, kind, fraction, reset.UnixMilli(), runID, BackendClosureClosed)
		return err
	}
	if err != nil {
		return err
	}
	switch state {
	case BackendClosureOpen:
		if err := statemachine.TransitionTx(tx, DeclaredBackendClosureMachine(), statemachine.Request{
			ID: backend, From: BackendClosureOpen, To: BackendClosureClosed, ExpectedGen: gen, At: at,
		}); err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE backend_windows SET kind=?, fraction=?, status='rejected', reset_at=?, run_id=? WHERE backend=?`,
			kind, fraction, reset.UnixMilli(), runID, backend)
		return err
	case BackendClosureClosed:
		if reset.UnixMilli() >= existingReset {
			_, err = tx.Exec(`UPDATE backend_windows SET kind=?, fraction=?, status='rejected', reset_at=?, run_id=?, window_gen=window_gen+1 WHERE backend=?`,
				kind, fraction, reset.UnixMilli(), runID, backend)
			return err
		}
		return nil
	default:
		return fmt.Errorf("backend_windows %s has unknown closure_state %q", backend, state)
	}
}

const (
	BackendQuotaRefusedKind  = "drain.backend-quota-refused"
	BackendQuotaReopenedKind = "drain.backend-quota-reopened"
)

func init() {
	if err := event.Register(BackendQuotaRefusedKind, drainmodel.Utility); err != nil {
		panic(err)
	}
	if err := event.Register(BackendQuotaReopenedKind, drainmodel.Utility); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn(drainmodel.Utility, "backend_windows", "window_gen", "INTEGER NOT NULL DEFAULT 1"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn(drainmodel.Utility, "backend_windows", "closure_state", "TEXT NOT NULL DEFAULT 'closed'"); err != nil {
		panic(err)
	}
	if err := statemachine.RegisterMachine(drainmodel.Utility, "backend_closure", DeclaredBackendClosureMachine()); err != nil {
		panic(err)
	}
}

// ReopenBackendWindow transitions a closed backend window to open on probe success.
// It checks the current window_gen via the declared Backend closure machine.
func ReopenBackendWindow(tx *store.Tx, backend string, probeSeq int64, at time.Time) error {
	var state string
	var gen int64
	err := tx.QueryRow(`SELECT closure_state, window_gen FROM backend_windows WHERE backend=?`, backend).Scan(&state, &gen)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && state != BackendClosureClosed) {
		return nil
	}
	if err != nil {
		return err
	}
	return ReopenBackendWindowWithGen(tx, backend, gen, probeSeq, at)
}

// ReopenBackendWindowWithGen transitions closed -> open only when window_gen matches expectedGen.
// Stale generations are refused with *statemachine.RefusalError.
func ReopenBackendWindowWithGen(tx *store.Tx, backend string, expectedGen, probeSeq int64, at time.Time) error {
	reopened := struct {
		ProbeSeq  int64   `json:"probe_seq"`
		RunID     string  `json:"run_id"`
		Kind      string  `json:"kind"`
		Fraction  float64 `json:"fraction"`
		ResetAt   int64   `json:"reset_at"`
		WindowGen int64   `json:"window_gen"`
	}{ProbeSeq: probeSeq, WindowGen: expectedGen}
	err := tx.QueryRow(`SELECT run_id, kind, fraction, reset_at FROM backend_windows WHERE backend=?`, backend).
		Scan(&reopened.RunID, &reopened.Kind, &reopened.Fraction, &reopened.ResetAt)
	if errors.Is(err, sql.ErrNoRows) {
		return &statemachine.RefusalError{
			Table:  "backend_windows",
			Req:    statemachine.Request{ID: backend, From: BackendClosureClosed, To: BackendClosureOpen, ExpectedGen: expectedGen, At: at},
			Reason: "row is not at the expected state and generation",
		}
	}
	if err != nil {
		return err
	}
	if err := statemachine.TransitionTx(tx, DeclaredBackendClosureMachine(), statemachine.Request{
		ID: backend, From: BackendClosureClosed, To: BackendClosureOpen, ExpectedGen: expectedGen, At: at,
	}); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE backend_windows SET status='open' WHERE backend=?`, backend); err != nil {
		return err
	}
	return runhistory.AppendEffectOn(tx, BackendQuotaReopenedKind, "backend", backend, reopened, at)
}

// ExpireBackendWindow transitions closed -> open when the window's reset_at has passed
// and window_gen matches expectedGen. Stale window_gen or unexpired timers are refused.
func ExpireBackendWindow(tx *store.Tx, backend string, expectedGen int64, at time.Time) error {
	var resetAt int64
	err := tx.QueryRow(`SELECT reset_at FROM backend_windows WHERE backend=?`, backend).Scan(&resetAt)
	if errors.Is(err, sql.ErrNoRows) {
		return &statemachine.RefusalError{
			Table:  "backend_windows",
			Req:    statemachine.Request{ID: backend, From: BackendClosureClosed, To: BackendClosureOpen, ExpectedGen: expectedGen, At: at},
			Reason: "row is not at the expected state and generation",
		}
	}
	if err != nil {
		return err
	}
	if resetAt > at.UnixMilli() {
		return &statemachine.RefusalError{
			Table:  "backend_windows",
			Req:    statemachine.Request{ID: backend, From: BackendClosureClosed, To: BackendClosureOpen, ExpectedGen: expectedGen, At: at},
			Reason: "window reset_at has not expired",
		}
	}
	return statemachine.TransitionTx(tx, DeclaredBackendClosureMachine(), statemachine.Request{
		ID: backend, From: BackendClosureClosed, To: BackendClosureOpen, ExpectedGen: expectedGen, At: at,
	})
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
	query := `SELECT backend, reset_at FROM backend_windows WHERE reset_at > ?`
	args := []any{at.UnixMilli()}
	if hasClosure, err := hasBackendClosureState(r); err == nil && hasClosure {
		query = `SELECT backend, reset_at FROM backend_windows WHERE closure_state = ? AND reset_at > ?`
		args = []any{BackendClosureClosed, at.UnixMilli()}
	}
	rows, err := r.Query(query, args...)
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

func hasBackendClosureState(r *store.Reader) (bool, error) {
	rows, err := r.Query(`PRAGMA table_info(backend_windows)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == "closure_state" {
			return true, nil
		}
	}
	return false, rows.Err()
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
