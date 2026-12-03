package judgesettle

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestReleaseLaneBeforeReplayRunsOnce(t *testing.T) {
	t.Parallel()
	calls := 0
	c := Candidate{ReplayRelease: &ReplayLaneRelease{Release: func(context.Context, Candidate) (bool, error) {
		calls++
		return true, nil
	}}}
	if c.LaneReleasedForReplay() {
		t.Fatal("lane reported released before the release ran")
	}
	for range 2 {
		if err := c.ReleaseLaneBeforeReplay(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 || !c.LaneReleasedForReplay() {
		t.Fatalf("release calls = %d, released = %v; want 1, true", calls, c.LaneReleasedForReplay())
	}
}

func TestCandidateJSONOmitsRuntimeOnlyFields(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(Candidate{ItemID: "i", Reenabled: []string{"x"}, TrunkAcquitted: true, VerifyFeedback: &VerifyFeedback{}, MirrorRepairCount: 2})
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{"Reenabled", "TrunkAcquitted", "VerifyFeedback", "MirrorRepairCount"} {
		if strings.Contains(string(raw), leaked) {
			t.Fatalf("candidate JSON carries runtime-only field %s: %s", leaked, raw)
		}
	}
}

func TestJudgeReceiptLegacyReadsRetiredGrant(t *testing.T) {
	t.Parallel()
	var old, fresh JudgeReceipt
	if err := json.Unmarshal([]byte(`{"options":{"GrantID":"g"}}`), &old); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"options":{}}`), &fresh); err != nil {
		t.Fatal(err)
	}
	if !old.Legacy || fresh.Legacy {
		t.Fatalf("legacy old=%v fresh=%v; want true, false", old.Legacy, fresh.Legacy)
	}
	raw, _ := json.Marshal(old)
	if strings.Contains(string(raw), "Legacy") {
		t.Fatalf("legacy marker written back: %s", raw)
	}
}

func TestVerifyFindingRecordText(t *testing.T) {
	t.Parallel()
	if got := (VerifyFindingRecord{Criterion: "c1", Reason: "r"}).Text(); got != "c1: r" {
		t.Fatalf("Text() = %q", got)
	}
}
