package remotepush

import (
	"context"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/triage"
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

func RemoteSyncObstacleMover(kind string) (who, reason string) {
	who = "operator"
	switch kind {
	case triage.ObstacleOwner:
		who = "design"
	case triage.ObstacleAccess:
		who = "whale"
	}
	reason = kind
	if reason == "" {
		reason = "repeated or unresolved block"
	}
	return who, reason
}

func OnTrunk(ctx context.Context, root, trunkRef string) bool {
	head, err := rawGit(ctx, root, nil, "symbolic-ref", "-q", "HEAD")
	return err == nil && strings.TrimSpace(head) == "refs/heads/"+trunkRef
}
