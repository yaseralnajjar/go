# Copyright 2026 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

"""Exercise concurrent Linux TCP servers built by GOROOT and STOCK."""

import argparse
import concurrent.futures
import hashlib
import json
import math
import os
from pathlib import Path
import posixpath
import random
import select
import socket
import statistics
import struct
import subprocess
import tempfile
import time

PROFILES = {
    "stock": [],
    "ordinary": [],
    "ownership": ["-ownership"],
    "debug": ["-ownership", "-gcflags=all=-N -l"],
}
SIZES = (0, 1, 257, 4096, 4097, 4098, 16384, 65537)
RUNS = bytes([1, 2, 3, 4] * 64)


def duration_exchange(i):
    # Include both spellings of microseconds, partial final lines, and
    # records longer than a single read from the buffered connection.
    rows = [(f"{i}ms", i * 1000000), ("1m0.5s", 60500000000), ("-.5µs", -500),
            ("1μs", 1000), ("1" + "x" * 96, None), ("9223372036854775808ns", None),
            ("-2562047h47m16.854775808s", -(2**63)), ("0", 0)]
    return timing_exchange(i, rows, "timeout", "valid")


def alarm_exchange(i):
    us = i % 40 + 1
    rows = [(f"{us}µs", us * 1000), ("0.25ms", 250000), ("bad", None),
            ("1" + "x" * 96, None), ("2s", None), ("-1ms", -1000000), ("0", 0)]
    return timing_exchange(i, rows, "delay", "fired")


def timing_exchange(i, rows, value, status):
    data = "\n".join(s for s, _ in rows).encode() + (b"\n" if i % 2 else b"")
    replies = []
    for _, ns in rows:
        row = {value: ns or 0, status: ns is not None}
        replies.append(json.dumps(row, separators=(",", ":")).encode() + b"\n")
    return data, b"".join(replies)


def watch_exchange(i):
    # Each valid line produces an acknowledgement and a final status.
    # Cross-connection publication and cancellation need a coordinated
    # client and are checked separately by TestWorkerTCPDrain.
    def record(sequence, active):
        flags = {"sequence": sequence}
        flags.update({k: k == active for k in ("waiting", "changed", "expired", "canceled", "invalid")})
        flags["limit"] = 0 if active == "invalid" else 86400000000000
        return json.dumps(flags, separators=(",", ":")).encode() + b"\n"

    data = f"{i % 100 + 1}us\nbad\n0s\n".encode()
    def pair(sequence):
        return record(sequence, "waiting") + record(sequence, "expired")

    return data, pair(1) + record(2, "invalid") + pair(3)


def json_exchange(i):
    # Mix good and bad requests, short and multi-buffer records, and
    # terminated and partial final lines. Check the exact wire format.
    length = (0, 1, 57, 58, 59, 127, 4097)[i % 7]
    value = json.dumps([i, "x" * length], separators=(",", ":")).encode()
    lines = [(value + b"\n", True), (value[:-1] + b"\n", False),
             (b"null" + (b"\n" if i % 2 else b""), True)]
    data = b"".join(line for line, _ in lines)
    expected = b"".join(json.dumps({"bytes": len(line), "valid": valid},
                                   separators=(",", ":")).encode() + b"\n"
                        for line, valid in lines)
    return data, expected


def digest_client():
    # The reference implementation runs in the client only. The checked
    # server uses the ordinary Go module, including its own buffer reads.
    import ctypes

    checksum = ctypes.CDLL("libxxhash.so.0").XXH64
    checksum.argtypes = (ctypes.c_char_p, ctypes.c_size_t, ctypes.c_uint64)
    checksum.restype = ctypes.c_uint64

    def exchange(i):
        rows = [json.dumps({"id": i, "data": "x" * SIZES[i % len(SIZES)]},
                           separators=(",", ":")).encode(),
                b"null", b'"' + "東京".encode() + b'"', str(i).encode()]
        records = [rows[0], b"", rows[1], b'{"invalid":', rows[2], rows[3]]
        ending = b"\r\n" if i % 2 else b"\n"
        data = ending.join(records) + (ending if i % 3 else b"")
        total = sum(checksum(row, len(row), 0) for row in rows)
        result = {"Valid": len(rows), "Invalid": len(records) - len(rows), "Sum": total % (1 << 64)}
        return data, json.dumps(result, separators=(",", ":")).encode() + b"\n"

    return exchange


def text_exchange(i):
    # Start a rune on either side of a refill. Go consumes one byte for
    # each invalid sequence, including each byte of an incomplete rune.
    prefix = (str(i) + ":").ljust(60 + i % 6, "x").encode()
    suffix = ("🔥π水" * (1 + i % 37)).encode()
    tail = (b"", b"\xff", b"\xc0\x80", b"\xf0\x9f\x94")[i % 4]
    return prefix + suffix + tail, prefix + suffix + "�".encode() * len(tail)


def path_exchange(i):
    # Split on raw bytes, including empty final components, dotfiles
    # and malformed UTF-8. Exercise refills and an unterminated record.
    prefix = str(i).encode() + b"/"
    file = b"x" * ((0, 1, 58, 59, 60, 257, 4097)[i % 7]) + b".json"
    names = [b"/" + prefix + file, b"", b"a.b//", b".env", b"\xff/\x00.end", prefix + b"name"]
    data = b"\n".join(names) + (b"\n" if i % 2 else b"")
    replies = []
    for name in names:
        start = name.rfind(b"/") + 1
        dot = name.rfind(b".", start)
        fields = {"file": start, "ext": dot if dot >= 0 else len(name),
                  "absolute": name.startswith(b"/")}
        replies.append(json.dumps(fields, separators=(",", ":")).encode() + b"\n")
    return data, b"".join(replies)


def normalize_exchange(i):
    size = (0, 1, 58, 59, 60, 257, 4097)[i % 7]
    part = str(i).encode() + b"x" * size
    names = [b"/api//" + part + b"/./index", b"", b"//../", b"\x00/end",
             b"../../" + part + b"/../a/", b"/old/./../" + part]
    data = b"\n".join(names) + (b"\n" if i % 2 else b"")
    replies = []
    for name in names:
        # POSIX preserves exactly two leading slashes. Go collapses them.
        if name.startswith(b"//"):
            name = b"/" + name.lstrip(b"/")
        cleaned = posixpath.normpath(name).decode()
        replies.append(json.dumps(cleaned).encode() + b"\n")
    return data, b"".join(replies)


def endpoint_exchange(i):
    # Re-bracket a literal IPv6 address but remove optional brackets
    # from host names. Invalid addresses must not poison the next read.
    name = str(i) + "x" * ((0, 1, 55, 56, 57, 128, 4097)[i % 7])
    rows = [(f"[{name}]:80", f"{name}:80"), ("[::1%lo]:443", "[::1%lo]:443"),
            ("bad", ""), ("[::1]x:2", ""), (":", ":"), ("a:b:c", ""),
            ("[x]:y:z", ""), ("x]:4", ""), ("[::]:", "[::]:"),
            ("[]:42", ":42"), ("[a:3", ""), (f"host:{i}", f"host:{i}")]
    data = "\n".join(s for s, _ in rows) + ("\n" if i % 2 else "")
    expected = "".join(json.dumps(s) + "\n" for _, s in rows)
    return data.encode(), expected.encode()


def telemetry_exchange(i):
    rng = random.Random(i)
    frames = [rng.randbytes(16) for _ in range(6)] + [b"\xff" * 16]
    replies = []
    for frame in frames:
        received, requests, sent, retries = struct.unpack(">IIII", frame)
        row = {"bytes": received + sent, "requests": requests + retries}
        replies.append(json.dumps(row, separators=(",", ":")).encode() + b"\n")
    return b"".join(frames) + frames[0][:i % 16], b"".join(replies)


def vector_exchange(i):
    # Include ties, special values, results outside int32 and all
    # possible lengths of a truncated final frame.
    scale = i + 1
    vectors = [(3 * scale, -4 * scale), (2.5, -0.0), (0, -3.5),
               (math.inf, 1), (math.nan, 2), (2 ** 31, 0), (1e-310, 0)]
    data = b"".join(struct.pack(">dd", x, y) for x, y in vectors)
    replies = []
    for x, y in vectors:
        distance = math.hypot(x, y)
        valid = math.isfinite(distance) and round(distance) < 2 ** 31
        row = {"magnitude": round(distance) if valid else 0, "valid": valid}
        replies.append(json.dumps(row, separators=(",", ":")).encode() + b"\n")
    return data + data[:i % 16], b"".join(replies)


def check_metrics(reply, pid, lengths):
    rows = [json.loads(line) for line in reply.splitlines()]
    if len(rows) != len(lengths):
        raise RuntimeError("missing or extra process snapshot")
    for row, size in zip(rows, lengths):
        if (set(row) != {"bytes", "pid", "group", "peak_kib", "open_files_limit"}
                or any(type(v) is not int for v in row.values())
                or row["bytes"] != size or row["pid"] != pid or row["group"] != os.getpgrp()
                or row["peak_kib"] < 0 or row["open_files_limit"] < 1):
            raise RuntimeError(f"unexpected process snapshot: {row}")


def latin1_exchange(i):
    # Exercise every octet, line boundaries spanning refills and a tail
    # that can only be emitted after the client half-closes the connection.
    tail = (b"", b"\xf6", b"\x00\xff", b"\r\n")[i % 4]
    data = str(i).encode() + b"\n\n" + bytes(range(256)) + b"\xf1" * (i % 131) + b"\n" + tail
    records = data.split(b"\n")
    if not records[-1]:
        records.pop()
    lines = [json.dumps(record.decode("latin1"), ensure_ascii=False) for record in records]
    reply = "".join(s + "\n" for s in lines)
    for c in "&<>":
        reply = reply.replace(c, f"\\u{ord(c):04x}")
    return data, reply.encode()


def interactive_request(port, i):
    # No pipelining. A peer that buffers a complete reply until the
    # next input would deadlock here. End with a half-closed fragment.
    sizes = (1, 31, 32, 33, 63, 64, 65)
    records = [bytes([97 + i % 26]) * (n - 1) + b"\n" for n in sizes]
    tail = str(i).encode()
    start = time.monotonic_ns()
    with socket.create_connection(("127.0.0.1", port), timeout=10) as conn, conn.makefile("rb") as replies:
        for record in records:
            conn.sendall(record)
            if replies.read(len(record)) != record:
                raise RuntimeError(f"incorrect interactive reply for request {i}")
        conn.sendall(tail)
        conn.shutdown(socket.SHUT_WR)
        if replies.read(len(tail) + 1) != tail:
            raise RuntimeError(f"incorrect final fragment for request {i}")
    size = sum(sizes) + len(tail)
    return size, (time.monotonic_ns() - start) / 1e6, size


def request(port, i, decode, peek, metrics_pid, exchange):
    if metrics_pid is not None:
        lines = [b"stats " + b"x" * (i % 4096) + b"\n", b"stats\n", b"stats"]
        data = b"".join(lines)
        size = len(data)
    elif exchange is not None:
        data, expected = exchange(i)
        size = len(data)
    elif peek:
        # Exercise every possible length of a partial final frame.
        size = 13 * ((i * 17) % 129) + i % 13
        data = random.Random(i).randbytes(size)
        expected = data[:size - size % 13:13]
    else:
        # Straddle both sides of the server buffer size. Give each client
        # a distinct byte pattern so crossed streams don't go unnoticed.
        size = SIZES[i % len(SIZES)]
        data = ((i & 0xffff).to_bytes(2, "little") + bytes(range(254))) * (size // 256 + 1)
        data = data[:size]
        expected = data
    start = time.monotonic_ns()
    with socket.create_connection(("127.0.0.1", port), timeout=10) as conn:
        conn.sendall(data)
        conn.shutdown(socket.SHUT_WR)
        reply = bytearray()
        while chunk := conn.recv(32768):
            reply.extend(chunk)
            if len(reply) > (1024 if metrics_pid is not None else len(expected)):
                raise RuntimeError(f"excess data for request {i}")
        if metrics_pid is not None:
            check_metrics(reply, metrics_pid, [len(line) for line in lines])
        elif reply != expected:
            raise RuntimeError(f"incorrect response for request {i}")
    latency = (time.monotonic_ns() - start) / 1e6
    if exchange is watch_exchange:
        return size, latency, data.count(b"\n")
    if metrics_pid is not None or exchange is not None:
        return size, latency, size
    return size, latency, sum(data.translate(RUNS)) if decode else len(expected)


def snapshot(pid, count):
    root = Path("/proc") / str(pid)
    status = (root / "status").read_text().splitlines()
    fields = {line.split()[0]: int(line.split()[1]) for line in status
              if line.startswith(("VmRSS:", "VmHWM:", "Threads:"))}
    return dict(after=count, rss_kib=fields["VmRSS:"], high_water_kib=fields["VmHWM:"],
                threads=fields["Threads:"], fds=len(list((root / "fd").iterdir())))


def sample(binary, decode=False, connections=1024, peek=False, *, receipts=False, durations=False, alarms=False, watch=False, digest=False, text=False, metrics=False, paths=False, normalize=False, vectors=False, endpoints=False, telemetry=False, latin1=False, interactive=False, procs=4, clients=8):
    modes = [(watch, watch_exchange), (paths, path_exchange), (normalize, normalize_exchange), (vectors, vector_exchange), (telemetry, telemetry_exchange),
             (endpoints, endpoint_exchange), (receipts, json_exchange), (durations, duration_exchange), (alarms, alarm_exchange), (text, text_exchange),
             (latin1, latin1_exchange)]
    exchange = digest_client() if digest else next((fn for enabled, fn in modes if enabled), None)
    env = dict(os.environ, GOMAXPROCS=str(procs))
    with subprocess.Popen([binary], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=env) as proc:
        try:
            if not select.select([proc.stderr], [], [], 10)[0]:
                raise RuntimeError("server startup timeout")
            port = int(proc.stderr.readline())
            snapshots = []
            records = []
            metrics_pid = proc.pid if metrics else None

            def one(j):
                if interactive:
                    return interactive_request(port, j)
                return request(port, j, decode, peek, metrics_pid, exchange)

            with concurrent.futures.ThreadPoolExecutor(clients) as pool:
                start = time.monotonic()
                for i in range(0, connections, 128):
                    records.extend(pool.map(one, range(i, min(i + 128, connections))))
                    if len(records) < connections:
                        snapshots.append(snapshot(proc.pid, len(records)))
                wall = time.monotonic() - start
            # The streaming server learns when to stop only from EOF.
            proc.stdin.close()
            size = sum(x[0] for x in records)
            decoded = sum(x[2] for x in records)
            if not select.select([proc.stderr], [], [], 10)[0]:
                raise RuntimeError("server shutdown timeout")
            _, status, usage = os.wait4(proc.pid, 0)
            proc.returncode = os.waitstatus_to_exitcode(status)
            if proc.returncode or proc.stderr.read() != f"{decoded}\n".encode() or proc.stdout.read():
                raise RuntimeError(f"{binary} failed or reported an incorrect total")
            times = sorted(t for _, t, _ in records)
            return dict(bytes=size, decoded=decoded, connections=len(records), snapshots=snapshots,
                        procs=procs, clients=clients,
                        minor_faults=usage.ru_minflt, system_ms=round(usage.ru_stime * 1000, 2),
                        cpu_ms=round(1000 * (usage.ru_utime + usage.ru_stime), 2),
                        calls_s=round(len(records) / wall), p50_ms=round(statistics.median(times), 3),
                        p95_ms=round(times[len(times) * 95 // 100], 3), p99_ms=round(times[len(times) * 99 // 100], 3))
        finally:
            if proc.poll() is None:
                proc.kill()


def build(directory, profile, flags, tags, *, sources=()):
    target = directory / profile
    root = Path(os.environ["STOCK" if profile == "stock" else "GOROOT"]).resolve()
    go = root / "bin" / "go"
    env = dict(os.environ, GOROOT=str(root), GOWORK="off", CGO_ENABLED="0",
               GOFLAGS="", GOTOOLCHAIN="local", GOAMD64="v1")
    # A previous non-overlay build can otherwise supply a main archive
    # with different source paths, even with matching -trimpath settings.
    if profile == "stock" or sources:
        env["GOCACHE"] = str(directory / f"{profile}-cache")
    cmd = [go, "build", "-buildvcs=false", "-trimpath", "-ldflags=-buildid=",
           *flags, "-o", target, "."]
    if tags:
        cmd.insert(-1, "-tags=" + ",".join(tags))
    cwd = Path(__file__).resolve().parent
    if sources:
        # Place the same files at matching virtual paths in each GOROOT.
        # Using an overlay only for stock changes the file names recorded
        # by -trimpath and prevents byte-for-byte comparison.
        base = root / cwd.relative_to(Path(os.environ["GOROOT"]).resolve()) / "netpoll"
        replacements = {str(base / src.name): str(src) for src in sources}
        overlay = directory / "overlay.json"
        overlay.write_text(json.dumps({"Replace": replacements}))
        cmd[-1:] = [f"-overlay={overlay}", *replacements]
    start = time.monotonic_ns()
    subprocess.run(cmd, cwd=cwd, env=env, check=True)
    elapsed = (time.monotonic_ns() - start) / 1e6
    if flags:
        output = subprocess.check_output([go, "tool", "nm", target], env=env, text=True)
        names = {line.split()[-1] for line in output.splitlines() if line.split()}
        gc = ("runtime.mallocgc", "runtime.gcStart", "runtime.gcBgMarkWorker", "runtime.gcWriteBarrier")
        if any(n.startswith(gc) for n in names) or "_rt0_amd64_linux_ownership_handoff" not in names:
            raise RuntimeError(f"unexpected runtime for {target}")
        if ("tcpdecode" in tags or "tcpframes" in tags) and "runtime.ownershipStackCheck" in names:
            raise RuntimeError(f"{target} still needs a recursive stack")
    return dict(profile=profile, build_ms=elapsed, sha256=hashlib.sha256(target.read_bytes()).hexdigest(),
                executable_bytes=target.stat().st_size)


def main():
    parser = argparse.ArgumentParser()
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--pool", action="store_true", help="reuse connection buffers through sync.Pool")
    mode.add_argument("--frames", action="store_true", help="cross-check the decoder against per-frame histograms")
    mode.add_argument("--decode", action="store_true", help="count packed runs with a recursive generic decoder")
    mode.add_argument("--peek", action="store_true", help="acknowledge complete frames with buffered lookahead")
    mode.add_argument("--latin1", action="store_true", help="transcode ISO-8859-1 lines into UTF-8 JSON strings")
    mode.add_argument("--text", action="store_true", help="normalize streaming UTF-8 with bufio.Reader.ReadRune")
    mode.add_argument("--interactive", action="store_true", help="wait for a reply to each line on a persistent connection")
    mode.add_argument("--lines", action="store_true", help="relay delimited records including full buffers and partial final lines")
    mode.add_argument("--collect", action="store_true", help="assemble each delimited record from owned buffered reads")
    mode.add_argument("--records", action="store_true", help="relay complete records using bufio.Reader.ReadBytes")
    mode.add_argument("--digest", action="store_true", help="hash valid JSON records and check receipts with libxxhash")
    mode.add_argument("--watch", action="store_true", help="stream JSON acknowledgements and long poll results")
    mode.add_argument("--alarms", action="store_true", help="wait on per-request context deadlines before streaming JSON")
    mode.add_argument("--durations", action="store_true", help="parse duration lines and stream JSON timeouts")
    mode.add_argument("--json", action="store_true", help="validate JSON lines and stream receipts with json.Encoder")
    mode.add_argument("--endpoints", action="store_true", help="normalize network endpoints and serve JSON strings")
    mode.add_argument("--telemetry", action="store_true", help="group tagged counters by unit and stream JSON totals")
    mode.add_argument("--vectors", action="store_true", help="measure binary64 coordinate pairs and serve JSON distances")
    mode.add_argument("--normalize", action="store_true", help="clean line-delimited URL paths and serve JSON strings")
    mode.add_argument("--paths", action="store_true", help="split line-delimited paths and serve JSON offsets")
    mode.add_argument("--metrics", action="store_true", help="sample process resource use and stream JSON snapshots")
    workers = parser.add_mutually_exclusive_group()
    workers.add_argument("--handlers", action="store_true", help="start a separate goroutine for each accepted connection")
    workers.add_argument("--queued", action="store_true", help="retain owned worker results across 32 joins")
    workers.add_argument("--groups", action="store_true", help="join 32 successive groups of four workers")
    parser.add_argument("--snapshots", action="store_true", help="publish connection and byte totals with atomic.Value")
    parser.add_argument("--buffered", action="store_true", help="relay data through bufio or buffer each receipt with --json, --durations or --alarms")
    parser.add_argument("--rounds", type=int, default=9, help="randomized blocks of all four profiles")
    parser.add_argument("--rebuild", action="store_true", help="time warm builds in a separate shuffle each round")
    parser.add_argument("--seed", type=int, default=582, help="seed for profile order")
    parser.add_argument("--connections", type=int, default=1024, help="connection count for --handlers")
    parser.add_argument("--procs", type=int, default=4, help="server GOMAXPROCS")
    parser.add_argument("--clients", type=int, default=8, help="maximum simultaneous client requests")
    args = parser.parse_args()
    if args.pool and args.buffered:
        parser.error("--pool and --buffered select different transfer implementations")
    if args.watch and (not args.handlers or not args.buffered or args.snapshots):
        parser.error("--watch requires --handlers --buffered and cannot use --snapshots")
    if args.snapshots and not args.handlers:
        parser.error("--snapshots requires --handlers")
    if args.procs < 1 or args.clients < 1:
        parser.error("processor and client counts must be positive")
    if args.connections < 1 or args.connections != 1024 and not args.handlers:
        parser.error("a custom connection count must be positive and requires --handlers")
    if args.rounds < 1:
        parser.error("--rounds must be positive")
    options = ("pool", "frames", "decode", "groups", "queued", "handlers", "buffered", "peek", "lines", "collect", "records", "json", "durations", "alarms", "watch", "digest", "text", "latin1", "metrics", "paths", "normalize", "vectors", "telemetry", "endpoints", "snapshots")
    tags = ["tcp" + name for name in options if getattr(args, name)]
    if args.durations or args.alarms:
        tags.append("tcpjson")
    if args.interactive:
        tags.append("tcplines")
    with tempfile.TemporaryDirectory() as tmp:
        directory = Path(tmp)
        binaries = {name: build(directory, name, flags, tags) for name, flags in PROFILES.items()}
        if binaries["stock"]["sha256"] != binaries["ordinary"]["sha256"]:
            raise RuntimeError("ordinary binary differs from stock Go")
        rng = random.Random(args.seed)

        def run(profile):
            return sample(directory / profile, args.decode or args.frames, args.connections, args.peek,
                          receipts=args.json, durations=args.durations, alarms=args.alarms, watch=args.watch, digest=args.digest, text=args.text, latin1=args.latin1, metrics=args.metrics,
                          paths=args.paths, normalize=args.normalize, vectors=args.vectors, endpoints=args.endpoints, telemetry=args.telemetry, interactive=args.interactive,
                          procs=args.procs, clients=args.clients)

        if args.rebuild:
            for profile in binaries:
                run(profile)
        order = list(binaries)
        for trial in range(args.rounds):
            if args.rebuild:
                rng.shuffle(order)
                for profile in order:
                    (directory / profile).unlink()
                    result = build(directory, profile, PROFILES[profile], tags)
                    if result["sha256"] != binaries[profile]["sha256"]:
                        raise RuntimeError(f"build changed during measurement: {profile}")
                    binaries[profile] = result
            rng.shuffle(order)
            for profile in order:
                record = dict(**binaries[profile], trial=trial, **run(profile))
                print(json.dumps(record), flush=True)


if __name__ == "__main__":
    main()
