package scenario

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/fakes"
)

// TestScoutRequestsWithoutRunIDAreIndependent covers two compaction scouts sent through the
// provider. Neither brief carries a run ID, and the default scout script answers only turn 1,
// so a shared stateful fake would fail the second scout with an unmatched rule.
func TestScoutRequestsWithoutRunIDAreIndependent(t *testing.T) {
	stateDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(stateDir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := provisionDefaultScout(stateDir, nil); err != nil {
		t.Fatal(err)
	}
	sp := &ScenarioProvider{
		world:     &World{FakeStateDir: stateDir},
		providers: map[string]*fakes.Provider{},
	}
	for i, session := range []string{"11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"} {
		body := `{"session_id":"` + session + `","model":"fake","messages":[{"role":"user","content":[{"type":"text","text":"Generate a concise topic-overview digest. Read-only: do not modify files. Use only the context below.\n\nQuestion:\nWhat changed?\n"}]}]}`
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
		sp.serve(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("scout %d: status %d body %s", i+1, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "Digest: no changes to report.") {
			t.Fatalf("scout %d: no digest in body: %s", i+1, rec.Body.String())
		}
	}
}
