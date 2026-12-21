package remotepush

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/event"
)

const (
	PushKindOK             = "push-ok"
	PushKindRemoteDeclined = "push-remote-declined"
	PushKindPatchMoveHeld  = "push-patch-move-held"
	PushKindFailed         = "push-failed"
	PushKindRewritten      = "remote-rewritten"
	PushKindProving        = "remote-sync-proving"
	PushKindHeldDisabled   = "push-held-disabled"
	PushKindWorktreeDirty  = "remote-sync-worktree-dirty"
	PushKindNFF            = "remote-sync-non-fast-forward"
)

const (
	RemoteRollPending = "drain.remote-roll-pending"
	RemoteRollClaimed = "drain.remote-roll-claimed"
)

func init() {
	for _, kind := range []string{RemoteRollPending, RemoteRollClaimed} {
		if err := event.Register(kind, drainmodel.Utility); err != nil {
			panic(err)
		}
	}
}

// PushStateError records what the push reported without changing its detail for older readers.
type PushStateError struct {
	Kind, Detail           string
	RemoteTip, PreviousTip string
	RebasedTip             string
	ResetTarget            string
	NoRefLine              bool
	Escalated              string
	cause                  error
}

func (e *PushStateError) Error() string { return e.Detail }
func (e *PushStateError) Unwrap() error { return e.cause }

type RemoteRollRange struct {
	Base string `json:"base"`
}

type PushRecord struct {
	Kind        string `json:"kind"`
	Since       string `json:"since_ts"`
	ResetTarget string `json:"reset_target"`
}

var (
	RemoteRejectedLine = regexp.MustCompile(`(?m)^!\t[^\t]*\t\[remote rejected\]`)
	PorcelainRefLine   = regexp.MustCompile(`(?m)^[ +\-*=!]\t[^\t]*:[^\t]*\t`)
)

func rawGit(ctx context.Context, dir string, stdin []byte, args ...string) (string, error) {
	if err := boundary.CheckRefsTillrWrite(dir, args); err != nil {
		return "", err
	}
	out, err := fixer.RawGit(ctx, dir, stdin, args...)
	return out, drainmodel.WrapFixerError(err)
}

func trunkAncestor(ctx context.Context, root, old, tip string) (bool, error) {
	ok, err := fixer.TrunkAncestor(ctx, root, old, tip)
	return ok, drainmodel.WrapFixerError(err)
}

// PublishedRef names the published pointer of a remote branch.
func PublishedRef(remote, ref string) string {
	return land.PublishedRefPrefix + remote + "/" + strings.TrimPrefix(ref, "refs/heads/")
}

// OptionalCommit answers the commit a ref names, or "" when it cannot be resolved.
func OptionalCommit(ctx context.Context, root, ref string) string {
	out, err := rawGit(ctx, root, nil, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// AdvancePublished is the only writer of the published pointer. A tip confirmed
// by a fetch or a successful push may be stale by the time we record it.
func AdvancePublished(ctx context.Context, root, remote, ref, sha string) error {
	pointer := PublishedRef(remote, ref)
	cur := OptionalCommit(ctx, root, pointer)
	for cur != sha {
		if cur != "" {
			if forward, err := trunkAncestor(ctx, root, cur, sha); err != nil || !forward {
				return err
			}
		}
		// An empty old value requires the pointer not to exist. If another
		// writer won the swap, check ancestry against its value before retrying.
		_, err := rawGit(ctx, root, nil, "update-ref", "--no-deref", pointer, sha, cur)
		if err == nil {
			return nil
		}
		next := OptionalCommit(ctx, root, pointer)
		if next == cur || ctx.Err() != nil {
			return fmt.Errorf("recording %s as the published pointer failed: %w", boundary.ShortSHA(sha), err)
		}
		cur = next
	}
	return nil
}

// PriorPublished uses the tracking ref until this clone has a published pointer.
func PriorPublished(ctx context.Context, root, remote, ref string) string {
	if sha := OptionalCommit(ctx, root, PublishedRef(remote, ref)); sha != "" {
		return sha
	}
	return OptionalCommit(ctx, root, "refs/remotes/"+remote+"/"+strings.TrimPrefix(ref, "refs/heads/"))
}

func GuardPublished(ctx context.Context, root, remote, ref string) (string, error) {
	prev := PriorPublished(ctx, root, remote, ref)
	if prev == "" {
		return "", nil
	}
	tip, err := FetchPushDestination(ctx, root, remote, ref)
	if err != nil {
		return "", err
	}
	if err := CheckPublishedAncestry(ctx, root, remote, ref, prev, tip); err != nil {
		return "", err
	}
	if err := AdvancePublished(ctx, root, remote, ref, tip); err != nil {
		return "", err
	}
	return tip, nil
}

func FetchPushDestination(ctx context.Context, root, remote, ref string) (string, error) {
	// Fetch only into FETCH_HEAD: a rejected observation must not replace the
	// tracking fallback or change any other ref.
	if _, err := rawGit(ctx, root, nil, "fetch", "--refmap=", "--no-tags", "--no-prune", "--no-recurse-submodules", "--", remote, ref); err != nil {
		return "", &PushStateError{Kind: PushKindFailed, Detail: fmt.Sprintf("fetching %s %s failed: %v", remote, ref, err)}
	}
	out, err := rawGit(ctx, root, nil, "rev-parse", "--verify", "FETCH_HEAD^{commit}")
	if err != nil {
		return "", &PushStateError{Kind: PushKindFailed, Detail: err.Error()}
	}
	return strings.TrimSpace(out), nil
}

func CheckPublishedAncestry(ctx context.Context, root, remote, ref, prev, tip string) error {
	if prev == "" {
		return nil
	}
	forward, err := trunkAncestor(ctx, root, prev, tip)
	if err != nil {
		return &PushStateError{Kind: PushKindFailed, Detail: err.Error()}
	}
	if forward {
		return nil
	}
	branch := strings.TrimPrefix(ref, "refs/heads/")
	return &PushStateError{Kind: PushKindRewritten, RemoteTip: tip, PreviousTip: prev, Escalated: "operator",
		Detail: fmt.Sprintf("remote-rewritten: %s/%s was force-pushed (%s -> %s); automatic pushes stopped so the commits it dropped are not published again.\nmover: operator; reconcile force-pushed %s/%s (%s -> %s). Nothing was changed",
			remote, branch, boundary.ShortSHA(prev), boundary.ShortSHA(tip), remote, branch, boundary.ShortSHA(prev), boundary.ShortSHA(tip))}
}

func AwaitingRebasedProof(tip string) string {
	return "mover: the heavy runner; prove rebased tip " + boundary.ShortSHA(tip) + " before pushing"
}

// PushCounts counts what the known remote tip lacks, or returns -1 for an unknown count.
func PushCounts(ctx context.Context, root, remoteTip string) (green, main int) {
	count := func(ref string) int {
		if remoteTip == "" {
			return -1
		}
		out, err := rawGit(ctx, root, nil, "rev-list", "--count", remoteTip+".."+ref, "--")
		if err != nil {
			return -1
		}
		n, err := strconv.Atoi(strings.TrimSpace(out))
		if err != nil {
			return -1
		}
		return n
	}
	return count(gatespans.GreenRef), count("refs/heads/" + lanepool.TrunkBranchFor(root))
}
