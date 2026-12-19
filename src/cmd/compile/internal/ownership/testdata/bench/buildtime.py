# Copyright 2026 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

"""Compare whole-program go build with an empty and a populated Go cache."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import platform
from statistics import median
import subprocess
import tempfile
import time

from measure import check_output, run_order
from steady import child_cpu


def build(go, ownership, source, output, env):
    cmd = [go, "build", "-trimpath", "-ldflags=-buildid=", "-o", output]
    if ownership:
        cmd.append("-ownership")
    # Include the driver and all children it waits for. No validation or
    # accounting subprocess runs inside this interval.
    before = child_cpu()
    start = time.perf_counter_ns()
    subprocess.run([*cmd, source], env=env, check=True, timeout=300)
    wall = time.perf_counter_ns() - start
    cpu = round((child_cpu() - before) * 1e9)
    return {"wall_ns": wall, "cpu_ns": cpu}


def pair(go, ownership, source, env):
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        cache = root / "cache"
        cache.mkdir()
        env = dict(env, GOCACHE=str(cache))
        # A different destination forces the warm run to produce an
        # executable, even when the previous file is up to date.
        cold = build(go, ownership, source, root / "first", env)
        warm = build(go, ownership, source, root / "second", env)
        first = (root / "first").read_bytes()
        if first != (root / "second").read_bytes():
            raise RuntimeError("cold and warm builds produced different binaries")
        check_output(root / "first", source)
        size = sum(p.stat().st_size for p in cache.rglob("*") if p.is_file())
        if size == 0:
            raise RuntimeError("the private Go cache was not populated")
        return hashlib.sha256(first).hexdigest(), {"cold": cold, "warm": warm, "cache_bytes": size}


def summarize(runs):
    summary = {"cache_bytes_median": median(r["cache_bytes"] for r in runs)}
    for phase in ("cold", "warm"):
        wall = [r[phase]["wall_ns"] for r in runs]
        cpu = [r[phase]["cpu_ns"] for r in runs]
        summary[phase] = {"wall_ms_median": median(wall) / 1e6,
                          "cpu_ms_median": median(cpu) / 1e6,
                          "cpu_percent": round(100 * sum(cpu) / sum(wall), 1)}
    return summary


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("go", type=Path)
    parser.add_argument("stock", type=Path)
    args = parser.parse_args()
    env = dict(os.environ, GOENV="off", GOWORK="off", GOTOOLCHAIN="local",
               GOFLAGS="-buildvcs=false", GOAMD64="v1", CGO_ENABLED="0", GOPROXY="off")
    env.pop("GOROOT", None)
    env.pop("GOCACHEPROG", None)
    source = Path(__file__).resolve().parent / "copybuffer" / "main.go"
    tools = {"ordinary": args.go.resolve(), "stock": args.stock.resolve(),
             "ownership": args.go.resolve()}
    report = {"host": platform.platform(), "affinity": sorted(os.sched_getaffinity(0)),
              "gomaxprocs": env.get("GOMAXPROCS"), "source": "copybuffer",
              "source_sha256": hashlib.sha256(source.read_bytes()).hexdigest(),
              "versions": {}, "sha256": {}, "order": [], "runs": {m: [] for m in tools}}
    for mode, go in tools.items():
        report["versions"][mode] = subprocess.check_output([go, "version"], env=env, text=True).strip()
    for i in range(6):
        order = run_order(tools, i)
        report["order"].append(order)
        for mode in order:
            digest, sample = pair(tools[mode], mode == "ownership", source, env)
            if report["sha256"].setdefault(mode, digest) != digest:
                raise RuntimeError(f"nonreproducible build for {mode}")
            report["runs"][mode].append(sample)
        if report["sha256"]["ordinary"] != report["sha256"]["stock"]:
            raise RuntimeError("ordinary executable differs from stock Go")
    report["summary"] = {m: summarize(v) for m, v in report["runs"].items()}
    print(json.dumps(report, indent=2))


if __name__ == "__main__":
    main()
