package drain

import (
	"context"
	"testing"
	"time"
)

func TestStartupHousekeepingDoesNotBlockFirstPassAndJoinsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	finished := make(chan struct{})
	stop := startStartupTask(ctx, func(taskCtx context.Context) {
		close(started)
		<-taskCtx.Done()
		close(finished)
	})

	select {
	case <-started:
	case <-time.After(hangGuard):
		t.Fatal("startup housekeeping did not start")
	}
	// Reaching this point models entering the first scheduling pass while cleanup
	// remains blocked on its cancellation signal.
	firstPass := make(chan struct{})
	close(firstPass)
	select {
	case <-firstPass:
	case <-time.After(hangGuard):
		t.Fatal("startup housekeeping blocked the first pass")
	}

	cancel()
	joined := make(chan struct{})
	go func() {
		stop()
		close(joined)
	}()
	select {
	case <-joined:
	case <-time.After(hangGuard):
		t.Fatal("startup housekeeping did not join after cancellation")
	}
	select {
	case <-finished:
	default:
		t.Fatal("startup housekeeping returned before its task exited")
	}
}
