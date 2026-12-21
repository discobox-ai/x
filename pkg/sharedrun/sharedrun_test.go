package sharedrun

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Callers that overlap one call share it and its result.
func TestDoSharesOneCall(t *testing.T) {
	var g Group[*int]
	var calls atomic.Int32
	release := make(chan struct{})
	want := new(int)
	fn := func(context.Context, func() bool) (*int, error) {
		calls.Add(1)
		<-release
		return want, nil
	}
	const callers = 5
	var wg sync.WaitGroup
	got := make(chan *int, callers)
	for range callers {
		wg.Go(func() {
			v, err := g.Do(context.Background(), fn)
			if err != nil {
				t.Errorf("Do: %v", err)
			}
			got <- v
		})
	}
	waitForWaiters(t, &g, callers)
	close(release)
	wg.Wait()
	close(got)
	for v := range got {
		if v != want {
			t.Errorf("a caller got %p, want the shared result %p", v, want)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d calls for %d overlapping callers, want 1", n, callers)
	}
}

// A call every caller left before it committed is canceled, and the next
// caller waits for it to return before starting its own: two never run at
// once.
func TestDoCancelsAnAbandonedCall(t *testing.T) {
	var g Group[int]
	var running, most atomic.Int32
	canceled := make(chan struct{})
	finish := make(chan struct{})
	var first atomic.Bool
	first.Store(true)
	fn := func(ctx context.Context, commit func() bool) (int, error) {
		n := running.Add(1)
		defer running.Add(-1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		if first.CompareAndSwap(true, false) {
			<-ctx.Done()
			if commit() {
				t.Error("an abandoned call committed")
			}
			close(canceled)
			<-finish
			return 0, ctx.Err()
		}
		return 2, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	left := make(chan error, 1)
	go func() {
		_, err := g.Do(ctx, fn)
		left <- err
	}()
	waitForWaiters(t, &g, 1)
	cancel()
	if err := <-left; !errors.Is(err, context.Canceled) {
		t.Fatalf("a caller that left got %v, want its context's error", err)
	}
	select {
	case <-canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("the call was not canceled when its only caller left")
	}
	next := make(chan int, 1)
	go func() {
		v, _ := g.Do(context.Background(), fn)
		next <- v
	}()
	select {
	case v := <-next:
		t.Fatalf("the next caller got %d while the abandoned call still ran", v)
	case <-time.After(50 * time.Millisecond):
	}
	close(finish)
	if v := <-next; v != 2 {
		t.Fatalf("the next caller got %d, want a call of its own", v)
	}
	if n := most.Load(); n != 1 {
		t.Fatalf("%d calls ran at once, want 1", n)
	}
}

// A committed call runs on after every caller has gone, and a later caller
// joins it rather than starting another.
func TestDoFinishesACommittedCall(t *testing.T) {
	var g Group[int]
	committed := make(chan struct{})
	finish := make(chan struct{})
	var calls atomic.Int32
	fn := func(ctx context.Context, commit func() bool) (int, error) {
		calls.Add(1)
		if !commit() {
			t.Error("a call with a caller waiting could not commit")
		}
		close(committed)
		<-finish
		if ctx.Err() != nil {
			t.Error("a committed call's context ended when its caller left")
		}
		return 3, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	left := make(chan error, 1)
	go func() {
		_, err := g.Do(ctx, fn)
		left <- err
	}()
	<-committed
	cancel()
	<-left
	later := make(chan int, 1)
	go func() {
		v, _ := g.Do(context.Background(), fn)
		later <- v
	}()
	waitForWaiters(t, &g, 1)
	close(finish)
	if v := <-later; v != 3 {
		t.Fatalf("a later caller got %d, want the committed call's 3", v)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d calls, want the committed one alone", n)
	}
}

// A panic in a call is every waiting caller's *PanicError, and the next
// caller starts a call of its own.
func TestDoRecoversAPanic(t *testing.T) {
	var g Group[int]
	_, err := g.Do(context.Background(), func(context.Context, func() bool) (int, error) {
		panic("boom")
	})
	var panicked *PanicError
	if !errors.As(err, &panicked) || panicked.Value != "boom" || len(panicked.Stack) == 0 {
		t.Fatalf("a call that panicked returned %v, want a *PanicError with its value and stack", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	v, err := g.Do(ctx, func(context.Context, func() bool) (int, error) { return 4, nil })
	if err != nil || v != 4 {
		t.Fatalf("the call after a panic = %d, %v; want a call of its own", v, err)
	}
}

// waitForWaiters waits until n callers wait on the running call.
func waitForWaiters[T any](t *testing.T, g *Group[T], n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		g.mu.Lock()
		waiting := 0
		if g.running != nil {
			waiting = g.running.waiters
		}
		g.mu.Unlock()
		if waiting == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d callers waiting, want %d", waiting, n)
		}
		time.Sleep(time.Millisecond)
	}
}

// A call that ends its goroutine with runtime.Goexit is ErrExited to its
// callers, not a zero result with no error.
func TestDoReportsAGoexit(t *testing.T) {
	var g Group[int]
	if _, err := g.Do(context.Background(), func(context.Context, func() bool) (int, error) {
		runtime.Goexit()
		return 1, nil
	}); !errors.Is(err, ErrExited) {
		t.Fatalf("a call that called runtime.Goexit returned %v, want ErrExited", err)
	}
}
