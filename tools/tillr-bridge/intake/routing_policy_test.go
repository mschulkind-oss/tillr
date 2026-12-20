package intake

import (
	"errors"
	"testing"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr/settings"
)

func TestResolveExecutionUsesKindTrustOriginAndMode(t *testing.T) {
	routes := []settings.TicketRoute{
		{Kind: "bug", Trust: "trusted", Origin: "local-agent", DrainModes: []string{"all", "scoped"}, Execution: "immediate"},
		{Kind: "bug", Trust: "trusted", Origin: "local-agent", DrainModes: []string{"only"}, Execution: "roadmap"},
		{Kind: "feature", Trust: "trusted", Origin: "local-agent", DrainModes: []string{"*"}, Execution: "hold"},
	}
	ticket := contract.ExternalTicket{Kind: "bug", Trust: "trusted", Origin: "local-agent"}
	for _, tc := range []struct {
		mode string
		want string
	}{
		{"all", "immediate"},
		{"scoped", "immediate"},
		{"only", "roadmap"},
	} {
		if got, err := ResolveExecution(routes, ticket, tc.mode); err != nil || got != tc.want {
			t.Fatalf("mode %s = %q, %v; want %q", tc.mode, got, err, tc.want)
		}
	}
	feature, err := ResolveExecution(routes, contract.ExternalTicket{Kind: "feature", Trust: "trusted", Origin: "local-agent"}, "all")
	if err != nil || feature != "hold" {
		t.Fatalf("feature = %q, %v; want hold", feature, err)
	}
}

func TestResolveExecutionUsesSpecificityAndPreservesMissingTrust(t *testing.T) {
	routes := []settings.TicketRoute{
		{Kind: "bug", Trust: "*", Origin: "*", DrainModes: []string{"*"}, Execution: "hold"},
		{Kind: "bug", Trust: "trusted", Origin: "local-agent", DrainModes: []string{"all"}, Execution: "immediate"},
	}
	if got, err := ResolveExecution(routes, contract.ExternalTicket{Kind: "bug", Trust: "trusted", Origin: "local-agent"}, "all"); err != nil || got != "immediate" {
		t.Fatalf("specific route = %q, %v", got, err)
	}
	if got, err := ResolveExecution(routes, contract.ExternalTicket{Kind: "bug"}, "all"); err != nil || got != "hold" {
		t.Fatalf("missing metadata was inferred or rejected incorrectly: %q, %v", got, err)
	}
}

func TestResolveExecutionRejectsUnmatchedAndAmbiguousPolicy(t *testing.T) {
	ticket := contract.ExternalTicket{Kind: "bug", Trust: "trusted", Origin: "local-agent"}
	for _, tc := range []struct {
		name   string
		routes []settings.TicketRoute
	}{
		{"unmatched", nil},
		{"ambiguous", []settings.TicketRoute{
			{Kind: "bug", Trust: "*", Origin: "local-agent", DrainModes: []string{"all"}, Execution: "immediate"},
			{Kind: "bug", Trust: "trusted", Origin: "*", DrainModes: []string{"all"}, Execution: "hold"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ResolveExecution(tc.routes, ticket, "all")
			if !errors.Is(err, ErrConfigurationFault) {
				t.Fatalf("error = %v, want configuration fault", err)
			}
		})
	}
}

func TestResolveExecutionNormalizesUnknownKindToUnclassified(t *testing.T) {
	routes := []settings.TicketRoute{{Kind: "unclassified", Trust: "*", Origin: "*", DrainModes: []string{"*"}, Execution: "hold"}}
	for _, kind := range []string{"", "task", "mystery"} {
		got, err := ResolveExecution(routes, contract.ExternalTicket{Kind: kind}, "none")
		if err != nil || got != "hold" {
			t.Fatalf("kind %q = %q, %v", kind, got, err)
		}
	}
}
