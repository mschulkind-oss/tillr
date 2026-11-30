package trials

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/graphstore"
)

// The harness runs its writers, workload workers and readers as separate processes of
// one binary, chosen by environment, so a test binary and tillr-store both serve as
// the executable.
const (
	roleEnv = "TILLR_TRIALS_ROLE"
	cfgEnv  = "TILLR_TRIALS_CFG"
)

// RoleConfig is the whole configuration of a role process, passed as JSON.
type RoleConfig struct {
	Role      string        `json:"role"`
	Dir       string        `json:"dir"`
	Structure string        `json:"structure"`
	Idle      time.Duration `json:"idle,omitempty"`
	BootID    string        `json:"boot_id,omitempty"`
	Fault     string        `json:"fault,omitempty"`

	Mode   string `json:"mode,omitempty"`
	Prefix string `json:"prefix,omitempty"`
	Ops    int    `json:"ops,omitempty"`
	Ack    string `json:"ack,omitempty"`
	Seed   int64  `json:"seed,omitempty"`
	Since  int64  `json:"since,omitempty"`
	Item   string `json:"item,omitempty"`
	Exe    string `json:"exe,omitempty"`
}

// WorkerStats is what a workload worker prints when it finishes.
type WorkerStats struct {
	Writes      int           `json:"writes"`
	Reads       int           `json:"reads"`
	Refusals    int           `json:"refusals"`
	Wins        int           `json:"wins"`
	Errors      int           `json:"errors"`
	LockErrors  int           `json:"lock_errors"`
	FirstErrors []string      `json:"first_errors,omitempty"`
	Elapsed     time.Duration `json:"elapsed_ns"`
}

// MaybeRole runs the role this process was started for, if any, and returns its exit
// code and true. main and TestMain call it first and exit with the code, so the exit
// stays where the program flushes its trace.
func MaybeRole() (int, bool) {
	role := os.Getenv(roleEnv)
	if role == "" {
		return 0, false
	}
	var cfg RoleConfig
	if err := json.Unmarshal([]byte(os.Getenv(cfgEnv)), &cfg); err != nil {
		fmt.Fprintln(os.Stderr, "trials role:", err)
		return 2, true
	}
	return runRole(cfg), true
}

func runRole(cfg RoleConfig) int {
	ctx := context.Background()
	switch cfg.Role {
	case "writer":
		wc := WriterConfig{Dir: cfg.Dir, Kind: cfg.Structure, Idle: cfg.Idle, BootID: cfg.BootID}
		wc.Fault = faultFor(cfg.Fault)
		wc.Ready = func(r Recovery) {
			b, _ := json.Marshal(r)
			fmt.Println("RECOVERY", string(b))
		}
		err := RunWriter(ctx, wc)
		if err != nil && err != ErrNotWriter {
			fmt.Fprintln(os.Stderr, "writer:", err)
			return 1
		}
		return 0
	case "worker":
		st, done, err := OpenStructure(ctx, cfg)
		if err != nil {
			// An open the structure refuses is a measurement, not a crash of the harness.
			c := &counter{}
			c.fail(err)
			_ = json.NewEncoder(os.Stdout).Encode(c.stats)
			return 0
		}
		defer done()
		stats := runWorker(ctx, st, cfg)
		_ = json.NewEncoder(os.Stdout).Encode(stats)
		return 0
	case "reader":
		return runReader(ctx, cfg)
	}
	fmt.Fprintln(os.Stderr, "unknown role", cfg.Role)
	return 2
}

// faultFor is the fault a writer role injects at the check, inside the write critical
// section. "spin-check" burns CPU there; "block-write" parks there.
func faultFor(name string) func(op, requestID string) {
	switch name {
	case "spin-check":
		return func(_, id string) {
			if strings.HasPrefix(id, "spin") {
				for {
				}
			}
		}
	case "block-write":
		return func(_, id string) {
			if strings.HasPrefix(id, "block") {
				select {}
			}
		}
	}
	return nil
}

// OpenStructure opens structure cfg.Structure at cfg.Dir for this process: A opens
// the SQLite file directly; B and L return a Client of the writer, which is started if
// none runs. done releases what was opened.
func OpenStructure(ctx context.Context, cfg RoleConfig) (graphstore.Store, func(), error) {
	switch cfg.Structure {
	case StructA:
		if err := os.MkdirAll(cfg.Dir, 0o755); err != nil {
			return nil, nil, err
		}
		s, err := graphstore.OpenSQLite(ctx, filepath.Join(cfg.Dir, "graph.db"), Policy())
		if err != nil {
			return nil, nil, err
		}
		return s, func() { _ = s.Close() }, nil
	case StructB, StructL:
		if err := os.MkdirAll(cfg.Dir, 0o755); err != nil {
			return nil, nil, err
		}
		return NewClient(ClientConfig{Dir: cfg.Dir, Kind: cfg.Structure, Exe: cfg.Exe, Idle: cfg.Idle, BootID: cfg.BootID}), func() {}, nil
	}
	return nil, nil, fmt.Errorf("unknown structure %q", cfg.Structure)
}

// RunRole starts a role process of exe and waits for it, returning its standard
// output.
func RunRole(ctx context.Context, exe string, cfg RoleConfig) ([]byte, error) {
	cmd, err := roleCommand(ctx, exe, cfg)
	if err != nil {
		return nil, err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w: %s", cfg.Role, cfg.Mode, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// StartRole starts a role process and returns it without waiting.
func StartRole(exe string, cfg RoleConfig) (*exec.Cmd, *strings.Builder, error) {
	cmd, err := roleCommand(context.Background(), exe, cfg)
	if err != nil {
		return nil, nil, err
	}
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	return cmd, &out, nil
}

func nodeSet(n int) []graphstore.Node {
	nodes := make([]graphstore.Node, n)
	for i := range nodes {
		nodes[i] = graphstore.Node{ID: graphstore.NodeID(fmt.Sprintf("n%d", i+1)), Kind: graphstore.KindWork, Seat: "build", Write: true}
	}
	return nodes
}

type acker struct{ f *os.File }

func newAcker(path string) (*acker, error) {
	if path == "" {
		return &acker{}, nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	return &acker{f: f}, err
}

// ack records one acknowledged write with a single write call after the answer.
func (a *acker) ack(line string) {
	if a.f != nil {
		_, _ = a.f.WriteString(line + "\n")
	}
}

type counter struct {
	stats WorkerStats
}

func (c *counter) fail(err error) {
	c.stats.Errors++
	msg := err.Error()
	low := strings.ToLower(msg)
	if strings.Contains(low, "locked") || strings.Contains(low, "busy") {
		c.stats.LockErrors++
	}
	if len(c.stats.FirstErrors) < 3 {
		c.stats.FirstErrors = append(c.stats.FirstErrors, msg)
	}
}

func (c *counter) wrote(ack *acker, id string) func(graphstore.Result, error) (graphstore.Result, bool) {
	return func(res graphstore.Result, err error) (graphstore.Result, bool) {
		if err != nil {
			c.fail(err)
			return res, false
		}
		c.stats.Writes++
		if !res.Applied {
			c.stats.Refusals++
			return res, false
		}
		ack.ack("w " + id)
		return res, true
	}
}

func runWorker(ctx context.Context, st graphstore.Store, cfg RoleConfig) WorkerStats {
	start := time.Now()
	ack, err := newAcker(cfg.Ack)
	c := &counter{}
	if err != nil {
		c.fail(err)
		return c.stats
	}
	switch cfg.Mode {
	case "burst", "kill":
		c.itemLoop(ctx, st, cfg, ack)
	case "race":
		c.claimLoop(ctx, st, cfg, ack)
	}
	c.stats.Elapsed = time.Since(start)
	return c.stats
}

// itemLoop is the burst workload and the kill workload: each iteration files an item,
// plans four nodes, runs one of them and reads back, as the loop does in miniature.
// Ops is the number of items; zero runs until killed.
func (c *counter) itemLoop(ctx context.Context, st graphstore.Store, cfg RoleConfig, ack *acker) {
	for i := 0; cfg.Ops == 0 || i < cfg.Ops; i++ {
		item := fmt.Sprintf("%s-%d", cfg.Prefix, i)
		id := func(step string) string { return item + "/" + step }
		r, ok := c.wrote(ack, id("create"))(st.CreateItem(ctx, graphstore.CreateItemRequest{RequestID: id("create"), ItemID: item, Definition: graphstore.Definition{Title: item}}))
		if !ok {
			continue
		}
		r, ok = c.wrote(ack, id("plan"))(st.Transform(ctx, graphstore.TransformRequest{RequestID: id("plan"), ItemID: item, Base: r.Revision, Rule: "r", Add: nodeSet(4)}))
		if !ok {
			continue
		}
		r, ok = c.wrote(ack, id("claim"))(st.Claim(ctx, graphstore.ClaimRequest{RequestID: id("claim"), ItemID: item, NodeID: "n1", Base: r.Revision, By: cfg.Prefix}))
		if !ok {
			continue
		}
		c.wrote(ack, id("note"))(st.Note(ctx, graphstore.NoteRequest{RequestID: id("note"), ItemID: item, NodeID: "n1", Note: graphstore.NoteRecord{Kind: graphstore.NoteProgress, Text: "p"}}))
		c.wrote(ack, id("end"))(st.End(ctx, graphstore.EndRequest{RequestID: id("end"), ItemID: item, NodeID: "n1", Ending: graphstore.Ending{Cause: "submitted"}}))
		if _, err := st.ReadItem(ctx, item, 0); err != nil {
			c.fail(err)
		}
		c.stats.Reads++
		if _, err := st.ListReadyNodes(ctx, 5); err != nil {
			c.fail(err)
		}
		c.stats.Reads++
		if h, err := st.Head(ctx); err != nil {
			c.fail(err)
		} else if _, err := st.EventsSince(ctx, h-3, 0); err != nil {
			c.fail(err)
		}
		c.stats.Reads++
	}
}

func (c *counter) claimLoop(ctx context.Context, st graphstore.Store, cfg RoleConfig, ack *acker) {
	rng := rand.New(rand.NewSource(cfg.Seed))
	for n := 0; ; n++ {
		ready, err := st.ListReadyNodes(ctx, 50)
		if err != nil {
			c.fail(err)
			if c.stats.Errors > 1000 {
				return
			}
			continue
		}
		c.stats.Reads++
		if len(ready) == 0 {
			return
		}
		pick := ready[rng.Intn(len(ready))]
		reqID := fmt.Sprintf("claim-%s-%d", cfg.Prefix, n)
		res, err := st.Claim(ctx, graphstore.ClaimRequest{RequestID: reqID, ItemID: pick.ItemID, NodeID: pick.NodeID, Base: pick.Revision, By: cfg.Prefix})
		if err != nil {
			c.fail(err)
			continue
		}
		c.stats.Writes++
		if res.Applied {
			c.stats.Wins++
			ack.ack(fmt.Sprintf("claim %s %s %s", pick.ItemID, pick.NodeID, cfg.Prefix))
		} else {
			c.stats.Refusals++
		}
	}
}

// ReaderOutput is what a reader process prints.
type ReaderOutput struct {
	Events []graphstore.Event `json:"events,omitempty"`
	Gap    bool               `json:"stopped_at_gap,omitempty"`
	Head   int64              `json:"head"`
	Item   []graphstore.Event `json:"item,omitempty"`
	Rev    int64              `json:"revision,omitempty"`
}

// runReader is the out-of-process Go CLI reader of Trial 4: it prints JSON for the
// events since a cursor, or for one item, and exits. For L it reads the log files
// directly, with no writer and no lock.
func runReader(ctx context.Context, cfg RoleConfig) int {
	var out ReaderOutput
	switch {
	case cfg.Structure == StructL && cfg.Mode == "events":
		evs, gap, err := ReadEventsDir(cfg.Dir, cfg.Since)
		if err != nil {
			fmt.Fprintln(os.Stderr, "reader:", err)
			return 1
		}
		out.Events, out.Gap = evs, gap
		out.Head = cfg.Since
		if n := len(evs); n > 0 {
			out.Head = evs[n-1].Seq
		}
	case cfg.Structure == StructL && cfg.Mode == "item":
		evs, err := ReadItemLog(cfg.Dir, cfg.Item)
		if err != nil {
			fmt.Fprintln(os.Stderr, "reader:", err)
			return 1
		}
		out.Item = evs
		if n := len(evs); n > 0 {
			out.Rev = evs[n-1].Revision
		}
	default:
		st, done, err := OpenStructure(ctx, cfg)
		if err != nil {
			fmt.Fprintln(os.Stderr, "reader:", err)
			return 1
		}
		defer done()
		switch cfg.Mode {
		case "events":
			evs, err := st.EventsSince(ctx, cfg.Since, 0)
			if err != nil {
				fmt.Fprintln(os.Stderr, "reader:", err)
				return 1
			}
			out.Events, out.Head = evs, cfg.Since
			if n := len(evs); n > 0 {
				out.Head = evs[n-1].Seq
			}
		case "item":
			v, err := st.ReadItem(ctx, cfg.Item, 0)
			if err != nil {
				fmt.Fprintln(os.Stderr, "reader:", err)
				return 1
			}
			out.Rev = v.Revision
		}
	}
	_ = json.NewEncoder(os.Stdout).Encode(out)
	return 0
}
