"""Where packages end up. The argument says which module was built; see TestLayout."""

import faulthandler
import importlib
import sys
import unittest


class Root(unittest.TestCase):
    def test_top_level(self):
        import layout
        from layout import extra
        self.assertEqual(layout.__name__, "layout")
        self.assertIn("Package core", layout.__doc__)
        self.assertIn("Package extra", extra.__doc__)
        self.assertFalse(hasattr(layout, "core"))
        self.assertIs(layout.extra, extra)  # not the Go function of that name
        self.assertIs(importlib.import_module("layout.extra"), extra)
        self.assertEqual(layout.LIMIT, 7)
        self.assertIs(layout.raise_(layout.Level.LOW), layout.Level.HIGH)
        for x in (layout.Box, layout.Level, layout.ErrCore, layout.fail):
            self.assertEqual(x.__module__, "layout")
        for x in (extra.Sizer, extra.ErrExtra, extra.fail):
            self.assertEqual(x.__module__, "layout.extra")

    def test_together(self):
        import layout
        from layout import extra
        box = layout.Box(n=3)
        self.assertIsInstance(box, extra.Sizer)
        self.assertEqual((layout.measure(box), extra.twice(box)), (3, 6))
        self.assertRaises(layout.ErrCore, layout.fail)
        self.assertRaises(extra.ErrExtra, extra.fail)
        self.assertTrue(issubclass(extra.ErrExtra, layout.GoError))
        bigger = layout.parts.bigger(box)
        self.assertIs(type(bigger), layout.Box)
        self.assertEqual(bigger.n, 4)
        self.assertIs(layout.parts.top(), layout.Level.HIGH)


class NoRoot(unittest.TestCase):
    def test_submodules_only(self):
        import plain
        from plain import extra, plain as sub
        self.assertEqual(sub.__name__, "plain.plain")
        self.assertEqual(sub.add(1, 2), 3)
        self.assertEqual(sub.add.__module__, "plain.plain")
        self.assertFalse(hasattr(plain, "add"))
        self.assertFalse(hasattr(plain, "__all__"))
        self.assertRaises(plain.GoError, extra.fail)


if __name__ == "__main__":
    faulthandler.dump_traceback_later(300, exit=True)
    unittest.main(argv=[sys.argv[0], {"root": "Root", "none": "NoRoot"}[sys.argv[1]], "-v"])
