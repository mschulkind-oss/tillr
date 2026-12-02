package main

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"os/signal"
	"syscall"

	"github.com/mschulkind-oss/tillr-drain/internal/mechanic"
	"github.com/mschulkind-oss/tillr/record"
)

func mechanicLogsFace(args []string) int {
	fs := newFlagSet("mechanic-logs")
	root := fs.String("root", "", "the repository root (default: derived from --store or current directory)")
	storePath := fs.String("store", "", "the store to record drain.mechanic-action (default: <root>/.tillr/state.db)")
	laneRoot := fs.String("lane-root", "", "the lane root directory (default: <root>/.tillr/lanes)")
	runID := fs.String("run", "", "filter logs for a specific run id")
	itemID := fs.String("item", "", "filter logs for a specific item id")
	proof := fs.Bool("proof", false, "inspect trunk proof logs under .tillr/heavy/ and .rolling/logs/")
	checkID := fs.String("check", "", "filter logs matching a check id")
	file := fs.String("file", "", "read a specific log file within the allowed roots")
	afterByte := fs.Int64("after-byte", 0, "byte offset to start reading from")
	maxBytes := fs.Int("max-bytes", mechanic.DefaultLogReadBytes, "maximum bytes to read (<= 262144)")
	mechRunID := fs.String("mechanic-run-id", "", "mechanic run id for audit events (default: $TILLR_RUN_ID)")
	mechItemID := fs.String("mechanic-item-id", "", "mechanic item id for audit events (default: $TILLR_ITEM_ID)")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	maxBytesSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "max-bytes" {
			maxBytesSet = true
		}
	})
	res, err := mechanic.InspectLogs(context.Background(), mechanic.LogsOptions{
		StorePath:      *storePath,
		RootDir:        *root,
		LaneRoot:       *laneRoot,
		RunID:          *runID,
		ItemID:         *itemID,
		Proof:          *proof,
		CheckID:        *checkID,
		File:           *file,
		AfterByte:      *afterByte,
		MaxBytes:       *maxBytes,
		MaxBytesSet:    maxBytesSet,
		MechanicRunID:  *mechRunID,
		MechanicItemID: *mechItemID,
	})
	if err != nil {
		return fail(err)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(res); err != nil {
		return fail(err)
	}
	return record.ExitOK
}

func mechanicSuiteFace(args []string) int {
	fs := newFlagSet("mechanic-suite")
	root := fs.String("root", "", "the repository root (default: derived from --store or current directory)")
	storePath := fs.String("store", "", "the store to enforce per-run cap and record drain.mechanic-action")
	laneRoot := fs.String("lane-root", "", "the lane root directory (default: <root>/.tillr/lanes)")
	itemID := fs.String("item", "", "item id being repaired (default: $TILLR_ITEM_ID)")
	mechRunID := fs.String("mechanic-run-id", "", "mechanic run id (default: $TILLR_RUN_ID)")
	commit := fs.String("commit", "HEAD", "commit sha or ref to stage in the isolated node worktree")
	module := fs.String("module", "", "module path to run via tillr-gate shards (e.g. tools/tillr-drain)")
	check := fs.String("check", "", "named test pattern or package to run with -p 1")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	var checks []string
	if *check != "" {
		checks = append(checks, *check)
	}
	checks = append(checks, fs.Args()...)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	res, err := mechanic.RunSuite(ctx, mechanic.SuiteOptions{
		StorePath:     *storePath,
		RootDir:       *root,
		LaneRoot:      *laneRoot,
		ItemID:        *itemID,
		MechanicRunID: *mechRunID,
		Commit:        *commit,
		Module:        *module,
		Checks:        checks,
	})
	if res.ItemID != "" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
	}
	if err != nil {
		return fail(err)
	}
	return record.ExitOK
}
