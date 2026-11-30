package trials

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr/graphstore"
)

// Trial1 is today's shape with its faults fixed (A), one writer over SQLite (B) and one
// writer over a log per item (L), all interleaved and repeated. Correctness counts are
// invariants of the run; every elapsed time is a measurement, never an assertion.
type Trial1 struct {
	Rounds    int            `json:"rounds"`
	Burst     []BurstRow     `json:"burst"`
	Race      []RaceRow      `json:"race"`
	Kill      []KillRow      `json:"kill"`
	TestStore []TestStoreRow `json:"test_store"`
	Startup   []StartupRow   `json:"startup"`
}

// BurstRow is one burst-workload run.
type BurstRow struct {
	Round      int     `json:"round"`
	Structure  string  `json:"structure"`
	Position   int     `json:"position"`
	Procs      int     `json:"procs"`
	Writes     int     `json:"writes"`
	Reads      int     `json:"reads"`
	Refusals   int     `json:"refusals"`
	Errors     int     `json:"errors"`
	LockErrors int     `json:"lock_errors"`
	WallMS     float64 `json:"wall_ms"`
	AckCheck
}

// RaceRow is one claim race.
type RaceRow struct {
	Round        int     `json:"round"`
	Structure    string  `json:"structure"`
	Position     int     `json:"position"`
	Nodes        int     `json:"nodes"`
	Claimers     int     `json:"claimers"`
	Claimed      int     `json:"claimed"`
	Wins         int     `json:"wins_reported"`
	DoubleClaims int     `json:"double_claims"`
	Unclaimed    int     `json:"unclaimed"`
	Refusals     int     `json:"refusals"`
	Errors       int     `json:"errors"`
	LockErrors   int     `json:"lock_errors"`
	WallMS       float64 `json:"wall_ms"`
}

// KillRow is one structure's run of random SIGKILL rounds. For A the victim is the
// workload process holding the database; for B and L it is the writer, while the client
// keeps sending and sends again, with the same request id, after a failed connection.
type KillRow struct {
	Round      int     `json:"round"`
	Structure  string  `json:"structure"`
	Rounds     int     `json:"kill_rounds"`
	Kills      int     `json:"victims_killed"`
	Acked      int     `json:"acked"`
	Lost       int     `json:"lost"`
	Duplicated int     `json:"duplicated"`
	GapRounds  int     `json:"rounds_with_a_sequence_gap"`
	TornCuts   int     `json:"torn_tails_cut"`
	Errors     int     `json:"open_errors"`
	WallMS     float64 `json:"wall_ms"`
}

// TestStoreRow is the cost of throwaway test stores.
type TestStoreRow struct {
	Round     int     `json:"round"`
	Structure string  `json:"structure"`
	Stores    int     `json:"stores"`
	MedianMS  float64 `json:"median_ms"`
	MaxMS     float64 `json:"max_ms"`
	Bytes     int64   `json:"bytes_each"`
	Files     int     `json:"files_each"`
}

// StartupRow is a writer's start time against a store of Volume times the unit.
type StartupRow struct {
	Round       int     `json:"round"`
	Structure   string  `json:"structure"`
	Volume      int     `json:"volume"`
	Items       int     `json:"items"`
	Events      int64   `json:"events"`
	StoreBytes  int64   `json:"store_bytes"`
	Files       int     `json:"files"`
	StartMS     float64 `json:"start_to_first_answer_ms"`
	StoreOpenMS float64 `json:"store_open_ms"`
	PopulateMS  float64 `json:"populate_ms,omitempty"`
}

var allStructs = []string{StructA, StructB, StructL}

func (e *env) trial1(ctx context.Context) error {
	t := &Trial1{Rounds: e.opt.Rounds}
	e.res.Trial1 = t
	steps := []struct {
		name string
		run  func(round int, pos int, s string) error
	}{
		{"burst", func(r, p int, s string) error { return e.burst(ctx, t, r, p, s) }},
		{"race", func(r, p int, s string) error { return e.race(ctx, t, r, p, s) }},
		{"kill", func(r, p int, s string) error { return e.killRounds(ctx, t, r, s) }},
		{"test-store", func(r, p int, s string) error { return e.testStores(ctx, t, r, s) }},
	}
	for _, step := range steps {
		for r := 0; r < e.opt.Rounds; r++ {
			for pos, s := range rotate(allStructs, r) {
				e.logf("trial 1 %s round %d structure %s", step.name, r+1, s)
				if err := step.run(r+1, pos+1, s); err != nil {
					return fmt.Errorf("%s %s: %w", step.name, s, err)
				}
			}
		}
	}
	return e.startup(ctx, t)
}

// runWorkers starts n worker processes and waits for them all.
func (e *env) runWorkers(base RoleConfig, n int, setup func(i int, c *RoleConfig)) ([]WorkerStats, []string, error) {
	type started struct {
		out  *strings.Builder
		wait func() error
	}
	var procs []started
	var acks []string
	for i := 0; i < n; i++ {
		c := base
		c.Role = "worker"
		setup(i, &c)
		acks = append(acks, c.Ack)
		cmd, out, err := StartRole(e.opt.Exe, c)
		if err != nil {
			return nil, nil, err
		}
		procs = append(procs, started{out: out, wait: cmd.Wait})
	}
	stats := make([]WorkerStats, n)
	for i, p := range procs {
		if err := p.wait(); err != nil {
			return nil, nil, fmt.Errorf("worker %d: %w", i, err)
		}
		if err := json.Unmarshal([]byte(p.out.String()), &stats[i]); err != nil {
			return nil, nil, fmt.Errorf("worker %d output %q: %w", i, p.out.String(), err)
		}
	}
	e.noteWorkerErrors(stats)
	return stats, acks, nil
}

func (e *env) burst(ctx context.Context, t *Trial1, round, pos int, s string) error {
	dir := e.dir("burst", s)
	defer killWriter(dir)
	base := e.cfg(s, dir)
	base.Mode = "burst"
	start := time.Now()
	stats, acks, err := e.runWorkers(base, e.opt.Procs, func(i int, c *RoleConfig) {
		c.Prefix = fmt.Sprintf("b%d", i)
		c.Ops = e.opt.BurstItems
		c.Ack = filepath.Join(dir, fmt.Sprintf("ack-%d", i))
	})
	wall := time.Since(start)
	if err != nil {
		return err
	}
	st, done, err := openRetry(ctx, base)
	if err != nil {
		return err
	}
	defer done()
	ck, err := checkAcks(ctx, st, ackedIDs(acks...))
	if err != nil {
		return err
	}
	row := BurstRow{Round: round, Structure: s, Position: pos, Procs: e.opt.Procs, WallMS: ms(wall), AckCheck: ck}
	for _, w := range stats {
		row.Writes += w.Writes
		row.Reads += w.Reads
		row.Refusals += w.Refusals
		row.Errors += w.Errors
		row.LockErrors += w.LockErrors
	}
	if ck.Lost > 0 || ck.Duplicated > 0 || !ck.Contiguous {
		e.violate("trial 1 burst round %d %s: %d acknowledged writes lost, %d applied twice, contiguous=%v", round, s, ck.Lost, ck.Duplicated, ck.Contiguous)
	}
	t.Burst = append(t.Burst, row)
	return nil
}

func (e *env) race(ctx context.Context, t *Trial1, round, pos int, s string) error {
	dir := e.dir("race", s)
	defer killWriter(dir)
	base := e.cfg(s, dir)
	nodes := e.opt.RaceItems * 10
	if err := e.seedRace(ctx, base); err != nil {
		return err
	}
	base.Mode = "race"
	start := time.Now()
	stats, acks, err := e.runWorkers(base, e.opt.Claimers, func(i int, c *RoleConfig) {
		c.Prefix = fmt.Sprintf("c%d", i)
		c.Seed = e.opt.Seed + int64(round*1000+i)
		c.Ack = filepath.Join(dir, fmt.Sprintf("ack-%d", i))
	})
	wall := time.Since(start)
	if err != nil {
		return err
	}
	st, done, err := openRetry(ctx, base)
	if err != nil {
		return err
	}
	defer done()
	evs, err := st.EventsSince(ctx, 0, 0)
	if err != nil {
		return err
	}
	claimed := map[string]int{}
	for _, ev := range evs {
		if ev.Kind == "node.claimed" {
			claimed[ev.ItemID+"/"+string(ev.NodeID)]++
		}
	}
	row := RaceRow{Round: round, Structure: s, Position: pos, Nodes: nodes, Claimers: e.opt.Claimers, Claimed: len(claimed), WallMS: ms(wall)}
	for _, n := range claimed {
		if n > 1 {
			row.DoubleClaims++
		}
	}
	reported := map[string]int{}
	for _, p := range acks {
		for _, l := range readLines(p) {
			if f := strings.Fields(l); len(f) == 4 && f[0] == "claim" {
				reported[f[1]+"/"+f[2]]++
			}
		}
	}
	for _, n := range reported {
		if n > 1 {
			row.DoubleClaims++
		}
	}
	for _, w := range stats {
		row.Wins += w.Wins
		row.Refusals += w.Refusals
		row.Errors += w.Errors
		row.LockErrors += w.LockErrors
	}
	row.Unclaimed = nodes - len(claimed)
	if row.DoubleClaims > 0 || row.Wins != len(claimed) {
		e.violate("trial 1 race round %d %s: %d double claims, %d wins reported against %d claimed", round, s, row.DoubleClaims, row.Wins, len(claimed))
	}
	t.Race = append(t.Race, row)
	return nil
}

// seedRace files RaceItems items of ten unclaimed nodes each.
func (e *env) seedRace(ctx context.Context, base RoleConfig) error {
	st, done, err := openRetry(ctx, base)
	if err != nil {
		return err
	}
	defer done()
	for i := 0; i < e.opt.RaceItems; i++ {
		item := fmt.Sprintf("race-%d", i)
		if r, err := st.CreateItem(ctx, graphstore.CreateItemRequest{RequestID: item + "/create", ItemID: item, Definition: graphstore.Definition{Title: item}}); err != nil || !r.Applied {
			return fmt.Errorf("seed %s: %+v %v", item, r, err)
		}
		if r, err := st.Transform(ctx, graphstore.TransformRequest{RequestID: item + "/plan", ItemID: item, Base: 1, Rule: "r", Add: nodeSet(10)}); err != nil || !r.Applied {
			return fmt.Errorf("seed plan %s: %+v %v", item, r, err)
		}
	}
	return nil
}

func readLines(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		out = append(out, sc.Text())
	}
	return out
}

func (e *env) killRounds(ctx context.Context, t *Trial1, round int, s string) error {
	dir := e.dir("kill", s)
	defer killWriter(dir)
	rng := rand.New(rand.NewSource(e.opt.Seed + int64(round)*7919))
	row := KillRow{Round: round, Structure: s, Rounds: e.opt.KillRounds}
	start := time.Now()
	for k := 0; k < e.opt.KillRounds; k++ {
		c := e.cfg(s, dir)
		c.Role, c.Mode, c.Prefix = "worker", "kill", fmt.Sprintf("k%d", k)
		c.Ack = filepath.Join(dir, fmt.Sprintf("ack-%d", k))
		cmd, _, err := StartRole(e.opt.Exe, c)
		if err != nil {
			return err
		}
		time.Sleep(time.Duration(15+rng.Intn(90)) * time.Millisecond)
		if s == StructA {
			if cmd.Process.Kill() == nil {
				row.Kills++
			}
		} else {
			// The writer is the victim. It may not have started yet; look for up to 300 ms.
			for i := 0; i < 300; i++ {
				if killWriter(dir) {
					row.Kills++
					break
				}
				time.Sleep(time.Millisecond)
			}
			time.Sleep(time.Duration(5+rng.Intn(40)) * time.Millisecond)
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
		// The store after the kill: the next client opens it, which starts a writer that cuts a
		// torn tail where one was left.
		st, done, err := openRetry(ctx, e.cfg(s, dir))
		if err != nil {
			row.Errors++
			continue
		}
		ck, err := checkAcks(ctx, st, ackedIDs(c.Ack))
		done()
		if err != nil {
			row.Errors++
			continue
		}
		row.Acked += ck.Acked
		row.Lost += ck.Lost
		row.Duplicated += ck.Duplicated
		if !ck.Contiguous {
			row.GapRounds++
		}
	}
	row.WallMS = ms(time.Since(start))
	for _, r := range readRecoveries(dir) {
		row.TornCuts += len(r.TornCuts)
	}
	if row.Lost > 0 || row.Duplicated > 0 || row.GapRounds > 0 {
		e.violate("trial 1 kill round %d %s: %d acknowledged writes lost, %d applied twice, %d rounds with a sequence gap", round, s, row.Lost, row.Duplicated, row.GapRounds)
	}
	t.Kill = append(t.Kill, row)
	return nil
}

// readRecoveries reads the recovery line each writer of dir printed when it started.
func readRecoveries(dir string) []Recovery {
	var out []Recovery
	for _, l := range readLines(filepath.Join(dir, "writer.log")) {
		if rest, ok := strings.CutPrefix(l, "RECOVERY "); ok {
			var r Recovery
			if json.Unmarshal([]byte(rest), &r) == nil {
				out = append(out, r)
			}
		}
	}
	return out
}

// OpenInProcess opens a structure inside the calling process, as a test would: the
// writer's code with its writer.lock taken and no socket.
func OpenInProcess(ctx context.Context, structure, dir string) (graphstore.Store, func(), error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, nil, err
	}
	var unlock func()
	if structure != StructA {
		lock, err := takeLock(dir, structure)
		if err != nil {
			return nil, nil, err
		}
		unlock = func() { _ = lock.Close() }
	}
	closeAll := func(c interface{ Close() error }) func() {
		return func() {
			_ = c.Close()
			if unlock != nil {
				unlock()
			}
		}
	}
	switch structure {
	case StructA, StructB:
		s, err := graphstore.OpenSQLite(ctx, filepath.Join(dir, "graph.db"), Policy())
		if err != nil {
			if unlock != nil {
				unlock()
			}
			return nil, nil, err
		}
		return s, closeAll(s), nil
	case StructL:
		s, err := OpenLog(LogOptions{Dir: dir, Policy: Policy()})
		if err != nil {
			unlock()
			return nil, nil, err
		}
		return s, closeAll(s), nil
	}
	return nil, nil, fmt.Errorf("unknown structure %q", structure)
}

func (e *env) testStores(ctx context.Context, t *Trial1, round int, s string) error {
	var times []float64
	var bytes int64
	var files int
	for i := 0; i < e.opt.TestStores; i++ {
		dir := e.dir("ts", s)
		start := time.Now()
		st, done, err := OpenInProcess(ctx, s, dir)
		if err != nil {
			return err
		}
		if r, err := st.CreateItem(ctx, graphstore.CreateItemRequest{RequestID: "r", ItemID: "a"}); err != nil || !r.Applied {
			return fmt.Errorf("test store item: %+v %v", r, err)
		}
		done()
		times = append(times, ms(time.Since(start)))
		bytes, files = dirSize(dir)
		_ = os.RemoveAll(dir)
	}
	sort.Float64s(times)
	t.TestStore = append(t.TestStore, TestStoreRow{Round: round, Structure: s, Stores: len(times), MedianMS: median(times), MaxMS: times[len(times)-1], Bytes: bytes, Files: files})
	return nil
}

// populate fills a store with items of the harness's standard shape, in process.
func populate(ctx context.Context, st graphstore.Store, from, n int) error {
	for i := from; i < from+n; i++ {
		item := fmt.Sprintf("v-%d", i)
		id := func(s string) string { return item + "/" + s }
		steps := []func() (graphstore.Result, error){
			func() (graphstore.Result, error) {
				return st.CreateItem(ctx, graphstore.CreateItemRequest{RequestID: id("create"), ItemID: item, Definition: graphstore.Definition{Title: item}})
			},
			func() (graphstore.Result, error) {
				return st.Transform(ctx, graphstore.TransformRequest{RequestID: id("plan"), ItemID: item, Base: 1, Rule: "r", Add: nodeSet(4)})
			},
			func() (graphstore.Result, error) {
				return st.Claim(ctx, graphstore.ClaimRequest{RequestID: id("claim"), ItemID: item, NodeID: "n1", Base: 2, By: "p"})
			},
			func() (graphstore.Result, error) {
				return st.Note(ctx, graphstore.NoteRequest{RequestID: id("note"), ItemID: item, NodeID: "n1", Note: graphstore.NoteRecord{Kind: graphstore.NoteProgress, Text: "p"}})
			},
			func() (graphstore.Result, error) {
				return st.End(ctx, graphstore.EndRequest{RequestID: id("end"), ItemID: item, NodeID: "n1", Ending: graphstore.Ending{Cause: "submitted"}})
			},
		}
		for _, f := range steps {
			if r, err := f(); err != nil || !r.Applied {
				return fmt.Errorf("populate %s: %+v %v", item, r, err)
			}
		}
	}
	return nil
}

// startup measures how long a new writer takes to answer over stores of Volume times
// the unit: from starting the process to its first answer, by SIGKILL-and-restart so no
// clean shutdown is involved.
func (e *env) startup(ctx context.Context, t *Trial1) error {
	type store struct {
		structure string
		vol       int
		dir       string
		populate  time.Duration
		events    int64
	}
	var stores []store
	for _, vol := range e.opt.Volumes {
		for _, s := range []string{StructB, StructL} {
			dir := e.dir("startup", s, fmt.Sprintf("%dx", vol))
			e.logf("trial 1 populating %s at %dx (%d items)", s, vol, vol*e.opt.Unit)
			st, done, err := OpenInProcess(ctx, s, dir)
			if err != nil {
				return err
			}
			start := time.Now()
			if err := populate(ctx, st, 0, vol*e.opt.Unit); err != nil {
				return err
			}
			head, _ := st.Head(ctx)
			el := time.Since(start)
			done()
			stores = append(stores, store{s, vol, dir, el, head})
		}
	}
	for r := 1; r <= e.opt.Rounds; r++ {
		for _, vol := range e.opt.Volumes {
			for _, s := range rotate([]string{StructB, StructL}, r-1) {
				var st store
				for _, c := range stores {
					if c.structure == s && c.vol == vol {
						st = c
					}
				}
				e.logf("trial 1 startup %s %dx round %d", s, vol, r)
				_ = os.Remove(filepath.Join(st.dir, "writer.log"))
				begin := time.Now()
				if err := SpawnWriter(e.opt.Exe, WriterSpawn{Dir: st.dir, Kind: s, Idle: e.opt.Idle}); err != nil {
					return err
				}
				for !pingWriter(st.dir) {
					if time.Since(begin) > 10*time.Minute {
						return fmt.Errorf("writer for %s %dx never answered", s, vol)
					}
				}
				took := time.Since(begin)
				recs := readRecoveries(st.dir)
				killWriter(st.dir)
				bytes, files := dirSize(st.dir)
				row := StartupRow{Round: r, Structure: s, Volume: vol, Items: vol * e.opt.Unit, Events: st.events, StoreBytes: bytes, Files: files, StartMS: ms(took)}
				if len(recs) > 0 {
					row.StoreOpenMS = ms(recs[len(recs)-1].Elapsed)
				}
				if r == 1 {
					row.PopulateMS = ms(st.populate)
				}
				t.Startup = append(t.Startup, row)
			}
		}
	}
	return nil
}

var _ = sync.Mutex{}
