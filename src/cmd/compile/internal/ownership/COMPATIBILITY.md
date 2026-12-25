# Dependency support and examples

[Ownership mode](README.md) · [Checks](CHECKING.md) · [Measurements](MEASUREMENTS.md)

## Cancellation and timeouts

The [checked context declarations](../../../../context/ownership.go)
use the standard Go method set. The [compiler](context.go) binds
a child and its cancel function together. For example, a controller
can wait for an observer to acknowledge a deadline.

```go
func main() {
    ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
    defer cancel()
    done := make(chan bool)
    go func() {
        <-ctx.Done()
        done <- ctx.Err() == context.DeadlineExceeded
    }()
    println(<-done)
}
```

Start with `context.Background()` or `context.TODO()`, directly or
through an immutable local. Declare both results of `WithCancel`,
`WithDeadline` or `WithTimeout` in a fresh binding. Each checked child can in turn be
the parent of other children. Canceling a child leaves its siblings
and parent running. A child created after its parent has been canceled
inherits the existing error, even for a nonpositive timeout.

Read the effective deadline with `d, ok := ctx.Deadline()`. The call
returns the exact earlier timestamp, including the location and any
monotonic reading. A manual child inherits its parent's deadline. A
zero timestamp with `ok == true` denotes an expired deadline. A context
without a deadline returns the zero time and `false`. Calling `cancel`
does not change either result.

Workers may capture the context, its cancel function or both. Direct
calls, including `go cancel()` and `defer cancel()`, may race safely.
A worker can receive from `Done` and compare `Err` to nil, `Canceled`
or `DeadlineExceeded`. A saved error records the result at that call.

Use `WithCancelCause`, `WithDeadlineCause` and `WithTimeoutCause` with
nil or an immutable package error. Compare `context.Cause(ctx)` or an
immutable snapshot with nil, a checked error sentinel or `ctx.Err()`.
A timeout cause applies only when that timer wins. Calling its ordinary
cancel function first sets the cause to `context.Canceled`. A manual
`CancelCauseFunc` can supply a different cause even though `Err` still
reports `context.Canceled`. Dynamic errors and escaping saved errors
require an independent lifetime and are rejected.

`context.WithoutCancel(parent)` preserves the checked value chain and
removes the deadline and cancellation signal. Its `Done` channel is nil.
A child derived from the detached context starts a new cancellation tree.

A handler can create a private tree for each request, including in a
loop or a worker. A context with an effective deadline supports repeated
discarded receives from `Done`, including in a checked select. The
[alarm server](testdata/tcpbench/alarm.go) parses a duration, waits for
expiry and returns a record to a streaming JSON encoder. Run it with
`python3 testdata/tcpbench/measure.py --handlers --alarms --buffered --snapshots`.

The [long-poll server](testdata/tcpbench/watch.go) shares a cancellation
signal among eight connection workers. Send a duration followed by a
newline. A JSON acknowledgement precedes each wait. A line containing
`publish` on another connection delivers one event. Closing standard
input stops new accepts and cancels outstanding waits. Open connections
blocked reading their next line still need the peer to close or write.
This is a TCP line protocol. The [HTTP service](testdata/compat/httpservice)
still requires `net.Listen`, streaming JSON decoding and the HTTP stack.

Run the long-poll workload with `GOROOT` and `STOCK` pointing to the
two toolchains. The [integration test](workerfile_linux_amd64_test.go)
also coordinates publication and shutdown across connections.

```sh
python3 testdata/tcpbench/measure.py --watch --handlers --buffered
```

Only main can register a shared tree, in its outer function body.
Workers can derive private children of a captured context. Each child
can have a shorter timeout or its own cancel function. Waiting for
the child also observes cancellation of the shared parent. The child
cannot escape the worker. A context without a deadline needs a shared
signal for a blocking receive. Saved channels,
escaping callbacks, contexts stored in requests and `Value` still
require more analysis. See [runtime behavior](RUNTIME.md#sleep-and-cancellation)
and [tests](context_linux_amd64_test.go).

### Passing a context to a helper

A helper may borrow the caller's context through intermediate packages
or take it as an argument to a named worker. An immutable local copy
refers to the same cancellation signal. For example, the
[TCP server](testdata/tcpbench/handlers.go) launches a worker to stop
accepting connections when the controller cancels its context.

```go
func shutdown(ctx context.Context, listener int, stopped chan<- bool) {
    <-ctx.Done()
    err := syscall.Shutdown(listener, syscall.SHUT_RDWR)
    stopped <- err == nil
}
```

The [compiler](contextframe.go) checks a fresh body at each direct
call. A helper can take several contexts, stable channel handles and
small pointer-free inputs. It can return one small pointer-free
value or no value. A worker snapshots ordinary arguments at launch. Every `Err` observation
reads the signal at the original program point, including after a wait.

[Tests](contextframe_linux_amd64_test.go) cover direct calls, early
returns, named workers, function bindings with a single proven target
and forwarding through another package. A helper cannot rebind or
retain a context. It can derive a private child and defer a direct
call to that child's cancel function. No observer can outlive the
call. Recursive helpers, deferred helper calls, unresolved function
values and calls in conditional operands still need separate lifetime
and control flow proofs.

## Static reflection

The [telemetry service](testdata/tcpbench/telemetry.go) decodes network
frames, sums unsigned counters by a struct tag and streams JSON totals.
Its [aggregation package](testdata/tcpbench/telemetry/sum.go) uses
`reflect.TypeOf` and `reflect.ValueOf` with an ordinary `any` parameter.
The caller supplies the concrete layout. The requested unit remains a
runtime string.

The [declaration generator](../../../../reflect/genownership.go) reads
the upstream types and method signatures. Run `go run genownership.go`
in `src/reflect` after updating those declarations. The checked archive
can contain no package storage, initialization, linknames or function
bodies. Only its type declarations refer to the private ABI and map
layouts. The compiler must resolve each executed operation before
ownership checking. The availability of a signature for type checking
does not guarantee support for a call.

[Static queries](reflection.go) preserve the operand evaluation point.
An immutable local Value can hold a private snapshot of a checked
pointer-free record. Changing the source after ValueOf leaves the
snapshot unchanged. A projected field has its original declared type,
name, offset and tag. A literal tag key uses Go's StructTag.Get rules.

For [indexed fields](reflectionfield.go), induction analysis must prove
the loop counter stays within the record. The compiler checks the
operation against every reachable field before emitting typed
selectors. For example, Uint requires unsigned fields throughout
the selected range. The compiler rejects unsupported dynamic types,
mutable or escaping descriptors, unproved indices and getters that
could panic. General map iteration through reflection, dynamic method
calls and mutation through addressable values remain open.

Run `go test cmd/compile/internal/ownership -run 'Test(Reflection|RecordDecoderPrefix|WorkerTCPDrain)'`
from the source tree with the rebuilt toolchain. For network measurements
use [measure.py](testdata/tcpbench/measure.py) with
`--telemetry --handlers --snapshots` and set STOCK to the stock GOROOT.

## Encoding JSON values

[json.Marshal](../../../../encoding/json/ownership_encode.go) accepts
built-in booleans, integers, strings, byte slices and their aliases,
as well as selected concrete structs. The compiler must be able to
resolve the dynamic type. For example, a handler can encode a snapshot
after leaving a critical section.

```go
type snapshot struct {
    Value   int64 `json:"value"`
    Waiting int   `json:"waiting"`
}

func response(value int64, waiting int) ([]byte, error) {
    return json.Marshal(snapshot{value, waiting})
}
```

The [field selection](CHECKING.md#type-tests-on-interface-arguments)
uses declaration order and skips unexported fields and fields tagged
`json:"-"`. It supports distinct unescaped labels, including letters
and digits outside ASCII, and the options `omitempty`, `omitzero` and
`string`. A record must satisfy the small pointer-free value contract
and have no methods or embedding. Each included field must be a
boolean or integer without methods. Duplicate names, options outside
that set and labels that need special quoting or HTML escaping require
more analysis and fail at compile time.

Each successful call transfers an independent byte slice to the
caller. Mutating the original input after the call cannot change
those bytes. A nil byte slice encodes as `null`. A non-nil empty
slice encodes as `""`. The encoder uses the standard padded Base64
alphabet. String escaping follows the configured Go JSON experiment,
including its choice of output bytes for malformed UTF-8.

The [type switch](CHECKING.md#type-tests-on-interface-arguments)
matches the exact dynamic type. A distinct named type can have a
custom marshaler. Substituting its underlying type could silently
change the output. Defined scalar arguments, floating-point numbers,
nested records, maps, pointers and general interface dispatch remain
unsupported.
Capacity observations on the result also require proof that lowering
preserves the observable capacity. The [tests](marshal_linux_amd64_test.go)
cover forwarding, escaping, rejected dispatch and release of the
result. The [benchmark](testdata/bench/jsonwire/main.go) encodes
an event ID, a label and a binary payload.

## Writing JSON streams

[json.NewEncoder](../../../../encoding/json/ownership_encode.go) accepts a
writer whose concrete method and argument borrows the compiler can
verify. For example, with the snapshot above and a checked descriptor
adapter, a call can construct the encoder and send one response.

```go
if err := json.NewEncoder(descriptor(fd)).Encode(snapshot{43, 4}); err != nil {
    return err
}
```

The [TCP workload](testdata/tcpbench/json.go) reuses an encoder across
many lines. Each successful encoding makes one synchronous write with
a trailing newline. A failed write is sticky. Later calls still evaluate
their arguments but return the first error without writing again.
The buffer stays live until the write returns, including a short write.
The writer must not retain the slice.

Run the [buffered receipt server](testdata/tcpbench/jsonbuffer.go) with
`python3 testdata/tcpbench/measure.py --json --buffered --handlers --snapshots --clients 8 --procs 4 --rounds 5`.
Each handler resets its own buffer, encodes the receipt and borrows
the bytes for one synchronous write. The [shutdown test](workerfile_linux_amd64_test.go)
keeps eight connections open, checks that each handler starts replying,
then closes the listener before sending the final input. This workload
uses the syscall descriptor adapter. The HTTP service still needs
`net.Listen` and the full `net/http` stack.

An encoder can also [write into a private buffer](testdata/bench/jsonstream/main.go).
Keep the buffer in the caller. A view from `Bytes` must finish before a
later write that could invalidate it.

```go
var buf bytes.Buffer
enc := json.NewEncoder(&buf)
if err := enc.Encode(snapshot{43, 4}); err != nil {
    return err
}
```

The supported values are the same as for Marshal. Options such as
SetIndent and SetEscapeHTML, general writer dispatch and nested
buffered writers still need additional lifetime and method support.

## Validating JSON

The checked [encoding/json](../../../../encoding/json/ownership_scan.go) package provides `Valid`. It uses `encoding/binary` to scan ordinary quoted bytes a word at a time. The caller keeps the input. The scanner keeps only a stack of closing delimiters, including for nested objects and arrays. It limits nesting to 10,000 containers and accepts duplicate member names, unpaired escaped surrogates and invalid UTF-8 in quoted strings, as ordinary `encoding/json.Valid` does. Unmarshaling and streaming decoders remain unavailable.

[jsonreport](testdata/jsonreport/main.go) validates newline-delimited
JSON and emits one object per line. It combines a buffered standard
input reader, a persistent JSON encoder and separate diagnostics.
The command processes the entire stream after an invalid record and
exits with status 1. An I/O error stops processing with status 2.
The [differential tests](descent_linux_amd64_test.go) check the actual
status and output bytes and trace allocation lifetimes before exit.

[jsonvalid](testdata/jsonvalid/main.go) reads named files or one document from standard input. File failures distinguish missing paths, permission errors, directories and other read errors through checked error causes. The [differential test](descent_linux_amd64_test.go) compares the scanner and a [recursive parser](testdata/jsoncheck/main.go) with the ordinary library. It checks the allocation ledger after success and early returns, including errors at the nesting limit.

[jsonlines](testdata/jsonlines/main.go) counts valid and invalid newline-delimited records, including empty lines and a final record without a newline. A worker reads up to 8 KiB at a time. It uses `bytes.IndexByte` to advance a [borrowed cursor](CHECKING.md#following-a-slice-cursor) and lends complete records directly to `json.Valid`. Only a record spanning reads needs a separate buffer. The worker reuses that buffer and sends the totals back to main. Its storage depends on the longest split record and nesting depth. An input without newlines can still require buffering the entire record.

Run the [record benchmark](testdata/bench/jsonvalid/main.go) from this directory with a bootstrapped fork and the Go 1.27.5 reference toolchain.

```sh
python3 testdata/bench/measure.py "$GOROOT/bin/go" --stock-go "$STOCK_GOROOT/bin/go" --workload jsonvalid
```

## Indexing JSON events

The [event index](testdata/compat/eventindex.go) generates 100,000 JSON records in a reusable buffer. It validates each record, hashes it with `github.com/cespare/xxhash/v2` v2.3.0 and sorts the fingerprints with `sort.Ints`. A second pass uses `sort.SearchInts` to check membership. A fingerprint match alone cannot establish record identity.

The [concurrent event stream](testdata/compat/observed.go) shares an
[imported stream](testdata/compat/events/stream.go) among eight workers.
Each worker reuses its own input buffer. The stream validates each
record and hashes valid inputs before locking. After the workers join,
the program checks the counts and the order-independent checksum of
32,768 valid records and 2,048 truncated records. This workload exercises
JSON validation only. HTTP request decoding and response encoding
remain open.

The [serialization workload](testdata/compat/serialized.go) produces
the same data through `json.Marshal`. Each of eight producers owns its
encoded record, lends it to the shared stream, and sometimes lends a
truncated view. The final response encodes the imported snapshot after
all producers join. The [benchmark runner](testdata/bench/measure.py)
accepts `--workload serialized` when the module dependencies are
available. Its default workloads remain self-contained.

Run from this directory with the fork and the module dependencies available. The ownership build selects the pure Go implementation of xxhash.

```sh
cd testdata/compat
go build -ownership -mod=readonly -o eventindex eventindex.go
./eventindex
```

A successful run prints `ok`. The [compatibility harness](testdata/compat/measure.py) also compares ordinary compilation with stock Go and checks the ownership binary for collector symbols.

## Reading buffered text

A checked record method can pass the current window to a synchronous
helper, including a short-circuit predicate or a decoder with several
scalar results. For example, [the TCP text service](testdata/tcpbench/text.go)
uses the standard `bufio.Reader.ReadRune` loop and `utf8.AppendRune`.
It replaces each malformed byte with U+FFFD and counts input bytes
independently of the encoded output size. The reader retains its storage
across the calls. The compiler checks the width against the input window
at the call and discards the relation when either endpoint changes.

From [testdata/tcpbench](testdata/tcpbench) on Linux/amd64, set
`GOROOT` to the built fork and `STOCK` to the matching stock Go tree. Run

```sh
python3 measure.py --handlers --text --snapshots --connections 4096 --clients 12
```

The harness compares wire bytes and connection totals, checks ownership
runtime symbols, and compares the ordinary executable with stock Go.
The transport uses syscall sockets. The standard HTTP service has its
own [compatibility gate](ROADMAP.md#standard-http-service).

[First-line reads](recordreader_test.go) cover LF, CRLF, a delimiter
split at the buffer boundary, empty input and a partial last line.
A returned line borrows the buffer. The compiler still rejects repeated
`ReadLine` calls when it cannot track that borrow through the next refill.
General scanner callbacks and optional string-writer dispatch remain open.

## Counting consecutive lines

[uniqcount](testdata/uniqcount/main.go) counts adjacent equal lines on standard input. Two records exchange variable-length byte buffers. The next read can reuse the previous buffer. The program preserves arbitrary bytes and completes a final unterminated line with a newline. From the root of a built fork on linux/amd64, run

```sh
go=$PWD/bin/go
cd src/cmd/compile/internal/ownership/testdata/uniqcount
"$go" build -ownership -o /tmp/uniqcount .
printf 'a\na\nb' | /tmp/uniqcount
```

[Tests](recordbuffer_linux_amd64_test.go) compare output in ordinary, optimized ownership and unoptimized ownership builds. They exercise read and write errors and track live allocation sizes while processing repeated long lines. The program prints a diagnostic and returns normally on I/O errors.

## Shared initialization

The checked `sync` package supports [direct Once.Do calls](CHECKING.md#lazy-initialization-and-worker-results)
on a stable local or private package variable. The [cross-package test](once_test.go)
calls the same lazy accessor from multiple workers. The [storage test](ledger_linux_amd64_test.go)
tracks each owned result from publication through reclamation. Both can be
run with a bootstrapped fork on Linux/amd64.

```sh
go test -count=1 -run '^Test(Once|SharedTaskResult|JoinReceive|ResultJoinAudit)' cmd/compile/internal/ownership
```

The standard HTTP dependency graph also needs initialization that can panic,
stored callbacks, `OnceFunc`, `OnceValue` and pools with verified retention
and handoff. These remain open in the [service gate](ROADMAP.md#standard-http-service).

## Dependency compatibility

At `d168db8e`, the v157 dependency comparison reproduced the [v156 report](testdata/compat/linux-amd64-v156-results.json) byte for byte. The ordinary builds of all 185 executables matched Go 1.27.5. The checked builds ran 184 examples and rejected `uuid.MustParse`.

On the same revision, `numstat` read 2,515 records from `git diff --numstat go1.27.5 d168db8e`. It reported 1,364,440 insertions and 365 deletions. Repeating this input 64 times through `streamwc` gave 160,960 lines, 482,880 words and 12,157,888 bytes. With 30 copies encoded as CSV and a header, `csvstat` reported 75,451 rows of three fields each. The stock, optimized ownership and debug ownership builds matched the independent results on Linux/amd64. These comparisons cover output only.

At `00a7fe29`, the [v156 dependency run](testdata/compat/linux-amd64-v156-results.json) matched stock Go 1.27.5 byte for byte for all 185 ordinary executables. Ownership mode ran 184 examples. All previously accepted examples still passed. The new example exercises the original `bufio.ScanLines` on CRLF and incomplete input. General `bufio.Scanner` use and the `uuid.MustParse` dependency graph remain unsupported.

On the same revision, [numstat](testdata/numstat/main.go) read 2,512 records from `git diff --numstat go1.27.5 00a7fe29`. It reported 1,362,196 insertions, 365 deletions and no binary files. [streamwc](testdata/streamwc/main.go) read 64 repetitions of this stream through a worker channel and agreed with `LC_ALL=C wc -l -w -c` on 160,768 lines, 482,304 words and 12,144,512 bytes. [csvstat](testdata/csvstat/main.go) read a quoted CSV header and 30 repetitions of the records, reporting 75,361 rows and three columns. The stock, optimized ownership and unoptimized ownership builds agreed in all three runs.

At `2e8eecdc`, the [v154 dependency run](testdata/compat/linux-amd64-v154-results.json) accepted 183 of 184 programs. All ordinary binaries matched the official Go 1.27.5 binaries. The four additions cover mutable and cloned buffer views, snapshots across writes, `io.WriteString` with both a buffer and a builder, and `xxhash.Sum64` with two producer groups. The previous 180 outcomes were unchanged. The rejected `uuid.MustParse` program reaches dependencies with function-valued global variables whose lifetimes the compiler cannot establish.

The [v142 dependency run](testdata/compat/linux-amd64-v142-results.json) accepted 179 of 180 programs. All 180 ordinary executables matched Go 1.27.5. The 179 entries from the [previous corpus](testdata/compat/linux-amd64-v139-results.json) were unchanged. The one rejection remains `uuid.MustParse`. These are individual programs, and passing one does not establish support for the rest of its dependency graph.

The [row statistics example](testdata/compat/rowstats.go) starts four workers with private arrays of imported records. A generic function updates two fields through pointers. The four inputs cover every pair of indices, including two cases where the fields belong to the same record. Each worker checks the updated fields and the untouched fields before reporting its result.

The [tally example](testdata/compat/tally.go) keeps two counters in separate fields of an imported struct. Each worker copies the field addresses inside a loop, calls one generic function to update both counters and sends only the scalar result to main.

The [balance example](testdata/compat/preview.go) starts two workers. One previews a change by reading through two pointers. The other updates its private value through a generic helper. Each worker transfers the pointer to main, which checks both balances in either arrival order. The [call analysis](CHECKING.md#calls-on-different-paths) keeps the shared reads separate from the update.

The [hash example](testdata/compat/fieldhash.go) updates two records through borrowed pointers supplied by a [separate package](testdata/compat/buckets/buckets.go). The [worker example](testdata/compat/fieldcount.go) uses constraints.Integer to update a nested field of each worker's private record and send the totals back to main.

Two [nested borrow examples](testdata/compat/measure.py) select an array element while computing a maximum with cmp.Compare and update one of two counters based on the high bit of xxhash.Sum64. They check the resulting values and the number of visits to each counter.

The [string table examples](testdata/compat/measure.py) join a sparse package slice with strings.Join and search a fixed array with strings.EqualFold. The search includes the final sigma and Kelvin sign.

The [bytespan command](testdata/bytespan/main.go) uses `slices.Min` and `slices.Max` on each nonempty block read from standard input. The length requirement follows from the checked read count on the continuing path. The compiler keeps the original endpoint check unless it independently proves that the window fits. A potentially empty input requires a supported recovery path or a separate guard in the caller.

The [mail envelope command](testdata/envelope/main.go) reads a single message with `io.ReadAll` and removes a leading mbox envelope line with `slices.Delete`. The original buffer owns the storage throughout the edit and the final write. The compiler needs proof of both endpoints and their order. The [comparison tests](progress_linux_amd64_test.go) cover an absent or incomplete envelope, binary bodies and a read buffer that grows before the edit.

The [checked ordering implementation](../../../../slices/ownership.go) uses insertion sort on short runs, partitions around a median pivot and falls back to heap sort at the recursion limit. The [tests](orderflow_test.go) cover `slices.Sort`, `slices.IsSorted`, `sort.Ints` and `sort.Float64s` on checked numeric inputs. Equal keys have no stability guarantee. Mutable string lists and general comparator effects still need separate proofs. Regenerate the other declarations shared with upstream `sort.go` by running `go run genownership.go` in `src/slices`. The ordinary source files are unchanged.

The [slice selection examples](testdata/compat/measure.py) pass successive borrowers to slices.Reverse and use xxhash.Sum64 with a different slice length on each iteration.

The generic recovery [examples](testdata/compat/measure.py) use cmp.Less in an owner factory and slices.Index before returning two scalar results. The caller handles an invalid input and a missing key. Both examples preserve local ownership across the library call.

The [time subset](../../../../time/ownership_linux_amd64.go) supports duration arithmetic, unit conversions and `Sleep`. [The example](testdata/compat/sleep.go) moves a byte slice to a worker, waits, then transfers the same allocation back. The owner remains live during the wait. A private `time.After` channel or `time.NewTimer` result can supply a discarded signal, including in a select with shared channels. [Private timers](timer_linux_amd64_test.go) support Stop, Reset and deferred Stop. Their channels have zero length and capacity. Keep the timer in its defining local and receive directly from its C field.

[time.ParseDuration](../../../../time/ownership_duration.go) supports
compound units, signs, decimal fractions and the full signed duration
range. Callers can check whether parsing succeeded. Reading the error
message still requires a separate lifetime proof and is rejected.
The [stream example](testdata/compat/timeouts.go) parses lines through
a buffered reader and writes the result and validity as JSON. The
[comparison test](duration_linux_amd64_test.go) uses ordinary Go as the
oracle and checks repeated invalid inputs against the allocation ledger.

A direct [time.AfterFunc](callbacktimer_linux_amd64_test.go) in the entry frame starts a checked worker. Pass a function or a worker literal. Keep the returned timer in its defining local for direct or deferred Stop, or discard it. Reading C, resetting this timer and transferring the controller are unsupported. A callback can signal readers of a [published channel](CHECKING.md#published-channels).

For an absolute deadline, compute `deadline := time.Now().Add(timeout)` and use `time.Until(deadline)` on each retry. [Monotonic clock readings](RUNTIME.md#sleep-and-cancellation) survive copies and in-range additions. `Time` supports subtraction, comparison, `IsZero`, `Nanosecond`, Unix conversions, `UTC` and `Local`. Reading the timer timestamp, sharing or copying timer handles, selecting among multiple timers without any shared channel, tickers, timer callbacks, named locations and date formatting remain unsupported.

The checked Linux/amd64 [process queries](RUNTIME.md#process-and-resource-queries)
include `os.Getpid`, `Getppid`, `Getuid`, `Geteuid`, `Getgid` and `Getegid`.
Their syscall counterparts are available along with `syscall.Gettid`,
`Getpgrp`, `Getpgid`, `Getpriority`, `Getrlimit`, `Getrusage`, `Sysinfo` and
`Uname`. The [metrics server](testdata/tcpbench/metrics.go) handles
concurrent TCP requests with a buffered reader and a JSON encoder.
Each line requests a new snapshot of the process ID, group, peak RSS
and soft descriptor limit. Try the workload with

```sh
python3 testdata/tcpbench/measure.py --metrics --handlers --snapshots --rounds 7 --procs 4 --clients 8 --rebuild
```

The checked [syscall package](../../../../syscall/ownership_linux_amd64.go) provides descriptor variables, file I/O, Seek, Ftruncate, Fallocate, Fsync, Fdatasync, SyncFileRange, Pipe, Pipe2, Sendfile, Splice, Tee, descriptor duplication, socket pairs, integer options, socket timeouts, readiness waits with syscall.Select, IPv4 and IPv6 Bind and Connect with concrete address pointers, Listen, [Accept, Accept4, Getsockname and Getpeername](RUNTIME.md#returning-socket-addresses), half-close and the Error, Timeout and Temporary methods on Errno. The [descriptor operations](RUNTIME.md#file-descriptor-io) work in main and workers. Processes manage the lifetime of integer descriptors explicitly. General net and net/http applications remain unsupported. The [copy example](testdata/compat/filecopy.go) converts syscall counts and EOF to io.Reader and io.Writer results. The [io/fs subset](../../../../io/fs/ownership.go) covers ValidPath, FileMode, its flags and methods, and package errors. The [file system tests](filesystem_test.go) compare paths containing invalid UTF-8, every defined flag combination and system error matching against ordinary Go.

The [parser integration test](errorcode_test.go) imports the complete upstream `internal/strconv` package. Checked callers can use its integer and Boolean parsers with typed scalar errors. The [public parser checks](errortail_test.go) cover `Atoi`, `ParseBool`, `ParseInt` and `ParseUint`. They use Go's usual saturating results and preserve the difference between direct equality and matching `ErrRange` or `ErrSyntax` with `errors.Is`. The supported error representation carries presence and cause. Retrieving the concrete `*strconv.NumError`, reading its diagnostic text, general quoting and float conversions remain open. The [lifetime test](ledger_linux_amd64_test.go) compares peak allocations across repeated successful and failing calls.

The [decimal formatter](../../../../internal/strconv/decimal/decimal.go) is shared by syscall and strconv. This keeps the dependency graph acyclic and avoids importing floating-point and unsafe operations. The formatter uses unsigned arithmetic to handle the most negative signed value.

The checked [encoding/hex](../../../../encoding/hex/ownership.go) exposes EncodedLen, DecodedLen, Encode and EncodeToString. A [fixed-rate writer](stride.go) with two scalar slices can export the number of destination elements needed per source element. Callers prove that the exact source length fits in the destination length divided by the rate. The verifier rechecks both bindings and the writer guards entry. Only a fresh, unchanged range key from the second slice can discharge the corresponding index checks in the first. Rates from 2 to 128 are supported. A dynamic input of unknown length, insufficient destination length or a retained indirect call is rejected. Decoding and streams are still unsupported.

The [allocation check](sized.go) bounds products of nonnegative counts capped by `min`, checking for overflow before multiplication. This lets EncodeToString reserve its output buffer and return a string that owns the complete allocation. The [ledger](ledger_linux_amd64_test.go) measured 4,096 generations for 4,096 kilobyte inputs with one live 2,048-byte object and no resizes.

The [Unicode predicates](../../../../unicode/ownership.go) use individual static range tables for non-Latin-1 code points. The [comparison](frozen_test.go) includes printability, punctuation, control characters and the distinction between graphic and printable spaces. It checks all code points, both ends of the signed rune range and invalid values. Calling through arbitrary mutable sets of range tables remains unsupported.

The ordinary [test fixture](testdata/compat/harness/roundtrip_test.go) exercises Unicode classification and a binary writer across a call boundary. The [compatibility script](testdata/compat/measure.py) compares ordinary test executables byte for byte using separate caches. It also runs the checked executable. The [driver scripts](../../../go/testdata/script/ownership_test.txt) inspect the startup path of a separate checked test and reject collector entry points.

For both listing and building, `-ownership` selects [checked GOROOT sources](../../../go/internal/load/ownership.go) before following imports. The driver filters only the matching standard library directory. It then applies normal build constraints and overlays, including the internal tag `goownership.std` on checked files. This preserves upstream line positions in ordinary packages and keeps newly added files outside the checked set until reviewed. It also enables the conventional `purego` tag, so packages can supply portable Go implementations of assembly routines. This affects source selection in applications and dependencies. They are subject to the same ownership checks as application code. Code using an unavailable declaration fails to compile. A package's presence does not imply that all its APIs work.

[Word readers](wordreader.go) can load an unsigned 16-, 32- or 64-bit integer from a borrowed byte slice. A leading bounds hint and a pure expression of byte conversions, shifts and bitwise OR must account for every byte in little- or big-endian order. The compiler checks named functions, methods on empty structs and simple forwarding wrappers across packages. At a verified assignment or return it evaluates the slice once, retains the length guard and lets SSA combine loads. Calls through `//go:noinline` declarations and builds using `-l` keep the original call. [Differential and assembly tests](wordreader_test.go) cover unaligned input and expressions with similar syntax but different effects.

The [text transformations](../../../../strings/ownership_map.go) include `Map`, `ToValidUTF8`, `TrimLeftFunc`, `TrimRightFunc` and `TrimFunc`. Mapping invokes its callback once per decoded rune and drops negative results. Repair replaces one run of invalid bytes at a time, leaving literal replacement characters intact. Each produces an owned string. Trimming borrows the input, preserving malformed bytes that survive the predicate. The reverse pass visits only the suffix left by the forward pass.

The [comparison](callbackstring_test.go) checks returned bytes and predicate order for every pair of input bytes. The [normalization workload](testdata/compat/maphash.go) sends a three-byte key over an unbuffered channel to a hashing worker. The [allocation trace](ledger_linux_amd64_test.go) distinguishes a shortened buffer that requires a copy from a full buffer that transfers its backing allocation.

The checked [strings implementation](../../../../strings/ownership.go) supplies `Compare`, `EqualFold`, `HasPrefix`, `HasSuffix`, `TrimPrefix`, `TrimSuffix`, `TrimLeft`, `TrimRight`, `Trim`, `TrimSpace`, `Cut`, `CutPrefix`, `CutSuffix`, `Index`, `LastIndex`, `Count`, `Contains`, byte and rune searches and searches for any rune in a set. Its functions use ordinary checked Go. The package also supports `Replace` and `ReplaceAll`. A negative count replaces every match. For an empty pattern, a range loop finds UTF-8 boundaries and the original bytes are copied verbatim, including malformed encodings. The result owns independent storage. Even an unchanged nonempty result is copied. The [frame verifier](fixedaudit.go) identifies the saved snapshot and requires the scratch space to be released before return. [Mapping traces](snapshot_linux_amd64_test.go) check that the result survives until the caller finishes using it.

The search loop filters candidates by one byte and uses a rolling hash when the filter is ineffective. Equality always checks the actual bytes. The [tests](stringssearch_test.go) cover colliding hashes, overlapping matches, malformed UTF-8, every byte value, worker calls and mutable source buffers.

[Window proofs](window.go) use a stable range key and length comparison to check both endpoints of `s[end-len(t):end]`. A dynamic two-index slice requires the facts `0 <= lo`, `lo <= hi` and `hi <= len(s)` on the same path. The last comparison alone cannot justify reading `s[hi]`. The proofs also cover forward and reverse indexing on the same header and guarded prefixes and suffixes. The compiler refuses to reuse a fact about an overwritten key, a shortened source or a view of another length.

A parser can advance its borrowed input with `b = b[8:]` or `b = b[8:len(b):len(b)]` after establishing `len(b) >= 8`. The [checker](advance.go) follows each path through the loop, including every `continue` that reaches a post statement. The caller retains the allocation base. Advancing a local owner or a parameter with stored loans is rejected. A single-call forwarding function can propagate the callee's minimum length to its own callers. [Parser tests](advance_test.go) · [Word scanner](testdata/bench/scan/main.go)

The checked [encoding/binary source](../../../../encoding/binary/zownership.go) includes the original byte orders, varint decoders and signed append wrapper. Run `go generate encoding/binary` after changing their definitions. Direct calls to `AppendUint16`, `AppendUint32` and `AppendUint64` on the little, big and native byte orders can extend the caller’s local slice. The [encoders](../../../../encoding/binary/ownership.go) handle the first nine groups of seven bits and at most one remaining bit. The checked calls to `PutUvarint` and `PutVarint` require a destination of length at least `MaxVarintLen64`, even for short encodings. `AppendUvarint` and `AppendVarint` can grow a nil destination under the same rules as other append helpers. The [tests](byteorder_test.go) check regeneration, fixed-width reads and writes, short destinations, signed and unsigned extremal values and transitions between encoded lengths. Stream and reflection APIs remain unsupported.

A [length contract](prefixcontract.go) recognizes an exported function or supported method starting with `_ = b[k]` for a constant index into its first slice parameter. The caller must prove at least `k+1` elements in the argument's current length. A guard such as `if len(b) < 4 { return 0 }` can establish this fact before `binary.BigEndian.Uint32(b)`. Capacity alone is insufficient. The compiler rechecks direct references after lowering, rejects unverified calls and retains a defensive check at entry. [Contract tests](prefixcontract_test.go) exercise local and imported calls.

A decoder returning a fresh pointer can inherit the input requirement of its first unconditional read or record initializer. For a read on `b[k:]`, the compiler adds the constant offset to the required width and takes the maximum across fields. The [archive](summary.go) carries both the length and the fresh result. For example, a record initialized with `binary.BigEndian.Uint32(b)` and `binary.BigEndian.Uint16(b[4:])` requires six bytes. A [guarded decoder](prefixcontract_test.go) can handle shorter inputs separately.

The [driver](../../../go/internal/load/ownership.go) collects possible uses of each dependency across all importers. File-local import names, dot imports and build overlays participate. When an archive is shared with the runtime, its request set includes uses from implicit importers. The sorted requests enter both the build cache key and the compiler import configuration. A method name may occur in a file that does not import its receiver type. The driver collects exported selectors across the calling package and records possible method names separately from package identifiers. This can conservatively select unrelated methods of the same name. Standalone libraries keep all their functions.

The driver visits importers first. In a checked dependency it [follows local references](../../../go/internal/load/ownershipbody.go) from requested functions and methods, signatures and initializers. A package function and a method with the same name have distinct roots. The [syntax index](../../../go/internal/load/ownershipbody.go) separates package selectors from potential method calls. A local binding can make a selector ambiguous inside its declaration. The driver then keeps both the package reference and every possible method with that name. A binding in another function cannot change this decision. Methods on generic receivers and possible implementations of the built-in error interface stay live. A [helper in another package](../../../go/internal/load/ownershiptemplate.go) can select a method indirectly. When a new selection reaches a previously unused body, the driver follows its imports and repeats until there are no more bodies to visit. It keeps syntax for at most one package at a time. [Driver tests](../../../go/internal/load/ownership_test.go) cover method calls that add further requests through other helpers.

A call such as `bridge.Get().Read()` can select a method in a package imported only by `bridge`. The [loader](../../../go/internal/load/ownershipresult.go) follows named results, aliases, embedded fields, exported field selections and container elements back to possible receiver declarations. It combines selectors from each caller with those reached by forwarding arguments to other functions. Selecting a body only makes it available for checking. The [compiler](method.go) verifies the original receiver, method declaration, checked signature and ownership summary before calling it.

For example, the caller of `bridge.Get().Delay.Milliseconds()` can
use the method without importing the package that declares `Delay`'s
type. The driver keeps a pending dependency for the field until it
sees a possible selection of `Delay`. A later method request can reach
an earlier result, even across a cycle. Once requests stop changing,
the driver removes method names that a package does not declare from
its archive key. This allows a change to a caller's local method name
to reuse unrelated dependencies. [Graph tests](../../../go/internal/load/ownershipresult_test.go)
check selector propagation independently of type checking. An
[executable test](exposure_test.go) changes an indirectly selected
method to introduce overlapping mutable borrows and requires rejection
without clearing the build cache.

An instantiated generic function can also name a dependency of its declaring package. Each importing package checks the body against the original function and its exported effects. An inferred borrow of a field still needs a live source and a matching offset in the actual layout. A final static error after plain values uses the same text and identity slots in each copy. [Cross-package tests](transitive_test.go) change a read to a write without changing the API and verify that a cached caller with aliased arguments is rejected.

A function used as a value counts as a reference. Go type-checks even unreachable functions. Most dependencies export all signatures. When the [compiler](../noder/ownershipselect.go) can omit whole declarations while removing an import, the driver requests signatures for names referenced only by unused bodies. A concrete function can supply its signature without emitting code or a summary. A live reference from any importer requires the implementation. [Archive checks](dependencyselect_test.go) verify that an omitted function still participates in type checking and cannot authorize a call. Generic functions can require their bodies for instantiation. Method signatures always survive. Ambiguous names keep the possible target. The driver associates function directives with declarations by token position, even across blank lines and line directives. A directive keeps the associated body without keeping unrelated siblings. A linkname directive also keeps the named local declaration in another file. If the driver cannot identify the declaration unambiguously it retains the entire package. The compiler still checks the selected references. A [cache test](dependencybody_test.go) switches the caller between two paths through an intermediate package and checks initialization order and rejection of an unsupported call.

The [compiler](dependency.go) type-checks the package and follows local references from requested exports, initializers, selected methods, wrappers and instantiated functions. For an interface call, the compiler compares the method name and the Go signature, including variadic parameters. It ignores the receiver because a method may be promoted through embedding. A second call with a different signature can select additional bodies. [Selection tests](dependencybody_test.go) cover both call orders and cache reuse. It also [retains helpers used by generic bodies](../noder/ownership.go) that can be instantiated later. An omitted function has neither machine code nor an ownership summary. Even a scalar call needs a summary across packages. A private pointer-free array can have a constant initializer. Taking a slice of that package array remains unsupported. See the [archive and cache tests](dependency_test.go).

For a dependency with an unsupported import, [declaration selection](../noder/ownershipselect.go) can also omit unreferenced package functions before encoding their generic bodies. It retains all method signatures, initializers and variable declarations. It can omit an unused concrete method body. A selector on a file import that cannot be shadowed identifies a package member. For a concrete method selection the compiler follows the declaring method identified by the type checker. Both compiler walks apply the same signature rule to concrete interface calls. The writer keeps same-name candidates when a generic declaration may still have free parameters. The IR walk keeps uncertain matches involving compiler shapes. Package function requests retain their implementations. An untyped method selector can match unrelated receivers. The IR filter retains possible [checked method contracts](methodsummary.go), including error signatures that still need inference. It preserves incompatible signatures for type checking. An imported method without a checked entry cannot be called. A direct local reference always keeps its exact target. An [archive test](dependencyselect_test.go) checks that an omitted method still satisfies a constraint but cannot be called without a summary. An unused generic function is absent from the resulting archive. A stale caller cannot instantiate it. The existing rules for `unsafe` and, in the standard library, the bootstrap dependencies `runtime` and `internal/race` still apply. Removing an import gives checked code no permission to call its APIs.

### Floating-point data on the wire

The [vector service](testdata/tcpbench/vectors.go) reads pairs of big-endian
binary64 coordinates using `bufio.Reader.Peek` and `encoding/binary`. It
copies both numbers before discarding the view. Each full frame gets a
JSON response with the rounded distance and a validity flag. A partial
frame at EOF counts toward the input bytes and produces no response.
Run the [load test](testdata/tcpbench/measure.py) with
`--vectors --handlers --snapshots`. Passing this reader to `io.ReadFull`
still requires a proof for forwarding a record containing an interface.

The [driver](../../../go/internal/load/ownership.go) selects the portable
Go implementations from `math`. The compiler [checks the signatures](float.go)
of the four IEEE 754 bit conversions and uses the same [scalar operations](word.go)
as channels. No `unsafe` import or assembly permission passes to the
caller. The [tests](mathbits_test.go) include signed zeros, subnormals,
infinities, NaN payloads and invalid declarations.

When a worker uses a [compiler intrinsic](../noder/ownershippoll.go),
its original symbol identifies the machine operation. Copying the
fallback body into the caller under a fresh name would lose this identity.
The linker still checks all calls that survive code generation.

Support is per function. A full package build checks the panic paths in
the unused architecture stubs. Other open cases include table selection
through pointers, large-argument trigonometric reduction, branches in
`Gamma` and the recursive call in `Pow`. As with other architectures,
portable math implementations can round differently from assembly.
The wire format tests compare the exact transmitted bytes.

### Network endpoints

The checked build of `net` uses the [upstream declarations](../../../../net/ipsock.go)
for `JoinHostPort` and `SplitHostPort`. The [source generator](../../../../net/genownership.go)
keeps address operations and interface declarations separate from
resolver and socket initialization. Run `go generate net` after updating
the upstream sources. `TestNetworkSources` checks the generated file.
The ordinary package keeps its platform files and runtime declarations.

The [endpoint service](testdata/tcpbench/endpoints.go) reads a stream
of addresses from each accepted connection, reassembles valid ones
and writes JSON strings. Its error path tests for nil. The compiler
rejects inspection of an unrepresented error payload. The service uses
the existing syscall transport. These address operations do not provide
`net.Listen`, a resolver, `net/netip` address interning or an HTTP server.

### Path components and byte searches

The [driver](../../../go/internal/load/ownership.go) resolves imports of
`internal/bytealg` and `internal/stringslite` by standard packages outside
the runtime to checked Go code. [Byte searches](../../../../internal/byteview/bytealg/search.go)
share the implementations used by bytes and strings. [String helpers](../../../../internal/byteview/stringslite/strings.go)
can use strings directly outside the runtime bootstrap cycle. Each
implementation has a distinct import path and build action. Runtime
packages keep their native archives, initialization and CPU dispatch.
Ordinary builds retain their original import graph.

The [path tests](searchendpoint_test.go) exercise upstream `path.Split`,
`path.Ext`, `path.Base` and `path.IsAbs`. The [TCP service](testdata/tcpbench/paths.go)
accepts newline-delimited paths, including malformed UTF-8, and returns
the byte offsets of the file name and extension with an absolute-path
flag. It borrows views of each input through JSON encoding and releases
the input at the end of the iteration. Repeat the comparison with
`python3 testdata/tcpbench/measure.py --paths --handlers --snapshots --rounds 7 --procs 4 --clients 8 --rebuild`.

Support depends on the argument's lifetime. In particular `path.Base`
can select a static string or a view of a reassigned input. Passing a
locally allocated string to it still fails the retention check. The
mutable lazy buffer in `path.Clean` and error handling in `path.Match`
remain open. A successful build of a caller using one path operation
does not certify the whole package.

### Method selection across packages

An imported helper can call methods on values that came from the
caller. For example, a JSON encoder takes an `io.Writer` when it is
constructed. An unrelated package may also define `Write` even if
the caller only uses its checksum function.

The [argument analysis](../../../go/internal/load/ownershiparguments.go)
combines the possible sources across live calls. It follows copies to
their declared types and checks the components of named values. For
a method called on a fresh record, the sources include arguments to
both the constructor and the method. A local method selected this way
can make further imports live. A shared constructor result, a receiver
with additional uses or an unresolved component keeps the broader
search. The [archive test](dependency_test.go) changes just the source
of the writer and checks that its implementation becomes required.

The [batch service](testdata/tcpbench/digest.go) uses this analysis
to combine `bufio`, `json.NewEncoder` and `xxhash.Sum64` on real TCP
connections. Each handler reads newline-delimited JSON up to the
client's half-close and replies with counts and a checksum. It uses
the existing [listener and shutdown protocol](testdata/tcpbench/handlers.go).
The Python client checks exact response bytes using the system
`libxxhash.so.0`. The Go module requires `github.com/cespare/xxhash/v2`
v2.3.0. From this directory set GOROOT and STOCK to the fork and
reference toolchain roots and run the following on Linux/amd64.

```sh
python3 testdata/tcpbench/measure.py --digest --handlers --snapshots \
    --connections 1024 --clients 8 --procs 4 --rounds 5 --rebuild
```

A selector can name different methods in the same archive or in
different imports. For example, a program can read from a
`bufio.Reader` and call `WriteRune` on a `strings.Builder`. Only the
builder's method is required by that call. The [Latin-1 service](testdata/tcpbench/latin1.go)
combines this pattern with a streaming JSON encoder. Run
`python3 testdata/tcpbench/measure.py --latin1 --handlers --snapshots`
with GOROOT and STOCK set to the fork and stock toolchains.

The [loader](../../../go/internal/load/ownershipreceiver.go) records
the receiver of a direct call or method expression when the binding
and declaring type can be identified. It resolves these requests
after reading the declarations in all packages. A qualified request
such as `Builder.WriteRune` follows that method's own calls, result
types and interface operations. A name such as `.WriteRune` keeps
every candidate. Ambiguous or shadowed bindings, interface receivers,
aliases and promoted methods still use the conservative search.

[Declaration selection](../noder/ownershipselect.go) checks the
declaring receiver after type checking. The [compiler](dependency.go)
also resolves local references and checks method contracts before
lowering calls. A request cannot supply a missing implementation,
remove an initialization effect or authorize an unchecked call.
[Tests](dependencyreceiver_test.go) cover a dependency referenced by
only one of two same-named methods and the change in required code
when its caller switches receivers.

### Sharing an archive with an implicit importer

The runtime can require code that the ownership entry point never executes.
For example, compiling the standard runtime requires float formatting,
even when a checked caller only parses integers. The [build plan](../../../go/internal/load/ownershipbootstrap.go)
can give implicit runtime importers a private copy of a standard Go package
that imports `unsafe`. The compiler keeps runtime restrictions and disables
inline exports from that copy. The import map and archive identities participate
in the build cache. Application imports still name the original checked package.
Explicit library builds, selected source sets, assembly and linkname dependencies
keep a single archive.

The private archive must disappear during dead code elimination. The
[linker](../../../link/internal/ld/ownership.go) rejects surviving code and
data references. The [integration test](errorcode_test.go) adds a live
runtime call and a read of mutable state in separate overlays and requires
both links to fail. No code in a checked package may use the private copy.

When a single checked archive also serves the runtime, the driver must retain every declaration the runtime can use. A method can be selected in a different file from the import that supplies its receiver. The [driver](../../../go/internal/load/ownershipimplicit.go) caches these unconditional requests as sorted names in the Go build cache. The key includes the selected source bytes, file boundaries, raw imports, resolved package paths and names, and which paths refer to the same package. The scan reads through Go's overlay filesystem. A miss or undecodable entry triggers a fresh scan. Incomplete input disables pruning.

Only implicit importers have an unconditional set of requests. The driver still recomputes live bodies, method selections and initialization effects for checked packages in the current build. The compiler checks each proposed omission. The [cache tests](../../../go/internal/load/ownershipimplicit_test.go) change package identities and same-size sources between calls.

### Imports used only for type checking

A library may call another package only in functions that the command never uses. For example, a generic reader can live alongside a helper that depends on platform-specific memory layouts. The [driver](../../../go/internal/load/ownershipimports.go) waits for the union of caller and method requests to stabilize. It propagates possible initialization effects from dependencies to importers, then follows live imports from each build target. A blank or dot import, a reference in a retained signature, or any other live path keeps the dependency checked. The driver keeps dependencies with an explicit init function or a potentially executable variable initializer anywhere in their import graph. It can recognize literal expressions, arrays and slices of static values, and a function literal stored without calling it. Array and slice keys must be constants in valid Go. Calls, identifiers used as values, indexing and receives still require a checked import. Even an identifier spelled `true` can be shadowed. [Initialization checks](../../../go/internal/load/ownershipimports_test.go) and [cache reuse](typeonly_test.go) cover these decisions.

A private named interface can mention methods that would keep unrelated
implementations live. The [body traversal](../../../go/internal/load/ownershipbody.go)
requests those methods when a retained declaration first uses the
interface name. Explicit selectors, interface conversions and embedded
interfaces still contribute their own dependencies.

An archive used only for type checking can have an initialization task
solely because it depends on the bootstrap runtime. In that case the
driver requests an initialization proof in the import configuration.
After static initialization, the [compiler](../pkginit/init.go) verifies
that the task has no function to execute and that each prerequisite is
the standard library's direct runtime dependency or has the same proof.
The ordinary task and its ordering edges remain intact. The compiler
writes the proof to the private export data of the requested archive.
A missing proof keeps the task mandatory. The importer independently
checks the retained declarations before removing an import.

For example, the complete upstream `sort` package imports
`internal/reflectlite` in `slice.go`. Calls to `sort.Ints` and
`sort.Search` can type-check that file without linking its reflection
operations. A live call to `sort.Slice` still requires checked reflection.
[Archive and cache tests](typeonly_test.go) cover that transition and
the effect of adding a direct or transitive initializer.

The driver tracks a free function’s signature and body separately. An unrequested free function can be the only declaration naming an import in a parameter, result or type constraint. Its signature still has to type-check. An importer that needs the declaration, even inside an omitted body, restores the signature and its dependencies. All method signatures remain live so the method set cannot change. [Tests](typeonly_test.go) switch between these cases with a shared build cache and check that an invalid parameter type still fails.

A generic package function can be unreachable even when another function in the same package is instantiated. The driver follows calls, function values and references in retained declarations through the same local call graph. A request for just a generic signature also keeps its body because the importer may need to instantiate the function to type-check its source. The driver repeats the traversal if a later importer adds a request. Methods on generic receivers remain live.

[TestGenericDependencyGraph](typeonly_test.go) builds a generic reader in a package whose unused generic helpers refer to a separate package containing an unsafe pointer. It changes the selected function, adds an initializer, takes a function value and requests an instance from an unused importer declaration. Each of those changes keeps the dependency. Restoring the reader alone permits type-only use again with the same build cache.

The compiler still needs export data to check the original source. For a detached subgraph the driver can build ordinary archives as type-checking inputs. A [selected source set](../../../go/internal/load/ownershipimports.go) keeps its checked compilation contract even below a detached edge. For example, the compiler supplies atomic operations used by synchronization primitives. An ordinary archive cannot implement these declarations. It records the proposed removals in the importing package’s action ID and import configuration. The [compiler](../noder/ownershipselect.go) checks all retained references before folding constants and verifies that the imported package has no Go initialization task, including tasks inherited through imports. Failure of either check rejects the build. A successful removal drops the import from both the exported package and the object’s dependencies. The linker still requires a checked archive for every retained application import.

[Integration tests](typeonly_test.go) change a generic caller and a transitive initializer while reusing the cache. They also supply incorrect removal requests directly to the compiler. A [separate path model](../../../go/internal/load/ownershipimports_test.go) checks the two graph traversals against recursive enumeration.

In a closed executable build, the compiler can also omit a [dependency variable](dependency.go) that has only its implicit zero value and no retained references. Explicit library builds check the whole package. [Archive and cache tests](dependency_test.go) change the selected exports without changing the library.

An exported function variable with no initializer and no retained local uses can serve as a write-only registration slot. For example, a dependency may declare `var Hook func(int) int` and an importing package may assign `hook.Hook = apply` in `init`. References inside generic functions and methods count as uses even when another package instantiates the body. The defining package records the absence of storage in its checked archive. An importer can remove the store only for a direct assignment of a local function or a function literal with no captures. Calls that construct a callback, addresses, conditional stores and all reads remain unsupported. Each importer checks this restriction, including sibling packages and callers using previously built archives. Other initialization statements still run in order. Rebuild checked archives made before v175.

The compiler can skip an [unused package initializer](initpure.go) when its typed expression consists of supported literals and static references or calls a local constructor that simply returns such a value. This includes a pointer to a struct holding a function value, converted to an interface, and a zero-initialized allocation of a checked pointer-free type. An initializer such as `new(f())` still needs evaluation of the argument. A constructor may name intermediate values with short declarations. Each right-hand side must be inert and may use only parameters, earlier bindings and supported static references. Nested local constructors can share a proof of the same function body. The compiler checks every argument at each call site, including ignored arguments. A recursive dependency cannot supply its own proof. [Initializer tests](initpure_test.go) cover nested constructors, effects and cycles. A reference from retained code, package initialization or a generic body keeps the variable live. Calls with effects, indexing, dereferencing, type assertions and possible panics still require a checked implementation. No user-written `init` function is skipped.

A [private lookup table](dependency.go) can hold a pointer-free array initialized with constants. Checked code, including worker code, can read scalar projections and range over scalar elements. The checker rejects indexed writes and escaping addresses. A scalar array can also supply a temporary slice as described below. [Index checks](extent.go) use unsigned widths, constant shifts and nonnegative masks to prove a bound independently of SSA. A stable range key can also serve as a nonnegative shift count even when the count exceeds the operand width. [Tests](table_test.go) cover standard library bit operations and invalid accesses.

### Borrowing a package array

A private, zero-initialized or constant-initialized array of integers, booleans or floating-point values can supply a slice to a direct synchronous reader. The [table check](scalartable.go) proves the lower, upper and capacity bounds from constants or defaults. The callee sees the original length, capacity and non-nil slice, even for a zero-length array. A full slice expression such as `table[1:3:4]` keeps its explicit capacity.

All uses are checked. For an address-taken array only initialization, scalar reads, length and capacity queries and these immediate arguments qualify. The call must have a fixed signature without a receiver and return only scalar or small pointer-free results, if any. The [write analysis](effects.go) follows forwarding calls. The [final audit](atomic.go) requires a read-only summary for every argument position that uses the table. A saved slice header, a returned view, a deferred call and a direct launch with a borrowed slice are rejected. A worker can call the reader itself because the immutable array has program lifetime.

The [index proof](rangecontract.go) uses zero as the minimum for an unsigned integer when a dominating comparison supplies a representable upper bound. Narrowing and signedness changes cannot establish the bound on the original value. [Tests](rangecontract_test.go) include negative conversions, overflow and reassignment. The [hashing example](testdata/compat/dispatchhash.go) combines constant slices, worker branches, imported readers and transfer of the resulting heap objects.

A [read-only lookup](frozenlookup.go) can return a pointer into a package slice or nil. The compiler follows aliases and parameter forwarding back to a statically initialized slice of pointer-free rows. All incoming arguments must meet that condition. The caller must check the result in the same if statement that declares it. The non-nil arm may use scalar projections and pass the pointer to a read-only helper. Taking ownership, writing through any path, capturing a result or accessing a missing row is rejected. This is a private specialization. A dependency cannot export one of those helpers or expose the table to another package.

These rules support the standard [Unicode tables](../../../../unicode/letter.go), including simple folding, upper, lower and title case. A [private array index](privateindex.go) can rely on a caller interval only if every reference to the helper is a verified direct call. The [UTF-8 decoder](../../../../unicode/utf8/utf8.go) also uses a packed width field. The [width check](tablewidth.go) considers every byte allowed by the branch, including a possible zero width.

The unmodified [unicode/utf16.Decode](../../../../unicode/utf16/utf16.go) can return a new owned rune slice. Its private helper grows the original allocation and consumes a second word only after a length guard. The [decoder test](slicetail_linux_amd64_test.go) checks nil input, malformed sequences, every single word and all valid surrogate pairs. This proof does not cover `utf16.Encode`.

The validators advance a copied parameter through checked suffixes. The [control-flow check](advance.go) replays each advance on all paths. A [generic word reader](genericread.go) can be expanded at an individual call with an eight-byte length proof, leaving the shared instantiation intact. A temporary keeps the read ahead of any following mutation. [Case-insensitive equality](../../../../internal/byteview/fold.go) compares ASCII bytes up to the first non-ASCII byte in either string. The remaining operands can advance by different widths. [Differential tests](unicode_test.go) exercise malformed encodings, case orbits with more than two members and unaligned word reads.

A private map of constant integers, booleans or strings keyed by integer
or string constants can support single-result and comma-ok reads and
`len`. The [compiler](CHECKING.md#constant-map-lookups-and-scan-bounds)
must see every access and prove the initializer runs before any read.
Mutable maps, aliases and iteration need separate storage and lifetime
analysis.

Executable and library packages can declare [private lookup tables](frozen_test.go) with statically initialized slice data. Every alias must remain read-only, including aliases passed to helpers and read concurrently by workers. A variable in a directly built package must be unexported. Iteration may copy a small pointer-free row into a fresh variable. Mutating the copy leaves the original row unchanged.

A closed build can also retain [immutable package data](frozen.go) in the form of a pointer to a record of scalars and slices of pointer-free elements. For example, a private lookup helper may take several tables whose rows have different lengths and offsets. The compiler checks each offset against its own table. Every argument at a specialized call must have known provenance. These facts stay local to the package. The checker follows writes through other functions and rejects modifications, retained pointers and calls with unknown sources.

A division or remainder by a field of a table row requires a proof across every possible row. A gap or a missing field may supply zero. If every field value is the same nonzero integer, the optimizer can replace a subsequent load of that field with the constant. It preserves evaluation of the original index and the row binding. The [table tests](frozen_test.go) compare nine Unicode classifiers with ordinary Go over all 1,114,112 code points. The [column fuzzer](frozen_internal_test.go) compares the inferred facts with an independent set of field values.

The [digit workload](testdata/bench/digits/main.go) visits the Unicode range once per process. Each measurement used 51 alternating executions per mode pinned to a single CPU at GOAMD64 v1. The first two runs overlapped compiler suites. The final run started after those suites stopped. Compilation time covers the main package with its dependencies already compiled.

| Run | Mode | Median compiler ms | Median wall ms | p95 wall ms | Median CPU ms | Median peak KiB | Code points/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| [Before constant folding](testdata/bench/results/linux-amd64-v14-digits-before.json) | Ordinary | 15.21 | 17.26 | 38.76 | 10.39 | 1,700 | 64,541,177 |
| Before constant folding | Ownership | 15.17 | 19.30 | 46.51 | 10.68 | 24 | 57,727,712 |
| [After folding under load](testdata/bench/results/linux-amd64-v14-digits-loaded.json) | Ordinary | 11.43 | 11.88 | 30.75 | 9.43 | 1,688 | 93,776,430 |
| After folding under load | Ownership | 10.17 | 11.27 | 33.83 | 8.61 | 24 | 98,826,259 |
| [After the suites](testdata/bench/results/linux-amd64-v14-digits-idle.json) | Ordinary | 10.37 | 11.93 | 24.76 | 10.30 | 1,688 | 93,371,093 |
| After the suites | Ownership | 10.17 | 10.86 | 20.69 | 9.36 | 24 | 102,588,044 |

In the digit-only program the stride is always one. The optimized range searches emitted no division instructions on this host. Differences in load between runs prevent isolating the effect of that optimization. The checked executable uses a smaller runtime and omits unused package data. Neither memory nor timing differences measure the cost of collection alone.

The [library qualification run](testdata/compat/linux-amd64-v137-results.json) accepted 176 of 177 programs, including generic slice filters, binary searches and string and byte readers, stateless writers, generic recovery, parallel moves, worker reads, caller-provided buffers, stream copies, optional methods, slice and string splitting, generic lists of owners, loop-local selections, worker groups, binary encoders and third-party hashing. All 177 ordinary binaries matched the official release. The [hash comparison](testdata/compat/measure.py) checks nil input and an aggregate checksum over 32,776 slices at eight offsets, including every length from 0 through 4,096. The [bounds proof](window.go) compares each width against the remaining capacity before adding it to an offset.

The [parallel hash comparison](testdata/compat/subrangehash.go) partitions 128 inputs between pairs of children. Each child transfers an owned digest. Main builds a generic list, consumes the nodes and compares the sum and XOR of the results with a sequential computation. The order of arrival can vary.

The rejected program compares the result of `uuid.MustParse` with `uuid.NameSpaceDNS`. In [github.com/google/uuid v1.6.0](https://github.com/google/uuid/blob/v1.6.0/hash.go), the namespace itself requires a package initializer that calls Must and Parse. Importing the package also brings in network, time and operating system dependencies. Checked builds reject unsupported initializers, unsafe imports and worker launches in this graph. Dropping package startup just because main calls a single parsing function would change Go semantics.

On v141, the ordinary Linux/amd64 build with cgo disabled listed 123 packages including `github.com/google/uuid`. Running the resulting program with `GODEBUG=inittrace=1` showed initialization in 42 packages, including `crypto/rand`, `encoding/json` and `net`. The trace showed allocations in both `encoding/json` and `net`. The ordinary linker retained all four namespace variables and the package initializer. This matters even though the comparison reads only one namespace.

The checked package list contained 120 packages. The build reported failures in 15 before it could check all importers. Examples include package state in `crypto`, an unsafe import in `internal/abi`, an intrinsic in `crypto/internal/constanttime` and a worker launch in `internal/singleflight`. A complete solution must preserve initialization order and effects, including the lifetime of published values. These counts describe the dependency graph for this program and toolchain.

A subsequent comparison on Linux/amd64 used separate, empty build caches on either side of the [intrinsic change](CHECKING.md#compiler-intrinsics). The standard package `crypto/internal/constanttime` compiled in ownership mode. The `uuid.MustParse` build still failed in 14 packages. The list of diagnostics can grow as more dependencies compile and their importers become reachable.

The 230 benchmark programs passed in checked mode at all four GOAMD64 levels on a v4-capable host. All 920 ordinary builds matched Go 1.27.5 byte for byte. Five further ordinary programs exercised typed atomics, higher-level synchronization, joined errors, byte I/O and file metadata at each level. The comparison script checks these separately. The reports record executable digests and checked startup symbols. These tests do not qualify other operating systems or architectures.

[GOAMD64 v1](testdata/compat/linux-amd64-v137-results-v1-benchmarks.json) · [v2](testdata/compat/linux-amd64-v137-results-v2-benchmarks.json) · [v3](testdata/compat/linux-amd64-v137-results-v3-benchmarks.json) · [v4](testdata/compat/linux-amd64-v137-results-v4-benchmarks.json)

The [string search workload](testdata/bench/search/main.go) searches a 4,096-byte snapshot 8,192 times. Each search must match the final nine bytes. This exercises the short-pattern filter with many false starts on the first byte. The [51 alternating samples](testdata/bench/results/linux-amd64-v22-search.json) ran after the compiler suites on CPU 4, with `GOMAXPROCS=1` and `GOAMD64=v1`. Compiler time covers the main package alone. Wall time includes startup. Peak RSS is sampled.

| Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | Median peak KiB | Bytes/s |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Ordinary | 10.29 | 8.93 | 16.31 | 7.65 | 1,660 | 3,755,711,112 |
| Ownership | 9.99 | 11.79 | 15.08 | 10.44 | 56 | 2,845,295,153 |

The checked executable used less resident memory on this host. Its portable search loop took 32% longer by median wall time and used more CPU time than the optimized standard library. The p95 values are close enough that more samples would be needed to draw a conclusion about tail latency.

Reproduce with `GOMAXPROCS=1 GOAMD64=v1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --samples 51 --workload search`.

Set traversal had the largest measured gain, with 2.84 times the ordinary throughput. Recursive unwinding remained a regression. Median wall time rose by 52% and CPU time by 61%, despite a smaller sampled resident set. Replacement had a 3% lower median wall time and a 5% higher p95. The [trace test](snapshot_linux_amd64_test.go) verifies the extra guarded main stack used by both builds of the checked replacement fixture. These short processes include startup costs. A service with persistent state can have a different profile.

For a one-byte delimiter, [strings.Replace](../../../../strings/ownership.go) scans the input bytes directly, including possible matches inside a UTF-8 sequence. The [alternating comparison](testdata/bench/results/linux-amd64-v28-rewrite-comparison.json) used the v27 and v28 ownership toolchains with the same replacement workload. Median wall time moved from 14.12 to 13.60 ms and p95 from 21.79 to 20.80 ms. Process CPU time fell from 12.09 to 11.34 ms. Both median sampled peaks were 48 KiB. Compiler time increased from 11.45 to 13.28 ms. These measurements compare whole builds and do not isolate the scan from other changes.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --baseline-ownership-go "$V27/bin/go" --workload rewrite --samples 51
```

The [pipeline](testdata/bench/pipeline/main.go) and [pointer queue](testdata/bench/queues/main.go) use inline channel slots. The [six-way select](testdata/bench/wideselect/main.go) uses a separate table. For each workload the first pair compares ordinary Go with ownership mode and the second compares two ownership revisions. Each pair alternated 201 samples per mode, including startup. Rates count completed iterations as defined in [measure.py](testdata/bench/measure.py).

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Median peak KiB | Units/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [pipeline](testdata/bench/results/linux-amd64-v42-ordinary-pipeline.json) | Ordinary | 29.76 (29.544–29.942) | 33.40 | 46.13 | 27.57 | 91.8 | 1,660 | 6,721,484 | 10.53 |
| [pipeline](testdata/bench/results/linux-amd64-v42-ordinary-pipeline.json) | v42 | 15.65 (15.590–16.059) | 19.48 | 25.72 | 14.34 | 89.5 | 104 | 12,780,592 | 9.82 |
| [pipeline](testdata/bench/results/linux-amd64-v42-previous-pipeline.json) | v41 | 15.53 (15.492–15.563) | 17.25 | 21.14 | 14.05 | 90.5 | 112 | 12,876,275 | 10.54 |
| [pipeline](testdata/bench/results/linux-amd64-v42-previous-pipeline.json) | v42 | 15.65 (15.555–15.718) | 18.07 | 20.70 | 14.27 | 89.9 | 104 | 12,780,447 | 9.91 |
| [wideselect](testdata/bench/results/linux-amd64-v42-ordinary-wideselect.json) | Ordinary | 25.77 (25.595–26.009) | 31.72 | 50.61 | 23.53 | 89.4 | 1,632 | 3,815,110 | 12.14 |
| [wideselect](testdata/bench/results/linux-amd64-v42-ordinary-wideselect.json) | v42 | 11.02 (10.977–11.075) | 13.81 | 16.60 | 9.75 | 87.3 | 148 | 8,923,398 | 11.95 |
| [wideselect](testdata/bench/results/linux-amd64-v42-previous-wideselect.json) | v41 | 10.02 (9.918–10.308) | 12.45 | 15.98 | 8.90 | 87.0 | 152 | 9,813,286 | 12.36 |
| [wideselect](testdata/bench/results/linux-amd64-v42-previous-wideselect.json) | v42 | 10.99 (10.951–11.028) | 12.97 | 22.26 | 9.77 | 85.4 | 148 | 8,948,468 | 11.61 |
| [queues](testdata/bench/results/linux-amd64-v42-ordinary-queues.json) | Ordinary | 21.80 (21.576–21.967) | 26.40 | 31.57 | 19.86 | 90.5 | 3,756 | 12,022,866 | 10.91 |
| [queues](testdata/bench/results/linux-amd64-v42-ordinary-queues.json) | v42 | 19.90 (19.804–19.980) | 23.05 | 48.32 | 17.87 | 88.2 | 192 | 13,175,127 | 10.61 |
| [queues](testdata/bench/results/linux-amd64-v42-previous-queues.json) | v41 | 17.41 (17.373–17.453) | 19.00 | 26.12 | 15.83 | 89.1 | 196 | 15,058,221 | 11.01 |
| [queues](testdata/bench/results/linux-amd64-v42-previous-queues.json) | v42 | 19.19 (19.151–19.243) | 20.73 | 22.48 | 17.57 | 90.7 | 192 | 13,661,527 | 10.42 |

For these binaries the sum of `ownershipHandoff`, `ownershipNativeWait` and the new `ownershipChannels` in zero-initialized static storage fell from 201,288 bytes to 120,208 bytes. The report records symbol sizes from `go tool nm -size`. This measures reserved address space for those structures. The peak RSS column measures the whole process and includes any dynamically allocated table.

Against v41, median process time rose by 0.8% for the pipeline, 9.7% for six-way select and 10.2% for the pointer queue. Median peak RSS fell by 4–8 KiB. Against ordinary Go all three workloads had lower median CPU time and elapsed time. The queue had a higher p99 at 48.32 ms versus 31.57 ms. The costs of table lookup and cache locality need further measurement.

Run these measurements with `BASELINE_GO` pointing to the v41 build and `CURRENT_GO` to v42.

```sh
unset GOROOT
export GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1
for w in pipeline wideselect queues
do
    taskset -c 4 python3 testdata/bench/measure.py "$CURRENT_GO" --workload "$w" --samples 201
    taskset -c 4 python3 testdata/bench/measure.py "$CURRENT_GO" --workload "$w" --samples 201 --baseline-ownership-go "$BASELINE_GO"
done
```

The [read loop](testdata/bench/readloop/main.go) alternates between two implementations of `io.Reader` over 1,048,576 calls, returning `io.EOF` one quarter of the time. The channel workloads measure the cost of slot lookup. The parser and paired token workloads exercise the error return convention. Each comparison alternates 201 samples per build mode. Intervals cover median process wall time with 95% confidence. Rates use the work units in [measure.py](testdata/bench/measure.py).

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Median peak KiB | Units/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [pipeline](testdata/bench/results/linux-amd64-v44-ordinary-pipeline.json) | Ordinary | 32.36 (31.888–32.753) | 41.26 | 44.03 | 29.38 | 90.2 | 1,660 | 6,180,094 | 13.09 |
| [pipeline](testdata/bench/results/linux-amd64-v44-ordinary-pipeline.json) | v44 | 16.86 (16.594–17.113) | 22.09 | 44.29 | 15.05 | 86.2 | 104 | 11,860,794 | 12.27 |
| [pipeline](testdata/bench/results/linux-amd64-v44-previous-pipeline.json) | v43 | 15.50 (15.445–15.551) | 18.77 | 23.54 | 14.19 | 90.6 | 104 | 12,905,889 | 11.10 |
| [pipeline](testdata/bench/results/linux-amd64-v44-previous-pipeline.json) | v44 | 15.38 (14.929–15.437) | 17.56 | 19.63 | 13.87 | 91.1 | 104 | 13,007,832 | 10.69 |
| [wideselect](testdata/bench/results/linux-amd64-v44-ordinary-wideselect.json) | Ordinary | 24.80 (24.669–24.978) | 29.63 | 34.73 | 22.76 | 91.3 | 1,632 | 3,963,406 | 12.11 |
| [wideselect](testdata/bench/results/linux-amd64-v44-ordinary-wideselect.json) | v44 | 9.69 (9.671–9.735) | 11.90 | 16.92 | 8.68 | 88.0 | 148 | 10,140,054 | 11.79 |
| [wideselect](testdata/bench/results/linux-amd64-v44-previous-wideselect.json) | v43 | 10.88 (10.841–10.922) | 13.21 | 15.88 | 9.72 | 88.7 | 152 | 9,039,120 | 12.85 |
| [wideselect](testdata/bench/results/linux-amd64-v44-previous-wideselect.json) | v44 | 9.70 (9.682–9.766) | 11.84 | 14.02 | 8.77 | 88.1 | 148 | 10,131,680 | 12.57 |
| [queues](testdata/bench/results/linux-amd64-v44-ordinary-queues.json) | Ordinary | 22.56 (22.291–22.684) | 26.00 | 30.32 | 20.37 | 90.1 | 3,744 | 11,617,805 | 11.96 |
| [queues](testdata/bench/results/linux-amd64-v44-ordinary-queues.json) | v44 | 19.40 (19.232–19.472) | 22.65 | 30.12 | 17.36 | 89.0 | 192 | 13,511,378 | 11.69 |
| [queues](testdata/bench/results/linux-amd64-v44-previous-queues.json) | v43 | 19.85 (19.714–19.925) | 21.83 | 23.28 | 17.91 | 90.2 | 192 | 13,208,492 | 11.99 |
| [queues](testdata/bench/results/linux-amd64-v44-previous-queues.json) | v44 | 18.73 (18.681–18.817) | 20.41 | 23.31 | 17.04 | 90.6 | 192 | 13,993,250 | 11.48 |
| [errorflow](testdata/bench/results/linux-amd64-v44-ordinary-errorflow.json) | Ordinary | 15.71 (15.605–15.817) | 18.61 | 25.33 | 14.06 | 88.9 | 6,196 | 66,737,734 | 10.68 |
| [errorflow](testdata/bench/results/linux-amd64-v44-ordinary-errorflow.json) | v44 | 7.32 (7.301–7.354) | 8.65 | 11.02 | 6.30 | 86.9 | 24 | 143,193,607 | 11.65 |
| [errorflow](testdata/bench/results/linux-amd64-v44-previous-errorflow.json) | v43 | 7.89 (7.859–7.917) | 8.80 | 10.52 | 6.75 | 87.4 | 24 | 132,928,951 | 12.89 |
| [errorflow](testdata/bench/results/linux-amd64-v44-previous-errorflow.json) | v44 | 7.34 (7.312–7.363) | 8.21 | 9.43 | 6.30 | 86.5 | 24 | 142,847,042 | 12.52 |
| [recordparse](testdata/bench/results/linux-amd64-v44-ordinary-recordparse.json) | Ordinary | 2.15 (2.090–2.544) | 2.88 | 3.90 | 1.65 | 71.1 | 2,252 | 15,259,483 | 9.97 |
| [recordparse](testdata/bench/results/linux-amd64-v44-ordinary-recordparse.json) | v44 | 1.41 (1.409–1.424) | 1.54 | 1.79 | 0.68 | 49.3 | 32 | 23,169,239 | 10.54 |
| [recordparse](testdata/bench/results/linux-amd64-v44-previous-recordparse.json) | v43 | 1.42 (1.415–1.427) | 1.55 | 1.99 | 0.68 | 49.0 | 32 | 23,058,535 | 12.15 |
| [recordparse](testdata/bench/results/linux-amd64-v44-previous-recordparse.json) | v44 | 1.42 (1.418–1.432) | 1.57 | 1.80 | 0.67 | 48.5 | 32 | 23,016,376 | 11.66 |
| [readloop](testdata/bench/results/linux-amd64-v44-readloop.json) | Ordinary | 6.93 (6.801–7.062) | 7.86 | 12.39 | 5.97 | 85.6 | 1,680 | 151,386,650 | 10.78 |
| [readloop](testdata/bench/results/linux-amd64-v44-readloop.json) | v44 | 4.34 (4.335–4.360) | 5.23 | 7.29 | 3.71 | 84.4 | 24 | 241,482,570 | 11.93 |

Each adjacent pair is a separate experiment on a shared host. Against v43, median wall time fell by 10.8% for wide selection, 5.6% for queues and 7.0% for the error parser. The pipeline confidence intervals overlap. Median record parsing was unchanged at the reported precision. Queue p99 was 23.31 ms against 23.28 ms. The wide selection and queue runs measured lower median CPU time as well.

Against ordinary Go, the reader used 3.71 ms of CPU and 24 KiB median peak RSS, compared with 5.97 ms and 1,680 KiB. Its median compile time increased by 1.15 ms. Compilation also cost 0.97 ms more for the error parser and 0.57 ms more for the record parser. Pipeline p99 reached 44.29 ms against 44.03 ms despite the lower median. These process measurements include startup. The short tails and small differences need repeated independent runs before drawing broader conclusions.

Use the v43 build as `BASELINE_GO` and v44 as `CURRENT_GO`.

```sh
unset GOROOT
export GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1
for w in pipeline wideselect queues errorflow recordparse
do
    taskset -c 4 python3 testdata/bench/measure.py "$CURRENT_GO" --workload "$w" --samples 201
    taskset -c 4 python3 testdata/bench/measure.py "$CURRENT_GO" --workload "$w" --samples 201 --baseline-ownership-go "$BASELINE_GO"
done
taskset -c 4 python3 testdata/bench/measure.py "$CURRENT_GO" --workload readloop --samples 201
```

The [separate rings](testdata/bench/threadbuf/main.go) and [shared ring](testdata/bench/threadrelay/main.go) use four workers. Each first sums 1,048,576 integers, then runs 16,384 receive and send pairs. The separate rings count each worker's first send and last receive as well. The shared ring passes four owned pointers. Throughput counts transfers within the timed process, including startup, computation and shutdown. The compute and wave baselines count loop iterations. All four comparisons use CPUs 1 through 4 with GOMAXPROCS=4. The table reports 201 alternating samples per mode and 95% confidence intervals for median process wall time.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Median peak KiB | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [threadbuf](testdata/bench/results/linux-amd64-v49-threadbuf.json) | Ordinary | 3.33 (3.275–3.494) | 5.50 | 8.49 | 5.25 | 149.1 | 1,812 | 39,364,664 | 8.11 |
| [threadbuf](testdata/bench/results/linux-amd64-v49-threadbuf.json) | Ownership | 2.62 (2.565–2.679) | 3.26 | 3.87 | 5.63 | 218.7 | 140 | 50,022,363 | 6.80 |
| [threadrelay](testdata/bench/results/linux-amd64-v49-threadrelay.json) | Ordinary | 5.11 (5.002–5.311) | 7.09 | 8.27 | 9.08 | 171.2 | 1,812 | 25,655,621 | 7.13 |
| [threadrelay](testdata/bench/results/linux-amd64-v49-threadrelay.json) | Ownership | 3.45 (3.421–3.524) | 4.49 | 6.70 | 4.59 | 123.2 | 124 | 37,949,710 | 7.46 |
| [parallel4](testdata/bench/results/linux-amd64-v49-parallel4.json) | Ordinary | 15.84 (14.843–16.874) | 22.31 | 26.42 | 38.41 | 261.1 | 1,804 | 4,041,126,800 | 6.01 |
| [parallel4](testdata/bench/results/linux-amd64-v49-parallel4.json) | Ownership | 5.80 (5.668–5.996) | 10.38 | 14.80 | 18.69 | 295.1 | 124 | 11,025,048,737 | 5.94 |
| [waves](testdata/bench/results/linux-amd64-v49-waves.json) | Ordinary | 23.95 (23.395–24.518) | 29.87 | 32.39 | 77.51 | 318.4 | 1,852 | 2,801,883,953 | 7.18 |
| [waves](testdata/bench/results/linux-amd64-v49-waves.json) | Ownership | 21.53 (21.429–21.678) | 26.73 | 37.88 | 76.47 | 345.6 | 128 | 3,116,959,632 | 7.22 |

Wall time fell for all four parallel workloads. In the shared ring, the median fell from 5.11 to 3.45 ms and CPU time from 9.08 to 4.59 ms. The separate rings consumed 0.38 ms more CPU despite a lower wall time. For waves, the p99 rose from 32.39 to 37.88 ms. Median compile time ranged from 1.31 ms faster to 0.33 ms slower. The small samples at the upper tail make those percentiles especially sensitive to host scheduling.

```sh
for w in threadbuf threadrelay parallel4 waves
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --samples 201
done
```

The [direct](testdata/bench/joinedclose/main.go) and [relay](testdata/bench/joinrelay/main.go) workloads both deliver 129 unique heap owners. Four relays modify the items between transfers in the second workload. The two wide launch workloads count workers. Each process includes startup and shutdown. The table reports 201 alternating samples per mode and 95% confidence intervals for median process wall time.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Median peak KiB | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [joinedclose](testdata/bench/results/linux-amd64-v49-joinedclose.json) | Ordinary | 1.44 (1.429–1.456) | 1.71 | 3.12 | 0.69 | 49.2 | 1,828 | 89,599 | 8.46 |
| [joinedclose](testdata/bench/results/linux-amd64-v49-joinedclose.json) | Ownership | 1.43 (1.424–1.437) | 1.56 | 1.72 | 0.66 | 47.3 | 348 | 90,145 | 9.39 |
| [joinrelay](testdata/bench/results/linux-amd64-v49-joinrelay.json) | Ordinary | 1.43 (1.423–1.438) | 1.65 | 2.47 | 0.70 | 49.9 | 1,832 | 90,344 | 9.26 |
| [joinrelay](testdata/bench/results/linux-amd64-v49-joinrelay.json) | Ownership | 1.43 (1.430–1.438) | 1.52 | 1.57 | 0.85 | 60.8 | 820 | 90,017 | 10.39 |
| [widejoin](testdata/bench/results/linux-amd64-v49-widejoin.json) | Ordinary | 1.44 (1.426–1.442) | 1.64 | 2.05 | 0.83 | 56.8 | 1,828 | 179,787 | 8.57 |
| [widejoin](testdata/bench/results/linux-amd64-v49-widejoin.json) | Ownership | 2.03 (2.025–2.040) | 2.20 | 2.69 | 1.36 | 68.0 | 1,100 | 127,046 | 8.96 |
| [widegate](testdata/bench/results/linux-amd64-v49-widegate.json) | Ordinary | 1.43 (1.424–1.441) | 2.10 | 2.27 | 0.95 | 64.8 | 1,784 | 179,635 | 9.17 |
| [widegate](testdata/bench/results/linux-amd64-v49-widegate.json) | Ownership | 2.03 (2.026–2.038) | 2.65 | 4.00 | 1.55 | 71.4 | 1,536 | 126,503 | 9.42 |

Median wall time was close for the two joined pipelines. The relay used 0.15 ms more CPU. The two wider workloads cost 41–42% more median wall time and at least 0.53 ms more CPU, despite lower peak resident memory. For widegate the p99 rose from 2.27 to 4.00 ms. Each suspended worker here has a separate guarded stack mapping. Median compile time increased by 0.25 to 1.13 ms.

```sh
for w in joinedclose joinrelay widejoin widegate
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --samples 201
done
```

The [list workload](testdata/bench/linkinit/main.go) counts 65,536 detached payloads across 8,192 lists. The [control flow workload](testdata/bench/jumpframe/main.go) processes 65,536 inputs using labeled branches, case cleanup and imported state. The [meter workload](testdata/bench/meters/main.go) processes 65,536 packets, including decoding and table updates. Separate [channel](testdata/bench/recordchan/main.go) and [map](testdata/bench/recordmap/main.go) programs count 65,536 messages and 131,072 stores respectively. The other programs measure list traversal, integer keys, pending sends and sibling launches.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [meters](testdata/bench/results/linux-amd64-v59-meters.json) | Ordinary | 11.22 (11.144–11.296) | 17.73 | 20.93 | 10.90 | 95.6 | 1,736.0 (24/24) | 5,841,740 | 11.77 |
| [meters](testdata/bench/results/linux-amd64-v59-meters.json) | Stock | 11.22 (11.155–11.301) | 13.02 | 16.03 | 10.91 | 96.7 | 1,736.0 (24/24) | 5,843,566 | 12.88 |
| [meters](testdata/bench/results/linux-amd64-v59-meters.json) | Ownership | 6.55 (6.500–6.612) | 7.90 | 9.34 | 6.35 | 96.6 | 168.0 (24/24) | 10,000,614 | 11.20 |
| [recordchan](testdata/bench/results/linux-amd64-v59-recordchan.json) | Ordinary | 5.52 (5.455–5.593) | 6.65 | 7.86 | 5.25 | 94.0 | 1,664.0 (24/24) | 11,874,146 | 8.82 |
| [recordchan](testdata/bench/results/linux-amd64-v59-recordchan.json) | Stock | 5.57 (5.507–5.612) | 6.49 | 7.88 | 5.29 | 94.7 | 1,664.0 (24/24) | 11,776,352 | 10.15 |
| [recordchan](testdata/bench/results/linux-amd64-v59-recordchan.json) | Ownership | 3.68 (3.668–3.701) | 4.11 | 6.27 | 3.50 | 94.7 | 92.0 (24/24) | 17,810,830 | 8.70 |
| [recordmap](testdata/bench/results/linux-amd64-v59-recordmap.json) | Ordinary | 12.50 (12.452–12.536) | 13.65 | 14.33 | 12.17 | 97.1 | 1,992.0 (24/24) | 10,487,137 | 9.21 |
| [recordmap](testdata/bench/results/linux-amd64-v59-recordmap.json) | Stock | 12.55 (12.474–12.634) | 14.20 | 19.43 | 12.22 | 97.3 | 1,992.0 (24/24) | 10,445,585 | 10.22 |
| [recordmap](testdata/bench/results/linux-amd64-v59-recordmap.json) | Ownership | 2.85 (2.834–2.885) | 3.28 | 3.90 | 2.66 | 93.4 | 208.0 (24/24) | 45,932,582 | 9.73 |
| [linkinit](testdata/bench/results/linux-amd64-v59-linkinit.json) | Ordinary | 3.00 (2.978–3.032) | 3.43 | 5.82 | 2.71 | 90.0 | 3,216.0 (24/24) | 21,809,870 | 8.48 |
| [linkinit](testdata/bench/results/linux-amd64-v59-linkinit.json) | Stock | 3.00 (2.967–3.025) | 3.76 | 5.56 | 2.70 | 84.0 | 3,220.0 (24/24) | 21,840,550 | 9.49 |
| [linkinit](testdata/bench/results/linux-amd64-v59-linkinit.json) | Ownership | 1.12 (1.104–1.125) | 1.35 | 1.45 | 0.93 | 83.8 | 28.0 (24/24) | 58,649,993 | 10.07 |
| [jumpframe](testdata/bench/results/linux-amd64-v59-jumpframe.json) | Ordinary | 2.27 (2.247–2.291) | 2.68 | 3.21 | 2.00 | 88.0 | 2,290.0 (24/24) | 28,910,686 | 8.00 |
| [jumpframe](testdata/bench/results/linux-amd64-v59-jumpframe.json) | Stock | 2.25 (2.234–2.268) | 2.69 | 4.17 | 1.98 | 87.9 | 2,288.0 (24/24) | 29,135,956 | 8.92 |
| [jumpframe](testdata/bench/results/linux-amd64-v59-jumpframe.json) | Ownership | 0.99 (0.982–0.993) | 1.09 | 1.15 | 0.81 | 81.9 | 4.0 (24/24) | 66,501,434 | 8.20 |
| [chain](testdata/bench/results/linux-amd64-v59-chain.json) | Ordinary | 45.30 (45.085–45.453) | 51.23 | 75.31 | 44.37 | 96.6 | 19,502.0 (24/24) | 23,149,359 | 7.76 |
| [chain](testdata/bench/results/linux-amd64-v59-chain.json) | Stock | 45.36 (45.038–45.553) | 52.77 | 63.04 | 44.44 | 97.3 | 19,502.0 (24/24) | 23,118,409 | 8.69 |
| [chain](testdata/bench/results/linux-amd64-v59-chain.json) | Ownership | 2.91 (2.869–2.950) | 3.37 | 4.60 | 2.71 | 92.5 | 8,296.0 (24/24) | 360,190,700 | 8.81 |
| [intmap](testdata/bench/results/linux-amd64-v59-intmap.json) | Ordinary | 4.71 (4.690–4.756) | 5.35 | 7.01 | 4.44 | 92.1 | 1,704.0 (24/24) | 27,912,712 | 7.88 |
| [intmap](testdata/bench/results/linux-amd64-v59-intmap.json) | Stock | 4.67 (4.659–4.697) | 5.23 | 6.61 | 4.41 | 94.0 | 1,704.0 (24/24) | 28,159,155 | 9.08 |
| [intmap](testdata/bench/results/linux-amd64-v59-intmap.json) | Ownership | 1.41 (1.395–1.425) | 1.67 | 2.08 | 1.22 | 87.3 | 4.0 (24/24) | 93,092,095 | 7.91 |
| [freshselect](testdata/bench/results/linux-amd64-v59-freshselect.json) | Ordinary | 1.93 (1.910–1.943) | 2.44 | 3.86 | 1.67 | 84.1 | 1,668.0 (24/24) | 2,125,358 | 9.05 |
| [freshselect](testdata/bench/results/linux-amd64-v59-freshselect.json) | Stock | 1.92 (1.897–1.940) | 2.38 | 3.48 | 1.65 | 85.7 | 1,676.0 (24/24) | 2,138,684 | 10.53 |
| [freshselect](testdata/bench/results/linux-amd64-v59-freshselect.json) | Ownership | 0.79 (0.787–0.803) | 1.04 | 1.20 | 0.61 | 73.5 | 50.0 (24/24) | 5,174,925 | 9.97 |
| [siblings](testdata/bench/results/linux-amd64-v59-siblings.json) | Ordinary | 1.87 (1.852–1.887) | 2.49 | 3.59 | 1.58 | 84.2 | 2,746.0 (24/24) | 207,113 | 11.43 |
| [siblings](testdata/bench/results/linux-amd64-v59-siblings.json) | Stock | 1.86 (1.837–1.868) | 2.23 | 2.68 | 1.56 | 83.9 | 2,744.0 (24/24) | 208,401 | 12.49 |
| [siblings](testdata/bench/results/linux-amd64-v59-siblings.json) | Ownership | 2.36 (2.329–2.392) | 2.79 | 3.31 | 2.16 | 91.7 | 2,380.0 (24/24) | 164,036 | 11.59 |

Across these nine single-CPU workloads on v59, eight had lower median wall and CPU times in ownership mode. Packet processing took 6.55 ms at the median compared with 11.22 ms in ordinary Go. The map workload took 2.85 ms compared with 12.50 ms, with CPU time falling from 12.17 to 2.66 ms. List traversal had the largest difference at 2.91 ms compared with 45.30 ms. These measurements include process startup and all allocation and reclamation costs in the program.

Launching sibling goroutines took 2.36 ms at the median compared with 1.87 ms in ordinary Go. The corresponding CPU times were 2.16 and 1.58 ms. The p99 times were 3.31 and 3.59 ms. The 4 KiB sampled RSS medians on two short workloads demonstrate that the sampler can miss most of a process's resident pages.

Compiling the main package took longer on seven of nine workloads. For list initialization it rose from 8.48 to 10.07 ms. Warm linking was faster for all nine, including a drop from 62.16 to 22.70 ms for list initialization.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| meters | Ordinary | 11.77 | 11.45 | 21,470.0 | 69.25 | 67.72 | 52,340.0 | 1,945,148 |
| meters | Stock | 12.88 | 12.20 | 20,858.0 | 69.70 | 68.21 | 52,144.0 | 1,945,148 |
| meters | Ownership | 11.20 | 10.86 | 22,474.0 | 25.04 | 24.10 | 33,540.0 | 128,790 |
| recordchan | Ordinary | 8.82 | 8.55 | 20,010.0 | 59.63 | 58.41 | 44,302.0 | 1,892,601 |
| recordchan | Stock | 10.15 | 9.67 | 19,670.0 | 59.97 | 58.71 | 43,558.0 | 1,892,601 |
| recordchan | Ownership | 8.70 | 8.43 | 21,778.0 | 23.93 | 23.03 | 33,536.0 | 104,359 |
| recordmap | Ordinary | 9.21 | 8.95 | 20,498.0 | 60.03 | 58.78 | 43,618.0 | 1,905,058 |
| recordmap | Stock | 10.22 | 9.63 | 20,298.0 | 60.90 | 59.53 | 43,578.0 | 1,905,058 |
| recordmap | Ownership | 9.73 | 9.47 | 21,744.0 | 22.63 | 21.75 | 32,442.0 | 63,721 |
| linkinit | Ordinary | 8.48 | 8.23 | 20,462.0 | 62.16 | 60.95 | 43,762.0 | 1,892,213 |
| linkinit | Stock | 9.49 | 8.96 | 20,068.0 | 63.09 | 61.85 | 43,302.0 | 1,892,213 |
| linkinit | Ownership | 10.07 | 9.77 | 22,032.0 | 22.70 | 21.76 | 32,534.0 | 61,296 |
| jumpframe | Ordinary | 8.00 | 7.72 | 20,346.0 | 58.91 | 57.74 | 43,472.0 | 1,892,542 |
| jumpframe | Stock | 8.92 | 8.42 | 19,904.0 | 59.52 | 58.20 | 44,042.0 | 1,892,542 |
| jumpframe | Ownership | 8.20 | 7.91 | 21,572.0 | 22.07 | 21.20 | 32,408.0 | 50,141 |
| chain | Ordinary | 7.76 | 7.49 | 19,952.0 | 62.48 | 61.22 | 43,664.0 | 1,891,777 |
| chain | Stock | 8.69 | 8.16 | 19,292.0 | 63.21 | 61.83 | 43,414.0 | 1,891,777 |
| chain | Ownership | 8.81 | 8.47 | 21,500.0 | 22.45 | 21.51 | 32,390.0 | 56,601 |
| intmap | Ordinary | 7.88 | 7.65 | 20,138.0 | 59.73 | 58.56 | 43,536.0 | 1,903,137 |
| intmap | Stock | 9.08 | 8.62 | 19,748.0 | 60.39 | 59.11 | 43,216.0 | 1,903,137 |
| intmap | Ownership | 7.91 | 7.64 | 21,324.0 | 22.51 | 21.60 | 32,526.0 | 63,569 |
| freshselect | Ordinary | 9.05 | 8.79 | 20,410.0 | 64.50 | 63.16 | 44,306.0 | 1,910,006 |
| freshselect | Stock | 10.53 | 10.03 | 19,832.0 | 65.20 | 63.79 | 43,320.0 | 1,910,006 |
| freshselect | Ownership | 9.97 | 9.66 | 22,164.0 | 24.66 | 23.72 | 33,656.0 | 110,524 |
| siblings | Ordinary | 11.43 | 11.17 | 21,102.0 | 62.54 | 61.48 | 44,098.0 | 1,901,451 |
| siblings | Stock | 12.49 | 11.82 | 20,832.0 | 63.51 | 62.12 | 43,968.0 | 1,901,451 |
| siblings | Ownership | 11.59 | 11.33 | 22,474.0 | 24.71 | 23.79 | 33,698.0 | 110,112 |

```sh
for w in meters recordchan recordmap linkinit jumpframe chain intmap freshselect siblings
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204
done
```

The [sibling workload](testdata/bench/siblings/main.go) counts 387 child operations. The [select workload](testdata/bench/freshselect/main.go) measures 4,096 transfers, each with two fresh payloads. The [reader workload](testdata/bench/readerpair/main.go) decodes 65,536 pairs of words from different reader types. Worker chains, repeated launches, a wide barrier and alternating readers provide comparison points.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [siblings](testdata/bench/results/linux-amd64-v57-siblings.json) | Ordinary | 1.90 (1.860–1.944) | 2.73 | 4.25 | 1.59 | 80.3 | 2,744.0 (24/24) | 203,335 | 11.92 |
| [siblings](testdata/bench/results/linux-amd64-v57-siblings.json) | Stock | 1.92 (1.899–1.964) | 2.72 | 4.36 | 1.61 | 84.1 | 2,744.0 (24/24) | 201,670 | 12.67 |
| [siblings](testdata/bench/results/linux-amd64-v57-siblings.json) | Ownership | 2.42 (2.363–2.478) | 3.85 | 12.61 | 2.20 | 90.1 | 1,884 (23/24) | 160,092 | 11.96 |
| [childworkers](testdata/bench/results/linux-amd64-v57-childworkers.json) | Ordinary | 1.22 (1.211–1.244) | 1.57 | 3.44 | 0.96 | 75.9 | 1,998.0 (24/24) | 211,410 | 9.11 |
| [childworkers](testdata/bench/results/linux-amd64-v57-childworkers.json) | Stock | 1.22 (1.209–1.246) | 1.65 | 3.51 | 0.96 | 77.6 | 2,000.0 (24/24) | 211,710 | 10.50 |
| [childworkers](testdata/bench/results/linux-amd64-v57-childworkers.json) | Ownership | 1.69 (1.665–1.714) | 2.10 | 3.70 | 1.49 | 88.4 | 4.0 (24/24) | 152,414 | 9.35 |
| [workerchain](testdata/bench/results/linux-amd64-v57-workerchain.json) | Ordinary | 1.60 (1.578–1.648) | 2.15 | 3.56 | 1.32 | 82.2 | 2,352.0 (24/24) | 641,163 | 10.46 |
| [workerchain](testdata/bench/results/linux-amd64-v57-workerchain.json) | Stock | 1.60 (1.576–1.651) | 3.07 | 4.27 | 1.31 | 82.4 | 2,352.0 (24/24) | 641,784 | 11.51 |
| [workerchain](testdata/bench/results/linux-amd64-v57-workerchain.json) | Ownership | 1.71 (1.681–1.754) | 2.85 | 3.84 | 1.50 | 88.0 | 4.0 (24/24) | 600,249 | 10.10 |
| [widegate](testdata/bench/results/linux-amd64-v57-widegate.json) | Ordinary | 1.60 (1.581–1.614) | 2.31 | 3.73 | 1.32 | 79.8 | 2,360.0 (24/24) | 160,564 | 9.61 |
| [widegate](testdata/bench/results/linux-amd64-v57-widegate.json) | Stock | 1.57 (1.554–1.589) | 2.92 | 3.87 | 1.29 | 81.6 | 2,360.0 (24/24) | 163,854 | 10.73 |
| [widegate](testdata/bench/results/linux-amd64-v57-widegate.json) | Ownership | 1.70 (1.683–1.748) | 2.79 | 4.22 | 1.50 | 86.7 | 552.0 (24/24) | 150,847 | 10.10 |
| [freshselect](testdata/bench/results/linux-amd64-v57-freshselect.json) | Ordinary | 1.97 (1.940–1.995) | 3.05 | 4.79 | 1.69 | 86.3 | 1,672.0 (24/24) | 2,074,085 | 9.33 |
| [freshselect](testdata/bench/results/linux-amd64-v57-freshselect.json) | Stock | 1.96 (1.938–1.993) | 2.66 | 4.19 | 1.67 | 81.0 | 1,668.0 (24/24) | 2,087,370 | 10.96 |
| [freshselect](testdata/bench/results/linux-amd64-v57-freshselect.json) | Ownership | 0.80 (0.791–0.805) | 1.06 | 2.08 | 0.62 | 76.4 | 50.0 (24/24) | 5,142,582 | 10.63 |
| [readerpair](testdata/bench/results/linux-amd64-v57-readerpair.json) | Ordinary | 3.56 (3.532–3.594) | 4.36 | 5.62 | 3.29 | 89.3 | 1,692.0 (24/24) | 18,409,976 | 11.10 |
| [readerpair](testdata/bench/results/linux-amd64-v57-readerpair.json) | Stock | 3.56 (3.530–3.601) | 4.84 | 6.77 | 3.29 | 90.8 | 1,692.0 (24/24) | 18,424,593 | 12.21 |
| [readerpair](testdata/bench/results/linux-amd64-v57-readerpair.json) | Ownership | 2.04 (2.022–2.053) | 2.64 | 4.18 | 1.85 | 90.2 | 12.0 (24/24) | 32,200,720 | 14.45 |
| [mixedread](testdata/bench/results/linux-amd64-v57-mixedread.json) | Ordinary | 4.14 (4.093–4.209) | 5.81 | 24.69 | 3.87 | 88.8 | 1,676.0 (24/24) | 31,639,934 | 10.12 |
| [mixedread](testdata/bench/results/linux-amd64-v57-mixedread.json) | Stock | 4.11 (4.071–4.145) | 5.21 | 6.65 | 3.82 | 92.9 | 1,676.0 (24/24) | 31,891,874 | 11.14 |
| [mixedread](testdata/bench/results/linux-amd64-v57-mixedread.json) | Ownership | 2.65 (2.630–2.668) | 3.18 | 4.51 | 2.45 | 92.1 | 28.0 (24/24) | 49,544,863 | 13.11 |

Median wall time and CPU time improved on the two reader workloads and the fresh select workload. The select median fell from 1.97 to 0.80 ms, CPU time from 1.69 to 0.62 ms and p99 from 4.79 to 2.08 ms. Compiling the main package took longer in six of seven cases. For the reader pair it rose from 11.10 to 14.45 ms. Linking that program took 22.61 ms compared with 71.10 ms for the ordinary binary.

All four worker workloads took longer and used more CPU time in ownership mode. For siblings, the median fell from 2.97 ms in the [v56 run](testdata/bench/results/linux-amd64-v56-siblings.json) to 2.42 ms in this run. CPU time fell from 2.77 to 2.20 ms, while p99 rose from 5.48 to 12.61 ms. Ordinary Go in this run took 1.90 ms at the median and 4.25 ms at p99. These separate runs cannot isolate the effect of the change. Even identical ordinary and stock binaries for mixed reads had p99 times of 24.69 and 6.65 ms.

The memory sampler missed much of several short processes. The 4 KiB medians for child workers and worker chains illustrate how little of the peak a sample can capture. These numbers cannot establish a reduction in peak memory.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| siblings | Ordinary | 11.92 | 11.60 | 20,944.0 | 68.29 | 66.52 | 43,754.0 | 1,901,451 |
| siblings | Stock | 12.67 | 12.08 | 20,860.0 | 69.93 | 67.94 | 43,506.0 | 1,901,451 |
| siblings | Ownership | 11.96 | 11.62 | 22,198.0 | 26.04 | 24.92 | 33,484.0 | 110,112 |
| childworkers | Ordinary | 9.11 | 8.85 | 20,068.0 | 68.17 | 66.62 | 44,274.0 | 1,892,237 |
| childworkers | Stock | 10.50 | 9.87 | 19,856.0 | 68.75 | 67.43 | 43,454.0 | 1,892,237 |
| childworkers | Ownership | 9.35 | 9.08 | 21,390.0 | 25.51 | 24.33 | 33,356.0 | 108,958 |
| workerchain | Ordinary | 10.46 | 10.14 | 20,138.0 | 73.56 | 71.95 | 43,460.0 | 1,896,592 |
| workerchain | Stock | 11.51 | 10.75 | 20,084.0 | 72.92 | 71.73 | 43,580.0 | 1,896,592 |
| workerchain | Ownership | 10.10 | 9.72 | 21,438.0 | 27.83 | 26.65 | 33,070.0 | 108,737 |
| widegate | Ordinary | 9.61 | 9.34 | 20,160.0 | 69.28 | 67.34 | 43,504.0 | 1,910,195 |
| widegate | Stock | 10.73 | 10.07 | 19,948.0 | 70.67 | 68.84 | 43,226.0 | 1,910,195 |
| widegate | Ownership | 10.10 | 9.79 | 21,642.0 | 26.09 | 25.06 | 33,364.0 | 110,345 |
| freshselect | Ordinary | 9.33 | 9.07 | 20,058.0 | 70.46 | 68.66 | 43,950.0 | 1,910,006 |
| freshselect | Stock | 10.96 | 10.37 | 19,828.0 | 71.09 | 69.71 | 43,722.0 | 1,910,006 |
| freshselect | Ownership | 10.63 | 10.26 | 21,724.0 | 25.91 | 24.89 | 33,432.0 | 110,524 |
| readerpair | Ordinary | 11.10 | 10.84 | 21,038.0 | 71.10 | 69.29 | 52,440.0 | 1,917,726 |
| readerpair | Stock | 12.21 | 11.64 | 20,788.0 | 71.80 | 69.70 | 52,094.0 | 1,917,726 |
| readerpair | Ownership | 14.45 | 14.10 | 22,702.0 | 22.61 | 21.72 | 31,428.0 | 47,336 |
| mixedread | Ordinary | 10.12 | 9.80 | 20,744.0 | 69.09 | 67.65 | 46,046.0 | 1,909,444 |
| mixedread | Stock | 11.14 | 10.62 | 20,434.0 | 69.81 | 68.06 | 46,356.0 | 1,909,444 |
| mixedread | Ownership | 13.11 | 12.77 | 22,380.0 | 23.61 | 22.61 | 31,886.0 | 47,068 |

```sh
for w in siblings childworkers workerchain widegate freshselect readerpair mixedread
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204
done
```

The [large-frame workload](testdata/bench/wideframe/main.go) exercises 64 recursive steps across 16 descents. Each frame holds a 2 MiB local array. The comparison covers deeper stacks, small recursive calls, worker forwarding and sibling launches. The [formatting workload](testdata/bench/formatrows/main.go) appends decimal, hexadecimal and boolean fields to a growing buffer, checking the hash of all 65,536 rows.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [formatrows](testdata/bench/results/linux-amd64-v56-formatrows.json) | Ordinary | 6.47 (6.376–6.531) | 8.07 | 11.54 | 6.07 | 93.6 | 5,516.0 (24/24) | 10,133,142 | 9.28 |
| [formatrows](testdata/bench/results/linux-amd64-v56-formatrows.json) | Stock | 6.46 (6.402–6.550) | 8.14 | 15.80 | 6.09 | 93.8 | 5,736.0 (24/24) | 10,139,784 | 10.32 |
| [formatrows](testdata/bench/results/linux-amd64-v56-formatrows.json) | Ownership | 4.69 (4.661–4.726) | 5.82 | 9.30 | 4.50 | 93.7 | 64.0 (24/24) | 13,967,855 | 10.15 |
| [itoa](testdata/bench/results/linux-amd64-v56-itoa.json) | Ordinary | 7.09 (7.035–7.128) | 8.16 | 10.77 | 6.73 | 95.0 | 4,044.0 (24/24) | 14,102,581 | 8.15 |
| [itoa](testdata/bench/results/linux-amd64-v56-itoa.json) | Stock | 7.05 (7.005–7.077) | 8.22 | 16.15 | 6.70 | 93.3 | 4,040.0 (24/24) | 14,174,518 | 8.96 |
| [itoa](testdata/bench/results/linux-amd64-v56-itoa.json) | Ownership | 5.60 (5.569–5.661) | 6.56 | 8.64 | 5.41 | 96.4 | 24.0 (24/24) | 17,845,196 | 7.73 |
| [wideframe](testdata/bench/results/linux-amd64-v56-wideframe.json) | Ordinary | 7.78 (7.685–7.900) | 9.38 | 18.37 | 7.27 | 92.6 | 10,396.0 (24/24) | 8,222 | 7.75 |
| [wideframe](testdata/bench/results/linux-amd64-v56-wideframe.json) | Stock | 7.81 (7.723–7.922) | 9.10 | 11.68 | 7.31 | 93.7 | 10,396.0 (24/24) | 8,194 | 8.59 |
| [wideframe](testdata/bench/results/linux-amd64-v56-wideframe.json) | Ownership | 4.12 (4.087–4.160) | 4.96 | 6.39 | 3.91 | 92.6 | 8,232.0 (24/24) | 15,532 | 7.97 |
| [deepstack](testdata/bench/results/linux-amd64-v56-deepstack.json) | Ordinary | 21.64 (21.532–21.830) | 24.72 | 32.04 | 20.97 | 95.9 | 14,104.0 (24/24) | 24,222,547 | 7.87 |
| [deepstack](testdata/bench/results/linux-amd64-v56-deepstack.json) | Stock | 21.63 (21.508–21.757) | 25.55 | 36.20 | 20.89 | 96.2 | 14,104.0 (24/24) | 24,241,851 | 8.69 |
| [deepstack](testdata/bench/results/linux-amd64-v56-deepstack.json) | Ownership | 15.95 (15.806–16.096) | 18.30 | 22.30 | 15.73 | 98.0 | 4,264.0 (24/24) | 32,869,881 | 8.02 |
| [recursion](testdata/bench/results/linux-amd64-v56-recursion.json) | Ordinary | 3.91 (3.883–3.934) | 4.50 | 5.70 | 3.64 | 90.3 | 1,886.0 (24/24) | 268,496,871 | 7.12 |
| [recursion](testdata/bench/results/linux-amd64-v56-recursion.json) | Stock | 3.91 (3.884–3.952) | 4.51 | 8.42 | 3.63 | 92.4 | 1,884.0 (24/24) | 267,860,512 | 7.71 |
| [recursion](testdata/bench/results/linux-amd64-v56-recursion.json) | Ownership | 2.52 (2.509–2.544) | 2.77 | 3.43 | 2.33 | 92.5 | 70.0 (24/24) | 415,491,375 | 7.39 |
| [workerchain](testdata/bench/results/linux-amd64-v56-workerchain.json) | Ordinary | 1.52 (1.507–1.542) | 1.88 | 7.36 | 1.25 | 82.4 | 2,352.0 (24/24) | 675,894 | 9.57 |
| [workerchain](testdata/bench/results/linux-amd64-v56-workerchain.json) | Stock | 1.52 (1.507–1.537) | 2.23 | 2.61 | 1.25 | 82.4 | 2,356.0 (24/24) | 676,197 | 10.50 |
| [workerchain](testdata/bench/results/linux-amd64-v56-workerchain.json) | Ownership | 1.61 (1.603–1.633) | 1.95 | 2.75 | 1.43 | 88.4 | 434.0 (24/24) | 637,237 | 9.21 |
| [siblings](testdata/bench/results/linux-amd64-v56-siblings.json) | Ordinary | 1.83 (1.806–1.859) | 2.30 | 2.93 | 1.55 | 84.7 | 2,744.0 (24/24) | 210,913 | 11.40 |
| [siblings](testdata/bench/results/linux-amd64-v56-siblings.json) | Stock | 1.84 (1.815–1.861) | 2.29 | 2.72 | 1.55 | 84.5 | 2,744.0 (24/24) | 209,878 | 12.11 |
| [siblings](testdata/bench/results/linux-amd64-v56-siblings.json) | Ownership | 2.97 (2.948–2.999) | 3.63 | 5.48 | 2.77 | 92.5 | 2,802.0 (24/24) | 130,393 | 11.45 |

Ownership reduced median wall time and CPU time in five of the seven workloads. The large-frame run fell from 7.78 to 4.12 ms and used 3.91 ms of CPU time compared with 7.27 ms in the ordinary build. Its sampled peak RSS fell from 10,396 to 8,232 KiB. Very small RSS measurements in short programs, such as 24 KiB for integer conversion, can miss the actual peak.

Both worker workloads used more CPU time in ownership mode. Worker chains rose from 1.25 to 1.43 ms of CPU time and from 1.52 to 1.61 ms of elapsed time. The identical ordinary and stock binaries produced different p99 times of 7.36 and 2.61 ms. For siblings the slowdown was consistent across the three reported percentiles. Median wall time went from 1.83 to 2.97 ms, median CPU time from 1.55 to 2.77 ms and p99 from 2.93 to 5.48 ms.

Compiling the main package took longer in five cases. Formatting rows had the largest increase, from 9.28 to 10.15 ms. The compiler used more sampled memory in every case. All seven checked executables were smaller and linked faster.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| formatrows | Ordinary | 9.28 | 9.02 | 20,628.0 | 61.60 | 60.26 | 45,198.0 | 1,903,689 |
| formatrows | Stock | 10.32 | 9.81 | 20,178.0 | 61.88 | 60.58 | 44,334.0 | 1,903,689 |
| formatrows | Ownership | 10.15 | 9.85 | 21,806.0 | 22.24 | 21.35 | 32,192.0 | 66,432 |
| itoa | Ordinary | 8.15 | 7.87 | 20,346.0 | 62.62 | 61.43 | 44,736.0 | 1,899,201 |
| itoa | Stock | 8.96 | 8.44 | 19,840.0 | 63.22 | 61.81 | 44,328.0 | 1,899,201 |
| itoa | Ownership | 7.73 | 7.45 | 21,294.0 | 23.01 | 22.19 | 32,272.0 | 55,961 |
| wideframe | Ordinary | 7.75 | 7.50 | 20,242.0 | 60.55 | 59.17 | 44,080.0 | 1,891,977 |
| wideframe | Stock | 8.59 | 8.10 | 19,544.0 | 60.08 | 58.65 | 43,900.0 | 1,891,977 |
| wideframe | Ownership | 7.97 | 7.70 | 21,358.0 | 22.23 | 21.32 | 32,248.0 | 55,436 |
| deepstack | Ordinary | 7.87 | 7.54 | 20,076.0 | 62.04 | 61.04 | 43,432.0 | 1,891,890 |
| deepstack | Stock | 8.69 | 8.09 | 19,612.0 | 62.44 | 61.46 | 43,282.0 | 1,891,890 |
| deepstack | Ownership | 8.02 | 7.70 | 21,272.0 | 23.40 | 22.49 | 32,448.0 | 55,357 |
| recursion | Ordinary | 7.12 | 6.89 | 19,452.0 | 61.61 | 60.38 | 43,984.0 | 1,891,667 |
| recursion | Stock | 7.71 | 7.28 | 18,966.0 | 62.67 | 61.45 | 43,408.0 | 1,891,667 |
| recursion | Ownership | 7.39 | 7.17 | 21,080.0 | 22.77 | 21.79 | 32,428.0 | 55,214 |
| workerchain | Ordinary | 9.57 | 9.35 | 20,362.0 | 60.24 | 59.12 | 43,704.0 | 1,896,592 |
| workerchain | Stock | 10.50 | 10.01 | 20,176.0 | 61.62 | 60.20 | 43,614.0 | 1,896,592 |
| workerchain | Ownership | 9.21 | 8.99 | 21,690.0 | 24.08 | 23.21 | 33,456.0 | 104,281 |
| siblings | Ordinary | 11.40 | 11.10 | 21,236.0 | 61.30 | 60.13 | 43,718.0 | 1,901,451 |
| siblings | Stock | 12.11 | 11.54 | 20,822.0 | 62.68 | 61.30 | 43,842.0 | 1,901,451 |
| siblings | Ownership | 11.45 | 11.19 | 22,236.0 | 24.57 | 23.62 | 33,652.0 | 110,665 |

```sh
for w in formatrows itoa wideframe deepstack recursion workerchain siblings
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204
done
```

The [nested range](testdata/bench/wordrange/main.go) parses 32,768 inputs, returning early on half. The [indexed store loop](testdata/bench/indexrotate/main.go) borrows from disjoint parts of a pointer slice and replaces 65,536 elements. The [output workload](testdata/bench/printrows/main.go) checks the digest of 1,024 rows before measuring writes to the null device. The [sibling barrier](testdata/bench/siblings/main.go) transfers 387 pointers to main. The [recovery workload](testdata/bench/status/main.go) cycles through four combinations of normal and exceptional exits. The [table loop](testdata/bench/frozenrange/main.go) tests one byte per iteration. The 257-worker barrier provides a scheduling comparison.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [wordrange](testdata/bench/results/linux-amd64-v55-wordrange.json) | Ordinary | 6.16 (6.094–6.235) | 9.59 | 17.55 | 5.79 | 92.9 | 5,426.0 (24/24) | 5,318,694 | 8.70 |
| [wordrange](testdata/bench/results/linux-amd64-v55-wordrange.json) | Stock | 6.22 (6.152–6.297) | 7.94 | 10.13 | 5.85 | 93.7 | 5,404.0 (24/24) | 5,266,659 | 9.65 |
| [wordrange](testdata/bench/results/linux-amd64-v55-wordrange.json) | Ownership | 5.58 (5.535–5.641) | 6.82 | 8.90 | 5.37 | 95.5 | 44.0 (24/24) | 5,872,729 | 8.89 |
| [indexrotate](testdata/bench/results/linux-amd64-v55-indexrotate.json) | Ordinary | 1.93 (1.910–1.956) | 2.33 | 3.01 | 1.66 | 85.7 | 2,166.0 (24/24) | 33,928,569 | 9.02 |
| [indexrotate](testdata/bench/results/linux-amd64-v55-indexrotate.json) | Stock | 1.93 (1.914–1.952) | 2.39 | 3.95 | 1.66 | 85.8 | 2,146.0 (24/24) | 33,898,656 | 10.55 |
| [indexrotate](testdata/bench/results/linux-amd64-v55-indexrotate.json) | Ownership | 1.05 (1.040–1.060) | 1.32 | 3.01 | 0.86 | 82.9 | 4.0 (24/24) | 62,402,282 | 9.81 |
| [printrows](testdata/bench/results/linux-amd64-v55-printrows.json) | Ordinary | 2.02 (2.005–2.041) | 2.40 | 3.15 | 1.75 | 86.7 | 1,656.0 (24/24) | 506,446 | 6.66 |
| [printrows](testdata/bench/results/linux-amd64-v55-printrows.json) | Stock | 2.02 (2.002–2.043) | 2.81 | 4.62 | 1.75 | 81.0 | 1,656.0 (24/24) | 507,187 | 7.30 |
| [printrows](testdata/bench/results/linux-amd64-v55-printrows.json) | Ownership | 0.86 (0.853–0.869) | 1.01 | 1.20 | 0.67 | 78.5 | 20.0 (24/24) | 1,191,759 | 6.97 |
| [siblings](testdata/bench/results/linux-amd64-v55-siblings.json) | Ordinary | 1.85 (1.821–1.863) | 2.62 | 3.76 | 1.55 | 84.2 | 2,744.0 (24/24) | 209,614 | 11.49 |
| [siblings](testdata/bench/results/linux-amd64-v55-siblings.json) | Stock | 1.87 (1.836–1.895) | 2.71 | 8.04 | 1.58 | 81.0 | 2,746.0 (24/24) | 207,443 | 12.51 |
| [siblings](testdata/bench/results/linux-amd64-v55-siblings.json) | Ownership | 3.04 (3.021–3.075) | 4.08 | 5.86 | 2.85 | 93.0 | 2,778.0 (24/24) | 127,100 | 11.52 |
| [status](testdata/bench/results/linux-amd64-v55-status.json) | Ordinary | 15.90 (15.805–16.110) | 18.47 | 20.04 | 15.53 | 97.4 | 3,248.0 (24/24) | 4,122,392 | 9.36 |
| [status](testdata/bench/results/linux-amd64-v55-status.json) | Stock | 15.74 (15.654–15.979) | 19.01 | 20.19 | 15.34 | 97.2 | 3,252.0 (24/24) | 4,164,609 | 10.70 |
| [status](testdata/bench/results/linux-amd64-v55-status.json) | Ownership | 1.52 (1.506–1.546) | 1.72 | 1.98 | 1.33 | 87.7 | 14.0 (24/24) | 43,050,859 | 9.36 |
| [frozenrange](testdata/bench/results/linux-amd64-v55-frozenrange.json) | Ordinary | 5.89 (5.855–5.920) | 6.48 | 7.59 | 5.62 | 94.4 | 1,660.0 (24/24) | 178,025,201 | 7.99 |
| [frozenrange](testdata/bench/results/linux-amd64-v55-frozenrange.json) | Stock | 5.86 (5.837–5.926) | 6.67 | 8.78 | 5.58 | 94.0 | 1,660.0 (24/24) | 178,884,844 | 8.91 |
| [frozenrange](testdata/bench/results/linux-amd64-v55-frozenrange.json) | Ownership | 3.94 (3.916–3.965) | 4.45 | 5.00 | 3.75 | 94.9 | 20.0 (24/24) | 265,815,982 | 8.24 |
| [widegate](testdata/bench/results/linux-amd64-v55-widegate.json) | Ordinary | 1.56 (1.548–1.595) | 1.89 | 2.65 | 1.29 | 82.3 | 2,360.0 (24/24) | 164,462 | 9.31 |
| [widegate](testdata/bench/results/linux-amd64-v55-widegate.json) | Stock | 1.56 (1.539–1.579) | 1.95 | 2.33 | 1.28 | 82.8 | 2,360.0 (24/24) | 164,324 | 10.14 |
| [widegate](testdata/bench/results/linux-amd64-v55-widegate.json) | Ownership | 1.65 (1.634–1.666) | 2.11 | 3.39 | 1.46 | 88.7 | 4.0 (24/24) | 156,038 | 9.64 |

Five workloads had lower median wall and CPU times than the ordinary fork. The recovery loop fell from 15.90 to 1.52 ms. It tests checked failure propagation in a small program. The comparison does not cover arbitrary panic payloads or the full range of deferred calls. Index rotation fell from 1.93 to 1.05 ms while its p99 stayed at 3.01 ms. The median compilation time increased in six workloads, by up to 0.79 ms for index rotation.

Both worker barriers cost more. For sibling launches, median wall time rose from 1.85 to 3.04 ms, median CPU time from 1.55 to 2.85 ms and p99 from 3.76 to 5.86 ms. The wide barrier rose from 1.56 to 1.65 ms. Reducing scheduler overhead while retaining cancellation and cleanup guarantees remains open.

The identical ordinary and stock word parsers had p99 times of 17.55 and 10.13 ms. Interpret tail differences with caution. Observations as low as 4 KiB can miss almost the entire working set. The [allocation ledger](ledger_linux_amd64_test.go) measures a different quantity. It recorded a peak of 72 live payload bytes in index rotation and 96 live array bytes in the word parser, excluding stacks and other runtime storage.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| wordrange | Ordinary | 8.70 | 8.40 | 20,626.0 | 68.48 | 67.02 | 47,830.0 | 1,930,387 |
| wordrange | Stock | 9.65 | 9.07 | 20,116.0 | 69.17 | 67.62 | 47,440.0 | 1,930,387 |
| wordrange | Ownership | 8.89 | 8.61 | 21,492.0 | 23.86 | 22.99 | 32,372.0 | 69,484 |
| indexrotate | Ordinary | 9.02 | 8.76 | 20,406.0 | 65.53 | 64.15 | 43,422.0 | 1,891,960 |
| indexrotate | Stock | 10.55 | 10.01 | 20,002.0 | 66.33 | 65.05 | 43,436.0 | 1,891,960 |
| indexrotate | Ownership | 9.81 | 9.58 | 21,728.0 | 23.13 | 22.15 | 32,300.0 | 50,699 |
| printrows | Ordinary | 6.66 | 6.44 | 11,228.0 | 63.23 | 61.81 | 43,654.0 | 1,891,560 |
| printrows | Stock | 7.30 | 6.85 | 18,614.0 | 65.49 | 64.15 | 43,324.0 | 1,891,560 |
| printrows | Ownership | 6.97 | 6.72 | 20,296.0 | 22.85 | 21.87 | 31,676.0 | 42,109 |
| siblings | Ordinary | 11.49 | 11.15 | 21,104.0 | 63.89 | 62.78 | 43,508.0 | 1,901,451 |
| siblings | Stock | 12.51 | 11.77 | 20,860.0 | 64.30 | 62.98 | 43,498.0 | 1,901,451 |
| siblings | Ownership | 11.52 | 11.23 | 22,280.0 | 25.11 | 24.08 | 33,488.0 | 110,329 |
| status | Ordinary | 9.36 | 9.11 | 20,528.0 | 65.96 | 64.76 | 43,624.0 | 1,892,401 |
| status | Stock | 10.70 | 10.12 | 19,870.0 | 66.83 | 65.33 | 43,846.0 | 1,892,401 |
| status | Ownership | 9.36 | 9.01 | 21,550.0 | 23.25 | 22.27 | 32,498.0 | 50,140 |
| frozenrange | Ordinary | 7.99 | 7.73 | 19,924.0 | 63.68 | 62.45 | 43,472.0 | 1,892,017 |
| frozenrange | Stock | 8.91 | 8.45 | 19,486.0 | 64.24 | 62.95 | 43,986.0 | 1,892,017 |
| frozenrange | Ownership | 8.24 | 7.98 | 21,068.0 | 21.98 | 21.15 | 31,454.0 | 41,728 |
| widegate | Ordinary | 9.31 | 9.07 | 20,330.0 | 63.95 | 62.44 | 44,318.0 | 1,910,195 |
| widegate | Stock | 10.14 | 9.64 | 19,924.0 | 65.40 | 63.89 | 43,426.0 | 1,910,195 |
| widegate | Ownership | 9.64 | 9.38 | 21,764.0 | 24.44 | 23.50 | 33,524.0 | 109,785 |

```sh
for w in wordrange indexrotate printrows siblings status frozenrange widegate
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204
done
```

The [field parser](testdata/bench/fieldsplit/main.go) splits and normalizes 32,768 rows. The [growing list](testdata/bench/listgrow/main.go) renders 4,096 rows of 64 to 254 headers. The [worker barrier](testdata/bench/splitgate/main.go) holds 64 private input strings and 64 split arrays until all workers arrive. The other workloads cover 257 chains of forwarding workers, interleaved parent and child exits and a 257-worker barrier.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. The sampled peak resident set can miss short-lived allocations.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Median peak KiB | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [fieldsplit](testdata/bench/results/linux-amd64-v54-fieldsplit.json) | Ordinary | 8.73 (8.663–8.845) | 10.49 | 15.27 | 7.56 | 85.0 | 4,720.0 | 3,753,265 | 9.93 |
| [fieldsplit](testdata/bench/results/linux-amd64-v54-fieldsplit.json) | Stock | 8.66 (8.624–8.742) | 11.38 | 25.78 | 7.54 | 83.4 | 4,720.0 | 3,783,207 | 10.99 |
| [fieldsplit](testdata/bench/results/linux-amd64-v54-fieldsplit.json) | Ownership | 6.76 (6.741–6.775) | 8.05 | 12.41 | 5.89 | 85.3 | 60.0 | 4,848,128 | 10.41 |
| [listgrow](testdata/bench/results/linux-amd64-v54-listgrow.json) | Ordinary | 16.15 (15.977–16.299) | 21.00 | 32.55 | 14.44 | 88.3 | 6,872.0 | 253,591 | 10.44 |
| [listgrow](testdata/bench/results/linux-amd64-v54-listgrow.json) | Stock | 16.12 (15.923–16.274) | 20.13 | 45.82 | 14.34 | 88.1 | 6,892.0 | 254,138 | 11.61 |
| [listgrow](testdata/bench/results/linux-amd64-v54-listgrow.json) | Ownership | 6.32 (6.209–6.742) | 7.26 | 8.11 | 5.56 | 86.4 | 68.0 | 648,587 | 9.94 |
| [splitgate](testdata/bench/results/linux-amd64-v54-splitgate.json) | Ordinary | 1.56 (1.560–1.570) | 1.80 | 2.24 | 0.88 | 56.7 | 1,612.0 | 40,902 | 11.07 |
| [splitgate](testdata/bench/results/linux-amd64-v54-splitgate.json) | Stock | 1.57 (1.560–1.572) | 2.09 | 2.58 | 0.88 | 56.7 | 1,612.0 | 40,876 | 12.18 |
| [splitgate](testdata/bench/results/linux-amd64-v54-splitgate.json) | Ownership | 0.88 (0.876–0.888) | 1.48 | 1.57 | 0.46 | 52.0 | 4.0 | 72,594 | 11.69 |
| [workerchain](testdata/bench/results/linux-amd64-v54-workerchain.json) | Ordinary | 2.16 (2.151–2.160) | 2.69 | 4.34 | 1.29 | 61.5 | 2,352.0 | 476,996 | 10.91 |
| [workerchain](testdata/bench/results/linux-amd64-v54-workerchain.json) | Stock | 2.15 (2.145–2.165) | 2.75 | 3.35 | 1.28 | 61.6 | 2,352.0 | 477,650 | 12.28 |
| [workerchain](testdata/bench/results/linux-amd64-v54-workerchain.json) | Ownership | 2.11 (2.104–2.117) | 2.76 | 2.98 | 1.48 | 70.2 | 1,584.0 | 486,745 | 10.61 |
| [childworkers](testdata/bench/results/linux-amd64-v54-childworkers.json) | Ordinary | 1.61 (1.591–1.644) | 2.38 | 3.19 | 1.04 | 60.8 | 1,648.0 | 160,186 | 10.18 |
| [childworkers](testdata/bench/results/linux-amd64-v54-childworkers.json) | Stock | 1.60 (1.583–1.637) | 2.49 | 3.11 | 1.01 | 61.2 | 1,648.0 | 160,836 | 12.03 |
| [childworkers](testdata/bench/results/linux-amd64-v54-childworkers.json) | Ownership | 2.13 (2.116–2.143) | 2.92 | 3.87 | 1.53 | 70.1 | 1,536.0 | 121,350 | 10.42 |
| [widegate](testdata/bench/results/linux-amd64-v54-widegate.json) | Ordinary | 2.15 (2.140–2.155) | 2.41 | 3.01 | 1.31 | 62.1 | 2,360.0 | 119,687 | 10.69 |
| [widegate](testdata/bench/results/linux-amd64-v54-widegate.json) | Stock | 2.16 (2.147–2.168) | 2.53 | 3.94 | 1.31 | 61.3 | 2,360.0 | 119,122 | 11.77 |
| [widegate](testdata/bench/results/linux-amd64-v54-widegate.json) | Ownership | 2.11 (2.103–2.124) | 2.81 | 3.33 | 1.52 | 71.6 | 1,588.0 | 121,648 | 11.07 |

Compared with the ordinary fork, median wall time fell 23% for parsing fields, 61% for growing lists and 44% for the split barrier. All three also used less CPU. The field parser took 10.41 ms to compile, up from 9.93 ms. Sampled resident memory of 4 to 68 KiB on these short runs is unreliable. Use the allocation ledger for the number and sizes of live owned objects.

Worker forwarding took 2.11 ms versus 2.16 ms, with lower p99 latency (2.98 versus 4.34 ms) and higher median CPU time (1.48 versus 1.29 ms). Nested workers regressed in wall time (1.61 to 2.13 ms), CPU time (1.04 to 1.53 ms) and p99 (3.19 to 3.87 ms). The wide barrier used more CPU and its p99 rose from 3.01 to 3.33 ms.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| fieldsplit | Ordinary | 9.93 | 8.50 | 20,424.0 | 73.00 | 66.61 | 47,330.0 | 1,936,420 |
| fieldsplit | Stock | 10.99 | 9.27 | 20,270.0 | 74.88 | 68.62 | 47,578.0 | 1,936,420 |
| fieldsplit | Ownership | 10.41 | 8.89 | 21,440.0 | 26.17 | 23.44 | 32,630.0 | 89,222 |
| listgrow | Ordinary | 10.44 | 8.90 | 20,312.0 | 75.93 | 69.10 | 47,962.0 | 1,910,193 |
| listgrow | Stock | 11.61 | 9.86 | 20,236.0 | 76.33 | 69.47 | 47,946.0 | 1,910,193 |
| listgrow | Ownership | 9.94 | 8.46 | 21,240.0 | 26.20 | 23.40 | 32,190.0 | 70,806 |
| splitgate | Ordinary | 11.07 | 9.61 | 20,326.0 | 74.17 | 67.65 | 47,972.0 | 1,930,450 |
| splitgate | Stock | 12.18 | 10.42 | 20,400.0 | 76.56 | 69.85 | 48,076.0 | 1,930,450 |
| splitgate | Ownership | 11.69 | 10.06 | 21,442.0 | 27.76 | 24.85 | 33,514.0 | 133,464 |
| workerchain | Ordinary | 10.91 | 9.49 | 20,062.0 | 70.76 | 64.40 | 43,550.0 | 1,896,592 |
| workerchain | Stock | 12.28 | 10.50 | 20,060.0 | 71.95 | 65.40 | 43,904.0 | 1,896,592 |
| workerchain | Ownership | 10.61 | 9.17 | 21,604.0 | 27.52 | 24.63 | 33,054.0 | 103,431 |
| childworkers | Ordinary | 10.18 | 8.73 | 19,874.0 | 73.95 | 66.97 | 43,526.0 | 1,892,237 |
| childworkers | Stock | 12.03 | 10.32 | 19,834.0 | 75.95 | 68.93 | 44,094.0 | 1,892,237 |
| childworkers | Ownership | 10.42 | 8.95 | 21,278.0 | 28.36 | 25.40 | 33,080.0 | 103,772 |
| widegate | Ordinary | 10.69 | 9.26 | 20,174.0 | 71.57 | 65.09 | 43,540.0 | 1,910,195 |
| widegate | Stock | 11.77 | 10.07 | 19,912.0 | 73.42 | 66.96 | 44,306.0 | 1,910,195 |
| widegate | Ownership | 11.07 | 9.58 | 21,640.0 | 27.53 | 24.58 | 33,106.0 | 108,983 |

```sh
for w in fieldsplit listgrow splitgate workerchain childworkers widegate
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204
done
```

The [record and slice workload](testdata/bench/movebatch/main.go) rotates records and transfers 131,072 owners across 16,384 batches. The [worker workload](testdata/bench/swapgate/main.go) keeps two objects live per worker across a barrier, then swaps them. Each of the 128 workers receives its index before any channel argument. The other workloads exercise the removal of individual owners from slices, nested launches and a barrier for 257 workers.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. The sampled peak resident set can miss short-lived allocations.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Median peak KiB | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [movebatch](testdata/bench/results/linux-amd64-v53-movebatch.json) | Ordinary | 4.46 (4.382–4.515) | 6.91 | 15.51 | 3.42 | 77.7 | 3,550.0 | 29,382,866 | 11.56 |
| [movebatch](testdata/bench/results/linux-amd64-v53-movebatch.json) | Stock | 4.46 (4.391–4.519) | 6.93 | 13.25 | 3.39 | 75.5 | 3,546.0 | 29,389,823 | 12.60 |
| [movebatch](testdata/bench/results/linux-amd64-v53-movebatch.json) | Ownership | 2.66 (2.324–2.674) | 3.66 | 5.32 | 1.74 | 71.3 | 28.0 | 49,319,464 | 12.11 |
| [swapgate](testdata/bench/results/linux-amd64-v53-swapgate.json) | Ordinary | 1.60 (1.585–1.608) | 3.59 | 4.75 | 1.02 | 62.6 | 1,648.0 | 80,135 | 11.44 |
| [swapgate](testdata/bench/results/linux-amd64-v53-swapgate.json) | Stock | 1.59 (1.582–1.609) | 3.38 | 4.13 | 1.02 | 61.7 | 1,648.0 | 80,446 | 12.44 |
| [swapgate](testdata/bench/results/linux-amd64-v53-swapgate.json) | Ownership | 1.51 (1.503–1.521) | 2.30 | 5.18 | 0.85 | 53.2 | 804.0 | 84,696 | 12.43 |
| [take](testdata/bench/results/linux-amd64-v53-take.json) | Ordinary | 2.23 (2.193–2.348) | 3.08 | 3.85 | 1.64 | 69.7 | 1,976.0 | 29,369,442 | 10.08 |
| [take](testdata/bench/results/linux-amd64-v53-take.json) | Stock | 2.20 (2.161–2.241) | 3.35 | 4.76 | 1.61 | 69.8 | 1,972.0 | 29,855,982 | 11.05 |
| [take](testdata/bench/results/linux-amd64-v53-take.json) | Ownership | 1.48 (1.475–1.491) | 1.71 | 2.87 | 0.90 | 61.4 | 64.0 | 44,147,401 | 10.20 |
| [childworkers](testdata/bench/results/linux-amd64-v53-childworkers.json) | Ordinary | 1.59 (1.576–1.600) | 2.30 | 3.73 | 0.99 | 56.2 | 1,648.0 | 162,636 | 11.08 |
| [childworkers](testdata/bench/results/linux-amd64-v53-childworkers.json) | Stock | 1.58 (1.573–1.598) | 2.25 | 3.02 | 0.99 | 61.2 | 1,648.0 | 162,941 | 11.89 |
| [childworkers](testdata/bench/results/linux-amd64-v53-childworkers.json) | Ownership | 2.25 (2.166–2.694) | 3.00 | 4.42 | 1.72 | 71.8 | 1,410.0 | 114,912 | 10.23 |
| [widegate](testdata/bench/results/linux-amd64-v53-widegate.json) | Ordinary | 2.16 (2.156–2.171) | 3.05 | 7.04 | 1.33 | 61.4 | 2,354.0 | 118,848 | 10.89 |
| [widegate](testdata/bench/results/linux-amd64-v53-widegate.json) | Stock | 2.16 (2.142–2.170) | 2.67 | 4.18 | 1.32 | 62.4 | 2,360.0 | 119,151 | 11.79 |
| [widegate](testdata/bench/results/linux-amd64-v53-widegate.json) | Ownership | 2.11 (2.102–2.127) | 2.84 | 4.36 | 1.51 | 69.9 | 1,594.0 | 121,533 | 11.16 |

Against the ordinary fork, median wall time fell 40% for record moves and 34% for removing slice elements. The 128-worker swap reduced median CPU time from 1.02 to 0.85 ms, though p99 latency rose from 4.75 to 5.18 ms. The 257-worker barrier used more CPU (1.51 versus 1.33 ms). Nested workers regressed in median wall time (1.59 to 2.25 ms), CPU time (0.99 to 1.72 ms) and p99 (3.73 to 4.42 ms). Sampled peak RSS was lower for all five workloads. Peak samples can be particularly imprecise for processes this short. Median compilation time ranged from 0.85 ms faster to 0.99 ms slower. Linking was faster in each case.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| movebatch | Ordinary | 11.56 | 9.87 | 20,222.0 | 75.90 | 68.85 | 43,516.0 | 1,891,850 |
| movebatch | Stock | 12.60 | 10.74 | 19,886.0 | 75.90 | 68.70 | 43,428.0 | 1,891,850 |
| movebatch | Ownership | 12.11 | 10.38 | 21,798.0 | 28.26 | 25.10 | 32,220.0 | 56,275 |
| swapgate | Ordinary | 11.44 | 9.85 | 20,288.0 | 73.68 | 66.85 | 43,540.0 | 1,892,191 |
| swapgate | Stock | 12.44 | 10.63 | 19,762.0 | 74.23 | 67.38 | 43,530.0 | 1,892,191 |
| swapgate | Ownership | 12.43 | 10.68 | 21,744.0 | 28.31 | 25.26 | 33,044.0 | 108,280 |
| take | Ordinary | 10.08 | 8.64 | 20,116.0 | 70.37 | 64.04 | 43,528.0 | 1,891,776 |
| take | Stock | 11.05 | 9.34 | 19,798.0 | 71.21 | 64.66 | 43,740.0 | 1,891,776 |
| take | Ownership | 10.20 | 8.68 | 21,072.0 | 26.53 | 23.68 | 32,308.0 | 68,850 |
| childworkers | Ordinary | 11.08 | 9.46 | 20,202.0 | 71.39 | 64.71 | 43,460.0 | 1,892,237 |
| childworkers | Stock | 11.89 | 10.16 | 19,840.0 | 72.27 | 65.90 | 44,190.0 | 1,892,237 |
| childworkers | Ownership | 10.23 | 8.84 | 21,402.0 | 27.66 | 24.69 | 33,074.0 | 103,604 |
| widegate | Ordinary | 10.89 | 9.35 | 20,338.0 | 70.85 | 64.29 | 43,610.0 | 1,910,195 |
| widegate | Stock | 11.79 | 10.05 | 19,920.0 | 72.41 | 65.79 | 44,332.0 | 1,910,195 |
| widegate | Ownership | 11.16 | 9.64 | 21,796.0 | 27.55 | 24.67 | 33,064.0 | 109,007 |

```sh
for w in movebatch swapgate take childworkers widegate
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204
done
```

The [three-toolchain comparison](testdata/bench/measure.py) rotates through all six orders of stock Go, the ordinary fork and ownership mode. The 204 samples per mode use one CPU. The two ordinary executables must match byte for byte before timing. The JSON files record CPU model, affinity and tool digests. The table reports median process times with 95% intervals, including startup. Peak resident memory is sampled from Linux and can miss brief peaks.

[Large joins](testdata/bench/longjoin/main.go) measure output bytes. [Record transfer](testdata/bench/recordsend/main.go) counts records passed through a buffered channel to four workers. [Worker chains](testdata/bench/workerchain/main.go) count launches across four levels. The other two workloads count short joined rows and workers at a start barrier.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Median peak KiB | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [longjoin](testdata/bench/results/linux-amd64-v52-longjoin.json) | Ordinary | 4.45 (4.405–4.517) | 6.15 | 7.68 | 3.35 | 75.8 | 5,346.0 | 1,897,721,956 | 9.20 |
| [longjoin](testdata/bench/results/linux-amd64-v52-longjoin.json) | Stock | 4.42 (4.395–4.482) | 6.02 | 9.23 | 3.33 | 73.8 | 5,380.0 | 1,912,657,238 | 10.39 |
| [longjoin](testdata/bench/results/linux-amd64-v52-longjoin.json) | Ownership | 1.47 (1.467–1.484) | 1.61 | 2.56 | 0.63 | 44.5 | 56.0 | 5,729,246,458 | 9.46 |
| [recordsend](testdata/bench/results/linux-amd64-v52-recordsend.json) | Ordinary | 3.29 (3.281–3.309) | 4.06 | 5.24 | 2.37 | 72.8 | 2,332.0 | 4,973,617 | 14.43 |
| [recordsend](testdata/bench/results/linux-amd64-v52-recordsend.json) | Stock | 3.30 (3.292–3.316) | 3.90 | 5.25 | 2.39 | 72.6 | 2,346.0 | 4,964,665 | 14.84 |
| [recordsend](testdata/bench/results/linux-amd64-v52-recordsend.json) | Ownership | 2.07 (2.070–2.081) | 2.23 | 2.43 | 1.23 | 57.1 | 116.0 | 7,896,191 | 13.45 |
| [workerchain](testdata/bench/results/linux-amd64-v52-workerchain.json) | Ordinary | 2.14 (2.134–2.150) | 2.38 | 3.14 | 1.27 | 60.9 | 2,352.0 | 480,411 | 11.12 |
| [workerchain](testdata/bench/results/linux-amd64-v52-workerchain.json) | Stock | 2.15 (2.139–2.154) | 2.56 | 4.07 | 1.27 | 60.9 | 2,352.0 | 479,024 | 11.92 |
| [workerchain](testdata/bench/results/linux-amd64-v52-workerchain.json) | Ownership | 5.76 (5.747–5.772) | 6.58 | 11.35 | 4.65 | 81.1 | 3,230.0 | 178,572 | 11.78 |
| [join](testdata/bench/results/linux-amd64-v52-join.json) | Ordinary | 11.95 (11.794–12.084) | 13.63 | 25.75 | 10.53 | 87.7 | 5,644.0 | 8,368,587 | 9.83 |
| [join](testdata/bench/results/linux-amd64-v52-join.json) | Stock | 11.94 (11.806–12.049) | 13.42 | 14.44 | 10.55 | 88.4 | 5,640.0 | 8,377,044 | 10.39 |
| [join](testdata/bench/results/linux-amd64-v52-join.json) | Ownership | 8.52 (8.506–8.548) | 9.73 | 15.01 | 7.53 | 85.9 | 44.0 | 11,738,427 | 9.76 |
| [widegate](testdata/bench/results/linux-amd64-v52-widegate.json) | Ordinary | 2.15 (2.140–2.163) | 2.32 | 2.89 | 1.30 | 61.0 | 2,360.0 | 119,740 | 11.06 |
| [widegate](testdata/bench/results/linux-amd64-v52-widegate.json) | Stock | 2.15 (2.138–2.162) | 2.84 | 4.14 | 1.31 | 62.1 | 2,360.0 | 119,665 | 11.72 |
| [widegate](testdata/bench/results/linux-amd64-v52-widegate.json) | Ownership | 2.11 (2.102–2.117) | 2.69 | 3.07 | 1.50 | 71.2 | 1,600.0 | 121,705 | 11.51 |

Compared with the ordinary fork, median process time fell by 67% for long joins, 37% for record transfers and 29% for short joins. The barrier took 2.11 ms versus 2.15 ms, but median CPU time increased from 1.30 to 1.50 ms and p99 rose from 2.89 to 3.07 ms. Four workloads had lower sampled peak RSS. The worker chain regressed on all three measures. Median wall time increased from 2.14 to 5.76 ms, CPU time from 1.27 to 4.65 ms and sampled peak RSS from 2,352 to 3,230 KiB. Its p99 increased from 3.14 to 11.35 ms. Median compiler time ranged from 0.98 ms faster to 0.66 ms slower. Short process lifetimes make individual RSS samples and tail percentiles particularly sensitive to scheduling.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| longjoin | Ordinary | 9.20 | 7.82 | 16,576.0 | 73.59 | 67.20 | 48,088.0 | 1,909,929 |
| longjoin | Stock | 10.39 | 8.73 | 19,892.0 | 75.18 | 68.43 | 48,116.0 | 1,909,929 |
| longjoin | Ownership | 9.46 | 8.03 | 20,750.0 | 26.04 | 23.34 | 32,400.0 | 70,426 |
| recordsend | Ordinary | 14.43 | 12.54 | 20,780.0 | 70.45 | 64.08 | 43,850.0 | 1,892,793 |
| recordsend | Stock | 14.84 | 12.74 | 20,820.0 | 70.93 | 64.66 | 43,986.0 | 1,892,793 |
| recordsend | Ownership | 13.45 | 11.51 | 22,002.0 | 28.03 | 25.10 | 33,112.0 | 115,559 |
| workerchain | Ordinary | 11.12 | 9.55 | 20,182.0 | 68.59 | 62.36 | 44,034.0 | 1,896,592 |
| workerchain | Stock | 11.92 | 10.26 | 20,060.0 | 69.30 | 63.28 | 44,050.0 | 1,896,592 |
| workerchain | Ownership | 11.78 | 10.20 | 21,288.0 | 27.06 | 24.18 | 33,044.0 | 103,974 |
| join | Ordinary | 9.83 | 8.38 | 16,828.0 | 73.14 | 66.85 | 48,306.0 | 1,913,025 |
| join | Stock | 10.39 | 8.79 | 19,998.0 | 74.09 | 67.80 | 48,268.0 | 1,913,025 |
| join | Ownership | 9.76 | 8.23 | 21,176.0 | 25.45 | 22.86 | 32,104.0 | 67,240 |
| widegate | Ordinary | 11.06 | 9.46 | 20,060.0 | 70.94 | 64.67 | 43,560.0 | 1,910,195 |
| widegate | Stock | 11.72 | 10.02 | 19,912.0 | 72.59 | 66.02 | 44,346.0 | 1,910,195 |
| widegate | Ownership | 11.51 | 9.91 | 21,416.0 | 27.61 | 24.68 | 33,090.0 | 109,047 |

```sh
for w in longjoin recordsend workerchain join widegate
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204
done
```

[Guarded hex conversion](testdata/bench/guardhex/main.go) selects a writable buffer across branches before encoding 4,096 blocks. [String lists](testdata/bench/listview/main.go) join views of 16,384 records. [Loop defers](testdata/bench/defermask/main.go) register 266,240 calls, ranging from one to 64 per frame. [Nested launches](testdata/bench/childworkers/main.go) deliver one value from each of 129 parents and 129 children. Throughput counts input bytes, records, deferred calls and workers respectively. The table reports 201 alternating samples per mode and 95% confidence intervals for median process wall time.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Median peak KiB | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [guardhex](testdata/bench/results/linux-amd64-v51-guardhex.json) | Ordinary | 6.25 (6.206–6.325) | 8.24 | 14.67 | 5.35 | 83.0 | 1,796 | 670,843,165 | 10.01 |
| [guardhex](testdata/bench/results/linux-amd64-v51-guardhex.json) | Ownership | 4.64 (4.502–4.932) | 5.94 | 7.97 | 3.89 | 81.8 | 44 | 904,578,227 | 9.45 |
| [listview](testdata/bench/results/linux-amd64-v51-listview.json) | Ordinary | 3.17 (2.771–3.217) | 5.45 | 35.71 | 2.24 | 69.8 | 2,132 | 5,162,642 | 8.85 |
| [listview](testdata/bench/results/linux-amd64-v51-listview.json) | Ownership | 2.02 (2.014–2.037) | 2.27 | 4.10 | 1.25 | 61.4 | 52 | 8,095,010 | 8.73 |
| [defermask](testdata/bench/results/linux-amd64-v51-defermask.json) | Ordinary | 11.81 (11.696–11.956) | 16.73 | 39.83 | 10.41 | 85.9 | 5,856 | 22,545,764 | 9.20 |
| [defermask](testdata/bench/results/linux-amd64-v51-defermask.json) | Ownership | 1.46 (1.448–1.479) | 1.73 | 3.06 | 0.80 | 54.9 | 20 | 182,114,302 | 9.68 |
| [childworkers](testdata/bench/results/linux-amd64-v51-childworkers.json) | Ordinary | 1.49 (1.478–1.507) | 2.13 | 9.36 | 0.84 | 54.9 | 1,664 | 173,580 | 10.12 |
| [childworkers](testdata/bench/results/linux-amd64-v51-childworkers.json) | Ownership | 2.09 (2.079–2.106) | 3.34 | 7.14 | 1.56 | 66.9 | 1,408 | 123,299 | 9.88 |
| [widegate](testdata/bench/results/linux-amd64-v51-widegate.json) | Ordinary | 1.49 (1.470–1.543) | 2.22 | 3.42 | 1.03 | 59.4 | 1,772 | 172,260 | 9.85 |
| [widegate](testdata/bench/results/linux-amd64-v51-widegate.json) | Ownership | 2.07 (2.056–2.073) | 2.70 | 3.55 | 1.37 | 67.1 | 1,536 | 124,436 | 10.15 |

On this host, median process time fell by 26% for guarded encoding, 36% for joining views and 88% for deferred calls. Both worker workloads used more CPU and took 39–40% longer at the median. The nested workload's p99 fell from 9.36 to 7.14 ms, while the barrier's rose from 3.42 to 3.55 ms. These timings include process startup. All five workloads used less sampled peak resident memory. Short runs can finish between samples. Median compiler time ranged from 0.56 ms faster to 0.48 ms slower.

```sh
for w in guardhex listview defermask childworkers widegate
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --samples 201
done
```

The [partition workload](testdata/bench/partition/main.go) rotates a 4,096-element slice at 8,192 dynamic split points. The [hex workload](testdata/bench/hexencode/main.go) processes 4,096 blocks of 1,024 bytes, encoding each block into a string and a caller buffer and comparing both outputs. Throughput counts elements and input bytes respectively. The other four workloads count workers and repeat the earlier comparison after grouping fixed-size stacks. The table reports 201 alternating samples per mode and 95% confidence intervals for median process wall time.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Median peak KiB | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [partition](testdata/bench/results/linux-amd64-v50-partition.json) | Ordinary | 23.16 (23.038–23.316) | 32.69 | 44.30 | 21.25 | 89.5 | 1,744 | 1,448,701,270 | 11.72 |
| [partition](testdata/bench/results/linux-amd64-v50-partition.json) | Ownership | 21.53 (21.456–21.659) | 26.58 | 39.60 | 19.79 | 89.7 | 104 | 1,558,482,711 | 10.83 |
| [hexencode](testdata/bench/results/linux-amd64-v50-hexencode.json) | Ordinary | 16.27 (16.116–16.388) | 21.79 | 77.64 | 14.42 | 87.1 | 6,532 | 257,723,130 | 10.11 |
| [hexencode](testdata/bench/results/linux-amd64-v50-hexencode.json) | Ownership | 13.83 (13.720–13.883) | 16.31 | 23.61 | 12.34 | 88.4 | 56 | 303,193,588 | 9.22 |
| [widejoin](testdata/bench/results/linux-amd64-v50-widejoin.json) | Ordinary | 1.48 (1.463–1.504) | 2.41 | 8.65 | 0.86 | 56.0 | 1,824 | 174,534 | 8.92 |
| [widejoin](testdata/bench/results/linux-amd64-v50-widejoin.json) | Ownership | 2.06 (2.050–2.072) | 2.50 | 5.26 | 1.26 | 63.6 | 1,280 | 125,323 | 9.26 |
| [widegate](testdata/bench/results/linux-amd64-v50-widegate.json) | Ordinary | 1.43 (1.423–1.438) | 2.06 | 4.18 | 0.97 | 66.7 | 1,776 | 179,914 | 9.07 |
| [widegate](testdata/bench/results/linux-amd64-v50-widegate.json) | Ownership | 2.04 (2.037–2.049) | 2.20 | 5.91 | 1.25 | 62.6 | 1,536 | 125,768 | 9.48 |
| [taskbatch](testdata/bench/results/linux-amd64-v50-taskbatch.json) | Ordinary | 6.76 (6.682–6.893) | 8.42 | 14.42 | 5.63 | 82.9 | 12,416 | 605,898 | 8.67 |
| [taskbatch](testdata/bench/results/linux-amd64-v50-taskbatch.json) | Ownership | 2.03 (2.024–2.035) | 2.20 | 3.83 | 1.21 | 61.2 | 256 | 2,019,630 | 10.00 |
| [postjoin](testdata/bench/results/linux-amd64-v50-postjoin.json) | Ordinary | 3.25 (3.224–3.285) | 4.35 | 6.49 | 2.47 | 74.4 | 2,368 | 2,543,748 | 8.77 |
| [postjoin](testdata/bench/results/linux-amd64-v50-postjoin.json) | Ownership | 2.63 (2.615–2.669) | 3.37 | 5.52 | 2.20 | 78.7 | 216 | 3,139,222 | 10.42 |

On this host, ownership mode reduced median process time by 7% for partitioning, 15% for hex encoding, 70% for batched launches and 19% for repeated groups. All six cases used less peak resident memory. The two wide groups still took 39–43% longer at the median and consumed more CPU time. Their p99 times moved in opposite directions. The start barrier rose from 4.18 to 5.91 ms and the dependent group fell from 8.65 to 5.26 ms. Median compilation took less time for the two data workloads and 0.34–1.65 ms longer for the four worker programs. The measurements include process startup and do not isolate the cost of stack reservations.

```sh
for w in partition hexencode widejoin widegate taskbatch postjoin
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --samples 201
done
```

The [chain workload](testdata/bench/popchain/main.go) pushes, visits and removes 65,536 payloads across 256 batches. The [decoder](testdata/bench/packetdecode/main.go) encodes and decodes 131,072 eight-byte headers. The flat pointer slice and pointer-free chain workloads provide separate measurements for [moves](testdata/bench/take/main.go) and [traversal](testdata/bench/traverse/main.go). The three recursion workloads measure branching, linear calls and repeated stack growth. Throughput counts items, leaves or recursive steps as appropriate. The table reports 201 alternating samples per mode and 95% confidence intervals for median process wall time.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Median peak KiB | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [popchain](testdata/bench/results/linux-amd64-v49-popchain.json) | Ordinary | 3.76 (3.745–3.795) | 4.50 | 18.37 | 2.86 | 76.0 | 4,076 | 17,432,574 | 8.42 |
| [popchain](testdata/bench/results/linux-amd64-v49-popchain.json) | Ownership | 1.42 (1.407–1.432) | 1.64 | 3.54 | 0.90 | 61.9 | 60 | 46,165,540 | 9.24 |
| [packetdecode](testdata/bench/results/linux-amd64-v49-packetdecode.json) | Ordinary | 3.80 (3.773–3.814) | 4.76 | 12.33 | 2.90 | 76.2 | 2,644 | 34,498,197 | 9.30 |
| [packetdecode](testdata/bench/results/linux-amd64-v49-packetdecode.json) | Ownership | 2.59 (2.586–2.608) | 3.29 | 4.40 | 1.81 | 70.2 | 20 | 50,535,965 | 8.75 |
| [take](testdata/bench/results/linux-amd64-v49-take.json) | Ordinary | 2.05 (2.036–2.059) | 2.82 | 10.81 | 1.28 | 63.9 | 2,072 | 32,007,267 | 8.88 |
| [take](testdata/bench/results/linux-amd64-v49-take.json) | Ownership | 1.42 (1.414–1.431) | 1.65 | 3.92 | 0.87 | 61.1 | 64 | 46,014,297 | 8.58 |
| [traverse](testdata/bench/results/linux-amd64-v49-traverse.json) | Ordinary | 23.67 (23.248–24.033) | 34.69 | 122.40 | 21.40 | 88.5 | 14,924 | 22,153,074 | 8.22 |
| [traverse](testdata/bench/results/linux-amd64-v49-traverse.json) | Ownership | 3.27 (3.247–3.291) | 4.61 | 11.85 | 2.68 | 79.2 | 8,296 | 160,360,625 | 8.92 |
| [descent](testdata/bench/results/linux-amd64-v49-descent.json) | Ordinary | 5.48 (5.447–5.499) | 6.31 | 12.02 | 4.49 | 82.8 | 1,660 | 191,423,952 | 6.85 |
| [descent](testdata/bench/results/linux-amd64-v49-descent.json) | Ownership | 3.79 (3.770–3.817) | 4.58 | 6.02 | 3.28 | 83.2 | 36 | 276,657,961 | 7.37 |
| [recursion](testdata/bench/results/linux-amd64-v49-recursion.json) | Ordinary | 4.17 (3.812–4.232) | 4.46 | 6.09 | 3.28 | 80.5 | 1,888 | 251,683,892 | 6.76 |
| [recursion](testdata/bench/results/linux-amd64-v49-recursion.json) | Ownership | 3.14 (2.655–3.144) | 3.26 | 3.40 | 2.25 | 77.9 | 132 | 334,369,266 | 6.82 |
| [deepstack](testdata/bench/results/linux-amd64-v49-deepstack.json) | Ordinary | 22.97 (22.844–23.280) | 26.88 | 53.57 | 20.86 | 90.1 | 14,108 | 22,823,261 | 8.08 |
| [deepstack](testdata/bench/results/linux-amd64-v49-deepstack.json) | Ownership | 16.92 (16.856–17.319) | 19.02 | 24.14 | 15.52 | 89.6 | 4,260 | 30,992,831 | 8.22 |

Median process wall time, CPU time and peak resident memory were lower on all seven workloads in this run. Branching descent fell from 5.48 to 3.79 ms and its p99 from 12.02 to 6.02 ms. Compilation of the chain removal workload took 0.82 ms longer. These short processes include startup and teardown. The traversal comparison also changes the representation from linked nodes to contiguous payloads.

```sh
for w in popchain packetdecode take traverse descent recursion deepstack
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --samples 201
done
```

The [start barrier](testdata/bench/widegate/main.go) waits for 257 workers before closing one of two channels. The [dependent group](testdata/bench/widejoin/main.go) launches 129 receivers before 129 senders and joins all of them. The [batched group](testdata/bench/taskbatch/main.go) and [repeated groups](testdata/bench/postjoin/main.go) measure independent tasks with slot reuse. Throughput counts individual launches. The table reports 201 alternating samples per mode and 95% confidence intervals for median process wall time.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Median peak KiB | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [widegate](testdata/bench/results/linux-amd64-v48-widegate.json) | Ordinary | 2.08 (2.055–2.116) | 3.17 | 10.50 | 1.23 | 61.2 | 2,304 | 123,326 | 10.32 |
| [widegate](testdata/bench/results/linux-amd64-v48-widegate.json) | Ownership | 2.69 (2.661–2.703) | 3.81 | 10.05 | 1.78 | 64.7 | 1,556 | 95,679 | 10.55 |
| [widejoin](testdata/bench/results/linux-amd64-v48-widejoin.json) | Ordinary | 1.54 (1.517–1.569) | 2.41 | 7.72 | 1.00 | 59.2 | 1,684 | 167,507 | 9.31 |
| [widejoin](testdata/bench/results/linux-amd64-v48-widejoin.json) | Ownership | 2.09 (2.079–2.109) | 3.33 | 6.21 | 1.48 | 69.7 | 1,096 | 123,370 | 10.04 |
| [taskbatch](testdata/bench/results/linux-amd64-v48-taskbatch.json) | Ordinary | 7.67 (7.528–7.908) | 14.30 | 39.20 | 6.40 | 79.9 | 12,420 | 533,932 | 9.42 |
| [taskbatch](testdata/bench/results/linux-amd64-v48-taskbatch.json) | Ownership | 2.08 (2.066–2.095) | 2.52 | 5.35 | 1.23 | 60.2 | 252 | 1,965,524 | 11.41 |
| [postjoin](testdata/bench/results/linux-amd64-v48-postjoin.json) | Ordinary | 3.63 (3.513–3.746) | 4.95 | 13.50 | 2.66 | 73.3 | 2,364 | 2,271,300 | 9.47 |
| [postjoin](testdata/bench/results/linux-amd64-v48-postjoin.json) | Ownership | 2.69 (2.671–2.714) | 3.58 | 4.81 | 2.17 | 77.8 | 212 | 3,072,691 | 11.18 |

On this pinned CPU, the two workloads that require all workers to start together took 29% and 36% longer at the median in ownership mode. Median process CPU time increased by 0.55 and 0.48 ms. The batched and repeated groups took 73% and 26% less wall time and used less CPU time. All four workloads had lower median peak RSS. Median compilation took 0.23 to 1.99 ms longer. The measured p99 decreased in each case, though only a few of the 201 samples determine that percentile.

```sh
for w in widegate widejoin taskbatch postjoin
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --samples 201
done
```

The [record workload](testdata/bench/recordreplace/main.go) replaces a parent and then promotes its child in each of 65,536 iterations. The [slice workload](testdata/bench/take/main.go) pushes and pops 256 elements per batch over 256 batches. Two recursive workloads measure [branching](testdata/bench/descent/main.go) and [linear](testdata/bench/recursion/main.go) calls. Throughput counts replacements followed by promotions, pairs of pushes and pops, leaves or linear steps respectively. The table reports 201 alternating samples per mode and 95% confidence intervals for median process wall time.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Median peak KiB | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [recordreplace](testdata/bench/results/linux-amd64-v47-recordreplace.json) | Ordinary | 5.41 (5.070–5.505) | 6.49 | 9.71 | 4.39 | 81.9 | 3,628 | 12,110,172 | 8.43 |
| [recordreplace](testdata/bench/results/linux-amd64-v47-recordreplace.json) | Ownership | 3.16 (3.140–3.179) | 3.72 | 5.18 | 2.27 | 75.8 | 24 | 20,734,857 | 8.39 |
| [take](testdata/bench/results/linux-amd64-v47-take.json) | Ordinary | 2.08 (2.058–2.104) | 3.28 | 9.03 | 1.44 | 65.3 | 2,028 | 31,480,934 | 9.32 |
| [take](testdata/bench/results/linux-amd64-v47-take.json) | Ownership | 1.43 (1.425–1.439) | 2.32 | 3.55 | 0.88 | 61.1 | 64 | 45,680,573 | 9.42 |
| [descent](testdata/bench/results/linux-amd64-v47-descent.json) | Ordinary | 5.57 (5.549–5.593) | 7.11 | 11.13 | 4.67 | 83.8 | 1,660 | 188,135,427 | 7.56 |
| [descent](testdata/bench/results/linux-amd64-v47-descent.json) | Ownership | 6.15 (6.129–6.167) | 8.24 | 14.04 | 5.12 | 82.8 | 36 | 170,514,802 | 7.81 |
| [recursion](testdata/bench/results/linux-amd64-v47-recursion.json) | Ordinary | 4.37 (4.364–4.389) | 5.16 | 12.85 | 3.56 | 78.9 | 1,888 | 239,683,882 | 7.95 |
| [recursion](testdata/bench/results/linux-amd64-v47-recursion.json) | Ownership | 4.50 (4.434–4.581) | 5.93 | 9.54 | 3.86 | 82.2 | 132 | 233,075,831 | 8.07 |

Record replacement and last-element transfer reduced median wall time by 42% and 31% respectively. Median CPU time fell from 4.39 to 2.27 ms and from 1.44 to 0.88 ms. Peak RSS was lower in all four workloads. These process measurements include startup and do not isolate allocation cost.

Branching descent still took 10% longer in ownership mode. Median CPU time rose from 4.67 to 5.12 ms and p99 wall time rose from 11.13 to 14.04 ms. Linear recursion took 3% longer at the median despite a lower p99. The median compile time fell by 0.04 ms on record replacement and rose by 0.10 to 0.25 ms on the other three programs. The measurements support a workload-specific benefit and leave recursive call overhead open.

```sh
for w in recordreplace take descent recursion
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --samples 201
done
```

The [forwarding workload](testdata/bench/interfaceparams/main.go) calls two private helpers for each of 1,048,576 bytes. The [buffer workload](testdata/bench/readfull/main.go) fills 131,072 eight-byte buffers with `io.ReadFull` and checks the final partial read. The [mixed reader](testdata/bench/mixedread/main.go) makes two calls per round with different concrete types. Each [stack descent](testdata/bench/deepstack/main.go) holds a pointer into its caller for 4,096 levels. The [joined loop](testdata/bench/postjoin/main.go) checks all 129 results after each of 64 joins. Throughput counts forwarded bytes, buffers, pairs of reads, recursive steps or worker launches respectively. The table reports 201 alternating samples per mode and 95% confidence intervals for median process wall time.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Median peak KiB | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [interfaceparams](testdata/bench/results/linux-amd64-v46-interfaceparams.json) | Ordinary | 7.26 (7.232–7.300) | 9.95 | 20.72 | 6.12 | 82.6 | 1,680 | 144,414,809 | 10.44 |
| [interfaceparams](testdata/bench/results/linux-amd64-v46-interfaceparams.json) | Ownership | 5.60 (5.576–5.620) | 6.96 | 9.75 | 4.70 | 82.4 | 20 | 187,283,305 | 10.80 |
| [readfull](testdata/bench/results/linux-amd64-v46-readfull.json) | Ordinary | 5.11 (5.039–5.233) | 7.16 | 14.11 | 4.30 | 80.4 | 1,680 | 25,667,744 | 10.56 |
| [readfull](testdata/bench/results/linux-amd64-v46-readfull.json) | Ownership | 3.96 (3.857–4.129) | 5.26 | 6.90 | 3.32 | 81.2 | 20 | 33,126,512 | 12.30 |
| [mixedread](testdata/bench/results/linux-amd64-v46-mixedread.json) | Ordinary | 4.95 (4.865–4.995) | 7.33 | 10.30 | 3.93 | 79.7 | 1,680 | 26,502,600 | 11.27 |
| [mixedread](testdata/bench/results/linux-amd64-v46-mixedread.json) | Ownership | 3.26 (3.233–3.275) | 4.12 | 6.09 | 2.61 | 77.9 | 24 | 40,266,671 | 14.55 |
| [deepstack](testdata/bench/results/linux-amd64-v46-deepstack.json) | Ordinary | 25.51 (24.954–25.812) | 30.11 | 46.83 | 22.90 | 89.3 | 14,112 | 20,548,535 | 9.12 |
| [deepstack](testdata/bench/results/linux-amd64-v46-deepstack.json) | Ownership | 21.33 (21.162–21.521) | 25.24 | 54.24 | 19.15 | 88.4 | 4,260 | 24,580,030 | 9.46 |
| [postjoin](testdata/bench/results/linux-amd64-v46-postjoin.json) | Ordinary | 3.73 (3.599–3.811) | 5.80 | 7.03 | 2.74 | 74.8 | 2,384 | 2,210,631 | 9.95 |
| [postjoin](testdata/bench/results/linux-amd64-v46-postjoin.json) | Ownership | 2.68 (2.666–2.693) | 3.78 | 4.85 | 2.14 | 77.3 | 136 | 3,081,339 | 11.44 |

On this host all five checked programs had lower median wall time, CPU time and reported peak resident memory. The mixed reader had the largest throughput gain, from 26.5 to 40.3 million read pairs per second. Its median compile time also rose the most, from 11.27 to 14.55 ms. All five compiled more slowly. Deep recursion used 4,260 KiB at the median peak compared with 14,112 KiB for ordinary Go, but its p99 wall time rose from 46.83 to 54.24 ms. Resident measurements exclude untouched pages in virtual stack reservations. Whole-process timings include startup, and the p99 estimates are sensitive to a few slow samples.

```sh
for w in interfaceparams readfull mixedread deepstack postjoin
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --samples 201
done
```

The [binary tree](testdata/bench/descent/main.go) counts 1,048,576 leaves. The [shared read loop](testdata/bench/sharedread/main.go) makes two calls per iteration for 1,048,576 iterations. Each iteration selects one of two owners as its second argument. The [worker workload](testdata/bench/taskfields/main.go) reads two fields from a 16,400-byte object and verifies 4,097 indexed results after the join. The table reports 201 alternating samples per mode and 95% confidence intervals for median process wall time.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Median peak KiB | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [descent](testdata/bench/results/linux-amd64-v45-descent.json) | Ordinary | 5.52 (5.507–5.556) | 6.29 | 7.91 | 4.62 | 83.6 | 1,660 | 189,887,834 | 7.43 |
| [descent](testdata/bench/results/linux-amd64-v45-descent.json) | Ownership | 7.33 (7.305–7.355) | 8.16 | 10.57 | 6.34 | 86.4 | 32 | 143,086,021 | 7.59 |
| [sharedread](testdata/bench/results/linux-amd64-v45-sharedread.json) | Ordinary | 5.53 (5.500–5.570) | 6.58 | 12.18 | 4.53 | 81.8 | 1,660 | 189,516,597 | 8.89 |
| [sharedread](testdata/bench/results/linux-amd64-v45-sharedread.json) | Ownership | 3.81 (3.784–3.828) | 4.67 | 7.49 | 3.15 | 78.1 | 24 | 275,538,259 | 8.95 |
| [taskfields](testdata/bench/results/linux-amd64-v45-taskfields.json) | Ordinary | 6.80 (6.713–6.922) | 8.20 | 15.40 | 5.71 | 82.5 | 12,464 | 602,305 | 9.26 |
| [taskfields](testdata/bench/results/linux-amd64-v45-taskfields.json) | Ownership | 2.02 (2.013–2.025) | 2.16 | 2.44 | 1.18 | 58.7 | 184 | 2,029,288 | 10.87 |

In this run, median CPU time fell from 4.53 to 3.15 ms for shared reads and from 5.71 to 1.18 ms for worker results. Worker throughput rose from 602,305 to 2,029,288 launches per second, including process startup, at a median compile cost of 1.61 ms more. Recursive descent regressed. Median wall time rose from 5.52 to 7.33 ms, CPU time rose from 4.62 to 6.34 ms and p99 wall time rose from 7.91 to 10.57 ms. All three programs had lower reported peak resident memory in checked mode. The memory figures measure entire processes, including their different startup paths.

```sh
for w in descent sharedread taskfields
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --samples 201
done
```

The [parser](testdata/bench/errorflow/main.go) decodes 1,048,576 two-digit numbers through three calls. Half succeed. The first digit fails in one quarter of calls and the second digit fails in the other quarter. The [paired token workload](testdata/bench/recordparse/main.go) visits 32,768 nested records. Half the iterations take an error exit. In the rest it moves the tail into a new binding before reading it. The table reports 201 alternating samples per mode and 95% confidence intervals for median process wall time.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Median peak KiB | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [errorflow](testdata/bench/results/linux-amd64-v43-errorflow.json) | Ordinary | 15.74 (15.620–15.881) | 20.28 | 56.59 | 14.05 | 87.7 | 6,220 | 66,636,434 | 10.64 |
| [errorflow](testdata/bench/results/linux-amd64-v43-errorflow.json) | Ownership | 7.85 (7.381–7.900) | 9.04 | 10.83 | 6.70 | 87.5 | 24 | 133,619,966 | 11.56 |
| [recordparse](testdata/bench/results/linux-amd64-v43-recordparse.json) | Ordinary | 2.12 (2.074–2.556) | 3.44 | 5.46 | 1.65 | 70.7 | 2,252 | 15,422,834 | 9.82 |
| [recordparse](testdata/bench/results/linux-amd64-v43-recordparse.json) | Ownership | 1.42 (1.416–1.430) | 1.61 | 2.44 | 0.68 | 49.3 | 32 | 22,998,735 | 10.44 |

On this host the checked parser took about half the median wall time of ordinary Go, and the paired token workload took about two thirds. Median compilation cost rose by 0.92 ms and 0.62 ms respectively. These measurements include process startup. The harness samples the Linux RSS high-water mark after exec and can miss short peaks. The allocation ledger tracks logical payload bytes separately.

```sh
for w in errorflow recordparse
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --samples 201
done
```

The [temporary workload](testdata/bench/temporaries/main.go) performs 32,768 iterations. Each adds the values of two borrowed arguments and discards a third result after updating a checksum. The [commit](testdata/bench/commit/main.go) and [release](testdata/bench/release/main.go) workloads exercise existing replacement and exit paths. Rates count iterations. The table reports 201 alternating samples per mode and 95% confidence intervals for median process wall time.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Median peak KiB | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [temporaries](testdata/bench/results/linux-amd64-v41-temporaries.json) | Ordinary | 2.56 (2.340–2.611) | 3.10 | 10.09 | 1.70 | 66.9 | 2,256 | 12,775,621 | 8.57 |
| [temporaries](testdata/bench/results/linux-amd64-v41-temporaries.json) | Ownership | 1.43 (1.419–1.449) | 1.84 | 2.79 | 0.92 | 62.7 | 24 | 22,909,046 | 8.66 |
| [commit](testdata/bench/results/linux-amd64-v41-commit.json) | Ordinary | 13.52 (13.405–13.636) | 16.68 | 49.84 | 11.92 | 86.5 | 5,776 | 19,389,624 | 9.57 |
| [commit](testdata/bench/results/linux-amd64-v41-commit.json) | Ownership | 5.72 (5.654–6.096) | 7.02 | 9.71 | 4.98 | 84.9 | 24 | 45,794,384 | 9.66 |
| [release](testdata/bench/results/linux-amd64-v41-release.json) | Ordinary | 10.82 (10.741–10.894) | 13.40 | 31.28 | 9.42 | 86.0 | 5,820 | 92,438,597 | 8.58 |
| [release](testdata/bench/results/linux-amd64-v41-release.json) | Ownership | 8.49 (8.454–8.531) | 10.43 | 15.36 | 7.37 | 85.9 | 20 | 117,775,850 | 8.81 |

On this host median process time fell by 44% for temporary arguments, 58% for replacement and 22% for release. Median compilation took 0.09–0.23 ms longer. These short processes include startup and shutdown. Kernel peak RSS accounting has limited precision for small processes. The allocation ledger measures simultaneous live payload separately. These comparisons cannot isolate the effect of temporary lowering from other differences between the runtimes.

```sh
for w in temporaries commit release
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --samples 201
done
```

The [large task group](testdata/bench/taskbatch/main.go) launches 4,097 indexed tasks with one explicit wait. The [repeated group](testdata/bench/repeatjoin/main.go) has 128 waits for groups of 64. The [small group workload](testdata/bench/waitgroup/main.go) exercises the unbatched path. Rates count launches for the first two workloads and scalar additions for waitgroup. The two [argument](testdata/bench/nestedargs/main.go) [workloads](testdata/bench/temporaries/main.go) count loop iterations. The table reports 201 alternating samples per mode and 95% confidence intervals for median process wall time.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Median peak KiB | Operations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [taskbatch](testdata/bench/results/linux-amd64-v42-taskbatch.json) | Ordinary | 6.65 (6.613–6.715) | 7.88 | 13.46 | 5.53 | 82.6 | 12,416 | 615,741 | 8.54 |
| [taskbatch](testdata/bench/results/linux-amd64-v42-taskbatch.json) | Ownership | 2.00 (2.002–2.008) | 2.12 | 2.18 | 1.17 | 60.1 | 176 | 2,043,949 | 10.41 |
| [repeatjoin](testdata/bench/results/linux-amd64-v42-repeatjoin.json) | Ordinary | 3.22 (3.200–3.233) | 3.95 | 5.50 | 2.43 | 74.2 | 2,244 | 2,545,052 | 8.60 |
| [repeatjoin](testdata/bench/results/linux-amd64-v42-repeatjoin.json) | Ownership | 2.61 (2.605–2.627) | 3.34 | 4.12 | 2.17 | 79.4 | 140 | 3,134,486 | 9.96 |
| [waitgroup](testdata/bench/results/linux-amd64-v42-waitgroup.json) | Ordinary | 21.95 (21.878–22.047) | 25.14 | 29.02 | 20.21 | 90.8 | 1,692 | 2,915,900,862 | 9.27 |
| [waitgroup](testdata/bench/results/linux-amd64-v42-waitgroup.json) | Ownership | 19.30 (19.125–19.395) | 21.44 | 24.88 | 18.40 | 94.7 | 128 | 3,315,811,001 | 10.13 |
| [nestedargs](testdata/bench/results/linux-amd64-v42-nestedargs.json) | Ordinary | 2.59 (2.584–2.597) | 2.73 | 3.29 | 1.80 | 70.1 | 2,488 | 12,656,966 | 8.22 |
| [nestedargs](testdata/bench/results/linux-amd64-v42-nestedargs.json) | Ownership | 1.40 (1.396–1.408) | 2.03 | 2.10 | 1.06 | 69.4 | 24 | 23,347,646 | 8.63 |
| [temporaries](testdata/bench/results/linux-amd64-v42-temporaries.json) | Ordinary | 2.09 (2.065–2.156) | 2.83 | 5.64 | 1.59 | 70.5 | 2,232 | 15,647,130 | 8.39 |
| [temporaries](testdata/bench/results/linux-amd64-v42-temporaries.json) | Ownership | 1.41 (1.400–1.428) | 1.76 | 3.85 | 0.91 | 62.2 | 24 | 23,210,349 | 8.66 |

```sh
for w in taskbatch repeatjoin waitgroup nestedargs temporaries
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --samples 201
done
```

For the 4,097-task group the median elapsed time fell from 6.65 ms to 2.00 ms. Peak RSS at the median fell from 12,416 KiB to 176 KiB. Batching is allowed only when no task needs a later launch to make progress. The five workloads above all used less median CPU time in ownership mode. Median compile time increased by 0.27–1.87 ms. These figures include process startup on a single CPU and do not establish parallel scaling.

The [clipping workload](testdata/bench/clip/main.go) takes 1,048,576 variable windows, clips the capacity of each one and writes through it. The [byte trim workload](testdata/bench/bytetrim/main.go) trims spaces, a prefix and a suffix from the same buffer 65,536 times. Throughput counts windows for clipping and calls for byte trimming. The string trim and byte view rows rerun earlier workloads. Each comparison alternated 51 samples per mode on CPU 4 with `GOMAXPROCS=1`.

| Workload | Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | CPU % | Median peak KiB | Units/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [clip](testdata/bench/results/linux-amd64-v39-clip.json) | Ordinary | 10.15 | 2.03 | 2.73 | 1.35 | 65.2 | 1,664 | 517,757,781 |
| [clip](testdata/bench/results/linux-amd64-v39-clip.json) | Ownership | 9.53 | 2.60 | 4.19 | 1.92 | 74.8 | 32 | 403,239,059 |
| [bytetrim](testdata/bench/results/linux-amd64-v39-bytetrim.json) | Ordinary | 10.51 | 2.61 | 3.33 | 1.72 | 69.7 | 1,652 | 75,212,057 |
| [bytetrim](testdata/bench/results/linux-amd64-v39-bytetrim.json) | Ownership | 9.59 | 2.61 | 3.71 | 2.11 | 78.1 | 44 | 75,242,337 |
| [trim](testdata/bench/results/linux-amd64-v39-trim.json) | Ordinary | 8.83 | 9.90 | 13.76 | 8.74 | 87.6 | 1,672 | 13,241,380 |
| [trim](testdata/bench/results/linux-amd64-v39-trim.json) | Ownership | 9.25 | 9.30 | 11.40 | 8.26 | 86.0 | 72 | 14,096,513 |
| [byteview](testdata/bench/results/linux-amd64-v39-byteview.json) | Ordinary | 8.16 | 8.43 | 9.49 | 7.30 | 85.0 | 6,328 | 3,982,091,858 |
| [byteview](testdata/bench/results/linux-amd64-v39-byteview.json) | Ownership | 8.26 | 1.39 | 1.54 | 0.59 | 49.1 | 4 | 24,216,255,776 |

Ownership reduced median peak RSS in all four comparisons. Clipping took 28% longer at the median and had higher p95 latency. Byte trimming matched the median wall time to two decimal places and used more CPU time. The string trim and byte view runs used less CPU time and finished sooner. These short process measurements include startup and teardown.

```sh
for w in clip bytetrim trim byteview
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --samples 51
done
```

The [trim workload](testdata/bench/trim/main.go) removes Unicode and ASCII whitespace around a 4,096-byte payload using two cutsets. The [split workload](testdata/bench/cut/main.go) reads an HTTP header with two calls to Cut and one call to CutPrefix. Throughput counts calls for those workloads. The other rows revisit conversions, append and allocation workloads described below. All comparisons use 51 alternating runs on CPU 4 with `GOMAXPROCS=1`. Compiler time excludes linking. Wall time includes startup. RSS samples can miss short-lived peaks.

| Workload | Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | CPU % | Median peak KiB | Units/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [freeze](testdata/bench/results/linux-amd64-v38-freeze.json) | Ordinary | 9.30 | 6.81 | 9.53 | 5.62 | 83.8 | 6,104 | 4,929,545,683 |
| [freeze](testdata/bench/results/linux-amd64-v38-freeze.json) | Ownership | 9.53 | 1.67 | 3.41 | 1.14 | 64.7 | 72 | 20,053,103,283 |
| [roundtrip](testdata/bench/results/linux-amd64-v38-roundtrip.json) | Ordinary | 8.53 | 6.12 | 7.80 | 5.09 | 82.9 | 5,584 | 5,485,977,028 |
| [roundtrip](testdata/bench/results/linux-amd64-v38-roundtrip.json) | Ownership | 9.11 | 1.47 | 2.17 | 1.14 | 67.3 | 84 | 22,837,009,162 |
| [appendrune](testdata/bench/results/linux-amd64-v38-appendrune.json) | Ordinary | 8.93 | 7.53 | 8.90 | 6.34 | 76.5 | 5,684 | 148,008,568 |
| [appendrune](testdata/bench/results/linux-amd64-v38-appendrune.json) | Ownership | 9.72 | 11.63 | 12.73 | 10.30 | 88.5 | 4,224 | 95,797,912 |
| [caseconvert](testdata/bench/results/linux-amd64-v38-caseconvert.json) | Ordinary | 9.25 | 36.62 | 41.70 | 33.51 | 91.7 | 5,916 | 5,369,572 |
| [caseconvert](testdata/bench/results/linux-amd64-v38-caseconvert.json) | Ownership | 9.64 | 25.54 | 28.21 | 23.52 | 90.3 | 48 | 7,698,129 |
| [append](testdata/bench/results/linux-amd64-v38-append.json) | Ordinary | 9.19 | 8.51 | 14.47 | 7.35 | 85.5 | 6,620 | 246,566,890 |
| [append](testdata/bench/results/linux-amd64-v38-append.json) | Ownership | 9.26 | 3.17 | 3.44 | 2.25 | 75.2 | 104 | 662,009,265 |
| [workerappend](testdata/bench/results/linux-amd64-v38-workerappend.json) | Ordinary | 11.06 | 31.90 | 40.57 | 29.26 | 91.6 | 5,920 | 6,269,484 |
| [workerappend](testdata/bench/results/linux-amd64-v38-workerappend.json) | Ownership | 10.41 | 16.30 | 19.85 | 14.65 | 87.8 | 948 | 12,266,304 |
| [varmake](testdata/bench/results/linux-amd64-v38-varmake.json) | Ordinary | 9.96 | 20.23 | 35.83 | 18.28 | 88.4 | 6,796 | 1,620,139 |
| [varmake](testdata/bench/results/linux-amd64-v38-varmake.json) | Ownership | 10.07 | 14.05 | 17.17 | 12.73 | 89.4 | 40 | 2,332,549 |
| [trim](testdata/bench/results/linux-amd64-v38-trim.json) | Ordinary | 8.78 | 9.97 | 11.08 | 8.78 | 84.8 | 1,672 | 13,151,762 |
| [trim](testdata/bench/results/linux-amd64-v38-trim.json) | Ownership | 9.06 | 9.74 | 10.66 | 8.55 | 87.4 | 72 | 13,461,843 |
| [cut](testdata/bench/results/linux-amd64-v38-cut.json) | Ordinary | 10.23 | 7.43 | 8.99 | 6.28 | 85.3 | 1,636 | 105,823,885 |
| [cut](testdata/bench/results/linux-amd64-v38-cut.json) | Ownership | 9.65 | 10.16 | 11.73 | 8.86 | 86.8 | 32 | 77,426,977 |

The same harness also compared checked builds of v37 and v38 with the same benchmark inputs.

| Workload | v37 ms | v38 ms | v37 p95 ms | v38 p95 ms | v37 binary bytes | v38 binary bytes |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| [freeze](testdata/bench/results/linux-amd64-v38-previous-freeze.json) | 25.05 | 2.14 | 54.36 | 3.08 | 60,178 | 60,877 |
| [roundtrip](testdata/bench/results/linux-amd64-v38-previous-roundtrip.json) | 21.79 | 2.03 | 27.27 | 2.33 | 60,199 | 60,874 |
| [appendrune](testdata/bench/results/linux-amd64-v38-previous-appendrune.json) | 12.25 | 12.37 | 14.67 | 16.83 | 57,056 | 56,883 |
| [caseconvert](testdata/bench/results/linux-amd64-v38-previous-caseconvert.json) | 28.09 | 28.20 | 37.77 | 42.60 | 72,283 | 72,142 |
| [append](testdata/bench/results/linux-amd64-v38-previous-append.json) | 3.24 | 3.21 | 3.44 | 3.58 | 55,712 | 56,008 |
| [workerappend](testdata/bench/results/linux-amd64-v38-previous-workerappend.json) | 16.35 | 16.27 | 18.18 | 17.56 | 96,092 | 96,364 |

Pooling reduced median process time for freeze and roundtrip by more than
90% against the previous checked compiler. The other four paired medians
changed by less than 1%, and several p95 times increased. Against ordinary
Go, appendrune took 11.63 ms versus 7.53 ms and cut took 10.16 ms versus
7.43 ms. These are separate runs on one host.

```sh
for w in freeze roundtrip appendrune caseconvert append workerappend varmake trim cut
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --samples 51
done
for w in freeze roundtrip appendrune caseconvert append workerappend
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --baseline-ownership-go "$PREVIOUS/bin/go" --workload "$w" --samples 51
done
```

The [repeated join workload](testdata/bench/repeatjoin/main.go) launches 8,192 workers in equal groups, then checks the last result in every slot. Each row uses 201 fresh processes on CPU 4 with one Go processor. Throughput counts launches per second, including joins and startup. The parentheses give the 95% sign-test interval for the median under an independent-sample assumption. A shared host can introduce correlated noise. Peak RSS is sampled and can miss short peaks. Compiler time covers the main package.

| Workers per group | Mode | Median ms (interval) | p95 ms | p99 ms | CPU ms | CPU % | Peak KiB | Launches/s | Compile ms |
| ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [1](testdata/bench/results/linux-amd64-v40-ordinary-1.json) | Ordinary | 4.73 (4.676–4.828) | 5.55 | 9.91 | 3.72 | 79.1 | 2,032 | 1,733,587 | 8.37 |
| [1](testdata/bench/results/linux-amd64-v40-ordinary-1.json) | Ownership | 3.18 (3.169–3.186) | 3.51 | 6.29 | 2.35 | 74.0 | 108 | 2,577,726 | 8.64 |
| [4](testdata/bench/results/linux-amd64-v40-ordinary-4.json) | Ordinary | 3.80 (3.748–3.872) | 5.08 | 13.92 | 2.79 | 74.1 | 2,076 | 2,153,617 | 8.95 |
| [4](testdata/bench/results/linux-amd64-v40-ordinary-4.json) | Ownership | 2.90 (2.780–3.188) | 3.72 | 7.11 | 2.24 | 73.9 | 116 | 2,827,851 | 10.02 |
| [16](testdata/bench/results/linux-amd64-v40-ordinary-16.json) | Ordinary | 3.23 (3.211–3.268) | 4.07 | 9.12 | 2.40 | 72.2 | 2,116 | 2,538,251 | 8.61 |
| [16](testdata/bench/results/linux-amd64-v40-ordinary-16.json) | Ownership | 2.63 (2.613–2.659) | 3.45 | 5.30 | 2.14 | 77.4 | 120 | 3,111,183 | 9.77 |
| [64](testdata/bench/results/linux-amd64-v40-ordinary-64.json) | Ordinary | 3.28 (3.240–3.308) | 3.95 | 5.67 | 2.49 | 74.6 | 2,184 | 2,501,208 | 8.89 |
| [64](testdata/bench/results/linux-amd64-v40-ordinary-64.json) | Ownership | 2.62 (2.609–2.640) | 3.51 | 5.23 | 2.14 | 74.4 | 144 | 3,126,494 | 9.94 |

On this host median wall time was 19–33% lower in checked mode for these short tasks. Median CPU time and sampled peak RSS also fell. Compilation took 0.27–1.16 ms longer. These measurements include process startup and do not establish a general speedup for long-running programs or parallel work.

A second run compares two checked builds. The [measurement script](testdata/bench/measure.py) disables admission to the stack cache in a temporary runtime overlay for the first build. Both builds use the same compiler, guard pages, result representation and lifetime checks. The two comparisons have separate samples.

| Workers per group | Fresh median ms | Reuse median ms | Fresh p99 ms | Reuse p99 ms | Fresh CPU ms | Reuse CPU ms |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [1](testdata/bench/results/linux-amd64-v40-fresh-1.json) | 31.75 | 3.24 | 56.57 | 7.23 | 28.46 | 2.39 |
| [4](testdata/bench/results/linux-amd64-v40-fresh-4.json) | 31.62 | 3.01 | 78.51 | 6.28 | 28.39 | 2.23 |
| [16](testdata/bench/results/linux-amd64-v40-fresh-16.json) | 31.05 | 2.71 | 59.93 | 4.55 | 27.96 | 2.14 |
| [64](testdata/bench/results/linux-amd64-v40-fresh-64.json) | 33.36 | 2.74 | 78.08 | 5.76 | 29.58 | 2.22 |

```sh
for k in 1 4 16 64
do
    for extra in '' --compare-stack-reuse
    do
        GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload repeatjoin --workers "$k" --samples 201 $extra
    done
done
```

The [joined groups](testdata/bench/batchjoin/main.go) workload starts four groups of 48 workers. Each worker performs 65,536 arithmetic iterations and returns an indexed result. The compiler reserves 64 slots per group. Each wait consumes exactly 48 results. Throughput counts arithmetic iterations. This workload ran on CPUs 1 through 4 with `GOMAXPROCS=4`. Its short loops fall below the current threshold for parallel compute dispatch.

The [discard](testdata/bench/discard/main.go) workload transfers 200,000 heap owners and ignores each received value. The [six-channel select](testdata/bench/wideselect/main.go) receives 98,304 messages. The [handoff](testdata/bench/handoff/main.go), [scalar select](testdata/bench/multiselect/main.go) and [pointer select](testdata/bench/pointerselect/main.go) workloads exercise smaller topologies. All five channel comparisons used CPU 4 with `GOMAXPROCS=1`. Each comparison alternated 51 samples per mode.

| Workload | Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | CPU % | Median peak KiB | Units/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [batchjoin](testdata/bench/results/linux-amd64-v37-batchjoin.json) | Ordinary | 10.86 | 7.51 | 13.02 | 14.55 | 185.1 | 2,200 | 1,675,525,765 |
| [batchjoin](testdata/bench/results/linux-amd64-v37-batchjoin.json) | Ownership | 11.09 | 12.95 | 17.40 | 12.38 | 96.1 | 148 | 971,860,791 |
| [discard](testdata/bench/results/linux-amd64-v37-discard.json) | Ordinary | 11.16 | 12.64 | 15.84 | 10.97 | 87.7 | 3,240 | 15,821,459 |
| [discard](testdata/bench/results/linux-amd64-v37-discard.json) | Ownership | 10.69 | 11.26 | 14.43 | 9.73 | 85.4 | 96 | 17,754,585 |
| [wideselect](testdata/bench/results/linux-amd64-v37-wideselect.json) | Ordinary | 13.73 | 27.43 | 35.02 | 24.69 | 88.0 | 1,632 | 3,583,717 |
| [wideselect](testdata/bench/results/linux-amd64-v37-wideselect.json) | Ownership | 12.66 | 10.63 | 12.84 | 9.22 | 84.8 | 148 | 9,250,793 |
| [handoff](testdata/bench/results/linux-amd64-v37-handoff.json) | Ordinary | 11.42 | 32.19 | 38.39 | 29.30 | 89.3 | 1,664 | 6,213,765 |
| [handoff](testdata/bench/results/linux-amd64-v37-handoff.json) | Ownership | 11.02 | 17.13 | 28.03 | 15.24 | 87.5 | 92 | 11,676,728 |
| [multiselect](testdata/bench/results/linux-amd64-v37-multiselect.json) | Ordinary | 11.87 | 34.40 | 48.71 | 30.91 | 89.2 | 1,684 | 2,906,805 |
| [multiselect](testdata/bench/results/linux-amd64-v37-multiselect.json) | Ownership | 12.35 | 14.49 | 20.83 | 12.67 | 86.2 | 92 | 6,902,384 |
| [pointerselect](testdata/bench/results/linux-amd64-v37-pointerselect.json) | Ordinary | 12.52 | 49.06 | 66.83 | 44.47 | 88.3 | 1,688 | 4,076,964 |
| [pointerselect](testdata/bench/results/linux-amd64-v37-pointerselect.json) | Ownership | 13.52 | 22.99 | 36.61 | 20.59 | 88.0 | 104 | 8,699,573 |

All five single-CPU channel workloads used less peak resident memory and ran faster at the median in ownership mode. Short joined groups took 12.95 ms versus 7.51 ms in ordinary Go despite consuming less CPU time. The measured CPU utilization (96% versus 185%) is consistent with serial execution below the dispatch threshold. These measurements do not establish parallel channel throughput.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload batchjoin --samples 51
for w in discard wideselect handoff multiselect pointerselect
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --samples 51
done
```

The [variable allocation workload](testdata/bench/varmake/main.go) counts calls that fill a bounded slice and append from a nested view, alternating capacity reuse and growth. [Freezing a buffer](testdata/bench/freeze/main.go) and [converting a string to bytes and back](testdata/bench/roundtrip/main.go) count input bytes. Both transform the first byte of an 8,193-byte input on each iteration.

The [encoder](testdata/bench/encode/main.go), [rune append](testdata/bench/appendrune/main.go) and [manual append](testdata/bench/appendencoded/main.go) count code points from zero through the largest Unicode code point, including surrogates. The append tests reserve the largest possible output. [Case conversion](testdata/bench/caseconvert/main.go) counts individual upper, lower and title conversions of text containing mixed scripts and an invalid byte.

| Workload | Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | CPU % | Median peak KiB | Units/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [varmake](testdata/bench/results/linux-amd64-v36-varmake.json) | Ordinary | 11.89 | 23.50 | 34.41 | 20.76 | 86.5 | 6,848 | 1,394,105 |
| [varmake](testdata/bench/results/linux-amd64-v36-varmake.json) | Ownership | 11.88 | 15.67 | 18.20 | 13.95 | 88.9 | 40 | 2,090,604 |
| [freeze](testdata/bench/results/linux-amd64-v36-freeze.json) | Ordinary | 11.68 | 8.52 | 25.21 | 7.08 | 71.1 | 6,104 | 3,937,683,778 |
| [freeze](testdata/bench/results/linux-amd64-v36-freeze.json) | Ownership | 11.77 | 24.78 | 28.18 | 21.70 | 87.2 | 64 | 1,354,121,708 |
| [roundtrip](testdata/bench/results/linux-amd64-v36-roundtrip.json) | Ordinary | 10.67 | 7.38 | 13.40 | 6.14 | 83.3 | 6,104 | 4,547,211,225 |
| [roundtrip](testdata/bench/results/linux-amd64-v36-roundtrip.json) | Ownership | 11.57 | 21.64 | 26.11 | 19.25 | 84.9 | 76 | 1,550,531,621 |
| [encode](testdata/bench/results/linux-amd64-v36-encode.json) | Ordinary | 9.14 | 5.47 | 6.32 | 4.47 | 83.2 | 1,660 | 203,668,741 |
| [encode](testdata/bench/results/linux-amd64-v36-encode.json) | Ownership | 8.71 | 5.50 | 6.37 | 4.53 | 82.8 | 20 | 202,514,932 |
| [appendrune](testdata/bench/results/linux-amd64-v36-appendrune.json) | Ordinary | 9.47 | 7.62 | 13.97 | 6.45 | 83.4 | 5,680 | 146,243,239 |
| [appendrune](testdata/bench/results/linux-amd64-v36-appendrune.json) | Ownership | 9.49 | 11.68 | 14.31 | 10.34 | 87.5 | 4,224 | 95,396,135 |
| [appendencoded](testdata/bench/results/linux-amd64-v36-appendencoded.json) | Ordinary | 10.61 | 13.68 | 16.21 | 11.95 | 86.7 | 5,948 | 81,455,333 |
| [appendencoded](testdata/bench/results/linux-amd64-v36-appendencoded.json) | Ownership | 9.89 | 11.77 | 15.32 | 10.43 | 86.2 | 4,224 | 94,674,717 |
| [caseconvert](testdata/bench/results/linux-amd64-v36-caseconvert.json) | Ordinary | 9.90 | 39.11 | 72.90 | 35.51 | 88.2 | 5,916 | 5,026,764 |
| [caseconvert](testdata/bench/results/linux-amd64-v36-caseconvert.json) | Ownership | 10.05 | 28.33 | 32.77 | 25.71 | 89.8 | 48 | 6,939,113 |

Median process time fell for the bounded allocation, manual append and case conversion workloads. Direct encoding differed by 0.03 ms. Appending individual runes took 11.68 ms versus 7.62 ms in ordinary Go. Both 8,193-byte conversions used less sampled peak memory but took about 2.9 times as long. Each result exceeds the allocator's 8 KiB page class by one byte. Transferring an entire buffer avoids a second copy but still incurs mapping and unmapping costs. These cases remain performance work.

The run alternated 51 samples per mode on CPU 4 with GOMAXPROCS set to 1. Wall time includes startup. Compiler time excludes linking. RSS sampling can miss short-lived peaks.

```sh
for w in varmake freeze roundtrip encode appendrune appendencoded caseconvert
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --samples 51
done
```

The [byte](testdata/bench/byteindex/main.go) and [string](testdata/bench/search/main.go) searches each locate a nine-byte suffix in 4 KiB of repeated input 8,192 times. Throughput counts bytes of input. The [search loop](../../../../internal/byteview/search.go) checks eight bytes at a time for a possible final byte, then checks the exact substring. It reads only complete words within the input and scans the tail byte by byte. The zero-byte test follows [Rust's memchr](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/library/core/src/slice/memchr.rs). A [differential fuzzer](../../../../internal/byteview/search_test.go) compared the results with ordinary Go for 250,000 executions.

| Workload | Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | CPU % | Median peak KiB | Bytes/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [byteindex](testdata/bench/results/linux-amd64-v36-byteindex.json) | Ordinary | 9.14 | 8.51 | 10.38 | 7.34 | 86.1 | 1,656 | 3,943,170,848 |
| [byteindex](testdata/bench/results/linux-amd64-v36-byteindex.json) | Ownership | 9.44 | 5.56 | 6.48 | 4.60 | 83.9 | 36 | 6,030,440,433 |
| [byteindex](testdata/bench/results/linux-amd64-v36-previous-byteindex.json) | Before | 10.60 | 11.87 | 24.84 | 10.50 | 85.6 | 36 | 2,826,013,341 |
| [byteindex](testdata/bench/results/linux-amd64-v36-previous-byteindex.json) | After | 12.01 | 5.70 | 9.96 | 4.80 | 81.5 | 36 | 5,883,428,119 |
| [search](testdata/bench/results/linux-amd64-v36-search.json) | Ordinary | 9.59 | 8.64 | 10.53 | 7.50 | 86.4 | 1,660 | 3,885,087,911 |
| [search](testdata/bench/results/linux-amd64-v36-search.json) | Ownership | 10.37 | 5.58 | 6.00 | 4.59 | 84.1 | 56 | 6,013,275,497 |
| [search](testdata/bench/results/linux-amd64-v36-previous-search.json) | Before | 10.31 | 11.59 | 13.45 | 10.32 | 83.8 | 56 | 2,895,328,331 |
| [search](testdata/bench/results/linux-amd64-v36-previous-search.json) | After | 11.70 | 5.64 | 7.44 | 4.59 | 81.8 | 56 | 5,944,334,721 |

The first two rows per workload compare ordinary Go and ownership. Before and After are a separate paired run with the same settings, both in ownership mode. Before used the v36 tree with `internal/byteview/search.go` and `cmd/compile/internal/ownership/induction.go` from `82e8ade7`. The other differences were tests. Rebuild that tree as `$BEFORE` and the final tree as `$GOROOT` to repeat both comparisons.

```sh
for w in byteindex search
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --samples 51
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --baseline-ownership-go "$BEFORE/bin/go" --workload "$w" --samples 51
done
```

The filter roughly halved median process time in both paired runs. The byte search median compile time rose from 10.60 to 12.01 ms. This input favors the filter because only the final byte can end a match. Programs with a frequent final byte can switch to the rolling hash after repeated mismatches.

The [map copy workload](testdata/bench/mapcopy/main.go) copies 2,048 entries and clears the destination 512 times. The counter updates and equality checks use the same inputs as the original map loan tests below. Throughput counts entries for copies and comparisons, and calls for counter updates. The final rows compare the copy workload on two checked toolchains.

| Workload | Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | CPU % | Median peak KiB | Units/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [mapcopy](testdata/bench/results/linux-amd64-v35-mapcopy.json) | Ordinary | 12.50 | 31.72 | 38.18 | 28.73 | 89.7 | 1,996 | 33,059,544 |
| [mapcopy](testdata/bench/results/linux-amd64-v35-mapcopy.json) | Ownership | 10.80 | 15.57 | 29.40 | 13.58 | 84.2 | 236 | 67,335,305 |
| [maploan](testdata/bench/results/linux-amd64-v35-maploan.json) | Ordinary | 10.46 | 43.60 | 61.20 | 39.77 | 89.8 | 1,840 | 48,095,393 |
| [maploan](testdata/bench/results/linux-amd64-v35-maploan.json) | Ownership | 10.67 | 35.47 | 49.74 | 32.27 | 90.3 | 128 | 59,118,360 |
| [mapequal](testdata/bench/results/linux-amd64-v35-mapequal.json) | Ordinary | 14.50 | 22.62 | 34.79 | 20.20 | 86.8 | 1,996 | 46,362,571 |
| [mapequal](testdata/bench/results/linux-amd64-v35-mapequal.json) | Ownership | 12.46 | 10.59 | 16.47 | 9.43 | 86.7 | 220 | 98,983,559 |
| [previous](testdata/bench/results/linux-amd64-v35-previous.json) | V34 | 12.15 | 52.96 | 74.95 | 47.27 | 85.6 | 232 | 19,797,978 |
| [previous](testdata/bench/results/linux-amd64-v35-previous.json) | Ownership | 13.31 | 15.85 | 31.94 | 13.93 | 83.0 | 236 | 66,146,048 |

The run alternated 51 samples per mode on CPU 4 with GOMAXPROCS set to 1. Wall time includes startup. Compiler time excludes linking. RSS sampling can miss short-lived peaks.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload mapcopy --samples 51
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload maploan --samples 51
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload mapequal --samples 51
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload mapcopy --baseline-ownership-go "$V34/bin/go" --samples 51
```

In the paired checked builds, dense copy throughput rose from 19.80 to 66.15 million entries per second. Median compiler time rose from 12.15 to 13.31 ms and sampled peak RSS rose by 4 KiB. The separate comparison with ordinary Go also favored ownership for all three median execution times. The dense copy path requires an empty destination. Sparse updates and overwrites take the general path.

The [temporary string workload](testdata/bench/byteview/main.go) compares two 4 KiB slices 8,192 times via a string helper. The last byte changes on every call. The [byte search](testdata/bench/byteindex/main.go) and [string search](testdata/bench/search/main.go) each locate a nine-byte suffix of a 4 KiB input 8,192 times. Throughput counts bytes of one input. The [case folding](testdata/bench/casefold/main.go) comparison counts calls.

| Workload | Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | CPU % | Median peak KiB | Units/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [byteview](testdata/bench/results/linux-amd64-v35-byteview.json) | Ordinary | 9.24 | 8.97 | 10.78 | 7.74 | 85.0 | 6,428 | 3,740,794,398 |
| [byteview](testdata/bench/results/linux-amd64-v35-byteview.json) | Ownership | 9.13 | 1.42 | 1.65 | 0.61 | 46.4 | 36 | 23,641,452,908 |
| [byteindex](testdata/bench/results/linux-amd64-v35-byteindex.json) | Ordinary | 9.99 | 8.88 | 10.09 | 7.63 | 85.9 | 1,656 | 3,780,236,292 |
| [byteindex](testdata/bench/results/linux-amd64-v35-byteindex.json) | Ownership | 10.26 | 11.63 | 14.52 | 10.30 | 87.1 | 36 | 2,885,339,463 |
| [search](testdata/bench/results/linux-amd64-v35-search.json) | Ordinary | 9.81 | 8.66 | 11.43 | 7.54 | 86.1 | 1,660 | 3,872,957,904 |
| [search](testdata/bench/results/linux-amd64-v35-search.json) | Ownership | 10.03 | 11.51 | 14.02 | 10.18 | 88.1 | 56 | 2,914,362,580 |
| [casefold](testdata/bench/results/linux-amd64-v35-casefold.json) | Ordinary | 9.29 | 8.25 | 11.98 | 7.02 | 84.6 | 1,700 | 31,756,411 |
| [casefold](testdata/bench/results/linux-amd64-v35-casefold.json) | Ownership | 9.38 | 6.90 | 9.49 | 6.03 | 84.7 | 36 | 37,989,583 |

The run alternated 51 samples per mode on CPU 4 with GOMAXPROCS set to 1. Wall time includes startup. Compiler time excludes linking. RSS sampling can miss short-lived peaks.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload byteview --samples 51
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload byteindex --samples 51
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload search --samples 51
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload casefold --samples 51
```

The temporary byte view took 1.42 ms against 8.97 ms for ordinary Go. Case folding also finished sooner. Both suffix searches were slower in the checked build. Median wall time rose by 31% for bytes and 33% for strings, and CPU time rose in both cases. The comparison includes differences between the checked search routine and the ordinary library implementation.

The [channel workload](testdata/bench/queues/main.go) delivers 262,144 heap owners through a computed 1,025-slot channel. The receiver selects between that channel and an idle alternative and verifies the count and checksum when close wins. Throughput counts delivered messages.

| Workload | Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | CPU % | Median peak KiB | Units/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [queues](testdata/bench/results/linux-amd64-v35-queues.json) | Ordinary | 12.54 | 24.16 | 45.25 | 21.44 | 89.0 | 3,748 | 10,849,569 |
| [queues](testdata/bench/results/linux-amd64-v35-queues.json) | Ownership | 11.31 | 18.94 | 24.86 | 16.89 | 88.0 | 192 | 13,840,424 |

The run alternated 51 samples per mode on CPU 4 with GOMAXPROCS set to 1. Wall time includes startup. Compiler time excludes linking. RSS sampling can miss short-lived peaks.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload queues --samples 51
```

The checked queue delivered 13.84 million messages per second against 10.85 million for ordinary Go. Median CPU time fell from 21.44 to 16.89 ms. This single-CPU run measures the buffered handoff and process startup together. It cannot establish scaling under parallel contention.

The [repeated dispatch workload](testdata/bench/waves/main.go) sends 32 owned integers to four workers. For each receive, a helper runs 2,097,152 mixing iterations. The [single dispatch workload](testdata/bench/receivework/main.go) uses one receive and 16 million additions per worker. Throughput counts loop iterations. The last two rows compare the repeated dispatch workload between v33 and v34 with ownership enabled in both.

| Workload | Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | CPU % | Median peak KiB | Units/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [waves](testdata/bench/results/linux-amd64-v34-waves.json) | Ordinary | 9.28 | 27.02 | 35.69 | 82.01 | 302.6 | 1,852 | 2,483,777,965 |
| [waves](testdata/bench/results/linux-amd64-v34-waves.json) | Ownership | 8.94 | 24.86 | 44.89 | 80.78 | 299.3 | 128 | 2,699,300,696 |
| [receivework](testdata/bench/results/linux-amd64-v34-receivework.json) | Ordinary | 8.42 | 23.32 | 31.99 | 63.30 | 265.4 | 1,852 | 2,744,558,378 |
| [receivework](testdata/bench/results/linux-amd64-v34-receivework.json) | Ownership | 9.09 | 10.44 | 15.08 | 30.67 | 290.8 | 120 | 6,128,268,878 |
| [previous](testdata/bench/results/linux-amd64-v34-previous.json) | V33 | 17.13 | 116.69 | 206.12 | 112.50 | 98.0 | 92 | 575,123,025 |
| [previous](testdata/bench/results/linux-amd64-v34-previous.json) | Ownership | 21.00 | 43.59 | 114.04 | 108.48 | 233.8 | 128 | 1,539,380,549 |

The run alternated 51 samples per mode on CPUs 1 through 4 with GOMAXPROCS set to 4. Wall time includes startup. Compiler time excludes linking. RSS sampling can miss short-lived peaks.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload waves --samples 51
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload receivework --samples 51
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload waves --baseline-ownership-go "$V33/bin/go" --samples 51
```

On repeated dispatch, checked throughput exceeded ordinary Go by 8.7% at the median. The checked p95 took 9.20 ms longer. On single dispatch, throughput was 2.23 times as high and median CPU time fell from 63.30 to 30.67 ms. Compiling the checked single-dispatch program took 0.67 ms longer. Both workloads had lower sampled peak RSS in checked mode.

The separate v33 comparison showed 2.68 times the median throughput on v34. Aggregate CPU utilization rose from 98% to 234%, while median CPU time fell by 4.02 ms. This speedup chiefly reflects concurrent execution. Peak RSS rose by 36 KiB. The v34 median differed substantially between the two runs, so compare only the paired results within each run.

The [loan workload](testdata/bench/maploan/main.go) makes 2,097,152 calls to a counter update helper. The [copy workload](testdata/bench/mapcopy/main.go) copies 2,048 entries 512 times and clears the destination after each copy. The [equality workload](testdata/bench/mapequal/main.go) compares equal tables of that size 512 times, then checks a mismatch. Throughput counts calls for the first workload and entries for the others.

| Workload | Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | CPU % | Median peak KiB | Units/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [maploan](testdata/bench/results/linux-amd64-v33-maploan.json) | Ordinary | 13.11 | 50.29 | 69.94 | 44.71 | 88.5 | 1,840 | 41,701,918 |
| [maploan](testdata/bench/results/linux-amd64-v33-maploan.json) | Ownership | 12.88 | 39.52 | 65.36 | 35.46 | 86.4 | 128 | 53,068,808 |
| [mapcopy](testdata/bench/results/linux-amd64-v33-mapcopy.json) | Ordinary | 18.23 | 40.62 | 52.88 | 35.30 | 86.0 | 1,996 | 25,812,468 |
| [mapcopy](testdata/bench/results/linux-amd64-v33-mapcopy.json) | Ownership | 16.00 | 68.81 | 101.03 | 59.11 | 85.4 | 232 | 15,239,715 |
| [mapequal](testdata/bench/results/linux-amd64-v33-mapequal.json) | Ordinary | 20.13 | 30.58 | 39.20 | 26.31 | 85.8 | 2,000 | 34,287,422 |
| [mapequal](testdata/bench/results/linux-amd64-v33-mapequal.json) | Ownership | 17.11 | 13.94 | 21.18 | 11.89 | 83.9 | 220 | 75,229,570 |

The run alternated 51 samples per mode on CPU 4 with GOMAXPROCS set to 1. Wall time includes startup. Compiler time excludes linking. RSS sampling can miss short-lived peaks.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload maploan --samples 51
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload mapcopy --samples 51
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload mapequal --samples 51
```

On this host, checked counter updates processed 27% more calls per second and equality processed 2.19 times as many entries per second. Copy and clear processed 41% fewer entries per second. Its median CPU time rose from 35.30 to 59.11 ms and p95 wall time from 52.88 to 101.03 ms. The checked executables had lower sampled peak RSS on all three workloads. These results cover scalar maps at the sizes above.

The [case folding workload](testdata/bench/casefold/main.go) makes 262,144 comparisons, including malformed byte sequences and unequal strings. The [decoder](testdata/bench/utf8decode/main.go) scans each offset of a 128 KiB buffer 32 times. Its throughput is in decodes per second. The [validator](testdata/bench/validate/main.go) scans 64 MiB of mostly ASCII input, alternating the last byte between a valid and an invalid encoding. Its throughput is in bytes per second.

| Workload | Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | CPU % | Median peak KiB | Units/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [casefold](testdata/bench/results/linux-amd64-v32-casefold.json) | Ordinary | 11.12 | 8.93 | 11.73 | 7.59 | 84.2 | 1,700 | 29,370,587 |
| [casefold](testdata/bench/results/linux-amd64-v32-casefold.json) | Ownership | 11.21 | 7.63 | 10.85 | 6.29 | 82.8 | 36 | 34,352,154 |
| [utf8decode](testdata/bench/results/linux-amd64-v32-utf8decode.json) | Ordinary | 13.36 | 13.38 | 27.75 | 11.46 | 83.7 | 1,804 | 313,377,570 |
| [utf8decode](testdata/bench/results/linux-amd64-v32-utf8decode.json) | Ownership | 12.87 | 15.69 | 20.38 | 13.47 | 83.6 | 148 | 267,335,471 |
| [validate](testdata/bench/results/linux-amd64-v32-validate.json) | Ordinary | 11.63 | 4.17 | 6.29 | 3.01 | 62.1 | 1,800 | 16,093,515,198 |
| [validate](testdata/bench/results/linux-amd64-v32-validate.json) | Ownership | 12.14 | 3.59 | 7.79 | 2.76 | 72.7 | 148 | 18,679,358,423 |

The run alternated 51 samples per mode on CPU 4 with GOMAXPROCS set to 1. Wall time includes startup. Compiler time excludes linking. RSS sampling can miss short-lived peaks.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload casefold --samples 51
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload utf8decode --samples 51
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload validate --samples 51
```

Checked throughput was 17% higher for case folding and 16% higher for validation. Validation also had a higher p95 wall time, 7.79 ms versus 6.29 ms. Decoding at every byte offset cost 2.01 ms more CPU time at the median and delivered 15% less throughput. All three programs showed smaller sampled resident sets. These measurements include process startup and do not isolate the cost of any one compiler transformation.

The [record benchmark](testdata/bench/packet/main.go) verifies 4,194,304 checksums using four fixed positions in the slice returned inside a record. [The worker benchmark](testdata/bench/packetpipe/main.go) includes transfer, growth, interface dispatch and recovery. Each unit is one message. Two workers consume 262,144 messages through a channel with 64 slots. The single-CPU runs measure scheduling and transfer overhead.

| Workload | Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | CPU % | Median peak KiB | Units/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [packet](testdata/bench/results/linux-amd64-v31-packet.json) | Ordinary | 13.55 | 42.15 | 65.73 | 36.89 | 86.2 | 1,676 | 99,507,164 |
| [packet](testdata/bench/results/linux-amd64-v31-packet.json) | Ownership | 13.65 | 9.34 | 14.86 | 7.76 | 76.2 | 20 | 448,953,348 |
| [packetpipe](testdata/bench/results/linux-amd64-v31-packetpipe.json) | Ordinary | 23.96 | 35.67 | 54.30 | 31.25 | 86.0 | 6,372 | 7,349,371 |
| [packetpipe](testdata/bench/results/linux-amd64-v31-packetpipe.json) | Ownership | 21.75 | 23.59 | 40.52 | 20.01 | 82.0 | 108 | 11,112,054 |

The run alternated 51 samples per mode on CPU 4 with GOMAXPROCS set to 1. Wall time includes startup. Compiler time excludes linking. RSS sampling can miss short-lived peaks.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload packet --samples 51
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload packetpipe --samples 51
```

On this host the checked record loop completed 4.51 times as many operations per second as ordinary Go. Median compiler time increased by 0.10 ms. The checked pipeline delivered 1.51 times as many messages per second and used 36% less median CPU time. These are single-CPU comparisons. The checked workers run cooperatively and the channel reserves space for a fixed payload layout. Larger records and parallel consumers require separate measurements.

The [division benchmark](testdata/bench/divmod/main.go) calls a two-result function in another package 1,048,576 times. It recovers from division by zero on every 64th call and verifies the reconstructed integers. The [label parser](testdata/bench/blockid/main.go) passes 262,144 strings to a checked package. It folds ASCII letters, returns a 16-byte array and counts errors for incorrect lengths and invalid characters. The [recursion benchmark](testdata/bench/unwindstack/main.go) repeats the v28 workload after shortening the stack check's fast path. It still checks the current stack bounds and available space on every recursive entry.

| Workload | Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | CPU % | Median peak KiB | Units/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [divmod](testdata/bench/results/linux-amd64-v30-divmod.json) | Ordinary | 10.99 | 15.86 | 24.35 | 13.87 | 86.4 | 1,672 | 66,096,690 |
| [divmod](testdata/bench/results/linux-amd64-v30-divmod.json) | Ownership | 10.95 | 4.56 | 6.44 | 3.77 | 79.4 | 20 | 229,771,142 |
| [blockid](testdata/bench/results/linux-amd64-v30-blockid.json) | Ordinary | 16.58 | 10.14 | 17.47 | 8.62 | 76.3 | 2,196 | 25,848,239 |
| [blockid](testdata/bench/results/linux-amd64-v30-blockid.json) | Ownership | 13.93 | 7.49 | 10.77 | 6.19 | 83.6 | 24 | 34,985,723 |
| [unwindstack](testdata/bench/results/linux-amd64-v30-unwindstack.json) | Ordinary | 14.49 | 8.79 | 16.91 | 7.10 | 81.3 | 1,660 | 7,459,731 |
| [unwindstack](testdata/bench/results/linux-amd64-v30-unwindstack.json) | Ownership | 13.55 | 11.74 | 18.53 | 9.96 | 85.2 | 32 | 5,582,431 |

The run alternated 51 samples per mode on CPU 4 with GOMAXPROCS set to 1. Wall time includes startup. Compiler time excludes linking. RSS sampling can miss short-lived peaks.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload divmod --samples 51
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload blockid --samples 51
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload unwindstack --samples 51
```

On this machine checked division ran 3.48 times as many operations per second as ordinary Go. This workload recovers frequently and measures the cost of that particular failure path. The label parser gained 35% in throughput. Recursive unwinding still cost 40% more median CPU time than ordinary Go. The smaller stack check did not establish a speedup over the previous run.

The [slice task benchmark](testdata/bench/slicetasks/main.go) runs four independent streams in two successive batches. Each worker starts from one element and sends back a 64-bit result. The second batch consumes the first batch's output. The check compares every stream against the result of exponentiating the same recurrence. Throughput counts 33,554,432 steps per process. The [integer formatting benchmark](testdata/bench/itoa/main.go) formats 100,000 signed values and checks a rolling checksum of every digit and sign. The [join benchmark](testdata/bench/join/main.go) formats two values per row, joins them with a static label and checks every byte of 100,000 rows.

| Workload | Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | CPU % | Median peak KiB | Units/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [slicetasks](testdata/bench/results/linux-amd64-v29-slicetasks.json) | Ordinary | 11.28 | 22.16 | 43.97 | 47.88 | 213.2 | 1,864 | 1,513,932,224 |
| [slicetasks](testdata/bench/results/linux-amd64-v29-slicetasks.json) | Ownership | 10.83 | 14.87 | 32.21 | 34.43 | 232.7 | 120 | 2,256,205,005 |
| [itoa](testdata/bench/results/linux-amd64-v29-itoa.json) | Ordinary | 11.77 | 9.38 | 13.29 | 7.83 | 69.5 | 3,956 | 10,665,379 |
| [itoa](testdata/bench/results/linux-amd64-v29-itoa.json) | Ownership | 10.89 | 7.76 | 10.00 | 6.39 | 83.9 | 24 | 12,881,787 |
| [join](testdata/bench/results/linux-amd64-v29-join.json) | Ordinary | 13.26 | 15.05 | 36.55 | 12.95 | 81.5 | 5,696 | 6,644,647 |
| [join](testdata/bench/results/linux-amd64-v29-join.json) | Ownership | 12.48 | 11.22 | 18.53 | 9.57 | 84.1 | 40 | 8,908,976 |

The run alternated 51 samples per mode using CPUs 1 through 4 for slice tasks and CPU 4 for formatting and joining. Wall time includes startup. Compiler time excludes linking. RSS sampling can miss short-lived peaks.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload slicetasks --samples 51
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload itoa --samples 51
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload join --samples 51
```

In this run median process time fell by 33% for slice tasks, 17% for integer formatting and 25% for joining. All three used less total CPU time. Average CPU utilization increased in each case, including a rise from 213% to 233% for the parallel workload. Slice task throughput increased by 49%, though the checked p95 was still more than twice its median. These short runs include startup and compare different runtime and library implementations. They cannot attribute the changes to collection alone.

The [set traversal](testdata/bench/maprange/main.go) visits 2,048 survivors of a deletion pass 1,024 times. The [recursive workload](testdata/bench/unwindstack/main.go) calls a private helper 65,536 times. Each input crosses 32 recursive edges and one input in 16 unwinds through all of them. The [replacement workload](testdata/bench/rewrite/main.go) rewrites 100,000 query strings. Throughput counts entries visited, inputs and strings respectively.

| Workload | Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | CPU % | Median peak KiB | Units/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [maprange](testdata/bench/results/linux-amd64-v28-maprange.json) | Ordinary | 11.85 | 31.11 | 40.28 | 27.59 | 87.4 | 1,940 | 67,409,729 |
| [maprange](testdata/bench/results/linux-amd64-v28-maprange.json) | Ownership | 11.69 | 10.96 | 14.81 | 9.54 | 80.3 | 204 | 191,297,795 |
| [unwindstack](testdata/bench/results/linux-amd64-v28-unwindstack.json) | Ordinary | 12.17 | 7.44 | 11.49 | 6.21 | 81.4 | 1,660 | 8,812,279 |
| [unwindstack](testdata/bench/results/linux-amd64-v28-unwindstack.json) | Ownership | 11.18 | 11.33 | 14.26 | 9.99 | 86.0 | 32 | 5,783,009 |
| [rewrite](testdata/bench/results/linux-amd64-v28-rewrite.json) | Ordinary | 10.92 | 12.79 | 15.01 | 11.01 | 85.7 | 5,888 | 7,818,239 |
| [rewrite](testdata/bench/results/linux-amd64-v28-rewrite.json) | Ownership | 10.57 | 12.36 | 15.79 | 10.52 | 84.5 | 48 | 8,088,941 |

Each row covers 51 process samples on CPU 4. Wall time includes startup. Compiler time excludes linking. RSS sampling can miss short-lived peaks.

```sh
export GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1
for workload in maprange unwindstack rewrite; do
    taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$workload" --samples 51
done
```

The [task workload](testdata/bench/waitgroup/main.go) runs four independent loops of 16 million iterations and checks the result for every worker after waiting. The [signal workload](testdata/bench/signal/main.go) performs 131,072 unbuffered request and reply exchanges, closes the stop channel and waits for the worker to return. Throughput counts iterations and round trips respectively.

| Workload | Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | CPU % | Median peak KiB | Units/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [waitgroup](testdata/bench/results/linux-amd64-v27-waitgroup.json) | Ordinary | 8.55 | 13.18 | 24.97 | 30.13 | 213.9 | 1,844 | 4,856,892,053 |
| [waitgroup](testdata/bench/results/linux-amd64-v27-waitgroup.json) | Ownership | 9.45 | 10.35 | 13.40 | 26.02 | 237.9 | 112 | 6,181,806,350 |
| [signal](testdata/bench/results/linux-amd64-v27-signal.json) | Ordinary | 12.60 | 53.87 | 71.70 | 48.54 | 87.9 | 1,644 | 2,433,094 |
| [signal](testdata/bench/results/linux-amd64-v27-signal.json) | Ownership | 13.91 | 25.23 | 36.68 | 22.16 | 88.1 | 96 | 5,195,862 |

Each row covers 51 process samples. Wall time includes startup, compiler time excludes linking and sampled RSS can miss short peaks. The task workload used CPUs 1 through 4 and the signal workload used CPU 4. These affinity settings do not reserve the CPUs.

```sh
export GOAMD64=v1 GOFLAGS=-buildvcs=false
GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload waitgroup --samples 51
GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload signal --samples 51
```

In these runs median wall time fell by 21% for joined work and 53% for signal exchanges. Both workloads also used less process CPU time. The checked compiler took about 11% longer on the task program and 10% longer on the signal program. The worker count, fixed channel topology and small runtime all affect these results. The two programs cannot establish a general performance advantage from disabling collection.

The [word scanner](testdata/bench/scan/main.go) reads 4,093 bytes per iteration for 32,768 iterations. The [two-result workload](testdata/bench/tuple/main.go) performs 262,144 calls with recovery every sixteenth call. The [replacement workload](testdata/bench/rewrite/main.go) rewrites a query string 100,000 times. Throughput counts bytes, calls and rewrites respectively.

| Workload | Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | CPU % | Median peak KiB | Units/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [scan](testdata/bench/results/linux-amd64-v26-scan.json) | Ordinary | 14.31 | 8.88 | 16.64 | 7.32 | 81.5 | 1,712 | 15,100,120,820 |
| [scan](testdata/bench/results/linux-amd64-v26-scan.json) | Ownership | 13.63 | 6.59 | 13.70 | 5.41 | 80.5 | 32 | 20,344,885,196 |
| [tuple](testdata/bench/results/linux-amd64-v26-tuple.json) | Ordinary | 10.47 | 8.30 | 10.78 | 6.98 | 77.5 | 1,660 | 31,578,375 |
| [tuple](testdata/bench/results/linux-amd64-v26-tuple.json) | Ownership | 9.96 | 1.49 | 2.72 | 1.04 | 62.9 | 20 | 175,446,088 |
| [rewrite](testdata/bench/results/linux-amd64-v26-rewrite.json) | Ordinary | 10.12 | 11.58 | 17.85 | 9.90 | 85.3 | 5,884 | 8,632,222 |
| [rewrite](testdata/bench/results/linux-amd64-v26-rewrite.json) | Ownership | 9.67 | 12.62 | 16.58 | 11.13 | 86.4 | 48 | 7,926,127 |

Each row covers 51 process samples. Wall time includes startup, compiler time excludes linking and sampled RSS can miss short peaks. Every run used CPU 4. Pinning the process does not reserve that CPU.

```sh
export GOAMD64=v1 GOFLAGS=-buildvcs=false
for workload in scan tuple rewrite; do
    GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$workload" --samples 51
done
```

The same scanner also ran on two ownership compilers. The left value comes from [v24](https://github.com/yaseralnajjar/go/commit/af9a232b12202ab3b0e19110ef72aa52fc65a74a) and the right value comes from v26. The program ran 51 times per compiler in alternating order. To reproduce, add `--baseline-ownership-go /path/to/v24/bin/go` to the scanner command above.

| Workload | Median wall ms | p95 wall ms | Median CPU ms | Median compile ms |
| --- | ---: | ---: | ---: | ---: |
| [scan](testdata/bench/results/linux-amd64-v26-scan-baseline.json) | 58.37 → 6.24 | 64.34 → 9.22 | 53.27 → 5.07 | 14.35 → 12.42 |

In the alternating runs, the scanner took about 89% less wall time than v24. In the separate comparison with ordinary Go, the scanner and the two-result workload improved at both the median and p95. The replacement workload used less peak RSS but took 9% more wall time and 12% more CPU time at the median. Its p95 wall time fell slightly. These are single-host measurements of whole programs. The cost of replacement still warrants investigation.

The [receive workload](testdata/bench/receivework/main.go) transfers a pointer to each of four workers. Each runs a loop of 16 million iterations before sending a result. The [mutex workload](testdata/bench/mutex/main.go) runs 4,194,304 locked updates. The [error workload](testdata/bench/messages/main.go) takes 100,000 snapshots, creates two errors per snapshot and checks their identities and messages after changing the original input. Throughput counts loop iterations, updates and snapshots respectively.

| Workload | Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | CPU % | Median peak KiB | Units/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [receivework](testdata/bench/results/linux-amd64-v25-receivework.json) | Ordinary | 8.57 | 21.56 | 36.85 | 56.86 | 239.1 | 1,844 | 2,967,940,998 |
| [receivework](testdata/bench/results/linux-amd64-v25-receivework.json) | Ownership | 9.09 | 10.18 | 15.04 | 23.13 | 210.3 | 116 | 6,286,173,737 |
| [mutex](testdata/bench/results/linux-amd64-v25-mutex.json) | Ordinary | 9.11 | 47.68 | 62.85 | 115.52 | 241.0 | 1,876 | 87,964,210 |
| [mutex](testdata/bench/results/linux-amd64-v25-mutex.json) | Ownership | 7.87 | 53.17 | 62.46 | 178.23 | 335.1 | 112 | 78,883,433 |
| [messages](testdata/bench/results/linux-amd64-v25-messages.json) | Ordinary | 9.83 | 5.36 | 8.21 | 4.27 | 75.3 | 5,516 | 18,652,878 |
| [messages](testdata/bench/results/linux-amd64-v25-messages.json) | Ownership | 8.99 | 2.02 | 2.72 | 1.56 | 74.5 | 24 | 49,523,681 |

Each row covers 51 process samples. Wall time includes startup, compiler time excludes linking and sampled RSS can miss short peaks. The parallel programs used CPUs 1 through 4 and the error program used CPU 4. These affinity settings do not reserve the CPUs.

```sh
export GOAMD64=v1 GOFLAGS=-buildvcs=false
for workload in receivework mutex; do
    GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$workload" --samples 51
done
GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload messages --samples 51
```

The next comparison used the same source files in both ownership builds. The left value comes from [v24](https://github.com/yaseralnajjar/go/commit/af9a232b12202ab3b0e19110ef72aa52fc65a74a) and the right value comes from v25. Each workload ran 51 times per compiler in alternating order. To reproduce, add `--baseline-ownership-go /path/to/v24/bin/go` to the four-CPU command above.

| Workload | Median wall ms | p95 wall ms | Median CPU ms | Median compile ms |
| --- | ---: | ---: | ---: | ---: |
| [receivework](testdata/bench/results/linux-amd64-v25-receivework-baseline.json) | 21.07 → 9.95 | 25.47 → 12.62 | 20.56 → 24.04 | 9.12 → 8.34 |
| [mutex](testdata/bench/results/linux-amd64-v25-mutex-baseline.json) | 96.76 → 53.48 | 106.46 → 62.61 | 262.49 → 180.17 | 10.25 → 8.56 |

For the receive workload, using more cores after delivery cut median wall time by 53% against v24 while median CPU time rose by 17%. The contended mutex used less CPU and wall time than v24. Compared with ordinary Go it still needed 54% more CPU time and 12% more wall time at the median. The message workload spent less time on both measures than ordinary Go. These results describe this machine and these programs. They do not predict speedups for other workloads.

The [typed counter](testdata/bench/typedatomic/main.go) measures 4,194,304 updates to an `atomic.Uint64` shared by four workers. The [assignment benchmark](testdata/bench/commit/main.go) performs 262,144 paired pointer and scalar updates, with recovery on every sixteenth attempt. The [word scanner](testdata/bench/scan/main.go) reads 4,093 bytes per iteration for 32,768 iterations. Throughput counts updates, attempts and bytes respectively. Every run checks its result.

| Workload | Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | CPU % | Median peak KiB | Units/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [typedatomic](testdata/bench/results/linux-amd64-v24-typedatomic.json) | Ordinary | 8.18 | 23.70 | 46.52 | 63.19 | 272.5 | 1,828 | 176,940,547 |
| [typedatomic](testdata/bench/results/linux-amd64-v24-typedatomic.json) | Ownership | 7.89 | 27.11 | 45.72 | 88.77 | 317.0 | 112 | 154,701,219 |
| [commit](testdata/bench/results/linux-amd64-v24-commit.json) | Ordinary | 12.40 | 16.46 | 24.19 | 14.18 | 86.4 | 5,780 | 15,930,928 |
| [commit](testdata/bench/results/linux-amd64-v24-commit.json) | Ownership | 11.72 | 6.70 | 9.96 | 5.65 | 76.4 | 20 | 39,127,658 |
| [scan](testdata/bench/results/linux-amd64-v24-scan.json) | Ordinary | 16.98 | 9.75 | 16.75 | 8.14 | 80.5 | 1,712 | 13,754,840,954 |
| [scan](testdata/bench/results/linux-amd64-v24-scan.json) | Ownership | 14.75 | 69.55 | 87.34 | 62.27 | 86.1 | 36 | 1,928,417,807 |

In this run, median wall time fell by 59% for mixed assignments and increased by 14% for the typed counter. The word scanner took 7.13 times as long. Inspection of the two loop bodies showed five calls to the wrapper in the checked binary and none in the ordinary binary. Ownership mode disables the ordinary inliner because it reloads bodies from before cleanup insertion. The measured difference includes the extra calls, length guards and other generated code differences.

Each row covers 51 process samples. Wall time includes startup, compiler time excludes linking and sampled RSS can miss short peaks. The counter used CPUs 1 through 4 and the other programs used CPU 4. These affinity settings do not reserve the CPUs.

```sh
export GOAMD64=v1 GOFLAGS=-buildvcs=false
GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload typedatomic --samples 51
for workload in commit scan; do
    GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$workload" --samples 51
done
```

The [atomic](testdata/bench/atomic/main.go) and [mutex](testdata/bench/mutex/main.go) workloads each run four workers doing 1,048,576 updates apiece to one shared counter. Each checks the sum after receiving all four completion messages. These are sustained contention tests. Each row covers 51 samples on CPUs 1 through 4 with `GOMAXPROCS=4` and `GOAMD64=v1`. Compiler time covers the main package. Wall time includes startup. CPU utilization divides total CPU time by total wall time, with 100% corresponding to one busy core. RSS sampling can miss short peaks.

| Workload | Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | CPU % | Median peak KiB | Updates/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [atomic](testdata/bench/results/linux-amd64-v23-atomic.json) | Ordinary | 7.90 | 25.03 | 42.94 | 67.83 | 269.3 | 1,824 | 167,564,842 |
| [atomic](testdata/bench/results/linux-amd64-v23-atomic.json) | Ownership | 7.88 | 27.23 | 43.37 | 76.54 | 297.6 | 108 | 154,044,791 |
| [mutex](testdata/bench/results/linux-amd64-v23-mutex.json) | Ordinary | 9.24 | 48.23 | 64.12 | 121.28 | 251.0 | 1,868 | 86,967,554 |
| [mutex](testdata/bench/results/linux-amd64-v23-mutex.json) | Ownership | 8.15 | 98.70 | 104.72 | 266.19 | 268.0 | 112 | 42,495,450 |

On this host, the median wall time increased by 8.8% for atomic increments and by a factor of 2.05 for the contended mutex. The mutex also consumed 2.19 times as much CPU time. The checked binaries used less sampled resident memory. These measurements include different scheduler and runtime implementations, so they cannot isolate the effect of GC. The checked scheduler uses its four-worker limit independently of `GOMAXPROCS`. CPU affinity restricts the process to four logical CPUs without reserving them exclusively.

Reproduce from this directory with the fork at `$GOROOT` and four available CPUs.

```sh
for workload in atomic mutex; do
    GOMAXPROCS=4 GOAMD64=v1 GOFLAGS=-buildvcs=false taskset -c 1-4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$workload" --samples 51
done
```

The [branch selection benchmark](testdata/bench/choose/main.go) updates alternating fields and an independent total 16,000,001 times. The [51 alternating samples](testdata/bench/results/linux-amd64-v22-choose.json) ran on CPU 4, with `GOMAXPROCS=1` and `GOAMD64=v1`. Compiler time covers the main package alone. Wall time includes startup. Peak RSS is sampled.

| Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | Median peak KiB | Updates/s |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Ordinary | 10.76 | 22.99 | 41.29 | 20.62 | 1,672 | 695,824,540 |
| Ownership | 10.84 | 20.69 | 25.23 | 18.32 | 20 | 773,265,292 |

The median wall time fell by 10% in this run. The difference in median compiler time was under 0.1 ms. The program allocates one record and performs no heap allocation in the loop. Startup and runtime footprint contribute to these numbers. The small sampled RSS can miss short peaks.

Reproduce with `GOMAXPROCS=1 GOAMD64=v1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --samples 51 --workload choose`.

The [CRC-32 workload](testdata/bench/checksum/main.go) checks 8 MiB of data against a reference checksum from zlib. The [51 alternating samples](testdata/bench/results/linux-amd64-v14-checksum.json) used one CPU and include startup. Compilation measures the main package without linking. Sampled peak RSS can miss short peaks.

| Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | Median peak KiB | Bytes/s |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Ordinary | 10.01 | 44.03 | 83.88 | 40.60 | 1,676 | 190,538,379 |
| Ownership | 10.06 | 41.18 | 51.31 | 37.58 | 20 | 203,728,040 |

Run the matrix on a v4 host. Use a CPU from your process affinity mask for the timed comparison.

```sh
o=src/cmd/compile/internal/ownership/testdata
for level in v1 v2 v3 v4; do
    python3 "$o/compat/measure.py" --benchmarks --goamd64 "$level" bin/go "$STOCK_GO"
done
GOMAXPROCS=1 GOAMD64=v1 GOFLAGS=-buildvcs=false taskset -c 4 python3 "$o/bench/measure.py" bin/go --workload checksum --samples 51
```

The [v14 comparison](testdata/compat/linux-amd64-v14-benchmarks.json) includes the new two-channel workload. All 44 ordinary binaries matched official Go 1.27.5 and all 44 checked workloads passed. The [dependency run](testdata/compat/linux-amd64-v14.json) still accepts nine of 16 programs.

The [v13 benchmark build comparison](testdata/compat/linux-amd64-v13-benchmarks.json) matched official Go 1.27.5 byte for byte on all 43 ordinary fixtures. All 43 checked builds ran with the expected output and passed the entry point and symbol checks.

The [v13 dependency run](testdata/compat/linux-amd64-v13.json) passed nine of 16 programs in checked mode and matched all 16 ordinary builds. [Selection tests](dependencyselect_test.go) cover `slices.Contains` and `slices.Index` with empty slices, repeated values, cross-package calls and cache reuse. Selecting `slices.Insert` brings back a helper that uses `unsafe`, so the build fails. This result covers the selected calls only.

The [v10 dependency run](testdata/compat/linux-amd64-v10.json) and [v9 run](testdata/compat/linux-amd64-v9.json) each passed eight of 16 programs. The case added in v9 calls `color.Gray.RGBA`. The [integration test](dependency_test.go) checks all 256 gray levels. This does not enable the model interfaces or the rest of `image/color`. The [v8 dependency run](testdata/compat/linux-amd64-v8.json) passed the same seven of 16 programs as the [v7 record tests](testdata/compat/linux-amd64-v7-records.json). The additional case since the [map tests](testdata/compat/linux-amd64-v7-maps.json) is `new(list.List).Len()`. Populating the list would require a proof for linked elements. All 16 ordinary builds matched official Go 1.27.5. The measured calls cover only part of each package.

The compiler can omit an uninitialized private `//go:linkname` variable from a dependency if neither the retained code nor any generic function refers to it. The [archive tests](dependency_test.go) check that the target symbol is absent. A blank import of `unsafe` needed only for discarded declarations does not expose any identifier. A named import used solely in omitted functions can be dropped. Retained uses, dot imports, active aliases and exported aliases remain unsupported.

A [pure integer reduction](reduction.go) of the form `if n <= 0 { return seed }; return term(n) + f(n-1)` can run in one frame. The seed must be constant. The term may use only the parameter, constants and a restricted set of integer operations without side effects or faults. Addition, multiplication, bitwise AND, OR and XOR preserve the result when regrouped even on overflow. For a signed count and an equality test against zero, every entry must be a known nonnegative call in the main package. Other recursive cycles still require a stack proof.

The [roadmap corpus](corpus_test.go) runs each [language example](testdata/corpus/language) and [behavior example](testdata/corpus/semantics) in ordinary mode and two checked profiles. Both checked profiles run all 24 language examples and all 10 behavior examples. These counts describe this corpus only.

```sh
# Run from src/cmd/compile/internal/ownership with this toolchain on PATH.
go test -count=1 -run '^TestOwnershipCorpus$' .
for target in FuzzFlowLiveness FuzzFlowGrowth FuzzReadSummary; do
    go test -run '^$' -fuzz "^$target$" -fuzztime 45s .
done
```

The [v103 compiler](https://github.com/yaseralnajjar/go/commit/5165c6f408730d570925ee6dcfd2f76ccd9f5063) passed all 24 language and 10 behavior examples. The [original dependency comparison](testdata/compat/linux-amd64-v103-original.json) used the source, module versions and checks from [v5](https://github.com/yaseralnajjar/go/tree/e21e6a7a6cda373becd0b70c9c0a2d842d3702f9/src/cmd/compile/internal/ownership/testdata/compat). Ownership mode passed 15 of those 16 examples, up from three. The dependency graph of `uuid.MustParse` was still rejected. All 16 ordinary binaries matched Go 1.27.5. The expanded corpus changed the inputs for `unicode.IsDigit` and `xxhash.Sum64`, so the original fixtures were rerun independently.

On [v137](https://github.com/yaseralnajjar/go/commit/fed44c568b27c38a940a0065cef75a22412e580a) all 24 language and 10 behavior examples passed again. The [original 16 dependency programs](testdata/compat/linux-amd64-v137-original.json) produced the same 15 passes and one rejection. All 16 ordinary binaries matched Go 1.27.5.

The v141 run used the original 16 inputs and module files with [separate compiler caches](testdata/compat/measure.py). The report matched [v137](testdata/compat/linux-amd64-v137-original.json) byte for byte, including the rejection of `uuid.MustParse`.

To repeat that comparison from the fork root, use the toolchain for the revision under test and set `GOROOT_BOOTSTRAP` to the official release. The module cache must contain the versions in the original go.mod.

```sh
d=$(mktemp -d)
p=src/cmd/compile/internal/ownership/testdata/compat
for file in measure.py go.mod go.sum
do
    git show "e21e6a7a:$p/$file" > "$d/$file"
done
(unset GOROOT
 GOPROXY=off python3 "$d/measure.py" "$PWD/bin/go" "$GOROOT_BOOTSTRAP/bin/go")
```

The [version 5 compatibility run](testdata/compat/linux-amd64-v5.json) compared the final compiler and linker with stock Go 1.27.5. Ordinary builds matched for all 16 programs. Ownership mode passed three, covering `cmp.Or`, integer `cmp.Compare` and `cmp.Less`, and a type-only dependency on `constraints.Integer`. The other 13 failed at build time. The checked subset remains unsuitable for general application builds.

At `cadb8bfd`, 10 small programs exercised published standard-library and third-party APIs. All 10 produced the expected output and byte-identical executables in ordinary mode with the fork and official Go 1.27.5. In ownership mode, `cmp.Or` ran, as did a generic integer function using the public `golang.org/x/exp/constraints` constraint. The latter exercises a type-only dependency. The checked builds of integer `cmp.Compare` and `cmp.Less` failed while checking their nested generic helper. The examples using `slices.Contains`, `math/bits`, `encoding/binary`, `strings`, `sync.Mutex`, `xxhash.Sum64` and `uuid.MustParse` also failed to build. [Results and diagnostics](testdata/compat/linux-amd64-cadb8bfd.json)

Integer `cmp.Compare` and `cmp.Less` now work, including calls through generic functions in other packages. When a generic function calls another, the compiler can load the callee's type dictionary from its own. The reader records the direct target, hidden formal, argument expression and exact dictionary word for that call. The checker verifies all four before compiling the load. Ordinary pointer arguments at the same call still need a valid borrow. The tests read the linked dictionary words for two distinct integer types that share a machine representation. [Compiler checks](dictionary.go) · [Cross-package and borrow tests](subdict_test.go) · [Dependency comparison](testdata/compat/linux-amd64-nested-generics.json)

At `1b2322dc`, the comparison also exercised six standard-library packages with no imports on Linux/amd64. These cover linked containers, color conversion, Unicode tables and UTF validation. Ownership mode rejected all six packages during compilation. Across the 16 programs, three ran in ownership mode and all 16 produced byte-identical ordinary executables with both toolchains. [Results and diagnostics](testdata/compat/linux-amd64-1b2322dc.json)

On Linux/amd64, run the following from the repository root. The script uses pinned module versions and checks each successful program's output. For successful checked builds it also checks the ownership startup symbol and the absence of GC allocator, startup, write barrier and background mark worker symbols. A populated module cache allows `GOPROXY=off` for offline repetitions. [Compatibility workloads](testdata/compat/measure.py) · [Module versions](testdata/compat/go.mod)

```sh
python3 src/cmd/compile/internal/ownership/testdata/compat/measure.py ./bin/go /path/to/official/go/bin/go
```

The same script in `--benchmarks` mode discovers every benchmark with a `main.go` one directory under `testdata/bench`. The Linux workflow requires a successful checked build, execution and symbol check for each one. It also requires byte-identical ordinary executables after removing build IDs and trimming paths. The two toolchains use independent temporary caches. [All 38 programs](testdata/compat/linux-amd64-v9-benchmarks.json) met those conditions on v9. The [initial v10 run](testdata/compat/linux-amd64-v10-benchmarks.json) includes parallel execution and passes all 39 programs. The [aggregate run](testdata/compat/linux-amd64-v10-aggregate-benchmarks.json) passes all 40, with unchanged [dependency results](testdata/compat/linux-amd64-v10.json). This checks correctness and build isolation. Timing measurements run separately.

```sh
GOPROXY=off python3 src/cmd/compile/internal/ownership/testdata/compat/measure.py --benchmarks ./bin/go /path/to/official/go/bin/go
```

For the aggregate change, the ownership, noder and walk suites passed 1,957 tests and subtests in each compiler profile, with no skips. The [aggregate workload](testdata/bench/aggregate/main.go) initializes two slots per call, one conditionally, over 100,000 calls. Across [51 samples](testdata/bench/results/linux-amd64-v10-aggregate.json) pinned to one CPU, median process time went from 4.21 ms in ordinary Go to 2.64 ms with ownership. Median compiler time was 9.38 ms and 9.16 ms respectively. The measurements include process startup and only cover this workload.
