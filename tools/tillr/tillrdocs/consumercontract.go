package tillrdocs

import (
	"bytes"
	"context"
	"fmt"
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ConsumerContractRelPath is the repo-relative path to the published consumer contract.
const ConsumerContractRelPath = "docs/reference/tillr-consumer-contract.md"

var (
	changesHeadingRe = regexp.MustCompile(`(?m)^## Changes\s*$`)
	dateTokenRe      = regexp.MustCompile(`\b(\d{4}-\d{2}-\d{2})\b`)
	recordKindSpanRe = regexp.MustCompile("`((?:store|item|run|view|drain|gate|land|decision|mail|watch)\\.[a-z][a-z0-9.-]*)`")
	flagSpanRe       = regexp.MustCompile("`--([a-z][a-z0-9-]*)`")
)

// ConsumerContractChangesSection returns the body of `## Changes` up to the next `## ` heading.
func ConsumerContractChangesSection(doc string) (string, bool) {
	loc := changesHeadingRe.FindStringIndex(doc)
	if loc == nil {
		return "", false
	}
	rest := doc[loc[1]:]
	if next := strings.Index(rest, "\n## "); next >= 0 {
		rest = rest[:next]
	}
	return rest, true
}

// ConsumerContractChangesErrors checks that `## Changes` exists and has at least one dated YYYY-MM-DD list entry.
func ConsumerContractChangesErrors(doc string) []string {
	body, ok := ConsumerContractChangesSection(doc)
	if !ok {
		return []string{fmt.Sprintf("%s has no `## Changes` section", ConsumerContractRelPath)}
	}
	for _, line := range splitLines(body) {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "- ") && !strings.HasPrefix(trimmed, "* ") {
			continue
		}
		for _, m := range dateTokenRe.FindAllStringSubmatch(trimmed, -1) {
			if _, err := time.Parse("2006-01-02", m[1]); err == nil {
				return nil
			}
		}
	}
	return []string{fmt.Sprintf("%s `## Changes` section lacks a dated `YYYY-MM-DD` entry", ConsumerContractRelPath)}
}

// ConsumerContractRecordKinds returns every backticked record-kind constant named in doc, in appearance order.
func ConsumerContractRecordKinds(doc string) []string {
	seen := make(map[string]bool)
	var kinds []string
	for _, m := range recordKindSpanRe.FindAllStringSubmatch(doc, -1) {
		k := m[1]
		if !seen[k] {
			seen[k] = true
			kinds = append(kinds, k)
		}
	}
	return kinds
}

// ConsumerContractFlags returns every backticked `--<flag>` named in doc (outside `## Changes`), in appearance order.
func ConsumerContractFlags(doc string) []string {
	body := doc
	if loc := changesHeadingRe.FindStringIndex(doc); loc != nil {
		body = doc[:loc[0]]
	}
	seen := make(map[string]bool)
	var flags []string
	for _, m := range flagSpanRe.FindAllStringSubmatch(body, -1) {
		f := m[1]
		if f == "help" {
			continue
		}
		if !seen[f] {
			seen[f] = true
			flags = append(flags, f)
		}
	}
	return flags
}

// CodebaseRecordKinds scans non-test Go files under tools/tillr* for string literals.
func CodebaseRecordKinds(root string) (map[string]bool, error) {
	toolsDir := filepath.Join(root, "tools")
	entries, err := os.ReadDir(toolsDir)
	if err != nil {
		return nil, err
	}
	found := make(map[string]bool)
	fset := token.NewFileSet()
	for _, ent := range entries {
		if !ent.IsDir() || !strings.HasPrefix(ent.Name(), "tillr") {
			continue
		}
		modDir := filepath.Join(toolsDir, ent.Name())
		err := filepath.WalkDir(modDir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if d.Name() == "testdata" || d.Name() == "node_modules" || strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			name := d.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			file := fset.AddFile(path, fset.Base(), len(src))
			var s scanner.Scanner
			s.Init(file, src, nil, 0)
			for {
				_, tok, lit := s.Scan()
				if tok == token.EOF {
					break
				}
				if tok == token.STRING {
					if unquoted, err := strconv.Unquote(lit); err == nil && strings.Contains(unquoted, ".") {
						found[unquoted] = true
					}
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return found, nil
}

// ConsumerContractRecordKindErrors checks that every record-kind constant named in doc exists in known.
func ConsumerContractRecordKindErrors(doc string, known map[string]bool) []string {
	kinds := ConsumerContractRecordKinds(doc)
	if len(kinds) == 0 {
		return []string{fmt.Sprintf("%s names no record-kind constants", ConsumerContractRelPath)}
	}
	var errs []string
	for _, k := range kinds {
		if !known[k] {
			errs = append(errs, fmt.Sprintf("%s names record kind %q, which is absent from the codebase", ConsumerContractRelPath, k))
		}
	}
	return errs
}

// ConsumerContractHelpErrors checks that every CLI face and flag named in docPath appears on `--help`.
func ConsumerContractHelpErrors(binDir, root, docPath string) error {
	docBytes, err := os.ReadFile(docPath)
	if err != nil {
		return fmt.Errorf("missing consumer contract %s: %w", relPath(root, docPath), err)
	}
	docText := string(docBytes)

	invs, err := Invocations(root, docPath)
	if err != nil {
		return err
	}
	if len(invs) == 0 {
		return fmt.Errorf("%s names no CLI faces", relPath(root, docPath))
	}

	var ordered [][]string
	seen := make(map[string]bool)
	for _, argv := range invs {
		key := strings.Join(argv, "\x00")
		if seen[key] {
			continue
		}
		seen[key] = true
		ordered = append(ordered, argv)
	}

	env := scrubHelpEnv(binDir)
	type helpRes struct {
		exitCode int
		stdout   string
		stderr   string
	}
	results := make([]helpRes, len(ordered))
	sem := make(chan struct{}, min(16, len(ordered)))
	var wg sync.WaitGroup
	for i, argv := range ordered {
		wg.Add(1)
		go func(idx int, a []string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			args := make([]string, 0, len(a))
			args = append(args, a[1:]...)
			args = append(args, "--help")
			ctx, cancel := context.WithTimeout(context.Background(), HelpTimeout)
			defer cancel()
			cmd := exec.CommandContext(ctx, filepath.Join(binDir, a[0]), args...)
			cmd.Dir = binDir
			cmd.Env = env
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			runErr := cmd.Run()
			code := 0
			if runErr != nil {
				if exitErr, ok := runErr.(*exec.ExitError); ok {
					code = exitErr.ExitCode()
				} else {
					code = -1
				}
			}
			results[idx] = helpRes{
				exitCode: code,
				stdout:   stdout.String(),
				stderr:   stderr.String(),
			}
		}(i, argv)
	}
	wg.Wait()

	var combinedHelp strings.Builder
	rel := relPath(root, docPath)
	for i, res := range results {
		argv := ordered[i]
		face := argv[len(argv)-1]
		if res.exitCode != 0 {
			return fmt.Errorf("%s documents `%s`, which does not answer `--help`: exit %d\nstderr: %s",
				rel, strings.Join(argv, " "), res.exitCode, strings.TrimSpace(res.stderr))
		}
		if !strings.Contains(res.stdout, face) {
			return fmt.Errorf("%s documents `%s`, whose `--help` does not name the face:\n%s",
				rel, strings.Join(argv, " "), strings.TrimSpace(res.stdout))
		}
		combinedHelp.WriteString(res.stdout)
		combinedHelp.WriteByte('\n')
		combinedHelp.WriteString(res.stderr)
		combinedHelp.WriteByte('\n')
	}

	flags := ConsumerContractFlags(docText)
	if len(flags) == 0 {
		return fmt.Errorf("%s names no CLI flags", rel)
	}
	helpText := combinedHelp.String()
	for _, f := range flags {
		re := regexp.MustCompile(`(?m)(?:^|\s)-{1,2}` + regexp.QuoteMeta(f) + `(?:\s|$|=|,)`)
		if !re.MatchString(helpText) {
			return fmt.Errorf("%s names flag `--%s`, which does not appear on `--help` of any documented face", rel, f)
		}
	}
	return nil
}

// CheckConsumerContractStatic checks `## Changes` and record-kind constants in the consumer contract.
func CheckConsumerContractStatic(root string) (string, error) {
	docPath := filepath.Join(root, ConsumerContractRelPath)
	txt, err := textOf(root, docPath)
	if err != nil {
		return "", err
	}
	if errs := ConsumerContractChangesErrors(txt); len(errs) > 0 {
		return "", fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	known, err := CodebaseRecordKinds(root)
	if err != nil {
		return "", err
	}
	if errs := ConsumerContractRecordKindErrors(txt, known); len(errs) > 0 {
		return "", fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	return fmt.Sprintf("%s names %d valid record kinds and has a dated Changes feed", ConsumerContractRelPath, len(ConsumerContractRecordKinds(txt))), nil
}
