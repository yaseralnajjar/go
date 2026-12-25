# Copyright 2026 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

"""Compare the same native workloads with and without ownership on Linux."""

import argparse
from functools import partial
import hashlib
import json
import math
import os
from pathlib import Path
import platform
import shutil
from statistics import median
import subprocess
import tempfile
import time

RSS_RUNS = 24


# Compiler-only comparisons also use execute to collect all three metrics.
def execute(argv):
    elapsed, cpu = run_once(argv)
    peak = run_once(argv, sample=True)
    if peak is None:
        raise RuntimeError(f"could not sample compiler RSS for {argv[0]}")
    return elapsed, peak, cpu


def run_once(argv, *, sample=False, sampler_cpu=None, breakdown=False):
    # Never poll the process during a timing run. In particular, polling
    # at a fixed interval quantizes the latency of short-lived binaries.
    args = list(map(str, argv))
    actions = [(os.POSIX_SPAWN_OPEN, 2, os.devnull, os.O_WRONLY, 0)]
    start = time.perf_counter()
    pid = os.posix_spawn(args[0], args, os.environ, file_actions=actions)
    try:
        if sample:
            peak = sample_peak(pid, sampler_cpu, resident_breakdown if breakdown else resident_peak)
    finally:
        _, code, usage = os.wait4(pid, 0)
    elapsed = time.perf_counter() - start
    exit_code = os.waitstatus_to_exitcode(code)
    if exit_code:
        raise RuntimeError(f"{args[0]} failed with status {exit_code}")
    if sample:
        return peak
    return elapsed, usage.ru_utime + usage.ru_stime


def sample_peak(pid, cpu, observe):
    # Inherit the requested workload affinity at spawn. Move only the
    # observer, otherwise a short run may finish before we get a timeslice.
    if cpu is None:
        return observe(pid)
    original = os.sched_getaffinity(0)
    os.sched_setaffinity(0, {cpu})
    try:
        return observe(pid)
    finally:
        os.sched_setaffinity(0, original)


def resident_peak(pid):
    return resident_breakdown(pid)[0]


def resident_breakdown(pid):
    # wait4 can include the Python parent's pre-exec RSS. Read the child's
    # page accounting after exec on a separate run. An exited child cannot
    # have its PID reused before we reap it. A missing sample is not zero.
    path = Path(f"/proc/{pid}/smaps_rollup")
    peak = 0
    anonymous = None
    while True:
        try:
            data = path.read_text()
        except (ProcessLookupError, FileNotFoundError, PermissionError):
            break
        if not data:
            break
        # Keep both counters from the same sample. Anonymous bytes
        # include stacks and allocator pages and are not a live heap size.
        rss = anon = None
        for line in data.splitlines():
            if line.startswith("Rss:"):
                rss = int(line.split()[1])
            elif line.startswith("Anonymous:"):
                anon = int(line.split()[1])
        if rss is None:
            raise RuntimeError(f"no RSS in {path}")
        if rss > peak:
            peak, anonymous = rss, anon
        time.sleep(0.0001)
    if anonymous is None:
        return peak or None, None, None
    if not 0 <= anonymous <= peak:
        raise RuntimeError(f"invalid anonymous RSS in {path}")
    return peak, anonymous, peak - anonymous


def memory_stats(values):
    observed = [value for value in values if value is not None]
    # Avoid reporting a median from only the slowest few launches.
    typical = median(observed) if len(observed) * 2 > len(values) else None
    return typical, len(observed)


def run_order(tools, i):
    order = list(tools)
    if len(order) == 4:
        # Balance positions and ordered pairs of neighboring launches
        # over every four runs (a Williams design).
        return [order[(i + j) % 4] for j in (0, 1, 3, 2)]
    if "stock" in tools:
        # Rotate and reverse to cover all six permutations in each block.
        k = i % 3
        order = order[k:] + order[:k]
    if i % 2:
        order.reverse()
    return order


# Fixture directory and operations per completed run.
# Compatibility programs use a separate module with third-party
# dependencies. Keep the default suite self-contained.
COMPAT_WORKLOADS = {"serialized": 32768}

WORKLOADS = (
    ("meters", 1 << 16),
    ("recordmap", 1 << 17),
    ("guardloop", 1 << 18),
    ("recoverymap", 4096),
    ("recordchan", 1 << 16),
    ("linkinit", 1 << 16),
    ("launchsum", 1 << 20),
    ("treeleaf", 1 << 16),
    ("treepipe", 1 << 15),
    ("stackpause", 64),
    ("quantum", 4 * (1 << 26)),
    ("stackburst", 1024),
    ("prefixinit", 1 << 16),
    ("listborrow", 1 << 18),
    ("launchbatch", 4 << 20),
    ("seedhist", 4 << 20),
    ("pairqueue", 1 << 14),
    ("guardstream", 1 << 15),
    ("loanstream", 1 << 15),
    ("pickslot", 1 << 16),
    ("tablepick", 1 << 14),
    ("deferpipe", 1 << 15),
    ("jumpframe", 1 << 16),
    ("freshselect", 4096),
    ("readerpair", 1 << 16),
    ("formatrows", 1 << 16),
    ("wideframe", 16 * 4),
    ("frozenrange", 1 << 20),
    ("status", 1 << 16),
    ("siblings", 387),
    ("splitwork", 256),
    ("branchworkers", 288),
    ("framehist", 8192),
    ("lendbytes", 32768),
    ("printrows", 1024),
    ("small", 1_000_000),
    ("replace", 1_000_000),
    ("retain", 1_000_000),
    ("retire", 1 << 17),
    ("defergrowth", 1 << 16),
    ("viewgrowth", 1 << 16),
    ("bufferresize", 48 * 137),
    ("loopview", 1 << 16),
    ("stringviews", 4096 * 257),
    ("nestedborrow", 1_000_000),
    ("fieldreturn", 1_000_000),
    ("borrowflow", 1_000_000),
    ("choose", 16_000_001),
    ("atomic", 4 * 1024 * 1024),
    ("typedatomic", 4 * 1024 * 1024),
    ("commit", 1 << 18),
    ("temporaries", 1 << 15),
    ("nestedargs", 1 << 15),
    ("errorflow", 1 << 20),
    ("readloop", 1 << 20),
    ("readfull", 1 << 17),
    ("mixedread", 1 << 17),
    ("interfaceparams", 1 << 20),
    ("sharedread", 1 << 20),
    ("descent", 1 << 20),
    ("deepstack", 128 * 4096),
    ("recordparse", 1 << 15),
    ("recordreplace", 1 << 16),
    ("recordstage", 1 << 18),
    ("sleepresult", 32 * 64),
    ("buildtext", 32 * 4096),
    ("take", 1 << 16),
    ("popchain", 1 << 16),
    ("packetdecode", 1 << 17),
    ("tuple", 1 << 18),
    ("rewrite", 100_000),
    ("scan", 4093 * 32768),
    ("mutex", 4 * 1024 * 1024),
    ("rwmutex", 4 * 65536),
    ("large", 16_384),
    ("mixed", 3 * 4096),
    ("deferred", 1_000_000),
    ("unwind", 1_000_000),
    ("unwindstack", 1 << 16),
    ("divmod", 1 << 20),
    ("blockid", 1 << 18),
    ("packet", 1 << 22),
    ("packetpipe", 1 << 18),
    ("guarded", 1 << 22),
    ("runerange", 2048 * 8192),
    ("bulk", 2 * 8192 * (1 << 15)),
    ("spread", 256 * 65536),
    ("clone", 4096 * 4096),
    ("repeattext", 4 * (1024 * 4096 + 1024 * 1023 // 2)),
    ("partial", 16 * (1 << 12)),
    ("transform", 8192 * 1024),
    ("digits", 0x110000),
    ("casefold", 1 << 18),
    ("encode", 0x110000),
    ("appendrune", 0x110000),
    ("quotetext", 3 * 32768),
    ("appendencoded", 0x110000),
    ("caseconvert", 3 << 16),
    ("maptrim", 1 << 16),
    ("utf8decode", 32 * (1 << 17)),
    ("requestlog", 8192 * 4),
    ("jsonwire", 32768),
    ("jsonstream", 32768),
    ("duration", 32768),
    ("contextdeadline", 32768),
    ("validate", 512 * (1 << 17)),
    ("unwindheap", 100_000),
    ("rangedefer", 90_000),
    ("ordered", 256 * 4096),
    ("append", 512 * 4096),
    ("stackappend", 1024 * 2048),
    ("fieldcall", 1_000_000),
    ("snapshot", 100_000),
    ("varmake", 1 << 15),
    ("freeze", 4096 * 8193),
    ("roundtrip", 4096 * 8193),
    ("trim", 2 << 16),
    ("bytetrim", 3 << 16),
    ("clip", 1 << 20),
    ("cut", 3 << 18),
    ("messages", 100_000),
    ("parallel", 32_000_000),
    ("parallel4", 64_000_000),
    ("inputwork", 64_000_000),
    ("threadbuf", 8 * ((1 << 14) + 1)),
    ("threadrelay", 8 << 14),
    ("receivework", 64_000_000),
    ("waves", 32 << 21),
    ("queues", 1 << 18),
    ("waitgroup", 64_000_000),
    ("slicetasks", 8 << 22),
    ("signal", 1 << 17),
    ("aggregate", 100_000),
    ("recursion", 1_048_576),
    ("stringresult", 100_000),
    ("itoa", 100_000),
    ("join", 100_000),
    ("keycopy", 65_536),
    ("checksum", 8 << 20),
    ("decode", 1 << 22),
    ("search", 8192 * 4096),
    ("byteindex", 8192 * 4096),
    ("byteview", 8192 * 4096),
    ("variadic", 1_000_000),
    ("boolmap", 1_000_000),
    ("intmap", 131_072 + 512),
    ("maprange", 1024 * 2048),
    ("mapcopy", 512 * 2048),
    ("mapequal", 512 * 2048),
    ("maploan", 1 << 21),
    ("mainstack", 1_000_000),
    ("splitgate", 64),
    ("listgrow", 4096),
    ("indexrotate", 65536),
    ("wordrange", 32768),
    ("fieldsplit", 32768),
    ("swapgate", 128),
    ("movebatch", 1 << 17),
    ("recordsend", 16384),
    ("workerchain", 4 * 257),
    ("longjoin", 4096 * 2062),
    ("childworkers", 258),
    ("defermask", 8192 * 65 // 2),
    ("listview", 16384),
    ("guardhex", 4096 * 1024),
    ("hexencode", 4096 * 1024),
    ("partition", 8192 * 4096),
    ("joinrelay", 129),
    ("streamjoin", 16 * 1024),
    ("joinedclose", 129),
    ("widegate", 257),
    ("widejoin", 258),
    ("repeatjoin", 128 * 64),
    ("postjoin", 129 * 64),
    ("taskbatch", 4097),
    ("taskfields", 4097),
    ("taskmatrix", 4097),
    ("batchjoin", 192 * 65536),
    ("helperbatch", 96 * (1 << 20)),
    ("fit", (21 + 22 + 22 + 23) * (1 << 20)),
    ("wideselect", 6 * 16384),
    ("discard", 200_000),
    ("channel", 1_000_000),
    ("broadcast", 3 * 64),
    ("handoff", 200_000),
    ("multiselect", 100_000),
    ("pointerselect", 200_000),
    ("pointerdrain", 200_000),
    ("pointerlist", 65_536),
    ("pointerreplace", 65_536),
    ("pointercycle", 128 * 4096),
    ("subtree", 1_000_000),
    ("floatmap", 1 << 20),
    ("boxed", 1_000_000),
    ("pipeline", 200_000),
    ("stringmap", 1_000_000),
    ("fields", 65536),
    ("jsonvalid", 65536),
    ("entryupdate", 65536),
    ("textsink", 65536),
    ("copyio", 16777216),
    ("copybuffer", 16777216),
    ("discardio", 16777216),
    ("readtext", 4194304),
    ("readbytes", 4194304),
    ("bufferrebind", 2 * 32768),
    ("buffertransfer", 32768),
    ("graphqueue", 16384),
    ("fieldspace", 3 * 32768),
    ("cleanpaths", 4 * 16384),
    ("bufrecords", 2 * 32768),
    ("defaultformat", 1 << 17),
    ("boundfn", 1 << 18),
    ("searchfn", 1 << 18),
    ("reversefn", 1 << 22),
    ("filterfn", 1 << 22),
    ("viewpipe", 1 << 14),
    ("slicepipe", 1 << 15),
    ("workerpipe", 1 << 14),
    ("forwardpipe", 1 << 15),
    ("mixedpoll", 16000),
    ("deadlines", 64 * 64),
    ("deadlinechoice", 1 << 16),
    ("guardpair", 3 << 14),
    ("guardcopy", 12 << 12),
    ("versions", 12 << 12),
    ("publication", 12 << 12),
    ("casupdate", 4 << 17),
    ("responses", 4 << 14),
    ("guardindex", 12 << 12),
    ("shards", 4 * 8 * 1024),
    ("sequence", 16),
    ("guardtuple", 1 << 18),
    ("retarget", 1 << 19),
    ("catalog", 1 << 16),
    ("argtable", 1 << 21),
    ("childexit", 1024),
    ("fdwrite", 1 << 22),
    ("pathvalid", 1 << 17),
    ("filemode", 1 << 16),
    ("packetselect", 1 << 15),
    ("fillworker", 16777216),
    ("recordshift", 1 << 18),
    ("recoverbranch", 1 << 19),
    ("pointermap", 65_536),
    ("chain", 1_048_576),
    ("traverse", 1 << 19),
    ("fanin", 200_000),
    ("ownerfanin", 131_072),
    ("workerheap", 200_000),
    ("pointerhandoff", 200_000),
    ("workerappend", 200_001),
    ("newhandoff", 100_000),
    ("interface", 1_000_000),
    ("closure", 1_000_000),
    ("borrowclosure", 1_000_000),
    ("release", 1_000_000),
    ("returned", 1_000_000),
    ("localborrow", 1_000_000),
    ("scalarresults", 1_000_000),
    ("resultlookup", 1_000_000),
    ("fixedslice", 10_000),
    ("mixedframe", 10_000),
)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("go", type=lambda x: Path(x).resolve())
    parser.add_argument("--baseline-ownership-go", type=lambda x: Path(x).resolve(),
                        help="compare against -ownership using a second Go toolchain")
    parser.add_argument("--stock-go", type=lambda x: Path(x).resolve(),
                        help="add the official toolchain, verify ordinary binaries and time linking")
    parser.add_argument("--sampler-cpu", type=int,
                        help="pin only the RSS observer to a separate logical CPU")
    parser.add_argument("--samples", type=int, default=15)
    parser.add_argument("--workload", choices=[name for name, _ in WORKLOADS] + list(COMPAT_WORKLOADS))
    parser.add_argument("--pointer-rounds", type=int, choices=(8, 32, 64, 128),
                        help="passes over 8192 entries in the pointerreplace workload")
    parser.add_argument("--map-keys", type=int, choices=(1, 8, 9, 16, 32, 128, 256, 1024, 2048, 4096, 8192),
                        help="distinct keys for the intmap workload")
    parser.add_argument("--zero-iterations", action="store_true",
                        help="measure startup of scalarresults or resultlookup without making measured calls")
    parser.add_argument("--workers", type=int, choices=(1, 4, 16, 64),
                        help="worker count per group for 8192 launches in repeatjoin")
    parser.add_argument("--compare-stack-reuse", action="store_true",
                        help="compare repeatjoin or childexit with a runtime that unmaps every stack")
    args = parser.parse_args()
    if args.workers and (args.workload != "repeatjoin" or args.baseline_ownership_go):
        parser.error("--workers requires --workload repeatjoin without a baseline")
    if args.compare_stack_reuse and (args.workload not in ("repeatjoin", "childexit") or args.baseline_ownership_go):
        parser.error("--compare-stack-reuse requires repeatjoin or childexit without a baseline")
    if args.zero_iterations and args.workload not in ("scalarresults", "resultlookup"):
        parser.error("--zero-iterations requires --workload scalarresults or resultlookup")
    if args.map_keys is not None and args.workload != "intmap":
        parser.error("--map-keys requires --workload intmap")
    if args.pointer_rounds is not None and args.workload != "pointerreplace":
        parser.error("--pointer-rounds requires --workload pointerreplace")
    if args.samples < 2:
        parser.error("--samples must be at least 2")

    if args.stock_go and (args.compare_stack_reuse or args.baseline_ownership_go):
        parser.error("--stock-go requires an ordinary comparison")
    # Each go driver must locate its own compiler, standard library and linker.
    if args.stock_go or args.baseline_ownership_go:
        os.environ.pop("GOROOT", None)
        os.environ["GOTOOLCHAIN"] = "local"
    baseline = args.baseline_ownership_go
    modes = {"baseline_ownership": (baseline, ["-ownership"])} if baseline else {"ordinary": (args.go, [])}
    if args.compare_stack_reuse:
        modes = {"fresh_stacks": (args.go, ["-ownership"])}
    if args.stock_go:
        modes["stock"] = (args.stock_go, [])
    modes["ownership"] = (args.go, ["-ownership"])
    tools = {}
    for mode, (go, flags) in modes.items():
        compiler = Path(subprocess.check_output([go, "env", "GOTOOLDIR"], text=True).strip()) / "compile"
        tools[mode] = (go, compiler, flags)
    report = {
        "toolchain": subprocess.check_output([args.go, "version"], text=True).strip(),
        "host": platform.platform(),
        "samples": args.samples,
        "rss_method": "separate smaps_rollup samples, 100 us sleep between reads",
        "rss_runs_per_mode": min(args.samples, RSS_RUNS),
        "environment": {k: os.environ.get(k) for k in
                        ("GOGC", "GOMEMLIMIT", "GOMAXPROCS", "GOAMD64", "GOFLAGS")},
    }
    if args.sampler_cpu is not None:
        if args.sampler_cpu < 0 or args.sampler_cpu in os.sched_getaffinity(0):
            parser.error("--sampler-cpu must be outside the workload affinity")
        report["sampler_cpu"] = args.sampler_cpu
    if baseline:
        report["baseline_toolchain"] = subprocess.check_output([baseline, "version"], text=True).strip()
    if args.stock_go:
        report["stock_toolchain"] = subprocess.check_output([args.stock_go, "version"], text=True).strip()
    if args.stock_go or baseline or args.compare_stack_reuse:
        report["affinity"] = sorted(os.sched_getaffinity(0))
        report["cpu"] = next((line.split(":", 1)[1].strip() for line in Path("/proc/cpuinfo").read_text().splitlines()
                              if line.startswith("model name")), "unknown")
        report["tool_sha256"] = {mode: {name: hashlib.sha256(compiler.with_name(name).read_bytes()).hexdigest()
                                       for name in ("compile", "link")}
                                 for mode, (_, compiler, _) in tools.items()}
    run_workload = partial(measure, tools, sampler_cpu=args.sampler_cpu)
    if args.workload in COMPAT_WORKLOADS:
        source = Path(__file__).resolve().parents[1] / "compat" / f"{args.workload}.go"
        report[args.workload] = run_workload(source, args.samples, COMPAT_WORKLOADS[args.workload])
    for name, count in WORKLOADS:
        if args.workload and args.workload != name:
            continue
        source = Path(__file__).parent / name / "main.go"
        if name == "repeatjoin" and args.workers:
            with tempfile.TemporaryDirectory() as tmp:
                generated = Path(tmp) / "main.go"
                text = source.read_text()
                marker = "const workers, rounds = 64, 128"
                if text.count(marker) != 1:
                    raise ValueError("missing worker count in repeatjoin")
                rounds = count // args.workers
                generated.write_text(text.replace(marker, f"const workers, rounds = {args.workers}, {rounds}"))
                report["workers"] = args.workers
                report["rounds"] = rounds
                report[name] = run_workload(generated, args.samples, count)
            continue
        if args.zero_iterations:
            with tempfile.TemporaryDirectory() as tmp:
                fixture = shutil.copytree(source.parent, Path(tmp) / "fixture")
                generated = fixture / source.name
                text = generated.read_text()
                marker = "func iterations() int { return 1_000_000 }"
                if text.count(marker) != 1:
                    raise ValueError(f"missing iteration control in {source}")
                generated.write_text(text.replace(marker, "func iterations() int { return 0 }"))
                report["iterations"] = 0
                report[name] = run_workload(generated, args.samples, 0)
            continue
        if args.pointer_rounds is not None:
            report["pointer_rounds"] = args.pointer_rounds
            with tempfile.TemporaryDirectory() as tmp:
                generated = Path(tmp) / "main.go"
                text = source.read_text()
                marker = "const n, rounds = 8192, 8"
                if text.count(marker) != 1:
                    raise ValueError("pointerreplace workload is missing its round count")
                generated.write_text(text.replace(marker, f"const n, rounds = 8192, {args.pointer_rounds}"))
                report[name] = run_workload(generated, args.samples, 8192 * args.pointer_rounds)
            continue
        if args.map_keys is None:
            report[name] = run_workload(source.resolve(), args.samples, count)
            continue
        with tempfile.TemporaryDirectory() as tmp:
            generated = Path(tmp) / "main.go"
            text = source.read_text()
            if text.count("const keys = 256") != 1:
                raise ValueError("intmap workload is missing its key count")
            generated.write_text(text.replace("const keys = 256", f"const keys = {args.map_keys}"))
            report["map_keys"] = args.map_keys
            updates = math.ceil(131072 / args.map_keys) * args.map_keys
            report["updates"] = updates
            report[name] = run_workload(generated, args.samples, updates + 2 * args.map_keys)
    print(json.dumps(report, indent=2))


def fresh_stacks(go, directory):
    """Keep the compiler and stack lifetime checks, bypass only the cache."""
    root = Path(subprocess.check_output([go, "env", "GOROOT"], text=True).strip())
    original = root / "src/runtime/ownership_linux_amd64.go"
    text = original.read_text()
    marker = "idle.active && idle.n < ownershipInlineThreads"
    if text.count(marker) != 1:
        raise ValueError("missing stack cache admission check")
    replacement = directory / "fresh.go"
    replacement.write_text(text.replace(marker, "false"))
    overlay = directory / "fresh.json"
    overlay.write_text(json.dumps({"Replace": {str(original): str(replacement)}}))
    return f"-overlay={overlay}"


def median_interval(data):
    """Two-sided 95% sign-test interval for an independent sample."""
    ordered = sorted(data)
    n = len(ordered)
    # For k observations below the median, the one-sided tail includes
    # all outcomes 0 through k in n fair coin tosses.
    tail = 0
    rank = 0
    for k in range(n // 2):
        tail += math.comb(n, k)
        if 40 * tail > 2**n:
            break
        rank += 1
    if rank:
        return [ordered[rank-1], ordered[-rank]]
    return None


def paired_change(before, after):
    """Keep the pair from each round together, including reversed runs."""
    changes = [1000 * (b - a) for a, b in zip(before, after, strict=True)]
    result = {"median": round(median(changes), 4)}
    interval = median_interval(changes)
    if interval:
        result["median_ci95"] = [round(x, 4) for x in interval]
    return result


def scheduler_storage(go, app):
    # Count virtual zero-fill storage separately from the process RSS.
    # Older revisions embedded all channel slots in the first two symbols.
    required = {"runtime.ownershipHandoff", "runtime.ownershipNativeWait"}
    names = required | {"runtime.ownershipChannels"}
    symbols = subprocess.check_output([go, "tool", "nm", "-size", app], text=True)
    sizes = {}
    for line in symbols.splitlines():
        fields = line.split()
        if len(fields) == 4 and fields[3] in names and fields[2] == "B":
            sizes[fields[3]] = int(fields[1])
    if not required.issubset(sizes):
        raise RuntimeError("missing scheduler symbols in checked program")
    return sizes


def check_output(app, source):
    run = subprocess.run([app], capture_output=True, check=True, timeout=30)
    digest = source.with_name("stderr.sha256")
    valid = (hashlib.sha256(run.stderr).hexdigest() == digest.read_text().strip()
             if digest.is_file() else run.stderr == b"ok\n")
    if run.stdout or not valid:
        raise RuntimeError(f"{app.name} produced incorrect output for {source}")


def build_for_link(go, flags, app, source, module):
    # go list exposes source import paths. The driver can also build
    # private archives for runtime-only edges, so replay its link graph.
    # Keep the work directory until the last sample has finished.
    work = app.with_suffix(".work")
    work.mkdir()
    result = subprocess.run([go, "build", "-work", *flags, "-o", app, source],
                            cwd=module, env=dict(os.environ, GOTMPDIR=str(work)),
                            stderr=subprocess.PIPE, text=True)
    if result.returncode:
        raise RuntimeError(result.stderr)
    configs = list(work.glob("*/*/importcfg.link"))
    if len(configs) != 1:
        raise RuntimeError(f"expected one link configuration for {source}, got {len(configs)}")
    return configs[0]


def measure(tools, source, samples, count, *, sampler_cpu=None):
    report = {}
    with tempfile.TemporaryDirectory() as tmp:
        directory = Path(tmp)
        runs = {}
        compiles = {}
        links = {}
        qualify = "stock" in tools or "baseline_ownership" in tools or "fresh_stacks" in tools
        for mode, (go, compiler, flags) in tools.items():
            app = directory / mode
            # Multi-package fixtures have a private module and a leaf package.
            module = source.parent if (source.parent / "go.mod").is_file() else None
            build_flags = flags
            if qualify:
                build_flags = flags + ["-trimpath", "-ldflags=-buildid="]
            if mode == "fresh_stacks":
                build_flags = build_flags + [fresh_stacks(go, directory)]
            if qualify:
                link_config = build_for_link(go, build_flags, app, source, module)
            else:
                subprocess.run([go, "build", *build_flags, "-o", app, source], cwd=module, check=True)
            check_output(app, source)
            compiles[mode] = [compiler, "-complete", "-p", "main",
                              *flags, "-o", directory / f"{mode}.o", source]
            if qualify or module or subprocess.check_output([go, "list", "-f", "{{len .Imports}}", source], text=True).strip() != "0":
                # Keep the executable as the root. A standalone dependency
                # build cannot select the same verified set of declarations.
                config = directory / f"{mode}.cfg"
                template = "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}"
                config.write_bytes(subprocess.check_output(
                    [go, "list", *build_flags, "-deps", "-export", "-f", template, source], cwd=module))
                compiles[mode][1:1] = ["-importcfg", config]
            if qualify:
                # Use the actual package graph, including the selected runtime.
                # Do not charge recompilation of the dependencies to the linker.
                linked = directory / f"{mode}.linked"
                links[mode] = [compiler.with_name("link"), "-importcfg", link_config, "-o", linked,
                               directory / f"{mode}.o"]
                subprocess.run(compiles[mode], check=True)
                subprocess.run(links[mode], check=True)
                check_output(linked, source)
            runs[mode] = []
        if "stock" in tools and (directory / "ordinary").read_bytes() != (directory / "stock").read_bytes():
            raise RuntimeError("ordinary executable differs from stock Go")
        for i in range(samples):
            for mode in run_order(tools, i):
                compiled = run_once(compiles[mode])
                linked = run_once(links[mode]) if qualify else None
                seconds, cpu = run_once([directory / mode])
                runs[mode].append((compiled, linked, seconds, cpu))
        memory = {mode: {"process": [], "compiler": [], "linker": []} for mode in tools}
        sample = partial(run_once, sample=True, sampler_cpu=sampler_cpu)
        for i in range(min(samples, RSS_RUNS)):
            for mode in run_order(tools, i):
                if qualify:
                    memory[mode]["compiler"].append(sample(compiles[mode], breakdown=True))
                    memory[mode]["linker"].append(sample(links[mode], breakdown=True))
                memory[mode]["process"].append(sample([directory / mode]))
        for mode, data in runs.items():
            compiled, linked, latency, cpu = zip(*data)
            rss, observed = memory_stats(memory[mode]["process"])
            compile_time = [x[0] for x in compiled]
            report[mode] = {
                "compiler_ms_median": round(1000 * median(compile_time), 2),
                "process_ms_median": round(1000 * median(latency), 2),
                "process_ms_p95": round(1000 * sorted(latency)[math.ceil(.95 * len(data)) - 1], 2),
                "operations_per_second_median": round(count / median(latency)),
                "cpu_seconds_median": median(cpu),
                "cpu_percent_over_all_runs": round(100 * sum(cpu) / sum(latency), 1),
                "maxrss_kib_median": rss,
                "rss_observed_runs": observed,
                "executable_bytes": os.path.getsize(directory / mode),
            }
            if qualify:
                report[mode]["executable_sha256"] = hashlib.sha256((directory / mode).read_bytes()).hexdigest()
                for phase, observations in (("compiler", compiled), ("linker", linked)):
                    seconds, used = zip(*observations)
                    totals, anonymous, other = zip(*memory[mode][phase])
                    peak, observed = memory_stats(totals)
                    anon, split = memory_stats(anonymous)
                    report[mode][phase + "_anonymous_kib_at_peak_median"] = anon
                    report[mode][phase + "_other_kib_at_peak_median"] = memory_stats(other)[0]
                    report[mode][phase + "_breakdown_runs"] = split
                    report[mode][phase + "_ms_median"] = round(1000 * median(seconds), 2)
                    report[mode][phase + "_cpu_ms_median"] = round(1000 * median(used), 2)
                    report[mode][phase + "_peak_kib_median"] = peak
                    report[mode][phase + "_rss_observed_runs"] = observed
                    bounds = median_interval(seconds)
                    if bounds:
                        report[mode][phase + "_ms_median_ci95"] = [round(1000 * x, 3) for x in bounds]
            if mode not in ("ordinary", "stock") and source.parent.name in {"pipeline", "wideselect", "queues"}:
                report[mode]["scheduler_bss_bytes"] = scheduler_storage(tools[mode][0], directory / mode)
            interval = median_interval(latency)
            if interval:
                report[mode]["process_ms_median_ci95"] = [round(1000 * x, 3) for x in interval]
            if len(data) >= 100:
                report[mode]["process_ms_p99"] = round(1000 * sorted(latency)[math.ceil(.99 * len(data)) - 1], 2)
        baseline = "fresh_stacks" if "fresh_stacks" in tools else "baseline_ownership"
        if baseline in tools:
            before, after = runs[baseline], runs["ownership"]
            report["ownership"]["paired_ms_change"] = {
                key: paired_change([row[i] for row in before], [row[i] for row in after])
                for key, i in (("elapsed", 2), ("cpu", 3))
            }
    return report


if __name__ == "__main__":
    main()
