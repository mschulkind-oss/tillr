package boundary

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// classifyWithTopics writes one classify delivery output naming the given topics and runs it
// through ClassifyDeliveryAnswer, the parser the drain applies to a plan-seat answer.
func classifyWithTopics(t *testing.T, topics ...string) (*DeliveryDecision, error) {
	t.Helper()
	dir := t.TempDir()
	out := filepath.Join(dir, "delivery.json")
	body := `{"kind": "repo", "write_paths": ["tools/tillr-drain/drain/example.go"], "topics": [`
	for i, topic := range topics {
		if i > 0 {
			body += ", "
		}
		body += `"` + topic + `"`
	}
	body += `]}`
	if err := os.WriteFile(out, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	artifacts := []DeliveryArtifact{{Name: DeliveryOutput, Type: "json", Location: out}}
	return ClassifyDeliveryAnswer(dir, artifacts, false, false)
}

// A spaced topic is normalized to a plain tag, so one malformed topic does not discard the plan.
func TestClassifyDeliveryNormalizesSpacedTopic(t *testing.T) {
	d, err := classifyWithTopics(t, "settle-failed holds", "planner")
	if err != nil {
		t.Fatalf("spaced topic refused the whole plan: %v", err)
	}
	want := []string{"planner", "settle-failed-holds"}
	if !slices.Equal(d.Topics, want) {
		t.Fatalf("topics = %q, want %q", d.Topics, want)
	}
	if d.Kind != "repo" || len(d.WritePaths) != 1 {
		t.Fatalf("delivery lost its target: kind=%q write_paths=%q", d.Kind, d.WritePaths)
	}
}

// A topic that cannot be normalized is still refused as a plan-output parse error, never dropped.
func TestClassifyDeliveryRefusesUnnormalizableTopic(t *testing.T) {
	_, err := classifyWithTopics(t, "!!")
	var parseErr DeliveryParseError
	if !errors.As(err, &parseErr) {
		t.Fatalf("err = %v, want a DeliveryParseError so the plan is re-requested", err)
	}
}
