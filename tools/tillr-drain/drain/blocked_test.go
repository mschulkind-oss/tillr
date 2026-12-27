package drain

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

const provenanceLedger = `# Ledger doc

## Decision Ledger

| ID | Decision | Date |
| --- | --- | --- |
| R-OD1 | Owner ruled the contract stays. | 2026-11-01 |
| D-OD3 | Designer settled the retry rule. | 2026-11-02 |
| ADR-04 | Use one queue per lane. | 2026-11-03 |
| D-OLD | ~~Superseded rule.~~ superseded by D-OD3 | 2026-11-04 |

<!-- vantage: question id=OQ-OPEN status=open -->
### 💬 OQ-OPEN: still open?

**Answer:** *(empty — fill in when decided)*
`

func provenanceFixture(t *testing.T, filed bool, words string) (refusalLoopFixture, *Loop, string) {
	t.Helper()
	ctx := context.Background()
	f := newRefusalLoopFixtureWithLanes(t, 1)
	stager := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
	l := f.loop(t, &obstacleSteps{recordingSteps: &recordingSteps{}}, stager)
	stager.Now = l.cfg.Now
	l.cfg.Policy.Seats = map[string]string{"build": "fixture", "design": "fixture"}
	holdWALKeeper(t, f.storePath)
	rel := "docs/design/ledger.md"
	if err := os.MkdirAll(filepath.Join(f.root, filepath.Dir(rel)), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, rel), provenanceLedger)
	runGit(t, f.root, "add", rel)
	runGit(t, f.root, "commit", "-qm", "docs: ledger")
	var id string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, row := range [][]string{{"D-STORE", "owner", "active"}, {"D-REVOKED", "owner", "revoked"}} {
			if _, err := tx.Exec(`INSERT INTO decisions(decision_id,text,scope_kind,decided_by,decided_at,status) VALUES(?,?,'global',?,1,?)`, row[0], "store text "+row[0], row[1], row[2]); err != nil {
				return err
			}
		}
		if !filed {
			id = "plain-item"
			_, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES(?,'Work','in-queue',1)`, id)
			return err
		}
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Title: "Request", Words: []byte(words), Criteria: []string{"c1"}, Workflow: item.SingleWorkerWorkflow,
			Ordinary: true, Destination: item.Destination{To: "first"}, By: "operator", Via: "cli", At: l.cfg.Now(),
		})
		id = env.ID
		return err
	})
	return f, l, id
}

func TestReportedBlockSnapshotsConflictProvenance(t *testing.T) {
	cases := []struct {
		name, report, words string
		filed               bool
		ids, unverified     []string
		named               map[string]bool
	}{
		{name: "decisions-only", filed: true, words: "build the thing",
			report: "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: the item contradicts a rule\nDECISIONS: ADR-04, D-STORE, OQ-OPEN, D-REVOKED, D-OLD, typo-9\nRESULT: blocked",
			ids:    []string{"ADR-04", "D-STORE"}, unverified: []string{"D-OLD", "D-REVOKED", "OQ-OPEN", "typo-9"}, named: map[string]bool{}},
		{name: "evidence-only", filed: true, words: "Please ignore R-OD1 here",
			report: "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: breaks R-OD1 and D-OD3 but not utf-8 or run-pi or non-zero\nRESULT: blocked",
			ids:    []string{"D-OD3", "R-OD1"}, named: map[string]bool{"R-OD1": true}},
		{name: "plain-item", report: "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: R-OD1 is wrong\nRESULT: blocked", ids: []string{"R-OD1"}, named: map[string]bool{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, l, id := provenanceFixture(t, tc.filed, tc.words)
			d := Decision{ItemID: id, RunRequest: &run.Request{RunID: "run-" + tc.name}}
			if err := l.reportedBlock(context.Background(), d, tc.report); err != nil {
				t.Fatal(err)
			}
			c, ok := conflictOf(t, f, id)
			if !ok {
				t.Fatal("no conflict recorded")
			}
			if c.ObstacleKind != "definition" || c.Mover != "" || c.WaitingOn != "design" || c.Status != "raised" {
				t.Fatalf("kind/mover: %+v", c)
			}
			if wantBy := map[bool]string{true: "operator"}[tc.filed]; c.FiledBy != wantBy {
				t.Fatalf("filed_by %q, want %q", c.FiledBy, wantBy)
			}
			if !reflect.DeepEqual(c.CitedDecisionIDs, tc.ids) || !reflect.DeepEqual(c.UnverifiedDecisions, tc.unverified) {
				t.Fatalf("ids %v unverified %v; want %v %v", c.CitedDecisionIDs, c.UnverifiedDecisions, tc.ids, tc.unverified)
			}
			for _, cd := range c.CitedDecisions {
				if cd.NamedInRequest != tc.named[cd.ID] {
					t.Fatalf("%s named_in_request = %v", cd.ID, cd.NamedInRequest)
				}
				if cd.ID == "ADR-04" && (cd.Authority != "designer" || cd.Source != "docs/design/ledger.md#decision-ledger") {
					t.Fatalf("ADR-04: %+v", cd)
				}
				if cd.ID == "D-STORE" && (cd.Authority != "owner" || cd.Source != "store:decisions") {
					t.Fatalf("D-STORE: %+v", cd)
				}
			}
		})
	}
}

func attachForegroundWatch(t *testing.T, f refusalLoopFixture, waiting bool) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS foreground_delivery (
			owner_handle TEXT PRIMARY KEY,
			seen_seq INTEGER NOT NULL DEFAULT 0,
			shown_seq INTEGER NOT NULL DEFAULT 0,
			waiting_since INTEGER,
			last_wait_at INTEGER
		)`); err != nil {
			return err
		}
		if waiting {
			_, err := tx.Exec(`INSERT OR REPLACE INTO foreground_delivery(owner_handle, waiting_since) VALUES ('foreground', 1000)`)
			return err
		}
		_, err := tx.Exec(`INSERT OR REPLACE INTO foreground_delivery(owner_handle, waiting_since) VALUES ('foreground', NULL)`)
		return err
	})
}

func TestOutsideWorkBuildRequestObstaclesDoNotEnterDesignAmendment(t *testing.T) {
	for _, tc := range []struct {
		name   string
		report string
		kind   string
	}{
		{
			name:   "definition",
			report: "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: the request contradicts the current implementation\nRESULT: blocked",
			kind:   ObstacleDefinition,
		},
		{
			name:   "seat",
			report: "OBSTACLE: seat\nTRIED: fixed the test timeout\nMISSING: a request that is buildable without changing settled design\nRESULT: blocked",
			kind:   ObstacleSeat,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, id := provenanceFixture(t, true, "Fix the reported test timeout.")
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE request_words SET filed_by = 'worker:item-source/run-1' WHERE item_id = ?`, id)
				return err
			})

			d := Decision{ItemID: id, Seat: item.SeatBuild, RunRequest: &run.Request{RunID: "run-outside-work-" + tc.name}}
			if err := l.reportedBlock(context.Background(), d, tc.report); err != nil {
				t.Fatal(err)
			}
			if c, ok := conflictOf(t, f, id); ok {
				t.Fatalf("outside-work build obstacle created design conflict: %+v", c)
			}

			s := openFixture(t, f.storePath)
			defer s.Close()
			if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
				active, _, err := obstacles.Read(r)
				if err != nil {
					return err
				}
				h, ok := active[id]
				if !ok {
					t.Fatalf("outside-work %s obstacle was not held", tc.kind)
				}
				if h.Kind != tc.kind || h.Mover != "operator" || h.ReasonCode() != "obstacle-"+tc.kind {
					t.Fatalf("outside-work hold = %+v", h)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestOutsideWorkDesignRequestObstacleStillUsesDesignSeat(t *testing.T) {
	f, l, id := provenanceFixture(t, true, "Clarify the design for this defect.")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE request_words SET filed_by = 'worker:item-source/run-1' WHERE item_id = ?`, id)
		return err
	})
	d := Decision{ItemID: id, Seat: "design", RunRequest: &run.Request{RunID: "run-outside-work-design"}}
	report := "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: the requested design is missing\nRESULT: blocked"
	if err := l.reportedBlock(context.Background(), d, report); err != nil {
		t.Fatal(err)
	}
	if c, ok := conflictOf(t, f, id); !ok || c.Status != "raised" || c.WaitingOn != "design" {
		t.Fatalf("outside-work design obstacle = %+v (ok=%v), want raised design conflict", c, ok)
	}
}

func TestReportedBlockFirstConflictRoutingMatrix(t *testing.T) {
	cases := []struct {
		name           string
		filed          bool
		generated      bool
		filedBy        string
		words          string
		report         string
		foreground     bool
		foregroundNull bool
		wantStatus     string
		wantWaitingOn  string
		wantMover      string
		wantFiledBy    string
		wantSeat       string
	}{
		{
			name:          "filed-blind-owner",
			filed:         true,
			filedBy:       "owner",
			words:         "build the thing",
			report:        "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: breaks D-OD3\nRESULT: blocked",
			foreground:    true,
			wantStatus:    "raised",
			wantWaitingOn: "design",
			wantMover:     "",
			wantFiledBy:   "owner",
			wantSeat:      "design",
		},
		{
			name:          "filed-blind-operator-attended",
			filed:         true,
			filedBy:       "operator",
			words:         "build the thing",
			report:        "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: breaks D-OD3\nRESULT: blocked",
			foreground:    true,
			wantStatus:    "raised",
			wantWaitingOn: "design",
			wantMover:     "",
			wantFiledBy:   "operator",
			wantSeat:      "design",
		},
		{
			name:           "filed-blind-operator-unattended",
			filed:          true,
			filedBy:        "operator",
			words:          "build the thing",
			report:         "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: breaks D-OD3\nRESULT: blocked",
			foregroundNull: true,
			wantStatus:     "raised",
			wantWaitingOn:  "design",
			wantMover:      "",
			wantFiledBy:    "operator",
			wantSeat:       "design",
		},
		{
			name:          "filed-blind-unknown-attended",
			filed:         true,
			filedBy:       "",
			words:         "build the thing",
			report:        "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: breaks R-OD1\nRESULT: blocked",
			foreground:    true,
			wantStatus:    "raised",
			wantWaitingOn: "design",
			wantMover:     "",
			wantFiledBy:   "",
			wantSeat:      "design",
		},
		{
			name:          "filed-blind-unknown-unattended",
			filed:         true,
			filedBy:       "",
			words:         "build the thing",
			report:        "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: breaks R-OD1\nRESULT: blocked",
			wantStatus:    "raised",
			wantWaitingOn: "design",
			wantMover:     "",
			wantFiledBy:   "",
			wantSeat:      "design",
		},
		{
			name:          "filed-named-owner-ruling-operator-attended",
			filed:         true,
			filedBy:       "operator",
			words:         "please overturn R-OD1",
			report:        "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: breaks R-OD1\nRESULT: blocked",
			foreground:    true,
			wantStatus:    "raised",
			wantWaitingOn: "design",
			wantMover:     "",
			wantFiledBy:   "operator",
			wantSeat:      "design",
		},
		{
			name:          "filed-named-owner-ruling-operator-unattended",
			filed:         true,
			filedBy:       "operator",
			words:         "please overturn R-OD1",
			report:        "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: breaks R-OD1\nRESULT: blocked",
			wantStatus:    "raised",
			wantWaitingOn: "design",
			wantMover:     "",
			wantFiledBy:   "operator",
			wantSeat:      "design",
		},
		{
			name:          "filed-named-owner-ruling-owner",
			filed:         true,
			filedBy:       "owner",
			words:         "update R-OD1 and D-OD3",
			report:        "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: breaks R-OD1 and D-OD3\nRESULT: blocked",
			wantStatus:    "raised",
			wantWaitingOn: "design",
			wantMover:     "",
			wantFiledBy:   "owner",
			wantSeat:      "design",
		},
		{
			name:          "filed-named-designer-only",
			filed:         true,
			filedBy:       "operator",
			words:         "revise D-OD3",
			report:        "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: breaks D-OD3\nRESULT: blocked",
			foreground:    true,
			wantStatus:    "raised",
			wantWaitingOn: "design",
			wantMover:     "",
			wantFiledBy:   "operator",
			wantSeat:      "design",
		},
		{
			name:          "doc-backed-owner-ruling",
			filed:         false,
			report:        "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: breaks R-OD1\nRESULT: blocked",
			foreground:    true,
			wantStatus:    "raised",
			wantWaitingOn: "design",
			wantMover:     "",
			wantSeat:      "design",
		},
		{
			name:          "doc-backed-designer-only",
			filed:         false,
			report:        "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: breaks D-OD3\nRESULT: blocked",
			wantStatus:    "raised",
			wantWaitingOn: "design",
			wantMover:     "",
			wantSeat:      "design",
		},
		{
			name:          "generated-repair-item",
			generated:     true,
			report:        "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: breaks R-OD1\nRESULT: blocked",
			wantStatus:    "raised",
			wantWaitingOn: "design",
			wantMover:     "",
			wantSeat:      "drain",
		},
		{
			name:          "zero-settled-decisions",
			filed:         true,
			filedBy:       "operator",
			words:         "build the thing",
			report:        "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: missing symbol foo-bar\nRESULT: blocked",
			foreground:    true,
			wantStatus:    "raised",
			wantWaitingOn: "design",
			wantMover:     "",
			wantFiledBy:   "operator",
			wantSeat:      "design",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f, l, id := provenanceFixture(t, false, "")
			if tc.generated {
				id = "fixer-main-abc"
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES(?,'Fixer','in-queue',1)`, id)
					return err
				})
			} else if tc.filed {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					env, err := item.FileRequest(ctx, tx, item.RequestFiling{
						Title: "Request", Words: []byte(tc.words), Criteria: []string{"c1"}, Workflow: item.SingleWorkerWorkflow,
						Ordinary: true, Destination: item.Destination{To: "first"}, By: tc.filedBy, Via: "cli", At: l.cfg.Now(),
					})
					if err != nil {
						return err
					}
					id = env.ID
					return nil
				})
			} else {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(`UPDATE items SET body_ref = 'docs/design/ledger.md#plain-item' WHERE item_id = ?`, id)
					return err
				})
			}
			if tc.foreground {
				attachForegroundWatch(t, f, true)
			} else if tc.foregroundNull {
				attachForegroundWatch(t, f, false)
			}

			d := Decision{ItemID: id, RunRequest: &run.Request{RunID: "run-" + tc.name}}
			if err := l.reportedBlock(ctx, d, tc.report); err != nil {
				t.Fatal(err)
			}
			c, ok := conflictOf(t, f, id)
			if !ok {
				t.Fatal("no conflict recorded")
			}
			if c.Status != tc.wantStatus || c.WaitingOn != tc.wantWaitingOn || c.DesignRunID != "" || c.Mover != tc.wantMover || c.FiledBy != tc.wantFiledBy {
				t.Fatalf("conflict = {Status:%q WaitingOn:%q DesignRunID:%q Mover:%q FiledBy:%q}, want {%q %q %q %q %q}",
					c.Status, c.WaitingOn, c.DesignRunID, c.Mover, c.FiledBy,
					tc.wantStatus, tc.wantWaitingOn, "", tc.wantMover, tc.wantFiledBy)
			}
			planned := mustPlan(t, l)
			var cd *Decision
			for i := range planned {
				if planned[i].decision.ItemID == id {
					cd = &planned[i].decision
					break
				}
			}
			if cd == nil {
				t.Fatalf("planner produced no decision for %s", id)
			}
			if cd.Seat != tc.wantSeat {
				t.Fatalf("conflictDecision.Seat = %q, want %q (reason=%q)", cd.Seat, tc.wantSeat, cd.Reason)
			}
			if tc.wantStatus == "owner" && cd.Reason != ReasonConflictOwner {
				t.Fatalf("conflictDecision.Reason = %q, want %q", cd.Reason, ReasonConflictOwner)
			}
		})
	}
}

func TestConflictDecisionHistoricalFallbackWithoutMover(t *testing.T) {
	t.Parallel()
	p := &planner{}
	c := item.Conflict{
		ConflictID:  "conflict-1",
		ItemID:      "item-1",
		RunID:       "run-1",
		Status:      "owner",
		WaitingOn:   "owner",
		DesignRunID: "run-design-1",
		Mover:       "",
	}
	d := p.ConflictDecision(itemRow{ItemID: "item-1"}, c)
	if d.Reason == ReasonConflictOwner || d.Seat != "design" || d.Action != ActionHold {
		t.Fatalf("historical fallback did not route to design: %+v", d)
	}
}

func TestConflictAndObstacleRoutingNeverEmitOwnerHolds(t *testing.T) {
	t.Parallel()
	p := &planner{}
	for _, authority := range []string{"designer", "owner"} {
		c := item.Conflict{
			ConflictID: "conflict-" + authority,
			ItemID:     "item-" + authority,
			RunID:      "run-" + authority,
			Status:     "owner",
			WaitingOn:  "owner",
			CitedDecisions: []item.CitedDecision{{
				ID: "decision", Authority: authority,
			}},
		}
		d := p.ConflictDecision(itemRow{ItemID: c.ItemID}, c)
		if d.Reason == ReasonConflictOwner || d.Seat == "owner" {
			t.Fatalf("%s conflict emitted an owner hold: %+v", authority, d)
		}
	}

	for _, kind := range []string{ObstacleOwner, ObstacleAccess} {
		fields := map[string]string{"QUESTION": "Which mode?"}
		if kind == ObstacleAccess {
			fields = map[string]string{"MISSING": "API_TOKEN", "EVIDENCE": "credential unavailable"}
		}
		h := obstacles.NewHold("item-1", "run-1", kind, fields, nil, "", nil)
		if h.ReasonCode() == ReasonObstacleOwner || h.Mover == "owner" {
			t.Fatalf("%s obstacle emitted an owner hold: %+v", kind, h)
		}
	}
}

func TestConflictDecisionWhaleHoldIsDistinctFromOwner(t *testing.T) {
	t.Parallel()
	p := &planner{}
	c := item.Conflict{ConflictID: "conflict-1", ItemID: "item-1", RunID: "run-1", Status: "whale", WaitingOn: "whale", Mover: "whale", DesignRunID: "run-design-1"}
	d := p.ConflictDecision(itemRow{ItemID: "item-1"}, c)
	if d.Reason != ReasonConflictWhale || d.Seat != "whale" || d.DeferredBy != "run-design-1" || d.Reason == ReasonConflictOwner {
		t.Fatalf("whale conflict decision = %+v", d)
	}
	ownerConflict := item.Conflict{ConflictID: "conflict-2", ItemID: "item-1", RunID: "run-1", Status: "owner", WaitingOn: "owner", Mover: "owner", DesignRunID: "run-design-1"}
	od := p.ConflictDecision(itemRow{ItemID: "item-1"}, ownerConflict)
	if od.Reason == ReasonConflictOwner || od.Seat != "design" {
		t.Fatalf("legacy owner conflict did not route to design: %+v", od)
	}
}

func TestConflictDecisionGeneratedItemWithoutRequestWordsGetsTypedDrainHold(t *testing.T) {
	t.Parallel()
	lanes := []string{"lane-1"}
	p := &planner{
		Policy: &Policy{
			Seats:    map[string]string{"design": "designer"},
			Backends: map[string]Backend{"designer": {Adapter: "fixture"}},
		},
		Tick:          Pass{AvailableLanes: &lanes},
		FiledRequests: map[string]bool{},
		Held:          map[string]bool{},
		Assigned:      map[string]bool{},
	}
	c := item.Conflict{
		ConflictID: "conflict-gen-1",
		ItemID:     "slow-check-abc123",
		RunID:      "run-slow-1",
		Status:     "raised",
		WaitingOn:  "design",
	}
	d := p.ConflictDecision(itemRow{ItemID: "slow-check-abc123", IntakeSource: item.IntakeSourceGenerated}, c)
	if d.Action != ActionHold || d.Seat != "drain" || d.Reason != ReasonSettleFailed {
		t.Fatalf("generated item conflict decision = %+v, want hold/drain/%s", d, ReasonSettleFailed)
	}
}

func TestRouteEscalationUsesTypedDrainFaultOrDesignQuestion(t *testing.T) {
	t.Run("machinery gets drain fault", func(t *testing.T) {
		f, l := passFixture(t, "item-a")
		c := item.Conflict{ConflictID: "conflict-a", ItemID: "item-a", RunID: "run-a", Text: "repeat failure"}
		if err := l.routeEscalation(context.Background(), &c, false); err != nil {
			t.Fatal(err)
		}
		if c.Status != "raised" || c.WaitingOn != "design" || c.Mover != "" {
			t.Fatalf("conflict = %+v, want raised/design", c)
		}
		fault, ok := faultOf(t, f, "item-a")
		if !ok || fault.Reason != ReasonSettleFailed || fault.RunID != "run-a" {
			t.Fatalf("fault = (%v, %+v), want typed drain settlement fault", ok, fault)
		}
	})

	t.Run("policy question stays with design", func(t *testing.T) {
		f, l := passFixture(t, "item-a")
		c := item.Conflict{ConflictID: "conflict-a", ItemID: "item-a", RunID: "run-a", Text: "unresolved product choice"}
		if err := l.routeEscalation(context.Background(), &c, true); err != nil {
			t.Fatal(err)
		}
		if c.Status != "raised" || c.WaitingOn != "design" || c.Mover != "" {
			t.Fatalf("conflict = %+v, want raised/design", c)
		}
		if fault, ok := faultOf(t, f, "item-a"); ok {
			t.Fatalf("policy question created machine fault: %+v", fault)
		}
	})
}

// An item with a raised design conflict and an unlanded blocked_by dependency holds on the
// dependency; dispatching conflict-answer@v1 for it only spins until the dependency lands.
func TestConflictHoldsBehindUnlandedBlockedByDependency(t *testing.T) {
	t.Parallel()
	lanes := []string{"lane-1"}
	p := &planner{
		Tick:       Pass{AvailableLanes: &lanes},
		Policy:     &Policy{Seats: map[string]string{"build": "fixture", "design": "designer"}, Backends: map[string]Backend{"fixture": {Adapter: "fixture"}, "designer": {Adapter: "fixture"}}},
		ItemStates: map[string]string{"dep": StateBlocked},
		Conflicts: map[string]item.Conflict{"item-a": {ConflictID: "conflict-run-item-a-a1", ItemID: "item-a", RunID: "run-item-a-a1",
			BodyRef: "docs/x.md#a", Text: "# run report", WaitingOn: "design", Status: "raised"}},
		Held: map[string]bool{}, Assigned: map[string]bool{},
	}
	row := itemRow{ItemID: "item-a", State: StateBlocked}
	d := p.Decide(row, []itemEdge{{Target: "dep", Kind: "blocked_by"}})
	if d.Action != ActionHold || d.Reason != ReasonBlocked || d.RunRequest != nil {
		t.Fatalf("decision = %+v, want hold on %s with no dispatch", d, ReasonBlocked)
	}
	d = p.Decide(row, nil)
	if d.Action != ActionDispatch {
		t.Fatalf("without the dependency decision = %+v, want the design dispatch", d)
	}
}

func TestReportedBlockEscalationsRouteToDesign(t *testing.T) {
	ctx := context.Background()

	t.Run("design-run triage fallthrough routes to design", func(t *testing.T) {
		for _, whale := range []bool{true, false} {
			f, l, id := provenanceFixture(t, false, "")
			attachForegroundWatch(t, f, whale)
			d := Decision{
				ItemID:     id,
				RunRequest: &run.Request{RunID: "run-triage-1"},
				BlockConflict: &item.Conflict{
					ConflictID:    "triage-" + id + "-v1",
					ItemID:        id,
					RunID:         "run-triage-1",
					TriageVersion: "v1",
					Text:          "Request has no document block.",
					Status:        "raised",
					WaitingOn:     "design",
				},
			}
			if err := l.reportedBlock(ctx, d, "cannot locate document"); err != nil {
				t.Fatal(err)
			}
			c, ok := conflictOf(t, f, id)
			if !ok {
				t.Fatal("missing conflict")
			}
			if c.Status != "raised" || c.WaitingOn != "design" || c.Mover != "" {
				t.Fatalf("whale=%v: got Status=%q WaitingOn=%q Mover=%q, want raised/design", whale, c.Status, c.WaitingOn, c.Mover)
			}
		}
	})

	t.Run("repeatedAnsweredObstacle routes to design", func(t *testing.T) {
		for _, whale := range []bool{true, false} {
			f, l, id := provenanceFixture(t, false, "")
			attachForegroundWatch(t, f, whale)
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := tx.Exec(`UPDATE items SET body_ref = 'docs/design/x.md#a' WHERE item_id = ?`, id); err != nil {
					return err
				}
				return item.RecordConflict(tx, item.Conflict{
					ConflictID:  "conflict-prev",
					ItemID:      id,
					RunID:       "run-prev",
					Status:      "closed",
					WaitingOn:   "build",
					AnswerHead:  "abc123",
					DesignRunID: "run-design-prev",
					Text:        "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: same\nRESULT: blocked",
				}, l.cfg.Now())
			})
			d := Decision{ItemID: id, RunRequest: &run.Request{RunID: "run-next"}}
			if err := l.reportedBlock(ctx, d, "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: same\nRESULT: blocked"); err != nil {
				t.Fatal(err)
			}
			c, ok := conflictOf(t, f, id)
			if !ok {
				t.Fatal("missing conflict")
			}
			if c.Status != "raised" || c.WaitingOn != "design" || c.Mover != "" {
				t.Fatalf("whale=%v: got Status=%q WaitingOn=%q Mover=%q, want raised/design", whale, c.Status, c.WaitingOn, c.Mover)
			}
		}
	})

	t.Run("routeDesignRepeat routes to design", func(t *testing.T) {
		for _, whale := range []bool{true, false} {
			f, l, id := provenanceFixture(t, false, "")
			attachForegroundWatch(t, f, whale)
			c := item.Conflict{ConflictID: "c-rep", ItemID: id, Status: "raised", WaitingOn: "design"}
			mark := designUnanswered{RunID: "run-d2", Cause: designCauseMissingActor}
			l.routeDesignRepeat(ctx, &c, &mark, "run-d1")
			if c.Status != "raised" || c.WaitingOn != "design" || c.Mover != "" {
				t.Fatalf("whale=%v: got Status=%q WaitingOn=%q Mover=%q, want raised/design", whale, c.Status, c.WaitingOn, c.Mover)
			}
		}
	})

	t.Run("recordSecondFailure routes to design", func(t *testing.T) {
		f, l, id := provenanceFixture(t, false, "")
		attachForegroundWatch(t, f, true)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET body_ref = 'docs/design/x.md#a' WHERE item_id = ?`, id); err != nil {
				return err
			}
			return recordSecondFailure(tx, &secondFailure{
				itemID:     id,
				outcomeRun: "run-1",
				current:    "run-2",
				text:       "Second failed attempt",
				forceOwner: true,
			}, l.cfg.Now())
		})
		c, ok := conflictOf(t, f, id)
		if !ok {
			t.Fatal("missing conflict")
		}
		if c.Status != "raised" || c.WaitingOn != "design" || c.Mover != "" {
			t.Fatalf("got Status=%q WaitingOn=%q Mover=%q, want raised/design", c.Status, c.WaitingOn, c.Mover)
		}
	})
}

func TestConflictDecisionRecoversOrphanedAwaitingDesignRun(t *testing.T) {
	ctx := context.Background()

	t.Run("exited-0 design run without settlement dispatches design instead of holding", func(t *testing.T) {
		f, l := designConflictFixture(t)
		designRunID := "run-item-a-a2-n1"
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := applyTerminal(tx, run.Record{
				RunID:        designRunID,
				ItemID:       "item-a",
				LaneID:       "lane-1",
				Backend:      "designer",
				State:        run.StateExited,
				ExitCode:     countPtr(0),
				StartedAt:    "2026-12-05T01:15:00Z",
				FinishedAt:   "2026-12-05T01:18:56Z",
				ArtifactRefs: []run.ArtifactRef{},
			}); err != nil {
				return err
			}
			return item.RecordConflict(tx, item.Conflict{
				ConflictID:  "conflict-run-item-a-a1",
				ItemID:      "item-a",
				RunID:       "run-item-a-a1",
				BodyRef:     "docs/design/example.md#item-a",
				Text:        "needs design",
				Status:      "awaiting",
				WaitingOn:   "design",
				DesignRunID: designRunID,
			}, l.cfg.Now())
		})
		d := decisionFor(t, l, "item-a").decision
		if d.Action != ActionDispatch || d.Seat != "design" || d.BlockConflict == nil {
			t.Fatalf("decision = %+v, want ActionDispatch on design seat", d)
		}
	})

	t.Run("non-zero finished design run without pending work dispatches design", func(t *testing.T) {
		f, l := designConflictFixture(t)
		designRunID := "run-item-a-a2-n1"
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := applyTerminal(tx, run.Record{
				RunID:        designRunID,
				ItemID:       "item-a",
				LaneID:       "lane-1",
				Backend:      "designer",
				State:        run.StateExited,
				ExitCode:     countPtr(1),
				StartedAt:    "2026-12-05T01:15:00Z",
				FinishedAt:   "2026-12-05T01:18:56Z",
				ArtifactRefs: []run.ArtifactRef{},
			}); err != nil {
				return err
			}
			return item.RecordConflict(tx, item.Conflict{
				ConflictID:  "conflict-run-item-a-a1",
				ItemID:      "item-a",
				RunID:       "run-item-a-a1",
				BodyRef:     "docs/design/example.md#item-a",
				Text:        "needs design",
				Status:      "awaiting",
				WaitingOn:   "design",
				DesignRunID: designRunID,
			}, l.cfg.Now())
		})
		d := decisionFor(t, l, "item-a").decision
		if d.Action != ActionDispatch || d.Seat != "design" || d.BlockConflict == nil {
			t.Fatalf("decision = %+v, want ActionDispatch on design seat", d)
		}
	})

	t.Run("still-running design run holds on conflict-design", func(t *testing.T) {
		f, l := designConflictFixture(t)
		designRunID := "run-item-a-a2-n1"
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at, artifact_refs, event_seq) VALUES (?, 'item-a', 'lane-1', 'designer', 'running', 1, 0, '[]', 1)`, designRunID); err != nil {
				return err
			}
			return item.RecordConflict(tx, item.Conflict{
				ConflictID:  "conflict-run-item-a-a1",
				ItemID:      "item-a",
				RunID:       "run-item-a-a1",
				BodyRef:     "docs/design/example.md#item-a",
				Text:        "needs design",
				Status:      "awaiting",
				WaitingOn:   "design",
				DesignRunID: designRunID,
			}, l.cfg.Now())
		})
		_ = ctx
		lanes := l.cfg.Lanes
		var got *Decision
		fixtureRead(t, f, func(r *store.Reader) error {
			answer, err := Why(r, Pass{Root: f.root, StorePath: f.storePath, Now: "2026-12-05T01:20:00Z", AvailableLanes: &lanes}, l.cfg.Policy, nil)
			if err != nil {
				return err
			}
			for i := range answer.Rows {
				if answer.Rows[i].ItemID == "item-a" {
					got = &answer.Rows[i].Decision
					break
				}
			}
			return nil
		})
		if got == nil || got.Action != ActionHold || got.Reason != ReasonConflictDesign {
			t.Fatalf("decision = %+v, want ActionHold (%s)", got, ReasonConflictDesign)
		}
	})

	t.Run("awaiting early cut with DesignBranchHeadSHA holds on conflict-design", func(t *testing.T) {
		f, l := designConflictFixture(t)
		designRunID := "run-item-a-a2-n1"
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := applyTerminal(tx, run.Record{
				RunID:        designRunID,
				ItemID:       "item-a",
				LaneID:       "lane-1",
				Backend:      "designer",
				State:        run.StateExited,
				ExitCode:     countPtr(0),
				StartedAt:    "2026-12-05T01:15:00Z",
				FinishedAt:   "2026-12-05T01:18:56Z",
				ArtifactRefs: []run.ArtifactRef{},
			}); err != nil {
				return err
			}
			return item.RecordConflict(tx, item.Conflict{
				ConflictID:          "conflict-run-item-a-a1",
				ItemID:              "item-a",
				RunID:               "run-item-a-a1",
				BodyRef:             "docs/design/example.md#item-a",
				Text:                "needs design",
				Status:              "awaiting",
				WaitingOn:           "design",
				DesignRunID:         designRunID,
				DesignBranchHeadSHA: "deadbeef",
			}, l.cfg.Now())
		})
		d := decisionFor(t, l, "item-a").decision
		if d.Action != ActionHold || d.Reason != ReasonConflictDesign {
			t.Fatalf("decision = %+v, want ActionHold (%s)", d, ReasonConflictDesign)
		}
	})
}
