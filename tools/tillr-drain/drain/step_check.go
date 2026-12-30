package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

const stepArgvCheckVersion = "tillr-step-argv-check-v1"

func (s *ProcessSteps) programArgv(program string, c Candidate, extra ...string) []string {
	argv := s.commandArgv(program)
	argv = append(argv, candidateArgs(c, s.Root)...)
	return append(argv, extra...)
}

func (s *ProcessSteps) landArgs(ctx context.Context, c Candidate) ([]string, error) {
	args := landArgs(c)
	if c.BaseRef == "" {
		ref := s.TrunkRef
		if ref == "" {
			ref = trunkBranchFor(s.Root)
		}
		if ref != "" && ref != TrunkRef {
			args = append(args, "--base-ref", ref)
		}
	}
	owns := s.scopeOwns()
	if len(owns) == 0 {
		return args, nil
	}
	shared, err := itemSharedPaths(ctx, s.Store, c.ItemID)
	if err != nil {
		return nil, err
	}
	for _, glob := range owns {
		args = append(args, "--scope-owns", glob)
	}
	for _, glob := range shared {
		args = append(args, "--shared-path", glob)
	}
	return args, nil
}

// SetScopeOwns replaces the owns landings are scoped to after a settings reload.
func (s *ProcessSteps) SetScopeOwns(owns []string) {
	s.scopeOwnsMu.Lock()
	defer s.scopeOwnsMu.Unlock()
	s.ScopeOwns = append([]string(nil), owns...)
}

func (s *ProcessSteps) scopeOwns() []string {
	s.scopeOwnsMu.RLock()
	defer s.scopeOwnsMu.RUnlock()
	return append([]string(nil), s.ScopeOwns...)
}

// itemSharedPaths answers the item's shared_paths: the globs it may change outside the
// drain's [scope] owns. An item that the store does not hold has none.
func itemSharedPaths(ctx context.Context, storePath, itemID string) ([]string, error) {
	if storePath == "" || itemID == "" {
		return nil, nil
	}
	r, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return nil, Internalf("reading shared_paths for %s: %v", itemID, err)
	}
	defer r.Close()
	var stored string
	err = r.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT COALESCE(shared_paths, '') FROM items WHERE item_id = ?`, itemID).Scan(&stored)
	})
	if errors.Is(err, sql.ErrNoRows) || stored == "" {
		return nil, nil
	}
	if err != nil {
		return nil, Internalf("reading shared_paths for %s: %v", itemID, err)
	}
	var paths []string
	if err := json.Unmarshal([]byte(stored), &paths); err != nil {
		return nil, Internalf("decoding shared_paths for %s: %v", itemID, err)
	}
	return paths, nil
}

func landArgs(c Candidate) []string {
	var args []string
	if c.ObservedTrunk != "" {
		args = append(args, "--observed-trunk", c.ObservedTrunk)
	}
	if c.BaseRef != "" {
		args = append(args, "--base-ref", c.BaseRef)
	}
	if c.TakeInHeadSHA != "" {
		// WorkerHeadSHA is then the loop's take-in merge, whose subject must not land.
		args = append(args, "--message-from", c.TakeInHeadSHA)
	} else if c.WorkerHeadSHA != "" {
		args = append(args, "--message-from", c.WorkerHeadSHA)
	}
	if c.LandingKind == "early" || c.BlockConflict != nil {
		args = append(args, "--kind", "early")
	}
	return args
}

func (s *ProcessSteps) verdictArgs(verdict string) []string {
	return []string{"--store", s.Store, "--verdict", verdict}
}

// CheckPrograms negotiates parse-only support before handing any synthetic candidate to
// a program. Unsupported programs receive help only, never candidate flags that could
// accidentally judge or land. No step spans or judgment records are written here.
func (s *ProcessSteps) CheckPrograms(ctx context.Context, report io.Writer) error {
	if err := s.checkHooks(ctx); err != nil {
		return err
	}
	sha := strings.Repeat("1", 40)
	c := Candidate{ItemID: "startup-check", LaneID: "startup-check", RunID: "startup-check",
		Worktree: s.Root, BaseSHA: sha, HeadSHA: sha, ObservedTrunk: sha,
		BaseRef: "refs/heads/startup-check", WorkerHeadSHA: sha}
	type programCheck struct {
		name, program string
		candidate     Candidate
		extra         []string
	}
	fixerCandidate := c
	fixerCandidate.ItemID = TrunkFixerID(sha)
	landCheckArgs := landArgs(c)
	for _, glob := range s.scopeOwns() {
		landCheckArgs = append(landCheckArgs, "--scope-owns", glob)
	}
	checks := []programCheck{
		{"gate", s.GateProgram, c, nil},
		{"land", s.LandProgram, c, landCheckArgs},
		{"verdict", s.VerdictProgram, c, s.verdictArgs("pass")},
		{"verdict", s.VerdictProgram, c, s.verdictArgs("fail")},
		{"fixer gate", s.FixerGateProgram, fixerCandidate, []string{"--only", "fixture/check"}},
	}
	if report != nil {
		for _, check := range []programCheck{checks[0], checks[1], checks[2], checks[4]} {
			s.reportStepSource(report, check.name, check.program)
		}
	}
	// Support is cached by configured command, not executable: an adapter's faces can
	// differ.
	supported := map[string]bool{}
	for _, check := range checks {
		// Empty definition steps retain the runtime empty-step behavior. Their
		// declared hooks were already checked without invoking any step.
		if s.isHookCommand(check.program) || (s.hooks != nil && check.program == "") {
			continue
		}
		key := check.program
		ok, known := supported[key]
		if !known {
			fields := strings.Fields(check.program)
			if len(fields) == 0 {
				return Usagef("configuration fault: no %s program", check.name)
			}
			if base := filepath.Base(fields[0]); base == "tillr-gate" || base == "tillr-land" || base == "tillr-item" {
				stepName := strings.ReplaceAll(check.name, " ", "-")
				return Usagef("configuration fault: %s program %q invokes bare %s without the tillr-loop adapter (use \"tillr-loop %s\" or an adapter implementing %s)", check.name, check.program, base, stepName, stepArgvCheckVersion)
			}
			cmd := s.stepCommand(ctx, append(fields, "--help"), nil)
			cmd.Dir = s.Root
			out, err := cmd.CombinedOutput()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			ok = err == nil && strings.Contains(string(out), stepArgvCheckVersion)
			supported[key] = ok
			if !ok && report != nil {
				if err != nil {
					fmt.Fprintf(report, "loop: step program %q unchecked: --help failed: %v: %s\n", key, err, strings.TrimSpace(string(out)))
				} else {
					fmt.Fprintf(report, "loop: step program %q unchecked: --help does not advertise %s\n", key, stepArgvCheckVersion)
				}
			}
		}
		if !ok {
			continue
		}
		argv := s.programArgv(check.program, check.candidate, check.extra...)
		argv = append(argv, "--check-argv")
		cmd := s.stepCommand(ctx, argv, nil)
		cmd.Dir = s.Root
		out, err := cmd.CombinedOutput()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return Usagef("configuration fault: %s program %q refused startup arguments %v: %v: %s", check.name, check.program, argv[1:], err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func (s *ProcessSteps) reportStepSource(report io.Writer, name, program string) {
	if s.isHookCommand(program) {
		s.reportHookSource(report, name, program)
		return
	}
	if s.standardAdapterArg(strings.Fields(program)) >= 0 {
		fmt.Fprintf(report, "loop: step %s: build's embedded adapter (%s); configured %q\n", name, strings.TrimPrefix(stepBuildEnv(), "TILLR_LOOP_ADAPTER_BUILD="), program)
	} else {
		fmt.Fprintf(report, "loop: step %s: configured program %q\n", name, program)
	}
}
