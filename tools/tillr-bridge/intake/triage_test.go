package intake

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr/store"
)

func validTriageDecision(route string) TriageDecision {
	return TriageDecision{
		Route: route, Kind: "bug", Reason: "triage evidence is checkable",
		CanonicalRef: "item-canonical", DuplicateRefs: []string{"fake:T-duplicate"},
		NextActor: "build", RouteVersion: 1,
		Criteria: []string{"the observed failure no longer occurs"},
		Question: "What exact command produced the failure?",
	}
}

func TestTriageDecisionSixRoutesRejectsBareTriaged(t *testing.T) {
	dec := validTriageDecision(TriageRouteCanonicalBug)
	dec.Route = ""
	if err := ValidateTriageDecision(dec); err == nil || !strings.Contains(err.Error(), "triage-route-required") {
		t.Fatalf("bare route error = %v, want triage-route-required", err)
	}

	for _, route := range []string{TriageRouteDuplicate, TriageRouteCanonicalBug, TriageRouteInvestigation, TriageRouteOwnerJudgment, TriageRouteNeedsInfo, TriageRouteClosed} {
		dec := validTriageDecision(route)
		if err := ValidateTriageDecision(dec); err != nil {
			t.Fatalf("valid %s: %v", route, err)
		}
		dec.NextActor = ""
		if err := ValidateTriageDecision(dec); err == nil || !strings.Contains(err.Error(), "next-actor-required") {
			t.Errorf("%s missing next actor: %v", route, err)
		}
	}

	dec = validTriageDecision(TriageRouteCanonicalBug)
	dec.RouteVersion = 0
	if err := ValidateTriageDecision(dec); err == nil || !strings.Contains(err.Error(), "route-version-required") {
		t.Errorf("missing route version: %v", err)
	}
	dec = validTriageDecision(TriageRouteCanonicalBug)
	dec.Kind = ""
	if err := ValidateTriageDecision(dec); err == nil || !strings.Contains(err.Error(), "triage-kind-required") {
		t.Errorf("missing kind: %v", err)
	}
	dec = validTriageDecision(TriageRouteCanonicalBug)
	dec.CanonicalRef = ""
	if err := ValidateTriageDecision(dec); err == nil || !strings.Contains(err.Error(), "canonical-ref-required") {
		t.Errorf("missing canonical ref: %v", err)
	}
	dec = validTriageDecision(TriageRouteCanonicalBug)
	dec.Criteria = nil
	if err := ValidateTriageDecision(dec); err == nil || !strings.Contains(err.Error(), "checkable-criteria-required") {
		t.Errorf("missing criteria: %v", err)
	}
	dec = validTriageDecision(TriageRouteDuplicate)
	dec.DuplicateRefs = nil
	if err := ValidateTriageDecision(dec); err == nil || !strings.Contains(err.Error(), "duplicate-ref-required") {
		t.Errorf("missing duplicate ref: %v", err)
	}
	dec = validTriageDecision(TriageRouteNeedsInfo)
	dec.Question = ""
	if err := ValidateTriageDecision(dec); err == nil || !strings.Contains(err.Error(), "question-required") {
		t.Errorf("missing question: %v", err)
	}
}

func TestSemanticDuplicateUsesCurrentWork(t *testing.T) {
	current := TriageEvidence{
		Component: "ticket intake", Symptoms: []string{"cursor stalls before item creation"},
		Reproduction: "deliver one malformed event",
	}
	candidates := []TriageCandidate{{
		Reference: "item-7",
		TriageEvidence: TriageEvidence{
			Component: "ticket intake", Symptoms: []string{"cursor stalls before item creation"},
			Reproduction: "submit malformed payload",
		},
	}}
	ref, ok := FindSemanticDuplicate(current, candidates)
	if !ok || ref != "item-7" {
		t.Fatalf("semantic duplicate = %q, %v; want item-7, true", ref, ok)
	}
	dec := validTriageDecision(TriageRouteDuplicate)
	dec.CanonicalRef = ref
	_, st := setupUnitTestRepoAndStore(t)
	if _, err := settleNoItemTriage(context.Background(), st, "fake", contract.ExternalTicket{ExternalID: "T-duplicate"}, dec, time.Unix(100, 0)); err != nil {
		t.Fatal(err)
	}
	var items, updates int
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT count(*) FROM items`).Scan(&items); err != nil {
			return err
		}
		return r.QueryRow(`SELECT count(*) FROM external_ticket_outbox WHERE operation='update' AND json_extract(payload_json, '$.status') = 'wontfix'`).Scan(&updates)
	}); err != nil {
		t.Fatal(err)
	}
	if items != 0 || updates != 1 {
		t.Fatalf("duplicate items/updates = %d/%d, want 0/1", items, updates)
	}
	// The queued triage-route row is keyed by bridge, external ID, empty link and route version.
	var routeKey, routeComment string
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		var raw string
		if err := r.QueryRow(`SELECT idempotency_key, payload_json FROM external_ticket_outbox WHERE external_id = 'T-duplicate' AND operation = 'update'`).Scan(&routeKey, &raw); err != nil {
			return err
		}
		var req contract.UpdateRequest
		if err := json.Unmarshal([]byte(raw), &req); err != nil {
			return err
		}
		routeComment = req.Comment
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if want := wantOutboundKey("triage-route", "fake", "T-duplicate", "", "1"); routeKey != want {
		t.Fatalf("triage-route key = %q, want %q", routeKey, want)
	}
	if strings.Contains(routeComment, "item-7") {
		t.Fatalf("triage-route comment names internal item: %q", routeComment)
	}

	candidates[0].Component = "roadmap sync"
	candidates[0].Reproduction = "invoke sync on a clean checkout"
	if ref, ok := FindSemanticDuplicate(current, candidates); ok {
		t.Fatalf("different component/reproduction matched %q", ref)
	}
	plan, err := PlanTriage(validTriageDecision(TriageRouteCanonicalBug))
	if err != nil || plan.Door != DoorRequest || !plan.CreatesItem {
		t.Fatalf("non-duplicate plan = %+v, %v; want canonical request", plan, err)
	}
}

func TestTriageClaimIsSerializable(t *testing.T) {
	_, st := setupUnitTestRepoAndStore(t)
	now := time.Unix(100, 0)
	if _, err := settleNoItemTriage(context.Background(), st, "fake", contract.ExternalTicket{ExternalID: "T-1"}, func() TriageDecision {
		closed := validTriageDecision(TriageRouteClosed)
		closed.RouteVersion = 1
		return closed
	}(), now); err != nil {
		t.Fatal(err)
	}
	if _, err := settleNoItemTriage(context.Background(), st, "fake", contract.ExternalTicket{ExternalID: "T-1"}, func() TriageDecision {
		closed := validTriageDecision(TriageRouteClosed)
		closed.RouteVersion = 1
		return closed
	}(), now); !errors.Is(err, ErrStaleTriageRoute) {
		t.Fatalf("second route error = %v, want stale-route-version", err)
	}
	var routes, items, outbox int
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT count(*) FROM external_ticket_triage`).Scan(&routes); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM items`).Scan(&items); err != nil {
			return err
		}
		return r.QueryRow(`SELECT count(*) FROM external_ticket_outbox`).Scan(&outbox)
	}); err != nil {
		t.Fatal(err)
	}
	if routes != 1 || items != 0 || outbox != 1 {
		t.Fatalf("route/item/outbox counts = %d/%d/%d, want 1/0/1", routes, items, outbox)
	}
}

func TestTriageRoutesAtomically(t *testing.T) {
	for _, route := range []string{TriageRouteCanonicalBug, TriageRouteInvestigation, TriageRouteOwnerJudgment, TriageRouteNeedsInfo, TriageRouteClosed} {
		t.Run(route, func(t *testing.T) {
			repo, st := setupUnitTestRepoAndStore(t)
			writeHoldRoutes(t, repo)
			if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
				_, err := tx.Exec(`CREATE TRIGGER fail_triage_outbox BEFORE INSERT ON external_ticket_outbox BEGIN SELECT RAISE(ABORT, 'injected outbox failure'); END`)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			dec := validTriageDecision(route)
			if route == TriageRouteInvestigation || route == TriageRouteOwnerJudgment {
				dec.Criteria = nil
			}
			eng, err := New(Options{
				RepoRoot: repo, Store: st, Bridge: unitBridge("fake"), Client: &stubClient{},
				Triage: &stubTriage{dec: dec}, Now: func() time.Time { return time.Unix(100, 0) },
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = eng.ingestTicket(context.Background(), contract.ExternalTicket{
				ExternalID: "T-atomic", Title: "A narrow failure", Body: "Observed failure.",
				Kind: "question", Trust: "trusted", Origin: "local-agent", Status: "open", Reporter: "reporter",
			}, nil, "", "", "cursor")
			if err == nil {
				t.Fatal("expected injected outbox failure")
			}
			var routes, items, links, outbox int
			if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
				for _, q := range []struct {
					sql string
					dst *int
				}{
					{`SELECT count(*) FROM external_ticket_triage`, &routes},
					{`SELECT count(*) FROM items`, &items},
					{`SELECT count(*) FROM external_ticket_links`, &links},
					{`SELECT count(*) FROM external_ticket_outbox`, &outbox},
				} {
					if err := r.QueryRow(q.sql).Scan(q.dst); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if routes != 0 || items != 0 || links != 0 || outbox != 0 {
				t.Fatalf("committed route/items/links/outbox = %d/%d/%d/%d", routes, items, links, outbox)
			}
		})
	}
}

func TestTriageCandidateReaderExposesOpenWork(t *testing.T) {
	_, st := setupUnitTestRepoAndStore(t)
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items(item_id,title,task,state,kind,updated_at) VALUES ('item-open','Cursor failure','Observed cursor stalls','in-queue','bug',100)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	candidates, err := ReadTriageCandidates(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 || candidates[0].Reference != "item-open" || candidates[0].Body != "Observed cursor stalls" {
		t.Fatalf("candidates = %+v", candidates)
	}
}

func writeHoldRoutes(t *testing.T, repo string) {
	t.Helper()
	cfg := `[intake]
dir = "docs/intake"
paths = ["docs/"]

[[tickets.route]]
kind = "question"
trust = "trusted"
origin = "local-agent"
drain_modes = ["all", "scoped", "only", "none"]
execution = "hold"

[[tickets.route]]
kind = "bug"
trust = "trusted"
origin = "local-agent"
drain_modes = ["all", "scoped", "only", "none"]
execution = "hold"
`
	if err := os.WriteFile(filepath.Join(repo, ".tillr.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
}
