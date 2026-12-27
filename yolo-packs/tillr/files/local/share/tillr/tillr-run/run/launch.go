package run

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// LaunchRecordFile is the name of a command run's launch record in its scratch
// directory. The record says what the run was started with; it is not the command's
// output.
const LaunchRecordFile = "launch.json"

// LaunchRecordVersion is the schema version of LaunchRecord. A reader refuses a
// record with a version it does not know rather than comparing across schemas.
const LaunchRecordVersion = 1

// LaunchRecord is what one command node was started with: its argument list, the
// program that received them, its working directory, its time limit, and the names of
// its environment variables with one digest over all names and values.
//
// The record never holds an environment value, nor a digest of a single value: a short
// secret could be guessed from such a digest. Values that differ on every run (run
// identities, and scratch, artifact, and temporary paths, including those inside PATH)
// are replaced by the fixed placeholders below before anything is recorded or digested,
// so two runs with the same configuration produce the same record.
type LaunchRecord struct {
	Version int `json:"version"`
	// Args is the full argv the child was handed, with run-specific paths replaced by
	// placeholders.
	Args []string `json:"args"`
	// Program is the resolved program path. It is empty when the program does not
	// resolve, and ProgramResolved says which case applies.
	Program         string `json:"program"`
	ProgramResolved bool   `json:"program_resolved"`
	// ProgramSHA256 is the digest of the program file. It is empty when the program
	// does not resolve.
	ProgramSHA256 string `json:"program_sha256"`
	WorkingDir    string `json:"working_dir"`
	TimeLimitMS   int64  `json:"time_limit_ms"`
	// EnvNames is the sorted list of variable names the child was given.
	EnvNames []string `json:"env_names"`
	// EnvDigest is one SHA-256 over every name and placeholder-substituted value, in
	// sorted name order, each part length-prefixed.
	EnvDigest string `json:"env_digest"`
}

// Placeholders name the run-specific values that the launch record replaces. Each
// field is a raw value to find in argv, the program path, the working directory, and
// environment values; the matching token takes its place.
type Placeholders struct {
	RunID       string
	LaneDir     string
	ScratchDir  string
	ArtifactDir string
	RunTmpDir   string
	SpillDir    string
	ExecID      string
}

// tokens returns the substitution pairs, longest raw value first, so a path that
// contains another placeholder's path is replaced whole.
func (p Placeholders) tokens() []string {
	pairs := []struct{ raw, token string }{
		{p.LaneDir, "<lane-dir>"},
		{p.ScratchDir, "<scratch-dir>"},
		{p.ArtifactDir, "<artifact-dir>"},
		{p.RunTmpDir, "<run-tmp-dir>"},
		{p.SpillDir, "<spill-dir>"},
		{p.RunID, "<run-id>"},
		{p.ExecID, "<exec-id>"},
	}
	sort.SliceStable(pairs, func(i, j int) bool { return len(pairs[i].raw) > len(pairs[j].raw) })
	out := make([]string, 0, 2*len(pairs))
	for _, pr := range pairs {
		if pr.raw == "" {
			continue
		}
		out = append(out, pr.raw, pr.token)
	}
	return out
}

// substitute replaces every placeholder's raw value in s with its token.
func (p Placeholders) substitute(s string) string {
	pairs := p.tokens()
	if len(pairs) == 0 {
		return s
	}
	return strings.NewReplacer(pairs...).Replace(s)
}

// LaunchInput is everything BuildLaunch reads. Env is the environment the child is
// given, before any tracing variables the child inherits at start.
type LaunchInput struct {
	Argv        []string
	WorkingDir  string
	TimeLimitMS int64
	Env         []string
	Placeholders
}

// BuildLaunch is the one builder for a launch record. `Exec` calls it before a command
// starts, and the retry preflight calls it again from current configuration, so the two
// cannot disagree about what a launch is.
func BuildLaunch(in LaunchInput) (LaunchRecord, error) {
	rec := LaunchRecord{
		Version:     LaunchRecordVersion,
		WorkingDir:  in.Placeholders.substitute(in.WorkingDir),
		TimeLimitMS: in.TimeLimitMS,
	}
	rec.Args = make([]string, len(in.Argv))
	for i, a := range in.Argv {
		rec.Args[i] = in.Placeholders.substitute(a)
	}
	if len(in.Argv) == 0 {
		return LaunchRecord{}, Usagef("a launch needs an argv")
	}
	program, err := resolveProgram(in.Argv[0])
	if err == nil {
		rec.ProgramResolved = true
		rec.Program = in.Placeholders.substitute(program)
		digest, derr := fileDigest(program)
		if derr != nil {
			return LaunchRecord{}, Externalf("reading the program %q for its launch record: %v", program, derr)
		}
		rec.ProgramSHA256 = digest
	}

	names := make([]string, 0, len(in.Env))
	values := make(map[string]string, len(in.Env))
	for _, entry := range in.Env {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || name == "" {
			continue
		}
		if _, dup := values[name]; !dup {
			names = append(names, name)
		}
		// The last entry wins, as it does for a child process's environment.
		values[name] = value
	}
	sort.Strings(names)
	h := sha256.New()
	writePart := func(b []byte) {
		h.Write([]byte(strconv.Itoa(len(b))))
		h.Write([]byte{0})
		h.Write(b)
	}
	for _, name := range names {
		writePart([]byte(name))
		writePart([]byte(in.Placeholders.substitute(values[name])))
	}
	rec.EnvNames = names
	if rec.EnvNames == nil {
		rec.EnvNames = []string{}
	}
	rec.EnvDigest = hex.EncodeToString(h.Sum(nil))
	return rec, nil
}

// resolveProgram finds the program a child would start, the way exec.Command does: a
// name with no separator is looked up on this process's PATH, because exec.Command
// resolves it before the child's environment is applied.
func resolveProgram(name string) (string, error) {
	if name == "" {
		return "", errors.New("empty program name")
	}
	if strings.ContainsRune(name, filepath.Separator) {
		abs, err := filepath.Abs(name)
		if err != nil {
			return "", err
		}
		return abs, checkExecutable(abs)
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, name)
		if checkExecutable(candidate) == nil {
			return candidate, nil
		}
	}
	return "", exec.ErrNotFound
}

// checkExecutable reports nil for a regular file with an execute bit.
func checkExecutable(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.IsDir() || info.Mode()&0o111 == 0 {
		return fs.ErrPermission
	}
	return nil
}

func fileDigest(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// WriteLaunchRecord writes rec to path atomically, so a reader never sees a partial
// record. The file is private to the run's account.
func WriteLaunchRecord(path string, rec LaunchRecord) error {
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return Internalf("encoding the launch record: %v", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return Internalf("writing the launch record: %v", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return Internalf("publishing the launch record: %v", err)
	}
	return nil
}

// ReadLaunchRecord reads the launch record at path. A missing record is reported as
// fs.ErrNotExist, so a caller can save "no earlier record" rather than failing.
func ReadLaunchRecord(path string) (LaunchRecord, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return LaunchRecord{}, err
	}
	var rec LaunchRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return LaunchRecord{}, fmt.Errorf("decoding the launch record %q: %w", path, err)
	}
	if rec.Version != LaunchRecordVersion {
		return LaunchRecord{}, fmt.Errorf("launch record %q has version %d, want %d", path, rec.Version, LaunchRecordVersion)
	}
	return rec, nil
}

// LaunchDiff is the result of comparing a retry's launch with the faulted run's.
// Changed lists the parts that differ, in a fixed order; it is empty for an unchanged
// launch.
type LaunchDiff struct {
	Changed []string
}

// CompareLaunches lists which parts of current differ from faulted. Added and removed
// variable names are listed by name. When the names match but the digest differs, the
// difference is reported as values only, because the record holds no values to name.
func CompareLaunches(faulted, current LaunchRecord) LaunchDiff {
	var out []string
	if !equalStrings(faulted.Args, current.Args) {
		out = append(out, "args")
	}
	if faulted.Program != current.Program || faulted.ProgramResolved != current.ProgramResolved {
		out = append(out, "program")
	}
	if faulted.ProgramSHA256 != current.ProgramSHA256 {
		out = append(out, "program-file")
	}
	if faulted.WorkingDir != current.WorkingDir {
		out = append(out, "working-dir")
	}
	if faulted.TimeLimitMS != current.TimeLimitMS {
		out = append(out, "time-limit")
	}
	added, removed := setDiff(current.EnvNames, faulted.EnvNames)
	for _, n := range added {
		out = append(out, "env-added:"+n)
	}
	for _, n := range removed {
		out = append(out, "env-removed:"+n)
	}
	if len(added) == 0 && len(removed) == 0 && faulted.EnvDigest != current.EnvDigest {
		out = append(out, "env-values")
	}
	return LaunchDiff{Changed: out}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// setDiff returns the names in cur but not prev (added) and in prev but not cur (removed).
func setDiff(cur, prev []string) (added, removed []string) {
	in := func(list []string, n string) bool {
		for _, x := range list {
			if x == n {
				return true
			}
		}
		return false
	}
	for _, n := range cur {
		if !in(prev, n) {
			added = append(added, n)
		}
	}
	for _, n := range prev {
		if !in(cur, n) {
			removed = append(removed, n)
		}
	}
	return added, removed
}
