# Copyright 2026 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

"""Race policy updates with two-part JSON responses on persistent TCP streams."""

import argparse
import concurrent.futures
import json
import os
from pathlib import Path
import select
import socket
import subprocess
import tempfile
from threading import Barrier
import time

from measure import PROFILES, build, snapshot

WRITERS = READERS = 4
CLIENTS = WRITERS + READERS


def exercise(binary, procs, batches, count):
    barrier = Barrier(CLIENTS, timeout=30)
    samples = []
    final = [[] for _ in range(batches)]
    per_batch = CLIENTS * count + READERS
    env = dict(os.environ, GOMAXPROCS=str(procs))
    with subprocess.Popen([binary], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                          stderr=subprocess.PIPE, env=env) as server:
        try:
            if not select.select([server.stderr], [], [], 10)[0]:
                raise RuntimeError("server startup timeout")
            port = int(server.stderr.readline())

            def client(index):
                with socket.create_connection(("127.0.0.1", port), 10) as conn, conn.makefile("rb") as replies:
                    conn.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
                    sequence = 0

                    def receive(state):
                        data = json.loads(replies.readline())
                        limit = data.pop("limit")
                        expected = dict(sequence=sequence, waiting=False, changed=False,
                                        expired=False, canceled=False, invalid=False)
                        expected[state] = True
                        if data != expected or type(limit) is not int:
                            raise ValueError((index, sequence, data, limit))
                        return limit

                    def poll():
                        nonlocal sequence
                        sequence += 1
                        conn.sendall(b"0s\n")
                        value = receive("waiting")
                        if value != receive("expired"):
                            raise ValueError(f"policy changed mid-request on connection {index}")
                        return value

                    for b in range(batches):
                        lo = b * count * WRITERS
                        hi = lo + count * WRITERS
                        barrier.wait()
                        for i in range(count):
                            if index < WRITERS:
                                sequence += 1
                                value = lo + i * WRITERS + index + 1
                                conn.sendall(f"limit {value}ms\n".encode())
                                if receive("changed") != 0:
                                    raise ValueError("unexpected policy in update reply")
                            else:
                                value = poll()
                                if b == 0 and value == 86400000000000:
                                    continue  # Initial 24-hour policy.
                                ms, ns = divmod(value, 1000000)
                                if ns or not max(0, lo - WRITERS) < ms <= hi:
                                    raise ValueError(f"stale or impossible policy {value} in batch {b}")
                        barrier.wait()
                        # Each writer waits for its own acknowledgements in order.
                        # After the barrier, exactly one of their last writes wins.
                        if index >= WRITERS:
                            ms, ns = divmod(poll(), 1000000)
                            if ns or not hi - WRITERS < ms <= hi:
                                raise ValueError(f"missing final publication in batch {b}")
                            final[b].append(ms)
                        barrier.wait()
                        if index == 0:
                            samples.append(snapshot(server.pid, (b + 1) * per_batch))
                        barrier.wait()  # Keep the last batch's sockets open through sampling.

            start = time.monotonic()
            with concurrent.futures.ThreadPoolExecutor(CLIENTS) as pool:
                futures = [pool.submit(client, i) for i in range(CLIENTS)]
                try:
                    for future in concurrent.futures.as_completed(futures):
                        future.result()
                except BaseException:
                    barrier.abort()
                    raise
            elapsed = time.monotonic() - start
            server.stdin.close()
            total = batches * per_batch
            if server.wait(timeout=30) or server.stdout.read() or server.stderr.read() != f"{total}\n".encode():
                raise RuntimeError(f"{binary} failed to drain {total} requests")
            if any(len(row) != READERS or len(set(row)) != 1 for row in final):
                raise ValueError("readers disagreed after the writers completed")
            return dict(procs=procs, requests=total, seconds=elapsed, samples=samples)
        finally:
            if server.poll() is None:
                server.kill()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--procs", nargs="+", type=int, default=[1, 4, 8])
    parser.add_argument("--batches", type=int, default=32)
    parser.add_argument("--count", type=int, default=128)
    args = parser.parse_args()
    if min(*args.procs, args.batches, args.count) < 1:
        parser.error("counts must be positive")
    with tempfile.TemporaryDirectory() as tmp:
        directory = Path(tmp)
        # Finish all builds before starting the trials. Long-running loads
        # must keep using the same revision, even during compiler development.
        entries = {name: build(directory, name, flags, ["tcphandlers", "tcpwatch", "tcpbuffered"])
                   for name, flags in PROFILES.items()}
        if entries["stock"]["sha256"] != entries["ordinary"]["sha256"]:
            raise RuntimeError("ordinary build differs from stock")
        for procs in args.procs:
            for name, entry in entries.items():
                trial = exercise(directory / name, procs, args.batches, args.count)
                print(json.dumps(dict(entry, **trial)), flush=True)


if __name__ == "__main__":
    main()
