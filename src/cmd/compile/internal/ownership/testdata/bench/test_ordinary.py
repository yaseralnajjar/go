# Copyright 2026 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

from pathlib import Path
import sys
import unittest
from unittest.mock import patch

import ordinary


TOOL = "/tmp/go tools/compile"


def mapping(perms, rss, anon=0, path=TOOL):
    return (f"00400000-00500000 {perms} 00000000 08:10 1 {path}\n"
            f"Rss: {rss} kB\nPss: 32 kB\nAnonymous: {anon} kB\n")


class OrdinaryTest(unittest.TestCase):
    def test_mappings(self):
        first = (mapping("r-xp", 64) + mapping("rw-p", 32, 20) +
                 mapping("r--p", 16) + mapping("r--p", 8, 4) +
                 mapping("r-xp", 128, path=TOOL + ".old"))
        # Keep a single snapshot, even if a later mapping grew.
        reads = [first, mapping("r-xp", 72), ProcessLookupError()]
        with patch.object(Path, "read_text", side_effect=reads):
            self.assertEqual(ordinary.mapped_pages(123, TOOL), [64, 12, 20])

    def test_incomplete(self):
        prefix = mapping("r--p", 64)
        for tail in ["", "Rss: 20 kB\n", "Anonymous: 12 kB\n",
                     "Rss: 4 kB\nAnonymous: 8 kB\n"]:
            text = prefix + mapping("r-xp", 16).split("Rss:")[0] + tail
            self.assertIsNone(ordinary.mapping_sample(text, TOOL))
        with patch.object(Path, "read_text", side_effect=PermissionError):
            self.assertIsNone(ordinary.mapped_pages(123, TOOL))

    def test_status(self):
        with self.assertRaisesRegex(RuntimeError, "failed: 7"):
            ordinary.mappings([sys.executable, "-c", "raise SystemExit(7)"], None)


if __name__ == "__main__":
    unittest.main()
