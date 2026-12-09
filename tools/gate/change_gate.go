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
	"regexp"
	"strings"

	"github.com/mschulkind-oss/tillr/checkresult"
)

type changeGateOptions struct {
	dir       string
	env       []string
	stdout    io.Writer
	stderr    io.Writer
	goVersion string
	runRunner func(runner string, args []string, dir string, env []string) (int, []byte, error)
}

const treeOverrun = "keep"

var gateHandoffs = map[string]bool{
	"TILLR_ORDINARY_GATE_TIMING": true,
	"TILLR_FAST_TREE_TIMING":     true,
	"TILLR_GATE_SPANS_OUT":       true,
	"TILLR_FAST_VERDICT_OUT":     true,
}

var scopeToChangeHelpRe = regexp.MustCompile(`(?m)^[ \t]*--?scope-to-change(?:[ \t]|$)`)

func checkEnvironmentFrom(baseEnv []string) []string {
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	var env []string
	for _, e := range baseEnv {
		k, _, ok := strings.Cut(e, "=")
		if ok && gateHandoffs[k] {
			continue
		}
		env = append(env, e)
	}
	return env
}

func checkEnvironment() []string {
	return checkEnvironmentFrom(nil)
}

func supportsChangeScopeWith(opts changeGateOptions, runner string) bool {
	env := checkEnvironmentFrom(opts.env)
	var combined string
	if opts.runRunner != nil {
		_, out, _ := opts.runRunner(runner, []string{"checks", "--help"}, opts.dir, env)
		combined = string(out)
	} else {
		cmd := exec.Command(runner, "checks", "--help")
		if opts.dir != "" {
			cmd.Dir = opts.dir
		}
		cmd.Env = env
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		_ = cmd.Run()
		combined = stdout.String() + "\n" + stderr.String()
	}
	return scopeToChangeHelpRe.MatchString(combined)
}

func goBuildNeededIn(dir, base, head string) bool {
	path := filepath.Join("tools", "gate", "checks", "go-build-tree.json")
	if dir != "" {
		path = filepath.Join(dir, path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return true
	}
	var decl struct {
		Reads []string `json:"reads"`
	}
	if json.Unmarshal(raw, &decl) != nil || len(decl.Reads) == 0 {
		return true
	}
	reads := make([]string, 0, len(decl.Reads))
	for _, r := range decl.Reads {
		if r == "" {
			return true
		}
		reads = append(reads, filepath.ToSlash(filepath.Clean(r)))
	}
	cmd := exec.Command("git", "diff", "--name-only", "--no-renames", "-z", base, head, "--")
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.Output()
	if err != nil {
		return true
	}
	for _, p := range strings.Split(string(out), "\x00") {
		if p == "" {
			continue
		}
		for _, r := range reads {
			if r == "." || p == r || strings.HasPrefix(p, r+"/") {
				return true
			}
		}
	}
	return false
}

func warmTrimmedGoCache() {
	warmTrimmedGoCacheWith(changeGateOptions{stderr: os.Stderr})
}

func warmTrimmedGoCacheWith(opts changeGateOptions) {
	stderrW := opts.stderr
	if stderrW == nil {
		stderrW = os.Stderr
	}
	version := opts.goVersion
	if version == "" {
		verOut, err := exec.Command("go", "env", "GOVERSION").Output()
		if err != nil {
			return
		}
		version = strings.TrimSpace(string(verOut))
	}
	if version == "" {
		return
	}
	commonCmd := exec.Command("git", "rev-parse", "--path-format=absolute", "--git-common-dir")
	if opts.dir != "" {
		commonCmd.Dir = opts.dir
	}
	commonOut, err := commonCmd.Output()
	if err != nil {
		return
	}
	common := strings.TrimSpace(string(commonOut))
	marker := filepath.Join(common, "tillr-gate", "go-build-warm-"+version)
	if _, err := os.Stat(marker); err == nil {
		return
	}
	fmt.Fprintf(stderrW, "change-gate: warming the trimmed Go build cache for %s, once, outside the fast tier's ceilings\n", version)
	gatePath := filepath.Join("tools", "gate", "repo-gate")
	if opts.dir != "" {
		gatePath = filepath.Join(opts.dir, gatePath)
	}
	cmd := exec.Command(gatePath, "go-build-tree")
	if opts.dir != "" {
		cmd.Dir = opts.dir
	}
	cmd.Stdout = stderrW
	cmd.Stderr = stderrW
	cmd.Env = checkEnvironmentFrom(opts.env)
	warmErr := cmd.Run()
	code := 0
	if warmErr != nil {
		if ee, ok := warmErr.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			code = 4
		}
	}
	ans := checkresult.Classify(checkresult.Observation{
		Check:    "go-build",
		Source:   checkresult.JudgingProgram,
		ExitCode: &code,
	})
	if ans.Outcome == checkresult.Pass || ans.Outcome == checkresult.Fail {
		if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
			fmt.Fprintf(stderrW, "change-gate: could not record the warm cache (%v); the next gate warms again\n", err)
			return
		}
		if err := os.WriteFile(marker, []byte(version+"\n"), 0o644); err != nil {
			fmt.Fprintf(stderrW, "change-gate: could not record the warm cache (%v); the next gate warms again\n", err)
		}
	}
}

func cmdChangeGate(args []string) int {
	return runChangeGate(args, changeGateOptions{stdout: os.Stdout, stderr: os.Stderr})
}

func runChangeGate(args []string, opts changeGateOptions) int {
	stdoutW := opts.stdout
	if stdoutW == nil {
		stdoutW = os.Stdout
	}
	stderrW := opts.stderr
	if stderrW == nil {
		stderrW = os.Stderr
	}
	fs := flag.NewFlagSet("change-gate", flag.ContinueOnError)
	fs.SetOutput(stderrW)
	base := fs.String("base", "", "base commit")
	head := fs.String("head", "", "head commit")
	runner := fs.String("runner", "tillr-gate", "gate runner binary")
	logs := fs.String("logs", "", "logs directory")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *base == "" || *head == "" || *logs == "" {
		fmt.Fprintln(stderrW, "change-gate: could not judge: --base, --head, and --logs are required")
		return 2
	}

	failJudge := func(err error) int {
		fmt.Fprintf(stderrW, "change-gate: could not judge: %v\n", err)
		return 4
	}

	revCmd := exec.Command("git", "rev-parse", "HEAD", *head+"^{commit}")
	if opts.dir != "" {
		revCmd.Dir = opts.dir
	}
	revOut, err := revCmd.Output()
	if err != nil {
		return failJudge(err)
	}
	revLines := strings.Split(strings.TrimSpace(string(revOut)), "\n")
	if len(revLines) != 2 || revLines[0] != revLines[1] {
		return failJudge(errors.New("--head is not checked out"))
	}

	scoped := supportsChangeScopeWith(opts, *runner)
	if !scoped || goBuildNeededIn(opts.dir, *base, *head) {
		warmTrimmedGoCacheWith(opts)
	}

	checksArgs := []string{"checks", "--fast-tree"}
	if scoped {
		checksArgs = append(checksArgs, "--scope-to-change")
	}
	checksArgs = append(checksArgs,
		"--base", *base,
		"--head", *head,
		"--tree-overrun", treeOverrun,
		"--worktree", ".",
		"--checks", filepath.Join("tools", "gate", "checks"),
		"--logs", *logs,
	)

	getEnv := func(key string) string {
		if opts.env != nil {
			prefix := key + "="
			for i := len(opts.env) - 1; i >= 0; i-- {
				if strings.HasPrefix(opts.env[i], prefix) {
					return opts.env[i][len(prefix):]
				}
			}
			return ""
		}
		return os.Getenv(key)
	}
	verdictPath := getEnv("TILLR_FAST_VERDICT_OUT")
	measureLanding := getEnv("TILLR_ORDINARY_GATE_TIMING") == "1" && verdictPath != "" && getEnv("TILLR_GATE_SPANS_OUT") != ""
	timingVal := ""
	if measureLanding {
		timingVal = "1"
	}
	env := append(checkEnvironmentFrom(opts.env), "TILLR_FAST_TREE_TIMING="+timingVal)

	var outBytes []byte
	code := 0
	if opts.runRunner != nil {
		var runErr error
		code, outBytes, runErr = opts.runRunner(*runner, checksArgs, opts.dir, env)
		if runErr != nil && code == 0 {
			return failJudge(runErr)
		}
	} else {
		cmd := exec.Command(*runner, checksArgs...)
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
				return failJudge(runErr)
			}
		}
		outBytes = stdout.Bytes()
	}

	if verdictPath != "" {
		if err := os.WriteFile(verdictPath, outBytes, 0o644); err != nil {
			return failJudge(err)
		}
	}
	if _, err := stdoutW.Write(outBytes); err != nil {
		return failJudge(err)
	}
	return code
}
