package watch

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr/settings"
)

// telemetrySeqOffset partitions telemetry.db sequence numbers above state.db's
// events.seq range so cross-tier observations remain strictly ordered and
// never collide with state.db baselines or alert_episodes.last_seq.
const telemetrySeqOffset int64 = 1 << 60

func telemetryDBPath(stateDBPath string) string {
	if stateDBPath == "" {
		return ""
	}
	stateDir := filepath.Dir(stateDBPath)
	if filepath.Base(stateDir) == ".tillr" {
		repoRoot := filepath.Dir(stateDir)
		if path, err := settings.Tier2Path(repoRoot, "telemetry.db", os.Getenv); err == nil && path != "" {
			return path
		}
	}
	return filepath.Join(stateDir, "telemetry.db")
}

func telemetryDBExists(stateDBPath string) bool {
	p := telemetryDBPath(stateDBPath)
	if p == "" {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func isTelemetryKind(kind string) bool {
	switch kind {
	case "drain.loop-pass", "drain.process-cpu", "drain.tmp-usage",
		"drain.capacity", "drain.slot-idle", "drain.slot-idle-cleared", "drain.store-busy",
		"drain.cutoff-stalled", "drain.cutoff-stalled-cleared",
		"drain.cgroup-pids", "drain.read-face-timing", "drain.fast-gate-timing":
		return true
	default:
		return false
	}
}

func filterTelemetryKinds(kinds []string) []string {
	var out []string
	for _, k := range kinds {
		if isTelemetryKind(k) {
			out = append(out, k)
		}
	}
	return out
}

func readTelemetryObservations(ctx context.Context, stateDBPath string, sinceMillis, untilMillis int64, kinds []string, allowedKeys map[string]struct{}) ([]Observation, error) {
	telKinds := filterTelemetryKinds(kinds)
	if len(telKinds) == 0 || !telemetryDBExists(stateDBPath) {
		return nil, nil
	}
	telPath := telemetryDBPath(stateDBPath)
	if abs, err := filepath.Abs(telPath); err == nil {
		telPath = abs
	}
	u := url.URL{Scheme: "file", OmitHost: true, Path: filepath.ToSlash(telPath)}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "query_only(ON)")
	q.Add("_pragma", "busy_timeout(5000)")
	u.RawQuery = q.Encode()

	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("watch: opening telemetry.db: %w", err)
	}
	defer db.Close()

	args := make([]any, 0, 2+len(telKinds))
	args = append(args, sinceMillis, untilMillis)
	for _, k := range telKinds {
		args = append(args, k)
	}
	columnRows, err := db.QueryContext(ctx, `SELECT name FROM pragma_table_info('telemetry_samples')`)
	if err != nil {
		return nil, fmt.Errorf("watch: inspecting telemetry_samples: %w", err)
	}
	columns := make(map[string]bool)
	for columnRows.Next() {
		var name string
		if err := columnRows.Scan(&name); err != nil {
			_ = columnRows.Close()
			return nil, fmt.Errorf("watch: scanning telemetry_samples columns: %w", err)
		}
		columns[name] = true
	}
	if err := columnRows.Close(); err != nil {
		return nil, fmt.Errorf("watch: closing telemetry_samples columns: %w", err)
	}
	if err := columnRows.Err(); err != nil {
		return nil, fmt.Errorf("watch: inspecting telemetry_samples: %w", err)
	}
	seqColumn, tsColumn := "seq", "ts"
	objectTypeColumn, objectIDColumn := "object_type", "object_id"
	if columns["id"] && columns["ts_ms"] {
		seqColumn, tsColumn = "id", "ts_ms"
		if columns["seq"] {
			seqColumn = "COALESCE(NULLIF(seq, 0), id)"
		}
		if columns["ts"] {
			tsColumn = "COALESCE(NULLIF(ts, 0), ts_ms)"
		}
	}
	if !columns["object_type"] {
		objectTypeColumn = "''"
	}
	if !columns["object_id"] {
		objectIDColumn = "''"
	}
	query := `SELECT ` + seqColumn + `, ` + tsColumn + `, kind, ` + objectTypeColumn + `, ` + objectIDColumn + `, payload FROM telemetry_samples
 WHERE ` + tsColumn + ` >= ? AND ` + tsColumn + ` <= ? AND kind IN (?` + strings.Repeat(",?", len(telKinds)-1) + `) ORDER BY ` + seqColumn + ` ASC`
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		if isMissingTableError(err, "telemetry_samples") || errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("watch: querying telemetry_samples: %w", err)
	}
	defer rows.Close()

	var out []Observation
	for rows.Next() {
		var (
			obs     Observation
			rawSeq  int64
			objType sql.NullString
			objID   sql.NullString
			raw     []byte
		)
		if err := rows.Scan(&rawSeq, &obs.TS, &obs.Kind, &objType, &objID, &raw); err != nil {
			return nil, fmt.Errorf("watch: scanning telemetry_samples: %w", err)
		}
		obs.Seq = telemetrySeqOffset + rawSeq
		if objType.String == "" {
			objType.Valid = false
		}
		if objID.String == "" {
			objID.Valid = false
		}
		if err := decodeTillrObservationPayload(&obs, sql.NullString{}, objType, objID, sql.NullInt64{}, raw, allowedKeys); err != nil {
			return nil, err
		}
		out = append(out, obs)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("watch: iterating telemetry_samples: %w", err)
	}
	return out, nil
}

func excludeTelemetryCoveredState(state, telemetry []Observation) []Observation {
	if len(telemetry) == 0 {
		return state
	}
	covered := make(map[string]bool)
	for _, obs := range telemetry {
		covered[obs.Kind] = true
	}
	out := make([]Observation, 0, len(state))
	for _, obs := range state {
		if !covered[obs.Kind] {
			out = append(out, obs)
		}
	}
	return out
}

func mergeObservationsByTime(primary, secondary []Observation) []Observation {
	if len(secondary) == 0 {
		return primary
	}
	if len(primary) == 0 {
		return secondary
	}
	merged := make([]Observation, 0, len(primary)+len(secondary))
	merged = append(merged, primary...)
	merged = append(merged, secondary...)
	slices.SortStableFunc(merged, func(a, b Observation) int {
		if c := cmp.Compare(a.TS, b.TS); c != 0 {
			return c
		}
		return cmp.Compare(a.Seq, b.Seq)
	})
	return merged
}

func sameObservationList(a, b []Observation) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Seq != b[i].Seq || a[i].TS != b[i].TS || a[i].Kind != b[i].Kind {
			return false
		}
	}
	return true
}
