package trials

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/graphstore"
)

// Policy is the policy every trial store runs under.
func Policy() graphstore.Policy {
	return graphstore.NewPolicy([]string{"build", "design"}, []string{"gate", "land"}, []string{
		"backend-reopens", "proof", "alert-link",
		graphstore.FactTrunkGreen, graphstore.FactTrunkRed, graphstore.FactTrunkCheckDisabled, graphstore.FactOwnerRelease,
	})
}

// ErrNotWriter is what RunWriter returns to a process that lost the election: another
// process holds writer.lock, and this one exits at once.
var ErrNotWriter = errors.New("another process holds writer.lock")

const (
	lockName = "writer.lock"
	sockName = "writer.sock"
)

// Kinds of structure.
const (
	StructA = "A"
	StructB = "B"
	StructL = "L"
)

var (
	dirFDMu sync.Mutex
	dirFDs  = map[string]int{}
)

// sockAddr is the address of dir's writer socket. A Unix socket path is limited to 107
// bytes, so a longer directory is reached through an O_PATH descriptor of the
// directory, whose /proc path is short. (Production refuses such a path with a reason;
// the harness only needs the store to work wherever the operator points it.)
func sockAddr(dir string) (string, error) {
	p := filepath.Join(dir, sockName)
	if len(p) <= 100 {
		return p, nil
	}
	dirFDMu.Lock()
	defer dirFDMu.Unlock()
	fd, ok := dirFDs[dir]
	if !ok {
		var err error
		fd, err = syscall.Open(dir, oPath|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
		if err != nil {
			return "", err
		}
		dirFDs[dir] = fd
	}
	return fmt.Sprintf("/proc/self/fd/%d/%s", fd, sockName), nil
}

func pidNS() string {
	s, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return "unknown"
	}
	return s
}

// WriterInfo is what the holder of writer.lock writes into it.
type WriterInfo struct {
	PID   int
	PIDNS string
	Kind  string
}

// ReadWriterInfo reads the lock file's contents.
func ReadWriterInfo(dir string) (WriterInfo, error) {
	b, err := os.ReadFile(filepath.Join(dir, lockName))
	if err != nil {
		return WriterInfo{}, err
	}
	f := strings.Fields(string(b))
	if len(f) < 3 {
		return WriterInfo{}, errors.New("writer.lock names no writer")
	}
	pid, err := strconv.Atoi(f[0])
	if err != nil {
		return WriterInfo{}, err
	}
	return WriterInfo{PID: pid, PIDNS: f[1], Kind: f[2]}, nil
}

// lockHeld reports whether some process holds dir's writer lock.
func lockHeld(dir string) bool {
	f, err := os.OpenFile(filepath.Join(dir, lockName), os.O_RDWR, 0o644)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

// WriterConfig configures one writer process.
type WriterConfig struct {
	Dir    string
	Kind   string // StructB or StructL
	Idle   time.Duration
	BootID string
	Fault  func(op, requestID string)
	// Ready is called once the writer listens.
	Ready func(Recovery)
}

// RunWriter is the writer's whole life (Section 5.6): take the lock or return
// ErrNotWriter, remove a socket a dead predecessor left, open the store, listen and
// serve until idle. It has no clean shutdown.
func RunWriter(ctx context.Context, cfg WriterConfig) error {
	if err := os.MkdirAll(cfg.Dir, 0o755); err != nil {
		return err
	}
	lock, err := takeLock(cfg.Dir, cfg.Kind)
	if err != nil {
		return err
	}
	defer lock.Close()

	var (
		st  graphstore.Store
		rec Recovery
	)
	switch cfg.Kind {
	case StructB:
		start := time.Now()
		s, err := graphstore.OpenSQLite(ctx, filepath.Join(cfg.Dir, "graph.db"), Policy())
		if err != nil {
			return err
		}
		defer s.Close()
		st = s
		h, _ := s.Head(ctx)
		rec = Recovery{Head: h, Elapsed: time.Since(start)}
	case StructL:
		s, err := OpenLog(LogOptions{Dir: cfg.Dir, Policy: Policy(), BootID: cfg.BootID})
		if err != nil {
			return err
		}
		defer s.Close()
		st, rec = s, s.Recovered
	default:
		return fmt.Errorf("no writer for structure %q", cfg.Kind)
	}

	addr, err := sockAddr(cfg.Dir)
	if err != nil {
		return err
	}
	// Safe to remove: this process holds the lock, so no live writer owns the socket.
	_ = os.Remove(filepath.Join(cfg.Dir, sockName))
	ln, err := net.Listen("unix", addr)
	if err != nil {
		return err
	}
	if cfg.Ready != nil {
		cfg.Ready(rec)
	}
	srv := &Server{Store: st, Idle: cfg.Idle, Fault: cfg.Fault}
	return srv.Serve(ctx, ln)
}

// ClientConfig configures a Client.
type ClientConfig struct {
	Dir  string
	Kind string // StructB or StructL
	Exe  string // the binary spawned as a detached writer; default is this one
	Idle time.Duration
	// BootID is passed to a writer this client starts.
	BootID string
	// Notice receives a line saying what the client is waiting on, once per call that
	// has waited NoticeAfter (default one second).
	Notice      func(string)
	NoticeAfter time.Duration
}

// Client is a graphstore.Store served by a writer process. It starts the writer when
// none answers, and never gives up: a client waits for the writer with no time limit and
// says what it waits on. A call is sent again, with the same request id, after a
// connection fails, which is what makes that safe.
type Client struct {
	cfg       ClientConfig
	mu        sync.Mutex
	lastSpawn time.Time
	Spawns    atomic.Int64
}

var _ graphstore.Store = (*Client)(nil)

// NewClient returns a client of the writer for cfg.Dir.
func NewClient(cfg ClientConfig) *Client {
	if cfg.NoticeAfter == 0 {
		cfg.NoticeAfter = time.Second
	}
	if cfg.Exe == "" {
		cfg.Exe, _ = os.Executable()
	}
	return &Client{cfg: cfg}
}

// WaitingOn says what a call that has not been answered is waiting on.
func (c *Client) WaitingOn() string {
	if !lockHeld(c.cfg.Dir) {
		return fmt.Sprintf("no process holds %s in %s: starting a writer", lockName, c.cfg.Dir)
	}
	info, err := ReadWriterInfo(c.cfg.Dir)
	if err != nil {
		return fmt.Sprintf("a writer holds %s in %s and has not yet said who it is", lockName, c.cfg.Dir)
	}
	if info.PIDNS != pidNS() {
		return fmt.Sprintf("the writer of %s (%s, pid %d in %s) lives in another PID namespace: its pid cannot be signaled from here, so this client can only wait",
			c.cfg.Dir, info.Kind, info.PID, info.PIDNS)
	}
	return fmt.Sprintf("the writer of %s (%s, pid %d, process state %s) has not answered", c.cfg.Dir, info.Kind, info.PID, ProcState(info.PID))
}

// ProcState is the state letter of a process in /proc, "gone" if it has none.
func ProcState(pid int) string {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "gone"
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 || i+2 >= len(s) {
		return "unknown"
	}
	return s[i+2 : i+3]
}

func (c *Client) ensureWriter() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.lastSpawn) < 150*time.Millisecond || lockHeld(c.cfg.Dir) {
		return
	}
	c.lastSpawn = time.Now()
	c.Spawns.Add(1)
	_ = SpawnWriter(c.cfg.Exe, WriterSpawn{Dir: c.cfg.Dir, Kind: c.cfg.Kind, Idle: c.cfg.Idle, BootID: c.cfg.BootID})
}

// WriterSpawn is a detached writer to start.
type WriterSpawn struct {
	Dir    string
	Kind   string
	Idle   time.Duration
	BootID string
	// Faults is a role-level fault for the writer: "", "block-write", "spin-check".
	Fault string
	// Cloneflags is passed to the child (for example CLONE_NEWPID).
	Cloneflags uintptr
	// UserNS also creates a user namespace mapping this uid to itself, so an unprivileged
	// process may create the PID namespace.
	UserNS bool
}

// SpawnWriter starts a detached writer process of exe. It does not wait for it to listen.
func SpawnWriter(exe string, w WriterSpawn) error {
	_, err := SpawnWriterPID(exe, w)
	return err
}

// SpawnWriterPID is SpawnWriter that also returns the pid of the child, as the parent sees it.
func SpawnWriterPID(exe string, w WriterSpawn) (int, error) {
	cfg := RoleConfig{Role: "writer", Dir: w.Dir, Structure: w.Kind, Idle: w.Idle, BootID: w.BootID, Fault: w.Fault}
	cmd, err := roleCommand(context.Background(), exe, cfg)
	if err != nil {
		return 0, err
	}
	log, err := os.OpenFile(filepath.Join(w.Dir, "writer.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return 0, err
	}
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Cloneflags: w.Cloneflags}
	if w.UserNS {
		uid, gid := os.Getuid(), os.Getgid()
		cmd.SysProcAttr.Cloneflags |= syscall.CLONE_NEWUSER
		cmd.SysProcAttr.UidMappings = []syscall.SysProcIDMap{{ContainerID: uid, HostID: uid, Size: 1}}
		cmd.SysProcAttr.GidMappings = []syscall.SysProcIDMap{{ContainerID: gid, HostID: gid, Size: 1}}
	}
	if err := cmd.Start(); err != nil {
		_ = log.Close()
		return 0, err
	}
	_ = log.Close()
	go func() { _ = cmd.Wait() }()
	return cmd.Process.Pid, nil
}

func (c *Client) invoke(ctx context.Context, op string, body, out any) error {
	var raw json.RawMessage
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		raw = b
	}
	line, err := json.Marshal(rpcReq{Op: op, Body: raw})
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if c.cfg.Notice != nil {
		t := time.AfterFunc(c.cfg.NoticeAfter, func() { c.cfg.Notice(c.WaitingOn()) })
		defer t.Stop()
	}
	delay := 2 * time.Millisecond
	for {
		resp, err := c.roundTrip(ctx, line)
		if err == nil {
			if resp.Err != "" {
				return kindErr(resp.Ek, resp.Err)
			}
			if out == nil {
				return nil
			}
			return json.Unmarshal(resp.R, out)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c.ensureWriter()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		if delay < 100*time.Millisecond {
			delay *= 2
		}
	}
}

func (c *Client) roundTrip(ctx context.Context, line []byte) (rpcResp, error) {
	var resp rpcResp
	addr, err := sockAddr(c.cfg.Dir)
	if err != nil {
		return resp, err
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", addr)
	if err != nil {
		return resp, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if _, err := conn.Write(line); err != nil {
		return resp, err
	}
	buf := make([]byte, 0, 4096)
	chunk := make([]byte, 64<<10)
	for {
		n, err := conn.Read(chunk)
		buf = append(buf, chunk[:n]...)
		if len(buf) > 0 && buf[len(buf)-1] == '\n' {
			break
		}
		if err != nil {
			return resp, err
		}
	}
	return resp, json.Unmarshal(buf, &resp)
}

func call[Res any](c *Client, ctx context.Context, op string, body any) (Res, error) {
	var out Res
	err := c.invoke(ctx, op, body, &out)
	return out, err
}

// Transform implements graphstore.Store.
func (c *Client) Transform(ctx context.Context, r graphstore.TransformRequest) (graphstore.Result, error) {
	return call[graphstore.Result](c, ctx, "Transform", r)
}

// Claim implements graphstore.Store.
func (c *Client) Claim(ctx context.Context, r graphstore.ClaimRequest) (graphstore.Result, error) {
	return call[graphstore.Result](c, ctx, "Claim", r)
}

// End implements graphstore.Store.
func (c *Client) End(ctx context.Context, r graphstore.EndRequest) (graphstore.Result, error) {
	return call[graphstore.Result](c, ctx, "End", r)
}

// Note implements graphstore.Store.
func (c *Client) Note(ctx context.Context, r graphstore.NoteRequest) (graphstore.Result, error) {
	return call[graphstore.Result](c, ctx, "Note", r)
}

// CreateItem implements graphstore.Store.
func (c *Client) CreateItem(ctx context.Context, r graphstore.CreateItemRequest) (graphstore.Result, error) {
	return call[graphstore.Result](c, ctx, "CreateItem", r)
}

// ReviseItem implements graphstore.Store.
func (c *Client) ReviseItem(ctx context.Context, r graphstore.ReviseItemRequest) (graphstore.Result, error) {
	return call[graphstore.Result](c, ctx, "ReviseItem", r)
}

// ChangeQueue implements graphstore.Store.
func (c *Client) ChangeQueue(ctx context.Context, r graphstore.ChangeQueueRequest) (graphstore.Result, error) {
	return call[graphstore.Result](c, ctx, "ChangeQueue", r)
}

// ChangeQueue implements graphstore.Store.
func (c *Client) TransformQueue(ctx context.Context, r graphstore.TransformQueueRequest) (graphstore.Result, error) {
	return call[graphstore.Result](c, ctx, "TransformQueue", r)
}

// ClaimQueueNode implements graphstore.Store.
func (c *Client) ClaimQueueNode(ctx context.Context, r graphstore.ClaimQueueNodeRequest) (graphstore.Result, error) {
	return call[graphstore.Result](c, ctx, "ClaimQueueNode", r)
}

// EndQueueNode implements graphstore.Store.
func (c *Client) EndQueueNode(ctx context.Context, r graphstore.EndQueueNodeRequest) (graphstore.Result, error) {
	return call[graphstore.Result](c, ctx, "EndQueueNode", r)
}

// NoteQueueNode implements graphstore.Store.
func (c *Client) NoteQueueNode(ctx context.Context, r graphstore.NoteQueueNodeRequest) (graphstore.Result, error) {
	return call[graphstore.Result](c, ctx, "NoteQueueNode", r)
}

// RecordFact implements graphstore.Store.
func (c *Client) RecordFact(ctx context.Context, r graphstore.RecordFactRequest) (graphstore.Result, error) {
	return call[graphstore.Result](c, ctx, "RecordFact", r)
}

// ReadItem implements graphstore.Store.
func (c *Client) ReadItem(ctx context.Context, item string, rev int64) (graphstore.ItemView, error) {
	return call[graphstore.ItemView](c, ctx, "ReadItem", readItemReq{Item: item, Rev: rev})
}

// ListReadyNodes implements graphstore.Store.
func (c *Client) ListReadyNodes(ctx context.Context, limit int) ([]graphstore.ReadyNode, error) {
	return call[[]graphstore.ReadyNode](c, ctx, "ListReadyNodes", sinceReq{Limit: limit})
}

// ReadQueue implements graphstore.Store.
func (c *Client) ReadQueue(ctx context.Context) (graphstore.Queue, error) {
	return call[graphstore.Queue](c, ctx, "ReadQueue", nil)
}

// EventsSince implements graphstore.Store.
func (c *Client) EventsSince(ctx context.Context, seq int64, limit int) ([]graphstore.Event, error) {
	return call[[]graphstore.Event](c, ctx, "EventsSince", sinceReq{Seq: seq, Limit: limit})
}

// Head implements graphstore.Store.
func (c *Client) Head(ctx context.Context) (int64, error) {
	return call[int64](c, ctx, "Head", nil)
}

// WaitPast implements graphstore.Store.
func (c *Client) WaitPast(ctx context.Context, seq int64) (int64, error) {
	return call[int64](c, ctx, "WaitPast", sinceReq{Seq: seq})
}

// Close is a no-op: a client holds no connection between calls.
func (c *Client) Close() error { return nil }

// roleCommand builds the command that runs a role of this harness in exe.
func roleCommand(ctx context.Context, exe string, cfg RoleConfig) (*exec.Cmd, error) {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, exe)
	cmd.Env = append(os.Environ(), roleEnv+"="+cfg.Role, cfgEnv+"="+string(raw))
	return cmd, nil
}

// oPath is Linux's O_PATH (the same value on amd64 and arm64).
const oPath = 0x200000

// takeLock takes dir's writer.lock without waiting and writes who holds it into the
// file. It returns ErrNotWriter when another process holds it.
func takeLock(dir, kind string) (*os.File, error) {
	lock, err := os.OpenFile(filepath.Join(dir, lockName), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrNotWriter
		}
		return nil, err
	}
	if err := lock.Truncate(0); err != nil {
		_ = lock.Close()
		return nil, err
	}
	if _, err := lock.WriteAt([]byte(fmt.Sprintf("%d %s %s\n", os.Getpid(), pidNS(), kind)), 0); err != nil {
		_ = lock.Close()
		return nil, err
	}
	return lock, nil
}
