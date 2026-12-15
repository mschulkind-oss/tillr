package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	runpkg "github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/setupcheck"
	"github.com/mschulkind-oss/tillr/store"
)

type scoutOutput struct {
	Format  string        `json:"format"`
	Results []scoutResult `json:"results"`
}

type scoutResult struct {
	RunID  string          `json:"run_id"`
	Answer string          `json:"answer"`
	Usage  json.RawMessage `json:"usage,omitempty"`
}

type scoutPolicy struct {
	Seats    map[string]json.RawMessage `json:"seats"`
	Backends map[string]runpkg.Backend  `json:"backends"`
}

func runScout(args []string, stdout, stderr io.Writer) int {
	return runScoutFace(args, stdout, stderr)
}

func usageSummary(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return "usage unavailable"
	}
	var usage struct {
		Tokens  *int64   `json:"tokens"`
		CostUSD *float64 `json:"cost_usd"`
	}
	if err := json.Unmarshal(raw, &usage); err != nil {
		return "usage unavailable"
	}
	parts := make([]string, 0, 2)
	if usage.Tokens != nil {
		parts = append(parts, fmt.Sprintf("tokens=%d", *usage.Tokens))
	}
	if usage.CostUSD != nil {
		parts = append(parts, fmt.Sprintf("cost_usd=%.6f", *usage.CostUSD))
	}
	if len(parts) == 0 {
		return "usage unavailable"
	}
	return strings.Join(parts, ", ")
}

// scoutOutcome is the part of a run record that decides whether a scout answered.
type scoutOutcome struct {
	State         string          `json:"state"`
	ExitCode      *int            `json:"exit_code"`
	EndCause      string          `json:"end_cause"`
	ProviderError string          `json:"provider_error"`
	AdapterFault  string          `json:"adapter_fault"`
	Usage         json.RawMessage `json:"usage"`
}

// failure names why a scout run did not answer, or returns "" for a clean run.
func (o scoutOutcome) failure() string {
	switch {
	case o.State != runpkg.StateExited:
		return fmt.Sprintf("ended in state %q, not exited", o.State)
	case o.ExitCode == nil || *o.ExitCode != 0:
		return "did not exit 0"
	case o.EndCause != runpkg.EndNormalExit && o.EndCause != runpkg.EndSettledIdle:
		return fmt.Sprintf("ended by %q", o.EndCause)
	case o.ProviderError != "":
		return "reported a provider error: " + o.ProviderError
	case o.AdapterFault != "":
		return "reported an adapter fault: " + o.AdapterFault
	}
	return ""
}

// readScoutAnswer prefers the report the adapter extracted and falls back to the raw log.
func readScoutAnswer(lane, id string) ([]byte, error) {
	report, err := os.ReadFile(filepath.Join(lane, id+".report.md"))
	if err == nil {
		return report, nil
	}
	if !os.IsNotExist(err) {
		return nil, err
	}
	return os.ReadFile(filepath.Join(lane, id+".log"))
}

func runScoutFace(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tillr scout", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	policyPath := fs.String("policy", "", "compiled backend policy JSON")
	storePath := fs.String("store", "", "tillr state database for run accounting")
	format := fs.String("format", "markdown", "output format: markdown or json")
	jsonOut := fs.Bool("json", false, "shorthand for --format json")
	outPath := fs.String("out", "", "write results to this path instead of stdout")
	count := fs.Int("count", 1, "number of independent scouts to run in parallel")
	rootFlag := fs.String("root", ".", "repository root to inspect")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stdout, "Usage: tillr scout [--policy <file>] [--store <file>] [--format markdown|json] [--json] [--out <path>] [--count N] [--root <dir>] <question>")
			fmt.Fprintln(stdout, "Also runs as `tillr run scout` with the same flags.")
			fmt.Fprintln(stdout, "Runs independent scouts on the configured scout seat. Standalone run records include reported token and cost usage; no queue item or git operation is created.")
			fs.SetOutput(stdout)
			fs.PrintDefaults()
			return record.ExitOK
		}
		fmt.Fprintf(stderr, "tillr scout: %v\n", err)
		return record.ExitUsage
	}
	formatSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "format" {
			formatSet = true
		}
	})
	if *jsonOut {
		if formatSet && *format != "json" {
			fmt.Fprintf(stderr, "tillr scout: --json conflicts with --format %s\n", *format)
			return record.ExitUsage
		}
		*format = "json"
	}
	question := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if question == "" {
		fmt.Fprintln(stderr, "tillr scout: a prompt or question is required")
		return record.ExitUsage
	}
	if *count < 1 {
		fmt.Fprintln(stderr, "tillr scout: --count must be a positive integer")
		return record.ExitUsage
	}
	if *format != "markdown" && *format != "json" {
		fmt.Fprintf(stderr, "tillr scout: unsupported format %q (want markdown or json)\n", *format)
		return record.ExitUsage
	}
	root, err := filepath.Abs(*rootFlag)
	if err != nil {
		fmt.Fprintf(stderr, "tillr scout: resolving root: %v\n", err)
		return record.ExitUsage
	}
	if *policyPath == "" {
		cfg, err := settings.Read(root)
		if err != nil {
			fmt.Fprintf(stderr, "tillr scout: reading .tillr.toml: %v\n", err)
			return record.ExitUsage
		}
		if cfg.Drain.PolicySet {
			*policyPath = cfg.Drain.Policy
			if !filepath.IsAbs(*policyPath) {
				*policyPath = filepath.Join(root, *policyPath)
			}
		} else {
			*policyPath = filepath.Join(root, "config", "tillr", "backend-policy.json")
		}
	}
	if !filepath.IsAbs(*policyPath) {
		*policyPath = filepath.Join(root, *policyPath)
	}
	raw, err := os.ReadFile(*policyPath)
	if err != nil {
		fmt.Fprintf(stderr, "tillr scout: reading policy: %v\n", err)
		return record.ExitUsage
	}
	var policy scoutPolicy
	if err := json.Unmarshal(raw, &policy); err != nil {
		fmt.Fprintf(stderr, "tillr scout: reading policy: %v\n", err)
		return record.ExitUsage
	}
	rawSeat, ok := policy.Seats["scout"]
	if !ok {
		fmt.Fprintln(stderr, "tillr scout: policy does not configure a scout seat")
		return record.ExitUsage
	}
	seatBackends, err := parseDoctorSeatBackends(rawSeat)
	if err != nil {
		fmt.Fprintf(stderr, "tillr scout: scout seat: %v\n", err)
		return record.ExitUsage
	}
	if len(seatBackends) == 0 {
		fmt.Fprintln(stderr, "tillr scout: policy does not configure a scout seat")
		return record.ExitUsage
	}
	// The scout seat dispatches to its first backend; a weighted or ordered seat names
	// the others for other uses, and scouts never fall back to them.
	backendName := seatBackends[0]
	backend, ok := policy.Backends[backendName]
	if !ok {
		fmt.Fprintf(stderr, "tillr scout: scout seat references undeclared backend %q\n", backendName)
		return record.ExitUsage
	}
	if missing := backend.Missing(); missing != "" {
		fmt.Fprintf(stderr, "tillr scout: backend %q %s\n", backendName, missing)
		return record.ExitUsage
	}
	backend.Adapter, err = runpkg.ResolvePolicyAdapter(backend.Adapter)
	if err != nil {
		fmt.Fprintf(stderr, "tillr scout: resolving scout adapter: %v\n", err)
		return record.ExitUsage
	}
	backendsDir := ""
	if _, builtin := setupcheck.BuiltinAdapters[filepath.Base(backend.Adapter)]; builtin {
		backendsDir, err = runpkg.ResolveBackendsDir()
		if err != nil {
			fmt.Fprintf(stderr, "tillr scout: resolving run extractors: %v\n", err)
			return record.ExitExternal
		}
	}
	if *storePath == "" {
		candidate := filepath.Join(root, ".tillr", "state.db")
		if _, err := os.Stat(candidate); err == nil {
			*storePath = candidate
		} else {
			tmp, err := os.MkdirTemp("", "tillr-scout-store-")
			if err != nil {
				fmt.Fprintf(stderr, "tillr scout: creating ephemeral accounting store: %v\n", err)
				return record.ExitInternal
			}
			defer os.RemoveAll(tmp)
			*storePath = filepath.Join(tmp, "state.db")
		}
	}
	if err := os.MkdirAll(filepath.Dir(*storePath), 0o700); err != nil {
		fmt.Fprintf(stderr, "tillr scout: creating store directory: %v\n", err)
		return record.ExitUsage
	}
	ctx := context.Background()
	s, err := store.Open(ctx, *storePath, true)
	if err != nil {
		fmt.Fprintf(stderr, "tillr scout: opening accounting store: %v\n", err)
		return record.ExitUsage
	}
	defer s.Close()
	laneRoot, err := os.MkdirTemp("", "tillr-scout-lanes-")
	if err != nil {
		fmt.Fprintf(stderr, "tillr scout: creating temporary lane root: %v\n", err)
		return record.ExitInternal
	}
	defer os.RemoveAll(laneRoot)
	results := make([]scoutResult, *count)
	errs := make([]error, *count)
	var wg sync.WaitGroup
	for i := 0; i < *count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("scout-%d-%d", time.Now().UnixNano(), i)
			lane := filepath.Join(laneRoot, id)
			if err := os.MkdirAll(lane, 0o700); err != nil {
				errs[i] = err
				return
			}
			if err := os.Symlink(root, filepath.Join(lane, runpkg.WorktreeDir)); err != nil {
				errs[i] = err
				return
			}
			brief := question + "\n"
			if err := os.WriteFile(filepath.Join(lane, "brief.md"), []byte(brief), 0o600); err != nil {
				errs[i] = err
				return
			}
			// Staging states the brief's own `{{` count and its kind beside brief.md, which is
			// what the built-in adapters' preflight reads; a scout brief is free text, not a template.
			if err := os.WriteFile(filepath.Join(lane, "brace-literals"), []byte(strconv.Itoa(strings.Count(brief, "{{"))+"\n"), 0o600); err != nil {
				errs[i] = err
				return
			}
			if err := os.WriteFile(filepath.Join(lane, "brief-kind"), []byte("bespoke\n"), 0o600); err != nil {
				errs[i] = err
				return
			}
			req := backend.Request("", id, id, backendName)
			req.Seat = "scout"
			req.Access = runpkg.AccessReadOnly
			req.Workflow = "ad-hoc-scout"
			req.Node = "scout"
			req.NodeID = "scout"
			env, err := runpkg.Exec(ctx, s, req, runpkg.ExecOptions{LaneRoot: laneRoot, BackendsDir: backendsDir, Now: time.Now().UTC()})
			if err != nil {
				errs[i] = err
				return
			}
			var outcome scoutOutcome
			if err := json.Unmarshal(env.Payload, &outcome); err != nil {
				errs[i] = fmt.Errorf("reading run record: %w", err)
				return
			}
			if reason := outcome.failure(); reason != "" {
				errs[i] = fmt.Errorf("run %s %s", id, reason)
				return
			}
			answer, readErr := readScoutAnswer(lane, id)
			if readErr != nil {
				errs[i] = readErr
				return
			}
			results[i] = scoutResult{RunID: id, Answer: strings.TrimSpace(string(answer)), Usage: outcome.Usage}
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			fmt.Fprintf(stderr, "tillr scout: scout %d failed: %v\n", i+1, err)
			return record.ExitExternal
		}
	}
	output := scoutOutput{Format: *format, Results: results}
	var rendered []byte
	if *format == "json" {
		rendered, err = json.MarshalIndent(output, "", "  ")
		if err != nil {
			fmt.Fprintf(stderr, "tillr scout: encoding results: %v\n", err)
			return record.ExitInternal
		}
	} else {
		var b strings.Builder
		for i, result := range results {
			fmt.Fprintf(&b, "## Scout %d\n\n%s\n\nUsage: %s\n\n", i+1, result.Answer, usageSummary(result.Usage))
		}
		rendered = []byte(strings.TrimRight(b.String(), "\n") + "\n")
	}
	if *outPath != "" {
		if err := os.WriteFile(*outPath, rendered, 0o600); err != nil {
			fmt.Fprintf(stderr, "tillr scout: writing output: %v\n", err)
			return record.ExitUsage
		}
		return record.ExitOK
	}
	_, _ = fmt.Fprintln(stdout, string(rendered))
	return record.ExitOK
}
