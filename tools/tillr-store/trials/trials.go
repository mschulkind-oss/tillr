package trials

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/graphstore"
)

// Options sizes a run. The zero value of each size is replaced by its default.
type Options struct {
	// Dir is where the trials create their stores. It is the file system under test.
	Dir string `json:"dir"`
	// Exe is the binary started as writers, workers and readers; default is this one.
	Exe string `json:"-"`
	// Trials lists the trials to run (1 to 6); empty runs all.
	Trials []int `json:"trials"`

	Rounds     int           `json:"rounds"`      // interleaved rounds of Trial 1
	Procs      int           `json:"procs"`       // burst worker processes
	BurstItems int           `json:"burst_items"` // items per burst worker
	Claimers   int           `json:"claimers"`    // processes in the claim race
	RaceItems  int           `json:"race_items"`  // items in the race; each holds ten nodes
	KillRounds int           `json:"kill_rounds"` // SIGKILL rounds per structure per round
	TestStores int           `json:"test_stores"` // throwaway stores created per structure per round
	Unit       int           `json:"unit"`        // items in one "1x" volume
	Volumes    []int         `json:"volumes"`     // writer startup multiples
	CutRounds  int           `json:"cut_rounds"`  // Trial 5 random tail-cut rounds
	Idle       time.Duration `json:"idle_ns"`     // writer idle window for harness-started writers
	Seed       int64         `json:"seed"`

	// Progress receives one line per step; nil discards.
	Progress io.Writer `json:"-"`
}

func (o *Options) defaults() {
	set := func(p *int, v int) {
		if *p == 0 {
			*p = v
		}
	}
	set(&o.Rounds, 3)
	set(&o.Procs, 4)
	set(&o.BurstItems, 60)
	set(&o.Claimers, 20)
	set(&o.RaceItems, 100)
	set(&o.KillRounds, 50)
	set(&o.TestStores, 30)
	set(&o.Unit, 100)
	set(&o.CutRounds, 200)
	if len(o.Volumes) == 0 {
		o.Volumes = []int{1, 10, 100}
	}
	if o.Idle == 0 {
		o.Idle = 20 * time.Second
	}
	if o.Seed == 0 {
		o.Seed = 20261130
	}
	if len(o.Trials) == 0 {
		o.Trials = []int{1, 2, 3, 4, 5, 6}
	}
	if o.Exe == "" {
		o.Exe, _ = os.Executable()
	}
}

// Results is everything one run measured. Nothing in it is judged against a time.
type Results struct {
	Date      string   `json:"date"`
	GoVersion string   `json:"go_version"`
	Kernel    string   `json:"kernel"`
	CPUs      int      `json:"cpus"`
	Options   Options  `json:"options"`
	FSBefore  FSHealth `json:"fs_before"`
	FSAfter   FSHealth `json:"fs_after"`
	FSErrors  []string `json:"fs_errors,omitempty"`
	Trial1    *Trial1  `json:"trial1,omitempty"`
	Trial2    *Trial2  `json:"trial2,omitempty"`
	Trial3    *Trial3  `json:"trial3,omitempty"`
	Trial4    *Trial4  `json:"trial4,omitempty"`
	Trial5    *Trial5  `json:"trial5,omitempty"`
	Trial6    *Trial6  `json:"trial6,omitempty"`
	// Violations lists every broken correctness invariant, across trials. Empty
	// means zero double claims, zero lost acknowledged writes and no other breach.
	Violations []string `json:"violations,omitempty"`
}

// ErrFilesystem is returned when the file system fails its health check or shows an
// error during the run: the results are then not trustworthy and are not returned.
var ErrFilesystem = errors.New("file system error: results are not recorded")

// Run checks the file system, runs the chosen trials, checks it again, and returns the
// results; with any file system error it returns ErrFilesystem and no results.
func Run(ctx context.Context, opt Options) (*Results, error) {
	opt.defaults()
	if opt.Dir == "" {
		return nil, errors.New("trials need a directory on the file system under test")
	}
	abs, err := filepath.Abs(opt.Dir)
	if err != nil {
		return nil, err
	}
	opt.Dir = abs
	r := &Results{
		Date: time.Now().Format("2006-01-02"), GoVersion: runtime.Version(), CPUs: runtime.NumCPU(), Options: opt,
		Kernel: kernelVersion(),
	}
	r.FSBefore = CheckFS(opt.Dir)
	if !r.FSBefore.Healthy {
		return nil, fmt.Errorf("%w: before the run: %s", ErrFilesystem, failedChecks(r.FSBefore))
	}
	work, err := os.MkdirTemp(opt.Dir, "trials-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)
	e := &env{opt: opt, work: work, rng: rand.New(rand.NewSource(opt.Seed)), res: r}
	runOne := func(n int) error {
		var err error
		switch n {
		case 1:
			err = e.trial1(ctx)
		case 2:
			err = e.trial2(ctx)
		case 3:
			err = e.trial3(ctx)
		case 4:
			err = e.trial4(ctx)
		case 5:
			err = e.trial5(ctx)
		case 6:
			err = e.trial6(ctx)
		default:
			err = fmt.Errorf("there is no trial %d", n)
		}
		if err != nil {
			return fmt.Errorf("trial %d: %w", n, err)
		}
		return nil
	}
	if len(opt.Trials) <= 1 {
		for _, n := range opt.Trials {
			if err := runOne(n); err != nil {
				return nil, err
			}
		}
	} else {
		has := map[int]bool{}
		for _, n := range opt.Trials {
			if n < 1 || n > 6 {
				return nil, fmt.Errorf("trial %d: there is no trial %d", n, n)
			}
			has[n] = true
		}
		runGroup := func(nums []int) error {
			var (
				wg   sync.WaitGroup
				mu   sync.Mutex
				errs []error
			)
			for _, n := range nums {
				if !has[n] {
					continue
				}
				wg.Add(1)
				go func(n int) {
					defer wg.Done()
					if err := runOne(n); err != nil {
						mu.Lock()
						errs = append(errs, err)
						mu.Unlock()
					}
				}(n)
			}
			wg.Wait()
			if len(errs) > 0 {
				return errs[0]
			}
			return nil
		}
		if err := runGroup([]int{1, 2, 5, 6}); err != nil {
			return nil, err
		}
		if err := runGroup([]int{3, 4}); err != nil {
			return nil, err
		}
	}
	e.scanLogsForFSErrors()
	r.FSAfter = CheckFS(opt.Dir)
	if !r.FSAfter.Healthy {
		return nil, fmt.Errorf("%w: after the run: %s", ErrFilesystem, failedChecks(r.FSAfter))
	}
	if len(r.FSErrors) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrFilesystem, strings.Join(r.FSErrors, "; "))
	}
	return r, nil
}

func failedChecks(h FSHealth) string {
	var bad []string
	for _, c := range h.Checks {
		if !c.OK {
			bad = append(bad, c.Name+": "+c.Detail)
		}
	}
	return strings.Join(bad, "; ")
}

func kernelVersion() string {
	b, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return runtime.GOOS
	}
	return strings.TrimSpace(string(b))
}

type env struct {
	mu   sync.Mutex
	opt  Options
	work string
	rng  *rand.Rand
	res  *Results
	n    int
}

func (e *env) logf(format string, args ...any) {
	if e.opt.Progress != nil {
		e.mu.Lock()
		fmt.Fprintf(e.opt.Progress, format+"\n", args...)
		e.mu.Unlock()
	}
}

func (e *env) violate(format string, args ...any) {
	e.mu.Lock()
	e.res.Violations = append(e.res.Violations, fmt.Sprintf(format, args...))
	e.mu.Unlock()
}

// dir makes a fresh directory named for what it holds.
func (e *env) dir(parts ...string) string {
	e.mu.Lock()
	e.n++
	n := e.n
	e.mu.Unlock()
	d := filepath.Join(e.work, fmt.Sprintf("%03d-%s", n, strings.Join(parts, "-")))
	_ = os.MkdirAll(d, 0o755)
	return d
}

func (e *env) cfg(structure, dir string) RoleConfig {
	return RoleConfig{Structure: structure, Dir: dir, Idle: e.opt.Idle, Exe: e.opt.Exe}
}

// scanLogsForFSErrors reads every writer.log left in the trial directories for a file
// system failure; a worker or writer that hit one recorded it there.
func (e *env) scanLogsForFSErrors() {
	_ = filepath.Walk(e.work, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || filepath.Base(p) != "writer.log" {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return nil
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if fsErrorPattern.MatchString(sc.Text()) {
				e.res.FSErrors = append(e.res.FSErrors, fmt.Sprintf("%s: %s", filepath.Base(filepath.Dir(p)), sc.Text()))
			}
		}
		return nil
	})
}

func (e *env) noteWorkerErrors(stats []WorkerStats) {
	for _, s := range stats {
		for _, m := range s.FirstErrors {
			if fsErrorPattern.MatchString(m) {
				e.res.FSErrors = append(e.res.FSErrors, m)
			}
		}
	}
}

// rotate returns the structures in the order of round r, so every structure takes each
// position over the rounds.
func rotate(structs []string, r int) []string {
	out := make([]string, len(structs))
	for i := range structs {
		out[i] = structs[(i+r)%len(structs)]
	}
	return out
}

// killWriter ends the writer of dir with SIGKILL, by the pid its lock file names, and
// waits until the lock is free. It reports whether a live writer was found.
func killWriter(dir string) bool {
	info, err := ReadWriterInfo(dir)
	if err != nil || !lockHeld(dir) || info.PIDNS != pidNS() {
		return false
	}
	_ = syscall.Kill(info.PID, syscall.SIGCONT)
	_ = syscall.Kill(info.PID, syscall.SIGKILL)
	for i := 0; i < 2000 && lockHeld(dir); i++ {
		time.Sleep(time.Millisecond)
	}
	return true
}

// pingWriter asks the writer of dir once and reports whether it answered.
func pingWriter(dir string) bool {
	c := NewClient(ClientConfig{Dir: dir})
	line := []byte(`{"op":"Ping"}` + "\n")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := c.roundTrip(ctx, line)
	return err == nil
}

// ackedIDs reads the request ids the ack files name.
func ackedIDs(paths ...string) []string {
	var ids []string
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if rest, ok := strings.CutPrefix(sc.Text(), "w "); ok {
				ids = append(ids, rest)
			}
		}
		f.Close()
	}
	return ids
}

// AckCheck is the outcome of comparing acknowledged writes with the store.
type AckCheck struct {
	Acked      int   `json:"acked"`
	Lost       int   `json:"lost"`
	Duplicated int   `json:"duplicated"`
	Head       int64 `json:"head"`
	Contiguous bool  `json:"contiguous"`
}

// checkAcks opens the store afresh and checks that every acknowledged request id is a
// single applied event, and that the sequence has no gap.
func checkAcks(ctx context.Context, st graphstore.Store, acked []string) (AckCheck, error) {
	evs, err := st.EventsSince(ctx, 0, 0)
	if err != nil {
		return AckCheck{}, err
	}
	count := map[string]int{}
	contiguous := true
	for i, ev := range evs {
		if ev.Seq != int64(i+1) {
			contiguous = false
		}
		if ev.Kind != "refused" && ev.RequestID != "" {
			count[ev.RequestID]++
		}
	}
	out := AckCheck{Acked: len(acked), Contiguous: contiguous}
	if n := len(evs); n > 0 {
		out.Head = evs[n-1].Seq
	}
	for _, id := range acked {
		switch c := count[id]; {
		case c == 0:
			out.Lost++
		case c > 1:
			out.Duplicated++
		}
	}
	return out, nil
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	c := append([]float64(nil), xs...)
	sort.Float64s(c)
	return c[len(c)/2]
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// Fingerprint is a hash of the whole readable state of a store: every item at its
// latest revision, the queue, and the event log.
func Fingerprint(ctx context.Context, st graphstore.Store) (string, error) {
	h := sha256.New()
	q, err := st.ReadQueue(ctx)
	if err != nil {
		return "", err
	}
	enc := json.NewEncoder(h)
	if err := enc.Encode(q); err != nil {
		return "", err
	}
	for _, it := range q.Items {
		v, err := st.ReadItem(ctx, it.ItemID, 0)
		if err != nil {
			return "", err
		}
		if err := enc.Encode(v); err != nil {
			return "", err
		}
	}
	evs, err := st.EventsSince(ctx, 0, 0)
	if err != nil {
		return "", err
	}
	if err := enc.Encode(evs); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func dirSize(dir string) (bytes int64, files int) {
	_ = filepath.Walk(dir, func(_ string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			bytes += info.Size()
			files++
		}
		return nil
	})
	return bytes, files
}

// openRetry opens a structure for the harness's own verification, trying again while a
// SQLite open is refused as busy; the workers under measurement never retry.
func openRetry(ctx context.Context, cfg RoleConfig) (graphstore.Store, func(), error) {
	var err error
	for i := 0; i < 100; i++ {
		var st graphstore.Store
		var done func()
		if st, done, err = OpenStructure(ctx, cfg); err == nil {
			return st, done, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return nil, nil, err
}
