package drain_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// The helper is a separate loop-side process, so killing it closes every handle
// the supervisor owned without signaling the run.
func TestRunOutputProcessHelper(t *testing.T) {
	t.Parallel()
	if os.Getenv("RUN_OUTPUT_HELPER") != "1" {
		return
	}
	var req run.Request
	if err := json.Unmarshal([]byte(os.Getenv("RUN_OUTPUT_REQUEST")), &req); err != nil {
		t.Fatal(err)
	}
	steps := &drain.ProcessSteps{RunBin: os.Getenv("RUN_OUTPUT_BIN"), Store: os.Getenv("RUN_OUTPUT_STORE"), LaneRoot: os.Getenv("RUN_OUTPUT_LANES"), Root: os.Getenv("RUN_OUTPUT_ROOT"), Now: time.Now}
	if _, _, err := steps.Run(context.Background(), req); err != nil {
		t.Fatal(err)
	}
}

func TestRunOutputSurvivesLoopProcessExit(t *testing.T) {
	f := newResumableFixture(t)
	signals := scratch(t, "run-output-signals")
	ready, release, finished := filepath.Join(signals, "ready"), filepath.Join(signals, "release"), filepath.Join(signals, "finished")
	// Assert both descriptors are regular files before exec; stdout must not be
	// left as a pipe either, even though it only prints a record at the end.
	wrapper := stub(t, "run-wrapper", `if [ ! -f /proc/self/fd/1 ] || [ ! -f /proc/self/fd/2 ]; then
 echo pipes > "`+ready+`.writing"
 mv "`+ready+`.writing" "`+ready+`"
 exit 4
fi
echo files > "`+ready+`.writing"
mv "`+ready+`.writing" "`+ready+`"
while [ ! -f "`+release+`" ]; do sleep 0.01; done
# run-pi calls pi-stop-at-gap via TILLR_RUN_BIN. If it re-enters this wrapper,
# it publishes finished before exec has stored its record.
export TILLR_RUN_BIN="`+sibling(t, "run")+`"
"$TILLR_RUN_BIN" "$@"
status=$?
# Delay the payload to exercise a reader observing the publication boundary.
{ sleep 0.1; echo "$1 $status"; } > "`+finished+`.writing"
mv "`+finished+`.writing" "`+finished+`"
exit "$status"`)
	req := f.loop.policy.Backends["pi"].Request(f.item, "lane-1", f.runID, "pi")
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	helper := exec.Command(os.Args[0], "-test.run=^TestRunOutputProcessHelper$")
	helper.Env = append(os.Environ(), "RUN_OUTPUT_HELPER=1", "RUN_OUTPUT_REQUEST="+string(raw), "RUN_OUTPUT_BIN="+wrapper, "RUN_OUTPUT_STORE="+f.loop.store, "RUN_OUTPUT_LANES="+f.loop.laneRoot, "RUN_OUTPUT_ROOT="+f.loop.root)
	// Exercise the fallback to RunBin when TestMain hasn't built a separate tillr-run.
	helper.Env = append(helper.Env, "TILLR_DRAIN_SKIP_EAGER_BINS=1")
	// The helper builds its own ProcessSteps. Give it the fixture environment
	// without letting a host Pi installation mask a missing agent directory.
	helper.Env = append(helper.Env, "PI_CODING_AGENT_DIR=", "TILLR_DEPLOYED_PI_AGENT_DIR=", "YOLO_SESSION_HOMES=")
	helper.Env = append(helper.Env, f.loop.env...)
	helper.Stdout, helper.Stderr = os.Stdout, os.Stderr
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = helper.Process.Kill(); writeFile(t, release, "release"); _ = helper.Wait() })
	dir := drain.RunDir(f.loop.root, f.runID)
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for _, path := range []string{
			filepath.Join(dir, drain.RunStderrFile),
			filepath.Join(dir, drain.RunRecordFile),
			filepath.Join(f.laneDir, f.runID+".log"),
		} {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Log(err)
				continue
			}
			t.Logf("%s: %s", filepath.Base(path), data)
		}
	})
	waitForFileOrExit(t, ready, hangGuard, helper, nil)
	if got := strings.TrimSpace(readText(t, ready)); got != "files" {
		t.Fatalf("run inherited %s, want regular files and no pipes", got)
	}
	if err := helper.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = helper.Wait()
	writeFile(t, release, "release")
	waitForFile(t, finished, hangGuard)
	if got := strings.TrimSpace(readText(t, finished)); got != "exec 1" {
		t.Fatalf("finished with %q, want exec with fixture exit 1 (not a broken pipe)", got)
	}
	s, err := store.OpenRead(context.Background(), f.loop.store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var state string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM runs WHERE run_id = ?`, f.runID).Scan(&state)
	}); err != nil {
		t.Fatal(err)
	}
	if state != run.StateExited {
		t.Fatalf("run state %q, want exited after loop died", state)
	}
	// The launcher creates the file before starting the run. Only the run writes the record.
	out := readText(t, filepath.Join(dir, drain.RunRecordFile))
	env, err := record.Decode([]byte(out))
	if err != nil || env.Kind != run.RecordKind {
		t.Fatalf("want a run record after loop exit, got %q (decode error: %v)", out, err)
	}
}

func TestFailedRunReportsFileOutput(t *testing.T) {
	// The expectation below is the raw end of run.stderr, which holds only when no store
	// trace is in it: an inherited TILLR_SQLITE_TRACE=1 (the heavy runner sets it) fills the
	// file with tillr-sqlite lines that the report's tail leaves out by design, so the two
	// differ. TestMain drops the ambient toggle once, so tracing is off here; the trace-free
	// tail is pinned in drain/land_reason_trace_test.go.
	dir := scratch(t, "missing-adapter")
	writeFile(t, filepath.Join(dir, "pause-kind"), "stops-where-it-stands\n")
	writeFile(t, filepath.Join(dir, "ending-capability"), "footer\n")
	f := newLoopFixture(t, filepath.Join(dir, "absent"))
	fixtureAt(t, f.store, itemRecord("item_041", "in-queue"))
	report := &strings.Builder{}
	steps := f.steps(t, always(t, "gate", 0), always(t, "land", 0), always(t, "verdict", 0))
	loop := f.newLoopWith(t, 1, steps, passStager{root: f.root, laneRoot: f.laneRoot, fence: []string{"candidate.txt"}}, report)
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	output, err := os.ReadFile(filepath.Join(drain.RunDir(f.root, "run-item_041-a1-n1"), "run.stderr"))
	if err != nil {
		t.Fatal(err)
	}
	diagnostic := strings.TrimSpace(string(output))
	for _, marker := range []string{"tillr-run: starting", f.policy.Backends["fixture"].Adapter, "no such file or directory"} {
		if !strings.Contains(diagnostic, marker) || !strings.Contains(report.String(), marker) {
			t.Fatalf("meaningful diagnostic %q missing from file/report:\n%s\n%s", marker, diagnostic, report)
		}
	}
	expected := diagnostic
	if len(output) > drain.StderrTailBytes {
		expected = "…" + strings.TrimSpace(string(output[len(output)-drain.StderrTailBytes:]))
	}
	if diagnostic == "" || !strings.Contains(report.String(), expected) {
		t.Fatalf("bounded file diagnostic %q missing from loop report:\n%s", expected, report)
	}
}

func TestLegacyRunWithoutOutputSettles(t *testing.T) {
	f := newLoopFixture(t, stub(t, "adapter", committingAdapter))
	fixtureAt(t, f.store, itemRecord("item_041", "in-queue"))
	steps := f.steps(t, always(t, "gate", 0), always(t, "land", 0), always(t, "verdict", 0))
	// Simulate an older launcher: the real face records the outcome but there
	// is no output file by the time the loop settles it.
	path := filepath.Join(drain.RunDir(f.root, "run-item_041-a1-n1"), "run.stderr")
	steps.RunBin = stub(t, "legacy-run", `"`+steps.RunBin+`" "$@"
status=$?
rm -f "`+path+`"
exit "$status"`)
	report := &strings.Builder{}
	loop := f.newLoopWith(t, 1, steps, passStager{root: f.root, laneRoot: f.laneRoot, fence: []string{"candidate.txt"}}, report)
	result, err := loop.Run(context.Background())
	if err != nil || result.Landed != 1 {
		t.Fatalf("legacy run failed: %+v / %v\n%s", result, err, report)
	}
	if !strings.Contains(report.String(), "no output recorded") {
		t.Fatalf("missing legacy diagnostic:\n%s", report)
	}
}
