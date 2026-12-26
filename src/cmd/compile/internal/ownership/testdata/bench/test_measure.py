# Copyright 2026 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

import itertools
import os
from pathlib import Path
import sys
import unittest
from unittest.mock import patch

import measure


class MeasurementTest(unittest.TestCase):
    def test_workloads(self):
        fixtures = {p.parent.name for p in Path(__file__).parent.glob("*/main.go")}
        names = [name for name, _ in measure.WORKLOADS]
        self.assertCountEqual(names, fixtures)
        for name, count in measure.WORKLOADS:
            self.assertGreater(count, 0, name)

    def test_order(self):
        modes = ("ordinary", "stock", "ownership")
        orders = [tuple(measure.run_order(modes, i)) for i in range(6)]
        self.assertCountEqual(orders, itertools.permutations(modes))

    def test_paired_change(self):
        before = [0.009, 0.003, 0.006] * 10
        after = [0.008, 0.002, 0.012] * 10
        self.assertEqual(measure.paired_change(before, after),
                         {"median": -1.0, "median_ci95": [-1.0, 6.0]})
        self.assertEqual(measure.paired_change([0], [0.001]), {"median": 1.0})
        with self.assertRaises(ValueError):
            measure.paired_change([1], [1, 2])

    def test_pair_order(self):
        modes = ["baseline_ownership", "ownership"]
        self.assertEqual(measure.run_order(modes, 0), modes)
        self.assertEqual(measure.run_order(modes, 1), modes[::-1])

    def test_four_modes(self):
        modes = ("ordinary", "stock", "ownership", "baseline_ownership")
        orders = [measure.run_order(modes, i) for i in range(4)]
        for group in [*orders, *zip(*orders)]:
            self.assertCountEqual(group, modes)
        pairs = [pair for order in orders for pair in itertools.pairwise(order)]
        self.assertCountEqual(pairs, itertools.permutations(modes, 2))
        self.assertEqual(measure.run_order(modes, 4), orders[0])

    def test_missing(self):
        self.assertEqual(measure.memory_stats([None, None]), (None, 0))
        self.assertEqual(measure.memory_stats([None, 16]), (None, 1))
        self.assertEqual(measure.memory_stats([16, None, 24]), (20, 2))

    def test_peak(self):
        reads = ["Rss: 16 kB", "Pss: 100 kB\nRss: 8 kB", ProcessLookupError()]
        with patch.object(measure.Path, "read_text", side_effect=reads):
            self.assertEqual(measure.resident_peak(123), 16)
        for error in (PermissionError, FileNotFoundError):
            with patch.object(measure.Path, "read_text", side_effect=error):
                self.assertIsNone(measure.resident_peak(123))

    def test_peak_breakdown(self):
        # A later anonymous high-water mark and a second, equal RSS
        # must not replace the accounting for the first RSS peak.
        reads = ["Rss: 16 kB\nAnonymous: 4 kB", "Rss: 12 kB\nAnonymous: 12 kB",
                 "Rss: 16 kB\nAnonymous: 8 kB", ProcessLookupError()]
        with patch.object(measure.Path, "read_text", side_effect=reads):
            self.assertEqual(measure.resident_breakdown(123), (16, 4, 12))
        for data, want in [("", (None, None, None)), ("Rss: 8 kB", (8, None, None)),
                           ("Anonymous: 0 kB\nRss: 8 kB", (8, 0, 8))]:
            with patch.object(measure.Path, "read_text", side_effect=[data, ""]):
                self.assertEqual(measure.resident_breakdown(123), want)
        for data in ["Pss: 8 kB", "Rss: 8 kB\nAnonymous: 12 kB"]:
            with patch.object(measure.Path, "read_text", side_effect=[data, ""]):
                with self.assertRaises(RuntimeError):
                    measure.resident_breakdown(123)

    def test_isolation(self):
        with patch.object(measure, "resident_peak", return_value=128) as observe:
            argv = [sys.executable, "-c", "pass"]
            elapsed, cpu = measure.run_once(argv)
            self.assertGreater(elapsed, 0)
            self.assertGreaterEqual(cpu, 0)
            observe.assert_not_called()
            self.assertEqual(measure.run_once(argv, sample=True), 128)
            observe.assert_called_once()
            elapsed, peak, cpu = measure.execute(argv)
            self.assertEqual(peak, 128)

    def test_sampler_cpu(self):
        original = os.sched_getaffinity(0)
        if len(original) < 2:
            self.skipTest("requires two CPUs")
        worker, observer = sorted(original)[:2]

        def observe(pid):
            self.assertEqual(os.sched_getaffinity(0), {observer})
            return 64

        check = f"import os, sys; sys.exit(os.sched_getaffinity(0) != {{{worker}}})"
        argv = [sys.executable, "-c", check]
        try:
            os.sched_setaffinity(0, {worker})
            with patch.object(measure, "resident_peak", side_effect=observe):
                self.assertEqual(measure.run_once(argv, sample=True, sampler_cpu=observer), 64)
            self.assertEqual(os.sched_getaffinity(0), {worker})
            with patch.object(measure, "resident_peak", side_effect=RuntimeError):
                with self.assertRaises(RuntimeError):
                    measure.run_once(argv, sample=True, sampler_cpu=observer)
            self.assertEqual(os.sched_getaffinity(0), {worker})
        finally:
            os.sched_setaffinity(0, original)

    def test_failure(self):
        for sample in (False, True):
            with self.assertRaisesRegex(RuntimeError, "status 7"):
                measure.run_once([sys.executable, "-c", "raise SystemExit(7)"], sample=sample)


if __name__ == "__main__":
    unittest.main()
