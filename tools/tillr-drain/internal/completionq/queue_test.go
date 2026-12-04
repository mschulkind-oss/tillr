package completionq

import (
	"testing"
	"time"
)

func TestQueuePushNeverBlocksAndKeepsOrder(t *testing.T) {
	var q Queue[int]
	done := make(chan struct{})
	go func() {
		for i := 0; i < 1000; i++ {
			q.Push(i)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Minute):
		t.Fatal("Push blocked with no reader")
	}
	if q.Len() != 1000 {
		t.Fatalf("Len = %d, want 1000", q.Len())
	}
	for i := 0; i < 1000; i++ {
		v, ok := q.TryPop()
		if !ok || v != i {
			t.Fatalf("pop %d = %d, %v", i, v, ok)
		}
	}
	if _, ok := q.TryPop(); ok {
		t.Fatal("empty queue popped")
	}
}

func TestQueueWakeHoldsTokenOnlyWhileNonEmpty(t *testing.T) {
	var q Queue[string]
	select {
	case <-q.Wake():
		t.Fatal("empty queue woke")
	default:
	}
	q.Push("a")
	q.Push("b")
	q.TryPop()
	select {
	case <-q.Wake():
	default:
		t.Fatal("non-empty queue did not wake")
	}
	q.Push("c") // the token was consumed above; a push re-signals
	q.TryPop()
	q.TryPop()
	select {
	case <-q.Wake():
		t.Fatal("drained queue left a stale wake")
	default:
	}
}

func TestQueueTakeBlocksUntilPush(t *testing.T) {
	var q Queue[int]
	got := make(chan int, 1)
	go func() { got <- q.Take() }()
	q.Push(7)
	select {
	case v := <-got:
		if v != 7 {
			t.Fatalf("Take = %d", v)
		}
	case <-time.After(5 * time.Minute):
		t.Fatal("Take did not wake")
	}
}
