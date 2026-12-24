package domainpolicy

import (
	_ "embed"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"

	tillrpolicy "github.com/mschulkind-oss/tillr/domainpolicy"
	policyescalation "github.com/mschulkind-oss/tillr/escalation"
	statemapSpec "github.com/mschulkind-oss/tillr/tools/statemap/spec"
)

//go:embed escalation-routing.sm
var embeddedEscalationRouting string

// CompileVerified binds a domain pack to the live drain and seat registries and
// to topology parsed from checked-in .sm files before any store is opened.
func CompileVerified(dir string, loop, seats map[string]bool, options ...tillrpolicy.Option) (*tillrpolicy.EffectivePolicy, error) {
	states, edges, err := discoverStateMachineTopology(dir)
	if err != nil {
		return nil, err
	}

	loopIDs := make([]string, 0, len(loop))
	registered := make([]string, 0, len(loop)+len(seats)+len(policyescalation.OwnerHandlerIDs)+1)
	for id, bound := range loop {
		if !bound {
			return nil, fmt.Errorf("loop handler registry contains missing or nil function for %q", id)
		}
		loopIDs = append(loopIDs, id)
		registered = append(registered, id)
	}
	seatIDs := make([]string, 0, len(seats))
	for id, bound := range seats {
		if !bound {
			return nil, fmt.Errorf("seat handler registry contains missing or nil function for %q", id)
		}
		seatIDs = append(seatIDs, id)
		registered = append(registered, id)
	}
	registered = append(registered, policyescalation.OwnerHandlerIDs...)
	registered = append(registered, policyescalation.WhaleHandlerID)
	sort.Strings(loopIDs)
	sort.Strings(seatIDs)
	sort.Strings(registered)

	compileOptions := []tillrpolicy.Option{
		tillrpolicy.WithLoopHandlers(loopIDs...),
		tillrpolicy.WithSeatHandlers(seatIDs...),
		tillrpolicy.WithHookHandlers(),
		tillrpolicy.WithRegisteredHandlers(registered...),
		tillrpolicy.WithStateMachineTopology(states, edges, map[string]string{
			"worker":   "held",
			"designer": "held",
			"reviewer": "held",
			"whale":    "whale_held",
			"owner":    "owner_wait",
		}),
	}
	compileOptions = append(compileOptions, options...)
	return Compile(dir, compileOptions...)
}

func discoverStateMachineTopology(root string) ([]policyescalation.StateMachineState, []policyescalation.StateMachineEdge, error) {
	statesByName := map[string]policyescalation.StateMachineState{}
	edgesByKey := map[policyescalation.StateMachineEdge]bool{}
	collect := func(machine *statemapSpec.Machine) {
		for _, state := range machine.States {
			info := policyescalation.StateMachineState{
				Name: state.Name, Kind: string(state.Kind), Terminal: state.Terminal,
			}
			if previous, ok := statesByName[state.Name]; ok {
				if previous.Kind == "human_wait" || info.Kind == "human_wait" {
					previous.Kind = "human_wait"
				}
				if previous.Kind != "human_wait" && (previous.Kind == "wait" || info.Kind == "wait") {
					previous.Kind = "wait"
				}
				previous.Terminal = previous.Terminal || info.Terminal
				statesByName[state.Name] = previous
			} else {
				statesByName[state.Name] = info
			}
		}
		for _, transition := range machine.Transitions {
			edgesByKey[policyescalation.StateMachineEdge{From: transition.From, To: transition.To}] = true
		}
	}
	embedded, err := statemapSpec.ParseString("embedded/escalation-routing.sm", embeddedEscalationRouting)
	if err != nil {
		return nil, nil, err
	}
	collect(embedded)
	var files []string
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			name := entry.Name()
			if path != root && (name == ".git" || name == ".tillr" || name == "yolo-packs" || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(entry.Name()) == ".sm" {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("discover statemap topology in %s: %w", filepath.ToSlash(root), err)
	}
	sort.Strings(files)
	for _, path := range files {
		machine, err := statemapSpec.ParseFile(path)
		if err != nil {
			return nil, nil, err
		}
		collect(machine)
	}
	states := make([]policyescalation.StateMachineState, 0, len(statesByName))
	for _, state := range statesByName {
		states = append(states, state)
	}
	sort.Slice(states, func(i, j int) bool { return states[i].Name < states[j].Name })
	edges := make([]policyescalation.StateMachineEdge, 0, len(edgesByKey))
	for edge := range edgesByKey {
		edges = append(edges, edge)
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].From != edges[j].From {
			return edges[i].From < edges[j].From
		}
		return edges[i].To < edges[j].To
	})
	return states, edges, nil
}
