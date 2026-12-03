package drain_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

func TestReleaseModeCLIRoundTrip(t *testing.T) {
	t.Parallel()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	code, out := invoke(t, "release-mode", "--store", storePath, "--enable", "--json")
	if code != 0 {
		t.Fatalf("enable exit=%d out=%s", code, out)
	}
	var st heavy.ReleaseModeState
	if err := json.Unmarshal(out, &st); err != nil || !st.Enabled {
		t.Fatalf("enable json=%s err=%v", out, err)
	}

	code, out = invoke(t, "release-mode", "--store", storePath, "--status")
	if code != 0 || !strings.Contains(string(out), "release mode enabled") {
		t.Fatalf("status exit=%d out=%s", code, out)
	}

	code, out = invoke(t, "release-mode", "--store", storePath, "--disable", "--json")
	if code != 0 {
		t.Fatalf("disable exit=%d out=%s", code, out)
	}
	if err := json.Unmarshal(out, &st); err != nil || st.Enabled {
		t.Fatalf("disable json=%s err=%v", out, err)
	}
}
