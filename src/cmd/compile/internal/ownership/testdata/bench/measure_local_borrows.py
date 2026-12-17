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
    if kind in ("fixed_rows", "variable_rows"):
        lines.append("func add(p,q *int) int { *p += *q; return *p }")
    for i in range(1000):
        lines.extend([f"func F{i}(x int) int {{", "sum := 0"])
        for j in range(10):
            if kind == "scalar":
                lines.append(f"sum += x + {j}")
                continue
            if kind in ("fixed_rows", "variable_rows"):
                # Both programs update independent fields. Only the
                # subscripts selecting the two rows change.
                first, second = ("0", "1") if kind == "fixed_rows" else (f"i{j}", f"k{j}")
                lines.extend([f"var rows{j} [2]struct{{a,b int}}", f"i{j},k{j} := x&1,(x>>1)&1",
                              f"p{j} := &rows{j}[{first}]", f"q{j} := &rows{j}[{second}]",
                              f"p{j}.a = x+i{j}", f"q{j}.b = x+k{j}",
                              f"a{j} := &p{j}.a", f"b{j} := &q{j}.b",
                              f"sum += add(a{j}, b{j})"])
                continue
            if kind in ("stable", "reassigned"):
                # Change only the name used in the subscript. Both values
                # are equal when the address is taken.
                index = "k" if kind == "stable" else "i"
                lines.extend([f"v{j} := [2]int{{x, x + {j}}}", f"k{j} := x & 1", f"i{j} := k{j}",
                              f"p{j} := &v{j}[{index}{j}]", f"i{j} = 1 - i{j}",
                              f"sum += read(p{j}) + i{j}"])
                continue
            if kind in ("field", "projection"):
                # Hold the number of declarations, fields and calls constant.
                lines.extend([f"var v{j} struct{{ a,b int }}", f"v{j}.b = x + {j}"])
                if kind == "field":
                    lines.extend([f"p{j} := &v{j}.b", f"q{j} := p{j}"])
                else:
                    lines.extend([f"p{j} := &v{j}", f"q{j} := &p{j}.b"])
                lines.append(f"sum += read(q{j})")
                continue
            lines.append(f"v{j} := x + {j}")
            if kind == "direct":
                lines.append(f"sum += read(&v{j})")
                continue
            lines.append(f"p{j} := &v{j}")
            if kind == "copy":
                lines.extend([f"q{j} := p{j}", f"sum += read(q{j})"])
            else:
                lines.append(f"sum += read(p{j})")
        lines.extend(["return sum", "}"])
    return "\n".join(lines)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("before", type=Path)
    parser.add_argument("after", type=Path)
    parser.add_argument("--samples", type=int, default=15)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--rows", action="store_true",
                      help="compare separate fields at fixed and variable array indices")
    mode.add_argument("--indices", action="store_true",
                      help="compare a fixed array index with a copy reassigned after address selection")
    mode.add_argument("--projections", action="store_true",
                      help="compare field addresses taken directly and through a pointer")
    mode.add_argument("--copies", action="store_true",
                      help="compare compilers that both support local borrows, adding copies on the newer one")
    args = parser.parse_args()
    if args.samples < 2:
        parser.error("--samples must be at least 2")
    compilers = {"before": args.before.resolve(), "after": args.after.resolve()}
    os.environ["GOMAXPROCS"] = "1"
    with tempfile.TemporaryDirectory() as tmp:
        directory = Path(tmp)
        inputs = {}
        kinds = ["scalar", "direct", "borrow"]
        if args.rows:
            kinds = ["fixed_rows", "variable_rows"]
        elif args.indices:
            kinds = ["stable", "reassigned"]
        elif args.projections:
            kinds = ["field", "projection"]
        elif args.copies:
            kinds.append("copy")
        for kind in kinds:
            inputs[kind] = directory / (kind + ".go")
            inputs[kind].write_text(source(kind))
        # Only the last workload requires the new compiler.
        order = [(rev, kind) for rev in compilers for kind in kinds
                 if (rev, kind) != ("before", kinds[-1])]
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
