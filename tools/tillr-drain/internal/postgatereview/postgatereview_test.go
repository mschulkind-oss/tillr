package postgatereview

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/contextdag"
	"github.com/mschulkind-oss/tillr-drain/internal/diffreview"
	"github.com/mschulkind-oss/tillr-drain/internal/reviewcheck"
	"github.com/mschulkind-oss/tillr/reviewrules"
	"github.com/mschulkind-oss/tillr/settings"
)

const head = "1111111111111111111111111111111111111111"

func designBook() reviewrules.Rulebook {
	return reviewrules.Rulebook{
		ID: reviewrules.DesignDocumentStyleID, Include: []string{"docs/**/*.md"}, RepairActor: "designer",
		Rules: []reviewrules.Rule{{ID: "headers", Text: "Every design has a header."}},
	}
}

const livePlan = "---\nstage: DECIDED\n---\n# Plan\n\n**Design stamped at:** `%s`\n\n## Tasks\n\n### Task a1: do it\n"

func plan(stamp string) string { return strings.Replace(livePlan, "%s", stamp, 1) }

const liveDesign = "---\nstage: DECIDED\n---\n# Design\n"

func TestClassifySkips(t *testing.T) {
	t.Parallel()
	books := []reviewrules.Rulebook{designBook()}
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	cases := []struct {
		name string
		c    reviewrules.Candidate
		want string
	}{
		{"empty diff", reviewrules.Candidate{Stage: reviewrules.StageFinalMerge, HeadSHA: head}, SkipEmptyDiff},
		{"automatic revert", reviewrules.Candidate{Stage: reviewrules.StageFinalMerge, HeadSHA: head, Revert: true,
			Files: []reviewrules.FileChange{{Path: "tools/x.go", After: "package x"}}}, SkipRevert},
		{"stamp refresh", reviewrules.Candidate{Stage: reviewrules.StageEarlyCut, HeadSHA: head,
			Files: []reviewrules.FileChange{{Path: "docs/design/x-plan.md", Before: plan(a), After: plan(b)}}}, SkipStampRefresh},
	}
	for _, tc := range cases {
		cls := Classify(books, settings.Review{}, tc.c)
		if cls.Skipped != tc.want {
			t.Errorf("%s: Skipped = %q, want %q", tc.name, cls.Skipped, tc.want)
		}
		if NeedsReaders(cls) {
			t.Errorf("%s: a skipped candidate needs no reader", tc.name)
		}
	}
}

func TestClassifyStampRefreshWithTaskChangeIsReviewed(t *testing.T) {
	t.Parallel()
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	c := reviewrules.Candidate{Stage: reviewrules.StageEarlyCut, HeadSHA: head, Files: []reviewrules.FileChange{
		{Path: "docs/design/x-plan.md", Before: plan(a), After: plan(b) + "### Task a2: more\n"},
	}}
	cls := Classify(nil, settings.Review{}, c)
	if cls.Skipped != "" || !cls.PlanReadiness.Triggered || !NeedsReaders(cls) {
		t.Fatalf("a stamp refresh that also changes tasks must trigger plan readiness: %+v", cls)
	}
	// A stamp refresh beside another changed file is not mechanical.
	c.Files = []reviewrules.FileChange{
		{Path: "docs/design/x-plan.md", Before: plan(a), After: plan(b)},
		{Path: "tools/x.go", After: "package x"},
	}
	if Classify(nil, settings.Review{}, reviewrules.Candidate{Stage: reviewrules.StageFinalMerge, HeadSHA: head, Files: c.Files}).Skipped != "" {
		t.Fatal("a mixed commit is not a mechanical stamp refresh")
	}
}

func TestClassifyConflictAnswerArtifactSatisfiesAudit(t *testing.T) {
	t.Parallel()
	c := reviewrules.Candidate{Stage: reviewrules.StageEarlyCut, HeadSHA: head, Files: []reviewrules.FileChange{
		{Path: "docs/design/x.md", After: liveDesign},
	}}
	if cls := Classify(nil, settings.Review{}, c); !cls.DesignAudit.Triggered {
		t.Fatalf("a live design triggers the fact audit: %+v", cls.DesignAudit)
	}
	c.Artifacts = []reviewrules.CheckArtifact{{Workflow: reviewrules.ConflictAnswerWorkflow, HeadSHA: "other", Passed: true}}
	if cls := Classify(nil, settings.Review{}, c); !cls.DesignAudit.Triggered {
		t.Fatal("an artifact on another head does not satisfy the audit")
	}
	c.Artifacts = append(c.Artifacts, reviewrules.CheckArtifact{Workflow: reviewrules.ConflictAnswerWorkflow, HeadSHA: head, Passed: true})
	cls := Classify(nil, settings.Review{}, c)
	if cls.DesignAudit.Triggered || NeedsReaders(cls) {
		t.Fatalf("a passing conflict-answer@v1 artifact on head_sha must keep review from running twice: %+v", cls.DesignAudit)
	}
}

func TestClassifyIsDeterministic(t *testing.T) {
	t.Parallel()
	c := reviewrules.Candidate{Stage: reviewrules.StageFinalMerge, HeadSHA: head, Files: []reviewrules.FileChange{
		{Path: "docs/design/z.md", After: liveDesign}, {Path: "tools/a.go", After: "package a"}, {Path: "docs/design/a.md", After: liveDesign},
	}}
	first := Classify([]reviewrules.Rulebook{designBook()}, settings.Review{}, c)
	for i := 0; i < 5; i++ {
		if got := Classify([]reviewrules.Rulebook{designBook()}, settings.Review{}, c); !reflect.DeepEqual(got, first) {
			t.Fatalf("classification differs between runs:\n%+v\n%+v", got, first)
		}
	}
	if !first.Landing.Triggered || !first.DesignAudit.Triggered || len(first.Rulebooks) != 1 {
		t.Fatalf("unexpected routing: %+v", first)
	}
}

// fakeReader returns a reader whose verdict is "pass", "object:<key>" or anything else
// (malformed), with one objection for the given actor.
func fakeReader(name, seat, actorName string) Reader {
	return Reader{Name: name, Seat: seat, Brief: "brief " + name, Validate: func(raw []byte) (Verdict, error) {
		s := string(raw)
		switch {
		case s == "pass":
			return Verdict{Pass: true}, nil
		case strings.HasPrefix(s, "object:"):
			return Verdict{Key: s, Objections: []reviewcheck.Objection{{Reader: seat, Actor: actorName, File: name + ".md", Text: s}}}, nil
		}
		return Verdict{}, errors.New("not a verdict")
	}}
}

type fakeTree struct {
	mu       sync.Mutex
	state    map[string]WorktreeState
	restored []string
}

func (f *fakeTree) hooks(run func(s Session, tree *fakeTree) []byte) Hooks {
	return Hooks{
		Run: func(_ context.Context, s Session) ([]byte, error) { return run(s, f), nil },
		Probe: func(_ context.Context, r string) (WorktreeState, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if st, ok := f.state[r]; ok {
				return st, nil
			}
			return WorktreeState{Head: head}, nil
		},
		Restore: func(_ context.Context, r, sha string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.restored = append(f.restored, r+"@"+sha)
			f.state[r] = WorktreeState{Head: sha}
			return nil
		},
	}
}

func (f *fakeTree) set(r string, st WorktreeState) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state[r] = st
}

func kinds(evs []Event) []string {
	var out []string
	for _, e := range evs {
		out = append(out, e.Kind+" "+e.Reader)
	}
	return out
}

func TestRunReadersConcurrentReadOnlyAgainstHead(t *testing.T) {
	t.Parallel()
	readers := []Reader{fakeReader("compliance", reviewcheck.ReaderCompliance, ""), fakeReader("landing", reviewcheck.ReaderReview, "")}
	var running, peak int32
	both := make(chan struct{})
	var once sync.Once
	tree := &fakeTree{state: map[string]WorktreeState{}}
	h := tree.hooks(func(s Session, _ *fakeTree) []byte {
		if !s.ReadOnly || s.HeadSHA != head || s.Attempt != 1 {
			t.Errorf("session %+v: want read-only first attempt on the gated head", s)
		}
		n := atomic.AddInt32(&running, 1)
		if n == 2 {
			once.Do(func() { close(both) })
		}
		select {
		case <-both:
		case <-time.After(5 * time.Second):
		}
		if n > atomic.LoadInt32(&peak) {
			atomic.StoreInt32(&peak, n)
		}
		atomic.AddInt32(&running, -1)
		return []byte("pass")
	})
	res, err := RunReaders(context.Background(), head, readers, h)
	if err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(&peak) != 2 {
		t.Fatalf("readers did not run concurrently: peak %d", peak)
	}
	if len(res.Verdicts) != 2 || len(res.Unreadable) != 0 || len(tree.restored) != 0 {
		t.Fatalf("unexpected result: %+v restored=%v", res, tree.restored)
	}
	if got := Decide(res, nil, ""); got.Action != ActionAdvance {
		t.Fatalf("all clean must advance, got %+v", got)
	}
}

func TestRunReadersDirtyReaderRestoredAndRetried(t *testing.T) {
	t.Parallel()
	readers := []Reader{fakeReader("compliance", reviewcheck.ReaderCompliance, ""), fakeReader("landing", reviewcheck.ReaderReview, "")}
	tree := &fakeTree{state: map[string]WorktreeState{}}
	var attempts sync.Map
	h := tree.hooks(func(s Session, f *fakeTree) []byte {
		attempts.Store(s.Reader+"#"+string(rune('0'+s.Attempt)), true)
		if s.Reader == "landing" && s.Attempt == 1 {
			f.set("landing", WorktreeState{Head: "2222", Dirty: true})
			return []byte("object:tainted")
		}
		return []byte("pass")
	})
	res, err := RunReaders(context.Background(), head, readers, h)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(tree.restored, []string{"landing@" + head}) {
		t.Fatalf("restored = %v, want the landing worktree back on the gated head", tree.restored)
	}
	if _, ok := attempts.Load("landing#2"); !ok {
		t.Fatal("a tainted reader must retry in a fresh session")
	}
	if _, ok := attempts.Load("compliance#2"); ok {
		t.Fatal("a clean reader must not retry")
	}
	for _, v := range res.Verdicts {
		if v.Key == "object:tainted" {
			t.Fatal("the tainted verdict must be discarded")
		}
	}
	want := []string{EventVerdict + " compliance", EventTainted + " landing", EventRetry + " landing", EventVerdict + " landing"}
	if got := kinds(res.Events); !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	if got := Decide(res, nil, ""); got.Action != ActionAdvance {
		t.Fatalf("a clean retry must advance, got %+v", got)
	}
}

func TestRunReadersSecondDirtyOrMalformedIsUnreadable(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"dirty", "malformed", "moved-head"} {
		t.Run(mode, func(t *testing.T) {
			readers := []Reader{fakeReader("compliance", reviewcheck.ReaderCompliance, "")}
			tree := &fakeTree{state: map[string]WorktreeState{}}
			h := tree.hooks(func(s Session, f *fakeTree) []byte {
				switch mode {
				case "dirty":
					f.set("compliance", WorktreeState{Head: head, Dirty: true})
				case "moved-head":
					f.set("compliance", WorktreeState{Head: "3333"})
				}
				return []byte("garbage")
			})
			res, err := RunReaders(context.Background(), head, readers, h)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(res.Unreadable, []string{"compliance"}) || len(res.Verdicts) != 0 {
				t.Fatalf("result = %+v, want compliance unreadable", res)
			}
			last := res.Events[len(res.Events)-1]
			if last.Kind != EventUnreadable || last.Attempt != MaxAttempts {
				t.Fatalf("last event = %+v", last)
			}
			if mode != "malformed" && len(tree.restored) != 2 {
				t.Fatalf("each dirty attempt must be restored: %v", tree.restored)
			}
			r := Decide(res, nil, "")
			if r.Action != ActionUnreadable || !reflect.DeepEqual(r.Unreadable, []string{"compliance"}) {
				t.Fatalf("route = %+v, want unreadable hold", r)
			}
		})
	}
}

func TestRunReadersSessionErrorRetries(t *testing.T) {
	t.Parallel()
	readers := []Reader{fakeReader("landing", reviewcheck.ReaderReview, "")}
	tree := &fakeTree{state: map[string]WorktreeState{}}
	h := tree.hooks(nil)
	h.Run = func(_ context.Context, s Session) ([]byte, error) {
		if s.Attempt == 1 {
			return nil, errors.New("session crashed")
		}
		return []byte("pass"), nil
	}
	res, err := RunReaders(context.Background(), head, readers, h)
	if err != nil || len(res.Verdicts) != 1 || len(res.Unreadable) != 0 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

func TestRunReadersHaltShortCircuitsWithoutValidateOrRetry(t *testing.T) {
	t.Parallel()
	quota := errors.New("quota refused")
	var validated, runs atomic.Int32
	readers := []Reader{fakeReader("compliance", reviewcheck.ReaderCompliance, ""), fakeReader("landing", reviewcheck.ReaderReview, "")}
	for i := range readers {
		readers[i].Validate = func(raw []byte) (Verdict, error) {
			validated.Add(1)
			return Verdict{Pass: true}, nil
		}
	}
	tree := &fakeTree{state: map[string]WorktreeState{}}
	h := tree.hooks(nil)
	h.Run = func(ctx context.Context, s Session) ([]byte, error) {
		runs.Add(1)
		if s.Reader == "landing" {
			return nil, &Halt{Err: quota}
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	res, err := RunReaders(context.Background(), head, readers, h)
	var halt *Halt
	if !errors.As(err, &halt) || !errors.Is(err, quota) {
		t.Fatalf("err = %v, want the Halt wrapping the quota refusal", err)
	}
	if len(res.Verdicts) != 0 || len(res.Unreadable) != 0 || len(res.Events) != 0 {
		t.Fatalf("halted round recorded %+v, want nothing", res)
	}
	if validated.Load() != 0 {
		t.Fatalf("Validate ran %d times on a halted round", validated.Load())
	}
	if runs.Load() != 2 {
		t.Fatalf("Run invoked %d times, want once per reader (2)", runs.Load())
	}
}

func TestRunReadersRestoreFailureIsError(t *testing.T) {
	t.Parallel()
	readers := []Reader{fakeReader("landing", reviewcheck.ReaderReview, "")}
	tree := &fakeTree{state: map[string]WorktreeState{"landing": {Head: head, Dirty: true}}}
	h := tree.hooks(func(Session, *fakeTree) []byte { return []byte("pass") })
	h.Restore = func(context.Context, string, string) error { return errors.New("locked") }
	if _, err := RunReaders(context.Background(), head, readers, h); err == nil {
		t.Fatal("a failed restore must be returned")
	}
}

func TestRunReadersAcquireCapHookBoundsConcurrency(t *testing.T) {
	t.Parallel()
	readers := []Reader{
		fakeReader("compliance", reviewcheck.ReaderCompliance, ""),
		fakeReader("landing", reviewcheck.ReaderReview, ""),
	}
	tree := &fakeTree{state: map[string]WorktreeState{}}
	sem := make(chan struct{}, 1)
	var live, peak atomic.Int32
	h := tree.hooks(func(Session, *fakeTree) []byte {
		cur := live.Add(1)
		for {
			prev := peak.Load()
			if cur <= prev || peak.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
		live.Add(-1)
		return []byte("pass")
	})
	h.Acquire = func(ctx context.Context, _ Session) (func(), error) {
		select {
		case sem <- struct{}{}:
			return func() { <-sem }, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	res, err := RunReaders(context.Background(), head, readers, h)
	if err != nil {
		t.Fatalf("RunReaders: %v", err)
	}
	if len(res.Verdicts) != 2 || len(res.Unreadable) != 0 {
		t.Fatalf("res = %+v, want 2 clean verdicts", res)
	}
	if got := peak.Load(); got != 1 {
		t.Fatalf("peak concurrent readers = %d, want 1 under Acquire cap", got)
	}
}

func verdicts(vs ...Verdict) RunResult { return RunResult{Verdicts: vs} }

func objection(reader, seat, actorName, key, file string) Verdict {
	return Verdict{Reader: reader, Seat: seat, Key: key, Objections: []reviewcheck.Objection{{Reader: seat, Actor: actorName, File: file, Text: key}}}
}

func TestDecideRouting(t *testing.T) {
	t.Parallel()
	comp := objection("compliance", reviewcheck.ReaderCompliance, "", "compliance:k1", "b.go")
	land := objection("landing", reviewcheck.ReaderReview, reviewcheck.ActorWorker, "landing:k2", "a.go")

	t.Run("first objections join in one worker turn", func(t *testing.T) {
		r := Decide(verdicts(comp, land), nil, "")
		if r.Action != ActionReturn || len(r.Batches) != 1 || r.Batches[0].Actor != reviewcheck.ActorWorker || len(r.Turns) != 1 {
			t.Fatalf("route = %+v", r)
		}
		if r.Batches[0].Objections[0].File != "a.go" {
			t.Fatal("joined objections are sorted by file")
		}
		if !reflect.DeepEqual(r.Keys, []string{"compliance:k1", "landing:k2"}) {
			t.Fatalf("keys = %v", r.Keys)
		}
	})
	t.Run("changed objection returns", func(t *testing.T) {
		r := Decide(verdicts(land), []string{"landing:older"}, "fixed it")
		if r.Action != ActionReturn || len(r.Repeats) != 0 {
			t.Fatalf("route = %+v", r)
		}
	})
	t.Run("designer repair staged before worker return", func(t *testing.T) {
		doc := objection("compliance", reviewcheck.ReaderCompliance, reviewcheck.ActorDesigner, "compliance:k3", "docs/x.md")
		r := Decide(verdicts(doc, land), nil, "")
		if r.Action != ActionReturn || len(r.Batches) != 2 || r.Batches[0].Actor != reviewcheck.ActorDesigner || r.Batches[1].Actor != reviewcheck.ActorWorker {
			t.Fatalf("route = %+v", r)
		}
		if !strings.Contains(r.Turns[0], "designer") {
			t.Fatalf("first turn = %q", r.Turns[0])
		}
		if !r.DesignerFirst || len(r.DesignerKeys) != 1 || r.DesignerKeys[0] != "compliance:k3" {
			t.Fatalf("designer-first = %v keys %v, want only the designer reader's key", r.DesignerFirst, r.DesignerKeys)
		}
	})
	t.Run("identical repeat stops for the owner", func(t *testing.T) {
		r := Decide(verdicts(comp, land), []string{"landing:k2"}, "the test is not needed")
		if r.Action != ActionOwnerStop || !reflect.DeepEqual(r.Repeats, []string{"landing:k2"}) {
			t.Fatalf("route = %+v", r)
		}
		if !strings.Contains(r.Objection, "landing:k2") || r.WriterResponse != "the test is not needed" {
			t.Fatalf("owner stop must preserve the objection and the writer response: %+v", r)
		}
	})
	t.Run("all clean advances", func(t *testing.T) {
		if r := Decide(verdicts(Verdict{Reader: "compliance", Pass: true}), []string{"x"}, ""); r.Action != ActionAdvance {
			t.Fatalf("route = %+v", r)
		}
	})
}

func TestComplianceReaderValidatesAndKeys(t *testing.T) {
	t.Parallel()
	in := reviewcheck.ComplianceInput{
		HeadSHA: head, VerdictPath: "v.json",
		Policies: []reviewrules.RulebookMatch{{Rulebook: designBook(), Files: []string{"docs/a.md"}}},
		Files:    []reviewcheck.ComplianceFile{{Path: "docs/a.md", Content: "no header here\n"}},
	}
	r := ComplianceReader(in, FingerprintContext{})
	if r.Seat != reviewcheck.ReaderCompliance || !strings.Contains(r.Brief, "design-document-style") {
		t.Fatalf("reader = %+v", r)
	}
	if _, err := r.Validate([]byte(`{"outcome":"maybe"}`)); err == nil {
		t.Fatal("an invalid verdict must fail validation")
	}
	v, err := r.Validate([]byte(`{"outcome":"objection","findings":[{"policy":"design-document-style","heading":"headers","rule_quote":"Every design has a header.","file":"docs/a.md","place":"top","line_quote":"no header here","why":"missing"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if v.Pass || v.Key == "" || len(v.Objections) != 1 || v.Objections[0].Actor != reviewcheck.ActorDesigner {
		t.Fatalf("verdict = %+v", v)
	}
}

func TestLandingReaderCannotJudgeIsMalformed(t *testing.T) {
	t.Parallel()
	r := LandingReader(reviewcheck.LandingInput{ChangedPaths: []string{"tools/a.go"}}, FingerprintContext{})
	if _, err := r.Validate([]byte(`{"outcome":"cannot-judge","criteria":[],"findings":[],"paths":[{"path":"tools/a.go","read":false}]}`)); err == nil {
		t.Fatal("cannot-judge is not a usable verdict")
	}
	v, err := r.Validate([]byte(`{"outcome":"objection","criteria":[],"findings":[{"category":"bug","path":"tools/a.go","line":3,"what":"off by one","why":"loop"}],"paths":[{"path":"tools/a.go","read":true}]}`))
	if err != nil || v.Pass || !strings.HasPrefix(v.Key, "landing:") || v.Objections[0].Actor != reviewcheck.ActorWorker {
		t.Fatalf("verdict = %+v err = %v", v, err)
	}
}

func TestPlanAndAuditReadersRepairByDesigner(t *testing.T) {
	t.Parallel()
	p := PlanReader(reviewcheck.PlanInput{PlanPath: "docs/design/x-plan.md"}, FingerprintContext{})
	v, err := p.Validate([]byte(`{"outcome":"objection","findings":[{"task":"a1","check":"verify-command","section":"","question":"","why":"no verify"}]}`))
	if err != nil || v.Objections[0].Actor != reviewcheck.ActorDesigner || !strings.HasPrefix(v.Key, "plan:") {
		t.Fatalf("plan verdict = %+v err = %v", v, err)
	}
	a := AuditReader(reviewcheck.AuditInput{DocPath: "docs/design/x.md"}, FingerprintContext{})
	if _, err := a.Validate([]byte(`{"outcome":"objection","findings":[{"category":"style","path":"p","claim":"c","checked":"k","actual":"a"}]}`)); err == nil {
		t.Fatal("subjective audit categories are invalid")
	}
	v, err = a.Validate([]byte(`{"outcome":"pass","findings":[]}`))
	if err != nil || !v.Pass {
		t.Fatalf("audit verdict = %+v err = %v", v, err)
	}
}

func proseComplianceVerdict(policy, heading, file, place string) Verdict {
	f := reviewcheck.ComplianceFinding{Policy: policy, Heading: heading, File: file, Place: place}
	return Verdict{
		Reader: "compliance",
		Seat:   reviewcheck.ReaderCompliance,
		Key:    reviewcheck.ComplianceKey([]reviewcheck.ComplianceFinding{f}),
		Objections: []reviewcheck.Objection{{
			Reader:    reviewcheck.ReaderCompliance,
			Actor:     reviewcheck.ActorDesigner,
			File:      file,
			Text:      policy + " / " + heading + " at " + place + ": missing rejected alternative",
			Policy:    policy,
			Heading:   heading,
			Place:     place,
			ProseOnly: reviewcheck.IsProseOnlyCompliance(policy, heading),
		}},
	}
}

func TestDecideProseOnlyComplianceCap(t *testing.T) {
	t.Parallel()
	const doc = "docs/design/feature.md"

	t.Run("first design-doc-tradeoffs objection on brand-new doc triggers 1 normal repair round", func(t *testing.T) {
		v1 := proseComplianceVerdict("design-document-style", "design-doc-tradeoffs", doc, "Section 3")
		r := DecideWithOptions(verdicts(v1), nil, "", DecideOptions{})
		if r.Action != ActionReturn || len(r.Keys) != 1 || len(r.Advisory) != 0 {
			t.Fatalf("attempt 1 route = %+v, want ActionReturn with 1 key and no advisory", r)
		}
		if !r.DesignerFirst || len(r.Batches) != 1 || r.Batches[0].Actor != reviewcheck.ActorDesigner {
			t.Fatalf("attempt 1 batches = %+v, want designer batch", r.Batches)
		}
	})

<<<<<<< ours
	t.Run("repeated design-doc-tradeoffs stops only at the same place", func(t *testing.T) {
=======
	t.Run("repeated design-doc-tradeoffs stops for the owner only at the same place", func(t *testing.T) {
>>>>>>> theirs
		v1 := proseComplianceVerdict("design-document-style", "design-doc-tradeoffs", doc, "Section 3")
		r1 := DecideWithOptions(verdicts(v1), nil, "", DecideOptions{})
		if r1.Action != ActionReturn {
			t.Fatalf("attempt 1 route = %+v, want ActionReturn", r1)
		}
		r2Same := DecideWithOptions(verdicts(v1), r1.Keys, "added rejected alternative", DecideOptions{})
		if r2Same.Action != ActionOwnerStop || len(r2Same.Repeats) == 0 || len(r2Same.Advisory) != 0 {
			t.Fatalf("same place route = %+v, want ActionOwnerStop", r2Same)
		}
		v2Diff := proseComplianceVerdict("design-document-style", "design-doc-tradeoffs", doc, "Section 5")
		r2Diff := DecideWithOptions(verdicts(v2Diff), r1.Keys, "fixed section 3", DecideOptions{})
		if r2Diff.Action != ActionReturn || len(r2Diff.Repeats) != 0 {
<<<<<<< ours
			t.Fatalf("different place route = %+v, want ActionReturn without a repeat", r2Diff)
=======
			t.Fatalf("different place route = %+v, want ActionReturn as a new finding", r2Diff)
>>>>>>> theirs
		}
		// A different file is not a repeat.
		v2File := proseComplianceVerdict("design-document-style", "design-doc-tradeoffs", "docs/design/other.md", "Section 3")
		if r := DecideWithOptions(verdicts(v2File), r1.Keys, "", DecideOptions{}); r.Action != ActionReturn {
			t.Fatalf("other file route = %+v, want ActionReturn", r)
		}
	})

	t.Run("one repeated finding among changed ones stops without any counter", func(t *testing.T) {
		f1 := reviewcheck.ComplianceFinding{Policy: "design-document-style", Heading: "design-doc-tradeoffs", File: doc, Place: "Section 3"}
		f2 := reviewcheck.ComplianceFinding{Policy: "design-document-style", Heading: "design-doc-status", File: doc, Place: "Header"}
		prior := []string{reviewcheck.ComplianceKey([]reviewcheck.ComplianceFinding{f1, f2})}
<<<<<<< ours
		// f2 was fixed, f1 moved and a new finding appeared: neither finding repeats.
=======
		// f2 was fixed, f1 moved and a new finding appeared: these are forward progress.
>>>>>>> theirs
		v := proseComplianceVerdict("design-document-style", "design-doc-tradeoffs", doc, "Section 7")
		n := proseComplianceVerdict("design-document-style", "design-doc-new", doc, "Section 1")
		v.Objections = append(v.Objections, n.Objections...)
		v.Key = reviewcheck.ComplianceKeyFromObjections(v.Objections)
		for i := 0; i < 3; i++ { // the same input routes the same way every time
			r := DecideWithOptions(verdicts(v), prior, "fixed", DecideOptions{})
			if r.Action != ActionReturn || len(r.Repeats) != 0 {
<<<<<<< ours
				t.Fatalf("route %d = %+v, want ActionReturn without a repeat", i, r)
=======
				t.Fatalf("route %d = %+v, want ActionReturn for changed findings", i, r)
>>>>>>> theirs
			}
		}
	})

	t.Run("functional objection alongside prose-only objection still blocks normally", func(t *testing.T) {
		v1 := proseComplianceVerdict("design-document-style", "design-doc-tradeoffs", doc, "Section 3")
		r1 := DecideWithOptions(verdicts(v1), nil, "", DecideOptions{})

		v2Prose := proseComplianceVerdict("design-document-style", "design-doc-tradeoffs", doc, "Section 3")
		v2Bug := objection("landing", reviewcheck.ReaderReview, reviewcheck.ActorWorker, "landing:bug:pkg/x.go", "pkg/x.go")
		// The bug alone is a first objection and returns to the worker.
		rBug := DecideWithOptions(verdicts(v2Bug), r1.Keys, "edited doc", DecideOptions{})
		if rBug.Action != ActionReturn || rBug.DesignerFirst || len(rBug.Batches) != 1 || rBug.Batches[0].Actor != reviewcheck.ActorWorker {
			t.Fatalf("bug route = %+v, want worker ActionReturn", rBug)
		}
		// A prose finding at a new place and a new worker finding are both returned.
		r2 := DecideWithOptions(verdicts(v2Prose, v2Bug), r1.Keys, "edited doc", DecideOptions{})
		if r2.Action != ActionReturn || len(r2.Repeats) != 0 {
			t.Fatalf("route = %+v, want ActionReturn for findings at new places", r2)
		}

		// A mixed compliance verdict with a moved prose-only finding still returns.
		mixed := Verdict{
			Reader: "compliance",
			Seat:   reviewcheck.ReaderCompliance,
			Key: reviewcheck.ComplianceKey([]reviewcheck.ComplianceFinding{
				{Policy: "design-document-style", Heading: "design-doc-tradeoffs", File: doc, Place: "Section 3"},
				{Policy: "repo-pack-and-scope-rules", Heading: "agents-no-scratch-citation", File: doc, Place: "Section 2"},
			}),
			Objections: []reviewcheck.Objection{
				v2Prose.Objections[0],
				{
					Reader:  reviewcheck.ReaderCompliance,
					Actor:   reviewcheck.ActorWorker,
					File:    doc,
					Text:    "repo-pack-and-scope-rules / agents-no-scratch-citation: cites scratch",
					Policy:  "repo-pack-and-scope-rules",
					Heading: "agents-no-scratch-citation",
					Place:   "Section 2",
				},
			},
		}
		rMixed := DecideWithOptions(verdicts(mixed), r1.Keys, "edited doc", DecideOptions{})
		if rMixed.Action != ActionReturn || len(rMixed.Repeats) != 0 {
			t.Fatalf("mixed route = %+v, want ActionReturn without a repeat", rMixed)
		}
	})

	t.Run("already-landed design doc in build phase degrades design-document-style to advisory immediately", func(t *testing.T) {
		v1 := proseComplianceVerdict("design-document-style", "design-doc-tradeoffs", doc, "Section 3")
		rBuild := DecideWithOptions(verdicts(v1), nil, "", DecideOptions{
			IsBuildPhase: true,
			LandedDocs:   map[string]bool{doc: true},
		})
		if rBuild.Action != ActionAdvance || len(rBuild.Advisory) != 1 || len(rBuild.Keys) != 0 {
			t.Fatalf("build phase landed doc route = %+v, want immediate ActionAdvance with 1 advisory", rBuild)
		}

		// Same doc in a design item (IsBuildPhase == false) still gets its 1 normal repair round.
		rDesign := DecideWithOptions(verdicts(v1), nil, "", DecideOptions{
			IsBuildPhase: false,
			LandedDocs:   map[string]bool{doc: true},
		})
		if rDesign.Action != ActionReturn || len(rDesign.Advisory) != 0 {
			t.Fatalf("design phase landed doc route = %+v, want ActionReturn on attempt 1", rDesign)
		}

		// Brand-new design doc in a build phase (not in LandedDocs) still gets its 1 normal repair round.
		rNewInBuild := DecideWithOptions(verdicts(v1), nil, "", DecideOptions{
			IsBuildPhase: true,
			LandedDocs:   map[string]bool{},
		})
		if rNewInBuild.Action != ActionReturn || len(rNewInBuild.Advisory) != 0 {
			t.Fatalf("build phase brand-new doc route = %+v, want ActionReturn on attempt 1", rNewInBuild)
		}
	})
}

func TestReaderInputKeyInvalidation(t *testing.T) {
	baseFP := FingerprintContext{
		BaseSHA:       "base-a",
		HeadTree:      "tree-a",
		CandidateDiff: "diff-a",
		Preflight: CompliancePreflight{
			CheckedPaths:   []string{"docs/a.md"},
			AncestryChecks: []contextdag.SHAAncestryCheck{{SHA: "abc", IsAncestor: true}},
			PackMirror:     contextdag.PackMirrorStatus{Checked: true, OK: true, Summary: "pass"},
			RulingsRoadmap: "roadmap-a",
		},
	}
	complianceInput := func() reviewcheck.ComplianceInput {
		return reviewcheck.ComplianceInput{
			BaseSHA: "base-a", HeadSHA: "head-a", VerdictPath: "verdict-a",
			Policies: []reviewrules.RulebookMatch{{Rulebook: designBook(), Files: []string{"docs/a.md"}}},
			Files:    []reviewcheck.ComplianceFile{{Path: "docs/a.md", Content: "# A\n", Diff: "diff-a"}},
		}
	}
	landingInput := func() reviewcheck.LandingInput {
		return reviewcheck.LandingInput{BriefInput: diffreview.BriefInput{
			ItemTitle: "Title", Criteria: []diffreview.Criterion{{ID: "c1", Text: "first"}},
			DiffPath: "diff-a", VerdictPath: "verdict-a", EvaluatorInstructions: "instruction-a",
		}, ChangedPaths: []string{"tools/a.go"}, FactCheckReport: "preflight-a", RulingsRoadmap: "roadmap-a"}
	}
	planInput := func() reviewcheck.PlanInput {
		return reviewcheck.PlanInput{PlanPath: "docs/a-plan.md", PlanText: "plan-a", TopicPath: "docs/a.md", TopicText: "topic-a", VerdictPath: "verdict-a", FactCheckReport: "preflight-a", RulingsRoadmap: "roadmap-a"}
	}
	auditInput := func() reviewcheck.AuditInput {
		return reviewcheck.AuditInput{DocPath: "docs/a.md", DocText: "design-a", VerdictPath: "verdict-a", FactCheckReport: "preflight-a", RulingsRoadmap: "roadmap-a"}
	}

	readers := []struct {
		name  string
		build func(FingerprintContext) Reader
	}{
		{"compliance", func(fp FingerprintContext) Reader { return ComplianceReader(complianceInput(), fp) }},
		{"landing", func(fp FingerprintContext) Reader { return LandingReader(landingInput(), fp) }},
		{"plan", func(fp FingerprintContext) Reader { return PlanReader(planInput(), fp) }},
		{"audit", func(fp FingerprintContext) Reader { return AuditReader(auditInput(), fp) }},
	}
	for _, tc := range readers {
		t.Run(tc.name+" invalidates BaseSHA", func(t *testing.T) {
			changed := baseFP
			changed.BaseSHA = "base-b"
			if tc.build(baseFP).InputKey == tc.build(changed).InputKey {
				t.Fatal("BaseSHA change did not invalidate InputKey")
			}
		})
	}
	for _, tc := range readers[1:] {
		t.Run(tc.name+" invalidates whole tree", func(t *testing.T) {
			changed := baseFP
			changed.HeadTree = "tree-b"
			if tc.build(baseFP).InputKey == tc.build(changed).InputKey {
				t.Fatal("whole-tree change did not invalidate InputKey")
			}
		})
		t.Run(tc.name+" invalidates candidate diff", func(t *testing.T) {
			changed := baseFP
			changed.CandidateDiff = "diff-b"
			if tc.build(baseFP).InputKey == tc.build(changed).InputKey {
				t.Fatal("candidate diff change did not invalidate InputKey")
			}
		})
	}

	c := complianceInput()
	c.Files[0].Diff = "diff-b"
	if ComplianceReader(complianceInput(), baseFP).InputKey == ComplianceReader(c, baseFP).InputKey {
		t.Fatal("compliance file diff change did not invalidate InputKey")
	}
	overBudget := func(third string) reviewcheck.ComplianceInput {
		c := complianceInput()
		c.Files = []reviewcheck.ComplianceFile{
			{Path: "docs/a.md", Content: strings.Repeat("a", 65*1024), Diff: "diff-a"},
			{Path: "docs/b.md", Content: strings.Repeat("b", 65*1024), Diff: "diff-b"},
			{Path: "docs/c.md", Content: third, Diff: "diff-c"},
		}
		return c
	}
	if ComplianceReader(overBudget("c-a"), baseFP).InputKey == ComplianceReader(overBudget("c-b"), baseFP).InputKey {
		t.Fatal("over-budget compliance file change did not invalidate InputKey")
	}
	c = complianceInput()
	c.Policies[0].Rulebook.Rules[0].Text = "changed instruction"
	if ComplianceReader(complianceInput(), baseFP).InputKey == ComplianceReader(c, baseFP).InputKey {
		t.Fatal("compliance prompt change did not invalidate InputKey")
	}
	l := landingInput()
	l.EvaluatorInstructions = "instruction-b"
	if LandingReader(landingInput(), baseFP).InputKey == LandingReader(l, baseFP).InputKey {
		t.Fatal("landing prompt change did not invalidate InputKey")
	}
	l = landingInput()
	l.Criteria[0].Text = "second"
	if LandingReader(landingInput(), baseFP).InputKey == LandingReader(l, baseFP).InputKey {
		t.Fatal("landing criteria change did not invalidate InputKey")
	}
	l = landingInput()
	l.ProgramChanged = true
	if LandingReader(landingInput(), baseFP).InputKey == LandingReader(l, baseFP).InputKey {
		t.Fatal("landing ProgramChanged change did not invalidate InputKey")
	}
	p := planInput()
	p.TopicText = "topic-b"
	if PlanReader(planInput(), baseFP).InputKey == PlanReader(p, baseFP).InputKey {
		t.Fatal("plan prompt change did not invalidate InputKey")
	}
	a := auditInput()
	a.DocText = "design-b"
	if AuditReader(auditInput(), baseFP).InputKey == AuditReader(a, baseFP).InputKey {
		t.Fatal("audit prompt change did not invalidate InputKey")
	}

	preflights := []struct {
		name   string
		mutate func(*CompliancePreflight)
	}{
		{"checked paths", func(p *CompliancePreflight) { p.CheckedPaths = []string{"docs/b.md"} }},
		{"missing paths", func(p *CompliancePreflight) { p.MissingPaths = []string{"docs/missing.md"} }},
		{"ancestry", func(p *CompliancePreflight) { p.AncestryChecks[0].IsAncestor = false }},
		{"pack mirror", func(p *CompliancePreflight) { p.PackMirror.OK = false }},
		{"rulings roadmap", func(p *CompliancePreflight) { p.RulingsRoadmap = "roadmap-b" }},
	}
	for _, tc := range preflights {
		t.Run("compliance preflight "+tc.name, func(t *testing.T) {
			changed := baseFP
			changed.Preflight.CheckedPaths = append([]string(nil), baseFP.Preflight.CheckedPaths...)
			changed.Preflight.AncestryChecks = append([]contextdag.SHAAncestryCheck(nil), baseFP.Preflight.AncestryChecks...)
			tc.mutate(&changed.Preflight)
			if ComplianceReader(complianceInput(), baseFP).InputKey == ComplianceReader(complianceInput(), changed).InputKey {
				t.Fatal("preflight change did not invalidate InputKey")
			}
		})
	}
	for _, tc := range []struct {
		name string
		key  func(bool) string
	}{
		{"landing", func(roadmap bool) string {
			in := landingInput()
			if roadmap {
				in.RulingsRoadmap = "roadmap-b"
			} else {
				in.FactCheckReport = "preflight-b"
			}
			return LandingReader(in, baseFP).InputKey
		}},
		{"plan", func(roadmap bool) string {
			in := planInput()
			if roadmap {
				in.RulingsRoadmap = "roadmap-b"
			} else {
				in.FactCheckReport = "preflight-b"
			}
			return PlanReader(in, baseFP).InputKey
		}},
		{"audit", func(roadmap bool) string {
			in := auditInput()
			if roadmap {
				in.RulingsRoadmap = "roadmap-b"
			} else {
				in.FactCheckReport = "preflight-b"
			}
			return AuditReader(in, baseFP).InputKey
		}},
	} {
		var original string
		switch tc.name {
		case "landing":
			original = LandingReader(landingInput(), baseFP).InputKey
		case "plan":
			original = PlanReader(planInput(), baseFP).InputKey
		case "audit":
			original = AuditReader(auditInput(), baseFP).InputKey
		}
		if original == tc.key(false) || original == tc.key(true) {
			t.Fatalf("%s preflight change did not invalidate InputKey", tc.name)
		}
	}

	c = complianceInput()
	c.HeadSHA, c.VerdictPath = "head-b", "verdict-b"
	if ComplianceReader(complianceInput(), baseFP).InputKey != ComplianceReader(c, baseFP).InputKey {
		t.Fatal("compliance run-specific head and verdict path invalidated InputKey")
	}
	l = landingInput()
	l.DiffPath, l.VerdictPath = "diff-b", "verdict-b"
	if LandingReader(landingInput(), baseFP).InputKey != LandingReader(l, baseFP).InputKey {
		t.Fatal("landing run-specific paths invalidated InputKey")
	}
}

func TestReadersPropagateFactCheckAndRulingsRoadmap(t *testing.T) {
	fc := "### Deterministic Fact-Check Preflight (`fact_check_report`)\n- Paths checked: 2 (missing: 0)\n"
	rr := "# docs:rulings-roadmap\n- Priority 1\n"

	readers := []Reader{
		ComplianceReader(reviewcheck.ComplianceInput{FactCheckReport: fc, RulingsRoadmap: rr}, FingerprintContext{Preflight: CompliancePreflight{RulingsRoadmap: rr}}),
		LandingReader(reviewcheck.LandingInput{FactCheckReport: fc, RulingsRoadmap: rr}, FingerprintContext{}),
		PlanReader(reviewcheck.PlanInput{PlanPath: "docs/design/x-plan.md", FactCheckReport: fc, RulingsRoadmap: rr}, FingerprintContext{}),
		AuditReader(reviewcheck.AuditInput{DocPath: "docs/design/x.md", FactCheckReport: fc, RulingsRoadmap: rr}, FingerprintContext{}),
	}
	for _, r := range readers {
		if !strings.Contains(r.Brief, "Paths checked: 2") || !strings.Contains(r.Brief, "Priority 1") {
			t.Fatalf("reader %s missing injected preflight context:\n%s", r.Name, r.Brief)
		}
	}
}
