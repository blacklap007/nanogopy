# Event loops: see doc/async.md. The runtime provides _start, _cancel, _finish,
# _blocked and _thread. All of these run with the GIL held for a moment only.
import _thread as _threads
import sys
import weakref


class Asyncio:
    """An asyncio event loop, or a compatible one such as uvloop."""

    __slots__ = ("loop", "thread", "tasks", "__weakref__")

    def __init__(self, loop):
        self.loop, self.thread, self.tasks = loop, _thread(), {}

    async def wait(self, start, stop):
        """Suspends the task until the function given to start() is called.

        If start() returns True, that has happened already. The result must then
        be returned at once: suspending would let a time limit cancel the task
        again and again, so that it never gets a value that is ready.
        """
        loop, box = self.loop, []
        fut = loop.create_future()

        def wake():
            if not fut.done():
                fut.set_result(None)

        def done(value, exc):  # in any thread
            box.append((value, exc))
            try:
                loop.call_soon_threadsafe(wake)
            except RuntimeError:
                pass  # the loop was closed, so nobody waits

        if start(done):
            return result(box)
        try:
            await fut
        except BaseException:
            stop(box)
            raise
        return result(box)

    def submit(self, id, cb, awaitable):
        """Runs an awaitable for a goroutine. Called in any thread."""
        self.tasks[id] = awaitable
        try:
            self.loop.call_soon_threadsafe(self._begin, id, cb)
        except RuntimeError:  # closed
            close(self.tasks.pop(id, None))
            raise

    def _begin(self, id, cb):
        awaitable = self.tasks.get(id)
        if awaitable is None:
            return  # abandoned
        import asyncio

        def done(task):
            self.tasks.pop(id, None)
            if task.cancelled():
                _finish(id, cb, None, asyncio.CancelledError("the Python task was cancelled"), True)
            elif (exc := task.exception()) is not None:
                _finish(id, cb, None, exc, False)
            else:
                _finish(id, cb, task.result(), None, False)

        try:
            task = asyncio.ensure_future(awaitable, loop=self.loop)
        except Exception as e:
            self.tasks.pop(id, None)
            close(awaitable)
            _finish(id, cb, None, e, False)
            return
        self.tasks[id] = task
        task.add_done_callback(done)

    def check(self, _):
        """-1: closed. Odd: the loop's thread is blocked in this call to Go."""
        if self.loop.is_closed():
            close_all(self.tasks)
            return -1
        return _blocked(self.thread)

    def abandon(self, id):
        task = self.tasks.get(id)
        if hasattr(task, "cancel"):
            self.loop.call_soon_threadsafe(task.cancel)
        else:
            close(self.tasks.pop(id, None))


class Trio:
    __slots__ = ("trio", "token", "thread", "tasks", "__weakref__")

    def __init__(self, trio, token):
        self.trio, self.token, self.thread, self.tasks = trio, token, _thread(), {}

    async def wait(self, start, stop):
        lowlevel, box, waiting = self.trio.lowlevel, [], True
        await lowlevel.checkpoint_if_cancelled()
        task = lowlevel.current_task()

        def wake():
            nonlocal waiting
            if waiting:
                waiting = False
                lowlevel.reschedule(task)

        def done(value, exc):  # in any thread
            box.append((value, exc))
            try:
                self.token.run_sync_soon(wake)
            except self.trio.RunFinishedError:
                pass

        def abort(_):
            nonlocal waiting
            waiting = False
            return lowlevel.Abort.SUCCEEDED

        if start(done):
            waiting = False
            await lowlevel.cancel_shielded_checkpoint()
            return result(box)
        try:
            await lowlevel.wait_task_rescheduled(abort)
        except BaseException:
            stop(box)
            raise
        return result(box)

    def submit(self, id, cb, awaitable):
        self.tasks[id] = awaitable
        try:
            self.token.run_sync_soon(self._begin, id, cb)
        except self.trio.RunFinishedError:
            close(self.tasks.pop(id, None))
            raise

    def _begin(self, id, cb):
        if id not in self.tasks:
            return
        try:
            self.trio.lowlevel.spawn_system_task(self._run, id, cb, name="nanogopy callback")
        except RuntimeError as e:  # trio.run is about to return
            awaitable = self.tasks.pop(id, None)
            if awaitable is not None:  # else check() was faster, and Go knows
                close(awaitable)
                _finish(id, cb, None, e, True)

    async def _run(self, id, cb):
        awaitable = self.tasks.get(id)
        if awaitable is None:
            return
        # An exception that leaves a system task would end the whole trio run.
        with self.trio.CancelScope() as self.tasks[id]:
            try:
                value = await awaitable
            except self.trio.Cancelled:
                # Raising trio's own exception anywhere else would confuse trio.
                _finish(id, cb, None, RuntimeError("the trio task was cancelled"), True)
                raise
            except BaseException as e:
                _finish(id, cb, None, e, False)
            else:
                _finish(id, cb, value, None, False)
            finally:
                self.tasks.pop(id, None)

    def check(self, _):
        try:
            self.token.run_sync_soon(int, idempotent=True)
        except self.trio.RunFinishedError:
            close_all(self.tasks)
            return -1
        return _blocked(self.thread)

    def abandon(self, id):
        task = self.tasks.get(id)
        if isinstance(task, self.trio.CancelScope):
            self.token.run_sync_soon(task.cancel)
        else:
            close(self.tasks.pop(id, None))


def close(awaitable):
    if hasattr(awaitable, "close"):
        awaitable.close()  # avoids the "never awaited" warning


def close_all(tasks):
    for id in list(tasks):
        close(tasks.pop(id, None))  # other threads may remove some, too


def result(box):
    value, exc = box.pop()
    if exc is None:
        return value
    try:
        raise exc
    finally:
        del exc


backends = weakref.WeakValueDictionary()  # one per event loop, by id()


def backend(cls, loop, *args):
    b = backends.get(id(loop))
    if b is None or (b.token if cls is Trio else b.loop) is not loop:
        backends[id(loop)] = b = cls(*args, loop)
    b.thread = _thread()
    return b


def current():
    """The event loop running in this thread, or None."""
    lowlevel = getattr(sys.modules.get("trio"), "lowlevel", None)
    if lowlevel is not None:
        try:
            lowlevel.current_task()  # not just the token: trio may be a guest of asyncio
            return backend(Trio, lowlevel.current_trio_token(), sys.modules["trio"])
        except (RuntimeError, AttributeError):
            pass
    get = getattr(sys.modules.get("asyncio"), "_get_running_loop", None)
    loop = get() if get is not None else None
    return None if loop is None else backend(Asyncio, loop)


def need():
    backend = current()
    if backend is None:
        raise RuntimeError("awaiting a Go function needs a running asyncio or trio event loop")
    return backend


def launch(func, args, kwargs):
    """What calling a //py:async function returns."""

    async def call():
        op = 0

        def start(done):
            nonlocal op
            op = _start(func, done, args, kwargs)

        return await need().wait(start, lambda box: _cancel(op))

    coro = call()
    coro.__name__, coro.__qualname__ = func.__name__, func.__qualname__
    return coro


class Steps:
    """Requests values from a Go iterator, one at a time.

    Separate from GoAsyncIterator because a request in progress refers to it,
    and must not keep the iterator itself alive.
    """

    __slots__ = ("it", "op", "ready", "done", "busy", "lock")

    def __init__(self, it):
        self.it, self.op, self.ready, self.done, self.busy = it, 0, None, None, False
        self.lock = _threads.allocate_lock()

    def deliver(self, value, exc):  # in any thread
        with self.lock:
            self.op = 0
            if self.done is not None:
                done, self.done = self.done, None
                done(value, exc)
            else:
                self.ready = (value, exc)  # kept for the next step

    def start(self, done):  # returns True if there is a value already
        with self.lock:
            if self.ready is not None:
                ready, self.ready = self.ready, None
                done(*ready)
                return True
            self.done = done
            if not self.op:
                # Cannot call deliver before the lock is free.
                self.op = _start(self.it, self.deliver, None, None)

    def stop(self, box):  # the step was cancelled
        with self.lock:
            self.done = None
            if box:
                self.ready = box.pop()

    def close(self):
        self.it, op, self.op = None, self.op, 0
        if op:
            _cancel(op)


class GoAsyncIterator:
    __slots__ = ("_steps", "__weakref__")

    def __init__(self, it):
        self._steps = Steps(it)

    def __aiter__(self):
        return self

    async def __anext__(self):
        s = self._steps
        if s.it is None:
            raise StopAsyncIteration
        if s.busy:
            raise RuntimeError("another task is already waiting for this iterator")
        s.busy = True
        try:
            return await need().wait(s.start, s.stop)
        finally:
            s.busy = False

    async def aclose(self):
        self._steps.close()

    def __del__(self):
        self._steps.close()


GoAsyncIterator.__module__ = __name__
