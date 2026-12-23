package item

import (
	"reflect"
	"testing"
)

func TestParseExternalRef(t *testing.T) {
	ok := map[string]ExternalRef{
		"flapboard:TKT-1":  {Bridge: "flapboard", ID: "TKT-1"},
		"gh-issues:42":     {Bridge: "gh-issues", ID: "42"},
		"flapboard:a:b:c":  {Bridge: "flapboard", ID: "a:b:c"},
		"flapboard:item-x": {Bridge: "flapboard", ID: "item-x"},
	}
	for raw, want := range ok {
		got, err := ParseExternalRef(raw)
		if err != nil || got != want {
			t.Fatalf("ParseExternalRef(%q) = %+v, %v; want %+v", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", "flapboard", ":42", "Flapboard:1", "flap_board:1", "flap board:1", "flapboard:", "flapboard: 1", "flapboard: "} {
		if _, err := ParseExternalRef(raw); err == nil {
			t.Fatalf("ParseExternalRef(%q) accepted a malformed value", raw)
		}
	}
}

func TestParseExternalRefsDedupesInOrder(t *testing.T) {
	got, err := ParseExternalRefs([]string{"flapboard:1", "gh:2", "flapboard:1"})
	if err != nil {
		t.Fatal(err)
	}
	want := []ExternalRef{{Bridge: "flapboard", ID: "1"}, {Bridge: "gh", ID: "2"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v want %+v", got, want)
	}
	if _, err := ParseExternalRefs([]string{"flapboard:1", "bad"}); err == nil {
		t.Fatal("a malformed value in the list must refuse the whole list")
	}
}
