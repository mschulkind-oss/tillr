package holdalert

import (
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// HeldKind is appended when an item's hold first takes an operator-moved reason.
	HeldKind = "drain.operator-hold"
	// ClearedKind is appended when the item leaves that hold.
	ClearedKind = "drain.operator-hold-cleared"

	itemFaultHeld      = "drain.item-fault"
	itemFaultCleared   = "drain.item-fault-cleared"
	obstacleHeld       = "drain.obstacle-hold"
	obstacleCleared    = "drain.obstacle-hold-cleared"
	actionHold         = "hold"
	obstacleReasonBase = "obstacle-"
)

func init() {
	for _, kind := range []string{HeldKind, ClearedKind} {
		if err := event.Register(kind, "drain"); err != nil {
			panic(err)
		}
	}
}

// Excluded names the reasons an existing shipped rule already alerts on, with that rule.
// A hold with one of these reasons never records HeldKind. A hold backed by an active
// drain.item-fault or drain.obstacle-hold event is excluded too, whatever its reason,
// because drain-item-fault and drain-obstacle-hold alert on those events.
var Excluded = map[string]string{
	"judge-unreadable":       "drain-judge-unreadable",
	"gate-stalled":           "gate-drain-stalls and gate-repeated-stall",
	"adapter-refused":        "run-adapter-fault",
	"backend-closed":         "drain-backend-closed",
	"backend-window":         "drain-backend-closed (a recorded quota reset, not an operator hold)",
	"condition-wait":         "condition-unprobed-open",
	"condition-probe-failed": "condition-probe-failed",
}

// Hold is one operator-moved hold: the reason and the mover holdrules names for it.
type Hold struct{ Reason, Mover string }

// Classify answers the operator hold a recorded reason is, and whether it is one: its
// class is "needs you" or "needs a cause", or its mover names the operator or the owner.
// Excluded reasons and obstacle reasons answer false.
func Classify(reason string) (Hold, bool) {
	if strings.HasPrefix(reason, obstacleReasonBase) {
		return Hold{}, false
	}
	for name := range Excluded {
		if reason == name || strings.HasPrefix(reason, name+": ") {
			return Hold{}, false
		}
	}
	rule := holdrules.For(reason)
	mover := strings.ToLower(rule.Mover)
	if rule.Class == "needs you" || rule.Class == "needs a cause" ||
		strings.HasPrefix(mover, "operator") || strings.HasPrefix(mover, "owner") {
		return Hold{Reason: reason, Mover: rule.Mover}, true
	}
	return Hold{}, false
}

type payload struct {
	ItemID string `json:"item_id"`
	Reason string `json:"reason"`
	Mover  string `json:"mover,omitempty"`
	Class  string `json:"class,omitempty"`
}

// Observe records one item's decision inside the tick's transaction. A hold decision with
// an operator-moved reason appends HeldKind unless that same reason is already active for
// the item; any other decision appends ClearedKind if a hold is active. A repeat of an
// unchanged hold, or of an unheld item, writes nothing.
func Observe(tx *store.Tx, itemID, action, reason string, at time.Time) error {
	active, activeReason, err := current(tx, itemID)
	if err != nil {
		return err
	}
	hold, operator := Classify(reason)
	if action == actionHold && operator {
		covered, err := covered(tx, itemID)
		if err != nil {
			return err
		}
		if covered {
			operator = false
		}
	}
	if action != actionHold || !operator {
		if active {
			return appendEvent(tx, ClearedKind, payload{ItemID: itemID, Reason: activeReason}, itemID, at)
		}
		return nil
	}
	if active && activeReason == hold.Reason {
		return nil
	}
	return appendEvent(tx, HeldKind, payload{ItemID: itemID, Reason: hold.Reason, Mover: hold.Mover, Class: holdrules.For(reason).Class}, itemID, at)
}

func appendEvent(tx *store.Tx, kind string, p payload, itemID string, at time.Time) error {
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = tx.Append(event.Event{Kind: kind, ObjectType: "item", ObjectID: &itemID, Payload: body, At: at.UTC()})
	return err
}

// current answers whether the item's latest operator-hold event is a hold, and its reason.
func current(tx *store.Tx, itemID string) (bool, string, error) {
	var kind string
	var reason sql.NullString
	err := tx.QueryRow(`SELECT kind, json_extract(payload,'$.reason') FROM events
WHERE object_type = 'item' AND object_id = ? AND kind IN (?, ?) ORDER BY seq DESC LIMIT 1`,
		itemID, HeldKind, ClearedKind).Scan(&kind, &reason)
	if err == sql.ErrNoRows {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	return kind == HeldKind, reason.String, nil
}

// covered reports whether an item fault or obstacle hold is active for the item, which a
// shipped rule already alerts on.
func covered(tx reader, itemID string) (bool, error) {
	var n int
	err := tx.QueryRow(`SELECT
 (SELECT count(*) FROM (SELECT kind FROM events WHERE object_type = 'item' AND object_id = ? AND kind IN (?, ?) ORDER BY seq DESC LIMIT 1) WHERE kind = ?) +
 (SELECT count(*) FROM (SELECT kind FROM events WHERE object_type = 'item' AND object_id = ? AND kind IN (?, ?) ORDER BY seq DESC LIMIT 1) WHERE kind = ?)`,
		itemID, itemFaultHeld, itemFaultCleared, itemFaultHeld,
		itemID, obstacleHeld, obstacleCleared, obstacleHeld).Scan(&n)
	return n > 0, err
}
