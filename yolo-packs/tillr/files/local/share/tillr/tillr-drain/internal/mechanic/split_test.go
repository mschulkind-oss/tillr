package mechanic

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func fakeFile(ids map[string]string, err error) FileFunc {
	return func(context.Context, io.Reader) (map[string]string, error) { return ids, err }
}

func statementWithParts(n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = fmt.Sprintf(`{"label":"p%d"}`, i)
	}
	return `{"parts":[` + strings.Join(parts, ",") + `]}`
}

func TestSplitDirectRecordsOkAndRefusedActions(t *testing.T) {
	dir := t.TempDir()
	sp := openTestStore(t, dir)
	ctx := context.Background()
	opts := SplitOptions{StorePath: sp, ItemID: "fixer-main-abc", MechanicRunID: "run-m1"}

	ids, err := SplitDirect(ctx, opts, strings.NewReader(statementWithParts(2)), fakeFile(map[string]string{"a": "item-1", "b": "item-2"}, nil))
	if err != nil || len(ids) != 2 {
		t.Fatalf("SplitDirect = %v, %v", ids, err)
	}
	if _, err := SplitDirect(ctx, opts, strings.NewReader(statementWithParts(SplitPartLimit+1)), fakeFile(nil, nil)); err == nil {
		t.Fatal("13 parts were accepted")
	}
	user := opts
	user.ItemID = "item-owner-words"
	if _, err := SplitDirect(ctx, user, strings.NewReader(statementWithParts(2)), fakeFile(nil, nil)); err == nil {
		t.Fatal("a worded user item was split directly")
	}
	got := readMechanicActionPayloads(t, sp)
	if len(got) != 3 {
		t.Fatalf("recorded %d actions, want 3: %v", len(got), got)
	}
	want := []string{OutcomeOK, OutcomeRefused, OutcomeRefused}
	for i, p := range got {
		if p["ability"] != AbilitySplitItem || p["outcome"] != want[i] {
			t.Fatalf("action %d = %v, want split-item/%s", i, p, want[i])
		}
	}
}

func TestSplitDirectRecordsRefusalFromFileSplit(t *testing.T) {
	sp := openTestStore(t, t.TempDir())
	opts := SplitOptions{StorePath: sp, ItemID: "defect-x", MechanicRunID: "run-m1"}
	rej := item.Rejectionf("split-parent", "defect-x", "parent has no saved request words")
	if _, err := SplitDirect(context.Background(), opts, strings.NewReader(statementWithParts(2)), fakeFile(nil, rej)); err == nil {
		t.Fatal("rejection was swallowed")
	}
	got := readMechanicActionPayloads(t, sp)
	if len(got) != 1 || got[0]["outcome"] != OutcomeRefused || !strings.Contains(got[0]["reason"].(string), "no saved request words") {
		t.Fatalf("actions = %v", got)
	}
}

func TestSplitCallPinsDonorAndFilesPendingCall(t *testing.T) {
	root := t.TempDir()
	sp := openTestStore(t, root)
	ctx := context.Background()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "x"}} {
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	s, err := store.Open(ctx, sp, false)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{Words: []byte("Fix both"), Title: "Parent", Destination: item.Destination{To: "last"}, At: time.Now().UTC()})
		id = env.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	opts := SplitOptions{Root: root, StorePath: sp, ItemID: id, MechanicRunID: "run-m1"}
	call, err := SplitCall(ctx, opts, strings.NewReader(`{"causes":{"nil map":"a","bad flag":"b"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if call.Caller != item.SplitCallerMechanic || call.Status != item.SplitCallStatusPending || call.DonorSHA == "" || call.DonorRef != "refs/tillr/runs/run-m1" {
		t.Fatalf("call = %+v", call)
	}
	if out, err := exec.Command("git", "-C", root, "rev-parse", "refs/tillr/runs/run-m1").Output(); err != nil || strings.TrimSpace(string(out)) != call.DonorSHA {
		t.Fatalf("donor pin = %q, %v", out, err)
	}
	got := readMechanicActionPayloads(t, sp)
	if len(got) != 1 || got[0]["outcome"] != OutcomeOK || got[0]["proposal"] == nil {
		t.Fatalf("actions = %v", got)
	}
	if _, err := SplitCall(ctx, opts, strings.NewReader(`{"causes":{"only":"a"}}`)); err == nil {
		t.Fatal("a one-part proposal was accepted")
	}
	opts.ItemID = "defect-y"
	if _, err := SplitCall(ctx, opts, strings.NewReader(`{"causes":{"x":"a","y":"b"}}`)); err == nil {
		t.Fatal("a generated item took a split call")
	}
}
