# Ownership mode release contract

This is the target for a supported release. The [support table](ROADMAP.md#remaining-release-work) describes what works today. Keep the mode experimental while any required check is incomplete.

## What a successful build must mean

With `-ownership`, the compiler and linker must establish a lifetime for every reachable allocation and a contract for every reachable runtime call. A checked executable must preserve Go semantics without a tracing collector. Reject an unknown effect at its source when possible. Report an incompatible package at the import or link boundary. Never accept a program because an optimization happens to remove an unverified operation.

The ordinary build must retain upstream behavior. Keep the analysis, additional metadata, runtime entry points and diagnostics out of the ordinary path. Compare objects, export data, binaries, compilation cost and program behavior with the pinned upstream release. Investigate every difference.

## Values and control flow

* Identify storage by its allocation or frame and its generation. An address can be reused. A slot, its current value and a loan of its old value are distinct.
* Track initialization, ownership and borrowing at each field or indexed path. Distinguish a moved value from a valid nil value. Assume overlap unless the analysis proves disjointness. Check each possible origin at a join.
* A transfer consumes the source obligation and establishes one destination obligation. Reads require a live value. Mutation requires exclusive access to the affected path. A retained loan lasts through its last reachable use, including deferred calls, loop backedges, queued operations and suspended frames.
* Evaluate operands once in Go order. Track acquired temporaries separately from committed stores. On failure, retain committed effects, retire pending temporaries and preserve the original failure or recovery behavior. Check normal return, panic, nested failure, recovery and goroutine exit separately. Include named results, implicit faults and range-over-function defers.
* Each completed lifetime must release storage exactly once or pass responsibility to a live owner. A transfer alone cannot free the storage. Earlier release is legal only if unobservable. Respect the specified behavior of return from main and abrupt process termination. Classify still-live frames and roots separately at termination. Do not synthesize user defers on paths where Go skips them.

Use the [control-flow graph](flow.go) for forward initialization and backward liveness. Check generated operations independently after lowering. For immutable string snapshots and lists of strings, verify that each owner and view keeps its original header and that a saved result survives cleanup unchanged. Include implicit writes by range and select. Every read of a view must follow its binding on every path since its backing storage was acquired, including a new acquisition in the same slot on a loop backedge. An optimization that cannot preserve the proof must be disabled for the affected transformation or diagnosed. Track and resolve any difference in eligibility across configurations for identical source and target semantics.

## Packages, graphs and concurrency

The [call summary](../ir/ownershippkg.go) must describe every effect callers rely on. Extend the versioned representation before admitting a new exported effect. Check origins, field roles, retained loans, transfers, writes and exceptional exits against the body. Check interface conversions and concrete generic instantiations, including instantiations sharing machine code. If release behavior differs, it must be recoverable unambiguously from the selected implementation or dictionary. Reject stale and incompatible summaries.

For a shared graph, identify who owns each allocation and what bounds every non-owning link. Test cancellation trees, server connection tracking and pooled connections. A lock protects access but cannot by itself justify that a target remains live. Require both a lifetime proof and a synchronization proof. Reject an unresolved cycle, a reader that can outlive the value it observes, and a release racing a reader.

For a channel, distinguish the channel's lifetime, the right to close it, and each payload's lifetime.

1. A parked operation may publish an owner to a mailbox. A select transfers only the winning offer. A successful handoff consumes the sender's right to release the value, even if the sender is still asleep.
2. Delivery consumes the mailbox entry. Cancellation returns an unmatched payload to its cleanup path. If a receiver has already acquired the payload, no sender cleanup may release it. A full-buffer exchange moves the oldest message to the receiver and the parked sender's message to the vacated slot.
3. A close requires one authorized closer. Every other sender and every operation requiring a non-nil one-value pointer receive must finish before the earliest possible close. For a worker this can be its launch, and for a deferred close an early exit can follow registration. A wait must account for the right worker, phase and completion count. Buffered values remain live after close.
4. Verify scheduler storage, waiter removal, stack relocation, publication and memory ordering separately. No dangling pointer into a relocated stack may survive. Require native parallel and forced-preemption tests in addition to deterministic schedule exploration.

## Evidence before release

* Require zero known incorrect acceptances, miscompilations, unclassified calls, stale accesses, duplicated or missing drops, races on ownership state or stranded waiters. Seed faulty operations and require the checks to detect them. Keep minimized failures. [Allocation and transfer traces](MEASUREMENTS.md#tracking-individual-allocations) observe specific executions. They cannot prove the compiler rules sound on their own.
* Compare with upstream for deterministic results and allowed concurrent traces. Run the complete compiler and distribution tests, optimization variants, fuzzing, library suites and real applications on each claimed target. Start with Linux/amd64 and Linux/arm64. Vary CPU vendors and processor counts. Keep rejected programs in the compatibility report.
* Include a recursive parser, a streaming command, cancellation under backpressure, third-party module tests and a sustained HTTP service with timeouts and shutdown. Test real module, workspace, vendor, cache and editor workflows. Test the runtime contracts behind reflection, I/O, timers, synchronization and cleanup.
* Compare stock Go, the ordinary fork and checked builds. Require zero attributable ordinary-mode regression and zero unexplained retained growth after warmup. Record live bytes, allocator retention, fragmentation and process roots separately. Specify workload sizes, run counts, environment, confidence method and acceptable measurement error before qualification. Set performance budgets per workload before tuning. Report CPU, throughput, startup, p50/p95/p99, peak RSS and compile time, including losses. The previous ordinary compiler RSS and checked tail latency findings require fresh measurements.
* Publish the trusted boundary, supported semantics and limitations. Rebase to a current stable release, repeat verification, obtain independent review, address findings and verify the exact release revision in CI.
