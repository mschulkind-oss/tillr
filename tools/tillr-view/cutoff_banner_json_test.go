package main

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
)

const cutoffBannerStalledText = "Cutoff NOT reached: 2 items stuck in holds above cutoff"

// bannerOf decodes the banner field of a cutoff_split object, or "" when it is absent.
func bannerOf(t *testing.T, split json.RawMessage) string {
	t.Helper()
	var got struct {
		Banner string `json:"banner"`
	}
	if err := json.Unmarshal(split, &got); err != nil {
		t.Fatalf("cutoff_split %s: %v", split, err)
	}
	return got.Banner
}

// status --json with a cutoff stalled carries the banner in cutoff_split; reached and no cutoff do not.
func TestStatusJSONCutoffBanner(t *testing.T) {
	cases := []struct {
		name   string
		cutoff bool
		raw    string
		want   string
	}{
		{"stalled", true, cutoffFaceStalled, cutoffBannerStalledText},
		{"reached", true, cutoffFaceReached, ""},
		{"no cutoff", false, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newServeHarness(t)
			if tc.cutoff {
				seedCutoff(h)
				fakeCutoffPlanner(t, tc.raw, nil)
			}
			env, code := statusFace([]string{"--store", h.store, "--root", t.TempDir()})
			if code != record.ExitOK {
				t.Fatalf("status exited %d, want ok", code)
			}
			var got struct {
				CutoffSplit json.RawMessage `json:"cutoff_split"`
			}
			if err := json.Unmarshal(env.Payload, &got); err != nil {
				t.Fatal(err)
			}
			if !tc.cutoff {
				if got.CutoffSplit != nil {
					t.Fatalf("status --json has cutoff_split without a cutoff: %s", got.CutoffSplit)
				}
				return
			}
			if got.CutoffSplit == nil {
				t.Fatalf("status --json lacks cutoff_split: %s", env.Payload)
			}
			if b := bannerOf(t, got.CutoffSplit); b != tc.want {
				t.Fatalf("status --json banner = %q, want %q", b, tc.want)
			}
			if tc.want == "" && bytes.Contains(got.CutoffSplit, []byte(`"banner"`)) {
				t.Fatalf("status --json carries a banner key with stuck 0: %s", got.CutoffSplit)
			}
		})
	}
}

// waiting --json and waiting --history --json share encodeWaitingJSON: the banner rides in
// cutoff_split when stuck holds remain above the cutoff, and is absent otherwise or without a cutoff.
func TestWaitingJSONCutoffBanner(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"stalled", cutoffFaceStalled, cutoffBannerStalledText},
		{"reached", cutoffFaceReached, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			split := cutoffSplitOf(json.RawMessage(tc.raw))
			if split == nil {
				t.Fatal("cutoffSplitOf = nil, want split")
			}
			var buf bytes.Buffer
			if err := encodeWaitingJSON(&buf, split, "", []waitingRow{{ItemID: "item-x"}}); err != nil {
				t.Fatal(err)
			}
			var got struct {
				CutoffSplit json.RawMessage `json:"cutoff_split"`
			}
			if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
				t.Fatalf("waiting --json object: %v (%s)", err, buf.String())
			}
			if b := bannerOf(t, got.CutoffSplit); b != tc.want {
				t.Fatalf("waiting --json banner = %q, want %q", b, tc.want)
			}
			if tc.want == "" && bytes.Contains(got.CutoffSplit, []byte(`"banner"`)) {
				t.Fatalf("waiting --json carries a banner key with stuck 0: %s", got.CutoffSplit)
			}
		})
	}
}

// Without a cutoff the waiting --json answer keeps its bare array: no cutoff_split, no banner.
func TestWaitingJSONCutoffBannerWithoutCutoff(t *testing.T) {
	var buf bytes.Buffer
	if err := encodeWaitingJSON(&buf, nil, "", []waitingRow{{ItemID: "item-x"}}); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(buf.Bytes(), []byte("banner")) || bytes.Contains(buf.Bytes(), []byte("cutoff_split")) {
		t.Fatalf("waiting --json without a cutoff = %s, want no banner or split", buf.String())
	}
}

// The planner's cutoff_banner is carried into the split; an older planner that omits it gets the
// same text from the stuck count.
func TestCutoffSplitBannerFromPlannerOrFallback(t *testing.T) {
	withField := cutoffSplitOf(json.RawMessage(`{"summary":{"above_cutoff":{"running":0,"ready":0,"stuck_held":2,"blocked":0},"below_cutoff":{"held":1},"cutoff_banner":"` + cutoffBannerStalledText + `"}}`))
	if withField == nil || withField.Banner != cutoffBannerStalledText {
		t.Fatalf("banner from planner = %+v, want %q", withField, cutoffBannerStalledText)
	}
	older := cutoffSplitOf(json.RawMessage(cutoffFaceStalled))
	if older == nil || older.Banner != cutoffBannerStalledText {
		t.Fatalf("banner fallback = %+v, want %q", older, cutoffBannerStalledText)
	}
	reached := cutoffSplitOf(json.RawMessage(cutoffFaceReached))
	if reached == nil || reached.Banner != "" {
		t.Fatalf("banner with stuck 0 = %+v, want none", reached)
	}
}
