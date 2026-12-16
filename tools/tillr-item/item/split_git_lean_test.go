package item

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// TestSplitAcceptsGitLeanCharter pins the settle-failed fault: the shipped git-lean charter
// is a Git-landing charter under another name, so a queued request on it must take a split
// the same way a landing-charter request does.
func TestSplitAcceptsGitLeanCharter(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	definitionJSON, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "tillr", "charters", "git-lean", "definition.json"))
	if err != nil {
		t.Fatalf("read git-lean definition: %v", err)
	}
	if _, err := definition.Set(ctx, s, definitionJSON); err != nil {
		t.Fatalf("set git-lean definition: %v", err)
	}

	var parentID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := FileRequest(ctx, tx, RequestFiling{
			Words:       []byte("Parent words"),
			Title:       "Parent",
			Criteria:    []string{"Parent works."},
			Seat:        "build",
			Workflow:    SingleWorkerWorkflow,
			Destination: Destination{To: "last"},
			At:          now,
			By:          "owner",
			Via:         "test",
		})
		if err != nil {
			return err
		}
		parentID = env.ID
		_, err = FileSplit(ctx, tx, parentID, SplitStatement{
			Parts: []SplitPart{{
				Label:    "p1",
				Title:    "Part 1",
				Share:    "Do part 1",
				Required: boolPtr(true),
			}, {
				Label:    "p2",
				Title:    "Part 2",
				Share:    "Do part 2",
				Required: boolPtr(false),
			}},
			Coverage: map[string][]SplitCoverage{
				"c5": {{Part: "p1"}},
			},
		}, now.Add(time.Second))
		return err
	}); err != nil {
		t.Fatalf("split a queued git-lean request: %v", err)
	}
}
