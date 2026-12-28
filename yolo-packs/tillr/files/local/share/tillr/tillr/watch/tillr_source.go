package watch

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

const defaultStorePollTick = 60 * time.Second

// TillrStoreSource adapts a .tillr/state.db store into an ObservationSource,
// isolating events queries, items/charter/workflow_selections projections, and
// core/charter:*/workflow:* scope checks from the source-neutral engine.
type TillrStoreSource struct {
	Store *store.Store
	Clock func() time.Time
}

// NewTillrStoreSource wraps s as an ObservationSource.
func NewTillrStoreSource(s *store.Store) *TillrStoreSource {
	return &TillrStoreSource{Store: s}
}

func (s *TillrStoreSource) now() time.Time {
	if s != nil && s.Clock != nil {
		return s.Clock()
	}
	return time.Now()
}

func (s *TillrStoreSource) checkIO(what string) error {
	if s != nil && s.Store != nil {
		return store.CheckIO(what)
	}
	return nil
}

// ReadWindow returns matching events from .tillr/state.db in [sinceMillis, now]
// ordered by ascending sequence number.
func (s *TillrStoreSource) ReadWindow(ctx context.Context, sinceMillis int64, kinds []string) ([]Observation, SourceCursor, SkippedLines, error) {
	if s == nil || s.Store == nil {
		return nil, SourceCursor{}, 0, fmt.Errorf("tillr store source requires a non-nil Store")
	}
	nowMillis := s.now().UnixMilli()
	var (
		out  []Observation
		head int64
	)
	err := s.Store.ReadTx(ctx, func(rd *store.Reader) error {
		var err error
		head, err = rd.EventHeadSeq()
		if err != nil || head == 0 || len(kinds) == 0 {
			return err
		}
		args := make([]any, 0, 2+len(kinds))
		args = append(args, sinceMillis, nowMillis)
		for _, k := range kinds {
			args = append(args, k)
		}
		rows, err := rd.Query(`SELECT seq,ts,kind,seat,object_type,object_id,revision,payload FROM events
 WHERE ts >= ? AND ts <= ? AND kind IN (?`+strings.Repeat(",?", len(kinds)-1)+`) ORDER BY seq`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			obs, err := scanTillrObservation(rows)
			if err != nil {
				return err
			}
			out = append(out, obs)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, SourceCursor{}, 0, err
	}
	if len(kinds) > 0 {
		telObs, err := readTelemetryObservations(ctx, s.Store.Path(), sinceMillis, nowMillis, kinds, nil)
		if err != nil {
			return nil, SourceCursor{}, 0, err
		}
		out = mergeObservationsByTime(excludeTelemetryCoveredState(out, telObs), telObs)
	}
	return out, SourceCursor{Epoch: 1, Seq: head}, 0, nil
}

// Project reads sidecar projections ("charter", "items", "workflow_selections")
// from .tillr/state.db in a single read transaction.
func (s *TillrStoreSource) Project(ctx context.Context, names []string) (map[string]any, error) {
	if s == nil || s.Store == nil {
		return nil, fmt.Errorf("tillr store source requires a non-nil Store")
	}
	out := map[string]any{}
	if len(names) == 0 {
		return out, nil
	}
	err := s.Store.ReadTx(ctx, func(rd *store.Reader) error {
		for _, name := range names {
			switch name {
			case "charter":
				rec, err := definition.ForReader(rd)
				if err != nil {
					return unreadableProjection{"charter", err}
				}
				for k, v := range charterProjectionMap(charterFactsFromDefinition(rec.Parsed)) {
					out[k] = v
				}
			case "items":
				items, err := loadAllItems(rd)
				if err != nil {
					return unreadableProjection{"items", err}
				}
				itemMap := make(map[string]map[string]any, len(items))
				for id, f := range items {
					entry := map[string]any{
						"item.id": id,
					}
					if f.value.state.Valid {
						entry["item.state"] = f.value.state.String
					}
					if f.value.seat.Valid {
						entry["item.seat"] = f.value.seat.String
					}
					if f.value.waitingOn.Valid {
						entry["item.waiting_on"] = f.value.waitingOn.String
					}
					if f.value.kind.Valid {
						entry["item.kind"] = f.value.kind.String
					}
					entry["item.split_parts_landed"] = f.value.splitPartsLanded
					if f.value.intakeSource.Valid {
						entry["item.intake_source"] = f.value.intakeSource.String
					}
					if f.value.eventSeq > 0 {
						entry["item.event_seq"] = f.value.eventSeq
					}
					itemMap[id] = entry
				}
				out["items"] = itemMap
			case "fixer_checks":
				rows, err := rd.Query(`SELECT item_id FROM item_criteria WHERE item_id IS NULL LIMIT 0`)
				if err != nil {
					return unreadableProjection{"fixer_checks", err}
				}
				rows.Close()
				fcMap, err := loadAllFixerChecks(rd)
				if err != nil {
					return unreadableProjection{"fixer_checks", err}
				}
				items, err := loadAllItems(rd)
				if err != nil && !isMissingTableError(err, "items") {
					return unreadableProjection{"fixer_checks", err}
				}
				fcOut := make(map[string]map[string]any, len(fcMap))
				for id, fc := range fcMap {
					seq := fc.maxEventSeq
					if it, ok := items[id]; ok && it.value.eventSeq > seq {
						seq = it.value.eventSeq
					}
					fcOut[id] = map[string]any{
						"provable":    fc.provable,
						"seen_ms":     fc.seenMS,
						"subject_seq": seq,
					}
				}
				out["fixer_checks"] = fcOut
			case trunkRepairsProjection:
				active, err := loadActiveTrunkRepair(rd)
				if err != nil {
					return unreadableProjection{trunkRepairsProjection, err}
				}
				out[trunkRepairActive] = active
			case "workflow_selections":
				wfs, err := loadAllWorkflows(rd)
				if err != nil {
					return unreadableProjection{"workflow_selections", err}
				}
				wfMap := make(map[string]string, len(wfs))
				for id, wf := range wfs {
					if wf.value.Valid {
						wfMap[id] = wf.value.String
					}
				}
				out["workflow_selections"] = wfMap
			default:
				return fmt.Errorf("unsupported projection %q", name)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// WatchTargets returns the SQLite WAL path and fallback poll interval for wake.
func (s *TillrStoreSource) WatchTargets() ([]string, time.Duration) {
	if s == nil || s.Store == nil || s.Store.Path() == "" {
		return nil, defaultStorePollTick
	}
	targets := []string{s.Store.Path() + "-wal"}
	if telemetryDBExists(s.Store.Path()) {
		targets = append(targets, telemetryDBPath(s.Store.Path())+"-wal")
	}
	return targets, defaultStorePollTick
}

func (s *TillrStoreSource) prepareRule(ctx context.Context, r Rule, g gitSnapshot, ancestors fixerAncestorFacts) (subjectFacts, string, string, error) {
	if s == nil || s.Store == nil {
		return nil, "", "", fmt.Errorf("tillr store source requires a non-nil Store")
	}
	if r.Scope != "" && r.Scope != "*" && !isTillrScope(r.Scope) {
		return nil, "", fmt.Sprintf("unsupported scope %q", r.Scope), nil
	}
	var (
		facts      tillrRuleFacts
		outOfScope string
	)
	err := s.Store.ReadTx(ctx, func(rd *store.Reader) error {
		sf := s.readFacts(rd)
		var err error
		facts, outOfScope, err = sf.forRule(r, g, ancestors)
		if err != nil || outOfScope != "" {
			return err
		}
		if facts.items && !sf.itemsLoaded {
			items, err := loadAllItems(rd)
			if err != nil {
				return unreadableProjection{"items", err}
			}
			sf.items = items
			sf.itemsLoaded = true
		}
		if facts.workflow != "" {
			wfs, err := loadAllWorkflows(rd)
			if err != nil {
				return unreadableProjection{"workflow_selections", err}
			}
			sf.workflows = wfs
			sf.workflowsLoaded = true
		}
		sf.rd = nil
		return nil
	})
	if err != nil {
		return nil, "", "", err
	}
	return facts, outOfScope, "", nil
}

func loadAllItems(rd *store.Reader) (map[string]projectionFact[itemFacts], error) {
	ir := currentItemTableReader()
	if ir == nil {
		return nil, errors.New("watch: no items table reader registered")
	}
	rows, err := ir.ListAllItems(rd)
	if err != nil {
		return nil, err
	}
	out := make(map[string]projectionFact[itemFacts], len(rows))
	for id, r := range rows {
		out[id] = projectionFact[itemFacts]{value: itemFacts{
			id:               id,
			exists:           true,
			state:            r.State,
			seat:             r.Seat,
			waitingOn:        r.WaitingOn,
			kind:             r.Kind,
			intakeSource:     r.IntakeSource,
			splitPartsLanded: r.SplitPartsLanded,
			eventSeq:         r.EventSeq,
		}}
	}
	return out, nil
}

// The trunk_repairs projection exposes trunk_repair.active: whether any drain-filed
// trunk repair is neither blocked nor finished. It is a store-wide fact, so unlike the
// items operands it is available to a rule with group_by = "global".
const (
	trunkRepairsProjection = "trunk_repairs"
	trunkRepairActive      = "trunk_repair.active"
)

func loadActiveTrunkRepair(rd *store.Reader) (bool, error) {
	ir := currentItemTableReader()
	if ir == nil {
		return false, errors.New("watch: no items table reader registered")
	}
	return ir.HasActiveTrunkRepair(rd)
}

type fixerChecksFacts struct {
	provable    []string
	seenMS      int64
	maxEventSeq int64
}

func loadAllFixerChecks(rd *store.Reader) (map[string]fixerChecksFacts, error) {
	out := map[string]fixerChecksFacts{}
	rows, err := rd.Query(`SELECT item_id, text FROM item_criteria WHERE criterion_id = 'trunk-green' AND item_id >= 'fixer-main-' AND item_id < 'fixer-main.'`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, text string
		if err := rows.Scan(&id, &text); err != nil {
			rows.Close()
			return nil, err
		}
		fc := out[id]
		fc.provable = provableChecks(fixerChecksFromText(text))
		out[id] = fc
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	evRows, err := rd.Query(`SELECT object_id, COALESCE(MAX(ts), 0), COALESCE(MAX(seq), 0) FROM events WHERE object_id >= 'fixer-main-' AND object_id < 'fixer-main.' AND kind IN ('item.add', 'drain.fixer-attached') GROUP BY object_id`)
	if err != nil {
		if isMissingTableError(err, "events") {
			return out, nil
		}
		return nil, err
	}
	for evRows.Next() {
		var id string
		var seenMS, maxSeq int64
		if err := evRows.Scan(&id, &seenMS, &maxSeq); err != nil {
			evRows.Close()
			return nil, err
		}
		fc := out[id]
		fc.seenMS = seenMS
		fc.maxEventSeq = maxSeq
		out[id] = fc
	}
	if err := evRows.Err(); err != nil {
		evRows.Close()
		return nil, err
	}
	evRows.Close()
	return out, nil
}

func readFixerCandidateSHAs(rd *store.Reader) ([]string, error) {
	ir := currentItemTableReader()
	if ir == nil {
		return nil, nil
	}
	hasItems, err := ir.HasItemsTable(rd)
	if err != nil || !hasItems {
		return nil, err
	}
	items, err := ir.ListFixerItems(rd, false)
	if err != nil {
		return nil, err
	}
	var shas []string
	seen := map[string]bool{}
	for _, it := range items {
		if shortSHA, ok := strings.CutPrefix(it.ItemID, "fixer-main-"); ok && shortSHA != "" && !seen[shortSHA] {
			seen[shortSHA] = true
			shas = append(shas, shortSHA)
		}
	}
	return shas, nil
}

func loadAllWorkflows(rd *store.Reader) (map[string]projectionFact[sql.NullString], error) {
	wr := currentWorkflowTableReader()
	if wr == nil {
		return nil, errors.New("watch: no workflow_selections table reader registered")
	}
	rows, err := wr.ListAllWorkflows(rd)
	if err != nil {
		return nil, err
	}
	out := make(map[string]projectionFact[sql.NullString], len(rows))
	for id, wf := range rows {
		out[id] = projectionFact[sql.NullString]{value: sql.NullString{String: wf, Valid: true}}
	}
	return out, nil
}

type itemFacts struct {
	id                                         string
	exists                                     bool
	state, seat, waitingOn, kind, intakeSource sql.NullString
	splitPartsLanded                           bool
	eventSeq                                   int64
}

// storeFacts live for one snapshot, including negative lookups. A rule never
// sees different values for the same subject, even across event kinds.
type storeFacts struct {
	rd                                              *store.Reader
	charter                                         func() (CharterFacts, error)
	checkItems, checkWorkflows, checkFixerChecks    func() error
	hasItemKind                                     func() (bool, error)
	items                                           map[string]projectionFact[itemFacts]
	workflows                                       map[string]projectionFact[sql.NullString]
	fixerChecksMap                                  map[string]fixerChecksFacts
	itemsLoaded, workflowsLoaded, fixerChecksLoaded bool
}

func readStoreFacts(rd *store.Reader) *storeFacts {
	return (*TillrStoreSource)(nil).readFacts(rd)
}

func (s *TillrStoreSource) readFacts(rd *store.Reader) *storeFacts {
	probe := func(query string) func() error {
		return sync.OnceValue(func() error {
			rows, err := rd.Query(query + " WHERE item_id IS NULL LIMIT 0")
			if err != nil {
				return err
			}
			return rows.Close()
		})
	}
	checkItems := sync.OnceValue(func() error {
		ir := currentItemTableReader()
		if ir == nil {
			return errors.New("watch: no items table reader registered")
		}
		return ir.ProbeItems(rd)
	})
	checkWorkflows := sync.OnceValue(func() error {
		wr := currentWorkflowTableReader()
		if wr == nil {
			return errors.New("watch: no workflow_selections table reader registered")
		}
		return wr.ProbeWorkflows(rd)
	})
	charter := sync.OnceValues(func() (CharterFacts, error) {
		rec, err := definition.ForReader(rd)
		if err != nil {
			return CharterFacts{}, err
		}
		return charterFactsFromDefinition(rec.Parsed), nil
	})
	hasItemKind := sync.OnceValues(func() (bool, error) {
		ir := currentItemTableReader()
		if ir == nil {
			return false, errors.New("watch: no items table reader registered")
		}
		return ir.HasItemKind(rd)
	})
	return &storeFacts{
		rd: rd, charter: charter,
		checkItems: checkItems, checkWorkflows: checkWorkflows,
		checkFixerChecks: probe("SELECT item_id FROM item_criteria"),
		hasItemKind:      hasItemKind,
		items:            map[string]projectionFact[itemFacts]{}, workflows: map[string]projectionFact[sql.NullString]{},
	}
}

func (p *storeFacts) item(subject string) (itemFacts, error) {
	fact, ok := p.items[subject]
	if !ok {
		if p.itemsLoaded {
			return itemFacts{}, nil
		}
		ir := currentItemTableReader()
		if ir == nil {
			return itemFacts{}, errors.New("watch: no items table reader registered")
		}
		row, exists, err := ir.GetItem(p.rd, subject)
		if err != nil {
			fact.err = err
		} else if exists {
			fact.value = itemFacts{
				id:               subject,
				exists:           true,
				state:            row.State,
				seat:             row.Seat,
				waitingOn:        row.WaitingOn,
				kind:             row.Kind,
				intakeSource:     row.IntakeSource,
				splitPartsLanded: row.SplitPartsLanded,
				eventSeq:         row.EventSeq,
			}
		}
		p.items[subject] = fact
	}
	return fact.value, fact.err
}

func (p *storeFacts) workflow(subject string) (sql.NullString, error) {
	fact, ok := p.workflows[subject]
	if !ok {
		if p.workflowsLoaded {
			return sql.NullString{}, nil
		}
		wr := currentWorkflowTableReader()
		if wr == nil {
			return sql.NullString{}, errors.New("watch: no workflow_selections table reader registered")
		}
		wf, exists, err := wr.GetWorkflow(p.rd, subject)
		if err != nil {
			fact.err = err
		} else if exists {
			fact.value = sql.NullString{String: wf, Valid: true}
		}
		p.workflows[subject] = fact
	}
	return fact.value, fact.err
}

type tillrRuleFacts struct {
	store          *storeFacts
	git            gitSnapshot
	fixerAncestors fixerAncestorFacts
	charter        map[string]any
	workflow       string
	items          bool
	fixerChecks    bool
	trunkRepair    bool // an active trunk repair exists; read only for trunk_repairs rules
}

func charterFactsFromDefinition(d definition.Definition) CharterFacts {
	if len(d.Kinds) == 0 {
		return CharterFacts{
			Name:     d.Name,
			Ready:    d.Ready,
			Blocked:  d.Blocked,
			Closed:   d.Closed,
			States:   d.States,
			Finished: d.Finished,
		}
	}
	kindNames := make([]string, 0, len(d.Kinds))
	for k := range d.Kinds {
		kindNames = append(kindNames, k)
	}
	slices.Sort(kindNames)
	kindFinished := make(map[string][]string, len(d.Kinds))
	var ready, blocked, closed string
	for i, k := range kindNames {
		lc, _ := d.LifecycleFor(k)
		kindFinished[k] = slices.Clone(lc.Finished)
		if i == 0 {
			ready = lc.Ready
			blocked = lc.Blocked
			closed = lc.Closed
		} else {
			if lc.Ready != ready {
				ready = ""
			}
			if lc.Blocked != blocked {
				blocked = ""
			}
		}
	}
	return CharterFacts{
		Name:         d.Name,
		Ready:        ready,
		Blocked:      blocked,
		Closed:       closed,
		States:       d.AllStates(),
		Finished:     d.AllFinished(),
		DefaultKind:  d.DefaultKind,
		KindFinished: kindFinished,
	}
}

func charterProjectionMap(d CharterFacts) map[string]any {
	out := map[string]any{
		"charter.name":     d.Name,
		"charter.ready":    d.Ready,
		"charter.blocked":  d.Blocked,
		"charter.closed":   d.Closed,
		"charter.states":   textList(d.States),
		"charter.finished": textList(d.Finished),
	}
	if len(d.KindFinished) > 0 {
		out["charter.default_kind"] = d.DefaultKind
		out["charter.kind_finished"] = d.KindFinished
	}
	return out
}

// forRule checks the charter scope first. An out-of-scope rule does not read
// store projections. Git was acquired outside the store transaction.
func (p *storeFacts) forRule(r Rule, g gitSnapshot, ancestors fixerAncestorFacts) (facts tillrRuleFacts, outOfScope string, err error) {
	facts = tillrRuleFacts{
		store:          p,
		git:            g,
		fixerAncestors: ancestors,
		workflow:       namedScope(r.Scope, "workflow:"),
		items:          slices.Contains(r.Reads.Projections, "items"),
		fixerChecks:    slices.Contains(r.Reads.Projections, "fixer_checks"),
	}
	name := namedScope(r.Scope, "charter:")
	readsCharter := slices.Contains(r.Reads.Projections, "charter")
	if name != "" || readsCharter {
		d, err := p.charter()
		if err != nil {
			return facts, "", unreadableProjection{"charter", err}
		}
		if name != "" && name != d.Name {
			return facts, d.Name, nil
		}
		if readsCharter {
			facts.charter = charterProjectionMap(d)
		}
	}
	if err := g.ruleError(r); err != nil {
		return facts, "", err
	}
	if facts.items {
		if err := p.checkItems(); err != nil {
			return facts, "", unreadableProjection{"items", err}
		}
		if r.isProjectionPredicateMatch() && !p.itemsLoaded {
			items, err := loadAllItems(p.rd)
			if err != nil {
				return facts, "", unreadableProjection{"items", err}
			}
			p.items = items
			p.itemsLoaded = true
		}
	}
	if slices.Contains(r.Reads.Projections, trunkRepairsProjection) {
		if facts.trunkRepair, err = loadActiveTrunkRepair(p.rd); err != nil {
			return facts, "", unreadableProjection{trunkRepairsProjection, err}
		}
	}
	if facts.fixerChecks {
		if err := p.checkFixerChecks(); err != nil {
			return facts, "", unreadableProjection{"fixer_checks", err}
		}
		if !p.fixerChecksLoaded {
			fcMap, err := loadAllFixerChecks(p.rd)
			if err != nil {
				return facts, "", unreadableProjection{"fixer_checks", err}
			}
			p.fixerChecksMap = fcMap
			p.fixerChecksLoaded = true
		}
	}
	if facts.workflow != "" {
		if err := p.checkWorkflows(); err != nil {
			return facts, "", unreadableProjection{"workflow_selections", err}
		}
	}
	return facts, "", nil
}

func (p tillrRuleFacts) checkWatermarks(r Rule) checkWatermarksFact {
	return checkWatermarksFor(p.git, r)
}

func (p tillrRuleFacts) candidateSubjects(r Rule) []string {
	onlyFixers := slices.Contains(r.Reads.Projections, "fixer_checks")
	var ids []string
	for id, f := range p.store.items {
		if !f.value.exists {
			continue
		}
		if onlyFixers && !strings.HasPrefix(id, "fixer-main-") {
			continue
		}
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func (p tillrRuleFacts) subjectSeq(subject string) int64 {
	var seq int64
	if f, ok := p.store.items[subject]; ok && f.value.eventSeq > seq {
		seq = f.value.eventSeq
	}
	if fc, ok := p.store.fixerChecksMap[subject]; ok && fc.maxEventSeq > seq {
		seq = fc.maxEventSeq
	}
	return seq
}

func (p tillrRuleFacts) evalFixerProved(itemID string, gp greenProofFact) (bool, error) {
	shortSHA, ok := strings.CutPrefix(itemID, "fixer-main-")
	if !ok || shortSHA == "" {
		return false, nil
	}
	fc := p.store.fixerChecksMap[itemID]
	if len(fc.provable) == 0 {
		return false, nil
	}
	if !gp.recorded || len(gp.passed) == 0 {
		return false, nil
	}
	if fc.seenMS > 0 && !gp.provedAt.IsZero() && gp.provedAt.UnixMilli() <= fc.seenMS {
		return false, nil
	}
	anc, ok := p.fixerAncestors[fixerAncestorKey{shortSHA: shortSHA, greenOID: gp.oid}]
	if !ok {
		return false, errNewGitFact
	}
	if anc.err != nil {
		return false, anc.err
	}
	if !anc.value {
		return false, nil
	}
	return proofCoversChecks(gp.passed, fc.provable), nil
}

func (p tillrRuleFacts) forSubject(subject string) (lookup func(projectionOperand) any, inScope bool, err error) {
	return p.forObservation(subject, nil)
}

func (p tillrRuleFacts) forObservation(subject string, eventLookup func(string) any) (lookup func(projectionOperand) any, inScope bool, err error) {
	if p.workflow != "" {
		workflow, err := p.store.workflow(subject)
		if err != nil {
			return nil, false, unreadableProjection{"workflow_selections", err}
		}
		if !workflow.Valid || workflow.String != p.workflow {
			return nil, false, nil
		}
	}
	var item itemFacts
	if p.items {
		item, err = p.store.item(subject)
		if err != nil {
			return nil, false, unreadableProjection{"items", err}
		}
		if !item.exists && eventLookup != nil {
			if itemID, ok := eventLookup("item_id").(string); ok && itemID != "" && itemID != subject {
				item, err = p.store.item(itemID)
				if err != nil {
					return nil, false, unreadableProjection{"items", err}
				}
			}
		}
	}
	var fixerProved map[string]bool
	if p.fixerChecks && len(p.git.greenProofs) > 0 {
		itemID := subject
		if item.exists {
			itemID = item.id
		} else if eventLookup != nil {
			if id, ok := eventLookup("item_id").(string); ok && id != "" {
				itemID = id
			}
		}
		fixerProved = make(map[string]bool, len(p.git.greenProofs))
		for ref, gpFact := range p.git.greenProofs {
			if gpFact.err != nil {
				continue
			}
			proved, err := p.evalFixerProved(itemID, gpFact.value)
			if err != nil {
				return nil, false, err
			}
			fixerProved[ref] = proved
		}
	}
	return func(op projectionOperand) any {
		var column sql.NullString
		switch op.name {
		case "item.id":
			if !item.exists {
				return nil
			}
			return item.id
		case "item.state":
			column = item.state
		case "item.seat":
			column = item.seat
		case "item.waiting_on":
			column = item.waitingOn
		case "item.kind":
			column = item.kind
		case "item.split_parts_landed":
			return item.splitPartsLanded
		case "item.intake_source":
			column = item.intakeSource
		case "item.fixer_proved":
			return fixerProved[op.ref]
		case trunkRepairActive:
			return p.trunkRepair
		case "git.ref":
			return p.git.refs[op.ref].value
		default:
			if strings.HasPrefix(op.name, "trunk.") {
				return p.git.trunkValues()[op.name]
			}
			return p.charter[op.name]
		}
		if !column.Valid {
			return nil
		}
		return column.String
	}, true, nil
}

func scanTillrObservation(rows *sql.Rows) (Observation, error) {
	return scanTillrObservationFiltered(rows, nil)
}

func scanTillrObservationFiltered(rows *sql.Rows, allowedKeys map[string]struct{}) (Observation, error) {
	var (
		obs  Observation
		seat sql.NullString
		typ  sql.NullString
		id   sql.NullString
		rev  sql.NullInt64
		raw  []byte
	)
	if err := rows.Scan(&obs.Seq, &obs.TS, &obs.Kind, &seat, &typ, &id, &rev, &raw); err != nil {
		return Observation{}, err
	}
	if err := decodeTillrObservationPayload(&obs, seat, typ, id, rev, raw, allowedKeys); err != nil {
		return Observation{}, err
	}
	return obs, nil
}

func decodeTillrObservationPayload(obs *Observation, seat, typ, id sql.NullString, rev sql.NullInt64, raw []byte, allowedKeys map[string]struct{}) error {
	var fields map[string]any
	if allowedKeys != nil {
		var rawMap map[string]json.RawMessage
		if err := json.Unmarshal(raw, &rawMap); err == nil {
			for k, v := range rawMap {
				if _, keep := allowedKeys[k]; !keep {
					continue
				}
				var val any
				dec := json.NewDecoder(bytes.NewReader(v))
				dec.UseNumber()
				if err := dec.Decode(&val); err != nil {
					return err
				}
				if fields == nil {
					fields = make(map[string]any, min(len(rawMap), len(allowedKeys)))
				}
				fields[k] = val
			}
		} else {
			var payload any
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.UseNumber()
			if err := dec.Decode(&payload); err != nil {
				return err
			}
		}
	} else {
		var payload any
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&payload); err != nil {
			return err
		}
		fields, _ = payload.(map[string]any)
	}
	if seat.Valid || typ.Valid || id.Valid || rev.Valid {
		if fields == nil {
			fields = make(map[string]any, 4)
		}
		setEnvelope := func(key string, val any) {
			if _, exists := fields[key]; !exists {
				fields[key] = val
			}
		}
		if seat.Valid {
			setEnvelope("seat", seat.String)
		}
		if typ.Valid {
			setEnvelope("object_type", typ.String)
		}
		if id.Valid {
			setEnvelope("object_id", id.String)
		}
		if rev.Valid {
			setEnvelope("revision", rev.Int64)
		}
	}
	obs.Fields = fields
	return nil
}

func (s *TillrStoreSource) syncKinds(rd *store.Reader, c *evalCache, rules []Rule, now time.Time, baselines map[string]ruleBaseline, defaultHead int64, onQuery func(kind string, sinceSeq int64, rows int)) error {
	maxLookback := maxRuleLookbackWindow(rules)
	kindWindowStart := map[string]int64{}
	kindMinSeq := map[string]int64{}
	kindAllowedKeys := map[string]map[string]struct{}{}
	activeRuleIDs := make(map[string]bool, len(rules))
	for _, r := range rules {
		if !r.Enabled || r.evaluatorReason() != "" || (r.When.Pattern == LagBehind && r.When.ReopenWhen == nil) {
			continue
		}
		activeRuleIDs[r.ID] = true
		ws := boundedWindowStartMillis(r.When, now, maxLookback)
		fls := effectiveFirstLoadedSeq(r, baselines, defaultHead)
		for _, k := range r.Reads.Events {
			if prev, ok := kindWindowStart[k]; !ok || ws < prev {
				kindWindowStart[k] = ws
			}
			if prev, ok := kindMinSeq[k]; !ok || fls < prev {
				kindMinSeq[k] = fls
			}
			keys := kindAllowedKeys[k]
			if keys == nil {
				keys = map[string]struct{}{}
				kindAllowedKeys[k] = keys
			}
			addRuleEventTopKeys(r, keys)
		}
	}
	for k := range c.kinds {
		if _, needed := kindWindowStart[k]; !needed {
			delete(c.kinds, k)
		}
	}
	for id := range c.rules {
		if !activeRuleIDs[id] {
			delete(c.rules, id)
		}
	}
	if len(kindWindowStart) == 0 {
		return nil
	}
	snapHead, err := rd.EventHeadSeq()
	if err != nil {
		return err
	}
	sortedKinds := slices.Sorted(maps.Keys(kindWindowStart))
	var batchKinds []string
	var minBatchSince int64
	for _, kind := range sortedKinds {
		windowStart := kindWindowStart[kind]
		minSeq := kindMinSeq[kind]
		kc := c.kinds[kind]
		if kc != nil && snapHead >= kc.lastSeq && windowStart >= kc.loadedFromTS && minSeq >= kc.loadedFromSeq && keysSubset(kindAllowedKeys[kind], kc.retainedKeys) {
			since := max(kc.lastSeq, minSeq)
			if snapHead > since {
				if len(batchKinds) == 0 || since < minBatchSince {
					minBatchSince = since
				}
				batchKinds = append(batchKinds, kind)
			}
		}
	}
	batched := map[string]bool{}
	if len(batchKinds) >= 2 && snapHead-minBatchSince <= 64 {
		args := make([]any, 0, 2+len(batchKinds))
		args = append(args, minBatchSince, snapHead)
		for _, k := range batchKinds {
			args = append(args, k)
			batched[k] = true
		}
		rows, err := rd.Query(`SELECT seq,ts,kind,seat,object_type,object_id,revision,payload FROM events
 WHERE seq > ? AND seq <= ? AND +kind IN (?`+strings.Repeat(",?", len(batchKinds)-1)+`) ORDER BY seq`, args...)
		if err != nil {
			return err
		}
		addedByKind := map[string]bool{}
		scanned := 0
		for rows.Next() {
			scanned++
			var (
				ev   Observation
				seat sql.NullString
				typ  sql.NullString
				id   sql.NullString
				rev  sql.NullInt64
				raw  []byte
			)
			if err := rows.Scan(&ev.Seq, &ev.TS, &ev.Kind, &seat, &typ, &id, &rev, &raw); err != nil {
				rows.Close()
				return err
			}
			kc := c.kinds[ev.Kind]
			ws := kindWindowStart[ev.Kind]
			ms := kindMinSeq[ev.Kind]
			since := max(kc.lastSeq, ms)
			if ev.Seq > since && ev.TS >= ws && ev.Seq > ms {
				if err := decodeTillrObservationPayload(&ev, seat, typ, id, rev, raw, kc.retainedKeys); err != nil {
					rows.Close()
					return err
				}
				kc.events = append(kc.events, ev)
				addedByKind[ev.Kind] = true
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if onQuery != nil {
			onQuery("*", minBatchSince, scanned)
		}
		for _, kind := range batchKinds {
			kc := c.kinds[kind]
			kc.lastSeq = snapHead
			if addedByKind[kind] {
				kc.gen++
			}
		}
	}
	for _, kind := range sortedKinds {
		windowStart := kindWindowStart[kind]
		minSeq := kindMinSeq[kind]
		allowedKeys := kindAllowedKeys[kind]
		kc := c.kinds[kind]
		if kc != nil && snapHead >= kc.lastSeq && windowStart >= kc.loadedFromTS && minSeq >= kc.loadedFromSeq && keysSubset(allowedKeys, kc.retainedKeys) {
			if !batched[kind] && snapHead > kc.lastSeq {
				since := max(kc.lastSeq, minSeq)
				added := false
				if snapHead > since {
					rows, err := rd.Query(`SELECT seq,ts,kind,seat,object_type,object_id,revision,payload FROM events
 WHERE kind = ? AND seq > ? AND seq <= ? ORDER BY seq`, kind, since, snapHead)
					if err != nil {
						return err
					}
					scanned := 0
					for rows.Next() {
						scanned++
						ev, err := scanTillrObservationFiltered(rows, kc.retainedKeys)
						if err != nil {
							rows.Close()
							return err
						}
						if ev.TS >= windowStart && ev.Seq > minSeq {
							kc.events = append(kc.events, ev)
							added = true
						}
					}
					err = rows.Err()
					rows.Close()
					if err != nil {
						return err
					}
					if onQuery != nil {
						onQuery(kind, since, scanned)
					}
				}
				kc.lastSeq = snapHead
				if added {
					kc.gen++
				}
			}
			if windowStart > kc.loadedFromTS || minSeq > kc.loadedFromSeq {
				if len(kc.events) > 0 {
					kept := kc.events[:0]
					for _, ev := range kc.events {
						if ev.TS >= windowStart && ev.Seq > minSeq {
							kept = append(kept, ev)
						}
					}
					clear(kc.events[len(kept):])
					if len(kept) == 0 {
						kc.events = nil
					} else if cap(kept) > 1024 && len(kept)*4 < cap(kept) {
						kc.events = slices.Clone(kept)
					} else {
						kc.events = kept
					}
				}
				kc.loadedFromTS = windowStart
				kc.loadedFromSeq = minSeq
			}
			continue
		}
		var nextGen uint64 = 1
		if kc != nil {
			nextGen = kc.gen + 1
		}
		if snapHead == 0 {
			c.kinds[kind] = &kindCache{loadedFromTS: windowStart, loadedFromSeq: minSeq, lastSeq: 0, gen: nextGen, retainedKeys: allowedKeys}
			continue
		}
		rows, err := rd.Query(`SELECT seq,ts,kind,seat,object_type,object_id,revision,payload FROM events
 WHERE kind = ? AND seq > ? AND seq <= ? AND ts >= ? ORDER BY seq`, kind, minSeq, snapHead, windowStart)
		if err != nil {
			return err
		}
		var events []Observation
		for rows.Next() {
			ev, err := scanTillrObservationFiltered(rows, allowedKeys)
			if err != nil {
				rows.Close()
				return err
			}
			events = append(events, ev)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if onQuery != nil {
			onQuery(kind, minSeq, len(events))
		}
		c.kinds[kind] = &kindCache{
			loadedFromTS:  windowStart,
			loadedFromSeq: minSeq,
			lastSeq:       snapHead,
			gen:           nextGen,
			retainedKeys:  allowedKeys,
			events:        events,
		}
	}
	if s.Store != nil && telemetryDBExists(s.Store.Path()) {
		nowMillis := now.UnixMilli()
		for _, kind := range sortedKinds {
			if !isTelemetryKind(kind) {
				continue
			}
			windowStart := kindWindowStart[kind]
			allowedKeys := kindAllowedKeys[kind]
			telObs, err := readTelemetryObservations(context.Background(), s.Store.Path(), windowStart, nowMillis, []string{kind}, allowedKeys)
			if err != nil {
				return err
			}
			kc := c.kinds[kind]
			if kc == nil {
				continue
			}
			if len(telObs) == 0 {
				retained := kc.events[:0]
				for _, ev := range kc.events {
					if ev.Seq < telemetrySeqOffset {
						retained = append(retained, ev)
					}
				}
				if len(retained) != len(kc.events) {
					kc.events = retained
					kc.gen++
				}
				continue
			}
			merged := telObs
			if !sameObservationList(kc.events, merged) {
				kc.events = merged
				kc.gen++
			}
		}
	}
	return nil
}

func (s *TillrStoreSource) loadActiveSeedEvents(rd *store.Reader, r Rule, activeSnap *activeSnapshot, cache *evalCache, firstLoadedSeq, winLo int64, neededSeqs map[int64]bool) ([]Observation, error) {
	if activeSnap == nil || !activeSnap.loaded || r.When.Pattern != PredicateMatch || r.When.ClearWhen == nil || r.When.Window != 0 {
		return nil, nil
	}
	eps := activeSnap.forRule(r.ID)
	if len(eps) == 0 {
		return nil, nil
	}
	allowedKeys := map[string]struct{}{}
	addRuleEventTopKeys(r, allowedKeys)
	var seqs []int64
	seen := map[int64]bool{}
	for _, ep := range eps {
		if ep.last <= firstLoadedSeq || ep.lastObservedAt >= winLo || seen[ep.last] {
			continue
		}
		seen[ep.last] = true
		seqs = append(seqs, ep.last)
	}
	if len(seqs) == 0 {
		return nil, nil
	}
	slices.Sort(seqs)
	seeds := make([]Observation, 0, len(seqs))
	for _, seq := range seqs {
		neededSeqs[seq] = true
		if cache != nil {
			if entry, ok := cache.activeSeedEvents[seq]; ok && keysSubset(allowedKeys, entry.retainedKeys) {
				if slices.Contains(r.Reads.Events, entry.obs.Kind) {
					seeds = append(seeds, entry.obs)
				}
				continue
			}
		}
		rows, err := rd.Query(`SELECT seq,ts,kind,seat,object_type,object_id,revision,payload FROM events WHERE seq = ?`, seq)
		if err != nil {
			return nil, err
		}
		var obs Observation
		found := false
		if rows.Next() {
			obs, err = scanTillrObservationFiltered(rows, allowedKeys)
			found = err == nil
		}
		if closeErr := rows.Err(); err == nil {
			err = closeErr
		}
		rows.Close()
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		if cache != nil {
			cache.activeSeedEvents[seq] = activeSeedEntry{obs: obs, retainedKeys: allowedKeys}
		}
		if slices.Contains(r.Reads.Events, obs.Kind) {
			seeds = append(seeds, obs)
		}
	}
	return seeds, nil
}

func (s *TillrStoreSource) activeCompositeSubjects(rd *store.Reader, ruleID string, n int) (map[string][]string, []string, error) {
	exists, err := tableExists(rd, "alert_episodes")
	if err != nil || !exists {
		return nil, nil, err
	}
	rows, err := rd.Query(`SELECT subject_key FROM alert_episodes WHERE rule_id=? AND state!='resolved'`, ruleID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	tuples := map[string][]string{}
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, nil, err
		}
		if tuple, ok := decodeSubjectKey(key, n); ok {
			tuples[key] = tuple
			keys = append(keys, key)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	slices.Sort(keys)
	return tuples, keys, nil
}

func (s *TillrStoreSource) deriveRule(rd *store.Reader, r Rule, now time.Time, facts subjectFacts, firstLoadedSeq int64) (map[string]*condition, int, error) {
	kinds := r.Reads.Events
	if len(kinds) == 0 {
		return nil, 0, nil
	}
	names := r.When.groupByNames()
	subjects := map[string]*condition{}
	subjectTuples := map[string][]string{}
	if len(names) >= 2 || r.When.ForEach != "" || len(r.When.BroadcastEvents) > 0 {
		seededTuples, _, err := s.activeCompositeSubjects(rd, r.ID, len(names))
		if err != nil {
			return nil, 0, err
		}
		for key, tuple := range seededTuples {
			subjects[key] = &condition{}
			if len(names) >= 2 {
				subjectTuples[key] = tuple
			}
		}
	}
	args := []any{firstLoadedSeq, windowStartMillis(r.When, now), now.UnixMilli()}
	for _, k := range kinds {
		args = append(args, k)
	}
	rows, err := rd.Query(`SELECT seq,ts,kind,seat,object_type,object_id,revision,payload FROM events
 WHERE seq > ? AND ts >= ? AND ts <= ? AND kind IN (?`+strings.Repeat(",?", len(kinds)-1)+`) ORDER BY seq`, args...)
	if err != nil {
		return nil, 0, err
	}
	var allObs []Observation
	for rows.Next() {
		obs, err := scanTillrObservation(rows)
		if err != nil {
			rows.Close()
			return nil, 0, err
		}
		allObs = append(allObs, obs)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, 0, err
	}
	rows.Close()
	if s.Store != nil && telemetryDBExists(s.Store.Path()) {
		telObs, err := readTelemetryObservations(context.Background(), s.Store.Path(), windowStartMillis(r.When, now), now.UnixMilli(), kinds, nil)
		if err != nil {
			return nil, 0, err
		}
		allObs = mergeObservationsByTime(excludeTelemetryCoveredState(allObs, telObs), telObs)
	}
	skipped := 0
	nowMillis := now.UnixMilli()
	for _, obs := range allObs {
		if err := observeRecord(r, names, obs, facts, nowMillis, subjects, subjectTuples, &skipped); err != nil {
			return nil, 0, err
		}
	}
	return subjects, skipped, nil
}
