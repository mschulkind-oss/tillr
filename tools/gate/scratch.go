package main

import (
	"bytes"
	"encoding/binary"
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

func trackedMarkdownFromIndex(root string) ([]string, bool) {
	dotGit := filepath.Join(root, ".git")
	info, err := os.Stat(dotGit)
	if err != nil {
		return nil, false
	}
	gitDir := dotGit
	if !info.IsDir() {
		raw, err := os.ReadFile(dotGit)
		if err != nil {
			return nil, false
		}
		line := strings.TrimSpace(string(raw))
		if !strings.HasPrefix(line, "gitdir: ") {
			return nil, false
		}
		p := strings.TrimSpace(line[len("gitdir: "):])
		if p == "" {
			return nil, false
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(root, p)
		}
		gitDir = p
	}
	data, err := os.ReadFile(filepath.Join(gitDir, "index"))
	if err != nil || len(data) < 12+20 || string(data[:4]) != "DIRC" {
		return nil, false
	}
	version := binary.BigEndian.Uint32(data[4:8])
	if version != 2 && version != 3 {
		return nil, false
	}
	numEntries := int(binary.BigEndian.Uint32(data[8:12]))
	pos := 12
	var paths []string
	for i := 0; i < numEntries; i++ {
		if pos+62 > len(data) {
			return nil, false
		}
		mode := binary.BigEndian.Uint32(data[pos+24 : pos+28])
		flags := binary.BigEndian.Uint16(data[pos+60 : pos+62])
		if (flags>>12)&0x3 != 0 {
			return nil, false
		}
		entryHeaderLen := 62
		if version == 3 && (flags&0x4000) != 0 {
			if pos+64 > len(data) {
				return nil, false
			}
			extFlags := binary.BigEndian.Uint16(data[pos+62 : pos+64])
			if (extFlags & 0x4000) != 0 {
				return nil, false
			}
			entryHeaderLen = 64
		}
		nameStart := pos + entryHeaderLen
		nameLen := int(flags & 0x0FFF)
		var nameEnd int
		if nameLen < 0x0FFF {
			nameEnd = nameStart + nameLen
			if nameEnd >= len(data) {
				return nil, false
			}
		} else {
			rel := bytes.IndexByte(data[nameStart:], 0)
			if rel < 0 {
				return nil, false
			}
			nameLen = rel
			nameEnd = nameStart + rel
		}
		if mode>>12 != 0o16 && nameEnd-nameStart >= 3 && data[nameEnd-3] == '.' && data[nameEnd-2] == 'm' && data[nameEnd-1] == 'd' {
			paths = append(paths, string(data[nameStart:nameEnd]))
		}
		pos += (entryHeaderLen + nameLen + 1 + 7) &^ 7
	}
	for pos+8 <= len(data)-20 {
		sig := string(data[pos : pos+4])
		if sig == "link" || sig == "sdir" {
			return nil, false
		}
		extSize := int(binary.BigEndian.Uint32(data[pos+4 : pos+8]))
		if extSize < 0 || pos+8+extSize > len(data)-20 {
			break
		}
		pos += 8 + extSize
	}
	return paths, true
}

func trackedMarkdownViaGit(root string) ([]string, error) {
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
	return paths, nil
}

func scratchCitations(root string) ([]string, error) {
	paths, ok := trackedMarkdownFromIndex(root)
	if !ok {
		var err error
		paths, err = trackedMarkdownViaGit(root)
		if err != nil {
			return nil, err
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
