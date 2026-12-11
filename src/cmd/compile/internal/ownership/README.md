# Experimental Go ownership mode

On linux/amd64 (GOAMD64=v1), the fork can build a statically linked executable whose entry calls checked Go code directly. Its heap allocator reclaims objects when the last owner leaves its checked scope. The executable runs without a tracing collector, a GC heap, or the Go scheduler. This is a single-threaded implementation stage.

Build the release toolchain from the repository root with a suitable Go bootstrap installation, then use its go command.

```sh
(cd src && ./make.bash)
bin/go build -ownership -o app ./path/to/main
./app
```

The build flag enables the compiler flag of the same name in the selected packages and their explicit dependencies. It also selects the ownership runtime sources and a separate runtime archive. Low-level compiler and linker invocations must supply that matching runtime archive. An object-header bit records the mode. The linker rejects a mismatch along any checked import edge, including blank imports, and rejects checked libraries in an ordinary executable. A regular build uses Go's normal startup, allocator, garbage collector, and scheduler.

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

Here the return transfers ownership to the caller. The assignment moves it from `first` to `next`. The call borrows it until `increment` returns. Using `first` again, returning the argument of `increment`, or passing `next` twice to a function expecting two exclusive borrows produces a diagnostic.

| Construct | Checked behavior |
| --- | --- |
| Values | Integer and boolean operations, scalar locals, fields and elements of pointer-free aggregates. Potential bounds, division and shift failures must be eliminated by normal compiler proofs. |
| Owners | A declaration can acquire a fresh allocation, a pointer returned from a checked call, or another live owner. Returning an owner transfers it. Pointer assignments after initialization and pointer-containing object graphs are rejected. |
| Borrows | Pointer parameters and slice parameters borrow for one call. Taking a local address or slicing an array for a call needs no annotation. Read-only parameters of checked local functions can share a borrow. A write requires exclusive access to its field, array element, or slice capacity. Constant projections can prove disjointness. Imported calls and closure captures require exclusive access. |
| Slices | Fixed-size local `make`, array slicing at a call, indexing, `len`, `cap`, and iteration. Escaping slice views, append and dynamic growth are unsupported. |
| Control flow | Conditionals, supported `for` and `range` loops, returns, and unlabeled break and continue. A conditional move leaves the original name usable only if every path that reaches the next use retains it. Moving a value from outside a repeated loop into its body is rejected. |
| Functions | Direct calls in checked packages, simple scalar generic instantiations and immediately invoked function literals with checked captures. The standard library’s generic `cmp.Or` works with a borrowed integer slice passed using `s...`. Stored closures, interface dispatch, and recursive call chains are unsupported. |
| I/O | `print` and `println` accept a single constant string and write to standard error. |

Goroutines, channels, maps, package variables, package initialization functions, panic/recover, defer, cgo, unsafe, reflection and the usual OS and I/O packages are outside this stage. Only compatible source packages can participate. Unsupported programs can fail in the compiler or when the linker detects an unsupported runtime dependency. The mode provides no general standard-library compatibility or formal safety proof.

## Lifetimes and code generation

The checker runs on typed IR before inlining. It follows single-assignment bindings backwards from pointer returns to identify escaping `new` expressions. A forward walk tracks definitely live owners. At an `if`, the checker intersects the live sets from branches that can continue. A heap move into an inner scope transfers cleanup to the new binding and clears the original pointer. The outer cleanup tests that pointer only at sites that may need a conditional release. Stack moves and same-scope heap moves need no runtime flag. Local allocations can use Go's existing stack placement. A returned allocation uses an explicit allocation call. The caller releases that storage in reverse acquisition order at an exit from the owning IR block, including loop backedges, break, continue and early return. A return expression is evaluated before surrounding owners are released. Moving the returned owner removes it from that exit's cleanup list. This stage uses lexical lifetimes and can retain an object beyond its last read.

Borrow checking uses byte ranges relative to each storage root. A slice grants access up to its capacity, including elements beyond its current length. A zero-capacity slice grants no access. Unknown offsets and zero-sized fields are handled conservatively. Writes through parameters propagate back through the package's direct call graph. Overlapping arguments can share a root when all overlapping accesses are read-only. Write effects for imported functions are unavailable, so their borrow arguments require exclusivity.

Inlining is disabled in this mode because the inliner can reload the original body from unified IR, before cleanup insertion. Normal escape analysis, SSA optimization, bounds-check elimination, machine code generation and the linker's nosplit stack checks still run. An ownership link starts reachability at a dedicated process entry. It rejects reachable executable code outside checked packages and a small list of runtime functions. This catches hidden allocator and panic calls introduced by lowering. The process uses the Linux initial stack, and the linker bounds each supported call chain. The compiler rejects disabled bounds checks.

The single-threaded allocator uses 64 slots of 64 bytes and one 4 KiB slot for objects from 65 bytes through 4 KiB. It zeroes a slot on acquisition and releases it as soon as its owner leaves scope. The fixed backing storage totals 8 KiB plus occupancy metadata. Oversize objects and allocations that overflow their size class receive private anonymous mappings that are unmapped on release. This design depends on the single-thread guarantee. A concurrent runtime would need synchronization or per-processor storage.

## Design sources

- The upstream escape analysis proves when storage can live on a goroutine stack. The slice alias pass proves a narrower property that permits reuse after certain appends. The experimental runtime free operation has object-size and layout restrictions and can decline to reclaim an object. [Escape analysis](../escape/escape.go) · [Alias analysis](../escape/alias.go) · [Runtime allocator](../../../../runtime/malloc.go)
- The Go arenas proposal groups lifetimes. Its experimental implementation uses quarantine and collection to govern address reuse. This branch instead requires a unique owner at reuse time. [Go proposal 51317](https://github.com/golang/go/issues/51317) · [Arena implementation](../../../../runtime/arena.go)
- The Rust compiler checks whether two places can overlap by comparing projections from a root. Its drop elaboration tracks which move paths are initialized at each exit. The Go implementation uses the same two questions with Go field layouts, slice capacity and structured control flow. It infers read-only parameters from their uses. The reference checkout was `rust-lang/rust` at `26ea3e3a`. [Rust place conflicts](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_borrowck/src/places_conflict.rs) · [Rust drop elaboration](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_transform/src/elaborate_drops.rs) · [Rust borrow tests](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/tests/ui/borrowck/borrowck-slice-pattern-element-loan-slice.rs)
- Perceus inserts precise reference-count operations and can reuse dead storage in a functional language. Here a single owner suffices for deterministic releases without counts. The paper's guarantees do not establish correctness for Go aliases or shared mutable state. [Perceus, PLDI 2021](https://www.microsoft.com/en-us/research/publication/perceus-garbage-free-reference-counting-with-reuse/)

## Validation and measurement

Run from the repository root with the fork's toolchain.

```sh
bin/go test -count=1 cmd/compile/internal/ownership
bin/go tool dist test -k
python3 src/cmd/compile/internal/ownership/testdata/bench/measure.py ./bin/go --samples 15
```

The tests execute native programs, inspect their ELF symbols, alternate ordinary and checked builds through the same cache, exercise cross-package mode mismatches and check rejection diagnostics. They cover ownership moves, aliases, zero-initialization, pool overflow, early returns and loop exits. A memory-limited subprocess allocates 128 MiB cumulatively in 8 KiB objects under a 32 MiB virtual address limit.

The Linux benchmark runs three workloads in each mode and verifies their results. One allocates a million eight-byte integers. The other allocates 16,384 four-KiB arrays and reads their first and last elements. The mixed workload keeps two 4 KiB arrays and one 4,104-byte array live together for each of 4,096 iterations. Noinline factories keep the allocations across a call boundary. It measures whole-process latency and throughput, user and system CPU time, sampled peak resident memory, file size and the duration of an uncached invocation of the package compiler. Process timing includes startup, and RSS sampling can miss brief peaks. Each trial alternates execution order. These workloads measure object turnover. Server latency and concurrent applications require separate benchmarks.

### Regression results

The toolchain at `3e1d0f9b` bootstrapped from the official Go 1.27.5 release in a separate checkout and passed the ownership tests. Ordinary and ownership executables both matched an independent reference in 192 cases covering 16 object sizes, moves, early returns and nested loop exits.

The full Go distribution suite completed on Linux/amd64. Its only failure was `runtime/secret.TestCore` under `GOEXPERIMENT=runtimesecret`. The host does not expose `/proc/sys/kernel/core_pattern`. The same test failed for the same reason with the official Go 1.27.5 binary. The extended ordinary shared-library suite passed 28 tests, including its standard-library build. It skipped two gccgo tests because gccgo was unavailable.

### Measured results

This run used revision `3e1d0f9b` of the Go 1.27.5 fork on Linux 6.18.64 x86-64 with default Go runtime settings. Each row summarizes 15 process executions. CPU percentage is summed user and system CPU time divided by summed wall time. It can exceed 100% for the ordinary runtime. The reported p95 is the nearest-rank estimate.

| Allocation workload | Mode | Throughput (objects/s) | Process median / p95 (ms) | Median CPU time (ms) | CPU | Median peak RSS (KiB) | Median compile (ms) |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 8 bytes | Ordinary | 83,496,855 | 11.98 / 20.76 | 12.79 | 107.7% | 6,388 | 6.89 |
| 8 bytes | Ownership | 173,186,054 | 5.77 / 7.99 | 5.48 | 92.6% | 20 | 6.60 |
| 4 KiB | Ordinary | 805,329 | 20.34 / 179.30 | 32.46 | 137.3% | 8,052 | 7.29 |
| 4 KiB | Ownership | 378,318 | 43.31 / 167.26 | 42.45 | 97.4% | 24 | 7.41 |

At that revision the fixed pool served all the small allocations. The large workload used 16,384 mappings and 16,384 unmaps. Its throughput shows the cost of a system call on both allocation and release. The separate process entry also removes ordinary runtime startup costs. Both effects contribute to the end-to-end measurements.

### Remaining runtime work

The current entry cannot start a Go goroutine. A scheduler-enabled implementation must give goroutine stacks, channel buffers and queued values defined owners across blocking calls, wakeups, select cancellation and channel close. The ordinary channel implementation can retain a pointer into a blocked sender's stack. A call-scoped borrow is insufficient to justify that lifetime. Panic unwinding and deferred calls also need cleanup ordering that accounts for captured owners. These are open requirements for a general mode. [Channel implementation](../../../../runtime/chan.go) · [Stack management](../../../../runtime/stack.go) · [Panic and defer](../../../../runtime/panic.go)
