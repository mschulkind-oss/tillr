package statepartition

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// MismatchKind is the event a shadow evaluation records when the reconciler flags a tuple.
// A recording with no faults says the earlier mismatch cleared.
const MismatchKind = "drain.state-partition-mismatch"

// ReconciliationFaultKind is the structured reconciliation fault event recorded before
// admitting new runs and after startup landing recovery when ReconcileSnapshot detects
// (or clears) contradictory tuples.
const ReconciliationFaultKind = "drain.reconciliation-fault"

// ShadowInterval is the least time between two shadow evaluations of one store by Observe.
const ShadowInterval = 15 * time.Second

func init() {
	if err := event.Register(MismatchKind, "drain"); err != nil {
		panic(err)
	}
	if err := event.Register(ReconciliationFaultKind, "drain"); err != nil {
		panic(err)
	}
}

// Diagnostic is the structured mismatch record: who evaluated it, the faults, and how many
// items sit in each bucket.
type Diagnostic struct {
	Source string         `json:"source"`
	Faults []Fault        `json:"faults"`
	Counts map[string]int `json:"counts"`
}

// Diagnose reads one snapshot through r and answers its diagnostic. It writes nothing.
func Diagnose(r Reader, source string) (Diagnostic, error) {
	p, err := PartitionSnapshot(r)
	if err != nil {
		return Diagnostic{}, err
	}
	return diagnosticOfPartition(source, p), nil
}

// DiagnoseForItems reads a scoped snapshot for itemIDs through r and answers its
// diagnostic without scanning finished history. It writes nothing.
func DiagnoseForItems(r Reader, source string, itemIDs []string) (Diagnostic, error) {
	p, err := PartitionSnapshotForItems(r, itemIDs)
	if err != nil {
		return Diagnostic{}, err
	}
	return diagnosticOfPartition(source, p), nil
}

func diagnosticOfPartition(source string, p Partition) Diagnostic {
	d := Diagnostic{Source: source, Faults: p.Faults, Counts: map[string]int{}}
	if d.Faults == nil {
		d.Faults = []Fault{}
	}
	for _, pl := range p.Placements {
		d.Counts[pl.Bucket]++
	}
	return d
}

// Digest identifies the faults of d, so an unchanged mismatch is recorded once.
func (d Diagnostic) Digest() string {
	raw, _ := json.Marshal(d.Faults)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

var (
	shadowMu   sync.Mutex
	shadowLast = map[string]time.Time{}
)

// Observe is the drain's shadow evaluation of the partition: at most once per ShadowInterval
// per store, it reads one snapshot and, when the faults differ from the last recording,
// appends one MismatchKind event. It never changes dispatch; the caller reports a returned
// error and carries on.
func Observe(ctx context.Context, storePath string, now time.Time) error {
	if storePath == "" {
		return nil
	}
	shadowMu.Lock()
	if last, ok := shadowLast[storePath]; ok && now.Sub(last) < ShadowInterval {
		shadowMu.Unlock()
		return nil
	}
	shadowLast[storePath] = now
	shadowMu.Unlock()
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		return err
	}
	defer s.Close()
	var d Diagnostic
	var previous string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		if d, err = Diagnose(r, "drain"); err != nil {
			return err
		}
		// No earlier recording leaves previous empty.
		_ = r.QueryRow(`SELECT coalesce(json_extract(payload,'$.digest'),'') FROM events WHERE kind=? ORDER BY seq DESC LIMIT 1`, MismatchKind).Scan(&previous)
		return nil
	}); err != nil {
		return err
	}
	digest := d.Digest()
	if digest == previous || (previous == "" && len(d.Faults) == 0) {
		return nil
	}
	body, err := json.Marshal(struct {
		Diagnostic
		Digest string `json:"digest"`
	}{d, digest})
	if err != nil {
		return err
	}
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: MismatchKind, ObjectType: "queue", Payload: body, At: now.UTC()})
		return err
	})
}

// ReconciliationEventPayload is the structured payload emitted for ReconciliationFaultKind.
type ReconciliationEventPayload struct {
	Source           string   `json:"source"`
	Faults           []Fault  `json:"faults"`
	GlobalHalt       bool     `json:"global_halt"`
	QuarantinedItems []string `json:"quarantined_items"`
	Digest           string   `json:"digest"`
}

// EvaluateAndRecord evaluates ReconcileSnapshot (via AssessSnapshot) in a read transaction,
// emits a structured ReconciliationFaultKind event when the fault set changes (or clears),
// and never mutates any state rows or kills live workers.
func EvaluateAndRecord(ctx context.Context, s *store.Store, source string, now time.Time) (BlastRadius, error) {
	if s == nil {
		return BlastRadius{Quarantined: map[string]bool{}}, nil
	}
	var blast BlastRadius
	var previous string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		blast, err = AssessSnapshot(r)
		if err != nil {
			return err
		}
		_ = r.QueryRow(`SELECT coalesce(json_extract(payload,'$.digest'),'') FROM events WHERE kind=? ORDER BY seq DESC LIMIT 1`, ReconciliationFaultKind).Scan(&previous)
		return nil
	}); err != nil {
		return BlastRadius{}, err
	}
	digest := blast.Digest()
	if digest == previous || (previous == "" && !blast.HasFaults()) {
		return blast, nil
	}
	faults := blast.Faults
	if faults == nil {
		faults = []Fault{}
	}
	body, err := json.Marshal(ReconciliationEventPayload{
		Source:           source,
		Faults:           faults,
		GlobalHalt:       blast.GlobalHalt,
		QuarantinedItems: blast.QuarantinedItems(),
		Digest:           digest,
	})
	if err != nil {
		return blast, err
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: ReconciliationFaultKind, ObjectType: "queue", Payload: body, At: now.UTC()})
		return err
	}); err != nil {
		return blast, err
	}
	return blast, nil
}
