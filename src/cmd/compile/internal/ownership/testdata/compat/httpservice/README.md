# HTTP ownership integration gate

This service uses the standard HTTP server, request contexts, JSON encoder
and decoder, and a mutex-protected counter. Clients may wait for a change to
the counter. A channel broadcast wakes all readers of the previous version.
Closing stdin initiates graceful shutdown.

Build the server and the independent client separately. Run these commands
from this directory with the official toolchain root in STOCK and the fork
root in FORK. The target name is unique for each build. A failed command
stops the run before a client can accidentally exercise another server.

```sh
set -eu
out=$(mktemp -d)
GOROOT="$STOCK" "$STOCK/bin/go" test -c -o "$out/client" .
check() {
    toolchain=$1
    profile=$2
    shift 2
    GOROOT="$toolchain" "$toolchain/bin/go" build -trimpath -ldflags=-buildid= \
        "$@" -o "$out/$profile" .
    for procs in 1 2 4 8
    do
        GOMAXPROCS=$procs "$out/client" -test.v -service="$out/$profile"
    done
}
check "$STOCK" stock
check "$FORK" ordinary
cmp "$out/stock" "$out/ordinary"
check "$FORK" ownership -ownership
check "$FORK" debug -ownership '-gcflags=all=-N -l'
```

The client checks invalid and oversized bodies, a long-poll deadline, an
observed waiter cancelled by disconnect, notification on a subsequent
update, 64 concurrent increments, overflow and connection reuse. It waits
for a 100 Continue response, closes stdin, verifies the listener stops
accepting connections and finishes the in-flight request. The last response
must include that update, the server must exit successfully and the
connection must close.

Passing these behavior checks is necessary. Release evidence also requires
a GC-independent linked executable, bounded retained memory and open
descriptors under sustained load, exactly-once reclamation across concurrent
exits and cancellation, and comparative CPU, throughput and latency results.
The ordinary and race-detector controls cannot establish those properties.
