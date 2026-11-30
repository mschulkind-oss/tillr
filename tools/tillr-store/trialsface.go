package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-store/trials"
	"github.com/mschulkind-oss/tillr/record"
)

// trialsFace runs the repository storage trials (docs/design/tillr-storage.md Section
// 10) and emits one store.trials record. It checks the file system under --dir before
// and after, and refuses to record anything when it shows an error: exit 1, nothing on
// stdout, and no results file.
func trialsFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("trials")
	dir := fs.String("dir", "", "directory on the file system under test; the trials create and remove their stores beneath it")
	which := fs.String("trial", "", "comma-separated trials to run, 1 to 6 (default all)")
	rounds := fs.Int("rounds", 0, "interleaved rounds of Trial 1 (default 3)")
	procs := fs.Int("procs", 0, "burst worker processes (default 4)")
	burst := fs.Int("burst-items", 0, "items per burst worker (default 60)")
	claimers := fs.Int("claimers", 0, "processes in the claim race (default 20)")
	raceItems := fs.Int("race-items", 0, "items in the race, ten nodes each (default 100, so 1,000 nodes)")
	kills := fs.Int("kill-rounds", 0, "SIGKILL rounds per structure per round (default 50)")
	stores := fs.Int("test-stores", 0, "throwaway stores per structure per round (default 30)")
	unit := fs.Int("unit", 0, "items in one 1x volume (default 100)")
	volumes := fs.String("volumes", "", "writer startup multiples, comma-separated (default 1,10,100)")
	cuts := fs.Int("cut-rounds", 0, "Trial 5 random tail-cut rounds (default 200)")
	results := fs.String("results", "", "also write the measurements as JSON to this file, only when the file system is healthy")
	report := fs.String("report", "", "also write the measurements as Markdown tables to this file")
	role := fs.String("role", "", "Trial 6 across a real host and container: writer (foreground writer) or client (writes and checks)")
	writes := fs.Int("writes", 100, "writes the client role sends")
	idle := fs.Duration("idle", 20*time.Second, "writer idle window (the writer role runs until idle for this long)")
	quiet := fs.Bool("quiet", false, "do not print progress to standard error")
	if code := parseFlags(fs, args); code != record.ExitOK {
		return record.Envelope{}, code
	}
	if *dir == "" {
		return record.Envelope{}, usagef("trials needs --dir <directory on the file system under test>")
	}
	ctx := context.Background()
	switch *role {
	case "":
	case "writer":
		if err := trials.OperatorWriter(ctx, *dir, *idle); err != nil && !errors.Is(err, trials.ErrNotWriter) {
			return record.Envelope{}, internalf("writer: %v", err)
		}
		return record.Envelope{}, record.ExitOK
	case "client":
		rep, err := trials.OperatorClient(ctx, *dir, *writes)
		if err != nil {
			return record.Envelope{}, internalf("client: %v", err)
		}
		raw, _ := json.Marshal(rep)
		fmt.Println(string(raw))
		if rep.Lost > 0 {
			return record.Envelope{}, record.ExitNegative
		}
		return record.Envelope{}, record.ExitOK
	default:
		return record.Envelope{}, usagef("--role is writer or client, not %q", *role)
	}

	opt := trials.Options{Dir: *dir, Rounds: *rounds, Procs: *procs, BurstItems: *burst, Claimers: *claimers,
		RaceItems: *raceItems, KillRounds: *kills, TestStores: *stores, Unit: *unit, CutRounds: *cuts}
	var perr error
	if opt.Trials, perr = parseInts(*which); perr != nil {
		return record.Envelope{}, usagef("--trial: %v", perr)
	}
	if opt.Volumes, perr = parseInts(*volumes); perr != nil {
		return record.Envelope{}, usagef("--volumes: %v", perr)
	}
	if !*quiet {
		opt.Progress = os.Stderr
	}
	res, err := trials.Run(ctx, opt)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tillr-store: trials: %v\n", err)
		if errors.Is(err, trials.ErrFilesystem) {
			return record.Envelope{}, record.ExitNegative
		}
		return record.Envelope{}, internalf("%v", err)
	}
	if *results != "" {
		raw, _ := json.MarshalIndent(res, "", "  ")
		if err := os.WriteFile(*results, append(raw, '\n'), 0o644); err != nil {
			return record.Envelope{}, internalf("%v", err)
		}
	}
	if *report != "" {
		if err := os.WriteFile(*report, []byte(res.Markdown()), 0o644); err != nil {
			return record.Envelope{}, internalf("%v", err)
		}
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return record.Envelope{}, internalf("%v", err)
	}
	env := record.Envelope{
		RecordVersion: record.SupportedVersion, Kind: "store.trials", ID: newID(),
		Producer:  record.Producer{System: record.System, Utility: utility, Version: version},
		CreatedAt: time.Now().UTC(), Payload: raw,
	}
	if len(res.Violations) > 0 {
		for _, v := range res.Violations {
			fmt.Fprintf(os.Stderr, "tillr-store: trials: violation: %s\n", v)
		}
		return env, record.ExitNegative
	}
	return env, record.ExitOK
}

func parseInts(s string) ([]int, error) {
	if s == "" {
		return nil, nil
	}
	var out []int
	for _, f := range strings.Split(s, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(f))
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}
