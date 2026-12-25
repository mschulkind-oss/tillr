package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-gate/checkdecl"
	"github.com/mschulkind-oss/tillr/record"
)

// The CLI tests are in the external main_test package, so their private scratch
// helper is not visible here. Keep these injected-observer fixtures in the same
// owned scratch root, rather than relying on the system's temporary directory.
func scratch(t *testing.T, prefix string) string {
	t.Helper()
	root := os.Getenv("YOLO_DURABLE_DIR")
	if root == "" {
		root = filepath.Join("..", "..", ".yolo", "durable")
	}
	if err := os.MkdirAll(root, 0755); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(root, prefix+"-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestProcessMembershipProgressBelowTotal(t *testing.T) {
	state := watchdogState{}
	state.Observe(watchSample{CPUTimeNS: 1000000000}, nil)
	for n := 0; n < WatchdogSilentSamples*2; n++ {
		if state.Observe(watchSample{CPUTimeNS: 1000000000, CPUChanged: true}, nil) {
			t.Fatal("membership/runtime progress mistaken for silence below total high water")
		}
	}
	if state.SilentSamples != 0 {
		t.Fatal("progress did not reset silence")
	}
}

func TestCPUSourceReachesLogsAndVerdicts(t *testing.T) {
	for _, source := range []string{"kernel task-clock counter", "process accounting"} {
		t.Run(source, func(t *testing.T) {
			dir := scratch(t, "cpu-source")
			sources := &watchSources{Sample: func(int, *os.File) (watchSample, error) {
				return watchSample{CPUSource: source, CPUTimeMS: 42}, nil
			}, Ticks: func() (<-chan time.Time, func()) { return nil, func() {} }}
			outcome := runCheckWithOptions(PlanCheck{CheckID: "source", Scope: "change", Command: []string{"true"}}, dir, dir, 0, RunOptions{watchdog: sources}, nil)
			if outcome.Result != ResultPass || outcome.CPUSource != source {
				t.Fatalf("source absent from verdict: %+v", outcome)
			}
			body, _ := os.ReadFile(outcome.LogRef)
			if !strings.Contains(string(body), "watchdog CPU source: "+source) {
				t.Fatalf("source absent from log: %s", body)
			}
			program := runGateProgram(GateProgram{Command: []string{"true"}, watchdog: sources}, dir, dir)
			if program.check.CPUSource != source {
				t.Fatalf("source absent from wrapper verdict: %+v", program.check)
			}
			triage, _ := os.ReadFile(program.check.LogRef)
			if !strings.Contains(string(triage), "watchdog CPU source: "+source) {
				t.Fatalf("source absent from wrapper check log: %s", triage)
			}
			encoded, _ := json.Marshal(outcome)
			if !strings.Contains(string(encoded), `"cpu_source":"`+source+`"`) {
				t.Fatalf("source absent from JSON: %s", encoded)
			}
		})
	}
}

func TestGateWrapperPreservesCheckStall(t *testing.T) {
	root := scratch(t, "watchdog-root")
	logs := scratch(t, "watchdog-logs")
	command := []string{"python3", "-c", `import os,json,sys
check={'check_id':'blocked','result':'stalled','duration_ms':60000,'cpu_time_ms':12,'silent_samples':60,'last_output_line':'last'}
open(os.environ['TILLR_FAST_VERDICT_OUT'],'w').write(json.dumps({'payload':{'result':'stalled','checks':[check]}}))
sys.exit(6)`}
	envelope, err := RunGate(planEnvelope(t, PlanPayload{PlanID: "plan", BaseSHA: "base", TreeSHA: "tree", RegistryDigest: "digest"}), root, logs, GateProgram{Command: command})
	var result VerdictPayload
	json.Unmarshal(envelope.Payload, &result)
	if exitCode(err) != ExitStalled || result.Result != ResultStalled || len(result.Checks) != 2 || result.Checks[1].CheckID != "blocked" || result.Checks[1].CPUTimeMS != 12 {
		t.Fatalf("wrapper lost stall: %+v, %v", result, err)
	}
}

func TestFastDeclarationRefusesTimeout(t *testing.T) {
	budget, timeout := 100, 200
	err := (checkdecl.File{ID: "fast", Label: "fast", Command: []string{"true"}, Scope: "tree", Tier: "fast", BudgetMS: &budget, TimeoutMS: &timeout}).Validate()
	if err == nil || !strings.Contains(err.Error(), "timeout_ms") {
		t.Fatalf("timeout admitted: %v", err)
	}
	if _, err := treeOverrunFlag("carry"); err == nil {
		t.Fatal("carrying admitted")
	}
}

func TestWatchdogSampleRule(t *testing.T) {
	if WatchdogSampleInterval != time.Second || WatchdogSilentSamples != 60 {
		t.Fatal("sample rule changed")
	}
	for _, mode := range []string{"silent", "cpu", "child", "output", "unavailable"} {
		t.Run(mode, func(t *testing.T) {
			state := watchdogState{}
			state.Observe(watchSample{}, nil)
			for n := 1; n <= 60; n++ {
				sample := watchSample{}
				switch mode {
				case "cpu", "child":
					sample.CPUTimeMS = int64(n)
				case "output":
					sample.Bytes = int64(n)
				}
				var err error
				if mode == "unavailable" {
					err = errors.New("no process accounting")
				}
				stalled := state.Observe(sample, err)
				if stalled != (mode == "silent" && n == 60) {
					t.Fatalf("%s sample %d: stalled %v", mode, n, stalled)
				}
			}
			if mode == "unavailable" && state.Unavailable == "" {
				t.Fatal("unavailability not recorded")
			}
		})
	}
}

// A real child prints one line per injected clock sample; the sampler uses an
// acknowledgment pipe, not sleeps, to know the child has printed. The child's output
// reaches the log through exec's copier goroutine, which may land after the
// acknowledgment, so each sample also waits for its own heartbeat bytes in the log.
// Without that wait, a run of sixty samples that each stat before the copy lands is
// indistinguishable from a silent child and trips the stall rule.
func runHeartbeatCheck(t *testing.T, tier string, command []string) VerdictCheck {
	t.Helper()
	dir := scratch(t, "watchdog-heartbeats")
	inputR, inputW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer inputR.Close()
	defer inputW.Close()
	ackR, ackW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer ackR.Close()
	defer ackW.Close()
	var clock atomic.Int64
	ticks := make(chan time.Time)
	stop := make(chan struct{})
	sources := &watchSources{
		Now: func() time.Time { return time.Unix(100, 0).Add(time.Duration(clock.Load()) * time.Second) },
		Ticks: func() (<-chan time.Time, func()) {
			go func() {
				for n := int64(1); n <= 70; n++ {
					select {
					case <-stop:
						return
					case ticks <- time.Unix(100+n, 0):
					}
				}
			}()
			return ticks, func() { close(stop) }
		},
		Command: func(args []string) *exec.Cmd {
			cmd := exec.Command(args[0], args[1:]...)
			cmd.Stdin = inputR
			cmd.ExtraFiles = []*os.File{ackW}
			return cmd
		},
		Sample: func(pid int, log *os.File) (watchSample, error) {
			n := clock.Add(1) - 1
			if n == 0 {
				// Start has handed these ends to the child. Keeping a parent
				// copy would hide its exit from both the write and the ack read.
				inputR.Close()
				ackW.Close()
			}
			if n > 0 && n <= 70 {
				if _, err := inputW.Write([]byte("heartbeat\n")); err != nil {
					return watchSample{}, err
				}
				if err := ackR.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
					inputW.Close()
					return watchSample{}, err
				}
				var ack [1]byte
				if _, err := ackR.Read(ack[:]); err != nil {
					inputW.Close()
					return watchSample{}, err
				}
				// Each heartbeat line is exactly "heartbeat\n" (10 bytes).
				want := n * int64(len("heartbeat\n"))
				const hangGuard = 5 * time.Minute
				deadline := time.Now().Add(hangGuard)
				for {
					info, err := log.Stat()
					if err != nil {
						inputW.Close()
						return watchSample{}, err
					}
					if info.Size() >= want {
						break
					}
					if time.Now().After(deadline) {
						inputW.Close()
						return watchSample{}, errors.New("heartbeat bytes never reached the log")
					}
					runtime.Gosched()
				}
			}
			if n == 70 {
				inputW.Close()
			}
			info, err := log.Stat()
			if err != nil {
				return watchSample{}, err
			}
			if tier == "unavailable" {
				return watchSample{Bytes: info.Size(), LastLine: "heartbeat"}, errors.New("CPU accounting absent")
			}
			return watchSample{Bytes: info.Size(), LastLine: "heartbeat"}, nil
		},
	}
	check := PlanCheck{CheckID: "progress", Tier: tier, Scope: "change", BudgetMS: 1, TimeoutMS: 300000, Command: command}
	return runCheckWithOptions(check, dir, dir, 0, RunOptions{watchdog: sources}, nil)
}

func TestHeartbeatCheckExitsBeforeAcknowledgment(t *testing.T) {
	// Read the first request so the sampler must wait for its acknowledgment.
	result := runHeartbeatCheck(t, "fast", []string{"sh", "-c", "read -r line && exit 1"})
	if result.Result != ResultFail || result.WatchdogUnavailable != "watchdog unavailable: EOF" {
		t.Fatalf("expected EOF from failed child: %+v", result)
	}
}

func TestProgressingCheckOutlivesEveryTarget(t *testing.T) {
	for _, tier := range []string{"fast", "heavy", "landing", "unavailable"} {
		t.Run(tier, func(t *testing.T) {
			result := runHeartbeatCheck(t, tier, []string{"python3", "-c", "import os,sys\nfor line in sys.stdin:\n print(line.strip(),flush=True)\n os.write(3,b'x')"})
			wantResult := ResultPass
			if tier == "unavailable" {
				// An unwatched check that exits 0 is an error, never a pass.
				wantResult = ResultError
			}
			if result.Result != wantResult || result.OverBudgetMS == 0 {
				body, err := os.ReadFile(result.LogRef)
				t.Fatalf("own verdict lost: %+v; log (read error: %v): %s", result, err, body)
			}
			if tier == "unavailable" {
				logBody, err := os.ReadFile(result.LogRef)
				if err != nil || !strings.Contains(string(logBody), "could not be watched: watchdog unavailable: CPU accounting absent") {
					t.Fatalf("unavailable reason not in words: %v %s", err, logBody)
				}
			}
			// An explicit budget is the target for every tier, even when an older
			// timeout spelling is also present. Neither one stops progress.
			if result.BudgetMS != 1 {
				t.Fatalf("wrong target recorded: %+v", result)
			}
			if result.DurationMS != 71000 {
				t.Fatalf("injected clock duration not recorded: %d", result.DurationMS)
			}
			if tier == "unavailable" && (result.WatchdogUnavailable == "" || !strings.Contains(strings.Join(budgetNotes(VerdictPayload{Checks: []VerdictCheck{result}}), "\n"), "watchdog unavailable")) {
				t.Fatalf("unavailable watchdog hidden: %+v", result)
			}
			if result.DurationMS != result.EndUnixNano/1e6-result.StartUnixNano/1e6 {
				t.Fatal("injected clock not recorded")
			}
			body, err := os.ReadFile(result.LogRef)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(string(body), "heartbeat\n") != 70 {
				t.Fatalf("child did not finish: %s", body)
			}
		})
	}
}

func TestGateProgramUsesWatchdogNotTarget(t *testing.T) {
	for _, mode := range []string{"progress", "silent"} {
		t.Run(mode, func(t *testing.T) {
			var clock atomic.Int64
			inputR, inputW, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer inputR.Close()
			defer inputW.Close()
			ticks := make(chan time.Time)
			stop := make(chan struct{})
			sources := &watchSources{
				Now: func() time.Time { return time.Unix(100+clock.Load(), 0) },
				Command: func(args []string) *exec.Cmd {
					cmd := exec.Command(args[0], args[1:]...)
					cmd.Stdin = inputR
					return cmd
				},
				Ticks: func() (<-chan time.Time, func()) {
					go func() {
						for {
							select {
							case <-stop:
								return
							case ticks <- time.Time{}:
							}
						}
					}()
					return ticks, func() { close(stop) }
				},
				Sample: func(pid int, log *os.File) (watchSample, error) {
					n := clock.Add(1)
					cpu := int64(12)
					if mode == "progress" {
						cpu += n
						if n == 70 {
							inputW.Close()
						}
					}
					return watchSample{CPUTimeMS: cpu, LastLine: "last line"}, nil
				},
			}
			dir := scratch(t, "wrapper-clock")
			out := runGateProgram(GateProgram{Command: []string{"python3", "-c", "import sys; sys.stdin.read(); print('verdict')"}, Timeout: time.Millisecond, watchdog: sources}, dir, dir)
			if mode == "progress" {
				if out.check.Result != ResultPass || out.check.OverBudgetMS == 0 || out.failure != nil {
					t.Fatalf("target killed progress: %+v", out)
				}
			} else if out.check.Result != ResultStalled || out.check.SilentSamples != WatchdogSilentSamples || out.check.LastOutputLine != "last line" || exitCode(out.failure) != ExitStalled {
				t.Fatalf("wrapper lost stall: %+v", out)
			}
		})
	}
}

func TestStalledCheckIsKilledAndRecorded(t *testing.T) {
	var clock atomic.Int64
	ticks := make(chan time.Time)
	stop := make(chan struct{})
	sources := &watchSources{Now: func() time.Time { return time.Unix(100+clock.Load(), 0) },
		Ticks: func() (<-chan time.Time, func()) {
			go func() {
				for n := int64(1); ; n++ {
					select {
					case <-stop:
						return
					case ticks <- time.Unix(100+n, 0):
					}
				}
			}()
			return ticks, func() { close(stop) }
		},
		Sample: func(pid int, log *os.File) (watchSample, error) {
			clock.Add(1)
			return watchSample{LastLine: "last line", CPUTimeMS: 12}, nil
		},
	}
	dir := scratch(t, "watchdog-stall")
	result := runCheckWithOptions(PlanCheck{CheckID: "blocked", Scope: "change", Tier: "fast", BudgetMS: 1, Command: []string{"python3", "-c", "import signal; signal.pause()"}}, dir, dir, 0, RunOptions{watchdog: sources}, nil)
	if result.Result != ResultStalled || result.SilentSamples != 60 || result.CPUTimeMS != 12 || result.LastOutputLine != "last line" {
		t.Fatalf("stall facts: %+v", result)
	}
	body, err := os.ReadFile(result.LogRef)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "stalled") || len(budgetNotes(VerdictPayload{Checks: []VerdictCheck{result}})) == 0 {
		t.Fatalf("stall not visible: %s", body)
	}
}

func TestStallIsNotRememberedOrMaskedByFailure(t *testing.T) {
	root, tree := memoryRepo(t)
	for i := 0; i < 2; i++ {
		sources := &watchSources{Now: time.Now, Ticks: func() (<-chan time.Time, func()) {
			ticks := make(chan time.Time)
			stop := make(chan struct{})
			go func() {
				for {
					select {
					case <-stop:
						return
					case ticks <- time.Unix(0, 0):
					}
				}
			}()
			return ticks, func() { close(stop) }
		}, Sample: func(int, *os.File) (watchSample, error) { return watchSample{}, nil }, Command: func(args []string) *exec.Cmd { return exec.Command(args[0], args[1:]...) }}
		check := PlanCheck{CheckID: "blocked", Scope: "tree", Tier: "fast", BudgetMS: 100, Reads: []string{"input/"}, Command: []string{"python3", "-c", "import signal; signal.pause()"}}
		plan := memoryPlan(t, tree, PlanCheck{CheckID: "failed", Command: []string{"false"}}, check)
		envelope, err := RunWith(plan, root, scratch(t, "watchdog-memory"), RunOptions{watchdog: sources})
		var verdict VerdictPayload
		json.Unmarshal(envelope.Payload, &verdict)
		if exitCode(err) != ExitStalled || verdict.Result != ResultStalled || verdict.Checks[1].Memory == "remembered" {
			t.Fatalf("stall lost: %+v, %v", verdict, err)
		}
	}
	if files := memoryFiles(t, memoryStore(t, root)); len(files) != 0 {
		t.Fatalf("stall remembered: %v", files)
	}
}

func TestDisappearingMemberCPUDisablesWatchdog(t *testing.T) {
	readings := []int64{100, 50, 50}
	sampler := accountingContinuity(func(int, *os.File) (watchSample, error) {
		next := readings[0]
		readings = readings[1:]
		return watchSample{CPUTimeMS: next}, nil
	})
	state := watchdogState{}
	first, err := sampler(1, nil)
	state.Observe(first, err)
	next, err := sampler(1, nil)
	if err == nil {
		t.Fatal("lost child CPU was treated as a complete reading")
	}
	state.Observe(next, err)
	for i := 0; i < 60; i++ {
		if state.Observe(next, nil) {
			t.Fatal("unknown CPU was treated as a stall")
		}
	}
}

func TestDiscardedChildCPURetainedByKernelCounter(t *testing.T) {
	// Inject a cumulative kernel counter while children work and exit entirely
	// between samples. /proc may show only a stationary leader in every case;
	// its signal masks cannot distinguish SIG_DFL+SA_NOCLDWAIT from ordinary
	// default handling, so those masks are deliberately not observation inputs.
	for _, disposition := range []string{"SIG_IGN", "handler+SA_NOCLDWAIT", "SIG_DFL+SA_NOCLDWAIT"} {
		t.Run(disposition, func(t *testing.T) {
			log, err := os.CreateTemp(scratch(t, "watchdog-child-cpu"), "output")
			if err != nil {
				t.Fatal(err)
			}
			defer log.Close()
			var counters bytes.Buffer
			for child := 0; child <= 61; child++ {
				binary.Write(&counters, binary.NativeEndian, uint64(child)*120000000)
			}
			sampler := clockSampler(&counters, nil)
			state := watchdogState{}
			for child := 0; child <= 61; child++ {
				sample, err := sampler(11, log)
				if err != nil {
					t.Fatal(err)
				}
				if state.Observe(sample, err) {
					t.Fatal("discarded child CPU falsely stalled")
				}
			}
			if state.Previous.CPUTimeMS != 61*120 {
				t.Fatalf("exited-child usage lost: %+v", state)
			}
		})
	}
}

func TestSubMillisecondCPUIsProgress(t *testing.T) {
	state := watchdogState{}
	state.Observe(watchSample{}, nil)
	for i := uint64(1); i <= 61; i++ {
		if state.Observe(watchSample{CPUTimeNS: i}, nil) {
			t.Fatal("rounding erased CPU progress")
		}
	}
}

func TestMissingKernelCounterNeverUsesSnapshots(t *testing.T) {
	log, err := os.CreateTemp(scratch(t, "watchdog-missing-cpu"), "output")
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	sampler := clockSampler(nil, errors.New("kernel counter denied"))
	state := watchdogState{}
	for i := 0; i <= 61; i++ {
		sample, err := sampler(os.Getpid(), log)
		if err == nil {
			t.Fatal("unavailable CPU became a snapshot")
		}
		if state.Observe(sample, err) {
			t.Fatal("unavailable CPU triggered a stall")
		}
	}
}

func TestWatchdogOutputTailReadErrorRecordsSideDuty(t *testing.T) {
	p := filepath.Join(scratch(t, "watchdog-output-err"), "out.log")
	if err := os.WriteFile(p, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wonly, err := os.OpenFile(p, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer wonly.Close()

	sample, err := sampleOutput(wonly, 1000, nil)
	if err != nil {
		t.Fatalf("sampleOutput returned error %v, want nil (keep check work)", err)
	}
	if !strings.Contains(sample.OutputReadError, "reading check output tail:") {
		t.Fatalf("OutputReadError = %q, want reading check output tail error", sample.OutputReadError)
	}
	var state watchdogState
	state.Observe(sample, nil)
	if state.Unavailable != "" {
		t.Fatalf("Unavailable = %q, want empty", state.Unavailable)
	}
	if state.OutputReadError != sample.OutputReadError {
		t.Fatalf("state.OutputReadError = %q, want %q", state.OutputReadError, sample.OutputReadError)
	}
}

func TestStallDetectorConfig(t *testing.T) {
	t.Run("defaults_to_process_accounting_when_unset", func(t *testing.T) {
		t.Setenv(stallDetectorEnv, "")
		got, err := resolveStallDetector("")
		if err != nil || got != StallDetectorProcessAccounting {
			t.Fatalf("resolveStallDetector(\"\") = %q, %v; want %q", got, err, StallDetectorProcessAccounting)
		}
	})

	t.Run("env_and_explicit_override", func(t *testing.T) {
		t.Setenv(stallDetectorEnv, StallDetectorTaskClock)
		got, err := resolveStallDetector("")
		if err != nil || got != StallDetectorTaskClock {
			t.Fatalf("resolveStallDetector(\"\") with env = %q, %v; want %q", got, err, StallDetectorTaskClock)
		}
		got, err = resolveStallDetector(StallDetectorProcessAccounting)
		if err != nil || got != StallDetectorProcessAccounting {
			t.Fatalf("explicit override = %q, %v; want %q", got, err, StallDetectorProcessAccounting)
		}
	})

	t.Run("invalid_rejected_in_RunWith_RunGate_and_runFace", func(t *testing.T) {
		root := scratch(t, "stall-detector-invalid")
		plan := planEnvelope(t, PlanPayload{
			PlanID:         "plan-1",
			RegistryDigest: "digest-1",
			BaseSHA:        "base-1",
			TreeSHA:        "tree-1",
			Checks:         []PlanCheck{{CheckID: "ok", Scope: "change", Command: []string{"true"}}},
		})
		if _, err := RunWith(plan, root, filepath.Join(root, "logs"), RunOptions{StallDetector: "bogus"}); err == nil || !strings.Contains(err.Error(), "invalid stall detector") {
			t.Fatalf("RunWith invalid detector = %v", err)
		}
		if _, err := RunGate(plan, root, filepath.Join(root, "logs"), GateProgram{Command: []string{"true"}, StallDetector: "bogus"}); err == nil || !strings.Contains(err.Error(), "invalid stall detector") {
			t.Fatalf("RunGate invalid detector = %v", err)
		}
		if code := runFace([]string{"--stall-detector", "bogus"}); code != record.ExitUsage {
			t.Fatalf("runFace invalid --stall-detector exited %d, want %d", code, record.ExitUsage)
		}
		t.Setenv(stallDetectorEnv, "bogus")
		if code := runFace([]string{}); code != record.ExitUsage {
			t.Fatalf("runFace invalid %s exited %d, want %d", stallDetectorEnv, code, record.ExitUsage)
		}
	})
}
