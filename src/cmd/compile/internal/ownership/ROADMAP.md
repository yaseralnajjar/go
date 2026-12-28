# Ownership mode and the path to a supported release

**Release decision.** Keep `go build -ownership` experimental on Linux/amd64. The branch is based on Go 1.27.5. A checked link restricts the executable to code with a known allocation and cleanup contract. Programs outside that contract must fail compilation or linking.

## Direction after the December 2026 assessment

An assessment at `701b6c75` measured the distance to the standard HTTP service and reviewed the design. Its results replace the earlier count of five blocking dependencies.

* The [service](testdata/compat/httpservice/main.go) fails in ten packages: `internal/chacha8rand`, `internal/sync`, `hash/crc32`, `crypto`, `crypto/internal/entropy/v1.0.0`, `net/textproto`, `net/http/internal`, `mime/quotedprintable`, `hpack` and `unicode/norm`. Of the 186 packages in the `net/http` graph, 113 produce no checked archive. `net/http` itself has never been compiled in this mode.
* Several packages count as supported only because a partial replacement is selected. `os` has no `Open`, `net` has no `Listen` and `encoding/json` has no decoder.
* Shared records, contexts and channels are lowered to a fixed set of variables. That cannot describe a server with an open number of connections. The linker also refuses indirect calls and functions that can grow their stack.
* Small refactorings of an accepted program are often rejected, because each lowering recognizes a particular form of the source.

The remaining work follows from these results.

1. Add no further rules for individual constructs and no further rewritten library packages. Existing ones receive corrections until they are replaced.
2. Use the upstream scheduler, stacks, channels, timers and poller, with the collector unreachable and storage managed by an explicit allocator. Keep the present runtime until every program accepted today runs on the new one.
3. Replace the separate borrow analyses with one analysis of places, origins and release obligations on typed IR, as described under [compiler architecture](#compiler-architecture). Run it in report-only mode first.
4. Release live owners during a panic through the runtime's unwinder instead of changing function signatures.

**Open question.** No tested rule yet reclaims an object graph such as a connection, its response and their pooled buffers without either a stale access or a leak.

**Claims.** With `-d=ownclaims=1` and the build tags `goownership.nogc`, `goownership.heap` and `goownership.claims`, the [compiler](../ssa/claims.go) counts the claims on objects that have several owners, and omits the counting where a loan is enough. This is an experiment with internal settings. It releases shared objects without a rule for groups, but objects in a cycle stay behind. A GET of the HTTP service takes 44 µs of CPU time, against 28 µs with the ordinary compiler in the same run, at 74 % of its throughput and a p99 latency of 1.10 ms against 0.93 ms. A POST takes 61 µs against 30 µs, at 61 % of the throughput and with 1.54 ms against 1.29 ms. These are medians of seven runs that differ much. In the first version, a GET took 69 µs, at 46 %, and a POST 86 µs. This is still far outside the limits of 15 % that decide whether the design stays. They apply to a comparison with a safe specialized version, which does not exist yet. The compiler finds out which functions end no loans and which results are loans, for calls by name. With this, a GET changes 649 numbers of claims, and a POST 809. That is 65 % less than with a claim for each use. A second review found six ways in which programs could lose an object that was in use or get a wrong value, among them variables of functions that recover from a panic. Each has a program now that failed before its repair. A frame that a panic or `runtime.Goexit` ends gives up its claims. A review of this found two wrong releases, after a fault in an atomic load of a nil address and in mapped memory, and three leaks. They are repaired. Then 178,155 runs of 25 functions, with a panic at each point where they call something, gave the results of ordinary Go and left nothing behind. The linker refuses a program in which only some packages count claims. Data races on pointers are not detected and can release an object too early. The settings have run on linux/amd64 only.

## Completion matrix

The *checked compiler* is the published `-ownership` mode with its own runtime. It receives corrections only. The *new path* is the upstream runtime with the collector unreachable, an explicit allocator and one lifetime analysis. With `-d=lowerlifetime=2` it compiles small programs that release what they allocate. Nothing in this table is qualified for production.

Demonstrated means shown for restricted cases. Implemented means that the code exists and has its own tests. Verified means that somebody other than the author has reviewed and tested it.

| Area | State | Demonstrated | Limits and known failures | Exit criterion | Depends on |
| --- | --- | --- | --- | --- | --- |
| 1. One flag, native build | Demonstrated | Checked compiler, for programs inside its contract | `go test -ownership` cannot build tests that import `strconv` or `fmt` | Every program accepted today builds on the new path | 2 to 6 |
| 2. Runtime without a collector | Verified on linux/amd64 | Build tag `goownership.nogc`. The linker finds no reference to marking or sweeping. Goroutines, threads, defers, timers and pinners do not add records per operation | Memory from `new` and `make` is not freed. Tests that wait for a collection cannot pass. A running trace, CPU profiles, cleanups and synctest bubbles add records, as listed in `runtime/nogc.go`. Threads are reused on Linux only. Lock ranking, asan and msan have not been run | The same on each supported platform | none |
| 3. Explicit allocator | Verified on linux/amd64 | `runtime/ownalloc.go`, with bounded retention. With the build tag `goownership.heap`, `new`, `make` and the like use it, and `runtime/ownheap.go` releases single objects, counts live ones and stops at most invalid releases. Channels and timers become free once no thread can still be using them | A map is released with its tables, but not what its keys and elements refer to. While it exists, replaced tables stay, so it can take twice the space. A `reflect.MapIter` at a deleted entry with a large key or element can show an entry that was added later. A release of a channel or timer now and then waits for all processors, up to 21 ms in a test with four busy ones. A channel released while a goroutine is blocked on it leaks. Timers released while active keep their memory until they have fired and the heap is trimmed. With the tag, `Unlock` of a `sync.Mutex` or `sync.RWMutex` no longer accesses it once others can know that they are the last to use it. Neither the return of `Once.Do` nor a value found in a `sync.Map` proves that other calls are done. The nodes of a `sync.Map` have no release. Neither cgo checks nor heap dumps know the pointers in an object | A compiled program frees all that it allocates, according to a ledger | 2, 4 |
| 4. Lifetime analysis | Implemented | [Reports](../lifetime/lifetime.go) an owner and release points for each allocation in eight standard packages, with `-d=lifetime=1`. With `-d=lowerlifetime=2`, the compiler releases storage that has one owner. The closure of a `go` statement is released when the goroutine ends. A [test program](../gc/testdata/zero.go) with structs, slices, strings, maps, closures, interfaces, channels, `append`, deferred calls and recovered panics ends with as many objects as it started with. If the owner depends on a value, the program compares pointers. The tests of 31 standard packages give the same results with and without releases | Much storage still leaks. In `net/http` and all packages that it imports, 4,386 sites release storage, 5,618 pass it on to the caller or keep it on purpose, and 16,099 leak it. 8,739 of the last are calls that do not say who owns the result, and 4,671 are shared. A [test](../lifetime/released_test.go) fails if fewer sites release storage. [Another](../gc/lowerlifetime_apps_test.go) does 26 kinds of ordinary work with the standard library, such as parsing, compression, templates and worker pools. All give the right results, but each round leaks between 5 and 266 objects. The export data says what a function does with storage and who owns its results, also for the packages of the runtime and through `go:linkname`. A function whose result is new storage only in some cases tells its caller at run time. A review of this found nothing wrong. Functions that call each other are analyzed again until nothing changes any more, which takes up to twice as long for a package like `go/types`. Calls of unknown targets and of interface methods still do not say who owns a result. In tests with errors made in this export data, 87 of 3,243 errors lead to more releases and no test shows harm or its absence. A function with a tail call releases nothing. A panic leaks what a function without a `defer` has, and what the results of one with a `defer` refer to. Two rules that leave allocations out have no test that fails without them. A review of the first releases found no wrong one, also not in the tests of 56 packages and in 976 programs of `test`. Later one was found in package `net`: the analysis took a returned function for nil. It is corrected, and there is a test. A review of the releases added after that found four wrong ones: after a panic stopped by a call that is deferred in a range-over-func loop, after `make` fails with a constant size, in the child of a fork, and behind a pointer that C returns. They are corrected. The first two have tests that run a program. For the other two, a test checks that such functions are left out. A function that would need more than a few seconds of analysis is left out too. Two mistakes were found and corrected while the releases of maps and of closures of `go` statements, and the summaries of the runtime, were written: the runtime keeps the handles of weak pointers, and the names that package `reflect` makes. A review of them found another wrong release: a function that uses package `unsafe` can have a pointer into the tables of a map that nothing else refers to. Two reviews of the repairs found six more ways to do such things with `unsafe`. So the analysis no longer tries to follow these pointers. A function that converts a pointer that can lead to a map to or from `unsafe.Pointer` does not release maps, and its callers do not release storage with pointers that they pass to it. The first form of this rule had exceptions. A review found four more wrong releases, and most of them were due to the exceptions. So there are none any more. A review of that rule found three more kinds of wrong releases. Two of them were due to something that only looks like a map, such as a copy of the header of one. Now the runtime tells them apart: it releases tables only together with a header that it has made itself. The third was a function value that has been converted to another type. The analysis now takes such a function for an unknown one. There are about seventy cases for all this. Storage whose address goes to a system call as a number is released, because the call has it only until it returns. A review of this found four more kinds of wrong results, all in programs that break the rules of package `unsafe`. Two are repaired: a number inside a struct when a function has been converted to another type, and a function without a body that another package provides in Go. The other two are not covered: making a pointer from an address that a system call returns, and writing the mark of a genuine header into a copy. The two repairs and the analysis of functions that call each other have not been reviewed yet. Each of three reviews found wrong plans, the last one for keys of maps, `range` with `=`, imported functions, structs of more than 64 words and package `reflect`. All are repaired and have test cases. The random functions now have these forms, except for `reflect` and strings made with package `unsafe`. They found one more defect in `range` with `=`. The analysis now reads functions that package walk has put in the order of evaluation, and no longer has a model of that order. Since then, 20,000 functions from each of two new seeds show no defect. Allocations that stay in the frame are not counted any more. In `net/http`, 100 of the other 587 sites have one owner and 400 are shared | No wrong plan in new random runs and in the cases of the reviews, and the compiler acts on the plan | none |
| 5. Shared object graphs | Implemented | [Claims](../ssa/claims.go) release shared objects that are not in cycles. What an atomic pointer has referred to is free after about 0.1 seconds. [Programs](../gc/testdata/claims) for about 50 topics and random programs check them | Cycles leak: 13 objects for a `container/list`, 15 to 32 for the server side of an HTTP connection, 18 to 31 for the client side. In a model, `TimeoutHandler` and `MaxBytesReader` leave about 10 per request | A rule without stale access or leak, or a decision on what to accept instead | 4 |
| 6. Panic, Goexit and recover | Implemented | Checked compiler, for restricted forms. On the new path, functions with a `defer` release what they own, also after a panic or `runtime.Goexit`. With claims, the runtime's unwinder gives up those of all frames that end this way, and [programs](../gc/testdata/claims/ru_points.go) check it | Without claims, functions without a `defer` leak then. With them, `string(b)` loses its result if `b` is in mapped memory that faults and the program uses `debug.SetPanicOnFault`. With `-gcflags=all='-N -l'`, a function that waits also keeps what only its unused variables refer to | The ledger is empty after nested panics, Goexit and defers in range-over-func loops | 3, 4 |
| 7. Goroutines, channels, timers and netpoll | Implemented | The new path runs the upstream code | The runtime can release channels and timers. So far compiled code does so for channels in a small test only. The checked compiler has fixed sets of workers and channels | Upstream tests of `runtime`, `sync`, `time` and `net`, except those that need a collection | 2, 4 |
| 8. Exclusive mutation and data races | Demonstrated | Checked compiler, for restricted forms | Ordinary Go programs often break both rules of the [contract](CONTRACT.md) | The contract as written | 4 |
| 9. Standard library | Not supported | The checked compiler replaces `os`, `net` and `encoding/json` by partial versions | 113 of the 186 packages below `net/http` have no checked archive | All 186 packages build without changes for this mode, except for the runtime | 1 to 7 |
| 10. HTTP service on `net/http` | Blocked | On the new path the unchanged service runs on the unchanged `net/http` without a collector and with releases: connection reuse, long polls, deadlines, chunked bodies, malformed requests, recovered panics and graceful shutdown, with 16,000 requests of each of 14 kinds. The load was run by hand. A [test](../gc/httpservice_test.go) runs the service with its own client and limits what a GET and a POST may leak | With releases it leaks 21 objects for a GET and 33 for a POST. With claims, 5,000 requests of either kind on one connection leave none, but each connection leaves 15. In an earlier state it leaked 23, 34 and 18 for a connection, had 248 MB after 100,000 GETs, and 14 MB with the collector. 18, 22 and 14 of these objects were in the shared graph of the request, see row 5. The checked compiler stops in ten packages | The service runs under sustained load, and the ledger is empty after shutdown | 2 to 9 |
| 11. Third-party modules | Demonstrated | xxhash and small compatibility programs | `uuid.MustParse` is rejected | Selected modules pass their own tests | 9 |
| 12. unsafe, assembly, cgo and reflection | Demonstrated | Static reflection and checked assembly leaves | The analysis reads the Go functions of the runtime, but knows assembly by its declarations only. A false `go:noescape` is noticed only if the definition is in the export data of an imported package, and has operands and results with the same words | Each entry of the runtime, reflect and assembly has been audited | 4 |
| 13. Evidence of memory safety | Demonstrated | Random programs compared with an interpreter, seeded faults, reviews | Nothing detects a stale access in a compiled program | All seeded faults are found, and stale access is detected in a compiled program | 3, 4 |
| 14. Performance | Demonstrated | Selected programs with the checked compiler | On the new path the HTTP service needs 3 to 7 µs more of processor time per GET than ordinary Go, but it is compiled without inlining. There are no other figures. The analysis takes 41 s for `crypto/tls` | Budgets, and measurements within them | 1, 10 |
| 15. Ordinary Go unchanged | Demonstrated | Without the tag, one function of package `runtime` differs from Go 1.27.5 with the allocator added, by one instruction | Not all of `all.bash` has been run on one revision | Upstream tests pass, without a measured regression | none |
| 16. Platforms | Demonstrated | linux/amd64 | No native runs elsewhere | Native runs on each target | 10 |
| 17. Diagnostics and tools | Demonstrated | Messages of the checked compiler. Heap profiles without a collector | The goroutineleak profile returns an error without a collector | A user can act on each message without reading the compiler | 4 |
| 18. Complexity | Not started | None | More than 60 passes for single constructs exist beside the new path | The old passes and their runtime are deleted | 1 |

### Release gates of the checked compiler

Keep the area table below and these cross-cutting release gates together. Update both from the same source revision after each integrated pass. A gate stays open while any listed case is unsupported, any negative control succeeds, or equivalent release evidence is missing. Reproduce a result on the revision under review before carrying it into a release decision.

| Gate | Evidence and present boundary | Required demonstration |
| --- | --- | --- |
| Lifetime inference and cleanup | **Partial.** [Saved copy windows](copywindow_internal_test.go) at `b998a94f` support either operand and track changes to the cursor and header. [Saved suffixes](readcount.go) at `816815b0` retain read bounds through independently checked prefix cuts. [Entry length proofs](readprogress.go) at `d71ceb8a` survive guarded clipping, suffixes and direct defers with unnamed results. [Request values](contextvalue.go) at `ed135a9c` preserve type, shadowing and cancellation identity. At `c04e5d87` [worker-owned contexts](contextframe.go) borrow an ancestor and dispose of local timeouts at frame exit. [Synchronous writer calls](builderframe.go) at `684ac726` retain the original storage through nested calls. [Synchronous byte loans](lendbytes.go) at `0860c598` support scalar controls and checked error results. [Snapshot temporaries](snapshot.go) at `90fc18c4` retain the loop depth of borrowed headers. [Conditional storage](cursorcompact_linux_amd64_test.go) at `41539ff0` tracks borrowed input and private copies across branches. [Closed graph lifetimes](graphplace_linux_amd64_test.go) at `80aa4ab6` eliminate node storage across finite traversals. [Paired buffer lifetimes](recordprotocol_linux_amd64_test.go) at `fc6f558a` preserve the original owners through a wrapper. [Stored receiver lifetimes](recordrebind_linux_amd64_test.go) at `7a969e35` distinguish saved copies from replacement slots. [Receiver replacements](CHECKING.md#replacing-a-buffer-through-a-method) at `739aecd0` preserve old loans through acquisition and check each new generation in the caller. [Callback views](CHECKING.md#passing-a-callback) at `fc14e06f` inherit the proved input lifetime across named functions and returned tuples. [Stateful conditions](CHECKING.md#stateful-calls-in-conditions) at `594e5f68` preserve transfers across loop tests and conditional evaluation. [Search endpoints](CHECKING.md#using-a-search-result-as-a-cut) at `d284a561` preserve header identity across calls and separate safe bounds from progress. [Tuple widths](cursorflow.go) at `5d7e9008` retain the original input bounds across call temporaries. [Saved counts](sized.go) at `6d4ec581` combine initializer bounds and dominating guards independently of later header changes. [Allocation frames](fixedaudit.go) at `21a2beb5` check caller-backed string returns across scratch cleanup. [String loans with checked errors](stringview.go) at `ef34cd2d` carry the input across packages. [Last-use exchanges](textupdate.go) at `4e3c94cd` follow source generations and preserve surviving views. [String transfers](texttuple_test.go) track independent owners, static errors and multiple views of one input. [Replacement](textbindings.go) keeps a stable owner through checked branches and loops. [Returned element loans](CHECKING.md#returning-an-element-of-a-slice) keep caller storage alive through the last indirect access. [Closed queues](buffer_linux_amd64_test.go) release allocated rings after the last transfer. The channel slot outlives the ring. The compiler tracks aliases, partial moves and conditional cleanup for checked paths. [Cursor order](cursororder.go) survives checked loop backedges and the last use of intermediate bounds. [Count proofs](readcount.go) cover repeated copies into a suffix and consumption of a prefix through a checked call. [Stable pointer copies](stablealias.go) share receiver loans across [input replacement](recordreset_test.go). Field liveness extends beyond one word of distinct intervals through direct pointer copies. Repeated tests of an invariant can distinguish the selected owner at a join. Correlations between changing values and combinations of earlier tests can still be lost. [Evidence](#ownership-and-lifetime-evidence) | One path model for initialization, partial moves, aliases, last uses, recursion and cleanup through all exits. Compare inferred and lowered obligations, including interrupting each assignment operand. |
| Package and generic effects | **Partial.** [Private table projections](privateindex.go) at `79036a1f` require a bound at every retained caller. [Imported request methods](contextvalue_linux_amd64_test.go) at `ed135a9c` project checked fields. [Library-local specialization](../noder/ownershiptemplate.go) at `faa4a6de` keeps exported bodies separate from local calls. [Type queries](CHECKING.md#static-type-descriptors) at `0644be2c` preserve layout across generic calls and require concrete types for identity. [Typed address uses](../noder/ownershipaddress.go) distinguish field layouts and comparisons from retained pointer values. [Recursive type summaries](../noder/ownershipsummary.go) at `80aa4ab6` are validated after method installation. [Argument origins](../../../go/internal/load/ownershiparguments.go) at `e25eab1d` connect fresh receiver construction to indirect method demand. [Local receivers](../../../go/internal/load/ownershipreceiver.go) at `2a1d7440` avoid requesting unrelated methods from sibling packages. [Receiver selection](../../../go/internal/load/ownershipreceiver.go) at `ea30c509` preserves method identity through direct calls and forwarded arguments. [Template dispatch](../../../go/internal/load/ownershiptemplate.go) at `feba8628` follows supplied package values. [Search summaries](matchbyte.go) at `ce246685` connect returned offsets to matched bytes. [Context helpers](contextframe.go) at `9369a973` can forward live signals through multiple packages. [Forwarded interface arguments](recorddispatch_test.go) at `cc66c874` can specialize alongside stored receivers across package boundaries. [Imported synchronization methods](syncimport_test.go) are checked per receiver. [Insertion points](position_test.go) retain inclusive bounds through imported calls. [Initialization proofs](COMPATIBILITY.md#imports-used-only-for-type-checking) separate passive runtime dependencies from executable tasks. [Element summaries](elementlookup.go) identify the source when exactly one slice can supply the pointer. [Private whole-record initializers](constructorinit.go) are checked in each consumer. [Forwarded constructors](recordinput_test.go) carry stored receivers across public and private calls. Private buffer views keep their own method summaries. The driver separates signature, body and initialization dependencies. Package selectors and compiler pragmas have declaration-local scope in the reachability analysis. The compiler resolves concrete methods individually. Both compiler walks check interface method signatures and retain uncertain generic candidates. The [driver](../../../go/internal/load/ownershipresult.go) follows selectors through returned records and elements. Names absent from a package no longer change its cache key. Several receivers can still declare the same name. Imported methods and generic functions can return several independently borrowed pointers and slices through multiple packages. Tuple calls require simple record arguments and a verified declaration or forwarding return. Methods and helpers can forward several private records, including repeated arguments, and transfer errors and scalars between them. Method summaries relate returned counts to explicit slice arguments across package boundaries. A signed result still requires a lower bound. Direct interface calls through imported helpers can specialize type switches and concrete comma-ok declarations. General interface and container effects remain incomplete. [Evidence](#package-boundary-evidence) | Validate the owning field and borrowed view of a generic container through two packages, concrete and interface calls, incompatible roles, changed dictionaries and stale archives. |
| Exceptional control flow | **Partial.** [Process exit](processexit_linux_amd64_test.go) at `7c9b6366` skips user defers and halts all threads. [Forward exits](CHECKING.md#forward-exits-and-cleanup) at `79036a1f` share cleanup and join analysis with labelled breaks. [Owned slice results](cancelslice_linux_amd64_test.go) at `205703b2` transfer only after a successful return, with separate guards for process shutdown. At `d96bf735` [cancellation](cancelresult.go) checks private record and array results on normal and shutdown edges. [Recovered type tests and messages](CHECKING.md#observing-a-recovered-panic) require a unique answer on each exceptional edge. Checked panic, recovery and cancellation paths release staged values, including [owners in partially initialized synchronization records](ledger_linux_amd64_test.go). Worker panics still require a checked recovery path. [Evidence](#unwind-evidence) | Exercise named results, implicit faults, nested panic, recover, panic during Goexit and range function defers. Compare code size and execution cost. Account for main return, abrupt exit and live process roots separately. |
| Shared graphs | **Open.** [Mutable pool transfers](CHECKING.md#reusing-private-objects) at `e2e1797f` end exclusive access on return. Eviction of pointer-bearing graphs remains open. [Concurrent maps](CHECKING.md#concurrent-map-publication) at `38a7a20e` freeze private pointees and preserve presence across replacement. [Recursive snapshot paths](snapshotrecord.go) at `1eeffa56` retain previous versions under a common guard. [Value literals](graphvalue.go) at `c04e5d87` preserve shared targets and copy inline state. [Private cycles](graphvalue.go) at `80aa4ab6` preserve copied links and distinguish inline fields. [Static records](staticrecord.go) at `feba8628` have a unique statically allocated, pointer-free backing object. [Guarded and atomic publication](CHECKING.md#atomic-publication) at `30b3f25f` preserves identity across both protocols. [Private receiver paths](CHECKING.md#channels-and-configuration-on-a-receiver) preserve nested lock identity. [Typed atomic snapshots](CHECKING.md#atomic-snapshots) keep one generation across replacement. A [published channel](CHECKING.md#published-channels) retains its original identity over replacement. [Immutable pointers](CHECKING.md#pointer-publication-and-retries) retain identity across atomic APIs. [Constant messages](CHECKING.md#immutable-text-and-error-snapshots) survive replacement. Dynamic channel creation, mutable reference graphs and heap-backed error payloads still need lifetime proofs. [Synchronization fields](CHECKING.md#synchronization-fields) retain one identity across [bound pointer methods](syncmethod.go), nested captures and matching worker joins. Private and joined records share a binding graph for named links. Paths can cross cycles and method boundaries. Workers can keep conditionally selected pointer and slice fields in local bindings. Overlapping subslices can share guarded storage through repeated joins, including a leaf captured independently of its record. A worker can borrow a run-time selected element through conditional links in a fixed window. Saved views retain proven run-time endpoints across repeated launches, including an exact width relative to a variable start. Unconditional pointer and header reborrows in main preserve earlier aliases across verified joins. Parallel assignments and mixed short declarations share one check for connected groups of destinations. Captures can reach records through later stores and imported generic projections. Conditional rebinding, worker-side reassignment and arbitrary relationships between endpoints remain open. Conditional stores preserve nested value copies and pointer aliases. A joined path can be replaced while workers still use disjoint fields. Parent and worker can traverse guarded arrays and shifted views using bounded integer ranges. Each interval proof ends with its loop. Independent reads, scalar writes and link replacements can follow several selected paths without enumerating all combinations of destinations. Joined workers can follow the resulting paths and forward immutable inputs. Dynamic traversal and arbitrary graph mutation remain open. [Evidence](#graph-evidence) | Prove publication, lifetime and synchronization independently for contexts, connection sets and idle lists. Force address reuse while old readers are live. Remove a lock, a wait and a release in separate negative controls. |
| Scheduler and I/O | **Open.** At `62ad50d7`, [nonblocking accept](RUNTIME.md#interruptible-descriptor-operations) shares the read lock, deadline and shutdown path. Public network listeners and general server shutdown remain open. At `c89b5a2d`, [standard streams](RUNTIME.md#standard-streams) serialize partial transfers and retain inherited polling behavior. [Private workers](readall_linux_amd64_test.go) at `205703b2` can poll while constructing owned results. [Managed stream transfers](RUNTIME.md#interruptible-descriptor-operations) at `92d6e28a` run with per-call nonblocking flags. [Accepted connections](#standard-http-service) at `3cdc377b` use independent worker frames. [Interruptible descriptor waits](RUNTIME.md#interruptible-descriptor-operations) at `61949c21` coordinate duplex traffic, deadlines and close on stable descriptors. At `c04e5d87` a [single select arm](select.go) waits for parent cancellation or private expiry. [Datagram reception](RUNTIME.md#receiving-datagrams) at `0860c598` shares the existing poller and descriptor scheduler. [Conditional scan progress](orderprogress.go) at `90fc18c4` allows workers to normalize paths during concurrent requests. [Conditional calls](progress.go) at `feba8628` establish a scheduling point for a nonempty input. [Worker specialization](../noder/ownershippoll.go) at `1dd60711` preserves machine intrinsics. [Absolute deadlines](RUNTIME.md#sleep-and-cancellation) at `a235a10f` support timed cancellation during a blocking socket read. [Cancellation trees](RUNTIME.md#sleep-and-cancellation) at `11f59a28` propagate shutdown from workers through linked signals. [Timer claims](RUNTIME.md#sleep-and-cancellation) at `6ffee4c2` publish a single cause to all observers. [Concurrent JSON streams](testdata/tcpbench/json.go) at `cc66c874` drain active connections after listener shutdown. [Bounded submissions](RUNTIME.md#submitting-descriptor-calls) let workers reuse their threads across blocking calls. [Callback entry and Stop](callbacktimer_linux_amd64_test.go) compete for a single pending timer. [Private deadlines](RUNTIME.md#sleep-and-cancellation) survive losing select arms. [Timed descriptor waits](#standard-http-service) preserve the original monotonic deadline and a queued I/O completion receives a bounded poll interval. Disabled receivers participate in shutdown without a heap entry. An [open-ended TCP listener](testdata/tcpbench/handlers.go) passes [channels and configuration](CHECKING.md#channels-and-configuration-on-a-receiver) through receiver methods, dispatches a goroutine per connection, updates shared counters under a record lock and drains active connections on shutdown. The scheduler [reuses detached guarded stacks](workergrowth_linux_amd64_test.go) and retired worker slots within a live group. [Monotonic deadlines](#standard-http-service) work in workers that share a TCP listener. The scheduler and guard checker share integer trip ceilings for nested loops. Large critical sections and input-dependent bounds without a proven ceiling remain open. The Linux scheduler reuses threads and sizes guarded stacks from measured frames and recursion bounds. Immediate probes and upstream nonblocking descriptor operations share the current thread and respect processor recall. Scheduled `Select` and `EpollWait` calls can share one Linux poll entry per descriptor while retaining individual deadlines and output buffers. Select waiters share a packed union of event classes and one result scan with private mask matching. Readiness waits stay grouped across blocking calls. Busy dispatch shares a bounded retry interval across new arrivals and outstanding helper calls. Linux hangups and errors can wake matching waiters without a blocking call. The linker removes unused channel and descriptor storage from overflow blocks. On Linux/amd64 [idle mixed waits](RUNTIME.md#waiting-for-descriptor-readiness-and-blocking-calls-together) use directed wakeups at `e68c92ab`. Restricted signal policies retain timed retries. General netpoll, cancellation and stack relocation remain open. [Evidence](#scheduling-evidence) | General nested launch and wait, native preemption, moving stacks with live borrows, scheduler-integrated polling, Go deadlines, cancellation, close during I/O and bounded resources under sustained load. |
| Communication | **Partial.** At `ff90186a`, [suspended payloads](#channel-evidence) retain the earlier operands through cancellation. At `6c5613e4` [guarded channel reads](channelpublication.go) preserve the identity observed before unlock. [Select returns](launcher.go) at `ed135a9c` join at a single result slot. [Channel replacement](receiverupdate.go) at `c8cc263c` preserves launch arguments and rechecks close under a lock in main. [Shared initialization](oncefunc.go) at `08a5c833` preserves one guard through worker argument copies and closure captures. [Interface messages](interfacechannel.go) preserve the proven payload and reclaim queued copies. [Deadline cancellation](atomicvaluetext_test.go) publishes state and a cause before waking readers. [Published signal channels](atomicvaluechannel_test.go) can wake readers across two generations. A [broadcast service](testdata/bench/broadcast/main.go) replaces a notification channel while workers hold snapshots. Replacing a field read directly by workers and recycling dynamic channels remain open. [Stable pointer copies after receipt](packetreceive_linux_amd64_test.go) retain one packet identity across growth. Queues can retain owners across repeated joins. The checker allows a close after a verified final drain. A launch range may prepare private indices and checked addresses before registering workers. Several successive groups can share a loop. Each interval can include parent computation and guarded access before its own drain. Overlapping groups in the same iteration remain open. [Evidence](#channel-evidence) | Verify all commit and cancellation outcomes for buffered and unbuffered operations, close, duplicate select cases, blocked workers and shutdown. Check happens-before against independent traces. |
| Ecosystem | **Open.** At `d915dd8b`, [default formatting](defaultformat_test.go) works with standard writers and buffered output. At `b998a94f`, [buffered TCP handlers](testdata/netpoll/records.go) decode fragmented records into addressable fields and return JSON. At `9c47615a`, [nested stream adapters](recordloan_test.go) borrow mutable records across synchronous calls. At `c89b5a2d`, [buffered stdin and JSON stdout](stdio_linux_amd64_test.go) run together. At `7c9b6366`, [native exit](RUNTIME.md#explicit-process-exit) leaves two unresolved names in the service itself. At `1f38b113` [request cancellation](#standard-http-service) carries static causes across frames, timers and workers. The public HTTP build still fails in five dependencies. At `92d6e28a` [direct syscall importers](fileio_linux_amd64_test.go) preserve target error identities. Stored interface loans work for [worker-local descriptors](#standard-http-service) at `d71ceb8a`. Shared close and cancellation through those interfaces remain open. [The listener](testdata/netpoll/listener.go) at `3cdc377b` accepts its own sockets via syscall. Public construction and network error interfaces remain open. [TCP relay](testdata/netpoll/relay.go) at `61949c21` passes with inherited sockets. [TCP handlers](testdata/tcpbench/pool.go) at `e2e1797f` borrow a checked-out array for a complete connection. [Live reload](#standard-http-service) at `c58471cf` exercises persistent connections and quiescent readers. [TCP clients](#standard-http-service) at `1eeffa56` reload limits while requests wait. At `6c5613e4` [TCP clients](#standard-http-service) switched topics during active requests. [Long-poll requests](#standard-http-service) at `ed135a9c` carry typed context values across methods. The [long-poll service](testdata/tcpbench/watch.go) at `c04e5d87` combines buffered input, streaming JSON and shared cancellation. At `d96bf735` [per-request deadlines](testdata/tcpbench/alarm.go) run in TCP handlers. The service panel remains at 6 of 10 after [timeout parsing](duration_linux_amd64_test.go) at `920d47f7`. Listening, decoding, query parsing and formatting remain blocked. At `684ac726` the [JSON response stream](testdata/bench/jsonstream/main.go) runs in a private buffer. Recheck this through real HTTP handlers with live sockets. The [service counter](#standard-http-service) at `c8cc263c` can publish notifications synchronously. Worker publication and concurrent subscription remain open. [HTTP dependencies](#standard-http-service) at `faa4a6de` resolve the library method call and the read-only size table. Five packages still stop the build. The service also needs listener construction, shared graph retirement and streaming JSON. The [UDP collector](#standard-http-service) at `0860c598` validates JSON and exits on pipe closure. [HTTP](#standard-http-service) at `90fc18c4` passes `path` and reports eight blocking packages. [HTTP](#standard-http-service) at `41539ff0` still fails in nine packages, including two capacity checks in `path`. [Standard lists](#standard-http-service) at `80aa4ab6` pass directly and the HTTP build reports nine blocking packages. [Buffered transfers](#standard-http-service) at `fc6f558a` pass directly and the HTTP build gets past `bufio`. [Switching request inputs](#standard-http-service) at `7a969e35` works with standard buffered readers. [Concurrent JSON batch receipts](testdata/tcpbench/digest.go) at `fb9add75` combine buffered input, third-party hashing, shared statistics and a standard encoder. [JSON line processing](testdata/compat/logdigest/README.md) at `fc14e06f` combines real pipe I/O, buffered input and third-party hashing. [Interactive requests](testdata/tcpbench/lines.go) at `594e5f68` reuse the connection and finish partial lines on shutdown. [Latin-1 streaming](testdata/tcpbench/latin1.go) at `ea30c509` combines buffered reads, rune writes and JSON. [Tagged telemetry](testdata/tcpbench/telemetry.go) at `7d717ff8` uses static reflection and streams JSON. [Network endpoints](COMPATIBILITY.md#network-endpoints) at `ce246685` run over concurrent TCP connections. [Binary coordinate frames](testdata/tcpbench/vectors.go) at `1dd60711` exercise floating-point decoding and JSON replies. [Path service](testdata/tcpbench/paths.go) at `d284a561` streams JSON offsets. [Process monitoring](testdata/tcpbench/metrics.go) at `8d139234` serves live JSON snapshots. [UTF-8 streaming](COMPATIBILITY.md#reading-buffered-text) at `5d7e9008` runs over concurrent TCP handlers. [Named workers](COMPATIBILITY.md#passing-a-context-to-a-helper) at `9369a973` borrow contexts across package boundaries. [Context deadlines](COMPATIBILITY.md#cancellation-and-timeouts) at `a235a10f` retain timestamps across goroutine and package boundaries. [Derived contexts](COMPATIBILITY.md#cancellation-and-timeouts) at `11f59a28` support checked local parents and concurrent cancel calls. [Root contexts](COMPATIBILITY.md#cancellation-and-timeouts) at `6ffee4c2` support explicit cancellation and relative timeouts. [JSON marshaling](COMPATIBILITY.md#encoding-json-values) at `0b452270` includes tagged scalar records and imported snapshots. [Stream encoding](COMPATIBILITY.md#writing-json-streams) at `cc66c874` works on checked writers. The service needs decoding, ResponseWriter dispatch, request cancellation propagation and HTTP transport. [Buffered request logging](testdata/bench/requestlog/main.go) at `0433ed0d` combines `bufio`, `strings` and `strconv`. The [concurrent JSON stream](testdata/compat/observed.go) shares a package-defined accumulator. [Callback timers](RUNTIME.md#sleep-and-cancellation) support direct and deferred Stop. The [HTTP service](#standard-http-service) still fails to build. [Standard internal decimal formatting](#standard-http-service) runs in both ownership profiles. [Buffered TCP handlers](#standard-http-service) assemble complete records across reader refills. [Imported builders](collectionresult.go) place owning and borrowed results together. [Buffered record reads](rowcount_linux_amd64_test.go) can reserve storage without recovery for a checked sum of live fragments. [Concurrent TCP handlers](testdata/tcpbench/records.go) use ReadBytes through a descriptor adapter. The standard HTTP gate remains open. [Rune formatting](sliceupdate_linux_amd64_test.go) matches stock Go across the Unicode range. [Whole-string quoting](builderinput_linux_amd64_test.go) works for proven input sizes. [Imported append helpers](sliceupdateimport_linux_amd64_test.go) can grow a local buffer at direct calls. Unknown lengths and capacity-sensitive growth remain open. The [event index](COMPATIBILITY.md#indexing-json-events) runs in both profiles. [Full upstream sort sources](typeonly_test.go) type-check for static operations. Reflection-dependent calls still require checked bodies. [Unicode special casing](frozenlookup_test.go) can use caller-provided and static tables together. The [HTTP service](#standard-http-service) remains blocked. [Buffered reads](recordreader_test.go) and [writes](recordbuffer_test.go) work together on pipes and TCP streams with verified sources and sinks. Standard buffered constructors and size queries work on checked paths. [Buffered transfers](bufferflow_test.go) combine byte reads and writes, discards and borrowed windows. [Lookahead](bufferflow_test.go) can return different windows or nil across method exits. [Delimited TCP streams](testdata/tcpbench/lines.go) forward borrowed fragments through a reslicing writer. Assembling owned fragments with a final borrowed window remains open. A [streaming comparison](#standard-http-service) exercises a stored reader through a four-package construction and dispatch path. The [parser comparison](#standard-http-service) covers four public `strconv` functions, saturated results and checked error causes. Dynamic messages and concrete error access remain open. Private [lazy initialization](CHECKING.md#lazy-initialization-and-worker-results) works across packages for checked synchronous initializers. The [standard HTTP service](testdata/compat/httpservice) is the next integration gate. Both ownership profiles still match stock on 18 of 26 application probes. Ordinary builds match all 26. A TCP service passes borrowed generic buffers to a decoder and exchanges two processing windows at a worker join. The reference and checked services use the same syscall interface. The [standard HTTP build](#standard-http-service) still stops in 11 packages with and without cgo. [Evidence](#application-evidence) | Run a multi-package parser, streaming CLI, recursive workload, backpressured cancellable pipeline, third-party modules with their tests, and a long-running HTTP service with deadlines, cache replacement and shutdown. Audit every runtime, reflection, assembly and foreign boundary. |
| Targets and ordinary Go | **Open.** Linux AMD64 is the executable target. ARM64 runs portable analysis tests. Emulated ARM64 and 386 compilers reproduced an AMD64 shared-buffer executable and its rejection control. Emulated linkers reproduced three AMD64 worker layouts byte for byte. Ordinary executable comparisons cover selected applications. [Evidence](#platform-evidence) | Test native Linux/arm64 and amd64 with architecture-specific stack, ABI, atomic ordering and syscall checks. Compare ordinary builds with stock, repeat across optimization, PGO, build parallelism, tooling and stable Go updates. |
| Independent safety evidence | **Open.** [Shutdown guards](workerexitaudit_test.go) at `205703b2` reject non-nil empty slices, wrong header types and hidden initializers. [Bounded streams](interfacefactory_linux_amd64_test.go) at `816815b0` exercise stale guards and repeated cuts alongside cursor mutation tests and socket allocation traces. [Concurrent receipt handlers](netpoll_linux_amd64_test.go) at `d71ceb8a` passed the allocation ledger in both checked profiles. [Whole-buffer checks](syncpool_internal_test.go) at `e2e1797f` reject a gap in the guarded extent, incorrect lock or mode. A [two-object model](syncmap_internal_test.go) at `38a7a20e` checks mutations across allocation lifetimes. [Concrete linked histories](snapshotrecord_internal_test.go) at `1eeffa56` check the projection proof. An [independent suffix scan](taskread_internal_test.go) at `ed135a9c` checked pre-launch publication. The [wait verifier](frameexchange_internal_test.go) at `c04e5d87` rejects malformed dual-source registrations. At `d96bf735` the [graph oracle](rowlookup_internal_test.go) checks 262,144 control-flow graphs for pointer and tuple guards. [Guarded channel checks](frameexchange_internal_test.go) at `c8cc263c` reject altered handles, hidden operations and deferred runtime calls. At `1738d412`, [processor instruction checks](../../../link/internal/ld/ownershipfile_test.go) passed on amd64 and under ARM64 emulation. At `1e06d70e`, [branch displacement tests](../../../internal/goobj/ownership_test.go) and [direct archive checks](assembly_linux_amd64_test.go) cover the new leaf boundary. At `cd02b422`, [integer transfer checks](orderflow_internal_test.go) include exact length columns and machine overflow. [Length interval checks](headersize_internal_test.go) at `0433ed0d` compare branch outcomes with Go and additions with arbitrary precision. [Receiver audits](syncimport_internal_test.go) exercise malformed exports and changes after lowering. [Lowered paths](frameview_test.go) check growth and release while an element is live. The [ledger](elementlookup_linux_amd64_test.go) checks the last write at retirement. [Launch audits](child_internal_test.go) check loops, branch order and reset operands. The [tree oracle](../../../../runtime/ownership_schedule_linux_amd64_test.go) enumerates exit and registration orders with ascending and descending slot IDs. [Object mutations](linkheader_test.go) check missing and malformed worker roles. Independent models check graph updates, successive launches on reused groups, worker reuse, message lifetimes, signed index bounds, copied counts and status checks, and loop termination. They cover finite workloads and selected lowering paths. [Evidence](#verification-evidence) | Cover all storage and runtime entries with independent checking, mutation tests, differential fuzzing, forced relocation, race stress, a million replacements, timer churn and hours of service load. Resolve every unexplained divergence. |
| Performance and release | **Open.** At `c89b5a2d`, [standard-stream shutdown](#standard-http-service) used less sampled RSS than stock with higher median CPU and tail latency. [Concurrent JSON receipts](#standard-http-service) at `1f38b113` drained 1,024 connections per trial. The effect of host load and the cost of the full HTTP stack remain open. [Collected TCP frames](#standard-http-service) at `205703b2` cost less CPU with higher median latency than stock. [Bounded TCP](#standard-http-service) at `816815b0` measured less CPU and lower p99 but higher median latency than stock. [Buffered TCP](#standard-http-service) at `d71ceb8a` shows lower CPU and higher throughput but slower median batch latency than stock in this run. [Nonblocking streams](#standard-http-service) at `92d6e28a` improved CPU time and throughput on the short echo benchmark. [Persistent socket measurements](#standard-http-service) at `3cdc377b` show lower sampled memory but higher CPU and latency with lower throughput. [Pooled TCP measurements](#standard-http-service) at `e2e1797f` show higher throughput for per-connection buffers in both toolchains. [Persistent TCP samples](#standard-http-service) at `c58471cf` show stable checked memory and descriptor counts under concurrent replacement. See [request sequence measurements](#standard-http-service) at `ed135a9c`. The [long-poll comparison](#standard-http-service) at `c04e5d87` measured throughput, latency, CPU and sampled memory against stock. The [deadline workloads](#standard-http-service) at `d96bf735` used less sampled memory with higher private context cost and TCP p99 latency. [JSON streams](#standard-http-service) at `cc66c874` used more CPU and showed higher tail latency than stock. At `e68c92ab` the median idle wake improved for descriptors but regressed for blocking file calls. [I/O scheduling](#standard-http-service) at `c2e73803` reduces contention under load. Single-client CPU and the stock gap remain open. [TCP service measurements](#standard-http-service) show higher CPU and p99 latency at `13434a11`. [Concurrent reply delivery](testdata/bench/responses/main.go) measures queue throughput and process cost. [Conditional updates](testdata/bench/casupdate/main.go) can reuse the identity of a failed attempt. The [connection workload](#standard-http-service) still costs more CPU and has higher tail latency with either mutex or snapshot counters. The [TCP measurements](#standard-http-service) show fewer stack mappings. Thread handoffs, CPU cost, tail latency and sustained memory use under HTTP load remain open. The [mixed descriptor workload](MEASUREMENTS.md#mixed-descriptor-waits) ran faster at lower process RSS than stock in one environment with higher peak compiler RSS. The [queued TCP workload](MEASUREMENTS.md#owned-reports-across-joins) measured lower server CPU, sampled memory, latency and warm build time with higher throughput for the shifted window. Bounded retries improved the distinct-descriptor workload, while the shared case remains inconclusive. Caching implicit imports reduced warm build time on the TCP service. Cold starts and broader build costs remain open. Other workloads have unresolved overhead. Full qualification and final independent review remain open. [Evidence](#performance-evidence) | Freeze workloads and budgets before tuning. Compare stock, ordinary and checked builds with confidence intervals for compiler time and RSS, CPU, throughput, live and retained memory, startup and p50/p95/p99 latency. Require no attributable ordinary regression or unexplained growth. Qualify one exact revision with full CI, public documentation, independent review, fixes and revalidation. |

A new push must preserve scheduled validation for each earlier checkpoint. The [Linux workflow](../../../../../.github/workflows/ownership-linux.yml) groups runs by commit. Its distribution tests run on Linux/amd64. A separate Linux/arm64 job exercises compiler proofs and trace verification on that host. Checked executable support still requires target-specific runtime and linker work. An unexecuted or rejected workload remains an open item even when the workflow passes.

## Remaining release work

Each row describes a checked subset. A successful build of one example does not establish support for every use of the feature. The [ownership contract](CONTRACT.md) and [release criteria](#evidence-required-for-release) apply across all rows.

| Area | Current support | Remaining work |
| --- | --- | --- |
| Build and test | [One flag](README.md) for build, run, install, list and sequential package tests | Integrate test harnesses, instrumentation, module workflows and editor diagnostics. |
| GC-free execution | [Static CPU startup](RUNTIME.md#bootstrap-for-native-scheduling) at `1738d412`, [checked return-only leaves](../../../internal/goobj/ownership.go) at `1e06d70e`, checked packages linked with a [freestanding runtime](RUNTIME.md#lifetimes-and-code-generation) | Establish lifetime contracts for additional runtime services and verify every dependency. |
| Reclamation | [Joined values and queued submissions](ledger_linux_amd64_test.go), [backing storage at channel drain](RUNTIME.md#channel-handles-and-buffer-lifetimes), [checked exits](unwind.go), deferred cleanup and worker exit signals | Handle interrupted transfers through borrowed and partially initialized storage, arbitrary deferred calls and goroutine exits. |
| Ownership inference | [Control flow](flow.go), [wide projections](projectionlive.go), [parallel declarations](CHECKING.md#borrows-in-short-declarations), [storage generations](flow.go), conditional moves, [paths through nested captures](CHECKING.md#extending-a-shared-path-in-a-worker), loop checks and summaries for imported calls | Carry one model of moves, escapes and initialization across nested values and packages. |
| Borrowing | [Selections across owners and nil paths](joinloan_test.go), [post-escape binding checks](joinloanaudit_test.go), [guarded cross-package element results](elementlookup_test.go), [Repeated decisions](CHECKING.md#repeating-a-decision-about-a-borrow), [imported path projections](linkpath.go), [field and element loans in shared graphs](sharedrecord.go), [Mutable subscripts](CHECKING.md#following-a-mutable-subscript), [scoped shared aliases](CHECKING.md#extending-a-shared-path-in-a-worker), [last use](CHECKING.md#local-borrows-and-slice-views), [local pointer copies](CHECKING.md#copies-of-local-addresses), [live fields of a pointer copy](CHECKING.md#live-fields-of-a-pointer-copy), [writes through separate copies](CHECKING.md#writing-through-separate-copies), [bounded array borrows](CHECKING.md#borrowing-from-disjoint-array-ranges), [range keys](CHECKING.md#borrowing-in-a-range-loop), [computed offsets](CHECKING.md#computing-offsets-from-saved-indices), [interleaved elements and fields](CHECKING.md#borrowing-interleaved-elements-and-fields), [shared reads through calls](CHECKING.md#sharing-a-pointer-for-reads), [fresh arguments](CHECKING.md#borrowing-a-fresh-call-argument), [derived addresses](CHECKING.md#selecting-a-field-through-a-local-pointer), [reassigned indices](CHECKING.md#reassigning-an-array-index), [fields at variable indices](CHECKING.md#borrowing-separate-fields-at-variable-indices), [disjoint ranges](CHECKING.md#borrowing-from-separate-parts-of-an-array), [calls on disjoint paths](CHECKING.md#calls-on-different-paths) and selected returned references | Track relationships between changing indices beyond [fixed array projections](arrayloan_test.go) and follow aliases across containers, indirect calls and returned views. |
| Pointer assignment | [Joined snapshot replacement](publication_test.go) at `30b3f25f`, [Rebinding after the final reader joins](sharedbinding_test.go), [parallel stores through aliases and conditionally selected receivers](sharedrecord_test.go), [replacement after a verified partial join](sharedrecord_test.go), [Simultaneous replacement](CHECKING.md#replacing-an-owned-pointer), [mixed writes](CHECKING.md#mixing-owners-and-scalars), [interrupted rotations](CHECKING.md#interrupting-a-pointer-rotation) and selected field and element stores | Check partial moves and reinitialization at arbitrary destinations and joins. |
| Panic and recovery | [Checked observations](panicflow_test.go) include runtime faults through imported functions. [Explicit panic and selected implicit failures](CHECKING.md#exceptional-exits), including [ordered call arguments](CHECKING.md#evaluating-temporary-arguments-in-order), [short-circuit operands](CHECKING.md#short-circuit-evaluation-and-recovery), [scalar result checks](CHECKING.md#evaluating-scalar-expressions-before-committing-results), [named stores](CHECKING.md#recovering-between-named-stores) and [indexed writes](CHECKING.md#checking-indexed-writes) | Verify general unwinding, nested failure and recovery across frames. |
| Goroutines | [Launches after checked inputs](workerrange.go) and [per-invocation synchronization records](synclocal.go) at `3cdc377b`. [Worker progress across optional cuts](drainloop.go) at `920d47f7`, [Guarded startup](launcher_test.go) at `0860c598`, [Descriptor and file wakeups in either order](poll_linux_amd64_test.go), [fixed stack reuse across main handoffs](workergrowth_linux_amd64_test.go), [open-ended child launches](RUNTIME.md#open-ended-child-launches), [slot reuse with pinned tree roots](workerlayout_linux_amd64_test.go), [direct launch-only functions with zero or pointer-free snapshot arguments](valueworker_linux_amd64_test.go), [overflow storage by reachable operation](workerlayout_linux_amd64_test.go), [repeated launches through private and imported helpers](RUNTIME.md#launching-from-helpers), [loop progress across several counters](orderprogress.go), [thread reuse across compute and I/O](workerfile_linux_amd64_test.go), [interleaved launches across repeated joins](taskcycle_test.go), [Multiple launches per iteration](RUNTIME.md#task-groups-and-results), [Concurrent returns from blocking calls](RUNTIME.md#borrowing-the-idle-p), [shared descriptor masks and epoll waits](poll_linux_amd64_test.go), [checked listeners](testdata/tcpbench/main.go), [nested TCP descriptor I/O with shared record paths and result publication across packages](workerfile_linux_amd64_test.go), [parallel work](RUNTIME.md#parallel-computation-and-communication) within the startup processor budget, growing worker table, [bounded nested launches](RUNTIME.md#bounded-child-launches), [input-dependent root and descendant counts, nested WaitGroup registration and joined descriptor I/O](RUNTIME.md#joining-a-tree-of-workers), stack reuse, [cooperative loop scheduling](RUNTIME.md#cooperative-loop-scheduling) through [local](pollhelper.go) and [imported helpers](../noder/ownershippoll.go), and [descriptor I/O with exclusive processor handoff](RUNTIME.md#borrowing-the-idle-p) | Support open-ended direct launches in main, dynamic completion groups, suspension through indirect calls and owned results, preemption, I/O deadlines, cancellation and scheduling under sustained load. |
| Channels | At `6c5613e4` [snapshot tests](channelpublication_test.go) cover independent queues and repeated publication. [Borrowed signals](contextlocal.go) at `c04e5d87` support repeated receives and select. [Receiver updates](receiverupdate_test.go) at `c8cc263c`, [Channel identities across assignments](CHECKING.md#channel-identities-across-assignments), [timed broadcasts on receiver fields](receiverinput_test.go), [queues surviving repeated joins](taskcycle_test.go), [multiple channels](RUNTIME.md#shared-channels-and-bounded-workers), mixed select with [timed withdrawal](sleep_linux_amd64_test.go), [slice and status replacement](slicereceive.go), [cancellation on loop exits](testdata/bytefreq/main.go), [alternative close sites](closeflow.go), [closing inputs shared with descendants](RUNTIME.md#closing-a-channel-shared-with-descendants), [close after joined producers](closehandoff_linux_amd64_test.go) and [completion signals across worker trees](RUNTIME.md#closing-after-completion-signals) | Handle concurrent waiter changes and close with outstanding senders. |
| Slices | [Constant allocation lengths](orderflow.go) and [transient address comparisons](address.go) at `cd02b422`, [Saved bounds](cursorzone.go) at `0860c598`, [Guarded multi-byte steps](cursorzone.go) at `90fc18c4`, [compaction and reverse traversal](cursorcompact_test.go) at `41539ff0`, [clamped endpoints](window.go) and [bounded growth](buffermethod_linux_amd64_test.go) at `739aecd0`, [allocation sizes derived from live rows](rowcount.go), [Variable distances from the end](extent.go), [Storage generations for returned elements](frameview.go), [Parallel rebinding of captured windows](sharedbinding.go), [bounded shared headers](cellwindow.go), [Element borrows through overlapping guarded windows](cellwindow_test.go), [disjoint mutable views with ordered capacity limits](orderflow_test.go), [joined append logs](sharedsequence.go), [counted prefixes and suffixes across packages](countwindow.go), [views across append and loop iterations](CHECKING.md#keeping-a-view-across-append), [parallel moves and replacement](CHECKING.md#parallel-slice-assignments), owned elements, fixed results and [independent owning results with scalars and errors](CHECKING.md#returning-a-growing-slice) | Track mixed borrowed and owning results, arbitrary returned views and backing stores across repeated growth. |
| Maps | [Guarded entries](syncmap_test.go) at `38a7a20e` support conditional insertion, comparison, exchange, deletion and clearing for statically identified keys. [Selected keys and owned values](RUNTIME.md#maps-of-owners) | Generalize key and value lifetimes, iteration and nested ownership. |
| Structs | [Immutable versions](snapshotrecord_test.go) at `1eeffa56` preserve old readers and checked links. [Conditional buffers](CHECKING.md#filtering-into-a-private-buffer) at `41539ff0`, [closed cyclic records](CHECKING.md#projecting-a-closed-graph) at `80aa4ab6`, [field projections through wrappers](recordbundle.go) at `fc6f558a`, [checked reinitialization](recordrebind.go) at `7a969e35`, [stored callback constructors and header replacement](buffermethod_test.go) at `739aecd0`, [function fields](callbackview_test.go) at `fc14e06f`, [Stateful operands](recordoperand_test.go) at `594e5f68`, [imported subrecords](syncimport_test.go), [Methods on stable receivers](syncmethod_test.go), [synchronization fields in private records](syncrecord_test.go), [record parameters](recordaccess_test.go), [private and joined record graphs](sharedrecord.go), [tuple projections](linkpath_test.go), [Independent fields](CHECKING.md#independent-ownership-of-local-fields-and-entries), [successive buffer loans](bufferloan.go) alongside immutable views, [typed worker snapshots](childvalue.go), private chains and [worker-built lists](CHECKING.md#publishing-sequences-from-workers) | Verify general recursive layouts and partial destruction. |
| Interfaces | [Fresh variadic arguments](argumentpack.go) at `d915dd8b` preserve concrete types, evaluation order and per-iteration bindings across packages. [Named results](recordloan_test.go) in private forwarding frames at `b998a94f` preserve zero initialization and simultaneous return. [Aliases of published records](stablealias.go) at `c89b5a2d` retain their origin after dispatch. [Private constructor results](CHECKING.md#private-interface-constructors-and-read-windows) at `816815b0` can cross a synchronous call boundary with verified argument evaluation. [Local synchronized receivers](synclocal_test.go) at `d71ceb8a` support stored interfaces and forwarding to verified callees. [Stored writer receivers](builder_test.go) at `684ac726`, [Ordered receiver tuples and optional methods](interfacetemplate_test.go) at `faa4a6de`, [static method and assignment tests](reflection.go) at `0644be2c`, [optional method selection](CHECKING.md#projecting-stored-receivers-and-optional-methods) at `fc6f558a`, [rebinding stored receivers](CHECKING.md#switching-a-stored-receiver) at `7a969e35`, [local type tests and channel replies](CHECKING.md#passing-values-through-interfaces-and-channels), [guarded construction and reuse](constructor_test.go), [constructors and caller buffers](recordinput_test.go), [dispatch through stored fields](recorddispatch_test.go), [type tests on proven arguments](CHECKING.md#type-tests-on-interface-arguments), [stored receiver paths across packages and parallel declarations](interfacerecord_test.go), [guarded socket address results](RUNTIME.md#returning-socket-addresses), [stored receivers](CHECKING.md#stored-receivers-and-copies) and [dispatch](CHECKING.md#passing-an-interface) over a bounded set of concrete types | Track dynamic payloads and ownership effects across open sets of implementations. |
| Closures | [Scalar publication](workerliteral.go) at `ed135a9c` checks the last write before launch. [Shared guarded actions](CHECKING.md#lazy-initialization-and-worker-results) at `08a5c833`, [direct result tuples](callback.go) at `ce246685`, [exclusive task updates](taskcapture.go), [local captures](CHECKING.md#stored-functions-and-closures) and selected returned environments | Track escaping environments containing mutable owners. |
| Generics | [Shared layout queries](reflection_test.go) at `0644be2c`, [bounded recursive ordering](../../../../slices/ownership.go), [checked scalar comparisons](scalarpredicate.go), [pointer and slice projections from generic records](linkpath_test.go), [input-sized record fields](recordtree.go), [concrete local slots in generic functions](stackcells_test.go), checked scalar instantiations, [borrowed inputs alongside fresh fields](recordrole_test.go), [independent slice results](genericresult_linux_amd64_test.go), [record constructors](recordtree_linux_amd64_test.go) and [generic list construction](chainfactory.go) | Derive and validate ownership for arbitrary instantiations across packages. |
| Strings | [Immutable byte tests](CHECKING.md#checking-scans-across-branches) at `90fc18c4`, [ordered temporary results](stringresult_test.go) at `41539ff0`, [guarded positions](searchwindow.go) at `ce246685`, [length checks across calls](CHECKING.md#checking-string-lengths-across-calls) at `0433ed0d` cover guarded dynamic encoders. [Buffered parsers](textupdate_linux_amd64_test.go) at `21a2beb5` can receive both borrowed and fresh text across separate calls. [Mixed result projections and cursor changes](texttuple_test.go) at `ef34cd2d`. [Private replacements and views across writes](CHECKING.md#replacing-a-string-while-an-earlier-view-is-live), [snapshots, concatenation, slicing](CHECKING.md#strings-and-package-startup), builders and [owned text with status values](texttuple.go) | Support general sharing and escaping views of dynamic storage. |
| Globals | [Initialized handles](CHECKING.md#requiring-an-initialized-handle) at `c89b5a2d` preserve immutable identity through private frames. [Immutable map lookup](constantmap.go) at `920d47f7`, [Table initialization order](frozen_test.go) at `faa4a6de`, [private descriptor aliases](reflectionglobal.go) at `0644be2c`, [static record borrows](CHECKING.md#borrowing-a-static-record) at `feba8628`, [private atomic.Value snapshots](CHECKING.md#atomic-snapshots), [replaceable immutable records](CHECKING.md#immutable-versions), [private cells with local subobject aliases](CHECKING.md#private-package-storage), [publication across imports](CHECKING.md#publishing-package-values-to-workers), [read-only record tables and guarded lookups](CHECKING.md#read-only-tables-of-records), [locked record updates](mutex.go) and [atomic republication and conditional exchange](CHECKING.md#atomic-publication) | Prove lifetimes across shared pointer replacement, dynamic initialization and publication. |
| Recursion | [Direct, mutual and instantiated calls](recursion.go) with [successive decreasing measures](recursiongraph.go), [reusable frames](tail.go), [bounded stack reservations](RUNTIME.md#bounding-recursive-stack-reservations) and [bounded lazy page release during descriptor waits](shrink_linux_amd64_test.go) | Prove descent through mutable parameters, correlated bounds and indirect calls. Validate each additional target and frame layout. |
| Standard library | [Streaming JSON reporting](testdata/jsonreport/main.go) at `7c9b6366` covers standard diagnostics and status. [Standard streams](RUNTIME.md#standard-streams) at `c89b5a2d` support Read, Write, WriteString, Name and Fd. [Limited readers](../../../../io/ownership.go) at `816815b0` support direct repeated reads and private consumers such as `io.ReadAll`. [Buffered reads and JSON writes](testdata/netpoll/receipts.go) borrow a single worker-owned descriptor at `d71ceb8a`. [Independent FD lifetimes](CHECKING.md#borrowing-a-receiver-in-a-reusable-frame) in concurrent handlers at `3cdc377b`. [Read, write, deadline and close](../../../../internal/poll/ownership_linux_amd64.go) on entry-bound descriptors at `61949c21`. [Checked sync.Map operations](syncmap.go) at `38a7a20e` cover a shared request registry. [WithValue](contextvalue.go) at `ed135a9c` supports static keys and checked copyable data. [Request deadlines](contextframe_linux_amd64_test.go) at `c04e5d87` work through imported helpers. [Private context trees](contextlocal.go) at `d96bf735` support loop and worker scopes. [Duration parsing](../../../../time/ownership_duration.go) at `920d47f7` supports success and error presence. [Repeated JSON encoding](marshal_linux_amd64_test.go) at `684ac726` reuses a caller-owned buffer. [Transitive initialization checks](reflection_test.go) at `faa4a6de` preserve type-only imports through `sort`, [static reflection and ABI queries](CHECKING.md#static-type-descriptors) at `0644be2c`, [OnceFunc and named Once actions](once_test.go) at `08a5c833`, [read-only processor features](cpu_linux_amd64_test.go) at `1738d412`, [Assembly verification](assembly_linux_amd64_test.go) at `1e06d70e`, [Layout, overlap and clock contracts](address_test.go) at `cd02b422`, [Socket controls and datagrams](datagram_linux_amd64_test.go) at `0860c598`, [Path cleaning](cursorzone_test.go) at `90fc18c4`, [standard list traversal](graphplace_test.go) at `80aa4ab6`, [method selection](COMPATIBILITY.md#method-selection-across-packages) at `ea30c509`, [static reflection](COMPATIBILITY.md#static-reflection) at `7d717ff8`, [Network endpoints](COMPATIBILITY.md#network-endpoints) at `ce246685`, [portable math](COMPATIBILITY.md#floating-point-data-on-the-wire) at `1dd60711`, [Path components](COMPATIBILITY.md#path-components-and-byte-searches) at `d284a561`, [Linux resource queries](RUNTIME.md#process-and-resource-queries) at `8d139234`, [Checked JSON values and tagged records](COMPATIBILITY.md#encoding-json-values), [Complete records with ReadBytes and ReadString](rowcount_linux_amd64_test.go), [Static operations in the complete sort source set](COMPATIBILITY.md#imports-used-only-for-type-checking), [Selected APIs](COMPATIBILITY.md#dependency-compatibility) for text, I/O, synchronization and time, including [clock reads and deadlines](clock_linux_amd64_test.go), [private timer reset, stop and selection](timer_linux_amd64_test.go) and a [streaming CSV counter](testdata/csvstat/main.go) | Cover network services, shared timers, callbacks, timestamp delivery, cancellation and their runtime dependencies. |
| Third-party packages | [xxHash and JSON encoding](testdata/compat/logdigest/main.go) at `fb9add75`, [Indirect receiver methods](exposure_test.go), Checked source packages, imported borrow summaries and [selection across unused dependency trees and generic call graphs](typeonly_test.go) | Support the dependencies of `uuid.MustParse` and test representative applications end to end. |
| Platforms | Linux/amd64 at GOAMD64 levels v1 through v4 | Validate startup, stacks, calling conventions and system operations on each new target. |
| Safety | Independent checks on lowered code, [allocation traces](MEASUREMENTS.md#tracking-individual-allocations) and fuzzers | Complete a safety argument across compiler and runtime, independent review and sustained stress testing. |
| Performance | [Ordinary compiler comparisons, latency, CPU and memory measurements](MEASUREMENTS.md), [concurrent TCP echo](MEASUREMENTS.md#idle-processor-handoff) | Resolve regressions in ordinary builds and checked workloads, including tail latency. |

## Evidence by release gate

The sections below collect measurements and checks from multiple revisions. Each result applies to the program, target and compiler profile tested. Use the [completion matrix](#completion-matrix) to identify the remaining release requirements.

### Ownership and lifetime evidence

The [guarded loan checks](flowguard_test.go) cover mutually exclusive pointer and slice selections, field updates, replacement of the other owner, branch-specific extents and a cross-package histogram. [Mapping traces](joinloan_linux_amd64_test.go) check release during panic and worker cancellation. An [independent interpreter](flowguard_internal_test.go) enumerates all valuations of three stable conditions on generated graphs with up to 48 instructions. Each of the two compiler walks must reject every invalid trace. This evidence covers the finite model. General mutation, escaped aliases and correlations across loop-local definitions remain open.

[Method exits](recordaccess_test.go) preserve receiver updates and private named results through nested conditions, bare returns, calls forwarded through another package and discarded results. [Count proofs](countwindow_linux_amd64_test.go) follow copies of a count and its status independently. A guard applied after copying the count may refer to the original or the copy. The [state model](countstatus_internal_test.go) checks negative counts independently by enumerating read outcomes and loop states. These proofs require tracked local values and checked method bodies. Arbitrary aliases and open dispatch remain unresolved.

[Signed difference bounds](orderflow.go) relate local integers and the current lengths of individual headers. Joins retain the weakest relation established on every incoming edge. A tuple reads the old state for all its components. A unit step needs a proof against overflow, and dividing a positive length by a constant greater than one gives a strictly smaller cut. Omitted relations retain the ordinary check. The solver limits its matrix to 32 tracked names and limits the total distance table budget per function.

A full slice can lend a mutable interval that extends past its visible high index. [Disjointness](slicepartition.go) uses the maximum endpoint against the next interval's start at the call. A separate proof against length permits forwarding a window of a growing slice to an element-only borrower. Taking the capacity of an unclipped prefix still exposes spare storage. See the [negative cases](capacitywindow_test.go).

[Recursive calls](recursion.go) carry lower bounds through successive tests and joins. A checked [tail jump](tail.go) can forward borrowed headers without retaining the old activation. The [control-flow graph](flow.go) tracks generations, loans and transfers. [Multidimensional projections](indexname.go) retain row and element boundaries across dynamic indices for both loans and guarded storage.

[Nested strides](pattern.go) preserve the relative positions of fields, rows and columns through independent lifetime and lock checks. A [padded matrix model](arrayloan_internal_test.go) checks containment against directly enumerated addresses. [Slice layout selection](packetroute.go) keeps a descriptor when the same storage generation is still live on a continuation of a conditional send.

A [fresh range binding](packet_test.go) ends that generation, while a retry within the same iteration preserves it. A [lifetime trace](ledger_linux_amd64_test.go) checks that an allocation spanning a joined worker group and a second allocation after the drain both retire on continue, break and return. The [frame verifier](frameview.go) checks backing storage independently.

The [fixed frame check](fixedslice.go) admits copied pointer-free aggregates alongside static errors. The [index proof](indexflow.go) follows separate guards through local copies, including reads after publication. Independent cursor lengths, aggregate types and exits still need a common proof. The [path analysis](indexpaths.go) proves an array fill controlled by a separate decreasing byte counter and its reverse traversal.

[Tests](indexflow_test.go) cover every input byte and reject a one-slot shortfall. Correlations can be lost when the analysis widens a busy join.

### Package boundary evidence

The [driver](../../../go/internal/load/ownershipbody.go) and [typed selection](../noder/ownershipselect.go) distinguish package references, concrete methods and possible dynamic calls. [Integration tests](typeonly_test.go) switch from a generic package call to a same-named method with an unsafe dependency, including shadowing, initialization and cache reuse. [Interface selection tests](dependencybody_test.go) distinguish Go type identity from a shared method name, including aliases, named types and variadic calls. A comparison with `go/types` on 273 Linux/amd64 packages identified 34,862 of 34,981 package selectors without misclassifying a receiver selection. The other 119 stayed conservative. The [archive contract](../../../go/internal/load/ownershipimports_test.go) keeps compiler-supplied operations available when the last explicit caller disappears. Both checked profiles retained 18 of the 26 application probes. General interface dispatch, reflection, networking through `net` and the remaining dependency closures are still open.

[Tuple projections](linkpath_test.go) preserve a separate argument and field path per result. A generated three-package comparison checked every directed graph with three nodes and one outgoing edge per node, with all six argument orders. All 162 observations matched the independent model on stock Go, ordinary Go and both checked profiles. The ordinary and stock executables were byte-identical. An unused record input, unaccounted statement or unresolved dictionary cannot establish a projection.

The [record transfer verifier](recordcheck.go) binds every record parameter to caller storage. Imported calls can forward those parameters across two package boundaries in a different order. The [alias test](recordaccess_test.go) compares all 27 bindings of three arguments to three locations with ordinary Go assignments, including repeated destinations and distinct error identities. Reassigning a pointer, retaining an address or using an invalidated error guard fails the checks. This proof covers private records. It does not grant exclusive access to a shared object or authorize an indirect call.

[Declaration selection](../../../go/internal/load/ownershipbody.go) tracks free signatures separately from bodies. The [graph model](../../../go/internal/load/ownershipbody_test.go) checks reachability through both sets of edges, including requests for generic instantiation. The [compiler tests](typeonly_test.go) retain method signatures, package initialization and otherwise unused declarations needed by an importer. The 26 application probes kept the same outputs and rejections as the composed view checkpoint. Removing dead signature dependencies does not authorize live references to unchecked storage.

[Projection composition](linkpath.go) follows a chain of returned aliases in reverse through the declarations that introduced them. The compiler resolves callees before callers using Go’s existing call graph. Each caller rebuilds the selectors in its own types. A missing edge, recursive dependency or unaccounted statement leaves the path unproved. An expansion budget bounds duplication through repeated calls. [Integration tests](linkpath_test.go) distinguish a statically resolved callback from a changing target with a possible write.

A caller can supply a receiver from a sibling package to a forwarding helper. When only a type test in the final package names its method, [dependency selection](../../../go/internal/load/ownershiptemplate.go) retains the candidate body. The [integration test](interfaceswitch_test.go) changes the body while keeping its signature. The importer must use the new summary or reject the program.

Nine generated programs exercise 450 type switch evaluations across AMD64 levels v1 to v4. The source order, presence of a default, named type and method matches, typed nil and initialization count determine the expected output independently of the compiler. Stock, ordinary and both ownership profiles matched that calculation. Ordinary binaries matched stock byte for byte with trimmed paths and an empty build ID.

[Record transfers](recordaccess.go) follow the same binding through receiver and ordinary parameter positions. A three-package differential workload checked 36 combinations of argument orders against a separate model of 612 updates, clears and queries. Both ownership profiles and ordinary Go matched the model and stock Go. A TCP service passed its progress record in different positions to the read and write helpers. Its traced runs used both direct and shared waits and balanced all descriptor closes, mappings and thread exits. This does not cover dynamic dispatch through a receiver's stored interface, competing aliases or cross-goroutine mutation of error fields.

[Launch templates](launchtemplate.go) retain obligations across imports without authorizing an unchecked call. A three-package test checks private workers and scalar helpers reached through another package. The [archive test](launcher_test.go) inspects machine symbols and rejects using the launcher as a worker. The [transfer test](channelcall_linux_amd64_test.go) sends two clipped views, receives in reverse order and accounts for both original allocations. The compiler still needs a closed entry graph, stable channel identities and local scalar continuations. General conditional and recursive launches remain open.

[Receiver selection](interfacerecord.go) follows local definitions, nested literals and constant array indices before specializing a dependency. These hints cannot authorize a borrow. The later field and interface passes still check the actual transfers and conflicting stores. Dynamic constructors, general alias sets and open receiver dispatch need additional proofs.

Object version 186 records the argument that bounds a method's returned count. The receiver is outside this numbering. The caller must prove that the header still applies and that a signed count is nonnegative. [Transfer tests](transfer_linux_amd64_test.go) cover the second of two buffers and a stored reader forwarded through a package. The [directory oracle](methodsummary_test.go) checks encoding, argument selection, signature and status combinations independently. The [receiver oracle](interfaceparam_internal_test.go) compares directional assignment propagation against graph reachability. These checks cover finite receiver sets. They do not establish general interface ownership or dynamic dispatch.

The [method directory](methodsummary.go) requests the typed body for a pointer or slice projection. The [consumer](linkpath.go) checks the source path against the actual fields and array indices. No callable borrow is inferred from the signature. The [directory test](methodsummary_test.go) rejects incomplete, malformed and substituted callable entries. A computed index, a method value or a competing side effect still requires additional analysis.

[Record dimensions](recordrole_test.go) follow saved arguments through concrete and generic calls. [Mixed constructors](recordrole_test.go) preserve caller inputs beside fresh allocations through generic and concrete calls. A changed field mapping invalidates stale callers. The [count proof](readcount.go) follows each promoted slice header through assignments and joins.

A [recursive generic function](guardedrecursion_test.go) borrows a slice on both main and worker stacks, with a shared shape instantiated by two packages. [Type-only imports](COMPATIBILITY.md#imports-used-only-for-type-checking) can leave the executable graph after typed reference and transitive initialization checks. The [driver](../../../go/internal/load/ownershipbody.go) follows generic function bodies from actual uses and signature requests, including references discovered through other packages.

[Imported summaries](summary.go) and [fresh results](resultlength.go) distinguish length and capacity by result position. [Function and method summaries](computeinput.go) preserve a scheduling input through parameter reordering. [Mixed receivers](mixedrecord_test.go) carry string and array loans through constructors and replacements in an intermediate package.

### Unwind evidence

At `9f101f97` the [stale archive test](panicflow_test.go) changed the
set of escaping panic types without changing the source signature or
failure bit. The linker rejected the old caller. Recompiling rejected
the assertion that now needed more information. The [mapping trace](unwind_linux_amd64_test.go)
recorded the handler's write between acquisition and the single release
in optimized, no-inline and debug builds. The summary reader passed
50,000 fuzz executions. Arbitrary payload lifetimes, recursive
replacement of a pending panic and rethrow remain open.

[Calls interleaved with receives](receiveexpr_test.go) preserve order through suspension and failure. [Repeated counter resets](recursion_linux_amd64_test.go) preserve outstanding borrows and cleanup through recursive unwinding. [Failure edges](unwind.go) cover selected faults and defers. [Version ranges](CHECKING.md#invariants-across-versions) can rule out unreachable arms without skipping loads or exchanges.

[Direct error comparisons](errorcall_linux_amd64_test.go) retain the call at its evaluation point and unwind before reading the tag. The allocation ledger checks skipped, normal and recovered calls. A reachable panic in a worker still requires a checked recovery path.

### Graph evidence

[Local bindings](sharedbinding.go) and [record paths](sharedrecord.go) share a [per-launch drain check](borroworder.go). The [independent model](sharedrecord_internal_test.go) enumerates 4,096 six-step histories across two reusable groups and checks every prefix against the first matching wait. The [integration tests](sharedbinding_test.go) preserve old pointer and slice aliases, including a borrowed view through two packages. They reject a missing join, an outstanding second group, an overlapping unguarded access and a reslice past its original capacity. A generated comparison on Linux/amd64 exercised 16 successive worker phases per input with four processor settings. All four seeds matched an independent array model in stock Go, ordinary Go and both ownership profiles. The same compiler proofs passed on emulated Linux/arm64.

The [binding audit](sharedrecord_internal_test.go) compares the component walk with independent propagation over all 16,384 combinations of four-name store graphs, captures and exclusions. It runs in the host and ARM64 proof suites. A separate Linux AMD64 experiment moved a four-way rotation past each subset of four joins. Both ownership profiles rejected all 15 incomplete orders and ran the complete one. A [queue trace](sharedstore_linux_amd64_test.go) checks that both owned results survive the parallel exchange of two input windows and two pointers and retire exactly once after receipt. A generated model checked the backing elements, saved aliases and capacities across eight successive six-way assignments per seed on one, two, four and eight processors. The [cross-package tests](sharedbinding_test.go) follow two generic calls to the source of a saved view. They also cover a worker that first reaches the record after a later swap, rejecting unguarded reads and writes through the original record before the join. These checks cover unconditional local assignments. They do not establish a general join rule for conditional stores.

A loopback TCP service swapped its processing and spare buffers after receipt, then checked a saved alias during aggregation. Both ownership profiles passed 30 combined client and processor configurations. Each traced run closed the listener and 1,024 accepted sockets and released all 14 mapped regions. These traces account for kernel resources on the observed paths. The separate queue ledger accounts for individual result lifetimes. Standard library networking and cancellation during active transfers remain open.

[Private graphs](sharedrecord.go) can retain distinct names for the same node across direct link stores and literal construction. The [allocation traces](aggregate_linux_amd64_test.go) check exactly one release per page for two linked nodes forming a cycle on return and panic. A failure during construction of the second node releases only the first page. These examples have finite, statically resolved paths. The [conditional worker tests](linkpath_test.go) reject early reads and replacement of either possible backing store or the link itself before the join.

[Guarded scans](mutex_test.go) run inside a parent publication interval or a worker. They reuse the shared index proof across nested loops. The scheduler may omit optional polls only within the iteration budget. The final lock audit rejects any cancellation edge before unlock. The [TCP workload](testdata/tcpbench/queued.go) checks the sum observed by a guarded scan against completed work reported independently through the queue. General blocking operations inside critical sections still require a suspension and unwind protocol.

[Saved slice headers](CHECKING.md#borrowing-paths-in-a-shared-record-graph) can depend on a loop key or on a bounded expression whose inputs change later. The compiler shares the endpoint proof with element borrows and carries immutable scalar snapshots across worker frames. The [loop schedule](taskcycle.go) retains rewritten declarations between joins and independently checks synchronization events. [Tests](cellwindow_test.go) cover cyclic records, imported accessors, nested workers, overlapping views, capacity restrictions, overflow, lock removal and escaping aliases. General dynamic allocation sizes, changing a published header and bounds that require arbitrary relational proofs remain open.

[Element selections](cellwindow_test.go) combine the bounds at the borrow, the saved index, the actual backing store and the synchronization interval. The tests cover a shifted byte-sized index, a captured pointer whose index changes, nested worker projections, conditional links and two launch sites with a variable count over repeated joins. Negative cases include a late guard, an invalid alternative, a change to the range key, conflicting locks and access before the drain.

In 20 generated programs, the parent or a worker borrowed from one of two cyclic records. Window offsets, capacity, worker counts and the selected route varied. Stock Go, ordinary builds and both ownership profiles matched the element totals computed independently. Both checked profiles rejected each out-of-bounds and premature-access variant. The [selector fuzzer](sharedowner_internal_test.go) checks array and shifted slice borrows against the same pair of possible incoming indices and a subsequent reassignment.

A two-phase TCP workload selected counter addresses through an imported accessor and a conditional swap in a generic routing table. The two checked profiles passed 30 combinations of profile, client count and processor limit. Each traced run accepted 1,024 connections, closed 1,025 descriptors and released all 14 mappings. This exercises the Linux syscall path. The separate `net` application still fails admission.

With composed slice projections, 16 generated two-node cycles varied the number of workers, the path length and the visible length and spare capacity of the backing array. The parent kept two aliases, joined all workers and replaced the field before reading the old storage. All four profiles matched an independent element model. Both checked profiles rejected all 32 controls that changed a traversed link or wrote through the other alias before the join.

[Separate loans](sharedrecord.go) protect the first field after a dereference and each inline step below it. On a generated grid of four slots, 24 programs with disjoint updates matched the independent totals in stock, ordinary and both checked profiles. Both checked profiles rejected all 32 conflicting variants, including replacements after a sibling write. A [two-group test](sharedrecord_test.go) changes only the destination after one join. Only the joined slot becomes writable.

The TCP service started readers before swapping the adjacent output links in the same generic routing table. Both checked profiles passed 30 combined stress configurations. Each trace accepted 1,024 connections, closed 1,025 descriptors and released 14 mappings. Stock Go's race detector completed the same workload without a report. That result checks the exercised source interleavings. It cannot certify the generated ownership executable. The compiler loan model also passed a 35-second coverage-guided fuzz run. The portable analysis cases matched on Linux amd64 and emulated arm64.

[Conditional stores](sharedtarget.go) now share the address calculation for straight-line moves and writes through inline structs and arrays. The [branch oracle](sharedrecord_internal_test.go) checks every combination of three decisions against concrete tuple assignment on four separate links and two initially shared rows. It also checks the original row after each input. A TCP service conditionally exchanged links in an imported generic table while retaining a snapshot. Stock and both checked profiles agreed on the decoded totals. Both checked profiles completed 30 combined stress cases. Each traced run accepted 1,024 connections, closed 1,025 descriptors and released six mappings. The 26 application probes still have eight dependency barriers. ARM64 analysis passed under emulation. General graph traversal and concurrent rewiring remain open.

[Selected targets](sharedtarget.go) factor link updates by address. A [24-way rotation](sharedrecord_test.go) rewires links from an imported type before a locked worker rotates the scalar contents. The [indirect store model](sharedrecord_internal_test.go) checks the whole graph after every tuple. A separate concrete model varied two permutations, repeated targets and independent selections on cycles of four to 24 nodes. Stock, ordinary and both checked profiles matched all twelve programs. In the TCP service two selected paths track second-phase completions and the cumulative worker count. Both profiles matched the expected totals in 30 stress configurations with 1 to 24 clients. The traced runs each accepted 1,024 connections, closed 2,049 descriptors and released ten mappings.

[Independent path selection](sharedrecord_test.go) combines 40 branch decisions in a worker guard and a sum under one lock. The prior statement expansion exceeded its budget at 12 choices. The new lowering preserves the budget for dependent operations. The test checks rejection when a call between reads defeats factoring. A separate check uses an imported call and simultaneous stores through aliases. Unlocked reads and replacements before the join remain invalid.

[Conditional graph reads](sharedrecord_test.go) preserve loop back edges, short-circuit evaluation and mixed declarations. Every possible path contributes loans. The [guard model](mutex_internal_test.go) varies the lock protecting a second tuple operand and checks both read and write regions. The two-phase TCP service took paired snapshots through imported methods inside worker critical sections. The 30 stress configurations preserved worker totals. Both traced profiles closed 2,049 descriptors and released ten mappings.

[Indirect stores](sharedchoice.go) reuse the decision that selected each receiver, even inside a branch before its condition has been lowered. [Execution and rejection tests](sharedrecord_test.go) cover nested cyclic swaps, aliasing destinations, missing links and a possible write to an outstanding loan. The [portable oracle](sharedrecord_internal_test.go) checks every intermediate edge against ordinary Go assignments. A TCP workload redirected both selected receiver links between worker groups and checked the counters against 128 independently owned reports. Both profiles matched ordinary Go across 30 combined stress runs. Each trace accounted for 2,049 descriptors and ten mappings. Unbounded heap traversal remains open.

[Nested graph updates](sharedchoice.go) preserve writes visible to each test, including changes through aliases. [Branch tests](sharedrecord_test.go) check skipped effects and conflicting loans. A [tuple model](sharedrecord_internal_test.go) compares every combination of three decisions with direct Go assignments. Twelve generated workloads added conditions over previously chosen links to four phases of cyclic graph mutation. All four profiles matched the independent totals. Both ownership profiles rejected each premature update. A queued TCP service selected the second group's counters through nested conditions and verified them against worker reports across 30 stress runs. Each traced profile released all ten mappings and closed 2,049 descriptors.

The [loan model](sharedrecord_internal_test.go) walks both possible graphs independently and checks the union of protected links. Twelve generated workloads with six nodes, four phases, conditional rewrites and paths through imported methods matched the model in stock, ordinary and both checked profiles. Both checked profiles rejected all twelve premature rewrites. A two-phase TCP service selected read and write counters together after the first phase. Optimized and debug profiles each completed 15 stress runs, with 1,024 accepts, 1,025 closes and ten balanced mappings per traced run.

At `48f7a1cd` a separate model tracked six nodes over four rewrites per workload. Reads followed paths of up to ten links through direct fields and imported functions and methods. All four builds matched the model on twelve generated workloads. Both checked profiles rejected all twelve variants that replaced borrowed links before joining. These finite graphs do not exercise arbitrary dynamic traversal.

[Parallel assignments](sharedstore.go) preserve pointer identity through swaps, whole-object writes and inline copies. A two-phase TCP service redirected both links between groups of workers while a queue retained the first group’s reports. Both profiles passed 30 combined stress runs. Each traced profile closed 1,025 descriptors and released ten mappings. A cyclic record workload with independently sized worker loops, nested launches and replacement after the join matched a sequential reference across all 256 input bytes on stock, ordinary, optimized and debug builds.

[Path loans](CHECKING.md#borrowing-paths-in-a-shared-record-graph) protect shared record links through the last required join, including aliased and cyclic paths. Main can replace links, records and pointees in straight-line code. [Conditional link assignments](sharedchoice.go) preserve aliases, tuple order and earlier choices across joins. Workers can combine decisions in one operation. Each distinct leaf must pass the guard checks. Concurrent link mutation, conditional allocations, updates through ambiguous receivers, dynamic walks and observable node identity remain open. [Guarded cells](sharedcapture.go) require a stable owner, a common lock for overlapping accesses and a proved join.

The loopback TCP exercise combined separate decisions for the read and write counters with readiness probes, blocking waits and sorted worker reports. Across 30 runs with one to 24 clients and five processor settings, the guarded counters agreed with the independently owned reports. [Immutable inputs](sharedcapture_test.go) can travel through a parent to a child without copying an address. Tests reject conflicting stores by the parent, a sibling or a descendant.

A [worker truncation test](drainloop_test.go) still expected rejection after the compiler learned that `s[:len(s)]` is in bounds. It now requires a scheduler poll in both build profiles. The expression proves no decrease in length. A separate [cancellation test](progress_linux_amd64_test.go) accounts for 65 distinct heap arrays of 65,544 bytes each as the workers yield on one processor and main exits.

[Pointer copies and field paths](sharedowner.go) preserve one owner. [Workers and their descendants](CHECKING.md#extending-a-shared-path-in-a-worker) can each extend that path while passing saved scalar selectors to descendants. [Scoped reborrows](cellindex_test.go) retain the index evaluated on each iteration. The [same selection proof](CHECKING.md#following-a-mutable-subscript) carries strides through conditional updates, tuple assignments and nested worker captures.

A direct enumeration of alternating elements matched all 256 inputs for a nested worker tree in four profiles. A separate model compared 8,192 pairs of fields in each of four builds across 256 inputs, including colliding selections and independent guards. [Runtime array selections](cellindex.go) retain the original coordinates through reborrows, changes to the input and nested worker launches.

[Disjoint fields](CHECKING.md#protecting-disjoint-fields) can use independent locks across imported functions and worker trees. An independent byte model checks interval and strided accesses. [Row projection tests](arrayloan_internal_test.go) check that nested accesses include every selected byte and exclude gaps between rows, including [separately guarded fields](guardregion_test.go).

A loopback service with separate guards on imported counters and a selected local record passed 9,216 connections per profile on Linux/amd64 using one, four and eight logical processors. This exercises socket descriptors, without establishing general network library support. The compiler checks the full stack budget for large guarded records and sequence storage separately from the argument size limit.

A [shared histogram](testdata/bench/guardindex/main.go) exercises indexed record updates under a common lock. [Cross-package copies](testdata/bench/guardcopy/main.go) preserve one version of a pointer-free record through concurrent replacement. A [repeated join](sharedcapture_test.go) restores the parent’s exclusive access to multiple guarded values after each complete worker tree.

A Linux/amd64 loopback test compared per-connection results and cumulative byte counts after each of 256 generations in both ownership profiles, ordinary Go and stock Go. The [thread test](mutex_linux_amd64_test.go) checks for actual parallel dispatch. [Bounded shared sequences](CHECKING.md#publishing-sequences-from-workers) preserve lock order for linked lists and slices across [registered worker trees](sharedsequence_test.go).

The [write audit](sequenceaudit.go) checks the maximum publication count at branch joins. A partial sequence needs an immutable length acquired after the join. [Readers](sharedsequence_test.go) use the actual length for lists, ranges and guarded indices. All 256 combinations of empty and nonempty streams matched stock Go in a local eight-connection service. Payloads still require a fixed storage bound.

The [immutable version proof](CHECKING.md#immutable-versions) covers concurrent readers of previous pointer-free values across whole-object replacement. A [private package](testdata/bench/versions/store/store.go) supplies versioned records to parallel workers. The parent can access a shared capture during the publication interval under its inferred mutex. A three-package TCP workload retained earlier configuration values across blocking I/O.

[Atomic publication](CHECKING.md#atomic-publication) applies the same snapshot proof to direct Load, Store and Swap on initialized cells. [Parallel exchange](testdata/bench/publication/main.go) checks correlated fields on generic records. Private copies survived blocking TCP calls across 9,216 loopback connections in each profile. [Field ranges](versionrange.go) follow directed assignment edges and the history visible at each top-level statement.

Worker reads cover all writes, including those made after launch. A [snapshot](publication.go) can be republished across atomic cells, including through nested workers. A loopback client retained, exchanged and restored policies across 7,674 TCP connections per profile on three processor budgets. [Identity propagation](versionidentity.go) supports equality and CompareAndSwap across bounded immutable versions, including restored aliases and fresh objects in worker trees.

Unbounded graph growth, pointer-bearing versions, initial nil reads, identity beyond bounded allocation paths and arbitrary link replacement remain open.

### Scheduling evidence

The scheduler keeps a union of descriptor interests for the life of a packed prefix and then reuses that storage for results. [Packing measurements](MEASUREMENTS.md#packing-descriptor-interests) show lower costs for overlapping sets, with a regression for a single descriptor. The model and reuse tests cover clipped words, new event classes on old entries, mixed epoll and select registrations and rebuilding after dispatch.

The [poll mask model](../../../../runtime/ownership_readiness_linux_amd64_test.go) compares dispatch with a descriptor-by-descriptor scan. It covers terminal events, two callers with different widths and simultaneous event classes. A separate Linux comparison checks all 64 combinations of interests on the read and write ends of two disconnected pipes. A [trace test](poll_linux_amd64_test.go) verifies that 32 readers see EOF without issuing a blocking select. Reuse tests check that an old result cannot activate an empty word or a neighboring bit. The [scheduler](RUNTIME.md#file-descriptor-io) uses a fixed 520-byte result for all waiters. The linker checks the projection and matching calls in the handoff runtime.

[Worker storage](RUNTIME.md#file-descriptor-io) follows the reachable channel and descriptor operations. A 4,097-worker handoff with no channel selection or descriptor wait requested 5,592,064 bytes for its overflow worker blocks, down from 16,794,672 on `552e4726`. With one processor, peak requested mapping bytes fell from 19,022,920 to 7,820,312. Both traces returned every mapped range, including a stack reservation released in parts. These are virtual mapping requests. They do not establish a resident memory bound. Across 31 shuffled trials per configuration, paired 95% bootstrap intervals for wall and CPU time relative to the parent included zero at both one and four processors.

The [readiness workload](poll_linux_amd64_test.go) was extended in a separate experiment to 4,098 waiters. Epoll-only groups crossed 2,049 to 2,050 waiters. Mixed groups crossed 1,025 to 1,026. Masks alone stayed inline. Stock, optimized ownership and debug ownership agreed at one and four processors. The TCP service retained the previous results in all 30 checked processor and client configurations. Native target expansion and generally cancellable I/O remain open.

[Blocking I/O and readiness](poll_linux_amd64_test.go) now share [deadline selection](../../../../runtime/ownership_readiness_linux_amd64.go). A single blocking read waited for 64 concurrent 20 ms timeouts split between empty masks and one epoll instance. With one processor a trace used two helper threads versus 60 at `59d1fab0`. Median process CPU over 15 alternating local runs fell from 10.20 ms to 2.58 ms. This measures that workload only. A separate pipe wake during a blocked socket read completed in both profiles across 240 combinations of delay, repetition and processor count. The TCP service matched stock output across 1,024 connections in each traced profile. Both traces used four helpers, balanced six mappings and closed 1,025 descriptors. These results leave long idle CPU cost, wake latency under load, close and cancellation open.

[Mixed waits](poll_linux_amd64_test.go) combine epoll and descriptor masks on the same kernel objects. A separate [dense model](../../../../runtime/ownership_readiness_linux_amd64_test.go) checks order, event unions and wake decisions for overlapping sets. A local 64-worker workload with empty masks and 20 ms timeouts used 64 helper threads at `708f1292` and zero with shared polling. Median CPU time over 21 randomized rounds fell from 17.38 ms to 2.54 ms with one processor. The inline poll storage increases by 31 KiB. The result measures overlapping timeouts only. A TCP service using descriptor masks passed 30 combinations of client count, processor count and optimization, but its traced runs used direct calls. They establish application behavior without establishing a throughput benefit or general `net` support.

[Busy scheduler checks](poll_linux_amd64_test.go) keep the main goroutine runnable while 32 distinct descriptor waits alternate between timeouts and events. A [clock model](../../../../runtime/ownership_readiness_linux_amd64_test.go) checks retry thresholds, including a clock that never advances. The retry limits do not establish a bound on dispatch latency, which also depends on preemption.

A [trace with concurrent traffic](poll_linux_amd64_test.go) records one kernel poll entry for 257 waiters on the same descriptor. The index is independent of queue order and deadlines. The [runtime oracle](../../../../runtime/ownership_readiness_linux_amd64_test.go) compares indices, descriptor identity and event masks against a Go map, then repeats in reverse order in the same storage. It includes a 31-edge search. The [linker](../../../link/internal/ld/ownershipfile.go) checks that the index operation occurs between the first waiter lookup and the kernel call. The [allocation ledger](ledger_linux_amd64_test.go) measured a peak of 400,296 bytes across four worker phases, up from 397,208.

A [mixed descriptor test](poll_linux_amd64_test.go) registers 160 waiters on two epoll instances, wakes one group, adds 80 waiters to a third instance, then wakes the new and surviving groups in reverse order. This exercises changes in storage, duplicate interests, retained order and regrouping. The scheduler passes only distinct descriptors to Linux. Kernel scans of large distinct sets and helper contention remain performance concerns.

At `7f71b50c`, the [final loop check](orderprogress.go) rejects a direction for a counter if any write on a returning path can reverse it. Every path to a backedge must strictly advance a surviving counter. Each nested loop and each recursive call still needs a separate proof. Scheduled cancellation points stay in place.

A variant of the [queued TCP service](testdata/tcpbench/queued.go) sorted the integer counts from 128 independently owned worker reports after draining the channel. It used a two-phase cyclic graph and accumulated integer loads in a growing slice. Each checked profile completed 15 runs across five processor settings and three client counts. Each traced run closed all 1,025 descriptors and unmapped all ten mappings. At `7f71b50c` the recursive main stack reserved 1,025 MiB of address space and made 16 KiB writable.

With object version 185 the same workload reserved 2 MiB including the permanent guard and still made 16 KiB writable. Both checked profiles again completed all 15 runs apiece, with matching descriptor and mapping balances in the traces. This reduces virtual address space. Resident memory and latency need separate measurements. The [stack tests](recursivebudget_linux_amd64_test.go) check a 65,536-frame descent with an inner reset, mutually recursive calls, mixed known and unknown depths, independent worker budgets and invalid object records. General integer countdowns can still require the full reservation.

At `48f7a1cd` the [mixed workload](workerfile_linux_amd64_test.go) alternated eight computations with eight blocking reads. Sharing idle mapped threads reduced helper starts from twelve to nine in the traced comparison. A [runtime check](../../../../runtime/ownership_schedule_linux_amd64_test.go) covers pending results, unused slots and both kinds of dispatch. [Linker checks](runqueue_linux_amd64_test.go) rejected either missing acquisition site. Blocking calls still need separate threads for simultaneous progress. Readiness polling and general cancellation remain open.

A loopback TCP workload changed the split of four workers between two ranges over 32 rounds. Both checked profiles completed the client and processor stress grid. Each traced execution released six mappings, closed 1,025 descriptors and joined four helpers. A [grouped TCP service](MEASUREMENTS.md#repeated-worker-groups) runs 32 successive groups of four workers.

Raw, recursive and frame modes matched stock in ordinary, optimized and debug builds. A TCP service with two launch sites per iteration shared a record across four workers. Both ownership profiles echoed 12,092,160 bytes and closed all sockets and mappings in traced runs. The [handoff runtime](RUNTIME.md#native-scheduler-investigation) has guarded worker stacks, a single queue owner, [demand-driven parallel computation](parallel_linux_amd64_test.go), [select deadlines](RUNTIME.md#sleep-and-cancellation) and blocking calls on separate threads.

[Processor recall](RUNTIME.md#borrowing-the-idle-p) preserves progress on timed waits while workers run consecutive descriptor calls. [Loop scheduling](compute.go) distinguishes exit paths from backedges and can [request helpers](computeinput_linux_amd64_test.go) based on data received at run time. The [recursive dispatch tests](computeinput_linux_amd64_test.go) check that the scheduler can use the leading measure across generic calls and packages, including cancellation before the call.

The [loop verifier](quantum.go) rechecks termination after scheduling instrumentation, including search callbacks and finite readers. [Finite compute loops](RUNTIME.md#scheduling-long-computations) can suspend across checked private calls, rejoin parallel dispatch and allow timers and descriptor completions to run. [TCP workers](workerfile_linux_amd64_test.go) configure and half-close inherited connections and publish results into a joined list.

A [socket pair](socket_linux_amd64_test.go) can transfer a buffer from a blocking reader through a channel. Blocking readiness waits and socket timeouts use [checked record layouts](fileio.go) and retain caller storage through suspension. The [descriptor pool](../../../../runtime/ownership_filewait_linux_amd64.go) borrows idle compute helpers and shrinks as workers retire.

[Shared readiness](poll_linux_amd64_test.go) delivered eight successive one-shot events to eight waiters on one processor without creating a helper thread. A second workload woke a worker and main from independent epoll instances across two timer deadlines. Returning from main with 65 blocked waiters terminated without resuming user code. The [scheduler](../../../../runtime/ownership_readiness_linux_amd64.go) shares timed and indefinite waits on a dense descriptor vector. A traced run woke 257 waiters sharing descriptor 4096 without starting a helper. Nine overlapping timeouts used no helpers in a one-processor trace. In the two-phase TCP service, the same worker used finite epoll timeouts and named method results across an import boundary. The stress matrix covered 30 combinations of build profile, clients and processors. Both traced profiles closed 2,049 descriptors and released all ten mappings. Mixed blocking calls and failed vector waits can still require dedicated threads. [Linker tests](runqueue_linux_amd64_test.go) remove or duplicate registration, waiting, requeueing and wakeup edges.

[Nonblocking calls](poll_linux_amd64_test.go) use the same completion boundary as immediate probes. In a workload with main and eight workers, traces on one and four processors recorded the expected calls to all seven nonblocking descriptor operations, with no helper threads. The same workload started five helpers with each processor setting at `d25d32da`. In 21 randomized rounds of the queued TCP service, the paired 95% intervals for CPU time, throughput and latency all included zero change relative to that revision. The [linker tests](../../../link/internal/ld/ownershipfile_test.go) compare this classification with upstream and verify the assembly for every operation. Socket creation and registration can finish on the current M. This does not multiplex blocking waits.

[Helper continuations](workerfile_linux_amd64_test.go) return a borrowed processor at every immediate probe and compete for a new loan before resuming. Recall and peer completions close admission. In 21 randomized paired rounds of the same 1,024-connection loopback workload, median CPU time fell 41% relative to `3bc6a95b` (95% bootstrap interval 38–43%) and 75% relative to stock (74–76%). System CPU fell 61% and 45% respectively. Relative to the previous checkpoint the intervals for throughput and p99 latency included zero. This comparison covers one Linux/amd64 workload. It does not establish performance on other transports or sustained service load.

[Immediate probes](poll_linux_amd64_test.go) issued 288 calls each to `epoll_wait` and `select` across main and eight workers. With one and four processors, optimized and debug runs used no helper threads for this workload. The same calls created five to eight helpers at `db8710a6`. In a separate loopback run, four workers each checked readiness before reading and waited indefinitely on a miss. Both profiles handled 1,024 connections, closed all 2,049 descriptors and released all ten mappings. The [transfer tests](socket_linux_amd64_test.go) check release of a 513-element event allocation after a one-element result with immediate, timed and indefinite waits. A blocking wait can still occupy a thread per worker.

Several workers can [resume concurrently](RUNTIME.md#borrowing-the-idle-p) after blocking calls within the startup processor budget. Queue access stays serialized. A timer recall or a pending completion stops further loans. [Mixed batches](workerfile_linux_amd64_test.go) skip outstanding calls and preserve dispatch order when Linux refuses another thread. A worker can [wait for many descriptors](../../../../runtime/ownership_epoll_linux_amd64.go) with epoll.

A 128-connection loopback workload checked five batch sizes in ordinary, stock and both ownership profiles. Each blocking wait still occupies a thread. Workers can bind and connect IPv4 and IPv6 sockets through a sealed interface. [File and pipe transfers](transfer_linux_amd64_test.go) retain separate writable offset loans through suspension. A Linux/amd64 loopback check compared Sendfile bytes and offsets with stock Go for seven lengths from zero to 4,194,560 bytes, including a slow reader.

The [checked listener](workerfile_linux_amd64_test.go) binds an ephemeral port and accepts a connection from a concurrent worker on IPv4 and IPv6. [Address results](socketresult.go) can cross package boundaries. [Guarded projections](socketguard.go) preserve one object per binding and family. Calls that can panic on an oversized address need a checked recovery path.

[Nested workers](childsnapshot.go) now carry variable numbers of scalar and immutable aggregate arguments. Extra words have a private lifetime ending at retirement or shutdown. A three-package loopback application connected eight workers, echoed selected payloads and joined a guarded list and slice. All 256 input subsets matched in optimized and debug ownership builds, ordinary Go and stock Go.

[Repeated joins](taskcycle.go) reuse captures and a completion channel across [worker trees](tasktree.go) whose root count can change on every input. The parent may skip whole generations or update guarded storage before publication. A separate loopback workload ran 256 joined generations per process at zero, one and two input-selected roots with `GOMAXPROCS` set to 1, 4 and 8 in all four builds.

[Allocation tracing](taskcycle_linux_amd64_test.go) checked the pools after an early loop exit. A further run changed the root count over a pipe before each batch. All four profiles verified 13,824 TCP connections each at three processor budgets. A [root join](RUNTIME.md#joining-a-tree-of-workers) accounts for conditional launches even after an intermediate parent exits.

[Cancellation](waiter_linux_amd64_test.go) covers a blocked descendant and a suspended root. A further 7,674 TCP connections per profile exercised changing root and child counts, including all 256 child subsets for two roots. A [loopback service](testdata/tcpbench/queued.go) retained 128 owned reports over 32 joins and compared them with the shared graph. Thirty stress runs covered both ownership profiles.

Each traced profile closed all 1,025 descriptors and released all six mappings.

### Channel evidence

At `ff90186a` the compiler [stages channel payloads](sendoperand.go)
before computing the cancellation graph. On Linux/amd64 the
[shutdown ledger](cancelslice_linux_amd64_test.go) saw one live allocation
in the suspended producer and, for select, an additional earlier operand
in the caller. Both checked profiles released them in reverse order without
resuming the send. The pipeline, receive-order, fresh send and consumer
bound checks passed. [Resolved local function calls](functionflow_test.go)
retained their result and unwind contracts. Mutable, escaped and unproved
targets still failed the negative checks. All 135 scheduler fault cases passed
across the original run and
the timeout retries on the same compiler. Sustained concurrent service
shutdown and release qualification remain open.

The [phase tests](taskcycle_test.go) cover explicit and implicit registration, zero-worker iterations, descendants, shifted storage, parent computation and owned messages retained across joins. The [schedule oracle](taskcycle_internal_test.go) perturbs both the plan and the actual loop together to check for a hidden launch, a forged completion and a jump past the drain.

In 16 generated schedules, a worker updated an element reached through an imported accessor, the parent updated the same storage under its guard, and a later worker shared the drain. Each schedule included a zero-length range. Stock, ordinary and both checked builds agreed with an independent model. Both checked builds rejected all cases with an unguarded update, a skipped drain or an unmatched registration. The application matrix remains at 18 of 26 probes in both ownership profiles.

A [two-stream histogram](testdata/compat/mixedworkers.go) compares the results of independently sized launch loops and nested workers with a sequential calculation at every wait. [Completion counts](completion.go) combine independent bounded ranges, direct launches and nested worker trees at a single wait. The verifier checks each original operand again after lifting, including through a delegated waiter.

[Repeated groups](taskcycle.go) reuse captures across interleaved launches after a complete private drain. Immutable [data channels](channeljoin.go) can retain messages across joins, including when an exclusive [result assignment](taskresult.go) provides the completion signal. A [schedule](taskcycle_test.go) can repeat several groups, each with a complete join. A guard between waits can bound only subsequent launches. A shared cell returns to the parent at each wait, including between uses of the same WaitGroup. [Interleaved groups](waitgroup_test.go) account for each root and its descendants in a bounded range before channel close.

The loop body must consist entirely of launches. A [record transfer](recordtree_linux_amd64_test.go) retains the borrowed input while a worker sends the output. The ledger checks 64 transfers, plus cancellation with one queued and one pending output. [Channel joins](channeljoin.go) and [terminal signals](signaljoin.go) order selected accesses. A [timed select](sleep_linux_amd64_test.go) releases losing offers without consuming the sender’s array.

The [linker](../../../link/internal/ld/ownershipfile.go) checks the order of selector lookup, deadline withdrawal and transfer. The private completion channel of a wait group has a stronger guarantee than a user signal. [Capacity inference](messagecap.go) follows local channel arguments and checks every sender before exposing a received capacity.

### Application evidence

#### Standard HTTP service

The checkpoints below name the packages that were being tracked at the time. They are not complete lists of what blocks the service. See the [assessment](#direction-after-the-december-2026-assessment).

**Checkpoint `d915dd8b`, Linux/amd64.** Seven of ten HTTP component
programs and all six lower-level integrations passed. The additional
component writes a diagnostic through `fmt.Fprintln`. The public listener,
URL query parsing and JSON decoder remain open. The [HTTP service](testdata/compat/httpservice/main.go)
passed with stock and ordinary Go at 1, 2, 4 and 8 processors. Both checked
profiles still reject the five dependencies listed at `c89b5a2d`. With
default printing available, the build also exposed missing formatted
verbs, `fmt.Errorf` and `bytes.TrimRightFunc` in textproto, quotedprintable,
HTTP chunking, HPACK and Unicode normalization. Error values at the
service's diagnostic sites still require method dispatch.

The [argument analysis](argumentpack.go) accepts synchronous read-only
use of fresh variadic interface lists. It validates forwarding and range
before specializing the body for each ordered set of concrete arguments.
[Default printing](../../../../fmt/ownership.go) supports built-in integer,
boolean, string and byte slice operands. Unknown methods and unsupported
operands fail at compile time. Retained or mutable lists and dynamic
lengths still require a more general proof.

* The [allocation check](defaultformat_linux_amd64_test.go) observed 1,536
  acquisitions and releases for 512 iterations. Peak live requested
  storage was 80 bytes in two allocations in each checked profile.
  Stacks and other runtime storage are outside this measurement.
* Stock, ordinary, checked and checked debug builds produced the same
  134,058 bytes for 8,192 buffered records at each processor count above.
  Four concurrent writers produced exactly the expected multiset of
  4,096 lines in five trials per setting. Ordinary and stock binaries
  matched with cgo off, trimmed paths and empty build IDs. Neither checked
  binary in the buffered comparison contained the inspected GC entry
  points. Focused 15-second fuzz runs passed for `InterfaceParams`,
  `ReadTemplate` and `ArgumentOrder`.
* Reproduce the [buffered benchmark](testdata/bench/defaultformat/main.go)
  here with `GOMAXPROCS=2 CGO_ENABLED=0 GOWORK=off python3 testdata/bench/measure.py "$GOROOT/bin/go" --stock-go /path/to/stock/bin/go --samples 11 --workload defaultformat`.
  Stock Go 1.27.5 and optimized ownership took median 15.47 and 7.75 ms
  per 131,072 records (8.47 and 16.91 million records/s). Median CPU
  was 16.065 and 7.516 ms. Sampled peak RSS was 3,008 and 112 KiB.
  Median compile time regressed from 12.10 to 30.18 ms and compiler
  peak RSS grew from 19,692 to 33,340 KiB. Median link time fell from
  108.87 to 45.55 ms. These short shared-host measurements leave
  compilation cost and application-level performance open.

**Checkpoint `b998a94f`, Linux/amd64.** The [binary record service](testdata/netpoll/records.go)
uses `io.ReadFull` over `bufio.Reader` and writes each complete record
with `json.Encoder`. The compiler lowers [reflective stores](reflectionstore.go)
to typed assignments on addressable, pointer-free locals. A saved field
observes later mutations. A value snapshot retains the original data.
Every field selected by a dynamic index must support the operation.
Pointer graphs, arbitrary aliases and general reflection remain open.

* The [socket test](netpoll_linux_amd64_test.go) uses eight clients and
  checks complete records followed by EOF at eight positions. Run
  `go test -run '^TestNetpoll$/.*/^records$' -v` in this directory.
  Both checked profiles released all 512 tracked allocations. In this
  run the peak was nine allocations and 544 requested bytes in each
  profile. This excludes stacks and other runtime storage.
* A separate differential run checked 1,024 records per connection on
  eight simultaneous connections for `GOMAXPROCS` 1, 2, 4 and 8. Stock,
  ordinary, optimized and debug builds each consumed 98,346 bytes per
  run and emitted exactly the expected JSON objects. The ordinary and
  stock binaries matched with cgo off, trimmed paths and empty build IDs.
  Neither ownership binary contained the inspected collector, write
  barrier or `mallocgc` entry points.
* An [independent length model](copywindow_internal_test.go) checked
  copy operands, cursor changes, replaced headers and overwritten counts.
  Both `FuzzCountStatus` and `FuzzCursorOrder` passed 25-second runs.
  These are focused checks. Full release qualification remains open.
* The HTTP service passed its stock and ordinary client runs at all four
  processor counts. Both checked builds still reject the five dependencies
  listed at `c89b5a2d`. Six of ten component programs and all six lower
  integration probes passed. The missing public listener and JSON decoder,
  and the shared reflection dependency of formatted output and URL query
  parsing, still block the other components. The TCP test uses
  `internal/poll` and does not exercise HTTP request handling.

**Checkpoint `62ad50d7`, Linux/amd64.** The [listener](testdata/netpoll/listener.go)
now uses `internal/poll.FD.Accept` on a nonblocking socket. It checks
the peer address and starts eight concurrent handlers. The compiler
preserves [address identity](socketresult.go) across receiver specialization
and checks literal operation names before adding panic exits. Ownership
ABI 213 rejects objects with older method directories.

* Stock Go 1.27.5, ordinary, checked and checked `-N -l` builds returned
  2,104,328 bytes each at one, two, four and eight processors. Each client
  sent 1,024 plus its zero-based index repetitions of bytes 0 through 255,
  then one byte equal to its index. Clients closed their write halves and
  compared every response byte through EOF. Ordinary and stock echo binaries
  matched with cgo disabled, trimmed paths and empty build IDs.
* In 32 optimized runs at each processor count, an expired read deadline,
  a deadline update during accept, close with four callers and accept
  after close produced the expected results. The [panic test](netpoll_linux_amd64_test.go)
  preserves the scheduling point and injects failure on `EAGAIN`.
  The deferred unlock allowed close and recovery in both checked profiles.
  A caller without a proven panic boundary remains unsupported.
* The optimized and debug ledgers balanced 784 acquisitions each for
  collected input, 552 and 560 for line-oriented JSON replies and 128
  each for bounded reads. This accounts for tracked heap allocations
  only. Run `go test -run '^Test(Netpoll|SocketResult|SocketMethod)' -v`
  from this directory.

The [HTTP service](testdata/compat/httpservice) passed on stock and
ordinary Go at all four processor counts. Both checked builds still fail
in the same five dependencies listed at `c89b5a2d`. The public
`net.Listen` call, JSON request decoding, real HTTP concurrency, request
cancellation, memory bounds and service performance remain unqualified.

**Checkpoint `9c47615a`, Linux/amd64.** The service still fails in the
same five dependencies in optimized and debug builds. Its layered I/O
can now be tested separately. [Private records](recordloan.go) stay
intact while the compiler identifies each borrowed receiver. A checked
call uses the same fields as a later direct call. [Count inference](countwindow.go)
proves that partial transfers cannot overrun the original input, even on
an error return. An unaccounted addition or a changed count prevents
the proof. Escaping receivers and general dynamic dispatch remain open.

The [JSON command](testdata/jsonreport/main.go) reads and writes through
`bufio`, encoding directly into the buffered writer. In both checked
profiles it released all 16,384 tracked allocations at 4,096 short records,
with a peak of three live objects and 56 requested bytes. These numbers
exclude stack buffers and other process storage. Stock, ordinary and both
checked profiles matched on the earlier 98,305-record workload and 1 MiB
line. Directory reads and `/dev/full` failures on both a single line and
8,192 lines produced the expected diagnostics and exit status 2.
The ordinary binary matched stock byte for byte.

Run `go test -run '^Test(RecordLoan|AccumulatedCount|BufferedStreamLoans|JSONReport)' -v`.
For a local throughput check, build `testdata/jsonreport/main.go` with
Go 1.27.5 and the checked compiler using `CGO_ENABLED=0`, `-trimpath`
and `-ldflags=-buildid=`. With `GOMAXPROCS=3`, feed a cached file of
65,536 lines of `{"x":1}` with LF terminators, sending output to
`/dev/null`. Alternate order, discard the first pair, and measure seven
process runs. Median wall time was 48.58 ms stock and 16.39 ms checked
(1.35 and 4.00 million records/s). Process CPU was 48.07 and 14.69 ms.
Other builds shared the host. This small command cannot establish service
latency or the performance release gate.

**Checkpoint `7c9b6366`, Linux/amd64.** Explicit exit from main and
workers follows the upstream [process termination path](RUNTIME.md#explicit-process-exit).
The selected service sources still reference `net.Listen` and
`json.NewDecoder`. The wider source audit finds 80 distinct unresolved
imported names across 21 packages. The same five dependencies listed
at `c89b5a2d` still reject both checked profiles before linking.
Neither the TCP service nor the streaming command qualifies the HTTP gate.

The [JSON command](testdata/jsonreport/main.go) matched official Go,
ordinary Go and both checked profiles on empty input, an unterminated
value, a mixed stream of 98,305 records and a value after 1 MiB of
whitespace. Both error paths returned status 2 and separate diagnostics
with a directory as input or /dev/full as output. Stock and ordinary
binaries were byte-identical. Checked symbols included the ownership
entry and none of the tested allocation, GC start, background mark
or write barrier entry points.

Run `go test -run '^Test(JSONReport|ProcessExit)' -v` from this directory.
For the repeated short records in [TestJSONReport](descent_linux_amd64_test.go),
both optimized and debug profiles released 512 of 512 allocations at
128 records and 16,384 of 16,384 at 4,096 records. Peak tracked storage
remained 56 requested bytes in three allocations. This measures live
allocations in the checked allocator. It excludes the stack, image
and other process mappings. General memory bounds remain open.

**Checkpoint `c89b5a2d`, Linux/amd64.** Both [TCP services](testdata/tcpbench)
now drain `os.Stdin` with `io.Copy`. They no longer wrap descriptor zero
in an application adapter. A [buffered command](stdio_linux_amd64_test.go)
reads standard input, encodes JSON to standard output and sends a separate
diagnostic to standard error. Empty input, a complete line and a line
larger than the reader buffer agree with ordinary Go. The same tests
check 300,000 bytes of relay traffic, EOF, a closed descriptor, a pair
of concurrent 128 KiB writes on a nonblocking pipe, and SIGPIPE on
both output streams. A differential test exposed an indefinite wait
after `syscall.SetNonblock`. Recording flags at startup restored the
observed EAGAIN result.

The standard HTTP service passed on stock and ordinary Go at 1, 2, 4
and 8 processors. Both checked builds still stop in `internal/sync`,
`crypto`, `crypto/internal/entropy/v1.0.0`, `hash/crc32` and
`internal/chacha8rand`. A separate type check of the selected source
files found 81 distinct unresolved imported names across 22 packages,
down from 85. The service itself still needs `net.Listen`,
`json.NewDecoder` and `os.Exit`. Resolving names alone does not prove
that the reachable bodies can run without GC. In particular, nesting a
buffered writer inside the JSON encoder still fails the local record
check. Keep the HTTP and dependency gates open.

Run `python3 testdata/tcpbench/measure.py --handlers --json --buffered --rounds 5 --connections 1024 --clients 8 --procs 4` from this directory.
The table reports medians of five trials of the lower-level TCP service.
RSS is the maximum sample per trial. Build times include cache effects.

| Profile | CPU ms | Connections/s | p99 ms | RSS KiB | Build ms |
| --- | ---: | ---: | ---: | ---: | ---: |
| Stock | 173.59 | 4,547 | 3.769 | 8,032 | 9,692.99 |
| Ordinary | 192.05 | 4,175 | 4.074 | 8,200 | 6,855.34 |
| Ownership | 183.57 | 4,471 | 4.366 | 364 | 4,945.33 |
| Debug | 174.61 | 4,230 | 6.126 | 396 | 4,306.03 |

The stock and ordinary binaries were byte-identical. Their timing
spread limits attribution of the CPU and throughput differences.
Ownership had higher p99 latency than both. Investigate latency under
controlled load and measure steady-state memory over longer runs before
closing the performance gate.

**Checkpoint `79036a1f`, Linux/amd64.** The [control-flow pass](forward.go)
preserves cleanup across overlapping forward jumps. An allocation
trace verified that a jump skipping an allocation releases only the
outer buffer and a jump after acquisition releases both in reverse
order. [Record loans](staticrecord_test.go) preserve identity through
read-only calls. [Caller proofs](privateindex_test.go) cover unsigned
indices after a loop and reject counter wrap, early exits and callers
outside the interval.

The standard service still passes on stock and ordinary Go with 1, 2,
4 and 8 processors. Both checked profiles reject the same five packages
listed below. Independent probes passed encoding, durations, cancellation,
notification channels, stream draining and buffered header reading.
Shared updates and request cancellation still work together. Listening,
JSON decoding, query parsing and formatted output remain blocked.
Query parsing and formatting reach unresolved reflection in
`internal/fmtsort`. These probes do not establish application support.

An experimental source overlay called the original `internal/strconv`
floating-point routines through their upstream public wrappers. The
[scalar representation checks](mathbits_test.go) and control-flow
proofs let parsing reach the linker. The linker rejects the outstanding
`runtime.panicBounds` dependency in `(*decimal).set`. Formatting still
needs buffer ownership across helper returns and growth. The overlay
was used only to diagnose the dependency chain. No public conversion
API was added. Closing this gate requires checked exceptional exits,
correct results on the upstream conversion corpus and successful
execution by callers in both build profiles.

**Checkpoint `1f38b113`, Linux/amd64.** A controller and a timer
can supply different causes. A single winning outcome now carries
both the event reported by `Err` and the identity reported by
`context.Cause`. Only the checked scalar identity crosses a worker
boundary. [Tests](contextcause_linux_amd64_test.go) cover aliases,
imports, snapshots, repeated calls, expired parents, private deadlines,
worker exit, and detaching a request while preserving its values.
Dynamic errors, arbitrary context implementations and escaping
cancellation functions still require lifetime proofs.

The [TCP handlers](testdata/tcpbench/handlers.go) use the cause to
distinguish a clean control-stream EOF from a failure during shutdown.
Pooled, buffered and buffered JSON handlers drained under ordinary,
optimized ownership and debug ownership builds with one and four
processors. The socket allocation ledger matched acquisition and
release counts in both checked profiles. The receipt workers released
all 552 allocations in optimized mode and all 560 in debug mode. Both
profiles released all 784 allocations for collected frames.

The [HTTP service](testdata/compat/httpservice/main.go) passed its
client with stock and ordinary Go 1.27.5 at 1, 2, 4 and 8 processors.
Those executables were byte-identical. Both ownership builds still
fail in `internal/sync`, `crypto`, `crypto/internal/entropy/v1.0.0`,
`hash/crc32` and `internal/chacha8rand`. A diagnostic audit of the
selected sources found 85 distinct unresolved imported names across
22 packages, down from 89. Direct `net/http` references account for
33, down from 37. These figures exclude method and behavioral gaps.
The gate requires the same client to pass against both checked builds
using public networking, JSON and HTTP APIs, with verified reclamation
and bounded memory under sustained load.

Reproduce the buffered TCP comparison with `GOROOT` set to the fork
and `STOCK` to the official Go 1.27.5 root.

```sh
python3 testdata/tcpbench/measure.py --handlers --json --buffered \
  --rounds 5 --connections 1024 --clients 8 --procs 4
```

Each trial checked the replies, the total of 1,306,354 bytes and
shutdown. The table gives trial medians and maximum sampled server RSS.
CPU is server time per trial. Latency is measured per connection.

| Profile | Connections/s | CPU ms | p50 ms | p95 ms | p99 ms | RSS KiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 4,141 | 188.79 | 1.568 | 3.712 | 5.478 | 8,188 |
| Ordinary | 3,807 | 194.11 | 1.617 | 3.568 | 4.871 | 8,108 |
| Ownership | 4,584 | 163.18 | 1.507 | 2.891 | 3.601 | 360 |
| Debug ownership | 4,053 | 185.84 | 1.543 | 3.401 | 5.157 | 388 |

The two identical binaries differed by about 8% in median throughput.
A separate 512-connection run during compiler tests saw ownership
throughput fall below stock. Repeat on a controlled host before
attributing a speed difference to the memory manager. The TCP
workload does not measure public HTTP throughput or establish a
long-running memory bound.

**Checkpoint `205703b2`, Linux/amd64.** The [echo worker](testdata/netpoll/collected.go)
now collects frames with `io.ReadAll(io.LimitReader(f, 1024))`. The
compiler first proves which results transfer ownership. For private
helpers whose callers can propagate shutdown, it then inserts polls
and guards the destination stores. The [shutdown tests](cancelslice_linux_amd64_test.go)
verify that interruption releases a pointer and three independent
slice allocations in reverse order. A [reader returning zero bytes](readall_linux_amd64_test.go)
can no longer prevent main from exiting while both read buffers are live.
A caller with a public ABI that cannot establish progress is still
rejected. Simultaneous panic and cancellation propagation remains open.

[Socket tests](netpoll_linux_amd64_test.go) verified byte-exact replies
on eight simultaneous connections. Each checked profile released all
784 tracked allocations with at most 17 live in these runs. A separate
bounded JSON receipt run with the same collecting reader completed
8,192 requests. These applications still use `internal/poll`.
The public HTTP integration gate remains open. The stock and ordinary
service binaries matched and passed the client with 1, 2, 4 and 8
processors. Both checked profiles stopped at existing contracts for
assembly and unsafe access, synchronization internals and the hash
registry in the same five packages recorded at `d71ceb8a`.

Run `python3 testdata/tcpbench/descriptors.py --collected --trials 5 --batches 2048`
with the fork as `GOROOT` and official Go 1.27.5 as `STOCK`. Each
trial exchanged 16,384 frames of 1,024 bytes across eight sockets.
The driver checked all replies, verified identical ordinary and stock
binaries and checked the ownership entry and GC symbol exclusions.
The table gives trial medians, maximum sampled RSS and one empty-cache
build per profile. Latency is per batch and CPU is server time per trial.

| Profile | Requests/s | CPU ms | p50 µs | p95 µs | p99 µs | RSS KiB | Build s |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 54,824 | 363.58 | 105.37 | 322.76 | 789.99 | 8,012 | 6.76 |
| Ordinary | 57,470 | 377.17 | 99.62 | 311.64 | 870.76 | 7,620 | 5.28 |
| Ownership | 60,254 | 266.44 | 121.53 | 180.37 | 301.47 | 372 | 4.94 |
| Ownership debug | 56,257 | 281.47 | 134.06 | 193.88 | 326.23 | 388 | 4.21 |

Both checked profiles had 12 descriptors in every sample. Median
latency was higher than stock despite lower p99 and CPU. These
measurements need controlled repetitions on longer, varied workloads
before setting release budgets. In particular the stock and ordinary
timings vary despite identical code.

**Checkpoint `816815b0`, Linux/amd64.** The [bounded socket handler](testdata/netpoll/bounded.go)
uses the standard `io.LimitReader` implementation on each new frame.
Eight concurrent connections share a mutex-protected sequence and
receive JSON replies under deadlines. The [tests](netpoll_linux_amd64_test.go)
split writes, pipeline frames and terminate each connection with a
short frame. Both checked profiles released all 128 tracked allocations
in this test. This evidence covers the instrumented allocations only.

Run `python3 testdata/tcpbench/descriptors.py --bounded` with the
fork as `GOROOT` and official Go 1.27.5 as `STOCK`. The driver verifies
8,192 requests per trial, checks byte-identical stock and ordinary
binaries, and checks the ownership entry and GC symbols on both checked
builds. Times below are medians from seven shuffled trials. CPU is
server CPU per trial, latency is per batch of eight requests and RSS
is the largest sample. The build column is a single cold build per
profile with an empty Go cache.

| Profile | Requests/s | CPU ms | p50 µs | p95 µs | p99 µs | RSS KiB | Build s |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 57,767 | 186.60 | 101.08 | 321.04 | 714.94 | 4,060 | 8.52 |
| Ordinary | 61,365 | 173.15 | 104.11 | 275.35 | 586.63 | 4,104 | 8.23 |
| Ownership | 58,558 | 131.30 | 133.00 | 170.25 | 253.80 | 244 | 5.65 |
| Ownership debug | 57,294 | 133.94 | 140.88 | 187.35 | 301.71 | 268 | 5.19 |

With `--bounded --batches 8192 --trials 1` each profile handled
65,536 requests. Across 256 samples the optimized binary held at
244 KiB RSS, debug at 264 KiB, both with 12 descriptors. The ordinary
and stock throughput difference exceeds the short-run throughput
difference between stock and ownership. No throughput win or general
memory bound follows from this run. Median latency needs investigation.

The [HTTP service](testdata/compat/httpservice) still requires public
networking and JSON decoding. Stock and ordinary builds were byte
identical and passed the client with 1, 2, 4 and 8 processors. Both
checked builds stopped in the same five dependency packages listed at
the previous checkpoint. The listener above uses `internal/poll`.
A worker calling `io.ReadAll` on the bounded socket is still rejected
because the helper can loop without yielding. To accept it, verify
shutdown propagation through an owned return tuple before adopting
any storage. Independently prove release on each interrupted path.
The dependency source audit reported 89 distinct missing declarations
across 22 importing packages, including 37 in `net/http`. Type checking
selected files cannot establish ownership or executable compatibility.

**Checkpoint `d71ceb8a`, Linux/amd64.** The [TCP listener](testdata/netpoll/listener.go)
now supports a [buffered JSON workload](testdata/netpoll/receipts.go).
Each handler passes its own accepted descriptor to both
`bufio.NewReaderSize` and `json.NewEncoder`. A mutex protects one request
sequence across eight connections. The [socket tests](netpoll_linux_amd64_test.go)
check fragmented and pipelined lines, partial EOF, per-connection totals,
unique request numbers and drainage. The parent process checked disjoint
live ranges, zero initialization and a matching release for each recorded
allocation. The optimized run released all 552 generations and debug
released all 560. Counts depend on how the stream is split.

Run `python3 testdata/tcpbench/descriptors.py --receipts` here with
`GOROOT` pointing to the fork and `STOCK` to official Go 1.27.5.
Each profile builds with an empty cache and the same virtual source
paths. The script compares ordinary binaries byte for byte and checks
the ownership entry point and absence of GC symbols. It verifies each
batch of eight replies outside the timed interval. Seven shuffled
trials per profile each processed 8,192 requests of 1,024 bytes on
persistent connections. Values are medians across trials, except for
maximum sampled RSS and thread count. CPU is server time per trial.
Latency is for a batch.

| Profile | Requests/s | CPU ms | p50 µs | p95 µs | p99 µs | RSS KiB | Threads |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 34,611 | 278.32 | 140.12 | 525.37 | 1,828.44 | 9,208 | 8 |
| Ordinary | 27,765 | 320.95 | 149.28 | 889.88 | 2,279.29 | 9,244 | 7 |
| Ownership | 51,555 | 149.34 | 146.35 | 199.97 | 349.80 | 500 | 2 |
| Ownership debug | 44,014 | 173.54 | 167.02 | 225.89 | 438.98 | 528 | 2 |

With `--receipts --batches 8192 --trials 1`, both checked profiles
held 12 descriptors across all 256 samples. Second-half RSS was
504 KiB optimized and 524–528 KiB debug. The stock and ordinary
binaries matched. Their short-run timing spread and the higher checked
median latency warrant controlled, sustained measurements with churn.
The measurements do not establish a general memory bound.

The [HTTP service](testdata/compat/httpservice) still fails in both
checked profiles. The immediate dependency failures are assembly and
unsafe operations in `internal/chacha8rand`, `hash/crc32` and
`crypto/internal/entropy/v1.0.0`, pointer and ABI contracts in
`internal/sync` and the function registry in `crypto`. The stock and
ordinary binaries matched and passed the client at 1, 2, 4 and 8
processors. The six request-state programs still pass. Four of ten
component probes remain blocked by missing `net.Listen` and
`json.NewDecoder` and dynamic reflection in `internal/fmtsort` via
formatted output and query parsing. The TCP measurement uses
`syscall.Accept4` and `internal/poll`. Closing the HTTP gate requires
the public APIs, concurrent cancellation and close, graceful shutdown
and resource accounting through the full service.

**Checkpoint `92d6e28a`, Linux/amd64.** The [poller](RUNTIME.md#interruptible-descriptor-operations)
now performs a nonblocking stream transfer on the running thread before
waiting for readiness. The [linker checks](../../../link/internal/ld/ownershipfile_test.go)
cover register layout, buffer length, nonblocking flags and syscall numbers.
[Disconnect](testdata/netpoll/disconnect.go), interrupt, relay, serial
and accepted-socket tests passed under ordinary Go and both ownership
profiles. The repeated eight-client check below also passed at all four
processor settings. The two ordinary executables were byte-identical.

The [HTTP service](testdata/compat/httpservice) passed under stock and
ordinary Go at one, two, four and eight processors. Both ownership builds
still failed in `crypto`, `crypto/internal/entropy/v1.0.0`, `hash/crc32`,
`internal/chacha8rand` and `internal/sync`. The compiler needs lifetime
proofs for function registries and verified contracts for the required
runtime, assembly and unsafe operations. Wrapping the accepted socket in
`bufio.NewReaderSize` or `json.NewEncoder` also failed separately. The
[receiver audit](synclocal.go) needs evidence that the stored interface
borrows the original descriptor only while its frame lives. Require
concurrent read and write tests through both interfaces, cancellation
and close during use, and rejection of retention past the frame boundary.

All six request-state programs passed. Of ten service components, the
listener, strict JSON decoder, URL query parser and formatted writer
remain blocked. The last two still reach dynamic reflection in
`internal/fmtsort`.

The [same persistent workload](testdata/tcpbench/descriptors.py) ran
seven shuffled trials per profile as described below. These are
loopback measurements of the TCP echo workload. The HTTP gate stays open.

| Profile | Requests/s | CPU ms | p50 µs | p95 µs | p99 µs | RSS KiB | Threads |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 67,629 | 137.34 | 85.59 | 288.64 | 750.02 | 2,368 | 7 |
| Ordinary | 59,618 | 158.76 | 103.69 | 309.12 | 624.27 | 2,388 | 7 |
| Ownership | 78,659 | 92.58 | 81.75 | 168.19 | 315.92 | 488 | 2 |
| Ownership debug | 79,203 | 91.04 | 83.22 | 192.43 | 379.49 | 504 | 2 |

Both ownership profiles held 12 descriptors at every sample and showed
no net RSS growth between first and last samples. The timing difference
between identical ordinary binaries illustrates the variation on this
host. Repeat on controlled hardware with sustained load, connection churn
and allocation accounting before drawing a release conclusion.

A second comparison interleaved the stock executable and the optimized
ownership builds from `05c1cc64` and `92d6e28a`. Using the same
`descriptors.exercise` workload, shuffle those three profiles with
`random.Random(1)` before each of 12 trials. Median throughput was
87,562, 42,643 and 104,425 requests/s respectively. Median server CPU
time was 117.04, 281.30 and 72.62 ms. The maximum sampled thread count
fell from ten to two between the two checked revisions. The listener
still uses the general descriptor path for accepts.

**Checkpoint `3cdc377b`, Linux/amd64.** The [accepted connection server](testdata/netpoll/workers.go)
creates a loopback listener and accepts sockets using `syscall`. It
launches one handler for each accepted socket. Each invocation owns a
fresh `internal/poll.FD`, installs a deadline, echoes the stream and
defers close before reporting completion. [Receiver checks](synclocal_test.go)
cover nested calls, implicit addresses, replacement, publication, lock
copies, mismatched releases and changes to a launch index.

The [integration test](netpoll_linux_amd64_test.go) checks every reply
and EOF on eight simultaneous connections. Stock, ordinary and both
checked builds also completed 12 trials per processor setting at
`GOMAXPROCS` 1, 2, 4 and 8. Each trial checked 131,072 bytes in both
directions. Stock and ordinary executables were byte-identical after
trimming paths and clearing build IDs.

The [HTTP service](testdata/compat/httpservice) still needs
`net.Listen`, interface-returning connection constructors, decoding,
formatted output and URL handling. Its checked builds stopped in the
same five packages as the previous checkpoint. All six request-state
programs passed, while three of 17 API probes still failed. The
[private receiver proof](CHECKING.md#borrowing-a-receiver-in-a-reusable-frame)
does not cover moving a live descriptor through a constructor result,
sharing it between callbacks or retaining it across handler lifetimes.

The [descriptor workload](testdata/tcpbench/descriptors.py) builds the
same server under both toolchains. Set `GOROOT` to the fork and `STOCK`
to the matching release. Run `python3 testdata/tcpbench/descriptors.py`
from this directory on Linux/amd64. The stock build uses an overlay
to import the ordinary `internal/poll` without changing the installation.

Seven shuffled trials per build ran at four processors. Each trial
sent 1,024 batches of eight 1 KiB requests over eight persistent TCP
connections. The client checked every response and the final byte count.
Throughput uses the timed send and receive intervals. Latency covers
all eight replies per batch. CPU includes server startup and exit.
The table shows medians across trials, except for the largest observed
RSS and thread count across 32 samples per trial.

| Profile | Requests/s | CPU ms | p50 µs | p95 µs | p99 µs | RSS KiB | Threads |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 83,302 | 110.84 | 77.06 | 157.46 | 297.23 | 2,408 | 7 |
| Ordinary | 91,085 | 113.14 | 79.80 | 135.82 | 191.96 | 2,424 | 8 |
| Ownership | 47,591 | 263.26 | 150.75 | 229.34 | 449.63 | 540 | 10 |
| Ownership debug | 43,230 | 287.11 | 164.05 | 260.72 | 440.97 | 548 | 10 |

Both checked profiles held 12 descriptors at every sample. No trial
showed a net increase in checked RSS between first and last samples.
These short runs cannot prove bounded memory under sustained load.
Checked builds used less memory but more threads and CPU, with lower
throughput and higher tail latency. Separate the cost of blocking
syscall handoffs from readiness, mutexes and notification scans before
changing the scheduling policy. The two byte-identical ordinary builds
also varied in timing, so repeat on controlled hardware for release.

**Checkpoint `61949c21`, Linux/amd64.** The [descriptor tests](netpoll_linux_amd64_test.go)
exercise the checked scheduler through `internal/poll.FD`. A relay moved
131,072 bytes over two inherited TCP connections in both directions and
closed the sockets after both clients half-closed. Separate socket-pair
tests covered deadline changes during a blocked read and partial write,
deadline clearing, serial timeout, closing with four readers and repeat
close. Ordinary and both checked builds passed. The runtime registration
test exercised notifications on either side of registration, including
opposite directions and unrelated descriptors.

An additional comparison used stock Go and both checked profiles at
`GOMAXPROCS` 1, 2, 4 and 8. Each combination passed 25 iterations of
each socket-pair program and five 16,384-byte TCP relays. The six
checked executables contained no `runtime.mallocgc`, `runtime.gcStart`,
`runtime.gcBgMarkWorker` or `runtime.gcMarkDone` symbol. This is
evidence for these paths only. It does not establish a bound on server
memory or the cost of notification scans under sustained traffic.

The relay binds two stable descriptors in main. Creating a separate
synchronized descriptor in a reusable worker still fails the receiver
lifetime check. Each simultaneous invocation needs its own storage
identity, with borrows through nested method calls and cleanup on every
exit. The service must also create and accept its own sockets, propagate
typed network errors and drain handlers through the public APIs.

The [standard HTTP service](testdata/compat/httpservice) still fails to
build with ownership. Both optimization profiles, with cgo enabled and
disabled, stopped in `crypto`, `crypto/internal/entropy/v1.0.0`,
`hash/crc32`, `internal/chacha8rand` and `internal/sync`. These paths
need checked contracts for assembly, unsafe operations, ABI calls and
the lifetime of a registry of functions. Stock and ordinary service
binaries built with cgo disabled, trimmed paths and an empty build ID
were byte-identical and passed the client workload at all four processor
settings. Component probes still reject `net.Listen`, `json.NewDecoder`
and the reflection path through `internal/fmtsort` used by `fmt` and
`net/url`. Both checked profiles passed the probes for encoding,
duration parsing, cancellation, broadcast, drain and buffered input.

The [persistent reload workload](testdata/tcpbench/reload.py) served
32,896 requests per build at each of one, four and eight processors.
Both checked profiles retained 12 descriptors at all 96 sampling points
per profile. Maximum sampled RSS was 348 KiB optimized and 436 KiB
with optimizations disabled. This workload uses the syscall path and
checks for regressions there. It does not measure the new FD path.

**Checkpoint `e2e1797f`, Linux/amd64.** Concurrent handlers can check out
a mutable buffer, lend it to an I/O loop and return it for reuse. The
[transfer proof](syncpoolflow.go) treats `Put` as the end of a lifetime.
The [lock test](syncpool_internal_test.go) changes the lock, access mode
and protected extent independently. A one-byte gap must invalidate a
32 KiB transfer. This proof covers typed pointer-free storage. Pools of
objects that own other allocations, such as formatters and buffered
readers, still need child lifetime and eviction proofs.

The [connection benchmark](testdata/tcpbench/measure.py) uses the same
read and write loop with a pooled or per-connection buffer. Reproduce
both runs with the branch `GOROOT` and a stock Go 1.27.5 `STOCK` root.

```sh
cd testdata/tcpbench
python3 measure.py --handlers --pool --rebuild --rounds 7 --connections 2048 --procs 4 --clients 8
python3 measure.py --handlers --rebuild --rounds 7 --connections 2048 --procs 4 --clients 8
```

Medians over seven shuffled rounds per workload follow. CPU is server
time per trial. Build times use warm caches. Memory is the largest
observed high-water mark across 15 samples per trial. In each trial the server had
to echo 24,184,320 bytes exactly and shut down after client half-closes.

| Buffer | Profile | Connections/s | CPU ms | p99 ms | Peak KiB | Build ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| Pooled | Stock | 4,235 | 287.56 | 6.094 | 3,552 | 157.73 |
| Pooled | Ordinary | 4,322 | 280.13 | 5.409 | 3,552 | 178.88 |
| Pooled | Ownership | 4,489 | 284.56 | 5.783 | 320 | 118.66 |
| Pooled | Ownership debug | 4,220 | 304.99 | 6.047 | 328 | 153.11 |
| Per connection | Stock | 4,987 | 241.36 | 4.159 | 3,432 | 148.96 |
| Per connection | Ordinary | 5,030 | 250.46 | 3.997 | 3,404 | 170.75 |
| Per connection | Ownership | 4,812 | 258.48 | 4.490 | 384 | 128.67 |
| Per connection | Ownership debug | 4,725 | 260.06 | 4.854 | 320 | 113.95 |

Stock and ordinary executables matched byte for byte. Pooling was slower
than using one buffer per connection under both toolchains in these
separate runs. The checked pool serializes two copies and a reset per
connection. Isolate contention and copy costs with interleaved workloads,
including larger payloads. Investigate the ordinary build cost and the
higher checked minor fault count (2,153 versus 630 for pooled stock).
These loopback samples cannot establish a general performance advantage.

**Service gate remains open.** The request integration programs and
third-party event stream passed. The persistent policy reload test ran
32,896 requests per profile at each of one, four and eight processors.
The checked servers kept 12 descriptors at every barrier. Only six of
ten component programs and 14 of 17 API probes passed. The standard
HTTP service still runs only in stock and ordinary builds. Both checked
profiles with cgo disabled and enabled stop at the same five packages
listed below.

The next integration pass needs three related contracts. A handler must
hold a valid connection across suspension, cancellation and close, with
no wakeup delivered to a reused descriptor. Mutable objects need a
transitive owner across callbacks and a verified release on eviction.
Decoding and formatting need type-directed field access with checked
mutation, aliasing and error paths. Test these together through
`net.Listen`, the standard JSON decoder, URL query parsing and `fmt`.
The gate requires the standard HTTP workload to pass all request,
timeout, disconnect and shutdown cases without any unverified dependency.

**Checkpoint `c58471cf`, Linux/amd64.** The shared request registry
now transfers a stored pointer's immutable contents to a worker through
`sync.Map.LoadAndDelete`. The [compiler change](syncmap.go) at `38a7a20e`
uses the same [guarded publication](publication.go) as atomic values.
[Concurrent map tests](syncmap_test.go) check conditional insertion,
contended updates and the lifetime of an earlier lookup across clearing.

| Gate | Evidence and boundary |
| --- | --- |
| Shared state | All six request-pattern programs passed in both ownership profiles, including worker handoff. Each of twelve map programs matched stock at one, two, four and eight processors. The ordinary binaries were identical to stock. Twenty-four invalid or unsupported programs failed to compile in both checked profiles. |
| Lifetime verification | [FuzzPublicationLifetime](syncmap_internal_test.go) compared possible writes on branches and loop backedges with an independent state model for 38,016 executions without a mismatch. Dynamic keys, mutable aliases, pointer identity and iteration still need proofs. |
| Standard HTTP | The [service](testdata/compat/httpservice) passed its real socket tests with identical stock and ordinary executables at all four processor settings. Both ownership builds, with and without cgo, still stopped in `internal/sync`, `internal/chacha8rand`, `hash/crc32`, `crypto` and `crypto/internal/entropy/v1.0.0`. Their assembly, unsafe operations, runtime contracts and registry lifetimes remain open. |
| Application coverage | Six of ten service components passed. The remaining four exercise `net.Listen`, `json.NewDecoder`, query parsing and formatted output. The last two stop at dynamic reflection in `internal/fmtsort`. Fourteen of seventeen API probes ran. The remaining probes use `fmt`, `net/netip` and `net/http`. The third-party event stream passed in all profiles. |

Run `python3 testdata/tcpbench/reload.py` with the branch `GOROOT`
and a stock `STOCK` toolchain. Four writers publish different limits
while four readers compare each acknowledgement with its final reply.
A barrier stops the writers after every batch. All readers must then
observe the same winning publication from the current batch. The test
keeps all eight connections open through the final sample. It requires
a clean drain with the exact request count and checks the runtime
symbols of each ownership binary. This is a line protocol over sockets.
The HTTP gate requires the standard server and client above.

All twelve trials completed 32,896 requests each on one, four or eight
processors. The table shows the maximum sampled high-water mark across
the three trials and the descriptor count at every barrier. The checked
resident set stayed constant over the second half of each trial. These
observations cover this workload and duration only.

| Build | Peak KiB | Open descriptors |
| --- | ---: | ---: |
| Stock | 8364 | 13 |
| Ordinary | 8372 | 13 |
| Ownership | 340 | 12 |
| Ownership debug | 396 | 12 |

The [watch service](testdata/tcpbench/watch.go) sets TCP_NODELAY on
accepted sockets, as Go's TCPConn does. This avoids delaying the second
reply while waiting for the client to acknowledge the first. Three
512-request persistent-stream trials on the same optimized binaries
measured a median of 3.161 s before and 0.044 s after enabling the
option. The ordinary comparison went from 2.873 s to 0.035 s.

For short connections run `python3 testdata/tcpbench/measure.py --watch
--buffered --handlers --clients 8 --procs 4 --rounds 5 --connections 1024`.
Medians in this run were sensitive to host activity. The debug build
in particular ranged from 803 to 4,034 connections per second.

| Build | Connections/s | p50 ms | p95 ms | p99 ms | CPU ms |
| --- | ---: | ---: | ---: | ---: | ---: |
| Stock | 3196 | 1.694 | 5.059 | 6.896 | 267.14 |
| Ordinary | 3115 | 1.986 | 5.123 | 7.353 | 232.09 |
| Ownership | 3315 | 1.780 | 4.458 | 6.977 | 182.83 |
| Ownership debug | 1700 | 2.408 | 11.835 | 22.899 | 309.08 |

A follow-up with nine randomized blocks compared the same short
workload at `38a7a20e` and `c58471cf`. With the socket option, median
throughput went from 2,941 to 3,370 connections/s in ownership mode
and from 3,133 to 3,600 in debug. Ordinary throughput went from 3,380
to 3,274 and p99 went from 6.124 to 7.542 ms. The initial debug slowdown
did not repeat. Keep the performance gate open for controlled trials
including tail latency and build costs.

**Checkpoint `1eeffa56`, Linux/amd64.** The [long-poll service](testdata/tcpbench/watch.go)
accepts policy changes on live connections. A pending request retains
the limit it acknowledged, even if other workers subsequently install
different policies. The [TCP test](workerfile_linux_amd64_test.go) checks
the old and new limits, rejects an oversized wait, then cancels eight
requests with distinct policies. Ordinary and both checked builds passed
with one and four processors. This service still uses a line protocol
over raw sockets.

| Gate | Evidence and boundary |
| --- | --- |
| Recursive shared data | [Snapshot lowering](snapshotrecord.go) copies scalar fields and the projections a reader can observe. A link can retain the previous version. Fresh publications in the entry sequence have distinct identities. Repeated sites support nil tests. General alias graphs, mutable nodes, unbounded traversal and equality between repeated creations remain open. |
| Safety | [An independent fuzzer](snapshotrecord_internal_test.go) inserted optional writes into concrete linked histories and checked the compiler's nil-path analysis. It completed 102,777 executions without a mismatch. Nineteen invalid programs failed in both checked profiles. A regression involving an unchanged channel led to [checking writes and address-taking](receiverinput.go) before promoting a field. |
| Concurrency | Ten publication programs matched stock at one, two, four and eight processors. The [tests](snapshotrecord_test.go) include four simultaneous writers, four readers, links across generations, equal-valued nodes and a reader retaining a snapshot after unlock. Native parallelism and general reclamation still require independent qualification. |
| Standard HTTP | The [service](testdata/compat/httpservice) passed against identical stock and ordinary binaries at all four processor settings. Both checked profiles with cgo enabled and disabled still stop in `internal/sync`, `crypto`, `crypto/internal/entropy/v1.0.0`, `internal/chacha8rand` and `hash/crc32`. The API and service panels remain at 14/17 and 6/10. Five of six integrated request workloads now pass, including registry replacement. The remaining workload needs `sync.Map`. |

Run `python3 testdata/tcpbench/measure.py --watch --handlers --buffered
--rounds 5 --connections 1024 --clients 8 --procs 4`. Each connection
sends three requests. These trials cover short polls and invalid input.
The table reports medians and the highest sampled resident high-water
mark in each profile.

| Build | Connections/s | p50 ms | p95 ms | p99 ms | CPU ms | Peak KiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 4124 | 1.510 | 3.421 | 4.738 | 167.36 | 4880 |
| Ordinary | 4087 | 1.582 | 2.904 | 3.971 | 158.42 | 4832 |
| Ownership | 4121 | 1.657 | 3.259 | 4.197 | 142.78 | 348 |
| Ownership debug | 4044 | 1.591 | 3.435 | 5.284 | 163.24 | 404 |

The checked build used less CPU and sampled memory, with higher median
latency than stock. Throughput varied even between the identical stock
and ordinary binaries. A separate persistent-connection experiment
exposed delays between acknowledgements and immediate results. Measure
that workload separately before drawing conclusions about latency.
Long-term memory bounds and standard HTTP performance remain open.

**Checkpoint `6c5613e4`, Linux/amd64.** The [TCP service](testdata/tcpbench/watch.go)
now routes requests through a shared topic. Eight clients exercised the
[drain test](workerfile_linux_amd64_test.go) with one and four processors
in ordinary and both ownership profiles. One client switched topics while
another waited. The first waiter stayed on its original channel. Separate
buffered messages survived later switches. The client also checked a full
queue, deadline expiry and cancellation before the server exited.

* [Guarded fields](channelpublication.go) and [atomic.Value](atomicvaluechannel.go)
  share the [dispatch proof](channelchoice.go). Readers keep a private
  identity after unlock. The lock analysis checks the shared index, even
  with only one possible channel. The ordinary channel analysis checks
  each dispatch arm. Existing handles may circulate through loops.
  A fresh creation still needs a single unconditional lifetime in main
  and a constant capacity. Dynamic generations and reclamation of
  arbitrary retired queues remain open.
* Eight publication programs matched stock at one, two, four and eight
  processors. The checked binaries had no symbols for `runtime.mallocgc`,
  `runtime.gcStart` or `runtime.gcBgMarkWorker`. This is a binary check on
  these workloads. The [rejection tests](channelpublication_test.go) also
  check diagnostics for missing guards, escaping snapshots, reassignment
  and effectful initializers.
* Four of six request workloads ran in both checked profiles, up from
  three. A close-and-replace notification protected by a mutex now works.
  Recursive shared snapshots and `sync.Map` remain blocked. API coverage
  held at 14 of 17 and service components at six of ten. The missing
  components are `net.Listen`, `json.NewDecoder`, URL query parsing and
  formatted output.
* The [HTTP service](testdata/compat/httpservice) passed with byte-identical
  stock and ordinary binaries at all four processor settings. Both checked
  profiles with cgo on and off still stop in `internal/sync`, `crypto`,
  `crypto/internal/entropy/v1.0.0`, `internal/chacha8rand` and `hash/crc32`.
  These involve ABI, unsafe and assembly operations and a global function
  registry. Standard HTTP, idle connection shutdown and general connection
  lifetimes remain open. The live long-poll tests use a line protocol.

Run `python3 testdata/tcpbench/measure.py --watch --handlers --buffered
--rounds 5 --connections 1024 --clients 8 --procs 4`. The benchmark
checks three requests per connection with short timeouts and invalid
input. Topic changes are tested separately. Values are medians except
for the largest sampled high-water mark.

| Build | Connections/s | p50 ms | p95 ms | p99 ms | CPU ms | Peak KiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 4384 | 1.567 | 3.052 | 4.150 | 153.82 | 4788 |
| Ordinary | 4302 | 1.513 | 3.040 | 3.927 | 163.60 | 4772 |
| Ownership | 4324 | 1.523 | 3.283 | 4.137 | 138.50 | 352 |
| Ownership debug | 4283 | 1.542 | 3.057 | 4.017 | 140.95 | 404 |

The checked service held four descriptors at every sample and consumed
less CPU in this run. Throughput was slightly lower and p95 latency was
higher than stock. The two identical ordinary binaries also differ in
timing. These short trials cannot establish a speedup or a memory bound.

**Checkpoint `ed135a9c`, Linux/amd64.** The [long-poll service](testdata/tcpbench/watch.go)
assigns sequence numbers per connection. It carries each wait's number
through a request method, a context value and a child timeout. The client
checks both JSON replies against the expected sequence. Eight clients
verified publication, invalid input, expiration and cancellation during
shutdown at one and four processors. The server still uses a socket adapter
and a line protocol. An idle peer can keep a read open during shutdown.

| Gate | Evidence on this revision | Exit criterion still open |
| --- | --- | --- |
| Request lifetimes | [Context values](contextvalue.go) share the parent signal. Constant and empty struct keys retain their Go types. Copyable payloads are evaluated once, including shadowed ones. [Imported methods](contextvalue_linux_amd64_test.go) read independent contexts after cancellation. | Track dynamic keys, shared pointer payloads, escapes and arbitrary request graphs. Check disconnects during I/O and partial construction. |
| Concurrent publication | [Worker lifting](workerliteral.go) permits scalar writes that finish before the entire launch statement. [An independent scan](taskread_internal_test.go) checked publication points against suffixes including closure writes, loops, branches and jumps. | Prove the lifetime of each channel or graph version while readers keep snapshots past unlock. Retire the old version after the last reader on every exit. |
| Service coverage | Both checked profiles ran three of six integrated programs, up from one. Request middleware, borrowed subscriptions and value propagation passed. Shared channel replacement, a linked registry and `sync.Map` remain blocked. The API panel stayed at 14 of 17. Six of ten service operations ran separately. | Implement listener and connection lifetimes, JSON decoding, URL parsing and formatted output. Exercise concurrent handlers, cancellation and drain through standard APIs. |
| Standard HTTP | Stock and ordinary builds were byte-identical and passed the [client](testdata/compat/httpservice) at one, two, four and eight processors. Both checked profiles stopped in `internal/sync`, `crypto`, `crypto/internal/entropy/v1.0.0`, `internal/chacha8rand` and `hash/crc32` with cgo enabled and disabled. | Account for runtime and assembly calls, initialization of function tables and access through unsafe pointers. Rebuild the complete graph and run the client under load. |
| Correctness | Ten programs matched stock at all four processor counts in ordinary and both checked profiles. One ran 32,768 requests across 32 workers. Focused tests covered context and channel lifetimes, imported methods, workers, launchers, record access and rejection of altered intrinsics. | Run the complete regression and independent safety gates on a release revision. Establish memory bounds and qualify additional platforms. |

Run `python3 testdata/tcpbench/measure.py --watch --handlers --buffered
--rounds 11 --connections 4096 --clients 8 --procs 4`. Each run checks
12,288 requests and 20,480 JSON records. The table gives medians across
trials except for the largest sampled resident high-water mark.

| Build | Connections/s | p50 ms | p95 ms | p99 ms | CPU ms | Highest sampled peak KiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 4073 | 1.542 | 3.262 | 5.057 | 645.82 | 7704 |
| Ordinary | 3877 | 1.615 | 3.433 | 5.304 | 698.91 | 7704 |
| Ownership | 3927 | 1.593 | 3.560 | 5.887 | 564.72 | 352 |
| Ownership debug | 3729 | 1.666 | 3.697 | 6.375 | 628.00 | 404 |

Five shorter trials at 1,024 connections also showed lower median
ownership throughput and higher p99 than stock. In the longer trials,
stock and ordinary executables were identical yet their results varied.
For each metric, resampling the eleven paired percentage changes
20,000 times gave 95% percentile intervals for the median change
versus stock of −13.1% to +8.8% for throughput, −8.8% to +130.5%
for p99 and −15.3% to +2.2% for CPU. These results do not establish
a speedup. Investigate tail latency under isolated server load.
The optimized ownership process held four descriptors at every sample.
Resident size grew by 0–12 KiB between the first and last of 31 samples
per trial. Long-term memory bounds and HTTP performance remain open.


**Checkpoint `c04e5d87`, Linux/amd64.** The [long-poll server](testdata/tcpbench/watch.go)
runs with `-ownership`. Eight workers read pipelined requests with
`bufio.Reader`, derive a private timeout from a shared root and stream
JSON. A publisher on another connection can satisfy a waiting request.
The [service test](workerfile_linux_amd64_test.go) checked invalid
input, immediate and delayed expiry, publication and cancellation of
eight acknowledged waits at shutdown with one and four processors.
It uses a socket adapter. The [standard HTTP service](testdata/compat/httpservice)
remains blocked.

| Boundary | Revision evidence | Required demonstration |
| --- | --- | --- |
| Context lifetimes | [A release ledger](contextframe_linux_amd64_test.go) accounted for each of 65 live owners once across a cancellation broadcast. A separate test checked shutdown while suspended. Imported helpers returned pointer-free records. | Extend ownership through stored request graphs, asynchronous callbacks and request values. Prove reclamation on every disconnect, panic and partial write. |
| Concurrency | The [scheduler](../../../../runtime/ownership_select_linux_amd64.go) withdraws both wake sources when one wins. Linker tests rejected missing and duplicate clock reads. Independent mutations of registrations, exchanges and signal links passed their fuzz checks. | Drain idle reads and stalled writes under cancellation, rotate shared notification channels under locks and validate resource bounds under connection churn. |
| Compatibility | Twelve deadline and cancellation programs matched stock Go with 1, 2, 4 and 8 processors. The service panel passed 6 of 10 checks and the API panel passed 14 of 17. The ordinary HTTP executable matched stock byte for byte. Both passed the HTTP client at all four settings. | Enable standard listening and connection lifetimes, streaming JSON decoding, URL query parsing and formatting. Run the same client against optimized and debug ownership builds. |
| Concurrent state | A separate six-program comparison passed one case, cancellation of eight subscribers through a shared root. Rotating a notification channel through a synchronized receiver, retaining an older linked snapshot, storing a context in a request, using `sync.Map` and reading a request value remain blocked. | Carry borrow and publication effects through method calls, prove retirement after the last reader and bound memory while the server keeps accepting requests. |
| Dependencies | The JSON and xxHash stream passed in four profiles. HTTP builds in both ownership profiles with cgo enabled and disabled stopped in `internal/sync`, `crypto`, `crypto/internal/entropy/v1.0.0`, `internal/chacha8rand` and `hash/crc32`. | Prove shared table retirement and callback lifetimes, safe native calls, dynamic reflection and weak identity. Reach and validate the rest of the dependency graph. |

The API and service panels and the broad timer tests preceded the
final tightening of the [frame audit](framewait.go). The six concurrent
state programs ran before the nested block correction. A test mutation
initially redeclared a local variable in the clock method. After correcting that test,
the rebuilt toolchain rejected the altered signature. Regression
testing at `fbc28027` exposed two earlier gaps. The [snapshot audit](rowaudit.go)
now checks the declaration, store and only conversion of a borrowed
row. [Graph projection](graphplace.go) copies inline state and preserves
links when constructing literals. It rejects a competing write during
an aggregate read and requires graph-changing branches to be resolved.
A new test also caught a nested `else` block that needed the same
projection as its enclosing branch. Both original failures and the new
test passed at `c04e5d87`, along with the focused graph, collection
and connection tests. The wider run remains evidence for
`fbc28027` only.

Run `python3 testdata/tcpbench/measure.py --watch --handlers --buffered
--rounds 5 --clients 8 --procs 4`. Each trial checked 3,072 requests
and 5,120 JSON records across 1,024 loopback connections. Results below
are medians of trial metrics, except for the highest observed resident
high-water mark. The client and server shared the host. Seven samples
per trial cannot establish a bound on retained memory.

| Build | Connections/s | p50 ms | p95 ms | p99 ms | CPU ms | Highest sampled peak KiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 3512 | 1.72 | 4.265 | 6.234 | 205.49 | 4608 |
| Ordinary | 3590 | 1.624 | 3.724 | 5.123 | 196.76 | 4584 |
| Ownership | 3980 | 1.659 | 3.651 | 5.339 | 154.13 | 352 |
| Ownership debug | 3680 | 1.748 | 3.989 | 5.22 | 179.11 | 404 |

Run `python3 testdata/bench/measure.py "$GOROOT/bin/go"
--stock-go "$STOCK/bin/go" --samples 21 --workload contextdeadline`.
Each process observes 32,768 private contexts. Times are in milliseconds.

| Build | Median wall | p95 wall | Median CPU | Contexts/s | Median peak KiB | Compile | Link |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 23.83 | 53.66 | 27.253 | 1375271 | 6352 | 14.02 | 123.44 |
| Ordinary | 22.02 | 36.15 | 23.399 | 1488099 | 6376 | 14.47 | 136.78 |
| Ownership | 19.8 | 30.21 | 18.796 | 1655031 | 40 | 11.92 | 48.98 |

A separate `strace -f -c -e trace=clock_gettime,clock_nanosleep` run
observed 131,072 clock reads for the checked process, down from
196,608 at `d96bf735`. Using the original absolute tick avoids two
clock reads per context. The Linux runtime still enters the kernel to
read the clock. The stock executable did not issue these system calls.

On this host the optimized TCP build used less CPU and had higher
throughput than stock. All 35 descriptor samples per optimized profile
showed four open descriptors for ownership and seven for stock. These
measurements include client scheduling noise. Even byte-identical
stock and ordinary binaries differed in elapsed time. Repeat on
independent hosts and under sustained mixed HTTP load before drawing
release conclusions.

**Checkpoint `d96bf735`, Linux/amd64.** A [TCP handler](testdata/tcpbench/alarm.go)
can now parse a request duration, create a private context, wait for
expiry and return a record to a buffered JSON encoder. The transport
uses a syscall adapter. The [standard HTTP service](testdata/compat/httpservice)
still fails to build with `-ownership`. Both ownership profiles match
stock on six of ten service operations and 14 of 17 broader API probes.

| Boundary | Evidence | Remaining exit criterion |
| --- | --- | --- |
| Private deadlines | [Tests](context_linux_amd64_test.go) cover loop iterations, parent and sibling isolation, inherited timestamps, repeated receives, anonymous workers and late children. A differential run checked 32 parent, child and timeout combinations 1,024 times each with 1, 2, 4 and 8 processors. | Support a handler deriving a child from a live request across frames. Deliver disconnect, timeout or explicit cancellation once, including simultaneous notifications. |
| Shutdown | The [release ledger](context_linux_amd64_test.go) traced both live allocations through shutdown during a wait with record and array results. The [guard audit](workerexitaudit_test.go) rejected operands or initialization on exceptional returns. Removing or duplicating a clock read failed the link. | Prove arbitrary result transfers and nested unblocking, panic and deferred cleanup. Demonstrate bounded storage under repeated cancellation. |
| Compatibility | Standard listening, JSON decoding, query parsing and formatting remain blocked. Stock and ordinary service builds matched byte for byte and passed the client with 1, 2, 4 and 8 processors. The JSON and xxHash stream ran in all four profiles. | Run the full service with the same client, including reuse, concurrent updates, cancellation and shutdown. Support shared lifetimes through reflection and dynamically selected calls. |
| Dependency closure | Optimized and debug builds with cgo both on and off stopped in `internal/sync`, `crypto`, `crypto/internal/entropy/v1.0.0`, `internal/chacha8rand` and `hash/crc32`. | Establish publication and retirement for shared tries and callback tables, safe native call contracts and actual network descriptor lifetimes. |
| Regression | Linux CI at `e56691bf` exposed a typed nil comparison in the [presence check](presence.go). The original exhaustive test reproduced the failure and passed at the corrected source. Both pointer and tuple checks agreed with reachability on every graph. | Require successful distribution and portability jobs on the final revision. |

The application panels and the wider regression run preceded the
typed nil correction. The rebuilt compiler passed the graph test,
private context, rejection, socket and shutdown checks. The wider
run rejected an owner result as required but reported the old
test's diagnostic mismatch. The corrected assertion checks the new
diagnostic in full.

The service's `go list -ownership -deps` graph connects `net/url`
to `net/netip` and then to `unique`, which imports `internal/sync`
and `weak`. Preserving canonical identity across concurrent updates and
retiring the last reference is a shared requirement. Both `net/url`
and the service also reach `internal/fmtsort` through `fmt`. Dynamic
reflection needs a lifetime for the viewed value, including iteration
and comparison. Other paths run through gzip to CRC32, through
`math/rand/v2` to the random source and through TLS to the crypto
registry. Import paths identify work to investigate. They do not
establish that a particular request executes every imported body.

The [private context workload](testdata/bench/contextdeadline/main.go)
alternates explicit cancellation and immediate expiry for 32,768
contexts. Run `python3 testdata/bench/measure.py "$GOROOT/bin/go"
--stock-go "$STOCK/bin/go" --samples 21 --workload contextdeadline`
on an AMD EPYC 9V74 host with a four-CPU quota and Go 1.27.5.
Times are in milliseconds, including startup
for the process samples.

| Build | Median wall | p95 wall | Median CPU | Contexts/s | Median peak KiB | Compile | Link |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 17.49 | 64.27 | 19.569 | 1873713 | 6448 | 13.3 | 109.33 |
| Ordinary | 17.57 | 22.2 | 19.060 | 1865075 | 6368 | 11.63 | 101.8 |
| Ownership | 25.87 | 32.17 | 25.417 | 1266498 | 40 | 10.98 | 44.17 |

Run `python3 testdata/tcpbench/measure.py --alarms --buffered --handlers
--snapshots --rounds 5 --clients 8 --procs 4`. Each trial used 1,024
connections and checked seven JSON replies per connection. The input
included expired, positive and invalid durations and partial final
lines. Each run accounted for 127,254 input bytes.
All 35 samples per ownership profile showed four open descriptors.
The separate [drain test](workerfile_linux_amd64_test.go) completed
eight active connections after the listener closed.

| Build | Connections/s | p50 ms | p95 ms | p99 ms | CPU ms | Highest sampled peak KiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 3290 | 1.992 | 4.039 | 6.07 | 287.19 | 6724 |
| Ordinary | 2868 | 1.958 | 4.529 | 6.94 | 292.39 | 6688 |
| Ownership | 2950 | 2.259 | 4.56 | 7.645 | 309.26 | 348 |
| Ownership debug | 2836 | 2.225 | 4.566 | 8.139 | 305.87 | 376 |

These TCP figures are medians over five trials except for peak memory.
Ownership used less sampled memory and more CPU. Its p99 latency was
higher than both controls. Throughput fell below stock but varied
substantially even between the byte-identical controls. Longer runs are
needed to separate scheduling variance from sustained regressions and
to test memory bounds.

Private context creation and observation took about 48% longer than
stock in this run. A separate `strace -f -c -e clock_gettime,clock_nanosleep`
run counted 196,608 clock system calls in the ownership executable,
six per context, and none in either control. The [clock path](../../../../runtime/ownership_timer_linux_amd64.s)
uses direct system calls. Investigate repeated readings and the native
clock interface while preserving monotonic ordering and wall timestamps.
A syscall count alone does not explain the whole time difference.

**Checkpoint `920d47f7`, Linux/amd64.** The [service](testdata/compat/httpservice)
uses `time.ParseDuration` for client wait limits. The parser now runs
in concurrent TCP handlers. The [context test](duration_linux_amd64_test.go)
passed parsed durations into `context.WithTimeout` in the entry goroutine.
It distinguished explicit cancellation, elapsed and expired deadlines. Both ownership
builds matched stock on six of ten operations tested independently.
The HTTP service still fails to build. The wider API panel remains
at 14 of 17.

| Boundary | Evidence at this revision | Exit criterion |
| --- | --- | --- |
| Timeout values | The [stream](testdata/compat/timeouts.go) matched stock on 30,000 generated records with 1, 2, 4 and 8 processors, including 9,513 valid inputs. The [ledger](duration_linux_amd64_test.go) paired 2,560 acquisitions with releases over 512 pairs of valid and invalid calls, peaking at two live objects and 45 bytes. | Retain error payloads safely and propagate parsed timeouts through requests, cancellation and deadlines. Reading the presence-only error message and starting shared cancellation from an ordinary helper remain rejected. |
| Lookups and workers | [Constant maps](constantmap_test.go) preserve zero values, misses and key evaluation. The [iteration model](drainloop_internal_test.go) checks that every continuing path makes progress even when some steps consume nothing. | Extend evidence to mutable shared tables, worker suspension and lifetime-safe publication. Verify bounded memory under sustained load and cancellation. |
| Service dependencies | Encoding, cancellation, broadcast, drain, headers and durations passed separately. Listening and JSON decoding lack APIs. Query parsing and printing reach unresolved reflection in `internal/fmtsort`. | Exercise all operations together with standard `net/http` handlers, connection reuse, real deadlines and graceful shutdown. |
| Full transport | Stock and ordinary binaries matched byte for byte and passed the service client at 1, 2, 4 and 8 processors. Ownership builds with and without optimizations and cgo still stop at `crypto`, `crypto/internal/entropy/v1.0.0`, `hash/crc32`, `internal/chacha8rand` and `internal/sync`. | Verify initialization and callback lifetimes, native calls, trie publication and reclamation. Rerun all profiles on the actual HTTP service with no GC dependency. |

Run the [duration workload](testdata/bench/duration/main.go) with
`testdata/bench/measure.py` and `--samples 21 --workload duration`.
Each process parses 32,768 durations with four processors. Times are
milliseconds and include startup for the process measurements.

| Build | Median wall | p95 wall | Median CPU | Parses/s | Median peak KiB | Compile | Link |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 5.81 | 20.72 | 5.913 | 5639008 | 2640 | 13.95 | 115.62 |
| Ordinary | 5.53 | 13.82 | 5.822 | 5930080 | 2648 | 11.35 | 106.59 |
| Ownership | 2.58 | 5.06 | 2.117 | 12707119 | 52.0 | 11.13 | 45.24 |

The [TCP workload](testdata/tcpbench/duration.go) checks eight JSON
replies per connection with valid, invalid and unterminated records.
Run `testdata/tcpbench/measure.py --durations --buffered --handlers
--snapshots --rounds 5 --clients 8 --procs 4`. Each run completed 1,024
connections and accounted for 176,554 input bytes.
All 35 snapshots per ownership profile showed four open descriptors.
The [drain test](workerfile_linux_amd64_test.go) crossed read boundaries
and finished eight live connections after listener shutdown. This
service uses a syscall adapter and leaves standard HTTP transport open.

| Build | Connections/s | p50 ms | p95 ms | p99 ms | CPU ms | Highest sampled peak KiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 3514 | 1.774 | 4.3 | 6.677 | 216.8 | 5584 |
| Ordinary | 3609 | 1.583 | 4.146 | 6.32 | 212.14 | 5576 |
| Ownership | 3605 | 1.708 | 3.649 | 5.011 | 218.0 | 348 |
| Ownership debug | 2994 | 1.964 | 5.406 | 11.362 | 295.03 | 360 |

TCP rates, CPU and latency percentiles are medians over five runs.
The local parser used less wall and CPU time in the ownership build.
On TCP the checked median p99 was lower, but CPU time was slightly
higher. The difference in throughput was smaller than the variation
between byte-identical ordinary and stock executables. Repeat under
sustained load before attributing gains to the memory model. Track
resident memory over longer runs, including cancellation and retries.
The short fuzz runs included [suffix progress](drainloop_internal_test.go).
One minimized case exposed a model error. When both arms break, later
stores cannot reach the next iteration. The corrected model includes
that seed and passed a 20-second rerun.

**Checkpoint `684ac726`, Linux/amd64.** The [HTTP service](testdata/compat/httpservice)
still fails to build with `-ownership`. Both checked profiles matched stock
Go 1.27.5 on five of ten separately tested operations, up from four.
The new operation encodes a tagged response with `json.NewEncoder(&buf)`.
Cancellation, synchronous notification, drain and header handling
continue to pass. The broader API panel is unchanged at 14 of 17.

| Boundary | Evidence | Exit criterion |
| --- | --- | --- |
| Shared writer lifetime | [Caller-side checking](builderframe.go) preserves the buffer through multiple writes and simultaneous writer arguments. The [allocation ledger](marshal_linux_amd64_test.go) saw 2,050 acquisitions and 2,050 releases across 1,024 values in each profile. Peak live storage was three objects and 96 requested bytes. | Prove the same storage and alias invariants with nested buffering, cancellation, concurrent users and arbitrary error exits. Track process memory under sustained load. |
| Dispatch and control flow | Ten of twelve generated writer programs matched stock in both profiles, including loops, early returns and changed results. Copies of interface parameters and named results still failed. An independent program returning `[]byte("abc")` from a helper required a length guard before indexing the first byte. Three short fuzz runs covered writer origins, interface parameters and receiver sets. | Verify alias chains, result identity and returned lengths across package boundaries. Reject retaining a view through incompatible growth. Eliminate unproved bounds calls without removing necessary panics. |
| HTTP operations | The client passed on byte-identical stock and ordinary servers with 1, 2, 4 and 8 processors. Both checked profiles with cgo on and off stopped at `crypto`, `crypto/internal/entropy/v1.0.0`, `hash/crc32`, `internal/chacha8rand` and `internal/sync`. | Establish native memory effects, shared trie lifetimes and initialization and registration order. Run the unmodified server and client in each checked profile with concurrent cancellation, deadlines and shutdown. |
| Dependencies | An event stream combining JSON and xxHash ran in all four builds. The service probes still lack `net.Listen`, `json.NewDecoder` and `time.ParseDuration`. URL parsing and formatting both reach unresolved reflection in `internal/fmtsort`. The address probe reaches `internal/sync` and `weak`. | Check descriptor sharing and close while blocked, incremental decoding and retained data, runtime type identity, timers and weak references across packages. Verify the same workloads on other native targets. |

The [rustc inliner](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_transform/src/inline.rs#L903-L935)
preserves a destination that might change during a call. The Go pass
requires stable names and stages the full result before assigning any
destination. Rechecking the expanded body keeps writes visible when
two writer arguments name the same buffer.

The [response stream](testdata/bench/jsonstream/main.go) resets the
buffer between responses and checks every output byte. Five stream
sizes from one to 32,768 responses matched their checksums on all
four builds with 1, 2, 4 and 8 processors. Stock and ordinary binaries
matched. Both checked profiles had ownership entry points and no
`runtime.main`, `runtime.mallocgc`, `runtime.gcStart` or
`runtime.gcBgMarkWorker` symbol. Symbol inspection alone cannot
establish GC independence.

The [measurement harness](testdata/bench/measure.py) ran
`--workload jsonstream --samples 21` with `CGO_ENABLED=0` and
`GOMAXPROCS=4`. Times are milliseconds. Process time includes startup,
32,768 responses and exit. Compile time measures the main package
with prebuilt dependencies. RSS is sampled. HTTP latency and release qualification
require separate measurements.

| Build | Median | p95 | Median CPU | Responses/s | Median peak KiB | Compile | Link |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 11.7 | 14.84 | 11.885 | 2799919 | 4268 | 12.8 | 152.79 |
| Ordinary | 10.84 | 16.44 | 11.062 | 3022927 | 4276 | 11.05 | 150.26 |
| Ownership | 4.92 | 8.71 | 4.496 | 6664531 | 68.0 | 18.49 | 37.8 |

The ownership executable finished the local stream faster and spent
less CPU time. Compiling its main package took longer. Isolate expansion
cost and allocator traffic before attributing the difference to GC.

The [buffered TCP server](testdata/tcpbench/jsonbuffer.go) ran five
rounds per profile with 1,024 connections each, eight clients and four
processors. Reproduce with `testdata/tcpbench/measure.py --json --buffered
--handlers --snapshots --rounds 5 --clients 8 --procs 4`. Each run
accounted for 1,306,354 input bytes and checked the response contents.
All 35 samples per checked profile showed four descriptors. The
[drain test](workerfile_linux_amd64_test.go) required a reply before
sending more data, then finished eight active connections after
listener shutdown. Waiting for a batch of replies before writing would
deadlock an interactive client. Each handler now sends each complete
response before its next read.

| Build | Connections/s | p50 ms | p95 ms | p99 ms | CPU ms | Highest observed peak KiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 4748 | 1.323 | 3.082 | 4.095 | 166.52 | 8496 |
| Ordinary | 4240 | 1.415 | 2.985 | 4.084 | 182.05 | 8372 |
| Ownership | 4518 | 1.463 | 2.945 | 4.689 | 181.30 | 364 |
| Ownership debug | 4114 | 1.599 | 3.498 | 5.056 | 194.66 | 396 |

Rates, CPU times and latency percentiles are medians over runs.
Throughput, CPU and p99 remain open. Stock and ordinary binaries were
identical despite timing variation. Repeat under controlled load and
profile the socket and scheduler paths. The descriptor adapter uses
Linux syscalls. This leaves the standard HTTP transport gate open.

**Checkpoint `c8cc263c`, Linux/amd64.** The [service](testdata/compat/httpservice)
still fails to build in ownership mode. Both checked profiles matched
stock on four of ten operations tested separately, up from three.
The new case updates a counter, closes its notification channel, installs
a fresh one and checks a saved handle. This exercises a synchronous
publisher. The HTTP handlers themselves run concurrently.

| Boundary | Evidence | Exit criterion |
| --- | --- | --- |
| Notification lifetime | [Method expansion](receiverupdate.go) preserves local and imported channel bindings. The [broadcast workload](testdata/bench/broadcast/main.go) wakes three groups of 64 waiters. Five programs with one through nine channel generations agreed across stock, ordinary and both ownership profiles at 1, 2, 4 and 8 processors, with six repetitions per configuration. | Let request handlers read the counter and retain the channel under one guard. Permit replacement from workers, including repeated updates. Demonstrate no missed wakeups or stale references across cancellation, timeout and shutdown. |
| Destruction and scheduler | The [ledger](channelbinding_linux_amd64_test.go) saw both payloads released once, including one abandoned by replacement. [Guard checks](frameexchange_internal_test.go) were fuzzed for ten seconds. Main runs outside helper batches. A worker may need to yield to access the wait queues. | Establish a scheduler protocol that cannot park while holding an application lock. Bound retained slots and payloads by live generations and waiters. Reclaim only after all saved handles and pending wakeups finish. |
| Cancellation and callbacks | The first wider run failed `TestContextResults`. [Binding analysis](functionflow.go) now keeps unresolved callback copies and tuple assignments together while resolving disjoint helper calls. The original test and the [control-flow model](functionflow_internal_test.go) passed. [Socket cancellation](context_linux_amd64_test.go) delivered the parent deadline, shutdown and valid JSON. | Preserve cancellation through arbitrary handler aliases, pending writes, pooled connections and streaming responses. |
| Application coverage | Cancellation, buffered reads and draining still pass. Listener construction, duration parsing, JSON decoding and struct encoding, query parsing and formatted errors remain blocked. The API panel remains at 14 of 17. The JSON and xxHash stream passed all four build profiles at the four processor settings. | Exercise these operations together in the service on real connections, including invalid inputs, slow readers and request cancellation. |
| Dependency graph | Both ownership profiles, with and without cgo, stop in `internal/sync`, `internal/chacha8rand`, `hash/crc32`, `crypto` and `crypto/internal/entropy/v1.0.0`. Stock and ordinary service binaries matched byte for byte and passed the socket client at every tested processor setting. | Verify concurrent graph publication, native call and memory contracts, and cross-package initialization before admitting the service. Run the same socket client against both ownership profiles. |

[rustc's copy equivalence](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_transform/src/ssa.rs#L150-L193)
propagates a failed property to all copies with the same origin.
Go also has parallel stores and reassignment. The compiler proves the
target separately at each call, then retains connected stores as a unit
if dropping any operand could hide an unresolved use.

The [measurement harness](testdata/bench/measure.py) ran the broadcast
program with `--workload broadcast --samples 21`, stock Go 1.27.5,
`CGO_ENABLED=0` and `GOMAXPROCS=4`. Times are milliseconds. Process
time includes startup, 192 waiter completions and shutdown. Throughput
counts waiters. Compile time covers the main package with prebuilt
dependencies. RSS is sampled. The ordinary and stock binaries matched.

| Build | Median | p95 | Median CPU | Waiters/s | Median peak KiB | Compile | Link |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 2.62 | 3.54 | 3.328 | 73375 | 2708 | 16.42 | 90.51 |
| Ordinary | 2.36 | 10.15 | 3.217 | 81438 | 2684 | 12.91 | 84.32 |
| Ownership | 1.81 | 2.6 | 1.605 | 105820 | 896 | 12.85 | 41.29 |

The identical ordinary and stock binaries had different p95 values.
That spread limits conclusions from this short run. Service latency,
steady-state memory, complete builds and release qualification remain open.

**Checkpoint `faa4a6de`, Linux/amd64.** The [service](testdata/compat/httpservice)
still fails to compile in both checked profiles with and without cgo.
The stock and ordinary executables matched byte for byte and passed the
socket client at 1, 2, 4 and 8 processors. The JSON and xxHash stream ran
in all four compiler profiles at those settings. The earlier API panel
remains at 14 of 17. Simple package calls do not establish service coverage.

| Boundary | Evidence | Exit criterion |
| --- | --- | --- |
| Library calls | [Private instances](interfacetemplate_test.go) preserve exported declarations, mutable reader loans and optional method choice. Ten generated programs with 1 through 32 interface arguments matched stock on 160 calls per profile. Ordinary binaries matched stock. | Carry call and drop effects through dynamically selected methods, mutable registrations and escaping receivers. Measure code growth on large application graphs. |
| Initialization and dependencies | The service now passes the local method and earlier immutable size table in `crypto`. Its mutable table of factory functions still has no lifetime proof. `hash/crc32`, `internal/chacha8rand`, `internal/sync` and `crypto/internal/entropy/v1.0.0` still require native memory or call contracts. | Verify registration and use across packages, fallible construction, concurrent readers and safe retirement. Preserve the upstream algorithms and ABI. |
| Service operations | Both checked profiles matched stock on 3 of 10 service operations tested separately. Cancellation, draining a reader and buffered line reads passed. `net.Listen`, `json.NewDecoder` and `time.ParseDuration` were unavailable. Struct encoding and replacing a notification channel failed ownership checks. URL queries and error formatting stopped in `internal/fmtsort`. URL queries also reached `internal/sync`, `weak` and `internal/bisect`. | Match every operation under both checked profiles, then run the full service with concurrent cancellation, connection reuse, bounded memory and graceful shutdown. |
| Regression checks | [Earlier CI](https://github.com/yaseralnajjar/go/actions/runs/51730160399) rejected `searchfn` because a passive ABI import retained executable reflection code. The [loader](../../../go/internal/load/ownershipimports.go) now leaves initialization verification to the compiler on that edge. A transitive ABI initializer is still rejected. The local CI comparison command passed, including `searchfn`. Buffered reads again matched stock after leaving record method composition in the field transfer pass. | Verify the full workflow on the pushed revision and measure performance separately from benchmark correctness. |

**Checkpoint `0644be2c`, Linux/amd64.** The [HTTP service](testdata/compat/httpservice)
and IP address builds get past `internal/abi`. The API panel still matches
ordinary output on 14 of 17 programs. Formatting stops in `internal/fmtsort`.
The service still fails to compile in optimized and debug ownership builds
with and without cgo.

| Boundary | Evidence | Exit criterion |
| --- | --- | --- |
| Type information | [TypeFor and ABI queries](reflection_test.go) matched stock on 1,763 output lines from 41 types and all ordered type pairs in each checked profile. The ordinary binaries matched stock byte for byte. Both profiles rejected 20 separate unresolved or escaping descriptor cases. | Carry identity, dynamic dispatch, field operations and ownership through generic dictionaries and shared reflection caches. |
| Shared state | HTTP and IP parsing now expose `internal/sync`. The separate IP parsing probe also reaches `weak`. The concurrent trie uses pointer publication, native hashing and equality. Weak references require coordinated upgrades and retirement. | Keep readers safe during deletion, prevent stale upgrades after storage reuse, and demonstrate bounded retention through concurrent interning, replacement and shutdown. |
| Other service dependencies | The service also stops in `hash/crc32`, `internal/chacha8rand`, `crypto` and `crypto/internal/entropy/v1.0.0`. | Verify native memory access and call contracts, including interface calls. Preserve the upstream implementations and their safety checks. |
| Application behavior | Identical stock and ordinary service binaries passed the live client. The JSON and xxHash stream succeeded under stock, ordinary and both checked profiles. Each ran at 1, 2, 4 and 8 processors. | Run the service itself under both checked profiles and demonstrate concurrent request behavior, cancellation, shutdown and bounded memory under load. |

**Checkpoint `08a5c833`, Linux/amd64.** The [HTTP service](testdata/compat/httpservice)
still fails to build with ownership. All four builds resolve `sync.OnceFunc`
in `hash/crc32` and now report unsafe access and three assembly declarations
in that package. This establishes source compatibility for the declaration.
The compiler has yet to verify the checksum initializers themselves.

| Boundary | Evidence | Exit criterion |
| --- | --- | --- |
| Shared initialization | [Named actions and function copies](once_test.go) publish once across synchronous calls, package accessors and joined workers. Eight generated worker mixes ran 512 times in total across stock, ordinary and both ownership profiles at 1, 2, 4 and 8 processors. Stock and ordinary binaries matched for each mix. | Generalize lifetimes for escaping callbacks, blocking initializers and exceptional exits. Preserve completion on panic for `Once.Do` and replay the original panic for `OnceFunc`. |
| Verification | Both checked profiles rejected ten separate controls, including unsynchronized reads, independent guards protecting the same write, reassignment and channel escape. A local record copy preserved identity. Six invalid factory declarations failed. Checked worker binaries had no references to the tested GC entry points. | Check publication, aliasing and exactly-once cleanup across cancellation and unbounded concurrent workloads. Require independent memory and race verification on the release revision. |
| Native and dynamic operations | The other four failing packages are `internal/abi`, `internal/chacha8rand`, `crypto` and `crypto/internal/entropy/v1.0.0`. The API panel is unchanged at 14 of 17. | Prove the effects and representation of native calls and pointer conversions. Resolve receiver dispatch, metadata lifetimes, reflection and interning for formatting, address parsing and HTTP. |
| Applications | The stock and ordinary service binaries matched and passed live clients. JSON and xxHash processing ran successfully under all four profiles. Each workload ran at 1, 2, 4 and 8 processors. | Run both checked HTTP profiles on the same client and verify cancellation, deadlines, shared updates, error responses, connection reuse and graceful shutdown. Measure sustained memory, CPU, latency, throughput and build cost against stock. |

**Checkpoint `1738d412`, Linux/amd64.** The [HTTP service](testdata/compat/httpservice)
still fails to compile with ownership. The build gets through `internal/cpu`
and now reports five packages in both optimized and debug builds, with
and without cgo. Two of these were hidden by the earlier CPU dependency.
The API probes still match ordinary results for 14 of 17 programs. Formatting,
IP address parsing and HTTP remain open.

| Boundary | Evidence | Exit criterion |
| --- | --- | --- |
| Processor features | [Startup](RUNTIME.md#bootstrap-for-native-scheduling) published the same 36 x86 flags and diagnostics as stock Go across 88 environment settings per AMD64 level in ordinary and both checked profiles. Ordinary and stock probe binaries matched byte for byte. The linker tests reject altered leaves. | Repeat on varied hardware and validate native startup on each supported target. ARM64 emulation tested linker logic only. |
| Synchronization and calls | Newly visible `hash/crc32` needs `sync.OnceFunc`. The `crypto` package still requires a method template. A worker in a standard command can publish a feature flag through a channel. A nested receive in a comparison remains unsupported. | Prove closure storage, invocation, panic replay, concurrent publication and cleanup across packages. Resolve receiver effects and preserve evaluation order across blocking expressions. |
| Representation | Newly visible `internal/chacha8rand` needs a native block routine and unsafe access. `internal/abi` still requires function identities and layout operations. The entropy dependency still needs a pointer conversion. | Verify provenance, bounds, lifetime and call effects before admitting native operations. Keep unproved uses rejected. |
| Network and application evidence | At 1, 2, 4 and 8 processors, byte-identical stock and ordinary service binaries passed the live client. The JSON and xxHash stream and [TCP normalization](testdata/tcpbench) ran under all four profiles. Each profile decoded all bytes over 7,168 connections. Maximum sampled resident sizes in KiB were 9,656 stock, 9,452 ordinary, 476 optimized ownership and 520 debug ownership. | Run the checked HTTP service against the client under load. Establish sustained memory bounds and measure latency, throughput, CPU and build cost for equivalent work. The TCP sample alone establishes none of those release gates. |

**Checkpoint `1e06d70e`, Linux/amd64.** The [service](testdata/compat/httpservice)
still fails to build with ownership. The compiler, driver and linker now
accept the actual `internal/runtime/sys` and `crypto/internal/boring/sig`
inputs. Six packages previously stopped the build. The four remaining
diagnostics below agree with and without cgo, both optimized and with
`-gcflags='all=-N -l'`. Further blockers can emerge after these compile.

| Boundary | Evidence | Exit criterion |
| --- | --- | --- |
| Native code | [A linked program](assembly_linux_amd64_test.go) calls the original ABI0 marker with the expected live symbols. Empty assembler output adds no text. Invalid signatures, inserted instructions, altered metadata and mismatched archives fail. | Prove input, output and startup effects for the processor probes in `internal/cpu`. Check ordinary CPU selection under the same settings. |
| Representation | `internal/abi` requires function addresses and unsafe layout operations. The entropy dependency requires a pointer conversion. | Resolve metadata uses without exposing addresses. Verify representation, provenance, lifetime and access for each executed conversion. |
| Method effects | `crypto` retains a string method reference without a checked calling convention. The API panel still passes 14 of 17. Formatting, IP address parsing and HTTP remain open. | Resolve reachable method bodies and their effects across the import graph, including exceptional paths. Run the original APIs without substitutes. |
| Applications | Stock and ordinary builds of the service matched byte for byte and passed the live client at 1, 2, 4 and 8 processors. The JSON and xxHash stream ran under stock, ordinary and both ownership profiles at all four settings. Targeted cache, descriptor, TCP, linker and compiler tests passed. | Run both checked HTTP profiles against the same client. Verify cancellation, connection reuse, error responses, deadlines, concurrent state and shutdown under sustained load, with bounded memory and measured stock comparisons. |

**Checkpoint `cd02b422`, Linux/amd64.** The standard HTTP service still
fails to build in ownership mode. The optimized and debug profiles with
cgo on and off agree on the following boundaries.

| Area | Verified behavior | Remaining work |
| --- | --- | --- |
| Layouts and borrows | The upstream `internal/unsafeheader` and slice overlap packages build. Both overlap predicates agreed with an independent set intersection model on 53,361 pairs of windows for each of two loop formulations. Stock, ordinary, optimized and debug builds agreed. | Prove representation and alignment for typed memory access. Raw pointer conversion still blocks `internal/abi` and `crypto/internal/entropy/v1.0.0`. |
| Clock and runtime | The [signed clock](RUNTIME.md#sleep-and-cancellation) reads the checked monotonic clock in both profiles. Invalid link targets, bodies, signatures and extra imports of linked code fail. | Verify the required assembly entry points and startup effects in `internal/cpu`, `internal/runtime/sys` and `crypto/internal/boring/sig`. |
| Dispatch and imports | The [source and IR checks](CHECKING.md#comparing-addresses-without-retaining-pointers) also apply to regular imports. The API panel remains at 14 of 17. | `crypto` still fails on a method call. Formatting needs dynamic reflection, and IP address parsing needs canonical identities. Verify the actual listener, transport and handler graph through shutdown. |
| Applications | Ordinary and stock service binaries matched byte for byte and passed the live HTTP client on 1, 2, 4 and 8 processors. The JSON and xxHash stream passed all four build profiles on the same processor counts. | Require the full HTTP client to pass against both ownership profiles, with bounded connection and memory use. |
| Safety and targets | Address misuse, stale windows, descriptor tests and lifetime ledgers passed. Also ran directed fuzzing of slice order, cursor order and window bounds. ARM64 passed analysis checks under QEMU. | Native execution outside Linux/amd64, independent full-program safety evidence and final review remain open. |

The [TCP normalization workload](testdata/tcpbench/normalize.go) checked
7,168 connections per profile across 1, 2, 4 and 8 processors. The table
uses five additional trials in randomized order with four processors,
12 clients and 4,096 connections per trial. Rates, process CPU and
latency percentiles are medians. RSS and descriptor counts are live
samples. This workload uses the syscall interface and does not measure
HTTP throughput.

| Build | Connections/s | CPU ms | p50 ms | p95 ms | p99 ms | RSS KiB | Peak sampled FDs |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 4,168 | 722.56 | 2.224 | 5.091 | 8.367 | 5,480–9,556 | 7 |
| Ordinary | 4,557 | 708.44 | 2.156 | 4.677 | 6.380 | 5,488–9,372 | 7 |
| Ownership | 4,337 | 889.65 | 2.306 | 4.795 | 9.139 | 396–472 | 4 |
| Debug | 3,590 | 1322.49 | 2.423 | 7.183 | 15.572 | 396–532 | 4 |

Median process CPU was 23% higher than stock, and p99 latency rose 9%.
The stock and ordinary binaries were identical, yet their throughput
medians differed by more than the observed 4% ownership advantage.
Leave the performance gate open and repeat on independent hosts.

**Checkpoint `0860c598`, Linux/amd64.** The standard HTTP service
still stops in the same eight packages listed below in both ownership
profiles with cgo on and off. Stock Go 1.27.5 and ordinary builds
remained byte-identical and passed the HTTP client on 1, 2, 4 and 8
processors. The API panel is unchanged at 14 of 17. Formatting, IP
address parsing and HTTP remain open.

| Boundary | Demonstrated | Remaining work |
| --- | --- | --- |
| Launch and shutdown | A [final conditional](RUNTIME.md#guarding-a-final-group-of-launches) can start workers after a successful type assertion. Tests cover opposite arms, nesting, deferred cleanup and skipped launches. | Establish compatible channel and capture lifetimes across joins with subsequent work and launches on both arms. |
| I/O | The [UDP collector](testdata/udpcollect/main.go) sets nonblocking mode, waits on epoll for socket and shutdown events, validates JSON and emits JSON receipts. Separate socket tests passed on IPv4 and IPv6 with concurrent senders. | Generalize cancellation and deadlines across outstanding operations. Prove descriptor retirement, reuse, connection pooling and network API compatibility. |
| Memory | The [datagram ledger](datagram_linux_amd64_test.go) recorded one 64-byte acquisition and release across 128 sends in each checked profile. Saved comparisons guard slicing even when a receive reports the full size of a truncated packet. | Verify asynchronous buffer retention and shared lifetimes. This evidence covers synchronous loans. |
| Safety | Compiler tests reject stale bounds, conflicting launches and unverified descriptor commands. Link tests reject altered kernel arguments. Selected compiler checks also passed under ARM64 emulation. | Extend independent verification to the full server and native targets. |

Eight loopback senders each submit one datagram per batch. The driver
checks the port, original size, truncation and JSON validity of each
receipt before submitting the next batch. Workloads include empty,
malformed, exact-fit and oversized messages up to 64,000 bytes.
Each mode processed 47,104 datagrams, including five randomized-order
runs of 8,192 messages with GOMAXPROCS=4. The table summarizes those
five runs per mode. Times are in milliseconds. CPU covers the server
process. Latency covers a batch of eight including client work. Rates
and times are medians of run statistics. RSS is the sampled range,
descriptors and threads the largest sampled counts.

| Mode | Datagrams/s | CPU ms | Batch p50 | Batch p99 | RSS KiB | FDs | Threads |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 136,195 | 27.24 | 0.043 | 0.228 | 3,260–4,596 | 6 | 5 |
| Ordinary | 141,559 | 24.09 | 0.047 | 0.178 | 3,264–4,584 | 6 | 5 |
| Ownership | 144,926 | 18.02 | 0.048 | 0.173 | 196–200 | 5 | 1 |
| Debug | 139,167 | 20.78 | 0.045 | 0.151 | 212–216 | 5 | 1 |

The collector used less CPU time and sampled memory than stock on
this shared host. Median batch latency increased. The TCP throughput
and CPU regression at `90fc18c4` remains open. A single receiving
worker cannot demonstrate parallel HTTP serving. Reproduce the
protocol and shutdown checks with
`go test -count=1 -run '^TestDatagram' cmd/compile/internal/ownership`.

**Checkpoint `90fc18c4`, Linux/amd64.** The HTTP build now gets
through the unmodified standard `path.Clean` implementation. Both
ownership profiles with cgo on and off report eight blocking packages,
down from nine at `41539ff0`. These are the first visible failures.
The standard server still has no checked executable.

| Application boundary | Evidence | Exit criterion |
| --- | --- | --- |
| Standard HTTP service | Stock and ordinary executables matched byte for byte and passed the client tests with 1, 2, 4 and 8 processors. | Verify the checked server on real sockets with concurrent JSON requests, synchronized updates, cancellation, deadlines, connection reuse, failures and graceful shutdown. Bound memory and descriptors across repeated runs. |
| Library calls | 14 of 17 API examples still match ordinary Go. Formatting reaches dynamic reflection, and address parsing requires shared identity in `unique`. HTTP reports `internal/abi`, `internal/cpu`, `internal/runtime/sys`, `internal/unsafeheader`, `crypto` and three internal crypto packages. | Validate dynamic dispatch, identity and retirement, unsafe operations, native calls, assembly and initialization across these dependencies. |
| Request paths | Cleaning, splitting and extracting a directory, base or extension pass directly. `path.Join` still fails on a reservation computed across a variadic input. | Check aggregate size arithmetic and capacity, including overflow and failure propagation, before accepting those reservations. |
| Concurrent I/O | The [normalization service](testdata/tcpbench/normalize.go) reads across buffer boundaries, cleans URL paths and writes JSON strings. The [drain test](workerfile_linux_amd64_test.go) holds connections open across listener shutdown. The [third-party workload](testdata/compat/observed.go) passes at four processor settings. | Extend this evidence to the HTTP protocol, parallel service execution, growing stacks and cancellation during I/O. |

The [scan analysis](CHECKING.md#checking-scans-across-branches)
checks access bounds and worker progress independently. A [model](orderprogress_internal_test.go)
compares admitted scan conditions with every byte and checks loop
ranks against 625 concrete transition tables. The [path tests](cursorzone_test.go)
check the 9,841 paths through length eight over slash, dot and one
ordinary byte, plus longer examples and malformed UTF-8. Cleaning
the result a second time must leave it unchanged.

Nineteen selected programs matched stock in both ownership profiles,
including 16,384 generated arbitrary-byte inputs. Ordinary executables
matched stock, and the checked executables lacked the four inspected
GC and allocation symbols. Both profiles rejected 18 negative programs.
Eight development fuzz runs and selected ARM64 compiler tests under
QEMU supplement these checks. Native ARM64 execution remains open.

Each profile served 7,168 TCP connections across four processor
settings with 12 clients. The client compared each JSON reply with
a separate path normalization implementation. After those checks ended, each profile ran five more times in
randomized order with 4,096 connections and `GOMAXPROCS=4` per run.
The table shows medians of the per-run measurements, the full
sampled RSS range and the maximum sampled descriptor count.
The processor setting alone cannot establish multicore execution.

| Mode | Connections/s | p50 ms | p95 ms | p99 ms | CPU ms | Sampled RSS KiB | Peak sampled descriptors |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 4,736 | 2.082 | 4.24 | 5.557 | 669.93 | 5,448–9,596 | 7 |
| Ordinary | 4,320 | 2.125 | 4.708 | 7.886 | 746.41 | 5,456–9,368 | 7 |
| Ownership | 4,025 | 2.187 | 5.489 | 11.187 | 1017.94 | 384–488 | 4 |
| Debug | 4,385 | 2.122 | 4.972 | 11.268 | 996.22 | 384–528 | 4 |

```sh
python3 testdata/tcpbench/measure.py --handlers --normalize --snapshots --procs 4 --clients 12 --connections 4096 --rounds 5 --seed 727
GOMAXPROCS=2 CGO_ENABLED=0 python3 testdata/bench/measure.py "$GOROOT/bin/go" --stock-go "$STOCK/bin/go" --workload cleanpaths --samples 12
```

The [local benchmark](testdata/bench/cleanpaths/main.go) cleans
65,536 paths per process. The [allocation trace](cursorzone_linux_amd64_test.go)
recorded 114,688 acquisitions and releases per checked profile with
five objects and 117 payload bytes live at peak.

| Mode | Elapsed ms | p95 ms | CPU ms | Paths/s | Sampled peak KiB | Compile ms | Link ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 8.22 | 24.17 | 8.89 | 7,969,720 | 5,024 | 9.00 | 69.02 |
| Ordinary | 8.74 | 14.80 | 8.76 | 7,500,639 | 5,048 | 9.14 | 75.97 |
| Ownership | 5.52 | 10.30 | 5.25 | 11,875,764 | 46 | 8.83 | 35.46 |

Figures for the local workload are medians except p95. On this
host ownership ran the local workload faster and used less sampled
resident memory in both workloads. The concurrent service handled
15% fewer connections per second, used 52% more CPU time per fixed
batch and had roughly twice the p99 latency of stock Go. Investigate
scheduling and I/O before drawing conclusions about HTTP performance.
Short processes can exit between memory samples. The allocation trace
measures live payload bytes separately.

**Checkpoint `41539ff0`, Linux/amd64.** The standard HTTP service
still fails to build with `-ownership`. The same nine packages as
at `80aa4ab6` report errors with both compiler profiles and cgo
on or off. Counting only the first failing packages understates
the remaining work.

| Boundary | Evidence | Exit criterion |
| --- | --- | --- |
| HTTP | The ordinary service matched stock byte for byte. Both passed the socket tests with 1, 2, 4 and 8 processors. | Run both ownership profiles with concurrent JSON requests, synchronized updates, deadlines, cancellation, errors, reuse and graceful shutdown. Bound live storage and descriptors across many cycles. |
| Request paths | The compiler accepts the record and method bodies in `path`. Two capacity diagnostics remain at lines 39 and 85 of path.go. | Prove bounds across separator insertion, backtracking and multiple writes per step. Check the unmodified package against stock, including malformed input. |
| Applications | 14 of 17 API probes agreed with ordinary Go. `fmt` still needs dynamic reflection in `internal/fmtsort`. `net/netip` needs canonical identity across concurrent interning. The HTTP build reaches unchecked assembly, linkname and unsafe operations. | Establish allocation, alias, synchronization and retirement contracts through those dependencies. Preserve initialization and reject unverified calls. |
| Transport | The separate [TCP workload](testdata/tcpbench/digest.go) matched sent and decoded bytes across 7,168 connections per profile. The [third-party workload](testdata/compat/observed.go) passed at all four processor settings. | Repeat with the actual HTTP server under sustained load and fault injection. |

[Private buffer analysis](CHECKING.md#filtering-into-a-private-buffer)
preserves the initial range length across key reassignment and tracks
the output position through skipped writes. A record can borrow text
until a change requires private storage. For 98,304 calls to the
[field workload](testdata/bench/fieldspace/main.go) each checked
profile acquired and released 163,840 allocations, peaking at four
live objects and 126 payload bytes. The [trace](cursorcompact_linux_amd64_test.go)
measures this workload's tracked allocations. Whole-process memory
and server lifetimes require separate measurements.

Both profiles matched stock on 56 selected programs and rejected
18 negative programs. The ordinary binaries matched stock and
the checked binaries lacked the four inspected collector and
allocation symbols. The [concrete model](cursorcompact_internal_test.go)
checks inferred bounds under 200 combinations of updates and resets.
The [integration tests](cursorcompact_test.go) include 120 inputs
across a package boundary. Eight short fuzz runs during development
and selected compiler checks under ARM64 emulation supplement that
evidence. Native execution on ARM64 remains open.

Each process performs 98,304 field transformations.

```sh
GOMAXPROCS=2 CGO_ENABLED=0 python3 testdata/bench/measure.py "$GOROOT/bin/go" --stock-go "$STOCK/bin/go" --workload fieldspace --samples 12
```

| Mode | Elapsed ms | p95 ms | CPU ms | Fields/s | Sampled peak KiB | Compile ms | Link ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 12.47 | 22.81 | 13.09 | 7,881,717 | 5,984 | 11.41 | 76.06 |
| Ordinary | 12.87 | 24.08 | 13.72 | 7,638,392 | 6,086 | 11.34 | 73.74 |
| Ownership | 9.43 | 14.75 | 9.20 | 10,420,489 | 44 | 14.98 | 34.05 |

Figures are medians except p95. The ownership compiler took 3.57 ms
longer than stock. The checked executable finished 3.04 ms sooner
and linked faster. Compiler work includes method projection and the
additional flow analysis. Isolate their costs with profiles before
attributing the difference. All 12 RSS samples observed each mode,
but short processes make peak sampling sensitive to timing. This
comparison covers three fixed strings. Measure variable inputs and
sustained workloads on a dedicated host before deciding the performance
gate.

**Checkpoint `80aa4ab6`, Linux/amd64.** The HTTP service still fails to
build under `-ownership`. Both compiler profiles with cgo on and off
now pass the `container/list` dependency. Nine packages report errors
in each build, down from ten at `fc6f558a`. These are the first
visible failures, not a complete inventory of dependencies.

| Application boundary | Evidence | What still has to work |
| --- | --- | --- |
| Standard service | The ordinary build matched stock byte for byte and both passed the socket suite with 1, 2, 4 and 8 processors. | Run the actual ownership binaries under load with concurrent JSON requests, synchronized state, deadlines, cancellation, connection reuse, errors, shutdown and bounded memory. |
| Networking and identity | 14 of 17 small API examples agreed with ordinary Go, including the list example. `net/netip` needs `unique`, whose interning uses runtime type information and weak pointers. | Preserve canonical identity under concurrent lookup and deterministic retirement. Validate address parsing, zones, comparisons and long-lived connections. |
| Libraries | `fmt` reaches unsupported reflection in `internal/fmtsort`. HTTP still reaches `path`, `crypto`, three internal crypto packages, `internal/abi`, `internal/cpu`, `internal/runtime/sys` and `internal/unsafeheader`. | Establish checked reflection, conditional buffer ownership, method effects and native call contracts. Preserve all initialization effects and reject unverified code. |
| Separate [TCP service](testdata/tcpbench/digest.go) | Each of four profiles completed 7,168 connections with matching byte counts. The [third-party workload](testdata/compat/observed.go) also passed at all four processor settings. | These results do not validate the HTTP protocol or long-running server lifetimes. |

The [closed graph analysis](CHECKING.md#projecting-a-closed-graph)
preserves links through calls and value copies when the complete
topology is known. The [queue workload](testdata/bench/graphqueue/main.go)
uses unmodified standard list operations. The [ledger](graphplace_linux_amd64_test.go)
recorded no heap events across 16,384 dispatches in either profile.
Dynamic membership, concurrent mutation and escaping graphs still
require a proof of alias lifetimes, synchronization and final release.

Both ownership profiles agreed with stock on 17 direct programs and
16 generated programs with 40 operations each. The ordinary binaries
matched stock and the checked binaries lacked the four inspected GC
and allocation symbols. Six negative programs failed in both profiles.
These checks complement the [sequence model](graphplace_test.go),
[copy fuzzer](graphvalue_internal_test.go), eight focused fuzz runs
and selected ARM64 compiler tests under QEMU. They do not establish
whole-program safety or native ARM64 runtime support.

The following command measures 16,384 short queue operations per process.

```sh
GOMAXPROCS=2 CGO_ENABLED=0 python3 testdata/bench/measure.py "$GOROOT/bin/go" --stock-go "$STOCK/bin/go" --workload graphqueue --samples 12
```

| Mode | Elapsed ms | p95 ms | CPU ms | Dispatches/s | Sampled peak KiB | Compile ms | Link ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 4.67 | 7.41 | 4.68 | 3,507,958 | 5,132 | 13.96 | 84.43 |
| Ordinary | 5.22 | 8.21 | 4.98 | 3,140,459 | 5,162 | 12.51 | 78.85 |
| Ownership | 0.42 | 0.79 | 0.20 | 39,432,864 | insufficient samples | 10.38 | 35.98 |

Figures are medians except p95. This fixed topology lets the compiler
eliminate all node storage. Process startup matters for this short
run. The sampler observed only 6 of 12 checked runs, too few for a
reliable peak RSS median. The regression suite ran concurrently.
The results do not predict server performance. Repeat on a dedicated
host with dynamic workloads before drawing production conclusions.

**Checkpoint `fc6f558a`, Linux/amd64.** The [buffered transfer](testdata/bench/buffertransfer/main.go)
uses `bufio.NewReadWriter`, reads and writes a leading byte, flushes the
writer, then forwards the remaining bytes with `WriteTo`. The
[constructor proof](recordbundle.go) preserves the original field
identities. [Dispatch tests](recordprotocol_test.go) check that a
source offering `io.WriterTo` wins when the destination also implements
`io.ReaderFrom`. They exercise the destination alone, a plain transfer
to EOF, partial consumption, short writes and short-circuiting.
The short-write and plain fallback tests use recovery handlers.

The [paired buffer ledger](recordprotocol_linux_amd64_test.go) observed
64 releases of each buffer across 64 iterations, with two buffers and
262,147 payload bytes live at peak. No generations remained in either
profile. Among 30 local programs accepted with optimization, 30 matched
stock output and 29 also matched with optimizations and inlining off.
The debug build of a plain `Writer.ReadFrom` with recovery still needed
`runtime.panicBounds` and failed to link. Ordinary binaries matched
stock byte for byte. The checked executables passed symbol checks for
GC start, background marking, mark completion and `mallocgc`. Eight
focused fuzz targets and selected ARM64 checks under QEMU covered
reachability, dispatch and lifetime analysis. Whole-program safety,
general bounds handling and native portability remain open.

The standard [HTTP service](testdata/compat/httpservice) still fails to
build in ownership mode. All four builds, optimized and debug with cgo
on and off, progressed past `bufio` and stopped in ten other packages.
The API panel remains at 13 of 17. Remaining failures involve
`internal/fmtsort` reflection, `internal/abi` in the `net/netip` graph,
shared links in `container/list`, and the HTTP graph including `path`,
assembly, unsafe dependencies and platform calls. A mutable cached
interface assertion in `Writer.WriteString`, a buffered reader passed
to `io.Copy` and returned views still require broader lifetime proofs.
Close the gate only after the actual service runs under concurrent
load with JSON, shared state, errors, deadlines, cancellation,
connection reuse, shutdown and bounded memory.

The stock and ordinary service binaries were identical and passed the
socket tests at 1, 2, 4 and 8 processors. The separate [TCP workload](testdata/tcpbench/digest.go)
processed 7,168 connections in each of four profiles. Its checked
builds exercised buffered input and JSON with third-party code.
Only the stock and ordinary binaries ran the standard HTTP workload.

The following command measures 32,768 in-memory transfers per process.

```sh
GOMAXPROCS=2 CGO_ENABLED=0 python3 testdata/bench/measure.py "$GOROOT/bin/go" --stock-go "$STOCK/bin/go" --workload buffertransfer --samples 12
```

| Mode | Elapsed ms | p95 ms | CPU ms | Transfers/s | Sampled peak KiB | Compile ms | Link ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 61.61 | 77.69 | 74.08 | 531,898 | 9,196 | 14.84 | 87.60 |
| Ordinary | 64.26 | 117.20 | 85.87 | 509,945 | 8,260 | 11.50 | 85.76 |
| Ownership | 3.79 | 7.82 | 3.49 | 8,635,658 | 60 | 24.00 | 38.82 |

Figures are medians except p95. The checked program used less CPU and
took longer to compile on this workload. It processes fixed input with
verified local storage. Separate RSS samples can miss short peaks.
Concurrent validation shared the host and the ordinary and stock
timings varied despite identical binaries. Repeat on an isolated host
before drawing performance conclusions about production workloads.

**Checkpoint `7a969e35`, Linux/amd64.** The [request-line workload](testdata/bench/bufferrebind/main.go)
reads two different inputs with the same standard buffered reader. It
checks the second line with unread bytes from the first input still in
the buffer at reset. [Reader and writer tests](recordrebind_test.go)
cover self-reset, zero values, retention of a non-nil empty buffer,
argument evaluation and the distinction between keeping and discarding
pending data. [Mixed declarations](collectionresult_linux_amd64_test.go)
can update a scalar or error after a call returns.

The [allocation ledger](recordrebind_linux_amd64_test.go) counted 64
buffer allocations and 64 releases, with one 131,073-byte buffer live
at peak. In a separate run a saved interface still mutated the old
receiver after replacement. Both receivers were released once per
iteration, with 128 releases and 16 live payload bytes at peak. Both
checks passed with and without optimization. Local differential runs
matched stock output in both checked profiles for 61 accepted programs.
The ordinary binaries matched stock byte for byte. Symbol checks found
no GC start, mark worker, mark completion or mallocgc in those checked
binaries. These samples leave whole-program verification open.

The [TCP receipt service](testdata/tcpbench/digest.go) processed 7,168
connections in each profile across 1, 2, 4 and 8 logical processors.
The API panel still passes 13 of 17. Stock and ordinary Go passed
the [HTTP service](testdata/compat/httpservice) socket tests at each
processor count. Optimized and debug checked builds with cgo on and
off still stop in 11 packages. The first `bufio` failure moved from
`Reader.Reset` to `Reader.WriteTo`. Standalone calls, forwarding through `io.Copy` and
copying after a partial read all stop there. The reciprocal
`Writer.ReadFrom` path stops at `Flush` in its loop. The next dispatch proof must retain
the optional writer and reader methods in Go order, preserve partial
writes and account for loans through every refill. A returned
`ReadSlice` view across successive readers still lacks a lifetime proof.
Other open gates include reflection in `internal/fmtsort`, unsafe ABI
dependencies of `net/netip`, shared links in `container/list`, path
processing, platform code and cryptographic package dependencies.
Close the HTTP gate only with the actual concurrent service, including
cancellation, deadlines, connection reuse and graceful shutdown.

The benchmark processes 65,536 request lines per process. Run it with
the checkout and the matching stock installation.

```sh
GOMAXPROCS=2 CGO_ENABLED=0 python3 testdata/bench/measure.py "$GOROOT/bin/go" --stock-go "$STOCK/bin/go" --workload bufferrebind --samples 12
```

| Mode | Elapsed ms | p95 ms | CPU ms | Lines/s | Sampled peak KiB | Compile ms | Link ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 69.17 | 111.12 | 67.82 | 947,487 | 16,636 | 16.63 | 128.71 |
| Ordinary | 77.30 | 99.19 | 62.81 | 847,815 | 12,996 | 13.13 | 111.49 |
| Ownership | 8.47 | 24.58 | 7.24 | 7,736,566 | 72 | 49.25 | 55.47 |

Figures are medians except p95. Timings include process startup.
Separate RSS samples can miss short peaks. Concurrent validation
shared the host. Checked execution took less CPU here, while the
compiler took longer. These figures do not predict HTTP latency or
establish a general performance gain.

**Checkpoint `739aecd0`, Linux/amd64.** [Private receiver buffers](CHECKING.md#replacing-a-buffer-through-a-method)
now use the caller's field lifetimes for allocation, growth, copying,
replacement and returned views. An imported constructor can also store
a direct function in a field. The compiler resolves it before checking
tuple results, including a view of a typed nil slice.

The [ledger](buffermethod_linux_amd64_test.go) observed 257 allocations
and releases during conditional growth. At most two arrays were live
at once, totaling 18,513 requested bytes at peak. The separate invalid
size, normal return and recovered panic workload balanced all 160
allocations. Both checks passed with optimization enabled and disabled.
A local differential run compared 54 accepted programs with stock Go.
Both checked profiles matched stock output, and ordinary binaries
matched stock byte for byte. Inspection found no GC start, mark worker,
mark completion or mallocgc symbols in the checked binaries. The sample
does not establish GC independence for other programs. Unproved bounds,
retained aliases and capacity observations still block programs.

The [TCP receipt service](testdata/tcpbench/digest.go) handled 7,168
connections per profile with 1, 2, 4 and 8 logical processors. The API
panel remains at 13 of 17. The [HTTP service](testdata/compat/httpservice)
passed the socket tests under stock and ordinary Go at each processor
count. Checked builds with cgo on and off still stop in the same 11
packages. The scanner probe now reaches caller analysis, where token
loans across refill, allocation limits and exceptional exits remain
open. The full HTTP dependency graph stops in `bufio.Reader.Reset`
at the call that replaces the record. The same failure occurs for a
zero reader, an initialized reader with a new source and a self-reset.
Stock and ordinary Go both read bytes 97 and 98 without error in all
three programs. The next check must distinguish receiver identity before
any store, preserve the live buffer when it is reused and retire displaced
fields only after all arguments succeed. Closing the gate requires the
actual HTTP workload, including deadlines and shutdown.

The [growth benchmark](testdata/bench/bufferresize/main.go) replaces
the array 6,576 times per process. Run the following from this directory
with the checkout and stock installation paths set.

```sh
GOMAXPROCS=2 CGO_ENABLED=0 python3 testdata/bench/measure.py "$GOROOT/bin/go" --stock-go "$STOCK/bin/go" --workload bufferresize --samples 12
```

| Profile | Median ms | p95 ms | Median CPU ms | Sampled peak KiB | Replacements/s | Compile ms | Link ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| stock | 35.38 | 120.26 | 47.07 | 6872.0 | 185869 | 9.26 | 75.9 |
| ordinary | 34.06 | 423.9 | 47.08 | 6980.0 | 193076 | 8.59 | 79.05 |
| ownership | 8.51 | 16.38 | 8.25 | 228.0 | 772805 | 10.37 | 31.71 |

The checked executable used less CPU time and sampled resident memory on
this fixed growth schedule. Compilation took longer. The ordinary and
stock executables were identical, yet their p95 times differed sharply.
With twelve samples the p95 is the maximum. Treat these as noisy local
process timings, including startup, and keep the HTTP performance gate
open. RSS sampling ran separately from timing.

The focused regressions, allocation traces and five local fuzz targets
passed. ARM64 emulation covered compiler proofs and seed cases only.
Native ARM64 execution, full CI and the independent review remain open.

**Checkpoint `fb9add75`, Linux/amd64.** [Argument origins](../../../go/internal/load/ownershiparguments.go)
at `e25eab1d` keep a third-party checksum package's unrelated writer
out of programs that supply their own writer. The [stream processor](testdata/compat/logdigest/main.go)
now emits results with `json.NewEncoder`. Seven programs combining the
checksum module with encoders or `io.Copy` agreed across stock Go 1.27.5,
ordinary and both ownership profiles. The loader tests check that
changing the writer brings its body and imports back into the archive.
An unresolved receiver, including a shared factory result, still
requires the broader set of methods.

The [TCP service](testdata/tcpbench/digest.go) validates batches of JSON
lines and returns counts and a checksum on half-close. The independent
[client](testdata/tcpbench/measure.py) compares every receipt against
libxxhash. Per profile, 7,168 loopback connections ran at GOMAXPROCS
1, 2, 4 and 8 with 12 clients. The server starts a handler per connection
and publishes shared counters. In 36 shutdown trials, input cancellation
began with 16 accepted, incomplete batches. Every handler finished its
response and the server reported the expected total before exit.

The [benchmark instructions](COMPATIBILITY.md#method-selection-across-packages)
include five randomized warm rebuilds. Median throughput was 3,482
connections/s stock and 3,397 optimized. Median build times were 232
and 211 ms. A second series used the existing binaries for nine rounds
with eight clients and 1,024 connections per round. The table shows
medians of the per-round results and the largest RSS sample.

| Profile | Connections/s | Server CPU ms | p50 ms | p99 ms | RSS KiB |
|---|---:|---:|---:|---:|---:|
| Stock | 3,098 | 204.44 | 1.745 | 6.609 | 9,260 |
| Ordinary | 3,252 | 196.06 | 1.674 | 5.183 | 9,448 |
| Ownership | 3,571 | 139.55 | 1.720 | 4.474 | 648 |
| Debug ownership | 3,440 | 190.47 | 1.685 | 5.057 | 776 |

The ordinary and stock executables were byte-identical. The throughput
ordering changed between series. Client work and scheduling noise
prevent a general speed claim. Both ownership binaries had the ownership
entry point and no `mallocgc`, `gcStart` or `gcBgMarkWorker` symbol.

**HTTP remains open.** These are TCP batches. The standard service
passed its client on stock and ordinary builds. All four ownership
builds still stopped in eleven packages. The API panel stayed at 13/17.
Required next proofs include buffer replacement with live views in
`bufio` and `path`, shared links, dynamic reflection and runtime-backed
identity in `unique` for `net/netip`. Recheck cancellation, deadlines,
connection reuse and shutdown through the actual HTTP server.

**Checkpoint `fc14e06f`, Linux/amd64.** [logdigest](testdata/compat/logdigest/README.md)
reads JSON lines from a pipe, splits records through a named
`bufio.SplitFunc`, validates with `encoding/json` and sums
`xxhash.Sum64` over valid records. It emits the counts and checksum
using `strconv`. The [stock oracle](testdata/compat/logdigest/main_test.go)
uses `bufio.Scanner` and `json.Encoder`. Those two APIs remain open
for the ownership executable.

* The stock, ordinary and both ownership builds matched the oracle on
  empty and invalid input, CRLF, missing final newlines, read errors,
  reader boundaries and records up to 1 MiB plus framing. Both ownership
  binaries used the ownership entry point and had no `runtime.mallocgc`,
  `gcStart` or `gcBgMarkWorker` symbol. This check covers those binaries.
* With a fixed mix of short records, each run returned 1,048,576 valid
  and 1,048,576 invalid records and the same checksum. Six RSS samples
  per run from 65,536 to 2,097,152 records stayed at 100 KiB optimized
  and 128 or 132 KiB debug across two trials. This tests retention over
  time at fixed record sizes. Peak usage can still depend on record size.
* After concurrent builds finished, median throughput across five
  seven-operation runs of `BenchmarkStream` was 22.36 MB/s stock,
  118.42 optimized and 48.96 debug. Each operation includes process
  startup and a pipe carrying 835,584 bytes. A separate seven-sample
  run measured median child CPU times of 39.08, 8.97 and 21.76 ms
  respectively. The host was noisy. A run concurrent with other builds
  measured 14.97 MB/s stock and 13.59 optimized. No general speedup or
  HTTP performance conclusion follows.
* A differential corpus of 216 calls varied the target, storage path,
  EOF and input. All four profiles agreed, including mutations through
  the original slice. The ordinary and stock executables were identical.
  Focused tests covered ambiguous targets, uninitialized fields, escaping
  borrows and delayed calls. Fuzzing covered target selection against
  `go/types`, guarded loans, tuple summaries, field moves and evaluation
  order. Emulated ARM64 ran receiver proofs only.
* The application panel remains at 13/17. Formatting, address parsing,
  lists and HTTP still fail. Stock and ordinary HTTP binaries matched
  byte for byte and passed the service client at GOMAXPROCS 1, 2, 4 and
  8. Both ownership profiles stopped in the same eleven packages with
  cgo on and off. `Scanner.Scan` still needs a token loan across refill,
  growth and exceptional control flow. Record replacement in `path`,
  linked structures, dynamic dispatch and runtime boundaries remain
  open. The HTTP gate requires the same service client to pass against
  the ownership executable on real connections.

**Checkpoint `594e5f68`, Linux/amd64.** [Stateful calls](CHECKING.md#stateful-calls-in-conditions)
can now control loops, take part in arithmetic and update a record
on a short-circuit edge. A checked call can store through a buffer
field after an integer conversion. The caller still has to prove each
store is in bounds. The [interactive service](testdata/tcpbench/lines.go)
flushes buffered replies before waiting for input on an open socket.

* Stock, ordinary, optimized ownership and debug ownership builds
  produced the same results for 120 generated compositions of calls,
  branches, tuple assignments and loop tests. Stock and ordinary
  binaries matched byte for byte. [Rejection tests](recordoperand_test.go)
  covered retained addresses, stale error tests, captures, indirect
  calls and invalid stores. Three short fuzz runs checked operand
  order, temporary calls and record retirement. The first draft lost
  a buffer proof in four tests. Keeping pure queries in guards restored
  those proofs and the broader record and I/O checks passed.
* All twelve [shutdown workloads](workerfile_linux_amd64_test.go)
  passed at 1 and 4 processors in ordinary and both ownership builds.
  In a separate run each profile handled 7,168 connections with 12
  clients across 1, 2, 4 and 8 processors. Clients waited for 50,176
  complete replies before half-closing and checked 7,168 final
  fragments, covering 2,095,784 bytes. Checked builds sampled four
  descriptors and 256–316 KiB RSS. Both used the ownership handoff
  entry and lacked GC allocator, startup, write barrier and mark worker
  symbols.
* With four processors, median connection time in the load run fell
  from 48.13 to 6.61 ms in ownership and 47.09 to 5.65 ms in stock
  after enabling TCP_NODELAY as on a new Go TCP connection. This is a
  socket setting shared by all profiles. Load trials ran concurrently
  with other validation. The separate benchmark below compares the
  same socket setting across profiles.
* The [HTTP service](testdata/compat/httpservice) still passes only
  in stock and byte-identical ordinary builds. Both ownership profiles
  stop in 11 packages with either cgo setting. MIME scanning still
  needs safe callback results and token views over resizable storage.
  Path buffers, recursive graphs, assembly and ABI dependencies, actual
  `net.Listen` integration, handler dispatch and cancellation remain
  open. The API panel stayed at 13/17. The [dependency service](testdata/compat/observed.go)
  passed at all four processor settings in all four profiles.

Reproduce with [measure.py](testdata/tcpbench/measure.py)
`--interactive --handlers --snapshots --rounds 7 --procs 4 --clients 8 --rebuild`.
Medians cover seven rounds of 1,024 connections each. Latency covers
seven request/reply exchanges and the final half-close. RSS is the
highest sample per round. Builds use a warm cache.

| Profile | CPU ms | Connections/s | p99 ms | RSS KiB | Build ms |
| --- | ---: | ---: | ---: | ---: | ---: |
| Stock | 258.62 | 2,075 | 7.67 | 3,216 | 145.19 |
| Ordinary | 256.84 | 2,008 | 7.70 | 3,152 | 165.44 |
| Ownership | 286.91 | 1,970 | 9.31 | 284 | 175.59 |
| Debug | 292.11 | 1,984 | 10.04 | 288 | 141.07 |

The benchmark and load binaries differed only in the order of build
tags recorded in their metadata. Compared with stock, ownership used
about 11% more CPU and delivered 5% fewer connections per second.
Median sampled RSS fell 91%. Build time and p99 latency increased.
The extra CPU and latency need profiling under sustained load.
The snapshots do not establish an upper memory bound.

**Checkpoint `ea30c509`, Linux/amd64.** [Method selection](COMPATIBILITY.md#method-selection-across-packages)
now tracks declaring receivers from the loader through typed compilation.
For example, calling `strings.Builder.WriteRune` in a package that
imports `bufio` no longer requires `bufio.Writer.WriteRune`. Unknown
receivers keep conservative candidate sets.

* Four previously rejected programs ran with stock results in ordinary,
  optimized ownership and debug ownership builds. A comparison used
  the previous driver with the same compiler to isolate the selection
  change. [Negative tests](dependencyreceiver_test.go) still reject
  unsupported reachable methods. [Differential fuzzing](../../../go/internal/load/ownershipreceiver_test.go)
  checked precise selections against `go/types`. Body and result demand
  fuzzers, the build tool ownership script and the loader suite passed.
  Linux/arm64 under QEMU passed focused loader tests and seed cases.
  This checks the tool, leaving target runtime support open.
* The [Latin-1 service](testdata/tcpbench/latin1.go) converts buffered
  streams to UTF-8 JSON. In each of four profiles, 7,168 TCP connections
  delivered 2,350,092 bytes across 1, 2, 4 and 8 processors. Clients
  verified replies including all byte values, escapes and final partial
  lines. Ownership samples showed four descriptors and 376–460
  KiB RSS. Both checked binaries used the ownership handoff entry and
  lacked GC startup, barrier, mark worker and allocator symbols.
  All 11 [drain workloads](workerfile_linux_amd64_test.go) passed in
  ordinary and both checked modes at 1 and 4 processors.
* API coverage remains 13/17. The [third-party workload](testdata/compat/observed.go)
  ran in all four profiles at all four processor settings. The unchanged
  [HTTP service](testdata/compat/httpservice) passed in stock and
  byte-identical ordinary Go. Both ownership profiles still stop in 11
  packages with and without cgo. The unrelated writer diagnostic is gone.
  MIME initialization actually calls `Scanner.Scan`. Its reader, split
  callback and token views require safe transfers as buffers change.
  Shared graphs, path buffers, ABI and runtime dependencies also remain
  open. Require the complete service to pass before closing this gate.

Reproduce with [measure.py](testdata/tcpbench/measure.py)
`--latin1 --handlers --snapshots --rounds 7 --procs 4 --clients 8 --rebuild`.
Medians cover seven rounds of 1,024 connections per profile. RSS is
the highest sample per round. Builds use a warm cache.

| Profile | CPU ms | Connections/s | p99 ms | RSS KiB | Build ms |
| --- | ---: | ---: | ---: | ---: | ---: |
| Stock | 151.12 | 4,494 | 4.49 | 5,804 | 215.60 |
| Ordinary | 164.92 | 4,056 | 5.58 | 5,844 | 226.71 |
| Ownership | 263.10 | 3,737 | 4.92 | 424 | 171.20 |
| Debug | 263.21 | 3,787 | 5.95 | 424 | 180.39 |

Ownership used about 74% more CPU and served 17% fewer connections
per second than stock Go. Sampled RSS was lower. Even identical stock
and ordinary binaries varied. Profile buffer copying and scheduling
before attributing costs. Sustained bounds and performance remain open.

**Checkpoint `7d717ff8`, Linux/amd64.** The [telemetry service](testdata/tcpbench/telemetry.go)
uses [standard reflection queries](COMPATIBILITY.md#static-reflection)
across package boundaries to group network counters by unit. The
compiler checks all possible field accesses and propagates decoder
length requirements through calls that return records. The server
reads 16-byte frames with `bufio` and streams JSON totals.

* A separate [compiler test](reflection_test.go) covers immutable
  snapshots, operand order, short-circuiting, modified counters,
  invalid getters, captures and declaration-only archives. A generated
  differential corpus matched stock Go on 84 type descriptions and 171
  field reads in ordinary, optimized ownership and debug ownership
  builds. Three short fuzz runs exercised interface arguments, field
  summaries and slice bounds.
* In each of four profiles, 7,168 TCP connections delivered 856,576
  bytes at 1, 2, 4 and 8 processors. The client verified the exact
  replies for 50,176 complete frames, sums exceeding 32 bits and every
  trailing fragment length. Ownership snapshots showed four open
  descriptors and 256–316 KiB RSS. Both checked binaries used the
  ownership handoff entry. Symbol checks found no linked reflection
  functions, GC startup or GC allocator. All ten [drain workloads](workerfile_linux_amd64_test.go)
  passed in ordinary and both ownership builds at 1 and 4 processors.
* The 17-program API panel advanced from 12 to 13 stock matches with
  static reflection. Remaining stops include dynamic map ordering in
  `internal/fmtsort`, the ABI dependency of `net/netip`, linked owners
  in `container/list` and `net/http`. The [dependency workload](testdata/compat/observed.go)
  ran in all profiles at all four processor settings.
* The [standard HTTP service](testdata/compat/httpservice) passed on
  stock and byte-identical ordinary Go at all four processor settings.
  Both ownership builds stopped in 11 packages with and without cgo.
  The gate requires the unchanged service to run with concurrent
  handlers, shared state, JSON, cancellation, deadlines, connection
  management, errors and graceful shutdown. Resolve record transfers
  in `bufio`, path buffer lifetimes, recursive shared graphs and
  runtime, ABI and assembly dependencies before qualifying that path.

Reproduce the [network benchmark](testdata/tcpbench/measure.py) with
`--telemetry --handlers --snapshots --rounds 7 --procs 4 --clients 8 --rebuild`.
The table gives medians of seven 1,024-connection rounds. RSS is the
highest sample per round. Build times use a warm cache.

| Profile | CPU ms | Connections/s | p99 ms | RSS KiB | Build ms |
| --- | ---: | ---: | ---: | ---: | ---: |
| Stock | 152.00 | 4,462 | 3.96 | 4,552 | 204.15 |
| Ordinary | 165.98 | 4,249 | 4.42 | 4,536 | 185.34 |
| Ownership | 175.58 | 4,184 | 4.74 | 284 | 128.42 |
| Debug | 179.09 | 4,044 | 4.10 | 300 | 146.35 |

Ownership used less sampled memory and built faster in this run.
CPU time was higher and throughput lower. The two byte-identical
ordinary and stock binaries also varied. Profile handler scheduling
and per-record work under controlled load before attributing the
difference. Throughput, tail latency and memory bounds remain open.

**Checkpoint `feba8628`, Linux/amd64.** The [TCP service](testdata/tcpbench/handlers.go)
now uses `io.Copy(io.Discard, stream.Stdin)` to wait for EOF and cancel
acceptance. The [input adapter](testdata/tcpbench/stream/stream.go)
wraps descriptor zero. A [static borrow](CHECKING.md#borrowing-a-static-record)
carries its identity across packages and a [conditional scheduling
effect](CHECKING.md#scheduling-a-buffered-call) covers a nonempty
buffer. Replacing that adapter with standard `os.Stdin` still requires
the file lifetime and descriptor synchronization contracts.

* In nine [drain workloads](workerfile_linux_amd64_test.go), eight
  active connections completed across listener shutdown after 20,480
  bytes of control input. Ordinary and both ownership profiles passed
  at one and four processors. Focused tests covered write attempts,
  mismatched object metadata, conditional polls and optional dispatch.
  A separate comparison fed 9,904,346 bytes per profile to a worker,
  including empty streams and boundary lengths. Counts and subsequent
  closed-descriptor errors matched stock Go for all 88 inputs.
* Each of four builds processed 5,084,713 bytes on 7,168 connections
  across 1, 2, 4 and 8 processors. Ownership snapshots showed four
  descriptors and 360–464 KiB RSS. Reproduce the
  [benchmark](testdata/tcpbench/measure.py) with
  `--endpoints --handlers --snapshots --rounds 7 --procs 4 --clients 8 --rebuild`.
  The medians over seven 1,024-connection trials, including warm builds,
  were 230.30 ms CPU, 4,341 connections/s, 4.62 ms p99, 388 KiB RSS and 142.21 ms build in ownership mode and 177.45 ms CPU, 4,850 connections/s, 4.88 ms p99, 8,240 KiB RSS and 358.39 ms build
  on stock Go. Ownership used less sampled memory but more CPU and
  served fewer connections per second. The byte-identical ordinary
  executable measured 209.44 ms CPU and 4,494 connections/s. This
  variation warrants repeat measurements on dedicated hardware.
  The performance and memory-bound gates remain open.
* The service using `net/http` passed stock and ordinary tests at all
  four processor settings. Its two ownership profiles each stopped in
  13 packages with cgo enabled and disabled. The application survey
  remains at 12 of 17. The [dependency service](testdata/compat/observed.go)
  ran in all four profiles. The HTTP gate requires standard connections,
  handlers, synchronization, JSON, cancellation, deadlines, errors and
  shutdown together on a checked executable.

**Checkpoint `ce246685`, Linux/amd64.** The [endpoint service](testdata/tcpbench/endpoints.go)
uses upstream `net.SplitHostPort` and `net.JoinHostPort` on concurrent TCP
streams. It encodes each normalized address as a JSON string, reports
invalid input and continues reading the connection. [Search facts](CHECKING.md#byte-matches-and-guarded-positions)
survive calls through separate packages. [Local functions](callback.go)
with no captures can forward a checked result tuple.

* The `net` application now runs, bringing the survey to 12 of 17.
  `net/netip`, `fmt`, reflection, `container/list` and `net/http` remain
  blocked. The standard HTTP service passed the stock and ordinary
  connection tests with 1, 2, 4 and 8 processors. Both ownership profiles
  stopped in 13 dependencies with cgo disabled and enabled. Separating
  address operations from resolver initialization removes transitive
  builds from this graph. It does not establish cgo or resolver support.
* A separate differential run compared 35,915 endpoint records with
  stock Go, including 27,722 invalid inputs. All four outputs matched.
  Tests reject stale headers, changed search operands, missing guards
  and unsupported error observations. [Fuzzing](searchwindow_internal_test.go)
  compared joins with both original byte strings. General alias and
  cleanup verification remains open.
* Twelve clients across those four processor settings exercised 7,168
  connections and 86,016 records per profile, totaling 5,084,713 input
  bytes. Ownership samples showed four file descriptors and
  340–424 KiB RSS. The shutdown test drained eight live handlers.
  The service uses descriptor I/O. The target still requires
  `net/http` with cancellation, deadlines and managed connections.
* [Reproduce](testdata/tcpbench/measure.py) the separate benchmark with
  `--endpoints --handlers --snapshots --rounds 7 --procs 4 --clients 8 --rebuild`.
  Medians over 1,024 connections per round, including warm build times,
  were 215.93 ms CPU, 4,522 connections/s, 3.76 ms p99, 352 KiB RSS and 204.98 ms build in ownership mode versus
  189.51 ms CPU, 4,933 connections/s, 4.27 ms p99, 8,376 KiB RSS and 261.57 ms build on stock Go. Peak sampled RSS was lower, CPU time
  was higher and throughput was lower. Stock and ordinary executables
  were identical but their timings varied. These runs do not establish
  a general speedup or a memory bound.

**Checkpoint `1dd60711`, Linux/amd64.** The [vector service](testdata/tcpbench/vectors.go)
reads pairs of big-endian coordinates through `bufio`, measures their
distance and streams JSON responses. Worker calls preserve the original
[intrinsic symbol](../noder/ownershippoll.go). Without it, replaying
the software square root introduced a loop with no progress proof.
Disabling SSA intrinsics for both packages correctly kept the software
loop subject to the linker rejection.

* The [portable math build](COMPATIBILITY.md#floating-point-data-on-the-wire)
  removed the `internal/cpu` blocker for the `net` and `net/netip` probes.
  Both still require `internal/abi` through address interning. The same
  11 of 17 probes ran. The unchanged HTTP service passed its stock and
  ordinary socket tests at GOMAXPROCS 1, 2, 4 and 8. Both ownership
  profiles stopped in 13 packages without cgo and 17 with cgo. With cgo
  the additional diagnostic comes from the full `math` build checking
  panic paths in unused architecture stubs.
* Across stock, ordinary and both ownership builds, 54 math functions
  matched on sampled inputs. A separate comparison covered 16,393 bit
  patterns, powers of ten from −400 to 400 and both integer limits.
  [Signed index checks](signedindex_internal_test.go) cover negation
  overflow and intervening writes. Broader numerical equivalence,
  general table references and recursive calls remain open.
* Twelve clients at the four processor settings above exercised 7,168
  connections, 50,176 complete frames and 856,576 bytes per profile.
  The client checked each reply and all 16 possible trailing lengths.
  Ownership samples showed four descriptors and 248–304 KiB RSS.
  Separate tests drained live connections during listener shutdown.
* [Reproduce](testdata/tcpbench/measure.py) with
  `--vectors --handlers --snapshots --rounds 7 --procs 4 --clients 8 --rebuild`.
  Medians over seven runs of 1,024 connections use maximum sampled RSS
  and warm builds. Stock measured 183.41 ms CPU, 4,328 connections/s, 5.06 ms p99, 4,520 KiB RSS and 218.94 ms build.
  Optimized ownership measured 181.65 ms CPU, 4,003 connections/s, 4.68 ms p99, 256 KiB RSS and 152.56 ms build.
  Throughput was 7.5% lower in this run despite the reduced RSS. The
  CPU difference was under 1% and needs replication on dedicated hosts.
  These local measurements cover the TCP service. The HTTP release
  gate still requires real request contexts, connection reuse, timeouts,
  graceful shutdown and bounded memory under sustained load.

**Checkpoint `d284a561`, Linux/amd64.** The [dependency graph](COMPATIBILITY.md#path-components-and-byte-searches)
now separates runtime byte-search assembly from checked search calls.
The compiler infers [search endpoints](CHECKING.md#using-a-search-result-as-a-cut)
through packages, including reverse scans. Proving that a cut is valid
and proving that a worker makes progress are separate obligations.

* Upstream `path.Split`, `path.Base`, `path.Ext` and `path.IsAbs` matched
  stock Go on 784 generated inputs in ordinary and both ownership builds.
  The [regression suite](searchendpoint_test.go) includes stale summaries,
  changed headers, negative indices and empty components. A local string
  allocation still cannot be passed to `path.Base` in general.
* The [TCP path service](testdata/tcpbench/paths.go) returns JSON offsets
  for path components, including invalid UTF-8, empty lines and partial
  final records. With 12 clients at GOMAXPROCS 1, 2, 4 and 8, each build
  processed 7,168 connections, 43,008 paths and 4,924,831 input bytes.
  Each ownership sample had four descriptors and 300–364 KiB RSS.
  The ordinary executable matched stock byte for byte.
* [Reproduce](testdata/tcpbench/measure.py) with
  `--paths --handlers --snapshots --rounds 7 --procs 4 --clients 8 --rebuild`.
  Medians per 1,024 connections use maximum sampled RSS and warm builds.
  Stock measured 153.34 ms CPU, 4,635 connections/s, 4.57 ms p99, 7,556 KiB RSS and 219.02 ms build.
  Optimized ownership measured 177.17 ms CPU, 4,480 connections/s, 3.64 ms p99, 304 KiB RSS and 144.54 ms build.
  At this load, lower sampled memory and tail latency came with 15.5% more
  CPU time and 3.3% lower throughput. Profile CPU before scaling the service.
  These local samples cannot establish long-term memory bounds or release performance.
* The 17-probe survey still has 11 successes. Both ownership profiles
  now report 13 dependency failures for the HTTP service without cgo.
  The additional visible failure is in `path`, where the lazy buffer
  in `Clean` needs a private mutable receiver with borrowed text.
  With cgo the count remains 16. The ordinary service matched stock and
  passed the socket tests at all four processor settings. Full HTTP,
  address interning, reflection, scheduling and portability remain open.

**Checkpoint `8d139234`, Linux/amd64.** The [process monitoring workload](testdata/tcpbench/metrics.go)
serves live process and resource snapshots over concurrent TCP connections.
The [checked kernel interface](RUNTIME.md#process-and-resource-queries)
keeps scalar queries separate from calls that borrow a writable record.
The application survey moved from 10 to 11 of 17 with the `os` probe.

* Both ownership profiles matched stock Go's startup file limits.
  Under soft and hard limits of 64/128, 127/128 and 128/128 the effective
  soft limits were 127, 127 and 128. A separate client checked 3,072
  responses across four builds against the server PID, process group
  and Linux limit report. [Frame tests](frameexchange_internal_test.go)
  require package initialization to precede acquisitions in main.
* With 12 clients at GOMAXPROCS 1, 2, 4 and 8, each build handled
  7,168 connections, 21,504 JSON replies and 10,086,912 input bytes.
  Ownership samples showed four descriptors and 296–452 KiB RSS.
  The stock and ordinary binaries matched byte for byte.
* The [benchmark](testdata/tcpbench/measure.py) used
  `--metrics --handlers --snapshots --rounds 7 --procs 4 --clients 8 --rebuild`.
  Medians cover 1,024 connections per trial, maximum sampled RSS and
  warm rebuilds. Stock measured 204.66 ms CPU, 3,172 calls/s, 7.85 ms p99, 6,436 KiB RSS and 324.84 ms build.
  Optimized ownership measured 262.20 ms CPU, 3,046 calls/s, 10.74 ms p99, 360 KiB RSS and 200.71 ms build.
  Despite lower sampled RSS and faster rebuilds, CPU cost, throughput and
  tail latency all regressed in this comparison. Repeat under isolated
  load and profile socket waits and worker handoffs before attributing cost.
* The standard HTTP service still stopped in 12 dependency packages
  without cgo and 16 with cgo in optimized and debug ownership builds.
  The ordinary service matched stock and passed all four socket runs.
  Remaining gates include checked address types, interface dispatch,
  reflection, borrowed buffer lifetimes, general heap graphs and native
  network polling. These measurements do not establish production bounds.

**Checkpoint `30b3f25f`, Linux/amd64.** A [shared binding](CHECKING.md#atomic-publication)
and an atomic cell can now hold the same immutable generation. Readers
can retain an earlier generation across replacement. A parent may update
the whole record while a worker observes only identity under the same
guard. The [helper audit](mutexcall.go) checks the lock order across
calls, including generated publication operations.

* In the [parallel test](mutex_linux_amd64_test.go), twelve writers
  published 24,576 generations via `atomic.Pointer` or `atomic.Value`.
  Both ownership profiles started eleven helper threads under trace.
  Both workloads passed five runs per profile at GOMAXPROCS 1, 2, 4, 8
  and 12. Stock Go's race detector passed at 2 and 12. That check
  covers the workloads and leaves runtime race verification open.
* Ten negative variants including missing joins, weak or conflicting
  guards and mutations via aliases failed in both ownership profiles.
  Fuzzing covered component selection, ordinals and lock discipline.
  Corresponding portable checks passed under ARM64 emulation. In separate
  [ledger tests](publication_test.go) a million swaps and a million
  conditional replacements each completed without a tracked allocation
  in both ownership profiles.
* The [JSON TCP workload](testdata/tcpbench/json.go) with 12 clients
  processed 7,168 connections and 9,159,928 bytes per profile across
  four processor settings. Ownership samples showed four open descriptors
  and 304–392 KiB RSS. These are samples on a socket workload.
* For a separate randomized seven-round comparison, run
  `python3 testdata/tcpbench/measure.py --json --handlers --snapshots --rounds 7 --procs 4 --clients 8 --rebuild`.
  Each run used 1,024 connections. Medians include the highest sampled
  RSS per run and a warm rebuild. Stock measured 196.22 ms CPU, 4,303 calls/s, 5.59 ms p99, 8,048 KiB RSS and 313.13 ms build.
  Optimized ownership measured 186.70 ms CPU, 4,125 calls/s, 6.50 ms p99, 316 KiB RSS and 173.20 ms build.
  The lower CPU and memory samples came with lower throughput and higher
  tail latency. The performance gate remains open.
* Application coverage remains 10/17. The standard HTTP binary matched
  stock byte for byte in ordinary mode and passed the client suite at
  1, 2, 4 and 8 processors. Both ownership builds stopped in 12 packages
  without cgo and 16 with cgo. The remaining work includes dynamic
  reader and writer lifetimes, conditional allocation and string views,
  reference graphs, and verified runtime boundaries for reflection
  and networking. The HTTP gate stays open.

**Checkpoint `5d7e9008`, Linux/amd64.** The [TCP text service](testdata/tcpbench/text.go)
uses `bufio.Reader.ReadRune` through refills, including truncated and
malformed UTF-8. The compiler retains a checked count for the specific
tuple component and input interval. Reassignment kills the relation.
[Rejection tests](cursorbounds_test.go) cover stale positions, replaced
results, empty windows and over-trimming.

* A deterministic differential run compared 584 inputs for streaming
  rune reads and the same inputs for a first `ReadLine`. Both ownership
  profiles agreed with stock Go on every output. The [ledger](ledger_linux_amd64_test.go)
  recorded 64 acquisitions, 64 releases and one live 131,073-byte buffer
  at peak per ownership profile, including early exit and empty input.
* With 12 clients and GOMAXPROCS 1, 2, 4 and 8, the four builds each
  handled 7,168 connections. The wire output and input totals matched.
  Ownership snapshots showed four descriptors, 244–260 KiB resident
  in optimized builds and 264–276 KiB in debug builds. The stock and
  ordinary executables were byte-identical. These are workload samples.
* The cursor reference model passed 23,234 fuzz executions. Portable
  cursor proofs also passed under ARM64 emulation. Repeated `ReadLine`
  calls still require lifetime analysis of reassigned and shortened
  borrowed slices across refills. Exercise repeated reads, EOF and
  early cancellation with one live backing buffer before closing that gap.
* The application survey still matches 10 of 17 ordinary programs.
  The ordinary HTTP service matched the stock binary and passed at all
  four processor settings. Ownership builds still stopped in 12 packages
  without cgo and 16 with cgo in both profiles. `bufio.Writer.WriteRune`,
  `bufio.Scanner.Scan`, reflection, networking and the other open dependency
  gates still block the standard service.

**Checkpoint `9369a973`, Linux/amd64.** A [named shutdown worker](testdata/tcpbench/handlers.go)
now takes a `context.Context` and the listening descriptor as arguments.
[Helper tests](contextframe_linux_amd64_test.go) exercise a live context
across two package boundaries, immutable aliases, argument snapshots,
early returns and a wait followed by an error observation. The allocation
ledger verified that 65 named workers released their distinct payloads
exactly once on parent cancellation in both ownership profiles.

* A separate three-package program launched 75 workers with a shared
  child and its parent. After every worker reported readiness, the
  controller canceled only the child. All workers observed the same
  cause and a live parent. Stock, ordinary, optimized ownership and
  debug ownership each passed 20 runs at 1, 2, 4 and 8 processors.
* The TCP JSON workload with twelve clients checked 7,168 connections
  per profile across those processor counts. Every sampled interval
  between batches showed four open descriptors in ownership mode.
  In the four-processor runs with 4,096 connections each, sampled RSS
  was 320–360 KiB in optimized ownership and 348–404 KiB in debug.
  These samples cover one workload and do not establish a memory bound.
* The [HTTP service](testdata/compat/httpservice/main.go) still fails
  in 12 dependency packages without cgo and 16 with cgo. The ordinary
  executable matched stock byte for byte and passed the socket suite.
  The application survey remains at 10 of 17. Reading a context from
  a request, registering a new timed child in each handler, transport
  deadlines and the standard HTTP stack remain open.

**Checkpoint `a235a10f`, Linux/amd64.** [Deadline tests](context_linux_amd64_test.go)
cover `WithDeadline`, `WithTimeout`, manual children, cancellation before
registration and exact `Deadline` results, including equal instants with
different location and monotonic information. The [loader](../../../go/internal/load/ownershipresult.go)
now follows interface method results to retain methods on types from
transitive dependencies. A caller importing only `context` used
`Time.IsZero` on both a root and a timed context.

* A worker waited for an inherited deadline and shut down the write
  side of a Unix socket. The reader kept its request buffer across the
  wait and validated the JSON after EOF. This ran at one processor in
  ordinary, optimized, non-inlined and debug ownership profiles.
* Four generated trees of 72 contexts each covered deep chains, fanout,
  mixed parents and equal deadlines. The selected timestamps and
  cancellation observations matched the independent model and stock
  Go at 1, 2, 4 and 8 processors in both ownership profiles. The four
  ordinary executables matched stock byte for byte.
* The [HTTP service](testdata/compat/httpservice/main.go) still fails
  in 12 dependency packages without cgo and 16 with it. The ordinary
  executable matched stock and passed the socket suite at all four
  processor counts. The application survey remains at 10 of 17.
  Registration of shared contexts inside request handlers, forwarding
  through `http.Request`, per-connection deadlines and the transport
  itself are still open. The socket test uses explicit `Shutdown`.

**Checkpoint `11f59a28`, Linux/amd64.** A worker in the [TCP server](testdata/tcpbench/handlers.go)
now cancels acceptance on EOF. Another goroutine shuts down the listening
socket while handlers finish active requests. The [drain test](workerfile_linux_amd64_test.go)
kept eight connections open across shutdown, checked the final partial
records and reconciled the counters in ordinary and both ownership builds
with one and four processors. The server uses `syscall` sockets.

* [Derived contexts](context.go) now propagate cancellation through
  immutable parents. A shorter inherited deadline takes precedence.
  A worker may cancel and observe the same scope. The [ledger](context_linux_amd64_test.go)
  checked 65 distinct live payloads and exactly one release each after
  direct cancellation and worker cancellation of the parent in both
  ownership profiles.
* Four generated trees with 96 contexts each covered deep, wide, mixed
  and private structures. All 192 observations per program matched an
  independent model and stock Go at 1, 2, 4 and 8 processors in both
  ownership profiles. The final compiler reproduced all eight ownership
  binary hashes. The [handle audit](context_internal_test.go) ran 56,568
  fuzz executions in 12 seconds. The seed cases, frame exchange and
  wait audits and channel table checks also passed under ARM64 emulation.
  This covers compiler checks only. Each scheduler channel slot now reserves
  16 more bytes for links and an inherited deadline.
* The API survey stayed at ten of 17. The ordinary [HTTP service](testdata/compat/httpservice/main.go)
  matched stock byte for byte and passed the socket suite at all four
  processor counts. Both ownership profiles still report 12 dependency
  failures without cgo and 16 with cgo. The long poll requires passing a
  request context across a handler boundary and registering a child in
  the handler. These lifetimes, connection deadlines and the complete
  HTTP transport remain open.
* The JSON line workload processed 22,528 additional connections per
  ownership profile with twelve clients at 1, 2, 4 and 8 processors.
  All samples between batches showed four descriptors. At four processors
  over 16,384 connections, sampled RSS ranged from 300 to 384
  KiB in optimized ownership and 360 to 396 KiB in debug.

The following TCP results use the [benchmark](testdata/tcpbench/measure.py)
with `--json --handlers --snapshots --rounds 7 --procs 4 --clients 8 --rebuild`.
Each trial used 1,024 connections. Values are medians except RSS, which
shows the highest sample between batches. CPU time covers the server.
The stock and ordinary executables were identical.

| Build | Connections/s | p50 ms | p95 ms | p99 ms | CPU ms | RSS KiB | Warm build ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock Go 1.27.5 | 3,549 | 1.673 | 4.688 | 6.827 | 237.64 | 8,260 | 246.21 |
| Ordinary | 3,640 | 1.468 | 4.231 | 6.593 | 249.25 | 8,320 | 242.89 |
| Ownership | 3,805 | 1.738 | 4.051 | 6.371 | 209.44 | 328 | 181.25 |
| Ownership debug | 3,528 | 1.728 | 4.463 | 6.948 | 231.17 | 368 | 198.89 |

In this run optimized ownership had lower peak sampled RSS and CPU
time, higher throughput and slightly higher median latency than stock.
The previous TCP checkpoint showed higher CPU time and lower throughput.
The workload now separates cancellation from listener shutdown, and
stock results also varied between runs. These samples do not establish
a general performance advantage or close the performance gate.

**Checkpoint `6ffee4c2`, Linux/amd64.** [Root cancellation and timeouts](COMPATIBILITY.md#cancellation-and-timeouts)
now run in both ownership profiles. The standard API survey improved
from seven to ten of 17 programs. Three more match ordinary Go for
`Background`, `WithCancel` and `WithTimeout`. The [HTTP service](testdata/compat/httpservice/main.go)
still fails during dependency compilation. Its long poll derives a
timeout from a request, and its shutdown worker passes a context across
a call. Both require more general lifetimes than these local scopes.

* The [signal tests](context_linux_amd64_test.go) exercise publication,
  early cancellation, synchronous expiry, saved errors, repeated and
  deferred cancellation, and invalid transfers. The linker rejects
  a removed or duplicated claim. The allocation ledger observed all
  65 distinct payloads live together and each released once after
  cancellation in optimized and debug builds.
* In 320 ownership executions across both profiles and 1, 2, 4 and 8
  processors, eight observers per process agreed with the controller.
  Both cancellation and expiry won races. Another comparison used 24
  concurrent contexts, shuffled cancellation and join order, and six
  timeout values spanning the signed duration range. Every output
  matched stock Go in both profiles at all four processor settings.
* The ordinary HTTP executable matched stock Go byte for byte and passed
  the loopback suite at all four settings. Both ownership builds still
  stop in 12 packages without cgo and 16 with it. [Observed events](testdata/compat/observed.go)
  ran in stock, ordinary and both ownership profiles.
* Keep the HTTP gate open until the unchanged service passes the socket
  suite under ownership, including client disconnects, deadline races,
  server shutdown, bounded resource use and comparison with stock Go.
  The `net` and `net/netip` probes still reach `internal/abi` and
  `internal/cpu`. Address zones also need a lifetime for shared
  [interned values](../../../../unique/handle.go). A proof for passive
  type metadata alone cannot establish that lifetime. Remaining service
  failures include record field transfers in `bufio`, slice and capacity
  proofs in `strconv`, linked state and the object graph in `container/list`.

**Checkpoint `cc66c874`, Linux/amd64.** A [TCP server](testdata/tcpbench/json.go)
now reads JSON lines through `bufio.Reader`, validates each line and
uses `json.NewEncoder` to send receipts. It launches a handler per
connection and publishes shared counters. This exercises real sockets
through the checked syscall adapter. The unchanged [HTTP service](testdata/compat/httpservice/main.go)
still requires `net/http`, request cancellation, deadline propagation,
stream decoding and a proof for the full response writer lifetime.

* The [compiler](recorddispatch.go) verifies the record field and
  forwarded value independently. The [encoder tests](marshal_linux_amd64_test.go)
  cover distinct writers, mixed input types, argument evaluation after
  a failed write, short writes and rejection of a retained buffer. Both
  profiles recorded 2,872 acquisitions and 2,872 releases, peaking at
  two live allocations and 48 bytes of payload in the traced test.
* The stream output for 32 generated record layouts and 257 inputs per
  layout matched stock Go byte for byte in ordinary and both ownership
  profiles. All 8,224 lines matched with default settings and with
  `GOEXPERIMENT=nojsonv2`.
* [Shutdown tests](workerfile_linux_amd64_test.go) held eight clients
  open, closed the listener and completed a final partial request on
  each connection. The ordinary and both ownership builds passed with
  one and four processors.
* In a separate run with twelve clients at 1, 2, 4 and 8 processors,
  each ownership profile processed 22,528 connections. All samples
  between batches showed four descriptors. With 16,384 connections
  at four processors, RSS ranged from 348 to 396 KiB in optimized
  ownership and 344 to 396 KiB in debug. These observations leave
  long-lived shared graphs and unbounded production traffic open.
* The standard API survey remains at seven of 17. The HTTP build
  still fails in the same 12 packages without cgo and 16 with cgo
  in both profiles. Ordinary and stock HTTP binaries match and
  their socket suite passes at all four processor counts. The gate
  requires the same socket suite in both ownership profiles.

Seven randomized rounds per profile, 1,024 connections per round,
eight clients and four server processors. Every connection carried
three requests including malformed JSON. The client checked every
response byte. The table reports medians of per-round measurements,
except for the highest sampled RSS between batches. CPU covers the
server process. Build time covers a warm rebuild. The ordinary and
stock executables were identical. Rebuilding with the final compiler
reproduced each measured binary.

| Build | Connections/s | p50 ms | p95 ms | p99 ms | CPU ms | RSS KiB | Build ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock Go 1.27.5 | 4,660 | 1.365 | 3.075 | 4.599 | 157.70 | 8,232 | 229.87 |
| Ordinary | 4,376 | 1.440 | 3.078 | 4.795 | 153.26 | 8,316 | 271.82 |
| Ownership | 4,252 | 1.506 | 3.366 | 6.886 | 198.79 | 336 | 155.04 |
| Ownership debug | 4,042 | 1.453 | 3.654 | 6.760 | 209.96 | 356 | 142.17 |

The optimized ownership service used less resident memory and built
faster. CPU time and p99 latency increased. Throughput varied even
between identical binaries. Profile dispatch, allocation and blocking
I/O separately before attributing the differences to a specific change.

Run from this directory with GOROOT pointing to the fork and STOCK
to an unmodified Go 1.27.5 installation.

```sh
python3 testdata/tcpbench/measure.py --json --handlers --snapshots \
    --rounds 7 --procs 4 --clients 8 --rebuild
```

**Checkpoint `0b452270`, Linux/amd64.** The compiler resolves
[exported fields and tags](fieldlookup.go) for a concrete argument
before checking the resulting typed selectors. This permits
`json.Marshal` on the service's snapshot layout. The
[service](testdata/compat/httpservice/main.go) still uses
`json.NewEncoder` and `json.NewDecoder` on live streams. Both remain
open along with cancellation, shared channel replacement, deadlines,
connection handling and graceful shutdown in ownership mode.

* [Eight concurrent producers](testdata/compat/serialized.go) encoded
  32,768 fresh records. Imported code validated and hashed the records,
  rejected 2,048 truncated inputs and updated shared counters. Encoding
  the final snapshot produced the same totals and digest in stock,
  ordinary, optimized and debug ownership builds across four runs
  each with 1, 2, 4 and 8 processors. Both ownership binaries retained
  typed accessors and the ownership entry point. Neither contained
  runtime field lookup, mallocgc, GC startup or mark workers.
* A differential run across 32 generated record layouts and 257 inputs
  per layout matched all 8,224 lines of stock output in both profiles
  with the default encoder and with `GOEXPERIMENT=nojsonv2`. The
  [allocation trace](marshal_linux_amd64_test.go) recorded 924
  acquisitions and 924 releases, with at most three live allocations
  and 40 bytes of live payload in that test. General reflection,
  nested records and arbitrary object graphs remain open.
* The [allocation proofs](sized_test.go) updated in `6d4ec581` retained guarded
  size facts for edit distance and buffer rotation. All four failures
  reproduced from [CI](https://github.com/yaseralnajjar/go/actions/runs/51626135282/job/159573731179)
  passed locally after the change. Negative tests still reject a
  capacity below the requested length and a guard on a newer header.
* The application survey remains at seven of 17. Stock and ordinary
  service binaries matched exactly. Real socket tests on this binary
  passed with 1, 2, 4 and 8 processors. Both ownership profiles still
  report failures in 12 packages without cgo and 16 with cgo. They
  include unsafe or assembly boundaries, list ownership, string parser
  bounds and buffered stream field transfers. The exit test remains
  the unchanged service under concurrent load in both profiles.

Medians across 21 runs of the producer workload, except for p95.
Elapsed times include process startup. Peak RSS was sampled in
separate runs. Build costs cover the main package with dependencies
already built.

| Build | Elapsed ms | p95 ms | CPU ms | Records/s | RSS KiB | Compile ms | Link ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock Go 1.27.5 | 16.89 | 24.44 | 27.678 | 1,939,970 | 5,524 | 14.92 | 196.52 |
| Ordinary | 16.00 | 21.72 | 22.340 | 2,047,360 | 5,520 | 15.21 | 206.27 |
| Ownership | 7.29 | 11.23 | 12.465 | 4,496,969 | 188 | 26.25 | 52.00 |

Ownership reduced elapsed time and sampled resident memory in this
workload. Main-package compilation took 26.25 ms against 14.92 ms
for stock. The compiler specializes two record layouts here. Measure
compilation as the number of concrete types grows. The stock and
ordinary executables were identical. These results cover neither HTTP
latency nor a long-running server's memory bound.

Reproduce after fetching the module in `testdata/compat`. Run from
this directory with three available logical CPUs.

```sh
GOMAXPROCS=2 CGO_ENABLED=0 GOFLAGS=-buildvcs=false taskset -c 0,1 \
    python3 testdata/bench/measure.py /path/to/fork/bin/go \
    --stock-go /path/to/stock/bin/go --sampler-cpu 2 \
    --workload serialized --samples 21
```

**Checkpoint `233a6431`, Linux/amd64.** The [checked JSON encoder](../../../../encoding/json/ownership_encode.go)
now accepts built-in integer, boolean, string and byte slice arguments.
The [reader](../noder/ownershiptemplate.go) retains the identity of direct
calls through forwarding packages. The [capacity proof](capacitywindow.go)
follows slice headers copied into type switch bindings. These checks
also apply outside the standard library.

* The application survey rose from six to seven of 17 through
  `json.Marshal`. The concurrent JSON validation and xxhash workload
  passed with 1, 2, 4 and 8 processors in all four builds.
* A differential run encoded each two-byte input as a string and as
  bytes alongside its numeric ID. All 65,536 lines matched stock Go in
  both ownership profiles and ordinary Go. An initial discrepancy on
  malformed UTF-8 exposed a difference between the two Go encoders.
  The corrected implementation matched 1,372,314 output bytes per
  build with the default encoder and 1,557,402 with
  `GOEXPERIMENT=nojsonv2`.
* [Lifetime tests](marshal_linux_amd64_test.go) saw 1,024 acquisitions
  and 1,024 releases per profile. At most two allocations and 16 bytes
  were live in that trace. The tests also reject unsupported named
  values, custom marshalers and records. [Negative controls](capacitywindow_test.go)
  reject observations of hidden capacity through copies and loops.
* Stock and ordinary HTTP binaries matched byte for byte. The socket
  tests passed at all four processor counts. The ownership builds
  still fail in the same 12 packages without cgo and 16 with cgo.
  The HTTP gate needs real connections, concurrent updates, timeouts,
  cancellation and shutdown in both ownership profiles. Streaming
  records, reflection, network packages and shared state remain open.

The [event benchmark](testdata/bench/jsonwire/main.go) encoded 32,768
triples of an integer, a string and binary data, checking every output
byte. Times include startup. The table gives medians across 21 runs,
except for p95. The sampler measured peak RSS in separate runs.
Compiler and linker timings cover the main package with dependencies
already built.

| Build | Elapsed ms | p95 ms | CPU ms | Events/s | RSS KiB | Compile ms | Link ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock Go 1.27.5 | 28.36 | 39.20 | 26.509 | 1,155,608 | 7,268 | 17.45 | 206.49 |
| Ordinary | 29.77 | 34.09 | 28.729 | 1,100,849 | 7,320 | 13.67 | 197.91 |
| Ownership | 16.83 | 21.86 | 15.806 | 1,946,738 | 64 | 17.97 | 42.73 |

Stock and ordinary binaries were identical. The ownership median
was lower for execution and slightly higher for compilation than
stock. This measurement covers independently encoded values. It
cannot predict record encoding or HTTP request latency.

Reproduce on two available logical CPUs. The original measurements
used an AMD EPYC 9V74.

```sh
GOMAXPROCS=1 CGO_ENABLED=0 GOFLAGS=-buildvcs=false taskset -c 0 \
    python3 testdata/bench/measure.py /path/to/fork/bin/go \
    --stock-go /path/to/stock/bin/go --sampler-cpu 1 \
    --workload jsonwire --samples 21
```

**Checkpoint `0433ed0d`, Linux/amd64.** [Buffered request logging](testdata/bench/requestlog/main.go)
reads lines with `bufio.Reader` and quotes dynamic fields with
`strconv.QuoteToASCII`. The [compiler](CHECKING.md#checking-string-lengths-across-calls)
now combines guards, assignments, loops, returned views and imported
length requirements. It also tracks the cleanup of intermediate
strings in expressions such as `"request=" + strconv.QuoteToASCII(line)`.

* The [cross-package test](headersize_linux_amd64_test.go) recorded
  800 acquisitions and 800 releases in each ownership profile. Peak
  live storage was three objects and 86 bytes in this trace.
* Twenty-two positive probes matched stock and ordinary Go in both
  ownership profiles. One quoted a byte buffer containing a prefix
  followed by every possible pair of bytes. All four builds agreed
  on 65,536 lines and 623,248 output bytes. Nine negative controls
  failed to compile in both ownership profiles.
* The [interval oracle](headersize_internal_test.go) ran 124,452
  fuzz executions during development. The final build passed its
  seed corpus. A trial that shared state between control-flow points
  lost the [worker termination proof](orderprogress_test.go) for
  an optimized sort. Keeping separate states restored the proof.
  Both profiles produced the expected sum and rejected unbounded loops.
* The separate application survey remains at six of 17. The concurrent
  JSON validation and xxhash workload passed at 1, 2, 4 and 8 processors.
  Stock and ordinary service binaries were identical and passed the
  socket tests. Both ownership profiles failed in 12 packages without
  cgo and 16 with it, with unchanged diagnostics. The HTTP gate stays open.

The following [benchmark](testdata/bench/measure.py) measured 32,768
records per launch, including startup. These are medians except for
the p95 column. RSS is the peak sampled in separate launches. Compiler
and linker times cover the main package with prebuilt dependencies.

| Build | Elapsed ms | p95 ms | CPU ms | Records/s | RSS KiB | Compile ms | Link ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock Go 1.27.5 | 24.63 | 47.93 | 23.456 | 1,330,309 | 6,624 | 20.21 | 129.14 |
| Ordinary | 21.30 | 28.00 | 20.451 | 1,538,572 | 6,512 | 16.04 | 125.29 |
| Ownership | 11.78 | 17.35 | 11.417 | 2,781,507 | 84 | 39.75 | 47.74 |

Run from this directory with separate CPUs for the workload and
sampler. The original run used CPUs 0 and 1 on an AMD EPYC 9V74.

```sh
GOMAXPROCS=1 CGO_ENABLED=0 GOFLAGS=-buildvcs=false taskset -c 0 \
    python3 testdata/bench/measure.py /path/to/fork/bin/go \
    --stock-go /path/to/stock/bin/go --sampler-cpu 1 \
    --workload requestlog --samples 21
```

The ownership build spent more time in the compiler and less in the
linker and executable. Timing variation is visible even between the
identical ordinary and stock executables. This workload establishes
neither HTTP performance nor a general memory bound. The remaining
parser work includes sizes derived from search results and their
exceptional edges. Receiver updates, shared graphs, reflection, JSON
serialization, networking and platform support still need independent
evidence on complete applications.

**Checkpoint `21a2beb5`, Linux/amd64.** A [buffered parser](textupdate_linux_amd64_test.go)
now consumes an imported string view while growing a byte slice.
A second helper returns two views of its caller's input after releasing
its own scratch buffer. Both run inside another allocation frame.
In optimized and debug ownership builds the allocation log recorded
223 acquisitions and 223 releases, with at most four live objects
and 262,157 live bytes per run. This covers invalid escapes, zero
capacity, growth and an initial capacity of 131,073 bytes. All seven
[frame mutations](fixedaudit_test.go) were rejected.

A streaming decoder using `strconv.UnquoteChar` and `utf8.AppendRune`
processed all 65,536 byte pairs as raw input and in hex and Unicode
escapes. Stock, ordinary and both ownership builds agreed on 196,608
output lines (1,292,987 bytes of lengths, checksums and error markers).
The concurrent JSON validation and xxhash workload passed at 1, 2,
4 and 8 processors in all four builds.

The service still runs only on stock and ordinary Go. Those binaries
were byte-identical and passed the socket tests at all four processor
counts. Ownership diagnostics were unchanged in both profiles, with
12 packages failing without cgo and 16 with it. In particular,
`strconv.unquote` still lacks proofs for input-derived capacities
and `bufio` for receiver updates. Standard JSON serialization,
networking, shared state and service shutdown remain open.

**Checkpoint `ef34cd2d`, Linux/amd64.** The [parser loop](CHECKING.md#replacing-a-string-while-an-earlier-view-is-live)
now borrows the remaining input through an imported call that also
returns data and an error. It no longer copies each suffix. The
[callers](texttuple_test.go) retain earlier views across a replacement,
forward through another package and discard unused results. Negative
controls exercise an intervening write, a different input and stale
bounds across sibling views. All four controls failed to build under
both ownership profiles. An unguarded cut of a concatenated string
still required an unsupported bounds fault. Its guarded form passed.

| Evidence | Result |
| --- | --- |
| [Lifetime check](textupdate_linux_amd64_test.go) on mixed ASCII, UTF-8 and escaped input | In each profile, 131,072 parser calls across 16 inputs, 16 acquisitions, 16 releases, peak one object of 16,384 bytes. |
| Differential output against stock and ordinary Go | Both ownership profiles matched all 943,610 bytes for raw, hex and Unicode forms of every byte pair and all 74,545 bytes for 4,096 replacement paths. |
| [Signature oracle](texttuple_internal_test.go) and [archive round trips](summary_test.go) | 107,136 and 86,137 fuzz executions respectively. These runs cover result metadata, not general memory safety. |
| Standard HTTP service | Stock and ordinary binaries were identical and passed the socket suite at 1, 2, 4 and 8 processors. Ownership compilation still stopped in 12 packages without cgo and 16 with cgo in both profiles. |
| Concurrent JSON validation with xxhash | Passed in all four builds at all four processor counts. Serialization and reflection remain open. |

A 65,536-byte ASCII input gave the following whole-process medians in
milliseconds, including startup. Build a byte slice filled with `'a'`,
convert once to string, call `strconv.UnquoteChar(s, '"')` until empty,
advance to the returned tail and print a running integer checksum.
Build each executable with `CGO_ENABLED=0`, `-trimpath` and
`-ldflags=-buildid=`. Pin one CPU with `GOMAXPROCS=1`, warm once,
then interleave 15 launches per executable. Compare output every time.

| Build | Elapsed | User plus system CPU |
| --- | ---: | ---: |
| Stock Go 1.27.5 | 3.014 | 2.585 |
| Ordinary | 2.607 | 2.196 |
| Ownership at `1302bda8` | 810.772 | 790.197 |
| Ownership at `ef34cd2d` | 1.391 | 0.869 |

Short process timings vary even for byte-identical stock and ordinary
binaries. The allocator trace and absence of concatenation and release
calls in the parser and its caller are stronger evidence of the removed
work. This comparison does not measure HTTP throughput, tail latency
or resident memory. The service still requires buffered record
ownership, conditional allocations, shared graphs, networking, JSON
serialization and the other open gates above.

**Checkpoint `4e3c94cd`, Linux/amd64.** The [string transfer pass](CHECKING.md#replacing-a-string-while-an-earlier-view-is-live)
handles private parameters, local declarations and independently
promoted record fields. An idiomatic loop can now consume the suffix
returned by the standard `strconv.UnquoteChar` on each iteration.
The [execution and ledger tests](textupdate_linux_amd64_test.go)
cover earlier views, loop backedges, conditional reads, early returns,
cross-package calls and replacement after a callback.

| Workload | Evidence |
| --- | --- |
| Repeated decoder calls on all byte pairs, raw, hex and Unicode forms | Stock, ordinary, optimized ownership and debug ownership matched across 65,536 lines and 943,610 bytes. |
| Alternating old views, new strings and conditional uses of the source | 4,096 branch and loop combinations produced 74,545 identical bytes across the four profiles. |
| Large replacements with early exits | Each ownership profile acquired and released 640 objects. Peak live storage was 393,250 bytes in three objects. |
| Returned values and assignments across 128 iterations | Each ownership profile acquired and released 1,152 objects. Peak live storage was four bytes in two objects. |
| Comparison proofs | The [concrete integer oracle](orderflow_internal_test.go) completed 144,739 executions in a 30 second fuzz run. |

The original one-allocation transfer trace still passes. Both callback
projection cases previously accepted at `89339f5c` now check values
and releases. The decoder can still copy each remaining suffix.
The protocol needs cross-package borrowing of returned views to
avoid quadratic copying. The reassignment diagnostic in
`strconv.Unquote` is gone. Buffer size and conditional allocation
proofs remain open. The full service still fails to build in the
same 12 dependency packages without cgo and 16 with cgo, including
`bufio`, `container/list` and runtime-facing dependencies. The
ordinary service matched stock byte for byte and passed its socket
suite at 1, 2, 4 and 8 processors. The concurrent JSON validation
and xxhash workload passed at all four settings in all four builds.

**Checkpoint `e68c92ab`, Linux/amd64.** The scheduler can now wait
for descriptor readiness and a blocking call without periodic retries
on hosts that allow directed notifications. [Two independent pipes](poll_linux_amd64_test.go)
exercise both arrival orders with no deadline. The first result must
arrive before the second write. The [linker checks](runqueue_linux_amd64_test.go)
reject missing, duplicated and foreign operations. An additional
1,200 process runs varied event timing and processor counts from 1
to 8. Both event orders completed when the inherited mask blocked
`SIGURG`, when signal setup, masking or the initial notification
failed, and when the masked wait failed or was interrupted.

For an 85 ms idle interval, traces over the entire two-event run
fell from 65–75 `ppoll` calls at `745e7341` to 5–6. For latency, each
sample started a process with a five-second epoll timeout and one
blocking reader. After 7–15 ms the parent wrote one byte and timed
the response on stderr. The table gives median / p95 microseconds
over 100 runs per cell, randomizing build order, without tracing or
concurrent builds. The figures include process scheduling and pipe I/O.

| First event | GOMAXPROCS | Stock Go 1.27.5 | `745e7341` | `e68c92ab` |
| --- | ---: | ---: | ---: | ---: |
| Descriptor | 1 | 225 / 857 | 997 / 2544 | 380 / 2421 |
| Descriptor | 4 | 226 / 718 | 938 / 1760 | 378 / 1051 |
| File completion | 1 | 155 / 938 | 240 / 926 | 259 / 804 |
| File completion | 4 | 190 / 1221 | 234 / 842 | 316 / 1334 |

Stock still wins all four medians. The signal path adds work for
file completions. Tail latency varied across runs and still needs
measurement under sustained application load. The full ordinary
HTTP service matched stock byte for byte and passed its socket tests
at 1, 2, 4 and 8 processors. The concurrent JSON validation and xxhash
workload passed at those settings in all four profiles. Both ownership
HTTP builds still failed in the same 12 packages without cgo and 16
with cgo. Native network descriptors, general cancellation, reflection
and the standard service remain open.

**Checkpoint `224e22c8`, Linux/amd64.** The standard
`strconv.UnquoteChar` now runs under ownership. String cursors keep
[upper and lower bounds](reaching.go) across branch joins and error
returns. The comparison covered raw bytes, hexadecimal, octal, short
and long Unicode escapes for all 65,536 byte pairs, plus seven direct
examples. Stock, ordinary, optimized ownership and debug ownership
agreed on all 5,048,593 output bytes from 327,687 calls.

[Buffer replacement](sizeguard_linux_amd64_test.go) evaluates computed
sizes before committing a new owner. In 32 successful replacements
alternating with 32 recoveries, both ownership profiles released all
96 allocations, with two objects and 262,149 bytes live at peak.
The broader `strconv.Unquote` still needs a bound on capacities
derived from a delimiter search and an ownership proof for replacing
the remaining input after each decoded character. HTTP still fails
in 12 dependencies without cgo and 16 with cgo in both profiles.
The ordinary service remained byte identical to stock and passed the
socket suite at 1, 2, 4 and 8 processors. The concurrent JSON
validation and xxhash workload passed at all four settings in all
four builds. These results do not establish full JSON serialization
or GC-free HTTP service support.

**Checkpoint `e0b3a32d`, Linux/amd64.** The standard
`internal/mediatype.DecodeExtValue` now runs with
[paired byte scans](decodescan.go). Across the eight upstream inputs
and all 65,536 byte pairs after a percent sign in an extended value,
stock Go, ordinary, optimized ownership and debug ownership agreed on
all 594,774 output bytes. Neither ownership binary contained
`runtime.gcStart`, `runtime.gcenable`, `runtime.gcBgMarkWorker`,
`runtime.mallocgc`, `runtime.main` or `runtime.panicBounds`.
[Negative controls](decodescan_test.go) include different token
classes and strides, late guards, arithmetic overflow and stale
headers. The [allocation trace](rangewrite_linux_amd64_test.go)
covered 64 large valid inputs interleaved with invalid ones. Both
ownership profiles released all 128 acquisitions and peaked at two
objects totaling 262,144 bytes.

The HTTP build still fails in 12 dependencies without cgo and 16
with cgo, in both profiles. The former cleared `internal/mediatype`.
Six of 17 application probes work. `strconv` still needs proofs
for shrinking cursors and allocating and replacing buffers, while
`bufio` still lacks verified writer and scanner effects. Intrusive
lists, reflection, ABI and assembly dependencies, package globals and
shared task lifetimes remain open. Recheck the actual socket workload
after each dependency change. Ordinary HTTP matched stock Go byte for
byte and passed the socket suite at 1, 2, 4 and 8 processors. The JSON
validation and xxhash workload also passed at those settings under
both ownership profiles.

**Checkpoint `fae7d45e`, Linux/amd64.** The standard
`internal/mediatype.Parse` and `NextParam` now run under ownership.
On 18 upstream inputs and 180 generated headers, the type and first
parameter (including the remaining text and error status) produced
identical output in stock Go, ordinary, optimized ownership and debug
ownership builds. [Lifetime checks](snapshot_linux_amd64_test.go)
on 128 projections of 131,073 bytes saw 256 acquisitions and 256
releases in each ownership profile. Two allocations were live at
peak, totaling 262,148 bytes.

Extended parameter decoding still needs a verified allocation bound.
The HTTP service still fails to compile in 13 dependencies without
cgo and 16 with cgo in both profiles. Ordinary HTTP remained byte
identical to stock Go and passed socket checks at 1, 2, 4 and 8
processors. The concurrent JSON validation and xxhash workload passed
at the same settings across all four builds. HTTP requires the full
service, including serialization and its connection lifecycle.

**Checkpoints `8936d0d2` and `88087131`, Linux/amd64.** A buffered
reader can now assemble complete records using the standard
`ReadBytes` and `ReadString` methods without a recovery handler when
[the accumulated length is bounded](CHECKING.md#owning-a-collection-of-slices).
In 63 mixed reads, stock, ordinary, optimized ownership, no-inline
ownership and debug ownership agreed on all 437,261 output bytes.
Inputs included empty records, malformed UTF-8, NULs, boundaries,
long lines and EOF. [Lifetime tests](rowcount_linux_amd64_test.go)
read two 128 KiB payloads per iteration for 16 iterations. Optimized
and debug builds peaked at 34 live allocations and 271,224 tracked
bytes. All 1,246 optimized and 1,248 debug acquisitions were released.

[Cancellation](frameexchange.go) can drain the elements of a collection
before releasing its backing array. A blocked sender released all 32
live copies on shutdown. The [TCP relay](testdata/tcpbench/records.go)
runs one handler per connection with shared snapshots. The
[shutdown test](workerfile_linux_amd64_test.go) held eight connections
open until the listener refused new ones, then checked the final bytes
on each connection. Ordinary, optimized and debug builds passed at
`GOMAXPROCS=1,4`. The relay uses a [descriptor adapter](testdata/tcpbench/descriptor.go).

Run `python3 testdata/tcpbench/measure.py --handlers --records --snapshots --connections 1024 --rounds 7 --clients 8 --procs 4 --rebuild`
with `STOCK` pointing to Go 1.27.5 and `GOROOT` to the fork. All 28
runs verified 12,092,160 bytes each. Stock and ordinary executables
matched byte for byte. Both checked builds passed the runtime entry
and GC symbol checks. The following are medians across seven shuffled
trials. RSS uses each run's largest sample at 128-connection intervals.

| Profile | Server CPU ms | Connections/s | p50 ms | p95 ms | p99 ms | RSS KiB | Warm build ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 346.32 | 3,083 | 1.424 | 6.484 | 15.077 | 7,512 | 186.32 |
| Ordinary | 370.58 | 3,616 | 1.485 | 5.060 | 8.568 | 7,472 | 176.03 |
| Ownership | 531.55 | 2,404 | 1.891 | 10.062 | 16.319 | 284 | 190.32 |
| Debug ownership | 653.67 | 1,316 | 2.895 | 17.081 | 30.151 | 300 | 174.62 |

The identical binaries show substantial timing variation on this
shared host. Investigate CPU cost, throughput and tail latency under
isolated load. Finite RSS samples cannot establish a memory bound.
Earlier `--collect` trials used a separate, hand-assembled reader.

The [HTTP service](testdata/compat/httpservice) still fails in 13
packages without cgo and 16 with cgo in both ownership profiles.
Ordinary and stock binaries matched and the ordinary service passed
the socket suite with 1, 2, 4 and 8 processors. At the same settings
the [JSON validation and xxhash workload](testdata/compat/observed.go)
ran in all four profiles. Standard HTTP, JSON serialization, context
cancellation, networking and full dependency support remain open.

**Checkpoint `14af8e6f`, Linux/amd64.** [String results](texttuple_test.go)
can now merge across branches and loop backedges, including a pair
assigned by a single call. A [mapping trace](snapshot_linux_amd64_test.go)
observed all five payload acquisitions and their exact releases across
three iterations. A subsequent read of a displaced view is rejected.
Separate two- and four-result split tests observed one backing
allocation each, including when only the last output survived.
The split-signature model passed 50,000 fuzz executions.

A cross-package parser applied every eight-step sequence of four
operations to four inputs, for 262,144 records. It combined splitting,
case conversion, trimming, replacement, early return and a sentinel
error. Stock, ordinary and both ownership profiles produced identical
output. Repeated runs of the stock and both ownership binaries at
`GOMAXPROCS=1,2,4,8` matched every line count and output digest.
These settings exercise execution configuration. The parser is serial.

Both ownership profiles of the [HTTP service](testdata/compat/httpservice)
still report errors in 13 packages without cgo and 16 with cgo.
The checked `strconv` build now reaches cursor length, allocation size,
buffer growth and reassignment checks inside the unquoting code.
Media-type result provenance, buffered receivers, shared graphs and
native dependencies still block integration. The ordinary binary
matched stock and passed the socket tests at 1, 2, 4 and 8 processors.
The JSON validation and xxhash application also ran at all four
settings in all four profiles. The standard service gate remains open.

**Checkpoint `ddfb588d`, Linux/amd64.** A [header parser](texttuple_test.go)
using `strings.Cut`, `strings.TrimSpace`, `strings.ToLower` and a sentinel
error now runs across a package boundary. The compiler verifies a
separate obligation for every returned string. Checked error text and
identity remain static. [Negative tests](snapshotaudit_test.go) include
duplicate moves, replaced results, branch-dependent saves and releases
after transfer. The [signature model](texttuple_internal_test.go) passed
50,000 fuzz executions, including signatures with a final error.

On 128 valid and 128 malformed inputs, stock, ordinary, optimized
ownership and debug ownership runs agreed. Each valid input contained
a 131,073-byte key and a 131,073-byte value. The optimized executable
mapped and released 256 payloads, with at most two live at once.
The debug executable also mapped and released its stack. The stock
and ordinary executables were byte-identical. Median elapsed time
was 68.64 ms for stock and 62.96 ms for ownership, with 63.73 ms and
60.84 ms of CPU respectively. These are seven shuffled process runs
after warmup at `GOMAXPROCS=1` on a shared host. The measurement applies
only to this parser and includes startup.

The [standard server](testdata/compat/httpservice) remains blocked in
both ownership profiles, with 13 reporting packages without cgo and 16
with cgo. The same five of 17 separate dependency probes ran. Named
results now cover dominating writes, but the parser paths in `strconv`
and `internal/mediatype` still require lifetime proofs across joins.
Other blockers include buffered receiver ownership, intrusive lists,
native dependencies, context, reflection and JSON serialization.
The ordinary server matched stock byte for byte and passed the socket
checks at 1, 2, 4 and 8 processors. The separate JSON validation and
xxhash workload ran in all four build profiles at the same settings.
The server gate still requires concurrent requests with shared state,
JSON, cancellation, deadlines, connection reuse, errors and graceful
shutdown in the GC-free executable.

**Checkpoint `631c5976`, Linux/amd64.** The checked service build
now compiles `net/http/internal/ascii` with its original source.
[Mixed results](texttuple_test.go) carry a complete owned string
alongside plain values across packages. A [mapping audit](snapshot_linux_amd64_test.go)
covers transfer, a surviving substring, discards, loops and cleanup
on both sides of a panic. A signature model checked 50,000 fuzz inputs.

An isolated harness imported an unchanged copy of the standard
`ascii/print.go` under a local module path. It forwarded `ToLower`
and compared the returned text and status with expected values.
The ordinary and stock binaries matched byte for byte. Optimized and
debug ownership builds agreed on every output. With 131,073-byte inputs
both profiles mapped and released 128 payloads with only one live at
a time. The debug build also mapped and released its stack. Smaller
inputs fit in the static pools, where syscall counts cannot establish
individual lifetimes.

Each row is the median of seven shuffled process runs after a warmup
pair at `GOMAXPROCS=1`. Each iteration also checks an invalid key.
Times include process startup and are in milliseconds.

| Valid bytes | Iterations | Stock elapsed | Ownership elapsed | Stock CPU | Ownership CPU |
| --- | --- | --- | --- | --- | --- |
| 12 | 25,000 | 7.13 | 2.27 | 6.88 | 1.78 |
| 8,193 | 128 | 7.39 | 3.03 | 7.48 | 2.66 |
| 131,073 | 128 | 71.69 | 44.57 | 71.63 | 43.93 |

These local comparisons include the selected ownership library
implementations and do not isolate compiler costs. The end-to-end
performance gate remains open. The ordinary service still matched stock
and passed the socket checks at 1, 2, 4 and 8 requested processors.
The checked stream passed at the same settings. The same five dependency
probes run. The standard HTTP server still fails to build in both
ownership profiles, with 13 reporting packages without cgo and 16
with it. The remaining work includes mixed error and data lifetimes,
buffered receivers, linked records, initialization and verified native
operations. The exit test requires serving concurrent requests through
the standard APIs with JSON, shared state, cancellation, deadlines,
connection reuse, error handling and graceful shutdown.

**Checkpoint `9f101f97`, Linux/amd64.** The HTTP build now compiles
`math/bits`, including the checked division path. Both ownership
profiles still reject the [service](testdata/compat/httpservice).
Without cgo the compiler reports errors in 14 packages. Four are
newly visible beyond the earlier failure. With cgo it reports 16
packages, including `internal/strconv` in place of `math/bits`. These
counts describe where compilation stopped. They do not measure
compatible packages.

| Newly exposed path without cgo | Required capability |
| --- | --- |
| `bufio` | Transfer record fields through methods while preserving buffered data, loans and cleanup. |
| `strconv` and `internal/mediatype` | Carry sentinel identity and retained error data across record construction, calls and mixed results. |
| `net/http/internal/ascii` | Transfer string storage through multi-result returns and distinguish an owned result from a borrowed view. |

Stock and ordinary HTTP executables matched byte for byte and passed
the socket tests with 1, 2, 4 and 8 requested processors. The separate
[JSON stream](testdata/compat/observed.go) ran in both ownership
profiles at all four settings. The same five of seventeen dependency
probes ran as before. Networking, context cancellation, reflection,
JSON marshaling and the complete standard HTTP workload remain open.

Of the thirty recovery probes described below at `c2e73803`, 21 now
match stock in both ownership profiles. Eight of ten branch controls
match. The nine rejections are three ambiguous or dynamic messages
and the six pointer replacement and interface assertion cases. All
forty ordinary binaries matched stock. An independent integer model
compared 65,536 dividend and divisor triples at each of 32 and 64 bits.
Both ownership profiles and stock matched on quotients, remainders
and recovery decisions, including zero divisors and quotient overflow.
The [package test](panicflow_test.go) also forwards the result through
a second archive. No performance claim follows from these checks.

**Checkpoint `c2e73803`, Linux/amd64.** The scheduler now
[submits descriptor calls together](RUNTIME.md#submitting-descriptor-calls)
when a group of I/O workers can resume on their own threads. The linker
verifies the separate paths for starting and waking helpers. Removing
or duplicating a submission fails the link. The scheduler tests check
the dispatch bound, early submission for unrelated work, deadline
expiry, acknowledgments and slot reuse. Component race tests passed.
Three runtime fuzz targets exercised processor loans, descriptor
indices and masks for 30,000 executions each.

The [TCP service](testdata/tcpbench/handlers.go) with atomic snapshots
and buffered record assembly served 8,192 connections in each of three
runs with 16, 32 and 64 clients at 1, 4 and 8 requested processors,
respectively. Each run returned 96,737,280 bytes. All 189 samples taken
between groups of 128 connections showed four descriptors and seven
threads. Maximum sampled RSS was 324, 380 and 448 KiB respectively.
These samples miss peaks inside a group and do not establish a bound
for arbitrary workloads.

Seven shuffled comparisons used the same harness and 512 connections
per trial with `--handlers --collect --snapshots`. The baseline is
`a5237d1d`. Each pair shows baseline and new medians.

| Processors | Clients | Connections/s | Client p99 ms | Server CPU ms |
|---:|---:|---:|---:|---:|
| 1 | 8 | 1,000 → 1,831 | 53.67 → 21.31 | 824 → 446 |
| 4 | 1 | 1,911 → 1,765 | 2.23 → 2.44 | 190 → 209 |
| 4 | 8 | 1,595 → 2,874 | 33.34 → 12.79 | 455 → 250 |
| 4 | 16 | 1,059 → 1,906 | 73.17 → 33.34 | 535 → 343 |

In three traced 32-connection trials at four processors and eight
clients, the median futex count fell from 7,840 to 1,298 with 5,965
reads and 1,506 writes in every trial. A longer single-client check
over 15 trials of 1,024 connections gave 1,687 and 1,673 connections/s,
3.04 and 3.19 ms p99, and 378 and 406 ms CPU. The distributions overlap.
Keep single-client overhead under investigation.

The separate stock comparison repeated the seven-round snapshot command
at `13434a11` with 1,024 connections and eight clients. Stock and
ordinary binaries matched. Stock delivered 3,510 connections/s at
8.15 ms p99 and 333 ms CPU. Ownership delivered 2,141 at 20.83 ms p99
and 502 ms CPU. Median maximum sampled RSS was 7,800 and 300 KiB and
warm builds took 194 and 179 ms. Local runs shared a host with other
validation. The performance gate remains open.

The concurrent JSON stream still matched stock across all four
processor settings. Seventeen dependency probes have unchanged results.
The ordinary HTTP binary matched stock and passed the socket checks.
The ownership builds still fail in the same 11 packages without cgo
and 16 with it. Closing this gate still requires standard networking,
cancellation, deadlines, reflection and JSON serialization in the
running HTTP service.

With cgo off, `go list -ownership -deps` reports 189 packages for
the HTTP service. Reverse import closures including the package
itself cover 126 for `math/bits`, 125 for `internal/cpu` and 117 for
`internal/abi`. These sets overlap. Each count measures potential
reach before declaration selection. No count predicts successful
builds. The next pass needs to distinguish live external operations,
type references and unused declarations, preserve initialization
and prove the matching runtime and linker contracts for every live
operation.

The HTTP compiler inputs explicitly request `math/bits.Div`.
Stock Go recovers two distinct runtime errors from division by zero
and quotient overflow. Thirty probes combined ten fault or control
paths with printing a recovery comparison, observing its error message
or asserting `runtime.Error`. Ordinary binaries matched stock and both
ownership profiles rejected all thirty. Seven of ten controls that
branch directly on recovery matched stock in both profiles. The
remaining controls stop at the linked division errors, pointer
replacement and an interface assertion. [Local panic lowering](recovery.go)
currently drops the payload after evaluating it. A general design must
carry the dynamic type and ownership of observable values through
defers, recovery, replacement and rethrow, and release them exactly
once on every exit.

**Checkpoint `13434a11`, Linux/amd64.** The [TCP handlers](testdata/tcpbench/handlers.go)
now share counters implemented in a separate package. The compiler checks
the imported methods against each actual receiver, including nested
records and constant array elements. Both the lock and atomic snapshot
implementations passed the socket drain tests. The [event stream](testdata/compat/observed.go)
combined eight workers, reusable buffers, JSON validation and xxhash v2.3.0.
It agreed with stock on 32,768 valid records, 2,048 truncated records and
the checksum in both ownership profiles at 1, 2, 4 and 8 requested processors.

All 23 paired local and imported receiver programs matched ordinary Go
with and without optimization. Across 1,888 executions of the imported
variants the harness checked results, stock and ordinary binary identity,
ownership entry points and selected GC symbols. Four compiler fuzz targets
covered guards, transfers, joins and scheduling for 30,000 executions each.
Runtime component race tests and emulated arm64 analysis tests passed.
These checks leave independent lifetime verification, race detection in
ownership executables and native arm64 execution open.

The [HTTP service](testdata/compat/httpservice) passed on byte-identical
stock and ordinary binaries at the same four processor settings.
Both ownership profiles failed in 11 packages without cgo and 16 with
cgo. Exporting typed method bodies removes the immediate
`internal/singleflight` diagnostic without cgo. Using a live group
still requires a proof for map entries shared with dynamic waiters.
The gate requires the unmodified service to run with standard networking,
request cancellation, deadlines, JSON decoding and encoding, reflection,
connection reuse and graceful shutdown.

The [TCP benchmark](testdata/tcpbench/measure.py) measured loopback
connections, separate from HTTP. Run with `GOMAXPROCS=4` and
`--handlers --collect --rounds 7 --connections 1024 --clients 8 --procs 4 --rebuild`,
then repeat with `--snapshots`. Each trial transferred 12,092,160 bytes.
Values are medians of seven trials, with the maximum sampled resident
size taken within each trial.

| Counter | Build | Connections/s | Client p99 ms | Server CPU ms | System ms | Warm build ms | RSS KiB |
|---|---|---:|---:|---:|---:|---:|---:|
| Mutex | Stock | 3,207 | 6.88 | 409 | 262 | 167 | 7,800 |
| Mutex | Ownership | 1,672 | 32.58 | 883 | 727 | 155 | 296 |
| Atomic | Stock | 3,950 | 5.81 | 343 | 257 | 202 | 7,732 |
| Atomic | Ownership | 1,750 | 32.69 | 915 | 773 | 142 | 292 |

The smaller sampled footprint comes with a substantial throughput,
CPU and tail latency regression. Most of the extra server CPU time
is in the kernel. Trace descriptor readiness and worker wakeups under
the same load before attributing the difference to synchronization.
Both performance and bounded memory under sustained load remain open.

**Checkpoint `254075c1`, Linux/amd64.** A worker can now update several
[private values](RUNTIME.md#task-groups-and-results) and return them
together. A later worker can reuse them after a verified join. A
[channel of replies](CHECKING.md#passing-values-through-interfaces-and-channels)
can preserve a concrete interface payload and a nil error. The compiler
checks every send and receive, including whether any other use could
introduce a closed receive or a different payload. A private
[allocation trace](ledger_linux_amd64_test.go) recorded one live
16-byte result at most over 1,024 sequential updates. When a producer
buffered 16 wide replies and the consumer took nine, the trace accounted
for all 16 releases including the seven pending messages. Both ownership
profiles passed.

Five additional worker probes now match stock. They exercise a shared
record with a final or deferred `Done`, a mutable `WaitGroup.Go`
capture, an interface reply, and a type test on a received record.
The remaining cancellation probe still stops at the missing
`time.Time.String` and `time.Duration.String` methods in the
`context` build. The broader package, buffered I/O and result-path
comparisons are unchanged. The [standard HTTP service](testdata/compat/httpservice)
passed on identical stock and ordinary binaries at 1, 2, 4 and 8
requested processors. The two ownership profiles still fail in 12
packages without cgo and 16 with it. In particular, local result
delivery does not establish the shared lifetimes of `internal/singleflight`.
Closing this gate requires the actual HTTP service, including standard
networking, request cancellation, reflection, JSON and shutdown.

Seventeen programs matched stock across the four processor settings.
The harness checked ordinary binary equality, ownership entry points
and the absence of selected heap and collector symbols. Differential
checks found and corrected two ordering differences. The compiler now
captures the type-switch variable before a case can overwrite its source,
and keeps message operands together through Go's ordinary evaluation
order pass. [Mutation tests](channeljoin_internal_test.go) on AMD64 and
emulated ARM64 rejected permuted, missing and repeated fields as well
as hidden receives. The [slice controls](prefix_test.go) distinguish an
invariant inner loop from a guard change or break that can reach a stale
index. General alias analysis, arbitrary interface shapes, exceptional
paths and native execution on additional platforms remain open.

**Concurrent responses.** From [bench](testdata/bench) run
`GOMAXPROCS=4 python3 measure.py /path/to/fork/bin/go --stock-go /path/to/stock/bin/go --workload responses --samples 12`.
Repeat with one requested processor. [Four producers](testdata/bench/responses/main.go)
publish 65,536 replies in total. The consumer checks both the values
and their sums. Times include process startup, and p95 covers processes,
not individual replies. RSS is the median sampled peak from separate
runs. These results do not measure HTTP or establish parallel scaling. Ownership used about
one CPU at both settings. Some compiler tests overlapped the first run.
The difference between byte-identical ordinary and stock programs
illustrates local measurement noise.

| Requested processors | Profile | Million replies/s | CPU ms | Wall ms | p95 ms | RSS KiB | Compiler ms | Linker ms |
| ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | Stock | 8.65 | 7.69 | 7.57 | 13.44 | 2,720 | 16.18 | 100.73 |
| 1 | Ordinary | 9.80 | 6.64 | 6.69 | 10.36 | 2,718 | 13.60 | 102.51 |
| 1 | Ownership | 13.85 | 4.44 | 4.73 | 8.63 | 162 | 14.13 | 46.29 |
| 4 | Stock | 8.76 | 10.02 | 7.48 | 32.90 | 2,884 | 10.49 | 79.91 |
| 4 | Ordinary | 8.74 | 10.31 | 7.50 | 10.61 | 2,880 | 9.61 | 74.27 |
| 4 | Ownership | 14.49 | 4.32 | 4.52 | 7.26 | 160 | 10.70 | 37.34 |

The earlier fragmented TCP relay remains a separate performance gate.
In additional traces at `339e245a` with 32 connections, eight clients
and four processors, stock and ownership performed 5,969 and 5,965
reads respectively. Ownership made 12,742 futex calls against 110 on
stock. Separate queue traces placed most waits on helper job words.
Tracing affects scheduling. Require fresh untraced throughput, CPU,
latency and memory comparisons under load after scheduler changes.

**Checkpoint `e4ab8635`, Linux/amd64.** A [deadline callback](atomicvaluetext_test.go)
published a new configuration, status record and error before closing
a shared channel. All 32 waiting workers observed the new state. The
controller retained the old configuration. An additional TCP experiment
replaced the [handler server](testdata/tcpbench/handlers.go) stdin stop
with a 500 ms listener shutdown and the same state transitions. Across
stock, ordinary and both ownership builds at 1, 2, 4 and 8 requested
processors, eight established clients finished after new connections
were refused. Each run delivered 65,544 bytes and reported the expected
drain state and deadline cause. This experiment used TCP directly.

Three additional application probes now match stock on immutable
pointer publication, text records and error publication. The broader
package, buffered I/O and result-path comparisons are unchanged.
[Shared call](../../../../internal/singleflight/singleflight.go)
lifetimes, interface replies and dynamic worker results still fail.
The [unmodified HTTP service](testdata/compat/httpservice) passed on
byte-identical stock and ordinary builds at all four processor counts.
Both ownership profiles still fail in 12 packages without cgo and 16
with cgo. The standalone `context` build still needs `time.Time.String`
and `time.Duration.String`. Standard cancellation trees need dynamically
allocated channels and error payloads, parent and child lifetime proofs
and callback retirement. The service also needs runtime metadata,
standard networking, reflection, JSON encoding and decoding. Require
the same end-to-end tests under load in both profiles for closure.

A [separate control-flow model](versioncommit_internal_test.go) checked
retry edges on AMD64 and emulated ARM64. [Storage checks](publicationvalue_test.go)
retained the initial snapshot over 100,000 conditional replacements
without heap allocation. Fourteen applications matched stock output
across the four processor settings. The harness checked ordinary binary
equality and the serial or scheduled ownership entry as appropriate.
Neither ownership profile referenced ordinary heap allocation, GC
startup, background marking or write barrier helpers in those programs.
Arbitrary lifetime inference and independent safety verification remain
open.

**Conditional updates.** From [bench](testdata/bench), run
`GOMAXPROCS=4 python3 measure.py /path/to/fork/bin/go --stock-go /path/to/stock/bin/go --workload casupdate --samples 12`.
Four writers perform 524,288 successful updates in total, checking the
sequence sum and the original version. Medians include process startup.
CPU is process CPU time. RSS is the sampled peak from separate runs.

| Requested processors | Profile | Million updates/s | CPU ms | Wall ms | RSS KiB | Compiler ms | Linker ms |
| ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | Stock | 32.44 | 16.35 | 16.16 | 6,272 | 18.02 | 111.04 |
| 1 | Ownership | 37.71 | 13.60 | 13.90 | 152 | 17.01 | 45.27 |
| 2 | Stock | 19.76 | 45.22 | 26.54 | 6,558 | 13.19 | 86.88 |
| 2 | Ownership | 42.10 | 12.21 | 12.45 | 154 | 13.56 | 42.23 |
| 4 | Stock | 9.60 | 198.04 | 54.60 | 7,490 | 13.84 | 72.33 |
| 4 | Ordinary | 9.72 | 193.76 | 53.97 | 7,250 | 10.95 | 78.59 |
| 4 | Ownership | 39.60 | 12.79 | 13.24 | 152 | 13.01 | 40.63 |

The writers contend for one cell. With four processors requested,
ownership execution used about one CPU and stock used about 3.5.
Contention and allocation both differ. This result cannot establish a
parallel scaling benefit.

**TCP comparison.** Seven rounds of the handler benchmark with the
`--collect --snapshots` command below delivered 12,092,160 bytes per
profile per round. The lower resident set still comes with substantially
higher CPU time and tail latency. Closing the performance gate requires
isolating and resolving scheduler and descriptor handoff costs and
repeating the comparison on the standard HTTP workload.

| Profile | Connections/s | CPU ms | p50 / p95 / p99 ms | RSS KiB | Build ms |
| --- | ---: | ---: | ---: | ---: | ---: |
| Stock | 4,263 | 363 | 1.39 / 3.91 / 5.62 | 7,628 | 159 |
| Ordinary | 4,462 | 358 | 1.35 / 3.91 / 5.23 | 7,768 | 172 |
| Ownership | 1,608 | 999 | 2.23 / 18.06 / 44.04 | 296 | 143 |
| Ownership debug | 1,315 | 1,108 | 3.20 / 22.26 / 40.79 | 312 | 129 |

**Checkpoint `584da1db`, Linux/amd64, contract v200.** The
[notification test](atomicvaluechannel_test.go) launches 32 workers
with individual timeouts. Each reads a channel from an atomic cell.
The controller replaces the channel and two independent callbacks
close the old and new channels. All workers received a signal before
timeout. Stop reported that both callbacks had started. A separate
[race test](callbacktimer_linux_amd64_test.go) checks that a successful
Stop prevents entry and that a losing Stop cannot claim the timer again.

Both ownership profiles now match stock on published notifications,
including receive-only channels, record fields read directly from a
channel, callback execution and cancellation. Error publication,
interface replies, shared calls and context cancellation remain open.
Twelve signal, timer and shutdown workloads matched stock at 1, 2, 4
and 8 requested processors. Each ordinary binary matched stock byte for
byte. Both ownership builds used the handoff entry and lacked ordinary
heap allocation, GC start, background mark and write barrier symbols.
The linker rejected removal of the signal registration, deadline,
claim or close and a duplicate transition. The portable analysis suite
passed under ARM64 emulation. This provides no ARM64 execution support.

The unchanged [HTTP service](testdata/compat/httpservice) passed over
real connections on stock and ordinary Go at all four processor counts.
Both ownership builds still fail in 12 packages without cgo and 16 with
it. The standalone `context` probe now reaches `time.Time.String` and
`time.Duration.String`. A formatting implementation alone cannot prove
the lifetimes of the cancellation tree, errors or callback captures.
The service also needs verified runtime metadata and external operations,
shared call and list lifetimes, and standard networking and JSON paths.
Keep the gate open until both ownership profiles pass the same service
tests under load with bounded memory, cancellation and graceful shutdown.

The [TCP workload](testdata/tcpbench/handlers.go) below measures the
existing server path independently of callback dispatch. Medians from
seven rounds with the same command, profiles and byte checks as
`89dc1e89` show a persistent CPU and tail latency cost.

| Profile | Connections/s | CPU ms | p50 / p95 / p99 ms | RSS KiB | Build ms |
| --- | ---: | ---: | ---: | ---: | ---: |
| Stock | 3,882 | 391 | 1.48 / 4.37 / 7.03 | 7,752 | 171 |
| Ordinary | 3,987 | 365 | 1.44 / 4.02 / 6.16 | 7,660 | 164 |
| Ownership | 1,628 | 784 | 2.61 / 14.80 / 28.12 | 296 | 175 |
| Ownership debug | 1,556 | 982 | 2.70 / 16.93 / 29.24 | 312 | 160 |

The [archive checks](linkheader_test.go) at `26b9fafe` distinguish
bounded strings from formal references and reject truncated bounds.
Rerun the complete toolchain suite on the pushed revision before
treating the earlier archive test failures as closed in CI.

**Checkpoint `89dc1e89`, Linux/amd64.** The [TCP service](testdata/tcpbench/handlers.go)
publishes active connections and byte totals together using
[atomic.Value](testdata/tcpbench/snapshots.go). Workers compete to
install the first record and retry replacements. The shutdown test
closes the listener with eight clients holding partial frames at one
and four processors. A separate [allocation check](atomicvalue_test.go)
retained the first copy over a million swaps without a heap allocation.
The [control-flow model](atomicvalueflow_internal_test.go) checked
1,000 three-operation sequences on AMD64 and emulated ARM64.

Run from [tcpbench](testdata/tcpbench) with `STOCK` set to the Go 1.27.5
root and `GOROOT` set to the rebuilt fork. Use
`python3 measure.py --handlers --collect --snapshots --rounds 7 --connections 1024 --clients 8 --procs 4 --rebuild`.
Each round checks 12,092,160 bytes per profile over real TCP connections.
Medians include server CPU, client latency, the largest sampled resident
set in each run and warm build time. The harness checks stock and ordinary
binary equality and verifies the ownership entry and absence of ordinary
allocation and GC symbols in both ownership builds.

| Profile | Connections/s | CPU ms | p50 / p95 / p99 ms | RSS KiB | Build ms |
| --- | ---: | ---: | ---: | ---: | ---: |
| Stock | 4,120 | 352 | 1.51 / 4.16 / 6.51 | 7,704 | 202 |
| Ordinary | 3,683 | 400 | 1.66 / 4.34 / 6.27 | 7,760 | 176 |
| Ownership | 1,624 | 871 | 2.31 / 18.93 / 32.24 | 300 | 188 |
| Ownership debug | 1,435 | 868 | 2.93 / 16.52 / 36.29 | 320 | 187 |

Removing `--snapshots` restores the mutex counters. The throughput gap
persisted at 1,611 versus 3,594 connections/s for ownership and stock.
The difference between identical control binaries shows run-to-run
noise. Isolate scheduling, descriptor waits and worker handoffs before
attributing costs to a particular operation. With 16 clients, eight
requested processors and 8,192 connections, each profile delivered
96,737,280 bytes. The optimized ownership server had four descriptors
and at most 348 KiB resident at the sample points. This single stress run
does not establish a sustained memory bound or processor scalability.

**HTTP remains blocked.** Both controls passed the [standard service
checks](testdata/compat/httpservice) with 1, 2, 4 and 8 processors and
identical binaries. Both ownership profiles still failed in 12 packages
without cgo and 16 with it. The standalone `context` probe reaches
`time.AfterFunc` and time formatting. Publication of channels and errors
still needs reference lifetimes across callbacks and cancellation.
Runtime metadata, linked arithmetic failures, shared calls, mutable
lists and assembly remain on the service dependency paths. Require
the unchanged HTTP service to pass in ownership mode before closing
this gate. Rebuild archives for [v199](CHECKING.md#atomic-snapshots).

**Checkpoint `31f81e09`, Linux/amd64.** The unmodified Go 1.27.5
`internal/strconv.Itoa` builds and runs in both ownership profiles.
[The differential program](testdata/decimal/main.go) matched all
690,415 output bytes from stock Go across 37,058 values, including
signed extremes and decimal boundaries. The optimized and debug binaries
use the ownership entry and omit the ordinary allocation and GC entry
points. Rebuild older archives for [the v198 contract](CHECKING.md#choosing-a-result-at-a-call).

The [result tests](resultpath_linux_amd64_test.go) check effects, old
views and allocation lifetimes across packages. The cursor fuzzer
compared guarded decrements against concrete states for 30 seconds.
The ARM64 proof suite ran under QEMU. Neither exercise qualifies an
additional runtime target.

**HTTP remains blocked.** The [service](testdata/compat/httpservice)
passed at 1, 2, 4 and 8 processors on byte-identical stock and ordinary
binaries. Optimized and debug ownership builds still reported failures
in 12 packages without cgo and 16 with it. The standalone `fmt` and
`net` probes got past the internal formatter. The former now reaches
the public `strconv` error sentinel checks. The latter still needs
shared worker results in `internal/singleflight`. Both encounter
runtime metadata and assembly dependencies.

The service graph also requests list mutation, shared calls and
arithmetic with runtime-linked failure paths. Cancellation needs
synchronized publication, timer callbacks and lifetime checks through
shutdown. Keep the gate open until the same service runs on real
connections with ownership enabled, matches all control behaviors,
reclaims resources under sustained load and has comparable CPU, memory,
throughput, latency and build measurements.

**Checkpoint `8f96629f`, Linux/amd64.** A closed dependency graph can
carry a typed collection builder into its caller. Rebuild ownership
archives from before v197. With a recovery handler, a standard
`bufio.Reader` can read a record with `ReadBytes`, refill and return a
second record with `ReadString`. Across 63 inputs, both ownership
profiles matched 437,261 output bytes from Go 1.27.5, including
capacity, nilness and EOF checks. The inputs covered empty records,
buffer boundaries, NULs, malformed UTF-8 and long lines. Both binaries
passed the ownership entry and GC symbol checks.

[Repeated reads](placement_linux_amd64_test.go) peaked at four live
allocations and 121 tracked bytes in both profiles over 256 calls.
All 1,792 optimized and 2,304 debug acquisitions had matching releases.
The ledger also covered a failed allocation size before and after a
successful call. Cursor fuzzing checked reachable offsets against an
independent enumerator. ARM64 coverage is compiler-only under QEMU.

[Buffered record benchmark](testdata/bench/bufrecords/main.go) medians
over 13 samples with two processors on a shared host, including startup.
The workload consumes two records per iteration in memory.
Reproduce from `testdata/bench` with
`GOMAXPROCS=2 python3 measure.py /path/to/fork/bin/go --stock-go /path/to/stock/bin/go --workload bufrecords --samples 13`.

| Mode | Million records/s | Process CPU ms | Sampled peak RSS KiB | Compiler ms |
| --- | ---: | ---: | ---: | ---: |
| Stock | 2.86 | 23.91 | 6,464 | 21.47 |
| Ordinary | 3.03 | 24.17 | 6,452 | 15.15 |
| Ownership | 5.06 | 12.07 | 68 | 54.19 |

Compiler time increased. The workload includes caller-side method
expansion and frame verification. Isolate their costs before drawing
a causal conclusion. Sampling may miss short peaks. HTTP throughput,
latency and memory under concurrent load remain unmeasured in ownership
mode.

**HTTP gate remains open.** [Service controls](testdata/compat/httpservice)
passed on byte-identical stock and ordinary builds at 1, 2, 4 and 8
processors. Optimized and debug ownership builds still reject the
same 12 packages without cgo and 16 with it. The existing unguarded
buffered probes still fail because completed fragment lengths lack a
proved total bound. A separate probe that reuses a result when the
callee can leave it at zero still lacks a lifetime proof. Close these
with checked aggregate length and output-state analysis. The service
also needs shared list and in-flight request lifetimes, native worker
and timer cancellation, checked runtime boundaries and reflection.
Require the full service tests, including connection reuse and graceful
shutdown, on both checked builds before closing this gate.

**Checkpoint `dc6c4d1e`, Linux/amd64.** An imported helper can grow a
caller-owned buffer, including through forwarding calls and early exits.
A fresh string result can carry a byte-length requirement back to callers.
The [checker](CHECKING.md#returning-a-growing-slice) checks the original
arithmetic before accepting an allocation. A converted string's length
does not establish the capacity of its byte slice. Rebuild ownership
archives from before v196.

The previous 14 formatting and growth probes moved from 8 to 13 matching
stock Go in both ownership profiles. The remaining program exposes a
capacity changed by growth. The extended sample matched on 20 of 21.
Eight cross-package executions agreed and both profiles rejected the
four controls for stale views, changed capacity and indirect use.
For 128 inputs, three quoting APIs emitted the same 436,514 bytes as
stock Go. These included long inputs, arbitrary bytes, malformed UTF-8,
NULs and non-BMP characters. [Allocation accounting](builderinput_linux_amd64_test.go)
covered repeated quoting and appending. The [broadcast](testdata/bench/broadcast/main.go)
and [quoting](testdata/bench/quotetext/main.go) executables passed the
[entry and GC symbol checks](testdata/compat/measure.py) in both profiles.
ARM64 validation covers compiler proofs under QEMU only.

The standard API sample still runs 5 of 17 programs. The `net/netip`
address probe no longer reports `strconv` but still stops at `internal/abi`
and `internal/cpu`. This understates the work ahead. [Address identities](../../../../net/netip/netip.go)
use [canonical values](../../../../unique/canonmap.go) with weak references
and runtime cleanup. Verify identity across concurrent lookups, invalidation
before reclamation and bounded memory under address churn. A live
`internal/singleflight` call also shares an interface result with multiple
waiters. The last exit, including cancellation, must release the retained
value exactly once. Other blockers include typed receiver and error
effects in buffered I/O, timer callbacks in context, mixed string
results in internal formatting, reflection and unavailable `json.Marshal`.

The [HTTP controls](testdata/compat/httpservice) passed on stock and
byte-identical ordinary Go at 1, 2, 4 and 8 processors. Both checked
builds still reject the service in 12 packages without cgo and 16 with it.
The service gate remains open.

To reproduce the quoting measurements, set `STOCK` to Go 1.27.5 and
`FORK` to this tree. Run from this directory on Linux/amd64.

```sh
GOMAXPROCS=1 CGO_ENABLED=0 GOFLAGS=-buildvcs=false \
  python3 testdata/bench/measure.py "$FORK/bin/go" --stock-go "$STOCK/bin/go" \
  --workload quotetext --samples 7
```

The harness uses the driver's link configuration, including private runtime
archives. Each process makes 98,304 calls. These are seven-sample medians
on a shared host. Compile and link times exclude rebuilding dependencies.
Peak RSS comes from separate process samples.

| Build | Compile ms | Link ms | CPU ms | Elapsed ms | Quotes/s | Peak KiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 14.50 | 118.22 | 27.75 | 27.42 | 3,585,222 | 6,424 |
| Ordinary | 15.20 | 97.16 | 26.03 | 26.28 | 3,741,307 | 6,520 |
| Ownership | 11.32 | 45.37 | 25.09 | 25.36 | 3,876,478 | 72 |

The elapsed-time intervals overlap. Median compiler peak RSS rose from
19,972 KiB on stock Go to 24,016 KiB in ownership mode. This sample
cannot establish an overall speedup or a long-running memory bound.

**Checkpoint `666c74a1`, Linux/amd64.** The [TCP relay](testdata/tcpbench/collect.go)
now calls a helper that returns an owned collection and the reader's
error. The [compiler](collectionresult.go) places each owning result
in a fresh caller slot. [Tests](collectionresult_linux_amd64_test.go)
cover nested calls, early loop exits, disjoint owners, borrowed siblings,
named outputs and a private method in a dependency. Across 100 batches
the ledger verified at least 4,950 acquisitions and a peak between 99
and 105 live allocations. Both profiles rejected duplicate transfers,
retained rows, conflicting roots and a view of a moved allocation.

At `0abf0c3a`, [descriptor helpers](RUNTIME.md#borrowing-the-idle-p)
can retry a full processor offer within the runtime spin budget.
The [loan model](../../../../runtime/ownership_schedule_linux_amd64_test.go)
completed 222,487 fuzz executions in 30 seconds. In five shuffled
256-connection trials with four processors and eight clients, median
throughput changed from 1,643 to 1,769 connections/s. With 32 clients
it fell from 831 to 820 and p99 rose from 153.244 to 155.262 ms.
These short samples do not establish a general speedup.

The table below repeats the 1,024-connection protocol at `666c74a1`
with the helper in place. Run
`python3 testdata/tcpbench/measure.py --collect --handlers --connections 1024 --clients 8 --rounds 5 --rebuild`
from this directory with `GOROOT` set to the fork and `STOCK` to Go 1.27.5.
Each trial verified 12,092,160 echoed bytes. The table shows medians
at four processors, including the median of peak RSS samples per trial.

| Build | Connections/s | Server CPU ms | p50 ms | p99 ms | Peak KiB | Warm build ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| stock | 3969 | 367.43 | 1.465 | 5.948 | 7820 | 171.2 |
| ordinary | 3600 | 382.23 | 1.435 | 8.463 | 7860 | 161.7 |
| ownership | 1624 | 887.75 | 2.342 | 28.206 | 292 | 152.6 |
| debug | 1665 | 972.99 | 2.63 | 35.227 | 308 | 228.5 |

Optimized ownership served 41% of stock throughput, used 2.42 times
the CPU time and had 4.7 times the p99 latency. This remains a
performance gap. The finite runs do not prove bounded memory.

The [standard HTTP service](testdata/compat/httpservice) passed at one,
two, four and eight processors on stock Go and the byte-identical ordinary
build. Both ownership profiles still stopped in 12 dependency packages
without cgo and 16 with cgo. Five of 17 dependency probes ran. The
buffered TCP relay still uses a descriptor adapter. Passing the HTTP gate
requires standard networking, shared state, JSON, deadlines, cancellation
and graceful shutdown on real connections in both ownership profiles.
Upstream `ReadBytes` and `ReadString` still need the receiver's interface
and buffer effects to survive specialization of the whole call chain.

**Checkpoint `1967d471`, Linux/amd64.** The [buffered TCP service](testdata/tcpbench/collect.go)
can retain an entire record while the reader reuses its buffer. Each
handler reads fragments with `bufio.Reader.ReadSlice`, saves private
copies with `bytes.Clone`, joins them and writes through `bufio.Writer`.
The [handler](testdata/tcpbench/handlers.go) uses synchronized shared
state. The [shutdown test](workerfile_linux_amd64_test.go) waits for
eight active clients, stops accepting connections, then verifies each
client's last unterminated record with one and four processors.

The [compiler tests](rows_linux_amd64_test.go) exercise named moves,
generic clones, source mutation, nonempty loop proofs and early exits.
The independent allocation ledger checks that 2,500 simultaneous row
allocations retire across repeated calls. The [runtime test](../../../../runtime/ownership_linux_amd64_test.go)
covers zero length with storage, a large row and an unrelated spare slot.
The [lowered IR audit tests](pointersliceaudit_test.go) change clone
widths, header uses, backing records and release order. These checks
apply to [private collections](CHECKING.md#owning-a-collection-of-slices).

From this directory, set `GOROOT` to the built fork and `STOCK` to Go
1.27.5. Run `python3 testdata/tcpbench/measure.py --collect --handlers --connections 1024 --clients 8 --rounds 5 --rebuild`.
The following medians cover five shuffled blocks at four processors.
Every run checked 12,092,160 echoed bytes. The harness compares stock and
ordinary binaries byte for byte and checks ownership runtime symbols.
Peak RSS is the highest sampled process high-water mark per run.

| Build | Connections/s | Server CPU ms | p50 ms | p99 ms | Peak KiB | Warm build ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| stock | 3775 | 403.25 | 1.574 | 6.045 | 7928 | 197.0 |
| ordinary | 3537 | 456.71 | 1.617 | 8.508 | 7672 | 196.7 |
| ownership | 1326 | 953.82 | 3.37 | 38.088 | 296 | 192.1 |
| debug | 1576 | 1027.44 | 2.694 | 31.139 | 312 | 257.3 |

Each optimized ownership sample had 4 open file descriptors.
Optimized ownership used less sampled resident memory but consumed
2.37 times the stock CPU time and served 35% as many connections per
second. Its p99 was 6.3 times the stock value. Even identical binaries
showed timing variation. Isolate the costs of handler dispatch, growth
and cross-thread frees before attributing the difference to one cause.
Five finite trials do not establish a bound on resident memory.

The service still uses the [descriptor adapter](testdata/tcpbench/descriptor.go).
The [standard HTTP service](testdata/compat/httpservice) matched the
stock executable in ordinary mode. Optimized and debug ownership
builds stopped in the same 12 packages without cgo and 16 with cgo.
`bufio.Reader.ReadBytes` and `ReadString` still need mixed-result
contracts for owned fragments, the borrowed final window and errors.
The HTTP gate requires standard networking, JSON, cancellation and
deadlines together with concurrent load and shutdown.

**Checkpoint `b8f5cdf9`, Linux/amd64.** The compiler now checks
[repeated and nested slice updates](sliceupdate.go) in the caller's
lifetime graph. Immutable [table copies](frozen.go) can supply checked
generic readers. The [search proof](bisection.go) tracks the lower bound
of an insertion point across a local call. Reading a whole group still
requires a matching upper bound and complete groups in static storage.

For every integer from −2 through 0x110001, stock Go and both ownership
profiles produced the same output stream from `strconv.IsPrint`,
`IsGraphic`, `QuoteRune`, `QuoteRuneToASCII` and `QuoteRuneToGraphic`.
Both ownership executables linked the ownership allocator and free
routines. Neither referenced `runtime.mallocgc`, `runtime.gcStart`,
`runtime.gcDrain`, `runtime.gcBgMarkWorker` or `runtime.panicBounds`.
The [allocation ledger](sliceupdate_linux_amd64_test.go) checked repeated
calls with escapes, printable characters, invalid inputs and supplementary runes.
The focused checks, emulated arm64 proofs and separate fuzz runs for
masked indices and capacity propagation passed.

A separate one-processor workload summed the lengths returned by
the three quoting functions for runes 0 through 131071 eight times. The table
reports medians of seven runs per profile and three builds with
warm dependencies and a changed main source file. The two ordinary
binaries were byte-identical. Peak RSS samples come from the child process VmHWM at two-millisecond intervals.

| Profile | Wall ms | CPU ms | Peak KiB | Runes/s | Build ms |
| --- | ---: | ---: | ---: | ---: | ---: |
| Stock | 279.0 | 279.4 | 6,436 | 3,758,304 | 327.1 |
| Ordinary fork | 247.2 | 248.2 | 6,568 | 4,241,632 | 263.2 |
| Ownership | 191.4 | 189.9 | 52 | 5,479,589 | 338.5 |
| Ownership debug | 539.7 | 539.1 | 72 | 1,942,747 | 221.0 |

The byte-identical controls differed by about 12% in wall time.
The optimized ownership build used less CPU in this sample, while
the debug build used more. The small resident sets are especially
sensitive to kernel accounting and sampling intervals. These results
do not establish an application-wide speedup or a memory bound.

The formatting and buffer probes improved from 2 of 14 on `9f5fb962`
to 8 of 14. Whole-string quoting still needs proofs for computed
allocation sizes and transfers. Exported append helpers still need
a checked cross-package growth contract. Reading capacity after
growth remains restricted when stack placement could change it.

The separate application probes stayed at 5 of 17. The unmodified
[HTTP service](testdata/compat/httpservice) passed with stock Go and
the ordinary fork at one, two, four and eight processors. The binaries
matched byte for byte. Both ownership profiles still rejected the
same 12 packages with cgo off and 16 with it on. The HTTP gate
requires the full client workload in both ownership profiles,
including cancellation, connection reuse and shutdown under load.

**Checkpoint `c5bf3bb4`, Linux/amd64.** A worker returning from
descriptor I/O through the runnable queue now gets the same bounded
[poll allowance](RUNTIME.md) as a worker resuming directly on an idle
processor. The 64th poll yields. Publishing a peer ends the interval.
Timed futex waits use the original monotonic deadline, including when
a thread loses CPU time between checking the clock and entering Linux.

The [socket drain test](workerfile_linux_amd64_test.go) starts twelve
readers with private buffers. A deadline withdraws the competing receive,
then a half-close releases the readers. All twelve buffers returned.
In a separate run with 131,073-byte buffers, Linux traces confirmed
the original ten-millisecond deadline and one matching unmap per buffer
after shutdown. Both ownership profiles passed with one and four
processors. Runtime schedule checks, linker checks and 35 seconds of
file loan fuzzing found no disagreement.

Six shuffled rounds used the [line relay](testdata/tcpbench/lines.go)
with four server processors, eight client threads and 1,024 connections
per profile. Run `python3 measure.py --lines --handlers --procs 4 --clients 8 --rounds 6 --rebuild`
from [testdata/tcpbench](testdata/tcpbench) with GOROOT and STOCK as in
[the loopback instructions](CHECKING.md). The comparison also included
the previous verified ownership executable in each shuffle.

| Handler medians | Server CPU (ms) | Connections/s | Client p99 (ms) | Highest sampled RSS (KiB) | Warm build (ms) |
| --- | ---: | ---: | ---: | ---: | ---: |
| Stock Go 1.27.5 | 358.1 | 4,051 | 6.49 | 2,948 | 187.1 |
| Ordinary | 321.8 | 4,183 | 5.23 | 2,962 | 230.4 |
| Ownership at `0b60ac7d` | 804.5 | 1,588 | 33.54 | 240 | — |
| Ownership | 839.2 | 1,608 | 27.19 | 242 | 251.8 |
| Ownership debug | 896.9 | 1,647 | 27.58 | 260 | 252.8 |

A separate instrumented comparison with 256 connections cut median
explicit loop yields from 6,478.5 to 496.5. The previous syscall trace
perturbs scheduling. Without tracing, most descriptor operations already
continued directly. The reduction in yields did not translate into a
reliable speedup. Server CPU regressed in the six-round comparison and
throughput still trails stock. Investigate simultaneous completions and
helper wakeups under load. Keep build and execution costs separate.

In an 8,192-connection run the revised ownership relay returned all
96,737,280 bytes. Across 63 samples RSS ranged from 232 to 252 KiB,
the reported high-water mark was 256 KiB and every sample showed
four descriptors and seven threads. These observations cover one
workload and duration. The long-term bound remains open.

The ordinary HTTP binary matched stock and passed the service tests
with one, two, four and eight processors. Both ownership profiles
still rejected the same 12 packages without cgo and 16 with it.
Shared graph lifetimes, atomic interface publication, timer callbacks,
checked network and reflection dependencies, and JSON serialization
remain on the HTTP path. This checkpoint does not qualify HTTP.

**Checkpoint `ec305977`, Linux/amd64.** The standard buffered reader
and writer now relay newline-delimited data on [TCP sockets](testdata/tcpbench/lines.go).
The reader searches the unexamined suffix after each refill. The
[compiler](cursorindex.go) tracks a signed index relative to that
suffix. It requires a separate success test before advancing the
cursor. A [private copy](joinloan.go) of a borrowed header can move
through the writer's partial-copy loop without changing the owner's
release address. Loop exits preserve the original post statement and
error comparisons preserve left-to-right calls and short circuits.

An independent parser matched the emitted bytes and all 8,590 fragment
lengths and statuses across 384 streams per profile. The [release
test](ledger_linux_amd64_test.go) observed 64 acquisitions and 64 releases
across early returns and EOF, with two objects and 196,610 bytes live
at peak. With the writer enlarged for a separate mapping,
a syscall trace verified 64 matching unmaps in reverse acquisition
order in each ownership profile. Cursor fuzzing completed 45 seconds
without a mismatch. The portable compiler checks passed under ARM64
emulation.

Each profile relayed 12,092,160 verified bytes across 1,024 connections
with four workers and again per round with one handler per connection.
The table reports medians of six shuffled handler rounds with four server processors.
Run `python3 measure.py --lines --handlers --rounds 6 --rebuild` in
[testdata/tcpbench](testdata/tcpbench) with GOROOT and STOCK set as
in [the loopback instructions](CHECKING.md).

| Handler medians | Server CPU (ms) | Connections/s | Client p99 (ms) | Highest sampled RSS (KiB) | Warm build (ms) |
| --- | ---: | ---: | ---: | ---: | ---: |
| Stock Go 1.27.5 | 379.9 | 3,778 | 6.51 | 2,928 | 229.9 |
| Ordinary | 398.6 | 3,458 | 7.24 | 2,936 | 214.9 |
| Ownership | 803.7 | 1,639 | 23.24 | 242 | 174.4 |
| Ownership debug | 871.6 | 1,723 | 25.97 | 256 | 271.7 |

Stock and ordinary binaries matched byte for byte. Ownership reduced
sampled RSS but took 2.1 times the server CPU and sustained 43% of
stock throughput. In a separate traced batch of 128 connections,
read and write counts differed by fewer than five each. Ownership
made 88,524 futex calls and 87,409 clock_gettime calls. Stock made
1,044 futex calls. Trace overhead changes scheduling. Measure the
[handoffs](../../../../runtime/ownership_parallel_linux_amd64.go) and
[readiness checks](../../../../runtime/ownership_readiness_linux_amd64.go)
under load before attributing the difference to either mechanism.
Seven samples per run cannot establish a long-term memory bound.

Seven of twelve buffered API probes matched ordinary Go in both
ownership profiles, up from six. All seven window transfer probes
matched, up from six. Combining owned fragments with the final loan
for `ReadBytes` and `ReadString` remains open. The broader package
check stayed at five of seventeen. `context` still needs atomic
interface publication, callback timers and time formatting. The
standard JSON marshaler is unavailable. Network and reflection
dependencies need validated runtime and assembly boundaries.

The ordinary HTTP executable matched stock byte for byte. Both controls
passed at GOMAXPROCS 1, 2, 4 and 8. Optimized and debug ownership
builds still failed in the same 12 packages without cgo and 16 with
it. Cyclic list storage and shared in-flight calls remain among the
blockers. The HTTP gate requires the unmodified service to pass with
JSON, cancellation, deadlines, shared state, reuse and shutdown.

**Checkpoint `a599dc51`, Linux/amd64.** A [borrowed window](joinloan.go)
can select a different backing array at each exit. The compiler
distinguishes a nil header from an invalidated borrow and checks the
original bindings again after escape analysis. A guarded
`bufio.Reader.Peek` can supply a byte directly after the error test.
The [allocation test](joinloan_linux_amd64_test.go) observed six
acquisitions and six releases with two live objects at peak (196,610
bytes). A separate syscall trace checked release order for dedicated
mappings. Both ownership profiles passed. The loan and cursor oracles
found no disagreement in 30 and 45 seconds respectively. The portable
checks passed under ARM64 emulation.

The [TCP server](testdata/tcpbench/peek.go) uses standard buffered
lookahead on syscall sockets. With four workers, each profile handled
4,096 connections across GOMAXPROCS 1, 2, 4 and 8. Clients verified
261,996 tags per profile and checked every length of an incomplete
final frame. With a [goroutine per connection](testdata/tcpbench/handlers.go)
the server shares counters under a mutex and drains handlers on shutdown.
Run `python3 measure.py --peek --handlers --rounds 6 --rebuild` in
[testdata/tcpbench](testdata/tcpbench) with GOROOT and STOCK set as in
[the loopback instructions](CHECKING.md). Each shuffled round uses
1,024 connections and 65,499 complete frames per profile.

| Handler medians | Server CPU (ms) | Connections/s | Client p99 (ms) | Highest sampled RSS (KiB) | Warm build (ms) |
| --- | ---: | ---: | ---: | ---: | ---: |
| Stock Go 1.27.5 | 133.5 | 4,479 | 4.57 | 2,994 | 170.1 |
| Ordinary | 184.5 | 4,080 | 6.61 | 2,986 | 171.1 |
| Ownership | 268.5 | 3,199 | 8.64 | 248 | 172.0 |
| Ownership debug | 267.3 | 3,814 | 5.35 | 252 | 212.6 |

Stock and ordinary executables were byte-identical. The variation
between those controls limits timing conclusions. Ownership used less
resident memory at the seven sampling points but spent more CPU per
batch in the handler workload. The fixed worker comparison had a
different result (67 ms versus 157 ms stock). Measure handler creation,
thread handoffs and timer costs separately before attributing the
difference. Longer runs are needed to establish memory bounds.

Six of twelve buffered API probes matched ordinary Go in both ownership
profiles, up from five. The broader package probes stayed at five of
seventeen. The standard HTTP controls passed at all four processor
settings. Both ownership builds still reported errors in 12 packages
without cgo and 16 with cgo. The first failures include cyclic lists,
goroutine launches inside singleflight, runtime-linked errors, unsafe
representations and assembly boundaries. Closing this gate requires
the unmodified service and independent [client](testdata/compat/httpservice)
to pass in both profiles, including JSON, request cancellation,
deadlines, connection reuse and graceful shutdown.

**Checkpoint `8b19ee2d`, Linux/amd64.** The compiler tracks the distance
between ordered cursors, distinguishes a short transfer from an empty
buffer and follows copied errors through a flush. The [buffer
tests](bufferflow_test.go) exercise the upstream `bufio.Reader.Discard`,
`Writer.WriteByte` and `Writer.AvailableBuffer` bodies. Both profiles
matched ordinary Go through repeated refills, short writes, EOF with
data, no progress and a combined read, discard, write and flush loop.
The [allocation trace](ledger_linux_amd64_test.go) for 32 transfers
recorded 64 acquisitions and 64 releases with two live buffers at peak
(196,610 bytes). The cursor oracle ran for 45 seconds without a
mismatch. The portable compiler proofs passed under ARM64 emulation,
including the corrected timer wait and cancellation cases.

A fixed-width stream read 32 MiB from memory, checked the sum of
4,194,304 one-byte tags, discarded the intervening bytes and flushed
the tags to `io.Discard`. Across six orderings with ordinary Go as a
third control, median CPU time was 27 ms with ownership and
35 ms with stock Go 1.27.5. This measures buffered processing
only. The timer cost below and service performance gate remain open.

The 17 package probes kept their previous outcomes. Five matched
ordinary Go. `Peek` needs a joined borrow from several exits.
`ReadSlice` needs a bounded search across refills. `ReadString` also
needs owned fragment collection and a borrowed tail to coexist.
The HTTP service still failed to build in both ownership profiles
with 12 packages reporting errors without cgo and 16 with cgo.
Stock and ordinary service binaries were byte-identical and passed
the loopback suite at GOMAXPROCS 1, 2, 4 and 8.

**Checkpoint `c9bc8333`, Linux/amd64.** The [timer model](timer_linux_amd64_test.go)
ran 100,000 operations with identical results in stock, ordinary and
both ownership builds at GOMAXPROCS 1, 2, 4 and 8. Neither ownership
profile emitted an allocation event in the instrumented run. Both
reject replacement method bodies, escaping handles and timestamp
reads. Tests covered withdrawal, shutdown of 65 blocked owners,
clock and wait mutations, readiness under load and TCP drain. The
[pipeline tests](pipeline_test.go) now exercise valid rebinding after
launch and reject duplicate endpoints hidden behind copies or assignments.

Two million operations in the same model took a median 204 ms of CPU
time with ownership and 146 ms with stock across six orderings.
System time was 149 ms and 16 ms respectively. The [clock read](../../../../runtime/ownership_timer_linux_amd64.s)
uses a syscall. Isolate its cost before changing the clock contract.
The performance gate remains open.

The timer probe now matches ordinary Go. The other 16 package probes
kept their previous results. `context` still needs `atomic.Value`,
`time.AfterFunc` and the String methods of Time and Duration. Callback
state must stay live until cancellation wins or the last invocation
returns. Private timers cannot establish that shared lifetime.

The HTTP build still reports 12 failing packages with cgo off and
16 with cgo on in both profiles. Ordinary and stock service binaries
were byte-identical with trimmed paths and empty build IDs. Both
passed the loopback suite at all four processor settings. The gate
requires the same service to build, serve requests, cancel and drain
under ownership with bounded memory.

**Checkpoint `aa119ddc`, Linux/amd64.** Four previously rejected
programs now return 42 through an exported field, a promoted method,
an array element and a `time.Duration` field. Only the middle package
imports the declaring packages. The [combined test](exposure_test.go)
also passed without optimization and rejected an overlapping exclusive
borrow after an edit to the transitive method body. The loader tests
and three 16-second fuzz runs covered import, method and result
dependencies. The [independent graph comparison](../../../go/internal/load/ownershipresult_test.go)
also passed a separate 30,000-execution run.

For the cgo-disabled service build plan, the driver reduced method
requests in 174 import configurations from 49,901 to 933. All other
root names stayed unchanged. In two separate cold caches, the event
index with an additional local method compiled 41 packages apiece.
Renaming that method previously recompiled `main`, `encoding/json`,
`sort` and xxhash. Now only `main` recompiles. Reverting the edit
recompiled no packages in either run. The executables matched byte
for byte across drivers at each step. This measures cache reuse.

All 17 existing package probes kept their previous outcomes. The
HTTP service still fails in 12 packages with cgo off and 16 with it
on in both checked profiles. Stock and ordinary service binaries
matched and passed the loopback test at GOMAXPROCS 1, 2, 4 and 8.
The next gate requires executable contracts for shared state, timers,
runtime data and method dispatch. A smaller build plan alone does
not establish any of those contracts.

**Checkpoint `2619df62`, Linux/amd64.** Both ownership profiles
found all 100,000 keys in the unchanged event index that previously
failed at link time. The [search proof](callbackindex.go) exports an
inclusive endpoint. The caller still has to exclude the end before
reading an element. The debug build also needed a proof for variable
distances from the end of the record. [Tests](position_test.go) compare
with a linear count and reject missing guards, changed headers and
out-of-range offsets. Two 20-second fuzz runs checked reverse indices
and integer bounds. Callback, length summary, induction and flow tests
passed.

The [maintained workload](testdata/compat/eventindex.go) printed
`ok` in all four builds. Both checked profiles recorded one acquisition
and one release of 800,000 bytes in the allocation ledger. Their symbol
tables included the ownership entry point, xxhash and the search routine
and lacked the collector and allocation symbols checked by the harness.
Ordinary and stock binaries matched byte for byte.

| Build | Binary bytes | Cold build s | Median wall ms | Median CPU ms | Sampled peak RSS KiB |
| --- | ---: | ---: | ---: | ---: | ---: |
| Stock Go 1.27.5 | 2,780,066 | 17.02 | 55.30 | 43.12 | 3,168 |
| Ordinary fork | 2,780,066 | 17.82 | 76.06 | 57.40 | 3,120 |
| Ownership | 96,480 | 9.08 | 51.01 | 42.45 | 848 |

One empty build cache per toolchain and mode, cgo off, GOMAXPROCS 2.
Each executable ran once in each of six execution orders. RSS samples
read the process high water mark every two milliseconds. Other tests
ran concurrently. The spread between identical binaries exceeds the
observed wall time difference between stock and ownership. An isolated
comparison is still required for any speed claim.

The HTTP service still fails in the same 12 packages with cgo off and
16 with it on, in both checked profiles. The index uses JSON validation.
Serialization, networking and cancellation remain open.

**Checkpoint `3d9c92f2`, Linux/amd64.** The compiler now verifies
[initialization dependencies](COMPATIBILITY.md#imports-used-only-for-type-checking)
through type-checking archives. The driver reads all upstream `sort`
sources. Integer sorting, order checks and binary search ran successfully.
A live `sort.Slice` call still reached unchecked reflection and was
rejected. Tests changed the live import set and added direct and
transitive initializers without clearing the build cache. Three
12-second fuzz runs covered the import graph and method and function
body selection.

The `context.Background`, cancellation and timeout probes now reach
`context` itself. Checking its source requires `atomic.Value`,
`time.Timer`, `time.AfterFunc` and the string methods of `time.Time`
and `time.Duration`. The other 14 probes kept the same outcomes.
The HTTP service still reported the same first failures in both
ownership profiles, 12 packages with cgo off and 16 with it on.
Ordinary and stock service binaries matched and passed the
connection tests at GOMAXPROCS 1, 2, 4 and 8.

An event index combined `json.Valid`, `xxhash.Sum64` v2.3.0,
`sort.Ints` and `sort.SearchInts`. Ordinary and stock runs found all
100,000 keys. Both ownership profiles rejected a remaining bounds
panic at a guarded result index. Preserve the guard and prove the
lower bound across the call before accepting this workload.

**Checkpoint `71b3deb5`, Linux/amd64.** A [lookup](elementlookup.go)
can borrow an element of a caller's slice across a package boundary.
Each non-nil return must point into that slice. The caller must establish
presence on every path to a use. Writes through a result require an
exclusive loan. A static table stays read-only even when its lookup
helper also serves mutable callers. Summary version 189 requires a
matching compiler, driver, linker and checked archives.

With cgo disabled, `unicode` compiled in both optimized and debug
HTTP builds. The initial failures now span 12 of 189 packages in
the command's dependency graph, down from 13. With cgo
enabled the set stayed at 16 of 190. The standard service still fails
to build in ownership mode. Stock Go 1.27.5 and ordinary fork builds
were byte-identical and passed the [service test](testdata/compat/httpservice/main_test.go)
at GOMAXPROCS 1, 2, 4 and 8. These results provide no checked HTTP
latency, memory or concurrency evidence.

The next integration boundary spans type and initialization dependencies
of reflection, runtime ABI and assembly contracts, linked globals,
shared list nodes and goroutine lifetimes in `internal/singleflight`.
Even reading the error of `context.Background()` reaches
`internal/unsafeheader` and `internal/abi`. Separate passive type metadata
from executable effects and verify each retained operation before
admitting it. Repeat the service tests over real connections in both
ownership profiles, including cancellation and shutdown under load.

The [Unicode comparison](frozenlookup_test.go) checked lower, upper,
title and fold results for every code point and both adjacent values
using caller-supplied Turkish rules and the standard fallback tables.
Optimized, no-inline and debug runs matched the host checksum.
Six executions per optimized mode in all orders gave median user
plus system CPU of 93.6 ms stock, 90.4 ms ordinary and 90.6 ms checked.
Other validation ran concurrently. This small difference cannot
establish a speedup. The checked binary was 57,482 bytes, compared
with 1,912,415 for both ordinary builds.

A [retirement ledger](elementlookup_linux_amd64_test.go) observed
64 separate 65,552-byte allocations in each checked profile, one
live at a time, each containing the final write through the result.
[Independent lowered paths](frameview_test.go) rejected uses after
release and replacement, including a loop backedge. Focused compiler,
driver and linker tests passed. Twelve-second fuzz runs covered
summary decoding, array loan bounds and borrowed stores. The
[benchmark comparison](testdata/compat/measure.py) passed all 248
workloads and matched ordinary executables to stock. General returned
aliases with multiple possible inputs, nested pointer-bearing rows and
unrestricted transfer across goroutines remain open.

**Checkpoint `18a9424d`, Linux/amd64.** Closing a shared channel
and receiving its last message now [end the buffer lifetime](RUNTIME.md#channel-handles-and-buffer-lifetimes)
as soon as both events have occurred. Handles remain observable.
The allocation ledger checked two successive empty, scalar and pointer
queues. Each pair needed at most one allocated ring at a time. Removing
or duplicating the scalar release or wakeup site failed the checked link.

A separate process test filled and drained 16 successive queues of
65,537 integers with one worker per queue, then queried all 16 handles.
Each of seven trials per profile checked the sum of 1,048,592 messages.
Median peak RSS from Linux `VmHWM` was 24,788 KiB with the previous
ownership runtime, 1,600 KiB with either new ownership profile and
10,616 KiB with stock. This measures a finite queue workload. Unbounded
replacement under a lock still requires safe reclamation of the handle
slots and waiter registrations themselves.

The [broadcast benchmark](testdata/bench/broadcast/main.go) now checks
its final count internally and prints the standard success marker.
The stress run repeated the processor and race detector matrix below.
The [ordinary and checked benchmark comparison](testdata/compat/measure.py)
passed for all 248 programs, including 247 benchmark directories.
Both ownership HTTP builds still report the same initial package
failures as `d57579e0`. The ordinary and stock HTTP binaries matched
their previous digests.

An 8,192-connection [buffered TCP run](testdata/tcpbench/measure.py)
measured 3,390 connections/s and 8.425 ms p99 on ownership, compared
with 5,151 and 3.982 ms on stock. The byte-identical ordinary executable
measured 3,930 and 7.067 ms. To check sensitivity to run order, a
second comparison prebuilt all three binaries and ran each permutation
three times with 2,048 connections per trial. The ordinary binary
matched stock and the previous binary matched the `d57579e0` hash.
The table gives medians across 18 runs of each binary.

| Buffered server | Connections/s | CPU ms | p99 ms |
| --- | ---: | ---: | ---: |
| Stock | 4,558.5 | 348.88 | 5.094 |
| Previous ownership | 4,102.5 | 374.84 | 6.014 |
| Current ownership | 4,361.5 | 308.89 | 4.870 |

Across paired trials the median CPU change against stock was −7.09%.
A 10,000-resample percentile bootstrap of paired percentage changes
(seed 669) gave a 95% interval from −20.79% to −0.91%. The intervals
for throughput (−16.67% to +6.19%) and p99 (−18.02% to +62.18%) include
zero. These exploratory intervals describe one host and workload.

This server uses small inline queues. It tests the cost of the
changed exchange paths without allocating a large ring. Scheduling,
system time, and sustained service latency remain open release gates.

**Checkpoint `d57579e0`, Linux/amd64.** The [broadcast service](testdata/bench/broadcast/main.go)
runs 192 readers across three notification channels. It replaces one
handle after closing it and another before closing it. Each group must
return its own identifier before the next group is released. All 524
processes completed, covering 100,608 readers. Each processor setting
(1, 2, 4 and 8) ran 32 trials each for stock, ordinary, optimized
ownership and debug ownership, plus three stock race detector trials.
Both checked binaries used the ownership entry point and passed the
GC symbol checks.

A separate differential run generated 96 functions with swaps, repeated
destinations, saved copies, replacement, branches and loops. All 4,608
reads agreed with the independent handle model in all four builds.
The [ledger test](channelbinding_linux_amd64_test.go) recorded exactly one
release per queued integer across two simultaneously live channels.
Join and close handoff fuzzing ran for 12 seconds each. This establishes
neither a general bound on live channels nor a proof of cancellation
for arbitrary interleavings.

Rebuilding the buffered and framed TCP workloads reproduced all six
ordinary and checked binary hashes from `25bae27c`. The [HTTP service](testdata/compat/httpservice)
passed its client on stock and ordinary builds with 1, 2, 4 and 8
processors. The executables were identical with build IDs omitted.
Optimized and debug ownership builds stopped in the same 13 of 189
packages with cgo disabled and 16 of 190 with cgo enabled. These are
the first reported failures. Further dependencies may fail after them.
The HTTP gate still requires dynamic channel lifetimes, shared graph
ownership, reflection, native I/O, timers and verified runtime boundaries.

**Checkpoint `25bae27c`, Linux/amd64.** The [TCP server](testdata/tcpbench/handlers.go)
keeps its listener descriptor, report channel and shutdown channel on
one receiver. Main starts two methods without explicit arguments. The
listener forwards the report channel to each new handler. The counter
lock and mutable fields keep shared identities. The [drain checks](workerfile_linux_amd64_test.go)
passed on one and four processors in ordinary and both checked builds.
Separate stock runs with the race detector completed 129, 1,024 and
4,096 connections.

The [receiver tests](receiverinput_test.go) check initialization order,
distinct instances, nested launches, channel aliases and timed broadcast.
A separate stress run started 128 readers per process. Each reader waited
on a channel or a one-millisecond timer. Main required the first timeout
before closing the channel. Stock, optimized ownership and debug ownership
completed 24 runs each at one, two, four and eight processors. All 36,864
waits returned. The checked executables passed the runtime symbol checks.
This covers a stable notification channel. A write that replaces it
while readers are live is still rejected.

The [buffered TCP comparison](testdata/tcpbench/measure.py) used
`--handlers --buffered` with eight clients and four processors. Each
long run checked 386,949,120 bytes over 32,768 connections. The final
column uses the median of five separate warm rebuilds with 1,024
connections each.

| Build | Connections/s | Server CPU ms | p99 ms | Sampled RSS KiB | Warm build ms |
| --- | ---: | ---: | ---: | ---: | ---: |
| Stock 1.27.5 | 4,801 | 4,376.50 | 4.532 | 4,144–8,080 | 164.768 |
| Ordinary fork | 4,112 | 5,234.69 | 6.072 | 4,080–8,196 | 177.737 |
| Ownership | 4,687 | 4,514.76 | 4.642 | 248–348 | 153.887 |
| Ownership with `-N -l` | 4,566 | 4,548.98 | 4.626 | 260–360 | 168.322 |

Two 1,024-connection trials with `--frames` gave median throughput of
2,195.0 connections/s on stock and 3,602.0 on ownership. Both TCP
workloads produced byte-identical ordinary and stock binaries. Single
runs cannot establish a memory bound or a general performance gain.

The short trials with rebuilds showed median p99 of 41.977 ms for
ownership and 4.843 ms for stock. Both stock and its byte-identical
ordinary build had individual trials above 75 ms. A second comparison
prebuilt three binaries and ran each permutation three times with 1,024
connections per trial. The hashes matched the previous ownership build
(`e9878f3b`), this ownership build and stock respectively.

| Prebuilt binary | Median connections/s | Median p99 ms | Worst trial p99 ms |
| --- | ---: | ---: | ---: |
| Previous ownership | 4,457.5 | 5.9195 | 8.886 |
| Current ownership | 4,991 | 3.8245 | 24.479 |
| Stock | 4,871 | 3.946 | 6.969 |

The median spike did not persist. The slowest current ownership trial
spent 262.48 of 275.85 CPU ms in the kernel. Investigate scheduling and
system time under controlled load before closing the latency gate.

The [HTTP client](testdata/compat/httpservice) passed with identical
stock and ordinary servers on one, two, four and eight processors.
Both ownership profiles failed in the same 13 packages without cgo and
16 with cgo as at `e9878f3b`. The typed receiver work does not establish
the lifetime of handlers retained by a mux. That requires connecting
registration, active requests, cancellation and shutdown to the last
use of each handler and its captured state.

For channel replacement, track the lifetime of the protected field,
the handle copied out of it and the scheduler registration separately.
A suspended reader keeps its handle live even after the field changes.
Before admitting replacement, force a timeout, notification and worker
exit on both sides of the store. Verify that each waiter detaches once,
old storage is never reused while reachable and retained memory follows
the number of live generations under sustained replacement.

**Checkpoint `e9878f3b`, Linux/amd64.** The [TCP service](testdata/tcpbench/handlers.go)
binds a handler method on one service record before accepting connections.
Listener, handlers and main share its protected counters. The
[drain test](workerfile_linux_amd64_test.go) passed with eight live
connections on one and four processors in ordinary and both ownership
profiles. Stock race builds completed 129, 1,024 and 4,096 connections.

The [method tests](syncmethod_test.go) distinguish receivers with the
same type across callbacks, recursion, closures and worker launches.
They reject receiver replacement, aliases, unguarded updates and nested
acquisition of the same mutex. A separate package with a private receiver
reported 32,640 after 256 calls from concurrent handlers in both checked
profiles. Dynamic receiver graphs and escaping callbacks remain open.

The [buffered TCP workload](testdata/tcpbench/measure.py) used
`--handlers --buffered`, eight clients and four processors. Each long
run checked 386,949,120 bytes over 32,768 connections. The build column
is the median of five warm rebuilds in separate 1,024-connection trials.
The harness checks the ownership entry point and absence of the named
allocator, collector and barrier symbols in each checked binary.

| Build | Connections/s | Server CPU ms | p99 ms | Sampled RSS KiB | Warm build ms |
| --- | ---: | ---: | ---: | ---: | ---: |
| Stock 1.27.5 | 4,373 | 5,043.76 | 5.365 | 4,084–8,188 | 189.643 |
| Ordinary fork | 4,356 | 4,951.42 | 5.342 | 4,140–8,636 | 178.853 |
| Ownership | 4,360 | 5,099.76 | 5.838 | 244–324 | 170.140 |
| Ownership with `-N -l` | 3,667 | 6,005.22 | 9.022 | 264–384 | 163.346 |

Adding `--frames` gave median throughput of 1,855 connections/s
for stock and 3,014.5 for ownership over two 1,024-connection trials.
The long buffered run sampled four descriptors throughout on both
ownership builds. Its optimized p99 was 8.8% above stock, with similar
throughput. System CPU time rose from 3,829.50 to 4,459.08 ms.
Stock and ordinary binaries matched in both workloads. The differences
between their timings illustrate run-to-run variation. These samples
cannot establish a memory bound or a general performance gain.

The [HTTP service](testdata/compat/httpservice) still failed in the same
13 packages out of 189 build targets with cgo off and 16 out of 190 with cgo on.
Both checked profiles reported the same sets. Stock and ordinary binaries matched and passed
at one, two, four and eight processors. Keep the HTTP gate open until
both ownership profiles pass the same client, cancellation, deadline
and shutdown checks with lifetime and memory evidence.

The server creates its counter in `serve` with a live notification
channel. Registering methods with the mux must retain that particular
counter across requests. To prove its lifetime, follow the registrations
until the last handler exits, including shutdown errors. A waiting
request saves the current channel while holding the mutex. Replacing
the field must leave the old channel alive until all readers finish or
cancel. Verify both generations under concurrent updates. The same
distinction between a protected slot and the lifetime of its current
contents applies to in-flight calls in `internal/singleflight` and
connections in an idle pool. The fixed receiver proof alone cannot
justify these transitions.

**Checkpoint `d849a928`, Linux/amd64.** [Shared counters](testdata/tcpbench/handlers.go)
now track active handlers and the total under a mutex inside one record.
The server reports the total only after the listener stops, each handler
reports completion and the protected active count reaches zero. The
[drain test](workerfile_linux_amd64_test.go) held eight connections open
through shutdown on one and four processors. A separate race-instrumented
stock run finished 129, 1,024 and 4,096 connections with no race report.

The [field tests](syncrecord_test.go) check private package cells, fresh
allocations, embedded locks, independent array positions, typed atomics,
Once and WaitGroup captures. A worker dispatched 256 handlers that called
an imported metrics package. Its protected reads returned 256 and 32,640.
The [ledger](ledger_linux_amd64_test.go) observed one eight-byte owner
and one retirement when a later initializer panicked in each ownership
profile. General receiver aliases, shared pointer graphs and replacing
a notification channel while callers wait on the old one remain open.

Run [measure.py](testdata/tcpbench/measure.py) with `--handlers --buffered`,
`--connections 32768` and `--rounds 1`. Eight clients drove four server
processors. All four profiles echoed 386,949,120 bytes. Stock and ordinary
binaries matched. Their timings illustrate run-to-run variation.

| Profile | Connections/s | Server CPU ms | p99 ms | Sampled RSS KiB |
| --- | ---: | ---: | ---: | ---: |
| Stock 1.27.5 | 4,684 | 4,400.15 | 5.077 | 4,020–8,052 |
| Ordinary fork | 3,522 | 6,260.10 | 6.972 | 4,016–8,272 |
| Ownership | 4,053 | 5,492.33 | 6.742 | 248–368 |
| Ownership with `-N -l` | 4,537 | 4,836.20 | 4.886 | 260–340 |

With 1,024 connections and `--rounds 5 --rebuild`, median warm build
times were 173.068 ms for stock and 212.040 ms for ownership. The
framed run (`--frames --rounds 2`) gave median throughput of 1,528
and 2,371 connections/s respectively. The buffered echo CPU and latency
regressions need investigation. These samples establish neither a general
speedup nor a process-wide memory bound.

The standard [HTTP service](testdata/compat/httpservice) still failed
in the same 13 packages without cgo and 16 with cgo in both ownership
profiles. Stock and ordinary executables matched and passed the client
with 1, 2, 4 and 8 processors. The HTTP gate requires that same evidence
from the checked service, including real deadlines and cancellation.

**Checkpoint `3d676d97`, Linux/amd64.** The [stack trace test](workergrowth_linux_amd64_test.go)
checked 4,096 launches through main at 16, 20 and 68 KiB in both
ownership profiles. Each run used three guarded stacks and released
every slot. The [scheduler](../../../../runtime/ownership_stackrun_linux_amd64.go)
retains at most 2 MiB of detached fixed stacks including guards. A growing stack still has its
own reservation and lifetime.

The buffered TCP handlers use 20 KiB stacks. The minimum-size reuse in
`977cba14` left 1,027 guard setups for 1,024 connections. With the
linker's size applied throughout, a separate trace of the same workload
showed 160 guard setups, 208 mappings, 180 releases and 16,264 futex calls.
One release can cover multiple adjacent slots. An independent replay
of the 64-connection trace matched all 18 mappings to 15 release calls
and checked each guard. The remaining synchronization calls warrant
investigation.

[measure.py](testdata/tcpbench/measure.py) ran with `--handlers --buffered
--connections 32768 --rounds 1` and eight clients. Each profile echoed
386,949,120 bytes. Stock and ordinary binaries matched byte for byte.
Sampled ownership RSS increased. Earlier samples at
`977cba14` ranged from 224 to 244 KiB. Server CPU still exceeded stock.
A single trial per profile cannot establish a speedup.

| Profile | Connections/s | Server CPU ms | p99 ms | Sampled RSS KiB |
| --- | ---: | ---: | ---: | ---: |
| Stock 1.27.5 | 4,637 | 4,422.00 | 4.717 | 4,036–7,940 |
| Ordinary fork | 4,167 | 5,019.60 | 5.362 | 4,192–8,252 |
| Ownership | 4,367 | 4,853.42 | 4.750 | 244–364 |
| Ownership with `-N -l` | 4,589 | 4,728.95 | 4.847 | 260–364 |

Both ownership profiles at `3d676d97` reproduced the same HTTP build
failures in 13 packages with cgo off and 16 with cgo on.

**HTTP dependency audit at `977cba14`.** With cgo disabled, type checking
all listed source files found errors in 34 packages and 107 distinct
missing package-qualified names across 34 importers. Stock had none.
This includes unused code and cascading diagnostics and excludes methods
from the missing name count. It measures a different boundary from the
compiler failures below.

* Ten packages refer to `sync.Pool` and nine to `sync.OnceFunc`.
  Check retained dynamic values, callback captures, concurrent access,
  panic replay and final release together.
* `context` uses `sync/atomic.Value`, `time.AfterFunc` and `time.Timer`.
  Verify publication, cancellation and callback retirement against
  deadline expiry and concurrent connection close.
* The service itself still needs JSON encoders and decoders, standard
  streams, process exit and duration parsing. Require the real server
  and independent client to pass before closing the application gate.

**Checkpoint `afba9b9f`, Linux/amd64.** The [TCP service](testdata/tcpbench/handlers.go)
runs until EOF on stdin. The server receives no connection count. Each
accepted connection gets a handler with a private snapshot. On shutdown
the server stops accepting, collects the final count from the acceptor
and waits for all outstanding results. The [drain test](workerfile_linux_amd64_test.go)
kept eight handlers busy, waited for connection refusal and then verified
the remaining bytes from every client on one and four processors in
ordinary, optimized ownership and debug ownership builds.

[Child launch order](childstream.go) uses a checked interval on each
loop entry. [Signal tests](child_test.go) reject early close through
direct and forwarded launches. The [ledger](ledger_linux_amd64_test.go)
accounted for 288 separate allocations across cancellation with pending
senders, receivers and buffered values in both ownership profiles.

Run [measure.py](testdata/tcpbench/measure.py) with `--handlers --buffered`
and the options below. Eight client threads drive four server processors.
The ordinary and stock executables had identical hashes. Each profile
echoed 386,949,120 bytes during the long run. Ownership used four open
descriptors and 224 KiB at the first and last of 255 samples.

| Profile | Connections/s | Server CPU ms | p99 ms | RSS KiB |
| --- | ---: | ---: | ---: | ---: |
| Stock 1.27.5 | 4,567 | 4,642.05 | 4.630 | 4,000–8,204 |
| Ordinary fork | 3,636 | 5,973.17 | 8.625 | 4,104–8,376 |
| Ownership | 4,011 | 6,372.82 | 7.282 | 224–244 |
| Ownership with `-N -l` | 3,357 | 7,488.03 | 10.803 | 240–260 |

* `--connections 32768 --rounds 1` produced the table. Timings vary
  considerably, even for identical executables.
* `--rounds 5 --rebuild` gave median ownership and stock CPU of 200.18
  and 160.92 ms, p99 of 5.525 and 5.437 ms and warm builds of 138.924
  and 145.385 ms for 1,024 connections. A separate syscall trace showed
  1,119 mappings and 15,996 futex calls in ownership. Investigate stack
  reuse, blocking descriptors and thread handoffs under sustained load.
* `--frames --rounds 2` verified the same decoded total of 30,188,160
  in each profile.

The stock and ordinary [HTTP service](testdata/compat/httpservice) binaries
matched byte for byte and passed the client at 1, 2, 4 and 8 processors.
Ownership still failed to build in 16 packages with cgo enabled and 13
with cgo disabled. These socket results do not cover HTTP, JSON codecs,
request contexts or the standard network poller.

**Checkpoint `28b0d42f`, Linux/amd64.** The scheduler now reuses
retired slots during a serving loop. Logical dispatch entries preserve
launch order. A returned root keeps its slot until the last descendant
exits. The [ledger](workerlayout_linux_amd64_test.go) checked 4,096
snapshots and their retirement without an overflow worker block while
a parent launched children and waited for each timed send. The
[linker tests](runqueue_linux_amd64_test.go) rejected missing retirement
calls for workers and roots.

The [per-connection workload](testdata/tcpbench/handlers.go) ran with
eight clients and four server processors. For a longer trial, set
`requests` to 32,768, use the same count for the client loop and last
sample check in [measure.py](testdata/tcpbench/measure.py), and index the
sorted latencies at `len(times)*p//100` for percentile p. All four
profiles echoed 386,949,120 bytes. The driver sampled memory and open
descriptors after every 128 connections through 32,640. The ownership
process used 216 KiB at both ends, with four open descriptors throughout
the 255 samples. The earlier steady rise with cumulative launches was
absent in this workload.

| Profile | Connections/s | Server CPU ms | p99 ms | RSS KiB |
| --- | ---: | ---: | ---: | ---: |
| Stock 1.27.5 | 4,517 | 4,742.73 | 5.059 | 4,036–7,996 |
| Ordinary fork | 3,879 | 5,599.46 | 8.078 | 4,092–8,428 |
| Ownership | 4,058 | 5,500.76 | 7.095 | 216–236 |
| Ownership with `-N -l` | 4,610 | 4,779.53 | 5.202 | 228–248 |

This is one trial per profile. The ordinary and stock binaries had
identical hashes but different timings. Five shorter rounds with
`--handlers --buffered --rounds 5 --rebuild` gave median CPU of 226.20
versus 228.67 ms, throughput of 3,647 versus 3,631 connections/s and p99
of 8.216 versus 7.052 ms for ownership versus stock. Investigate the
higher tail latency and long-run CPU on an isolated host. Verify bounds
after concurrency spikes, under cancellation and over hours of traffic.
The directory retains peak capacity while its group remains active.

The standard [HTTP service](testdata/compat/httpservice) still fails in
optimized and debug ownership builds. With cgo enabled both reported
16 failing packages among 190 dependencies including the application.
With cgo disabled both reported 13 among 189. Direct builds of the three
omitted packages (`internal/oserror`, `internal/saferio`, `log/internal`)
also failed with cgo disabled. Keep their contracts open.

**Checkpoint `1f689bd6`, Linux/amd64.** The [TCP server](testdata/tcpbench/handlers.go)
accepts connections in one goroutine and launches a handler with the
descriptor, peer port and result channel for each connection. It counts
completed work after flush and close, with a timeout on the next result.
The [driver](testdata/tcpbench/measure.py) with `--handlers --buffered`
verified 12,092,160 bytes per run across 1,024 loopback connections.
Adding `--frames` gave the expected decoded total of 30,188,160 in two
rounds for each of stock Go 1.27.5, ordinary fork, ownership and ownership
with `-N -l`. Ordinary and stock executable hashes matched. This exercises
buffered syscall streams. Standard HTTP, request cancellation and graceful
server shutdown remain open.

Separate [worker tests](valueworker_linux_amd64_test.go) cover launches
without a channel, including nested workers, socket I/O and cancellation.
The compiler records an entry role only for proven launch targets. The
linker checks that role against the channel and worker metadata.
[Descriptor tests](workerfile_linux_amd64_test.go) check a bounded poll
interval after a worker resumes with a processor on one and four processors.

The table gives medians per profile on a shared host. RSS ranges span
samples every 128 connections through connection 896. Build times use
warm caches. The nine fixed-pool rounds used the same compiler and a Go
overlay for the two runtime files from `7aa3059a`. Per-connection results
use five rounds. Each profile ran once per round.

| Buffered workload | Connections/s | Server CPU ms | p99 ms | RSS KiB | Build ms |
| --- | ---: | ---: | ---: | ---: | ---: |
| Pool, previous scheduler | 4,460 | 165.63 | 4.606 | 248–272 | 178.17 |
| Pool, ownership | 4,556 | 63.46 | 5.699 | 268–272 | 155.86 |
| Pool, stock | 4,933 | 117.85 | 4.629 | 3,644–7,252 | 171.76 |
| Per connection, ownership | 5,082 | 144.14 | 3.789 | 300–820 | 143.55 |
| Per connection, stock | 5,006 | 137.75 | 3.807 | 3,988–7,916 | 146.87 |

Paired fixed-pool CPU ratios against the previous scheduler ranged from
0.338 to 0.471. Paired p99 ratios ranged from 0.489 to 3.265. Throughput
and tail latency varied too much to claim an improvement. In the first
ownership handler run, RSS rose from 304 to 820 KiB with four descriptors
at each sample. Worker slots persist across the accept loop. Demonstrate
safe reuse with stale registrations, deadlines, nested launches and
cancellation, then verify a memory plateau at fixed concurrency under
sustained churn.

Both ownership builds of the HTTP service still reported the same 16
failing packages in the 190-package dependency graph. A separate consumer
audit found 107 distinct missing selectors across 34 packages, including
`sync.Pool`, `sync.OnceFunc` and `time.AfterFunc`. Closing the service gate
requires verified storage, callback and synchronization lifetimes across
these dependencies and real HTTP traffic through the standard stack.

**Checkpoint `c7f2bd9b`, Linux/amd64.** The [input
tests](recordreader_test.go) exercise the unmodified
[`bufio.Reader.Read` and `ReadByte`](../../../../bufio/bufio.go) with
concrete sources. They cover mixed reads across refills, empty and direct
reads, delayed EOF and `io.ErrNoProgress`. The [cursor
analysis](cursorflow.go) follows ordered endpoints, copy widths and
verified counts across joins and loop backedges. A concrete interpreter
checked every combination of two loop arms and a final operation from
the [14-operation model](cursororder_internal_test.go), for input lengths
zero through four. The [allocation ledger](ledger_linux_amd64_test.go)
recorded 64 acquisitions and 64 releases over 32 reads to EOF, with two
objects and 196,610 payload bytes live at peak.

A two-package pipe filter using both sides of `bufio` returned all
2,748,565 bytes and exact line counts across 49 inputs in each profile.
The normalized ordinary and stock executables matched. Neither ownership
binary referenced the sampled GC entry points or `runtime.panicBounds`.
The [TCP workload](testdata/tcpbench/buffered.go) used four workers and
standard buffered I/O over syscall descriptors. All four profiles echoed
12,092,160 bytes over 1,024 connections per run. A separate buffered
frame run also matched the independent decoded total of 30,188,160.

Seven randomized rounds of `measure.py --buffered --rounds 7 --rebuild`
produced the following medians. CPU is per server process. RSS shows
the range of samples taken between batches. Builds used warm caches.

| Build | Connections/s | CPU ms | p50 ms | p95 ms | p99 ms | RSS KiB | Build ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock Go 1.27.5 | 3,363 | 184.25 | 1.659 | 4.830 | 7.677 | 3,660–7,352 | 218.99 |
| Ordinary | 3,462 | 183.87 | 1.675 | 5.024 | 8.137 | 3,680–7,528 | 204.40 |
| Ownership | 3,549 | 238.65 | 1.795 | 4.720 | 7.079 | 268–272 | 160.93 |
| Ownership debug | 3,088 | 264.85 | 1.858 | 5.616 | 8.940 | 284–288 | 200.74 |

**Performance gate open.** The median paired throughput ratio was 0.945
with a range of 0.518 to 1.532. There is no established speedup. The
optimized server used more CPU, mainly in the kernel. A separate
`strace -f -c` run counted 17,082 futex calls and 15,014 clock reads on
the buffered ownership server, compared with 587 and 330 on its raw
counterpart. Both performed 3,330 writes. Tracing changes scheduling.
Measure descriptor handoffs and stack retention together before tuning
the [scheduler](../../../../runtime/ownership_filewait_linux_amd64.go).
Preserve deadline checks, progress under blocking calls and bounded stacks.

**Service gate open.** Both builds of the [standard
service](testdata/compat/httpservice) still fail in 16 packages. The
dependency audit still finds 107 missing selectors across 34 consumers.
The next integration needs checked lifetime contracts for shared state,
timer callbacks, cancellation and the poller, plus the actual standard
library implementations for HTTP, reflection and streaming JSON. Verify
concurrent requests, cancellation, deadlines, errors, connection reuse
and graceful shutdown against stock on live connections. The TCP results
alone cannot close this gate.

**Checkpoint `4cbf306e`, Linux/amd64.** Unmodified
[`bufio.Writer.Write` and `Flush`](../../../../bufio/bufio.go) now work
with sinks whose count contracts can be proved. The compiler follows the
caller's private slice header across loop iterations. The [same bounds
analysis](readcount.go) checks the source and destination of overlapping
copies and the remaining prefix after a partial transfer.

Across 372 writes in 12 configurations, stock Go 1.27.5, ordinary Go and
both ownership profiles matched an independent model of the bytes emitted,
the boundaries of each underlying write and the buffered count after
each call. Normalized stock and ordinary binaries matched byte for byte.
Neither ownership executable contained the sampled GC entry points or
`runtime.panicBounds`. The [short-write test](recordbuffer_test.go)
observed a one-byte write, three bytes retained and the saved error on
a second flush. Negative controls changed endpoints, replaced counts
and supplied a writer with an invalid result for short inputs.

The [allocation trace](ledger_linux_amd64_test.go) exercised 32 calls
with nine writes apiece and a final flush. It verified 64 acquisitions,
64 releases, two live allocations and 196,610 live payload bytes at peak.
The trace used `io.Discard`. It measures the two buffers in that workload,
not the memory use of a complete server.

**Service gate open.** Both HTTP profiles still fail in 16 packages.
The dependency audit still reports 107 missing selectors in 34 consumers.
Buffered input, streaming JSON, socket-backed writers, general cancellation,
shared connection state and graceful shutdown still need end-to-end evidence.
The service must pass on live connections before closing this gate.

**Checkpoint `9b72fbc7`, Linux/amd64.** The unmodified [bufio
constructors](../../../../bufio/bufio.go) can build fresh readers over
`strings.NewReader` and writers over `io.Discard`. A [reuse
proof](constructorreuse.go) keeps one record when the asserted type and
buffer size establish that the constructor returns its input. The original
private initializer is checked again in the consumer. A stored stateless
receiver retains its type descriptor for debugging even when no concrete
method is called.

The native comparison checked default construction, reuse and 256 size
requests including the minimum signed integer, zero, both buffer thresholds
and sizes over 1 MiB. The variable-size calls had a recovery boundary.
Stock Go 1.27.5, ordinary Go and both ownership profiles matched independent
expectations for size, available space and buffered counts. Normalized
stock and ordinary binaries were identical. Neither checked binary contained
the sampled GC entry points. The [allocation trace](ledger_linux_amd64_test.go)
counted 64 acquisitions and 64 releases over 32 iterations with two live
buffers and 262,148 live payload bytes at peak. [Identity tests](constructor_test.go)
check that a write through the returned alias reaches the original record.
Calls with stale headers, a changing dynamic type, concurrent writes or
effects that could be lost in reuse are rejected.

The [HTTP service](testdata/compat/httpservice) still fails in 16 packages
in both profiles. Its dependency audit finds 107 missing selectors in
34 consumers. The 26-workload panel before the final sentinel correction
remained at 18 matches in ownership and 26 in ordinary Go. The correction
preserves imported error names during substitution. It was checked
separately with the constructor, comparison and HTTP tests.

Keep the gate open. Reading a line still needs repeated fills, bounded
copies and returned views. Flushing needs overlapping copies and error
propagation through partial writes. Wrapping smaller buffers and resolving
a size after an intervening mutation need additional lifetime and range
proofs. Exercise those paths alongside cancellation, deadlines, shared state,
JSON and graceful shutdown on live connections before claiming service support.

**Checkpoint `ea2ffbb2`, Linux/amd64.** A four-package stdin processor
uses a public wrapper, a private constructor and a stored `io.Reader`.
The constructor allocates an 8 KiB buffer. The reader implements
`Read` in another package. Both ownership profiles, stock Go 1.27.5
and ordinary Go matched the independent calculation on all 81 inputs
from the previous checkpoint. The normalized ordinary executable was
byte-identical to stock. A second comparison varied argument and field
order, repetition and unused operands across 144 generated constructors.
All four profiles matched the expected evaluation order.

[Buffer lifetime checks](ledger_linux_amd64_test.go) observed exactly
five acquisitions and five releases across a failed second allocation,
a recovered slicing fault and a normal read. Peak live payload was
262,148 bytes in two buffers. [Packet tests](packetreceive_linux_amd64_test.go)
trace both direct and range receives through pointer copies and header
growth. A copy outside a successful receive guard still fails checking.
[Scalar field loans](aggregate_test.go) distinguish replacing a pointer
from overwriting its pointee. The permutation and retirement models
each completed 50,000 fuzz executions.

Two trials read a page-cached 64 MiB regular file, cycling profile order
and taking the median of seven runs after warmup. Optimized ownership
throughput was 503 and 461 MiB/s against 507 and 413 for stock. Median
CPU time was 127 and 137 ms against 122 and 147 ms. Both loops process
each byte without a call. The ownership loop reads a frame slot while
stock uses a heap buffer. Sampled process high-water RSS was 56 and
60 KiB against 1,780 KiB for stock. Concurrent tests and sampling
limit these comparisons. Neither throughput nor CPU time showed a
consistent advantage.

The application panel remains at 18 of 26 in both ownership profiles
and 26 in ordinary Go. Both service builds still fail in 16 packages.
The pure Go dependency audit still finds 107 missing selectors among
34 consumers. The next reader contract must distinguish returning an
existing receiver from allocating a fresh one and preserve identity
during reset. Networking, timers, cancellation, reflection, JSON
streaming and shared state remain open. Require the actual HTTP
service to pass concurrent load, deadline and shutdown tests before
closing this gate.

**Checkpoint `ed01fb19`, Linux/amd64.** A three-package stream processor
read standard input through an `io.Reader` stored alongside its byte
buffer and error state. The input package implemented `Read`, the
buffer package called it and the command processed the returned counts.
Stock Go 1.27.5, ordinary Go and both ownership profiles matched an
independent calculation of the newline count, byte count, longest line
and FNV-1a checksum on 81 inputs, including binary data, empty input and
lines spanning multiple 8 KiB reads. The normalized ordinary and stock
executables were byte-identical. Neither checked executable contained
the sampled GC entry points.

[Stored receiver tests](recorddispatch_test.go) cover independent and
aliased records, a changing receiver, early returns and a checked
suffix of the destination. [The ledger](ledger_linux_amd64_test.go)
recorded three acquisitions and three releases for one successful read
and two recovered argument failures in each profile. Peak live payload
was one 131,073-byte buffer. [Range checks](orderflow_test.go) reject
proofs invalidated by changing the count, rewriting the key, shortening
the buffer or skipping the loop.

The [order model](orderflow_internal_test.go) matched concrete integer
operations over 200,000 fuzz executions, including overwrites and
interior and boundary values of successful range steps.

The fixed application panel still matched 18 of 26 workloads in both
ownership profiles and all 26 in ordinary Go. Both HTTP builds still
reported 16 failing packages. The pure Go graph has 34 packages with
type errors and 107 missing selectors across 34 importers. Keep the
service gate open until the real server passes the connection, load,
cancellation and shutdown checks. In particular, `bufio.Reader` needs
constructors that can return an existing reader or a fresh one, reset
of owned state, borrowed windows and nested fragment storage. A stored
reader alone does not establish those contracts.

**Checkpoint `ca4bd855`, Linux/amd64.** [Clock tests](clock_linux_amd64_test.go)
cover elapsed time, a simulated backwards wall-clock step, extreme durations,
32 concurrent workers, failed syscalls and changes to the compiler and
linker contracts. Optimized and debug output for 20,000 generated
timestamp pairs and durations matched stock Go 1.27.5. The ordinary
and stock executables matched byte for byte with normalized paths and
build IDs. The two checked arithmetic executables had no sampled GC,
ownership allocation or release entry points.

A separate run of [tcpbench](testdata/tcpbench/workers.go) computed
`deadline := time.Now().Add(10 * time.Second)` before collecting results
and used `time.After(time.Until(deadline))` in the select. Three rounds
per profile each returned all 12,092,160 bytes over 1,024 connections.
Every sampled ownership process had four file descriptors. Sampled RSS
was 220–224 KiB optimized and 224–236 KiB debug. This measures one
finite TCP workload. HTTP service behavior and sustained memory bounds
remain open.

| Integration evidence | `726d78b9` | `ca4bd855` | Exit criterion |
| --- | --- | --- | --- |
| Pure Go HTTP graph | 36 packages with type errors | 34 | Type-check every selected source |
| Missing package declarations | 110 across 34 importers | 107 across 34 importers | Implement the dependencies and verify caller behavior |
| Application probes | 26 ordinary and 18 ownership matches | Unchanged in both profiles | Match stock on all workloads and qualify the real service |
| HTTP build | 16 package failures per profile | Same 16 packages | Run the service and its load and shutdown tests in both profiles |

Seven importing packages now resolve `time.Now`. Clock arithmetic alone
cannot provide callback lifetime guarantees, timer reset and stop
semantics or cancellation propagation. Those requirements remain coupled
to the shared ownership, worker termination and descriptor lifetime gates.
Other common missing APIs include `sync.Pool`, `sync.OnceFunc`,
`sync.Map` and `os.Open`.

**Checkpoint `726d78b9`, Linux/amd64.** The service's query cursor
now resolves `strconv.ParseInt`. The same checked error representation
supports `ParseUint`, `Atoi` and `ParseBool`. The [public tests](errortail_test.go)
exercise saturation, invalid inputs, wrapped causes and direct equality.
A differential run compared the public results and error identities for
3,193 inputs and 76,632 results per build. Optimized and debug ownership
output matched stock Go 1.27.5. The ordinary and stock binaries were
byte-identical after path and build ID normalization. Neither ownership
executable contained the sampled GC or private bootstrap symbols.

In [TestParserLifetime](ledger_linux_amd64_test.go), both profiles
acquired and released 12 objects for one batch and 6,144 for 512 batches.
Both sizes peaked at two live objects and 21 bytes of payload. This bound
covers these inputs only. `Quote`, diagnostic text for projected records,
concrete error access and floating-point parsing remain open.

| Integration evidence | `60844a04` | `726d78b9` | Exit criterion |
| --- | --- | --- | --- |
| Pure Go HTTP graph | 39 packages with type errors | 36 | Fully type-check every selected source |
| Missing package declarations | 122 across 37 importers | 110 across 34 importers | Provide complete semantics and verify each use |
| Application probes | 26 ordinary and 18 ownership matches | Same in both ownership profiles | Match stock on all workloads and qualify the real service |
| HTTP build | 17 package failures per profile | 16 reported per profile | Build and run the service in both profiles |

The HTTP build now reaches
`math/bits` through `crypto → strconv → internal/strconv`. This masks the
earlier `crypto` diagnostic. Its support is still unverified. The service
itself still needs `encoding/json.NewDecoder`, `encoding/json.NewEncoder`,
`os.Exit`, `os.Stdin`, `os.Stderr` and `time.ParseDuration`. The remaining
dependency surface includes pools, once functions, maps, timers and file
handles. The original admission, shutdown, cancellation, resource and
performance requirements continue to apply.

**Checkpoint `3b86c65e`, Linux/amd64.** A checked caller now imports
the real `internal/strconv` package alongside its implicit runtime users.
Both ownership profiles matched the 76,632 stock results described below
with that import. Ordinary and stock binaries were identical. Neither
ownership symbol table contained a private bootstrap symbol or the sampled
GC entry points. The [link tests](errorcode_test.go) force a reachable
call and a mutable data reference into the private archive. Both fail
to link. The [build plan](../../../go/internal/load/ownershipbootstrap.go)
leaves source imports intact and keeps checked code on the application
path. Dependency selection, cache and generic import checks passed.

This closes the runtime import conflict for the internal integer and
Boolean parsers. The public parser APIs still need error payloads,
cause traversal and quoting. Application results remain 26 ordinary
and 18 ownership matches out of 26. Both HTTP builds still reject the
same 17 packages. General standard library compatibility remains open.

**Checkpoint `f965534e`, Linux/amd64.** Using the unchanged `atoi.go` and
`atob.go` from `internal/strconv` in a separate module, stock Go 1.27.5,
ordinary Go and both ownership profiles produced byte-identical output
for 76,632 results across 3,193 inputs. The ordinary executable matched
stock byte for byte with paths and build IDs removed. Both ownership
executables passed the GC symbol check. The [source test](errorcode_test.go)
covers success, syntax errors, saturation and bad arguments. It does
not establish full package compatibility. The shared archive still pulls
in unsafe floating-point code through runtime imports. The public
`NumError` type also needs owned error fields and cause traversal.

The HTTP builds still reject the same 17 packages in both profiles.
Ordinary builds still match all 26 application probes. Both ownership
profiles match 18, with stream printing, buffered reads, contexts, IP
addresses, HTTP, TCP, JSON marshaling and UUID parsing still rejected.
Keep the ecosystem gate open until the actual applications pass.

**Checkpoint `60844a04`, Linux/amd64.** The [lazy configuration test](once_test.go)
passed with 16 workers calling an imported accessor. The [result ledger](ledger_linux_amd64_test.go)
observed exactly one release for each of 64 distinct indexed records in optimized and
unoptimized builds. Peak live result storage was 1,024 bytes in both. A separate
TCP experiment initialized a shared decoding table on first use. Stock, ordinary,
optimized ownership and debug ownership each handled 1,024 connections and
12,092,160 bytes with matching decoded totals. The two ownership executables passed
the runtime symbol check and had four descriptors at each of seven sampling points.
This run exercises raw sockets. It gives no HTTP throughput or steady-state memory bound.

| HTTP and application checks | Baseline `b04af2cb` | `60844a04` | Required for closure |
| --- | --- | --- | --- |
| Pure Go HTTP source graph with type errors | 45 packages | 39 packages | Resolve all errors and verify the actual linked code |
| Missing package-qualified declarations | 123 across 43 importers | 122 across 37 importers | Supply standard semantics for all reachable uses, including methods |
| Packages reporting build failures, both ownership profiles | 17 | 17 | Build, link and pass the service checks below |
| Application comparison | 18 of 26 match | 18 of 26 match | Match stock in both ownership profiles across all workloads |

The source check uses `CGO_ENABLED=0` and type-checks all listed bodies, including
unreachable code. Counts can include cascading failures. The service still directly
references missing JSON encoders and decoders, `os.Exit`, `os.Stdin`, `os.Stderr`,
`strconv.ParseInt` and `time.ParseDuration`. Resolving names alone cannot establish
the required lifetimes for callbacks, reflection, deadlines or descriptor reuse.

On Linux/amd64 at compiler revision `5582df80`, the [counter service](testdata/compat/httpservice/main.go) (source blob `b71ccb9c`) produced byte-identical stock Go 1.27.5 and ordinary binaries with trim paths and an empty build ID. The [client](testdata/compat/httpservice/main_test.go) passed at one, two, four and eight processors for both builds. Three runs with a race-instrumented stock server also passed. The separate 26-program comparison still has eight ownership rejections.

**Open.** Both ownership profiles failed during dependency builds. The selected graph contained 190 packages including the application. The builds reported errors in the same 17 packages. These are first build failures. Further failures can surface after their importers become buildable.

| Boundary | Observed packages | Required proof |
| --- | --- | --- |
| Representation, assembly and linked state | `internal/abi`, `internal/unsafeheader`, `internal/cpu`, `internal/runtime/sys`, `internal/asan`, `internal/msan`, `internal/saferio`, `math/bits`, `crypto/internal/boring/sig`, `crypto/internal/fips140/alias`, `crypto/internal/fips140deps/time` | Separate type dependencies from executable calls. Verify reachable low-level operations and linked state through compiler and linker contracts. Keep unchecked code out of the executable. |
| Static and dynamic ownership | `unicode`, `crypto`, `log/internal`, `internal/oserror`, `container/list` | Account for immutable tables, published function values, errors and shared cyclic links across packages and exceptional exits. |
| Dynamic work | `internal/singleflight` | Establish task, callback, cancellation and waiter lifetimes. Reclaim resources through completion and shutdown. |

These groups overlap across reflection, formatting, context, networking and HTTP. A successful dependency build alone cannot establish API coverage. For example, the selected JSON package still lacks the encoder and decoder used here. The [exit checks](testdata/compat/httpservice/README.md) require both ownership profiles to serve concurrent JSON updates on real connections, handle cancellation and deadlines, and drain a live request. Verify the linked call graph, descriptor and allocation lifetimes, sustained memory use and performance against stock Go before closing the gate.

A Linux/amd64 TCP service used one captured window first for worker reports and then for aggregation, checking both totals through saved aliases. The previous compiler rejected the program. Optimized and debug ownership builds handled 1,024 connections per run across 30 processor and client configurations. Each traced run closed 1,025 descriptors and released all 14 mappings. The service uses checked system calls. The [socket ledger](sharedstore_linux_amd64_test.go) checks that a queued report retains its original value across a join, reslice and overlapping store. It verifies two acquisitions, two transfers and two releases in each checked profile. The standard `net` and `net/http` probes are still rejected.

The queued TCP workload passed the borrowed frame input, owned work area and count through a generic tuple. Workers retrieved a conditionally selected slice and a counter through two packages. The previous compiler at `23aad720` rejected the combined projection. Both checked profiles matched the expected 30,188,160 decoded units from 12,092,160 bytes for all 30 combinations of profile, processor limit and client load. Rebuilding after the separate link store extension produced the same service binaries. The syscall workload does not exercise the full networking stack.

A loopback server kept separate input and output records per connection. A helper in another package transferred pending read errors when the output caught up. The worker groups also used a shared graph, guarded progress counters, owned channel reports and a generic decoder. Both ownership profiles ran 1,024 connections per combination of five processor limits and three client loads. Separate traces for each profile paired all 1,024 accepts with closes and all 14 mappings with unmaps. The same workload passed under the ordinary Go race detector. This checks the exercised paths only.

With composed projections the TCP service uses generic slice accessors in a frame copy and a multi-result decoder call. A separate package follows cyclic statistics links into fixed slices with spare capacity. Joined workers update these buffers under a common mutex. Stock and ordinary builds were byte-identical. The stock race detector and both ownership profiles returned the expected totals. Traces in both checked profiles paired all 14 mappings and closed the listener and 1,024 accepted descriptors. The 30 stress runs varied client concurrency and requested processor counts. This workload uses Linux socket operations directly. General network polling, cancellation and the standard networking packages remain open.

The TCP experiment passes a local slice of the output field of a generic batch to a decoder in another package as `any`. The decoder selects its byte-slice case and calls the recursive generic size function. Both checked profiles decoded 12,092,160 input bytes to a total width of 30,188,160 across 1,024 connections. Each Linux trace paired 14 mappings with 14 unmaps and recorded 1,025 closes including the listener. This checks the exercised paths only.

The application comparison against `ce8ad190` retained every successful output in both ownership profiles. The eight rejected probes use formatted output, buffered readers, context cancellation, IP parsing, HTTP, TCP via `net`, JSON marshaling and UUID parsing. The syscall-based TCP service does not cover the `net` or `net/http` API contracts.

[Import selection](../../../go/internal/load/ownershipimports.go) keeps dependencies with possible initialization effects. The [cache test](typeonly_test.go) changes static data to a call without changing the live code and verifies the new executable edge. An imported initialization task or retained reference still prevents removal.

At `4167bbde` both ownership profiles matched stock on 18 of 26 application probes. Ordinary Go matched all 26. Ownership also passed all 34 language and semantics programs, 186 of the 187 [dependency examples](testdata/compat/measure.py) and all 246 programs selected by `--benchmarks`. The missing dependency was `uuid.MustParse`. The benchmark corpus compares program results and ordinary executables. Its pass rate says nothing about speed.

With object version 186 the queued TCP service kept its reader and writer in a record from another package. It copied the fields locally, passed the reader through an imported helper and wrote through the stored writer. It also redirected two shared links between worker groups. In 30 runs across five processor settings and three client counts, optimized and unoptimized builds each echoed 12,092,160 bytes and decoded 30,188,160 units per run. Separate syscall traces for each profile counted 1,024 accepts, 2,049 closes and ten matched mappings and releases. These are syscall-level checks of a finite Linux service. Standard networking, cancellation during blocked calls, sustained resource bounds and individual object lifetimes need separate evidence.

At `0a2b85c5` both ownership profiles matched 18 of 26 application workloads. All previously accepted outputs matched the preceding checkpoint. Of 187 [dependency examples](testdata/compat/measure.py), 186 ran in ownership mode. The compiler rejected `uuid.MustParse`. All 246 benchmark compatibility cases passed, including the separate mixed-worker program. Ordinary binaries matched stock Go for both suites. These comparisons check execution and binary contents. The benchmark compatibility run does not measure speed.

A variant of the queued loopback service routed read counts, write counts and error state through imported methods with early exits. The ordinary and stock binaries matched byte for byte. Both ownership profiles echoed 12,092,160 bytes and decoded 30,188,160 bytes per run across 30 client and processor configurations. Traced runs each closed 2,049 descriptors and returned all ten mappings. These paths use Linux syscalls directly. The application matrix stayed at 18 of 26 in both ownership profiles, with no output changes on previously accepted programs.

At `7f71b50c`, both ownership profiles matched 18 of 26 application probes and all 34 language and semantics programs. [Ordered slice tests](orderflow_test.go) cover named integer types, duplicates, empty inputs, both monotone orders and floating-point NaNs. Sorting string lists still requires an exclusive mutation contract that preserves each element's backing storage. The eight outstanding application failures are listed below.

At `48f7a1cd`, both ownership profiles matched 17 of 26 application probes. The [language and semantics corpus](corpus_test.go) passed all 34 programs in ordinary and both ownership profiles. Separately, 186 of 187 [dependency examples](testdata/compat/measure.py) ran with ownership and passed the startup and runtime symbol checks. All 187 ordinary binaries matched stock Go. The remaining dependency case was `uuid.MustParse`.

At `36ad5992` the failing builds for six application probes reported errors in `internal/abi`, five in `internal/cpu` and five in `internal/unsafeheader`. Source dependency paths include `context` through `internal/reflectlite`, `net/netip` through `unique` and `net` through `runtime`. Separate type information from executable effects before extending the trusted runtime boundary. Require explicit lifetime and initialization evidence for retained code. A source import path alone does not establish execution or safety.

The application failures identify distinct boundaries for the next pass. These are observed blockers. Clearing the first diagnostic does not establish that the rest of the package is safe.

| Rejected application probes | Boundary observed |
| --- | --- |
| `fmt.Println`, context cancellation, `net/netip`, `net.Listen`, `net/http` | Dependencies require unsafe code, assembly or linked runtime state. The [queued service](testdata/tcpbench/queued.go) uses syscall directly. A typed network service still needs descriptor lifetimes, cancellation and checked dependencies. |
| `bufio.Reader` | A receiver method forwarding a stored error still has a residual template call. The receiver combines error storage, buffer loans and interface dispatch. Simple scalar and error records now preserve early returns. |
| `json.Marshal` | The checked source selection has validation support but no encoder. |
| `uuid.MustParse` | An imported package retains a registry of functions in global storage. Its initialization and referenced bodies still need proofs. |

A two-phase TCP workload rotated a cyclic graph between joined worker groups. Both profiles passed 30 combined stress runs. Each traced profile closed 1,025 sockets and released ten mappings. A loopback service shared imported counters through two paths to the same record. Optimized and debug builds each echoed 12,092,160 bytes, closed all 1,025 sockets and released six mappings in traced runs.

Streaming tools, JSON validation, file reads and a joined pointer pipeline work on selected inputs. The path analysis retained all 17 of 26 application matches from aebf459d in both checked profiles. All 26 ordinary builds matched stock output. The atomic reader now proves that no published sequence is zero. Nine builds remain rejected, including generic sorting, buffered I/O, formatting, context cancellation, IP addresses, TCP, HTTP, JSON encoding and UUID parsing.

Ordinary Go matched all 26. On aebf459d, 185 of 186 dependency examples ran in checked mode. All 186 ordinary binaries matched stock Go. The checked build rejected `uuid.MustParse`. Formatting, buffered interface calls, generic sorting, JSON encoding, cancellation, timers, TCP and HTTP remain incomplete.

### Platform evidence

The native AMD64 linker and the ARM64 and 386 linkers under QEMU linked the same Linux AMD64 service with shared counter windows. The three outputs matched byte for byte with paths trimmed and build IDs disabled. The host-tool log covers both the ownership version query and the actual link on each host. Native execution of this runtime on other architectures remains open.

For the shared slice workload, native AMD64 and emulated ARM64 and 386 Go compilers built the application and both helper packages for Linux AMD64. With paths trimmed and linker build IDs disabled, all three executables were byte-identical and printed `15 4 9`. Moving the alias read before the join failed on all three hosts. The dependencies and linker remained native. These checks exercise host word size and code generation for one target. They leave executable portability and native scheduling on other platforms open.

At `48f7a1cd` a two-phase TCP service used imported projections for shared statistics. At GOAMD64 v1 through v4, all four profiles returned identical results across 1,024 connections per run. Ordinary and stock executables matched byte for byte at each level. The v1 client and processor sweep passed all 30 combinations. The two traced runs each closed 1,025 sockets and released ten mappings. These are Linux/amd64 results.

At `b55b7234`, a two-phase variant of the [TCP workload](testdata/tcpbench/queued.go) redirected the service links after 16 rounds and drained the queued reports after 32 rounds. At each GOAMD64 level from v1 through v4 the stock and ordinary binaries were identical. Those builds and both ownership profiles echoed 12,092,160 bytes over 1,024 connections and returned 30,188,160 decoded units. The portable proof set passed on the host and under ARM64 emulation. Native ARM64 execution of ownership programs remains open.

The [driver](../../../go/internal/load/ownership.go) selects checked GOROOT sources before import discovery. Upstream source positions restored byte-identical ordinary output for a nested worker whose inlined mutex calls had different debug line tables. The checked source lists and test counts matched across 18 packages. A three-package TCP service with a [generic histogram](stackcells_test.go) cross-checked 30,188,160 decoded units against the recursive decoder over 1,024 connections per build.

Stock and ordinary executables were byte-identical. Both ownership builds echoed the same 12,092,160 bytes. A TCP worker copying borrowed input into a fresh generic record and recursively decoding it completed 1,024 connections per configuration on GOAMD64 v1 through v4 with GOMAXPROCS 1, 2, 4 and 8. All 16 runs used the same host. [Target selection](../../../internal/objabi/util.go) permits Linux/amd64.

[Native arm64 proof checks](https://github.com/yaseralnajjar/go/actions/runs/51134446114/job/157913491147) passed on 9e13acd8. They exercise the checker, trace verifier and target assembly validation. The [timed TCP workload](MEASUREMENTS.md#tcp-echo-with-deadlines) completed across GOAMD64 v1 through v4 with GOMAXPROCS set to 1, 2, 4 and 8 on one host. The [descriptor ABI check](../../../link/internal/ld/ownershipfile_test.go) assembles and mutates Linux/amd64 entries on the build host.

### Verification evidence

**Archive contract, `a4db50e5`.** The runtime and toolchain jobs in
[runs 51610538898](https://github.com/yaseralnajjar/go/actions/runs/51610538898)
and [51612175572](https://github.com/yaseralnajjar/go/actions/runs/51612175572)
reported the same four failed groups. At `b16e108c` the callback checks
passed locally and three archive groups still failed. The [signature
checks](summary_test.go) now distinguish optional status and additional
views from an invalid mix of named and unnamed results. The
[import](importrelay_test.go) and [allocation](mixed_test.go) tests
distinguish text with error at tag 31 from the first formal reference
at 32 and check truncated records on both sides of that boundary.
All four groups and the surrounding archive, summary, transfer and
allocation checks passed locally on Linux/amd64. Both checked decoder
binaries matched `ef34cd2d` byte for byte. The full HTTP dependency
diagnostics also matched with and without cgo. The [workflow](../../../../../.github/workflows/ownership-linux.yml)
includes the split and error signature oracles on arm64. Keep full CI
open until the complete jobs pass on the revision under review.

[The slice models](sharedowner_internal_test.go) compare header queries, nested subscripts and sequences of two- and three-index slices against Go. The window oracle checks acceptance, length, capacity and the first addressable element after each step. Separate compiled controls reject a shifted index outside a shorter view, including an out-of-range loop and an incremented range key. The Linux workflow runs the seeds on AMD64 and ARM64 hosts. Executable support remains Linux AMD64.

[Projection liveness](projectionlive_internal_test.go) compares backward propagation with an independent forward search through joins, new definitions and loops. A separate generated set placed 63 to 257 constant offsets behind one to five pointer copies. All 50 overlapping writes were rejected and all 50 disjoint writes compiled. Indexing gaps reduced median compiler time for 2,048 alternating disjoint writes per pointer from 932 ms to 112 ms across five local trials compared with the first implementation of wide queries. The prior branch rejected this program. These measurements do not cover the worst case of many distinct accesses inside the union.

[Launch graph fuzzing](launcher_internal_test.go) compares propagated execution counts and the expansion budget with explicit invocation trees. It injects extra references to test rejection independently of the budget. The portable proof suite includes these seeds, return-path interpretation and archive template decoding.

Twelve generated cyclic graphs with four nodes, 4–18 conditional paths and three joined workers exercised short-circuit guards, aliased parallel stores and independent sums. All four profiles matched a concrete model of the sequential updates inside the lock. The same record tests passed under both ownership profiles. The TCP service selected independent accounting paths between phases. All 30 stress runs agreed with individual worker reports. These checks leave general dynamic traversal and unsynchronized graph reclamation open.

At `4167bbde`, twenty generated programs ran 1,000 iterations each across four concrete receiver types, different local tag orders, loop copies and field replacements. All four build profiles gave equal results. The [allocation ledger](ledger_linux_amd64_test.go) separately checks a mutable pointer passed through an imported interface and a local record. Across 256 iterations alternating recovery and normal return, the two instrumented builds recorded one live eight-byte object at peak, each payload at its expected final value and exactly one retirement per generation. The portable compiler checks passed on AMD64 and under ARM64 emulation. The ARM64 CI job also passed. Native execution on ARM64 remains open.

At `7f71b50c`, all 84 portable proof groups passed on Linux AMD64 and under ARM64 emulation. [The counter model](orderprogress_internal_test.go) checks all 625 transition tables for two counters over a four-value domain. [The index oracle](orderflow_internal_test.go) compares each inferred bound with concrete machine arithmetic, including wraparound. These checks do not qualify an ARM64 ownership executable.

At `48f7a1cd`, a 35-second run of `FuzzOwnershipFileLoans` completed 312,422 executions. The [runtime model](../../../../runtime/ownership_schedule_linux_amd64_test.go) checks processor admission, publication and collection separately from choosing a reusable helper. A four-round mixed workload completed 48 trials across six processor limits with and without refusing thread starts after the ninth. Every run completed 32 reads and balanced its mapping counts. Both ownership profiles of the two-phase TCP service used the ownership entry and contained no symbols for `mallocgc`, `gcStart`, `gcBgMarkWorker` or `gcWriteBarrier`. This checks the observed binaries only.

A [differential model](sharedrecord_internal_test.go) checks graph updates against Go assignments. A [queue ledger](sharedstore_linux_amd64_test.go) checked the value and release of every report across link replacement. [Lifetime tests](waiter_linux_amd64_test.go) checked 16,384 transfers across generations and cleanup of queued owners on early return. The [runtime model](../../../../runtime/ownership_schedule_linux_amd64_test.go) checks worker slot reuse with a live queue.

[Completion tests](taskcycle_internal_test.go) mutate the sum, clamps, weights, widths and operand identities. [Scheduler tests](runqueue_linux_amd64_test.go) require the linker to reject a missing or duplicate file completion check. [Cyclic graph tests](sharedrecord_internal_test.go) check the exact set of traversed edges and reject a missing, substituted or delegated wait.

[Dispatch validation](workeraudit_test.go) checks the layout and rejects changed ID calculations, dispatch tests and capture indices. A [numbered graph model](sharedrecord_internal_test.go) checks captured leaf identity through nested launches. [Runtime models](../../../../runtime/ownership_schedule_linux_amd64_test.go) check concurrent processor admission, recall and mixed completion lists against a separate state model.

[Progression enumeration](indexpaths_internal_test.go) checks clipping near both ends of the unsigned domain. [Site checks](sharedowner_internal_test.go) reject changed in-bounds selections, including changes to stride. [Concrete graph walks](descent_internal_test.go) check inferred recursive bounds. [Linked budgets](tail_linux_amd64_test.go) check fixed space for recursion on borrowed slices.

A three-package generic record with two borrowed and two fresh buffers matched independent arithmetic on all 289 input length pairs in stock, ordinary and three checked profiles. A four-worker TCP service copied each borrowed input to a fresh record field before recursive decoding. It matched 1,024 echoes and 30,188,160 decoded symbols in each of four profiles.

[Graph partitions](descent_internal_test.go) match independent transitive closure across all 512 three-function graphs and generated eight-function graphs. The [allocation ledger](ledger_test.go) checks lifetimes including resize and release. A [nested layout model](pattern_internal_test.go) checks 393,840 byte positions in a three-dimensional padded array and compares randomly generated access pairs with direct enumeration.

A local independent model compared all 5,929 ordered pairs of slots in a 7 by 11 table across three publication intervals, plus 924 guarded out-of-range inputs. Ordinary and both ownership profiles matched the model and stock Go. A million scalar atomic exchanges made no tracked allocations in either ownership profile. A separate value model and stock Go matched 3,869 observations across 24 generated histories with nested exchanges and retained aliases.

A second model checked 2,656 observations in 32 histories with sparse arrays, field copies, wraparound and conditional reads. A [scheduler model](../../../../runtime/ownership_schedule_linux_amd64_test.go) followed parent links across 362,018 registration and exit orders with two roots and up to four descendants. It compared live counts and queue wakeups after every transition.

[Compute cancellation](quantum_linux_amd64_test.go) released eight simultaneous allocations across four workers and private helpers on one, two, four and eight processors. A loopback replay retained configuration through compute pauses across 7,674 connections per profile. An independent pointer model matched 5,839 observations over 32 histories of equal payloads, saved aliases and nested conditional exchanges in stock, ordinary and both ownership profiles.

The TCP replay with conditional exchange passed 7,674 connections per profile. A [bounds oracle](versionidentity_internal_test.go) checks identity reservations against arbitrary-precision products. A separate model of snapshot forwarding, replacement and nested exchanges matched 5,394 observations over 32 generated scalar histories in stock, ordinary and both ownership profiles.

[Allocation checks](publication_test.go) covered one million rotations and a [blocked worker](child_linux_amd64_test.go) with a record larger than the inline argument slots. Existing finite runs cannot qualify untested paths.

### Performance evidence

For the shared-window TCP service the [implicit importer cache](COMPATIBILITY.md#sharing-an-archive-with-an-implicit-importer) reduced median paired warm build time by 21.4% against the driver at `63c65d9c` (95% bootstrap interval 12.0–27.9% lower) and CPU time by 18.8% (11.1–24.7% lower). The test used a separate fresh cache per driver and mode, two warm-ups, 25 randomized rounds, and identical compiler and linker binaries for both ownership drivers. Against stock Go 1.27.5 the ownership wall-time difference was −21.3% (−28.5% to −5.1%) and the ordinary difference was −1.0% (−9.1% to +11.7%). Ordinary and stock executables matched byte for byte, as did both ownership executables. Over 12 CPU profiles per ownership driver, declaration discovery accounted for 0.95 of 1.77 sampled seconds before and 0.20 of 0.84 afterward. This measures one cached dependency graph. It leaves cold builds, many-package applications and ordinary build equivalence on quieter hosts to qualify.

A syscall-based loopback TCP service used two nonoverlapping counter windows from an initially empty slice. All 30 processor and client configurations preserved the byte totals. Optimized and debug traces each accepted 1,024 connections and released all 14 mappings. Over 21 randomized paired rounds on a shared host, optimized ownership used 69.7% less CPU time and delivered 69.8% higher throughput than stock Go 1.27.5. Median sampled RSS was 292 KiB versus 12,744 KiB. The paired p95 latency difference was −36.0%. The p99 interval spanned −52.9% to +25.1%. Warm build time regressed 28.5% (95% paired bootstrap interval +1.3% to +66.5%). The workload uses different runtimes, so this comparison cannot isolate the contribution of readiness dispatch. Ordinary and stock executables were byte-identical.

A separate warm build experiment used three fresh caches and two warm-ups each. Across 25 randomized rounds the ownership wall-time difference was +4.3% (−4.8% to +12.9%) and CPU time was −3.2% (−10.6% to +7.9%). The ordinary wall-time interval also crossed zero. In 11 additional action-graph rounds, ownership spent a median 50 ms linking versus 119 ms for stock. Median elapsed time outside the link action was 130 ms versus 57 ms. This points to work in the build driver and package loading. Neither the initial slowdown nor ordinary build regressions can be ruled out on these data.

The dispatch benchmark compares the implementation at `217ae9c1` with one shared result scan. It measures matching after the syscall, including construction of the shared result. Seven alternating pairs on a busy Linux AMD64 host used 130 ms per case. With 128 overlapping 1,024-bit masks and the last descriptor ready, median time per dispatch fell from 3.11 ms to 2.69 µs. With one such mask and the first descriptor ready the medians were 19.76 and 14.69 ns. Scanning every slot had regressed this second case in development. The final scan stops after consuming the kernel's result count. Reproduce with `go test -tags=goownership -run '^$' -bench '^BenchmarkOwnershipPollMasks$' -benchtime=130ms -count=7 runtime`. On the parent, omit the call to `Dispatch` in the benchmark because `Wake` did all lookups there. These figures exclude packing, syscall cost and application work. General throughput and latency gates remain open.

At `36ad5992` the two-phase TCP variant used imported generic accessors and mutex-protected cyclic buffers. Over 21 randomized paired rounds against stock Go 1.27.5, median server CPU fell 70.9%, throughput rose 41.6%, p99 latency fell 41.3% and the highest sampled resident size fell 97.8%. Median paired warm build time fell 3.2%, with a resampling interval from a 23.5% reduction to a 9.1% increase. Regression tests shared the host. These figures describe this particular workload. The [in-tree queued workload](MEASUREMENTS.md#owned-reports-across-joins) retains reports longer and has a different launch schedule.

At `397d2fe6` the decoder accepted its byte slice through an imported type switch. Across 21 shuffled TCP trials the median paired changes relative to stock were −70.04% CPU time, −97.71% sampled peak RSS, −45.66% p99 latency and +34.86% throughput. The 95% bootstrap interval for the warm build change was −11.26% to +21.18%. Stock throughput varied between runs. These are within-run comparisons and cannot isolate the cost of adding a type switch. The checked binaries produced the same result at all four AMD64 levels.

At `ce8ad190`, before adding type tests to the decoder, 21 shuffled TCP trials gave median paired changes against stock of −63.71% CPU time, −97.65% sampled peak RSS, −40.85% p99 latency and +16.26% throughput. The paired warm build interval ranged from −24.01% to +5.65%. This workload leaves build cost unresolved. It does not measure specialization in the new decoder.

A [compiler benchmark](flowguard_bench_test.go) checks disjoint loans across a sequence of independent decisions. At `78daf99a` the checker propagated each old decision through later joins and repeatedly traversed the function to prove the comparison input had no writes. [Guard intervals](flowguard.go) bound how far decisions propagate, and [binding snapshots](boundinputs.go) share reassignment checks across comparisons. Run `go test -run '^$' -bench '^BenchmarkGuardedLoans$' cmd/compile/internal/ownership` to compare ordinary and ownership builds at three sizes. Conditions inside a single strongly connected component can still overlap for the full loop. The linear sequence alone does not establish an overall complexity bound.

The original 512-decision case took 33.4 s on a single diagnostic run. After both changes, seven randomized direct compiler trials per configuration on Linux AMD64 gave the following medians. The driver used a single processor and compiled the same main package with `-complete`. The Go benchmark above also includes tool startup. All ordinary objects matched stock Go 1.27.5 byte for byte. Programs built in ordinary, ownership and debug ownership mode returned the expected sums.

| Decisions | Stock wall time | Ordinary wall time | Ownership wall time | Ownership peak RSS |
| ---: | ---: | ---: | ---: | ---: |
| 32 | 16.4 ms | 12.3 ms | 18.3 ms | 25,632 KiB |
| 128 | 32.8 ms | 28.2 ms | 45.1 ms | 31,008 KiB |
| 512 | 95.8 ms | 90.1 ms | 144.0 ms | 43,360 KiB |

The remaining compile-time overhead on the largest case is substantial. Compare repeated builds of whole applications as well as overlapping decisions in long loops before closing the performance gate.

The bounded retry experiment used the same 257-waiter workload below and the checked linker for each runtime. Compared with `fa473841`, the median paired changes in 31 randomized pairs were as follows. Intervals are 95% bootstrap estimates.

| Descriptor layout | Process CPU | Elapsed time |
| --- | ---: | ---: |
| One shared descriptor | −8.00% (−13.98% to +2.39%) | −4.73% (−9.46% to +1.07%) |
| 257 distinct descriptors | −67.02% (−68.96% to −63.62%) | −66.45% (−67.74% to −61.98%) |

The shared case uses one poll entry and does not activate the retry delay. Its measurements allow a small regression. Neither case establishes wake latency. In a separate experiment a pipe became readable while the main goroutine remained runnable and 256 other distinct waits were idle. In 151 randomized pairs the median time from sending a byte to receiving acknowledgment changed by −6.45 microseconds (−12.21 to +0.20). This interval includes no change. The measurement includes IPC and host scheduling. Outliers reached milliseconds, and 151 pairs cannot establish a tail latency guarantee.

At `fa473841` the TCP service with independent path selection ran 21 randomized rounds on loopback against stock Go 1.27.5. Paired median server CPU changed by −70.32% (−71.19% to −66.31%), throughput by +18.93% (+14.10% to +32.92%), and p99 latency by −25.86% (−39.30% to −21.90%). The warm build change of +5.99% (−11.89% to +25.68%) was inconclusive. These results apply to that workload and host.

The distinct-descriptor index was measured against `a06d2bc7` on Linux AMD64 with the same compiler and the checked linker for each runtime. Each of 31 randomized pairs parked 257 waiters, exchanged 12,000 channel messages with one processor, then signalled the descriptors and verified all wakeups. The figures below are paired median changes with 95% bootstrap intervals. They describe this scheduler workload alone.

| Descriptor layout | Process CPU | Elapsed time |
| --- | ---: | ---: |
| One shared descriptor | −89.21% (−90.11% to −88.58%) | −83.98% (−84.86% to −83.35%) |
| 257 distinct descriptors | −2.12% (−6.53% to +7.86%) | −3.17% (−7.61% to +7.32%) |

The distinct case remains inconclusive and allows a regression. The index adds 16 bytes per worker in dynamic blocks plus eight bytes per block. The inline array adds 520 bytes. Larger mixed sets, descriptor churn, and sustained deadline traffic remain open.

At `4167bbde` a Linux AMD64 experiment compared the two readiness implementations with one compiler and linker. The baseline used only the handoff and readiness runtime files from `1d21c8b2` via `-overlay`. With one processor and 257 waiting goroutines, another goroutine sent 12,000 values before one readiness event released all waiters. Across 31 randomized pairs, median paired process CPU fell 15.06% (95% bootstrap interval 10.83–17.96%) and elapsed time fell 13.41% (9.61–16.88%). Kernel time alone was inconclusive. Run `go test -run '^$' -bench '^BenchmarkReadinessVector$' cmd/compile/internal/ownership` for a related high-descriptor workload that includes process startup and shutdown.

The separate TCP service comparison used eight clients and four processors, with 21 randomized pairs against stock Go 1.27.5. Each sample checked the echoed bytes and decoded length. Median paired changes with 95% bootstrap intervals were as follows.

| Measure | Change | Interval |
| --- | ---: | ---: |
| Server CPU | −67.27% | −69.76% to −65.87% |
| Connections per second | +12.31% | +6.81% to +22.42% |
| p99 latency | −17.22% | −26.77% to −1.09% |
| Maximum sampled server RSS | −97.80% | −97.85% to −97.75% |
| Warm build time | −0.94% | −10.72% to +8.00% |

The RSS samples can miss short peaks. Build time remains inconclusive. All four profiles completed the workload at GOAMD64 v1 through v4. Ordinary and stock binaries matched at each level. These results cover one finite loopback service, with no claim about general network services or application performance.

At `0a2b85c5` the two-phase TCP service used finite network deadlines and named results across packages. Across 21 randomized rounds against stock Go 1.27.5, median paired CPU time fell 68.42% (95% bootstrap interval 66.25–71.78%), throughput rose 23.33% (18.82–40.11%), p99 latency fell 33.48% (28.03–44.81%) and sampled server RSS fell 97.39%. Warm build time ranged from a 6.68% improvement to a 14.67% slowdown. These results apply only to this service on Linux/amd64.

At `73887aa0` the two-phase TCP workload used parallel stores through selected receivers between joins. Across 21 randomized rounds relative to stock Go 1.27.5, median paired CPU time fell 68.61%, throughput rose 18.25%, p99 latency fell 29.09% and sampled server RSS fell 97.35%. Warm build time rose 4.01% with a 95% bootstrap interval from −5.13% to +13.60%. The stock and ordinary binaries had identical hashes. These measurements cover one workload and do not establish a general speedup.

At `d25d32da` the nested graph variant of the queued TCP service used 73.2% less CPU time than stock (95% paired bootstrap interval 72.7–74.2%) over 21 randomized rounds. Throughput rose 22.2% (1.4–35.8%) and p99 latency fell 33.9% (5.7–41.3%). The warm build interval included both a decrease and an increase (−11.6% to +14.9%). The workload includes imported progress methods, repeated joins and epoll waits over loopback. These results do not establish a build-time improvement or predict the cost of general network applications.

The [ordering workload](testdata/bench/ordered/main.go) generates and verifies 256 permutations of 4,096 integers. The initial heap implementation at `9b4b4d72` (11 samples) took 138.88 ms against 50.60 ms for stock Go. The original checked machine code called a comparison and its NaN helpers inside the inner loop. The [checked predicate pass](scalarpredicate.go) substitutes verified bodies and evaluates each argument once. Introsort limits partition depth and falls back to heap sort at the limit.

At `7f71b50c` the following medians cover 15 samples on Linux AMD64. Parentheses give the 95% confidence interval for the process median in milliseconds. Throughput includes generation and verification. Ordinary and stock executables were byte-identical. These results cover this distribution only.

| Build | Process ms | CPU ms | Million elements/s | Peak RSS KiB | Compiler ms |
| --- | --- | --- | --- | --- | --- |
| stock | 51.07 (49.66–51.52) | 51.10 | 20.53 | 1780 | 22.08 |
| ordinary | 48.53 (47.45–52.60) | 48.70 | 21.61 | 1756 | 21.09 |
| ownership | 41.80 (40.25–43.96) | 41.48 | 25.09 | 76 | 14.69 |

Reproduce from this directory with `python3 testdata/bench/measure.py /path/to/fork/bin/go --stock-go /path/to/stock/bin/go --workload ordered --samples 15` with GOROOT unset.

At `48f7a1cd` the two-phase TCP service used 74.1% less server CPU than stock Go with 15.7% higher throughput across 21 randomized paired rounds. The client made 1,024 connections per process with eight concurrent requests and four processors available to each server. The median paired change in p99 latency was −24.2%. Median maximum sampled RSS was 260 KiB for ownership and 10,432 KiB for stock. Removing the executable and rebuilding with warm caches took 24.7% less time in the median pair. This comparison includes the whole checked toolchain and runtime. It does not isolate the effect of thread reuse.

At 3bb2d30c the [queued TCP service](MEASUREMENTS.md#owned-reports-across-joins) used 75.5% less server CPU with 27.1% higher throughput in 21 paired trials against stock. These measurements apply only to that workload. At cc5f9d3f a shared-record variant of the loopback frame service used 67.8% less server CPU with 6.3% higher throughput in 21 paired rounds against stock.

Median latency increased 8.6% with four processors and eight clients. An 11-pair repeat found a 6.1% increase at that load and improvements with one client or one processor. Investigate contention on small requests. With [concurrent descriptor returns](MEASUREMENTS.md#concurrent-returns-from-blocking-calls), the frame service used 67.5% less CPU than stock across 21 paired rounds.

Throughput rose 6.7% and p99 fell 18.9%. Median request latency rose 4.5%. Investigate short requests and time spent waiting for peers. [Recursive TCP decoding](MEASUREMENTS.md#recursive-tcp-decoding) uses a fixed stack in both ownership builds. Across 39 randomized rounds median paired CPU fell 59.2% against stock and p99 fell 21.3%. Median paired p50 rose 12.8%.

The throughput interval crosses zero. On [four 4 MiB buffers](MEASUREMENTS.md#parallel-recursive-work), scheduling the decoder across four processors cut paired wall time by 65.9% and increased CPU by 21.2% against aebf459d. Isolate client and scheduler delays, investigate CPU costs and measure recursion that retains frames. On [TCP echo with deadlines](MEASUREMENTS.md#tcp-echo-with-deadlines), recall reduced median paired CPU by 70.8% against 006ef130 across 21 rounds.

The throughput interval against stock includes both a loss and a gain. In nine randomized TCP echo rounds on d45319b3, median checked server CPU was 47.39 ms versus 72.47 ms for stock. Median throughput was lower at 5,512 versus 5,686 connections per second. The difference still needs investigation. On [concurrent TCP echo](MEASUREMENTS.md#idle-processor-handoff), borrowing the idle P reduced median server CPU from 148.84 to 48.47 ms against 822b55f6.

A separate comparison measured 46.77 ms against 73.91 ms for stock Go. Test sustained connections and competing runnable work. Under [compute load](MEASUREMENTS.md#timer-latency-under-compute-load), the four-processor ownership p95 timer interval decreased from the stock 20.15 ms to 2.77 ms, while the median increased from 1.11 ms to 2.46 ms. [Measurements](MEASUREMENTS.md) include [work sized after a receive](MEASUREMENTS.md#work-sized-after-a-receive) and [shared counter groups](MEASUREMENTS.md#shared-counter-groups).

The [counter matrix](MEASUREMENTS.md#separate-guards-in-a-counter-matrix), [indexed histogram](MEASUREMENTS.md#indexed-shared-storage) and [sequence publication](MEASUREMENTS.md#sequence-publication) used less sampled process memory and increased compiler peak memory. On a [joined TCP workload](MEASUREMENTS.md#sharing-helpers-across-compute-and-descriptor-jobs), sharing helpers cut paired CPU time by 10.9% against b7be2391.

Median CPU remained 72% above stock and traces still showed over 51,000 futex calls per 2,048 connections. With [conditional children](MEASUREMENTS.md#conditional-worker-trees) the median paired CPU overhead was 50.6% across 16 rounds. Startup, compiler memory and tail latency still require qualification.

## Implementation history

The entries below report results at each revision. The original [design assessment](#what-the-audited-revision-supported) refers to [e21e6a7a](https://github.com/yaseralnajjar/go/commit/e21e6a7a6cda373becd0b70c9c0a2d842d3702f9).

The [Linux CI run for v53](https://github.com/yaseralnajjar/go/actions/runs/49493168907) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [49538162](https://github.com/yaseralnajjar/go/commit/4953816233a955160cc931842cdc4dc1c7a9b66f). Later revisions require their own runs.

The [Linux CI run for v54](https://github.com/yaseralnajjar/go/actions/runs/49501402563) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [188ae1fb](https://github.com/yaseralnajjar/go/commit/188ae1fb5ae13174435796e2d4ea5e5857b3cef5). Later revisions require their own runs.

The [Linux CI run for v57](https://github.com/yaseralnajjar/go/actions/runs/49528983997) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [c2fec176](https://github.com/yaseralnajjar/go/commit/c2fec176d2cac64d0259dcb0485dbe8df427a587). Later revisions require their own runs.

The [Linux CI run for v59](https://github.com/yaseralnajjar/go/actions/runs/49548424302) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [d3bdb806](https://github.com/yaseralnajjar/go/commit/d3bdb806165c98c95a526b88562334880b0825ec). Later revisions require their own runs.

The [Linux CI run for v60](https://github.com/yaseralnajjar/go/actions/runs/49560227159) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [07ae5ed6](https://github.com/yaseralnajjar/go/commit/07ae5ed6fc5202598c23dc14e6c48e93a7320605). Later revisions require their own runs.

The [Linux CI run for v61](https://github.com/yaseralnajjar/go/actions/runs/49575152697) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [404cbbbd](https://github.com/yaseralnajjar/go/commit/404cbbbdd0e37c4a237b075b867175ec69f4feb4). Later revisions require their own runs.

The [Linux CI run for v62](https://github.com/yaseralnajjar/go/actions/runs/49590422779) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [d3551bd6](https://github.com/yaseralnajjar/go/commit/d3551bd62477a2fc5f086bf50ba3fb556b387b21). Later revisions require their own runs.

The [Linux CI run for v63](https://github.com/yaseralnajjar/go/actions/runs/49605181765) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [ea23436b](https://github.com/yaseralnajjar/go/commit/ea23436b508b624623d42d452da87d08f2fba546). Later revisions require their own runs.

The [Linux CI run for v64](https://github.com/yaseralnajjar/go/actions/runs/49629613459) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [5db313c1](https://github.com/yaseralnajjar/go/commit/5db313c1b6027626fc949ea1cc256f9b84e16895). Later revisions require their own runs.

The [Linux CI run for v65](https://github.com/yaseralnajjar/go/actions/runs/49646453961) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [d631de8a](https://github.com/yaseralnajjar/go/commit/d631de8a5f3c6f30d63fdbe158dea1effa2d815d). Later revisions require their own runs.

The [Linux CI run for v66](https://github.com/yaseralnajjar/go/actions/runs/49658899308) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [9f029d51](https://github.com/yaseralnajjar/go/commit/9f029d5151d88538248d62645d33cf7e4424c07b). Later revisions require their own runs.

The [Linux CI run for v67](https://github.com/yaseralnajjar/go/actions/runs/49671533933) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [6ceb64de](https://github.com/yaseralnajjar/go/commit/6ceb64dee6d971bf33a5f9d0bd041f40312b8b58). Later revisions require their own runs.

The [Linux CI run for v68](https://github.com/yaseralnajjar/go/actions/runs/49682553469) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [f3323fdf](https://github.com/yaseralnajjar/go/commit/f3323fdf60b7921e60b9f1e194d127c987afe08a). Later revisions require their own runs.

The [Linux CI run for v69](https://github.com/yaseralnajjar/go/actions/runs/49694439944) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [0c4bd69a](https://github.com/yaseralnajjar/go/commit/0c4bd69abfe0cc4653158370411f31b2da97f083). Later revisions require their own runs.

The [Linux CI run for v73](https://github.com/yaseralnajjar/go/actions/runs/49705359860) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [a707d13c](https://github.com/yaseralnajjar/go/commit/a707d13c80231c1f433d46e90024707f5b9cdaba). Later revisions require their own runs.

The [Linux CI run for v74](https://github.com/yaseralnajjar/go/actions/runs/49716800753) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [997dc1c6](https://github.com/yaseralnajjar/go/commit/997dc1c644eedc7339194b18338f0dfcf9529899). Later revisions require their own runs.

The [Linux CI run for v75](https://github.com/yaseralnajjar/go/actions/runs/49726688777) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [2dc0ab44](https://github.com/yaseralnajjar/go/commit/2dc0ab4468d4fcf3b74ab5c5be1303d41cd48d82). Later revisions require their own runs.

The [Linux CI run for v76](https://github.com/yaseralnajjar/go/actions/runs/49737538713) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [22f91363](https://github.com/yaseralnajjar/go/commit/22f91363ee573f209c44e2240107b69401f94e64). Later revisions require their own runs.

The [Linux CI run for v77](https://github.com/yaseralnajjar/go/actions/runs/49750957693) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [acadff19](https://github.com/yaseralnajjar/go/commit/acadff19fcbc0802d014f64d5c3e73f83478b4dd). Later revisions require their own runs.

The [Linux CI run for v79](https://github.com/yaseralnajjar/go/actions/runs/49768368744) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [5304c293](https://github.com/yaseralnajjar/go/commit/5304c293d8fbd0d7e5e72ec7766ba438205fd91d). Later revisions require their own runs.

The [Linux CI run for v88](https://github.com/yaseralnajjar/go/actions/runs/49801052365) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [ca43fc0d](https://github.com/yaseralnajjar/go/commit/ca43fc0d8204b6bc2020a23c5107d9968d784f6d). Later revisions require their own runs.

The [initial CI run for v96](https://github.com/yaseralnajjar/go/actions/runs/49823194370) passed bootstrap and binary comparison, then hit the 40-minute package deadline during `TestOwnershipDispatch/reuse_descriptor`. [c48c5675](https://github.com/yaseralnajjar/go/commit/c48c5675501a52a3673bf37ecedb9fb6762d714b) runs the ownership package separately under the same test name. The [rerun](https://github.com/yaseralnajjar/go/actions/runs/49838336903) with the same compiler and runtime passed bootstrap, binary comparisons, the benchmark corpus and the full distribution tests with an independent timeout for the ownership suite.

The [Linux CI run for v116](https://github.com/yaseralnajjar/go/actions/runs/49876108458) on [3681a704](https://github.com/yaseralnajjar/go/commit/3681a70429178d515413e4e755ae7b81ff6299ea) passed bootstrap, ordinary executable comparisons, ownership benchmarks and the runtime and toolchain tests.

The [Linux CI run for v125](https://github.com/yaseralnajjar/go/actions/runs/49901157678) on [58070ce5](https://github.com/yaseralnajjar/go/commit/58070ce503755c7ee48d64b075245bff1f17627b) passed bootstrap, ordinary executable comparisons, ownership benchmarks and the runtime and toolchain tests.

The [Linux CI run for v132](https://github.com/yaseralnajjar/go/actions/runs/49921775027) on [a1a2992c](https://github.com/yaseralnajjar/go/commit/a1a2992cc060da966063508d2d0263c2f82c15ef) passed bootstrap, ordinary executable comparisons, ownership benchmarks and the runtime and toolchain tests.

The [Linux CI run for v135](https://github.com/yaseralnajjar/go/actions/runs/49938635991) on [71056d46](https://github.com/yaseralnajjar/go/commit/71056d468bf82bdecdbe8a65d58412ade784b631) passed bootstrap, ordinary executable comparisons, ownership benchmarks and the runtime and toolchain tests.

The [Linux CI run for v136](https://github.com/yaseralnajjar/go/actions/runs/49950584315) on [2b716a4e](https://github.com/yaseralnajjar/go/commit/2b716a4e112ec5c65623c1c090699db03dfae36b) passed bootstrap, ordinary executable comparisons, ownership benchmarks and the runtime and toolchain tests.

The [Linux CI run for v137](https://github.com/yaseralnajjar/go/actions/runs/49960937034) on [fed44c56](https://github.com/yaseralnajjar/go/commit/fed44c568b27c38a940a0065cef75a22412e580a) passed bootstrap, ordinary executable comparisons, ownership benchmarks and the runtime and toolchain tests.

The [Linux CI run for v138](https://github.com/yaseralnajjar/go/actions/runs/49973217365) on [d080bdd2](https://github.com/yaseralnajjar/go/commit/d080bdd2d5a1a7bbd8fb7674353e358fa311ec37) passed bootstrap, ordinary executable comparisons, ownership benchmarks and the runtime and toolchain tests.

The [Linux CI run for v139](https://github.com/yaseralnajjar/go/actions/runs/49990898447) on [58d5ae2a](https://github.com/yaseralnajjar/go/commit/58d5ae2adf457e1d56c210a39203354215104be8) passed bootstrap, ordinary executable comparisons, ownership benchmarks and the runtime and toolchain tests.

The [Linux CI run for v140](https://github.com/yaseralnajjar/go/actions/runs/49995078015) on [537dbd12](https://github.com/yaseralnajjar/go/commit/537dbd12c0c8d433b5c92b67c1106821c4d44c20) passed bootstrap, ordinary executable comparisons, ownership benchmarks and the runtime and toolchain tests.

The [Linux CI run for v141](https://github.com/yaseralnajjar/go/actions/runs/50011152718) on [83ea676c](https://github.com/yaseralnajjar/go/commit/83ea676c6ab42c44761786b99593d7915039a33c) passed bootstrap, ordinary binary comparisons, ownership benchmarks and the runtime and toolchain tests.

The [Linux CI run for v142](https://github.com/yaseralnajjar/go/actions/runs/50021968532) passed bootstrap, ordinary binary comparisons, ownership benchmarks and the runtime and toolchain tests on [e6e8f44e](https://github.com/yaseralnajjar/go/commit/e6e8f44ead51484f2f2ef7434b1d2a199e139b8a). The local optimized and debug compiler suites for the earlier v141 commit each passed 11,891 tests and subtests without skips.

The [Linux CI run for disjoint array ranges](https://github.com/yaseralnajjar/go/actions/runs/50032976440) passed on [bd5421cb](https://github.com/yaseralnajjar/go/commit/bd5421cb84730791b20d24f356e9194cbef8bf05). Local optimized and debug runs each passed 600 targeted tests and subtests on that commit. The preceding [e6e8f44e](https://github.com/yaseralnajjar/go/commit/e6e8f44ead51484f2f2ef7434b1d2a199e139b8a) passed 11,942 tests and subtests in each full local profile. None of those runs skipped a case.

The [Linux CI run for parallel declarations](https://github.com/yaseralnajjar/go/actions/runs/50058463378) passed on [4533a090](https://github.com/yaseralnajjar/go/commit/4533a0902bf03a881b9085cdf3fa1d6b1682707c). That revision preserves moves through temporary variables introduced for mixed receive assignments. Local optimized and debug compiler runs each passed the same 12,030 tests and subtests without skips.

The [Linux CI run for shared calls](https://github.com/yaseralnajjar/go/actions/runs/50082565703) passed on [647ebefa](https://github.com/yaseralnajjar/go/commit/647ebefa4b45223433cde7cf28d789a73a8d5aa2). Local optimized and debug runs each passed the same 12,075 tests and subtests without skips. All 920 workload runs and 179 of 180 dependency programs passed. The 29 ordinary object files matched stock Go. Median compiler peak RSS across those inputs rose by 458 KiB.

The [Linux CI run for fresh arguments](https://github.com/yaseralnajjar/go/actions/runs/50101946236) passed on [e005eb07](https://github.com/yaseralnajjar/go/commit/e005eb078e4b17b8ec70042d820932894e1bc013). Optimized and debug runs each passed the same 12,138 tests and subtests without skips. The compatibility results were unchanged. Median peak compiler RSS across 29 ordinary builds was 426 KiB higher than stock Go. In a 1,001-sample repeat of `nestedborrow`, p99 process time was 18.16 ms in ownership mode and 15.66 ms in ordinary mode on the fork.

The [Linux CI run for argument order](https://github.com/yaseralnajjar/go/actions/runs/50124109138) passed on [39a92653](https://github.com/yaseralnajjar/go/commit/39a926536862d7335e2c8b3a5e2584650e31b556). The local optimized and debug compiler suites each passed 12,162 tests and subtests without skips. All 230 workloads passed at each of four GOAMD64 levels. The [dependency corpus](COMPATIBILITY.md#dependency-compatibility) still had one rejection in 180 programs.

The [Linux CI run for ordinary argument faults](https://github.com/yaseralnajjar/go/actions/runs/50142218228) passed on [be95580b](https://github.com/yaseralnajjar/go/commit/be95580b668ced31a8db884a092d6da8928ff710). Local optimized and debug compiler suites each passed 12,193 tests and subtests without skips. The four workload runs and the dependency corpus matched the previous revision. Ordinary compilation produced identical objects for 29 inputs, with a median peak RSS increase of 628 KiB over stock Go.

The [Linux CI run for discarded scalar results](https://github.com/yaseralnajjar/go/actions/runs/50173385858) passed on [f979d2e4](https://github.com/yaseralnajjar/go/commit/f979d2e459d530d68baaae8299a3b8d9419566c9). Local optimized and debug runs each passed the same 12,229 tests and subtests without skips. All 920 workload runs and 179 of 180 dependency programs passed. All 29 ordinary object files matched stock Go, with a median peak compiler RSS increase of 580 KiB. On a repeat of 1,001 runs of `nestedborrow`, p99 elapsed time was 15.43 ms with ownership, 13.68 ms with ordinary compilation on the fork and 14.63 ms with stock Go.

The [Linux CI run for suspended indexed writes](https://github.com/yaseralnajjar/go/actions/runs/50196393751) passed on [6594ac0e](https://github.com/yaseralnajjar/go/commit/6594ac0e902b6df716c930e6a883e778bad8078f). Optimized and debug runs each passed the same 12,268 tests and subtests without skips. All 920 workload runs passed. The dependency checks accepted 179 of 180 programs. Only debug information changed in the affected slice reversal programs. The 29 ordinary object files matched stock Go, with a median increase of 584 KiB in peak compiler RSS on the isolated run. The 1,001-run repeat of `nestedborrow` measured p99 process times of 16.87 ms with ownership, 12.97 ms on ordinary builds of the fork and 11.40 ms on stock Go.

The [Linux CI run for assignment order](https://github.com/yaseralnajjar/go/actions/runs/50211079871) passed on [12af3e30](https://github.com/yaseralnajjar/go/commit/12af3e30374d9cabcc3574b4720542cff9c62f9c). Local optimized and debug runs each passed 12,316 tests and subtests without skips. All 920 workload runs and 179 of 180 dependency programs passed. The 29 ordinary objects matched stock Go. The median increase in peak compiler RSS was 598 KiB. On 1,001 runs of `nestedborrow`, p99 elapsed time was 18.04 ms with ownership, 13.56 ms on ordinary builds of the fork and 15.69 ms with stock Go.

The [Linux CI run for mixed assignments](https://github.com/yaseralnajjar/go/actions/runs/50225077496) passed on [6804f7b9](https://github.com/yaseralnajjar/go/commit/6804f7b9b90f358933bc54fd05289f470986114c). The local optimized and debug suites each passed 12,330 distinct tests and subtests. After interruptions the runner repeated incomplete top-level tests and checked coverage against the full inventory.

The [Linux CI run for factory arguments](https://github.com/yaseralnajjar/go/actions/runs/50227753951) passed on [9b4ba6ab](https://github.com/yaseralnajjar/go/commit/9b4ba6abb7901321379679dde1bfdfcd6eba0049). The local suites each passed 12,338 tests and subtests without skips. Both revisions passed all 920 workload runs and 179 of 180 dependency checks. All 29 ordinary objects on the latter revision matched stock Go, with a 716 KiB median increase in peak compiler RSS. On 1,001 runs of `nestedborrow`, median elapsed time was 6.02 ms with ownership, 7.53 ms on ordinary builds of the fork and 7.60 ms with stock Go. The corresponding p99 times were 15.00, 14.14 and 14.44 ms.

The [Linux CI run for interrupted rotations](https://github.com/yaseralnajjar/go/actions/runs/50247317495) passed on [d656b688](https://github.com/yaseralnajjar/go/commit/d656b688ec024e3a95698ad3beab7ed445d36e77). Each local profile passed 12,355 tests and subtests without skips. All 920 workload runs and 179 of 180 dependency checks passed. The 29 ordinary objects matched stock Go. Median peak compiler RSS increased by 442 KiB. On 1,001 runs of `nestedborrow`, p99 elapsed time was 18.35 ms with ownership, 13.72 ms on ordinary builds of the fork and 13.67 ms with stock Go.

The [Linux CI run for named stores](https://github.com/yaseralnajjar/go/actions/runs/50263268887) passed on [a7128b60](https://github.com/yaseralnajjar/go/commit/a7128b607c5e25416c290c5c3603f2eacdfc3d9a). Both local profiles passed the same 12,375 tests and subtests without skips. All 920 workload runs passed, as did 15 of the 16 original dependency examples and 179 of 180 in the expanded set. The 29 ordinary objects matched stock Go. Median compiler wall time rose 2.43% and peak RSS rose 370 KiB. On 1,001 runs of `nestedborrow`, p99 elapsed time was 16.52 ms with ownership, 15.32 ms on ordinary builds of the fork and 14.98 ms with stock Go.

The [Linux CI run for short-circuit operands](https://github.com/yaseralnajjar/go/actions/runs/50282633614) passed on [858ad9ca](https://github.com/yaseralnajjar/go/commit/858ad9ca39f21176f6ae30b8cfdf9e0c5fc89307). Each local compiler profile passed 12,385 tests and subtests. All 920 workload runs passed. The original dependency set passed 15 of 16 examples and the expanded set passed 179 of 180. The 29 ordinary objects matched stock Go. Median compiler wall time fell 0.32% and peak RSS rose 444 KiB. On 1,001 runs of `nestedborrow`, p99 elapsed time was 17.32 ms with ownership, 16.58 ms on ordinary builds of the fork and 16.74 ms with stock Go.

The [Linux CI run for live fields](https://github.com/yaseralnajjar/go/actions/runs/50300554304) passed on [429871f0](https://github.com/yaseralnajjar/go/commit/429871f0703d5c12a32b27186dc521f11bc13103). Each compiler profile passed 12,423 tests and subtests without skips. Eleven fuzz targets ran 500,000 executions each. All 920 workload runs passed, along with 179 of 180 expanded dependency fixtures. The 29 ordinary objects matched stock Go. Median ordinary compiler wall time rose 1.57% and peak RSS rose 462 KiB. In 1,001 runs of `nestedborrow`, p99 elapsed time was 17.56 ms with ownership, 14.53 ms on ordinary builds of the fork and 14.41 ms with stock Go.

The [Linux CI run for separate copies](https://github.com/yaseralnajjar/go/actions/runs/50385384004) passed on [6a72ab90](https://github.com/yaseralnajjar/go/commit/6a72ab90cfe04cc342491dc105ed755ea0207a94). Both local compiler profiles passed 12,459 tests and subtests without skips. Twelve fuzz targets ran 500,000 executions each. All 920 workload runs passed, along with 179 of 180 expanded dependency fixtures. The 29 ordinary objects matched stock Go. Median ordinary compiler wall time rose 1.15% and peak RSS rose 486 KiB. In 1,001 runs of `nestedborrow`, p99 elapsed time was 16.51 ms with ownership, 13.33 ms on ordinary builds of the fork and 13.19 ms with stock Go.

The [Linux CI run for saved indices](https://github.com/yaseralnajjar/go/actions/runs/50428715257) passed on [9ab9e859](https://github.com/yaseralnajjar/go/commit/9ab9e8593d1f7964649f0999285a6a49b988afdd). The two local compiler profiles each passed 12,703 tests and subtests with no skips. Fifteen fuzz targets ran 500,000 executions each.

The [Linux CI run for interleaved array accesses](https://github.com/yaseralnajjar/go/actions/runs/50439161061) passed on [930f5242](https://github.com/yaseralnajjar/go/commit/930f52426afac5b1829ea594bc837e1fd8a88f50). The two local profiles each passed 12,737 tests and subtests with no skips. Sixteen fuzz targets ran 500,000 executions each. All 920 workload runs passed and 179 of 180 dependency programs passed. All 29 ordinary objects matched stock Go. Median peak compiler RSS rose by 440 KiB. On 1,001 runs of `nestedborrow`, p99 process time measured 12.91 ms with ownership and 9.65 ms in ordinary mode.

**Bounded array borrows on v142.** The [index analysis](indexname.go) carries subscript ranges into [borrowing and parallel declarations](CHECKING.md#borrowing-from-disjoint-array-ranges). A [fuzzer](arrayloan_internal_test.go) checks signed and unsigned arithmetic against all 256 byte inputs per trial. The [execution tests](testdata/guards/projection_test.go) add 720 traces per configuration. [Lifetime tests](unwind_linux_amd64_test.go) cover return, panic, bounds recovery and channel transfer. A [compiler benchmark](MEASUREMENTS.md#compiling-bounded-array-borrows) measures the cost of computed indices.

**Writing through separate copies on v142.** [Copy summaries](projectionlive.go) carry live intervals through later declarations. Two direct copies of the same pointer can [write to separate parts](CHECKING.md#writing-through-separate-copies) of their shared allocation. [Execution tests](testdata/guards/projection_test.go) compare 624 traces per configuration. An [independent model](projectionlive_internal_test.go) tracks the elements required by each chain. The [compiler benchmark](MEASUREMENTS.md#compiling-writes-through-separate-copies) compares array copies with explicit element addresses.

**Live fields on v142.** The checker tracks [which parts of a borrowed object remain live](CHECKING.md#live-fields-of-a-pointer-copy) through branches, joins and loops. The [forward search](projectionlive_internal_test.go) checks the backward solution on generated graphs. The [execution tests](testdata/guards/projection_test.go) compare 288 traces per configuration. [Allocation traces](unwind_linux_amd64_test.go) check release of the entire allocation on return and recovery.

**Short-circuit operands on v142.** [Logical expressions](CHECKING.md#short-circuit-evaluation-and-recovery) can appear between calls that produce owners or inside temporary arguments. The [mixed store tests](testdata/guards/mixedstore_test.go) add 945 traces and the [argument tests](testdata/guards/calltemp_test.go) add 210 per configuration. The [logical fuzzer](logical_internal_test.go) checks that conditional operations stay out of the surrounding list of calls and guards. [Release traces](unwind_linux_amd64_test.go) and [rejection tests](replace_linux_amd64_test.go) check pending allocations and live loans.

**Named stores on v142.** A recovering defer can now observe an [earlier local write](CHECKING.md#recovering-between-named-stores) when a later independent operation fails. The [planner](mixedstore.go) also tracks new owners in short declarations that update existing variables. [Named store tests](testdata/guards/orderedstore_test.go) compare 1,208 executions per configuration. [Mixed store tests](testdata/guards/mixedstore_test.go) add 616 executions per configuration. [Allocation traces](unwind_linux_amd64_test.go) check rollback and successful transfers.

**Interrupted rotations on v142.** The compiler can preserve an [entry allocation](CHECKING.md#interrupting-a-pointer-rotation) across a failing scalar store. [Execution tests](testdata/guards/mixedstore_test.go) compare 600 traces per configuration. [Release tests](unwind_linux_amd64_test.go) cover loops, repeated destinations, two pending originals and a second failure point. The [rejection tests](replace_linux_amd64_test.go) include observed, borrowed, duplicated and previously moved inputs.

**Factory arguments on v142.** A [direct pointer factory with scalar inputs](CHECKING.md#evaluating-temporary-arguments-in-order) can evaluate nested calls and check arithmetic or indexing inside arguments. The [mixed assignment tests](testdata/guards/mixedstore_test.go) add 420 traces per configuration. [Release tests](unwind_linux_amd64_test.go) cover an argument that fails before a move, between acquisitions and after two acquisitions. The [argument fuzzer](calltemp_internal_test.go) also checks which calls may run before an operation whose effects are unknown.

**Mixed assignments on v142.** [Mixed writes](CHECKING.md#mixing-owners-and-scalars) can preserve a completed transfer across a scalar failure and roll back uncommitted allocations before recovery. [Tests](testdata/guards/mixedstore_test.go) compare 877 traces with ordinary Go in five configurations. A further [140 traces](testdata/guards/orderedstore_test.go) per configuration cover the effect of captures on assignment order. The [release tests](unwind_linux_amd64_test.go) distinguish failures before, between and after pointer stores. This revision rejected interrupted swaps.

**Assignment order on v142.** The [store planner](orderedstore.go) and [ordinary assignment lowering](../walk/assign.go) share the [write analysis](../ir/assignment.go). Checked operands that may observe earlier writes are saved before those writes. Other checks run at the corresponding store. [Trace comparisons](testdata/guards/orderedstore_test.go) matched 2,320 ordinary executions per configuration. [Allocation tests](expressionfault_linux_amd64_test.go) inspected the owner at release on 20 pairs of successful and failing paths. The [fuzzer](orderedstore_internal_test.go) checks the scheduled calls, snapshots and placement of checks against a separate model of local variables, arrays and slices.

**Indexed writes on v142.** [Scalar stores](CHECKING.md#checking-indexed-writes) can now include checked calls in a destination or source. A recovery handler can observe earlier writes in a parallel assignment. [Differential tests](testdata/guards/orderedstore_test.go) matched 1,472 ordinary traces in each of five configurations. [Allocation tests](expressionfault_linux_amd64_test.go) checked the payload and release count on ten pairs of successful and failing paths.

**Ordered scalar expressions on v142.** The [shared analysis](operandorder.go) checks calls and arithmetic or bounds failures before scalar assignments and returns commit their results. It keeps conditional operands on the branch that evaluates them. [Differential tests](testdata/guards/operandorder_test.go) compared 1,152 executions per configuration. [Release tests](expressionfault_linux_amd64_test.go) checked the final contents and lifetime of a live owner on 12 pairs of normal and exceptional exits.

**Faults in ordinary arguments on v142.** [Argument evaluation](CHECKING.md#evaluating-temporary-arguments-in-order) now handles integer division, remainder, signed shifts and selected indexes alongside calls and initializers. [Differential tests](testdata/guards/calltemp_test.go) matched 784 additional traces in each of five configurations. [Release tests](calltemp_linux_amd64_test.go) checked 13 more pairs of successful and failing calls. [Boundary tests](calltemp_test.go) cover signed overflow, narrow shift counts, indexes into strings, slices and arrays, and rejection of moved or conflicting pointers.

**Argument evaluation on v142.** The [checker](CHECKING.md#evaluating-temporary-arguments-in-order) preserves earlier snapshots and evaluates eligible calls in order, including calls inside scalar expressions. It stops before crossing an operand whose effects it cannot safely separate. [Differential tests](testdata/guards/calltemp_test.go) matched 255 ordinary execution traces in each of five configurations. [Release tests](calltemp_linux_amd64_test.go) checked 13 pairs of successful and failing invocations. The released values record the mutations that actually ran. The [rejection tests](calltemp_test.go) cover conflicting writes through aliases inside these arguments.

The targeted debug run passed 270 tests and subtests without skips. The [argument order fuzzer](calltemp_internal_test.go) completed 500,000 executions. The [compiler benchmark](MEASUREMENTS.md#evaluating-a-fallible-second-argument) measures compilation with 10,000 potentially failing initializers. All 29 ordinary object files matched stock Go. Across those inputs the median difference in peak compiler RSS was an increase of 386 KiB.

**Fresh call arguments on v142.** The [borrow checker](CHECKING.md#borrowing-a-fresh-call-argument) accepts fresh scalar and small pointer-free aggregate arguments after verifying the initializer, call and stack allocation. [Rejection tests](calltemp_test.go) cover moved sources, writes through aliases and retained addresses. [Execution traces](testdata/guards/calltemp_test.go) matched ordinary Go for 100 generated functions on three inputs in five configurations. [Allocation tests](calltemp_linux_amd64_test.go) observed no heap allocations during 4,096 iterations and recovery. Seven additional cases checked that each named owner was released exactly once on normal and exceptional exits. The archive contract is unchanged.

The targeted debug run passed 246 tests and subtests without skips. The [stack proof fuzzer](calltemp_internal_test.go) completed 500,000 executions, varying the argument position, target, escape decision and backing storage. A [compiler benchmark](MEASUREMENTS.md#passing-fresh-pointers-directly-to-calls) compares 10,000 calls with named and direct arguments.

**Shared calls on v142.** [Two copies of one pointer](CHECKING.md#sharing-a-pointer-for-reads) can overlap across calls when the compiler verifies all argument effects. The checker follows copies through other pointers and requires a separate proof for each repeated argument. This change preserves the package archive contract. [Negative tests](sharedread_test.go) cover transitive writes through calls, methods, generic functions and field addresses.

The [differential test](testdata/guards/borrowcall_test.go) matched ordinary Go for 100 functions with three inputs in five compiler configurations. Each function writes through the original pointer after both readers finish. The [write test](testdata/guards/sibling_test.go) generated 840 functions with writes before the last read. Ordinary Go accepted all of them. Both optimized and debug ownership compilers diagnosed the conflict on every source line. The [allocation tests](pointercopy_linux_amd64_test.go) check normal return, panic in an imported call and replacement of the original owner while two copies read the previous allocation. The [compiler benchmark](MEASUREMENTS.md#calls-through-shared-pointer-copies) compares calls through a chain of copies with calls through two copies of the same pointer.

The targeted debug run passed 298 tests and subtests without skips. The [shared call model](readcalls_internal_test.go) completed 500,000 fuzz executions across two independent groups of borrowers. The first 230 compatibility workloads at GOAMD64=v1 matched the previous results byte for byte.

**Parallel declarations on v142.** The [checker](CHECKING.md#borrows-in-short-declarations) can infer separate lifetimes for pointer and slice copies introduced in the same short declaration. Two [read-only pointer copies](CHECKING.md#sharing-a-pointer-for-reads) can also overlap when they share a source, even if they occur in separate declarations. The changes are local to the function body and preserve the existing archive contract. The [differential tests](testdata/guards/declarations_test.go) matched ordinary Go for 72 programs in five configurations. Each program ran with four inputs. The [negative tests](declarations_test.go) cover duplicate moves, overlapping writes, escaping stack addresses, transfers through channels and declarations that must retain simultaneous assignment semantics.

The optimized and debug runs each passed the same 1,074 targeted tests and subtests without skips. All ten [comparison groups](testdata/guards) passed. The [release tests](declarations_linux_amd64_test.go) observed one unmap per 16 KiB allocation on return, reassignment followed by exit, panic and worker cancellation. The [shared copy model](readcopies_internal_test.go) agreed with the checker on 500,019 fuzz executions. FuzzPointerCopy, FuzzSharedRead and FuzzBorrowStorePaths each completed 500,000 executions. All four workload reports and the [dependency report](testdata/compat/linux-amd64-v142-results.json) matched the previous run byte for byte. The dependency comparison still rejects `uuid.MustParse`.

The [declaration benchmark](MEASUREMENTS.md#parallel-declarations-of-local-borrows) measures compilation of 10,000 pairs. The [ordinary comparison](MEASUREMENTS.md#ordinary-builds-with-shared-pointer-copies) found identical objects and higher peak compiler memory on all 29 inputs.

**Disjoint array ranges on v142.** The checker can use a [stable subscript range](CHECKING.md#borrowing-from-separate-parts-of-an-array) to separate two arguments that borrow the same field in different rows. This refinement only affects local call checks. The archive format and exported summaries are unchanged.

The revised compiler passed 438 targeted tests and subtests without skips. FuzzIndexSpan, FuzzArrayIndexFlow and FuzzStackCells each completed 500,000 executions. The [two matrices](testdata/guards/localcopy_test.go) checked 800 compiler decisions across both address forms and both optimization profiles. The 240 index cases and 144 field cases matched ordinary Go in five configurations. All four workload reports and the [180-program dependency report](testdata/compat/linux-amd64-v142-results.json) matched [e6e8f44e](https://github.com/yaseralnajjar/go/commit/e6e8f44ead51484f2f2ef7434b1d2a199e139b8a) byte for byte.

The [index range benchmark](MEASUREMENTS.md#borrowing-from-disjoint-index-ranges) uses the same two ranges in both workloads. The [ordinary compiler comparison](MEASUREMENTS.md#ordinary-builds-with-the-index-range-analysis) found higher peak memory on all 29 inputs.

**Ownership archive v142.** A synchronous call can borrow [different fields of indexed records](CHECKING.md#borrowing-separate-fields-at-variable-indices) in a private stack array. The checker compares possible addresses even after a chain of pointer copies. It still rejects conflicting writes when two indices could select the same field. The [array bounds analysis](CHECKING.md#reassigning-an-array-index) handles a subscript formed by subtracting a bounded index from the last valid index, including in debug builds.

The [four-worker example](testdata/compat/rowstats.go) passed 100 runs each with default flags, `-l`, `-N -l`, `-d=zerocopy=0` and `-d=ssa/check/on`. For this package with imports, the driver still requires `-l` with `-N`. In the [overlap matrix](testdata/guards/localcopy_test.go), direct and pointer-based calls each produced 96 acceptances and 32 expected rejections per compiler profile. All 240 [index cases](testdata/guards/indexflow_test.go) and 144 [field cases](testdata/guards/stackcells_test.go) matched ordinary execution in five configurations.

The revised compiler passed 374 targeted tests and subtests without skips. FuzzStackCells, FuzzArrayIndexFlow, FuzzIndexNames, FuzzMaskedIndexNames and FuzzIndexPositions each completed 500,000 executions. The Go command scripts, documentation check, runtime race tests and selected compiler, scheduler, linker and standard library tests passed.

All 230 workloads passed at each of four AMD64 levels. All 920 ordinary executables matched stock Go 1.27.5, and the four reports matched v141 byte for byte.

The [dependency comparison](testdata/compat/linux-amd64-v142-results.json) passed 179 of 180 examples. The new worker case passed and `uuid.MustParse` remains rejected. All 180 ordinary executables matched Go 1.27.5. The [field benchmark](MEASUREMENTS.md#borrowing-fields-at-variable-indices-on-v142) compares compiler costs for fixed and variable indices. With ownership disabled, the [ordinary compiler comparison](MEASUREMENTS.md#matched-ordinary-compiler-builds-on-v142) found a 3.55% median increase in CPU time and higher peak memory on 28 of 29 inputs.

**Compiler cost on v141.** The [block optimization](MEASUREMENTS.md#sharing-index-checks-within-basic-blocks) shares a proof between accesses separated by statements that leave the index unchanged. At 512 independent indices the compiler allocated 1.12 MB per analysis instead of 53.29 MB when all definitions preceded all uses. Allocations for adjacent definitions and uses were unchanged. Timing was mixed on smaller inputs. No archive contract changed.

The optimized and debug compiler profiles each passed 738 targeted tests and subtests, including 13 channel cleanup cases rerun with syscall tracing. Both profiles used the same [sources](indexflow.go). FuzzIndexPositions and FuzzArrayIndexFlow each completed a million executions. The loop model still agreed in all 21,296 cases. The four workload reports and the dependency report matched [4e83b4e4](https://github.com/yaseralnajjar/go/commit/4e83b4e42847f2b0d13061d69ee766bd9b4eba09) byte for byte.

**Ownership archive v141.** Results below refer to [4e83b4e4](https://github.com/yaseralnajjar/go/commit/4e83b4e42847f2b0d13061d69ee766bd9b4eba09) before that optimization. The [array bounds check](CHECKING.md#reassigning-an-array-index) follows incoming assignments to a local index across branches, swaps and loops. A later change to the index leaves an earlier address valid. Knowing that both accesses are in bounds does not establish that their addresses are distinct.

The optimized and debug compiler profiles each passed 11,887 tests and subtests without skips, including 15 positive cases and 18 rejection cases for reassigned indices. Both profiles passed the original 24 language and 10 behavior examples. All [180 generated programs](testdata/guards/indexflow_test.go) matched ordinary Go in five compiler configurations. The [loop model](indexflow_internal_test.go) agreed with the compiler on all 21,296 combinations of initial indices and operations in its finite domain. FuzzArrayIndexFlow, FuzzIndexNames, FuzzMaskedIndexNames and FuzzStackRegion each completed 500,000 executions.

The 230 workloads passed at each of four AMD64 levels. All 920 ordinary executables matched Go 1.27.5. The four workload reports matched v140 byte for byte. The [dependency report](testdata/compat/linux-amd64-v139-results.json) also stayed unchanged, with 178 of 179 programs passing and `uuid.MustParse` still rejected. The [compiler measurements](MEASUREMENTS.md#reassigning-indices-on-v141) include the cost of a reassigned index. The [ordinary build measurements](MEASUREMENTS.md#matched-ordinary-compiler-builds-on-v141) show higher peak compiler memory for all 29 inputs.

**Ownership archive v140.** A [field or array address](CHECKING.md#selecting-a-field-through-a-local-pointer) can be selected through an earlier fixed stack pointer. The checker verifies the offset in the original object even after a chain of copies or a change of pointer name. A projection of a variable element keeps the full uncertain interval. The [compiler comparison](MEASUREMENTS.md#selecting-a-field-through-a-pointer-on-v140) holds the number of pointer declarations constant.

The debug compiler profile passed all 11,817 tests and subtests. The optimized command failed in two TestBorrowCallPaths cases when a build cache cleanup removed files still in use. The entire group passed separately on the same compiler. The combined optimized inventory also covers all 11,817 checks. Neither profile skipped any checks.

The [four-cell model](testdata/guards/localcopy_test.go) predicted 58 acceptances and 14 rejections per address form and compiler profile. The compiler agreed in all 288 cases. The [generated calls](testdata/guards/borrowcall_test.go) matched 450 ordinary traces in each of five configurations. FuzzStackRegion, FuzzProjectedReceiver, FuzzIndexNames and FuzzPointerCopy each completed 500,000 executions.

All 230 workloads passed at all four AMD64 levels. All 920 ordinary executables matched Go 1.27.5. The four workload reports and the [dependency report](testdata/compat/linux-amd64-v139-results.json) matched v139 byte for byte. The graph of uuid.MustParse remains the only rejected dependency example among 179.

**Ownership archive v139.** A [copy of a fixed local address](CHECKING.md#copies-of-local-addresses) retains its original stack slot. The checker tracks the byte range and any variable index through a chain of copies. It checks the identity and lifetime of each link after escape analysis. Passing two overlapping copies to a call that writes through either one fails compilation. The [compiler measurements](MEASUREMENTS.md#compiling-copies-of-local-addresses-on-v139) include the extra cost of 10,000 copies.

The first full runs exposed a missing diagnostic for a slice header passed by address. Checking frame uses before loan inference restored the original rejection. All 99 focused checks then passed in each compiler profile.

The corrected compiler passed 11,797 distinct tests and subtests per profile, including reruns. During the full runs a build cache cleanup removed files in use by TestBulkSlices in the optimized profile and two TestRangeIndexReject cases in the debug profile. Both full commands returned failure. Each affected test group passed separately on the same toolchain. The combined inventory has no skips.

The [cell model](testdata/guards/localcopy_test.go) predicted 58 acceptances and 14 rejections in each of two compiler configurations. All predictions matched. The [call tests](testdata/guards/borrowcall_test.go) matched 360 ordinary traces in each of five configurations. FuzzStackRegion, FuzzJoinedLoans, FuzzPointerCopy and FuzzIndexNames each completed 500,000 executions.

All 230 workloads passed at every AMD64 level, and all 920 ordinary executables matched Go 1.27.5. The four reports match v137 byte for byte. The [dependency run](testdata/compat/linux-amd64-v139-results.json) passed 178 of 179 examples. The new [counter example](testdata/compat/tally.go) checks generic writes through copies of independent field addresses in two workers. The dependency graph of uuid.MustParse remains unsupported.

**Ownership archive v138.** A [call through a pointer copy](CHECKING.md#calls-on-different-paths) may update the value on a branch that cannot reach a shared read within the same borrow. The checker walks both directions from each shared read. It checks the effect of every overlapping argument, including repeated arguments and calls through later copies. [Release traces](pointercopy_linux_amd64_test.go) check normal return and panic after mutation. The [compiler measurements](MEASUREMENTS.md#checking-pointer-copies-on-v138) cover chains of 8 to 512 copies.

The ordinary runtime test harness could stall when GC started during a raw futex wait. The [test adapter](../../../../runtime/export_ownership_linux_amd64_test.go) now gives up its processor during blocking lock acquisition. With the previous adapter, both [forced collections](../../../../runtime/ownership_rwmutex_linux_amd64_test.go) timed out. The updated reader and writer cases passed 200 repetitions with GOGC=10, another 90 across one, two and four CPUs, and 30 with the race detector. Checked executables use the same lock implementation as v137.

Each compiler profile passed 11,765 distinct tests and subtests without skips. After a workspace restart, the optimized run retained 974 completed top-level ownership tests and the debug run retained 977. Each resumed with the first unfinished test. The combined logs for each profile cover the entire v137 inventory and 24 new checks. The stricter rejection diagnostics also passed a separate rerun in both profiles.

[Generated programs](testdata/guards/borrowcall_test.go) matched 225 ordinary traces in each of five configurations. Four fuzz targets each completed 500,000 executions. All 230 workloads passed at each of the four AMD64 levels. All 920 ordinary executables matched Go 1.27.5. The four reports matched the v137 results exactly. The [dependency run](testdata/compat/linux-amd64-v138-results.json) passed 177 of 178 examples, including the new [generic worker example](testdata/compat/preview.go). The dependency graph of uuid.MustParse remains unsupported.

**Ownership archive v137.** A [parent's final launch](childsnapshot.go) can publish its child at return. A [partial reservation](../../../../runtime/ownership_stackrun_linux_amd64.go) can provide the last 2 to 63 fixed stacks after a full group. [Traces](workergrowth_linux_amd64_test.go) check guard pages, release intervals and retries after allocation failure. [Cancellation tests](../../../../runtime/ownership_stack_linux_amd64_test.go) cover every group size from 2 to 64. The [paired measurements](MEASUREMENTS.md#worker-launches-on-v137) show lower median CPU cost for both worker workloads. Both still took longer than ordinary Go.

Both compiler profiles passed 11,741 tests and subtests without skips. FuzzChildGuards and FuzzChildSnapshots each ran 500,000 inputs. All 230 compatibility workloads passed at all four AMD64 levels. All 920 ordinary binaries matched Go 1.27.5. Compared with v136, only ownership binary hashes changed in the reports. The same programs passed and used the same checked startup routines. The [dependency suite](testdata/compat/linux-amd64-v137-results.json) accepted 176 of 177 programs. The dependency graph of uuid.MustParse remains unsupported.

**Ownership archive v136.** Several [slice views in a loop](CHECKING.md#binding-a-view-on-each-iteration) can share a release slot. The compiler follows each view and its descendants across growth, including paths through a later iteration. The [lowered code check](slicesave.go) verifies every binding and the common release. [Worker tests](worker_slice_linux_amd64_test.go) cover resumption and cancellation with two live readers.

Both compiler profiles passed 11,728 tests and subtests without skips. The [growth tests](testdata/guards/defergrowth_test.go) compared 972 loop cases against ordinary Go under five compiler configurations. FuzzSliceSave and FuzzFlowGrowth each ran 500,000 inputs. All 230 compatibility workloads passed at all four AMD64 levels. All 920 ordinary binaries matched Go 1.27.5. The compatibility reports matched v135 byte for byte. The [dependency suite](testdata/compat/linux-amd64-v135-results.json) accepted 176 of 177 programs. The dependency graph of uuid.MustParse remains unsupported.

**Ownership archive v135.** A [view declared inside a loop](CHECKING.md#binding-a-view-on-each-iteration) can keep the previous array live across append. The compiler records the release before checking the loop so an exit before a later binding also discharges the earlier obligation. [Mapping traces](framesave_linux_amd64_test.go) cover shared arrays, replacement, skipped iterations, early returns and recovery. [Worker traces](worker_slice_linux_amd64_test.go) check resumption and cancellation.

Versions 133 and 134 were development builds. The [differential tests](testdata/guards/defergrowth_test.go) compared 486 cases against ordinary Go under each of five compiler configurations. Both compiler profiles passed 11,712 tests and subtests without skips. Three fuzz targets each ran 500,000 inputs. All 230 compatibility workloads passed at all four AMD64 levels. All 920 ordinary binaries matched Go 1.27.5. The [dependency tests](testdata/compat/linux-amd64-v135-results.json) passed 176 of 177 programs. The dependency graph of uuid.MustParse remains unsupported.

**Ownership archive v132.** A [pointer copy](CHECKING.md#copies-of-a-borrowed-pointer) can continue an earlier borrow through its own last use. A field or array element keeps only the corresponding part of the original object borrowed when the intermediate names die. The [control-flow check](borrowstore.go) distinguishes a read and a write on mutually exclusive paths from a loop that reaches both during one loan. The compiler retains the ordinary move when the source is no longer needed.

[Runtime traces](pointercopy_linux_amd64_test.go) follow separate generations across replacement, return and panic. A [stream of 32,768 records](testdata/bench/loanstream/main.go) combines channel transfer, field borrowing and a conditional write. Its consumer checks the received pointer only on a successful delivery. The [same analysis](logical.go) checks short-circuit conditions around map lookups.

Versions 126 through 131 were development builds. Tests initially wrote the archive version as a UTF-8 code point instead of the required single byte. After a workspace restart, each compiler profile retained 1,157 completed top-level ownership tests and ran the remaining 680, including every affected archive test, with the corrected fixtures. The combined results covered 11,665 passing tests and subtests per profile without skips. Four fuzz targets completed 500,000 inputs each during development. All 229 checked benchmarks ran at four GOAMD64 levels. The 916 ordinary executables matched Go 1.27.5. The [library comparison](testdata/compat/linux-amd64-v132-results.json) accepted 176 of 177 programs. The dependency graph of uuid.MustParse remains unsupported.

**Ownership archive v125.** A [pointer receive](receiveexpr.go) can replace an existing owner, including in a winning select case. A simultaneous assignment can mix receives and calls with stable scalar arguments. Each result gets its own cleanup slot while later operands run. [Allocation traces](refill_linux_amd64_test.go) cover early failure and rollback. A [separate check](cleanupaudit.go) matches each exit sequence to its pending cleanup obligations.

A [shared guard check](logical.go) covers map lookups and pointer receives. It verifies that a later test such as `*p > 0` in `ok && *p > 0` runs only on success. The runtime keeps [select records](../../../../runtime/ownership_workers_linux_amd64.go) separate from the worker state used on every dispatch. The two arrays share one allocation and retire together.

Versions 117 through 124 were development builds. Both compiler profiles of v125 passed 11,534 tests and subtests without skips. After an interruption, each profile resumed with the first unfinished top-level test. The combined results cover the full inventory. Five fuzz targets completed 500,000 inputs each during development. All 228 checked benchmarks ran at four GOAMD64 levels. The 912 ordinary executables matched Go 1.27.5. The [library comparison](testdata/compat/linux-amd64-v125-results.json) accepted 176 of 177 programs. The dependency graph of uuid.MustParse remains unsupported.

**Ownership archive v116.** A [direct launch](RUNTIME.md#moving-an-owner-into-a-worker) can move a pointer, a field or a slice into a goroutine. Main can read a scalar from an outgoing argument before the move. In a bounded loop, workers can start from a fresh allocation initialized with a snapshot of the loop variable. [Release tests](launchowner_linux_amd64_test.go) cover failure before publication, shutdown before the worker starts and cancellation after delivery.

A [replacement](replace.go) can restore a moved owner, even if only some paths moved it. [Generated cases](replace_linux_amd64_test.go) check which operations at the join still require the original value. The [bounds check](rangecontract.go) also handles a preceding element when a guard proves subtraction cannot underflow.

Each shared channel now counts [waiting select cases](../../../../runtime/ownership_select_linux_amd64.go). A selection on an unrelated channel no longer blocks direct buffered transfers. A concurrent length query takes the same lock as a transfer or yields to the scheduler.

Versions 104 through 115 were development builds. The initial runs in both compiler profiles found older tests that required rejection even after a move had given the original allocation a new owner. [Lifetime traces](replace_linux_amd64_test.go) check the two allocations separately. A [worker transfer](launchowner_linux_amd64_test.go) can also move an owner through an alias or after evaluating a scalar argument. The revised negative cases read a moved variable before its next store, send a borrowed address, violate the input length contract or mutate a value while a worker owns it. Including targeted reruns of the updated tests, 11,334 distinct tests and subtests passed in each profile without skips. Five fuzz targets ran 500,000 inputs each during development. All 226 checked benchmarks passed at each of the four GOAMD64 levels. The 904 ordinary executables matched Go 1.27.5. The [library comparison](testdata/compat/linux-amd64-v116-results.json) accepted 176 of 177 programs. The dependency graph of uuid.MustParse remains unsupported.

**Ownership archive v103.** A [borrow of a list node](CHECKING.md#borrowing-and-consuming-a-chain) can end before a pop, including on paths through a switch or loop. A [generic constructor](chainfactory.go) can reuse the same list representation across packages. A worker can consume a private list or [shorten a slice](drainloop.go) when the lowered loop proves progress along every backedge.

A [parent worker](RUNTIME.md#private-child-arguments) passes changed scalar arguments by value, with two words inline and an owned copy of any remainder. Each child keeps its own arguments across suspension and migration. Parent groups with conditional launches preserve the order of selected calls. The scheduler can [reuse a detached stack](../../../../runtime/ownership_stackrun_linux_amd64.go) after clearing it. [Cancellation and exit tests](workerexit_test.go) include a child that calls Goexit.

Versions 97 through 102 were development builds. Both compiler profiles of v103 passed 11,085 tests and subtests without skips. All 224 checked benchmarks ran at four GOAMD64 levels. The 896 ordinary builds matched Go 1.27.5. The [library comparison](testdata/compat/linux-amd64-v103-results.json) accepted 176 of 177 programs, including a [parallel hash](testdata/compat/subrangehash.go) that constructs and consumes a generic list. The dependency graph of uuid.MustParse remains unsupported.

The [Linux CI run for v103](https://github.com/yaseralnajjar/go/actions/runs/49849411996) passed bootstrap, ordinary binary comparisons, the benchmark corpus and the full runtime and toolchain tests at [5165c6f4](https://github.com/yaseralnajjar/go/commit/5165c6f408730d570925ee6dcfd2f76ccd9f5063).

**Ownership archive v96.** A [saved view](CHECKING.md#keeping-a-view-across-append) can outlive two growths of the same slice. The compiler keeps each displaced allocation until its last reader finishes. It rejects transformations that could change observable aliasing. The [independent check](slicesave.go) follows the saved release obligation and subsequent reads in the lowered program. [Worker tests](worker_slice_linux_amd64_test.go) exercise cancellation with a live view.

A [deferred reader](CHECKING.md#retaining-a-deferred-argument) can use an old slice, child pointer or fixed-key map entry across a replacement. [Traces](retirement_linux_amd64_test.go) check reclamation after registered and skipped calls. The [generated tests](testdata/guards/defergrowth_test.go) matched 1,080 ordinary traces under each of five flag combinations.

A [short-circuit expression](CHECKING.md#short-circuit-evaluation-and-recovery) preserves the evaluation order of calls that can panic. [Generated inputs](testdata/guards/logical_test.go) matched 4,096 ordinary traces in each of three configurations. [Nested initializers](initpure_test.go) share a checked body while retaining a separate check of every argument. The [hash workload](testdata/compat/guardhash.go) checks recovery and data processing together.

Versions 89 through 95 were development builds. The first full runs found four outdated rejection tests. Both compiler profiles reran every test in the three affected files after updating the fixtures. The combined inventory covers 10,887 passing tests and subtests per profile without skips. [Receiver tests](namedreceiver_test.go) check both the inlining rejection and the result with inlining disabled. [Method tests](method_test.go) check which writes reach a retained slice and reject overlapping arguments. [Size tests](sized_test.go) compare old and new slices across a forced growth and reject indexing beyond the saved length. All 222 checked benchmarks ran at four GOAMD64 levels. The 888 ordinary builds matched Go 1.27.5. The [library comparison](testdata/compat/linux-amd64-v96-results.json) accepted 175 of 176 programs. The dependency graph of uuid.MustParse remains unsupported.

**Ownership archive v88.** [Deferred reads](CHECKING.md#retaining-a-deferred-argument) keep a displaced owner alive only when registration succeeded. In the [retention workload](testdata/bench/retain/main.go), two readers span a million replacements. The [ledger](ledger_linux_amd64_test.go) verifies each release and a peak of four live objects. The compiler distinguishes a temporary array borrow from a transfer across a loop edge. Generated cleanup invalidates outstanding borrows without extending the lifetime inferred from source uses.

A [read-only call](COMPATIBILITY.md#borrowing-a-package-array) can take a constant slice of a private scalar array. [Unsigned bounds](rangecontract_test.go) cover values outside the signed range, narrowing and writes after a guard. The [hashing workload](testdata/compat/dispatchhash.go) checks imported read effects, conditional launches and pointer transfers together.

A [worker](RUNTIME.md#conditional-child-launches) can launch children from blocks, conditionals and expression switches. The compiler verifies each guard in its original branch. A skipped branch consumes no runtime slot. Shortening a chain or starting siblings directly still requires an unconditional body. The compiler and runtime must agree on the ordinal check. The version change invalidates earlier archives.

A [recovery handler](CHECKING.md#borrowing-in-a-recovery-handler) can take a named pointer, slice or scalar map as an explicit argument. The [registration tests](recoverypointer_test.go) compare handler order and the values observed through saved and captured pointers. The [map ledger](ledger_linux_amd64_test.go) checks every table release through 4,096 entries.

The [text callbacks](../../../../strings/ownership_map.go) can produce an owned snapshot or a borrow of the first input. The [comparison](callbackstring_test.go) covers every pair of input bytes and checks callback order. A [worker](testdata/compat/maphash.go) consumes the normalized key via a slice channel.

A [worker frame](RUNTIME.md#holding-a-buffer-during-a-channel-operation) can keep a factory result or dynamically sized buffer across a word exchange or selection. [Native traces](worker_slice_linux_amd64_test.go) cover cancellation before and after a match. The histogram ledger checks 8,192 acquisitions and a single live table.

The [length analysis](CHECKING.md#following-a-slice-cursor) uses the comparison at each actual branch. It fixes incorrect acceptance of advances after an empty conditional or under an inverted test. [Regression tests](advance_test.go) cover strings, slices, short circuits, loops and switch cases. The [generated programs](testdata/guards/guards_test.go) cover 5,440 compilation decisions for byte slices and strings. In each of four configurations the compiler accepted 408 safe programs and rejected all 952 unsafe ones. The [hash comparison](testdata/compat/windowhash.go) exercises all tail lengths through 271.

An [immediate loan](lendbytes.go) can supply immutable string bytes to a verified reader. [Tests](lendbytes_test.go) check that changing the dependency to write or inspect capacity invalidates the caller. The [ledger](ledger_linux_amd64_test.go) checks one snapshot for 32,768 calls.

Versions 80 through 87 were development builds. Both compiler profiles of v88 passed 10,631 tests and subtests without skips. All 218 checked benchmarks ran at four GOAMD64 levels. The 872 ordinary builds matched Go 1.27.5. The [library comparison](testdata/compat/linux-amd64-v88-results.json) accepted 174 of 175 programs. The dependency graph of uuid.MustParse remains unsupported.

**Ownership archive v79.** A [local pointer](localborrow.go) can borrow a substructure or array element. The [control-flow analysis](joinloan.go) keeps overlapping stack borrows together across branches and loops. Binding a variable index requires a bounds proof and reserves the containing array for conflict checks. The [reverse check](joinloanaudit.go) follows uses to their possible sources. Escape analysis must preserve the root, byte interval and original index. A [method](receiver.go) can use one field of a nested receiver while another argument borrows a different field.

For an [immediately joined task](taskread.go), the parent can supply fixed scalar projections of arrays and nested records, including reads through a fixed local pointer. The [allocation test](ledger_linux_amd64_test.go) checks 4,097 results with the same storage bound as the direct-field workload. Neither a mutable reference across goroutines nor a general-purpose shared heap is supported.

The [cleanup check](cleanupaudit.go) distinguishes scope exit and failed assignment from leaving a function. Tests inject duplicate physical slots across the scope boundary, unconditional release of a deferred argument and extra work inside a nil comparison. This checks generated operations at the point of emission. General unwinding still needs verification across the whole control-flow graph after subsequent transformations.

A [field getter](fieldresult.go) can return a fixed subobject of its only pointer parameter. A result borrowed at offset zero still carries no release obligation. The [archive checks](fieldresult_internal_test.go) require an actual subobject of the declared result type. Changing which field is returned [invalidates existing callers](importrelay_test.go). In a caller the same interval participates in direct argument checks, last-use analysis and branch or loop selection.

A [direct return](CHECKING.md#returning-a-borrow-of-a-field) can preserve that origin across packages and generic calls. The compiler checks each emitted instantiation and propagates offsets through a graph with one outgoing edge per forwarding function. The [generic box trace](fieldresult_linux_amd64_test.go) checks release of two independently owned blocks after borrowing their elements and moving one over the other. The box must still be separable into local owners. Passing an unsplit owner graph through a dynamic method or a generic interface requires additional ownership and effect information.

[Mapping traces](fieldresult_linux_amd64_test.go) check the lifetime of a 16 KiB array across replacement, deferred reads, loop exits, recovery and worker cancellation. The source must be a named live owner or pointer parameter. General returned references, arbitrary accessor bodies and dynamically selected offsets remain outside this contract.

Version 78 was a development build for the local analysis and task changes. Both compiler profiles of v79 passed 10,038 tests and subtests without skips. All 212 checked benchmarks ran at four GOAMD64 levels. The 848 ordinary builds matched Go 1.27.5. The [library comparison](testdata/compat/linux-amd64-v79-results.json) accepted 166 of 167 programs. The dependency graph of uuid.MustParse remains unsupported.

**Ownership archive v77.** The [checked os package](../../../../os/ownership_linux_amd64.go) supplies arguments and read-only environment lookups. Its reachable tables borrow startup bytes until every worker has stopped. The [lifetime tests](processenv_linux_amd64_test.go) check the exact mapping pairs for arguments, environment, both or neither. [Local views](texttable.go) can borrow package string tables through chains of fresh declarations. A [string map](stringkey_linux_amd64_test.go) can retain the bytes of a direct indexed read for the life of an entry. Address-taking, mutations, unproved bounds and escaping headers remain rejected.

A [bounded launch loop](workerrange.go) can continue with ordinary statements after starting a worker. Each possible launch gets its own capture slot. A loop with a subsequent exchange can reuse a retired stack. A [private launcher](launcher.go) can return a scalar through guards and nested branches without duplicating the caller's continuation. The [child exit test](workerexit_linux_amd64_test.go) checks a helper that calls Goexit while the child still owes a deferred read. Child launches require the existing forwarding proof. General nested spawns and mutable shared memory remain unsupported.

Both compiler profiles passed 9,798 tests and subtests without skips. All 209 checked benchmarks ran at four GOAMD64 levels. The 836 ordinary builds matched Go 1.27.5. The [library comparison](testdata/compat/linux-amd64-v77-results.json) accepted 162 of 163 programs. The dependency graph of uuid.MustParse remains unsupported.

**Ownership archive v76.** The [record assignment pass](recordassign.go) stages new literals before the first destination changes. It tracks repeated destinations and separate moves of an ancestor and a child. A [cancellable helper](cancelresult.go) may return unnamed scalar values. Callers publish those results only on the normal edge. [Recursion proofs](recursion.go) allow a signed countdown to zero if every initial argument is nonnegative and no step can cross zero. A direct call through a dependency can now use a verified method body with a concrete receiver.

The [builder tests](builder_test.go) cover private text accumulation, snapshots across reset, UTF-8 encoding and short declarations for write results. The [duration tests](sleep_linux_amd64_test.go) compare conversion, truncation, rounding and saturation with the host library. A [runtime test](pool_linux_amd64_test.go) checks which executables can update allocation bitmaps without atomic instructions. Executors with parallel workers still use the atomic paths.

Both compiler profiles passed 9,670 tests and subtests without skips. All 207 checked benchmarks ran at four GOAMD64 levels. The 828 ordinary builds matched Go 1.27.5. The [library comparison](testdata/compat/linux-amd64-v76-results.json) accepted 160 of 161 programs. The dependency graph of uuid.MustParse remains unsupported.

**Ownership archive v75.** A [record factory](recordtree.go) can construct several owners in a finite tree, including a literal of recursive type. The compiler evaluates scalar arguments once and tracks each field separately. [Slice sends](packet_linux_amd64_test.go) can transfer one field and leave the other fields live. A worker can hold a large fixed-size [scratch buffer](packetslice.go) across suspension. Its backing storage remains private until the enclosing scope exits. A [library example](testdata/compat/packets.go) sends two buffers to a worker that hashes them and forwards the results.

The compiler tracks [local loans](localborrow.go) to individual scalar fields and constant array elements across escape analysis. The scheduler can [return unused stack pages](../../../../runtime/ownership_shrink_linux_amd64.go) to Linux without moving live frames. [Cancellation](cancellation.go) propagates through private helpers that suspend on a timer. One test holds an owner in each of 1,024 suspended frames and verifies the order and contents of every release on shutdown. The [ledger](ledger_linux_amd64_test.go) checks the full live byte ranges of allocations, including resizes.

The [mutex checks](mutex.go) cover whole package records and distinguish read and write access. The [runtime](../../../../runtime/ownership_rwmutex_linux_amd64.go) allows concurrent readers, reserves a waiting writer's turn and wakes waiters on the last reader's departure. Lock upgrades, suspending while holding a lock and unprotected accesses to sibling fields are rejected.

Both compiler profiles passed 9,446 tests and subtests without skips. All 204 checked benchmarks ran at four GOAMD64 levels. The 816 ordinary builds matched Go 1.27.5. The [library comparison](testdata/compat/linux-amd64-v75-results.json) accepted 158 of 159 programs. The dependency graph of uuid.MustParse remains unsupported.

**Ownership archive v74.** The [test driver](../../../go/internal/test/ownership.go) runs top-level tests directly. The [driver scripts](../../../go/testdata/script/ownership_test.txt) cover internal and external tests, packages with shared dependencies, filtering, timeouts, repeated failures and unsupported flags. The [process tests](testmain_linux_amd64_test.go) verify rejection of private state accesses. Both ordinary toolchains must produce the same [test executable](testdata/compat/harness/roundtrip_test.go) before its checked counterpart can qualify.

[Private package pointers](staticcell.go) with no observable identity can occupy static storage. A single [launch helper](launcher.go) in main can copy scalar arguments, launch a worker and pass a result to the rest of main. The [list representation](chainvalue.go) can replace a fresh pointer with its value if all observations are scalar reads. A separate path retains ownership of general pointer payloads.

A [writer](prefixcontract_test.go) can delegate the whole operation while preserving the caller’s obligation to supply a long enough buffer. A [method directory](methodsummary_test.go) records a string method even if its body was omitted. A missing entry initially caused subsequent records to be misread. The revised reader and writer agree on the signature before checking the implementation. The [Unicode test](frozen_test.go) checks 13 character predicates over all code points.

Both compiler profiles passed 9,236 tests and subtests without skips. All 200 checked benchmarks ran at four GOAMD64 levels. The 800 ordinary builds matched Go 1.27.5. The [library comparison](testdata/compat/linux-amd64-v74-results.json) accepted 157 of 158 programs. The dependency graph of uuid.MustParse remains unsupported.

**Ownership archive v73.** Builds 70 through 72 were used during development. This qualification covers the combined changes. A [worker test](ledger_linux_amd64_test.go) transfers a slice, suspends the worker, selects between two buffers and handles a failed generic acquisition. Ten repeated runs checked both the successful and failed acquisitions, the returned payload and all five retirements.

**Scheduled sleep and cancellation.** The [time subset](../../../../time/ownership_linux_amd64.go) adds durations and Sleep. A [monotonic deadline](RUNTIME.md#sleep-and-cancellation) survives interrupted waits. The scheduler stores one heap cell per possible sleeper. The [fuzzer](../../../../runtime/ownership_timer_linux_amd64_test.go) compared removals with the original deadlines for 500,000 inputs, checking identity, uniqueness and order. A shutdown test exposed a premature reset of the cancellation state. The corrected test run accounted for all 65 allocations and completed without waiting for the deadlines.

**Generic recovery and rollback.** Private [generic helpers](recoveryshape.go) in main can return a failure signal to a handler in a caller. The [result check](results.go) protects mixed scalar results before conversion. A [factory](genericunwind_test.go) can return a fresh scalar owner. The failure path cannot inspect or release the uninitialized result. Both result guard fuzzers ran 500,000 cases.

The [replacement test](testdata/bench/guardpair/main.go) checks both positions of a failed assignment. The allocation ledger verified 180,224 releases in each profile, with at most four objects live. Recovery observed the original pair after either failure. The [tuple tests](genericunwind_test.go) cover forwarded calls, mixed widths, discarded results and failures before assignment to named results.

**Successive borrowers.** The [flow check](joinloan.go) permits several borrowers of the same scalar slot or slice when each loan ends before a conflicting binding. A completed call, direct element access, derived loan or traversal can precede a change of header. [Bounds](extent.go) expire on replacement. The checker rejects rebinding during a value range or while a derived loan remains live. Fixed allocation frames [reconstruct](frameview.go) the sources after escape analysis. The [ledger](ledger_linux_amd64_test.go) verified both backing arrays after 524,288 updates per run. The independent flow and connected borrower models ran 500,000 fuzz cases apiece.

**Read-only package string tables.** A [checked table](texttable.go) can supply strings to an importer, a worker or a direct read-only call. The late check verifies each argument against its callee's effect summary. The [argument fuzzer](texttable_internal_test.go) ran 500,000 cases. The [catalog test](ledger_linux_amd64_test.go) verified 65,536 generated keys with a peak of one eight-byte allocation in each build.

Both compiler profiles passed 9,135 tests and subtests without skips. All 199 checked benchmarks ran at four GOAMD64 levels. The 796 ordinary builds matched Go 1.27.5. The [library comparison](testdata/compat/linux-amd64-v73-results.json) accepted 152 of 153 programs. The dependency graph of uuid.MustParse remains unsupported.

**Borrowing across loops, maps and pipelines on v69.** A selected borrow can start inside a branch, case or loop body. Its source must live at least as long as the selection. A [map entry](ownermap.go) supplies a loan that must end before deletion, replacement or clear. A nested [list assignment](chain.go) can extend the old list or replace it after evaluating new payloads. Tests exercise both operations in generic code from another package.

[Packet routes](packetroute.go) carry fixed-layout records and scalar slices across worker launches. The [three-queue example](testdata/bench/forwardpipe/main.go) makes 32,768 allocations in its producer. Two workers update each item in place. The [allocation ledger](ledger_linux_amd64_test.go) checks contents and release order and limits live payloads to the six queue slots and four frames. Shutdown tests cover all nine pairs of queue capacities from zero to two. Deferred close requires a single proven closer. The [digest comparison](testdata/compat/digest.go) forwards bytes through xxhash.Sum64. The compiler rechecks loop progress for a final slice cut before admitting that function on a worker.

Five rejection tests initially exposed a path where a failed forwarding proof let a worker keep using the received slice. The [slice check](slice.go) now permits a growable header only at the final receiver. Every forwarding borrow must survive both the forward and backward checks. Fuzzing compared selected loans, packet lifetimes and channel reachability with independent graph calculations for 500,000 inputs each.

After a workspace restart both profiles reran the last interrupted group and every following group. The combined logs match the compiler test inventory. Both compiler profiles passed 8,919 tests and subtests without skips. All 194 checked benchmarks ran at four GOAMD64 levels. The 776 ordinary builds matched Go 1.27.5. The [library comparison](testdata/compat/linux-amd64-v69-results.json) accepted 144 of 145 programs. The dependency graph of uuid.MustParse remains unsupported.

**Synchronous file I/O and error aliases on v68.** The [file runtime](RUNTIME.md#file-descriptor-io) lets main borrow a buffer across a read or write. The linked call graph keeps those operations out of workers. A [count proof](readprogress.go) lets reader and writer methods pass a validated count through io.Copy. The scheduler test withholds input until a worker prints a readiness message. The cancellation test checks the release of 65 messages after a failed read.

[Sentinels](sentinel.go) keep the original package path and declaration name through local and imported copies. The [io/fs subset](../../../../io/fs/ownership.go) reuses the system error declarations. The [comparison tests](filesystem_test.go) check the direction of errors.Is and distinguish it from equality. The compiler can also substitute verified integer operations from [lifted closures](closureinline.go) and comparisons in [callback loops](predicate.go).

The initial runs exposed an outdated rejection test for a scalar type with a String method. The [revised cases](method_test.go) check the method's output and reject a sibling that exposes a receiver address. Both profiles reran the complete rejection group and the new positive test. Across those runs each compiler profile passed 8,652 tests and subtests without skips. All 187 checked benchmarks ran at four GOAMD64 levels. The 748 ordinary builds matched Go 1.27.5. The [library comparison](testdata/compat/linux-amd64-v68-results.json) accepted 141 of 142 programs. The dependency graph of uuid.MustParse remains unsupported.

**Borrowing and transferring records on v67.** A [record constructor](recordfields.go) can initialize scalar fields from parameters alongside a fixed slice allocation in another package. Preserve the original typed body for downstream checks. Evaluate argument effects once, even if a parameter is unused or copied to several fields. [Tests](recordfields_test.go) exercise forwarders, changed archive fingerprints and initialization order. [Release traces](packetreceive_linux_amd64_test.go) include panic while preparing an argument.

A [producer](packet.go) can lend the inline array before sending a record. The [forward analysis](joinloan.go) and [backward audit](joinloanaudit.go) check the loan across branches and loop iterations. A [worker](packetreceive.go) can receive a record directly, in a range or in a select. The compiler introduces the slice header only on a successful receive. The worker can grow the slice and release that storage separately. A [fuzzer](packet_test.go) checked both loan analyses against a graph reachability model on 500,000 inputs.

The [allocation ledger](ledger_linux_amd64_test.go) measured 16,384 messages with 4,096-byte arrays in a buffered pipeline and 32,768 messages offered on two channels in a select. The tests require one acquisition and release per message and bound simultaneous live records by the number of senders, receivers and queue slots.

[Loop alignment](../ssagen/ownership.go) targets rotated two-block loops without calls, leaving profiled loops to the existing policy. The [benchmark harness](testdata/bench/measure.py) records compiler and linker fingerprints and compares paired execution times.

Both compiler profiles passed 8,573 tests and subtests without skips. The 184 checked programs passed at all four GOAMD64 levels. The 736 ordinary executables matched Go 1.27.5 byte for byte. The [dependency run](testdata/compat/linux-amd64-v67-results.json) accepted 133 of 134 programs. The dependencies of `uuid.MustParse` remain unsupported.

**Callbacks, filters and mutable views on v66.** A [returned closure](closureresult.go) can retain a loan of caller storage for the duration of its use. The compiler checks the [order of reads and writes](closureorder.go) and keeps captured string data alive until the last use. A [callback](callback.go) passed synchronously can travel through a chain of forwarding functions. Its environment becomes a set of ordinary parameters. A private generic copy retains its dictionary. The original shape and other callers keep their own calling conventions.

[Searches](callbackindex.go) establish bounds across a call into a predicate by checking all invocations, the loop and the final probe. [Filters](filter.go) check the read and write cursors, the returned prefix and the discarded tail. A [dynamic view](viewresult.go) may modify its source with exclusive access during the call. The [archive](summary.go) preserves that effect across forwarding packages. [Tests](filter_test.go) compare every binary input of length twelve, including comparison counts and zeroed tails. [Release traces](fixedslice_linux_amd64_test.go) check an empty result and a one-element result from separate 65,537-byte allocations.

The [allocation ledger](ledger_linux_amd64_test.go) checked two-worker closures, binary searches, reverse Unicode scans and in-place filtering. [Fuzzing](filter_internal_test.go) varied cursor assignments and projections. Other targets covered caller sets, search indices, closure ordering, loop induction, summary encoding, multiple results and [reverse decoding](../../../../internal/byteview/lastrune_test.go).

Each compiler profile covered 8,475 passing tests and subtests without skips. After a workspace restart, both profiles resumed from the start of the interrupted worker heap group. The completed groups were matched to the full test list. The initial runs exposed stale diagnostics for two range-function cases and a closure borrowing a temporary, plus outdated archive tags in two test fixtures. All four affected test groups passed on rerun in both profiles after those expectations were updated, including four new cases for invalid mutable view results and missing sources. The 182 checked programs passed at all four GOAMD64 levels. The 728 ordinary executables matched Go 1.27.5 byte for byte. The [dependency run](testdata/compat/linux-amd64-v66-results.json) accepted 133 of 134 programs. The dependencies of `uuid.MustParse` remain unsupported.

**Borrowed records, static interface calls and stack clearing on v65.** [Constructors](textrecord.go) can build a private cursor over borrowed input, including through a package boundary. [String views](snapshot.go) keep their backing allocations live. A [slice field](bufferloan.go) holds a loan checked forward from its binding and backward from each use. [Tests](bufferloan_test.go) exercise conflicting accesses across branches, repeated iterations and a final handoff back to the owner.

A [direct reset](recordreset.go) starts a new borrow after evaluating the replacement input. [Alias tests](recordreset_test.go) exercise replacement through either binding, saved reader interfaces and attempts to modify an input with a live borrower. [Lifetime traces](snapshot_linux_amd64_test.go) check release under a newer allocation, reuse of a previous buffer and the final use of both buffers in a loop. A [release trace](sized_linux_amd64_test.go) follows two 65,537-byte buffers, one through a normal exit and the other through panic recovery. A [separate audit](frameview_test.go) rejects a read after release on a single branch or a loop backedge. The lifetime model and compiler agreed on 500,000 inputs.

A stateless interface such as [io.Discard](../../../../io/ownership.go) resolves to a concrete checked method across packages. The compiler distinguishes a count bound for all inputs from one that requires a nonempty input. A [trailing error](errorresult.go) can follow multiple pointer-free results. [Fuzzing](errorflow_internal_test.go) exercised changes to result positions, types and declarations before and after the error representation changed.

The [linker](../../../link/internal/ld/ownership.go) rounds the reachable prefix measured from the stack top to whole cache lines. Reservation and protection still use whole pages. [Stack tests](bootstrap_linux_amd64_test.go) protect whole unreachable pages and verify unchanged bytes across repeated reuse. The [allocation ledger](ledger_linux_amd64_test.go) checked the string reader, byte reader and discard workloads in both profiles.

Both compiler profiles passed 8,223 tests and subtests without skips. The 178 checked programs passed at all four GOAMD64 levels. The 712 ordinary executables matched Go 1.27.5 byte for byte. The [dependency run](testdata/compat/linux-amd64-v65-results.json) accepted 112 of 113 programs. The dependencies of `uuid.MustParse` remain unsupported.

**Parallel moves, conditional recovery and worker reads on v64.** The [record checker](recordassign.go) resolves paths before writing, checks parent links for cycles and retires displaced owners after all stores. An [independent model](recordvalue_internal_test.go) checks reachability from live and retired roots. The [allocation ledger](ledger_linux_amd64_test.go) recorded zero heap acquisitions for 262,144 record shifts and 524,288 calls through conditional handlers in each profile. [Native traces](unwind_linux_amd64_test.go) also exercise the paths that retire heap storage during recovery.

The [worker checks](finitestream.go) distinguish progress toward a bounded request from eventual end of stream. Private [package values](published.go) can be read after the final initializer. The linker [distinguishes interior switch targets from reentry into main](published_test.go). A two-worker workload filled 16 MiB with no logical heap acquisitions. Fuzzing exercised record permutations, subtree moves, published values, failure forwarding, result guards and read metadata with 500,000 executions each.

Both compiler profiles passed 7,959 tests and subtests without skips. All 175 workloads ran at each GOAMD64 level. The 700 ordinary binaries matched Go 1.27.5 byte for byte. The [dependency comparison](testdata/compat/linux-amd64-v64-results.json) accepted 102 of 103 programs. The dependencies of `uuid.MustParse` remain unsupported.

**Conditional borrows, worker stacks and reusable buffers on v63.** The [flow graph](flow.go) follows short-circuit operators and ordered switch comparisons. A temporary loan can now end before a later operand. The checker retains the loan if the body or a loop uses it again.

The [linker](../../../link/internal/ld/ownership.go) bounds the pages that must be cleared when reusing a fixed worker stack. A [runtime test](bootstrap_linux_amd64_test.go) protected the unused pages across 512 launches at each of three depths in both profiles. Separate byte checks covered the clearing boundaries.

The [buffer check](bufferparam.go) verifies nonempty arguments through forwarding chains. [Worker progress](finitestream.go) requires evidence for both the reader and the loop that consumes its error. The [allocation ledger](ledger_linux_amd64_test.go) reported zero logical heap acquisitions across 12,288 blocks copied by two workers in each profile. The [worker tests](finitestream_test.go) rejected ten readers and five loops without sufficient evidence of termination. Fuzzing covered conditional paths, switch dispatch, buffer arguments and read-count metadata with 500,000 executions each.

Both compiler profiles passed 7,793 tests and subtests without skips. All 172 workloads ran at each GOAMD64 level. The 688 ordinary binaries matched Go 1.27.5 byte for byte. The [dependency comparison](testdata/compat/linux-amd64-v63-results.json) accepted 98 of 99 programs. The dependencies of `uuid.MustParse` remain unsupported.

**Optional methods and queue histories on v62.** The [interface checker](interfaceguard.go) resolves leading optional-method guards in order. [Method bodies](../noder/ownershiptemplate.go) can borrow an interface argument through a local specialization. A [cross-package test](copyio_test.go) passes both endpoints of a copy through three helper packages, then follows the source’s WriteTo call to the destination’s WriteString method. The compiler rechecks each selected method against its original declaration.

A [copy matrix](copyio_test.go) compares 48 reader and writer combinations with ordinary Go, including partial writes, invalid counts, EOF with data and error precedence. The [allocation ledger](ledger_linux_amd64_test.go) checked all 16 MiB of the streaming workload with zero logical heap acquisitions in each profile. The writer workload released 32,768 independent copies with one 64-byte buffer live at peak. The [directory fuzzers](methodsummary_test.go) each ran 500,000 inputs for read-count effects and optional method declarations.

The [scheduler model](../../../../runtime/ownership_schedule_linux_amd64_test.go) checked 109,752 prefixes with and without race instrumentation. The model limits arrivals to four. Its successful runs do not establish progress under arbitrary concurrent schedules.

Both compiler profiles passed 7,709 tests and subtests without skips. All 171 workloads ran at each GOAMD64 level. The 684 ordinary binaries matched Go 1.27.5 byte for byte. The [dependency comparison](testdata/compat/linux-amd64-v62-results.json) accepted 95 of 96 programs. The dependencies of `uuid.MustParse` remain unsupported.

**Borrowed results, entry updates and guarded recovery on v61.** The [field parser](testdata/bench/fields/main.go) splits 65,536 records with no logical heap allocations. The [ledger](ledger_linux_amd64_test.go) checks a separate 131,073-byte owned buffer across 64 alternating misses and hits in each profile. Exactly one allocation was live at peak. The [split tests](viewtuple_test.go) compare nil, capacity and write visibility. They cover ordinary and generic forwarding, intermediate subslices, overlap and growth. The [post-escape checks](dynamicview_internal_test.go) reject reordered, duplicated, escaping and misdeclared result temporaries.

The [clone tests](ledger_linux_amd64_test.go) check two independent strings per iteration and 2,048 releases. For sizes between 16,384 and 20,476 bytes, cloning into a complete slice allocation let the result take over pooled storage. Tracing the optimized [repetition workload](testdata/bench/repeattext/main.go) before and after the change showed 1,024 mapping and release pairs fall to zero.

The [entry workload](testdata/bench/entryupdate/main.go) replaced and deleted records in a table with 256 keys. The ledger checked the order of 65,536 payload releases in each profile, with 259 objects and 28,696 tracked bytes at peak. The [backward analysis](flow.go) tracks the last projection separately on each branch. The [forward check](entryaudit.go) starts from invalidating accesses and stops at a fresh binding. The [graph fuzzer](flow_test.go) compares this check with transitive closure.

The [partial assignment matrix](store_test.go) compares the scalar contents visible to deferred recovery with ordinary Go across 348 input combinations. The [condition fuzzer](storeload_test.go) checks inferred presence against all sixteen possible occupancy patterns for four slots. That fuzzer, the graph fuzzer and the [slice summary fuzzer](dynamicview_internal_test.go) each ran 500,000 inputs.

Both compiler profiles passed 7,634 tests and subtests without skips. All 169 workloads ran at each GOAMD64 level. The 676 ordinary binaries matched Go 1.27.5 byte for byte. The [dependency comparison](testdata/compat/linux-amd64-v61-results.json) accepted 90 of 91 programs. The dependencies of `uuid.MustParse` remain unsupported.

**Indexed stores, worker progress and owned copies on v60.** The [assignment matrix](store_test.go) compares 348 combinations of signed and unsigned indices with ordinary Go. The [allocation ledger](ledger_linux_amd64_test.go) verifies 393,216 generations per build across 65,536 attempts in the [partial assignment workload](testdata/bench/partial/main.go). Six payloads totaling 48 bytes were live at peak. Each attempt released its own generations, including values staged for a store that never ran. The [native traces](store_linux_amd64_test.go) also cover a panic while evaluating a later operand.

The [scheduler workload](testdata/bench/helperbatch/main.go) completed 64 times at each of one, two and four CPUs in a local stress run. It exercised 18,432 jobs. [Thread notification tests](parallel_linux_amd64_test.go) delay kernel entry to exercise publication between marking a wait and sleeping. [Cancellation tests](pipeline_linux_amd64_test.go) check payload reclamation before each of two receives in one expression. The [counter fuzzer](counter_test.go) compared the progress check with direct execution on eight-bit counters for 500,000 inputs.

[Clone and repeat tests](copytext_test.go) check nil, empty, malformed UTF-8 and length overflow. The clone ledger matched 1,024 independent byte allocations and 1,024 string allocations per build. [Guard mutations](product_test.go) cover changed comparisons, arguments, reassignment and malformed encodings. The [summary fuzzer](summary_test.go) ran 500,000 inputs.

In each full compiler run the only failure was [TestImportedResultRecord](importrelay_test.go). Its independent archive fixture still used tag 21 for the first returned parameter. The new length product occupies 21, moving that parameter to 22. The updated fixture also checks rejection of a truncated product record. All 13 cases including the parent passed on rerun in both profiles. Across the full runs and targeted reruns, each profile passed 7,529 distinct tests and subtests without skips. All 167 workloads ran at each GOAMD64 level. The 668 ordinary binaries matched Go 1.27.5 byte for byte. The [dependency comparison](testdata/compat/linux-amd64-v60-results.json) accepted 85 of 86 programs. The dependencies of `uuid.MustParse` remain unsupported.

**Control flow, initialized lists and small records on v59.** The [branch tests](branch_internal_test.go) enumerate destinations through six levels of nesting. A native [release trace](fixedslice_linux_amd64_test.go) checks the order of nine payloads across nested switches, loops and labeled exits. The [flow tests](flow_test.go) exercise direct case dispatch, fallthrough and last uses.

The [package tests](init_test.go) exercise imported values, snapshots before worker launch, indirect state access and attempted aliases. The [string tests](string_test.go) cover header replacement as well as safe reads during initialization and on workers. A lock in one importer cannot certify exclusive access from other packages.

The [list tests](chain_test.go) compare 216 orderings of a global read, a call and a nested link against ordinary Go. The [shared evaluation logic](initializednew.go) keeps a group of plain reads in one parallel assignment. The [ledger](ledger_linux_amd64_test.go) recorded all 65,536 payloads retiring in order, with at most nine objects live. It also checked four different interruptions of a partially initialized list.

During qualification, the list transform claimed two fixed subtrees and a generic record replacement that had previously compiled. [List recognition](chain.go) now requires a nil test on the head or traversal cursor before taking over a recursive literal. The [subtree tests](aggregate_linux_amd64_test.go) check reverse release order on return and unwind. Two earlier rejections of scalar initializers became valid under the package rules. The [updated tests](method_test.go) check initialization count, forbidden aliases and worker access. The [append tests](slice_test.go) now compare labeled exits in main and in a worker, and reject a backward goto.

[Packed keys](mapwordkey_test.go) and [values](aggregateword_test.go) use typed projections at their Go layout offsets. [Channel tests](channelword_test.go) cover losing sends, close, cancellation, imported fields and mixed pointer and value selections. A differential test compares 91 integer layouts as keys, values and messages under ordinary and checked compilation. [Map failure traces](pointermap_linux_amd64_test.go) check that an unsuccessful replacement retains the old owner.

A [named slice or string receiver](namedreceiver_test.go) borrows its data, including through direct and forwarded interface calls. [Call validation](interfaceparam.go) checks the enclosing statement because an unnormalized defer can still lack the delayed-call flag. The [method directory](methodsummary.go) distinguishes observing capacity from mutating an element. [Directory tests](methodsummary_test.go) check all four flag combinations and reject malformed records before publishing any facts. A [native snapshot trace](snapshot_linux_amd64_test.go) follows 8,193 bytes across a mutation, a substring and an imported method call.

The [packet reader](testdata/bench/meters/leaf/packet.go) passes a local byte view to checked methods and updates a borrowed map. The [producer](testdata/bench/meters/main.go) selects between a buffered send and a stop signal. The [ledger](ledger_linux_amd64_test.go) measured peaks of two live allocations and 86,016 bytes across 1,024 keys, and two allocations and 344,064 bytes across 4,096 keys in the [replacement workload](testdata/bench/recordmap/main.go). These are logical allocations. The [channel workload](testdata/bench/recordchan/main.go) exchanged 65,536 records without a logical heap allocation.

Seventeen fuzz targets covering [control flow](flow_test.go), [operand order](operand_internal_test.go), [field retirement](recordretire_internal_test.go), [slice access](pointersliceaudit_test.go), [map effects](mapborrow_internal_test.go), [channel joins](channeljoin_internal_test.go), [view lifetimes](frameview_test.go) and [slice method summaries](methodsummary_test.go) each ran at least 250,000 inputs. Both compiler profiles passed 7,338 tests and subtests without skips. All 164 workloads ran at each GOAMD64 level. A [harness test](testdata/bench/test_measure.py) checks that every fixture has one positive operation count, including the two frame benchmarks that previously ran only through the [dedicated script](testdata/bench/measure_fixed_slices.py) for timing. The 656 ordinary binaries matched Go 1.27.5 byte for byte. The [dependency comparison](testdata/compat/linux-amd64-v59-results.json) accepted 80 of 81 programs, including a nested generic list using `constraints.Integer`. The dependencies of `uuid.MustParse` remain unsupported.

**Fresh sends, reader pairs and worker launches on v57.** The [allocation ledger](ledger_linux_amd64_test.go) recorded all 8,192 allocations and releases in 4,096 [selects](testdata/bench/freshselect/main.go). At most three objects and 24 bytes were live in either compiler profile. A panic in the third initializer left exactly two payloads to release in reverse order. The [mapping traces](pointerselect_linux_amd64_test.go) cover cancellation before and after matching, including a scalar winner.

The [reader](../noder/ownershiptemplate.go) reuses a checked body for each ordered tuple of one or two concrete receiver types. Like [rustc's collection of monomorphized items](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_monomorphize/src/collector.rs), the compiler records each instance before following references. The [reader workload](testdata/bench/readerpair/main.go) checked 65,536 pairs with no heap allocations in either profile. [Return proofs](readcount.go) connect the count to the original buffer, even through wrappers. The [branch](extent_test.go), [forwarding](interfaceparam_internal_test.go) and [template](interfacetemplate_internal_test.go) fuzzers each ran 250,000 inputs.

The compiler can remove the forwarding frame when a parent consists solely of [leaf launches](child.go). Each of 129 parents in the [sibling benchmark](testdata/bench/siblings/main.go) launches three children. On Linux/amd64 this reduced the number of mprotect calls from 517 to 388. A [separate count](child_internal_test.go) checked the compiler's decisions on 250,000 generated inputs. The [worker audit](workeraudit.go) rejects changes in launch order and dispatch target.

Both compiler profiles passed 7,019 tests and subtests without skips. All 159 workloads ran at each GOAMD64 level. The 636 ordinary binaries matched Go 1.27.5 byte for byte. The [dependency comparison](testdata/compat/linux-amd64-v57-results.json) accepted 72 of 73 programs. The dependencies of `uuid.MustParse` remain unsupported.

The [Linux CI run for v56](https://github.com/yaseralnajjar/go/actions/runs/49519397245) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [f6317086](https://github.com/yaseralnajjar/go/commit/f63170863039ffc728d85efd01eb97d940256a41). Later revisions require their own runs.

**Large frames, deferred recovery and integer encoders on v56.** The [stack contract](../../../../internal/abi/ownershipabi/ownershipabi.go) admits a measured call chain of up to 8 MiB. The [runtime](../../../../runtime/ownership_linux_amd64.go) computes the guard from the read-only startup and recursive budgets. Smaller recursive stacks keep their 1 MiB minimum guard. The [linker](../../../link/internal/ld/ownership.go) restricts calls to the guard calculation and checks it remains a leaf.

The [native tests](recursion_linux_amd64_test.go) checked a non-power-of-two frame under normal growth and failed reservations. The [new workload](testdata/bench/wideframe/main.go) keeps interior pointers into four 2 MiB frames live during growth. The [guard and growth fuzzers](../../../../runtime/ownership_stack_linux_amd64_test.go) each ran 250,000 inputs.

The [writer lowering](appendwriter.go) checks bulk copies from a bounded local slice or literal. The [combined contract](summary.go) preserves the required scratch width and integer interval across package boundaries. The [prefix](index_test.go) and [package-summary](summary_test.go) fuzzers each ran 250,000 inputs. Tests compare all [integer bases](strconv_test.go) with the ordinary library and cover the [binary encodings](byteorder_test.go) on each side of powers of two. The [ledger](ledger_linux_amd64_test.go) observed 3,545 buffer generations released in order for 65,536 formatted rows. At most two buffers were live, totaling at most 12,288 bytes.

The [recovery tests](recovery_test.go) distinguish registration-time arguments from exit-time captures. Discarding the result of recover still consumes a panic. [Native traces](unwind_linux_amd64_test.go) checked cleanup during normal return, a body panic, a deferred panic and both together. The [partial store test](store_test.go) checks a saved index, an updated pointer and the original array element after the next assignment fails.

Both compiler profiles passed 6,935 tests and subtests without skips. All 157 workloads ran at each GOAMD64 level. The 628 ordinary binaries matched Go 1.27.5 byte for byte. The [dependency comparison](testdata/compat/linux-amd64-v56-results.json) accepted 71 of 72 programs. The dependencies of `uuid.MustParse` remain unsupported.

The [Linux CI run for v55](https://github.com/yaseralnajjar/go/actions/runs/49510287425) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [58216f2b](https://github.com/yaseralnajjar/go/commit/58216f2b628b44d837bec1e24912062e28ce3dfd). Later revisions require their own runs.

**Index intervals and temporary lifetimes on v55.** The [indexed borrow tests](reborrow_test.go) distinguish overlapping projections from disjoint element sets. This extends the conservative approach in [rustc’s conflict analysis](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_borrowck/src/places_conflict.rs). The [interval fuzzer](index_test.go) checks all byte values and signed byte values for each generated mask, offset and shift. It ran 250,000 inputs. The table index and element lifetime fuzzers each ran another 250,000. The [allocation ledger](ledger_linux_amd64_test.go) checked the displaced payload for each of 65,536 indexed replacements. Peak usage was nine tracked objects and 72 bytes.

[Temporary arrays](listtemp_test.go) have scoped releases on loop exits. The [nested parser](testdata/bench/wordrange/main.go) released 98,304 arrays with a peak of two arrays and 96 bytes, including early returns. Tests cover forwarded results, discarded arrays, short-circuit evaluation and borrowed words that must not escape the loop.

[Driver tests](../../../go/testdata/script/ownership.txt) check full builds of requested libraries and selection of their dependencies. The same build cache must reject a subsequent client using an unsupported dependency declaration.

**Checked output.** The [checker](string.go) accepts integers, booleans and strings and the [release verifier](release.go) checks every source operand. The compiler preserves Go's argument ordering before taking the [output lock](../../../../runtime/ownership_mutex_linux_amd64.go). The [Rust implementation](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/library/std/src/io/stdio.rs#L1053-L1055) similarly serializes a complete formatted write. The checked Go writers never invoke user code while locked.

The [output ledger](ledger_linux_amd64_test.go) checked 256 writes with no tracked heap allocations. [Parallel runs](parallel_linux_amd64_test.go) checked 512 lines per run across eight workers. [Delayed system calls](mutex_linux_amd64_test.go) forced three competing workers to sleep. Three successful wakes on the same lock were required. Deferred calls save evaluated scalars, including results of reads through an owner that may later be replaced. A saved string must outlive the registration scope. [Rejection tests](check_test.go) include substring and relay results from temporary storage.

**Sibling launches.** An [acyclic launch graph](child.go) admits repeated edges and several targets. The compiler counts a shared subtree once for each invocation but emits its dispatch arm once per original capture. A [separate check](workeraudit.go) validates the branch conditions, cancellation exits, target tags and launch bounds. A [leaf-first count](child_internal_test.go) agreed with the compiler over 250,000 fuzz inputs.

In the [barrier workload](testdata/bench/siblings/main.go), 129 parents each launch three children. The [ledger](ledger_linux_amd64_test.go) counted 387 distinct payloads and four worker directory blocks, peaking at 1,861,656 tracked bytes. Cancellation with blocked senders, receivers and buffered messages retired every payload exactly once in both optimized and unoptimized builds. The [limit test](child_test.go) uses early returns to exercise launch counts through the representable maximum without allocating those workers.

**Recovery.** A [private handler](recovery.go) can compare a named recover result to nil and observe a normal return, including after an earlier recovery in execution order. A [separate check](unwinddefer.go) verifies the use of the pending bit. The [guard fuzzer](unwinddefer_test.go) exercised 250,000 combinations of binding changes, normal branches and short-circuit operators.

The [status workload](testdata/bench/status/main.go) returned normally or panicked in the body, a deferred helper or both. The [ledger](ledger_linux_amd64_test.go) checked all 131,072 releases in order, with two live objects and 16 tracked bytes at peak. [Mapping traces](unwind_linux_amd64_test.go) confirmed that a handler still had its borrowed page after the inner helper released its own. Payload inspection remains unsupported.

**Private tables.** The [checker](frozen.go) follows static aliases and restricts all calls on table data to verified readers. [Tests](frozen_test.go) exercise immutable slices and records in executables and directly built libraries. They compare worker reads and changes to copied rows with ordinary Go and reject edits through pointers, aliases, views, callees and package initialization. The [range fuzzer](index_test.go) compared offset proofs with enumerated keys on 250,000 inputs and checked that those facts expired on loop exit.

Both compiler profiles passed 6,868 tests and subtests without skips, including reruns of the [dispatch boundary test](switch_linux_amd64_test.go) after updating its expected call chain. The output lock can now be deeper than the array helper. The test checks the exact byte count and main frame. [Writer tests](appendwriter_test.go) also passed on rerun with separate cases for a stable original stack view and an expired view of replaceable storage. The [record factory tests](recordfactory_test.go) passed after separating a local constant index from a changed index and a loop that exceeds the field length. All 155 workloads ran at each GOAMD64 level. The 620 ordinary binaries matched Go 1.27.5 byte for byte. The [dependency comparison](testdata/compat/linux-amd64-v55-results.json) accepted 67 of 68 programs. The dependencies of `uuid.MustParse` remain unsupported.

**Borrowed text and owned arrays on v54.** [Private growth](listgrow.go) keeps borrowed string bytes live across appends and rejects stored views, escaping elements and growth during iteration. [List results](listresult.go) transfer the complete array while borrowing one input. The [post-escape verifier](listresultaudit.go) checks release order and the surviving return value across branches and loops. [Capacity tests](slice_test.go) distinguish source reads from the compiler’s bookkeeping for a dynamic byte allocation. Two fuzz targets ran 250,000 cases each for the array obligations and exported summaries. [Native traces](slice_linux_test.go) paired every mapping and release during growth and forced resize failures.

[Split and Fields](listresult_test.go) cover exact capacities, limited prefixes, malformed UTF-8, empty inputs and Unicode spaces. The [allocation ledger](ledger_linux_amd64_test.go) observed 131,072 acquisitions over 32,768 rows, with four live objects and 112 bytes at peak. The 64-worker barrier held 128 input and array allocations simultaneously before any join. These workloads do not establish unrestricted shared ownership.

The [nested launch workload](testdata/bench/childworkers/main.go) reduced unmapping calls from 262 to 16 in a local trace with two retirement ranges. The 257-worker barrier used 11 before and after the change. These counts include the main stack and directory mappings. The number of guard operations was unchanged.

The [worker chain](testdata/bench/workerchain/main.go) launched 257 leaves directly in optimized builds. Disabling inlining retained all 1,028 launches. Traces counted 258 and 1,029 stack guards including main and 10 and 27 unmapping calls respectively. [Argument evaluation](child_test.go) and cancellation tests exercised both paths. The forwarding graph and the stack release fuzzer each ran 250,000 cases.

Both compiler profiles passed 6,656 tests and subtests without skips, including focused reruns after updating the independent [relay](importrelay_test.go) and [mixed archive](mixed_test.go) fixtures for the new string capacity tag. Both reject that tag on pointer results. The [scheduler mutation tests](runqueue_linux_amd64_test.go) also passed on rerun after marking the parent worker noinline to keep the nested spawn reachable and updating the stack release injection site. All 149 workloads ran at each GOAMD64 level. The 596 ordinary binaries matched Go 1.27.5 byte for byte. The [dependency comparison](testdata/compat/linux-amd64-v54-results.json) accepted 64 of 65 programs. The dependencies of `uuid.MustParse` remain unsupported.

**Value moves, pointer slices and worker arguments on v53.** [Record places](aggregate.go) distinguish moved paths from unmaterialized fields. The [rustc move-path tree](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_dataflow/src/move_paths/mod.rs) likewise tracks sibling projections separately. A rotation changes only the ownership paths. [Native tests](aggregate_linux_amd64_test.go) check release order on displacement, partial initialization and panic.

A [pointer batch](pointerbatch.go) keeps evaluated results in local ownership until the append commits. [Slice checks](pointersliceaudit.go) verify the initialized length, invalidation of loans and clearing of source slots. The [ledger](ledger_linux_amd64_test.go) recorded 147,456 allocations and releases in the combined rotation and growth workload, with 128 peak live bytes in nine objects. A [128-worker barrier](testdata/bench/swapgate/main.go) held 256 objects and one worker directory block, peaking at 125,952 tracked bytes. These numbers exclude stacks and executable memory.

[Launches](handoff.go) support interleaved channel and value arguments. The [verifier](workeraudit.go) checks capture offsets and handle order. [Stack traces](workergrowth_linux_amd64_test.go) counted two reservations for 64 workers and three for 128 workers, including main. They cover one or two injected allocation failures and retry with exactly one full group remaining.

Five fuzzers ran 250,000 inputs each for record permutations, initialized lengths, element aliases, masked locals and table indices. Both compiler profiles passed 6,582 tests and subtests without skips, including focused reruns of the pipeline and worker tests after a stale rejection was replaced with a positive mixed-argument case and an aliased-channel rejection. All 146 workloads ran at each GOAMD64 level. The 584 ordinary binaries matched Go 1.27.5 byte for byte. The [dependency comparison](testdata/compat/linux-amd64-v53-results.json) accepted 61 of 62 programs. The dependencies of `uuid.MustParse` remain unsupported.

The [Linux CI run for v52](https://github.com/yaseralnajjar/go/actions/runs/49485732096) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [d1813e2f](https://github.com/yaseralnajjar/go/commit/d1813e2f9e01de59187ef4a95dfbcecf670644d9). Later revisions require their own runs.

**Worker chains, record transfers and string joins on v52.** [Worker planning](child.go) assigns disjoint dispatch ranges to descendants of a launch. The verifier checks the maximum depth and each arm. [Tests](child_test.go) include shared descendants and cyclic graphs. A [single-use launcher](launcher.go) shares main's frame and its deadlock exit. Native traces checked cancellation, unavailable helper threads and deadlock with 64 live worker payloads.

[Private record constructors](recordfields.go) can initialize scalar fields alongside fixed backing storage. The [allocation ledger](ledger_linux_amd64_test.go) accounted for 16,384 channel records and 16,384 grown arrays with 1,112 peak live bytes in the tracked allocations. [String joins](../../../../strings/ownership.go) reserve space using the sum of input and separator lengths, following the [Rust slice join implementation](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/library/alloc/src/str.rs). The large join workload went from 28,672 allocations to 4,096, and from 5,134 peak live bytes to 2,062.

[Selected loans](joinloanaudit.go) support changing the source before the first use. [Deferred loop calls](rangedefer.go) accept an upper bound proved by an earlier return. The count, loan and descendant fuzzers ran 250,000 cases each. Both compiler profiles passed 6,414 tests and subtests without skips. All 144 workloads ran at each GOAMD64 level. The 576 ordinary binaries matched Go 1.27.5 byte for byte. The [dependency comparison](testdata/compat/linux-amd64-v52-results.json) accepted 58 of 59 programs. The dependencies of `uuid.MustParse` remain unsupported.

The [Linux CI run for v51](https://github.com/yaseralnajjar/go/actions/runs/49478742980) passed bootstrap, ordinary binary comparisons, benchmarks and the runtime and toolchain job on [0f2778ee](https://github.com/yaseralnajjar/go/commit/0f2778ee942ad9d4cdd72791c49442ced291d73a). Later revisions require their own runs.

**Selected borrows, deferred calls and nested workers on v51.** [Slice loans](joinloan.go) distinguish definite initialization from the set of possible owners. This distinction also drives [rustc's initialization dataflow](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_dataflow/src/impls/initialized.rs). A [backward check](joinloanaudit.go) independently recovers possible sources. [Release traces](joinloan_linux_amd64_test.go) cover both outcomes of normal and panicking calls. [Length guards](extent.go) prove fixed-rate output bounds for imported calls. [Read-only string lists](stringlist.go) keep snapshots alive through copies and reslices. A [temporary comparison](operand.go) releases its inputs after computing the result, even in a parallel assignment.

[Deferred loop calls](rangedefer.go) use registration masks for up to 64 iterations within the frame budget. A [nested worker](child.go) can forward its argument record to one leaf. The verifier checks each dispatch arm and the linker checks the scheduler transition. [Tests](child_linux_amd64_test.go) include cancellation with a live allocation and thread creation failure. Seven invalid runtime variants failed to link.

Four fuzzers exercised 250,000 cases each for joined loans, length comparisons, operand order and index conditions. Both compiler profiles passed 6,338 tests and subtests without skips. All 141 workloads ran at each GOAMD64 level. The 564 ordinary binaries matched Go 1.27.5 byte for byte. The [dependency comparison](testdata/compat/linux-amd64-v51-results.json) accepted 55 of 56 programs. The dependencies of `uuid.MustParse` remain unsupported.

**Dynamic views, fixed-rate writers and worker stacks on v50.** [Immutable indices](indexname.go) identify constant slots inside nested arrays. [Split borrows](slicepartition.go) keep the header and endpoint identities and use inequalities that hold at the call. Like [Rust's checked split](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/library/core/src/slice/mod.rs), a split requires bounded endpoints. Go's first view also needs a restricted capacity. [Tests](slicepartition_internal_test.go) enumerated 64 combinations of comparisons for two cuts, including equal, negative and past-end values.

[Writer summaries](stride.go) carry the required destination stride through package archives. Calls use the source length and destination length, including a separate check in the callee. The [checked hex encoder](../../../../encoding/hex/ownership.go) uses this proof. Capping the capacity hint and transferring the output directly to a string reduced allocations from 28,672 to 4,096 and peak live bytes from 3,456 to 2,048 in the [ledger](ledger_linux_amd64_test.go).

[Grouped reservations](../../../../runtime/ownership_stackrun_linux_amd64.go) preserve separate guards and coalesce retirement only after each worker has detached. [Traces](workergrowth_linux_amd64_test.go) verified all 258 stacks and 260 additional mappings under cancellation and deadlock. A 65-worker launch took three stack reservations including main, or 66 when the grouped request was denied. The linker rejected missing shutdown, missing retirement and duplicate release paths.

The index, partition, stride, summary and stack range fuzzers ran 250,000 cases each. Both compiler profiles passed 6,242 tests and subtests without skips. All 137 workloads ran at each GOAMD64 level. The 548 ordinary binaries matched Go 1.27.5 byte for byte. The [dependency comparison](testdata/compat/linux-amd64-v50-results.json) accepted 52 of 53 programs. The dependencies of `uuid.MustParse` remain unsupported.

**Linked owners and record decoders on v49.** A [private chain](chain.go) can own a separate pointer in each node. An adjacent save and advance can transfer the payload while all other links stay private. The design follows the separation of a [removed node from the remaining Rust list](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/library/alloc/src/collections/linked_list.rs) and reuses Go's [slice transfer check](pointertake.go). [Generic tests](chainowner_test.go) include an imported function moving payloads between chains and pointer slices. [Native traces](pointerslice_linux_amd64_test.go) verify cleanup during panic and worker cancellation. The [loop fuzzer](induction_internal_test.go) exercised 250,000 inputs with assignments to the header, competing indices and nested blocks.

[Composite literals](initializednew.go) can initialize a fresh owner in a declaration, simultaneous assignment or return. A [decoder](prefixcontract.go) can carry an input length contract and return a fresh record. Its [archive tests](prefixcontract_test.go) cover malformed lengths, inconsistent results and missing input bytes. The [summary fuzzer](summary_test.go) exercised another 250,000 inputs.

The [amd64 compiler](../amd64/ownership.go) checks the stack pointer against a limit derived from the maximum next activation measured at link time. The [linker tests](../../../link/internal/ld/ownership_test.go) reject changes to the compare, jump, displacement or padding. The [placement tests](descent_linux_amd64_test.go) count every slow call under a forced limit, verify no calls on the same shallow inputs with the normal limit, then repeat a deep descent with the stack already extended. The [growth tests](recursion_linux_amd64_test.go) check interior pointers, worker stacks, reservation failure and cancellation.

The [ledger](ledger_linux_amd64_test.go) confirmed 65,536 chain payload releases in order and six backing allocations across 256 batches, with at most 257 simultaneous objects and 8,440 live bytes. The decoder released 131,072 eight-byte records with a peak of one live record.

**Producer and consumer joins on v49.** The [join check](channeljoin.go) verifies that a top-level drain receives every completion before main can close a shared channel. It checks the lowered call, private argument, buffer capacity, trip count and receive. The compiler infers when a worker uses a captured bidirectional handle only for receiving. Separate groups can finish in either order. The [pipeline](testdata/compat/joined.go) starts four consumers, joins 256 producers, closes the input, joins the consumers and closes their results.

The [test suite](joinedclose_test.go) includes 20 rejections, overlapping groups, repeated group use and launch counts from zero to 129. [IR mutations and fuzzing](channeljoin_internal_test.go) checked altered worker parameters, hidden aliases, extra receives and 250,000 variations of the launch, allocation and drain counts. The [trace](joinedclose_linux_amd64_test.go) checks delivery after return, recovery or `runtime.Goexit` and scheduler release of an unread pointer. The [ledger](ledger_linux_amd64_test.go) checked 129 distinct payloads, two worker blocks and 372,744 peak live bytes for both direct and relayed delivery.

**Parallel buffered transfers on v49.** A [worker](../../../../runtime/ownership_buffer_linux_amd64.go) can send or receive on a ready ring within a compute batch. Each channel has its own atomic claim. During the batch the scheduler keeps wait queues and selector registrations fixed. If the operation cannot proceed immediately, the worker parks and the scheduler retries after every helper has acknowledged the end of the batch. The [linker](../../../link/internal/ld/ownership.go) limits entry to this path and checks for a single ring claim and slot reservation.

[Native traces](parallelbuffer_linux_amd64_test.go) verified scalar and pointer movement on an auxiliary thread, including comma-ok receives. Registering a selector required transfer on the scheduler thread. [Runtime tests](../../../../runtime/ownership_buffer_linux_amd64_test.go) checked per-producer order for eight concurrent producers at five capacities and compared 250,000 generated sequences with a FIFO model. The [allocation ledger](ledger_linux_amd64_test.go) measured four live tokens occupying 64 bytes across 65,536 updates. Both [separate rings](testdata/bench/threadbuf/main.go) and a [shared ring](testdata/bench/threadrelay/main.go) passed 100 optimized and 100 unoptimized process runs each.

Both profiles passed 5,931 distinct tests and subtests without skips after a targeted rerun. The imported result fixture initially expected the old parameter ordinal. The corrected fixture independently checks the new ordinal and ten valid and invalid records. All 135 workloads passed at each GOAMD64 level. The 540 ordinary binaries matched Go 1.27.5 byte for byte. The [dependency comparison](testdata/compat/linux-amd64-v49-results.json) passed 50 of 51 programs. The dependencies of `uuid.MustParse` remain unsupported.

**Worker storage and channel evaluation on v48.** [Launch tests](workergrowth_linux_amd64_test.go) require all workers to start before any can finish, up to 1,025 workers. Both deadlock and normal cancellation released all 518 mappings in the 257-worker trace. This includes the main stack, 257 worker stacks, 257 separately allocated payloads and three worker blocks. The [parallel tests](parallel_linux_amd64_test.go) ran 260 tasks with successful thread creation and with errors injected on the second, third, remaining or every creation attempt.

The [allocation ledger](ledger_linux_amd64_test.go) verified that each of four groups of 129 tasks released two extra worker blocks before the next group acquired them. Each overflow slot occupied 1,936 bytes on this build, and peak live storage across the blocks, channel table and extra completion buffer totaled 375,688 bytes. Worker stack mappings are separate.

The [selector fuzzer](../../../../runtime/ownership_waitq_linux_amd64_test.go) compared 250,000 executions with a FIFO model, including worker and channel identifiers that match in the low byte. The [queue checks](runqueue_linux_amd64_test.go) inspect goroutine and waiter identities at runtime and test rejection of missing cleanup, omitted refills and duplicate growth. The [group tests](taskbatch_test.go) include dependencies across the first 64 launches, overlapping groups, and direct launches outstanding at the join.

[Short-circuit conditions](workerlimit_linux_amd64_test.go) keep scalar receives behind the original guards. [Release tests](worker_cleanup_linux_amd64_test.go) check which owners remain live at the marker and when they are released, including cancellation in a nested condition.

Both profiles passed 5,715 distinct tests and subtests without skips, including a rerun of the worker call tests after restoring the diagnostic for an optimized-away launch. All 129 workloads passed at each GOAMD64 level. The 516 ordinary binaries matched Go 1.27.5 byte for byte. The [dependency run](testdata/compat/linux-amd64-v48-results.json) passed 47 of 48 programs. The dependencies of `uuid.MustParse` remain unsupported.

**Replacement and element transfers on v47.** The [record tests](aggregate_linux_amd64_test.go) cover replacing a root, promoting its child, branch-dependent moves and failure at different points in evaluation. The [sparse tree fuzzer](recordretire_internal_test.go) compared the selected leaves with a separate path model in 250,000 executions. The [allocation ledger](ledger_linux_amd64_test.go) verified the payload and order of 262,144 releases with at most four live objects and 32 payload bytes. The design draws on [rustc's per-field cleanup](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_transform/src/elaborate_drops.rs).

For a [last-element move](pointertake_test.go), the slice ceases to own that element, as in [Vec::pop](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/library/alloc/src/vec/mod.rs). In Go a shortened slice can be extended up to capacity. The runtime clears the slot and the compiler prevents exposing it before initialization. [Compiler fuzzers](pointersliceaudit_test.go) for loop guards, truncation and alias lifetimes and the [runtime slot fuzzer](../../../../runtime/ownership_linux_amd64_test.go) each completed 250,000 executions. [Native traces](pointerslice_linux_amd64_test.go) cover transfer through a channel, reuse, loop exits and panic. The ledger verified 65,536 removals in 256 batches with 2,048 payload bytes at peak.

The [stack tests](descent_linux_amd64_test.go) count checks on the recursive path. A full binary tree with eight leaves performed seven checks. Linear descent and a base case that calls a helper retained their entry checks.

Both profiles passed 5,664 distinct tests and subtests without skips. All 127 workloads passed at each GOAMD64 level. The 508 ordinary binaries matched Go 1.27.5 byte for byte. The [dependency run](testdata/compat/linux-amd64-v47-results.json) passed 47 of 48 programs. The dependencies of `uuid.MustParse` remain unsupported.

**Interface calls on v46.** The [receiver inference tests](interfaceparam_test.go) cover private helpers, mutable cursors, value snapshots and transitive effects. The [inference fuzzer](interfaceparam_internal_test.go) checks the worklist against an independent transitive closure over eight parameters. It and the [archive fuzzer](interfacetemplate_internal_test.go) completed 250,000 executions each. The source reader tracks referenced definitions by function and receiver type, a pattern also used by [rustc's collector](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_monomorphize/src/collector.rs).

[Package tests](interfacetemplate_test.go) include a standalone library build and rechecking in the executable. A 3,040-case matrix varies input lengths, request sizes, delivery of the final error and zero-byte reads. It compares all buffer positions, method call counts and results with independently computed expectations. The [allocation ledger](errorflow_linux_amd64_test.go) reported no dynamic allocations, resizes or frees during 1,048,576 forwarded calls and 131,072 reads of eight-byte buffers followed by a partial read.

[Count summaries](methodsummary.go) extend the bound on nonempty buffers to imported readers. The [archive tests](methodsummary_test.go) check which methods may advertise this result. The count fuzzer completed 250,000 executions.

**Growing stacks and joined batches on v46.** [Stack tests](recursion_linux_amd64_test.go) trace nonmoving growth past 1 MiB, exhaustion, reduced reservations and failed permission changes. The [runtime fuzzer](../../../../runtime/ownership_stack_linux_amd64_test.go) compared 250,000 growth decisions to a closed form. The [joined loop tests](taskcycle_test.go) now include statements after the wait and repeated groups larger than the physical worker count. Both the cycle and batch fuzzers completed 250,000 executions. The [ledger](ledger_linux_amd64_test.go) accounted for all 903 result messages over seven rounds of 129 tasks, with 64 live objects and 1,024 payload bytes at peak. Parent allocations were released across continue, break and return.

Both profiles passed 5,555 distinct tests and subtests without skips, including resumed groups after an executor restart. All 125 workloads passed at each GOAMD64 level. The 500 ordinary binaries matched Go 1.27.5 byte for byte. The [dependency run](testdata/compat/linux-amd64-v46-results.json) passed 45 of 46 programs. The dependencies of `uuid.MustParse` remain unsupported.

**Shared reads and recursive descent on v45.** [Call verification](sharedread.go) tracks each occurrence of a pointer in a call. The [fuzzer](sharedread_internal_test.go) compares the proof with argument masks and changes the call or target between checks. It and the [loan fuzzer](joinloanaudit_test.go) completed 250,000 executions each. The [shared-read workload](testdata/bench/sharedread/main.go) performed 2,097,152 calls. Its ledger recorded two allocations and two releases with 16 payload bytes at peak.

The [initializer tests](initializednew_test.go) cover declarations, replacements, repeated destinations and sends. [Failure traces](discard_linux_amd64_test.go) check that no result appears before all initializers succeed. [Generic factories](genericfactory_test.go) now cover simultaneous results, nested calls and discarded owners.

The [worker capture fuzzer](taskread_internal_test.go) compares field selections and argument identities against independent field numbers. It exposed a shared assignment node that counted as a read even when it also appeared as the destination. Both forms of assignment now exclude that case. The corrected check passed 250,000 executions. The [allocation trace](ledger_linux_amd64_test.go) accounted for one 16,400-byte parent object and 4,097 task results with a peak of 65 objects and 17,424 bytes, including the parent.

The [descent check](recursion.go) uses a positive lower bound on each edge. [Arithmetic tests](descent_internal_test.go) checked the byte domain and 250,000 fuzz executions. [Trace tests](recursion_linux_amd64_test.go) found the same reverse release order after division, shifting and linear descent, including panic recovery. The previous stack limit remains in force.

Both profiles passed 5,355 distinct tests and subtests without skips. All 120 workloads passed at each GOAMD64 level. The 480 ordinary binaries matched Go 1.27.5 byte for byte. The [dependency run](testdata/compat/linux-amd64-v45-results.json) passed 43 of 44 programs. The dependencies of `uuid.MustParse` remain unsupported.

**Package errors and methods on v44.** The compiler [checks initialization and import data](sentinel.go) and uses a package-qualified identity for immutable errors. The [tests](sentinel_test.go) distinguish fresh messages, nil, equal text and identical names in separate packages. [Checked comparisons](errorcompare_test.go) reject custom matching and traversal. [Method calls](errormethod_test.go) preserve receiver effects through interface dispatch, imports, named results and reused local variables. [API checks](errorapi_test.go) compare the declarations against ordinary Go. A [million-call read loop](errorflow_linux_amd64_test.go) produced no ownership allocation, resize or free records in either profile. The import, method, sentinel and error-flow fuzzers each ran 250,000 executions.

**Channel lookup on v44.** [Lookup](../../../../runtime/ownership_channels_linux_amd64.go) returns a validated slot alongside its index. The caller, select and length probes can reuse the address. The linker [rejects](runqueue_linux_amd64_test.go) a second direct read of the private channel table in the caller. Runtime tests passed on one, two and four CPUs with and without the race detector.

Both profiles passed 5,151 distinct tests and subtests without skips, including the resumed suites after two interruptions. Two archive tests initially expected the old result numbering. The [parameter test](importrelay_test.go) now pins the first formal to 17 and the [mixed archive test](mixed_test.go) checks both the new comparison tag and an out-of-range formal. Both passed again in each profile. All 117 workloads passed at each GOAMD64 level and the 468 ordinary binaries matched Go 1.27.5. The [dependency run](testdata/compat/linux-amd64-v44-results.json) passed 42 of 43 programs, with the imports of `uuid.MustParse` still unsupported.

**Records and errors on v43.** [Scope splitting](aggregate.go) follows records through branches, loop iterations and control statement initializers. The [release tests](discard_linux_amd64_test.go) include a panic during nested construction after two successful iterations, a continue, a break and direct projections from imported record factories. The [index fuzzer](operand_internal_test.go) compared the evaluation schedule against signed bounds and validated lengths, capacities and element widths in 250,000 executions.

The [result analysis](errorflow.go) propagates static error contracts across multiple packages. An independent search through generated graphs checked 250,000 cases including repeated writes and bare returns. [Recovery tests](erroroutput_test.go) found that a panic during assignment initially lost the old error. Both output slots now retain their named result status. A [tuple audit](errorflow_internal_test.go) rejects altered temporaries, conversions and call metadata before lowering. The [ledger](ledger_linux_amd64_test.go) recorded 65,536 releases at a peak of two owners and 16 payload bytes when tracking successful and failed token pairs. The [digit parser](errorflow_linux_amd64_test.go) required no ownership allocations over 1,048,576 pairs.

Both profiles passed 5,050 distinct tests and subtests without skips. All 116 workloads passed at each GOAMD64 level. The 464 ordinary binaries matched Go 1.27.5 byte for byte. The [dependency run](testdata/compat/linux-amd64-v43-results.json) passed 37 of 38 programs, with the imports of `uuid.MustParse` still unsupported.

**Shared channels on v42.** The [runtime](../../../../runtime/ownership_channels_linux_amd64.go) reserves channel slots using the actual number of shared handles, independently of worker IDs. The [native tests](widechannel_linux_amd64_test.go) exercise 576 handles, cancellation with queued pointer messages and a return after initializing just one of seven slots. Both profiles released two payloads, the queue and then the table. The [runtime tests](../../../../runtime/ownership_waitq_linux_amd64_test.go) reached 65,538 entries and distinguished indices with matching low 16 bits at one, two and four CPUs with and without the race detector. The selector fuzzer ran 250,000 executions.

The compiler checks the generated [table bindings](workeraudit.go). The [linker tests](runqueue_linux_amd64_test.go) reject missed or repeated teardown and unauthorized references to scheduler state.

**Large task groups on v42.** The [compiler](taskbatch.go) reuses at most 64 capture slots across a single launch range with a matching wait. [Tests](taskbatch_test.go) cover exact multiples, empty ranges, negative bounds, explicit registrations, variable counts, in-place results and dependencies on later launches. The [audit](taskbatch_internal_test.go) rejected 15 altered launch plans. The accounting and batch fuzzers each ran 250,000 executions.

The [ledger](ledger_linux_amd64_test.go) observed 4,097 distinct result allocations and releases with at most 64 live messages totaling 1,024 bytes. This excludes scheduler and stack storage. [Mapping traces](taskcycle_linux_amd64_test.go) check that a range of 2,048 short tasks retires its worker mapping before the next print.

**Nested temporary owners on v42.** The [planner](operand.go) and [unwind checker](unwindvalue.go) share the rule for eager operations. [Tests](operand_test.go) preserve ordinary reads, argument order, short-circuit behavior and simultaneous assignments. A [fuzzer](operand_internal_test.go) compared the planned calls with the source prefix for 250,000 executions. [Ledger checks](discard_linux_amd64_test.go) include recovery from failure in either assignment operand and a skipped allocation. The [workload](testdata/bench/nestedargs/main.go) retired 114,688 owners with at most two live allocations totaling 16 bytes.

The [short-circuit test](acquire_test.go) originally expected a skipped direct call to fail compilation. It now checks call counts on the skipped, successful and panicking paths and retains a rejection for an indirect call. The [slice tests](fixedslice_test.go) now check direct temporary operands at runtime and reject projections without a borrowing proof. Including reruns, both profiles passed 4,884 distinct tests and subtests without skips. All 114 programs ran at each GOAMD64 level. The 456 ordinary builds matched Go 1.27.5 byte for byte. The [dependency comparison](testdata/compat/linux-amd64-v42-results.json) passed 36 of 37 checked programs. The import graph of `uuid.MustParse` remains unsupported.

**Temporary owners on v41.** [Statement lowering](discard.go) binds fresh results in private scopes. [Tests](discard_linux_amd64_test.go) track the release of discarded and immediately borrowed results through validation failures, panic recovery and propagation. The [ledger](ledger_linux_amd64_test.go) recorded 98,304 generations with two simultaneously live objects using 16 bytes of payload at the peak. A returned pointer can refer to the same argument across packages even when the helper mutates the pointee. A change to the parameter itself invalidates this proof.

The [fault tests](discard_test.go) include signed and wide indices, indexing into spare capacity, compound assignments, a deferred update to a named result and multiple failing operands. The [unwind fuzzer](fixedaudit_test.go) compared both paths of a nested allocation scope against the expected releases over 250,000 executions.

The [returned string test](stringresult_test.go) initially expected both forms of discard to fail. It now checks that both calls execute exactly once and rejects asynchronous or indirect calls. Including the reruns, both compiler profiles passed 4,712 distinct tests and subtests without skips. All 112 programs passed on each GOAMD64 level. The 448 ordinary builds matched Go 1.27.5 byte for byte. The [dependency run](testdata/compat/linux-amd64-v41-results.json) passed 36 of 37 programs, with the imports of `uuid.MustParse` still unsupported.

**Repeated groups on v40.** The [task checker](taskcycle.go) verifies that each iteration drains all of its workers. [Cases](taskcycle_test.go) include local groups, variable registration, captures from two ranges, in-place results, early returns and rejected aliases. A separate [fuzzer](taskcycle_internal_test.go) varied the plan, launches, capacity and drain over 250,000 executions. The [range tests](rangecontract_test.go) exercise nested integer bounds and invalidation.

The [ledger](ledger_linux_amd64_test.go) counted 8,192 result allocations and releases in 128 groups with a peak of 64 objects and 1,024 bytes, excluding scheduler and stack storage. A single worker can deliver an indexed scalar without allocating a message. [Stack tests](../../../../runtime/ownership_stack_linux_amd64_test.go) checked clearing and guard pages for 64 rounds with overflow. The [trace](taskcycle_linux_amd64_test.go) of 32 groups of 64 short tasks used one worker mapping and released it before the print after the loop.

Both profiles passed 4,656 distinct tests and subtests without skips. An interrupted process required restarting the dispatch test and running the remaining tests in both profiles. The sets of passed names matched. All 111 workloads ran in checked mode at each GOAMD64 level. The 444 ordinary builds matched Go 1.27.5 byte for byte. The [library run](testdata/compat/linux-amd64-v40-results.json) passed 36 of 37 checked programs. The imports of `uuid.MustParse` are still outside the supported set.

**Borrowed slices on v39.** The [checker](viewresult.go) now proves that dynamic projections and forwarded calls borrow the original first input. A caller can mutate a returned view, including one obtained through a checked generic instantiation. The compiler verifies each dictionary argument and checks the final projection after escape analysis. The [mixed storage tests](dynamicview_test.go) combine a caller's slice with local stack and heap allocations. The [clip tests](genericview_test.go) check that a retained length cannot be used as evidence of spare capacity.

The [byte trim workload](testdata/bench/bytetrim/main.go) performed 196,608 calls using one 8,193-byte backing allocation with one release and no resizes. Tests compared the four rune-based trim functions with ordinary Go for all 65,536 two-byte inputs. The [boundary fuzzer](../../../../internal/byteview/trim_test.go) and [summary fuzzer](summary_test.go) each ran 250,000 executions.

The [returned parameter](importrelay_test.go) and [invalid archive](mixed_test.go) tests initially expected old wire tags. Both passed after updating the fixtures and adding missing-source checks for both new tags. Including those reruns each profile passed 4,532 distinct tests and subtests without skips. All 110 benchmark programs passed in checked mode at each GOAMD64 level. The 440 ordinary binaries matched official Go 1.27.5 byte for byte. The [dependency comparison](testdata/compat/linux-amd64-v39-results.json) passed 36 of 37 programs. The import graph of `uuid.MustParse` remains unsupported.

**Slice storage on v38.** The runtime can claim consecutive pages in the existing pool for a runtime-sized slice. Each acquisition stores its exact byte count. [Pressure tests](sized_linux_amd64_test.go) verify overflow and reuse, while [worker tests](sized_test.go) exercise self-append through growth and [race tests](../../../../runtime/ownership_linux_amd64_test.go) transfer ownership between producers and consumers. The [ledger](ledger_linux_amd64_test.go) verified 4,096 complete buffer transfers with a peak of one live 8,193-byte allocation.

**Text on v38.** A [view summary](stringview.go) can describe one or two substrings tied to the first argument and a Boolean status. The [checker](snapshot.go) follows the results across packages. [Comparisons](stringview_test.go) cover all adjacent byte pairs at the ends of trimmed text. The checked library adds the Trim and Cut families. A local byte array can supply an independently owned snapshot. A short append helper can use fixed-count appends in its caller. The [column fuzzer](frozen_internal_test.go) ran 250,000 executions including tables with no rows.

Two [allocation tests](clone_linux_amd64_test.go) initially expected a kernel mapping for every temporary. The revised tests check every logical release and trace the remaining private mappings. Including those reruns both profiles passed 4,465 distinct tests and subtests without skips. All 108 native workloads ran at each GOAMD64 level. All 432 ordinary builds matched official Go 1.27.5 byte for byte. The [dependency comparison](testdata/compat/linux-amd64-v38-results.json) passed 33 of 34 checked programs. The imports for `uuid.MustParse` still exceed the supported subset.

**Joined groups on v37.** The [launch planner](handoff.go) distinguishes the upper bound on a loop from its actual count. An [independent dispatch check](workeraudit.go) verifies the generated channel identities and interval guards for indexed arguments. A bounded [WaitGroup](waitgroup.go) phase can join exactly the number launched. A complete join frees the compiler's reservations. The [scheduler](../../../../runtime/ownership_handoff_linux_amd64.go) reuses slots only after releasing every worker stack. [Tests](workerreuse_linux_amd64_test.go) cover eight groups of 64 workers, more than 64 call sites and unjoined groups. An [index fuzzer](extent_test.go) checked launch bounds and integer sums for 250,000 executions.

**Channels on v37.** Workers take up to seven channel arguments. [Selectors](../../../../runtime/ownership_select_linux_amd64.go) track individual arm identities. The [wide test](widechannel_linux_amd64_test.go) fills the table with 64 completed group handles and 448 channels across 64 workers, then verifies rejection at 513. [Discarded receives](discardreceive.go) drop the payload before invoking the body. They support a retained status, an empty closed queue and cancellation before or after a match. [Transfer traces](pointerdrain_linux_amd64_test.go) check release order. The selector and buffer fuzzers each ran 250,000 executions.

The initial runs exposed one stale rejection expecting a four-channel maximum. The [replacement](pipeline_test.go) runs that five-channel pipeline. After rerunning the affected groups, each profile passed 4,417 distinct tests and subtests with no skips. The 106 native workloads ran at each GOAMD64 level. All 424 ordinary executables matched Go 1.27.5 byte for byte. The [dependency comparison](testdata/compat/linux-amd64-v37-results.json) passed 31 of 32 checked cases. The graph for `uuid.MustParse` remains unsupported.

**Borrowed views on v36.** The [lifetime pass](reborrow.go) propagates uses of derived views to the first binding and compares projected accesses in the owner's byte coordinates. Earlier inference missed an intervening write through a slice view while a pointer borrowed the same element through the owner. [Tests](viewchain_test.go) cover writes in both directions, shared and exclusive access, sibling views, capacity bounds and loop backedges. A [forward audit](frameview.go) reconstructs the source chain and checks changes of backing allocation. The [generation and interval fuzzers](frameview_test.go) each ran 250,000 executions.

**Variable sizes on v36.** The [checker](sized.go) proves nonnegative lengths, sufficient capacity and a bounded byte product for unchanged integer counts. A [fuzzer](extent_test.go) compared the resulting facts with concrete values for 250,000 executions. [Mapping traces](sized_linux_amd64_test.go) verify that normal and exceptional exits reclaim all reserved bytes. The compiler also accepts checked prefix truncation and bounds derived from ordered integer endpoints.

**Text on v36.** The compiler infers [minimum destination lengths](prefixcontract.go) and [bounded append helpers](appendwriter.go) across packages. It independently checks initialized prefixes and forwarded counts. The original bodies of `utf8.EncodeRune` and `utf8.AppendRune` are supported. Checked [case conversion](../../../../strings/ownership_case.go) uses Go's Unicode tables. Conversion to a mutable byte slice requires an unobserved capacity. A [final conversion](freezestring.go) can transfer storage to a returned string. [Runtime tests](../../../../runtime/ownership_string_linux_amd64_test.go) exercise exact and partial allocations under the race detector.

**Search on v36.** The [worker progress proof](induction.go) checks a fixed positive advance through an unchanged slice or string. The [byte search](../../../../internal/byteview/search.go) uses a bounded eight-byte advance. A [differential fuzzer](../../../../internal/byteview/search_test.go) ran 250,000 executions. See the [native comparisons](testdata/bench/results/linux-amd64-v36-previous-search.json) for process time, compiler time, CPU and peak RSS.

Both compiler profiles passed 4,301 tests and subtests without skips. All 103 programs ran on each of four GOAMD64 levels. The 412 ordinary builds matched Go 1.27.5 byte for byte. The [dependency run](testdata/compat/linux-amd64-v36-results.json) passed 31 of 32 cases. The dependency graph for `uuid.MustParse` is still unsupported.

**Buffered channels and selected transfers on v35.** The [compiler](channel.go) verifies bounds on computed channel sizes and the [scheduler](../../../../runtime/ownership_buffer_linux_amd64.go) allocates storage above 256 slots. The [queue fuzzer](../../../../runtime/ownership_buffer_linux_amd64_test.go) compared 100,000 executions against a slice model. Traces cover queued pointers, replacement by a blocked sender, deadlock, and shutdown after close has selected a receive. A guarded pair in a [select arm](pointerselect_linux_amd64_test.go) can acquire an owner only on its successful edge. The [audit](selectaudit.go) checks the status test and cancellation slot against the winning communication.

**Borrowed bytes on v35.** A checked [string argument](byteview.go) can borrow a byte slice during a non-retaining call. The compiler rechecks each argument before ordering creates temporary variables. [Mutation tests](byteview_internal_test.go) change the projected interval, callee, call site, conversion use count or effect summary. The [checked bytes package](../../../../bytes/ownership.go) uses the same search and folding algorithms as strings. The ordinary `utf8.RuneCount` body works in a [worker](byteview_test.go), including for malformed UTF-8. Dynamic argument side effects, retaining a temporary and deferring its use still require a separate snapshot or fail compilation.

**Integer map copies on v35.** The [runtime](../../../../runtime/ownership_intmap_linux_amd64.go) can copy a dense scalar index into independently owned storage. [Traces](mapcopy_linux_amd64_test.go) verify separate releases for local, generic and cross-package copies, including a deferred read after the source has been cleared. The [runtime tests](../../../../runtime/ownership_intmap_linux_amd64_test.go) check collisions, free lists and destination reuse. A two-table fuzzer compared copies, updates, deletes and clears with ordinary Go for 100,000 executions. The [linker](../../../link/internal/ld/ownership.go) restricts internal merge calls to the integer cursor and store.

**Defer failures on v35.** Direct resultless calls can fail under an earlier unconditional handler. A [32-case comparison](recovery_test.go) combines two groups of defers, conditional registration, named result mutations and overlapping panics. [Verification tests](unwinddefer_test.go) perturb the accumulated failure status, call order, reverse loop index, mask, clear and result. [Tracing](unwind_linux_amd64_test.go) checks releases during nested failures.

**Goroutine exit on v35.** A [launch check](workerexit.go) proves every use of a worker before lowering its direct call to `runtime.Goexit`. The [wait group and recovery tests](workerexit_test.go) exercise mixed normal and early exits, including a helper panic during shutdown. A private chain of resultless helpers can forward an exit to a proven worker entry. [Verification](workerexitaudit_test.go) rejects lost, redirected and inverted exit edges. Calling the same helper from main still prevents the proof.

The first ordinary byte search executable differed from stock because the build constraints shifted source positions. Restoring the original positions with line directives fixed the difference. A [second comparison](testdata/compat/byteio.go) covers Buffer, Reader and SplitSeq. The initial compiler runs reported three diagnostic mismatches before the host restarted. Range-over-function lowering introduces a private runtime reference that the check treated as a source import. Restricting the name check to exported runtime objects restored the intended diagnostics. Both compiler suites and the binary comparisons were rerun after the corrections.

Both compiler profiles passed 4,101 tests and subtests without skips. All 96 workloads ran at each of four GOAMD64 levels and all 384 ordinary binaries matched the official release. The [dependency suite](testdata/compat/linux-amd64-v35-results.json) passed in 27 of 28 cases.

**Thread reuse on v34.** A [worker](handoff.go) can request a compute dispatch after successive channel exchanges, including inside a channel range. The [runtime](../../../../runtime/ownership_parallel_linux_amd64.go) reuses three helper threads across batches and waits for explicit acknowledgment before taking back each G. On a [32-job workload](testdata/bench/waves/main.go), syscall traces showed three thread creations and exits. The first implementation of repeated dispatch created 24 threads. Both optimized and unoptimized checked builds completed 50 consecutive runs each on one and four CPUs.

The [tests](parallel_linux_amd64_test.go) also exercise failed thread launches, helper functions, early cancellation and transfers between threads. Both compiler profiles passed 3,916 tests and subtests without skips. All 93 workloads passed at all four GOAMD64 levels. All 372 ordinary binaries matched the stock toolchain. The [compatibility test](testdata/compat/linux-amd64-v34-results.json) accepted 24 of 25 programs. Worker counts and queue capacities are still bounded.

**Map arguments on v33.** A direct call can borrow a scalar map, including through a generic instantiation or a checked package boundary. Both `maps.Copy` and `maps.Equal` use the original Go source. The [tests](mapborrow_test.go) include aliases of a single table, nil and empty maps, conditional defers, conflicting writes during range and stale package effects. A call can write only through an exclusive borrow. The [post-ordering check](../walk/ownershipmap.go) rechecks the callee and exact argument before passing the address of the owner's descriptor.

[Growth traces](intmap_linux_amd64_test.go) observe the caller's mapping change in a helper and again in a defer while unwinding. The caller owns the replacement on every exit. After [copying a dynamic string key](stringmap_linux_amd64_test.go), clearing the source releases only its copy. The [effect fuzzer](mapborrow_internal_test.go) compared forwarding and recursion against transitive closure for 100,000 executions. The model follows rustc's distinction between reading a shared borrow and conflicting with a writer. Rebinding map headers, moving tables out of a function and borrowing pointer maps across calls remain open.

The test inventory covered 3,901 tests and subtests in each compiler profile. Both initial runs used an outdated copy of `extent.go` in their isolated source trees. Two tests failed with that copy. A source comparison confirmed this was the only code difference. The branch toolchain passed a 256-check rerun in each profile, including both failures, with no skips. A second comparison after synchronization confirmed matching source trees. All 92 workloads passed at each of four CPU levels and all 368 ordinary executables matched the official toolchain. The [dependency programs](testdata/compat/linux-amd64-v33-results.json) passed in 24 of 25 cases. Selecting the runtime implementation of `maps.Clone` is still rejected.

**Unicode and checked slices on v32.** The [UTF-8 tests](unicode_test.go) compare decoders, validators and string comparisons with Go, including every pair of single bytes. The [case table checks](frozenlookup_test.go) cover every Unicode code point. A private table lookup may lend a row to a caller that checks for a miss. A second check after rewriting verifies the original call, target, binding and conditional. Borrowing a row never permits a write. Exported helpers and tables with unknown sources still need a different lifetime contract.

Testing the decoders exposed an ordinary allocation path for a large constant make followed by copy. The checked heap now takes a separate length and capacity for these allocations. [Mapping tests](sized_linux_amd64_test.go) cover both the normal exit and recovery after a failure with two live allocations. [Table fuzzing](frozen_internal_test.go) compared packed widths and column facts against independently enumerated values. Each of those targets and the archive reader completed at least 100,000 fuzz executions.

Both compiler profiles passed 3,822 tests and subtests including reruns. The original suite found a compiler panic on both `len(keep(s))` and `len(b[lo:hi])`. Length analysis now requires a named header before consulting frozen tables. After the fix, 166 checks per profile passed on rerun, including all syscall traces. The 89 workload programs passed at all four GOAMD64 levels and the 356 ordinary executables matched stock Go byte for byte. The [dependency run](testdata/compat/linux-amd64-v32-results.json) accepted 19 of 20 programs. The UUID package still requires unsupported dependencies.

**Records and transfers on v31.** The [two-package pipeline](testdata/bench/packetpipe/main.go) combines a checked record factory, two receiving workers, slice growth, a synchronous interface borrow and a recovered construction failure. The count and checksum cover 262,144 messages. Stock Go, the ordinary fork and three checked configurations each completed 20 runs with GOMAXPROCS set to one and 20 at two. The ordinary and stock binaries were identical. These runs check outcomes. The checked channel path still uses the cooperative scheduler.

The [transfer tests](packet_linux_amd64_test.go) exercise unbuffered and buffered channels. Mapping traces check shutdown with an undelivered record or with a receiver blocked after allocating a larger buffer. Both return and panic in the parent release those obligations. A [separate verifier](packet_test.go) checks the binding to the received array. A sender must use the same verified uniform constructor throughout. Consumer forwarding and mixed layouts need further work.

The first implementation exposed a larger capacity than ordinary Go when an empty slice field grew into a compiler stack buffer. [Capacity tests](recordfactory_test.go) compare the repaired growth policy across 23 histories of 1,024 appends and three compiler settings. A [factory summary](fixedslice.go) now includes the length used in bounds proofs. Replacing the archive with one returning a shorter slice or initializing a different field invalidates its callers.

Both initial runs found two archive fixtures still using v30 result ordinals. A third test expected a caller to reject a tail of an imported slice because its length had been unknown. The updated test pair exercises a valid two-element result and a zero-length result with the same capacity. Each profile passed 85 archive and view checks on rerun, including rejection of a missing record field. Combining the full run with those reruns gives 3,716 distinct passing tests and subtests per profile without skips. All 86 programs ran at every GOAMD64 level, with 344 ordinary binaries identical to the official release. The [dependency run](testdata/compat/linux-amd64-v31-results.json) accepted 15 of 16 programs.

**Checked results on v30.** A library can [propagate failures](importunwind_test.go) through checked direct calls. The export summary records how the result is checked. The original Go signature remains visible to type checking. Tests reject stale callers, mismatched signatures, aliased writes, unguarded calls and indirect uses. The [summary decoder](summary_test.go) passed 153,076 fuzz executions. The [guard verifier](unwindvalue_test.go) passed 100,054.

The [evaluation pass](unwindvalue.go) stages nested eager calls in lexical order. [Release traces](acquire_linux_amd64_test.go) check rollback before recovery, including across three packages. They also check that a copied result survives release of its source on success and that error returns leave no allocation behind. Recovery handlers can observe and update small pointer-free aggregates. [Value results](aggregateresult_test.go) include fixed arrays, structs and checked generic instances. A final [error](errorresult_test.go) can carry literal text through a direct short declaration. Arbitrary interface payloads, unchecked calls and unwinding through a deferred panic remain outside this representation.

Each profile passed 3,616 tests and subtests without skips before the intrinsic fix. The dependency run found a scalar intrinsic whose fallback body panics. Its checked failure result conflicted with SSA's intrinsic result type. After the fix a [dedicated regression](intrinsic_test.go) verifies a diagnostic under both optimization settings. Both profiles then passed 152 tests and subtests covering the affected imports, stale archives, aggregates and failure edges, without skips. The tagged runtime tests passed with and without race instrumentation. All 84 checked programs passed at each GOAMD64 level. All 336 ordinary builds matched Go 1.27.5. The [dependency run](testdata/compat/linux-amd64-v30-results.json) accepted 15 of 16 examples. The fixed-width parser benchmark exercises an independent array and error result. The dependency graph of uuid.MustParse still needs support.

**Worker inputs and results on v29.** The [launch count](workerrange.go) can come from a local scalar array or a slice with a fixed length. Workers can update distinct elements across successive waits. An explicit argument that reads the destination while launching is rejected because an earlier worker may already be writing it. The [allocation ledger](ledger_linux_amd64_test.go) observed eight allocations and eight releases in a two-batch run with 64-bit results. For a batch of 64 signed 32-bit results it observed no heap traffic. Dynamic counts and shared slice headers remain outside the checked subset.

The [integer formatter](../../../../strconv/ownership.go) returns an owned string copied from a checked slice. The [interval proof](rangecontract.go) enforces bases 2 through 36 through direct wrappers and imported calls. The [archive tests](rangecontract_test.go) reject malformed intervals. The summary decoder passed 143,565 fuzz executions. The allocation trace counted 100,000 acquisitions and 100,000 releases, with a peak of one string and 20 bytes.

[Borrowed lists](stringlist.go) carry the lifetime of all element strings through synchronous calls. The checker rejects a retained iteration value or an unproved index. The verifier checks for early releases through a list. A second trace observed 300,000 acquisitions and releases in 100,000 joins, with at most three live allocations totaling 28 bytes.

Each profile covered 3,535 tests and subtests without skips. The tagged runtime tests passed with and without race instrumentation. All 82 checked programs passed at each GOAMD64 level and all 328 ordinary builds matched Go 1.27.5. The [dependency run](testdata/compat/linux-amd64-v29-workers.json) accepted 15 of 16 examples.

**Iteration and exceptional exits on v28.** The [map checker](maprange.go) keeps the table stable during iteration. A string key borrows the table's bytes, and a pointer value lends the current payload. Fresh [map literals](mapliteral.go) transfer one entry at a time. The [unwind analysis](unwind.go) handles protected recursive calls with a proven descending argument. A borrowed array's type supplies its bounds without repeating the pointer load. Mutation of the iterated table, escaping key borrows, general recursion and arbitrary panic handling remain open.

Both compiler profiles covered 3,421 tests and subtests without skips, including a targeted rerun. The initial replacement trace expected only the unoptimized program to select a guarded main stack. Both builds now require one. After updating the trace test, both profiles passed the entry point check, the stack mapping and release checks and the original payload ordering checks. Integer, string and pointer map fuzzing completed 142,833, 186,782 and 123,991 executions respectively. The call graph fuzzer matched transitive closure on 296,712 inputs. Native traces confirmed release of all four pages before recovery and release of the stack afterward. The tagged runtime tests passed with and without race instrumentation. All 79 checked workloads passed at each GOAMD64 level and all 316 ordinary builds matched Go 1.27.5. The [dependency run](testdata/compat/linux-amd64-v28-ranges.json) accepted 15 of 16 examples.

**Task groups and signal channels on v27.** A [task group](waitgroup.go) can join a bounded set of checked goroutines. A [task result](taskresult.go) reaches its destination during the matching wait. An empty struct can be sent on a [signal channel](channel.go). The [close proof](drain.go) examines concrete worker bodies even for bidirectional handles. Dynamic task counts, detached mutable captures, unbounded channel lifetimes and parallel execution of channel operations remain open.

Both compiler profiles covered 3,311 tests and subtests without skips. The [registration fuzzer](taskcount_test.go) checked 134,596 inputs against individual tickets. The runtime tests passed with and without race instrumentation. The allocation ledger recorded four result objects and one release per worker index. All 77 benchmark programs passed at each GOAMD64 level and all 308 ordinary builds matched official Go 1.27.5. The [dependency suite](testdata/compat/linux-amd64-v27-tasks.json) accepted 15 of 16 examples. [Measurements](COMPATIBILITY.md#dependency-compatibility) cover CPU work joined by a wait and repeated signal exchanges with cancellation.

**Returning several values on v26.** [Private helpers](unwindvalue.go) can propagate a failure alongside several scalar results. The caller checks the failure bit before committing any destination. The [frame verifier](fixedaudit.go) separates a returned string from its temporary byte buffer. Local literals support sparse keyed elements. The [strings package](../../../../strings/ownership.go) now implements replacement with a limit or all matches. A [decoder optimization](wordreader.go) replaces verified calls with guarded byte reads. The compiler still rejects general unwinding through exported signatures and cyclic owner graphs. Communication remains serialized.

Both compiler profiles covered 3,205 tests and subtests without skips. The failure guard, summary format and interval fuzzers completed 377,725, 362,996 and 413,047 executions respectively. The tagged runtime tests passed with and without the race detector. All 75 benchmark programs ran at four GOAMD64 levels and all 300 ordinary builds matched official Go 1.27.5. The [dependency suite](testdata/compat/linux-amd64-v26-words.json) accepted 15 of 16 examples. [Measurements](COMPATIBILITY.md#dependency-compatibility) cover the byte scanner, guarded calls and replacement.

**Parallel work after a receive on v25.** [Scheduling](handoff.go) can return workers to native threads for a large independent loop after a channel operation. A [private lock](../../../../runtime/ownership_mutex_linux_amd64.go) spins briefly before parking. The compiler also checks [mutually recursive calls](recursion.go), [private value and error pairs](errorresult.go) and [bounded windows](window.go) in portable dependencies. Channel operations still execute on one scheduler thread. Arbitrary loops, general interface returns, cyclic data and preemption remain open.

Each compiler profile covered 3,155 tests and subtests without skips. Both test trees still expected the old rejection message for a borrowed result in a multiple assignment. The compiler rejected the program. Rerunning all 38 pointer relay checks in each profile with the current test file passed. The tagged runtime tests passed with and without the race detector. All 73 benchmark programs ran on each of four GOAMD64 levels and all 292 ordinary builds matched official Go 1.27.5. The [dependency suite](testdata/compat/linux-amd64-v25-workers.json) accepted 15 of 16 programs. The portable xxhash implementation agreed with ordinary Go on the tested inputs. The UUID parser still requires unsupported packages and operations. See the [measurements](COMPATIBILITY.md#dependency-compatibility) for process and compilation costs.

**Calls, messages and parsers on v24.** [Mixed assignments](replace.go) preserve the original destinations until every staged call succeeds. On failure the caller releases earlier fresh allocations and retains pending moves. [Error constructors](errormessage.go) export a checked result contract for nonescaping bindings. [Length proofs](advance.go) support advancing a borrowed input through a parsing loop. [Typed atomics](typedatomic.go) use stable receivers. General interface results, arbitrary unwinding, graphs of owners and communication across multiple scheduler threads remain open.

Each compiler profile covered 3,106 tests and subtests without skips. One rejection case expected a generic diagnostic. The checker now rejects that relay because the assignment requires a fresh owner. After updating the expected diagnostic, all 92 focused checks passed in both profiles. [Rollback fuzzing](replaceaudit_test.go) ran 240,750 cases in 45 seconds. All 71 benchmark programs ran at four GOAMD64 levels. All 284 ordinary executables matched official Go 1.27.5. The [dependency suite](testdata/compat/linux-amd64-v24-scan.json) accepted 14 of 16 programs. The [measurements](COMPATIBILITY.md#dependency-compatibility) include contention, rollback and scanning costs.

**Sharing scalars on v23.** Workers may share integer cells through [compiler intrinsics](atomic.go) and scalar variables under a [private lock](mutex.go). Only the checked sections in the [language contract](CHECKING.md#sharing-scalar-state) are covered. [Native worker tests](mutex_linux_amd64_test.go) verify parallel updates, blocked waiters, the wake chain and fallback on thread creation failure. The runtime's [contended path](../../../../runtime/ownership_mutex_linux_amd64.go) uses a Linux private futex. Unsafe unsynchronized access through a floating-point global is now rejected.

The two profile runs each covered 3,060 tests and subtests with no skips. Both initially rejected two worker programs because the new state check included type names. Restricting it to variable references fixed both failures. A focused rerun passed the two tests and three related checks in each profile. The tagged runtime tests also passed with the race detector. All 68 programs ran at each GOAMD64 level, and all 272 ordinary builds matched stock Go. The [dependency run](testdata/compat/linux-amd64-v23-sync.json) passed 14 of 16, with all ordinary builds matching. The [measurements](CHECKING.md#measuring-recovery) include contention on a shared counter.

**Selecting a borrow on v22.** [Path-sensitive inference](joinloan.go) follows pointers assigned from multiple sources and loops that select a new target. [A backward check](joinloanaudit.go) verifies the lowered code. [Stack placement](localborrow.go) and the [element lifetime audit](pointersliceaudit.go) separately check borrowed slots and pointer slice generations. A selected pointer may not escape its declaring function. The [benchmark](CHECKING.md#measuring-recovery) measures alternating writes to a borrowed field.

Both profiles passed 3,021 tests and subtests without skips. The two control-flow fuzzers ran 254,933 and 327,862 cases. All 66 programs passed at each of four GOAMD64 levels. All 264 ordinary builds and all 16 ordinary dependency binaries matched stock Go. The [library run](testdata/compat/linux-amd64-v22-choose.json) accepted 13 of 16 in ownership mode.

**String support on v22.** [Window bounds](window.go) and [substring summaries](stringview.go) let checked callers search a snapshot and borrow a prefix or suffix from it. The compiler preserves the original allocation through its last use. The [allocation ledger](ledger_linux_amd64_test.go) observes individual lifetimes inside reused pages, poisons returned storage and checks size, reuse and outstanding allocations. It runs only in tests. See the [search benchmark](CHECKING.md#measuring-recovery) for the cost of the portable search loop.

Each compiler profile passed 2,982 checks and subtests with no skips. The summary fuzzer ran 578,710 cases. All 65 programs passed at all four GOAMD64 levels and all 260 ordinary builds matched stock Go. The [library run](testdata/compat/linux-amd64-v22-search.json) accepted 13 of 16 in ownership mode. All 16 ordinary library builds matched. Shared locking, external assembly, runtime-dependent imports and broader string operations remain open.

**Work on v21.** [Expression guards](bounds.go) cover multiple eager operands and preserve short-circuit evaluation. [Length contracts](prefixcontract.go) check direct callers of fixed-width readers and writers, including imported methods. The [checked byte orders](byteorder_test.go) use declarations generated from the standard library. The [decoder benchmark](CHECKING.md#measuring-recovery) includes 12,288 recovered failures. General unwinding, effectful operands, reflection and stream I/O remain open.

Each compiler profile passed 2,919 checks and subtests with no skips after rerunning the corrected archive test. The original test expected the former tag for a returned parameter. The new wire format uses that tag for a length precondition. The correction covers both malformed records. The summary fuzzer ran 360,357 cases. All 64 programs passed at each of the four GOAMD64 levels. All 256 ordinary builds matched stock Go, as did the 16 ordinary dependency builds. The [dependency run](testdata/compat/linux-amd64-v21-decoders.json) accepted 12 of 16 in ownership mode.

**Work on v20.** Direct [worker literals](workerliteral.go) can snapshot immutable scalars and pointer-free aggregates. [Generic workers](genericworker_test.go) use checked shape bodies and static type dictionaries. A [receive](receivestore.go) can replace an initialized slice entry, including on the selected arm of a shared select. [Mapping traces](receivestore_linux_amd64_test.go) check cleanup after delivery, bounds failure and cancellation. Mutable captures, nested worker dictionaries, general parallel channel operations and unbounded launch counts remain unsupported.

Both compiler profiles passed 2,861 checks and subtests with no skips. All 63 programs ran at all four GOAMD64 levels. All 252 ordinary builds matched stock Go. The [library run](testdata/compat/linux-amd64-v20-workers.json) passed 11 of 16 cases. The [fan-in measurements](RUNTIME.md#receiving-into-an-element) cover 64 workers and 131,072 transfers. The runs under contention show substantial variability in p95 latency.

**Pointer elements on v20.** A [pointer element](pointersliceloan_test.go) can be borrowed through a name, even across growth. The last use can occur in the index or initializer of a replacement. The checker separates the evaluation of those operands from the final write. [Small private objects](pointerslice.go) can reuse storage. An empty slice can reserve stack space and a prefix assignment can release the unneeded suffix. Unproved aliases and extensions into uninitialized slots are rejected.

A [second analysis](pointersliceaudit.go) follows minimum initialized lengths on the lowered graph. Its results matched [the set of reachable lengths](pointersliceaudit_test.go) across 307,612 fuzz executions. [Traces](pointerslice_linux_amd64_test.go) check prefix retention, release before reuse and cleanup after a failed inline factory. Each compiler profile passed 2,762 tests and subtests without skips. All 62 programs ran at all four GOAMD64 levels and all 248 ordinary builds matched stock Go. The [dependency run](testdata/compat/linux-amd64-v20-prefixes.json) accepted 11 of 16. [Two rounds of measurements](CHECKING.md#reusing-an-owned-element) show faster repeated replacement in this workload and inconsistent p95 results for repeated construction and clearing.

**Collections and parallel launches on v20.** A [private pointer slice](pointerslice.go) acquires a named owner on append. Indexed operations and range iterations borrow the elements. Replacing an element installs the incoming pointer before releasing the old one. Pending borrows can prevent replacement. A [separate check](pointersliceaudit.go) verifies transfers and cleanup. [Native traces](pointerslice_linux_amd64_test.go) cover returns, panic, worker cancellation and reclamation after the fixed pool fills. The [overflow allocator](../../../../runtime/ownership_cell_linux_amd64.go) now groups 16 pages in a mapping. One remaining object can keep the whole mapping live. The [model test](../../../../runtime/ownership_linux_amd64_test.go) exercised replacement and reuse in 192,726 fuzz executions.

[Local records](aggregate.go) can move between named roots, fields and constant array positions without copying their drop obligations. [Floating-point operations](float_test.go) include typed comparisons, closures, interfaces, maps and channel transfers. [Bit conversions](word.go) passed 320,229 fuzz executions against the standard conversions. The [scheduler](../../../../runtime/ownership_parallel_linux_amd64.go) now runs up to four initial worker computations concurrently. [Trace tests](parallel_linux_amd64_test.go) inject failures partway through a group of launches. Channel operations still return to one thread. [Measurements](CHECKING.md#object-and-scheduler-measurements-on-v20) include both ordinary Go and a comparison with the two-worker implementation.

Both compiler profiles passed 2,697 checks and subtests each with no skips. The first runs found a stale source pattern in the test that deletes the channel handoff. After correcting the pattern, all 26 checks in the scheduler failure group passed again in both profiles, including the required linker rejection. All 61 workloads ran at all four GOAMD64 levels. All 244 ordinary binaries matched stock Go. [Dependency coverage](testdata/compat/linux-amd64-v20-scalars.json) remains 11 of 16. Header aliases, general recursive data structures, floating-point map keys and borrowing across concurrent updates remain open.

**Channel transfers on v17.** A [blocking select](select.go) can offer the same owner on several channels. [Lowering checks](selectaudit.go) and [native cancellation tests](pointerselect_linux_amd64_test.go) cover the handoff before and after a match, including mixed scalar and pointer arms. The [queue model](../../../../runtime/ownership_waitq_linux_amd64_test.go) ran 232,892 fuzz executions. A [single producer](drain.go) can close a shared pointer channel with [guarded receives](optionalreceive.go) and [iteration](pointerdrain_linux_amd64_test.go). A [loop](loopowner.go) can move a heap owner if every continuing path restores it before the next iteration. Cleanup on a cancelled receive accounts for both the old and the incoming object. [Interface](interfaceaggregate_test.go) and [closure](closureaggregate_test.go) tests check records and arrays passed by value. A local interface can also use one concrete pointer receiver.

Both compiler profiles passed 2,605 checks and subtests each with no skips. All 56 workloads ran at all four GOAMD64 levels. All 224 ordinary binaries matched stock Go. [Dependency coverage](testdata/compat/linux-amd64-v17-transfers.json) remains 11 of 16. [Measurements](RUNTIME.md#pointer-transfers-and-value-dispatch-on-v17) include the higher compilation cost of pointer selection and record dispatch. Selecting on a closable pointer channel, general shared memory, parallel queue mutation and arbitrary interface calls remain open.

**Records on v15.** [Append](slice.go), [cloning](clone.go), [fixed factories](fixedslice.go) and [allocation by input length](sized.go) support pointer-free records and arrays of 1 through 128 bytes. [Runtime tests](../../../../runtime/ownership_linux_amd64_test.go) check the full range of widths and [native traces](clone_linux_amd64_test.go) check the exact byte ranges released. [Private linked lists](chain.go) support multiple payload fields and a local cursor. Their [benchmark](CHECKING.md#truncating-slices-and-owning-a-chain) includes both update and traversal. A general recursive graph, node identity and moving pointer-bearing elements remain unsupported. Both compiler profiles passed 2,466 checks and subtests apiece without skips. [Summary fuzzing](summary_test.go) ran 174,399 executions. All 53 fixtures passed at each GOAMD64 level and all 212 ordinary binaries matched stock Go. [Dependency coverage](testdata/compat/linux-amd64-v15-records.json) remains 11 of 16.

**Searches and Unicode on v14.** [Search loops](bisection.go) use a shrinking half-open interval. [Read-only tables](frozen.go) preserve the relationship between a slice and its offset through private calls. Every possible input must justify any nonzero divisor. [Tests](frozen_test.go) compared nine Unicode classifiers against ordinary Go across all 1,114,112 code points and out-of-range inputs. Both compiler profiles passed 2,405 checks and subtests apiece with no skips. [Column fuzzing](frozen_internal_test.go) ran 245,804 executions. All 52 fixtures passed at all four GOAMD64 levels, and all 208 ordinary binaries matched stock Go. [Dependency coverage](testdata/compat/linux-amd64-v14-unicode.json) rose to 11 of 16. The [digit benchmark](COMPATIBILITY.md#dependency-compatibility) records the initial slowdown and separate runs after constant column folding. Mutable tables, arbitrary searches and exporting caller-specific proofs remain unsupported.

**Dynamic slices on v14.** [Dynamically sized allocations](sized.go) support a named input length and a scalar output of equal or smaller element width. [Loans](reborrow.go) can cover individual elements and direct views of returned or cloned slices. An [independent traversal](frameview.go) checks for stale uses on the lowered graph. [Loop proofs](induction.go) check both index safety and worker progress for unit steps and paired indices. Tests include generic reversal, comparison, two workers and [mapping traces](clone_linux_amd64_test.go). Each compiler profile passed all 2,334 checks and subtests without skips. [Index fuzzing](extent_test.go) ran 243,973 executions. All 51 fixtures passed at all four GOAMD64 levels, and all 204 ordinary binaries matched stock Go. [Transform results](CHECKING.md#allocating-and-borrowing-slice-elements) include two runs under different loads. [Dependency coverage](testdata/compat/linux-amd64-v14-tables.json) remains ten of 16. Arbitrary sizes, widening allocations, indirect slice alias chains and general worker loops remain open.

**Cloning on v14.** [Slice copies](clone.go) include direct append expressions, eligible cross-package helpers and `slices.Clone`. The [lowered frame audit](fixedaudit.go) verifies capacity-based releases. [Length comparisons](extent.go) permit parallel indexing of stable slices, including `slices.Equal`. [Driver tests](../../../go/testdata/script/ownership.txt) exercise `go list -ownership -deps -export` and the build cache. Both compiler profiles passed all 2,245 checks and subtests without skips. [Growth](flow_test.go) and [condition](extent_test.go) fuzzers ran 190,976 and 178,191 executions respectively. All 50 workloads passed on each of the four GOAMD64 levels. The 200 ordinary binaries matched stock Go. [Clone measurements](CHECKING.md#cloning-and-comparing-slices) include the performance change from bulk comparison. [Dependency coverage](testdata/compat/linux-amd64-v14-tables.json) remains ten of 16. Pointer-bearing elements, general alias chains and the test harness remain open.

**Bulk slice support on v14.** [Bulk operations](slice.go) support `copy`, `clear` and scalar variadic append. [Overlapping sources](slice_test.go) stay live across growth and [worker cancellation](worker_slice_linux_amd64_test.go). [Length proofs](extent.go) cover short-circuit expressions, continuing edges after early returns and range snapshots. The [condition fuzzer](extent_test.go) checked 246,614 executions. Both compiler profiles passed all 2,199 checks and subtests without skips. The 49 checked workloads passed at [v1](testdata/compat/linux-amd64-v14-v1-benchmarks.json), [v2](testdata/compat/linux-amd64-v14-v2-benchmarks.json), [v3](testdata/compat/linux-amd64-v14-v3-benchmarks.json) and [v4](testdata/compat/linux-amd64-v14-v4-benchmarks.json). All 196 ordinary binaries matched stock Go. The [measurements](CHECKING.md#bulk-operations-on-slices) include the cost of process startup. Pointer-bearing slice elements and arbitrary reslicing still need separate lifetime proofs.

**Protected calls and Unicode on v14.** [Protected calls](unwind.go) can propagate selected bounds and arithmetic failures across private helpers. For [scalar results](unwindvalue.go) the caller checks a separate status before publishing the value. [Release traces](implicit_linux_amd64_test.go) cover successful and failed calls. [String range tests](runerange_test.go) exercise all byte pairs, malformed UTF-8, substring lifetimes and the stock decoder. All 47 checked workloads passed at each GOAMD64 level. Ordinary builds matched stock Go in all 188 comparisons. The optimized and debug compiler suites each passed 2,153 checks and subtests without skips. General panic propagation, deferred argument evaluation and calls embedded in larger expressions still need work.

**CPU and library support on v14.** Checked Linux/amd64 entry points support all four [GOAMD64 levels](cpu_linux_amd64_test.go). The [private table checks](table_test.go) allow scalar reads with proven bounds. [Receiver identity analysis](self.go) handles isolated records with lazy private self-links. The [dependency corpus](testdata/compat/linux-amd64-v14-tables.json) passes ten of 16 checked builds, including `container/ring.Ring.Len`. All 45 checked workloads passed on each CPU level. Ordinary builds matched stock Go in all 180 comparisons. The two compiler profiles each passed 2,124 checks and subtests without skips before the independent dead-local fix. The [recovery regression](guardinit_test.go), CPU, table, record and bounds tests passed again with that fix applied. See the [measurements and limitations](COMPATIBILITY.md#dependency-compatibility).

**Scalar channels on v14.** [Shared scalar selection](select.go) supports competing sends and receives, repeated channels, default and blocking cases. A [scheduler record](../../../../runtime/ownership_select_linux_amd64.go) covers all cases of one suspended goroutine and is removed as a unit. [Cancellation traces](select_linux_amd64_test.go) cover parked and matched workers. Competing pointer transfers, shared close rights, fair scheduling under sustained load and concurrent queue mutation remain open. The optimized and debug compiler suites each passed all 2,064 checks and subtests without skips. The [44 benchmark fixtures](testdata/compat/linux-amd64-v14-benchmarks.json) passed in both modes. All 44 ordinary binaries matched Go 1.27.5.

**Work on v13.** [String results](stringresult.go) can transfer whole snapshots or preserve the lifetime of an unchanged input. [Last-use analysis](snapshot.go) follows aliases and releases snapshots after the last enclosing statement when the pending drop order permits it. A [forward check](snapshotaudit.go) verifies releases and saved returns on the lowered control-flow graph. [Dependency selection](../noder/ownershipselect.go) retains the generic declarations needed by closed builds. The [compatibility corpus](testdata/compat/linux-amd64-v13.json) now covers nine of 16 programs, including `slices.Contains`. [String maps](../../../../runtime/ownership_stringmap_linux_amd64.go) can retain independent copies of dynamic keys. [Tests](stringkey_linux_amd64_test.go) trace release of the original string and the stored key. The optimized and debug compiler profiles each passed all 2,036 checks and subtests. After a host restart, each run resumed at the first incomplete test group. The results were reconciled against the full test inventory. The [43 benchmark fixtures](testdata/compat/linux-amd64-v13-benchmarks.json) all passed, including byte-for-byte comparison of ordinary outputs to Go 1.27.5. The [key stress test](stringkey_linux_amd64_test.go) checks 1,048,576 insertions, cancellation and release. Substring transfers, wider package coverage and sustained workloads beyond the bounded pools remain open.

**Work on v11.** The [compiler](recursion.go) accepts decreasing direct recursion. [Checked stacks](../../../../runtime/ownership_linux_amd64.go) can grow within their address reservations. [Integration tests](recursion_linux_amd64_test.go) exercise the 1 MiB cap, extension failures, deferred cleanup and borrows across calls. Mutual recursion and broader proofs of progress remain open.

**Work on v10.** [Local aggregates](aggregate.go) can hold owners in nested struct and array literals. A [conditional cleanup](replace.go) can survive an uninitialized path without making a later read legal. [Trace tests](aggregate_linux_amd64_test.go) cover partial initialization, rollback and cancellation. Whole aggregate moves, unknown indices and arbitrary recursive structures remain open.

**Scheduling on v10.** [Two-thread execution](../../../../runtime/ownership_parallel_linux_amd64.go) permits adjacent fresh workers to compute in parallel until their first channel operation. [Worker tests](parallel_linux_amd64_test.go) verify migration, release and the resource-exhaustion path. General parallel scheduling and concurrent channel operations remain open.

**Work on v9.** [Omitting unused, inert package initializers](initpure.go) makes `color.Gray.RGBA` available. [Local string snapshots](snapshot.go) own bytes copied from a slice or a concatenation. Substrings and header copies can borrow the owner's storage. [Read-only call summaries](summary.go) certify non-retaining string arguments. [Trace tests](snapshot_linux_amd64_test.go) cover release during normal and exceptional exits. Escaping dynamic strings and container storage still need a more general lifetime model.

**Work on v8.** [Nested scalar loans](reborrow_test.go) can cross branches, loops and methods with disjoint [receiver fields](receiver.go). The [linker](../../../link/internal/ld/ownership.go) measures bounded main and worker call chains independently. The [runtime](../../../../runtime/ownership_linux_amd64.go) reserves 16 KiB to 1 MiB of usable stack per goroutine with an equal guard. This resolves the previous rejection of the [preallocated 2,048-element workload](testdata/bench/stackappend/main.go). Stacks still cannot grow at runtime. Workers still share one OS thread. The broader release gates below remain open.

**Work on v7.** [Local lifetime inference](reborrow.go) uses a [control-flow graph](flow.go) to distinguish moves from loans and check slice views across growth. [Static strings](string.go), [selected arithmetic and bounds failures](bounds.go), [caller-owned closure environments](closureresult.go) and [ordered package initialization](../../../link/internal/ld/ownershipinit.go) extend the checked subset. [The liveness fuzzer](flow_test.go) compares the backward analysis with an independent forward search. Owner release insertion still uses several specialized proofs. [Local struct fields](aggregate.go) and [constant-key map entries](ownermap.go) can have independent cleanup slots. [Private scalar chains](chain.go) reuse slice storage, including [checked prefix truncation](prefix_test.go). They do not cover arbitrary recursive graphs. [Dynamic maps](pointermap.go) consume non-nil owners and lend entries under a presence guard. [Runtime tests](../../../../runtime/ownership_pointermap_linux_amd64_test.go) check slot reuse and relocation against ordinary maps. [Channel close and range](drain.go) cover shared scalar channels with a single producer. [Deferred arguments](deferowner.go) can keep a prior generation live. [Private factory failures](acquire.go) unwind before any destination is committed. [Executable dependency selection](dependency.go) preserves initializers and generic helpers and follows selected methods. [Private records](recordmethod_test.go) support scalar operations with zero links. [Seven of 16 dependency fixtures](testdata/compat/linux-amd64-v7-records.json) now run, including the empty-list check. [Method summaries](methodsummary.go) include the receiver in write-effect inference and the package fingerprint. [Integer reductions](reduction.go) eliminate selected pure recursive calls. [Worker pipelines](pipeline_test.go) have per-channel close checks and independent transfer queues. [Private send selection](staticselect.go) checks operand evaluation and commits a statically determined transfer. [Partial assignments](store.go) preserve committed stores and completed receives on a proven bounds failure. [Immutable string keys](../../../../runtime/ownership_stringmap_linux_amd64.go) use private growing tables. [Range index proofs](extent.go) use the compiler’s reassignment analysis. [Positional slice arguments](expr.go) use call-local backing storage. General drop elaboration, dynamically shaped object graphs, parallel scheduling, broad library coverage and portability remain open. The [reproducible corpus](corpus_test.go) currently covers 24 accepted language examples and ten accepted behavior examples in both checked profiles.

**Previous implementation update.** The [whole-slot assignment path](replace.go) now handles the factory loop below, simultaneous declarations, swaps and repeated destinations. The [local verifier](replaceaudit.go) checks generated transfers and releases. The [driver tests](../../../go/testdata/script/ownership.txt) cover checked run and install and an explicit error for the unsupported test harness. The measurements and capability table below describe the original design baseline. A general control-flow proof, runtime fault handling and broad runtime support remain open.

The first capability is **replacing one owned pointer in a loop** using ordinary Go syntax. This small source change forces the checker to distinguish a variable from the successive allocations it owns, preserve evaluation order, keep an old value alive while computing its replacement and release the right object on each path. The same rules will be needed for container updates, suspended calls and unwinding. Raising worker or pool limits cannot supply those rules.

[Evidence](#what-the-audited-revision-supported) · [Contract](#contract-to-freeze-before-widening-acceptance) · [First test](#the-first-end-to-end-acceptance-test) · [Compiler](#compiler-architecture) · [Runtime](#where-runtime-semantics-determine-safety) · [Delivery and release gates](#delivery-order-and-stop-conditions)

## What the audited revision supported

This section records the **v5 baseline** at [e21e6a7a](https://github.com/yaseralnajjar/go/commit/e21e6a7a6cda373becd0b70c9c0a2d842d3702f9). For the current limits, see [remaining release work](#remaining-release-work).

[Current language subset and measurements](README.md) · [Linux workflow for the audited commit](https://github.com/yaseralnajjar/go/actions/runs/49105715889)

| Requirement | Evidence to date | What remains |
| --- | --- | --- |
| Opt-in native build | [Driver](../../../go/internal/work/init.go), [dependency marking](../../../go/internal/load/pkg.go) and [linker](../../../link/internal/ld/ownership.go) enforce a distinct checked build. | Keep default builds unchanged. Run and install are covered by the [driver tests](../../../go/testdata/script/ownership.txt). The test harness and broader tooling remain open. |
| No collector dependency | Supported Linux/amd64 v1 executables use private startup, stack and allocation paths. The linker restricts reachable operations. | Account for runtime metadata, stack growth, imports, dispatch, panic paths, scheduler services and platform support as they grow. |
| Ownership and borrowing | [Typed IR checks](check.go), [write effects](effects.go) and [call summaries](summary.go) cover restricted bindings. Selected patterns receive a second [frame audit](fixedaudit.go), [local borrow check](localborrow.go) or [SSA check](../ssagen/ownershipborrow.go). | One control-flow model for arbitrary joins, repeated initialization, interior references and transfer across calls. Verification coverage currently varies by construct. |
| Deterministic release | Reverse scope drops, conditional clears, selected defers, cancellation cleanup and [local recovery](recovery.go) work. | Cross-frame unwinding, implicit panics, Goexit, named results and general defer lifetimes. Fatal termination can skip cleanup. |
| Idiomatic data | Integer and boolean values, pointer-free data, local string snapshots, restricted slices and maps, local closures, finite scalar interface dispatch and some generic calls. | Escaping strings, more scalar types, pointer-bearing aggregates, container aliasing, escaping callbacks, interface payloads, broader methods and generics. |
| Concurrency | [One scheduler thread](../../../../runtime/ownership_handoff_linux_amd64.go) with an auxiliary compute thread, up to 64 launches, up to four shared channels with 0–256 slots apiece, direct transfers and single scalar communication plus default. | General launch sites, independent channel lifetimes, shared close, competing cases, fairness, stack reuse, timers, I/O and scalable parallel execution. |
| Ecosystem | [Eight of 16 programs](testdata/compat/linux-amd64-v10.json) pass. All ordinary binaries in that experiment match official Go. | Package initialization, unsupported unused bodies, validated library boundaries and realistic applications. |
| Confidence and performance | Both local v10 integration profiles passed 1,938 checks and subtests each without skips. The [benchmark executable comparison](testdata/compat/linux-amd64-v10-benchmarks.json) covers all 39 v10 fixtures. | Whole-program safety evidence, systematic fault injection, concurrency models and sustained service measurements. The tagged race tests run under the ordinary test runtime. |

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

The [checked call path](unwind.go) now handles an explicit panic crossing direct, private, resultless helper calls. The compiler represents the exceptional exit as an ordinary branch in each caller. This keeps owners live through their last defer and makes the release visible to SSA. A helper may report only whether a panic escaped. Its signature is private and cannot enter export data. [Trace tests](unwind_linux_amd64_test.go) check the order of releases across frames and during a worker handoff. This approach requires a proven handler and excludes implicit runtime failures, panic payload inspection and unwinding out of deferred calls.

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

The compiler accepted three of the [original 16 examples](https://github.com/yaseralnajjar/go/blob/e21e6a7a6cda373becd0b70c9c0a2d842d3702f9/src/cmd/compile/internal/ownership/testdata/compat/measure.py) on v5. The [v103 rerun](testdata/compat/linux-amd64-v103-original.json) passed 15. The dependency graph of `uuid.MustParse` remains unsupported. Keep those inputs separate from the [expanded suite](COMPATIBILITY.md#dependency-compatibility) so changes in test coverage remain visible.

| Original investigations | Scope of the examples and follow-up tests |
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
