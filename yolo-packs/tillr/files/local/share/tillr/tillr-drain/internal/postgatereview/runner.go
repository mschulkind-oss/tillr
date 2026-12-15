package postgatereview

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// Event kinds the runner returns for the loop to record. The runner records nothing.
const (
	EventVerdict    = "review.reader.verdict"
	EventTainted    = "review.reader.tainted"
	EventMalformed  = "review.reader.malformed"
	EventRetry      = "review.reader.retry"
	EventUnreadable = "review.reader.unreadable"
)

// Session is one read-only reader session against the gated candidate. Every attempt is
// a fresh session: nothing carries over from an earlier attempt.
type Session struct {
	Reader, Seat, HeadSHA, Brief string
	Attempt                      int
	ReadOnly                     bool
}

// WorktreeState is what a probe saw in a reader's worktree after its session.
type WorktreeState struct {
	Head  string
	Dirty bool
}

// Hooks are the loop's side of the runner. Acquire, when non-nil, acquires a concurrency
// cap slot before starting a reader session and returns a release callback run when the
// session ends; Run starts one session and returns the raw verdict; Probe reads a
// reader's worktree; Restore puts it back to the gated head, discarding every change.
// Readers that share one worktree see each other's changes, so a taint there retries
// every reader that shared it.
type Hooks struct {
	Acquire func(ctx context.Context, s Session) (release func(), err error)
	Run     func(ctx context.Context, s Session) ([]byte, error)
	Probe   func(ctx context.Context, reader string) (WorktreeState, error)
	Restore func(ctx context.Context, reader, headSHA string) error
}

// Halt is a session error that ends the whole round at once, such as a backend quota
// refusal. The round neither validates any verdict nor starts another attempt; the
// runner cancels the other readers' sessions and returns the Halt.
type Halt struct{ Err error }

func (h *Halt) Error() string { return h.Err.Error() }
func (h *Halt) Unwrap() error { return h.Err }

// Event is one reader event for the loop to record.
type Event struct {
	Kind    string
	Reader  string
	Attempt int
	Detail  string
}

// RunResult is the outcome of one reader run. Verdicts are the clean, valid verdicts in
// reader order; Unreadable names readers whose second attempt was also malformed or
// dirty, which the loop holds on ReasonJudgeUnreadable.
type RunResult struct {
	Verdicts   []Verdict
	Unreadable []string
	Events     []Event
}

// MaxAttempts is the first session and the one retry in a fresh session.
const MaxAttempts = 2

type attemptOut struct {
	raw []byte
	err error
}

// RunReaders runs the triggered readers concurrently as read-only sessions against
// headSHA. After every reader of a round has ended it probes each worktree: a reader
// that moved HEAD or left the worktree dirty has its worktree restored to headSHA and
// its verdict discarded. A tainted, failed or invalid attempt is retried once in a
// fresh session; a second such attempt makes the reader unreadable. A probe or restore
// failure is returned as an error, since the worktree can then no longer be trusted.
func RunReaders(ctx context.Context, headSHA string, readers []Reader, h Hooks) (RunResult, error) {
	var res RunResult
	roundCtx, cancelRound := context.WithCancel(ctx)
	defer cancelRound()
	verdicts := make([]*Verdict, len(readers))
	pending := make([]int, len(readers))
	for i := range readers {
		pending[i] = i
	}
	for attempt := 1; attempt <= MaxAttempts && len(pending) > 0; attempt++ {
		outs := make([]attemptOut, len(readers))
		var wg sync.WaitGroup
		for _, i := range pending {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				r := readers[i]
				sess := Session{Reader: r.Name, Seat: r.Seat, HeadSHA: headSHA, Brief: r.Brief, Attempt: attempt, ReadOnly: true}
				if h.Acquire != nil {
					release, err := h.Acquire(roundCtx, sess)
					if err != nil {
						outs[i] = attemptOut{err: err}
						return
					}
					if release != nil {
						defer release()
					}
				}
				raw, err := h.Run(roundCtx, sess)
				if errors.As(err, new(*Halt)) {
					cancelRound()
				}
				outs[i] = attemptOut{raw: raw, err: err}
			}(i)
		}
		wg.Wait()
		var halt *Halt
		for _, i := range pending {
			if errors.As(outs[i].err, &halt) {
				break
			}
		}
		states := make([]WorktreeState, len(readers))
		for _, i := range pending {
			st, err := h.Probe(ctx, readers[i].Name)
			if err != nil {
				return res, fmt.Errorf("probe %s worktree: %w", readers[i].Name, err)
			}
			states[i] = st
		}
		if halt != nil {
			// Only the worktrees are restored: no verdict is validated and no reader retried.
			for _, i := range pending {
				if st := states[i]; st.Head != headSHA || st.Dirty {
					if err := h.Restore(ctx, readers[i].Name, headSHA); err != nil {
						return res, fmt.Errorf("restore %s worktree to %s: %w", readers[i].Name, headSHA, err)
					}
				}
			}
			return res, halt
		}
		var retry []int
		for _, i := range pending {
			r := readers[i]
			st := states[i]
			var failed string
			if st.Head != headSHA || st.Dirty {
				detail := taintDetail(st, headSHA)
				if err := h.Restore(ctx, r.Name, headSHA); err != nil {
					return res, fmt.Errorf("restore %s worktree to %s: %w", r.Name, headSHA, err)
				}
				res.Events = append(res.Events, Event{Kind: EventTainted, Reader: r.Name, Attempt: attempt, Detail: detail})
				failed = detail
			} else if outs[i].err != nil {
				failed = "session failed: " + outs[i].err.Error()
			} else if v, err := r.Validate(outs[i].raw); err != nil {
				failed = "verdict invalid: " + err.Error()
			} else {
				v.Reader, v.Seat = r.Name, r.Seat
				verdicts[i] = &v
				res.Events = append(res.Events, Event{Kind: EventVerdict, Reader: r.Name, Attempt: attempt, Detail: verdictDetail(v)})
				continue
			}
			if st.Head == headSHA && !st.Dirty {
				res.Events = append(res.Events, Event{Kind: EventMalformed, Reader: r.Name, Attempt: attempt, Detail: failed})
			}
			if attempt < MaxAttempts {
				res.Events = append(res.Events, Event{Kind: EventRetry, Reader: r.Name, Attempt: attempt + 1, Detail: "fresh session after: " + failed})
				retry = append(retry, i)
				continue
			}
			res.Unreadable = append(res.Unreadable, r.Name)
			res.Events = append(res.Events, Event{Kind: EventUnreadable, Reader: r.Name, Attempt: attempt, Detail: failed})
		}
		pending = retry
	}
	for _, v := range verdicts {
		if v != nil {
			res.Verdicts = append(res.Verdicts, *v)
		}
	}
	return res, nil
}

func taintDetail(st WorktreeState, headSHA string) string {
	switch {
	case st.Head != headSHA && st.Dirty:
		return fmt.Sprintf("reader moved HEAD to %s and left the worktree dirty", st.Head)
	case st.Head != headSHA:
		return fmt.Sprintf("reader moved HEAD to %s", st.Head)
	default:
		return "reader left the worktree dirty"
	}
}

func verdictDetail(v Verdict) string {
	if v.Pass {
		return "pass"
	}
	return fmt.Sprintf("objection (%d)", len(v.Objections))
}
