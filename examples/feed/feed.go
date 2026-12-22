// Package feed calls Python from goroutines, long after the Python call that
// supplied the callback has returned.
package feed

import (
	"sync"
	"time"

	"github.com/blacklap007/nanogopy/py"
)

// Feed sends made-up prices to its subscribers.
type Feed struct {
	mu   sync.Mutex
	subs map[int]func(symbol string, price float64) error
	next int
	stop chan struct{}
	err  error
}

func NewFeed() *Feed {
	return &Feed{subs: map[int]func(string, float64) error{}}
}

// Subscribe stores a callback and returns its number. The callback returns
// error, so an exception in Python arrives here instead of ending the process.
func (f *Feed) Subscribe(cb func(symbol string, price float64) error) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	f.subs[f.next] = cb
	return f.next
}

func (f *Feed) Unsubscribe(id int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.subs, id)
}

// Start sends prices from a goroutine and returns at once.
func (f *Feed) Start(every time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stop != nil {
		return
	}
	f.stop = make(chan struct{})
	go f.run(every, f.stop)
}

func (f *Feed) run(every time.Duration, stop chan struct{}) {
	t := time.NewTicker(every)
	defer t.Stop()
	for price := 100.0; ; price++ {
		select {
		case <-stop:
			return
		case <-t.C:
			f.send("GO", price)
		}
	}
}

func (f *Feed) send(symbol string, price float64) {
	// Copy the list: callbacks may call Subscribe, Unsubscribe or Stop.
	f.mu.Lock()
	subs := make(map[int]func(string, float64) error, len(f.subs))
	for id, cb := range f.subs {
		subs[id] = cb
	}
	f.mu.Unlock()
	for id, cb := range subs {
		if err := cb(symbol, price); err != nil {
			f.mu.Lock()
			f.err = err
			delete(f.subs, id)
			f.mu.Unlock()
		}
	}
}

// Stop ends the goroutine. It does not wait for a callback in progress.
func (f *Feed) Stop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stop != nil {
		close(f.stop)
		f.stop = nil
	}
}

// Check raises the last exception of a callback, which was then unsubscribed.
func (f *Feed) Check() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	err := f.err
	f.err = nil
	return err
}

// Poll calls obj.update(n) until obj is garbage-collected. The goroutine holds
// only a weak reference, so it does not keep obj alive.
func Poll(obj *py.Object, every time.Duration) error {
	weak, err := obj.Weak()
	if err != nil {
		return err
	}
	go func() {
		for n := 0; ; n++ {
			time.Sleep(every)
			o := weak.Get()
			if o == nil {
				return
			}
			_, err := o.CallMethod("update", n)
			o.Release() // do not wait for Go's garbage collector
			if err != nil {
				return
			}
		}
	}()
	return nil
}
