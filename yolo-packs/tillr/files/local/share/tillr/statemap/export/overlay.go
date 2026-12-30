package export

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
)

// MaxOverlayBytes bounds the size of an overlay snapshot accepted by ParseOverlay.
const MaxOverlayBytes = 8 << 20

// OverlayVersion is the only overlay wire version this exporter accepts.
const OverlayVersion = 1

// graphSchema names the versioned canonical-graph digest document.
const graphSchema = "statemap-graph/1"

// Overlay is a read-only snapshot bound to one canonical graph digest. Absent
// counts are unavailable, never zero.
type Overlay struct {
	Version      int              `json:"version"`
	Digest       string           `json:"digest"`
	CapturedAt   string           `json:"captured_at"`
	Items        *int             `json:"items,omitempty"`
	Traced       *int             `json:"traced,omitempty"`
	Observations *int             `json:"observations,omitempty"`
	Machines     []OverlayMachine `json:"machines,omitempty"`
}

// OverlayMachine carries per-state counts and sparse observed traces for one machine.
type OverlayMachine struct {
	Name   string         `json:"name"`
	Counts []OverlayCount `json:"counts,omitempty"`
	Traces []OverlayTrace `json:"traces,omitempty"`
}

// OverlayCount is the snapshot count of one state. Count is a pointer so that
// an omitted count is rejected rather than read as zero.
type OverlayCount struct {
	State string `json:"state"`
	Count *int   `json:"count"`
}

// OverlayTrace is one sparse observed path; steps are in ascending sequence order.
type OverlayTrace struct {
	ID    string        `json:"id"`
	Steps []OverlayStep `json:"steps"`
}

// OverlayStep is one observed state at a committed event sequence.
type OverlayStep struct {
	Seq   int64  `json:"seq"`
	State string `json:"state"`
}

type digestDoc struct {
	Schema   string          `json:"schema"`
	Machines []digestMachine `json:"machines"`
}

type digestMachine struct {
	Name        string             `json:"name"`
	States      []digestState      `json:"states"`
	Transitions []digestTransition `json:"transitions"`
	Slots       []digestSlot       `json:"slots"`
}

type digestState struct {
	Name     string `json:"name"`
	Initial  bool   `json:"initial"`
	Terminal bool   `json:"terminal"`
	Held     bool   `json:"held"`
}

type digestTransition struct {
	From          string   `json:"from"`
	Event         string   `json:"event"`
	To            string   `json:"to"`
	SpawnMachine  string   `json:"spawn_machine,omitempty"`
	SpawnEntry    string   `json:"spawn_entry,omitempty"`
	SpawnSlot     string   `json:"spawn_slot,omitempty"`
	AwaitSlot     string   `json:"await_slot,omitempty"`
	AwaitOutcomes []string `json:"await_outcomes,omitempty"`
}

type digestSlot struct {
	Name     string   `json:"name"`
	Machine  string   `json:"machine"`
	Entry    string   `json:"entry"`
	Outcomes []string `json:"outcomes"`
	Deadline string   `json:"deadline,omitempty"`
}

// sortByJSON orders values by their canonical JSON encoding, so the digest does
// not depend on declaration order or file layout.
func sortByJSON[T any](xs []T) {
	keys := make([]string, len(xs))
	for i, x := range xs {
		b, _ := json.Marshal(x)
		keys[i] = string(b)
	}
	idx := make([]int, len(xs))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return keys[idx[a]] < keys[idx[b]] })
	out := make([]T, len(xs))
	for i, j := range idx {
		out[i] = xs[j]
	}
	copy(xs, out)
}

func sortedMachines(machines []*spec.Machine) []*spec.Machine {
	out := append([]*spec.Machine{}, machines...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// GraphDigest returns the versioned digest of the canonical graph. It hashes,
// per machine and independent of file layout and declaration order: the machine
// name, every state with its initial, terminal and held flags, every transition
// with its spawn and await (composition) semantics, and every slot declaration.
func GraphDigest(machines []*spec.Machine) string {
	doc := digestDoc{Schema: graphSchema}
	for _, m := range sortedMachines(machines) {
		dm := digestMachine{Name: m.Name}
		for _, s := range m.States {
			dm.States = append(dm.States, digestState{Name: s.Name, Initial: s.Initial, Terminal: s.Terminal, Held: s.Held})
		}
		sortByJSON(dm.States)
		for _, tr := range m.Transitions {
			dt := digestTransition{From: tr.From, Event: tr.Event, To: tr.To}
			if tr.Spawns != nil {
				dt.SpawnMachine = tr.Spawns.Machine
				dt.SpawnEntry = tr.Spawns.Entry
				dt.SpawnSlot = tr.Spawns.Slot
			}
			if tr.Awaits != nil {
				dt.AwaitSlot = tr.Awaits.Slot
				dt.AwaitOutcomes = append([]string{}, tr.Awaits.Outcomes...)
				sort.Strings(dt.AwaitOutcomes)
			}
			dm.Transitions = append(dm.Transitions, dt)
		}
		sortByJSON(dm.Transitions)
		for _, sl := range m.Slots {
			ds := digestSlot{Name: sl.Name, Machine: sl.Machine, Entry: sl.Entry, Deadline: sl.Deadline}
			ds.Outcomes = append([]string{}, sl.Outcomes...)
			sort.Strings(ds.Outcomes)
			dm.Slots = append(dm.Slots, ds)
		}
		sortByJSON(dm.Slots)
		doc.Machines = append(doc.Machines, dm)
	}
	b, _ := json.Marshal(doc)
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ParseOverlay reads at most MaxOverlayBytes of a snapshot and validates it
// strictly against the canonical graph. It rejects oversize input, duplicate
// JSON object keys (checked by token scanning before decoding), unknown fields,
// trailing data, version and digest mismatches, blank or invalid capture
// timestamps, negative counts, omitted state counts, duplicate or unknown
// machines, states and trace IDs, and non-positive or non-increasing sequences.
func ParseOverlay(r io.Reader, machines []*spec.Machine) (*Overlay, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxOverlayBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read overlay: %w", err)
	}
	if len(data) > MaxOverlayBytes {
		return nil, fmt.Errorf("overlay exceeds %d bytes", MaxOverlayBytes)
	}
	if err := scanOverlayTokens(data); err != nil {
		return nil, fmt.Errorf("overlay: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var ov Overlay
	if err := dec.Decode(&ov); err != nil {
		return nil, fmt.Errorf("overlay: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("overlay: trailing data after snapshot")
	}
	if ov.Version != OverlayVersion {
		return nil, fmt.Errorf("overlay: unsupported version %d", ov.Version)
	}
	if want := GraphDigest(machines); ov.Digest != want {
		return nil, fmt.Errorf("overlay digest %s does not match canonical graph %s (stale overlay)", ov.Digest, want)
	}
	if strings.TrimSpace(ov.CapturedAt) == "" {
		return nil, fmt.Errorf("overlay: captured_at is required")
	}
	if _, err := time.Parse(time.RFC3339Nano, ov.CapturedAt); err != nil {
		return nil, fmt.Errorf("overlay: captured_at %q is not an RFC 3339 timestamp", ov.CapturedAt)
	}
	for name, v := range map[string]*int{"items": ov.Items, "traced": ov.Traced, "observations": ov.Observations} {
		if v != nil && *v < 0 {
			return nil, fmt.Errorf("overlay: %s must not be negative", name)
		}
	}
	known := make(map[string]map[string]bool, len(machines))
	for _, m := range machines {
		states := make(map[string]bool, len(m.States))
		for _, s := range m.States {
			states[s.Name] = true
		}
		known[m.Name] = states
	}
	seenMachine := make(map[string]bool)
	for _, om := range ov.Machines {
		states, ok := known[om.Name]
		if !ok {
			return nil, fmt.Errorf("overlay: unknown machine %q", om.Name)
		}
		if seenMachine[om.Name] {
			return nil, fmt.Errorf("overlay: duplicate machine %q", om.Name)
		}
		seenMachine[om.Name] = true
		seenState := make(map[string]bool)
		for _, c := range om.Counts {
			if !states[c.State] {
				return nil, fmt.Errorf("overlay: machine %q has unknown state %q", om.Name, c.State)
			}
			if seenState[c.State] {
				return nil, fmt.Errorf("overlay: machine %q duplicate count for state %q", om.Name, c.State)
			}
			if c.Count == nil {
				return nil, fmt.Errorf("overlay: machine %q state %q has no count", om.Name, c.State)
			}
			if *c.Count < 0 {
				return nil, fmt.Errorf("overlay: machine %q negative count for state %q", om.Name, c.State)
			}
			seenState[c.State] = true
		}
		seenTrace := make(map[string]bool)
		for _, tr := range om.Traces {
			if tr.ID == "" || seenTrace[tr.ID] {
				return nil, fmt.Errorf("overlay: machine %q has empty or duplicate trace id %q", om.Name, tr.ID)
			}
			seenTrace[tr.ID] = true
			var prev int64
			for _, st := range tr.Steps {
				if !states[st.State] {
					return nil, fmt.Errorf("overlay: trace %q has unknown state %q", tr.ID, st.State)
				}
				if st.Seq <= 0 {
					return nil, fmt.Errorf("overlay: trace %q sequence %d is not positive", tr.ID, st.Seq)
				}
				if st.Seq <= prev {
					return nil, fmt.Errorf("overlay: trace %q sequence %d is not increasing", tr.ID, st.Seq)
				}
				prev = st.Seq
			}
		}
	}
	return &ov, nil
}

// scanOverlayTokens walks the raw JSON token stream once. It rejects any object
// that repeats a key (which encoding/json would silently merge) and any data
// after the single top-level value.
func scanOverlayTokens(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := scanValue(dec); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("trailing data after snapshot")
	}
	return nil
}

func scanValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch d {
	case '{':
		seen := make(map[string]bool)
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := kt.(string)
			if !ok {
				return fmt.Errorf("invalid object key")
			}
			if seen[key] {
				return fmt.Errorf("duplicate JSON key %q", key)
			}
			seen[key] = true
			if err := scanValue(dec); err != nil {
				return err
			}
		}
	case '[':
		for dec.More() {
			if err := scanValue(dec); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unexpected %v", d)
	}
	_, err = dec.Token()
	return err
}
