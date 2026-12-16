package escalation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mschulkind-oss/tillr/subprocenv"
	"io"
	"os/exec"
	"slices"
	"strings"
)

// HookDescribeArg is the argument a pack hook receives to advertise its hook:*
// handler IDs as JSON: {"handlers": ["hook:<name>", ...]}.
const HookDescribeArg = "describe"

// HookRunArg is the argument that precedes a hook:* handler ID when the loop
// runs a hook mover: <hook-argv> run <handler-id>.
const HookRunArg = "run"

// hookPrefix is the required prefix of every hook handler ID.
const hookPrefix = "hook:"

// hookDescription is the JSON a hook prints for `<hook-argv> describe`.
type hookDescription struct {
	Handlers []string `json:"handlers"`
}

// DescribeHook runs `<argv> describe` and returns the hook:* handler IDs the hook
// advertises. argv runs directly, never through a shell. A hook that fails, prints
// output that is not the describe JSON, or advertises an ID without the hook:
// prefix is an error.
func DescribeHook(ctx context.Context, argv []string) (map[string]bool, error) {
	out, err := runHookArgv(ctx, argv, HookDescribeArg)
	if err != nil {
		return nil, fmt.Errorf("hook describe %v: %w", argv, err)
	}
	var desc hookDescription
	decoder := json.NewDecoder(bytes.NewReader(out))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&desc); err != nil {
		return nil, fmt.Errorf("hook describe %v: output is not the describe JSON: %w", argv, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("hook describe %v: output has data after the describe JSON", argv)
	}
	if desc.Handlers == nil {
		return nil, fmt.Errorf("hook describe %v: output lacks a handlers list", argv)
	}
	advertised := map[string]bool{}
	for _, id := range desc.Handlers {
		if !strings.HasPrefix(id, hookPrefix) || len(id) <= len(hookPrefix) {
			return nil, fmt.Errorf("hook describe %v: handler %q lacks the %s prefix", argv, id, hookPrefix)
		}
		advertised[id] = true
	}
	return advertised, nil
}

// RunHook runs the hook:* mover handlerID through `<argv> run <handlerID>`. It
// first confirms through DescribeHook that the hook advertises handlerID, so an
// unadvertised ID never executes. The hook's own failure is returned as is.
func RunHook(ctx context.Context, argv []string, handlerID string) error {
	advertised, err := DescribeHook(ctx, argv)
	if err != nil {
		return err
	}
	if !advertised[handlerID] {
		return fmt.Errorf("hook %v does not advertise handler %q", argv, handlerID)
	}
	if _, err := runHookArgv(ctx, argv, HookRunArg, handlerID); err != nil {
		return fmt.Errorf("hook run %v %s: %w", argv, handlerID, err)
	}
	return nil
}

// runHookArgv runs argv followed by args directly and returns its stdout. Stderr is
// folded into the error so a failing hook explains itself.
func runHookArgv(ctx context.Context, argv []string, args ...string) ([]byte, error) {
	if len(argv) == 0 || argv[0] == "" {
		return nil, errors.New("hook argv is empty")
	}
	cmd := exec.CommandContext(ctx, argv[0], slices.Concat(argv[1:], args)...)
	subprocenv.WorkerIsolated(nil).Apply(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}
