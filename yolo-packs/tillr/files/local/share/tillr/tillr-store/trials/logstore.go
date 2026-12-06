// Package trials is the repository storage trial harness behind `tillr store trials`.
// It implements three structures of docs/design/tillr-storage.md behind
// graphstore.Store and runs the six trials of that document's Section 10 against them:
//
//   - A: many processes, each opening one SQLite file (graphstore.SQLite).
//   - B: one writer process over SQLite, reached through a Unix domain socket, elected
//     by flock on writer.lock.
//   - L: one writer process over items/<id>.jsonl and queue.jsonl, with no flush on
//     the write path, a torn-tail cut, and a boot-id gap cut.
//
// Nothing here is production code: it exists so the owner's questions about the
// storage structure rest on measurements.
package trials

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr/graphstore"
)

// logFormat is the format version written as the first line of every log. A log that
// names a newer version is refused, as today's schema version is.
const logFormat = 1

// rec is one line of a log. The check value is not a field: it is a suffix computed over
// the rest of the line.
type rec struct {
	V    int                `json:"v"`
	Seq  int64              `json:"seq"`
	Kind string             `json:"kind"`
	Item string             `json:"item,omitempty"`
	Node graphstore.NodeID  `json:"node,omitempty"`
	Rev  int64              `json:"rev"`
	Req  string             `json:"req,omitempty"`
	Body json.RawMessage    `json:"body,omitempty"`
	Res  *graphstore.Result `json:"res,omitempty"`
}

const ckSuffixLen = len(`,"ck":"00000000"}`)

func encodeLine(r rec) []byte {
	r.V = logFormat
	b, err := json.Marshal(r)
	if err != nil {
		panic(err) // the fields are all encodable
	}
	crc := crc32.ChecksumIEEE(b)
	out := append(b[:len(b)-1:len(b)-1], fmt.Sprintf(`,"ck":"%08x"}`+"\n", crc)...)
	return out
}

// decodeLine parses one line without its newline and checks its value.
func decodeLine(line []byte) (rec, bool) {
	var r rec
	if len(line) <= ckSuffixLen || !bytes.HasPrefix(line[len(line)-ckSuffixLen:], []byte(`,"ck":"`)) {
		return r, false
	}
	body := append(append([]byte(nil), line[:len(line)-ckSuffixLen]...), '}')
	want := fmt.Sprintf("%08x", crc32.ChecksumIEEE(body))
	if string(line[len(line)-10:len(line)-2]) != want {
		return r, false
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return r, false
	}
	return r, true
}

// DamagedError is a bad line that is not at a tail: a defect of that log only.
type DamagedError struct {
	Log    string
	Offset int64
}

func (e *DamagedError) Error() string {
	return fmt.Sprintf("log %s is damaged at byte %d (not a torn tail): writes to it are refused", e.Log, e.Offset)
}

// GapError is a gap in the store sequence on a boot the store already ran on, which no
// machine crash explains.
type GapError struct{ Missing int64 }

func (e *GapError) Error() string {
	return fmt.Sprintf("store sequence %d is missing and the boot id did not change", e.Missing)
}

// Cut is one torn tail the writer cut.
type Cut struct {
	Log    string `json:"log"`
	Offset int64  `json:"offset"`
	Bytes  int64  `json:"bytes"`
}

// Recovery is what opening a log directory did to it.
type Recovery struct {
	Logs        int           `json:"logs"`
	Lines       int           `json:"lines"`
	TornCuts    []Cut         `json:"torn_cuts,omitempty"`
	BootChanged bool          `json:"boot_changed"`
	GapAt       int64         `json:"gap_at,omitempty"`
	MovedLines  int           `json:"moved_lines,omitempty"`
	SideFiles   []string      `json:"side_files,omitempty"`
	Head        int64         `json:"head"`
	Elapsed     time.Duration `json:"elapsed_ns"`
}

// LogOptions configures OpenLog.
type LogOptions struct {
	Dir    string
	Policy graphstore.Policy
	// BootID simulates the kernel's boot id; empty reads the real one.
	BootID string
}

type histRec struct {
	kind string
	rev  int64
	body json.RawMessage
}

type logFile struct {
	f    *os.File
	size int64
}

// LogStore is structure L's engine: every record of the store is a line in the log of
// one item (or in the queue log), appended with one write call and never flushed.
// All access is serialized, so the check and the append of a request cannot interleave
// with another request's: the "same write" of the design is this critical section.
type LogStore struct {
	mu     sync.RWMutex
	dir    string
	policy graphstore.Policy

	files      map[string]*logFile
	seq        int64
	graphs     map[string]graphstore.Graph
	defs       map[string]graphstore.Definition
	hist       map[string][]histRec
	queue      graphstore.Queue
	queueGraph graphstore.QueueGraph
	facts      map[[2]string]graphstore.Fact
	reqs       map[string]graphstore.Result
	events     []graphstore.Event
	wake       chan struct{}

	// Recovered is what the open did.
	Recovered Recovery
}

var _ graphstore.Store = (*LogStore)(nil)

var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func itemLogName(id string) string { return "items/" + id + ".jsonl" }

const queueLogName = "queue.jsonl"

type scanned struct {
	name  string
	lines []scannedLine
}

type scannedLine struct {
	rec rec
	off int64
	raw []byte
}

func kernelBootID() string {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(b))
}

func listLogs(dir string) ([]string, error) {
	var names []string
	if _, err := os.Stat(filepath.Join(dir, queueLogName)); err == nil {
		names = append(names, queueLogName)
	}
	ents, err := os.ReadDir(filepath.Join(dir, "items"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".jsonl") && e.Type().IsRegular() { // a FIFO or socket is not a log
			names = append(names, "items/"+e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// scanLog reads one log. With cut, a torn tail is removed from the file; without it the
// file is left alone and the incomplete tail is ignored. A bad line anywhere else is a
// DamagedError.
func scanLog(dir, name string, cut bool, cuts *[]Cut) (scanned, error) {
	sc := scanned{name: name}
	path := filepath.Join(dir, name)
	data, err := os.ReadFile(path)
	if err != nil {
		return sc, err
	}
	var off int64
	for off < int64(len(data)) {
		nl := bytes.IndexByte(data[off:], '\n')
		if nl < 0 {
			return sc, tornTail(path, name, off, int64(len(data)), cut, cuts)
		}
		end := off + int64(nl)
		r, ok := decodeLine(data[off:end])
		if !ok {
			if end+1 == int64(len(data)) {
				return sc, tornTail(path, name, off, int64(len(data)), cut, cuts)
			}
			return sc, &DamagedError{Log: name, Offset: off}
		}
		if r.V > logFormat {
			return sc, fmt.Errorf("log %s is format %d, newer than this program (%d)", name, r.V, logFormat)
		}
		sc.lines = append(sc.lines, scannedLine{rec: r, off: off, raw: data[off : end+1]})
		off = end + 1
	}
	return sc, nil
}

func tornTail(path, name string, off, size int64, cut bool, cuts *[]Cut) error {
	if cut {
		if err := os.Truncate(path, off); err != nil {
			return err
		}
		*cuts = append(*cuts, Cut{Log: name, Offset: off, Bytes: size - off})
	}
	return nil
}

// OpenLog opens (creating if needed) the log directory: it cuts torn tails, cuts the
// store back to its first sequence gap when the boot id changed, and folds the logs
// into memory.
func OpenLog(opt LogOptions) (*LogStore, error) {
	start := time.Now()
	s := &LogStore{
		dir: opt.Dir, policy: opt.Policy, files: map[string]*logFile{},
		graphs: map[string]graphstore.Graph{}, defs: map[string]graphstore.Definition{},
		hist: map[string][]histRec{}, queueGraph: graphstore.NewQueueGraph(),
		facts: map[[2]string]graphstore.Fact{},
		reqs:  map[string]graphstore.Result{}, wake: make(chan struct{}),
	}
	if err := os.MkdirAll(filepath.Join(opt.Dir, "items"), 0o755); err != nil {
		return nil, err
	}
	boot := opt.BootID
	if boot == "" {
		boot = kernelBootID()
	}
	names, err := listLogs(opt.Dir)
	if err != nil {
		return nil, err
	}
	var logs []scanned
	for _, n := range names {
		sc, err := scanLog(opt.Dir, n, true, &s.Recovered.TornCuts)
		if err != nil {
			return nil, err
		}
		logs = append(logs, sc)
	}
	s.Recovered.Logs = len(logs)

	prev, _ := os.ReadFile(filepath.Join(opt.Dir, "boot_id"))
	changed := strings.TrimSpace(string(prev)) != boot
	s.Recovered.BootChanged = changed && len(prev) > 0
	if err := s.cutGap(logs, changed); err != nil {
		return nil, err
	}

	var all []scannedLine
	for _, sc := range logs {
		var last int64
		for _, l := range sc.lines {
			if l.rec.Seq == 0 {
				continue
			}
			if l.rec.Seq <= last {
				return nil, &DamagedError{Log: sc.name, Offset: l.off}
			}
			last = l.rec.Seq
			all = append(all, l)
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].rec.Seq < all[j].rec.Seq })
	for i, l := range all {
		if l.rec.Seq != int64(i+1) {
			return nil, &GapError{Missing: int64(i + 1)}
		}
		if err := s.apply(l.rec); err != nil {
			return nil, fmt.Errorf("replay seq %d: %w", l.rec.Seq, err)
		}
	}
	s.Recovered.Lines = len(all)
	s.Recovered.Head = s.seq
	if err := os.WriteFile(filepath.Join(opt.Dir, "boot_id"), []byte(boot+"\n"), 0o644); err != nil {
		return nil, err
	}
	s.Recovered.Elapsed = time.Since(start)
	return s, nil
}

// cutGap moves every line above the first missing sequence number into side files.
// It only runs on the first start after a boot; a gap on the same boot is an error
// found by the replay.
func (s *LogStore) cutGap(logs []scanned, changed bool) error {
	if !changed {
		return nil
	}
	have := map[int64]bool{}
	for _, sc := range logs {
		for _, l := range sc.lines {
			if l.rec.Seq > 0 {
				have[l.rec.Seq] = true
			}
		}
	}
	gap := int64(1)
	for have[gap] {
		gap++
	}
	// Anything above the gap goes; with no line above it there is nothing to move.
	for _, sc := range logs {
		var from int64 = -1
		var moved []byte
		n := 0
		for _, l := range sc.lines {
			if l.rec.Seq > gap {
				if from < 0 {
					from = l.off
				}
				moved = append(moved, l.raw...)
				n++
			}
		}
		if from < 0 {
			continue
		}
		if err := os.MkdirAll(filepath.Join(s.dir, "side"), 0o755); err != nil {
			return err
		}
		side := filepath.Join("side", fmt.Sprintf("above-%d-%s", gap, strings.ReplaceAll(sc.name, "/", "_")))
		if err := os.WriteFile(filepath.Join(s.dir, side), moved, 0o644); err != nil {
			return err
		}
		if err := os.Truncate(filepath.Join(s.dir, sc.name), from); err != nil {
			return err
		}
		s.Recovered.MovedLines += n
		s.Recovered.SideFiles = append(s.Recovered.SideFiles, side)
	}
	for i := range logs {
		kept := logs[i].lines[:0]
		for _, l := range logs[i].lines {
			if l.rec.Seq <= gap {
				kept = append(kept, l)
			}
		}
		logs[i].lines = kept
	}
	if s.Recovered.MovedLines > 0 {
		s.Recovered.GapAt = gap
	}
	return nil
}

// applyItemRec folds one record of an item's log into the item's state. It is the one
// function both a live write and a replay use.
func applyItemRec(g graphstore.Graph, d graphstore.Definition, kind string, body json.RawMessage) (graphstore.Graph, graphstore.Definition, error) {
	switch kind {
	case "item.created":
		var req graphstore.CreateItemRequest
		if err := json.Unmarshal(body, &req); err != nil {
			return g, d, err
		}
		g = graphstore.NewGraph(req.ItemID)
		g.Revision = 1
		return g, req.Definition, nil
	case "graph.transformed":
		var req graphstore.TransformRequest
		if err := json.Unmarshal(body, &req); err != nil {
			return g, d, err
		}
		g = graphstore.ApplyTransform(g, req)
		g.Revision++
	case "node.claimed":
		var req graphstore.ClaimRequest
		if err := json.Unmarshal(body, &req); err != nil {
			return g, d, err
		}
		g = graphstore.ApplyClaim(g, req)
		g.Revision++
	case "node.ended":
		var req graphstore.EndRequest
		if err := json.Unmarshal(body, &req); err != nil {
			return g, d, err
		}
		g = graphstore.ApplyEnd(g, req)
		g.Revision++
	case "node.noted":
		var req graphstore.NoteRequest
		if err := json.Unmarshal(body, &req); err != nil {
			return g, d, err
		}
		g = graphstore.ApplyNote(g, req)
	case "item.revised":
		var req graphstore.ReviseItemRequest
		if err := json.Unmarshal(body, &req); err != nil {
			return g, d, err
		}
		next, ref := graphstore.ReviseDefinition(g, d, req)
		if ref != nil {
			return g, d, ref
		}
		g.Revision++
		d = next
	default:
		return g, d, fmt.Errorf("record kind %q is newer than this program", kind)
	}
	return g, d, nil
}

// apply folds one line, live or replayed, into memory.
func (s *LogStore) apply(r rec) error {
	s.events = append(s.events, graphstore.Event{
		Seq: r.Seq, Kind: r.Kind, ItemID: r.Item, NodeID: r.Node, Revision: r.Rev,
		RequestID: r.Req, Body: string(r.Body),
	})
	if r.Req != "" && r.Res != nil {
		s.reqs[r.Req] = *r.Res
	}
	s.seq = r.Seq
	if r.Kind == "refused" || r.Kind == "format" {
		return nil
	}
	switch r.Kind {
	case "queue.changed":
		var req graphstore.ChangeQueueRequest
		if err := json.Unmarshal(r.Body, &req); err != nil {
			return err
		}
		s.queue = graphstore.ApplyQueueChange(s.queue, req.Change)
		s.queueGraph.Revision = s.queue.Revision
		return nil
	case "queue.transformed":
		var req graphstore.TransformQueueRequest
		if err := json.Unmarshal(r.Body, &req); err != nil {
			return err
		}
		s.queueGraph = graphstore.ApplyTransformQueue(s.queueGraph, req)
		s.queue.Revision++
		s.queueGraph.Revision = s.queue.Revision
		return nil
	case "queue.node.claimed":
		var req graphstore.ClaimQueueNodeRequest
		if err := json.Unmarshal(r.Body, &req); err != nil {
			return err
		}
		s.queueGraph = graphstore.ApplyClaimQueueNode(s.queueGraph, req)
		s.queue.Revision++
		s.queueGraph.Revision = s.queue.Revision
		return nil
	case "queue.node.ended":
		var req graphstore.EndQueueNodeRequest
		if err := json.Unmarshal(r.Body, &req); err != nil {
			return err
		}
		s.queueGraph = graphstore.ApplyEndQueueNode(s.queueGraph, req)
		s.queue.Revision++
		s.queueGraph.Revision = s.queue.Revision
		return nil
	case "queue.node.noted":
		var req graphstore.NoteQueueNodeRequest
		if err := json.Unmarshal(r.Body, &req); err != nil {
			return err
		}
		s.queueGraph = graphstore.ApplyNoteQueueNode(s.queueGraph, req)
		return nil
	case "fact.recorded":
		var req graphstore.RecordFactRequest
		if err := json.Unmarshal(r.Body, &req); err != nil {
			return err
		}
		s.facts[[2]string{req.Kind, req.Subject}] = graphstore.Fact{Kind: req.Kind, Subject: req.Subject, Value: req.Value, Seq: r.Seq}
		return nil
	}
	g, d, err := applyItemRec(s.graphs[r.Item], s.defs[r.Item], r.Kind, r.Body)
	if err != nil {
		return err
	}
	if r.Kind == "item.created" {
		var next int64
		for _, it := range s.queue.Items {
			if it.Rank >= next {
				next = it.Rank + 1
			}
		}
		s.queue.Items = append(s.queue.Items, graphstore.QueueItem{ItemID: r.Item, Rank: next})
	}
	s.graphs[r.Item], s.defs[r.Item] = g, d
	s.hist[r.Item] = append(s.hist[r.Item], histRec{kind: r.Kind, rev: g.Revision, body: r.Body})
	return nil
}

func (s *LogStore) file(name string) (*logFile, error) {
	if lf, ok := s.files[name]; ok {
		return lf, nil
	}
	path := filepath.Join(s.dir, name)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	lf := &logFile{f: f, size: st.Size()}
	if lf.size == 0 {
		hdr := encodeLine(rec{Kind: "format", Body: json.RawMessage(fmt.Sprintf(`{"format":%d,"log":%q}`, logFormat, name))})
		if err := lf.write(hdr); err != nil {
			_ = f.Close()
			return nil, err
		}
	}
	s.files[name] = lf
	return lf, nil
}

// write appends one line with a single write call. A short or failed write is cut back
// to the length before it, so a full disk leaves the log as it was.
func (lf *logFile) write(line []byte) error {
	n, err := lf.f.Write(line)
	if err != nil || n != len(line) {
		if n > 0 {
			_ = lf.f.Truncate(lf.size)
		}
		if err == nil {
			err = errors.New("short write")
		}
		return err
	}
	lf.size += int64(n)
	return nil
}

// Close closes the log files.
func (s *LogStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var first error
	for _, lf := range s.files {
		if err := lf.f.Close(); err != nil && first == nil {
			first = err
		}
	}
	s.files = map[string]*logFile{}
	return first
}

func (s *LogStore) broadcast() {
	close(s.wake)
	s.wake = make(chan struct{})
}

// commit appends one line to log and folds it into memory.
func (s *LogStore) commit(log string, r rec, res graphstore.Result) (graphstore.Result, error) {
	r.Seq = s.seq + 1
	res.Seq = r.Seq
	r.Res = &res
	lf, err := s.file(log)
	if err != nil {
		return graphstore.Result{}, err
	}
	if err := lf.write(encodeLine(r)); err != nil {
		return graphstore.Result{}, err
	}
	// The line is on disk; folding it into memory cannot fail on what the checks passed.
	if err := s.apply(r); err != nil {
		return graphstore.Result{}, err
	}
	return res, nil
}

func (s *LogStore) logOf(item string) string {
	if _, ok := s.graphs[item]; ok {
		return itemLogName(item)
	}
	return queueLogName
}

func (s *LogStore) refuse(item string, node graphstore.NodeID, rev int64, req string, ref *graphstore.Refusal) (graphstore.Result, error) {
	ref.Revision = rev
	body, _ := json.Marshal(ref)
	return s.commit(s.logOf(item), rec{Kind: "refused", Item: item, Node: node, Rev: rev, Req: req, Body: body},
		graphstore.Result{Revision: rev, Refusal: ref})
}

func (s *LogStore) accept(kind, log, item string, node graphstore.NodeID, rev int64, req string, body any) (graphstore.Result, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return graphstore.Result{}, err
	}
	return s.commit(log, rec{Kind: kind, Item: item, Node: node, Rev: rev, Req: req, Body: raw},
		graphstore.Result{Applied: true, Revision: rev})
}

// write runs one call under the lock, answering a request id applied before with its
// first answer.
func (s *LogStore) write(requestID string, fn func() (graphstore.Result, error)) (graphstore.Result, error) {
	if requestID == "" {
		return graphstore.Result{}, graphstore.ErrNoRequestID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if prior, ok := s.reqs[requestID]; ok {
		return prior, nil
	}
	res, err := fn()
	if err == nil {
		s.broadcast()
	}
	return res, err
}

func (s *LogStore) noSuchItem(item string, node graphstore.NodeID, req string) (graphstore.Result, error) {
	return s.refuse(item, node, 0, req, &graphstore.Refusal{Reason: graphstore.ReasonNoSuchItem, Detail: fmt.Sprintf("item %q does not exist", item)})
}

// Transform implements graphstore.Store.
func (s *LogStore) Transform(_ context.Context, req graphstore.TransformRequest) (graphstore.Result, error) {
	return s.write(req.RequestID, func() (graphstore.Result, error) {
		g, ok := s.graphs[req.ItemID]
		if !ok {
			return s.noSuchItem(req.ItemID, "", req.RequestID)
		}
		if ref := graphstore.CheckTransform(g, req, s.policy); ref != nil {
			return s.refuse(req.ItemID, "", g.Revision, req.RequestID, ref)
		}
		return s.accept("graph.transformed", itemLogName(req.ItemID), req.ItemID, "", g.Revision+1, req.RequestID, req)
	})
}

// Claim implements graphstore.Store.
func (s *LogStore) Claim(_ context.Context, req graphstore.ClaimRequest) (graphstore.Result, error) {
	return s.write(req.RequestID, func() (graphstore.Result, error) {
		g, ok := s.graphs[req.ItemID]
		if !ok {
			return s.noSuchItem(req.ItemID, req.NodeID, req.RequestID)
		}
		var lanes map[string]graphstore.NodeRef
		if req.Lane != "" {
			lanes = graphstore.QueueLanesInUse(s.queueGraph, graphstore.LanesInUse(s.graphs))
		}
		if ref := graphstore.CheckClaim(g, req, lanes); ref != nil {
			return s.refuse(req.ItemID, req.NodeID, g.Revision, req.RequestID, ref)
		}
		return s.accept("node.claimed", itemLogName(req.ItemID), req.ItemID, req.NodeID, g.Revision+1, req.RequestID, req)
	})
}

// End implements graphstore.Store.
func (s *LogStore) End(_ context.Context, req graphstore.EndRequest) (graphstore.Result, error) {
	return s.write(req.RequestID, func() (graphstore.Result, error) {
		g, ok := s.graphs[req.ItemID]
		if !ok {
			return s.noSuchItem(req.ItemID, req.NodeID, req.RequestID)
		}
		if ref := graphstore.CheckEnd(g, req); ref != nil {
			return s.refuse(req.ItemID, req.NodeID, g.Revision, req.RequestID, ref)
		}
		return s.accept("node.ended", itemLogName(req.ItemID), req.ItemID, req.NodeID, g.Revision+1, req.RequestID, req)
	})
}

// Note implements graphstore.Store.
func (s *LogStore) Note(_ context.Context, req graphstore.NoteRequest) (graphstore.Result, error) {
	return s.write(req.RequestID, func() (graphstore.Result, error) {
		g, ok := s.graphs[req.ItemID]
		if !ok {
			return s.noSuchItem(req.ItemID, req.NodeID, req.RequestID)
		}
		if ref := graphstore.CheckNote(g, req); ref != nil {
			return s.refuse(req.ItemID, req.NodeID, g.Revision, req.RequestID, ref)
		}
		return s.accept("node.noted", itemLogName(req.ItemID), req.ItemID, req.NodeID, g.Revision, req.RequestID, req)
	})
}

// CreateItem implements graphstore.Store.
func (s *LogStore) CreateItem(_ context.Context, req graphstore.CreateItemRequest) (graphstore.Result, error) {
	return s.write(req.RequestID, func() (graphstore.Result, error) {
		if !idPattern.MatchString(req.ItemID) {
			return s.refuse(req.ItemID, "", 0, req.RequestID, &graphstore.Refusal{Reason: graphstore.ReasonMalformed, Detail: "an item has an id of letters, digits, dot, dash and underscore"})
		}
		if g, ok := s.graphs[req.ItemID]; ok {
			return s.refuse(req.ItemID, "", g.Revision, req.RequestID, &graphstore.Refusal{Reason: graphstore.ReasonItemExists, Detail: fmt.Sprintf("item %q exists", req.ItemID)})
		}
		return s.accept("item.created", itemLogName(req.ItemID), req.ItemID, "", 1, req.RequestID, req)
	})
}

// ReviseItem implements graphstore.Store.
func (s *LogStore) ReviseItem(_ context.Context, req graphstore.ReviseItemRequest) (graphstore.Result, error) {
	return s.write(req.RequestID, func() (graphstore.Result, error) {
		g, ok := s.graphs[req.ItemID]
		if !ok {
			return s.noSuchItem(req.ItemID, "", req.RequestID)
		}
		if ref := graphstore.CheckStale(g, req.Base); ref != nil {
			return s.refuse(req.ItemID, "", g.Revision, req.RequestID, ref)
		}
		if _, ref := graphstore.ReviseDefinition(g, s.defs[req.ItemID], req); ref != nil {
			return s.refuse(req.ItemID, req.By, g.Revision, req.RequestID, ref)
		}
		return s.accept("item.revised", itemLogName(req.ItemID), req.ItemID, "", g.Revision+1, req.RequestID, req)
	})
}

// ChangeQueue implements graphstore.Store.
func (s *LogStore) ChangeQueue(_ context.Context, req graphstore.ChangeQueueRequest) (graphstore.Result, error) {
	return s.write(req.RequestID, func() (graphstore.Result, error) {
		if ref := graphstore.CheckQueueChange(s.queue, s.graphs, req); ref != nil {
			return s.refuse("", "", s.queue.Revision, req.RequestID, ref)
		}
		nq := graphstore.ApplyQueueChange(s.queue, req.Change)
		return s.accept("queue.changed", queueLogName, "", "", nq.Revision, req.RequestID, req)
	})
}

// TransformQueue implements graphstore.Store.
func (s *LogStore) TransformQueue(_ context.Context, req graphstore.TransformQueueRequest) (graphstore.Result, error) {
	return s.write(req.RequestID, func() (graphstore.Result, error) {
		qg := s.queueGraph
		qg.Revision = s.queue.Revision
		if ref := graphstore.CheckTransformQueue(qg, req, s.policy); ref != nil {
			return s.refuse("", "", s.queue.Revision, req.RequestID, ref)
		}
		return s.accept("queue.transformed", queueLogName, "", "", s.queue.Revision+1, req.RequestID, req)
	})
}

// ClaimQueueNode implements graphstore.Store.
func (s *LogStore) ClaimQueueNode(_ context.Context, req graphstore.ClaimQueueNodeRequest) (graphstore.Result, error) {
	return s.write(req.RequestID, func() (graphstore.Result, error) {
		qg := s.queueGraph
		qg.Revision = s.queue.Revision
		var lanes map[string]graphstore.NodeRef
		if req.Lane != "" {
			lanes = graphstore.QueueLanesInUse(qg, graphstore.LanesInUse(s.graphs))
		}
		if ref := graphstore.CheckClaimQueueNode(qg, req, lanes); ref != nil {
			return s.refuse("", req.NodeID, s.queue.Revision, req.RequestID, ref)
		}
		return s.accept("queue.node.claimed", queueLogName, "", req.NodeID, s.queue.Revision+1, req.RequestID, req)
	})
}

// EndQueueNode implements graphstore.Store.
func (s *LogStore) EndQueueNode(_ context.Context, req graphstore.EndQueueNodeRequest) (graphstore.Result, error) {
	return s.write(req.RequestID, func() (graphstore.Result, error) {
		qg := s.queueGraph
		qg.Revision = s.queue.Revision
		if ref := graphstore.CheckEndQueueNode(qg, req); ref != nil {
			return s.refuse("", req.NodeID, s.queue.Revision, req.RequestID, ref)
		}
		return s.accept("queue.node.ended", queueLogName, "", req.NodeID, s.queue.Revision+1, req.RequestID, req)
	})
}

// NoteQueueNode implements graphstore.Store.
func (s *LogStore) NoteQueueNode(_ context.Context, req graphstore.NoteQueueNodeRequest) (graphstore.Result, error) {
	return s.write(req.RequestID, func() (graphstore.Result, error) {
		qg := s.queueGraph
		qg.Revision = s.queue.Revision
		if ref := graphstore.CheckNoteQueueNode(qg, req); ref != nil {
			return s.refuse("", req.NodeID, s.queue.Revision, req.RequestID, ref)
		}
		return s.accept("queue.node.noted", queueLogName, "", req.NodeID, s.queue.Revision, req.RequestID, req)
	})
}

// RecordFact implements graphstore.Store.
func (s *LogStore) RecordFact(_ context.Context, req graphstore.RecordFactRequest) (graphstore.Result, error) {
	return s.write(req.RequestID, func() (graphstore.Result, error) {
		if ref := graphstore.CheckFactKind(s.policy, req.Kind); ref != nil {
			return s.refuse("", "", 0, req.RequestID, ref)
		}
		if ref := graphstore.ValidateTrunkFact(req.Kind, req.Subject, req.Value); ref != nil {
			return s.refuse("", "", 0, req.RequestID, ref)
		}
		return s.accept("fact.recorded", queueLogName, "", "", 0, req.RequestID, req)
	})
}

// ReadItem implements graphstore.Store. An earlier revision is folded again from the
// item's own records, so the store holds no per-revision copy.
func (s *LogStore) ReadItem(_ context.Context, itemID string, revision int64) (graphstore.ItemView, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	g, ok := s.graphs[itemID]
	if !ok {
		return graphstore.ItemView{}, graphstore.ErrNoSuchItem
	}
	d := s.defs[itemID]
	if revision > 0 && revision != g.Revision {
		if revision > g.Revision {
			return graphstore.ItemView{}, graphstore.ErrNoSuchRevision
		}
		var err error
		g, d = graphstore.Graph{}, graphstore.Definition{}
		for _, h := range s.hist[itemID] {
			if h.kind == "node.noted" && g.Revision == revision {
				break
			}
			if h.kind != "node.noted" && h.rev > revision {
				break
			}
			if g, d, err = applyItemRec(g, d, h.kind, h.body); err != nil {
				return graphstore.ItemView{}, err
			}
		}
	}
	return graphstore.ItemView{ItemID: itemID, Definition: d, Graph: g.Clone(), Revision: g.Revision, Seq: s.seq}, nil
}

// ListReadyNodes implements graphstore.Store.
func (s *LogStore) ListReadyNodes(_ context.Context, limit int) ([]graphstore.ReadyNode, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return graphstore.ReadyNodes(s.queue, s.graphs, limit), nil
}

// ReadQueue implements graphstore.Store.
func (s *LogStore) ReadQueue(_ context.Context) (graphstore.Queue, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	q := s.queue
	q.Items = graphstore.OrderedItems(q)
	q.Edges = append([]graphstore.QueueEdge(nil), q.Edges...)
	for _, id := range s.queueGraph.NodeIDs() {
		q.Nodes = append(q.Nodes, s.queueGraph.Nodes[id].Clone())
	}
	q.NodeEdges = append([]graphstore.Edge(nil), s.queueGraph.Edges...)
	q.LanesInUse = graphstore.QueueLanesInUse(s.queueGraph, graphstore.LanesInUse(s.graphs))
	q.Seq = s.seq
	for _, f := range s.facts {
		q.Facts = append(q.Facts, f)
	}
	sort.Slice(q.Facts, func(i, j int) bool { return q.Facts[i].Seq < q.Facts[j].Seq })
	return q, nil
}

// EventsSince implements graphstore.Store.
func (s *LogStore) EventsSince(_ context.Context, seq int64, limit int) ([]graphstore.Event, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if seq < 0 {
		seq = 0
	}
	if seq >= int64(len(s.events)) {
		return nil, nil
	}
	out := s.events[seq:]
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return append([]graphstore.Event(nil), out...), nil
}

// Head implements graphstore.Store.
func (s *LogStore) Head(_ context.Context) (int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.seq, nil
}

// WaitPast implements graphstore.Store.
func (s *LogStore) WaitPast(ctx context.Context, seq int64) (int64, error) {
	for {
		s.mu.RLock()
		head, wake := s.seq, s.wake
		s.mu.RUnlock()
		if head > seq {
			return head, nil
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-wake:
		}
	}
}

// ReadEventsDir is the direct reader of Section 5.4: it takes the complete, checked
// lines of every log in dir, with no writer and no lock, ignores an incomplete last line,
// and returns the events above since in order, stopping at the first missing sequence
// number (a later line in one log may be visible before an earlier one in another).
func ReadEventsDir(dir string, since int64) (events []graphstore.Event, stoppedAtGap bool, err error) {
	names, err := listLogs(dir)
	if err != nil {
		return nil, false, err
	}
	var all []rec
	for _, n := range names {
		sc, err := scanLog(dir, n, false, nil)
		if err != nil {
			return nil, false, err
		}
		for _, l := range sc.lines {
			if l.rec.Seq > 0 {
				all = append(all, l.rec)
			}
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Seq < all[j].Seq })
	next := int64(1)
	for _, r := range all {
		if r.Seq != next {
			return events, true, nil
		}
		next++
		if r.Seq > since {
			events = append(events, graphstore.Event{Seq: r.Seq, Kind: r.Kind, ItemID: r.Item, NodeID: r.Node, Revision: r.Rev, RequestID: r.Req, Body: string(r.Body)})
		}
	}
	return events, false, nil
}

// ReadItemLog is the direct item-log reader: the complete lines of one item's log as
// decoded records (kind, revision, request id), with no writer and no lock.
func ReadItemLog(dir, itemID string) ([]graphstore.Event, error) {
	sc, err := scanLog(dir, itemLogName(itemID), false, nil)
	if err != nil {
		return nil, err
	}
	var out []graphstore.Event
	for _, l := range sc.lines {
		if l.rec.Seq > 0 {
			out = append(out, graphstore.Event{Seq: l.rec.Seq, Kind: l.rec.Kind, ItemID: l.rec.Item, NodeID: l.rec.Node, Revision: l.rec.Rev, RequestID: l.rec.Req})
		}
	}
	return out, nil
}
