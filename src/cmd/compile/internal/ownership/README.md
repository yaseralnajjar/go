# Experimental Go ownership mode

On linux/amd64 (GOAMD64=v1 through v4), the fork can build a statically linked executable that runs checked Go code. Its heap allocator reclaims objects at checked replacement and scope boundaries. Checked goroutines share a scheduler thread. Workers can compute and transfer buffered messages on separate OS threads within the startup processor budget. A freestanding runtime supplies guarded stacks and channel rendezvous without a tracing collector or GC heap.

The [text builder](CHECKING.md#building-a-string) supports private local writes, UTF-8 encoding and snapshots. The [sleep and cancellation checks](RUNTIME.md#sleep-and-cancellation) cover scalar results returned across a suspension. The documentation lists restrictions for each operation.

A [field getter](CHECKING.md#returning-a-borrow-of-a-field) can lend part of an aggregate to its caller across a package boundary. The caller keeps ownership of the whole allocation.

An [old slice header](CHECKING.md#keeping-a-view-across-append) can survive growth of its owner. A write to the new slice reaches the old view if the two still share the same array. The compiler checks this even when neither header is passed to `cap`. A [short-circuit condition](CHECKING.md#short-circuit-evaluation-and-recovery) can contain a checked call that panics.

A [worker](RUNTIME.md#holding-a-buffer-during-a-channel-operation) can retain a buffer across a select or transfer it through a [slice channel](RUNTIME.md#sending-variable-length-slices). A [slice cursor](CHECKING.md#following-a-slice-cursor) can pass short windows of a converted string to a borrower such as `xxhash.Sum64`.

A [deferred reader](CHECKING.md#retaining-a-deferred-argument) can keep the original pointer while a loop replaces the variable. A [worker](RUNTIME.md#conditional-child-launches) can choose a child by branch and forward its original scalar and channel arguments. An immediate read-only call can borrow a [slice of a private array](COMPATIBILITY.md#borrowing-a-package-array).

A [borrow of a nested field](CHECKING.md#borrowing-nested-fields-and-array-elements) can start in a branch or loop. A [joined task](RUNTIME.md#task-groups-and-results) can read scalar fields and constant array elements through a pointer. Its arguments contain copies of those values.

The [process startup checks](RUNTIME.md#process-arguments-and-environment) support read-only `os.Args`, `os.Getenv` and `os.LookupEnv`. [Package string tables](CHECKING.md#package-string-tables) can lend bounded slices to local code. A worker launched at the start of a bounded range can send a result back in the same iteration.

See the [architecture roadmap](ROADMAP.md) for the proposed ownership rules, remaining limitations and release criteria.

Build the release toolchain from the repository root with a suitable Go bootstrap installation, then use its go command.

```sh
(cd src && ./make.bash)
bin/go build -ownership -o app ./path/to/main
./app
```

The same flag works with `bin/go run -ownership ./path/to/main` and `bin/go install -ownership ./path/to/main`. Use `bin/go list -ownership -deps -export ./path/to/main` to obtain the dependency archives for a checked build. Listing packages does not validate the final link. Use `bin/go list -ownership -test -deps -export ./...` to include checked test archives. Module queries with `-m` are unavailable in this mode.

### Testing a package

```sh
bin/go test -ownership -v ./...
bin/go test -ownership -run '^TestRoundTrip$' -count=3 ./path/to/package
bin/go test -ownership -c -o checked.test ./path/to/package
./checked.test
```

The [checked driver](../../../go/internal/test/ownership.go) supports sequential top-level tests in the package and in an external test package. The [testing subset](../../../../testing/ownership.go) provides `T.Fail` and `T.Failed`. Use `-list` to list test names, `-run` and `-skip` to select tests, and `-failfast` to stop after the first failing test. The driver applies these options when generating main and enforces `-timeout` on the test process. Test results are never cached. A standalone binary runs the whole suite and rejects arguments. To pass a flag named `-ownership` to an ordinary test binary, use `go test -args -ownership`.

The driver rejects subtest patterns, custom test mains, runnable examples, fuzz targets, benchmarks, instrumentation and unsupported test flags. Test-only imports and unselected tests must still pass ownership checks. A failure is reported after the current test returns and releases its owners. The [allocation test](testmain_linux_amd64_test.go) checks this order and the exit status.

The build flag enables the compiler flag of the same name in the selected packages and their explicit dependencies. It also selects the ownership runtime sources and a separate runtime archive. Low-level compiler and linker invocations must supply that matching runtime archive. Checked machine-code objects carry a versioned ownership header and the standard unlinkable bit. Together they require the ownership-aware linker, including when a stock linker is invoked directly with its version-check override. The export-data header stays compatible with Go tooling. Rebuild checked archives whenever the [ownership version](../../../internal/objabi/util.go) changes. A package can export checked summaries and definitions that need a concrete interface receiver at the call site. An exported definition without a checked body cannot be called directly. Each worker call identifies its channel arguments and the linker verifies their number against the worker entry. The linker rejects a mismatch along any checked import edge, including blank imports, and rejects checked libraries in an ordinary executable. A regular build uses Go's normal startup, allocator, garbage collector, and scheduler.

On Linux/amd64, the runtime and checked packages share one `internal/cpu` archive. The [startup code](RUNTIME.md#bootstrap-for-native-scheduling) publishes feature flags and the cache line size before package initialization. Checked callers can read these values directly. Calling the probes, taking addresses and changing the feature table are rejected. With `-gcflags='all=-N -l'`, the driver keeps the runtime and CPU detection optimized while applying the requested flags to checked application code.

The linker also enforces the input boundary for direct tool invocations. It rejects native object members anywhere in an ownership link, including unused data-only members. Checked packages normally contribute only compiler-produced text. The runtime contributes only the named routines accepted by the linker. Builds assume a trusted toolchain and intact Go object metadata.

### Diagnosing a rejected build

The [target check](../../../internal/objabi/util.go) runs before the driver selects runtime and standard library sources. It uses the requested GOOS and GOARCH, including when cross-compiling. The compiler and linker repeat the check independently. For example, `GOOS=linux GOARCH=arm64 go build -ownership` reports the unsupported target before attempting to compile dependencies. Ordinary builds keep the upstream target selection.

The driver identifies incompatible options such as `-race`, `-cover` and `-buildmode=pie`. For a compiler error under a dependency’s package heading, check the selected implementation on the target platform. The driver determines whether to pass `-complete`. Forcing it on a mixed package would invalidate that check. C code, external definitions and application assembly remain unsupported.

The compiler also accepts standard library packages with empty assembler output or verified, argument-free return functions. It checks each declaration against the assembler's symbol list. The [driver and linker](../../../internal/goobj/ownership.go) independently match every assembly definition to its compiler-generated wrapper, even for unused entries. On AMD64 the only accepted paths are a return or a direct jump over marker bytes to a return. Any stack frame, executable relocation, additional data definition or unproved entry rejects the build. The [integration tests](assembly_linux_amd64_test.go) exercise the original standard library sources and direct links with altered archives. The runtime's frame address intrinsics may remain declared for bootstrap compilation. Checked code cannot reference them.

The [package checks](package.go) identify embedded variables and package storage whose lifetime cannot be established. A retained `//go:linkname` declaration names both the local declaration and the linker symbol. For example, a checked build can use `math/bits.OnesCount64`, while `math/bits.Div64` needs the runtime’s division and overflow errors. Use `go list -ownership -deps` to inspect the selected graph. Package initialization and other reachable callers may keep a declaration live.

## Where to start

| Question | Guide |
| --- | --- |
| When can I use a value after an assignment? | [Transfers and borrows](CHECKING.md#local-borrows-and-slice-views), [field moves](CHECKING.md#independent-ownership-of-local-fields-and-entries) and [exceptional exits](CHECKING.md#exceptional-exits) |
| What can workers share? | [Shared state](CHECKING.md#sharing-scalar-state), [channels](RUNTIME.md#shared-channels-and-bounded-workers) and [task groups](RUNTIME.md#task-groups-and-results) |
| Which dependencies have been tested? | [Standard library and module comparisons](COMPATIBILITY.md#dependency-compatibility) |
| How does the runtime reclaim memory? | [Code generation and lifetimes](RUNTIME.md#lifetimes-and-code-generation) and [allocation accounting](MEASUREMENTS.md#tracking-individual-allocations) |
| How do I reproduce the results? | [Build and process costs](MEASUREMENTS.md#whole-process-and-build-costs), [validation](MEASUREMENTS.md#validation-and-measurement) and the [release criteria](ROADMAP.md#evidence-required-for-release) |

## Current limits

Close with outstanding senders, concurrent mutation of wait queues and selector lists, shared pointer borrows across goroutines, general-purpose maps, general addressable package state and shared mutable aggregates, general panic unwinding, arbitrary deferred closures, cgo, unsafe operations beyond [layouts and address comparisons](CHECKING.md#comparing-addresses-without-retaining-pointers), dynamic reflection and general operating system access are outside this stage. Main and workers can use [synchronous descriptor reads and writes](RUNTIME.md#file-descriptor-io), including through checked helpers. [Scheduled sleep](RUNTIME.md#sleep-and-cancellation) requires a direct call in main or a worker. Timers can wake while a descriptor call blocks. Only compatible source packages can participate. Unsupported programs can fail in the compiler or when the linker detects an unsupported runtime dependency. The mode provides no general standard-library compatibility or formal safety proof.

## When a conditional borrow ends

In `if update(q) && check(p) { ... }`, a temporary alias `q := p` can have its last use in the first call. Only the boolean reaches the second call. If the body or a loop backedge needs that alias again, the [liveness check](flow.go) follows that path too. The same reasoning applies to `||`, negation, a boolean return and a direct local boolean assignment. Arguments within a call remain grouped.

Expression switches test each nonconstant case in source order. A default in the middle runs only after the final miss or a fallthrough. A fallthrough skips the next comparison. Tags that may retain a pointer keep all comparisons together. [Generated tests](flow_test.go) compare operand traces with Go evaluation and check dispatch and fallthrough paths. The design draws on [rustc’s handling of short-circuit paths](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_build/src/builder/expr/into.rs#L156-L202) and leaves code generation to Go’s ordinary expression lowering.

## What compiles

```go
package main

func cell(n int) *int {
	p := new(int)
	*p = n
	return p
}

func increment(p *int) { *p++ }

func main() {
	first := cell(41)
	next := first
	increment(next)
	if *next == 42 {
		println("ok")
	}
}
```

Here the return transfers ownership to the caller. The assignment moves it from `first` to `next`. The call borrows it until `increment` returns. A subsequent use of `first` can change the inferred transfer into a temporary borrow. Passing `next` twice to a function expecting two exclusive borrows produces a diagnostic.

| Construct | Checked behavior |
| --- | --- |
| Values | Integer, floating-point and boolean operations, including numeric `min` and `max`, scalar locals, fields and elements of pointer-free aggregates, including nested array and struct literals with scalar elements. Parallel stores to scalar names, fields, dereferences and indexed elements preserve Go evaluation order. The compiler must prove bounds, division and shift safety or handle a checked exceptional edge. |
| Owners | A declaration can acquire a fresh allocation, a pointer returned from a checked call, or another live owner. Returning an owner transfers it. A checked call that returns its input pointer can preserve the same owner in place. Whole local pointers can be replaced or swapped under the rules below. Local structs and arrays can contain independently owned fields and elements. First stores can occur in separate branches. |
| Borrows | Pointer parameters and slice parameters borrow for one call. Taking a local address or slicing an array for a call needs no annotation. Read-only parameters can share a borrow, including those of concrete, directly imported functions with a checked summary. A write requires exclusive access to its field, array element, or slice capacity. Constant projections can prove disjointness. Closure captures and imported formals without a proof require exclusive access. |
| Slices | [Fresh dynamic results across packages](CHECKING.md#returning-a-growing-slice), local zero values, constant-size and [length-based allocations](CHECKING.md#allocating-and-borrowing-slice-elements), slicing at a call, indexing, `len`, `cap`, nil comparisons and iteration. Pointer-free slices support `copy` and `clear`. A local slice of integers, floating-point values, booleans or supported pointer-free records and arrays of 1 through 128 bytes can grow using `s = append(s, x, y)` or `s = append(s, src...)`. A [private slice of owned pointers](CHECKING.md#slices-of-owned-pointers) can grow by transferring one owner at a time and replace individual elements at proven indices. A pointer-free local owner can shorten to a proved prefix while keeping its capacity. A local view can stay live across growth if it refers to the initial compiler-owned backing array. A view of dynamically grown storage must end before another append. |
| Channels | A private buffered channel needs a known positive capacity, including one read from an immutable local. Integer, floating-point, boolean, empty struct and [small record and array](CHECKING.md#records-and-arrays-in-channels-and-maps) elements support direct and comma-ok receives. A send of an owned pointer moves it into a FIFO slot. The receive can bind a new owner or replace an initialized entry in a private pointer slice. The checker rejects operations that could block or panic. |
| Goroutines | Main can launch bounded groups of workers, including direct literals and checked generic or imported functions. Workers can compute in parallel before or after a channel operation within the startup processor budget. Workers can exchange ready buffered messages directly. The scheduler handles blocking, close and selection. The compiler sizes the shared channel table for each program. A worker can take up to seven distinct channel arguments interleaved with pointer-free values. Each message is a scalar, an empty signal or a unique heap owner. A `select` can mix up to 64 scalar, signal and pointer communications, with or without a default case. All three kinds support comma-ok receives. For a named pointer from a comma-ok receive, the first use of either binding must test the status. Main can close after all senders join. A single producer can also close under the rules below. |
| Synchronization | [Checked operations](CHECKING.md#sharing-scalar-state) include the 35 integer functions of `sync/atomic`, balanced critical sections using `sync.Mutex` and [bounded task groups](RUNTIME.md#task-groups-and-results) using `sync.WaitGroup`. |
| Maps | A fresh local map can use integers, booleans, strings and [small records and arrays](CHECKING.md#records-and-arrays-in-channels-and-maps) as keys. Values can be scalars, empty structs, small records or arrays, or unique pointers to supported objects. [Literals and iteration](MEASUREMENTS.md#map-literals-and-iteration) work with these representations. Dynamic pointer lookups require a presence guard. Generic functions can instantiate unnamed maps with supported copyable keys and values. |
| Control flow | Conditionals, scalar switches and loops with scoped initializers, supported `for` and `range` loops, returns, labeled and unlabeled break and continue, and fallthrough. A conditional move leaves the original name usable only if every path that reaches the next use retains it. A [loop](loopowner.go) can move an enclosing heap owner if each continuation restores it before the next iteration. Breaks can leave a slot empty. |
| Deferred calls | A direct named call or a checked print outside a loop can be deferred. A non-nested range with a proved bound of at most 64 iterations can also defer direct calls with integer, boolean, static string or [outer stack pointer arguments](CHECKING.md#saving-addresses-in-a-range-loop) and string prints. Arguments are evaluated at registration. On normal return, registered calls execute in reverse order before ownership cleanup. Borrowed storage must live through the call. |
| Functions | Direct calls in checked packages, methods on named pointer-free values or pointers to them, scalar field access through private record receivers, simple scalar generic instantiations and immediately invoked function literals with checked captures. Integer instantiations of `cmp.Compare` and `cmp.Less` can call their nested generic helpers. The standard library’s generic `cmp.Or` accepts individual integer arguments as well as a borrowed slice passed using `s...`. A local interface can dispatch to one pointer type or up to four inferred value types. Calls and closures support small pointer-free records and arrays. A stored local function literal can read and update integer or boolean locals and parameters in its enclosing frame and can borrow a stable pointer during a call. Certain [decreasing recursive calls](recursion.go) have a verified stack budget. Mutually recursive calls require a common decreasing argument. |
| I/O | `print` and `println` accept strings, integers and booleans. The [output tests](print_test.go) compare standard error with ordinary Go. |
