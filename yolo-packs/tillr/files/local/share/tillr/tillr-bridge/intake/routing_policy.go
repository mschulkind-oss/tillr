package intake

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr/settings"
)

// ErrConfigurationFault classifies an execution route that is missing or ambiguous.
var ErrConfigurationFault = errors.New("configuration-fault")

// ResolveRoute applies the repository policy to a ticket and active drain mode.
// Exact tokens beat wildcard tokens; an exact tie is a configuration fault.
func ResolveRoute(routes []settings.TicketRoute, ticket contract.ExternalTicket, drainMode string) (settings.TicketRoute, error) {
	kind := strings.TrimSpace(ticket.Kind)
	switch kind {
	case "bug", "feature", "question", "unclassified":
	default:
		kind = "unclassified"
	}
	var best settings.TicketRoute
	bestScore := -1
	ambiguous := false
	for _, route := range routes {
		if !routeTokenMatches(route.Kind, kind) ||
			!routeTokenMatches(route.Trust, ticket.Trust) ||
			!routeTokenMatches(route.Origin, ticket.Origin) ||
			!routeModeMatches(route.DrainModes, drainMode) {
			continue
		}
		score := routeSpecificity(route)
		if score > bestScore {
			best = route
			bestScore = score
			ambiguous = false
		} else if score == bestScore {
			ambiguous = true
		}
	}
	if bestScore < 0 {
		return settings.TicketRoute{}, fmt.Errorf("%w: no ticket route matches kind=%q trust=%q origin=%q drain_mode=%q", ErrConfigurationFault, kind, ticket.Trust, ticket.Origin, drainMode)
	}
	if ambiguous {
		return settings.TicketRoute{}, fmt.Errorf("%w: ambiguous ticket routes match kind=%q trust=%q origin=%q drain_mode=%q", ErrConfigurationFault, kind, ticket.Trust, ticket.Origin, drainMode)
	}
	return best, nil
}

// ResolveExecution returns only the authorized execution value.
func ResolveExecution(routes []settings.TicketRoute, ticket contract.ExternalTicket, drainMode string) (string, error) {
	route, err := ResolveRoute(routes, ticket, drainMode)
	if err != nil {
		return "", err
	}
	return route.Execution, nil
}

func routeTokenMatches(policy, actual string) bool {
	return policy == "*" || policy == actual
}

func routeModeMatches(modes []string, actual string) bool {
	return slices.Contains(modes, "*") || slices.Contains(modes, actual)
}

func routeSpecificity(route settings.TicketRoute) int {
	score := 0
	for _, token := range []string{route.Kind, route.Trust, route.Origin} {
		if token != "*" {
			score++
		}
	}
	if !slices.Contains(route.DrainModes, "*") {
		score++
	}
	return score
}
