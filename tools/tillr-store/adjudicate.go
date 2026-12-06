package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

const adjudicationRecordKind = "store.adjudication"

type adjudicationReport struct {
	Action         string                `json:"action"`
	Store          string                `json:"store"`
	SnapshotDigest string                `json:"snapshot_digest"`
	Machines       []machineAdjudication `json:"machines"`
	UnmappedCount  int                   `json:"unmapped_count"`
	Applied        bool                  `json:"applied"`
	RefusalReason  string                `json:"refusal_reason,omitempty"`
}

type machineAdjudication struct {
	Machine          string            `json:"machine"`
	Owner            string            `json:"owner"`
	Table            string            `json:"table"`
	StateColumn      string            `json:"state_column"`
	GenerationColumn string            `json:"generation_column"`
	TablePresent     bool              `json:"table_present"`
	Activated        bool              `json:"activated"`
	TriggersPresent  int               `json:"triggers_present"`
	RowCount         int               `json:"row_count"`
	UnmappedCount    int               `json:"unmapped_count"`
	Rows             []rowAdjudication `json:"rows"`
}

type rowAdjudication struct {
	RowID       string            `json:"row_id"`
	Mapped      bool              `json:"mapped"`
	MappedState string            `json:"mapped_state,omitempty"`
	Generation  int64             `json:"generation"`
	Tuple       map[string]string `json:"tuple"`
	Evidence    string            `json:"evidence"`
	Source      string            `json:"source"`
}

type adjudicationInput struct {
	MappedState string `json:"mapped_state"`
	Evidence    string `json:"evidence,omitempty"`
}

func adjudicateFace(args []string) (record.Envelope, int) {
	var submode string
	if len(args) > 0 && (args[0] == "dry-run" || args[0] == "apply") {
		submode = args[0]
		args = args[1:]
	}
	fs := newFlagSet("adjudicate")
	path := fs.String("store", "", "the store to inspect or activate")
	mode := fs.String("mode", submode, "adjudication mode: dry-run or apply")
	machine := fs.String("machine", "", "restrict to one declared machine name")
	snapshot := fs.String("snapshot", "", "expected snapshot_digest from dry-run (apply only)")
	adjudicationsPath := fs.String("adjudications", "", "JSON file mapping machine -> row_id -> {mapped_state, evidence}")
	if code := parseFlags(fs, args); code != record.ExitOK {
		return record.Envelope{}, code
	}
	if *path == "" {
		return record.Envelope{}, usagef("adjudicate needs --store <path>")
	}
	if *mode != "dry-run" && *mode != "apply" {
		return record.Envelope{}, usagef("adjudicate needs dry-run or apply (subcommand or --mode)")
	}
	machines, err := selectMachines(*machine)
	if err != nil {
		return record.Envelope{}, usagef("%v", err)
	}
	overrides, err := loadAdjudicationOverrides(*adjudicationsPath)
	if err != nil {
		return record.Envelope{}, usagef("%v", err)
	}

	ctx := context.Background()
	if *mode == "dry-run" {
		s, err := store.OpenRead(ctx, *path)
		if err != nil {
			return record.Envelope{}, openFailure(err)
		}
		defer s.Close()
		var rep adjudicationReport
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var inspectErr error
			rep, inspectErr = inspectMachines(r, *path, "dry-run", machines, overrides)
			return inspectErr
		}); err != nil {
			return record.Envelope{}, storeFailure(err)
		}
		return adjudicationEnvelope(rep), record.ExitOK
	}

	s, err := store.OpenMigrated(ctx, *path)
	if err != nil {
		return record.Envelope{}, openFailure(err)
	}
	defer s.Close()

	var rep adjudicationReport
	var refused bool
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var inspectErr error
		rep, inspectErr = inspectMachines(tx.Reader(), *path, "apply", machines, overrides)
		if inspectErr != nil {
			return inspectErr
		}
		if *snapshot != "" && rep.SnapshotDigest != *snapshot {
			refused = true
			rep.RefusalReason = fmt.Sprintf("snapshot changed: expected %s, got %s", *snapshot, rep.SnapshotDigest)
			return errAdjudicationRefused
		}
		if rep.UnmappedCount > 0 {
			refused = true
			rep.RefusalReason = fmt.Sprintf("%d unmapped row(s) must be adjudicated before trigger activation (OQ-TSM4)", rep.UnmappedCount)
			return errAdjudicationRefused
		}
		now := time.Now().UTC().UnixMilli()
		for i, m := range machines {
			ma := rep.Machines[i]
			for _, row := range ma.Rows {
				if row.Source == "adjudication-file" {
					q := fmt.Sprintf("UPDATE %s SET %s = ? WHERE %s = ?", m.Table, m.StateColumn, m.IDColumn)
					if _, err := tx.Exec(q, row.MappedState, row.RowID); err != nil {
						return fmt.Errorf("adjudicating %s %s: %w", m.Name, row.RowID, err)
					}
				}
				if _, err := tx.Exec(
					`INSERT INTO machine_adjudications (machine_name, row_id, mapped_state, evidence, adjudicated_at)
					 VALUES (?, ?, ?, ?, ?)
					 ON CONFLICT(machine_name, row_id) DO UPDATE SET
					   mapped_state = excluded.mapped_state,
					   evidence = excluded.evidence,
					   adjudicated_at = excluded.adjudicated_at`,
					m.Name, row.RowID, row.MappedState, row.Evidence, now,
				); err != nil {
					return fmt.Errorf("recording adjudication %s %s: %w", m.Name, row.RowID, err)
				}
			}
			for _, trig := range m.Triggers {
				if _, err := tx.Exec(trig); err != nil {
					return fmt.Errorf("installing trigger for %s: %w", m.Name, err)
				}
			}
			if _, err := tx.Exec(
				`INSERT INTO machine_activations (machine_name, table_name, activated_at, snapshot_digest)
				 VALUES (?, ?, ?, ?)
				 ON CONFLICT(machine_name) DO UPDATE SET
				   table_name = excluded.table_name,
				   activated_at = excluded.activated_at,
				   snapshot_digest = excluded.snapshot_digest`,
				m.Name, m.Table, now, rep.SnapshotDigest,
			); err != nil {
				return fmt.Errorf("recording activation for %s: %w", m.Name, err)
			}
			rep.Machines[i].Activated = true
			rep.Machines[i].TriggersPresent = len(m.Triggers)
		}
		rep.Applied = true
		return nil
	})
	if err != nil {
		if refused || errors.Is(err, errAdjudicationRefused) {
			fmt.Fprintf(os.Stderr, "tillr-store: %s\n", rep.RefusalReason)
			return adjudicationEnvelope(rep), record.ExitNegative
		}
		return record.Envelope{}, storeFailure(err)
	}
	return adjudicationEnvelope(rep), record.ExitOK
}

var errAdjudicationRefused = errors.New("adjudication refused")

func adjudicationEnvelope(rep adjudicationReport) record.Envelope {
	raw, err := json.Marshal(rep)
	if err != nil {
		panic(err)
	}
	return record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          adjudicationRecordKind,
		ID:            newID(),
		Producer:      record.Producer{System: record.System, Utility: utility, Version: version},
		CreatedAt:     time.Now().UTC(),
		Payload:       raw,
	}
}

func selectMachines(name string) ([]store.MachineSpec, error) {
	all := store.RegisteredMachines()
	if name == "" {
		return all, nil
	}
	for _, m := range all {
		if m.Name == name {
			return []store.MachineSpec{m}, nil
		}
	}
	names := make([]string, len(all))
	for i, m := range all {
		names[i] = m.Name
	}
	return nil, fmt.Errorf("unknown machine %q: want one of %s", name, strings.Join(names, ", "))
}

func loadAdjudicationOverrides(path string) (map[string]map[string]adjudicationInput, error) {
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading adjudications %s: %w", path, err)
	}
	var out map[string]map[string]adjudicationInput
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("parsing adjudications %s: %w", path, err)
	}
	return out, nil
}

func inspectMachines(r *store.Reader, storePath, action string, machines []store.MachineSpec, overrides map[string]map[string]adjudicationInput) (adjudicationReport, error) {
	rep := adjudicationReport{
		Action:   action,
		Store:    storePath,
		Machines: make([]machineAdjudication, 0, len(machines)),
	}
	h := sha256.New()
	var headSeq int64
	if err := r.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&headSeq); err == nil {
		fmt.Fprintf(h, "head_seq=%d\n", headSeq)
	}

	for _, m := range machines {
		ma, err := inspectOneMachine(r, m, overrides[m.Name])
		if err != nil {
			return adjudicationReport{}, err
		}
		rep.UnmappedCount += ma.UnmappedCount
		rep.Machines = append(rep.Machines, ma)

		fmt.Fprintf(h, "machine=%s table=%s present=%v rows=%d\n", m.Name, m.Table, ma.TablePresent, len(ma.Rows))
		for _, row := range ma.Rows {
			keys := make([]string, 0, len(row.Tuple))
			for k := range row.Tuple {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			fmt.Fprintf(h, "  row=%s gen=%d", row.RowID, row.Generation)
			for _, k := range keys {
				fmt.Fprintf(h, " %s=%s", k, row.Tuple[k])
			}
			fmt.Fprintln(h)
		}
	}
	rep.SnapshotDigest = hex.EncodeToString(h.Sum(nil))
	return rep, nil
}

func inspectOneMachine(r *store.Reader, m store.MachineSpec, overrides map[string]adjudicationInput) (machineAdjudication, error) {
	ma := machineAdjudication{
		Machine:          m.Name,
		Owner:            m.Owner,
		Table:            m.Table,
		StateColumn:      m.StateColumn,
		GenerationColumn: m.GenerationColumn,
		Rows:             []rowAdjudication{},
	}
	var tableCount int
	if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, m.Table).Scan(&tableCount); err != nil {
		return ma, err
	}
	ma.TablePresent = tableCount > 0

	var actCount int
	if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='machine_activations'`).Scan(&actCount); err == nil && actCount > 0 {
		var n int
		if err := r.QueryRow(`SELECT count(*) FROM machine_activations WHERE machine_name=?`, m.Name).Scan(&n); err == nil {
			ma.Activated = n > 0
		}
	}
	if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='trigger' AND tbl_name=? AND name LIKE ?`, m.Table, m.Table+"_sm_%").Scan(&ma.TriggersPresent); err != nil {
		return ma, err
	}
	if !ma.TablePresent {
		return ma, nil
	}

	cols, err := tableColumns(r, m.Table)
	if err != nil {
		return ma, err
	}
	if !cols[m.IDColumn] {
		return ma, fmt.Errorf("machine %s: table %s lacks id column %s", m.Name, m.Table, m.IDColumn)
	}

	auxCols := auxiliaryColumnsForTable(m.Table, cols)
	selectCols := []string{fmt.Sprintf("CAST(%s AS TEXT)", m.IDColumn)}
	if cols[m.StateColumn] {
		selectCols = append(selectCols, fmt.Sprintf("COALESCE(CAST(%s AS TEXT), '')", m.StateColumn))
	} else {
		selectCols = append(selectCols, "''")
	}
	if cols[m.GenerationColumn] {
		selectCols = append(selectCols, fmt.Sprintf("COALESCE(%s, 0)", m.GenerationColumn))
	} else {
		selectCols = append(selectCols, "0")
	}
	for _, ac := range auxCols {
		selectCols = append(selectCols, fmt.Sprintf("COALESCE(CAST(%s AS TEXT), '')", ac))
	}

	query := fmt.Sprintf("SELECT %s FROM %s ORDER BY %s", strings.Join(selectCols, ", "), m.Table, m.IDColumn)
	rows, err := r.Query(query)
	if err != nil {
		return ma, err
	}
	defer rows.Close()

	for rows.Next() {
		var rowID, stateVal string
		var gen int64
		auxVals := make([]string, len(auxCols))
		dest := make([]any, 0, 3+len(auxCols))
		dest = append(dest, &rowID, &stateVal, &gen)
		for i := range auxCols {
			dest = append(dest, &auxVals[i])
		}
		if err := rows.Scan(dest...); err != nil {
			return ma, err
		}
		tuple := map[string]string{m.StateColumn: stateVal}
		for i, ac := range auxCols {
			tuple[ac] = auxVals[i]
		}
		ra := rowAdjudication{
			RowID:      rowID,
			Generation: gen,
			Tuple:      tuple,
		}
		if ov, ok := overrides[rowID]; ok && slices.Contains(m.States, ov.MappedState) {
			ra.Mapped = true
			ra.MappedState = ov.MappedState
			ra.Source = "adjudication-file"
			ra.Evidence = ov.Evidence
			if ra.Evidence == "" {
				ra.Evidence = fmt.Sprintf("explicit adjudication to %q from %s=%q", ov.MappedState, m.StateColumn, stateVal)
			}
		} else if cols[m.StateColumn] && slices.Contains(m.States, stateVal) {
			ra.Mapped = true
			ra.MappedState = stateVal
			ra.Source = "column"
			ra.Evidence = fmt.Sprintf("%s=%q, %s=%d", m.StateColumn, stateVal, m.GenerationColumn, gen)
		} else {
			ra.Mapped = false
			ra.Source = "unmapped"
			if !cols[m.StateColumn] {
				ra.Evidence = fmt.Sprintf("column %s.%s missing", m.Table, m.StateColumn)
			} else {
				ra.Evidence = fmt.Sprintf("unmapped %s=%q", m.StateColumn, stateVal)
			}
			ma.UnmappedCount++
		}
		ma.Rows = append(ma.Rows, ra)
	}
	if err := rows.Err(); err != nil {
		return ma, err
	}
	ma.RowCount = len(ma.Rows)
	return ma, nil
}

func tableColumns(r *store.Reader, table string) (map[string]bool, error) {
	rows, err := r.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		cols[name] = true
	}
	return cols, rows.Err()
}

func auxiliaryColumnsForTable(table string, cols map[string]bool) []string {
	var wanted []string
	switch table {
	case "items":
		wanted = []string{"underlying_state", "waiting_on"}
	case "runs":
		wanted = []string{"state", "exit_code"}
	case "lanes":
		wanted = []string{"state", "run_id"}
	case "holds":
		wanted = []string{"cause"}
	case "candidate_records", "landing_claims":
		wanted = []string{"kind"}
	}
	var present []string
	for _, c := range wanted {
		if cols[c] {
			present = append(present, c)
		}
	}
	return present
}
