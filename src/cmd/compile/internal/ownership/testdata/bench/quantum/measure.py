# Copyright 2026 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

"""Measure inter-tick latency and independent worker throughput on Linux."""

import json
import math
import os
from pathlib import Path
import random
import statistics
import subprocess
import sys
import tempfile
import time

MODES = {
    "stock": [],
    "ordinary": [],
    "ownership": ["-ownership"],
    "debug": ["-ownership", "-gcflags=all=-N -l"],
}


def sample(binary, procs):
    env = dict(os.environ, GOMAXPROCS=str(procs))
    with subprocess.Popen([binary, "--sample"], env=env, stdin=subprocess.PIPE,
                          stdout=subprocess.DEVNULL, stderr=subprocess.PIPE) as proc:
        def expect(marker):
            line = proc.stderr.readline()
            if line != marker:
                raise RuntimeError(f"{binary}: expected {marker!r}, got {line!r}")

        expect(b"ready\n")
        times = [time.perf_counter_ns()]
        proc.stdin.write(b"1")
        proc.stdin.flush()
        rss = []
        status_file = Path(f"/proc/{proc.pid}/status")
        for _ in range(16):
            expect(b"tick\n")
            times.append(time.perf_counter_ns())
            try:
                status = status_file.read_text()
            except (FileNotFoundError, ProcessLookupError):
                continue
            for line in status.splitlines():
                if line.startswith("VmRSS:"):
                    rss.append(int(line.split()[1]))
        if proc.stderr.read() != b"pass\n":
            raise RuntimeError(f"{binary}: incorrect result")
        _, status, usage = os.wait4(proc.pid, 0)
        proc.returncode = os.waitstatus_to_exitcode(status)
        if proc.returncode:
            raise RuntimeError(f"{binary}: exit {proc.returncode}")
        elapsed = (time.perf_counter_ns() - times[0]) / 1e6
        return {
            "ms": elapsed,
            "cpu_ms": (usage.ru_utime + usage.ru_stime) * 1000,
            "iterations_s": 4 * (1 << 26) * 1000 / elapsed,
            "vmrss": max(rss),
            "interval_ms": [(b - a) / 1e6 for a, b in zip(times, times[1:])],
        }


def run(directory):
    for mode, flags in MODES.items():
        env = dict(os.environ, CGO_ENABLED="0", GOWORK="off", GOFLAGS="-buildvcs=false",
                   GOTOOLCHAIN="local")
        if mode == "stock":
            env["GOROOT"] = env["STOCK"]
        go = Path(env["GOROOT"]) / "bin" / "go"
        subprocess.run([go, "build", *flags, "-o", directory / mode, "."],
                       cwd=Path(__file__).resolve().parent, env=env, check=True)

    rng = random.Random(581)
    for procs in (1, 4):
        results = {mode: [] for mode in MODES}
        for trial in range(-1, 13):
            for mode in rng.sample(list(MODES), len(MODES)):
                row = sample(directory / mode, procs)
                if trial >= 0:
                    results[mode].append(row)
                    print(json.dumps(dict(profile=mode, procs=procs, trial=trial, **row)))
        for mode, rows in results.items():
            medians = {k: round(statistics.median(r[k] for r in rows), 3)
                       for k in ("ms", "cpu_ms", "iterations_s", "vmrss")}
            delays = sorted(t for row in rows for t in row["interval_ms"])
            percentiles = {q: round(delays[math.ceil(q * len(delays) / 100) - 1], 3)
                           for q in (50, 95, 99)}
            print(procs, mode, medians, percentiles, file=sys.stderr)


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as tmp:
        run(Path(tmp))
