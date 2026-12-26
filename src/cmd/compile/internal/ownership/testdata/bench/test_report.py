# Copyright 2026 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

import json
from pathlib import Path
import unittest

import report
import steady


def read(name):
    # The first revision with all three reports is a fixed test fixture.
    path = Path(steady.__file__).parent / "results" / f"linux-amd64-v103-{name}.json"
    return json.loads(path.read_text())


class ReportTests(unittest.TestCase):
    def test_comparison(self):
        objects, processes, batches = report.compare(read)
        self.assertEqual(len(objects), 23)
        self.assertEqual(processes.keys(), objects.keys())
        self.assertEqual(len(batches), 10)
        times = report.changes(processes, "process_ms_median")
        self.assertEqual({name for name, value in times.items() if value > 0},
                         {"splitwork", "branchworkers"})

    def test_inconsistent_reports(self):
        for name, path, value in [
            ("steady-1", ["fork", "compiler_sha256"], "other"),
            ("steady-4", ["environment", "GOAMD64"], "v3"),
            ("steady-1", ["cases", "replace-1", "results", "ownership", "within_budget"], False),
            ("steady-4", ["cases", "workers-8", "results", "ordinary", "resident_kib"], []),
            ("steady-4", ["cases", "churn-256", "sha256", "memory", "ordinary"], "other"),
            ("ordinary", ["cases", "splitwork", "fork", "sha256"], "other"),
            ("ordinary", ["cases", "splitwork", "stock", "rss_anonymous_other_kib"], [None] * 48),
            ("listborrow", ["tool_sha256", "ownership", "link"], "other"),
            ("listborrow", ["listborrow", "ordinary", "executable_sha256"], "other"),
            ("listborrow", ["listborrow", "ownership", "rss_observed_runs"], 12),
        ]:
            def changed(key):
                data = read(key)
                if key == name:
                    item = data
                    for part in path[:-1]:
                        item = item[part]
                    item[path[-1]] = value
                return data

            with self.subTest(name=name, path=path), self.assertRaises(ValueError):
                report.compare(changed)

    def test_bad_measurements(self):
        for value in (0, -1, None, float("nan"), float("inf")):
            with self.subTest(value=value), self.assertRaises(ValueError):
                report.changes({"example": {"ordinary": {"t": value}, "ownership": {"t": 1}}}, "t")


if __name__ == "__main__":
    unittest.main()
