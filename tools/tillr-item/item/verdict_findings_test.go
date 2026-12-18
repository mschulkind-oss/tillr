package item

import (
	"encoding/json"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
)

// TestDecodeVerdictEmptyFindingsFollowTheVerdict pins the direct item.verdict write path,
// which the judge does not front: a passing verdict may carry findings: [] or omit them,
// null is refused on any verdict, and a refusing verdict may omit findings (saved shape)
// but must not supply an empty array.
func TestDecodeVerdictEmptyFindingsFollowTheVerdict(t *testing.T) {
	const finding = `[{"kind":"gap","case":"Still absent.","paths":["file:code.go"]}]`
	for _, tc := range []struct {
		name, verdict, findings string
		wantErr                 bool
	}{
		{"done-empty", VerdictDone, `[]`, false},
		{"done-omitted", VerdictDone, ``, false},
		{"done-null", VerdictDone, `null`, true},
		{"not-done-null", VerdictNotDone, `null`, true},
		{"blocked-null", VerdictBlocked, `null`, true},
		{"not-done-empty", VerdictNotDone, `[]`, true},
		{"blocked-empty", VerdictBlocked, `[]`, true},
		{"defective-empty", VerdictDefective, `[]`, true},
		{"not-done-omitted", VerdictNotDone, ``, false},
		{"blocked-finding", VerdictBlocked, finding, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields := map[string]any{
				"item_id":        "item-a",
				"criterion_id":   "c1",
				"criterion_hash": "h",
				"verdict":        tc.verdict,
				"claim_class":    ClaimVerification,
				"reason":         "r",
				"actor_kind":     ActorMechanical,
			}
			raw, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			if tc.findings != "" {
				var obj map[string]json.RawMessage
				if err := json.Unmarshal(raw, &obj); err != nil {
					t.Fatal(err)
				}
				obj["findings"] = json.RawMessage(tc.findings)
				if raw, err = json.Marshal(obj); err != nil {
					t.Fatal(err)
				}
			}
			_, err = decodeVerdict(record.Envelope{Kind: VerdictRecordKind, Payload: raw})
			if tc.wantErr && err == nil {
				t.Fatalf("%s: decodeVerdict accepted findings %q", tc.name, tc.findings)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("%s: decodeVerdict refused findings %q: %v", tc.name, tc.findings, err)
			}
		})
	}
}
