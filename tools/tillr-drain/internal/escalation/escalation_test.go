package escalation

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/intakemeta"
	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/store"
	_ "github.com/mschulkind-oss/tillr/watch"
)

func TestPromoteOwnerHoldInTxIdempotentAndConcrete(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	var first, second *notify.OwnerEscalationNotice
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		first, err = PromoteOwnerHoldInTx(ctx, tx, "item-access-1", "obstacle-access", "missing API_TOKEN in host env", nil, now)
		if err != nil {
			return err
		}
		second, err = PromoteOwnerHoldInTx(ctx, tx, "item-access-1", "obstacle-access", "missing API_TOKEN in host env", nil, now.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if first == nil {
		t.Fatal("expected first PromoteOwnerHoldInTx to return OwnerEscalationNotice")
	}
	if second != nil {
		t.Fatalf("expected second PromoteOwnerHoldInTx to be idempotent (nil), got %+v", second)
	}
	if err := notify.ValidateOwnerEscalationNotice(*first); err != nil {
		t.Fatalf("invalid OwnerEscalationNotice: %v", err)
	}
	for _, opt := range first.Options {
		if strings.Contains(strings.ToLower(opt), "please run ") {
			t.Fatalf("option must not contain Please run X: %q", opt)
		}
	}

	var escTo, escReason string
	var escRung, escEvents int
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		if err := rd.QueryRow(`SELECT COALESCE(escalated_to, ''), COALESCE(escalation_rung, 0), COALESCE(escalation_reason, '') FROM alert_episodes WHERE alert_id = ?`, first.AlertID).
			Scan(&escTo, &escRung, &escReason); err != nil {
			return err
		}
		return rd.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'watch.alert.escalated' AND object_id = ?`, first.AlertID).Scan(&escEvents)
	}); err != nil {
		t.Fatal(err)
	}
	if escTo != "owner" || escRung != 3 || escReason != "obstacle-access" || escEvents != 1 {
		t.Fatalf("got escalated_to=%q rung=%d reason=%q events=%d, want owner/3/obstacle-access/1", escTo, escRung, escReason, escEvents)
	}
}

func TestHandlerRefBoundRejectsNilAndNonFunctions(t *testing.T) {
	var nilFn func()
	for name, h := range map[string]HandlerRef{"nil": {}, "nil func": {Fn: nilFn}, "not a func": {Fn: 3}} {
		if h.Bound() {
			t.Errorf("%s: Bound() = true", name)
		}
	}
	live := HandlerRef{Fn: RouteEscalation}
	if !live.Bound() {
		t.Fatal("a package function is not Bound()")
	}
	if got := NilEntries(map[string]HandlerRef{"a": live, "b": {}}); len(got) != 1 || got[0] != "b" {
		t.Fatalf("NilEntries = %v, want [b]", got)
	}
}

func TestBoundaryNoSplitPresentationFollowsTheLadder(t *testing.T) {
	class, _, mover := BoundaryNoSplitPresentation(RouteEscalation(Input{Whale: true}), "item-x", "")
	if class != "waits on work" || !strings.HasPrefix(mover, "design; ") || !strings.Contains(mover, "OQ-*") {
		t.Errorf("whale active: %q, %q", class, mover)
	}
	class, _, mover = BoundaryNoSplitPresentation(RouteEscalation(Input{}), "item-x", "")
	if class != "waits on work" || !strings.HasPrefix(mover, "design; ") || !strings.Contains(mover, "tillr drain retry --item item-x") {
		t.Errorf("no whale: %q, %q", class, mover)
	}
}

func TestBoundaryNoSplitRemedyNeverNamesApplyForSyncItems(t *testing.T) {
	for _, src := range []string{intakemeta.SyncDesign, intakemeta.SyncPlan} {
		for _, whale := range []bool{true, false} {
			_, _, mover := BoundaryNoSplitPresentation(RouteEscalation(Input{Whale: whale}), "item-s", src)
			if strings.Contains(mover, "tillr item apply") || strings.Contains(mover, "allowed_paths") {
				t.Errorf("%s whale=%v: remedy names apply or allowed_paths: %q", src, whale, mover)
			}
			if !strings.Contains(mover, "tillr:item directive") || !strings.Contains(mover, "tillr drain retry --item item-s") {
				t.Errorf("%s whale=%v: remedy lacks directive or retry: %q", src, whale, mover)
			}
		}
	}
	_, _, mover := BoundaryNoSplitPresentation(RouteEscalation(Input{}), "item-r", intakemeta.Request)
	if !strings.Contains(mover, "tillr item apply") {
		t.Errorf("request item keeps the apply remedy: %q", mover)
	}
}
