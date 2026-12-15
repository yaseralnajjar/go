# Copyright 2026 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch

import steady


class SustainedTest(unittest.TestCase):
    def test_bound(self):
        with self.assertRaises(ValueError):
            steady.upper_median([0] * 4)
        self.assertEqual(steady.upper_median(range(5)), 4)
        self.assertEqual(steady.upper_median(range(12, 0, -1)), 10)

    def test_growth(self):
        self.assertEqual(steady.growth([1, 3, 5, 7]), 6)
        self.assertEqual(steady.growth([2, 3, 3, 2]), 0)
        self.assertEqual(steady.growth([4, 3, 2, 1]), -3)

    def test_budget(self):
        n = steady.BATCHES
        runs = [{"batch_ns": [1000] * n, "cpu_ns": (n + steady.WARMUP) * 500}] * 12
        flat = [128] * n
        growing = list(range(n))
        for count, ok in [(2, True), (3, False)]:
            data = [flat] * (12 - count) + [growing] * count
            result = steady.summarize(runs, data, 10)
            self.assertEqual(result["within_budget"], ok)
            self.assertEqual(result["operations_per_second"], 10_000_000)
            self.assertEqual(result["process_cpu_ns_per_operation"], 50)

    def child(self, code):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        app = Path(directory.name, "test")
        app.write_text(f"#!{sys.executable}\nimport os\n{code}\n")
        app.chmod(0o700)
        return app

    def test_barrier(self):
        n = steady.WARMUP + steady.BATCHES
        app = self.child(f"""for _ in range({n}):
    os.write(2, b"." * 4096)
    os.write(2, b"+" * 4096)
""")
        with patch.object(steady, "rss", side_effect=list(range(n))) as observe:
            self.assertEqual(steady.run(app, True), list(range(steady.WARMUP, n)))
            self.assertEqual(observe.call_count, n)

    def test_back_to_back(self):
        n = steady.WARMUP + steady.BATCHES
        app = self.child(f"""for _ in range({n}):
    os.write(2, b"." * 4096)
""")
        with patch.object(steady, "rss", side_effect=AssertionError):
            result = steady.run(app, False)
            self.assertEqual(len(result["batch_ns"]), steady.BATCHES)
            self.assertGreater(min(result["batch_ns"]), 0)

    def test_lost_checkpoint(self):
        for result in (ProcessLookupError(), FileNotFoundError(), ""):
            with patch.object(Path, "read_text", side_effect=[result]):
                with self.assertRaises(RuntimeError):
                    steady.rss(123)
        with patch.object(Path, "read_text", side_effect=PermissionError):
            with self.assertRaises(PermissionError):
                steady.rss(123)

    def test_failure(self):
        for data in (b"", b"x", b".."):
            with self.assertRaises(RuntimeError):
                steady.run(self.child(f"os.write(2, {data!r})"), False)
        with self.assertRaises(RuntimeError):
            steady.run(self.child('os.write(2, b"." * 4096)'), True)


if __name__ == "__main__":
    unittest.main()
