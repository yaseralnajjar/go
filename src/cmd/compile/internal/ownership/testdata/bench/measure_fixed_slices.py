#!/usr/bin/env python3
# Copyright 2026 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

"""Measure a returned slice of length one with small and mapped capacities."""

import argparse
import json
import os
from pathlib import Path
import platform
import subprocess
import tempfile

from measure import measure


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("go", type=lambda p: Path(p).resolve())
    parser.add_argument("--samples", type=int, default=21)
    args = parser.parse_args()
    if args.samples < 2:
        parser.error("--samples must be at least 2")
    compiler = Path(subprocess.check_output([args.go, "env", "GOTOOLDIR"], text=True).strip()) / "compile"
    tools = {"ordinary": (args.go, compiler, []), "ownership": (args.go, compiler, ["-ownership"])}
    source = Path(__file__).parent / "fixedslice" / "main.go"
    template = source.read_text()
    for marker in ("const calls = 10000", "const capacity = 184", "func factory()"):
        if template.count(marker) != 1:
            raise ValueError(f"missing benchmark control {marker!r}")
    report = {"toolchain": subprocess.check_output([args.go, "version"], text=True).strip(),
              "host": platform.platform(), "samples": args.samples,
              "cpu_affinity": sorted(os.sched_getaffinity(0)),
              "environment": {k: os.environ.get(k) for k in ("GOMAXPROCS", "GOAMD64", "GOFLAGS", "GOGC", "GOMEMLIMIT")},
              "measurements": []}
    with tempfile.TemporaryDirectory() as tmp:
        main_go = Path(tmp) / "main.go"
        for capacity in (184, 4097):
            for noinline in (False, True):
                for calls in (0, 10000):
                    text = template.replace("const capacity = 184", f"const capacity = {capacity}")
                    text = text.replace("const calls = 10000", f"const calls = {calls}")
                    if noinline:
                        text = text.replace("func factory()", "//go:noinline\nfunc factory()")
                    main_go.write_text(text)
                    metrics = measure(tools, main_go, args.samples, calls)
                    report["measurements"].append({"capacity": capacity, "noinline_factory": noinline,
                                                   "calls": calls, **metrics})
    print(json.dumps(report, indent=2))


if __name__ == "__main__":
    main()
