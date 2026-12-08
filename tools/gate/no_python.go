package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
)

var (
	pythonShebangRe = regexp.MustCompile(`(?m)^[ \t]*#![^\n]*python`)
	pySuffix        = []byte(".py")
	pythonBytes     = []byte("python")
	shebangBytes    = []byte("#!")
)

func isExtensionless(path string) bool {
	base := filepath.Base(filepath.FromSlash(path))
	trimmed := strings.TrimPrefix(base, ".")
	return !strings.Contains(trimmed, ".")
}

func isExtensionlessBytes(p []byte) bool {
	if i := bytes.LastIndexByte(p, '/'); i >= 0 {
		p = p[i+1:]
	}
	if len(p) > 0 && p[0] == '.' {
		p = p[1:]
	}
	return bytes.IndexByte(p, '.') < 0
}

func noPythonFindings(root string) ([]string, error) {
	var findings []string
	var extless []string
	allOut, err := exec.Command("git", "-C", root, "ls-files", "-z").Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	for rest := allOut; len(rest) > 0; {
		var raw []byte
		if i := bytes.IndexByte(rest, 0); i >= 0 {
			raw = rest[:i]
			rest = rest[i+1:]
		} else {
			raw = rest
			rest = nil
		}
		if len(raw) == 0 {
			continue
		}
		if bytes.HasSuffix(raw, pySuffix) {
			findings = append(findings, fmt.Sprintf("tracked Python file: %s", string(raw)))
			continue
		}
		if isExtensionlessBytes(raw) {
			extless = append(extless, string(raw))
		}
	}
	if len(extless) > 0 {
		workers := min(runtime.GOMAXPROCS(0), 8)
		if workers < 1 {
			workers = 1
		}
		if workers > len(extless) {
			workers = len(extless)
		}
		ch := make(chan string, len(extless))
		for _, p := range extless {
			ch <- p
		}
		close(ch)

		var mu sync.Mutex
		var firstErr error
		var wg sync.WaitGroup
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				var local []string
				for p := range ch {
					abs := filepath.Join(root, filepath.FromSlash(p))
					info, err := os.Lstat(abs)
					if err != nil || !info.Mode().IsRegular() {
						continue
					}
					data, err := os.ReadFile(abs)
					if err != nil {
						mu.Lock()
						if firstErr == nil {
							firstErr = err
						}
						mu.Unlock()
						return
					}
					if bytes.Contains(data, pythonBytes) && bytes.Contains(data, shebangBytes) && pythonShebangRe.Match(data) {
						local = append(local, fmt.Sprintf("extensionless Python shebang: %s", p))
					}
				}
				if len(local) > 0 {
					mu.Lock()
					findings = append(findings, local...)
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		if firstErr != nil {
			return nil, firstErr
		}
	}
	sort.Strings(findings)
	return findings, nil
}

func cmdNoPython(args []string) int {
	root, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "no-python: could not judge: %v\n", err)
		return 4
	}
	findings, err := noPythonFindings(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "no-python: could not judge: %v\n", err)
		return 4
	}
	for _, f := range findings {
		fmt.Printf("no-python: %s\n", f)
	}
	if len(findings) > 0 {
		return 1
	}
	return 0
}
