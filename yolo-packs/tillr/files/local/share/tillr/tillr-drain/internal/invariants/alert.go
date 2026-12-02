package invariants

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// AlertKind is appended when a persistent invariant violation cannot be fixed by a
	// lane worker and requires operator action.
	AlertKind = "drain.invariant-alert"
	// AlertClearedKind is appended when a previously alerted invariant violation no longer holds.
	AlertClearedKind = "drain.invariant-alert-cleared"

	tillrModuleLine = "module github.com/mschulkind-oss/tillr"
)

func init() {
	for _, kind := range []string{AlertKind, AlertClearedKind} {
		if err := event.Register(kind, "drain"); err != nil {
			panic(err)
		}
	}
}

// CheckKinds are the five invariant kinds checked by the drain loop.
var CheckKinds = []string{
	KindWorktreeMissing,
	KindLockDead,
	KindRunDead,
	KindBlockedCycle,
	KindIdleLane,
}

// Key uniquely identifies an invariant violation by kind and subject.
type Key struct {
	Kind    string
	Subject string
}

// Tracker suppresses loop-cleared transient violations on first sight and lets them act
// only if the same (kind, subject) persists across a full pass.
type Tracker struct {
	pass uint64
	seen map[Key]uint64
}

// AdvancePass records that one full loop pass has completed.
func (t *Tracker) AdvancePass() {
	t.pass++
}

// Filter returns the violations that should act at the current pass. Non-transient
// violations pass through immediately; transient violations are suppressed on first sight
// and emitted only when observed again at a strictly later pass.
func (t *Tracker) Filter(violations []Violation) []Violation {
	if t.seen == nil {
		t.seen = map[Key]uint64{}
	}
	active := make(map[Key]bool, len(violations))
	var out []Violation
	for _, v := range violations {
		k := Key{Kind: v.Kind, Subject: v.Subject}
		active[k] = true
		if !v.Transient {
			delete(t.seen, k)
			out = append(out, v)
			continue
		}
		first, ok := t.seen[k]
		if !ok {
			t.seen[k] = t.pass
			continue
		}
		if t.pass > first {
			out = append(out, v)
		}
	}
	for k := range t.seen {
		if !active[k] {
			delete(t.seen, k)
		}
	}
	return out
}

// IsTillrSourceRepo reports whether root holds tillr's own source
// (tools/tillr/go.mod declaring module github.com/mschulkind-oss/tillr).
func IsTillrSourceRepo(root string) bool {
	if root == "" {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(root, "tools", "tillr", "go.mod"))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) == tillrModuleLine {
			return true
		}
		if strings.TrimSpace(line) != "" && !strings.HasPrefix(strings.TrimSpace(line), "//") {
			return false
		}
	}
	return false
}

// ShouldFileDefect reports whether a violation files a defect-* build item.
func ShouldFileDefect(tillrSource bool, kind string) bool {
	if !tillrSource {
		return false
	}
	switch kind {
	case KindRunDead, KindIdleLane, KindClosedStore:
		return true
	default:
		return false
	}
}

// ShouldAlert reports whether a violation emits a drain.invariant-alert operator alert.
func ShouldAlert(tillrSource bool, kind string) bool {
	if !tillrSource {
		return true
	}
	switch kind {
	case KindWorktreeMissing, KindLockDead, KindBlockedCycle, KindClosedStore:
		return true
	default:
		return false
	}
}

// Remedy returns the concrete operator remedy command from Section 5.5 for v.
func Remedy(v Violation, root, storePath string) string {
	r := root
	if r == "" {
		r = "<root>"
	}
	s := storePath
	if s == "" {
		s = "<store>"
	}
	switch v.Kind {
	case KindWorktreeMissing:
		if strings.Contains(v.Observed, "; locked ") {
			return fmt.Sprintf("Inspect `git -C %s worktree list --porcelain` (if owned by another tool, remove with that tool's command); otherwise `git -C %s worktree unlock %s && git -C %s worktree prune`", r, r, v.Subject, r)
		}
		return fmt.Sprintf("Inspect `git -C %s worktree list --porcelain` (if owned by another tool, remove with that tool's command); otherwise `git -C %s worktree prune`", r, r)
	case KindLockDead:
		return fmt.Sprintf("`git -C %s worktree unlock %s` (followed by `git -C %s worktree prune` if absent on disk, or `git -C %s worktree remove --force %s` if the lane is abandoned)", r, v.Subject, r, r, v.Subject)
	case KindBlockedCycle:
		itemID, blockerID := parseCycleEdge(v)
		return fmt.Sprintf("`tillr item dep --store %s --item %s --remove %s`", s, itemID, blockerID)
	case KindRunDead:
		itemID := "<item-id>"
		if len(v.Stalled) > 0 && v.Stalled[0] != "" {
			itemID = v.Stalled[0]
		}
		return fmt.Sprintf("`tillr drain why %s --store %s`, then after verifying no process is live: `tillr item state --store %s --item %s --state in-queue --by operator --reason \"reclaim dead run %s\" --now <RFC3339>`", itemID, s, s, itemID, v.Subject)
	case KindIdleLane:
		return fmt.Sprintf("`tillr drain why %s --store %s`, and if no hold explains the skip, `tillr drain restart --root %s`", v.Subject, s, r)
	case KindClosedStore:
		return fmt.Sprintf("`tillr drain stop --root %s` (or `kill <pid>` if the closed store prevents reading the stop request), then start a fresh loop with `tillr drain loop --root %s` or let `tillr drain keep` restart it", r, r)
	default:
		return fmt.Sprintf("Inspect %s (%s) in %s", v.Kind, v.Subject, s)
	}
}

func parseCycleEdge(v Violation) (string, string) {
	const prefix = "blocked_by edges lead around to themselves: "
	if rest, ok := strings.CutPrefix(v.Observed, prefix); ok {
		first := strings.SplitN(rest, "; ", 2)[0]
		if parts := strings.SplitN(first, " blocked_by ", 2); len(parts) == 2 {
			return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
		}
	}
	if len(v.Stalled) >= 2 {
		return v.Stalled[0], v.Stalled[1]
	}
	if len(v.Stalled) == 1 {
		return v.Stalled[0], v.Stalled[0]
	}
	return "<id>", "<blocker>"
}

// AlertPayload is the JSON payload of drain.invariant-alert.
type AlertPayload struct {
	Kind     string `json:"kind"`
	Subject  string `json:"subject"`
	Observed string `json:"observed"`
	Remedy   string `json:"remedy"`
}

// AlertClearedPayload is the JSON payload of drain.invariant-alert-cleared.
type AlertClearedPayload struct {
	Kind    string `json:"kind"`
	Subject string `json:"subject"`
}

// Routing configures how invariant violations are routed between defect items and
// operator alerts.
type Routing struct {
	Root         string
	Filing       Filing
	ManagedKinds []string
}

// Routed describes the actions taken by Route.
type Routed struct {
	Filed   []Filed
	Alerted []Violation
	Cleared []AlertClearedPayload
}

// Route routes violations per D-OD8: persistent tillr-code defects in a tillr-source
// repository file deduplicated defect-* items, while host/Git/store/external-tool
// states, closed-store restart notices, and all findings in consumer repositories emit
// deduplicated drain.invariant-alert (and drain.invariant-alert-cleared once gone).
func Route(ctx context.Context, r Routing, violations []Violation) (Routed, error) {
	var out Routed
	tillrSource := IsTillrSourceRepo(r.Root)
	var toFile, toAlert []Violation
	for _, v := range violations {
		if ShouldFileDefect(tillrSource, v.Kind) {
			toFile = append(toFile, v)
		}
		if ShouldAlert(tillrSource, v.Kind) {
			toAlert = append(toAlert, v)
		}
	}
	if len(toFile) > 0 {
		filed, err := File(ctx, r.Filing, toFile)
		if err != nil {
			return out, err
		}
		out.Filed = filed
	}
	managed := r.ManagedKinds
	if len(managed) == 0 {
		managed = CheckKinds
	}
	alerted, cleared, err := SyncAlerts(ctx, r.Filing.Store, r.Root, r.Filing.Now, managed, toAlert)
	if err != nil {
		return out, err
	}
	out.Alerted = alerted
	out.Cleared = cleared
	return out, nil
}

type openAlert struct {
	objectID string
	kind     string
	subject  string
}

// SyncAlerts emits deduplicated drain.invariant-alert events for active violations and
// drain.invariant-alert-cleared for previously open alerts in managedKinds that no
// longer hold.
func SyncAlerts(ctx context.Context, storePath, root string, at time.Time, managedKinds []string, active []Violation) ([]Violation, []AlertClearedPayload, error) {
	if storePath == "" {
		return nil, nil, nil
	}
	if _, err := os.Stat(storePath); err != nil {
		return nil, nil, nil
	}
	managed := make(map[string]bool, len(managedKinds))
	for _, k := range managedKinds {
		managed[k] = true
	}
	want := make(map[string]Violation, len(active))
	for _, v := range active {
		want[v.AlertID()] = v
	}

	rs, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return nil, nil, err
	}
	var open map[string]openAlert
	err = rs.ReadTx(ctx, func(rd *store.Reader) error {
		if !tableExists(rd, "events") {
			return nil
		}
		var err error
		open, err = loadOpenAlerts(rd)
		return err
	})
	rs.Close()
	if err != nil {
		return nil, nil, err
	}
	if open == nil {
		return nil, nil, nil
	}

	needWrite := false
	for id := range want {
		if _, isOpen := open[id]; !isOpen {
			needWrite = true
			break
		}
	}
	if !needWrite {
		for id, oa := range open {
			if managed[oa.kind] {
				if _, stillActive := want[id]; !stillActive {
					needWrite = true
					break
				}
			}
		}
	}
	if !needWrite {
		return nil, nil, nil
	}

	ws, err := store.Open(ctx, storePath, true)
	if err != nil {
		return nil, nil, err
	}
	defer ws.Close()
	var alerted []Violation
	var cleared []AlertClearedPayload
	err = ws.WriteTx(ctx, func(tx *store.Tx) error {
		curOpen, err := loadOpenAlerts(tx.Reader())
		if err != nil {
			return err
		}
		for _, v := range active {
			id := v.AlertID()
			if _, isOpen := curOpen[id]; isOpen {
				continue
			}
			body, err := json.Marshal(AlertPayload{
				Kind:     v.Kind,
				Subject:  v.Subject,
				Observed: v.Observed,
				Remedy:   Remedy(v, root, storePath),
			})
			if err != nil {
				return err
			}
			oid := id
			if _, err := tx.Append(event.Event{
				Kind:       AlertKind,
				ObjectType: "invariant",
				ObjectID:   &oid,
				Payload:    body,
				At:         at.UTC(),
			}); err != nil {
				return err
			}
			alerted = append(alerted, v)
		}
		for id, oa := range curOpen {
			if !managed[oa.kind] {
				continue
			}
			if _, stillActive := want[id]; stillActive {
				continue
			}
			p := AlertClearedPayload{Kind: oa.kind, Subject: oa.subject}
			body, err := json.Marshal(p)
			if err != nil {
				return err
			}
			oid := id
			if _, err := tx.Append(event.Event{
				Kind:       AlertClearedKind,
				ObjectType: "invariant",
				ObjectID:   &oid,
				Payload:    body,
				At:         at.UTC(),
			}); err != nil {
				return err
			}
			cleared = append(cleared, p)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return alerted, cleared, nil
}

func loadOpenAlerts(q interface {
	Query(string, ...any) (*sql.Rows, error)
}) (map[string]openAlert, error) {
	rows, err := q.Query(`SELECT object_id, payload FROM events e WHERE object_type = 'invariant' AND kind = ?1 AND seq = (
		SELECT max(seq) FROM events WHERE object_type = 'invariant' AND object_id = e.object_id AND kind IN (?1, ?2)
	) ORDER BY seq`, AlertKind, AlertClearedKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]openAlert{}
	for rows.Next() {
		var oid string
		var raw []byte
		if err := rows.Scan(&oid, &raw); err != nil {
			return nil, err
		}
		var p AlertPayload
		_ = json.Unmarshal(raw, &p)
		if p.Kind == "" {
			if k, s, ok := strings.Cut(oid, ":"); ok {
				p.Kind, p.Subject = k, s
			}
		}
		out[oid] = openAlert{objectID: oid, kind: p.Kind, subject: p.Subject}
	}
	return out, rows.Err()
}
