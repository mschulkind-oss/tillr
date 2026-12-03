package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/record"
)

func runNotify(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "tillr notify: a face is required; name one of: serve, owner")
		return record.ExitUsage
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprintln(stdout, "Usage: tillr notify <face> [flags]\n\nFaces:\n  serve   run the local Unix-socket wake-hint relay\n  owner   dispatch a Rung 3 owner escalation notice with primary evidence and options")
		return record.ExitOK
	case "serve":
		return runNotifyServe(args[1:], stdout, stderr)
	case "owner":
		return runNotifyOwner(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "tillr notify: %q is not a face; name one of: serve, owner\n", args[0])
		return record.ExitUsage
	}
}

func runNotifyServe(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tillr notify serve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	storePath := fs.String("store", "", "path to the tillr state database (required)")
	idleExit := fs.Duration("idle-exit", notify.DefaultIdleExit, "exit when zero connections remain for this duration")

	if parseErr := fs.Parse(args); parseErr != nil {
		if errors.Is(parseErr, flag.ErrHelp) {
			fmt.Fprintln(stdout, "Usage: tillr notify serve --store <path> [--idle-exit <duration>]")
			fs.SetOutput(stdout)
			fs.PrintDefaults()
			return record.ExitOK
		}
		fmt.Fprintf(stderr, "tillr notify serve: %v\n", parseErr)
		return record.ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "tillr notify serve: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return record.ExitUsage
	}
	if strings.TrimSpace(*storePath) == "" {
		fmt.Fprintln(stderr, "tillr notify serve: --store is required")
		return record.ExitUsage
	}
	if *idleExit <= 0 {
		fmt.Fprintln(stderr, "tillr notify serve: --idle-exit must be positive")
		return record.ExitUsage
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := notify.Serve(ctx, notify.ServeConfig{
		StorePath: *storePath,
		IdleExit:  *idleExit,
	}); err != nil {
		fmt.Fprintf(stderr, "tillr notify serve: %v\n", err)
		if errors.Is(err, notify.ErrAlreadyRunning) {
			return record.ExitNegative
		}
		return record.ExitExternal
	}
	return record.ExitOK
}

type notifyOptionList []string

func (o *notifyOptionList) String() string { return strings.Join(*o, ", ") }

func (o *notifyOptionList) Set(v string) error {
	*o = append(*o, v)
	return nil
}

func runNotifyOwner(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tillr notify owner", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	storePath := fs.String("store", "", "path to the tillr state database (optional)")
	alertID := fs.String("alert", "", "alert id")
	ruleID := fs.String("rule", "", "rule id")
	subject := fs.String("subject", "", "subject key")
	itemID := fs.String("item", "", "item id")
	runID := fs.String("run", "", "run id")
	reason := fs.String("reason", "", "escalation reason (required)")
	evidence := fs.String("evidence", "", "primary evidence (required)")
	jsonOut := fs.Bool("json", false, "emit JSON output")
	var options notifyOptionList
	fs.Var(&options, "option", "concrete option for the owner (repeatable, required)")

	if parseErr := fs.Parse(args); parseErr != nil {
		if errors.Is(parseErr, flag.ErrHelp) {
			fmt.Fprintln(stdout, "Usage: tillr notify owner --reason <text> --evidence <text> --option <text> [--option <text>...] [--store <path>] [--alert <id>] [--rule <id>] [--subject <key>] [--item <id>] [--run <id>] [--json]")
			fs.SetOutput(stdout)
			fs.PrintDefaults()
			return record.ExitOK
		}
		fmt.Fprintf(stderr, "tillr notify owner: %v\n", parseErr)
		return record.ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "tillr notify owner: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return record.ExitUsage
	}
	notice := notify.OwnerEscalationNotice{
		AlertID:  strings.TrimSpace(*alertID),
		RuleID:   strings.TrimSpace(*ruleID),
		Subject:  strings.TrimSpace(*subject),
		Reason:   strings.TrimSpace(*reason),
		Evidence: strings.TrimSpace(*evidence),
		Options:  []string(options),
		ItemID:   strings.TrimSpace(*itemID),
		RunID:    strings.TrimSpace(*runID),
		AtMS:     time.Now().UTC().UnixMilli(),
	}
	if err := notify.ValidateOwnerEscalationNotice(notice); err != nil {
		fmt.Fprintf(stderr, "tillr notify owner: %v\n", err)
		return record.ExitUsage
	}
	if err := notify.DispatchOwnerEscalation(context.Background(), strings.TrimSpace(*storePath), notice); err != nil {
		fmt.Fprintf(stderr, "tillr notify owner: %v\n", err)
		return record.ExitExternal
	}
	if *jsonOut {
		enc := json.NewEncoder(stdout)
		if err := enc.Encode(notice); err != nil {
			fmt.Fprintf(stderr, "tillr notify owner: %v\n", err)
			return record.ExitExternal
		}
		return record.ExitOK
	}
	fmt.Fprintf(stdout, "owner escalation: reason=%s\n", notice.Reason)
	if notice.AlertID != "" {
		fmt.Fprintf(stdout, "  alert: %s (%s %s)\n", notice.AlertID, notice.RuleID, notice.Subject)
	}
	fmt.Fprintf(stdout, "  evidence: %s\n", notice.Evidence)
	for i, opt := range notice.Options {
		fmt.Fprintf(stdout, "  option %d: %s\n", i+1, opt)
	}
	return record.ExitOK
}
