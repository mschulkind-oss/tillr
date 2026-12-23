package planner

import (
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr/store"
)

// PlanProfile is the reusable attribution record for one planner invocation.
// Durations are wall time unless the field says CPU. Work counts are deterministic;
// timings are observations and must not be used as complexity assertions.
type PlanProfile struct {
	WallNS              int64                  `json:"wall_ns"`
	ProcessCPUNS        int64                  `json:"process_cpu_ns"`
	Seams               map[string]SeamProfile `json:"seams"`
	Counters            PlanProfileCounters    `json:"counters"`
	Unsupported         []string               `json:"unsupported,omitempty"`
	CT1IncidentResponse string                 `json:"ct1_incident_response"`
	CT1DesignAuthority  string                 `json:"ct1_design_authority"`

	mu               sync.Mutex `json:"-"`
	depth            int        `json:"-"`
	started          time.Time  `json:"-"`
	startCPU         uint64     `json:"-"`
	pendingBase      int64      `json:"-"`
	pendingStorePath string     `json:"-"`
}

type SeamProfile struct {
	ElapsedNS  int64  `json:"elapsed_ns"`
	Operations int64  `json:"operations"`
	WorkUnits  int64  `json:"work_units,omitempty"`
	Note       string `json:"note,omitempty"`
}

type PlanProfileCounters struct {
	StoreReadBoundaries int64 `json:"store_read_boundaries"`
	Items               int64 `json:"items"`
	OpenItems           int64 `json:"open_items"`
	PendingEvents       int64 `json:"pending_events"`
	Decisions           int64 `json:"decisions"`
	QuestionReads       int64 `json:"question_reads"`
	GitBoundaries       int64 `json:"git_boundaries"`
}

func (p *PlanProfile) begin() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.depth == 0 {
		p.started = time.Now()
		p.startCPU = processCPUNS()
		p.Seams = make(map[string]SeamProfile)
		p.CT1DesignAuthority = "independent of this incident: O(1), O(delta), and O(active) requirements remain authoritative"
	}
	p.depth++
}

func (p *PlanProfile) finish() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.depth > 0 {
		p.depth--
	}
	if p.depth != 0 {
		return
	}
	p.WallNS = time.Since(p.started).Nanoseconds()
	cpu := processCPUNS()
	if p.startCPU != 0 && cpu >= p.startCPU {
		p.ProcessCPUNS = int64(cpu - p.startCPU)
	} else {
		p.Unsupported = append(p.Unsupported, "process CPU: platform has no supported getrusage sampler")
	}
	var attributed int64
	for _, name := range []string{"sqlite_store", "git", "child_wait_questions", "questions_io"} {
		seam, ok := p.Seams[name]
		if !ok {
			seam.Note = "not observed on this execution"
			p.Seams[name] = seam
		}
		attributed += seam.ElapsedNS
	}
	remaining := p.WallNS - attributed
	if remaining < 0 {
		remaining = 0
		p.Unsupported = append(p.Unsupported, "nested attributed wall time overlaps; planner residual is clamped to zero")
	}
	p.Seams["planner_cpu_filesystem_and_copy"] = SeamProfile{
		ElapsedNS: remaining, Operations: 1,
		Note: "wall residual; process_cpu_ns is the pass-wide CPU sample, while filesystem and copying CPU are not separated",
	}
	p.Unsupported = append(p.Unsupported, "per-seam CPU: process_cpu_ns is pass-wide; SQLite, Git, child, filesystem, and copying CPU are not separated")
	p.Unsupported = append(p.Unsupported, "child waits outside Vantage question loading and the wrapped Git boundaries are not instrumented")
	if p.Counters.GitBoundaries > 0 {
		p.Unsupported = append(p.Unsupported, "exact Git subprocess count: nested lanepool commands expose one timed Git boundary, not one command invocation")
	}
	if _, ok := p.Seams["serialization_copying"]; !ok {
		p.Seams["serialization_copying"] = SeamProfile{Note: "unsupported: envelope serialization and slice/map copying are not isolated"}
		p.Unsupported = append(p.Unsupported, "serialization/copying elapsed and CPU")
	}
	if p.pendingStorePath != "" {
		p.Counters.PendingEvents = PendingHistoryCacheFor(p.pendingStorePath).EventsFolded.Load() - p.pendingBase
	} else {
		p.Unsupported = append(p.Unsupported, "pending-event count: reader store path unavailable")
	}
	if p.Counters.PendingEvents > 8*max64Profile(1, p.Counters.OpenItems) {
		p.CT1IncidentResponse = "select ct1 candidate: measured pending-history work exceeds the active set; profile the fix again"
	} else {
		p.CT1IncidentResponse = "do not select ct1 from this measurement: selected pending history is active/delta bounded; production incident CPU, Git, and child waits remain unresolved without a captured live trace"
	}
}

func max64Profile(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func (p *PlanProfile) observeReader(r *store.Reader) {
	if p == nil || r == nil || p.pendingStorePath != "" {
		return
	}
	path, err := runhistory.ReaderStorePath(r)
	if err != nil || path == "" {
		return
	}
	p.mu.Lock()
	p.pendingStorePath = path
	p.pendingBase = PendingHistoryCacheFor(path).EventsFolded.Load()
	p.mu.Unlock()
}

func (p *PlanProfile) addSeam(name string, elapsed time.Duration, work int64) {
	if p == nil {
		return
	}
	p.mu.Lock()
	s := p.Seams[name]
	s.ElapsedNS += elapsed.Nanoseconds()
	s.Operations++
	s.WorkUnits += work
	p.Seams[name] = s
	p.mu.Unlock()
}

func (p *PlanProfile) setCounts(items, openItems int, decisions int) {
	if p == nil {
		return
	}
	p.mu.Lock()
	if items >= 0 {
		p.Counters.Items = int64(items)
	}
	if openItems >= 0 {
		p.Counters.OpenItems = int64(openItems)
	}
	if decisions >= 0 {
		p.Counters.Decisions = int64(decisions)
	}
	p.mu.Unlock()
}

func (p *PlanProfile) wrapReadTx(readTx func(func(*store.Reader) error) error) func(func(*store.Reader) error) error {
	if p == nil {
		return readTx
	}
	return func(fn func(*store.Reader) error) error {
		start := time.Now()
		gitStart, childStart, questionStart := p.seamElapsed("git"), p.seamElapsed("child_wait_questions"), p.seamElapsed("questions_io")
		p.mu.Lock()
		p.Counters.StoreReadBoundaries++
		p.mu.Unlock()
		err := readTx(func(r *store.Reader) error { p.observeReader(r); return fn(r) })
		elapsed := time.Since(start)
		nested := p.seamElapsed("git") - gitStart + p.seamElapsed("child_wait_questions") - childStart + p.seamElapsed("questions_io") - questionStart
		if nested > elapsed {
			nested = elapsed
		}
		p.addSeam("sqlite_store", elapsed-nested, 0)
		return err
	}
}

func (p *PlanProfile) seamElapsed(name string) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return time.Duration(p.Seams[name].ElapsedNS)
}

func (p *PlanProfile) addGit(work func()) {
	if p == nil {
		work()
		return
	}
	start := time.Now()
	work()
	p.addSeam("git", time.Since(start), 0)
	p.mu.Lock()
	p.Counters.GitBoundaries++
	p.mu.Unlock()
}

type profiledQuestionSource struct {
	source  docintake.QuestionSource
	profile *PlanProfile
}

func (s profiledQuestionSource) Document(path string) (docintake.DocumentQuestions, error) {
	start := time.Now()
	result, err := s.source.Document(path)
	name := "questions_io"
	if _, ok := s.source.(*docintake.VantageQuestions); ok {
		name = "child_wait_questions"
	}
	s.profile.addSeam(name, time.Since(start), 1)
	s.profile.mu.Lock()
	s.profile.Counters.QuestionReads++
	s.profile.mu.Unlock()
	return result, err
}

func (p *PlanProfile) wrapQuestions(q docintake.QuestionSource) docintake.QuestionSource {
	if p == nil || q == nil {
		return q
	}
	return profiledQuestionSource{source: q, profile: p}
}
