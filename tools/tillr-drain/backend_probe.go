package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/storepath"
)

func probeBackendFace(args []string) int {
	fs := newFlagSet("probe-backend")
	path := fs.String("store", "", "store holding backend run history (required)")
	backend := fs.String("backend", "", "backend exercised by the smoke-check command (required)")
	policyPath := fs.String("policy", "", "backend policy file (used when no -- <command> is supplied)")
	profileName := fs.String("profile", "", "seat profile name (used when no -- <command> is supplied)")
	rootFlag := fs.String("root", "", "repository root (default current working directory)")
	route := fs.String("route", "", "optional model route override for derived probes")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printHelp(fs)
			return record.ExitOK
		}
		return fail(drain.Usagef("%v", err))
	}
	if err := storepath.Require(fs); err != nil {
		return fail(drain.Usagef("%v", err))
	}
	if *path == "" || *backend == "" {
		return fail(drain.Usagef("probe-backend needs --store <path> and --backend <name> [-- <smoke-check command>]"))
	}
	if _, err := os.Stat(*path); err != nil {
		return fail(openFailure(err))
	}
	workRoot := *rootFlag
	if workRoot == "" {
		var err error
		workRoot, err = os.Getwd()
		if err != nil {
			return fail(err)
		}
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	if fs.NArg() > 0 {
		// A quota policy, when one resolves, decides reopening even for an explicit smoke check.
		pol, perr := resolveProbePolicy(workRoot, *path, *backend, fs, *policyPath, *profileName)
		if perr != nil && (*policyPath != "" || *profileName != "") {
			return fail(perr)
		}
		if err := drain.ProbeBackendExplicit(ctx, *path, workRoot, *backend, fs.Args(), pol); err != nil {
			return fail(err)
		}
		fmt.Printf("backend %s: successful probe recorded\n", *backend)
		return record.ExitOK
	}

	pol, err := resolveProbePolicy(workRoot, *path, *backend, fs, *policyPath, *profileName)
	if err != nil {
		return fail(err)
	}
	if err := drain.ProbeBackendDerived(ctx, *path, workRoot, *backend, *route, pol); err != nil {
		return fail(err)
	}
	fmt.Printf("backend %s: successful probe recorded\n", *backend)
	return record.ExitOK
}

func resolveProbePolicy(root, storePath, backend string, fs *flag.FlagSet, policyPath, profileName string) (*drain.Policy, error) {
	repositorySettings, err := settings.Read(root)
	if err != nil {
		return nil, drain.Usagef("%v", err)
	}
	explicit := map[string]bool{}
	fs.Visit(func(set *flag.Flag) { explicit[set.Name] = true })
	ref, _, refs, _, _, _, err := resolvePolicyAndProfileOptionsWithStore(root, storePath, false, explicit, policyPath, profileName, "", repositorySettings)
	if err != nil {
		return nil, err
	}
	if len(refs) > 0 {
		var first *drain.Policy
		for _, r := range refs {
			p, err := readPolicy(root, r)
			if err != nil {
				return nil, err
			}
			if first == nil {
				first = p
			}
			if _, ok := p.Backends[backend]; ok {
				return p, nil
			}
		}
		return first, nil
	}
	if ref == "" {
		return nil, drain.Usagef("probe-backend without -- <command> needs a backend policy (--policy or --profile)")
	}
	return readPolicy(root, ref)
}
