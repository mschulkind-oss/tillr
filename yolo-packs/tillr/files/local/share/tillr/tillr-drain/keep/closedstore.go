package keep

// This file is the keeper's one invariant: a running loop holds its store open.
//
// A loop keeps one connection to the store open for as long as it runs (its WAL keeper),
// so a live loop with no open handle on the store file is a loop that has closed its
// store without exiting. It cannot settle a run or take work, and nothing in it will
// reopen the store. The keeper only observes and files; it does not stop the loop.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/invariants"
	"github.com/mschulkind-oss/tillr-item/item"
)

// ClosedStoreGrace is how long a loop must hold no handle on its store, continuously,
// before the keeper calls it closed: a loop starting up has not opened the store yet.
const ClosedStoreGrace = 60 * time.Second

// ClosedStoreWatch observes one adopted or owned loop for a closed store.
type ClosedStoreWatch struct {
	Root  string
	Store string
	Grace time.Duration
	Now   func() time.Time
	// Handles answers the file paths a process holds open. Nil reads /proc/<pid>/fd.
	Handles func(pid int) ([]string, error)
	// File handles the violation. Nil routes it per D-OD8 (alert + defect in tillr-source repos).
	File func(ctx context.Context, v invariants.Violation) error
	// Out receives one line when a closed store is found.
	Out interface{ Write([]byte) (int, error) }

	closedSince time.Time
	reported    bool
}

// Observe is called once per poll for a live loop. It routes the finding once the
// loop has held no handle on the store for the grace, and never again until the store
// is held again.
func (w *ClosedStoreWatch) Observe(ctx context.Context, pid int) {
	if w == nil || w.Store == "" {
		return
	}
	now := time.Now
	if w.Now != nil {
		now = w.Now
	}
	handles := w.Handles
	if handles == nil {
		handles = procHandles
	}
	paths, err := handles(pid)
	if err != nil {
		w.closedSince, w.reported = time.Time{}, false
		return
	}
	if holdsStore(paths, w.Store) {
		if w.reported && w.File == nil {
			_, _, _ = invariants.SyncAlerts(ctx, w.Store, w.Root, now(), []string{invariants.KindClosedStore}, nil)
		}
		w.closedSince, w.reported = time.Time{}, false
		return
	}
	at := now()
	if w.closedSince.IsZero() {
		w.closedSince = at
	}
	grace := w.Grace
	if grace == 0 {
		grace = ClosedStoreGrace
	}
	if w.reported || at.Sub(w.closedSince) < grace {
		return
	}
	w.reported = true
	v := invariants.Violation{
		Kind:     invariants.KindClosedStore,
		Subject:  w.Store,
		Observed: fmt.Sprintf("loop process %d is running and has held no open handle on the store %s since %s", pid, w.Store, w.closedSince.UTC().Format(time.RFC3339)),
	}
	file := w.File
	if file == nil {
		file = w.fileDefect(at)
	}
	if err := file(ctx, v); err != nil {
		w.reported = false
		if w.Out != nil {
			fmt.Fprintf(w.Out, "keeper: loop %d has closed its store; the defect could not be filed: %v\n", pid, err)
		}
		return
	}
	if w.Out != nil {
		fmt.Fprintf(w.Out, "keeper: loop %d has closed its store %s and not exited; defect filed\n", pid, w.Store)
	}
}

func (w *ClosedStoreWatch) fileDefect(at time.Time) func(context.Context, invariants.Violation) error {
	return func(ctx context.Context, v invariants.Violation) error {
		_, err := invariants.Route(ctx, invariants.Routing{
			Root:         w.Root,
			ManagedKinds: []string{invariants.KindClosedStore},
			Filing: invariants.Filing{
				Store: w.Store, Prefix: drainmodel.DefectItemPrefix, Rank: "000", Seat: item.SeatBuild,
				Utility: drainmodel.Utility, Version: drainmodel.Version, Now: at,
			},
		}, []invariants.Violation{v})
		return err
	}
}

// holdsStore answers whether any open path is the store file or its WAL or shared-memory
// companion, under either spelling of the path.
func holdsStore(paths []string, store string) bool {
	want := map[string]bool{}
	spellings := []string{filepath.Clean(store)}
	if resolved, err := filepath.EvalSymlinks(store); err == nil {
		spellings = append(spellings, resolved)
	}
	for _, s := range spellings {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			want[s+suffix] = true
		}
	}
	for _, p := range paths {
		if want[strings.TrimSuffix(p, " (deleted)")] {
			return true
		}
	}
	return false
}

func procHandles(pid int) ([]string, error) {
	dir := filepath.Join("/proc", strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if target, err := os.Readlink(filepath.Join(dir, e.Name())); err == nil {
			out = append(out, target)
		}
	}
	return out, nil
}
