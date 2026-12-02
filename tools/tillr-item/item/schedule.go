package item

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// ScheduleUpdate describes a targeted schedule change for SetSchedule.
type ScheduleUpdate struct {
	SetDueAt           bool
	DueAt              *int64
	SetRecurIntervalMs bool
	RecurIntervalMs    *int64
}

// SetSchedule updates only an existing item's due_at and recur_interval_ms fields.
// Only owner and whale may add, change, or clear schedule fields. An unchanged
// schedule appends no event.
func SetSchedule(ctx context.Context, tx *store.Tx, itemID string, update ScheduleUpdate, by string, at time.Time) (record.Envelope, error) {
	if itemID == "" {
		return record.Envelope{}, Usagef("an item schedule write needs an item_id")
	}
	if !isScheduleAuthority(by) {
		return record.Envelope{}, Rejectionf("schedule-authority", itemID,
			"only owner or whale may set, change, or clear schedule fields (got %q)", by)
	}
	payload, storedAt, err := readStoredItem(tx.Reader(), itemID)
	if err != nil {
		return record.Envelope{}, err
	}
	nextDue := payload.DueAt
	if update.SetDueAt {
		nextDue = update.DueAt
	}
	nextRecur := payload.RecurIntervalMs
	if update.SetRecurIntervalMs {
		nextRecur = update.RecurIntervalMs
	}
	if err := checkScheduleValues(itemID, nextDue, nextRecur); err != nil {
		return record.Envelope{}, err
	}
	if equalInt64Ptr(payload.DueAt, nextDue) && equalInt64Ptr(payload.RecurIntervalMs, nextRecur) {
		return envelopeOf(RecordKind, "item-"+itemID, storedAt, payload)
	}
	if _, err := tx.Exec(
		`UPDATE items SET due_at = ?, recur_interval_ms = ?, updated_at = ? WHERE item_id = ?`,
		nullableInt64(nextDue), nullableInt64(nextRecur), at.UnixMilli(), itemID,
	); err != nil {
		return record.Envelope{}, Internalf("scheduling item %q: %v", itemID, err)
	}
	payload.DueAt = nextDue
	payload.RecurIntervalMs = nextRecur
	payload.UpdatedAt = at.UTC().Format(time.RFC3339)
	body, err := json.Marshal(payload)
	if err != nil {
		return record.Envelope{}, Internalf("encoding the schedule update: %v", err)
	}
	seq, err := tx.Append(event.Event{Kind: UpdateKind, ObjectType: "item", ObjectID: &payload.ItemID, Payload: body, At: at})
	if err != nil {
		return record.Envelope{}, Internalf("appending the schedule update: %v", err)
	}
	if _, err := tx.Exec(`UPDATE items SET event_seq = ? WHERE item_id = ?`, seq, itemID); err != nil {
		return record.Envelope{}, Internalf("recording the event sequence: %v", err)
	}
	payload.EventSeq = seq
	return envelopeOf(RecordKind, "item-"+itemID, at, payload)
}

func isScheduleAuthority(by string) bool {
	trimmed := strings.TrimSpace(by)
	return trimmed == DecidedByOwner || trimmed == DecidedByWhale
}

func equalInt64Ptr(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func nullableInt64(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func checkScheduleValues(itemID string, dueAt, recurIntervalMs *int64) error {
	if dueAt == nil && recurIntervalMs != nil {
		return Rejectionf("recur-without-due", itemID, "recur_interval_ms requires due_at")
	}
	if recurIntervalMs != nil && *recurIntervalMs <= 0 {
		return Rejectionf("invalid-recur-interval", itemID, "recur_interval_ms must be positive, got %d", *recurIntervalMs)
	}
	return nil
}

// ParseDue parses an RFC 3339 / ISO-8601 instant or a relative duration like "+7d"
// against now, returning unix milliseconds.
func ParseDue(raw string, now time.Time) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("due time cannot be empty")
	}
	if strings.HasPrefix(s, "+") {
		ms, err := ParseScheduleDurationMs(strings.TrimPrefix(s, "+"))
		if err != nil {
			return 0, err
		}
		if ms <= 0 {
			return 0, fmt.Errorf("relative due duration %q must be positive", raw)
		}
		return now.Add(time.Duration(ms) * time.Millisecond).UnixMilli(), nil
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05-0700",
		"2006-01-02T15:04:05.999999999-0700",
		"2006-01-02",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UnixMilli(), nil
		}
	}
	return 0, fmt.Errorf("cannot parse due time %q: want RFC 3339 / ISO-8601 instant or +<duration>", raw)
}

// ParseScheduleDurationMs parses a duration such as "7d", "36h", or "1d12h" into
// milliseconds. Supports w (7d), d (24h), and Go's standard time.ParseDuration units.
func ParseScheduleDurationMs(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("duration cannot be empty")
	}
	neg := false
	if strings.HasPrefix(s, "-") {
		neg = true
		s = s[1:]
	} else if strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	if s == "" {
		return 0, fmt.Errorf("invalid duration %q", raw)
	}
	var total time.Duration
	i := 0
	for i < len(s) {
		numStart := i
		hasDigit := false
		hasDot := false
		for i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == '.') {
			if s[i] == '.' {
				if hasDot {
					return 0, fmt.Errorf("invalid duration %q", raw)
				}
				hasDot = true
			} else {
				hasDigit = true
			}
			i++
		}
		if !hasDigit || i >= len(s) {
			return 0, fmt.Errorf("invalid duration %q", raw)
		}
		numStr := s[numStart:i]
		unitStart := i
		for i < len(s) && !(s[i] >= '0' && s[i] <= '9' || s[i] == '.') {
			i++
		}
		unit := s[unitStart:i]
		switch unit {
		case "d", "w":
			val, err := strconv.ParseFloat(numStr, 64)
			if err != nil {
				return 0, fmt.Errorf("invalid duration %q: %w", raw, err)
			}
			mult := 24 * time.Hour
			if unit == "w" {
				mult = 7 * 24 * time.Hour
			}
			total += time.Duration(val * float64(mult))
		default:
			part, err := time.ParseDuration(numStr + unit)
			if err != nil {
				return 0, fmt.Errorf("invalid duration %q: %w", raw, err)
			}
			total += part
		}
	}
	if neg {
		total = -total
	}
	return total.Milliseconds(), nil
}

func formatScheduleHint(dueAt, recurIntervalMs *int64) string {
	if dueAt == nil {
		return "-"
	}
	due := time.UnixMilli(*dueAt).UTC().Format(time.RFC3339)
	if recurIntervalMs == nil {
		return due
	}
	return due + " · every " + formatShortDuration(*recurIntervalMs)
}

func formatShortDuration(ms int64) string {
	const (
		dayMs  = 24 * 60 * 60 * 1000
		hourMs = 60 * 60 * 1000
		minMs  = 60 * 1000
		secMs  = 1000
	)
	switch {
	case ms%dayMs == 0:
		return fmt.Sprintf("%dd", ms/dayMs)
	case ms%hourMs == 0:
		return fmt.Sprintf("%dh", ms/hourMs)
	case ms%minMs == 0:
		return fmt.Sprintf("%dm", ms/minMs)
	case ms%secMs == 0:
		return fmt.Sprintf("%ds", ms/secMs)
	default:
		return fmt.Sprintf("%dms", ms)
	}
}
