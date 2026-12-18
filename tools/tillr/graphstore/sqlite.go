package graphstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// SQLite is the Store over tools/tillr/store. It owns six tables of its own, all named
// gs_*: the event log (whose sequence is the store sequence), the request answers, each
// item's graph and its per-revision snapshots, the queue, and the facts. One WriteTx
// runs the check and the write of one call, so no caller holds a transaction.
type SQLite struct {
	st     *store.Store
	policy Policy

	mu   sync.Mutex
	wake chan struct{}
}

var _ Store = (*SQLite)(nil)

const sqliteSchema = `
CREATE TABLE IF NOT EXISTS gs_log (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  kind TEXT NOT NULL,
  item_id TEXT NOT NULL DEFAULT '',
  node_id TEXT NOT NULL DEFAULT '',
  revision INTEGER NOT NULL DEFAULT 0,
  request_id TEXT NOT NULL DEFAULT '',
  body TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS gs_requests (
  request_id TEXT PRIMARY KEY,
  result TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS gs_items (
  item_id TEXT PRIMARY KEY,
  revision INTEGER NOT NULL,
  definition TEXT NOT NULL,
  graph TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS gs_revisions (
  item_id TEXT NOT NULL,
  revision INTEGER NOT NULL,
  seq INTEGER NOT NULL,
  definition TEXT NOT NULL,
  graph TEXT NOT NULL,
  PRIMARY KEY (item_id, revision)
);
CREATE TABLE IF NOT EXISTS gs_queue (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  revision INTEGER NOT NULL,
  items TEXT NOT NULL,
  edges TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS gs_facts (
  kind TEXT NOT NULL,
  subject TEXT NOT NULL,
  value TEXT NOT NULL,
  seq INTEGER NOT NULL,
  PRIMARY KEY (kind, subject)
);
CREATE TABLE IF NOT EXISTS gs_queue_nodes (
  node_id TEXT PRIMARY KEY,
  node TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS gs_queue_edges (
  from_node TEXT NOT NULL,
  to_node TEXT NOT NULL,
  edge_type TEXT NOT NULL,
  PRIMARY KEY (from_node, to_node, edge_type)
);
INSERT OR IGNORE INTO gs_queue (id, revision, items, edges) VALUES (1, 0, '[]', '[]');
`

// waitPoll bounds how long WaitPast sleeps between looks at the head, which is how a
// write by another handle or process is noticed.
const waitPoll = 25 * time.Millisecond

// OpenSQLite opens (creating if needed) the graph store at path.
func OpenSQLite(ctx context.Context, path string, policy Policy) (*SQLite, error) {
	st, err := store.Open(ctx, path, true)
	if err != nil {
		return nil, err
	}
	s := &SQLite{st: st, policy: policy, wake: make(chan struct{})}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		// Schema creation and the seed row carry no queue state: a reopen re-runs
		// IF NOT EXISTS and INSERT OR IGNORE and changes nothing, so it must not wake
		// queue subscribers.
		tx.SuppressNotify()
		_, err := tx.Exec(sqliteSchema)
		return err
	}); err != nil {
		_ = st.Close()
		return nil, fmt.Errorf("graphstore: create tables: %w", err)
	}
	return s, nil
}

// Close closes the underlying store.
func (s *SQLite) Close() error { return s.st.Close() }

type query interface {
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
}

type execQuery interface {
	query
	Exec(string, ...any) (sql.Result, error)
}

func (s *SQLite) broadcast() {
	s.mu.Lock()
	close(s.wake)
	s.wake = make(chan struct{})
	s.mu.Unlock()
}

func (s *SQLite) waiter() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.wake
}

// write runs one call. It answers a request id applied before with its first answer;
// otherwise it runs fn, stores the answer, and commits it with whatever fn wrote. A
// refusal is an answer and commits (its log record is the record of the refusal).
func (s *SQLite) write(ctx context.Context, requestID string, fn func(tx *store.Tx) (Result, error)) (Result, error) {
	if requestID == "" {
		return Result{}, ErrNoRequestID
	}
	var res Result
	err := s.st.WriteTx(ctx, func(tx *store.Tx) error {
		var prior string
		switch err := tx.QueryRow(`SELECT result FROM gs_requests WHERE request_id = ?`, requestID).Scan(&prior); {
		case err == nil:
			return json.Unmarshal([]byte(prior), &res)
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		r, err := fn(tx)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(r)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO gs_requests (request_id, result) VALUES (?, ?)`, requestID, string(raw)); err != nil {
			return err
		}
		res = r
		return nil
	})
	if err != nil {
		return Result{}, err
	}
	s.broadcast()
	return res, nil
}

func appendLog(tx execQuery, kind, item string, node NodeID, rev int64, requestID string, body any) (int64, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	r, err := tx.Exec(`INSERT INTO gs_log (kind, item_id, node_id, revision, request_id, body) VALUES (?, ?, ?, ?, ?, ?)`,
		kind, item, string(node), rev, requestID, string(raw))
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}

// refused records the refusal and answers it. The item's revision is not advanced.
func refused(tx execQuery, item string, node NodeID, rev int64, requestID string, ref *Refusal) (Result, error) {
	ref.Revision = rev
	seq, err := appendLog(tx, "refused", item, node, rev, requestID, ref)
	if err != nil {
		return Result{}, err
	}
	return Result{Revision: rev, Seq: seq, Refusal: ref}, nil
}

func loadItem(q query, item string) (Graph, Definition, bool, error) {
	var graph, def string
	err := q.QueryRow(`SELECT graph, definition FROM gs_items WHERE item_id = ?`, item).Scan(&graph, &def)
	if errors.Is(err, sql.ErrNoRows) {
		return Graph{}, Definition{}, false, nil
	}
	if err != nil {
		return Graph{}, Definition{}, false, err
	}
	g, d, err := decodeItem(graph, def)
	return g, d, err == nil, err
}

func decodeItem(graph, def string) (Graph, Definition, error) {
	var g Graph
	var d Definition
	if err := json.Unmarshal([]byte(graph), &g); err != nil {
		return g, d, err
	}
	if g.Nodes == nil {
		g.Nodes = map[NodeID]Node{}
	}
	return g, d, json.Unmarshal([]byte(def), &d)
}

// saveItem writes the item's latest graph. When snapshot is set (the revision moved)
// it also records the graph at that revision, so a read can ask for it later.
func saveItem(tx execQuery, g Graph, d Definition, seq int64, snapshot bool) error {
	graph, err := json.Marshal(g)
	if err != nil {
		return err
	}
	def, err := json.Marshal(d)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO gs_items (item_id, revision, definition, graph) VALUES (?, ?, ?, ?)
		ON CONFLICT(item_id) DO UPDATE SET revision = excluded.revision, definition = excluded.definition, graph = excluded.graph`,
		g.ItemID, g.Revision, string(def), string(graph)); err != nil {
		return err
	}
	if snapshot {
		_, err = tx.Exec(`INSERT INTO gs_revisions (item_id, revision, seq, definition, graph) VALUES (?, ?, ?, ?, ?)`,
			g.ItemID, g.Revision, seq, string(def), string(graph))
	}
	return err
}

func noSuchItem(tx execQuery, item string, node NodeID, requestID string) (Result, error) {
	return refused(tx, item, node, 0, requestID, refuse(ReasonNoSuchItem, "item %q does not exist", item))
}

// commitGraph records an accepted graph change: the log line first (its sequence is the
// answer), then the graph and its snapshot.
func commitGraph(tx execQuery, kind string, g Graph, d Definition, node NodeID, requestID string, body any) (Result, error) {
	g.Revision++
	seq, err := appendLog(tx, kind, g.ItemID, node, g.Revision, requestID, body)
	if err != nil {
		return Result{}, err
	}
	if err := saveItem(tx, g, d, seq, true); err != nil {
		return Result{}, err
	}
	return Result{Applied: true, Revision: g.Revision, Seq: seq}, nil
}

// Transform implements Store.
func (s *SQLite) Transform(ctx context.Context, req TransformRequest) (Result, error) {
	return s.write(ctx, req.RequestID, func(tx *store.Tx) (Result, error) {
		g, d, ok, err := loadItem(tx, req.ItemID)
		if err != nil {
			return Result{}, err
		}
		if !ok {
			return noSuchItem(tx, req.ItemID, "", req.RequestID)
		}
		if ref := CheckTransform(g, req, s.policy); ref != nil {
			return refused(tx, req.ItemID, "", g.Revision, req.RequestID, ref)
		}
		return commitGraph(tx, "graph.transformed", ApplyTransform(g, req), d, "", req.RequestID, req)
	})
}

// Claim implements Store.
func (s *SQLite) Claim(ctx context.Context, req ClaimRequest) (Result, error) {
	return s.write(ctx, req.RequestID, func(tx *store.Tx) (Result, error) {
		g, d, ok, err := loadItem(tx, req.ItemID)
		if err != nil {
			return Result{}, err
		}
		if !ok {
			return noSuchItem(tx, req.ItemID, req.NodeID, req.RequestID)
		}
		var lanes map[string]NodeRef
		if req.Lane != "" {
			graphs, err := loadAll(tx)
			if err != nil {
				return Result{}, err
			}
			qg, err := loadQueueGraph(tx, 0)
			if err != nil {
				return Result{}, err
			}
			lanes = QueueLanesInUse(qg, LanesInUse(graphs))
		}
		if ref := CheckClaim(g, req, lanes); ref != nil {
			return refused(tx, req.ItemID, req.NodeID, g.Revision, req.RequestID, ref)
		}
		return commitGraph(tx, "node.claimed", ApplyClaim(g, req), d, req.NodeID, req.RequestID, req)
	})
}

// End implements Store.
func (s *SQLite) End(ctx context.Context, req EndRequest) (Result, error) {
	return s.write(ctx, req.RequestID, func(tx *store.Tx) (Result, error) {
		g, d, ok, err := loadItem(tx, req.ItemID)
		if err != nil {
			return Result{}, err
		}
		if !ok {
			return noSuchItem(tx, req.ItemID, req.NodeID, req.RequestID)
		}
		if ref := CheckEnd(g, req); ref != nil {
			return refused(tx, req.ItemID, req.NodeID, g.Revision, req.RequestID, ref)
		}
		return commitGraph(tx, "node.ended", ApplyEnd(g, req), d, req.NodeID, req.RequestID, req)
	})
}

// Note implements Store. Bookkeeping updates the latest graph and the log and does not
// advance the item's revision, so it writes no snapshot.
func (s *SQLite) Note(ctx context.Context, req NoteRequest) (Result, error) {
	return s.write(ctx, req.RequestID, func(tx *store.Tx) (Result, error) {
		g, d, ok, err := loadItem(tx, req.ItemID)
		if err != nil {
			return Result{}, err
		}
		if !ok {
			return noSuchItem(tx, req.ItemID, req.NodeID, req.RequestID)
		}
		if ref := CheckNote(g, req); ref != nil {
			return refused(tx, req.ItemID, req.NodeID, g.Revision, req.RequestID, ref)
		}
		seq, err := appendLog(tx, "node.noted", req.ItemID, req.NodeID, g.Revision, req.RequestID, req)
		if err != nil {
			return Result{}, err
		}
		if err := saveItem(tx, ApplyNote(g, req), d, seq, false); err != nil {
			return Result{}, err
		}
		return Result{Applied: true, Revision: g.Revision, Seq: seq}, nil
	})
}

// CreateItem implements Store. The item enters the queue after every ranked item and
// its graph starts empty at revision 1, the definition's first record.
func (s *SQLite) CreateItem(ctx context.Context, req CreateItemRequest) (Result, error) {
	return s.write(ctx, req.RequestID, func(tx *store.Tx) (Result, error) {
		if req.ItemID == "" {
			return refused(tx, req.ItemID, "", 0, req.RequestID, refuse(ReasonMalformed, "an item has an id"))
		}
		if g, _, ok, err := loadItem(tx, req.ItemID); err != nil {
			return Result{}, err
		} else if ok {
			return refused(tx, req.ItemID, "", g.Revision, req.RequestID, refuse(ReasonItemExists, "item %q exists", req.ItemID))
		}
		q, err := loadQueueRow(tx)
		if err != nil {
			return Result{}, err
		}
		var next int64
		for _, it := range q.Items {
			if it.Rank >= next {
				next = it.Rank + 1
			}
		}
		q.Items = append(q.Items, QueueItem{ItemID: req.ItemID, Rank: next})
		if err := saveQueueRow(tx, q); err != nil {
			return Result{}, err
		}
		return commitGraph(tx, "item.created", NewGraph(req.ItemID), req.Definition, "", req.RequestID, req)
	})
}

// ReviseItem implements Store.
func (s *SQLite) ReviseItem(ctx context.Context, req ReviseItemRequest) (Result, error) {
	return s.write(ctx, req.RequestID, func(tx *store.Tx) (Result, error) {
		g, cur, ok, err := loadItem(tx, req.ItemID)
		if err != nil {
			return Result{}, err
		}
		if !ok {
			return noSuchItem(tx, req.ItemID, "", req.RequestID)
		}
		if ref := CheckStale(g, req.Base); ref != nil {
			return refused(tx, req.ItemID, "", g.Revision, req.RequestID, ref)
		}
		next, ref := ReviseDefinition(g, cur, req)
		if ref != nil {
			return refused(tx, req.ItemID, req.By, g.Revision, req.RequestID, ref)
		}
		return commitGraph(tx, "item.revised", g, next, req.By, req.RequestID, req)
	})
}

// ChangeQueue implements Store.
func (s *SQLite) ChangeQueue(ctx context.Context, req ChangeQueueRequest) (Result, error) {
	return s.write(ctx, req.RequestID, func(tx *store.Tx) (Result, error) {
		q, err := loadQueueRow(tx)
		if err != nil {
			return Result{}, err
		}
		graphs, err := loadAll(tx)
		if err != nil {
			return Result{}, err
		}
		if ref := CheckQueueChange(q, graphs, req); ref != nil {
			return refused(tx, "", "", q.Revision, req.RequestID, ref)
		}
		nq := ApplyQueueChange(q, req.Change)
		seq, err := appendLog(tx, "queue.changed", "", "", nq.Revision, req.RequestID, req)
		if err != nil {
			return Result{}, err
		}
		if err := saveQueueRow(tx, nq); err != nil {
			return Result{}, err
		}
		return Result{Applied: true, Revision: nq.Revision, Seq: seq}, nil
	})
}

// RecordFact implements Store. A later fact of the same kind and subject replaces the
// earlier one in the queue's read; both stay in the log.
func (s *SQLite) RecordFact(ctx context.Context, req RecordFactRequest) (Result, error) {
	return s.write(ctx, req.RequestID, func(tx *store.Tx) (Result, error) {
		if ref := CheckFactKind(s.policy, req.Kind); ref != nil {
			return refused(tx, "", "", 0, req.RequestID, ref)
		}
		if ref := ValidateTrunkFact(req.Kind, req.Subject, req.Value); ref != nil {
			return refused(tx, "", "", 0, req.RequestID, ref)
		}
		seq, err := appendLog(tx, "fact.recorded", "", "", 0, req.RequestID, req)
		if err != nil {
			return Result{}, err
		}
		if _, err := tx.Exec(`INSERT INTO gs_facts (kind, subject, value, seq) VALUES (?, ?, ?, ?)
			ON CONFLICT(kind, subject) DO UPDATE SET value = excluded.value, seq = excluded.seq`,
			req.Kind, req.Subject, req.Value, seq); err != nil {
			return Result{}, err
		}
		return Result{Applied: true, Seq: seq}, nil
	})
}

// TransformQueue implements Store.
func (s *SQLite) TransformQueue(ctx context.Context, req TransformQueueRequest) (Result, error) {
	return s.write(ctx, req.RequestID, func(tx *store.Tx) (Result, error) {
		q, err := loadQueueRow(tx)
		if err != nil {
			return Result{}, err
		}
		qg, err := loadQueueGraph(tx, q.Revision)
		if err != nil {
			return Result{}, err
		}
		if ref := CheckTransformQueue(qg, req, s.policy); ref != nil {
			return refused(tx, "", "", q.Revision, req.RequestID, ref)
		}
		next := ApplyTransformQueue(qg, req)
		q.Revision++
		seq, err := appendLog(tx, "queue.transformed", "", "", q.Revision, req.RequestID, req)
		if err != nil {
			return Result{}, err
		}
		if err := saveQueueRow(tx, q); err != nil {
			return Result{}, err
		}
		if err := saveQueueGraph(tx, next); err != nil {
			return Result{}, err
		}
		return Result{Applied: true, Revision: q.Revision, Seq: seq}, nil
	})
}

// ClaimQueueNode implements Store.
func (s *SQLite) ClaimQueueNode(ctx context.Context, req ClaimQueueNodeRequest) (Result, error) {
	return s.write(ctx, req.RequestID, func(tx *store.Tx) (Result, error) {
		q, err := loadQueueRow(tx)
		if err != nil {
			return Result{}, err
		}
		qg, err := loadQueueGraph(tx, q.Revision)
		if err != nil {
			return Result{}, err
		}
		var lanes map[string]NodeRef
		if req.Lane != "" {
			graphs, err := loadAll(tx)
			if err != nil {
				return Result{}, err
			}
			lanes = QueueLanesInUse(qg, LanesInUse(graphs))
		}
		if ref := CheckClaimQueueNode(qg, req, lanes); ref != nil {
			return refused(tx, "", req.NodeID, q.Revision, req.RequestID, ref)
		}
		next := ApplyClaimQueueNode(qg, req)
		q.Revision++
		seq, err := appendLog(tx, "queue.node.claimed", "", req.NodeID, q.Revision, req.RequestID, req)
		if err != nil {
			return Result{}, err
		}
		if err := saveQueueRow(tx, q); err != nil {
			return Result{}, err
		}
		if err := saveQueueGraph(tx, next); err != nil {
			return Result{}, err
		}
		return Result{Applied: true, Revision: q.Revision, Seq: seq}, nil
	})
}

// EndQueueNode implements Store.
func (s *SQLite) EndQueueNode(ctx context.Context, req EndQueueNodeRequest) (Result, error) {
	return s.write(ctx, req.RequestID, func(tx *store.Tx) (Result, error) {
		q, err := loadQueueRow(tx)
		if err != nil {
			return Result{}, err
		}
		qg, err := loadQueueGraph(tx, q.Revision)
		if err != nil {
			return Result{}, err
		}
		if ref := CheckEndQueueNode(qg, req); ref != nil {
			return refused(tx, "", req.NodeID, q.Revision, req.RequestID, ref)
		}
		next := ApplyEndQueueNode(qg, req)
		q.Revision++
		seq, err := appendLog(tx, "queue.node.ended", "", req.NodeID, q.Revision, req.RequestID, req)
		if err != nil {
			return Result{}, err
		}
		if err := saveQueueRow(tx, q); err != nil {
			return Result{}, err
		}
		if err := saveQueueGraph(tx, next); err != nil {
			return Result{}, err
		}
		return Result{Applied: true, Revision: q.Revision, Seq: seq}, nil
	})
}

// NoteQueueNode implements Store. Bookkeeping updates the queue node and the log and
// does not advance the queue revision.
func (s *SQLite) NoteQueueNode(ctx context.Context, req NoteQueueNodeRequest) (Result, error) {
	return s.write(ctx, req.RequestID, func(tx *store.Tx) (Result, error) {
		q, err := loadQueueRow(tx)
		if err != nil {
			return Result{}, err
		}
		qg, err := loadQueueGraph(tx, q.Revision)
		if err != nil {
			return Result{}, err
		}
		if ref := CheckNoteQueueNode(qg, req); ref != nil {
			return refused(tx, "", req.NodeID, q.Revision, req.RequestID, ref)
		}
		next := ApplyNoteQueueNode(qg, req)
		seq, err := appendLog(tx, "queue.node.noted", "", req.NodeID, q.Revision, req.RequestID, req)
		if err != nil {
			return Result{}, err
		}
		if err := saveQueueGraph(tx, next); err != nil {
			return Result{}, err
		}
		return Result{Applied: true, Revision: q.Revision, Seq: seq}, nil
	})
}

func loadQueueGraph(q query, revision int64) (QueueGraph, error) {
	qg := QueueGraph{Revision: revision, Nodes: map[NodeID]QueueNode{}}
	rows, err := q.Query(`SELECT node_id, node FROM gs_queue_nodes ORDER BY node_id`)
	if err != nil {
		return qg, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return qg, err
		}
		var n QueueNode
		if err := json.Unmarshal([]byte(raw), &n); err != nil {
			return qg, err
		}
		qg.Nodes[NodeID(id)] = n
	}
	if err := rows.Err(); err != nil {
		return qg, err
	}
	erows, err := q.Query(`SELECT from_node, to_node, edge_type FROM gs_queue_edges ORDER BY to_node, from_node, edge_type`)
	if err != nil {
		return qg, err
	}
	defer erows.Close()
	for erows.Next() {
		var e Edge
		if err := erows.Scan(&e.From, &e.To, &e.Type); err != nil {
			return qg, err
		}
		qg.Edges = append(qg.Edges, e)
	}
	return qg, erows.Err()
}

func saveQueueGraph(tx execQuery, qg QueueGraph) error {
	if _, err := tx.Exec(`DELETE FROM gs_queue_nodes`); err != nil {
		return err
	}
	for _, id := range qg.NodeIDs() {
		raw, err := json.Marshal(qg.Nodes[id])
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO gs_queue_nodes (node_id, node) VALUES (?, ?)`, string(id), string(raw)); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM gs_queue_edges`); err != nil {
		return err
	}
	for _, e := range qg.Edges {
		if _, err := tx.Exec(`INSERT INTO gs_queue_edges (from_node, to_node, edge_type) VALUES (?, ?, ?)`,
			string(e.From), string(e.To), string(e.Type)); err != nil {
			return err
		}
	}
	return nil
}

func loadQueueRow(q query) (Queue, error) {
	var items, edges string
	out := Queue{}
	if err := q.QueryRow(`SELECT revision, items, edges FROM gs_queue WHERE id = 1`).Scan(&out.Revision, &items, &edges); err != nil {
		return out, err
	}
	if err := json.Unmarshal([]byte(items), &out.Items); err != nil {
		return out, err
	}
	return out, json.Unmarshal([]byte(edges), &out.Edges)
}

func saveQueueRow(tx execQuery, q Queue) error {
	items, err := json.Marshal(q.Items)
	if err != nil {
		return err
	}
	edges, err := json.Marshal(q.Edges)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE gs_queue SET revision = ?, items = ?, edges = ? WHERE id = 1`, q.Revision, string(items), string(edges))
	return err
}

func loadAll(q query) (map[string]Graph, error) {
	rows, err := q.Query(`SELECT graph, definition FROM gs_items`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Graph{}
	for rows.Next() {
		var graph, def string
		if err := rows.Scan(&graph, &def); err != nil {
			return nil, err
		}
		g, _, err := decodeItem(graph, def)
		if err != nil {
			return nil, err
		}
		out[g.ItemID] = g
	}
	return out, rows.Err()
}

func headOf(q query) (int64, error) {
	var head int64
	err := q.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM gs_log`).Scan(&head)
	return head, err
}

// ReadItem implements Store.
func (s *SQLite) ReadItem(ctx context.Context, itemID string, revision int64) (ItemView, error) {
	var view ItemView
	err := s.st.ReadTx(ctx, func(r *store.Reader) error {
		head, err := headOf(r)
		if err != nil {
			return err
		}
		var graph, def string
		if revision <= 0 {
			err = r.QueryRow(`SELECT graph, definition FROM gs_items WHERE item_id = ?`, itemID).Scan(&graph, &def)
		} else {
			err = r.QueryRow(`SELECT graph, definition FROM gs_revisions WHERE item_id = ? AND revision = ?`, itemID, revision).Scan(&graph, &def)
		}
		if errors.Is(err, sql.ErrNoRows) {
			var exists int
			if e := r.QueryRow(`SELECT COUNT(*) FROM gs_items WHERE item_id = ?`, itemID).Scan(&exists); e == nil && exists == 0 {
				return ErrNoSuchItem
			}
			return ErrNoSuchRevision
		}
		if err != nil {
			return err
		}
		g, d, err := decodeItem(graph, def)
		if err != nil {
			return err
		}
		view = ItemView{ItemID: itemID, Definition: d, Graph: g, Revision: g.Revision, Seq: head}
		return nil
	})
	return view, err
}

// ListReadyNodes implements Store.
func (s *SQLite) ListReadyNodes(ctx context.Context, limit int) ([]ReadyNode, error) {
	var out []ReadyNode
	err := s.st.ReadTx(ctx, func(r *store.Reader) error {
		q, err := loadQueueRow(r)
		if err != nil {
			return err
		}
		graphs, err := loadAll(r)
		if err != nil {
			return err
		}
		out = ReadyNodes(q, graphs, limit)
		return nil
	})
	return out, err
}

// ReadQueue implements Store.
func (s *SQLite) ReadQueue(ctx context.Context) (Queue, error) {
	var q Queue
	err := s.st.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		if q, err = loadQueueRow(r); err != nil {
			return err
		}
		graphs, err := loadAll(r)
		if err != nil {
			return err
		}
		qg, err := loadQueueGraph(r, q.Revision)
		if err != nil {
			return err
		}
		q.Items = OrderedItems(q)
		for _, id := range qg.NodeIDs() {
			q.Nodes = append(q.Nodes, qg.Nodes[id])
		}
		q.NodeEdges = qg.Edges
		q.LanesInUse = QueueLanesInUse(qg, LanesInUse(graphs))
		if q.Seq, err = headOf(r); err != nil {
			return err
		}
		rows, err := r.Query(`SELECT kind, subject, value, seq FROM gs_facts ORDER BY kind, subject`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var f Fact
			if err := rows.Scan(&f.Kind, &f.Subject, &f.Value, &f.Seq); err != nil {
				return err
			}
			q.Facts = append(q.Facts, f)
		}
		return rows.Err()
	})
	sort.Slice(q.Facts, func(i, j int) bool { return q.Facts[i].Seq < q.Facts[j].Seq })
	return q, err
}

// EventsSince implements Store.
func (s *SQLite) EventsSince(ctx context.Context, seq int64, limit int) ([]Event, error) {
	var out []Event
	err := s.st.ReadTx(ctx, func(r *store.Reader) error {
		if limit <= 0 {
			limit = -1
		}
		rows, err := r.Query(`SELECT seq, kind, item_id, node_id, revision, request_id, body FROM gs_log WHERE seq > ? ORDER BY seq LIMIT ?`, seq, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e Event
			if err := rows.Scan(&e.Seq, &e.Kind, &e.ItemID, &e.NodeID, &e.Revision, &e.RequestID, &e.Body); err != nil {
				return err
			}
			out = append(out, e)
		}
		return rows.Err()
	})
	return out, err
}

// Head implements Store.
func (s *SQLite) Head(ctx context.Context) (int64, error) {
	var head int64
	err := s.st.ReadTx(ctx, func(r *store.Reader) (err error) {
		head, err = headOf(r)
		return err
	})
	return head, err
}

// WaitPast implements Store. A write through this handle wakes it at once; a write
// through another handle or process is seen at the next poll.
func (s *SQLite) WaitPast(ctx context.Context, seq int64) (int64, error) {
	for {
		wake := s.waiter()
		head, err := s.Head(ctx)
		if err != nil {
			return 0, err
		}
		if head > seq {
			return head, nil
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-wake:
		case <-time.After(waitPoll):
		}
	}
}
