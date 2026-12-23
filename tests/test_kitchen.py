"""Feature tests, run by internal/e2e on every available interpreter."""
import array
import asyncio
import copy
import datetime as dt
import faulthandler
import gc
import inspect
import json
import os
import random
import signal
import subprocess
import sys
import threading
import time
import types
import unittest
import weakref

import kitchen as k
from kitchen import feed, shapes

DAY = dt.timedelta(days=1)


class Scalars(unittest.TestCase):
    def test_basic(self):
        self.assertEqual(k.add(2, 3), 5)
        self.assertEqual(k.add(b=2, a=3), 5)
        self.assertEqual(k.cplx(1 + 2j), (1 + 2j) ** 2)
        self.assertIs(k.not_(True), False)
        self.assertIsNone(k.nothing())
        self.assertEqual(k.mix(1, "s"), ("s", 1, True))
        self.assertEqual(k.f32(0.5), 0.5)
        self.assertEqual(k.fast(1), 2)

    def test_ranges(self):
        for f, lo, hi in ((k.i8, -128, 127), (k.u8, 0, 255), (k.u64, 0, 2**64 - 1), (k.fast, -2**63, 2**63 - 2)):
            f(lo), self.assertEqual(f(hi) - (f is k.fast), hi)
            for bad in (lo - 1, hi + 2, 2**70):
                with self.assertRaises(OverflowError):
                    f(bad)

    def test_type_errors(self):
        for f, *a in ((k.add, 1.5, 1), (k.add, "1", 1), (k.not_, 1), (k.echo, b"x"), (k.echo, None), (k.echo_bytes, "s"),
                      (k.add,), (k.add, 1), (k.add, 1, 2, 3)):
            with self.assertRaises(TypeError):
                f(*a)
        with self.assertRaisesRegex(TypeError, r"add\(\) argument 'b': 'str'"):
            k.add(1, "x")
        with self.assertRaisesRegex(TypeError, "unexpected keyword argument 'zz'"):
            k.add(1, zz=2)
        with self.assertRaisesRegex(TypeError, "multiple values for argument 'a'"):
            k.add(1, a=2)

    def test_strings(self):
        for s in ("", "a", "é€😀", "x" * 127, "x" * 128, "x" * 129, "é" * 5000, "a\0b", "\udcff!"):
            self.assertEqual(k.echo(s), s)
        for n in (0, 1, 7, 8, 9, 128, 129, 500, 4095, 4096, 100_000):
            b = os.urandom(n)
            self.assertEqual(k.echo_bytes(b), b)
            self.assertEqual(k.echo_bytes(bytearray(b)), b)
            self.assertEqual(k.echo_bytes(memoryview(b)), b)

    def test_constants(self):
        self.assertEqual((k.MAX_SIZE, k.PI, k.GREETING, k.DEBUG, k.BIG_CONST), (1 << 20, 3.0, 'héllo "w"\n', True, 1 << 63))
        self.assertIsInstance(k.PI, float)

    def test_enums(self):
        self.assertIs(k.next_color(k.Color.RED), k.Color.DARK_GREEN)
        self.assertIs(k.next_color(1), k.Color.BLUE)
        self.assertEqual(k.next_color(41), 42)
        self.assertIs(k.flip("low"), k.Level.HIGH)
        self.assertEqual(k.Color.__module__, "kitchen")

    def test_defaults_and_varargs(self):
        self.assertEqual(k.join(["a", "b"]), "a, ba, b")
        self.assertEqual(k.join(["a", "b"], times=1, sep="-"), "a-b")
        self.assertEqual((k.total(1), k.total(1, 2, 3), k.concat(), k.concat("a", "b")), (1, 6, "", "ab"))
        with self.assertRaises(TypeError):
            k.total(1, "x")
        self.assertEqual(k.shout("a"), "A")
        self.assertEqual(k.lambda_(lambda_=3), 3)

    def test_skipped(self):
        for n in ("hidden", "generic", "takes_chan", "uses_hidden", "Hidden", "Global", "global_"):
            self.assertFalse(hasattr(k, n), n)

    def test_introspection(self):
        self.assertEqual(str(inspect.signature(k.join)), "(parts, sep=', ', times=2)")
        self.assertEqual(str(inspect.signature(k.Point().move)), "(dx, dy)")
        self.assertEqual(k.join.__module__, "kitchen")
        self.assertIn("Point is a plain value", k.Point.__doc__)
        self.assertIn("optional", k.Point.label.__doc__)
        self.assertIn("Go function add", repr(k.add))


class StarImport(unittest.TestCase):
    def test_builtins_are_not_hidden(self):
        ns = {}
        exec("from kitchen import *", ns)
        self.assertNotIn("str", ns)
        self.assertNotIn("range", ns)
        now = sys.modules["kitchen"]  # another test imports the module again
        for n in now.__all__:
            self.assertIs(ns[n], getattr(now, n))
        self.assertTrue(callable(k.str))
        self.assertEqual({n for n in dir(k) if n[0] != "_"} - set(k.__all__), {"any", "enumerate", "range", "str"})

    def test_only_if_needed(self):
        self.assertFalse(hasattr(shapes, "__all__"))


class Containers(unittest.TestCase):
    def test_lists(self):
        for v in ([1, 2], (1, 2), range(1, 3), array.array("q", [1, 2]), array.array("b", [1, 2]), {1: 0, 2: 0}.keys(), iter([1, 2])):
            self.assertEqual(k.doubled(v), [2, 4])
        self.assertEqual(k.scale([1, 2.5], 2), [2.0, 5.0])
        self.assertEqual(k.scale(array.array("f", [1, 2]), 2), [2.0, 4.0])
        self.assertEqual(k.scale(array.array("d", [1, 2]), 2), [2.0, 4.0])
        big = list(range(50_000))
        self.assertEqual(k.doubled(big), [2 * x for x in big])
        self.assertEqual(k.nested([["a", "é" * 200], [], ["b"]]), [["a", "é" * 200], [], ["b"]])
        self.assertEqual(k.nil_slice(), [])
        for bad in ("ab", {1: 2}, 5, None):
            with self.assertRaises(TypeError):
                k.doubled(bad)

    def test_maps_arrays_optionals(self):
        self.assertEqual(k.words({"a": [1, 2], "b": [2]})[1], ["a"])
        self.assertEqual(sorted(k.words({"a": [1, 2], "b": [2]})[2]), ["a", "b"])
        with self.assertRaises(TypeError):
            k.words([1])
        self.assertEqual(k.triple([1, 2, 3]), ["1", "2", "3"])
        for bad in ([1, 2], array.array("q", [1] * 4)):
            with self.assertRaises(ValueError):
                k.triple(bad)
        self.assertEqual((k.maybe(None), k.maybe(3)), (None, "3"))

    def test_buffers(self):
        a = array.array("d", [1, 2, 3])
        self.assertEqual(k.borrow_sum(a), 6)
        self.assertEqual(k.borrow_sum([1, 2]), 3)
        self.assertEqual(k.borrow_tail(b"x" * 9000), b"x" * 8999)
        k.scale_in_place(a, 2)
        self.assertEqual(list(a), [2, 4, 6])
        a.append(1)  # fails if a buffer export leaked
        with self.assertRaises(BufferError):
            k.scale_in_place(memoryview(a).toreadonly(), 2)
        for bad in ([1.0], array.array("f", [1]), memoryview(bytearray(16)).cast("B").cast("d", [1, 2])):
            with self.assertRaises(TypeError):
                k.scale_in_place(bad, 2)
        for n in (0, 3, 2000):
            m = k.range(n)
            self.assertIsInstance(m, memoryview)
            self.assertEqual((m.format, list(m)), ("q", list(range(n))))

    def test_any(self):
        now = dt.datetime.now(dt.timezone.utc)
        for v in (None, True, 1, -5, 2**63, 1.5, "s", b"b", [1, [None, "x"]], {"a": {"b": [1]}}, {1: 2}, now, DAY):
            self.assertEqual(k.any(v), v)
        self.assertEqual(k.any((1, 2)), [1, 2])
        p = k.Point(x=1)
        self.assertTrue(k.any([p])[0] == p)
        self.assertEqual(k.any_type({"a": 1}), "map[string]interface {}")
        self.assertEqual(k.any_type(p), "*kitchen.Point")
        for bad in (object(), {(1, 2): 3}, 2**70):
            with self.assertRaises((TypeError, OverflowError)):
                k.any(bad)
        with self.assertRaises(TypeError):
            k.bad_any()
        loop = []
        loop.append(loop)
        with self.assertRaises(RecursionError):
            k.any(loop)


class Objects(unittest.TestCase):
    def test_struct(self):
        p = k.Point(x=1, y=2)
        p.move(1, 1)
        p.label = "hi"
        self.assertEqual((p.x, p.y, p.label, str(p)), (2, 3, "hi", "(2, 3)"))
        self.assertEqual(p, k.Point(x=2, y=3, label="hi"))
        self.assertFalse(p == 3)
        self.assertTrue(p != "x")
        with self.assertRaises(TypeError):
            hash(p)
        with self.assertRaises(TypeError):
            k.Point(1)
        with self.assertRaises(TypeError):
            k.Point(nope=1)
        with self.assertRaisesRegex(TypeError, "Point.*'x'"):
            p.x = "a"
        with self.assertRaises(AttributeError):
            del p.x
        with self.assertRaises(AttributeError):
            p.other = 1

    def test_nesting(self):
        n = k.Node(5, "a", "b")
        self.assertEqual((n.id, n.describe(), n.tags, n[1], len(n)), (5, "base 5", ["a", "b"], "b", 2))
        with self.assertRaises(k.ErrNotFound):
            n[2]
        pos = n.pos
        pos.x = 9
        self.assertEqual(n.pos.x, 9)
        n.pos = k.Point(y=4)
        self.assertEqual((n.pos.x, pos.y), (0, 4))
        self.assertIsNone(n.next)
        n.next = k.Node(6)
        nxt = n.next
        del n
        gc.collect()
        self.assertEqual(nxt.id, 6)
        nxt.color = 1
        self.assertIs(nxt.color, k.Color.DARK_GREEN)
        nxt.next = None
        nxt.hook = lambda x: x * 3
        self.assertEqual(nxt.hook(4), 12)

    def test_identity(self):
        n = k.Node(1)
        self.assertEqual(n, n.self())
        self.assertEqual(hash(n), hash(n.self()))
        self.assertNotEqual(n, k.Node(1))
        self.assertFalse(n == 3)
        self.assertEqual(len({n, n.self()}), 1)

    def test_containers_of_structs(self):
        ps = k.points(3)
        self.assertEqual([p.x for p in ps], [0, 1, 2])
        self.assertEqual(k.sum_points(ps), 3)
        self.assertEqual(k.by_name({"a": ps[2]})["a"].x, 2)
        self.assertEqual((k.is_nil(None), k.is_nil(ps[0])), (True, False))
        with self.assertRaises(TypeError):
            k.by_name({"a": None})

    def test_subclass(self):
        class P(k.Point):
            def __init__(self, x):
                super().__init__(x=x)
                self.extra = 1

        p = P(4)
        p.move(1, 0)
        self.assertEqual((p.x, p.extra, k.sum_points([p])), (5, 1, 5))

        class Bad(k.Point):
            def __init__(self):
                pass

        for f in (lambda: Bad().x, lambda: Bad().move(1, 1), lambda: k.is_nil(Bad())):
            with self.assertRaisesRegex(TypeError, "not initialized"):
                f()

    def test_safety(self):
        for o in (k.Point(), k.Node(1)):
            with self.assertRaisesRegex(TypeError, "already initialized"):
                o.__init__() if type(o) is k.Point else o.__init__(2)
        with self.assertRaises(TypeError):
            k.Point.move(k.Node(1), 1, 1)

        class Fake:
            __class__ = k.Point

        with self.assertRaises(TypeError):
            k.is_nil(Fake())
        with self.assertRaises(TypeError):
            copy.copy(k.Point())
        with self.assertRaises(TypeError):
            type(k.add)()

    def test_interfaces(self):
        sq = shapes.Square(side=3)
        self.assertIsInstance(sq, shapes.Shape)
        self.assertEqual(sq, k.same(sq))
        self.assertIs(type(k.same(sq)), shapes.Square)
        unit = shapes.unit()
        self.assertEqual((type(unit), unit.area(), unit.name("a ")), (shapes.Shape, 1.0, "a unit"))

        class Duck:
            def area(self):
                return 7

            def name(self, prefix):
                return prefix + "duck"

        class Sub(shapes.Shape):
            area = Duck.area
            name = Duck.name

        d = Duck()
        self.assertEqual(k.areas([sq, unit, d, Sub()]), [9.0, 1.0, 7.0, 7.0])
        self.assertIs(k.same(d), d)
        self.assertIs(shapes.first(d, sq), d)
        self.assertEqual((shapes.describe(d), shapes.describe(None)), ("a duck", "nil"))
        with self.assertRaisesRegex(TypeError, "missing method area"):
            shapes.describe(object())
        with self.assertRaisesRegex(TypeError, "does not implement Shape"):
            shapes.describe(k.Point())
        Duck.area = lambda self: "bad"
        with self.assertRaises(TypeError):
            k.areas([d])


class Errors(unittest.TestCase):
    def test_errors(self):
        self.assertEqual(k.find(True), "found")
        with self.assertRaisesRegex(k.ErrNotFound, "looking: not found") as c:
            k.find(False)
        self.assertIsInstance(c.exception, k.GoError)
        self.assertIsInstance(c.exception, RuntimeError)
        self.assertIsNone(k.fail(""))
        with self.assertRaisesRegex(k.GoError, "^x{9000}$"):
            k.fail("x" * 9000)

    def test_panics(self):
        with self.assertRaisesRegex(k.GoPanic, "boom") as c:
            k.Node(1).panic()
        self.assertIn("kitchen.(*Node).Panic", c.exception.stack)
        with self.assertRaisesRegex(k.GoPanic, "nil pointer"):
            k.Node(1).nil_deref()
        with self.assertRaisesRegex(k.GoPanic, "ctx <nil>"):
            k.goexit_panic()


class ErrorTranslation(unittest.TestCase):
    @staticmethod
    def thrower(exc):
        def f():
            raise exc
        return f

    def test_classes(self):
        class Mine(k.ErrNotFound):
            pass

        for exc, want in (
            (k.ErrNotFound("x"), ["not found"]), (Mine(), ["not found"]), (k.ErrNotFound, ["not found"]),
            (FileNotFoundError(2, "x"), ["not exist"]), (FileExistsError(), ["exist"]),
            (PermissionError(), ["permission"]), (TimeoutError(), ["context", "deadline"]),
            (KeyError("x"), []), (k.GoError("not found"), []), (OSError(), []),
        ):
            with self.subTest(exc=exc):
                self.assertEqual(k.classify(self.thrower(exc)), want)
        self.assertEqual(k.classify(lambda: None), [])

    def test_decorator(self):
        translate = k.go_errors({KeyError: k.ErrNotFound, (ValueError, TypeError): TimeoutError, Exception: PermissionError})

        @translate
        def lookup(d: dict, key="a") -> int:
            "Doc."
            return d[key]

        self.assertEqual((lookup({"a": 1}), lookup({"b": 2}, key="b")), (1, 2))
        self.assertEqual((lookup.__name__, lookup.__doc__), ("lookup", "Doc."))
        self.assertEqual(str(inspect.signature(lookup)), "(d: dict, key='a') -> int")
        self.assertEqual(k.classify(lambda: lookup({})), ["not found"])
        with self.assertRaises(k.ErrNotFound) as c:
            lookup({})
        self.assertEqual(str(c.exception), "KeyError: 'a'")
        self.assertIsInstance(c.exception.__cause__, KeyError)
        for exc, want in (
            (ValueError(), ["context", "deadline"]), (TypeError("x"), ["context", "deadline"]),
            (ZeroDivisionError(), ["permission"]),
            (k.ErrNotFound(), ["not found"]),  # not caught by Exception
        ):
            self.assertEqual(k.classify(translate(self.thrower(exc))), want)
        same = PermissionError(13, "kept")
        with self.assertRaises(PermissionError) as c:
            translate(self.thrower(same))()
        self.assertIs(c.exception, same)
        with self.assertRaises(KeyboardInterrupt):
            translate(self.thrower(KeyboardInterrupt()))()

    def test_decorated_methods(self):
        class Store:
            data = {"a": 1}

            @k.go_errors({KeyError: k.ErrNotFound})
            def get(self):
                return self.data["b"]

        self.assertEqual(k.classify(Store().get), ["not found"])

    def test_decorator_checks_arguments(self):
        for bad in ({KeyError: ValueError}, {KeyError: k.ErrNotFound()}, {"KeyError": k.ErrNotFound}, {(KeyError, 1): k.ErrNotFound}):
            with self.assertRaisesRegex(TypeError, "go_errors"):
                k.go_errors(bad)

        def gen():
            yield

        async def agen():
            yield

        for f in (gen, agen):
            with self.assertRaisesRegex(TypeError, "not supported"):
                k.go_errors({KeyError: k.ErrNotFound})(f)

    def test_details(self):
        exc = json.JSONDecodeError("bad: text", "doc", 0)
        typ, msg, tb, got = k.explain(self.thrower(exc))
        self.assertEqual((typ, msg), ("JSONDecodeError", str(exc)))
        self.assertIs(got, exc)
        self.assertIn("raise exc", tb)
        self.assertIn("bad: text", tb)
        self.assertEqual(k.explain(self.thrower(KeyError()))[:2], ("KeyError", ""))
        self.assertEqual(k.explain(lambda: 1), ("", "", "", None))
        with self.assertRaises(json.JSONDecodeError) as c:
            k.reraise(self.thrower(exc))
        self.assertIs(c.exception, exc)


class Callbacks(unittest.TestCase):
    def test_calls(self):
        self.assertEqual(k.apply(lambda i, s: s * i, 3), ["", "x", "xx"])
        self.assertEqual(k.apply(lambda i, s: "é" * 300, 2), ["é" * 300] * 2)
        self.assertEqual(k.try_(lambda p: p.x), 7)
        self.assertEqual(k.pick(lambda: (k.Color.BLUE, ["a"])), ["a", "2"])
        add = k.adder(5)
        self.assertEqual((add(1), k.compose(add, lambda x: x * 2)(1)), (6, 12))

    def test_exceptions(self):
        err = KeyError("k")

        def bad(*a):
            raise err

        for f in (lambda: k.apply(bad, 1), lambda: k.try_(bad), lambda: k.parallel(bad, 3)):
            with self.assertRaises(KeyError) as c:
                f()
            self.assertIs(c.exception, err)
        self.assertEqual(k.swallow(bad), "KeyError: 'k'")
        with self.assertRaises(TypeError):
            k.try_(lambda p: "no")
        with self.assertRaises(TypeError):
            k.apply(3, 1)
        with self.assertRaisesRegex(k.GoPanic, "nil pointer"):
            k.apply(None, 1)

    def test_other_threads(self):
        self.assertEqual(k.parallel(lambda i: i, 50), sum(range(50)))


class Blocking(unittest.TestCase):
    def test_iterators(self):
        self.assertEqual(list(k.count(5)), [0, 1, 2, 3, 4])
        self.assertEqual(list(k.enumerate(["a", "b"])), [(0, "a"), (1, "b")])
        self.assertEqual(list(k.ticks(4)), [0, 1, 2, 3])
        it = k.count(1)
        self.assertEqual((next(it), next(it, None), next(it, None)), (0, None, None))
        it = k.panic_seq()
        next(it)
        with self.assertRaisesRegex(k.GoPanic, "seq"):
            next(it)
        self.assertIsNone(next(it, None))
        next(k.count(10**9))  # abandoned iterator

    def test_time(self):
        t = dt.datetime(2024, 5, 6, 7, 8, 9, 123456, dt.timezone(dt.timedelta(hours=5, minutes=30)))
        r = k.later(t, DAY)
        self.assertEqual((r, r.utcoffset()), (t + DAY, t.utcoffset()))
        old = dt.datetime(1950, 1, 1, tzinfo=dt.timezone.utc)
        self.assertEqual(k.later(old, -DAY), old - DAY)
        # Naive means local time. Python on Windows cannot convert those before 1970.
        self.assertEqual(k.later(dt.datetime(2001, 1, 2), -DAY), dt.datetime(2001, 1, 1).astimezone())
        self.assertEqual(k.year(dt.datetime(2020, 1, 1)), 2020)
        self.assertEqual(k.Node(1).when.year, 1)
        self.assertEqual(k.wait(dt.timedelta(milliseconds=1)), "done")
        with self.assertRaises(OverflowError):
            k.later(t, dt.timedelta(days=200_000))

    @unittest.skipIf(sys.platform == "win32", "needs POSIX signals")
    def test_interrupt(self):
        class Alarm(Exception):
            pass

        def handler(*a):
            raise Alarm

        old = signal.signal(signal.SIGALRM, handler)
        try:
            for f in (lambda: k.wait(dt.timedelta(seconds=30)), lambda: next(k.never())):
                signal.setitimer(signal.ITIMER_REAL, 0.1)
                start = time.monotonic()
                with self.assertRaises(Alarm):
                    f()
                self.assertLess(time.monotonic() - start, 10)
        finally:
            signal.signal(signal.SIGALRM, old)

    def test_gil_released(self):
        start = time.monotonic()
        ts = [threading.Thread(target=k.sleep, args=(dt.timedelta(milliseconds=300),)) for _ in range(8)]
        [t.start() for t in ts], [t.join() for t in ts]
        self.assertLess(time.monotonic() - start, 2)


class Runtime(unittest.TestCase):
    def settled(self):
        """Live Go objects once both garbage collectors have caught up.

        Go keeps callables and callback exceptions until its own GC runs, and
        hands the references back on the next call.
        """
        low, stable = k._nanogopy_live(), 0
        while stable < 10:
            k.collect()
            gc.collect()
            time.sleep(0.005)
            now = k._nanogopy_live()
            low, stable = (now, 0) if now < low else (low, stable + 1)
        return k._nanogopy_live()

    def test_no_leaks(self):
        base = self.settled()

        class Token:
            pass

        token = Token()
        for i in range(200):
            n = k.Node(i, "t")
            n.next = k.Node(i)
            n.next.pos, k.points(3), k.same(shapes.Square()), k.adder(1)(2), next(k.count(3))
            k.try_(lambda p, t=token: p.x)
            for f in (lambda: k.find(False), lambda: k.sum_points([k.Point(), 1]), lambda: k.try_(lambda p: 1 / 0)):
                try:
                    f()
                except Exception:
                    pass
            k.range(2000), k.echo("x" * 5000)
        del n, f
        self.assertEqual(self.settled(), base)
        self.assertLessEqual(sys.getrefcount(token), sys.getrefcount(Token()) + 1)

    def test_threads(self):
        shared, errors = k.Node(0), []

        def work():
            try:
                for i in range(300):
                    data = [k.Point(x=i) for _ in range(5)]
                    assert k.sum_points(data) == 5 * i
                    assert k.apply(lambda a, s: s + str(a), 2) == ["x0", "x1"]
                    assert shared.self() == shared
                    assert k.any({"a": [i, "s"]}) == {"a": [i, "s"]}
                    assert next(k.count(1)) == 0
            except BaseException as e:
                errors.append(e)

        ts = [threading.Thread(target=work) for _ in range(8)]
        [t.start() for t in ts], [t.join() for t in ts]
        self.assertEqual(errors, [])

    def test_mutation_during_call(self):
        stop, xs = threading.Event(), [k.Point(x=1) for _ in range(50)]

        def churn():
            while not stop.is_set():
                xs[:] = [k.Point(x=1) for _ in range(50)]
                del xs[10:]

        t = threading.Thread(target=churn)
        t.start()
        try:
            for _ in range(2000):
                self.assertIn(k.sum_points(xs), range(0, 51))
        finally:
            stop.set()
            t.join()

    def test_gil_stays_off(self):
        if hasattr(sys, "_is_gil_enabled") and "free-threading" in sys.version:
            self.assertFalse(sys._is_gil_enabled())

    @unittest.skipUnless(hasattr(os, "fork") and "FAST_ONLY" not in os.environ, "needs fork")
    def test_fork(self):
        code = (
            "import os, warnings; warnings.simplefilter('ignore'); import kitchen as k\n"
            "p = k.Point()\npid = os.fork()\n"
            "if pid == 0:\n"
            "    del p\n"
            "    try: k.add(1, 2)\n"
            "    except RuntimeError as e: os._exit(42 if 'fork' in str(e) else 1)\n"
            "    os._exit(2)\n"
            "raise SystemExit(os.waitstatus_to_exitcode(os.waitpid(pid, 0)[1]))"
        )
        self.assertEqual(self.python(code), 42)

    def test_exit(self):
        code = "import kitchen as k; n = k.Node(1); n.hook = print; it = k.count(9); next(it); f = k.adder(1)"
        self.assertEqual(self.python(code), 0)

    def test_exit_with_goroutines(self):
        """Goroutines keep calling Python while the interpreter shuts down."""
        code = "import kitchen as k; import time; k.hammer(lambda n: n, print); time.sleep(0.05)"
        run = lambda: subprocess.Popen([sys.executable, "-c", code], stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
        for _ in range(3):
            for p in [run() for _ in range(4)]:
                err = p.communicate(timeout=60)[1]
                self.assertEqual((p.returncode, err), (0, b""))

    def python(self, code):
        return subprocess.run([sys.executable, "-c", code], timeout=60).returncode

    def test_reimport(self):
        mod = sys.modules.pop("kitchen")
        try:
            import kitchen
            self.assertEqual(kitchen.add(1, 2), 3)
            self.assertIs(kitchen.Point, k.Point)
        finally:
            sys.modules["kitchen"] = mod


FREE_THREADED = "free-threading" in sys.version


class Thing:
    """Anything Python: callable, with attributes, and weakly referenceable."""

    def __init__(self, *refs):
        self.refs, self.calls = list(refs), 0

    def __call__(self, *a):
        self.calls += 1
        return a[0] if a else None


def wait_for(cond, timeout=10):
    end = time.monotonic() + timeout
    while not cond():
        if time.monotonic() > end:
            return False
        time.sleep(0.002)
    return True


def collected(ref):
    """Go may need several collections: it sometimes sees a stale pointer."""
    return wait_for(lambda: gc.collect() is None or ref() is None)


class PyObjects(unittest.TestCase):
    def test_pass_through(self):
        for o in (Thing(), 1, "s", [1], print, k.Point(), Thing):
            self.assertIs(k.identity(o), o)
            self.assertIs(k.any_object(o)["o"], o)
            self.assertIs(k.with_object(lambda x: x, o), o)
        a, b = Thing(), Thing()
        self.assertEqual(k.objects([a, None, b]), [a, None, b])
        self.assertIsNone(k.identity(None))
        self.assertIsNone(k.any_object(None)["o"])
        self.assertEqual((k.is_none(None), k.is_none(a)), (True, False))
        self.assertEqual((k.same_object(a, a), k.same_object(a, b), k.same_object(None, None)), (True, False, True))

    def test_operations(self):
        t = Thing(5)
        self.assertEqual(k.attr(t, "refs"), [5])
        k.set_attr(t, "x", {"a": [1, None]})
        self.assertEqual(t.x, {"a": [1, None]})
        self.assertEqual(k.call_method("a-b", "split", "-"), ["a", "b"])
        self.assertIsNone(k.call_method([], "append", 1))
        self.assertEqual((k.str("h\u00e9"), k.str(None), k.str(3)), ("h\u00e9", "None", "3"))
        self.assertEqual((k.value([1, "a"]), k.value(None), k.as_int(7)), ([1, "a"], None, 7))
        self.assertEqual(k.path_join(["a", "b"]), "a/b")
        p = k.Point(x=4)
        self.assertEqual(k.value(p), p)

    def test_errors(self):
        class Boom(Exception):
            def __str__(self):
                return "boom"

        e = Boom()

        def f(*a):
            raise e

        with self.assertRaises(Boom) as cm:
            k.call_method(types.SimpleNamespace(f=f), "f")
        self.assertIs(cm.exception, e)
        with self.assertRaises(AttributeError):
            k.attr(1, "nope")
        with self.assertRaisesRegex(TypeError, "cannot convert Thing"):
            k.value(Thing())
        for f in (lambda: k.as_int("x"), lambda: k.as_int(None), lambda: k.attr(None, "x"), lambda: k.call_with_chan(print)):
            self.assertRaises(k.GoError, f)
        with self.assertRaisesRegex(TypeError, "released"):
            k.released(Thing())
        with self.assertRaisesRegex(TypeError, "weak reference"):
            k.weak_get(3)

    def test_kept_callbacks(self):
        """Go stores callbacks and calls them after the call has returned."""

        class Listener:
            total = 0

            def on(self, i):
                self.total += i
                return i * 2

        li = Listener()
        k.keep(li.on, lambda i: i + 1)  # nothing in Python refers to these any more
        gc.collect()
        k.collect()
        for i in range(100):
            self.assertEqual(k.call_kept(i), (i * 2, i + 1))
        self.assertEqual(li.total, sum(range(100)))
        k.keep(lambda i: 1 / 0, None)
        with self.assertRaises(ZeroDivisionError):
            k.call_kept(1)
        r = weakref.ref(li)
        k.keep(None, None)
        del li
        self.assertTrue(collected(r))

    def test_release(self):
        for _ in range(20):
            t = Thing()
            k.release_race(t)
            r = weakref.ref(t)
            del t
            self.assertTrue(wait_for(lambda: r() is None))  # without any garbage collection

    def test_weak(self):
        t = Thing()
        get = k.weak_get(t)
        self.assertIs(get(), t)
        r = weakref.ref(t)
        del t
        self.assertTrue(collected(r))
        self.assertIsNone(get())

        class C:
            def m(self):
                return 5

        c = C()
        get = k.weak_get(c.m)
        gc.collect()
        self.assertEqual(get()(), 5)
        self.assertTrue(wait_for(lambda: k.collect() is None and gc.collect() is None or sys.getrefcount(c) <= 2))
        del c
        self.assertTrue(wait_for(lambda: k.collect() is None and get() is None))

    def test_prompt_release(self):
        t = Thing()
        r = weakref.ref(t)
        k.identity(t)
        del t
        k.collect()
        # The pending release must arrive while plain Python code runs.
        self.assertTrue(wait_for(lambda: r() is None))


class Feed(unittest.TestCase):
    def test_subscribe(self):
        f, got = feed.Feed(), []
        f.subscribe(lambda sym, price: got.append((sym, price)))
        f.start(dt.timedelta(milliseconds=1))
        self.assertTrue(wait_for(lambda: len(got) > 5))
        calls = []

        def bad(sym, price):
            calls.append(price)
            1 / 0

        def failed():
            try:
                f.check()
            except ZeroDivisionError:
                return True

        f.subscribe(bad)
        self.assertTrue(wait_for(failed))
        n = len(got)
        self.assertTrue(wait_for(lambda: len(got) > n + 5))  # the other one still gets prices
        self.assertEqual(len(calls), 1)
        f.check()
        f.stop()
        self.assertEqual(got[:2], [("GO", 100.0), ("GO", 101.0)])

    @unittest.skipIf(FREE_THREADED, "mixed cycles are not collected")
    def test_listener_cycle(self):
        class Listener:
            def __init__(self):
                self.n, self.feed = 0, feed.Feed()
                self.feed.subscribe(self.on_price)

            def on_price(self, sym, price):
                self.n += 1

        li = Listener()
        r = weakref.ref(li)
        li.feed.start(dt.timedelta(milliseconds=1))
        stop = li.feed.stop
        del li
        for _ in range(5):
            gc.collect()
        n = r().n
        self.assertTrue(wait_for(lambda: r().n > n + 5))  # the goroutine keeps it going
        stop()
        del stop
        self.assertTrue(collected(r))

    def test_queue_full(self):
        for full, want in ("drop_oldest", [0, 8, 9]), ("drop_newest", [0, 1, 2]):
            f, got, go, started = feed.Feed(), [], threading.Event(), threading.Event()

            def slow(sym, price):
                started.set()
                go.wait(20)
                got.append(price)

            sub = f.watch(slow, size=2, full=full)
            f.publish("A", 0)
            self.assertTrue(started.wait(20))  # 0 is in progress
            for i in range(1, 10):
                f.publish("A", i)
            self.assertEqual(sub.dropped, 7)
            go.set()
            self.assertTrue(wait_for(lambda: len(got) == 3))
            self.assertEqual(got, want)
            sub.close()
            f.publish("A", 99)
            self.assertEqual(len(got), 3)

    def test_queue_block(self):
        f, got = feed.Feed(), []
        with f.watch(lambda sym, price: got.append(price), 1, "block") as sub:
            self.assertIsInstance(sub, k.GoSubscription)
            for i in range(300):
                f.publish("A", i)
            self.assertTrue(wait_for(lambda: len(got) == 300))
        self.assertEqual(got, list(range(300)))
        self.assertEqual(sub.dropped, 0)

    def test_queue_exceptions(self):
        def fail(sym, price):
            raise KeyError(price)

        def failed():
            f = feed.Feed()
            sub = f.watch(fail)
            sub.check()
            f.publish("A", 1)
            self.assertTrue(wait_for(lambda: raises(sub.check)))
            f.publish("A", 2)
            f.check()  # not an error of the feed itself
            return sub

        def raises(fn):
            try:
                fn()
            except KeyError:
                return True

        with self.assertRaises(KeyError) as e:
            failed().close()
        self.assertEqual(e.exception.args, (1.0,))
        with self.assertRaises(KeyError):
            with failed():
                pass
        with self.assertRaises(ZeroDivisionError):  # not replaced by the KeyError
            with failed():
                1 / 0

    def test_queue_arguments(self):
        f = feed.Feed()
        for args in (print, 0), (print, -5), (print, 1, "drop"):
            with self.assertRaises(ValueError):
                f.watch(*args)
        with self.assertRaises(TypeError):
            f.watch(print, full=1)
        with self.assertRaises(k.GoError):
            f.watch(None)
        sub = f.watch(print, 10**15)
        with self.assertRaises(AttributeError):
            sub.dropped = 1
        with self.assertRaises(TypeError):
            k.GoSubscription().close()
        self.assertIn("lost", k.GoSubscription.dropped.__doc__)
        self.assertEqual(str(inspect.signature(feed.Feed.watch)), "(self, /, cb, size=256, full='drop_oldest')")

    def test_queue_from_callback(self):
        f, got = feed.Feed(), []

        def once(sym, price):
            got.append(price)
            f.publish("A", price + 1)
            sub.close()

        sub = f.watch(once)
        f.publish("A", 1)
        self.assertTrue(wait_for(lambda: got))
        time.sleep(0.02)
        self.assertEqual(got, [1])

    def test_queue_async_callback(self):
        async def main():
            f, got = feed.Feed(), []

            async def slow(sym, price):
                await asyncio.sleep(0.001)
                got.append(price)
                if price == 19:
                    raise KeyError(price)

            with self.assertRaises(KeyError):
                with f.watch(slow) as sub:
                    for i in range(20):
                        f.publish("A", i)
                    while len(got) < 20:
                        await asyncio.sleep(0.001)
                    await asyncio.sleep(0.05)
            self.assertEqual(got, list(range(20)))

        asyncio.run(asyncio.wait_for(main(), 60))

    def test_queue_forgotten(self):
        class Listener:
            def __init__(self):
                self.n, self.feed = 0, feed.Feed()
                self.sub = self.feed.watch(self.on_price)
                self.feed.publish("A", 1)

            def on_price(self, sym, price):
                self.n += 1

        li = Listener()
        self.assertTrue(wait_for(lambda: li.n == 1))
        r = weakref.ref(li)
        if FREE_THREADED:
            li.sub.close()  # breaks the cycle
        del li
        self.assertTrue(collected(r))

    def test_poll(self):
        class P:
            n = 0

            def update(self, n):
                self.n += 1

        p = P()
        feed.poll(p, dt.timedelta(milliseconds=1))
        self.assertTrue(wait_for(lambda: p.n > 5))
        r = weakref.ref(p)
        del p
        self.assertTrue(collected(r))


class Cycles(unittest.TestCase):
    settled = Runtime.settled

    def setUp(self):
        if FREE_THREADED:
            self.skipTest("mixed cycles are not collected on free-threaded Python")
        self.base = self.settled()

    def tearDown(self):
        if not FREE_THREADED:
            self.assertEqual(self.settled(), self.base)

    def test_kinds(self):
        class Sub(k.Box):
            pass

        def func_field(t):
            b = k.Box(fn=t)
            t.refs.append(b)

        def object_field(t):
            t.refs.append(k.Box(obj=t))

        def subclass(t):
            b = Sub(obj=t)
            b.x = {"t": (t,)}
            t.refs.append(b)

        def closure(t):
            t.refs.append(k.compose(t, t))

        def iterator(t):
            t.refs.append(k.count(5))
            next(t.refs[0])
            object_field(t)

        def two(t):
            u = Thing(k.Box(obj=t))
            t.refs.append([{1: k.Box(fn=u)}])

        def via_go(t):
            n = k.Node(1)
            n.next = k.Node(2)
            n.next.hook = t
            t.refs.append(n)

        def adapter(t):
            t.area = t.perimeter = t.name = t
            t.refs.append(k.any_object(t))
            t.refs.append(k.Box(obj=t))

        for make in (func_field, object_field, subclass, closure, iterator, two, via_go, adapter):
            with self.subTest(make.__name__):
                t = Thing()
                make(t)
                gc.collect()
                r = weakref.ref(t)
                del t
                self.assertTrue(collected(r))

    def test_goroutine_keeps_cycle(self):
        t = Thing()
        b = k.Box(fn=t, obj=t)
        t.refs.append(b)
        b.start()
        stop, r = b.stopper(), weakref.ref(t)
        del b, t
        for _ in range(10):
            n = r().calls
            gc.collect()
            self.assertTrue(wait_for(lambda: r().calls > n + 2))
        self.assertIs(r().refs[0].obj, r())
        stop()
        self.assertTrue(collected(r))

    def test_random_graphs(self):
        """Compares the collector with plain reachability."""
        rnd, end = random.Random(1), time.monotonic() + 3
        while time.monotonic() < end:
            n = rnd.randint(2, 30)
            ts, bs, out = [Thing() for _ in range(n)], [k.Box() for _ in range(n)], {}
            for i in range(n):
                out["b", i], out["t", i] = [], []
                if rnd.random() < 0.8:
                    j = rnd.randrange(n)
                    setattr(bs[i], rnd.choice(("obj", "fn")), ts[j])
                    out["b", i].append(("t", j))
                for _ in range(rnd.choice((0, 1, 1, 2))):
                    j, kind = rnd.randrange(n), rnd.choice("tbb")
                    o = (ts if kind == "t" else bs)[j]
                    ts[i].refs.append(rnd.choice((o, [o], {"k": (o,)})))
                    out["t", i].append((kind, j))
            refs = {("t", i): weakref.ref(t) for i, t in enumerate(ts)}
            roots = [key for key in out if rnd.random() < 0.04]
            keep = [(ts if kind == "t" else bs)[i] for kind, i in roots]
            reach, todo = set(), roots
            while todo:
                key = todo.pop()
                if key not in reach:
                    reach.add(key)
                    todo += out[key]
            del ts, bs, o
            for _ in range(2):
                gc.collect()
                for key in reach:  # never too early
                    if key in refs:
                        self.assertEqual(refs[key]()(7), 7)
                        for x in refs[key]().refs:
                            if isinstance(x, k.Box):
                                x.obj, x.fn
            x = None
            for key in refs.keys() - reach:
                self.assertTrue(collected(refs[key]))
            del keep
            for r in refs.values():
                self.assertTrue(collected(r))

    def test_threads(self):
        errors = []

        def work(seed):
            rnd = random.Random(seed)
            try:
                for i in range(100):
                    bs = [k.Box() for _ in range(4)]
                    for b in bs:
                        t = Thing(rnd.choice(bs))
                        b.fn, b.obj = t, t
                    if i % 10 == 0:
                        gc.collect()
                    for b in bs:
                        assert b.fn(i) == i and isinstance(b.obj.refs[0], k.Box)
            except BaseException as e:
                errors.append(e)

        ts = [threading.Thread(target=work, args=(s,)) for s in range(6)]
        [t.start() for t in ts], [t.join() for t in ts]
        self.assertEqual(errors, [])

    def test_finalizer(self):
        """__del__ may find the Go object gone, but must not crash."""
        seen = []

        class D(Thing):
            def __del__(self):
                try:
                    seen.append(self.refs[0].obj is not None)
                except ReferenceError as e:
                    seen.append("garbage-collected" in str(e))

        d = D()
        d.refs.append(k.Box(obj=d))
        r = weakref.ref(d)
        del d
        self.assertTrue(collected(r))
        self.assertEqual(seen, [True])

    def test_automatic(self):
        """Without gc.collect(), garbage does not pile up."""
        for _ in range(30_000):
            t = Thing()
            t.refs.append(k.Box(obj=t))
        self.assertLess(k._nanogopy_live(), 25_000)
        del t


if __name__ == "__main__":
    print(sys.version, flush=True)
    faulthandler.dump_traceback_later(300, exit=True)
    unittest.main()
