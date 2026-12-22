package main

// The two faces the repository roller (tools/tillr-roll) runs in place of opening the
// store itself: build-facts reads the drain.build-started facts and roll-failed writes the
// drain.roll-failed event, so the drain owns both kinds.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/restart"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/storepath"
)

// buildFactsFace prints the newest drain.build-started fact of every role as one JSON array.
func buildFactsFace(args []string) int {
	fs := newFlagSet("build-facts")
	root := fs.String("root", "", "the repository whose store is read (default store: <root>/.tillr/state.db)")
	path := fs.String("store", "", "the store to read")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if *path == "" {
		if *root == "" {
			return fail(drain.Usagef("build-facts needs --store <path> or --root <repository>"))
		}
		*path = filepath.Join(*root, ".tillr", "state.db")
	}
	if _, err := os.Stat(*path); err != nil {
		return fail(openFailure(err))
	}
	ctx := context.Background()
	s, err := store.OpenRead(ctx, *path)
	if err != nil {
		return fail(err)
	}
	defer s.Close()
	var rows []restart.BuildRow
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		rows, err = restart.LatestBuilds(r)
		return err
	}); err != nil {
		return fail(err)
	}
	body, err := json.Marshal(rows)
	if err != nil {
		return fail(err)
	}
	fmt.Println(string(body))
	return record.ExitOK
}

// rollFailedFace records one drain.roll-failed event. Exit 0 means the event is in the
// store; any other exit means it is not, and the caller keeps its own fallback file.
func rollFailedFace(args []string) int {
	fs := newFlagSet("roll-failed")
	path := fs.String("store", "", "the store to record into")
	commit := fs.String("commit", "", "the commit whose roll failed")
	step := fs.String("step", "", "the roll step that failed")
	detail := fs.String("detail", "", "what the step reported")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if err := storepath.Require(fs); err != nil {
		return fail(drain.Usagef("%v", err))
	}
	if *path == "" || *commit == "" || *step == "" {
		return fail(drain.Usagef("roll-failed needs --store, --commit and --step"))
	}
	if err := alarms.RecordRollFailure(context.Background(), *path, *commit, *step, *detail, time.Now()); err != nil {
		return fail(err)
	}
	return record.ExitOK
}

// scenarioAdmittedFace records one drain.scenario-admitted event.
func scenarioAdmittedFace(args []string) int {
	fs := newFlagSet("scenario-admitted")
	path := fs.String("store", "", "the store to record into")
	digest := fs.String("digest", "", "the binary digest that passed the scenario suite")
	commit := fs.String("commit", "", "the commit whose build was admitted")
	scenarioRun := fs.String("scenario-run", "", "the admitting scenario run ID")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if err := storepath.Require(fs); err != nil {
		return fail(drain.Usagef("%v", err))
	}
	if *path == "" || *digest == "" || *scenarioRun == "" {
		return fail(drain.Usagef("scenario-admitted needs --store, --digest and --scenario-run"))
	}
	if err := restart.RecordScenarioAdmission(context.Background(), *path, *digest, *commit, *scenarioRun); err != nil {
		return fail(err)
	}
	return record.ExitOK
}
