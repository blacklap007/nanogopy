# nanogopy

[![Tests](https://github.com/blacklap007/nanogopy/actions/workflows/test.yml/badge.svg?branch=main&event=push)](https://github.com/blacklap007/nanogopy/actions/workflows/test.yml?query=branch%3Amain)
[![Go Reference](https://pkg.go.dev/badge/github.com/blacklap007/nanogopy/py.svg)](https://pkg.go.dev/github.com/blacklap007/nanogopy/py)

nanogopy turns a Go package into a Python extension module.

- **One binary per platform** for CPython 3.12 and later, using the stable ABI. Free-threaded Python 3.15+ is an option.
- **Cross-compiles by default.** Build Linux, macOS and Windows wheels on one machine, with no Python or SDK for the target.
- **Plain Go.** Your package needs no imports and no wrapper code.
- **Callbacks that last.** Go can store Python functions and objects and use them later, from any goroutine.
- **Typed.** Every module comes with `.pyi` stubs.

It is an alternative to [gopy](https://github.com/go-python/gopy), inspired by
[nanobind](https://github.com/wjakob/nanobind). See [doc/design.md](doc/design.md) for the design.

## Quick start

You need Go 1.26 or later to build the tool, and Go 1.24 or later to build modules. Local builds use your C compiler,
unless it is for another processor. Wheels and other platforms use zig: `pip install ziglang`.

```console
$ go install github.com/blacklap007/nanogopy/cmd/nanogopy@latest
```

This puts `nanogopy` into `$(go env GOPATH)/bin`, which should be in your `PATH`. To try it with an example from this repository:

```console
$ git clone https://github.com/blacklap007/nanogopy && cd nanogopy
$ nanogopy build ./examples/counter
$ python3 -c "import counter; c = counter.Counter(step=2); print(c.add(), c.add())"
2 4
```

Build wheels:

```console
$ nanogopy wheel -version 1.0 ./examples/counter                 # this platform
$ nanogopy wheel -version 1.0 -target all ./examples/counter     # every supported platform
$ nanogopy wheel -version 1.0 -target linux/arm64,windows/amd64 -freethreaded ./examples/counter
```

Run `nanogopy` inside your Go module. Several packages can be given; see [below](#several-packages-in-one-module).
A module cannot have the name of a module in Python's standard library, such as `json`; choose another with `-name`.
Anything that cannot be exposed is listed with the reason; `-strict` turns that into an error.

## Platforms

| Target | Status |
|---|---|
| `linux/amd64` | Tested on Python 3.12 – 3.15 and free-threaded 3.15 |
| `windows/amd64` | Tested on Python 3.12, 3.14 and free-threaded 3.15 on Windows Server 2025 |
| `linux/arm64` | Tested on Python 3.12, 3.14 and free-threaded 3.15; on 3.15 only in an emulated machine |
| `darwin/arm64` | Tested on Python 3.12, 3.14 and free-threaded 3.15 on macOS 26, and on 3.14 on macOS 27 |
| `darwin/amd64` | Tested on Python 3.12, 3.14 and free-threaded 3.15 on macOS 26 on an Intel Mac, and on 3.14 on macOS 27 under Rosetta |
| `windows/arm64` | Tested on Python 3.12, 3.14 and free-threaded 3.15 on Windows 11 |
| `linux/amd64/musl`, `linux/arm64/musl` | **Does not work**: musl refuses to load the module (tested on Alpine 3.25). Building it is an error without `-experimental`. On Alpine, use a glibc-based image such as `python:3.14-slim` instead |

## How Go looks from Python

| Go | Python |
|---|---|
| `func DoThing(maxSize int)` | `do_thing(max_size)` |
| `NewT(...)` | `T(...)`; without it, `T(field=value)` |
| exported fields, `String()` | attributes, `str()` |
| last result `error` | raises `GoError`; exported `ErrX` variables become exception classes |
| panic | raises `GoPanic`, with the Go stack in `.stack` |
| `[]T`, `map[K]V` | `list`, `dict`; numeric slices also accept NumPy arrays and other buffers |
| typed constants | `IntEnum` or `StrEnum` |
| interfaces | classes; Python objects with the same methods are accepted |
| `func` values | callables, in both directions; Go may keep them |
| `*py.Object` | any Python object |
| `*py.Subscription`, `py.Full` | `GoSubscription`, `"block"`...; see [below](#event-sources-need-a-bounded-queue) |
| `iter.Seq`, `iter.Seq2`, `<-chan T` | iterators |
| `context.Context` as first parameter | hidden; cancelled by Ctrl-C |
| `time.Time`, `time.Duration` | `datetime`, `timedelta` |

Comments on the Go side adjust the result:

```go
//py:name __len__          // another Python name, including special methods
//py:default sep=","       // default argument
//py:borrow data           // read a buffer in place, without copying
//py:inout data            // modify a buffer in place
//py:return memoryview     // return a numeric slice as a buffer
//py:async                 // await it, or use it with "async for"
//py:hold-gil              // for very short functions that never block
//py:skip                  // do not expose
```

### Several packages in one module

If a package has the name of the module, its functions and types are in the module itself. The others become submodules:

```console
$ nanogopy build -name shop ./shop ./shop/orders     # shop.open_shop(), shop.orders.place()
```

Without `-name`, the first package names the module. A directive above the `package` clause changes the choice:

```go
// Package shop sells things.
//
//py:no-root
package shop
```

- `//py:root` puts the package at the top level, whatever its name. Only one package can have it, and it also names the module if there is no `-name`.
- `//py:no-root` keeps the package a submodule, as in `shop.shop.open_shop()`.
- If no package qualifies, all are submodules.
- If a name in the top-level package equals that of a submodule, the submodule wins and the name is listed as skipped. Rename it with `//py:name`.
- A module built from a single package never has submodules, so the directives do not matter there.

## Callbacks and Python objects in Go

A Go function can keep a Python callable and call it from a goroutine after it has returned:

```go
// Subscribe stores a callback and returns its number.
func (f *Feed) Subscribe(cb func(symbol string, price float64) error) int
```

Give callback types an `error` result. Without one, a Python exception in a goroutine ends the process, and the
build prints a warning.

To hold any other Python object, use `*py.Object` from the package `github.com/blacklap007/nanogopy/py`:

```go
func Later(fn *py.Object, d time.Duration) {
	time.AfterFunc(d, func() {
		if _, err := fn.Call("hello"); err != nil {
			log.Print(err)
		}
	})
}
```

It also has `CallMethod`, `Attr`, `SetAttr`, `Value`, `Release` and `Weak`. Modules that import it need Go 1.26 and
`go get github.com/blacklap007/nanogopy/py`. [examples/feed](examples/feed/feed.go) shows both kinds, and
[doc/gc.md](doc/gc.md) explains how the two garbage collectors cooperate.

### Event sources need a bounded queue

Python runs callbacks one at a time (without free-threading), so a fast event source can outrun it. Do not start a goroutine
per event: nanogopy lets them wait for Python, but they pile up without limit, use more and more memory, and deliver old events
late and out of order. Use a `py.Queue`, and let the Python side choose the size, because only it knows how fast its callback is:

```go
//py:default size=256, full="drop_oldest"
func (f *Feed) Subscribe(cb func(Event) error, size int, full py.Full) *py.Subscription {
	q := py.NewQueue(size, full, cb)
	f.add(q) // the source calls q.Send(event), and forgets q when q.Done() is closed
	return q.Subscription()
}
```

```python
with feed.subscribe(on_event, size=1000) as sub:
    ...
    if sub.dropped:
        log.warning("lost %d events", sub.dropped)
```

| `full` | When the queue is full | For |
|---|---|---|
| `"block"` | `Send` waits | files, jobs: nothing may be lost |
| `"drop_oldest"` | the oldest event is lost | live data; use `size=1` for only the latest value |
| `"drop_newest"` | the new event is lost | logs, samples |

- Events arrive one at a time and in order. `sub.close()` or the end of the `with` block discards those still waiting.
- **The first exception of the callback ends the subscription.** `sub.check()`, `sub.close()` and the end of the `with` block raise it.
- Without parameters like these, Python users have no control. You can also fix the values, and use `q.Dropped()` and `q.Err()` in Go.
- With `"block"`, a callback that makes the source send to its own full queue waits forever.
- If Python should set the pace, return a `<-chan Event` instead and let it use `for` or `async for`.

[doc/queue.md](doc/queue.md) has the details, and `Watch` in [examples/feed](examples/feed/feed.go) a complete example.

### Python exceptions as Go errors

`errors.Is` recognizes the exception classes made from your `Err...` variables. For other exceptions, the module provides a decorator:

```go
var ErrNotFound = errors.New("not found")

func Resolve(name string, lookup func(string) (string, error)) (string, error) {
	v, err := lookup(name)
	if errors.Is(err, ErrNotFound) {
		return "unknown", nil
	}
	return v, err
}
```

```python
from hosts import ErrNotFound, go_errors, resolve

@go_errors({KeyError: ErrNotFound, (ConnectionError, OSError): TimeoutError})
def lookup(name):
    return table[name]

resolve("a", lookup)
```

- The first matching entry wins; `raise ErrNotFound("...")` works without the decorator.
- `FileNotFoundError`, `FileExistsError` and `PermissionError` match `fs.ErrNotExist`, `fs.ErrExist` and `fs.ErrPermission`.
  `TimeoutError` matches `context.DeadlineExceeded` and `os.ErrDeadlineExceeded`.
- `errors.As` with a `*py.Error` gives the class name, message, traceback and the exception itself.
- With several packages in one module, `go_errors` is in the top-level module.

## Async

Mark a Go function with `//py:async` to await it. It runs in a goroutine while the event loop continues, and cancelling the
Python task cancels its context:

```go
//py:async
func Fetch(ctx context.Context, url string) (string, error)

//py:async
func Ticks(ctx context.Context) <-chan int // or iter.Seq
```

```python
pages = await asyncio.gather(*(mod.fetch(u) for u in urls))

async for tick in mod.ticks():
    ...
```

Callbacks may be `async def` without any change in Go. They run on the event loop that was running when the callback
was passed to Go, and only the calling goroutine waits. `go_errors` works on `async def` too.

This works with asyncio, compatible loops such as uvloop, and trio. Other event loops get a `RuntimeError`.
See [doc/async.md](doc/async.md) and [examples/aio](examples/aio/aio.go).

## Things to know

- **Builds are reproducible.** The same sources, options, and versions of Go and zig give the same wheel, byte for byte, in any directory.
  The binary therefore has no Git revision in it.
- **`from module import *` does not hide Python's builtins.** A Go function `Open` is `module.open`, but `*` leaves it out.
- **Slices and maps are copied.** `obj.items.append(x)` changes a copy; assign the whole list instead. Nested structs are not copied.
- **`borrow` and `inout` data is only valid during the call.** Keeping such a slice in Go is a memory error.
- **`fork()` breaks Go.** Later calls raise `RuntimeError`. Use the `spawn` or `forkserver` start method with `multiprocessing`.
- **A panic in a goroutine you start ends the process**, as in any Go program. This includes a Python callback that raises there, if its Go type has no `error` result.
- **Naive `datetime` values mean local time.** On Windows, Python cannot convert those before 1970; pass timezone-aware values.
- **Two wrappers of one Go object** are equal (`==`) but not identical (`is`).
- **Do not wait for async callbacks in a blocking call on the event loop.** Go gets an error instead of a deadlock: at once, or after 10 s if another goroutine makes the callback. Mark the Go function `//py:async`.
- **References from Go to Python** are returned after Go's garbage collector runs, so objects may live a little longer than expected. `Release` on a `*py.Object` returns one at once.
- **Cycles through both languages** are freed by `gc.collect()` and Python's automatic collections. This pauses Python for one Go garbage collection.
- **On free-threaded Python, cycles through both languages are never freed.** See [below](#free-threaded-python).

## Free-threaded Python

Add `-freethreaded` to also build a wheel for free-threaded Python 3.15 and later. Prefer the normal build unless you need
threads to run Python code in parallel, because one thing does not work without the GIL: **a reference cycle that runs
through both Go and Python is never freed.** For example:

```python
node.hook = lambda: node.id     # Go node -> Python function -> Go node
```

Everything else works, including stored callbacks, `Release`, `Weak`, and freeing objects that are not part of such a
cycle. To avoid the leak, break the cycle yourself: set the field to `None`, offer an unsubscribe function, call
`Release`, or hold the object with `Weak`. [doc/gc.md](doc/gc.md#6-limits) gives the reason.

## Call overhead

Measured on one Linux machine with Python 3.14; use it for relative cost only.

| Call | Time |
|---|---|
| Python function adding two ints | 0.08 µs |
| Go function adding two ints | 0.40 µs |
| the same kind of call with `//py:hold-gil` | 0.28 µs |
| reading a field | 0.25 µs |
| summing a 1000-element buffer in place | 2.5 µs |
| list of 1000 ints in, list out | 51 µs |
| Go calling a Python function | about 2.5 µs |

Calls that do little work are faster in plain Python. Go pays off when each call does more.

## Tests

```console
$ go test ./...                                    # uses python3 from PATH
$ NANOGOPY_TORTURE=20 go test -run Torture ./internal/e2e      # stress test, 20 s per scenario
$ NANOGOPY_PYTHONS="linux/amd64 = /opt/py314/bin/python3" go test ./internal/e2e
```

`internal/e2e` describes how to list more interpreters, emulators and the free-threaded build.
