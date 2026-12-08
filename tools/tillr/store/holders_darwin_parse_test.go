package store

import (
	"reflect"
	"testing"
)

func TestParseLsofHolders(t *testing.T) {
	raw := []byte("p420\nf3\np100\np420\np99\np0\np-5\npabc\np\n")
	got := parseLsofHolders(raw, 100)
	want := []int{99, 420}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseLsofHolders = %v, want %v", got, want)
	}
	if got := parseLsofHolders(nil, 100); len(got) != 0 {
		t.Fatalf("parseLsofHolders(nil) = %v, want empty", got)
	}
}
