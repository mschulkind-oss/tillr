package stager

import (
	"encoding/json"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/remotesync"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	ForkDriftCheck      = remotesync.ForkDriftCheck
	ForkRebaseKind      = "drain.fork-rebase-request"
	ForkDriftNoticeKind = "drain.fork-drift-inherited"
	ForkRebasePrefix    = remotesync.ForkRebasePrefix
	ForkRebaseCriterion = "rebase-release"
)

func init() {
	for _, kind := range []string{ForkRebaseKind, ForkDriftNoticeKind} {
		if err := event.Register(kind, drainmodel.Utility); err != nil {
			panic(err)
		}
	}
}

func IsForkRebaseItem(id string) bool { return remotesync.IsForkRebaseItem(id) }

type ForkObservation = remotesync.ForkObservation

var ForkCommitPattern = remotesync.ForkCommitPattern

func ReadForkConflicts(path string) (observations map[string]ForkObservation, unfinished, unansweredFork bool) {
	return remotesync.ReadForkConflicts(path)
}

func ReadForkConflictsWith(path string, classify func(checkresult.Observation) checkresult.Result) (observations map[string]ForkObservation, unfinished, unansweredFork bool) {
	return remotesync.ReadForkConflictsWith(path, classify)
}

func ReplayForkConflict(check, text string) (ForkObservation, bool) {
	return remotesync.ReplayForkConflict(check, text)
}

func ReadForkRebaseState(r *store.Reader, o ForkObservation) (open string, last ForkObservation, seenRef string, foundRef bool, err error) {
	events, err := r.EventsOfKind(0, ForkRebaseKind)
	if err != nil {
		return "", ForkObservation{}, "", false, err
	}
	for _, e := range events {
		if e.Kind != ForkRebaseKind {
			continue
		}
		var prev ForkObservation
		if err := json.Unmarshal(e.Payload, &prev); err != nil {
			return "", ForkObservation{}, "", false, err
		}
		if prev.Fork != o.Fork {
			continue
		}
		seen := *e.ObjectID
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, seen).Scan(&state); err != nil {
			return "", ForkObservation{}, "", false, err
		}
		active := state != drainmodel.StateLanded && state != "resolved-elsewhere" && state != "closed"
		if active {
			open, last = seen, prev
		}
		if prev.Ref == o.Ref {
			if active {
				seenRef = seen
			}
			return open, last, seenRef, true, nil
		}
	}
	return open, last, "", false, nil
}
