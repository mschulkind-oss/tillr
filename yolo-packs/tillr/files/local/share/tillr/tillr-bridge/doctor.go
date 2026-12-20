package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr-bridge/supervisor"
	"github.com/mschulkind-oss/tillr/settings"
)

type doctorBridgeReport struct {
	Name          string                       `json:"name"`
	Adapter       []string                     `json:"adapter"`
	Mode          string                       `json:"mode"`
	BinaryPath    string                       `json:"binary_path,omitempty"`
	EnvRefsSet    []string                     `json:"env_refs_set,omitempty"`
	EnvRefsMiss   []string                     `json:"env_refs_missing,omitempty"`
	Capabilities  *contract.CapabilitiesResult `json:"capabilities,omitempty"`
	Healthy       bool                         `json:"healthy"`
	Error         string                       `json:"error,omitempty"`
	SuggestedExit int                          `json:"-"`
}

type doctorReport struct {
	RepoRoot string               `json:"repo_root"`
	Bridges  []doctorBridgeReport `json:"bridges"`
	Healthy  bool                 `json:"healthy"`
}

func runDoctor(args []string, stdout, stderr io.Writer, lookupEnv func(string) (string, bool)) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repoFlag := fs.String("repo", "", "repository root containing .tillr.toml")
	bridgeFlag := fs.String("bridge", "", "check only the named bridge")
	jsonFlag := fs.Bool("json", false, "emit JSON report")
	if err := fs.Parse(args); err != nil {
		return contract.ExitUsage
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "tillr-bridge doctor: unexpected positional arguments: %v\n", fs.Args())
		return contract.ExitUsage
	}

	repoRoot := *repoFlag
	if repoRoot == "" {
		wd, err := os.Getwd()
		if err != nil {
			fmt.Fprintf(stderr, "tillr-bridge doctor: getwd: %v\n", err)
			return contract.ExitInternal
		}
		repoRoot = wd
	}
	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		fmt.Fprintf(stderr, "tillr-bridge doctor: abs %s: %v\n", repoRoot, err)
		return contract.ExitUsage
	}

	cfg, err := settings.ReadWithOverlay(absRoot)
	if err != nil {
		fmt.Fprintf(stderr, "tillr-bridge doctor: %v\n", err)
		return contract.ExitUsage
	}

	if lookupEnv == nil {
		lookupEnv = os.LookupEnv
	}

	var targets []settings.TicketBridge
	for _, b := range cfg.Tickets.Bridges {
		if *bridgeFlag != "" && b.Name != *bridgeFlag {
			continue
		}
		targets = append(targets, b)
	}
	if *bridgeFlag != "" && len(targets) == 0 {
		fmt.Fprintf(stderr, "tillr-bridge doctor: bridge %q not found in .tillr.toml\n", *bridgeFlag)
		return contract.ExitUsage
	}

	rep := doctorReport{
		RepoRoot: absRoot,
		Bridges:  make([]doctorBridgeReport, 0, len(targets)),
		Healthy:  true,
	}

	exitCode := contract.ExitOK
	for _, b := range targets {
		br := checkBridge(context.Background(), absRoot, b, lookupEnv)
		rep.Bridges = append(rep.Bridges, br)
		if !br.Healthy {
			rep.Healthy = false
			if exitCode == contract.ExitOK && br.SuggestedExit != 0 {
				exitCode = br.SuggestedExit
			} else if exitCode == contract.ExitOK {
				exitCode = contract.ExitNegative
			}
		}
	}

	if *jsonFlag {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		return exitCode
	}

	if len(rep.Bridges) == 0 {
		fmt.Fprintln(stdout, "doctor: no [[tickets.bridge]] entries configured (bridge inert)")
		return contract.ExitOK
	}
	for _, br := range rep.Bridges {
		status := "ok"
		if !br.Healthy {
			status = "FAIL"
		}
		fmt.Fprintf(stdout, "%s  bridge=%s mode=%s", status, br.Name, br.Mode)
		if br.Capabilities != nil {
			fmt.Fprintf(stdout, " adapter=%s@%s watch=%v list=%v get=%v update=%v file=%v threads=%v",
				br.Capabilities.AdapterName, br.Capabilities.AdapterVersion,
				br.Capabilities.Watch, br.Capabilities.List, br.Capabilities.Get,
				br.Capabilities.Update, br.Capabilities.File, br.Capabilities.Threads)
		}
		if len(br.EnvRefsMiss) > 0 {
			fmt.Fprintf(stdout, " missing_env=%s", strings.Join(br.EnvRefsMiss, ","))
		}
		if br.Error != "" {
			fmt.Fprintf(stdout, " error=%q", br.Error)
		}
		fmt.Fprintln(stdout)
	}
	return exitCode
}

func checkBridge(ctx context.Context, repoRoot string, b settings.TicketBridge, lookupEnv func(string) (string, bool)) doctorBridgeReport {
	br := doctorBridgeReport{
		Name:    b.Name,
		Adapter: append([]string{}, b.Adapter...),
		Mode:    b.Mode,
	}
	for _, ref := range b.EnvRefs {
		if _, ok := lookupEnv(ref); ok {
			br.EnvRefsSet = append(br.EnvRefsSet, ref)
		} else {
			br.EnvRefsMiss = append(br.EnvRefsMiss, ref)
		}
	}

	argv, exitCode, err := resolveAdapterArgv(repoRoot, b.Adapter)
	if err != nil {
		br.Error = err.Error()
		br.SuggestedExit = exitCode
		return br
	}
	br.BinaryPath = argv[0]

	sup, err := supervisor.New(supervisor.Config{
		Argv:         argv,
		WorkDir:      repoRoot,
		EnvRefs:      b.EnvRefs,
		UnaryTimeout: time.Duration(b.TimeoutSeconds) * time.Second,
		LookupEnv:    lookupEnv,
	})
	if err != nil {
		br.Error = err.Error()
		br.SuggestedExit = contract.ExitUsage
		return br
	}

	var caps contract.CapabilitiesResult
	err = sup.RunUnary(ctx, contract.OpCapabilities, contract.KindCapabilitiesRequest, contract.CapabilitiesRequest{
		Config: b.Config,
		Actor:  b.Actor,
	}, contract.KindCapabilitiesResult, &caps)
	if err != nil {
		br.Error = err.Error()
		var exitErr *supervisor.AdapterExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode > 0 {
			br.SuggestedExit = exitErr.ExitCode
		} else {
			br.SuggestedExit = contract.ExitExternal
		}
		return br
	}
	if caps.AdapterName == "" {
		br.Error = "capabilities returned empty adapter_name"
		br.SuggestedExit = contract.ExitIncompatible
		return br
	}
	br.Capabilities = &caps
	br.Healthy = true
	return br
}

func resolveAdapterArgv(repoRoot string, adapter []string) ([]string, int, error) {
	if len(adapter) == 0 || strings.TrimSpace(adapter[0]) == "" {
		return nil, contract.ExitUsage, fmt.Errorf("adapter command is empty")
	}
	prog := adapter[0]
	var binPath string
	if strings.Contains(prog, "/") || strings.Contains(prog, "\\") {
		cand := prog
		if !filepath.IsAbs(cand) {
			cand = filepath.Join(repoRoot, prog)
		}
		info, err := os.Stat(cand)
		if err != nil || info.IsDir() {
			return nil, contract.ExitExternal, fmt.Errorf("adapter binary not found: %s", cand)
		}
		binPath = cand
	} else {
		p, err := exec.LookPath(prog)
		if err != nil {
			return nil, contract.ExitExternal, fmt.Errorf("adapter %q not found on PATH: %v", prog, err)
		}
		binPath = p
	}
	return append([]string{binPath}, adapter[1:]...), contract.ExitOK, nil
}
