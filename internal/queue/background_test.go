package queue

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestQueue_Add(t *testing.T) {
	ctx := t.Context()
	q := New(ctx)

	var ran atomic.Bool
	task := func(ctx context.Context) (context.Context, error) {
		ran.Store(true)

		return ctx, nil
	}

	q.Add(task)

	if err := q.Close(ctx); err != nil {
		t.Fatalf("Close returned unexpected error: %v", err)
	}
	if !ran.Load() {
		t.Errorf("expected queued task to execute")
	}
}

func TestQueue_Close(t *testing.T) {
	ctx := t.Context()
	q := New(ctx)

	task := func(ctx context.Context) (context.Context, error) {
		time.Sleep(100 * time.Millisecond)

		return ctx, nil
	}

	q.Add(task)
	q.Add(task)

	err := q.Close(ctx)
	if err != nil {
		t.Errorf("expected no error, got %v", err)
	}
}

func TestQueue_Idle(t *testing.T) {
	ctx := t.Context()
	q := New(ctx)

	task := func(ctx context.Context) (context.Context, error) {
		time.Sleep(100 * time.Millisecond)

		return ctx, nil
	}

	q.Add(task)

	err := q.Idle(200 * time.Millisecond)
	if err != nil {
		t.Errorf("expected no error, got %v", err)
	}

	q.Add(task)

	err = q.Idle(50 * time.Millisecond)
	if err == nil {
		t.Errorf("expected timeout error, got nil")
	}
}

func TestWithQueue(t *testing.T) {
	ctx := t.Context()
	q := New(ctx)

	ctxWithQueue := WithQueue(ctx, q)
	if GetQueue(ctxWithQueue) != q {
		t.Errorf("expected queue to be set in context")
	}
}

func TestGetQueue(t *testing.T) {
	ctx := t.Context()

	q := GetQueue(ctx)
	if _, ok := q.(*noop); !ok {
		t.Errorf("expected noop queue, got %T", q)
	}
}

// TestQueue_Idle_WaitsForExecution verifies that Idle() waits until the task
// has fully finished executing, not merely been dequeued from the channel.
func TestQueue_Idle_WaitsForExecution(t *testing.T) {
	ctx := t.Context()
	q := New(ctx)

	started := make(chan struct{})
	finished := make(chan struct{})

	task := func(ctx context.Context) (context.Context, error) {
		close(started)
		time.Sleep(150 * time.Millisecond)
		close(finished)

		return ctx, nil
	}

	q.Add(task)

	// Wait until the task has started so the channel is empty but execution is ongoing.
	<-started

	err := q.Idle(500 * time.Millisecond)
	if err != nil {
		t.Fatalf("Idle returned unexpected error: %v", err)
	}

	select {
	case <-finished:
		// expected: task completed before Idle returned
	default:
		t.Error("Idle returned before the task finished executing")
	}

	_ = q.Close(ctx)
}

// TestQueue_Add_AfterClose verifies that calling Add after Close does not panic
// and instead returns the task for inline execution.
func TestQueue_Add_AfterClose(t *testing.T) {
	ctx := t.Context()
	q := New(ctx)

	if err := q.Close(ctx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	executed := false
	task := func(ctx context.Context) (context.Context, error) {
		executed = true

		return ctx, nil
	}

	// Must not panic; returned task should be callable inline.
	returned := q.Add(task)
	_, err := returned(ctx)
	if err != nil {
		t.Fatalf("inline task returned error: %v", err)
	}

	if !executed {
		t.Error("expected task to be executed inline after queue was closed")
	}
}

func TestQueue_DoubleCloseIdempotent(t *testing.T) {
	ctx := t.Context()
	q := New(ctx)

	q.Add(func(ctx context.Context) (context.Context, error) {
		return ctx, nil
	})

	if err := q.Close(ctx); err != nil {
		t.Fatalf("first Close failed: %v", err)
	}
	if err := q.Close(ctx); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}
}

func TestQueue_ConcurrentAddIdleCloseRace(t *testing.T) {
	ctx := t.Context()
	q := New(ctx)

	var count atomic.Int64
	var wg sync.WaitGroup

	// Hammer Add and Idle concurrently across multiple goroutines.
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				q.Add(func(ctx context.Context) (context.Context, error) {
					count.Add(1)

					return ctx, nil
				})
			}
		}()
	}

	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				_ = q.Idle(50 * time.Millisecond)
			}
		}()
	}

	wg.Wait()
	if err := q.Idle(2 * time.Second); err != nil {
		t.Fatalf("Idle failed: %v", err)
	}
	if err := q.Close(ctx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if got := count.Load(); got != 400 {
		t.Fatalf("expected 400 tasks executed, got %d", got)
	}
}

func TestQueue_ReentrantAddAndOver1024Tasks(t *testing.T) {
	ctx := t.Context()
	q := New(ctx)

	var count atomic.Int64
	for range 1200 {
		q.Add(func(ctx context.Context) (context.Context, error) {
			count.Add(1)

			return ctx, nil
		})
	}

	// Re-entrant Add from inside a running task must not deadlock.
	q.Add(func(ctx context.Context) (context.Context, error) {
		t2 := q.Add(func(ctx context.Context) (context.Context, error) {
			count.Add(1)

			return ctx, nil
		})

		return t2(ctx)
	})

	if err := q.Idle(2 * time.Second); err != nil {
		t.Fatalf("Idle failed: %v", err)
	}
	if err := q.Close(ctx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if got := count.Load(); got != 1201 {
		t.Fatalf("expected 1201 tasks executed, got %d", got)
	}
}

func TestQueue_ErrorAndPanicSurfacedOnClose(t *testing.T) {
	ctx := t.Context()
	q := New(ctx)

	wantErr := errors.New("task boom")
	var afterPanic atomic.Bool

	q.Add(func(ctx context.Context) (context.Context, error) {
		return ctx, wantErr
	})
	q.Add(func(ctx context.Context) (context.Context, error) {
		panic("unexpected panic")
	})
	q.Add(func(ctx context.Context) (context.Context, error) {
		afterPanic.Store(true)

		return ctx, nil
	})

	if err := q.Idle(2 * time.Second); err != nil {
		t.Fatalf("Idle should complete even after task panic: %v", err)
	}
	if !afterPanic.Load() {
		t.Fatal("subsequent task after panic should still execute")
	}

	err := q.Close(ctx)
	if !errors.Is(err, wantErr) {
		t.Fatalf("expected Close to wrap %v, got %v", wantErr, err)
	}
}

func TestQueue_ConcurrentAddIdleAndMultiCloseRace(t *testing.T) {
	ctx := t.Context()
	q := New(ctx)

	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 30 {
				q.Add(func(ctx context.Context) (context.Context, error) {
					return ctx, nil
				})
			}
		}()
	}

	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = q.Idle(50 * time.Millisecond)
			_ = q.Close(ctx)
		}()
	}

	wg.Wait()
	_ = q.Close(ctx)
}
