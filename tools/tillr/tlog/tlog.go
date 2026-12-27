// Package tlog provides optional structured logging for tillr binaries.
package tlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type Level uint8

const (
	Off Level = iota
	Error
	Warn
	Info
	Debug
	TraceLevel
)

func (l Level) String() string {
	return [...]string{"off", "error", "warn", "info", "debug", "trace"}[l]
}
func parseLevel(s string) (Level, bool) {
	if s == "verbose" {
		return TraceLevel, true
	}
	for i := Off; i <= TraceLevel; i++ {
		if s == i.String() {
			return i, true
		}
	}
	return Off, false
}

type Module string

const (
	DrainStart       Module = "drain.start"
	DrainWake        Module = "drain.wake"
	DrainPass        Module = "drain.pass"
	DrainPlan        Module = "drain.plan"
	DrainHeavy       Module = "drain.heavy"
	DrainFixer       Module = "drain.fixer"
	DrainRestart     Module = "drain.restart"
	DrainCustody     Module = "drain.custody"
	LoopDispatch     Module = "loop.dispatch"
	LoopGate         Module = "loop.gate"
	LoopLand         Module = "loop.land"
	LoopVerdict      Module = "loop.verdict"
	LoopStepResult   Module = "loop.step.result"
	LoopDecision     Module = "loop.decision"
	RunAdapter       Module = "run.adapter"
	RunOffer         Module = "run.offer"
	RunTeardown      Module = "run.teardown"
	RunRoute         Module = "run.route"
	RunProcessResult Module = "run.process.result"
	LandApply        Module = "land.apply"
	LandDecision     Module = "land.decision"
	LandPhase        Module = "land.phase"
	LandResult       Module = "land.result"
	GateExec         Module = "gate.exec"
	GateShard        Module = "gate.shard"
	GateSelect       Module = "gate.select"
	GateShardResult  Module = "gate.shard.result"
	GateVerdict      Module = "gate.verdict"
	Store            Module = "store"
	StoreWAL         Module = "store.wal"
	WatchEvaluate    Module = "watch.evaluate"
	WatchNotify      Module = "watch.notify"
	WatchPoll        Module = "watch.poll"
	WatchRule        Module = "watch.rule"
	WatchDelivery    Module = "watch.delivery"
	WatchTriage      Module = "watch.triage"
	WatchWake        Module = "watch.wake"
	ItemCommand      Module = "item.command"
	ViewQuery        Module = "view.query"
	RollDeploy       Module = "roll.deploy"
	CLICommand       Module = "cli.command"
	StoreCommand     Module = "store.command"
	BridgeCommand    Module = "bridge.command"
	TraceCommand     Module = "trace.command"
)

var modules = []Module{DrainStart, DrainWake, DrainPass, DrainPlan, DrainHeavy, DrainFixer, DrainRestart, DrainCustody, LoopDispatch, LoopGate, LoopLand, LoopVerdict, LoopStepResult, LoopDecision, RunAdapter, RunOffer, RunTeardown, RunRoute, RunProcessResult, LandApply, LandDecision, LandPhase, LandResult, GateExec, GateShard, GateSelect, GateShardResult, GateVerdict, Store, StoreWAL, WatchEvaluate, WatchNotify, WatchPoll, WatchRule, WatchDelivery, WatchTriage, WatchWake, ItemCommand, ViewQuery, RollDeploy, CLICommand, StoreCommand, BridgeCommand, TraceCommand}

func validSelector(s string) bool {
	if ValidModule(s) {
		return true
	}
	for _, m := range modules {
		if strings.HasPrefix(string(m), s+".") {
			return true
		}
	}
	return false
}
func ValidModule(s string) bool {
	for _, m := range modules {
		if s == string(m) {
			return true
		}
	}
	return false
}
func RegisteredModules() []Module { return append([]Module(nil), modules...) }
func ParseLevels(expr string) (map[Module]Level, error) {
	out := map[Module]Level{}
	seen := map[string]bool{}
	if strings.TrimSpace(expr) == "" {
		return out, nil
	}
	for _, part := range strings.Split(expr, ",") {
		p := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(p) != 2 || p[0] == "" || seen[p[0]] {
			return nil, fmt.Errorf("invalid or duplicate selector %q", part)
		}
		seen[p[0]] = true
		if p[0] != "all" && !validSelector(p[0]) {
			return nil, fmt.Errorf("unknown module %q", p[0])
		}
		l, ok := parseLevel(strings.TrimSpace(p[1]))
		if !ok {
			return nil, fmt.Errorf("invalid level %q", p[1])
		}
		out[Module(p[0])] = l
	}
	return out, nil
}

type Attr struct {
	Key   string
	Value any
}

func Str(k, v string) Attr                 { return Attr{k, v} }
func Int(k string, v int) Attr             { return Attr{k, v} }
func Int64(k string, v int64) Attr         { return Attr{k, v} }
func Bool(k string, v bool) Attr           { return Attr{k, v} }
func DurMS(k string, v time.Duration) Attr { return Attr{k, float64(v) / float64(time.Millisecond)} }
func ErrKind(k string, e error) Attr {
	if e == nil {
		return Attr{k, ""}
	}
	return Attr{k, fmt.Sprintf("%T", e)}
}

type Sink func([]byte) error
type Config struct {
	Levels         string
	Root           string
	Binary         string
	MaxBytes       int64
	SegmentBytes   int64
	MaxRecordBytes int
	Sink           Sink
	Clock          func() time.Time
	Queue          int
}
type record struct{ data []byte }
type logger struct {
	cfg     Config
	levels  map[Module]Level
	q       chan record
	done    chan struct{}
	dropped atomic.Int64
	closed  sync.Once
	sendMu  sync.RWMutex
	shut    bool // guarded by sendMu; set before q is closed
	sink    Sink
}

var current atomic.Pointer[logger]

func Init(cfg Config) (func(), error) {
	if root, ok := os.LookupEnv("TILLR_LOG_ROOT"); ok {
		cfg.Root = root
	}
	if v, ok := os.LookupEnv("TILLR_LOG"); ok {
		if v == "" {
			cfg.Levels = ""
		} else {
			cfg.Levels = v
		}
	}
	lv, err := ParseLevels(cfg.Levels)
	if err != nil {
		fmt.Fprintln(os.Stderr, "tlog: invalid logging levels; logging disabled")
		lv = map[Module]Level{}
	}
	active := false
	for _, l := range lv {
		if l > Off {
			active = true
		}
	}
	if !active {
		current.Store(nil)
		return func() {}, nil
	}
	if cfg.Root == "" {
		cfg.Root, _ = os.Getwd()
	}
	if cfg.Binary == "" {
		cfg.Binary = filepath.Base(os.Args[0])
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = 1 << 30
	}
	if cfg.SegmentBytes <= 0 {
		cfg.SegmentBytes = 64 << 20
	}
	if cfg.SegmentBytes > cfg.MaxBytes {
		cfg.SegmentBytes = cfg.MaxBytes
	}
	if cfg.MaxRecordBytes <= 0 {
		cfg.MaxRecordBytes = 16 << 10
	}
	if int64(cfg.MaxRecordBytes) > cfg.MaxBytes {
		cfg.MaxRecordBytes = int(cfg.MaxBytes)
	}
	if cfg.Queue <= 0 {
		cfg.Queue = 4096
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	l := &logger{cfg: cfg, levels: lv, q: make(chan record, cfg.Queue), done: make(chan struct{})}
	l.sink = cfg.Sink
	if l.sink == nil {
		l.sink = l.fileSink
	}
	current.Store(l)
	go l.run()
	return func() { l.close() }, nil
}
func resolve(l *logger, m Module) Level {
	for s := string(m); s != ""; {
		if v, ok := l.levels[Module(s)]; ok {
			return v
		}
		i := strings.LastIndexByte(s, '.')
		if i < 0 {
			break
		}
		s = s[:i]
	}
	if v, ok := l.levels["all"]; ok {
		return v
	}
	return Off
}
func Enabled(m Module, v Level) bool {
	l := current.Load()
	return l != nil && resolve(l, m) >= v && v != Off
}

func Trace(ctx context.Context, m Module, msg string, attrs ...Attr) {
	Event(ctx, m, TraceLevel, msg, attrs...)
}

func (m Module) Trace(ctx context.Context, msg string, attrs ...Attr) {
	Event(ctx, m, TraceLevel, msg, attrs...)
}
func (m Module) Debug(ctx context.Context, msg string, attrs ...Attr) {
	Event(ctx, m, Debug, msg, attrs...)
}
func (m Module) Info(ctx context.Context, msg string, attrs ...Attr) {
	Event(ctx, m, Info, msg, attrs...)
}
func (m Module) Warn(ctx context.Context, msg string, attrs ...Attr) {
	Event(ctx, m, Warn, msg, attrs...)
}
func Event(ctx context.Context, m Module, v Level, msg string, attrs ...Attr) {
	l := current.Load()
	if l == nil || resolve(l, m) < v || v == Off {
		return
	}
	r := map[string]any{"ts": l.cfg.Clock().UTC().Format(time.RFC3339Nano), "module": m, "level": v.String(), "msg": msg}
	for _, a := range attrs {
		r[a.Key] = a.Value
	}
	correlate(ctx, r)
	b, e := json.Marshal(r)
	if e != nil {
		return
	}
	b = append(b, '\n')
	if len(b) > l.cfg.MaxRecordBytes {
		b, _ = json.Marshal(map[string]any{"ts": r["ts"], "module": m, "level": v.String(), "msg": "record exceeded maximum size", "truncated": true})
		b = append(b, '\n')
	}
	l.sendMu.RLock()
	defer l.sendMu.RUnlock()
	if l.shut {
		return
	}
	select {
	case l.q <- record{b}:
	default:
		l.dropped.Add(1)
	}
}

type spanKey struct{}
type spanIDs struct{ trace, parent string }

func correlate(ctx context.Context, r map[string]any) {
	if ids, ok := ctx.Value(spanKey{}).(spanIDs); ok {
		if _, set := r["trace_id"]; !set {
			r["trace_id"] = ids.trace
		}
		if _, set := r["parent_span_id"]; !set {
			r["parent_span_id"] = ids.parent
		}
	}
}

var noopSpan = &Span{}

type Span struct {
	ctx    context.Context
	mod    Module
	level  Level
	op     string
	start  time.Time
	id     string
	trace  string
	parent string
	once   sync.Once
}

func Start(ctx context.Context, m Module, lvl Level, op string, attrs ...Attr) (context.Context, *Span) {
	if !Enabled(m, lvl) {
		return ctx, noopSpan
	}
	ids, _ := ctx.Value(spanKey{}).(spanIDs)
	if ids.trace == "" {
		ids.trace = fmt.Sprintf("%x", uint64(time.Now().UnixNano()))
	}
	id := fmt.Sprintf("%x", uint64(time.Now().UnixNano())^uint64(len(op)))
	child := context.WithValue(ctx, spanKey{}, spanIDs{trace: ids.trace, parent: id})
	s := &Span{ctx: ctx, mod: m, level: lvl, op: op, start: time.Now(), id: id, trace: ids.trace, parent: ids.parent}
	a := append([]Attr{Str("op", op), Str("trace_id", ids.trace), Str("span_id", id), Str("parent_span_id", ids.parent)}, attrs...)
	Event(child, m, lvl, "span.start", a...)
	return child, s
}
func (s *Span) End(outcome string, attrs ...Attr) {
	if s == nil {
		return
	}
	s.once.Do(func() {
		if s.id == "" {
			return
		}
		a := []Attr{Str("op", s.op), Str("outcome", outcome), DurMS("dur_ms", time.Since(s.start)), Str("span_id", s.id), Str("trace_id", s.trace), Str("parent_span_id", s.parent)}
		a = append(a, attrs...)
		Event(s.ctx, s.mod, s.level, "span.end", a...)
	})
}
func EnvForChild(ctx context.Context) []string {
	out := []string{}
	for _, k := range []string{"TILLR_LOG", "TILLR_LOG_ROOT", "TILLR_TRACE_ID", "TILLR_PARENT_SPAN_ID"} {
		if v, ok := os.LookupEnv(k); ok {
			out = append(out, k+"="+v)
		} else if l := current.Load(); l != nil {
			if k == "TILLR_LOG" && l.cfg.Levels != "" {
				out = append(out, k+"="+l.cfg.Levels)
			}
			if k == "TILLR_LOG_ROOT" && l.cfg.Root != "" {
				out = append(out, k+"="+l.cfg.Root)
			}
		}
	}
	if ids, ok := ctx.Value(spanKey{}).(spanIDs); ok {
		out = append(out, "TILLR_TRACE_ID="+ids.trace, "TILLR_PARENT_SPAN_ID="+ids.parent)
	}
	return out
}
func (l *logger) run() {
	defer close(l.done)
	for r := range l.q {
		if n := l.dropped.Swap(0); n > 0 {
			b, _ := json.Marshal(map[string]any{"ts": l.cfg.Clock().UTC().Format(time.RFC3339Nano), "level": "warn", "msg": "records dropped", "dropped": n})
			_ = l.sink(append(b, '\n'))
		}
		_ = l.sink(r.data)
	}
}
func (l *logger) close() {
	l.closed.Do(func() {
		current.CompareAndSwap(l, nil)
		l.sendMu.Lock()
		l.shut = true
		close(l.q)
		l.sendMu.Unlock()
		select {
		case <-l.done:
		case <-time.After(2 * time.Second):
		}
	})
}
func (l *logger) prune(path string) error {
	var total int64
	paths := []string{path}
	for i := 1; i <= 16; i++ {
		paths = append(paths, fmt.Sprintf("%s.%d", path, i))
	}
	for _, p := range paths {
		if st, err := os.Stat(p); err == nil {
			total += st.Size()
		}
	}
	for i := 16; total > l.cfg.MaxBytes && i >= 1; i-- {
		p := fmt.Sprintf("%s.%d", path, i)
		if st, err := os.Stat(p); err == nil {
			_ = os.Remove(p)
			total -= st.Size()
		}
	}
	return nil
}

func ensurePrivateDir(path string) error {
	if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return fmt.Errorf("tlog: refusing non-directory or symlink %s", path)
	}
	return os.Chmod(path, 0700)
}

func (l *logger) fileSink(b []byte) error {
	tillrDir := filepath.Join(l.cfg.Root, ".tillr")
	if err := ensurePrivateDir(tillrDir); err != nil {
		return err
	}
	dir := filepath.Join(tillrDir, "logs")
	if err := ensurePrivateDir(dir); err != nil {
		return err
	}
	lock, e := os.OpenFile(filepath.Join(dir, l.cfg.Binary+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return e
	}
	defer lock.Close()
	if e = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); e != nil {
		return e
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	path := filepath.Join(dir, l.cfg.Binary+".jsonl")
	if fi, e := os.Lstat(path); e == nil && fi.Mode()&os.ModeSymlink != 0 {
		return errors.New("tlog: refusing symlink")
	}
	fi, _ := os.Stat(path)
	if fi != nil && fi.Size()+int64(len(b)) > l.cfg.SegmentBytes {
		for i := 15; i >= 1; i-- {
			src := fmt.Sprintf("%s.%d", path, i)
			dst := fmt.Sprintf("%s.%d", path, i+1)
			if i == 15 {
				_ = os.Remove(src)
			} else {
				_ = os.Rename(src, dst)
			}
		}
		_ = os.Rename(path, path+".1")
	}
	f, e := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	_, e = f.Write(b)
	_ = f.Close()
	if e == nil {
		e = l.prune(path)
	}
	return e
}
