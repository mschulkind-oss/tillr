package gatespans

import (
	"context"
	"sync"
)

// heavyFlightKey names one heavy-tree judgement: a checkout, the commit it holds, and the
// one check judged ("" judges the whole tree). Two triggers with the same key judge the
// same thing at the same HEAD.
type heavyFlightKey struct {
	dir  string
	rev  string
	only string
}

type flight[T any] struct {
	done chan struct{}
	val  T
	err  error
}

// FlightGroup coalesces duplicate in-flight runs of one key, so a process never runs two
// identical heavy-tree runs at once. The zero value is not usable; build one with NewFlightGroup.
type FlightGroup[K comparable, T any] struct {
	mu     sync.Mutex
	flight map[K]*flight[T]
	// OnJoin, when set, runs each time a caller joins an in-flight run. Tests use it to know a
	// duplicate is waiting without a timer; production leaves it nil.
	OnJoin func(K)
}

// NewFlightGroup returns an empty group.
func NewFlightGroup[K comparable, T any]() *FlightGroup[K, T] {
	return &FlightGroup[K, T]{flight: make(map[K]*flight[T])}
}

// Do runs judge once per in-flight key. A duplicate caller waits for that run and shares its
// result. When the leader failed, its error is not the duplicate's verdict: the duplicate
// re-enters the group, so exactly one of the waiting duplicates leads a fresh run and the
// rest join it. Callers must not share a returned slice or map without copying it.
func (g *FlightGroup[K, T]) Do(ctx context.Context, key K, judge func() (T, error)) (T, error) {
	var zero T
	for {
		g.mu.Lock()
		if f, ok := g.flight[key]; ok {
			onJoin := g.OnJoin
			g.mu.Unlock()
			if onJoin != nil {
				onJoin(key)
			}
			select {
			case <-f.done:
			case <-ctx.Done():
				return zero, context.Cause(ctx)
			}
			if f.err == nil {
				return f.val, nil
			}
			if err := ctx.Err(); err != nil {
				return zero, context.Cause(ctx)
			}
			continue
		}
		f := &flight[T]{done: make(chan struct{})}
		g.flight[key] = f
		g.mu.Unlock()

		var val T
		var err error
		func() {
			defer func() {
				g.mu.Lock()
				f.val, f.err = val, err
				delete(g.flight, key)
				close(f.done)
				g.mu.Unlock()
			}()
			val, err = judge()
		}()
		return val, err
	}
}

// heavyFlightGroup coalesces duplicate in-flight heavy-tree judgements of one key.
type heavyFlightGroup = FlightGroup[heavyFlightKey, []HeavyCheck]

func newHeavyFlightGroup() *heavyFlightGroup {
	return NewFlightGroup[heavyFlightKey, []HeavyCheck]()
}

var defaultHeavyFlights = newHeavyFlightGroup()

// coalescedJudgeHeavy judges one check, or the whole tree when only is empty. A duplicate of
// a same-HEAD judgement already in flight shares that run instead of starting another. When
// the HEAD cannot be read, it judges directly, as it did before coalescing existed.
func coalescedJudgeHeavy(ctx context.Context, cfg HeavyJudgeConfig, dir, only string) ([]HeavyCheck, error) {
	rev, err := HeavyGitOutput(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return judgeHeavy(ctx, cfg, dir, only)
	}
	key := heavyFlightKey{dir: canonicalRollingPath(dir), rev: rev, only: only}
	checks, err := defaultHeavyFlights.Do(ctx, key, func() ([]HeavyCheck, error) {
		return judgeHeavy(ctx, cfg, dir, only)
	})
	return append([]HeavyCheck(nil), checks...), err
}
