package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os/signal"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr-bridge/originwatch"
)

func runOriginWatch(args []string, stdout, stderr io.Writer, _ func(string) (string, bool)) int {
	fs := flag.NewFlagSet("origin-watch", flag.ContinueOnError)
	fs.SetOutput(stderr)

	mode := fs.String("mode", "gh-poll", "watcher mode: gh-poll or adapter")
	owner := fs.String("owner", "", "GitHub owner (for gh-poll)")
	repo := fs.String("repo", "", "GitHub repository name (for gh-poll)")
	branch := fs.String("branch", "main", "remote branch to watch")
	interval := fs.Duration("interval", 5*time.Minute, "poll interval (for gh-poll)")
	once := fs.Bool("once", false, "poll once and exit")
	adapterCmd := fs.String("adapter-cmd", "", "external watcher executable (for adapter mode)")
	var adapterArgs stringSliceFlag
	fs.Var(&adapterArgs, "adapter-arg", "argument passed to adapter-cmd (repeatable)")

	if err := fs.Parse(args); err != nil {
		return contract.ExitUsage
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	emit := func(ev originwatch.Event) error {
		b, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, string(b))
		return err
	}

	switch *mode {
	case "gh-poll":
		if *owner == "" || *repo == "" {
			fmt.Fprintln(stderr, "tillr-bridge origin-watch: --owner and --repo are required for gh-poll mode")
			return contract.ExitUsage
		}
		poller := originwatch.NewGHPoller(*owner, *repo, *branch)
		pollOnce := func() error {
			ev, err := poller.Poll(ctx)
			if err != nil {
				return err
			}
			if ev != nil {
				return emit(*ev)
			}
			return nil
		}
		if err := pollOnce(); err != nil {
			fmt.Fprintf(stderr, "tillr-bridge origin-watch: %v\n", err)
			return contract.ExitExternal
		}
		if *once {
			return contract.ExitOK
		}
		ticker := time.NewTicker(*interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return contract.ExitOK
			case <-ticker.C:
				if err := pollOnce(); err != nil {
					fmt.Fprintf(stderr, "tillr-bridge origin-watch: %v\n", err)
				}
			}
		}
	case "adapter":
		if *adapterCmd == "" {
			fmt.Fprintln(stderr, "tillr-bridge origin-watch: --adapter-cmd is required for adapter mode")
			return contract.ExitUsage
		}
		watcher := &originwatch.AdapterWatcher{
			Command: *adapterCmd,
			Args:    adapterArgs,
		}
		if err := watcher.Stream(ctx, emit); err != nil && ctx.Err() == nil {
			fmt.Fprintf(stderr, "tillr-bridge origin-watch: %v\n", err)
			return contract.ExitExternal
		}
		return contract.ExitOK
	default:
		fmt.Fprintf(stderr, "tillr-bridge origin-watch: unknown mode %q\n", *mode)
		return contract.ExitUsage
	}
}
