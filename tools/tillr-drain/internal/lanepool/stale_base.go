package lanepool

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// StaleBaseKind records that a run was staged on a base lacking a commit that made
// its item ready, so its report is about the staging and not about the item. The
// planner reads it as an interruption: the next dispatch restages the item instead
// of holding it for a retry, a design ruling or the owner.
const StaleBaseKind = "drain.stale-base"

// ReasonRestagedStaleBase is the dispatch reason of the attempt that follows one
// staged on a stale base.
const ReasonRestagedStaleBase = "restaged: the earlier run's base lacked what made the item ready"

func init() {
	if err := event.Register(StaleBaseKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// StaleBase is the payload of a drain.stale-base event.
type StaleBase struct {
	RunID           string `json:"run_id"`
	ItemID          string `json:"item_id"`
	BaseSHA         string `json:"base_sha"`
	TrunkSHA        string `json:"trunk_sha"`
	RequiredBaseSHA string `json:"required_base_sha,omitempty"`
	Lacks           string `json:"lacks"`
	ConflictID      string `json:"conflict_id,omitempty"`
}

// DispatchRecord is what drain.started recorded for a run's first dispatch.
type DispatchRecord struct {
	Seq     int64
	Base    string
	ItemID  string
	Inputs  *runhistory.RunInputs
	Present bool
}

func ReadDispatch(r *store.Reader, runID string) (DispatchRecord, error) {
	var (
		d   DispatchRecord
		raw []byte
	)
	err := r.QueryRow(`SELECT seq, payload FROM events WHERE kind=? AND object_type='run' AND object_id=? ORDER BY seq LIMIT 1`, runhistory.DispatchStartedKind, runID).Scan(&d.Seq, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return d, nil
	}
	if err != nil {
		return d, err
	}
	var work struct {
		BaseSHA  string `json:"base_sha"`
		Decision struct {
			ItemID string                `json:"item_id"`
			Inputs *runhistory.RunInputs `json:"inputs"`
		} `json:"decision"`
	}
	if err := json.Unmarshal(raw, &work); err != nil {
		return d, err
	}
	d.Base, d.ItemID, d.Inputs, d.Present = work.BaseSHA, work.Decision.ItemID, work.Decision.Inputs, true
	return d, nil
}

// ItemAsOf is the item's record as the last item event before seq wrote it: the
// fields the run's dispatch hashed, whatever sync has written since.
func ItemAsOf(r *store.Reader, itemID string, seq int64) (runhistory.BlockFields, []string, bool, error) {
	var raw []byte
	err := r.QueryRow(`SELECT payload FROM events WHERE kind IN (?, ?, ?) AND object_id=? AND seq<? ORDER BY seq DESC LIMIT 1`, item.RecordKind, item.AddKind, item.UpdateKind, itemID, seq).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return runhistory.BlockFields{}, nil, false, nil
	}
	if err != nil {
		return runhistory.BlockFields{}, nil, false, err
	}
	var payload struct {
		Title     string   `json:"title"`
		BodyRef   string   `json:"body_ref"`
		DesignDoc string   `json:"design_doc"`
		Seat      string   `json:"seat"`
		Workflow  string   `json:"workflow"`
		BlockedBy []string `json:"blocked_by"`
		After     []string `json:"after"`
		Criteria  []struct {
			ID   string `json:"criterion_id"`
			Text string `json:"text"`
		} `json:"criteria"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return runhistory.BlockFields{}, nil, false, err
	}
	f := runhistory.BlockFields{Title: payload.Title, BodyRef: payload.BodyRef, DesignDoc: payload.DesignDoc, Seat: payload.Seat, Workflow: payload.Workflow, Criteria: [][2]string{}}
	for _, c := range payload.Criteria {
		f.Criteria = append(f.Criteria, [2]string{c.ID, c.Text})
	}
	sort.Slice(f.Criteria, func(i, j int) bool { return f.Criteria[i][0] < f.Criteria[j][0] })
	deps := make([]string, 0, len(payload.BlockedBy)+len(payload.After))
	seen := make(map[string]bool, len(payload.BlockedBy)+len(payload.After))
	for _, id := range payload.BlockedBy {
		if !seen[id] {
			seen[id] = true
			deps = append(deps, id)
		}
	}
	for _, id := range payload.After {
		if !seen[id] {
			seen[id] = true
			deps = append(deps, id)
		}
	}
	return f, deps, true, nil
}

// RunBaseLacks answers what the run's recorded base is missing of the commits that
// made its item ready, read against trunk: the version of the item's own block the
// dispatch hashed, and the landing of each item it was blocked by. It names a missing
// commit only on evidence — the block version found on a trunk commit after the base,
// a landing recorded before the dispatch — so an empty answer is also the answer for
// a run whose inputs predate the record.
func RunBaseLacks(ctx context.Context, r *store.Reader, root, runID, trunk string) (StaleBase, error) {
	out := StaleBase{RunID: runID, TrunkSHA: trunk}
	d, err := ReadDispatch(r, runID)
	if err != nil || !d.Present || d.Base == "" || drainmodel.IsTrunkFixer(d.ItemID) || drainmodel.IsRemoteSyncItem(d.ItemID) {
		return out, err
	}
	out.ItemID, out.BaseSHA = d.ItemID, d.Base
	if d.Base == trunk {
		return out, nil
	}
	fields, blockers, found, err := ItemAsOf(r, d.ItemID, d.Seq)
	if err != nil || !found {
		return out, err
	}
	lacks := []string{}
	required := ""
	advanceRequired := func(candidate string) error {
		if candidate == "" {
			return nil
		}
		if required == "" || required == candidate {
			required = candidate
			return nil
		}
		newer, err := ContainsCommit(ctx, root, required, candidate)
		if err != nil {
			return err
		}
		if newer {
			required = candidate
			return nil
		}
		older, err := ContainsCommit(ctx, root, candidate, required)
		if err != nil {
			return err
		}
		if !older {
			required = trunk
		}
		return nil
	}
	cache := BlockSource{}
	if d.Inputs != nil && d.Inputs.ItemBlock != "" && fields.BodyRef != "" {
		carrier, err := BlockCarrier(ctx, root, d.Base, trunk, d.ItemID, fields, d.Inputs.ItemBlock, cache)
		if err != nil {
			return out, err
		}
		if carrier != "" {
			lacks = append(lacks, fmt.Sprintf("its block %s as dispatched (on trunk from %s)", fields.BodyRef, boundary.ShortSHA(carrier)))
			if err := advanceRequired(carrier); err != nil {
				return out, err
			}
		}
	}
	for _, blocker := range blockers {
		var landed, ref string
		err := r.QueryRow(`SELECT l.trunk_after, COALESCE(json_extract(e.payload, '$.base_ref'), '')
			FROM landings l LEFT JOIN events e ON e.seq=l.event_seq AND e.kind='land.landing'
			WHERE l.item_id=? AND l.result='landed' AND l.event_seq<? ORDER BY l.event_seq DESC LIMIT 1`, blocker, d.Seq).Scan(&landed, &ref)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return out, err
		}
		if strings.HasPrefix(ref, "refs/heads/patch/") {
			// A fork landing is delivered to its patch branch, which a trunk base never holds.
			continue
		}
		if landed, err = heavy.RewriteResolve(r, landed); err != nil {
			return out, err
		}
		onTrunk, err := ContainsCommit(ctx, root, landed, trunk)
		if err != nil || !onTrunk {
			if err != nil {
				return out, err
			}
			continue
		}
		inBase, err := ContainsCommit(ctx, root, landed, d.Base)
		if err != nil {
			return out, err
		}
		if !inBase {
			lacks = append(lacks, fmt.Sprintf("the landing of %s (%s)", blocker, boundary.ShortSHA(landed)))
			if err := advanceRequired(landed); err != nil {
				return out, err
			}
		}
	}
	out.RequiredBaseSHA = required
	out.Lacks = strings.Join(lacks, " and ")
	return out, nil
}

// BlockCarrier returns the oldest trunk commit after base whose block hashes to want,
// or "" when base already carries it or no trunk commit does: a version nobody
// committed is not one a different base could supply.
func BlockCarrier(ctx context.Context, root, base, trunk, itemID string, f runhistory.BlockFields, want string, cache BlockSource) (string, error) {
	matches := func(sha string) (bool, error) {
		body, ok, err := BlockBodyAt(ctx, root, sha, f.BodyRef, itemID, cache)
		if err != nil {
			if isItemDefinitionFault(err) {
				return false, nil
			}
			return false, err
		}
		if !ok {
			return false, nil
		}
		got, err := runhistory.ItemBlockHash(f, body)
		return got == want, err
	}
	if ok, err := matches(base); err != nil || ok {
		return "", err
	}
	file, _, _ := strings.Cut(f.BodyRef, "#")
	list, err := gatespans.HeavyGitOutput(ctx, root, "rev-list", "--reverse", base+".."+trunk, "--", file)
	if err != nil {
		return "", err
	}
	for _, sha := range strings.Fields(list) {
		if ok, err := matches(sha); err != nil || ok {
			if err != nil {
				return "", err
			}
			return sha, nil
		}
	}
	return "", nil
}

// LatestStaleBase returns the most recent drain.stale-base finding recorded for itemID.
func LatestStaleBase(r *store.Reader, itemID string) (StaleBase, bool, error) {
	var raw []byte
	err := r.QueryRow(
		`SELECT payload FROM events WHERE kind=? AND json_extract(payload, '$.item_id')=? ORDER BY seq DESC LIMIT 1`,
		StaleBaseKind, itemID,
	).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return StaleBase{}, false, nil
	}
	if err != nil {
		return StaleBase{}, false, err
	}
	var out StaleBase
	if err := json.Unmarshal(raw, &out); err != nil {
		return StaleBase{}, false, err
	}
	return out, true, nil
}

// RecordStaleBase appends the finding; it is information for the record, and the
// planner's restage is what acts on it.
func RecordStaleBase(tx *store.Tx, s StaleBase, at time.Time) error {
	return runhistory.AppendEffect(tx, StaleBaseKind, s.RunID, s, at.UTC())
}
