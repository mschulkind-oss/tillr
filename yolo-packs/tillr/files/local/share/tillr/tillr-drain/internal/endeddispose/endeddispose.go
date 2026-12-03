package endeddispose

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	DisposedKind = "drain.ended-work-disposed"
	PrunedKind   = "drain.ended-work-pruned"
	Prefix       = "refs/tillr/ended/"

	Promote = "promote"
	Hold    = "hold"
	Drop    = "drop"

	// Prune reasons carried by drain.ended-work-pruned.
	ReasonTrunkContains      = "trunk-contains"
	ReasonCustodyTransferred = "custody-transferred"
	ReasonDisposedDrop       = "disposed-drop"
)

func init() {
	for _, kind := range []string{DisposedKind, PrunedKind} {
		if err := event.Register(kind, "drain"); err != nil {
			panic(err)
		}
	}
}

// Disposed is drain.ended-work-disposed's payload (object_type run, object_id RunID).
type Disposed struct {
	RunID       string `json:"run_id"`
	EndedSHA    string `json:"ended_sha"`
	Disposition string `json:"disposition"`
	TargetItem  string `json:"target_item,omitempty"`
	HoldRef     string `json:"hold_ref,omitempty"`
	By          string `json:"by,omitempty"`
	Reason      string `json:"reason,omitempty"`
	Evidence    string `json:"evidence,omitempty"`
	Note        string `json:"note,omitempty"`
}

// Pruned is drain.ended-work-pruned's payload.
type Pruned struct {
	RunID       string `json:"run_id"`
	ItemID      string `json:"item_id,omitempty"`
	Ref         string `json:"ref"`
	EndedSHA    string `json:"ended_sha"`
	PruneReason string `json:"prune_reason"`
}

// ReadDisposed projects the latest disposition for each run.
func ReadDisposed(r *store.Reader) (map[string]Disposed, error) {
	events, err := r.EventsOfKind(0, DisposedKind)
	if err != nil {
		return nil, err
	}
	out := map[string]Disposed{}
	for _, e := range events {
		if e.Kind != DisposedKind {
			continue
		}
		var d Disposed
		if err := json.Unmarshal(e.Payload, &d); err != nil {
			return nil, err
		}
		out[d.RunID] = d
	}
	return out, nil
}

// ValidHoldRef reports whether ref is refs/tillr/held/<name> or refs/heads/recovery/<name>.
func ValidHoldRef(ref string) bool {
	for _, p := range []string{"refs/tillr/held/", "refs/heads/recovery/"} {
		if strings.HasPrefix(ref, p) && len(ref) > len(p) {
			return true
		}
	}
	return false
}

func gitOut(ctx context.Context, root string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...).Output()
	return strings.TrimSpace(string(out)), err
}

// AuthorizedDropActor reports whether actor may record a drop disposition under OQ-EW1.
func AuthorizedDropActor(actor string) bool {
	switch strings.TrimSpace(actor) {
	case "operator", "owner", "triage", "tillr-triage":
		return true
	default:
		return false
	}
}

// ValidDrop reports whether d is a complete, authorized drop disposition.
func ValidDrop(d Disposed) bool {
	return d.Disposition == Drop &&
		AuthorizedDropActor(d.By) &&
		strings.TrimSpace(d.Reason) != "" &&
		strings.TrimSpace(d.Evidence) != ""
}

// Request is one dispose-ended call.
type Request struct {
	Root, Store, RunID, SHA, Disposition, TargetItem, HoldRef, By, Reason, Evidence, Note string
	At                                                                                    time.Time
}

// Dispose checks the request against the repository and the store, pins a hold ref
// that does not exist yet, and appends drain.ended-work-disposed.
func Dispose(ctx context.Context, req Request) (Disposed, error) {
	var d Disposed
	if req.Root == "" || req.Store == "" || req.RunID == "" || req.SHA == "" {
		return d, fmt.Errorf("dispose-ended needs --root, --store, a run id and --sha")
	}
	if strings.ContainsAny(req.RunID, "/ \t\n") || strings.Contains(req.RunID, "..") {
		return d, fmt.Errorf("run id %q is not a plain run id", req.RunID)
	}
	if req.At.IsZero() {
		req.At = time.Now().UTC()
	}
	ended, err := gitOut(ctx, req.Root, "rev-parse", "--verify", "--quiet", Prefix+req.RunID+"^{commit}")
	if err != nil || ended == "" {
		return d, fmt.Errorf("%s%s does not name a commit", Prefix, req.RunID)
	}
	given, err := gitOut(ctx, req.Root, "rev-parse", "--verify", "--quiet", req.SHA+"^{commit}")
	if err != nil || given != ended {
		return d, fmt.Errorf("--sha %s is not the commit at %s%s (%s)", req.SHA, Prefix, req.RunID, ended)
	}
	d = Disposed{
		RunID:       req.RunID,
		EndedSHA:    ended,
		Disposition: req.Disposition,
		TargetItem:  req.TargetItem,
		HoldRef:     req.HoldRef,
		By:          strings.TrimSpace(req.By),
		Reason:      strings.TrimSpace(req.Reason),
		Evidence:    strings.TrimSpace(req.Evidence),
		Note:        req.Note,
	}
	switch req.Disposition {
	case Promote:
		if req.TargetItem == "" || req.HoldRef != "" {
			return d, fmt.Errorf("promote needs --target-item and no --hold-ref")
		}
	case Hold:
		if req.HoldRef == "" || req.TargetItem != "" {
			return d, fmt.Errorf("hold needs --hold-ref and no --target-item")
		}
		if !ValidHoldRef(req.HoldRef) {
			return d, fmt.Errorf("--hold-ref %q must be refs/tillr/held/<name> or refs/heads/recovery/<name>", req.HoldRef)
		}
		if _, err := gitOut(ctx, req.Root, "check-ref-format", req.HoldRef); err != nil {
			return d, fmt.Errorf("--hold-ref %q is not a valid ref name", req.HoldRef)
		}
	case Drop:
		if req.TargetItem != "" || req.HoldRef != "" {
			return d, fmt.Errorf("drop takes neither --target-item nor --hold-ref")
		}
		if !AuthorizedDropActor(req.By) {
			return d, fmt.Errorf("--by %q is not authorized to drop ended-item work (must be operator, owner, triage, or tillr-triage)", req.By)
		}
		if strings.TrimSpace(req.Reason) == "" {
			return d, fmt.Errorf("drop requires --reason explaining why the saved bytes may be discarded")
		}
		if strings.TrimSpace(req.Evidence) == "" {
			return d, fmt.Errorf("drop requires --evidence with diff/stat inspection proof bound to --sha")
		}
	default:
		return d, fmt.Errorf("--disposition %q must be promote, hold, or drop", req.Disposition)
	}
	s, err := store.Open(ctx, req.Store, true)
	if err != nil {
		return d, err
	}
	defer s.Close()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		switch req.Disposition {
		case Promote:
			var n int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id = ?`, req.TargetItem).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return fmt.Errorf("--target-item %s is not an item in the store", req.TargetItem)
			}
		case Hold:
			// Pin the save; an existing ref must already hold it.
			cur, _ := gitOut(ctx, req.Root, "rev-parse", "--verify", "--quiet", req.HoldRef)
			switch {
			case cur == ended:
			case cur != "":
				return fmt.Errorf("%s holds %s, not %s", req.HoldRef, cur, ended)
			default:
				if out, err := exec.CommandContext(ctx, "git", "-C", req.Root, "update-ref", req.HoldRef, ended, strings.Repeat("0", len(ended))).CombinedOutput(); err != nil {
					return fmt.Errorf("pinning %s: %v: %s", req.HoldRef, err, out)
				}
			}
		}
		body, err := json.Marshal(d)
		if err != nil {
			return err
		}
		id := req.RunID
		_, err = tx.Append(event.Event{Kind: DisposedKind, ObjectType: "run", ObjectID: &id, Payload: body, At: req.At})
		return err
	})
	return d, err
}

// RefAt reports whether ref resolves to sha.
func RefAt(ctx context.Context, root, ref, sha string) bool {
	cur, err := gitOut(ctx, root, "rev-parse", "--verify", "--quiet", ref)
	return err == nil && cur == sha
}

// TrunkContains reports whether the trunk already carries everything the save held:
// every non-deleted path of the saved commit (and of its ^2 index parent, when it has
// one) matches the trunk, and every deleted path is absent from it.
func TrunkContains(ctx context.Context, root, endedSHA, trunk string) (bool, error) {
	tip, err := gitOut(ctx, root, "rev-parse", "--verify", "--quiet", trunk+"^{commit}")
	if err != nil || tip == "" {
		return false, nil
	}
	base, err := gitOut(ctx, root, "rev-parse", "--verify", "--quiet", endedSHA+"^1")
	if err != nil {
		return false, nil
	}
	saves := []string{endedSHA}
	if idx, err := gitOut(ctx, root, "rev-parse", "--verify", "--quiet", endedSHA+"^2"); err == nil && idx != "" {
		saves = append(saves, idx)
	}
	for _, save := range saves {
		out, err := exec.CommandContext(ctx, "git", "-C", root, "diff", "--name-status", "-z", "--no-renames", base, save).Output()
		if err != nil {
			return false, err
		}
		fields := strings.Split(strings.TrimRight(string(out), "\x00"), "\x00")
		for i := 0; i+1 < len(fields); i += 2 {
			status, path := fields[i], fields[i+1]
			if strings.HasPrefix(status, "D") {
				if _, err := gitOut(ctx, root, "cat-file", "-e", tip+":"+path); err == nil {
					return false, nil
				}
				continue
			}
			cmd := exec.CommandContext(ctx, "git", "-C", root, "diff", "--quiet", save, tip, "--", path)
			if err := cmd.Run(); err != nil {
				if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
					return false, nil
				}
				return false, err
			}
		}
	}
	return true, nil
}

// ReadPrunedRuns answers the runs whose refs/tillr/ended ref a sweep deleted.
func ReadPrunedRuns(r *store.Reader) (map[string]bool, error) {
	events, err := r.EventsOfKind(0, PrunedKind)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, e := range events {
		if e.Kind != PrunedKind {
			continue
		}
		var p Pruned
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return nil, err
		}
		out[p.RunID] = true
	}
	return out, nil
}
