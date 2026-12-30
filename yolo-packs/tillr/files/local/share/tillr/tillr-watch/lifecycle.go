package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

var errNeedSchemaMigration = errors.New("schema migration needed")

func runEpisode(ctx context.Context, face string, args []string, out io.Writer) error {
	f := flag.NewFlagSet(face, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	tgt := bindTarget(f)
	var by, note, item, cause, evidence, outcome, linkKind, repo, commit, ref, reason string
	switch face {
	case "ack":
		f.StringVar(&by, "by", "", "actor acknowledging the alert")
		f.StringVar(&note, "note", "", "acknowledgement note")
		f.StringVar(&item, "item", "", "open queue item tracking the alert's cause")
	case "investigate":
		f.StringVar(&by, "by", "", "actor investigating the alert")
		f.StringVar(&cause, "cause", "", "established cause of the alert")
		f.StringVar(&evidence, "evidence", "", "concrete evidence read")
	case "settle":
		f.StringVar(&by, "by", "", "actor settling the alert")
		f.StringVar(&outcome, "outcome", "", "settlement outcome (fix-rule, fix-fault, external-fix or no-change)")
		f.StringVar(&item, "item", "", "queue item ID")
		f.StringVar(&linkKind, "link-kind", "", "link kind (filed or linked)")
		f.StringVar(&repo, "repo", "", "external-fix: repository holding the fix")
		f.StringVar(&commit, "commit", "", "external-fix: commit holding the fix")
		f.StringVar(&ref, "ref", "", "external-fix: free-text reference to the fix")
		f.StringVar(&reason, "reason", "", "external-fix: why the external fix settles the alert")
		f.StringVar(&cause, "cause", "", "optional inline investigation cause")
		f.StringVar(&evidence, "evidence", "", "optional inline investigation evidence")
	}
	operands, err := parseEpisodeArgs(f, args)
	if err == flag.ErrHelp {
		printCommandHelp(out, face)
		return nil
	}
	if err == nil {
		err = tgt.conflict()
	}
	if err == nil && (len(operands) != 1 || operands[0] == "" || tgt.path() == "") {
		err = usagef("%s requires --store or --state and one alert ID; see --help", face)
	}
	if err != nil {
		// Include episode state when the target can be opened. A bad path still
		// remains a usage refusal because validation has not reached the store.
		if tgt.conflict() == nil && tgt.path() != "" && len(operands) > 0 {
			return refuseEpisodeOptions(ctx, tgt, operands, err)
		}
		return err
	}
	id := operands[0]
	set := map[string]bool{}
	f.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if face == "ack" && set["item"] {
		return refuseEpisodeOptions(ctx, tgt, operands, usagef("--item is not accepted on ack: ack covers one observed instance only; use 'tillr watch settle' or 'tillr watch silence' for item-linked settlement or suppression"))
	}
	if face == "settle" && set["cause"] != set["evidence"] {
		return refuseEpisodeOptions(ctx, tgt, operands, usagef("--cause and --evidence must be provided together"))
	}
	optional := func(name string, value *string) *string {
		if set[name] {
			return value
		}
		return nil
	}
	if face == "settle" && outcome == watch.OutcomeNoChange {
		for _, name := range []string{"item", "link-kind", "repo", "commit", "ref", "reason"} {
			if set[name] {
				return refuseEpisodeOptions(ctx, tgt, operands, usagef("--%s is not accepted with --outcome no-change", name))
			}
		}
	}
	settleOpts := watch.SettleOptions{
		By:       by,
		Outcome:  outcome,
		ItemID:   item,
		LinkKind: linkKind,
		Cause:    cause,
		Evidence: evidence,
		Repo:     repo,
		Commit:   commit,
		Ref:      ref,
		Reason:   reason,
	}
	apply := func(e watch.Evaluator) (string, error) {
		switch face {
		case "ack":
			if err := applyFailure(e.Ack(ctx, id, by, optional("note", &note))); err != nil {
				return "", err
			}
			settlement, err := e.SettlementState(ctx, id)
			if err != nil {
				return "", err
			}
			return ackStateReply(id, by, tgt, settlement), nil
		case "investigate":
			return "investigated", applyFailure(e.Investigate(ctx, id, by, cause, evidence))
		default: // settle
			if outcome == watch.OutcomeNoChange {
				return "settled (no-change)", applyFailure(e.Settle(ctx, id, settleOpts))
			}
			target := item
			if outcome == watch.OutcomeExternalFix {
				target = settleOpts.ExternalTarget()
			}
			if target == "" {
				return fmt.Sprintf("settled (%s)", outcome), applyFailure(e.Settle(ctx, id, settleOpts))
			}
			return fmt.Sprintf("settled (%s -> %s)", outcome, target), applyFailure(e.Settle(ctx, id, settleOpts))
		}
	}
	var state string
	if tgt.isState() {
		st, openErr := openExistingState(ctx, tgt.state)
		if openErr != nil {
			return openErr
		}
		defer st.Close()
		if state, err = apply(watch.Evaluator{State: st}); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "alert %s %s\n", id, state)
		return err
	}
	err = store.EditExisting(ctx, tgt.store, func(s *store.Store) error {
		e := watch.Evaluator{Store: s}
		switch face {
		case "ack":
			needMigrate, err := e.NeedsAckMigration(ctx, id, by)
			if err != nil {
				return applyFailure(err)
			}
			if needMigrate {
				return errNeedSchemaMigration
			}
		case "investigate":
			needMigrate, err := e.NeedsInvestigateMigration(ctx, id, by, cause, evidence)
			if err != nil {
				return applyFailure(err)
			}
			if needMigrate {
				return errNeedSchemaMigration
			}
		case "settle":
			needMigrate, err := e.NeedsSettleMigration(ctx, id, settleOpts)
			if err != nil {
				return applyFailure(err)
			}
			if needMigrate {
				return errNeedSchemaMigration
			}
		}
		var applyErr error
		state, applyErr = apply(e)
		return applyErr
	})
	if errors.Is(err, errNeedSchemaMigration) {
		ms, openErr := store.OpenMigrated(ctx, tgt.store)
		if openErr != nil {
			err = openErr
		} else {
			state, err = apply(watch.Evaluator{Store: ms})
			if closeErr := ms.Close(); err == nil {
				err = closeErr
			}
		}
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "alert %s %s\n", id, state)
	return err
}

func parseEpisodeArgs(f *flag.FlagSet, args []string) ([]string, error) {
	var operands []string
	var errs []string
	for rem := args; len(rem) > 0; {
		arg := rem[0]
		if arg == "--" {
			operands = append(operands, rem[1:]...)
			break
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			operands = append(operands, arg)
			rem = rem[1:]
			continue
		}
		numMinuses := 1
		if len(arg) > 1 && arg[1] == '-' {
			numMinuses = 2
		}
		name := arg[numMinuses:]
		step := 1
		if len(name) > 0 && name[0] != '-' && name[0] != '=' && !strings.Contains(name, "=") {
			if name == "help" || name == "h" {
				return nil, flag.ErrHelp
			}
			if fl := f.Lookup(name); fl != nil {
				if b, ok := fl.Value.(interface{ IsBoolFlag() bool }); (!ok || !b.IsBoolFlag()) && len(rem) > 1 {
					step = 2
				}
			}
		}
		if err := f.Parse(rem[:step]); err != nil {
			if err == flag.ErrHelp {
				return nil, flag.ErrHelp
			}
			errs = append(errs, err.Error())
		}
		rem = rem[step:]
	}
	if len(errs) > 0 {
		return operands, usagef("%s", strings.Join(errs, "; "))
	}
	return operands, nil
}

func refuseEpisodeOptions(ctx context.Context, tgt *target, operands []string, reason error) error {
	var e watch.Evaluator
	if tgt.isState() {
		st, err := watch.OpenSQLiteStateReadOnly(ctx, tgt.state)
		if err != nil {
			return asUsage(reason)
		}
		defer st.Close()
		e = watch.Evaluator{State: st}
	} else {
		s, err := store.OpenRead(ctx, tgt.store)
		if err != nil {
			return asUsage(reason)
		}
		defer s.Close()
		e = watch.Evaluator{Store: s}
	}
	for _, candidate := range operands {
		if candidate == "" {
			continue
		}
		if refused := e.RefuseEpisode(ctx, candidate, reason); !errors.Is(refused, watch.ErrAlertNotFound) {
			return asUsage(refused)
		}
	}
	if len(operands) == 1 && operands[0] != "" {
		return asUsage(fmt.Errorf("alert %s not found: %w", operands[0], reason))
	}
	return asUsage(reason)
}

func ackStateReply(id, by string, tgt *target, settlement string) string {
	switch settlement {
	case "settled":
		return "acknowledged"
	case "investigated":
		return fmt.Sprintf("acknowledged\nalert %s stays unsettled; next: tillr watch settle %s --by %s --outcome <fix-rule|fix-fault> --item <item-id> %s",
			id, id, shellWord(by), tgt.backendFlag())
	default:
		return fmt.Sprintf("acknowledged\nalert %s stays unsettled; next: tillr watch investigate %s --by %s --cause <cause> --evidence <evidence> %s",
			id, id, shellWord(by), tgt.backendFlag())
	}
}
