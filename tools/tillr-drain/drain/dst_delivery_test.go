package drain

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/dst"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

var deliveryNames = []string{"scan-before-wake", "wake-before-scan", "fallback", "duplicate-resume", "stale-resume", "same-run-successor", "other-run-successor"}

func deliveryCase(name string) dst.Case {
	c := dst.Case{Schema: 1, FixtureVersion: 1, ID: "delivery-" + name, Scenario: "delivery", Scope: "controlled-commit-and-release",
		Inputs: []string{name, "item-a", "lane-1"}, Actors: []string{"loop", "examiner", "successor"}, Faults: []string{name},
		Checks: []string{"delivery.commit", "delivery.hint", "delivery.fallback", "delivery.resume", "delivery.ownership", "delivery.progress"},
		Goals:  []dst.Goal{{Item: "item-a", State: StateInQueue}}, RecoveryRounds: 1}
	switch name {
	case "scan-before-wake":
		c.Actions = deliveryActions("loop", "commit", "scan", "wake")
	case "wake-before-scan":
		c.Actions = deliveryActions("loop", "commit", "wake", "scan")
	case "fallback":
		c.Actions = deliveryActions("loop", "register", "advance", "tick")
	case "duplicate-resume":
		c.Actions = deliveryActions("loop", "dispatch", "examine-first", "advance", "resume", "redeliver-immediate")
		c.Actions[0].Arg = "resume"
	case "stale-resume":
		c.Actions = deliveryActions("loop", "dispatch", "examine-first", "advance", "resume", "settle", "redeliver-late")
		c.Actions[0].Arg = "resume"
	case "same-run-successor":
		c.Actions = []dst.Action{{Actor: "examiner", Op: "claim", Round: 1}, {Actor: "examiner", Op: "release", Round: 1},
			{Actor: "successor", Op: "reclaim", Round: 1}, {Actor: "examiner", Op: "stale-release", Round: 1},
			{Actor: "successor", Op: "successor-release", Round: 1}}
	case "other-run-successor":
		c.Actions = deliveryActions("examiner", "claim", "release", "install-successor", "stale-release", "competing-claim")
	}
	c.MaxSteps = len(c.Actions)
	return c
}

func deliveryActions(actor string, ops ...string) []dst.Action {
	out := make([]dst.Action, 0, len(ops))
	for _, op := range ops {
		out = append(out, dst.Action{Actor: actor, Op: op, Round: 1})
	}
	return out
}

func validateDeliveryCase(c dst.Case) error {
	if len(c.Inputs) == 0 || !slices.Contains(deliveryNames, c.Inputs[0]) {
		return fmt.Errorf("unknown delivery fixture %q", c.Inputs)
	}
	want := deliveryCase(c.Inputs[0])
	if err := validateCaseVocabulary(c, want); err != nil {
		return fmt.Errorf("delivery case %s: %w", c.ID, err)
	}
	return nil
}

func deliveryEnabled(o dst.Observation) []dst.Action {
	var op string
	var actor = "loop"
	switch o.Barrier {
	case "scan-before-wake", "wake-before-scan":
		op = "commit"
	case "fallback":
		op = "register"
	case "duplicate-resume", "stale-resume":
		return []dst.Action{{Actor: "loop", Op: "dispatch", Arg: "resume", Round: 1}}
	case "same-run-successor", "other-run-successor":
		op, actor = "claim", "examiner"
	case "committed":
		return []dst.Action{{Actor: "loop", Op: "scan", Round: 1}, {Actor: "loop", Op: "wake", Round: 1}}
	case "scanned":
		op = "wake"
	case "woken":
		op = "scan"
	case "registered":
		op = "advance"
	case "advanced":
		if strings.Contains(string(o.Facts), `"Mode":"fallback"`) {
			op = "tick"
		} else {
			op = "resume"
		}
	case "tick-fired":
		return []dst.Action{}
	case "finished", "interrupted":
		if strings.Contains(string(o.Facts), `"Mode":"evidence"`) {
			op = "examine-first"
		}
	case "examination-returned":
		op = "advance"
	case "resumed":
		if strings.Contains(string(o.Facts), `"Name":"duplicate-resume"`) {
			op = "redeliver-immediate"
		} else {
			op = "settle"
		}
	case "redelivered-immediate":
		return []dst.Action{}
	case "settled":
		op = "redeliver-late"
	case "redelivered-late":
		return []dst.Action{}
	case "claimed":
		actor, op = "examiner", "release"
	case "released":
		if strings.Contains(string(o.Facts), `other-run-successor`) {
			actor, op = "examiner", "install-successor"
		} else {
			actor, op = "successor", "reclaim"
		}
	case "successor-claimed":
		actor, op = "examiner", "stale-release"
	case "stale-preserved":
		if strings.Contains(string(o.Facts), `other-run-successor`) {
			actor, op = "examiner", "competing-claim"
		} else {
			actor, op = "successor", "successor-release"
		}
	case "successor-installed":
		actor, op = "examiner", "stale-release"
	case "successor-released", "competing-refused":
		return []dst.Action{}
	default:
		return nil
	}
	return []dst.Action{{Actor: actor, Op: op, Round: 1}}
}

func deliveryManifest(t *testing.T) dst.Manifest {
	t.Helper()
	var corpus []dst.Case
	for _, name := range deliveryNames {
		c, err := dst.ResolveCase(deliveryCase(name))
		if err != nil {
			t.Fatal(err)
		}
		corpus = append(corpus, c)
	}
	raw, err := json.Marshal(corpus)
	if err != nil {
		t.Fatal(err)
	}
	return dst.Manifest{Revision: os.Getenv("TILLR_DST_REVISION"), Diff: os.Getenv("TILLR_DST_DIFF"),
		GitVersion: os.Getenv("TILLR_DST_GIT_VERSION"), CorpusDigest: fmt.Sprintf("%x", sha256.Sum256(raw)),
		MaxFaults: 1, GeneratorVersion: "fixed", Input: "fixed"}
}

type deliveryFacts struct {
	Name, Mode                                     string
	CommittedSeq, ScannedSeq, ResumeSeq, EventHead int64
	CommitToken, ResumeKind, ResumePayload         string
	WakeReturned, ScanBeforeWake, ScanSawCommit    bool
	Requested                                      time.Duration
	Now                                            time.Time
	Coordinators                                   []string
	HistoryCount, StoreCount, FoldSegments         int
	SegmentsBefore, SegmentsAfter                  int
	Candidate, CandidateBefore, CandidateAfter     bool
	ResumeSegment, NoDispatch                      bool
	ResumeRun, CandidateRun                        string
	Run, Lane, LaneState, Examiner, ExaminerStart  string
	LeaseEpoch                                     int64
	Claimed, ClaimRefused, Released                bool
	OldRun, SuccessorRun                           string
	Offered, Served                                []string
	CanAct                                         map[string][]string
}

func (f deliveryFacts) clone() deliveryFacts {
	f.Coordinators = slices.Clone(f.Coordinators)
	f.Offered = slices.Clone(f.Offered)
	f.Served = slices.Clone(f.Served)
	if f.CanAct != nil {
		f.CanAct = map[string][]string{"item-a": slices.Clone(f.CanAct["item-a"])}
	}
	return f
}

type deliveryAdapter struct {
	t                  *testing.T
	caseSpec           dst.Case
	tools              string
	runner             string
	cursor             dst.Cursor
	f                  refusalLoopFixture
	l                  *Loop
	receipt            *receiptAdapter
	fact               deliveryFacts
	wake               chan struct{}
	wakeDone           chan struct{}
	wakeErr            error
	tick               chan time.Time
	registered         chan time.Duration
	now                time.Time
	old, next          Decision
	resumeEvent        event.Event
	previousEventCount int
}

func (a *deliveryAdapter) Start(ctx context.Context) (dst.Observation, error) {
	if err := validateDeliveryCase(a.caseSpec); err != nil {
		return dst.Observation{}, err
	}
	a.fact = deliveryFacts{Name: a.caseSpec.Inputs[0], Offered: []string{"loop"}, Served: []string{"loop"}, CanAct: map[string][]string{"item-a": {"loop"}}}
	switch a.fact.Name {
	case "scan-before-wake", "wake-before-scan":
		a.fact.Mode = "hint"
		a.f, a.l = passFixture(a.t, "item-a")
		a.l.cfg.NoNotify = false
		a.wake = make(chan struct{}, 1)
		never := make(chan time.Time)
		a.l.triggerNotify = &triggerNotify{wake: a.wake}
		a.l.triggerTimer = func(time.Duration) (<-chan time.Time, func()) { return never, func() {} }
		a.startTriggerWait(ctx, a.l.cfg.Now())
	case "fallback":
		a.fact.Mode = "fallback"
		a.f, a.l = passFixture(a.t, "item-a")
		noNotify := LoopConfig{NoNotify: true}
		a.l.cfg.NoNotify = noNotify.NoNotify
		a.l.cfg.StorePollInterval = DefaultFallbackPollInterval
		a.now = a.l.cfg.Now()
		a.l.cfg.Now = func() time.Time { return a.now }
		a.tick = make(chan time.Time, 1)
		a.registered = make(chan time.Duration, 1)
		a.l.triggerTimer = func(d time.Duration) (<-chan time.Time, func()) {
			a.registered <- d
			return a.tick, func() {}
		}
		a.l.mu.Lock()
		a.l.stageLaunch.Ensure()
		a.l.ensureExamineStateLocked()
		a.l.gateLand.Gate.Ensure()
		a.l.gateLand.Land.Ensure()
		a.l.actors.Ensure()
		a.l.mu.Unlock()
		a.startTriggerWait(ctx, a.now)
	case "duplicate-resume", "stale-resume":
		a.fact.Mode = "evidence"
		r := &receiptAdapter{t: a.t, tools: a.tools, runner: a.runner, fixture: receiptCase("resume")}
		a.receipt = r
		o, err := r.Start(ctx)
		if err != nil {
			return o, err
		}
		a.f = r.p.f
		a.l = r.l
		if o.Barrier == "resume" {
			o.Barrier = a.fact.Name
		}
		return a.observe(ctx, o)
	default:
		a.fact.Mode = "ownership"
		if err := a.startOwnership(ctx); err != nil {
			return dst.Observation{}, err
		}
	}
	return a.observe(ctx, dst.Observation{Barrier: a.fact.Name})
}

func (a *deliveryAdapter) startTriggerWait(ctx context.Context, now time.Time) {
	waitCtx, cancel := context.WithCancel(ctx)
	a.wakeDone = make(chan struct{})
	a.t.Cleanup(func() {
		cancel()
		select {
		case a.registered <- 0:
		default:
		}
		select {
		case a.tick <- time.Time{}:
		default:
		}
		if a.wake != nil {
			signalWake(a.wake)
		}
		<-a.wakeDone
	})
	go func() {
		stop, err := a.l.waitForTrigger(waitCtx, nil, now, &LoopResult{})
		if err == nil && stop != "" {
			err = fmt.Errorf("unexpected stop %q", stop)
		}
		a.wakeErr = err
		close(a.wakeDone)
	}()
}

func (a *deliveryAdapter) Step(ctx context.Context, act dst.Action) (dst.Observation, error) {
	a.t.Logf("starting delivery turn: %+v", act)
	var o dst.Observation
	var err error
	if a.fact.Mode == "evidence" {
		if act.Op == "redeliver-immediate" || act.Op == "redeliver-late" {
			err = a.redeliver(ctx, act.Op)
			o.Barrier = strings.Replace(act.Op, "redeliver-", "redelivered-", 1)
		} else {
			o, err = a.receipt.Step(ctx, act)
			if act.Op == "resume" {
				o.Barrier = "resumed"
				err = errors.Join(err, a.captureResume(ctx))
			}
			if act.Op == "settle" {
				err = errors.Join(err, a.captureCandidate(ctx))
			}
		}
	} else if a.fact.Mode == "hint" {
		err = a.stepHint(ctx, act, &o)
	} else if a.fact.Mode == "fallback" {
		err = a.stepFallback(ctx, act, &o)
	} else {
		a.fact.Offered = []string{act.Actor}
		a.fact.Served = []string{act.Actor}
		a.fact.CanAct = map[string][]string{"item-a": {act.Actor}}
		err = a.stepOwnership(ctx, act, &o)
	}
	if err != nil {
		return o, err
	}
	return a.observe(ctx, o)
}

func (a *deliveryAdapter) stepHint(ctx context.Context, act dst.Action, o *dst.Observation) error {
	switch act.Op {
	case "commit":
		var seq int64
		err := fixtureWriteError(a.f, func(tx *store.Tx) error {
			var err error
			seq, err = tx.Append(event.Event{Kind: candidateReadyKind, ObjectType: "run", ObjectID: ptr("run-dst-delivery"), Payload: []byte(`{"item_id":"item-a","run_id":"run-dst-delivery","lane_id":"lane-1","head_sha":"dst"}`), At: a.l.cfg.Now()})
			return err
		})
		if err != nil {
			return err
		}
		a.fact.CommittedSeq, a.fact.CommitToken = seq, "delivery-commit-"+strconv.FormatInt(seq, 10)
		o.Barrier = "committed"
	case "scan":
		s, err := store.Open(ctx, a.f.storePath, false)
		if err != nil {
			return err
		}
		defer s.Close()
		err = s.ReadTx(ctx, func(r *store.Reader) error {
			events, err := r.Events(a.fact.ScannedSeq)
			if err != nil {
				return err
			}
			for _, e := range events {
				if e.Seq >= a.fact.CommittedSeq {
					a.fact.ScannedSeq = e.Seq
				}
				if e.Seq == a.fact.CommittedSeq {
					a.fact.ScanSawCommit = true
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		a.fact.ScanBeforeWake = !a.fact.WakeReturned
		o.Barrier = "scanned"
	case "wake":
		signalWake(a.wake)
		select {
		case <-a.wakeDone:
			a.fact.WakeReturned = true
			o.Barrier = "woken"
			if a.wakeErr != nil {
				return a.wakeErr
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	default:
		return fmt.Errorf("unknown hint action %q", act.Op)
	}
	return nil
}

func (a *deliveryAdapter) stepFallback(ctx context.Context, act dst.Action, o *dst.Observation) error {
	switch act.Op {
	case "register":
		select {
		case a.fact.Requested = <-a.registered:
			o.Barrier = "registered"
		case <-ctx.Done():
			return ctx.Err()
		}
	case "advance":
		a.now = a.now.Add(a.fact.Requested)
		a.fact.Now = a.now
		o.Barrier = "advanced"
	case "tick":
		a.tick <- a.now
		select {
		case <-a.wakeDone:
			o.Barrier = "tick-fired"
			if a.wakeErr != nil {
				return a.wakeErr
			}
		case <-ctx.Done():
			return ctx.Err()
		}
		for _, named := range []struct {
			name string
			ch   <-chan struct{}
		}{{"stage", a.l.stageLaunch.Stage.Wake}, {"launch", a.l.stageLaunch.Launch.Wake}, {"examine", a.l.examineWake},
			{"gate", a.l.gateLand.Gate.Wake}, {"land", a.l.gateLand.Land.Wake}, {"sync", a.l.actors.SyncWakeChan()},
			{"trunk-proof", a.l.actors.TrunkProofWakeChan()}, {"gc", a.l.actors.GCWakeChan()}} {
			select {
			case <-named.ch:
				a.fact.Coordinators = append(a.fact.Coordinators, named.name)
			default:
			}
		}
	default:
		return fmt.Errorf("unknown fallback action %q", act.Op)
	}
	return nil
}

func (a *deliveryAdapter) startOwnership(ctx context.Context) error {
	a.f, a.l = passFixture(a.t, "item-a")
	noNotify := LoopConfig{NoNotify: true}
	a.l.cfg.NoNotify = noNotify.NoNotify
	plan := mustPlan(a.t, a.l)[0]
	base := runGit(a.t, a.f.root, "rev-parse", TrunkRef)
	ok, _, err := a.l.applyPlan(ctx, plan, base, a.l.cfg.Now())
	if err != nil || !ok {
		return fmt.Errorf("dispatch: %v, %v", ok, err)
	}
	rec := makeTerminalRunRecord(a.t, plan.decision, "", a.l.cfg.Now())
	c := Candidate{ItemID: rec.ItemID, RunID: rec.RunID, LaneID: rec.LaneID, Worktree: a.l.lanePath(rec.LaneID), BaseSHA: base, HeadSHA: base}
	a.fact.Run, a.fact.Lane, a.fact.OldRun = c.RunID, c.LaneID, c.RunID
	if err := fixtureWriteError(a.f, func(tx *store.Tx) error {
		if err := applyTerminal(tx, rec); err != nil {
			return err
		}
		if err := appendEffect(tx, candidateReadyKind, c.RunID, c, a.l.cfg.Now()); err != nil {
			return err
		}
		return appendEffect(tx, candidateGatedKind, c.RunID, c, a.l.cfg.Now())
	}); err != nil {
		return err
	}
	return nil
}

func (a *deliveryAdapter) withLoopOwner(owner LoopOwner, change func() error) error {
	here := currentLoopOwner
	a.t.Cleanup(func() { currentLoopOwner = here })
	currentLoopOwner = func() (*LoopOwner, error) { return &owner, nil }
	defer func() { currentLoopOwner = here }()
	return change()
}

func (a *deliveryAdapter) stepOwnership(ctx context.Context, act dst.Action, o *dst.Observation) error {
	switch act.Op {
	case "claim":
		claim, err := a.l.claimCandidateLand(ctx, "item-a", a.fact.Run, a.l.cfg.Now())
		if err != nil || !claim.claimed {
			return fmt.Errorf("claim: %v, %v", claim.claimed, err)
		}
		a.old, a.fact.Claimed = claim.decision, true
		o.Barrier = "claimed"
	case "release":
		if err := a.l.releaseExamination(ctx, a.old); err != nil {
			return err
		}
		a.fact.Released = true
		o.Barrier = "released"
	case "reclaim":
		owner := foreignOwner(a.t)
		var claim landClaim
		err := a.withLoopOwner(owner, func() error {
			var err error
			claim, err = a.l.claimCandidateLand(ctx, "item-a", a.fact.Run, a.l.cfg.Now())
			return err
		})
		if err != nil || !claim.claimed {
			return fmt.Errorf("successor claim: %v, %v", claim.claimed, err)
		}
		a.next = claim.decision
		o.Barrier = "successor-claimed"
	case "install-successor":
		err := fixtureWriteError(a.f, func(tx *store.Tx) error {
			_, err := run.LeaseLane(tx, a.fact.Lane, "run-successor", nil, a.l.cfg.Now())
			return err
		})
		if err != nil {
			return err
		}
		a.fact.SuccessorRun = "run-successor"
		o.Barrier = "successor-installed"
	case "stale-release":
		if err := a.l.releaseExamination(ctx, a.old); err != nil {
			return err
		}
		o.Barrier = "stale-preserved"
	case "successor-release":
		owner := foreignOwner(a.t)
		err := a.withLoopOwner(owner, func() error { return a.l.releaseExamination(ctx, a.next) })
		if err != nil {
			return err
		}
		o.Barrier = "successor-released"
	case "competing-claim":
		claim, err := a.l.claimCandidateLand(ctx, "item-a", a.fact.Run, a.l.cfg.Now())
		if err != nil {
			return err
		}
		a.fact.Claimed, a.fact.ClaimRefused = claim.claimed, !claim.claimed
		o.Barrier = "competing-refused"
	default:
		return fmt.Errorf("unknown ownership action %q", act.Op)
	}
	return a.readOwnership()
}

func (a *deliveryAdapter) readOwnership() error {
	s, err := store.Open(context.Background(), a.f.storePath, false)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.ReadTx(context.Background(), func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT state, coalesce(run_id,''), lease_epoch FROM lanes WHERE lane_id=?`, a.fact.Lane).Scan(&a.fact.LaneState, &a.fact.SuccessorRun, &a.fact.LeaseEpoch); err != nil {
			return err
		}
		works, err := readPending(r)
		if err != nil {
			return err
		}
		w := works["item-a"]
		owner := (*LoopOwner)(nil)
		if w != nil {
			owner = w.Examiner
			if owner == nil && w.Examining {
				owner = w.Owner
			}
		}
		if owner != nil {
			a.fact.Examiner = strconv.Itoa(owner.PID) + "@" + owner.Domain
			a.fact.ExaminerStart = owner.Start
		} else {
			a.fact.Examiner, a.fact.ExaminerStart = "", ""
		}
		return nil
	})
}

func (a *deliveryAdapter) captureResume(ctx context.Context) error {
	return a.readEvents(ctx, func(e event.Event) error {
		if e.Kind != run.ResumeKind {
			return nil
		}
		if a.resumeEvent.Seq != 0 {
			return fmt.Errorf("multiple resume events")
		}
		a.resumeEvent = e
		a.fact.ResumeSeq, a.fact.ResumeKind = e.Seq, e.Kind
		a.fact.ResumePayload = string(e.Payload)
		a.fact.ResumeRun = eventObject(e)
		return nil
	})
}

func (a *deliveryAdapter) captureCandidate(ctx context.Context) error {
	return a.readEvents(ctx, func(e event.Event) error {
		if e.Kind == candidateReadyKind {
			var c Candidate
			if err := json.Unmarshal(e.Payload, &c); err != nil {
				return err
			}
			a.fact.Candidate, a.fact.CandidateRun = true, c.RunID
		}
		return nil
	})
}

func (a *deliveryAdapter) readEvents(ctx context.Context, visit func(event.Event) error) error {
	s, err := store.Open(ctx, a.f.storePath, false)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.ReadTx(ctx, func(r *store.Reader) error {
		events, err := r.Events(0)
		if err != nil {
			return err
		}
		for _, e := range events {
			if err := visit(e); err != nil {
				return err
			}
		}
		return nil
	})
}

func (a *deliveryAdapter) redeliver(ctx context.Context, _ string) error {
	if a.resumeEvent.Seq == 0 {
		return errors.New("missing captured resume event")
	}
	s, err := store.Open(ctx, a.f.storePath, false)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.ReadTx(ctx, func(r *store.Reader) error {
		events, err := r.Events(0)
		if err != nil {
			return err
		}
		before := len(events)
		state := newPendingHistoryState()
		if err := foldPendingHistory(r, 0, state, events); err != nil {
			return err
		}
		segmentCount := len(state.Segments)
		candidateBefore := state.Works["item-a"] != nil && state.Works["item-a"].Candidate != nil
		if err := foldPendingHistory(r, 0, state, []event.Event{a.resumeEvent}); err != nil {
			return err
		}
		candidateAfter := state.Works["item-a"] != nil && state.Works["item-a"].Candidate != nil
		a.fact.HistoryCount, a.fact.StoreCount = len(events), before
		a.fact.FoldSegments = len(state.Segments)
		a.fact.SegmentsBefore, a.fact.SegmentsAfter = segmentCount, len(state.Segments)
		a.fact.CandidateBefore, a.fact.CandidateAfter = candidateBefore, candidateAfter
		a.fact.ResumeSegment = len(state.Segments) == 1 && state.Works["item-a"] != nil
		a.fact.NoDispatch = len(state.Works) == 1
		return nil
	})
}

func (a *deliveryAdapter) observe(ctx context.Context, o dst.Observation) (dst.Observation, error) {
	if o.Barrier == "" {
		o.Barrier = "observed"
	}
	o.Plan.Status = "not-requested"
	o.LogicalTime = a.logicalTime()
	o.Delivery = map[string]string{"hint": "hint", "fallback": "fallback", "evidence": "replay", "ownership": "exclusive-claim"}[a.fact.Mode]
	if a.fact.Mode == "evidence" {
		a.fact.Name = a.caseSpec.Inputs[0]
	}
	eventFilter := func(e event.Event) bool {
		return e.Kind == candidateReadyKind || e.Kind == candidateGatedKind || e.Kind == run.ResumeKind
	}
	var err error
	o.Snapshot, err = a.cursor.Capture(ctx, a.f.storePath, []string{"item-a"}, []string{"lane-1"}, eventFilter, func(r *store.Reader, events []event.Event) error {
		head, err := r.EventHeadSeq()
		if err != nil {
			return err
		}
		a.fact.EventHead = head
		if a.fact.Mode != "evidence" && a.fact.StoreCount == 0 {
			a.fact.StoreCount = len(events)
		}
		return nil
	})
	if err != nil {
		return o, err
	}
	if a.fact.Mode == "ownership" {
		if err := a.readOwnership(); err != nil {
			return o, err
		}
	}
	o.Facts, err = json.Marshal(a.fact)
	return o, err
}

func (a *deliveryAdapter) logicalTime() string {
	if a.fact.Mode == "fallback" {
		return a.now.Format(time.RFC3339Nano)
	}
	if a.receipt != nil && a.receipt.steps != nil {
		return a.receipt.steps.at.Format(time.RFC3339Nano)
	}
	if a.l != nil {
		return a.l.cfg.Now().Format(time.RFC3339Nano)
	}
	return time.Time{}.Format(time.RFC3339Nano)
}

func fixtureWriteError(f refusalLoopFixture, change func(*store.Tx) error) error {
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(context.Background(), change)
}

func ptr(v string) *string { return &v }
func eventObject(e event.Event) string {
	if e.ObjectID == nil {
		return ""
	}
	return *e.ObjectID
}

var deliveryFixturePath = regexp.MustCompile(`[^" ]*/Test[^/]*/[0-9]+/`)

func projectDelivery(a dst.Aliases, raw json.RawMessage) (json.RawMessage, error) {
	var f deliveryFacts
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, err
	}
	f.ResumePayload = deliveryFixturePath.ReplaceAllString(f.ResumePayload, "<fixture>/")
	f.ResumeRun = a.Name("run", f.ResumeRun)
	f.CandidateRun = a.Name("run", f.CandidateRun)
	f.Run, f.OldRun, f.SuccessorRun = a.Name("run", f.Run), a.Name("run", f.OldRun), a.Name("run", f.SuccessorRun)
	f.Examiner, f.ExaminerStart = a.Name("owner", f.Examiner), a.Name("start", f.ExaminerStart)
	return json.Marshal(f)
}

func checkDelivery(c dst.Case, turns []dst.Turn) []dst.Finding {
	findings := []dst.Finding{{Code: "delivery.commit", Outcome: "pass"}, {Code: "delivery.hint", Outcome: "pass"},
		{Code: "delivery.fallback", Outcome: "pass"}, {Code: "delivery.resume", Outcome: "pass"},
		{Code: "delivery.ownership", Outcome: "pass"}, {Code: "delivery.progress", Outcome: "pass"}}
	if len(turns) == 0 {
		return findings
	}
	last := turns[len(turns)-1]
	var f deliveryFacts
	if err := json.Unmarshal(last.Facts, &f); err != nil {
		return []dst.Finding{{Code: "delivery.commit", Outcome: "unverified", Reason: err.Error()}}
	}
	fail := func(code, reason string) {
		for i := range findings {
			if findings[i].Code == code {
				findings[i].Outcome, findings[i].Reason = "safety", reason
			}
		}
	}
	if f.Mode == "hint" {
		scanned, woken := -1, -1
		for i, turn := range turns {
			switch turn.Action.Op {
			case "scan":
				scanned = i
			case "wake":
				woken = i
			}
		}
		scanBeforeWake := scanned >= 0 && woken >= 0 && scanned < woken
		if last.Action.Op == "commit" && (f.CommittedSeq < 1 || f.CommitToken == "") {
			fail("delivery.commit", "missing committed token at observed sequence")
		}
		if (last.Action.Op == "scan" || last.Action.Op == "wake" && f.ScanSawCommit) && !f.ScanSawCommit {
			fail("delivery.hint", "independent scan did not observe committed high-water")
		}
		if last.Action.Op == "wake" && (!f.WakeReturned || f.ScanSawCommit != scanBeforeWake) {
			fail("delivery.hint", "hint delivery did not preserve scan order")
		}
		if last.Action.Op == "scan" && f.WakeReturned != (woken >= 0 && woken < scanned) {
			fail("delivery.hint", "scan and wake order changed")
		}
	}
	if f.Mode == "fallback" {
		want := []string{"stage", "launch", "examine", "gate", "land", "sync", "trunk-proof", "gc"}
		if f.Requested != 0 && f.Requested != DefaultFallbackPollInterval {
			fail("delivery.fallback", "wrong fallback duration")
		}
		if last.Action.Op == "tick" && !slices.Equal(f.Coordinators, want) {
			fail("delivery.fallback", "fallback did not wake every coordinator")
		}
		if last.Action.Op != "register" && f.Requested != DefaultFallbackPollInterval {
			fail("delivery.fallback", "timer registration evidence missing")
		}
	}
	if f.Mode == "evidence" {
		if last.Action.Op == "resume" && (f.ResumeSeq == 0 || f.ResumePayload == "" || f.ResumeKind != run.ResumeKind) {
			fail("delivery.resume", "missing exact resumed event")
		}
		if strings.HasPrefix(last.Action.Op, "redeliver") {
			var before deliveryFacts
			if len(turns) < 2 {
				fail("delivery.resume", "missing turn before resume replay")
			} else if err := json.Unmarshal(turns[len(turns)-2].Facts, &before); err != nil {
				fail("delivery.resume", "invalid turn before resume replay: "+err.Error())
			} else if f.EventHead != before.EventHead {
				fail("delivery.resume", "resume replay changed event head")
			}
			if !f.ResumeSegment || f.FoldSegments != 1 || !f.NoDispatch || f.HistoryCount != f.StoreCount ||
				f.SegmentsBefore != f.SegmentsAfter || f.CandidateBefore != f.CandidateAfter {
				fail("delivery.resume", "resume replay changed dispatch, candidate, or segment state")
			}
		}
		if last.Action.Op == "redeliver-late" && (!f.Candidate || f.CandidateRun != f.ResumeRun || !f.CandidateAfter) {
			fail("delivery.resume", "late resume replay displaced candidate")
		}
	}
	if f.Mode == "ownership" {
		if last.Action.Op == "reclaim" {
			changed := false
			for i := len(turns) - 2; i >= 0; i-- {
				var prior deliveryFacts
				if turns[i].Action.Op == "claim" && json.Unmarshal(turns[i].Facts, &prior) == nil {
					changed = f.Examiner != "" && f.Examiner != prior.Examiner
					break
				}
			}
			if !changed {
				fail("delivery.ownership", "reclaim did not replace the prior examiner")
			}
		}
		if last.Action.Op == "stale-release" {
			var before deliveryFacts
			if len(turns) < 2 {
				fail("delivery.ownership", "missing successor turn before stale release")
			} else if err := json.Unmarshal(turns[len(turns)-2].Facts, &before); err != nil {
				fail("delivery.ownership", "invalid successor turn: "+err.Error())
			} else if f.SuccessorRun != before.SuccessorRun || f.Examiner != before.Examiner || f.ExaminerStart != before.ExaminerStart || f.LeaseEpoch != before.LeaseEpoch {
				fail("delivery.ownership", "stale release changed successor ownership")
			}
			if f.LaneState != run.LaneStateLeased {
				fail("delivery.ownership", "stale release changed successor lease")
			} else if f.Name == "same-run-successor" && (f.Examiner == "" || f.SuccessorRun != f.Run) {
				fail("delivery.ownership", "stale release changed same-run successor")
			} else if f.Name == "other-run-successor" && (f.SuccessorRun != "run-successor" || f.Examiner != "") {
				fail("delivery.ownership", "stale release changed different-run successor")
			}
		}
		if f.Name == "same-run-successor" && last.Action.Op == "successor-release" && (f.LaneState != run.LaneStateIdle || f.Examiner != "") {
			fail("delivery.ownership", "successor release did not release its own claim")
		}
		if f.Name == "other-run-successor" && last.Action.Op == "competing-claim" && (!f.ClaimRefused || f.SuccessorRun != "run-successor" || f.LaneState != run.LaneStateLeased) {
			fail("delivery.ownership", "different-run contender displaced successor")
		}
	}
	progress := dst.CheckProgress(dst.Progress{Round: last.Action.Round, Bound: c.RecoveryRounds, Goals: c.Goals,
		Offered: f.Offered, Served: f.Served, CanAct: f.CanAct,
		Observed: func() map[string]dst.ProgressItem {
			out := map[string]dst.ProgressItem{}
			for _, item := range last.Items {
				out[item.ID] = dst.ProgressItem{State: item.State, Next: deliveryEnabled(last.Observation)}
			}
			return out
		}(), Safety: findings})
	if progress != "pass" && progress != "continue" {
		findings[len(findings)-1].Outcome, findings[len(findings)-1].Reason = progress, progress
	}
	return findings
}

func executeDelivery(t *testing.T, c dst.Case, m dst.Manifest, tools, runner string, expected *dst.Result) (dst.Result, string) {
	t.Helper()
	var archive *dst.Artifact
	var dir string
	if root := os.Getenv("TILLR_DST_OUT"); root != "" {
		var err error
		archive, err = dst.NewArtifact(root, c, m, projectDelivery)
		if err != nil {
			t.Fatalf("delivery archive: %v", err)
		}
		dir = archive.Dir
		t.Logf("archive=%s", dir)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	a := &deliveryAdapter{t: t, caseSpec: c, tools: tools, runner: runner}
	r, err := dst.ReplayAgainst(ctx, c, a, deliveryEnabled, checkDelivery, archive, expected, projectDelivery)
	if err != nil {
		t.Errorf("driver: archive: %v; %s/%s at turn %d: %s", err, r.Outcome, r.Code, r.Turn, r.Reason)
	}
	return r, dir
}

func changedDeliverySource(saved, current dst.Manifest) bool {
	changed := func(before, after string) bool { return before != "" && after != "" && before != after }
	return changed(saved.Revision, current.Revision) || changed(strings.ToLower(saved.Diff), strings.ToLower(current.Diff))
}

func replayDelivery(t *testing.T, name string) dst.Result {
	t.Helper()
	c, err := dst.ResolveCase(deliveryCase(name))
	if err != nil {
		t.Fatal(err)
	}
	m := deliveryManifest(t)
	tools, runner := "", ""
	if name == "duplicate-resume" || name == "stale-resume" {
		tools, runner = buildRecoveryLandingTools(t), continuationRunBin(t)
	}
	var results []dst.Result
	var dir string
	for _, execution := range []string{"original", "replay"} {
		t.Run(execution, func(t *testing.T) {
			var expected *dst.Result
			if len(results) == 1 {
				expected = &results[0]
			}
			r, path := executeDelivery(t, c, m, tools, runner, expected)
			results = append(results, r)
			dir = path
		})
	}
	if len(results) != 2 {
		t.Fatalf("%s: require original and replay, got %d", c.ID, len(results))
	}
	got := dst.Compare(results[0], results[1], projectDelivery)
	if dir != "" {
		comparison, err := json.Marshal(struct {
			Outcome, Code, Reason string
			Turn                  int
		}{got.Outcome, got.Code, got.Reason, got.Turn})
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, "comparison.json"), comparison, 0600)
		}
		if err != nil {
			t.Errorf("delivery comparison: %v", err)
		}
	}
	if got.Outcome == "pass" {
		testDeliveryControls(t, got)
	}
	return got
}

func testDeliveryControls(t *testing.T, r dst.Result) {
	t.Helper()
	var cases []struct {
		turn   int
		code   string
		mutate func(*deliveryFacts)
	}
	for i, turn := range r.Turns {
		var f deliveryFacts
		if err := json.Unmarshal(turn.Facts, &f); err != nil {
			t.Fatal(err)
		}
		switch turn.Action.Op {
		case "scan":
			if f.Mode == "hint" {
				cases = append(cases, struct {
					turn   int
					code   string
					mutate func(*deliveryFacts)
				}{i, "delivery.hint", func(f *deliveryFacts) { f.ScanSawCommit = false }})
			}
		case "tick":
			cases = append(cases, struct {
				turn   int
				code   string
				mutate func(*deliveryFacts)
			}{i, "delivery.fallback", func(f *deliveryFacts) { f.Coordinators = f.Coordinators[:1] }})
		case "redeliver-immediate":
			cases = append(cases, struct {
				turn   int
				code   string
				mutate func(*deliveryFacts)
			}{i, "delivery.resume", func(f *deliveryFacts) { f.SegmentsAfter++ }})
		case "redeliver-late":
			cases = append(cases, struct {
				turn   int
				code   string
				mutate func(*deliveryFacts)
			}{i, "delivery.resume", func(f *deliveryFacts) { f.Candidate = false }})
		case "stale-release":
			cases = append(cases, struct {
				turn   int
				code   string
				mutate func(*deliveryFacts)
			}{i, "delivery.ownership", func(f *deliveryFacts) { f.LaneState = run.LaneStateIdle }})
		}
	}
	if len(cases) == 0 {
		t.Fatal("delivery control corpus did not select any real turn")
	}
	for _, tc := range cases {
		prefix := slices.Clone(r.Turns[:tc.turn+1])
		var f deliveryFacts
		if err := json.Unmarshal(prefix[tc.turn].Facts, &f); err != nil {
			t.Fatal(err)
		}
		tc.mutate(&f)
		raw, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		prefix[tc.turn].Facts = raw
		checks := checkDelivery(r.Case, prefix)
		if !slices.ContainsFunc(checks, func(f dst.Finding) bool { return f.Code == tc.code && f.Outcome == "safety" }) {
			t.Fatalf("negative control at turn %d wanted %s safety, got %+v", tc.turn+1, tc.code, checks)
		}
		t.Logf("%s negative control at turn %d", tc.code, tc.turn+1)
	}
}

func TestDSTDelivery(t *testing.T) {
	for _, name := range deliveryNames {
		t.Run(name, func(t *testing.T) {
			r := replayDelivery(t, name)
			if r.Outcome != "pass" {
				raw, _ := json.Marshal(r.Turns)
				t.Fatalf("%s at %d: %s (%s) trace=%s", r.Outcome, r.Turn, r.Code, r.Reason, raw)
			}
		})
	}
}

func TestDSTReplayDelivery(t *testing.T) {
	path := os.Getenv("TILLR_DST_CASE")
	if path == "" {
		t.Skip("set TILLR_DST_CASE to a saved case.json")
	}
	saved, first, err := dst.LoadArtifact(path, projectDelivery)
	if err != nil {
		t.Fatalf("unverified delivery archive: %v", err)
	}
	if err := validateDeliveryCase(first.Case); err != nil {
		t.Fatalf("unverified: %v", err)
	}
	if saved.GeneratorVersion != "fixed" || saved.Input != "fixed" || saved.MaxFaults != 1 {
		t.Fatal("unverified: unsupported delivery manifest")
	}
	tools, runner := "", ""
	if first.Case.Inputs[0] == "duplicate-resume" || first.Case.Inputs[0] == "stale-resume" {
		tools, runner = buildRecoveryLandingTools(t), continuationRunBin(t)
	}
	current := deliveryManifest(t)
	expected := &first
	if changedDeliverySource(saved, current) {
		expected = nil
	}
	fresh, dir := executeDelivery(t, first.Case, current, tools, runner, expected)
	got := dst.Compare(first, fresh, projectDelivery)
	if dir != "" {
		raw, marshalErr := json.Marshal(struct {
			Outcome, Code, Reason string
			Turn                  int
		}{got.Outcome, got.Code, got.Reason, got.Turn})
		if marshalErr == nil {
			marshalErr = os.WriteFile(filepath.Join(dir, "comparison.json"), raw, 0600)
		}
		if marshalErr != nil {
			t.Errorf("delivery comparison: %v", marshalErr)
		}
	}
	if expected == nil {
		t.Logf("source changed: %s/%s to %s/%s; comparison %s/%s at turn %d: %s", saved.Revision, saved.Diff, current.Revision, current.Diff, got.Outcome, got.Code, got.Turn, got.Reason)
		got = fresh
	}
	if got.Outcome != "pass" {
		t.Fatalf("%s at turn %d: %s: %s", got.Outcome, got.Turn, got.Code, got.Reason)
	}
}
