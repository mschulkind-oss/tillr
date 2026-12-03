package drain

import (
	"context"
	"errors"
	"fmt"
	boundaryPkg "github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/settings"
)

// PushOutcome is the recorded result of a synchronous publication turn.
type PushOutcome struct {
	Action string `json:"action"`
	What   string `json:"what"`
	Kind   string `json:"kind"`
	Tip    string `json:"tip,omitempty"`
	Detail string `json:"detail,omitempty"`
	Mover  string `json:"escalated_mover,omitempty"`
	OK     bool   `json:"ok"`
}

func (l *Loop) escalateRemoteSyncPushState(ctx context.Context, itemID, who, reason string) {
	st, ok, err := l.readRemoteSyncState(ctx, itemID)
	if err != nil || !ok {
		return
	}
	l.recordPush(ctx, l.postLandingSettings().Push.What, st.OldTrunk, remoteSyncConflictError(st, l.trunkRef(), who, reason))
}

func remoteSyncObstacleMover(kind string) (who, reason string) {
	who = "operator"
	if kind == ObstacleOwner || kind == ObstacleAccess {
		who = "owner"
	}
	reason = kind
	if reason == "" {
		reason = "repeated or unresolved block"
	}
	return who, reason
}

// PushOnce uses the loop's publication and locked replay paths. The loop owns deployment.
func PushOnce(ctx context.Context, root, storePath string) (PushOutcome, error) {
	defer boundaryPkg.EnterLoop()() // an operator face writes refs/tillr as the loop (D-LS8)
	root, err := filepath.Abs(root)
	if err != nil {
		return PushOutcome{}, err
	}
	cfg, err := settings.Read(root)
	if err != nil {
		return PushOutcome{}, err
	}
	if _, err := os.Stat(storePath); err != nil {
		return PushOutcome{}, err
	}
	l := &Loop{cfg: LoopConfig{Root: root, Store: storePath, Now: time.Now, Report: io.Discard, PostLanding: cfg}}
	replay, err := l.recoverRemoteSyncReplay(ctx)
	if err != nil {
		return PushOutcome{}, err
	}
	if replay != nil {
		if cfg.Push.What == settings.PushAfterPostGate {
			l.publishRemoteSyncReplay(ctx, replay.Candidate.ItemID, replay.publication())
		} else {
			l.maybeRollAfterRemoteSync(ctx, replay.publication())
		}
	}
	var tip string
	switch p := cfg.Push; p.What {
	case settings.PushTip, settings.PushAfterLand:
		tip, err = l.pushTipOnce(ctx, p)
	case settings.PushAfterPostGate:
		tip, err = l.pushGreenOnce(ctx, p)
	}
	return l.recordPush(ctx, cfg.Push.What, tip, err)
}

func (l *Loop) pushTipOnce(ctx context.Context, p settings.Push) (string, error) {
	if l.cfg.Store != "" {
		tip := optionalCommit(ctx, l.cfg.Root, "refs/heads/"+trunkBranchFor(l.cfg.Root))
		green, _ := heavyGreen(ctx, l.cfg.Root)
		if tip != "" && green != "" && tip != green {
			unrecorded, err := l.unrecordedTrunkCommits(ctx, green, tip)
			if err != nil {
				l.reportf("loop: could not check landing records for %s..%s: %v\n", shortSHA(green), shortSHA(tip), err)
			} else {
				for _, sha := range unrecorded {
					l.recordUnrecordedTrunkCommit(ctx, sha)
				}
			}
		}
	}
	tip, err := pushTrunkResult(ctx, l.cfg.Root, p)
	var refused *refusedPushError
	if errors.As(err, &refused) {
		if _, err = l.healRefusedPushResult(ctx, p, err); err == nil {
			return pushTrunkResult(ctx, l.cfg.Root, p)
		}
	}
	return tip, err
}

func (l *Loop) pushGreenOnce(ctx context.Context, p settings.Push) (string, error) {
	if p.HoldWhileDisabled {
		if green, held := l.disabledHold(ctx); held != nil || green == "" {
			return green, held
		}
	}
	green, err := pushGreenChecked(ctx, l.cfg.Root, p, l.greenProofHold)
	var refused *refusedPushError
	if errors.As(err, &refused) {
		res, err := l.healRefusedPushResult(ctx, p, err)
		if err == nil {
			l.maybeRollAfterRemoteSync(ctx, res)
			err = &pushStateError{kind: pushKindProving, remoteTip: res.remoteTip, rebasedTip: res.newTip,
				detail: fmt.Sprintf("the remote had moved: %d unpublished commits were rebased onto it; %s", res.replayed, awaitingRebasedProof(res.newTip))}
		}
		return green, err
	}
	return green, err
}

func onTrunk(ctx context.Context, root, trunkRef string) bool {
	head, err := rawGit(ctx, root, nil, "symbolic-ref", "-q", "HEAD")
	return err == nil && strings.TrimSpace(head) == "refs/heads/"+trunkRef
}

// Only a previously blocked push can be woken by a pass. Checking for clearance
// uses local state; the actual push turn fetches and revalidates under the usual replay rules.
func (l *Loop) maybeRecoverClearedPushHold(ctx context.Context) {
	p, root := l.postLandingSettings().Push, l.cfg.Root
	if (p.What != settings.PushAfterPostGate && p.What != settings.PushTip && p.What != settings.PushAfterLand) || l.pushAction.busy() || l.cfg.Store == "" {
		return
	}
	last := l.lastPushRecord(ctx)
	switch last.Kind {
	case pushKindPatchMoveHeld:
		if l.patchMoveHeld(ctx) {
			return
		}
	case pushKindWorktreeDirty:
		if !onTrunk(ctx, root, l.trunkRef()) || last.ResetTarget == "" || optionalCommit(ctx, root, "MERGE_HEAD") != "" {
			return
		}
		// Test the two-tree checkout that reset --keep would do, without writing
		// the index or worktree. Unrelated local changes don't block the move.
		if _, err := rawGit(ctx, root, nil, "read-tree", "--dry-run", "-m", "-u", "HEAD", last.ResetTarget); err != nil {
			return
		}
	default:
		return
	}
	l.triggerPushNow(context.WithoutCancel(ctx))
}

func (l *Loop) triggerPushNow(ctx context.Context) {
	p := l.postLandingSettings().Push
	if !HasUnpublishedCommits(ctx, l.cfg.Root, p) {
		return
	}
	switch p.What {
	case settings.PushAfterPostGate:
		l.afterGreen(ctx, "hold-cleared")
	case settings.PushTip, settings.PushAfterLand:
		if tip := optionalCommit(ctx, l.cfg.Root, "refs/heads/"+l.trunkRef()); tip != "" {
			l.submitTipPush(ctx, p, tip)
		}
	}
}

// HasUnpublishedCommits reports whether the configured publication tip is ahead of the known remote tip.
func HasUnpublishedCommits(ctx context.Context, root string, p settings.Push) bool {
	remote, ref, err := pushDestination(ctx, root, p)
	if err != nil {
		return false
	}
	green, main := pushCounts(ctx, root, priorPublished(ctx, root, remote, ref))
	return p.What == settings.PushAfterPostGate && green > 0 || (p.What == settings.PushTip || p.What == settings.PushAfterLand) && main > 0
}

// disabledHold applies [push] hold_while_disabled: the proved commit is held, with the
// count of listed tests, while its disabled-test list names any. A list that cannot be
// read also holds, since the push cannot say it is empty. The proved pointer is untouched.
func (l *Loop) disabledHold(ctx context.Context) (string, error) {
	green, err := heavyGreen(ctx, l.cfg.Root)
	if err != nil || green == "" {
		return green, err
	}
	list, err := disabledListAt(ctx, l.cfg.Root, green, filepath.ToSlash(l.postLandingSettings().DisabledTestsPath()))
	if err != nil {
		return green, &pushStateError{kind: pushKindHeldDisabled, detail: "push held: the disabled-test list at the proved commit cannot be read: " + err.Error()}
	}
	if n := len(list.Disabled); n > 0 {
		noun := "tests"
		if n == 1 {
			noun = "test"
		}
		return green, &pushStateError{kind: pushKindHeldDisabled, detail: fmt.Sprintf("held by [push] hold_while_disabled: %d disabled %s", n, noun)}
	}
	return green, nil
}
