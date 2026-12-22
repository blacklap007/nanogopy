"""Stress tests for references between Python and Go; see doc/gc.md.

usage: run_torture.py [scenario ...] [seconds=10] [seed=N]

Objects freed too early show up as ReferenceError, a wrong result or a crash;
objects freed too late as a non-zero count at the end.
"""
import asyncio
import datetime as dt
import faulthandler
import gc
import os
import random
import subprocess
import sys
import threading
import time
import weakref

import torture
from torture import Cell, World

try:
    import trio
except ImportError:
    trio = None

FREE_THREADED = "free-threading" in sys.version
SCENARIOS, OPTS = {}, {"seconds": 10.0, "seed": 0}


def scenario(f):
    SCENARIOS[f.__name__] = f
    return f


class Node:
    """A Python object that notices if anything it refers to has died."""

    alive = weakref.WeakSet() if not FREE_THREADED else None

    def __init__(self, *refs):
        self.refs, self.magic = list(refs), 1
        if self.alive is not None:
            self.alive.add(self)

    def __call__(self, i):
        self.touch()
        return i + self.magic

    def touch(self):
        for r in list(self.refs):
            if isinstance(r, Cell):
                o = r.obj  # raises ReferenceError if the Go value is gone
                if o is not None:
                    o.magic, o.refs

    def hold(self, x):
        self.refs.append(x)
        if len(self.refs) > 6:
            del self.refs[:3]

    def me(self):
        return self


def seconds():
    end = time.monotonic() + OPTS["seconds"]
    while time.monotonic() < end:
        yield


def until(cond, what, timeout=60):
    end = time.monotonic() + timeout
    while not cond():
        if time.monotonic() > end:
            raise AssertionError(what)
        gc.collect()
        time.sleep(0.001)


def all_freed(base=0):
    if FREE_THREADED:
        return  # mixed cycles stay
    until(lambda: not Node.alive, f"{len(Node.alive)} Python objects leaked")
    until(lambda: torture._nanogopy_live() <= base, "Go objects leaked")


def run_threads(n, f):
    errors = []

    def body(i):
        try:
            f(i)
        except BaseException as e:
            errors.append(e)

    ts = [threading.Thread(target=body, args=(i,)) for i in range(n)]
    [t.start() for t in ts], [t.join() for t in ts]
    if errors:
        raise errors[0]


@scenario
def churn(threads=4, goroutines=12, every=0.02):
    """Goroutines and Python threads rewire one shared graph while collecting."""
    w = World(64)
    stops = [w.churn(goroutines), w.collect_loop(dt.timedelta(seconds=every))]

    def mutate(seed):
        rnd, mine = random.Random(seed + OPTS["seed"]), [Node() for _ in range(8)]
        for _ in seconds():
            for _ in range(50):
                a, b = rnd.choice(mine), rnd.choice(mine)
                op = rnd.randrange(8)
                if op == 0:
                    mine[rnd.randrange(8)] = Node(a)
                elif op == 1:
                    c = Cell(obj=a, fn=b, list=[a, None, b], map={"a": a})
                    c.hide(b, rnd.randrange(3))
                    b.hold(c)
                elif op == 2:
                    got = w.swap(a)
                    if got is not None:
                        mine[rnd.randrange(8)] = got
                elif op == 3:
                    got = w.swap_cell(Cell(obj=b))
                    if got is not None:
                        a.hold(got)
                elif op == 4:
                    a.hold(Cell(next=Cell(fn=b)).closure())
                elif op == 5:
                    a.hold({"k": (b, [Cell(obj=a)])})
                elif op == 6:
                    assert a(1) == 2 and b(2) == 3
                else:
                    a.refs.clear()
            w.check()

    run_threads(threads, mutate)
    [s() for s in stops]
    w.check()
    print("   ", w.calls(), "calls from goroutines", end="")
    w.clear()
    del w, stops
    all_freed()


@scenario
def frequent():
    """The same with Python's collector running at nearly every allocation."""
    gc.set_threshold(5, 1, 1)
    try:
        churn(2, 6, 0.001)
    finally:
        gc.set_threshold(700, 10, 10)


@scenario
def graphs():
    """Exact comparison with reachability, with roots in Python and in Go.

    Free-threaded Python does not collect mixed cycles, so there the graphs
    have none, and everything must still be freed.
    """
    rnd, count, late = random.Random(OPTS["seed"]), 0, 0
    for _ in seconds():
        count += 1
        n = rnd.choice((3, 10, 40, 150))
        target = (lambda i: rnd.randrange(i + 1, n)) if FREE_THREADED else (lambda i: rnd.randrange(n))
        nodes, cells, out = [Node() for _ in range(n)], [Cell() for _ in range(n)], {}
        for i in range(n):
            if FREE_THREADED and i == n - 1:
                out["n", i], out["c", i] = [], []
                break
            edges = out["n", i] = []
            for _ in range(rnd.choice((0, 1, 1, 2, 3))):
                kind, j = rnd.choice("ncc"), target(i)
                o = (nodes if kind == "n" else cells)[j]
                form = rnd.randrange(6)
                if form == 5 and kind == "c":
                    o = o.closure()  # a Go func value holding the cell
                nodes[i].refs.append((o, [o], {"k": (o,)}, (lambda o=o: o), iter([o]), o)[form])
                edges.append((kind, j))
            edges, c = out.setdefault(("c", i), []), cells[i]
            if rnd.random() < 0.6:
                j = target(i)
                rnd.choice((lambda: setattr(c, "obj", nodes[j]), lambda: setattr(c, "fn", nodes[j]),
                            lambda: setattr(c, "list", [nodes[j]] * 3), lambda: setattr(c, "map", {"x": nodes[j]}),
                            lambda: c.hide(nodes[j], rnd.randrange(3))))()
                edges.append(("n", j))
            if rnd.random() < 0.4:  # an edge Python cannot see at all
                j = target(i)
                c.next = cells[j]
                edges.append(("c", j))
        refs = {i: weakref.ref(x) for i, x in enumerate(nodes)}
        roots = [k for k in out if rnd.random() < 1.5 / n]
        keep, parked, world = [], [], World(8)
        for kind, i in roots:
            o = (nodes if kind == "n" else cells)[i]
            how = rnd.randrange(3) if kind == "n" else 0
            if how == 0:
                keep.append(o)
            elif how == 1:
                parked.append(torture.park(o))  # only on a goroutine's stack
            else:
                cell = Cell()
                cell.hide(o, rnd.randrange(3))
                keep.append(cell)
        reach, todo = set(), roots[:]
        while todo:
            k = todo.pop()
            if k not in reach:
                reach.add(k)
                todo += out[k]
        live = [i for kind, i in reach if kind == "n"]
        nodes = cells = c = o = cell = None
        for _ in range(3):
            gc.collect()
            for i in live:
                x = refs[i]()
                assert x is not None, f"seed {OPTS['seed']}, graph {count}: freed too early"
                assert x(1) == 2
            x = None
        dead = [r for i, r in refs.items() if i not in set(live)]
        late += any(r() is not None for r in dead)
        until(lambda: all(r() is None for r in dead), f"seed {OPTS['seed']}, graph {count}: leaked")
        [stop() for stop in parked]
        keep = parked = world = None
        until(lambda: all(r() is None for r in refs.values()), f"seed {OPTS['seed']}, graph {count}: leaked after dropping roots")
    print("   ", count, "graphs,", late, "needed more than 3 collections", end="")
    all_freed()


@scenario
def finalizers():
    """__del__ and weakref callbacks that resurrect, raise, collect and rebuild."""
    rnd, saved, ran, bad = random.Random(OPTS["seed"]), [], [0], []
    sys.unraisablehook = lambda a: a.exc_type is ZeroDivisionError or bad.append(repr(a.exc_value))

    class Nasty(Node):
        def __del__(self):
            ran[0] += 1
            for r in self.refs:
                if isinstance(r, Cell):
                    try:
                        r.obj, r.closure()
                    except ReferenceError:
                        pass
            what = rnd.randrange(6)
            if what == 0 and len(saved) < 50:
                saved.append(self)  # resurrect
            elif what == 1:
                1 / 0
            elif what == 2:
                gc.collect()
            elif what == 3:
                n = Node()
                n.refs.append(Cell(obj=n))  # another cycle
            elif what == 4:
                torture.gc()

    def callback(ref):
        ran[0] += 1
        n = Node()
        n.refs.append(Cell(fn=n))
        if rnd.random() < 0.1:
            gc.collect()

    watch = set()
    for _ in seconds():
        for _ in range(20):
            a, b = Nasty(), Nasty()
            a.refs.append(Cell(obj=b, fn=a))
            b.refs.append(Cell(obj=a))
            watch.add(weakref.ref(a, callback))
        a = b = None
        gc.collect()
        for s in saved:  # resurrected objects still work, or say clearly that they do not
            try:
                assert s(1) == 2
            except ReferenceError:
                pass
        s = None
        saved.clear()
        watch = {r for r in watch if r() is not None}
    assert not bad, bad[:3]
    print("   ", ran[0], "finalizers", end="")
    a = b = None
    # Finalizers keep creating objects, so silence them for the final count.
    rnd.randrange = lambda n: 5
    rnd.random = lambda: 1.0
    for _ in range(20):
        saved.clear()
        gc.collect()
    all_freed()


@scenario
def scale():
    """Long chains, dense graphs and huge fan-out; time must stay linear."""
    def chain(n):
        first = prev = Node()
        for _ in range(n):
            nxt = Node()
            prev.refs.append(Cell(obj=nxt))
            prev = nxt
        prev.refs.append(Cell(obj=first))

    def dense(n):
        m = max(2, int(n**0.5))
        nodes = [Node() for _ in range(m)]
        cells = [Cell(obj=x) for x in nodes]
        for x in nodes:
            x.refs.extend(cells)

    def fan(n):
        hub = Node()
        hub.refs.append(Cell(list=torture.many(hub, n)))

    def data(n):  # much Python data behind one object
        x = Node([[i] for i in range(n)], Cell())
        x.refs[1].obj = x

    for make in (chain, dense, fan, data):
        times = []
        for n in (10_000, 100_000):
            gc.disable()
            make(n)
            gc.enable()
            t = time.perf_counter()
            gc.collect()
            times.append(time.perf_counter() - t)
            all_freed()
        print(f"    {make.__name__}: {times[0] * 1e3:.0f} -> {times[1] * 1e3:.0f} ms for 10x the size", end="")
        assert FREE_THREADED or times[1] < max(0.2, times[0] * 60), "not linear"


@scenario
def releases():
    """Release while other goroutines wait for the GIL to use the object."""
    w = World(1)

    def work(seed):
        for _ in seconds():
            for _ in range(50):
                w.release_during(Node(bytearray(100)))
            w.check()

    run_threads(4, work)
    print("   ", w.calls(), "calls won the race", end="")
    until(lambda: not Node.alive or FREE_THREADED, "leaked")


class OnAsyncio:
    Cancelled = asyncio.CancelledError
    sleep, run = staticmethod(asyncio.sleep), staticmethod(asyncio.run)

    @staticmethod
    async def all(f, args):
        await asyncio.gather(*map(f, args))

    @staticmethod
    async def limit(seconds, awaitable):
        try:
            async with asyncio.timeout(seconds):
                return await awaitable
        except TimeoutError:
            return None


class OnTrio:
    sleep, run = trio and staticmethod(trio.sleep), staticmethod(lambda c: trio.run(lambda: c))

    @staticmethod
    async def all(f, args):
        async with trio.open_nursery() as n:
            for a in args:
                n.start_soon(f, a)

    @staticmethod
    async def limit(seconds, awaitable):
        with trio.move_on_after(seconds):
            return await awaitable


@scenario
def coroutines():
    """Event loops in several threads, with cancellation and loops that end early."""
    counts, w = [0, 0], World(1)
    stop = w.collect_loop(dt.timedelta(milliseconds=20))

    def loops(i):
        rnd, lib = random.Random(OPTS["seed"] + i), (OnTrio if trio and i % 2 else OnAsyncio)

        async def main():
            stream, want = torture.numbers(), 0

            async def worker(k):
                nonlocal want
                for _ in range(60):
                    n = Node()

                    async def back(x):
                        await lib.sleep(rnd.choice((0, 0, 0.001)))
                        if x % 7 == 0:
                            raise KeyError(x)
                        return n(x)

                    n.refs.append(Cell(obj=n, fn=back))
                    x, op = rnd.randrange(1, 100), rnd.randrange(5)
                    delay = dt.timedelta(microseconds=rnd.choice((0, 0, 500)))
                    try:
                        if op == 0:
                            r = await torture.relay_any(back, x)
                            assert r == x + 1, r
                        elif op == 1:  # may be cancelled at any moment
                            r = await lib.limit(rnd.random() * 0.003, torture.relay(x, delay, back))
                            assert r in (None, x + 1), r
                            counts[1] += r is None
                        elif op == 2 and k == 0:  # nothing may be lost or repeated
                            r = await lib.limit(rnd.random() * 0.001, stream.__anext__())
                            assert r in (None, want), (r, want)
                            want += r is not None
                        else:
                            assert await torture.relay(x, delay, back) == x + 1
                    except KeyError as e:
                        assert e.args == (x,) and x % 7 == 0
                    counts[0] += 1

            await lib.all(worker, range(20))
            # Leave with callbacks still running.
            for x in range(5):
                c = torture.relay(x + 1, dt.timedelta(0), lambda x: lib.sleep(100))
                await lib.limit(0.0005, c)

        for _ in seconds():
            lib.run(main())

    old = sys.getswitchinterval()
    sys.setswitchinterval(0.0002)  # more ways to interleave
    try:
        run_threads(4, loops)
    finally:
        sys.setswitchinterval(old)
    stop()
    w.check()
    print("   ", counts[0], "operations,", counts[1], "cancelled", end="")
    del w, stop
    all_freed()


@scenario
def queues():
    """Sources that are too fast, with callbacks that fail, close, or die."""
    total = [0] * 4

    def work(seed):
        rnd = random.Random(seed + OPTS["seed"])
        for _ in seconds():
            full = rnd.choice(["block", "drop_oldest", "drop_newest"])
            node, last, end = Node(), {}, rnd.randrange(1, 300)
            how = rnd.choice(["raise", "inside", "outside", "with"])
            done = threading.Event()

            def on_event(x, node=node, last=last, end=end, how=how, done=done):
                node.touch()
                s, i = x >> 32, x & 0xFFFFFFFF
                assert i > last.get(s, 0), (s, i, last)
                assert full != "block" or i == last.get(s, 0) + 1, "lost an event"
                last[s] = i
                last["n"] = n = last.get("n", 0) + 1
                if n >= end:
                    done.set()
                    if how == "raise":
                        raise KeyError(n)
                    if how == "inside":
                        for sub in node.refs:
                            sub.close()

            sub = torture.flood(on_event, rnd.randrange(1, 4), rnd.choice([1, 2, 100]), full)
            node.refs.append(sub)  # node -> sub -> Go -> on_event -> node
            assert done.wait(60), "no events"
            try:
                if how == "with":
                    with sub:
                        pass
                else:  # also after "inside", which may have been too early to know sub
                    until(lambda: how != "raise" or failed(sub), "no exception")
                    sub.close()
            except KeyError:
                assert how == "raise"
            else:
                assert how != "raise"
            assert full != "block" or sub.dropped == 0
            total[seed] += last["n"]

    def failed(sub):
        try:
            sub.check()
        except KeyError:
            return True

    run_threads(4, work)
    print("   ", sum(total), "events", end="")
    all_freed()


@scenario
def exits():
    """Interpreter exit in the middle of everything."""
    code = (
        "import sys, os, threading, time, gc; sys.argv = ['x']; import run_torture as t\n"
        "w = t.World(16); w.churn(8); w.collect_loop(t.dt.timedelta(milliseconds=1))\n"
        "def loop():\n"
        "    while True:\n"
        "        n = t.Node(); n.refs.append(t.Cell(obj=n, fn=n)); w.swap(n); n(1)\n"
        "for _ in range(3): threading.Thread(target=loop, daemon=%s).start()\n"
        "async def back(x): await t.asyncio.sleep(0); return x\n"
        "async def main():\n"
        "    async def f():\n"
        "        while True: await t.torture.relay(1, t.dt.timedelta(0), back)\n"
        "    await t.asyncio.gather(*(f() for _ in range(5)))\n"
        "if os.getpid() %% 2: threading.Thread(target=t.asyncio.run, args=(main(),), daemon=True).start()\n"
        "time.sleep(%f)\n"
        "w.check()\n"
    )
    count, rnd = 0, random.Random(OPTS["seed"])
    for _ in seconds():
        ps = [subprocess.Popen([sys.executable, "-X", "faulthandler", "-c", code % ("True", rnd.random() * 0.1)],
                               stdout=subprocess.PIPE, stderr=subprocess.STDOUT) for _ in range(4)]
        for p in ps:
            out = p.communicate(timeout=60)[0]
            assert (p.returncode, out) == (0, b""), f"exit code {p.returncode}\n{out.decode(errors='replace')[:6000]}"
            count += 1
    print("   ", count, "processes", end="")


def main():
    faulthandler.enable()
    faulthandler.dump_traceback_later(OPTS["seconds"] * 20 + 200, exit=True)
    names = [a for a in sys.argv[1:] if "=" not in a]
    OPTS.update((k, float(v)) for k, v in (a.split("=") for a in sys.argv[1:] if "=" in a))
    OPTS["seed"] = int(OPTS["seed"])
    print(sys.version)
    for name in names or SCENARIOS:
        start = time.monotonic()
        SCENARIOS[name]()
        print(f"\nok  {name}  {time.monotonic() - start:.1f} s", flush=True)


if __name__ == "__main__":
    main()
