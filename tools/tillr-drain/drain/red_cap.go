package drain

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/redcap"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const redCapHeldKind = "drain.red-cap"

var errRedCapHeld = errors.New("landing waits on green proof at red cap")

type redCapHold struct {
	Root      string      `json:"root"`
	Store     string      `json:"store,omitempty"`
	Candidate Candidate   `json:"candidate"`
	Cap       redcap.Hold `json:"cap"`
}

func init() {
	if err := event.Register(redCapHeldKind, Utility); err != nil {
		panic(err)
	}
}

func capDeferredBy(cap *redcap.Hold) string {
	if cap == nil {
		return ""
	}
	if len(cap.FixerItems) > 0 {
		return strings.Join(cap.FixerItems, ", ")
	}
	return cap.FixerItem
}

func (h *redCapHold) current(ctx context.Context, _ *store.Reader, at time.Time) (*redcap.Hold, error) {
	ref := h.Candidate.BaseRef
	if ref == "" {
		ref = trunkBranchFor(h.Root)
	}
	if redcap.Exempt(ref, h.Candidate.ItemID) {
		return nil, nil
	}
	tip, err := heavyGitOutput(ctx, h.Root, "rev-parse", ref+"^{commit}")
	if err != nil {
		return nil, err
	}
	// The lander already found a nonempty change at ObservedTrunk. A different
	// tip may now carry that change; let the locked lander check supersession
	// once on each new tip rather than holding completed work until green moves.
	if tip != h.Candidate.ObservedTrunk {
		return nil, nil
	}
	policy, _, err := redcap.ReadGatePolicy(h.Root)
	if err != nil {
		return nil, err
	}
	if !policy.RedCap.Enabled {
		return nil, nil
	}
	dir, err := heavy.Directory(ctx, h.Root)
	if err != nil {
		return nil, err
	}
	activeChecks, _ := heavy.ReadActiveHeavyDeclarations(h.Root)
	wm, err := heavy.ReadCheckWatermarks(ctx, h.Root, dir, h.Store, activeChecks)
	if err != nil {
		return nil, err
	}
	if len(h.Cap.OverlappingChecks) > 0 {
		allGreen := true
		for _, id := range h.Cap.OverlappingChecks {
			c, ok := wm.Checks[id]
			if ok && c.Status != "green" {
				allGreen = false
				break
			}
		}
		if allGreen {
			return nil, nil
		}
	}
	if h.Candidate.BaseSHA == "" || h.Candidate.HeadSHA == "" {
		return &h.Cap, nil
	}
	diffOut, err := heavyGitOutput(ctx, h.Root, "diff-tree", "--no-commit-id", "--name-only", "-r", h.Candidate.BaseSHA, h.Candidate.HeadSHA)
	if err != nil {
		return nil, err
	}
	var scope []string
	for _, line := range strings.Split(diffOut, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			scope = append(scope, line)
		}
	}
	return redcap.CheckRepo(ctx, h.Root, h.Store, ref, tip, scope, nil, h.Candidate.ItemID, at)
}

func (l *Loop) holdRedCap(ctx context.Context, c Candidate, cap *redcap.Hold) error {
	if cap == nil {
		return Internalf("red-cap refusal for %s carries no bound or fixer evidence", c.ItemID)
	}
	if err := l.pinCandidateHead(ctx, c); err != nil {
		return err
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	at := l.cfg.Now().UTC()
	deferredBy := capDeferredBy(cap)
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), c.ItemID, "red-cap"); err != nil {
			return err
		}
		if err := appendEffect(tx, redCapHeldKind, c.RunID, redCapHold{Root: l.cfg.Root, Store: l.cfg.Store, Candidate: c, Cap: *cap}, at); err != nil {
			return err
		}
		d := Decision{ItemID: c.ItemID, LaneID: c.LaneID, RunRequest: c.Request, Seat: c.Seat, From: "candidate", Action: ActionHold, Reason: cap.Reason(), DeferredBy: deferredBy, PassID: c.TickID}
		identifyDecision(&d)
		return recordDirtyDecision(tx, d, at)
	})
	if err != nil {
		return err
	}
	l.reportf("loop: holding %s (%s)\n", c.ItemID, cap.Reason())
	return errRedCapHeld
}
