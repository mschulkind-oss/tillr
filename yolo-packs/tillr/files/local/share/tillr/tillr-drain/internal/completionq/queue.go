package completionq

import "sync"

// Queue is an unbounded FIFO with a wake signal. The zero value is ready to use.
// Push never blocks. The wake channel holds a token exactly while the queue is
// non-empty, so a consumer selects on Wake and then calls TryPop.
type Queue[T any] struct {
	mu    sync.Mutex
	items []T
	wake  chan struct{}
}

func (q *Queue[T]) wakeLocked() chan struct{} {
	if q.wake == nil {
		q.wake = make(chan struct{}, 1)
	}
	return q.wake
}

// Push appends v and signals the consumer without blocking.
func (q *Queue[T]) Push(v T) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.items = append(q.items, v)
	select {
	case q.wakeLocked() <- struct{}{}:
	default:
	}
}

// TryPop removes and returns the oldest item, or reports false when empty.
func (q *Queue[T]) TryPop() (T, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var zero T
	if len(q.items) == 0 {
		return zero, false
	}
	v := q.items[0]
	q.items[0] = zero
	q.items = q.items[1:]
	if len(q.items) == 0 {
		q.items = nil
		select {
		case <-q.wakeLocked():
		default:
		}
	}
	return v, true
}

// Len reports how many items are queued.
func (q *Queue[T]) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items)
}

// Wake returns a channel that is ready while the queue is non-empty. A nil
// queue pointer is not valid; a consumer that wants no wake uses a nil channel.
func (q *Queue[T]) Wake() <-chan struct{} {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.wakeLocked()
}

// Take blocks until an item is available and returns it.
func (q *Queue[T]) Take() T {
	for {
		if v, ok := q.TryPop(); ok {
			return v
		}
		<-q.Wake()
	}
}
