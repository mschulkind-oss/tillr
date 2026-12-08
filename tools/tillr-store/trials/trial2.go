package trials

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/graphstore"
)

// Trial2 is a writer that is stuck and not dead: stopped with SIGSTOP, blocked inside a
// write, and spinning inside a check. For each it records what a client sees, whether a
// second writer can run beside it, and what a restart costs.
type Trial2 struct {
	Scenarios []Stuck `json:"scenarios"`
}

// Stuck is one stuck-writer scenario on one structure.
type Stuck struct {
	Structure string `json:"structure"`
	Scenario  string `json:"scenario"`
	// How says how the stuck state was made, where it is not the real thing.
	How string `json:"how"`

	AckedBefore  int    `json:"acked_before"`
	WriterState  string `json:"writer_process_state"`
	CPUMSIn500MS int    `json:"writer_cpu_ms_in_500ms"`

	WriteDuring     string  `json:"client_write_during"`
	ClientNotice    string  `json:"client_notice,omitempty"`
	ReadDuring      string  `json:"client_read_during"`
	DirectLogRead   string  `json:"direct_log_read,omitempty"`
	SecondWriterRan bool    `json:"second_writer_ran"`
	SecondWriterMS  float64 `json:"second_writer_exit_ms"`
	LockHolderSame  bool    `json:"lock_holder_unchanged"`

	// AbandonedApplied is whether a write a client gave up on, while the writer was
	// stopped, was applied once the writer ran again.
	AbandonedApplied string  `json:"abandoned_write_applied_after_resume,omitempty"`
	ResumeAnswerMS   float64 `json:"answer_after_resume_ms,omitempty"`
	RestartMS        float64 `json:"restart_to_first_write_ms"`
	LostAcks         int     `json:"lost_acknowledged_writes"`
}

func cpuTicks(pid int) int {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	f := strings.Fields(s[i+2:])
	if len(f) < 13 {
		return 0
	}
	u, _ := strconv.Atoi(f[11])
	k, _ := strconv.Atoi(f[12])
	return u + k
}

func (e *env) trial2(ctx context.Context) error {
	t := &Trial2{}
	e.res.Trial2 = t
	type job struct {
		s, sc string
	}
	var jobs []job
	for _, s := range []string{StructB, StructL} {
		for _, sc := range []string{"sigstop", "blocked-write", "spin-in-check"} {
			jobs = append(jobs, job{s, sc})
		}
	}
	rows := make([]Stuck, len(jobs))
	errs := make([]error, len(jobs))
	var wg sync.WaitGroup
	for i, j := range jobs {
		wg.Add(1)
		go func(idx int, j job) {
			defer wg.Done()
			e.logf("trial 2 %s %s", j.s, j.sc)
			row, err := e.stuck(ctx, j.s, j.sc)
			if err != nil {
				errs[idx] = fmt.Errorf("%s %s: %w", j.s, j.sc, err)
				return
			}
			if row.LostAcks > 0 || row.SecondWriterRan {
				e.violate("trial 2 %s %s: %d acknowledged writes lost, second writer ran=%v", j.s, j.sc, row.LostAcks, row.SecondWriterRan)
			}
			rows[idx] = row
		}(i, j)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	t.Scenarios = rows
	return nil
}

func (e *env) stuck(ctx context.Context, structure, scenario string) (Stuck, error) {
	row := Stuck{Structure: structure, Scenario: scenario}
	dir := e.dir("t2", structure, scenario)
	defer killWriter(dir)
	fault := ""
	switch {
	case scenario == "spin-in-check":
		fault = "spin-check"
		row.How = "a request whose check spins forever, inside the writer's write critical section"
	case scenario == "blocked-write" && structure == StructB:
		fault = "block-write"
		row.How = "simulated: the writer parks inside its write critical section; SQLite has no write call to block"
	case scenario == "blocked-write":
		row.How = "real: items/blk.jsonl is a FIFO nobody reads, so the writer's write(2) blocks once the 64 KiB pipe is full"
	default:
		row.How = "real: SIGSTOP sent to the writer's pid"
	}
	_ = os.MkdirAll(filepath.Join(dir, "items"), 0o755)
	var fifoReader *os.File

	if err := SpawnWriter(e.opt.Exe, WriterSpawn{Dir: dir, Kind: structure, Idle: e.opt.Idle, Fault: fault}); err != nil {
		return row, err
	}
	begin := time.Now()
	for !pingWriter(dir) {
		if time.Since(begin) > time.Minute {
			return row, fmt.Errorf("writer never answered")
		}
	}
	if scenario == "blocked-write" && structure == StructL {
		// The writer is up; give the item its log as a FIFO nobody reads. Made after the
		// writer starts, because a writer reading a FIFO at start would wait for ever.
		p := filepath.Join(dir, "items", "blk.jsonl")
		if err := syscall.Mkfifo(p, 0o644); err != nil {
			return row, err
		}
		var err error
		if fifoReader, err = os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0); err != nil {
			return row, err
		}
		defer fifoReader.Close()
	}
	notice := make(chan string, 8)
	c := NewClient(ClientConfig{Dir: dir, Kind: structure, Idle: e.opt.Idle, NoticeAfter: 150 * time.Millisecond,
		Notice: func(s string) {
			select {
			case notice <- s:
			default:
			}
		}})

	var acked []string
	write := func(id string, timeout time.Duration, f func(ctx context.Context) (graphstore.Result, error)) (graphstore.Result, error) {
		cctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		r, err := f(cctx)
		if err == nil && r.Applied {
			acked = append(acked, id)
		}
		return r, err
	}
	create := func(id string, to time.Duration) (graphstore.Result, error) {
		item := strings.ReplaceAll(id, "/", "-")
		return write(id, to, func(c2 context.Context) (graphstore.Result, error) {
			return c.CreateItem(c2, graphstore.CreateItemRequest{RequestID: id, ItemID: item, Definition: graphstore.Definition{Title: item}})
		})
	}
	for i := 0; i < 5; i++ {
		if _, err := create(fmt.Sprintf("prime/%d", i), 10*time.Second); err != nil {
			return row, fmt.Errorf("prime: %w", err)
		}
	}
	info, err := ReadWriterInfo(dir)
	if err != nil {
		return row, err
	}
	pid := info.PID

	switch scenario {
	case "sigstop":
		_ = syscall.Kill(pid, syscall.SIGSTOP)
		for i := 0; i < 1000 && ProcState(pid) != "T"; i++ {
			time.Sleep(time.Millisecond)
		}
	case "blocked-write":
		if structure == StructB {
			_, _ = create("block-1", 200*time.Millisecond)
		} else {
			if _, err := create("blk", 5*time.Second); err != nil {
				return row, err
			}
			pad := strings.Repeat("x", 3000)
			for i := 0; ; i++ {
				if i > 400 {
					return row, fmt.Errorf("the FIFO never filled")
				}
				id := fmt.Sprintf("blkrev/%d", i)
				_, err := write(id, 200*time.Millisecond, func(c2 context.Context) (graphstore.Result, error) {
					return c.ReviseItem(c2, graphstore.ReviseItemRequest{RequestID: id, ItemID: "blk", Base: int64(i + 1), Definition: graphstore.Definition{Title: "blk", Body: pad}})
				})
				if err != nil {
					break // this request is the one the writer is blocked in
				}
			}
		}
	case "spin-in-check":
		_, _ = create("spin-1", 200*time.Millisecond)
	}
	row.AckedBefore = len(acked)
	row.WriterState = ProcState(pid)
	t0 := cpuTicks(pid)
	time.Sleep(500 * time.Millisecond)
	row.CPUMSIn500MS = (cpuTicks(pid) - t0) * 10

	// What a client sees: a write, a read.
	drain(notice)
	wctx, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
	_, werr := c.CreateItem(wctx, graphstore.CreateItemRequest{RequestID: "during-write", ItemID: "during-write", Definition: graphstore.Definition{Title: "d"}})
	cancel()
	row.WriteDuring = outcome(werr, 400*time.Millisecond)
	select {
	case row.ClientNotice = <-notice:
	default:
	}
	rctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	_, rerr := c.Head(rctx)
	cancel()
	row.ReadDuring = outcome(rerr, 300*time.Millisecond)
	if structure == StructL {
		evs, gap, err := ReadEventsDir(dir, 0)
		if err != nil {
			row.DirectLogRead = "failed: " + err.Error()
		} else {
			row.DirectLogRead = fmt.Sprintf("answered with no writer: %d events (stopped at a gap: %v)", len(evs), gap)
		}
	}

	// Can a second writer run beside it?
	st := time.Now()
	_, serr := RunRole(ctx, e.opt.Exe, RoleConfig{Role: "writer", Dir: dir, Structure: structure})
	row.SecondWriterMS = ms(time.Since(st))
	after, _ := ReadWriterInfo(dir)
	row.LockHolderSame = after.PID == pid && lockHeld(dir)
	row.SecondWriterRan = serr != nil || !row.LockHolderSame

	if scenario == "sigstop" {
		_ = syscall.Kill(pid, syscall.SIGCONT)
		start := time.Now()
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		_, err := c.Head(rctx)
		cancel()
		if err != nil {
			return row, fmt.Errorf("no answer after SIGCONT: %w", err)
		}
		row.ResumeAnswerMS = ms(time.Since(start))
		time.Sleep(200 * time.Millisecond)
		evs, err := c.EventsSince(ctx, 0, 0)
		if err != nil {
			return row, err
		}
		row.AbandonedApplied = "no"
		for _, ev := range evs {
			if ev.RequestID == "during-write" {
				row.AbandonedApplied = "yes: the writer applied a request its client had given up on"
			}
		}
		_ = syscall.Kill(pid, syscall.SIGSTOP) // a restart of a stopped writer is what costs
		for i := 0; i < 1000 && ProcState(pid) != "T"; i++ {
			time.Sleep(time.Millisecond)
		}
	}

	// A restart: kill the writer and time the next client's first write.
	_ = syscall.Kill(pid, syscall.SIGCONT)
	_ = syscall.Kill(pid, syscall.SIGKILL)
	for i := 0; i < 2000 && lockHeld(dir); i++ {
		time.Sleep(time.Millisecond)
	}
	if fifoReader != nil {
		if err := fifoToFile(fifoReader, filepath.Join(dir, "items", "blk.jsonl")); err != nil {
			return row, err
		}
	}
	rs := time.Now()
	if _, err := create("after-restart/1", 2*time.Minute); err != nil {
		return row, fmt.Errorf("restart: %w", err)
	}
	row.RestartMS = ms(time.Since(rs))
	ck, err := checkAcks(ctx, c, acked)
	if err != nil {
		return row, err
	}
	row.LostAcks = ck.Lost
	return row, nil
}

func drain(ch chan string) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

func outcome(err error, wait time.Duration) string {
	switch err {
	case nil:
		return "answered"
	case context.DeadlineExceeded:
		return fmt.Sprintf("no answer within %s; the client was still waiting", wait)
	}
	return "failed: " + err.Error()
}

// fifoToFile replaces a FIFO that held a log with a regular file holding what the
// FIFO still buffered, which is what a file would have kept.
func fifoToFile(r *os.File, path string) error {
	var data []byte
	buf := make([]byte, 64<<10)
	for {
		n, err := r.Read(buf)
		data = append(data, buf[:n]...)
		if err != nil || n == 0 {
			break
		}
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}
