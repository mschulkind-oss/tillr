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
	sinceSHA := fs.String("since-sha", "", "known branch SHA; ignore polls until remote SHA differs")
	once := fs.Bool("once", false, "poll once and exit")
	wait := fs.Bool("wait", false, "wait until the first origin.pushed event is emitted, then exit")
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
		if *sinceSHA != "" {
			poller.SetLastSHA(*sinceSHA)
		}
		pollOnce := func() (bool, error) {
			ev, err := poller.Poll(ctx)
			if err != nil {
				return false, err
			}
			if ev != nil {
				if err := emit(*ev); err != nil {
					return false, err
				}
				return true, nil
			}
			return false, nil
		}
		emitted, err := pollOnce()
		if err != nil {
			fmt.Fprintf(stderr, "tillr-bridge origin-watch: %v\n", err)
			return contract.ExitExternal
		}
		if *once || (*wait && emitted) {
			return contract.ExitOK
		}
		ticker := time.NewTicker(*interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return contract.ExitOK
			case <-ticker.C:
				emitted, err := pollOnce()
				if err != nil {
					fmt.Fprintf(stderr, "tillr-bridge origin-watch: %v\n", err)
					continue
				}
				if *wait && emitted {
					return contract.ExitOK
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
		onEvent := func(ev originwatch.Event) error {
			if err := emit(ev); err != nil {
				return err
			}
			if *wait {
				stop()
			}
			return nil
		}
		if err := watcher.Stream(ctx, onEvent); err != nil && ctx.Err() == nil {
			fmt.Fprintf(stderr, "tillr-bridge origin-watch: %v\n", err)
			return contract.ExitExternal
		}
		return contract.ExitOK
	default:
		fmt.Fprintf(stderr, "tillr-bridge origin-watch: unknown mode %q\n", *mode)
		return contract.ExitUsage
	}
}
