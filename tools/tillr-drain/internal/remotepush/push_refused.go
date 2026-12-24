package remotepush

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

// RefusedPushError marks a push the remote refused because it has moved.
type RefusedPushError struct{ Detail string }

func (e *RefusedPushError) Error() string { return e.Detail }

var RefusedLine = regexp.MustCompile(`(?m)^!\t[^\t]*\t\[rejected\] \((fetch first|non-fast-forward|stale info)\)`)

// IsNFFPushOutput answers whether git reported a remote advance or ref lock that
// requires a pull/rebase rather than a local worktree repair.
func IsNFFPushOutput(output string) bool {
	lower := strings.ToLower(output)
	if strings.Contains(lower, "cannot lock ref") {
		return true
	}
	return strings.Contains(lower, "[rejected]") &&
		(strings.Contains(lower, "non-fast-forward") ||
			strings.Contains(lower, "fetch first") ||
			strings.Contains(lower, "stale info"))
}

// NFFDetail builds a PushStateError for non-fast-forward push rejections with
// a pull/rebase operator hint.
func NFFDetail(detail string) *PushStateError {
	hint := "remote-sync-non-fast-forward: the remote branch moved. Pull and rebase the local trunk on the remote, then rerun the push; do not reset or restore the worktree."
	return &PushStateError{Kind: PushKindNFF, Detail: hint + "\n" + detail, Escalated: "operator"}
}

// NFFRefusalDetail preserves the ref-specific refusal marker beneath an NFF
// state. Only this marker qualifies for the loop's guarded remote replay; text
// from hooks or other command failures remains an operator-held NFF state.
func NFFRefusalDetail(detail string) *PushStateError {
	state := NFFDetail(detail)
	state.cause = &RefusedPushError{Detail: detail}
	return state
}

// PushCommand runs `git push --porcelain` and records a guarded refusal marker
// when the porcelain status for the ref says the remote moved. Server declines,
// hook failures and transport failures do not trigger replay.
func PushCommand(ctx context.Context, root string, args ...string) error {
	// Resolve Git from the inherited push environment, not the drain process's
	// PATH. A broker can provide git (or git-remote-*) through launch-scoped PATH
	// entries that are only present in heavy.GitEnv(ctx).
	cmd := heavy.GitCommandContext(ctx, root, append([]string{"push", "--porcelain"}, args...)...)
	subprocenv.Git(nil, "").WithMergeRaw(heavy.GitEnv(ctx)...).WithMergeRaw("LC_ALL=C").Apply(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err == nil {
		return nil
	}
	lines := strings.Split(strings.TrimRight(stdout.String()+stderr.String(), "\n"), "\n")
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	detail := fmt.Sprintf("git: %v: %s", err, strings.Join(lines, "\n"))
	switch {
	case RefusedLine.MatchString(stdout.String()):
		return NFFRefusalDetail(detail)
	case IsNFFPushOutput(stdout.String() + "\n" + stderr.String()):
		return NFFDetail(detail)
	case RemoteRejectedLine.MatchString(stdout.String()):
		return &PushStateError{Kind: PushKindRemoteDeclined, Detail: detail, Escalated: "operator"}
	default:
		return &PushStateError{Kind: PushKindFailed, Detail: detail, NoRefLine: !PorcelainRefLine.MatchString(stdout.String())}
	}
}

// HealResult describes a refused-push replay, including superseded commits in Replayed.
type HealResult struct {
	Replayed  int
	RemoteTip string
	Base      string
	NewTip    string
}
