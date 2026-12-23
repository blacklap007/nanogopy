"""Tests of async support, on asyncio, trio and uvloop if installed."""
import array
import asyncio
import datetime as dt
import faulthandler
import functools
import gc
import inspect
import os
import subprocess
import sys
import threading
import time
import unittest
import unittest.mock
import warnings
import weakref

import kitchen as top
from kitchen import aio

try:
    import trio
except ImportError:
    trio = None
try:
    import uvloop
except ImportError:
    uvloop = None

MS = dt.timedelta(milliseconds=1)
SLOW = int(os.environ.get("NANOGOPY_SLOW", 1))  # factor for time limits, for emulators
FREE_THREADED = "free-threading" in sys.version


class OnAsyncio:
    sleep = staticmethod(asyncio.sleep)
    Cancelled = asyncio.CancelledError
    Event = asyncio.Event

    def go(self, f):
        return asyncio.run(f())

    async def together(self, *fs):
        return await asyncio.gather(*(f() for f in fs))

    def test_ready_value_beats_the_time_limit(self):
        """Python 3.12 on Windows ends each time limit below 16 ms at once."""
        async def main():
            it, got = aio.ticks(MS), []
            end = time.monotonic() + 20
            while len(got) < 5:
                self.assertLess(time.monotonic(), end, "timed out")
                x = await self.limited(0, it.__anext__)
                if x is not None:
                    got.append(x)
                await asyncio.sleep(0.001)
            self.assertEqual(got, list(range(5)))
            await it.aclose()

        self.go(main)

    async def limited(self, seconds, f):
        """Returns f's result, or None after the time limit."""
        try:
            async with asyncio.timeout(seconds):
                return await f()
        except TimeoutError:
            return None


class OnTrio:
    if trio:
        sleep = staticmethod(trio.sleep)
        Cancelled = trio.Cancelled
        Event = trio.Event

    def go(self, f):
        return trio.run(f)

    async def together(self, *fs):
        out = [None] * len(fs)

        async def one(i):
            out[i] = await fs[i]()

        async with trio.open_nursery() as n:
            for i in range(len(fs)):
                n.start_soon(one, i)
        return out

    async def limited(self, seconds, f):
        with trio.move_on_after(seconds):
            return await f()


class Common:
    def eventually(self, cond):
        end = time.monotonic() + 20
        while not cond():
            self.assertLess(time.monotonic(), end, "timed out")
            gc.collect()
            time.sleep(0.005)

    async def soon(self, cond):
        """The same without blocking the event loop."""
        end = time.monotonic() + 20
        while not cond():
            self.assertLess(time.monotonic(), end, "timed out")
            gc.collect()
            await self.sleep(0.005)

    def test_await(self):
        async def main():
            self.assertEqual(await aio.echo("a"), "a")
            self.assertEqual(await aio.upper({"k": ["a" * 5000, "b"]}), {"k": ["A" * 5000, "B"]})
            self.assertEqual(await aio.sum(array.array("d", range(1000)), delay=MS), 499500.0)
            t = time.monotonic()
            r = await self.together(*[lambda i=i: aio.echo(str(i), 100 * MS) for i in range(50)])
            self.assertEqual(r, [str(i) for i in range(50)])
            self.assertLess(time.monotonic() - t, 3 * SLOW)  # not one after the other

        self.go(main)

    def test_errors(self):
        async def main():
            with self.assertRaises(aio.ErrEmpty):
                await aio.echo("")
            with self.assertRaisesRegex(top.GoPanic, "boom") as c:
                await aio.panic()
            self.assertIn("aio.Panic", c.exception.stack)
            with self.assertRaisesRegex(top.GoError, "Goexit"):
                await aio.goexit()
            with self.assertRaisesRegex(TypeError, "echo.*'s'"):
                await aio.echo(1)
            with self.assertRaisesRegex(TypeError, "missing"):
                await aio.echo()

        self.go(main)

    def test_cancel(self):
        async def main():
            n = aio.stopped()
            t = time.monotonic()
            self.assertIsNone(await self.limited(0.02, lambda: aio.echo("a", 3600_000 * MS)))
            self.assertIsNone(await self.limited(0.02, lambda: aio.deaf(500 * SLOW * MS)))
            self.assertLess(time.monotonic() - t, 0.4 * SLOW)
            await self.soon(lambda: aio.stopped() == n + 1)
            self.assertEqual(await aio.echo("b"), "b")

        self.go(main)
        time.sleep(0.5 * SLOW)  # deaf ends after its loop

    def test_callbacks(self):
        async def f(x):
            await self.sleep(0.01)
            if x == 999:
                raise KeyError(x)
            return str(x)

        class H:
            async def handle(self, n):
                await outer.sleep(0)
                return n + 1

        outer = self

        async def main():
            t = time.monotonic()
            self.assertEqual(await aio.map(range(200), f), [str(i) for i in range(200)])
            self.assertLess(time.monotonic() - t, 1.5 * SLOW)
            self.assertEqual(await aio.map([1], functools.partial(f)), ["1"])
            self.assertEqual(await aio.map([1], lambda x: f(x)), ["1"])
            self.assertEqual(await aio.map([1], str), ["1"])
            with self.assertRaises(KeyError):
                await aio.map([1, 999], f)
            self.assertEqual(await aio.run(H(), 4), 5)
            o = object()

            async def same(x):
                return o

            self.assertIs(await aio.call_object(same, 1), o)
            with self.assertRaisesRegex(TypeError, "cannot be awaited"):
                await aio.call_object(lambda x: 5, 1)

            async def wrong(x):
                return x

            with self.assertRaisesRegex(TypeError, "expected str"):
                await aio.map([1], wrong)

        self.go(main)

    def test_arguments_outlive_cancelled_call(self):
        """Go may still copy an argument when the cancelled task is gone."""
        async def main():
            async def call(i):
                await aio.echo(chr(97 + i) * (64 << 20), 3600_000 * MS)

            for i in range(5):
                self.assertIsNone(await self.limited(0, lambda: call(i)))

        n = aio.stopped()
        self.go(main)
        # A crash would come now. Trio checks the time limit before the call to Go.
        calls = 0 if isinstance(self, OnTrio) else 5
        self.eventually(lambda: aio.stopped() == n + calls)

    def test_many_waiting(self):
        """Callbacks that wait for long must not cost anything."""
        async def main():
            N = 20000 // SLOW  # Go allows 10000 threads
            release, waiting = self.Event(), 0

            async def f(x):
                nonlocal waiting
                waiting += 1
                await release.wait()
                return "x"

            async def rest():
                while waiting < N:
                    await self.sleep(0.01)
                cpu, t = time.process_time(), time.monotonic()
                await self.sleep(2.5)
                cpu = (time.process_time() - cpu) / (time.monotonic() - t)
                release.set()
                return cpu

            got, cpu = await self.together(lambda: aio.map(range(N), f), rest)
            self.assertEqual(got, ["x"] * N)
            self.assertLess(cpu, 0.5)

        self.go(main)

    def test_stored_callback(self):
        async def f(x):
            await self.sleep(0.001)
            return "got %d" % x

        async def main():
            k = aio.Keeper(f)
            k.fire(1, 20 * MS)
            k.fire(2, 20 * MS)
            self.assertEqual({await k.next(), await k.next()}, {"got 1", "got 2"})
            return k

        k = self.go(main)
        k.fire(3, MS)
        self.assertRegex(k.next_blocking(), "error: .*(closed|exited|finished)")

    def test_loop_ends_during_callback(self):
        started = threading.Event()

        async def f(x):
            started.set()
            await self.sleep(3600)

        async def main():
            k = aio.Keeper(f)
            k.fire(1, 0 * MS)
            while not started.is_set():
                await self.sleep(0.001)
            return k

        self.assertRegex(self.go(main).next_blocking(), "cancelled")

    def test_go_errors(self):
        @top.go_errors({KeyError: aio.ErrEmpty, Exception: PermissionError})
        async def f(exc=KeyError("x")):
            "Doc."
            await self.sleep(0)
            raise exc

        async def cancelled():
            raise asyncio.CancelledError

        self.assertTrue(inspect.iscoroutinefunction(f))
        self.assertEqual(f.__doc__, "Doc.")

        async def main():
            self.assertEqual(await aio.classify(f), "empty")
            self.assertEqual(await aio.classify(functools.partial(f)), "empty")
            wrapped = top.go_errors({KeyError: aio.ErrEmpty})(functools.partial(f.__wrapped__))
            self.assertEqual(await aio.classify(wrapped), "empty")
            with self.assertRaises(aio.ErrEmpty) as c:
                await f()
            self.assertIsInstance(c.exception.__cause__, KeyError)
            # Cancellation passes through, whatever the mapping says.
            g = top.go_errors({BaseException: aio.ErrEmpty})(lambda: self.sleep(3600))
            self.assertIsNone(await self.limited(0.01, g))

        self.go(main)

    def test_iterate(self):
        async def main():
            n = aio.stopped()
            self.assertEqual([x async for x in aio.pairs(3, 0 * MS)], [(0, ""), (1, "x"), (2, "xx")])
            self.assertEqual(aio.stopped(), n + 1)
            with self.assertRaises(aio.ErrEmpty):
                aio.pairs(-1, MS)
            it, got = aio.ticks(MS), []
            async for x in it:
                got.append(x)
                if x == 5:
                    break
            self.assertEqual(got, list(range(6)))
            await it.aclose()
            self.assertEqual([x async for x in it], [])
            await self.soon(lambda: aio.stopped() == n + 2)

        self.go(main)

    def test_cancelled_step_loses_nothing(self):
        async def main():
            it, got = aio.ticks(3 * MS), []
            end = time.monotonic() + 1.5
            while time.monotonic() < end:
                x = await self.limited(0.003, it.__anext__)
                if x is not None:
                    got.append(x)
            self.assertGreater(len(got), 5)
            self.assertEqual(got, list(range(len(got))))

        self.go(main)

    def test_dropped_iterator(self):
        async def main():
            n = aio.stopped()
            it = aio.pairs(10**9, 0 * MS)
            await it.__anext__()
            del it
            await self.soon(lambda: aio.stopped() == n + 1)
            it = aio.ticks(3600_000 * MS)  # with a request in progress
            await self.limited(0.01, it.__anext__)
            del it
            await self.soon(lambda: aio.stopped() == n + 2)

        self.go(main)

    def test_two_consumers(self):
        async def main():
            it = aio.ticks(50 * MS)

            async def second():
                await self.sleep(0.01)
                with self.assertRaisesRegex(RuntimeError, "another task"):
                    await it.__anext__()

            self.assertEqual((await self.together(it.__anext__, second))[0], 0)

        self.go(main)

    def test_deadlocks_are_reported(self):
        async def f(x):
            return "x"

        async def main():
            with self.assertRaisesRegex(RuntimeError, "waiting for this very call"):
                aio.direct(f)
            t = time.monotonic()
            with self.assertRaisesRegex(top.GoError, "deadlock.*py:async"):
                aio.map_blocking([1, 2], f)
            self.assertLess(time.monotonic() - t, 14 * SLOW)
            # The loop still works.
            self.assertEqual(await aio.map([1], f), ["x"])

        with warnings.catch_warnings():
            warnings.simplefilter("error")
            self.go(main)

    def test_nothing_leaks(self):
        async def f(x):
            return str(x)

        async def main():
            for _ in range(200):
                await aio.map([1, 2], f)
                await aio.echo("x")
                await self.limited(0, lambda: aio.echo("x", 10 * MS))
                async for _ in aio.pairs(2, 0 * MS):
                    pass

        self.go(main)
        self.eventually(lambda: True)
        base = top._nanogopy_live()
        self.go(main)
        self.eventually(lambda: top._nanogopy_live() <= base)

    def test_cycle(self):
        async def main():
            async def f(x):
                return str(k) and "ok"

            k = aio.Keeper(f)
            k.fire(1, 0 * MS)
            self.assertEqual(await k.next(), "ok")
            return weakref.ref(f)

        r = self.go(main)
        if not FREE_THREADED:
            self.eventually(lambda: r() is None)


class Asyncio(OnAsyncio, Common, unittest.TestCase):
    def test_marker(self):
        self.assertTrue(inspect.iscoroutinefunction(aio.echo))
        self.assertTrue(inspect.iscoroutinefunction(aio.Keeper(None).next))
        self.assertFalse(inspect.iscoroutinefunction(aio.direct))
        self.assertFalse(inspect.iscoroutinefunction(aio.ticks))
        c = aio.echo("a")
        self.assertEqual((type(c).__name__, c.__name__), ("coroutine", "echo"))
        c.close()

    def test_task_cancelled_directly(self):
        async def main():
            async def f():
                asyncio.current_task().cancel()
                await asyncio.sleep(0)

            self.assertEqual(await aio.classify(f), "canceled")

        self.go(main)

    def test_future_result(self):
        async def main():
            fut = asyncio.get_running_loop().create_future()
            asyncio.get_running_loop().call_later(0.01, fut.set_result, "f")
            self.assertEqual(await aio.map([1], lambda x: fut), ["f"])

        self.go(main)


@unittest.skipUnless(trio, "trio is not installed")
class Trio(OnTrio, Common, unittest.TestCase):
    def test_callback_while_trio_shuts_down(self):
        """trio then still accepts messages from threads, but no new tasks."""
        async def f(x):
            return "x"

        async def main():
            k = aio.Keeper(f)

            class Late(trio.abc.Instrument):
                def task_exited(self, task):
                    if task.name == "last":
                        for _ in range(20):
                            k.fire(1, 0 * MS)
                        time.sleep(0.02)  # let the goroutines get through

            trio.lowlevel.spawn_system_task(trio.sleep_forever, name="last")
            await trio.sleep(0)
            trio.lowlevel.add_instrument(Late())
            return k

        for _ in range(20):
            k = self.go(main)
            for _ in range(20):
                self.assertRegex(k.next_blocking(), "x|error")

    def test_loop_found_closed_while_trio_refuses_a_task(self):
        """The check for closed loops can remove a callback that is about to start."""
        spawn, refused = trio.lowlevel.spawn_system_task, 0

        def slow_spawn(*args, **kwargs):
            nonlocal refused
            try:
                return spawn(*args, **kwargs)
            except RuntimeError:
                refused += 1
                if refused == 1:
                    time.sleep(2.5)  # the check runs once per second
                raise

        async def f(x):
            return "x"

        fired = 0

        async def main():
            k, token = aio.Keeper(f), trio.lowlevel.current_trio_token()

            def shutdown():
                """Runs in each round of messages until trio takes no more."""
                nonlocal fired
                try:
                    token.run_sync_soon(shutdown)
                except trio.RunFinishedError:
                    return
                k.fire(1, 0 * MS)
                fired += 1
                time.sleep(0.05)

            class Late(trio.abc.Instrument):
                def task_exited(self, task):
                    if task.name == "last":
                        token.run_sync_soon(shutdown)

            spawn(trio.sleep_forever, name="last")
            await trio.sleep(0)
            trio.lowlevel.add_instrument(Late())
            return k

        with unittest.mock.patch.object(trio.lowlevel, "spawn_system_task", slow_spawn):
            k = self.go(main)
        self.assertGreater(refused, 0)
        for _ in range(fired):
            self.assertRegex(k.next_blocking(), "x|error")

    def test_guest_mode(self):
        """trio inside asyncio, in one thread: each task uses its own library."""
        async def in_trio():
            async def f(x):
                await trio.sleep(0)
                return "trio"

            return await aio.map([1], f), await aio.echo("t")

        async def main():
            loop = asyncio.get_running_loop()
            done = loop.create_future()
            trio.lowlevel.start_guest_run(in_trio, run_sync_soon_threadsafe=loop.call_soon_threadsafe,
                                          done_callback=lambda o: done.set_result(o.unwrap()))

            async def f(x):
                await asyncio.sleep(0)
                return "asyncio"

            self.assertEqual(await aio.map([1], f), ["asyncio"])
            self.assertEqual(await done, (["trio"], "t"))

        asyncio.run(main())


@unittest.skipUnless(uvloop, "uvloop is not installed")
class Uvloop(OnAsyncio, Common, unittest.TestCase):
    def go(self, f):
        return uvloop.run(f())


class NoLoop(unittest.TestCase):
    def test_many_goroutines(self):
        """More goroutines than Go allows threads, all calling Python."""
        n = 30000 // SLOW
        self.assertEqual(aio.map_blocking(range(n), str), [str(i) for i in range(n)])

    def test_callback_while_holding_the_gil(self):
        """It must not queue behind goroutines that wait for the same GIL."""
        k = aio.Keeper(str)
        interval = sys.getswitchinterval()
        sys.setswitchinterval(100)
        try:
            for i in range(200):
                k.fire(i, 50 * MS)
            end = time.monotonic() + 0.3
            while time.monotonic() < end:
                pass
            self.assertEqual(k.call_holding(7), "7")
        finally:
            sys.setswitchinterval(interval)
        self.assertEqual(sorted(int(k.next_blocking()) for _ in range(200)), list(range(200)))

    def test_nested_calls(self):
        """Callbacks that wait for other callbacks must not block each other."""
        def f(depth):
            if depth == 0:
                time.sleep(0.01)
                return "x"
            return "".join(aio.map_blocking([depth - 1] * 5, f))

        self.assertEqual(f(4), "x" * 625)

    def test_await(self):
        c = aio.echo("a")
        with self.assertRaisesRegex(RuntimeError, "asyncio or trio"):
            c.send(None)

    def test_callback(self):
        async def f(x):
            return ""

        with warnings.catch_warnings():
            warnings.simplefilter("error")
            with self.assertRaisesRegex(RuntimeError, "no event loop was running"):
                aio.map_blocking([1], f)

    def test_exit_while_waiting(self):
        code = ("import asyncio, datetime as dt, sys\nfrom kitchen import aio\nS = dt.timedelta(seconds=1)\n"
                "async def f(x): await asyncio.sleep(100)\n"
                "async def main():\n    k = aio.Keeper(f); k.fire(1, 0 * S); aio.ticks(S)\n"
                "    t = [asyncio.ensure_future(c) for c in (aio.echo('a', 100 * S), aio.deaf(S / 100), aio.deaf(100 * S))]\n"
                "    await asyncio.sleep(0.01)\n    %s\nasyncio.run(main())\n")
        for end, rc in (("pass", 0), ("sys.exit(3)", 3)):
            p = subprocess.run([sys.executable, "-c", code % end], capture_output=True, text=True, timeout=60)
            self.assertEqual((p.returncode, p.stdout, p.stderr), (rc, "", ""))


if __name__ == "__main__":
    faulthandler.dump_traceback_later(300, exit=True)
    unittest.main()
