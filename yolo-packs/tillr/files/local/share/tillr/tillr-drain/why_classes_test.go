package main

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/drain"
)

// The classes line groups each displayed row's reason under its class, in holdrules.Classes
// order, with reasons sorted and unique.
func TestWhyClassesLineGroupsReasonsByClass(t *testing.T) {
	rows := []drain.WhyRow{
		{Class: "waits on work", Reason: "conflict-whale"},
		{Class: "needs you", Reason: "conflict-owner"},
		{Class: "waits on work", Reason: "conflict-design"},
		{Class: "waits on work", Reason: "conflict-whale"},
		{Class: "ready", Reason: "ready"},
		{Class: "done", Reason: "done"},
		{Class: "custom", Reason: "custom-reason"},
	}
	want := "classes: needs you [conflict-owner]; waits on work [conflict-design, conflict-whale]; ready [ready]; custom [custom-reason]; done [done]"
	if got := whyClassesLine(rows); got != want {
		t.Fatalf("classes line = %q, want %q", got, want)
	}
}

// The help text states the many-to-one reason-to-class mapping and the classes line.
func TestWhyHelpDocumentsManyToOneMapping(t *testing.T) {
	fs := newFlagSet("why")
	var out strings.Builder
	fs.SetOutput(&out)
	whyUsage(fs)
	text := out.String()
	for _, want := range []string{"many-to-one", "conflict-owner is 'needs you'", "conflict-whale is 'waits on work'", "classes line"} {
		if !strings.Contains(text, want) {
			t.Fatalf("help missing %q:\n%s", want, text)
		}
	}
}
