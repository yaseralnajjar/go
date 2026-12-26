# Copyright 2026 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

"""Compare 288 slice programs with a released Go compiler on linux/amd64."""

import argparse
import itertools
import os
import subprocess
import tempfile
from collections import Counter
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

MODULE = "example.org/appendcapacity"
INITIAL = ("var s []T", "s := make([]T, 0)", "s := make([]T, 0, 3)")
APPENDS = (
    "s = append(s, T(i))",
    "s = append(s, T(i), T(i+1))",
    "if i%2 == 0 { s = append(s, T(i), T(i+1), T(i+2)) } else { s = append(s, T(i)) }",
)
RANGE = "for _, v := range s { h = h*127 + uint64(v) }"
INDEX = "for i := range len(s) { h = h*127 + uint64(s[i]) }"
SCANS = (RANGE, "for range s { h++ }; " + RANGE, INDEX, RANGE + "; s = append(s, 1); h = h*31 + uint64(cap(s))")
TRACE = """
func main() {
	for n := range 40 {
		h := collect(n)
		for i := range 64 {
			if h & (1<<uint(i)) == 0 { print("0") } else { print("1") }
		}
		println("")
	}
}
"""


def compare(root, release, fork, case):
    element, initial, growth, scan, pragma = case
    with tempfile.TemporaryDirectory(dir=root) as work:
        work = Path(work)
        (work / "go.mod").write_text(f"module {MODULE}\ngo 1.27\n")
        body = f"""
{pragma}func collect(n int) uint64 {{
    {initial}
    var h uint64
    for i := range n {{ {growth}; h = h*31 + uint64(cap(s)) }}
    {scan}
    return h
}}
"""
        (work / "main.go").write_text("package main\n" + body.replace("T", element) + TRACE)
        counts = Counter()
        for flags in ("", "-l", "-N -l"):
            expected = None
            for mode, tool in (("ordinary", release), ("ownership", fork)):
                args = [tool, "build", "-buildvcs=false"]
                if flags:
                    args.append(f"-gcflags={MODULE}={flags}")
                if mode == "ownership":
                    args.append("-ownership")
                cache = root / mode
                env = dict(os.environ, GOCACHE=str(cache), GOFLAGS="", GOWORK="off",
                           GOAMD64="v1", CGO_ENABLED="0", GOMAXPROCS="1")
                build = subprocess.run(args + ["-o", "app", "."], cwd=work, env=env, capture_output=True)
                if build.returncode:
                    diagnostic = build.stderr.decode()
                    if mode == "ownership" and (
                        (not flags and not pragma and initial != INITIAL[2] and "inlined into a loop" in diagnostic)
                        or (flags == "-N -l" and scan == INDEX and "requires unsupported function runtime.panicBounds" in diagnostic)
                    ):
                        counts["rejected"] += 1
                        continue
                    raise RuntimeError((case, flags, diagnostic))
                trace = subprocess.run([work / "app"], check=True, capture_output=True).stderr
                if len(trace.splitlines()) != 40:
                    raise ValueError((case, flags, trace))
                if mode == "ordinary":
                    expected = trace
                elif trace != expected:
                    raise ValueError((case, flags, "capacity or contents differ", expected, trace))
                else:
                    counts["matched"] += 1
        return counts


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("release", type=Path, help="official Go 1.27.5 go binary")
    parser.add_argument("fork", type=Path, help="ownership fork go binary")
    parser.add_argument("--jobs", type=int, default=2)
    args = parser.parse_args()
    cases = itertools.product(("byte", "uint16", "uint32", "uint64"), INITIAL, APPENDS, SCANS, ("", "//go:noinline\n"))
    with tempfile.TemporaryDirectory() as tmp, ThreadPoolExecutor(args.jobs) as pool:
        totals = Counter()
        for counts in pool.map(lambda case: compare(Path(tmp), args.release.resolve(), args.fork.resolve(), case), cases):
            totals.update(counts)
        print(f"{totals['matched']} matching builds of 40 inputs each, {totals['rejected']} expected rejections")


if __name__ == "__main__":
    main()
