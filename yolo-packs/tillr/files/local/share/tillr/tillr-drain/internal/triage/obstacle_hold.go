package triage

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func init() {
	for _, kind := range []string{obstacles.HeldKind, obstacles.ClearedKind} {
		if err := event.Register(kind, drainmodel.Utility); err != nil {
			panic(err)
		}
	}
}

// ReadObstacleHolds reads active obstacle holds and their cleared reasons.
func ReadObstacleHolds(r *store.Reader) (map[string]obstacles.Hold, map[string]string, error) {
	return obstacles.Read(r)
}

// ReadObstacleHoldsForItems reads obstacle holds scoped to itemIDs and runIDs.
func ReadObstacleHoldsForItems(r *store.Reader, itemIDs, runIDs []string) (map[string]obstacles.Hold, map[string]string, error) {
	return obstacles.ReadForItems(r, itemIDs, runIDs)
}

// TrunkObstacleKind classifies a trunk obstacle's CHECKS field.
type TrunkObstacleKind int

const (
	TrunkObstacleInvalid TrunkObstacleKind = iota
	TrunkObstacleProofChecks
	TrunkObstaclePlainCommand
)

// TrunkObstacleCheck is the classification result for a trunk obstacle.
type TrunkObstacleCheck struct {
	Kind        TrunkObstacleKind
	Entries     []string
	ProofChecks []string
	Evidence    string
	Rejected    []RejectedTrunkCheck
}

// splitTrunkCheckEntry checks whether entry begins with a known check ID from
// proof or other. If so, it returns (id, trailingWords, true); otherwise ("", "", false).
func splitTrunkCheckEntry(entry string, proof map[string]bool, other map[string]string) (id, rest string, known bool) {
	fields := strings.Fields(entry)
	if len(fields) == 0 {
		return "", "", false
	}
	first := fields[0]
	cand := strings.Trim(first, "`")
	if proof[cand] || other[cand] != "" {
		return cand, strings.TrimSpace(entry[len(first):]), true
	}
	trimmed := strings.TrimRight(cand, ":;")
	if trimmed != "" && (proof[trimmed] || other[trimmed] != "") {
		return trimmed, strings.TrimSpace(entry[len(first):]), true
	}
	return "", "", false
}

// ClassifyTrunkObstacle classifies the entries in a trunk obstacle's CHECKS field:
//   - TrunkObstacleProofChecks: every entry begins with a check the trunk proof runs
//     (keeping any trailing prose as Evidence);
//   - TrunkObstaclePlainCommand: at least one entry is a plain command outside the
//     gate's checks, and no entry is an unknown check id, non-proof gate check, or prose;
//   - TrunkObstacleInvalid: empty CHECKS or at least one rejected entry, each with its reason.
func ClassifyTrunkObstacle(obs Obstacle, proof map[string]bool, other map[string]string) TrunkObstacleCheck {
	entries := obs.TrunkCheckEntries()
	if len(entries) == 0 {
		return TrunkObstacleCheck{
			Kind:     TrunkObstacleInvalid,
			Rejected: []RejectedTrunkCheck{{Reason: "no checks named"}},
		}
	}
	allGate := make(map[string]bool, len(proof)+len(other))
	for id := range proof {
		allGate[id] = true
	}
	for id := range other {
		allGate[id] = true
	}
	var proofChecks, plainCommands, evidence []string
	var rejected []RejectedTrunkCheck
	for _, entry := range entries {
		if id, rest, known := splitTrunkCheckEntry(entry, proof, other); known {
			if proof[id] {
				proofChecks = append(proofChecks, id)
				if rest != "" {
					evidence = append(evidence, rest)
				}
			} else {
				rejected = append(rejected, RejectedTrunkCheck{
					Entry:  entry,
					Reason: "gate check (" + other[id] + "), not a trunk proof check",
				})
			}
			continue
		}
		switch {
		case ObstacleCheckID.MatchString(entry):
			rejected = append(rejected, RejectedTrunkCheck{
				Entry:  entry,
				Reason: "unknown check id",
			})
		case LooksLikePlainCommand(entry, allGate):
			plainCommands = append(plainCommands, entry)
		default:
			rejected = append(rejected, RejectedTrunkCheck{
				Entry:  entry,
				Reason: "not a check id or command",
			})
		}
	}
	if len(rejected) > 0 {
		return TrunkObstacleCheck{
			Kind:     TrunkObstacleInvalid,
			Entries:  entries,
			Rejected: rejected,
		}
	}
	if len(plainCommands) > 0 {
		return TrunkObstacleCheck{
			Kind:    TrunkObstaclePlainCommand,
			Entries: entries,
		}
	}
	return TrunkObstacleCheck{
		Kind:        TrunkObstacleProofChecks,
		Entries:     entries,
		ProofChecks: proofChecks,
		Evidence:    strings.Join(evidence, "\n"),
	}
}

// AccessMissingEntries splits an access obstacle's MISSING field into trimmed entries.
func AccessMissingEntries(raw string) []string {
	var out []string
	for _, entry := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' }) {
		if item := strings.Trim(strings.TrimSpace(entry), "`\"'"); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// ExistingInDir answers whether entry names an existing path inside dir.
func ExistingInDir(dir, entry string) bool {
	if dir == "" {
		return false
	}
	var resolved string
	if filepath.IsAbs(entry) {
		clean := filepath.Clean(entry)
		rel, err := filepath.Rel(dir, clean)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(filepath.ToSlash(rel), "../") {
			return false
		}
		resolved = clean
	} else {
		clean := filepath.Clean(entry)
		if clean == "." || clean == ".." || strings.HasPrefix(filepath.ToSlash(clean), "../") {
			return false
		}
		resolved = filepath.Join(dir, clean)
	}
	_, err := os.Stat(resolved)
	return err == nil
}

// InvalidAccessObstacleDetail builds the worker refusal detail for an invalid access obstacle.
func InvalidAccessObstacleDetail(obs Obstacle, reason string) string {
	return "The run's access obstacle did not name missing access outside the repository in MISSING: " + obs.Field("MISSING") +
		" (" + reason + "). Use `access` only for credentials, subscriptions, spending limits, or host settings outside the repository; use `trunk` when the base is red on a trunk check, `tooling` when an in-repository tool or harness is defective, or `definition` when the item's words contradict the tree. " + ObstacleContract
}

// ObstacleProofPassed answers whether proof p covers all provable checks after seen.
func ObstacleProofPassed(p fixer.CheckProof, checks []string, seen int64, provableChecks func([]string) []string) bool {
	if p.Whole && p.ProvedAt.UnixMilli() <= seen {
		return false
	}
	needed := provableChecks(checks)
	if len(needed) == 0 {
		return p.Whole && p.ProvedAt.UnixMilli() > seen
	}
	for _, check := range needed {
		if at, ok := p.At[check]; ok && at.UnixMilli() > seen {
			continue
		}
		matched := false
		if !strings.Contains(check, "/") {
			prefix := check + "/"
			for k, at := range p.At {
				if strings.HasPrefix(k, prefix) && at.UnixMilli() > seen {
					matched = true
					break
				}
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

// ReleaseTrunkHoldDeps supplies the trunk and proof readers needed by ReleaseTrunkObstacleHolds.
type ReleaseTrunkHoldDeps struct {
	Root                string
	Store               string
	LaneBaseMode        string
	Now                 func() time.Time
	RegisterStore       func(root, storePath string)
	ReadProofs          func(ctx context.Context, root string) ([]fixer.CheckProof, error)
	ReadLostCommit      func(r *store.Reader) (string, error)
	ProvedLaneBase      func(ctx context.Context, root, mode string) (string, error)
	ResolveCommit       func(ctx context.Context, root, sha string) (string, error)
	ProofPastRed        func(ctx context.Context, root, lost, red, proofCommit string) (bool, error)
	ContainsCommit      func(ctx context.Context, root, ancestor, tip string) (bool, error)
	ProvableChecks      func(checks []string) []string
	DecoupleHeavyChecks bool
	AllHeavyChecks      func(ctx context.Context, checks []string) (bool, error)
}

// ReleaseTrunkObstacleHolds clears active trunk obstacle holds once trunk proof has passed their checks,
// or immediately when DecoupleHeavyChecks is true and all named checks are decoupled heavy checks.
func ReleaseTrunkObstacleHolds(ctx context.Context, deps ReleaseTrunkHoldDeps) error {
	if deps.Root == "" {
		return nil
	}
	deps.RegisterStore(deps.Root, deps.Store)
	proofs, err := deps.ReadProofs(ctx, deps.Root)
	if err != nil {
		return err
	}
	if len(proofs) == 0 && !deps.DecoupleHeavyChecks {
		return nil
	}
	s, err := store.Open(ctx, deps.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()

	var holds []obstacles.Hold
	var lost string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		lost, err = deps.ReadLostCommit(r)
		if err != nil {
			return err
		}
		active, _, err := obstacles.Read(r)
		if err != nil {
			return err
		}
		for _, h := range active {
			if h.Kind == ObstacleTrunk && h.Mover == "drain" && len(h.Checks) > 0 {
				holds = append(holds, h)
			}
		}
		return nil
	}); err != nil || len(holds) == 0 {
		return err
	}

	green := ""
	if len(proofs) > 0 {
		green, err = deps.ProvedLaneBase(ctx, deps.Root, deps.LaneBaseMode)
		if err != nil {
			return err
		}
	}

	type release struct {
		hold   obstacles.Hold
		reason string
	}
	var ready []release
	for _, h := range holds {
		if deps.DecoupleHeavyChecks && deps.AllHeavyChecks != nil {
			allHeavy, err := deps.AllHeavyChecks(ctx, h.Checks)
			if err != nil {
				return err
			}
			if allHeavy {
				ready = append(ready, release{hold: h, reason: "decoupled heavy check in normal mode"})
				continue
			}
		}
		if len(proofs) == 0 {
			continue
		}
		redCommit := ""
		if h.BaseSHA != "" {
			redCommit, err = deps.ResolveCommit(ctx, deps.Root, h.BaseSHA)
			if err != nil {
				return err
			}
		}
		for _, p := range proofs {
			if !ObstacleProofPassed(p, h.Checks, h.AtMS, deps.ProvableChecks) {
				continue
			}
			if redCommit != "" {
				ok, err := deps.ProofPastRed(ctx, deps.Root, lost, redCommit, p.Commit)
				if err != nil {
					return err
				}
				if !ok {
					continue
				}
			}
			if green != "" {
				ok, err := deps.ContainsCommit(ctx, deps.Root, p.Commit, green)
				if err != nil {
					return err
				}
				if !ok {
					continue
				}
			}
			ready = append(ready, release{hold: h, reason: p.Describe(deps.ProvableChecks(h.Checks))})
			break
		}
	}
	if len(ready) == 0 {
		return nil
	}

	at := deps.Now().UTC()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		active, _, err := obstacles.Read(tx.Reader())
		if err != nil {
			return err
		}
		for _, rel := range ready {
			cur, ok := active[rel.hold.ItemID]
			if !ok || cur.Seq != rel.hold.Seq {
				continue
			}
			body, err := json.Marshal(obstacles.ClearPayload{
				ItemID: rel.hold.ItemID,
				RunID:  rel.hold.RunID,
				Reason: rel.reason,
			})
			if err != nil {
				return err
			}
			id := rel.hold.ItemID
			if _, err := tx.Append(event.Event{
				Kind:       obstacles.ClearedKind,
				ObjectType: "item",
				ObjectID:   &id,
				Payload:    body,
				At:         at,
			}); err != nil {
				return err
			}
		}
		return nil
	})
}
