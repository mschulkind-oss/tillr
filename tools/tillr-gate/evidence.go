package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-gate/internal/testverdicts"
	"github.com/mschulkind-oss/tillr/record"
)

// evidenceFormat is the on-disk format of an evidence entry (design D-ER3). Entries
// written before the registry carried no format; they lived under results/ and are not
// read from the registry.
const evidenceFormat = 3

// maxEvidenceCases and maxEvidenceExcerpt bound what a failure embeds, so a registry
// entry stays small however large the log it refers to.
const (
	maxEvidenceCases   = 20
	maxEvidenceExcerpt = 4096
)

// failingCase is one failing test captured once, at write time, instead of scraped from
// the log on every read.
type failingCase struct {
	Name      string `json:"name"`
	Where     string `json:"where,omitempty"`
	Assertion string `json:"assertion,omitempty"`
	Reproduce string `json:"reproduce,omitempty"`
}

// forgetTombstone is an operator's instruction that records on one fingerprint written
// at or before Time no longer count: the check runs again. It is not a contradiction and
// disables nothing.
type forgetTombstone struct {
	Format      int    `json:"format"`
	Fingerprint string `json:"fingerprint"`
	Time        string `json:"time"`
}

// evidenceRoot is `<git-common-dir>/tillr-gate/evidence`. A store opened by hand (the
// `--store` override, a test) names the results directory; its registry is the sibling
// `evidence` when that directory is called `results`, and a child otherwise.
func (store resultStore) evidenceRoot() string {
	if store.evidence != "" {
		return store.evidence
	}
	if filepath.Base(store.dir) == "results" {
		return filepath.Join(filepath.Dir(store.dir), "evidence")
	}
	return filepath.Join(store.dir, "evidence")
}

func (store resultStore) keyDir() string    { return filepath.Join(store.evidenceRoot(), "by-key") }
func (store resultStore) commitDir() string { return filepath.Join(store.evidenceRoot(), "by-commit") }
func (store resultStore) logDir() string    { return filepath.Join(store.evidenceRoot(), "logs") }

func (store resultStore) keyPath(key, suffix string) string {
	return filepath.Join(store.keyDir(), key+"."+suffix+".json")
}

// readTombstone returns the time a fingerprint was forgotten, or the zero time.
func (store resultStore) readTombstone(key string) (time.Time, error) {
	path := store.keyPath(key, "forget")
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	var tomb forgetTombstone
	if err := json.Unmarshal(raw, &tomb); err != nil {
		return time.Time{}, fmt.Errorf("reading %s: %w", path, err)
	}
	when, err := time.Parse(time.RFC3339Nano, tomb.Time)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid time in %s: %w", path, err)
	}
	return when, nil
}

// forget writes a tombstone: records on the fingerprint up to now stop counting, so the
// check runs again, and an old pass and fail pair is no contradiction. It also tombstones
// the matching key in the sibling test-verdicts/ store.
func (store resultStore) forget(key string) error {
	if err := publishStoreJSON(store.keyPath(key, "forget"), forgetTombstone{
		Format:      evidenceFormat,
		Fingerprint: key,
		Time:        time.Now().UTC().Format(time.RFC3339Nano),
	}); err != nil {
		return err
	}
	return testverdicts.OpenDir(filepath.Join(filepath.Dir(store.evidenceRoot()), "test-verdicts")).Forget(key)
}

// commitManifest is the by-commit entry: every check known for a commit.
type commitManifest struct {
	Format int                       `json:"format"`
	Commit string                    `json:"commit"`
	Tree   string                    `json:"tree"`
	Checks map[string]manifestRecord `json:"checks"`
}

type manifestRecord struct {
	Fingerprint string `json:"fingerprint"`
	Result      string `json:"result"`
	Time        string `json:"time"`
}

// recordCommit merges one check into the commit's manifest. The lock is per commit, so
// publishing evidence for different commits or keys never waits on a global lock.
func (store resultStore) recordCommit(commit string, tree string, result storedResult, key string) error {
	dir := store.commitDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, commit+".lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer lock.Close()
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		return err
	}
	path := filepath.Join(dir, commit+".json")
	manifest := commitManifest{Format: evidenceFormat, Commit: commit, Tree: tree, Checks: map[string]manifestRecord{}}
	if raw, err := os.ReadFile(path); err == nil {
		var prior commitManifest
		if json.Unmarshal(raw, &prior) == nil && prior.Tree == tree && prior.Checks != nil {
			manifest.Checks = prior.Checks
		}
	}
	manifest.Checks[result.CheckID] = manifestRecord{Fingerprint: key, Result: result.Result, Time: result.Time}
	return publishStoreJSON(path, manifest)
}

// archiveLog copies a check's log into logs/<fingerprint>-<run_id>.log by temp file and
// rename, and returns the copy's path and its sha256.
func (store resultStore) archiveLog(key, runID, src string) (string, string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", "", err
	}
	defer in.Close()
	dir := store.logDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}
	tmp, err := os.CreateTemp(dir, ".log-")
	if err != nil {
		return "", "", err
	}
	defer os.Remove(tmp.Name())
	hash := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, hash), in); err != nil {
		tmp.Close()
		return "", "", err
	}
	// Rebuildable cache artifact: rely on atomic rename rather than per-file fsync.
	if err := tmp.Close(); err != nil {
		return "", "", err
	}
	dst := filepath.Join(dir, key+"-"+runID+".log")
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return "", "", err
	}
	return dst, hex.EncodeToString(hash.Sum(nil)), nil
}

var (
	failCaseLine = regexp.MustCompile(`^\s*--- FAIL: (\S+)`)
	wherePrefix  = regexp.MustCompile(`^\s+(\S+\.go:\d+):\s?(.*)$`)
	failPkgLine  = regexp.MustCompile(`^FAIL\s+(\S+)`)
)

// parseFailingCases reads Go test output for the failing cases it names: the case, the
// first file:line the case reported, that line's message, and a command that runs only
// that case.
func parseFailingCases(path string) []failingCase {
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	var cases []failingCase
	pending := -1
	pkgFrom := 0
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if match := failCaseLine.FindStringSubmatch(line); match != nil {
			if len(cases) >= maxEvidenceCases {
				pending = -1
				continue
			}
			cases = append(cases, failingCase{Name: match[1]})
			pending = len(cases) - 1
			continue
		}
		if match := wherePrefix.FindStringSubmatch(line); match != nil && pending >= 0 && cases[pending].Where == "" {
			cases[pending].Where, cases[pending].Assertion = match[1], strings.TrimSpace(match[2])
			continue
		}
		if match := failPkgLine.FindStringSubmatch(line); match != nil {
			for i := pkgFrom; i < len(cases); i++ {
				cases[i].Reproduce = reproduceCase(match[1], cases[i].Name)
			}
			pkgFrom = len(cases)
			pending = -1
		}
	}
	for i := pkgFrom; i < len(cases); i++ {
		cases[i].Reproduce = reproduceCase("", cases[i].Name)
	}
	return cases
}

func reproduceCase(pkg, name string) string {
	parts := strings.Split(name, "/")
	for i, part := range parts {
		parts[i] = "^" + regexp.QuoteMeta(part) + "$"
	}
	pattern := strings.Join(parts, "/")
	if pkg == "" {
		return "go test -run '" + pattern + "'"
	}
	return "go test " + pkg + " -run '" + pattern + "'"
}

// logExcerpt is the bounded tail of a log, cut at a line start.
func logExcerpt(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return ""
	}
	start := int64(0)
	if info.Size() > maxEvidenceExcerpt {
		start = info.Size() - maxEvidenceExcerpt
	}
	buf := make([]byte, info.Size()-start)
	if _, err := file.ReadAt(buf, start); err != nil && err != io.EOF {
		return ""
	}
	text := string(buf)
	if start > 0 {
		if cut := strings.IndexByte(text, '\n'); cut >= 0 {
			text = text[cut+1:]
		}
	}
	return text
}

// workerRun reports whether this process runs inside a worker run. A worker's
// environment is not trusted to write registry evidence (D-ER1, D-ER10).
func workerRun() bool { return strings.TrimSpace(os.Getenv("TILLR_RUN_ID")) != "" }

// forgetFace implements `tillr-gate forget`.
func forgetFace(args []string) int {
	flags := flag.NewFlagSet("forget", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	fingerprint := flags.String("fingerprint", "", "the check fingerprint to forget (required)")
	worktree := flags.String("worktree", ".", "a worktree of the repository that owns the evidence registry")
	storeDir := flags.String("store", "", "override the result store directory; the registry is its sibling evidence directory")
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "Usage: tillr-gate forget --fingerprint <fingerprint> [--worktree <dir>] [--store <dir>]")
		flags.PrintDefaults()
	}
	if code, answered := parseFlags(flags, args); answered {
		return code
	}
	if *fingerprint == "" || flags.NArg() != 0 || strings.ContainsAny(*fingerprint, "/\\") || strings.HasPrefix(*fingerprint, ".") {
		fmt.Fprintln(os.Stderr, "tillr-gate forget: specify --fingerprint <fingerprint> with no positional arguments")
		return record.ExitUsage
	}
	if workerRun() {
		fmt.Fprintln(os.Stderr, "tillr-gate forget: refused inside a worker run (TILLR_RUN_ID is set)")
		return record.ExitUsage
	}
	var store resultStore
	if *storeDir != "" {
		abs, err := filepath.Abs(*storeDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "tillr-gate forget: %v\n", externalf("resolving --store: %v", err))
			return record.ExitExternal
		}
		store = resultStore{dir: abs}
	} else {
		var err error
		store, err = openResultStore(*worktree)
		if err != nil {
			fmt.Fprintf(os.Stderr, "tillr-gate forget: %v\n", externalf("opening the result store: %v", err))
			return record.ExitExternal
		}
	}
	if err := store.forget(*fingerprint); err != nil {
		fmt.Fprintf(os.Stderr, "tillr-gate forget: %v\n", externalf("forgetting %q: %v", *fingerprint, err))
		return record.ExitExternal
	}
	fmt.Printf("%s: forgotten; the check runs again\n", *fingerprint)
	return record.ExitOK
}
