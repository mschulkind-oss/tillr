package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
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
	"time"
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

type cleanDigestSet struct {
	sorted []byte
	extra  map[[32]byte]bool
}

func (s *cleanDigestSet) has(d [32]byte) bool {
	if s.extra[d] {
		return true
	}
	n := len(s.sorted) / 32
	if n == 0 {
		return false
	}
	lo, hi := 0, n
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		off := mid * 32
		cmp := bytes.Compare(s.sorted[off:off+32], d[:])
		if cmp < 0 {
			lo = mid + 1
		} else if cmp > 0 {
			hi = mid
		} else {
			return true
		}
	}
	return false
}

func (s *cleanDigestSet) add(d [32]byte) {
	if s.extra == nil {
		s.extra = make(map[[32]byte]bool)
	}
	s.extra[d] = true
}

func loadCleanDigests(cacheFile string) cleanDigestSet {
	if cacheFile == "" {
		return cleanDigestSet{}
	}
	raw, err := os.ReadFile(cacheFile)
	if err != nil {
		return cleanDigestSet{}
	}
	usable := len(raw) - (len(raw) % 32)
	raw = raw[:usable]
	isSorted := true
	for i := 32; i < len(raw); i += 32 {
		if bytes.Compare(raw[i-32:i], raw[i:i+32]) > 0 {
			isSorted = false
			break
		}
	}
	if isSorted {
		return cleanDigestSet{sorted: raw}
	}
	out := make(map[[32]byte]bool, usable/32)
	for i := 0; i < usable; i += 32 {
		var d [32]byte
		copy(d[:], raw[i:i+32])
		out[d] = true
	}
	return cleanDigestSet{extra: out}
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

func saveCleanDigests(cacheFile string, clean cleanDigestSet, liveClean map[[32]byte]bool) {
	if cacheFile == "" {
		return
	}
	merged := make(map[[32]byte]bool, len(liveClean))
	for d := range liveClean {
		merged[d] = true
	}
	if len(merged) < 65536 {
		for d := range clean.extra {
			merged[d] = true
			if len(merged) >= 65536 {
				break
			}
		}
	}
	if len(merged) < 65536 {
		for i := 0; i < len(clean.sorted); i += 32 {
			var d [32]byte
			copy(d[:], clean.sorted[i:i+32])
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
		clean     cleanDigestSet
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

	var candidates []formatCandidate
	var diskIdxs []int
	if idxCandidates, idxDiskIdxs, ok := tryReadGitIndexCandidates(cleanAncestors); ok {
		candidates = idxCandidates
		diskIdxs = idxDiskIdxs
	} else {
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
					candidates = append(candidates, formatCandidate{path: path, digest: d, hasDigest: true})
					continue
				}
			}

			seenPath[path] = len(candidates)
			diskIdxs = append(diskIdxs, len(candidates))
			candidates = append(candidates, formatCandidate{path: path})
		}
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
		if !clean.has(d) {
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
					clean.add(d)
					newlyClean = true
				}
			}
			if newlyClean {
				liveClean := make(map[[32]byte]bool)
				for d := range groups {
					if clean.has(d) {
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
				clean.add(d)
			}
		}
		liveClean := make(map[[32]byte]bool, len(formattedClean))
		for d := range groups {
			if !dirtyDigests[d] && clean.has(d) {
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

type formatCandidate struct {
	path      string
	digest    [32]byte
	hasDigest bool
}

func resolveGitIndexPath() (string, bool) {
	for _, envVar := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES"} {
		if os.Getenv(envVar) != "" {
			return "", false
		}
	}
	st, err := os.Lstat(".git")
	if err != nil {
		return "", false
	}
	if st.IsDir() {
		return filepath.Join(".git", "index"), true
	}
	if !st.Mode().IsRegular() {
		return "", false
	}
	raw, err := os.ReadFile(".git")
	if err != nil {
		return "", false
	}
	line := strings.TrimRight(string(raw), "\r\n")
	if !strings.HasPrefix(line, "gitdir:") {
		return "", false
	}
	gitDir := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if gitDir == "" {
		return "", false
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Clean(gitDir)
	}
	return filepath.Join(gitDir, "index"), true
}

func tryReadGitIndexCandidates(cleanAncestors func(string) bool) ([]formatCandidate, []int, bool) {
	indexPath, ok := resolveGitIndexPath()
	if !ok {
		return nil, nil, false
	}
	indexInfo, err := os.Stat(indexPath)
	if err != nil {
		return nil, nil, false
	}
	indexModTime := indexInfo.ModTime()
	data, err := os.ReadFile(indexPath)
	if err != nil || len(data) < 12+20 {
		return nil, nil, false
	}
	if string(data[:4]) != "DIRC" {
		return nil, nil, false
	}
	version := binary.BigEndian.Uint32(data[4:8])
	if version != 2 && version != 3 {
		return nil, nil, false
	}
	count := int(binary.BigEndian.Uint32(data[8:12]))

	type parsedEntry struct {
		path            string
		mode            uint32
		oid             [20]byte
		stage           uint16
		assumeUnchanged bool
		skipWorktree    bool
		intentToAdd     bool
		mtimeSec        uint32
		mtimeNsec       uint32
		size            uint32
	}

	var entries []parsedEntry
	pos := 12
	limit := len(data) - 20
	for i := 0; i < count; i++ {
		if pos+62 > limit {
			return nil, nil, false
		}
		flags := binary.BigEndian.Uint16(data[pos+60 : pos+62])
		extended := (flags & 0x4000) != 0
		entryHeaderLen := 62
		var extFlags uint16
		if extended {
			if version < 3 || pos+64 > limit {
				return nil, nil, false
			}
			extFlags = binary.BigEndian.Uint16(data[pos+62 : pos+64])
			entryHeaderLen = 64
		}
		pathStart := pos + entryHeaderLen
		nul := bytes.IndexByte(data[pathStart:limit], 0)
		if nul < 0 {
			return nil, nil, false
		}
		pathBytes := data[pathStart : pathStart+nul]
		entryLen := ((entryHeaderLen + nul + 1 + 7) / 8) * 8
		if pos+entryLen > limit {
			return nil, nil, false
		}

		if bytes.HasSuffix(pathBytes, []byte(".go")) &&
			(bytes.HasPrefix(pathBytes, []byte("tools/")) || bytes.HasPrefix(pathBytes, []byte("yolo-packs/tillr/files/local/share/tillr/"))) {
			var oid [20]byte
			copy(oid[:], data[pos+40:pos+60])
			entries = append(entries, parsedEntry{
				path:            string(pathBytes),
				mode:            binary.BigEndian.Uint32(data[pos+24 : pos+28]),
				oid:             oid,
				stage:           (flags >> 12) & 0x3,
				assumeUnchanged: (flags & 0x8000) != 0,
				skipWorktree:    (extFlags & 0x4000) != 0,
				intentToAdd:     (extFlags & 0x2000) != 0,
				mtimeSec:        binary.BigEndian.Uint32(data[pos+8 : pos+12]),
				mtimeNsec:       binary.BigEndian.Uint32(data[pos+12 : pos+16]),
				size:            binary.BigEndian.Uint32(data[pos+36 : pos+40]),
			})
		}
		pos += entryLen
	}

	// Verify extensions and trailing checksum boundary; fall back on split/sparse index.
	for pos < limit {
		if pos+8 > limit {
			return nil, nil, false
		}
		sig := string(data[pos : pos+4])
		if sig == "link" || sig == "sdir" {
			return nil, nil, false
		}
		extSize := int(binary.BigEndian.Uint32(data[pos+4 : pos+8]))
		pos += 8 + extSize
	}
	if pos != limit {
		return nil, nil, false
	}

	var candidates []formatCandidate
	var diskIdxs []int
	seenPath := make(map[string]int, len(entries))
	type statCheck struct {
		candIdx   int
		path      string
		mtimeSec  uint32
		mtimeNsec uint32
		size      uint32
	}
	var statChecks []statCheck

	for _, e := range entries {
		if e.path == ".go" || strings.HasSuffix(e.path, "/.go") {
			continue
		}
		if hasExcludedComponent(e.path) {
			continue
		}
		dir := ""
		if slash := strings.LastIndexByte(e.path, '/'); slash >= 0 {
			dir = e.path[:slash]
		}
		if !cleanAncestors(dir) {
			continue
		}
		if prevIdx, dup := seenPath[e.path]; dup {
			if candidates[prevIdx].hasDigest {
				candidates[prevIdx].hasDigest = false
				diskIdxs = append(diskIdxs, prevIdx)
			}
			continue
		}
		if e.stage == 0 && e.mode != 0o100644 && e.mode != 0o100755 {
			continue
		}

		var d [32]byte
		copy(d[:20], e.oid[:])
		copy(d[20:], "git-blob-v1\x00")
		candIdx := len(candidates)
		seenPath[e.path] = candIdx
		candidates = append(candidates, formatCandidate{path: e.path, digest: d, hasDigest: true})

		if e.stage != 0 || e.intentToAdd {
			candidates[candIdx].hasDigest = false
			diskIdxs = append(diskIdxs, candIdx)
			continue
		}
		if e.assumeUnchanged || e.skipWorktree {
			continue
		}
		entryMtime := time.Unix(int64(e.mtimeSec), int64(e.mtimeNsec))
		if !entryMtime.Before(indexModTime) {
			candidates[candIdx].hasDigest = false
			diskIdxs = append(diskIdxs, candIdx)
			continue
		}
		statChecks = append(statChecks, statCheck{
			candIdx:   candIdx,
			path:      e.path,
			mtimeSec:  e.mtimeSec,
			mtimeNsec: e.mtimeNsec,
			size:      e.size,
		})
	}

	if len(statChecks) > 0 {
		needDiskFlag := make([]bool, len(statChecks))
		workers := runtime.GOMAXPROCS(0)
		if workers < 2 {
			workers = 2
		}
		if workers > 8 {
			workers = 8
		}
		if workers > len(statChecks) {
			workers = len(statChecks)
		}
		var next int
		var mu sync.Mutex
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for {
					mu.Lock()
					start := next
					end := start + 64
					if end > len(statChecks) {
						end = len(statChecks)
					}
					next = end
					mu.Unlock()
					if start >= end {
						return
					}
					for i := start; i < end; i++ {
						sc := statChecks[i]
						st, err := os.Lstat(filepath.FromSlash(sc.path))
						if err != nil || !st.Mode().IsRegular() || uint32(st.Size()) != sc.size {
							needDiskFlag[i] = true
							continue
						}
						mt := st.ModTime()
						if mt.Unix() != int64(sc.mtimeSec) || mt.Nanosecond() != int(sc.mtimeNsec) {
							needDiskFlag[i] = true
						}
					}
				}
			}()
		}
		wg.Wait()
		for i, need := range needDiskFlag {
			if need {
				cIdx := statChecks[i].candIdx
				candidates[cIdx].hasDigest = false
				diskIdxs = append(diskIdxs, cIdx)
			}
		}
	}

	return candidates, diskIdxs, true
}
