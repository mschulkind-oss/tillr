package main

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr/docquestions"
)

func TestWhyQuestionSourceDoesNotRunDefaultExternalCommand(t *testing.T) {
	if _, ok := whyQuestionSource(context.Background(), t.TempDir(), "").(*docquestions.TreeQuestions); !ok {
		t.Fatal("why without --questions-cmd did not select the lazy in-process tree reader")
	}

	source := whyQuestionSource(context.Background(), t.TempDir(), "echo {}")
	vantage, ok := source.(*drain.VantageQuestions)
	if !ok {
		t.Fatalf("explicit --questions-cmd selected %T, want *drain.VantageQuestions", source)
	}
	if len(vantage.Command) != 2 || vantage.Command[0] != "echo" || vantage.Command[1] != "{}" {
		t.Fatalf("explicit question command = %v", vantage.Command)
	}
}
