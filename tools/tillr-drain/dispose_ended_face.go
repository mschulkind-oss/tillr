package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/endeddispose"
	"github.com/mschulkind-oss/tillr/record"
)

// disposeEndedFace records where the custody of an ended item's saved work went, so a
// later sweep may delete refs/tillr/ended/<run>. The run id is the first argument.
func disposeEndedFace(args []string) int {
	runID := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		runID, args = args[0], args[1:]
	}
	fs := newFlagSet("dispose-ended")
	root := fs.String("root", "", "the repository holding refs/tillr/ended/<run-id>")
	path := fs.String("store", "", "the store (default <root>/.tillr/state.db)")
	sha := fs.String("sha", "", "the commit at refs/tillr/ended/<run-id>, as the operator read it")
	disposition := fs.String("disposition", "", "promote or hold")
	target := fs.String("target-item", "", "promote: the item that now owns the work")
	hold := fs.String("hold-ref", "", "hold: refs/tillr/held/<name> or refs/heads/recovery/<name>; created at the save if absent")
	by := fs.String("by", "operator", "who disposes the save")
	note := fs.String("note", "", "why")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if *root == "" || runID == "" || *sha == "" || *disposition == "" {
		return fail(drain.Usagef("dispose-ended needs <run-id>, --root <repository>, --sha <ended-commit> and --disposition <promote|hold>"))
	}
	if *path == "" {
		*path = filepath.Join(*root, ".tillr", "state.db")
	}
	if _, err := os.Stat(*path); err != nil {
		return fail(openFailure(err))
	}
	d, err := endeddispose.Dispose(context.Background(), endeddispose.Request{Root: *root, Store: *path, RunID: runID, SHA: *sha, Disposition: *disposition, TargetItem: *target, HoldRef: *hold, By: *by, Note: *note})
	if err != nil {
		return fail(drain.Usagef("%v", err))
	}
	fmt.Printf("disposed %s%s (%s) as %s\n", endeddispose.Prefix, d.RunID, d.EndedSHA, d.Disposition)
	return record.ExitOK
}
