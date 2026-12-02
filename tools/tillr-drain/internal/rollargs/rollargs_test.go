package rollargs

import (
	"reflect"
	"testing"
)

func TestSelectKeepsPolicyProfileAndLaneArguments(t *testing.T) {
	t.Parallel()
	argv := []string{"/bin/tillr-drain", "loop", "--root", "/r", "--policy", "pol.json", "--profile=claude-mix",
		"-lanes", "3", "--gate", "tillr-loop gate", "--lane-root=/lanes", "--check"}
	got := Select(argv, "/home/me")
	want := []string{"--policy=/home/me/pol.json", "--profile=claude-mix", "--lanes=3", "--lane-root=/lanes"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Select = %q, want %q", got, want)
	}
}

func TestSelectOfNothingForwardedIsEmpty(t *testing.T) {
	t.Parallel()
	if got := Select([]string{"x", "loop", "--root", "/r"}, "/"); len(got) != 0 || Encode(got) != "" {
		t.Fatalf("Select = %q, Encode = %q; want none", got, Encode(got))
	}
}
