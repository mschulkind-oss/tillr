package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type doneOptions struct {
	dir       string
	env       []string
	stdout    io.Writer
	stderr    io.Writer
	runRunner func(runner string, args []string, dir string, env []string) (int, []byte, error)
	runGit    func(dir string, env []string, args ...string) (string, error)
}

func doneGit(args ...string) (string, error) {
	return doneGitIn("", nil, args...)
}

func doneGitIn(dir string, env []string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if env != nil {
		cmd.Env = env
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = "git " + strings.Join(args, " ") + " failed"
		}
		return "", errors.New(msg)
	}
	return strings.TrimSpace(stdout.String()), nil
}

func doneDefaultBase() (string, string, error) {
	return doneDefaultBaseIn("", nil)
}

func doneDefaultBaseIn(dir string, env []string) (string, string, error) {
	for _, candidate := range []string{"refs/tillr/green", "@{upstream}"} {
		shaCmd := exec.Command("git", "rev-parse", "--verify", "--quiet", candidate+"^{commit}")
		if dir != "" {
			shaCmd.Dir = dir
		}
		if env != nil {
			shaCmd.Env = env
		}
		shaOut, err := shaCmd.Output()
		if err == nil {
			sha := strings.TrimSpace(string(shaOut))
			ancCmd := exec.Command("git", "merge-base", "--is-ancestor", sha, "HEAD")
			if dir != "" {
				ancCmd.Dir = dir
			}
			if env != nil {
				ancCmd.Env = env
			}
			if ancCmd.Run() == nil {
				return sha, candidate, nil
			}
		}
	}
	parentCmd := exec.Command("git", "rev-parse", "--verify", "--quiet", "HEAD^")
	if dir != "" {
		parentCmd.Dir = dir
	}
	if env != nil {
		parentCmd.Env = env
	}
	parentOut, err := parentCmd.Output()
	if err == nil {
		return strings.TrimSpace(string(parentOut)), "HEAD's first parent", nil
	}
	sha, err := doneGitIn(dir, env, "rev-parse", "HEAD")
	if err != nil {
		return "", "", err
	}
	return sha, "HEAD (a root commit)", nil
}

func doneBuildRunner(common string) (string, error) {
	target := filepath.Join(common, "tillr-gate", "bin", "tillr-gate")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", err
	}
	cmd := exec.Command("go", "build", "-o", target, ".")
	cmd.Dir = filepath.Join("tools", "tillr-gate")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return "", errors.New("tillr-gate did not build")
	}
	return target, nil
}

func doneJudgeWith(opts doneOptions, runner, title string, flags []string, base, head, logs string) int {
	stdoutW := opts.stdout
	if stdoutW == nil {
		stdoutW = os.Stdout
	}
	stderrW := opts.stderr
	if stderrW == nil {
		stderrW = os.Stderr
	}
	fmt.Fprintf(stdoutW, "done: %s\n", title)
	args := append([]string{"checks"}, flags...)
	args = append(args,
		"--base", base,
		"--head", head,
		"--worktree", ".",
		"--checks", filepath.Join("tools", "gate", "checks"),
		"--logs", logs,
	)
	absRunner, err := filepath.Abs(runner)
	if err != nil {
		absRunner = runner
	}
	runnerDir := filepath.Dir(absRunner)
	baseEnv := opts.env
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	var env []string
	hasPath := false
	for _, e := range baseEnv {
		if strings.HasPrefix(e, "PATH=") {
			env = append(env, "PATH="+runnerDir+string(os.PathListSeparator)+e[len("PATH="):])
			hasPath = true
		} else {
			env = append(env, e)
		}
	}
	if !hasPath {
		env = append(env, "PATH="+runnerDir)
	}

	var rawOut []byte
	code := 0
	if opts.runRunner != nil {
		var runErr error
		code, rawOut, runErr = opts.runRunner(runner, args, opts.dir, env)
		if runErr != nil && code == 0 {
			code = 4
		}
	} else {
		cmd := exec.Command(runner, args...)
		if opts.dir != "" {
			cmd.Dir = opts.dir
		}
		var stdout bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = stderrW
		cmd.Env = env
		runErr := cmd.Run()
		if runErr != nil {
			if ee, ok := runErr.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				code = 4
			}
		}
		rawOut = stdout.Bytes()
	}

	var envelope struct {
		Payload struct {
			Checks []struct {
				CheckID string `json:"check_id"`
				Result  string `json:"result"`
				LogRef  string `json:"log_ref"`
				LogPath string `json:"log_path"`
			} `json:"checks"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(rawOut, &envelope); err != nil {
		fmt.Fprintf(stdoutW, "done: %s: could not judge: the gate printed no verdict (exit %d)\n", title, code)
		return 4
	}
	failed := 0
	for _, check := range envelope.Payload.Checks {
		result := check.Result
		passed := result == "pass" || strings.HasPrefix(result, "skipped") || strings.HasPrefix(result, "remembered")
		note := ""
		if !passed {
			failed++
			logLoc := check.LogRef
			if logLoc == "" {
				logLoc = check.LogPath
			}
			if logLoc == "" {
				logLoc = "none"
			}
			note = "  log: " + logLoc
		}
		label := "ok  "
		if !passed {
			label = "FAIL"
		}
		fmt.Fprintf(stdoutW, "  %s %s: %s%s\n", label, check.CheckID, result, note)
	}
	if code != 0 && code != 1 {
		fmt.Fprintf(stdoutW, "done: %s: could not judge (exit %d)\n", title, code)
		return 4
	}
	if failed > 0 || code != 0 {
		return 1
	}
	return 0
}

func cmdDone(args []string) int {
	return runDone(args, doneOptions{stdout: os.Stdout, stderr: os.Stderr})
}

func runDone(args []string, opts doneOptions) int {
	stdoutW := opts.stdout
	if stdoutW == nil {
		stdoutW = os.Stdout
	}
	stderrW := opts.stderr
	if stderrW == nil {
		stderrW = os.Stderr
	}
	fs := flag.NewFlagSet("done", flag.ContinueOnError)
	fs.SetOutput(stderrW)
	since := fs.String("since", "", "judge the change checks over BASE..HEAD")
	fast := fs.Bool("fast", false, "run the first pass only")
	only := fs.String("only", "", "run exactly this heavy check")
	runnerFlag := fs.String("runner", "", "use this tillr-gate instead of building one")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	failJudge := func(err error) int {
		fmt.Fprintf(stderrW, "done: could not judge: %v\n", err)
		return 4
	}

	gitIn := doneGitIn
	if opts.runGit != nil {
		gitIn = opts.runGit
	}

	revOut, err := gitIn(opts.dir, opts.env, "rev-parse", "--show-toplevel", "--path-format=absolute", "--git-common-dir", "HEAD")
	if err != nil {
		return failJudge(err)
	}
	revLines := strings.Split(strings.TrimSpace(revOut), "\n")
	if len(revLines) != 3 {
		return failJudge(fmt.Errorf("unexpected git rev-parse output: %q", revOut))
	}
	top, common, head := revLines[0], revLines[1], revLines[2]
	workDir := opts.dir
	if opts.dir == "" {
		if err := os.Chdir(top); err != nil {
			return failJudge(err)
		}
	} else {
		workDir = top
	}
	opts.dir = workDir
	st, err := gitIn(workDir, opts.env, "status", "--porcelain")
	if err != nil {
		return failJudge(err)
	}
	if st != "" {
		return failJudge(errors.New("the working tree has uncommitted changes; the checks judge HEAD, so commit first"))
	}

	var base, source string
	if *since != "" {
		base, err = gitIn(workDir, opts.env, "rev-parse", "--verify", *since+"^{commit}")
		if err != nil {
			return failJudge(err)
		}
		source = "--since"
	} else if opts.runGit != nil {
		base, source = "0000000000000000000000000000000000000001", "HEAD's first parent"
	} else {
		base, source, err = doneDefaultBaseIn(workDir, opts.env)
		if err != nil {
			return failJudge(err)
		}
	}

	logs := filepath.Join(common, "tillr-gate", "done-logs", head)
	runner := *runnerFlag
	if runner == "" {
		runner, err = doneBuildRunner(common)
		if err != nil {
			return failJudge(err)
		}
	}

	worst := 0
	if *only == "" {
		title := fmt.Sprintf("change and fast checks over %s..%s (base: %s)", base[:min(12, len(base))], head[:min(12, len(head))], source)
		worst = doneJudgeWith(opts, runner, title, []string{"--fast-tree"}, base, head, filepath.Join(logs, "fast"))
	}
	if !*fast && worst != 4 {
		flags := []string{"--heavy-tree"}
		if *only != "" {
			flags = append(flags, "--only", *only)
		}
		title := fmt.Sprintf("heavy checks on %s", head[:min(12, len(head))])
		r := doneJudgeWith(opts, runner, title, flags, head, head, filepath.Join(logs, "heavy"))
		if r > worst {
			worst = r
		}
	}
	verdictLabel := "COULD NOT JUDGE"
	if worst == 0 {
		verdictLabel = "PASSED"
	} else if worst == 1 {
		verdictLabel = "FAILED"
	}
	fmt.Fprintf(stdoutW, "done: %s\n", verdictLabel)
	return worst
}
