package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func isAncestorCommit(sha, head string) bool {
	return exec.Command("git", "merge-base", "--is-ancestor", sha, head).Run() == nil
}

func fastChecksDefaultBase(top, head string) (string, string, error) {
	if envBase := strings.TrimSpace(os.Getenv("TILLR_GOAL_BASE")); envBase != "" {
		if sha, err := doneGit("rev-parse", "--verify", "--quiet", envBase+"^{commit}"); err == nil && isAncestorCommit(sha, head) {
			return sha, "TILLR_GOAL_BASE", nil
		}
	}
	laneBasePath := filepath.Join(filepath.Dir(top), "base_sha")
	if raw, err := os.ReadFile(laneBasePath); err == nil {
		if fileBase := strings.TrimSpace(string(raw)); fileBase != "" {
			if sha, err := doneGit("rev-parse", "--verify", "--quiet", fileBase+"^{commit}"); err == nil && isAncestorCommit(sha, head) {
				return sha, "../base_sha", nil
			}
		}
	}
	return doneDefaultBase()
}

func cmdFastChecks(args []string) int {
	fs := flag.NewFlagSet("fast-checks", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	since := fs.String("since", "", "judge the change checks over BASE..HEAD")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	failJudge := func(err error) int {
		fmt.Fprintf(os.Stderr, "fast-checks: could not judge: %v\n", err)
		return 4
	}

	top, err := doneGit("rev-parse", "--show-toplevel")
	if err != nil {
		return failJudge(err)
	}
	if err := os.Chdir(top); err != nil {
		return failJudge(err)
	}
	st, err := doneGit("status", "--porcelain")
	if err != nil {
		return failJudge(err)
	}
	if st != "" {
		return failJudge(errors.New("the working tree has uncommitted changes; the checks judge HEAD, so commit first"))
	}
	head, err := doneGit("rev-parse", "HEAD")
	if err != nil {
		return failJudge(err)
	}

	var base, source string
	if *since != "" {
		base, err = doneGit("rev-parse", "--verify", *since+"^{commit}")
		if err != nil {
			return failJudge(err)
		}
		source = "--since"
	} else {
		base, source, err = fastChecksDefaultBase(top, head)
		if err != nil {
			return failJudge(err)
		}
	}

	fmt.Printf("fast-checks: checking %s..%s (base: %s)\n", base[:min(12, len(base))], head[:min(12, len(head))], source)

	worst := 0
	record := func(code int) {
		if code > worst {
			worst = code
		}
	}

	if findings, err := elapsedTimeFindings(top, base, head); err != nil {
		fmt.Printf("  FAIL elapsed-time: could not judge: %v\n", err)
		record(4)
	} else if len(findings) > 0 {
		fmt.Printf("  FAIL elapsed-time\n%s\n", strings.Join(findings, "\n"))
		record(1)
	} else {
		fmt.Println("  ok   elapsed-time")
	}

	if code := runChangeCheck("documents", []string{base, head}); code != 0 {
		fmt.Printf("  FAIL documents (exit %d)\n", code)
		record(code)
	} else {
		fmt.Println("  ok   documents")
	}

	packCmd := exec.Command("go", "run", "-C", "tools/tillr", "./cmd/pack-sync-check")
	packOut, packErr := packCmd.CombinedOutput()
	if packErr != nil {
		code := 1
		if ee, ok := packErr.(*exec.ExitError); ok && ee.ExitCode() > 1 {
			code = ee.ExitCode()
		}
		fmt.Printf("  FAIL pack-sync\n%s", string(packOut))
		if len(packOut) > 0 && !strings.HasSuffix(string(packOut), "\n") {
			fmt.Println()
		}
		record(code)
	} else {
		fmt.Println("  ok   pack-sync")
	}

	if code := cmdFormat([]string{"--check"}); code != 0 {
		fmt.Printf("  FAIL format (exit %d)\n", code)
		record(code)
	} else {
		fmt.Println("  ok   format")
	}

	switch worst {
	case 0:
		fmt.Println("fast-checks: PASSED")
	case 1:
		fmt.Println("fast-checks: FAILED")
	default:
		fmt.Println("fast-checks: COULD NOT JUDGE")
	}
	return worst
}
