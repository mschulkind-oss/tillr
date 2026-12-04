package mechanic

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/restart"
	"github.com/mschulkind-oss/tillr/store"
)

// RestartPerRunLimit is how many restart requests one mechanic run may file per candidate digest.
const RestartPerRunLimit = 1

// RestartOptions carries one `restart --role drain --by mechanic` invocation.
type RestartOptions struct {
	StorePath     string
	Role          string
	Reason        string
	MechanicRunID string
	// Candidate names the binary that should replace the running loop.
	Candidate func(ctx context.Context) (string, error)
	At        time.Time
}

func (o RestartOptions) refuse(ctx context.Context, digest, reason string) error {
	_ = RecordAction(ctx, o.StorePath, ActionPayload{
		MechanicRunID: o.MechanicRunID,
		Ability:       AbilityRequestRestart,
		Outcome:       OutcomeRefused,
		UsageInRun:    -1,
		LimitInRun:    RestartPerRunLimit,
		Reason:        reason,
		Targets:       digestTargets(digest),
	})
	return drainmodel.Usagef("%s", reason)
}

func digestTargets(digest string) []string {
	if digest == "" {
		return nil
	}
	return []string{"sha256:" + digest}
}

// RequestRestart files a drain restart request for the mechanic. It refuses (exit 2) any
// role but drain, a missing reason or run id, a candidate that already is the running
// build (already-current), and a second request by the same run for the same digest.
func RequestRestart(ctx context.Context, opts RestartOptions) (restart.Request, error) {
	if opts.MechanicRunID == "" {
		opts.MechanicRunID = os.Getenv("TILLR_RUN_ID")
	}
	if opts.At.IsZero() {
		opts.At = time.Now()
	}
	if opts.Role != restart.RoleDrain {
		return restart.Request{}, opts.refuse(ctx, "", fmt.Sprintf("restart --by mechanic may only request role %q, not %q", restart.RoleDrain, opts.Role))
	}
	if strings.TrimSpace(opts.MechanicRunID) == "" {
		return restart.Request{}, opts.refuse(ctx, "", "restart --by mechanic requires --mechanic-run-id <run-id> (or TILLR_RUN_ID)")
	}
	if strings.TrimSpace(opts.Reason) == "" {
		return restart.Request{}, opts.refuse(ctx, "", "restart --by mechanic requires --reason <text>")
	}
	if opts.Candidate == nil {
		return restart.Request{}, drainmodel.Internalf("restart --by mechanic has no candidate resolver")
	}
	path, err := opts.Candidate(ctx)
	if err != nil {
		return restart.Request{}, opts.refuse(ctx, "", err.Error())
	}
	digest := restart.FileDigest(path)
	if digest == "" {
		return restart.Request{}, opts.refuse(ctx, "", fmt.Sprintf("cannot hash the candidate binary %s", path))
	}
	s, err := store.OpenRead(ctx, opts.StorePath)
	if err != nil {
		return restart.Request{}, err
	}
	var running *restart.BuildFact
	var dup int
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		if running, err = restart.ReadBuild(r, restart.RoleDrain); err != nil {
			return err
		}
		return r.QueryRow(
			`SELECT COUNT(*) FROM events WHERE kind = ?
			   AND json_extract(payload, '$.run_id') = ?
			   AND json_extract(payload, '$.candidate_binary_digest') = ?`,
			restart.RequestKind, opts.MechanicRunID, digest,
		).Scan(&dup)
	})
	s.Close()
	if err != nil {
		return restart.Request{}, err
	}
	if running != nil && running.Digest == digest {
		return restart.Request{}, opts.refuse(ctx, digest, "already-current: the running loop already is the candidate binary")
	}
	if dup >= RestartPerRunLimit {
		return restart.Request{}, opts.refuse(ctx, digest, "this mechanic run already requested a restart for that candidate binary")
	}
	req, err := restart.FileRequest(ctx, opts.StorePath, restart.Request{
		Role:            restart.RoleDrain,
		By:              "mechanic",
		Why:             opts.Reason,
		RequestedBy:     "mechanic",
		RunID:           opts.MechanicRunID,
		Reason:          opts.Reason,
		CandidateDigest: digest,
	}, opts.At)
	if err != nil {
		return restart.Request{}, err
	}
	if err := RecordAction(ctx, opts.StorePath, ActionPayload{
		MechanicRunID: opts.MechanicRunID,
		Ability:       AbilityRequestRestart,
		Outcome:       OutcomeOK,
		UsageInRun:    -1,
		LimitInRun:    RestartPerRunLimit,
		Reason:        opts.Reason,
		Targets:       digestTargets(digest),
		LinkedIDs:     []string{req.ID},
	}); err != nil {
		return restart.Request{}, err
	}
	return req, nil
}
