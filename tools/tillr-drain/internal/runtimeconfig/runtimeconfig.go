package runtimeconfig

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/store"
)

// ChangedKind is the event appended by every runtime-config mutation.
const ChangedKind = "drain.config-changed"

// The runtime-config keys an operator may set. seat_profile is the stored policy
// selection that predates this set.
const (
	OrdinaryLanes = "ordinary_lanes"
	ExpressLanes  = "express_lanes"
	PolicyPath    = "policy_path"
	BackendCaps   = "backend_caps"
	SeatCaps      = "seat_caps"
	WorkCaps      = "work_caps"
	SeatProfile   = "seat_profile"
)

// Keys lists every operator-settable key in display order.
var Keys = []string{OrdinaryLanes, ExpressLanes, PolicyPath, BackendCaps, SeatCaps, WorkCaps, SeatProfile}

// Groups maps a `config --reset` group name to the keys it clears.
var Groups = map[string][]string{
	"lanes":   {OrdinaryLanes},
	"express": {ExpressLanes},
	"policy":  {PolicyPath, SeatProfile},
	"alloc":   {BackendCaps, SeatCaps, WorkCaps},
	"all":     Keys,
}

// Row is one stored override.
type Row struct {
	Key       string `json:"key"`
	Value     any    `json:"value"`
	Source    string `json:"source"`
	UpdatedAt string `json:"updated_at"`
	UpdatedBy string `json:"updated_by"`
}

// Validate reports whether valueJSON is a legal value for key.
func Validate(key string, valueJSON []byte) error {
	switch key {
	case OrdinaryLanes, ExpressLanes:
		var n int
		if err := json.Unmarshal(valueJSON, &n); err != nil || n < 0 {
			return fmt.Errorf("%s must be an integer of zero or more, got %s", key, valueJSON)
		}
	case PolicyPath:
		var s string
		if err := json.Unmarshal(valueJSON, &s); err != nil || s == "" {
			return fmt.Errorf("%s must be a non-empty path string, got %s", key, valueJSON)
		}
	case BackendCaps, SeatCaps, WorkCaps:
		var m map[string]*int
		if err := json.Unmarshal(valueJSON, &m); err != nil || m == nil {
			return fmt.Errorf("%s must be an object of per-key caps (null clears one), got %s", key, valueJSON)
		}
		for name, c := range m {
			if c != nil && *c < 0 {
				return fmt.Errorf("%s cap for %q must be zero or more", key, name)
			}
		}
	case SeatProfile:
		var m map[string]any
		if err := json.Unmarshal(valueJSON, &m); err != nil || m == nil {
			return fmt.Errorf("%s must be an object, got %s", key, valueJSON)
		}
	default:
		return fmt.Errorf("unknown runtime config key %q", key)
	}
	return nil
}

func decode(raw string) any {
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return raw
	}
	return v
}

func emit(tx *store.Tx, key string, previous, value any, source, actor string, loopPresent bool, at time.Time) error {
	return runhistory.AppendEffectOn(tx, ChangedKind, "drain-config", key, map[string]any{
		"key": key, "previous": previous, "value": value, "source": source, "updated_by": actor, "loop_present": loopPresent,
	}, at)
}

// Set stores value under key as an operator override and appends one event.
// It reports whether the stored value changed; an unchanged value writes nothing.
func Set(ctx context.Context, storePath, key string, value any, actor string, at time.Time, loopPresent bool) (bool, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return false, err
	}
	if err := Validate(key, body); err != nil {
		return false, err
	}
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return false, err
	}
	defer s.Close()
	changed := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(storelog.RuntimeConfigSchema); err != nil {
			return err
		}
		var prevRaw string
		hadPrev := true
		if err := tx.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, key).Scan(&prevRaw); errors.Is(err, sql.ErrNoRows) {
			hadPrev = false
		} else if err != nil {
			return err
		}
		if hadPrev && sameJSON(prevRaw, body) {
			return nil
		}
		if _, err := tx.Exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by)
VALUES(?,?,'operator',?,?) ON CONFLICT(key) DO UPDATE SET
value_json=excluded.value_json,source=excluded.source,updated_at=excluded.updated_at,updated_by=excluded.updated_by`, key, string(body), at.UTC().Format(time.RFC3339Nano), actor); err != nil {
			return err
		}
		var previous any
		if hadPrev {
			previous = decode(prevRaw)
		}
		changed = true
		return emit(tx, key, previous, decode(string(body)), "operator", actor, loopPresent, at)
	})
	return changed, err
}

func sameJSON(a string, b []byte) bool {
	var x, y bytes.Buffer
	if json.Compact(&x, []byte(a)) != nil || json.Compact(&y, b) != nil {
		return a == string(b)
	}
	return x.String() == y.String()
}

// Reset deletes the named override rows in one transaction and appends one
// event per deleted row carrying the cleared previous value. It returns the
// keys that held a row.
func Reset(ctx context.Context, storePath string, keys []string, actor string, at time.Time, loopPresent bool) ([]string, error) {
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var cleared []string
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(storelog.RuntimeConfigSchema); err != nil {
			return err
		}
		for _, key := range keys {
			var prevRaw string
			if err := tx.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, key).Scan(&prevRaw); errors.Is(err, sql.ErrNoRows) {
				continue
			} else if err != nil {
				return err
			}
			if _, err := tx.Exec(`DELETE FROM drain_runtime_config WHERE key=?`, key); err != nil {
				return err
			}
			cleared = append(cleared, key)
			if err := emit(tx, key, decode(prevRaw), nil, "operator", actor, loopPresent, at); err != nil {
				return err
			}
		}
		return nil
	})
	return cleared, err
}

// Read returns every stored override of the supported keys. A missing store or
// table is an empty answer, because read-only callers open stores unmigrated.
func Read(ctx context.Context, storePath string) (map[string]Row, error) {
	rows := map[string]Row{}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return rows, nil
		}
		return nil, err
	}
	defer s.Close()
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var exists bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_runtime_config')`).Scan(&exists); err != nil || !exists {
			return err
		}
		q, err := r.Query(`SELECT key, value_json, source, updated_at, updated_by FROM drain_runtime_config`)
		if err != nil {
			return err
		}
		defer q.Close()
		for q.Next() {
			var row Row
			var raw string
			if err := q.Scan(&row.Key, &raw, &row.Source, &row.UpdatedAt, &row.UpdatedBy); err != nil {
				return err
			}
			if !contains(row.Key) {
				continue
			}
			row.Value = decode(raw)
			rows[row.Key] = row
		}
		return q.Err()
	})
	return rows, err
}

func contains(key string) bool {
	i := sort.SearchStrings(sortedKeys, key)
	return i < len(sortedKeys) && sortedKeys[i] == key
}

var sortedKeys = func() []string {
	k := append([]string(nil), Keys...)
	sort.Strings(k)
	return k
}()
