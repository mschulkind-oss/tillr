package planner

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
)

// BuildStamp is the build a drain process is running. Every field is best-effort: a binary
// built outside a repository has no VCS information, and that absence is reported as empty
// rather than filled with a guess.
type BuildStamp struct {
	// Revision is the source commit: the linker-pinned green commit for archived builds,
	// otherwise `vcs.revision`, or empty when neither was supplied. Pack-rendered sources
	// have no Git metadata and do not imply a proof commit.
	Revision string `json:"revision"`
	// GreenCommit is the proof commit pinned by the green-tree build recipe. Empty
	// means a build made by another path, not an assertion that the checkout is green.
	GreenCommit string `json:"green_commit,omitempty"`
	// SupportRevision is the SHA-256 digest of tillr's runtime support files embedded at build time.
	SupportRevision string `json:"support_revision,omitempty"`
	// Time is when that commit was made (`vcs.time`), RFC 3339, empty when unknown.
	Time string `json:"time"`
	// Modified is true when the working tree had uncommitted changes at build time, which
	// is the difference between "the current commit" and "something near it".
	Modified bool `json:"modified"`
	// Digest is the SHA-256 of the executable image, not its source-cache filename.
	// Reading the image makes a rename racing the last restart check observable.
	Digest string `json:"digest"`
	// Executable is the path of the running program, so "which of the installs am I looking
	// at" is answered by the record rather than by `ps`.
	Executable string `json:"executable"`
	// ScenarioRun is the admitting scenario run ID that verified this build before it
	// entered the live queue.
	ScenarioRun string `json:"scenario_run,omitempty"`
}

// Named reports whether the stamp identifies a build at all. A stamp with neither a
// revision nor a digest is the absence of a stamp, which the record must not confuse with a
// build that has nothing to say.
func (b BuildStamp) Named() bool { return b.Revision != "" || b.Digest != "" }

// String is the line a loop prints at startup, one line and never multi-line. An absent
// revision or digest is named rather than left blank, so a build that cannot be identified
// reads as unidentified instead of as a build with nothing to say.
func (b BuildStamp) String() string {
	rev := b.Revision
	if rev == "" {
		rev = "no-revision"
	} else if len(rev) > 12 {
		rev = rev[:12]
	}
	if b.Modified {
		rev += "+dirty"
	}
	digest := b.Digest
	if digest == "" {
		digest = "no-digest"
	} else if len(digest) > 12 {
		digest = digest[:12]
	}
	at := b.Time
	if at == "" {
		at = "unknown-time"
	}
	exe := b.Executable
	if exe == "" {
		exe = "unknown-exe"
	}
	green := b.GreenCommit
	if green == "" {
		green = "unknown"
	}
	return fmt.Sprintf("%s (%s) green %s digest %s exe %s", rev, at, green, digest, exe)
}

// MissingMetadata returns the non-digest, non-VCS build stamp fields that could not be
// populated. VCS revision and time are absent on pack-built binaries and degrade cleanly
// without raising an alarm.
func (b BuildStamp) MissingMetadata() []string {
	var missing []string
	if b.Executable == "" {
		missing = append(missing, "executable")
	}
	return missing
}

// Hash is the build's fact in `drain.inputs`: revision, modified flag and digest. The
// executable path is left out, because a relocation of the same executable is not a new build.
func (b BuildStamp) Hash() (string, error) {
	raw, err := json.Marshal([]any{b.Revision, b.Modified, b.Digest})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw)), nil
}
