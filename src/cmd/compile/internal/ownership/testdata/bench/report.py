# Copyright 2026 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

"""Check and compare ownership benchmark reports from a single toolchain build."""

import argparse
import json
from math import isfinite
from pathlib import Path
from statistics import median

import steady


def require(condition, message):
    if not condition:
        raise ValueError(message)


def changes(cases, metric, before="ordinary", after="ownership"):
    """Keep the per-workload deltas. One fast case must not hide a regression."""
    result = {}
    for name, modes in cases.items():
        a, b = modes[before][metric], modes[after][metric]
        require(all(v is not None and isfinite(v) and v > 0 for v in (a, b)),
                f"{name}: invalid {metric}")
        result[name] = 100 * (b / a - 1)
    return result


def compare_objects(report):
    """The matched compilers use separate builds from the distribution tools."""
    require(report["sampler_cpu"] not in report["affinity"] and len(report["affinity"]) == 1,
            "compiler and sampler must use different CPUs")
    samples = report["samples"]
    require(samples >= 2 and samples % 2 == 0, "missing compiler pairs")
    cases = {}
    for name, pair in report["cases"].items():
        require(pair["fork"]["sha256"] == pair["stock"]["sha256"],
                f"{name}: different ordinary objects")
        cases[name] = {}
        for mode, raw in pair.items():
            summary = {}
            for key, fields in [
                ("wall_and_cpu_seconds", ("wall", "cpu")),
                ("rss_anonymous_other_kib", ("rss", "anonymous", "other")),
            ]:
                rows = raw[key]
                valid = [r for r in rows if r is not None and None not in r]
                require(len(rows) == samples and len(valid) > samples // 2 and
                        all(len(r) == len(fields) for r in valid),
                        f"{name}: insufficient paired {key} observations for {mode}")
                summary.update(zip(fields, map(median, zip(*valid))))
            cases[name][mode] = summary
    require(cases, "no ordinary object comparisons")
    return cases


def check_batches(report, cpus):
    require(len(report["affinity"]) == cpus and report["environment"]["GOMAXPROCS"] == str(cpus),
            "unexpected processor count")
    for key, value in [("warmup", steady.WARMUP), ("batches", steady.BATCHES),
                       ("runs", steady.RUNS), ("budget_kib", steady.BUDGET_KIB)]:
        require(report[key] == value, f"incompatible {key}")
    expected = {f"{name}-{width}": (count, width)
                for name, (count, widths) in steady.CASES.items() for width in widths}
    require(report["cases"].keys() == expected.keys(), "different steady workloads")
    results = {}
    for name, case in report["cases"].items():
        require((case["operations"], case["width"]) == expected[name], f"{name}: workload changed")
        for group in ("memory", "timing"):
            hashes = case["sha256"][group]
            require(hashes["ordinary"] == hashes["stock"], f"{name}: {group} binary mismatch")
        for mode in ("stock", "ordinary", "ownership"):
            data = case["results"][mode]
            timings, rss = data["timings"], data["resident_kib"]
            require(len(timings) == len(rss) == steady.RUNS and
                    all(len(row["batch_ns"]) == steady.BATCHES for row in timings) and
                    all(len(row) == steady.BATCHES for row in rss),
                    f"{name}: incomplete batches for {mode}")
            require(steady.summarize(timings, rss, case["operations"]) == data,
                    f"{name}: batch summary differs from raw samples for {mode}")
            results.setdefault(f"{name}/{cpus}", {})[mode] = dict(data, **data["batch_ms"])
    return results


def compare(read):
    paired = read("ordinary")
    objects = compare_objects(paired)
    processes = {}
    warm, parallel = read("steady-1"), read("steady-4")
    batches = check_batches(warm, 1)
    batches.update(check_batches(parallel, 4))
    for group in ("host", "cpu", "fork", "stock"):
        require(warm[group] == parallel[group], f"mixed {group} in steady runs")
    require(dict(warm["environment"], GOMAXPROCS="4") == parallel["environment"],
            "different steady build settings")
    for key in ("GOAMD64", "GOMAXPROCS"):
        require(warm["environment"][key] == paired[key], f"mixed {key} for matched compilers")
    for name in objects:
        report = read(name)
        for group in ("host", "cpu", "environment", "affinity"):
            require(report[group] == warm[group], f"{name}: mixed {group}")
        require(report["sampler_cpu"] not in report["affinity"], f"{name}: shared sampler CPU")
        for mode, key in [("ordinary", "fork"), ("ownership", "fork"), ("stock", "stock")]:
            tools = report["tool_sha256"][mode]
            require(tools["compile"] == warm[key]["compiler_sha256"] and
                    tools["link"] == warm[key]["linker_sha256"], f"{name}: mixed toolchains")
        case = report[name]
        require(case["ordinary"]["executable_sha256"] == case["stock"]["executable_sha256"],
                f"{name}: ordinary binary mismatch")
        require(all(2 * data["rss_observed_runs"] > report["rss_runs_per_mode"]
                    for data in case.values()), f"{name}: insufficient process RSS observations")
        processes[name] = case
    return objects, processes, batches


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("prefix", type=Path, help="result prefix, e.g. results/linux-amd64-v103")
    args = parser.parse_args()

    def read(name):
        return json.loads(Path(f"{args.prefix}-{name}.json").read_text())

    try:
        objects, processes, batches = compare(read)
        for heading, cases, before, after, metrics in [
            ("Matched ordinary compiler vs stock", objects, "stock", "fork", ("wall", "cpu", "rss")),
            ("Ownership vs ordinary per process", processes, "ordinary", "ownership",
             ("process_ms_median", "process_ms_p99", "cpu_seconds_median", "maxrss_kib_median",
              "compiler_ms_median", "linker_ms_median", "executable_bytes")),
            ("Ownership vs ordinary per batch", batches, "ordinary", "ownership",
             ("operations_per_second", "process_cpu_ns_per_operation", "p50", "p95", "p99",
              "resident_kib_median")),
        ]:
            print(heading)
            for metric in metrics:
                delta = changes(cases, metric, before, after)
                higher = metric == "operations_per_second"
                worse = [n for n, d in delta.items() if (d < 0 if higher else d > 0)]
                print(f"  {metric}: median change {median(delta.values()):+.2f}%, "
                      f"worse in {len(worse)}/{len(delta)}", *worse)
        for mode in ("ordinary", "stock", "ownership"):
            over = [n for n, c in batches.items() if not c[mode]["within_budget"]]
            print(f"{mode} over growth budget ({len(over)}/{len(batches)})", *over)
    except (OSError, KeyError, TypeError, ValueError) as err:
        parser.error(str(err))


if __name__ == "__main__":
    main()
