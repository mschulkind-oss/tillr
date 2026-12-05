package scenario

import (
	"fmt"
	"sort"
)

// AllTargetBackends lists every target backend profile supported by scenario runs.
var AllTargetBackends = []string{
	"native",
	"native-bedrock",
	"pi",
	"claude",
	"agy",
	"muse",
	"mixed",
}

// SeatProfile is the abstract seat-to-tier mapping carried by a scenario bundle.
type SeatProfile struct {
	Tiers map[string]string `json:"tiers"`
}

// BackendSpec matches the backend entry schema in config/tillr/backend-policy.json.
type BackendSpec struct {
	Adapter        string   `json:"adapter"`
	Model          string   `json:"model,omitempty"`
	Effort         string   `json:"effort,omitempty"`
	Account        string   `json:"account,omitempty"`
	Quota          []string `json:"quota,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
}

// PolicyDocument is a compiled backend-policy JSON document ready for tillr drain loop --policy.
type PolicyDocument struct {
	About          string                 `json:"about,omitempty"`
	DefaultBackend string                 `json:"default_backend"`
	Seats          map[string]string      `json:"seats"`
	ReadOnlySeats  []string               `json:"read_only_seats"`
	SeatPurposes   map[string]string      `json:"seat_purposes"`
	Escalate       map[string][]string    `json:"escalate"`
	Backends       map[string]BackendSpec `json:"backends"`
}

var defaultSeatPurposes = map[string]string{
	"design":     "Settle design decisions and specify the intended change.",
	"build":      "Implement the change described by the item or plan.",
	"review":     "Review the candidate against the criteria.",
	"scout":      "Search the tree and report findings without writing.",
	"classify":   "Decide whether delivery is to the repository, a fork, or both without editing either.",
	"plan":       "Read the item and tree and write the piece list.",
	"edit":       "Apply a settled edit named in the plan.",
	"test-write": "Write tests from the criteria.",
	"test-run":   "Run a named check and report its result without fixing it.",
	"docs":       "Write documentation and README changes.",
	"verify":     "Join the pieces and verify the combined result.",
	"tricky":     "Implement a change the ordinary build seat has failed at or that is too intricate for it.",
	"triage":     "Investigate one unsettled alert episode read-only and file, link, or escalate it.",
}

var defaultReadOnlySeats = []string{"scout", "classify", "test-run", "triage"}

// IsValidTargetBackend reports whether target is a supported --backend value.
func IsValidTargetBackend(target string) bool {
	for _, b := range AllTargetBackends {
		if target == b {
			return true
		}
	}
	return false
}

// CompileSeatProfile translates an abstract SeatProfile into a concrete
// PolicyDocument for targetBackend.
func CompileSeatProfile(profile SeatProfile, targetBackend string) (*PolicyDocument, error) {
	if !IsValidTargetBackend(targetBackend) {
		return nil, fmt.Errorf("unknown target backend %q", targetBackend)
	}

	seats := make(map[string]string, len(defaultSeatPurposes))
	backends := make(map[string]BackendSpec)

	allSeatNames := make([]string, 0, len(defaultSeatPurposes))
	for s := range defaultSeatPurposes {
		allSeatNames = append(allSeatNames, s)
	}
	for s := range profile.Tiers {
		if _, ok := defaultSeatPurposes[s]; !ok {
			allSeatNames = append(allSeatNames, s)
		}
	}
	sort.Strings(allSeatNames)

	for _, seat := range allSeatNames {
		tier := profile.Tiers[seat]
		if tier == "" {
			tier = "worker"
		}
		adapterTarget := targetBackend
		if targetBackend == "mixed" {
			adapterTarget = mixedSeatAdapter(seat)
		}
		backendName := fmt.Sprintf("%s-%s", adapterTarget, tier)
		seats[seat] = backendName
		if _, exists := backends[backendName]; !exists {
			backends[backendName] = backendSpecFor(adapterTarget, tier)
		}
	}

	defaultBackend := seats["build"]
	if defaultBackend == "" {
		defaultBackend = targetBackend + "-worker"
		backends[defaultBackend] = backendSpecFor(targetBackend, "worker")
	}

	purposes := make(map[string]string, len(defaultSeatPurposes))
	for k, v := range defaultSeatPurposes {
		purposes[k] = v
	}

	return &PolicyDocument{
		About:          fmt.Sprintf("Compiled scenario policy for target backend %q.", targetBackend),
		DefaultBackend: defaultBackend,
		Seats:          seats,
		ReadOnlySeats:  append([]string(nil), defaultReadOnlySeats...),
		SeatPurposes:   purposes,
		Escalate: map[string][]string{
			"build":  {},
			"triage": {},
		},
		Backends: backends,
	}, nil
}

func mixedSeatAdapter(seat string) string {
	switch seat {
	case "plan":
		return "pi"
	case "build", "edit", "test-write", "docs", "tricky":
		return "native"
	case "verify", "design", "review":
		return "claude"
	case "scout", "classify", "compliance", "test-run", "triage":
		return "agy"
	default:
		return "native"
	}
}

const defaultScenarioBackendTimeoutSeconds = 300

func backendSpecFor(target, tier string) BackendSpec {
	switch target {
	case "native":
		return BackendSpec{
			Adapter:        "run-native",
			Model:          "loopback/fake-" + tier,
			Effort:         "medium",
			TimeoutSeconds: defaultScenarioBackendTimeoutSeconds,
		}
	case "native-bedrock":
		return BackendSpec{
			Adapter:        "run-native",
			Model:          "bedrock/us.anthropic.fake-" + tier + "-v1:0",
			Effort:         "medium",
			TimeoutSeconds: defaultScenarioBackendTimeoutSeconds,
		}
	case "pi":
		return BackendSpec{
			Adapter:        "run-pi",
			Model:          "fake-provider/fake-" + tier,
			Effort:         "medium",
			TimeoutSeconds: defaultScenarioBackendTimeoutSeconds,
		}
	case "claude":
		return BackendSpec{
			Adapter:        "run-claude",
			Model:          "fake-claude-" + tier,
			Effort:         "medium",
			Account:        "subscription",
			Quota:          []string{"tillr-run", "claude-quota"},
			TimeoutSeconds: defaultScenarioBackendTimeoutSeconds,
		}
	case "agy":
		// run-agy refuses --effort, so effort is encoded in the model name and omitted as a key.
		return BackendSpec{
			Adapter:        "run-agy",
			Model:          "fake-agy-" + tier + "-medium",
			TimeoutSeconds: defaultScenarioBackendTimeoutSeconds,
		}
	case "muse":
		return BackendSpec{
			Adapter:        "run-muse",
			Model:          "fake-muse-" + tier,
			Effort:         "medium",
			TimeoutSeconds: defaultScenarioBackendTimeoutSeconds,
		}
	default:
		return BackendSpec{
			Adapter:        "run-native",
			Model:          "loopback/fake-" + tier,
			Effort:         "medium",
			TimeoutSeconds: defaultScenarioBackendTimeoutSeconds,
		}
	}
}
