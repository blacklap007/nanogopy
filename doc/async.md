# nanogopy: async Python

Status: **implemented**, for review.

## 1. Summary

| Need | Python | Go |
|---|---|---|
| Await a Go function | `await mod.fetch(url)` | `//py:async` on the function |
| Stop it | Cancel the task | Its `context.Context` is cancelled |
| Loop over a Go stream | `async for x in mod.ticks()` | `//py:async` on a function returning a channel or `iter.Seq` |
| Give Go an async callback | `feed.subscribe(handler)`, where `handler` is `async def` | Nothing; an ordinary `func` parameter |
| Await an object Go holds | | `(*py.Object).Await()` |
| Translate exceptions | `@go_errors` on `async def` | Nothing |

Supported event loops: **asyncio**, including compatible loops such as uvloop, and **trio**. anyio works on top of either.
With any other library, awaiting a Go function raises `RuntimeError` that says so.

No Python thread waits in any of these cases. Only stable-ABI functions are used.

## 2. Awaiting Go

```go
//py:async
func Fetch(ctx context.Context, url string) (string, error)
```

```python
page = await mod.fetch("https://example.org")
```

Calling `mod.fetch(...)` returns a coroutine, so `asyncio.gather`, `create_task`, `asyncio.timeout` and trio's nurseries
work as usual, and nothing starts before the first `await`. Argument errors appear at the `await`, as for `async def`.

1. The arguments are converted while holding the GIL.
2. A new goroutine runs the function. The event loop continues.
3. When it finishes, the goroutine takes the GIL for a moment, converts the result, and asks the event loop to wake the task.

A panic in the function raises `GoPanic`, although it runs in its own goroutine.

**Cancelling** the task cancels the `context.Context` and raises the cancellation in Python at once, without waiting for
Go. A function without a context keeps running and its result is thrown away; the build warns about this. The arguments stay alive until
the goroutine is done.

`//py:async` cannot be used on constructors, on special methods such as `__len__`, or together with `//py:hold-gil`.

## 3. `async for`

`//py:async` on a function that returns `iter.Seq`, `iter.Seq2` or a channel makes the result an asynchronous iterator. The call itself is
not awaited:

```python
async for tick in mod.ticks():
    ...
```

A cancelled step does not lose a value: the request stays open, and the next step receives its result.
If the value is there already, asyncio gets it without suspending, so that even a time limit that expires at once cannot hold it back forever.
Dropping the iterator ends an `iter.Seq`, as for ordinary iterators. A context parameter lives as long as the
iterator, so a goroutine that fills a channel should take one and end with it.

## 4. Async callbacks

Go cannot tell an async callable from an ordinary one, and need not. If calling a Python function gives an awaitable, nanogopy runs it on
an event loop and gives Go the result. This covers `async def`, `functools.partial`, lambdas, and objects whose methods
implement a Go interface.

**Which loop?** The one that was running in the thread that passed the function to Go. It is remembered with the reference, so a goroutine
can call back at any later time. Only the calling goroutine waits, not an OS thread.

**Many at once.** Go ends the process if it needs more than 10000 OS threads, and a goroutine in C occupies one. So at most 32
goroutines wait for the GIL in C, and others wait in Go. This holds for ordinary callbacks too. There is no fixed limit for
callbacks that are already running, because they may wait for each other; above 256, others follow at up to one per millisecond.
In a test, 20000 waiting async callbacks needed about 60 threads.

| Situation | Result in Go |
|---|---|
| The coroutine raises | The exception, as for ordinary callbacks |
| The coroutine is cancelled | An error for which `errors.Is(err, context.Canceled)` is true |
| No loop was running when the function was passed | An error that says so |
| The loop has been closed | An error |
| Go calls back **from the call that blocks the loop** | An error at once, because waiting would never end |
| The same through another goroutine | An error after 10 s, see below |

The last case needs care. If a synchronous Go function called on the event loop's thread waits for a goroutine that waits for an async callback, neither can
continue. nanogopy cannot see that dependency, but it can see that the loop has been stuck in one Go call all the time. After 10 s of
that, the callback fails. One goroutine watches all waiting callbacks, once per second, so waiting costs next to nothing. Functions that wait for async callbacks should be marked `//py:async`; then the problem does not exist.

`*py.Object` never awaits by itself, because `Call` may be meant to return the coroutine. `Await` does it:

```go
r, err := handler.Call(event)
if err == nil {
	r, err = r.Await()
}
```

Results of operations on an object use the same loop as the object.

## 5. Why trio needs its own code

asyncio and trio both run `async def` functions, but Python only standardizes how such a function is suspended, not how it is woken.
That part is private to each library:

| | asyncio | trio |
|---|---|---|
| Wait for an outside event | Await a `Future` | `trio.lowlevel.wait_task_rescheduled` |
| Wake it from another thread | `loop.call_soon_threadsafe` | `TrioToken.run_sync_soon` |
| Start a coroutine from outside | `loop.create_task` | `trio.lowlevel.spawn_system_task` |
| Cancellation | `CancelledError`, once | `Cancelled`, repeated until the scope ends |

So awaiting an asyncio `Future` under trio cannot work, and trio reports an error if one tries. Trio does offer all
the pieces, publicly and documented, so nanogopy has a small adapter for each library and picks the one that is running.

**What is different under trio:** a callback runs as a *system task*, outside any nursery of yours. Its exceptions go to Go, not
to your nursery. It ends when `trio.run` ends, and Go then gets `context.Canceled`.

**Other libraries**, such as curio, have no adapter. The error is:
`RuntimeError: awaiting a Go function needs a running asyncio or trio event loop`.

## 6. Garbage collection

[gc.md](gc.md) applies unchanged. Loops, futures and coroutines are ordinary Python objects. The remembered loop is a normal reference
held by Go, so a cycle through a stored callback and its loop can be freed. A running operation keeps its arguments alive.

## 7. Limits

- A callback passed to Go before the loop runs, for example at import, has no loop. Pass it from inside `async def main()`.
- If a loop is stopped but not closed, its callbacks wait until it runs again.
- A callback that Go makes in the last moment of `asyncio.run` can start and then be dropped. Go gets an error, and asyncio may log "Task was destroyed but it is pending".
- Ordinary callbacks that block, such as with `time.sleep`, occupy an OS thread each. Thousands of them start slowly, and 10000 end the process. Use `async def` for these.
- Context variables set in Python are not visible in async callbacks.
- Each await of a Go function crosses the language border twice and wakes the event loop. Very short functions are faster without `//py:async`.

## 8. Test results

`tests/test_async.py` passes on Linux amd64 and on emulated Linux arm64, with Python 3.12, 3.14, 3.15 and free-threaded 3.15 (amd64 also 3.13).
It passes on Windows with Python 3.13 under Wine, but only the asyncio part ran there. uvloop was tested on Linux amd64 with Python 3.14 only.
The torture scenario `coroutines` is described in [gc.md](gc.md).
