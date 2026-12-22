package py

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// gated returns a callback that takes one event for each value sent to gate.
func gated() (fn func(int) error, gate chan error, started chan int) {
	gate, started = make(chan error), make(chan int, 10000)
	return func(i int) error { started <- i; return <-gate }, gate, started
}

func wait(t *testing.T, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !cond(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timeout")
		}
	}
}

func TestQueueDrop(t *testing.T) {
	for full, want := range map[Full][]int{DropOldest: {0, 18, 19, 20}, DropNewest: {0, 1, 2, 3}} {
		fn, gate, started := gated()
		q := NewQueue(3, full, fn)
		q.Send(0)
		got := []int{<-started} // now 0 is in progress and does not count
		for i := 1; i <= 20; i++ {
			if ok := q.Send(i); ok != (full == DropOldest || i <= 3) {
				t.Errorf("%s: Send(%d) = %v", full, i, ok)
			}
		}
		for range 3 {
			gate <- nil
			got = append(got, <-started)
		}
		gate <- nil
		if !slices.Equal(got, want) || q.Dropped() != 17 {
			t.Errorf("%s: got %v, dropped %d", full, got, q.Dropped())
		}
	}
}

func TestQueueBlock(t *testing.T) {
	const senders, each = 8, 2000
	last, count := [senders]int{}, 0
	busy := atomic.Bool{}
	q := NewQueue(3, Block, func(e [2]int) error {
		if !busy.CompareAndSwap(false, true) {
			t.Error("two callbacks at once")
		}
		if e[1] != last[e[0]]+1 {
			t.Errorf("sender %d: %d after %d", e[0], e[1], last[e[0]])
		}
		last[e[0]] = e[1]
		count++
		busy.Store(false)
		return nil
	})
	var wg sync.WaitGroup
	for s := range senders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				if !q.Send([2]int{s, i + 1}) {
					t.Error("not accepted")
				}
			}
		}()
	}
	wg.Wait()
	idle := func() bool { q.s.mu.Lock(); defer q.s.mu.Unlock(); return !q.running }
	wait(t, idle)
	if count != senders*each || q.Dropped() != 0 {
		t.Errorf("got %d, dropped %d", count, q.Dropped())
	}
}

func TestQueueWait(t *testing.T) {
	fn, gate, started := gated()
	q := NewQueue(1, Block, fn)
	q.Send(0)
	<-started
	q.Send(1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if q.SendContext(ctx, 2) {
		t.Error("accepted although full")
	}
	res := make(chan bool)
	for range 3 {
		go func() { res <- q.Send(3) }()
	}
	time.Sleep(10 * time.Millisecond)
	if err := q.Close(); err != nil {
		t.Error(err)
	}
	for range 3 {
		if <-res {
			t.Error("accepted after Close")
		}
	}
	late := errors.New("late")
	gate <- late // the callback in progress still ends, and its error is kept
	wait(t, func() bool { return q.Err() == late })
	if q.Close() != late || q.Send(4) || len(started) != 0 {
		t.Error("closed queue is not closed")
	}
}

func TestQueueError(t *testing.T) {
	bad := errors.New("bad")
	n := 0
	q := NewQueue(100, Block, func(i int) error {
		if n++; i == 3 {
			return bad
		}
		return nil
	})
	for i := range 50 {
		q.Send(i)
	}
	<-q.Done()
	if q.Err() != bad || q.Subscription().Close() != bad || q.Send(1) || n != 4 {
		t.Error(q.Err(), n)
	}
}

// The callback may use its own queue.
func TestQueueFromCallback(t *testing.T) {
	var q *Queue[int]
	var ready sync.WaitGroup
	ready.Add(1)
	q = NewQueue(2, DropOldest, func(i int) error {
		ready.Wait()
		if q.Send(i + 1); i == 100 {
			q.Close()
		}
		return nil
	})
	ready.Done()
	q.Send(0)
	<-q.Done()
}

func TestQueueArguments(t *testing.T) {
	ok := func(int) error { return nil }
	for _, f := range []func(){
		func() { NewQueue(0, Block, ok) },
		func() { NewQueue(1, "", ok) },
		func() { NewQueue(1, "drop", ok) },
		func() { NewQueue[int](1, Block, nil) },
	} {
		func() {
			defer func() {
				if _, ok := recover().(interface{ ValueError() string }); !ok {
					t.Error("wrong or no panic")
				}
			}()
			f()
		}()
	}
}

// A queue needs memory for what it holds, not for what it could hold or for
// what has passed through.
func TestQueueMemory(t *testing.T) {
	fn, gate, started := gated()
	q := NewQueue(1<<40, DropOldest, fn)
	for i := range 20 {
		q.Send(i)
	}
	<-started
	if len(q.ring) > 64 {
		t.Errorf("room for %d events", len(q.ring))
	}
	close(gate)

	small := NewQueue(10, DropOldest, func(int) error { time.Sleep(time.Microsecond); return nil })
	for i := range 100000 {
		small.Send(i)
	}
	if len(small.ring) > 10 {
		t.Errorf("room for %d events", len(small.ring))
	}
}

// An idle queue that nothing refers to is freed without Close.
func TestQueueForgotten(t *testing.T) {
	before := runtime.NumGoroutine()
	var freed atomic.Int32
	const n = 100
	for range n {
		big := new([1000]int)
		runtime.AddCleanup(big, func(int) { freed.Add(1) }, 0)
		q := NewQueue(5, Block, func(i int) error { big[0] += i; return nil })
		q.Send(1)
	}
	wait(t, func() bool { runtime.GC(); return freed.Load() == n && runtime.NumGoroutine() <= before })
}
