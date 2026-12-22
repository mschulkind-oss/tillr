package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/storepath"
)

// workerStatus labels a leased worker: alive when its process is visible, staging when it
// has no recorded runner PID yet (tillr-run has not spawned it), and dead only when a
// recorded PID is no longer live.
func workerStatus(w drain.Worker) string {
	switch {
	case w.Alive:
		return "alive"
	case w.Staging:
		return "staging"
	default:
		return "dead"
	}
}

func workersFace(args []string) int {
	if len(args) > 0 && args[0] == "reclaim" {
		return reclaimWorkerFace(args[1:])
	}
	fs := newFlagSet("workers")
	root := fs.String("root", ".", "the repository whose workers to list")
	path := fs.String("store", "", "the store to read (default: <root>/.tillr/state.db)")
	asJSON := fs.Bool("json", false, "print the workers as JSON")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if fs.NArg() != 0 {
		return fail(drain.Usagef("workers takes no positional arguments"))
	}
	if *path == "" {
		*path = filepath.Join(*root, ".tillr", "state.db")
	}
	if _, err := os.Stat(*path); err != nil {
		return fail(openFailure(err))
	}
	ctx := context.Background()
	s, err := store.OpenRead(ctx, *path)
	if err != nil {
		return fail(openFailure(err))
	}
	defer s.Close()
	if err := checkStoreSchemaVersion(s, *path); err != nil {
		return fail(err)
	}
	loopDir := filepath.Join(filepath.Dir(*path), "loop")
	var workers []drain.Worker
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var rerr error
		workers, rerr = drain.Workers(r, *path, loopDir)
		return rerr
	}); err != nil {
		return fail(err)
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(workers); err != nil {
			return fail(drain.Externalf("writing workers: %v", err))
		}
		return record.ExitOK
	}
	for _, w := range workers {
		pid := "-"
		if w.PID > 0 {
			pid = strconv.Itoa(w.PID)
		}
		status := workerStatus(w)
		if _, err := fmt.Fprintf(os.Stdout, "%s\t%s\t%s\t%s\t%s\n", w.Lane, w.Item, w.Run, pid, status); err != nil {
			return fail(drain.Externalf("writing workers: %v", err))
		}
	}
	return record.ExitOK
}

func reclaimWorkerFace(args []string) int {
	fs := newFlagSet("workers reclaim")
	fs.String("root", ".", "the repository whose worker should be reclaimed")
	path := fs.String("store", "", "the store to update (default: <root>/.tillr/state.db)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printHelp(fs)
			return record.ExitOK
		}
		return fail(drain.Usagef("%v", err))
	}
	if fs.NArg() != 1 {
		return fail(drain.Usagef("workers reclaim requires <run-id>"))
	}
	if err := storepath.Require(fs); err != nil {
		return fail(drain.Usagef("%v", err))
	}
	reclaimed, err := drain.ReclaimGhostWorker(context.Background(), *path, fs.Arg(0), time.Now().UTC())
	if err != nil {
		return fail(err)
	}
	if !reclaimed {
		return fail(drain.Usagef("workers reclaim %s: run changed before reclamation; retry", fs.Arg(0)))
	}
	fmt.Printf("reclaimed %s\n", fs.Arg(0))
	return record.ExitOK
}
