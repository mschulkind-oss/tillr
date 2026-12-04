package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/mechanic"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
)

func splitFace(args []string) int {
	fs := newFlagSet("split")
	root := fs.String("root", ".", "the repository holding the build workflow")
	path := fs.String("store", "", "the store (default <root>/.tillr/state.db)")
	parent := fs.String("item", "", "the parent request's item ID (required); read the design seat's JSON statement from stdin")
	by := fs.String("by", "", "who files the split: empty for the design seat, or mechanic (generated repair items only, at most 12 parts)")
	mechRunID := fs.String("mechanic-run-id", "", "mechanic run id for audit events with --by mechanic (default: $TILLR_RUN_ID)")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if *by != "" && *by != "mechanic" {
		return fail(drain.Usagef("split --by takes mechanic or nothing"))
	}
	if *parent == "" {
		return fail(drain.Usagef("split needs --item <parent-request> and a JSON statement on stdin"))
	}
	if *path == "" {
		*path = filepath.Join(*root, ".tillr", "state.db")
	}
	if _, err := os.Stat(*path); err != nil {
		return fail(openFailure(err))
	}
	file := func(ctx context.Context, in io.Reader) (map[string]string, error) {
		return drain.FileSplit(ctx, *root, *path, *parent, in, time.Now().UTC())
	}
	var parts map[string]string
	var err error
	if *by == "mechanic" {
		parts, err = mechanic.SplitDirect(context.Background(), mechanic.SplitOptions{Root: *root, StorePath: *path, ItemID: *parent, MechanicRunID: *mechRunID}, os.Stdin, file)
	} else {
		parts, err = file(context.Background(), os.Stdin)
	}
	if err != nil {
		if e, ok := item.RejectionOf(err); ok {
			fmt.Fprintln(os.Stderr, e.Msg)
			return e.Code
		}
		return fail(err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(parts); err != nil {
		return fail(drain.Externalf("writing filed part IDs: %v", err))
	}
	return record.ExitOK
}

func splitCallFace(args []string) int {
	fs := newFlagSet("split-call")
	root := fs.String("root", ".", "the repository holding the build workflow")
	path := fs.String("store", "", "the store (default <root>/.tillr/state.db)")
	parent := fs.String("item", "", "the worded item's ID (required); read the proposed cause-to-part map from stdin as {\"causes\":{\"<cause>\":\"<part label>\"}}")
	by := fs.String("by", "", "who calls the split: mechanic (required)")
	mechRunID := fs.String("mechanic-run-id", "", "mechanic run id (default: $TILLR_RUN_ID)")
	commit := fs.String("commit", "HEAD", "the mechanic's donor commit to pin")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if *by != "mechanic" || *parent == "" {
		return fail(drain.Usagef("split-call needs --by mechanic and --item <item> and a JSON cause-to-part map on stdin"))
	}
	if *path == "" {
		*path = filepath.Join(*root, ".tillr", "state.db")
	}
	if _, err := os.Stat(*path); err != nil {
		return fail(openFailure(err))
	}
	call, err := mechanic.SplitCall(context.Background(), mechanic.SplitOptions{Root: *root, StorePath: *path, ItemID: *parent, MechanicRunID: *mechRunID, Commit: *commit}, os.Stdin)
	if err != nil {
		if e, ok := item.RejectionOf(err); ok {
			fmt.Fprintln(os.Stderr, e.Msg)
			return e.Code
		}
		return fail(err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(call); err != nil {
		return fail(drain.Externalf("writing split call: %v", err))
	}
	return record.ExitOK
}
