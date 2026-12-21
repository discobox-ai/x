// Package sharedrun runs one call at a time and shares it among the callers
// that overlap it. Unlike golang.org/x/sync/singleflight, the call stops when
// every caller waiting on it has gone, unless it has committed.
package sharedrun

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"sync"
)

// Group runs at most one call at a time. A caller that arrives while a call
// runs waits for that call and gets its result instead of starting another.
// The zero Group is ready to use. A Group must not be copied after first use.
type Group[T any] struct {
	mu      sync.Mutex
	running *run[T]
}

type run[T any] struct {
	done   chan struct{}
	cancel context.CancelFunc
	// waiters counts the callers still waiting for the result. committed and
	// abandoned are set at most once each, and never both: committed when the
	// call commits, abandoned when its last waiter leaves before that. Every
	// field above result is guarded by Group.mu; result and err are written
	// once, before done is closed.
	waiters   int
	committed bool
	abandoned bool
	result    T
	err       error
}

// Func is the call a Group runs. Its context is the call's own, not any
// caller's: it ends when every caller has gone, unless the call has
// committed. commit marks the call as one to finish whoever waits, from the
// point where stopping would leave work half done, and reports false when the
// call was already abandoned, in which case it should return.
type Func[T any] func(ctx context.Context, commit func() bool) (T, error)

// Do joins the call running in g, or starts fn as the call when none is, and
// returns that call's result. Every caller that joins one call gets the same
// result. It returns ctx's error once ctx ends first.
//
// A call whose callers have all gone before it committed is abandoned: its
// context is canceled and no caller joins it. A caller that arrives while an
// abandoned call is still returning waits for it to return and then starts
// its own, so two calls never run at once.
//
// A panic in fn is recovered and returned to every caller as a *PanicError,
// and fn ending its goroutine with runtime.Goexit as ErrExited.
func (g *Group[T]) Do(ctx context.Context, fn Func[T]) (T, error) {
	var zero T
	for {
		g.mu.Lock()
		r := g.running
		if r != nil && r.abandoned {
			g.mu.Unlock()
			select {
			case <-r.done:
				continue
			case <-ctx.Done():
				return zero, ctx.Err()
			}
		}
		if r == nil {
			runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
			r = &run[T]{done: make(chan struct{}), cancel: cancel}
			g.running = r
			go g.call(runCtx, r, fn)
		}
		r.waiters++
		g.mu.Unlock()
		select {
		case <-r.done:
			return r.result, r.err
		case <-ctx.Done():
			g.mu.Lock()
			r.waiters--
			if r.waiters == 0 && !r.committed {
				r.abandoned = true
				r.cancel()
			}
			g.mu.Unlock()
			return zero, ctx.Err()
		}
	}
}

// call runs fn on a goroutine of its own, where nothing else would recover a
// panic, and always finishes the run: a run whose done is never closed would
// hold every later caller.
func (g *Group[T]) call(ctx context.Context, r *run[T], fn Func[T]) {
	returned := false
	defer func() {
		var zero T
		if p := recover(); p != nil {
			r.result, r.err = zero, &PanicError{Value: p, Stack: debug.Stack()}
		} else if !returned {
			// runtime.Goexit, which recover does not see.
			r.result, r.err = zero, ErrExited
		}
		g.mu.Lock()
		g.running = nil
		g.mu.Unlock()
		r.cancel()
		close(r.done)
	}()
	commit := func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		if r.abandoned {
			return false
		}
		r.committed = true
		return true
	}
	r.result, r.err = fn(ctx, commit)
	returned = true
}

// ErrExited is a call that ended its goroutine with runtime.Goexit instead of
// returning, as t.FailNow does in a test.
var ErrExited = errors.New("sharedrun: call exited without returning")

// PanicError is a panic in a call, recovered.
type PanicError struct {
	// Value is what the call panicked with.
	Value any
	// Stack is the call's stack when it panicked.
	Stack []byte
}

func (e *PanicError) Error() string {
	return fmt.Sprintf("sharedrun: call panicked: %v", e.Value)
}
