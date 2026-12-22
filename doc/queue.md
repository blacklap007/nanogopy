# Queues between Go event sources and Python callbacks

Status: **implemented**. The code is in `py/queue.go`.

## 1. Problem

Python runs one callback at a time (without free-threading). If Go produces events faster than Python handles them, they have to
go somewhere. A goroutine per event hides the problem until memory runs out, and events arrive late and out of order.
A goroutine with a bounded channel is the right pattern, but every author would have to write it, and it is easy to miss something:
exceptions, shutdown, counting lost events, or a goroutine that keeps the callback alive forever.

## 2. For Go authors

A generic type in package `py`, in plain Go, so it also works in ordinary Go tests:

```go
q := py.NewQueue(256, py.DropOldest, callback) // callback is a func(T) error

q.Send(e)     // false if e was not accepted
q.Dropped()   // number of lost events
q.Err()       // the exception that ended the queue, if any
q.Done()      // a channel that is closed when the queue is
q.Close()     // no more events; discards waiting ones; returns Err
```

| When the queue is full | `Send` | For |
|---|---|---|
| `py.Block` | waits; `SendContext` can be cancelled | files, jobs: nothing may be lost |
| `py.DropOldest` | returns at once | live data: new events matter more |
| `py.DropNewest` | returns at once, `false` | logs, sampling |

The size does not count the event that the callback is working on. Memory is used for events that wait, not for the size.
"Only the latest value" needs no mode of its own: it is `DropOldest` with size 1.

**Order.** Events arrive in the order of `Send`, one at a time.

**Arguments.** A size below 1, an unknown mode or a nil callback panics, which is a `ValueError` in Python. If the author passes
a function that calls the callback, `NewQueue` cannot see that the callback is nil (`None`), so the author must check it.

**Exceptions.** The first one closes the queue. `Send` then returns `false`, and `Err` gives the exception. This way, errors are not overlooked. A callback that should
survive its own errors can handle them in Python, or in a small Go function around the callback.

**No goroutine while idle.** `Send` starts one if none is running, and it ends when the queue is empty. This matters for
memory: a permanent goroutine would keep the callback, and everything it refers to, alive until `Close`. This way, a
forgotten queue is garbage like any other object, also in a cycle through both languages ([gc.md](gc.md)).

## 3. For Python users

Only they know how fast their callback is. So nanogopy knows two types with which the author can pass the choice on:

```go
//py:default size=256, full="drop_oldest"
func (f *Feed) Subscribe(cb func(Event) error, size int, full py.Full) *py.Subscription
```

```python
with feed.subscribe(on_event, size=1000, full="block") as sub:
    ...
    print(sub.dropped)
sub.close()                 # or leave the with block; raises the callback's exception, if any
```

- `py.Full` is one of the strings `"block"`, `"drop_oldest"` and `"drop_newest"`, with a `Literal` type in the stubs.
- `*py.Subscription` is the part of a queue without the event type; `q.Subscription()` returns it. In Python it is the class
  `GoSubscription` in the top-level module.
- `sub.check()` raises the callback's exception, if any, without closing. `sub.close()` and the end of the `with` block close, then
  do the same. An exception of the `with` block itself takes precedence.
- Closing does not wait for a callback in progress, since the callback itself may be what closes. So one callback may still be
  running when `close()` returns, but no other one starts.

If the author offers no parameters, Python users can only make their callback fast, for example by putting events into a
`collections.deque(maxlen=...)`.

## 4. Deadlocks

`Block` can deadlock where a drop mode cannot:

| Situation | Result |
|---|---|
| The callback itself causes a `Send` to its own full queue | Waits forever. Documented; use `SendContext` with a timeout |
| `Send` blocks the event loop that an `async def` callback needs | The callback fails after 10 s, as [async.md](async.md) describes, and this closes the queue |

So `NewQueue` has no default mode. The author must choose.

## 5. Alternative without callbacks

If a function returns `<-chan T` or `iter.Seq[T]`, Python pulls events with `for` or `async for` and sets the pace itself.
That is often simpler. The author still has to decide what to do when the channel is full.

## 6. Tests

`py/queue_test.go` tests order, counts, waiting, errors and memory without Python. `tests/test_kitchen.py` (`test_queue_...`) tests the
Python side, including that a forgotten queue in a cycle is freed. The torture scenario `queues` floods callbacks that fail or
close their own queue at random.

## 7. Not included

- **Batches.** A callback that receives a `list` of events would cross the language border less often. Possible later.
- **Continuing after an exception.** Handle it in the callback.
