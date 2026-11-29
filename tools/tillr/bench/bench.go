// Package bench shortlists finished drain runs and freezes them as task records, the
// first two steps of replaying recorded tasks against other models
// (docs/design/model-benchmarks-from-drain-records.md). Both steps only read the source
// repository: the store is opened read-only and nothing is written under the repository.
package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Finish is the run.finish payload fields the shortlist reads.
type finishPayload struct {
	RunID        string `json:"run_id"`
	ItemID       string `json:"item_id"`
	LaneID       string `json:"lane_id"`
	Backend      string `json:"backend"`
	Route        string `json:"route"`
	Harness      string `json:"harness"`
	Seat         string `json:"seat"`
	ExitCode     *int   `json:"exit_code"`
	SpendStatus  string `json:"spend_status"`
	ExtensionSet string `json:"extension_set"`
	Usage        *usage `json:"usage"`
}

type usage struct {
	Tokens  *int64   `json:"tokens"`
	CostUSD *float64 `json:"cost_usd"`
}

func (u *usage) recorded() bool { return u != nil && (u.Tokens != nil || u.CostUSD != nil) }

// verdictPayload is the gate.verdict fields a task record keeps. The file is a record
// envelope in the loop directory; a bare payload is accepted too.
type verdictPayload struct {
	RegistryDigest string `json:"registry_digest"`
	BaseSHA        string `json:"base_sha"`
	TreeSHA        string `json:"tree_sha"`
	Result         string `json:"result"`
}

func parseVerdict(raw []byte) (verdictPayload, error) {
	var probe struct {
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return verdictPayload{}, err
	}
	if len(probe.Payload) > 0 {
		raw = probe.Payload
	}
	var v verdictPayload
	if err := json.Unmarshal(raw, &v); err != nil {
		return verdictPayload{}, err
	}
	return v, nil
}

// requestFile is the run request's fields that name the arm.
type requestFile struct {
	Seat    string   `json:"seat"`
	Backend string   `json:"backend"`
	Command []string `json:"command"`
}

func (r requestFile) adapter() string {
	if len(r.Command) == 0 {
		return ""
	}
	return filepath.Base(r.Command[0])
}

func (r requestFile) flag(name string) string {
	for i, a := range r.Command {
		if a == name && i+1 < len(r.Command) {
			return r.Command[i+1]
		}
	}
	return ""
}

// paths of the source repository's records.
type paths struct{ root string }

func (p paths) store() string          { return filepath.Join(p.root, ".tillr", "state.db") }
func (p paths) loop(run string) string { return filepath.Join(p.root, ".tillr", "loop", run) }
func (p paths) lane(lane string) string {
	return filepath.Join(p.root, ".tillr", "lanes", lane)
}
func (p paths) request(run string) string {
	return filepath.Join(p.root, ".tillr", "lanes", ".requests", run+".request.json")
}

// gitEnv is the environment for a Git command: the caller's, minus the variables that
// would point Git at some other repository.
func gitEnv(extra ...string) []string {
	drop := map[string]bool{
		"GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_INDEX_FILE": true, "GIT_OBJECT_DIRECTORY": true,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES": true, "GIT_COMMON_DIR": true, "GIT_NAMESPACE": true,
	}
	var env []string
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); !drop[k] {
			env = append(env, kv)
		}
	}
	return append(env, extra...)
}

func git(ctx context.Context, dir string, env []string, stdin []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = gitEnv(env...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return out.Bytes(), nil
}

// commitResolves reports whether sha names a commit in the repository at root.
func commitResolves(ctx context.Context, root, sha string) bool {
	if sha == "" {
		return false
	}
	_, err := git(ctx, root, nil, nil, "cat-file", "-e", sha+"^{commit}")
	return err == nil
}
