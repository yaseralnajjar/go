# Copyright 2026 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

"""Pair ordinary compiles with identical inputs, imports and tool build flags."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import time

from measure import run_once, sample_peak


def mapping_sample(text, compiler):
    """Return file-backed KiB in text, writable and read-only mappings."""
    pages = [0, 0, 0]
    kind = rss = None
    for line in text.splitlines():
        fields = line.split(maxsplit=5)
        if not fields:
            continue
        if "-" in fields[0]:
            if kind is not None:
                return None  # incomplete sample
            if len(fields) == 6 and fields[5] == compiler:
                perms = fields[1]
                kind = 0 if "x" in perms else 1 if "w" in perms else 2
        elif kind is not None:
            if fields[0] == "Rss:":
                rss = int(fields[1])
            elif fields[0] == "Anonymous:":
                anon = int(fields[1])
                if rss is None or anon > rss:
                    return None
                pages[kind] += rss - anon
                kind = rss = None
    if kind is None and any(pages):
        return pages


def mapped_pages(pid, compiler):
    """Count resident compiler pages by mapping, excluding private copies."""
    path = Path(f"/proc/{pid}/smaps")
    peak = None
    while True:
        try:
            text = path.read_text()
        except (FileNotFoundError, ProcessLookupError, PermissionError):
            break
        if not text:
            break
        pages = mapping_sample(text, compiler)
        if pages is not None and (peak is None or sum(pages) > sum(peak)):
            peak = pages
        time.sleep(0.0001)
    return peak


def mappings(command, cpu):
    # smaps is more expensive than smaps_rollup. Measure the tool's
    # own mappings separately from both peak RSS and elapsed time.
    pid = os.posix_spawn(command[0], command, os.environ)
    try:
        pages = sample_peak(pid, cpu, lambda child: mapped_pages(child, command[0]))
    finally:
        _, status = os.waitpid(pid, 0)
    if status:
        raise RuntimeError(f"{command[0]} failed: {os.waitstatus_to_exitcode(status)}")
    return pages


def compare(go, tools, source, samples, cpu):
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        config, out = root / "imports", root / "main.o"
        template = "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}"
        config.write_bytes(subprocess.check_output(
            [go, "list", "-trimpath", "-deps", "-export", "-f", template, source],
            cwd=source.parent))
        flags = ["-importcfg", str(config), "-complete", "-p", "main", "-o", str(out), str(source)]
        results = {}
        for mode, tool in tools.items():
            subprocess.run([tool, *flags], check=True)
            results[mode] = {"sha256": hashlib.sha256(out.read_bytes()).hexdigest()}
        if results["fork"]["sha256"] != results["stock"]["sha256"]:
            raise RuntimeError(f"different ordinary objects for {source}")
        probes = {
            "wall_and_cpu_seconds": run_once,
            "rss_anonymous_other_kib": lambda cmd: run_once(
                cmd, sample=True, sampler_cpu=cpu, breakdown=True),
            "tool_text_writable_readonly_kib": lambda cmd: mappings(cmd, cpu),
        }
        pair = tuple(tools)
        for metric, probe in probes.items():
            for mode in pair:
                results[mode][metric] = []
            for i in range(samples):
                for mode in pair if i % 2 == 0 else reversed(pair):
                    results[mode][metric].append(probe([tools[mode], *flags]))
            for mode in pair:
                seen = sum(row is not None and None not in row for row in results[mode][metric])
                if seen <= samples // 2:
                    raise RuntimeError(f"insufficient {metric} samples for {mode}")
    return results


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("go", type=Path)
    parser.add_argument("stock", type=Path)
    parser.add_argument("fork", type=Path)
    parser.add_argument("sources", nargs="+", type=Path)
    parser.add_argument("--samples", type=int, default=48)
    parser.add_argument("--sampler-cpu", type=int, required=True)
    args = parser.parse_args()
    affinity = sorted(os.sched_getaffinity(0))
    if len(affinity) != 1 or args.sampler_cpu in affinity:
        parser.error("pin the compiler to one CPU and use another for the sampler")
    if args.samples < 2 or args.samples % 2:
        parser.error("use a positive even number of samples")
    tools = {"stock": str(args.stock.resolve()), "fork": str(args.fork.resolve())}
    report = {
        "affinity": affinity, "sampler_cpu": args.sampler_cpu, "samples": args.samples,
        "GOMAXPROCS": os.environ.get("GOMAXPROCS"), "GOAMD64": os.environ.get("GOAMD64"),
        "tool_sha256": {name: hashlib.sha256(Path(path).read_bytes()).hexdigest()
                        for name, path in tools.items()},
        "cases": {},
    }
    for source in args.sources:
        key = source.parent.name
        if key in report["cases"]:
            parser.error(f"duplicate case {key}")
        report["cases"][key] = compare(
            args.go.resolve(), tools, source.resolve(), args.samples, args.sampler_cpu)
    print(json.dumps(report, indent=2))


if __name__ == "__main__":
    main()
