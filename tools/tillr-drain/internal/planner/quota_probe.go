package planner

import (
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr/store"
)

// ReadQuotaShutBackends is every backend a dispatch must skip: shut by quota or
// closed by its latest infrastructure ending.
func ReadQuotaShutBackends(r *store.Reader, at time.Time, pol *policy.Policy) (map[string]bool, error) {
	return ReadQuotaShutBackendsFrom(r, at, pol, nil)
}

func ReadQuotaShutBackendsFrom(r *store.Reader, at time.Time, pol *policy.Policy, byRun map[string]*PendingWork) (map[string]bool, error) {
	shut, err := policy.ReadQuotaOnlyShut(r, at, pol)
	if err != nil {
		return nil, err
	}
	closed, err := ReadInfrastructureClosedFrom(r, byRun)
	if err != nil {
		return nil, err
	}
	for name := range closed {
		shut[name] = true
	}
	return shut, nil
}

// ReadDispatchShut is the shut set a claim re-reads. A retry the owner authorized
// is the one dispatch to a closed backend, so it is refused by quota only.
func ReadDispatchShut(r *store.Reader, at time.Time, pol *policy.Policy, d Decision) (map[string]bool, error) {
	return ReadDispatchShutFrom(r, at, pol, d, nil)
}

func ReadDispatchShutFrom(r *store.Reader, at time.Time, pol *policy.Policy, d Decision, byRun map[string]*PendingWork) (map[string]bool, error) {
	if d.Action == drainmodel.ActionRetry {
		return policy.ReadQuotaOnlyShut(r, at, pol)
	}
	return ReadQuotaShutBackendsFrom(r, at, pol, byRun)
}
