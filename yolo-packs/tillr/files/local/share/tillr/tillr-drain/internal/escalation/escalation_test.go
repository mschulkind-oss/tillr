package escalation

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
