package py

import (
	"context"
	"fmt"
	"sync"
)

// Full says what a Queue does with a new event when it is full. A parameter of
// this type takes one of these strings in Python.
type Full string

const (
	Block      Full = "block"       // Send waits until there is room
	DropOldest Full = "drop_oldest" // the event that has waited longest is lost
	DropNewest Full = "drop_newest" // the new event is lost
)

// Queue delivers events to a callback, one at a time and in the order of Send.
// It holds a limited number of events, so a source that is faster than the
// callback cannot fill the memory:
//
//	func (f *Feed) Subscribe(cb func(Event) error, size int, full py.Full) *py.Subscription {
//		q := py.NewQueue(size, full, cb)
//		f.add(q) // calls q.Send for each event
//		return q.Subscription()
//	}
//
// The first error of the callback closes the queue; Err returns it.
//
// The queue needs no goroutine while it is empty. If neither Go nor Python uses
// it any more, it is freed together with the callback, also without Close.
// All methods may be called from any goroutine, and from the callback.
type Queue[T any] struct {
	s     *Subscription
	size  int
	full  Full
	space chan struct{} // tells one waiting Send that there may be room

	// Guarded by s.mu.
	fn      func(T) error
	ring    []T // grows up to size
	head, n int
	running bool // a goroutine is delivering
}

// Subscription is the part of a Queue that does not depend on the type of the
// events. As the result of a bound function, it is a GoSubscription in Python,
// with the attribute dropped, the methods check and close, and support for the
// with statement.
type Subscription struct {
	mu      sync.Mutex
	done    chan struct{}
	closed  bool
	dropped int
	err     error
	discard func() // called with mu locked
}

// argError is raised as ValueError in Python.
type argError string

func (e argError) Error() string      { return "py: " + string(e) }
func (e argError) ValueError() string { return string(e) }

// NewQueue returns a queue that holds up to size events, not counting the one
// that the callback is working on. For a source of which only the latest value
// matters, use DropOldest with size 1.
//
// It panics if an argument is not valid, since these often come from Python.
// There, the panic is a ValueError. The callback must not be nil, which is None
// in Python. If you pass a function that calls it, check that yourself.
func NewQueue[T any](size int, full Full, callback func(T) error) *Queue[T] {
	switch {
	case callback == nil:
		panic(argError("a callback is required"))
	case size < 1:
		panic(argError(fmt.Sprintf("the queue size must be at least 1, not %d", size)))
	case !full.Valid():
		panic(argError(fmt.Sprintf("full must be 'block', 'drop_oldest' or 'drop_newest', not '%s'", string(full))))
	}
	q := &Queue[T]{size: size, full: full, fn: callback, space: make(chan struct{}, 1)}
	q.s = &Subscription{done: make(chan struct{}), discard: func() { q.fn, q.ring, q.head, q.n = nil, nil, 0, 0 }}
	return q
}

// Valid reports whether f is one of the constants.
func (f Full) Valid() bool { return f == Block || f == DropOldest || f == DropNewest }

// Send adds an event. It reports false if the event was not accepted, because
// the queue is closed, or full with DropNewest.
//
// With Block, it may wait for the callback. It would wait forever if the
// callback itself calls it and the queue is full; use SendContext with a
// timeout there, or another mode.
func (q *Queue[T]) Send(event T) bool { return q.SendContext(context.Background(), event) }

// SendContext is like Send, but it stops waiting and reports false when ctx is
// done.
func (q *Queue[T]) SendContext(ctx context.Context, event T) bool {
	s := q.s
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return false
		}
		if q.n == q.size && q.full == DropOldest {
			q.pop()
			s.dropped++
		}
		if q.n < q.size {
			q.push(event)
			if !q.running {
				q.running = true
				go q.deliver()
			}
			room := q.n < q.size
			s.mu.Unlock()
			if room {
				q.signal() // several others may be waiting
			}
			return true
		}
		if q.full == DropNewest {
			s.dropped++
			s.mu.Unlock()
			return false
		}
		s.mu.Unlock()
		select {
		case <-q.space:
		case <-s.done:
			return false
		case <-ctx.Done():
			return false
		}
	}
}

// deliver runs until the queue is empty or closed.
func (q *Queue[T]) deliver() {
	for {
		q.s.mu.Lock()
		if q.n == 0 {
			q.running = false
			q.s.mu.Unlock()
			return
		}
		event, fn := q.pop(), q.fn
		q.s.mu.Unlock()
		q.signal()
		if err := fn(event); err != nil {
			q.s.end(err)
		}
	}
}

func (q *Queue[T]) signal() {
	select {
	case q.space <- struct{}{}:
	default:
	}
}

func (q *Queue[T]) push(event T) {
	if q.n == len(q.ring) {
		// Not all at once: the size may be a large number just to be safe.
		ring := make([]T, min(max(8, 2*q.n), q.size))
		k := copy(ring, q.ring[q.head:])
		copy(ring[k:], q.ring[:q.head])
		q.ring, q.head = ring, 0
	}
	q.ring[(q.head+q.n)%len(q.ring)] = event
	q.n++
}

func (q *Queue[T]) pop() T {
	var zero T
	event := q.ring[q.head]
	q.ring[q.head] = zero
	q.head = (q.head + 1) % len(q.ring)
	q.n--
	return event
}

// Subscription returns the part of the queue to give to Python.
func (q *Queue[T]) Subscription() *Subscription { return q.s }

// Dropped returns how many events were lost because the queue was full.
func (q *Queue[T]) Dropped() int { return q.s.Dropped() }

// Err returns the error of the callback that closed the queue, if any.
func (q *Queue[T]) Err() error { return q.s.Err() }

// Done is closed when the queue is, by Close or by an error.
func (q *Queue[T]) Done() <-chan struct{} { return q.s.Done() }

// Close closes the queue and returns Err. Events that still wait are discarded.
// It does not wait for a callback in progress.
func (q *Queue[T]) Close() error { return q.s.Close() }

// Dropped returns how many events were lost because the queue was full.
func (s *Subscription) Dropped() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dropped
}

// Err returns the error of the callback that closed the queue, if any.
func (s *Subscription) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// Done is closed when the queue is, by Close or by an error.
func (s *Subscription) Done() <-chan struct{} { return s.done }

// Close closes the queue and returns Err. Events that still wait are discarded.
// It does not wait for a callback in progress.
func (s *Subscription) Close() error {
	s.end(nil)
	return s.Err()
}

func (s *Subscription) end(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err == nil {
		s.err = err // also of a callback that was running during Close
	}
	if !s.closed {
		s.closed = true
		s.discard()
		close(s.done)
	}
}
