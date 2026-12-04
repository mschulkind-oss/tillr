package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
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

// shSyntaxFindings judges every tracked POSIX sh script under root. dash -n is
// run on each script when dash is installed; the static `$((` rule always runs.
func shSyntaxFindings(root string) ([]string, error) {
	out, err := exec.Command("git", "-C", root, "ls-files", "-z").Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	dash, _ := exec.LookPath("dash")
	var findings []string
	for _, raw := range bytes.Split(out, []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		p := string(raw)
		abs := filepath.Join(root, filepath.FromSlash(p))
		info, err := os.Lstat(abs)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		// Only a header is read for files that cannot qualify by name.
		head, err := readHead(abs, 256)
		if err != nil {
			return nil, err
		}
		if !isPOSIXShScript(p, head) {
			continue
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			return nil, err
		}
		for _, l := range ambiguousArithmetic(string(data)) {
			findings = append(findings, fmt.Sprintf("sh-syntax: %s:%d: `$((` is not arithmetic; write `$( (cmd) 2>&1 )` or `$({ cmd; } 2>&1)`", p, l))
		}
		if dash != "" {
			if o, err := exec.Command(dash, "-n", abs).CombinedOutput(); err != nil {
				findings = append(findings, fmt.Sprintf("sh-syntax: %s: dash -n: %s", p, strings.TrimSpace(string(o))))
			}
		}
	}
	sort.Strings(findings)
	return findings, nil
}

func readHead(path string, n int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, n)
	m, err := io.ReadFull(f, buf)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		err = nil
	}
	return buf[:m], err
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
