package docintake

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/docquestions"
	"github.com/mschulkind-oss/tillr/vantage"
)

// The planner's question reader lives in .../vantage, not here, because the board and the
// planner must answer "what is still open" from one reader: a second parser beside this one
// is a second answer, and documents that number their questions already produced one
// disagreement. The aliases below keep the planner's own vocabulary — `Question`,
// `QuestionSource`, `VantageQuestions` — reading here as it always has, while the code that
// runs `vantage-check index --format json` and parses it has one home.

// Question is one question Vantage's index reports for a design document.
type Question = vantage.Question

// DocumentQuestions is one design document's answer: whether the tree holds it and what the
// index reports it asks.
type DocumentQuestions = vantage.DocumentQuestions

// QuestionSource answers, for a design document an item names, whether the tree holds it and
// what questions it carries.
type QuestionSource = vantage.QuestionSource

// VantageQuestions is the production QuestionSource: the tree decides whether a document is
// there, and Vantage's index decides what it asks.
type VantageQuestions = vantage.VantageQuestions

// VantageIndex is what `vantage-check index --format json` reported for one tree.
type VantageIndex = vantage.VantageIndex

// QuestionAnswered is the one state that settles a question.
const QuestionAnswered = vantage.QuestionAnswered

// StageRoleReady is the stage role of a DECIDED (ready) design document.
const StageRoleReady = vantage.StageRoleReady

// IndexTimeout bounds the index command.
const IndexTimeout = vantage.IndexTimeout

// DefaultIndexCommand is the program that answers Vantage's index.
var DefaultIndexCommand = vantage.DefaultIndexCommand

// ReadVantageIndex runs the index command over root and answers the questions it reports.
func ReadVantageIndex(ctx context.Context, root string, command []string) VantageIndex {
	return vantage.ReadVantageIndex(ctx, root, command)
}

// FirstUnanswered answers the first question in the document's own order that is not
// settled, and whether there is one.
func FirstUnanswered(questions []Question) (Question, bool) {
	return vantage.FirstUnanswered(questions)
}

func WithoutQuestions(questions []Question, ids []string) []Question {
	return vantage.WithoutQuestions(questions, ids)
}

// QuestionsIndexFile is where the loop saves its last valid Vantage index for reuse at the
// same trunk SHA.
func QuestionsIndexFile(root string) string {
	return filepath.Join(drainmodel.LoopDir(root), "questions-index.json")
}

type savedQuestionsIndex struct {
	TrunkSHA string          `json:"trunk_sha"`
	Command  string          `json:"command,omitempty"`
	Index    json.RawMessage `json:"index"`
}

// LoadSavedQuestionsIndex reads the loop's saved question index when it matches trunkSHA
// (and command, when requireCommandMatch is true) and parses as a valid index.
func LoadSavedQuestionsIndex(root, trunkSHA string, command []string, requireCommandMatch bool) (*VantageQuestions, bool) {
	if trunkSHA == "" {
		return nil, false
	}
	q, sha, _, ok := LoadSavedQuestionsIndexAny(root, command, requireCommandMatch)
	if !ok || sha != trunkSHA {
		return nil, false
	}
	return q, true
}

// LoadSavedQuestionsIndexAny reads the saved index at whatever trunk SHA it was read at,
// answering that SHA and the file's modification time as the moment it was read. It never
// starts the index command.
func LoadSavedQuestionsIndexAny(root string, command []string, requireCommandMatch bool) (*VantageQuestions, string, time.Time, bool) {
	path := QuestionsIndexFile(root)
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, "", time.Time{}, false
	}
	var saved savedQuestionsIndex
	if err := json.Unmarshal(raw, &saved); err != nil {
		return nil, "", time.Time{}, false
	}
	if saved.TrunkSHA == "" {
		return nil, "", time.Time{}, false
	}
	if requireCommandMatch && saved.Command != vantage.IndexCommandName(command) {
		return nil, "", time.Time{}, false
	}
	idx := vantage.ParseIndex(saved.Index, path)
	if _, err := idx.Questions(""); err != nil {
		return nil, "", time.Time{}, false
	}
	var readAt time.Time
	if info, err := os.Stat(path); err == nil {
		readAt = info.ModTime()
	}
	return vantage.Preloaded(root, idx), saved.TrunkSHA, readAt, true
}

// SaveQuestionsIndex atomically writes a valid question index beside the loop's records,
// tagged with the trunk SHA it was read at.
func SaveQuestionsIndex(root, trunkSHA string, command []string, raw []byte) error {
	if trunkSHA == "" {
		return nil
	}
	idx := vantage.ParseIndex(raw, vantage.IndexCommandName(command))
	if _, err := idx.Questions(""); err != nil {
		return err
	}
	payload, err := json.Marshal(savedQuestionsIndex{
		TrunkSHA: trunkSHA,
		Command:  vantage.IndexCommandName(command),
		Index:    json.RawMessage(raw),
	})
	if err != nil {
		return err
	}
	return writeQuestionsIndexAtomic(QuestionsIndexFile(root), payload)
}

func writeQuestionsIndexAtomic(path string, payload []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "questions-index-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

type SavedVantageQuestions struct {
	root     string
	trunkSHA string
	command  []string
	// lastGood answers the index the loop last read successfully, at any trunk SHA. It
	// never starts the index command.
	lastGood         func() *VantageQuestions
	isRefreshing     func() bool
	onLoad           func(trunkSHA string, q *VantageQuestions)
	allowInitialSync bool

	mu     sync.Mutex
	loaded *VantageQuestions
}

// NewSavedQuestions answers questions from an index that is already read: the saved file at
// trunkSHA, else lastGood (possibly older), else a refusal the planner turns into
// questions-unknown. It starts no subprocess; the loop refreshes the index elsewhere.
func NewSavedQuestions(root, trunkSHA string, command []string, lastGood func() *VantageQuestions) QuestionSource {
	return &SavedVantageQuestions{root: root, trunkSHA: trunkSHA, command: command, lastGood: lastGood}
}

// NewSavedQuestionsInitialSync is like NewSavedQuestions, but performs a synchronous initial
// read when no saved index exists yet and no background refresh is in flight.
func NewSavedQuestionsInitialSync(root, trunkSHA string, command []string, lastGood func() *VantageQuestions, isRefreshing func() bool, onLoad func(trunkSHA string, q *VantageQuestions)) QuestionSource {
	return &SavedVantageQuestions{root: root, trunkSHA: trunkSHA, command: command, lastGood: lastGood, isRefreshing: isRefreshing, onLoad: onLoad, allowInitialSync: true}
}

// ErrNoIndexYet is the refusal of a pass that has no questions index to plan with.
var ErrNoIndexYet = errors.New("no question index has been read yet")

func (s *SavedVantageQuestions) RootDir() string { return s.root }

func (s *SavedVantageQuestions) DocumentPresence(path string) (DocumentQuestions, error) {
	return (&VantageQuestions{Root: s.root}).DocumentPresence(path)
}

func (s *SavedVantageQuestions) ensure() *VantageQuestions {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loaded != nil {
		return s.loaded
	}
	if preloaded, ok := LoadSavedQuestionsIndex(s.root, s.trunkSHA, s.command, true); ok {
		s.loaded = preloaded
		return s.loaded
	}
	// Not memoized: a refresh that finishes later replaces what this answers.
	if s.lastGood != nil {
		if q := s.lastGood(); q != nil {
			return q
		}
	}
	if !s.allowInitialSync || (s.isRefreshing != nil && s.isRefreshing()) {
		return vantage.Preloaded(s.root, vantage.IndexError(ErrNoIndexYet))
	}
	var raw []byte
	var idx VantageIndex
	if len(s.command) > 0 {
		var err error
		raw, err = vantage.RunIndexCommand(context.Background(), s.root, s.command)
		if err != nil {
			s.loaded = vantage.Preloaded(s.root, vantage.IndexError(err))
			return s.loaded
		}
		idx = vantage.ParseIndex(raw, vantage.IndexCommandName(s.command))
		if _, err := idx.Questions(""); err != nil {
			s.loaded = vantage.Preloaded(s.root, idx)
			return s.loaded
		}
	} else {
		idx = docquestions.ReadTree(s.root)
		if err := idx.Err(); err != nil {
			s.loaded = vantage.Preloaded(s.root, idx)
			return s.loaded
		}
		raw, _ = idx.MarshalJSON()
	}
	if s.trunkSHA != "" && len(raw) > 0 {
		_ = SaveQuestionsIndex(s.root, s.trunkSHA, s.command, raw)
	}
	s.loaded = vantage.Preloaded(s.root, idx)
	if s.onLoad != nil {
		s.onLoad(s.trunkSHA, s.loaded)
	}
	return s.loaded
}

func (s *SavedVantageQuestions) Document(path string) (DocumentQuestions, error) {
	present, err := s.DocumentPresence(path)
	if err != nil || !present.Present {
		return present, err
	}
	return s.ensure().Document(path)
}

// StageRole reports the stage role of path from the saved index, like the live tree does.
func (s *SavedVantageQuestions) StageRole(path string) (string, error) {
	return s.ensure().StageRole(path)
}

// DesignUnansweredQuestions lists path's own and dependency-fragment unanswered questions
// from the saved index.
func (s *SavedVantageQuestions) DesignUnansweredQuestions(path string) ([]Question, error) {
	return s.ensure().DesignUnansweredQuestions(path)
}

func (s *SavedVantageQuestions) Done(path string) (bool, error) {
	return s.ensure().Done(path)
}

func (s *SavedVantageQuestions) Command() []string {
	if s == nil {
		return nil
	}
	return s.command
}

func (s *SavedVantageQuestions) LoadedIndex() (vantage.VantageIndex, bool) {
	if s == nil {
		return vantage.VantageIndex{}, false
	}
	s.mu.Lock()
	loaded := s.loaded
	s.mu.Unlock()
	if loaded != nil {
		return loaded.LoadedIndex()
	}
	if preloaded, ok := LoadSavedQuestionsIndex(s.root, s.trunkSHA, s.command, true); ok {
		return preloaded.LoadedIndex()
	}
	if s.lastGood != nil {
		if q := s.lastGood(); q != nil {
			return q.LoadedIndex()
		}
	}
	return vantage.VantageIndex{}, false
}

func (s *SavedVantageQuestions) SyncIndexHint() ([]string, vantage.VantageIndex, bool) {
	if s == nil {
		return nil, vantage.VantageIndex{}, false
	}
	idx, ok := s.ensure().LoadedIndex()
	return s.command, idx, ok
}
