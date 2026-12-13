# Ownership mode and the path to a supported release

**Decision proposed for [e21e6a7a](https://github.com/yaseralnajjar/go/commit/e21e6a7a6cda373becd0b70c9c0a2d842d3702f9), based on Go 1.27.5.** Keep the single `go build -ownership` entry point. Keep v5 experimental. Each release should define the set of programs for which the compiler and runtime can account for every allocation on every supported exit. General Go compatibility remains an open goal.

**Implementation update.** The [whole-slot assignment path](replace.go) now handles the factory loop below, simultaneous declarations, swaps and repeated destinations. The [local verifier](replaceaudit.go) checks generated transfers and releases. The [driver tests](../../../go/testdata/script/ownership.txt) cover checked run and install and an explicit error for the unsupported test harness. The measurements and capability table below describe the original design baseline. A general control-flow proof, cross-frame unwinding and broad runtime support remain open.

The first capability is **replacing one owned pointer in a loop** using ordinary Go syntax. This small source change forces the checker to distinguish a variable from the successive allocations it owns, preserve evaluation order, keep an old value alive while computing its replacement and release the right object on each path. The same rules will be needed for container updates, suspended calls and unwinding. Raising worker or pool limits cannot supply those rules.

[Evidence](#what-the-audited-revision-supported) · [Contract](#contract-to-freeze-before-widening-acceptance) · [First test](#the-first-end-to-end-acceptance-test) · [Compiler](#compiler-architecture) · [Runtime](#where-runtime-semantics-determine-safety) · [Delivery and release gates](#delivery-order-and-stop-conditions)

## What the audited revision supported

[Current language subset and measurements](README.md) · [Linux workflow for the audited commit](https://github.com/yaseralnajjar/go/actions/runs/49105715889)

| Requirement | Evidence at v5 | What remains |
| --- | --- | --- |
| Opt-in native build | [Driver](../../../go/internal/work/init.go), [dependency marking](../../../go/internal/load/pkg.go) and [linker](../../../link/internal/ld/ownership.go) enforce a distinct checked build. | Keep default builds unchanged. Provide mode-aware run, test, install and tooling. |
| No collector dependency | Supported Linux/amd64 v1 executables use private startup, stack and allocation paths. The linker restricts reachable operations. | Account for runtime metadata, stack growth, imports, dispatch, panic paths, scheduler services and platform support as they grow. |
| Ownership and borrowing | [Typed IR checks](check.go), [write effects](effects.go) and [call summaries](summary.go) cover restricted bindings. Selected patterns receive a second [frame audit](fixedaudit.go), [local borrow check](localborrow.go) or [SSA check](../ssagen/ownershipborrow.go). | One control-flow model for arbitrary joins, repeated initialization, interior references and transfer across calls. Verification coverage currently varies by construct. |
| Deterministic release | Reverse scope drops, conditional clears, selected defers, cancellation cleanup and [local recovery](recovery.go) work. | Cross-frame unwinding, implicit panics, Goexit, named results and general defer lifetimes. Fatal termination can skip cleanup. |
| Idiomatic data | Integer and boolean values, pointer-free data, restricted slices and maps, local closures, finite scalar interface dispatch and some generic calls. | Strings, more scalar types, pointer-bearing aggregates, container aliasing, escaping callbacks, interface payloads, broader methods and generics. |
| Concurrency | [One cooperative thread](../../../../runtime/ownership_handoff_linux_amd64.go), up to 64 launches, one shared channel with 0–256 slots, direct transfers and single scalar communication plus default. | General launch sites, independent channel lifetimes, shared close, competing cases, fairness, growable stacks, timers, I/O and parallel execution. |
| Ecosystem | [Three of 16 programs](testdata/compat/linux-amd64-v5.json) pass. All ordinary binaries in that experiment match official Go. | Package initialization, unsupported unused bodies, validated library boundaries and realistic applications. |
| Confidence and performance | Both local integration profiles passed 1,362 tests and subtests each on the audited code revision. The branch Linux workflow passed. | Whole-program safety evidence, systematic fault injection, concurrency models and sustained service measurements. The tagged race tests run under the ordinary test runtime. |

The upstream suite runs under ordinary Go. Its passing result is evidence about default builds. A symbol search is useful regression evidence. It cannot prove reclamation or coverage of every indirect edge.

## What changed the priorities

In addition to the library corpus, 24 hand-written boundary programs ran in the ordinary fork. Five also ran in both checked profiles. They exercised a scalar helper, disjoint field borrows, local recovery, generic identity and bounded workers. The remaining 19 were rejected. The cases were chosen to expose boundaries. These counts cannot estimate the fraction of real Go programs that would compile.

1. **Package admission hides useful code.** In a controlled two-package build, a rune range check ran. Adding an unused function accepting a string to the leaf package made the same build fail. The [real UTF-16 function](../../../../unicode/utf16/utf16.go) performs two scalar comparisons, yet its import currently produces a slice-return diagnostic. Compile-time rejection in a dependency can describe an unrelated function. Test reachability and language support separately.
2. **A familiar optimization can make a program unbuildable.** In the [append workload](testdata/bench/append/main.go), the checked executable took 11.67 ms median elapsed versus 10.94 ms ordinary. Sampled median peak RSS was 72 versus 6,604 KiB. A separate trace counted 512 mappings, 2,048 resizes and 512 unmaps for the checked run. At 1,024 integers per call, preallocating capacity reduced checked median process CPU from 13.66 to 2.67 ms. At 2,048 integers, that source change exceeded the 16 KiB checked stack budget. The generated call chain required 16,776 bytes. A repeat at 1,024 elements measured 12.19 and 2.43 ms of CPU respectively. Separate lifetime from placement and measure both. The preallocation experiment changes the source program. The cost of a future compiler change is still unknown.
3. **Smaller and faster are different questions.** With 64 producers and a three-slot buffer, checked median elapsed was 18.27 ms versus 19.72 ms ordinary. [An earlier run](testdata/bench/results/linux-amd64-v5-fanin-repeat.json) had worse checked p95. Whole-process times include startup. These numbers say little about sustained parallel throughput.
4. **Tool support is observable.** In a tiny module, `go run -ownership` and `go install -ownership` rejected the flag. With a real test file, `go test -ownership` passed an unknown flag to the test binary. A package with no tests appeared to succeed. Verify that a test actually ran as a checked executable before counting it.
5. **Some suspected gaps already have a working special case.** In a separate group of ten programs the compiler accepted a direct `p = identity(p)` relay and a million iterations creating, clearing and reinserting into an integer map. The other eight failed to build in both checked profiles. In another experiment a dependency changed its return from fresh to borrowed and back without a signature change. Repeated warm builds printed the expected fresh, borrowed and fresh results. For the map loop, median sampled peak RSS across nine runs was 28, 24 and 24 KiB at 100,000, one million and ten million iterations respectively. This is a useful regression case. It cannot establish exact drop counts or rule out retention in other size classes.

The append and fan-in measurements used 31 alternating samples per mode, Linux/amd64 v1, one pinned CPU and `GOMAXPROCS=1`. Use [measure.py](testdata/bench/measure.py) with `--workload append` and `--workload fanin`. For the preallocation experiment set the call count to the integer quotient of 2,097,152 and the target length. Compare the initial nil slice with `make([]int, 0, N)` for constant N. The [two-word slice record](../../../../runtime/ownership_linux_amd64.go) currently permits relocation only when old backing storage has no retained borrows.

## Contract to freeze before widening acceptance

* Preserve Go's source syntax, argument evaluation, assignment aliasing, zero values, result slots, channel behavior and memory model. Every checked execution must be permitted by Go. Differential checks compare required outcomes and legal sets of traces where evaluation or scheduling is unspecified. Promise no particular goroutine order. Document observable implementation choices such as spare slice capacity.
* For every live allocation there is exactly one outstanding reclamation obligation. A variable, temporary, container, in-flight operation, return slot or runtime structure may hold it. Multiple read paths can exist without multiplying obligations. A borrow cannot destroy, outlive or race the storage it designates. A write needs a proof that overlapping incompatible access is impossible. At a transfer, the old holder loses the obligation exactly when the new holder gains it. Static data and proved program-lifetime roots must be accounted for separately.
* Define deterministic release at a proved boundary such as replacement, scope exit, completion of a deferred use or teardown of a queue. Earlier release at a proved last use is an optimization. Track storage lifetime separately from logical value lifetime and from a cache returning pages to the OS. Account for zero-sized values without using address uniqueness.
* Distinguish ordinary return, recovered and propagating panic, goroutine exit, process shutdown, and unrecoverable runtime failure. Finish every in-process lifetime. Do not invent user-visible defers on abandoned workers or promise execution after process death. Define a separate policy for memory exhaustion, fatal faults and `os.Exit`.
* Accept acyclic ownership with bounded non-owning back-references first. A structure can contain cycles of references if a separate proof gives all of them a common owner and rules out escape. Reject unconstrained cycles and unbounded aliases. Avoid silently inserting deep copies, a tracing collector, compulsory reference counts or a process-wide region. If unrestricted ordinary Go graphs are mandatory, revisit that product requirement explicitly.
* Keep `unsafe`, arbitrary assembly, cgo, plugins, finalizers, weak references, reflection that can fabricate aliases and unknown dynamic targets outside the first supported contract. Each future boundary needs a lifetime, retention, callback and failure contract. Reject unproved cases with the location of the original loan, the conflicting action and the path retaining it.

## The first end-to-end acceptance test

```go
package main

//go:noinline
func cell(v int) *int {
	p := new(int)
	*p = v
	return p
}

func main() {
	p := cell(1)
	for i := range 4 {
		if i == 1 {
			continue
		}
		p = cell(*p + i)
	}
	if *p == 6 {
		println("ok")
	}
}
```

This runs on stock 1.27.5 and the ordinary fork. At the audited commit the checked compiler reports `pointer binding requires a fresh owner`. In a forced-allocation test the expected history is four acquisitions, three replacement drops and one final drop. Peak live count is two. The skipped iteration changes nothing. Make the factory an imported function too. Test debug and optimized code. In an optimized build that eliminates storage, validate its logical obligations and absence of physical drops for eliminated objects.

### Assignment is the first correctness boundary

Begin with whole, non-address-taken local variables, fresh pointer results and already checked direct calls. Restrict the new path to operations whose exits can be modeled. Keep the existing local recovery implementation isolated. Reject a path that needs an unsupported unwind, defer, goroutine exit or escaping loan. Treating an arbitrary recoverable panic as fatal would change Go semantics.

Use three stages for the [two phases of Go assignment](https://go.dev/ref/spec#Assignments) and the compiler's subsequent cleanup.

1. Evaluate the required left-hand operands and right-hand expressions once, before the stores. Save destinations such as the original object in `p.next`. Keep `p` live through `cell(*p + i)`. Protect completed temporaries across later expressions. A failure before the first store leaves assignment destinations untouched by the stores, while preserving the side effects of evaluation. A consuming call can already have transferred an argument at callee entry. A write alone never implies consumption.
2. Check each destination at its turn. Commit stores from left to right, preserving the **current** displaced obligation at each store. If the obligation has already moved into an operand temporary, it must not be counted twice. The source bits remaining in a slot do not grant ownership. A failed store preserves previous stores. Keep unstored temporaries and displaced owners available for cleanup.
3. After the last dependent access, retire each displaced obligation that has no surviving holder or loan. On the initial path, wait until all stores have completed. Reject a replacement that would require a retained old generation until it has its own proved holder. For a later unwinding path, run the corresponding cleanup for the prefix that actually committed.

| Example | Required behavior |
| --- | --- |
| `p = identity(p)` | The same obligation survives. This special case already works. |
| `p, q = q, p` | Two transfers, no release at the swap. |
| `p, p = cell(1), cell(2)` | Retire the original and the first incoming allocation exactly once. Reading both displaced owners before the stores would count the original twice. |
| `p, p.next = q, r` | The second store targets the old pointee. Releasing it at the first store would make the second store invalid. Keep projections outside the first implementation. |
| `p, a[i] = cell(1), cell(2)` with an invalid index | The first store stands. Recovery must see the updated `p`. The second temporary still needs cleanup. |

For a direct observation of the projection case, save `old := p` before the assignment. In optimized and unoptimized ordinary builds, stock Go and this fork both wrote `r` into `old.next` and left `q.next` unchanged. The saved alias extends the original object's lifetime further. That observation does not authorize retaining an unproved alias in checked code.

## Compiler architecture

### One model for evaluation and cleanup

Build a sparse control-flow graph in the [ownership package](check.go) from typed IR at the [existing check point](../gc/main.go). Keep it off the ordinary path. Normalize evaluation once into events with source positions and links to existing IR. Include implicit address taking, receivers, conversions, hidden arguments, multi-result calls and IR initialization lists. Give potentially failing and suspending operations explicit successors. Model short-circuiting, labeled jumps, backedges, range variables per iteration, switch fallthrough, return slots, closure captures and deferred argument evaluation. An unmodeled operation blocks admission. Avoid an independent front end or a permanent second copy of all Go IR.

| Fact | Representation | Decision |
| --- | --- | --- |
| Place | Addressable root plus field, dereference or index projections | Separate disjoint fields and proved disjoint intervals. Unknown indices overlap. Resolve dereferences through origins. |
| Origin | Storage and abstract generation, including caller and static roots | Distinguish the address of a slot from the object it holds. Reinitializing the slot cannot retarget an existing loan of its old object. |
| Obligation | Unique holder on each incoming path, including temporaries and results | Require a live source for every read and transfer. Represent nil and moved separately. A valid nil read may panic on dereference. |
| Loan | Origin set, access kind, projection and live edges | Combine backward liveness with forward propagation of retained aliases. Include future uses by defers, callees, workers and suspended operations. |
| Placement | Stack, static storage or explicitly reclaimed heap | Escape analysis can disallow a placement. It cannot authorize a transfer or prove an alias dead. |

At a join intersect definitely initialized paths and union possibly initialized paths and outstanding conflicts. Use per-edge transfers or a conditional cleanup bit only where needed. A bit can resolve whether to drop a value. It cannot prove that a read is valid or that two paths have compatible provenance. Preserve correlations such as which of two slots owns an allocation, or reject. Solve backedges to a fixed point using finite abstract origins. A repeated allocation site can have old and new live instances simultaneously. Require proof that an earlier instance has been retired or transferred to a separately tracked holder before reusing its abstract identity. Widening must lose permission. Bound analysis time and memory and report a specific unsupported pattern on exhaustion.

For `q := p`, Go copies the pointer. If both are subsequently observed, infer a scoped loan where possible. For `*q = 1` followed by a read through `p`, the exclusive use through `q` must have ended and the read must see the write. Move the cleanup obligation only when subsequent uses permit it. Retain the original pointee for a saved argument, and the original **slot** for a closure that reads the variable later. Treat address comparison, reslicing to capacity and other observable uses as real uses. Reject a use after a committed transfer. Where Go leaves ordering open, as in a read of `*p` beside a call consuming `p` in another argument, reject conflicting overlapping operands. A particular evaluation order selected by the current compiler cannot establish the source contract.

The useful Rust precedents are [place overlap](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_borrowck/src/places_conflict.rs), [loan indexing](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_borrowck/src/borrow_set.rs), [lifetime inference](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_borrowck/src/nll.rs) and [drop elaboration](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_transform/src/elaborate_drops.rs). Adopt the separation between legality and inserting cleanup. Derive the transfer rules from [Go assignment](https://go.dev/ref/spec#Assignments), implicit pointer copies, slice headers, deferred execution and goroutine lifetimes. Go has no user-defined destructor.

### Calls, packages and the final binary

1. Derive summaries for receiver, arguments including captured and hidden values, result origins and effects on each relevant exit. Distinguish reads, writes, retention, consumption, fresh results, returned loans, panic, suspension and spawn. Specify which input paths can overlap. Solve mutually recursive components conservatively. Check method wrappers, generic shapes and [dictionaries](dictionary.go) against each concrete instantiation. Require compatible effects across every possible dispatch target. Infer precise contracts for direct calls, including imported calls tied to exact summaries. Start indirect calls with a single agreed contract for every target, checked at function conversion and method table construction. Permit a call-scoped borrow or one specific returned origin. Reject alternatives needing an unrepresented runtime decision. A single borrowed-result bit cannot identify which of several input owners must stay alive.
2. Preserve Go type checking across the whole package. Separate eligibility of each body from reachability. Emit only checked bodies as callable code in a checked archive. Retain a precise reason for unavailable bodies. Resolve obligations from main, all required initializers including blank imports, globals, wrappers, method tables, instantiated functions and runtime callbacks. An unused unsupported body may be omitted only when no reachable path can invoke it. Disallow unknown roots, unchecked assembly and shortcuts through export data. An imported package with an effectful initializer cannot be skipped because its chosen function is pure. Preserve unavailable symbols as non-executable records through dead-code analysis. Fail the link with a root-to-symbol path for any reachable record, including reflection retention edges, linkname references and interface tables. Preserve compiler restrictions for unresolved or malformed inputs.
3. Bind [export summaries](../noder/ownership.go) to their definitions, imports, target, layout and ABI. Include the summary in the import fingerprint and test a caller linked directly against a different same-signature callee with changed result ownership. Require a link failure. Validate inputs before using them. Bump [the ownership version](../../../internal/objabi/util.go) on incompatible changes and include the new contract in [build cache identities](../../../go/internal/work/ownership.go). Preserve direct compiler and linker defenses against mixed versions, mode mismatches and missing evidence. Keep the trusted compiler and intact archive assumption explicit.
4. Run the new analysis in test-only shadow mode over the unmodified IR before the current checker rewrites it. Compare decisions against the v5 corpus. Resolve disagreements with minimized tests. Migrate one construct at a time to a single lowering plan. Verify actual effects after escape analysis, [walk](../walk/ownershipclosure.go) and SSA, including synthetic calls, stack references and instructions inserted on failure edges. Independently check the lowered control flow for lost, duplicated or reordered transfers and missing cleanup. Test by deliberately deleting and duplicating drops in compiler fixtures. Decide eligibility before inlining. Unified IR can reload a body without the earlier inserted drops. Rebuild the plan after inlining and escape analysis, before lowering. If a candidate cannot preserve the proof, discard the optimization and check the original call. Keep inlining disabled until that path is tested. Require equivalent decisions under optimization changes, distinguishing documented target resource limits from semantic rejections.
5. Keep the [linker's](../../../link/internal/ld/ownership.go) final reachability and stack checks. Review runtime entry points with a shared description of signatures, retention, clobbers, suspension and exceptional edges. Check indirect targets, relocations and generated helpers as well as direct calls. Retain exact machine-code checks for sensitive sequences until an equivalent verification is in place. Verify that collection, sweeping, finalizers, weak references and memory-limit triggers stay unreachable even in a runtime derived from upstream. A list of names alone says nothing about what those routines do.


## Where runtime semantics determine safety

### Unwinding and return

Keep exceptional edges explicit in the analysis. Prefer PC-indexed owner maps integrated with the [Go unwinder](../../../../runtime/panic.go), separately from pointer maps for relocation. No other goroutine may discard a parked frame. Preemption still needs safe stack and scheduling metadata. Prove the following cases separately.

* **Frames without defers.** Record the live generation and actual recoverable location at every supported failure point. SSA can drop the last use of a register-only owner on a panic edge. Keep such owners live on the exceptional edge, verify locations after register allocation and test for unnecessary spills on the successful path. An old stack slot could contain an already released generation. Make nil checks explicit when needed and route bounds, divide, assertion, conversion and other implicit failures through checked paths.
* **Frames with defers.** The failing PC describes the state before deferred calls. A defer may replace a captured owner or move it. Recovery can resume at `deferreturn`, or resume a pending `Goexit` unwind. Give mutable obligations stable slots with a current presence bit or a cleared slot on move. Run cleanup once, at actual frame discard after remaining defers, using the updated state. Re-entering cleanup must never repeat a release. Include the panic payload in the accounting. An escaping payload must own its storage or use proved static storage.
* **Communication.** Require the implementation of a send to have no recoverable failure between committing the copy and returning success. In that design an exceptional return means no delivery, and a normal select return identifies the winner. Verify this property in [channel](../../../../runtime/chan.go) and [select](../../../../runtime/select.go) paths, including a parked sender awakened by close. If a path cannot meet the rule, split the continuations or represent the commit in stable storage before admitting it. The receive target may fail later in the caller.

Compare a small metadata prototype against explicit exceptional results on direct calls. Measure successful call cost, register pressure, code size and unwind cost. Status returns make edges easy to inspect but change result handling through wrappers and still need a plan for implicit faults. Do not commit to a new calling convention until the comparison is done.

Evaluate defer arguments on registration. Pop a registration before calling it. Materialize return expressions into result slots before defers execute. Let a defer change named results. Transfer results to the caller only on successful completion and release any displaced result exactly once. Retain the panic value while it can escape through a direct recover. Keep the distinction between direct recover and a helper making the call. Compare nested panics, `panic(nil)`, recovered failures during defer evaluation and `Goexit` with [Go's implementation](../../../../runtime/panic.go). A worker abandoned when main returns must not gain language-visible cleanup. Runtime teardown must not invoke application code.

### Values and containers

Use type-directed move, zero and release operations, with separate pointer relocation information. Keep explicit static and zero-sized origins. Model helpers that may return static storage or fresh allocations. An address test alone cannot show who owns a pointer. A pointer bitmap cannot say which references own their targets. Track partially initialized fields and initialized array elements. Keep cleanup non-panicking, bounded in stack use and safe on deep structures. Test a long chain on a small worker stack. Include alignment, zero size, overflow, allocator reuse and an interior pointer keeping a whole allocation alive.

| Feature | Admission rule and counterexample |
| --- | --- |
| Strings and slices | A header carries a view of a backing object. Initially require exclusive growth and no later use of the old header. Later, preserve old storage if a view survives growth. In-place append must remain visible through overlapping aliases. Test a full slice expression, spare capacity, shrinking and regrowing, `append(s, s...)`, overlapping `copy`, `clear`, nil versus empty, substring retention and conversion copies. |
| Slices of owners | Shortening a slice need not end the lifetime of its hidden tail. A later reslice can observe the values. Track initialized storage independently of length. Duplicating pointer elements during growth needs a valid common owner or loans, even when headers have disjoint visible ranges. |
| Maps | Keep the effects of clearing a live map distinct from ending its lifetime. [Current cleanup](stmt.go) uses `OCLEAR` and [the integer map implementation](../../../../runtime/ownership_intmap_linux_amd64.go) releases backing storage and resets the header. That works for an unaliased map. A lookup copies the Go value. It cannot silently empty a slot. Tie a borrowed result to the correct storage and prevent incompatible deletion or replacement. During growth transfer the obligation once. Cover updates during range, `clear`, missing keys, nil maps, unhashable interface keys and iteration over old buckets. |
| Closures and methods | Model capture by shared variable versus value, including method values and implicit receiver address taking. An escaping group of closures can retain one environment only with a proved lifetime. Test two closures sharing mutable state and per-iteration loop variables. |
| Interfaces and generics | Associate the concrete type with drop, layout and effect contracts. Preserve typed nil, value copying, type switches, failed assertions and comparison panics. Identical machine shape does not imply identical ownership behavior. Reject a dictionary or method target with stronger effects than the caller proved. |

### Allocation and stacks

Make placement a separate pass after legality. Move an eligible large fixed allocation to the checked heap when the frame cannot accommodate it. Preserve length, capacity, address stability and aliasing. Recheck actual generated frame and call-chain sizes at link time. A compiler cannot predict the final stack from source alone. Keep an explicit rejection until dynamic growth or a verified alternative placement is available. Test immediately below, at and above the [ABI limits](../../../../internal/abi/ownershipabi/ownershipabi.go).

Profile [allocation](../../../../runtime/ownership_linux_amd64.go) at size-class boundaries. Count live, cached, mapped and resident bytes separately. Compare bounded reuse of backing arrays with the current mapping path. Cap retained empty spans and test return to baseline after bursts. Provide ownership for allocator metadata, timer entries, queues and stacks. Cross-thread releases require synchronization and tests for address reuse before introducing per-thread caches. Do not optimize by skipping zeroing that a Go read could observe.

Keep fixed stacks for the first proof. Prefer copying stacks for scalable execution. Copying [as in Go](../../../../runtime/stack.go) requires maps for every live interior pointer, deferred operand, register spill, runtime reference and suspended frame. Stable reserved stack ranges avoid relocation but consume virtual space per worker and need reliable growth checks. Compare both under deep recursion and many idle workers, including cleanup at the stack limit.

### Concurrent transfer

Separate a channel's own lifetime from the lifetime of each message. Start with a proved group whose channel storage outlives every handle, wait registration and buffered element. A closed channel is still usable. A worker can outlive its spawning function. A blocked goroutine may retain storage indefinitely, even in a memory-safe program. Diagnose obvious unbounded retention separately from use-after-free. Never introduce an implicit join that changes behavior or deadlocks. Move arguments into a runtime-owned launch record before a child can start. Require a lifetime proof for each borrowed argument. Ordinary detached launches may take moved values or immutable program-lifetime data. For a structured borrow, prove all exits, including a panic before a planned wait. Use stable heap placement for shared objects and ensure that worker completion, retention and parent access are synchronized. A syntactic wait is insufficient. Reject unrestricted detached aliases pending a separate reclamation design. A per-channel handle count is a possible later experiment only with bounded costs and a rule for cycles.

Require race freedom for every location that carries an ownership obligation or affects a proof. Model publish and consume operations with explicit synchronization. For shared mutation require a proved access protocol. The presence of a mutex somewhere in the data structure gives no such proof.

1. **Evaluate.** Follow [Go select evaluation](https://go.dev/ref/spec#Select_statements) exactly once in source order. Keep all send temporaries, including those for nil and losing cases. Distinguish the effects of calling a consuming function to produce an operand from the eventual send itself.
2. **Register.** Use stable runtime-owned records with generation checks and a single winner for the whole selection. Avoid pointers into a movable stack. Define lock ordering separately from pseudo-random choice among ready cases. Do not permit a select to complete by communicating with itself.
3. **Commit.** Transfer on a successful rendezvous or enqueue, including buffer refill. Keep the named owner on an unchosen send. A fresh losing temporary still needs cleanup. A send selected on a closed channel panics without delivering a value. Remove all losing registrations before reclaiming their storage. Reject ambiguous duplicate obligations through competing cases until exclusivity is proved.
4. **Deliver.** A receive commits before evaluating its assignment targets. If the target index panics, release the received temporary. The value must stay removed from the queue. Preserve FIFO drain, comma-ok and zero values after close. Reclaim undelivered elements only once all possible receivers are gone.
5. **Schedule.** Model close racing with waiters, nil channels, default, deadlock, main exit, blocked calls and safe quiescence before recycling worker storage. Test [memory ordering](https://go.dev/ref/mem) including the kth receive before completion of send k+C for capacity C. Use deterministic schedule exploration on one thread first. Add preemption, multiple threads, blocking syscalls, timers and I/O only with explicit lifetime and synchronization rules. A single cooperative thread cannot establish race freedom or progress for the general case.


## Delivery order and stop conditions

The following exit criteria describe future work. Prioritize steps 0–2. Defer a commitment to general scheduler reuse and broad library coverage until their experiments pass. Each step needs positive examples, corresponding rejections and both optimization profiles. Keep working v5 restrictions where the new proof is missing.

| Step | Deliverable | Required demonstration |
| --- | --- | --- |
| 0 | Contract, failure taxonomy, event traces and v5 baseline | Classify every existing acceptance and rejection. Detect a deliberately removed drop and a duplicated transfer. Run normal Go with no ownership analysis. |
| 1 | Flow facts, assignment lowering and verification | The factory loop, swaps, duplicate destinations, break and continue. Reject uninitialized reads, unordered conflicting operands, retained loans and mismatched archives. Prove both local and imported calls. Reject stale loans at the conflicting source expression. |
| 2 | Cross-frame exits and call summaries | Panic in the second RHS, implicit bounds panic with a register-only owner, a defer moving a captured owner, a changed named result, nested recovery during goroutine exit. No leaked temporary or repeated defer. |
| 3 | Typed storage, aggregate and view support | Deep acyclic chain, returned view, slice alias across growth, map update, escaping closure, boxed value and generic container with an owned field. Reject a cycle and an escaping interior loan. |
| 4 | Runtime-owned waits and scalable execution | Two channels, competing sends with owners, receive into a failing target, close with waiters, stack growth while parked, main exiting early, synchronization and parallel stress. |
| 5 | Supported distribution | Public tooling, meaningful checked applications, reviewed runtime boundaries, target-specific validation and published measurements. Keep unsupported combinations explicit. |

Run dependency diagnostics, compatibility work, benchmark infrastructure and ordinary Go regression checks alongside steps 0–2. Storage placement experiments and wait-state modeling can start independently. Expanding admission depends on the corresponding proof and runtime support. Favor reuse of [Go's scheduler](../../../../runtime/proc.go), preemption, timers, poller and copying stacks. First audit every allocation and dependency on GC safe points, stack scanning, cache trimming and scavenging. Include defer and wait pools, `sync.Pool`, stack shrinking, timer roots, map tables held by iterators, abandoned slice backing stores and launch environments. Give each an owner and a release or bounded reuse policy. Prototype one scheduler path in isolation with explicit lifetimes. Require checked allocation and teardown of its metadata before making it reachable from checked binaries. Turning off collection in the stock runtime still leaves allocation and runtime lifetime problems. Maintain one source of truth for each shared ABI constant. Avoid a permanent second general-purpose scheduler if the same upstream component can run with verified storage.

### Compatibility targets

Keep the [16 examples](testdata/compat/measure.py) fixed. The three passing entries cover integer `cmp.Or`, `cmp.Compare` and `cmp.Less` together, and the type constraint `constraints.Integer`. The following are investigations for the remaining 13. More than one restriction can apply to a package.

| Next tests | What a pass would establish |
| --- | --- |
| `utf16.IsSurrogate`, `utf8.ValidRune`, `bits.OnesCount64` | Scalar dependency calls, separation of unavailable functions and checked resolution of any compiler intrinsic. |
| `unicode.IsDigit`, `color.Gray.RGBA`, `binary.BigEndian` | Reachable tables or initialization, structured receivers, multiple results and byte views. Include non-ASCII input and a short buffer. |
| `slices.Contains`, `strings.Index`, `xxhash.Sum64`, `uuid.MustParse` | Generic calls, immutable bytes, audited low-level operations and parsing. Extend beyond empty input to long data and invalid inputs. |
| `list.Len`, `ring.Len`, `sync.Mutex` | Zero-value layouts, possible self-links and uncontended locking. Add populated structures and contended workloads before claiming broader support. |

Expand the corpus before using it to judge inference. The 16 programs barely test result origins. Record intended outcomes in advance for `strings.ToLower` and `strings.Replace` returning their input unchanged or fresh storage, `strings.Join` with zero, one and several inputs, `bytes.Fields` returning multiple views, `strconv.Itoa` with static and formatted results and an `errors.New` package sentinel. Track how long the caller must keep each input alive. Reject an ambiguous result until its representation distinguishes those cases soundly. No hidden generic ownership bit can express all of them.

Provide immutable program-lifetime storage for statically initialized read-only data first. Prove the absence of later writes through aliases. Handle dynamic initialization in Go order and release failed initializations appropriately. An unbounded arena for everything allocated during init can accidentally retain transient data for the lifetime of a server.

Use a two-package integration program as a later gate. Import an item factory returning a pointer with a byte slice, transfer items through a channel, append in a worker, and call a sink through an interface. Trigger a recovered panic during construction of a separate item. Close, drain and synchronize before observing the sink. Check the count, transferred ownership, exceptional cleanup and empty queues under both one and multiple processors. The baseline version produced the expected result in 20 runs per toolchain and processor count with both stock Go and ordinary fork builds at one and two processors. Checked v5 rejected the item type, the panic path and low-level dependencies. Add a variant that unwinds out of the spawning function before the parent waits.

Follow with a multi-package parser using byte views and returned results, a streaming pipeline with backpressure and early termination, and a long-lived service using real I/O. Collect rejection counts by first reachable blocker and count unsupported applications in the denominator. Freeze the target list before optimization. A checked test runner must compile its harness and dependencies under the same contract or report unsupported. Cover package and module builds, vendoring, workspaces, build tags, cache reuse, editor diagnostics and direct tool invocation.

### Risks to resolve before expanding the contract

| Risk | Decision if the design fails |
| --- | --- |
| Inferring loans depends on an optimizer accident | Keep the source restriction or reject the optimization. A change in the escape heuristic cannot grant a right to free storage. |
| The owner map cannot describe an interrupted operation | Keep an explicit checked slow path or reject the operation. Do not guess from the PC. |
| Reusing the scheduler would require unbounded GC-managed metadata | Leave the checked runtime bounded until those allocation paths have independent reclamation. |
| Mutable cycles or detached sharing dominate the target workloads | Publish the gap. Evaluate an explicit common lifetime or an idiomatic index-based representation before widening the language contract. |
| Gains come solely from process startup or a smaller runtime | Limit performance claims to the measured use case. Publish sustained losses and the cost of compilation. |

### Evidence required for release

* **Correctness.** Compare supported deterministic programs to the base release. For nondeterminism check legal traces and ordering constraints. Generate small typed programs and vary aliasing, nil, duplicate destinations, early exits and failure points. Keep minimized failures. Test diagnostics independently of compiler crashes and linker errors. Compare eligibility under default optimization, `-N`, `-l` and supported PGO settings. Keep code-size or target-limit failures separately classified.
* **Lifetime accounting.** Use a test-only ledger keyed by allocation generation, with an independent oracle for expected obligations. Count transfers, reads after release, outstanding loans, duplicate releases and live runtime records. Force rapid reuse and poison freed storage in tests. Require zero outstanding obligations at each completed lifetime. Reconcile process-lifetime roots separately. Repeat after caches reach steady state. Run a million owner replacements, map churn and worker bursts. Predefine a tolerable retained-byte slope and require its upper confidence bound to meet the budget. A noisy estimate consistent with zero is insufficient.
* **Concurrency.** Enumerate small schedules for zero, one and two buffer slots, duplicate cases, cancellation and close. Validate memory ordering and absence of stranded registrations. Stress real parallelism and forced preemption separately. A race test of the host harness leaves the checked executable untested.
* **Compatibility.** Require every promised positive case and negative test to pass, zero unclassified changes to the previous corpus and no unknown runtime call paths. Bootstrap cleanly. Run the upstream distribution tests, compare ordinary binaries and benchmark compiler time and memory with the mode off. Repeat on each supported target. Rebase and repeat before claiming support for a newer stable Go.
* **Performance.** Measure cold and warm builds, link time, binary size, process startup, steady-state CPU per operation, throughput, p50/p95/p99 latency, peak and idle RSS, outstanding bytes, retained pages and syscall counts. Use matched inputs, independent runs, confidence intervals, multiple working sets and worker counts. Record hardware and toolchain. Compare stock Go, the ordinary fork and checked mode. Separate startup benefits from per-operation cost and report losses. Set workload budgets before measurement. Require investigation of repeatable ordinary-mode regressions and block unexplained memory growth even when latency improves.

Evaluate a restricted Linux pilot only after steps 0 through 2 for programs within its documented limits. A general production claim requires the later runtime, library, tooling and application evidence. No sample count can certify every Go program. Publish the admission contract, trusted components, unsupported boundaries and remaining risks with each release.
