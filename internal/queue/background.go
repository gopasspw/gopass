// Package queue implements a background queue for cleanup jobs.
package queue

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
)

type contextKey int

const (
	ctxKeyQueue contextKey = iota
)

// Queuer is a queue interface.
type Queuer interface {
	Add(Task) Task
	Close(context.Context) error
	Idle(time.Duration) error
}

// WithQueue adds the given queue to the context. Add a nil
// queue to disable queuing in this context.
func WithQueue(ctx context.Context, q *Queue) context.Context {
	return context.WithValue(ctx, ctxKeyQueue, q)
}

// GetQueue returns an existing queue from the context or
// returns a noop one.
func GetQueue(ctx context.Context) Queuer {
	if q, ok := ctx.Value(ctxKeyQueue).(*Queue); ok && q != nil {
		return q
	}

	return &noop{}
}

type noop struct{}

// Add always returns the task.
func (n *noop) Add(t Task) Task {
	return t
}

// Close always returns nil.
func (n *noop) Close(_ context.Context) error {
	return nil
}

// Idle always returns nil.
func (n *noop) Idle(_ time.Duration) error {
	return nil
}

// Task is a background task.
type Task func(ctx context.Context) (context.Context, error)

// Queue is a serialized background processing unit.
type Queue struct {
	mu     sync.Mutex
	notify chan struct{}
	done   chan struct{}
	idleCh chan struct{}
	work   []Task
	active int
	closed bool
	errs   []error
}

// New creates a new queue.
func New(ctx context.Context) *Queue {
	idleCh := make(chan struct{})
	close(idleCh)

	q := &Queue{
		notify: make(chan struct{}, 1),
		done:   make(chan struct{}),
		idleCh: idleCh,
	}
	go q.run(ctx)

	return q
}

func (q *Queue) run(ctx context.Context) {
	defer close(q.done)

	for {
		q.mu.Lock()
		for len(q.work) == 0 {
			if q.closed {
				q.mu.Unlock()
				debug.Log("all tasks done")

				return
			}
			q.mu.Unlock()
			<-q.notify
			q.mu.Lock()
		}

		t := q.work[0]
		q.work[0] = nil
		q.work = q.work[1:]
		if len(q.work) == 0 {
			q.work = nil
		}
		q.active++
		q.mu.Unlock()

		ctx2, err := runTask(ctx, t)
		if err != nil {
			out.Errorf(ctx, "Task failed: %s", err)
			q.mu.Lock()
			q.errs = append(q.errs, err)
			q.mu.Unlock()
		}
		if ctx2 != nil {
			// if a task returns a context, it is to transmit information to the next tasks in line
			// so replace the in-queue context with the new one
			// (each task has access to two contexts: one from the queue, and one from the function creating the task)
			ctx = ctx2
		}

		q.mu.Lock()
		q.active--
		if q.active == 0 && len(q.work) == 0 {
			close(q.idleCh)
		}
		q.mu.Unlock()
		debug.Log("Task done")
	}
}

func runTask(ctx context.Context, t Task) (context.Context, error) {
	var (
		nextCtx context.Context
		taskErr error
	)

	func() {
		defer func() {
			if r := recover(); r != nil {
				taskErr = fmt.Errorf("queued task panicked: %v", r)
			}
		}()

		nextCtx, taskErr = t(ctx)
	}()

	return nextCtx, taskErr
}

// Add enqueues a new task. If the queue is already closed, the task is
// returned to the caller for inline execution (matching noop behaviour).
func (q *Queue) Add(t Task) Task {
	if t == nil {
		return func(ctx2 context.Context) (context.Context, error) {
			return ctx2, nil
		}
	}

	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		debug.Log("queue closed, returning task for inline execution")

		return t
	}
	if len(q.work) == 0 && q.active == 0 {
		q.idleCh = make(chan struct{})
	}
	q.work = append(q.work, t)
	q.mu.Unlock()

	select {
	case q.notify <- struct{}{}:
	default:
	}

	debug.Log("enqueued task")

	return func(ctx2 context.Context) (context.Context, error) {
		return ctx2, nil
	}
}

// Idle waits until all currently enqueued tasks have finished executing.
// Returns an error if maxWait elapses before the queue drains.
func (q *Queue) Idle(maxWait time.Duration) error {
	q.mu.Lock()
	idleCh := q.idleCh
	q.mu.Unlock()

	timer := time.NewTimer(maxWait)
	defer timer.Stop()

	select {
	case <-idleCh:
		return nil
	case <-timer.C:
		return fmt.Errorf("timed out waiting for queue to drain")
	}
}

// Close waits for all tasks to be processed and returns any errors encountered
// by queued tasks. Close is idempotent and safe to call multiple times.
func (q *Queue) Close(ctx context.Context) error {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()

	select {
	case q.notify <- struct{}{}:
	default:
	}

	select {
	case <-q.done:
		q.mu.Lock()
		err := errors.Join(q.errs...)
		q.mu.Unlock()

		return err
	case <-ctx.Done():
		debug.Log("context canceled")

		return ctx.Err()
	}
}
