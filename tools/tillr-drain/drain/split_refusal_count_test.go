package drain

import (
	"context"
	"fmt"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// TestOnlyLandedLandingResetsVerifierRefusalCount verifies that a landing attempt that did
// not land leaves the item in the same landing cycle, so its earlier verifier refusals
// still count toward the split threshold.
func TestOnlyLandedLandingResetsVerifierRefusalCount(t *testing.T) {
	for _, tc := range []struct {
		result string
		want   int
	}{
		{"squash-conflict", 3},
		{"refused", 3},
		{"landed", 1},
	} {
		t.Run(tc.result, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			refuse := func(tx *store.Tx, n int) error {
				return appendEffect(tx, RefusalKind, fmt.Sprintf("run-item-a-a%d-n1", n), map[string]any{
					"step": RefusalVerifyNotDone, "item_id": "item-a", "verify_feedback": map[string]any{},
				}, l.cfg.Now())
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				for n := 1; n <= 2; n++ {
					if err := refuse(tx, n); err != nil {
						return err
					}
				}
				if err := appendEffectOn(tx, "land.landing", "item", "item-a", map[string]string{
					"item_id": "item-a", "run_id": "run-item-a-a2-n1", "result": tc.result,
				}, l.cfg.Now()); err != nil {
					return err
				}
				return refuse(tx, 3)
			})
			got, err := l.substantiveVerifierRefusals(context.Background(), "item-a", "")
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("refusals after a %q landing = %d, want %d", tc.result, got, tc.want)
			}
		})
	}
}
