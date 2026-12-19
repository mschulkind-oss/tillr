package policy

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// DeriveProbePlan derives the smoke-check command and non-secret provenance for
// backendName from p. When routeOverride is empty and storePath holds a closing
// outcome for backendName, it prefers that closing run's route; otherwise it
// uses the backend's default route.
func DeriveProbePlan(ctx context.Context, storePath, root, backendName, routeOverride string, p *Policy) ([]string, ProbeProvenance, error) {
	if strings.TrimSpace(backendName) == "" || backendName == "command" {
		return nil, ProbeProvenance{}, drainmodel.Usagef("probe-backend requires a non-command --backend name")
	}
	if p == nil {
		return nil, ProbeProvenance{}, drainmodel.Usagef("probe-backend without -- <command> requires a backend policy (--policy or --profile)")
	}
	b, ok := p.Backends[backendName]
	if !ok {
		return nil, ProbeProvenance{}, drainmodel.Usagef("backend %q is not defined in the policy", backendName)
	}
	route := strings.TrimSpace(routeOverride)
	if route == "" && storePath != "" {
		route = closingRunRoute(ctx, storePath, backendName)
	}
	if route == "" {
		route = b.DefaultRoute()
	}
	if resolved, err := ResolveAdapterPath(root, b.Adapter); err == nil {
		b.Adapter = resolved
	}
	argv, err := b.ProbeCommand(backendName, route)
	if err != nil {
		return nil, ProbeProvenance{}, err
	}
	if len(b.Probe) > 0 && route == "" {
		route = "policy-probe"
	}
	digest := run.InputsDigest(root, backendName, b, route)
	return argv, ProbeProvenance{
		Actor:        "operator",
		Trigger:      "manual",
		InputsDigest: digest,
		Route:        route,
	}, nil
}

// ProbeBackendDerivedWith derives and runs the smoke check for backendName from
// p, recording inputs_digest and route on drain.backend-probe.
func ProbeBackendDerivedWith(ctx context.Context, storePath, root, backendName, routeOverride string, p *Policy, recordOutcomes func(context.Context, string) error) error {
	argv, prov, err := DeriveProbePlan(ctx, storePath, root, backendName, routeOverride, p)
	if err != nil {
		return err
	}
	// A quota-configured backend is reopened only by its fresh quota reading, never by the smoke check alone.
	hasQuota := len(p.Backends[backendName].Quota) > 0
	probeErr := probeBackendProvenance(ctx, storePath, root, backendName, argv, prov, recordOutcomes, !hasQuota)
	return finishQuotaProbe(ctx, storePath, root, backendName, p, hasQuota, probeErr)
}

// ProbeBackendExplicitWith runs a caller-supplied smoke check for backendName.
// When p is non-nil and backendName has a quota command, the smoke check alone
// never reopens the backend: the quota reading decides, as for a derived probe.
func ProbeBackendExplicitWith(ctx context.Context, storePath, root, backendName string, argv []string, p *Policy, recordOutcomes func(context.Context, string) error) error {
	hasQuota := p != nil && len(p.Backends[backendName].Quota) > 0
	probeErr := probeBackendProvenance(ctx, storePath, root, backendName, argv, ManualProbeProvenance(argv), recordOutcomes, !hasQuota)
	return finishQuotaProbe(ctx, storePath, root, backendName, p, hasQuota, probeErr)
}

// finishQuotaProbe refreshes the quota pool of a quota-configured backend whether
// or not the smoke check passed, so a recovered reading reopens the row and
// replaces any stale reading that still shuts the backend. It returns the probe error.
func finishQuotaProbe(ctx context.Context, storePath, root, backendName string, p *Policy, hasQuota bool, probeErr error) error {
	if !hasQuota {
		return probeErr
	}
	var mu sync.Mutex
	if err := RefreshBackendQuota(ctx, root, storePath, &mu, p, backendName, time.Now, func(string, ...any) {}); err != nil && probeErr == nil {
		return err
	}
	return probeErr
}

func closingRunRoute(ctx context.Context, storePath, backendName string) string {
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return ""
	}
	defer s.Close()
	var runID string
	_ = s.ReadTx(ctx, func(r *store.Reader) error {
		var closes bool
		var seq int64
		err := r.QueryRow(`SELECT e.seq, COALESCE(json_extract(e.payload,'$.run_id'),''), COALESCE(o.closes,0)
			FROM events e LEFT JOIN backend_outcomes o ON o.terminal_seq=e.seq
			WHERE e.kind=? AND json_extract(e.payload,'$.backend')=?
			ORDER BY e.seq DESC LIMIT 1`, run.FinishKind, backendName).Scan(&seq, &runID, &closes)
		if err != nil || !closes {
			runID = ""
			return nil
		}
		var later int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=? AND seq>? AND json_extract(payload,'$.success')=1`, BackendProbeKind, backendName, seq).Scan(&later); err == nil && later > 0 {
			runID = ""
		}
		return nil
	})
	if runID == "" {
		return ""
	}
	var route string
	_ = s.ReadTx(ctx, func(r *store.Reader) error {
		var raw string
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, run.RequestKind, runID).Scan(&raw); err == nil {
			var req run.Request
			if json.Unmarshal([]byte(raw), &req) == nil {
				route = req.Route()
			}
		}
		return nil
	})
	return route
}
