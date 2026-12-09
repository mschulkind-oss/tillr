package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
)

const deliveredPrefix = "yolo-packs/tillr/files/local/share/tillr/"

var scratchExceptions = []struct {
	allowed string
	marker  string
}{
	{"docs/reference/tillr-distribution.md", "$YOLO_DURABLE_DIR/bin"},
	{"tools/tillr-view/README.md", "tillr-observatory/<key>/`, where `<key>`"},
	{"tools/tillr-view/README.md", "`<checkout>/.yolo/durable/tillr-observatory/logs/<hostname>-<port>/` and prints it at"},
}

func excusedAs(path string) string {
	if !strings.HasPrefix(path, deliveredPrefix) {
		return path
	}
	rest := path[len(deliveredPrefix):]
	if strings.HasPrefix(rest, "docs/") {
		return rest
	}
	return "tools/" + rest
}

func splitScratchLines(text string) []string {
	if text == "" {
		return nil
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func scanScratchFile(root, path string, dotBytes, envBytes []byte) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(root, path))
	if err != nil {
		return nil, err
	}
	if !bytes.Contains(data, dotBytes) && !bytes.Contains(data, envBytes) {
		return nil, nil
	}
	var findings []string
	inFence := false
	excused := excusedAs(path)
	for i, line := range splitScratchLines(string(data)) {
		number := i + 1
		trimmedLeft := strings.TrimLeft(line, " \t\v\f\r")
		if strings.HasPrefix(trimmedLeft, "```") || strings.HasPrefix(trimmedLeft, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if !strings.Contains(line, ".yolo/durable") && !strings.Contains(line, "YOLO_DURABLE_DIR") {
			continue
		}
		allowedHit := false
		for _, ex := range scratchExceptions {
			if excused == ex.allowed && strings.Contains(line, ex.marker) {
				allowedHit = true
				break
			}
		}
		if allowedHit {
			continue
		}
		findings = append(findings, fmt.Sprintf("%s:%d: %s", path, number, strings.TrimSpace(line)))
	}
	return findings, nil
}

func scratchCitations(root string) ([]string, error) {
	cmd := exec.Command("git", "-C", root, "ls-files", "-z", "--", "*.md")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("git ls-files scratch: %w: %s", err, msg)
		}
		return nil, fmt.Errorf("git ls-files scratch: %w", err)
	}
	rawPaths := bytes.Split(stdout.Bytes(), []byte{0})
	paths := make([]string, 0, len(rawPaths))
	for _, rawPath := range rawPaths {
		if len(rawPath) > 0 {
			paths = append(paths, string(rawPath))
		}
	}
	if len(paths) == 0 {
		return nil, nil
	}

	dotBytes := []byte(".yolo/durable")
	envBytes := []byte("YOLO_DURABLE_DIR")
	results := make([][]string, len(paths))
	errs := make([]error, len(paths))

	workers := runtime.GOMAXPROCS(0)
	if workers < 4 {
		workers = 4
	}
	if workers > 16 {
		workers = 16
	}
	if workers > len(paths) {
		workers = len(paths)
	}

	var next atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for {
				idx := int(next.Add(1) - 1)
				if idx >= len(paths) {
					return
				}
				results[idx], errs[idx] = scanScratchFile(root, paths[idx], dotBytes, envBytes)
			}
		}()
	}
	wg.Wait()

	var findings []string
	for i := range paths {
		if errs[i] != nil {
			return nil, errs[i]
		}
		if len(results[i]) > 0 {
			findings = append(findings, results[i]...)
		}
	}
	return findings, nil
}

func cmdScratch(args []string) int {
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "scratch: could not judge: %v\n", err)
		return 4
	}
	findings, err := scratchCitations(cwd)
	if err != nil {
		fmt.Fprintf(os.Stderr, "scratch: could not judge: %v\n", err)
		return 4
	}
	if len(findings) > 0 {
		fmt.Println(strings.Join(findings, "\n"))
		return 1
	}
	return 0
}
