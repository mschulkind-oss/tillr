package graphstore

import (
	"context"
	"errors"
)

// ErrNoRequestID is returned for a write with no request id. A request id is what
// lets a caller send a write again after a lost connection.
var ErrNoRequestID = errors.New("graphstore: write carries no request id")

// ErrNoSuchItem is returned by a read of an item that does not exist.
var ErrNoSuchItem = errors.New("graphstore: no such item")

// ErrNoSuchRevision is returned by a read of a revision the item never had.
var ErrNoSuchRevision = errors.New("graphstore: no such revision")

// Store is the whole interface the rest of tillr sees. There is no call that takes a
// function, a statement or a transaction, and none that writes across two items.
//
// A write returns a Result: a refusal is an answer (recorded, not an error), and the
// same request id sent again returns the first answer. An error means the call could
// not be answered at all.
type Store interface {
	// Transform adds, replaces or removes nodes and edges in fog at the revision read.
	Transform(ctx context.Context, req TransformRequest) (Result, error)
	// Claim fixes a node. Exactly one caller wins; the loser's refusal names the holder.
	Claim(ctx context.Context, req ClaimRequest) (Result, error)
	// End makes a node done with its ending.
	End(ctx context.Context, req EndRequest) (Result, error)
	// Note records bookkeeping against a running node.
	Note(ctx context.Context, req NoteRequest) (Result, error)
	// CreateItem starts an item's log.
	CreateItem(ctx context.Context, req CreateItemRequest) (Result, error)
	// ReviseItem records the definition in force.
	ReviseItem(ctx context.Context, req ReviseItemRequest) (Result, error)
	// ChangeQueue sets rank or adds or removes an inter-item edge.
	ChangeQueue(ctx context.Context, req ChangeQueueRequest) (Result, error)
	// TransformQueue adds, replaces or removes queue-graph nodes and edges in fog.
	TransformQueue(ctx context.Context, req TransformQueueRequest) (Result, error)
	// ClaimQueueNode fixes a queue-graph node.
	ClaimQueueNode(ctx context.Context, req ClaimQueueNodeRequest) (Result, error)
	// EndQueueNode makes a queue-graph node done with its ending.
	EndQueueNode(ctx context.Context, req EndQueueNodeRequest) (Result, error)
	// NoteQueueNode records bookkeeping against a running queue-graph node.
	NoteQueueNode(ctx context.Context, req NoteQueueNodeRequest) (Result, error)
	// RecordFact appends a fact of a declared kind.
	RecordFact(ctx context.Context, req RecordFactRequest) (Result, error)

	// ReadItem reads an item at a revision; revision 0 is the latest.
	ReadItem(ctx context.Context, itemID string, revision int64) (ItemView, error)
	// ListReadyNodes lists ready nodes in rank order; limit <= 0 means no limit.
	ListReadyNodes(ctx context.Context, limit int) ([]ReadyNode, error)
	// ReadQueue reads items, rank, inter-item edges, lanes in use and facts.
	ReadQueue(ctx context.Context) (Queue, error)

	// EventsSince lists up to limit events with a sequence above seq (limit <= 0: all).
	EventsSince(ctx context.Context, seq int64, limit int) ([]Event, error)
	// Head is the store sequence of the last event, 0 for an empty store.
	Head(ctx context.Context) (int64, error)
	// WaitPast blocks until the head is above seq and returns it, or until ctx ends.
	WaitPast(ctx context.Context, seq int64) (int64, error)
}
