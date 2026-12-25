# Copyright 2026 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

"""Measure checked FD lifetimes under concurrent, persistent TCP traffic."""

from contextlib import ExitStack
import json
import os
from pathlib import Path
import random
import resource
import select
import socket
import subprocess
import tempfile
import time

from measure import PROFILES, build, snapshot


def child_cpu():
    usage = resource.getrusage(resource.RUSAGE_CHILDREN)
    return usage.ru_utime + usage.ru_stime


def exercise(binary):
    cpu = child_cpu()
    samples, batches = [], []
    env = dict(os.environ, GOMAXPROCS="4")
    with subprocess.Popen([binary], stderr=subprocess.PIPE, env=env) as server:
        try:
            if not select.select([server.stderr], [], [], 10)[0]:
                raise RuntimeError("listener startup timeout")
            port = int(server.stderr.readline())
            with ExitStack() as stack:
                clients = [stack.enter_context(socket.create_connection(("127.0.0.1", port), 10))
                           for _ in range(8)]
                readers = [stack.enter_context(c.makefile("rb")) for c in clients]
                for c in clients:
                    c.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
                for i in range(1024):
                    data = [(i * len(clients) + j).to_bytes(4, "little") * 256
                            for j in range(len(clients))]
                    start = time.monotonic_ns()
                    for c, request in zip(clients, data):
                        c.sendall(request)
                    for r, request in zip(readers, data):
                        if r.read(len(request)) != request:
                            raise RuntimeError("missing or crossed reply")
                    batches.append(time.monotonic_ns() - start)
                    if (i + 1) % 32 == 0:
                        samples.append(snapshot(server.pid, (i + 1) * len(clients)))
                for c in clients:
                    c.shutdown(socket.SHUT_WR)
                for r in readers:
                    if r.read(1):
                        raise RuntimeError("unexpected trailing reply")
            count = len(clients) * len(batches)
            if server.wait(timeout=10) or server.stderr.read() != f"{count * 1024}\n".encode():
                raise RuntimeError("incorrect byte count or failure to drain")
        finally:
            if server.poll() is None:
                server.kill()
    ordered = sorted(batches)
    return dict(cpu_ms=(child_cpu() - cpu) * 1000, requests=count,
                requests_per_s=count * 1e9 / sum(batches),
                batch_us={str(q): ordered[(q * len(batches) - 1) // 100] / 1000 for q in (50, 95, 99)},
                samples=samples)


def main():
    source = Path(__file__).resolve().parents[1] / "netpoll" / "workers.go"
    with tempfile.TemporaryDirectory() as tmp:
        directory = Path(tmp)
        entries = {name: build(directory, name, flags, [], source=source)
                   for name, flags in PROFILES.items()}
        if entries["stock"]["sha256"] != entries["ordinary"]["sha256"]:
            raise RuntimeError("ordinary build differs from stock")
        rng = random.Random(1)
        for trial in range(7):
            order = list(entries)
            rng.shuffle(order)
            for name in order:
                result = exercise(directory / name)
                print(json.dumps(dict(entries[name], trial=trial, **result)), flush=True)


if __name__ == "__main__":
    main()
