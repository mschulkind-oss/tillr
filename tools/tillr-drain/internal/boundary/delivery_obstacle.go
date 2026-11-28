package boundary

import (
	"fmt"
	"sort"
	"strings"
)

// DeliveryObstacleCase is what the loop knows when a worker ends with `OBSTACLE: delivery`.
type DeliveryObstacleCase struct {
	// Fork is the one fork name the worker's `FORK:` line gave.
	Fork string
	// Known is the fork catalog (bin/pi-forks.list); nil when the repository declares none.
	Known map[string]bool
	// GeneratedRepair is true for an item the loop filed itself.
	GeneratedRepair bool
	// ForkStaged is true when the run is already staged on a fork checkout.
	ForkStaged bool
	// Recorded is the item's recorded delivery decision.
	Recorded DeliveryDecision
}

// ForkNames lists the catalog's fork names in order.
func ForkNames(known map[string]bool) []string {
	names := make([]string, 0, len(known))
	for name := range known {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Problem answers why the delivery obstacle does not apply, or "" when the item restages
// onto the named fork.
func (c DeliveryObstacleCase) Problem() string {
	switch {
	case c.GeneratedRepair:
		return "this item is a loop-generated repair item, so `delivery` does not apply to it: its target is fixed."
	case len(c.Known) == 0:
		return "this repository declares no forks (it has no bin/pi-forks.list), so `delivery` does not apply."
	case !c.Known[c.Fork]:
		return fmt.Sprintf("%q is not a fork in bin/pi-forks.list; the valid fork names are: %s.", c.Fork, strings.Join(ForkNames(c.Known), ", "))
	case c.ForkStaged:
		return fmt.Sprintf("this run is already staged on a fork checkout (.forks/%s), so `delivery` does not apply: do the fork work here.", c.Fork)
	case c.Recorded.ForkLanded != "":
		return fmt.Sprintf("the fork piece for %s already landed, so `delivery` does not apply: the repository piece is this run's work.", c.Recorded.Fork)
	}
	return ""
}

// Decision is the delivery decision a valid obstacle records: a fork piece alone when the
// repository run left nothing, and both pieces (fork first) when its work was preserved.
func (c DeliveryObstacleCase) Decision(preserved bool) DeliveryDecision {
	if preserved {
		return DeliveryDecision{Kind: "both", Fork: c.Fork}
	}
	return DeliveryDecision{Kind: "fork", Fork: c.Fork}
}
