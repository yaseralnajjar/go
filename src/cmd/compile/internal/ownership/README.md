# Experimental Go ownership mode

On linux/amd64 (GOAMD64=v1 through v4), the fork can build a statically linked executable that runs checked Go code. Its heap allocator reclaims objects at checked replacement and scope boundaries. Checked goroutines share a scheduler thread. Up to four workers can compute and transfer buffered messages on separate OS threads. A freestanding runtime supplies guarded stacks and channel rendezvous without a tracing collector or GC heap.

See the [architecture roadmap](ROADMAP.md) for the proposed ownership rules, remaining limitations and release criteria.

Build the release toolchain from the repository root with a suitable Go bootstrap installation, then use its go command.

```sh
(cd src && ./make.bash)
bin/go build -ownership -o app ./path/to/main
./app
```

The same flag works with `bin/go run -ownership ./path/to/main` and `bin/go install -ownership ./path/to/main`. Use `bin/go list -ownership -deps -export ./path/to/main` to obtain the dependency archives for a checked build. Listing packages does not validate the final link. The module and test variants of `go list` are unavailable in this mode. The test harness depends on unsupported runtime features. `go test -ownership` reports that limitation even if the package has no tests. Use `go test -args -ownership` to pass a custom flag of that name to an ordinary test binary.

The build flag enables the compiler flag of the same name in the selected packages and their explicit dependencies. It also selects the ownership runtime sources and a separate runtime archive. Low-level compiler and linker invocations must supply that matching runtime archive. Checked machine-code objects carry a versioned ownership header and the standard unlinkable bit. Together they require the ownership-aware linker, including when a stock linker is invoked directly with its version-check override. The export-data header stays compatible with Go tooling. Rebuild checked archives for [version 64](../../../internal/objabi/util.go). A package can export checked summaries and definitions that need a concrete interface receiver at the call site. An exported definition without a checked body cannot be called directly. Each worker call identifies its channel arguments and the linker verifies their number against the worker entry. The linker rejects a mismatch along any checked import edge, including blank imports, and rejects checked libraries in an ordinary executable. A regular build uses Go's normal startup, allocator, garbage collector, and scheduler.

The linker also enforces the input boundary for direct tool invocations. It rejects native object members anywhere in an ownership link, including unused data-only members. Checked Go packages can contribute compiler-produced text. The runtime contributes only the named routines accepted by the linker. Builds assume a trusted toolchain and intact Go object metadata.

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
| Slices | Local zero values, constant-size and [length-based allocations](#allocating-and-borrowing-slice-elements), slicing at a call, indexing, `len`, `cap`, nil comparisons and iteration. Pointer-free slices support `copy` and `clear`. A local slice of integers, floating-point values, booleans or supported pointer-free records and arrays of 1 through 128 bytes can grow using `s = append(s, x, y)` or `s = append(s, src...)`. A [private slice of owned pointers](#slices-of-owned-pointers) can grow by transferring one owner at a time and replace individual elements at proven indices. A pointer-free local owner can shorten to a proved prefix while keeping its capacity. A local view can stay live across growth if it refers to the initial compiler-owned backing array. A view of dynamically grown storage must end before another append. |
| Channels | A private buffered channel needs a known positive capacity, including one read from an immutable local. Integer, floating-point, boolean, empty struct and [small record and array](#records-and-arrays-in-channels-and-maps) elements support direct and comma-ok receives. A send of an owned pointer moves it into a FIFO slot. The receive can bind a new owner or replace an initialized entry in a private pointer slice. The checker rejects operations that could block or panic. |
| Goroutines | Main can launch bounded groups of workers, including direct literals and checked generic or imported functions. Up to four workers can compute in parallel before or after a channel operation. Workers can exchange ready buffered messages directly. The scheduler handles blocking, close and selection. The compiler sizes the shared channel table for each program. A worker can take up to seven distinct channel arguments interleaved with pointer-free values. Each message is a scalar, an empty signal or a unique heap owner. A `select` can mix up to 64 scalar, signal and pointer communications, with or without a default case. All three kinds support comma-ok receives. A named pointer from a comma-ok receive needs an immediate status test. Main can close after all senders join. A single producer can also close under the rules below. |
| Synchronization | [Checked operations](#sharing-scalar-state) include the 35 integer functions of `sync/atomic`, balanced critical sections using `sync.Mutex` and [bounded task groups](#task-groups-and-results) using `sync.WaitGroup`. |
| Maps | A fresh local map can use integers, booleans, strings and [small records and arrays](#records-and-arrays-in-channels-and-maps) as keys. Values can be scalars, empty structs, small records or arrays, or unique pointers to supported objects. [Literals and iteration](#map-literals-and-iteration) work with these representations. Dynamic pointer lookups require a presence guard. Generic functions can instantiate unnamed maps with supported copyable keys and values. |
| Control flow | Conditionals, scalar switches and loops with scoped initializers, supported `for` and `range` loops, returns, labeled and unlabeled break and continue, and fallthrough. A conditional move leaves the original name usable only if every path that reaches the next use retains it. A [loop](loopowner.go) can move an enclosing heap owner if each continuation restores it before the next iteration. Breaks can leave a slot empty. |
| Deferred calls | A direct named call or a checked print outside a loop can be deferred. A non-nested range with a proved bound of at most 64 iterations can also defer direct calls with integer, boolean or static string arguments and string prints. Arguments are evaluated at registration. On normal return, registered calls execute in reverse order before ownership cleanup. Borrowed storage must live through the call. |
| Functions | Direct calls in checked packages, methods on named pointer-free values or pointers to them, scalar field access through private record receivers, simple scalar generic instantiations and immediately invoked function literals with checked captures. Integer instantiations of `cmp.Compare` and `cmp.Less` can call their nested generic helpers. The standard library’s generic `cmp.Or` accepts individual integer arguments as well as a borrowed slice passed using `s...`. A local interface can dispatch to one pointer type or up to four inferred value types. Calls and closures support small pointer-free records and arrays. A stored local function literal can read and update integer or boolean locals and parameters in its enclosing frame and can borrow a stable pointer during a call. Certain [decreasing recursive calls](recursion.go) have a verified stack budget. Mutually recursive calls require a common decreasing argument. |
| I/O | `print` and `println` accept strings, integers and booleans. The [output tests](print_test.go) compare standard error with ordinary Go. |

### Records and arrays in channels and maps

```go
type Key struct {
    Station uint16
    Sensor  uint16
}
type Stats struct {
    Count uint32
    Sum   int32
}
m := make(map[Key]Stats)
k := Key{Station: 3, Sensor: 7}
v := m[k]
v.Count++
v.Sum += 12
m[k] = v
```

A value can occupy up to eight bytes, including alignment padding. Each field or array element must be a supported scalar or another such aggregate. Embedded, blank, zero-sized, synchronization and pointer-bearing fields are excluded. An empty struct has its own signal and set representation. Map keys have the additional requirement that every leaf be an integer or boolean. For example, the two floating-point zeros compare equal but have different bit patterns, and a NaN is unequal to itself. A table indexed by bits cannot preserve those rules.

The [compiler](aggregateword.go) saves each operand once. It projects typed fields, masks each one to its declared width and places it at its Go layout offset. Padding contributes zero. A receive or lookup saves one word before rebuilding the typed value. A [generic use](aggregateword_test.go) has the same layout checks, including for shapes containing a pointer. [Rust's scalar replacement pass](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_transform/src/sroa.rs) illustrates why checking eligibility for field projection is a separate decision from doing the projection. Go keeps each value intact until it crosses a storage boundary.

The [meter example](testdata/bench/meters/main.go) sends eight-byte readings through a buffered channel. A [second package](testdata/bench/meters/leaf/packet.go) borrows the packet bytes for big-endian decoding and updates a table of per-sensor statistics. After 65,536 readings the consumer closes a stop channel. The producer can have sent at most eight extra packets when it acknowledges the stop. The test checks the count and signed sum at all 1,024 keys.

### Switches and labeled exits

A [fallthrough](switch.go) runs the outgoing case's cleanup before entering the following body. Go skips the next case's test on this path. The checker considers both direct entry and fallthrough, retaining an owner only if both paths have it and preserving loans from either path. The [liveness analysis](flow.go) follows the same edges.

For [labeled exits](branch_test.go) the destination determines which scopes end. A continue to an enclosing loop drops the owners created in the current iteration and keeps the loop initializer alive. A break can also end that initializer's lifetime. The [independent check](fixedaudit.go) reconstructs the target stack and verifies live allocations at each exit. The [control flow workload](testdata/bench/jumpframe/main.go) combines a switch, a labeled break, a labeled continue and imported counters. Arbitrary jumps remain unsupported.

### Returning a closure

A private function can return a single function literal that captures its integer and Boolean parameters. Bind the result directly in the body of a nongeneric named function.

```go
func counter(n int) func() int {
	return func() int { n++; return n }
}
```

Each call such as `f := counter(3)` initializes independent storage in the caller. The compiler preserves argument evaluation order with one parallel assignment. Calls to `f` borrow those slots. A deferred call saves its explicit arguments when registered and observes the same slots on exit. Copying the function value, taking its address, capturing it again and launching it as a goroutine remain unsupported. [Lowering](closureresult.go) · [Tests](closureresult_test.go)

### Local borrows and slice views

A direct checked [method](method.go) can borrow a local pointer or a saved view in any argument position. The overlap check includes the receiver. Two mutable arguments must have disjoint storage. A borrow cannot escape the call in its result, a goroutine or a deferred call. This includes [named slice and string receivers](namedreceiver_test.go). Calling a method copies the header and borrows the bytes. Passing a converted string to another call checks whether that call could retain the original storage. A [method summary](methodsummary.go) records when a slice receiver with scalar arguments and results only needs its elements and length. The permission to modify those elements remains separate. The [method tests](method_test.go) cover a view of the original stack array across growth and reject a view of replaceable storage across a later append.

A [selected slice](joinloan.go) can borrow different backing arrays on different paths. For example, both arms of an if statement can bind a local slice, then the caller can pass it to `slices.Reverse`. Every path to a use must bind the header. The [second check](joinloanaudit.go) independently traces possible sources back from each use. The slice can have a default binding and a replacement on one branch. Once a path observes the slice, it cannot rebind it. Capturing the header, growing a possible source or mutating it through a competing reference during the loan fails the check.

For fixed-rate output, `len(src) <= len(dst)/2` can establish the precondition of `hex.Encode(dst, src)`. An equivalent multiplication guard also works when the compiler can exclude overflow. The [length check](extent.go) relies on unchanged slice headers. It rejects a stale comparison after either header changes.

The [index pass](indexname.go) uses Go's reassignment analysis to resolve immutable integer locals to their original constant values. This includes copies and parallel short declarations. A known offset can distinguish two nested array elements or pointer slice entries. Each access still needs a separate bounds proof. Taking the address of the index or changing it in a closure, loop or assignment invalidates this proof.

A guarded call can borrow both sides of a [dynamic cut](slicepartition.go) for writing. For example, the following function gives each argument a disjoint capacity interval.

```go
func split(s []int, i int) {
    if 0 <= i && i <= len(s) {
        update(s[:i:i], s[i:])
    }
}
```

The maximum in the first slice is essential. With `s[:i]`, the callee could reslice to reach the suffix. The same inference works with an immutable midpoint such as `k := len(s)/2`, a saved view, or three intervals delimited by two ordered cuts. A proof of disjointness applies to one immediate call. It requires stable headers and endpoints, tracks all other arguments, and leaves backing allocation lifetimes unchanged.

```go
func sum(p *int) int {
	q := p
	return *p + *q
}

func reset(p *int) {
	q := p
	*q = 0
	*p++ // the borrow through q has ended
}
```

[Lifetime inference](reborrow.go) runs on the typed body before lowering. A [backward traversal](flow.go) from each use stops at the binding. A write through a borrowed pointer requires exclusive access for its live interval. Reads can coexist when every overlapping use through the borrow is a scalar load or a [verified read-only argument](sharedread.go). Distinct fields and constant array indices can have disjoint intervals. A transfer to a channel consumes the owner. A closure or defer can keep a reference beyond its last visible use and needs its own proof.

A local slice view borrows its source. Its capacity determines the overlap check for a call. The compiler looks for a prior append on any path to the view, including loop backedges. If an append could replace a dynamically allocated buffer while the view is live, compilation fails. The initial stack buffer remains valid across growth. [Length and capacity facts](extent.go) cover constant-size allocations, self-appends in the declaring block, constant slice bounds and length guards on either edge of a branch. Unknown bounds keep Go's checks.

A [chain of local views](viewchain_test.go) can mix header copies, ordinary slice expressions and calls that return a checked projection. The checker measures length relative to the preceding header and resolves each borrow's byte interval relative to the original allocation. In this example the last two pointers select elements 2 and 3 of the same array.

```go
func pair(x, y *int) {
	*x = 7
	*y = 42
}

func write() int {
	s := make([]int, 8)
	a := s[1:7:7]
	b := a[1:3:3]
	p := &s[3]
	q := &b[0]
	pair(p, q)
	return s[3]
}
```

Borrowing `&s[2]` in place of `&s[3]` would overlap the second loan. Unknown offsets require exclusive access to the full backing store during a write. A [forward check](frameview.go) reconstructs the original owner from the lowered assignments, then follows growth and release on each path. A view derived after growth can still refer to the first stack array. A guarded release retires all views of the allocation it releases.

A [runtime-sized allocation](sized.go) can use a local integer or parameter when dominating tests establish `0 <= n && n <= m` and a finite upper bound for `m` within the addressable byte limit. For example, after `if n < 0 || n > m || m > 8193 { return }`, a function can allocate `make([]int, n, m)`, `make([]byte, n)` or `make([]uint32, 0, m)`. Only unchanged counts are eligible. The [frame audit](fixedaudit.go) checks both arguments and the element width again. [Traces](sized_linux_amd64_test.go) include release of spare capacity after recovery.

A [returned view](viewresult.go) borrows its backing store and has no separate release. A direct function can return its sole slice argument or a constant projection such as `return s[1:3:3]`. Each caller must establish the required length or capacity. For runtime bounds, the callee has to establish safety on every return.

```go
func window[S ~[]E, E any](s S, lo, hi int) S {
	if 0 <= lo && lo <= hi && hi <= len(s) {
		return s[lo:hi]
	}
	return nil
}
```

This [generic example](genericview_test.go) works for scalar elements. The checker follows the first source parameter past the compiler's hidden type dictionary. The header must be stable, and the callee may only read through that argument. The caller can subsequently write through the result. It may bind the call to a local or return it directly from another verified producer. Passing another parameter as the source of a forwarded result, keeping a view across a possible release, or replacing the original header invalidates the proof. Recursive functions cannot certify one another.

Each runtime projection conservatively borrows the full root with no minimum length. When all returns preserve the start and length, as in `slices.Clip`, the checker retains the known minimum length. It discards any guarantee of spare capacity. The [post-escape audit](fixedaudit.go) reconstructs the caller, callee, dictionary, source and destination or forwarding return. It also verifies the original storage in [functions with mixed allocations](dynamicview_test.go). An optimized build can replace an exact capacity clamp with a full slice expression after these checks. The [code generation test](genericview_test.go) keeps effectful and explicitly non-inlined calls intact.

A [checked split](viewtuple.go) can return one or two borrowed slices and a Boolean. Each slice must be nil, the original input or a bounded projection of the same first slice parameter. The caller uses a short declaration with fresh slice destinations or blanks. The source can be an unchanged parameter, a local buffer, a checked heap allocation or an earlier view. An ordinary or generic helper can forward all results of one checked call in order if it passes its original first slice. Read and write checks account for the entire backing buffer. Two results can overlap through spare capacity even when their lengths cover distinct bytes.

[bytes.Cut, CutLast, CutPrefix and CutSuffix](../../../../bytes/ownership_cut.go) preserve the ordinary nil, length and capacity results. [strings.CutLast](../../../../strings/ownership_cut.go) returns borrowed substrings. The [field parser](testdata/bench/fields/main.go) splits the suffix of a previous split without allocating storage for the fields.

The [byte trim functions](../../../../bytes/ownership_trim.go) use this contract to return mutable subslices without copying. Prefix and suffix mismatches return the original input. Trimming all leading bytes returns nil, while trimming only from the right preserves the capacity of a non-nil slice. [Shared routines](../../../../internal/byteview/trim.go) locate UTF-8 boundaries in string and byte inputs, including malformed sequences.

[Recovery](bounds.go) checks multiple indexed reads, integer divisions, remainders and shifts in a single expression. With a proven recovery path, a guard can protect an assignment, a return or an `if` condition. For simultaneous assignments to names, all right sides must succeed before any store. A failed return leaves named results available to deferred handlers with their previous values. Each operand of `&&` and `||` carries its own guards so a skipped operand cannot cause a panic.

The [slice checks](expressionfault_test.go) compare full-width bounds before narrowing. A two-index slice can extend to capacity with an explicit upper bound. An omitted upper bound uses length. A three-index slice must satisfy `0 <= low <= high <= max <= cap(s)`. A guard may repeat pure integer offsets such as `len(s)-1`. Calls and other effects cannot be repeated. The [release tests](expressionfault_linux_amd64_test.go) trace successful and failed expressions.

[Bounds inference](extent.go) carries length comparisons into both arms of an `if` and past an unconditional exit from one arm at function scope. A string requires a stable header. A fresh, unchanged range index proves access to its original container. A numeric trip count also works for arrays or slices with a proven minimum length. The [tests](bounds_test.go) include shorter views of the same backing array, assignments through nested loops and an index passed by address.

An [indexed pointer store](store.go) can also unwind after a partial assignment. The compiler evaluates all fresh results in order before committing any store. A failure during an acquisition leaves all original destinations intact. A later bounds failure preserves earlier stores, and an already completed receive stays committed. A recovery handler can read both the new value of a local pointer and the original value held by a private array or slice. The old value remains live until the handler finishes.

This lowering requires the final statement immediately after an unconditional recovery handler. An index can be a constant or an unchanged integer local or parameter. For a positional literal, one indexed destination is allowed and its original pointees can be observed only on failure. For a zero array or a fixed, zero-filled slice of up to 64 pointers, the handler can compare constant slots to nil even after several indexed stores. A [guarded read](storeload.go) can observe the latest stored scalar when all sources return fresh pointers and the scalar array fits in 128 bytes. Short-circuit conditions and the two arms of an if statement carry separate facts about non-nil slots. The compiler updates the scalar copy only after the index check succeeds. An unguarded dereference is rejected. Each successful assignment sets one bit. The bits record which elements are non-nil. Each payload keeps its own cleanup slot, including when a later store overwrites the same element. A private receive requires a queued owner, a single receiving case or direct assignment, and no competing user. [Ordering and rejection tests](store_test.go) and [allocation traces](store_linux_amd64_test.go) cover both phases. General dynamic pointer stores remain open.

A local [slice literal](literal_test.go) can initialize a private array with positional or keyed values. Pointer-free elements can include nested arrays and structs. Initializers run in source order and holes have the zero value. Initial capacity equals length. The array must fit on the stack. A self-append that outgrows the initial array uses the same allocation record and exit cleanup as a slice initialized by `make`. A borrowed element cannot outlive that storage.

#### Allocating and borrowing slice elements

```go
dst := make([]uint32, len(src))
for i, v := range src {
	p := &dst[i]
	*p = v + 1
}
slices.Reverse(dst)
```

A constant-size local make beyond the implicit stack limit can allocate directly on the checked heap. The same [frame audit](fixedaudit.go) verifies the allocation, initial bounds and cleanup as for a sized make. A short initial length still owns the full capacity, even at length zero. Appending can invalidate an element borrow on the first growth. An escaping view or an unverifiable cleanup path is rejected. [Trace tests](sized_linux_amd64_test.go) check release in reverse order before recovery.

[Length-based allocation](sized.go) accepts a named string or slice as the source of the count. The destination element must be a supported pointer-free value no wider than the source element and must occupy 1 through 128 bytes. This bounds the byte count by existing storage. A string supplies one byte per element. Both `make([]T, len(src))` and `make([]T, 0, len(src))` have exactly the requested capacity, including a non-nil result at zero. An unchanged source header can supply a range index for the first form. The second needs a separate proof of length before indexing.

A local variable can borrow an element or a view of an adopted slice. Distinct constant indices permit separate mutable borrows. A variable index can overlap the entire slice. [Backward liveness](flow.go) checks conflicting uses at source. After lowering, an [independent traversal](frameview.go) looks for uses reachable from entry, a release or a possible replacement without passing through a new view definition. [Trace tests](clone_linux_amd64_test.go) check mapping sizes and release order across partial iterations and early returns.

[Induction checks](induction.go) recognize forward and reverse unit steps and paired indices moving inward. They require a stable header and exclude captures, indirect writes and other changes to the indices. The compiler rechecks loop progress before walk for worker eligibility. [Tests](induction_test.go) exercise `slices.Reverse`, wrong endpoints, shortened slices and loops that fail to advance.

The [transform workload](testdata/bench/transform/main.go) processes 8,192 groups of 1,024 elements. It allocates a slice, writes through element borrows, reverses the result and checks a weighted sum. Each run used 51 alternating samples per mode pinned to one CPU on Linux/amd64 v1. Peak memory is sampled from the process high-water mark. The first run overlapped two compiler suites. The second followed their completion.

| Run | Mode | Median compiler ms | Median wall ms | p95 wall ms | Median CPU ms | Median peak KiB | Elements/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| [Concurrent tests](testdata/bench/results/linux-amd64-v14-transform-loaded.json) | Ordinary | 15.57 | 24.52 | 29.74 | 20.75 | 6,404 | 342,054,925 |
| Concurrent tests | Ownership | 16.15 | 21.38 | 31.37 | 18.33 | 48 | 392,410,687 |
| [After tests](testdata/bench/results/linux-amd64-v14-transform.json) | Ordinary | 11.49 | 15.57 | 34.89 | 13.87 | 6,488 | 538,755,850 |
| After tests | Ownership | 11.06 | 15.04 | 18.52 | 13.50 | 48 | 557,723,229 |

Median wall time and CPU time fell in both runs. The direction of the change in tail latency and compiler time depended on the run. These samples cannot establish a consistent improvement for those metrics.

#### Searching a slice

```go
i, found := slices.BinarySearch(sorted, target)
```

The [search proof](bisection.go) checks an interval that starts at zero and ends at the length of a stable slice. Under `lo < hi`, the midpoint `int(uint(lo+hi) >> 1)` lies in the half-open interval even when signed addition wraps. Each continuing path must set `lo = mid+1` or `hi = mid`. The result index stays nonnegative, so a final `lo < len(s)` can protect the read at the insertion point. A local copy of the length can supply that bound while both the copy and the header remain unchanged.

This proof does not require a sorted input. Sortedness determines the search result. The [worker check](../gc/compile.go) verifies progress on the final loop before it is lowered. [Tests](bisection_test.go) cover generic helpers, duplicates, empty input, arithmetic variants, mixed declarations, captured indices and backedges that skip the update.

#### Cloning and comparing slices

[bytes.Clone](../../../../bytes/ownership.go) preserves the difference between a nil and a non-nil empty slice. [strings.Clone and strings.Repeat](../../../../strings/ownership.go) return independently owned nonempty results. A nonempty string clone fills a fresh buffer of exactly the requested length. The result can take the entire buffer, including a run of pooled pages. This preserves its independent lifetime without another copy. A repeat count must be provably nonnegative and the byte length times the count must fit in an int. The [checker](rangecontract.go) records the two argument positions, tracks them through direct wrappers and verifies them at the lowered call. A literal supplies its exact length. For an unknown length the checker uses the maximum size of a checked allocation. It can reject valid calls with an insufficiently bounded count.

A local declaration can copy a slice with `b := append([]byte(nil), a...)`, `b := append([]byte{}, a...)` or `b := slices.Clone(a)`. The first form gives nil for empty input. The second gives a non-nil empty slice. The third preserves the distinction. The input and output can subsequently change independently. Elements may be integers, booleans or pointer-free records and arrays occupying 1 through 128 bytes. Cloning pointer elements would require a separate decision about ownership of each referent.

The [compiler](clone.go) checks the body of a clone helper, including any nil guard. A fresh result borrows its input just for the call. The summary must match the signature and certify a read-only parameter. The caller acquires the full capacity of a nonempty result and releases it through the same record used for later growth. [Verifier tests](fixedaudit_test.go) vary the guard, base, width and capacity. [Mapping traces](clone_linux_amd64_test.go) check releases after a loop restart and an early return.

A [growing slice](../../../../runtime/ownership_linux_amd64.go) exposes only whole elements. The runtime records the entire reserved byte range separately for release. A returned clone carries only a slice header, so it allocates exactly the reported capacity in whole elements. For example, a clone of 21,844 three-byte elements fits a 65,536-byte size class. It reports capacity 21,845 and the caller releases 65,535 bytes. [Tests](aggappend_test.go) compare capacity changes against ordinary Go under matching optimization flags. They also exercise self-append, partially overlapping sources, and a last element read during reallocation.

A comparison can establish that one stable slice is at least as long as another. A range index for the shorter slice then applies to both. [Equality lowering](sliceequal.go) preserves the length check and uses Go's memory comparison only for a complete integer or Boolean equality loop with no other effects. [Tests](clone_test.go) check nil and empty inputs, different element widths, early exits and counters in the loop body.

The [clone workload](testdata/bench/clone/main.go) clones 4,096 bytes, checks equality, changes the first byte and checks inequality, 4,096 times. The table counts source bytes cloned per second. Measurements include process startup, with 51 alternating runs per mode pinned to one CPU on Linux/amd64 v1. Compilation time covers the main package with dependency archives already built.

| Workload | Mode | Median compiler ms | Median wall ms | p95 wall ms | Median CPU ms | Median peak KiB | Bytes/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| [Clone](testdata/bench/results/linux-amd64-v14-clone.json) | Ordinary | 13.31 | 11.01 | 19.59 | 9.47 | 6,444 | 1,523,434,272 |
| Clone | Ownership | 12.03 | 1.46 | 1.66 | 0.74 | 52 | 11,484,125,270 |

The comparison loop accounts for much of the difference. Before bulk equality lowering, a separate run measured 11.42 ms checked and 10.36 ms ordinary. These timings cannot isolate the cost of reclamation or predict results for other workloads.

#### Bulk operations on slices

A [bulk operation](slice.go) borrows its operands for the operation. Go permits overlapping ranges inside a single `copy`. A function writing through its destination must still obtain an exclusive borrow from its caller. The [write summary](effects.go) crosses package boundaries. An immutable string can supply bytes to `copy` or `append`. [Release checks](fixedaudit.go) enforce reverse acquisition order when a function holds both an owned string and a slice returned by a factory.

When `append(s, src...)` reuses capacity, [the runtime](../../../../runtime/ownership_linux_amd64.go) uses Go's overlap-safe memory move. If growth would invalidate the source, it retains the old allocation until the copy finishes. This can temporarily require both allocations. The source can include elements beyond `len(s)`. [Tests](slice_test.go) cover all 196 combinations of length and source interval in a six-byte buffer. [Mapping traces](worker_slice_linux_amd64_test.go) check the lifetime of both allocations when main returns with a worker suspended.

[Length checks](extent.go) follow each comparison required by a true conjunction or a false disjunction. A range index can prove access when the slice is shortened after the loop. Shortening it inside the loop invalidates that inference. [Fuzzing](extent_test.go) compares inferred lower bounds against independently evaluated conditions.

The [bulk benchmark](testdata/bench/bulk/main.go) copies and clears 512 MiB in total using 8 KiB buffers. The [spread benchmark](testdata/bench/spread/main.go) appends 16 MiB in total, including a self-append in each iteration. The table reports 51 alternating process samples per mode, pinned to one CPU on a Linux/amd64 v1 build. Time includes startup. Throughput counts bytes appended or copied and cleared.

| Workload | Mode | Median compiler ms | Median wall ms | p95 wall ms | Median CPU ms | Median peak KiB | Bytes/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| [Bulk](testdata/bench/results/linux-amd64-v14-bulk.json) | Ordinary | 10.62 | 7.95 | 9.83 | 6.84 | 1,680 | 67,508,769,057 |
| Bulk | Ownership | 10.19 | 6.19 | 7.11 | 5.30 | 52 | 86,679,727,043 |
| [Spread](testdata/bench/results/linux-amd64-v14-spread.json) | Ordinary | 12.60 | 14.79 | 22.24 | 13.04 | 6,612 | 1,134,190,513 |
| Spread | Ownership | 12.02 | 12.61 | 20.89 | 11.22 | 176 | 1,330,363,439 |

The first checked bulk run took 9.19 ms at the median. [Startup](../../../../runtime/ownership_g0_amd64.h) now detects ERMS and checks AVX and OS vector state before enabling accelerated moves. [Tests](cpu_linux_amd64_test.go) simulate missing OSXSAVE and missing YMM support. Results depend on the processor and memory hierarchy. Reproduce each run with the benchmark command below using `bulk` or `spread`.

#### Borrowing and slice growth measurements

[Borrowflow](testdata/bench/borrowflow/main.go) replaces an owner one million times. Each step borrows separate fields of a record and checks a static string. [Append](testdata/bench/append/main.go) grows 512 slices to 4,096 elements each and verifies their sums. Results below are medians of 101 alternating samples per mode, except for the 95th percentile of process time.

| Workload | Mode | Compile ms | Elapsed ms | P95 ms | CPU ms | Peak RSS KiB | Operations/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| [Borrowflow](testdata/bench/results/linux-amd64-v6-borrowflow.json) | Ordinary | 12.06 | 18.23 | 31.85 | 16.11 | 6,480 | 54,849,544 |
| Borrowflow | Ownership | 11.73 | 11.27 | 16.70 | 10.02 | 24 | 88,725,508 |
| [Append](testdata/bench/results/linux-amd64-v6-append.json) | Ordinary | 11.29 | 9.65 | 13.43 | 8.19 | 6,632 | 217,232,599 |
| Append | Ownership | 11.48 | 10.63 | 13.63 | 9.14 | 72 | 197,225,686 |

At `8f926c51` the checked build took less CPU time for owner replacement and more for slice growth. The harness measures compilation separately from linking. Process measurements include startup and sample Linux VmHWM, which can miss short peaks. The smaller runtime affects both time and memory. These results do not predict performance on other workloads. Run from this directory with an available CPU in place of CPU 4.

```sh
for workload in borrowflow append; do
    GOAMD64=v1 CGO_ENABLED=0 GOMAXPROCS=1 GOFLAGS=-buildvcs=false \
        taskset -c 4 python3 testdata/bench/measure.py /path/to/bin/go --workload "$workload" --samples 101
done
```

#### Reusing adjacent pool pages

A runtime-sized make above 8 KiB and up to 64 KiB can claim two through eight consecutive pages from the existing 512 KiB pool. A single atomic update reserves the run. The first marker records the exact requested size and each interior marker prevents a partial release. A slice crossing the page boundary during growth can reserve eight pages. In either case the runtime clears the entire run before handing it to the caller. The program sees only the requested or rounded Go capacity. Only a private mapping can be resized by the kernel.

The [pool tests](../../../../runtime/ownership_linux_amd64_test.go) check every placement of a two- through eight-page run, malformed releases, cross-worker reuse and contention with single pages. The [pressure test](sized_linux_amd64_test.go) holds 34 two-page spans live. On both invocations the first 32 fit in the pool and the last two require private mappings with matching unmaps.

| Workload | Mode | Compile ms | Elapsed ms | P95 ms | CPU ms | Peak RSS KiB | Operations/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| [Append](testdata/bench/results/linux-amd64-span-append.json) | Ordinary | 9.92 | 9.59 | 12.68 | 8.24 | 6,612 | 218,667,400 |
| Append | Ownership | 10.03 | 3.25 | 3.99 | 2.37 | 108 | 645,077,466 |
| [Worker append](testdata/bench/results/linux-amd64-span-workerappend.json) | Ordinary | 11.42 | 31.97 | 47.83 | 29.27 | 5,920 | 6,256,577 |
| Worker append | Ownership | 11.75 | 12.97 | 15.86 | 11.61 | 916 | 15,417,483 |

The same harness ran 101 samples of `append` and 51 of `workerappend`. The latter exchanges 100,000 values and their accumulated lengths through a channel. The append workload needed no mappings after this change. Its sampled peak rose from 72 to 108 KiB, and both checked workloads took slightly longer to compile than their ordinary counterparts in this run. [Pool tests](../../../../runtime/ownership_linux_amd64_test.go) · [Mapping and failure tests](slice_linux_test.go)

### Independent ownership of local fields and entries

```go
type node struct {
	next *node
	data *int
}

func read() int {
	root := new(node)
	root.next = new(node)
	root.next.data = new(int)
	*root.next.data = 42
	return *root.next.data
}
```

A [whole value move](recordvalue_test.go) transfers the remaining ownership of a local struct or array. For example, `v := rows[2]` leaves the other rows accessible. An uninitialized path and a path that was moved out cannot supply an owner. An omitted scalar in a fresh record still has its Go zero value. [Simultaneous moves](recordassign.go) may also displace owners. The compiler resolves all source and destination paths before changing any links. For example, `old, p, p.next = p, q, r` assigns `r` to the outgoing parent now held in `old`. The child previously at that location is retired after the stores. [Trace tests](aggregate_linux_amd64_test.go) cover both saving and discarding the parent. A synthetic retirement alone does not force a local allocation onto the heap.

The checker rejects repeated sources or targets, a source overlapping a second source inside it, and any final cycle. It also rejects moving an inline record and storing into a field of that record in the same assignment. A [generic record](recordassign_test.go) initialized by `new(R[T])` can use the same move paths when the hidden type lookup is an in-bounds, side-effect-free load from the function's own dictionary. The compiler rejects relocation if an address could expose the difference between the original and destination slots.

The [index analysis](indexname.go) can bound a fixed-array access through an immutable local such as `i := (v & 255) >> 1`. The mask clears the sign bit and the shift leaves a maximum of 127. The original expression is evaluated once.

When a local record's identity is never observed, [field promotion](aggregate.go) represents each accessed field or constant array index with a separate local. The compiler follows allocations in the source and keeps a sparse table of paths. It never recursively expands a type or allocates a compiler table proportional to the array length. A pointer to another record needs a dominating allocation. Moving the pointer to a subtree preserves its existing leaf slots, outstanding borrows and drop order. An unconditional assignment within the record's declaring block can move it to a new local, a previously moved local or an empty field or constant array position. A moved path needs a fresh initialization before use. The compiler checks literal operands before publishing the replacement. Whole-record aliases, cycles, variable array indices and slicing an array of owners remain unsupported.

When an assignment [replaces a live subtree](aggregate_linux_amd64_test.go), the old fields remain available while the right side runs. A failure during construction unwinds the partial replacement and the original tree. For a move such as `root = root.next`, the compiler detaches the child before walking the old parent. The [drop plan](ownerslot.go) visits the remaining leaves in reverse declaration order and distinguishes transferred owners, guarded releases, growing buffers, fixed factory results and ordinary stack slots. The [post-escape check](fixedaudit.go) validates the early release of a result even when another result allocated later stays live.

```go
p := &node{left: &node{value: 1}}
q := p.left
p.left = &node{value: 2}
p.right = q
```

[Local records](recordscope_test.go) can belong to an arm, a loop body or the initializer of an `if`, `switch` or `for`. The compiler splits inner scopes first. This keeps moves of a whole subtree within its own scope and leaves accesses to an enclosing record visible for checking. An initializer lives through the whole statement. A record built inside a loop body starts fresh on each iteration. A later field initializer can panic after earlier fields acquired storage. The [ledger](discard_linux_amd64_test.go) checks that only the acquired fields are released on that path.

A [private constructor](recordfields.go) can also copy scalar parameters into fields alongside a fixed slice allocation. Calls must initialize a local declaration, and arguments must allow copying without repeating side effects. [Tests](recordfields_test.go) cover direct uses and rejected references. A [channel transfer](packet.go) stores the initial backing array inside the record. The recipient borrows that array and owns any replacement it allocates through append. [Record transfer](testdata/bench/recordsend/main.go) exercises both forms of storage.

A [slice field](recordslice_test.go) can start nil, receive a literal or acquire backing storage from a checked factory. Moving a subtree preserves the field's growth and release obligations. A promoted slice field keeps the source growth policy. Enabling a local append buffer could change the observed capacity after growth from length zero. [Differential tests](recordfactory_test.go) compare length, capacity and contents for 23 starting states. A local or imported [record factory](recordfactory.go) can return `&T{Data: make([]byte, 2, 4)}` with all other fields at their zero values. The checked call returns the owned slice. The caller reconstructs the remaining fields and checks them like a local literal. A direct field read can consume the initialized slice alone. A discard runs the call and ends its ownership at the statement. Function values and observations of record identity remain unsupported. The [release tests](recordslice_linux_amd64_test.go) verify that a borrowing call retains storage while constant-index operations can use scalar slots alone.

[Tests](aggregate_test.go) exercise nested moves in generic records with integer type parameters, including calls across packages. A type parameter instantiated with an arbitrary pointer cannot supply a concrete field layout. [Release traces](aggregate_linux_amd64_test.go) check normal and exceptional exits after a move and a second allocation at the same path.

```go
func choose(b bool) *int {
	var slots [8]*int
	if b {
		slots[3] = new(int)
		*slots[3] = 1
	} else {
		slots[3] = new(int)
		*slots[3] = 2
	}
	return slots[3]
}
```

A function-scope declaration such as `var p *int` can reserve a cleanup slot before the first assignment. The same rule applies to a pointer leaf in a local struct or array. The [branch](stmt.go) and [switch](switch.go) checks permit a later read only if every continuing path has a live owner. An absent branch can return early. A loop can run zero times, so the compiler rejects a first store from inside a loop.

A maybe-initialized slot uses its zero pointer as a drop flag. A move out of such a slot on one branch clears the source on that path. [Replacement](replace.go) evaluates every operand before storing and conditionally frees any displaced allocation. A [separate check](replaceaudit.go) verifies the guard, the displaced generation, and release order. [Trace tests](aggregate_linux_amd64_test.go) cover cancellation before and after the first store, a failed assignment with repeated destinations, and recovery after the first, middle or last call in a keyed composite literal. Initializers run in source order, so the order of completed acquisitions can differ from the array index order.

The [fixed-key representation](ownermap.go) uses one slot per known entry. This applies to a fresh local map with constant integer, Boolean or string keys, no nonzero size hint and unconditional insertions, replacements and removals in the function body. An insertion transfers the pointer. A lookup borrows it for a direct operation. Reading an absent key, copying out the pointer and capturing the map are rejected. The right side of a replacement can observe the old entry and map length. Deletion ends the entry's lifetime, and clear releases all remaining entries. [Trace tests](flow_linux_amd64_test.go) check the release order using mappings large enough to bypass the allocator pools.

### Floating-point values

The compiler uses native Go operations for `float32` and `float64`, including named types and checked generic instantiations. The [comparison tests](float_test.go) cover signed zero, infinities and NaNs in both scalar expressions and `slices.Equal`. The compiler reserves the [byte comparison](sliceequal.go) for integer and Boolean elements. Equal floating-point values can have different representations, and a NaN compares unequal even to itself.

Shared channels and maps with integer or string keys use [word storage](word.go). The compiler encodes and decodes floating-point payloads with exact bit copies. A compound update reads the typed value before arithmetic. Map keys remain restricted to integers, booleans and immutable strings. The linker checks that the bit conversion and floating-point equality functions have no outgoing references. Reproduce the independent conversion check from `src/runtime`.

```sh
../../bin/go test -tags=goownership -run '^$' -fuzz '^FuzzOwnershipFloatWords$' -fuzztime=40s -parallel=2 .
```

### Slices of owned pointers

A [dense literal](pointerbatch.go) such as `[]*int{1: cell(3), 0: cell(4)}` evaluates the calls in source order. Only after both succeed does it commit the owners in index order. In a multi-element append, the compiler keeps the original batch intact to preserve Go's capacity decisions. [Traces](pointerslice_linux_amd64_test.go) check the order of releases on success, rollback and worker cancellation.

An [indexed swap](pointerswap.go) such as `s[0], s[len(s)-1] = s[len(s)-1], s[0]` needs exclusive access to both initialized slots. Only a constant index or a fixed distance from the end can match. The [independent check](pointersliceaudit.go) follows the minimum initialized length across branches, growth and truncation. A swap does not release either object.

A [private pointer slice](pointerslice.go) can start empty or with one owner per element. Empty forms include a zero declaration, nil and a constant-capacity make with length zero that fits on the stack. Each initialized slot owns a non-nil pointer to a positive-size, pointer-free object. Append a local owner, a channel result bound to a local, a call to a checked factory, `new(T)` or the address of a small record or array literal.

```go
list := make([]*point, 0, 16)
list = append(list, &point{x: 1})
first := list[0]
list = append(list, &point{x: 2})
list[0] = &point{x: first.x + 1}
list = list[:1]
```

An indexed borrow such as `first` follows the object through array growth. Distinct constant indices denote disjoint objects. Dynamic indices may overlap any entry. The [control-flow analysis](flow.go) separates evaluation of the index and right side of a single assignment from the final store. The last read of `first` can supply its own replacement. A subsequent use, even on one branch or a later loop iteration, would prevent the replacement. This separation takes inspiration from [rustc's two-phase borrows](https://rustc-dev-guide.rust-lang.org/borrow_check/two_phase_borrows.html) and follows [Go's assignment order](https://go.dev/ref/spec#Assignments).

For an incoming heap owner, the runtime installs the new pointer before releasing the old one. A failing factory leaves the original element intact for cleanup. When the source is an unaliased stack allocation, `new(T)` or a literal, a scalar or pointer-free aggregate up to 128 bytes can reuse the existing object. This requires that its identity cannot be observed. Literal fields are evaluated in order and saved before the first write. A range value borrows its element for the iteration. An outstanding range value or deferred element borrow prevents replacement. A deferred element can survive array growth when the list lives until function exit.

An adjacent load and truncation [move the last pointer](pointertake.go) from a private slice to a new local. A loop guard can supply the proof of nonempty length.

```go
for len(list) > 0 {
    last := len(list) - 1
    p := list[last]
    list = list[:last]
    consume(p)
}
```

The index can also be written as `len(list)-1` in both expressions. If it is a local, its declaration must immediately precede the load. The [runtime](../../../../runtime/ownership_linux_amd64.go) clears the slot and returns its value. The [verifier](pointersliceaudit.go) checks that the next statement shortens the same header, that there is no other way to enter the pair midway and that the index is initialized on every incoming edge. A live element loan prevents the move. The new owner may be inserted again, sent to a checked channel or released on scope exit.

A [prefix assignment](pointerslice.go) keeps the original base and capacity. The compiler must prove that the new length is at most the number of initialized elements, even though Go permits reslicing a slice up to capacity. `list = list[:0]` releases all elements in reverse order and keeps the backing array for reuse. A nonempty slice can also drop a suffix with `list = list[:len(list)-1]` when a preceding check or append proves the length. Shortening is disallowed across outstanding element loans or while ranging over the slice. Header copies, clearing slots, addresses of slots and arbitrary reslicing remain unsupported.

The [lowering audit](pointersliceaudit.go) checks source slots, temporary allocations, factory guards, backing records and the clears after transfers. A second traversal follows initialized lengths through joins and loop conditions. It checks the split between a released suffix and the retained prefix independently of the source bounds analysis. [Model tests](pointersliceaudit_test.go) compare this analysis with the exact set of lengths reachable on small graphs. [Native traces](pointerslice_linux_amd64_test.go) cover partial initialization on panic, early returns, cancellation, loop exits, truncation, reuse and overflow mappings. [Capacity tests](pointerslice_test.go) compare growth with ordinary Go. Moving the pointer array retires only the old array. Exiting the scope releases each remaining element in reverse order and then the backing array.

The [runtime model test](../../../../runtime/ownership_linux_amd64_test.go) checks address uniqueness, zeroing and contents after replacing elements in overflow pages. To vary the allocation and replacement order, run the following from `src/runtime` with the branch toolchain.

```sh
../../bin/go test -tags=goownership -run '^$' -fuzz '^FuzzOwnershipPointerSlots$' -fuzztime=40s -parallel=2 .
```

#### Reusing an owned element

The [replacement workload](testdata/bench/pointerreplace/main.go) updates 8,192 entries 128 times. Each update consumes a fresh local pointer. Reusing the destination removes one allocation and release per update. The [fill and clear workload](testdata/bench/pointercycle/main.go) appends 4,096 records, reads each old record to construct a replacement, sums the fields and releases every record. It repeats this cycle 128 times. An operation is one replacement in the first workload and one record processed in the second.

Each comparison used 51 alternating samples on CPU 4 with GOMAXPROCS=1. The first run preceded a refactor of the flow analysis. The repeat used rebuilt toolchains. The checked comparison uses [37fae052](https://github.com/yaseralnajjar/go/commit/37fae052) as its baseline. Timings include process startup. CPU percentage divides total CPU time by total elapsed time. The harness samples the Linux RSS high-water mark, which can undercount short runs. The longer replacement run makes sampling more reliable than the default eight passes.

| Workload | Mode | Compile ms | Elapsed ms | p95 ms | CPU ms | CPU % | Peak KiB | Operations/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [Replacement, first](testdata/bench/results/linux-amd64-v20-pointerreplace-first.json) | Ordinary | 12.08 | 13.93 | 16.58 | 12.20 | 86.8 | 6,244 | 75,255,729 |
| Replacement, first | Ownership | 11.56 | 2.11 | 2.65 | 1.28 | 63.3 | 628 | 497,811,876 |
| [Replacement, repeat](testdata/bench/results/linux-amd64-v20-pointerreplace-repeat.json) | Ordinary | 11.96 | 15.46 | 18.58 | 13.40 | 82.6 | 6,204 | 67,823,873 |
| Replacement, repeat | Ownership | 11.68 | 2.09 | 2.73 | 1.39 | 67.2 | 628 | 501,563,656 |
| [Checked comparison, first](testdata/bench/results/linux-amd64-v20-pointerreplacepaired-first.json) | 37fae052 | 11.27 | 50.72 | 68.36 | 45.67 | 88.9 | 692 | 20,675,606 |
| Checked comparison, first | Ownership | 11.91 | 2.09 | 2.37 | 1.30 | 64.6 | 628 | 500,829,399 |
| [Checked comparison, repeat](testdata/bench/results/linux-amd64-v20-pointerreplacepaired-repeat.json) | 37fae052 | 13.80 | 53.61 | 62.27 | 47.88 | 87.6 | 692 | 19,559,650 |
| Checked comparison, repeat | Ownership | 11.98 | 2.10 | 2.95 | 1.38 | 65.0 | 628 | 498,217,758 |
| [Fill and clear, first](testdata/bench/results/linux-amd64-v20-pointercycle-first.json) | Ordinary | 11.83 | 20.83 | 24.14 | 18.68 | 89.8 | 6,616 | 25,168,905 |
| Fill and clear, first | Ownership | 11.57 | 20.76 | 34.35 | 18.78 | 84.3 | 388 | 25,250,606 |
| [Fill and clear, repeat](testdata/bench/results/linux-amd64-v20-pointercycle-repeat.json) | Ordinary | 12.46 | 24.01 | 32.28 | 21.19 | 84.7 | 6,548 | 21,837,492 |
| Fill and clear, repeat | Ownership | 12.08 | 23.89 | 27.26 | 21.24 | 86.5 | 388 | 21,949,773 |

On this host, replacement took about 2.1 ms in both checked runs with reuse. Fill and clear had similar medians in the two modes. Its p95 changed direction between the two trials, so these runs do not establish a tail-latency benefit. To repeat the measurements, run these commands from this directory. For the checked comparison, add `--baseline-ownership-go /path/to/37fae052/bin/go` to the first command.

```sh
GOMAXPROCS=1 GOAMD64=v1 GOFLAGS=-buildvcs=false taskset -c 4 python3 testdata/bench/measure.py /path/to/go/bin/go --workload pointerreplace --pointer-rounds 128 --samples 51
GOMAXPROCS=1 GOAMD64=v1 GOFLAGS=-buildvcs=false taskset -c 4 python3 testdata/bench/measure.py /path/to/go/bin/go --workload pointercycle --samples 51
```

#### Object and scheduler measurements on v20

Each row summarizes 51 samples. The harness alternates modes, compiles the workload package against prebuilt dependencies and verifies the program result. Execution includes process startup. The first four workloads used CPU 4 and GOMAXPROCS=1. The parallel runs used CPUs 1 through 4 and GOMAXPROCS=4. CPU utilization sums CPU time over all samples and divides by elapsed time. It can exceed 100% on more than one CPU. The latency column marked p95 is the 95th percentile. All other timings and peak RSS are medians.

| Workload | Mode | Compile ms | Elapsed ms | p95 ms | CPU ms | CPU % | Peak KiB | Operations/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [List construction](testdata/bench/results/linux-amd64-v20-pointerlist.json) | Ordinary | 10.06 | 3.33 | 4.16 | 2.46 | 74.2 | 4,188 | 19,674,212 |
| List construction | Ownership | 10.18 | 3.89 | 4.10 | 2.89 | 78.7 | 612 | 16,830,401 |
| [Element replacement](testdata/bench/results/linux-amd64-v20-pointerreplace.json) | Ordinary | 13.07 | 2.77 | 4.13 | 1.79 | 67.6 | 2,312 | 23,623,600 |
| Element replacement | Ownership | 12.27 | 4.72 | 6.86 | 3.67 | 76.8 | 688 | 13,898,689 |
| [Subtree transfer](testdata/bench/results/linux-amd64-v20-subtree.json) | Ordinary | 13.65 | 28.18 | 44.04 | 24.47 | 83.1 | 6,496 | 35,490,750 |
| Subtree transfer | Ownership | 12.44 | 2.80 | 5.63 | 1.76 | 70.0 | 20 | 357,360,975 |
| [Floating-point updates](testdata/bench/results/linux-amd64-v20-floatmap.json) | Ordinary | 10.74 | 12.29 | 21.11 | 10.68 | 84.6 | 1,700 | 85,342,828 |
| Floating-point updates | Ownership | 10.65 | 11.76 | 16.80 | 10.33 | 85.7 | 68 | 89,182,075 |
| [Four workers](testdata/bench/results/linux-amd64-v20-parallel4.json) | Ordinary | 7.56 | 20.75 | 30.20 | 55.66 | 252.8 | 1,824 | 3,083,699,358 |
| Four workers | Ownership | 7.47 | 9.91 | 12.71 | 24.28 | 242.2 | 112 | 6,455,683,497 |
| [Scheduler comparison](testdata/bench/results/linux-amd64-v20-parallel4paired.json) | Two threads | 8.68 | 11.72 | 15.97 | 18.61 | 154.6 | 92 | 5,458,884,962 |
| Scheduler comparison | Four threads | 7.40 | 10.01 | 10.65 | 24.11 | 242.5 | 112 | 6,393,076,933 |

The [list](testdata/bench/pointerlist/main.go) and [replacement](testdata/bench/pointerreplace/main.go) cases both used less resident memory and took longer in ownership mode. The latter replaces 8,192 elements eight times. [Subtree transfer](testdata/bench/subtree/main.go) detaches and reattaches a generic node one million times. Its leaf slots stay local. The [map](testdata/bench/floatmap/main.go) case performs 1,048,576 quarter-unit updates across 256 keys. A small change on this workload is insufficient to establish a general speedup.

The [parallel case](testdata/bench/parallel4/main.go) sums 16 million integers per worker. The last two rows compare two checked builds with the same compiler and different schedulers. Increasing the maximum simultaneous computations from two to four reduced median elapsed time from 11.72 to 10.01 ms and raised CPU utilization and median peak RSS. These measurements apply to this host, workload and scheduling policy.

Reproduce each ordinary comparison with `testdata/bench/measure.py` using the workload directory name. For example, run the following from this directory with an absolute path to the branch toolchain. To compare schedulers, add `--baseline-ownership-go` with a second toolchain built from the same source except for the scheduler files. Restore `src/runtime/ownership_handoff_linux_amd64.go` and both `ownership_parallel_linux_amd64` files from `43e26d95` in that separate copy.

```sh
GOMAXPROCS=4 GOAMD64=v1 GOFLAGS=-buildvcs=false taskset -c 1-4 python3 testdata/bench/measure.py /path/to/go/bin/go --workload parallel4 --samples 51
```

#### Pointer list measurements

The [benchmark](testdata/bench/pointerlist/main.go) builds eight lists of 8,192 points, checks their sums and releases them. Each sample includes process startup. The first three runs overlapped compiler tests, with differing contention. Compare each ownership result to the ordinary run on its own row pair. The last two runs used the same pinned CPU after the tests finished. Each mode ran 51 times per configuration. Reproduce with `--workload pointerlist --samples 51`.

| Allocation policy | Mode | Compile ms | Wall ms | p95 ms | CPU ms | Peak KiB | Objects/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| [Private mappings under load](testdata/bench/results/linux-amd64-v18-pointerlist-before.json) | Ordinary | 12.41 | 3.86 | 24.17 | 2.66 | 4,212 | 16,965,690 |
| [Private mappings under load](testdata/bench/results/linux-amd64-v18-pointerlist-before.json) | Ownership | 14.21 | 230.53 | 393.55 | 191.03 | 28,844 | 284,284 |
| [One page under load](testdata/bench/results/linux-amd64-v18-pointerlist-after.json) | Ordinary | 34.78 | 6.85 | 33.53 | 3.51 | 4,056 | 9,569,297 |
| [One page under load](testdata/bench/results/linux-amd64-v18-pointerlist-after.json) | Ownership | 32.76 | 15.17 | 43.07 | 7.03 | 584 | 4,319,234 |
| [Grouped pages under load](testdata/bench/results/linux-amd64-v18-pointerlist-batched.json) | Ordinary | 29.81 | 7.95 | 43.72 | 3.86 | 4,248 | 8,247,154 |
| [Grouped pages under load](testdata/bench/results/linux-amd64-v18-pointerlist-batched.json) | Ownership | 32.10 | 10.29 | 37.23 | 4.42 | 612 | 6,370,430 |
| [One page](testdata/bench/results/linux-amd64-v18-pointerlist-singleidle.json) | Ordinary | 10.58 | 3.29 | 4.08 | 2.40 | 4,056 | 19,944,090 |
| [One page](testdata/bench/results/linux-amd64-v18-pointerlist-singleidle.json) | Ownership | 10.74 | 5.13 | 6.30 | 4.14 | 584 | 12,774,874 |
| [Grouped pages](testdata/bench/results/linux-amd64-v18-pointerlist-groupidle.json) | Ordinary | 11.04 | 3.33 | 5.37 | 2.54 | 4,232 | 19,693,148 |
| [Grouped pages](testdata/bench/results/linux-amd64-v18-pointerlist-groupidle.json) | Ownership | 11.02 | 3.95 | 6.25 | 3.02 | 608 | 16,612,240 |

Grouped pages reduced allocation overhead and peak memory in this test. On the idle runs ordinary Go still finished faster. Larger groups can retain unused space for longer when the elements have widely different lifetimes.

### Truncating slices and owning a chain

For a live local slice owner, `s = s[:0]`, `s = s[:k]` for a constant within the proved length, and `s = s[:len(s)-k]` for a proved positive constant preserve the allocation base and capacity. The original release record remains responsible for the allocation. A subsequent append can reuse the space. Moving the base, reducing capacity or slicing past the known length requires a different proof.

[Length analysis](extent.go) takes loop backedges and early exits into account. In particular a range snapshots the original length. Its index alone cannot prove an access safe on a shortened slice. [Tests](prefix_test.go) cover stale facts, narrow conversions, nested loops, conditional reslicing and subsequent growth.

A [private chain](chain.go) can use the same representation. Its node type has one recursive link. A pointer-free payload can contain scalars, structs and arrays up to 128 bytes including alignment. A node can instead hold a single owned pointer to a pointer-free value. A zero-initialized local head may take a fresh node linked to its previous value, move to the next node or be reset to nil. A guard such as `head != nil` establishes access to the top element. The compiler excludes observable node identity, interior pointers, captures and other link stores.

A function can start with a [nested list literal](chain_test.go) such as `head := &node{new(3), &node{new(2), nil}}`. The link may be omitted at the tail. The compiler collects plain fields in one parallel assignment, leaving evaluation order to Go's normal ordering pass. It appends completed nodes from the tail, so the last slot contains the head. Each initialized pointer has its own binding until its node takes ownership. If an initializer panics, cleanup releases the completed suffix and each outstanding binding. The [allocation tests](ledger_linux_amd64_test.go) check failure on both sides of a link.

The initializer must create the whole list. Sharing an existing tail, making a cycle, or combining address-of composite literals with other pointer constructors in one initializer is unsupported. ### Resident memory during repeated work

The [sustained benchmark](testdata/bench/steady.py) measures [replacement](testdata/bench/steady/replace.go) in batches of one million operations, [map churn](testdata/bench/steady/churn.go) in batches of 131,072 operations at two working set sizes and [task groups](testdata/bench/steady/workers.go) in batches of 8,192 jobs at two group widths. Each case uses 12 fresh processes per mode and measurement, four warm-up batches and 24 measured batches. Both ordinary builds must match the stock binaries byte for byte. One and four CPUs refer to the process affinity mask and GOMAXPROCS.

Throughput uses the median time for 24 batches. Latency percentiles pool 288 checkpoint intervals and include pipe and scheduling overhead. CPU time covers the entire child process, including startup and warm-up operations. A separate run blocks the child at each checkpoint while the parent reads Linux `smaps_rollup`. RSS is the median of per-process medians. It includes stacks and retained pages. It can miss peaks within a batch.

For each process, fit a line to the 24 resident sizes and report the fitted change over all 23 intervals. The upper limit uses a one-sided 95% sign bound on the median of 12 fitted changes, assuming independent runs. The preselected budget is one 4 KiB page over the measured window. The bound applies to each case separately. A short flat window cannot establish that memory stays bounded indefinitely. The allocation ledger independently checks logical lifetimes.

| Case | CPUs | Mode | Operations/s | CPU ns/op | Batch p50 ms | p95 ms | p99 ms | RSS KiB | Change KiB | Upper KiB | Budget |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| [replace-1](testdata/bench/results/linux-amd64-v61-steady-1.json) | 1 | ordinary | 92,080,400 | 11.06 | 10.566 | 15.033 | 22.760 | 6,326.0 | 8.92 | 263.80 | over |
| [replace-1](testdata/bench/results/linux-amd64-v61-steady-1.json) | 1 | stock | 91,161,302 | 10.98 | 10.519 | 15.802 | 32.296 | 6,354.0 | 0.92 | 17.56 | over |
| [replace-1](testdata/bench/results/linux-amd64-v61-steady-1.json) | 1 | ownership | 112,556,387 | 8.89 | 8.961 | 16.756 | 32.478 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v61-steady-1.json) | 1 | ordinary | 41,756,659 | 24.41 | 3.060 | 3.547 | 5.058 | 1,656.0 | 0.00 | 5.60 | over |
| [churn-256](testdata/bench/results/linux-amd64-v61-steady-1.json) | 1 | stock | 41,868,747 | 24.29 | 3.102 | 3.606 | 6.196 | 1,656.0 | 0.00 | 9.52 | over |
| [churn-256](testdata/bench/results/linux-amd64-v61-steady-1.json) | 1 | ownership | 66,318,587 | 15.17 | 1.967 | 2.393 | 2.820 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v61-steady-1.json) | 1 | ordinary | 30,669,433 | 32.91 | 4.102 | 5.356 | 9.587 | 1,942.0 | 1.76 | 4.76 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v61-steady-1.json) | 1 | stock | 30,505,233 | 33.49 | 4.067 | 6.230 | 20.117 | 1,939.0 | 0.00 | 4.76 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v61-steady-1.json) | 1 | ownership | 33,747,154 | 30.15 | 3.735 | 5.465 | 7.578 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v61-steady-1.json) | 1 | ordinary | 4,691,304 | 218.26 | 1.626 | 2.439 | 3.386 | 6,206.0 | 1413.34 | 1533.32 | over |
| [workers-8](testdata/bench/results/linux-amd64-v61-steady-1.json) | 1 | stock | 4,760,909 | 214.59 | 1.629 | 2.560 | 6.008 | 6,196.0 | 1561.62 | 1881.64 | over |
| [workers-8](testdata/bench/results/linux-amd64-v61-steady-1.json) | 1 | ownership | 3,512,325 | 283.52 | 2.177 | 3.792 | 5.404 | 128.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v61-steady-1.json) | 1 | ordinary | 5,357,690 | 198.77 | 1.444 | 2.166 | 3.639 | 6,402.0 | 1676.60 | 1911.80 | over |
| [workers-128](testdata/bench/results/linux-amd64-v61-steady-1.json) | 1 | stock | 5,240,913 | 200.82 | 1.481 | 2.286 | 3.834 | 6,445.0 | 1440.90 | 1496.72 | over |
| [workers-128](testdata/bench/results/linux-amd64-v61-steady-1.json) | 1 | ownership | 3,767,058 | 265.22 | 2.131 | 2.517 | 3.004 | 232.0 | 0.00 | 0.00 | pass |
| [replace-1](testdata/bench/results/linux-amd64-v61-steady-4.json) | 4 | ordinary | 88,855,818 | 12.84 | 10.970 | 18.822 | 28.689 | 6,996.0 | -8.48 | 106.16 | over |
| [replace-1](testdata/bench/results/linux-amd64-v61-steady-4.json) | 4 | stock | 92,083,484 | 12.40 | 10.753 | 13.118 | 14.872 | 6,994.0 | -26.56 | 259.12 | over |
| [replace-1](testdata/bench/results/linux-amd64-v61-steady-4.json) | 4 | ownership | 110,479,887 | 9.06 | 8.899 | 10.093 | 13.774 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v61-steady-4.json) | 4 | ordinary | 40,285,956 | 26.74 | 3.150 | 4.509 | 7.010 | 1,800.0 | 4.72 | 8.12 | over |
| [churn-256](testdata/bench/results/linux-amd64-v61-steady-4.json) | 4 | stock | 40,217,847 | 25.71 | 3.159 | 4.392 | 5.837 | 1,808.0 | 4.32 | 4.76 | over |
| [churn-256](testdata/bench/results/linux-amd64-v61-steady-4.json) | 4 | ownership | 62,891,669 | 16.07 | 2.097 | 2.725 | 5.559 | 82.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v61-steady-4.json) | 4 | ordinary | 32,608,723 | 32.46 | 3.944 | 5.017 | 7.726 | 2,074.0 | 2.86 | 7.92 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v61-steady-4.json) | 4 | stock | 32,831,137 | 31.91 | 3.939 | 4.737 | 7.068 | 2,072.0 | 0.46 | 9.52 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v61-steady-4.json) | 4 | ownership | 35,315,779 | 28.73 | 3.538 | 4.810 | 12.433 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v61-steady-4.json) | 4 | ordinary | 3,163,375 | 406.32 | 2.395 | 3.811 | 5.200 | 6,944.0 | 1626.70 | 1962.96 | over |
| [workers-8](testdata/bench/results/linux-amd64-v61-steady-4.json) | 4 | stock | 3,235,689 | 398.90 | 2.500 | 3.815 | 8.307 | 6,912.0 | 1697.14 | 1859.44 | over |
| [workers-8](testdata/bench/results/linux-amd64-v61-steady-4.json) | 4 | ownership | 3,869,603 | 259.81 | 2.062 | 2.935 | 5.941 | 128.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v61-steady-4.json) | 4 | ordinary | 4,403,422 | 354.34 | 1.920 | 4.275 | 7.241 | 7,327.0 | 1682.26 | 1877.04 | over |
| [workers-128](testdata/bench/results/linux-amd64-v61-steady-4.json) | 4 | stock | 4,348,245 | 310.95 | 1.712 | 4.140 | 14.299 | 7,331.0 | 1717.52 | 1986.68 | over |
| [workers-128](testdata/bench/results/linux-amd64-v61-steady-4.json) | 4 | ownership | 3,843,180 | 270.07 | 2.038 | 2.797 | 5.991 | 232.0 | 0.00 | 0.00 | pass |

For all ten ownership cases, both the estimated median change and its upper bound were zero over the 24 measured batches. Resident medians ranged from 40 to 232 KiB. Ordinary and stock Go both exceeded the growth budget in this window. The budget measures growth over this interval and cannot distinguish retained runtime storage from a leak.

Ownership throughput exceeded ordinary Go in seven of ten cases. On one CPU the groups of 8 and 128 workers lost about 25% and 30% of throughput. At width 128, CPU cost rose from 199 to 265 ns per job. On four CPUs the smaller groups gained 22% and the larger groups lost 13%. At width 128 the ownership version used less CPU per job on four CPUs, even with its lower throughput.

Batch p99 rose for replacement and the smaller worker groups on one CPU and for the larger map and smaller worker groups on four CPUs. For example, the four-CPU map with 4,096 keys went from 7.73 to 12.43 ms. The measurements include checkpoint overhead and host scheduling noise.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
```

### Whole process and build costs

#### Resident memory during repeated work on v62

The [sustained benchmark](testdata/bench/steady.py) measures [replacement](testdata/bench/steady/replace.go) in batches of one million operations, [map churn](testdata/bench/steady/churn.go) in batches of 131,072 operations at two working set sizes and [task groups](testdata/bench/steady/workers.go) in batches of 8,192 jobs at two group widths. Each case uses 12 fresh processes per mode and measurement, four warm-up batches and 24 measured batches. Both ordinary builds must match the stock binaries byte for byte. One and four CPUs refer to the process affinity mask and GOMAXPROCS.

Throughput uses the median time for 24 batches. Latency percentiles pool 288 checkpoint intervals and include pipe and scheduling overhead. CPU time covers the entire child process, including startup and warm-up operations. A separate run blocks the child at each checkpoint while the parent reads Linux `smaps_rollup`. RSS is the median of per-process medians. It includes stacks and retained pages. It can miss peaks within a batch.

For each process, fit a line to the 24 resident sizes and report the fitted change over all 23 intervals. The upper limit uses a one-sided 95% sign bound on the median of 12 fitted changes, assuming independent runs. The preselected budget is one 4 KiB page over the measured window. The bound applies to each case separately. A short flat window cannot establish that memory stays bounded indefinitely. The allocation ledger independently checks logical lifetimes.

| Case | CPUs | Mode | Operations/s | CPU ns/op | Batch p50 ms | p95 ms | p99 ms | RSS KiB | Change KiB | Upper KiB | Budget |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| [replace-1](testdata/bench/results/linux-amd64-v62-steady-1.json) | 1 | ordinary | 96,163,143 | 10.54 | 10.273 | 12.474 | 19.234 | 6,422.0 | 0.92 | 25.56 | over |
| [replace-1](testdata/bench/results/linux-amd64-v62-steady-1.json) | 1 | stock | 95,966,750 | 10.53 | 10.236 | 12.791 | 17.850 | 6,482.0 | -3.14 | 47.60 | over |
| [replace-1](testdata/bench/results/linux-amd64-v62-steady-1.json) | 1 | ownership | 113,146,105 | 8.89 | 8.695 | 12.463 | 22.806 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v62-steady-1.json) | 1 | ordinary | 41,862,709 | 24.64 | 3.025 | 5.290 | 9.587 | 1,656.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v62-steady-1.json) | 1 | stock | 41,949,582 | 24.89 | 3.046 | 4.355 | 13.115 | 1,658.0 | 0.00 | 2.52 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v62-steady-1.json) | 1 | ownership | 66,541,398 | 14.99 | 1.920 | 2.329 | 3.159 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v62-steady-1.json) | 1 | ordinary | 33,191,902 | 31.12 | 3.868 | 5.573 | 7.375 | 1,938.0 | 0.00 | 4.32 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v62-steady-1.json) | 1 | stock | 31,345,427 | 32.87 | 3.986 | 5.757 | 9.863 | 1,938.0 | 0.00 | 1.76 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v62-steady-1.json) | 1 | ownership | 33,863,228 | 28.38 | 3.520 | 5.789 | 17.872 | 230.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v62-steady-1.json) | 1 | ordinary | 4,352,836 | 234.91 | 1.703 | 3.489 | 6.738 | 6,206.0 | 1399.80 | 1527.20 | over |
| [workers-8](testdata/bench/results/linux-amd64-v62-steady-1.json) | 1 | stock | 4,668,294 | 233.22 | 1.703 | 3.401 | 7.792 | 6,194.0 | 1623.96 | 1871.40 | over |
| [workers-8](testdata/bench/results/linux-amd64-v62-steady-1.json) | 1 | ownership | 3,552,702 | 284.54 | 2.238 | 2.900 | 4.607 | 128.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v62-steady-1.json) | 1 | ordinary | 5,047,883 | 209.21 | 1.516 | 2.301 | 4.307 | 6,392.0 | 1399.32 | 1491.80 | over |
| [workers-128](testdata/bench/results/linux-amd64-v62-steady-1.json) | 1 | stock | 5,166,093 | 202.72 | 1.524 | 2.189 | 2.545 | 6,412.0 | 1583.20 | 1925.96 | over |
| [workers-128](testdata/bench/results/linux-amd64-v62-steady-1.json) | 1 | ownership | 3,661,578 | 274.73 | 2.186 | 2.689 | 4.244 | 232.0 | 0.00 | 0.00 | pass |
| [replace-1](testdata/bench/results/linux-amd64-v62-steady-4.json) | 4 | ordinary | 90,641,872 | 12.80 | 10.947 | 14.026 | 17.912 | 7,036.0 | 105.50 | 196.72 | over |
| [replace-1](testdata/bench/results/linux-amd64-v62-steady-4.json) | 4 | stock | 87,576,430 | 12.94 | 11.025 | 20.131 | 37.754 | 7,033.0 | -8.06 | 110.44 | over |
| [replace-1](testdata/bench/results/linux-amd64-v62-steady-4.json) | 4 | ownership | 107,807,853 | 9.48 | 8.936 | 12.166 | 17.390 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v62-steady-4.json) | 4 | ordinary | 41,330,378 | 25.04 | 3.106 | 4.959 | 9.567 | 1,788.0 | 2.38 | 5.72 | over |
| [churn-256](testdata/bench/results/linux-amd64-v62-steady-4.json) | 4 | stock | 40,378,474 | 25.59 | 3.125 | 4.210 | 6.405 | 1,802.0 | 8.82 | 10.04 | over |
| [churn-256](testdata/bench/results/linux-amd64-v62-steady-4.json) | 4 | ownership | 60,977,569 | 16.73 | 2.061 | 2.642 | 4.031 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v62-steady-4.json) | 4 | ordinary | 33,607,798 | 30.96 | 3.869 | 4.770 | 6.611 | 2,088.0 | 3.50 | 8.60 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v62-steady-4.json) | 4 | stock | 32,395,634 | 32.57 | 3.905 | 5.257 | 7.037 | 2,078.0 | 0.88 | 8.60 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v62-steady-4.json) | 4 | ownership | 35,941,039 | 28.28 | 3.581 | 4.583 | 6.957 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v62-steady-4.json) | 4 | ordinary | 3,398,009 | 387.09 | 2.294 | 3.933 | 5.246 | 6,909.0 | 1778.70 | 1860.76 | over |
| [workers-8](testdata/bench/results/linux-amd64-v62-steady-4.json) | 4 | stock | 3,041,384 | 419.18 | 2.684 | 4.251 | 7.728 | 6,997.0 | 1696.04 | 1965.52 | over |
| [workers-8](testdata/bench/results/linux-amd64-v62-steady-4.json) | 4 | ownership | 3,762,184 | 266.73 | 2.127 | 2.647 | 4.669 | 128.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v62-steady-4.json) | 4 | ordinary | 4,483,046 | 324.59 | 1.784 | 4.222 | 9.019 | 7,338.0 | 1681.98 | 1833.16 | over |
| [workers-128](testdata/bench/results/linux-amd64-v62-steady-4.json) | 4 | stock | 4,468,242 | 329.41 | 1.742 | 3.712 | 4.571 | 7,320.0 | 1775.28 | 1951.64 | over |
| [workers-128](testdata/bench/results/linux-amd64-v62-steady-4.json) | 4 | ownership | 3,841,271 | 262.17 | 2.087 | 2.545 | 3.905 | 232.0 | 0.00 | 0.00 | pass |

All ten ownership cases had zero median resident growth and a zero upper bound over the measured batches. Median resident sizes ranged from 40 to 232 KiB. Exceeding the growth budget over a short window need not imply a leak.

Ownership throughput was higher in seven of ten cases. On one CPU, job throughput fell by 18% at width 8 and 27% at width 128. On four CPUs it rose by 11% at width 8 and fell by 14% at width 128. The latter case used 262 ns of CPU time per job versus 325 ns for ordinary Go.

The replacement workload on one CPU and the larger map on both CPU configurations had higher batch p99 in ownership mode. The largest gap was the one-CPU map with 4,096 keys, from 7.38 to 17.87 ms. The checkpoint protocol includes communication overhead and host scheduling delays.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
```

#### Whole process and build costs on v62

#### Worker stack reuse on v62 and v63

The [task group benchmark](testdata/bench/steady/workers.go) uses the batch protocol below. Each block of four runs balances launch position and which mode immediately precedes each other mode. The four modes are unmodified Go, ordinary Go on the branch and two ownership revisions. The tables show the latter three. The linked data include both compiler and linker digests. Changes to the stack clearing bound shipped together with other compiler changes, so this comparison measures the entire revision.

| Case | CPUs | Mode | Jobs/s | CPU ns/job | Batch p99 ms | RSS KiB | Growth upper KiB |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: |
| [workers-8](testdata/bench/results/linux-amd64-v63-workers-v62-1.json) | 1 | Ordinary | 4,718,205 | 223.51 | 3.697 | 6,196.0 | 1864.20 |
| [workers-8](testdata/bench/results/linux-amd64-v63-workers-v62-1.json) | 1 | v62 | 3,676,048 | 273.67 | 4.102 | 128.0 | 0.00 |
| [workers-8](testdata/bench/results/linux-amd64-v63-workers-v62-1.json) | 1 | v63 | 6,394,474 | 156.11 | 3.347 | 118.0 | 0.00 |
| [workers-128](testdata/bench/results/linux-amd64-v63-workers-v62-1.json) | 1 | Ordinary | 5,174,781 | 205.95 | 4.585 | 6,408.0 | 1896.32 |
| [workers-128](testdata/bench/results/linux-amd64-v63-workers-v62-1.json) | 1 | v62 | 3,424,723 | 288.63 | 5.267 | 232.0 | 0.00 |
| [workers-128](testdata/bench/results/linux-amd64-v63-workers-v62-1.json) | 1 | v63 | 6,478,811 | 154.67 | 2.409 | 220.0 | 0.00 |
| [workers-8](testdata/bench/results/linux-amd64-v63-workers-v62-4.json) | 4 | Ordinary | 3,014,693 | 441.26 | 7.598 | 6,882.0 | 1967.48 |
| [workers-8](testdata/bench/results/linux-amd64-v63-workers-v62-4.json) | 4 | v62 | 3,603,885 | 283.16 | 4.808 | 128.0 | 0.00 |
| [workers-8](testdata/bench/results/linux-amd64-v63-workers-v62-4.json) | 4 | v63 | 6,359,179 | 158.78 | 2.271 | 116.0 | 0.00 |
| [workers-128](testdata/bench/results/linux-amd64-v63-workers-v62-4.json) | 4 | Ordinary | 4,628,756 | 321.98 | 9.134 | 7,333.0 | 1991.84 |
| [workers-128](testdata/bench/results/linux-amd64-v63-workers-v62-4.json) | 4 | v62 | 4,063,951 | 250.48 | 4.377 | 232.0 | 0.00 |
| [workers-128](testdata/bench/results/linux-amd64-v63-workers-v62-4.json) | 4 | v63 | 7,203,024 | 140.63 | 3.241 | 220.0 | 0.00 |

Median throughput was 74% to 89% higher than v62 across these four configurations, with lower CPU time per job and lower batch p99 throughout. At width 128 on one CPU, throughput rose from 3.42 to 6.48 million jobs per second and CPU time fell from 289 to 155 ns per job. Neither ownership revision showed growth at the sampled checkpoints.

```sh
for n in 1 4
do
    cpus=4
    if test "$n" = 4
    then
        cpus=1-4
    fi
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=$n taskset -c "$cpus" python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go" --workload workers --baseline-ownership-go "$GOROOT_V62/bin/go"
done
```

#### End-to-end builds on v63

The [build harness](testdata/bench/buildtime.py) builds the [buffered copy](testdata/bench/copybuffer/main.go) twice per pair with an isolated Go build cache. The first build starts with an empty Go cache. The second uses a fresh output path with the same cache. Neither run flushes the OS page cache. The harness checks the program output, identical cold and warm executables and ordinary builds against stock Go. The [raw results](testdata/bench/results/linux-amd64-v63-buildtime.json) include all six build orders. Times and cache file sizes are medians. Utilization divides total CPU time for the driver and its children by total elapsed time, with one busy CPU at 100%.

| Mode | Cold ms | Cold CPU ms | Utilization | Warm ms | Warm CPU ms | Utilization | Cache MiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| ordinary | 3,123.59 | 7,161.85 | 223.7% | 115.58 | 144.52 | 124.6% | 17.85 |
| stock | 3,050.38 | 6,744.86 | 224.7% | 115.93 | 142.30 | 119.2% | 17.84 |
| ownership | 2,988.63 | 6,491.30 | 213.9% | 114.54 | 106.99 | 102.6% | 16.28 |

With a cold Go cache the ownership build took 2.99 s, compared with 3.12 s for the ordinary fork and 3.05 s for stock Go. All three warm medians were within 1.5 ms of each other. The ordinary fork used 6.2% more CPU time than stock in the median cold build. These six pairs per mode do not establish a reproducible difference or isolate its cause.

```sh
GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/buildtime.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
```

#### Resident memory during repeated work on v63

The [sustained benchmark](testdata/bench/steady.py) measures [replacement](testdata/bench/steady/replace.go) in batches of one million operations, [map churn](testdata/bench/steady/churn.go) in batches of 131,072 operations at two working set sizes and [task groups](testdata/bench/steady/workers.go) in batches of 8,192 jobs at two group widths. Each case uses 12 fresh processes per mode and measurement, four warm-up batches and 24 measured batches. Both ordinary builds must match the stock binaries byte for byte. One and four CPUs refer to the process affinity mask and GOMAXPROCS.

Throughput uses the median time for 24 batches. Latency percentiles pool 288 checkpoint intervals and include pipe and scheduling overhead. CPU time covers the entire child process, including startup and warm-up operations. A separate run blocks the child at each checkpoint while the parent reads Linux `smaps_rollup`. RSS is the median of per-process medians. It includes stacks and retained pages. It can miss peaks within a batch.

For each process, fit a line to the 24 resident sizes and report the fitted change over all 23 intervals. The upper limit uses a one-sided 95% sign bound on the median of 12 fitted changes, assuming independent runs. The preselected budget is one 4 KiB page over the measured window. The bound applies to each case separately. A short flat window cannot establish that memory stays bounded indefinitely. The allocation ledger independently checks logical lifetimes.

| Case | CPUs | Mode | Operations/s | CPU ns/op | Batch p50 ms | p95 ms | p99 ms | RSS KiB | Change KiB | Upper KiB | Budget |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| [replace-1](testdata/bench/results/linux-amd64-v63-steady-1.json) | 1 | ordinary | 96,751,961 | 10.42 | 10.110 | 12.500 | 43.540 | 6,454.0 | 5.56 | 13.52 | over |
| [replace-1](testdata/bench/results/linux-amd64-v63-steady-1.json) | 1 | stock | 99,314,262 | 10.24 | 10.023 | 10.947 | 15.177 | 6,308.0 | 7.00 | 27.68 | over |
| [replace-1](testdata/bench/results/linux-amd64-v63-steady-1.json) | 1 | ownership | 116,314,169 | 8.68 | 8.531 | 10.843 | 14.983 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v63-steady-1.json) | 1 | ordinary | 42,530,683 | 24.15 | 3.043 | 3.608 | 6.151 | 1,660.0 | 0.00 | 11.20 | over |
| [churn-256](testdata/bench/results/linux-amd64-v63-steady-1.json) | 1 | stock | 43,586,138 | 23.64 | 2.973 | 3.371 | 6.137 | 1,660.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v63-steady-1.json) | 1 | ownership | 66,641,002 | 14.91 | 1.968 | 2.246 | 2.518 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v63-steady-1.json) | 1 | ordinary | 35,276,723 | 28.95 | 3.638 | 4.730 | 7.253 | 1,936.0 | 0.00 | 1.76 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v63-steady-1.json) | 1 | stock | 35,720,924 | 28.70 | 3.615 | 4.142 | 6.151 | 1,940.0 | 0.00 | 3.80 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v63-steady-1.json) | 1 | ownership | 46,691,745 | 21.68 | 2.718 | 3.744 | 5.596 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v63-steady-1.json) | 1 | ordinary | 5,377,431 | 193.20 | 1.465 | 1.925 | 3.465 | 6,172.0 | 1364.18 | 1501.48 | over |
| [workers-8](testdata/bench/results/linux-amd64-v63-steady-1.json) | 1 | stock | 5,341,325 | 194.84 | 1.486 | 1.873 | 2.255 | 6,198.0 | 1841.80 | 1856.04 | over |
| [workers-8](testdata/bench/results/linux-amd64-v63-steady-1.json) | 1 | ownership | 7,055,208 | 141.10 | 1.144 | 1.274 | 1.571 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v63-steady-1.json) | 1 | ordinary | 5,440,221 | 193.46 | 1.441 | 2.042 | 4.951 | 6,428.0 | 1472.62 | 1874.12 | over |
| [workers-128](testdata/bench/results/linux-amd64-v63-steady-1.json) | 1 | stock | 5,363,585 | 192.92 | 1.459 | 2.300 | 3.843 | 6,392.0 | 1477.52 | 1904.76 | over |
| [workers-128](testdata/bench/results/linux-amd64-v63-steady-1.json) | 1 | ownership | 6,993,659 | 144.72 | 1.145 | 1.347 | 1.713 | 220.0 | 0.00 | 0.00 | pass |
| [replace-1](testdata/bench/results/linux-amd64-v63-steady-4.json) | 4 | ordinary | 93,092,158 | 11.96 | 10.388 | 14.954 | 25.713 | 7,068.0 | 10.76 | 169.32 | over |
| [replace-1](testdata/bench/results/linux-amd64-v63-steady-4.json) | 4 | stock | 92,065,596 | 12.20 | 10.512 | 15.649 | 26.049 | 6,994.0 | 74.64 | 399.36 | over |
| [replace-1](testdata/bench/results/linux-amd64-v63-steady-4.json) | 4 | ownership | 114,859,550 | 8.72 | 8.636 | 9.652 | 12.690 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v63-steady-4.json) | 4 | ordinary | 43,598,016 | 23.67 | 2.990 | 4.023 | 6.352 | 1,794.0 | 3.76 | 10.08 | over |
| [churn-256](testdata/bench/results/linux-amd64-v63-steady-4.json) | 4 | stock | 42,986,420 | 23.70 | 2.988 | 3.581 | 5.689 | 1,800.0 | 3.20 | 7.92 | over |
| [churn-256](testdata/bench/results/linux-amd64-v63-steady-4.json) | 4 | ownership | 67,371,341 | 14.90 | 1.924 | 2.353 | 2.819 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v63-steady-4.json) | 4 | ordinary | 34,577,575 | 30.19 | 3.680 | 4.479 | 6.928 | 2,094.0 | 0.00 | 5.40 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v63-steady-4.json) | 4 | stock | 35,569,244 | 29.41 | 3.646 | 4.583 | 7.031 | 2,076.0 | 3.80 | 8.80 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v63-steady-4.json) | 4 | ownership | 46,005,918 | 22.46 | 2.744 | 3.938 | 5.356 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v63-steady-4.json) | 4 | ordinary | 3,362,141 | 417.05 | 2.379 | 3.442 | 4.270 | 6,909.0 | 1804.80 | 2026.36 | over |
| [workers-8](testdata/bench/results/linux-amd64-v63-steady-4.json) | 4 | stock | 3,213,862 | 417.92 | 2.413 | 3.491 | 4.402 | 6,919.0 | 1745.54 | 1994.88 | over |
| [workers-8](testdata/bench/results/linux-amd64-v63-steady-4.json) | 4 | ownership | 6,937,609 | 144.80 | 1.138 | 1.473 | 2.404 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v63-steady-4.json) | 4 | ordinary | 4,727,694 | 297.76 | 1.721 | 2.900 | 3.418 | 7,350.0 | 1660.18 | 1826.24 | over |
| [workers-128](testdata/bench/results/linux-amd64-v63-steady-4.json) | 4 | stock | 4,587,991 | 337.79 | 1.723 | 2.921 | 3.585 | 7,342.0 | 1595.38 | 1821.56 | over |
| [workers-128](testdata/bench/results/linux-amd64-v63-steady-4.json) | 4 | ownership | 7,244,721 | 139.67 | 1.108 | 1.291 | 2.494 | 220.0 | 0.00 | 0.00 | pass |

In ownership mode the median change in resident memory and its upper bound were zero in all ten cases. Median resident size ranged from 40 to 228 KiB. The ordinary fork and stock toolchain exceeded the growth budget in several cases. A short window does not establish a leak.

Ownership throughput exceeded the ordinary fork by 20% to 106% on this host. All ten cases also used less CPU time per operation and had lower p99 batch latency. On one CPU, worker throughput increased by 31% at width 8 and 29% at width 128. On four CPUs it increased by 106% and 53% respectively. The workers in this workload run very short tasks. These figures do not establish scaling on compute-intensive jobs.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
```

#### Whole process and build costs on v63

#### Resident memory during repeated work on v64

The [sustained benchmark](testdata/bench/steady.py) measures [replacement](testdata/bench/steady/replace.go) in batches of one million operations, [map churn](testdata/bench/steady/churn.go) in batches of 131,072 operations at two working set sizes and [task groups](testdata/bench/steady/workers.go) in batches of 8,192 jobs at two group widths. Each case uses 12 fresh processes per mode and measurement, four warm-up batches and 24 measured batches. Both ordinary builds must match the stock binaries byte for byte. One and four CPUs refer to the process affinity mask and GOMAXPROCS.

Throughput uses the median time for 24 batches. Latency percentiles pool 288 checkpoint intervals and include pipe and scheduling overhead. CPU time covers the entire child process, including startup and warm-up operations. A separate run blocks the child at each checkpoint while the parent reads Linux `smaps_rollup`. RSS is the median of per-process medians. It includes stacks and retained pages. It can miss peaks within a batch.

For each process, fit a line to the 24 resident sizes and report the fitted change over all 23 intervals. The upper limit uses a one-sided 95% sign bound on the median of 12 fitted changes, assuming independent runs. The preselected budget is one 4 KiB page over the measured window. The bound applies to each case separately. A short flat window cannot establish that memory stays bounded indefinitely. The allocation ledger independently checks logical lifetimes.

| Case | CPUs | Mode | Operations/s | CPU ns/op | Batch p50 ms | p95 ms | p99 ms | RSS KiB | Change KiB | Upper KiB | Budget |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| [replace-1](testdata/bench/results/linux-amd64-v64-steady-1.json) | 1 | ordinary | 97,615,632 | 10.32 | 10.085 | 11.270 | 14.488 | 6,508.0 | -21.64 | 0.92 | pass |
| [replace-1](testdata/bench/results/linux-amd64-v64-steady-1.json) | 1 | stock | 98,185,498 | 10.27 | 10.057 | 11.183 | 13.838 | 6,380.0 | 6.08 | 27.92 | over |
| [replace-1](testdata/bench/results/linux-amd64-v64-steady-1.json) | 1 | ownership | 117,248,847 | 8.52 | 8.513 | 10.344 | 16.689 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v64-steady-1.json) | 1 | ordinary | 44,190,459 | 23.48 | 2.944 | 3.480 | 5.316 | 1,656.0 | 0.00 | 9.52 | over |
| [churn-256](testdata/bench/results/linux-amd64-v64-steady-1.json) | 1 | stock | 43,818,379 | 23.37 | 2.968 | 3.277 | 5.447 | 1,658.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v64-steady-1.json) | 1 | ownership | 67,811,238 | 14.77 | 1.885 | 2.189 | 3.922 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v64-steady-1.json) | 1 | ordinary | 34,033,893 | 29.75 | 3.743 | 4.665 | 5.947 | 1,940.0 | 0.00 | 0.92 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v64-steady-1.json) | 1 | stock | 35,890,020 | 28.84 | 3.641 | 4.244 | 5.816 | 1,940.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v64-steady-1.json) | 1 | ownership | 45,700,746 | 21.98 | 2.779 | 4.790 | 6.455 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v64-steady-1.json) | 1 | ordinary | 4,972,092 | 208.01 | 1.571 | 2.349 | 3.209 | 6,194.0 | 1405.78 | 1620.32 | over |
| [workers-8](testdata/bench/results/linux-amd64-v64-steady-1.json) | 1 | stock | 5,071,760 | 204.59 | 1.558 | 2.095 | 3.351 | 6,197.0 | 1435.92 | 1518.12 | over |
| [workers-8](testdata/bench/results/linux-amd64-v64-steady-1.json) | 1 | ownership | 6,576,720 | 151.31 | 1.181 | 1.604 | 2.324 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v64-steady-1.json) | 1 | ordinary | 5,401,021 | 193.44 | 1.448 | 2.384 | 4.009 | 6,403.0 | 1469.66 | 1889.92 | over |
| [workers-128](testdata/bench/results/linux-amd64-v64-steady-1.json) | 1 | stock | 5,412,322 | 193.27 | 1.435 | 2.165 | 4.049 | 6,404.0 | 1884.92 | 1910.96 | over |
| [workers-128](testdata/bench/results/linux-amd64-v64-steady-1.json) | 1 | ownership | 7,082,385 | 141.52 | 1.117 | 1.418 | 2.067 | 220.0 | 0.00 | 0.00 | pass |
| [replace-1](testdata/bench/results/linux-amd64-v64-steady-4.json) | 4 | ordinary | 94,031,101 | 11.76 | 10.294 | 16.100 | 29.969 | 7,021.0 | -4.24 | 70.92 | over |
| [replace-1](testdata/bench/results/linux-amd64-v64-steady-4.json) | 4 | stock | 94,164,900 | 11.83 | 10.316 | 14.285 | 18.234 | 7,014.0 | -45.42 | 133.56 | over |
| [replace-1](testdata/bench/results/linux-amd64-v64-steady-4.json) | 4 | ownership | 103,658,852 | 9.67 | 9.560 | 11.352 | 23.670 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v64-steady-4.json) | 4 | ordinary | 43,141,831 | 24.01 | 2.975 | 3.836 | 5.704 | 1,788.0 | 4.54 | 8.92 | over |
| [churn-256](testdata/bench/results/linux-amd64-v64-steady-4.json) | 4 | stock | 44,675,147 | 23.38 | 2.943 | 3.244 | 5.805 | 1,786.0 | 4.06 | 5.60 | over |
| [churn-256](testdata/bench/results/linux-amd64-v64-steady-4.json) | 4 | ownership | 68,815,432 | 14.55 | 1.867 | 2.124 | 2.461 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v64-steady-4.json) | 4 | ordinary | 35,660,866 | 29.17 | 3.588 | 4.050 | 5.478 | 2,074.0 | 3.50 | 9.40 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v64-steady-4.json) | 4 | stock | 35,995,699 | 29.00 | 3.620 | 4.467 | 6.149 | 2,100.0 | 9.40 | 11.00 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v64-steady-4.json) | 4 | ownership | 46,975,092 | 21.73 | 2.702 | 3.317 | 3.987 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v64-steady-4.json) | 4 | ordinary | 3,645,370 | 378.15 | 2.239 | 3.137 | 3.523 | 6,939.0 | 1693.32 | 2045.20 | over |
| [workers-8](testdata/bench/results/linux-amd64-v64-steady-4.json) | 4 | stock | 3,596,061 | 383.07 | 2.235 | 3.069 | 3.528 | 6,945.0 | 1906.10 | 2076.32 | over |
| [workers-8](testdata/bench/results/linux-amd64-v64-steady-4.json) | 4 | ownership | 7,157,451 | 141.27 | 1.132 | 1.339 | 1.560 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v64-steady-4.json) | 4 | ordinary | 3,925,802 | 359.33 | 1.873 | 3.993 | 5.000 | 7,284.0 | 1874.64 | 2148.56 | over |
| [workers-128](testdata/bench/results/linux-amd64-v64-steady-4.json) | 4 | stock | 3,538,454 | 464.74 | 2.023 | 4.773 | 5.647 | 7,320.0 | 1853.42 | 2268.88 | over |
| [workers-128](testdata/bench/results/linux-amd64-v64-steady-4.json) | 4 | ownership | 7,418,843 | 136.73 | 1.101 | 1.205 | 1.306 | 220.0 | 0.00 | 0.00 | pass |

On this host, ownership throughput exceeded the ordinary fork by 10% to 96% across the ten cases. CPU time per operation fell in every case. Median resident size ranged from 40 to 228 KiB in ownership mode. The median change in resident size and its upper bound were zero for all ten ownership cases.

Batch p99 was lower in eight of ten cases. On one CPU, replacement took 16.69 ms at p99 versus 14.49 ms in ordinary Go, and churn at width 4096 took 6.45 ms versus 5.95 ms. A [repeat of all one-CPU cases](testdata/bench/results/linux-amd64-v64-steady-1-repeat.json) used identical binaries. The corresponding p99s were 12.37 ms versus 37.50 ms and 5.71 ms versus 7.65 ms. Throughput and CPU time still favored ownership in all five cases. The tail differences varied too much to claim consistent improvement.


```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
```

#### Whole process and build costs on v64

The [recovery workload](testdata/bench/recoverbranch/main.go) exercises eight paths through two conditional handlers and an outer fallback. The [read workload](testdata/bench/fillworker/main.go) fills 16 MiB in 128-byte requests split between two workers. Each request takes eight calls. The [record workload](testdata/bench/recordshift/main.go) retains a displaced parent and updates its child in 262,144 parallel assignments.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. After each spawn the sampler moves to CPU 1 while the child stays on CPU 4. Earlier runs with both processes pinned to the same CPU could observe only the launch of a short workload. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [recoverbranch](testdata/bench/results/linux-amd64-v64-recoverbranch.json) | Ordinary | 62.27 (61.805–62.824) | 73.81 | 106.21 | 61.71 | 98.0 | 3,260.0 (24/24) | 8,419,716 | 9.75 |
| [recoverbranch](testdata/bench/results/linux-amd64-v64-recoverbranch.json) | Stock | 62.97 (62.290–63.369) | 85.66 | 118.00 | 62.38 | 97.4 | 3,260.0 (24/24) | 8,326,045 | 11.42 |
| [recoverbranch](testdata/bench/results/linux-amd64-v64-recoverbranch.json) | Ownership | 2.96 (2.941–2.978) | 3.40 | 3.96 | 2.77 | 92.7 | 20.0 (24/24) | 177,421,355 | 9.79 |
| [fillworker](testdata/bench/results/linux-amd64-v64-fillworker.json) | Ordinary | 6.91 (6.896–6.947) | 7.64 | 11.28 | 6.63 | 91.7 | 1,676.0 (24/24) | 2,426,696,823 | 10.58 |
| [fillworker](testdata/bench/results/linux-amd64-v64-fillworker.json) | Stock | 6.90 (6.875–6.933) | 7.52 | 8.25 | 6.62 | 95.9 | 1,676.0 (24/24) | 2,430,120,064 | 11.48 |
| [fillworker](testdata/bench/results/linux-amd64-v64-fillworker.json) | Ownership | 4.94 (4.905–4.981) | 5.39 | 6.63 | 4.75 | 96.0 | 96.0 (24/24) | 3,395,230,553 | 11.94 |
| [recordshift](testdata/bench/results/linux-amd64-v64-recordshift.json) | Ordinary | 8.98 (8.918–9.051) | 10.14 | 12.40 | 8.59 | 94.1 | 6,076.0 (24/24) | 29,177,736 | 8.53 |
| [recordshift](testdata/bench/results/linux-amd64-v64-recordshift.json) | Stock | 9.08 (9.005–9.147) | 10.06 | 12.87 | 8.68 | 95.4 | 6,068.0 (24/24) | 28,879,303 | 9.45 |
| [recordshift](testdata/bench/results/linux-amd64-v64-recordshift.json) | Ownership | 0.80 (0.796–0.810) | 0.94 | 1.19 | 0.62 | 77.7 | 20.0 (24/24) | 326,070,843 | 8.07 |
| [copybuffer](testdata/bench/results/linux-amd64-v64-copybuffer.json) | Ordinary | 5.17 (5.140–5.212) | 5.97 | 7.20 | 4.87 | 94.1 | 1,680.0 (24/24) | 3,243,073,621 | 9.95 |
| [copybuffer](testdata/bench/results/linux-amd64-v64-copybuffer.json) | Stock | 5.14 (5.100–5.197) | 5.79 | 9.00 | 4.85 | 94.1 | 1,680.0 (24/24) | 3,263,489,487 | 10.88 |
| [copybuffer](testdata/bench/results/linux-amd64-v64-copybuffer.json) | Ownership | 2.77 (2.746–2.797) | 3.16 | 5.60 | 2.58 | 86.5 | 48.0 (24/24) | 6,051,254,845 | 12.86 |
| [entryupdate](testdata/bench/results/linux-amd64-v64-entryupdate.json) | Ordinary | 3.89 (3.871–3.934) | 4.45 | 5.88 | 3.59 | 92.2 | 3,276.0 (24/24) | 16,829,727 | 9.28 |
| [entryupdate](testdata/bench/results/linux-amd64-v64-entryupdate.json) | Stock | 3.88 (3.849–3.917) | 4.57 | 5.16 | 3.56 | 91.9 | 3,252 (23/24) | 16,877,904 | 10.33 |
| [entryupdate](testdata/bench/results/linux-amd64-v64-entryupdate.json) | Ownership | 2.20 (2.180–2.219) | 2.69 | 3.30 | 2.00 | 91.6 | 84.0 (24/24) | 29,795,341 | 9.62 |
| [fields](testdata/bench/results/linux-amd64-v64-fields.json) | Ordinary | 2.11 (2.086–2.127) | 2.53 | 3.80 | 1.83 | 86.9 | 1,700.0 (24/24) | 31,097,718 | 8.84 |
| [fields](testdata/bench/results/linux-amd64-v64-fields.json) | Stock | 2.10 (2.079–2.126) | 2.49 | 3.13 | 1.84 | 87.4 | 1,700.0 (24/24) | 31,171,557 | 9.65 |
| [fields](testdata/bench/results/linux-amd64-v64-fields.json) | Ownership | 1.27 (1.262–1.290) | 1.50 | 1.65 | 1.09 | 85.9 | 20.0 (24/24) | 51,483,400 | 8.90 |
| [repeattext](testdata/bench/results/linux-amd64-v64-repeattext.json) | Ordinary | 5.06 (5.002–5.131) | 6.01 | 10.45 | 4.68 | 92.3 | 6,746.0 (24/24) | 3,726,350,111 | 8.58 |
| [repeattext](testdata/bench/results/linux-amd64-v64-repeattext.json) | Stock | 5.02 (4.974–5.092) | 6.35 | 10.26 | 4.64 | 92.2 | 6,732.0 (24/24) | 3,756,595,378 | 9.54 |
| [repeattext](testdata/bench/results/linux-amd64-v64-repeattext.json) | Ownership | 1.64 (1.620–1.652) | 1.89 | 2.70 | 1.45 | 88.2 | 92.0 (24/24) | 11,540,328,251 | 8.06 |
| [helperbatch](testdata/bench/results/linux-amd64-v64-helperbatch.json) | Ordinary | 60.92 (60.576–61.324) | 66.56 | 72.79 | 60.41 | 98.8 | 1,916.0 (24/24) | 1,652,422,285 | 8.79 |
| [helperbatch](testdata/bench/results/linux-amd64-v64-helperbatch.json) | Stock | 61.09 (60.805–61.428) | 72.79 | 124.99 | 60.61 | 97.2 | 1,916.0 (24/24) | 1,647,723,503 | 10.24 |
| [helperbatch](testdata/bench/results/linux-amd64-v64-helperbatch.json) | Ownership | 30.50 (30.328–30.709) | 34.35 | 56.97 | 30.25 | 98.1 | 556.0 (24/24) | 3,300,526,672 | 9.12 |
| [parallel4](testdata/bench/results/linux-amd64-v64-parallel4.json) | Ordinary | 38.43 (38.340–38.563) | 41.55 | 44.56 | 38.02 | 98.3 | 1,666.0 (24/24) | 1,665,462,785 | 8.49 |
| [parallel4](testdata/bench/results/linux-amd64-v64-parallel4.json) | Stock | 38.44 (38.329–38.565) | 41.00 | 44.34 | 38.02 | 98.9 | 1,664.0 (24/24) | 1,664,894,703 | 9.72 |
| [parallel4](testdata/bench/results/linux-amd64-v64-parallel4.json) | Ownership | 18.57 (18.506–18.665) | 19.83 | 21.34 | 18.35 | 98.9 | 128.0 (24/24) | 3,447,323,299 | 8.64 |
| [threadrelay](testdata/bench/results/linux-amd64-v64-threadrelay.json) | Ordinary | 6.06 (6.032–6.075) | 6.84 | 7.98 | 5.78 | 95.4 | 1,664.0 (24/24) | 21,637,666 | 9.57 |
| [threadrelay](testdata/bench/results/linux-amd64-v64-threadrelay.json) | Stock | 6.05 (6.039–6.079) | 7.44 | 23.10 | 5.78 | 89.7 | 1,664.0 (24/24) | 21,660,787 | 10.41 |
| [threadrelay](testdata/bench/results/linux-amd64-v64-threadrelay.json) | Ownership | 3.25 (3.221–3.272) | 3.62 | 4.34 | 3.06 | 94.1 | 128.0 (24/24) | 40,378,057 | 10.23 |

All ten checked workloads had lower median process time, median CPU time, p99 process time and sampled peak RSS than ordinary Go on this host. Median process time fell by 29% to 91% across the nine workloads without deliberate panic. The two-worker read measured 4.94 ms versus 6.91 ms. The simultaneous record assignment measured 0.80 ms versus 8.98 ms. Each RSS group captured at least 23 of 24 launches. Sampling can miss short peaks.

The recovery workload exercises 524,288 calls and deliberately panics on half of them. Its checked path uses explicit failure results and conditional cleanup. Median process time fell from 62.27 ms to 2.96 ms. This workload measures a high rate of recovery and gives little guidance on the cost of rare failures.

All ten checked binaries were smaller and linked faster. Main-package compilation took longer in eight cases. The largest increase was for the caller-buffer copy, from 9.95 ms to 12.86 ms (29.2%). Across workloads the median difference in compiler peak RSS between the ordinary fork and stock was +1.9%. Their median process times agreed within 1.1%. Their binaries were byte-identical. A matched bootstrap comparison is still needed to separate build configuration from compiler changes.


Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| recoverbranch | Ordinary | 9.75 | 9.41 | 20,280.0 | 64.69 | 63.43 | 43,574.0 | 1,892,297 |
| recoverbranch | Stock | 11.42 | 10.80 | 19,998.0 | 65.35 | 64.01 | 43,710.0 | 1,892,297 |
| recoverbranch | Ownership | 9.79 | 9.45 | 21,802.0 | 22.90 | 21.98 | 31,504.0 | 42,192 |
| fillworker | Ordinary | 10.58 | 10.30 | 20,928.0 | 62.79 | 61.53 | 45,872.0 | 1,910,005 |
| fillworker | Stock | 11.48 | 10.90 | 20,684.0 | 63.25 | 61.87 | 45,796.0 | 1,910,005 |
| fillworker | Ownership | 11.94 | 11.59 | 22,544.0 | 24.40 | 23.43 | 33,500.0 | 110,177 |
| recordshift | Ordinary | 8.53 | 8.23 | 19,928.0 | 63.47 | 62.21 | 44,406.0 | 1,892,035 |
| recordshift | Stock | 9.45 | 8.94 | 19,514.0 | 64.17 | 62.85 | 44,172.0 | 1,892,035 |
| recordshift | Ownership | 8.07 | 7.76 | 21,304.0 | 22.22 | 21.33 | 31,464.0 | 41,658 |
| copybuffer | Ordinary | 9.95 | 9.63 | 20,762.0 | 64.77 | 63.41 | 46,072.0 | 1,911,866 |
| copybuffer | Stock | 10.88 | 10.30 | 20,450.0 | 65.12 | 63.70 | 45,804.0 | 1,911,866 |
| copybuffer | Ownership | 12.86 | 12.48 | 22,756.0 | 23.29 | 22.32 | 32,060.0 | 60,680 |
| entryupdate | Ordinary | 9.28 | 9.01 | 20,476.0 | 62.20 | 60.86 | 43,684.0 | 1,903,859 |
| entryupdate | Stock | 10.33 | 9.75 | 19,972.0 | 62.21 | 60.76 | 43,866.0 | 1,903,859 |
| entryupdate | Ownership | 9.62 | 9.34 | 21,816.0 | 23.35 | 22.40 | 32,688.0 | 75,694 |
| fields | Ordinary | 8.84 | 8.56 | 20,462.0 | 68.04 | 66.66 | 48,098.0 | 1,922,521 |
| fields | Stock | 9.65 | 9.14 | 20,198.0 | 69.03 | 67.52 | 47,874.0 | 1,922,521 |
| fields | Ownership | 8.90 | 8.61 | 21,580.0 | 22.79 | 21.86 | 31,608.0 | 49,298 |
| repeattext | Ordinary | 8.58 | 8.27 | 20,610.0 | 64.90 | 63.58 | 48,136.0 | 1,914,955 |
| repeattext | Stock | 9.54 | 9.04 | 20,114.0 | 65.94 | 64.77 | 47,778.0 | 1,914,955 |
| repeattext | Ownership | 8.06 | 7.79 | 21,424.0 | 22.87 | 21.95 | 32,372.0 | 67,854 |
| helperbatch | Ordinary | 8.79 | 8.45 | 19,990.0 | 61.62 | 60.30 | 43,742.0 | 1,892,067 |
| helperbatch | Stock | 10.24 | 9.64 | 19,652.0 | 63.07 | 61.55 | 44,070.0 | 1,892,067 |
| helperbatch | Ownership | 9.12 | 8.74 | 21,508.0 | 24.85 | 23.90 | 33,342.0 | 108,728 |
| parallel4 | Ordinary | 8.49 | 8.19 | 20,052.0 | 59.61 | 58.41 | 44,290.0 | 1,891,939 |
| parallel4 | Stock | 9.72 | 9.18 | 19,628.0 | 60.08 | 58.86 | 43,954.0 | 1,891,939 |
| parallel4 | Ownership | 8.64 | 8.31 | 21,496.0 | 24.02 | 23.08 | 33,446.0 | 108,712 |
| threadrelay | Ordinary | 9.57 | 9.30 | 20,332.0 | 61.28 | 60.04 | 43,754.0 | 1,892,597 |
| threadrelay | Stock | 10.41 | 9.90 | 19,874.0 | 62.42 | 61.11 | 44,154.0 | 1,892,597 |
| threadrelay | Ownership | 10.23 | 9.95 | 21,920.0 | 23.94 | 23.03 | 33,390.0 | 110,255 |

```sh
for w in recoverbranch fillworker recordshift copybuffer entryupdate fields repeattext helperbatch parallel4 threadrelay
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204 --sampler-cpu 1
done
```

The [caller-buffer workload](testdata/bench/copybuffer/main.go) reuses 128 bytes across 262,144 copies of 64 bytes, checking the length, capacity, endpoints and total count. The [stream copy](testdata/bench/copyio/main.go) transfers the same 16 MiB in larger chunks. The other workloads cover worker joins, readers, maps, parsing, repeated strings, batches and native threads.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. After each spawn the sampler moves to CPU 1 while the child stays on CPU 4. Earlier runs with both processes pinned to the same CPU could observe only the launch of a short workload. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [copybuffer](testdata/bench/results/linux-amd64-v63-copybuffer.json) | Ordinary | 5.43 (5.353–5.510) | 7.68 | 42.58 | 5.12 | 85.2 | 1,680.0 (24/24) | 3,090,988,714 | 10.37 |
| [copybuffer](testdata/bench/results/linux-amd64-v63-copybuffer.json) | Stock | 5.39 (5.312–5.443) | 6.50 | 9.19 | 5.06 | 92.5 | 1,680.0 (24/24) | 3,114,723,360 | 11.40 |
| [copybuffer](testdata/bench/results/linux-amd64-v63-copybuffer.json) | Ownership | 2.87 (2.827–2.915) | 3.48 | 5.00 | 2.65 | 91.6 | 48 (23/24) | 5,840,272,332 | 13.40 |
| [copyio](testdata/bench/results/linux-amd64-v63-copyio.json) | Ordinary | 13.09 (12.994–13.225) | 16.99 | 28.53 | 12.69 | 94.0 | 2,204.0 (24/24) | 1,281,395,367 | 10.15 |
| [copyio](testdata/bench/results/linux-amd64-v63-copyio.json) | Stock | 13.14 (12.967–13.238) | 15.61 | 19.64 | 12.75 | 95.1 | 2,208.0 (24/24) | 1,277,271,113 | 11.31 |
| [copyio](testdata/bench/results/linux-amd64-v63-copyio.json) | Ownership | 11.00 (10.839–11.130) | 14.10 | 19.21 | 10.79 | 96.9 | 76.0 (24/24) | 1,525,760,368 | 12.83 |
| [repeatjoin](testdata/bench/results/linux-amd64-v63-repeatjoin.json) | Ordinary | 3.03 (2.974–3.084) | 3.61 | 4.08 | 2.73 | 90.2 | 2,328.0 (24/24) | 2,703,943 | 8.64 |
| [repeatjoin](testdata/bench/results/linux-amd64-v63-repeatjoin.json) | Stock | 3.04 (3.003–3.096) | 3.96 | 5.18 | 2.75 | 90.2 | 2,334.0 (24/24) | 2,695,176 | 10.05 |
| [repeatjoin](testdata/bench/results/linux-amd64-v63-repeatjoin.json) | Ownership | 1.51 (1.483–1.530) | 1.82 | 2.10 | 1.30 | 84.5 | 212.0 (24/24) | 5,442,365 | 9.86 |
| [readloop](testdata/bench/results/linux-amd64-v63-readloop.json) | Ordinary | 6.58 (6.536–6.647) | 9.20 | 10.93 | 6.28 | 93.8 | 1,676.0 (24/24) | 159,294,845 | 10.51 |
| [readloop](testdata/bench/results/linux-amd64-v63-readloop.json) | Stock | 6.66 (6.577–6.722) | 8.15 | 11.67 | 6.32 | 92.4 | 1,676.0 (24/24) | 157,361,938 | 11.50 |
| [readloop](testdata/bench/results/linux-amd64-v63-readloop.json) | Ownership | 4.00 (3.976–4.047) | 5.09 | 6.06 | 3.80 | 95.0 | 24.0 (24/24) | 261,987,266 | 11.39 |
| [entryupdate](testdata/bench/results/linux-amd64-v63-entryupdate.json) | Ordinary | 3.86 (3.823–3.934) | 4.85 | 8.24 | 3.56 | 88.1 | 3,288.0 (24/24) | 16,960,937 | 9.17 |
| [entryupdate](testdata/bench/results/linux-amd64-v63-entryupdate.json) | Stock | 3.90 (3.842–3.947) | 5.05 | 7.90 | 3.58 | 83.7 | 3,262.0 (24/24) | 16,805,372 | 10.27 |
| [entryupdate](testdata/bench/results/linux-amd64-v63-entryupdate.json) | Ownership | 2.21 (2.199–2.231) | 2.66 | 3.31 | 2.02 | 91.6 | 84.0 (24/24) | 29,658,613 | 9.46 |
| [fields](testdata/bench/results/linux-amd64-v63-fields.json) | Ordinary | 2.12 (2.096–2.148) | 2.53 | 3.25 | 1.85 | 87.5 | 1,700.0 (24/24) | 30,873,603 | 8.65 |
| [fields](testdata/bench/results/linux-amd64-v63-fields.json) | Stock | 2.10 (2.080–2.125) | 2.54 | 4.17 | 1.84 | 87.7 | 1,700.0 (24/24) | 31,205,078 | 9.63 |
| [fields](testdata/bench/results/linux-amd64-v63-fields.json) | Ownership | 1.27 (1.261–1.277) | 1.56 | 2.89 | 1.09 | 84.4 | 20.0 (24/24) | 51,686,723 | 8.74 |
| [repeattext](testdata/bench/results/linux-amd64-v63-repeattext.json) | Ordinary | 5.08 (5.043–5.136) | 6.09 | 21.19 | 4.68 | 92.1 | 6,764.0 (24/24) | 3,712,778,415 | 8.54 |
| [repeattext](testdata/bench/results/linux-amd64-v63-repeattext.json) | Stock | 5.09 (5.037–5.141) | 6.24 | 7.87 | 4.68 | 92.3 | 6,760.0 (24/24) | 3,707,653,567 | 9.70 |
| [repeattext](testdata/bench/results/linux-amd64-v63-repeattext.json) | Ownership | 1.64 (1.615–1.655) | 1.95 | 3.35 | 1.44 | 86.1 | 92.0 (24/24) | 11,542,343,344 | 7.98 |
| [helperbatch](testdata/bench/results/linux-amd64-v63-helperbatch.json) | Ordinary | 60.66 (60.226–61.032) | 66.42 | 75.27 | 60.14 | 99.2 | 1,916.0 (24/24) | 1,659,540,942 | 8.56 |
| [helperbatch](testdata/bench/results/linux-amd64-v63-helperbatch.json) | Stock | 60.60 (60.262–61.096) | 71.27 | 101.75 | 60.09 | 97.7 | 1,916.0 (24/24) | 1,661,049,110 | 10.09 |
| [helperbatch](testdata/bench/results/linux-amd64-v63-helperbatch.json) | Ownership | 30.49 (30.287–30.620) | 35.33 | 44.85 | 30.19 | 97.6 | 558.0 (24/24) | 3,301,828,494 | 9.02 |
| [parallel4](testdata/bench/results/linux-amd64-v63-parallel4.json) | Ordinary | 40.12 (39.784–40.270) | 44.69 | 70.89 | 39.64 | 98.2 | 1,666.0 (24/24) | 1,595,162,550 | 8.91 |
| [parallel4](testdata/bench/results/linux-amd64-v63-parallel4.json) | Stock | 39.90 (39.659–40.325) | 47.02 | 55.28 | 39.40 | 98.1 | 1,668.0 (24/24) | 1,604,114,011 | 10.23 |
| [parallel4](testdata/bench/results/linux-amd64-v63-parallel4.json) | Ownership | 19.27 (19.089–19.461) | 22.20 | 40.07 | 19.05 | 96.8 | 128.0 (24/24) | 3,320,627,436 | 9.20 |
| [threadrelay](testdata/bench/results/linux-amd64-v63-threadrelay.json) | Ordinary | 6.19 (6.123–6.287) | 7.32 | 9.00 | 5.90 | 95.2 | 1,664.0 (24/24) | 21,180,766 | 9.91 |
| [threadrelay](testdata/bench/results/linux-amd64-v63-threadrelay.json) | Stock | 6.21 (6.154–6.287) | 7.08 | 8.54 | 5.90 | 95.1 | 1,664.0 (24/24) | 21,102,915 | 10.89 |
| [threadrelay](testdata/bench/results/linux-amd64-v63-threadrelay.json) | Ownership | 3.31 (3.287–3.345) | 4.03 | 4.72 | 3.11 | 94.0 | 128.0 (24/24) | 39,625,051 | 10.50 |

On this host, ownership reduced median process time by 16% to 68% across these ten workloads relative to ordinary Go. Median CPU time, sampled peak RSS and p99 process time also fell in every case. The RSS sampler captured at least 23 of 24 launches in every group. Interpret individual tails cautiously. For example, the byte-identical ordinary and stock caller-buffer binaries had similar medians of 5.43 and 5.39 ms, but p99 values of 42.58 and 9.19 ms.

Every checked binary was smaller and linked faster. Compiling the main package took longer in nine cases. The largest increase was for the caller-buffer copy, from 10.37 to 13.40 ms (29.2%). Its median process time fell to 2.87 ms. These measurements include startup and apply to the restricted runtime.

With ownership disabled, the median relative differences from stock Go were −0.2% for process time, −10.5% for compiler time, +1.9% for compiler peak memory and −1.2% for linker time. Differences between installed toolchains require a matched bootstrap comparison before attributing changes to the compiler patch.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| copybuffer | Ordinary | 10.37 | 10.04 | 20,880.0 | 68.05 | 66.64 | 46,108.0 | 1,911,866 |
| copybuffer | Stock | 11.40 | 10.79 | 20,494.0 | 68.64 | 67.36 | 45,736.0 | 1,911,866 |
| copybuffer | Ownership | 13.40 | 12.99 | 22,568.0 | 24.20 | 23.19 | 32,048.0 | 60,680 |
| copyio | Ordinary | 10.15 | 9.75 | 20,252.0 | 69.52 | 68.04 | 46,180.0 | 1,912,169 |
| copyio | Stock | 11.31 | 10.56 | 20,272.0 | 69.46 | 68.22 | 45,896.0 | 1,912,169 |
| copyio | Ownership | 12.83 | 12.41 | 22,356.0 | 24.71 | 23.60 | 32,230.0 | 60,431 |
| repeatjoin | Ordinary | 8.64 | 8.40 | 20,682.0 | 63.95 | 62.68 | 44,864.0 | 1,909,710 |
| repeatjoin | Stock | 10.05 | 9.44 | 20,568.0 | 64.82 | 63.29 | 45,548.0 | 1,909,710 |
| repeatjoin | Ownership | 9.86 | 9.55 | 21,792.0 | 25.28 | 24.41 | 33,376.0 | 109,100 |
| readloop | Ordinary | 10.51 | 10.21 | 20,724.0 | 67.39 | 66.15 | 45,960.0 | 1,908,464 |
| readloop | Stock | 11.50 | 10.90 | 20,234.0 | 68.18 | 66.66 | 45,738.0 | 1,908,464 |
| readloop | Ownership | 11.39 | 11.04 | 21,824.0 | 23.58 | 22.59 | 31,402.0 | 42,304 |
| entryupdate | Ordinary | 9.17 | 8.90 | 20,154.0 | 61.59 | 60.40 | 43,654.0 | 1,903,859 |
| entryupdate | Stock | 10.27 | 9.70 | 19,940.0 | 62.47 | 61.20 | 43,406.0 | 1,903,859 |
| entryupdate | Ownership | 9.46 | 9.20 | 21,850.0 | 23.54 | 22.74 | 32,694.0 | 75,694 |
| fields | Ordinary | 8.65 | 8.43 | 20,454.0 | 68.02 | 66.74 | 48,148.0 | 1,922,521 |
| fields | Stock | 9.63 | 9.08 | 20,216.0 | 69.38 | 67.93 | 47,796.0 | 1,922,521 |
| fields | Ownership | 8.74 | 8.50 | 21,524.0 | 22.62 | 21.68 | 31,576.0 | 49,298 |
| repeattext | Ordinary | 8.54 | 8.29 | 20,656 | 66.27 | 65.12 | 48,180.0 | 1,914,955 |
| repeattext | Stock | 9.70 | 9.13 | 20,104.0 | 66.61 | 65.30 | 47,426.0 | 1,914,955 |
| repeattext | Ownership | 7.98 | 7.70 | 21,376.0 | 23.26 | 22.26 | 32,420.0 | 67,854 |
| helperbatch | Ordinary | 8.56 | 8.22 | 20,002.0 | 61.65 | 60.43 | 43,426.0 | 1,892,067 |
| helperbatch | Stock | 10.09 | 9.50 | 19,648.0 | 62.56 | 61.16 | 43,392.0 | 1,892,067 |
| helperbatch | Ownership | 9.02 | 8.67 | 21,600.0 | 24.71 | 23.69 | 33,416.0 | 108,728 |
| parallel4 | Ordinary | 8.91 | 8.58 | 20,074.0 | 64.04 | 62.65 | 43,732.0 | 1,891,939 |
| parallel4 | Stock | 10.23 | 9.67 | 19,624.0 | 64.58 | 63.37 | 43,522.0 | 1,891,939 |
| parallel4 | Ownership | 9.20 | 8.80 | 21,580.0 | 25.62 | 24.69 | 33,532.0 | 108,712 |
| threadrelay | Ordinary | 9.91 | 9.63 | 20,298.0 | 64.44 | 63.16 | 43,392.0 | 1,892,597 |
| threadrelay | Stock | 10.89 | 10.29 | 19,848.0 | 65.95 | 64.51 | 44,160.0 | 1,892,597 |
| threadrelay | Ownership | 10.50 | 10.16 | 22,180.0 | 25.20 | 24.18 | 33,442.0 | 110,255 |

```sh
for w in copybuffer copyio repeatjoin readloop entryupdate fields repeattext helperbatch parallel4 threadrelay
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204 --sampler-cpu 1
done
```

The [stream copy](testdata/bench/copyio/main.go) counts 16,777,216 bytes per invocation. Each full buffer contains a byte permutation repeated 128 times. The [writer workload](testdata/bench/textsink/main.go) counts 65,536 calls with equal numbers of direct string writes and writes through an independent byte slice. The other workloads exercise readers, argument forwarding, map updates, parsing, repeated strings, batches and worker threads.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. After each spawn the sampler moves to CPU 1 while the child stays on CPU 4. Earlier runs with both processes pinned to the same CPU could observe only the launch of a short workload. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [copyio](testdata/bench/results/linux-amd64-v62-copyio.json) | Ordinary | 13.12 (13.023–13.268) | 15.62 | 18.73 | 12.71 | 96.5 | 2,206.0 (24/24) | 1,278,312,530 | 10.83 |
| [copyio](testdata/bench/results/linux-amd64-v62-copyio.json) | Stock | 13.31 (13.151–13.536) | 16.52 | 45.57 | 12.84 | 90.5 | 2,208.0 (24/24) | 1,260,333,255 | 11.80 |
| [copyio](testdata/bench/results/linux-amd64-v62-copyio.json) | Ownership | 10.88 (10.775–10.960) | 14.24 | 16.71 | 10.62 | 95.3 | 72.0 (24/24) | 1,541,364,836 | 12.87 |
| [textsink](testdata/bench/results/linux-amd64-v62-textsink.json) | Ordinary | 3.13 (3.080–3.184) | 4.52 | 6.28 | 2.76 | 88.5 | 3,752 (23/24) | 20,963,282 | 11.83 |
| [textsink](testdata/bench/results/linux-amd64-v62-textsink.json) | Stock | 3.14 (3.091–3.195) | 5.09 | 6.97 | 2.78 | 88.8 | 3,742.0 (24/24) | 20,891,201 | 12.82 |
| [textsink](testdata/bench/results/linux-amd64-v62-textsink.json) | Ownership | 0.89 (0.870–0.920) | 1.31 | 1.97 | 0.69 | 77.6 | 32.0 (24/24) | 73,804,503 | 13.16 |
| [readloop](testdata/bench/results/linux-amd64-v62-readloop.json) | Ordinary | 6.83 (6.743–6.884) | 8.40 | 13.97 | 6.48 | 91.7 | 1,676.0 (24/24) | 153,519,991 | 11.30 |
| [readloop](testdata/bench/results/linux-amd64-v62-readloop.json) | Stock | 6.85 (6.794–6.936) | 8.44 | 10.50 | 6.52 | 94.7 | 1,676 (23/24) | 153,039,042 | 12.27 |
| [readloop](testdata/bench/results/linux-amd64-v62-readloop.json) | Ownership | 4.14 (4.086–4.201) | 6.06 | 8.84 | 3.92 | 93.3 | 24 (23/24) | 253,384,498 | 12.53 |
| [interfaceparams](testdata/bench/results/linux-amd64-v62-interfaceparams.json) | Ordinary | 6.71 (6.639–6.748) | 8.07 | 8.70 | 6.35 | 94.9 | 1,676.0 (24/24) | 156,324,994 | 10.66 |
| [interfaceparams](testdata/bench/results/linux-amd64-v62-interfaceparams.json) | Stock | 6.66 (6.596–6.747) | 9.24 | 12.71 | 6.35 | 91.8 | 1,680.0 (24/24) | 157,521,623 | 11.40 |
| [interfaceparams](testdata/bench/results/linux-amd64-v62-interfaceparams.json) | Ownership | 4.74 (4.684–4.783) | 5.81 | 6.95 | 4.53 | 95.4 | 20.0 (24/24) | 221,083,676 | 11.13 |
| [entryupdate](testdata/bench/results/linux-amd64-v62-entryupdate.json) | Ordinary | 4.22 (4.163–4.270) | 5.67 | 49.32 | 3.86 | 83.5 | 3,300.0 (24/24) | 15,547,046 | 10.55 |
| [entryupdate](testdata/bench/results/linux-amd64-v62-entryupdate.json) | Stock | 4.20 (4.126–4.247) | 6.22 | 7.99 | 3.82 | 91.2 | 3,292 (23/24) | 15,610,189 | 11.31 |
| [entryupdate](testdata/bench/results/linux-amd64-v62-entryupdate.json) | Ownership | 2.39 (2.338–2.413) | 3.38 | 4.30 | 2.16 | 91.4 | 84.0 (24/24) | 27,471,910 | 11.00 |
| [fields](testdata/bench/results/linux-amd64-v62-fields.json) | Ordinary | 2.43 (2.358–2.496) | 3.60 | 4.47 | 2.08 | 86.5 | 1,700.0 (24/24) | 27,015,301 | 11.05 |
| [fields](testdata/bench/results/linux-amd64-v62-fields.json) | Stock | 2.45 (2.342–2.506) | 4.00 | 4.50 | 2.10 | 78.2 | 1,700.0 (24/24) | 26,788,647 | 11.93 |
| [fields](testdata/bench/results/linux-amd64-v62-fields.json) | Ownership | 1.44 (1.415–1.464) | 2.66 | 3.26 | 1.21 | 83.7 | 20.0 (24/24) | 45,531,505 | 11.12 |
| [repeattext](testdata/bench/results/linux-amd64-v62-repeattext.json) | Ordinary | 5.58 (5.490–5.659) | 8.57 | 34.21 | 5.15 | 89.5 | 6,732.0 (24/24) | 3,383,681,294 | 9.77 |
| [repeattext](testdata/bench/results/linux-amd64-v62-repeattext.json) | Stock | 5.61 (5.511–5.707) | 8.14 | 57.21 | 5.15 | 84.2 | 6,730.0 (24/24) | 3,363,406,007 | 10.72 |
| [repeattext](testdata/bench/results/linux-amd64-v62-repeattext.json) | Ownership | 1.72 (1.692–1.747) | 2.15 | 3.87 | 1.51 | 86.5 | 92.0 (24/24) | 10,985,906,063 | 9.18 |
| [helperbatch](testdata/bench/results/linux-amd64-v62-helperbatch.json) | Ordinary | 64.38 (63.859–64.791) | 75.48 | 126.49 | 63.83 | 96.9 | 1,916.0 (24/24) | 1,563,528,161 | 9.71 |
| [helperbatch](testdata/bench/results/linux-amd64-v62-helperbatch.json) | Stock | 64.50 (64.035–64.988) | 72.50 | 113.48 | 63.90 | 98.1 | 1,920.0 (24/24) | 1,560,617,227 | 11.06 |
| [helperbatch](testdata/bench/results/linux-amd64-v62-helperbatch.json) | Ownership | 32.13 (31.941–32.518) | 37.03 | 44.39 | 31.83 | 97.4 | 552.0 (24/24) | 3,133,123,542 | 10.14 |
| [parallel4](testdata/bench/results/linux-amd64-v62-parallel4.json) | Ordinary | 40.85 (40.664–41.066) | 48.34 | 55.37 | 40.36 | 98.0 | 1,676.0 (24/24) | 1,566,840,830 | 9.49 |
| [parallel4](testdata/bench/results/linux-amd64-v62-parallel4.json) | Stock | 40.68 (40.415–41.004) | 49.43 | 59.70 | 40.14 | 97.4 | 1,676.0 (24/24) | 1,573,323,184 | 10.75 |
| [parallel4](testdata/bench/results/linux-amd64-v62-parallel4.json) | Ownership | 19.56 (19.393–19.752) | 22.30 | 32.19 | 19.28 | 97.3 | 124.0 (24/24) | 3,271,823,645 | 9.79 |
| [threadrelay](testdata/bench/results/linux-amd64-v62-threadrelay.json) | Ordinary | 6.36 (6.322–6.399) | 7.49 | 12.81 | 6.04 | 95.1 | 1,664.0 (24/24) | 20,619,134 | 10.69 |
| [threadrelay](testdata/bench/results/linux-amd64-v62-threadrelay.json) | Stock | 6.41 (6.346–6.493) | 7.89 | 9.90 | 6.09 | 93.8 | 1,664.0 (24/24) | 20,450,527 | 11.41 |
| [threadrelay](testdata/bench/results/linux-amd64-v62-threadrelay.json) | Ownership | 3.43 (3.393–3.477) | 4.32 | 5.83 | 3.21 | 94.1 | 128.0 (24/24) | 38,160,537 | 11.12 |

On this host, ownership reduced median process time by 17% to 72% relative to ordinary Go across the ten workloads. Median CPU time, p99 elapsed time and sampled RSS were also lower in each case. The sampler observed at least 23 of 24 launches in every group. The 16 MiB stream copy went from 13.12 to 10.88 ms at the median and from 18.73 to 16.71 ms at p99.

All ten ownership executables were smaller and linked faster. The main package took longer to compile in nine cases. Stream copying showed the largest increase, from 10.83 to 12.87 ms (18.8%). These numbers describe small programs on a restricted runtime.

With the flag off, all ordinary executables matched stock Go. Across workloads, the median relative difference in compilation time was −7.8% and the difference in link time was −0.9%. The corresponding sampled peak memory differences were +1.4% for the compiler and +0.6% for the linker. The timings compare a local toolchain build with an installed distribution. A matched bootstrap and repeat runs are needed to attribute differences to the compiler changes.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| copyio | Ordinary | 10.83 | 10.29 | 20,318.0 | 75.94 | 74.53 | 45,972.0 | 1,912,169 |
| copyio | Stock | 11.80 | 10.93 | 20,292.0 | 78.34 | 76.26 | 45,778.0 | 1,912,169 |
| copyio | Ownership | 12.87 | 12.25 | 22,084.0 | 28.14 | 26.91 | 32,336.0 | 55,582 |
| textsink | Ordinary | 11.83 | 11.29 | 20,856.0 | 77.24 | 75.65 | 45,976.0 | 1,912,146 |
| textsink | Stock | 12.82 | 11.94 | 20,776.0 | 76.36 | 74.71 | 45,760.0 | 1,912,146 |
| textsink | Ownership | 13.16 | 12.56 | 22,208.0 | 27.08 | 25.90 | 32,034.0 | 55,865 |
| readloop | Ordinary | 11.30 | 10.86 | 20,846.0 | 73.12 | 71.75 | 45,868.0 | 1,908,464 |
| readloop | Stock | 12.27 | 11.53 | 20,174.0 | 73.71 | 72.36 | 45,964.0 | 1,908,464 |
| readloop | Ownership | 12.53 | 11.96 | 22,018.0 | 25.33 | 24.27 | 31,456.0 | 42,304 |
| interfaceparams | Ordinary | 10.66 | 10.23 | 20,340.0 | 71.18 | 69.78 | 45,996.0 | 1,908,331 |
| interfaceparams | Stock | 11.40 | 10.77 | 20,126.0 | 71.85 | 70.57 | 45,724.0 | 1,908,331 |
| interfaceparams | Ownership | 11.13 | 10.69 | 21,726.0 | 24.92 | 23.78 | 31,720.0 | 42,066 |
| entryupdate | Ordinary | 10.55 | 10.10 | 20,350.0 | 69.91 | 68.26 | 43,476.0 | 1,903,859 |
| entryupdate | Stock | 11.31 | 10.57 | 20,006.0 | 70.63 | 69.29 | 43,532.0 | 1,903,859 |
| entryupdate | Ownership | 11.00 | 10.56 | 21,792.0 | 26.07 | 25.07 | 32,534.0 | 75,694 |
| fields | Ordinary | 11.05 | 10.45 | 20,372.0 | 87.40 | 85.84 | 47,972.0 | 1,922,521 |
| fields | Stock | 11.93 | 11.02 | 20,190.0 | 90.45 | 88.30 | 47,568.0 | 1,922,521 |
| fields | Ownership | 11.12 | 10.51 | 21,450.0 | 30.06 | 28.87 | 31,698.0 | 49,298 |
| repeattext | Ordinary | 9.77 | 9.35 | 20,494.0 | 75.62 | 74.02 | 48,026.0 | 1,914,955 |
| repeattext | Stock | 10.72 | 10.03 | 20,126.0 | 77.08 | 75.61 | 47,488.0 | 1,914,955 |
| repeattext | Ownership | 9.18 | 8.72 | 21,228.0 | 25.97 | 24.93 | 32,436.0 | 67,846 |
| helperbatch | Ordinary | 9.71 | 9.23 | 19,878.0 | 69.56 | 68.23 | 43,610.0 | 1,892,067 |
| helperbatch | Stock | 11.06 | 10.33 | 19,648.0 | 69.81 | 68.29 | 43,274.0 | 1,892,067 |
| helperbatch | Ownership | 10.14 | 9.62 | 21,452.0 | 27.28 | 26.11 | 33,462.0 | 104,203 |
| parallel4 | Ordinary | 9.49 | 9.05 | 19,912.0 | 67.45 | 66.12 | 43,564.0 | 1,891,939 |
| parallel4 | Stock | 10.75 | 10.04 | 19,626.0 | 67.54 | 65.97 | 43,284.0 | 1,891,939 |
| parallel4 | Ownership | 9.79 | 9.31 | 21,390.0 | 26.75 | 25.71 | 33,358.0 | 104,251 |
| threadrelay | Ordinary | 10.69 | 10.23 | 20,200.0 | 67.45 | 66.14 | 43,672.0 | 1,892,597 |
| threadrelay | Stock | 11.41 | 10.65 | 19,872.0 | 69.36 | 67.76 | 43,452.0 | 1,892,597 |
| threadrelay | Ownership | 11.12 | 10.66 | 21,998.0 | 26.52 | 25.45 | 33,496.0 | 109,906 |

```sh
for w in copyio textsink readloop interfaceparams entryupdate fields repeattext helperbatch parallel4 threadrelay
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204 --sampler-cpu 1
done
```

The [map update workload](testdata/bench/entryupdate/main.go) counts 65,536 assignments to 256 keys. Each replacement uses the old record to compute both the key and the new record. The [field parser](testdata/bench/fields/main.go) counts 65,536 records split twice each. [Text repetition](testdata/bench/repeattext/main.go) counts the bytes repeated before cloning. The other workloads exercise pointer maps, partially completed assignments, batches of arithmetic, parallel work, thread handoff, receiver calls and integer maps.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [entryupdate](testdata/bench/results/linux-amd64-v61-entryupdate.json) | Ordinary | 3.95 (3.880–3.995) | 5.02 | 13.79 | 3.63 | 86.6 | 3,274.0 (24/24) | 16,611,966 | 9.40 |
| [entryupdate](testdata/bench/results/linux-amd64-v61-entryupdate.json) | Stock | 3.91 (3.889–3.946) | 4.44 | 7.12 | 3.60 | 92.0 | 3,234.0 (24/24) | 16,756,118 | 10.43 |
| [entryupdate](testdata/bench/results/linux-amd64-v61-entryupdate.json) | Ownership | 2.22 (2.206–2.237) | 2.70 | 4.06 | 2.02 | 90.6 | 4.0 (24/24) | 29,552,596 | 9.94 |
| [fields](testdata/bench/results/linux-amd64-v61-fields.json) | Ordinary | 2.15 (2.101–2.167) | 2.66 | 4.11 | 1.87 | 87.3 | 1,700.0 (24/24) | 30,531,072 | 8.97 |
| [fields](testdata/bench/results/linux-amd64-v61-fields.json) | Stock | 2.14 (2.119–2.176) | 2.60 | 5.76 | 1.87 | 84.9 | 1,700.0 (24/24) | 30,588,372 | 9.90 |
| [fields](testdata/bench/results/linux-amd64-v61-fields.json) | Ownership | 1.28 (1.265–1.297) | 1.64 | 2.21 | 1.09 | 85.2 | 4.0 (24/24) | 51,386,598 | 9.01 |
| [repeattext](testdata/bench/results/linux-amd64-v61-repeattext.json) | Ordinary | 5.10 (5.040–5.147) | 6.13 | 23.33 | 4.71 | 91.2 | 5,586.0 (24/24) | 3,697,226,354 | 8.65 |
| [repeattext](testdata/bench/results/linux-amd64-v61-repeattext.json) | Stock | 5.13 (5.078–5.199) | 6.82 | 11.62 | 4.73 | 89.8 | 6,390.0 (24/24) | 3,676,226,766 | 9.74 |
| [repeattext](testdata/bench/results/linux-amd64-v61-repeattext.json) | Ownership | 1.64 (1.627–1.656) | 1.93 | 2.76 | 1.45 | 87.7 | 4.0 (24/24) | 11,506,228,270 | 8.07 |
| [pointermap](testdata/bench/results/linux-amd64-v61-pointermap.json) | Ordinary | 2.48 (2.444–2.511) | 3.19 | 5.71 | 2.19 | 82.3 | 2,212.0 (24/24) | 26,385,898 | 8.33 |
| [pointermap](testdata/bench/results/linux-amd64-v61-pointermap.json) | Stock | 2.48 (2.450–2.525) | 3.03 | 4.59 | 2.19 | 84.2 | 2,216.0 (24/24) | 26,411,568 | 9.70 |
| [pointermap](testdata/bench/results/linux-amd64-v61-pointermap.json) | Ownership | 1.62 (1.608–1.646) | 2.04 | 2.33 | 1.44 | 88.6 | 72.0 (24/24) | 40,336,610 | 8.75 |
| [partial](testdata/bench/results/linux-amd64-v61-partial.json) | Ordinary | 10.48 (10.408–10.591) | 15.22 | 21.50 | 10.15 | 94.7 | 2,356.0 (24/24) | 6,250,454 | 9.14 |
| [partial](testdata/bench/results/linux-amd64-v61-partial.json) | Stock | 10.49 (10.443–10.591) | 12.23 | 17.98 | 10.16 | 92.5 | 2,360.0 (24/24) | 6,244,927 | 10.43 |
| [partial](testdata/bench/results/linux-amd64-v61-partial.json) | Ownership | 3.78 (3.741–3.791) | 4.51 | 5.97 | 3.57 | 94.7 | 24.0 (24/24) | 17,359,822 | 9.55 |
| [helperbatch](testdata/bench/results/linux-amd64-v61-helperbatch.json) | Ordinary | 63.40 (62.785–63.988) | 80.73 | 125.75 | 62.81 | 97.2 | 1,916.0 (24/24) | 1,587,717,907 | 9.38 |
| [helperbatch](testdata/bench/results/linux-amd64-v61-helperbatch.json) | Stock | 63.98 (63.162–64.316) | 81.81 | 119.35 | 63.32 | 97.2 | 1,916.0 (24/24) | 1,573,274,834 | 10.95 |
| [helperbatch](testdata/bench/results/linux-amd64-v61-helperbatch.json) | Ownership | 31.94 (31.554–32.279) | 38.54 | 80.20 | 31.59 | 97.1 | 552.0 (24/24) | 3,152,052,791 | 9.63 |
| [parallel4](testdata/bench/results/linux-amd64-v61-parallel4.json) | Ordinary | 43.24 (42.577–43.508) | 52.96 | 97.32 | 42.65 | 97.2 | 1,676.0 (24/24) | 1,480,140,618 | 10.07 |
| [parallel4](testdata/bench/results/linux-amd64-v61-parallel4.json) | Stock | 43.47 (42.768–44.121) | 58.13 | 91.36 | 42.86 | 96.7 | 1,676.0 (24/24) | 1,472,437,189 | 11.80 |
| [parallel4](testdata/bench/results/linux-amd64-v61-parallel4.json) | Ownership | 20.76 (20.516–21.080) | 26.76 | 32.59 | 20.50 | 97.8 | 124.0 (24/24) | 3,082,251,074 | 10.37 |
| [threadrelay](testdata/bench/results/linux-amd64-v61-threadrelay.json) | Ordinary | 6.65 (6.561–6.781) | 8.96 | 11.94 | 6.27 | 94.2 | 1,664.0 (24/24) | 19,700,144 | 11.74 |
| [threadrelay](testdata/bench/results/linux-amd64-v61-threadrelay.json) | Stock | 6.67 (6.592–6.747) | 9.12 | 10.16 | 6.33 | 94.2 | 1,664.0 (24/24) | 19,640,448 | 12.84 |
| [threadrelay](testdata/bench/results/linux-amd64-v61-threadrelay.json) | Ownership | 3.57 (3.527–3.670) | 5.75 | 7.26 | 3.34 | 94.2 | 128.0 (24/24) | 36,673,627 | 12.10 |
| [meters](testdata/bench/results/linux-amd64-v61-meters.json) | Ordinary | 12.20 (12.098–12.396) | 16.48 | 24.61 | 11.78 | 92.4 | 1,744.0 (24/24) | 5,370,592 | 13.14 |
| [meters](testdata/bench/results/linux-amd64-v61-meters.json) | Stock | 12.18 (12.080–12.265) | 15.67 | 22.25 | 11.78 | 96.5 | 1,744.0 (24/24) | 5,379,234 | 14.65 |
| [meters](testdata/bench/results/linux-amd64-v61-meters.json) | Ownership | 7.11 (7.058–7.191) | 9.61 | 11.69 | 6.87 | 96.7 | 168.0 (24/24) | 9,221,741 | 12.71 |
| [intmap](testdata/bench/results/linux-amd64-v61-intmap.json) | Ordinary | 4.88 (4.839–4.922) | 5.97 | 6.71 | 4.57 | 93.5 | 1,704.0 (24/24) | 26,966,504 | 8.54 |
| [intmap](testdata/bench/results/linux-amd64-v61-intmap.json) | Stock | 4.88 (4.847–4.950) | 5.95 | 7.73 | 4.58 | 93.3 | 1,704.0 (24/24) | 26,957,985 | 10.04 |
| [intmap](testdata/bench/results/linux-amd64-v61-intmap.json) | Ownership | 1.46 (1.438–1.484) | 1.86 | 3.72 | 1.26 | 86.5 | 4.0 (24/24) | 90,052,443 | 8.80 |

On this host, v61 reduced median process and CPU time in all ten workloads relative to ordinary Go. Median process time fell by 35% to 70%. Each p99 fell as well. In the repetition and cloning workload the median fell from 5.10 to 1.64 ms and p99 from 23.33 to 2.76 ms. The v60 ownership run had a 7.14 ms median. Timing and release traces are consistent with the removal of repeated mappings for the clone, though the changes between revisions extend beyond that optimization.

The main package took longer to compile in 8 of ten workloads. The largest relative increase was 5.7% for map updates. All ten linked faster and produced smaller binaries. These programs use a limited runtime and do not represent general Go applications.

The 4 KiB sampled RSS medians for several short processes are too low to represent their working sets. A sampler pinned to the same CPU as the program can miss most of the run. Use the repeated-work checkpoints above for evidence about resident growth.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| entryupdate | Ordinary | 9.40 | 9.15 | 20,498.0 | 63.27 | 62.10 | 43,498.0 | 1,903,859 |
| entryupdate | Stock | 10.43 | 9.85 | 19,974.0 | 63.52 | 62.37 | 43,664.0 | 1,903,859 |
| entryupdate | Ownership | 9.94 | 9.62 | 21,796.0 | 23.63 | 22.68 | 32,628.0 | 75,694 |
| fields | Ordinary | 8.97 | 8.67 | 20,436.0 | 70.53 | 69.36 | 47,548.0 | 1,922,521 |
| fields | Stock | 9.90 | 9.35 | 20,208.0 | 71.50 | 70.02 | 47,488.0 | 1,922,521 |
| fields | Ownership | 9.01 | 8.71 | 21,550.0 | 23.28 | 22.32 | 31,630.0 | 49,298 |
| repeattext | Ordinary | 8.65 | 8.37 | 20,598.0 | 66.39 | 64.98 | 47,650.0 | 1,914,955 |
| repeattext | Stock | 9.74 | 9.19 | 20,086.0 | 67.50 | 65.91 | 47,274.0 | 1,914,955 |
| repeattext | Ownership | 8.07 | 7.78 | 21,334.0 | 23.19 | 22.30 | 32,480.0 | 67,846 |
| pointermap | Ordinary | 8.33 | 8.06 | 20,170.0 | 64.82 | 63.55 | 43,678.0 | 1,903,256 |
| pointermap | Stock | 9.70 | 9.15 | 19,792.0 | 65.93 | 64.58 | 43,336.0 | 1,903,256 |
| pointermap | Ownership | 8.75 | 8.48 | 21,668.0 | 23.54 | 22.60 | 32,664.0 | 74,902 |
| partial | Ordinary | 9.14 | 8.84 | 20,524.0 | 65.27 | 64.06 | 43,710.0 | 1,892,145 |
| partial | Stock | 10.43 | 9.84 | 20,018.0 | 65.56 | 64.11 | 43,564.0 | 1,892,145 |
| partial | Ownership | 9.55 | 9.19 | 22,394.0 | 23.13 | 22.19 | 32,570.0 | 50,290 |
| helperbatch | Ordinary | 9.38 | 8.94 | 19,998.0 | 68.43 | 67.25 | 43,432.0 | 1,892,067 |
| helperbatch | Stock | 10.95 | 10.19 | 19,648.0 | 69.53 | 68.08 | 43,742.0 | 1,892,067 |
| helperbatch | Ownership | 9.63 | 9.18 | 21,482.0 | 26.93 | 25.91 | 33,462.0 | 104,283 |
| parallel4 | Ordinary | 10.07 | 9.58 | 20,068.0 | 76.31 | 74.47 | 44,088.0 | 1,891,939 |
| parallel4 | Stock | 11.80 | 10.95 | 19,636.0 | 76.59 | 74.95 | 43,802.0 | 1,891,939 |
| parallel4 | Ownership | 10.37 | 9.85 | 21,472.0 | 29.67 | 28.66 | 33,256.0 | 104,203 |
| threadrelay | Ordinary | 11.74 | 11.21 | 20,402.0 | 80.20 | 78.51 | 44,808.0 | 1,892,597 |
| threadrelay | Stock | 12.84 | 11.87 | 19,850.0 | 80.19 | 78.63 | 43,572.0 | 1,892,597 |
| threadrelay | Ownership | 12.10 | 11.67 | 22,486.0 | 30.46 | 29.28 | 33,336.0 | 109,858 |
| meters | Ordinary | 13.14 | 12.71 | 21,360.0 | 82.89 | 81.16 | 52,300.0 | 1,945,148 |
| meters | Stock | 14.65 | 13.74 | 20,836.0 | 83.36 | 81.82 | 52,244.0 | 1,945,148 |
| meters | Ownership | 12.71 | 12.15 | 22,526.0 | 29.45 | 28.43 | 33,300.0 | 128,934 |
| intmap | Ordinary | 8.54 | 8.21 | 20,218.0 | 68.87 | 67.47 | 43,646.0 | 1,903,137 |
| intmap | Stock | 10.04 | 9.29 | 19,752.0 | 69.58 | 68.40 | 43,344.0 | 1,903,137 |
| intmap | Ownership | 8.80 | 8.44 | 21,562.0 | 26.03 | 24.98 | 32,294.0 | 63,625 |

```sh
for w in entryupdate fields repeattext pointermap partial helperbatch parallel4 threadrelay meters intmap
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204
done
```

The [partial assignment workload](testdata/bench/partial/main.go) counts 65,536 attempted assignments. The [helper batches](testdata/bench/helperbatch/main.go) count 96 jobs of 1,048,576 additions each. [Text repetition](testdata/bench/repeattext/main.go) counts bytes in the 1,024 repeated strings, before cloning the results. The remaining workloads measure computation, worker reuse, heap transfers across threads, small channel payloads, list traversal and integer keys.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [partial](testdata/bench/results/linux-amd64-v60-partial.json) | Ordinary | 10.75 (10.592–10.955) | 14.96 | 21.79 | 10.40 | 95.2 | 2,356.0 (24/24) | 6,099,015 | 9.22 |
| [partial](testdata/bench/results/linux-amd64-v60-partial.json) | Stock | 10.63 (10.532–10.745) | 13.78 | 22.32 | 10.28 | 95.1 | 2,356.0 (24/24) | 6,165,933 | 10.82 |
| [partial](testdata/bench/results/linux-amd64-v60-partial.json) | Ownership | 3.77 (3.744–3.817) | 4.65 | 5.23 | 3.57 | 94.4 | 24.0 (24/24) | 17,360,686 | 9.54 |
| [helperbatch](testdata/bench/results/linux-amd64-v60-helperbatch.json) | Ordinary | 60.96 (60.629–61.349) | 70.96 | 86.26 | 60.40 | 98.2 | 1,916.0 (24/24) | 1,651,336,071 | 8.67 |
| [helperbatch](testdata/bench/results/linux-amd64-v60-helperbatch.json) | Stock | 61.00 (60.655–61.385) | 72.74 | 83.46 | 60.53 | 98.7 | 1,916.0 (24/24) | 1,650,215,695 | 10.46 |
| [helperbatch](testdata/bench/results/linux-amd64-v60-helperbatch.json) | Ownership | 30.43 (30.303–30.775) | 35.70 | 48.53 | 30.18 | 98.5 | 552.0 (24/24) | 3,308,275,952 | 9.16 |
| [repeattext](testdata/bench/results/linux-amd64-v60-repeattext.json) | Ordinary | 5.17 (5.060–5.246) | 7.33 | 37.36 | 4.75 | 92.1 | 6,106.0 (24/24) | 3,652,322,308 | 8.66 |
| [repeattext](testdata/bench/results/linux-amd64-v60-repeattext.json) | Stock | 5.16 (5.063–5.263) | 6.85 | 23.27 | 4.75 | 91.9 | 6,582.0 (24/24) | 3,655,946,265 | 9.86 |
| [repeattext](testdata/bench/results/linux-amd64-v60-repeattext.json) | Ownership | 7.14 (7.075–7.202) | 9.11 | 16.95 | 6.93 | 96.6 | 88.0 (24/24) | 2,641,559,771 | 8.00 |
| [parallel4](testdata/bench/results/linux-amd64-v60-parallel4.json) | Ordinary | 39.90 (39.479–40.493) | 50.18 | 53.84 | 39.38 | 98.3 | 1,676.0 (24/24) | 1,603,890,718 | 9.32 |
| [parallel4](testdata/bench/results/linux-amd64-v60-parallel4.json) | Stock | 40.20 (39.715–40.538) | 47.95 | 59.20 | 39.68 | 98.3 | 1,676.0 (24/24) | 1,591,984,359 | 11.20 |
| [parallel4](testdata/bench/results/linux-amd64-v60-parallel4.json) | Ownership | 19.27 (19.124–19.436) | 24.03 | 27.41 | 19.02 | 97.8 | 124.0 (24/24) | 3,320,577,645 | 9.52 |
| [waves](testdata/bench/results/linux-amd64-v60-waves.json) | Ordinary | 81.80 (81.206–82.160) | 102.24 | 117.83 | 81.09 | 97.8 | 1,680.0 (24/24) | 820,414,613 | 10.57 |
| [waves](testdata/bench/results/linux-amd64-v60-waves.json) | Stock | 81.88 (81.199–82.520) | 97.09 | 119.40 | 81.27 | 98.7 | 1,680.0 (24/24) | 819,637,784 | 12.19 |
| [waves](testdata/bench/results/linux-amd64-v60-waves.json) | Ownership | 80.29 (79.878–80.644) | 92.04 | 120.27 | 79.93 | 98.4 | 132.0 (24/24) | 835,861,114 | 10.90 |
| [threadrelay](testdata/bench/results/linux-amd64-v60-threadrelay.json) | Ordinary | 6.25 (6.171–6.324) | 7.74 | 10.16 | 5.94 | 95.1 | 1,664.0 (24/24) | 20,961,676 | 9.96 |
| [threadrelay](testdata/bench/results/linux-amd64-v60-threadrelay.json) | Stock | 6.28 (6.214–6.332) | 7.59 | 11.52 | 5.96 | 95.1 | 1,664.0 (24/24) | 20,871,163 | 11.05 |
| [threadrelay](testdata/bench/results/linux-amd64-v60-threadrelay.json) | Ownership | 3.32 (3.295–3.360) | 4.09 | 5.11 | 3.12 | 93.7 | 128.0 (24/24) | 39,425,717 | 10.54 |
| [recordchan](testdata/bench/results/linux-amd64-v60-recordchan.json) | Ordinary | 6.03 (5.943–6.114) | 7.73 | 9.70 | 5.69 | 94.0 | 1,664.0 (24/24) | 10,877,320 | 9.60 |
| [recordchan](testdata/bench/results/linux-amd64-v60-recordchan.json) | Stock | 5.96 (5.842–6.052) | 8.04 | 11.14 | 5.64 | 94.7 | 1,664.0 (24/24) | 11,003,679 | 11.20 |
| [recordchan](testdata/bench/results/linux-amd64-v60-recordchan.json) | Ownership | 3.92 (3.876–3.967) | 4.89 | 6.06 | 3.71 | 94.3 | 96.0 (24/24) | 16,710,110 | 9.59 |
| [chain](testdata/bench/results/linux-amd64-v60-chain.json) | Ordinary | 46.59 (46.365–46.838) | 55.05 | 66.47 | 45.48 | 97.3 | 19,430.0 (24/24) | 22,505,991 | 8.20 |
| [chain](testdata/bench/results/linux-amd64-v60-chain.json) | Stock | 46.83 (46.485–47.232) | 56.42 | 60.86 | 45.81 | 97.7 | 19,388.0 (24/24) | 22,392,335 | 9.26 |
| [chain](testdata/bench/results/linux-amd64-v60-chain.json) | Ownership | 3.16 (3.118–3.207) | 4.13 | 5.10 | 2.94 | 93.4 | 8,296.0 (24/24) | 332,066,179 | 9.29 |
| [intmap](testdata/bench/results/linux-amd64-v60-intmap.json) | Ordinary | 4.94 (4.867–4.997) | 6.03 | 8.13 | 4.62 | 92.7 | 1,704.0 (24/24) | 26,620,753 | 8.39 |
| [intmap](testdata/bench/results/linux-amd64-v60-intmap.json) | Stock | 4.93 (4.874–4.973) | 5.86 | 6.60 | 4.62 | 93.8 | 1,704.0 (24/24) | 26,712,275 | 9.88 |
| [intmap](testdata/bench/results/linux-amd64-v60-intmap.json) | Ownership | 1.48 (1.456–1.502) | 1.89 | 2.66 | 1.28 | 87.4 | 4.0 (24/24) | 88,944,407 | 8.55 |

On this host v60 had lower median process times in 8 of nine workloads and lower median CPU times in 8. In the partial assignment test median wall time fell from 10.75 to 3.77 ms. The worker batches in `waves` had a smaller difference, 81.80 to 80.29 ms, and their p99 rose from 117.83 to 120.27 ms.

In the text repetition test the median rose from 5.17 to 7.14 ms and CPU time rose from 4.75 to 6.93 ms. Its p99 fell from 37.36 to 16.95 ms. The test includes both repetition and cloning. The sampler can miss most of a short process's resident pages, so the RSS readings alone cannot establish a memory budget.

The median compile time for the main package rose in 7 of nine cases. For example, the thread relay took 10.54 ms to compile in ownership mode and 9.96 ms in ordinary Go.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| partial | Ordinary | 9.22 | 8.90 | 20,210.0 | 66.57 | 65.43 | 43,672.0 | 1,892,145 |
| partial | Stock | 10.82 | 10.16 | 20,042.0 | 67.32 | 65.80 | 43,330.0 | 1,892,145 |
| partial | Ownership | 9.54 | 9.21 | 22,064.0 | 23.26 | 22.30 | 32,268.0 | 50,290 |
| helperbatch | Ordinary | 8.67 | 8.32 | 19,810.0 | 63.38 | 62.06 | 43,970.0 | 1,892,067 |
| helperbatch | Stock | 10.46 | 9.82 | 19,646.0 | 64.29 | 62.93 | 44,014.0 | 1,892,067 |
| helperbatch | Ownership | 9.16 | 8.79 | 21,318.0 | 25.18 | 24.19 | 33,434.0 | 104,283 |
| repeattext | Ordinary | 8.66 | 8.38 | 20,498.0 | 67.78 | 66.47 | 47,928.0 | 1,914,955 |
| repeattext | Stock | 9.86 | 9.30 | 20,058.0 | 68.02 | 66.93 | 47,678.0 | 1,914,955 |
| repeattext | Ownership | 8.00 | 7.73 | 21,224.0 | 23.43 | 22.50 | 32,192.0 | 67,670 |
| parallel4 | Ordinary | 9.32 | 8.96 | 19,828.0 | 68.53 | 67.11 | 43,968.0 | 1,891,939 |
| parallel4 | Stock | 11.20 | 10.44 | 19,628.0 | 68.97 | 67.51 | 43,930.0 | 1,891,939 |
| parallel4 | Ownership | 9.52 | 9.08 | 21,262.0 | 26.67 | 25.69 | 33,244.0 | 104,203 |
| waves | Ordinary | 10.57 | 10.11 | 20,052.0 | 66.17 | 64.86 | 44,046.0 | 1,892,760 |
| waves | Stock | 12.19 | 11.42 | 19,900.0 | 67.46 | 66.05 | 43,932.0 | 1,892,760 |
| waves | Ownership | 10.90 | 10.43 | 21,486.0 | 26.35 | 25.33 | 33,540.0 | 110,303 |
| threadrelay | Ordinary | 9.96 | 9.65 | 20,122.0 | 65.83 | 64.62 | 43,786.0 | 1,892,597 |
| threadrelay | Stock | 11.05 | 10.47 | 19,844.0 | 67.15 | 65.66 | 43,664.0 | 1,892,597 |
| threadrelay | Ownership | 10.54 | 10.18 | 21,960.0 | 25.79 | 24.72 | 33,710.0 | 109,858 |
| recordchan | Ordinary | 9.60 | 9.30 | 19,866.0 | 68.02 | 66.79 | 44,190.0 | 1,892,601 |
| recordchan | Stock | 11.20 | 10.50 | 19,668.0 | 68.58 | 67.57 | 43,722.0 | 1,892,601 |
| recordchan | Ownership | 9.59 | 9.28 | 21,380.0 | 26.63 | 25.64 | 33,502.0 | 108,535 |
| chain | Ordinary | 8.20 | 7.86 | 19,664.0 | 67.12 | 66.11 | 43,800.0 | 1,891,777 |
| chain | Stock | 9.26 | 8.66 | 19,458.0 | 68.95 | 67.61 | 44,070.0 | 1,891,777 |
| chain | Ownership | 9.29 | 8.93 | 21,140.0 | 24.07 | 23.10 | 32,486.0 | 56,697 |
| intmap | Ordinary | 8.39 | 8.06 | 20,034.0 | 66.10 | 64.75 | 43,532.0 | 1,903,137 |
| intmap | Stock | 9.88 | 9.27 | 19,748.0 | 67.39 | 65.57 | 43,334.0 | 1,903,137 |
| intmap | Ownership | 8.55 | 8.22 | 21,116.0 | 24.64 | 23.59 | 32,454.0 | 63,625 |

```sh
for w in partial helperbatch repeattext parallel4 waves threadrelay recordchan chain intmap
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204
done
```

The [list workload](testdata/bench/linkinit/main.go) extends an initialized list and consumes detached payloads. The same [append checks](pointerbatch.go) apply to a single initialized pointer and to batches.

Rust's [aggregate builder](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_build/src/builder/expr/into.rs#L619-L643) collects explicit fields in source order before assembling them in layout order. Here a keyed slice may likewise evaluate operands in a different order from their final indices. A separate Go constraint matters for expressions such as `[]*T{&T{n}, &T{increment()}}`. If the call changes `n`, evaluating each entire literal in a separate statement can change the value read by the first operand. The [compiler](initializednew.go) preserves the ordinary ordering pass for all the plain payloads together. A mixed batch that would reorder calls or a possible panic is rejected.

```go
type node struct {
    value int
    next  *node
}
var head *node
for i := range n {
    head = &node{value: i, next: head}
}
total := 0
for head != nil {
    total += head.value
    head = head.next
}
```

A cursor of the form `for p := head; p != nil; p = p.next` can read and write payload fields. The compiler uses a reverse index into the original storage. The [loop check](induction.go) verifies that the header cannot change while traversing it. The slice can grow or shrink outside the loop. Every iteration advances even after `continue`. The cursor cannot change the links, borrow the head again, escape through a closure or expose an address. Workers use the same bounded loop check as other slice traversals.

This representation retains capacity for reuse until scope exit. Teardown of a pointer-free chain frees one backing store. For an owning chain, it first drains the remaining elements from newest to oldest. [Differential tests](chain_test.go) exercise a concrete generic type, simultaneous independent chains and 262,144 deterministic operations against a separate reference model. [Native tests](chain_linux_amd64_test.go) cover a worker cancelled with live storage and 80 generations of 131,072 elements under a 32 MiB address-space limit, alternating ordinary returns with recovered panics.

A [saved head](chainowner_test.go) can supply the payload of a removed node. An adjacent `old := head` and `head = old.next` or `head = head.next` separates the payload from the chain. Reading or overwriting the removed link would expose an alias into the remaining list and is rejected. Saving the pointer field directly before advancing the head also transfers it. A live loan into that element prevents the transfer.

```go
type link[T any] struct {
    next *link[T]
    item *T
}
var a, b *link[int]
for i := range 128 {
    p := new(i)
    a = &link[int]{a, p}
}
for a != nil {
    old := a
    a = old.next
    b = &link[int]{b, old.item}
}
```

The pointer must be a fresh allocation or an exclusive local owner. Nil payloads, multiple pointer fields and shared tails remain outside this representation. The [generic tests](chainowner_test.go) move elements between linked nodes and slices in an imported function. The element of `[]*T` can be an explicit pointer to a scalar type parameter. An erased pointer type cannot establish the pointee layout.

The [traversal benchmark](testdata/bench/traverse/main.go) builds 524,288 records, updates them in a first traversal and checks the sum in a second one. Throughput counts each record once. These are 51 alternating runs per mode pinned to one CPU. Compilation was slightly slower in the idle run. A [second measurement](testdata/bench/results/linux-amd64-v15-traverse-loaded.json) ran while compiler tests were active.

| [Idle run](testdata/bench/results/linux-amd64-v15-traverse.json) | Compile ms | Wall ms | p95 ms | CPU ms | Peak KiB | Records/s |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Ordinary | 11.09 | 28.15 | 37.32 | 25.22 | 14,924 | 18,622,746 |
| Ownership | 11.91 | 4.30 | 8.03 | 3.41 | 8,300 | 121,867,699 |

The [chain benchmark](testdata/bench/chain/main.go) pushes and removes 1,048,576 nodes and verifies their sum. Across [51 alternating runs](testdata/bench/results/linux-amd64-v7-chain.json) pinned to one CPU, the median whole-process time was 3.88 ms checked and 48.58 ms ordinary. Median compiler time increased from 9.09 to 9.89 ms. Median sampled high-water RSS was 8,300 KiB checked and 19,500 KiB ordinary. The harness samples Linux VmHWM every 0.5 ms and can miss the last allocation before process exit. This compares two different storage layouts for the same source. It does not isolate the cost of collection.

### Strings and package startup

A string range evaluates the header once. Go's existing loop produces byte offsets and runes, including U+FFFD for malformed input. The signed range index can establish a safe byte access only while both index and header remain unchanged. A range over snapshot bytes keeps them live through the loop. Only the scalar offset and rune leave the iterator. The linker accepts the stock `runtime.decoderune` only as a nosplit Go leaf with no relocations. [Decoding and bounds tests](runerange_test.go) · [Break, panic and cancellation traces](snapshot_linux_amd64_test.go)

Literals and zero values have program-lifetime storage. Checked code can copy and slice them, return them from functions, use them as keys and pass them to supported deferred calls. A nonempty [snapshot](snapshot.go) from a byte slice, a checked projection of a stack byte array or a concatenation owns its bytes. Define it with a fresh local name. For example, mutating the input after the conversion leaves these bytes unchanged.

```go
b := make([]byte, 2)
b[0], b[1] = 'a', 'b'
s := string(b)
tail := s[1:]
b[1] = 'x'
message := s + ":" + tail
println(message) // ab:b
```

A [local conversion](clone.go) from a named string or literal to a byte slice creates independent, mutable storage. Even the empty string produces a non-nil slice. The compiler rejects observations of the slice's spare capacity because the ordinary compiler can choose a different stack buffer. A borrower can still read the data. A [package summary](summary.go) can certify that every slice argument is read-only and that the callee observes only the elements and length. When a generic instantiation has a local body, the [capacity check](slicecap.go) inspects that body directly.

```go
func redact(s string) string {
	b := []byte(s)
	if len(b) != 0 {
		b[0] = '*'
	}
	return string(b)
}
```

After expression ordering, the compiler looks for a [final conversion](freezestring.go) followed by saving the result, releasing the source slice and returning. The [runtime](../../../../runtime/ownership_string_linux_amd64.go) can hand the entire allocation to the returned string if the base and byte count agree. It clears the slice's allocation record, so the pending release finds no storage. A stack array, extra capacity, an intervening write or a different base keeps the copy. [Tests](snapshot_linux_amd64_test.go) distinguish a transfer from a copy even for a single byte of spare storage.

An immediate call such as `strings.Index(string(b), "go")` can [borrow the bytes](byteview.go) until return. Each conversion needs a named slice, optionally sliced with simple bounds. The other arguments may be names or constants of scalar or string type, or other conversions meeting the same rules. The call must target a named function whose [summary](summary.go) shows that it cannot retain the converted string. A sibling that could mutate the source, even while evaluating a slice bound, prevents this proof. Use a named snapshot when a copy is required.

After escape analysis and before expression ordering, [walk](../walk/walk.go) checks the exact call, parameter, slice and bounds and ensures the conversion occurs only once. SSA then builds a temporary header with the existing `OBYTES2STRTMP` operation. The lifetime follows the shared borrow used by Rust's [slice conversion](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/library/core/src/str/converts.rs). Go strings preserve arbitrary bytes, including malformed UTF-8.

The checked [bytes package](../../../../bytes/ownership.go) shares [searches](../../../../internal/byteview/search.go) and [Unicode folding](../../../../internal/byteview/fold.go) with strings. Sixteen read-only operations cover equality, ordering, counting, prefix and suffix checks, byte and rune searches. [Differential tests](bytealg_test.go) compare each answer to the ordinary library. Buffers, readers and APIs that retain or return slices remain outside this package subset.

The [prefix analysis](prefixcontract.go) visits callees before callers. A scalar writer can require space for the largest constant index written by any branch, including a write in a forwarded helper. The original `utf8.EncodeRune` therefore needs a four-byte destination even on an ASCII-only call. The checker requires a bound on the length. Reserving capacity alone cannot satisfy the contract.

The original `utf8.AppendRune` returns a slice. When every return appends a bounded number of scalar values to the first parameter and no other operation reads that parameter, the [compiler](appendwriter.go) passes a small private output array to the helper. The helper writes into that array and returns the count. The caller appends exactly that many elements and remains responsible for the backing allocation. For a maximum of four elements or fewer, the compiler generates ordinary fixed-count appends with inline capacity checks. Wider outputs use a single spread append. The scratch array may occupy up to 128 bytes. Every call must either assign back to its first argument or forward through another certified helper. An indirect call or a use that observes the resulting capacity is rejected. [Archive tests](appendwriter_test.go) check the size and write permission of the exported contract.

A helper can also append a constant string or a slice of a local array with a fixed capacity and an immutable header. A copy into caller-provided scratch space yields the initialized count, including zero. The [writer check](appendwriter.go) recomputes the source bound before accepting the return. An integer encoder can require a second proof that the base is between 2 and 36. The [call check](prefixcontract.go) verifies both arguments after lowering. The [archive](summary.go) carries the base parameter position and interval as well as the maximum output width.

```go
var buf []byte
buf = strconv.AppendInt(buf, -42, 10)
buf = append(buf, ',')
buf = strconv.AppendBool(buf, true)
```

With optimization, an [append from a slice or string](../walk/assign.go) uses an overlapping copy when the destination has sufficient capacity. If growth can retire the source, the runtime keeps the original storage until the copy finishes. Unoptimized builds use the same runtime call on both paths to keep the caller's frame small. [Interval tests](slice_test.go) exercise all 1,183 combinations of destination length and source endpoints for a 12-element array.

The checked [case conversions](../../../../strings/ownership_case.go) use Go range decoding and the existing Unicode mapping tables. They re-encode invalid input one erroneous byte at a time. The [comparison](unicodecase_test.go) includes every code point, surrogate values, malformed byte sequences and a value on either side of the rune range.

The ordinary source of `utf8.RuneCount` scans ASCII, then passes the remaining suffix to `RuneCountInString`. The [loop proof](induction.go) recognizes a counter initialized just before the loop. Only its true edge grants an upper bound. The worker check independently verifies that every backedge advances without overflow. [Mapping tests](byteview_linux_amd64_test.go) require exactly one 1 MiB allocation and one release while counting and searching the bytes.

A direct copy, a substring or a named string conversion into another fresh local can borrow the same bytes. The compiler checks that the header stays inside the original owner's scope. It [follows calls](effects.go) to determine which arguments the callee may retain. A verified read-only formal can receive a snapshot even across a package boundary. A function that simply returns its sole string argument can also borrow the bytes. Its result can be compared, printed, measured or stored in a fresh local. This loan keeps the original storage and cannot outlive the owner. Other functions that might retain the header still require program-lifetime storage. The [archive test](importrelay_test.go) changes only the callee body and verifies that the previous caller no longer links.

A function can [return a substring](stringview.go) of its first string argument. Each return must select that argument, a slice of it or a checked view returned by another function with the same source. The compiler verifies the callees first. Scalar locals, string ranges and direct predicates can identify the bounds. The original argument must be immutable, and no other use can retain it. This lets [Trim, TrimLeft, TrimRight and TrimSpace](../../../../strings/ownership_trim.go) return views without allocating. The reverse search decodes at most the last four bytes of a shrinking prefix per step. Tests cover all 65,536 byte pairs next to valid Unicode and malformed sequences. A caller can bind the result to a new local, compare it, print it or measure it. This borrow preserves the lifetime of the original bytes across a package boundary. It carries no right to release storage and does not inherit the original length. Returning an owned allocation by way of a substring is still unsupported. [Tests](stringview_test.go) cover alias chains, different return sources, capture, deferred use and failed length proofs.

A short declaration may receive one or two views and a Boolean status, as in `name, value, ok := strings.Cut(line, ": ")`. Each string destination must be fresh or blank when the input is borrowed. The [split helpers](../../../../strings/ownership_cut.go) borrow the same source on success and failure. The [lifetime verifier](snapshotaudit.go) traces both results back to the source through the multiple assignment. A [release trace](snapshot_linux_amd64_test.go) verifies that the last use of a derived suffix precedes the single release of the full buffer.

[Concatenation](../../../../runtime/ownership_string_linux_amd64.go) copies operands into a single allocation even when only one operand is nonempty. Empty results require no storage. The compiler attributes reads of every local view to the original storage. After each statement it releases the most recently acquired snapshot if no later statement can read it, repeating while the next pending release is also a dead snapshot. A live owner above a snapshot delays its release. A loop counts as a single statement for storage acquired outside it. An exit from the loop body still has its own cleanup. [System call traces](snapshot_linux_amd64_test.go) cover views, early return, loop exits, handled panic and cancellation. Snapshot reassignment, capture, deferred use of the header, return of a substring as an owner and channel transfer are unsupported. Each operand of an `&&` or `||` chain inherits length bounds from the preceding conditions on the path to that operand. The bounds expire at the join.

[Returning a string](stringresult.go) can transfer a complete snapshot through a single unnamed result. For example, the caller owns the concatenation here. Its input goes out of scope in `format`.

```go
func format(b []byte) string {
	s := string(b)
	return "row:" + s
}
```

A function can return a fresh snapshot on one path and an unchanged input or a literal on another. In that case the compiler copies the input or literal on the path that returns it. This keeps the ordinary string header and gives the caller a single release rule. A function that only returns literals or only relays its sole input needs no allocation. A transfer can follow full header copies but cannot start at a substring. Bind a fresh result to a new local, forward it as a fresh result or print it directly. Discarding it or assigning it to a previously declared string is unsupported.

The [verifier](snapshotaudit.go) reconstructs pending string releases on the generated control-flow graph. The [flow graph](flow.go) checks exits in statement and expression initializers before committing the surrounding operation. It keeps a bypass edge for nested initializers that can be skipped. Each join and loop backedge must agree on the live allocations and any saved return. It checks that reads occur within the owner's lifetime, releases use the original header in reverse acquisition order and no obligations remain at exit. [Tests](snapshotaudit_test.go) change individual releases and return values. [Cross-package traces](snapshot_linux_amd64_test.go) distinguish an unchanged loan from a copied result by observing mappings and unmaps.

The [snapshot benchmark](testdata/bench/snapshot/main.go) makes 100,000 copies from a mutable 64-byte slice, concatenates a substring, a separator and the original snapshot, then verifies each result through a borrowed parameter. Across [51 alternating samples](testdata/bench/results/linux-amd64-v9-snapshot.json) pinned to one CPU, median process time was 3.88 ms checked and 9.71 ms ordinary. Median CPU time was 3.22 and 8.35 ms, respectively. Median compiler time increased from 10.61 to 10.82 ms. Sampling every 0.5 ms gave median high-water RSS values of 32 and 6,356 KiB. These whole-process results include startup and can miss the last RSS sample. Reproduce with the measurement script below using `--workload snapshot --samples 51`.

```sh
go test -count=1 -run '^Test(StringSnapshot|StaleStringBorrow|ShortCircuitLength|ReturnedString|SnapshotAudit|StringResultSummary)' .
go test -tags=goownership -run '^$' -fuzz '^FuzzOwnershipStrings$' -fuzztime 35s runtime
```

Checked packages can share unaddressed integers, booleans, floating-point values and small records by value, including across imports. Records and exported arrays may contain nested records and arrays with scalar leaves. The complete value must occupy 1 to 128 bytes. Zero-size members, synchronization cells and pointer fields are excluded. Private arrays retain their separate read-only table rules.

The [publication check](published.go) allows workers to read private scalars and small records after initialization. An initializer can set several fields in Go order. Taking the address or writing any part after startup disqualifies the entire variable, even if a particular run would finish the write before starting a worker. The compiler checks the source and the lowered function bodies. The linker prohibits reentry into main so that workers cannot see a partial initialization. [Tests](published_test.go) include imported readers, multiple workers, range and receive targets and writes from closures.

The [worker check](atomic.go) treats exported state and mutable aggregates as unsynchronized even when an individual package uses its own lock. Another importer could bypass that lock. A parent may copy a scalar into a worker argument before launch. A worker may also read a [package string](string.go) initialized with a constant or left at its zero value. Checked code cannot take its address or replace the header, including through another package.

The [linker](../../../link/internal/ld/ownershipinit.go) uses Go's ordinary initialization task order to construct a closed table of checked functions. It includes every target in the stack analysis. The entry to main runs this table before any user statements. The linker rejects a worker that reaches unprotected mutable package state, including through imported helpers. [Initialization tests](init_test.go) cover a diamond import graph, blank imports, multiple initializers and worker access.

#### Borrowing lists of strings

The [string list checker](stringlist.go) accepts local positional literals, nil lists, direct calls and variadic packs. It permits reads of `len`, `cap`, nil comparisons and iteration with fresh variables. A positional literal starts with a bounded stack array of headers. A range value borrows one element until the end of the iteration. The compiler follows copies and calls that might retain it. A comparison or byte copy reads an indexed element in place. An indexed element bound to a new local or returned from a function gets an independent snapshot. Every index must be proved in bounds. Header copies and checked two- and three-index slices retain the original snapshot owners through their final read, even when a later view uses spare capacity. [Tests](stringlist_test.go) cover aliases, reads through another package and rejected escapes. Arbitrary reassignment, element addresses, deferred reads and escaping headers remain unsupported.

A [growing list](listgrow.go) owns a private array of headers. An append can borrow several strings whose storage already outlives the list. A new string inside a loop cannot be appended to an outer list. Growth during a range or through a stored view is rejected. Its [source checks](stringlist.go) follow the union of possible snapshot roots through the last list use. The [slice verifier](pointersliceaudit.go) checks array acquisition and release independently. The [capacity analysis](slicecap.go) allows a cross-package reader such as `strings.Join` to return a fresh string when it can prove the reader never observes spare capacity. It preserves the source `//go:noinline` distinction across package boundaries. The compiler tracks the two capacity reads that record allocation size by expression and owner. A source-level read of the same slice still requires a stable capacity.

[Named functions](listresult.go) can return an exact allocation of string headers, or a prefix preserving the base and capacity. Stores must use the immutable first string parameter or a checked substring. A returned array borrows that parameter until the last list or view read. Only the allocation owner releases the original capacity. A function can forward a result derived from the same first parameter. The [final verifier](listresultaudit.go) checks the definition, borrowed source, transfer and cleanup after escape analysis. These arrays cannot grow, and a caller cannot overwrite their elements.

```go
parts := strings.SplitN(row, "=", 2)
if len(parts) == 2 {
    value := parts[1]
    words := strings.Fields(value)
    text := strings.Join(words, ",")
    println(text)
}
```

The checked library supports [Split, SplitAfter, SplitN and SplitAfterN](../../../../strings/ownership.go) and [Fields](../../../../strings/ownership_trim.go). [Differential tests](listresult_test.go) check malformed UTF-8, Unicode spaces, overlapping separators, nil results, length, capacity and integer limits. The [driver tests](../../../go/testdata/script/ownership.txt) build `strings`, `bytes` and `encoding/hex` directly. Each requested package keeps all its declarations. Dependencies are checked for the union of uses in the build, including functions referenced only by private declarations. Requesting a dependency explicitly forces its full check, even if the cache already contains an archive for a smaller set of uses. A standalone `unicode` build still reaches unsupported global variables.

[Temporary lists](listtemp_test.go) use the same ownership rules as a local declaration. A range evaluates the input once and keeps the array through the loop, including any `continue`. Both `break` and early return leave that scope. This use of existing block cleanup follows [rustc’s treatment of temporaries in a loop head](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_ast_lowering/src/expr.rs). An element borrowed for an iteration cannot escape the loop.

```go
func compact(text string) string {
    return strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
}
```

For a new local or returned string, the [compiler](listresult.go) can bind intermediate owners along a chain of first arguments in evaluation order. A returned list still has to borrow the first parameter of its enclosing function. A fresh string created inside that function cannot back the return value.

[Element loans](expr.go) can cover a range of possible slots. For instance, `&s[i&3]` and `&s[4+(j&3)]` are disjoint if the compiler can also prove that the slice has at least eight elements. A mask, unsigned width or right shift provides an upper bound. [Offset arithmetic](extent.go) must fit the expression's type before it can narrow an interval. A later field selection preserves every possible base. The [lowered-code verifier](pointersliceaudit.go) reconstructs slot ranges when checking that a replacement or swap leaves no live alias to an invalidated element.

Rust's [split iterator](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/library/core/src/str/iter.rs) borrows the original text. The [vector destructor](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/library/alloc/src/vec/mod.rs) separates the initialized elements from the allocated buffer. Here, Go's string headers borrow bytes and have no element destructor. Splitting on a nonempty separator follows byte boundaries even inside a UTF-8 sequence.

```go
number := strconv.Itoa(42)
fields := []string{"item", number}
row := strings.Join(fields, "/")
println(row)
```

The number must survive the join even when its name has no later uses. The [last-use pass](snapshot.go) counts each read of the list as a read of every backing snapshot. The [cleanup verifier](snapshotaudit.go) rebuilds the set from the lowered declarations and checks each path. [Tests](stringlist_test.go) cover shared views, nil and empty packs, embedded zero bytes, malformed UTF-8, crossing the initial buffer capacity and passing lists through another package. A one-element join returns a fresh copy. No returned row depends on the caller keeping its list live.

#### Integer formatting

The checked [strconv package](../../../../strconv/ownership.go) supports `IntSize`, `FormatBool`, `Itoa`, `FormatInt`, `FormatUint`, `AppendBool`, `AppendInt` and `AppendUint`. FormatBool uses static storage. Formatted integer strings own an independent copy of the initialized digits. A direct conversion such as `string(buf[j:])` borrows the selected bytes only while making the copy. The compiler evaluates the slice once, verifies the header and bounds, and keeps the original conversion through escape analysis. The [window tests](snapshot_test.go) change the original bytes after the call.

```go
for i := range 35 {
    text := strconv.FormatInt(-42, i+2)
    println(text)
}
```

An unsupported base would panic. The compiler proves the base lies between 2 and 36 at every call. This uses a [general argument check](rangecontract.go) for functions that return fresh strings. A leading guard such as `if b < 2 || b > 36 { panic("invalid base") }` on an unchanged integer parameter supplies a closed positive interval. A direct wrapper can forward the same parameter. Checked packages preserve the argument position and both bounds in the [function summary](summary.go). A second pass verifies the actual calls after lowering. The callee retains a defensive check before any division.

The proof accepts constants, stable bindings, branch guards, and sums whose operands and result fit in the interval analysis. A comparison stops applying when the paths join unless the other path terminates. A narrower conversion can lose a nonzero fact. The [tests](strconv_test.go) cover every supported base and both signed and unsigned extremes. Unknown bases, indirect calls and unsupported formatting or parsing APIs remain rejected.

### Sharing scalar state

A private package counter can be shared by workers when every access is a direct integer [atomic operation](atomic.go). For example, declare `var hits uint64` and use `atomic.AddUint64(&hits, 1)` and `atomic.LoadUint64(&hits)`. The compiler checks the signature and requires an intrinsic at the call site. It rejects a plain read, even after receiving a completion message, and rejects a saved pointer to the counter. A load borrows shared storage for one call. Mutating operations on a local variable require exclusive access for the call.

A local or private package variable can also use `atomic.Bool`, `Int32`, `Int64`, `Uint32`, `Uint64` or `Uintptr`. For example, declare `var hits atomic.Uint64` and call `hits.Add(1)` or `hits.Load()`. The [receiver check](typedatomic.go) requires a stable variable, zero initialization and direct calls. It rejects copies even before first use. The [generator](../../../../sync/atomic/genownership.go) derives the integer and Boolean methods from the standard library. [Method tests](atomic_test.go) · [Worker traces](atomic_linux_amd64_test.go)

A private package [mutex](mutex.go) can guard multiple scalar variables. Every access to a given variable must use the same lock, even in a helper or in main.

```go
var mu sync.Mutex
var sum float64

func add(x float64) float64 {
	mu.Lock()
	defer mu.Unlock()
	sum += x
	return sum
}
```

Use a matched `Lock` and `Unlock`, or `if mu.TryLock() { …; mu.Unlock() }`. A deferred unlock can follow acquisition in a straight-line function tail. The compiler saves the result before releasing the lock. Between acquisition and release it permits scalar assignments and simple arithmetic. Calls, blocking operations, branches and operations that might panic are excluded. A local mutex cannot protect shared package data. A mutex cannot be copied or passed by pointer.

The compiler checks each section before and after lowering. Successful acquisition must reach release before a worker can yield to the scheduler. The [Linux runtime](../../../../runtime/ownership_mutex_linux_amd64.go) uses a compare-and-swap fast path. A contender spins briefly with the standard runtime's spin budget and sleeps on a private futex if the lock remains unavailable. Observing a lock already marked contended avoids another exchange. A woken owner keeps the obligation to wake the next waiter. A [native test](mutex_linux_amd64_test.go) holds the first acquisition while three workers sleep and checks the wake chain and final sum. As with ordinary Go, no particular order of lock acquisition is guaranteed.

The checked library includes a subset of `sync` and `sync/atomic`. Pointer atomics, `atomic.Value`, reader-writer locks and wait groups are outside this contract.

### Deferred arguments and captures

A [range defer](rangedefer.go) reserves a frame for the maximum trip count. An early return on `n > 64` also proves the limit for a later `range n` if n cannot change. Other examples include `range min(n, 64)`, `range (n & 63)`, arrays and local slices of known length. Each defer site records which iterations executed it. A registration uses one bit, so up to eight iterations need one byte and larger loops use a 64-bit mask. Arguments count against the frame limit. [Replay tests](rangedefer_test.go) exercise negative counts, early exits, skipped registrations and panics.

An explicit argument is evaluated at registration. A top-level deferred literal can also read and update captured integer or Boolean locals, parameters and named results in its enclosing function. It observes those slots when it runs. It can read the current value of a local owner through a read-only capture. [Tests with both kinds of capture](implicit_test.go)

```go
p := cell(1)
defer func(saved *int) {
	if *saved == 1 && *p == 2 {
		println("ok")
	}
}(p)
p = cell(2)
```

The replacement saves the original allocation in a cleanup slot shared by any pending reads of that generation. The deferred call borrows the latest value of `p` when it runs. Moving that variable without replacing it is rejected. A store that must preserve a snapshot needs to be a single, unconditional assignment in the outer function body. The verifier checks the identity of the retained allocation and rejects a premature release. [Capture lowering](deferowner.go) · [Deferred reads](deferowner_test.go) · [Allocation trace](deferowner_linux_amd64_test.go)

### Temporary owners

For multiple inputs, [strings.Join](../../../../strings/ownership.go) computes the total length before allocating. The capacity hint is capped at the checked allocation limit. Appends still check capacity, and the final conversion transfers the private backing store to the string. Empty and single-element lists need no new storage.

When comparing fresh strings, the [operand pass](operand.go) keeps both inputs live until the comparison and saves the Boolean result before freeing the inputs. Parallel assignments and short-circuit conditions preserve their evaluation order. Separately, a comparison such as `string(b[:4]) == "0aff"` can [borrow the bytes](byteview.go) when neither operand can mutate them. The compiler rechecks this use before lowering.

The [compiler](discard.go) gives fresh results a private scope when the caller discards them or uses them immediately. The same declaration and cleanup checks apply as for a named owner.

```go
func cell(v int) *int { p := new(int); *p = v; return p }
func sum(a, b *int) int { return *a + *b }

func run() int {
    n := sum(cell(4), cell(5))
    cell(6)
    return n
}
```

The first two calls to `cell` run from left to right. Both results stay live through `sum` and are released in reverse order before `cell(6)`. If the second call fails, only the first completed argument needs cleanup in the caller. A failure inside `sum` unwinds both. A discarded borrowed result leaves its original owner live.

Direct calls returning fresh pointers, owned strings, fixed slices and checked clones can stand alone or be assigned to a blank. A direct call with a scalar result or no result can borrow multiple fresh arguments. [Operand planning](operand.go) preserves call order across scalar arguments. In `combine(cell(1), read(cell(2)), cell(3))`, the first owner survives both subsequent arguments. The call to `read` releases its temporary before `cell(3)` runs. Only the computed scalar leaves the nested scope. Ordinary variable reads stay in the original expression.

[Tests](operand_test.go) cover arithmetic, direct dereferences, length and capacity, nested calls, simple conditions, multiple returns and parallel assignments to scalar names. A failed right side leaves the original destinations intact. For an outer `&&` or `||`, the compiler evaluates the second operand and its cleanup only along the selected branch. An indexed read of a fresh slice or string can be the entire scalar right side. An enclosing expression may also use a constant index into a fresh fixed slice when its certificate proves the index below the length. A larger capacity grants no additional reads. The planner stops at a possible trap or an unknown evaluation order. Loop posts, deferred calls and goroutine launches have separate checks. [Examples](discard_test.go) · [Release tests](discard_linux_amd64_test.go)

### Allocating an initialized value

```go
func cell[T ~int](n T) *T { return new(n) }

func nextPair() int {
    a, b := cell(20), cell(22)
    a, b = new(*b), new(*a)
    return *a + *b
}
```

The [initializer pass](initializednew.go) recognizes the temporary the Go reader creates for `new(value)`. It accepts scalars and small pointer-free aggregates in a local declaration, replacement or single return. A simultaneous assignment can use this form for every operand when the destinations are whole local variables. Initializers run in order before any destination changes. In the [recovery test](discard_linux_amd64_test.go) the second call panics. The first call's side effect remains visible and both old owners are released. An ordinary address of a local still denotes a borrow.

A [pointer to a composite literal](initializednew_test.go) follows the same evaluation rules. For example, `p = &Point{X: p.Y, Y: p.X}` reads both fields before retiring the old value. Small pointer-free records and arrays can use this form in assignments, simultaneous declarations and single-result factories. `&local` still borrows its original storage.

A [generic factory](genericfactory_test.go) with scalar inputs can produce fresh scalar owners for replacement, simultaneous declarations, discarded calls and pointer slices. Every instantiation checks its dictionary, its body and the result. The compiler requires the checked result again after analyzing the package.

### Replacing an owned pointer

A local pointer can receive another allocation while the previous value is still needed to compute the new one. A move into an existing slot also works. A moved source cannot be used again unless the same assignment gives it a new value.

```go
func cell(v int) *int {
	p := new(int)
	*p = v
	return p
}

func count(n int) *int {
	p := cell(0)
	for range n {
		p = cell(*p + 1)
	}
	return p
}
```

Each replacement evaluates the operands once, performs the stores from left to right and then releases the displaced allocations. In `p, q = q, p` both allocations survive. In `p, p = cell(1), cell(2)` the original allocation and the first result are both released. A new allocation can also come from a checked imported function borrowing the current value. The old allocation remains available until that call returns. A simultaneous declaration of pointers cannot introduce an owner captured by a stored closure. Use separate declarations for those bindings.

Pointer destinations must be whole local slots with matching types and independent cleanup. This includes simultaneous declarations and loop updates. A range over the backing storage and a stored closure capturing the owner prevent replacement. A deferred argument can retain the old allocation across a single unconditional store in the function body. A source outside the destinations cannot be consumed across a loop backedge. The checker rejects a duplicate transfer, a moved source, a borrowed result used as a fresh allocation, a projected store and replacement in a fixed allocation frame. It can place an otherwise local `new(T)` on the checked heap to give successive occupants the same cleanup convention.

After checking all function bodies, the compiler rechecks that each factory used in a replacement returns fresh storage. A [verifier](replaceaudit.go) interprets the generated assignment before optimization. It checks operand and store order and requires each allocation to be retained by one slot or freed once. Its proof covers the assignment block. The enclosing checker still handles control flow, deferred calls, cancellation and scope exit. [Lowering](replace.go) · [Verifier mutations](replaceaudit_test.go) · [Execution and allocation traces](replace_linux_amd64_test.go) · [Channel delivery and cancellation](pointer_channel_linux_amd64_test.go)

The [replacement benchmark](testdata/bench/replace/main.go) performs one million replacements through a non-inlined factory. On Linux/amd64 v1, two trials of 51 alternating process samples produced these results. Lower is better except for throughput.

| Median | Ordinary | Checked |
| --- | --- | --- |
| Whole-process elapsed time | 16.70 / 16.60 ms | 13.91 / 14.17 ms |
| Process CPU time | 14.19 / 14.14 ms | 11.78 / 12.15 ms |
| Million replacements per second | 59.9 / 60.3 | 71.9 / 70.6 |
| Sampled high-water RSS | 6,156 / 6,132 KiB | 20 / 20 KiB |
| Compiler invocation | 10.91 / 10.40 ms | 11.60 / 10.85 ms |

These runs include startup and the effect of different runtime sizes. The package compiler timing excludes linking. The RSS sampler can miss short peaks. Reproduce from the repository root on an available CPU with `GOMAXPROCS=1 GOAMD64=v1 CGO_ENABLED=0 GOFLAGS=-buildvcs=false taskset -c 0 python3 src/cmd/compile/internal/ownership/testdata/bench/measure.py bin/go --workload replace --samples 51`. [First run](testdata/bench/results/linux-amd64-v5-replace.json) · [Repeat](testdata/bench/results/linux-amd64-v5-replace-repeat.json)

### Fixed slice results

A named function can return an owned slice with a single statement such as `return make([]byte, 0, 4097)`. The factory can take scalar parameters and must return one unnamed slice type with supported pointer-free elements of 1 through 128 bytes. Length and capacity are constant, and capacity is positive. A declaration such as `buf := packet.New()` can appear inside a branch or loop. The result owns the entire backing allocation, even when its length is zero. It supports direct reads, immediate slice borrows, iteration and exclusive self-append. Local and imported factories establish the same initial length. A dominating append can raise this lower bound. A conditional append can leave it unchanged. Capacity alone cannot justify an index. After escape analysis, the compiler rechecks the owner, callee and allocation facts that justified each binding. The first allocation seeds the growth record. Subsequent growth replaces that record, and cleanup releases its current base and byte count.

The adopting function can take synchronous borrows and return multiple scalars. It can combine returned slices with fresh pointers, local growing slices, maps, private channels, scalar callbacks and eligible direct defers. A tracked pointer can move to a new binding in the same block. Keeping a slice view across replacement, moving the pointer to an inner block, capturing these owners in a closure or registering a deferred borrow of them requires more lifetime information. The checker rejects those cases.

For example, `s := packet.New(); p := counter.New(); *p = len(s)` can own the returned slice and pointer in the same function. Either acquisition can come first. A second compiler pass reconstructs allocations, moves, loop and switch targets, and the exact release order from typed IR after escape analysis. It verifies reverse-order cleanup of every live allocation on a normal exit. A `break` may leave a switch or loop. A `continue` inside a switch preserves the owners outside its enclosing loop body. The `-m=2` diagnostics report sizes, exit counts and eligible optimizations. [Compiler tests](mixed_test.go) · [Switch tests](switch_test.go) · [Mapping and worker tests](fixedslice_linux_amd64_test.go)

A verified zero allocation can sometimes be eliminated. Fixed slice results carry a proof of the entire allocation expression across packages. For fresh pointer results the optimizer must inspect the local body. The compiler requires a direct call without arguments and checks every use. It can fold length and capacity and replace constant-index scalar elements and direct scalar dereferences with independent temporaries. Borrowing the address, moving the pointer, growing the slice, using a variable index or calling an ordinary slice or pointer factory marked `//go:noinline` retains the physical storage. The transformation is disabled by `-N` or `-l` and has a budget of 32 new temporaries per function. [Scalar replacement](scalarize.go) · [Trace tests](scalarize_linux_amd64_test.go) · [Rust scalar replacement](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_transform/src/sroa.rs)

### Scoped allocation benchmarks

The mixed workload acquires two 4,097-byte owners per call. The following measurements use `//go:noinline` factories to keep both allocations observable. Each of 31 randomized rounds runs 100,000 calls and a zero-call control on one CPU. CPU time per call is the median paired difference. Process latency includes startup. Resident memory is sampled at the final write after cleanup and does not measure peak usage.

| Metric | Ordinary Go | Ownership |
| --- | ---: | ---: |
| CPU time per call | 507 ns | 183 ns |
| Median process latency | 52.54 ms | 18.67 ms |
| p95 process latency | 88.18 ms | 21.29 ms |
| Median throughput | 1.90 million calls/s | 5.36 million calls/s |
| CPU utilization over all runs | 95.4% | 98.7% |
| Median resident memory after cleanup | 6,180 KiB | 44 KiB |
| Median package compilation | 8.05 ms | 8.58 ms |

With inlineable factories the optimizer can remove both allocations. The paired measurements were below 2 ns per call in both modes, where small differences are sensitive to measurement noise. With `-N -l` and the original non-inlined factories, CPU time was 801 ns per call in ordinary Go and 189 ns in ownership mode. These results describe one synthetic workload. These measurements used the initial two-slot pool. Larger objects and simultaneous owners that exceed the pool still require system calls. [Optimized samples](testdata/bench/results/linux-amd64-scoped-mixed.json) · [Debug samples](testdata/bench/results/linux-amd64-scoped-mixed-debug.json)

The allocator now reserves 64 medium slots of 8 KiB each, with physical pages backed on demand. The previous eight-slot implementation required a mapping for a ninth simultaneous medium allocation. With three 4,097-byte owners, the [earlier two-slot control](testdata/bench/results/linux-amd64-two-slot-control.json) cost 3,419 ns per call. The table shows median paired CPU nanoseconds per call with eight slots over 31 randomized rounds of 10,000 calls. Each workload uses non-inlined factories and checks the result. The ninth owner made this workload slower than ordinary Go in that revision.

| Live owners | Ordinary, 184 B | Ownership, 184 B | Ordinary, 4,097 B | Ownership, 4,097 B |
| --- | ---: | ---: | ---: | ---: |
| [3](testdata/bench/results/linux-amd64-owners-3.json) | 267 | 34 | 993 | 284 |
| [8](testdata/bench/results/linux-amd64-owners-8.json) | 536 | 130 | 3,039 | 945 |
| [9](testdata/bench/results/linux-amd64-owners-9.json) | 715 | 4,052 | 3,455 | 5,710 |

With the 64-slot pool, [nine simultaneous owners](testdata/bench/results/linux-amd64-v5-owners.json) cost 116 ns per call in ownership mode and 452 ns in ordinary Go for 184 bytes. For 4,097 bytes they cost 840 ns and 2,589 ns respectively. This trades additional virtual address space for fewer system calls under pressure. Allocation 65 in a full size class still needs a mapping.

To reproduce the table, replace `--calls 100000` in the first command below with `--calls 10000 --owners 3`, then repeat with 8 and 9 owners.

A function returning one scalar can share a terminal release sequence across exits when every path owns the same static allocations in the same order. The compiler evaluates the result and runs defers on the original path. Walk emits forward jumps to a common exit after the worker progress check. The native trace test includes a return before the last acquisition and a conditional defer. [Test](fixedslice_linux_amd64_test.go) · [Implementation](epilogue.go)

For 64 interleaved owners and 64 exits, sharing reduced the checked function’s native text from 79,141 to 4,194 bytes. In 21 randomized rounds the checked package took 39.93 ms median to compile compared with 14.44 ms in ordinary Go. With 1,024 owners and one exit, compilation took 197.2 ms and 72.4 ms respectively. The compiler still checks each exit separately. [Samples and native text sizes](testdata/bench/results/linux-amd64-shared-cleanup.json)

To reproduce from the repository root, substitute an available CPU number for `N`. Add `--debug` to the first command for the unoptimized profile.

```sh
GOMAXPROCS=1 GOAMD64=v1 GOFLAGS=-buildvcs=false taskset -c N python3 src/cmd/compile/internal/ownership/testdata/bench/measure_fixed_slices.py bin/go --workload mixed --samples 31 --calls 100000
taskset -c N python3 src/cmd/compile/internal/ownership/testdata/bench/measure_allocation_frames.py bin/go --samples 21
```

### Earlier fixed-slice measurements

For an inlineable factory returning one byte with capacity 184, the median cost per return was 11 ns in ordinary Go and 53 ns in ownership mode. Each of 31 randomized rounds measured 10,000 calls and subtracted its own zero-call control. Including startup, the same workload took 0.95 ms in ordinary Go and 0.75 ms in ownership mode. At capacity 4,097 the earlier 4 KiB pool required a mapping and unmapping on each call. The ordinary and checked costs per return were 55 ns and 1,646 ns respectively. Disabling factory inlining in both modes gave 427 ns and 1,685 ns. Resident memory at the completion of the 10,000-call inlineable mapped workload was 1,684 KiB in ordinary Go and 24 KiB in ownership mode (medians of five separate measurements from Linux `smaps_rollup`). The corresponding zero-call controls used 1,660 KiB and 24 KiB. This measures pages resident after the final release. Run `GOMAXPROCS=1 GOAMD64=v1 GOFLAGS=-buildvcs=false taskset -c N python3 src/cmd/compile/internal/ownership/testdata/bench/measure_fixed_slices.py bin/go --samples 31` from the repository root, replacing `N` with one available CPU number. [Samples, controls, CPU, memory and compile times](testdata/bench/results/linux-amd64-fixed-slices-reviewed.json)

To measure compiler scaling across 1, 128, 512 and 1,024 live slice results, run `bin/go test -run=^$ -bench=^BenchmarkFixedSliceAcquisitions$ -count=5 cmd/compile/internal/ownership`. The benchmark starts a fresh compiler for each sample and includes ordinary builds of the same source.

### Method receivers and arguments

A method on a named integer, Boolean, pointer-free struct or array copies the receiver. A method on a pointer to one of those types borrows it for the call. The checker handles the receiver as argument zero, so the same overlap rules apply to methods and direct calls. The remaining arguments can be scalars, borrowed pointers or borrowed slices. Results can include multiple scalars or small pointer-free aggregates. A checked method can also return a static error alone or after one such value. Local and directly imported methods can use regular call or method-expression syntax.

```go
type Count int

func (p *Count) Sum(q *Count) Count { return *p + *q }
func (p *Count) Add(q *Count)       { *p += *q }
```

For a local `x` of type `Count`, `x.Sum(&x)` is valid because both uses read the same storage. The checker rejects `x.Add(&x)`. Two disjoint fields may be borrowed together when one changes.

A local named struct with pointer fields can also have a [checked pointer receiver](method.go). Its materialized pointer fields must stay at their zero values. A declaration, a struct literal with scalar initializers, `&T{...}` or `new(T)` creates private storage for the enclosing frame. A method may read or write scalar projections, including nested fields and constant array elements. Copying the record, following a link, retaining a reference to the receiver or initializing an interface field fails the check. [Tests](recordmethod_test.go) cover calls across packages, direct and indirect field writes and aliases.

In a closed dependency, a [receiver identity proof](self.go) also permits comparisons involving lazily initialized private links. Each link starts nil and the only permitted store points it back to its own record. Every path through a helper must return the receiver, including the nil arm of each guard. A caller can compare that result with the receiver, or use the result as the initial cursor of a traversal whose first test proves it empty. Neither the helper call nor its private stores need to run. The ordinary record checks still reject any other observation of the links. [Tests](self_test.go) cover repeated calls to `container/ring.Ring.Len` on isolated records, mismatched fields, recursive calls and observable side effects. Linked rings and general cyclic structures remain unsupported.

A [method directory](methodsummary.go) follows the ordinary method data in a checked type's export record. It contains the version, method names, arities and read-only bits for every supported declaration. The receiver uses the low bit. Arity zero identifies an omitted method, since a callable method always has a receiver. A pointer to a struct also has a bitmap of top-level fields the body can access. The reader checks the whole directory before publishing any facts. The caller requires a summary for each imported method, including scalar-only calls. [Format tests](methodsummary_test.go) cover reordering, truncation and invalid bits. The [archive test](importrelay_test.go) replaces a read-only implementation with a writer that has the same signature and verifies that the old caller fails to link.

For example, a method that increments `First` and `Last` can use `&p.Middle` as an argument. The [receiver analysis](receiver.go) treats forwarding `p` as access to every field. When it cannot establish the receiver’s identity and exact extent, it checks the entire loan. If the implementation changes to access `Middle`, the [archive test](importrelay_test.go) checks both rejection of the stale caller and rejection on recompilation. The [intersection fuzzer](receiver_test.go) compares the interval calculation to a byte map that includes alignment padding.

For local loans such as `v := &p.Rows[1].Right`, the [flow analysis](flow.go) resolves the full field and constant array path. A borrow can remain live across disjoint writes or a method that accesses only `p.Head`. Dynamic indices require a conservative overlap check. When the borrow ends before a channel send, the owner can move. [Transfer tests](pointer_channel_linux_amd64_test.go) check the original allocation address on the round trip and when a reply is cancelled.

The vendored `golang.org/x/crypto/cryptobyte/asn1` package builds without source changes. Its two tag methods produce the same results as ordinary Go for all 256 tag values. Promoted wrappers, stored method values, generic receivers and deferred method calls remain outside this subset. [Method tests](method_test.go) · [Worker lifetime test](method_linux_amd64_test.go)

### Stored functions and closures

A stored local function must be initialized directly with its function literal. Every use calls that same function. The compiler verifies the binding before and after escape analysis, then emits direct calls to one function body. For example, with `total := 0` and `add := func(n int) { total += n }`, successive calls to `add` update the same `total` that the enclosing function reads. A mutable capture stays in that frame through every call. The checker rejects an expression such as `total + next()` if `next` writes `total`, because Go leaves the order of the read and call unspecified. Loop-header captures, escaping function values, deferred calls and goroutine launches through the binding are outside this subset. The lowered local function binding is unavailable to the debugger. The inventory checks the typed body presented by the front end. Code removed by constant folding, such as the body of `if false`, has no run-time uses to inventory. [Binding analysis](closure.go) · [Direct call tests](closure_test.go)

After inserting cleanup, the compiler independently verifies a subset of functions with one top-level pointer acquired from a direct factory with scalar arguments. These functions use integer or boolean parameters and results, field or element access through the owner, blocks, conditionals and normal returns. The verifier records the acquisition before rewriting, checks reads while the owner is live, and checks the release target, pointer type and exact byte size on each reachable normal exit. The existing compiler diagnostic `-m=2` reports the owner and exit count for each function verified. Moves, pointer arguments, pointer comparisons, blank assignments with untyped destinations, local maps and slices, loops, defers, captures and concurrent transfers lie outside this additional check. The ordinary ownership rules still apply to them. Panic and unwind edges are outside this normal-exit analysis. The ownership linker rejects reachable calls to the standard panic runtime.

A stored closure can read through an enclosing pointer to pointer-free data. For example, `get := func() int { return p.Count }` reads the live owner's current count each time it runs. A host may write the count between calls or transfer the owner after its last call. The compiler checks liveness at every invocation, including after a conditional move or channel send. It accepts integer, floating-point and boolean loads, struct fields and constant in-range array indices. It rejects rebinding the pointer, writing through it inside the closure, taking an address, forwarding the pointer or calling the closure after a transfer. A worker cancelled during a pointer exchange releases its outstanding payload through its private cleanup slot. Before dead-store elimination, the compiler verifies that every captured local backed by the heap has a slot, each slot is initialized once per binding, and moving to another local immediately clears the old slot. A captured local without a slot must originate in a stack allocation. Before emitting an object, the compiler follows each incoming borrowed address through SSA and verifies it only reaches scalar loads, including through a spilled parameter in a debug build. [Borrow checks](closureborrow.go) · [Projection and transfer tests](closureborrow_test.go)

In the one-million-call pointer-read benchmark, median process CPU time including startup was 1.54 ms in ordinary Go and 1.68 ms in ownership mode across 31 alternating samples. Median elapsed time was 5.13 ms and 4.30 ms respectively, while p95 elapsed time was 13.23 ms and 21.97 ms. The workload uses one pointer and a fixed-size pair of integers. Run `measure.py /path/to/go --workload borrowclosure --samples 31` to reproduce the comparison. [Full results](testdata/bench/results/linux-amd64-8e70d52f-borrowclosure.json)

The closure benchmark calls a mutable accumulator one million times and verifies its final value. In 31 alternating Linux/amd64 runs, median process CPU time was 2.64 ms for ordinary Go and 1.80 ms with ownership. Median elapsed time including startup was 6.21 ms and 3.43 ms respectively. These measurements include scheduler contention on a shared machine. Reproduce with `python3 testdata/bench/measure.py /path/to/bin/go --workload closure --samples 31` from this directory. [Measurements](testdata/bench/results/linux-amd64-57f956e0-closure.json)

[Stored and returned closures](closureaggregate_test.go) can capture pointer-free records and arrays of 1 through 128 bytes. Each returned closure has its own copy of the factory arguments. A stored local closure sees the same variable as its enclosing function. An expression such as `a[1].x + next()` can read one field while the call updates `a[0].x`. [Order checks](closureorder.go) compare byte ranges and assume that a variable index can touch any element.

A local variable declared as a named nonempty interface can hold a named integer, floating-point value, Boolean, pointer-free record or array of the supported widths. Start with a concrete value, as in `var x I = T(a)`, and call a method with `x.M(b)`. A method can take scalars and synchronous pointer and slice borrows, with at most one scalar result or a checked error result, optionally preceded by a scalar or small pointer-free aggregate. Two overlapping arguments are allowed only if every possible target reads both without writing. Each value assignment copies the concrete receiver. [A single concrete pointer receiver](interfaceaggregate_test.go) can move or borrow a local pointer. The usual alias and lifetime checks apply to the concrete call. The pointer binding cannot be reassigned, mixed with value receivers or captured. A binding with a single receiver type calls the method directly. For two to four concrete types, the compiler stores a tag and a typed slot per receiver. A generated function tests that tag and calls the selected method directly, preserving the surrounding expression’s evaluation order. The original interface binding is absent from debugger variable lists after lowering, including in unoptimized builds. Interface parameters and results, nil, captures, assertions and generic hosts are outside this subset. [Interface lowering](interface.go) · [Interface tests](interface_test.go)

### Local error messages

A binding such as `err := errors.New(text)` can test `err != nil`, compare against another fresh binding and call `err.Error()`. Two calls create distinct errors even with identical text. The [compiler](errormessage.go) verifies that the constructor always returns a fresh pointer to a record holding exactly the argument and that the method only reads that field. It exports this result contract for checked callers. The same proof works for a user-defined constructor.

The local representation borrows the original string. A [trace test](snapshot_linux_amd64_test.go) checks that a snapshot remains live until its text is consumed. Taking the address of the error, copying it, capturing it, replacing it or returning it through general interface code requires additional proofs. [Acceptance and rejection cases](errormessage_test.go)

A checked function can return `error` alone or after a scalar or small pointer-free aggregate. [Inference](errorflow.go) follows local and imported functions through forwarding calls, short declarations, subsequent assignments and named results. Each path must lead to nil, an immutable package error or a verified constructor with literal text. A recursive group cannot certify itself. The [compiler](errorresult.go) passes static text and an identity tag in place of the interface. Only nil has the empty tag. Two fresh return values cannot be compared with one another.

```go
func decode(b byte) (digit int, err error) {
    if b < '0' || b > '9' {
        err = errors.New("invalid digit")
        return
    }
    return int(b - '0'), nil
}

func read(b byte) (int, error) {
    return decode(b)
}
```

After `n, err := read(b)`, callers can test `err != nil` and read `err.Error()` along the non-nil edge. The [guard check](errorguard.go) also follows short-circuit expressions and the surviving path after a return, break or continue. A second `n, err = read(c)` needs its own check. A write anywhere inside a loop can invalidate an outer proof on the next iteration. The [tests](errorflow_test.go) cover reused bindings and guards, shadowing, discarded results and forwarding across three packages.

[Named results](erroroutput.go) start at zero. An interrupted assignment leaves the last complete pair available to the recovering frame. An explicit discard still executes the call and its argument effects once. The representation excludes dynamic error payloads, address-taking, aliases that expose identity, closure capture, indirect calls and unchecked access to the message.

### Package errors and I/O methods

For a declaration such as `var ErrDone = errors.New("done")`, the [compiler](sentinel.go) checks the initializer and consumes each reference. Taking its address, writing through an import or constructing the message with a side effect fails the check. Export data carries the literal. The defining package path and variable name supply identity. This keeps two errors with identical text distinct across packages. [Import tests](sentinel_test.go)

A checked local can start with `var err error`, an explicit nil, a package error or a checked call. In `if err == io.EOF`, the true arm proves that `err.Error()` has a receiver. The false arm can still include nil. The same proof applies to [verified comparisons](errorcompare.go) such as `errors.Is(err, io.EOF)`. Only comparable, unwrapped messages qualify. Types with custom matching or traversal methods are outside this subset.

The [checked io declarations](../../../../io/ownership.go) include the package errors and interface definitions. Each interface use must pass the receiver, argument and result checks. The [method tests](errormethod_test.go) exercise calls like these with a local or imported concrete reader.

```go
var r io.Reader = source
p := make([]byte, 1)
n, err := r.Read(p)
if err == io.EOF {
    return
}
if err != nil {
    println(err.Error())
    return
}
if n == 1 && p[0] == 'A' {
    println("matched")
}
```

The [read loop](testdata/bench/readloop/main.go) switches between a byte reader and a reader represented by an empty struct. A generated dispatcher forwards both results. Every possible target needs a checked method body. A single pointer receiver may update its state. Replacing the pointer binding, converting a method to a stored function or exporting an arbitrary interface value remains unsupported.

### Passing an interface

```go
func read(r io.Reader, p []byte) (int, error) {
    return r.Read(p)
}

func fill(r io.Reader, p []byte) (int, error) {
    return io.ReadFull(r, p)
}
```

A private helper in the executable can take a named nonempty interface. The compiler groups direct calls by concrete receiver type in parameter order. For one or two interface parameters, it checks a separate body for each distinct tuple. For example, passing an integer reader and a pointer reader in the opposite order produces two bodies. Wider signatures still require one consistent type per parameter across all calls. A [worklist](interfaceparam.go) follows forwarding calls in any order, including cycles. Each receiver must come from a concrete value or a local binding with a single typed slot. Passing a local value reads the copy made at assignment. Passing a pointer subjects all uses to the same move and borrowing checks as a direct method call. Named slices and strings can also cross a synchronous interface call as local variables or parameters. The [specialization pass](interfaceparam.go) removes the conversion before borrow checking and keeps the original owner visible. Storing one of these headers in an interface, saving the call in a defer or launching it as a goroutine remains unsupported.

A direct synchronous call can pass the address of a local scalar or small pointer-free aggregate as its receiver. The [specializer](interface.go) leaves the address expression at the original call site. Two exclusive arguments pointing to the same local are rejected, including a combination of a saved pointer and a direct address.

Libraries can export [typed bodies](interfacetemplate.go) for these calls. An exported template has no machine code or callable summary. The [package reader](../noder/ownershiptemplate.go) makes private copies in the executable and follows forwarded calls. As with private helpers, the reader specializes templates with up to two interface parameters. This bounds the number of copies per declaration by the square of the number of receiver types. Each copy must pass the same checks as a private helper. The [package loader](../../../go/internal/load/ownershiptemplate.go) includes methods used through forwarding calls, even when an exported function delegates to a private helper in the same package. The checks reject indirect calls, captured parameters, storing the interface in a global and conflicting receiver types. Building an archive alone checks parameter uses. The concrete borrow and method checks run when compiling the consuming executable.

The checked library uses [the same functions](errorapi_test.go) as ordinary Go for `io.ReadAtLeast` and `io.ReadFull`. The [progress proof](readprogress.go) requires a provable result count from a concrete method. An imported method needs a [checked summary](methodsummary.go) establishing the same bound for nonempty buffers. It handles zero, one, the length of the supplied buffer and the result of `copy` into that buffer. An unmodified local may hold the count. The proof requires a stable slice header and a single increment of the named result. Each read is made with at least one byte remaining. Adding the returned count cannot overflow or advance past the end. A reader returning zero and nil indefinitely may still prevent progress, just as in ordinary Go.

A [caller](readcount.go) may use the returned count to prove a minimum buffer length. For example, after `n, err := io.ReadFull(r, p)` and `if err != nil || n != 4 { return 0 }`, the [word decoder](testdata/bench/readerpair/main.go) can read four bytes. Every return from the loop function must preserve the count or return zero. Wrappers must forward the slice and both results unchanged. The count is valid for the immediately following test, including an if initializer or a short-circuit return. Only the lower bound on the unchanged slice survives a later reassignment of the count. No such bound follows from a call to an arbitrary method named Read.

### Optional methods and stream copies

A synchronous helper can use a sequence of [leading type assertions](interfaceguard.go) of this form.

```go
if sw, ok := w.(io.StringWriter); ok {
    return sw.WriteString(s)
}
```

The checker determines the concrete receiver independently of the body reader. It chooses the first matching interface in source order. The asserted value must be used only for the immediate method call. A stored method, another use of the asserted value or an unverified assignment is rejected.

[io.WriteString](../../../../io/ownership.go) borrows the text for a StringWriter. For other writers it creates an independent byte slice and calls Write once. The [method directory](methodsummary.go) distinguishes methods that can inspect buffer capacity from methods that can only inspect length, nilness or bytes. The latter may modify bytes. That distinction is separate from the read-only and read-count proofs.

[io.Copy](copyio_test.go) tries WriterTo before ReaderFrom. An eligible exported method can take one named interface argument. The [unified reader](../noder/ownershiptemplate.go) makes a private copy with the receiver as an explicit first argument. The checker verifies the original method, parameter and result types, concrete arguments and effects. Importers can also call such methods directly. A [forwarding chain](../../../go/internal/load/ownershiptemplate.go) keeps the called methods and typed bodies available across package boundaries. Implicit receiver wrappers, stored interfaces and escaping arguments remain outside this rule.

When neither method applies, Copy uses the ordinary 32 KiB buffer size for the supported sources. It processes bytes returned with an error before handling that error. A [read prefix](readprogress.go) such as `buf[:n]` needs an unchanged count from a checked method on the same unchanged, nonempty buffer. A method named Read alone provides no bound. [Tests](readprogress_test.go) replace the count and the buffer, take the count’s address and try a different capacity limit. LimitedReader and general file and network I/O remain outside this library subset.

[CopyBuffer](../../../../io/ownership.go) uses the provided slice with its original capacity. A nil argument takes the default path. A non-nil empty buffer would panic before method selection. The compiler rejects that call even with a WriterTo or ReaderFrom implementation. The [parameter analysis](bufferparam.go) checks every incoming argument and follows direct forwarding calls. Nil can be filtered by a leading return only when that branch never uses the original buffer. Unknown lengths, changed headers and cyclic forwarding cannot prove a nonempty input. [Comparisons with ordinary Go](copyio_test.go) cover a subslice, spare capacity, nil and competing optional methods. A worker must also prove that copying will stop. A [finite reader](finitestream.go) always returns a known non-nil error, or tests a counter in its receiver and decrements that field by one on every successful read. A signed counter tested against zero can wrap before reaching zero. This gives no useful latency bound. The compiler records the termination proof separately from the bound on the number of bytes. After lowering errors, it verifies that each trip around the loop uses the same exclusive receiver and that the exact error tag from the read controls the exit. [Worker tests](finitestream_test.go) cover skipped tests, replaced errors, aliases and counters that never reach zero.

A [worker filling a buffer](finitestream.go) with `io.ReadFull` or `io.ReadAtLeast` can also use an endless reader if every successful read makes progress on a nonempty destination. The compiler rechecks the lowered loop, including the remaining suffix, count update and error test. An exclusive finite reader may return zero with nil while consuming its finite budget. A positive count alone cannot justify an unbounded copy to EOF. The [worker tests](finitestream_test.go) cover short input, short buffers, empty requests and readers that can stall.

The [stack test](bootstrap_linux_amd64_test.go) checks that WriterTo can run without reserving the 32 KiB fallback buffer.

### Exceptional exits

A function with no results or only integer, Boolean and static string results can recover an explicit panic. An unconditional handler at the top level protects subsequent operations. A [conditional handler](recoverybranch_test.go) in a block, if or switch runs only if execution registered it. The compiler saves explicit literal or pointer-free local arguments at registration. It reads captured slots at exit. Conditional registrations cannot repeat across loop backedges.

On a panic, an active handler consumes the pending failure. An inactive handler leaves it for earlier registrations or a protected caller. The [exit verifier](unwinddefer.go) checks the failure bit and the separate failure return. A failed call cannot commit any of its result values. If a panic could escape every checked handler, compilation fails.

A [generic helper](recoveryshape.go) in package main may report failure through a private scalar result convention. Its shape and all calls must be local. Only an unused implicit dictionary capture can be removed from the handler. The compiler preserves the exact result types from the callee through the guard, then restores the caller's scalar type on success. [Tests](recoveryshape_test.go) distinguish a Boolean return value from the failure bit. An imported generic body that would need the private convention is rejected.

```go
func check(n int) {
	if n < 0 {
		panic("negative")
	}
}

func valid(n int) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	ok = true
	check(n)
	return
}
```

A deferred literal can begin with `recover()` or `_ = recover()` to discard the result. Its remaining statements run on both normal and exceptional exits. The [compiler](recovery.go) saves explicit scalar literals and local slots when registering the handler. It reads captured variables at exit. Argument expressions that could panic during registration, variadic lists and pointer arguments are outside this handler contract. A handler must never intercept failure while its own arguments are evaluated.

The handler can test whether a panic occurred. It can read and write scalar locals, parameters, named results and small pointer-free arrays and records in the enclosing frame. The compiler borrows their addresses so the handler observes changes made by later defers. It evaluates a scalar or static string panic argument once. During unwinding each frame runs registered defers in reverse order and releases its remaining owners. Only the innermost active recovery guard succeeds. An earlier handler observes a normal exit once a later handler has recovered. After recovery the function returns the final named results and zero values for unnamed results.

A panic can pass through direct calls, including [checked library calls](importunwind_test.go). Each unprotected call propagates the obligation to its caller. Every path in the final program must reach a registered handler. A resultless function reports failure with a Boolean. A fresh pointer is always non-nil on success, so a factory can report failure with nil. The checker requires an immediate test before accepting the owner.

The [export record](summary.go) identifies the failure convention. The caller first checks the Go source signature. It then restores the checked result layout and verifies each use of the function. A changed failure convention invalidates the old caller's package fingerprint. An exported factory must take only pointer-free arguments and return one unnamed fresh pointer. Functions with pointer-free results can also take synchronous borrows. Stores through an exclusive borrow remain visible on failure. A recovered call can never publish an uninitialized result. The exported convention excludes methods, generic functions and variadic calls.

A failure during a parallel assignment releases earlier fresh results in reverse order. Pending transfers still belong to the original variables. No destination has changed when deferred calls begin. [Result checks](acquire.go) · [Release order tests](acquire_linux_amd64_test.go)

Recursive calls can propagate a fault when the [stack check](recursion.go) proves descent and the [call graph](unwind.go) proves protection. Each member must test the same integer parameter type at entry, stop at the base case and strictly decrease that parameter on every recursive edge. A disconnected cycle or a second unprotected caller cannot establish a handler. The failure signal propagates to each caller until a registered handler cuts the path. Each activation runs its defers and releases its own allocations. The [graph fuzzer](unwindgraph_test.go) compares the analysis with transitive closure. [Native tests](recursion_linux_amd64_test.go) trace unwinding through a growing stack.

For one or more pointer-free results the [compiler](unwindvalue.go) adds a final failure bit. It evaluates nested calls in source order for supported arithmetic, comparisons and eager argument expressions. It stops at the first failure. Calls behind a short-circuit operator and calls nested under potentially trapping operations still require a separate statement. A direct assignment or return stores all results in temporaries and checks the bit before writing any destination. A [standalone call](discard_test.go) also checks failure when the caller discards every value. An escaping panic leaves the original variables intact, even for repeated destinations. The [independent check](unwindvalue_test.go) rejects missing or reversed guards, repeated slots, mismatched types and reads of a failed result. [Tuple tests](unwindparallel_test.go) cover calls that forward a result through several frames and implicit division faults.

For `p, result = cell(*p+1), adjust(i)`, the [replacement plan](replace.go) stages the new allocation before calling `adjust`. If that call fails, the handler still sees the old `p` and `result`. The caller releases the temporary allocation. Side effects of completed calls remain visible. A parallel assignment or return with several scalar calls also stages the results until all calls succeed. [Evaluation order](unwindparallel_test.go) · [Rollback traces](unwind_linux_amd64_test.go) · [Verifier mutations and fuzzing](replaceaudit_test.go)

In functions that hold slices from checked factories, a [guard](bounds.go) can send a failing operation directly to cleanup. The [frame verifier](fixedaudit.go) checks the releases on this branch independently of the normal exit. A deferred call can borrow a scalar stack slot, including a named result. A pointer to a slice element still requires a separate lifetime proof. These new guards apply to complete statements with eager operands. A nested short-circuit check does not qualify.

The [fault checks](bounds.go) also handle selected array, slice and string bounds failures, division or remainder by zero and negative shift counts. A guard requires stable operands and can include pure integer arithmetic. A guarded scalar store requires a side-effect-free right operand. An implicit fault can cross private call boundaries if every caller provides a proven path to an active handler. An exported function can also propagate selected faults on unchanged input parameters before its first branch or defer. An explicit zero test can establish that a divisor is nonzero, even when negative. Reassignment, passing the variable by address and narrowing conversions prevent that inference. If a guard cannot be emitted, the build still fails when a reachable panic operation remains after optimization. [Failure and success cases](implicit_test.go) · [Rollback and release traces](implicit_linux_amd64_test.go) · [Old-value liveness](guardinit_test.go)

A [deferred literal](recovery.go) may start with a direct comparison to nil or name the result of `recover` in a short declaration. The comparison must be its only use. The handler can use either comparison order, a normal branch and statements following the guard.

```go
func checked(n int) (valid bool) {
	defer func() {
		if r := recover(); r == nil {
			valid = true
		}
	}()
	check(n)
	return
}
```

When the normal path has effects, [exit lowering](defer.go) passes the final panic status to the handler. A failure in a deferred call sets the status even if the function was returning normally. The [verifier](unwinddefer.go) checks that the pending status reaches the correct call exactly once. [Differential tests](recovery_test.go) cover short-circuit evaluation and [mapping traces](unwind_linux_amd64_test.go) check the lifetime of captured owners during recovery.

A recovery guard may continue with a short-circuit condition such as `recover() != nil && *p == 1`. The right operand runs only during recovery. A worker can catch a panic from its own helper. A goroutine cannot pass a panic to its parent. The compiler rejects unwinding through indirect calls and deferred calls without a checked failure convention. It rejects inspection of panic payloads and writes through captured owner pointers. Captures require a nongeneric enclosing frame and a handler without nested function literals. Runtime faults and failed internal invariants can still terminate execution without unwinding.

A resultless helper registered after a recovery guard may itself panic. For example, in the following function the helper runs even if the body panics. A failure in either place invokes the handler once.

```go
func finish(fail bool) {
	if fail {
		panic("finish")
	}
}

func run(body, cleanup bool) (failed bool) {
	defer func() {
		if recover() != nil {
			failed = true
		}
	}()
	defer finish(cleanup)
	if body {
		panic("body")
	}
	return
}
```

[Deferred calls](defer.go) run in reverse order. Between handlers, a temporary flag records whether a panic is pending. Each update evaluates the helper before consulting the flag. Recovery consumes the flag. An earlier registered call can start a new panic for an outer handler. For a [bounded loop](rangedefer.go), replay clears each registration before invoking the helper. The generated function returns its accumulated failure status after the last invocation. The [verifier](unwinddefer.go) checks the reverse index, registration masks, updates, return and handler. [Release tests](unwind_linux_amd64_test.go) borrow a page in each helper and check that each helper frees it before its caller recovers. A fallible defer still requires an earlier unconditional handler in the same function.

A [worker entry](workerexit.go) in main can call `runtime.Goexit()` directly. Every reference to that entry must be a launch. This includes eligible literals in a wait group. The compiler checks runtime names before constant folding, then replaces the complete statement with a return only after checking all launch sites. A [test](workerexit_test.go) distinguishes the normal exit from a panic in a deferred helper. The former skips recovery. The latter still invokes the registered handler. Neither continues after the exit. [Traces](workerexit_linux_amd64_test.go) check the final deferred read, page release and stack retirement. Private resultless helpers may call Goexit when every path back through their callers ends at a worker launch. A hidden Boolean distinguishes an ordinary return from goroutine exit. The caller immediately tests it and runs its own exit sequence when set. A separate [verifier](workerexitaudit.go) checks each original site and all references to affected helpers. A three-frame trace checks that inner deferred borrows complete before each page is released and the outermost borrow remains valid. Calls from the main goroutine, indirect or deferred uses and helpers shared with ordinary callers remain unsupported.

A range may consume a [literal array or slice](rangeliteral_test.go) of scalars directly. A temporary slice has positional elements and fits the same stack budget as a variadic argument pack. The loop cannot retain a reference to its backing array.

[Call analysis](unwind.go) · [Recovery lowering](recovery.go) · [Behavior tests](recovery_test.go) · [Release traces](unwind_linux_amd64_test.go)

#### Measuring recovery

The [decoder](testdata/bench/decode/main.go) attempts 4,194,304 reads of a four-byte word through `binary.BigEndian.Uint32`. The final three offsets per 1,024 attempts cause a bounds failure before entering the decoder. Each of the 12,288 failures must recover and contribute zero to the checksum. The [51 alternating samples](testdata/bench/results/linux-amd64-v21-decode.json) ran after the compiler suites on CPU 4, with `GOMAXPROCS=1` and `GOAMD64=v1`. Compiler time covers the main package alone. Wall time includes startup. Peak RSS is sampled.

| Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | Median peak KiB | Attempts/s |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Ordinary | 11.46 | 36.63 | 44.37 | 33.43 | 2,000 | 114,518,673 |
| Ownership | 11.40 | 21.23 | 30.34 | 19.08 | 32 | 197,606,264 |

Reproduce with `GOMAXPROCS=1 GOAMD64=v1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --samples 51 --workload decode`.

The [guarded lookup](testdata/bench/guarded/main.go) reads 4,194,304 elements and recovers 4,096 bounds failures across calls. The [string loop](testdata/bench/runerange/main.go) decodes 16 MiB of mixed ASCII and UTF-8. Each pair uses 51 alternating samples on one CPU. Wall time includes startup. Peak RSS is sampled. The compile time covers the main package without linking.

| Workload | Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | Median peak KiB | Throughput |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| [Guarded](testdata/bench/results/linux-amd64-v14-guarded.json) | Ordinary | 11.85 | 32.54 | 46.45 | 29.64 | 1,784 | 128,900,030 calls/s |
| Guarded | Ownership | 11.54 | 15.72 | 21.93 | 14.02 | 36 | 266,846,978 calls/s |
| [String loop](testdata/bench/results/linux-amd64-v14-runerange.json) | Ordinary | 10.63 | 19.89 | 28.50 | 18.14 | 1,688 | 843,311,249 bytes/s |
| String loop | Ownership | 10.49 | 16.40 | 20.82 | 14.76 | 56 | 1,022,934,859 bytes/s |

The [unwind workload](testdata/bench/unwind/main.go) calls a private helper one million times and recovers once per 64 calls. The [unwindheap workload](testdata/bench/unwindheap/main.go) makes 100,000 calls, with pointer replacement, slice growth, a local map and recovery on every other call. Both verify the final sum. On a shared Linux/amd64 host, 51 alternating samples per mode gave these medians.

| Workload | Mode | Compiler ms | Process ms | Process CPU ms | Peak RSS KiB | Calls/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| [unwind](testdata/bench/results/linux-amd64-unwind.json) | Ordinary | 11.16 | 13.69 | 12.09 | 1,664 | 73,049,423 |
| unwind | Ownership | 10.14 | 3.90 | 3.27 | 20 | 256,204,045 |
| [unwindheap](testdata/bench/results/linux-amd64-unwindheap.json) | Ordinary | 11.86 | 30.77 | 27.47 | 6,544 | 3,249,736 |
| unwindheap | Ownership | 11.78 | 9.78 | 8.50 | 28 | 10,229,791 |

Process measurements include startup. The harness samples Linux VmHWM and measures the compiler separately from linking. The checked runtime is much smaller and each panic carries only a status bit across the call. These results do not isolate the cost of collection or predict application performance. Small compiler timing differences varied between runs. Reproduce from this directory with an available CPU in place of CPU 0.

```sh
for workload in unwind unwindheap guarded runerange; do
    GOAMD64=v1 CGO_ENABLED=0 GOMAXPROCS=1 GOFLAGS=-buildvcs=false \
        taskset -c 0 python3 testdata/bench/measure.py /path/to/bin/go --workload "$workload" --samples 51
done
```

### Limits

Close with outstanding senders, concurrent mutation of wait queues and selector lists, shared pointer borrows across goroutines, general-purpose maps, general addressable package state and shared mutable aggregates, general panic unwinding, arbitrary deferred closures, cgo, unsafe, reflection and the usual OS and I/O packages are outside this stage. Only compatible source packages can participate. Unsupported programs can fail in the compiler or when the linker detects an unsupported runtime dependency. The mode provides no general standard-library compatibility or formal safety proof.

A single receive can supply the right operand of `+=`, `-=`, `*=`, `&=`, `|=`, `^=` or `&^=` on a local integer, including a parameter or named result. For example, `sum += <-ch` receives once and updates `sum` after the receive completes. It uses the same channel checks as a standalone receive. A closed and drained private channel supplies zero. When main exits with the worker parked, the worker releases its owners without executing the pending update. Projected destinations, nested receive expressions and operators that can panic require a separate receive statement. [Differential tests](compoundreceive_test.go) · [Worker lifetime tests](worker_cleanup_linux_amd64_test.go)

### Dependency compatibility

The checked [encoding/hex](../../../../encoding/hex/ownership.go) exposes EncodedLen, DecodedLen, Encode and EncodeToString. A [fixed-rate writer](stride.go) with two scalar slices can export the number of destination elements needed per source element. Callers prove that the exact source length fits in the destination length divided by the rate. The verifier rechecks both bindings and the writer guards entry. Only a fresh, unchanged range key from the second slice can discharge the corresponding index checks in the first. Rates from 2 to 128 are supported. A dynamic input of unknown length, insufficient destination length or a retained indirect call is rejected. Decoding and streams are still unsupported.

The [allocation check](sized.go) bounds products of nonnegative counts capped by `min`, checking for overflow before multiplication. This lets EncodeToString reserve its output buffer and return a string that owns the complete allocation. The [ledger](ledger_linux_amd64_test.go) measured 4,096 generations for 4,096 kilobyte inputs with one live 2,048-byte object and no resizes.

The driver selects checked standard library files with the internal build constraint `goownership.std`. The same `-ownership` flag selects them for listing and building. It also enables the conventional `purego` tag, so packages can supply portable Go implementations of assembly routines. This affects source selection in applications and dependencies. They are subject to the same ownership checks as application code. Code using an unavailable declaration fails to compile. A package's presence does not imply that all its APIs work.

[Word readers](wordreader.go) can load an unsigned 16-, 32- or 64-bit integer from a borrowed byte slice. A leading bounds hint and a pure expression of byte conversions, shifts and bitwise OR must account for every byte in little- or big-endian order. The compiler checks named functions, methods on empty structs and simple forwarding wrappers across packages. At a verified assignment or return it evaluates the slice once, retains the length guard and lets SSA combine loads. Calls through `//go:noinline` declarations and builds using `-l` keep the original call. [Differential and assembly tests](wordreader_test.go) cover unaligned input and expressions with similar syntax but different effects.

The checked [strings implementation](../../../../strings/ownership.go) supplies `Compare`, `EqualFold`, `HasPrefix`, `HasSuffix`, `TrimPrefix`, `TrimSuffix`, `TrimLeft`, `TrimRight`, `Trim`, `TrimSpace`, `Cut`, `CutPrefix`, `CutSuffix`, `Index`, `LastIndex`, `Count`, `Contains`, byte and rune searches and searches for any rune in a set. Its functions use ordinary checked Go. The package also supports `Replace` and `ReplaceAll`. A negative count replaces every match. For an empty pattern, a range loop finds UTF-8 boundaries and the original bytes are copied verbatim, including malformed encodings. The result owns independent storage. Even an unchanged nonempty result is copied. The [frame verifier](fixedaudit.go) identifies the saved snapshot and requires the scratch space to be released before return. [Mapping traces](snapshot_linux_amd64_test.go) check that the result survives until the caller finishes using it.

The search loop filters candidates by one byte and uses a rolling hash when the filter is ineffective. Equality always checks the actual bytes. The [tests](stringssearch_test.go) cover colliding hashes, overlapping matches, malformed UTF-8, every byte value, worker calls and mutable source buffers.

[Window proofs](window.go) use a stable range key and length comparison to check both endpoints of `s[end-len(t):end]`. A dynamic two-index slice requires the facts `0 <= lo`, `lo <= hi` and `hi <= len(s)` on the same path. The last comparison alone cannot justify reading `s[hi]`. The proofs also cover forward and reverse indexing on the same header and guarded prefixes and suffixes. The compiler refuses to reuse a fact about an overwritten key, a shortened source or a view of another length.

A parser can advance its borrowed input with `b = b[8:]` or `b = b[8:len(b):len(b)]` after establishing `len(b) >= 8`. The [checker](advance.go) follows each path through the loop, including every `continue` that reaches a post statement. The caller retains the allocation base. Advancing a local owner or a parameter with stored loans is rejected. A single-call forwarding function can propagate the callee's minimum length to its own callers. [Parser tests](advance_test.go) · [Word scanner](testdata/bench/scan/main.go)

The checked [encoding/binary source](../../../../encoding/binary/zownership.go) includes the original byte orders, varint decoders and signed append wrapper. Run `go generate encoding/binary` after changing their definitions. The [encoders](../../../../encoding/binary/ownership.go) handle the first nine groups of seven bits and at most one remaining bit. The checked calls to `PutUvarint` and `PutVarint` require a destination of length at least `MaxVarintLen64`, even for short encodings. `AppendUvarint` and `AppendVarint` can grow a nil destination under the same rules as other append helpers. The [tests](byteorder_test.go) check regeneration, fixed-width reads and writes, short destinations, signed and unsigned extremal values and transitions between encoded lengths. Stream and reflection APIs remain unsupported.

A [length contract](prefixcontract.go) recognizes an exported function or supported method starting with `_ = b[k]` for a constant index into its first slice parameter. The caller must prove at least `k+1` elements in the argument's current length. A guard such as `if len(b) < 4 { return 0 }` can establish this fact before `binary.BigEndian.Uint32(b)`. Capacity alone is insufficient. The compiler rechecks direct references after lowering, rejects unverified calls and retains a defensive check at entry. [Contract tests](prefixcontract_test.go) exercise local and imported calls.

A decoder returning a fresh pointer can inherit the input requirement of its first unconditional read or record initializer. For a read on `b[k:]`, the compiler adds the constant offset to the required width and takes the maximum across fields. The [archive](summary.go) carries both the length and the fresh result. For example, a record initialized with `binary.BigEndian.Uint32(b)` and `binary.BigEndian.Uint16(b[4:])` requires six bytes. A [guarded decoder](prefixcontract_test.go) can handle shorter inputs separately.

The [driver](../../../go/internal/load/ownership.go) collects possible uses of each dependency across all importers. File-local import names, dot imports and build overlays participate. When a package is shared with the runtime, the driver includes uses from its implicit importers so they can consume the same archive. The sorted requests enter both the build cache key and the compiler import configuration. A method name may occur in a file that does not import its receiver type. The driver collects exported selectors across the calling package and records possible method names separately from package identifiers. This can conservatively select unrelated methods of the same name. Standalone libraries keep all their functions.

The [compiler](dependency.go) type-checks the package and follows local references from requested exports, initializers, selected methods, wrappers and instantiated functions. An interface call retains matching local methods across receiver types. It also [retains helpers used by generic bodies](../noder/ownership.go) that can be instantiated later. An omitted function has neither machine code nor an ownership summary. Even a scalar call needs a summary across packages. A private pointer-free array can have a constant initializer. Taking a slice of that package array remains unsupported. See the [archive and cache tests](dependency_test.go).

For a dependency with an unsupported import, [declaration selection](../noder/ownershipselect.go) can also omit unreferenced package functions before encoding their generic bodies. It retains all method signatures, initializers and variable declarations. It can omit an unused concrete method body. A selector on a file import that cannot be shadowed identifies a package member. A possible method call retains all matching receivers. Calls through a type parameter or interface also retain matching methods. An [archive test](dependencyselect_test.go) checks that an omitted method still satisfies a constraint but cannot be called without a summary. An unused generic function is absent from the resulting archive. A stale caller cannot instantiate it. Only `unsafe` and, in the standard library, the bootstrap dependencies `runtime` and `internal/race` are candidates for removing an unused import. The checked code cannot use their APIs. Other package imports remain in place for initialization even when their only references occurred in omitted functions.

In a closed executable build, the compiler can skip an [unused package initializer](initpure.go) when its typed expression consists of supported literals and static references or calls a local constructor that simply returns such a value. This includes a pointer to a struct holding a function value, converted to an interface, and a zero-initialized allocation of a checked pointer-free type. An initializer such as `new(f())` still needs evaluation of the argument. The call arguments must also be inert. A reference from retained code, package initialization or a generic body keeps the variable live. Calls with effects, indexing, dereferencing, type assertions and possible panics still require a checked implementation. No user-written `init` function is skipped.

A [private lookup table](dependency.go) can hold a pointer-free array initialized with constants. Checked code, including worker code, can read scalar projections and range over scalar elements. The checker rejects indexed writes, slicing and address-taking. [Index checks](extent.go) use unsigned widths, constant shifts and nonnegative masks to prove a bound independently of SSA. A stable range key can also serve as a nonnegative shift count even when the count exceeds the operand width. [Tests](table_test.go) cover standard library bit operations and invalid accesses.

A [read-only lookup](frozenlookup.go) can return a pointer into a package slice or nil. The compiler follows aliases and parameter forwarding back to a statically initialized slice of pointer-free rows. All incoming arguments must meet that condition. The caller must check the result in the same if statement that declares it. The non-nil arm may use scalar projections and pass the pointer to a read-only helper. Taking ownership, writing through any path, capturing a result or accessing a missing row is rejected. This is a private specialization. A dependency cannot export one of those helpers or expose the table to another package.

These rules support the standard [Unicode tables](../../../../unicode/letter.go), including simple folding, upper, lower and title case. A [private array index](privateindex.go) can rely on a caller interval only if every reference to the helper is a verified direct call. The [UTF-8 decoder](../../../../unicode/utf8/utf8.go) also uses a packed width field. The [width check](tablewidth.go) considers every byte allowed by the branch, including a possible zero width.

The validators advance a copied parameter through checked suffixes. The [control-flow check](advance.go) replays each advance on all paths. A [generic word reader](genericread.go) can be expanded at an individual call with an eight-byte length proof, leaving the shared instantiation intact. A temporary keeps the read ahead of any following mutation. [Case-insensitive equality](../../../../internal/byteview/fold.go) compares ASCII bytes up to the first non-ASCII byte in either string. The remaining operands can advance by different widths. [Differential tests](unicode_test.go) exercise malformed encodings, case orbits with more than two members and unaligned word reads.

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

The [library qualification run](testdata/compat/linux-amd64-v64-results.json) accepted 102 of 103 programs, including generic recovery, parallel moves, worker reads, caller-provided buffers, stream copies, optional methods, slice and string splitting, generic lists of owners, worker groups, binary encoders and third-party hashing. All 103 ordinary binaries matched the official release. The [hash comparison](testdata/compat/measure.py) checks nil input and an aggregate checksum over 32,776 slices at eight offsets, including every length from 0 through 4,096. The [bounds proof](window.go) compares each width against the remaining capacity before adding it to an offset.

The rejected program compares the result of `uuid.MustParse` with `uuid.NameSpaceDNS`. In [github.com/google/uuid v1.6.0](https://github.com/google/uuid/blob/v1.6.0/hash.go), the namespace itself requires a package initializer that calls Must and Parse. Importing the package also brings in network, time and operating system dependencies. Checked builds reject unsupported initializers, unsafe imports and worker launches in this graph. Dropping package startup just because main calls a single parsing function would change Go semantics.

The 175 benchmark programs passed in checked mode at all four GOAMD64 levels on a v4-capable host. All 700 ordinary builds matched Go 1.27.5 byte for byte. Four further ordinary programs exercised typed atomics, higher-level synchronization, joined errors and byte I/O at each level. The comparison script checks these separately. The reports record executable digests and checked startup symbols. These tests do not qualify other operating systems or architectures.

[GOAMD64 v1](testdata/compat/linux-amd64-v64-results-v1-benchmarks.json) · [v2](testdata/compat/linux-amd64-v64-results-v2-benchmarks.json) · [v3](testdata/compat/linux-amd64-v64-results-v3-benchmarks.json) · [v4](testdata/compat/linux-amd64-v64-results-v4-benchmarks.json)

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

## Built-in output

```go
func show(s string, n int) {
    label := s + "!"
    defer println("length", len(label))
    println(label, n, n > 0)
}
```

The deferred call saves the length at registration. The compiler can release the owned bytes after printing the label. Deferring a reference to those bytes is rejected. A [stable concatenation](snapshot.go) has at least as many bytes as its literal parts, including when every other part is empty. Lengths count bytes, including for UTF-8.

Go's [print lowering](../walk/builtin.go) orders expressions and adds spaces and newlines. The [checked writers](../walk/ownershipprint.go) hold one lock from the first write through the last. By then all argument evaluation has finished. A worker cannot park on a channel or call back into user code with the lock held. The [decimal conversion](../../../../runtime/ownership_string_linux_amd64.go) uses a local byte array and unsigned magnitude, including for the minimum signed value. Writes are synchronous and may block the calling thread. Pointers, slices, floating point values and formatting through `fmt` remain outside this path.

## Lifetimes and code generation

The checker runs on typed IR before inlining. It follows declarations backwards from pointer returns, sends and replaceable slots to identify `new` expressions that need heap storage. A forward walk tracks definitely live owners. At an `if` or scalar `switch`, the checker intersects the live sets from branches that can continue. A heap move into an inner scope transfers cleanup to the new binding and clears the original pointer. The outer cleanup tests that pointer only at sites that may need a conditional release. Stack moves and moves into new declarations at the same depth need no runtime flag. Moving into an existing slot clears the source unless the assignment replenishes it. Local allocations can use Go's existing stack placement. A returned allocation uses an explicit allocation call. The caller releases any remaining owners in reverse slot order at an exit from the owning IR block, including loop backedges, break, continue and early return. A return expression is evaluated before surrounding owners are released. Moving the returned owner removes it from that exit's cleanup list. This stage uses lexical lifetimes and can retain an object beyond its last read.

For a self-append, Go evaluates the operands and reuses capacity or its compiler-provided stack buffer as usual. When the slice needs more memory, the runtime uses Go's capacity growth rule and pointer-free size classes. Large private mappings can grow with Linux `mremap`. When resizing is unavailable, the runtime copies the live elements and releases the previous allocation. A two-word stack record holds the allocation address and size for the next growth or scope exit. A zero record covers nil slices and compiler-provided storage. The checker rejects unproven aliases, spread appends, growth of borrowed parameters and growth during a range or pending defer that borrows the backing array. Iteration over `len(s)` holds only the count and permits growth.

A supported `defer` saves its argument values at the point of registration. Each conditional site has a local registration flag. A normal exit replays these sites in reverse source order. For a supported range loop, the caller saves scalar arguments in fixed-size stack arrays and marks the iterations in which each site ran. One generated function per loop drains its registrations in reverse iteration and site order. This preserves the order even when a later iteration returns above an earlier registration. The linker checks the resulting stack bound. An explicit return assigns its result before running the calls, so a deferred write to a named result is visible to the caller. When a saved argument refers to an owner, that owner must stay live until the deferred call. An `if` joins pending borrows from paths that reach the next statement. The checker permits transferring a returned owner to the caller after its pending calls finish.

Ordinary Go can choose different small capacities when it inlines a function that grows or borrows a slice. A capacity query, a view with an explicit upper bound or a call that receives the slice can expose that difference. A checked truncation within the current length cannot expose it. For a growing owner that can use the small buffer, the checked compiler accepts these observations in the main entry or a `//go:noinline` function, with any slice borrowers also declared `//go:noinline`. Compiling the owner with `-l` also establishes a stable frame. The mode uses the default stack-buffer tuning. For unoptimized cross-package builds, use `-gcflags='all=-N -l'`. [Capacity checking](slicecap.go) · [Capacity and allocation tests](worker_slice_linux_amd64_test.go)

Borrow checking uses byte ranges relative to each storage root. A slice grants access up to its capacity, including elements beyond its current length. A zero-capacity slice grants no access. Unknown offsets and zero-sized fields are handled conservatively. Writes through parameters propagate back through the direct call graph. Overlapping arguments can share a root when every overlapping access is read-only. A checked package records which formals of each eligible function can only read borrowed storage during the call. An importing compiler uses that information when checking both the call and its own exported functions. Converting between named pointer or slice types with identical elements preserves the borrowed storage range.

A local pointer can borrow a non-temporary scalar, array or struct on the same function’s stack. A [borrowed aggregate](localaggregate_test.go) must be pointer-free and occupy 1 to 128 bytes. A pointer to a struct can access scalar fields directly. An exclusive call through the pointer excludes overlapping arguments rooted in the original variable. For example, after `p := &x`, both `*p++` and `read(p)` access `x`. Two such pointers to the same variable can be passed to a read-only function. Passing them to a function that can write through either pointer is rejected. Direct accesses to `x` observe writes through `p`. The checker preserves the original Go expressions and verifies after escape analysis that the pointer has a single definition and the original variable stays on the stack.

This form supports block and if-initializer declarations. The pointer can be dereferenced or passed as an immediate argument to a direct function whose result does not alias an argument. The pointer and its root must be uncaptured. Copying, returning, sending or deferring this pointer is rejected. Rebinding is checked separately as described below. An evaluated scalar such as `*p` can still be saved by a defer. Parameters, struct fields, named results and functions compiled over generic shapes are outside this binding rule. Calling a scalar value method through an implicit pointer dereference is also rejected.

### Selecting a borrow at a branch

[Verified reads](sharedread_test.go) can use the selected pointer alongside its original owner. The compiler checks every argument position, including repeated arguments and method receivers. For a local call it propagates writes through callers. For an imported call it needs the parameter's read-only summary. A [backward check](joinloanaudit.go) on the lowered body rejects a conflicting use on any path back to the binding. A deferred call, worker launch or call that returns a reference needs separate lifetime evidence.

A pointer local can select a live source on each path through a branch, switch or loop. Each source keeps its own cleanup. The selection needs no dynamic tag or reference count.

```go
type counts struct{ odd, even, all int }

func count(p *counts, n int) {
	var dst *int
	for i := range n {
		if i&1 == 0 {
			dst = &p.even
		} else {
			dst = &p.odd
		}
		p.all++
		*dst++
	}
}
```

Here `all` is disjoint from both possible targets. Writing `p.odd` instead would conflict on odd iterations. A fresh assignment to `dst` ends the previous selection. A path that has never assigned `dst` cannot reach a dereference.

The [forward analysis](joinloan.go) follows possible sources and overlapping accesses through control flow. A [second analysis](joinloanaudit.go) walks backward from uses after lowering. Each route must reach a binding without an intervening conflict. A write through the selection counts as a possible write to every incoming parameter it can designate. Callers, including callers in other packages, must respect the resulting exclusive borrow.

The selected pointer and any local sources must be declared directly in the function body. Sources can include incoming pointers, independent owners, scalar stack slots, scalar projections, directly indexed slice storage and objects held in private pointer slices. Selected scalar slots must have a single borrower and survive escape analysis on the stack. A copied slice header can obscure a conflicting write, so the checker requires a direct header. Growing a slice of values invalidates element addresses. Growing a slice of pointers preserves the objects, but replacing or releasing an object invalidates its borrows. The [element audit](pointersliceaudit.go) tracks this distinction independently. Captures, transfers, multiple assignment and deferred uses of the selected pointer are excluded.

### Returning a parameter

A private concrete function can return a borrowed pointer when every return names the same parameter and the single result is unnamed and has exactly that parameter's type. The caller preserves the identity of the original storage. For a live owner `p`, `q := identity(p)` moves the existing cleanup obligation to `q`. A call used as a temporary borrow, such as `use(identity(&cell.field))`, retains the original field range. Discarding the result or assigning it back to the same live owner preserves the owner and still executes the call. A returned local `new` is placed on the heap when its path to the result passes through one of these functions.

A directly imported non-generic function with an unnamed pointer result may return a named parameter of exactly that type when every return names that parameter and it is never reassigned. [Mutating the pointee](importrelay_test.go) is permitted if the call has exclusive access. For example, `func Keep(p *Cell) *Cell { return p }` preserves the caller's stack borrow when used as `read(leaf.Keep(&x))`. Passing a heap owner in `next := leaf.Keep(owner)` moves its cleanup obligation to `next`. A separate factory with the same signature can allocate a new owner. The caller distinguishes these contracts using the checked function's export data. Forwarding another call, returning different parameters on different paths, and returning a subfield borrow remain outside the exported rule.

A [pointer-free array or record](aggregateresult_test.go) of 1 to 128 bytes can cross a checked call boundary in either direction. Returning a value copies it before deferred writes and storage release. Direct callers can compare comparable results, pass them onward or receive them alongside a Boolean or a checked error. A pointer-containing record still needs ownership tracking for each component.

Named functions can return multiple scalars and small pointer-free values, including named types and eligible generic instantiations. Direct calls can be assigned to variables or blanks, or forwarded by `return pair(x)`. The compiler checks arguments even if every destination is blank. It retains simultaneous assignment, including swaps and repeated destinations. Return operands are assigned simultaneously before deferred calls and releases. Named results remain visible to deferred calls. [Examples and tests](results_test.go)

A direct call returning several scalars can be an expression statement. The compiler checks its arguments even though no values are stored. A deferred call still requires a zero-result helper. Ordinary archives cannot supply checked calls.

Checked archives record the formal count, result origin and read-only parameter bitmap. The result tag identifies scalar results, a fresh pointer, a fixed slice allocation, a returned slice view or a pointer returned from one of the formal parameters. A fixed slice certificate carries the original capacity and element width. Its caller embeds the exact allocation size in the release. The linker checks package fingerprints across import edges, including re-exports. A static view certificate carries the low, high and maximum bounds, including omitted indices. A dynamic one identifies a borrowed input and records whether the result always preserves its length. Rebuild checked archives and their callers together when the version changes. Ordinary Go tools retain access to the standard export header.

The checker rejects storing the returned address of a borrowed stack slot in an owner, moving a pinned owner, borrowing a temporary allocation this way, and sibling computations that reuse the root of a returned pointer while another argument still borrows it. A scalar copied from that pointer carries no borrow into the outer call. The export linker rejects a private function with this return contract if another package could see it through exported generic code.

Methods and generic instantiations do not publish this summary. A malformed record for the current version is a compilation error. Missing or unknown records supply no proof to an importing caller. The low-level compiler debug setting `-d=syncframes` must be consistently enabled or disabled across checked packages because the export linker copies referenced data verbatim. Different frame counts are supported when markers are enabled.

Inlining is disabled in this mode because the inliner can reload the original body from unified IR, before cleanup insertion. Normal escape analysis, SSA optimization, bounds-check elimination, machine code generation and the linker's nosplit stack checks still run. An ownership link starts reachability at a dedicated process entry. It rejects reachable executable code outside checked packages and a small list of runtime functions. This catches hidden allocator and panic calls introduced by lowering. The linker bounds each supported call chain. Small programs use the Linux initial stack. Larger programs use the guarded main stack described below. The compiler rejects disabled bounds checks.

The ownership allocator uses 1,024 slots of 64 bytes and 64 slots of 8 KiB for objects from 65 bytes through 8 KiB. It zeroes at least the requested prefix on acquisition and releases it as soon as its owner leaves scope. The fixed backing storage totals 576 KiB plus occupancy metadata. Oversize objects and allocations that overflow the page pool receive private anonymous mappings that are unmapped on release. [Small objects that overflow the static cells](../../../../runtime/ownership_cell_linux_amd64.go) share mappings of 16 Linux pages. Each page has 63 cells and one header. The occupancy bitmap protects live objects and reserves one bit for publishing or claiming the page. The first header counts pages that still have claims. Returning the last claim unmaps the entire group. A single long-lived object can keep up to 64 KiB mapped. An idle group with no claims cannot stay cached. The small pool uses 16 atomic occupancy words of 64 bits each. The page pool uses one. Most small live sets need only the first word. Acquiring a slot atomically claims its bit before zeroing the payload. Releasing the bit is the last operation on the slot. A receiver can release an allocation on a different worker. The compiler must still prove a unique owner, including after an address is reused. An overflow mapping is released using its original base and byte count.

## Checking parked goroutines

The [schedule test](../../../../runtime/ownership_schedule_linux_amd64_test.go) replays every prefix in its four-operation model against the runtime’s actual send and receive queues. It covers direct operations, repeated select arms, cancellation at each waiting position and closure without pending senders. A simple ordered list models the buffered values independently of the runtime ring. Each prefix checks readiness, payload identity and removal of losing registrations before final teardown. The model covers 109,752 prefixes across capacities zero through two and scalar and pointer payloads. It checks queue logic with parked goroutine records. Native handoff and thread tests separately exercise context switches and concurrent execution.

## Native scheduler investigation

The checked handoff runtime uses the upstream `runqputbatch` and `runqget` machine code to publish and consume runnable goroutines on a dedicated P. A single OS thread owns the queue. The goroutine that completes a match publishes its peer, and g0 dispatches the next runnable goroutine. The local ring holds the first 65 runnable goroutines. A FIFO queue links any remaining goroutines through their existing scheduler links. The [consumer](../../../../runtime/ownership_handoff_linux_amd64.go) refills a vacant position before another goroutine can publish work. This preserves runnable order across both queues. Each worker has its own goroutine descriptor and an independently allocated guarded stack. To inspect the runtime archive used to verify the queue, examine its instruction bodies and relocations. From the Go tree root on Linux/amd64, run:

```sh
archive=$(bin/go list -export -f '{{.Export}}' runtime)
GO111MODULE=off bin/go run cmd/link/internal/ld/testdata/ownershipsched "$archive" \
    runtime.newproc1 runtime.runqget runtime.park_m runtime.makechan runtime.systemstack gogo
```

The linker verifies the Go 1.27.5 Linux/amd64 v1 code hash, nosplit bit, zero frame locals and empty relocation table for both queue operations. It restricts their direct callers to the checked publisher and consumer and rejects inlined copies of private queue operations. The publisher verifies the stored goroutine and the single increment of the tail counter. Before entering the native consumer, the scheduler checks that the unsigned difference between tail and head is at most 65 and that the separate runnext slot is empty. An empty take reports deadlock only after checking all launched goroutines for a lost wake. The `-ownership` build keeps the implicit runtime optimized when `-gcflags=all=-l` or `-gcflags='all=-N -l'` applies to the program. Explicit `-gcflags=runtime=-l` conflicts with the verified runtime and produces a build error. Application packages retain their requested optimization settings. When the driver removes runtime flags, `go version -m` reports `OwnershipRuntimeOptimized=true`. The executable test reads native head and tail counters after worker cancellation and compares the linked queue functions with the release archive. [Queue implementation](../../../../runtime/ownership_handoff_linux_amd64.go) · [Native queue test](runqueue_linux_amd64_test.go)

The 200,000-operation handoff benchmark measured 8.62 ms of median CPU time with the native P queue and 33.05 ms with ordinary Go in 31 alternating runs. In a separate comparison of checked revisions, the earlier status-scanning dispatcher took 6.00 ms and the native queue took 8.16 ms. The queue integration added 1,287 executable bytes. Both series include startup on a shared Linux/amd64 host. To reproduce the revision comparison, run `measure.py` with the current Go binary, `--baseline-ownership-go` pointing to the earlier binary, and `--workload handoff --samples 31`. [Ordinary and checked measurements](testdata/bench/results/linux-amd64-965b93bd-handoff.json) · [Checked revision comparison](testdata/bench/results/linux-amd64-965b93bd-handoff-revisions.json)

For each requested text symbol and ABI, the report includes the object member, raw instruction hash, frame locals, nosplit bit, ordered relocations and decoded indirect call and jump instructions. An unrecognized instruction or missing symbol fails the command. Zero-width marker relocations stay visible. Archive symbol references are meaningful within the reported member and build. The report covers the named bodies. Following data references, proving possible targets and bounding work across goroutines require separate checks.

For the Go 1.27.5 Linux/amd64 runtime, the channel constructor has three calls to `runtime.mallocgc`. The local run-queue reader is a zero-local nosplit leaf. The private `gogo` assembly has a register jump without a call relocation, and `systemstack` includes an indirect jump as well as two indirect calls. These findings rule out admitting the stock scheduler through a package-wide runtime exception. The inventory runs as a standalone regression test and has no effect on accepted programs. [Archive reader](../../../../cmd/link/internal/ld/testdata/ownershipsched/main.go) · [Checks against the runtime](../../../../cmd/link/internal/ld/testdata/ownershipsched/main_test.go)

Blocking handoffs use the stock channel's send and receive wait queues. Each goroutine has a waiter descriptor with a stable address. The native dequeue chooses the peer. The mailbox holds the scalar or owned pointer until delivery or cancellation. An unmatched worker is removed from its queue before it resumes to release its payload. A matched worker has already been removed. No waiter holds a pointer into a user stack. A tagged runtime test compares every link against a FIFO model over 10,000 operations. Executable tests read the actual links, G identities and payloads before a match, after a match and at exit. [Runtime](../../../../runtime/ownership_handoff_linux_amd64.go) · [Queue model](../../../../runtime/ownership_waitq_linux_amd64_test.go) · [Executable tests](runqueue_linux_amd64_test.go)

A scalar or pointer exchange supplies only the caller's mailbox. The channel match verifies the native dequeue and returns the removed waiter's mailbox. The running goroutine transfers the word or unique pointer, marks the waiter as matched, and puts the G from its dequeued waiter descriptor on the P’s FIFO before the exchange returns. Its peer can continue executing while the newly runnable G holds a delivered pointer. Native tests inspect the FIFO slot, G status, mailbox and heap at that point in both directions. A cancelled sender can recover an undelivered pointer, and a cancelled receiver owns any pointer already delivered to its mailbox. This ordering is implemented for the existing single-threaded scheduler.

Across 51 alternating runs of each 200,000-handoff benchmark on one pinned CPU, immediate publication changed median process CPU time from 11.25 ms to 11.39 ms for integers and from 11.62 ms to 11.55 ms for owned pointers. Median sampled peak RSS was 40 KiB and 44 KiB respectively in both revisions. To reproduce, run the benchmark script with the new toolchain, `--baseline-ownership-go` pointing to the toolchain at `2f4b5d89`, and `--workload handoff --samples 51`. Repeat with `--workload pointerhandoff`. [All measurements](testdata/bench/results/linux-amd64-83e8c72e-runnable-publication.json)

The linker checks the instructions and inline tree for the three native wait queue operations. Write-barrier analysis verifies that every pointer store in each private specialization comes from the expected upstream method and can only link static nodes through the native queue fields. All other runtime functions retain their ordinary barrier policy. The debug build keeps the required CAS inline body in the implicit runtime dependency. [SSA proof](../ssa/ownershipwait.go) · [Archive tests](../../../link/internal/ld/testdata/ownershipsched/main_test.go)

The native wait-queue implementation in `1607099c` reported the following results for 200,000 scalar handoffs on Linux/amd64 v1 across 31 alternating samples. Both modes ran with `GOMAXPROCS=1`. Wall and CPU times include process startup. Resident memory is the harness's sampled peak.

| Mode | Median CPU | p95 wall time | Median transfers/s | Median sampled RSS | Median compile time |
| --- | ---: | ---: | ---: | ---: | ---: |
| Ordinary Go | 29.81 ms | 58.39 ms | 6.61 million | 1,668 KiB | 10.93 ms |
| Ownership with native wait queues | 11.11 ms | 13.76 ms | 17.05 million | 40 KiB | 10.51 ms |

A separate paired comparison against checked commit `555282b1` measured the cost of adding native waiter registration and validation. Median CPU rose from 8.65 to 11.90 ms for scalars and from 8.46 to 11.73 ms for pointers. Run `python3 testdata/bench/measure.py /path/to/bin/go --workload handoff --samples 31` from this directory. Supply `--baseline-ownership-go /path/to/previous/bin/go` to compare checked revisions, and use `--workload pointerhandoff` for owned pointers. [Benchmark harness](testdata/bench/measure.py)


## Design sources

- The upstream escape analysis proves when storage can live on a goroutine stack. The slice alias pass proves a narrower property that permits reuse after certain appends. The experimental runtime free operation has object-size and layout restrictions and can decline to reclaim an object. [Escape analysis](../escape/escape.go) · [Alias analysis](../escape/alias.go) · [Runtime allocator](../../../../runtime/malloc.go)
- The Go arenas proposal groups lifetimes. Its experimental implementation uses quarantine and collection to govern address reuse. This branch instead requires a unique owner at reuse time. [Go proposal 51317](https://github.com/golang/go/issues/51317) · [Arena implementation](../../../../runtime/arena.go)
- The Rust compiler checks whether two places can overlap by comparing projections from a root. Its drop elaboration tracks which move paths are initialized at each exit. The Go implementation uses the same two questions with Go field layouts, slice capacity and structured control flow. It infers read-only parameters from their uses. The reference checkout was `rust-lang/rust` at `26ea3e3a`. [Rust place conflicts](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_borrowck/src/places_conflict.rs) · [Rust drop elaboration](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_transform/src/elaborate_drops.rs) · [Rust borrow tests](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/tests/ui/borrowck/borrowck-slice-pattern-element-loan-slice.rs)
- Rust restricts which parts of a variable a closure can capture before it infers how that closure can be called. This checker similarly validates the captured storage first. Go escape analysis then selects whether the direct call receives a scalar copy or the address of the enclosing frame slot. [Rust capture analysis](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_hir_typeck/src/upvar.rs#L733) · [Go closure lowering](../walk/closure.go)
- Rust's vector keeps the backing allocation distinct from its initialized elements. The checked Go append preserves the compiler's native stack buffer and tracks heap provenance separately for deterministic release. [Rust Vec](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/library/alloc/src/vec/mod.rs) · [Rust RawVec](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/library/alloc/src/raw_vec/mod.rs)
- Perceus inserts precise reference-count operations and can reuse dead storage in a functional language. Here a single owner suffices for deterministic releases without counts. The paper's guarantees do not establish correctness for Go aliases or shared mutable state. [Perceus, PLDI 2021](https://www.microsoft.com/en-us/research/publication/perceus-garbage-free-reference-counting-with-reuse/)

## Validation and measurement

Run from the repository root with the fork's toolchain. For the native lifetime tests, enable tracing of child processes and install `strace`. Set `GO_TEST_OWNERSHIP_STOCK_LINK` to the absolute path of the upstream linker to exercise mixed-toolchain rejection.

```sh
bin/go test -count=1 cmd/compile/internal/ownership cmd/compile/internal/noder cmd/compile/internal/walk
bin/go test -count=1 '-gcflags=all=-N -l' cmd/compile/internal/ownership cmd/compile/internal/noder cmd/compile/internal/walk
bin/go test -tags=goownership -count=1 -run '^TestOwnership|^FuzzOwnership' runtime
bin/go test -race -tags=goownership -count=1 -run '^TestOwnership|^FuzzOwnership' runtime
GO111MODULE=off bin/go test -count=1 cmd/link/internal/ld/testdata/ownershipsched
```

The focused local distribution run used the following filter. It excluded every package outside this list. The branch workflow runs the unfiltered distribution suite.

```sh
bin/go tool dist test -k -run '^(cmd/compile|cmd/link|cmd/link/internal/ld|runtime|cmd/api|cmd/go/internal/work|cmd/compile/internal/ssa|cmd/compile/internal/ssagen|cmd/internal/objabi|cmd/compile/internal/ir|cmd/compile/internal/typecheck)$'
```

For full distribution tests and benchmarks, run these commands from the repository root.

```sh
bin/go tool dist test -k
python3 src/cmd/compile/internal/ownership/testdata/bench/measure.py ./bin/go --samples 25
```

Checked builds include the compiler and linker content identities in their cache keys. Reinstalling either tool on the same Go release invalidates the affected actions. The driver reads the ownership mark in each checked compiler object before caching it and again when reusing its archive. A `-toolexec` wrapper must forward version queries and the compiler flags to the tool it will execute. The content identities are specific to the host tool binaries. [Build cache tests](cache_test.go)

The tests execute native programs, inspect their ELF symbols, alternate ordinary and checked builds through the same cache, exercise cross-package mode mismatches and check rejection diagnostics. They cover ownership moves, aliases, zero-initialization, pool overflow, early returns and loop exits. A memory-limited subprocess allocates 128 MiB cumulatively in 8 KiB objects under a 32 MiB virtual address limit.

The Linux benchmark runs the workloads listed in [measure.py](testdata/bench/measure.py) in each mode and verifies their results. The small workload allocates a million eight-byte integers. The large workload allocates 16,384 four-KiB arrays and reads their first and last elements. The mixed workload keeps two 4 KiB arrays and one 4,104-byte array live together for each of 4,096 iterations. The defer workload makes a million calls that defer an update to a named result, registering a second update on even inputs. The range-defer workload executes 90,000 bounded loops with zero to eight deferred calls. The append workload grows 512 integer slices to 4,096 elements and sums their contents, reporting appended elements per second. The variadic workload makes a million four-integer calls and checks the accumulated result. The Boolean-map workload constructs a million local maps, updates both keys and deletes one entry in each. The main-stack workload makes a million replacements in a 2 KiB local array. The private-channel workload sends and receives three values one million times. The handoff workload exchanges 200,000 values between main and a worker on an unbuffered channel. The worker-heap variant keeps two independently allocated 16 KiB arrays live across those exchanges and parks the worker before main exits. The pointer handoff workload transfers one 16 KiB owner 200,000 times and checks the updates made through the received pointer. The worker-append workload grows a slice over 100,000 round trips and sends its final sum. The new-handoff workload allocates a fresh 4 KiB page for each of 50,000 round trips. For both defer workloads, throughput counts completed function invocations. Noinline factories keep the allocations across a call boundary. It measures whole-process latency and throughput, user and system CPU time, sampled peak resident memory, file size and the duration of an uncached invocation of the package compiler. Process timing includes startup, and RSS sampling can miss brief peaks. Each trial alternates execution order. The small, large, mixed and replacement workloads measure object turnover. Server latency and concurrent applications require separate benchmarks.

At `8e971774`, 25 alternating samples on one AMD EPYC 9V74 CPU gave a lower median whole-process time in ownership mode for eight of the ten workloads. Mixed-size allocation took 14.64 ms in ownership mode and 6.68 ms in ordinary Go. Slice append took 9.87 ms and 9.43 ms respectively. The 2 KiB stack workload took 2.00 ms and 3.20 ms. To reproduce the CPU settings, prefix the benchmark command above with `GOMAXPROCS=1 GOAMD64=v1 taskset -c 2` on a host where CPU 2 is available. The report includes all ten comparisons. [Benchmark results](testdata/bench/results/linux-amd64-8e971774.json)

A 51-sample comparison measured each scalar-result workload with a million calls and with zero calls. Median whole-process times for add-with-carry were 3.22 ms in ordinary Go and 2.07 ms in ownership mode. The corresponding zero-call controls took 1.41 ms and 0.23 ms, accounting for roughly the observed difference. A cross-package search of a borrowed four-element slice, returning a value and a success flag, took 3.93 ms and 3.30 ms, with zero-call controls of 1.42 ms and 0.24 ms. Subtracting the zero-call medians gives an estimated 1.81 ms in ordinary Go and 1.84 ms in ownership mode for add-with-carry. The corresponding estimates for lookup are 2.51 ms and 3.06 ms, about 22% slower in ownership mode on this machine. Both modes run the same source loop and check its result. Reproduce either control using `--workload scalarresults` or `--workload resultlookup` with `--zero-iterations`. [Timings, CPU, RSS and compile cost](testdata/bench/results/linux-amd64-scalar-results.json) · [Arithmetic workload](testdata/bench/scalarresults/main.go) · [Borrowed lookup](testdata/bench/resultlookup/leaf/leaf.go)

At `d8203777`, 31 alternating runs of each of the 19 workloads used less median process CPU in ownership mode for 16 workloads. Mixed-size allocations took 14.96 ms of CPU in ownership mode and 6.86 ms in ordinary Go, append took 10.10 ms and 9.06 ms, and borrowed closures took 1.64 ms and 1.33 ms. The scalar handoff took 12.63 ms and 32.89 ms. These measurements include startup on a shared Linux/amd64 host with `GOMAXPROCS=1 GOAMD64=v1`. The report includes p95 elapsed time, compiler time, throughput, sampled RSS and executable size for each workload. [Full comparison](testdata/bench/results/linux-amd64-d8203777.json)

The separate native wait queue measurements at `1607099c` include a comparison to ordinary Go and paired comparisons to the prior checked mailbox implementation. [Scalar handoff](testdata/bench/results/linux-amd64-1607099c-handoff.json) · [Scalar revision comparison](testdata/bench/results/linux-amd64-1607099c-handoff-revisions.json) · [Pointer revision comparison](testdata/bench/results/linux-amd64-1607099c-pointerhandoff-revisions.json)

### Tracking individual allocations

The [allocation ledger](ledger_linux_amd64_test.go) uses a test overlay to record acquisitions, successful resizes and releases in the native executable. The parent tracks live addresses, requested sizes and allocation numbers. A moved mapping keeps its allocation number. A reused address receives a new number. The overlay checks zeroed bytes, records a payload word on release and overwrites the retired bytes before returning storage to the pool. It adds no hooks to a normal compiler or runtime build.

The nine workloads cover replacement, maps, pointer transfers, owned slices, string results, recovery, growth and cancellation. Three check released payloads against input sequences. Replacement must retire 1,000,001 generations and use at most two live eight-byte allocations. A worker exchanging a pointer 100,000 times must use a single allocation. Separate tests feed the ledger invalid traces. The log covers allocator operations. It cannot observe every ordinary load or distinguish stale reads that leave results unchanged. System call traces separately cover stack and backing mappings.

```sh
go test -count=1 -v -run '^Test(OwnershipLedger|LedgerReject)$' .
```

### Regression results

At `7595284e`, all 19 benchmark programs built in ordinary mode produced byte-identical Linux/amd64 executables with this fork and the official Go 1.27.5 toolchain. All 38 executables produced the expected output. To repeat the binary comparison, build each `testdata/bench/*/main.go` with both toolchains using `GOAMD64=v1 go build -trimpath -ldflags=-buildid=` and compare the files with `cmp`. The flags remove build paths and build IDs so the comparison includes program code, data and debug information.

The toolchain at `09cb6656` bootstrapped from the official Go 1.27.5 release in a separate checkout and passed the ownership tests. The tests on `579b1932` include all 900 pairs of constant slice windows for a three-element array and 135 control-flow joins for reads, borrows and returns. Another 252 generated call chains matched independent read/write expectations, including 126 rejected conflicts.

The updated executable passed 192 allocation and loop-exit comparisons with independent expected results. A separate nested-move workload issued exactly 2,048 successful mappings and 2,048 successful unmaps. A compile-only sweep of 1,036 import-free upstream main-package sources accepted 82 and rejected 954 without a compiler crash or timeout. Ordinary compilation produced objects identical to the official release for four fixtures. Ordinary executables also cross-linked for linux/arm64 and windows/amd64.

The full Go distribution suite passed on a hosted Linux/amd64 runner at interface-stage commit `a265fc46`. The runner bootstrapped from the official Go 1.27.5 toolchain and exercised `runtime/secret.TestCore` with core files enabled. In the development container both official Go and the fork fail that test because the kernel does not expose `/proc/sys/kernel/core_pattern`. The separate ordinary shared-library suite passed 28 tests and skipped two that require gccgo. [Hosted test log](https://github.com/yaseralnajjar/go/actions/runs/48971879187)

Two review iterations examined archive inputs and symbol origin. The first added a direct-link regression for a data-only native archive member. The second caught a false rejection when a linker edit copied a checked Go symbol into a different internal representation. The linker follows the symbol's originating compilation unit after those edits. The tests cover the original and updated representations, a pure-Go executable, a mixed Go assembly archive, and a dynamic-import directive in a Go source file.

The archive-validation code at `08069d7b` bootstrapped from the official release in a separate checkout and passed the ownership and linker-origin tests. The full distribution run again had only the core-dump failure described above. All 28 runnable extended shared-library tests passed. Each of the six benchmark binaries had identical executable instructions before and after the reviews and produced its expected output.

### Measured results

The code at `09cb6656` and the preceding implementation at `3e1d0f9b` were each measured on the same Linux 6.18.64 x86-64 host with default Go settings. Each row for the updated toolchain summarizes 25 process executions. CPU percentage is summed user and system CPU time divided by summed wall time. The p95 is the nearest-rank estimate.

| Workload | Mode | Throughput (objects/s) | Process median / p95 (ms) | Median CPU time (ms) | CPU | Median peak RSS (KiB) | Median compile (ms) |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 8 bytes | Ordinary | 85,325,564 | 11.72 / 24.36 | 13.71 | 113.2% | 6,336 | 5.95 |
| 8 bytes | Ownership | 176,316,529 | 5.67 / 6.39 | 5.18 | 92.6% | 20 | 6.39 |
| 4 KiB | Ordinary | 1,090,710 | 15.02 / 23.46 | 24.58 | 157.0% | 8,208 | 5.31 |
| 4 KiB | Ownership | 11,037,441 | 1.48 / 1.60 | 0.85 | 58.9% | 28 | 5.74 |
| Mixed | Ordinary | 873,579 | 14.07 / 25.01 | 22.09 | 147.9% | 8,260 | 6.15 |
| Mixed | Ownership | 519,193 | 23.67 / 29.97 | 22.88 | 97.6% | 36 | 6.34 |

| Workload | Previous ownership (objects/s) | Updated ownership (objects/s) |
| --- | ---: | ---: |
| 8 bytes | 172,746,360 | 176,316,529 |
| 4 KiB | 386,415 | 11,037,441 |
| Mixed | 392,612 | 519,193 |

The serial 4 KiB workload went from 16,384 mapping/unmapping pairs to zero. In the mixed workload the count went from 12,288 pairs to 8,192. Its two live page-sized objects compete for one slot, and its third object is larger than the slot. Ordinary Go achieved higher mixed-workload throughput. Process timings include startup and host scheduling. Small timing differences require repeated measurements to distinguish from noise.

### Deferred calls and overlapping allocations

The compiler changes at `bc5ae311` bootstrapped from official Go 1.27.5 in a clean checkout. The resulting toolchain passed the expanded ownership tests. The suite checks 192 combinations of conditional defer registration and early return against ordinary Go and an independent expected result. It also covers argument evaluation order, named results, slice borrows, an imported function, a generic function, and moves along paths with pending calls. A separate compile-only sweep of 119 import-free upstream main-package test sources containing defer or an if initializer accepted 7 and rejected 112 without a compiler crash.

The scoped-initializer test executes 6,000 iterations under a 32 MiB virtual address limit. It transfers owners across nested branches and exercises cleanup on return and continue. The allocator tests retain the second of two page-sized owners while reusing the first slot, spill into a private mapping, and check data isolation and zeroing.

The following measurements are from `55b88cc6` on the Linux 6.18.64 x86-64 host, with 25 alternating samples per workload and mode. Each process produced the expected result. Throughput counts allocated objects for the first three workloads and completed calls for the fourth.

| Workload | Mode | Operations/s | Process median / p95 (ms) | Median CPU time (ms) | CPU | Median peak RSS (KiB) | Median compile (ms) |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 8 bytes | Ordinary | 82,517,429 | 12.12 / 16.20 | 13.49 | 111.2% | 6,332 | 6.66 |
| 8 bytes | Ownership | 171,796,009 | 5.82 / 8.33 | 5.53 | 93.1% | 20 | 6.70 |
| 4 KiB | Ordinary | 667,558 | 24.54 / 53.79 | 32.16 | 138.1% | 8,148 | 7.66 |
| 4 KiB | Ownership | 10,418,336 | 1.57 / 1.86 | 0.94 | 61.7% | 28 | 8.38 |
| Mixed | Ordinary | 759,744 | 16.17 / 29.33 | 25.17 | 141.8% | 8,196 | 7.92 |
| Mixed | Ownership | 824,267 | 14.91 / 19.13 | 14.11 | 94.8% | 36 | 8.04 |
| Deferred calls | Ordinary | 122,983,894 | 8.13 / 11.25 | 8.18 | 102.7% | 1,788 | 7.81 |
| Deferred calls | Ownership | 219,568,325 | 4.55 / 5.71 | 3.98 | 90.5% | 16 | 6.75 |

On the same host, the one-page allocator at `484153dd` processed 482,989 mixed objects/s. Giving this size class a second slot raised that figure to 824,267 objects/s and increased fixed backing storage by 4 KiB. System-call traces counted 8,192 successful map/unmap pairs before the change and 4,096 afterward. The 4,104-byte object still uses a mapping on each iteration.

### Bounded range defer validation

Two Fable 5.2 architecture reviews before implementation and two afterward examined this feature at xhigh effort. The reviewer evaluated the design and reported behavior. Local compiler tests and native execution supplied the verification. The pre-implementation reviews favored frame storage, evaluation before registration, and a shared drain. Post-implementation review prompted checked frame indices and explicit regression cases for backward jumps and indirect calls.

At `8d1096b3`, registration first saves all operands with the same simultaneous assignment used by ordinary Go. It then sets the site's bit. The generated drain clears the bit before calling the saved target. Each access uses an ordinary Go array index. The private counter is checked against the untruncated range bound on each iteration. Disabling optimization with `-gcflags='-N -l'` can leave a reachable bounds-panic call, which the ownership linker rejects.

The 320-case matrix compares call order with an independent expected trace and ordinary Go. The cross-package tests exercise identically named generic definitions and a shared instantiation used by two packages. The owner-return test executes cleanup and deferred calls under a 32 MiB address-space limit. A separate generated corpus of 128 functions produced 662 expected call events in both ownership mode and official Go 1.27.5. Ordinary compilation of that corpus produced byte-identical executable instructions to the official release. The range benchmark made no `mmap`, `munmap`, or `brk` calls under system-call tracing.

The compiler at `8d1096b3` bootstrapped from official Go 1.27.5 and ran the full distribution suite. Its only failure was `runtime/secret.TestCore`, which also failed with official Go because the host lacks `/proc/sys/kernel/core_pattern`. All 28 runnable extended shared-library tests passed. The clean toolchain passed the expanded ownership tests and vet checks at `245f2d0d`.

For the bounded range workload, the same Linux/amd64 host ran 25 alternating samples in each mode. Each invocation registered zero to eight calls. These are whole-process measurements, including startup.

| Mode | Invocations/s | Process median / p95 (ms) | Median CPU time (ms) | CPU | Median peak RSS (KiB) | Median compile (ms) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Ordinary | 7,196,261 | 12.51 / 18.76 | 13.04 | 99.4% | 6,256 | 6.58 |
| Ownership | 42,053,265 | 2.14 / 2.38 | 1.59 | 75.9% | 16 | 7.67 |

### Local slice growth

At `d2a2932d`, five element types matched ordinary Go for contents and every observed capacity transition through 80,000 elements. Fifteen initial length and capacity combinations covered spare capacity, full slices, stack storage, size classes, and page rounding. A loop-exit workload passed under a 32 MiB address-space limit. Ordinary compilation of all six benchmark sources produced byte-identical objects to official Go 1.27.5.

A generated executable exercised 96 differential cases. A test-only runtime overwrote released bytes and checked both pool bitmaps at exit. Every case produced the ordinary Go result. Two additional Linux syscall overlays ran those cases and a scalar self-sourced append workload. One forced 464 moving resizes. The other forced 464 in-place resizes. Their output matched in both configurations. The compiler rejects `s = append(s, s...)`, `s = append(s, s[:1]...)` and capacity-lowering reassignment.

The append benchmark issued 512 fresh mappings, 2,560 successful resizes and 512 final releases. With all resizes forced to fail, it issued 3,072 mappings and released all 3,072 at the original address and size. The Go integration test repeats the accounting using `strace` when the host permits tracing. It covers ENOMEM, EPERM, ENOSYS, EFAULT and EINVAL.

The implementation bootstrapped from official Go 1.27.5 in a clean checkout. The full distribution run reported one failure in `runtime/secret.TestCore`. This host lacks `/proc/sys/kernel/core_pattern`, and the official toolchain reproduced the failure. The extended shared-library suite passed all 28 runnable tests and skipped two requiring gccgo. Ordinary builds of the append workload succeeded for Linux/arm64, Windows/amd64 and Linux/amd64-v3. Ownership builds rejected each unsupported target. A separate runtime-input test exercised 12 invalid combinations of lengths, widths, allocation sizes and provenance. Each took the fatal exit, and its valid control completed normally.

Each benchmark run grew 512 slices to 4,096 integers and read back all values. The table summarizes 25 alternating process executions per mode on Linux/amd64. The compiler timing covers the benchmark package. RSS is the sampled process high-water mark.

| Mode | Appended elements/s | Process median / p95 (ms) | Median CPU time (ms) | CPU | Median peak RSS (KiB) | Median compile (ms) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Ordinary | 114,763,987 | 18.27 / 81.59 | 25.26 | 126.3% | 7,352 | 6.70 |
| Ownership | 212,903,559 | 9.85 / 15.31 | 9.08 | 91.5% | 64 | 7.09 |

### Cross-worker allocator validation

Tagged runtime tests exercise the production allocator on the native Go scheduler. They saturate both pools before releasing any slots, check every live address for uniqueness, dirty and reuse slots, pass owners between goroutines and read an allocation after the receiver's stack grows. Mapping failures and invalid pooled releases take the fatal path. Race builds call the native allocation and free hooks for the entire slot. A regression test requires the detector to report an unrelated data race even when both workers use the same slot in successive lifetimes. Explicit address, payload and syscall checks cover mapped storage. Freestanding ownership programs still run on the single-threaded entry.

```sh
bin/go test -tags goownership -count=3 -cpu=1,2,8 -run '^TestOwnershipPool' runtime
bin/go test -race -tags goownership -count=3 -cpu=1,2,8 -run '^TestOwnershipPool' runtime
```

In a separate test overlay, 80 forced interleavings across both pools exercised a stale bitmap read and reuse of the same address before a suspended claimant resumed. An independent negative control confirmed that the race detector reported two concurrent writers to one live allocation. A sequentially consistent model with two workers and three slots checked 8,640 states and 24,880 transitions for overlapping ownership and premature release. A second model allowed three workers to hand off owners. It checked 17,456 states and 68,130 transitions with two slots. The models cover the bitmap protocol. The runtime tests also verify that the fixed pool spans are in the detector’s address range. Detecting stale pointers after release remains the checker’s responsibility. Rust distinguishes transfer between threads from shared access through `Send` and `Sync`. The Go allocator addresses release on another worker. It does not grant permission to send or share a source-level borrow. [Rust marker traits](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/library/core/src/marker.rs)

The table shows whole-process median and p95 times for 25 runs per mode on the same Linux/amd64 host. The million-small-allocation benchmark pays for two atomic read-modify-write operations per object. The larger and mixed workloads spend more time clearing memory or mapping pages.

| Workload | Previous ownership median / p95 (ms) | Atomic pools median / p95 (ms) | Ordinary Go median / p95 (ms) |
| --- | ---: | ---: | ---: |
| Small | 5.90 / 10.89 | 10.64 / 11.76 | 12.27 / 13.59 |
| Large | 1.48 / 1.57 | 1.51 / 2.63 | 22.41 / 52.33 |
| Mixed | 13.49 / 15.74 | 14.35 / 19.91 | 13.42 / 38.08 |
| Append | 9.37 / 10.38 | 9.47 / 10.61 | 16.28 / 25.13 |

### Cross-package borrow verification

A separate checkout of `ea90bf07` bootstrapped from official Go 1.27.5 and passed the ownership suite. The compiler's ordinary Linux/amd64 standard-library build with cgo disabled made 375 compile invocations. Given the same source, import configuration, build ID and compiler arguments, the release compiler produced byte-identical archives for all 375.

The archive tests change a non-inlinable function from a reader to a writer without changing its signature. Rebuilding the caller rejects overlapping arguments. Relinking an old caller rejects the new package fingerprint. A stale intermediate package also fails with either source import order. Under that earlier archive version, a dependency without the trailer granted no shared access. Both `go/importer` and the release's pinned `golang.org/x/tools/go/gcexportdata` read the checked export data.

A generated three-argument aliasing check covered all eight combinations of writable parameters and all five partitions of actual arguments. It tested local calls, direct imports and wrappers that permute parameters. The compiler rejected exactly the 75 predicted conflicts among 120 calls. A 25-second coverage-guided decoder fuzz run completed 341,902 executions. Checked calls cover named pointer and slice types, variadic slice arguments, a blank leading formal, deferred writes, closure writes and fresh owned results.

The full distribution suite on the clean toolchain completed with one failure in `runtime/secret.TestCore`. Its Linux core-dump test requires `/proc/sys/kernel/core_pattern`, which the test host did not expose. The official Go 1.27.5 toolchain failed the same test on the same host.

A separate-compilation benchmark compiled a leaf package with 256 non-inlinable functions, then a dependent package with 256 forwarders. On this linux/amd64 host, 25 interleaved pairs of each configuration produced the medians below. The baseline was `933ce592` and the updated compiler was `ea90bf07`. Each checked two-formal summary added seven bytes to the archives. Build times varied between samples.

| Mode | Previous / updated wall time (ms) | Previous / updated CPU time (ms) | Previous / updated peak RSS (KiB) | Combined archive size change |
| --- | ---: | ---: | ---: | ---: |
| Ordinary | 134.2 / 138.0 | 119.0 / 123.3 | 29,860 / 29,608 | 0 bytes |
| Ownership | 131.8 / 143.1 | 117.7 / 127.2 | 29,896 / 29,800 | +3,584 bytes |

Reproduce the workload with two compiler executables. The script warms each configuration, randomizes execution order and reports the individual measurements.

```sh
python3 testdata/bench/measure_exports.py /path/to/previous/compile /path/to/updated/compile --samples 25
```

Rust stores compiler facts against a definition identity when exporting crate metadata. Here a checked function owns its borrow summary, including when another function has the same signature. The summary records access through each formal of one concrete callee. [Rust compiler metadata encoder](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_metadata/src/rmeta/encoder.rs)

### Returned pointers across packages

A two-package workload made one million non-inlined calls returning a pointer to a caller's stack cell. Each call wrote the cell, and the caller checked the sum. In 51 alternating runs pinned to one CPU, ordinary Go and checked Go took median process times of 3.24 ms and 2.03 ms. Their p95 times were 3.92 ms and 2.74 ms, median process CPU times were 2.49 ms and 1.56 ms, and sampled median peak RSS was 1,664 KiB and 20 KiB. These timings include process startup. [Measurements and compiler samples](testdata/bench/results/linux-amd64-b9fa102e-returned-pointers.json)

The local-borrow benchmark makes one million non-inlined updates through a pointer to a scalar on the caller's stack. In 51 interleaved samples on Linux/amd64, median process time was 3.93 ms in ordinary mode and 2.79 ms in checked mode, including startup. Median process CPU time was 3.63 ms and 2.44 ms respectively. In a separate 21-sample compilation benchmark, the checked compiler took 807 ms for 10,000 direct address arguments and 915 ms for their named local borrows. A scalar-only control took 306 ms before this change and 308 ms after it. For a single call, the bound and direct forms generated identical optimized instructions and a 24-byte frame. With `-N -l`, keeping the pointer name increased the frame from 40 to 48 bytes. [Measurements](testdata/bench/results/linux-amd64-a912110f-local-borrows.json)

```sh
python3 src/cmd/compile/internal/ownership/testdata/bench/measure.py ./bin/go --workload localborrow --samples 51
python3 src/cmd/compile/internal/ownership/testdata/bench/measure_local_borrows.py /path/to/before/compile /path/to/after/compile --samples 21
```

Separate compilation of 256 factories and 256 callers added 512 bytes to the two checked archives when upgrading from version 1 to version 2. In 25 interleaved samples, median compile wall time changed from 171.27 ms to 167.54 ms. The corresponding reader workload changed from 135.90 ms to 136.16 ms. The ordinary archives retained their sizes. Compiling 256 functions returning their pointer argument and 256 callers took 122.35 ms in checked mode and 119.94 ms in ordinary mode.

```sh
bench=src/cmd/compile/internal/ownership/testdata/bench
GOMAXPROCS=1 GOAMD64=v1 python3 "$bench/measure.py" bin/go --workload returned --samples 51
python3 "$bench/measure_exports.py" "$BASELINE_COMPILE" pkg/tool/linux_amd64/compile --workload factories --samples 25
python3 "$bench/measure_exports.py" pkg/tool/linux_amd64/compile --workload relays --samples 25
```

### Factory release verification

The `release` workload makes one million calls. One quarter return before acquiring an integer from a factory. The others read it and return through one of two cleanup paths. Both revisions produced a byte-identical ownership executable with `-trimpath -ldflags=-buildid=`. With 51 alternating samples pinned to one CPU, median process time was 8.53 ms before verification and 8.54 ms after. Median compilation times were 10.64 ms and 9.84 ms. In a separate 51-sample comparison on the same revision, ordinary Go and ownership mode took 11.55 ms and 8.63 ms per process, with sampled median peak RSS of 5,824 KiB and 20 KiB. The figures apply to this allocation pattern. [Measurements](testdata/bench/results/linux-amd64-f22b1ecb-release.json)

Run both comparisons from the repository root with the baseline toolchain at `$BASELINE_GO`.

```sh
GOMAXPROCS=1 GOAMD64=v1 python3 src/cmd/compile/internal/ownership/testdata/bench/measure.py bin/go --workload release --samples 51 --baseline-ownership-go "$BASELINE_GO"
GOMAXPROCS=1 GOAMD64=v1 python3 src/cmd/compile/internal/ownership/testdata/bench/measure.py bin/go --workload release --samples 51
```

### Private pointer-return validation

The native tests trace 128 mappings of 8 KiB and require each address to be released once before it is reused. The calls cover direct returns, moves through a local, nested conditional cleanup, and defers. A separately compiled caller and linker from `ca8e87c1` successfully consumed a new public factory that uses a private pointer-returning helper. Its 256 allocations had 256 matching releases.

The same 135 control-flow joins are checked for a direct move and a move through a private helper. A second test checks 432 projected field-argument combinations against an independent overlap predicate, including cases where both arguments pass through pointer-returning helpers. A helper consisting solely of a return of its one pointer argument preserves the projected range. The checker still evaluates the argument, including its index and slice bounds. The compiler rejects exposing the private return contract through an exported generic function, including when a private generic helper sits between them. Ordinary Linux/arm64 and Windows/amd64 controls cross-link, and checked builds diagnose the unsupported targets.

Borrowed storage retains its root and byte range through an immediate call result. Reading a scalar from the pointer ends that temporary borrow. Rust's borrow checker similarly records the place that a borrow refers to and tracks where a loan goes out of scope. The Go implementation handles a smaller set of lifetimes, using the checked call and the owner's existing drop location. [Rust borrow sets](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_borrowck/src/borrow_set.rs) · [Rust borrow dataflow](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_borrowck/src/dataflow.rs)

The argument checker records which storage roots an enclosing call borrows through returned pointers. This avoids repeatedly searching each sibling for each pointer. With 1,024 independent pointer arguments, median compiler wall time on this host changed from 274.4 ms to 126.0 ms across 15 interleaved samples per compiler. At 32 arguments, the medians were 8.2 ms and 8.0 ms. The measurements used direct single-worker compiler invocations on one CPU. The in-tree benchmark exercises the same generated program for four argument counts.

```sh
go test -run '^$' -bench BenchmarkPointerRelayChecking -count=15 cmd/compile/internal/ownership
```

The checker also examines scalar expressions used as indices and slice bounds while evaluating sibling arguments. Tests cover both orders of evaluation, all three slice bounds and independent roots. Returning an argument from an immediately invoked closure is rejected at the closure's return statement.

A native Linux/amd64 pressure test completed 262,144 allocations of 8 KiB each (2 GiB cumulatively) under a 32 MiB virtual memory limit. The executable produced the expected checksum and contained the ownership allocation and release functions. In a separate compatibility check, `cmp.Or` ran in both build modes. Checked builds of examples using `math/bits`, `bytes`, and `sync` stopped on unsupported dependencies using unsafe operations or assembly.

In a 15-sample run of the six native benchmarks on this host, the ordinary and ownership median process times were 13.32 and 11.25 ms for small allocations, 19.90 and 1.49 ms for large allocations, and 18.21 and 14.38 ms for mixed sizes. Earlier runs recorded the opposite ordering for mixed sizes. The benchmark script reports CPU, throughput, latency, compilation time and sampled peak RSS for each workload.

### Variadic calls

Immediate direct calls accept individual integer and boolean variadic arguments. For example, `cmp.Or(0, 7)` and `cmp.Or[int]()` both work. An empty argument list passes a nil slice. For a nonempty list the caller provides fresh backing storage, and writes by the callee modify only the copies. The compiler checks each operand for ownership violations before Go's normal call lowering evaluates it. Reading an already moved pointer is rejected. If a fixed argument carries a returned pointer into the call, evaluation of the variadic elements must respect its borrow. A scalar copied from a returned pointer follows Go’s ordinary operand evaluation rules. Existing slice arguments passed with `...` keep their ordinary aliasing semantics.

The compiler rejects a temporary argument array larger than the target's nosplit stack budget and diagnoses heap placement during lowering. The linker checks the whole call chain, including simultaneously live frames. The native tests cover a writable 328-byte constant pack used repeatedly, a retaining library's escape information, and individual and combined frames that exceed the stack limit. A deferred call outside a loop can pass a nil variadic slice. Immediate calls can also use explicit positional slice literals of integers and booleans, including with `...`. Each call receives fresh storage. Deferred nonempty packs and variadic calls deferred in a loop remain outside this subset.

The evaluation-order suite compares 81 combinations of literals, calls with side effects and nested variadic calls against ordinary Go and an independent expected trace. A native benchmark made a million calls with four integer arguments. Its callee compiled to identical instructions in both modes. System-call tracing recorded zero `mmap`, `mremap`, `munmap` and `brk` calls in the checked executable.

Across 25 alternating samples, median whole-process time was 4.47 ms for ordinary Go and 3.86 ms for ownership mode. The corresponding p95 values were 7.37 and 4.63 ms. Median package compilation took 5.22 and 4.92 ms. These measurements include process startup. Run the benchmark script above to measure both modes on a different host.

### Borrowing a map

The [map checker](map.go) accepts a named local table or a borrowed parameter in a direct synchronous call. A parameter can be a map type parameter, including one inferred at an imported generic call. Keys may be integers, Booleans or strings. Values must fit the scalar representation or be empty structs. A map of owned pointers still requires local storage.

```go
src := map[string]int{"x": 2}
dst := make(map[string]int)
maps.Copy(dst, src)
clear(src)
if dst["x"] == 2 && maps.Equal(dst, dst) {
    println("ok")
}
```

Passing the same table twice is safe when both parameters only read. The [effect analysis](effects.go) follows stores, increments, deletes and clears through forwarding calls, including cycles. An active iteration borrows the table for reading. An operation that can write needs exclusive access. For example, `maps.Copy(dst, dst)` is rejected. The compiler records read-only parameters in the package summary. Changing a helper to a writer invalidates an earlier caller with an overlapping argument.

For a [checked call](../walk/ownershipmap.go), the map word holds the address of the owner's descriptor. The compiler verifies the identity of the callee, argument and parameter position after argument evaluation has been ordered. A borrower updates the same descriptor when growing a table. Only the owner registers cleanup. [Mapping traces](intmap_linux_amd64_test.go) cover growth, return, panic recovery and shutdown of a blocked worker. A [second trace](stringmap_linux_amd64_test.go) checks that copying a dynamic key into another table gives each table independent storage.

A zero map can be read, compared with nil, ranged over or passed for reading. Direct delete and clear are harmless on a nil local. An incoming nil borrow uses the runtime's read-only zero value as a descriptor so a nil test distinguishes it from an initialized empty table. A call that might write through a nil map is rejected. A [local alias](mapalias.go) such as `a := m` retains the identity of the source when both names keep the same header. The checker sees reads and writes through either name, including uses under a shadowing declaration. Aliases with a captured or reassigned header are unsupported.

A [deferred call](defer.go) can borrow an incoming parameter or a table declared in the function body. It observes the contents at execution time. The compiler saves the other arguments at registration and verifies each copy of the call on normal and exceptional exits. Block-local owners that would expire before the defer and loop registrations with map arguments are rejected. Returning, capturing or sending a map to another goroutine still requires a different lifetime contract.

In a closed build, the compiler can omit a private bodyless standard-library declaration whose link name is its own symbol when no selected body references it. This permits `maps.Equal` and `maps.Copy` without linking the standard runtime clone implementation. The [dependency test](mapborrow_test.go) confirms that selecting `maps.Clone` restores the rejection and that removing it rebuilds the package correctly.

A loop of the form `for k, v := range src { dst[k] = v }` can use [one runtime call](../../../../runtime/ownership_intmap_linux_amd64.go). The [compiler](../walk/ownershipmaprange.go) checks the exact assignment before and after ordering. Existing borrow checks still require a stable source and an exclusive destination. The optimization applies to integer keys and pointer-free scalar or empty struct values. Both maps must have identical key types and identical element types. A loop with any additional effect keeps its body.

A dense index stores child links, directory roots and free slots as relative indices. An empty destination can therefore acquire an independent allocation and copy the whole table. If its existing storage has the correct capacity, the copy reuses that storage. The source must be more than half full, so copying a sparse table cannot force the destination to inherit an oversized allocation. The merge path updates entries individually and preserves unrelated keys. Clearing either map still releases its entire allocation.

### Map literals and iteration

A [literal](mapliteral.go) that defines a fresh local initializes an empty table and evaluates its entries in source order. Each successful insertion transfers its value. If a later acquisition fails, cleanup releases just the committed entries. An equal dynamic key replaces the previous value after the new one succeeds. Assigning a literal to an existing map is unsupported.

```go
seen := map[int]struct{}{10: {}, 32: {}}
sum := 0
for k := range seen {
    sum += k
}
delete(seen, 10)
```

A [range loop](maprange.go) can omit its variables or declare them with `:=`. The table stays stable until the loop exits. Nested reads, early exits and updates to other tables are allowed. The exact loop `for k := range m { delete(m, k) }` can be replaced by an exclusive clear before opening a cursor. Other insertions, replacements, deletions and clears of the iterated table are rejected. Order is unspecified.

- Scalars, records and arrays are copied. An empty struct carries no payload.
- A string key borrows the stored bytes for one iteration. Local copies, substrings and checked read-only calls inherit the lifetime. The [string analysis](snapshot.go) checks every use, including captures and calls across packages. Insertion into another map copies the bytes.
- An owned pointer lends the current pointee to the loop body. A scalar projection through that pointer may be updated. Its address cannot be retained or transferred.

The [lowering pass](../walk/ownershipmaprange.go) needs no extra heap allocation. Boolean tables check both presence bits. Other loops snapshot the length and scan initialized storage with a local cursor. A large [integer table](../../../../runtime/ownership_intmap_linux_amd64.go) skips internal nodes and vacant slots, reversing the key permutation for each live leaf. A [string table](../../../../runtime/ownership_stringmap_linux_amd64.go) skips empty slots. Iteration over a sparse table can take time proportional to its previous high-water mark. [Language tests](maprange_test.go) and [cleanup traces](pointermap_linux_amd64_test.go) cover successful and exceptional exits.

### Local Boolean-key maps

A Boolean key has only two possible values. A fresh local map can therefore use two stack slots, each holding a copyable value and a presence bit. Deletion clears the whole slot. An absent key reads as zero, and storing zero still counts as an insertion. Every execution of the defining `make` resets both slots. A scalar capacity hint is evaluated once before initialization. Both slots are always available. A synchronous borrower uses the same two slots. A direct alias of an unchanged binding can use the same storage. Captures and map results are rejected.

Go's ordering pass sequences key and value evaluation before the compiler substitutes the slots. A write uses the same saved key to update its value and its presence bit. A comma-ok read snapshots one slot before updating its destinations, so a destination can also be the key. The checker restricts source uses and the lowering pass diagnoses any residual map operation. Rust's scalar replacement pass also excludes locals whose storage must be observable and replaces eligible places with private locals. [Go operand ordering](../walk/order.go) · [Rust scalar replacement](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_transform/src/sroa.rs)

The differential suite checks 6,561 four-operation sequences against an independent two-slot model and ordinary Go, including the value, presence and length after each operation. A native benchmark creates a million maps, updates and deletes entries, and checks a sum. Across 25 alternating Linux/amd64 samples, median process time was 94.82 ms for ordinary Go and 7.01 ms for ownership mode. The corresponding p95 times were 101.48 and 7.87 ms, and median package compilation took 7.11 and 6.50 ms. The checked executable issued no `mmap`, `mremap`, `munmap` or `brk` calls in this workload.

### Remaining runtime work

The review covers this link boundary and the documented single-threaded subset. A general production release still requires defined ownership for concurrent and exceptional control flow, conformance tests for those paths, and GC-free execution of representative standard-library and application workloads.

The checked scheduler grows its worker table on demand. A general scheduler must give goroutine stacks, channel buffers and queued values defined owners across blocking calls, wakeups, select cancellation and channel close. The ordinary channel implementation can retain a pointer into a blocked sender's stack. A call-scoped borrow is insufficient to justify that lifetime. Panic unwinding, deferred closures, retaining borrows from a loop, and unbounded defer registration still require support. These are open requirements for a general mode. [Channel implementation](../../../../runtime/chan.go) · [Stack management](../../../../runtime/stack.go) · [Panic and defer](../../../../runtime/panic.go)

#### Bootstrap for native scheduling

On Linux/amd64 the ownership entry sets up Go’s bootstrap goroutine (`g0`) and initial OS thread (`m0`) before calling checked `main`. The runtime stores their mutual references, puts `g0` in R14 and thread-local storage, and records the initial stack window and guards. Checked call chains that fit the ordinary nosplit budget run on the process stack. Larger statically bounded chains use the owned main stack described below. Executables with a worker use a separate entry that allocates guarded user stacks. [Ownership entry](../../../../runtime/ownership_linux_amd64.s) · [Upstream bootstrap](../../../../runtime/asm_amd64.s)

When GOAMD64 is v2, v3 or v4, the first instruction at each checked entry calls a [CPU probe](../../../../runtime/ownership_cpu_linux_amd64.s) derived from the same release's runtime startup. It checks processor features and OS support for extended register state before package initialization. An unsupported target emits the ordinary startup diagnostic and exits with status 1. The linker checks the entry call. The v1 entry needs no probe. [Tests](cpu_linux_amd64_test.go) cover all three entry points, missing probes, unsupported CPUs and drift from upstream assembly. To regenerate the probe, run `go run mkownershipcpu.go` in `src/runtime`.

Startup now requires Linux syscall filters to allow `arch_prctl(ARCH_SET_FS)`, as in ordinary Go on this target. Only the runtime entry can reference the TLS setup routine and the two bootstrap globals from executable code or mapped data. A native test single-steps the unmodified executable to `main`, reads the registers and memory, and checks the links and stack bounds using Go’s DWARF type descriptions. [Linux TLS setup](../../../../runtime/sys_linux_amd64.s) · [Link checks](../../../link/internal/ld/ownership.go) · [Bootstrap test](bootstrap_linux_amd64_test.go)

On one Linux/amd64 CPU, 101 alternating batches of 25 empty checked processes had median times of 120.06 microseconds per process before the change and 120.53 after it. The corresponding p95 batch averages were 220.58 and 260.38 microseconds. These measurements include process creation and exit. Run the native benchmark to compare empty ordinary and checked executables.

```sh
bin/go test -run '^$' -bench '^BenchmarkBootstrap$' -count=15 cmd/compile/internal/ownership
```

#### Guarded main and worker stacks

A [forwarding worker](child.go) can consist of one direct `go` statement passing exactly its own unchanged parameters to the next worker. In optimized builds the launch in main skips such workers until a body has another statement or a `//go:noinline` directive. The original chain still counts against the launch limit. Arguments evaluate once in main. Disabling inlining or optimization retains every launch. [Cancellation traces](child_linux_amd64_test.go) cover both paths.

For interleaved parent and child exits, the [runtime](../../../../runtime/ownership_stackrun_linux_amd64.go) tracks two disjoint release ranges. A second range starts only after a single isolated retirement. A longer run ends at a gap so the next full reservation can be released together. Each worker drops its objects and detaches before its stack enters either range. Together the ranges hold at most 64 retired stack slots. They flush on main's resumption, on reservation failure and at shutdown. The [trace tests](workergrowth_linux_amd64_test.go) check each slot and both halves of its mapping.

When at least 64 workers are waiting for their first dispatch, the scheduler can [reserve 64 fixed stacks](../../../../runtime/ownership_stackrun_linux_amd64.go) in one inaccessible mapping. Each worker still receives an independent guard. Only the usable half of its slot is opened. If a reservation is refused, the scheduler can still obtain individual stacks. Recursive stacks, larger stacks and the cleared cache for repeated joined loops keep their separate paths.

The scheduler combines adjacent retired ranges in either direction, up to 64 slots. It unmaps them at the next gap, before dispatching main or during shutdown. Shutdown also releases any unopened tail. [Syscall tests](workergrowth_linux_amd64_test.go) reconstruct the individual slots from observed protection and release intervals, including repeated reservation failures, cancellation and deadlock. At the 64-worker boundary the tests require one reservation for the workers and one for main. With two such groups, 128 workers need three reservations including main.

The [linker](../../../link/internal/ld/ownership.go) measures the machine-code call graph after selecting a checked entry point. A small program without workers can still run on the initial stack without mapping a new stack. For larger programs it measures main, including all package initializers, and the worker trampoline separately. Every worker uses the maximum over the worker entry points. Runtime helpers retain the ordinary nosplit bound. If Go’s 16-bit stack height counter saturates, the ownership check revisits the affected calls with a wider counter. Unverified cycles, missing stack metadata and unverified stack-pointer changes fail the link.

The [large-frame test](recursion_linux_amd64_test.go) reads both budgets from the linked executable, checks the reserved and released ranges and forces allocation failures down to the last legal retry. The [stack checks](mainstack_test.go) compare a chain filling the entire budget with one exceeding it by an amd64 return address. A larger limit also allows larger explicitly declared locals. Reserving a large frame for one worker may raise the initial size for every worker in that program.

The terminal return slot counts toward each reservation. Initial sizes round up to a 4 KiB page with a 16 KiB floor and an 8 MiB ceiling. The linker writes the initial size and recursion budget for each kind of stack to a read-only table. Explicit frame locals can use the larger budget. Implicit allocations, variadic packs and individual private channels still have separate limits. All stack addresses remain stable until the goroutine exits.

For [direct and mutual recursion](recursion.go) the first test must return or panic at the base case. The measured integer parameter can occupy a different argument position in each function. The compiler derives the lowest possible positive value from `n < k`, `n <= k` or unsigned `n == 0`. It verifies every edge against this bound. Subtraction by a positive constant must stay nonnegative. Division by a constant greater than one and a right shift by a positive constant also prove progress. [Tests](descent_linux_amd64_test.go) include branching recursion, signed minima and unsigned maxima. For example, this function needs to unwind the subtraction in order.

```go
func visit(n int) int {
	if n <= 0 {
		return 7
	}
	return n - visit(n-1)
}
```

The compiler normally inserts a check at function entry. A [branching recursive function](recursion.go) with at least two self calls can return constants or scalar arguments directly from its base case. In that case the check follows the base case, saving one check per leaf. A call, a conversion involving computation or any cleanup before the return keeps the check at entry. The linker verifies that it is the first call and that the recursive calls have the same stack depth. It measures the stack needed by one invocation, including its callees, the check itself and the return address, without following another checked entry. It follows those edges separately to determine the largest next frame, including functions reachable only through a recursive call. At entry the current invocation already fits. Before it can recurse, the check ensures that one more invocation will fit. Main and worker stacks use separate maxima. In a mutually recursive group every entry needs the same integer type and every call within the group must decrease it. If one member fails the proof, none receives a growth check. Recursion through a recovery helper remains unsupported.

The [amd64 stack check](../amd64/ownership.go) compares the current stack pointer with the lowest address that still leaves room for that next invocation. Checked user goroutines never execute system-stack functions. Their second guard word stores this limit. A fixed stack keeps the limit at the maximum address so an unexpected recursive call cannot skip the runtime check. The [runtime](../../../../runtime/ownership_linux_amd64.go) updates the limit after opening more pages. The [linker](../../../link/internal/ld/ownership.go) verifies that the branch skips exactly one direct call, including any alignment padding before the call. [Tests](descent_linux_amd64_test.go) count slow calls on both shallow and repeated deep traversals.

A stack that can reach a checked recursive call reserves up to 1 GiB of virtual address space plus a permanent guard. The guard covers the larger of the initial call chain and one recursive activation, rounded up to whole pages with a 1 MiB minimum. An unsuccessful reservation can be halved only if the next attempt still covers this budget. The runtime initially enables writes only for the measured size at the top. It doubles the usable range in place as needed, capped by the reservation. Pointers into caller frames remain valid. On an out-of-memory error during reservation the runtime halves the request down to a minimum of 1 MiB plus the guard. This can reduce the available recursion depth on systems with address-space limits. Each live recursive worker needs its own reservation. The stack keeps its high-water size until the goroutine exits. Exhaustion and failed permission changes terminate with exit code 2. These are fatal resource failures and do not run user cleanup. [Native tests](recursion_linux_amd64_test.go) retain pointers into older frames, exercise independent worker and main budgets, trace the extension addresses and final unmap, and inject a failed extension. A [runtime fuzzer](../../../../runtime/ownership_stack_linux_amd64_test.go) compares the growth policy with an independent calculation.

The [recursion workload](testdata/bench/recursion/main.go) descends 4,096 levels on each of 256 iterations. The [51 samples on one CPU](testdata/bench/results/linux-amd64-v11-recursion.json) include process startup. Median elapsed time was 4.35 ms for ordinary Go and 3.82 ms for checked Go. The p95 values were 5.21 ms and 4.97 ms. Median process CPU time was 3.46 ms and 3.30 ms, and median compiler time was 7.95 ms and 7.79 ms. These results are specific to this call graph. They do not measure frequent growth, since the stack keeps its high-water size across iterations.

The optimized and unoptimized compiler suites each passed 1,972 tests and subtests without skips. [All 41 benchmark programs](testdata/compat/linux-amd64-v11-benchmarks.json) ran with the expected output and entry symbols in checked mode. Ordinary executables matched the official build byte for byte after trimming paths and removing build IDs. The [16 dependency cases](testdata/compat/linux-amd64-v10.json) produced identical results on v11. Eight passed in checked mode.

For call graphs without recursion the [runtime](../../../../runtime/ownership_linux_amd64.go) maps twice the initial size and protects the lower half. A detached goroutine descriptor owns the mapping. Its bounds become visible only after guard setup succeeds. Go’s native `gogo` restores TLS, R14 and SP from a `gobuf` for each transition. The [launch code](../../../../runtime/ownership_initstack_amd64.h) uses the descriptor’s upper bound to install the return slot. On retirement, `g0` detaches the descriptor, clears its saved registers and stack bounds, and normally unmaps both halves. A [joined loop](#task-groups-and-results) can temporarily reuse cleared worker mappings. If guard setup fails, `g0` releases the mapping before exit.

The [boundary tests](mainstack_test.go) measure the frame overhead and test the exact limit and one additional word. [Reservation tests](bootstrap_linux_amd64_test.go) compare the read-only table with system calls for separate shallow and deep main and worker call chains. A chain with three 64 KiB local arrays requires 196 KiB of usable stack, leaving the shallow role at 16 KiB.

The optimized and unoptimized v8 compiler runs each passed 1,902 checks and subtests across ownership, noder and walk, including the native release traces. The integration tests include checked programs compiled with `-N -l`. The [field-call workload](testdata/bench/fieldcall/main.go) updates one field a million times while reading another through an argument. The [stack workload](testdata/bench/stackappend/main.go) appends 2,097,152 integers in 1,024 batches to a preallocated slice and sums the contents. Its frame exceeded the earlier fixed stack limit.

| Workload | Build | Compiler ms | Process ms | p95 ms | CPU ms | Million operations/s | Sampled RSS KiB |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| [Field calls](testdata/bench/results/linux-amd64-v8-fieldcall.json) | Ordinary | 7.93 | 3.26 | 4.30 | 2.54 | 307 | 1,660 |
| Field calls | Ownership | 8.00 | 2.03 | 2.65 | 1.54 | 494 | 20 |
| [Preallocated append](testdata/bench/results/linux-amd64-v8-stackappend.json) | Ordinary | 9.68 | 4.40 | 5.73 | 3.40 | 477 | 1,680 |
| Preallocated append | Ownership | 9.95 | 3.23 | 4.42 | 2.35 | 649 | 52 |

These are medians except for p95. The checked binaries started and finished faster in these short runs. Their median compiler times were slightly higher. Process time includes startup and teardown. Sampling Linux `VmHWM` every 0.5 ms can miss the peak in a short process. Neither program isolates the cost of GC. To repeat on one available CPU, run the following from this directory with the fork on PATH and adjust the CPU number as needed.

```sh
for workload in fieldcall stackappend; do
    GOMAXPROCS=1 GOAMD64=v1 GOFLAGS=-buildvcs=false taskset -c 4 \
        python3 testdata/bench/measure.py "$(command -v go)" --workload "$workload" --samples 51
done
```

The tagged runtime tests keep several guarded stacks live together, transfer their descriptors between pinned OS threads, and reuse them after retirement. The executable test stops the process immediately after `munmap` and verifies that the guard and usable pages have both disappeared. A future scheduler must serialize changes to each descriptor, withdraw the goroutine from every run and wait queue, and release live frame owners before retiring its stack. [Native stack tests](../../../../runtime/ownership_stack_linux_amd64_test.go) · [Executable tests](bootstrap_linux_amd64_test.go)

At the minimum reservation, a complete allocation and release maps 32 KiB, protects the guard, then unmaps both halves. At `605d5bba` the median time per pair was 4.86 µs on one pinned Linux/amd64 CPU after the distribution tests finished. A separate run during a toolchain build measured 8.83 µs. Both reported zero Go heap allocations per pair. These measurements include both transitions to g0 and all three system calls.

```sh
taskset -c 2 bin/go test -tags=goownership -run='^$' -bench='^BenchmarkOwnershipGuardedStack$' -cpu=1 -benchtime=10000x -count=7 runtime
```

The native test reads the process memory map while checked `main` is running and verifies the inaccessible guard and writable stack. It then observes TLS, R14, SP and the retired descriptor immediately before unmapping. A separate test runs 256 heap-owner returns with deferred writes on the owned stack. When a chain exceeds its stack budget, the linker prints one path showing the excess or a recursive cycle. Shared callees need only one entry on that path.

At `2549d0b6`, a differential check generated 36 acyclic call graphs. Ten programs ran on the initial stack and 22 on the owned stack. For each of these programs, ordinary Go and ownership mode matched an independent checksum over 64 inputs. The other four programs exceeded the owned stack limit and produced a single diagnostic chain each.

The million-replacement benchmark uses a 2 KiB local array. Across 25 alternating samples, median whole-process time was 3.23 ms for ordinary Go and 2.15 ms for ownership mode. The corresponding p95 times were 4.28 and 2.28 ms, and median compilation took 6.02 and 6.11 ms. The checked binary used one stack mapping for the whole run.

### Native goroutine dispatch

On Linux/amd64, the large-stack launcher now dispatches a runnable G from g0 and receives control again when the G parks or finishes. Dispatch checks the saved SP against the descriptor's current stack bounds and binds the G to the thread. Park saves a runnable G's continuation on its descriptor, detaches it, and resumes g0. A completed G must have unwound to its launch frame. The runtime can reclaim the stack of a completed G or a never-started, detached G. A suspended runnable G keeps its mapping. The large-stack entry uses this path even when the program has no worker. [Launcher](../../../../runtime/ownership_main_linux_amd64.s) · [Native switch](../../../../runtime/ownership_switch_linux_amd64.s)

The freestanding regression test substitutes a launcher and trampoline and uses the installed allocator, switch instructions and linker. Two real Gs on independent guarded stacks alternate three times each. Every resume checks thread identity, the frame pointer, and a pointer back into that G's own stack. Both Gs call separately compiled checked functions, including one with a 2 KiB local array. The suspended frames in this test are assembly trampoline frames. [Dispatch tests](switch_linux_amd64_test.go) · [Fixture](testdata/switch/main_linux_amd64.s)

The dispatch benchmark runs 200,006 dispatches per process. Each includes the return to g0, the fixture's stack checks, and calls into compiled Go. With one pinned AMD EPYC 9V74 CPU, seven samples of 20 processes each gave a median of 39.18 ns per dispatch (range 37.28–40.46 ns). This measures repeated resumption on one OS thread. Channel rendezvous, queueing and parallel execution require separate measurements.

```sh
GOMAXPROCS=1 taskset -c 2 bin/go test -run='^$' -bench='^BenchmarkOwnershipDispatch$' -cpu=1 -benchtime=20x -count=7 cmd/compile/internal/ownership
```

### Select with private send operands

A [private select](staticselect.go) can have one ready send on an empty buffered channel, disabled sends on nil channels and an optional default. When all sends are disabled a default is required. The compiler proves each channel is private to this select, evaluates the send values in source order, and commits only the winning transfer. Supported operands include fresh pointer factories and checked calls returning a pointer parameter. The [trace tests](staticselect_linux_amd64_test.go) cover normal delivery and a later operand that panics before any send commits.

When the only observation of the channel is a single receive inside the selected case, a temporary can hold the payload at case entry. The original code still controls whether a dereference happens. The compiler rejects a second observer, repeated receives, channel aliases and competing ready sends.

### Shared channels and bounded workers

A [private launcher](launcher.go) can supply the body of main. For example, `func main() { start() }` can run workers launched inside start. The argument-free helper must have a single direct use. The compiler moves the body into main before it checks launch records, so deadlock cleanup uses the same frame as ordinary cancellation. A [result check](launcher_test.go) can also consume a final scalar name, channel receive or Boolean test when no local owner crosses the return. A single call such as `if run() { println("ok") }` evaluates the launch body once and saves its result before entering the branch. Closures, deferred calls and early returns in the helper remain unsupported in this transformation.

A [local worker](child.go) can launch several children in top-level statements. A parent forwards its unchanged channel and scalar parameters in order, each child with the same signature. For example, two launches of the same function may both reach a common consumer through a shared channel. Each invocation receives a separate stack, mailbox and ownership obligations. The only shared argument storage is the original immutable record, which outlives the parent stack.

With optimization enabled, a parent that only launches two or more leaf workers can use the original capture to start them directly. Each child still gets its own physical slot. The [adapter check](workeraudit.go) verifies the order and target of every sibling before code generation. The [runtime](../../../../runtime/ownership_handoff_linux_amd64.go) checks the launch ordinal and capture. A noinline parent, extra statement, deferred call or further descendant retains the parent frame.

Before shortening any chain the compiler counts every descendant, including repeated paths to the same target. The [runtime](../../../../runtime/ownership_workers_linux_amd64.go) publishes each new worker from the scheduler thread. A target tag selects a [verified dispatch arm](workeraudit.go) within the original capture range. An ordinal checks source order even for repeated launches. [Tests](child_test.go) cover siblings, repeated targets, shared descendants and overflow. Cycles, launches inside branches or loops in a child, WaitGroup tasks and channel closes in main's package remain excluded from this form.

The compiler assigns a distinct slot to each shared channel in main, including internal completion handles. The [dispatch verifier](workeraudit.go) checks that the constructors agree on the size and that a worker lookup cannot initialize a slot. The count must fit a signed 32-bit integer. Memory and other compiler and linker limits apply well before that maximum.

The [runtime](../../../../runtime/ownership_channels_linux_amd64.go) keeps up to four slots inline. Larger programs allocate one table on the first shared make. Neither a handle nor a wait queue moves during execution. Before reading a handle the runtime checks membership, alignment and initialization. At shutdown it detaches workers, drains outstanding messages and releases each queue before the table. An early return can leave unused slots.

Main can start a named worker with a statement such as `go leaf.Worker(c, next(&seed), next(&seed))`. The compiler evaluates both calls in the parent, stores their results in typed static fields and emits a direct call to publish the worker. A compiler-generated function passes the saved values and channel handles to the original Go function on the worker’s stack. Either direction of channel narrowing is supported. The worker receives no references to parent storage. [Compiler lowering](handoff.go) · [Cross-package example](testdata/handoff/main.go)

The [compiler](workerrange.go) can bound an integer launch range by a dominating comparison, a minimum or a nonnegative mask. It reserves a separate interval of argument slots for each site. The scheduler records the logical slot of each actual launch. For example, after `for i := range min(n, 8) { go send(c, i) }`, a later launch uses slot nine even when the loop ran only twice. An [independent check](workeraudit.go) compares the generated worker function, channel numbers, unsigned interval guard and argument loads with this layout. [Mutation tests](workeraudit_test.go) alter these instructions and require rejection.

A [direct launch](handoff.go) accepts distinct channels and snapshots of scalars or small pointer-free records and arrays in any order. The compiler saves values in source order and builds the call using the declared parameter positions. The [adapter check](workeraudit.go) verifies the channel number and capture slot separately. [Tests](workerparams_test.go) cover imported, generic and nested workers and the effect of closing a channel passed after a scalar. A worker can receive on one channel and send on another. Different workers can share one or more of those channels. The compiler numbers channels by their first launch argument and requires each handle to come from a direct top-level make in main before its first launch. A worker receives only handles for its declared channels.

The runtime keeps separate buffers and wait queues for each channel. A goroutine can wait on at most one queue at a time. Its mailbox identifies the channel during matching and cancellation. Shutdown detaches waiters from their own queues before releasing blocked transfers and undelivered messages. A worker must have exclusive send rights on every channel it closes, including when the same worker function is used at several stages. See the [pipeline tests](pipeline_test.go) and [transfer traces](pipeline_linux_amd64_test.go).

The [pipeline](testdata/bench/pipeline/main.go) sends 50,000 values through three workers on four unbuffered channels. The [handoff](testdata/bench/handoff/main.go) makes 100,000 round trips on a single channel. Both perform 200,000 transfers. These are 51 alternating samples per mode pinned to one CPU with `GOMAXPROCS=1`. They measure cooperative scheduling on this machine. They do not measure parallel speedup.

| Workload | Build | Compile ms | Wall ms | p95 ms | CPU ms | Peak KiB | Transfers/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| [Pipeline](testdata/bench/results/linux-amd64-v7-pipeline.json) | Ordinary | 10.60 | 29.35 | 34.80 | 27.27 | 1,660 | 6,814,699 |
| Pipeline | Ownership | 10.12 | 14.47 | 17.31 | 13.10 | 84 | 13,817,923 |
| [Handoff](testdata/bench/results/linux-amd64-v7-handoff.json) | Ordinary | 9.84 | 29.16 | 35.19 | 26.92 | 1,664 | 6,859,720 |
| Handoff | Ownership | 9.34 | 14.98 | 17.31 | 13.33 | 60 | 13,346,990 |

Direct launches in main may target different functions. A top-level integer range with a positive constant bound and just one launch in the loop body can start a batch. The total launch count is bounded statically. The compiler assigns consecutive worker IDs to each site, with a separate scalar snapshot for each iteration. It saves the iteration index before evaluating arguments, including any calls that can modify that index. A generated adapter selects a direct call by ID. The linker checks every target. One example is [the fan-in benchmark](testdata/bench/fanin/main.go).

```go
c := make(chan int, 3)
for i := range 64 {
	go send(c, i)
}
```

#### Task groups and results

A local [sync.WaitGroup](../../../../sync/ownership.go) in main can join named tasks and direct literals. Main can issue a constant positive `Add` before launching tasks that begin with `defer wg.Done()`. It can also put `wg.Add(1)` immediately before a repeated launch. A completed group can start another batch. Waiting on an empty group returns immediately.

```go
var wg sync.WaitGroup
var results [4]int
for i := range 4 {
    wg.Go(func() {
        results[i] = i * i
    })
}
wg.Wait()
```

The [compiler](waitgroup.go) checks that each explicit task has a prior registration and each registration has a task. Direct `Go` calls register their own tasks. A phase with at least one launch uses one private channel with a slot for each outstanding completion. Each private completion channel counts toward the program limit. A full join permits reuse of worker slots. A task signals after its [deferred calls](defer.go), including when it returns early. The normal worker cancellation path applies if main exits before waiting. There is no implicit wait on process exit. A group cannot be copied, passed through an alias or used from another task. Unbalanced counts, unproven counts and nested launches are rejected.

A variable group can use an immutable local integer `n` with a proven upper bound. Use `wg.Go`, `wg.Add(1)` with a matching task in each iteration, or a preceding `wg.Add(n)` with a nonnegative count. The variable range must occupy its own phase and lead directly to `wg.Wait()`. The generated wait receives exactly as many completions as the original range produced. [Examples](workerlimit_linux_amd64_test.go) include empty and partially filled result arrays.

When no previous launch is outstanding, an [isolated range](taskbatch.go) followed immediately by its wait can reuse worker slots in batches. The maximum task count must fit the signed 32-bit group counter. The compiler preserves the input range and the original result index, and drains the private completion channel every 64 launches. It receives any remainder at the source wait. Empty ranges perform no receives. The [launch verifier](workeraudit.go) checks that the saved slot used for each capture also selects the worker and triggers the drain.

A [joined task](taskread.go) can read a scalar through an owner or read individual scalar fields of a pointer-free record. Use a direct closure with no parameters and an immediate wait. The compiler checks the owner at launch, copies each distinct field once and passes the value to the task. The closure cannot write through the pointer, take an address, pass the pointer to a function or retain it. This also works in independent task batches.

```go
type config struct {
    Bias int
    Data [2048]int
}
p := new(config)
p.Bias = 7
var wg sync.WaitGroup
var result [4]int
for i := range 4 {
    wg.Go(func() { result[i] = i + p.Bias })
}
wg.Wait()
p.Bias++
```

The capture contains the index and bias. The array stays with the owner. [Positive and negative tests](taskread_test.go) exercise mutation before and after the wait. [rustc's closure analysis](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_hir_typeck/src/upvar.rs) informed the choice to track projections separately. The Go lowering uses the existing checked worker value parameters.

Before introducing a batch boundary, the compiler checks that none of the first tasks can depend on a later launch. The [batch tests](taskbatch_test.go) cover finite ranges, direct local helpers, checked atomic operations, channel dependencies, aliasing and unbounded loops. An isolated range inside a repeated phase can use the same batching proof. A checked one-time group that needs a user channel or overlaps a different group can instead keep one slot per launch until the source wait.

The [worker table](../../../../runtime/ownership_workers_linux_amd64.go) starts with 64 static slots. At slot 64 it adds a block of 64 more records. Subsequent blocks double in size and keep every existing address stable. The highest set bit in the slot index identifies its block. The scheduler checks the address and alignment of a dequeued node before following its goroutine pointer. Each slot includes the goroutine descriptor, stack limit, mailbox, channel waiter and parked selection. The table can grow only on the scheduler thread. Extra blocks are released after the last worker retires or after cancellation cleanup at shutdown.

The compiler checks the maximum number of launches before laying out the argument records. Worker IDs and the main goroutine must fit the signed 32-bit queue count. Available memory and object size limits can impose lower bounds on the maximum feasible group size. An ordinary launch without a proven join keeps its reservation. The scheduler recycles the physical slots only after releasing the last worker stack and checking that no queue link or selected offer remains. Argument records and shared channels have separate identities for the entire program. [Reuse tests](workerreuse_linux_amd64_test.go) cover 512 launches in eight groups, partial groups, results, overlapping waits and a blocked worker. A [cross-package test](widechannel_linux_amd64_test.go) uses 128 completion handles followed by 448 distinct worker channels.

A [joined loop](taskcycle.go) can reuse its worker slots and private completion channel for an arbitrary number of iterations. The group can also be declared outside the loop.

```go
values := []int{1, 2, 3}
for range 5 {
    var wg sync.WaitGroup
    for i, v := range values {
        wg.Go(func() { values[i] = v * 2 })
    }
    wg.Wait()
}
```

The outer range can use integers, strings or scalar arrays and slices. Each iteration must begin with one launch site, possibly in an inner range, followed immediately by an unconditional wait on the same group. An explicit registration can precede the launch. When the inner range exceeds 64 tasks, each full batch drains before the next launch. The final wait drains the remainder before the parent can inspect results. One stack pool serves the entire outer loop. No other launch may be outstanding. Workers can use the private completion handle. Sharing an additional channel with the next iteration requires a separate lifetime proof and is currently rejected. A runtime count of zero needs no worker stack. If the only launch disappears during constant folding, the linker can still reject the program for having no reachable worker launch.

After the wait, the [parent](taskcycle_test.go) can check results, change individual elements, continue, break or return. It may not start another worker in that iteration, retain an alias of the output or change its slice header. A [release test](ledger_linux_amd64_test.go) follows parent owners across these exits. [Stack traces](taskcycle_linux_amd64_test.go) check that a return still releases the cached worker stacks.

The [compiler check](taskcycle.go) matches the launch, drain, registration and channel capacity before it lets a backedge reuse any storage. A dynamic launch bound has to be the same immutable name at the wait. The [range proof](extent.go) also carries incoming integer limits into reads through a fresh, unmodified range key. [Tests](rangecontract_test.go) cover nested induction variables, oversized counts and assignments that invalidate a bound.

The [scheduler](../../../../runtime/ownership_handoff_linux_amd64.go) can retain up to four cleared 16 KiB worker stacks for the duration of this loop. Each keeps a 16 KiB inaccessible guard. The runtime detaches the descriptor and clears every page reachable from the worker trampoline, including the initial return slot. The [linker](../../../link/internal/ld/ownership.go) computes the maximum over every worker target, rounds it up to a page and seals the bound in the reservation table. Unreachable pages remain zero from the original mapping. Recursive workers cannot use this cache. A [test runtime](bootstrap_linux_amd64_test.go) makes the untouched prefix inaccessible across 512 launches at each of three depths. It unmaps larger stacks directly. Leaving the loop releases cached mappings, with a separate drain on scheduler shutdown. [Syscall tests](taskcycle_linux_amd64_test.go) verify release before the next print. [Runtime tests](../../../../runtime/ownership_stack_linux_amd64_test.go) exercise overflow, guard protection and every byte on reacquisition.

When the next statement is the matching `Wait`, a task can read an unaliased scalar that main modifies before launching or after waiting. The [result check](taskresult.go) also accepts a final assignment to a private scalar or to the iteration's own element of an array or slice. The destination must have enough storage and be unobserved before delivery. The task cannot return early or register another deferred call on this path. A range with at most one iteration needs only the scalar because its only possible index is zero. Larger groups can pack a small integer or Boolean and its index into one word. Otherwise the task transfers an owned pair. The caller checks the delivered index and releases each owned message. Workers keep no address into main's frame. A [ledger test](ledger_linux_amd64_test.go) checks each of the four result indices independently.

A [worker loop](workerrange.go) may range over a positive constant integer or a local scalar array or slice with a known positive length. A slice needs a literal or a constant-length `make` and a stable header. The compiler uses the length for both the number of completions and capture storage, even when capacity is larger. Each launch receives its own copy of the range value. Capturing a shared loop variable from an older Go language version is rejected.

```go
values := []int32{1, 2, 3}
var wg sync.WaitGroup
for i, v := range values {
    wg.Go(func() { values[i] = v * v })
}
wg.Wait()
```

The parent can populate a private destination before launching. Each input is read before its own task starts. Other tasks target distinct indices. A retained slice view, an element address or an explicit launch argument reading the output can invalidate this proof. A second batch can use the result after the first wait. [Tests](workerrange_test.go) cover both patterns. A Boolean or integer up to 32 bits shares one channel word with the index. The [allocation trace](ledger_linux_amd64_test.go) checks that a 64-task batch of signed 32-bit results allocates no heap payloads. Wider integers and floating-point results still use an owned message.

This follows the lifetime rule behind Rust's [scoped threads](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/library/std/src/thread/scoped.rs). The parent needs a synchronization edge before it can observe a result. In Go the programmer supplies that edge with `Wait`. The compiler preserves it through ordinary checked sends and receives. [Tests](waitgroup_test.go) cover reuse, deferred work, aliases, short destinations and invalid registration order.

#### Captures and generic workers

A [direct literal](workerliteral.go) can capture a channel handle and immutable values. A loop must use per-iteration variables. The compiler lifts the literal to a direct entry, passes the channel handles, preserves explicit argument order and copies the remaining values into the launch record. Mutating a captured variable in another closure, taking its address or capturing a slice fails the [capture checks](workerliteral_test.go). A pointer-free record or array must fit the same 128-byte limit as a value argument.

```go
c := make(chan int)
for i := range 8 {
    go func() { c <- i * i }()
}
```

A [generic worker](genericworker_test.go) has an additional static dictionary parameter. It consumes no channel slot and carries no data from the parent's stack. The compiler checks the instantiated body and any generated forwarding wrapper. The [linker](../../../link/internal/ld/ownership.go) accepts read-only dictionaries with type descriptor references and unused zero words. Nested dictionaries and function entries are unsupported at this boundary.

#### Receiving into an element

A [direct receive](receivestore.go) can assign to a scalar array or slice element, or replace an owned pointer in a private slice. The container must have a stable name and the index must be a name or constant. In `a[i] = <-c`, the receive finishes before checking the destination. In a [select](selectaudit.go) only the selected receive evaluates its destination. A failed check leaves the old entry intact. The received owner has its own cleanup slot until the store succeeds. [Native traces](receivestore_linux_amd64_test.go) check release order on success, recovered bounds failures and cancellation before and after delivery. Closing a pointer channel still requires a guarded receive or range.

The [owner fan-in workload](testdata/bench/ownerfanin/main.go) receives 131,072 owned pointers from 64 workers. One worker is generic and 63 are literals capturing a range key. Every receive replaces an initialized entry. The receiver checks the sum after all transfers. Each run alternated 51 samples per mode on one CPU with `GOMAXPROCS=1`. The first two runs overlapped compiler testing. The idle run followed the tests. Process time includes startup. Compiler time covers the main package without linking. Peak RSS is sampled.

| Run | Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | Median peak KiB | Transfers/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| [First](testdata/bench/results/linux-amd64-v20-ownerfanin-first.json) | Ordinary | 13.90 | 27.39 | 81.46 | 21.46 | 2,896 | 4,784,699 |
| [First](testdata/bench/results/linux-amd64-v20-ownerfanin-first.json) | Ownership | 15.20 | 16.31 | 50.24 | 13.29 | 384 | 8,035,147 |
| [Repeat](testdata/bench/results/linux-amd64-v20-ownerfanin-repeat.json) | Ordinary | 22.27 | 40.66 | 77.45 | 30.58 | 2,900 | 3,223,915 |
| [Repeat](testdata/bench/results/linux-amd64-v20-ownerfanin-repeat.json) | Ownership | 20.27 | 26.06 | 110.41 | 19.42 | 384 | 5,028,863 |
| [Idle](testdata/bench/results/linux-amd64-v20-ownerfanin-idle.json) | Ordinary | 13.25 | 23.27 | 27.12 | 21.18 | 2,896 | 5,632,031 |
| [Idle](testdata/bench/results/linux-amd64-v20-ownerfanin-idle.json) | Ownership | 13.06 | 14.54 | 19.82 | 12.88 | 384 | 9,013,347 |

In the first two runs, ownership used less CPU and memory. The second run had higher p95 wall time under contention. Compare the idle measurements before drawing conclusions about latency. Reproduce with `python3 testdata/bench/measure.py "$GOROOT/bin/go" --samples 51 --workload ownerfanin` under the same CPU affinity.

#### Parallel computation and communication

The [compiler](handoff.go) looks for a constant integer range of at least 1,048,576 iterations with no channel use in the loop. It checks the worker’s top-level statements and the body of each channel range. It can also recognize the loop inside a directly called local helper, whether the helper is declared before or after the worker. This heuristic does not estimate how much work survives optimization. All workers still require a bounded call graph, independent arguments and the existing checks for unprotected package state and borrowed parent storage.

The [progress check](counter.go) accepts ascending and descending integer loops with a positive constant step, provided the post statement cannot wrap and the body cannot reset the counter. A strict comparison with a variable bound allows a unit step. This proof alone cannot justify removing an index check. A conventional zero-based counted loop can receive the same scheduling hint as an integer range.

The first large computation before communication can run in parallel at launch. The first one after a channel operation can queue another parallel dispatch, including once per received message inside a channel range. A scheduling point precedes argument evaluation and the creation of any new owners. The continuation retains its stack and existing allocations. If main exits before dispatch, generated cleanup drops those owners without starting the computation. A worker already on a helper thread continues directly.

[Scalar receives](receiveexpr.go) in unconditional arithmetic, parallel assignments, returns, printing, ordinary direct calls and sends to another channel are evaluated from left to right. Each receive has a separate cancellation exit. The compiler leaves short-circuit conditions to their existing branch checks and rejects lifting across a possible fault, an effectful call or an unsupported destination.

The [scheduler](../../../../runtime/ownership_handoff_linux_amd64.go) takes up to four consecutive eligible workers in FIFO order and runs the first one itself. Up to three [helper threads](../../../../runtime/ownership_parallel_linux_amd64.go) each have an M, TLS, g0 and fixed system stack. A thread is created on demand and can serve another batch. If Linux refuses a launch, the scheduler keeps that worker runnable and stops adding workers to the batch. Main remains suspended until the batch finishes.

Each helper has one atomic job word. The scheduler publishes a worker ID, and the helper resets the word to zero after switching back to its own g0. This transfers exclusive access to the worker and its guarded stack. Before sleeping, the peer marks the high bit of the current value. The publisher wakes it only when replacing a marked value. The kernel checks the marked word before sleeping, so an earlier publication cannot be missed. A reply can already carry the next wait bit before its reader observes it. The helper parks a worker before a channel operation reaches shared scheduler state. The scheduler waits for every acknowledgment, processes the batch in queue order and releases finished stacks. Shutdown uses a separate stop value and waits for Linux to clear each thread ID before returning.

[Native tests](parallel_linux_amd64_test.go) check the thread IDs across two batches and verify cleanup when the second computation is cancelled. The 12-worker case injects thread creation failures and checks FIFO delivery and release of all 12 mappings. [Linker tests](runqueue_linux_amd64_test.go) remove the wait, acknowledgment, shutdown, join and channel handoff independently and check rejection. Work stealing, parallel channel mutation, asynchronous preemption and general GOMAXPROCS control remain open.

The [two-worker benchmark](testdata/bench/parallel/main.go) sums 16 million integers per worker and checks the two results received over an unbuffered channel. Each comparison used 51 alternating samples on two CPUs. A separate comparison with the previous experimental build isolates the scheduling change more closely than a comparison with the ordinary runtime. The checked median process time decreased by 27% in that comparison. Median compiler time and sampled peak RSS both increased. These whole-process numbers include thread startup, scheduling, communication and teardown. The aggregate CPU percentages measure CPU time divided by elapsed time over all samples. The other columns are medians except for p95.

| Comparison | Build | Compiler ms | Process ms | p95 ms | CPU ms | CPU % | Billion additions/s | Sampled RSS KiB |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [Ordinary](testdata/bench/results/linux-amd64-v10-parallel-ordinary.json) | Ordinary Go | 6.21 | 14.25 | 23.98 | 20.42 | 150.3 | 2.25 | 1,732 |
| Ordinary | v10 | 6.30 | 6.95 | 10.62 | 9.29 | 139.5 | 4.60 | 80 |
| [Previous scheduler](testdata/bench/results/linux-amd64-v10-parallel-v9.json) | v9 | 6.49 | 10.06 | 11.85 | 9.74 | 94.8 | 3.18 | 72 |
| Previous scheduler | v10 | 7.19 | 7.34 | 10.54 | 9.26 | 129.9 | 4.36 | 80 |

Run from this directory with the current fork on PATH. Set `OLD_GO` to the absolute path of the go command built at [9d969e0e](https://github.com/yaseralnajjar/go/commit/9d969e0ea014ef949ce237924b2a4b22f5dd55df). Adjust the CPU pair for the host. Sampling Linux `VmHWM` at 0.5 ms intervals can miss short peaks.

```sh
export GOMAXPROCS=2 GOAMD64=v1 GOFLAGS=-buildvcs=false
unset GOROOT
taskset -c 2,4 python3 testdata/bench/measure.py "$(command -v go)" --workload parallel --samples 51
taskset -c 2,4 python3 testdata/bench/measure.py "$(command -v go)" --workload parallel --samples 51 --baseline-ownership-go "$OLD_GO"
```

#### Concurrent buffered messages

While the [scheduler](../../../../runtime/ownership_handoff_linux_amd64.go) runs a batch, channel identities, close states and wait queues stay fixed. A worker can claim a ring for a single send or receive. It checks occupancy, updates the indices, and transfers the scalar or pointer before releasing the claim. The next successful claim observes the completed transfer. A pointer receive clears the slot before publishing it for reuse.

A worker makes only one attempt. If the ring is busy, the operation would block, a sender or receiver is waiting, or a selector is registered, the worker yields. This applies to the first worker on the scheduler thread too. The scheduler joins every helper before it resumes the operation. This prevents a new transfer from bypassing a waiting goroutine. [Thread traces](parallelbuffer_linux_amd64_test.go) exercise both paths.

A short declaration such as `a, b := make(chan int, 1), make(chan int, 1)` can create several channels in main. All the names must be fresh and each capacity must be constant. The compiler checks each make independently in source order.

#### Channel state on the scheduler thread

The scheduler acquires a guarded worker stack on first dispatch. A channel can deliver directly to a waiting receiver or hold an item in its FIFO buffer. A receive from a full buffer takes the oldest item and moves a blocked sender’s payload into the vacated slot. The buffer owns each queued pointer until delivery or teardown. Shared channels support `len` and `cap`.

A shared [channel capacity](channel.go) can depend on a runtime value. The compiler must establish that the count is nonnegative and that the storage fits the checked allocator. It can use a small unsigned result, a nonnegative mask, a fixed slice length, another channel’s size or a bound such as `min(max(n, 0), 1025)`. The original expression still runs once. Narrowing or changing signedness can invalidate a proof about the source.

A [shared ring](../../../../runtime/ownership_buffer_linux_amd64.go) uses inline storage for up to 256 entries on each of the first four channels. All other buffered channels use one allocation of 24 bytes per entry. An unbuffered channel needs no message slots. When a waiting sender replaces a message in a full buffer, the oldest slot becomes the new tail and occupancy stays constant. Shutdown detaches all waiters, drops any remaining payloads in FIFO order and releases the ring. [Mapping tests](buffer_linux_amd64_test.go) verify this order on ordinary termination and deadlock.

[Shared selection](select.go) evaluates send expressions once, in source order, before probing any channel. Channels have stable identities. The first probe returns a parallel worker to the scheduler thread. After the batch joins, only this thread can change the queues. It cannot preempt the running goroutine. Each ready operation has its own bit, including repeated uses of one channel. The scheduler samples a case uniformly from the set bits using a pseudorandom rank and rejection sampling. With no ready case, a default runs immediately.

A [blocking select](../../../../runtime/ownership_select_linux_amd64.go) publishes one record for the entire goroutine. It contains two masks for the send and receive cases. Each arm records its channel ID and any offered word or owner. Filtering by the complete ID preserves the original case positions, including repeated channels. The record holds no stack addresses. An ordinary waiter on the opposite queue takes priority. Otherwise the runtime finds the oldest compatible selection and picks one of its matching cases. It unlinks the whole record before publishing the wakeup. The resumed case consumes the saved result without another queue operation. Cancellation removes a pending selection or discards an already matched scalar result and takes the compiler's normal cancellation exit.

A parked selection stores its own links. The queue can hold a selection for every live worker and main. Looking for a matching operation costs time proportional to the number of parked selectors examined. Each record reserves 64 scalar and 64 pointer slots even when only two are needed. The pointer slots and their mask require 520 bytes per selection on amd64. [Model tests](../../../../runtime/ownership_waitq_linux_amd64_test.go) compare registrations, probes, matches and cancellations against a slice. [Native traces](select_linux_amd64_test.go) check that neither a waiting nor a matched worker enters a case after main returns. A separate [deadlock test](multiworker_linux_amd64_test.go) parks all 65 goroutines and verifies cleanup before the diagnostic.

The [two-channel benchmark](testdata/bench/multiselect/main.go) checks the index of each of 100,000 messages. Both ends choose between the same two unbuffered channels. The [direct handoff benchmark](testdata/bench/handoff/main.go) counts each direction of 100,000 round trips separately. Each comparison uses 51 alternating samples per mode, one CPU and `GOMAXPROCS=1`. The time for compiling the main package excludes linking. Process time includes startup.

| Workload | Mode | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | Median peak KiB | Transfers/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| [Two-channel select](testdata/bench/results/linux-amd64-v14-multiselect.json) | Ordinary | 10.18 | 30.91 | 34.18 | 28.65 | 1,684 | 3,234,989 |
| | Checked | 10.27 | 12.59 | 15.55 | 11.28 | 84 | 7,944,148 |
| [Direct handoff](testdata/bench/results/linux-amd64-v14-handoff.json) | Ordinary | 10.12 | 29.22 | 35.18 | 27.06 | 1,664 | 6,845,658 |
| | Checked | 9.77 | 15.22 | 17.62 | 13.78 | 76 | 13,140,313 |

The two workloads exercise cooperative scheduling. The measurements do not establish fairness, performance on several CPUs or a bound on retained memory. Reproduce them with `--workload multiselect` and `--workload handoff` in the [measurement script](testdata/bench/measure.py).

A polling loop and a worker cycling messages through its own buffer could starve peers. The linker rejects general loops in either call graph, even if they contain channel operations. A finite range or [verified scan](induction.go) still runs until it finishes or parks, even if a peer is ready. The progress check cannot guarantee fairness. The readiness probe would need synchronization if multiple threads could access the queue. [Selection](select.go) · [Tests](select_test.go)

Each shared channel has [one closer](drain.go). Main can close at the top level once all workers with send access have joined. No later send or second close is allowed. Alternatively one direct launch of a local worker can close after its last send. It may keep using other channels. In that case main cannot send on the closed channel. The compiler checks concrete local bodies to distinguish receivers from senders even when the parameter is bidirectional. A receiver in an opaque dependency still needs a receive-only parameter.

For a group of senders, [check the join](channeljoin.go) before granting main the right to close. Each group phase has its own private channel. A worker signals completion after its final defer. The compiler checks which argument carries the signal, counts the actual launches, and verifies an unconditional receive for each of them. A bounded variable range must reuse the exact immutable count at the wait. Direct launches outside the group, a wait on another group, and a wait from an earlier phase cannot end the sender's access.

In this [pipeline](testdata/bench/joinrelay/main.go), four relays are already draining `in` when the writers start. The output buffer has space for all the messages.

```go
for i := range items {
	writers.Go(func() {
		p := new(i - 1)
		in <- p
	})
}
writers.Wait()
close(in)
relays.Wait()
close(out)
```

Closing the input lets the relays finish. Each queued pointer stays live until the next stage takes it or scheduler cleanup releases the unread value. A relay can range over a captured bidirectional input if it only reads from that handle.

A [signal channel](signal_test.go) can carry `struct{}` or a named empty struct. Each send requires an empty literal or a local name. A private queue only needs the occupancy and closed state. A shared channel reuses the word exchange protocol, including readiness, registration, selection and cancellation. A closed receive yields the same empty value as an ordinary receive and reports false through the second result. The compiler rejects effectful send expressions even in a select arm that might lose.

```go
func produce(out chan<- int) {
	for i := range 3 {
		out <- i
	}
	close(out)
}

func main() {
	c := make(chan int, 1)
	go produce(c)
	total := 0
	for v := range c {
		total += v
	}
	if total == 3 {
		println("ok")
	}
}
```

In `case p, ok := <-ch:`, the checker verifies the temporary receive and the assignment to the two user variables together. The [first statement](optionalreceive.go) must test `ok` or `!ok`. A [separate check](selectaudit.go) on a registered pointer receive verifies the selected channel, destination, cancellation cleanup and assignment of the status from that same pointer. If close wins, no owner is acquired. A subsequent unchecked pointer receive still requires proof that the channel is open.

A [pointer range](pointerdrain_linux_amd64_test.go) declares a fresh owner for each successful receive. With `p, ok := <-c`, the [next statement](optionalreceive.go) must test `ok` or `!ok` directly. An if initializer can use the same test. Only the successful edge supplies an owner. Testing the Boolean again cannot restore an owner that has moved. To permit close, the checker inspects all users of the channel. An unchecked single-result pointer receive must precede the close in main or occur in a worker that main has already joined before closing. A worker that closes cannot establish that order with other receivers.

Close preserves matched values, wakes blocked receivers and leaves buffered values in FIFO order. A receive on a closed, drained channel is ready and returns the zero value with a false status. The range loop exits before assigning that zero to the destination. A checked channel range requires a receive-only worker or a main receiver with a verified close. The body cannot send on the same channel. Every iteration must consume a message, park or exit. [Behavior tests](drain_test.go) · [Worker cleanup at close](drain_linux_amd64_test.go)

Main returning cancels suspended workers. A deadlock also cancels main. The runtime removes unmatched waiters, resumes each suspended exchange once into its cleanup branch, drains remaining channel owners and releases all stacks. A matched goroutine is already runnable. Queued workers that never started own no stack and execute no user code. Cancellation skips user defers. A deadlock prints the diagnostic and exits with status 2. The checked runtime omits the usual goroutine stack dump. [Runtime protocol](../../../../runtime/ownership_handoff_linux_amd64.go) · [Lifetime tests](multiworker_linux_amd64_test.go)

The Rust standard library separates [rendezvous](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/library/std/src/sync/mpmc/zero.rs) from [buffered delivery](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/library/std/src/sync/mpmc/array.rs). Both designs have a precise point at which responsibility for a value changes hands. Here the checked runtime can perform that move while the peer is parked, using Go’s existing wait queues.

The linker checks the entire worker call graph, including separately compiled packages. The named worker can hold local borrows and heap owners across an exchange, including allocations returned by helpers in other packages. Only the named worker may call the worker exchange entry. Helpers must return before it can park. Each exchange therefore has access to all live worker bindings through the existing scope cleanup. The linker verifies the entry used at each call site and rejects an older worker that lacks this cancellation path. A worker can also grow a local slice of scalar elements and retain its backing allocation across an exchange. Its existing scope cleanup releases the current allocation on normal return or cancellation. With a worker, both goroutines can use checked integer, array and slice range loops. The linker rejects general `for` loops anywhere in either call graph because a spinning goroutine could starve its runnable peer. A long finite computation can delay the peer until the next rendezvous. Recursive call chains exceed the static stack bound. The linker independently checks the stack bound for both trampolines and verifies the direct calls that publish and enter the worker. Rust records locals live at suspension and elaborates drops when a coroutine is destroyed. The checked Go worker already retains its stack at each exchange, so its cancellation branch can reuse the same conditional drops as a lexical scope exit. Native tests trace the order and addresses of mapped releases and inspect both allocator bitmaps at process exit. [Heap cleanup tests](worker_cleanup_linux_amd64_test.go) [Linker checks](../../../link/internal/ld/ownership.go) · [Rust coroutine layout](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_transform/src/coroutine/layout.rs) · [Rust coroutine drop](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_transform/src/coroutine/drop.rs)

The bounded fan-in workload sends 200,000 integers from 64 workers through a three-slot buffer. A single pinned CPU runs both modes with `GOMAXPROCS=1`. The table reports 101 alternating samples, including process startup. Peak RSS is sampled. To reproduce from the repository root, run `GOMAXPROCS=1 GOAMD64=v1 GOFLAGS=-buildvcs=false taskset -c 0 python3 src/cmd/compile/internal/ownership/testdata/bench/measure.py bin/go --workload fanin --samples 101`. [Raw results](testdata/bench/results/linux-amd64-v5-fanin.json)

| Metric | Ordinary Go | Ownership |
| --- | ---: | ---: |
| Median elapsed time | 18.76 ms | 16.66 ms |
| p95 elapsed time | 22.85 ms | 21.26 ms |
| Median CPU time | 17.04 ms | 14.89 ms |
| CPU utilization | 90.20 % | 88.70 % |
| Median throughput | 10.66 million/s | 12.00 million/s |
| Median peak RSS | 1,844 KiB | 336 KiB |
| Median package compilation | 11.95 ms | 11.98 ms |

Tail latency varied between runs. In an [earlier 31-sample run](testdata/bench/results/linux-amd64-v5-fanin-repeat.json) the median also favored ownership, but p95 was 37.08 ms for ownership and 22.12 ms for ordinary Go. This comparison does not establish an improvement in tail latency or compile time.

The handoff benchmark exchanges 200,000 scalar values in 100,000 round trips and verifies their sum. On one pinned AMD EPYC 9V74 CPU at `1b57ae0d`, 51 alternating samples per mode gave the following results. Latency includes process startup, and peak RSS is sampled. [Workload](testdata/bench/handoff/main.go) · [Full measurement](testdata/bench/results/linux-amd64-1b57ae0d-handoff.json)

| Metric | Ordinary Go | Ownership |
| --- | ---: | ---: |
| Median process time | 30.53 ms | 5.09 ms |
| p95 process time | 41.42 ms | 7.68 ms |
| Median transfers per second | 6.55 million | 39.32 million |
| Median process CPU time | 27.96 ms | 4.39 ms |
| Median sampled peak RSS | 1,660 KiB | 32 KiB |
| Median package compilation | 10.64 ms | 9.76 ms |
| Executable size | 1,896,600 bytes | 46,595 bytes |

Use a CPU available to the process for the affinity argument.

```sh
GOMAXPROCS=1 GOAMD64=v1 taskset -c 2 python3 src/cmd/compile/internal/ownership/testdata/bench/measure.py ./bin/go --samples 51 --workload handoff
```

### Sending a record with a slice field

The [pipeline](testdata/bench/packetpipe/main.go) sends 262,144 records to two workers. Each worker appends to the received slice, grows it beyond its initial capacity and calls a sink through an interface. Halfway through, the parent recovers from a failed construction in a separate call. It then finishes sending, closes the input and checks both workers' totals.

For this layout the [compiler](packet.go) verifies every sender, worker launch and receiver before changing any type. A zero-argument constructor in a checked dependency must return a pointer to a named record with one initialized slice and otherwise scalar fields. The constructor's verified zero allocation allows the compiler to place the initial backing array directly in the message. Main can fill scalar fields and proven in-bounds elements before sending. The existing pointer transfer protocol handles waiting, delivery and cancellation. No queue entry borrows a producer stack.

A private worker receives each record in a channel range. At the start of the iteration the compiler checks the exact owner, field and bounds of the new slice header. Growth acquires a separate backing allocation. The worker releases it before the enclosing record on exit. [Tests](packet_linux_amd64_test.go) trace normal drain, queued messages, a worker blocked after growth, recovery during construction and recovery in the parent. The [verifier tests](packet_test.go) change the receiver, projection and allocation facts independently. Forwarding the record, keeping an alias after send, mixing factories and passing a worker as a function value remain unsupported.

### Transferring a heap owner over a channel

The [operand pass](sendoperand.go) gives direct sends such as `ch <- new(42)` a private owner slot. It also handles nonempty pointer-free composite literals and checked factories. In a select, all send values are evaluated before probing readiness. A send that wins transfers its slot. The other slots are released when control leaves the select, including default, break, return, panic and cancellation. Receive destinations stay on the selected path. The [tests](pointerselect_linux_amd64_test.go) cover mixed scalar and pointer evaluation order, duplicate channels and a worker cancelled immediately after a match.

A shared `chan *T` can transfer a named owner. For `p := new(T); c <- p`, the compiler follows the send back to the allocation and places it on the ownership heap. This also works through local moves and checked pointer relays. A factory result or an owner received on the channel can be sent the same way. The receiver can declare a fresh name with `q := <-c`. A loop may also refill a moved enclosing slot with `p = <-c`. The sender relinquishes its name at `c <- p`. Using it again or sending it while a deferred call retains a borrow is a compile-time error. The pointee must have positive size and contain no pointers. The send operand identifies the local slot that takes the payload back on cancellation. The checker rejects borrowed addresses and nil. [Compiler checking](handoff.go) · [Native transfer tests](pointer_channel_linux_amd64_test.go)

An ignored receive transfers ownership too. For `<-c`, `_ = <-c`, `_, ok := <-c` and `for range c`, the compiler uses a private temporary until it can distinguish cancellation, delivery and close. The [verifier](discardreceive.go) checks the slot, cancellation branch, status and guarded releases. A matched value is released before entering a range or select body. A closed empty channel contributes no owner. [Syscall traces](pointerdrain_linux_amd64_test.go) check the order of releases and the disposition of any unconsumed tail.

A suspended operation keeps an undelivered object in the waiting goroutine's mailbox. Taking a payload clears that slot. If main returns while the worker is suspended, the exchange returns any still-owned payload to the worker's local variable before the compiler-generated cleanup runs. This covers both a send that never matched and a receive that matched just before shutdown. Deadlock and process-fatal exits terminate the process. [Runtime](../../../../runtime/ownership_handoff_linux_amd64.go) · [Rust zero-capacity channel](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/library/std/src/sync/mpmc/zero.rs)

In a [pointer select](pointerselect_linux_amd64_test.go), cases can offer the same local owner on multiple channels. The offer borrows the payload while the sender is parked. Claiming a case unlinks the complete registration before waking the selected goroutine. Only the winner transfers ownership. A matched worker cancelled before resumption completes the transfer into or out of its drop slot before taking the cleanup exit. It never executes the user case. The [lowering audit](selectaudit.go) checks that registration, selection, transfer and cancellation agree. The [queue model](../../../../runtime/ownership_waitq_linux_amd64_test.go) checks competing scalar and pointer offers, including the highest case bit. The order of claiming and waking follows the same principle as Rust’s [channel waker](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/library/std/src/sync/mpmc/waker.rs).

A [loop-carried owner](loopowner_test.go) is live on first entry, on every continue and at the end of each iteration. A break contributes to the join after the loop. A path that breaks with an empty slot prevents reads after the loop. The zero-iteration path cannot supply an owner first acquired inside the loop. While receiving into a slot after a conditional move, cancellation can own both the incoming object and the old object. The [audit](selectaudit.go) checks both cleanup obligations and the order of stores on successful delivery. A pointer retained by a range, closure or deferred call cannot participate in this protocol.

```go
p := new(page)
for range exchanges {
	select {
	case a <- p:
	case b <- p:
	}
	p = <-reply
}
```

#### Pointer transfers and value dispatch on v17

[Pointer selection](testdata/bench/pointerselect/main.go) sends one 16 KiB array over either of two channels and receives it back 100,000 times. [Draining](testdata/bench/pointerdrain/main.go) sends 100,000 records through two buffered channels with a close at each stage. Both count 200,000 transfers. [Value dispatch](testdata/bench/boxed/main.go) alternates two interface receivers for one million calls. Each row summarizes 51 alternating samples with one pinned CPU and GOAMD64=v1. The times include process startup. Compilation was slower for selection and interface dispatch. These results apply to the workloads and host measured.

| Workload | Mode | Compile ms | Wall ms | p95 ms | CPU ms | Peak KiB | Transfers or calls/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| [pointerselect](testdata/bench/results/linux-amd64-v17-pointerselect.json) | Ordinary | 11.63 | 47.77 | 59.60 | 43.82 | 1,632 | 4,186,568 |
| [pointerselect](testdata/bench/results/linux-amd64-v17-pointerselect.json) | Ownership | 12.72 | 21.83 | 30.92 | 19.51 | 100 | 9,160,892 |
| [pointerdrain](testdata/bench/results/linux-amd64-v17-pointerdrain.json) | Ordinary | 11.27 | 11.11 | 12.71 | 9.78 | 3,240 | 18,008,773 |
| [pointerdrain](testdata/bench/results/linux-amd64-v17-pointerdrain.json) | Ownership | 11.24 | 8.61 | 10.64 | 7.55 | 96 | 23,220,098 |
| [boxed](testdata/bench/results/linux-amd64-v17-boxed.json) | Ordinary | 10.98 | 31.18 | 39.39 | 28.13 | 6,500 | 32,073,282 |
| [boxed](testdata/bench/results/linux-amd64-v17-boxed.json) | Ownership | 11.62 | 8.63 | 10.38 | 7.61 | 20 | 115,808,698 |

The pointer benchmark moves one 16 KiB array back and forth 100,000 times and checks its final element. The two modes run the same source. With one pinned CPU and 51 alternating samples per mode at `ec10062a`, the measurements were as follows. Reproduce them with `--workload pointerhandoff`. [Source](testdata/bench/pointerhandoff/main.go) · [Pointer results](testdata/bench/results/linux-amd64-ec10062a-pointerhandoff.json) · [Scalar control](testdata/bench/results/linux-amd64-ec10062a-handoff.json)

| Metric | Ordinary Go | Ownership |
| --- | ---: | ---: |
| Median process time | 30.43 ms | 7.02 ms |
| p95 process time | 49.25 ms | 8.25 ms |
| Median transfers per second | 6.57 million | 28.50 million |
| Median process CPU time | 27.76 ms | 6.08 ms |
| Median sampled peak RSS | 1,664 KiB | 36 KiB |
| Median package compilation | 11.20 ms | 11.08 ms |
| Executable size | 1,897,076 bytes | 48,526 bytes |

These timings include process startup. The ordinary binary uses the standard runtime and scheduler. The ownership binary uses the single-threaded scheduler for two goroutines. The workload allocates one array. Each subsequent transfer measures handoff of that same object.

For this pointer workload, ordinary builds using `-trimpath -buildvcs=false` produced byte-identical ELF text sections with this fork and the official Go 1.27.5 toolchain on linux/amd64, linux/386 and linux/arm64. The 386 and arm64 results were cross-compilation checks. In 31 alternating single-CPU compilations of a separate 512-function ordinary package on linux/amd64, median compiler wall time was 173.85 ms upstream and 172.77 ms on the fork. These comparisons cover ordinary code generation and compilation of the measured inputs.

The fresh-owner workload allocates a new 4 KiB page in each of 50,000 iterations, sends it to the worker, and consumes its reply. At `6d15f71f`, 51 alternating runs on one pinned CPU gave median process times of 37.68 ms in ordinary Go and 6.97 ms in ownership mode. The p95 times were 120.78 ms and 10.85 ms, and median CPU times were 32.26 ms and 5.65 ms. Sampled median peak RSS was 6,596 KiB and 40 KiB, respectively. Compiler time for the package was 12.45 ms and 12.07 ms. Reproduce with `--workload newhandoff`. [Source](testdata/bench/newhandoff/main.go) · [Measurements](testdata/bench/results/linux-amd64-6d15f71f-newhandoff.json)

### Growing a slice in a worker

A worker can grow a local slice of integers or booleans and retain it across channel operations. When main exits, the worker releases the current backing allocation before its stack is unmapped. The native tests inspect actual pool occupancy and mapping lifetimes for a worker suspended during either a send or a receive. They also force mapping relocation to fail and verify the allocate-copy-release path. [Tests](worker_slice_linux_amd64_test.go)

A deferred call can observe the capacity of its saved slice header. When ordinary Go would copy a small frame buffer to the heap and round its capacity, the checked compiler gives the borrow the same rounded capacity. The backing storage stays live through the deferred call. Heap-backed slices keep their existing capacity. [Capacity regression tests](slice_test.go)

The differential runner compares four element widths, three initial capacities, three append patterns, four ways of scanning the resulting slice, and both inlining settings. It builds each source with default optimization, `-l` and `-N -l`. With Go 1.27.5 as the reference, 696 checked builds matched for all 40 input lengths and 168 hit documented compile-time restrictions. Run the comparison on linux/amd64. [Generator](testdata/appendcapacity/compare.py)

```sh
python3 src/cmd/compile/internal/ownership/testdata/appendcapacity/compare.py /path/to/go1.27.5/bin/go ./bin/go
```

The worker-append workload collects 100,000 integers, reports the growing length after each append, then sends a checksum. On one pinned CPU at `7ed5b14c`, 51 alternating runs per mode gave the following results. Process times include startup and 200,001 channel transfers. Reproduce the comparison with `--workload workerappend`. [Source](testdata/bench/workerappend/main.go) · [Measurements](testdata/bench/results/linux-amd64-7ed5b14c-workerappend.json)

| Metric | Ordinary Go | Ownership |
| --- | ---: | ---: |
| Median process time | 32.48 ms | 7.49 ms |
| p95 process time | 46.86 ms | 10.70 ms |
| Median transfers per second | 6.16 million | 26.70 million |
| Median process CPU time | 29.63 ms | 6.41 ms |
| Median sampled peak RSS | 5,904 KiB | 804 KiB |
| Median package compiler time | 12.80 ms | 11.05 ms |

### Worker heap reclamation

The worker-heap benchmark keeps two independently allocated 16 KiB arrays live during 200,000 scalar transfers and checks the result before main returns. On the same pinned CPU at `67319f19`, 51 alternating runs per mode yielded the following measurements. Use `--workload workerheap` with the command above to repeat them. [Workload](testdata/bench/workerheap/main.go) · [Measurement](testdata/bench/results/linux-amd64-67319f19-workerheap.json)

| Metric | Ordinary Go | Ownership |
| --- | ---: | ---: |
| Median process time | 28.36 ms | 6.69 ms |
| p95 process time | 29.15 ms | 6.85 ms |
| Median transfers per second | 7.05 million | 29.90 million |
| Median process CPU time | 26.32 ms | 5.81 ms |
| Median sampled peak RSS | 1,676 KiB | 40 KiB |
| Median package compilation | 9.39 ms | 9.33 ms |
| Executable size | 1,897,098 bytes | 48,591 bytes |

There is a cost to making worker cancellation observable at every exchange. On the scalar-only handoff workload, median checked process time increased from 5.09 ms to 6.71 ms across the two revisions. The ordinary median in the later run was 28.38 ms. Both measurements include startup. Native tests independently verify the release of both mappings and stacks and the occupancy of both allocator pools before and after shutdown. [Scalar measurement](testdata/bench/results/linux-amd64-67319f19-handoff.json) · [Lifetime tests](worker_cleanup_linux_amd64_test.go)

Preserving the compiler-visible bound on deferred-call replay also affects single-goroutine programs. On the range-defer workload, 101 alternating runs of the checked binaries from `87ce8010` and `32a6f770` on one pinned CPU gave median process CPU times of 1.60 ms and 1.75 ms respectively. Median process wall times were 2.09 ms and 2.57 ms. Each process invokes the test function 90,000 times. [Range-defer workload](testdata/bench/rangedefer/main.go) · [Replay change](https://github.com/yaseralnajjar/go/commit/32a6f770)

### Local scalar interface dispatch

A single call site can select between concrete types with different widths and method bodies. The compiler gives each local binding its own typed slots. A zero tag or an out-of-range tag terminates the process. A 4,096-history test checks six successive assignments and calls, including calls on the previous receiver when a branch leaves the binding unchanged. It compares results with an independent calculation and with ordinary Go under three optimization settings. [Differential tests](interface_test.go)

The four-type benchmark makes one million calls per process. On this shared linux/amd64 host, 31 alternating runs used median process CPU times of 5.95 ms in ownership mode and 25.22 ms in ordinary mode. Median elapsed times were 17.90 ms and 63.44 ms, respectively. Elapsed and compiler timings include contention from other builds. Run `GOMAXPROCS=1 python3 src/cmd/compile/internal/ownership/testdata/bench/measure.py bin/go --workload interface --samples 31` from the repository root. [Workload](testdata/bench/interface/main.go) · [CPU, latency, throughput, RSS and compiler measurements](testdata/bench/results/linux-amd64-44c07053-interface.json)

For the same source, ordinary compilation on this fork and the official Go 1.27.5 release produced byte-identical ELF text sections for Linux/amd64, Linux/386 and Linux/arm64 under default, `-l` and `-N -l` settings. The 386 and arm64 checks used cross-compilation. Inspection of the checked host and dispatcher object relocations confirmed direct calls to the concrete receiver methods and the invalid-tag trap. In a separate compiler mutation run, forcing the tag store to zero caused the checked binary to exit with status 2 before either method ran. Removing the reassignment tag store or swapping the assigned tags independently caused the native test to report an incorrect result. [Relocation checks](interface_test.go)

### Receiving in a condition

In an `if` condition, a leading scalar receive from a shared channel can use the same [cancellation path](channel.go) as an ordinary assignment. In `if <-c == 2 || test()`, the receive runs after any initializer and the call still runs only on a mismatch. A prefix such as `(<-a - <-b) * <-a` receives in source order. A conditional operand such as the right side of `ok && <-c == 1` performs the exchange only when reached. Each operand can start a new receive sequence. A mutable read or potential fault prevents lifting a later receive ahead of that operation. [Lifetime tests](worker_cleanup_linux_amd64_test.go) check skipped receives and cancellation while evaluating nested operands. [Shared channel tests](handoff_test.go) cover both worker and main receives.

### Maps of owners

A [dynamic map](pointermap.go) with an integer, Boolean or immutable string key can take ownership of a non-nil pointer to a nonempty, pointer-free allocation. A dynamic key, guarded lookup or range loop selects this representation for the entire map. The map must be local and have a concrete type. A store consumes a fresh allocation or a named heap owner. Replacing an entry releases its old allocation only after the new value is available. A fallible factory requires a stable key.

```go
m := make(map[int]*int)
for i := range 1024 {
    m[i] = new(int)
}
if p, ok := m[k]; ok && *p == 0 {
    println("zero")
}
delete(m, k)
```

The guard establishes presence before the first scalar read. A nil test also works. A loan cannot be captured, retained or moved out. Only length queries can observe the table during a loan. The exclusive pointer permits scalar field and element updates. The [flow graph](flow.go) checks the last projection on each path, including loop backedges and switch fallthrough. A single replacement or deletion can use the old value while evaluating its operands. For example, a guarded lookup may end in `m[k] = cell(*p + 1)` if `cell` returns a fresh pointer and the old `p` cannot be used again. Parallel assignments do not get this exception. The [forward audit](entryaudit.go) checks that every path from a conflicting table access to a projection crosses a fresh binding.

An immediately following guard may use an early return, break or continue on a missing key. The guard may be inverted, including a condition such as `!ok || *p < 0` where the pointer is available in the else arm. The [runtime](../../../../runtime/ownership_pointermap_linux_amd64.go) uses the scalar index to find a numbered payload slot. Payloads up to one machine word move into that slot because their pointer identity cannot be observed. Larger values stay in their original allocations. Deletion recycles a slot. Clear and scope exit release occupied slots and both storage arrays.

[Compiler tests](pointermap_test.go) cover missing keys, invalid transfers, short-circuit order, reuse and growth. [Native tests](pointermap_linux_amd64_test.go) trace releases on replacement, recovery, a failed acquisition and worker cancellation. A separate test processes 192 MiB of payloads under a 32 MiB address-space limit. The [runtime fuzzer](../../../../runtime/ownership_pointermap_linux_amd64_test.go) compares values against ordinary maps and checks the free list, external pointer identities and pool occupancy.

The [benchmark](testdata/bench/pointermap/main.go) performs 65,536 updates across 256 integer keys and checks each remaining value before deletion. In [51 alternating runs](testdata/bench/results/linux-amd64-v7-pointermap.json) pinned to one CPU, median elapsed time was 2.04 ms checked and 2.67 ms ordinary. The p95 was 2.70 ms versus 4.52 ms. An earlier run had a higher checked p95, so these short runs do not establish a general tail latency improvement. Median sampled high-water RSS was 64 KiB versus 2,108 KiB. Sampling can miss the peak in short-lived processes. These measurements include process startup and cover a one-word payload. Larger objects can exhaust the small-object pool and require individual mappings.

### String-key maps

A local map can store literal keys, dynamic strings, named strings and substrings. The compiler marks a literal at the insertion site. Every other nonempty key is copied on first insertion. A subsequent assignment to an equal key reuses the first key's storage. Lookup and deletion only borrow the argument. Empty keys retain no pointer. This allows a key to survive the scope of the original bytes, including a substring whose source allocation has been released. Values can be scalars or empty structs. Pointer values follow the [entry lifetime rules](#maps-of-owners).

The sign of the entry length distinguishes a private copy from a literal without changing the entry width. A negative length records an owned copy. Growth and probe-chain repair move the entire entry, transferring its obligation. Deletion frees the removed key before closing the gap. Clearing releases all remaining copies. [Lifetime tests](stringkey_linux_amd64_test.go) trace the original and copied keys across overwrite, deletion, recovery and worker cancellation. The frontend preserves explicit block boundaries in checked mode so that an inner local ends at its closing brace. [Bounds](extent.go) inferred from an early exit in a nested block expire there as well.

The [runtime table](../../../../runtime/ownership_stringmap_linux_amd64.go) grows at three-quarters occupancy. Linear probing compares the bytes of equal-length keys with matching hashes. Deletion shifts an entry backward only when its search would have crossed the gap. Clearing, scope exit and worker cancellation release the backing allocation. Capacity remains at the high-water mark after individual deletions. The deterministic hash has no worst-case constant-time guarantee. The [runtime tests](../../../../runtime/ownership_stringmap_linux_amd64_test.go) force collisions, wraparound and deletion patterns. The [worker tests](stringmap_linux_amd64_test.go) trace release after suspension.

The [compiler](../walk/ownershipintmap.go) combines addition or subtraction into one lookup after evaluating both operands. A word-sized sum gives the same low bits as the declared integer operation, including on overflow. Reads convert back to the source type. [Compiler tests](stringmap_test.go) include named narrow integers, evaluation order, updates on absent keys, zero bytes and invalid UTF-8.

A [native stress test](stringkey_linux_amd64_test.go) inserts and updates 1,048,576 keys over 16,384 rounds. The worker keeps its last 64 keys at the final send. The test checks the actual pool bitmaps at that point and at process exit. It expects exactly 64 cells and one table page before cancellation and no occupied slots afterward. System call traces check for unexpected overflow mappings. A separate runtime test places both ends of the key against inaccessible pages for every length from zero to one page.

The [key churn benchmark](testdata/bench/keycopy/main.go) inserts 256 distinct 24-byte keys, updates them, looks them up and removes them in each of 256 rounds. Each measurement below used 51 samples per mode on one CPU. Run `measure.py` with `--workload keycopy --samples 51`. The first two rows are development measurements. The first implementation exhausted the small pool and issued a private mapping for each additional small object. Increasing its fixed storage by 60 KiB reduced those calls. Hashing whole words within the key bounds and using Go's byte equality routine reduced CPU time further.

| Version | Ordinary median ms | Checked median ms | Checked p95 ms | Checked CPU ms | Checked peak KiB |
| --- | ---: | ---: | ---: | ---: | ---: |
| [64 small slots](testdata/bench/results/linux-amd64-v13-keycopy-small-pool.json) | 11.19 | 160.36 | 251.62 | 143.98 | 832 |
| [1,024 small slots](testdata/bench/results/linux-amd64-v13-keycopy-byte-hash.json) | 10.85 | 16.19 | 19.93 | 14.59 | 76 |
| [Word hashing](testdata/bench/results/linux-amd64-v13-keycopy.json) | 11.85 | 7.66 | 10.43 | 6.62 | 76 |

In the last run median compilation took 11.84 ms ordinary and 11.06 ms checked. A round of four operations counted as one key, giving 5.53 and 8.56 million keys per second. The [string result workload](testdata/bench/results/linux-amd64-v13-stringresult.json) took 9.10 ms and 4.40 ms respectively. Its median compile time increased from 9.87 ms to 10.14 ms. For [16 recurring keys](testdata/bench/results/linux-amd64-v13-stringmap.json), medians were 17.97 ms and 15.87 ms. These process measurements include startup. RSS sampling can miss short peaks. Larger working sets can still overflow the fixed pools.

The [benchmark](testdata/bench/stringmap/main.go) counts one million labels using 16 distinct keys and checks every final count. These [51 alternating samples](testdata/bench/results/linux-amd64-v7-stringmap.json) used one CPU and `GOMAXPROCS=1`. The distribution and key lengths affect the result.

| Build | Median compile ms | Median wall ms | p95 wall ms | Median CPU ms | Median peak KiB | Updates/s |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Ordinary | 14.41 | 18.64 | 30.95 | 16.40 | 1,680 | 53,649,358 |
| Ownership | 13.26 | 13.15 | 15.99 | 11.60 | 44 | 76,065,445 |

### Integer-key maps

A fresh local integer-key map grows on demand. Reads of pointer-free values return a copy. An absent key yields the zero value and a false presence bit. Arithmetic uses the declared value width. The compiler preserves Go's ordering of key and value expressions before lowering map operations. The declaring function owns the table across synchronous calls. Checked scalar-map operations use the instantiated key and value representations. Their generic dictionaries omit the ordinary map descriptor, which also limits debugger access to these locals. The checker accepts declarations in loop initializers. A capacity hint is evaluated once. Storage grows on demand. The whole map can be a type parameter when its instantiated representation and dictionary slots are verified. Captured or reassigned headers and map results remain unsupported.

Maps with up to eight entries start in a packed array. Inserting a ninth distinct key allocates a directory of radix trees. A reversible permutation spreads keys across the directory, and each branch tests a different bit of the remaining key. Even a set deliberately chosen to land in one bucket needs at most 64 branch visits per lookup. Growing adds one prefix bit to the directory. It copies the nodes into one new allocation and splits only the roots whose subtrees now belong to two buckets. Deletion reuses slots within that allocation. A tree retains its capacity when emptied by deletion. Clearing the map releases the allocation immediately. Returning, breaking, continuing and cancelling a suspended worker release each live allocation at the corresponding scope exit. Native tests count live pool slots and private mappings before and after cancellation and exercise kernel allocation failures. [Compiler tests](intmap_test.go) · [Native lifetime tests](intmap_linux_amd64_test.go) · [Runtime](../../../../runtime/ownership_intmap_linux_amd64.go)

The `intmap` benchmark increments counters 131,072 times, checks every count and deletes every entry. With 31 alternating runs per mode on one pinned CPU, linear search exceeded ordinary Go's CPU time at 128 keys and above. These whole-process measurements include startup. To reproduce a row, pass `--workload intmap --map-keys N --samples 31` to the benchmark command above. [Workload](testdata/bench/intmap/main.go) · [Full measurements](testdata/bench/results/linux-amd64-781c66b2-intmap-sizes.json)

| Distinct keys | Ordinary CPU | Ownership CPU | Ordinary peak RSS | Ownership peak RSS |
| ---: | ---: | ---: | ---: | ---: |
| 1 | 4.51 ms | 0.98 ms | 1,668 KiB | 20 KiB |
| 8 | 4.14 ms | 1.07 ms | 1,668 KiB | 28 KiB |
| 32 | 4.51 ms | 2.67 ms | 1,688 KiB | 32 KiB |
| 128 | 5.14 ms | 11.43 ms | 1,696 KiB | 32 KiB |
| 256 | 5.02 ms | 28.00 ms | 1,704 KiB | 32 KiB |
| 1024 | 5.32 ms | 89.95 ms | 1,732 KiB | 48 KiB |
| 4096 | 6.47 ms | 371.87 ms | 1,852 KiB | 96 KiB |

On the same seven-size workload the radix tree reduced median process CPU time at 4,096 keys from 371.87 ms to 21.94 ms. Ordinary Go took 5.78 ms in the paired run. At 1,024 keys the checked executable used 4.90 ms and ordinary Go used 5.43 ms. Each row includes compilation time, elapsed time, throughput and sampled memory use. [Radix-tree measurements](testdata/bench/results/linux-amd64-c7d24369-intmap-sizes.json)

The runtime benchmark isolates lookup, missing-key lookup, increment and delete/reinsert pairs after initialization. It compares ordinary Go maps with calls to the ownership primitives for dense, high-bit and permuted keys. Across three samples at 4,096 dense keys, the median lookup took 98.0 ns in the radix tree and 9.1 ns in ordinary Go. The median delete/reinsert pair took 223.1 ns and 42.6 ns, respectively. Run `GOMAXPROCS=1 bin/go test -tags=goownership -run=^$ -bench=^BenchmarkOwnershipIntMap$ -benchtime=50ms -count=3 runtime` on linux/amd64. [Benchmark](../../../../runtime/ownership_intmap_bench_linux_amd64_test.go) · [All samples](testdata/bench/results/linux-amd64-c7d24369-intmap-operations.txt)

With the prefix directory, 31 alternating runs of the 4,096-key executable used a median of 2.01 ms of process CPU time in checked mode and 5.88 ms in ordinary mode. The steady-state benchmark measures process CPU and elapsed time separately. Over five 75 ms samples, median CPU time was lower in checked mode in 62 of 75 comparisons across five sizes, three key distributions and five operations. At 4,096 high-bit keys, increments took 13.96 ns of CPU time in checked mode and 12.73 ns in ordinary Go. On the same keys, delete/reinsert pairs took 27.29 ns and 47.67 ns respectively. Run the runtime benchmark above with `-benchtime=75ms -count=5` to include the full build-and-release operation. [Whole-process results](testdata/bench/results/linux-amd64-3f4f2db9-intmap-sizes.json) · [Per-operation samples](testdata/bench/results/linux-amd64-3f4f2db9-intmap-operations.txt)

### Private buffered channels

A defining `make(chan T, N)` creates a fresh local channel in each execution of its block. The checker tracks the head, number of queued values and closed state. Sends, receives and close must occur in the same control-flow body as the make. An unconditional brace block within that body can use the channel. Moving an operation into a conditional branch or a loop with an outer make requires another proof. A send requires space in an open channel. A receive requires a queued value or a closed channel. Closing preserves FIFO order. After a scalar queue drains, receives return the zero value and a false status. The checker rejects aliases, captures, channel parameters and results, and operations whose readiness it cannot establish.

For pointer elements, each send transfers a live owner to a fresh compiler temporary. The original name becomes unusable. A receive moves the oldest pending temporary into a new local owner. Closing a queue leaves its entries intact. Unreceived entries remain in the scope’s cleanup list, including during worker cancellation. A discarded receive retires the oldest owner before the next statement. An empty closed queue yields false for `_, ok := <-q`. Receiving a named owner from an empty queue, sending a borrow or reusing a moved pointer is rejected. [Ownership transfer tests](pointer_channel_linux_amd64_test.go)

For scalars and small records and arrays the compiler uses typed frame slots for the queue. Nested braces can shorten local lifetimes without changing the queue history. A branch or loop within the defining block still cannot change that history. Pointer transfers require the same lexical scope as the channel so that a queued owner cannot expire early. Each send evaluates its value once before updating the occupancy observed by later statements. Each receive reads its proven slot. Checked receive destinations are scalar names or blanks. Their evaluation cannot call user code. These restrictions allow the checker to emit ordinary Go assignments before expression ordering. The total frame is subject to the existing linker stack bound. [Channel checking](channel.go) · [Differential tests](channel_test.go)

The differential test enumerates every legal send/receive schedule of length `2*capacity+2` for capacities one through four. It checks 205 distinct schedules against ordinary Go and an independent FIFO, including wraparound, buffered values after close and closed-empty receives. A second test compares compiler acceptance with a queue model for all 162 four-operation traces of sends, receives and closes at capacities one and two. Separate tests exercise generic operations across package boundaries and two simultaneously live queues whose combined frame exceeds the main stack budget.

The private-channel benchmark creates a two-slot channel, sends three integers, receives all three and closes the channel, one million times. With one CPU and `GOMAXPROCS=1`, 25 alternating samples at `c19957e6` gave the following results. The compiler can reduce the checked local queue to scalar operations. This workload involves one goroutine and measures no communication between workers. [Benchmark source](testdata/bench/channel/main.go) · [Measurement script](testdata/bench/measure.py)

| Metric | Ordinary Go | Ownership |
| --- | ---: | ---: |
| Median process time | 177.01 ms | 2.07 ms |
| p95 process time | 312.59 ms | 5.23 ms |
| Median CPU time | 124.68 ms | 1.52 ms |
| Median exchanges per second | 5.65 million | 483.95 million |
| Median sampled peak RSS | 6,556 KiB | 20 KiB |
| Median package compilation | 10.21 ms | 10.29 ms |

### Design requirements for extending the checked subset

The following requirements describe future compiler and runtime work. Bounded loop defers use scalar snapshots in a fixed frame. They run on normal exits and during [supported recovery](recovery_test.go).

- **Ownership at control-flow joins.** Track definitely and possibly initialized storage on each incoming edge, including loop backedges and unwinding edges. Emit a conditional release only where those states differ. A borrow of a field or a slice also needs the identity and lifetime of its backing owner. Cross-package summaries would need to express moves, borrows, writes and unwinding, with matching object and linker checks. Rust's move paths and drop flags provide a model for initialization. Go's slice capacity and assignable places determine which accesses actually overlap. [Rust drop elaboration](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_transform/src/elaborate_drops.rs)
- **Containers and indirect calls.** Define typed operations for transferring and dropping pointer-containing values before admitting containers of owners. Deleting or overwriting a map entry needs a release. Moving an entry during map growth needs a transfer. An interface or closure holding an owner needs the concrete payload's drop operation. Slice growth must account for aliases that still refer to the old backing array. Test these operations with nested containers and partially initialized values. Unrestricted cycles require an additional design.
- **Goroutines and channels.** A spawned call can outlive its parent. Its arguments and captures therefore need transferable owners or borrows with a proven lifetime. A blocked send can leave a pointer to the sender's stack in a wait record. Stack relocation must update every such pointer before execution resumes. Rust tracks storage live across suspension in a coroutine frame. Go needs the corresponding lifetime information for its own stack and scheduler. The allocator supports cross-worker release. Scheduler metadata, blocked channel operations and the lifetime of a channel itself still require ownership rules. [Rust coroutine lowering](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_transform/src/coroutine/mod.rs) · [Go stack copying](../../../../runtime/stack.go)
- **Channel transfer and selection.** Distinguish evaluating a send operand from committing the send. In a select, send operands are evaluated even when their cases lose. The chosen operation must transfer ownership once, and cleanup must account for temporaries of unchosen cases. A buffered value remains receivable after close. Exercise direct handoff, buffer refill, close while blocked, select cancellation, nil channels and goroutine exit with independently counted transfers and releases. [Go channels](../../../../runtime/chan.go) · [Go select](../../../../runtime/select.go)
- **Exceptional exits.** A general implementation needs a per-frame cleanup path shared by normal return, panic unwinding and goroutine exit where their semantics agree. Save return results before running defers. Remove each registration before invoking its callee, so a second panic cannot invoke it twice. Validate recovery, a panic during argument evaluation, a panic in a deferred callee, and partial owner transfers across calls against ordinary Go. [Go unwinding](../../../../runtime/panic.go)
