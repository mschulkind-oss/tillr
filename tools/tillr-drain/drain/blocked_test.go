package drain

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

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
			if c.ObstacleKind != "definition" || c.Mover != "" {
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
