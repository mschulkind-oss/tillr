package backgroundtask

import (
	"testing"
	"time"
)

// A background task must not hold its caller: Trigger returns while the work
// is still blocked, and a second Trigger while the work is in flight is dropped
// rather than queued behind it.
func TestBackgroundTaskTriggerDoesNotBlockAndDropsOverlap(t *testing.T) {
	var task Task
	release := make(chan struct{})
	started := make(chan struct{})
	ran := 0
	done := make(chan struct{})

	if !task.Trigger(func() {
		ran++
		close(started)
		<-release
		close(done)
	}) {
		t.Fatal("first Trigger on an idle task was refused")
	}
	select {
	case <-started:
	case <-time.After(5 * time.Minute):
		t.Fatal("background work never started")
	}
	if task.Trigger(func() { ran++ }) {
		t.Fatal("second Trigger while work is in flight was accepted")
	}
	close(release)
	task.Wait()
	if ran != 1 {
		t.Fatalf("work ran %d times, want exactly 1 (overlap must be dropped)", ran)
	}
	select {
	case <-done:
	default:
		t.Fatal("Wait returned before the background work finished")
	}
}

// After the work finishes, the task is idle again and accepts a new trigger.
func TestBackgroundTaskReopensAfterFinishing(t *testing.T) {
	var task Task
	ran := make(chan struct{}, 2)
	task.Trigger(func() { ran <- struct{}{} })
	task.Wait()
	if !task.Trigger(func() { ran <- struct{}{} }) {
		t.Fatal("Trigger refused on an idle task after the previous work finished")
	}
	task.Wait()
	if len(ran) != 2 {
		t.Fatalf("expected two runs, got %d", len(ran))
	}
}
