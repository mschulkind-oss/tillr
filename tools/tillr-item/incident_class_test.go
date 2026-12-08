package main_test

import "testing"

func TestIncidentClassRecordedOnItemAddWhenSupplied(t *testing.T) {
	path, _ := placeFixture(t)
	root := scratch(t, "incident-class-root")

	if code, out := requestRun(t, "First incident.\n", "--store", path, "--root", root, "--title", "Incident 1", "--filed-by", "operator", "--incident-class", "slot-starvation", "--now", "2026-12-05T10:00:00Z"); code != 0 {
		t.Fatalf("first request: %d: %s", code, out)
	}
	if code, out := requestRun(t, "Plain item without incident class.\n", "--store", path, "--root", root, "--title", "Plain item", "--filed-by", "operator", "--now", "2026-12-05T10:01:00Z"); code != 0 {
		t.Fatalf("plain request: %d: %s", code, out)
	}

	adds := eventPayloads(t, path, "item.add")
	if len(adds) != 2 {
		t.Fatalf("want 2 item.add events, got %d: %v", len(adds), adds)
	}
	if got := adds[0]["incident_class"]; got != "slot-starvation" {
		t.Fatalf("first item.add incident_class = %v, want %q", got, "slot-starvation")
	}
	if _, has := adds[1]["incident_class"]; has {
		t.Fatalf("second item.add unexpectedly has incident_class: %v", adds[1])
	}
}
