package trials

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mschulkind-oss/tillr/graphstore"
)

// The wire form is one request per connection: a JSON line naming the call and its
// body, answered by one JSON line. A client that closes its connection cancels a
// WaitPast the server is serving.

type rpcReq struct {
	Op   string          `json:"op"`
	Body json.RawMessage `json:"body,omitempty"`
}

type rpcResp struct {
	R   json.RawMessage `json:"r,omitempty"`
	Err string          `json:"err,omitempty"`
	Ek  string          `json:"ek,omitempty"`
}

type readItemReq struct {
	Item string `json:"item"`
	Rev  int64  `json:"rev"`
}

type sinceReq struct {
	Seq   int64 `json:"seq"`
	Limit int   `json:"limit"`
}

var writeOps = map[string]bool{
	"Transform": true, "Claim": true, "End": true, "Note": true, "CreateItem": true,
	"ReviseItem": true, "ChangeQueue": true, "TransformQueue": true, "ClaimQueueNode": true,
	"EndQueueNode": true, "NoteQueueNode": true, "RecordFact": true,
}

// Server serves a graphstore.Store on a listener. Writes run one at a time, so a
// request's check and its write are one critical section whatever the store is.
type Server struct {
	Store graphstore.Store
	// Idle ends Serve after that long with no client connected; zero never ends it.
	Idle time.Duration
	// Fault, when set, runs inside the write critical section before a write is
	// applied: the harness uses it to block or spin the writer at the check.
	Fault func(op, requestID string)

	wmu    sync.Mutex
	conns  atomic.Int64
	lastAt atomic.Int64
}

// Serve accepts connections until ctx ends or the idle window passes with nobody
// connected. It returns nil in both cases.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	s.lastAt.Store(time.Now().UnixNano())
	done := make(chan struct{})
	defer close(done)
	go func() {
		tick := time.NewTicker(25 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				_ = ln.Close()
				return
			case <-tick.C:
				if s.Idle > 0 && s.conns.Load() == 0 && time.Since(time.Unix(0, s.lastAt.Load())) > s.Idle {
					_ = ln.Close()
					return
				}
			}
		}
	}()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		s.conns.Add(1)
		go func() {
			defer func() {
				s.lastAt.Store(time.Now().UnixNano())
				s.conns.Add(-1)
				_ = c.Close()
			}()
			s.handle(ctx, c)
		}()
	}
}

func (s *Server) handle(ctx context.Context, c net.Conn) {
	line, err := bufio.NewReaderSize(c, 1<<20).ReadBytes('\n')
	if err != nil {
		return
	}
	var req rpcReq
	if err := json.Unmarshal(line, &req); err != nil {
		return
	}
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { // the client closing its end cancels the call
		var b [1]byte
		_, _ = c.Read(b[:])
		cancel()
	}()
	out, err := s.dispatch(cctx, req)
	resp := rpcResp{R: out}
	if err != nil {
		resp = rpcResp{Err: err.Error(), Ek: errKind(err)}
	}
	raw, _ := json.Marshal(resp)
	_, _ = c.Write(append(raw, '\n'))
}

func errKind(err error) string {
	switch {
	case errors.Is(err, graphstore.ErrNoRequestID):
		return "no-request-id"
	case errors.Is(err, graphstore.ErrNoSuchItem):
		return "no-such-item"
	case errors.Is(err, graphstore.ErrNoSuchRevision):
		return "no-such-revision"
	}
	return ""
}

func kindErr(ek, msg string) error {
	switch ek {
	case "no-request-id":
		return graphstore.ErrNoRequestID
	case "no-such-item":
		return graphstore.ErrNoSuchItem
	case "no-such-revision":
		return graphstore.ErrNoSuchRevision
	}
	return errors.New(msg)
}

func decodeInto[T any](body json.RawMessage) (T, error) {
	var v T
	err := json.Unmarshal(body, &v)
	return v, err
}

func (s *Server) dispatch(ctx context.Context, req rpcReq) (json.RawMessage, error) {
	st := s.Store
	var (
		out any
		err error
	)
	if writeOps[req.Op] {
		s.wmu.Lock()
		defer s.wmu.Unlock()
		if s.Fault != nil {
			var id struct {
				RequestID string `json:"request_id"`
			}
			_ = json.Unmarshal(req.Body, &id)
			s.Fault(req.Op, id.RequestID)
		}
	}
	switch req.Op {
	case "Transform":
		out, err = callWith(req.Body, func(r graphstore.TransformRequest) (graphstore.Result, error) { return st.Transform(ctx, r) })
	case "Claim":
		out, err = callWith(req.Body, func(r graphstore.ClaimRequest) (graphstore.Result, error) { return st.Claim(ctx, r) })
	case "End":
		out, err = callWith(req.Body, func(r graphstore.EndRequest) (graphstore.Result, error) { return st.End(ctx, r) })
	case "Note":
		out, err = callWith(req.Body, func(r graphstore.NoteRequest) (graphstore.Result, error) { return st.Note(ctx, r) })
	case "CreateItem":
		out, err = callWith(req.Body, func(r graphstore.CreateItemRequest) (graphstore.Result, error) { return st.CreateItem(ctx, r) })
	case "ReviseItem":
		out, err = callWith(req.Body, func(r graphstore.ReviseItemRequest) (graphstore.Result, error) { return st.ReviseItem(ctx, r) })
	case "ChangeQueue":
		out, err = callWith(req.Body, func(r graphstore.ChangeQueueRequest) (graphstore.Result, error) { return st.ChangeQueue(ctx, r) })
	case "TransformQueue":
		out, err = callWith(req.Body, func(r graphstore.TransformQueueRequest) (graphstore.Result, error) { return st.TransformQueue(ctx, r) })
	case "ClaimQueueNode":
		out, err = callWith(req.Body, func(r graphstore.ClaimQueueNodeRequest) (graphstore.Result, error) { return st.ClaimQueueNode(ctx, r) })
	case "EndQueueNode":
		out, err = callWith(req.Body, func(r graphstore.EndQueueNodeRequest) (graphstore.Result, error) { return st.EndQueueNode(ctx, r) })
	case "NoteQueueNode":
		out, err = callWith(req.Body, func(r graphstore.NoteQueueNodeRequest) (graphstore.Result, error) { return st.NoteQueueNode(ctx, r) })
	case "RecordFact":
		out, err = callWith(req.Body, func(r graphstore.RecordFactRequest) (graphstore.Result, error) { return st.RecordFact(ctx, r) })
	case "ReadItem":
		out, err = callWith(req.Body, func(r readItemReq) (graphstore.ItemView, error) { return st.ReadItem(ctx, r.Item, r.Rev) })
	case "ListReadyNodes":
		out, err = callWith(req.Body, func(r sinceReq) ([]graphstore.ReadyNode, error) { return st.ListReadyNodes(ctx, r.Limit) })
	case "ReadQueue":
		out, err = st.ReadQueue(ctx)
	case "EventsSince":
		out, err = callWith(req.Body, func(r sinceReq) ([]graphstore.Event, error) { return st.EventsSince(ctx, r.Seq, r.Limit) })
	case "Head":
		out, err = st.Head(ctx)
	case "WaitPast":
		out, err = callWith(req.Body, func(r sinceReq) (int64, error) { return st.WaitPast(ctx, r.Seq) })
	case "Ping":
		out = "pong"
	default:
		err = fmt.Errorf("unknown call %q", req.Op)
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

func callWith[Req, Res any](body json.RawMessage, f func(Req) (Res, error)) (any, error) {
	r, err := decodeInto[Req](body)
	if err != nil {
		var zero Res
		return zero, err
	}
	return f(r)
}
