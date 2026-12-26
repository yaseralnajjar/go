# Digest a stream of JSON records

Each input line is an independent JSON value. The command counts valid and
invalid lines and sums the xxHash64 values of valid records modulo 2⁶⁴.
Line endings are excluded. A read or write failure produces a diagnostic
on stderr. The command reads until EOF and prints one JSON object to stdout.

Run from this directory with the official Go root in STOCK and the fork
root in FORK. The stock test executable uses Scanner and the JSON encoder
to check the output of each command. The benchmark includes process startup,
pipe I/O, parsing, hashing and the final output check.

```sh
set -eu
export GOWORK=off CGO_ENABLED=0
out=$(mktemp -d)
GOROOT="$STOCK" "$STOCK/bin/go" test -mod=readonly -c -o "$out/client" .
check() {
    root=$1
    name=$2
    shift 2
    GOROOT="$root" "$root/bin/go" build -trimpath -ldflags=-buildid= \
        -mod=readonly "$@" -o "$out/$name" .
    "$out/client" -command "$out/$name" -test.v -test.bench '^BenchmarkStream$' \
        -test.benchtime=7x
}
check "$STOCK" stock
check "$FORK" ordinary
cmp "$out/stock" "$out/ordinary"
check "$FORK" ownership -ownership
check "$FORK" debug -ownership '-gcflags=all=-N -l'
```
