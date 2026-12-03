package vantage

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestReviewAdapterMethodsAndBehavior(t *testing.T) {
	// ReviewAdapter exposes only DeliverReplies and QuestionLink.
	rt := reflect.TypeOf(ReviewAdapter{})
	if rt.NumMethod() != 2 {
		t.Fatalf("ReviewAdapter method count = %d, want 2", rt.NumMethod())
	}
	for _, name := range []string{"DeliverReplies", "QuestionLink"} {
		if _, ok := rt.MethodByName(name); !ok {
			t.Fatalf("ReviewAdapter missing method %s", name)
		}
	}

	root := t.TempDir()
	adapter := ReviewAdapter{BaseURL: "http://127.0.0.1:1/"}
	body := `{"id":"c1","round":0,"summary":"updated"}` + "\n"
	if err := adapter.DeliverReplies(root, "item-comments-example-1", body); err != nil {
		t.Fatalf("DeliverReplies: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(root, ".vantage", "inbox", "item-comments-example-1.jsonl"))
	if err != nil {
		t.Fatalf("read inbox file: %v", err)
	}
	if string(got) != body {
		t.Fatalf("inbox body = %q, want %q", string(got), body)
	}
	// No leftover temp files.
	entries, err := os.ReadDir(filepath.Join(root, ".vantage", "inbox"))
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "item-comments-example-1.jsonl" {
		t.Fatalf("unexpected inbox entries: %+v", entries)
	}

	// QuestionLink formats URLs without contacting BaseURL.
	if got := adapter.QuestionLink("/docs/design/example.md", ""); got != "http://127.0.0.1:1/#/docs/design/example.md" {
		t.Fatalf("QuestionLink(doc) = %q", got)
	}
	if got := adapter.QuestionLink("docs/design/example.md", "OQ-1"); got != "http://127.0.0.1:1/#/docs/design/example.md#OQ-1" {
		t.Fatalf("QuestionLink(doc, q) = %q", got)
	}
	if got := (ReviewAdapter{}).QuestionLink("docs/design/example.md", "OQ-1"); got != "" {
		t.Fatalf("QuestionLink(empty base) = %q, want empty", got)
	}
}
