# nanogopy: Python and Go garbage collection

Status: **implemented**, with the limits in section 6.

## 1. Problem

| Need | Without this design |
|---|---|
| A goroutine keeps a Python object and uses it after the call returned | Works for callables and interface adapters only |
| Python references dropped by Go are given back promptly | Only at the next call from Python |
| A cycle through both heaps is freed (`node.hook = lambda: node.id`) | **Leaks forever** |
| Goroutines still running at interpreter exit | A goroutine waiting for the GIL at that moment can be killed inside CPython (3.12, 3.13) |

The cycle leaks because each collector sees the other side as a root: Go's handle table keeps the Go value alive for
Python, and Go's reference count keeps the Python object alive for Go.

## 2. `py.Object`: a Python object that Go owns

A new package `github.com/blacklap007/nanogopy/py`, without cgo, so packages that use it still build and test as ordinary Go.

```go
import "github.com/blacklap007/nanogopy/py"

// Watch calls fn every interval, long after Watch itself has returned.
func Watch(fn *py.Object, every time.Duration) (stop func()) {
	done := make(chan struct{})
	go func() {
		defer fn.Release() // optional: Go's collector would do it, later
		for i := 0; ; i++ {
			select {
			case <-done:
				return
			case <-time.After(every):
				if _, err := fn.Call(i); err != nil {
					log.Print(err) // the Python exception
				}
			}
		}
	}()
	return func() { close(done) }
}
```

| API | Meaning |
|---|---|
| `Call(args...)`, `CallMethod(name, args...)` | Returns `(*Object, error)` |
| `Attr(name)`, `SetAttr(name, v)` | |
| `Value()`, `py.As[T](o)` | Convert to a Go value, by the rules for `any` |
| `String()`, `Is(other)` | `str(o)`, `o is other` |
| `Weak()`, then `Get()` | Watch an object without keeping it alive; `Get` returns nil once it is gone. Bound methods work too |
| `Release()` | Give the reference back now; later use returns `py.ErrReleased` |
| `py.Import(name)` | |

Rules:

- **Any goroutine, any time.** Each operation takes the GIL itself. The value may be stored in structs, maps, channels and globals.
- **It owns the object.** The Python object stays alive while any goroutine can reach the `*py.Object`.
- **`Release` is optional and safe** against concurrent use: a running operation finishes first.
- `None` is a nil `*py.Object`, as for classes. Methods on nil behave like `None`.
- Accepted as parameter, result, struct field, callback argument, and inside containers and `any`. The stub type is `Any`.
- `//py:hold-gil` is refused for functions taking one, as for callbacks today, because it could deadlock.

Callbacks (`func(...)` parameters) and interface adapters use the same reference type inside, so they can also be stored and
called later, and everything below applies to them without changes to user code.

A callback type without an `error` result has nowhere to put a Python exception. If a goroutine calls it, the exception
becomes a panic and ends the process, so the build warns about such types (`-q` silences it).

### Compared with gopy

gopy's README says that Go must call a callback before the bound function returns, and must not keep it in a variable or
a goroutine. Its CPython backend passes Go a borrowed pointer: nothing keeps the Python function alive once the call
ends, so a later call may use freed memory. Its cffi, pybind11 and nanobind backends refuse such a call.

nanogopy takes its own reference to the function while the arguments are still held, and gives it back only when Go
can no longer reach the callback.

## 3. Cycles through both heaps

Neither collector can decide alone. Go cannot report which Python objects a Go value points to without walking memory
that goroutines are changing. Python's collector *can* be asked what an object points to. So Python's part of the graph
is copied into Go for a moment, and **Go's own collector gives the answer**:

1. **Snapshot**, holding the GIL. From every Python object that Go references, follow `tp_traverse`. Subtract the
   references found from each reference count, as CPython's collector does. What remains is held from outside (a
   variable, a stack, another extension), so it and everything it reaches is left alone.
2. **Mirror.** For the rest, which only Go keeps alive, build one small Go node per Python object with the same
   edges. Each Go reference points to its node; each wrapper's node points to its Go value.
3. **Let go.** Remove those wrappers' entries from the handle table, keeping only weak pointers to their nodes.
4. **Run `runtime.GC()`.** Goroutine stacks, globals, channels and closures are all handled by Go itself.
5. **Settle.** Nodes that survived go back into the handle table. For those that died, the Python references are
   given back and normal reference counting frees the Python side.

The GIL is held throughout, so Python cannot change the graph in between and no write barriers are needed. Goroutines
keep running; one that needs Python waits.

Uncertainty always errs towards keeping objects: an untraversable type, a reference in flight, or a namespace of an
imported module (not searched, to keep the snapshot small) all count as "held from outside".

**When.** From Python's `gc.callbacks`: after every full collection, so `gc.collect()` covers both heaps, and after any
collection if Go holds at least 1000 references and their number has doubled since the last run. Go's collector runs only if some object is
held by Go alone.

**ABI.** Only stable-ABI functions are used. `Py_REFCNT` is a function from 3.14; before that the count is read from the object
header, which is part of the `abi3` layout on 3.12 and 3.13.

## 4. Prompt release and shutdown

- References dropped by Go are returned through `Py_AddPendingCall`, without waiting for the next call into the module.
- At exit, new operations from goroutines fail with an error, and exit waits briefly (up to 2 s) for running ones, so
  no goroutine is inside Python when the interpreter is torn down.

## 5. Protection against a stall in Go's scheduler

The torture tests exposed freezes of up to 60 s, on Go 1.26.0, 1.26.12 and 1.27.1. Stack traces show a thread
in Go's `stopTheWorldWithSema` while every other thread waits for the GIL or to re-enter Go. Our reading of the Go source is that:

1. a stop of all goroutines can overlook a thread that is just entering C, and then waits for it to come back;
2. that thread waits for the GIL, whose holder waits to enter Go;
3. Go's monitor thread would resolve this, but during a stop it sleeps until the next timer, or for 60 s.

The runtime therefore keeps a 20 ms timer pending while calls cross the language border, and none in an idle module.
The longest pause of Python's main thread in the same test, five runs of 60 s each on Go 1.27.1:

| | Longest pause |
|---|---|
| Without the timer | 60.0 s |
| With the timer | 0.1 s |

The same freeze did not appear in about 1,700 process runs on Go 1.27.5. That is too few to say it is fixed there.

## 6. Limits

| Limit | Reason |
|---|---|
| Collecting pauses Python for one Go garbage collection | About 1 ms extra on a small heap, 20 to 40 ms with a million live Go objects (measured) |
| A `__del__` or weakref callback that runs while a mixed cycle is torn down may find the Go object already gone; using it raises `ReferenceError` | Go cannot bring a value back once its collector has found it dead |
| **Free-threaded Python: mixed cycles are never freed.** Everything else works. Break such cycles with `Release`, `Weak`, or by clearing the field | The snapshot needs all Python threads stopped, and the stable ABI has no way to do that |
| A goroutine blocked forever keeps what it holds. This includes a half-consumed `iter.Seq` | It is a root, as in any Go program |
| Cycles through two different nanogopy modules are not collected | Each has its own Go runtime |
| Large Go values held only by Python garbage do not make Python collect sooner | Python does not know their size; not addressed here |

## 7. Tests

`tests/test_kitchen.py` covers each feature. `tests/torture` tries to break the design; run it with
`NANOGOPY_TORTURE=20 go test -run Torture ./internal/e2e`:

| Scenario | What it does |
|---|---|
| `churn`, `frequent` | Goroutines and Python threads rewire one shared graph during collections |
| `graphs` | Random object graphs, compared with exact reachability. Nothing may be freed too early or never |
| `finalizers` | `__del__` and weakref callbacks that resurrect objects, raise, collect and build new cycles |
| `releases` | `Release` while other goroutines are about to use the object |
| `scale` | Chains, dense graphs and large fan-out; checks that the time stays about linear |
| `coroutines` | asyncio and trio loops in several threads, with random cancellation and loops that end early |
| `exits` | Interpreter exit in the middle of all this |

Results:

| Check | Result |
|---|---|
| Linux amd64: 3.12, 3.13, 3.14 and 3.15 | All scenarios pass |
| Linux amd64: free-threaded 3.15 | All pass; `graphs` uses graphs without cycles there, and `finalizers` has no garbage to finalize |
| Windows, macOS and Linux arm64, on GitHub Actions: 3.12, 3.14 and free-threaded 3.15; Windows and macOS on both amd64 and arm64 | All pass, with 5 seconds per scenario |
| Windows amd64: Python 3.13 under Wine | All pass; `frequent` and `scale` not run |
| Linux arm64, emulated: 3.14, 3.15 and free-threaded 3.15 | `churn`, `graphs`, `releases`, `exits` and a shortened `coroutines` pass on 3.14; `finalizers` on 3.15; `graphs`, `releases` and `coroutines` on free-threaded 3.15. Others not run |
| Debug builds of Python 3.12, 3.14 and 3.15, with Go's `clobberfree` | `churn`, `frequent`, `graphs` and `finalizers` pass (before the timer in section 5 was added) |
| Go's race detector | No races reported in `churn`, `graphs`, `finalizers`, `releases` and `coroutines`, in short runs. See below |
| Five faults planted in the collector, one at a time | All detected |

The race detector (Go 1.27.1) cannot check long runs of a shared library. It aborts with `ThreadSanitizer: failed to restore address`
after about a million operations, also for a correct 30-line library without nanogopy, but not for the same code as an executable.
Such a run proves nothing either way.

Freeing can take more than one collection because Go may briefly see a stale pointer. That delays freeing but never makes
it premature.

## 8. Alternatives rejected

| Alternative | Why not |
|---|---|
| `tp_traverse` that reports references owned by Go values (nanobind's approach) | Python would free objects a goroutine still uses, because it cannot see goroutines |
| User-declared ownership | Easy to get wrong, and a mistake is a crash or a leak |
| Weak references only | Moves the problem to the user: callbacks vanish unexpectedly |
