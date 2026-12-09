package drain

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TILLR-70: a transient SQLite read-transaction timeout or SQLITE_BUSY during
// dirty-run preservation must defer as a retryable pass error rather than
// permanently faulting the item with preserve-failed.
func TestPreserveTransientStoreTimeoutDefersWithoutPreserveFailedHold(t *testing.T) {
	t.Parallel()
	f, l, c := heldCandidateFixture(t)

	// Reproduce the exact store read-transaction timeout wrapped by PreservationItem.
	timeoutErr := fmt.Errorf("identifying dirty run %s: store: beginning the read transaction: %w", c.RunID, context.DeadlineExceeded)
	if !isStoreBusyError(timeoutErr) {
		t.Fatalf("isStoreBusyError(%v) = false, want true", timeoutErr)
	}

	stop := l.retainUnpreserved(context.Background(), c.LaneID, c.RunID, c.HeadSHA, timeoutErr)
	if stop != stopPreserveStoreBusy {
		t.Fatalf("retainUnpreserved(store timeout) = %q, want %q", stop, stopPreserveStoreBusy)
	}
	if fault, ok := faultOf(t, f, c.ItemID); ok {
		t.Fatalf("retainUnpreserved(store timeout) recorded item fault %+v, want none", fault)
	}

	// retainedOutcome turns stopPreserveStoreBusy into a retryable pass error.
	out := retainedOutcome(laneOutcome{stop: stop})
	if out.stop != "" || out.err == nil || !isStoreBusyError(out.err) {
		t.Fatalf("retainedOutcome(stopPreserveStoreBusy) = %+v, want empty stop and isStoreBusyError", out)
	}
	if err := retainedAfter(c.LaneID, stop); !isStoreBusyError(err) {
		t.Fatalf("retainedAfter(stopPreserveStoreBusy) = %v, want isStoreBusyError", err)
	}

	// Examination and settle fault boundaries must not turn either the raw timeout
	// or the converted PreserveStoreBusyError into a terminal item fault.
	d := Decision{
		Action:     ActionSettle,
		ItemID:     c.ItemID,
		LaneID:     c.LaneID,
		RunRequest: &run.Request{ItemID: c.ItemID, RunID: c.RunID, LaneID: c.LaneID},
	}
	work := &pendingWork{Decision: d}
	if got := l.holdExaminationFailure(context.Background(), d, work, ActionSettle, timeoutErr); !errors.Is(got, context.DeadlineExceeded) {
		t.Fatalf("holdExaminationFailure(timeoutErr) = %v, want timeoutErr returned without holding", got)
	}
	if got := l.holdExaminationFailure(context.Background(), d, work, ActionSettle, out.err); !isStoreBusyError(got) {
		t.Fatalf("holdExaminationFailure(PreserveStoreBusyError) = %v, want isStoreBusyError returned without holding", got)
	}
	if l.holdSettleFailure(runCompletion{itemID: c.ItemID, id: c.RunID, laneID: c.LaneID, step: ActionSettle, outcome: out}) {
		t.Fatalf("holdSettleFailure(PreserveStoreBusyError) = true, want false")
	}
	if fault, ok := faultOf(t, f, c.ItemID); ok {
		t.Fatalf("examination/settle boundaries recorded item fault %+v, want none", fault)
	}

	// A canceled parent pass context is not treated as a transient store retry.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if isTransientPreservationStoreError(canceledCtx, timeoutErr) {
		t.Fatalf("isTransientPreservationStoreError(canceledCtx, timeoutErr) = true, want false")
	}

	// A non-store DeadlineExceeded is not classified as a store busy/timeout error.
	nonStoreErr := fmt.Errorf("git status: %w", context.DeadlineExceeded)
	if isStoreBusyError(nonStoreErr) {
		t.Fatalf("isStoreBusyError(%v) = true, want false", nonStoreErr)
	}
}

func TestPreserveStoreBusyDefersWithoutPreserveFailedHold(t *testing.T) {
	t.Parallel()
	f, l, c := heldCandidateFixture(t)

	// Produce a real SQLITE_BUSY error while another connection holds the write lock.
	holder, err := store.Open(context.Background(), f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	holding, release := make(chan struct{}), make(chan struct{})
	held := make(chan error, 1)
	go func() {
		held <- holder.WriteTx(context.Background(), func(*store.Tx) error {
			close(holding)
			<-release
			return nil
		})
	}()
	<-holding

	contender, err := store.Open(context.Background(), f.storePath, false, store.WithBusyTimeout(0))
	if err != nil {
		close(release)
		<-held
		t.Fatal(err)
	}
	busyErr := contender.WriteTx(context.Background(), func(*store.Tx) error { return nil })
	contender.Close()
	close(release)
	if err := <-held; err != nil {
		t.Fatal(err)
	}
	if !store.IsBusy(busyErr) {
		t.Fatalf("busyErr = %v, want store.IsBusy", busyErr)
	}

	stop := l.retainUnpreserved(context.Background(), c.LaneID, c.RunID, c.HeadSHA, busyErr)
	if stop != stopPreserveStoreBusy {
		t.Fatalf("retainUnpreserved(SQLITE_BUSY) = %q, want %q", stop, stopPreserveStoreBusy)
	}
	if fault, ok := faultOf(t, f, c.ItemID); ok {
		t.Fatalf("retainUnpreserved(SQLITE_BUSY) recorded item fault %+v, want none", fault)
	}
}
