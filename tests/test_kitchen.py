"""Feature tests, run by internal/e2e on every available interpreter."""
import array
import copy
import datetime as dt
import gc
import inspect
import os
import signal
import subprocess
import sys
import threading
import time
import unittest

import kitchen as top
from kitchen import kitchen as k, shapes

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
        self.assertEqual(k.Color.__module__, "kitchen.kitchen")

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
        self.assertEqual(k.join.__module__, "kitchen.kitchen")
        self.assertIn("Point is a plain value", k.Point.__doc__)
        self.assertIn("optional", k.Point.label.__doc__)
        self.assertIn("Go function add", repr(k.add))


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
        self.assertIsInstance(c.exception, top.GoError)
        self.assertIsInstance(c.exception, RuntimeError)
        self.assertIsNone(k.fail(""))
        with self.assertRaisesRegex(top.GoError, "^x{9000}$"):
            k.fail("x" * 9000)

    def test_panics(self):
        with self.assertRaisesRegex(top.GoPanic, "boom") as c:
            k.Node(1).panic()
        self.assertIn("kitchen.(*Node).Panic", c.exception.stack)
        with self.assertRaisesRegex(top.GoPanic, "nil pointer"):
            k.Node(1).nil_deref()
        with self.assertRaisesRegex(top.GoPanic, "ctx <nil>"):
            k.goexit_panic()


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
        with self.assertRaisesRegex(top.GoPanic, "nil pointer"):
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
        with self.assertRaisesRegex(top.GoPanic, "seq"):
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
        low, stable = top._nanogopy_live(), 0
        while stable < 10:
            k.collect()
            gc.collect()
            time.sleep(0.005)
            now = top._nanogopy_live()
            low, stable = (now, 0) if now < low else (low, stable + 1)
        return top._nanogopy_live()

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
            "import os, warnings; warnings.simplefilter('ignore'); from kitchen import kitchen as k\n"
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
        code = "from kitchen import kitchen as k; n = k.Node(1); n.hook = print; it = k.count(9); next(it); f = k.adder(1)"
        self.assertEqual(self.python(code), 0)

    def python(self, code):
        return subprocess.run([sys.executable, "-c", code], timeout=60).returncode

    def test_reimport(self):
        mod = sys.modules.pop("kitchen")
        try:
            import kitchen
            self.assertEqual(kitchen.kitchen.add(1, 2), 3)
            self.assertIs(kitchen.kitchen.Point, k.Point)
        finally:
            sys.modules["kitchen"] = mod


if __name__ == "__main__":
    print(sys.version)
    unittest.main()
