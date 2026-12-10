package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// isPOSIXShScript reports whether a tracked file is judged as POSIX sh: its
// first line is a #!/bin/sh or #!/usr/bin/env sh shebang, or it is a .sh file
// under tools/tillr-run/backends/.
func isPOSIXShScript(path string, data []byte) bool {
	if strings.HasPrefix(path, "tools/tillr-run/backends/") && strings.HasSuffix(path, ".sh") {
		return true
	}
	first, _, _ := bytes.Cut(data, []byte("\n"))
	f := strings.Fields(strings.TrimSpace(string(first)))
	if len(f) == 0 || !strings.HasPrefix(f[0], "#!") {
		return false
	}
	switch {
	case f[0] == "#!/bin/sh":
		return true
	case f[0] == "#!/usr/bin/env" && len(f) > 1 && f[1] == "sh":
		return true
	}
	return false
}

// ambiguousArithmetic returns the 1-based lines where `$((` opens something
// that is not arithmetic expansion: dash reads `$((cmd) 2>&1)` as arithmetic and
// fails with "Missing '))'". Arithmetic means the paren opened right after
// `$(` closes immediately followed by `)`.
func ambiguousArithmetic(src string) []int {
	var lines []int
	line := 1
	n := len(src)
	atLineStart := true
	for i := 0; i < n; i++ {
		c := src[i]
		switch {
		case c == '\n':
			line++
			atLineStart = true
			continue
		case c == ' ' || c == '\t':
			continue
		case c == '#' && atLineStart:
			for i < n && src[i] != '\n' {
				i++
			}
			i--
			continue
		case c == '\'':
			// single-quoted text is literal; skip to the closing quote
			for i++; i < n && src[i] != '\''; i++ {
				if src[i] == '\n' {
					line++
				}
			}
		case c == '\\':
			i++
		case c == '$' && strings.HasPrefix(src[i:], "$(("):
			if !arithmeticCloses(src, i+3) {
				lines = append(lines, line)
			}
		}
		atLineStart = false
	}
	return lines
}

// arithmeticCloses scans from just after `$((` (inside the inner paren) and
// reports whether the inner paren closes directly followed by `)`.
func arithmeticCloses(src string, from int) bool {
	depth := 1
	for i := from; i < len(src); i++ {
		switch src[i] {
		case '\\':
			i++
		case '\'':
			for i++; i < len(src) && src[i] != '\''; i++ {
			}
		case '"':
			for i++; i < len(src) && src[i] != '"'; i++ {
				if src[i] == '\\' {
					i++
				}
			}
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i+1 < len(src) && src[i+1] == ')'
			}
		}
	}
	return true // unterminated: left to dash -n
}

// hasKnownNonShExtension reports whether path has an extension that is never
// a POSIX sh script, avoiding unnecessary stat/open syscalls across the repo.
func hasKnownNonShExtension(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".go", ".md", ".json", ".jsonl", ".tsx", ".ts", ".js", ".jsx", ".mjs", ".cjs",
		".txt", ".toml", ".mod", ".sum", ".sm", ".sql", ".html", ".css", ".scss",
		".yml", ".yaml", ".svg", ".png", ".jpg", ".jpeg", ".gif", ".webp", ".ico",
		".woff", ".woff2", ".ttf", ".eot", ".pdf", ".zip", ".tar", ".gz", ".wasm",
		".lock", ".csv", ".tsv", ".xml", ".db", ".sqlite", ".log", ".awk",
		".gitignore", ".gitkeep":
		return true
	}
	return false
}

// shSyntaxFindings judges every tracked POSIX sh script under root. dash -n is
// run on each script when dash is installed; the static `$((` rule always runs.
func shSyntaxFindings(root string) ([]string, error) {
	out, err := exec.Command("git", "-C", root, "ls-files", "-z").Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	dash, _ := exec.LookPath("dash")
	var paths []string
	for _, raw := range bytes.Split(out, []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		p := string(raw)
		if hasKnownNonShExtension(p) {
			continue
		}
		paths = append(paths, p)
	}
	workers := runtime.GOMAXPROCS(0)
	if workers < 1 {
		workers = 1
	}
	if workers > 8 {
		workers = 8
	}
	if len(paths) < workers {
		workers = len(paths)
	}
	if workers == 0 {
		return nil, nil
	}

	var next atomic.Int64
	var stop atomic.Bool
	var mu sync.Mutex
	var findings []string
	var firstErr error
	var dashMu sync.Mutex
	dashPassed := make(map[[32]byte]bool)

	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var localFindings []string
			for !stop.Load() {
				i := int(next.Add(1) - 1)
				if i >= len(paths) {
					break
				}
				p := paths[i]
				abs := filepath.Join(root, filepath.FromSlash(p))
				info, err := os.Lstat(abs)
				if err != nil || !info.Mode().IsRegular() {
					continue
				}
				data, ok, err := readScriptIfPOSIX(p, abs)
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					stop.Store(true)
					return
				}
				if !ok {
					continue
				}
				for _, l := range ambiguousArithmetic(string(data)) {
					localFindings = append(localFindings, fmt.Sprintf("sh-syntax: %s:%d: `$((` is not arithmetic; write `$( (cmd) 2>&1 )` or `$({ cmd; } 2>&1)`", p, l))
				}
				if dash != "" {
					sum := sha256.Sum256(data)
					dashMu.Lock()
					cachedOK := dashPassed[sum]
					dashMu.Unlock()
					if !cachedOK {
						if o, err := exec.Command(dash, "-n", abs).CombinedOutput(); err != nil {
							localFindings = append(localFindings, fmt.Sprintf("sh-syntax: %s: dash -n: %s", p, strings.TrimSpace(string(o))))
						} else {
							dashMu.Lock()
							dashPassed[sum] = true
							dashMu.Unlock()
						}
					}
				}
			}
			if len(localFindings) > 0 {
				mu.Lock()
				findings = append(findings, localFindings...)
				mu.Unlock()
			}
		}()
	}

	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	sort.Strings(findings)
	return findings, nil
}

func readScriptIfPOSIX(rel, abs string) ([]byte, bool, error) {
	if strings.HasPrefix(rel, "tools/tillr-run/backends/") && strings.HasSuffix(rel, ".sh") {
		data, err := os.ReadFile(abs)
		if err != nil {
			return nil, false, err
		}
		return data, true, nil
	}
	f, err := os.Open(abs)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	buf := make([]byte, 256)
	m, err := io.ReadFull(f, buf)
	eof := err == io.EOF || err == io.ErrUnexpectedEOF
	if err != nil && !eof {
		return nil, false, err
	}
	head := buf[:m]
	if !isPOSIXShScript(rel, head) {
		return nil, false, nil
	}
	if eof {
		return head, true, nil
	}
	rest, err := io.ReadAll(f)
	if err != nil {
		return nil, false, err
	}
	data := make([]byte, len(head)+len(rest))
	copy(data, head)
	copy(data[len(head):], rest)
	return data, true, nil
}

func cmdShSyntax(args []string) int {
	root, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "sh-syntax: could not judge: %v\n", err)
		return 4
	}
	findings, err := shSyntaxFindings(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sh-syntax: could not judge: %v\n", err)
		return 4
	}
	for _, f := range findings {
		fmt.Println(f)
	}
	if len(findings) > 0 {
		return 1
	}
	return 0
}
