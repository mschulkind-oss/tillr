package trials

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/graphstore"
)

func smallOptions(dir string) Options {
	return Options{
		Dir: dir, Rounds: 1, Procs: 2, BurstItems: 6, Claimers: 4, RaceItems: 5, KillRounds: 3,
		TestStores: 3, Unit: 4, Volumes: []int{1, 2}, CutRounds: 12, Idle: 5 * time.Second, Progress: os.Stderr,
	}
}

// The whole harness runs end to end on a tiny scale and finds no broken invariant.
func TestAllSixTrialsRunAndHoldTheirInvariants(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns writer, worker and reader processes")
	}
	res, err := Run(context.Background(), smallOptions(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) > 0 {
		t.Fatalf("violations: %v", res.Violations)
	}
	if res.Trial1 == nil || res.Trial2 == nil || res.Trial3 == nil || res.Trial4 == nil || res.Trial5 == nil || res.Trial6 == nil {
		t.Fatalf("a trial did not run: %+v", res)
	}
	if got := len(res.Trial1.Burst); got != 3 {
		t.Errorf("burst rows %d, want one per structure", got)
	}
	if res.Trial3.KillPoints == 0 || res.Trial3.Counterexamples != 0 {
		t.Errorf("trial 3: %+v", res.Trial3)
	}
	if res.Trial5.Mismatches != 0 || res.Trial5.Recovered != 12 {
		t.Errorf("trial 5: %+v", res.Trial5)
	}
	for _, s := range res.Trial2.Scenarios {
		if s.SecondWriterRan || s.LostAcks != 0 {
			t.Errorf("trial 2 %s %s: %+v", s.Structure, s.Scenario, s)
		}
	}
	if !strings.Contains(res.Markdown(), "Trial 6") {
		t.Error("the report has no Trial 6 section")
	}
	if len(res.FSBefore.Checks) == 0 || !res.FSBefore.Healthy || !res.FSAfter.Healthy {
		t.Errorf("file system health: %+v", res.FSBefore)
	}
}

// Results are refused when the file system fails its health check.
func TestResultsAreRefusedOnAFilesystemError(t *testing.T) {
	dir := t.TempDir()
	// A path under a regular file cannot be a directory: the health check cannot create it.
	file := filepath.Join(dir, "plain")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := Run(context.Background(), Options{Dir: filepath.Join(file, "sub")})
	if res != nil || err == nil {
		t.Fatalf("results %v, err %v", res, err)
	}
	h := CheckFS(filepath.Join(file, "sub"))
	if h.Healthy {
		t.Fatalf("a directory that cannot be made was healthy: %+v", h)
	}
}

func TestHealthyFilesystemPassesItsChecks(t *testing.T) {
	h := CheckFS(t.TempDir())
	for _, c := range h.Checks {
		if !c.OK {
			t.Errorf("%s failed: %s", c.Name, c.Detail)
		}
	}
	if !h.Healthy || h.FSType == "" {
		t.Fatalf("%+v", h)
	}
}

func openLog(t *testing.T, dir, boot string) *LogStore {
	t.Helper()
	s, err := OpenLog(LogOptions{Dir: dir, Policy: Policy(), BootID: boot})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func fill(t *testing.T, s *LogStore, n int) {
	t.Helper()
	if err := runSteps(context.Background(), s, crashWorkload()[:n]); err != nil {
		t.Fatal(err)
	}
}

// L never flushes: the write path has no Sync call.
func TestTheLogWritePathNeverFlushes(t *testing.T) {
	src, err := os.ReadFile("logstore.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), ".Sync(") || strings.Contains(string(src), "Fdatasync") {
		t.Fatal("logstore.go flushes")
	}
}

// A torn last line is cut by the next open, and every complete line survives.
func TestTornTailIsCutOnOpen(t *testing.T) {
	dir := t.TempDir()
	s := openLog(t, dir, "b1")
	fill(t, s, 8)
	_ = s.Close()
	p := filepath.Join(dir, "items", "c-1.jsonl")
	fi, _ := os.Stat(p)
	if err := os.Truncate(p, fi.Size()-7); err != nil {
		t.Fatal(err)
	}
	s2 := openLog(t, dir, "b1") // same boot: only the tail is cut
	defer s2.Close()
	if len(s2.Recovered.TornCuts) != 1 || s2.Recovered.TornCuts[0].Log != "items/c-1.jsonl" {
		t.Fatalf("cuts %+v", s2.Recovered.TornCuts)
	}
	// c-1 holds the newest line of the store, so cutting it leaves no gap.
	if h, _ := s2.Head(context.Background()); h != 7 {
		t.Fatalf("head %d", h)
	}
}

// A gap in the store sequence on a new boot moves every line above it to a side file.
func TestBootIDGapIsCutToTheFirstMissingNumber(t *testing.T) {
	dir := t.TempDir()
	s := openLog(t, dir, "b1")
	fill(t, s, 12) // items c-0 (5 lines), c-1 (5), c-2 (2)
	_ = s.Close()
	// Lose c-0's last two lines; its later lines survive in c-1 and c-2.
	p := filepath.Join(dir, "items", "c-0.jsonl")
	b, _ := os.ReadFile(p)
	lines := strings.SplitAfter(string(b), "\n")
	cut := strings.Join(lines[:len(lines)-3], "") // header + 3 lines of 5... drop the last two records
	if err := os.WriteFile(p, []byte(cut), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenLog(LogOptions{Dir: dir, Policy: Policy(), BootID: "b1"}); err == nil {
		t.Fatal("a gap on the same boot must not be cut")
	} else if _, ok := err.(*GapError); !ok {
		t.Fatalf("error %v", err)
	}
	s2 := openLog(t, dir, "b2")
	defer s2.Close()
	if s2.Recovered.GapAt != 4 || s2.Recovered.MovedLines != 7 || !s2.Recovered.BootChanged {
		t.Fatalf("recovery %+v", s2.Recovered)
	}
	if h, _ := s2.Head(context.Background()); h != 3 {
		t.Fatalf("head %d", h)
	}
	if len(s2.Recovered.SideFiles) == 0 {
		t.Fatal("no side file")
	}
}

// A damaged line that is not at a tail is that log's defect, and is reported with its offset.
func TestDamagedLineInTheMiddleIsReported(t *testing.T) {
	dir := t.TempDir()
	s := openLog(t, dir, "b1")
	fill(t, s, 6)
	_ = s.Close()
	p := filepath.Join(dir, "items", "c-0.jsonl")
	b, _ := os.ReadFile(p)
	b[len(b)/2] ^= 0xff
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := OpenLog(LogOptions{Dir: dir, Policy: Policy(), BootID: "b1"})
	var d *DamagedError
	if !errors.As(err, &d) || d.Log != "items/c-0.jsonl" {
		t.Fatalf("error %v", err)
	}
}

// A second writer cannot run beside the first: flock excludes it.
func TestSecondWriterIsExcluded(t *testing.T) {
	dir := t.TempDir()
	lock, err := takeLock(dir, StructL)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := RunWriter(context.Background(), WriterConfig{Dir: dir, Kind: StructL}); !errors.Is(err, ErrNotWriter) {
		t.Fatalf("second writer: %v", err)
	}
}

// A request sent again after a lost answer gets the first answer, across a writer restart.
func TestRequestIDAnswersAcrossARestart(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	s := openLog(t, dir, "b1")
	req := graphstore.CreateItemRequest{RequestID: "r1", ItemID: "a"}
	first, err := s.CreateItem(ctx, req)
	if err != nil || !first.Applied {
		t.Fatal(first, err)
	}
	_ = s.Close()
	s2 := openLog(t, dir, "b1")
	defer s2.Close()
	again, err := s2.CreateItem(ctx, req)
	if err != nil || again.Seq != first.Seq || !again.Applied {
		t.Fatalf("%+v %v", again, err)
	}
	if h, _ := s2.Head(ctx); h != 1 {
		t.Fatalf("head %d", h)
	}
}

// The direct reader returns the events above a cursor, stopping at a gap, and ignores a
// last line that is not complete.
func TestDirectReaderTakesCompleteLinesOnly(t *testing.T) {
	dir := t.TempDir()
	s := openLog(t, dir, "b1")
	fill(t, s, 7)
	_ = s.Close()
	p := filepath.Join(dir, "items", "c-1.jsonl")
	b, _ := os.ReadFile(p)
	if err := os.WriteFile(p, b[:len(b)-5], 0o644); err != nil { // an incomplete last line
		t.Fatal(err)
	}
	evs, gap, err := ReadEventsDir(dir, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) == 0 || evs[0].Seq != 3 {
		t.Fatalf("events %+v", evs)
	}
	if gap || len(evs) != 4 {
		t.Fatalf("gap %v, %d events", gap, len(evs))
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(p)
	if len(after) != len(b)-5 {
		t.Fatal("the direct reader changed the log")
	}
}

// A store directory whose path is too long for a socket still works through a directory
// descriptor.
func TestLongDirectoryStillGetsASocket(t *testing.T) {
	dir := filepath.Join(t.TempDir(), strings.Repeat("d", 60), strings.Repeat("e", 60))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- RunWriter(ctx, WriterConfig{Dir: dir, Kind: StructL, Ready: func(Recovery) { close(ready) }})
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatal(err)
	}
	defer func() { cancel(); <-done }()
	c := NewClient(ClientConfig{Dir: dir, Kind: StructL})
	if h, err := c.Head(ctx); err != nil || h != 0 {
		t.Fatalf("head %d, %v", h, err)
	}
}
