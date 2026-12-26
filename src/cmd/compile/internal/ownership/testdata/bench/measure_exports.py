# Copyright 2026 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

"""Measure separate compilation of a leaf package and a forwarding package."""

import argparse
import json
import os
from pathlib import Path
import random
from statistics import median
import tempfile

from measure import execute


def sources(directory, workload):
    for package in ("leaf", "mid"):
        with (directory / f"{package}.go").open("w") as source:
            print(f"package {package}", file=source)
            if package == "mid":
                print('import "bench/leaf"', file=source)
            for i in range(256):
                if workload == "readers":
                    body = "*p + *q" if package == "leaf" else f"leaf.F{i}(q, p)"
                    declaration = f"func F{i}(p,q *int) int {{ return {body} }}"
                elif package == "leaf":
                    body = "q:=new(int); *q=*p; return q" if workload == "factories" else "return p"
                    declaration = f"func F{i}(p *int) *int {{ {body} }}"
                elif workload == "factories":
                    declaration = f"func F{i}(p *int) int {{ q:=leaf.F{i}(p); return *q }}"
                else:
                    declaration = f"func F{i}(n int) int {{ return *leaf.F{i}(&n) }}"
                print(f"//go:noinline\n{declaration}", file=source)
    (directory / "cfg").write_text(f"packagefile bench/leaf={directory / 'leaf.a'}\n")


def compile_pair(compiler, ownership, directory):
    wall = cpu = 0
    rss = size = 0
    for package in ("leaf", "mid"):
        archive = directory / f"{package}.a"
        args = [compiler, "-complete", "-pack", "-c", "1", "-p", f"bench/{package}"]
        if ownership:
            args.append("-ownership")
        if package == "mid":
            args.extend(["-importcfg", directory / "cfg"])
        elapsed, peak, used = execute(args + ["-o", archive, directory / f"{package}.go"])
        wall += elapsed
        cpu += used
        rss = max(rss, peak)
        size += archive.stat().st_size
    return {"wall_ms": wall * 1000, "cpu_ms": cpu * 1000, "peak_rss_KiB": rss,
            "archive_bytes": size}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("before", type=Path, help="Go compiler executable")
    parser.add_argument("after", type=Path, nargs="?", help="optional second Go compiler to compare")
    parser.add_argument("--samples", type=int, default=25)
    parser.add_argument("--workload", choices=("readers", "factories", "relays"), default="readers")
    args = parser.parse_args()
    if args.samples < 2:
        parser.error("--samples must be at least 2")
    compilers = ({"before": args.before.resolve(), "after": args.after.resolve()}
                 if args.after else {"current": args.before.resolve()})
    runs = [(name, mode) for name in compilers for mode in ("ordinary", "ownership")]
    samples = {f"{name}_{mode}": [] for name, mode in runs}
    rng = random.Random(27)
    os.environ["GOMAXPROCS"] = "1"
    with tempfile.TemporaryDirectory() as tmp:
        directory = Path(tmp)
        sources(directory, args.workload)
        for i in range(args.samples + 1):
            rng.shuffle(runs)
            for name, mode in runs:
                row = compile_pair(compilers[name], mode == "ownership", directory)
                if i:  # warm each configuration once
                    samples[f"{name}_{mode}"].append(row)
    medians = {key: {m: median(row[m] for row in rows) for m in rows[0]}
               for key, rows in samples.items()}
    print(json.dumps({"medians": medians, "samples": samples}, indent=2))


if __name__ == "__main__":
    main()
