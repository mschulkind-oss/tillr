package diagnosis

import (
	"database/sql"
	"sort"
	"strings"
	"time"
)

// Hold reasons the diagnosis admission rules produce. They are spelled here and
// mirrored as drainmodel constants so the hold-rule contract names them.
const (
	// ReasonTicketHeld is an item whose last run failed and whose fingerprint's
	// ticket has not cleared (D-FD1). The stored condition is the ticket reference.
	ReasonTicketHeld = "diagnosis-ticket-held"
	// ReasonFleetSuspended is a lane refused because T3 tripped on its inputs_hash.
	ReasonFleetSuspended = "diagnosis-fleet-suspended"
)

// TicketStatusOpen is the status of a ticket that still holds its items.
const TicketStatusOpen = "open"

// ConditionKind names how a ticket's clearing condition is checked.
type ConditionKind string

const (
	// ConditionUnstated holds until the ticket itself closes; a stated duration
	// with nothing to check is treated as unstated.
	ConditionUnstated   ConditionKind = ""
	ConditionFieldPair  ConditionKind = "field"
	ConditionRetryAfter ConditionKind = "retry-after"
	ConditionQuotaReset ConditionKind = "quota-reset"
	ConditionLockHolder ConditionKind = "lock-holder"
)

// Condition is a parsed clearing condition.
type Condition struct {
	Kind ConditionKind
	// Fields maps a named input field to its value when the failure happened
	// (ConditionFieldPair); a change in any named field clears the hold.
	Fields map[string]string
	// Until is the time the source stated (retry-after, quota-reset).
	Until time.Time
	// Holder names the live holder of a lock (lock-holder).
	Holder string
}

// ParseCondition reads the stored clearing_condition text:
//
//	field:<name>@<value-at-failure>;<name>@<value>   named field change
//	retry-after:<RFC3339>                             Retry-After instant
//	quota-reset:<RFC3339>                             provider-quoted reset
//	lock-holder:<name>                                named live holder
//
// Anything else, including a bare duration such as "duration:10m", is unstated.
func ParseCondition(s string) Condition {
	kind, rest, ok := strings.Cut(strings.TrimSpace(s), ":")
	if !ok {
		return Condition{}
	}
	rest = strings.TrimSpace(rest)
	switch ConditionKind(kind) {
	case ConditionFieldPair:
		fields := map[string]string{}
		for _, part := range strings.Split(rest, ";") {
			name, val, _ := strings.Cut(part, "@")
			if name = strings.TrimSpace(name); name != "" {
				fields[name] = strings.TrimSpace(val)
			}
		}
		if len(fields) == 0 {
			return Condition{}
		}
		return Condition{Kind: ConditionFieldPair, Fields: fields}
	case ConditionRetryAfter, ConditionQuotaReset:
		t, err := time.Parse(time.RFC3339, rest)
		if err != nil {
			return Condition{}
		}
		return Condition{Kind: ConditionKind(kind), Until: t}
	case ConditionLockHolder:
		if rest == "" {
			return Condition{}
		}
		return Condition{Kind: ConditionLockHolder, Holder: rest}
	}
	return Condition{}
}

// Ticket is a diagnosis ticket row, keyed by fingerprint.
type Ticket struct {
	Fingerprint         string
	Status              string
	ClearingCondition   string
	SuspendedInputsHash string
	OpenedAt            int64
}

// Observation is one failure_observations row.
type Observation struct {
	ItemID         string
	Fingerprint    string
	InputsHash     string
	DrainSessionID string
	RecordedAt     int64
}

// Facts are the checkable current facts a clearing condition is tested against.
type Facts struct {
	Now         time.Time
	Fields      map[string]string
	LiveHolders map[string]bool
}

// ConditionClear reports whether c is verified clear against f. An unstated
// condition is never clear: only the ticket closing releases it.
func ConditionClear(c Condition, f Facts) bool {
	switch c.Kind {
	case ConditionFieldPair:
		for name, was := range c.Fields {
			if now, ok := f.Fields[name]; ok && now != was {
				return true
			}
		}
	case ConditionRetryAfter, ConditionQuotaReset:
		return !f.Now.Before(c.Until)
	case ConditionLockHolder:
		return !f.LiveHolders[c.Holder]
	}
	return false
}

// Admission is the verdict for one failed item.
type Admission struct {
	Admit bool
	// Reason is the hold reason when Admit is false.
	Reason string
	// TicketRef is the fingerprint of the ticket holding the item.
	TicketRef string
	// Diagnose marks a repeat fingerprint after a verified-clear wait: the
	// failure is diagnosed, not waited out again.
	Diagnose bool
}

// Admit applies the admission rule of design Section 3 to an item whose last
// run failed with obs, under the fingerprint's ticket (nil when none exists).
// attempts counts the item's observations of this fingerprint since the ticket
// opened; two or more mean it was admitted once already and failed the same way.
func Admit(obs Observation, ticket *Ticket, attempts int, f Facts) Admission {
	if ticket == nil || ticket.Status != TicketStatusOpen {
		return Admission{Admit: true}
	}
	held := Admission{Reason: ReasonTicketHeld, TicketRef: ticket.Fingerprint}
	if attempts >= 2 {
		held.Diagnose = true
		return held
	}
	if ConditionClear(ParseCondition(ticket.ClearingCondition), f) {
		return Admission{Admit: true, TicketRef: ticket.Fingerprint}
	}
	return held
}

// SuspendedBy returns the open ticket that suspended inputsHash, if any. T3
// tripped there: no further lane is admitted under that hash until the ticket
// clears.
func SuspendedBy(inputsHash string, tickets []Ticket) (Ticket, bool) {
	if inputsHash == "" {
		return Ticket{}, false
	}
	for _, t := range tickets {
		if t.Status == TicketStatusOpen && t.SuspendedInputsHash == inputsHash {
			return t, true
		}
	}
	return Ticket{}, false
}

// State is the stored diagnosis state admission reads.
type State struct {
	Tickets map[string]Ticket
	// Last is each item's most recent failure observation.
	Last map[string]Observation
	// Attempts counts observations by item and fingerprint since the ticket opened.
	Attempts map[string]int
}

// Querier is the read side of the store.
type Querier interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

// Load reads open tickets and each item's last failure observation, and detects
// T3 fleet recurrence (>= FleetRecurrenceThreshold distinct items sharing a
// fingerprint in drainSessionID, or the active drain_sessions row if empty).
func Load(r Querier, drainSessionID string) (State, error) {
	st := State{Tickets: map[string]Ticket{}, Last: map[string]Observation{}, Attempts: map[string]int{}}
	rows, err := r.Query(`SELECT fingerprint, status, clearing_condition, suspended_inputs_hash, opened_at, COALESCE(closed_at, 0) FROM diagnosis_tickets`)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return st, nil
		}
		return st, err
	}
	closedAt := map[string]int64{}
	for rows.Next() {
		var t Ticket
		var closed int64
		if err := rows.Scan(&t.Fingerprint, &t.Status, &t.ClearingCondition, &t.SuspendedInputsHash, &t.OpenedAt, &closed); err != nil {
			rows.Close()
			return st, err
		}
		if t.Status == TicketStatusOpen {
			st.Tickets[t.Fingerprint] = t
		} else {
			closedAt[t.Fingerprint] = closed
		}
	}
	if err := rows.Close(); err != nil {
		return st, err
	}
	if drainSessionID == "" {
		if sRows, sErr := r.Query(`SELECT session_id FROM drain_sessions WHERE ended_at IS NULL ORDER BY started_at DESC, rowid DESC LIMIT 1`); sErr == nil {
			if sRows.Next() {
				_ = sRows.Scan(&drainSessionID)
			}
			_ = sRows.Close()
		}
	}
	obsRows, err := r.Query(`SELECT item_id, fingerprint, inputs_hash, COALESCE(drain_session_id, ''), recorded_at FROM failure_observations ORDER BY recorded_at, observation_id`)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return st, nil
		}
		return st, err
	}
	defer obsRows.Close()
	sessionItems := map[string]map[string]bool{}
	sessionHashItems := map[string]map[string]map[string]bool{}
	lastSessionHash := map[string]string{}
	for obsRows.Next() {
		var o Observation
		if err := obsRows.Scan(&o.ItemID, &o.Fingerprint, &o.InputsHash, &o.DrainSessionID, &o.RecordedAt); err != nil {
			return st, err
		}
		st.Last[o.ItemID] = o
		if t, ok := st.Tickets[o.Fingerprint]; ok && o.RecordedAt >= t.OpenedAt {
			st.Attempts[o.ItemID+"\x00"+o.Fingerprint]++
		}
		if drainSessionID != "" && o.DrainSessionID == drainSessionID {
			if closed, wasClosed := closedAt[o.Fingerprint]; !wasClosed || o.RecordedAt > closed {
				if sessionItems[o.Fingerprint] == nil {
					sessionItems[o.Fingerprint] = map[string]bool{}
				}
				sessionItems[o.Fingerprint][o.ItemID] = true
				if o.InputsHash != "" {
					if sessionHashItems[o.Fingerprint] == nil {
						sessionHashItems[o.Fingerprint] = map[string]map[string]bool{}
					}
					if sessionHashItems[o.Fingerprint][o.InputsHash] == nil {
						sessionHashItems[o.Fingerprint][o.InputsHash] = map[string]bool{}
					}
					sessionHashItems[o.Fingerprint][o.InputsHash][o.ItemID] = true
					lastSessionHash[o.Fingerprint] = o.InputsHash
				}
			}
		}
	}
	if err := obsRows.Err(); err != nil {
		return st, err
	}
	for fp, items := range sessionItems {
		if len(items) < FleetRecurrenceThreshold {
			continue
		}
		trippedHash := ""
		for ih, hashItems := range sessionHashItems[fp] {
			if len(hashItems) >= FleetRecurrenceThreshold {
				trippedHash = ih
				break
			}
		}
		if trippedHash == "" {
			trippedHash = lastSessionHash[fp]
		}
		if trippedHash == "" {
			continue
		}
		t, ok := st.Tickets[fp]
		if !ok {
			st.Tickets[fp] = Ticket{Fingerprint: fp, Status: TicketStatusOpen, SuspendedInputsHash: trippedHash}
		} else if t.SuspendedInputsHash == "" {
			t.SuspendedInputsHash = trippedHash
			st.Tickets[fp] = t
		}
	}
	return st, nil
}

// ItemAdmission is Admit for one item against loaded state.
func (s State) ItemAdmission(itemID string, f Facts) Admission {
	obs, ok := s.Last[itemID]
	if !ok {
		return Admission{Admit: true}
	}
	var ticket *Ticket
	if t, ok := s.Tickets[obs.Fingerprint]; ok {
		ticket = &t
	}
	return Admit(obs, ticket, s.Attempts[itemID+"\x00"+obs.Fingerprint], f)
}

// Suspended is SuspendedBy over loaded state, in a stable order.
func (s State) Suspended(inputsHash string) (Ticket, bool) {
	list := make([]Ticket, 0, len(s.Tickets))
	for _, t := range s.Tickets {
		list = append(list, t)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Fingerprint < list[j].Fingerprint })
	return SuspendedBy(inputsHash, list)
}

// RunFields names the run inputs a clearing condition can watch, keyed by the
// field name a ticket's `field:` condition uses.
func RunFields(itemBlock, workflowDefinition, allowedPaths, backendPolicy, tillrBuild string) map[string]string {
	return map[string]string{
		"item_block":          itemBlock,
		"workflow_definition": workflowDefinition,
		"allowed_paths":       allowedPaths,
		"backend_policy":      backendPolicy,
		"tillr_build":         tillrBuild,
	}
}

// Hold is the full admission verdict for one item: its own ticket first, then
// any T3 suspension of its current inputs hash.
func (s State) Hold(itemID string, f Facts, inputsHash string) Admission {
	a := s.ItemAdmission(itemID, f)
	if !a.Admit {
		return a
	}
	if t, ok := s.Suspended(inputsHash); ok {
		return Admission{Reason: ReasonFleetSuspended, TicketRef: t.Fingerprint}
	}
	return a
}
