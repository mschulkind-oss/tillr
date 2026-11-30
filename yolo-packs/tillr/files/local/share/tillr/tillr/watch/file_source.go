package watch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// DefaultMaxScanBytes bounds the backlog a file source reads when it attaches
// and the bytes of observations it retains: 4 MiB.
const DefaultMaxScanBytes int64 = 4 << 20

// CursorSource is an ObservationSource that begins each evaluation pass itself
// and can resume from the cursor a previous process persisted.
type CursorSource interface {
	// BeginPass reads the source once so every ReadWindow of the pass serves
	// the same snapshot. restored is the persisted cursor when has is true; now
	// is the pass clock, which stamps records that carry no timestamp.
	BeginPass(restored SourceCursor, has bool, now time.Time)
	// PassCursor is the full cursor (byte offset, device, inode) after the
	// pass's scan, for persisting in source_cursors.
	PassCursor() SourceCursor
}

// NotReadySource reports why a source cannot be read yet, or "" when it can.
type NotReadySource interface {
	NotReady() string
}

// NoticeSource sends one-line operator notices (rotation, malformed lines).
type NoticeSource interface {
	SetNoticeSink(func(string))
}

type fileFormat int

const (
	formatJSONL fileFormat = iota
	formatLog
)

type fileRecord struct {
	obs  Observation
	size int64
}

// FileSource tails an appended file as an ObservationSource: newline-delimited
// JSON (NewJSONLSource) or plain text lines (NewLogSource). An observation's
// Seq is the byte offset just past its line, so it is monotonic within an
// epoch and stable across restarts. It never writes the file it reads.
type FileSource struct {
	path        string
	format      fileFormat
	kindField   string
	tsField     string
	match       *regexp.Regexp
	lineKind    string
	maxScan     int64
	mu          sync.Mutex
	inPass      bool
	initialized bool
	epoch       int64
	offset      int64
	dev, ino    uint64
	lineNo      int64 // lines consumed so far; valid while lineKnown
	lineKnown   bool
	records     []fileRecord
	retained    int64
	rewind      bool
	checks      []ReadCheckpoint
	pending     int // malformed lines found by the latest scan
	noticedEnd  int64
	noticedEp   int64
	rotatedEp   int64
	sink        func(string)
}

// NewJSONLSource builds a source for `[rule.source] type = "jsonl"`; relative
// paths resolve against root.
func NewJSONLSource(root string, cfg map[string]any) (*FileSource, error) {
	s, err := newFileSource(root, cfg, formatJSONL)
	if err != nil {
		return nil, err
	}
	s.kindField, _ = cfg["kind_field"].(string)
	s.tsField, _ = cfg["ts_field"].(string)
	return s, nil
}

// NewLogSource builds a source for `[rule.source] type = "log"`.
func NewLogSource(root string, cfg map[string]any) (*FileSource, error) {
	s, err := newFileSource(root, cfg, formatLog)
	if err != nil {
		return nil, err
	}
	s.lineKind, _ = cfg["line_kind"].(string)
	if s.lineKind == "" {
		s.lineKind = "line"
	}
	if pat, _ := cfg["match"].(string); pat != "" {
		if s.match, err = regexp.Compile(pat); err != nil {
			return nil, fmt.Errorf("match: %w", err)
		}
	}
	return s, nil
}

func newFileSource(root string, cfg map[string]any, format fileFormat) (*FileSource, error) {
	path, _ := cfg["path"].(string)
	if path == "" {
		return nil, fmt.Errorf("path: required")
	}
	if !filepath.IsAbs(path) && root != "" {
		path = filepath.Join(root, path)
	}
	max := DefaultMaxScanBytes
	if n, ok := cfg["max_scan_bytes"].(int64); ok && n > 0 {
		max = n
	}
	return &FileSource{path: filepath.Clean(path), format: format, maxScan: max}, nil
}

// SetNoticeSink sets where rotation and malformed-line notices go.
func (s *FileSource) SetNoticeSink(f func(string)) {
	s.mu.Lock()
	s.sink = f
	s.mu.Unlock()
}

// NotReady answers "source not ready: ..." while the file is missing or
// unreadable.
func (s *FileSource) NotReady() string {
	if _, err := os.Stat(s.path); err != nil {
		if os.IsNotExist(err) {
			return "source not ready: missing " + s.path
		}
		return "source not ready: " + err.Error()
	}
	return ""
}

// WatchTargets names the file; the wake loop watches its parent directory so a
// creation wakes it as well as an append.
func (s *FileSource) WatchTargets() ([]string, time.Duration) { return []string{s.path}, 0 }

// Project has no sidecar projections for a file.
func (s *FileSource) Project(context.Context, []string) (map[string]any, error) { return nil, nil }

// BeginPass scans the file once for the pass.
func (s *FileSource) BeginPass(restored SourceCursor, has bool, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if has && (!s.initialized || s.epoch != restored.Epoch || s.offset != restored.ByteOffset ||
		s.dev != restored.Dev || s.ino != restored.Ino) {
		// Another process moved the persisted cursor: resume from it.
		s.reset()
		s.initialized = true
		s.epoch, s.offset, s.dev, s.ino = restored.Epoch, restored.ByteOffset, restored.Dev, restored.Ino
		s.lineKnown = false
		s.rewind = true
		s.checks = append([]ReadCheckpoint(nil), restored.Checkpoints...)
	}
	s.scan(now)
	s.inPass = true
}

// PassCursor answers the cursor as of the latest scan.
func (s *FileSource) PassCursor() SourceCursor {
	s.mu.Lock()
	defer s.mu.Unlock()
	return SourceCursor{Epoch: s.epoch, Seq: s.offset, ByteOffset: s.offset, Dev: s.dev, Ino: s.ino, ReplayEpoch: true, Checkpoints: append([]ReadCheckpoint{}, s.checks...)}
}

func (s *FileSource) reset() {
	s.records, s.retained, s.pending, s.checks = nil, 0, 0, nil
	s.lineNo, s.lineKnown = 0, true
}

// ReadWindow returns the retained observations of the kinds asked for.
func (s *FileSource) ReadWindow(_ context.Context, _ int64, kinds []string) ([]Observation, SourceCursor, SkippedLines, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.inPass {
		s.scan(time.Now())
	}
	skipped := s.pending
	s.pending = 0
	out := make([]Observation, 0, len(s.records))
	for _, r := range s.records {
		if len(kinds) == 0 || containsString(kinds, r.obs.Kind) {
			out = append(out, r.obs)
		}
	}
	return out, SourceCursor{Epoch: s.epoch, Seq: s.offset, ByteOffset: s.offset, Dev: s.dev, Ino: s.ino, ReplayEpoch: true, Checkpoints: append([]ReadCheckpoint{}, s.checks...)}, skipped, nil
}

func containsString(list []string, s string) bool {
	for _, e := range list {
		if e == s {
			return true
		}
	}
	return false
}

func (s *FileSource) notice(msg string) {
	if s.sink != nil {
		s.sink(msg)
	}
}

// scan advances the source to the file's current end. Callers hold mu.
func (s *FileSource) scan(clock time.Time) {
	if !s.initialized {
		s.initialized = true
		s.epoch = 1
		s.lineKnown = true
	}
	if s.epoch == 0 {
		s.epoch = 1
	}
	fi, err := os.Stat(s.path)
	if err != nil {
		return // NotReady reports why; the cursor stays where it was
	}
	dev, ino := statIDs(fi)
	size := fi.Size()
	if (s.ino != 0 && (dev != s.dev || ino != s.ino)) || size < s.offset {
		s.epoch++
		s.offset = 0
		s.reset()
		if s.epoch > s.rotatedEp {
			s.rotatedEp = s.epoch
			s.notice(fmt.Sprintf("tillr watch: source rotated: %s (epoch %d)", s.path, s.epoch))
		}
	}
	s.dev, s.ino = dev, ino
	begin := s.offset
	align := false
	if s.rewind {
		// Resuming from a persisted cursor: re-read the capped tail before it
		// so window patterns still see the recent records.
		s.rewind = false
		if begin > s.maxScan {
			begin -= s.maxScan
			align = true
			s.lineKnown = false
		} else {
			begin = 0
			keep := s.checks
			s.reset()
			s.checks = keep
		}
	}
	if size-begin > s.maxScan {
		begin = size - s.maxScan
		align = true
		s.lineKnown = false
	}
	if size == begin {
		return
	}
	f, err := os.Open(s.path)
	if err != nil {
		return
	}
	defer f.Close()
	readFrom := begin
	if align && begin > 0 {
		readFrom = begin - 1
	}
	if _, err := f.Seek(readFrom, io.SeekStart); err != nil {
		return
	}
	data, err := io.ReadAll(io.LimitReader(f, size-readFrom))
	if err != nil {
		return
	}
	pos := readFrom
	if align && begin > 0 {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			// The window holds no line boundary yet; wait for one.
			s.offset = begin
			return
		}
		data = data[i+1:]
		pos += int64(i) + 1
	}
	now := clock.UnixMilli()
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break // an incomplete trailing line holds the offset
		}
		line := data[:i]
		data = data[i+1:]
		pos += int64(i) + 1
		s.lineNo++
		s.consume(line, pos, now)
	}
	s.offset = pos
	if last := len(s.checks) - 1; last < 0 || s.checks[last].Offset < pos {
		s.checks = append(s.checks, ReadCheckpoint{Offset: pos, At: clock.UnixMilli()})
		s.trimCheckpoints()
	}
}

func (s *FileSource) consume(line []byte, end, now int64) {
	line = bytes.TrimSuffix(line, []byte("\r"))
	var obs Observation
	switch s.format {
	case formatJSONL:
		o, ok := s.parseJSONL(line, s.stampFor(end, now))
		if !ok {
			s.skip(end)
			return
		}
		obs = o
	default:
		text := string(line)
		fields := map[string]any{"line": text}
		if s.match != nil {
			m := s.match.FindStringSubmatch(text)
			if m == nil {
				return
			}
			for i, name := range s.match.SubexpNames() {
				if name != "" && i < len(m) {
					fields[name] = m[i]
				}
			}
		}
		obs = Observation{TS: s.stampFor(end, now), Kind: s.lineKind, Fields: fields}
	}
	obs.Seq = end
	size := int64(len(line)) + 1
	s.records = append(s.records, fileRecord{obs: obs, size: size})
	s.retained += size
	for s.retained > s.maxScan && len(s.records) > 1 {
		s.retained -= s.records[0].size
		s.records = s.records[1:]
	}
}

func (s *FileSource) skip(end int64) {
	s.pending++
	if s.epoch == s.noticedEp && end <= s.noticedEnd {
		return
	}
	s.noticedEp, s.noticedEnd = s.epoch, end
	where := s.path + " at byte " + strconv.FormatInt(end, 10)
	if s.lineKnown {
		where = s.path + ":" + strconv.FormatInt(s.lineNo, 10)
	}
	s.notice("tillr watch: skipped malformed jsonl line " + where)
}

func (s *FileSource) parseJSONL(line []byte, now int64) (Observation, bool) {
	var rec map[string]any
	if err := json.Unmarshal(line, &rec); err != nil || rec == nil {
		return Observation{}, false
	}
	kind := ""
	if s.kindField != "" {
		kind, _ = rec[s.kindField].(string)
	} else if kind, _ = rec["kind"].(string); kind == "" {
		kind, _ = rec["record"].(string)
	}
	if kind == "" {
		return Observation{}, false
	}
	ts := now
	if s.tsField != "" {
		if v, present := rec[s.tsField]; present {
			t, ok := parseObservationTime(v)
			if !ok {
				return Observation{}, false
			}
			ts = t
		}
	}
	return Observation{TS: ts, Kind: kind, Fields: rec}, true
}

// parseObservationTime reads an RFC 3339 string or Unix milliseconds.
func parseObservationTime(v any) (int64, bool) {
	switch x := v.(type) {
	case float64:
		return int64(x), true
	case string:
		t, err := time.Parse(time.RFC3339Nano, x)
		if err != nil {
			return 0, false
		}
		return t.UnixMilli(), true
	}
	return 0, false
}

func statIDs(fi os.FileInfo) (dev, ino uint64) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Dev), uint64(st.Ino)
	}
	return 0, 0
}

// stampFor is the time given to a record with no timestamp of its own: the
// pass clock for a new record, or the time of the pass that first read it when
// a restored checkpoint covers it.
func (s *FileSource) stampFor(end, now int64) int64 {
	for _, c := range s.checks {
		if end <= c.Offset {
			return c.At
		}
	}
	return now
}

// maxCheckpoints is a safety cap on the persisted read-time list. The list is
// normally bounded by the rewound tail instead (see trimCheckpoints).
const maxCheckpoints = 4096

// trimCheckpoints drops the checkpoints no re-read can reach: a restart
// re-reads at most maxScan bytes before the offset, so a stretch that ends
// before that is never dated again. Past the safety cap, the adjacent pair
// closest in time merges under the older read time.
func (s *FileSource) trimCheckpoints() {
	cut := 0
	for cut < len(s.checks)-1 && s.checks[cut].Offset <= s.offset-s.maxScan {
		cut++
	}
	s.checks = s.checks[cut:]
	for len(s.checks) > maxCheckpoints {
		best := 0
		for i := 1; i < len(s.checks)-1; i++ {
			if s.checks[i+1].At-s.checks[i].At < s.checks[best+1].At-s.checks[best].At {
				best = i
			}
		}
		s.checks[best+1].At = s.checks[best].At
		s.checks = append(s.checks[:best], s.checks[best+1:]...)
	}
}
