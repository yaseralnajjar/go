#!/usr/bin/env python3
# Copyright 2026 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

"""Measure native text size and compile phases as fixed ownership frames grow."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import random
import re
from statistics import median
import subprocess
import tempfile
import time


def program(owners, exits, mixed):
    lines = ["package bench", "//go:noinline", "func slice() []byte {return make([]byte,0,65)}",
             "//go:noinline", "func pointer() *int {return new(int)}",
             "func Host(tag int) int {", "total := 0"]
    for i in range(owners):
        if mixed and i % 2:
            lines.extend((f"p{i} := pointer()", f"*p{i} = tag", f"total += *p{i}"))
        else:
            lines.extend((f"s{i} := slice()", f"total += cap(s{i})"))
    lines.extend(f"if tag == {i} {{return total+{i}}}" for i in range(exits - 1))
    return "\n".join([*lines, "return total", "}", ""])


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("go", type=lambda p: Path(p).resolve())
    parser.add_argument("--samples", type=int, default=11)
    args = parser.parse_args()
    if args.samples < 2:
        parser.error("--samples must be at least 2")
    env = dict(os.environ, GOAMD64="v1", GOMAXPROCS="1")
    tool = Path(subprocess.check_output([args.go, "env", "GOTOOLDIR"], env=env, text=True).strip()) / "compile"
    rng = random.Random(9241)
    rows = []
    with tempfile.TemporaryDirectory() as directory:
        root = Path(directory)
        phases = root / "phases.txt"
        commands = []
        for owners, exits in ((128, 1), (512, 1), (1024, 1), (64, 64)):
            for shape in ("slice", "mixed"):
                source = root / f"{owners}-{exits}-{shape}.go"
                source.write_text(program(owners, exits, shape == "mixed"))
                for mode in ("ordinary", "ownership"):
                    cmd = [tool, "-complete", "-p", "bench", "-c", "1", "-o", root / "bench.a"]
                    if mode == "ownership":
                        cmd.append("-ownership")
                    listing = subprocess.check_output([*cmd, "-S", source], env=env, text=True)
                    text_size = int(re.search(r"^bench\.Host STEXT[^\n]*?size=(\d+)", listing, re.M).group(1))
                    row = dict(owners=owners, exits=exits, shape=shape, mode=mode, text_bytes=text_size, samples=[])
                    rows.append(row)
                    commands.append(([*cmd, "-bench", phases, source], row))
        for _ in range(args.samples):
            rng.shuffle(commands)
            for cmd, row in commands:
                phases.write_text("")
                start = time.perf_counter_ns()
                subprocess.run(cmd, check=True, env=env, stdout=subprocess.DEVNULL)
                sample = {"wall_ms": (time.perf_counter_ns() - start) / 1e6}
                for line in phases.read_text().splitlines():
                    fields = line.split()
                    if len(fields) < 4 or fields[3] != "ns/op":
                        continue
                    for phase in ("fe:ownership-check", "fe:ownership-frames", "be:subtotal"):
                        if fields[0].endswith(":" + phase):
                            sample[phase] = int(fields[2]) / 1e6
                if "be:subtotal" not in sample or row["mode"] == "ownership" and len(sample) != 4:
                    raise ValueError(f"incomplete compiler timings: {sample}")
                row["samples"].append(sample)
    for row in rows:
        row["medians_ms"] = {k: median(v[k] for v in row["samples"]) for k in row["samples"][0]}
    with tool.open("rb") as data:
        digest = hashlib.file_digest(data, "sha256").hexdigest()
    print(json.dumps(dict(compiler_sha256=digest, cpu_affinity=sorted(os.sched_getaffinity(0)),
                          samples=args.samples, seed=9241, measurements=rows), indent=2))


if __name__ == "__main__":
    main()
