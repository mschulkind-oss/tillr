package drain

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// installWorkflowDefinition stores a copy of the git-lean charter under another name, so the
// planner runs the filing-read path, which git-lean skips by design, in a fixture.
func installWorkflowDefinition(t *testing.T, f refusalLoopFixture) {
	t.Helper()
	def, err := definition.GitLean()
	if err != nil {
		t.Fatal(err)
	}
	def.Name = "fixture-workflow"
	raw, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := definition.SetTx(context.Background(), tx, raw)
		return err
	})
}
