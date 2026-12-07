package remotepush

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/heavy"
)

// RefusedPushError marks a push the remote refused because it has moved.
type RefusedPushError struct{ Detail string }

func (e *RefusedPushError) Error() string { return e.Detail }

var RefusedLine = regexp.MustCompile(`(?m)^!\t[^\t]*\t\[rejected\] \((fetch first|non-fast-forward|stale info)\)`)

// PushCommand runs `git push --porcelain` and answers a *RefusedPushError when the porcelain
// status for the ref says the remote moved. Server declines, hook failures and
// transport failures do not trigger replay.
func PushCommand(ctx context.Context, root string, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", append([]string{"push", "--porcelain"}, args...)...)
	cmd.Dir = root
	cmd.Env = append(append(os.Environ(), heavy.GitEnv(ctx)...), "LC_ALL=C")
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
		return &RefusedPushError{Detail: detail}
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
