#!/usr/bin/env python3
# Copyright 2026 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

"""Compare time, CPU and resident memory of ordinary and checked slice returns on Linux."""

import argparse
import array
import fcntl
import itertools
import json
import math
import os
from pathlib import Path
import platform
import random
from statistics import median
import subprocess
import tempfile
import termios
import time


def timed(command):
    # Blocking wait4 gives per-child CPU time without polling the scheduler.
    args = list(map(str, command))
    start = time.perf_counter_ns()
    actions = [(os.POSIX_SPAWN_OPEN, 2, os.devnull, os.O_WRONLY, 0)]
    pid = os.posix_spawn(args[0], args, os.environ, file_actions=actions)
    _, status, usage = os.wait4(pid, 0)
    if os.waitstatus_to_exitcode(status):
        raise RuntimeError(f"{args[0]} failed with wait status {status}")
    return (time.perf_counter_ns() - start) / 1e6, (usage.ru_utime + usage.ru_stime) * 1000


def resident_at_print(app):
    # Block the final write on a full pipe, after the last release. smaps_rollup
    # accounts for the child's resident pages even for sub-millisecond runs.
    r, w = os.pipe()
    with os.fdopen(r, "rb", buffering=0) as reader, os.fdopen(w, "wb", buffering=0) as writer:
        size = fcntl.fcntl(w, fcntl.F_SETPIPE_SZ, os.sysconf("SC_PAGESIZE"))
        marker = b"ready\n"
        filler = size - len(marker)
        if writer.write(bytes(filler)) != filler:
            raise RuntimeError("could not fill output pipe")
        with subprocess.Popen([app], stderr=writer) as child:
            writer.close()
            try:
                proc = Path("/proc") / str(child.pid)
                deadline = time.monotonic() + 5
                pending = array.array("i", [0])
                while True:
                    fcntl.ioctl(r, termios.FIONREAD, pending, True)
                    if pending[0] == size:
                        break
                    if child.poll() is not None or time.monotonic() >= deadline:
                        raise RuntimeError("benchmark did not reach its final write")
                    time.sleep(.0005)
                fields = (proc / "smaps_rollup").read_text().splitlines()
                rss = next(int(line.split()[1]) for line in fields if line.startswith("Rss:"))
                if reader.read(size) != bytes(filler) + marker:
                    raise RuntimeError("incorrect measurement marker")
                if child.wait(timeout=5) or reader.read() != b"ok\n":
                    raise RuntimeError("incorrect benchmark result")
            finally:
                if child.poll() is None:
                    child.kill()
    return rss


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("go", type=lambda p: Path(p).resolve())
    parser.add_argument("--samples", type=int, default=31)
    parser.add_argument("--calls", type=int, default=10000, help="calls per process, paired with a zero-call control")
    parser.add_argument("--workload", choices=("fixedslice", "mixed", "separate"), default="fixedslice")
    parser.add_argument("--debug", action="store_true", help="disable inlining and optimization in both compilers")
    parser.add_argument("--owners", type=int, help="simultaneous owners for the mixed workload")
    parser.add_argument("--seed", type=int, default=213)
    args = parser.parse_args()
    if args.samples < 2:
        parser.error("--samples must be at least 2")
    if args.calls <= 0:
        parser.error("--calls must be positive")
    compiler = Path(subprocess.check_output([args.go, "env", "GOTOOLDIR"], text=True).strip()) / "compile"
    fixture = "fixedslice" if args.workload == "fixedslice" else "mixedframe"
    template = (Path(__file__).parent / fixture / "main.go").read_text()
    if args.workload == "separate":
        if template.count("total += mixed(byte(i))") != 1:
            raise ValueError("missing mixed owner control")
        template = template.replace("total += mixed(byte(i))", "total += separate(byte(i))")
    if args.owners is not None:
        if args.workload != "mixed" or args.owners < 2:
            parser.error("--owners requires --workload mixed and at least two owners")
        marker = "return int(p[capacity-1]) + cap(s)"
        expected = "expected += capacity + int(byte(i))"
        if template.count(marker) != 1 or template.count(expected) != 1:
            raise ValueError("missing mixed result")
        extra = range(args.owners - 2)
        setup = "".join(f"q{i} := pointer(); q{i}[capacity-1] = v\n\t" for i in extra)
        reads = "".join(f" + int(q{i}[capacity-1])" for i in extra)
        template = template.replace(marker, setup + marker + reads)
        template = template.replace(expected, f"expected += capacity + {args.owners-1}*int(byte(i))")
    for marker in ("const calls = 10000", "const capacity = 184", "func factory()", 'println("ok")'):
        if template.count(marker) != 1:
            raise ValueError(f"missing benchmark control {marker!r}")
    configs = list(itertools.product((184, 4097), (False, True), (0, args.calls), ("ordinary", "ownership")))
    rng = random.Random(args.seed)
    measurements = []
    deltas = []
    with tempfile.TemporaryDirectory() as tmp:
        runs = {}
        for index, key in enumerate(configs):
            capacity, noinline, calls, mode = key
            root = Path(tmp) / str(index)
            root.mkdir()
            source = root / "main.go"
            text = template.replace('println("ok")', 'println("ready"); println("ok")')
            text = text.replace("const calls = 10000", f"const calls = {calls}")
            text = text.replace("const capacity = 184", f"const capacity = {capacity}")
            if noinline:
                text = text.replace("func factory()", "//go:noinline\nfunc factory()")
                if args.workload != "fixedslice":
                    text = text.replace("func pointer()", "//go:noinline\nfunc pointer()")
            source.write_text(text)
            flags = ["-ownership"] if mode == "ownership" else []
            app = root / "app"
            compile_cmd = [compiler, "-complete", "-p", "main", *flags, "-o", root / "main.o", source]
            build_flags = list(flags)
            if args.debug:
                compile_cmd[1:1] = ["-N", "-l"]
                build_flags.append("-gcflags=all=-N -l")
            subprocess.run([args.go, "build", *build_flags, "-o", app, source], check=True)
            if subprocess.check_output([app], stderr=subprocess.STDOUT) != b"ready\nok\n":
                raise RuntimeError(f"{key} produced an incorrect sum")
            timed(compile_cmd)
            timed([app])
            runs[key] = (app, compile_cmd, [])
        for _ in range(args.samples):
            rng.shuffle(configs)
            for key in configs:
                app, compile_cmd, samples = runs[key]
                comp, _ = timed(compile_cmd)
                wall, cpu = timed([app])
                samples.append((comp, wall, cpu))
        for (capacity, noinline, calls, mode), (app, _, samples) in runs.items():
            comp, wall, cpu = zip(*samples)
            memory = [resident_at_print(app) for _ in range(5)]
            measurements.append(dict(
                capacity=capacity, noinline_factory=noinline, calls=calls, mode=mode,
                compiler_ms_median=median(comp), process_ms_median=median(wall),
                process_ms_p95=sorted(wall)[math.ceil(.95 * len(wall)) - 1], cpu_ms_median=median(cpu),
                operations_per_second_median=1000 * calls / median(wall),
                cpu_percent_over_all_runs=100 * sum(cpu) / sum(wall),
                completion_rss_kib=memory, executable_bytes=app.stat().st_size,
                samples_compile_wall_cpu_ms=samples,
            ))
            if calls:
                control = runs[capacity, noinline, 0, mode][2]
                deltas.append(dict(
                    capacity=capacity, noinline_factory=noinline, mode=mode,
                    wall_ns_per_call=median((a[1] - b[1]) * 1e6 / calls for a, b in zip(samples, control)),
                    cpu_ns_per_call=median((a[2] - b[2]) * 1e6 / calls for a, b in zip(samples, control)),
                ))
    report = dict(
        toolchain=subprocess.check_output([args.go, "version"], text=True).strip(),
        host=platform.platform(), samples=args.samples, calls=args.calls, seed=args.seed, workload=args.workload, debug=args.debug,
        cpu_affinity=sorted(os.sched_getaffinity(0)),
        environment={k: os.environ.get(k) for k in ("GOMAXPROCS", "GOAMD64", "GOFLAGS", "GOGC", "GOMEMLIMIT")},
        measurements=measurements, paired_median_minus_zero_call_control=deltas,
    )
    if args.owners is not None:
        report["owners"] = args.owners
    print(json.dumps(report, indent=2))


if __name__ == "__main__":
    main()
