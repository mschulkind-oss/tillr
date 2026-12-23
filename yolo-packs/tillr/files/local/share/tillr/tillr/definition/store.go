package definition

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	StoreKey                 = "store.charter"
	LegacyDefinitionStoreKey = "store.definition"
	SetEvent                 = "store.charter.set"
	LegacySetEvent           = "store.definition.set"
)

func init() {
	for _, kind := range []string{SetEvent, LegacySetEvent} {
		if err := event.Register(kind, "store"); err != nil {
			panic(err)
		}
	}
}

// Record carries the exact file content and its SHA-256 (the hash of those bytes).
// Default is true only when no declaration is recorded. Parsed is the validated
// definition for consumers, omitted from the wire record to avoid two vocabularies.
// See README.md, "A store's definition", for the storage and reader contract.
type Record struct {
	Name    string     `json:"charter"`
	Version int        `json:"version"`
	Content string     `json:"content"`
	SHA256  string     `json:"sha256"`
	Default bool       `json:"default"`
	Parsed  Definition `json:"-"`
}

// UnmarshalJSON accepts the historical "definition" record field as an alias for
// "charter". Marshaling Record always emits the canonical spelling.
func (r *Record) UnmarshalJSON(data []byte) error {
	var wire struct {
		Charter    *string    `json:"charter"`
		Definition *string    `json:"definition"`
		Version    int        `json:"version"`
		Content    string     `json:"content"`
		SHA256     string     `json:"sha256"`
		Default    bool       `json:"default"`
		Parsed     Definition `json:"-"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if wire.Charter != nil && wire.Definition != nil && *wire.Charter != *wire.Definition {
		return errors.New("definition: store declaration has conflicting charter and definition names")
	}
	name := ""
	if wire.Charter != nil {
		name = *wire.Charter
	} else if wire.Definition != nil {
		name = *wire.Definition
	}
	*r = Record{Name: name, Version: wire.Version, Content: wire.Content, SHA256: wire.SHA256, Default: wire.Default, Parsed: wire.Parsed}
	return nil
}

func fromContent(content []byte, isDefault bool) (Record, error) {
	d, err := Read(bytes.NewReader(content))
	if err != nil {
		return Record{}, err
	}
	return Record{Name: d.Name, Version: d.Version, Content: string(content), SHA256: fmt.Sprintf("%x", sha256.Sum256(content)), Default: isDefault, Parsed: d}, nil
}

// ForStore is the shared answer for every utility. It reads one declaration in a
// read transaction, or the embedded Git-landing definition for a legacy store.
// Corrupt declarations fail explicitly; they never fall back to the default.
func ForStore(ctx context.Context, s *store.Store) (Record, error) {
	var result Record
	err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		result, err = ForReader(r)
		return err
	})
	return result, err
}

// ForReader reads the declaration in the caller's transaction, so state validation
// and its write use the same declaration even during a concurrent replacement.
// A nil reader uses the embedded definition for a not-yet-created store.
// Immutable read transactions load it once, including when a consumer calls an
// item helper that reads it again. Writable transactions always reread it.
func ForReader(r *store.Reader) (Record, error) {
	if r == nil {
		return fromEmbeddedGitLean()
	}
	value, err := r.ReadOnce(readerDefinitionKey{}, func() (any, error) {
		return readStore(r)
	})
	if err != nil {
		return Record{}, err
	}
	// The cached declaration is private to the reader; callers still own their
	// copies just as they did before reads were shared.
	rec := value.(Record)
	rec.Parsed.States = slices.Clone(rec.Parsed.States)
	rec.Parsed.Finished = slices.Clone(rec.Parsed.Finished)
	rec.Parsed.Transitions = slices.Clone(rec.Parsed.Transitions)
	rec.Parsed.DecisionMoves = slices.Clone(rec.Parsed.DecisionMoves)
	rec.Parsed.Prerequisites = slices.Clone(rec.Parsed.Prerequisites)
	rec.Parsed.DefaultCriteria = slices.Clone(rec.Parsed.DefaultCriteria)
	rec.Parsed.DocumentPaths = slices.Clone(rec.Parsed.DocumentPaths)
	if rec.Parsed.Kinds != nil {
		kinds := make(map[string]Lifecycle, len(rec.Parsed.Kinds))
		for k, lc := range rec.Parsed.Kinds {
			lc.States = slices.Clone(lc.States)
			lc.Finished = slices.Clone(lc.Finished)
			lc.Transitions = slices.Clone(lc.Transitions)
			lc.DecisionMoves = slices.Clone(lc.DecisionMoves)
			lc.CandidateCheck = slices.Clone(lc.CandidateCheck)
			lc.DefaultCriteria = slices.Clone(lc.DefaultCriteria)
			kinds[k] = lc
		}
		rec.Parsed.Kinds = kinds
	}
	if rec.Parsed.Hooks != nil {
		hooks := *rec.Parsed.Hooks
		hooks.Argv = slices.Clone(hooks.Argv)
		hooks.Names = slices.Clone(hooks.Names)
		rec.Parsed.Hooks = &hooks
	}
	return rec, nil
}

type readerDefinitionKey struct{}

func readStore(r *store.Reader) (Record, error) {
	var raw string
	err := r.QueryRow(`SELECT value FROM meta WHERE key = ?`, StoreKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		err = r.QueryRow(`SELECT value FROM meta WHERE key = ?`, LegacyDefinitionStoreKey).Scan(&raw)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return fromEmbeddedGitLean()
	}
	if err != nil {
		return Record{}, fmt.Errorf("definition: reading store declaration: %w", err)
	}
	var recorded Record
	if err := json.Unmarshal([]byte(raw), &recorded); err != nil {
		return Record{}, fmt.Errorf("definition: decoding store declaration: %w", err)
	}
	if recorded.Name == legacyGitLandingName {
		// A store declaring the retired charter migrates transparently to git-lean on open.
		// The store declares it, so the record is not the default.
		rec, err := fromEmbeddedGitLean()
		rec.Default = false
		return rec, err
	}
	actual, err := fromContent([]byte(recorded.Content), false)
	if err != nil {
		return Record{}, fmt.Errorf("definition: invalid store declaration: %w", err)
	}
	if recorded.Name != actual.Name || recorded.Version != actual.Version || recorded.SHA256 != actual.SHA256 || recorded.Default {
		return Record{}, fmt.Errorf("definition: store declaration metadata does not match its content")
	}
	return actual, nil
}

// OccupiedStatesError names every item whose current state a replacement drops.
// A caller can report this as a refused request, rather than a store failure.
type OccupiedStatesError struct{ Items []string }

func (e *OccupiedStatesError) Error() string {
	return "definition: replacement drops states held by items: " + strings.Join(e.Items, ", ")
}

// OccupiedStatesFunc is the owner's check that a replacement definition keeps every
// state its rows hold. It answers one entry per row whose state the definition drops.
type OccupiedStatesFunc func(r *store.Reader, next Definition) ([]string, error)

var (
	checkerMu    sync.RWMutex
	checkerOwner string
	checker      OccupiedStatesFunc
)

// RegisterOccupiedStatesChecker registers the one owner of the lifecycle's rows, whose
// check SetTx runs before it replaces the declaration. The same owner registering again
// is a no-op, for the reason store.RegisterDDL gives; a second owner is refused.
func RegisterOccupiedStatesChecker(owner string, fn OccupiedStatesFunc) error {
	if owner == "" || fn == nil {
		return errors.New("definition: an occupied-states checker needs an owner and a function")
	}
	checkerMu.Lock()
	defer checkerMu.Unlock()
	if checker != nil {
		if checkerOwner == owner {
			return nil
		}
		return fmt.Errorf("definition: occupied-states checker is already registered by owner %q", checkerOwner)
	}
	checkerOwner, checker = owner, fn
	return nil
}

// occupiedStates runs the registered checker. With none registered, a store that holds
// an items table is refused rather than checked by guesswork: the program did not link
// the owner of those rows, so it cannot tell whether the replacement strands one.
func occupiedStates(r *store.Reader, next Definition) ([]string, error) {
	checkerMu.RLock()
	fn := checker
	checkerMu.RUnlock()
	if fn != nil {
		return fn(r, next)
	}
	var exists int
	if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'items'`).Scan(&exists); err != nil {
		return nil, err
	}
	if exists != 0 {
		return nil, errors.New("definition: the store holds items but this program registered no occupied-states checker; replace the definition with a program that links tillr-item")
	}
	return nil, nil
}

// Set validates content before acquiring SQLite's writer. Under that lock it checks
// every current item state and atomically replaces the declaration and appends its
// event. It does no filesystem, Git, or process work in the write transaction.
func Set(ctx context.Context, s *store.Store, content []byte) (Record, error) {
	var next Record
	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var setErr error
		next, setErr = SetTx(ctx, tx, content)
		return setErr
	})
	if err != nil {
		return Record{}, err
	}
	return next, nil
}

// SetTx validates content and atomically replaces the declaration inside an
// existing store write transaction. It does no filesystem, Git, or process work.
func SetTx(ctx context.Context, tx *store.Tx, content []byte) (Record, error) {
	next, err := fromContent(content, false)
	if err != nil {
		return Record{}, err
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return Record{}, err
	}
	at := time.Now().UTC()
	old, err := readStore(tx.Reader())
	if err != nil {
		return Record{}, err
	}
	occupied, err := occupiedStates(tx.Reader(), next.Parsed)
	if err != nil {
		return Record{}, err
	}
	if len(occupied) != 0 {
		return Record{}, &OccupiedStatesError{Items: occupied}
	}
	if _, err := tx.Exec(`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, StoreKey, string(raw)); err != nil {
		return Record{}, err
	}
	payload, err := json.Marshal(struct {
		Old string `json:"old_sha256"`
		New string `json:"new_sha256"`
	}{old.SHA256, next.SHA256})
	if err != nil {
		return Record{}, err
	}
	if _, err = tx.Append(event.Event{Kind: SetEvent, ObjectType: "store", Payload: payload, At: at}); err != nil {
		return Record{}, err
	}
	for _, fn := range setHooks {
		if err := fn(tx, next.Parsed); err != nil {
			return Record{}, err
		}
	}
	return next, nil
}

var setHooks []func(tx *store.Tx, d Definition) error

// RegisterSetHook registers a callback invoked inside the transaction when a
// store's definition is updated via Set/SetInTx.
func RegisterSetHook(fn func(tx *store.Tx, d Definition) error) {
	if fn != nil {
		setHooks = append(setHooks, fn)
	}
}

// fromEmbeddedGitLean builds the record of the embedded git-lean charter, the sole
// fallback declaration.
func fromEmbeddedGitLean() (Record, error) {
	raw, ok := BuiltinDefinitionBytes(GitLeanName)
	if !ok {
		return Record{}, fmt.Errorf("definition: embedded %s definition is missing", GitLeanName)
	}
	return fromContent(raw, true)
}
