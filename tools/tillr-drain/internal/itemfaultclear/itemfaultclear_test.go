package itemfaultclear

import "testing"

func TestResolvesItemFaultScopesClosedAndDoneToToolingDefects(t *testing.T) {
	for _, tc := range []struct {
		itemID string
		state  string
		want   bool
	}{
		{itemID: "defect-tool", state: "closed", want: true},
		{itemID: "defect-tool", state: "done", want: true},
		{itemID: "defect-tool", state: "landed", want: true},
		{itemID: "defect-tool", state: "resolved-elsewhere", want: true},
		{itemID: "item-request", state: "closed", want: false},
		{itemID: "item-request", state: "done", want: false},
		{itemID: "defect-tool", state: "in-queue", want: false},
	} {
		if got := resolvesItemFault(tc.itemID, tc.state); got != tc.want {
			t.Errorf("resolvesItemFault(%q, %q) = %t, want %t", tc.itemID, tc.state, got, tc.want)
		}
	}
}
