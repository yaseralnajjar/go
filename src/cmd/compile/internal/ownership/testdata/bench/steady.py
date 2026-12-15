# Copyright 2026 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

"""Measure batches in one process. Requires Linux with 4 KiB pages."""

import argparse
import fcntl
import hashlib
import json
import math
import os
from pathlib import Path
import platform
import resource
import select
import shutil
from statistics import linear_regression, median
import subprocess
import tempfile
import time

from measure import run_order


WARMUP = 4
BATCHES = 24
RUNS = 12
PAGE = 4096
# Allow at most one page of fitted growth across the entire measured window.
BUDGET_KIB = PAGE // 1024
# Name, operations per batch and working set sizes or group widths.
CASES = {"replace": (1_000_000, (1,)), "churn": (131072, (256, 4096)),
         "workers": (8192, (8, 128))}


def upper_median(values):
    """One-sided 95% sign bound, treating each process as one replicate."""
    n = len(values)
    for k in range(1, n + 1):
        tail = sum(math.comb(n, i) for i in range(k, n + 1))
        if 20 * tail <= 2**n:
            return sorted(values)[k - 1]
    raise ValueError("too few runs for a finite bound")


def growth(samples):
    # Estimate total growth in KiB over the window. Include all post-warmup
    # observations so a step between the endpoints affects the estimate.
    return linear_regression(range(len(samples)), samples).slope * (len(samples) - 1)


def rss(pid):
    # A missing second marker can leave just the first page in the
    # pipe after exit. The kernel may already have discarded the mm.
    try:
        data = Path(f"/proc/{pid}/smaps_rollup").read_text()
    except (ProcessLookupError, FileNotFoundError) as err:
        raise RuntimeError("process disappeared at RSS checkpoint") from err
    for line in data.splitlines():
        if line.startswith("Rss:"):
            _, value, unit = line.split()
            if unit == "kB":
                return int(value)
    raise RuntimeError("missing resident size")


def receive(pipe, expected, observe=None):
    if not select.select([pipe], [], [], 30)[0]:
        raise TimeoutError("no progress for 30 seconds")
    value = observe() if observe else None
    if os.read(pipe.fileno(), len(expected) + 1) != expected:
        raise RuntimeError("missing, late or unexpected checkpoint")
    return value


def child_cpu():
    usage = resource.getrusage(resource.RUSAGE_CHILDREN)
    return usage.ru_utime + usage.ru_stime


def run(app, sample):
    # No other children run between these two process CPU readings.
    before = child_cpu()
    p = subprocess.Popen([app], stderr=subprocess.PIPE, stdout=subprocess.DEVNULL,
                         pipesize=PAGE)
    try:
        if fcntl.fcntl(p.stderr, fcntl.F_GETPIPE_SZ) != PAGE:
            raise RuntimeError("sampling requires a one-page pipe")
        marker = b"." * PAGE
        ready = b"+" * PAGE
        points = []
        for _ in range(WARMUP + BATCHES):
            if sample:
                # Two atomic writes fill a one-page pipe twice. The program
                # cannot start the next batch until we consume the first page.
                points.append(receive(p.stderr, marker, lambda: rss(p.pid)))
                receive(p.stderr, ready)
            else:
                # One atomic write fills the pipe. Even when the reader
                # loses a timeslice two batch boundaries cannot coalesce.
                points.append(receive(p.stderr, marker, time.perf_counter_ns))
        receive(p.stderr, b"")
        if p.wait(timeout=5):
            raise RuntimeError(f"{app} exited with status {p.returncode}")
    finally:
        if p.poll() is None:
            p.kill()
            p.wait()
        p.stderr.close()
    if sample:
        return points[WARMUP:]
    return {"cpu_ns": round((child_cpu() - before) * 1e9),
            "batch_ns": [points[i] - points[i - 1] for i in range(WARMUP, len(points))]}


def summarize(timings, samples, operations):
    intervals = sorted(t for run in timings for t in run["batch_ns"])
    walls = [sum(run["batch_ns"]) for run in timings]
    cpu = [run["cpu_ns"] for run in timings]
    fitted = [growth(s) for s in samples]
    upper = upper_median(fitted)
    return {
        "operations_per_second": round(operations * BATCHES * 1e9 / median(walls)),
        "batch_ms": {f"p{p}": intervals[math.ceil(len(intervals) * p / 100) - 1] / 1e6
                     for p in (50, 95, 99)},
        "process_cpu_ns_per_operation": median(cpu) / ((BATCHES + WARMUP) * operations),
        "resident_kib_median": median(median(values) for values in samples),
        "growth_kib_median": median(fitted),
        "growth_kib_upper95": upper,
        "within_budget": upper <= BUDGET_KIB,
        "timings": timings,
        "resident_kib": samples,
    }


def build(directory, tools, operations, width, sample):
    marker = 'print("' + "." * PAGE + '")'
    if sample:
        marker += '\nprint("' + "+" * PAGE + '")'
    (directory / "config.go").write_text(f"""package main

const (
    operations = {operations}
    width = {width}
    batches = {WARMUP + BATCHES}
)

func checkpoint() {{
    {marker}
}}
""")
    apps = {}
    for mode, (go, flags) in tools.items():
        app = directory / mode
        args = [go, "build", "-trimpath", "-ldflags=-buildid=", *flags]
        subprocess.run([*args, "-o", app, "config.go", "work.go"], cwd=directory, check=True)
        apps[mode] = app
    if apps["ordinary"].read_bytes() != apps["stock"].read_bytes():
        raise RuntimeError("ordinary binary differs from stock Go")
    return apps


def measure(directory, tools, operations, width):
    records = {}
    hashes = {}
    for sample in (False, True):
        apps = build(directory, tools, operations, width, sample)
        label = "memory" if sample else "timing"
        hashes[label] = {mode: hashlib.sha256(app.read_bytes()).hexdigest()
                         for mode, app in apps.items()}
        data = {mode: [] for mode in apps}
        for i in range(RUNS):
            for mode in run_order(apps, i):
                data[mode].append(run(apps[mode], sample))
        records[label] = data
    return {"operations": operations, "width": width, "sha256": hashes,
            "results": {mode: summarize(records["timing"][mode], records["memory"][mode],
                                        operations) for mode in apps}}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("go", type=Path)
    parser.add_argument("stock", type=Path)
    parser.add_argument("--workload", choices=CASES)
    parser.add_argument("--baseline-ownership-go", type=Path,
                        help="include a previous ownership toolchain in the same runs")
    args = parser.parse_args()
    if os.sysconf("SC_PAGE_SIZE") != PAGE:
        parser.error("the checkpoint protocol requires 4 KiB pages")
    os.environ.pop("GOROOT", None)
    os.environ["GOTOOLCHAIN"] = "local"
    report = {"warmup": WARMUP, "batches": BATCHES, "runs": RUNS, "budget_kib": BUDGET_KIB,
              "host": platform.platform(), "affinity": sorted(os.sched_getaffinity(0)),
              "cpu": next(line.split(":", 1)[1].strip() for line in
                          Path("/proc/cpuinfo").read_text().splitlines()
                          if line.startswith("model name")),
              "environment": {key: os.environ.get(key) for key in
                              ("GOGC", "GOMEMLIMIT", "GOMAXPROCS", "GOAMD64", "GOFLAGS")},
              "cases": {}}
    toolchains = {"fork": args.go.resolve(), "stock": args.stock.resolve()}
    tools = {"ordinary": (toolchains["fork"], []), "stock": (toolchains["stock"], []),
             "ownership": (toolchains["fork"], ["-ownership"])}
    if args.baseline_ownership_go:
        toolchains["baseline"] = args.baseline_ownership_go.resolve()
        tools["baseline_ownership"] = (toolchains["baseline"], ["-ownership"])
    for name, go in toolchains.items():
        tool = Path(subprocess.check_output([go, "env", "GOTOOLDIR"], text=True).strip())
        report[name] = {"version": subprocess.check_output([go, "version"], text=True).strip(),
                        "compiler_sha256": hashlib.sha256((tool / "compile").read_bytes()).hexdigest(),
                        "linker_sha256": hashlib.sha256((tool / "link").read_bytes()).hexdigest()}
    with tempfile.TemporaryDirectory() as tmp:
        directory = Path(tmp)
        for name, (operations, widths) in CASES.items():
            if args.workload and args.workload != name:
                continue
            shutil.copyfile(Path(__file__).parent / "steady" / f"{name}.go", directory / "work.go")
            for width in widths:
                report["cases"][f"{name}-{width}"] = measure(
                    directory, tools, operations, width)
    print(json.dumps(report, indent=2))


if __name__ == "__main__":
    main()
