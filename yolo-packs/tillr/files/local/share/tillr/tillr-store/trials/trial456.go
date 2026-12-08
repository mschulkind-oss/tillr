package trials

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/graphstore"
)

// ---- Trial 4: an out-of-process Go CLI reader -------------------------------------

// Trial4 reads the store from separate command processes while the workload runs: JSON
// events since a cursor, and an item's log directly, which is the surface tillr-trace,
// tillr-view and operator scripts use.
type Trial4 struct {
	Rows []ReaderRow `json:"rows"`
}

// ReaderRow is one structure's reader run.
type ReaderRow struct {
	Structure      string  `json:"structure"`
	Reader         string  `json:"reader"`
	Writes         int     `json:"workload_writes"`
	ReaderRuns     int     `json:"reader_processes"`
	EventsRead     int     `json:"events_delivered"`
	Duplicates     int     `json:"duplicate_events"`
	OutOfOrder     int     `json:"out_of_order_batches"`
	GapStops       int     `json:"reads_that_stopped_at_a_gap"`
	MissingAtEnd   int     `json:"events_missing_at_end"`
	ItemReads      int     `json:"item_log_reads"`
	ItemMismatches int     `json:"item_revision_mismatches"`
	MeanReaderMS   float64 `json:"mean_reader_process_ms"`
	ReaderErrors   int     `json:"reader_processes_that_failed"`
}

func (e *env) trial4(ctx context.Context) error {
	t := &Trial4{}
	e.res.Trial4 = t
	rows := make([]ReaderRow, len(allStructs))
	errs := make([]error, len(allStructs))
	var wg sync.WaitGroup
	for i, s := range allStructs {
		wg.Add(1)
		go func(idx int, s string) {
			defer wg.Done()
			e.logf("trial 4 %s", s)
			row, err := e.readerRun(ctx, s, idx)
			if err != nil {
				errs[idx] = fmt.Errorf("%s: %w", s, err)
				return
			}
			if row.Duplicates > 0 || row.OutOfOrder > 0 || row.MissingAtEnd > 0 || row.ItemMismatches > 0 {
				e.violate("trial 4 %s: %d duplicate events, %d out-of-order batches, %d events missing at the end, %d item revisions that differ", s, row.Duplicates, row.OutOfOrder, row.MissingAtEnd, row.ItemMismatches)
			}
			rows[idx] = row
		}(i, s)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	t.Rows = rows
	return nil
}

func (e *env) readerRun(ctx context.Context, s string, seedOffset int) (ReaderRow, error) {
	rng := rand.New(rand.NewSource(e.opt.Seed + 4 + int64(seedOffset)))
	dir := e.dir("t4", s)
	defer killWriter(dir)
	base := e.cfg(s, dir)
	row := ReaderRow{Structure: s}
	switch s {
	case StructA:
		row.Reader = "opens the SQLite file in its own process"
	case StructB:
		row.Reader = "asks the writer over the socket"
	default:
		row.Reader = "reads the log files directly: no writer, no lock"
	}
	var workers []*workerProc
	for i := 0; i < 3; i++ {
		c := base
		c.Role, c.Mode, c.Prefix, c.Ops = "worker", "burst", fmt.Sprintf("r%d", i), e.opt.BurstItems
		c.Ack = filepath.Join(dir, fmt.Sprintf("ack-%d", i))
		cmd, out, err := StartRole(e.opt.Exe, c)
		if err != nil {
			return row, err
		}
		w := &workerProc{cmd: cmd, out: out, done: make(chan struct{})}
		go func() { w.err = cmd.Wait(); close(w.done) }()
		workers = append(workers, w)
	}
	allDone := func() bool {
		for _, w := range workers {
			select {
			case <-w.done:
			default:
				return false
			}
		}
		return true
	}
	var cursor int64
	var elapsed time.Duration
	items := map[string]int64{}
	var names []string
	read := func() error {
		rc := base
		rc.Role, rc.Mode, rc.Since = "reader", "events", cursor
		start := time.Now()
		raw, err := RunRole(ctx, e.opt.Exe, rc)
		elapsed += time.Since(start)
		if err != nil {
			row.ReaderErrors++
			return nil
		}
		var out ReaderOutput
		if err := json.Unmarshal(raw, &out); err != nil {
			return err
		}
		row.ReaderRuns++
		if out.Gap {
			row.GapStops++
		}
		for i, ev := range out.Events {
			switch {
			case ev.Seq <= cursor:
				row.Duplicates++
			case ev.Seq != cursor+1 && i == 0, i > 0 && ev.Seq != out.Events[i-1].Seq+1:
				row.OutOfOrder++
				cursor = ev.Seq
				row.EventsRead++
			default:
				cursor = ev.Seq
				row.EventsRead++
			}
			if ev.Kind == "item.created" {
				if _, ok := items[ev.ItemID]; !ok {
					names = append(names, ev.ItemID)
				}
				items[ev.ItemID] = ev.Revision
			}
		}
		return nil
	}
	itemRead := func(name string) error {
		rc := base
		rc.Role, rc.Mode, rc.Item = "reader", "item", name
		raw, err := RunRole(ctx, e.opt.Exe, rc)
		if err != nil {
			row.ReaderErrors++
			return nil
		}
		var out ReaderOutput
		if err := json.Unmarshal(raw, &out); err != nil {
			return err
		}
		row.ItemReads++
		items[name] = out.Rev
		return nil
	}
	for n := 0; !allDone(); n++ {
		if err := read(); err != nil {
			return row, err
		}
		if n%4 == 3 && len(names) > 0 {
			if err := itemRead(names[rng.Intn(len(names))]); err != nil {
				return row, err
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, w := range workers {
		if w.err != nil {
			return row, w.err
		}
		var ws WorkerStats
		if err := json.Unmarshal([]byte(w.out.String()), &ws); err == nil {
			row.Writes += ws.Writes
		}
	}
	// The workload is done: read until the cursor reaches the head.
	st, done, err := openRetry(ctx, base)
	if err != nil {
		return row, err
	}
	defer done()
	head, err := st.Head(ctx)
	if err != nil {
		return row, err
	}
	for i := 0; i < 50 && cursor < head; i++ {
		if err := read(); err != nil {
			return row, err
		}
	}
	row.MissingAtEnd = int(head - cursor)
	// Every item the reader sees, read again, must be at the revision the store holds.
	sort.Strings(names)
	for _, name := range names {
		for try := 0; try < 50; try++ {
			before := row.ReaderErrors
			if err := itemRead(name); err != nil {
				return row, err
			}
			if row.ReaderErrors == before {
				break
			}
		}
		v, err := st.ReadItem(ctx, name, 0)
		if err != nil {
			return row, err
		}
		if v.Revision != items[name] {
			row.ItemMismatches++
		}
	}
	if row.ReaderRuns > 0 {
		row.MeanReaderMS = ms(elapsed) / float64(row.ReaderRuns)
	}
	return row, nil
}

type workerProc struct {
	cmd  interface{ Wait() error }
	out  interface{ String() string }
	done chan struct{}
	err  error
}

// ---- Trial 5: a simulated machine crash -------------------------------------------

// Trial5 cuts random amounts off the tails of random logs, starts the writer with a new
// simulated boot id, and checks that what remains is a state the store once held.
type Trial5 struct {
	Rounds             int `json:"rounds"`
	Writes             int `json:"writes_in_the_store"`
	Logs               int `json:"logs"`
	Recovered          int `json:"rounds_that_recovered_to_a_prior_state"`
	Mismatches         int `json:"rounds_that_did_not"`
	RoundsWithAGap     int `json:"rounds_with_a_gap"`
	MaxSeqLost         int `json:"most_store_sequence_numbers_lost"`
	LinesMoved         int `json:"lines_moved_to_side_files"`
	TornTailsCut       int `json:"torn_tails_cut"`
	SameBootRefused    int `json:"same_boot_gap_refused_without_a_cut"`
	Idempotent         int `json:"second_open_changed_nothing"`
	WritesContinued    int `json:"writes_continued_at_the_next_sequence"`
	ExpectedHeadAgrees int `json:"head_equals_first_gap_minus_one"`
}

// crashWorkload is the deterministic list of writes Trial 5 builds the store from. The
// same list builds the reference a recovered store is compared with.
func crashWorkload() []actStep {
	var steps []actStep
	for i := 0; i < 24; i++ {
		item := fmt.Sprintf("c-%d", i)
		id := func(s string) string { return item + "/" + s }
		steps = append(steps,
			create(id("create"), item, "x"),
			plan(id("plan"), item, workNode("n1"), workNode("n2")),
			claim(id("claim"), item, "n1", ""),
			note(id("note"), item, "n1", "k"),
			end(id("end"), item, "n1", "submitted"),
		)
		if i%3 == 2 {
			steps = append(steps, queue(id("rank"), rank(item, int64(100-i))))
		}
		if i%4 == 3 {
			steps = append(steps, fact(id("fact"), "backend-reopens", item, strconv.Itoa(i)))
		}
	}
	return steps
}

var seqPattern = regexp.MustCompile(`"seq":(\d+),`)

// completeSeqs returns the store sequence numbers of the complete (newline-ended) lines
// of a log file, parsed here without the store's own reader.
func completeSeqs(path string) []int64 {
	b, _ := os.ReadFile(path)
	var out []int64
	for _, line := range strings.SplitAfter(string(b), "\n") {
		if !strings.HasSuffix(line, "\n") {
			continue
		}
		if m := seqPattern.FindStringSubmatch(line); m != nil {
			if n, _ := strconv.ParseInt(m[1], 10, 64); n > 0 {
				out = append(out, n)
			}
		}
	}
	return out
}

func copyTree(src, dst string) error {
	return filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.Create(target)
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, in)
		return err
	})
}

func (e *env) trial5(ctx context.Context) error {
	t := &Trial5{Rounds: e.opt.CutRounds}
	e.res.Trial5 = t
	steps := crashWorkload()
	t.Writes = len(steps)
	pristine := e.dir("t5", "pristine")
	st, err := OpenLog(LogOptions{Dir: pristine, Policy: Policy(), BootID: "pristine-boot"})
	if err != nil {
		return err
	}
	if err := runSteps(ctx, st, steps); err != nil {
		return err
	}
	_ = st.Close()
	logs, err := listLogs(pristine)
	if err != nil {
		return err
	}
	t.Logs = len(logs)

	refs := map[int64]string{}
	reference := func(head int64) (string, error) {
		if fp, ok := refs[head]; ok {
			return fp, nil
		}
		dir := e.dir("t5", "ref")
		ref, err := OpenLog(LogOptions{Dir: dir, Policy: Policy(), BootID: "ref-boot"})
		if err != nil {
			return "", err
		}
		defer ref.Close()
		if err := runSteps(ctx, ref, steps[:head]); err != nil {
			return "", err
		}
		fp, err := Fingerprint(ctx, ref)
		refs[head] = fp
		return fp, err
	}

	rng := rand.New(rand.NewSource(e.opt.Seed + 5))
	for r := 0; r < e.opt.CutRounds; r++ {
		dir := e.dir("t5", "round")
		if err := copyTree(pristine, dir); err != nil {
			return err
		}
		// Cut a random amount off the tail of one to five random logs.
		k := 1 + rng.Intn(5)
		for _, i := range rng.Perm(len(logs))[:min(k, len(logs))] {
			p := filepath.Join(dir, logs[i])
			fi, err := os.Stat(p)
			if err != nil {
				return err
			}
			n := int64(1 + rng.Intn(int(min(fi.Size(), 2500))))
			if err := os.Truncate(p, fi.Size()-n); err != nil {
				return err
			}
		}
		// What should remain: every complete line up to the first missing sequence number.
		have := map[int64]bool{}
		var all []int64
		for _, l := range logs {
			for _, n := range completeSeqs(filepath.Join(dir, l)) {
				have[n] = true
				all = append(all, n)
			}
		}
		gap := int64(1)
		for have[gap] {
			gap++
		}
		wantHead := gap - 1
		wantMoved := 0
		for _, n := range all {
			if n > wantHead {
				wantMoved++
			}
		}
		if wantMoved > 0 {
			t.RoundsWithAGap++
			// The same boot id: a gap that no crash explains is refused, not cut.
			same := e.dir("t5", "same")
			if err := copyTree(dir, same); err != nil {
				return err
			}
			if _, err := OpenLog(LogOptions{Dir: same, Policy: Policy(), BootID: "pristine-boot"}); err != nil {
				if _, ok := err.(*GapError); ok {
					t.SameBootRefused++
				}
			}
			_ = os.RemoveAll(same)
		}

		l, err := OpenLog(LogOptions{Dir: dir, Policy: Policy(), BootID: fmt.Sprintf("simulated-boot-%d", r)})
		if err != nil {
			return fmt.Errorf("round %d: %w", r, err)
		}
		head, _ := l.Head(ctx)
		if head == wantHead {
			t.ExpectedHeadAgrees++
		}
		got, err := Fingerprint(ctx, l)
		if err != nil {
			return err
		}
		want, err := reference(head)
		if err != nil {
			return err
		}
		if got == want && head == wantHead && l.Recovered.MovedLines == wantMoved {
			t.Recovered++
		} else {
			t.Mismatches++
			e.violate("trial 5 round %d: recovered head %d (want %d), %d lines moved (want %d), state equal to the prior state: %v", r, head, wantHead, l.Recovered.MovedLines, wantMoved, got == want)
		}
		t.LinesMoved += l.Recovered.MovedLines
		t.TornTailsCut += len(l.Recovered.TornCuts)
		if lost := len(steps) - int(head); lost > t.MaxSeqLost {
			t.MaxSeqLost = lost
		}
		_ = l.Close()

		// A second start on the same boot changes nothing.
		l2, err := OpenLog(LogOptions{Dir: dir, Policy: Policy(), BootID: fmt.Sprintf("simulated-boot-%d", r)})
		if err != nil {
			return fmt.Errorf("round %d second open: %w", r, err)
		}
		if h2, _ := l2.Head(ctx); h2 == head && l2.Recovered.MovedLines == 0 && len(l2.Recovered.TornCuts) == 0 {
			t.Idempotent++
		}
		// And the store takes the next write at the next sequence.
		res, err := l2.CreateItem(ctx, graphstore.CreateItemRequest{RequestID: "after-crash", ItemID: "after-crash"})
		if err == nil && res.Applied && res.Seq == head+1 {
			t.WritesContinued++
		}
		_ = l2.Close()
		_ = os.RemoveAll(dir)
	}
	return nil
}

// ---- Trial 6: across PID namespaces -------------------------------------------------

// Trial6 runs a writer and a client in distinct PID namespaces sharing one directory.
type Trial6 struct {
	// Unshare is "ran" or "skipped".
	Unshare string `json:"unshare"`
	Reason  string `json:"reason,omitempty"`
	How     string `json:"how,omitempty"`

	WriterPIDNS string `json:"writer_pid_namespace,omitempty"`
	ClientPIDNS string `json:"client_pid_namespace,omitempty"`
	// WriterPIDInItsNS is the pid the writer wrote into writer.lock: its own view.
	WriterPIDInItsNS    int    `json:"writer_pid_in_its_namespace,omitempty"`
	WriterPIDInParent   int    `json:"writer_pid_in_the_parent_namespace,omitempty"`
	Writes              int    `json:"writes_through_the_socket,omitempty"`
	Lost                int    `json:"lost_acknowledged_writes,omitempty"`
	SecondWriterRan     bool   `json:"second_writer_ran,omitempty"`
	ClientSignalRefused bool   `json:"client_refused_to_signal_the_writer,omitempty"`
	ClientNotice        string `json:"client_notice,omitempty"`
	ReplacedAfterKill   bool   `json:"writer_replaced_after_kill_from_the_parent,omitempty"`

	// Invocation documents how to run the trial across a real host and container.
	Invocation []string `json:"invocation"`
}

// operatorInvocation is the host-versus-container recipe, printed with the results.
func operatorInvocation() []string {
	return []string{
		"Host side, writer in the host's PID namespace: tillr store trials --trial 6 --role writer --dir /shared/store-trial",
		"Container side, client in its own PID namespace over the same directory: podman run --rm -v /shared/store-trial:/shared/store-trial tillr tillr store trials --trial 6 --role client --dir /shared/store-trial",
		"The client prints one JSON line: the pid namespaces, the writes acknowledged and found again, and what it says it is waiting on.",
	}
}

func (e *env) trial6(ctx context.Context) error {
	t := &Trial6{Invocation: operatorInvocation()}
	e.res.Trial6 = t
	dir := e.dir("t6")
	defer killWriter(dir)
	attempts := pidNamespaceAttempts()
	if len(attempts) == 0 {
		t.Unshare = "skipped"
		t.Reason = "PID namespaces are only supported on Linux"
		return nil
	}
	var pid int
	var err error
	for _, attempt := range attempts {
		pid, err = SpawnWriterPID(e.opt.Exe, WriterSpawn{Dir: dir, Kind: StructL, Idle: e.opt.Idle, Cloneflags: attempt.flags, UserNS: attempt.user})
		if err == nil {
			t.How = attempt.how
			break
		}
		if t.Reason != "" {
			t.Reason += "; "
		}
		t.Reason += attempt.how + ": " + err.Error()
	}
	if err != nil {
		t.Unshare = "skipped"
		t.Reason = "the PID namespace could not be created here (" + t.Reason + ")"
		return nil
	}
	t.Reason = ""
	t.Unshare = "ran"
	begin := time.Now()
	for !pingWriter(dir) {
		if time.Since(begin) > time.Minute {
			return fmt.Errorf("the writer in the new namespace never answered")
		}
	}
	info, err := ReadWriterInfo(dir)
	if err != nil {
		return err
	}
	t.WriterPIDNS, t.ClientPIDNS = info.PIDNS, pidNS()
	t.WriterPIDInItsNS, t.WriterPIDInParent = info.PID, pid
	notice := make(chan string, 2)
	c := NewClient(ClientConfig{Dir: dir, Kind: StructL, Idle: e.opt.Idle, Notice: func(s string) {
		select {
		case notice <- s:
		default:
		}
	}, NoticeAfter: time.Millisecond})
	var acked []string
	for i := 0; i < 100; i++ {
		id := fmt.Sprintf("ns/%d", i)
		r, err := c.CreateItem(ctx, graphstore.CreateItemRequest{RequestID: id, ItemID: fmt.Sprintf("ns-%d", i)})
		if err != nil {
			return err
		}
		if r.Applied {
			acked = append(acked, id)
		}
	}
	t.Writes = len(acked)
	ck, err := checkAcks(ctx, c, acked)
	if err != nil {
		return err
	}
	t.Lost = ck.Lost
	_, serr := RunRole(ctx, e.opt.Exe, RoleConfig{Role: "writer", Dir: dir, Structure: StructL})
	after, _ := ReadWriterInfo(dir)
	t.SecondWriterRan = serr != nil || after.PID != info.PID || !lockHeld(dir)
	t.ClientSignalRefused = !killWriter(dir) && lockHeld(dir)
	t.ClientNotice = c.WaitingOn()
	// The parent knows the child by another pid; kill it there, and the next client
	// starts a replacement in its own namespace.
	_ = syscall.Kill(pid, syscall.SIGKILL)
	for i := 0; i < 2000 && lockHeld(dir); i++ {
		time.Sleep(time.Millisecond)
	}
	if _, err := c.CreateItem(ctx, graphstore.CreateItemRequest{RequestID: "ns/after", ItemID: "ns-after"}); err != nil {
		return err
	}
	if next, err := ReadWriterInfo(dir); err == nil {
		t.ReplacedAfterKill = next.PIDNS == pidNS()
	}
	if t.Lost > 0 || t.SecondWriterRan {
		e.violate("trial 6: %d acknowledged writes lost, second writer ran=%v", t.Lost, t.SecondWriterRan)
	}
	return nil
}

// OperatorWriter runs a writer in the foreground until it has been idle for idle, for
// Trial 6 across a real host and container.
func OperatorWriter(ctx context.Context, dir string, idle time.Duration) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return RunWriter(ctx, WriterConfig{Dir: dir, Kind: StructL, Idle: idle})
}

// OperatorClientReport is what the client side of Trial 6 across a real host and
// container prints.
type OperatorClientReport struct {
	ClientPIDNS string `json:"client_pid_namespace"`
	WriterPIDNS string `json:"writer_pid_namespace"`
	WriterPID   int    `json:"writer_pid_as_written_in_writer_lock"`
	SameNS      bool   `json:"same_pid_namespace"`
	Writes      int    `json:"writes"`
	Lost        int    `json:"lost_acknowledged_writes"`
	Waiting     string `json:"client_says_it_is_waiting_on"`
}

// OperatorClient writes through the writer another process holds over dir and checks
// every acknowledged write is in the store.
func OperatorClient(ctx context.Context, dir string, writes int) (OperatorClientReport, error) {
	var rep OperatorClientReport
	c := NewClient(ClientConfig{Dir: dir, Kind: StructL})
	prefix := fmt.Sprintf("op-%d-%d", os.Getpid(), time.Now().UnixNano())
	var acked []string
	for i := 0; i < writes; i++ {
		id := fmt.Sprintf("%s/%d", prefix, i)
		r, err := c.CreateItem(ctx, graphstore.CreateItemRequest{RequestID: id, ItemID: fmt.Sprintf("%s-%d", prefix, i)})
		if err != nil {
			return rep, err
		}
		if r.Applied {
			acked = append(acked, id)
		}
	}
	ck, err := checkAcks(ctx, c, acked)
	if err != nil {
		return rep, err
	}
	info, _ := ReadWriterInfo(dir)
	rep = OperatorClientReport{ClientPIDNS: pidNS(), WriterPIDNS: info.PIDNS, WriterPID: info.PID, SameNS: info.PIDNS == pidNS(),
		Writes: len(acked), Lost: ck.Lost, Waiting: c.WaitingOn()}
	return rep, nil
}
