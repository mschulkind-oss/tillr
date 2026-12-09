package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
)

var miseConfigGoRe = regexp.MustCompile(`(?m)^\s*"?(?:go|golang)"?\s*[=\s]`)

func resolveGofmt() (string, string) {
	pathEnv := os.Getenv("PATH")
	var candidates []string
	for _, entry := range strings.Split(pathEnv, string(os.PathListSeparator)) {
		if entry == "" {
			continue
		}
		cand := filepath.Join(entry, "gofmt")
		info, err := os.Stat(cand)
		if err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			candidates = append(candidates, cand)
		}
	}
	if len(candidates) == 0 {
		return "gofmt", ""
	}
	chosen := candidates[0]
	chosenReal, err := filepath.EvalSymlinks(chosen)
	if err != nil {
		chosenReal = chosen
	}
	if filepath.Base(chosenReal) == "mise" && os.Getenv("MISE_GO_VERSION") == "" {
		var direct string
		for _, c := range candidates {
			r, err := filepath.EvalSymlinks(c)
			if err != nil {
				r = c
			}
			if filepath.Base(r) != "mise" {
				direct = c
				break
			}
		}
		if direct != "" {
			var configs []string
			cur, _ := os.Getwd()
			for cur != "" {
				for _, name := range []string{"mise.toml", "mise.local.toml", ".mise.toml", ".mise.local.toml", ".tool-versions"} {
					configs = append(configs, filepath.Join(cur, name))
				}
				parent := filepath.Dir(cur)
				if parent == cur {
					break
				}
				cur = parent
			}
			if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" && filepath.IsAbs(xdg) {
				configs = append(configs, filepath.Join(xdg, "mise", "config.toml"))
			} else if home := os.Getenv("HOME"); home != "" && filepath.IsAbs(home) {
				configs = append(configs, filepath.Join(home, ".config", "mise", "config.toml"))
			}
			configured := false
			for _, cfg := range configs {
				if data, err := os.ReadFile(cfg); err == nil {
					if miseConfigGoRe.Match(data) {
						configured = true
						break
					}
				}
			}
			if !configured {
				chosen = direct
				chosenReal, err = filepath.EvalSymlinks(chosen)
				if err != nil {
					chosenReal = chosen
				}
			}
		}
	}
	if filepath.Base(chosenReal) == "mise" {
		return chosen, ""
	}
	f, err := os.Open(chosenReal)
	if err != nil {
		return chosen, ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return chosen, ""
	}
	return chosen, hex.EncodeToString(h.Sum(nil))
}

func resolveFormatCacheFile(toolKey string) string {
	if toolKey == "" {
		return ""
	}
	cacheRoot := os.Getenv("JUST_FORMAT_CACHE_DIR")
	if cacheRoot == "" {
		if xdg := os.Getenv("XDG_CACHE_HOME"); xdg != "" && filepath.IsAbs(xdg) {
			cacheRoot = filepath.Join(xdg, "just-format")
		} else if home := os.Getenv("HOME"); home != "" && filepath.IsAbs(home) {
			cacheRoot = filepath.Join(home, ".cache", "just-format")
		}
	}
	if cacheRoot == "" {
		return ""
	}
	return filepath.Join(cacheRoot, toolKey+".bin")
}

func loadCleanDigests(cacheFile string) map[[32]byte]bool {
	if cacheFile == "" {
		return make(map[[32]byte]bool)
	}
	raw, err := os.ReadFile(cacheFile)
	if err != nil {
		return make(map[[32]byte]bool)
	}
	usable := len(raw) - (len(raw) % 32)
	out := make(map[[32]byte]bool, usable/32)
	for i := 0; i < usable; i += 32 {
		var d [32]byte
		copy(d[:], raw[i:i+32])
		out[d] = true
	}
	return out
}

func hasExcludedComponent(path string) bool {
	for len(path) > 0 {
		var comp string
		if i := strings.IndexByte(path, '/'); i >= 0 {
			comp = path[:i]
			path = path[i+1:]
		} else {
			comp = path
			path = ""
		}
		if comp == "vendor" || comp == ".forks" {
			return true
		}
	}
	return false
}

func saveCleanDigests(cacheFile string, clean, liveClean map[[32]byte]bool) {
	if cacheFile == "" {
		return
	}
	merged := make(map[[32]byte]bool, len(liveClean))
	for d := range liveClean {
		merged[d] = true
	}
	if len(merged) < 65536 {
		for d := range clean {
			merged[d] = true
			if len(merged) >= 65536 {
				break
			}
		}
	}
	sorted := make([][32]byte, 0, len(merged))
	for d := range merged {
		sorted = append(sorted, d)
	}
	sort.Slice(sorted, func(i, j int) bool {
		return bytes.Compare(sorted[i][:], sorted[j][:]) < 0
	})
	var buf bytes.Buffer
	buf.Grow(len(sorted) * 32)
	for _, d := range sorted {
		buf.Write(d[:])
	}
	if err := os.MkdirAll(filepath.Dir(cacheFile), 0o755); err != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(cacheFile), ".gofmt-*")
	if err != nil {
		return
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	if err := os.Rename(tmpPath, cacheFile); err != nil {
		return
	}
	cleanup = false
}

func isSymlink(path string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return true
	}
	return info.Mode()&os.ModeSymlink != 0
}

func gofmtEnv() []string {
	n := runtime.NumCPU()
	if n <= 0 {
		n = 4
	}
	if n > 12 {
		n = 12
	}
	return gofmtEnvWithProcs(n)
}

func gofmtEnvWithProcs(defaultProcs int) []string {
	return gofmtEnvFrom(os.Environ(), defaultProcs)
}

func gofmtEnvFrom(env []string, defaultProcs int) []string {
	out := make([]string, 0, len(env)+3)
	hasMem := false
	hasProcs := false
	for _, e := range env {
		k, _, ok := strings.Cut(e, "=")
		if !ok {
			continue
		}
		if k == "GOGC" {
			continue
		}
		if k == "GOMEMLIMIT" {
			hasMem = true
		}
		if k == "GOMAXPROCS" {
			hasProcs = true
		}
		out = append(out, e)
	}
	out = append(out, "GOGC=off")
	if !hasMem {
		out = append(out, "GOMEMLIMIT=512MiB")
	}
	if !hasProcs {
		if defaultProcs <= 0 {
			defaultProcs = 1
		}
		out = append(out, "GOMAXPROCS="+strconv.Itoa(defaultProcs))
	}
	return out
}

func cmdFormat(args []string) int {
	checkOnly := false
	switch len(args) {
	case 0:
	case 1:
		if args[0] != "--check" {
			fmt.Fprintln(os.Stderr, "usage: just format [--check]")
			return 2
		}
		checkOnly = true
	default:
		fmt.Fprintln(os.Stderr, "usage: just format [--check]")
		return 2
	}

	type cacheState struct {
		gofmtBin  string
		cacheFile string
		clean     map[[32]byte]bool
	}
	cacheCh := make(chan cacheState, 1)
	go func() {
		bin, toolKey := resolveGofmt()
		cf := resolveFormatCacheFile(toolKey)
		cacheCh <- cacheState{
			gofmtBin:  bin,
			cacheFile: cf,
			clean:     loadCleanDigests(cf),
		}
	}()

	type lsResult struct {
		out []byte
		err error
	}
	lsCh := make(chan lsResult, 1)
	go func() {
		out, err := exec.Command("git", "ls-files", "-s", "-z", "--", "tools/*.go", "yolo-packs/tillr/files/local/share/tillr/*.go").Output()
		lsCh <- lsResult{out: out, err: err}
	}()

	diffCh := make(chan lsResult, 1)
	go func() {
		out, err := exec.Command("git", "diff-files", "--name-only", "-z", "--", "tools/*.go", "yolo-packs/tillr/files/local/share/tillr/*.go").Output()
		diffCh <- lsResult{out: out, err: err}
	}()

	lsRes := <-lsCh
	if lsRes.err != nil {
		fmt.Fprintf(os.Stderr, "format: git ls-files: %v\n", lsRes.err)
		return 1
	}
	diffRes := <-diffCh
	dirtyInWT := make(map[string]bool)
	if diffRes.err == nil {
		raw := diffRes.out
		for len(raw) > 0 {
			var entry []byte
			if idx := bytes.IndexByte(raw, 0); idx >= 0 {
				entry = raw[:idx]
				raw = raw[idx+1:]
			} else {
				entry = raw
				raw = nil
			}
			if len(entry) > 0 {
				dirtyInWT[string(entry)] = true
			}
		}
	}

	dirOK := map[string]bool{
		"":  true,
		".": !isSymlink("."),
	}
	var cleanAncestors func(string) bool
	cleanAncestors = func(dir string) bool {
		if ok, seen := dirOK[dir]; seen {
			return ok
		}
		parent := filepath.ToSlash(filepath.Dir(filepath.FromSlash(dir)))
		ok := cleanAncestors(parent) && !isSymlink(filepath.FromSlash(dir))
		dirOK[dir] = ok
		return ok
	}

	type candidate struct {
		path      string
		digest    [32]byte
		hasDigest bool
	}
	var candidates []candidate
	var diskIdxs []int
	seenPath := make(map[string]int)
	listing := lsRes.out
	for len(listing) > 0 {
		var rawEntry []byte
		if idx := bytes.IndexByte(listing, 0); idx >= 0 {
			rawEntry = listing[:idx]
			listing = listing[idx+1:]
		} else {
			rawEntry = listing
			listing = nil
		}
		if len(rawEntry) == 0 {
			continue
		}
		tab := bytes.IndexByte(rawEntry, '\t')
		if tab < 0 {
			continue
		}
		meta := string(rawEntry[:tab])
		path := string(rawEntry[tab+1:])
		if !strings.HasSuffix(path, ".go") {
			continue
		}
		if path == ".go" || strings.HasSuffix(path, "/.go") {
			continue
		}
		if hasExcludedComponent(path) {
			continue
		}
		dir := ""
		if slash := strings.LastIndexByte(path, '/'); slash >= 0 {
			dir = path[:slash]
		}
		if !cleanAncestors(dir) {
			continue
		}

		sp1 := strings.IndexByte(meta, ' ')
		if sp1 < 0 {
			continue
		}
		mode := meta[:sp1]
		rest := meta[sp1+1:]
		sp2 := strings.IndexByte(rest, ' ')
		if sp2 < 0 {
			continue
		}
		oid := rest[:sp2]
		stage := rest[sp2+1:]

		if prevIdx, dup := seenPath[path]; dup {
			if candidates[prevIdx].hasDigest {
				candidates[prevIdx].hasDigest = false
				diskIdxs = append(diskIdxs, prevIdx)
			}
			continue
		}

		needDisk := diffRes.err != nil || dirtyInWT[path] || stage != "0"
		if !needDisk {
			if mode != "100644" && mode != "100755" {
				continue
			}
			var d [32]byte
			var decoded bool
			if len(oid) == 40 {
				if rawOID, err := hex.DecodeString(oid); err == nil && len(rawOID) == 20 {
					copy(d[:20], rawOID)
					copy(d[20:], "git-blob-v1\x00")
					decoded = true
				}
			} else if len(oid) == 64 {
				d = sha256.Sum256([]byte("git-blob-sha256:" + oid))
				decoded = true
			}
			if decoded {
				seenPath[path] = len(candidates)
				candidates = append(candidates, candidate{path: path, digest: d, hasDigest: true})
				continue
			}
		}

		seenPath[path] = len(candidates)
		diskIdxs = append(diskIdxs, len(candidates))
		candidates = append(candidates, candidate{path: path})
	}

	if len(candidates) == 0 {
		return 0
	}

	if len(diskIdxs) > 0 {
		workers := runtime.GOMAXPROCS(0)
		if workers < 2 {
			workers = 2
		}
		if workers > 8 {
			workers = 8
		}
		if workers > len(diskIdxs) {
			workers = len(diskIdxs)
		}

		var nextIdx int
		var idxMu sync.Mutex
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				h := sha256.New()
				buf := make([]byte, 32*1024)
				var sumBuf [32]byte
				for {
					idxMu.Lock()
					start := nextIdx
					end := start + 32
					if end > len(diskIdxs) {
						end = len(diskIdxs)
					}
					nextIdx = end
					idxMu.Unlock()
					if start >= end {
						return
					}
					for i := start; i < end; i++ {
						cIdx := diskIdxs[i]
						fsPath := filepath.FromSlash(candidates[cIdx].path)
						st, err := os.Lstat(fsPath)
						if err != nil || !st.Mode().IsRegular() {
							continue
						}
						f, err := os.Open(fsPath)
						if err != nil {
							continue
						}
						h.Reset()
						_, err = io.CopyBuffer(h, f, buf)
						_ = f.Close()
						if err != nil {
							continue
						}
						sum := h.Sum(sumBuf[:0])
						copy(candidates[cIdx].digest[:], sum)
						candidates[cIdx].hasDigest = true
					}
				}
			}()
		}
		wg.Wait()
	}

	files := make([]string, 0, len(candidates))
	groups := make(map[[32]byte][]string, len(candidates)/2+1)
	fileDigest := make(map[string][32]byte, len(candidates))
	for _, c := range candidates {
		if !c.hasDigest {
			continue
		}
		groups[c.digest] = append(groups[c.digest], c.path)
		files = append(files, c.path)
		fileDigest[c.path] = c.digest
	}

	if len(files) == 0 {
		return 0
	}

	cs := <-cacheCh
	gofmtBin := cs.gofmtBin
	cacheFile := cs.cacheFile
	clean := cs.clean
	env := gofmtEnv()

	var pending []string
	repDigest := make(map[string][32]byte)
	for d, bucket := range groups {
		if !clean[d] {
			pending = append(pending, bucket[0])
			repDigest[bucket[0]] = d
		}
	}
	sort.Strings(pending)

	dirtyDigests := make(map[[32]byte]bool)
	var gofmtCode int
	var gofmtStderr []byte
	if len(pending) > 0 {
		flagged := make(map[string]bool)
		if len(pending) < 256 {
			cmd := exec.Command(gofmtBin, append([]string{"-l"}, pending...)...)
			cmd.Env = env
			var outBuf, errBuf bytes.Buffer
			cmd.Stdout = &outBuf
			cmd.Stderr = &errBuf
			err := cmd.Run()
			if err != nil {
				if ee, ok := err.(*exec.ExitError); ok {
					gofmtCode = ee.ExitCode()
				} else {
					gofmtCode = 1
				}
			}
			gofmtStderr = errBuf.Bytes()
			for _, line := range strings.Split(outBuf.String(), "\n") {
				line = strings.TrimRight(line, "\r")
				if line != "" {
					flagged[line] = true
				}
			}
		} else {
			cpus := runtime.NumCPU()
			if cpus <= 0 {
				cpus = 4
			}
			workers := cpus
			if workers < 4 {
				workers = 4
			}
			if workers > 12 {
				workers = 12
			}
			if maxByBatch := len(pending) / 128; maxByBatch < workers {
				workers = maxByBatch
			}
			if workers < 1 {
				workers = 1
			}
			perProc := cpus / workers
			if perProc < 2 {
				perProc = 2
			}
			batchEnv := gofmtEnvWithProcs(perProc)
			batches := make([][]string, workers)
			for i, p := range pending {
				w := i % workers
				batches[w] = append(batches[w], p)
			}
			type batchResult struct {
				code   int
				stdout string
				stderr []byte
			}
			results := make([]batchResult, workers)
			var wg sync.WaitGroup
			wg.Add(workers)
			for w := 0; w < workers; w++ {
				go func(idx int) {
					defer wg.Done()
					cmd := exec.Command(gofmtBin, append([]string{"-l"}, batches[idx]...)...)
					cmd.Env = batchEnv
					var outBuf, errBuf bytes.Buffer
					cmd.Stdout = &outBuf
					cmd.Stderr = &errBuf
					err := cmd.Run()
					var code int
					if err != nil {
						if ee, ok := err.(*exec.ExitError); ok {
							code = ee.ExitCode()
						} else {
							code = 1
						}
					}
					results[idx] = batchResult{
						code:   code,
						stdout: outBuf.String(),
						stderr: errBuf.Bytes(),
					}
				}(w)
			}
			wg.Wait()
			var stderrBuf bytes.Buffer
			for _, res := range results {
				if res.code != 0 && gofmtCode == 0 {
					gofmtCode = res.code
				}
				if len(res.stderr) > 0 {
					stderrBuf.Write(res.stderr)
				}
				for _, line := range strings.Split(res.stdout, "\n") {
					line = strings.TrimRight(line, "\r")
					if line != "" {
						flagged[line] = true
					}
				}
			}
			gofmtStderr = stderrBuf.Bytes()
		}
		for rep := range flagged {
			if d, ok := repDigest[rep]; ok {
				dirtyDigests[d] = true
			}
		}
		if gofmtCode == 0 && len(gofmtStderr) == 0 {
			newlyClean := false
			for _, rep := range pending {
				if !flagged[rep] {
					d := repDigest[rep]
					clean[d] = true
					newlyClean = true
				}
			}
			if newlyClean {
				liveClean := make(map[[32]byte]bool)
				for d := range groups {
					if clean[d] {
						liveClean[d] = true
					}
				}
				saveCleanDigests(cacheFile, clean, liveClean)
			}
		}
	}

	var dirty []string
	for _, p := range files {
		if dirtyDigests[fileDigest[p]] {
			dirty = append(dirty, p)
		}
	}

	writeStderr := func() {
		if len(gofmtStderr) == 0 {
			return
		}
		_, _ = os.Stderr.Write(gofmtStderr)
		var dups []string
		for _, bucket := range groups {
			if len(bucket) > 1 && bytes.Contains(gofmtStderr, []byte(bucket[0]+":")) {
				dups = append(dups, bucket[1:]...)
			}
		}
		if len(dups) > 0 {
			extra := exec.Command(gofmtBin, append([]string{"-l"}, dups...)...)
			extra.Env = env
			var errBuf bytes.Buffer
			extra.Stderr = &errBuf
			_ = extra.Run()
			_, _ = os.Stderr.Write(errBuf.Bytes())
		}
	}

	if checkOnly {
		for _, p := range dirty {
			fmt.Println(p)
		}
		writeStderr()
		if gofmtCode != 0 {
			return gofmtCode
		}
		if len(dirty) > 0 {
			return 1
		}
		return 0
	}

	if gofmtCode != 0 {
		writeStderr()
		return gofmtCode
	}
	if len(dirty) > 0 {
		cmd := exec.Command(gofmtBin, append([]string{"-w"}, dirty...)...)
		cmd.Env = env
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				return ee.ExitCode()
			}
			return 1
		}
		formattedClean := make(map[[32]byte]bool)
		for _, p := range dirty {
			if data, err := os.ReadFile(filepath.FromSlash(p)); err == nil {
				d := sha256.Sum256(data)
				formattedClean[d] = true
				clean[d] = true
			}
		}
		liveClean := make(map[[32]byte]bool, len(formattedClean))
		for d := range groups {
			if !dirtyDigests[d] && clean[d] {
				liveClean[d] = true
			}
		}
		for d := range formattedClean {
			liveClean[d] = true
		}
		saveCleanDigests(cacheFile, clean, liveClean)
	}
	return 0
}
