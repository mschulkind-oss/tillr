package store

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/mschulkind-oss/tillr/event"
)

const (
	// defaultNarrowCacheMaxBytes caps the total retained bytes across all keys in one
	// store's selected-event cache so long-lived processes stay well below GOMEMLIMIT.
	defaultNarrowCacheMaxBytes int64 = 64 << 20 // 64 MiB
	// defaultNarrowKeyMaxBytes caps any single kind or object_type key in the selected-event
	// cache; keys whose full history exceeds this threshold are streamed from SQLite without
	// being pinned in RAM.
	defaultNarrowKeyMaxBytes int64 = 16 << 20 // 16 MiB
	// narrowEventBaseBytes approximates the pointer-bearing fixed overhead of an event.Event
	// struct and its backing headers.
	narrowEventBaseBytes int64 = 128
)

var (
	narrowCacheEnabled  atomic.Bool
	narrowCacheMaxBytes atomic.Int64
	narrowKeyMaxBytes   atomic.Int64

	narrowFlightMu sync.Mutex
	narrowFlights  = map[narrowFlightKey]*narrowFlight{}
)

type narrowFlightKey struct {
	cache *eventCache
	key   string
}

type narrowFlight struct {
	done       chan struct{}
	result     []event.Event
	resultAt   int64
	resultHead int64
	hasResult  bool
}

// lockNarrowKey coalesces cold queries for one selection key. Waiting readers keep their
// own SQLite snapshot and can reuse a query result only when its snapshot and boundary match.
func lockNarrowKey(ctx context.Context, cache *eventCache, key string) (*narrowFlight, bool, func(), error) {
	flightKey := narrowFlightKey{cache: cache, key: key}
	narrowFlightMu.Lock()
	if flight := narrowFlights[flightKey]; flight != nil {
		narrowFlightMu.Unlock()
		select {
		case <-flight.done:
			return flight, false, func() {}, nil
		case <-ctx.Done():
			return nil, false, nil, ctx.Err()
		}
	}
	flight := &narrowFlight{done: make(chan struct{})}
	narrowFlights[flightKey] = flight
	narrowFlightMu.Unlock()
	return flight, true, func() {
		narrowFlightMu.Lock()
		delete(narrowFlights, flightKey)
		close(flight.done)
		narrowFlightMu.Unlock()
	}, nil
}

func publishNarrowFlight(flight *narrowFlight, head, from int64, tail []event.Event) {
	narrowFlightMu.Lock()
	flight.result = tail
	flight.resultAt = from
	flight.resultHead = head
	flight.hasResult = true
	narrowFlightMu.Unlock()
}

func narrowFlightTail(flight *narrowFlight, head, from int64) ([]event.Event, bool) {
	narrowFlightMu.Lock()
	defer narrowFlightMu.Unlock()
	if flight.hasResult && flight.resultHead == head && flight.resultAt == from {
		return flight.result, true
	}
	return nil, false
}

func init() {
	narrowCacheMaxBytes.Store(defaultNarrowCacheMaxBytes)
	narrowKeyMaxBytes.Store(defaultNarrowKeyMaxBytes)
}

// CacheSelectedEvents turns on the narrow committed-event cache for every store this process
// opens from now on. Unlike CacheCommittedEvents it never holds the whole log: it keeps only
// the events of the kinds and object types a selected read (EventsOfKind, EventsSelected) has
// asked for, bounded by a per-store byte budget with LRU eviction and a per-key cap so large
// historical kinds never pin hundreds of megabytes in RAM. Each cached key reads forward from
// where it last stopped, so repeated reads cost the events committed since, not the log's
// length. A whole-log read (Events) is not cached.
func CacheSelectedEvents() { narrowCacheEnabled.Store(true) }

// narrowEntry holds the events one selection key (a kind or an object type) selects, for
// every seq up to through.
type narrowEntry struct {
	events   []event.Event
	through  int64
	bytes    int64
	lastUsed uint64
}

func eventBytes(e event.Event) int64 {
	n := narrowEventBaseBytes + int64(len(e.Kind)) + int64(len(e.ObjectType)) + int64(len(e.Payload))
	if e.ObjectID != nil {
		n += 16 + int64(len(*e.ObjectID))
	}
	if e.Revision != nil {
		n += 8
	}
	return n
}

func eventsSliceBytes(events []event.Event) int64 {
	var total int64
	for i := range events {
		total += eventBytes(events[i])
	}
	return total
}

func (c *eventCache) deleteNarrowLocked(key string) {
	if ent, ok := c.narrow[key]; ok {
		c.narrowBytes -= ent.bytes
		if c.narrowBytes < 0 {
			c.narrowBytes = 0
		}
		delete(c.narrow, key)
	}
}

func (c *eventCache) evictNarrowLRULocked(keepKey string, maxTotal int64) {
	for c.narrowBytes > maxTotal && len(c.narrow) > 0 {
		var victimKey string
		var victimUsed uint64
		found := false
		for k, ent := range c.narrow {
			if k == keepKey {
				continue
			}
			if !found || ent.lastUsed < victimUsed {
				victimKey = k
				victimUsed = ent.lastUsed
				found = true
			}
		}
		if !found {
			// Only keepKey remains and it still exceeds maxTotal; drop it too.
			c.deleteNarrowLocked(keepKey)
			return
		}
		c.deleteNarrowLocked(victimKey)
	}
}

// readNarrow answers a selected read from the per-key bounded cache: each cached key's events
// plus the rows committed after the key's last read. committed says q is a read-only
// transaction, whose tail may extend the cache. Cold keys requested with since > 0 are queried
// directly from SQLite for seq > since without backfilling or retaining earlier history.
func (c *eventCache) readNarrow(ctx context.Context, q queryer, since int64, committed bool, sel EventSelection) ([]event.Event, error) {
	var head int64
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&head); err != nil {
		return nil, fmt.Errorf("store: reading the events: %w", err)
	}
	if since >= head {
		return nil, nil
	}
	maxTotal := narrowCacheMaxBytes.Load()
	maxKey := narrowKeyMaxBytes.Load()
	if maxKey > maxTotal {
		maxKey = maxTotal
	}
	totalKeys := len(sel.Kinds) + len(sel.ObjectTypes)
	var picked []event.Event

	one := func(key string, single EventSelection) error {
		flight, leader, release, err := lockNarrowKey(ctx, c, key)
		if err != nil {
			return err
		}
		defer release()

		c.mu.Lock()
		ent := c.narrow[key]
		var cached []event.Event
		var through int64
		if ent != nil {
			cached, through = ent.events, ent.through
			c.narrowClock++
			ent.lastUsed = c.narrowClock
		}
		c.mu.Unlock()

		// Cold key with since > 0: caller only wants the delta after since.
		// Query SQLite directly without backfilling 0..since into RAM.
		if through == 0 && since > 0 {
			tail, ok := narrowFlightTail(flight, head, since)
			if !ok {
				tail, err = selectedEvents(ctx, q, since, single)
				if err != nil {
					return err
				}
				if leader {
					publishNarrowFlight(flight, head, since, tail)
				}
			}
			if len(tail) > 0 {
				if totalKeys == 1 {
					picked = tail
				} else {
					picked = append(picked, tail...)
				}
			}
			return nil
		}

		// An older snapshot than the cache's newest read sees only a prefix of it.
		n := sort.Search(len(cached), func(i int) bool { return cached[i].Seq > head })
		prefix := cached[:n]
		if n > 0 {
			same, err := sameEvent(ctx, q, prefix[n-1])
			if err != nil {
				return err
			}
			if !same {
				// Another store at this path: drop this key and start over.
				c.mu.Lock()
				if c.narrow[key] == ent {
					c.deleteNarrowLocked(key)
				}
				c.mu.Unlock()
				ent, prefix, cached, through = nil, nil, nil, 0
				if since > 0 {
					tail, ok := narrowFlightTail(flight, head, since)
					if !ok {
						tail, err = selectedEvents(ctx, q, since, single)
						if err != nil {
							return err
						}
						if leader {
							publishNarrowFlight(flight, head, since, tail)
						}
					}
					if len(tail) > 0 {
						if totalKeys == 1 {
							picked = tail
						} else {
							picked = append(picked, tail...)
						}
					}
					return nil
				}
			}
		}

		var tail []event.Event
		if through < head {
			var ok bool
			if tail, ok = narrowFlightTail(flight, head, through); !ok {
				if tail, err = selectedEvents(ctx, q, through, single); err != nil {
					return err
				}
				if leader {
					publishNarrowFlight(flight, head, through, tail)
				}
			}
			if committed && maxTotal > 0 && maxKey > 0 {
				tailBytes := eventsSliceBytes(tail)
				c.mu.Lock()
				if c.narrow == nil {
					c.narrow = map[string]*narrowEntry{}
				}
				cur := c.narrow[key]
				if cur == ent {
					var baseBytes int64
					if cur != nil {
						baseBytes = cur.bytes
					}
					newBytes := baseBytes + tailBytes
					if newBytes > maxKey {
						// Too large for the narrow cache: evict rather than pin in RAM.
						c.deleteNarrowLocked(key)
					} else if cur == nil {
						if through == 0 {
							c.narrowClock++
							c.narrow[key] = &narrowEntry{
								events:   tail,
								through:  head,
								bytes:    tailBytes,
								lastUsed: c.narrowClock,
							}
							c.narrowBytes += tailBytes
							c.evictNarrowLRULocked(key, maxTotal)
						}
					} else if cur.through == through && len(cur.events) == len(cached) {
						cur.events = append(cur.events, tail...)
						cur.through = head
						cur.bytes = newBytes
						c.narrowClock++
						cur.lastUsed = c.narrowClock
						c.narrowBytes += tailBytes
						c.evictNarrowLRULocked(key, maxTotal)
					}
				}
				c.mu.Unlock()
			}
		}

		prefixStart := 0
		if since > 0 && len(prefix) > 0 {
			prefixStart = sort.Search(len(prefix), func(i int) bool { return prefix[i].Seq > since })
		}
		tailStart := 0
		if since > 0 && len(tail) > 0 {
			tailStart = sort.Search(len(tail), func(i int) bool { return tail[i].Seq > since })
		}
		addPrefix := prefix[prefixStart:]
		addTail := tail[tailStart:]
		if len(addPrefix) == 0 && len(addTail) == 0 {
			return nil
		}
		if totalKeys == 1 {
			out := make([]event.Event, 0, len(addPrefix)+len(addTail))
			out = append(out, addPrefix...)
			out = append(out, addTail...)
			picked = out
			return nil
		}
		picked = append(picked, addPrefix...)
		picked = append(picked, addTail...)
		return nil
	}

	for _, kind := range sel.Kinds {
		if err := one(kindKey(kind), EventSelection{Kinds: []string{kind}}); err != nil {
			return nil, err
		}
	}
	for _, objectType := range sel.ObjectTypes {
		if err := one(objectTypeKey(objectType), EventSelection{ObjectTypes: []string{objectType}}); err != nil {
			return nil, err
		}
	}
	if totalKeys <= 1 || len(picked) <= 1 {
		return picked, nil
	}
	sort.Slice(picked, func(i, j int) bool { return picked[i].Seq < picked[j].Seq })
	w := 0
	for i := range picked {
		if w > 0 && picked[w-1].Seq == picked[i].Seq {
			continue
		}
		picked[w] = picked[i]
		w++
	}
	clear(picked[w:])
	return picked[:w:w], nil
}
