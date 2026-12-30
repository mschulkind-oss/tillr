package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/tools/statemap/export"
	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
	"github.com/mschulkind-oss/tillr/tools/statemap/verify"
)

const (
	statemapTraceLimit = 20
	statemapStepLimit  = 50
)

func statemapSnapshotFace(args []string, out io.Writer) int {
	fs := newFlagSet("statemap-snapshot")
	root := fs.String("root", "", "canonical graph root (default: current Git root or directory)")
	path := fs.String("store", "", "existing Tillr SQLite store to read (required)")
	if code := parseFlags(fs, args); code != record.ExitOK {
		if code == helpExit {
			return record.ExitOK
		}
		return code
	}
	if *path == "" {
		return usagef("statemap-snapshot requires --store PATH")
	}
	data, err := captureStatemapSnapshot(context.Background(), *root, *path)
	if err != nil {
		return storeFailure(err)
	}
	if _, err := out.Write(data); err != nil {
		return storeFailure(fmt.Errorf("writing statemap snapshot: %w", err))
	}
	return record.ExitOK
}

func captureStatemapSnapshot(ctx context.Context, root, path string) ([]byte, error) {
	machines, err := verify.LoadCanonical(root, "", nil)
	if err != nil {
		return nil, err
	}
	baseline, err := definition.ForReader(nil)
	if err != nil {
		return nil, err
	}
	if err := checkSnapshotItemGraph(machines, baseline.Parsed); err != nil {
		return nil, err
	}

	s, err := store.OpenRead(ctx, path)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var ov export.Overlay
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		ov, err = readStatemapSnapshot(r, baseline)
		return err
	})
	if err != nil {
		return nil, err
	}
	ov.Version = export.OverlayVersion
	ov.Digest = export.GraphDigest(machines)
	data, err := json.Marshal(ov)
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')
	if _, err := export.ParseOverlay(bytes.NewReader(data), machines); err != nil {
		return nil, err
	}
	return data, nil
}

func checkSnapshotItemGraph(machines []*spec.Machine, d definition.Definition) error {
	for _, m := range machines {
		if m.Name != "item" {
			continue
		}
		mismatch := fmt.Errorf("canonical item graph does not match the default %s lifecycle", d.Name)
		if len(m.States) != len(d.States) || len(m.Transitions) != len(d.Transitions) {
			return mismatch
		}
		seen := make(map[string]bool, len(m.States))
		for _, st := range m.States {
			if seen[st.Name] || !slices.Contains(d.States, st.Name) || st.Held ||
				st.Initial != (st.Name == d.States[0] || st.Name == d.Ready) ||
				st.Terminal != slices.Contains(d.Finished, st.Name) {
				return mismatch
			}
			seen[st.Name] = true
		}
		edges := make(map[definition.Transition]bool, len(m.Transitions))
		for _, tr := range m.Transitions {
			edge := definition.Transition{From: tr.From, To: tr.To}
			if edges[edge] || !slices.Contains(d.Transitions, edge) {
				return mismatch
			}
			edges[edge] = true
		}
		return nil
	}
	return fmt.Errorf("canonical graph has no item machine")
}

func readStatemapSnapshot(r *store.Reader, baseline definition.Record) (export.Overlay, error) {
	current, err := definition.ForReader(r)
	if err != nil {
		return export.Overlay{}, err
	}
	var items, traced, observations int
	ov := export.Overlay{
		CapturedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Items:      &items,
	}
	var hasItems bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'items')`).Scan(&hasItems); err != nil {
		return ov, err
	}
	// A custom charter has an item total but no projection onto the default graph.
	if current.SHA256 != baseline.SHA256 {
		if hasItems {
			err = r.QueryRow(`SELECT count(*) FROM items`).Scan(&items)
		}
		return ov, err
	}
	ov.Traced, ov.Observations = &traced, &observations
	states := baseline.Parsed.States
	counts := make(map[string]int, len(states))
	if hasItems {
		rows, err := r.Query(`SELECT state, count(*) FROM items GROUP BY state`)
		if err != nil {
			return ov, err
		}
		defer rows.Close()
		for rows.Next() {
			var state string
			var count int
			if err := rows.Scan(&state, &count); err != nil {
				return ov, err
			}
			if !slices.Contains(states, state) {
				return ov, fmt.Errorf("store item state is not in the default item graph")
			}
			counts[state] = count
			items += count
		}
		if err := rows.Err(); err != nil {
			return ov, err
		}
	}
	machine := export.OverlayMachine{Name: "item"}
	for _, state := range states {
		count := counts[state]
		machine.Counts = append(machine.Counts, export.OverlayCount{State: state, Count: &count})
	}
	if items > 0 {
		machine.Traces, err = readStatemapTraces(r, states)
		if err != nil {
			return ov, err
		}
		traced = len(machine.Traces)
		for _, tr := range machine.Traces {
			observations += len(tr.Steps)
		}
	}
	ov.Machines = []export.OverlayMachine{machine}
	return ov, nil
}

func readStatemapTraces(r *store.Reader, states []string) ([]export.OverlayTrace, error) {
	// Earlier observations may belong to a different charter. Do not infer their
	// meaning from the current one, even if the state names happen to overlap.
	var since int64
	if err := r.QueryRow(`SELECT coalesce(max(seq), 0) FROM events WHERE kind IN (?, ?)`, definition.SetEvent, definition.LegacySetEvent).Scan(&since); err != nil {
		return nil, err
	}
	stateJSON, err := json.Marshal(states)
	if err != nil {
		return nil, err
	}
	rows, err := r.Query(`SELECT item_id FROM items ORDER BY updated_at DESC, item_id ASC LIMIT ?`, statemapTraceLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var traces []export.OverlayTrace
	var idBytes int
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if len(id) > export.MaxOverlayBytes-idBytes {
			return nil, fmt.Errorf("overlay exceeds %d bytes", export.MaxOverlayBytes)
		}
		idBytes += len(id)
		steps, err := readStatemapSteps(r, id, since, string(stateJSON))
		if err != nil {
			return nil, err
		}
		traces = append(traces, export.OverlayTrace{ID: id, Steps: steps})
	}
	return traces, rows.Err()
}

func readStatemapSteps(r *store.Reader, id string, since int64, states string) ([]export.OverlayStep, error) {
	// item.ApplyWithReceipt and the item lifecycle writers record full item states
	// in item.add/item.update. The event seq is the provenance, not an inferred
	// transition. SQLite projects only the allowlisted state; Go never reads payloads.
	rows, err := r.Query(`SELECT seq, json_extract(payload, '$.state') AS observed_state
		FROM events
		WHERE object_id = ? AND seq > ? AND object_type = 'item' AND kind IN ('item.add', 'item.update')
		  AND observed_state IN (SELECT value FROM json_each(?))
		ORDER BY seq DESC LIMIT ?`, id, since, states, statemapStepLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	steps := make([]export.OverlayStep, 0)
	for rows.Next() {
		var step export.OverlayStep
		if err := rows.Scan(&step.Seq, &step.State); err != nil {
			return nil, err
		}
		steps = append(steps, step)
	}
	slices.Reverse(steps)
	return steps, rows.Err()
}
