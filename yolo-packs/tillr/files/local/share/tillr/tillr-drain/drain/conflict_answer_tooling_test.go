package drain

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr/store"
)

// A design answer run that names a complete OBSTACLE: tooling is a defective tool, not a
// missing actor. It must not be re-dispatched as an empty design run ("named no next
// actor"); the loop holds the item behind its tooling defect instead.
func TestADesignAnswerNamingToolingObstacleIsHeldNotRedispatched(t *testing.T) {
	f, l, d, base := designAnswerFixture(t)
	report := "The design check cannot run.\n" +
		"OBSTACLE: tooling\n" +
		"COMMAND: go test ./drain -run '^TestSlow$'\n" +
		"EVIDENCE: the test hangs\n" +
		"PATHS: tools/tillr-drain/drain/blocked.go\n" +
		"RESULT: blocked\n"
	c := settleDesignReport(t, f, l, d, base, report)
	if strings.Contains(c.Text, "named no next actor") {
		t.Fatalf("a tooling obstacle was misread as a missing actor:\n%s", c.Text)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		active, _, err := obstacles.Read(r)
		if err != nil {
			return err
		}
		hold, ok := active["item-a"]
		if !ok || hold.ReasonCode() != ReasonObstacleTooling {
			t.Fatalf("item-a hold = %+v (ok=%v), want a %s hold", hold, ok, ReasonObstacleTooling)
		}
		return nil
	})
}
