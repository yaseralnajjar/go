# Ownership checks

[Ownership mode](README.md) · [Runtime](RUNTIME.md) · [Compatibility](COMPATIBILITY.md)

## Forward exits and cleanup

A forward `goto` to a label in the outer function body can leave
nested blocks and loops. The compiler represents each jump as a
labelled break from a single-entry region. Overlapping regions nest
so that an exit never jumps into the middle of a cleanup scope.
The checker joins the ownership states at each target. A move along
just one incoming path can make a later dereference invalid.

The [release trace](fixedslice_linux_amd64_test.go) exercises a branch
that skips a buffer allocation and one that leaves the buffer's scope
after acquiring it. The inner buffer is released only on the second
path. Both paths retain the outer buffer until its final use.
Backward jumps and jumps to labels inside nested blocks still require
a more general proof.

## Scalar representations

A single-return function may reinterpret a by-value `float32` and
`uint32`, or `float64` and `uint64`, using the standard library idiom
`return *(*uint64)(unsafe.Pointer(&f))`. The frontend checks the
complete expression. The IR pass verifies the original parameter,
both conversions and the load, then uses the same bit operations as
the checked math package. No pointer crosses that expression.
The [representation tests](mathbits_test.go) include unequal widths,
stored pointers and unrelated uses of `unsafe`.

## Records and arrays in channels and maps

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

## Switches and labeled exits

A [string switch](switch.go) can read a local string snapshot or use a temporary view of a byte slice. The latter requires constant cases without side effects. The [byte-view verifier](byteview.go) checks the exact source, tag and case expressions again before lowering. The loan ends before the case body starts, so that body can change the bytes.

A direct match on an unchanged string or byte slice establishes the shortest byte length among the matching literals. Neither a default case nor a case reached through fallthrough can use that fact. [Tests](byteview_test.go) include malformed UTF-8, snapshot mutation and cases of different lengths.

A [fallthrough](switch.go) runs the outgoing case's cleanup before entering the following body. Go skips the next case's test on this path. The checker considers both direct entry and fallthrough, retaining an owner only if both paths have it and preserving loans from either path. The [liveness analysis](flow.go) follows the same edges.

For [labeled exits](branch_test.go) the destination determines which scopes end. A continue to an enclosing loop drops the owners created in the current iteration and keeps the loop initializer alive. A break can also end that initializer's lifetime. The [independent check](fixedaudit.go) reconstructs the target stack and verifies live allocations at each exit. The [control flow workload](testdata/bench/jumpframe/main.go) combines a switch, a labeled break, a labeled continue and imported counters. Arbitrary jumps remain unsupported.

A [cleanup plan](stmt.go) identifies the first owner leaving a scope and whether control leaves the function. Those are separate decisions. A failed assignment can roll back every temporary on the stack and still have pending deferred arguments. Those arguments must survive until the deferred calls run. Returning an owner transfers its release obligation to the caller.

The [exit check](cleanupaudit.go) follows physical storage as well as variable names. Releasing an inner owner cannot also release a pointer held by an enclosing scope or the backing record of a saved slice. A conditional release must compare against nil without hidden work and free the expected slot with the correct size. [Generated sequences](cleanupaudit_test.go) vary the exit, the assignment of slots to owners and the emitted releases independently. [System call traces](deferowner_linux_amd64_test.go) check rollback before and after a successful replacement, with both top-level and conditional registrations.

## Returning a closure

A factory can return one function literal capturing its parameters. Bind the result directly in the outer block of a nongeneric function. The [compiler](closureresult.go) gives each binding a separate environment in the caller. A factory can also live in an imported package. Its exported body is checked again in the importing package.

```go
func counter(n int) func() int {
	return func() int { n++; return n }
}

func addTo(p *int) func(int) int {
	return func(i int) int { *p += i; return *p }
}
```

Value arguments such as the initial count are evaluated in one parallel assignment. Mutable state lives in slots borrowed by each invocation. A deferred call on a value-only environment observes that same state on exit and saves its explicit arguments when registered.

A pointer, slice or string argument must be a stable local, parameter, local address or constant string. The closure can update a pointee or slice element. Rebinding the captured header is rejected. A captured string view keeps its backing storage live until the [last use](snapshot_linux_amd64_test.go). The same rules as for explicit locals prevent moves and conflicting borrows. Calls through these environments cannot be deferred.

```go
p := new(int)
next := addTo(p)
a := next(3)
b := next(4)
*p += a + b // allowed after the last use of next
```

Go leaves the read order in expressions such as `*p + next(1)` unspecified. The [order check](closureorder.go) rejects a read that could observe either value. It conservatively treats captured pointers and slices as writable. The [tests](closureresult_test.go) also cover transfers, rebinding and aliases. Copying a returned function, taking its address, capturing it again or launching it as a goroutine remain unsupported.

After escape and ownership checks the compiler can substitute [small integer closures](closureinline.go) at a direct expression call. Each argument has to be a stable value or an address of a frame-local integer. A temporary saves the result before another call can change the environment. Keeping the updates on the expression preserves short-circuit evaluation. The optimizer also uses [verified comparisons](predicate.go) in specialized callback loops. The [closure tests](closureinline_test.go) and [predicate tests](predicate_test.go) inspect the machine code with inlining enabled and disabled.

## Passing a callback

A synchronous callback can borrow a slice and return one or more
views into it, optionally with scalar results and a trailing error.
For example, the caller can use a named function type from another
package and pass it through a helper.

```go
func next(data []byte, split bufio.SplitFunc) (int, []byte, error) {
	return split(data, true)
}
```

With `next(data, bufio.ScanLines)`, the token aliases the input. The
[checker](callback.go) specializes the helper and checks the actual
callee and each return path. A matching signature alone does not
establish the lifetime. The same proof applies when the callback
is a field of a private record. For each call, [reaching definitions](functionflow.go)
must agree on one target. Copying a function field before a new
assignment preserves the value at the copy. An unresolved function
value keeps all of its copies, including all participants in a parallel
assignment. Disjoint bindings still have their own proofs. For example,
a [context helper](contextframe_linux_amd64_test.go) can be called
through a local variable even when the same function defers a cancellation
callback. A possibly unset field,
different callees at a join, or a delayed use of the parameter
prevents specialization. See the [cross-package tests](callbackview_test.go).

A [local function](callback.go) with no captured environment can use
the same result convention as a named function. Its definition must
be stable and every use must resolve to a direct synchronous call.
The compiler keeps the evaluation order and the original result
temporaries, then checks the callee's result fields. This lets a parser
return several values and an error through a local helper. The caller
still needs permission to observe each part of the error.

A function such as [sort.Search](../../../../sort/search.go) can take a single synchronous callback. Pass a named function or a literal with stable captures. The target must be known at compile time. A local initialized once in the outer block with a named function or literal can serve as a callback across multiple calls.

```go
func lowerBound(data []int, target int) int {
	return sort.Search(len(data), func(i int) bool {
		return data[i] >= target
	})
}
```

The [specializer](callback.go) reads one private body per pair of template and callback. Every use of the formal must be a direct synchronous call or an unchanged argument to another template. The captured values become ordinary parameters on each forwarding edge. The ownership checker then sees the complete direct call graph. A transitive callee still needs its own checked summary. A callback cannot be retained, reassigned, deferred or started on another goroutine.

A [search proof](callbackindex.go) matches the integer bound with the captured header. The compiler checks the unsigned midpoint calculation, both interval updates and the final guarded probe in `sort.Find`. The predicate need not be monotone for the index to be safe. Every invocation of the private copy must measure the same capture slot. An unproved extra use prevents this optimization.

The same proof gives the returned insertion point a [closed interval](lengthresult.go) from zero through the measured length. Callers can forward that bound across packages. A slice can start at the end, but an element read still needs a guard such as `i != len(data)` on the same header. Capacity cannot replace length. No guard is inserted.

For indices counted from the end, the [extent check](extent.go) subtracts the upper bound of each nonnegative distance from the minimum known length. At least one distance must be positive. This proves that every subtraction fits and that the result lies inside the slice. [Tests](position_test.go) cover both groupings of the arithmetic, overflow, empty inputs, duplicate keys and changes to the header.

A [generic callback](callbackgeneric_test.go) can receive named scalars or small pointer-free aggregates. The compiler retains the hidden dictionary and verifies any forwarding slot against the original shape before redirecting a call. Different predicates sharing a shape have separate bodies. For `slices.MinFunc` and `slices.MaxFunc`, a [nonempty input proof](bufferparam.go) must cover every caller of the specialization. Capacity alone cannot establish that a first element exists. An unknown or empty input leaves the original panic path in place.

A [callback template](callback.go) with a single unnamed string result is eligible for specialization. The signature gives the caller no ownership rights. The compiler derives them from the specialized body. A [snapshot](stringresult.go) can transfer its allocation to the caller. A [substring](stringview.go) can borrow only the first string argument. Other parameters may include a mutable counter or borrowed slice. The call checks cover these captures, including arguments passed on to another template. An [archive test](callbackstring_test.go) changes which input can escape without changing the signature and verifies rejection at link time and after recompilation.

[Cross-package tests](callback_test.go) cover repeated calls, multiple targets, forwarding through three packages and searches over malformed UTF-8. A [reverse scan](../../../../internal/byteview/lastrune.go) inspects at most four bytes per rune and consumes one byte for an invalid suffix.

## Private package storage

For `var p = new(41)`, the compiler can store the integer in the program image when uses of the pointer only access its contents. The same rule applies to a small record or a constant array read by index. [Initialization](staticcell.go) must start with literals or these cells. [Private aliases](sharedowner.go) may refer to the whole value, fields and [array elements selected at run time](cellindex.go). The compiler checks every body before omitting unreachable functions. Comparing a pointer or allowing it to escape invalidates this proof. Whole-object replacement requires the separate [version proof](#immutable-versions).

The resulting storage still undergoes package-state checks. A constant array cannot be sliced or modified through a derived pointer. Publication requires writes to end during initialization unless a separate guard proof covers the worker accesses. [Tests](staticcell_test.go) exercise derived reads, writes, retained aliases and package boundaries.

### Immutable versions

A writer can replace a pointer while a reader retains an earlier version. For example, with a private package variable initialized by `var current = &Reading{N: 0}`, a reader can capture the pointer inside a critical section and use it after unlocking.

```go
mu.RLock()
saved := current
mu.RUnlock()
return saved.N
```

A writer using the same guard can publish a fresh immutable value.

```go
mu.Lock()
current = &Reading{N: current.N + 1}
mu.Unlock()
```

The [version analysis](sharedversion.go) connects pointer slots on every copy, including assignments on conditional paths and loop backedges. A component is eligible only if every slot starts initialized and every assignment constructs a fresh non-nil value or copies another slot in the component. A package root also needs an ordered constant initializer. The payload must have scalar leaves and fit the fixed aggregate limit. A write through any pointer, a derived address, a slice view or an untracked use rules out the entire component. Private package variables also exclude identity comparisons. A registered capture can preserve identity with the [allocation ordinals](versionidentity.go) used for atomic publication. Distinct allocations with equal contents remain distinct after a join.

Under these conditions the reader can copy the value at the original pointer load. The writer overwrites only its own slot, so the reader retains its old value without keeping a heap object live. Storage depends on the live slots and payload sizes, independently of how many times a writer publishes. This proof applies to private package variables and registered captures. The [guard audit](mutex.go) still checks access to shared storage and the [transfer audit](sharedcapture.go) checks publication and acquisition across worker joins.

[Tests](sharedversion_test.go) cover repeated replacement, branches, readers and writers, and a million publications with the allocation ledger enabled. A [graph oracle](sharedversion_internal_test.go) checks selection against transitive closure. A [separate package](testdata/bench/versions/store/store.go) exercises concrete instantiations of a generic record.


### Reusing private objects

A [pool](syncpool.go) transfers exclusive access. An earlier checkout
cannot be read, written or returned a second time after `Put`, even on a
loop backedge. Each execution of `Get` begins a new lifetime. A caller
can lend a checked-out array to a synchronous function that returns
pointer-free values. The caller retains ownership through the call.

```go
var buffers = sync.Pool{New: func() any { return new([32768]byte) }}

func handle() int {
	b := buffers.Get().(*[32768]byte)
	n := process(b[:])
	buffers.Put(b)
	return n
}
```

The compiler must see every use of a private package pool or a pool
declared at entry to main. It verifies the factory body and checks all
producers and consumers against one concrete pointer type. Supported
pointees have a positive size, scalar leaves and no embedded locks.
The factory may only construct fresh zeroed storage. With no factory,
use a comma-ok assertion and establish presence before accessing the
pointee or giving it to a pool.

[Transfer checking](syncpoolflow.go) uses the same backwards control-flow
analysis as channel sends. Presence uses the branch proof for map
lookups. An alias, address comparison, captured pointer, retained slice
or unverified callee prevents the value transfer. No operation may
observe whether the object changed addresses.

Each pool keeps one typed value under a mutex. `Put` may evict the old
value. `Get` copies the value to private storage and clears the slot in
the same critical section. An empty pool with a verified factory thus
returns fresh zeroes. A pool without a factory also stores a presence
bit. All retained bytes belong to the pool, with no allocation per
checkout and no cleanup callback or GC dependency. Copying costs time
proportional to the payload size and concurrent callers contend for
the same lock. The [lock audit](mutex.go) verifies the complete byte
range before and after optimization.

See the [TCP handler](testdata/tcpbench/pool.go) and the
[acceptance and rejection cases](syncpool_test.go).

### Concurrent map publication

For a stable `sync.Map`, [key analysis](syncmap.go) groups the operations
on each distinct pair of dynamic type and constant value. The map lives
in the entry frame or private package storage. Its keys can be integers,
booleans or strings. The compiler must see one concrete payload type per
key. Different keys may have different payloads.

```go
var registry sync.Map
p := new(int)
*p = 42
registry.Store("job", p)
done := make(chan bool)
go func() {
	value, found := registry.LoadAndDelete("job")
	done <- found && *value.(*int) == 42
}()
println(<-done)
```

[Lifetime analysis](syncmaplower.go) follows each published pointer
through branches and loop backedges. A fresh allocation starts a new
lifetime. An alias, address escape, subsequent mutation or observable
pointer identity prevents copying the pointee. Readers can inspect an
immutable projection after deletion or replacement. The compiler also
accepts small pointer-free values and strings with known static storage.

The [publication helpers](publication.go) evaluate arguments before
locking. All entries share one mutex so `Clear` is atomic across keys.
Each operation copies the payload and presence bit together. Deletion
zeros both fields. `LoadOrStore` always returns a value and reports
whether it found an existing entry. Other lookups need a guard on the
corresponding result before a type assertion. A later successful lookup
does not establish presence for an earlier result.

The current representation cannot express arbitrary dynamic keys, nil
payloads, heterogeneous values at one key, mutable pointer sharing or
`Range`. These operations remain unsupported. [Integration tests](syncmap_test.go)
exercise contention, conditional updates and diagnostics. A [separate
execution model](syncmap_internal_test.go) checks mutations across
alternative paths and repeated allocations.

### Atomic publication

A direct `sync/atomic.Pointer[T]` operation can publish an immutable scalar or small record or array with scalar leaves. The cell must be a local of the single entry frame or a private package variable in main. The first unconditional store must precede all reads and every launch that can access the cell. Store, Swap and both pointer arguments of CompareAndSwap accept a fresh non-nil value or an [immutable version](#immutable-versions) already available to the caller.

```go
var latest atomic.Pointer[Reading]
latest.Store(&Reading{N: 1})
saved := latest.Load()
previous := latest.Swap(&Reading{N: saved.N + 1})
latest.Store(saved)
println(previous.N, latest.Load().N)
```

The compiler follows assignments in both directions before it chooses a representation. Every possible source must be non-nil. A later mutation through any alias disqualifies the component, even when the destination cell has no readers. A variable may acquire a different immutable version. A worker capturing it by value needs one stable binding throughout the capture.

When workers share a replaceable binding, the [capture check](sharedcapture.go) must also prove a guard and a complete join. The atomic cell protects only its own contents. Replacing the binding and loading the cell are separate operations even when they carry the same immutable version. The parent may replace a whole record while a worker compares only its identity. Once the parent and worker refer to the same storage, the compiler checks the parent's byte ranges against all worker guards. The final audit checks both against the resulting set of guards.

[Parallel tests](mutex_linux_amd64_test.go) retain an old generation and compare successive snapshots across both a mutex and an atomic cell. They exercise both `atomic.Pointer` and `atomic.Value`. [Tests](publication_test.go) cover forwarding a version through several cells, restoring a saved value, and exchanging values while a previous reader is still live.

[Publication lowering](publication.go) gives each Load and Swap result its own vertex in the version graph. Returning the previous value from Swap requires a single critical section containing both the read and the write. The compiler evaluates the replacement before entering that section. In `a.Store(b.Swap(a.Load()))` the load, exchange and store remain three separate operations. The helper acquires its guard after the caller evaluates the argument, which can itself run under an outer lock. Each helper call stays at the original evaluation point, so a short-circuited exchange has no effect. Readers keep private copies after the lock is released. Space is bounded by payload sizes and live frames.

The generated helpers use the same [lock and unlock protocol](mutex.go) as checked mutexes. The linker restricts the two private guard operations to their respective runtime entries. This implementation can block. It makes no lock-free progress guarantee. A copied cell, an escaping receiver, a write through an alias, or a derived slice or address invalidates the proof.

When a program observes identity through equality, inequality or CompareAndSwap, [identity analysis](versionidentity.go) connects every cell and alias that can carry the same pointer. Every snapshot in that connected component carries both a payload and an integer identifying the original allocation. Other components keep their payload-only layout. Zero-sized objects and records that exceed the aggregate limit with the extra word are ineligible.

The compiler reserves disjoint intervals for fresh objects in source order. For a site inside two ranges with bounds `m` and `n`, the identity is `base + i*n + j`. The [iteration proof](launchrange.go) also handles `for i := 0; i < n; i++` when the limit is stable and bounded and the body cannot modify the key. Computing an ordinal leaves the original loop intact. The outer key travels with a worker capture. The same rule composes over more dimensions, including bounded worker launches and repeated joins. Skipped paths leave gaps. A reused stack, worker slot or address cannot reuse an ordinal. The compiler rejects an unknown bound, a modified key, an unaccounted launch path or a product that could exceed the remaining integer range. A [test oracle](versionidentity_internal_test.go) checks the arithmetic with arbitrary-precision integers and enumerates small iteration spaces.

Both arguments to CompareAndSwap are evaluated before acquiring the guard. Inside the critical section the helper compares identities and writes the entire replacement only on success. Two separately allocated equal records stay distinct. If the program publishes A, replaces it with B and restores the original A, a comparison with a saved A succeeds. The field range proof includes each possible replacement, even for a conditional exchange. An expected argument alone contributes no new stored value.

The [parallel workload](testdata/bench/publication/main.go) checks consistency of correlated fields and accounts for old and final values across exchanges. [Compiler tests](publication_test.go) also cover nested exchanges, retained aliases, concurrent readers, invalid initialization order and allocation accounting.

### Atomic snapshots

Direct `sync/atomic.Value` calls can publish scalars, small records
and arrays, stable channels, immutable pointers, constant strings and
verified error messages. The compiler infers one concrete type across
the operations on each cell, including expectations for CompareAndSwap.
Use a private package variable, a local in the single entry frame or
a field with the same [stable identity](#synchronization-fields).

```go
var current atomic.Value
first := current.CompareAndSwap(nil, Reading{N: 1})
saved := current.Load().(Reading)
current.Store(Reading{N: 2})
println(first, saved.N)
```

The [compiler](atomicvalue.go) stores a presence bit alongside the
payload. Both fit in the existing aggregate limit. A reader gets one
copy under the [same lock protocol](publication.go) as atomic pointers.
A comma-ok assertion takes both results from that copy. A saved result
keeps its original generation even across another store. CompareAndSwap
evaluates its arguments before locking, then compares the actual Go
values field by field, skipping padding and blank fields. The presence
bit distinguishes an empty cell from a published zero.

[Presence analysis](atomicvalueflow.go) follows paths on which an
empty cell can reach a read. Store, Swap and CompareAndSwap with a nil
expectation establish presence on normal completion. If that comparison
fails, the cell was already populated. A different expectation can fail
on an empty cell. A worker inherits only facts proved at launch. A
single-result assertion needs a proof for that read or saved result.
Checking a later load cannot validate an earlier snapshot.

[Tests](atomicvalue_test.go) exercise imported operations, saved reads,
conditional initialization, concurrent replacement and allocation
accounting. A [separate model](atomicvalueflow_internal_test.go) checks
branches, joins and loop exits against concrete choices. The compiler
rejects nil stores, inconsistent dynamic types, unproved assertions,
untracked aliases and payloads without a lifetime proof.

### Pointer publication and retries

A pointer stored in `atomic.Value` joins the [version graph](publication.go)
of `atomic.Pointer[T]`. After checking the assertion and dynamic type,
the compiler follows aliases through both APIs. A reader can retain a
previous generation across replacement, even if another cell publishes
it again. A write through any alias invalidates the proof. Pointer cells
require a non-nil first Store before readers start. Neither initial
absence nor typed nil pointers have this representation.

```go
var current atomic.Value
current.Store(new(0))
for {
    old := current.Load().(*int)
    if current.CompareAndSwap(old, new(*old + 1)) {
        break
    }
}
```

The number of attempts can be unbounded. A fresh replacement passed
directly to CompareAndSwap becomes observable only on success. The
[compiler](versioncommit.go) checks whether the true edge can lead back
to the exchange within the outermost loop without an iteration number.
It computes strongly connected components once for that loop. If the
edge leaves the component, only one attempt can publish a replacement
and all attempts can share an identity. Enclosing numbered iterations
and workers still have separate reservations.

This argument fails when another alias can retain a losing candidate,
when success can continue the loop, or when an enclosing loop can
repeat the exchange with the same identity. A [control-flow test](versioncommit_internal_test.go)
checks concrete outcomes through negation and short-circuit conditions.
[Execution tests](publicationvalue_test.go) cover competing writers,
cross-API identity, nested swaps and retained aliases.

### Immutable text and error snapshots

For [constant strings](atomicvaluetext.go), the compiler assigns a
number to each distinct byte sequence in a cell, including comparison
operands. Zero denotes the empty string. The presence bit distinguishes
it from an empty cell. A record can combine these numbers with scalar
fields that change at run time. The reader takes one copy under the
guard. Field reads use that same copy, resolving each number to the
original literal after unlocking.

A [verified message constructor](errormessage.go) returns a fresh
non-nil error whose Error method returns its string unchanged. The
compiler keeps the constructor identity separate from the encoded
message. Readers can inspect the message through Error. A string
assertion, mixed constructors or a comparison of error identities
cannot use this representation. Two errors with the same message
may still be distinct. A dynamically allocated string also needs a
proof that its bytes survive the last reader.

[Cancellation tests](atomicvaluetext_test.go) combine a deadline
callback, a published signal channel, an immutable configuration,
a status record and a cancellation error. The callback publishes the
new state before closing the signal. Each waiting worker must read the
new state while the controller retains its original configuration.

### Published channels

A [channel snapshot](atomicvaluechannel.go) names one of the channels
created once in the entry frame. The compiler assigns each creation a
distinct number within the cell. Store, Swap and both arguments of
CompareAndSwap share that numbering. The dynamic type includes the
direction of the channel. No pointer into another frame enters the cell.

A reader must have access to all possible channels before it loads the
cell. For workers, this must hold at launch. The compiler loads the
number once, even for a cell with only one channel. It dispatches on
the saved number and checks each possible send, receive or close on
the original channel. A later publication cannot redirect a blocked
receiver or a saved snapshot.

For a select over signal channels, dispatch chooses the wait set. The
winning case index directs execution to the original case body. This
keeps the body and its ownership transfers in one place. The compiler
rejects a rewrite that would move the load ahead of an earlier effectful
operand. [Tests](atomicvaluechannel_test.go) cover replacement during a
broadcast, channel direction, late creation and conflicting operations.

A fresh channel on each call, typed nil channels and dynamically
allocated error payloads still need lifetime proofs for `context`.
The calling and reclamation contract remains v200.

### Invariants across versions

A reader may keep a snapshot across many replacements. A comparison can rule out a control-flow edge only if it holds for every value the reader could have selected. The [range analysis](versionrange.go) follows assignments from a destination back to its possible sources. In `y := x`, a later replacement of `y` cannot change the value of `x`. Comparing pointers requires a common representation but adds no value flow. Different loads can observe different generations, even in the same condition.

For each atomic cell, the analysis groups writes by top-level statement in the entry frame. A worker write belongs to the statement that launches its outermost ancestor. An entry-frame read considers the history through its own statement, including all writes in the same loop. A worker read considers the entire history because it may run after subsequent launches or parent writes. The single-entry and no-jump checks prevent a later top-level statement from running before an earlier one. Histories share prefixes, so each possible write contributes one entry. A [separate model](sharedversion_internal_test.go) enumerates the eligible writes for each read without using the prefix representation.

For example, suppose the first configuration sets `Window` to 4096. The following writer carries the window forward while changing the request count.

```go
old := config.Load()
config.Store(&Config{Count: old.Count + 1, Window: old.Window})
```

If every writer preserves the window or sets it to a value in range, the reader can prove a bound on `Window` independently of any uncertainty about `Count`. A field can also come from another cell, a retained alias or a constant array index. The compiler follows these copies back to their sources. Revisiting a field closes a cycle. It cannot supply a bound on its own. Omitted fields contribute zero, including gaps in keyed arrays. A dynamic projection, an unknown signed input or an operation that might wrap can prevent a proof.

The analysis uses [integer intervals](indexspan.go) and the [reassignment checks](indexname.go) for induction variables and local values. It keeps the original condition, including synchronization, argument evaluation and short-circuit order. Only an impossible arm is removed. Reachable failures still need the ordinary cleanup and recovery checks.

[Execution tests](versionrange_test.go) exercise guarded replacements, nested record copies, exchanges between cells and invalid bounds. The [independent checks](sharedversion_internal_test.go) enumerate concrete comparisons and use transitive closure to verify the range of each reader in generated copy graphs.

## Package string tables

A [string table](texttable.go) is a package array or slice of strings with a zero value or constant literal initializer. Its elements refer to program-lifetime storage. Code in the defining package, its importers and workers can read individual strings or range over them. A fresh iteration variable holds a copy of the string header. Indexing a slice requires a proof from the actual header. In particular, the initializer's element count cannot justify an access before initialization.

A direct call can borrow a string slice for the duration of the call. The checker preserves the call for a [second check](atomic.go) before walk. Every occurrence of the table must correspond to a parameter with a verified read-only effect. The checker rejects deferred calls, mutable aliases, addresses, writes and replacement of the table, including in a user-written init function. [Source tests](texttable_test.go) cover package boundaries, startup and worker reads. The [audit tests](texttable_internal_test.go) alter the initializer, uses and parameter summaries.

A fresh local can borrow the header of a package `[]string` or a bounded view of that slice. A range or an immediate read-only call can consume the view directly. A loan of a loan still refers to the original table. Its own length and capacity can be smaller. The compiler traces each declaration chain once per pass and rebuilds the map of origins after inlining. The [fuzz test](texttable_internal_test.go) compares these paths with forward propagation from the global, including cycles and shared tails.

The distinction between a local header and the lifetime of its elements follows the reasoning behind [immutable reborrows in rustc](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_borrowck/src/type_check/mod.rs#L2380-L2430). A header can go out of scope before the last read of a string. This proof depends on the package table remaining immutable until process teardown.

A static lookup has no cleanup entry. In the [catalog workload](testdata/bench/catalog/main.go), concatenation creates a separate string owner. The [allocation test](ledger_linux_amd64_test.go) checks the bytes and retirement of every key.

## Constant map lookups and scan bounds

For a [private map literal](constantmap.go), check the complete use set
before removing its storage. Every key and value must be a typed constant.
An initializer that can call back into the package before the declaration
prevents the transformation. A write, alias, address, iteration or unknown
operand also rules it out. The compiler walks hidden operands as well.

Generate balanced searches in declaration order for the result forms
actually used. Evaluating the key as an argument preserves effects even
on misses and in empty maps. A missing key produces the element zero and
a false presence bit. An entry containing zero produces a true bit.
Only a length read can become a constant without evaluating a key.

A [divisor proof](divisor.go) can use a success bit when every successful
return in the concrete callee supplies a nonzero integer constant.
The caller must bind both results of that call together. Neither may
change or be captured. Every incoming path to the division must pass
the true edge of that binding without crossing its definition again.
A conversion that loses bits invalidates the conclusion.

A [unit scan](reaching.go) can establish an inclusive endpoint for
a local slice or a returned length. Check the initial count even on
a zero-trip path. The post must be unique and dominated by the strict
length test. Neither the index nor the header can change on the way to
that post, including through a continue. Incrementing below the length
cannot wrap. A count equal to the length permits slicing but does not
justify a subscript. [Regression tests](constantmap_test.go) cover both
results, changed bounds and crossed definitions.

A [worker parsing a sequence](drainloop.go) can skip an optional
prefix if another step consumes input on every path back to the loop
condition. First prove that every update leaves at most the old length.
For a bounded suffix the lower index is nonnegative, so a separate
nonzero guard proves a strict decrease. Trace back through any cuts
that could leave the length unchanged, including on continue edges.
A loop with a path that can repeatedly consume zero still fails.
The [forward model](drainloop_internal_test.go) checks this backward
analysis against independently enumerated paths.

## Read-only tables of records

A private pointer-free record with a constant initializer can be
borrowed directly by address. Passing it to a helper preserves identity,
including when another record has identical contents. Write effects
propagate through callers and disqualify the borrow.

For a projection such as `rows[i].value`, a private helper can use
a bound established at every direct call. The [caller analysis](privateindex.go)
checks the actual arguments again after lowering. A reassigned index,
an unknown caller or a possible negative value converted to unsigned
can invalidate the proof. Returning a pointer to a row still requires
a local bounds proof.


A [record table](rowtable.go) can be a package array or slice of small structs containing strings and scalars. The initializer must use static values. The checker proves each index against the array bound, an observed slice length or a [verified static length](frozen.go). A field read can outlive the lookup because the table and all its strings have program lifetime.

The defining package can rely on the length of a read-only slice literal only when its variable initialization is static. The [table analysis](frozen.go) records headers in initialization order. It stops at the first unproven initializer because a call could observe a later header before its assignment. Earlier immutable tables keep their lengths. The checker still rejects writes and escaping aliases in later initializers. A literal with keyed elements uses its Go length, including holes. Importers must still prove bounds from the header they observe. This rule also applies to string tables. Fixed arrays carry their lengths in their types. Taking a checked element address marks the local array as address-taken, so the compiler checks each use and rejects any other escape.

A named row may also contain a function field. The [initializer check](initpure.go) accepts local package functions and function literals with no captures or additional initialization. Creating these function values does not invoke the body. A closed build may omit an unused initializer only if the rest of the expression is also inert. Any retained initializer keeps the functions reachable for checking.

A read-only table can expose its string and scalar fields without exposing a callback. The checker rejects calls, copies, writes and addresses of function fields. These restrictions also apply to the range variable. The [settings test](testdata/settings/main.go) reads the current and removed settings from `internal/godebugs` without invoking a predicate. The ordinary runtime also imports that package, so its use of the removed settings must participate in dependency selection.

In `for _, row := range rows`, the iteration variable is a fresh copy. Changing a scalar or assigning static text to a field of that copy preserves the table. The checker rejects writes to the table itself, aliases of the slice, untracked element addresses and captures of the copy. It checks uses in the defining package and importers, then repeats the check before walk. [Source tests](rowtable_test.go) cover worker reads and attempted writes. [IR tests](rowtable_internal_test.go) check the identity of the table, selected field and range binding.

A [lookup](rowlookup.go) can return `&rows[i]` or `nil`. Every non-nil return must address a checked table at a proven index. The function takes scalar or string arguments and has one unnamed pointer result. A caller can read the fields only after testing the result.

```go
row := catalog.Lookup(key)
if row == nil || !row.Active {
    return ""
}
return row.Name
```

The [guard check](frozenlookup.go) records the call, target and binding or direct comparison. It verifies their identities after ownership lowering. A caller that needs only a presence test can use `catalog.Lookup(key) != nil` directly.

For each field read, the [presence check](presence.go) walks the [control-flow graph](flow.go) backwards. Every path to the definition or function entry must cross a non-nil edge for that binding. Short-circuit operators, early returns, loop backedges and joins use the same rule. A new lookup in the next iteration needs a new proof. The checker repeats the analysis before walk. A [forward reachability test](rowlookup_internal_test.go) checks the backwards proof on every three-point graph in its model.

No caller can write through the pointer, capture it, give it to a mutating method or free it. A borrowed string key need only survive the call. Returning a string from the selected row is safe because its storage belongs to the table.

[Summary version 144](summary.go) assigns a separate result kind to these borrows and moves the first parameter ordinal from 25 to 26. Rebuild the compiler, driver, linker and checked archives together. The [archive test](rowlookup_test.go) changes a private constructor to a table lookup without changing its Go type. The linker rejects the stale caller and the compiler rejects the invalid write on rebuild.

## Returning an element of a slice

```go
func Find(key int, rows []Row) *Row {
    for i := range rows {
        p := &rows[i]
        if p.Key == key {
            return p
        }
    }
    return nil
}
```

The [result proof](elementlookup.go) ties each non-nil return to an element
of the same incoming slice. The function can return the address directly
or through an immutable local. It must preserve the parameter's header.
Currently the signature identifies a unique slice of pointer-free elements
and any remaining parameters are scalars. A mixture of fresh and borrowed
results would give the caller incompatible cleanup obligations.

A caller can use `if p := Find(k, rows); p != nil { p.Value++ }` with an
exclusive loan. The caller cannot tell which index was selected, so the
loan covers every element until the last use of `p`. A guard also has to
dominate calls that read through `p`. The [allocation audit](frameview.go)
reconstructs the source from the lowered call and follows the backing
storage through branches, growth, transfers and releases. Only the owner
releases storage. The [ledger test](elementlookup_linux_amd64_test.go)
checks that the release sees a write through the returned pointer even
when the call was the last direct use of the slice.

A helper may serve both caller-owned and static tables. A static argument
keeps its read-only restriction through the helper and its result. The
[Unicode test](frozenlookup_test.go) exercises both origins using the
standard library's special casing and simple folding operations.

[Summary version 189](summary.go) reserves result kind 29 and starts
parameter ordinals at 30. Rebuild checked archives, the driver, compiler
and linker together. A returned element keeps its input borrowed beyond
the call, so it cannot carry the ordinary non-retaining read effect.

## Returning a borrow of a field

```go
type stats struct {
    total int
    bins  [2]int
}

func last(s *stats) *int {
    return &s.bins[1]
}

func update(s *stats) int {
    dst := last(s)
    s.total++
    *dst += 2
    return *dst
}
```

The [checker](fieldresult.go) follows direct returns in functions with one pointer parameter and one unnamed pointer result. A function can take a fixed address, forward the result of a checked getter on its parameter or select another fixed subobject of that result. The source can be a pointer-free record of at most 128 bytes or a fixed array of supported elements. The result must name a scalar or a small pointer-free aggregate. Indices in the returned address must be constants.

For example, `return &rows(p)[1].B` can borrow a field through a function that returns a pointer to an array inside `p`. The compiler validates the index and field within that array before adding the offset of the array itself. It checks both locations against the caller's layout, including across generic instantiations. Only the final interval is borrowed. A write to a disjoint sibling can proceed. A write to the enclosing row still conflicts. A cycle, an unproven result, a different argument or a dynamic index cannot establish this origin. The [graph tests](fieldresult_internal_test.go) check the two offsets independently and the [release tests](fieldresult_linux_amd64_test.go) follow a deferred reader across replacement and panic.

```go
type Row[T any] struct {
    Tag byte
    Left, Right T
}

func right[T any](r *Row[T]) *T { return &r.Right }

func Last(r *Row[int]) *int { return right(r) }
```

A generic declaration alone proves no offset. Each package checks the instantiated body, including the generated adapter and hidden dictionary arguments. The offset must name a field of the result type in the caller's layout. In this example on amd64, `Right` starts at byte 16 for `Row[int]` and byte 2 for `Row[byte]`. A concrete function like `Last` can export its checked offset. An importer cannot supply a proof for a shared generic body. Pointer-bearing rows, dynamic indices, arbitrary bodies and cycles without a known source are outside this rule.

Direct getters can also be nested. In `col(row(cells(p)))`, each call must return a fixed part of its input. The compiler checks each offset against the corresponding input type before combining the offsets. A valid final address alone would be insufficient. For example, an offset beyond the end of one row could select a real cell of the next row.

A getter may also name the intermediate pointers with short declarations. For example, it can write `a := cells(p)`, then `r := row(a)`, then `return col(r)`. Each statement must use only the preceding pointer and may copy it, take a fixed address or apply checked getters. A reassignment, an unrelated computation or a conditional return breaks the proof. The compiler checks the chain again after lowering.

Only the final cell is borrowed. A disjoint cell in the same row remains available. Replacing the whole row with the loan still live conflicts. If a defer retains the cell, the original allocation must survive through that call even if the variable is reassigned. The [cross-package tests](fieldresult_test.go) exercise generic getters and the [archive tests](importrelay_test.go) change an inner getter without changing its signature.

A short declaration can name an intermediate pointer. For example, `r := row(cells(p))` followed by `q := col(r)` keeps the source of `r` live through the last use of `q`. The [borrow checker](reborrow.go) tracks the selected interval through every copy. The forward check recomputes the field location from the active binding. The intermediate borrow must identify a fixed part of a live pointer. A variable range, stack-slot borrow or retained function argument needs a separate lifetime proof.

Reassigning a variable can be safe when the old allocation has already moved to another owner. In `a := p; q := field(a); p = new(Row)`, the copy can move ownership to `a` if the old value of `p` is no longer used. The [release test](fieldresult_linux_amd64_test.go) reads both allocations before either is released. If an intervening use of `p` requires the copy to borrow, replacing `p` while `q` is live conflicts.

Two direct getters can supply separate arguments of the same call. Forming an address only borrows its field. The usual overlap and write checks apply to the resulting arguments. A sibling computation that could access the root while arguments are being evaluated still requires a separate proof.

A [two-package example](fieldresult_test.go) splits a local generic box into two owning fields. Each field owns a block. Borrowing a block element keeps that block live. Its last use can precede a move, replacement or channel send of the block. This relies on splitting the box into local variables. It does not describe an arbitrary graph of heap objects.

A call needs a live, named owner or pointer parameter. Its result is a borrow even when the selected field starts at offset zero. In the example, replacing `s.total++` with `s.bins[1]++` conflicts with the later write through `dst`. Separate [tests](fieldresult_test.go) exercise reads and writes in other packages, selections across branches, assignments through local struct and array slots, and invalid transfers into channels. A synchronous read through the projected pointer can preserve a read-only parameter summary. Writes through it also count as writes through the input.

The compiler propagates offsets back from projections and checked imports. It repeats this analysis after lowering without using earlier local proofs. A [graph fuzzer](fieldresult_internal_test.go) follows each return chain independently, including cycles and invalid imports. A [summary](summary.go) records the checked byte offset. The importer walks the source type to verify the offset and the exact result type. Padding and the interior of a scalar are invalid. The [summary fuzzer](fieldresult_internal_test.go) checks these cases against a 24-byte record with explicit alignment gaps. Changing which field is returned invalidates callers even if the signature stays the same. An [archive test](importrelay_test.go) checks the link failure and the conflict reported on recompilation.

## Borrowing nested fields and array elements

```go
type counter struct {
    value, step int
}

func (c *counter) advance(delta *int) {
    c.value += *delta
}

func update(second bool) int {
    var row struct {
        hits int
        cells [2]counter
    }
    for i := range row.cells {
        p := &row.cells[i]
        p.step = i + 1
    }
    row.cells[1].advance(&row.cells[1].step)
    dst := &row.cells[0]
    if second {
        dst = &row.cells[1]
    }
    row.hits++
    return dst.value + row.hits
}
```

The [method summary](receiver.go) names fields relative to the receiver. The checker places those fields at the start of the selected element. Here the method writes only `value`, so the caller can lend `step` separately. Passing `&row.cells[1].value` instead would give two arguments overlapping access to a writable field. Passing the receiver to another function in the method body can require borrowing the entire receiver.

The [local analysis](localborrow.go) accepts fixed projections of pointer-free locals with scalar leaves and at most 128 bytes. One array index can be a local integer or parameter if the checker proves the bounds at the binding. Fixed selectors can follow that index. Liveness still covers the containing array. This permits an independent access to `row.hits`. Two different variable names for indices do not prove different elements. A method on an uncertain element cannot use a field mask to narrow the interval.

The [selection check](joinloan.go) includes earlier and later pointers to the same stack storage. Each new binding must be valid on the path that reaches it. A conflicting write to either possible target before the final use of `dst` fails the check. A borrow cannot keep a variable declared inside a branch alive outside that branch. The [escape audit](localborrow.go) checks the source slot, interval, variable index, element size and field offset again.

For heap borrows the containing allocation still has a single owner. [Release traces](projected_linux_amd64_test.go) follow an 8,248-byte object through replacement, recovered panic, a loop and worker cancellation. The [receiver fuzzer](projected_internal_test.go) checks offsets against a byte map including padding. The treatment of distinct fields follows the [rustc place conflict analysis](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_borrowck/src/places_conflict.rs#L333-L350). Go uses the target layout and the existing call summaries.

## Local borrows and slice views

A direct checked [method](method.go) can borrow a local pointer or a saved view in any argument position. The overlap check includes the receiver. Two mutable arguments must have disjoint storage. A borrow cannot escape the call in its result, a goroutine or a deferred call. This includes [named slice and string receivers](namedreceiver_test.go). Calling a method copies the header and borrows the bytes. Passing a converted string to another call checks whether that call could retain the original storage. A [method summary](methodsummary.go) records when a slice receiver with scalar arguments and results only needs its elements and length. The permission to modify those elements remains separate. The [method tests](method_test.go) cover a view of the original stack array across growth and reject a view of replaceable storage across a later append.

A [selected slice](joinloan.go) can borrow different backing arrays or windows on different paths. A slice declared without an initializer has a nil header until its first binding. It can be queried and passed to a function that accepts an empty input. A conflicting access invalidates a borrow. It cannot restore this initial state. The [second check](joinloanaudit.go) traces the possible sources back from each use. The same lifetime check applies to pointers and slices. A binding can change after its last use, including a use through a copy or a completed range. A value range reads the original backing array on every iteration, so its source must stay bound through the loop.

The [bounds check](extent.go) treats each assignment as a new header. Guards on the old header expire at that assignment and at loops that can reach their next iteration with a different header. Only lower bounds common to all stable sources survive. At an index or slice expression, the forward analysis also records a source when every incoming path selects the same unchanged header. The checker can use that source's length and capacity at this occurrence alone. The backward audit rejects the proof if another binding can reach the expression after lowering.

A window borrows its entire source for conflict checking. This conservative choice keeps the release attached to the original owner even when the header moves past the first element. A [fixed allocation frame](frameview.go) retains the checked assignments and their original endpoints. After escape analysis the compiler rediscovers the sources from the acquisitions, compares them with those assignments and repeats the backward check. A missing store cannot turn an established loan into a nil slice. [Mutation tests](joinloanaudit_test.go) change the source, the capacity and the set of stores independently.

A saved length remains an ordinary integer. An index into the new slice needs a proof for that slice.

```go
func incrementFirst(a, b []int) {
    s := a
    if len(s) > 0 {
        s[0]++
    }
    s = b
    if len(s) > 0 {
        s[0]++
    }
}
```

A direct copy of a selected pointer or slice borrows the selected binding. For example, both possible owners must survive the write through `r` below.

```go
func increment(a, b *int, right bool) {
    p := a
    if right {
        p = b
    }
    q := p
    r := q
    *r++
}
```

The [copy tree](loancopy.go) gives each binding a contiguous interval containing its descendants. A use through `r` keeps both `p` and `q` live on the paths reaching that use. Each edge also checks for a conflicting access through its immediate source. Writing through `q` before the increment would conflict. After the last use of `r`, the program can write through `q` again.

The [backward audit](joinloanaudit.go) rebuilds the copy edges from the lowered assignments. It checks for missing bindings and traces every use back to a live origin. The [tests](joinloan_test.go) include write effects through imported functions and reads through generics. Each derived copy needs a single definition. The original selector can still have different definitions on different paths.

A saved view such as `r := q[1:4:4]` borrows the whole parent conservatively. When every possible source has an unchanged header, the selector inherits the smallest guaranteed length and the smallest guaranteed capacity. Those two bounds can come from different sources. A view gets its own bounds relative to its starting offset. Reading `len(q)` or `cap(q)` requires a live header and accesses no element. The audit checks the saved endpoints and the source headers after lowering.

Several local borrowers can take turns using the same scalar slot or slice. A new binding requires exclusive access to its source. If an earlier borrower can still access that source, the checker rejects the overlap. A name that might hide a later access invalidates the proof for every connected borrower. The [tests](joinloan_test.go) include paths that reuse one buffer, change buffers or exit before the next binding.

For a [fixed allocation frame](frameview.go), every selected slice must have a certified acquisition and a stable header. The [last-use pass](stmt.go) keeps each possible origin live through the final statement that can use the selector. The [audit](fixedaudit.go) reconstructs the bindings after escape analysis, repeats the backward check with conservative call effects and rejects a selection after any of its backing arrays has been released. The [allocation ledger](ledger_linux_amd64_test.go) verifies the order, sizes and contents of the two allocations in the [repeated selection workload](testdata/bench/retarget/main.go).

A [local pointer](locallife.go) returned by a fresh allocation can use the same last-use schedule. The compiler must establish that the original binding keeps responsibility for the allocation. A pointer copy only qualifies when loan inference traces it to the same root. A move, a replacement, an address retained by another binding or a deferred use can extend the lifetime and uses the existing transfer or scope cleanup rules.

A local map created by `make` can follow the same schedule, including a map with copied string keys or owned pointer values. The [planner](locallife.go) accounts for delayed presence tests and entry loans. A deferred call, a capture or a publication can keep the table live. Maps that retain pointer identities still use their [key lifetime check](mapkeyaudit.go) and scope cleanup. A boolean table with scalar values needs no heap release.

A source `clear(m)` permits later use. Only a compiler-generated clear discharges the table's obligation. The verifier distinguishes these instructions by identity. The initial schedule retires each owner in its declaring statement list. A worker can retire a map before blocking if no continuation needs it. Otherwise cancellation must discharge the obligation. [Worker tests](pointermap_linux_amd64_test.go) check both cases with live mappings for the owned entries.

A final pointer copy can still be a borrow. When the source is an immutable local factory binding outside a fixed frame, [loan inference](reborrow.go) checks all uses of the copy and its descendants. Returning or sending the copy can require a transfer. Reading or writing the pointee through the copy can leave the original binding responsible for cleanup.

The [branch placement pass](branchdrop.go) runs after the original frame and exit checks. For a private pointer or map scheduled for release immediately after an `if`, it finds the last complete statement in each arm that can access the owner or a recorded alias. An arm that never uses the owner can release it on entry. Existing cleanup on terminal paths stays in place. A loop, a nested statement or a jump to a different cleanup remains indivisible. The pass preserves release order at tied positions. It checks the new control flow against the original acquisition and permits a release inside a branch only for the recorded `if` in the declaring scope.

The [branch tests](branchdrop_linux_amd64_test.go) use an allocator trace to check peak live storage, overlapping tables on successive iterations, panic and early return. In the single-owner example the next call allocates another table. The two allocations no longer overlap in either arm.

The [control-flow audit](dropaudit_test.go) runs after the compiler inserts panic and scheduler exits. Every path to a direct or borrowed access must have an outstanding obligation for that root. A release must match the pointer and size, and no loan can release its source. In the [32-stage pointer chain](ledger_linux_amd64_test.go) the next allocation reads the previous one through a loan. Both must be live at that point. Only the new page needs to survive to the next stage.

A [zero extension](sizeguard.go) such as `s = append(s, make([]int, n)...)` reuses the destination's allocation record. The compiler evaluates the count once and must prove the size or emit a checked failure edge before changing the header. Go's [slice extension lowering](../walk/assign.go) clears the entire newly visible region, including previously truncated elements. Growth uses the ownership allocator in both optimized and debug builds. A [retained view](ledger_linux_amd64_test.go) keeps its original array live without requiring a separate temporary array of zeros.

A [saved length](savedlength.go) can restore a prefix after growth. Given `n := len(s)`, the checker proves `s = s[:n]` safe by walking every predecessor back to that definition. An append to the same header preserves the lower bound even if the address changes. An earlier restoration of the same prefix preserves it too. A different header, a mutable count or an intervening truncation invalidates the proof. This uses the same [control-flow check](countwindow.go) as counts returned from a read. The compiler repeats the proof after lowering, including paths through loop posts and unwind edges.

For a private local slice, `s = append(s, make([]T, n)...)[:len(s)]` combines these operations. The compiler stages the size expression, saves the length, extends the owner and restores its length. Zero-length extensions preserve a nil slice. A failed size check unwinds before the new header is stored.

An [integer result](lengthresult.go) can have the upper bound `len(p)` for the original slice or string argument. A search can save that length on entry and subtract the length of a remaining suffix. The difference of two lengths fits in an `int`. All returns must agree on the source parameter or return a nonpositive constant. A checked call can forward the bound through a byte slice to string conversion because it preserves the byte count.

### Comparing addresses without retaining pointers

Two element addresses can be compared directly. For an ordering test,
both operands can have the form `uintptr(unsafe.Pointer(&s[i]))`.
The [source check](../noder/ownershipaddress.go) resolves the actual
predeclared conversion and every unsafe reference, including references
in generic bodies. A named struct field may describe an opaque
`unsafe.Pointer`. This does not authorize pointer aliases, integer
arithmetic on addresses, storage of an address word or a conversion back
to a pointer.

The [IR check](address.go) requires two live slice headers and checks
each indexed location as a read. Neither index can call a function
or suspend the caller. The comparison ends both temporary loans. It gives
the compiler no permission to mutate overlapping storage.

The [order analysis](orderflow.go) keeps constant allocation lengths in
the same relation as the mutable indices. This preserves the order of
nested intervals across loop backedges even when a literal is larger
than the maximum tracked difference. The remaining distance to MaxInt
must accommodate a positive step. A replacement header loses its old
bounds. Immutable columns do not count as loop progress.

### Byte matches and guarded positions

A [search summary](matchbyte.go) can establish both `i < len(s)`
and `s[i] == c` when `i >= 0`. The second fact needs an immutable
string, a stable byte argument and evidence on every successful
return. A function that advances through suffixes can return the
difference between the original and remaining lengths when the first
byte matches. A wrapper can forward the same argument pair. A length
bound alone never implies equality with the requested byte.

The [caller](searchwindow.go) keeps the sign and upper bound separate.
A nonnegative hit proves the input is nonempty. If the first byte is
different from the requested byte, the hit must be past offset zero.
A switch or comparison excluding `i+1 == len(s)` then leaves room
for the next byte. A join keeps only facts shared by all predecessors.
A new header discards the positions of the previous one, even when a
loop executes the same declaration again. The [tests](searchwindow_internal_test.go)
compare joined facts with concrete byte searches.

### Using a search result as a cut

The archive identifies both the source parameter and the result
component. A strict upper bound permits adding one without overflowing
an int. For a search that can miss, the [return analysis](lengthresult.go)
also checks that every result is at least -1. Together those two facts
prove that the following slices are valid even if the separator is absent.

```go
i := lastSeparator(s)
return s[:i+1], s[i+1:]
```

A result of -1 permits a cut at zero. Reading `s[i]` still needs a
nonnegative index. A worker using the suffix as a loop counter must
also exclude that zero step. The [loop proof](drainloop.go) asks for
the stronger condition independently of the slice bounds proof.
A different negative sentinel or a return equal to the input length
cannot justify this cut.

For a reverse scan, `len(s)-1-i` is an index when `i` is an index into
the same stable input. The [caller](readcount.go) follows the reaching
definitions of the index and the header. A guard such as `len(s) > 0`
also suffices for `s[len(s)-1]` on the current iteration. Replacing
the header forces a new length proof. A decrement needs a nonnegative
operand even when a later guard will check its result, since decrementing
the minimum int would wrap. [Tests](searchendpoint_test.go) exercise
changed inputs, negative indices, stale archives and returned views.

The checked archive version is 206. The length record uses `GoL2` and
four low bits for the nonnegative, strict, progress and one-past facts.
Only a strict result that may be negative uses the last bit. The reader
rejects inconsistent combinations. The [linker test](linkheader_test.go)
also checks that an archive from version 205 cannot enter a new binary.

A [count summary](countwindow.go) relates a returned byte count to
the parameter length **at entry**. A callee can shorten its copy of
the slice header. The [control-flow proof](readprogress.go) checks
every definition, including loop backedges. A suffix fits by construction.
A constant upper index requires a sufficient length on every incoming
path. A length guard on an earlier header suffices by induction since
that header also had to fit the entry length. Capacity alone proves
nothing about the entry length. This invariant cannot prove a subscript
is safe on the current, possibly shorter header.

Direct deferred calls cannot change unnamed results. A recovered
exit with zero results satisfies the count bound. Closures and deferred
calls with named results require a separate proof. The [regressions](countwindow_linux_amd64_test.go)
exercise imported summaries, empty inputs, header replacement and guards
on a different input.

A caller may replace a read count on one branch and use the resulting prefix after the branches join. The [reaching definition check](readcount.go) follows both values through local copies. It reads the incoming values of parallel assignments. A successful error test establishes a nonnegative count only at the call that assigned both reaching values. Overwriting the original error leaves a saved copy intact. Overwriting that copy with nil proves nothing about the count. A replacement constant needs a separate length proof on its own path. For example, assigning `n = 3` before slicing `p[:n]` requires at least three elements. Indexing `p[n]` requires four. A preceding length guard or the allocation itself can establish that minimum. A shortened or replaced header needs a new proof. [Tests](countwindow_linux_amd64_test.go) cover copied counts, successive reads, unrelated errors and guards on the wrong branch.

A comparison can follow a copy. For example, after `saved := n`, testing `n >= 0` can establish the lower bound of `saved`. The [solver](reaching.go) follows both values backwards. A count comparison applies only when the two paths meet at the same binding at the same program point. A write to either name can separate the paths. A successful status check must still lead to the same producer as the count. Neither proof transfers an upper bound to a different buffer.

When several checks apply, the solver records alternative dependencies on that edge. Each query tracks one checked value, so successive guards can reuse queries without enumerating subsets. The [independent model](countstatus_internal_test.go) explores three integer slots and three status slots across reads, copies, swaps and overwrites through arbitrary iterations of a two-arm loop.

The same proof starts at a subscript or slice even when no call produced the count. Each path can supply its own constant and its own minimum length, including the backing length of a slice literal. The compiler keeps the runtime count at a join. For `p[1:i+1]`, proving `i < len(p)` only leaves room for the addition if the index type can represent the result. A narrower sum still needs a check. The [state model](indexflow_internal_test.go) enumerates reachable count and length pairs across repeated choices of either loop arm. [Execution tests](indexflow_test.go) check that failing paths still reach recovery.

A [checked count](countwindow.go) can also supply the length or capacity of a new slice. The source allocation bounds the count in bytes even when the original header has changed. Require a nonzero source element width at least as large as the destination width. On every incoming path the count must be nonnegative, established directly or by checking the matching success result. A declaration like `make([]byte, 1, n)` still needs separate evidence for the lower bound of one.

The [streaming HTML escaper](testdata/htmlescape/main.go) uses the successful read count for both `Builder.Grow(n)` and `buf[:n]`. The former depends on the count alone. The latter also needs the current input length. The [integration test](countwindow_linux_amd64_test.go) compares the output with `html.EscapeString`, including malformed UTF-8 and text split across reads.

A local slice can release its storage after the last read or write through the original header, a derived view or an element loan. This includes fixed and variable sizes and clones. A loop or branch counts as one statement on its normal exit. A [return inside that statement](fixedslice_linux_amd64_test.go) still releases everything live on that path. A header saved by a defer or preserved across growth can keep an older generation alive through frame cleanup.

In a Linux/amd64 trace, an input buffer followed by 31 successive clones of 1 MiB each used at most two simultaneous payload mappings. The same program on 08648959 held all 32 until exit. Both builds released every mapping. The executable grew from 74,646 to 80,982 bytes. These measurements exclude the separate main stack from the mapped payload total. The [allocation ledger](ledger_linux_amd64_test.go) repeats the chain through explicit views and checks the peak, generation order and contents in optimized and debug builds.

For fixed-rate output, `len(src) <= len(dst)/2` can establish the precondition of `hex.Encode(dst, src)`. An equivalent multiplication guard also works when the compiler can exclude overflow. The [length check](extent.go) relies on unchanged slice headers. It rejects a stale comparison after either header changes.

The [index pass](indexname.go) uses Go's reassignment analysis to resolve immutable integer locals to their original constant values. This includes copies and parallel short declarations. A known offset can distinguish two nested array elements or pointer slice entries. Each access still needs a separate bounds proof. Taking the address of the index or reassigning it prevents constant substitution. A [separate bounds proof](#reassigning-an-array-index) can still justify an access through a reassigned local.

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

A copy such as `q := p` can borrow a pointer to a scalar array. For example, `q[0]++` needs exclusive access until its last use. A later read of `p` can then proceed, including on the next loop iteration. [Worker tests](handoff_test.go) distinguish that case from sending `q`, which transfers ownership. A [compiler-generated retirement](flow.go) conflicts with a surviving borrow but cannot make an otherwise dead source live. This matters when one field moves before replacement of its parent.

[Lifetime inference](reborrow.go) runs on the typed body before lowering. A [backward traversal](flow.go) from each use stops at the binding. Scalar reads and [verified read-only arguments](sharedread.go) can share a live borrow. Distinct fields and [bounded array indices](#borrowing-from-disjoint-array-ranges) can have disjoint intervals. A transfer to a channel consumes the owner. A closure or defer can keep a reference beyond its last visible use and needs its own proof.

### Repeating a decision about a borrow

The same condition can select a borrower and later identify the owner that remains available. For example, a worker can use two buffers for different counters, then update both in a loop.

```go
func count(p []byte, wide bool) (int, int) {
    a := make([]int, 4)
    b := make([]int, 4)
    var width, frequency []int
    if wide {
        width = a
    } else {
        width = b
    }
    if wide {
        frequency = b
    } else {
        frequency = a
    }
    for _, v := range p {
        k := int(v & 3)
        frequency[k]++
        width[k] += k + 1
    }
    return frequency[1], width[1]
}
```

The [control-flow check](flowguard.go) records repeated boolean tests and integer comparisons with a literal that fits in an int64. It recognizes opposite tests such as `n < 2` and `2 <= n`. It checks the identity of the binding and uses the compiler's reassignment oracle. Only an unchanged parameter or an outer declaration that executes once can supply a fact. An address taken elsewhere, a new binding with the same spelling or a declaration inside a loop can invalidate the argument.

For each possible source, the forward walk carries the decisions that led to it. The backward walk starts at a use. A conflicting assignment can be on the wrong arm of a branch that precedes the assignment, so the walk checks the prefix leading to it. Both walks retain separate outcomes for the most recent repeated test. Where paths with the same state and outcome meet, only facts common to all of them survive. The analysis can lose information about combinations of earlier conditions. When a conflicting path remains possible, the borrow fails.

A decision stops contributing facts once the walk has passed every comparison that could use it. The compiler numbers [strongly connected components](components.go) in reverse topological order. Each decision spans an interval from its first component to its last. Both walks can drop a previously seen fact outside this interval because a path cannot return to a component it left. A loop stays within one component, including its backedges. The same traversal groups mutually recursive callers.

[Integer bounds](boundinputs.go) use a separate check. A function can compare a parameter or local integer hundreds of times. The checker takes a snapshot of single definitions with the compiler's reassignment oracle and shares the result across branches. Each inequality still belongs only to the edge that established it. The checker records which bindings contributed to bounds and verifies their definitions and writes again after lowering. [Tests](boundinputs_test.go) introduce new writes and addresses between the two checks.

### Visiting the operands of a loan

A pointer can appear at several places in a function's intermediate representation. In `q[2+(p[0]&1)]++` the outer access may write through `q`, while the subscript reads through `p`. Each occurrence needs its own enclosing expression and statement. The [rustc use classifier](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_borrowck/src/def_use.rs) also distinguishes uses by their context.

The [ownership visitor](nodewalk.go) saves ancestor nodes on the call stack. Each pass can stop at a known projection or descend through all operands, including hidden runtime types. When the pass has already recorded the base of an indexed projection, it visits the subscript alone. Returning from that visit restores the enclosing context for the next operand, including when an error stops the walk.

[Flow analysis](flow.go) records each operand at the current control-flow point. The forward audit puts initializers on separate edges so their stores and failures remain visible in order. The [traversal tests](nodewalk_internal_test.go) check shared nodes, hidden operands, early stops and reuse at successive points against an independent recursive walk.

### Following different lifetimes through a join

A [borrow](joinloan.go) can refer to one owner on one incoming edge and
another on the next. Checking only one predecessor would miss an
invalidation. The [forward traversal](flow.go) keeps distinct incoming
states at joins and at function entry, where a loop can start. A step
examines the current state and passes its result to every successor.
Straight-line statements need no history of their own.

[Backing arrays](frameview.go), [saved buffers](slicesave.go),
[pointer elements](pointersliceaudit.go) and [worker scheduling](compute.go)
use the same traversal with separate transition rules. Cleanup still
requires agreement on outstanding obligations at each join. The
[reference test](flow_test.go) computes all reachable states by repeatedly
scanning every edge, including backedges and duplicate edges.

### Borrows in short declarations

A [short declaration](declarations.go) can introduce several borrows together. The compiler checks the lifetime of each binding separately.

```go
func total() int {
	x := new(40)
	y := new(2)
	a, b := x, y
	*a, *b = *b, *a
	return *x + *y
}
```

Both owners are used again, so neither binding needs its own cleanup. With `a, v := x, 2` followed by `x = new(v)`, the old allocation can instead move to `a`. The [release tests](declarations_linux_amd64_test.go) check the lifetime of both allocations after a move and verify that borrowed aliases add no cleanup on return, panic or cancellation.

Go evaluates the right side before assigning to any destination. The compiler checks the whole declaration before splitting it into individual bindings. Each destination must introduce a private local. The operands can include copies, checked addresses, independent allocations and literals. For example, `a, b := make([]byte, 4096), []byte{1, 2}` introduces two independent owners. The [initializer check](initpure.go) examines the operands of a composite literal, including hidden expressions. An indexed address needs a bounds proof. An earlier binding is invisible to every subsequent operand, even when a new local shadows an outer name.

The [general assignment checks](replace.go) still handle updates to existing names. The split excludes calls, hidden initializers and operations that can panic. A [receive](receiveexpr.go) can already have been replaced by a compiler-created local at this point. Any such operand keeps the entire list on the [simultaneous transfer path](refill_linux_amd64_test.go), including sibling copies of ordinary names. The usual [borrow checks](reborrow.go) still reject conflicting access. This division follows [rustc's separation of loans and initialization facts](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_borrowck/src/dataflow.rs#L18-L26). The Go compiler can use its existing control-flow analysis for each binding.

For lists containing both direct scalar calls and receives, [evaluation planning](receiveexpr.go) gives each effect its own statement before committing any destination. In `print(f(x), <-c, g(<-d))`, the call to f finishes before the first receive, then the second receive supplies the argument to g. A call can borrow its inputs for the duration of that statement. A [failure test](receiveexpr_test.go) places a blocking receive and a mutation after a panic and checks the earlier write from the deferred handler. A list with no planned receive keeps its original lowering.

### Sharing a pointer for reads

```go
func twice() int {
	p := new(21)
	a, b := p, p
	total := *a + *b
	*p = 0
	return total
}
```

With either `a, b := p, p` or two separate declarations, both copies can read the same allocation. The write through `p` is legal after both reads. Moving it before either outstanding read invalidates that loan.

The [lifetime analysis](reborrow.go) normally prefers a move at the last use of a pointer. That decision must account for other live borrowers even when the original name never appears again. When a loan crosses a second direct copy, the checker [records both copies](readcopies.go). It resolves all candidates for a source together after checking the other uses on every path. If any participant conflicts, every loan that crossed a potential move gets its original conflict back. Otherwise even the final copy borrows, leaving one cleanup with the source.

A call can read both copies. A further copy can also keep its parent live across the second declaration.

```go
func sum(a, b *int) int { return *a + *b }

func twiceByCall(p *int) int {
	a := p
	q := a
	b := p
	return sum(q, b)
}
```

The caller can pass a named owner or a [fresh temporary](#borrowing-a-fresh-call-argument), as in `twiceByCall(new(21))`.

Here the last mention of `a` precedes the declaration of `b`, but the read through `q` follows it. The checker follows the path back to the copy of `p` that still has a live descendant. This is related to how [rustc compares the common prefix of two places](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_borrowck/src/places_conflict.rs#L25-L43). In Go the two copies must have the same immediate source. That source can itself be a copy or a pointer to a field or element.

When two copies can reach the same bytes, the [store check](borrowstore.go) requires a direct call with a known argument for each possible write through either copy or its descendants. A store through the pointer rules out sharing those bytes. Copies with [disjoint accesses](#writing-through-separate-copies) can both write. For calls, the checker records every matching argument position, including repeated arguments and method receivers. The [effect check](sharedread.go) rechecks the callee and arguments after lowering and requires a read-only proof for each position. A missing summary, changed binding or transitive write fails the check. This rule does not extend the borrow into a returned pointer, deferred call or goroutine.

[Copy tests](readcopies_test.go) exercise both last-use orders, independent sources, branches and writes on loop backedges. The [generation model](readcopies_internal_test.go) counts writes to the source and checks whether each read still sees the generation present at its binding. A [second model](readcalls_internal_test.go) checks that a failed group restores move checks without affecting another group or losing existing read obligations.

### Borrowing a fresh call argument

```go
func bump(p *int) int {
	*p++
	return *p
}

func answer() int {
	return bump(new(bump(new(40))))
}
```

Each call may mutate its private copy. The two calls above return 41 and 42. A checked direct function or method can borrow `new(T)`, `new(value)` or a pointer to a composite literal when the element is a scalar or a small pointer-free struct or array. This rule allows no results or only pointer-free values of those types. A returned reference, deferred call or goroutine needs its own lifetime proof.

The [argument check](calltemp.go) distinguishes new storage from a borrow of an existing local. The initializer can still read a moved value or write through a live loan, so it gets the usual operand checks. For example, in `f(new(next(p)), new(next(p)))` the two calls to `next` run in order, and each result has separate storage. The checker keeps conditional arguments inside their original branches.

A temporary needs storage until its callee finishes, even when evaluation fails. Compare [rustc's handling of storage and value lifetimes](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_build/src/builder/expr/as_temp.rs#L93-L124). Here Go's own escape analysis must confirm stack placement for the allocation or the reader's private local. The compiler checks the original target, argument position and storage again after escape analysis. The frame reclaims the storage on return or unwind.

### Evaluating temporary arguments in order

```go
func step(p *int, fail bool) int {
	*p++
	if fail {
		panic(1)
	}
	return *p
}

func sumArgs(a, b *int) int { return *a + *b }

func compute(p *int, fail bool) int {
	return sumArgs(new(*p), new(step(p, fail)))
}
```

Starting with `*p == 20`, the first argument saves 20, the second increments the original to 21, and the call returns 41. If `step` panics, the increment still happens. The caller must have a checked recovery path. No later argument or call to `sumArgs` runs on that path.

For a direct call statement, assignment to a name or single return, the [compiler](calltemp.go) finds the arguments it can safely evaluate before the call. It exposes nested calls and guarded initializer failures to the ordinary statement checker. It finishes each nested argument before its parent and keeps earlier snapshots ahead of later writes. The [rustc call builder](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_build/src/builder/expr/into.rs#L489-L516) also prepares operands before emitting a call with a failure edge.

The Go rule follows [walk's handling of expression lists](../walk/order.go). For `new(*p)`, the reader attaches an assignment to the argument. For an ordinary scalar argument such as `*p + step(p, false)`, only the call needs to run early. Moving the entire addition would read `*p` too soon if a later argument also changes it. The [differential tests](testdata/guards/calltemp_test.go) compare both the final results and the sequence of effects.

For a division, remainder, signed shift or index, the placement of the operation determines when the guard runs. These two expressions have different behavior when `*p` starts at zero.

```go
func addValue(v int, q *int) int { return v + *q }

addValue(42 / *p, new(step(p, false))) // step runs first, so the divisor is 1
sumArgs(new(42 / *p), new(step(p, false))) // division fails before step
```

The checker first records calls and initializer snapshots in evaluation order. Within each initializer it finishes any potentially failing operations before starting the next argument. It then checks the remaining operations from the inside out. For example, in `a[42 / *p]` it saves the load, checks the divisor and uses the quotient to check the index. Each guard can safely repeat simple integer arithmetic. It must never repeat a call.

The plan can move an ordinary guard only after examining all arguments. A conditional expression or an unknown effect cancels that part of the plan. An earlier verified sequence of calls and snapshots can still run at its original evaluation point. Every remaining failure needs a checked exit or the build fails. [Allocation tests](calltemp_linux_amd64_test.go) check the owner's value at release to detect both extra and missing effects on each path.

The same ordering applies to a direct pointer factory with scalar parameters. The checker finishes each factory's arguments before acquiring its result or starting a later factory. Consider these statements independently with `i` initially zero and `step` incrementing its argument.

```go
p = pair(42/i, step(&i))
p, q = cell(42/i), cell(step(&i))
```

The first statement calls `step` before checking the divisor, so `pair` receives 42 and 1. The second fails during the first factory's argument evaluation. Neither factory executes and `i` remains zero. A failure inside a later factory releases earlier uncommitted results before recovery. The usual checks on [fresh results and simultaneous transfers](#mixing-owners-and-scalars) still apply. [Execution tests](testdata/guards/mixedstore_test.go) · [Release tests](unwind_linux_amd64_test.go) · [Argument fuzzer](calltemp_internal_test.go)

### Evaluating scalar expressions before committing results

The same [operand planner](operandorder.go) handles selected scalar assignments, compound assignments, branch conditions and returns. It examines the whole operand list before rewriting any part. For example, consider a function with named results `x` and `y` and an active recovery handler.

```go
func next(p *int) int { *p++; return *p }

// Inside the function
x, y = 3, 5
x, y = 42/n, next(&n)
```

For an initial `n` of zero, `next` sets it to one before the division. The results become 42 and 1. For an initial `n` of −1, the call completes and the divisor becomes zero. The handler sees the previous results 3 and 5. The division guards the first store in this example. The [commit tests](expressionfault_test.go) check both orders and a multiple return.

The planner keeps each load needed by a guard in a local slot unless it can safely repeat the expression. Like the [rustc MIR builder](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_build/src/builder/expr/as_rvalue.rs#L520-L550), it uses the same operand for a zero check and the division. Go defines signed minimum divided by −1 to be the signed minimum, so this case needs no overflow guard.

For a condition such as `skip || data[next(&i)] > 0`, the [short-circuit lowering](logical.go) keeps the call, index check and load inside the right branch. If `skip` is true, none of them run. Direct predicate calls in filter loops keep their original operands so the [filter verifier](filter.go) can still prove their bounds. An executable initializer or an unknown effect can prevent this transformation. An unsupported failure path still prevents a checked build. [Execution traces](testdata/guards/operandorder_test.go) · [Release checks](expressionfault_linux_amd64_test.go)

### Recovering between named stores

A recovering defer can also observe a partially completed assignment to ordinary local variables. Suppose `x` and `y` start at 7 and 11, a deferred closure prints both, and `i` is an unaddressed integer parameter. Consider the following statements separately with `i == 0`.

```go
x, y = 5, 42/i
x, y = 5, x/i
x, b := 5, 42/i
```

The first statement writes 5 to `x` before the division fails. The handler sees 5 and 11. In the second statement the right side reads the old `x`, so Go evaluates the entire division before the first store. The handler sees 7 and 11. In the third statement `x` is reused in its own block and `b` is a new name. The handler again sees 5 and 11.

The [planner](orderedstore.go) uses the same [alias rules](../ir/assignment.go) for named and indexed stores. A named result with an active defer can require an earlier snapshot than a local. Calls still run before stores. A parallel assignment in an `if`, `switch` or `for` initializer stays at its original evaluation point. A loop post runs after a `continue` and is skipped on `break`. Header declarations remain intact for loop variable capture analysis. The planner checks the declaration list before it moves a new name to its individual store. [Execution tests](testdata/guards/orderedstore_test.go) compare repeated destinations, blank identifiers, calls that change their inputs and late failures.

### Assigning call results to fields and elements

In `a[next()], ok = decode(x)`, Go calls `next` before `decode`. The [store planner](orderedstore.go) keeps the [checked call](results.go) intact and saves its results together. If either call panics, neither destination changes. Once the calls return, the planner saves any index that an earlier store could change. For example, `i, a[i] = update(&i)` uses the value of `i` left by `update`, before assigning the first result to `i`. The same rule covers direct field reads rooted in a named struct. In `*p, a[r.pos.next] = update(p)`, the index must survive the first store even when `p` points at `r.pos.next`.

Each store then runs its own checks. A bad index or nil pointer leaves earlier writes visible to a recovering defer. The same write effects reach callers through fields, dereferences and indexed stores. This path accepts pointer-free results of matching types, including small aggregate copies. Array and slice elements must be scalar. Field paths and dereferences require a named base. Map insertion, owner transfers and borrowed results require separate proofs and cannot use this path. [Execution and rejection tests](results_test.go) · [Release traces](store_linux_amd64_test.go) · [Ordering fuzzer](orderedstore_internal_test.go)

### Checking indexed writes

The [store planner](orderedstore.go) separates evaluation of scalar operands from writes to an array or slice. As in the [rustc MIR assignment builder](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_build/src/builder/expr/stmt.rs), an evaluated value and the location it will update have distinct roles. The order here follows Go's [expression ordering](../walk/order.go) and [parallel assignment lowering](../walk/assign.go).

```go
a[next(&i)] += next(&i)
i, a[i] = 0, i
a[0], a[i] = 5, 6
```

* The compound assignment calls `next` twice in source order. It uses the first return value as the index and the second as the increment. A failed bounds check leaves both calls visible.
* The second assignment uses the original `i` for both the index and the value. A failure of the store leaves `i` equal to zero.
* For a nonempty slice and an out-of-range `i`, the last assignment stores 5 before the second write fails. If the slice is empty, the first write fails.

Both compiler paths use the same [assignment rules](../ir/assignment.go) to decide what to save. For example, suppose `a` is a slice with at least two elements and `i` is a local integer whose address is never taken.

```go
a[0], a[1] = 5, 42/i
a[0], a[1] = 5, a[i]
```

In the first assignment, a write through the slice cannot affect `i`. The first store takes effect even if the division then fails. In the second assignment, `a[i]` may be the same element as `a[0]`. The compiler saves the read before either store, so a bad index leaves both elements unchanged. These examples describe the order observed with this Go toolchain. Programs should avoid relying on evaluation order that the language specification leaves open.

The same rule applies to a destination index. If an earlier assignment could change it, the compiler saves the index before the first write. Otherwise a division in the index can fail at its own store. After a write to a named result visible to a defer, all subsequent operands must be saved in advance. The planner checks the entire assignment before changing the IR. The same distinction applies to [stores of owners and scalars](#mixing-owners-and-scalars).

A deferred literal that only reads a small local can capture a copy. Assigning to that local after the capture can require shared storage instead. The checker [records this distinction](assignmentcapture.go) before lifting deferred calls. Taking a temporary address for the lifted handler must leave the original assignment order intact. [Capture tests](testdata/guards/orderedstore_test.go) compare recovery with and without reassignment, an explicit address and a second defer.

The [release verifier](release.go) follows failure edges attached to a statement while the owner is live. It checks the cleanup and return on each edge before following the success path. [Trace comparisons](testdata/guards/orderedstore_test.go) exercise call order and partial assignments. [Allocation tests](expressionfault_linux_amd64_test.go) inspect the destination at release, and [verifier tests](release_test.go) remove or duplicate releases and attempt reads after release.

### Copies of local addresses

Each [copy of a local address](localcopy_test.go) refers to the original stack slot. For example, both pointers in this function refer to the same array element.

```go
func count(n int) int {
	var hits [2]int
	i := n & 1
	p := &hits[i]
	q := p
	*q++
	return *p
}
```

The compiler checks the index when it evaluates `&hits[i]`. Copying `p` preserves the selected address. Unless it can prove which element was selected, the checker assumes that a simultaneous access to any element could overlap. A call may read through both names. A call that writes through one argument needs disjoint storage for the other.

The [local borrow check](localborrow.go) records the immediate source and the original byte range for every copy. After escape analysis it verifies each link against the saved declaration and checks that the root stays on the stack. Both pointers need fixed bindings in the same function. A conversion between pointer names must leave the element type unchanged. This applies both when copying a pointer and when taking an address directly, as in `type ref *int` followed by `var p ref = &hits[i]`. Returning the pointer, sending it to a worker or capturing it in a stored closure falls outside this proof.

### Borrowing a local address until a deferred call

A [checked defer](defer.go) runs before the current frame disappears. It can use a fixed local pointer directly, including a copy or a checked field or element address. In the following function, the deferred call receives the pointer and the number 2. It reads 7 through the pointer when it runs.

```go
func report(p *int, before int) { println(before, *p) }

func run() {
	x := 2
	p := &x
	defer report(p, *p)
	x = 7
}
```

For a pointer to a local record, `defer update(&p.left, &p.right)` saves both field addresses immediately. If `p := &rows[i]`, changing `i` later has no effect on those addresses. An index in the argument itself, as in `defer report(&p.cells[j], 0)`, needs a bounds proof at registration. The [overlap check](stackcells.go) compares the possible fields and elements of the saved addresses. A write through one argument requires every other argument to stay outside that storage. [Field and element tests](stackcells_test.go) · [Independent comparison](testdata/guards/localcopy_test.go)

A deferred literal or recovery handler can also read the pointee through a fixed capture. Its pointer is loaded at exit. The [stack check](localborrow.go) verifies that the pointer still has its original binding and the storage stays in this frame. Every deferred call must satisfy the same argument overlap checks as an immediate call. A [bounded range](#saving-addresses-in-a-range-loop) can save an address into an outer stack slot on each iteration. Pointers selected by reassignment and transfers to workers need separate lifetime proofs. [Execution and rejection tests](localborrow_test.go) · [Stack placement and release traces](localborrow_linux_amd64_test.go)

### Selecting a field through a local pointer

A pointer to a small pointer-free local can supply a field or an array element for another borrow. In the following example, both addresses start in the second record. They select different fields, so a checked call can write through both.

```go
type pair struct{ a, b int }

func total() int {
	var values [2]pair
	row := &values[1]
	left := &row.a
	right := &row.b
	*left = 40
	*right = 2
	return *left + *right
}
```

The [binding check](localborrow.go) adds the field offset to the start of the selected record. The [forward check](check.go) resolves the expression independently and verifies the original stack location is still live. A chain can contain one variable index with a proven bound. A [later change of index](#reassigning-an-array-index) leaves the saved address intact. When that index might select several records, later projections keep the entire range of possible records. They cannot use the first record as a fixed base. A second variable index or a change to a binding requires a separate proof.

The [matrix fuzzer](projected_internal_test.go) compares the byte interval for a cell reached directly and through a row pointer. The [call tests](testdata/guards/localcopy_test.go) compute possible overlaps from a four-cell grid and check both forms with the compiler.

### Borrowing separate fields at variable indices

The two arguments to `add` select separate fields even when `i == j`. Both indices are in bounds and the call cannot retain either address.

```go
type pair struct{ a, b int }

func add(a, b *int) {
	*a += *b
}

func total(n, m int) int {
	var x [2]pair
	i, j := n&1, m&1
	x[i].a = 40
	x[j].b = 2
	add(&x[i].a, &x[j].b)
	return x[i].a
}
```

With `add(&x[i].a, &x[j].a)`, both arguments could refer to the same integer. The checker rejects that call because `add` writes through the first pointer. Passing a whole record can also conflict with a borrow of one of its fields.

The [call check](stackcells.go) compares all possible byte ranges for each pair of arguments from the same private stack variable. It uses the target layout, including padding. Each element contributes one range at the selected offset. A fixed address contributes one range in total. A saved pointer keeps the same ranges after a copy or an index change. Missing layout information leaves the existing overlap check in force. This extra precision applies to synchronous calls on pointer-free aggregates of at most 128 bytes. It gives no permission to retain an address in a goroutine or deferred call.

The [rustc place conflict analysis](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_borrowck/src/places_conflict.rs#L1-L36) also examines later field selections when two array indices might coincide. The [byte model](stackcells_internal_test.go) checks the range comparison independently, and [generated programs](testdata/guards/stackcells_test.go) compare writes through saved pointers with ordinary Go.

### Borrowing from separate parts of an array

A call can update one element using a second element of the same local array when the compiler can prove the two indices lie in separate ranges. Using `add` from the previous example, the first index below is zero or one, and the second is two or three.

```go
func transfer(n, m int) int {
	var x [4]int
	i, j := n&1, 2+(m&1)
	x[i] = 40
	x[j] = 2
	add(&x[i], &x[j])
	return x[i]
}
```

With `j := 1 + (m & 1)`, both indices could select element one. The compiler rejects the overlapping call. Proving that each index is in bounds alone would be insufficient.

The [index analysis](extent.go) records the range of a local index with a single definition before the checker rewrites statement lists. A later assignment, a write inside a closure or taking the address of the index prevents this refinement. The [argument check](stackcells.go) uses the range to narrow the set of possible bytes for a synchronous call, including through a copied pointer. Array bounds and the lifetime of the containing storage are still checked separately.

The [matrix tests](testdata/guards/localcopy_test.go) compare the compiler's decisions with explicit sets of possible indices. The [byte model](stackcells_internal_test.go) checks fields in padded records and the final byte of a 128-byte object.

### Reassigning an array index

The compiler can prove that an index is valid at the point where Go evaluates it. In this example, changing `i` does not change `p`. Both array accesses are in bounds for every input, including negative values.

```go
func total(n int) int {
	var x [2]int
	i := n & 1
	p := &x[i]
	i = 1 - i
	*p = 40
	x[i] = 2
	return x[0] + x[1]
}
```

The [analysis](indexflow.go) works backward from an access to a pointer-free array. Each requirement names a point in the [control-flow graph](flow.go), a local integer and an array length. A constant or a masked value can establish the bound. A copy needs the incoming bound of its source. Subtracting a bounded index from the last valid index preserves the bound. For an array of length two, the proof applies to both `x[1-i]` and `j := 1-i` followed by `x[j]`. The first expression uses the current value of `i`. The second uses its value at the assignment. The compiler leaves both expressions in place. For an array of length three, `x[i]` and `x[2-i]` could both refer to the middle element. A conversion can preserve a masked range only when the destination can represent it. For example, `int8(n & 255)` can be negative.

As in [rustc's statement analysis](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_borrowck/src/dataflow.rs#L496-L536), the time at which a statement takes effect matters. Under [Go assignment order](https://go.dev/ref/spec#Assignments), all right sides of a swap see the old values. A repeated destination receives the last store. Every branch reaching a use must establish the bound. A loop must preserve it on every backedge and establish it on entry. A path that returns before the use imposes no requirement.

When an access immediately follows an assignment to the index, the compiler can check the assignment directly. For longer paths it groups straight-line statements into basic blocks. Within a block, uses of the same index and array length share the requirement at the block entry or just after the last write. A search for that write excludes the current statement. At a join the analysis still checks every predecessor. The [block tests](indexblock_internal_test.go) check each shortcut against a one-statement walk.

The analysis shares requirements between uses. It propagates failure through all dependent requirements before marking any access as bounded. A missing definition, address taken, captured local, implicit range or select write, or write inside an operand initializer can prevent the proof. Two pointers to the same field selected at different times still count as overlapping for an exclusive call, even if the programmer knows their indices are complementary.

The [finite-state test](indexflow_internal_test.go) enumerates the reachable pairs of indices at a loop head for each generated input. The [source tests](testdata/guards/indexflow_test.go) compare both cells and the final indices with ordinary Go.

### Copies of a borrowed pointer

A pointer copy can borrow its source when the source is still needed. Each later copy extends that borrow through its own last use. The extension covers only the bytes reachable through the copy.

```go
type pair struct{ a, b int }

func update(p *pair) int {
	q := p
	r := &q.b
	s := r
	p.a = 12
	*s = 30
	return p.a + p.b
}
```

After the last use of `q`, only `p.b` remains borrowed. Writing `p.a` is safe. Replacing that write with `p.b = 12` would conflict with `*s = 30`. The [projection tests](pointercopy_internal_test.go) compare the computed byte intervals with all pairs of cells in a matrix.

#### Live fields of a pointer copy

Even when `q` still points to the whole pair, its remaining uses can require just one field.

```go
func split(p *pair, left bool) int {
	q := p
	if left {
		p.a = 12
		q.b = 30
	} else {
		p.b = 30
		q.a = 12
	}
	return p.a + p.b
}
```

In the first arm only `q.b` is still needed when the program writes `p.a`. In the other arm only `q.a` is needed. Adding a read of `q.a` after the branches would make the first write conflict. A loop can also bring a conflicting access back around to the next iteration.

Like [rustc's place conflict check](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_borrowck/src/places_conflict.rs), the checker distinguishes disjoint projections from potentially overlapping ones. Go's [analysis](projectionlive.go) reuses the byte offsets of fields and fixed array elements. It propagates sets of intervals backwards to the binding, taking the union at joins and including operands used in the same statement. A write between two live elements need not touch either one.

For up to 64 intervals, one bit per interval answers all queries on
the binding. For wider bindings the compiler asks a narrower question
at each point. Can any reachable use conflict with this access? It
classifies each projected use before propagating the answers. The
union at a join retains a conflict from either incoming set. A missing
fact still cannot prove separation. This keeps one word per point
without truncating a large record or losing the last use in a copy chain.

The first query at a given base also collects and merges the bounding
intervals. A gap in their union proves disjointness for any live use.
An unknown interval disables the index. For an access inside the union,
the compiler checks the actual patterns and control flow. Repeated
queries for different overlapping ranges can still require repeated
walks. An uncertain base or a whole-value replacement retains the
original conflict check. The allocation stays live until the final
use of every derived pointer.

#### Writing through separate copies

A direct copy reads the pointer itself. The fields it needs depend on what the program does with it later.

```go
func updateCells(p *[3]int) int {
	q := p
	p[0] = 10
	a, b := q, q
	a[1] = 12
	b[2] = 20
	return p[0] + p[1] + p[2]
}
```

When the program writes `p[0]`, the only remaining uses of `q` are through `a` and `b`. The checker collects the intervals needed by each copy, starting with the last declarations. That leaves element zero free. At the declaration of `b`, the checker compares every element that `b` may use with those still needed by `a` or its descendants. A later read of `b[1]` would conflict with the write through `a`.

All copies must agree on one owner. A third copy that overlaps either writer can invalidate the group. The checker keeps the original uses in the control-flow graph to check moves and releases. After the last use of every copy, the program can transfer the allocation, including through a channel. The [cleanup tests](unwind_linux_amd64_test.go) exercise that handoff and trace releases after return and recovery.

#### Borrowing from disjoint array ranges

A computed index can bound a borrow even when its exact value is unknown. The checker uses the [range of possible indices](indexspan.go) to reserve every byte the access might touch.

```go
func splitPage(p *[2048]int, i int) int {
	lo, hi := i&1023, 1024+(i&1023)
	left, right := &p[lo], &p[hi]
	*left = 12
	*right = 30
	return p[lo] + p[hi]
}
```

The first address can select elements 0 through 1023 and the second can select elements 1024 through 2047. Changing the second offset to 1023 makes the intervals overlap. The checker rejects the two writes even if the programmer knows the indices will always differ. The same rule applies when writing through two copies of `p`.

The [index analysis](indexname.go) preserves the range of a single-definition local or a temporary introduced to keep Go's evaluation order. Reassignment and taking the address of the index prevent the checker from using the initializer as proof. The checker accounts for the arithmetic width of the subscript. For example, `uint8(i)&1 + 255` can wrap to zero.

The [flow graph](flow.go) still visits the expression inside the brackets. In `q[2+(q[0]&1)]++`, the read of element zero matters even though the write only changes element two or three. Proving two borrows disjoint does not authorize a bounds check to be removed. The compiler checks the saved range against the length of the particular array. A range that crosses the end still needs a guard or a compile-time rejection.

#### Computing offsets from saved indices

The checker records the interval of a local integer at its definition if the value cannot change. This allows the same bounds to reach a later expression even when the first variable is never used directly as a subscript.

```go
func fillPair(p *[16]int, i int) {
	k := i & 3
	lo, hi := 2*k, 8+2*k
	left, right := &p[lo], &p[hi]
	*left = 12
	*right = 30
}
```

Here `k` is between 0 and 3, so the first address can touch elements 0, 2, 4 and 6 and the second can touch elements 8, 10, 12 and 14. Both subscript orders have the same result.

The [arithmetic checks](indexspan.go) test the endpoints before adding, subtracting, multiplying or shifting. A positive divisor and a nonnegative dividend permit a quotient or remainder bound. A conversion keeps the interval only if every value fits. When a proof fails, an unsigned result still has the full bound of its type. For example, `uint8(255+j)` can select element zero when `j` is one.

Signed comparisons can establish the bounds in either order. For example,
within `-323 <= n && n < 0`, the subscript `uint(-n)/32` ranges from 0
through 10. The [path analysis](indexpaths.go) keeps values that might
be negative separate from nonnegative index ranges. It can use the
magnitude only after ruling out the most negative value of the operand's
original type. Negating that value would overflow before any conversion to
a wider type. An intervening assignment kills the earlier bounds. The
[exhaustive check](signedindex_internal_test.go) enumerates all signed
byte values for each pair of comparisons supplied by the fuzzer.

For a slice such as `b[lo:hi:limit]`, the [checker](extent.go) combines these arithmetic intervals with the guards on the current control-flow edge. The largest possible start must fit below or equal to the smallest end, and the largest end must fit within the smallest limit. The limit must fit the known capacity before the bounds check can be removed. Visible length is a separate guarantee when a callee can observe only initialized elements. A successful projection keeps the minimum end and limit minus the maximum start as lower bounds on its length and capacity. [Tests](extent_test.go) compare inferred bounds with every concrete slice in small intervals.

A [counted loop](counter.go) can establish a range for the body
from a constant initializer, a comparison and a constant positive
step up or down. The compiler checks the last possible update in
mathematical integers before assuming the counter cannot wrap. For
example, `for i := 4; i >= 0; i -= 2` visits only indices in [0, 4].
This proof does not apply to the post statement or outside the loop.
An alias, a body write or a step that could wrap invalidates the proof.
[Tests](induction_test.go) include recovery from negative shifts.

The same intervals can prove a [signed shift count](bounds_test.go) nonnegative. For example, when `i` ranges over an eight-byte array, `8*i` lies between zero and 56. The compiler can then use an unsigned count of the same width. Counts at or above the operand width keep their usual Go meaning. A narrower calculation such as `int8(i)*8` can overflow at `i == 16`, so it needs a separate proof or a checked panic path.

A bound describes a successfully evaluated expression. It does not suppress failures in operands. The [recovery tests](unwind_linux_amd64_test.go) cover negative shifts, zero divisors, overflow and invalid subscripts.

#### Borrowing interleaved elements and fields

Two mutable borrows can coexist when their possible byte ranges are disjoint. Here one address is always in an even element and the other in an odd one. The two inputs may vary independently.

```go
func writePair(p *[16]int, i, j int) {
	even, odd := 2*(i&7), 2*(j&7)+1
	left, right := &p[even], &p[odd]
	*left, *right = 12, 30
}
```

The [index analysis](indexspan.go) records an inclusive lower and upper bound and a step. A single value has a step of zero. Addition and subtraction retain the greatest common divisor of the operand steps. Multiplication expands the product of the two progressions. The analysis discards the step when a conversion could truncate or an operation could wrap.

The [borrow check](expr.go) converts the step to a byte stride. A field selection changes the start and width of each access, preserving its stride. This lets `&p[i&3].X` and `&p[j&3].Y` coexist for distinct integer fields, even if the indices select the same record. The [rustc place conflict check](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_borrowck/src/places_conflict.rs) also continues past a potentially equal array index to compare later projections.

The [overlap check](pattern.go) compares the possible positions of two regions. The difference between their starts has a fixed remainder modulo the greatest common divisor of the two strides. The checker considers the nearest possible start in each direction. This can retain a conflict beyond the ends of two finite progressions.

For a [nested array](indexname.go) a region can describe repeated windows inside another window. Selecting a field narrows each window while preserving its stride. The rows of an array may have odd sizes, padding or separately protected fields on either side of the selected columns. Each repetition still starts relative to the row that contains it. The same rule applies to [scoped worker captures](cellindex_test.go). A captured index must follow the registered launch chain and become a by-value parameter. The final check accepts no unresolved captures.

When two outer windows can intersect in only one relative position, the checker compares their contents at that position. When several alignments remain, it uses a conservative progression for each side. Every leaf address is the first address plus a sum of multiples of the strides, so the greatest common divisor of all strides includes all possible starts. Neither check enumerates row or column counts. The compiler keeps the enclosing region when a stride or window width exceeds 32 bits or an earlier projection has lost the layout. No proof changes how often an index with effects runs or permits transferring the array while a loan is live.

The [generated comparisons](testdata/guards/projection_test.go) vary both indices and the order of accesses. They also transpose two selectors, checking conflicting field writes and unrelated column parities. A [byte model](arrayloan_internal_test.go) enumerates the selected addresses in padded rows. A [second model](pattern_internal_test.go) checks individual byte intersections and three nested axes, including rows wider than 64 KiB. The [mutex audit](mutex.go) uses the same calculation for a shared matrix. The rejection cases enumerate the actual index pairs to find conflicts independently. [Traced tests](unwind_linux_amd64_test.go) exercise a fault between writes and [the handoff test](unwind_linux_amd64_test.go) transfers a page after the last access.

#### Following a mutable subscript

A subscript can select a different location after a store. The [path analysis](indexpaths.go) records the possible selections at each evaluation. For example, this pair of pointers addresses disjoint sets of elements on both paths.

```go
func count(b byte) int {
	var bins [8]int
	k := 2 * int(b&1)
	if b&2 != 0 {
		k += 4
	}
	n, size := &bins[k], &bins[k+1]
	*n++
	*size += int(b&3) + 1
	return *size
}
```

The checker traces operands back to their definitions and includes loop counters that can control repeated updates. Each right side sees the incoming values, even in a swap. An unknown write removes the old fact. A comparison can restrict a progression only on the edge that establishes it. An upper limit alone leaves a signed operand potentially negative.

The graph keeps correlated inputs together until the read. For two incoming progressions, a common step must divide both steps and the distance between their starting values. The greatest common divisor gives a covering progression. Here the possible starts remain even and odd. Changing the branch increment to three loses that separation. The [worker tests](cellindex_test.go) check the same distinction across independently locked regions. A shared selector saved for a child must have the same bounds and step when checked again in the originating frame.

At a join the analysis forgets dead inputs. After 128 distinct states it propagates the full type domains, which cover all later visits. This can lose a proof. The compiler still needs an independent bound or a supported panic path for the access. A region that might overlap another requires the usual loan and guard checks.

A [stack loan](localborrow.go) records the evaluation site and the original operand. A copy retains that site even after a change to the subscript. The escape audit checks the location again. A generic function may borrow a concrete stack slot when its layout is independent of the type arguments. Storage with a shape-dependent layout remains outside this proof.

#### Borrowing in a range loop

A fresh, unchanged range index over a fixed array or a bounded integer count has a bounded set of values. The count may vary between calls. The loop body can only run for keys strictly below the largest possible count. The checker includes every iteration that can use a pointer copy. It can also follow a constant offset, a right shift or a reversed traversal.

```go
func fillPage(p *[2048]int) {
	q := p
	for i := range 1024 {
		p[i] = 12
		q[2047-i] = 30
	}
}
```

The two writes cover opposite halves of the page. Replacing `2047-i` with `2046-i` would let both copies write element 1023. The checker rejects that change. A write to `i`, including a second range assigning to it, invalidates the key proof. A channel's capacity and a map's length say nothing about the integers they yield.

The [array loan tests](arrayloan_test.go) exercise overlap, reassignment and arithmetic overflow. The [generated comparisons](testdata/guards/projection_test.go) check all cells after forward and reverse traversal. The [cleanup tests](unwind_linux_amd64_test.go) verify that an invalid index on a later iteration still triggers recovery and releases the allocation.

A stack address retains its original [slot](localborrow.go) throughout a chain of pointer copies. The checker rejects a second variable index through an already indexed stack address because the slot represents only one variable stride.

#### Reads and writes on different paths

A [scalar store](borrowstore.go) requires exclusive access on the paths where it can run. The checker follows control flow in both directions between a store and a potentially conflicting read, including around loop backedges. A new binding inside a loop starts a fresh lifetime. In this example no path through the read of `*p` in the first return reaches the write through `r`.

```go
func adjust(p *int, double bool) int {
	q := p
	r := q
	if double {
		return *p + *r
	}
	*r += 21
	return *p
}
```

The lifetime constraint follows the [reborrow check in rustc](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_borrowck/src/type_check/mod.rs#L2347). Go also has to decide when an ordinary assignment transfers ownership. If the old value moves from `p` to `q`, a fresh allocation assigned to `p` has its own lifetime. [Allocation traces](pointercopy_linux_amd64_test.go) verify that both objects are released once on return and on panic.

### Calls on different paths

A helper may write through a copy when the same borrow cannot reach a shared read on that path. Here both calls to `read` must be read-only. The early return keeps the write in `credit` separate from both reads.

```go
func read(p *int) int { return *p }
func credit(p *int)   { *p += 21 }

func balance(p *int, preview bool) int {
	q := p
	r := q
	if preview {
		return read(p) + read(r)
	}
	credit(r)
	return *p
}
```

The final load of `*p` happens after the last use of `r`. Moving `credit(r)` above the branch would let one path both write through the copy and read through the original during the same loan. The checker rejects that change. If a loop can reach both arms before the next definition, the same restriction applies.

The [checker](borrowstore.go) starts at the shared reads of each loan and follows predecessors and successors separately. Each walk stops at the declaration. A call on either walk needs a [read-only proof](sharedread.go) for every occurrence of the borrowed argument, including calls through descendants. The compiler follows [effects](effects.go) through local helpers and checks imported summaries. An unaccounted store or call cannot establish shared access. Calls that retain a reference in a result, a defer or a goroutine need separate lifetime checks.

This follows the principle behind [rustc's dataflow traversal](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_borrowck/src/dataflow.rs#L181-L231) of stopping at a lifetime boundary. The [graph tests](borrowstore_internal_test.go) compare each required proof with reachability computed by transitive closure. The [program tests](borrowstore_test.go) cover branch joins, short-circuit evaluation, fallthrough and repeated declarations. An [allocation trace](pointercopy_linux_amd64_test.go) checks release after the reader, after the writer and during panic recovery.

### Local slice views

A local slice view borrows its source. Its capacity determines the overlap check for a call. The compiler looks for a prior append on any path to the view, including loop backedges. If the view outlives an append that could replace a dynamic allocation, the compiler must prove it can retain the old array through the read. The initial stack buffer remains valid across growth. [Length and capacity facts](extent.go) cover constant-size allocations, self-appends in the declaring block, constant slice bounds and length guards on either edge of a branch. Unknown bounds keep Go's checks.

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

A saved size may combine bounded terms by addition or multiplication. For example, `min(max(hint, 0), limit) + reserve` fits when both constants are nonnegative and their sum fits the allocation limit. The [count proof](sized.go) checks each intermediate operation for signed overflow before applying any enclosing clamp. A separate [arithmetic oracle](countlimit_internal_test.go) evaluates the expressions with Go integer semantics.

For a saved count such as `n := len(src) + 1`, a successful `make([]int, n)` establishes a [length relationship](stride.go). A nonnegative constant added to a length can overflow an `int` only to a negative result, which cannot reach the successful allocation edge. With unchanged headers and count, an index `i` from `range src` can address both `dst[i]` and `dst[i+1]`. The terminal index `dst[len(src)]` consumes the extra element. A capacity guarantee alone does not justify those accesses. The same check applies to a selected destination only when every possible source supplies the required bound. The [initializer tests](stride_test.go) cover writes to saved counts inside nested conditionals and switches.

[Ownership transfers](movelength.go) can preserve this relationship even when the backing allocation changes. For each store, the compiler follows incoming headers through copies, staged parallel assignments, branches and loop backedges. Every path must reach a successful allocation with the same unchanged count. Crossing a new evaluation of the count invalidates the proof. Only the guaranteed length survives as a lower bound on capacity. A second traversal of the lowered body follows the actual move calls to their registered allocation operands. The [rotation tests](movelength_test.go) include unequal capacities and a shorter row arriving on a backedge.

The [edit-distance command](testdata/editdist/main.go) reads tab-separated byte strings from standard input and prints one Levenshtein distance per record. It accepts fields up to 4,095 bytes. It swaps two dynamically sized rows with `prev, cur = cur, prev` after the last read of the old row. The [ledger test](editdist_linux_amd64_test.go) checks the retirement of both rows for every record, bounds peak live allocation bytes and exercises early return on malformed input.

When a [checked recovery path](sizeguard_test.go) covers the declaration, a local slice of supported pointer-free elements can also use computed `int` counts. For example, `make([]int, n-1, k)` can fail because the length is negative, the capacity is smaller than the length, or the backing array would exceed the runtime byte limit. A call in the capacity runs before ordinary arithmetic in the length. Each call runs once. A dominating proof still avoids a dynamic size check.

The [size check](sizeguard.go) compares unsigned counts before multiplying by the element width. A failure runs the recovery path with only earlier allocations live. Success initializes the allocation record and acquires the new slice. The frame audit checks that the same operands and byte limit guard that acquisition, with only its record initialization in between. [Native traces](sizeguard_linux_amd64_test.go) check both paths. A failure to obtain memory for a valid request remains a fatal allocation failure. This rule does not add recovery for arbitrary allocator failures.

A [returned view](viewresult.go) borrows its backing store and has no separate release. A direct function can return its sole slice argument or a constant projection such as `return s[1:3:3]`. Each caller must establish the required length or capacity. For runtime bounds, the callee has to establish safety on every return.

```go
func window[S ~[]E, E any](s S, lo, hi int) S {
	if 0 <= lo && lo <= hi && hi <= len(s) {
		return s[lo:hi]
	}
	return nil
}
```

This [generic example](genericview_test.go) works for scalar elements. The checker infers a single source parameter from the non-nil results. For example, a function with signature `func tail(i int, work, data []byte) []byte` can return `data[i:]` after checking the bounds. The borrow keeps `data` alive. The call can release its borrow of `work` when it returns. The source header must be stable. [Mutating the elements](filter_test.go) requires exclusive access during the call, including through any forwarded calls. An imported summary records this effect separately from the returned borrow. The caller can subsequently write through the result. It may bind the call to a local or return it directly from another verified producer. A wrapper may reorder arguments when forwarding a view. Returning different roots, keeping a view across a possible release, or replacing the original header invalidates the proof. Recursive functions cannot certify one another.

A [chain of local views](dynamicview_test.go) can carry the same borrow through named projections, checked calls and multiple-result declarations. For example, a parser can trim a line, split it with `bytes.Cut` and return the trimmed value. Every returned slice must lead back to the same parameter. A local buffer, a replaced header or different parameters on different paths cannot establish that guarantee. The [final audit](viewresult.go) checks each local definition and its bounds again.

A [borrowed parameter](cursorview_test.go) or a local copy can advance through checked suffixes, clip capacity to length, keep a constant prefix or remove a constant amount from both ends with `p = p[lo:len(p)-back]`. The length proof checks the combined loss or the requested prefix on every incoming path. A [restored prefix](restoredprefix_test.go) may cover elements previously visible at the same base. The graph keeps the minimum retained extent separately from the current length. A change of base or a capacity clip invalidates the earlier extent. Indexing and suffix operations still require the current length. The [audit](cursoraudit.go) checks the two offsets separately, since equal lengths can refer to different bytes.

[Saving a header](viewstorage_test.go) preserves its backing allocation as the cursor moves. Offsets based on different versions of a parameter may describe the same element. For example, after `old := p[1:2:2]` and `p = p[1:]`, both `old[0]` and `p[0]` refer to the same byte. A saved view of a moving parameter reserves the whole input for overlap checks. The checker discards the result length guarantee if any header on the return path can move. Replacing the backing array or choosing another source breaks the storage proof.

An [ordered interval](orderedwindow.go) can also cross a package or generic call boundary. A leading `_ = s[i:j:len(s)]` establishes the required order. The exported summary names the source, low and high parameters. Each caller must prove `0 <= i <= j <= len(s)` through known lengths, relative offsets or dominating comparisons. A forwarding function can reorder the parameters. A two-index check can reach into spare capacity and supplies no such guarantee.

For an in-place edit such as `s = append(s[:i], s[j:]...)`, the suffix has exactly `len(s)-j` elements. When the checker proves the interval, an overlapping copy followed by a prefix update preserves the backing array. The original header must reach each use of the input bounds on every incoming path. A saved length may still delimit a tail to clear after shortening the prefix. This proves the edit stays within the original elements. It gives no lower bound on the new length. The [audit](orderedwindow_internal_test.go) repeats the proof after escape analysis.

A call such as `s = slices.Delete(s, i, j)` binds a fresh header to the returned borrow. The original allocation keeps its drop obligation and other copies of its header retain their length. The [binding pass](viewresult.go) can split an unaddressed, uncaptured local or parameter within a block if no subsequent use crosses the join. [Tests](orderedwindow_test.go) cover forwarding, empty intervals, stale bounds and saved aliases. Growth, loop-carried rebindings and arbitrary changes of storage require separate proofs.

A function may also own unrelated scratch buffers. The compiler [evaluates computed views](viewresult.go) before cleanup and stages the remaining scalar results together. The [frame audit](fixedaudit.go) permits only nil or a checked header rooted in the inferred input to supply a slice after cleanup. [Mapping traces](fixedslice_linux_amd64_test.go) check that an early return and a normal return both release the scratch storage while the input remains live in the caller.

A declaration such as `field, ok := split(buf[:n])` can pass a temporary window as the first data operand. The compiler gives the window a local name at that statement. It verifies the tuple and the original call, then checks the window as an ordinary loan. No earlier effectful operand can cross the new declaration.

A runtime projection normally has no minimum length. If every return removes at most `k` elements from the two ends combined, the result keeps at least `max(0, len(s)-k)` elements. For example, a helper that returns either `s[1:]` or `s[:len(s)-2]` guarantees at least one element for a three-element input. A nil result, a fixed prefix or an unknown offset on any return invalidates this length proof. A [checked wrapper](dynamicview_test.go) can forward it across packages. The checker adds the worst-case losses along a chain. An intermediate split with no per-result length guarantee ends that proof.

A [full slice](window.go) can also limit capacity relative to the same length. In `s[1:len(s)-2:len(s)-1]`, the two final offsets leave one element of spare capacity. The compiler checks the order of all three indices before using that fact locally. A caller of a helper returning this slice can rely only on its minimum length.

The compiler retains element coordinates only for a zero trim, as in `slices.Clip`. Otherwise the result conservatively borrows the full root. Neither guarantee implies spare capacity. The [post-escape audit](fixedaudit.go) reconstructs the caller, callee, dictionary, source and destination or forwarding return. It also verifies the original storage in [functions with mixed allocations](dynamicview_test.go). An optimized build can replace an exact capacity clamp with a full slice expression after these checks. The [code generation test](genericview_test.go) keeps effectful and explicitly non-inlined calls intact.

### In-place filtering

```go
func keep(s []int, min int) []int {
	n := 0
	for _, v := range s {
		if v >= min {
			s[n] = v
			n++
		}
	}
	clear(s[n:])
	return s[:n]
}
```

The [filter proof](filter.go) checks that the write cursor cannot overtake the reader. At the store the cursor must be below the length. After the loop it may equal the length. This also works when the scan starts just after a match, as in `slices.DeleteFunc`. The actual search code must return a range key of the input or the failure value −1. For `slices.Compact` and `slices.CompactFunc` the inner scan operates on a suffix. The outer loop cannot resume after the inner scan changes the write cursor.

Bind the result to a fresh local. Its source still owns the backing storage. Growing the owner during a live borrow is rejected when growth might release that storage. The [tests](filter_test.go) cover nil and non-nil empty inputs, capacity, comparison counts, zeroed tails, mutation across two package boundaries and two simultaneous workers.

The [archive contract](summary.go) in version 153 records the source index of a dynamic slice or substring result. A dynamic slice result can also carry a proof that only the returned headers can expose spare capacity. The compiler checks the signature, index and effects at import. It derives the source on each [specialized body](dynamicview_test.go) after inserting dictionary and capture arguments. The [allocation ledger](ledger_linux_amd64_test.go) checks that a temporary argument can be reclaimed while the returned view still refers to the correct allocation.

### Spare capacity through calls

Converting a string to a byte slice may produce a different capacity under ownership lowering. A parser can still take `b := []byte(line)`, trim it and split it into fields. The [body check](viewcapacity.go) accounts for each slice use. Slicing within the visible length and calling a length-only reader preserves the guarantee. An operation justified only by the capacity of the backing array cannot establish it.

The compiler records the original assignments before lowering adds cleanup operations. After proving the callee bounds it links each returned header to the source argument in the [capacity analysis](slicecap.go). Reading the capacity of either half of a split can therefore disallow the original conversion, even across package boundaries. A different slice passed to the same call keeps its own capacity. The [tests](dynamicview_test.go) include a previously compiled caller whose dependency changes to inspect spare capacity.

### Splitting a view

A [checked split](viewtuple.go) can return borrowed slices interleaved with scalar values and small pointer-free records or arrays. For example, a [generic parser](viewtuple_test.go) returns a count, the first field, a status flag, the second field and the remaining input. The checker tracks the source of each header by its result position, including when the caller discards earlier fields. Each slice must be nil, the original input or a bounded projection of the same inferred slice parameter. The caller uses a short declaration with fresh slice destinations or blanks. The source can be an unchanged parameter, a local buffer, a checked heap allocation or an earlier view. An ordinary or generic helper can forward all results of one checked call in order when the borrowed headers lead to one incoming parameter. Read and write checks account for the entire backing buffer. Two results can overlap through spare capacity even when their lengths cover distinct bytes.

A slice result can have a name when every return supplies it explicitly and the body leaves its result slot untouched. A tuple may return the result of a [view call](viewresult.go) directly in a slice position. The callee may receive a bounded window of the original input when it checks its own bounds. The compiler checks each window in place and includes both projections when calculating how much of the input can be removed. After escape analysis it verifies the source, the return operands and the window bounds again.

[bytes.Cut, CutLast, CutPrefix and CutSuffix](../../../../bytes/ownership_cut.go) preserve the ordinary nil, length and capacity results. [strings.CutLast](../../../../strings/ownership_cut.go) returns borrowed substrings. The [field parser](testdata/bench/fields/main.go) splits the suffix of a previous split without allocating storage for the fields.

The [byte trim functions](../../../../bytes/ownership_trim.go) use this contract to return mutable subslices without copying. Prefix and suffix mismatches return the original input. Trimming all leading bytes returns nil, while trimming only from the right preserves the capacity of a non-nil slice. [Shared routines](../../../../internal/byteview/trim.go) locate UTF-8 boundaries in string and byte inputs, including malformed sequences.

[Recovery](bounds.go) checks multiple indexed reads, integer divisions, remainders and shifts in a single expression. With a proven recovery path, a guard can protect an assignment, a return or an `if` condition. For simultaneous assignments to names, all right sides must succeed before any store. A failed return leaves named results available to deferred handlers with their previous values. Each operand of `&&` and `||` carries its own guards so a skipped operand cannot cause a panic.

A [call statement](argumentfault_test.go) can also evaluate a group of checked arguments. For example, a zero divisor in `println("value", 42/d)` must prevent all output from that call. The same rule applies to a direct call without results. The compiler checks every argument before it guards the group. An effectful operand could change a previously checked divisor or index, so a partial proof cannot authorize the call. The failure edge runs [cleanup](argumentfault_linux_amd64_test.go) before returning to a recovering caller. Argument checks do not cover goroutine launches or deferred registration.

With [effectful slice bounds](argumentorder_test.go), the compiler follows Go's [expression ordering](../walk/order.go). In `show(a[:i], step(&i))`, a bad slice prevents the call to `step`. In `println(a[i], step(&i))`, the ordinary index reads the updated `i`. Within a slice, a computed lower bound is evaluated before a call in the upper bound. A bare name stays on the slice until the bounds have been evaluated. A named assignment uses the same rule. Calls in a bound execute once, including on the [failure path](argumentfault_linux_amd64_test.go).

The [operand planner](operandorder.go) records evaluation points before editing any expression. It stages the checked header for a direct slice argument or its length or capacity when argument effects require it. The usual loan and cleanup checks apply to that header. The planner discards an incomplete group if the slice base is effectful or a hidden initializer could change the order.

If an [argument returns a failure signal](unwindvalue.go), the caller checks that signal before evaluating the next call. The same rule applies across a package boundary. For example, in `println("sum", first()+count(n)+last())`, a size failure inside `count` preserves the effects of `first` and skips both `last` and the outer print. The final audit checks that each use of a fallible result has a matching failure edge.

The [slice checks](expressionfault_test.go) compare full-width bounds before narrowing. A two-index slice can extend to capacity with an explicit upper bound. An omitted upper bound uses length. A three-index slice must satisfy `0 <= low <= high <= max <= cap(s)`. A guard may repeat pure integer offsets such as `len(s)-1`. Calls and other effects cannot be repeated. The [release tests](expressionfault_linux_amd64_test.go) trace successful and failed expressions.

[Bounds inference](extent.go) carries length comparisons into both arms of an `if` and past an unconditional exit from one arm at function scope. A string requires a stable header. A fresh, unchanged range index proves access to its original container. A numeric trip count also works for arrays or slices with a proven minimum length. The [tests](bounds_test.go) include shorter views of the same backing array, assignments through nested loops and an index passed by address.

An [indexed pointer store](store.go) can also unwind after a partial assignment. The compiler evaluates all fresh results in order before committing any store. A failure during an acquisition leaves all original destinations intact. A later bounds failure preserves earlier stores, and an already completed receive stays committed. A recovery handler can read both the new value of a local pointer and the original value held by a private array or slice. The old value remains live until the handler finishes.

This lowering requires the final statement immediately after an unconditional recovery handler. An index can be a constant or an unchanged integer local or parameter. For a positional literal, one indexed destination is allowed and its original pointees can be observed only on failure. For a zero array or a fixed, zero-filled slice of up to 64 pointers, the handler can compare constant slots to nil even after several indexed stores. A [guarded read](storeload.go) can observe the latest stored scalar when all sources return fresh pointers and the scalar array fits in 128 bytes. Short-circuit conditions and the two arms of an if statement carry separate facts about non-nil slots. The compiler updates the scalar copy only after the index check succeeds. An unguarded dereference is rejected. Each successful assignment sets one bit. The bits record which elements are non-nil. Each payload keeps its own cleanup slot, including when a later store overwrites the same element. A private receive requires a queued owner, a single receiving case or direct assignment, and no competing user. [Ordering and rejection tests](store_test.go) and [allocation traces](store_linux_amd64_test.go) cover both phases. General dynamic pointer stores remain open.

A local [slice literal](literal_test.go) can initialize a private array with positional or keyed values. Pointer-free elements can include nested arrays and structs. Initializers run in source order and holes have the zero value. Initial capacity equals length. The array must fit on the stack. A self-append that outgrows the initial array uses the same allocation record and exit cleanup as a slice initialized by `make`. A borrowed element cannot outlive that storage.

### Allocating and borrowing slice elements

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

The [worker progress check](counter.go) also accepts constant strides when every update fits the counter type. A changing length or capacity supplies a range on each trip. Increasing counters need room above the largest possible bound and decreasing counters need room below the smallest. The compiler uses the same checked arithmetic as for allocation counts. This proves termination without removing a bounds check. In the [concurrent decoder](unwindslice_linux_amd64_test.go), a stride of two must still let the final read panic on odd input. The caller recovers after the decoder releases both partial arrays. A zero run instead returns those arrays to the caller with an error.

A [forward scan](scanstep.go) can take extra constant steps within the loop body. The loop header must establish `0 <= i && i < len(s)` on entry, and the step at the end must be `i++`. A test such as `i+1 < len(s)` proves one additional element exists. For wider advances, `i < len(s)-k` avoids wrapping the index in the test itself. The checker takes the smallest guaranteed distance at each control-flow join. Each extra advance must fit that distance and consumes the proof, including on a nested backedge. The next unconditional unit step can then reach the end without overflowing. [Tests](induction_test.go) cover short-circuit conditions, the wrong header, stale checks, nested repetition, early exits and multiple step widths.

The [transform workload](testdata/bench/transform/main.go) processes 8,192 groups of 1,024 elements. It allocates a slice, writes through element borrows, reverses the result and checks a weighted sum. Each run used 51 alternating samples per mode pinned to one CPU on Linux/amd64 v1. Peak memory is sampled from the process high-water mark. The first run overlapped two compiler suites. The second followed their completion.

| Run | Mode | Median compiler ms | Median wall ms | p95 wall ms | Median CPU ms | Median peak KiB | Elements/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| [Concurrent tests](testdata/bench/results/linux-amd64-v14-transform-loaded.json) | Ordinary | 15.57 | 24.52 | 29.74 | 20.75 | 6,404 | 342,054,925 |
| Concurrent tests | Ownership | 16.15 | 21.38 | 31.37 | 18.33 | 48 | 392,410,687 |
| [After tests](testdata/bench/results/linux-amd64-v14-transform.json) | Ordinary | 11.49 | 15.57 | 34.89 | 13.87 | 6,488 | 538,755,850 |
| After tests | Ownership | 11.06 | 15.04 | 18.52 | 13.50 | 48 | 557,723,229 |

Median wall time and CPU time fell in both runs. The direction of the change in tail latency and compiler time depended on the run. These samples cannot establish a consistent improvement for those metrics.

### Searching a slice

A [search helper](lengthresult.go) can return the first or last matching range key. The compiler follows copies to each return through branches, breaks and loop backedges. The path that skips the loop must also supply a valid result. A key from a string range measures bytes, even for malformed UTF-8. An element value carries no such bound.

The caller can use a nonnegative result as an endpoint on the same input. The [capacity check](capacitywindow.go) uses this proof when a conversion can change spare capacity. Reading the prefix length is safe. Observing its capacity or passing it to a helper that could do so still fails the check. See the [cross-package tests](lengthresult_test.go).

```go
i, found := slices.BinarySearch(sorted, target)
```

The [search proof](bisection.go) checks an interval that starts at zero and ends at the length of a stable slice. Under `lo < hi`, the midpoint `int(uint(lo+hi) >> 1)` lies in the half-open interval even when signed addition wraps. Each continuing path must set `lo = mid+1` or `hi = mid`. The result index stays nonnegative, so a final `lo < len(s)` can protect the read at the insertion point. A local copy of the length can supply that bound while both the copy and the header remain unchanged.

The same interval proof covers `lo + (hi-lo)>>1`. Subtraction cannot underflow while `lo < hi`, and adding half the distance cannot reach `hi`. A local call can pass the nonnegative lower bound to an immutable result binding. The caller must still prove the upper bound against the header it actually indexes.

For a [grouped lookup](extent.go), clearing bits of an in-range nonnegative index cannot increase it. Setting or toggling bits needs a stronger proof. If a frozen table has a multiple of four entries, for example, the low two bits can change without leaving the current group. A minimum length alone cannot establish alignment. The compiler follows immutable copies of the table header and checks the write effects of local generic bodies, including any nested calls. The generic body cannot assume the length of a particular caller's table.

This proof does not require a sorted input. Sortedness determines the search result. The [worker check](../gc/compile.go) verifies progress on the final loop before it is lowered. [Tests](bisection_test.go) cover generic helpers, duplicates, empty input, arithmetic variants, mixed declarations, captured indices and backedges that skip the update.

A [result bound](component_test.go) records the input and result positions independently. A strict upper bound permits indexing or taking a suffix one past the match. A non-strict bound permits slicing only. Both operations require a nonnegative index. A caller can establish this with a guard, or the callee can prove it on every return.

For example, the second result of `utf8.DecodeRune` can delimit a prefix even when the input is empty or malformed. A range step establishes a nonempty input only on entry to the body. A successful load establishes a minimum length only on its normal successor and only for an unchanged input. Neither rule removes the bounds check on the load itself. The v157 package summary carries these facts with the exact result ordinal. A change to either bound invalidates stale callers.

The [cursor checks](cursorbounds_test.go) compose these facts across a loop. For `i += width`, the incoming `i` must be in `[0, len(p)]` and the width must be in `[0, len(p[i:])]`. Both operands must refer to the same input and cursor position. That proves the sum fits in an int and stays within the input. A copy of the initial cursor can serve as a lower endpoint until that copy changes. Zero width is safe for this arithmetic and cannot prove worker progress.

Growing a slice with `p = append(p, ...)` preserves numerical bounds such as `0 <= i && i <= len(p)`. A read can use `p[i:]` again after growth and advance by the verified count. [These checks](savedlength_test.go) still reject a shortened header or a change to the cursor that invalidates the bound. An append cannot carry a borrow into new storage or establish progress for an unbounded loop.

A [reverse scan](testdata/tac/main.go) can start at the input length and save an upper endpoint before decrementing. For `p[i-1]`, every path to the access must prove `0 < i <= len(p)`. This also proves that subtracting one stays in range. For `p[lo:hi]`, the [solver](reaching.go) can follow either cursor back to the point where the endpoints were equal. It checks that the moving endpoint advanced or retreated in the right direction and the saved endpoint did not change. Each direction must prove the entire window independently. The [tests](reversecursor_linux_amd64_test.go) include nested loops, changed headers, skipped checks and simultaneous assignments.

A [worker loop](cursorprogress.go) additionally needs a positive width on every backedge when the suffix is nonempty. The v158 summary distinguishes this from a width that is only nonnegative. The compiler follows all paths reachable with nonempty input, including paths whose conditions it cannot classify. It rechecks one iteration of the final loop in isolation so a width from a previous iteration cannot satisfy a skipped decode. See the [progress tests](cursorprogress_test.go).

Cursor advances, shrinking slices and scheduling checks share a [single iteration graph](progress.go). A continue goes through the post statement, while a break or return owes no further progress. Every path back to the condition must cross a checked step. Multiple advances in the body are safe when each reads a width from its own suffix. The first must consume a nonempty prefix. A later step can return zero at the end. A stale width, a bypass or a write to the scanned header prevents this proof.

This permits the original [bufio.ScanWords](../../../../bufio/scan.go) to return the bytes between its two cursors, including on malformed UTF-8 input. It does not establish a contract for an arbitrary split function or a complete Scanner.

### Cloning and comparing slices

[bytes.Replace and bytes.ReplaceAll](../../../../bytes/ownership.go) return fresh arrays, including when no replacement matches. They share a [byte-oriented implementation](../../../../internal/byteview/replace.go) with the corresponding string functions. An empty pattern matches UTF-8 boundaries. Invalid encodings are preserved byte for byte. The compiler permits synchronous string arguments to a slice producer, with the same non-retention checks as other direct borrowers. A [comparison against ordinary Go](bytesreplace_test.go) checks nilness, aliases, limits and the contents after clearing the input arrays.

[bytes.Clone](../../../../bytes/ownership.go) preserves the difference between a nil and a non-nil empty slice. [strings.Clone and strings.Repeat](../../../../strings/ownership.go) return independently owned nonempty results. A nonempty string clone fills a fresh buffer of exactly the requested length. The result can take the entire buffer, including a run of pooled pages. This preserves its independent lifetime without another copy. A repeat count must be provably nonnegative and the byte length times the count must fit in an int. The [checker](rangecontract.go) records the two argument positions, tracks them through direct wrappers and verifies them at the lowered call. A literal supplies its exact length. For an unknown length the checker uses the maximum size of a checked allocation. It can reject valid calls with an insufficiently bounded count.

A local declaration can copy a slice with `b := append([]byte(nil), a...)`, `b := append([]byte{}, a...)` or `b := slices.Clone(a)`. The first form gives nil for empty input. The second gives a non-nil empty slice. The third preserves the distinction. The input and output can subsequently change independently. Elements may be integers, booleans or pointer-free records and arrays occupying 1 through 128 bytes. Cloning pointer elements would require a separate decision about ownership of each referent.

A conversion such as `p := Data(b)` for `type Data []byte` copies a header and keeps the same backing array. Only a [proven nil operand](slice.go) can initialize an empty owner through a conversion. A direct conversion of a named local or parameter can [borrow its header](frameview.go) when the element type is identical. The borrow keeps the source capacity and any existing bounds. A later append to the source must preserve the borrowed generation through the last read, including reads through a second conversion. The converted header cannot acquire its own release obligation. The [capacity check](slicecap.go) runs after splitting local records so it also sees copies stored in fields.

If a slice variable can select different arrays, the compiler follows every header assignment back to its source, including loop backedges. It tracks capacity observations separately from calls that can change stack placement. For example, selecting between two byte slices made from strings can still allow element reads and writes. Asking for the capacity of the selected slice would expose the lowering. A three-index slice with its maximum set to the current length breaks that capacity dependency.

The [compiler](clone.go) checks the body of a clone helper, including any nil guard. A fresh result borrows its input just for the call. The summary must match the signature and certify a read-only parameter. The caller acquires the full capacity of a nonempty result and releases it through the same record used for later growth. [Verifier tests](fixedaudit_test.go) vary the guard, base, width and capacity. [Mapping traces](clone_linux_amd64_test.go) check releases after a loop restart and an early return.

A [growing slice](../../../../runtime/ownership_linux_amd64.go) exposes only whole elements. The runtime records the entire reserved byte range separately for release. A returned clone carries only a slice header, so it allocates exactly the reported capacity in whole elements. For example, a clone of 21,844 three-byte elements fits a 65,536-byte size class. It reports capacity 21,845 and the caller releases 65,535 bytes. [Tests](aggappend_test.go) compare capacity changes against ordinary Go under matching optimization flags. They also exercise self-append, partially overlapping sources, and a last element read during reallocation.

A comparison can establish that one stable slice is at least as long as another. A range index for the shorter slice then applies to both. [Equality lowering](sliceequal.go) preserves the length check and uses Go's memory comparison only for a complete integer or Boolean equality loop with no other effects. [Tests](clone_test.go) check nil and empty inputs, different element widths, early exits and counters in the loop body.

The [clone workload](testdata/bench/clone/main.go) clones 4,096 bytes, checks equality, changes the first byte and checks inequality, 4,096 times. The table counts source bytes cloned per second. Measurements include process startup, with 51 alternating runs per mode pinned to one CPU on Linux/amd64 v1. Compilation time covers the main package with dependency archives already built.

| Workload | Mode | Median compiler ms | Median wall ms | p95 wall ms | Median CPU ms | Median peak KiB | Bytes/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| [Clone](testdata/bench/results/linux-amd64-v14-clone.json) | Ordinary | 13.31 | 11.01 | 19.59 | 9.47 | 6,444 | 1,523,434,272 |
| Clone | Ownership | 12.03 | 1.46 | 1.66 | 0.74 | 52 | 11,484,125,270 |

The comparison loop accounts for much of the difference. Before bulk equality lowering, a separate run measured 11.42 ms checked and 10.36 ms ordinary. These timings cannot isolate the cost of reclamation or predict results for other workloads.

### Owning a collection of slices

A [private slice of slices](rows.go) can collect independent copies of
temporary data. For example, each call to a buffered reader can overwrite
the bytes returned by the preceding call. The [TCP relay](testdata/tcpbench/collect.go)
keeps a complete record alive across reads and writes it after finding
a delimiter or reaching EOF.

```go
var parts [][]byte
for {
	part, err := r.ReadSlice('\n')
	parts = append(parts, bytes.Clone(part))
	if err == nil || err == io.EOF {
		break
	}
	if err != bufio.ErrBufferFull {
		return err
	}
}
```

A function or method can return the collection alongside another
collection, a scalar, a borrowed slice or an error. For a closed build
graph, the [compiler](collectionresult.go) can also import the typed
body of a collection builder. The archive supplies no callable entry
or trusted lifetime facts. The caller needs a direct call with fresh
bindings. The compiler places each owner in the caller's frame before
specializing calls on the receiver.

Every structured exit must identify the same distinct root for each
owning result. A named output starts at zero on each invocation.
On a single exit, a local buffer can use its destination throughout
construction. A leading string conversion or call must run before
the remaining plain reads. Recursive expansion, competing writes to
the destination and a choice between owning roots still need proofs.

A [record method](recordaccess.go) can update several existing
locals in a single assignment. Snapshot the results before committing
stores from left to right, including repeated destinations. A private
named slice result may reuse a local only if the call cannot observe
its old value and every path overwrites the output before reading it
or returning. A replacement window invalidates earlier length facts.

For example, [buffered input](placement_linux_amd64_test.go) can
select a different window into a reader's storage on each refill.
Clones of completed fragments belong to the outer slice. On normal
and exceptional exits, [frame verification](fixedaudit.go) requires
element destruction immediately before backing storage release.
The independent result buffer has its own cleanup obligation. In
`i += copy(dst[i:], src)`, the copy advances by at most
`len(dst)-i` once the incoming offset is in bounds. This proves the
next offset is valid. It does not bound the total size requested
before the loop. An unproved allocation size still requires a
checked failure path.

A separate [size proof](rowcount.go) tracks an accumulator initialized
to zero. Each addition can count the length of an independent clone
committed to the same collection. The checker reconstructs the source
from the append and checks the incoming edges of the addition. It can
also use a saved length from immediately before the append. A join
that bypasses the append cannot reuse that addition on every trip.
Draining or replacing the collection invalidates the running proof.
An independently saved count keeps its bound until overwritten.

The bound uses storage, so it needs no limit on loop iterations.
On Linux/amd64, fresh nonempty clones occupy distinct bytes in the
runtime pools or in unhinted mappings. Linux keeps those mappings in
the [low 47 bits](https://docs.kernel.org/arch/x86/x86_64/5level-paging.html).
One additional window may overlap a row. Its backing capacity must
fit independently in the remaining byte budget on every origin.
A remapped growing slice cannot supply that bound. The output elements
must be no wider than the inputs. This proof applies to the checked
Linux/amd64 allocator and must be reassessed for other targets or
changes to clone allocation.

The [reader tests](rowcount_linux_amd64_test.go) exercise both
`make` and builder reservations without a recovery handler.
Cancellation during a read can require two adjacent releases.
The guard checks their shape, then the frame audit checks the owner,
allocation record and order against the obligations at that exit.

The outer header starts empty and may reserve stack space. Each committed
element owns a complete allocation of pointer-free elements or an empty
slice without storage. The compiler verifies the clone contract through
the function summary. It also recognizes an append to an empty slice
literal or nil slice with a spread operand. Moving a named clone into
the immediately following append requires checking every use of the
name. A later length read uses a saved length from before the transfer,
even if the input has since changed.

Indexing and range lend a row for a length read, bulk copy, spread
append or checked string conversion. A comparison can borrow the bytes
for the duration of the operation. A surviving string gets a separate
snapshot. For a loop with a proven first iteration, a direct append
before any jump can establish a nonempty private header after the loop.
The [bounds check](extent.go) inspects the whole loop for other uses
that could shorten the slice.

Growth moves the initialized headers to the new backing array. On
retirement the [runtime](../../../../runtime/ownership_linux_amd64.go)
clears those headers in reverse order and releases each allocation using
its capacity and element width. The [post-escape audit](rowaudit.go)
checks the acquisitions and consumers again. The [flow audit](pointersliceaudit.go)
requires element release immediately before backing release on each
exit. The [allocation ledger](rows_linux_amd64_test.go) checks repeated
batches and early returns.

Replacing or deleting rows, retaining a borrowed row and growing the
collection while ranging over it remain unsupported. A function that
returns owned fragments together with a borrowed final window also needs
a cross-call lifetime contract.

### Bulk operations on slices

A [bulk operation](slice.go) borrows its operands for the operation. Go permits overlapping ranges inside a single `copy`. A function writing through its destination must still obtain an exclusive borrow from its caller. The [write summary](effects.go) crosses package boundaries. An immutable string can supply bytes to `copy` or `append`. [Release checks](fixedaudit.go) enforce reverse acquisition order when a function holds both an owned string and a slice returned by a factory.

When `append(s, src...)` reuses capacity, [the runtime](../../../../runtime/ownership_linux_amd64.go) uses Go's overlap-safe memory move. If growth would invalidate the source, it retains the old allocation until the copy finishes. This can temporarily require both allocations. The source can include elements beyond `len(s)`. [Tests](slice_test.go) cover all 196 combinations of length and source interval in a six-byte buffer. [Mapping traces](worker_slice_linux_amd64_test.go) check the lifetime of both allocations when main returns with a worker suspended.

[Two-index slices](window.go) can measure either endpoint from the end of the same local header. For example, a guard that proves `len(s) >= 3` allows `s[1:len(s)-2]` and `s[len(s)-3:len(s)-1]`. The second view always has length two. A slice retains its remaining capacity. A substring cannot be extended beyond its new length. The proof requires constant distances and never adds them, since their sum could overflow.

[Length checks](extent.go) follow each comparison required by a true conjunction or a false disjunction. A range index can prove access when the slice is shortened after the loop. Shortening it inside the loop invalidates that inference. [Fuzzing](extent_test.go) compares inferred lower bounds against independently evaluated conditions.

The [bulk benchmark](testdata/bench/bulk/main.go) copies and clears 512 MiB in total using 8 KiB buffers. The [spread benchmark](testdata/bench/spread/main.go) appends 16 MiB in total, including a self-append in each iteration. The table reports 51 alternating process samples per mode, pinned to one CPU on a Linux/amd64 v1 build. Time includes startup. Throughput counts bytes appended or copied and cleared.

| Workload | Mode | Median compiler ms | Median wall ms | p95 wall ms | Median CPU ms | Median peak KiB | Bytes/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| [Bulk](testdata/bench/results/linux-amd64-v14-bulk.json) | Ordinary | 10.62 | 7.95 | 9.83 | 6.84 | 1,680 | 67,508,769,057 |
| Bulk | Ownership | 10.19 | 6.19 | 7.11 | 5.30 | 52 | 86,679,727,043 |
| [Spread](testdata/bench/results/linux-amd64-v14-spread.json) | Ordinary | 12.60 | 14.79 | 22.24 | 13.04 | 6,612 | 1,134,190,513 |
| Spread | Ownership | 12.02 | 12.61 | 20.89 | 11.22 | 176 | 1,330,363,439 |

The first checked bulk run took 9.19 ms at the median. [Startup](../../../../runtime/ownership_g0_amd64.h) now detects ERMS and checks AVX and OS vector state before enabling accelerated moves. [Tests](cpu_linux_amd64_test.go) simulate missing OSXSAVE and missing YMM support. Results depend on the processor and memory hierarchy. Reproduce each run with the benchmark command below using `bulk` or `spread`.

### Borrowing and slice growth measurements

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

### Reusing adjacent pool pages

A slice allocated by `ownershipMakeSlice` can claim two through sixteen consecutive 8 KiB pages from the existing 512 KiB pool. The 128 KiB limit leaves room for four maximum-size claims in an empty pool. The first marker records the requested byte count and the interior markers prevent partial releases. A single bitmap update claims the run before zeroing. The caller sees only the requested capacity. If no run fits, the slice gets a private mapping.

An append can first enter the pool with a reserve of eight pages. A larger initial append goes directly to a private mapping. An existing pooled slice can grow to a run of up to sixteen pages. Above eight pages it claims only the rounded allocation size. Both arrays must fit until the runtime copies the live elements. If the pool is fragmented or full, the runtime maps exactly the rounded size. It records the full reservation only after a successful claim. Only a private mapping can be resized by the kernel. The [allocation ledger](ledger_linux_amd64_test.go) checks both paths, including interrupted appends. The [worker tests](worker_slice_linux_amd64_test.go) check overlapping appends and cancellation for both pooled and mapped arrays.

The [pool tests](../../../../runtime/ownership_linux_amd64_test.go) check every placement from two through sixteen pages, malformed releases, cross-worker reuse and contention with single pages. The [compiled programs](sized_linux_amd64_test.go) check occupancy, fallback and cleanup at the size boundaries. They also fill the pool with temporary arguments, force a fifth argument into a mapping and repeat the call after recovery.

| Workload | Mode | Compile ms | Elapsed ms | P95 ms | CPU ms | Peak RSS KiB | Operations/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| [Append](testdata/bench/results/linux-amd64-span-append.json) | Ordinary | 9.92 | 9.59 | 12.68 | 8.24 | 6,612 | 218,667,400 |
| Append | Ownership | 10.03 | 3.25 | 3.99 | 2.37 | 108 | 645,077,466 |
| [Worker append](testdata/bench/results/linux-amd64-span-workerappend.json) | Ordinary | 11.42 | 31.97 | 47.83 | 29.27 | 5,920 | 6,256,577 |
| Worker append | Ownership | 11.75 | 12.97 | 15.86 | 11.61 | 916 | 15,417,483 |

The same harness ran 101 samples of `append` and 51 of `workerappend`. The latter exchanges 100,000 values and their accumulated lengths through a channel. The append workload needed no mappings after this change. Its sampled peak rose from 72 to 108 KiB, and both checked workloads took slightly longer to compile than their ordinary counterparts in this run. [Pool tests](../../../../runtime/ownership_linux_amd64_test.go) · [Mapping and failure tests](slice_linux_test.go)

## Independent ownership of local fields and entries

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

A [whole value move](recordvalue_test.go) transfers the remaining ownership of a local struct or array. For example, `v := rows[2]` leaves the other rows accessible. An uninitialized path and a path that was moved out cannot supply an owner. An omitted scalar in a fresh record still has its Go zero value. [Simultaneous moves](recordassign.go) may also displace owners. The compiler snapshots the sources and any pointer dereferences on the left before applying stores from left to right. For example, `old, p, p.next = p, q, r` assigns `r` to the outgoing parent now held in `old`. The child previously at that location is retired after the stores. [Trace tests](aggregate_linux_amd64_test.go) cover both saving and discarding the parent. A synthetic retirement alone does not force a local allocation onto the heap.

For a parallel assignment the compiler can also [stage fresh record literals](recordassign.go). It builds each new tree in evaluation order. A panic before the first store rolls back the completed acquisitions. Repeated destinations commit left to right. An intermediate owner displaced by the next store is retired exactly once, even when it came from a fresh literal. A pointer and one of its children can move to different destinations. In `q, r = p, p.left`, the path `q.left` then lacks an owner until another store supplies one. The [forest model](recordvalue_internal_test.go) checks parent links and the complete set of retired nodes.

For [assignments inside branches and loops](recordstore.go), each inline path keeps one slot across all predecessors. The compiler stages literal operands in evaluation order, before any destination changes. The slots initialized so far participate in ordinary panic cleanup. For moves, the compiler waits until it has seen the entire control statement. A field first written later in a loop can supply an earlier assignment on the next trip. It propagates materialized paths along the transfers until no new slot is needed. An [independent reachability comparison](recordstore_internal_test.go) checks both missing and excess slots for sparse nested arrays.

In `a, b = b, Row{p: cell(*a.p + 1)}`, the call sees the incoming `a`. After all arguments succeed, the compiler emits a parallel assignment for each kind of owner. Only the displaced owner needs an immediate release. Scalar fields can move together separately because those stores neither call code nor alter pointer slots. [Rotations and joins](recordjoin_test.go) support inline records with scalar, owned pointer and owned slice leaves, including generic instantiations. A slot reservation alone never authorizes a read. The usual flow and replacement checks enforce initialization, live loans and the loop invariant. A previously moved child or a move requiring unchecked header aliases is rejected. [Release traces](recordstore_linux_amd64_test.go) cover replacement, partial initialization and failure after a prior successful iteration.

A [slice field](recordbuffer_linux_amd64_test.go) moves with its backing storage. The ordinary slice transfer pass breaks cycles between promoted fields just as it does between local variables. A receive temporary or a call result cannot serve as a promoted field. Existing checks on saved headers, ranges, capacity and indexing still apply after a move.

For a [pointer rotation](framerotation.go) in a frame with both pointers and buffers, the compiler preserves the simultaneous assignment through escape analysis. The independent audit requires a permutation of live, freshly acquired slots with interchangeable types and release sizes. Direct reads and writes through a slot remain valid. A retained address, an unverified reassignment or a transfer after a release fails the audit. Every slot still owes one release on exit.

The important distinction in [rustc's drop elaboration](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_transform/src/elaborate_drops.rs#L159-L190) is that initialization can differ between a parent and its children. For these straight-line Go assignments the compiler already knows the remaining children of each moved record. It can retire those paths directly. Simultaneous assignments still wait for every right-hand operand to succeed.

A [pointer rotation](recordjoin_test.go) such as `if swap { p, q = q, p }` can exchange the contents of two private records when the address of neither object is observable. The [planner](recordstore.go) follows pointer edges iteratively. It checks that the same objects occur once each on both sides, including nested pointers, and that all destinations are disjoint. A missing pointer, an exposed field address, a surviving borrow, or an assignment through an overlapping parent prevents this lowering. The compiler still checks the leaf transfers and the cleanup of each individual generation.

[Short declarations](recordassign_test.go) can create multiple local records, split a parent from its children, or replace an existing root. In `old, v := v, w`, only `old` is new. The [declaration checks](declarations.go) match new names to their compiler declarations in order. The planner reads the old roots until every operand is ready. A panic during initialization unwinds the staged owners. A [saved deferred argument](retirement_linux_amd64_test.go) keeps its original allocation through the deferred call. Direct moves still require a common lexical scope. A record used as an addressable method receiver keeps its identity.

For an inline struct in `v, v.left = w, q`, the second store updates the incoming value of `v`. Reversing the stores updates the outgoing value. The [planner](recordassign.go) resolves each inline projection against the preceding stores, including constant array indices. A move such as `w, q = v, v.left` leaves a hole at `w.left` until that path is initialized again. The checker rejects reads through holes, repeated sources and final cycles. An [independent model](recordvalue_internal_test.go) checks the resulting paths and retirement order. [Release traces](aggregate_linux_amd64_test.go) also cover interrupted evaluation.

A [generic record](recordassign_test.go) initialized by `new(R[T])` can use the same move paths when the hidden type lookup is an in-bounds, side-effect-free load from the function's own dictionary. The compiler rejects relocation if an address could expose the difference between the original and destination slots.

The [index analysis](indexname.go) can bound a fixed-array access through an immutable local such as `i := (v & 255) >> 1`. The mask clears the sign bit and the shift leaves a maximum of 127. The original expression is evaluated once.

When a local record's identity is never observed, [field promotion](aggregate.go) represents each accessed field or constant array index with a separate local. The compiler follows allocations in the source and keeps a sparse table of paths. It never recursively expands a type or allocates a compiler table proportional to the array length. A pointer to another record needs a dominating allocation. Moving the pointer to a subtree preserves its existing leaf slots, outstanding borrows and drop order. An unconditional assignment within the record's declaring block can move it to a new local, a previously moved local or an empty field or constant array position. A moved path needs a fresh initialization before use. The compiler checks literal operands before publishing the replacement. Whole-record aliases, cycles, variable array indices and slicing an array of owners remain unsupported.

A [string field](recordstring_test.go) can hold static text, a borrow or an owned snapshot. Splitting a record gives an initialized field its own declaration. A conversion such as `Item{Label: string(buf)}` can acquire storage there. An omitted field starts empty. A copied header keeps its original owner live through the last use of the copy, even after replacement of the enclosing record. The [allocation tests](recordstring_linux_amd64_test.go) track ownership through replacement, child moves, parallel transfers and panic recovery.

A [parallel record assignment](recordstore.go) preserves simultaneous evaluation within each class of independent slots. The checked error representation moves both components together. Static string slots can exchange values with one another in the same assignment that rotates snapshot owners. Each set must remain separate. A borrow cannot replace an owner.

When an assignment [replaces a live subtree](aggregate_linux_amd64_test.go), the old fields remain available while the right side runs. A failure during construction unwinds the partial replacement and the original tree. For a move such as `root = root.next`, the compiler detaches the child before walking the old parent. The [drop plan](ownerslot.go) visits the remaining leaves in reverse declaration order and distinguishes transferred owners, guarded releases, growing buffers, fixed factory results and ordinary stack slots. The [post-escape check](fixedaudit.go) validates the early release of a result even when another result allocated later stays live.

```go
p := &node{left: &node{value: 1}}
q := p.left
p.left = &node{value: 2}
p.right = q
```

[Local records](recordscope_test.go) can belong to an arm, a loop body or the initializer of an `if`, `switch` or `for`. The compiler splits inner scopes first. This keeps moves of a whole subtree within its own scope and leaves accesses to an enclosing record visible for checking. An initializer lives through the whole statement. A record built inside a loop body starts fresh on each iteration. A later field initializer can panic after earlier fields acquired storage. The [ledger](discard_linux_amd64_test.go) checks that only the acquired fields are released on that path.

### Borrowing paths in a shared record graph

Two workers can reach the same counter through different fields. In the following example both paths to the counter need the same lock. After the wait the parent can use either path without the lock.

```go
type State struct { Total *int }
type Service struct { Reader, Writer *State }

s := &State{Total: new(int)}
service := Service{Reader: s, Writer: s}
var mu sync.Mutex
var wg sync.WaitGroup
for range 4 {
    wg.Go(func() {
        mu.Lock()
        *service.Writer.Total++
        mu.Unlock()
    })
}
wg.Wait()
println(*service.Reader.Total)
```

Private and joined records use the same graph when multiple paths can reach one node. For example, after `a := &Node{count: new(int)}`, `b := &Node{next: a, count: new(int)}` and `a.next = b`, both `b.next.count` and `a.count` identify one allocation. The graph records bindings between nodes. Each allocation has its own cleanup obligation, independent of the number of paths reaching it. A traversal follows the finite path written in the program. Cleanup never walks the cycle.

The private analysis recognizes named links in literals and direct stores whose source is used again. It checks the connected declarations in the function body, including parallel declarations. It requires local roots and leaves captured records to the worker analysis. General dynamic traversal, cross-scope graphs and arbitrary simultaneous moves remain open.

The [compiler](sharedrecord.go) finds the records connected to worker captures, then follows initializations and replacements in source order. It evaluates each replacement with the old bindings before installing the new ones. A pointer copy shares the original field table. Copying a struct or array preserves the current field values. An update to an inline child copies just the path to the change.

[Parallel stores](sharedstore.go) follow Go's assignment order. The [address calculation](recordassign.go) used by both exclusive and shared records separates the nearest pointer dereference from inline fields and array indices. In `p, p.Next = q, r` the second destination belongs to the original pointee of `p`. In `v, v.Next = x, r` with a struct variable `v`, the second store modifies the new copy of `x`. The compiler stages all sources with the old bindings before applying stores from left to right. It checks the outstanding loans at every destination, even when two syntactically different destinations identify the same object.

A [conditional update](sharedchoice.go) can redirect several links before the next launch. For example, the parent can swap both links when a counter crosses a threshold.

```go
if *service.Reader.Total > limit {
    service.Reader, service.Writer = service.Writer, service.Reader
}
wg.Go(func() {
    mu.Lock()
    *service.Writer.Total++
    mu.Unlock()
})
wg.Wait()
```

The compiler saves the result of the test once. Each arm starts with the incoming bindings and records writes by destination identity. A tuple reads every source and destination before publishing its writes to the next statement. A missing assignment preserves the old link. Every touched binding must be available for writing, even if the arm restores its original value.

A nested test reads the links as they stood at that point in its arm. The compiler saves the condition together with the predicate for entering its parent. For a parent reached under `active`, the two arm predicates are `taken := active && condition` and `active && !taken`. This preserves short circuit evaluation, including an else-if inside a skipped arm. When the condition itself depends on an earlier choice, both alternatives use the same saved selector. Only the selected expression runs.

All links changed by a branch refer to the same saved decision. Copying a link preserves its previous choices. The compiler follows each operand until it encounters an unresolved choice, then projects the statement with that decision fixed in each direction. Revisiting a link through a cycle reuses the decision. A later test can select a link that still depends on an earlier test. Only the original conditions run user code.

Independent selections need not multiply the number of copies of an expression. For `total = *a.Value + *b.Value`, the [operand pass](sharedoperand.go) can project each read into a separate local and emit one addition. Each temporary holds only a scalar. The selected load stays inside the original guard and still borrows the path from root to leaf. The compiler handles parallel assignments in two phases. It reads the sources into temporaries before committing any destination, even if two selected paths alias. A direct call can consume the same kind of snapshots without duplicating the call.

The pass requires uninterrupted evaluation of those reads. A nested call, receive, hidden initializer or potentially trapping arithmetic prevents this factoring. A logical guard keeps its original short-circuit edges, with each operand projected separately. For scalar destinations containing only names, pointer loads, field selections and constant array indices, no earlier scalar write can change an address. The compiler commits these writes individually after saving every input. Unresolved decisions within a single operand still consume the expansion budget. [Shared graph tests](sharedrecord_test.go)

The same decision can determine the address of a later store. For example, if `p` and `q` were selected by earlier branches, `p.Next, q.Next = q.Next, p.Next` first resolves both receivers in the incoming graph. Each [address](sharedtarget.go) is a tree whose leaves name concrete fields. Only decisions needed to reach that address appear in the tree. The compiler saves all addresses and link values before committing any store. When writing one leaf, the compiler uses the new value on the path to that leaf and preserves the latest binding everywhere else. This includes writes through another name earlier in the same tuple. If the destinations alias, the second store wins. Unchanged links keep their incoming bindings. Copying a selected pointer alone requires no split.

A link can lie inside a copied struct or array. Consider `saved := *routes` followed by a conditional swap of `routes.Slots[0].Reader` and `routes.Slots[1].Reader`. The copy and the original initially share the compiler's field tables. For each destination, the compiler finds the nearest pointer or variable and copies the tables on the inline path from that anchor. Both arms use the same private copies. Different names for the same pointer therefore observe the same writes, while the value copy retains its former links. These tables record locations only. Each arm tracks its own pointer values. The compiler checks the loans before publishing the changed tables and charges each copied entry against the branch budget.

The [indirect store model](sharedrecord_internal_test.go) runs concrete Go assignments on a graph of four nodes. It checks every edge after each tuple under all four combinations of two independent decisions, including writes that change the path used to address a later destination. Projection requires initialized pointer links and a bounded expansion. A missing link on a possible path prevents this rewrite.

The [loan tree](sharedrecord.go) tracks the fields a worker traverses. A pointer step starts a path at the pointee, so aliases protect the same location. Inline fields and constant array indices extend the path. Each prefix remembers all workers below it. Replacing the enclosing array requires every one of those joins. Replacing one link needs only the workers that traversed that link. This distinction survives a copy of the field table during a sibling write. A [partial join](sharedrecord_test.go) checks the same assignment to two different slots after only the first group has returned.

The compiler takes the union of all path loans at a launch and checks every projected access against the ordinary guard rules. Selecting a link never copies its pointee. A later write through another alias stays visible. The [graph model](sharedrecord_internal_test.go) walks numbered nodes independently for every combination of three decisions and compares the accumulated loans after each walk.

When every alias of a fresh [owner](sharedowner.go) preserves its value and no code observes its address, a worker can receive a copy of the value. This requires a type supported by the worker argument layout. Nested workers forward the same immutable input. A store through any alias rules out this representation. The [allocation tests](launchowner_linux_amd64_test.go) compare an immutable input with a transfer that the worker modifies before release.

A [projection](linkpath.go) can express a path as a function or method. For example, a package can define the following methods and let the caller write `*node.NextNode().Counter()++` inside the critical section.

```go
type Node struct {
    next  *Node
    count *int
}

func (n *Node) NextNode() *Node { return n.next }
func (n *Node) Counter() *int   { return n.count }
```

The caller checks the typed body and follows each field or constant array index from the original record. Following a pointer preserves its identity even on a cycle. For an instantiated function the compiler checks the dictionary and rebuilds the path using the caller’s concrete fields. The resulting read borrows exactly the same storage as a direct access. The same checks apply to private records.

A projection can return several existing pointers or slices. For example, a decoder can obtain a borrowed input, an output buffer and a counter from a generic record.

```go
type Batch[T any] struct {
	Input, Output []T
	Count         *int
}

func Parts[T any](b *Batch[T]) ([]T, []T, *int) {
	return b.Input, b.Output, b.Count
}
```

In `src, dst, n := Parts(b)` each result borrows its own path. The call transfers no ownership. The compiler verifies the entire set of result temporaries before replacing the declaration. A helper can forward the tuple and reorder the record arguments. Every argument must contribute to a result. Each record argument of a tuple call must be a simple name, so repeating the name cannot repeat a call, a fault or an initializer. If two paths identify the same location, the ordinary rules for overlapping borrows apply. Two reads can coexist. Overlapping writes through distinct live loans fail.

The compiler visits the call graph bottom up. A finite sequence of field reads can follow a cycle in the data. Recursive calls cannot establish a path. Every short declaration in the helper must contribute to a returned path. Every nested call needs a checked target, including its dictionary when present. This keeps intermediate aliases and all their loans visible without expanding an arbitrary function body. Calls must start from a local record or a captured local and stay at their original evaluation site. A competing call or receive could change when Go reads a link, so the compiler rejects those expressions. Bind the projection to a local first to make the evaluation order explicit.

In `n := copy(dst.Data(), src.Data())` both operands are read before the copy. The same ordering applies to the arguments of an enclosing direct function call, including a call producing several results. A destination may use fields, constant array indices and pointer loads, just as in a shared record store. A competing call or receive in the destination or either argument prevents this transformation. [Composition tests](linkpath_test.go)

Every worker borrows the bindings from its captured name through each selected field or array element. This includes every link used by its descendants. Main can still change an unrelated field. Replacing a borrowed link through any alias requires a completed join. The [join audit](drain.go) checks the exact drain again after lifting. A delegated wait in another goroutine cannot restore access in main.

A [captured local](sharedbinding.go) and an ordinary copy have different lifetimes. In this example the first worker must finish before the assignment to `v`. The copy `old` keeps its original bounds. The second worker observes the new header but updates the same element.

```go
s := make([]int, 8)
v := s[1:5:7]
old := v
wg.Go(func() {
	mu.Lock()
	v[1]++
	mu.Unlock()
})
wg.Wait()
v = v[1:4]
wg.Go(func() {
	mu.Lock()
	v[0] += 2
	mu.Unlock()
})
wg.Wait()
println(old[1], len(v), cap(v)) // 3 3 5
```

The [launch order](borroworder.go) associates each registered launch with its own completion drain. A new launch using the same synchronization object cannot inherit a previous wait. A nested worker shares the lifetime of its root. Both record paths and local borrows require the channel audit to find the same drain in the lifted program. The compiler gives a qualifying unconditional store in the entry frame a new local name after evaluating its right-hand side against the previous binding. Writes through a pointer or slice still refer to the original storage. An address of the variable itself, an unregistered capture, a jump or a store in a worker or branch prevents this transformation. Independent aliases still need a common guard whenever their accesses conflict.

The same rule applies to a group of direct local destinations. For example, two processing buffers can trade roles after a join. The pointer on the right still refers to the incoming buffer.

```go
incoming, outgoing := buf[:4], buf[4:]
wg.Go(func() {
	mu.Lock()
	incoming[0]++
	mu.Unlock()
})
wg.Wait()
incoming, outgoing, first := outgoing, incoming, &incoming[0]
println(*first, outgoing[0])
```

A saved leaf can be the only path from a worker to a record, even when the capture first pointed into an unrelated allocation. [Record discovery](sharedrecord.go) indexes the possible sources of each direct local store by destination, pairing each left operand with the corresponding right operand. Starting at captures, it visits each reachable local once and follows copies, address projections and slices back to the records that require checking. A cycle of swaps terminates when the walk reaches a previously visited name. This walk only selects records for analysis. The launch and storage checks still have to validate each use.

The [planner](sharedbinding.go) connects names written by the same statement, including new names in a short declaration. It follows these connections from every capture. An excluded name rules out rewriting the whole connected group. Otherwise the compiler checks the readers of every destination against the original launch order. All right-hand sides use the versions in force on entry. In source order, the compiler emits one private declaration per right-hand side, retaining the original declaration for each new name. No operand can observe a store to these private names. For a repeated destination the last declaration supplies the next version.

This transformation requires a separate borrow expression for each local destination. It does not split calls returning multiple values, move allocations into borrow slots or change the checks on the underlying storage. A conditional store still needs a proof of which binding reaches each later use.

The [index analysis](indexpaths.go) can bound a value such as `i := read() & 3` even if `i` is reassigned later. It evaluates the range of an effectful expression without assuming anything about mutable inputs. The original assignment still executes, including its calls and possible faults. An endpoint that reads `i` must use the definition reaching that particular read. [Tests](sharedbinding_test.go) observe call order and count and reject a later wider assignment.

[Shared storage analysis](sharedowner.go) treats copies and checked subslices of a fresh, fixed-size slice as views of the same allocation. A worker can capture a leaf directly or reach it through a record. The compiler traces both paths and checks every use before replacing any declaration. Publication, locking and joining still apply to the underlying array.

Each [view](cellwindow.go) has an absolute starting position and its own length and capacity. For example, given `s := make([]int, 2, 12)`, the view `v := s[1:5:6]` exposes four elements and has capacity five. Element `v[3]` aliases `s[:5][4]`. Neither `v[4]` nor `s[4]` is valid. Every slice operation must fit the preceding view, including omitted bounds and explicit capacity limits. The checker proves each shifted subscript against the visible length before widening it to `int` and adding the offset. It uses the same [control-flow analysis](cellindex.go) as an array selection. A remaining dynamic bounds check requires a zero offset and a backing array with exactly the original length. This prevents a reslice exposing spare capacity from widening another view's check.

A stable pointer can extend the path through a slice element and on through fields and array elements. In `p := &v[i]`, both the incoming bounds and the selected value belong to the declaration. A later assignment to `i` cannot redirect `p`. A later bounds check cannot prevent a panic at the declaration. The [guard audit](mutex.go) checks each saved selector and computes the region again in backing-array coordinates.

A worker may bind a pointer or slice field selected through a conditional link. The compiler follows every possible path at launch and retains the saved decision with the local. Each alternative must resolve to an actual captured leaf. A later use of the local selects the same leaf. Replacing either possible header, pointer or intervening link before the join is forbidden. The element operations still need a proof of synchronization and valid bounds.

A worker can also select a path through a [conditional link](sharedchoice.go). Each decision is saved before launch. The compiler follows that same decision at every use of the pointer and its copies. It checks each possible address at the declaration and requires every pointer to disappear during storage analysis. Only pure, nontrapping index computations can run on an unselected path. The actual loads and stores stay on the selected path. The guard and join proofs cover all alternatives.

A saved view may have run-time bounds. Each explicit endpoint must be a pure, nontrapping expression with a proven range. A scalar snapshot at the declaration preserves its value across later assignments, captures and joins. For `v := s[i:i+4:i+5]` the proof checks the addition against the capacity of `s` before cancelling the common `i`. This gives an exact length of four and capacity of five even when `i` varies across launches. An omitted bound inherits the corresponding value of the parent view. Unrelated intervals must satisfy the ordering for every pair of values.

For element access, the compiler checks the subscript against the minimum length of the view. The maximum start plus that length bounds the storage needed by the proved accesses. For an unproved subscript, retaining a bounds check requires both a zero start and an exact length equal to the backing array length. A view that can reach further on some executions cannot use the shorter check. The [header fuzzer](sharedowner_internal_test.go) compares successive slices and their concrete offsets, lengths and capacities against Go and checks when an array bounds check is valid.

The compiler keeps the prefix needed by all subscripted views and reconstructs length and capacity from the snapshots. An unproved endpoint, an escaping address or an unverified consumer prevents this replacement. Each rejected replacement must still satisfy the usual ownership checks. [Integration tests](cellwindow_test.go) exercise overlapping views, narrow indices, range bindings, stale aliases and invalid accesses across joins.

```go
old := service.Reader
service.Reader = &State{Total: new(10)}
wg.Go(func() {
    mu.Lock()
    *service.Reader.Total++
    mu.Unlock()
})
wg.Wait()
println(*old.Total, *service.Reader.Total) // 4 11
```

A predicate in main or a joined worker may read a selected link. The compiler saves the decision that chose the link, then re-evaluates the predicate against the current leaf on every visit. Only the selected expression runs. Loop bodies and launch sites keep their original control flow. A [short declaration](sharedchoice.go) of pointer-free values has one declaration per new local and a complete assignment on each reachable path. The assignment preserves existing variables in a mixed declaration until every right side has been evaluated.

The [lock audit](mutex.go) checks each destination, index and source of a parallel assignment. Under a read lock only private locals may be written. Receives, calls and trapping operations cannot be hidden in later operands. The compiler records the union of the paths borrowed by alternative predicates and assignments until the workers join.

These records must have a finite set of statically selected leaves. A link can point back to an existing record because the compiler follows the written path only. There is no heap of graph nodes to trace. A data-dependent walk of a cycle requires a separate proof. A conditional update in main requires initialized pointer paths and pure link assignments in both arms. Branch-local allocations, writes into nested inline copies and updates through an unresolved link require another proof. Conditions, assignments, compound updates and print calls can use several saved decisions. The compiler charges branch snapshots, merged bindings and copies of expressions or statements against a budget of eight times the original IR size of main and the participating workers. It rejects a larger expansion and any unresolved use. Taking link addresses, comparing node identities, replacing links from a worker or reading an uninitialized pointer prevents splitting. The [ordinary sharing checks](sharedcapture.go) still require consistent guards for overlapping writes to the underlying storage.

[Tests](sharedrecord_test.go) cover imported constructors, cyclic paths, value copies, saved indices, alias conflicts and early replacements. [Independent walks](sharedrecord_internal_test.go) over numbered edges check leaf identity and the set of borrowed paths. A second model compares mixed pointer and inline stores with Go parallel assignments after every step. The [allocation ledger](sharedstore_linux_amd64_test.go) tracks the lifetime of reports queued on either side of a cycle update.

A [record constructor](recordtree.go) can allocate several independent owners. For example, the two calls to `new(v)` below produce different storage. The argument supplying `v` is evaluated once, even when it appears in both leaves. A failure in an earlier argument prevents evaluation of the later arguments and construction of the tree.

```go
type Branch struct {
    Value *int
    Next  *Branch
}

func Pair(v int) *Branch {
    return &Branch{Value: new(v), Next: &Branch{Value: new(v)}}
}
```

The fresh construction path must produce a single literal. A nonrecursive chain of direct calls can pass parameters or scalar constants to the constructor. The compiler composes these calls from the innermost literal out and checks the resulting field types and ownership at each step. Each allocation has its own lifetime. Recursive types are allowed when the literal has a finite shape. An importer reads the typed body and checks the initializer again. Bind the result to a new local, for example `p := Pair(41)`. The compiler splits the local into fields. A move of `p.Value` leaves `p.Next.Value` live. Taking the address of the whole record or observing the identity of a node prevents splitting. [Tests](recordtree_test.go) cover multiple calls, arguments with side effects, stale archives and slice growth after a subtree moves.

Slice fields can use constant dimensions, saved integer arguments or the length of an input. For example, a constructor can allocate `make([]byte, n, capacity)` and `make([]byte, 0, len(src))` in the same literal. The compiler binds dimensions to the saved arguments at the call site. The [allocation check](sized.go) must still establish nonnegative lengths, sufficient capacity and a byte count that fits for the actual element type. A simultaneous declaration keeps a separate bound for each immutable count. A multi-result call cannot be split into independent expressions this way.

The same literal can [combine references and allocations](recordrole_test.go). For example, the input of this block comes from the caller and the output is freshly allocated.

```go
type Block[T any] struct {
    Input, Output []T
}

func New[T any](p []T) *Block[T] {
    return &Block[T]{Input: p, Output: make([]T, 4097)}
}
```

At a direct call each reference input must be a stable local name, a parameter or a literal. This keeps its evaluation independent of effectful scalar arguments. A field can receive an explicit pointer to pointer-free data, a slice of such data or a string. The compiler binds the inputs once and checks the ordinary local assignments that initialize the fields. The typed body determines which field gets which input. Changing that mapping without changing the signature still invalidates a stale caller. Recursive chain construction keeps its separate requirement for a unique head.

For `n := copy(b.Output, b.Input)`, either field can bound n. After splitting the record, the [count analysis](readcount.go) revisits accesses to the new headers, checking every write between the copy and its use. Shortening one header leaves the other proof intact. A count can be an endpoint without being a valid index. In a [worker](recordtree_linux_amd64_test.go), sending the fresh output leaves the input available. A pending transfer on shutdown has a different release path from a queued output.

A [generic constructor](recordtree_linux_amd64_test.go) can use a scalar type parameter in several fields, including elements of nested arrays, pointers and slices. At each direct call the compiler checks the dictionary argument, then walks the constructor and the caller's result type together. It resolves each struct key by position and name and creates fresh storage for every allocation. Two named types sharing the same compiled function body can therefore use different field types. The caller never inherits a runtime dictionary lookup from the constructor.

The constructor can run inside another generic function when the compiler can verify the subdictionary supplied at that call. A pointer-shaped type parameter cannot establish the ownership of an arbitrary referent. No field role is inferred from a shared pointer representation.

The distinction between observing a whole aggregate and accessing a field also appears in [rustc’s scalar replacement pass](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_transform/src/sroa.rs#L80-L125). Here the compiler expands a checked constructor before running Go's existing ownership checks on each field. The argument temporaries and field owners follow separate cleanup paths.

A [constructor](recordfields.go) can copy scalar parameters into fields alongside a fixed slice allocation. Bind its result to a fresh local. The caller evaluates arguments once, including any unused argument, before acquiring the record. When an argument can have effects, a parallel assignment saves the values. This matters if the constructor uses one argument for several fields or if a later argument panics.

```go
type Frame struct {
    Number int
    Data   []byte
    Last   bool
}

func New(n int, last bool) *Frame {
    return &Frame{Number: n, Data: make([]byte, 2, 4), Last: last}
}
```

An imported factory exports its original typed body. The compiler checks a private copy before splitting the record. [Tests](recordfields_test.go) cover an intermediate package, stale archives and repeated and unused arguments. The [unwind tests](packetreceive_linux_amd64_test.go) exercise panic during argument evaluation. A [channel transfer](RUNTIME.md#sending-a-record-with-a-slice-field) places the initial array inside the record.

A [slice field](recordslice_test.go) can start nil, receive a literal or acquire backing storage from a checked factory. Moving a subtree preserves the field's growth and release obligations. A promoted slice field keeps the source growth policy. Enabling a local append buffer could change the observed capacity after growth from length zero. [Differential tests](recordfactory_test.go) compare length, capacity and contents for 23 starting states. A local or imported [record factory](recordfactory.go) can return `&T{Data: make([]byte, 2, 4)}` with all other fields at their zero values. The checked call returns the owned slice. The caller reconstructs the remaining fields and checks them like a local literal. A direct field read can consume the initialized slice alone. A discard runs the call and ends its ownership at the statement. Function values and observations of record identity remain unsupported. The [release tests](recordslice_linux_amd64_test.go) verify that a borrowing call retains storage while constant-index operations can use scalar slots alone.

A field can also borrow a sibling's storage. The first unconditional store to an unobserved slice field defines its local header. The compiler resolves reads on the right first, so `p.Data = append(p.Data, x)` sees the original nil slice. A [generic container](recordslice_test.go) can use a checked view returned by another package.

```go
var p Pair[byte] // Data and View are []byte
p.Data = make([]byte, 3)
p.View = p.Data[1:]
p.View[0] = 42
n := p.Data[1]
p = Pair[byte]{}
println(n)
```

The [retirement](ownerslot.go) of a checked pointer or slice borrow ends the field's binding. Only the backing owner can release the allocation. A copy of the view can survive replacement of the borrowing record if its original owner stays live. Replacing that owner before the copy's last use is rejected. These roles are inferred for individual promoted fields within a function, including generic instantiations. They do not describe arbitrary records passed across package boundaries. A conditional first store or a second assignment cannot establish a new borrowing field this way.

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

An independent local declaration such as `var p *int` can reserve a cleanup slot in its declaring block. Each execution of the declaration starts with an empty slot. The [shared ownership state](ownerstate.go) at an `if`, switch, lowered select or loop exit keeps only owners initialized on every reachable incoming edge. A deferred call on any of those edges can still require the value or the slot. A labeled branch discards the locals of every scope it leaves.

The [loop check](loopowner.go) joins the end of the body and all matching continues before checking the post statement. The [input analysis](loopinputs.go) traces reads backward to whole-slot assignments. A loop can take a live owner on the first trip and an empty slot on later trips if every path to a read first replaces it. A range destination such as `*p`, a loop condition and every right-hand side in a parallel assignment can all read the incoming value. Every backedge must preserve the owners required at the header and cannot introduce an outstanding deferred loan. The body may fill an initially empty slot, move the value and fill it again. For a range or conditional loop, the exit includes the path that skipped the body. After an unconditional `for`, only matching breaks contribute. A first store on every such break makes the result readable.

A maybe-initialized slot uses its zero pointer as a drop flag. A move out of such a slot on one branch clears the source on that path. [Replacement](replace.go) evaluates every operand before storing and conditionally frees any displaced allocation. A [separate check](replaceaudit.go) verifies the guard, the displaced generation, and release order. [Trace tests](aggregate_linux_amd64_test.go) cover cancellation before and after the first store, a failed assignment with repeated destinations, and recovery after the first, middle or last call in a keyed composite literal. Initializers run in source order, so the order of completed acquisitions can differ from the array index order.

The [drop audit](dropaudit.go) reconstructs live obligations in acquisition order from the lowered control-flow graph. A reserved slot stays live even when its contents move. On each exit the audit checks the guarded release or the exact result that took over the obligation. Incoming obligations must agree at every join, including the next iteration of a loop. Snapshots, returned string lists and growing slices use the same ordered set. Each path has its own version of the set, so removing an acquisition on one branch preserves it on the other. [Tests of altered instructions](dropaudit_test.go) exercise missing, duplicated and misordered releases independently of the code that emits cleanup.

The [fixed-key representation](ownermap.go) uses one slot per known entry. This applies to a fresh local map with constant integer, Boolean or string keys, no nonzero size hint and unconditional insertions, replacements and removals in the function body. An insertion transfers the pointer. A lookup can borrow it directly or bind it to a local pointer. Reading an absent key, transferring the pointer out of the map and capturing the map are rejected. The right side of a replacement can observe the old entry and map length. Deletion ends the entry's lifetime, and clear releases all remaining entries. [Trace tests](flow_linux_amd64_test.go) check the release order using mappings large enough to bypass the allocator pools.

The [entry check](ownerslot.go) requires a loan even for a single lookup with no subsequent use of the map. A branch can select a different entry. Any path from replacement, deletion or clear to a later access through the old loan must first bind a new value. In this example the assignment to `p` after reinsertion is essential.

```go
m := make(map[int]*int)
m[0] = new(int)
m[1] = new(int)
p := m[0]
if odd {
	p = m[1]
}
*p++
delete(m, 0)
m[0] = new(int)
p = m[0]
*p++
```

A read through the map can overlap a read through the selection. A write through either argument of an [imported function](ownermap_test.go) needs disjoint entries. The [allocation test](testdata/bench/tablepick/main.go) combines these borrows with deletion, reinsertion, replacement and clear.

## Floating-point values

The compiler uses native Go operations for `float32` and `float64`, including named types and checked generic instantiations. The [comparison tests](float_test.go) cover signed zero, infinities and NaNs in both scalar expressions and `slices.Equal`. The compiler reserves the [byte comparison](sliceequal.go) for integer and Boolean elements. Equal floating-point values can have different representations, and a NaN compares unequal even to itself.

Shared channels and maps with integer or string keys use [word storage](word.go). The compiler encodes and decodes floating-point payloads with exact bit copies. A compound update reads the typed value before arithmetic. Map keys remain restricted to integers, booleans and immutable strings. The linker checks that the bit conversion and floating-point equality functions have no outgoing references. Reproduce the independent conversion check from `src/runtime`.

```sh
../../bin/go test -tags=goownership -run '^$' -fuzz '^FuzzOwnershipFloatWords$' -fuzztime=40s -parallel=2 .
```

## Slices of owned pointers

A [dense literal](pointerbatch.go) such as `[]*int{1: cell(3), 0: cell(4)}` evaluates the calls in source order. Only after both succeed does it commit the owners in index order. In a multi-element append, the compiler keeps the original batch intact to preserve Go's capacity decisions. [Traces](pointerslice_linux_amd64_test.go) check the order of releases on success, rollback and worker cancellation.

An [indexed swap](pointerswap.go) such as `s[0], s[len(s)-1] = s[len(s)-1], s[0]` needs exclusive access to both initialized slots. Only a constant index or a fixed distance from the end can match. The [independent check](pointersliceaudit.go) follows the minimum initialized length across branches, growth and truncation. A swap does not release either object.

A [private pointer slice](pointerslice.go) can start empty or with one owner per element. Empty forms include a zero declaration, nil and a constant-capacity make with length zero that fits on the stack. Each initialized slot owns a non-nil pointer to a positive-size, pointer-free object. Append a local owner, a channel result bound to a local, a call to a checked factory, `new(T)` or the address of a small record or array literal.

The [drop emitter](stmt.go) uses the same sequence at a proved last use and on a scope exit. First release the remaining elements in reverse order, then immediately release the backing record. A displaced or transferred element no longer belongs to that prefix. The [control-flow audit](pointersliceaudit.go) requires the two operations to be adjacent with a single incoming edge to the backing release. It checks element loans against the actual retirement and requires an explicit last-use decision to release an older slice below a newer acquisition.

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

### Reusing an owned element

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

### Object and scheduler measurements on v20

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

### Pointer list measurements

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

## Truncating slices and owning a chain

For a live local slice owner, `s = s[:0]`, `s = s[:k]` for a constant within the proved length, and `s = s[:len(s)-k]` for a proved positive constant preserve the allocation base and capacity. The original release record remains responsible for the allocation. A subsequent append can reuse the space. Moving the base, reducing capacity or slicing past the known length requires a different proof.

[Length analysis](extent.go) takes loop backedges and early exits into account. In particular a range snapshots the original length. Its index alone cannot prove an access safe on a shortened slice. [Tests](prefix_test.go) cover stale facts, narrow conversions, nested loops, conditional reslicing and subsequent growth.

A [private chain](chain.go) can use the same representation. Its node type has one recursive link. A pointer-free payload can contain scalars, structs and arrays up to 128 bytes including alignment. A node can instead hold a single owned pointer to a pointer-free value. A zero-initialized local head may take a fresh node linked to its previous value, move to the next node or be reset to nil. A guard such as `head != nil` establishes access to the top element. The compiler excludes observable node identity, interior pointers, captures and other link stores.

A function can start with a [nested list literal](chain_test.go) such as `head := &node{new(3), &node{new(2), nil}}`. The link may be omitted at the tail. The compiler collects plain fields in one parallel assignment, leaving evaluation order to Go's normal ordering pass. It appends completed nodes from the tail, so the last slot contains the head. Each initialized pointer has its own binding until its node takes ownership. If an initializer panics, cleanup releases the completed suffix and each outstanding binding. The [allocation tests](ledger_linux_amd64_test.go) check failure on both sides of a link.

A replacement can end in the previous head or in nil. For example, `h = &node{new(3), &node{new(2), h}}` transfers the old list into the suffix. Ending the initializer in nil instead releases the displaced list after the new fields have been evaluated. A field expression can still read the old head. A head declared inside a loop gets a fresh lifetime each iteration. [Tests](chain_test.go) compare the values after mixed operations and [release checks](ledger_linux_amd64_test.go) track each discarded payload. Sharing another list's tail, making a cycle or combining address-of composite literals with other pointer constructors in one initializer is unsupported.

### Publishing sequences from workers

For a local nil slice or linked list, workers can build one sequence under a mutex and transfer it back to main at a complete `WaitGroup` drain. This [example](testdata/bench/sequence/main.go) records each update in both directions.

```go
var log []int
var newest *node
var count int
var mu sync.Mutex
var wg sync.WaitGroup
for range 16 {
	wg.Go(func() {
		mu.Lock()
		count++
		log = append(log, count)
		newest = &node{count, newest}
		mu.Unlock()
	})
}
wg.Wait()
```

The [compiler](sharedsequence.go) checks a single publication phase in the entry frame. It requires a fixed number of launches at each site. All launches contributing to a sequence must use the same private completion channel. Writers may publish different numbers of elements under the same guard. Sum successive operations and take the larger budget at each branch. A writer that always pushes once and sometimes pushes a second time reserves two slots. A batch that reuses worker slots still lacks a unique launch count.

When [nested workers](RUNTIME.md#joining-a-tree-of-workers) publish to the same sequence, the compiler counts invocations along each path from the launch in main. Two parents each launching four children require eight slots for a single store per child. Multiple stores per child contribute separately. Intermediate tasks only forward captures. A second pass walks the actual dispatch graph in parent-first order. It requires a unique path from the same launch and checks that the product of its loop counts matches the original count. [Mutation tests](sequenceaudit_internal_test.go) change trip counts, inject duplicate paths and remove completion guarantees.

A worker can also call a helper outside the lock and publish its scalar result. A [network workload](workerfile_linux_amd64_test.go) uses a helper in a separate package to read and echo a stream. The helper owns the buffer. Only the descriptor number and byte count enter the shared list. Inside the lock the compiler checks each initializer of an aggregate in source order, including nested record fields and keyed array elements. A call or an unguarded read in any element prevents publication.

Each sequence has a private initially zero counter and one fixed array of pointer-free payloads. The full array must fit the compiler’s explicit local size limit. The bound includes the maximum number of elements from every writer. Each payload still follows the small-value rules. The linker checks the entire stack, including other live storage and callees. The counter determines the order of publication under the lock. The scheduler can run workers in any order. A store fills the next slot and immediately advances the counter. For each producer the [audit](sequenceaudit.go) checks each emitted store and increment, replays both arms from the incoming counter, accounts for every counter access and compares the number of writes per path with the actual dispatch table. The [guard check](mutex.go) requires exclusive access and excludes operations that could panic or suspend within the critical section.

The existing [transfer proof](sharedcapture.go) excludes parent access until all writers have completed. Cancellation must exit before the parent can acquire a partial value. If all paths publish the same number of elements, main knows the length statically. Otherwise it acquires the final counter immediately after the array. The audit checks that the read belongs to that array, follows the join and defines one immutable local. Main can range over the published prefix with fresh iteration variables, inspect its length and walk a list backwards from the last published slot. An empty publication visits no elements.

An indexed read must fit the published length. For example, a constant index of zero needs a proof that the length is positive. An index below another sequence's length has no such guarantee. A unit increment preserves nonnegativity if the incoming value fits the interval and the increment cannot overflow. The next read still needs a new upper bound. Observing slice capacity, exposing the slice header or retaining a node address prevents this representation. [Source tests](sharedsequence_test.go) include several producers, imported records, skipped writes and escaping cursors. [Independent checks](sequenceaudit_internal_test.go) change the scheduler and store operands after inference.

The [index proof](indexflow.go) can establish a fixed array bound from separate comparisons, including guards on signed parameters and early returns. It checks the incoming value on each control-flow edge. A direct copy preserves both bounds. Reflection about the last array offset requires a fresh proof of the whole interval. An outstanding lower bound cannot be discharged by an upper bound before the reflection. Taking a local address or modifying the index can invalidate the proof. A successful bound never establishes that two borrows refer to different elements.

After publication lowering, the compiler applies the same proof to reads from arrays whose length became known at the join. For example, a worker list can be traversed in reverse insertion order and compared to a slice of the same values, with the subscript checked before each access. The compiler does not generally infer that two independent traversals have equal lengths.

### Borrowing and consuming a chain

```go
for head != nil {
    p := head
    sum += p.Value
    head = head.Next
}
```

The last use of `p` precedes the pop. The [borrow check](chainalias.go) follows the paths from reads back to the binding. A push, pop or reset on any of those paths prevents substitution. A write to the payload is visible through both names. The same check covers a copy of a traversal cursor and a copy of another borrow. It checks the source of every copy before redirecting a later read. [Tests](chainalias_test.go) include a loop backedge and switch fallthrough.

The [rustc analysis](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_borrowck/src/dataflow.rs#L299-L339) follows a loan from its origin through successor blocks until it ends. Here the Go compiler can use its existing backward liveness walk because the source of a local copy must remain unchanged up to each read. The [forward model](chainalias_internal_test.go) provides an independent comparison.

A [constructor](chainfactory.go) can return a fresh node with the old head in its only recursive field. The scalar arguments are evaluated in source order before replacing the head. The compiler rechecks the literal in an imported body. For a generic call it verifies the dictionary and matches the fields against the caller's concrete result type. [Examples](chainfactory_test.go) include two named types with the same underlying representation and a generic caller. The [list workload](testdata/bench/listborrow/main.go) changes the payloads during traversal and checks them during removal.

In a concurrent program, the [progress check](drainloop.go) inspects the lowered loop before the linker admits it. A positive length must guard the body. Every write to the private header must shorten it or empty it. A backward walk from the next test must meet such a write before it reaches the start of the iteration. A continue without a cut can violate this rule. A return or break need not make progress. A pointer slice must also [drop exactly the removed suffix](pointersliceaudit.go). [Tests](drainloop_test.go) distinguish a continuing edge from a break that leaves a switch with a shorter slice.

The [compact representation](chainvalue.go) stores scalar values directly when each pointer payload is fresh, its initializer can be evaluated without side effects and only scalar reads can observe it. For example, an accumulator can add `*head.value` before advancing the head. The compiler checks the entire function before changing the representation. When an identity must survive, the ordinary ownership checks still apply to the pointer and its cleanup. The [ledger tests](ledger_linux_amd64_test.go) distinguish the two cases.

### Resident memory during repeated work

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

## Strings and package startup

A string range evaluates the header once. Go's existing loop produces byte offsets and runes, including U+FFFD for malformed input. The signed range index can establish a safe byte access only while both index and header remain unchanged. A range over snapshot bytes keeps them live through the loop. Only the scalar offset and rune leave the iterator. The linker accepts the stock `runtime.decoderune` only as a nosplit Go leaf with no relocations. [Decoding and bounds tests](runerange_test.go) · [Break, panic and cancellation traces](snapshot_linux_amd64_test.go)

Literals and zero values have program-lifetime storage. Checked code can copy and slice them, return them from functions, use them as keys and pass them to supported deferred calls. A nonempty [snapshot](snapshot.go) from a byte or rune slice, a checked projection of a stack byte array or a concatenation owns its bytes. Define it with a fresh local name. For example, mutating the input after the conversion leaves these bytes unchanged.

```go
b := make([]byte, 2)
b[0], b[1] = 'a', 'b'
s := string(b)
tail := s[1:]
b[1] = 'x'
message := s + ":" + tail
println(message) // ab:b
```

Converting a rune slice to a string borrows the source through both passes of the [UTF-8 encoder](../../../../runtime/ownership_string_linux_amd64.go). The first pass counts bytes with overflow checks. The second fills an independent allocation of exactly that size, replacing invalid scalars with U+FFFD. Only a byte slice preserves its length and can transfer its backing storage directly. A rune slice can change after conversion and remains subject to its own cleanup or transfer. [Execution, rejection and release tests](runesnapshot_linux_amd64_test.go) cover both sides of this contract.

After the concatenation, neither `s` nor `tail` needs to keep the old bytes alive. The compiler can release them before printing `message`. A [last use](stmt.go) can retire a snapshot, a string header array or an owned reader buffer underneath later acquisitions. A loop or branch counts as one statement in its enclosing block. Early exits inside the statement still see the original obligations. Releases tied at a statement follow reverse acquisition order.

A parallel assignment such as `a, b = b, a` can exchange live snapshots. The compiler verifies that every owner occurs once on each side. Each destination keeps one cleanup obligation and can receive a different byte length. A view that still needs its original backing bytes cannot cross the transfer. The [flow graph](flow.go) treats a saved range header as a view used at each step. A transfer before an unconditional break can be safe even where the same transfer before a continue would invalidate that header.

The [snapshot audit](snapshotaudit.go) follows copies and views. The [list audit](listresultaudit.go) separately checks the array that holds the string headers. Only an identified last-use release can remove an older live allocation. Ordinary cleanup must still release the remaining allocations in reverse order. [Allocation traces](ledger_linux_amd64_test.go) check the peak storage of a concatenation chain and the release order of overlapping split results and their backing bytes.

An [immediate byte reader](lendbytes.go) can take `sum([]byte(s))` with a string variable or literal. The compiler preserves the lifetime of the original bytes through the call. The slice can appear at any argument position. Other operands must be scalar variables, constants or constant in-bounds reads from an array variable. This covers `syscall.Write(pair[0], []byte(s))`. The compiler checks the read-only effect at that position and verifies that the callee cannot observe spare capacity. Only a direct call returning scalars or plain values with a checked error can use this loan. A deferred invocation, an unknown callee or a returned view cannot use that loan.

A direct call with sibling arguments can instead receive [distinct local copies](clone.go) of string variables or literals. A copy is mutable and its storage dies after the scalar result is saved. All arguments must have simple evaluation order and no use may observe a capacity changed by the copy. The [mail envelope command](testdata/envelope/main.go) passes a converted prefix to a byte comparison, edits the original read buffer and writes the remaining message. The compiler checks the capacity effects of the entire call chain after view inference.

The [final audit](byteview.go) verifies the original operand, target, effects and unique use after escape analysis. The backend handles a nil string data pointer so the empty slice remains non-nil. [Tests](lendbytes_test.go) include changed dependencies and compilation with the ordinary zero-copy optimization disabled. In the [reader workload](testdata/bench/lendbytes/main.go), the ledger checks a single 4 KiB snapshot across 32,768 calls.

A [local conversion](clone.go) from a named string or literal to a byte slice creates independent, mutable storage. Even the empty string produces a non-nil slice. The compiler rejects observations of the slice's spare capacity because the ordinary compiler can choose a different stack buffer. A borrower can still read the data. A [package summary](summary.go) can certify that every slice argument is read-only and that the callee observes only the elements and length. When a generic instantiation has a local body, the [capacity check](slicecap.go) inspects that body directly.

A [borrower](capacitywindow.go) may copy a window of visible bytes into a string. For example, after checking `len(p) >= 3`, it can return `string(p[len(p)-3:])`. A constant upper bound needs a length proof on every path. This also works on a local conversion such as `b := []byte(s)` followed by `if len(b) >= 2 { t := string(b[:2]); println(t) }`. The local header must stay unchanged. A new declaration on the next loop iteration starts with its own length. An upper bound of `len(p)-k` with a nonnegative constant `k` cannot reach spare capacity. The compiler still checks the slice bounds separately and follows the capacity of any resulting slice through later uses. A call that reads `cap` through a second header still prevents the original conversion.

```go
func redact(s string) string {
	b := []byte(s)
	if len(b) != 0 {
		b[0] = '*'
	}
	return string(b)
}
```

After expression ordering, the compiler looks for a [final conversion](freezestring.go) immediately followed by release of the source slice in the same block. This works for a local string, including a promoted record field. A return can also save the header to its result temporary before release. The [runtime](../../../../runtime/ownership_string_linux_amd64.go) transfers storage only when the string can own exactly its byte length. A successful transfer clears the slice's allocation record, so the pending release finds no storage. A stack array, an intervening write or a shifted base keeps the copy. [Tests](snapshot_linux_amd64_test.go) check both the transfer and the copy when the kernel refuses to shrink a mapping.

An immediate call such as `strings.Index(string(b), "go")` can [borrow the bytes](byteview.go) until return. Each conversion needs a named slice, optionally sliced with simple bounds. The other arguments may be names or constants of scalar or string type, or other conversions meeting the same rules. The call must target a named function whose [summary](summary.go) shows that it cannot retain the converted string. A sibling that could mutate the source, even while evaluating a slice bound, prevents this proof. Use a named snapshot when a copy is required.

After escape analysis and before expression ordering, [walk](../walk/walk.go) checks the exact call, parameter, slice and bounds and ensures the conversion occurs only once. SSA then builds a temporary header with the existing `OBYTES2STRTMP` operation. The lifetime follows the shared borrow used by Rust's [slice conversion](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/library/core/src/str/converts.rs). Go strings preserve arbitrary bytes, including malformed UTF-8.

The checked [bytes package](../../../../bytes/ownership.go) shares [searches](../../../../internal/byteview/search.go) and [Unicode folding](../../../../internal/byteview/fold.go) with strings. Sixteen read-only operations cover equality, ordering, counting, prefix and suffix checks, byte and rune searches. [Differential tests](bytealg_test.go) compare each answer to the ordinary library. Buffers, readers and APIs that retain or return slices remain outside this package subset.

When counting a one-byte separator, [Count](../../../../internal/byteview/search.go) works on eight visible bytes at a time. Each byte contributes at most one match. The arithmetic keeps carries inside each byte until the final sum. The tail is counted byte by byte. This works for arbitrary bytes in both strings and byte slices. [Tests](../../../../internal/byteview/search_test.go) exercise every match pattern in a word and compare fuzzed inputs with the ordinary strings package.

A [wrapper](prefixcontract_test.go) can forward its first slice directly to a writer such as `binary.BigEndian.PutUint64`. Its callers must prove a length of eight. A wrapper that checks the length before calling can instead take a short input. The compiler preserves a recoverable bounds failure on an earlier access.

The [prefix analysis](prefixcontract.go) visits callees before callers. A scalar writer can require space for the largest constant index written by any branch, including a write in a forwarded helper. The original `utf8.EncodeRune` therefore needs a four-byte destination even on an ASCII-only call. The checker requires a bound on the length. Reserving capacity alone cannot satisfy the contract.

In the final package a private helper can start with a pure length check such as `if len(s) < 2 { panic("short") }`. The compiler can require that prefix from every direct caller, including callers of generic instantiations such as `slices.Min` and `slices.Max`. It follows unchanged arguments through wrappers and verifies the actual slice operand after lowering. The hidden dictionary never supplies a length proof. Capacity, an effectful initializer and a condition excluding longer inputs cannot justify removing the check.

When all callers are protected by recovery the original panic path stays available. Library entries also keep their failure behavior. The compiler gives a specialized generic entry a package-private symbol so different copies of the same instantiation can use [different contracts](panicprefix_test.go). If checked and unchecked paths share one entry, a static prefix requires proof on every path.

The compiler plans writer lengths before deciding which functions need a failure return. When a writer delegates to a helper that requires a prefix, the same contract can cover constant stores on its other branches. An independent fault still needs a checked exit. A conditional store without a delegated requirement can still signal a bounds failure to a recovering caller. A checked constant cursor step subtracts its width from the minimum available to a following writer.

The original `utf8.AppendRune` returns a slice. When every return appends a bounded number of scalar values to the first parameter and no other operation reads that parameter, the [compiler](appendwriter.go) passes a small private output array to the helper. The helper writes into that array and returns the count. The caller appends exactly that many elements and remains responsible for the backing allocation. For a maximum of four elements or fewer, the compiler generates ordinary fixed-count appends with inline capacity checks. Wider outputs use a single spread append. The scratch array may occupy up to 128 bytes. Every call must either assign back to its first argument or forward through another certified helper. An indirect call or a use that observes the resulting capacity is rejected. [Archive tests](appendwriter_test.go) check the size and write permission of the exported contract.

Direct value methods can use the same convention. The receiver must be pointer-free. It stays in the first argument position and the scratch buffer takes the place of the first explicit parameter. Only the caller appends the initialized prefix to the owner. For example, this preserves the leading byte even when the second append grows the array.

```go
buf := []byte{42}
buf = binary.BigEndian.AppendUint16(buf, 0x1234)
buf = binary.LittleEndian.AppendUint64(buf, 0x5678)
```

[Method records](methodsummary.go) in ownership archives starting at version 172 distinguish an output bound from a minimum input length. A reader checks the slice result, element size, maximum write count and write permission before changing the call convention. The [return verifier](appendwriter.go) checks forwarded writers against the same parameter position. Stored method values, indirect calls and calls through wrappers cannot supply this proof.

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

A function can [return a substring](stringview.go) of any one of its string arguments. Each return must select that argument, a slice of it or a checked view returned by another function with the same source. The compiler verifies the callees first. Scalar locals, string ranges and direct predicates can identify the bounds. The original argument must be immutable, and no other use can retain it. This lets [Trim, TrimLeft, TrimRight and TrimSpace](../../../../strings/ownership_trim.go) return views without allocating. The reverse search decodes at most the last four bytes of a shrinking prefix per step. Tests cover all 65,536 byte pairs next to valid Unicode and malformed sequences. A caller can bind the result to a new local, compare it, print it or measure it. This borrow preserves the lifetime of the original bytes across a package boundary. It carries no right to release storage and does not inherit the original length. Returning an owned allocation by way of a substring is still unsupported. [Tests](stringview_test.go) cover alias chains, different return sources, capture, deferred use and failed length proofs.

For a generic substring or split function the compiler checks the instantiated body in each package that uses it. Every borrowed result must refer to the same inferred parameter. A hidden dictionary cannot supply string storage. A substring can be empty even when its source is nonempty, so each caller must establish bounds before indexing it. Returning a substring never transfers ownership of the original allocation.

For optimized builds the compiler can [inline a checked leaf function](viewinline.go) that returns substrings to newly declared locals. Go's inliner reads the original function body. The [verifier](viewinlineaudit.go) matches the arguments, conditionals, expressions, result stores and exit branches against the checked body before transferring any bounds proof. If the copy differs, the original call remains. No inline body is exported. The [stringviews workload](testdata/bench/stringviews/main.go) exercises every start offset, including the empty suffix, on a snapshot of a mutable buffer.

[String and slice results](viewresult.go) share the same check for a stable path back to the source parameter. A local substring, a header copy or the result of a checked split can supply another returned view. Each link must keep its original definition. The post-escape audit checks that the source still matches, that the bounds hold and that the split results occupy their original positions. The [allocation trace](ledger_linux_amd64_test.go) follows a trimmed field through a split while an unrelated argument is released.

A short declaration may receive several views with an optional final Boolean status, as in `name, value, ok := strings.Cut(line, ": ")`. Each string destination must be fresh or blank when the input is borrowed. The [split helpers](../../../../strings/ownership_cut.go) borrow the same source on success and failure. The [lifetime verifier](snapshotaudit.go) traces every string position back to the same source through the multiple assignment. A literal empty field needs no storage. Even without a status, the final view must keep the source alive through its last read. A [release trace](snapshot_linux_amd64_test.go) verifies that the last use of a derived suffix precedes the single release of the full buffer.

[Composed calls](viewresult.go) bind the innermost producer first.
A private result can be rebound alongside a status variable after the
entire tuple has been evaluated. Existing names receive new values from
temporary slots. Declarations keep their lexical scope. A view returned
from a local producer needs [a snapshot](stringresult.go) before the
producer dies, even when the view covers the entire allocation. For
`s[len(field):]`, the [window proof](stringview.go) follows unchanged
headers from `field` back to `s`. Two fields derived from the same
allocation can have unrelated lengths.


[Concatenation](../../../../runtime/ownership_string_linux_amd64.go) copies operands into a single allocation even when only one operand is nonempty. Empty results require no storage. The compiler attributes reads of every local view to the original storage. After each statement it releases the most recently acquired snapshot if no later statement can read it, repeating while the next pending release is also a dead snapshot. A live owner above a snapshot delays its release. A loop counts as a single statement for storage acquired outside it. An exit from the loop body still has its own cleanup. [System call traces](snapshot_linux_amd64_test.go) cover views, early return, loop exits, handled panic and cancellation. Snapshot reassignment, capture, deferred use of the header, return of a substring as an owner and channel transfer are unsupported. Each operand of an `&&` or `||` chain inherits length bounds from the preceding conditions on the path to that operand. The bounds expire at the join.

### Replacing a string while an earlier view is live

A parser can use the same name for the input and its remaining suffix.
For example, each successful call here consumes at least one byte.

```go
func count(s string) int {
	n := 0
	for len(s) > 0 {
		_, _, tail, err := strconv.UnquoteChar(s, '"')
		if err != nil {
			return -1
		}
		s = tail
		n++
	}
	return n
}
```

The [binding pass](textupdate.go) finds private string variables that
receive owned storage. A parameter gets an independent initial snapshot.
A local keeps its declaration and scope. Ordinary assignment and `+=`
use the same [exchange](textbindings.go) as a named result. Each
replacement finishes before the displaced header changes hands.

The compiler walks backwards from uses of the source, stopping at its
declaration, including a multiple-result binding. An exchange with a
source that still has a possible reader would change what that reader
sees. In that case the destination gets a copy. A loop backedge counts
as a path to a reader unless a new definition intervenes. Conversely,
a view that survives a replacement needs its own bytes. The compiler
stages its expression once at the declaration and copies the view
there. The [snapshot verifier](snapshotaudit.go) then reconstructs the
roots and checks the resulting transfers and releases on each path.

When all nonempty string results of a checked error tuple refer to
one input, the [compiler](stringview.go) records its parameter index.
An empty literal needs no storage. Pointer-free values can occur
between the views. The two strings representing a checked error carry
static metadata and never borrow the input. The [archive reader](summary.go)
checks the source, result types and retention mask against the original
signature. The [frame audit](viewresult.go) reconstructs the origins
and checks the projections on the lowered body.

In the parser above, the caller owns the bytes. Assigning `tail` back
to `s` changes a private header. It invalidates the previous length
and proves no progress by itself. A later read must still fit the
new view. A caller can discard all views, forward them through another
package or keep several views while advancing. A temporary input
lives through the last use of its views. The [allocation log](textupdate_linux_amd64_test.go)
checks that each input allocation is released exactly once.

A function can own a scratch buffer while it returns views into its
caller's input. The [return pass](viewresult.go) evaluates computed
headers in Go operand order before releasing the scratch buffer.
Only a header traced to the input or the empty string can survive as
a loan. Only the final two positions of a lowered error result may
use the static error proof.

A caller with live allocations can also receive borrowed or freshly
allocated text from separate calls. After escape analysis the
[frame verifier](fixedaudit.go) matches each temporary to its exact
result slot, checks the enclosing assignment and verifies the
borrowed source or the list of fresh owners. The [mutation tests](fixedaudit_test.go)
change the destination, result order, parent, escape, defer, source
and cleanup facts independently.

Multiple possible sources and results that mix fresh and borrowed
storage still require independent copies. For those calls, a loop
can still copy successively shorter suffixes in quadratic time.
Captured variables, unproven deferred reads and arbitrary aliased
stores remain outside this transformation.

The [order analysis](orderflow.go) combines a known ordering with a
comparison that excludes equality. A nonzero string length must be
positive. Two unequal signed indices alone give no ordering. A write
to the header invalidates the previous length relation.
[Transfer and lifetime cases](textupdate_linux_amd64_test.go) ·
[Ordering and rejection cases](orderflow_test.go)

### Checking string lengths across calls

An encoder can reserve space proportional to its input. The compiler
records an input limit when the reservation might otherwise overflow.
A wrapper that returns owned text can pass the requirement on to its
callers. A check inside the wrapper can discharge it locally.

```go
func record(line string) string {
	if len(line) > 8192 {
		return "oversize"
	}
	return "request=" + strconv.QuoteToASCII(line)
}
```

The [size analysis](headersize.go) tracks each private string or slice
header separately. A branch narrows the length on the corresponding
edge. Each simultaneous assignment reads the old lengths before
updating any destination. A join keeps the range covering both paths.
At a loop header a growing upper bound or shrinking lower bound loses
that endpoint. An untracked assignment removes the old fact.

A substring can be no longer than its input. A slice with an explicit
high index can grow into spare capacity. A borrowed tuple projection
inherits only the ceiling of its own source at the call. The static
error fields have separate lengths. Aliasing a backing allocation
does not give two views the same length.

The [binding pass](stringresult.go) evaluates nested fresh strings in
order and gives each intermediate its own cleanup. Reslicing a private
copy of a string parameter keeps the loan within the call. The
[retention check](snapshot.go) still follows every use, including a
return of the updated header. Index safety and worker progress need
their own proofs. See the [integration cases](headersize_linux_amd64_test.go)
and [interval oracle](headersize_internal_test.go).

### Building a string

A local zero-value [strings.Builder](../../../../strings/ownership_builder.go) or [bytes.Buffer](../../../../bytes/ownership_buffer.go) owns one private byte slice. The types remain distinct. Each [checked method](builder.go) must match its typed body in both the original package and the caller. For example, the UTF-8 encoder needs a checked append summary. The method name alone cannot authorize a write.

```go
var b strings.Builder
b.WriteString("key=")
if n, err := b.WriteRune('π'); err != nil || n != 2 {
    return
}
first := b.String()
b.Reset()
b.WriteByte('x')
second := b.String()
// first == "key=π" and second == "x"
```

Use `Write`, `WriteByte`, `WriteString` and `WriteRune` as statements or assign the results to ordinary private locals and blanks. A short declaration can reuse an existing count or error. Each destination must have the exact result type. Indexed and indirect destinations require separate address evaluation and are rejected. Measure each write by the change in length, so the source expression runs once. `Len` observes the current length. `String` returns an immutable snapshot. Since a snapshot owns its bytes, `Reset` can truncate the slice and keep its private capacity for reuse. The [allocation test](ledger_linux_amd64_test.go) checks lifetime and cleanup across resets, returns and panics. A long-lived builder can retain its largest allocation. Copies of a builder value, escaped addresses, captured receivers, deferred methods, `Cap` and `Grow` are outside this subset. A buffer cannot advance a read offset. A nil receiver is rejected even for `bytes.Buffer.String`.

A local `strings.Builder` supports `Grow(n)` as a statement. The [method verifier](builder.go) requires a reservation of exactly the requested size on the receiver's own slice. The same checked extension and prefix restoration apply to direct slice code. Negative counts require a supported recovery path. Snapshots remain independent across growth and reset. The ownership implementation does not expose `Builder.Cap`. Its allocation sizes can differ from the standard builder.

A private pointer can name a local buffer or builder. Use `p := &b`, `p := new(bytes.Buffer)` or `p := &strings.Builder{}`. Further pointer copies share the same slice. The [compiler](builder.go) checks that each pointer keeps its original target and that every use is a verified call or another local binding. A fresh buffer starts empty each time its declaration runs. Copying its pointer adds no allocation or release. Borrowing bytes through one pointer and growing the buffer through another still requires the borrow to end before growth.

```go
p := new(bytes.Buffer)
q := p
io.WriteString(q, "abc")
view := p.Bytes()
view[0] = 'A'
q.WriteByte('!')
println(p.String()) // Abc!
```

A synchronous helper such as `io.WriteString(&b, text)` may [forward a write](builderforward.go). Resolve optional methods in source order using the concrete receiver. A direct chain that passes both inputs and both results unchanged can collapse to one verified write. A writer that lacks the optional method still runs its own fallback.

More generally, an interface can hold a stable pointer to a private builder, including in a local record such as a JSON encoder. Resolve the interface before checking the builder. A typed method body from the package reader must pass the same checks as a direct call. A known method name or signature alone cannot justify a write.

For a [synchronous helper](builderframe.go) that does more work, expose its body at the call site in dependency order. Preserve the identity of the receiver and immutable slice headers. Evaluate the remaining arguments once in order. Each invocation has fresh locals in its own block. Structured returns save the full result tuple before updating any caller destinations. This keeps the destination alive in the caller while allowing a temporary serialization buffer to die after the write. Multiple writes, branches, errors and other effects remain visible to the ordinary analysis.

All uses of the receiver must still resolve to the same checked local storage. A view from `Bytes` cannot survive incompatible growth through any alias. The expansion does not apply to recursive components, deferred or asynchronous calls, or helpers that capture their arguments. An unresolved use must fail the final builder audit. The [stream benchmark](testdata/bench/jsonstream/main.go) reuses one encoder and one buffer and checks every byte of the responses.

In `dst.WriteString(src.String())`, a snapshot used only by this write need not survive it. The [compiler](clone.go) handles the equivalent `dst = append(dst, string(src)...)` when the destination is a private local and the source is a checked byte view. Ordinary spread append handles overlap, including a write to the same buffer. A saved string still owns its snapshot.

A parallel assignment may combine `WriteByte` with other checked byte writes and scalar expressions. In `err, n := p.WriteByte(c), p.Len()`, the length includes the new byte. Reversing the calls gives the previous length. The [assignment planner](orderedstore.go) saves any input that an earlier store could overwrite. If a call panics, all destinations retain their old values. A variable shared with a deferred closure also forces a later slice read to run before that variable is updated, just as in ordinary Go. A fault during a later store can leave earlier stores visible to a recovering defer. A short declaration can also bind a fresh string snapshot or byte view at its call position. The new name is out of scope until the declaration ends. Its slot can therefore hold the result immediately, with the usual cleanup if a later operand fails. Rebinding an existing string or slice this way is rejected.

```go
b.WriteString("abc")
before, err, after := b.String(), b.WriteByte('d'), b.String()
// before == "abc", err == nil, after == "abcd"
```

For a buffer, `err, v := b.WriteByte(c), b.Bytes()` borrows the bytes after the write. Reversing the calls and then reading the view would retain a borrow across possible growth and is rejected. A snapshot in an `if` initializer belongs to the implicit block and is released when that block ends unless ownership leaves it.

For `len(s) == k+1 && s[k] == c`, the [bounds check](extent.go) can use an immutable integer offset such as `k := 3`. The [interval analysis](indexspan.go) must establish a single, nonnegative value for the comparison limit and prove the index is below the length on the taken edge. A range of possible limits is insufficient for this rule. In particular, a comparison with a value that might be zero cannot prove a nonempty string on the unequal edge.

The result of `bytes.Buffer.Bytes` borrows the underlying byte slice. A write through that view updates the buffer. A string snapshot or a clone keeps its own contents after the buffer changes.

```go
var b bytes.Buffer
b.WriteString("abc")
p := b.Bytes()
p[0] = 'A'
copyOfBytes := bytes.Clone(b.Bytes())
b.Reset()
b.WriteByte('x')
println(string(copyOfBytes)) // Abc
```

Use a view only until the next buffer modification. The compiler rejects a live view across growth and any observation of spare capacity through a header or its aliases, since the allocation strategy can differ from ordinary Go. A three-index slice limited to its current length can expose that length as capacity. When a clone shares the function with a growing local slice, the frame audit checks the initial empty storage record and follows the original allocation through the last view use. An independent clone does not prolong the borrow. Resetting a buffer keeps the same array and allocation record. The [frame audit](containers.go) checks that the reset assigns the same base sliced to zero, without other evaluation.

In `n, err = b.Write(p[:n])`, the source uses the previous value of `n`. The [index analysis](indexflow.go) can replace a local slice endpoint with its initial integer literal only if every reaching assignment proves that same value. The slice still needs a separate bounds proof. In a function with a checked recovery path, [append guards](bounds.go) can check the entire argument list before the write. A failing argument leaves the previous count in place. A nested append or an effectful operand prevents this grouping.

[Returning a string](stringresult.go) can transfer a complete snapshot through a single unnamed result. For example, the caller owns the concatenation here. Its input goes out of scope in `format`.

```go
func format(b []byte) string {
	s := string(b)
	return "row:" + s
}
```

A [multiple-result function](texttuple.go) can return independent
strings in any position alongside plain values and a checked final
error. For example, a [header parser](texttuple_test.go) returns a
normalized key, a trimmed value and an error. The compiler identifies
the data fields from the signature. The two private fields carrying
the error message and identity always refer to static data. The export
format distinguishes this convention from a borrowed view, an ordinary
tuple and an error with only plain results.

A complete snapshot can move once. When a return uses the same owner
twice, the compiler copies the additional result before releasing the
frame. Inputs, literals and verified views also need independent storage
on a path that promises owned results. Only the selected bytes of a
substring are copied. A function that only returns literals or relays
one argument can retain its existing contract.

[Named results and zero-initialized locals](textbindings.go) can use
successive bindings when each assignment dominates subsequent reads.
At branches and loops a stable slot owns the current value. The compiler
evaluates a replacement first, exchanges the complete headers in one
parallel assignment and releases the displaced storage at block exit.
A bare return uses the current binding, or the zero value before the
first write. A borrow that crosses an exchange, a captured result or a
store with an unverified evaluation point still prevents this lowering.

The caller evaluates the call once, binds each owner to a fresh local
and releases discarded results. The [snapshot audit](snapshotaudit.go)
checks the individual saved headers and the set of allocations that
remain live on every path. The [frame audit](fixedaudit.go) checks
their order relative to other allocations. [Mapping traces](snapshot_linux_amd64_test.go)
cover forwarding, independent copies, loops and panic cleanup.
[Export tests](texttuple_internal_test.go) check the exact ownership
positions and reject conflicting error effects.

A generic function such as `func Relay[T ~string](s T) T { return s }` preserves the full header. Each importing package checks the instantiated body and the compiler-generated dictionary argument. A fresh local receiving the result borrows the original bytes, including when the input is a substring. Only a chain of full copies starting at a complete snapshot can transfer storage to the caller. A function with additional statements or a different return expression needs its own lifetime proof.

The [verifier](snapshotaudit.go) reconstructs pending string releases on the generated control-flow graph. The [flow graph](flow.go) checks exits in statement and expression initializers before committing the surrounding operation. It keeps a bypass edge for nested initializers that can be skipped. Each join and loop backedge must agree on the live allocations and any saved return. It checks that reads occur within the owner's lifetime, releases use the original header in reverse acquisition order and no obligations remain at exit. [Tests](snapshotaudit_test.go) change individual releases and return values. [Cross-package traces](snapshot_linux_amd64_test.go) distinguish an unchanged loan from a copied result by observing mappings and unmaps.

The [snapshot benchmark](testdata/bench/snapshot/main.go) makes 100,000 copies from a mutable 64-byte slice, concatenates a substring, a separator and the original snapshot, then verifies each result through a borrowed parameter. Across [51 alternating samples](testdata/bench/results/linux-amd64-v9-snapshot.json) pinned to one CPU, median process time was 3.88 ms checked and 9.71 ms ordinary. Median CPU time was 3.22 and 8.35 ms, respectively. Median compiler time increased from 10.61 to 10.82 ms. Sampling every 0.5 ms gave median high-water RSS values of 32 and 6,356 KiB. These whole-process results include startup and can miss the last RSS sample. Reproduce with the measurement script below using `--workload snapshot --samples 51`.

```sh
go test -count=1 -run '^Test(StringSnapshot|StaleStringBorrow|ShortCircuitLength|ReturnedString|SnapshotAudit|StringResultSummary)' .
go test -tags=goownership -run '^$' -fuzz '^FuzzOwnershipStrings$' -fuzztime 35s runtime
```

## Lazy initialization and worker results

A private, zero-valued `sync.Once` can publish a value to concurrent readers.
For example, a package can initialize a record the first time a worker calls
an exported accessor.

```go
var once sync.Once
var settings struct{ limit int }

func Limit() int {
	once.Do(func() { settings.limit = 42 })
	return settings.limit
}
```

The [initialization pass](once.go) gives each declaration its own mutex and
completion bit. Reentering a local declaration starts a new lifetime.
The initializer runs synchronously in its caller with the original captured
bindings. Every caller acquires the guard, tests completion and releases
the guard after any initialization. The [mutex checker](mutex.go) must
prove that every path through the critical section reaches the unlock.

A value read after `Do` may be copied under the lock when all writes are
inside initializers for that same guard. A field update counts as a write
to the whole record. An alias, another writer or a jump around the call
prevents that proof. A caller can read the snapshot in the rest of the same
statement list. The compiler checks the generated reads again after lowering.

The [binding analysis](oncefunc.go) applies the same publication rule to
`sync.OnceFunc`. A literal or a private named action can initialize a cell.
The returned function can be copied to another immutable local or private
binding. All copies refer to the same cell. For example, each worker below
uses the same guard, and the join protects the final read.

```go
var group sync.WaitGroup
count := 0
load := sync.OnceFunc(func() { count++ })
for range 8 {
	group.Go(load)
}
group.Wait()
println(count) // 1
```

The compiler records declarations and calls before expanding any action.
Each call has fresh temporaries and uses the original captured variables.
The [worker pass](waitgroup.go) checks the generated calls and their
joins. A named action that remains callable elsewhere still needs a valid
body outside the guard. At package scope the binding must precede any
initializer that might observe the zero function value.

Copies of a `sync.Once` cell, mutable or escaping function bindings,
blocking operations and potentially panicking actions remain unsupported.
A panic completes `Once.Do`. A function returned by `OnceFunc` must
also replay the same panic on every later call. Admission of such paths
requires a proof of unwinding, retention and eventual release of the
panic value. [Tests](once_test.go) require a diagnostic for these paths.

A worker can also return a value through its final assignment while sharing
guarded state. The [join check](channeljoin.go) requires a terminal send
and a complete drain on the matching private channel. For an indexed result
the receive carries both the index and the value. The [transfer check](sharedcapture.go)
follows that exact assignment to its runtime exchange and checks the channel,
direction, iteration count and ordering again. A wide result owns a record
until the receiver consumes it. The ordinary pointer transfer and cancellation
checks still apply.

## Borrowing a static record

An exported pointer initialized with a constant, pointer-free struct
literal can supply a read-only receiver to workers. The compiler keeps
the package variable and the addressed object distinct. For example,
two clients of the same configuration see the same object.

```go
type Options struct { Batch int }
var Default = &Options{Batch: 64}

func (o *Options) Limit() int { return o.Batch }
```

The [declaration check](staticrecord.go) requires one static initializer.
The package cannot replace the pointer after that initializer. Importers
receive a versioned declaration, and the [write effects](effects.go) of
calls must preserve the borrow through method calls and specialization
of interface arguments. This does not grant ownership to the caller.
Records containing heap references and synchronization cells require
different lifetime or synchronization proofs.

In object version 207 a positive addend on `R_OWNERSHIPREAD` gives the
size of the record. The [linker](../../../link/internal/ld/ownershipglobal.go)
checks the pointer slot, its exact address relocation and its target
in the same checked compilation unit. The backing object must be
pointer-free, have the recorded width and have no other incoming
references. The linker checks every live use of the binding, including
startup code, even without a worker. A zero addend still denotes a
read of a pointer-free package value.

### Requiring an initialized handle

Some handles use a private integer field to distinguish the zero value
from an initialized instance. A method can begin with a check such as

    if h.key == 0 {
        panic("uninitialized handle")
    }

The [receiver proof](staticrecord.go) can discharge this guard when
every published record of the receiver type in its defining package
has a nonzero constant in that field. The method must borrow its
receiver read-only. The compiler exports this requirement in the
[method directory](methodsummary.go) starting at object version 212.

After specialization and lowering, the compiler checks the origin of
every receiver. Forwarding through private helpers requires proof for
every incoming argument. A method subject to the same requirement may
forward its original receiver. A record constructed by another package,
a private copy of the contents, an indirect call or a cycle cannot
supply this proof. The [negative controls](staticrecord_test.go)
include a foreign static binding and a helper with one invalid caller.

A saved interface can carry a published handle. After resolving the
method, the [alias pass](stablealias.go) follows unchanged local copies
back to their static source. This keeps the original package variable
visible to the mutation checks. A nonstatic owner of the same type
retains its ordinary move and borrow obligations.

## Publishing package values to workers

Checked packages can share unaddressed integers, booleans, floating-point values and small records by value, including across imports. Records and exported arrays may contain nested records and arrays with scalar leaves. The complete value must occupy 1 to 128 bytes. Zero-size members, synchronization cells and pointer fields are excluded. Private arrays retain their separate read-only table rules.

The [publication check](published.go) allows workers to read private scalars and small records after initialization. An initializer can set several fields in Go order. Taking the address or writing any part after startup disqualifies the entire variable, even if a particular run would finish the write before starting a worker. The compiler checks the source and the lowered function bodies. The linker prohibits reentry into main so that workers cannot see a partial initialization. [Tests](published_test.go) include imported readers, multiple workers, range and receive targets and writes from closures.

For exported values, every importer can be a writer. On v159 the [compiler](published.go) records a zero-width `R_OWNERSHIPREAD` relocation for each exported scalar or pointer-free record or array a function reads without modifying or aliasing it. A write to a sibling field, a range or receive target, or an address operation excludes the entire symbol. The function still carries the ordinary global-access flag.

The [linker](../../../link/internal/ld/ownershipglobal.go) checks live references by symbol after dead-code elimination. Only functions on the startup list may initialize the variable. Every later reference must be a direct access from a function that certified a read of the same symbol. A worker that needs this permission must account for every writable data symbol it references. An unmarked reference anywhere else disqualifies that variable. The [object tests](linkheader_test.go) remove a single read marker from main or a worker and corrupt its payload. The [bytefreq reader](testdata/bytefreq/main.go) uses this rule for `syscall.Stdin`.

The [worker check](atomic.go) treats mutable exported state as unsynchronized even when an individual package uses its own lock. Another importer could bypass that lock. A parent may copy a scalar into a worker argument before launch. A worker may also read a [package string](string.go) initialized with a constant or left at its zero value. Checked code cannot take its address or replace the header, including through another package.

The [linker](../../../link/internal/ld/ownershipinit.go) uses Go's ordinary initialization task order to construct a closed table of checked functions. It includes every target in the stack analysis. The entry to main runs this table before any user statements. The linker rejects a worker that reaches unprotected mutable package state, including through imported helpers. [Initialization tests](init_test.go) cover a diamond import graph, blank imports, multiple initializers and worker access.

### Borrowing lists of strings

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

The number must survive the join even when its name has no later uses. The [last-use pass](stmt.go) counts each read of the list as a read of every backing snapshot. The [cleanup verifier](snapshotaudit.go) rebuilds the set from the lowered declarations and checks each path. [Tests](stringlist_test.go) cover shared views, nil and empty packs, embedded zero bytes, malformed UTF-8, crossing the initial buffer capacity and passing lists through another package. A one-element join returns a fresh copy. No returned row depends on the caller keeping its list live.

### Integer formatting

The checked [strconv package](../../../../strconv/ownership.go) supports `IntSize`, `FormatBool`, `Itoa`, `FormatInt`, `FormatUint`, `AppendBool`, `AppendInt` and `AppendUint`. FormatBool uses static storage. Formatted integer strings own an independent copy of the initialized digits. A direct conversion such as `string(buf[j:])` borrows the selected bytes only while making the copy. The compiler evaluates the slice once, verifies the header and bounds, and keeps the original conversion through escape analysis. The [window tests](snapshot_test.go) change the original bytes after the call.

```go
for i := range 35 {
    text := strconv.FormatInt(-42, i+2)
    println(text)
}
```

An unsupported base would panic. The compiler proves the base lies between 2 and 36 at every call. This uses a [general argument check](rangecontract.go) for functions that return fresh strings. A leading guard such as `if b < 2 || b > 36 { panic("invalid base") }` on an unchanged integer parameter supplies a closed positive interval. A direct wrapper can forward the same parameter. Checked packages preserve the argument position and both bounds in the [function summary](summary.go). A second pass verifies the actual calls after lowering. The callee retains a defensive check before any division.

The proof accepts constants, stable bindings, branch guards, and sums whose operands and result fit in the interval analysis. A comparison stops applying when the paths join unless the other path terminates. A narrower conversion can lose a nonzero fact. The [tests](strconv_test.go) cover every supported base and both signed and unsigned extremes. Unknown bases, indirect calls and unsupported formatting or parsing APIs remain rejected.

### Choosing a result at a call

A helper can return either a replacement slice or a new string. For
a direct call with a literal boolean choice and one nonblank result,
the compiler can [check the selected path](resultpath.go) using a private
typed body. A library exports the body for checking at the call site.
Rebuild older ownership archives for contract v198.

The choice must be immutable. Arguments still evaluate in source order.
A nil input can disappear only when its parameter has no surviving use.
An unused result cannot hide a side effect. The selected result must pass
the ordinary single-result checks. Replacing a buffer also requires the
capacity and live-view checks for append. [Examples and rejection
tests](resultpath_linux_amd64_test.go) exercise named and explicit returns,
multiple callers and views of the old storage.

The standard [internal formatter](../../../../internal/strconv/itoa.go)
uses a different optimization for decimal numbers. An entry comparison
can select a returning arm before dependency selection. A guarded
offset into a literal table can cross a direct call through a private
copy. Calls outside the proved range keep the original declaration.
[Integer return analysis](indexcall.go) joins all return paths and
uses immutable inputs to bound the required scratch space. A backward
writer can use indices from `n-k` through `n-1` after proving
`k <= n && n <= len(buf)` for a positive constant `k`. Decrementing
the cursor by that amount preserves its upper bounds and invalidates
the old measurements. Unknown results and possible overflow confer
no permission to remove a bounds check.

## Synchronization fields

A shared record can keep its lock beside the data it protects.

```go
var requests struct {
	mu    sync.RWMutex
	total int
}

func record(n int) {
	requests.mu.Lock()
	requests.total += n
	requests.mu.Unlock()
}

func total() int {
	requests.mu.RLock()
	defer requests.mu.RUnlock()
	return requests.total
}
```

The [compiler](syncrecord.go) checks how the entire record is used before
assigning storage to a field. A field path consists of direct selectors
and constant, in-bounds array indices. Each path to a synchronization
cell keeps one identity across calls and nested captures. Ordinary data
subrecords stay intact so copying a subrecord observes all its updates.
Each lock, atomic, Once and WaitGroup operation still needs its own
synchronization proof. Adjacency alone gives no permission to read data.

This applies to private zero-initialized package storage and to checked
function-local declarations, including fresh pointers created with
`new` or an address of a literal. Explicit data initializers run in source
order, even for unused fields. [Allocation tracing](ledger_linux_amd64_test.go)
checks cleanup if a later initializer panics. Whole-record copies,
observable aliases, moving a lock and uncertain indices prevent this
projection.

A [pointer method](syncmethod.go) can refer to the same storage as a
direct field access. For example, the caller can bind a method before
starting its workers.

```go
type counter struct {
	mu sync.Mutex
	n  int
}

func (c *counter) add(n int) {
	c.mu.Lock()
	c.n += n
	c.mu.Unlock()
}

func main() {
	var c counter
	add := c.add
	var w sync.WaitGroup
	for range 16 {
		w.Go(func() { add(2) })
	}
	w.Wait()
	c.mu.Lock()
	n := c.n
	c.mu.Unlock()
	println(n)
}
```

A fixed binding requires a private zero-initialized package record
or a top-level declaration in a single invocation of main. A saved method value must keep the same target.
Each method and record pair has its own checked body, including recursive
calls. Two counters of the same type keep distinct locks and data.

For an [imported method](syncimport_test.go), the compiler reads the
typed body from unified export data and checks it in the calling
program. Exporting the body grants no permission to call it. The
receiver identity includes the declaration, field selections and
constant array indices along the path. A dynamic index or a pointer
field cannot identify a unique subobject this way. For synchronous
calls the channel analysis follows the same method bodies with the
actual channel arguments, so it sees waits inside imported helpers.

The [service counters](testdata/tcpbench/stats/counters.go) illustrate
how a nested record keeps its own synchronization state. Main can
initialize protected scalar fields before the first call, branch or
worker launch. The compiler [checks the stores again](syncimport_internal_test.go)
after lowering. The exemption applies only to the destination.
Reads on the right side still need the usual access checks.

### Borrowing a receiver in a reusable frame

A method may also operate on a fresh, pointer-free record local to a
function invocation. A [worker handling an accepted connection](testdata/netpoll/workers.go)
uses this rule. Two calls can be active at the same source location with
different mutexes, deadlines and buffers.

The [binding pass](synclocal.go) retains the original value or pointer.
A direct call passes the address as the first argument of a checked
method body. Recursive and nested calls use the same convention.
The compiler accounts for every receiver occurrence, including implicit
addresses, hidden operands and closure captures. Only its declaration,
initialization, verified calls, checked mutex operations and data field
projections can account for a use. Copying the record, changing the
pointer or publishing it into a worker fails this proof. The usual
borrow and escape checks still govern addresses of individual fields.

A fresh pointer can be borrowed through several local interfaces.
For example, the [socket handler](testdata/netpoll/receipts.go) gives
the same descriptor to a buffered reader and a JSON encoder. The
conversion identifies candidate methods early enough to check their
bodies alongside ordinary direct calls. It does not establish a loan.

After [parameter specialization](interfaceparam.go) and projection
of stored fields, the compiler follows stable copies back to their
original binding. A forwarded argument must identify the same concrete
type and a verified binding in the caller. Each specialized parameter
is itself subject to the receiver audit. All uses must be accounted for
before the caller's frame can end. [Tests](synclocal_test.go) cover
multiple callers, forwarding, hidden captures, mutable slots, returned
interfaces, asynchronous publication and unbalanced locking.

The [mutex audit](mutex.go) requires an acquisition and release on the
same parameter and the same field. While holding the lock, access to
a data field through the private receiver can use the original pointer.
A private lock cannot justify an access to shared package data. The
final audit checks the pair again after deferred unlocks are lowered.

A [launch loop](workerrange.go) can evaluate an input before its last
statement launches a worker. Capture slots use the original range key.
The compiler checks that earlier statements cannot alter the key, skip
a slot or reuse it. A failed input can return from the caller. This
proof grants no right to close a channel or infer a completed join.

### Private interface constructors and read windows

A constructor returning an interface may hide a fresh concrete
[record](interfacefactory.go). The compiler verifies the literal,
its exact interface conversion and the concrete method declarations.
The interface must stay private to synchronous method calls. The usual
field and lifetime checks still apply to the record and its inputs.

For a private consumer, the compiler may move construction into the
callee. Every reference must be a direct synchronous call, and every
call must use the same constructor at that parameter. The initializer
must place each parameter exactly once, with only constant initializers
beside them. The arguments stay at the call site in their original
order. Removing the call boundary requires proof that later effects
cannot change an earlier read. A local binding used once in the next
statement can take the same path when intervening evaluations are
inert. Captures, asynchronous dispatch and publication fail this proof.

For example, [bounded reads](interfacefactory_linux_amd64_test.go)
can pass a freshly constructed reader directly to a function.

```go
part, err := io.ReadAll(io.LimitReader(src, limit))
```

A read into a saved suffix can advance the original cursor only if
the [reaching definitions](readcount.go) identify that exact header
and offset on every path. Shortening the suffix preserves its upper
bound when both endpoints are proved against the previous length.
The sign check can precede formation of the suffix. A later upper
bound then leaves only a scalar lower bound to check before that
definition. Neither spare capacity nor a shortened window proves a
positive length or progress. The [cursor audit](cursoraudit.go)
checks that the recorded endpoint survived lowering.

### Channels and configuration on a receiver

A receiver can also carry channels and fixed configuration alongside
shared mutable state. For example, [the listener](testdata/tcpbench/handlers.go)
and its handlers use a single results channel. Main creates the service
and starts the listener with a method call.

```go
s := &service{
	listener: listener,
	results:  make(chan *report, 8),
	stopped:  make(chan bool),
}
go s.acceptAll()
go s.shutdown()
```

The [input analysis](receiverinput.go) evaluates explicit fields in
source order, including unused initializers. A field may hold a channel,
a scalar or a small pointer-free value. Uses of an existing immutable
channel and the field naming that channel refer to the same handle.
Zero-initialized locks and counters retain shared storage.

The compiler follows calls backwards from each field read. A worker
that only forwards the handle to a child still needs it. Once this set
stops changing, the compiler passes the inputs as ordinary arguments
in declaration order. A closure captures them through its lexical
parents. Only private instances with a known set of direct calls can
change signature. Each worker goes through the usual channel, close,
snapshot and cancellation checks.

An input passed by value must remain stable. Replacing a channel
through the receiver while a method reads the same field would change
which handle the method sees. The [receiver tests](receiverinput_test.go)
also check rejection of competing closers and sends racing with close.
General receiver aliases and escaping callbacks remain open.

### Channel identities across assignments

When a worker takes a channel argument, Go evaluates the argument in
the launching frame. That frame can keep a copy of the handle, replace
its own binding and close the original channel later.

```go
previous := s.changed
go s.wait(s.changed, 1)
s.changed = make(chan struct{})
go s.wait(s.changed, 2)
close(previous)
```

Here the first worker waits on the channel that closes. The second
waits on a different channel. The [broadcast service](testdata/bench/broadcast/main.go)
uses three generations, a shared result channel and a locked counter.
Its publisher replaces the channel under a mutex and defers the unlock.
Workers receive the handle captured at launch.

The [receiver pass](receiverupdate.go) follows synchronous calls back
from fields whose channel binding can change. It reads fresh bodies
for acyclic, statement-only method calls in the entry sequence. Each
call gets its own locals. A channel initialized from an existing name
has its own binding, so replacing the field leaves the original name
intact. The compiler still rejects a worker that reads a replaceable
field directly. It could observe a later value than a launch argument.

[Lock checking](mutex.go) recognizes the same static field before and
after the receiver splits into cells. A deferred unlock stays at the
method exit. Moving it there requires every intervening path to reach
it without a trap, suspension or early release. The scheduler runs
main outside parallel worker batches. A constant-size channel creation
or a close in main can therefore complete under the lock without
waiting for a helper. A worker might have to yield before accessing
the wait queues. The check excludes that case and checks the lowered
operations again. Close permission remains a separate proof.

The [binding analysis](channelbinding.go) assigns each top-level
`make` its own local. It keeps creation and capacity evaluation in
source order. For each use it follows one path back to a creation or
immutable parameter, then [checks the same origin](reaching.go) on all
incoming paths, including loop backedges. Parallel assignments read
all inputs before any store. Only after every use passes can the
compiler erase the copies and check operations on the original handles.

Equality and inequality use the same proof. Two local handles compare
equal when they identify the same creation. A successful make never
compares equal to nil, including after close. The compiler leaves the
original creations and their capacity evaluations in place. A private
zero-capacity channel has no slots. A send or an open receive would
block, while a closed receive can return the zero value and false
without accessing a buffer. [Tests](receiverupdate_test.go) cover
successive calls, imported receivers and stale aliases.

This proof needs a single origin per read. It cannot turn a mutable
closure capture into a snapshot, represent a succession of fresh shared
channels allocated inside a loop, or choose between different handles
at a control-flow join. The [checks](channelbinding_linux_amd64_test.go)
cover stale sends, duplicate closes, ambiguous origins and the lifetimes
of queued payloads across replacement.

## Sharing scalar state

A private package counter can be shared by workers when every access is a direct integer [atomic operation](atomic.go). For example, declare `var hits uint64` and use `atomic.AddUint64(&hits, 1)` and `atomic.LoadUint64(&hits)`. The compiler checks the signature and requires an intrinsic at the call site. It rejects a plain read, even after receiving a completion message, and rejects a saved pointer to the counter. A load borrows shared storage for one call. Mutating operations on a local variable require exclusive access for the call.

A local or private package variable can also use `atomic.Bool`, `Int32`, `Int64`, `Uint32`, `Uint64` or `Uintptr`. For example, declare `var hits atomic.Uint64` and call `hits.Add(1)` or `hits.Load()`. The [receiver check](typedatomic.go) requires a stable variable, zero initialization and direct calls. It rejects copies even before first use. The [generator](../../../../sync/atomic/genownership.go) derives the integer and Boolean methods from the standard library. [Method tests](atomic_test.go) · [Worker traces](atomic_linux_amd64_test.go)

A direct worker literal and its registered descendants can [share a local](sharedcapture.go) declared at the top level of an entry function that runs once. A captured zero-initialized mutex, reader-writer mutex or typed atomic gets a private static address. The worker never retains the address of a stack slot.

```go
var mu sync.Mutex
var wg sync.WaitGroup
sum := 5
for i := range 8 {
	wg.Go(func() {
		mu.Lock()
		sum += i
		mu.Unlock()
	})
}
wg.Wait()
println(sum) // 33
```

For a scalar, record or array with scalar leaves, the compiler infers guards from worker accesses. It copies the value to private shared storage before the first launch and back after the last join. Overlapping groups share one interval. Main can update the local between completed groups. During the shared interval, a parent access uses the same cell as a worker access. Each access requires a mutex. Two accesses that can touch any of the same bytes must use the same mutex, including reads. The fixed audit exempts exactly the two copies at the boundaries. A parent holding a read lock may copy a value but cannot replace it. Exposing an address, retaining a closure or jumping across an interval prevents this transformation.

In a [repeated group](taskcycle.go), each iteration owns a separate interval. The parent publishes its current values before launching any root. The complete drain covers the roots and their registered descendants. Only then can the parent read or reset the values for the next iteration. An empty inner range leaves the values unchanged. A skipped outer loop executes neither copy. The [transfer audit](sharedcapture_internal_test.go) locates the original loop after lowering and checks that the scheduler calls occur inside it with the original trip counts. It rejects a missing or conditional drain, a duplicate event outside the loop and a backedge before acquisition.

The same guard and join proofs apply to [fresh local storage](sharedowner.go). For example, `p := new(Stats)`, `row := &p.rows[1]` and `count := &row.count` refer to one owner. A worker can increment `*count` under the guard and main can read `p.rows[1].count` after the join. Stable pointer copies keep their original paths. Every path must select the same location on every access without repeating effects or a bounds check. The compiler checks all uses before rewriting any of them. It evaluates the initializer once and retains a single capture per owner in each worker. The [tests](sharedcapture_test.go) include dependent initializers, nested arrays, overlapping workers and conflicting guards.

A [runtime selection](cellindex.go) can use a different index on each axis. For example, after checking both bounds, the parent can select `slot := &p.rows[i][j]`, change `i` and `j` and launch a writer using `slot`. The [reaching-value analysis](indexflow.go) must prove the bounds at address selection. A check after that point comes too late. The compiler saves the indices once, in source order. Each worker receives the saved integers by value. Two selections that can coincide must agree on the lock protecting the selected bytes. A pointer comparison, a new assignment to the pointer or an unaccounted use invalidates the transformation. [Examples and rejection tests](cellindex_test.go) · [Branch model](sharedowner_internal_test.go)

### Preparing a worker's inputs

A range can start with bindings followed by a run of `WaitGroup.Go` calls. For example, an iteration can save `k := i & 3`, take `p := &counts[k]` and launch two workers with the same element. The [launch planner](waitgroup.go) counts only registrations. It preserves the order of the bindings and calls, including when the range is empty.

After storage analysis, the [input check](workerrange.go) requires every surviving assignment to compute a private integer from constants, the fresh key or earlier private bindings in that iteration. It rejects writes to the key, loads from shared storage, calls, possible faults and early exits. The scheduler still reserves a distinct slot for each launch. The completion proof checks the same run of registrations on each repeated phase. The [enclosing phase](taskcycle.go) can also perform parent work between separate launch ranges. The parent cannot keep a lock across a launch or a wait.

### Extending a shared path in a worker

A worker may derive a new path from an existing capture. For example, a parent can take `row := &table.rows[i]` and a child can update `row[j].count` through a local pointer. The parent can return before the child runs. The address of the parent's local variable must never reach the child.

The [analysis](sharedowner.go) visits registered workers in parent order. Only main can supply a fresh local root. It resolves a captured name to its original declaration, then verifies the closure chain and checks every use before rewriting any path. A copy keeps the same owner and field path. A field or array projection extends it. A write through a worker-local alias counts as a write to that original owner.

Each frame evaluates and saves its own indices at the address expression. A descendant receives the necessary integers through the registered capture chain. Reconstruction uses the shared cell even if intermediate frames have retired. The usual byte overlap, guard and join checks apply to all reconstructed accesses. The local owner still needs an unconditional declaration in main. A worker cannot extend the lifetime of its own allocation.

A reborrow can be declared inside a branch, an initializer or a loop. Go scope rules tie each use to its declaration. The compiler rejects reassignment and evaluates any dynamic subscript in that declaration's block on each execution. This also applies to private package cells. An index known to have exactly one value requires no capture. The compiler only makes this substitution for a side-effect-free expression that cannot fault.

For example, if `k := (i & 7) * 2`, two child workers may update `bins[k]` and `bins[k+1]` under separate locks in a 16-element array. The guard check uses the stride of the possible indices when comparing the bytes of these accesses. A bound derived only from incoming branches covers the whole array. Overlapping writes still need the same lock.

Before lowering each frame to machine operations, the [verifier](cellindex.go) recomputes the interval and stride from the actual assignment and checks that the snapshot is immutable. A child inherits this proof through its value parameter. Rechecking the parent's control flow from the child would depend on which function the compiler processes first.

[TestWorkerTCPReborrow](workerfile_linux_amd64_test.go) checks a path across a blocking call to another package. The [alias tests](cellindex_test.go) cover reassignment, address observation, missing locks and changes to the original indices.

A shared root can exceed the size allowed for an ordinary argument. It must fit the explicit local limit, and all its leaves must be scalars. Only the two transfers identified by the [publication and join audit](sharedcapture.go) can copy the complete large object under this rule. The current ownership stack ceiling is 8 MiB. The linker checks the complete call chain, so a local that fits the size limit alone can still be rejected. Each interval copies the whole root twice, even when the workers only touch a few elements.

Each link through an intermediate closure must belong to the same registered tree. A child can inherit an immutable input only from an already verified parent input. The guard audit checks this before lifting and verifies the resulting parameters afterward. For shared records the checker combines siblings into one publication interval per root. A parent may exit while its children continue updating the record. The entry frame regains exclusive access only after joining the whole tree.

A complete [WaitGroup drain](channeljoin.go) in main establishes the join. A [completion channel](signaljoin.go) can also establish it if the compiler accounts for every sender and receive and proves that no sender can reach another critical section after signaling. This orders the protected accesses even if a worker has yet to exit. A delegated waiter gives main no such guarantee. The compiler groups launches by their completion channel. After lowering it rechecks each required receive, its channel and range operand, and the order of publication, launches, receives and acquisition. Removing an earlier receive invalidates the join even when the final receive remains. [Examples and rejections](sharedcapture_test.go) · [Transfer audit](sharedcapture_internal_test.go) · [Parallel traces](mutex_linux_amd64_test.go)

An access to a shared array covers all possible values of its subscript. The [projection check](flow.go) uses [integer intervals](indexspan.go) to prove each subscript stays within the array. For instance, `a[i&3]` is safe for an array of four elements. A signed remainder `a[i%4]` can be negative. Each operand must also be safe to evaluate while holding the lock. Even `a[k&0]` reads `k`, so a different lock protecting `k` invalidates the access. The audit repeats both checks after rewriting. A subscript evaluated under the lock can change between accesses. A previously selected address instead uses its immutable snapshot.

### Protecting disjoint fields

A private package [mutex](mutex.go) can guard several scalars and small records with scalar leaves. After initialization, every access to a protected variable must be guarded, including accesses in helpers and main. Direct initializers run before any worker starts. Helpers called by an initializer still need the same checks as other functions.

The compiler uses the same [overlap test](expr.go) for borrows and mutexes. A field selects a byte range. For a dynamic row index, the field may occupy a regularly spaced set of ranges. For example, these two updates can proceed under different locks even if the indices coincide.

```go
volume.Lock()
data[i&3].bytes += n
volume.Unlock()

events.Lock()
data[j&3].completed++
events.Unlock()
```

Copying an entire row reads both fields and requires a common lock. An unlocked access to either field fails. Changes to the index expression must still pass the subscript checks. When a projection cannot be narrowed, the compiler checks the enclosing region. The second audit after lowering requires each access to fit a region previously proved for that lock. Publication of a [sequence](sequenceaudit.go) still requires one guard for both the length and the entire payload array.

An uninitialized, private package array with pointer-free elements and no address uses can become guarded storage. The audit counts uses even in functions visited before the first critical section. Only after all uses pass does it exclude that array from [read-only table handling](dependency.go). An explicit initializer, a pointer alias or a borrowed table cannot qualify through this rule. [Integration tests](guardregion_test.go) exercise package state and nested workers. A [byte model](mutex_internal_test.go) enumerates overlapping intervals and interleaved fields in both orders.

A single mutex remains appropriate for snapshots of a complete record.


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

A [guarded integer range](mutex.go) evaluates its count once. A fresh key may index protected storage when the compiler can bound it in every iteration. The proof uses the same [intervals](indexname.go) as shared element borrows. A reassigned or addressable key is ineligible. The key's bounds end at the backedge and do not constrain code after the loop. A worker and its parent can both scan a shared array under the same lock.

The [scheduler](quantum.go) and the guard checker use the same upper bound on the iteration count. Each enclosing range consumes part of the available budget. An unproved or excessively large count cannot establish nonblocking progress. A return, a blocking operation, an attempted unlock of an enclosing guard or a possible fault invalidates the proof. The final audit checks the lowered program, including compiler-inserted scheduler calls and cancellation returns. The [range tests](mutex_test.go) exercise nested scans, shifted headers, masked counts, conflicting locks and exits. The [budget fuzzer](workerexitaudit_test.go) compares the two compiler decisions with an independent product computed in a wider integer type.

An assignment can copy a complete record or a fixed part of one, including an embedded array. Every leaf must be a scalar. The compiler checks the storage root on each side of the assignment. A reader can copy from protected storage into its own local result. Only an exclusive lock permits an update to protected storage. The [cross-package example](testdata/bench/guardcopy/leaf/store.go) reads a record, a nested subrecord and its version in one critical section. The caller can use these independent copies after a concurrent replacement. This rule cannot extend a pointer’s lifetime.

Use a matched `Lock` and `Unlock`, or `if mu.TryLock() { …; mu.Unlock() }`. A deferred unlock can follow acquisition when every path through the rest of the function reaches the same exit. The compiler snapshots all return values in source order before releasing the lock. A local mutex cannot protect shared package data. A mutex cannot be copied or passed by pointer.

Inside the section the compiler accepts scalar assignments, simple arithmetic, comparisons and nested conditionals. Expressions and compound assignments use the same [integer fault check](bounds.go). An unsigned shift count is safe only if evaluating the count itself cannot fault. Both arms must fall through to the same unlock. For example, a [quota check](mutex_test.go) can update several fields together. Reading or changing the fields in the failure arm of `TryLock` would run without the lock. Except for the ordered mutex operations below, calls and blocking operations are excluded. Early returns and operations that might panic are also excluded, even on one arm of a short-circuit expression.

A section may take another private package mutex with `Lock` or `RLock`. Release locks in reverse order. Each branch must leave the same locks held as on entry. The innermost lock must guard every shared access, so save any value needed from an outer section in a local first.

```go
outer.RLock()
n := limit
inner.Lock()
total += n
inner.Unlock()
outer.RUnlock()
```

The compiler records each acquisition under the immediately enclosing lock. The resulting graph must be acyclic across the entire package. A second function that takes `outer` under `inner` would conflict with this example. Self-acquisition also forms a cycle. [The checker](mutex.go) assigns increasing ranks along each path and verifies the ranks again after lowering. The ranks require no runtime storage. A waiter can block its thread only on a higher-ranked mutex. No holder may yield to the Go scheduler before releasing its locks.

A [direct helper](mutexcall.go) may enter another critical section. The checker computes its entry lock and maximum nested iteration count bottom up. Each helper starts with an acquisition, ends with the matching release and may return a private fixed-size value. The caller checks argument reads under its own lock and accounts for the callee's iteration count inside any surrounding loops. The edge to the entry lock joins the same graph as an explicit acquisition. This catches cycles across functions, including through generated publication helpers. Each required helper is checked again before its body is lowered, so the proof does not depend on the order of code generation.

A function can also defer each unlock immediately after the corresponding acquisition. In a straight-line sequence with one exit, the compiler evaluates each result once under the locks and releases the locks in reverse order. It rejects an explicit unlock and reacquisition that could let an exit bypass a pending release.

The compiler infers the lock for a private variable before ownership lowering. It checks the transformed package and rechecks each [final function](atomic.go) that uses the variable against the original lock. [Generated lock sequences](mutex_internal_test.go) exercise missing and mismatched locks, writes under a read lock and altered method calls.

Successful acquisition must reach release before a worker can yield to the scheduler. The [Linux runtime](../../../../runtime/ownership_mutex_linux_amd64.go) uses a compare-and-swap fast path. A contender spins briefly with the standard runtime's spin budget and sleeps on a private futex if the lock remains unavailable. Observing a lock already marked contended avoids another exchange. A woken owner keeps the obligation to wake the next waiter. A [native test](mutex_linux_amd64_test.go) holds the first acquisition while three workers sleep and checks the wake chain and final sum. As with ordinary Go, no particular order of lock acquisition is guaranteed.

The same checks apply to [reader-writer locks](../../../../sync/ownership.go). A successful `RLock` or `TryRLock` starts a read section. It must end in `RUnlock`. Assigning a snapshot to a local is valid. Even an increment of a single protected field requires the write lock. A reader cannot upgrade the lock or acquire the same read lock again inside that section.

```go
var mu sync.RWMutex
var stats struct {
    count int
    bytes [2]int
}

func size() int {
    mu.RLock()
    defer mu.RUnlock()
    return stats.bytes[1]
}
```

The [runtime](../../../../runtime/ownership_rwmutex_linux_amd64.go) counts readers in one word. A writer reserves the lock before waiting for existing readers. Further readers must wait until that writer leaves. A separate bit records the obligation to wake sleepers. Because readers and writers can wait on the same futex, the last departing reader must wake everyone when a writer is waiting. Each thread checks the state again. The [transition test](../../../../runtime/ownership_rwmutex_linux_amd64_test.go) exercises simultaneous reads, a pending writer, failed attempts to bypass it and reuse after the final wake. The [contention test](mutex_linux_amd64_test.go) also checks behavior when Linux refuses to create the helper threads.

The [test adapter](../../../../runtime/export_ownership_linux_amd64_test.go) calls these routines from ordinary Go. A test goroutine waiting in a raw futex can prevent the ordinary runtime from stopping the world. The adapter hands back its processor before either blocking acquisition and reenters the scheduler after the wait. The [regression test](../../../../runtime/ownership_rwmutex_linux_amd64_test.go) forces a collection with the conflicting lock still held, once for a waiting reader and once for a waiting writer. These scheduler calls and forced collections exist only in the test binary.

The checked library supports a subset of `sync` and `sync/atomic`. Pointer atomics and `atomic.Value` remain unsupported.

## Compiler intrinsics

The compiler must keep the result types that the SSA builder expects. For example, the [standard library conversion](../../../../crypto/internal/constanttime/constant_time.go) from bool to uint8 has a panic in its Go body. A direct call compiles to a single conversion. Adding a panic status to that call would make the caller expect a pair of values from an operation that produces one byte.

The [checker](intrinsic.go) verifies the standard package, the signature, the panic stub and the availability of the conversion on the target. It checks every reference before and after ownership lowering. Taking the function as a value, deferring it, launching it as a worker or disabling the required intrinsic prevents the transformation. Other intrinsics may call their Go implementation on some processors and require separate analysis.

The declaration stays in the compiler's call graph. As with checked integer atomics, [code generation](../gc/compile.go) emits no callable copy. A missed substitution would leave an unresolved reference. The [integration tests](intrinsic_test.go) inspect the archive and run a checked importer over all pairs of bytes.

## Deferred arguments and captures

A [forwarding iterator](../noder/ownershiprange.go) can use the same cleanup as an ordinary range. For example, the deferred calls below print 2, 1 and 0 when the caller returns.

```go
func indices(yield func(int) bool) {
	for i := range 4 {
		if !yield(i) {
			return
		}
	}
}

func visit() {
	for i := range indices {
		defer println(i)
		if i == 2 {
			break
		}
	}
}
```

The compiler checks the original source and its dependencies before replacing the iterator call with its underlying loop. The iterator must be a direct literal or a local non-generic function. It can only pass the range variables to its callback in order, once per iteration, and immediately stop on false. The check compares bindings and types, preserves discarded positions and requires a simple range operand. No callback can escape. The caller still has to satisfy the ordinary ownership and trip count checks.

[Frame tests](../noder/ownershiprange_test.go) cover two cases where the rewrite would change Go semantics. Omitting an array element read can suppress a nil pointer panic. Moving a call to `recover` out of the implicit loop closure can change which panic is recovered. [Behavior tests](forwardrange_test.go) compare array copies and slice views, shadowing, loop exits and deferred calls. [Lifetime tests](forwardrange_linux_amd64_test.go) count releases during return and nested panic recovery. Indirect callbacks and arbitrary iterator bodies do not qualify for this rewrite.

A [range defer](rangedefer.go) reserves a frame for the maximum trip count. An early return on `n > 64` also proves the limit for a later `range n` if n cannot change. Other examples include `range min(n, 64)`, `range (n & 63)`, arrays and local slices of known length. Each defer site records which iterations executed it. A registration uses one bit, so up to eight iterations need one byte and larger loops use a 64-bit mask. Arguments count against the frame limit. [Replay tests](rangedefer_test.go) exercise negative counts, early exits, skipped registrations and panics.

### Saving addresses in a range loop

For each pointer argument the [range checker](rangedefer.go) follows the local borrow to its original storage. The slot must be a pointer-free local declared outside the loop. The selected element can change across iterations. Every registration saves its own address and scalar arguments.

```go
func show(p *int, before int) { println(before, *p) }

func run() {
	var values [3]int
	for i := range 3 {
		p := &values[i]
		defer show(p, i)
		values[i] = i + 10
	}
}
```

This prints `2 12`, `1 11` and `0 10` on separate lines. The address belongs to the outer array even though the pointer is declared inside the loop. Replacing `p` with `&i` would require distinct storage for each iteration variable, which the checker rejects. Heap owners, lifted pointer captures and nested loops also fall outside this proof.

The [index analysis](indexflow.go) treats the assignment of a range key as a write on the path into the body. It checks later assignments separately. A loop that never executes leaves an existing key unchanged. A value from a channel has no index bound. A successful bounds proof does not distinguish two potentially overlapping arguments. [Execution and rejection tests](rangedefer_test.go) · [Range key tests](indexflow_internal_test.go) · [Release traces](localborrow_linux_amd64_test.go)

### Deferred captures

An explicit argument is evaluated at registration. A deferred literal registered once, including inside a conditional branch, can also read and update captured integer or Boolean locals, parameters and named results in its enclosing function. It observes those slots when it runs. It can read the current value of a local owner through a read-only capture. [Tests with both kinds of capture](implicit_test.go)

```go
p := cell(1)
defer func(saved *int) {
	if *saved == 1 && *p == 2 {
		println("ok")
	}
}(p)
p = cell(2)
```

A [deferred literal](deferowner.go) can capture a local slice or supported map, including a parameter, if the binding stays fixed. The compiler saves the header at registration and checks its lifetime and aliases in the same way as an explicit argument. The literal sees later writes to the contents. For example, this function returns 42.

```go
func observe() (result int) {
	buf := make([]int, 1)
	defer func() { result = buf[0] }()
	buf[0] = 42
	return
}
```

A length established when the literal registers can justify indexing its saved slice on replay. A later change to the enclosing header would invalidate this reasoning for a capture. Rebinding, reslicing and appending into a captured variable remain unsupported. A saved explicit argument can have a different lifetime from the current binding. [Mixed capture tests](deferowner_linux_amd64_test.go) exercise both paths through recovery and check release after a recursive call.

### Retaining a deferred argument

A deferred call receives the pointer saved at registration. A closure that also reads `p` observes its value at the time of the call. The [compiler](replace.go) keeps one activation flag per replaceable owner and reserves a distinct cleanup slot at each eligible registration. The flag becomes true only after argument evaluation. Skipping the registration leaves the flag unchanged.

On the first replacement with the flag set, the old allocation moves to a cleanup slot and the flag clears. Further replacements free the displaced allocation immediately until another registration. Multiple readers of the same value share one release. This follows the [conditional drop flags in rustc](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_transform/src/elaborate_drops.rs) while respecting Go's deferred argument evaluation and reverse call order.

```go
p := cell(1)
if record {
    defer check(p, 1)
}
for range n {
    p = cell(*p + 1)
}
```

The pointer owner must have an independent function cleanup slot. The replacement may run inside a loop. Registering the pointer argument inside that loop, moving a pinned owner and replacing an array during an active range remain outside this rule. The [independent check](replaceaudit.go) verifies the save, flag reset and release paths. [Native traces](deferowner_linux_amd64_test.go) cover repeated destinations, skipped registrations, early exits, failed acquisition, recovery and cancellation. The [allocation ledger](ledger_linux_amd64_test.go) checks every generation in a [million replacements](testdata/bench/retain/main.go) with two deferred reads. At most four eight-byte objects are live together.

A deferred reader can also hold a displaced [record field or fixed-key entry](ownerslot.go). The [retirement tests](retirement_test.go) cover repeated replacement, deletion and clearing. The original pointer remains readable by the deferred call. Removing the entry still prevents a subsequent lookup from reading it as a live owner.

## Temporary owners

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

A non-variadic call can borrow a [fresh slice](discard_test.go) made with constant length and capacity, including a slice with a named type. The compiler binds the allocation in the same temporary scope as a factory result. For `use(make([]byte, 65537), count())`, the allocation stays live through `count` and `use`. If either call fails, the normal [unwind path](fixedslice_linux_amd64_test.go) releases that allocation. A helper returning a view still requires a named source whose lifetime can cover later uses.

[Tests](operand_test.go) cover arithmetic, direct dereferences, length and capacity, nested calls, simple conditions, multiple returns and parallel assignments to scalar names. A failed right side leaves the original destinations intact. For an outer `&&` or `||`, the compiler evaluates the second operand and its cleanup only along the selected branch. An indexed read of a fresh slice or string can be the entire scalar right side. An enclosing expression may also use a constant index into a fresh fixed slice when its certificate proves the index below the length. A larger capacity grants no additional reads. The planner stops at a possible trap or an unknown evaluation order. Loop posts, deferred calls and goroutine launches have separate checks. [Examples](discard_test.go) · [Release tests](discard_linux_amd64_test.go)

## Short-circuit evaluation and recovery

The [logical expression pass](logical.go) evaluates eligible Boolean expressions in a branch, a loop condition, a plain assignment or a single return. Each completed operand writes one private Boolean. The next branch reads it before deciding whether to evaluate another operand. A failing call transfers control to cleanup before the enclosing assignment can change its destination. A loop checks its condition again after the post statement, including on a continue edge.

In a parallel assignment or call argument a logical expression occupies one position among the calls. The [operand planner](operandorder.go) keeps its branches together until that position. As in [rustc’s MIR builder](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_build/src/builder/expr/into.rs#L156-L193), each completed path supplies one Boolean value. The surrounding evaluation order follows [Go’s ordering pass](../walk/order.go).

```go
p, ok, q := cell(1), i == 0 || check(i), cell(2)
```

Suppose `p` and `q` already own cells and `ok` is new. The first factory runs before the condition. If `i` is zero, execution skips `check` and calls the second factory. If `check` panics, the compiler releases the first pending allocation before running the handler. Both original pointers remain in place. A check in an ordinary arithmetic operand can still fail [between stores](#recovering-between-named-stores). [Allocation traces](unwind_linux_amd64_test.go) cover skipped, taken and failing arms, including nested conditions.

The [generated programs](testdata/guards/logical_test.go) record the order of calls and the result observed after recovery. Varying the failing call independently from the Boolean inputs checks that a skipped operand cannot raise a panic. The [loop workload](testdata/bench/guardloop/main.go) checks normal termination and recovery in the same run.

## Allocating an initialized value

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

## Replacing an owned pointer

A local pointer can receive another allocation while the previous value is still needed to compute the new one. A move into an existing slot also works. A move ends read access to the old value. A whole-slot store can give the variable a new value in the same assignment or later.

```go
p := cell(1)
q := p
p = cell(2)
println(*q, *p) // 1 2
```

The [move check](check.go) preserves the declaration depth of a replaceable heap slot. It clears the slot on the path that moves. If only one branch moves, a later assignment must still release the earlier allocation on the other branch. A [guarded drop](replace.go) distinguishes these paths. The right-hand side cannot read the old pointer after the move. For example, `p = cell(*p)` at the third line fails if `q` needs exclusive ownership. Loop backedges must supply every owner that can be read before its next assignment.

A zero-initialized pointer can also be empty on one branch. For example, the following code uses `cell` as defined below.

```go
var p *int
if n != 0 {
	p = cell(n)
}
if p != nil && *p > 0 {
	println(*p)
}
```

The [nil check](nullable.go) proves that the slot holds an allocation on the right side of `&&` and in the body. The false edge of `||` works the same way. A scalar access without such a proof needs a [checked panic path](nullable_test.go), including cleanup of any earlier owners. A recovered nil dereference does not free an empty slot.

The [presence analysis](presence.go) also checks individual reads and writes along switch cases, loop conditions and joins. It stops at every assignment to the slot. A logical expression inside a call can establish a fact for the right operand but both paths rejoin before the next argument. For example, `show(p != nil && *p > 0)` is safe. In `showPair(p != nil, *p)` the first argument does not protect the second. The [truth-table test](nullable_internal_test.go) compares inferred facts with the possible states of three pointers.

The checker distinguishes an empty slot from a moved value. This rule requires a zero declaration with only whole-slot stores, nil comparisons and scalar accesses. Taking an address, creating an alias, capturing the slot or transferring the pointer disqualifies it. A nil comparison cannot restore access after a move.

The compiler [stages the calls and receives](receiveexpr.go) in a simultaneous assignment before updating any local. For example, the following assignment can block twice.

```go
a, mid, b = <-c, cell(i), <-c
```

If the second receive blocks, the original three destinations still own their values. Two temporary owners hold the first message and the new cell. If the worker is cancelled after matching the second message, cleanup also owns that delivery. If the call panics, the second receive never runs. [Release tests](refill_linux_amd64_test.go) count allocations and record the payloads at release. The [worker traces](pointer_channel_linux_amd64_test.go) check the order of handoff, cancellation and release.

This form requires named local destinations. A direct call mixed with a receive can take scalar literals and stable local scalars. A call through a function variable or a load through a pointer needs a separate statement. The [replacement check](replace.go) still rejects duplicate moves and a store through a live loan.

[Release traces](replace_linux_amd64_test.go) check a move into a nested block, a worker launch, a conditional transfer, a relay and two stores to the same destination. A field assignment using `new(value)` gets the same initializer ordering once [record splitting](aggregate.go) provides a local destination.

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

Pointer destinations must be whole local slots with matching types and independent cleanup. This includes simultaneous declarations and loop updates. A range over the backing storage and a stored closure capturing the owner prevent replacement. A deferred argument keeps the allocation it received at registration. A store ends that constraint on the new value along every path executing the store. A pending call can still constrain a path that bypassed the store. At a join, a fresh assignment can encounter a retained allocation, an unborrowed one or an empty slot. The [retention check](replaceaudit.go) requires a saved value on the active path and a conditional release on the inactive path if the slot may be empty. A read or a swap still requires an initialized source on every path. A loop must preserve every owner required at its header. The checker rejects a duplicate transfer, a moved source, a borrowed result used as a fresh allocation, a projection without an independent slot and replacement in a fixed allocation frame. It can place an otherwise local `new(T)` on the checked heap to give successive occupants the same cleanup convention.

After checking all function bodies, the compiler rechecks that each factory used in a replacement returns fresh storage. A [verifier](replaceaudit.go) interprets the generated assignment before optimization. It checks operand and store order and requires each allocation to be retained by one slot or freed once. Its proof covers the assignment block. The enclosing checker still handles control flow, deferred calls, cancellation and scope exit. [Lowering](replace.go) · [Verifier mutations](replaceaudit_test.go) · [Execution and allocation traces](replace_linux_amd64_test.go) · [Channel delivery and cancellation](pointer_channel_linux_amd64_test.go)

### Mixing owners and scalars

The [planner](mixedstore.go) handles named local pointer and scalar destinations. It stages calls in source order, saves reads that depend on the old values and keeps simultaneous transfers together for the [replacement check](replaceaudit.go). A check independent of earlier writes can still fail after a store. For example, suppose `p` and `q` own distinct cells, `i` is an unaddressed integer parameter and a handler can observe `p`. Consider each statement independently.

```go
p, n = cell(2), *p/i
p, n = cell(2), 42/i
p, n, q = cell(2), 42/i, cell(3)
```

When `i` is zero the first statement leaves the old `p` in place. Reading `*p` requires saving the whole expression before replacing `p`. The second statement replaces `p` before the division fails. The third calls both factories and replaces `p`, then releases the uncommitted second result. The handler sees the original `q` and `n`. The checker rechecks each staged factory against its return summary to exclude borrowed results.

When `p` and `q` are private, `p, n = q, *q/i` can save the scalar read before consuming `q` and check the division after the move.

A short declaration can replace a pointer while introducing another owner. In `b, p, n := cell(3), cell(4), 42/i`, suppose only `p` already exists. The new names enter scope at the end of the declaration. When the division fails after the replacement, the handler sees the new `p`. The compiler keeps the allocation for `b` in a private slot and releases it before the handler runs. When the division succeeds, the final transfer moves the pending allocation to `b`. The [cleanup tests](unwind_linux_amd64_test.go) check both outcomes, including an old allocation transferred to a new name. A live loan or a second move of the same input still prevents the transfer.

### Interrupting a pointer rotation

Consider `p, n, q = q, 42/i, p` with two private heap owners and an unaddressed integer parameter `i`. The division may fail after the first pointer store. The [planner](mixedstore.go) transfers the original allocation of `p` into a private slot in the same group that replaces it. The ownership state changes as follows.

| Point | `p` | `q` | Private slot |
| --- | --- | --- | --- |
| Entry | A | B | Empty |
| Before division | B | Empty | A |
| After successful assignment | B | A | Empty |
| Before recovery if division fails | B | Empty | Empty, A released |

A deferred handler may read `p` and see B. A handler that would read the empty `q` prevents this transformation and the checker rejects the program. A deferred argument that already borrows A can also prevent moving it. The empty state is internal to the checked implementation. No permitted read can observe it.

For longer rotations each source denotes its entry allocation. The first store that would overwrite a later input saves it once. A repeated store cannot change which allocation the later move receives. The checker rejects a duplicate input across the entire assignment, even if an intervening store refills that input. Each group uses the [replacement verifier](replaceaudit.go) and each pending allocation uses the [ordinary unwind checks](recovery.go). A short declaration reusing an existing destination still cannot split at a failing operand.

A [fuzzer](orderedstore_internal_test.go) interprets the generated transfers with allocation numbers and checks that every input needed by a later group remains uniquely owned at each possible exit.

[Execution comparisons](testdata/guards/mixedstore_test.go) · [Release order](unwind_linux_amd64_test.go) · [Rejection tests](replace_linux_amd64_test.go)

The [replacement benchmark](testdata/bench/replace/main.go) performs one million replacements through a non-inlined factory. On Linux/amd64 v1, two trials of 51 alternating process samples produced these results. Lower is better except for throughput.

| Median | Ordinary | Checked |
| --- | --- | --- |
| Whole-process elapsed time | 16.70 / 16.60 ms | 13.91 / 14.17 ms |
| Process CPU time | 14.19 / 14.14 ms | 11.78 / 12.15 ms |
| Million replacements per second | 59.9 / 60.3 | 71.9 / 70.6 |
| Sampled high-water RSS | 6,156 / 6,132 KiB | 20 / 20 KiB |
| Compiler invocation | 10.91 / 10.40 ms | 11.60 / 10.85 ms |

These runs include startup and the effect of different runtime sizes. The package compiler timing excludes linking. The RSS sampler can miss short peaks. Reproduce from the repository root on an available CPU with `GOMAXPROCS=1 GOAMD64=v1 CGO_ENABLED=0 GOFLAGS=-buildvcs=false taskset -c 0 python3 src/cmd/compile/internal/ownership/testdata/bench/measure.py bin/go --workload replace --samples 51`. [First run](testdata/bench/results/linux-amd64-v5-replace.json) · [Repeat](testdata/bench/results/linux-amd64-v5-replace-repeat.json)

## Keeping a view across append

```go
var s []int
s = append(s, 1, 2, 3, 4, 5, 6, 7, 8)
v := s[1:3]
s = append(s, s...)
s[1] = 42
println(v[0])
```

Here the first allocation holds eight integers. The second append outgrows it, so the view reads 2. If the slice had spare capacity for the second append, both headers would still address the same array and the view would read 42.

The [backward walk](reborrow.go) includes reads through derived headers. If the last read precedes growth, the compiler needs no extra cleanup slot. Otherwise a header declared once in a function, block or branch can keep the array alive. The source must be a live function-scope owner. A verified projection helper can supply the view, including through [generic wrappers](viewgrowth_test.go). A skipped branch leaves the slot empty. A view declared before the loop can survive many appends.

The [transfer](defer.go) copies the two-word release record into an empty slot and clears the current record. It does not copy elements. Another reader of the same generation saves an empty record. If an append actually grows the slice, its new allocation acquires the current record. The original allocation remains live through pending deferred calls, including during recovery. A direct deferred argument uses the same transfer after all arguments have been evaluated.

Rust's [drop elaboration](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_transform/src/elaborate_drops.rs#L165-L188) distinguishes cleanup that always runs from cleanup that needs a flag because only some paths initialize a place. For these Go slices the release record already carries that information. Its nil base means the slot has nothing to free. The slice itself can still be nonempty.

The [independent verifier](slicesave.go) follows each saved slot through the lowered branches and loops. It verifies that the copy and clear cannot be split by a control transfer. It follows projections and rejects a read through a sibling or descendant after release. [Mutation tests](slicesave_test.go) exercise this check without running the source checker. [Mapping traces](framesave_linux_amd64_test.go) and [cancellation tests](worker_slice_linux_amd64_test.go) check release order on actual exits.

In `copy(dst, []byte(s))` and `append(dst, []byte(s)...)` only the bytes are observable. The [compiler](clone.go) uses the string form of the builtin before checking lifetimes and panic paths. The string expression still runs once in argument order. A conversion used as a destination or stored for later access needs a separate proof.

A conversion such as `b := []byte(s)` can reserve more space than a fresh slice of the same length. A view can reveal the difference through a write after append. A checked append helper can also change the capacity policy by moving growth to its caller. The [growth check](slice.go) rejects a retained alias across either transformation. A reader that finishes before growth remains eligible. [Differential tests](testdata/guards/defergrowth_test.go) compare nil slices, literals and constant-size allocations against the ordinary compiler under five combinations of flags.

### Binding a view on each iteration

```go
var s []int
s = append(s, 1, 2, 3, 4, 5, 6, 7, 8)
for range 3 {
    old := s
    s = append(s, 9)
    s[0]++
    println(old[0])
}
```

The first append in the loop outgrows the array and the old view reads 1. The next two fit. The write reaches both headers, so the view reads 3 and then 4.

The [checker](slice.go) registers an empty cleanup slot with the owner before checking the loop. A return before the declaration on a later iteration still has to release the previous array. At the declaration, a nonempty current allocation record proves that the owner has acquired new storage. The compiler releases any saved array, transfers the current record into the slot and clears the current record. If the record is empty, the headers may still share storage and the slot stays unchanged.

Several declarations inside a loop can use this slot. For example, with the same initial slice, these two views see the same write even when the append moves the owner to a new array.

```go
for range 3 {
    old := s
    head := s[:1]
    s = append(s, 9)
    head[0]++
    println(old[0])
}
```

The [view analysis](frameview.go) follows each reader and its projections along every path. Between the two declarations above, no append can change the backing array. If an append occurs between declarations, the later binding might retire the earlier array. In that case every earlier reader must finish before the later binding. The check includes paths through the next iteration. A separate saved argument for a deferred call or a view outside the loop can keep another array live until return. The compiler rejects mixing those saves with the reusable slot.

Rust's [borrow dataflow](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_borrowck/src/dataflow.rs#L414-L446) distinguishes the end of a loan from an operation on the borrowed storage. Here an append may change the owner's array while an earlier loan is still live. The [verifier](slicesave.go) checks each guarded transfer separately from the lifetime of each reader. It requires one cleanup per shared slot on each exit.

[Tests](loopview_test.go) exercise branches, nested loops and exceptional exits. A [worker test](worker_slice_linux_amd64_test.go) checks cancellation and resumption while two views share an array.

A successful append establishes a minimum length within its block. When leaving a block, the [bounds analysis](extent.go) keeps only facts that hold on entry and exit. This prevents a later truncation from restoring a stale length. [Differential tests](testdata/guards/defergrowth_test.go) compare capacities and writes to both headers under five optimization settings.

## Following a slice cursor

A parameter can advance by a constant distance while its caller retains the allocation base. The [forward pass](slicelength.go) subtracts the distance from the current minimum length. At a join it keeps the weakest incoming bound. A loop backedge, including one through a post statement, must satisfy the same checks as the initial path.

```go
func scan(p []byte, ready bool) int {
	if !ready || len(p) < 5 {
		return 0
	}
	p = p[1:]
	return sum(p[:4])
}
```

A local slice can also serve as a cursor when its declaration borrows a live slice or a fixed array. For example, `data := buf[:n]` can advance with `data = data[i+1:]` while `buf` stays in place. The declaration resets length facts on each iteration. Views derived from a moving header reserve its full original capacity interval for overlap checks. A full slice expression at the declaration can narrow that interval. The owner retains the release obligation, even when growth requires keeping the previous allocation alive.

The [post-escape check](cursoraudit.go) verifies the declaration, immediate source, initial projection and each checked advance. It rejects extra writes, captures and missing steps. An advance can use a retained allocation only while that generation remains live. It cannot acquire a new generation or transfer ownership. [Local cursor tests](localcursor_test.go) exercise both constraints.

A variable step can come from an ordinary computation. After lowering, the [cursor check](advance.go) replays the [same analysis](readcount.go) used for slice expressions. Every incoming path must establish `0 <= n && n <= len(p)` for the current values of both operands. For example, `if n <= 0 || n > len(p) { return false }` allows `p = p[n:]`. The new header has no known minimum length. The next iteration must check again. A zero step is safe for slicing but supplies no evidence of loop progress. [Advance tests](advance_test.go) cover joins, backedges, changing headers and changing counts.

The same rule covers a string suffix, an explicit high bound of `len(p)` and the clipped slice `p[n:len(p):len(p)]`. A [worker](drainloop.go) can use a decreasing header length as its loop counter. The compiler checks every write and every path to the next iteration, including paths through a post statement. A guard can establish a positive step directly. A checked decoder can instead certify a positive step on nonempty input, as in `_, n := utf8.DecodeRuneInString(s)` followed by `s = s[n:]`. A width from an older header cannot certify progress for the new one. [Worker tests](cursorprogress_test.go) include imported generic code with both string and byte slice instantiations.

A [search result](lengthresult.go) may measure the consumed prefix as the initial length minus the length of the remaining suffix. Each write must preserve the suffix relationship. The result is strictly below the original length only if every path to the return proves that the suffix is nonempty. With a nonnegative index `i` and this strict bound, `p = p[i+1:]` consumes at least one byte without overflowing. A failed search that returns -1 still needs a guard.

The comparison belongs to the [operand that actually branches](flow.go). Short circuits may skip a later comparison. Negation swaps the two destinations. If both destinations are the same, neither outcome supplies a bound. An empty `if len(p) >= 4 {}` cannot justify advancing four positions. The [edge tests](capacitywindow_internal_test.go) enumerate the two length intervals and the possible values of an independent flag.

The [source test](testdata/guards/guards_test.go) generates conditions on two headers and an independent flag. It checks each program against every distinct input class. Run it from the repository root with `bin/go test -count=1 -v cmd/compile/internal/ownership/testdata/guards`. The test invokes this toolchain's compiler separately for each example so one prior diagnostic cannot suppress a later audit.

The [capacity check](capacitywindow.go) separately determines whether the borrower can distinguish spare capacity. A two-index slice can expose bytes past the length. A constant high bound must fit within the proved length, and the receiver of an unclipped window must itself ignore spare capacity. With a full slice ending in `:len(p)]`, the new capacity is independent of spare storage. All index expressions still need a bounds check or proof. [Multi-package cases](capacitywindow_test.go) · [Hash tails](testdata/compat/windowhash.go)

## Replacing a slice across scopes

A slice created in a nested scope can [move into an enclosing owner](slicestore.go). Both declarations need independent allocation records. A direct assignment from a checked factory, make or nil first stages the new value so that evaluation can still see the old one. Replacing the header transfers the backing allocation, clears the source record and releases the displaced allocation. The two records retain their lexical cleanup positions.

The checker drops stale length and capacity facts, including those that could reach a loop header on the next iteration. The [post-escape check](frameview.go) follows source uses and destination views independently. It rejects a surviving view of the displaced allocation, retained storage, incompatible joined borrows and possible stack storage. An assignment within a single scope can still represent a loan. The compiler does not infer an arbitrary mutable alias.

A zero-declared destination can borrow a stable source through its last use.
If the source is replaced while the destination is still in use, the
destination needs its own cleanup record. A transfer keeps the original
allocation even when the visible header is a [window](sliceprojection.go).
For example, the [tail command](testdata/tail/main.go) retains the final
32 KiB of the last full block across calls to `io.ReadFull`. At EOF it
can combine bytes from that window with a short final read.

After a send or move, the source variable can receive another allocation.
[Backward liveness](flow.go) stops at a verified replacement. A loop that
sends the same variable on each iteration must restore it on every path
to the next send, including a `continue`. Reassignment cannot revive an
earlier borrow of the same variable.

### Parallel slice assignments

Each destination must be a distinct local owner. A source can be a
local owner used once, nil, a checked allocation, a call returning a
fresh slice or a receive from a shared slice channel. For
`a, b = b, c`, the compiler moves the old `b` into `a` before moving
`c` into `b`. It frees the displaced array of `a` and leaves the cleanup
record of `c` empty. A cycle needs one temporary record. For example,
the [longest command](testdata/longest/main.go) reuses two buffers.

```go
if len(line) > len(best) {
	best, line = line, best
}
line = line[:0]
```

The swap moves the headers and their allocation records together. It
does not copy the line contents. [Allocation tests](slicestore_linux_amd64_test.go)
cover separate cycles in one statement, interior windows, nil and
non-nil empty slices, early exits and stale views. Indexed destinations
and duplicate sources need different proofs.

In `prev, cur = cur, <-in` both variables keep their original storage
until the receive completes. A closed channel provides a nil slice.
In `a, b = <-in, <-in` the first result lives in its own temporary
while the second receive waits. If shutdown interrupts that wait,
the worker releases the first result and both original allocations.
The [channel analysis](packetroute.go) preserves full slice headers
throughout a pipeline that needs these replacements. The same
[staging pass](slicestore.go) handles a failed allocation after a
successful call. No destination changes until evaluation succeeds.

## Returning a growing slice

A function can build a pointer-free slice and transfer the backing array through its ordinary Go result. The caller can grow it again or pass it to a second checked producer, including in a different package.

```go
func Compact(src []byte) []byte {
	dst := make([]byte, 0, len(src))
	for _, c := range src {
		if c != 0 {
			dst = append(dst, c)
		}
	}
	return dst
}
```

The [source check](sliceresult.go) requires each unnamed slice result to transfer a local owner, a [window into that owner](sliceprojection.go) or an explicit nil on each return. Different branches may transfer different arrays. A zero-value slice grown with append stays nil if no append executes. An empty make stays non-nil. The compiler tracks the selected array across loop iterations and forces its appends to use storage that survives return. The [frame audit](fixedaudit.go) reconstructs the live owner, allocation record, element width and releases of the other owners after escape analysis.

The caller derives the release size from capacity and element width. The [runtime](../../../../runtime/ownership_linux_amd64.go) uses the same transfer rule for returned slices and final byte-to-string conversions. An unshifted allocation of the required size passes directly to the new owner. For a shorter prefix larger than one Go page, the runtime tries to shrink a reservation larger than the largest pool span with `mremap`. Only a private mapping can exceed that limit. The new owner receives the address returned by the kernel.

If resizing fails, the original allocation remains live. As with a shifted base or a smaller prefix, the runtime copies the required bytes and releases the old allocation. For a slice the copy includes every element up to capacity, even when the length is zero. A zero-capacity window of a non-nil array stays non-nil. The [allocation ledger](ledger_test.go) checks the old and new extents and the eventual release size independently.

This contract covers direct synchronous calls with scalar, string, borrowed slice, pointer and borrowed record arguments. The argument loans end at the call. The returned storage must be independent of every input. It excludes named results, captured owners, interior pointers and mixed owned and borrowed return paths. Capacity can depend on stack placement and inlining. The compiler rejects observations of capacity affected by lowering, including through aliases and immediate arguments. A package summary records when a function reads only visible elements.

A [fresh result](resultlength.go) can expose its capacity when every return supplies an explicit three-index bound, a stable header derived from such a result, or nil. The compiler checks the bound itself against the source before relying on it. A result's length can separately be tied to a parameter. Both facts follow tuple positions across packages, and the frame audit reconstructs them from the actual transfers. A caller can reslice a stable header with `s[:cap(s)]`. Reassignment or growth prevents relying on its original capacity. Rebuild checked archives from before v181.

A [single-use private tail call](slicetail.go) can finish growing a local buffer. When the last statement returns the helper's result, the compiler can move the helper's body into the caller. Scalar arguments keep their original order. Distinct slice arguments identify the same headers throughout the handoff. Only a local may supply a growing buffer. The combined body undergoes the same borrow, transfer and cleanup checks as a function written in one piece.

[Accumulator helpers](sliceupdate.go) can also grow the same buffer at several call sites. For `b = encode(b, value)`, the compiler binds the helper's first parameter to the local header and evaluates the remaining arguments once, in order. An initial `nil` or `make` gets its own slot. The unified reader supplies fresh locals for each invocation. An early return saves the update and leaves each enclosing loop before its post statement. The checker sees the growth operations and cleanup edges together, including calls nested inside another helper.

For a closed import graph, a library can [export the typed body](../noder/ownershiptemplate.go) of a growing writer and its private helpers. These bodies have no callable entry point. A consuming package must expand each direct call, check the copied body and include its dependencies in the caller's checks. [Cross-package tests](sliceupdateimport_linux_amd64_test.go) cover forwarding, evaluation order, views that outlive growth and indirect calls.

The transformation excludes recursive components and frames with deferred calls, launches, recovery or captures. The [capacity check](slicecap.go) follows predecessors of a direct capacity read back to the original `make` or zero declaration. A write on any incoming path, including a loop backedge, prevents that proof. [Tests](sliceupdate_linux_amd64_test.go) compare stack aliases during both in-place growth and reallocation, exercise early returns and check repeated rune formatting with the allocation ledger.

The [allocation proof](initialcount.go) follows each length and capacity read separately. An initial capacity must still reach the read. A [length range](#checking-string-lengths-across-calls) can also follow replacements and branches. It evaluates intervals in source order, checking intermediate overflow, negative sizes and division by zero. For example, `3*len(s)/2` must fit before and after division. The same length bounds can discharge an encoder's argument requirement. They cannot justify observing a changed capacity or retaining a stale view.

For a replacement as well as a declaration, the [operand
planner](operandorder.go) stages computed lengths and capacities in
Go evaluation order. The existing owner remains live through any
failure in the new allocation. When the initial size no longer reaches
a read, the allocation proof can still bound that individual read by
the maximum representable storage for the element type. A zero-size
element gives no such bound. The calculation must fit at every step.


For a function returning a fresh string, the compiler can infer a maximum byte length on one immutable string parameter. It checks the entire interval up to that length and intersects the requirements of successive reservations. Direct callers must prove the bound or forward a sufficient [entry contract](rangecontract.go). An independently checked guard precedes allocation. An unknown length fails compilation. [Integration tests](builderinput_linux_amd64_test.go) cover forwarding and string escaping, and [proof tests](initialcount_internal_test.go) check interval arithmetic against arbitrary-precision integers and mutate entry guards. Rebuild ownership archives from before v196.

The private tail-call transformation requires a direct private helper with one reference, including uses hidden in initializers. Both frames must have a single unnamed slice result. Captures, deferred calls and recovery boundaries prevent the transformation. The [execution tests](slicetail_linux_amd64_test.go) cover early returns, overlapping arguments, retained views and growth during UTF-16 decoding.

[Deferred calls](defer.go) run after evaluation of the return operands and before releasing or transferring any result storage. An unmodified frame header can serve as its own deferred argument. The checker keeps its allocation live through replay. A header saved across growth can own a different generation and cannot be used for this transfer.

An unconditional local handler can recover from an explicit panic or a checked implicit fault. If the fault precedes the return, [unwinding](recovery.go) releases all candidates and returns a nil slice with zero values in the remaining slots. If a deferred call panics after evaluation of the return and another defer recovers, the [selected results survive](sliceexit_linux_amd64_test.go). A nil slice is a valid ordinary result, so callers cannot use it as a signal for an escaping panic. Producers that need to propagate a panic remain unsupported.

Direct returns such as `return make([]byte, len(src))` and `return decode(src)` use the same checks as a local declaration followed by a return. The compiler visits callees before their wrappers and verifies the original result temporaries before creating a local owner. Recursive calls cannot establish this forwarding proof for each other.

An independent result may have the same length as an input. In `func Transform[T ~byte|~int](p []T) []T`, a result allocated with `make([]T, len(p))` can be indexed by the caller's `range p`. The [analysis](resultlength.go) follows one path to find a candidate parameter, then proves the relationship on every path to every return. A shortened view, an append or a nil alternative prevents publication of that result's length. The storage transfer can still be valid. The caller needs a separate bounds check in that case.

The checked archive records a parameter index for each proven result. It carries no capacity guarantee beyond the length. The [frame audit](fixedaudit.go) verifies the argument supplying each length and follows the actual returned headers to checked allocations. The runtime borrows the address of the local allocation record only for the transfer. The [cross-package tests](resultlength_linux_amd64_test.go) cover reordered tuples, generic instantiations, rotation and mismatched arguments. Rebuild ownership archives from before v176.

One call can return several independent slices interleaved with scalars, small pointer-free records or arrays, and a checked trailing error. The owned slices can have different element types. For example, a generic decoder can return `([]T, int, []byte, error)` when both allocations are independent and the element types pass the storage checks. A [borrowed result](viewtuple_test.go) instead requires one proven input source for all its views. The compiler checks each instantiation with its own layout and input positions. A dictionary cannot supply a borrow or an allocation proof.

Each slice destination must be a newly declared local or a blank identifier. The [tuple check](sliceresult.go) verifies one evaluation, including the correspondence between the result fields and the caller’s temporaries. Each acquisition is identified by the call and result index. Each blank receives a temporary owner that can be released immediately. A non-nil error carries no information about ownership. A decoder may return useful output alongside a failure.

The return path stages fresh operands in order and tracks the set of transferred roots. An intervening failure releases just the initialized owners. On success the cleanup sequence skips every transferred root and releases the others in reverse order. The [post-escape audit](fixedaudit.go) checks the live roots, storage records and element sizes independently. Two views of a single array cannot satisfy two ownership obligations. [Tests](multiresult_linux_amd64_test.go) cover forwarding, partial success, projections, discarded results and interrupted evaluation.

A [generic slice factory](genericresult_linux_amd64_test.go) must pass the same body, storage and exit checks in every package that emits an instantiation. A shape signature in an archive cannot certify a transfer. The [adapter check](dictionary.go) verifies the hidden dictionary, exact parameter order and all result temporaries before accepting a compiler-generated forwarding wrapper. A concrete exported caller can publish its verified result contract to importers. Named scalar elements and slices of pointer-free data still need the usual element layout checks.

The [UTF-16LE converter](testdata/utf16le/main.go) returns a fresh block and a copy of the unfinished input state. A read can end between surrogate halves and even between the two bytes of a code unit. One goroutine assembles the blocks. Another decodes them with `unicode/utf16` and writes UTF-8. The [streaming test](utf16le_linux_amd64_test.go) exercises split sequences, malformed input, a failed output descriptor and queue cleanup. [Recovery tests](slicetuple_linux_amd64_test.go) distinguish zero copies before return from committed records and arrays after return.

The [reverse converter](testdata/utf8to16/main.go) keeps an incomplete UTF-8 sequence across reads. It scans complete runes, transfers a rune block to the writer and compacts the unread suffix with an overlapping copy. At EOF it converts each remaining malformed byte to U+FFFD. The writer calls the standard UTF-16 encoder and continues draining blocks on output failure. The [stream tests](utf16le_linux_amd64_test.go) compare both directions with whole-input conversions and track live storage during normal and failed writes.

The [stereo splitter](testdata/stereosplit/main.go) separates interleaved 16-bit samples into two growing buffers and sends them to separate writer goroutines. Its [streaming test](stereosplit_linux_amd64_test.go) checks both output channels byte for byte and bounds live storage across the input buffer, pending results, queues, writes and growth.

The [hexadecimal decoder](testdata/unhex/main.go) returns a byte slice, a pending nibble and an error from each block. [Tests](slicetuple_linux_amd64_test.go) check split digits, partial output, cross-package forwarding and the peak number of simultaneous allocations.

The [stream converter](testdata/dos2unix/main.go) uses a worker to normalize CRLF across input blocks. The [transfer tests](sliceresult_linux_amd64_test.go) compare stream output, exercise independent package builds and check that every acquired generation is released exactly once.

## Fixed slice results

A named function can return an owned slice with a single statement such as `return make([]byte, 0, 4097)`. The factory can take scalar parameters and must return one unnamed slice type with supported pointer-free elements of 1 through 128 bytes. Length and capacity are constant, and capacity is positive. A declaration such as `buf := packet.New()` can appear inside a branch or loop. The result owns the entire backing allocation, even when its length is zero. It supports direct reads, immediate slice borrows, iteration and exclusive self-append. Local and imported factories establish the same initial length. A dominating append can raise this lower bound. A conditional append can leave it unchanged. Capacity alone cannot justify an index. After escape analysis, the compiler rechecks the owner, callee and allocation facts that justified each binding. The first allocation seeds the growth record. Subsequent growth replaces that record, and cleanup releases its current base and byte count.

The adopting function can take synchronous borrows and return multiple scalars. It can combine returned slices with fresh pointers, local growing slices, maps, private channels, scalar callbacks and eligible direct defers. A tracked pointer can move to a new binding in the same block. Keeping a slice view across replacement, moving the pointer to an inner block, capturing these owners in a closure or registering a deferred borrow of them requires more lifetime information. The checker rejects those cases.

For example, `s := packet.New(); p := counter.New(); *p = len(s)` can own the returned slice and pointer in the same function. Either acquisition can come first. A second compiler pass reconstructs allocations, moves, loop and switch targets, and the exact release order from typed IR after escape analysis. It verifies reverse-order cleanup of every live allocation on a normal exit. A `break` may leave a switch or loop. A `continue` inside a switch preserves the owners outside its enclosing loop body. The `-m=2` diagnostics report sizes, exit counts and eligible optimizations. [Compiler tests](mixed_test.go) · [Switch tests](switch_test.go) · [Mapping and worker tests](fixedslice_linux_amd64_test.go)

A verified zero allocation can sometimes be eliminated. Fixed slice results carry a proof of the entire allocation expression across packages. For fresh pointer results the optimizer must inspect the local body. The compiler requires a direct call without arguments and checks every use. It can fold length and capacity and replace constant-index scalar elements and direct scalar dereferences with independent temporaries. Borrowing the address, moving the pointer, growing the slice, using a variable index or calling an ordinary slice or pointer factory marked `//go:noinline` retains the physical storage. The transformation is disabled by `-N` or `-l` and has a budget of 32 new temporaries per function. [Scalar replacement](scalarize.go) · [Trace tests](scalarize_linux_amd64_test.go) · [Rust scalar replacement](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_transform/src/sroa.rs)

## Scoped allocation benchmarks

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

A function returning one scalar can share the final releases of fixed allocations even when different paths acquire different owners. For example, suppose two exits release `c, b, a` and another releases `d, b, a`. The first two can jump to the release of `c`. The last releases `d` locally. All three finish at the same releases of `b` and `a`. Result evaluation and deferred calls stay on their original paths.

The [frame audit](fixedaudit.go) records the staged result, owner identities, sizes and order at each exit. Before rewriting a return, [walk](epilogue.go) verifies that each block still occurs once and matches its record. A release can share code only with a release of the same owner and size followed by the same remaining actions. The compiler emits only forward jumps after the worker progress check. It keeps guards and dynamic release protocols separate.

[Generated checks](epilogue_test.go) follow the emitted jumps and compare the returned value and release order with the original list at every exit. The [native trace](fixedslice_linux_amd64_test.go) checks allocations, deferred output and releases with and without optimization.

For 64 interleaved owners and 64 exits, sharing reduced the checked function’s native text from 79,141 to 4,194 bytes. In 21 randomized rounds the checked package took 39.93 ms median to compile compared with 14.44 ms in ordinary Go. With 1,024 owners and one exit, compilation took 197.2 ms and 72.4 ms respectively. The compiler still checks each exit separately. [Samples and native text sizes](testdata/bench/results/linux-amd64-shared-cleanup.json)

To reproduce from the repository root, substitute an available CPU number for `N`. Add `--debug` to the first command for the unoptimized profile.

```sh
GOMAXPROCS=1 GOAMD64=v1 GOFLAGS=-buildvcs=false taskset -c N python3 src/cmd/compile/internal/ownership/testdata/bench/measure_fixed_slices.py bin/go --workload mixed --samples 31 --calls 100000
taskset -c N python3 src/cmd/compile/internal/ownership/testdata/bench/measure_allocation_frames.py bin/go --samples 21
```

## Earlier fixed-slice measurements

For an inlineable factory returning one byte with capacity 184, the median cost per return was 11 ns in ordinary Go and 53 ns in ownership mode. Each of 31 randomized rounds measured 10,000 calls and subtracted its own zero-call control. Including startup, the same workload took 0.95 ms in ordinary Go and 0.75 ms in ownership mode. At capacity 4,097 the earlier 4 KiB pool required a mapping and unmapping on each call. The ordinary and checked costs per return were 55 ns and 1,646 ns respectively. Disabling factory inlining in both modes gave 427 ns and 1,685 ns. Resident memory at the completion of the 10,000-call inlineable mapped workload was 1,684 KiB in ordinary Go and 24 KiB in ownership mode (medians of five separate measurements from Linux `smaps_rollup`). The corresponding zero-call controls used 1,660 KiB and 24 KiB. This measures pages resident after the final release. Run `GOMAXPROCS=1 GOAMD64=v1 GOFLAGS=-buildvcs=false taskset -c N python3 src/cmd/compile/internal/ownership/testdata/bench/measure_fixed_slices.py bin/go --samples 31` from the repository root, replacing `N` with one available CPU number. [Samples, controls, CPU, memory and compile times](testdata/bench/results/linux-amd64-fixed-slices-reviewed.json)

To measure compiler scaling across 1, 128, 512 and 1,024 live slice results, run `bin/go test -run=^$ -bench=^BenchmarkFixedSliceAcquisitions$ -count=5 cmd/compile/internal/ownership`. The benchmark starts a fresh compiler for each sample and includes ordinary builds of the same source.

## Method receivers and arguments

### Replacing a buffer through a method

A [method](buffermethod_test.go) can allocate a new slice, copy data
and publish the new header to a private receiver. For example,

```go
func (b *Buffer) Grow(n int) {
	if len(b.Data) < n {
		next := make([]byte, n)
		copy(next, b.Data)
		b.Data = next
	}
}
```

The compiler checks the method body again in the importing package.
It binds each argument once and splits the receiver into local fields.
The caller's ordinary allocation, loan and cleanup checks then see
the same sequence as a direct assignment. A method that only modifies
elements through a borrowed header can retain its normal calling
convention. Whole-record resets retain their separate identity checks.

A [counted loop](counter.go) can supply the size when the initializer
and guard bound the counter and the step cannot wrap. The interval
expires before the post statement. A write in the body invalidates
the induction proof. A clamp such as `min(len(text)/2, limit)` must
account for the intermediate arithmetic as well as the final size.

The old allocation remains live while the copy reads it. A failing
size check leaves the old owner responsible for cleanup. On success
the replacement takes that responsibility. The [allocation ledger](buffermethod_linux_amd64_test.go)
checks both paths, including a panic after replacement. A live window
into the old allocation can still prevent replacement.

A [constructor](recordtree.go) can also install a top-level function
in a field. The function type alone grants no borrowing rights. After
field projection, all paths must identify the same target and its
ordinary result contract must justify any returned view.

### Stateful calls in conditions

A [checked record method](recordaccess.go) can advance a cursor, update
a buffer or clear an error while producing a value. In
`for i := 0; i < limit && c.Next(); i++`, the call runs on entry and
after each post, including on a `continue`. A false limit test skips
the call. A false result from `Next` skips the body and post but keeps
the method's effects.

The [operand analysis](erroroperand.go) uses the same call ordering
as ordinary assignments and preserves conditional evaluation. It
projects a pure field query directly into the condition when possible.
This keeps bounds such as the free space in a writer available to the
buffer proof. A competing transfer requires the query result at its
original call position. The checker verifies all projected stores with
the caller's actual owners and bounds. A previous check of a saved
error cannot justify reading the field after a call has cleared it.

[Tests](recordoperand_test.go) exercise imported methods, composition,
conditional stores, repeated checks and short writes. These rules do
not transfer an escaping header, retain an address for another task,
or establish a lifetime for an arbitrary callback result.

### Receiver contracts

A method on a zero-size struct can return literal text, as in `binary.BigEndian.String()`. The [declaring package](method.go) verifies the single return and the [method directory](methodsummary.go) records whether a body is available. An omitted method cannot shift the effects of the next declaration.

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

A [local pointer](localborrow.go) can point at a scalar field or constant array element inside a small pointer-free local. For example, `p := &a[9]` and `q := &a[10]` may be passed together to a function that writes through both. Two names for the same element may be used for independent reads or successive writes. A simultaneous loan that includes a write requires disjoint storage. The compiler saves the root and byte range and [checks both again](localborrow_test.go) after escape analysis. A changing index, a retained address or a pointer that escapes the frame fails this check.

For local loans such as `v := &p.Rows[1].Right`, the [flow analysis](flow.go) resolves the full field and constant array path. A borrow can remain live across disjoint writes or a method that accesses only `p.Head`. Dynamic indices require a conservative overlap check. When the borrow ends before a channel send, the owner can move. [Transfer tests](pointer_channel_linux_amd64_test.go) check the original allocation address on the round trip and when a reply is cancelled.

The vendored `golang.org/x/crypto/cryptobyte/asn1` package builds without source changes. Its two tag methods produce the same results as ordinary Go for all 256 tag values. Promoted wrappers, stored method values, generic receivers and deferred method calls remain outside this subset. [Method tests](method_test.go) · [Worker lifetime test](method_linux_amd64_test.go)

## Stored functions and closures

A stored local function must be initialized directly with its function literal. Every use calls that same function. The compiler verifies the binding before and after escape analysis, then emits direct calls to one function body. For example, with `total := 0` and `add := func(n int) { total += n }`, successive calls to `add` update the same `total` that the enclosing function reads. A mutable capture stays in that frame through every call. The checker rejects an expression such as `total + next()` if `next` writes `total`, because Go leaves the order of the read and call unspecified. Loop-header captures, escaping function values, deferred calls and goroutine launches through the binding are outside this subset. The lowered local function binding is unavailable to the debugger. The inventory checks the typed body presented by the front end. Code removed by constant folding, such as the body of `if false`, has no run-time uses to inventory. [Binding analysis](closure.go) · [Direct call tests](closure_test.go)

After inserting cleanup, the compiler independently verifies a subset of functions with one top-level pointer acquired from a direct factory with scalar arguments. These functions use integer or boolean parameters and results, field or element access through the owner, blocks, conditionals and normal returns. The verifier records the acquisition before rewriting, checks reads while the owner is live, and checks the release target, pointer type and exact byte size on each reachable normal exit. The existing compiler diagnostic `-m=2` reports the owner and exit count for each function verified. Moves, pointer arguments, pointer comparisons, blank assignments with untyped destinations, local maps and slices, loops, defers, captures and concurrent transfers lie outside this additional check. The ordinary ownership rules still apply to them. Panic and unwind edges are outside this normal-exit analysis. The ownership linker rejects reachable calls to the standard panic runtime.

A stored closure can read through an enclosing pointer to pointer-free data. For example, `get := func() int { return p.Count }` reads the live owner's current count each time it runs. A host may write the count between calls or transfer the owner after its last call. The compiler checks liveness at every invocation, including after a conditional move or channel send. It accepts integer, floating-point and boolean loads, struct fields and constant in-range array indices. It rejects rebinding the pointer, writing through it inside the closure, taking an address, forwarding the pointer or calling the closure after a transfer. A worker cancelled during a pointer exchange releases its outstanding payload through its private cleanup slot. Before dead-store elimination, the compiler verifies that every captured local backed by the heap has a slot, each slot is initialized once per binding, and moving to another local immediately clears the old slot. A captured local without a slot must originate in a stack allocation. Before emitting an object, the compiler follows each incoming borrowed address through SSA and verifies it only reaches scalar loads, including through a spilled parameter in a debug build. [Borrow checks](closureborrow.go) · [Projection and transfer tests](closureborrow_test.go)

In the one-million-call pointer-read benchmark, median process CPU time including startup was 1.54 ms in ordinary Go and 1.68 ms in ownership mode across 31 alternating samples. Median elapsed time was 5.13 ms and 4.30 ms respectively, while p95 elapsed time was 13.23 ms and 21.97 ms. The workload uses one pointer and a fixed-size pair of integers. Run `measure.py /path/to/go --workload borrowclosure --samples 31` to reproduce the comparison. [Full results](testdata/bench/results/linux-amd64-8e70d52f-borrowclosure.json)

The closure benchmark calls a mutable accumulator one million times and verifies its final value. In 31 alternating Linux/amd64 runs, median process CPU time was 2.64 ms for ordinary Go and 1.80 ms with ownership. Median elapsed time including startup was 6.21 ms and 3.43 ms respectively. These measurements include scheduler contention on a shared machine. Reproduce with `python3 testdata/bench/measure.py /path/to/bin/go --workload closure --samples 31` from this directory. [Measurements](testdata/bench/results/linux-amd64-57f956e0-closure.json)

[Stored and returned closures](closureaggregate_test.go) can capture pointer-free records and arrays of 1 through 128 bytes. Each returned closure has its own copy of the factory arguments. A stored local closure sees the same variable as its enclosing function. An expression such as `a[1].x + next()` can read one field while the call updates `a[0].x`. [Order checks](closureorder.go) compare byte ranges and assume that a variable index can touch any element.

A local variable declared as a named nonempty interface can hold a named integer, floating-point value, Boolean, pointer-free record or array of the supported widths. Start with a concrete value, as in `var x I = T(a)`, and call a method with `x.M(b)`. A method can take scalars and synchronous pointer and slice borrows, with at most one scalar result or a checked error result, optionally preceded by a scalar or small pointer-free aggregate. Two overlapping arguments are allowed only if every possible target reads both without writing. Each value assignment copies the concrete receiver. [A single concrete pointer receiver](interfaceaggregate_test.go) can move or borrow a local pointer. The usual alias and lifetime checks apply to the concrete call. The pointer binding cannot be reassigned, mixed with value receivers or captured. A binding with a single receiver type calls the method directly. For two to four concrete types, the compiler stores a tag and a typed slot per receiver. A generated function tests that tag and calls the selected method directly, preserving the surrounding expression’s evaluation order. The original interface binding is absent from debugger variable lists after lowering, including in unoptimized builds. See [passing an interface](#passing-an-interface) for parameter contracts. Interface results, nil, captures, assertions and generic hosts are outside this lowering. [Interface lowering](interface.go) · [Interface tests](interface_test.go)

## Parsing borrowed text

A range over `[]byte(s)` reads a byte at a time. The loop copies the index
and element, so it cannot inspect the temporary slice's capacity or modify
the underlying bytes. The checker keeps owned storage alive until loop
exit and verifies the conversion and its sole consumer again after lowering.
A conversion stored in a variable has different obligations.

An equality test against a literal fixes the matching byte length.
Only a mismatch with the empty string proves a positive minimum. A
saved `n := len(s)` can justify advancing a cursor if every incoming path
still provides at least that length. This includes loop backedges.

A [divisor proof](divisor.go) follows paths on which a local integer
might still be zero. A comparison can eliminate one edge and a nonzero
constant assignment can eliminate both. Address-taking, capture, a
write that could restore zero or a narrowing conversion invalidates
this proof. The compiler retains the ordinary divide check in that case.

## Local error messages

A private [error adapter](errortail.go) in the last result position
can share its caller's error bindings. For example, a parser may return
`n, annotate(input, err)`. The earlier result must be a literal or an
unaliased local scalar. Reading it on each exit then gives the same
value as reading it before the call. The unified reader supplies a fresh
body and fresh locals. The adapter's error parameters must remain
immutable. Scalar and string arguments get independent bindings. A
defer, capture or recovery boundary prevents this transformation.

Only leaf adapters qualify. Ordinary error analysis checks each rewritten
exit, including cause identity, the caller's use of the error, and
cleanup of copied input and temporary messages. A projected error does
not retain diagnostic text. Accessing the message requires a full error
representation and is rejected if only the cause was preserved.

For a [scalar error](errorcode.go), the defining package can prove that
`Error` returns a literal or selects one by switching on its receiver.
The caller compares the concrete package, type and exact value. This
preserves different identities for codes with identical text, including
the empty string. No user method runs early. Effects, custom matching,
cause traversal and dynamic messages require separate checks.

A binding such as `err := errors.New(text)` can test `err != nil`, compare against another fresh binding and call `err.Error()`. Two calls create distinct errors even with identical text. The [compiler](errormessage.go) verifies that the constructor always returns a fresh pointer to a record holding exactly the argument and that the method only reads that field. It exports this result contract for checked callers. The same proof works for a user-defined constructor.

The local representation borrows the original string. A [trace test](snapshot_linux_amd64_test.go) checks that a snapshot remains live until its text is consumed. Taking the address of the error, copying it, capturing it, replacing it or returning it through general interface code requires additional proofs. [Acceptance and rejection cases](errormessage_test.go)

A checked function can return `error` alone or after scalars, small pointer-free aggregates and [borrowed slice results](viewtuple_test.go). All returned slices must name the same incoming storage, even on failure. For example, the [numstat reader](testdata/numstat/main.go) consumes the prefix returned with `io.ErrUnexpectedEOF`. Testing or discarding the error does not release the prefix. A new allocation cannot be returned under this borrowing contract.

A function can return a fresh error record such as `&Fault{Path: name, Err: err}` if every field initializer is inert. The compiler preserves preceding calls that produce the inner error. A call, index or division in a field initializer prevents this transformation. The record itself needs no allocation when none of its fields escape. The [observation analysis](errorpresence.go) follows possible sources through copies, tuple assignments, loop backedges, named results and forwarded calls. Each slot permits only observations supported by every source. A nil guard proves presence but cannot restore a discarded message.

The [cause check](errorcause.go) recognizes a pointer receiver whose entire `Unwrap() error` body returns a direct error field. An embedded field, a custom `Is` or an unverified body leaves only nil tests, forwarding and discard. The [method directory](methodsummary.go) records the field independently of permission to call the method. A caller can compare a verified wrapper against a known sentinel and use `errors.Is` with a known target. Only the latter follows the cause, and only in the first argument. Even a wrapper around nil is non-nil.

The outer identity tag distinguishes a fresh wrapper from nil, a fresh message and a sentinel. For wrappers the second slot holds the innermost matching tag. Rewrapping copies that tag, so nested errors retain no reference to an earlier record or its path. The compiler rejects message access, direct traversal and comparisons that require the identity of two fresh records. The [archive tests](errorpresence_test.go) check that a change to a method body invalidates an older caller.

The slice source, possible writes and capacity effect travel with the error contract across packages. The final error occupies two static string slots in the checked calling convention. Neither slot can supply backing storage for a returned slice. The [tuple verifier](results.go) checks every temporary, declaration and result position against the original signature before the error is split. The leading values keep their order even when the caller ignores some of them. When dead-local elimination replaces a discarded assignment with `_ = 0`, the [final check](fixedaudit.go) verifies the original result slot and the exact generated zero. [Inference](errorflow.go) follows local and imported functions through forwarding calls, short declarations, subsequent assignments and named results. Each path must lead to nil, an immutable package error, a verified constructor with literal text or a checked record. A recursive group cannot certify itself. The [compiler](errorresult.go) passes static text and an identity tag in place of the interface. Only nil has the empty tag. Two fresh return values cannot be compared with one another.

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

The [record splitter](aggregate.go) gives each direct field and constant array index its own binding before error inference. For example, after `r.n, r.err = read(b)`, a check on `r.err` permits a call to `r.err.Error()`. A write to a sibling leaves the proof intact. A new assignment to `r.err` invalidates it. Replacing the whole record creates fresh bindings and [retires displaced owners](errorflow_linux_amd64_test.go). This requires a local record with no observable identity. The proof does not cover dynamic indices, captured records or fields accessed through an arbitrary receiver.

[Named results](erroroutput.go) start at zero. An interrupted assignment leaves the last complete pair available to the recovering frame. An explicit discard still executes the call and its argument effects once. The representation excludes dynamic error payloads, address-taking, aliases that expose identity, closure capture, indirect calls and unchecked access to the message.

For a return such as `return n, validate(n)`, the [operand pass](erroroperand.go) can bind a direct error call separately when the preceding results are literals or stable local values. The pass runs after identification of error constructors so it preserves their identity. It leaves earlier calls, addressable aliases and potentially trapping expressions in place.

A [deferred direct call](defer.go) can return a checked error alone or after scalar results. The caller evaluates and saves its arguments at registration. Normal deferred loan checks apply until replay. On return or panic the caller executes the call in reverse registration order and discards the results, including both static strings. This rule cannot discard a returned owner. [Cross-package tests](errorresult_test.go) cover conditional registration, loops, recovery and conflicting borrows.

## Package errors and I/O methods

For a declaration such as `var ErrDone = errors.New("done")`, the [compiler](sentinel.go) checks the initializer and consumes each reference. Taking its address, writing through an import or constructing the message with a side effect fails the check. Export data carries the literal and the original declaring package path and name. Direct copies in package initializers retain that identity through successive imports. The reader checks both lengths before publishing a fact. This keeps two errors with identical text distinct across packages. [Import tests](sentinel_test.go)

A checked local can start with `var err error`, an explicit nil, a package error or a checked call. In `if err == io.EOF`, the true arm proves that `err.Error()` has a receiver. The false arm can still include nil. The same proof applies to [verified comparisons](errorcompare.go) such as `errors.Is(err, io.EOF)`. Comparable, unwrapped messages qualify. The compiler also checks the Linux matches of syscall.Errno against supported package errors. For example, `errors.Is(syscall.ENOENT, fs.ErrNotExist)` succeeds. Reversing the arguments or using `==` gives false. The [portable file errors](filesystem_test.go) exported by `os` and `io/fs` have the same identities. An [owned record](readfile_linux_amd64_test.go) can keep the error from `os.ReadFile` alongside a snapshot of its contents through parallel assignments. User-defined matching and traversal beyond the checked field projection remain unsupported.

A [local copy](errorflow.go) such as `saved := err` takes a snapshot of
the message and identity tag. Clearing `err` leaves the snapshot intact.
A nil test applies only to the binding it checks. In a [comparison](erroroperand.go)
such as `done || next() == io.EOF`, the call runs only on the edge
that evaluates its operand. Testing a direct result against nil, a
certified sentinel or a constant Errno puts the checked assignment on
the identity slot. Both result slots are verified, including the unused
message. The normal failure guard runs before the comparison. A [frame
audit](fixedaudit.go) checks the identity slot independently in the
presence of live allocations. Record methods that expand to field
transfers need a binding before expansion. Their short-circuit edges
are preserved by the statement pass.

For `x == y` and `x != y` between local errors, the [reaching value
analysis](reaching.go) must prove that at least one operand always holds
nil or a package error at that comparison. The proof follows copies,
parallel assignments and loop backedges. A swap reads both incoming
identities. Fresh errors share a tag that distinguishes them from nil
and package errors. It cannot distinguish two fresh objects, so the
compiler rejects comparisons that might require that distinction.
This equality rule does not authorize a dynamic target for `errors.Is`.

A private record can use [functions and methods](recordaccess.go)
to save, replace and return its error and scalar fields. For example, a worker can pass
a single read directly to `p.Record(io.ReadFull(r, buf))`.

```go
func (p *Progress) Record(n int, err error) {
	p.Total += n
	p.Last, p.Err = n, err
}

func (p *Progress) Take() (int, error) {
	n, err := p.Last, p.Err
	p.Last, p.Err = 0, nil
	return n, err
}
```

A function or method can work on several private records. For example,
a reader and a writer can have separate counters and share a pending
error when they refer to the same stream.

```go
func Transfer(dst, src *Progress) {
	dst.Last, src.Last = src.Last, 0
	dst.Err, src.Err = src.Err, nil
}
```

The signature identifies the record pointers. Each must refer to a
local value or a fresh local allocation. A forwarding helper can repeat
or reorder its record arguments. The compiler checks the body before
expansion and checks imported bodies again. Each field access must
start at one of the original parameters. The verifier permits scalar
and error fields here. At least one operation must access an error
field. A signature alone gives no permission to change a field.

Two parameters can refer to the same storage. In `Transfer(&s, &s)`
the second write of each pair wins, leaving both fields clear. Each
record binding stays fixed throughout expansion and the remaining
arguments keep their original order. The caller evaluates a tuple
producer once. All inputs are saved before the first
field change. If an earlier read could observe a later argument's side
effects, evaluate the arguments into locals first. The method may use
field assignments, snapshots, integer updates that cannot trap and an
optional return. A parallel store saves every incoming value before
committing the writes from left to right. Callers can bind fresh names,
discard results or forward them. [Tests](recordaccess_test.go) cover
local and imported methods, explicit arguments and alias rejection.

A field transfer can call another transfer on the same unchanged
record, even at a different argument position. The compiler checks callees first using Go's call graph.
It snapshots arguments, expands each direct call, then checks the
resulting body again. The importer repeats this process on its
private copies. Recursive calls cannot justify expansion. A size
budget bounds duplication when methods share callees.

The [body check](recordcheck.go) validates nested conditional updates
and early returns. Every path through a method with results must
supply them. Before expanding a call, the [exit transformation](recordexit.go)
saves each return value in a private local and guards the remaining
statements with a completion flag. The caller commits destinations
once, after the paths join. This preserves receiver updates and result
snapshots even when a destination aliases a field. The checker
verifies the transformed body before publishing it.

Each named result has a distinct zero-initialized binding for each call.
A bare return snapshots the current outputs. An explicit return uses
its own operands, including when two names trade places. The verifier
rejects an address or capture of a result and checks every write against
the method's private bindings and receiver fields. [Stream tests](countwindow_linux_amd64_test.go)
use a method that copies a read count into a named result before testing
the input and returning the associated error.

Conditions can compare the receiver's
fields, parameters and local snapshots, including tests against nil
or a package error. A call in an if initializer runs once, before
either branch. Each branch has its own local declarations. The
caller must test the error again if an update can invalidate a guard.
For example, this method keeps the first failure across several calls.

```go
func (p *Progress) Update(n int, err error) {
	p.Total += n
	if p.Err == nil {
		p.Err = err
	}
}
```

The [method directory](methodsummary.go) records the arity of a field
transfer including its receiver. A consumer rechecks the imported body
before splitting the record into local fields. A method value, deferred
invocation or retained receiver address cannot use this proof. Rebuild
ownership archives made before v178.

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

The [read loop](testdata/bench/readloop/main.go) switches between a byte reader and a reader represented by an empty struct. A generated dispatcher forwards both results. Every possible target needs a checked method body. A single pointer receiver may update its state. A [private field](#switching-a-stored-receiver) can bind a new pointer through a separate slot. A single pointer slot still requires one definition. Converting a method to a stored function or exporting an arbitrary interface value remains unsupported.

## Stored receivers and copies

A checked local record may hold an interface in a field, a nested field or a constant array element. The [record pass](interfacerecord.go) exposes these bindings before the compiler specializes calls or chooses the error calling convention. Reading a field before initialization, keeping its address, or selecting a receiver with an unresolved index cannot establish a concrete binding.

A [record method](recorddispatch_test.go) can make a synchronous call through a stored interface. For example, a method can fill a buffer from a reader supplied by its caller.

```go
type Buffer struct {
    Input io.Reader
    Data  []byte
    Used  int
    Err   error
}

func New(input io.Reader, size int) *Buffer {
    return &Buffer{Data: make([]byte, size), Input: input}
}

func (b *Buffer) Fill() (int, error) {
    if b.Used < 0 || b.Used > len(b.Data) {
        return 0, io.ErrShortBuffer
    }
    n, err := b.Input.Read(b.Data[b.Used:])
    b.Used += n
    b.Err = err
    return n, err
}
```

A method can also [forward a field and an interface argument](recorddispatch_test.go)
to the same synchronous helper. The unified reader uses the concrete
input of a constructor to distinguish candidate method instances. A
candidate type is only a hint. The compiler projects the actual field
initializers and rechecks every argument before dispatch. A projected
call must still resolve each interface parameter to one concrete type.
Type assertions and indirect calls require their own proofs.

For `New(w).Send(v)`, bind the constructor at its original evaluation
point before evaluating `v`. For an `if` initializer the binding belongs
to that statement. A forwarded string or slice header is captured in
a typed local before the method checks a saved error. Each synchronous
use gets the original static interface conversion. The ordinary loan
checker sees the header, and the caller still owns its storage.

In `b := New(strings.NewReader("data"), 8)` the caller supplies the receiver and owns the new buffer. The [constructor](recordtree.go) saves arguments before allocating fields, even when the literal uses parameters several times or in a different order. A later allocation failure releases only the fields already initialized. A direct forwarding call can supply a default size. An imported wrapper may call a private constructor. The compiler checks the original typed bodies again in the caller.

Some constructors reuse an existing object. For example, the standard
[`bufio.NewReaderSize`](../../../../bufio/bufio.go) returns its input if
it is a `*bufio.Reader` with a large enough buffer. Otherwise it creates
a reader. Both paths can be checked in this example.

```go
first := bufio.NewReaderSize(strings.NewReader("data"), 8192)
second := bufio.NewReader(first)
println(first.Size(), second.Size()) // 8192 8192
```

The [constructor analysis](constructorprep.go) keeps a map from each
original parameter to its argument slot or a literal supplied by a wrapper.
On the first call the asserted type differs from the actual receiver type.
The comma-ok assertion fails, so Go skips the right side of the conjunction.
The original interface conversion still runs. During construction the compiler checks the
[whole-record initializer](constructorinit.go) on a fresh receiver,
evaluates allocation sizes once and retains scalar defaults when their
inputs are unknown. Allocation bounds and cleanup use the same checks as
a literal in the caller.

On the second call the [reuse proof](constructorreuse.go) checks the
asserted type, the size comparison and the identity of the original
allocation. A header fact from initialization is valid only before the
record has been observed in the same statement list. Both names then
refer to the same record, with one obligation to release its buffer.
An unknown comparison, a stale header, or an effect that would disappear
during reuse prevents this proof. Wrapping a smaller existing buffer in a
second object still requires a separate lifetime proof.

[Scalar queries](recordquery.go) such as `Size`, `Buffered` and `Available`
can read the split fields directly, including in a condition. A competing
call or receive prevents replacing the original calls with ordinary loads.
The [tests](constructor_test.go) cover defaults, sizes, observable writes
through a reused record and rejected cases.

### Projecting stored receivers and optional methods

A wrapper of existing record pointers can expose the original receivers
to method calls. For example, this [transfer](testdata/bench/buffertransfer/main.go)
writes the first byte through a buffered writer and forwards the rest
of the input.

```go
rw := bufio.NewReadWriter(r, w)
first, err := rw.ReadByte()
if err != nil || rw.WriteByte(first) != nil || rw.Flush() != nil {
    return
}
n, err := rw.WriteTo(dst)
```

The [projection pass](recordbundle.go) checks the typed constructor
body, including imported bodies. Every parameter must initialize a
distinct field directly. Each argument must name a stable local or
parameter. The pass checks every use of the wrapper before replacing
a field read with its original argument. If two fields refer to the
same object, both reads still name that object. Field stores, identity
tests, taking the field address and capturing the wrapper prevent this
transformation. The ordinary loan and drop checks see the resulting
calls and the original owners.

A method that tests an optional interface can need information from
both a stored field and a parameter. The [caller](recordprotocol.go)
binds a fresh copy of the method body before selecting the concrete
receivers. A directory entry provides access to a typed body only.
The [local assertion check](localprotocol.go) follows a single chain of
immutable definitions and verifies that the asserted value only
supplies direct calls in the successful arm. Any trailing condition
runs only after a successful assertion. The compiler preserves the
method's branch order, so a source implementing `io.WriterTo` can take
precedence over a destination implementing `io.ReaderFrom`. A method
needed by another reachable call must remain available when a branch
is discarded.

For split records, an initial scalar comparison or a nil check on a
freshly allocated slice can establish that an arm is unreachable.
These facts apply only within one statement list and are invalidated
on possible writes. A partial read can make the buffered prefix
observable to the destination before the rest of a transfer.

The [checks](recordprotocol_test.go) exercise the combined path and
[track both buffers](recordprotocol_linux_amd64_test.go). A mutable
interface cache or a receiver passed through another interface still
requires its own proof. Passing a buffered reader to `io.Copy` and
calling `WriteTo` directly can therefore give different diagnostics.

### Checking scans across branches

A receiver can save a comparison before deciding whether to
inspect a message. For example, with `syscall.MSG_TRUNC` the
reported size can exceed the capacity of the supplied buffer.

```go
if err != nil || n < 0 {
    return
}
truncated := n > len(buf)
if !truncated {
    consume(buf[:n])
}
```

The [analysis](cursorzone.go) records both outcomes when evaluating
the comparison. The assignment produces separate states with the
same successor, each associated with a value of the boolean. A later
test selects the corresponding state. Writes to the operands update
their bounds independently of the boolean. Reassigning the boolean
discards the selection. The [tests](cursorzone_test.go) exercise
changes to the index, header and flag across assignments and loops.
The ordinary proof budget also applies to these alternatives.

A parser can advance by different distances on different paths.
Consider a loop over an immutable string that consumes a slash
directly and otherwise copies a run of ordinary bytes.

```go
for i < len(s) {
    if s[i] == '/' {
        i++
        continue
    }
    for i < len(s) && s[i] != '/' {
        b[n] = s[i]
        n++
        i++
    }
}
```

Two facts matter here. On entry to the inner loop, the next byte
cannot be a slash. On exit, the loop either consumed input or
reached the end. A single join at the inner header can obscure
both facts.

The [cursor analysis](cursorzone.go) keeps alternatives for
outcomes of boolean, nil and immutable byte tests. For bounds, it
also distinguishes exact distances used by comparisons in the
function. A write invalidates every test that depended on the old
binding. A non-wrapping step by `k` can carry the previous test of
`s[i+k]` to the new `s[i]`. The compiler cannot reuse a test of a
mutable element this way.

Each alternative uses the [same distance bounds](orderflow.go)
as the ordinary slice ordering proof. A step must fit in a machine
integer before it can move a bound. A positive shift needs a
witness at least that far above the old position. For a negative
shift a lower witness or a nonnegative position suffices for the
small displacements in this domain. Bounds checks can disappear
only if the access is safe on every incoming alternative. The
analysis discards an incomplete refinement if the storage budget
runs out.

The [worker progress check](orderprogress.go) rebuilds the graph
from the final body. It joins different starting offsets and tracks
branch decisions on the edges between alternatives. An edge must
be retained even if it changes no bounds. Otherwise a loop that
returns to the same state could look finite. On all backedges some
counter must advance strictly in a direction that no returning
path reverses. Nested loops have their own obligations. The
[scan model](orderprogress_internal_test.go) checks that every
admitted pair of scan predicates advances on every byte.

For a string snapshot of a window or row, the compiler declares
the temporary header at the conversion. This gives escape analysis
the right loop depth. A backing array private to the iteration can
then stay on the stack while the copied string follows its own
lifetime.

[Path handling](cursorzone_test.go) exercises the unmodified standard
`path.Clean` function. The [socket workload](testdata/tcpbench/normalize.go)
reads paths across buffer boundaries, writes JSON strings and drains
outstanding requests on listener shutdown. It uses a line protocol.
The standard HTTP integration gate remains separate.

### Filtering into a private buffer

A loop can consume one byte on each iteration and write at most one.
For example, this function removes zero bytes while preserving order.

```go
func compact(p []byte) string {
    b := make([]byte, len(p))
    n := 0
    for _, c := range p {
        if c != 0 {
            b[n] = c
            n++
        }
    }
    return string(b[:n])
}
```

The [range model](cursorrange.go) gives the proof graph a private
counter and the original trip count. These never appear in the
executable. Assigning to the source or the user-visible key cannot
change the saved count. Only a successful step assigns the key.
An empty range leaves an existing key alone. A continue advances
the internal counter even when the loop body reassigns the key.
The model applies to dense integer and slice iterations. Iterating
over the runes of a string has a different step.

At entry to the body, the output position is at most the input
position. Immediately after a write it may be one ahead. The
[order analysis](cursororder.go) keeps that weaker inequality at
joins with paths that skipped the write. It can reestablish the
original order after the next non-wrapping increment of the input
position. The one-step difference is a mathematical bound. It does
not authorize an extra subscript or a machine addition.

A reverse traversal needs a strict upper bound. For `0 <= i < end`,
each operation in `end-1-i`, `end-i-1` and `end-(i+1)` fits in an
int. The result stays within the original interval. If the result
overwrites the key, it still has that bound. Overwriting the endpoint
itself invalidates the proof against that endpoint.

A [lazy buffer](testdata/bench/fieldspace/main.go) can borrow a string
until its first change. After [expanding the methods](recordaccess.go),
the original input, write position and mutable backing store have
separate bindings. The [flow analysis](cursorflow.go) keeps paths
with a nil slice separate from paths that made a slice, including
a non-nil slice of length zero. A replacement kills the old facts.
The compiler checks both arms of a returned string, including the
borrowed prefix and the copied bytes. Both use the usual rules for
string results and cleanup. A window still requires proof against
the current length whenever changing the capacity could be observed.

A method call in a loop condition stays behind any preceding
short-circuit guards. For an eager expression such as a comparison
between owned strings in a print argument, the compiler binds each
call in source order and keeps its result alive through the print.
A conditional operand cannot join that group of unconditional calls.

The [model test](cursorcompact_internal_test.go) enumerates concrete
executions with alternate lengths and changes to the source, key and
destination. [Compiled examples](cursorcompact_test.go) check skipped
writes, short-circuited receiver calls and invalidated bounds. The
[allocation trace](cursorcompact_linux_amd64_test.go) checks the live
storage limit and retirement on repeated calls.

### Projecting a closed graph

An ownership tree cannot represent a node with a link back into an
enclosing record. When the compiler can identify every object and
edge, it can instead keep the graph in the compiler and emit the
scalar computations in the caller. There is then no allocation for a
link to keep alive. This is a form of scalar replacement.

For example, the ordinary `container/list` implementation links its
elements to a list and uses an embedded element as a sentinel.

```go
func total(n int) int {
    q := list.New()
    a := q.PushBack(n)
    q.PushFront(7)
    q.MoveToFront(a)
    sum := 0
    for e := q.Front(); e != nil; e = e.Next() {
        sum += e.Value.(int)
    }
    return sum
}
```

[Graph discovery](graphbody.go) follows typed fields through named
records, including inline fields. The compiler reads method bodies
from the same typed representation used for other imported templates.
A signature identifies a candidate. It gives no permission to emit
an unchecked call. The [reader](../noder/ownershipsummary.go) delays
checking summaries until the enclosing group of recursive types has
its underlying types and methods.

[Field storage](graphvalue.go) gives each object and each inline
record a distinct identity. Copying a record copies the inline
storage. A copied pointer still identifies its original target.
Removing an edge never invalidates a different path to that target.
The [call frame](graphplace.go) binds arguments before interpreting
the body. It saves dynamic scalars at their point of use and leaves
typed arithmetic in the caller. A later call that writes a field
with an unsequenced read in the same expression prevents projection.
The check compares the destination object and field even if the
source paths have different spellings.

A [traversal](graphwalk.go) must reach a false condition without
revisiting an object or exceeding the expansion budget. Each emitted
iteration retains the order of its scalar effects. No virtual address
may reach a closure, worker, global, hidden operand or residual
statement. A nil dereference, uncertain type assertion, unresolved
branch or unproved traversal fails the check. Independent calls may
build private graphs on different workers. This proof does not
establish a lifetime for a dynamically growing or concurrently
mutated graph.

[Tests](graphplace_test.go) compare links with a flat sequence after
each move. The [copy fuzzer](graphvalue_internal_test.go) uses actual
Go value copies and pointer writes as a reference. The [ledger
test](graphplace_linux_amd64_test.go) checks that repeated queue
operations emit no heap events in either compiler profile.

### Switching a stored receiver

A [buffered reader](testdata/bench/bufferrebind/main.go) can switch
inputs while retaining its buffer.

```go
r := bufio.NewReader(strings.NewReader("first\nstale\n"))
a, err := r.ReadString('\n')
if err != nil {
    return
}
r.Reset(strings.NewReader("second\n"))
b, err := r.ReadString('\n')
if err == nil {
    println(a, b)
}
```

The [record checker](recordrebind.go) proves whether a leading equality
guard returns immediately. It accepts the same private address or
distinct concrete types. For instance, `r.Reset(r)` keeps unread data.
If the decision is unknown, the compiler cannot drop the comparison.
The caller evaluates the new input once before publishing any changes.
A checked initializer may reuse the exact field in place, reset omitted
fields to zero and store constants or parameters. Reading a different
field during replacement would require a separate snapshot.

A zero record has a nil buffer. A successful `make` produces a non-nil
slice even at length zero. Conditional header writes invalidate that
fact. A dominating pointer replacement gets a new slot, so an earlier
copy still reaches the old object. The [allocation tests](recordrebind_linux_amd64_test.go)
observe both final values and releases. An unresolved jump, an escaping
field address or a conflicting transfer prevents the proof.

The [result pass](collectionresult.go) can place a newly constructed
value directly into a fresh local while keeping an existing error
or scalar untouched until the call returns. In the example, the
second read reuses `err`. Early returns commit the selected results
in assignment order. A panic before return leaves the old binding intact.

### Buffered writes

A stored writer can receive a view of a pending prefix. The checked
method can also fill the spare space from a caller's input, advance its
private copy of the input header and flush repeatedly. For example,
these operations preserve the unread bytes after a short transfer.

```go
n, err := dst.Write(buf[:used])
if err != nil {
    copy(buf[:used-n], buf[n:used])
    used -= n
}
```

The [flow analysis](readcount.go) must establish
`0 <= n <= used <= len(buf)` at the copy. A call on a prefix only
supplies the middle inequality. The caller must prove the upper bound
on `used` separately, because a slice can extend into spare capacity.
A signed failure result needs an independent lower bound. A header or
endpoint replacement invalidates the relation. In the other direction,
`n := copy(buf[used:], input)` proves that `used += n` fits when the
offset and header still denote the same values.

The [method verifier](recordcheck.go) checks loop-local declarations,
post statements and returns through nested loops. The [return
join](recordexit.go) skips the post and subsequent condition tests on
an exit. A conditionless loop with returns tests the exit flag
before the next iteration. Element loads, stores and integer conversions
stay at their original evaluation points. A count of zero is permitted and gives no
evidence of progress.

The [cursor analysis](cursorflow.go) runs on the ownership control-flow
graph before error results change representation. It tracks order among
local integers and slice lengths. A successful copy from `buf[r:w]`
can establish `r+n <= w` for the returned count `n`. Positivity needs
both operands to be nonempty. This distinction matters for `buf[r-1]`
after advancing by `n`. A reader can return zero even when given space.
A call supplies bounds only through a verified result summary.

For `n := w-r`, the order `0 <= r <= w` proves that subtraction
fits in an int. The exact relation `r+n == w` means a zero count
identifies equal cursors. Replacing the count with a smaller one
preserves only `r+n <= w`. In particular, a zero count after clamping
does not imply an empty buffer. A prefix `buf[:w-n]` requires
`0 <= n <= w <= len(buf)`. Starting that slice at `r` also requires
`0 <= r` and `r+n <= w`.

A test on the distance between cursors has two uses. If
`w-r < len(buf)`, moving the unread bytes to the beginning leaves
room to read more. If `n <= w-r` and `n` is nonnegative, the sum
`r+n` fits in an int and is at most `w`. A successful slice with
strictly ordered endpoints has positive length. The checker saves
calculated endpoints at the assignment so a later cursor update
cannot change them.

At a join, keep only relations true on every incoming path. Track
the last live boolean decision and an error test independently. A
projected method can join its exits on a boolean, then use a copied
error to distinguish a successful reset from a short write. A plain
copy preserves error identity. Writing either binding removes its
old relations. Reassignment also invalidates relations for the changed
endpoint, width or header. An increment preserves lower
bounds only with a proof that the sum fits in an int. The [fuzz
test](cursororder_internal_test.go) checks these decisions against
concrete states reachable through generated loops.

[Buffered input tests](recordreader_test.go) exercise `bufio.Reader.Read`
and `ReadByte`, including a read that returns data with EOF, a source
that makes no progress and a transfer that bypasses the internal buffer.
[Buffered output tests](recordbuffer_test.go) check `bufio.Writer.Write`
and `Flush`, including partial writes and persistent errors. These tests
use concrete sources and sinks. The [combined tests](bufferflow_test.go)
also exercise `Peek`, `Discard`, `WriteByte` and `AvailableBuffer`.
A returned window retains its original owner. Each intermediate
slice gets a separate header so a subsequent reslice respects its
capacity. For `Peek`, the successful path, short read and negative
request may supply different headers. A known package error on a
short read separates that path from success. A new assignment to the
tested error discards that fact. Reusing the backing buffer requires
the last use of every borrowed window, including copies, to be over.

A caller can advance a private header copied from one of those
windows. Each reslice must be in bounds. It leaves the original
header and the owner's release address unchanged. An outstanding
loan through the advancing copy prevents that step. For example,
a synchronous writer may consume a borrowed window a piece at a
time. The reader may reuse the storage after the last use of the
window and all its copies.

For a search in `p[start+skip:end]`, the compiler checks that both
terms are nonnegative and that their sum fits before using the
callee's strict result bound. The bound permits a negative result.
Only on a successful search can the caller add the displacement and
advance past the matching byte. The resulting position may equal
`end`. Replacing any input invalidates the relation. A named slice
result starts with a fresh nil header on each call. A full buffer,
a delimiter and a final fragment returned with an error can each
select a different header.

For a loopback comparison on Linux/amd64, export the fork root as
`GOROOT` and an unmodified matching toolchain root as `STOCK`. Run
`python3 measure.py --buffered --rounds 7 --rebuild` in
[testdata/tcpbench](testdata/tcpbench). The workload uses `syscall`
socket descriptors with standard buffered I/O. It tests concurrent
byte streams and half-closes. Use `--peek --handlers` to start a
goroutine per connection and acknowledge each complete 13-byte frame.
The client checks the tags and every possible length of a truncated
last frame. Run `python3 measure.py --lines --handlers --rounds 6 --rebuild`
to relay newline-delimited data using [ReadSlice and Write](testdata/tcpbench/lines.go).
The server flushes before each blocking read and sends the last
fragment on EOF. It uses TCP_NODELAY, as on a new `net.TCPConn`.
The client compares every returned byte. Replace `--lines` with
`--interactive` to wait for seven individual replies per connection,
then send an unterminated tail and half-close. The latency sample
covers the entire connection. Omit `--handlers`
to use four workers. Set `--procs` for the server's GOMAXPROCS and
`--clients` for the client pool size (defaults 4 and 8). The samples
include server thread and descriptor counts, current RSS and the
kernel's resident high-water mark. Compare the final snapshots over
longer runs with `--handlers --connections 8192`. The sampling interval
is 128 connections. HTTP framing, request cancellation and graceful
shutdown need separate service tests.

A method can also forward a [caller-supplied buffer](recordinput_test.go) to a stored reader. For example, `return b.Input.Read(dst[off:])` borrows the caller’s backing array for the synchronous call. The slice bounds are evaluated in the method. The caller must establish safe bounds or a checked unwind path. This proof does not cover retaining the header, deferring the read or starting it in a goroutine.

The [loader](../../../go/internal/load/ownershiptemplate.go) follows method selectors through record fields and helper calls. This retains candidate implementations even when the concrete reader and the call to `Read` appear in different packages. The [compiler](recorddispatch.go) checks the projected receiver, evaluates the call once and binds the complete result before storing into any record. Two parameters can refer to the same record. The original access order still applies. Retaining the method value, deferring the call or starting it in another goroutine requires a separate lifetime proof.

An early exit leaves the continuing branch with its original bounds. For an integer range over a validated count, [order analysis](orderflow.go) relates the key to that count on a successful step only. The key can be overwritten later. A changed count cannot describe the saved range limit. The [recovery tests](ledger_linux_amd64_test.go) also exercise a failing slice argument before a multi-result call and check buffer retirement on both exits.

When an imported helper needs a concrete receiver, the unified reader follows local definitions into record literals. In a declaration such as `a, b := left, right`, it pairs each new name with its own initializer. It does not treat reassignment as a definition or unpack a tuple call this way. This identifies a candidate specialization only. The compiler still checks possible receiver types, moves and outstanding loans after it splits the record.

For `dst := src`, the [receiver analysis](interfaceflow.go) propagates possible types from source to destination over assignment edges, including loop backedges. It reads the current value once at the copy. Each binding numbers its own slots, so the copy must translate the active tag. A later assignment to either binding leaves the other unchanged. Copying a pointer still refers to the same object. Its loans, moves and cleanup follow the concrete pointer rules, including at record replacement. A pointer binding has a single definition. Tagged value bindings cannot be passed as a single concrete parameter. [Examples and rejection tests](interfacerecord_test.go)

## Passing an interface

```go
func read(r io.Reader, p []byte) (int, error) {
    return r.Read(p)
}

func fill(r io.Reader, p []byte) (int, error) {
    return io.ReadFull(r, p)
}
```

Before inferring receivers, the [compiler](recoveryshape.go) follows references from every retained body, including package initialization and optional method instances. A chain or cycle of private interface helpers with no path from those roots needs no receiver. A function value or a hidden operand in a reachable body keeps its target subject to checking.

A private helper in the executable can take a named nonempty interface. The compiler groups direct calls by concrete receiver type in parameter order. It checks a separate body for each requested tuple, including calls with ordinary parameters interspersed among the receivers. For example, passing an integer reader and a pointer reader in the opposite order produces two bodies. The [reader](../noder/ownershiptemplate.go) shares the common prefixes of the tuples. On a recursive path it reuses an existing instance of the same declaration before creating more copies. The solver must establish one consistent type for each slot, including on back edges. A [worklist](interfaceparam.go) follows forwarding calls in any order, including cycles. Each receiver must come from a concrete value or a local binding with a single typed slot. Passing a local value reads the copy made at assignment. Passing a pointer subjects all uses to the same move and borrowing checks as a direct method call. Named slices and strings can also cross a synchronous interface call as local variables or parameters. The [specialization pass](interfaceparam.go) removes the conversion before borrow checking and keeps the original owner visible. Storing one of these headers in an interface, saving the call in a defer or launching it as a goroutine remains unsupported.

A direct synchronous call can pass the address of a local scalar or small pointer-free aggregate as its receiver. The [specializer](interface.go) leaves the address expression at the original call site. Two exclusive arguments pointing to the same local are rejected, including a combination of a saved pointer and a direct address.

Libraries can export [typed bodies](interfacetemplate.go) for these calls. An exported template has no machine code or callable summary. A library can [instantiate its own template](interfacetemplate_test.go) when it knows every interface argument. The original signature and forwarding calls remain available for other importers. Each private copy has fresh parameter slots and must pass the ordinary receiver and borrowing checks. Optional interface calls retain their candidate method until the independently inferred argument types establish which branch executes. Record transfers still compose the original methods before checking individual field effects. The [package loader](../../../go/internal/load/ownershiptemplate.go) includes methods used through forwarding calls, even when an exported function delegates to a private helper in the same package. The checks reject indirect calls, captured parameters, storing the interface in a global and conflicting receiver types. The compiler checks parameter uses before exporting a template and verifies each concrete instance in the package that requested it.

The checked library uses [the same functions](errorapi_test.go) as ordinary Go for `io.ReadAtLeast` and `io.ReadFull`. The [progress proof](readprogress.go) requires a provable result count from a concrete method. An imported method needs a [checked summary](methodsummary.go) establishing the same bound for nonempty buffers. It handles zero, one, the length of the supplied buffer and the result of `copy` into that buffer. An unmodified local may hold the count. The proof requires a stable slice header and a single increment of the named result. Each read is made with at least one byte remaining. Adding the returned count cannot overflow or advance past the end. A reader returning zero and nil indefinitely may still prevent progress, just as in ordinary Go.

A method returning `(int, error)` may forward a count tied to an explicit slice argument, including through an imported implementation. The [method directory](methodsummary.go) numbers arguments from one and omits the receiver. An unconditional one-buffer bound uses the existing read contract. A signed count can be negative on failure, so a caller that uses it as an index must establish a lower bound independently or check the matching status. Changing the header, using another argument or testing an unrelated error loses the corresponding proof. [Cross-package transfers](transfer_linux_amd64_test.go)

For an immutable count and input header, the [control-flow check](readprogress.go) can establish the upper and lower bounds separately. Each path back to the definition must supply both facts. An operation with a checked count summary already supplies the upper bound. Its matching error can establish success on some paths while a direct count test proves the lower bound on others. A successful proof for one inequality cannot satisfy the other.

[ReadAll](../../../../io/ownership.go) uses the same sequence of read windows as ordinary Go, including the rounded capacity and the threshold for starting a new window. It appends the bytes read to an independent result before releasing each scratch array. This permits growth of the result and can copy earlier bytes again. The [window test](readall_linux_amd64_test.go) compares a trace of the lengths and capacities seen by the reader and checks live allocations through the final release. The [replace command](testdata/replace/main.go) uses this API with standard input. Both the input and replacement output must fit in memory.

A [caller](readcount.go) may use a checked count to prove a minimum buffer length. After `n, err := io.ReadFull(r, p)` and `if err != nil || n != 4 { return 0 }`, the [word decoder](testdata/bench/readerpair/main.go) can read four bytes. A method name alone cannot establish this bound. Each instance of an [interface helper](interfacetemplate_test.go) must prove its own effects, including the origin of slices returned alongside an error.

The [reaching assignment analysis](reaching.go) follows copies of the count back to their reaching assignments. The buffer of a comparison is inferred from one path and then checked on every path. At a join or loop backedge the counts may differ, but every definition must refer to the same live buffer. Replacing that header invalidates the proof. These [tests](readprogress_test.go) cover conditional replacement, a fresh allocation on each iteration and assignments through an alias.

For a guarded cursor, a later comparison can bound a count from
above while its reaching stores establish the lower bound. Copies
carry the comparison unchanged. Arithmetic requires a fresh proof.
Where the entry traversal has established reachability, a continuation
after a terminating return contributes no incoming value. The use
itself must be reachable. [Control cases](indexflow_internal_test.go)
restore the same stores to live branches and require rejection.


The result of `copy(dst, src)` lies between zero and both operand lengths, even for overlapping slices. A direct access names the header it needs. The reaching proof checks all writes between that use and each definition, including writes on loop backedges. A hidden write without a separate evaluation point invalidates the proof. A comparison that supplies a bound to later statements still needs a stable header. The [copy tests](copycount_test.go) distinguish reuse before a count, after its last use and between the two. Only the last of these can invalidate an otherwise valid access. An allocation based on a saved count still has its byte bound after either header changes.

A count may be negative on failure. The [checked archive](summary.go) distinguishes functions that also guarantee a nonnegative result on every error path. Otherwise `n != 0` alone cannot prove that the buffer contains a byte. The same distinction controls when a caller can use an unguarded prefix, suffix or allocation size.

A [range counting pass](rangecount.go) can also establish an allocation size. Start from the last unconditional reset and charge each pass for its maximum number of iterations times the largest increment along any one path. Branches merge by maximum, sequential increments add, and a break or continue ends the current path. A cycle within an iteration, a negative increment or an unaccounted write invalidates the proof. Check the budget in elements of the destination type before multiplying. The [reservation tests](rangecount_linux_amd64_test.go) distinguish a safe capacity from a lower bound on the length after appends.

A [paired writer](rangewrite.go) must also fit each store and the final cursor inside that reservation. For consecutive passes over the same integer slice, compare the reserved and consumed widths on every [interval of input values](partition.go). Start at the smallest signed integer. Each comparison trims the interval to keep the ordering constant. The next interval starts at the first value left out. Short-circuited tests, ordered switch cases and direct classifiers returning constants use the same intervals. Stop without removing any bounds checks if a path is unknown or the partition budget runs out.

A [variable-width decoder](decodescan.go) scans an immutable string
twice. The first pass rejects short inputs and counts savings. The
second fills a fresh byte slice of length `len(src) - scale*count`.
The compiler partitions both decisions on the same leading byte. For
each partition it proves that both passes consume the same positive
number of bytes and that the output step equals the input step less
the savings. It checks every offset against the corresponding step
or a dominating lookahead guard. The savings cannot exceed the input
width. Thus each prefix fits the final allocation and multiplication
cannot overflow. A changed header, unverified cursor update, bypass
or disagreement invalidates the proof before any check is removed.
The original loops, guards and allocation remain in the program.


The counting and writing loops must leave the source unchanged. The destination is fresh, the cursor is reset to zero and each store must precede the corresponding increment and fit within it. Consequently, after every prefix of input elements, the cursor is at most the sum reserved for that prefix. The [encoder tests](rangewrite_linux_amd64_test.go) include variable-width code, changing the input through a helper and a complete Unicode round trip using the standard UTF-16 package. Invalid values can leave unused capacity. The shorter returned prefix still owns the full allocation.

## Passing values through interfaces and channels

A nonescaping `any` binding can store a scalar or a small pointer-free
record or array. A copy reads the current value. Reassignment leaves
the copy unchanged. The compiler [propagates concrete types](interfaceflow.go)
through the assignments and uses a private tag for multiple possibilities.
A two-result assertion checks the tag and returns the target type's zero
value on failure. A one-result assertion requires an exact proven type.
A [type switch](interfaceswitch.go) chooses the first matching case in
source order and preserves the value at case entry.

```go
type reply struct {
    value any
    err   error
}
ch := make(chan reply, 1)
go func() { ch <- reply{value: 42} }()
r := <-ch
n, ok := r.value.(int)
println(r.err == nil, ok, n)
```

For a [private channel](interfacechannel.go), the compiler checks every
reference before changing the representation. All sends must agree on
the concrete type of each interface field, including which fields are
always nil. It retains field evaluation order and copies the payload
using a channel word or a single owned message. Direct receive
declarations unpack the value into local storage. The same mechanism
handles wide pointer-free values. The [tests](interfacechannel_test.go)
exercise aliasing, mixed shapes, omitted fields and side effects.

This proof excludes unresolved aliases, arbitrary senders, select
operations and close. A closed receive could introduce a zero value
with a different dynamic type. Pointer-containing interface payloads
still need a separate ownership or borrowing proof. These checks do
not establish general reflection or dynamic JSON serialization.

## Static type descriptors

In a checked package the compiler can use a type descriptor only while
compiling the program. The [reader](../noder/ownershipmetadata.go)
records a direct `TypeFor[T]()` query as the type of a typed nil pointer
followed by `Elem`. This also describes interface types, whose zero
values would lose their identity if passed to `TypeOf`.

```go
type Reply struct { ID uint64 }
type Lookup func(string) (Reply, error)

var lookup = reflect.TypeFor[Lookup]()

func returnsReply() bool {
    return lookup.Out(0) == reflect.TypeFor[Reply]()
}
```

[Private descriptors](reflectionglobal.go) must be initialized before
any package operation that might observe a partially initialized
binding. A descriptor alias carries the same query. The final walk
rejects retained references, writes and address uses. For local queries
the [lowering pass](reflection.go) preserves the evaluation of ordinary
arguments, including the order of two operands to a type relation.
Invalid projections and unresolved calls fail compilation.

Concrete types use the compiler’s type identity, method set, assignment
and ABI layout rules. A generic function can ask for the size of its
type parameter across a package boundary. A shared instantiation may
lose the declared name and methods, or coalesce pointers with different
element types. Queries depending on those distinctions require concrete
type information. A matching representation alone cannot prove identity.

The runtime supplies the declarations of `internal/abi`. A checked
package can use constants, layouts and statically resolved descriptor
queries. The compiler rejects initialization dependencies and remaining
executable references before removing the import. The linker also checks
reachable relocations from checked packages. This gives no permission
to invoke native hash functions or retain runtime pointers. See the
[descriptor tests](reflection_test.go) for the accepted and rejected
cases. Dynamic reflection and shared descriptor caches remain open.

## Type tests on interface arguments

A library can forward an interface to another package that calls
private helpers. The [reader](../noder/ownershiptemplate.go) records
the exact imported call and its callee before rebinding the template.
The [call check](dependency.go) still requires the same target and
its verified summary. Other calls in the importing package gain no
access to transitive helpers. If a case binding copies a slice
header, [capacity analysis](capacitywindow.go) follows that copy
and its projections, including uses along backedges.

The checked standard library can request a [field count and indexed
field lookup](../../../../internal/ownership/ownership.go) on a
specialized value parameter. The [compiler](fieldlookup.go) resolves
both requests from one immutable list for the concrete type and tag
specification. Selection runs after unreachable type switch arms have
been removed. A literal count lets the worker progress proof check a
counted loop. The indexed lookup becomes a local function containing
a balanced tree of typed selectors. Its leaves return a static field
name, option bits, a kind and a scalar copy. A missing index produces
the zero tuple. No general interface entry point is emitted.

The [allocation frame audit](fixedaudit.go) checks the final result
temporaries. When a tuple carries static text, the [literal proof](stringresult.go)
checks every return of the local callee and rejects named results,
dynamic headers and incompatible summaries. Borrowed and owned tuples
still need their respective source and cleanup proofs. The [JSON
encoder](COMPATIBILITY.md#encoding-json-values) uses this mechanism
while growing a result across field lookups.

A synchronous helper can take `any` when each specialization has one proven concrete argument type. The compiler follows direct forwarding calls across packages. It keeps the original expression, including any side effects, even when the callee ignores its parameter. An untyped nil supplies no concrete type. A typed nil slice still has a dynamic type.

```go
func width(x any) int {
    switch v := x.(type) {
    case []byte:
        return len(v)
    case string:
        return len(v)
    default:
        return -1
    }
}
```

The [type test pass](interfaceswitch.go) selects the first matching case in source order, including interface cases. It keeps the switch initializer and branch target even when no case matches. A concrete case variable gets an ordinary assignment. A binding that still has interface type may only receive immediate checked method calls. A comma-ok declaration such as `v, ok := x.(Port)` uses the concrete argument on an exact match and the zero value of `Port` on failure. A distinct named integer with the same representation fails the assertion.

Specialization exposes the pointer or slice to the same alias, mutation and cleanup checks as a direct call. It gives no permission to store the box, capture the case binding or delay a call. The [tests](interfaceswitch_test.go) cover forwarding, method sets, typed nil, side effects, overlapping borrows and cleanup across breaks. General runtime type tests, panicking assertions and arbitrary interface storage remain open.

## Optional methods and stream copies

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

The [read count proof](readprogress.go) accepts an early return on `n < 0 || n > len(p)` when the guard dominates the returned count, both bindings stay stable and every other return establishes its own bound. For a direct system call, either a negative count or a non-nil error identifies failure. The compiler checks that both results and the buffer belong to the same call. This allows a [file adapter](testdata/compat/filecopy.go) to satisfy the checked count contract of io.Copy. Raw syscall.Read itself returns −1 on failure.

```go
type File int

func (fd File) Read(p []byte) (int, error) {
    n, err := syscall.Read(int(fd), p)
    if err != nil {
        return 0, err
    }
    if n == 0 && len(p) > 0 {
        return 0, io.EOF
    }
    return n, nil
}
```

A [receive expression](receiveexpr.go) can supply a scalar element store such as `b[i] = byte(<-c)`. The private header and index must stay stable while parked. The compiler checks the receives in order and evaluates the destination bounds before committing the store. Select retains its own evaluation rules.

## Scheduling a buffered call

A method can skip a descriptor operation for an empty buffer. A
[conditional effect](progress.go) records that every normal return
with a nonempty buffer passes through a scheduling point. The proof
uses the forward control-flow graph and only prunes an impossible
edge of a test on the original, unmodified slice parameter. A second
early return, a changed header or an unrecognized guard can invalidate
the proof. The method directory distinguishes this effect from
unconditional scheduling and from a bound on the byte count.

At a loop backedge the compiler checks the actual buffer. A direct
positive-length allocation or its unchanged local binding establishes
the precondition. Without that evidence the existing rules still
require a poll or a separate progress proof for a worker. A scheduling
point alone promises neither a positive count nor eventual EOF.

The [TCP service](testdata/tcpbench/handlers.go) drains a descriptor
through `io.Copy(io.Discard, os.Stdin)` in a worker. The
[loader](../../../go/internal/load/ownershiptemplate.go) follows
optional method calls through private helpers. When all calls supply
qualified package values, it searches those packages, the callee and
their dependencies for receiver methods. An unknown argument, a
shadowed import or a function value keeps the wider search. The
compiler checks the concrete binding and every selected body.

## Reading borrowed data and discarding output

```go
func transfer(s string) (int64, error) {
    r := strings.NewReader(s)
    return io.Copy(io.Discard, r)
}
```

A [reader](../../../../strings/ownership_reader.go) borrows its input and owns its cursor. The [constructor check](borrowedfactory.go) verifies the same struct literal in the defining package and again in each importing package. This reader stores its string argument and initializes its cursor with constants. Methods that borrow the cursor can change its position. They cannot retain the input or replace the string. When the input is a view of an owned string, the [lifetime check](snapshot.go) keeps the backing allocation alive through the final use of every cursor. An [independent pass](snapshotaudit.go) checks the release point after lowering.

A [receiver](textrecord.go) can borrow several strings and one mutable array together. The compiler checks a one-to-one mapping from parameters to literal fields, including scalar parameters. Stable names and constants can appear in a different field order. A substring can panic when its bounds are evaluated, so a template taking a substring must preserve argument order. An intermediate library can instantiate a checked constructor in its own frame. [Cross-package tests](mixedrecord_test.go) use two strings of different lengths and exchange their positions between construction and replacement.

A receiver can lend its array to successive local headers. When the function projects the array again or passes the receiver on, the [loan check](bufferloan.go) follows the earlier header through branches and loop backedges. It rejects uses that could overlap a later loan, including copies and element addresses that could retain access. After lowering, the checker recovers the receiver and field from the binding and walks backwards from each use. Immutable string roots have independent last-use checks. The v182 method directory includes a capacity flag for these mixed receivers. The version check rejects older archives before reading effects.

[Reader tests](textrecord_test.go) exercise byte and rune reads, malformed UTF-8, end of input, random access, seeking, partial writes and `io.ErrShortWrite`. A reader may be a temporary argument to a synchronous call. A local interface can store a borrowed record pointer when the compiler can expose its typed receiver slot. A [stable copy](stablealias.go) shares the original cursor. Concurrent access or two exclusive arguments in one call still require separate receivers.

A private local reader can [replace its input](recordreset.go) with a direct call to `Reset` in the function body. The compiler verifies that the method assigns a single record literal to the receiver and uses each input exactly once. Each replacement starts a separate borrow. Any evaluation of the input still sees the previous cursor. Before splitting the lifetimes, the compiler resolves stable pointer copies, including copies through checked local reader interfaces. A later read through any such copy sees the replacement. The compiler preserves the initializer and loan even if the first reset precedes all reads. It rejects a reset in a branch or loop, a captured receiver, an unresolved alias or a replacement method with extra effects. [Reset tests](recordreset_test.go) cover repeated replacements, independent goroutines and calls across packages.

[Lifetime traces](snapshot_linux_amd64_test.go) check the order of releases when the first buffer dies while the second remains live. The [last-use check](stmt.go) includes reads and writes through the original slice, including a new reader of the same array. The [frame audit](fixedaudit.go) checks that no path can reach a retired buffer through a cursor.

A [byte reader](../../../../bytes/ownership_reader.go) borrows a mutable backing array. A named reader may take its input from a slice parameter, a local buffer created by make, a fresh array returned by a checked call or a nil slice. This includes [leading slice results beside an error](readall_linux_amd64_test.go). The [loan check](bufferloan.go) reserves the array for that reader until its last use on each path. Writing to the original buffer after the final read is allowed. Passing the same buffer to the reader as its destination, growing the buffer or taking an alias that might survive the borrow is rejected. A [large allocation](sized_linux_amd64_test.go) must also survive every use of the reader before normal or exceptional cleanup. The [allocation verifier](frameview.go) recovers this connection after escape analysis. A method can bind the buffer to a fresh local header and update its own cursor.

The [capacity proof](slicecap.go) follows the borrow into the receiver and through synchronous forwarding calls. The [method directory](methodsummary.go) records whether a method observes spare capacity in the receiver separately from the same effect on a slice argument. For example, `Read(dst)` may use `cap(dst)` while reading only the visible elements of its source. In that case only the destination needs a predictable capacity.

[Forward analysis](joinloan.go) checks each possible access through a branch or loop. [Backward verification](joinloanaudit.go) walks the lowered body from the reader uses back to the original array binding. A [model test](bufferloan_internal_test.go) checks both directions against an independent simulation. A record that borrows an array is initialized directly in its stack slot so that even unoptimized stores have a visible stack destination.

The [writer proof](writecount.go) requires every result to be between zero and the input length, including for an empty input. It follows a direct method or a wrapper that forwards the result unchanged. A writer that always reports one byte fails this check. An [imported count bound](methodsummary.go) distinguishes this stronger guarantee from a bound that requires a nonempty input.

A [package function variable](staticfunc.go) can name a fixed call target. The compiler follows copies in the initial sequence of inert declarations, before an initializer could observe the zero value by calling user code. It checks for writes and address-taking even in functions omitted from the selected dependency graph. Private bindings may hold a noncapturing literal or copy a checked import.

For an exported variable, the archive identifies a named function in the same package. Importers check its identity, signature and call proof or specialization template. The ordinary checks for the target still determine which arguments it borrows and which results it owns. [Tests](staticfunc_test.go) cover aliases, initialization order, replacement attempts and linking a stale caller after a change in the returned borrow.

For a [local function value](functionflow.go), each call and callback argument needs its own target. In `g := f; f = other; g()`, the target of `g` depends on the value of `f` at the copy. The [same solver](reaching.go) that checks array bounds and read counts follows stores back from a use. One acyclic path nominates a target. All paths, including loop backedges, must establish the same declaration. A parallel assignment reads its sources before updating any destination.

Only inert function stores may disappear. Address-taking, capture, unresolved uses and ambiguous or nil targets prevent substitution. An indirect call to an intrinsic can execute a different Go body, so the compiler preserves it for the original intrinsic checks. A [finite model](functionflow_internal_test.go) enumerates pairs of nil and named functions through branches and loops. [Source tests](functionflow_test.go) check moves into workers, recursive unwinding, callback specialization and alias rejection after resolution.

A local copy of a synchronous callback may resolve to its parameter. The parameter must stay unchanged for the entire invocation. The compiler repeats the proof on [fresh bodies](../noder/ownershiptemplate.go) read from the archive. It then applies the ordinary callback and capture checks, including the restrictions on deferred and concurrent calls.

A package can start its initializer list with a [stateless interface](singleton.go) such as `io.Discard`. Its concrete value must be a named empty struct from the same package. All uses must resolve to checked calls or local bindings. This preserves the concrete method set through forwarding packages without allocating an interface box. Reassignment, taking the address and observing the interface before initialization are rejected.

[Discard](../../../../io/ownership.go) accepts byte slices and strings. If the source has no WriterTo method, Discard.ReadFrom uses a private 8 KiB scratch buffer. [Tests](singleton_test.go) check the buffer size, an empty read, data returned with an error, method priority and two packages that give their private receivers the same name.

## Exceptional exits

A function with no results or only integer, Boolean and static string results can recover an explicit panic. An unconditional handler at the top level protects subsequent operations. A [conditional handler](recoverybranch_test.go) in a block, if or switch runs only if execution registered it. The compiler saves explicit arguments at registration, including [borrows from the enclosing function](#borrowing-in-a-recovery-handler). It reads captured slots at exit. Conditional registrations cannot repeat across loop backedges.

On a panic, an active handler consumes the pending failure. An inactive handler leaves it for earlier registrations or a protected caller. The [exit verifier](unwinddefer.go) checks the failure bit and the separate failure return. A failed call cannot commit any of its result values. If a panic could escape every checked handler, compilation fails.

For a [checked error result](errorresult.go), a non-nil error is
a successful return from the call. The message and identity refer
to immutable data. A separate failure bit follows both strings if a
panic can propagate to the caller. For example, in `p.Record(read(n))`,
a returned `io.EOF` reaches the method, while a panic in `read` bypasses
every field write. The [guard audit](unwindvalue.go) requires the
producer's checked result convention, distinct temporary slots and a
failure path that exits without using them. The rule applies to plain
results followed by an error, including direct calls across packages
and checked generic instantiations. It excludes borrowed views and
additional count or capacity contracts. Owned slices have their own
guard and cleanup rules. [Allocation traces](errorflow_linux_amd64_test.go)
check the lifetime of a sibling owner through replacement and recovery.

A [generic helper](recoveryshape.go) can report failure to a protected caller in the package that instantiates it. The compiler checks every call to the concrete body, including calls through other instantiated functions. An exported ordinary function can forward that failure to its own caller under its checked package contract. The compiler removes an unused wrapper only after checking all references, including hidden operands. A function value, a worker launch or an unprotected caller cannot bypass the failure check. A handler may drop an unused implicit dictionary capture. It cannot read the dictionary.

Go normally lets the linker choose one copy of an instantiated function from several packages. A caller that checks an extra failure result must reach the exact copy with that result. After checking the lowered calls, the compiler gives each such body and each lifted generic recovery handler a private symbol in the emitting package. The source declaration and dictionary keep their original identities. [Trace tests](unwind_linux_amd64_test.go) follow the same generic function instantiated in two packages, including a mixed optimized and debug build.

For scalar results the [tuple check](results.go) preserves the callee's exact result types through the guard, then restores the caller's concrete types on success. [Tests](recoveryshape_test.go) distinguish a Boolean return value from the failure bit. A [factory](genericunwind_test.go) that takes scalar inputs and returns a single fresh scalar owner can use nil as its failure signal. No successful path may return nil, a stack address or a borrowed pointer.

The [guard audit](acquire.go) rejects reads and releases of a failed destination, including hidden operands. This follows the initialization rule in [rustc's drop elaboration](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_transform/src/elaborate_drops.rs). A call that can unwind establishes ownership of its result only on the normal edge. In Go a parallel assignment has a second boundary. Each successful temporary remains live until the stores commit or a later failure triggers rollback. The [allocation test](ledger_linux_amd64_test.go) checks retirement order when the first or second call fails and verifies that recovery still sees both original owners.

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

### Borrowing in a recovery handler

The [compiler](recovery.go) evaluates explicit arguments before registration. A handler cannot catch a failure that occurs during its own registration. A direct named pointer, slice or supported scalar map can come from a local or parameter. The argument cannot be a function call, a computed address or a slice expression. Variadic handlers are excluded.

```go
func decode(data []byte, counts map[int]int) {
    defer func(record []byte, failures map[int]int) {
        if recover() != nil {
            failures[len(record)]++
        }
    }(data, counts)
    if len(data) < 2 {
        panic("truncated record")
    }
}
```

A saved pointer continues to refer to the original allocation, including after a replacement. A saved slice keeps its length and capacity. The handler sees writes to elements and map entries, including entries added after [table growth](testdata/bench/recoverymap/main.go). The ordinary [call checks](effects.go) reject overlapping mutable arguments. Growing a borrowed slice and moving a pinned owner are rejected. [Tests](recoverypointer_test.go) cover conditional registration, normal returns, later failures and handlers that update named results. The [hashing example](testdata/compat/recoverhash.go) counts truncated records by digest.

A deferred literal can begin with `recover()` or `_ = recover()` to discard the result. Its remaining statements run on both normal and exceptional exits. Captured variables are read at exit.

The handler can test whether a panic occurred. It can read and write scalar locals, parameters, named results and small pointer-free arrays and records in the enclosing frame. The compiler borrows their addresses so the handler observes changes made by later defers. It evaluates a scalar or static string panic argument once. During unwinding each frame runs registered defers in reverse order and releases its remaining owners. Only the innermost active recovery guard succeeds. An earlier handler observes a normal exit once a later handler has recovered. After recovery the function returns the final named results and zero values for unnamed results.

A panic can pass through direct calls, including [checked library calls](importunwind_test.go). Each unprotected call propagates the obligation to its caller. Every path in the final program must reach a registered handler. A resultless function reports failure with a Boolean. A fresh pointer is always non-nil on success, so a factory can report failure with nil. The checker requires an immediate test before accepting the owner.

A fresh slice may be nil on success. A [fallible slice call](unwindslice.go) returns a separate failure bit after the ordinary results, including any user-supplied Boolean. The guard runs before any destination changes. On failure the callee releases its candidate arrays and returns only zero values with the bit set. The caller still owns exactly its earlier allocations. On success each slice receives its own storage record. The [frame audit](fixedaudit.go) checks the guard and both cleanup paths, including bounds failures in the return operands.

This convention covers direct calls with unnamed fresh slice results, optional pointer-free copies and a checked trailing error. A partial result with an error still transfers its storage. The callee appends the failure bit after both static error strings. An escaping panic leaves all ordinary results uncommitted. A straight-line fault on an unmodified parameter, such as an invalid size passed to `make` or an out-of-bounds index into a borrowed slice, can use the same failure path across packages.

Every propagated failure requires a proven recovery path. Direct generic calls can carry this convention. An instantiated function returning owned slices uses a private entry when it needs a failure bit. The compiler checks the original tuple and builds the call with the exact types of that entry. It assigns the results to the caller’s concrete variables only after checking the bit. Indirect calls cannot discard the check. [Cross-package tests](unwindslice_linux_amd64_test.go) exercise simultaneous assignment, partial construction, nil and empty success, loop reuse, discarded results and error forwarding.

When a function already owns slices or other allocations, a failed pointer acquisition leaves the caller’s earlier owners in place until their normal unwind cleanup. The [frame audit](fixedaudit.go) checks the nil branch against exactly that set. Only the success edge adds the new pointer to the enclosing scope. The [release trace](acquire_linux_amd64_test.go) covers a moved pointer and repeated calls in a loop. [Reconstruction tests](fixedaudit_test.go) remove the guard and omit, duplicate or reorder the releases.

The [export record](summary.go) identifies the failure convention. The caller first checks the Go source signature. It then restores the checked result layout and verifies each use of the function. A changed failure convention invalidates the old caller's package fingerprint. An exported factory must take only pointer-free arguments and return one unnamed fresh pointer. Functions with pointer-free results can also take synchronous borrows. Stores through an exclusive borrow remain visible on failure. A recovered call can never publish an uninitialized result. The exported convention excludes methods, generic functions and variadic calls.

A failure while evaluating calls in a parallel assignment releases earlier fresh results in reverse order. Pending transfers still belong to the original variables. A later fault during the stores preserves earlier writes and releases the remaining [uncommitted owners](#mixing-owners-and-scalars) before deferred calls begin. [Result checks](acquire.go) · [Release order tests](acquire_linux_amd64_test.go)

Recursive calls can propagate a fault when the [stack check](recursion.go) proves descent and the [call graph](unwind.go) proves protection. Each member must test the same integer parameter type at entry, stop at the base case and strictly decrease that parameter on every recursive edge. A disconnected cycle or a second unprotected caller cannot establish a handler. The failure signal propagates to each caller until a registered handler cuts the path. Each activation runs its defers and releases its own allocations. The [graph fuzzer](unwindgraph_test.go) compares the analysis with transitive closure. [Native tests](recursion_linux_amd64_test.go) trace unwinding through a growing stack.

For one or more pointer-free results the [compiler](unwindvalue.go) adds a final failure bit. It evaluates nested calls in source order for supported arithmetic, comparisons and eager argument expressions. It stops at the first failure. A [short-circuit operand](#short-circuit-evaluation-and-recovery) can have its own failure edge. For an expression such as `step(n-1) + p[i]`, the [call check](unwindvalue.go) preserves the sequence of calls before the potentially faulting access. A failure in `step` bypasses the access. A later bounds failure still leaves the assignment destination unchanged. [Evaluation tests](expressionfault_test.go) cover both outcomes. The [recursive unwind test](descent_linux_amd64_test.go) checks that each frame releases its page after its deferred read and before the recovery handler runs. The [operand planner](operandorder.go) separates calls from the supported arithmetic and bounds checks. A direct assignment or return stores all results in temporaries and checks the bit before writing any destination. A [standalone call](discard_test.go) also checks failure when the caller discards every value. A panic from a staged call leaves the original destinations intact, including repeated destinations. The [independent check](unwindvalue_test.go) rejects missing or reversed guards, repeated slots, mismatched types and reads of a failed result. [Tuple tests](unwindparallel_test.go) cover calls that forward a result through several frames and implicit division faults.

For `p, result = cell(*p+1), adjust(i)`, the [replacement plan](replace.go) stages the new allocation before calling `adjust`. If that call fails, the handler still sees the old `p` and `result`. The caller releases the temporary allocation. Side effects of completed calls remain visible. A parallel assignment or return with several scalar calls also stages the results until all calls succeed. [Evaluation order](unwindparallel_test.go) · [Rollback traces](unwind_linux_amd64_test.go) · [Verifier mutations and fuzzing](replaceaudit_test.go)

In functions that hold slices from checked factories, a [guard](bounds.go) can send a failing operation directly to cleanup. The [frame verifier](fixedaudit.go) checks the releases on this branch independently of the normal exit. A deferred call can borrow a scalar stack slot, including a named result. A pointer to a slice element still requires a separate lifetime proof. The audit needs a complete statement for each guard. The [operand planner](operandorder.go) can expose a check on a short-circuit path by putting it inside a branch.

The [fault checks](bounds.go) also handle selected array, slice and string bounds failures, division or remainder by zero and negative shift counts. A guard requires stable operands and can include pure integer arithmetic. For a [guarded indexed store](#checking-indexed-writes), the compiler first separates calls from the checks that depend on their results. An implicit fault can cross private call boundaries if every caller provides a proven path to an active handler. An exported function can also propagate selected faults on unchanged input parameters. An explicit zero test can establish that a divisor is nonzero, even when negative. Reassignment, passing the variable by address and narrowing conversions prevent that inference. If a guard cannot be emitted, the build still fails when a reachable panic operation remains after optimization. [Failure and success cases](implicit_test.go) · [Rollback and release traces](implicit_linux_amd64_test.go) · [Old-value liveness](guardinit_test.go)

For example, the [input analysis](faultpath.go) finds that passing `-1` to `Read` reaches a division by zero. The caller checks a separate failure bit before committing either result. The callee releases its own allocations on the failure path. The caller's live values remain available to its recovery handler. [Cross-package examples](importunwind_test.go) · [Release order](acquire_linux_amd64_test.go)

```go
func Read(i int) (int, error) {
	if i < 0 {
		d := i + 1
		return 48 / d, io.EOF
	}
	return i, nil
}
```

The analysis follows single definitions through addition or subtraction of a constant, negation and complement at the original integer width. It walks short-circuit control flow for a range of consecutive input bit patterns at a time. Each comparison ends the range before an operand wraps or the ordering changes. For example, `make([]byte, i, 6-i)` with `0 <= i && i < 7` succeeds through `i == 3` and fails from `i == 4` onwards. The same walk checks zero divisors, negative shifts, fixed array and literal string bounds, slice endpoint order and allocation limits. A change to a branch limit can change the exported failure contract and invalidate existing callers. [Arithmetic tests](faultpath_test.go) · [Allocation traces](sizeguard_linux_amd64_test.go)

A walk can combine integer inputs, boolean controls, string lengths and the length and capacity of each slice argument. The capacity search starts at the current length. For example, when `len(s) < cap(s)`, `s[:len(s)+1]` can succeed but `s[len(s)]` fails. A direct comparison of `len` and `cap` on the same slice can also establish an impossible branch. The compiler checks both arms before simplifying such a test.

The [frame reader](testdata/frames/main.go) sends two offsets and a buffer to a [second package](testdata/frames/report/report.go). Comparing the high offset with the buffer length can produce a different boundary for each possible length. The search tries shallow combinations of all three inputs before increasing the number of values it tries per input. This gives it a chance to find a reversed range without visiting every possible length. A comparison of two independent arguments describes only the concrete pair being checked.

A write invalidates facts for the affected input after right hand side evaluation. An unknown branch, a repeated program point or an intervening defer stops the walk. The compiler bounds the total number of walks by the size of the control-flow graph. Finding a failing input requests propagation. Failure to find one cannot establish safety. Separate range proofs can establish that a signed shift count is nonnegative or that a prefix fits in the byte length of a string literal.

A [deferred literal](recovery.go) may start with a direct comparison to nil or name the result of `recover` in a short declaration. A named result may only be compared to nil. The comparison itself can produce a Boolean argument or local value. The compiler only follows an unconditional first evaluation. A call, a potentially failing operand or a skipped branch before recovery needs a separate proof.

### Observing a recovered panic

A [comma-ok assertion](recoveryassert.go) at the start of a deferred
literal consumes the pending panic even if the type test fails. An
earlier defer then observes a normal return. For example, a function
can report a checked arithmetic failure without keeping a reference
to the frame where it occurred.

```go
defer func() {
	if err, ok := recover().(error); ok {
		println(err.Error())
	}
}()
```

The [analysis](panicflow.go) follows emitted exceptional exits through
direct calls and deferred calls. It keeps the pending bit separate from
the assertion result. A handler can distinguish runtime faults from
user values and immutable error sentinels. Calls to `Error` on the
successful arm require a proven message with no user method to run.
The compiler rejects an escaping interface, a dynamic bounds message
or a join where the same failure bit would require different answers.

An archive records a common runtime fault for all escaping paths,
or just that every failure implements `runtime.Error`. A change to
that fact invalidates the caller's package fingerprint. An intrinsic
with an exported, checked failure result must execute its Go body.
For example, `math/bits.Div` can report either division by zero or
overflow. A caller can test `runtime.Error` for both. Distinguishing
their messages requires additional runtime information.

[Execution and rejection tests](panicflow_test.go) cover consumption,
conditional registration, interrupted calls, changed archive facts
and observations that cannot be proved. The [allocation trace](unwind_linux_amd64_test.go)
checks that a page borrowed by the handler is released after recovery.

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

A [worker entry](workerexit.go) in main can call `runtime.Goexit()` directly. Every reference to that entry must be a launch. This includes eligible literals in a wait group and [children](child.go) launched by forwarding unchanged arguments. A child starts a new chain of deferred calls. An exit in a child must leave its parent and siblings free to continue. The [child trace](workerexit_linux_amd64_test.go) checks that a helper releases its allocation before the child's final deferred read. The compiler checks runtime names before constant folding, then replaces the complete statement with a return only after checking all launch sites. A [test](workerexit_test.go) distinguishes the normal exit from a panic in a deferred helper. The former skips recovery. The latter still invokes the registered handler. Neither continues after the exit. [Traces](workerexit_linux_amd64_test.go) check the final deferred read, page release and stack retirement. Private resultless helpers may call Goexit when every path back through their callers ends at a worker launch. A hidden Boolean distinguishes an ordinary return from goroutine exit. The caller immediately tests it and runs its own exit sequence when set. A separate [verifier](workerexitaudit.go) checks each original site and all references to affected helpers. A three-frame trace checks that inner deferred borrows complete before each page is released and the outermost borrow remains valid. Calls from the main goroutine, indirect or deferred uses and helpers shared with ordinary callers remain unsupported.

A range may consume a [literal array or slice](rangeliteral_test.go) of scalars directly. A temporary slice has positional elements and fits the same stack budget as a variadic argument pack. The loop cannot retain a reference to its backing array.

[Call analysis](unwind.go) · [Recovery lowering](recovery.go) · [Behavior tests](recovery_test.go) · [Release traces](unwind_linux_amd64_test.go)

### Measuring recovery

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
