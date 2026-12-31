package lanepool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

// The lane conditions a staging refusal names. A lane-owned refusal is about the lane's own
// state, never the item offered it: the next item offered that lane would be refused the
// same way, so the lane — not the item — leaves rotation.

const (
	// LaneRefusedKind records a lane taken out of rotation, once per condition: its
	// object is the lane, and its payload is LaneRefusal.
	LaneRefusedKind = "drain.lane-refused"
	// LaneRestoredKind records that lane back in rotation: it staged again.
	LaneRestoredKind = "drain.lane-restored"
)

// LaneRecheckInterval is how long an unchanged lane stays out of rotation before the loop
// stages it again to see whether the condition still holds. A lane whose HEAD, branch or
// status changes is re-checked on the next pass instead.
const LaneRecheckInterval = 10 * time.Minute

func init() {
	for _, kind := range []string{LaneRefusedKind, LaneRestoredKind} {
		if err := event.Register(kind, drainmodel.Utility); err != nil {
			panic(err)
		}
	}
}

// LaneRefusalError is a staging refusal the lane's own state caused. It keeps the external
// exit class a face answering one item reports, and adds what an operator needs: the lane,
// the condition and the remedy.
type LaneRefusalError struct {
	*drainmodel.ExitError
	LaneID string
	Reason string
	Remedy string
	LeftBy string
	// EndedRunID is the ended run whose marked processes held the lane, set only for a
	// lane-run-children-live refusal whose run is known.
	EndedRunID    string
	ExcludedRunID string
}

func (e *LaneRefusalError) Unwrap() error { return e.ExitError }

// LaneRefusalf is the lane-refusal constructor.
func LaneRefusalf(lane, reason, remedy, format string, args ...any) error {
	return &LaneRefusalError{
		ExitError: &drainmodel.ExitError{Code: record.ExitExternal, Msg: fmt.Sprintf(format, args...)},
		LaneID:    lane, Reason: reason, Remedy: remedy,
	}
}

// UnlandedLaneRefusal is refuseUnlandedCommit's refusal.
func UnlandedLaneRefusal(lane, sha, base string) error {
	return LaneRefusalf(lane, drainmodel.ReasonLaneUnlandedChange,
		"land the change, or reset the lane deliberately (tillr-drain README, \"Resetting a lane\")",
		"lane %s holds a change nobody landed: %s is not on the base %s, and staging does not reset a candidate. Land it, or reset the lane deliberately",
		lane, sha, base)
}

func AsLaneRefusal(err error) *LaneRefusalError {
	var e *LaneRefusalError
	if errors.As(err, &e) {
		return e
	}
	return nil
}

// LaneRefusal is drain.lane-refused's payload.
// Existing drain.lane-refused events carried only lane_id, reason, detail and remedy;
// left_by is the single added field attributing which run/item left the work, while
// drain.lane-restored ({"lane_id": lane}) remains unchanged.
type LaneRefusal struct {
	LaneID string `json:"lane_id"`
	Reason string `json:"reason"`
	Detail string `json:"detail"`
	Remedy string `json:"remedy"`
	LeftBy string `json:"left_by"`
	// EndedRunID is omitted unless the reason is lane-run-children-live and the run is known.
	EndedRunID string `json:"ended_run_id,omitempty"`
	// UntrackedFile is populated for lane-holds-uncommitted-work when an untracked path (?? <path>) caused the refusal.
	UntrackedFile string `json:"untracked_file,omitempty"`
}

// LaneCondition is one lane's refusal as this loop session knows it. Out is whether the lane
// is out of rotation now; a condition stays known after a re-check puts the lane back, so a
// re-check that refuses the same way records nothing new.
type LaneCondition struct {
	Reason, Detail, Remedy, LeftBy string
	EndedRunID                     string
	Fingerprint                    string
	At                             time.Time
	Out                            bool
	// Recorded is whether this exact condition is already a drain.lane-refused event, and
	// Printed whether this session has printed its line.
	Recorded, Printed bool
}

// LaneProber is a Stager that can answer whether a lane's own state still refuses staging,
// without a claim, a run or a write. It reports the lane-owned refusal, or nil when the lane
// would stage.
type LaneProber interface {
	ProbeLane(ctx context.Context, lane, base string) error
}

// LaneWorktreeClean answers whether lane's worktree (and target, if different) exists
// and has empty git status. It reads with optional locks off, so it never writes the index.
func LaneWorktreeClean(ctx context.Context, worktree, target string) bool {
	if _, err := os.Stat(worktree); err != nil {
		return false
	}
	cleanDir := func(dir string) bool {
		cmd := exec.CommandContext(ctx, "git", "-C", dir, "status", "--porcelain", "--untracked-files=all")
		subprocenv.Git(nil, "").WithSet("GIT_OPTIONAL_LOCKS", "0").Apply(cmd)
		out, err := cmd.Output()
		return err == nil && strings.TrimSpace(string(out)) == ""
	}
	if !cleanDir(worktree) {
		return false
	}
	if target != worktree {
		if _, err := os.Stat(target); err == nil && !cleanDir(target) {
			return false
		}
	}
	return true
}

// LoadLaneConditionEvents reads the store's drain.lane-refused and drain.lane-restored
// events to seed active lane conditions.
func LoadLaneConditionEvents(ctx context.Context, storePath string) (map[string]*LaneCondition, error) {
	conditions := map[string]*LaneCondition{}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT kind, object_id, payload FROM events WHERE kind IN (?, ?) AND object_type = 'lane' ORDER BY seq`, LaneRefusedKind, LaneRestoredKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var kind, lane string
			var raw []byte
			if err := rows.Scan(&kind, &lane, &raw); err != nil {
				return err
			}
			if kind == LaneRestoredKind {
				delete(conditions, lane)
				continue
			}
			var p LaneRefusal
			if err := json.Unmarshal(raw, &p); err != nil {
				return err
			}
			conditions[lane] = &LaneCondition{Reason: p.Reason, Detail: p.Detail, Remedy: p.Remedy, LeftBy: p.LeftBy, EndedRunID: p.EndedRunID, Recorded: true}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return conditions, nil
}

// LaneFingerprint is what a re-check compares: the lane worktree's HEAD and status,
// lane branch, and any other worktree holding that branch. It reads with optional locks
// off, so a fingerprint never writes the index.
func LaneFingerprint(ctx context.Context, root, worktree, branch string, branchHolder func(ctx context.Context, repo, branch, target string) (string, error)) string {
	read := func(dir string, args ...string) string {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
		subprocenv.Git(nil, "").WithSet("GIT_OPTIONAL_LOCKS", "0").Apply(cmd)
		out, err := cmd.Output()
		if err != nil {
			return "error"
		}
		return strings.TrimSpace(string(out))
	}
	holder, err := branchHolder(ctx, root, branch, worktree)
	if err != nil {
		holder = "error"
	}
	return strings.Join([]string{
		read(worktree, "rev-parse", "HEAD"),
		read(worktree, "status", "--porcelain"),
		read(root, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch),
		holder,
	}, "\x00")
}

// AppendLaneEvent appends one event whose object is a lane.
func AppendLaneEvent(ctx context.Context, storePath, kind, lane string, payload any, at time.Time) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		return err
	}
	defer s.Close()
	id := lane
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: kind, ObjectType: "lane", ObjectID: &id, Payload: body, At: at})
		return err
	})
}

func FormatLeftBy(runID, itemID string) string {
	runID = strings.TrimSpace(runID)
	itemID = strings.TrimSpace(itemID)
	switch {
	case runID != "" && itemID != "":
		return fmt.Sprintf("%s (%s)", runID, itemID)
	case runID != "":
		return runID
	case itemID != "":
		return itemID
	default:
		return "unknown"
	}
}

func ResolveLaneLeftBy(ctx context.Context, storePath, lane, excludedRunID string) string {
	if storePath == "" || lane == "" {
		return "unknown"
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return "unknown"
	}
	defer s.Close()
	var runID, itemID string
	_ = s.ReadTx(ctx, func(r *store.Reader) error {
		runID, itemID = LookupLaneLeftBy(r, lane, excludedRunID)
		return nil
	})
	return FormatLeftBy(runID, itemID)
}

func LookupLaneLeftBy(r *store.Reader, lane, excludedRunID string) (string, string) {
	var runID, itemID string
	err := r.QueryRow(
		`SELECT run_id, COALESCE(item_id, '') FROM runs WHERE lane_id = ? AND (? = '' OR run_id != ?) ORDER BY event_seq DESC, rowid DESC LIMIT 1`,
		lane, excludedRunID, excludedRunID,
	).Scan(&runID, &itemID)
	if err == nil && (runID != "" || itemID != "") {
		return runID, itemID
	}

	rows, err := r.Query(
		`SELECT payload FROM events WHERE kind = ? AND object_type = 'lane' AND object_id = ? ORDER BY seq DESC`,
		run.AllocateKind, lane,
	)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			if scanErr := rows.Scan(&raw); scanErr != nil {
				break
			}
			var p struct {
				RunID  string `json:"run_id"`
				ItemID string `json:"item_id"`
			}
			if jsonErr := json.Unmarshal(raw, &p); jsonErr != nil {
				continue
			}
			if excludedRunID != "" && p.RunID == excludedRunID {
				continue
			}
			if p.RunID != "" || p.ItemID != "" {
				return p.RunID, p.ItemID
			}
		}
	}

	runID, itemID = "", ""
	err = r.QueryRow(
		`SELECT COALESCE(run_id, ''), item_id FROM dispatches WHERE lane_id = ? AND (? = '' OR COALESCE(run_id, '') != ?) ORDER BY dispatched_at DESC, rowid DESC LIMIT 1`,
		lane, excludedRunID, excludedRunID,
	).Scan(&runID, &itemID)
	if err == nil && (runID != "" || itemID != "") {
		return runID, itemID
	}

	return "", ""
}

func ResolveRunLeftBy(ctx context.Context, storePath, lane, runID string) string {
	if runID == "" {
		return "unknown"
	}
	if storePath == "" {
		return FormatLeftBy(runID, "")
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return FormatLeftBy(runID, "")
	}
	defer s.Close()
	var itemID string
	_ = s.ReadTx(ctx, func(r *store.Reader) error {
		itemID = LookupRunItemID(r, lane, runID)
		return nil
	})
	return FormatLeftBy(runID, itemID)
}

func LookupRunItemID(r *store.Reader, lane, runID string) string {
	if runID == "" {
		return ""
	}
	var itemID string
	if err := r.QueryRow(`SELECT COALESCE(item_id, '') FROM runs WHERE run_id = ? LIMIT 1`, runID).Scan(&itemID); err == nil && itemID != "" {
		return itemID
	}
	rows, err := r.Query(
		`SELECT payload FROM events WHERE kind = ? AND object_type = 'lane' AND object_id = ? ORDER BY seq DESC`,
		run.AllocateKind, lane,
	)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			if scanErr := rows.Scan(&raw); scanErr != nil {
				break
			}
			var p struct {
				RunID  string `json:"run_id"`
				ItemID string `json:"item_id"`
			}
			if jsonErr := json.Unmarshal(raw, &p); jsonErr != nil {
				continue
			}
			if p.RunID == runID && p.ItemID != "" {
				return p.ItemID
			}
		}
	}
	if err := r.QueryRow(
		`SELECT item_id FROM dispatches WHERE run_id = ? ORDER BY dispatched_at DESC, rowid DESC LIMIT 1`,
		runID,
	).Scan(&itemID); err == nil && itemID != "" {
		return itemID
	}
	return ""
}
