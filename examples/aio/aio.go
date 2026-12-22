// Package aio shows how Go works with Python's async functions.
package aio

import (
	"context"
	"errors"
	"iter"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/blacklap007/nanogopy/py"
)

// ErrEmpty means there was nothing to do.
var ErrEmpty = errors.New("empty")

var stopped atomic.Int64

// Stopped counts the calls and producers that saw their context cancelled.
func Stopped() int { return int(stopped.Load()) }

// Echo returns s after a while.
//
//py:async
//py:default delay=None
func Echo(ctx context.Context, s string, delay *time.Duration) (string, error) {
	if s == "" {
		return "", ErrEmpty
	}
	if delay == nil {
		return s, nil
	}
	select {
	case <-time.After(*delay):
		return s, nil
	case <-ctx.Done():
		stopped.Add(1)
		return "", ctx.Err()
	}
}

// Deaf ignores cancellation.
//
//py:async
func Deaf(delay time.Duration) int {
	time.Sleep(delay)
	return 1
}

// Panic panics in the goroutine.
//
//py:async
func Panic() { panic("boom") }

// Goexit ends the goroutine.
//
//py:async
func Goexit() { runtime.Goexit() }

// Sum reads Python's buffer in place while Python does something else.
//
//py:async
//py:borrow data
func Sum(ctx context.Context, data []float64, delay time.Duration) (sum float64) {
	time.Sleep(delay)
	for _, x := range data {
		sum += x
	}
	return
}

// Upper has an argument and a result that need memory management.
//
//py:async
func Upper(ctx context.Context, in map[string][]string) map[string][]string {
	out := map[string][]string{}
	for k, v := range in {
		for _, s := range v {
			out[k] = append(out[k], strings.ToUpper(s))
		}
	}
	return out
}

// Map calls f for each element at the same time.
//
//py:async
func Map(ctx context.Context, xs []int, f func(int) (string, error)) ([]string, error) {
	out := make([]string, len(xs))
	errs := make([]error, len(xs))
	var wg sync.WaitGroup
	for i, x := range xs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i], errs[i] = f(x)
		}()
	}
	wg.Wait()
	return out, errors.Join(errs...)
}

// MapBlocking is the same, for callers without an event loop.
func MapBlocking(xs []int, f func(int) (string, error)) ([]string, error) {
	return Map(context.Background(), xs, f)
}

// Direct calls f without another goroutine.
func Direct(f func(int) (string, error)) (string, error) { return f(1) }

// Classify tells which Go errors the exception of f stands for.
//
//py:async
func Classify(ctx context.Context, f func() error) string {
	err := f()
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, ErrEmpty):
		return "empty"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	return err.Error()
}

// Handler can be implemented by a Python class with async methods.
type Handler interface {
	Handle(n int) (int, error)
}

//py:async
func Run(ctx context.Context, h Handler, n int) (int, error) { return h.Handle(n) }

// CallObject calls and awaits any Python object.
//
//py:async
func CallObject(ctx context.Context, f *py.Object, x int) (*py.Object, error) {
	r, err := f.Call(x)
	if err != nil {
		return nil, err
	}
	return r.Await()
}

// Keeper calls a stored callback later.
type Keeper struct {
	f    func(int) (string, error)
	last chan string
}

func NewKeeper(f func(int) (string, error)) *Keeper {
	return &Keeper{f, make(chan string, 1000)}
}

// Fire calls the callback from a goroutine and returns at once.
func (k *Keeper) Fire(n int, delay time.Duration) {
	go func() {
		time.Sleep(delay)
		s, err := k.f(n)
		if err != nil {
			s = "error: " + err.Error()
		}
		k.last <- s
	}()
}

// CallHolding calls the callback directly, without releasing the GIL before.
//
//py:hold-gil
func (k *Keeper) CallHolding(n int) string {
	s, err := k.f(n)
	if err != nil {
		return "error: " + err.Error()
	}
	return s
}

// Next waits for the result of a call to Fire.
//
//py:async
func (k *Keeper) Next(ctx context.Context) (string, error) {
	select {
	case s := <-k.last:
		return s, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// NextBlocking is Next for callers without an event loop.
func (k *Keeper) NextBlocking() string { return <-k.last }

// Ticks counts until the iterator is dropped.
//
//py:async
func Ticks(ctx context.Context, every time.Duration) <-chan int {
	ch := make(chan int)
	go func() {
		defer close(ch)
		defer stopped.Add(1)
		for i := 0; ; i++ {
			select {
			case <-time.After(every):
			case <-ctx.Done():
				return
			}
			select {
			case ch <- i:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch
}

// Pairs is a push iterator.
//
//py:async
func Pairs(n int, delay time.Duration) (iter.Seq2[int, string], error) {
	if n < 0 {
		return nil, ErrEmpty
	}
	return func(yield func(int, string) bool) {
		defer stopped.Add(1)
		for i := range n {
			time.Sleep(delay)
			if !yield(i, strings.Repeat("x", i)) {
				return
			}
		}
	}, nil
}
