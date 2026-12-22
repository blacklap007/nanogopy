// Package torture gives run_torture.py ways to abuse references between Python and
// Go. Not an example of good style.
package torture

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/blacklap007/nanogopy/py"
)

// Cell is a Go object with every kind of reference to Python. Fields are for
// single-threaded use; goroutines go through World.
type Cell struct {
	Obj  *py.Object
	Fn   func(int) (int, error)
	Next *Cell
	List []*py.Object
	Map  map[string]*py.Object
	any  any
	fn   func() *py.Object
}

// Hide stores o where only Go can see it.
func (c *Cell) Hide(o *py.Object, how int) {
	switch how % 3 {
	case 0:
		c.any = map[int]any{1: []any{o}}
	case 1:
		c.fn = func() *py.Object { return o }
	case 2:
		ch := make(chan *py.Object, 1)
		ch <- o
		c.any = ch
	}
}

func (c *Cell) Closure() func() *Cell { return func() *Cell { return c } }

// World is shared between goroutines and Python threads.
type World struct {
	mu    sync.Mutex
	slots []*py.Object
	cells []*Cell
	ch    chan *py.Object
	calls atomic.Int64
	fail  atomic.Pointer[error]
}

func NewWorld(n int) *World {
	return &World{slots: make([]*py.Object, n), cells: make([]*Cell, n), ch: make(chan *py.Object, n)}
}

func (w *World) failed(err error) {
	if err != nil {
		w.fail.CompareAndSwap(nil, &err)
	}
}
func (w *World) Check() error {
	if p := w.fail.Load(); p != nil {
		return *p
	}
	return nil
}
func (w *World) Calls() int { return int(w.calls.Load()) }

func (w *World) swap(o *py.Object) *py.Object {
	w.mu.Lock()
	defer w.mu.Unlock()
	i := rand.IntN(len(w.slots))
	o, w.slots[i] = w.slots[i], o
	return o
}

// Swap stores o in a random slot and returns what was there.
func (w *World) Swap(o *py.Object) *py.Object { return w.swap(o) }
func (w *World) SwapCell(c *Cell) *Cell {
	w.mu.Lock()
	defer w.mu.Unlock()
	i := rand.IntN(len(w.cells))
	c, w.cells[i] = w.cells[i], c
	return c
}
func (w *World) Clear() {
	w.mu.Lock()
	defer w.mu.Unlock()
	clear(w.slots)
	clear(w.cells)
	for {
		select {
		case <-w.ch:
		default:
			return
		}
	}
}

func (w *World) use(o *py.Object) {
	if o == nil {
		return
	}
	i := rand.IntN(1 << 30)
	r, err := o.Call(i)
	if err != nil {
		w.failed(err)
		return
	}
	if v, err := py.As[int](r); err != nil || v != i+1 {
		w.failed(fmt.Errorf("call returned %v, %v; want %d", v, err, i+1))
	}
	w.calls.Add(1)
}

// Churn starts goroutines that move references between slots, a channel, their
// stacks and Python, and use them. The result stops them and waits.
func (w *World) Churn(n int) func() {
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for g := 0; g < n; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var local *py.Object // held by nothing but this stack
			for {
				select {
				case <-stop:
					return
				default:
				}
				switch rand.IntN(9) {
				case 0, 1:
					local = w.swap(local)
				case 2:
					select {
					case w.ch <- local:
						local = nil
					default:
					}
				case 3:
					select {
					case local = <-w.ch:
					default:
					}
				case 4, 5:
					w.use(local)
				case 6: // a new cycle, made entirely by a goroutine
					if local != nil {
						c := &Cell{Obj: local, List: []*py.Object{local}}
						c.Hide(local, rand.IntN(3))
						_, err := local.CallMethod("hold", c)
						w.failed(err)
					}
				case 7: // from strong to weak and back
					if local != nil {
						wk, err := local.Weak()
						if err != nil { // also at interpreter exit
							w.failed(err)
							continue
						}
						old := local
						local = wk.Get()
						if local == nil || !local.Is(old) {
							w.failed(errors.New("weak reference died while a strong one existed"))
						}
						runtime.KeepAlive(old)
					}
				case 8: // a second, explicitly released reference
					if local != nil {
						o, err := local.CallMethod("me")
						if err != nil {
							w.failed(err)
							continue
						}
						go func() { w.use(o); o.Release() }()
					}
				}
			}
		}()
	}
	return func() { close(stop); wg.Wait() }
}

// CollectLoop runs both garbage collectors from goroutines, Python's at the
// given interval.
func (w *World) CollectLoop(every time.Duration) func() {
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				runtime.GC()
			}
		}
	}()
	go func() {
		defer wg.Done()
		mod, err := py.Import("gc")
		if err != nil {
			w.failed(err)
			return
		}
		for {
			select {
			case <-stop:
				return
			case <-time.After(every):
				_, err := mod.CallMethod("collect")
				w.failed(err)
			}
		}
	}()
	return func() { close(stop); wg.Wait() }
}

// ReleaseDuring releases o while another goroutine is about to use it. Nothing
// else refers to o, so only the reference count of the operation protects it.
func (w *World) ReleaseDuring(o *py.Object) {
	ready := make(chan struct{})
	go func() {
		close(ready)
		if r, err := o.Call(1); err == nil {
			w.calls.Add(1)
			if v, _ := py.As[int](r); v != 2 {
				w.failed(fmt.Errorf("call returned %v, want 2", v))
			}
		} else if !errors.Is(err, py.ErrReleased) {
			w.failed(err)
		}
	}()
	<-ready
	for i := rand.IntN(300); i > 0; i-- { // vary the moment
		runtime.Gosched()
	}
	o.Release()
}

// Park holds o on the stack of a goroutine and nowhere else.
func Park(o *py.Object) func() {
	quit := make(chan struct{})
	started := make(chan struct{})
	go func(o *py.Object) {
		close(started)
		<-quit
		runtime.KeepAlive(o)
	}(o)
	<-started
	return func() { close(quit) }
}

// Many returns n references to one object.
func Many(o *py.Object, n int) []*py.Object {
	out := make([]*py.Object, n)
	for i := range out {
		out[i], _ = o.CallMethod("me")
	}
	return out
}

func GC() { runtime.GC() }

// Flood sends numbers from several goroutines as fast as it can, until the
// queue is closed. Each number is the sender's times 1<<32, plus 1, 2, 3...
func Flood(f func(int) error, senders, size int, full py.Full) *py.Subscription {
	q := py.NewQueue(size, full, f)
	for s := range senders {
		go func() {
			for i := s<<32 + 1; ; i++ {
				q.Send(i)
				select {
				case <-q.Done():
					return
				default:
				}
			}
		}()
	}
	return q.Subscription()
}

// Relay passes n through f after a while, from another goroutine.
//
//py:async
func Relay(ctx context.Context, n int, delay time.Duration, f func(int) (int, error)) (int, error) {
	time.Sleep(delay)
	type result struct {
		n   int
		err error
	}
	ch := make(chan result, 1)
	go func() {
		n, err := f(n)
		ch <- result{n, err}
	}()
	select {
	case r := <-ch:
		return r.n, r.err
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// RelayAny does the same with an arbitrary object, and awaits by hand.
//
//py:async
func RelayAny(ctx context.Context, f, x *py.Object) (*py.Object, error) {
	r, err := f.Call(x)
	if err != nil {
		return nil, err
	}
	return r.Await()
}

// Numbers sends 0, 1, 2... until ctx ends.
//
//py:async
func Numbers(ctx context.Context) <-chan int {
	ch := make(chan int)
	go func() {
		defer close(ch)
		for i := 0; ; i++ {
			select {
			case ch <- i:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch
}
