package detachedrecovery

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/detachedpool"
	"github.com/mschulkind-oss/tillr-drain/internal/worktreebudget"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// Kind is the event recorded for each detached-slot recovery pass that found a slot.
const Kind = "drain.detached-slot-recovery"

// Recovery records the trigger and evidence from one detached-slot recovery pass.
type Recovery struct {
	Trigger string                      `json:"trigger"`
	Report  detachedpool.RecoveryReport `json:"report"`
}

// Recover wires the detached-pool sweeper to the drain's fail-closed process and
// worktree-registry inspection.
func Recover(ctx context.Context, opts detachedpool.RecoverOptions) (detachedpool.RecoveryReport, error) {
	opts.HoldersOfWorktree = boundary.HoldersOfWorktree
	opts.WithRegistryLock = boundary.WithWorktreeRegistryLock
	return detachedpool.RecoverAbandoned(ctx, opts)
}

// Empty reports whether the pass found nothing worth reporting or recording.
func (r Recovery) Empty() bool {
	return len(r.Report.Reclaimed) == 0 && len(r.Report.Retained) == 0 && len(r.Report.Errors) == 0
}

// Summary is the pass's one-line account, with retained slots counted by reason.
func (r Recovery) Summary() string {
	counts := map[string]int{}
	for _, retained := range r.Report.Retained {
		counts[retained.Reason]++
	}
	parts := make([]string, 0, len(counts))
	for reason, n := range counts {
		parts = append(parts, fmt.Sprintf("%s=%d", reason, n))
	}
	sort.Strings(parts)
	reasons := ""
	if len(parts) > 0 {
		reasons = " (" + strings.Join(parts, ", ") + ")"
	}
	return fmt.Sprintf("detached-slot recovery (%s): reclaimed %d, freed %s, retained %d%s, deferred %d, errors %d",
		r.Trigger, len(r.Report.Reclaimed), worktreebudget.FormatBytes(r.Report.FreedBytes),
		len(r.Report.Retained), reasons, r.Report.DeferredCount, len(r.Report.Errors))
}

// Record appends the pass to the store as an event on the repository.
func (r Recovery) Record(ctx context.Context, storePath, repoRoot string, at time.Time) error {
	payload, err := json.Marshal(r)
	if err != nil {
		return err
	}
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: Kind, ObjectType: "repository", ObjectID: &repoRoot, Payload: payload, At: at})
		return err
	})
}
