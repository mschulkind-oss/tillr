package main

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"path/filepath"
	"time"

	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func runSubscribe(ctx context.Context, args []string, out io.Writer, ticks <-chan time.Time) error {
	f := flag.NewFlagSet("subscribe", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	tgt := bindTarget(f)
	var consumer string
	var once, noNotify bool
	var timeout time.Duration
	fallbackPoll := defaultFallbackPoll
	f.StringVar(&consumer, "consumer", "", "consumer identifier for cursor persistence")
	f.BoolVar(&once, "once", false, "emit pending transitions and exit")
	f.DurationVar(&timeout, "timeout", 0, "stop streaming after this duration")
	f.DurationVar(&fallbackPoll, "fallback-poll", defaultFallbackPoll, "fallback poll interval")
	f.BoolVar(&noNotify, "no-notify", false, "disable notification socket subscription")
	if err := f.Parse(args); err != nil {
		if err == flag.ErrHelp {
			printCommandHelp(out, "subscribe")
			return nil
		}
		return asUsage(err)
	}
	set := map[string]bool{}
	f.Visit(func(fl *flag.Flag) { set[fl.Name] = true })
	if err := tgt.conflict(); err != nil {
		return err
	}
	if f.NArg() != 0 || tgt.path() == "" || consumer == "" {
		return usagef("subscribe requires --store or --state and --consumer; see --help")
	}
	if set["timeout"] && timeout <= 0 {
		return usagef("timeout must be positive")
	}
	if set["fallback-poll"] && fallbackPoll <= 0 {
		return usagef("fallback-poll must be positive")
	}

	var deadline <-chan time.Time
	if timeout > 0 {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		deadline = timer.C
	}

	var eval watch.Evaluator
	var wake waitWake
	if tgt.isState() {
		var st *watch.SQLiteState
		if timedOut, err := retryOnBusy(ctx, deadline, nil, func() error {
			var err error
			st, err = watch.OpenSQLiteState(ctx, tgt.path())
			return err
		}); timedOut {
			return nil
		} else if err != nil {
			return err
		}
		defer st.Close()
		eval = watch.Evaluator{State: st}
		if !once {
			w, err := newStateWake(resolveStatePath(tgt.path()), fallbackPoll, ticks)
			if err != nil {
				return asExternal(err)
			}
			wake = w
		}
	} else {
		storePath, err := filepath.EvalSymlinks(tgt.path())
		if err != nil {
			return err
		}
		var s *store.Store
		if timedOut, err := retryOnBusy(ctx, deadline, nil, func() error {
			var err error
			s, err = store.OpenMigrated(ctx, storePath, store.WithPrivateConnections())
			return err
		}); timedOut {
			return nil
		} else if err != nil {
			return err
		}
		defer s.Close()
		eval = watch.Evaluator{Store: s}
		if !once {
			w, err := watchNotify(ctx, s.Path(), notifyWakeOptions{
				fallbackPoll:      fallbackPoll,
				noNotify:          noNotify,
				ticks:             ticks,
				minNotifyInterval: defaultMinNotifyInterval,
			})
			if err != nil {
				return asExternal(err)
			}
			wake = w
		}
	}
	if wake != nil {
		defer wake.close()
	}

	return subscribeLoop(ctx, eval, consumer, once, wake, deadline, out)
}

func subscribeLoop(ctx context.Context, eval watch.Evaluator, consumer string, once bool, wake waitWake, deadline <-chan time.Time, out io.Writer) error {
	for {
		if wake != nil {
			wake.beginPass()
		}
		var transitions []watch.ConsumerTransition
		if timedOut, err := retryOnBusy(ctx, deadline, nil, func() error {
			var err error
			transitions, err = eval.ConsumerTransitions(ctx, consumer)
			return err
		}); timedOut {
			return nil
		} else if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		for _, tr := range transitions {
			line, err := json.Marshal(tr)
			if err != nil {
				return err
			}
			if _, err := out.Write(append(line, '\n')); err != nil {
				return asExternal(err)
			}
			advCtx, advCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			timedOut, err := retryOnBusy(advCtx, deadline, nil, func() error {
				return eval.AdvanceConsumer(advCtx, consumer, tr.Seq)
			})
			advCancel()
			if timedOut {
				return nil
			} else if err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return err
			}
		}
		if once {
			return nil
		}
		reason, err := wake.next(ctx, deadline)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return asExternal(err)
		}
		if reason == deadlineWake {
			return nil
		}
	}
}
