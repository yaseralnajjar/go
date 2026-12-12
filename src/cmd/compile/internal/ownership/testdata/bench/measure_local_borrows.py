# Copyright 2026 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

"""Measure compiler cost for 10,000 local borrows and two controls on Linux."""

import argparse
import json
import os
from pathlib import Path
import random
from statistics import median
import tempfile

from measure import execute


def source(kind):
    lines = ["package scale", "func read(p *int) int { return *p }"]
    for i in range(1000):
        lines.extend([f"func F{i}(x int) int {{", "sum := 0"])
        for j in range(10):
            if kind == "scalar":
                lines.append(f"sum += x + {j}")
                continue
            lines.append(f"v{j} := x + {j}")
            if kind == "borrow":
                lines.extend([f"p{j} := &v{j}", f"sum += read(p{j})"])
            else:
                lines.append(f"sum += read(&v{j})")
        lines.extend(["return sum", "}"])
    return "\n".join(lines)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("before", type=Path)
    parser.add_argument("after", type=Path)
    parser.add_argument("--samples", type=int, default=15)
    args = parser.parse_args()
    if args.samples < 2:
        parser.error("--samples must be at least 2")
    compilers = {"before": args.before.resolve(), "after": args.after.resolve()}
    os.environ["GOMAXPROCS"] = "1"
    with tempfile.TemporaryDirectory() as tmp:
        directory = Path(tmp)
        inputs = {}
        for kind in ("scalar", "direct", "borrow"):
            inputs[kind] = directory / (kind + ".go")
            inputs[kind].write_text(source(kind))
        # The earlier compiler rejects a bound scalar address.
        order = [(rev, kind) for rev in compilers for kind in inputs
                 if (rev, kind) != ("before", "borrow")]
        rows = {rev + "_" + kind: [] for rev, kind in order}
        rng = random.Random(27)
        for i in range(args.samples + 1):
            rng.shuffle(order)
            for rev, kind in order:
                wall, rss, cpu = execute([compilers[rev], "-c", "1", "-ownership", "-complete",
                                          "-p", "scale", "-o", directory / "out.a", inputs[kind]])
                if i:
                    rows[rev + "_" + kind].append({"wall_ms": wall * 1000,
                                                   "cpu_ms": cpu * 1000, "rss_KiB": rss})
    medians = {key: {metric: median(r[metric] for r in samples) for metric in samples[0]}
               for key, samples in rows.items()}
    print(json.dumps({"samples": rows, "medians": medians}, indent=2))


if __name__ == "__main__":
    main()
