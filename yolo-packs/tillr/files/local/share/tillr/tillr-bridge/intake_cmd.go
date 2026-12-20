package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr-bridge/intake"
	"github.com/mschulkind-oss/tillr-bridge/outbox"
	"github.com/mschulkind-oss/tillr-bridge/supervisor"
	_ "github.com/mschulkind-oss/tillr-item/schema"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

type syncReport struct {
	RepoRoot      string               `json:"repo_root"`
	StorePath     string               `json:"store_path"`
	Results       []intake.SyncResult  `json:"results"`
	OutboxResults []outbox.DrainResult `json:"outbox_results,omitempty"`
}

func runSync(args []string, stdout, stderr io.Writer, lookupEnv func(string) (string, bool)) int {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repoFlag := fs.String("repo", "", "repository root containing .tillr.toml")
	storeFlag := fs.String("store", "", "SQLite store path (default <repo>/.tillr/store.db)")
	bridgeFlag := fs.String("bridge", "", "sync only the named bridge")
	jsonFlag := fs.Bool("json", false, "emit JSON report")
	if err := fs.Parse(args); err != nil {
		return contract.ExitUsage
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "tillr-bridge sync: unexpected positional arguments: %v\n", fs.Args())
		return contract.ExitUsage
	}

	absRoot, storePath, targets, code := resolveBridgeTargets("sync", *repoFlag, *storeFlag, *bridgeFlag, stderr)
	if code != contract.ExitOK {
		return code
	}
	if len(targets) == 0 {
		if *jsonFlag {
			_ = json.NewEncoder(stdout).Encode(syncReport{RepoRoot: absRoot, StorePath: storePath, Results: []intake.SyncResult{}})
		} else {
			fmt.Fprintln(stdout, "sync: no [[tickets.bridge]] entries configured")
		}
		return contract.ExitOK
	}

	ctx := context.Background()
	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		fmt.Fprintf(stderr, "tillr-bridge sync: open store %s: %v\n", storePath, err)
		return contract.ExitExternal
	}
	defer st.Close()

	rep := syncReport{
		RepoRoot:  absRoot,
		StorePath: storePath,
		Results:   make([]intake.SyncResult, 0, len(targets)),
	}
	for _, b := range targets {
		sup, exitCode, err := newBridgeSupervisor(absRoot, b, lookupEnv)
		if err != nil {
			fmt.Fprintf(stderr, "tillr-bridge sync: bridge %s: %v\n", b.Name, err)
			return exitCode
		}
		if b.Mode != "outbound" {
			eng, err := intake.New(intake.Options{
				RepoRoot: absRoot,
				Store:    st,
				Bridge:   b,
				Client:   &intake.SupervisorClient{Sup: sup},
			})
			if err != nil {
				fmt.Fprintf(stderr, "tillr-bridge sync: bridge %s: %v\n", b.Name, err)
				return contract.ExitUsage
			}
			res, err := eng.Sync(ctx)
			if err != nil {
				fmt.Fprintf(stderr, "tillr-bridge sync: bridge %s: %v\n", b.Name, err)
				return exitCodeFromErr(err)
			}
			rep.Results = append(rep.Results, res)
		}
		if b.Mode != "inbound" {
			drainer, err := outbox.New(outbox.Options{
				Store:  st,
				Bridge: b,
				Client: &outbox.SupervisorClient{Sup: sup},
			})
			if err != nil {
				fmt.Fprintf(stderr, "tillr-bridge sync: bridge %s outbox: %v\n", b.Name, err)
				return contract.ExitUsage
			}
			dres, err := drainer.DrainOnce(ctx)
			if err != nil {
				fmt.Fprintf(stderr, "tillr-bridge sync: bridge %s outbox: %v\n", b.Name, err)
				return exitCodeFromErr(err)
			}
			rep.OutboxResults = append(rep.OutboxResults, dres)
		}
	}

	if *jsonFlag {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		return contract.ExitOK
	}
	for _, r := range rep.Results {
		fmt.Fprintf(stdout, "ok  bridge=%s mode=%s seen=%d created=%d dedup=%d echo=%d reopened=%d declined=%d cursor=%q\n",
			r.BridgeName, r.Mode, r.TicketsSeen, r.ItemsCreated, r.Deduplicated, r.EchoSuppressed, r.Reopened, r.Declined, r.Cursor)
	}
	return contract.ExitOK
}

func runWatch(args []string, stdout, stderr io.Writer, lookupEnv func(string) (string, bool)) int {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repoFlag := fs.String("repo", "", "repository root containing .tillr.toml")
	storeFlag := fs.String("store", "", "SQLite store path (default <repo>/.tillr/store.db)")
	bridgeFlag := fs.String("bridge", "", "watch only the named bridge")
	if err := fs.Parse(args); err != nil {
		return contract.ExitUsage
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "tillr-bridge watch: unexpected positional arguments: %v\n", fs.Args())
		return contract.ExitUsage
	}

	absRoot, storePath, targets, code := resolveBridgeTargets("watch", *repoFlag, *storeFlag, *bridgeFlag, stderr)
	if code != contract.ExitOK {
		return code
	}
	if len(targets) == 0 {
		fmt.Fprintln(stdout, "watch: no [[tickets.bridge]] entries configured")
		return contract.ExitOK
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		fmt.Fprintf(stderr, "tillr-bridge watch: open store %s: %v\n", storePath, err)
		return contract.ExitExternal
	}
	defer st.Close()

	var engines []*intake.Engine
	var drainers []*outbox.Drainer
	for _, b := range targets {
		sup, exitCode, err := newBridgeSupervisor(absRoot, b, lookupEnv)
		if err != nil {
			fmt.Fprintf(stderr, "tillr-bridge watch: bridge %s: %v\n", b.Name, err)
			return exitCode
		}
		if b.Mode != "outbound" {
			eng, err := intake.New(intake.Options{
				RepoRoot: absRoot,
				Store:    st,
				Bridge:   b,
				Client:   &intake.SupervisorClient{Sup: sup},
			})
			if err != nil {
				fmt.Fprintf(stderr, "tillr-bridge watch: bridge %s: %v\n", b.Name, err)
				return contract.ExitUsage
			}
			engines = append(engines, eng)
		}
		if b.Mode != "inbound" {
			drainer, err := outbox.New(outbox.Options{
				Store:  st,
				Bridge: b,
				Client: &outbox.SupervisorClient{Sup: sup},
			})
			if err != nil {
				fmt.Fprintf(stderr, "tillr-bridge watch: bridge %s outbox: %v\n", b.Name, err)
				return contract.ExitUsage
			}
			drainers = append(drainers, drainer)
		}
	}

	var wg sync.WaitGroup
	errCh := make(chan error, len(engines)+len(drainers))
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	for _, eng := range engines {
		eng := eng
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := eng.Watch(runCtx); err != nil && !errors.Is(err, context.Canceled) {
				errCh <- err
				cancel()
			}
		}()
	}
	for _, drainer := range drainers {
		drainer := drainer
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := drainer.Run(runCtx); err != nil && !errors.Is(err, context.Canceled) {
				errCh <- err
				cancel()
			}
		}()
	}
	wg.Wait()
	close(errCh)

	for err := range errCh {
		if err != nil {
			fmt.Fprintf(stderr, "tillr-bridge watch: %v\n", err)
			return exitCodeFromErr(err)
		}
	}
	return contract.ExitOK
}

func resolveBridgeTargets(cmd, repoFlag, storeFlag, bridgeFlag string, stderr io.Writer) (string, string, []settings.TicketBridge, int) {
	repoRoot := repoFlag
	if repoRoot == "" {
		wd, err := os.Getwd()
		if err != nil {
			fmt.Fprintf(stderr, "tillr-bridge %s: getwd: %v\n", cmd, err)
			return "", "", nil, contract.ExitInternal
		}
		repoRoot = wd
	}
	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		fmt.Fprintf(stderr, "tillr-bridge %s: abs %s: %v\n", cmd, repoRoot, err)
		return "", "", nil, contract.ExitUsage
	}

	cfg, err := settings.ReadWithOverlay(absRoot)
	if err != nil {
		fmt.Fprintf(stderr, "tillr-bridge %s: %v\n", cmd, err)
		return "", "", nil, contract.ExitUsage
	}

	storePath := storeFlag
	if storePath == "" {
		storePath = filepath.Join(absRoot, ".tillr", "store.db")
	}
	absStore, err := filepath.Abs(storePath)
	if err != nil {
		fmt.Fprintf(stderr, "tillr-bridge %s: abs store %s: %v\n", cmd, storePath, err)
		return "", "", nil, contract.ExitUsage
	}

	var targets []settings.TicketBridge
	foundNamed := false
	for _, b := range cfg.Tickets.Bridges {
		if bridgeFlag != "" && b.Name != bridgeFlag {
			continue
		}
		foundNamed = true
		targets = append(targets, b)
	}
	if bridgeFlag != "" && !foundNamed {
		fmt.Fprintf(stderr, "tillr-bridge %s: bridge %q not found in .tillr.toml\n", cmd, bridgeFlag)
		return "", "", nil, contract.ExitUsage
	}
	return absRoot, absStore, targets, contract.ExitOK
}

func newBridgeSupervisor(repoRoot string, b settings.TicketBridge, lookupEnv func(string) (string, bool)) (*supervisor.Supervisor, int, error) {
	if lookupEnv == nil {
		lookupEnv = os.LookupEnv
	}
	argv, exitCode, err := resolveAdapterArgv(repoRoot, b.Adapter)
	if err != nil {
		return nil, exitCode, err
	}
	sup, err := supervisor.New(supervisor.Config{
		Argv:                argv,
		WorkDir:             repoRoot,
		EnvRefs:             b.EnvRefs,
		UnaryTimeout:        time.Duration(b.TimeoutSeconds) * time.Second,
		WatchSilenceTimeout: time.Duration(b.WatchSilenceTimeoutSeconds) * time.Second,
		LookupEnv:           lookupEnv,
	})
	if err != nil {
		return nil, contract.ExitUsage, err
	}
	return sup, contract.ExitOK, nil
}

func exitCodeFromErr(err error) int {
	var exitErr *supervisor.AdapterExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode > 0 {
		return exitErr.ExitCode
	}
	if strings.Contains(err.Error(), "not found") {
		return contract.ExitExternal
	}
	return contract.ExitInternal
}
