package drain

import (
	"context"

	"github.com/mschulkind-oss/tillr-drain/internal/remotepush"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	pushKindOK              = remotepush.PushKindOK
	pushKindRemoteDeclined  = remotepush.PushKindRemoteDeclined
	pushKindPatchMoveHeld   = remotepush.PushKindPatchMoveHeld
	pushKindFailed          = remotepush.PushKindFailed
	pushKindRewritten       = remotepush.PushKindRewritten
	pushKindProving         = remotepush.PushKindProving
	pushKindHeldDisabled    = remotepush.PushKindHeldDisabled
	pushKindWorktreeDirty   = remotepush.PushKindWorktreeDirty
	pushKindNFF             = remotepush.PushKindNFF
	remoteRollPending       = remotepush.RemoteRollPending
	remoteRollClaimed       = remotepush.RemoteRollClaimed
	pushKindConflictCleared = remotepush.PushKindConflictCleared
)

type (
	pushStateError      = remotepush.PushStateError
	remoteRollRange     = remotepush.RemoteRollRange
	pushRecord          = remotepush.PushRecord
	refusedPushError    = remotepush.RefusedPushError
	healResult          = remotepush.HealResult
	PushOutcome         = remotepush.PushOutcome
	openRemoteSyncStage = remotepush.OpenRemoteSyncStage
)

var (
	remoteRejectedLine = remotepush.RemoteRejectedLine
	porcelainRefLine   = remotepush.PorcelainRefLine
	refusedLine        = remotepush.RefusedLine
)

func publishedRef(remote, ref string) string {
	return remotepush.PublishedRef(remote, ref)
}

func optionalCommit(ctx context.Context, root, ref string) string {
	return remotepush.OptionalCommit(ctx, root, ref)
}

func advancePublished(ctx context.Context, root, remote, ref, sha string) error {
	return remotepush.AdvancePublished(ctx, root, remote, ref, sha)
}

func priorPublished(ctx context.Context, root, remote, ref string) string {
	return remotepush.PriorPublished(ctx, root, remote, ref)
}

func guardPublished(ctx context.Context, root, remote, ref string) (string, error) {
	return remotepush.GuardPublished(ctx, root, remote, ref)
}

func fetchPushDestination(ctx context.Context, root, remote, ref string) (string, error) {
	return remotepush.FetchPushDestination(ctx, root, remote, ref)
}

func checkPublishedAncestry(ctx context.Context, root, remote, ref, prev, tip string) error {
	return remotepush.CheckPublishedAncestry(ctx, root, remote, ref, prev, tip)
}

func awaitingRebasedProof(tip string) string {
	return remotepush.AwaitingRebasedProof(tip)
}

func pushCounts(ctx context.Context, root, remoteTip string) (green, main int) {
	return remotepush.PushCounts(ctx, root, remoteTip)
}

func isNFFPushOutput(output string) bool {
	return remotepush.IsNFFPushOutput(output)
}

func nffDetail(detail string) *pushStateError {
	return remotepush.NFFDetail(detail)
}

func pushCommand(ctx context.Context, root string, args ...string) error {
	return remotepush.PushCommand(ctx, root, args...)
}

func remoteSyncObstacleMover(kind string) (who, reason string) {
	return remotepush.RemoteSyncObstacleMover(kind)
}

func onTrunk(ctx context.Context, root, trunkRef string) bool {
	return remotepush.OnTrunk(ctx, root, trunkRef)
}

func openRemoteSyncStages(r *store.Reader) ([]openRemoteSyncStage, error) {
	return remotepush.OpenRemoteSyncStages(r)
}

func readRemoteSyncConflict(r *store.Reader, trunkRef string, st remoteSyncState, state string) (*pushStateError, error) {
	return remotepush.ReadRemoteSyncConflict(r, trunkRef, st, state)
}

func remoteSyncConflictError(st remoteSyncState, trunkRef, who, reason string) *pushStateError {
	return remotepush.RemoteSyncConflictError(st, trunkRef, who, reason)
}

func replayRemoteSyncSuffix(ctx context.Context, trunk *land.Trunk, root string, st remoteSyncState, repair, before string) (*rewriteAbsorption, *remoteSyncState, error) {
	return remotepush.ReplayRemoteSyncSuffix(ctx, trunk, root, st, repair, before)
}

func commitReplay(ctx context.Context, trunk *land.Trunk, root, tree, parent, old string) (string, error) {
	return remotepush.CommitReplay(ctx, trunk, root, tree, parent, old)
}

func remoteSyncFirstConflictParent(st remoteSyncState) string {
	return remotepush.RemoteSyncFirstConflictParent(st)
}

func remoteSyncGreen(ctx context.Context, root string, st remoteSyncState, pairs map[string]string) (string, error) {
	return remotepush.RemoteSyncGreen(ctx, root, st, pairs)
}
