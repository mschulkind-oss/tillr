package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/procgroup"
)

type ClosedLoopAdmission struct {
	ProofCmd       []string `json:"proof_cmd"`
	ReferencePatch string   `json:"reference_patch"`
	NegativePatch  string   `json:"negative_patch,omitempty"`
	GoTestJSON     bool     `json:"go_test_json,omitempty"`
}

func validProofCommand(argv []string) bool {
	return len(argv) > 0 && strings.TrimSpace(argv[0]) != "" && !slices.ContainsFunc(argv, func(s string) bool { return strings.ContainsRune(s, 0) })
}

func (a ClosedLoopAdmission) patchPaths() []string {
	paths := []string{a.ReferencePatch}
	if a.NegativePatch != "" {
		paths = append(paths, a.NegativePatch)
	}
	return paths
}

func admissionPatch(dir, name string) ([]byte, error) {
	if !filepath.IsLocal(name) || filepath.Clean(name) != name || name == "." {
		return nil, fmt.Errorf("invalid relative admission patch path %q", name)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("admission patch %q is not a regular file", name)
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(file)
}

// VerifyAdmission runs the optional controls without dispatching model seats.
func (p *ClosedLoopPlan) VerifyAdmission(ctx context.Context) error {
	if !slices.ContainsFunc(p.manifest.Cases, func(c ClosedLoopCase) bool { return c.Admission != nil }) {
		return nil
	}
	tmp, err := os.MkdirTemp("", "closed-loop-admission-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	cases, _, err := p.inputs(ctx, tmp)
	if err != nil {
		return err
	}
	return p.verifyAdmission(ctx, cases)
}

func (p *ClosedLoopPlan) verifyAdmission(ctx context.Context, cases []sealedCase) error {
	for _, c := range p.manifest.Cases {
		if c.Admission != nil && !slices.ContainsFunc(cases, func(s sealedCase) bool { return s.ID == c.ID }) {
			return fmt.Errorf("case %s: fixture admission refused: missing frozen inputs", c.ID)
		}
	}
	for _, c := range cases {
		if c.Admission == nil {
			continue
		}
		if err := c.verifyAdmission(ctx, time.Duration(p.manifest.Limits.TimeoutMS)*time.Millisecond); err != nil {
			return fmt.Errorf("case %s: fixture admission refused: %w", c.ID, err)
		}
	}
	return nil
}

func (c sealedCase) verifyAdmission(ctx context.Context, timeout time.Duration) error {
	a := c.Admission
	for _, control := range []struct{ name, patch, want string }{
		{"base", "", "fail"}, {"reference", a.ReferencePatch, "pass"}, {"negative", a.NegativePatch, "fail"},
	} {
		if control.name == "negative" && control.patch == "" {
			continue
		}
		err := func() error {
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			dir, err := os.MkdirTemp("", "closed-loop-control-")
			if err != nil {
				return err
			}
			defer os.RemoveAll(dir)
			if _, err := git(ctx, dir, nil, nil, "clone", "--quiet", "--single-branch", "--branch", "base", "--", filepath.Join(c.inputsDir, "repo.bundle"), "."); err != nil {
				return err
			}
			if control.patch != "" {
				patch, err := admissionPatch(c.inputsDir, control.patch)
				if err != nil {
					return err
				}
				if _, err = git(ctx, dir, nil, patch, "apply", "--index", "-"); err != nil {
					return err
				}
			}
			// Admission uses the manifest's proof command, not the caller's Tillr settings.
			cmd := closedLoopProcess(ctx, dir, a.ProofCmd...)
			cmd.Env = slices.DeleteFunc(cmd.Env, func(entry string) bool { return strings.HasPrefix(entry, "TILLR_") })
			cmd.Env = append(cmd.Env, "TILLR_NON_LANDING=1")
			stdout, err := cmd.Output()
			got, err := closedLoopProofResult(ctx, a.ProofCmd, a.GoTestJSON, bytes.NewReader(stdout), err)
			if err != nil {
				return err
			}
			if got != control.want {
				return fmt.Errorf("expected proof %s, got %s", control.want, got)
			}
			return nil
		}()
		if err != nil {
			return fmt.Errorf("%s control: %w", control.name, err)
		}
	}
	return nil
}

func closedLoopProcess(ctx context.Context, dir string, argv ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = gitEnv("GOWORK=off", "GOCACHEPROG=", "TILLR_NON_LANDING=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error {
		if err := procgroup.Signal(cmd.Process.Pid, syscall.SIGKILL); !errors.Is(err, syscall.ESRCH) {
			return err
		}
		return os.ErrProcessDone
	}
	cmd.WaitDelay = time.Second
	return cmd
}

func closedLoopProof(ctx context.Context, dir string, argv []string, counted bool) (string, error) {
	if !validProofCommand(argv) {
		return "missing", errors.New("proof command is required")
	}
	cmd := closedLoopProcess(ctx, dir, argv...)
	stdout, err := cmd.Output()
	return closedLoopProofResult(ctx, argv, counted, bytes.NewReader(stdout), err)
}

func closedLoopProofResult(ctx context.Context, argv []string, counted bool, stdout io.Reader, err error) (string, error) {
	if ctx.Err() != nil {
		return "missing", ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if exit.ExitCode() == 124 || exit.ExitCode() < 0 {
			return "missing", errors.New("proof command timed out or was killed")
		}
		return "fail", nil
	}
	if err != nil {
		return "missing", fmt.Errorf("run proof command: %w", err)
	}
	counted = counted || filepath.Base(argv[0]) == "go" && slices.Contains(argv[1:], "test") && slices.Contains(argv[1:], "-json")
	if !counted {
		return "pass", nil
	}
	d := json.NewDecoder(stdout)
	passed := false
	for {
		var event struct{ Action, Test, Output string }
		if err := d.Decode(&event); err == io.EOF {
			break
		} else if err != nil {
			return "missing", fmt.Errorf("invalid Go test JSON: %w", err)
		}
		if event.Action == "output" && event.Test == "" && strings.HasPrefix(event.Output, "ok  \t") && strings.HasSuffix(strings.TrimSpace(event.Output), "(cached)") {
			return "missing", errors.New("Go proof used cached test results; add -count=1")
		}
		if event.Action == "fail" {
			return "fail", nil
		}
		passed = passed || event.Action == "pass" && event.Test != ""
	}
	if !passed {
		return "missing", errors.New("Go proof executed no passing named tests")
	}
	return "pass", nil
}
