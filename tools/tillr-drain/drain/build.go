package drain

// The build a drain loop is running, stamped into its startup line and into the result
// record it writes.
//
// A loop pinned to a launch-time binary is indistinguishable in its own records from the
// current tree: `producer.version` is the release version, the same "0.1.0" for every
// build of that release, so two builds answered "which code produced this record?" with the
// same word. Measured 2026-11-14: a fence fix was committed, gated and pack-mirrored while
// the loop ran a binary built at 00:37 that morning, and three items were refused by the
// very trap the fix closed. This stamp is what makes "the loop is not the tree I am
// reading" a one-glance answer instead of a night of investigation.

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
)

// greenRevision is supplied by just tillr-build's linker from the pinned proof ref.
// This proof identity is separate from ordinary VCS metadata; never infer it from
// the runtime checkout.
var greenRevision string

// supportRevision is populated at init time by support_revision.go in full drain builds,
// keeping build.go free of external module imports so standalone build-stamp fixtures compile.
var supportRevision string

// ReadBuildStamp reads the running program's stamp. It never fails: a build with no module
// or VCS information answers an empty revision, because a loop that refuses to say what it
// is running answers the question by not answering at all.
var (
	readBuildDigest     = memoRunningDigest
	readBuildStamp      = ReadBuildStamp
	buildStampTestCheck bool
)

func ReadBuildStamp() BuildStamp {
	stamp := BuildStamp{Revision: greenRevision, GreenCommit: greenRevision}
	stamp.SupportRevision = supportRevision
	exe, err := os.Executable()
	if err == nil {
		// A running binary replaced on disk by a rename reads back as "<path> (deleted)".
		// Its path is the new file's, so the suffix is dropped for the record, and the
		// running image is hashed through /proc so the digest is the code in memory.
		stamp.Executable = strings.TrimSuffix(exe, " (deleted)")
		if runtime.GOOS == "linux" {
			stamp.Digest = readBuildDigest("/proc/self/exe")
		} else {
			stamp.Digest = readBuildDigest(exe)
		}
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return stamp
	}
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			stamp.Revision = setting.Value
		case "vcs.time":
			stamp.Time = setting.Value
		case "vcs.modified":
			stamp.Modified = setting.Value == "true"
		}
	}
	return stamp
}

// runningImageDigest memoizes the digest of /proc/self/exe: the running image cannot change
// for the life of the process, and hashing a ~100 MB binary on every stamp read dominated
// the loop's per-pass cost. Any other path is hashed fresh.
var runningImageDigest struct {
	once sync.Once
	sum  string
}

func memoRunningDigest(path string) string {
	if path != "/proc/self/exe" {
		return fileDigest(path)
	}
	runningImageDigest.once.Do(func() { runningImageDigest.sum = fileDigest(path) })
	return runningImageDigest.sum
}

// buildDigest reads the bytes on disk, even for a digest-named cache path.
func buildDigest(exe string) string { return fileDigest(exe) }

// fileDigest is the SHA-256 of one file, empty when it cannot be read.
func fileDigest(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return ""
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// DiskDigest is the identity of the binary now at path, which a restart compares with the
// running build's. It is the same function the running build's digest comes from.
func DiskDigest(path string) string { return buildDigest(path) }
