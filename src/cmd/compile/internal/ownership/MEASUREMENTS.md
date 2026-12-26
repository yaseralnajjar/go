# Performance and regression tests

[Ownership mode](README.md) · [Compatibility](COMPATIBILITY.md) · [Implementation history](ROADMAP.md#implementation-history)

Measurements refer to the revision identified by each linked result file. Older tables use different workloads and sampling methods. Compare toolchains within a run.

## Mixed descriptor waits

The [workload](testdata/bench/mixedpoll/main.go) parks 64 workers on distinct epoll instances while main blocks on a socket read. Two workers exchange 16,000 channel messages before registering a writable descriptor with each epoll instance. Main checks the number of successful wakes. Measurements include startup and shutdown. Throughput counts channel messages per second over the whole process lifetime.

Run from this directory on Linux AMD64 with the fork and stock Go 1.27.5.

```sh
GOMAXPROCS=1 python3 testdata/bench/measure.py "$GOROOT/bin/go" --stock-go "$STOCK/bin/go" --workload mixedpoll --samples 15
```

[Results](testdata/bench/results/linux-amd64-mixedpoll.json) on a shared AMD EPYC 9V74 host, with the scheduler changes based on `d2338691`. Values are medians except for the p95 column.

| Mode | Wall ms | p95 ms | CPU ms | Messages/s | Peak RSS KiB | Compiler ms | Compiler peak KiB | Linker ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 46.65 | 73.06 | 15.16 | 342,954 | 2,820 | 22.98 | 23,088 | 112.16 |
| Ordinary | 48.12 | 158.55 | 15.95 | 332,483 | 2,816 | 20.40 | 24,124 | 107.19 |
| Ownership | 24.67 | 31.09 | 10.54 | 648,453 | 496 | 20.90 | 26,908 | 42.73 |

Ownership used more compiler memory. The compiler time intervals overlap. Stock and ordinary executables were identical with paths trimmed. Their timing spread illustrates the host variability, especially in the tail with just 15 samples. The program exercises the syscall interface directly. It does not measure the Go network stack, sustained server traffic or service latency.

## Packing descriptor interests

The [runtime benchmark](../../../../runtime/ownership_readiness_linux_amd64_test.go) measures construction of a poll vector from private select masks. It excludes kernel time and dispatch. Run from the source tree with the matching toolchain.

```sh
GOMAXPROCS=1 go test -tags=goownership -run '^$' -bench '^BenchmarkOwnershipPollPack$' -benchmem -benchtime=130ms -count=5 runtime
```

The table compares the scheduler at `a438644c` with the packed prefix union, on Linux AMD64 (AMD EPYC 9V74). Both builds used the same benchmark. Five alternating runs gave the following medians in nanoseconds per vector. Neither build allocated on the heap in the benchmark.

| Input | Before | With union | Change |
| --- | ---: | ---: | ---: |
| single | 12.07 | 15.57 | +29.0% |
| sparse | 54.14 | 36.41 | -32.7% |
| disjoint | 8,835.00 | 5,792.00 | -34.4% |
| shared | 155,143.00 | 65,715.00 | -57.6% |
| dense | 18,837.00 | 18,274.00 | -3.0% |
| overlap | 2,634,695.00 | 66,470.00 | -97.5% |

The single case requests one descriptor with a width of one. Sparse and dense use one caller at width 1,024 with one and 1,024 bits respectively. The other cases have 128 callers rotating through three event classes. Disjoint uses one descriptor per caller, shared uses every sixteenth descriptor with shifting offsets, and overlap requests every descriptor.

The extra bitmap work costs about 3.5 ns for a single descriptor. Bypassing the union for one-bit words increased that case from 15.75 to 25.97 ns in a separate comparison against the original code. Keeping a single rule also bounds repeated sparse lookups. These timings came from a shared host. Repeat on an idle release machine before drawing conclusions about small differences or end-to-end service performance.

## Concurrent TCP echo

The [default server](testdata/tcpbench/workers.go) starts four accepting workers on one IPv4 loopback listener. Each accepts 256 connections, validates the peer port against a second kernel query and echoes the stream through a 4,097-byte buffer. The [driver](testdata/tcpbench/measure.py) uses eight client threads and verifies all 12,092,160 bytes per process, including empty requests and writes crossing the buffer boundary. It compares ordinary executable hashes with stock Go and checks the ownership entry point and selected GC symbols. Run it on Linux/amd64 with absolute paths to built trees in `GOROOT` and `STOCK`.

```sh
python3 testdata/tcpbench/measure.py > tcp.jsonl
```

The compiler at cdde2848 and stock Go 1.27.5 ran on an AMD EPYC 9V74 with a four-CPU quota and GOMAXPROCS=4. The ordinary and stock binaries were byte-identical. All profiles completed nine runs in randomized order, for 36,864 connections overall. Each column gives the median of nine process results except RSS, which shows the range across seven samples per run. CPU includes startup and shutdown. Latency includes connect, transfer and EOF. Throughput includes client scheduling and between-batch sampling. The client shares the host with the server.

| Profile | Server CPU ms | Connections/s | p50 ms | p95 ms | Sampled RSS KiB |
| --- | ---: | ---: | ---: | ---: | ---: |
| Stock | 72.48 | 5,516 | 1.220 | 2.555 | 1,884–2,112 |
| Ordinary | 74.59 | 5,447 | 1.197 | 2.490 | 1,892–2,072 |
| Ownership | 165.90 | 4,831 | 1.310 | 2.790 | 204–208 |
| Ownership with -N -l | 171.95 | 5,178 | 1.290 | 2.794 | 212–216 |

The checked server retained four descriptors at every sample. RSS sampling can miss transient peaks. A separate syscall trace recorded 21,547 futex calls in the optimized checked process and 552 in the ordinary process for the same 1,024 accepts. Tracing changes scheduling, so these counts locate a cost to investigate without assigning a fraction of untraced time to it.

An earlier version of this workload also compared immediate helper parking with one, two, four, eight or sixteen rounds of bounded spinning after a descriptor completion. All five alternatives increased median CPU time over ten randomized trials per policy. Idle helpers still park immediately.

### Idle processor handoff

The [descriptor pool](RUNTIME.md#borrowing-the-idle-p) now lets a worker keep its thread across consecutive calls when it can borrow the idle P. A comparison with 822b55f6 used the same hardware and workload as above. The driver shuffled the two revisions in optimized and debug builds in each of eleven rounds (45,056 connections). Rebuild each server with `CGO_ENABLED=0 go build -ownership -trimpath -ldflags=-buildid=`, adding `-gcflags='all=-N -l'` for debug. Use the driver's `sample` function for each executable.

| Ownership build | Server CPU ms | Connections/s | p50 ms | p95 ms |
| --- | ---: | ---: | ---: | ---: |
| 822b55f6 | 148.84 | 5,183 | 1.288 | 2.566 |
| With handoff | 48.47 | 5,506 | 1.229 | 2.473 |
| 822b55f6 with -N -l | 159.21 | 5,083 | 1.325 | 2.743 |
| With handoff and -N -l | 48.05 | 5,830 | 1.188 | 2.332 |

Separate optimized traces recorded 21,771 and 5,504 futex calls respectively. Both created four threads and completed 1,024 accepts. With GOMAXPROCS set to 1, 2 and 8 the driver also verified every byte in both new profiles and the optimized baseline.

A fresh nine-round comparison using the command above gave these results. The stock and ordinary binaries matched byte for byte.

| Profile | Server CPU ms | Connections/s | p50 ms | p95 ms | Sampled RSS KiB |
| --- | ---: | ---: | ---: | ---: | ---: |
| Stock | 73.91 | 5,637 | 1.216 | 2.421 | 1,892–2,080 |
| Ordinary | 78.13 | 5,604 | 1.153 | 2.439 | 1,872–2,092 |
| Ownership | 46.77 | 5,816 | 1.161 | 2.228 | 204–208 |
| Ownership with -N -l | 51.75 | 5,871 | 1.149 | 2.271 | 216–220 |

These medians describe one local workload. The stock and ordinary timings illustrate run-to-run variation even with identical code. Each blocked worker still occupies a thread. Scaling to large idle connection sets, deadlines, backpressure and competition from runnable computation remain open.

### TCP echo with deadlines

The current [server](testdata/tcpbench/main.go) also arms a ten-second timeout for each worker result. Run the same driver as above. Earlier measurements used the [server without deadlines](https://github.com/yaseralnajjar/go/blob/006ef130/src/cmd/compile/internal/ownership/testdata/tcpbench/main.go). To compare the handoff policy, use the current server with both toolchains. The previous scheduler and linker are at 006ef130.

Two randomized series of nine and twelve rounds ran the same five profiles on Linux/amd64 with GOMAXPROCS=4. Each completed 1,024 connections per round. All responses and byte counts matched. Ordinary and stock executables were identical with paths trimmed and the build ID omitted. These are medians over all 21 rounds except for the sampled RSS range.

| Profile | Server CPU ms | Connections/s | p50 ms | p95 ms | RSS KiB |
| --- | ---: | ---: | ---: | ---: | ---: |
| Stock | 72.80 | 5,508 | 1.243 | 2.510 | 2,048–2,232 |
| Ordinary | 74.30 | 5,323 | 1.271 | 2.600 | 2,056–2,228 |
| Ownership at 006ef130 | 171.14 | 4,969 | 1.330 | 2.696 | 224–228 |
| Ownership with recall | 50.30 | 5,384 | 1.271 | 2.464 | 224–228 |
| Ownership with recall and -N -l | 51.99 | 5,530 | 1.256 | 2.396 | 224–228 |

The median paired CPU change was −70.8% against the previous scheduler and −32.8% against stock. Throughput varied. In the first series the checked and stock medians were 4,947 and 5,390 connections/s. In the second they were 5,515 and 5,521.5. Resampling the 21 paired percentage changes 10,000 times gave a 95% percentile interval of −6.3% to +5.9% for the median throughput change against stock. This leaves the throughput comparison unresolved.

A separate run verified all 1,024 connections at each combination of GOAMD64 v1 through v4 and GOMAXPROCS 1, 2, 4 and 8 on the same server host. These runs tested correctness. They do not establish speed on different CPUs.

Separate traces recorded 22,248 futex calls before recall and 20,149 after. Both runs created four threads. Tracing changes the timing of the handoff. The [continuation test](workerfile_linux_amd64_test.go) checks thread reuse directly. Each blocked worker still needs an M. The timeout bounds the wait for a result and does not cancel an individual socket operation.

### Repeated worker groups

Use `--groups` to run the same 1,024 requests in 32 successive groups of four workers. Each worker serves eight connections. Two launch sites share the listener. Each updates its own counters under a common lock. The [server](testdata/tcpbench/groups.go) checks the exact completion totals after each wait, before reusing worker positions and captures.

```sh
python3 testdata/tcpbench/measure.py --groups --frames --rebuild --seed 596 --rounds 21
```

Omit `--frames` for raw echo or use `--decode` for the recursive decoder. Compare the same mode across toolchains. The default server includes timed result receives. The grouped server uses a private completion channel and the client enforces timeouts. A comparison between these servers would change both the number of launches and the completion protocol.

### Owned reports across joins

Run `python3 testdata/tcpbench/measure.py --frames --queued --rebuild` with `GOROOT` pointing at this build and `STOCK` at the matching release. The [service](testdata/tcpbench/queued.go) varies the split of four workers between two launch sites over 32 rounds. It samples a counter in a cyclic graph under the workers’ mutex, checks it after each wait and keeps 128 individual reports in a channel until the last join. The final drain independently checks the count and decoded total. The TCP client checks the echoed bytes. Keep these results separate from `--groups`, which consumes each round's counters immediately.

The current workload shares a shifted slice of counters through two aliases. The first range takes a one-element view with a variable start and an explicit capacity limit through the reader's previous link. It saves the element address before launch. The second takes an address through the writer inside the worker. During each round the parent scans all four counters under the same lock, checks monotonicity and bounds the last sample by the independent queue total. After the final join, rotating the reader must preserve access to the original counters through the new link. With `--frames` each worker copies between the borrowed and owned fields of a generic batch through imported accessors. The decoder stores one result through a pointer and returns another pair through a tuple assignment.

At `a0b038bf`, the launch site computed a slice bound for each worker. The parent still read only one progress counter. Across 21 Linux AMD64 trials with `--frames --queued --rebuild --rounds 21` and `GOMAXPROCS=2`, median server CPU was 580.04 ms for stock and 140.78 ms for ownership. Median throughput was 2,256 and 3,188 calls/s, respectively. The median paired throughput change was +44.1% (central 95% bootstrap interval +26.9% to +72.5%). The median paired p99 latency change was −37.2% (−46.9% to −9.9%). Median rebuild time was 162.41 ms for stock, 170.00 ms for ordinary and 123.61 ms for ownership. The ordinary and stock executable hashes agreed in all pairs. Compiler checks shared the host. This run cannot establish a general speedup or settle the ordinary compilation cost.

At `3808900e`, the parent sampled a live counter under the guard and both launch sites still used constant slice bounds. The same command with `--rounds 21` and `GOMAXPROCS=2` gave the following Linux AMD64 medians. Other compiler tests shared the host. Each trial checked 1,024 connections and the decoded total. Stock and ordinary executables matched byte for byte in every pair.

| Measure | Stock | Ordinary | Ownership | Ownership with `-N -l` |
| --- | ---: | ---: | ---: | ---: |
| Server CPU (ms) | 560.14 | 563.72 | 141.74 | 245.84 |
| Maximum sampled RSS (KiB) | 10,280 | 10,100 | 268 | 288 |
| Calls/s | 2,425 | 2,408 | 3,134 | 3,152 |
| p50 (ms) | 2.341 | 2.338 | 1.766 | 1.868 |
| p95 (ms) | 7.302 | 7.213 | 5.335 | 5.331 |
| p99 (ms) | 10.517 | 10.232 | 7.797 | 7.516 |
| Rebuild (ms) | 162.654 | 163.815 | 109.672 | 113.608 |
| Executable (bytes) | 1,994,783 | 1,994,783 | 273,231 | 285,831 |

The median paired change in throughput was +38.6% (central 95% bootstrap interval +1.7% to +54.8%). For p99 latency it was −33.4% (−38.2% to +34.4%). The latter remains inconclusive. The intervals use 4,000 resamples of paired trials with replacement. These results apply to this workload on this host. Remeasure when changing the schedule or the views.

At `7175f32e`, before the parent sampled live progress, `--frames --queued --rebuild --rounds 21` on Linux AMD64 with `GOMAXPROCS=2` produced the following medians. Each trial served 1,024 connections, echoed 12,092,160 bytes and reported 30,188,160 decoded units. Ordinary and stock executables were identical. The last column gives the median paired change from stock to optimized ownership, with a central 95% interval from 4,000 resamples of the 21 pairs. Regression tests shared the host. The memory row uses the largest of seven RSS samples per trial and can miss brief peaks.

| Metric | Stock | Ordinary | Ownership | Debug ownership | Paired change (interval) |
| --- | ---: | ---: | ---: | ---: | ---: |
| Server CPU (ms) | 590.60 | 589.30 | 140.01 | 240.42 | −75.9% (−78.0 to −74.5%) |
| Sampled RSS (KiB) | 10,268 | 10,112 | 272 | 288 | −97.4% (−97.4 to −97.3%) |
| Connections/s | 2,243 | 2,385 | 3,281 | 3,171 | +48.7% (+35.6 to +58.3%) |
| p50 (ms) | 2.464 | 2.349 | 1.751 | 1.846 | −26.2% (−33.9 to −22.8%) |
| p95 (ms) | 7.352 | 7.325 | 4.874 | 5.276 | −37.0% (−41.9 to −25.9%) |
| p99 (ms) | 11.716 | 10.643 | 7.255 | 7.563 | −36.5% (−49.2 to −29.3%) |
| Warm build (ms) | 166.17 | 170.42 | 115.31 | 117.90 | −25.2% (−30.9 to −21.6%) |

This measures the entire restricted service, including differences in runtime and dependency selection. It cannot isolate the cost of element borrowing or predict results for a server built with `net/http`.

At `3bb2d30c`, 21 randomized blocks used eight loopback clients and `GOMAXPROCS=4` on Linux AMD64. Each trial echoed 12,092,160 bytes over 1,024 connections and reported 30,188,160 decoded units. Stock and ordinary builds produced identical executables. Each row gives profile medians and the median of the paired changes relative to stock. The interval is the central 95% of 4,000 bootstrap samples of the paired median.

| Measure | Stock | Ordinary | Ownership | Ownership debug | Paired change |
| --- | ---: | ---: | ---: | ---: | ---: |
| Warm build (ms) | 130.68 | 137.14 | 86.82 | 94.44 | −30.6% [−37.0, −26.2] |
| Server CPU (ms) | 548.67 | 545.93 | 133.01 | 228.37 | −75.5% [−78.0, −74.5] |
| Connections/s | 2,908 | 2,977 | 3,753 | 3,782 | +27.1% [+23.6, +47.1] |
| Median latency (ms) | 1.990 | 1.936 | 1.692 | 1.719 | −13.8% [−16.5, −8.1] |
| p95 latency (ms) | 5.563 | 5.784 | 3.753 | 4.120 | −34.7% [−47.0, −32.9] |
| p99 latency (ms) | 8.231 | 9.090 | 5.221 | 5.945 | −46.1% [−55.5, −33.2] |
| Largest sampled RSS (KiB) | 10,468 | 10,388 | 260 | 276 | −97.5% [−97.6, −97.5] |

RSS sampling after each 128 connections can miss short peaks. CPU covers the server process only. These figures include differences in the linked library and scheduler. They cannot isolate the contribution of memory management or predict application performance on other machines.


### Concurrent returns from blocking calls

Run `python3 testdata/tcpbench/measure.py --frames --rebuild --seed 593 --rounds 21` with GOROOT and STOCK set as above. Four workers serve eight loopback clients on four processors. For every read the [frame constructor](testdata/tcpbench/frame/batch.go) takes a borrowed input and a size, then returns the input beside a fresh output buffer and counter. Two generic traversals of the output must agree on its decoded size. Each build served 1,024 connections, echoed 12,092,160 bytes and reported 30,188,160 decoded units per round. The client checked every response against its request.

The following Linux/amd64 v1 measurements used the compiler and runtime at `6314bf92` and stock Go 1.27.5. The ordinary and stock executables were byte-identical. Server CPU excludes the clients. RSS is the largest of seven samples per process and can miss short peaks. Build time measures a warm build after removing the output file, with a separate cache for stock. It does not measure a clean toolchain build.

| Metric | Stock | Ordinary | Ownership | Ownership -N -l | Paired change vs stock (95% interval) |
| --- | ---: | ---: | ---: | ---: | ---: |
| Server CPU ms | 381.12 | 383.95 | 123.79 | 216.52 | −67.5% (−68.5 to −66.6) |
| Connections/s | 3,667 | 3,670 | 3,921 | 4,229 | +6.7% (+1.2 to +13.8) |
| p50 ms | 1.518 | 1.519 | 1.620 | 1.520 | +4.5% (+2.1 to +9.0) |
| p95 ms | 4.621 | 4.636 | 3.533 | 3.654 | −19.4% (−27.6 to −12.1) |
| p99 ms | 6.570 | 7.039 | 5.190 | 5.012 | −18.9% (−32.3 to −8.7) |
| Sampled RSS KiB | 7,572 | 7,772 | 248 | 256 | −96.8% (−96.9 to −96.7) |
| Warm build ms | 124.53 | 118.83 | 89.21 | 89.89 | −31.5% (−44.4 to −19.3) |

Columns show medians. The last column uses the median of 21 within-round percentage changes for optimized ownership against stock. The measurement driver used Python seed 593, shuffled build and execution order independently and resampled the paired changes 4,000 times. The harness checks that rebuilt executables match their warmup hashes. It reuses each executable when run without `--rebuild`. In separate syscall traces of the same optimized and debug executables, each released six mappings, closed 1,025 sockets and joined four helpers. Both ownership profiles also served the same stream with 1, 8 and 24 clients at GOMAXPROCS 1, 2, 4, 8 and 10000. The server still has four workers. These observations cover one workload.

To isolate the scheduler change, an earlier version of this service used a constant output size so that both compilers accepted it. Against `354ddf67`, concurrent descriptor returns reduced median paired CPU by 29.1% and p50 by 10.8% across 21 shuffled rounds. Throughput rose 12.6%. The p99 interval included zero. With no decoding, CPU fell 10.0% and the latency and throughput intervals included zero. The frame workload above still shows a p50 regression against stock. Measure time waiting for peer parks and the distribution of small requests separately before attributing the difference to the scheduler.

### Recursive TCP decoding

Run `python3 testdata/tcpbench/measure.py --decode` with the same two toolchains. The [decoder](testdata/tcpbench/codec/run.go) counts one to four repetitions of each six-bit symbol according to the two low bits. It borrows the received slice from the worker, resets a counter on each shorter suffix and returns before the worker writes the echo. The clients check the echo byte for byte and compute the expanded length using a translation table. Each process handled 1,024 connections, read 12,092,160 bytes and reported 30,188,160 symbols. The ordinary and stock binaries had identical hashes.

The [frame reuse pass](tail.go) converts both recursive calls into jumps after checking the component's decreasing measures. The benchmark checks that neither ownership build links the recursive stack helper. Reproduce the longer comparison with `python3 testdata/tcpbench/measure.py --decode --rounds=39`. Each round executes all four profiles once in randomized order with four logical processors. CPU and system time refer to the server. Latency covers a complete connection as observed by the client. Entries are medians across processes, except for the largest observed RSS across seven samples per process. Samples taken after groups of 128 connections can miss peaks.

| Build | CPU ms | System ms | Connections/s | p50 ms | p95 ms | p99 ms | Minor faults | Sampled RSS KiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock Go 1.27.5 | 380.70 | 107.61 | 3,603 | 1.644 | 4.689 | 6.894 | 1,738 | 8,828 |
| Ordinary | 392.15 | 102.99 | 3,425 | 1.694 | 4.913 | 7.370 | 1,712 | 8,892 |
| Ownership | 155.24 | 100.55 | 3,504 | 1.848 | 3.946 | 5.850 | 32 | 212 |
| Ownership with -N -l | 255.97 | 126.89 | 3,403 | 1.829 | 4.399 | 5.903 | 32 | 220 |

For each metric, divide each ownership observation by the stock observation in the same round and subtract one. The median paired CPU change was −59.2% (95% bootstrap interval −60.5% to −57.6%). Throughput was inconclusive at −0.2% (−2.6% to +4.0%). The median paired p50 increased by 12.8% (+9.4% to +17.6%), while p95 decreased by 14.9% and p99 by 21.3%. Each interval uses 20,000 resamples of 39 paired changes with replacement, Python `random.Random(591).choices` and the 2.5th and 97.5th percentiles of the medians. An earlier nine-round run had a wide throughput interval (−52.5% to +85.3%). Both runs included outliers. Even the byte-identical ordinary and stock executables had a 4.3% paired p50 difference in the longer run. Investigate dispatch and queueing under controlled client load before attributing the latency gap to any one cause.

#### Parallel recursive work

The [compute workload](testdata/tcpbench/compute/main.go) isolates four concurrent calls to the same generic decoder without socket waits. Each worker allocates a private 4 MiB slice and sets its first byte to the worker index. A successful process prints `pass` after checking the sum of the four decoded lengths. From `testdata/tcpbench`, build `./compute` with `go build -ownership -o /tmp/decode ./compute`. Compare compilers from before and after [scheduling recursive work](compute.go) on this same source. Both compilers reuse the recursive frame.

The comparison used 25 rounds of the four configurations in shuffled order (Python seed 592). Times are medians in milliseconds for a whole process, including startup. The baseline compiler used the sources at `aebf459d`.

| GOMAXPROCS | Baseline wall | Scheduled wall | Baseline CPU | Scheduled CPU |
| ---: | ---: | ---: | ---: | ---: |
| 1 | 44.97 | 45.16 | 44.60 | 44.77 |
| 4 | 44.12 | 16.55 | 43.73 | 52.96 |

With four processors the median paired wall time fell 65.9% (95% bootstrap interval 57.7% to 68.2% lower). CPU use rose 21.2% (8.6% to 28.6% higher). With one processor the wall and CPU intervals both include zero. The intervals use the same paired procedure as the TCP run with seed 592 and 25 observations per resample. This measures the cost of running workers in parallel on large inputs. The ordinary TCP service reads at most 4,097 bytes at once, far below the threshold for a single decode.

#### Before frame reuse

The earlier Linux/amd64 run at `a4008fac` used four logical processors and nine rounds in randomized order. Entries are medians, except the last column, which gives the largest observed RSS across seven samples per process. Sampling after each group of 128 completed connections can miss short peaks.

| Build | CPU ms | System ms | Connections/s | p50 ms | p95 ms | Minor faults | Sampled RSS KiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock Go 1.27.5 | 367.00 | 87.44 | 3,694 | 1.560 | 4.560 | 1,736 | 8,436 |
| Ordinary | 359.24 | 80.91 | 3,728 | 1.575 | 4.258 | 1,737 | 8,824 |
| Ownership | 671.93 | 250.23 | 1,720 | 3.380 | 9.308 | 816 | 3,348 |
| Ownership with -N -l | 2,516.14 | 1,785.89 | 425 | 12.012 | 37.575 | 1,206,840 | 364 |

The initial implementation discarded protected pages immediately at every descriptor wait. In five paired diagnostic trials, [bounded lazy release](RUNTIME.md#returning-unused-stack-pages) reduced median minor faults from 549,153 to 816 and median system CPU from 1,003 to 298 ms. Median throughput rose from 843 to 1,488 connections/s. Maximum sampled RSS rose from 368 to 3,348 KiB. A 1 MiB limit still produced 548,029 median faults. The selected limit covers one doubling of the minimum recursive reservation. Larger stacks still use immediate discard. Debug execution repeatedly exceeded the limit. Even with fewer faults the optimized build used 83% more CPU than stock in the nine-round run. Stack protection and repeated growth still matter for programs with live frame borrows or pending cleanup.

## Timer latency under compute load

The [workload](testdata/bench/quantum/main.go) starts four workers after a pipe handshake. Each sums a permutation of 67,108,864 integers while main requests sixteen one-millisecond sleeps. The [driver](testdata/bench/quantum/measure.py) checks the total and measures the intervals between output markers, including scheduling and pipe delivery. The first interval includes worker launch. Set `GOROOT` to the built fork and `STOCK` to the stock tree, both absolute paths.

```sh
python3 testdata/bench/quantum/measure.py > timing.jsonl
```

On Linux/amd64 with Go 1.27.5 and an AMD EPYC 9V74, each profile ran thirteen times after one warmup, in randomized order. Wall time starts at the handshake. CPU includes process startup. RSS is the largest sample at a marker in each run. The table reports process medians and nearest-rank percentiles across 208 intervals per row.

| GOMAXPROCS | Build | Wall ms | CPU ms | RSS KiB | Interval p50 ms | p95 ms | p99 ms |
| ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | Stock | 175.13 | 173.02 | 1,676 | 12.47 | 20.31 | 22.04 |
| 1 | Ordinary fork | 176.72 | 176.61 | 1,676 | 14.21 | 20.39 | 21.77 |
| 1 | Ownership | 160.07 | 162.64 | 168 | 3.76 | 5.19 | 6.47 |
| 1 | Ownership with -N -l | 571.23 | 567.78 | 168 | 10.76 | 13.90 | 21.56 |
| 4 | Stock | 75.24 | 247.08 | 1,860 | 1.11 | 20.15 | 20.48 |
| 4 | Ordinary fork | 72.10 | 227.22 | 1,868 | 1.11 | 20.15 | 20.44 |
| 4 | Ownership | 53.60 | 193.95 | 180 | 2.46 | 2.77 | 3.69 |
| 4 | Ownership with -N -l | 260.55 | 849.15 | 180 | 8.19 | 8.45 | 9.48 |

The optimized ownership program reduced the long intervals on both processor budgets. Its median interval on four processors was more than twice the stock median. The scheduler checks timers between batches, and newly ready timers enter the runnable queue behind earlier work. The iteration budget cannot guarantee a wakeup time. Slower debug iterations also make each time slice longer. RSS samples can miss peaks. Vary the iteration budget and measure mixed service loads before using this comparison to select a release configuration.

## Conditional worker trees

On Linux/amd64 with an AMD EPYC 9V74 and `GOMAXPROCS=4`, two roots checked four launch bits each. A Python peer selected each of the 256 subsets once. Each process joined 1,024 loopback connections and checked the payloads and counters after every batch. Each client allocated a 131,073-byte buffer and echoed 16 KiB. A separate functional run varied the number of roots and included empty payloads.

These are medians across sixteen rounds with balanced build order after one warmup per build. CPU includes only the Go child. Wall time and batch latency include the peer. RSS is the maximum of sixteen samples in each run and may miss peaks.

| Go 1.27.5 build | Connections/s | CPU ms | Wall ms | Batch p50 ms | Batch p95 ms | RSS KiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 5,307 | 152 | 193 | 0.536 | 1.114 | 7,176 |
| Ordinary fork | 5,698 | 152 | 180 | 0.523 | 1.049 | 7,222 |
| Ownership | 4,949 | 237 | 207 | 0.712 | 1.155 | 228 |
| Ownership with -N -l | 5,286 | 226 | 194 | 0.676 | 1.076 | 236 |

Optimized ownership used more CPU than stock in all sixteen rounds. The median paired CPU increase was 50.6%. In separate traces, ownership issued 29,869 futex calls and 1,546 mmap calls against 3,680 and 32 in stock Go. The [scheduler](RUNTIME.md#file-descriptor-io) hands blocking calls to helper threads. The buffer exceeds the pooled allocation limit. The traces identify work to investigate but cannot apportion the CPU difference.

In a separate comparison with fixed groups and 1,536 connections, ownership used less CPU than 2999d6e1 in eight of sixteen rounds. The median paired changes were −1.0% CPU, +1.7% wall time and +4.2% batch p95. Neither comparison establishes a general speedup.

## Sharing helpers across compute and descriptor jobs

On Linux/amd64 with an AMD EPYC 9V74 and `GOMAXPROCS=4`, two joined root workers each launched four TCP clients for each of 256 batches. Clients exchanged either zero or 16 KiB with a local Python peer, covering every subset of eight active payloads once. Each process verified 2,048 connections and the joined counters. The [scheduler](RUNTIME.md#parallel-computation-and-communication) can now lend idle compute helpers to worker descriptor calls.

After one warmup per build, sixteen rounds varied the order of the four builds. The table gives medians across processes. CPU includes only the Go child. Wall time and batch latency include the peer. RSS and thread counts are the largest of sixteen observations per process and can miss short peaks.

| Go 1.27.5 build | Connections/s | CPU ms | Wall ms | Batch p50 ms | Batch p95 ms | RSS KiB | Threads |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 8,918 | 226 | 230 | 0.760 | 1.335 | 7,274 | 14 |
| Ownership b7be2391 | 6,688 | 449 | 306 | 1.120 | 1.581 | 276 | 7 |
| Ownership with shared helpers | 8,070 | 390 | 254 | 0.953 | 1.333 | 252 | 8 |
| Shared helpers with -N -l | 7,691 | 386 | 266 | 0.941 | 1.423 | 264 | 9 |

Against b7be2391 the optimized build used less CPU in 13 of 16 rounds, with a median paired reduction of 10.9%. A separate syscall trace saw 409 clone calls fall to 103, while futex calls changed from 51,733 to 51,543. Keeping helpers alive reduced thread creation but still required a handoff for each blocking call. CPU remained about 72% above stock. These local observations do not establish a release budget or a general speedup.

The first comparison stopped during the stock run in round ten when the peer timed out accepting a connection. Its cause remains unresolved. The table uses a complete rerun with distinct listener ports outside the client ephemeral range.

## Shared counter groups

The [shards workload](testdata/bench/shards/main.go) selects a group from a 32 KiB record and updates it under a mutex. Each of four phases publishes the record, launches eight workers, joins them and checks the counts. The workers perform a total of 32,768 locked updates. The compiler copies the entire record at both boundaries of each phase. This benchmark includes that cost.

On Linux/amd64 with Go 1.27.5 and an AMD EPYC 9V74, the [driver](testdata/bench/measure.py) ran 21 timing samples and separate memory samples per mode. Set STOCK to an unmodified Go installation and GOROOT to the fork.

```sh
GOMAXPROCS=2 CGO_ENABLED=0 taskset -c 0,1 python3 testdata/bench/measure.py "$GOROOT/bin/go" --stock-go "$STOCK/bin/go" --workload shards --sampler-cpu 3 --samples 21
```

| Mode | Compile ms | Compiler peak KiB | Link ms | Process ms | Process p95 ms | CPU ms | Updates/s | Process peak KiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 10.75 | 19,920 | 61.19 | 17.14 | 26.78 | 23.31 | 1,911,909 | 1,840 |
| Ordinary | 10.09 | 20,784 | 62.26 | 17.56 | 24.14 | 23.68 | 1,866,447 | 1,844 |
| Ownership | 9.90 | 23,372 | 28.57 | 11.87 | 23.77 | 21.63 | 2,760,718 | 200 |

Stock and ordinary executable hashes matched. The 95% intervals for median process time overlapped across stock (13.31–21.29 ms), ordinary (13.17–21.91 ms) and ownership (11.32–19.80 ms). The timing differences remain uncertain. Peak compiler RSS increased in both fork modes. The median anonymous portion at peak was 3,744 KiB for stock, 3,760 KiB for ordinary and 3,788 KiB for ownership. Other resident pages accounted for most of the difference. RSS sampling can miss peaks. These results do not establish a general performance improvement.

### Separate guards in a counter matrix

To exercise [nested index projections](indexname.go), repeat the shards measurement above in a scratch copy with one change to the loop. Declare `var mu, total sync.Mutex` and split the two field updates between them. Keep the same group selector, explicit worker join and checks of every row. One update still means one pair of field changes.

```go
mu.Lock()
g[j&63].hits++
mu.Unlock()
total.Lock()
g[j&63].total += id + 1
total.Unlock()
```

The following Linux/amd64 measurements on an AMD EPYC 9V74 used Go 1.27.5 and 31 samples per profile. Times are medians except where indicated. Memory was sampled separately.

| Mode | Compile ms | Compiler peak KiB | Link ms | Process ms | Process p95 ms | CPU ms | Updates/s | Process peak KiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 12.55 | 20,084 | 71.56 | 30.62 | 37.36 | 37.15 | 1,070,040 | 1,852 |
| Ordinary | 12.09 | 20,944 | 77.04 | 30.67 | 36.51 | 55.49 | 1,068,567 | 1,856 |
| Ownership | 11.97 | 23,396 | 37.71 | 20.17 | 25.99 | 37.44 | 1,624,355 | 200 |

An earlier 21-sample run measured median process times of 29.77, 30.16 and 19.94 ms respectively. Ownership compilation used more resident memory in both runs. The 31-sample run measured 3,800 KiB of anonymous pages at peak for ownership and 3,894 KiB for stock. The increase was in other resident pages.

Both comparison runs produced identical trimmed executables for stock and ordinary Go. Their reported CPU times differed enough to warrant a separate check. Running the executables alone in 60 randomly ordered pairs gave medians of 45.60 and 43.03 ms CPU. Repeating the protocol with the same path for both labels gave 42.96 and 42.40 ms. Process scheduling and surrounding build activity can affect these measurements. They provide no evidence of a general CPU saving or an ordinary code generation regression.

## Work sized after a receive

The [inputwork benchmark](testdata/bench/inputwork/main.go) passes four owned jobs through a channel. Each worker reads its iteration count from the job and calls a helper. The final reduction checks all 64 million additions and the original seeds. On Linux/amd64 with Go 1.27.5 and ownership format 183, the [driver](testdata/bench/measure.py) ran 21 timing and 21 memory samples per mode on an AMD EPYC 9V74. Use CPUs 0 and 1 for the programs and CPU 3 for the memory sampler.

```sh
GOMAXPROCS=2 CGO_ENABLED=0 taskset -c 0,1 python3 testdata/bench/measure.py "$GOROOT/bin/go" --stock-go "$STOCK/bin/go" --workload inputwork --sampler-cpu 3 --samples 21
```

| Mode | Compile ms | Compiler peak KiB | Link ms | Process ms | Process p95 ms | CPU ms | Billion additions/s | Process peak KiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Stock | 10.53 | 18,880 | 66.97 | 19.93 | 24.20 | 27.55 | 3.21 | 1,760 |
| Ordinary | 8.71 | 19,732 | 63.24 | 19.93 | 22.08 | 23.69 | 3.21 | 1,760 |
| Ownership | 9.72 | 22,572 | 32.45 | 13.25 | 19.04 | 23.27 | 4.83 | 140 |

Stock and ordinary executables had identical hashes. The 95% intervals for median process time overlap (13.35–20.52 ms for stock and 10.79–18.56 ms for ownership). The lower observed median does not establish a speedup. Peak compiler RSS increased in both fork modes. The median anonymous component was 3,212 KiB for stock, 3,204 KiB for ordinary and 3,424 KiB for ownership. Most of the increase came from other resident pages. Sampling can miss short peaks.

## Shared storage and guarded paths

Revision 9e13acd8 ran two workloads with GOMAXPROCS set to 3 on Linux/amd64. Each mode used 15 interleaved timing samples and separate memory samples. The ordinary executable matched stock Go byte for byte for each workload.

| Workload | Mode | Compile ms | Compiler peak KiB | Process ms | Process p95 ms | CPU ms | Operations/s | Process peak KiB |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [sequence](testdata/bench/results/linux-amd64-9e13acd8-sequence.json) | Go 1.27.5 | 12.59 | 19,548 | 2.02 | 20.68 | 2.102 | 7,908 | 1,804 |
| [sequence](testdata/bench/results/linux-amd64-9e13acd8-sequence.json) | Ordinary fork | 10.36 | 20,196 | 1.90 | 3.46 | 1.987 | 8,410 | 1,880 |
| [sequence](testdata/bench/results/linux-amd64-9e13acd8-sequence.json) | Ownership | 10.70 | 23,096 | 0.64 | 4.16 | 0.468 | 25,104 | 124 |
| [guardindex](testdata/bench/results/linux-amd64-9e13acd8-guardindex.json) | Go 1.27.5 | 12.66 | 19,568 | 10.00 | 29.14 | 23.007 | 4,913,278 | 1,884 |
| [guardindex](testdata/bench/results/linux-amd64-9e13acd8-guardindex.json) | Ordinary fork | 11.46 | 20,068 | 10.56 | 34.56 | 22.448 | 4,655,488 | 1,884 |
| [guardindex](testdata/bench/results/linux-amd64-9e13acd8-guardindex.json) | Ownership | 11.82 | 22,984 | 7.79 | 14.92 | 18.027 | 6,307,424 | 140 |

Both ownership runs used about 18% more sampled compiler memory than stock Go. The checked programs had lower median elapsed time in this run. The histogram median confidence intervals overlap, and the sequence run is dominated by startup. The sampler observed only 9 of 15 checked sequence processes. The p95 of 15 observations is the maximum. The high variation between byte-identical ordinary and stock programs illustrates the noise in these estimates. These figures do not establish service latency or a universal speedup.

Reproduce from this directory using the fork and stock Go 1.27.5 installations.

```sh
for workload in sequence guardindex
do
  GOMAXPROCS=3 GOFLAGS=-buildvcs=false python3 testdata/bench/measure.py \
    "$FORK/bin/go" --stock-go "$STOCK/bin/go" --samples 15 --workload "$workload"
done
```

## Sequence publication

The [sequence workload](testdata/bench/sequence/main.go) checks the order of 16 mutex-protected publications. The [Linux amd64 measurements](testdata/bench/results/linux-amd64-58aa9e96-sequence.json) used 31 samples per mode at GOAMD64 v1 with GOMAXPROCS set to 12 and four CPUs available to the workload.

| Mode | Compile ms | Compiler peak KiB | Process ms | Process p95 ms | CPU ms | Publications/s | Process peak KiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Go 1.27.5 | 10.00 | 19,880 | 1.72 | 6.27 | 1.624 | 9,299 | 1,984 |
| Ordinary fork | 9.31 | 20,562 | 1.76 | 4.23 | 1.689 | 9,080 | 1,958 |
| Ownership | 8.38 | 23,630 | 0.56 | 1.11 | 0.351 | 28,819 | 128 |

The ownership compiler's sampled peak was 19% above stock. The sampler observed only 18 of 24 short ownership processes, making the process memory estimate particularly uncertain. The 95% intervals for median elapsed time were 1.55–1.95 ms for stock and 0.50–0.70 ms for ownership. Startup is included. These figures do not measure sustained parallel throughput.

## Indexed shared storage

The [histogram](testdata/bench/guardindex/main.go) in 25567708 checks both fields of every bucket after 12 workers complete 49,152 updates. Each update increments the number of observations and adds a worker-specific weight under a mutex. The [Linux amd64 run](testdata/bench/results/linux-amd64-25567708-guardindex.json) used 15 samples per mode and separate resident memory sampling. The process timings include startup.

| Mode | Compile ms | Compiler peak KiB | Process ms | Process p95 ms | CPU ms | Updates/s | Process peak KiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Go 1.27.5 | 9.38 | 19,652 | 7.35 | 13.92 | 19.12 | 6,691,898 | 2,124 |
| Ordinary fork | 9.01 | 20,144 | 7.61 | 18.08 | 20.06 | 6,462,306 | 2,056 |
| Ownership | 9.08 | 23,360 | 6.11 | 9.94 | 16.48 | 8,049,392 | 236 |

The ordinary executable matched stock Go byte for byte. Their p95 estimates differ even with identical code, so these short runs give weak evidence about tail latency. The 95% intervals for median process time overlap at 6.64–9.54 ms for stock Go and 5.49–7.76 ms for ownership. The checked compiler used about 19% more peak memory than stock Go. Attribution and sustained contention measurements remain open.

Reproduce from this directory on a host with CPUs 0–4 available. CPU 4 is reserved for the sampler.

```sh
GOMAXPROCS=12 GOAMD64=v1 GOFLAGS=-buildvcs=false taskset -c 0-3 \
  python3 testdata/bench/measure.py "$FORK/bin/go" --stock-go "$STOCK/bin/go" \
  --workload guardindex --samples 15 --sampler-cpu 4
```

## Repeated recursion on a runnable worker

At `b3d5e4d5`, the [stackburst workload](testdata/bench/stackburst/main.go) runs 1,024 descents of 400 recursive calls each. A worker lends a pointer into each frame to its child, yields with a shallow stack between descents and sends the sum to main. The [trace test](shrink_linux_amd64_test.go) checks that the scheduler discards pages during this workload and bounds repeated attempts even when Linux refuses to protect the pages.

The [Linux amd64 run](testdata/bench/results/linux-amd64-v154-stackburst.json) used 30 samples per mode on one logical CPU. A separate observer sampled resident memory in 24 runs per mode. Times and memory figures are medians except for the process p95.

| Mode | Compile ms | Compiler peak KiB | Process ms | Process p95 ms | CPU ms | Descents/s | Process peak KiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Go 1.27.5 | 12.12 | 19,884 | 11.54 | 16.67 | 11.00 | 88,706 | 2,590 |
| Ordinary fork | 10.53 | 20,544 | 11.41 | 15.85 | 11.04 | 89,754 | 2,588 |
| Ownership | 10.84 | 22,552 | 11.78 | 17.55 | 11.53 | 86,940 | 512 |

The ordinary executables matched byte for byte. Ownership used less sampled process memory and more compiler memory. Its median process time was 2.1% higher than stock. The 95% confidence intervals for the medians overlapped. Process memory includes runtime overhead and does not isolate the effect of trimming. The p95 estimates are sensitive to individual samples.

Reproduce from this directory with two available logical CPUs and the matching official toolchain.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 3 python3 testdata/bench/measure.py "$GOROOT/bin/go" --stock-go "$STOCK_GO" --workload stackburst --samples 30 --sampler-cpu 1
```

## Whole process and build costs

The [index range comparison](#borrowing-from-disjoint-index-ranges) compares accesses to the same field and separate fields in disjoint array regions.

The [variable field comparison](#borrowing-fields-at-variable-indices-on-v142) measures the cost of compiling 10,000 calls with two borrowed fields each.

The [basic block comparison](#sharing-index-checks-within-basic-blocks) measures how compiler allocations change when definitions and uses are far apart.

The [array index comparison](#reassigning-indices-on-v141) measures the cost of checking 10,000 borrows. The [ordinary build comparison](#matched-ordinary-compiler-builds-on-v142) covers 29 compiler inputs with ownership disabled.

The [field address comparison](#selecting-a-field-through-a-pointer-on-v140) holds the number of pointer declarations constant while varying how each field is selected.

The [local address comparison](#compiling-copies-of-local-addresses-on-v139) measures the cost of compiling 10,000 copies of stack pointers.

The [borrow checker comparison](#checking-pointer-copies-on-v138) measures the compiler cost of following paths through chains of pointers.

The [worker launch comparison](#worker-launches-on-v137) covers two workloads affected by scheduler changes in v137.

For v135, start with the [cost of compiling ordinary Go](#matched-ordinary-compiler-builds-on-v135), [repeated work on one and four CPUs](#resident-memory-during-repeated-work-on-v135) or [process latency and build costs](#whole-process-and-build-costs-on-v135). Each section includes the commands to repeat the experiment. See [validation](#validation-and-measurement) for the tests that check the results and allocation lifetimes.

The [comparison script](testdata/bench/report.py) checks ordinary object and executable hashes, checks the distribution toolchain hashes against the steady runs and recomputes the batch statistics from the recorded samples. It prints the median percentage change across workloads and names the workloads that got worse. These are point estimates. Check the sample counts and uncertainty intervals before attributing a difference to the compiler.

Run from the repository root on Linux with Python 3.10 or later.

```sh
cd src/cmd/compile/internal/ownership/testdata/bench
python3 -m unittest test_measure test_steady test_ordinary test_report
python3 report.py results/linux-amd64-v135
```

### Resident memory during repeated work on v62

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

### Worker stack reuse on v62 and v63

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

### End-to-end builds on v63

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

### Resident memory during repeated work on v63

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

### Resident memory during repeated work on v64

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

### Reusing worker stacks on v65

The [paired driver](testdata/bench/steady.py) compared the same program on v64 and v65 with one and four CPUs. Each process discarded four batches and measured 24 more. Each batch completed 8,192 jobs. Each mode used 12 fresh processes for timing and another 12 for resident memory. The isolated comparison covered the change to the clearing range alone. The readers comparison followed the reader and result changes. The full comparison also included input replacement and early release of borrowed buffers. Each report records the exact tool and executable digests.

| Build | Workload | CPUs | Mode | Jobs/s | CPU ns/job | Batch p99 ms | RSS KiB | Upper change KiB |
| --- | --- | ---: | --- | ---: | ---: | ---: | ---: | ---: |
| Isolated | [workers-8](testdata/bench/results/linux-amd64-v65-workers-v64-isolated-1.json) | 1 | Ordinary | 4,865,780 | 219.67 | 5.121 | 6,164.0 | 1475.36 |
| Isolated | [workers-8](testdata/bench/results/linux-amd64-v65-workers-v64-isolated-1.json) | 1 | v64 | 6,457,622 | 154.22 | 2.723 | 116.0 | 0.00 |
| Isolated | [workers-8](testdata/bench/results/linux-amd64-v65-workers-v64-isolated-1.json) | 1 | v65 | 8,998,604 | 111.80 | 3.021 | 116.0 | 0.00 |
| Isolated | [workers-128](testdata/bench/results/linux-amd64-v65-workers-v64-isolated-1.json) | 1 | Ordinary | 5,539,051 | 192.43 | 2.530 | 6,433.0 | 1571.04 |
| Isolated | [workers-128](testdata/bench/results/linux-amd64-v65-workers-v64-isolated-1.json) | 1 | v64 | 7,133,089 | 140.62 | 1.581 | 220.0 | 0.00 |
| Isolated | [workers-128](testdata/bench/results/linux-amd64-v65-workers-v64-isolated-1.json) | 1 | v65 | 9,939,973 | 101.47 | 1.120 | 220.0 | 0.00 |
| Isolated | [workers-8](testdata/bench/results/linux-amd64-v65-workers-v64-isolated-4.json) | 4 | Ordinary | 3,327,750 | 403.24 | 5.474 | 6,944.0 | 1958.64 |
| Isolated | [workers-8](testdata/bench/results/linux-amd64-v65-workers-v64-isolated-4.json) | 4 | v64 | 7,007,329 | 144.01 | 4.254 | 116.0 | 0.00 |
| Isolated | [workers-8](testdata/bench/results/linux-amd64-v65-workers-v64-isolated-4.json) | 4 | v65 | 9,740,209 | 104.55 | 1.060 | 116.0 | 0.00 |
| Isolated | [workers-128](testdata/bench/results/linux-amd64-v65-workers-v64-isolated-4.json) | 4 | Ordinary | 4,567,665 | 324.90 | 4.619 | 7,361.0 | 2169.00 |
| Isolated | [workers-128](testdata/bench/results/linux-amd64-v65-workers-v64-isolated-4.json) | 4 | v64 | 7,212,516 | 141.29 | 1.815 | 222.0 | 0.00 |
| Isolated | [workers-128](testdata/bench/results/linux-amd64-v65-workers-v64-isolated-4.json) | 4 | v65 | 9,999,628 | 101.64 | 1.620 | 220.0 | 0.00 |
| Readers | [workers-8](testdata/bench/results/linux-amd64-v65-workers-v64-readers-1.json) | 1 | Ordinary | 5,155,656 | 205.84 | 5.544 | 6,198.0 | 1856.04 |
| Readers | [workers-8](testdata/bench/results/linux-amd64-v65-workers-v64-readers-1.json) | 1 | v64 | 6,650,945 | 149.87 | 2.468 | 118.0 | 0.00 |
| Readers | [workers-8](testdata/bench/results/linux-amd64-v65-workers-v64-readers-1.json) | 1 | v65 | 9,630,762 | 103.76 | 1.143 | 116.0 | 0.00 |
| Readers | [workers-128](testdata/bench/results/linux-amd64-v65-workers-v64-readers-1.json) | 1 | Ordinary | 5,354,798 | 194.15 | 9.447 | 6,405.0 | 1875.60 |
| Readers | [workers-128](testdata/bench/results/linux-amd64-v65-workers-v64-readers-1.json) | 1 | v64 | 7,032,052 | 142.66 | 2.059 | 220.0 | 0.00 |
| Readers | [workers-128](testdata/bench/results/linux-amd64-v65-workers-v64-readers-1.json) | 1 | v65 | 9,731,634 | 102.09 | 2.847 | 220.0 | 0.00 |
| Readers | [workers-8](testdata/bench/results/linux-amd64-v65-workers-v64-readers-4.json) | 4 | Ordinary | 3,169,910 | 431.61 | 8.623 | 6,905.0 | 2012.76 |
| Readers | [workers-8](testdata/bench/results/linux-amd64-v65-workers-v64-readers-4.json) | 4 | v64 | 6,771,950 | 151.19 | 1.916 | 116.0 | 0.00 |
| Readers | [workers-8](testdata/bench/results/linux-amd64-v65-workers-v64-readers-4.json) | 4 | v65 | 9,207,129 | 110.07 | 1.287 | 116.0 | 0.00 |
| Readers | [workers-128](testdata/bench/results/linux-amd64-v65-workers-v64-readers-4.json) | 4 | Ordinary | 4,431,412 | 354.82 | 10.229 | 7,349.0 | 1997.12 |
| Readers | [workers-128](testdata/bench/results/linux-amd64-v65-workers-v64-readers-4.json) | 4 | v64 | 7,072,655 | 142.61 | 3.081 | 220.0 | 0.00 |
| Readers | [workers-128](testdata/bench/results/linux-amd64-v65-workers-v64-readers-4.json) | 4 | v65 | 9,875,668 | 105.23 | 2.105 | 220.0 | 0.00 |
| Full | [workers-8](testdata/bench/results/linux-amd64-v65-workers-v64-full-1.json) | 1 | Ordinary | 5,349,635 | 197.20 | 4.317 | 6,155.0 | 1476.16 |
| Full | [workers-8](testdata/bench/results/linux-amd64-v65-workers-v64-full-1.json) | 1 | v64 | 7,047,092 | 139.82 | 1.951 | 116.0 | 0.00 |
| Full | [workers-8](testdata/bench/results/linux-amd64-v65-workers-v64-full-1.json) | 1 | v65 | 9,744,045 | 103.71 | 1.043 | 116.0 | 0.00 |
| Full | [workers-128](testdata/bench/results/linux-amd64-v65-workers-v64-full-1.json) | 1 | Ordinary | 5,425,911 | 194.77 | 4.297 | 6,395.0 | 1904.12 |
| Full | [workers-128](testdata/bench/results/linux-amd64-v65-workers-v64-full-1.json) | 1 | v64 | 7,145,300 | 139.90 | 1.525 | 224.0 | 0.00 |
| Full | [workers-128](testdata/bench/results/linux-amd64-v65-workers-v64-full-1.json) | 1 | v65 | 9,776,401 | 103.33 | 2.773 | 220.0 | 0.00 |
| Full | [workers-8](testdata/bench/results/linux-amd64-v65-workers-v64-full-4.json) | 4 | Ordinary | 3,597,220 | 379.25 | 6.198 | 6,926.0 | 1760.00 |
| Full | [workers-8](testdata/bench/results/linux-amd64-v65-workers-v64-full-4.json) | 4 | v64 | 7,109,533 | 141.77 | 1.797 | 116.0 | 0.00 |
| Full | [workers-8](testdata/bench/results/linux-amd64-v65-workers-v64-full-4.json) | 4 | v65 | 9,603,722 | 105.01 | 1.187 | 116.0 | 0.00 |
| Full | [workers-128](testdata/bench/results/linux-amd64-v65-workers-v64-full-4.json) | 4 | Ordinary | 4,524,293 | 318.92 | 6.344 | 7,380.0 | 2006.88 |
| Full | [workers-128](testdata/bench/results/linux-amd64-v65-workers-v64-full-4.json) | 4 | v64 | 7,206,718 | 140.64 | 2.382 | 220.0 | 0.00 |
| Full | [workers-128](testdata/bench/results/linux-amd64-v65-workers-v64-full-4.json) | 4 | v65 | 10,153,757 | 100.47 | 1.840 | 220.0 | 0.00 |

With only the clearing range changed, throughput increased by about 39% in each case. In the full comparison, throughput rose by 35% to 41% and CPU time per job fell by 26% to 29%. The upper bound on resident growth was zero for both versions in all four full comparisons. On one CPU at width 128, p99 batch latency increased from 1.52 to 2.77 ms in the full comparison. The readers comparison also showed a higher p99 there, while the isolated comparison showed a lower one. These small jobs measure worker reuse. They do not establish scaling for long computations.

```sh
GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go" --workload workers --baseline-ownership-go "$GOROOT_V64/bin/go"
GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go" --workload workers --baseline-ownership-go "$GOROOT_V64/bin/go"
```

### Resident memory during repeated work on v65

The [sustained benchmark](testdata/bench/steady.py) measures [replacement](testdata/bench/steady/replace.go) in batches of one million operations, [map churn](testdata/bench/steady/churn.go) in batches of 131,072 operations at two working set sizes and [task groups](testdata/bench/steady/workers.go) in batches of 8,192 jobs at two group widths. Each case uses 12 fresh processes per mode and measurement, four warm-up batches and 24 measured batches. Both ordinary builds must match the stock binaries byte for byte. One and four CPUs refer to the process affinity mask and GOMAXPROCS.

Throughput uses the median time for 24 batches. Latency percentiles pool 288 checkpoint intervals and include pipe and scheduling overhead. CPU time covers the entire child process, including startup and warm-up operations. A separate run blocks the child at each checkpoint while the parent reads Linux `smaps_rollup`. RSS is the median of per-process medians. It includes stacks and retained pages. It can miss peaks within a batch.

For each process, fit a line to the 24 resident sizes and report the fitted change over all 23 intervals. The upper limit uses a one-sided 95% sign bound on the median of 12 fitted changes, assuming independent runs. The preselected budget is one 4 KiB page over the measured window. The bound applies to each case separately. A short flat window cannot establish that memory stays bounded indefinitely. The allocation ledger independently checks logical lifetimes.

| Case | CPUs | Mode | Operations/s | CPU ns/op | Batch p50 ms | p95 ms | p99 ms | RSS KiB | Change KiB | Upper KiB | Budget |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| [replace-1](testdata/bench/results/linux-amd64-v65-steady-1.json) | 1 | ordinary | 101,007,329 | 10.05 | 9.835 | 10.519 | 11.392 | 6,362.0 | 3.26 | 9.92 | over |
| [replace-1](testdata/bench/results/linux-amd64-v65-steady-1.json) | 1 | stock | 101,508,456 | 10.02 | 9.777 | 11.399 | 42.056 | 6,462.0 | 3.32 | 22.24 | over |
| [replace-1](testdata/bench/results/linux-amd64-v65-steady-1.json) | 1 | ownership | 120,230,032 | 8.41 | 8.319 | 10.056 | 24.667 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v65-steady-1.json) | 1 | ordinary | 43,686,519 | 23.69 | 2.959 | 3.430 | 5.208 | 1,656.0 | 0.00 | 8.64 | over |
| [churn-256](testdata/bench/results/linux-amd64-v65-steady-1.json) | 1 | stock | 42,954,544 | 23.91 | 2.994 | 3.617 | 6.249 | 1,656.0 | 0.00 | 1.84 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v65-steady-1.json) | 1 | ownership | 65,261,485 | 15.25 | 1.935 | 2.791 | 4.937 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v65-steady-1.json) | 1 | ordinary | 34,823,646 | 29.20 | 3.673 | 4.368 | 6.973 | 1,936.0 | 0.00 | 1.76 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v65-steady-1.json) | 1 | stock | 35,772,634 | 28.91 | 3.648 | 4.013 | 5.572 | 1,936.0 | 0.46 | 5.12 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v65-steady-1.json) | 1 | ownership | 47,352,491 | 21.78 | 2.736 | 3.372 | 4.588 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v65-steady-1.json) | 1 | ordinary | 5,204,104 | 203.86 | 1.538 | 1.979 | 3.506 | 6,196.0 | 1436.66 | 1877.00 | over |
| [workers-8](testdata/bench/results/linux-amd64-v65-steady-1.json) | 1 | stock | 5,142,922 | 203.14 | 1.538 | 2.018 | 3.397 | 6,258.0 | 1453.32 | 1505.44 | over |
| [workers-8](testdata/bench/results/linux-amd64-v65-steady-1.json) | 1 | ownership | 9,622,091 | 103.93 | 0.825 | 0.961 | 1.253 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v65-steady-1.json) | 1 | ordinary | 5,530,188 | 188.83 | 1.416 | 2.060 | 2.890 | 6,385.0 | 1386.98 | 1880.92 | over |
| [workers-128](testdata/bench/results/linux-amd64-v65-steady-1.json) | 1 | stock | 5,642,477 | 187.03 | 1.382 | 1.878 | 2.311 | 6,406.0 | 1506.36 | 1908.96 | over |
| [workers-128](testdata/bench/results/linux-amd64-v65-steady-1.json) | 1 | ownership | 10,056,183 | 99.22 | 0.799 | 0.973 | 1.612 | 222.0 | 0.00 | 0.00 | pass |
| [replace-1](testdata/bench/results/linux-amd64-v65-steady-4.json) | 4 | ordinary | 92,960,896 | 11.89 | 10.367 | 13.597 | 16.437 | 6,998.0 | 56.30 | 292.60 | over |
| [replace-1](testdata/bench/results/linux-amd64-v65-steady-4.json) | 4 | stock | 93,434,821 | 12.10 | 10.421 | 17.650 | 29.724 | 7,054.0 | 161.92 | 289.68 | over |
| [replace-1](testdata/bench/results/linux-amd64-v65-steady-4.json) | 4 | ownership | 114,848,024 | 8.71 | 8.550 | 9.576 | 11.013 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v65-steady-4.json) | 4 | ordinary | 43,899,318 | 24.29 | 2.959 | 3.448 | 4.932 | 1,804.0 | 0.46 | 10.36 | over |
| [churn-256](testdata/bench/results/linux-amd64-v65-steady-4.json) | 4 | stock | 43,345,619 | 23.90 | 2.980 | 3.922 | 5.522 | 1,788.0 | 4.76 | 10.36 | over |
| [churn-256](testdata/bench/results/linux-amd64-v65-steady-4.json) | 4 | ownership | 67,616,393 | 14.83 | 1.887 | 2.355 | 4.408 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v65-steady-4.json) | 4 | ordinary | 36,044,227 | 28.96 | 3.621 | 4.185 | 5.675 | 2,080.0 | 8.80 | 10.72 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v65-steady-4.json) | 4 | stock | 35,665,472 | 29.28 | 3.638 | 4.126 | 4.474 | 2,096.0 | 3.80 | 8.84 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v65-steady-4.json) | 4 | ownership | 46,966,692 | 21.93 | 2.738 | 3.776 | 4.802 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v65-steady-4.json) | 4 | ordinary | 3,339,666 | 408.90 | 2.379 | 3.523 | 4.486 | 6,954.0 | 1745.36 | 1899.84 | over |
| [workers-8](testdata/bench/results/linux-amd64-v65-steady-4.json) | 4 | stock | 3,312,513 | 395.20 | 2.357 | 3.944 | 6.218 | 6,978.0 | 1700.30 | 1860.28 | over |
| [workers-8](testdata/bench/results/linux-amd64-v65-steady-4.json) | 4 | ownership | 9,349,523 | 108.79 | 0.867 | 1.072 | 1.438 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v65-steady-4.json) | 4 | ordinary | 4,851,131 | 293.12 | 1.598 | 2.834 | 3.730 | 7,288.0 | 1715.64 | 2071.32 | over |
| [workers-128](testdata/bench/results/linux-amd64-v65-steady-4.json) | 4 | stock | 4,664,290 | 307.11 | 1.714 | 2.837 | 3.607 | 7,384.0 | 1633.40 | 1753.00 | over |
| [workers-128](testdata/bench/results/linux-amd64-v65-steady-4.json) | 4 | ownership | 10,172,034 | 99.16 | 0.786 | 0.895 | 1.091 | 220.0 | 0.00 | 0.00 | pass |

All ten ownership cases had zero measured median growth and a zero upper bound over this window. Resident sizes ranged from 40 to 228 KiB. Growth above the four KiB budget in some ordinary and stock cases warrants longer measurements before drawing conclusions about retention.

Compared with ordinary Go, ownership throughput rose by 19% to 180% and CPU time per operation fell in all ten cases. Nine had lower p99 batch latency. On one CPU, replacement had a lower median but a higher p99 of 24.67 ms versus 11.39 ms. A [repeat](testdata/bench/results/linux-amd64-v65-replace-repeat.json) with the same binaries confirmed the direction at 20.36 ms versus 15.33 ms. The repeat used the one-CPU command below with `--workload replace`.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
```

### Whole process and build costs on v65

The [byte reader](testdata/bench/readbytes/main.go) and [string reader](testdata/bench/readtext/main.go) each process 4 MiB across two workers. Each request fills a destination with three quarters of the input and writes the rest to io.Discard. The [discard workload](testdata/bench/discardio/main.go) consumes 16 MiB through ReadFrom. These workloads count bytes, including those consumed by WriteTo.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. After each spawn the sampler moves to CPU 1 while the child stays on CPU 4. Earlier runs with both processes pinned to the same CPU could observe only the launch of a short workload. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [readbytes](testdata/bench/results/linux-amd64-v65-readbytes.json) | Ordinary | 3.67 (3.641–3.716) | 4.15 | 10.58 | 3.33 | 90.1 | 5,820 (23/24) | 1,141,374,762 | 10.76 |
| [readbytes](testdata/bench/results/linux-amd64-v65-readbytes.json) | Stock | 3.67 (3.637–3.693) | 4.30 | 6.72 | 3.32 | 90.3 | 5,864.0 (24/24) | 1,143,208,517 | 11.45 |
| [readbytes](testdata/bench/results/linux-amd64-v65-readbytes.json) | Ownership | 0.59 (0.585–0.595) | 0.71 | 1.62 | 0.41 | 69.0 | 100.0 (24/24) | 7,122,528,650 | 14.87 |
| [readtext](testdata/bench/results/linux-amd64-v65-readtext.json) | Ordinary | 5.67 (5.619–5.722) | 6.98 | 17.05 | 5.31 | 93.5 | 5,950.0 (24/24) | 739,240,330 | 10.87 |
| [readtext](testdata/bench/results/linux-amd64-v65-readtext.json) | Stock | 5.69 (5.640–5.731) | 7.27 | 28.85 | 5.32 | 89.4 | 5,954.0 (24/24) | 737,035,836 | 11.51 |
| [readtext](testdata/bench/results/linux-amd64-v65-readtext.json) | Ownership | 1.40 (1.385–1.413) | 1.68 | 3.49 | 1.21 | 74.6 | 100.0 (24/24) | 3,001,541,092 | 14.82 |
| [discardio](testdata/bench/results/linux-amd64-v65-discardio.json) | Ordinary | 6.76 (6.733–6.785) | 7.32 | 7.86 | 6.46 | 95.7 | 1,656.0 (24/24) | 2,483,365,463 | 8.98 |
| [discardio](testdata/bench/results/linux-amd64-v65-discardio.json) | Stock | 6.76 (6.723–6.796) | 7.41 | 8.75 | 6.48 | 95.7 | 1,656.0 (24/24) | 2,481,307,575 | 9.85 |
| [discardio](testdata/bench/results/linux-amd64-v65-discardio.json) | Ownership | 9.81 (9.755–9.846) | 11.18 | 17.01 | 9.60 | 97.1 | 48.0 (24/24) | 1,709,651,131 | 12.14 |
| [copybuffer](testdata/bench/results/linux-amd64-v65-copybuffer.json) | Ordinary | 5.09 (5.053–5.111) | 5.62 | 6.81 | 4.81 | 90.6 | 1,680.0 (24/24) | 3,297,955,224 | 9.69 |
| [copybuffer](testdata/bench/results/linux-amd64-v65-copybuffer.json) | Stock | 5.08 (5.055–5.116) | 5.81 | 6.89 | 4.81 | 90.7 | 1,680.0 (24/24) | 3,304,893,532 | 10.52 |
| [copybuffer](testdata/bench/results/linux-amd64-v65-copybuffer.json) | Ownership | 2.74 (2.726–2.756) | 3.15 | 5.88 | 2.56 | 93.0 | 48.0 (24/24) | 6,125,489,301 | 12.62 |
| [entryupdate](testdata/bench/results/linux-amd64-v65-entryupdate.json) | Ordinary | 3.78 (3.751–3.826) | 4.17 | 6.72 | 3.48 | 91.8 | 3,252.0 (24/24) | 17,335,117 | 9.04 |
| [entryupdate](testdata/bench/results/linux-amd64-v65-entryupdate.json) | Stock | 3.79 (3.760–3.814) | 4.28 | 4.92 | 3.49 | 90.7 | 3,262.0 (24/24) | 17,291,394 | 9.84 |
| [entryupdate](testdata/bench/results/linux-amd64-v65-entryupdate.json) | Ownership | 2.16 (2.149–2.172) | 2.37 | 2.66 | 1.98 | 91.8 | 84.0 (24/24) | 30,348,834 | 9.24 |
| [fields](testdata/bench/results/linux-amd64-v65-fields.json) | Ordinary | 2.08 (2.064–2.109) | 2.44 | 3.84 | 1.82 | 86.7 | 1,700.0 (24/24) | 31,488,201 | 8.73 |
| [fields](testdata/bench/results/linux-amd64-v65-fields.json) | Stock | 2.09 (2.073–2.111) | 2.39 | 5.36 | 1.82 | 79.4 | 1,700.0 (24/24) | 31,404,473 | 9.50 |
| [fields](testdata/bench/results/linux-amd64-v65-fields.json) | Ownership | 1.26 (1.248–1.263) | 1.48 | 2.29 | 1.08 | 86.0 | 20.0 (24/24) | 52,175,706 | 8.81 |
| [repeattext](testdata/bench/results/linux-amd64-v65-repeattext.json) | Ordinary | 4.98 (4.926–5.015) | 5.78 | 6.43 | 4.60 | 92.3 | 6,728.0 (24/24) | 3,792,525,146 | 8.53 |
| [repeattext](testdata/bench/results/linux-amd64-v65-repeattext.json) | Stock | 4.98 (4.933–5.043) | 5.73 | 6.69 | 4.58 | 92.1 | 6,728.0 (24/24) | 3,790,763,150 | 9.42 |
| [repeattext](testdata/bench/results/linux-amd64-v65-repeattext.json) | Ownership | 1.61 (1.601–1.629) | 1.84 | 2.09 | 1.44 | 88.6 | 92.0 (24/24) | 11,695,684,370 | 8.03 |
| [helperbatch](testdata/bench/results/linux-amd64-v65-helperbatch.json) | Ordinary | 59.76 (59.573–59.899) | 63.90 | 107.24 | 59.26 | 98.0 | 1,916.0 (24/24) | 1,684,460,354 | 8.59 |
| [helperbatch](testdata/bench/results/linux-amd64-v65-helperbatch.json) | Stock | 59.58 (59.423–59.721) | 64.01 | 77.16 | 59.08 | 98.7 | 1,916.0 (24/24) | 1,689,561,994 | 9.84 |
| [helperbatch](testdata/bench/results/linux-amd64-v65-helperbatch.json) | Ownership | 29.91 (29.852–29.990) | 32.16 | 35.24 | 29.68 | 99.2 | 556.0 (24/24) | 3,365,804,437 | 9.24 |
| [parallel4](testdata/bench/results/linux-amd64-v65-parallel4.json) | Ordinary | 38.88 (38.618–39.075) | 43.97 | 86.47 | 38.44 | 96.6 | 1,664.0 (24/24) | 1,645,964,611 | 8.69 |
| [parallel4](testdata/bench/results/linux-amd64-v65-parallel4.json) | Stock | 38.65 (38.486–38.993) | 42.52 | 54.58 | 38.25 | 97.7 | 1,664.0 (24/24) | 1,655,949,697 | 9.78 |
| [parallel4](testdata/bench/results/linux-amd64-v65-parallel4.json) | Ownership | 18.69 (18.611–18.792) | 20.60 | 28.74 | 18.48 | 98.8 | 128.0 (24/24) | 3,424,702,065 | 8.98 |
| [threadrelay](testdata/bench/results/linux-amd64-v65-threadrelay.json) | Ordinary | 6.03 (5.999–6.078) | 6.54 | 7.42 | 5.75 | 95.2 | 1,664.0 (24/24) | 21,739,084 | 9.61 |
| [threadrelay](testdata/bench/results/linux-amd64-v65-threadrelay.json) | Stock | 6.06 (6.043–6.085) | 6.74 | 8.33 | 5.78 | 93.9 | 1,664.0 (24/24) | 21,617,909 | 10.41 |
| [threadrelay](testdata/bench/results/linux-amd64-v65-threadrelay.json) | Ownership | 3.22 (3.209–3.239) | 3.67 | 6.02 | 3.04 | 94.4 | 128 (23/24) | 40,677,659 | 10.16 |

On this host, nine of ten workloads had lower median process time, p99 process time and median CPU time in ownership mode than in ordinary Go. Median process time fell by 39% to 84% in those nine cases. All ten executables were smaller, linked faster and had lower sampled median peak RSS. The sampler observed at least 23 of 24 launches per group.

The discard workload regressed. Median process time rose from 6.76 to 9.81 ms and CPU time from 6.46 to 9.60 ms. A [second run](testdata/bench/results/linux-amd64-v65-discardio-repeat.json) of the same binaries gave 6.80 and 9.84 ms. The direction of the p99 difference changed between runs. Both builds reload the stream counter in the byte loop. The checked build also pads the loop before the comparison. The measurements alone cannot identify the cause.

Compiling the main package took longer in nine workloads. The largest increase was 38% for the byte reader, from 10.76 to 14.87 ms. With ownership disabled, the median relative differences from stock Go were 0.0% for process time, −8.1% for compiler time, +1.4% for compiler peak memory and −0.8% for linker time. The installed compilers differ in build history. A matched bootstrap is needed to attribute timing changes to this patch.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| readbytes | Ordinary | 10.76 | 10.48 | 21,252.0 | 66.66 | 65.38 | 47,772.0 | 1,949,389 |
| readbytes | Stock | 11.45 | 10.93 | 21,048.0 | 68.78 | 67.17 | 47,652.0 | 1,949,389 |
| readbytes | Ownership | 14.87 | 14.48 | 23,268.0 | 24.17 | 23.34 | 33,302.0 | 115,080 |
| readtext | Ordinary | 10.87 | 10.57 | 21,212.0 | 65.05 | 63.71 | 48,058.0 | 1,958,718 |
| readtext | Stock | 11.51 | 11.02 | 21,048.0 | 65.58 | 64.20 | 48,044.0 | 1,958,718 |
| readtext | Ownership | 14.82 | 14.47 | 23,302.0 | 24.42 | 23.56 | 33,214.0 | 115,115 |
| discardio | Ordinary | 8.98 | 8.68 | 20,220.0 | 63.14 | 61.92 | 46,054.0 | 1,940,717 |
| discardio | Stock | 9.85 | 9.33 | 20,316.0 | 63.50 | 62.12 | 45,942.0 | 1,940,717 |
| discardio | Ownership | 12.14 | 11.81 | 22,548.0 | 22.52 | 21.64 | 32,136.0 | 55,996 |
| copybuffer | Ordinary | 9.69 | 9.41 | 20,900.0 | 61.97 | 60.84 | 45,904.0 | 1,911,866 |
| copybuffer | Stock | 10.52 | 10.03 | 20,446.0 | 62.45 | 61.01 | 45,714.0 | 1,911,866 |
| copybuffer | Ownership | 12.62 | 12.30 | 22,616.0 | 22.51 | 21.59 | 32,076.0 | 60,696 |
| entryupdate | Ordinary | 9.04 | 8.78 | 20,298.0 | 58.66 | 57.49 | 44,342.0 | 1,903,859 |
| entryupdate | Stock | 9.84 | 9.39 | 19,944.0 | 58.86 | 57.56 | 44,034.0 | 1,903,859 |
| entryupdate | Ownership | 9.24 | 8.97 | 21,918.0 | 22.43 | 21.54 | 32,700.0 | 75,694 |
| fields | Ordinary | 8.73 | 8.46 | 20,358.0 | 66.70 | 65.41 | 48,040.0 | 1,922,521 |
| fields | Stock | 9.50 | 9.05 | 20,172.0 | 67.46 | 65.95 | 47,902.0 | 1,922,521 |
| fields | Ownership | 8.81 | 8.54 | 21,554.0 | 22.36 | 21.42 | 31,666.0 | 49,338 |
| repeattext | Ordinary | 8.53 | 8.24 | 20,528.0 | 64.57 | 63.19 | 48,208.0 | 1,914,955 |
| repeattext | Stock | 9.42 | 8.91 | 20,104.0 | 65.01 | 63.65 | 47,966.0 | 1,914,955 |
| repeattext | Ownership | 8.03 | 7.70 | 21,400.0 | 22.78 | 21.89 | 32,284.0 | 67,798 |
| helperbatch | Ordinary | 8.59 | 8.29 | 19,872.0 | 59.79 | 58.58 | 44,262.0 | 1,892,067 |
| helperbatch | Stock | 9.84 | 9.33 | 19,650.0 | 59.80 | 58.52 | 43,844.0 | 1,892,067 |
| helperbatch | Ownership | 9.24 | 8.87 | 21,536.0 | 24.11 | 23.11 | 33,424.0 | 108,728 |
| parallel4 | Ordinary | 8.69 | 8.37 | 19,940.0 | 59.97 | 58.78 | 44,294.0 | 1,891,939 |
| parallel4 | Stock | 9.78 | 9.26 | 19,628.0 | 60.75 | 59.49 | 43,896.0 | 1,891,939 |
| parallel4 | Ownership | 8.98 | 8.65 | 21,508.0 | 24.26 | 23.32 | 33,408.0 | 108,712 |
| threadrelay | Ordinary | 9.61 | 9.34 | 20,288.0 | 60.97 | 59.81 | 44,112.0 | 1,892,597 |
| threadrelay | Stock | 10.41 | 9.93 | 19,856.0 | 62.19 | 60.90 | 44,284.0 | 1,892,597 |
| threadrelay | Ownership | 10.16 | 9.87 | 22,272.0 | 23.99 | 23.15 | 33,484.0 | 110,255 |

```sh
for w in readbytes readtext discardio copybuffer entryupdate fields repeattext helperbatch parallel4 threadrelay
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204 --sampler-cpu 1
done
```

### Whole process and build costs on v64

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

### Whole process and build costs on v63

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

### Whole process and build costs on v62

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

### Whole process and build costs on v61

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

### Whole process and build costs on v60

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

### Earlier list measurements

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

### Resident memory during repeated work on v66

The [sustained benchmark](testdata/bench/steady.py) measures [replacement](testdata/bench/steady/replace.go) in batches of one million operations, [map churn](testdata/bench/steady/churn.go) in batches of 131,072 operations at two working set sizes and [task groups](testdata/bench/steady/workers.go) in batches of 8,192 jobs at two group widths. Each case uses 12 fresh processes per mode and measurement, four warm-up batches and 24 measured batches. Both ordinary builds must match the stock binaries byte for byte. One and four CPUs refer to the process affinity mask and GOMAXPROCS.

Throughput uses the median time for 24 batches. Latency percentiles pool 288 checkpoint intervals and include pipe and scheduling overhead. CPU time covers the entire child process, including startup and warm-up operations. A separate run blocks the child at each checkpoint while the parent reads Linux `smaps_rollup`. RSS is the median of per-process medians. It includes stacks and retained pages. It can miss peaks within a batch.

For each process, fit a line to the 24 resident sizes and report the fitted change over all 23 intervals. The upper limit uses a one-sided 95% sign bound on the median of 12 fitted changes, assuming independent runs. The preselected budget is one 4 KiB page over the measured window. The bound applies to each case separately. A short flat window cannot establish that memory stays bounded indefinitely. The allocation ledger independently checks logical lifetimes.

| Case | CPUs | Mode | Operations/s | CPU ns/op | Batch p50 ms | p95 ms | p99 ms | RSS KiB | Change KiB | Upper KiB | Budget |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| [replace-1](testdata/bench/results/linux-amd64-v66-steady-1.json) | 1 | ordinary | 99,903,297 | 10.13 | 9.931 | 11.279 | 13.847 | 6,390.0 | 2.36 | 6.80 | over |
| [replace-1](testdata/bench/results/linux-amd64-v66-steady-1.json) | 1 | stock | 99,694,474 | 10.10 | 9.896 | 11.275 | 14.885 | 6,479.0 | 5.24 | 14.04 | over |
| [replace-1](testdata/bench/results/linux-amd64-v66-steady-1.json) | 1 | ownership | 117,229,140 | 8.56 | 8.494 | 10.490 | 21.214 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v66-steady-1.json) | 1 | ordinary | 42,952,727 | 23.73 | 3.030 | 3.544 | 6.001 | 1,658.0 | 3.80 | 9.52 | over |
| [churn-256](testdata/bench/results/linux-amd64-v66-steady-1.json) | 1 | stock | 43,425,029 | 23.58 | 2.987 | 3.478 | 4.911 | 1,658.0 | 0.00 | 8.64 | over |
| [churn-256](testdata/bench/results/linux-amd64-v66-steady-1.json) | 1 | ownership | 68,315,742 | 14.75 | 1.901 | 2.236 | 3.721 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v66-steady-1.json) | 1 | ordinary | 36,983,029 | 27.98 | 3.543 | 5.427 | 6.845 | 1,936.0 | 0.00 | 5.12 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v66-steady-1.json) | 1 | stock | 36,233,440 | 28.21 | 3.546 | 4.013 | 8.697 | 1,936.0 | 0.00 | 4.32 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v66-steady-1.json) | 1 | ownership | 48,336,259 | 21.02 | 2.654 | 3.269 | 5.495 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v66-steady-1.json) | 1 | ordinary | 5,351,631 | 194.65 | 1.490 | 2.007 | 4.727 | 6,220.0 | 1419.00 | 1520.64 | over |
| [workers-8](testdata/bench/results/linux-amd64-v66-steady-1.json) | 1 | stock | 5,277,856 | 197.76 | 1.503 | 1.909 | 2.912 | 6,196.0 | 1488.36 | 1868.16 | over |
| [workers-8](testdata/bench/results/linux-amd64-v66-steady-1.json) | 1 | ownership | 9,757,650 | 102.45 | 0.830 | 0.952 | 1.041 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v66-steady-1.json) | 1 | ordinary | 5,773,258 | 181.81 | 1.354 | 1.819 | 3.248 | 6,415.0 | 1450.36 | 1579.12 | over |
| [workers-128](testdata/bench/results/linux-amd64-v66-steady-1.json) | 1 | stock | 5,800,988 | 179.11 | 1.343 | 1.807 | 2.569 | 6,479.0 | 1496.80 | 1891.12 | over |
| [workers-128](testdata/bench/results/linux-amd64-v66-steady-1.json) | 1 | ownership | 10,356,385 | 96.77 | 0.779 | 0.898 | 1.060 | 222.0 | 0.00 | 0.00 | pass |
| [replace-1](testdata/bench/results/linux-amd64-v66-steady-4.json) | 4 | ordinary | 92,074,612 | 12.36 | 10.366 | 16.772 | 29.812 | 7,034.0 | 62.98 | 364.92 | over |
| [replace-1](testdata/bench/results/linux-amd64-v66-steady-4.json) | 4 | stock | 93,966,797 | 11.99 | 10.266 | 13.416 | 17.900 | 7,058.0 | 36.16 | 133.76 | over |
| [replace-1](testdata/bench/results/linux-amd64-v66-steady-4.json) | 4 | ownership | 117,816,644 | 8.53 | 8.464 | 9.296 | 17.378 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v66-steady-4.json) | 4 | ordinary | 44,057,639 | 23.42 | 2.927 | 3.664 | 5.913 | 1,800.0 | 1.72 | 7.28 | over |
| [churn-256](testdata/bench/results/linux-amd64-v66-steady-4.json) | 4 | stock | 43,201,737 | 23.85 | 2.934 | 3.388 | 4.649 | 1,790.0 | 0.00 | 4.32 | over |
| [churn-256](testdata/bench/results/linux-amd64-v66-steady-4.json) | 4 | ownership | 67,659,816 | 14.93 | 1.924 | 2.315 | 3.560 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v66-steady-4.json) | 4 | ordinary | 35,663,043 | 29.43 | 3.591 | 4.814 | 5.876 | 2,082.0 | 3.20 | 8.80 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v66-steady-4.json) | 4 | stock | 35,297,328 | 29.48 | 3.654 | 4.356 | 7.438 | 2,076.0 | 0.00 | 8.80 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v66-steady-4.json) | 4 | ownership | 46,628,850 | 22.42 | 2.744 | 3.628 | 5.089 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v66-steady-4.json) | 4 | ordinary | 3,351,768 | 411.43 | 2.522 | 3.638 | 4.735 | 6,920.0 | 1722.18 | 1907.60 | over |
| [workers-8](testdata/bench/results/linux-amd64-v66-steady-4.json) | 4 | stock | 3,245,100 | 421.26 | 2.450 | 3.913 | 6.643 | 6,916.0 | 1668.80 | 1992.92 | over |
| [workers-8](testdata/bench/results/linux-amd64-v66-steady-4.json) | 4 | ownership | 9,544,269 | 104.49 | 0.832 | 0.994 | 1.217 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v66-steady-4.json) | 4 | ordinary | 4,224,654 | 373.89 | 1.845 | 4.287 | 4.943 | 7,315.0 | 1637.72 | 1811.12 | over |
| [workers-128](testdata/bench/results/linux-amd64-v66-steady-4.json) | 4 | stock | 4,143,016 | 376.28 | 1.845 | 4.733 | 7.111 | 7,320.0 | 1727.56 | 1933.36 | over |
| [workers-128](testdata/bench/results/linux-amd64-v66-steady-4.json) | 4 | ownership | 10,059,654 | 101.52 | 0.798 | 0.951 | 1.243 | 220.0 | 0.00 | 0.00 | pass |

All ten checked cases met the 4 KiB budget. Both the fitted median growth and the upper bound were zero over the measured batches. Median RSS ranged from 40 to 228 KiB. The ordinary fork and stock builds exceeded the growth budget in all ten cases, including worker groups with more than 1 MiB of growth. Retained pages in a short run do not establish a leak.

Checked throughput exceeded ordinary throughput by 17% to 185%. CPU time per operation was lower in each case. Nine checked cases had a lower batch p99. On one CPU, replacing one million pointers took 13.85 ms at p99 in ordinary Go and 21.21 ms in ownership mode. The [previous measurements](#resident-memory-during-repeated-work-on-v65) also showed a loss on this workload.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
```

### Whole process and build costs on v66

The [filter](testdata/bench/filterfn/main.go) deletes one key and compacts runs of four equal values on two workers. The unit is one input element. The [counter](testdata/bench/boundfn/main.go) counts three calls to one returned closure as an operation. The [binary search](testdata/bench/searchfn/main.go) counts complete searches. The [reverse scan](testdata/bench/reversefn/main.go) counts bytes in a buffer containing invalid UTF-8.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. After each spawn the sampler moves to CPU 1 while the child stays on CPU 4. Earlier runs with both processes pinned to the same CPU could observe only the launch of a short workload. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [filterfn](testdata/bench/results/linux-amd64-v66-filterfn.json) | Ordinary | 19.56 (19.469–19.645) | 21.08 | 25.77 | 19.18 | 96.5 | 1,668.0 (24/24) | 214,400,489 | 13.45 |
| [filterfn](testdata/bench/results/linux-amd64-v66-filterfn.json) | Stock | 19.62 (19.517–19.749) | 23.67 | 42.75 | 19.25 | 95.1 | 1,668.0 (24/24) | 213,795,291 | 14.40 |
| [filterfn](testdata/bench/results/linux-amd64-v66-filterfn.json) | Ownership | 17.27 (17.156–17.342) | 20.01 | 24.55 | 17.04 | 97.3 | 100.0 (24/24) | 242,826,556 | 12.93 |
| [boundfn](testdata/bench/results/linux-amd64-v66-boundfn.json) | Ordinary | 1.92 (1.904–1.937) | 2.38 | 3.23 | 1.66 | 85.6 | 1,656.0 (24/24) | 136,543,467 | 10.62 |
| [boundfn](testdata/bench/results/linux-amd64-v66-boundfn.json) | Stock | 1.92 (1.900–1.938) | 2.32 | 3.69 | 1.66 | 86.1 | 1,656.0 (24/24) | 136,708,562 | 11.56 |
| [boundfn](testdata/bench/results/linux-amd64-v66-boundfn.json) | Ownership | 2.09 (2.071–2.099) | 2.40 | 2.94 | 1.91 | 90.5 | 96.0 (24/24) | 125,598,059 | 10.00 |
| [reversefn](testdata/bench/results/linux-amd64-v66-reversefn.json) | Ordinary | 10.67 (10.577–10.723) | 11.57 | 12.95 | 10.36 | 96.6 | 1,688.0 (24/24) | 393,236,688 | 8.55 |
| [reversefn](testdata/bench/results/linux-amd64-v66-reversefn.json) | Stock | 10.70 (10.616–10.746) | 11.85 | 13.68 | 10.40 | 97.2 | 1,688.0 (24/24) | 392,089,233 | 9.40 |
| [reversefn](testdata/bench/results/linux-amd64-v66-reversefn.json) | Ownership | 18.39 (18.284–18.478) | 19.56 | 20.74 | 18.18 | 97.7 | 20.0 (24/24) | 228,070,707 | 9.03 |
| [searchfn](testdata/bench/results/linux-amd64-v66-searchfn.json) | Ordinary | 4.15 (4.115–4.199) | 4.84 | 8.12 | 3.88 | 91.3 | 1,668.0 (24/24) | 63,144,193 | 8.94 |
| [searchfn](testdata/bench/results/linux-amd64-v66-searchfn.json) | Stock | 4.12 (4.091–4.167) | 4.73 | 6.24 | 3.85 | 91.7 | 1,668.0 (24/24) | 63,561,479 | 9.85 |
| [searchfn](testdata/bench/results/linux-amd64-v66-searchfn.json) | Ownership | 6.38 (6.349–6.410) | 6.86 | 7.41 | 6.19 | 97.0 | 48.0 (24/24) | 41,060,348 | 8.90 |
| [readbytes](testdata/bench/results/linux-amd64-v66-readbytes.json) | Ordinary | 3.67 (3.630–3.698) | 4.25 | 5.63 | 3.33 | 90.7 | 5,820.0 (24/24) | 1,143,075,790 | 10.75 |
| [readbytes](testdata/bench/results/linux-amd64-v66-readbytes.json) | Stock | 3.63 (3.606–3.662) | 4.53 | 5.82 | 3.30 | 85.0 | 5,858.0 (24/24) | 1,154,013,132 | 11.52 |
| [readbytes](testdata/bench/results/linux-amd64-v66-readbytes.json) | Ownership | 0.60 (0.590–0.600) | 0.72 | 0.75 | 0.42 | 70.8 | 100.0 (24/24) | 7,046,550,264 | 14.85 |
| [readtext](testdata/bench/results/linux-amd64-v66-readtext.json) | Ordinary | 5.67 (5.608–5.718) | 6.63 | 24.15 | 5.33 | 93.3 | 5,950.0 (24/24) | 739,460,912 | 10.72 |
| [readtext](testdata/bench/results/linux-amd64-v66-readtext.json) | Stock | 5.64 (5.593–5.689) | 6.79 | 33.11 | 5.29 | 87.7 | 5,948.0 (24/24) | 743,478,396 | 11.50 |
| [readtext](testdata/bench/results/linux-amd64-v66-readtext.json) | Ownership | 1.39 (1.387–1.404) | 1.62 | 2.32 | 1.21 | 86.8 | 100.0 (24/24) | 3,011,610,071 | 14.75 |
| [entryupdate](testdata/bench/results/linux-amd64-v66-entryupdate.json) | Ordinary | 3.83 (3.786–3.865) | 4.42 | 5.52 | 3.52 | 92.1 | 3,274.0 (24/24) | 17,131,174 | 9.13 |
| [entryupdate](testdata/bench/results/linux-amd64-v66-entryupdate.json) | Stock | 3.82 (3.782–3.857) | 4.40 | 5.78 | 3.52 | 91.7 | 3,234.0 (24/24) | 17,173,142 | 10.09 |
| [entryupdate](testdata/bench/results/linux-amd64-v66-entryupdate.json) | Ownership | 2.18 (2.167–2.201) | 2.58 | 4.28 | 2.00 | 84.4 | 84.0 (24/24) | 30,094,267 | 9.28 |
| [helperbatch](testdata/bench/results/linux-amd64-v66-helperbatch.json) | Ordinary | 59.67 (59.434–59.900) | 74.57 | 112.91 | 59.14 | 96.5 | 1,916.0 (24/24) | 1,687,070,162 | 8.48 |
| [helperbatch](testdata/bench/results/linux-amd64-v66-helperbatch.json) | Stock | 59.57 (59.439–59.842) | 69.72 | 97.23 | 59.10 | 98.1 | 1,916.0 (24/24) | 1,689,936,830 | 9.94 |
| [helperbatch](testdata/bench/results/linux-amd64-v66-helperbatch.json) | Ownership | 29.75 (29.636–29.927) | 35.35 | 69.47 | 29.51 | 96.6 | 556.0 (24/24) | 3,384,020,805 | 9.14 |
| [parallel4](testdata/bench/results/linux-amd64-v66-parallel4.json) | Ordinary | 38.25 (38.112–38.395) | 41.62 | 46.83 | 37.82 | 98.5 | 1,668.0 (24/24) | 1,673,013,859 | 8.38 |
| [parallel4](testdata/bench/results/linux-amd64-v66-parallel4.json) | Stock | 38.22 (38.119–38.385) | 40.65 | 42.27 | 37.82 | 98.5 | 1,668.0 (24/24) | 1,674,305,796 | 9.73 |
| [parallel4](testdata/bench/results/linux-amd64-v66-parallel4.json) | Ownership | 18.45 (18.403–18.550) | 20.27 | 25.40 | 18.24 | 96.9 | 128.0 (24/24) | 3,468,171,412 | 8.60 |
| [threadrelay](testdata/bench/results/linux-amd64-v66-threadrelay.json) | Ordinary | 6.11 (6.050–6.160) | 7.33 | 10.54 | 5.81 | 94.1 | 1,664.0 (24/24) | 21,461,544 | 9.76 |
| [threadrelay](testdata/bench/results/linux-amd64-v66-threadrelay.json) | Stock | 6.08 (6.040–6.124) | 6.96 | 9.09 | 5.79 | 95.0 | 1,664.0 (24/24) | 21,549,195 | 10.65 |
| [threadrelay](testdata/bench/results/linux-amd64-v66-threadrelay.json) | Ownership | 3.24 (3.213–3.268) | 3.71 | 4.34 | 3.04 | 93.7 | 128.0 (24/24) | 40,478,314 | 10.36 |

Seven of ten workloads used less median CPU time and finished sooner in ownership mode than in ordinary Go. Filtering improved from 19.56 to 17.27 ms. All ten had lower median sampled peak RSS and smaller executables. Every group had readings in all 24 launches. Nine had lower p99 process latency.

The three median regressions were the returned counter (1.92 to 2.09 ms), binary search (4.15 to 6.38 ms) and the reverse scan (10.67 to 18.39 ms). The reverse scan also had higher p99 latency (12.95 to 20.74 ms). A [second run](testdata/bench/results/linux-amd64-v66-reversefn-repeat.json) of the same binaries measured 10.63 and 18.41 ms at the median. The measurements include callback dispatch, decoding and startup. They do not isolate the cost of collection.

Checked builds linked faster for all ten programs. They spent more time compiling the main package in seven, by up to 38%. With the flag off, median compiler time was lower than stock in all ten cases, and sampled compiler RSS was 1.2% to 3.0% higher. Ordinary linker time for the reverse scan exceeded stock by 2.6% on the first run (66.59 vs 64.90 ms). The repeat measured 67.13 vs 65.17 ms.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| filterfn | Ordinary | 13.45 | 13.11 | 21,644.0 | 59.94 | 58.79 | 44,530.0 | 1,903,154 |
| filterfn | Stock | 14.40 | 13.77 | 21,392.0 | 60.07 | 58.83 | 44,160.0 | 1,903,154 |
| filterfn | Ownership | 12.93 | 12.61 | 22,806.0 | 23.87 | 22.97 | 33,380.0 | 114,823 |
| boundfn | Ordinary | 10.62 | 10.31 | 20,716.0 | 59.19 | 58.00 | 44,206.0 | 1,892,217 |
| boundfn | Stock | 11.56 | 11.07 | 20,146.0 | 60.48 | 59.13 | 44,038.0 | 1,892,217 |
| boundfn | Ownership | 10.00 | 9.75 | 21,918.0 | 23.89 | 23.15 | 33,384.0 | 108,923 |
| reversefn | Ordinary | 8.55 | 8.26 | 20,474.0 | 66.59 | 65.39 | 48,070.0 | 1,912,211 |
| reversefn | Stock | 9.40 | 8.92 | 19,966.0 | 64.90 | 63.42 | 47,832.0 | 1,912,211 |
| reversefn | Ownership | 9.03 | 8.77 | 21,772.0 | 22.20 | 21.35 | 31,620.0 | 43,679 |
| searchfn | Ordinary | 8.94 | 8.69 | 20,726.0 | 59.87 | 58.65 | 45,474.0 | 1,893,727 |
| searchfn | Stock | 9.85 | 9.36 | 20,348.0 | 60.67 | 59.40 | 45,436.0 | 1,893,727 |
| searchfn | Ownership | 8.90 | 8.64 | 21,872.0 | 22.18 | 21.41 | 32,412.0 | 55,672 |
| readbytes | Ordinary | 10.75 | 10.46 | 21,460.0 | 67.40 | 66.11 | 47,962.0 | 1,949,389 |
| readbytes | Stock | 11.52 | 11.03 | 21,062.0 | 68.53 | 67.03 | 47,572.0 | 1,949,389 |
| readbytes | Ownership | 14.85 | 14.51 | 23,960.0 | 24.28 | 23.36 | 33,276.0 | 115,072 |
| readtext | Ordinary | 10.72 | 10.43 | 21,432.0 | 64.31 | 63.07 | 48,156.0 | 1,958,718 |
| readtext | Stock | 11.50 | 11.00 | 21,048.0 | 65.07 | 63.76 | 48,120.0 | 1,958,718 |
| readtext | Ownership | 14.75 | 14.38 | 23,760.0 | 24.08 | 23.13 | 33,188.0 | 115,132 |
| entryupdate | Ordinary | 9.13 | 8.85 | 20,484.0 | 59.35 | 58.20 | 43,760.0 | 1,903,859 |
| entryupdate | Stock | 10.09 | 9.56 | 19,944.0 | 60.44 | 59.07 | 44,042.0 | 1,903,859 |
| entryupdate | Ownership | 9.28 | 9.02 | 22,060.0 | 22.72 | 21.84 | 32,840.0 | 75,694 |
| helperbatch | Ordinary | 8.48 | 8.18 | 20,124.0 | 59.87 | 58.61 | 43,476.0 | 1,892,067 |
| helperbatch | Stock | 9.94 | 9.36 | 19,648.0 | 60.97 | 59.58 | 43,918.0 | 1,892,067 |
| helperbatch | Ownership | 9.14 | 8.81 | 21,818.0 | 24.11 | 23.20 | 33,374.0 | 108,728 |
| parallel4 | Ordinary | 8.38 | 8.07 | 20,212.0 | 58.96 | 57.69 | 43,552.0 | 1,891,939 |
| parallel4 | Stock | 9.73 | 9.25 | 19,628.0 | 60.13 | 58.77 | 44,016.0 | 1,891,939 |
| parallel4 | Ownership | 8.60 | 8.26 | 21,722.0 | 23.80 | 22.93 | 33,426.0 | 108,712 |
| threadrelay | Ordinary | 9.76 | 9.45 | 20,436.0 | 64.37 | 63.03 | 44,396.0 | 1,892,597 |
| threadrelay | Stock | 10.65 | 10.09 | 19,854.0 | 65.31 | 63.93 | 43,450.0 | 1,892,597 |
| threadrelay | Ownership | 10.36 | 10.03 | 22,092.0 | 25.04 | 24.02 | 33,466.0 | 110,255 |

```sh
for w in filterfn boundfn reversefn searchfn readbytes readtext entryupdate helperbatch parallel4 threadrelay
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204 --sampler-cpu 1
done
```

### Loop alignment on v67

The [discard workload](testdata/bench/discardio/main.go) regressed on v65. In the checked reader, assembler padding before a compare and branch ran on every byte. The [alignment change](../ssagen/ownership.go) moves the padding outside a rotated loop when the body has no fallthrough entry, the body and test form a two-block cycle and neither contains a call. Profile-guided alignment retains priority. The ordinary build path is unchanged.

To isolate the change, start with two builds of [v66](https://github.com/yaseralnajjar/go/commit/9f029d5151d88538248d62645d33cf7e4424c07b) and apply just the v67 changes in `cmd/compile/internal/ssagen` to the second build. In each source tree, run `bin/go install cmd/compile`. The reports record both compiler hashes and the shared linker hash. Use the v67 harness with both toolchains.

```sh
for w in discardio copybuffer readbytes filterfn searchfn
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$ALIGNED/bin/go" --workload "$w" --baseline-ownership-go "$BASE/bin/go" --samples 204 --sampler-cpu 1
done
```

Each round runs both checked binaries, alternating which goes first. The changes are medians of the 204 within-round differences in milliseconds. Parentheses give 95% sign intervals for each median. Negative values indicate improvement. The p99 columns are separate estimates without confidence intervals.

| Workload | Before ms | After ms | Paired wall change ms | Paired CPU change ms | Before p99 ms | After p99 ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| [discardio](testdata/bench/results/linux-amd64-v67-alignment-discardio.json) | 10.02 | 5.15 | -4.8227 (-4.9100 to -4.7518) | -4.8130 (-4.8790 to -4.7600) | 15.20 | 9.81 |
| [copybuffer](testdata/bench/results/linux-amd64-v67-alignment-copybuffer.json) | 2.73 | 2.73 | +0.0027 (-0.0122 to +0.0140) | +0.0055 (-0.0100 to +0.0170) | 4.74 | 4.81 |
| [readbytes](testdata/bench/results/linux-amd64-v67-alignment-readbytes.json) | 0.60 | 0.60 | +0.0023 (-0.0128 to +0.0103) | +0.0000 (-0.0060 to +0.0040) | 1.05 | 1.06 |
| [filterfn](testdata/bench/results/linux-amd64-v67-alignment-filterfn.json) | 17.12 | 17.19 | +0.0260 (-0.0333 to +0.0859) | +0.0145 (-0.0150 to +0.0820) | 26.30 | 28.76 |
| [searchfn](testdata/bench/results/linux-amd64-v67-alignment-searchfn.json) | 6.33 | 6.33 | +0.0002 (-0.0198 to +0.0319) | +0.0045 (-0.0240 to +0.0180) | 7.82 | 8.33 |

The discard workload took 10.02 ms at the median before alignment and 5.15 ms afterward. Its paired CPU result also improved. For the other four workloads the intervals for both paired changes include zero. Their p99 estimates rose, by up to 2.46 ms in the filter. These samples do not establish a tail latency improvement across workloads.

The [size comparison](testdata/bench/results/linux-amd64-v67-alignment-size.json) covers all 182 v66 programs at GOAMD64=v1. Each pair lists the original and aligned results as file bytes and the GNU `size` text column, which includes read-only data. The median change in each measure was zero. Total file size fell by 48 bytes. The largest file increase was 48 bytes. The text column grew by 1,195 bytes in total and by less than 0.76% in every program.

### Resident memory during repeated work on v67

The [sustained benchmark](testdata/bench/steady.py) measures [replacement](testdata/bench/steady/replace.go) in batches of one million operations, [map churn](testdata/bench/steady/churn.go) in batches of 131,072 operations at two working set sizes and [task groups](testdata/bench/steady/workers.go) in batches of 8,192 jobs at two group widths. Each case uses 12 fresh processes per mode and measurement, four warm-up batches and 24 measured batches. Both ordinary builds must match the stock binaries byte for byte. One and four CPUs refer to the process affinity mask and GOMAXPROCS.

Throughput uses the median time for 24 batches. Latency percentiles pool 288 checkpoint intervals and include pipe and scheduling overhead. CPU time covers the entire child process, including startup and warm-up operations. A separate run blocks the child at each checkpoint while the parent reads Linux `smaps_rollup`. RSS is the median of per-process medians. It includes stacks and retained pages. It can miss peaks within a batch.

For each process, fit a line to the 24 resident sizes and report the fitted change over all 23 intervals. The upper limit uses a one-sided 95% sign bound on the median of 12 fitted changes, assuming independent runs. The preselected budget is one 4 KiB page over the measured window. The bound applies to each case separately. A short flat window cannot establish that memory stays bounded indefinitely. The allocation ledger independently checks logical lifetimes.

| Case | CPUs | Mode | Operations/s | CPU ns/op | Batch p50 ms | p95 ms | p99 ms | RSS KiB | Change KiB | Upper KiB | Budget |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| [replace-1](testdata/bench/results/linux-amd64-v67-steady-1.json) | 1 | ordinary | 98,026,220 | 10.27 | 10.050 | 11.692 | 20.086 | 6,458.0 | 6.52 | 123.76 | over |
| [replace-1](testdata/bench/results/linux-amd64-v67-steady-1.json) | 1 | stock | 97,728,299 | 10.36 | 10.153 | 12.354 | 14.838 | 6,404.0 | 8.98 | 45.32 | over |
| [replace-1](testdata/bench/results/linux-amd64-v67-steady-1.json) | 1 | ownership | 115,634,900 | 8.67 | 8.538 | 11.890 | 14.044 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v67-steady-1.json) | 1 | ordinary | 43,856,526 | 23.33 | 2.946 | 3.287 | 5.166 | 1,656.0 | 0.00 | 9.52 | over |
| [churn-256](testdata/bench/results/linux-amd64-v67-steady-1.json) | 1 | stock | 44,116,834 | 23.14 | 2.948 | 3.231 | 3.830 | 1,660.0 | 0.00 | 6.40 | over |
| [churn-256](testdata/bench/results/linux-amd64-v67-steady-1.json) | 1 | ownership | 68,805,069 | 14.52 | 1.894 | 2.385 | 3.697 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v67-steady-1.json) | 1 | ordinary | 36,121,001 | 28.56 | 3.602 | 4.043 | 6.880 | 1,940.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v67-steady-1.json) | 1 | stock | 35,871,280 | 28.55 | 3.607 | 3.994 | 6.382 | 1,940.0 | 0.00 | 3.80 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v67-steady-1.json) | 1 | ownership | 47,359,674 | 21.37 | 2.739 | 3.608 | 5.785 | 230.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v67-steady-1.json) | 1 | ordinary | 5,147,087 | 202.79 | 1.523 | 1.941 | 3.656 | 6,152.0 | 1347.72 | 1434.12 | over |
| [workers-8](testdata/bench/results/linux-amd64-v67-steady-1.json) | 1 | stock | 5,210,139 | 198.57 | 1.517 | 2.459 | 10.464 | 6,212.0 | 1476.92 | 1856.04 | over |
| [workers-8](testdata/bench/results/linux-amd64-v67-steady-1.json) | 1 | ownership | 9,557,995 | 104.72 | 0.831 | 0.953 | 1.062 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v67-steady-1.json) | 1 | ordinary | 5,732,147 | 182.39 | 1.357 | 1.800 | 2.860 | 6,446.0 | 1440.44 | 1565.12 | over |
| [workers-128](testdata/bench/results/linux-amd64-v67-steady-1.json) | 1 | stock | 5,747,675 | 179.65 | 1.356 | 1.826 | 3.274 | 6,501.0 | 1518.24 | 1606.52 | over |
| [workers-128](testdata/bench/results/linux-amd64-v67-steady-1.json) | 1 | ownership | 10,295,571 | 97.64 | 0.780 | 0.880 | 1.341 | 220.0 | 0.00 | 0.00 | pass |
| [replace-1](testdata/bench/results/linux-amd64-v67-steady-4.json) | 4 | ordinary | 93,326,739 | 12.62 | 10.441 | 14.804 | 27.390 | 7,071.0 | 17.22 | 99.72 | over |
| [replace-1](testdata/bench/results/linux-amd64-v67-steady-4.json) | 4 | stock | 96,554,751 | 11.60 | 10.169 | 13.336 | 19.007 | 7,063.0 | 81.46 | 230.04 | over |
| [replace-1](testdata/bench/results/linux-amd64-v67-steady-4.json) | 4 | ownership | 118,106,453 | 8.52 | 8.413 | 9.796 | 13.895 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v67-steady-4.json) | 4 | ordinary | 43,839,201 | 23.42 | 2.967 | 3.408 | 5.902 | 1,794.0 | 0.00 | 5.12 | over |
| [churn-256](testdata/bench/results/linux-amd64-v67-steady-4.json) | 4 | stock | 44,512,233 | 23.33 | 2.927 | 3.216 | 5.730 | 1,784.0 | 4.76 | 5.60 | over |
| [churn-256](testdata/bench/results/linux-amd64-v67-steady-4.json) | 4 | ownership | 68,253,647 | 14.77 | 1.874 | 2.103 | 2.396 | 82.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v67-steady-4.json) | 4 | ordinary | 35,905,337 | 28.69 | 3.603 | 4.048 | 5.334 | 2,080.0 | 1.60 | 8.80 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v67-steady-4.json) | 4 | stock | 36,616,760 | 28.28 | 3.549 | 4.085 | 5.995 | 2,068.0 | 3.76 | 6.52 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v67-steady-4.json) | 4 | ownership | 47,446,999 | 21.53 | 2.692 | 3.410 | 4.516 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v67-steady-4.json) | 4 | ordinary | 3,163,299 | 445.95 | 2.596 | 5.668 | 7.251 | 6,908.0 | 1690.50 | 1979.16 | over |
| [workers-8](testdata/bench/results/linux-amd64-v67-steady-4.json) | 4 | stock | 3,361,465 | 402.67 | 2.515 | 3.925 | 5.475 | 6,932.0 | 1675.40 | 1778.32 | over |
| [workers-8](testdata/bench/results/linux-amd64-v67-steady-4.json) | 4 | ownership | 9,662,216 | 105.56 | 0.837 | 1.042 | 1.904 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v67-steady-4.json) | 4 | ordinary | 4,408,084 | 346.73 | 1.683 | 3.331 | 5.044 | 7,344.0 | 1545.40 | 1821.28 | over |
| [workers-128](testdata/bench/results/linux-amd64-v67-steady-4.json) | 4 | stock | 4,548,756 | 331.60 | 1.668 | 4.203 | 4.910 | 7,321.0 | 1715.36 | 2015.56 | over |
| [workers-128](testdata/bench/results/linux-amd64-v67-steady-4.json) | 4 | ownership | 9,998,548 | 101.39 | 0.796 | 0.951 | 1.438 | 220.0 | 0.00 | 0.00 | pass |

All ten v67 ownership cases met the 4 KiB budget. The upper bound on growth was zero in each case. Median resident memory ranged from 40 to 230 KiB. The ordinary and stock builds met the budget for churn with 4,096 keys on one CPU. The other nine configurations exceeded it in both builds. These measurements describe a fixed window. Retained pages alone cannot establish a leak.

Ownership throughput was 18% to 205% higher than ordinary throughput. CPU time per operation and batch p99 were lower in all ten cases. For eight workers on four CPUs, p99 fell from 7.25 to 1.90 ms. The one-CPU replacement case, which had a higher p99 on [v66](#resident-memory-during-repeated-work-on-v66), measured 20.09 ms in ordinary mode and 14.04 ms in ownership mode on this run.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
```

### Whole process and build costs on v67

The [select workload](testdata/bench/packetselect/main.go) sends a record to one of two queues and checks the received fields. The [buffered pipeline](testdata/bench/viewpipe/main.go) fills 4,094 bytes in each record. Two workers extend each payload to 4,096 bytes and sum its contents. In both cases an operation is one message.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. After each spawn the sampler moves to CPU 1 while the child stays on CPU 4. Earlier runs with both processes pinned to the same CPU could observe only the launch of a short workload. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [packetselect](testdata/bench/results/linux-amd64-v67-packetselect.json) | Ordinary | 11.95 (11.889–12.025) | 13.61 | 23.82 | 11.61 | 96.8 | 3,400.0 (24/24) | 2,742,861 | 11.97 |
| [packetselect](testdata/bench/results/linux-amd64-v67-packetselect.json) | Stock | 11.98 (11.892–12.064) | 14.61 | 31.19 | 11.63 | 94.3 | 3,396.0 (24/24) | 2,734,569 | 12.22 |
| [packetselect](testdata/bench/results/linux-amd64-v67-packetselect.json) | Ownership | 4.82 (4.805–4.846) | 5.31 | 6.20 | 4.63 | 95.9 | 100.0 (24/24) | 6,792,327 | 13.04 |
| [viewpipe](testdata/bench/results/linux-amd64-v67-viewpipe.json) | Ordinary | 68.27 (67.916–68.554) | 76.47 | 151.36 | 67.56 | 97.4 | 6,482.0 (24/24) | 240,004 | 11.57 |
| [viewpipe](testdata/bench/results/linux-amd64-v67-viewpipe.json) | Stock | 68.12 (67.827–68.548) | 82.57 | 131.04 | 67.48 | 97.4 | 6,506.0 (24/24) | 240,518 | 11.97 |
| [viewpipe](testdata/bench/results/linux-amd64-v67-viewpipe.json) | Ownership | 41.50 (41.338–41.615) | 46.50 | 84.63 | 41.24 | 97.1 | 160.0 (24/24) | 394,760 | 11.06 |
| [discardio](testdata/bench/results/linux-amd64-v67-discardio.json) | Ordinary | 6.77 (6.734–6.800) | 7.47 | 9.38 | 6.49 | 95.7 | 1,658.0 (24/24) | 2,477,982,248 | 9.20 |
| [discardio](testdata/bench/results/linux-amd64-v67-discardio.json) | Stock | 6.72 (6.690–6.770) | 7.43 | 10.26 | 6.46 | 92.8 | 1,656.0 (24/24) | 2,497,389,213 | 9.73 |
| [discardio](testdata/bench/results/linux-amd64-v67-discardio.json) | Ownership | 5.04 (5.023–5.062) | 5.54 | 6.01 | 4.86 | 96.4 | 48.0 (24/24) | 3,330,534,799 | 12.47 |
| [copybuffer](testdata/bench/results/linux-amd64-v67-copybuffer.json) | Ordinary | 5.05 (5.020–5.069) | 5.52 | 6.16 | 4.77 | 93.9 | 1,680.0 (24/24) | 3,324,094,666 | 9.99 |
| [copybuffer](testdata/bench/results/linux-amd64-v67-copybuffer.json) | Stock | 5.02 (4.998–5.046) | 5.51 | 6.63 | 4.75 | 94.3 | 1,680.0 (24/24) | 3,345,162,173 | 10.56 |
| [copybuffer](testdata/bench/results/linux-amd64-v67-copybuffer.json) | Ownership | 2.73 (2.711–2.738) | 3.01 | 4.79 | 2.55 | 93.0 | 48.0 (24/24) | 6,155,126,478 | 13.07 |
| [readbytes](testdata/bench/results/linux-amd64-v67-readbytes.json) | Ordinary | 3.59 (3.562–3.611) | 3.97 | 4.35 | 3.25 | 90.0 | 5,812.0 (24/24) | 1,168,031,127 | 11.06 |
| [readbytes](testdata/bench/results/linux-amd64-v67-readbytes.json) | Stock | 3.58 (3.546–3.607) | 4.08 | 5.59 | 3.24 | 85.0 | 5,784.0 (24/24) | 1,172,816,729 | 11.24 |
| [readbytes](testdata/bench/results/linux-amd64-v67-readbytes.json) | Ownership | 0.59 (0.585–0.594) | 0.68 | 1.03 | 0.41 | 69.8 | 100 (23/24) | 7,113,456,877 | 15.26 |
| [filterfn](testdata/bench/results/linux-amd64-v67-filterfn.json) | Ordinary | 19.57 (19.483–19.621) | 24.00 | 62.24 | 19.21 | 94.6 | 1,668.0 (24/24) | 214,357,158 | 14.06 |
| [filterfn](testdata/bench/results/linux-amd64-v67-filterfn.json) | Stock | 19.60 (19.492–19.738) | 22.39 | 31.44 | 19.25 | 97.2 | 1,668.0 (24/24) | 214,017,132 | 14.51 |
| [filterfn](testdata/bench/results/linux-amd64-v67-filterfn.json) | Ownership | 17.22 (17.109–17.335) | 21.04 | 31.99 | 16.99 | 96.6 | 100.0 (24/24) | 243,508,578 | 13.61 |
| [searchfn](testdata/bench/results/linux-amd64-v67-searchfn.json) | Ordinary | 4.09 (4.057–4.111) | 4.72 | 6.50 | 3.82 | 91.7 | 1,668.0 (24/24) | 64,168,379 | 9.32 |
| [searchfn](testdata/bench/results/linux-amd64-v67-searchfn.json) | Stock | 4.08 (4.056–4.132) | 4.76 | 6.68 | 3.81 | 91.7 | 1,668.0 (24/24) | 64,243,029 | 9.82 |
| [searchfn](testdata/bench/results/linux-amd64-v67-searchfn.json) | Ownership | 6.31 (6.283–6.350) | 6.92 | 10.39 | 6.12 | 96.7 | 48.0 (24/24) | 41,519,462 | 9.34 |
| [entryupdate](testdata/bench/results/linux-amd64-v67-entryupdate.json) | Ordinary | 3.84 (3.809–3.873) | 4.51 | 8.23 | 3.54 | 89.8 | 3,258.0 (24/24) | 17,075,073 | 9.59 |
| [entryupdate](testdata/bench/results/linux-amd64-v67-entryupdate.json) | Stock | 3.81 (3.786–3.837) | 4.34 | 5.95 | 3.52 | 91.8 | 3,266.0 (24/24) | 17,191,793 | 10.08 |
| [entryupdate](testdata/bench/results/linux-amd64-v67-entryupdate.json) | Ownership | 2.18 (2.156–2.192) | 2.46 | 3.66 | 1.99 | 91.7 | 84.0 (24/24) | 30,082,850 | 9.93 |
| [parallel4](testdata/bench/results/linux-amd64-v67-parallel4.json) | Ordinary | 38.64 (38.453–38.861) | 43.17 | 64.59 | 38.26 | 97.3 | 1,668.0 (24/24) | 1,656,347,407 | 8.97 |
| [parallel4](testdata/bench/results/linux-amd64-v67-parallel4.json) | Stock | 38.46 (38.372–38.661) | 41.72 | 48.03 | 38.06 | 98.1 | 1,666.0 (24/24) | 1,664,074,308 | 9.84 |
| [parallel4](testdata/bench/results/linux-amd64-v67-parallel4.json) | Ownership | 18.62 (18.549–18.698) | 20.21 | 22.91 | 18.40 | 97.8 | 128.0 (24/24) | 3,437,980,722 | 9.22 |
| [threadrelay](testdata/bench/results/linux-amd64-v67-threadrelay.json) | Ordinary | 6.06 (6.042–6.121) | 6.91 | 8.86 | 5.80 | 89.2 | 1,664.0 (24/24) | 21,612,126 | 10.14 |
| [threadrelay](testdata/bench/results/linux-amd64-v67-threadrelay.json) | Stock | 6.08 (6.044–6.122) | 6.82 | 8.41 | 5.79 | 95.1 | 1,664.0 (24/24) | 21,559,473 | 10.53 |
| [threadrelay](testdata/bench/results/linux-amd64-v67-threadrelay.json) | Ownership | 3.24 (3.225–3.272) | 3.72 | 5.87 | 3.04 | 94.2 | 128.0 (24/24) | 40,496,849 | 10.80 |

Nine of the ten workloads on v67 had lower median wall time, median CPU time and p99 latency in ownership mode. Selecting a destination for each record took 4.82 ms at the median, down from 11.95 ms. The buffered pipeline took 41.50 ms, down from 68.27 ms. Searching with a callback still cost more. Its median rose from 4.09 to 6.31 ms, CPU time from 3.82 to 6.12 ms and p99 from 6.50 to 10.39 ms. The [alignment comparison](testdata/bench/results/linux-amd64-v67-alignment-searchfn.json) isolates the loop layout change from the other differences between the compilers.

Every checked executable was smaller and had lower median sampled peak RSS. At least 23 of 24 launches per mode and workload yielded a memory sample. Compiling the main package took longer in eight cases, by up to 38% on readbytes. The checked link took less time in all ten. The checked executable includes a smaller runtime with fewer capabilities.

With ownership disabled, median compilation took 1.6% to 8.8% less time than stock Go. Median link time ranged from 1.6% lower to 0.4% higher. Measured compiler peak memory varied from 0.5% lower to 2.3% higher. Linker peak memory increased by 0.2% to 2.4%. The executables were byte-identical. Single-host timings cannot establish an absence of regressions on other targets.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| packetselect | Ordinary | 11.97 | 11.55 | 21,034.0 | 67.49 | 66.21 | 52,644.0 | 1,931,687 |
| packetselect | Stock | 12.22 | 11.68 | 20,772.0 | 68.09 | 66.55 | 52,388.0 | 1,931,687 |
| packetselect | Ownership | 13.04 | 12.54 | 23,366.0 | 24.61 | 23.61 | 33,550.0 | 116,320 |
| viewpipe | Ordinary | 11.57 | 11.16 | 20,396.0 | 59.24 | 58.02 | 44,272.0 | 1,896,976 |
| viewpipe | Stock | 11.97 | 11.43 | 20,300.0 | 59.65 | 58.32 | 43,574.0 | 1,896,976 |
| viewpipe | Ownership | 11.06 | 10.60 | 21,892.0 | 23.92 | 22.88 | 33,542.0 | 110,420 |
| discardio | Ordinary | 9.20 | 8.85 | 20,214.0 | 62.22 | 60.91 | 46,236.0 | 1,940,717 |
| discardio | Stock | 9.73 | 9.32 | 20,280.0 | 62.57 | 61.19 | 45,816.0 | 1,940,717 |
| discardio | Ownership | 12.47 | 12.02 | 22,474.0 | 22.34 | 21.46 | 32,170.0 | 55,924 |
| copybuffer | Ordinary | 9.99 | 9.63 | 20,906.0 | 61.82 | 60.46 | 46,032.0 | 1,911,866 |
| copybuffer | Stock | 10.56 | 10.08 | 20,432.0 | 62.39 | 61.01 | 45,672.0 | 1,911,866 |
| copybuffer | Ownership | 13.07 | 12.59 | 22,468.0 | 22.58 | 21.61 | 32,100.0 | 60,696 |
| readbytes | Ordinary | 11.06 | 10.68 | 20,956.0 | 66.36 | 65.12 | 47,516.0 | 1,949,389 |
| readbytes | Stock | 11.24 | 10.79 | 21,058.0 | 67.43 | 66.08 | 47,376.0 | 1,949,389 |
| readbytes | Ownership | 15.26 | 14.82 | 23,732.0 | 24.03 | 23.14 | 33,272.0 | 115,080 |
| filterfn | Ordinary | 14.06 | 13.58 | 21,448.0 | 59.75 | 58.47 | 44,358.0 | 1,903,154 |
| filterfn | Stock | 14.51 | 13.90 | 21,398.0 | 60.37 | 58.94 | 44,130.0 | 1,903,154 |
| filterfn | Ownership | 13.61 | 13.12 | 22,564.0 | 23.87 | 22.89 | 33,372.0 | 114,823 |
| searchfn | Ordinary | 9.32 | 8.95 | 20,404.0 | 59.41 | 58.18 | 45,466.0 | 1,893,727 |
| searchfn | Stock | 9.82 | 9.33 | 20,348.0 | 59.16 | 57.95 | 45,354.0 | 1,893,727 |
| searchfn | Ownership | 9.34 | 8.98 | 21,770.0 | 22.15 | 21.20 | 32,502.0 | 55,672 |
| entryupdate | Ordinary | 9.59 | 9.21 | 20,170.0 | 60.01 | 58.80 | 44,378.0 | 1,903,859 |
| entryupdate | Stock | 10.08 | 9.60 | 19,958.0 | 60.03 | 58.74 | 43,356.0 | 1,903,859 |
| entryupdate | Ownership | 9.93 | 9.52 | 21,784.0 | 22.87 | 21.93 | 32,580.0 | 75,694 |
| parallel4 | Ordinary | 8.97 | 8.61 | 19,874.0 | 60.02 | 58.66 | 44,028.0 | 1,891,939 |
| parallel4 | Stock | 9.84 | 9.31 | 19,626.0 | 60.45 | 59.08 | 43,494.0 | 1,891,939 |
| parallel4 | Ownership | 9.22 | 8.77 | 21,532.0 | 24.30 | 23.34 | 33,416.0 | 108,704 |
| threadrelay | Ordinary | 10.14 | 9.74 | 20,230.0 | 62.62 | 61.28 | 44,450.0 | 1,892,597 |
| threadrelay | Stock | 10.53 | 10.02 | 19,930.0 | 63.50 | 62.02 | 43,428.0 | 1,892,597 |
| threadrelay | Ownership | 10.80 | 10.34 | 21,910.0 | 24.79 | 23.76 | 33,432.0 | 110,247 |

```sh
for w in packetselect viewpipe discardio copybuffer readbytes filterfn searchfn entryupdate parallel4 threadrelay
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204 --sampler-cpu 1
done
```

### Resident memory during repeated work on v68

The [sustained benchmark](testdata/bench/steady.py) measures [replacement](testdata/bench/steady/replace.go) in batches of one million operations, [map churn](testdata/bench/steady/churn.go) in batches of 131,072 operations at two working set sizes and [task groups](testdata/bench/steady/workers.go) in batches of 8,192 jobs at two group widths. Each case uses 12 fresh processes per mode and measurement, four warm-up batches and 24 measured batches. Both ordinary builds must match the stock binaries byte for byte. One and four CPUs refer to the process affinity mask and GOMAXPROCS.

Throughput uses the median time for 24 batches. Latency percentiles pool 288 checkpoint intervals and include pipe and scheduling overhead. CPU time covers the entire child process, including startup and warm-up operations. A separate run blocks the child at each checkpoint while the parent reads Linux `smaps_rollup`. RSS is the median of per-process medians. It includes stacks and retained pages. It can miss peaks within a batch.

For each process, fit a line to the 24 resident sizes and report the fitted change over all 23 intervals. The upper limit uses a one-sided 95% sign bound on the median of 12 fitted changes, assuming independent runs. The preselected budget is one 4 KiB page over the measured window. The bound applies to each case separately. A short flat window cannot establish that memory stays bounded indefinitely. The allocation ledger independently checks logical lifetimes.

| Case | CPUs | Mode | Operations/s | CPU ns/op | Batch p50 ms | p95 ms | p99 ms | RSS KiB | Change KiB | Upper KiB | Budget |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| [replace-1](testdata/bench/results/linux-amd64-v68-steady-1.json) | 1 | ordinary | 99,779,266 | 10.16 | 9.965 | 11.426 | 13.458 | 6,424.0 | 5.08 | 41.72 | over |
| [replace-1](testdata/bench/results/linux-amd64-v68-steady-1.json) | 1 | stock | 97,868,770 | 10.30 | 9.982 | 11.638 | 14.322 | 6,362.0 | 8.38 | 25.20 | over |
| [replace-1](testdata/bench/results/linux-amd64-v68-steady-1.json) | 1 | ownership | 116,966,392 | 8.57 | 8.458 | 9.751 | 12.301 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v68-steady-1.json) | 1 | ordinary | 43,758,768 | 23.40 | 2.967 | 3.534 | 4.978 | 1,660.0 | 0.00 | 6.40 | over |
| [churn-256](testdata/bench/results/linux-amd64-v68-steady-1.json) | 1 | stock | 43,353,744 | 23.57 | 2.996 | 3.347 | 3.678 | 1,660.0 | 0.00 | 5.40 | over |
| [churn-256](testdata/bench/results/linux-amd64-v68-steady-1.json) | 1 | ownership | 67,789,609 | 15.08 | 1.935 | 2.293 | 3.982 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v68-steady-1.json) | 1 | ordinary | 35,662,120 | 28.67 | 3.643 | 4.490 | 7.301 | 1,936.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v68-steady-1.json) | 1 | stock | 35,506,072 | 28.81 | 3.627 | 4.067 | 7.680 | 1,938.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v68-steady-1.json) | 1 | ownership | 47,071,389 | 21.60 | 2.759 | 3.468 | 5.955 | 230.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v68-steady-1.json) | 1 | ordinary | 5,482,100 | 190.59 | 1.432 | 1.792 | 3.099 | 6,220.0 | 1466.12 | 1482.64 | over |
| [workers-8](testdata/bench/results/linux-amd64-v68-steady-1.json) | 1 | stock | 5,567,194 | 190.07 | 1.436 | 1.792 | 1.916 | 6,212.0 | 1435.00 | 1849.64 | over |
| [workers-8](testdata/bench/results/linux-amd64-v68-steady-1.json) | 1 | ownership | 9,678,075 | 103.58 | 0.835 | 0.937 | 1.217 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v68-steady-1.json) | 1 | ordinary | 5,769,986 | 180.65 | 1.337 | 1.804 | 2.357 | 6,406.0 | 1480.00 | 1904.64 | over |
| [workers-128](testdata/bench/results/linux-amd64-v68-steady-1.json) | 1 | stock | 5,734,024 | 182.39 | 1.361 | 2.382 | 3.738 | 6,461.0 | 1466.18 | 1565.12 | over |
| [workers-128](testdata/bench/results/linux-amd64-v68-steady-1.json) | 1 | ownership | 9,985,050 | 100.33 | 0.803 | 0.903 | 1.912 | 220.0 | 0.00 | 0.00 | pass |
| [replace-1](testdata/bench/results/linux-amd64-v68-steady-4.json) | 4 | ordinary | 94,158,859 | 11.86 | 10.359 | 14.266 | 28.985 | 6,982.0 | 54.48 | 410.40 | over |
| [replace-1](testdata/bench/results/linux-amd64-v68-steady-4.json) | 4 | stock | 94,158,960 | 12.16 | 10.513 | 14.082 | 23.997 | 7,071.0 | 36.88 | 149.44 | over |
| [replace-1](testdata/bench/results/linux-amd64-v68-steady-4.json) | 4 | ownership | 118,328,281 | 8.48 | 8.430 | 9.553 | 11.138 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v68-steady-4.json) | 4 | ordinary | 44,528,237 | 23.36 | 2.927 | 3.273 | 5.748 | 1,792.0 | 4.28 | 5.60 | over |
| [churn-256](testdata/bench/results/linux-amd64-v68-steady-4.json) | 4 | stock | 44,436,688 | 23.71 | 2.962 | 3.277 | 4.510 | 1,790.0 | 2.38 | 7.96 | over |
| [churn-256](testdata/bench/results/linux-amd64-v68-steady-4.json) | 4 | ownership | 67,012,719 | 14.96 | 1.857 | 2.425 | 3.909 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v68-steady-4.json) | 4 | ordinary | 35,926,462 | 28.95 | 3.607 | 4.234 | 6.123 | 2,076.0 | 3.80 | 5.72 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v68-steady-4.json) | 4 | stock | 36,245,997 | 28.60 | 3.581 | 4.048 | 4.585 | 2,076.0 | 1.60 | 6.40 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v68-steady-4.json) | 4 | ownership | 47,046,669 | 21.93 | 2.741 | 3.682 | 4.399 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v68-steady-4.json) | 4 | ordinary | 3,016,428 | 466.77 | 2.584 | 3.816 | 5.366 | 6,949.0 | 1679.50 | 1947.20 | over |
| [workers-8](testdata/bench/results/linux-amd64-v68-steady-4.json) | 4 | stock | 3,302,296 | 401.33 | 2.519 | 3.913 | 6.423 | 6,952.0 | 1728.54 | 1929.56 | over |
| [workers-8](testdata/bench/results/linux-amd64-v68-steady-4.json) | 4 | ownership | 9,485,075 | 106.87 | 0.845 | 1.173 | 5.372 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v68-steady-4.json) | 4 | ordinary | 3,931,937 | 364.52 | 1.912 | 4.483 | 5.091 | 7,324.0 | 1716.68 | 1924.20 | over |
| [workers-128](testdata/bench/results/linux-amd64-v68-steady-4.json) | 4 | stock | 3,795,630 | 439.90 | 1.844 | 4.672 | 6.039 | 7,268.0 | 1670.34 | 1823.60 | over |
| [workers-128](testdata/bench/results/linux-amd64-v68-steady-4.json) | 4 | ownership | 9,980,746 | 102.27 | 0.812 | 0.956 | 1.125 | 220.0 | 0.00 | 0.00 | pass |

All ten v68 ownership cases met the 4 KiB budget. The upper bound on growth was zero in each case. Median resident memory ranged from 40 to 230 KiB. Both other modes met the budget for churn with 4,096 keys on one CPU and exceeded it in the remaining nine cases. Retained pages alone do not demonstrate a leak.

Across these ten cases ownership throughput was 17% to 214% higher. CPU time per operation fell by 16% to 77%. Nine p99 measurements fell. For eight workers on four CPUs the measured p99 changed from 5.366 ms to 5.372 ms despite higher throughput. For 128 workers on four CPUs the p99 changed from 5.091 ms to 1.125 ms.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
```

### Whole process and build costs on v68

The [descriptor workload](testdata/bench/fdwrite/main.go) writes 4 MiB in 4,096-byte blocks. The harness checks the full output digest before timing writes to /dev/null. Its throughput counts bytes. [Path validation](testdata/bench/pathvalid/main.go) counts paths and [mode formatting](testdata/bench/filemode/main.go) counts formatted strings. The [closure workload](testdata/bench/boundfn/main.go) counts calls to run, each of which uses one environment three times.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. After each spawn the sampler moves to CPU 1 while the child stays on CPU 4. Earlier runs with both processes pinned to the same CPU could observe only the launch of a short workload. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [fdwrite](testdata/bench/results/linux-amd64-v68-fdwrite.json) | Ordinary | 2.61 (2.594–2.631) | 3.04 | 7.30 | 2.35 | 80.8 | 1,656.0 (24/24) | 1,608,089,093 | 10.27 |
| [fdwrite](testdata/bench/results/linux-amd64-v68-fdwrite.json) | Stock | 2.61 (2.593–2.623) | 3.07 | 4.67 | 2.35 | 89.4 | 1,656.0 (24/24) | 1,610,070,306 | 10.39 |
| [fdwrite](testdata/bench/results/linux-amd64-v68-fdwrite.json) | Ownership | 1.54 (1.528–1.548) | 1.72 | 1.94 | 1.37 | 88.8 | 48.0 (24/24) | 2,723,266,329 | 9.87 |
| [pathvalid](testdata/bench/results/linux-amd64-v68-pathvalid.json) | Ordinary | 5.64 (5.600–5.665) | 6.15 | 7.15 | 5.36 | 94.9 | 1,636.0 (24/24) | 23,254,436 | 7.98 |
| [pathvalid](testdata/bench/results/linux-amd64-v68-pathvalid.json) | Stock | 5.61 (5.585–5.655) | 6.43 | 9.06 | 5.34 | 94.1 | 1,636.0 (24/24) | 23,356,389 | 8.59 |
| [pathvalid](testdata/bench/results/linux-amd64-v68-pathvalid.json) | Ownership | 4.79 (4.777–4.814) | 5.23 | 5.44 | 4.62 | 96.2 | 24.0 (24/24) | 27,335,782 | 8.42 |
| [filemode](testdata/bench/results/linux-amd64-v68-filemode.json) | Ordinary | 7.16 (7.134–7.206) | 7.75 | 11.94 | 6.86 | 93.5 | 2,842.0 (24/24) | 9,152,756 | 7.83 |
| [filemode](testdata/bench/results/linux-amd64-v68-filemode.json) | Stock | 7.16 (7.138–7.196) | 7.64 | 11.64 | 6.86 | 92.9 | 2,840.0 (24/24) | 9,158,867 | 8.40 |
| [filemode](testdata/bench/results/linux-amd64-v68-filemode.json) | Ownership | 3.81 (3.791–3.825) | 4.17 | 4.50 | 3.63 | 89.4 | 40 (23/24) | 17,207,472 | 10.21 |
| [boundfn](testdata/bench/results/linux-amd64-v68-boundfn.json) | Ordinary | 1.92 (1.903–1.937) | 2.20 | 2.60 | 1.65 | 86.4 | 1,656.0 (24/24) | 136,665,336 | 11.31 |
| [boundfn](testdata/bench/results/linux-amd64-v68-boundfn.json) | Stock | 1.94 (1.918–1.965) | 2.24 | 3.02 | 1.67 | 86.2 | 1,656.0 (24/24) | 135,181,622 | 11.67 |
| [boundfn](testdata/bench/results/linux-amd64-v68-boundfn.json) | Ownership | 0.84 (0.833–0.842) | 1.00 | 1.17 | 0.66 | 79.3 | 96.0 (24/24) | 313,676,125 | 10.74 |
| [reversefn](testdata/bench/results/linux-amd64-v68-reversefn.json) | Ordinary | 10.47 (10.404–10.541) | 12.67 | 19.86 | 10.17 | 96.3 | 1,688.0 (24/24) | 400,746,362 | 8.94 |
| [reversefn](testdata/bench/results/linux-amd64-v68-reversefn.json) | Stock | 10.46 (10.404–10.491) | 11.40 | 18.74 | 10.17 | 95.2 | 1,690.0 (24/24) | 400,935,104 | 9.36 |
| [reversefn](testdata/bench/results/linux-amd64-v68-reversefn.json) | Ownership | 4.07 (4.052–4.090) | 4.46 | 4.99 | 3.88 | 95.5 | 20.0 (24/24) | 1,031,227,404 | 9.71 |
| [searchfn](testdata/bench/results/linux-amd64-v68-searchfn.json) | Ordinary | 4.10 (4.060–4.144) | 5.31 | 6.23 | 3.82 | 92.9 | 1,668.0 (24/24) | 63,999,195 | 9.52 |
| [searchfn](testdata/bench/results/linux-amd64-v68-searchfn.json) | Stock | 4.11 (4.082–4.140) | 4.92 | 6.51 | 3.85 | 91.4 | 1,668.0 (24/24) | 63,834,764 | 9.88 |
| [searchfn](testdata/bench/results/linux-amd64-v68-searchfn.json) | Ownership | 3.29 (3.263–3.307) | 4.59 | 6.31 | 3.11 | 94.1 | 48.0 (24/24) | 79,718,075 | 9.67 |
| [entryupdate](testdata/bench/results/linux-amd64-v68-entryupdate.json) | Ordinary | 3.80 (3.778–3.830) | 4.20 | 4.55 | 3.50 | 92.1 | 3,266.0 (24/24) | 17,252,486 | 9.80 |
| [entryupdate](testdata/bench/results/linux-amd64-v68-entryupdate.json) | Stock | 3.81 (3.786–3.831) | 4.36 | 6.01 | 3.51 | 86.8 | 3,260.0 (24/24) | 17,184,549 | 10.02 |
| [entryupdate](testdata/bench/results/linux-amd64-v68-entryupdate.json) | Ownership | 2.18 (2.161–2.191) | 2.43 | 3.15 | 1.99 | 91.6 | 84.0 (24/24) | 30,119,536 | 10.02 |
| [viewpipe](testdata/bench/results/linux-amd64-v68-viewpipe.json) | Ordinary | 68.85 (68.523–69.377) | 76.91 | 131.80 | 68.22 | 96.6 | 6,396.0 (24/24) | 237,951 | 11.88 |
| [viewpipe](testdata/bench/results/linux-amd64-v68-viewpipe.json) | Stock | 68.90 (68.539–69.198) | 76.41 | 149.71 | 68.21 | 96.8 | 6,436.0 (24/24) | 237,804 | 12.05 |
| [viewpipe](testdata/bench/results/linux-amd64-v68-viewpipe.json) | Ownership | 42.53 (42.305–42.736) | 47.85 | 82.88 | 42.27 | 97.9 | 160.0 (24/24) | 385,194 | 11.34 |
| [parallel4](testdata/bench/results/linux-amd64-v68-parallel4.json) | Ordinary | 38.17 (38.022–38.329) | 42.83 | 86.59 | 37.75 | 96.9 | 1,664.0 (24/24) | 1,676,757,121 | 9.18 |
| [parallel4](testdata/bench/results/linux-amd64-v68-parallel4.json) | Stock | 38.20 (38.078–38.368) | 41.30 | 81.33 | 37.80 | 97.2 | 1,664.0 (24/24) | 1,675,448,482 | 9.73 |
| [parallel4](testdata/bench/results/linux-amd64-v68-parallel4.json) | Ownership | 18.51 (18.448–18.587) | 20.79 | 28.85 | 18.29 | 96.4 | 128.0 (24/24) | 3,457,971,597 | 9.13 |
| [threadrelay](testdata/bench/results/linux-amd64-v68-threadrelay.json) | Ordinary | 6.02 (5.985–6.059) | 6.50 | 7.07 | 5.75 | 95.4 | 1,664.0 (24/24) | 21,768,599 | 10.06 |
| [threadrelay](testdata/bench/results/linux-amd64-v68-threadrelay.json) | Stock | 6.04 (6.007–6.088) | 6.83 | 8.11 | 5.76 | 92.8 | 1,664.0 (24/24) | 21,683,073 | 10.33 |
| [threadrelay](testdata/bench/results/linux-amd64-v68-threadrelay.json) | Ownership | 3.17 (3.155–3.193) | 3.53 | 4.00 | 2.99 | 94.3 | 128.0 (24/24) | 41,304,330 | 10.74 |

In all ten v68 workloads the checked program used less median CPU time and finished 15% to 61% sooner at the median. Reverse search took 4.07 ms compared with 10.47 ms. The callback search that had a higher median on v67 took 3.29 ms compared with 4.10 ms. Its p99 remained slightly higher at 6.31 ms compared with 6.23 ms. The other nine p99 measurements fell.

All ten checked executions had lower median sampled peak RSS. At least 23 of the 24 launches per mode and workload yielded a reading. The checked compiler took longer in six cases. Formatting mode bits had the largest increase, from 7.83 to 10.21 ms. All ten checked programs linked faster and had smaller executables. Their runtime supports fewer operations.

With ownership disabled the executables matched stock Go byte for byte. Median compilation took 1.2% to 7.1% less time, while median link time ranged from 2.8% lower to 1.9% higher. The higher link time on reverse search had disjoint median intervals and warrants tracking. Sampled compiler peak memory was 1.2% to 4.3% higher. Linker peak memory ranged from 0.3% lower to 1.3% higher. These single-host measurements leave the ordinary toolchain memory cost open for further investigation.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| fdwrite | Ordinary | 10.27 | 9.85 | 21,964.0 | 65.41 | 64.04 | 47,762.0 | 1,949,887 |
| fdwrite | Stock | 10.39 | 9.88 | 21,498.0 | 66.32 | 64.96 | 47,270.0 | 1,949,887 |
| fdwrite | Ownership | 9.87 | 9.44 | 22,934.0 | 22.44 | 21.63 | 32,560.0 | 128,246 |
| pathvalid | Ordinary | 7.98 | 7.60 | 20,402.0 | 65.32 | 64.01 | 50,054.0 | 1,954,265 |
| pathvalid | Stock | 8.59 | 8.15 | 19,764.0 | 65.87 | 64.36 | 49,612.0 | 1,954,265 |
| pathvalid | Ownership | 8.42 | 8.02 | 21,680.0 | 21.82 | 20.90 | 31,598.0 | 43,229 |
| filemode | Ordinary | 7.83 | 7.47 | 20,348.0 | 65.20 | 64.00 | 49,970.0 | 1,953,617 |
| filemode | Stock | 8.40 | 7.92 | 19,708.0 | 65.60 | 64.18 | 49,720.0 | 1,953,617 |
| filemode | Ownership | 10.21 | 9.72 | 22,472.0 | 21.93 | 21.07 | 33,112 | 62,026 |
| boundfn | Ordinary | 11.31 | 10.88 | 21,008.0 | 60.59 | 59.20 | 44,226.0 | 1,892,217 |
| boundfn | Stock | 11.67 | 11.18 | 20,136.0 | 60.84 | 59.44 | 44,084.0 | 1,892,217 |
| boundfn | Ownership | 10.74 | 10.28 | 21,964.0 | 24.18 | 23.27 | 33,246.0 | 109,155 |
| reversefn | Ordinary | 8.94 | 8.53 | 20,654.0 | 65.19 | 63.94 | 48,170.0 | 1,912,211 |
| reversefn | Stock | 9.36 | 8.83 | 19,992 | 63.98 | 62.71 | 47,708.0 | 1,912,211 |
| reversefn | Ownership | 9.71 | 9.25 | 21,772.0 | 22.03 | 21.14 | 31,586.0 | 43,599 |
| searchfn | Ordinary | 9.52 | 9.07 | 20,858.0 | 60.96 | 59.59 | 45,534.0 | 1,893,727 |
| searchfn | Stock | 9.88 | 9.40 | 20,354.0 | 60.84 | 59.40 | 45,444.0 | 1,893,727 |
| searchfn | Ownership | 9.67 | 9.18 | 22,254.0 | 22.38 | 21.49 | 32,596.0 | 55,504 |
| entryupdate | Ordinary | 9.80 | 9.38 | 20,362.0 | 59.92 | 58.78 | 44,152.0 | 1,903,859 |
| entryupdate | Stock | 10.02 | 9.53 | 19,958.0 | 59.83 | 58.64 | 43,590.0 | 1,903,859 |
| entryupdate | Ownership | 10.02 | 9.59 | 21,978.0 | 22.97 | 21.97 | 32,738.0 | 75,662 |
| viewpipe | Ordinary | 11.88 | 11.37 | 20,564.0 | 60.18 | 59.03 | 44,082.0 | 1,896,976 |
| viewpipe | Stock | 12.05 | 11.51 | 20,312.0 | 60.03 | 58.80 | 44,088.0 | 1,896,976 |
| viewpipe | Ownership | 11.34 | 10.79 | 22,282.0 | 23.99 | 23.00 | 33,292.0 | 110,703 |
| parallel4 | Ordinary | 9.18 | 8.73 | 20,222.0 | 59.26 | 58.16 | 43,766.0 | 1,891,939 |
| parallel4 | Stock | 9.73 | 9.22 | 19,628.0 | 59.74 | 58.45 | 43,880.0 | 1,891,939 |
| parallel4 | Ownership | 9.13 | 8.71 | 21,668.0 | 23.94 | 22.99 | 33,320.0 | 109,107 |
| threadrelay | Ordinary | 10.06 | 9.68 | 20,394.0 | 60.35 | 59.06 | 44,470.0 | 1,892,597 |
| threadrelay | Stock | 10.33 | 9.88 | 19,858.0 | 62.12 | 60.73 | 44,188.0 | 1,892,597 |
| threadrelay | Ownership | 10.74 | 10.31 | 22,542.0 | 23.97 | 23.02 | 33,322.0 | 110,458 |

```sh
for w in fdwrite pathvalid filemode boundfn reversefn searchfn entryupdate viewpipe parallel4 threadrelay
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204 --sampler-cpu 1
done
```

### Resident memory during repeated work on v69

The [sustained benchmark](testdata/bench/steady.py) measures [replacement](testdata/bench/steady/replace.go) in batches of one million operations, [map churn](testdata/bench/steady/churn.go) in batches of 131,072 operations at two working set sizes and [task groups](testdata/bench/steady/workers.go) in batches of 8,192 jobs at two group widths. Each case uses 12 fresh processes per mode and measurement, four warm-up batches and 24 measured batches. Both ordinary builds must match the stock binaries byte for byte. One and four CPUs refer to the process affinity mask and GOMAXPROCS.

Throughput uses the median time for 24 batches. Latency percentiles pool 288 checkpoint intervals and include pipe and scheduling overhead. CPU time covers the entire child process, including startup and warm-up operations. A separate run blocks the child at each checkpoint while the parent reads Linux `smaps_rollup`. RSS is the median of per-process medians. It includes stacks and retained pages. It can miss peaks within a batch.

For each process, fit a line to the 24 resident sizes and report the fitted change over all 23 intervals. The upper limit uses a one-sided 95% sign bound on the median of 12 fitted changes, assuming independent runs. The preselected budget is one 4 KiB page over the measured window. The bound applies to each case separately. A short flat window cannot establish that memory stays bounded indefinitely. The allocation ledger independently checks logical lifetimes.

| Case | CPUs | Mode | Operations/s | CPU ns/op | Batch p50 ms | p95 ms | p99 ms | RSS KiB | Change KiB | Upper KiB | Budget |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| [replace-1](testdata/bench/results/linux-amd64-v69-steady-1.json) | 1 | ordinary | 96,768,881 | 10.34 | 10.076 | 12.014 | 15.324 | 6,324.0 | 10.48 | 33.12 | over |
| [replace-1](testdata/bench/results/linux-amd64-v69-steady-1.json) | 1 | stock | 98,242,227 | 10.28 | 9.965 | 11.617 | 13.918 | 6,486.0 | 9.08 | 35.36 | over |
| [replace-1](testdata/bench/results/linux-amd64-v69-steady-1.json) | 1 | ownership | 116,920,741 | 8.60 | 8.482 | 9.851 | 12.058 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v69-steady-1.json) | 1 | ordinary | 44,596,618 | 22.89 | 2.936 | 3.207 | 5.970 | 1,660.0 | 0.00 | 5.72 | over |
| [churn-256](testdata/bench/results/linux-amd64-v69-steady-1.json) | 1 | stock | 44,770,579 | 22.82 | 2.926 | 3.057 | 5.760 | 1,658.0 | 0.00 | 9.52 | over |
| [churn-256](testdata/bench/results/linux-amd64-v69-steady-1.json) | 1 | ownership | 69,984,353 | 14.34 | 1.858 | 2.143 | 2.744 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v69-steady-1.json) | 1 | ordinary | 36,714,047 | 27.95 | 3.555 | 3.821 | 7.021 | 1,940.0 | 0.00 | 3.80 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v69-steady-1.json) | 1 | stock | 36,399,412 | 28.24 | 3.582 | 5.534 | 14.820 | 1,940.0 | 0.00 | 5.40 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v69-steady-1.json) | 1 | ownership | 48,018,126 | 21.14 | 2.651 | 3.211 | 5.109 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v69-steady-1.json) | 1 | ordinary | 5,377,513 | 193.21 | 1.481 | 1.900 | 3.398 | 6,168.0 | 1360.52 | 1520.64 | over |
| [workers-8](testdata/bench/results/linux-amd64-v69-steady-1.json) | 1 | stock | 5,429,091 | 193.97 | 1.457 | 1.831 | 2.951 | 6,198.0 | 1400.64 | 1876.16 | over |
| [workers-8](testdata/bench/results/linux-amd64-v69-steady-1.json) | 1 | ownership | 9,658,100 | 103.88 | 0.836 | 0.939 | 1.046 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v69-steady-1.json) | 1 | ordinary | 5,840,511 | 179.62 | 1.343 | 1.842 | 2.895 | 6,377.0 | 1353.02 | 1878.80 | over |
| [workers-128](testdata/bench/results/linux-amd64-v69-steady-1.json) | 1 | stock | 5,855,962 | 182.94 | 1.354 | 1.916 | 4.067 | 6,403.0 | 1397.82 | 1903.84 | over |
| [workers-128](testdata/bench/results/linux-amd64-v69-steady-1.json) | 1 | ownership | 10,032,501 | 99.81 | 0.805 | 0.893 | 1.085 | 220.0 | 0.00 | 0.00 | pass |
| [replace-1](testdata/bench/results/linux-amd64-v69-steady-4.json) | 4 | ordinary | 97,522,942 | 11.53 | 10.100 | 12.320 | 15.450 | 6,986.0 | 94.08 | 315.36 | over |
| [replace-1](testdata/bench/results/linux-amd64-v69-steady-4.json) | 4 | stock | 97,669,866 | 11.53 | 10.070 | 13.358 | 20.736 | 7,094.0 | 29.72 | 129.40 | over |
| [replace-1](testdata/bench/results/linux-amd64-v69-steady-4.json) | 4 | ownership | 116,949,605 | 8.53 | 8.418 | 9.809 | 18.532 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v69-steady-4.json) | 4 | ordinary | 44,901,039 | 23.19 | 2.906 | 3.153 | 5.078 | 1,788.0 | 4.76 | 4.76 | over |
| [churn-256](testdata/bench/results/linux-amd64-v69-steady-4.json) | 4 | stock | 44,355,608 | 23.04 | 2.928 | 3.325 | 4.526 | 1,792.0 | 4.54 | 10.36 | over |
| [churn-256](testdata/bench/results/linux-amd64-v69-steady-4.json) | 4 | ownership | 68,615,326 | 14.71 | 1.882 | 2.207 | 3.355 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v69-steady-4.json) | 4 | ordinary | 36,532,736 | 28.85 | 3.569 | 3.961 | 4.345 | 2,088.0 | 2.86 | 5.60 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v69-steady-4.json) | 4 | stock | 36,054,274 | 28.89 | 3.576 | 4.187 | 5.399 | 2,092.0 | 0.00 | 3.80 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v69-steady-4.json) | 4 | ownership | 48,422,003 | 21.16 | 2.684 | 4.124 | 5.226 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v69-steady-4.json) | 4 | ordinary | 3,462,062 | 383.87 | 2.337 | 3.637 | 5.719 | 6,909.0 | 1716.18 | 2040.20 | over |
| [workers-8](testdata/bench/results/linux-amd64-v69-steady-4.json) | 4 | stock | 3,528,267 | 374.50 | 2.368 | 3.204 | 3.909 | 6,945.0 | 1685.58 | 1949.40 | over |
| [workers-8](testdata/bench/results/linux-amd64-v69-steady-4.json) | 4 | ownership | 9,514,319 | 106.68 | 0.841 | 1.036 | 1.116 | 120.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v69-steady-4.json) | 4 | ordinary | 3,817,328 | 452.94 | 1.972 | 4.677 | 5.423 | 7,410.0 | 1739.30 | 1976.76 | over |
| [workers-128](testdata/bench/results/linux-amd64-v69-steady-4.json) | 4 | stock | 3,688,254 | 421.15 | 2.005 | 5.218 | 7.504 | 7,318.0 | 1726.58 | 1838.24 | over |
| [workers-128](testdata/bench/results/linux-amd64-v69-steady-4.json) | 4 | ownership | 9,910,979 | 103.60 | 0.806 | 0.927 | 2.777 | 220.0 | 0.00 | 0.00 | pass |

All ten v69 ownership cases met the 4 KiB growth budget. Median resident memory ranged from 40 to 228 KiB and the upper bound on growth was zero in each case. Ordinary Go met the budget for churn with 4,096 keys on one CPU, and stock Go met it for that workload on four CPUs. Retained pages alone do not demonstrate a leak.

Compared with ordinary Go, ownership throughput was 20% to 175% higher and CPU time per operation fell by 17% to 77%. Eight p99 measurements fell. Two rose on four CPUs. Single-object replacement went from 15.450 to 18.532 ms and churn with 4,096 keys went from 4.345 to 5.226 ms.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
```

### Whole process and build costs on v69

The [forwarding workload](testdata/bench/forwardpipe/main.go) counts items sent through three queues. [Worker conversion](testdata/bench/workerpipe/main.go), [slice handoff](testdata/bench/slicepipe/main.go) and [deferred close](testdata/bench/deferpipe/main.go) count messages. [List replacement](testdata/bench/prefixinit/main.go) counts payloads, [iteration selection](testdata/bench/pickslot/main.go) counts loop iterations and [map selection](testdata/bench/tablepick/main.go) counts calls to update.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. After each spawn the sampler moves to CPU 1 while the child stays on CPU 4. Earlier runs with both processes pinned to the same CPU could observe only the launch of a short workload. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [prefixinit](testdata/bench/results/linux-amd64-v69-prefixinit.json) | Ordinary | 1.03 (1.018–1.037) | 1.46 | 2.57 | 0.78 | 74.2 | 1,656 (23/24) | 63,835,860 | 8.68 |
| [prefixinit](testdata/bench/results/linux-amd64-v69-prefixinit.json) | Stock | 1.03 (1.013–1.037) | 1.36 | 2.32 | 0.77 | 75.1 | 1,656 (23/24) | 63,835,860 | 9.35 |
| [prefixinit](testdata/bench/results/linux-amd64-v69-prefixinit.json) | Ownership | 1.47 (1.463–1.484) | 1.80 | 2.46 | 1.29 | 87.1 | 28.0 (24/24) | 44,496,181 | 11.03 |
| [pickslot](testdata/bench/results/linux-amd64-v69-pickslot.json) | Ordinary | 2.98 (2.951–3.003) | 3.35 | 3.67 | 2.70 | 90.4 | 2,680.0 (24/24) | 21,987,025 | 7.75 |
| [pickslot](testdata/bench/results/linux-amd64-v69-pickslot.json) | Stock | 2.99 (2.965–3.014) | 3.60 | 5.66 | 2.70 | 88.6 | 2,692.0 (24/24) | 21,904,080 | 8.28 |
| [pickslot](testdata/bench/results/linux-amd64-v69-pickslot.json) | Ownership | 1.37 (1.358–1.381) | 1.66 | 2.54 | 1.19 | 87.4 | 24.0 (24/24) | 47,856,879 | 8.13 |
| [tablepick](testdata/bench/results/linux-amd64-v69-tablepick.json) | Ordinary | 3.75 (3.717–3.785) | 4.74 | 15.66 | 3.47 | 83.5 | 2,196.0 (24/24) | 4,367,586 | 8.75 |
| [tablepick](testdata/bench/results/linux-amd64-v69-tablepick.json) | Stock | 3.74 (3.709–3.780) | 4.91 | 7.67 | 3.46 | 91.3 | 2,200.0 (24/24) | 4,379,700 | 10.06 |
| [tablepick](testdata/bench/results/linux-amd64-v69-tablepick.json) | Ownership | 0.86 (0.854–0.872) | 1.10 | 1.81 | 0.68 | 71.3 | 24.0 (24/24) | 18,981,945 | 9.13 |
| [deferpipe](testdata/bench/results/linux-amd64-v69-deferpipe.json) | Ordinary | 3.87 (3.795–3.952) | 4.48 | 5.59 | 3.59 | 92.8 | 1,916.0 (24/24) | 8,475,570 | 8.50 |
| [deferpipe](testdata/bench/results/linux-amd64-v69-deferpipe.json) | Stock | 3.85 (3.777–3.937) | 4.63 | 5.66 | 3.58 | 91.6 | 1,916.0 (24/24) | 8,514,199 | 9.77 |
| [deferpipe](testdata/bench/results/linux-amd64-v69-deferpipe.json) | Ownership | 2.25 (2.232–2.260) | 2.55 | 2.78 | 2.06 | 91.9 | 96 (23/24) | 14,580,505 | 8.88 |
| [slicepipe](testdata/bench/results/linux-amd64-v69-slicepipe.json) | Ordinary | 4.45 (4.340–4.543) | 5.20 | 7.40 | 4.16 | 93.3 | 2,700.0 (24/24) | 7,361,952 | 10.22 |
| [slicepipe](testdata/bench/results/linux-amd64-v69-slicepipe.json) | Stock | 4.46 (4.364–4.548) | 5.07 | 5.79 | 4.18 | 93.3 | 2,690.0 (24/24) | 7,342,226 | 10.97 |
| [slicepipe](testdata/bench/results/linux-amd64-v69-slicepipe.json) | Ownership | 2.48 (2.468–2.495) | 2.73 | 3.62 | 2.29 | 92.5 | 100.0 (24/24) | 13,214,909 | 10.28 |
| [workerpipe](testdata/bench/results/linux-amd64-v69-workerpipe.json) | Ordinary | 5.40 (5.310–5.491) | 7.24 | 8.88 | 5.09 | 94.3 | 2,848.0 (24/24) | 3,031,958 | 11.13 |
| [workerpipe](testdata/bench/results/linux-amd64-v69-workerpipe.json) | Stock | 5.41 (5.338–5.476) | 6.72 | 9.49 | 5.10 | 94.3 | 2,876.0 (24/24) | 3,029,900 | 11.91 |
| [workerpipe](testdata/bench/results/linux-amd64-v69-workerpipe.json) | Ownership | 2.51 (2.499–2.531) | 2.99 | 4.03 | 2.33 | 92.1 | 104.0 (24/24) | 6,519,733 | 11.01 |
| [forwardpipe](testdata/bench/results/linux-amd64-v69-forwardpipe.json) | Ordinary | 11.48 (11.419–11.562) | 12.52 | 14.67 | 11.15 | 97.1 | 2,736.0 (24/24) | 2,853,156 | 10.44 |
| [forwardpipe](testdata/bench/results/linux-amd64-v69-forwardpipe.json) | Stock | 11.40 (11.323–11.477) | 12.57 | 16.45 | 11.07 | 94.6 | 2,740.0 (24/24) | 2,873,831 | 11.18 |
| [forwardpipe](testdata/bench/results/linux-amd64-v69-forwardpipe.json) | Ownership | 6.26 (6.219–6.311) | 7.16 | 7.91 | 6.08 | 96.8 | 116.0 (24/24) | 5,232,929 | 10.48 |
| [searchfn](testdata/bench/results/linux-amd64-v69-searchfn.json) | Ordinary | 4.14 (4.092–4.186) | 5.57 | 6.87 | 3.87 | 92.7 | 1,668.0 (24/24) | 63,373,445 | 9.00 |
| [searchfn](testdata/bench/results/linux-amd64-v69-searchfn.json) | Stock | 4.15 (4.112–4.195) | 6.09 | 10.63 | 3.87 | 84.9 | 1,668.0 (24/24) | 63,125,414 | 9.92 |
| [searchfn](testdata/bench/results/linux-amd64-v69-searchfn.json) | Ownership | 3.30 (3.269–3.310) | 3.88 | 6.40 | 3.10 | 94.0 | 48.0 (24/24) | 79,502,961 | 9.05 |
| [parallel4](testdata/bench/results/linux-amd64-v69-parallel4.json) | Ordinary | 38.37 (38.257–38.596) | 41.05 | 57.42 | 37.98 | 97.6 | 1,664.0 (24/24) | 1,668,118,299 | 8.76 |
| [parallel4](testdata/bench/results/linux-amd64-v69-parallel4.json) | Stock | 38.37 (38.199–38.482) | 40.65 | 43.31 | 37.95 | 98.6 | 1,668.0 (24/24) | 1,668,029,499 | 9.75 |
| [parallel4](testdata/bench/results/linux-amd64-v69-parallel4.json) | Ownership | 18.53 (18.453–18.606) | 20.27 | 26.97 | 18.31 | 97.7 | 128.0 (24/24) | 3,454,710,912 | 8.76 |
| [threadrelay](testdata/bench/results/linux-amd64-v69-threadrelay.json) | Ordinary | 6.04 (6.017–6.074) | 6.73 | 8.12 | 5.78 | 95.4 | 1,664.0 (24/24) | 21,691,325 | 9.61 |
| [threadrelay](testdata/bench/results/linux-amd64-v69-threadrelay.json) | Stock | 6.05 (6.009–6.074) | 6.58 | 10.47 | 5.77 | 94.3 | 1,664.0 (24/24) | 21,673,477 | 10.41 |
| [threadrelay](testdata/bench/results/linux-amd64-v69-threadrelay.json) | Ownership | 3.17 (3.158–3.200) | 3.66 | 4.15 | 2.99 | 94.3 | 128.0 (24/24) | 41,324,098 | 10.22 |

Nine of the ten v69 workloads used less CPU time and finished sooner at the median in ownership mode. The pipeline with three queues fell from 11.48 to 6.26 ms. Replacing a private list was slower at 1.47 ms compared with 1.03 ms, with median CPU time rising from 0.78 to 1.29 ms. Its ledger tracks 65,536 separately owned payloads. These results warrant testing whether the compiler can safely store unobserved payloads by value.

All ten checked executions had lower measured p99 and lower median sampled peak RSS than ordinary builds. The sampler observed at least 23 of 24 runs for every workload and mode. Eight checked compilations took longer. The largest increase was 27% for list replacement. All ten checked programs linked faster and had smaller executables. They use a more limited runtime.

With ownership disabled the executable bytes matched stock Go. Compilation times were 6.4% to 13.0% lower and link times 0.4% to 2.4% lower on this host. Median peak memory was 1.6% to 4.0% higher in the compiler and ranged from 0.8% lower to 2.9% higher in the linker. The ordinary toolchain memory cost remains open.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| prefixinit | Ordinary | 8.68 | 8.39 | 20,316.0 | 60.71 | 59.53 | 43,696.0 | 1,891,760 |
| prefixinit | Stock | 9.35 | 8.85 | 19,788.0 | 61.20 | 59.75 | 44,048.0 | 1,891,760 |
| prefixinit | Ownership | 11.03 | 10.66 | 22,520.0 | 22.58 | 21.61 | 32,372.0 | 57,054 |
| pickslot | Ordinary | 7.75 | 7.50 | 20,276.0 | 59.15 | 57.98 | 44,128.0 | 1,891,730 |
| pickslot | Stock | 8.28 | 7.87 | 19,500.0 | 59.58 | 58.29 | 43,452.0 | 1,891,730 |
| pickslot | Ownership | 8.13 | 7.85 | 21,764.0 | 21.98 | 21.07 | 32,280.0 | 49,817 |
| tablepick | Ordinary | 8.75 | 8.48 | 20,552.0 | 63.26 | 62.06 | 44,592.0 | 1,904,765 |
| tablepick | Stock | 10.06 | 9.56 | 19,928.0 | 63.70 | 62.24 | 43,326.0 | 1,904,765 |
| tablepick | Ownership | 9.13 | 8.81 | 21,934.0 | 22.55 | 21.64 | 32,246.0 | 49,965 |
| deferpipe | Ordinary | 8.50 | 8.21 | 20,200.0 | 62.76 | 61.38 | 44,502.0 | 1,892,417 |
| deferpipe | Stock | 9.77 | 9.24 | 19,700.0 | 63.19 | 61.79 | 44,186.0 | 1,892,417 |
| deferpipe | Ownership | 8.88 | 8.57 | 21,812.0 | 24.23 | 23.25 | 33,268.0 | 109,250 |
| slicepipe | Ordinary | 10.22 | 9.92 | 20,566.0 | 60.37 | 59.09 | 44,308.0 | 1,892,952 |
| slicepipe | Stock | 10.97 | 10.43 | 20,186.0 | 60.82 | 59.40 | 43,606.0 | 1,892,952 |
| slicepipe | Ownership | 10.28 | 9.92 | 22,182.0 | 24.30 | 23.42 | 33,304.0 | 110,527 |
| workerpipe | Ordinary | 11.13 | 10.77 | 20,614.0 | 61.40 | 60.08 | 44,422.0 | 1,901,348 |
| workerpipe | Stock | 11.91 | 11.31 | 20,076.0 | 62.10 | 60.49 | 44,142.0 | 1,901,348 |
| workerpipe | Ownership | 11.01 | 10.66 | 22,544.0 | 24.54 | 23.59 | 33,330.0 | 109,811 |
| forwardpipe | Ordinary | 10.44 | 10.11 | 20,484.0 | 60.37 | 59.12 | 43,976.0 | 1,896,994 |
| forwardpipe | Stock | 11.18 | 10.68 | 20,080.0 | 60.92 | 59.43 | 43,610.0 | 1,896,994 |
| forwardpipe | Ownership | 10.48 | 10.12 | 22,206.0 | 24.26 | 23.29 | 33,192.0 | 109,593 |
| searchfn | Ordinary | 9.00 | 8.69 | 20,686.0 | 60.55 | 59.34 | 45,512.0 | 1,893,727 |
| searchfn | Stock | 9.92 | 9.39 | 20,366.0 | 60.77 | 59.24 | 45,400.0 | 1,893,727 |
| searchfn | Ownership | 9.05 | 8.70 | 21,818.0 | 22.39 | 21.47 | 32,330.0 | 55,504 |
| parallel4 | Ordinary | 8.76 | 8.44 | 20,160.0 | 59.67 | 58.52 | 44,152.0 | 1,891,939 |
| parallel4 | Stock | 9.75 | 9.24 | 19,626.0 | 60.23 | 58.89 | 43,712.0 | 1,891,939 |
| parallel4 | Ownership | 8.76 | 8.42 | 21,772.0 | 24.13 | 23.16 | 33,300.0 | 109,107 |
| threadrelay | Ordinary | 9.61 | 9.35 | 20,396.0 | 60.84 | 59.53 | 44,700.0 | 1,892,597 |
| threadrelay | Stock | 10.41 | 9.88 | 19,846.0 | 62.31 | 61.08 | 44,166.0 | 1,892,597 |
| threadrelay | Ownership | 10.22 | 9.88 | 22,382.0 | 23.97 | 23.04 | 33,328.0 | 110,458 |

```sh
for w in prefixinit pickslot tablepick deferpipe slicepipe workerpipe forwardpipe searchfn parallel4 threadrelay
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204 --sampler-cpu 1
done
```

### Resident memory during repeated work on v73

The [sustained benchmark](testdata/bench/steady.py) measures [replacement](testdata/bench/steady/replace.go) in batches of one million operations, [map churn](testdata/bench/steady/churn.go) in batches of 131,072 operations at two working set sizes and [task groups](testdata/bench/steady/workers.go) in batches of 8,192 jobs at two group widths. Each case uses 12 fresh processes per mode and measurement, four warm-up batches and 24 measured batches. Both ordinary builds must match the stock binaries byte for byte. One and four CPUs refer to the process affinity mask and GOMAXPROCS.

Throughput uses the median time for 24 batches. Latency percentiles pool 288 checkpoint intervals and include pipe and scheduling overhead. CPU time covers the entire child process, including startup and warm-up operations. A separate run blocks the child at each checkpoint while the parent reads Linux `smaps_rollup`. RSS is the median of per-process medians. It includes stacks and retained pages. It can miss peaks within a batch.

For each process, fit a line to the 24 resident sizes and report the fitted change over all 23 intervals. The upper limit uses a one-sided 95% sign bound on the median of 12 fitted changes, assuming independent runs. The preselected budget is one 4 KiB page over the measured window. The bound applies to each case separately. A short flat window cannot establish that memory stays bounded indefinitely. The allocation ledger independently checks logical lifetimes.

| Case | CPUs | Mode | Operations/s | CPU ns/op | Batch p50 ms | p95 ms | p99 ms | RSS KiB | Change KiB | Upper KiB | Budget |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| [replace-1](testdata/bench/results/linux-amd64-v73-steady-1.json) | 1 | ordinary | 100,307,527 | 10.10 | 9.917 | 10.547 | 12.436 | 6,444.0 | 5.04 | 6.64 | over |
| [replace-1](testdata/bench/results/linux-amd64-v73-steady-1.json) | 1 | stock | 98,530,191 | 10.25 | 9.990 | 13.414 | 42.166 | 6,384.0 | 1.84 | 14.64 | over |
| [replace-1](testdata/bench/results/linux-amd64-v73-steady-1.json) | 1 | ownership | 116,796,070 | 8.55 | 8.469 | 11.310 | 13.917 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v73-steady-1.json) | 1 | ordinary | 43,997,756 | 23.24 | 2.931 | 3.323 | 5.802 | 1,658.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v73-steady-1.json) | 1 | stock | 44,577,530 | 23.15 | 2.935 | 3.693 | 4.130 | 1,662.0 | 0.00 | 5.72 | over |
| [churn-256](testdata/bench/results/linux-amd64-v73-steady-1.json) | 1 | ownership | 66,938,387 | 14.94 | 1.920 | 2.238 | 3.855 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v73-steady-1.json) | 1 | ordinary | 36,682,402 | 28.16 | 3.550 | 3.899 | 5.843 | 1,940.0 | 0.00 | 0.92 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v73-steady-1.json) | 1 | stock | 36,227,106 | 28.22 | 3.561 | 3.899 | 5.885 | 1,936.0 | 0.00 | 3.20 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v73-steady-1.json) | 1 | ownership | 48,199,553 | 20.97 | 2.674 | 3.171 | 3.914 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v73-steady-1.json) | 1 | ordinary | 5,099,968 | 203.48 | 1.566 | 2.124 | 5.199 | 6,200.0 | 1421.32 | 1844.80 | over |
| [workers-8](testdata/bench/results/linux-amd64-v73-steady-1.json) | 1 | stock | 5,045,670 | 205.06 | 1.572 | 2.016 | 3.281 | 6,218.0 | 1414.92 | 1461.48 | over |
| [workers-8](testdata/bench/results/linux-amd64-v73-steady-1.json) | 1 | ownership | 9,166,776 | 109.29 | 0.873 | 1.099 | 1.533 | 112.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v73-steady-1.json) | 1 | ordinary | 5,653,235 | 186.27 | 1.387 | 1.866 | 2.835 | 6,414.0 | 1393.18 | 1552.44 | over |
| [workers-128](testdata/bench/results/linux-amd64-v73-steady-1.json) | 1 | stock | 5,687,726 | 183.64 | 1.371 | 1.846 | 3.014 | 6,391.0 | 1457.38 | 1889.92 | over |
| [workers-128](testdata/bench/results/linux-amd64-v73-steady-1.json) | 1 | ownership | 9,881,702 | 101.40 | 0.812 | 0.962 | 1.131 | 220.0 | 0.00 | 0.00 | pass |
| [replace-1](testdata/bench/results/linux-amd64-v73-steady-4.json) | 4 | ordinary | 94,876,143 | 11.68 | 10.288 | 12.847 | 15.418 | 7,104.0 | -62.90 | 209.52 | over |
| [replace-1](testdata/bench/results/linux-amd64-v73-steady-4.json) | 4 | stock | 93,027,461 | 11.93 | 10.320 | 15.965 | 33.278 | 7,031.0 | 71.34 | 251.00 | over |
| [replace-1](testdata/bench/results/linux-amd64-v73-steady-4.json) | 4 | ownership | 116,696,568 | 8.60 | 8.408 | 9.399 | 13.119 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v73-steady-4.json) | 4 | ordinary | 44,452,033 | 23.16 | 2.920 | 3.238 | 3.763 | 1,792.0 | 0.00 | 5.60 | over |
| [churn-256](testdata/bench/results/linux-amd64-v73-steady-4.json) | 4 | stock | 44,817,896 | 23.19 | 2.882 | 3.325 | 6.137 | 1,800.0 | 4.72 | 8.12 | over |
| [churn-256](testdata/bench/results/linux-amd64-v73-steady-4.json) | 4 | ownership | 69,124,114 | 14.60 | 1.875 | 2.239 | 2.438 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v73-steady-4.json) | 4 | ordinary | 35,478,633 | 29.50 | 3.598 | 4.477 | 9.290 | 2,074.0 | 3.80 | 8.96 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v73-steady-4.json) | 4 | stock | 36,084,371 | 28.77 | 3.582 | 4.477 | 5.718 | 2,066.0 | 5.26 | 9.40 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v73-steady-4.json) | 4 | ownership | 45,756,425 | 22.51 | 2.739 | 4.098 | 6.375 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v73-steady-4.json) | 4 | ordinary | 3,529,846 | 388.99 | 2.281 | 3.265 | 5.695 | 6,976.0 | 1720.90 | 1898.52 | over |
| [workers-8](testdata/bench/results/linux-amd64-v73-steady-4.json) | 4 | stock | 3,837,048 | 340.64 | 2.187 | 3.134 | 3.978 | 6,931.0 | 1781.94 | 1926.00 | over |
| [workers-8](testdata/bench/results/linux-amd64-v73-steady-4.json) | 4 | ownership | 9,503,586 | 105.97 | 0.848 | 0.957 | 1.122 | 112.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v73-steady-4.json) | 4 | ordinary | 4,744,931 | 291.07 | 1.672 | 2.787 | 3.386 | 7,304.0 | 1714.94 | 2062.48 | over |
| [workers-128](testdata/bench/results/linux-amd64-v73-steady-4.json) | 4 | stock | 4,819,741 | 297.47 | 1.621 | 2.793 | 3.347 | 7,306.0 | 1559.34 | 1834.68 | over |
| [workers-128](testdata/bench/results/linux-amd64-v73-steady-4.json) | 4 | ownership | 10,031,616 | 100.61 | 0.808 | 0.943 | 1.054 | 220.0 | 0.00 | 0.00 | pass |

All ten v73 ownership cases met the 4 KiB growth budget. The upper bound on growth was zero in each case. Median resident memory ranged from 40 to 228 KiB. Ordinary Go met the budget on one CPU for churn with both 256 and 4,096 keys. Stock Go met it on one CPU for 4,096 keys. Exceeding this resident memory budget alone does not demonstrate a leak.

Compared with ordinary Go, ownership throughput was 16% to 169% higher and CPU time per operation fell by 15% to 73%. Nine p99 measurements fell. Single-object replacement on one CPU rose from 12.436 to 13.917 ms, even though its median fell from 9.917 to 8.469 ms.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
```

### Whole process and build costs on v73

The [catalog workload](testdata/bench/catalog/main.go) counts keys built from two immutable package tables. The allocation ledger checks the contents of all 65,536 generated strings and confirms that each iteration releases its own key.

The [selection workload](testdata/bench/retarget/main.go) counts individual updates through two slice variables that borrow the same pair of backing arrays. The allocation ledger checks the final contents after 524,288 updates.

The [acquisition workload](testdata/bench/guardpair/main.go) counts calls that replace two owners. Each round includes a successful replacement and a failure at each of the two acquisitions. The [tuple workload](testdata/bench/guardtuple/main.go) counts calls that return two different scalar types. One in 256 calls fails before writing either result.

The [deadline workload](testdata/bench/deadlines/main.go) counts 4,096 sleeps and channel transfers across 64 workers. Each worker requests one to seven microseconds. The receiver checks each worker's sequence independently of the order in which timers expire. The elapsed time includes kernel wakeups and scheduler delays.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. After each spawn the sampler moves to CPU 1 while the child stays on CPU 4. Earlier runs with both processes pinned to the same CPU could observe only the launch of a short workload. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [catalog](testdata/bench/results/linux-amd64-v73-catalog.json) | Ordinary | 2.34 (2.320–2.359) | 2.79 | 5.44 | 2.07 | 87.9 | 1,660.0 (24/24) | 28,007,053 | 9.17 |
| [catalog](testdata/bench/results/linux-amd64-v73-catalog.json) | Stock | 2.34 (2.321–2.359) | 2.78 | 4.31 | 2.08 | 88.3 | 1,660.0 (24/24) | 28,001,818 | 10.09 |
| [catalog](testdata/bench/results/linux-amd64-v73-catalog.json) | Ownership | 1.42 (1.406–1.428) | 1.88 | 2.74 | 1.24 | 86.8 | 36.0 (24/24) | 46,290,806 | 9.83 |
| [retarget](testdata/bench/results/linux-amd64-v73-retarget.json) | Ordinary | 2.03 (2.013–2.060) | 2.77 | 3.88 | 1.77 | 78.6 | 1,672.0 (24/24) | 258,378,712 | 8.94 |
| [retarget](testdata/bench/results/linux-amd64-v73-retarget.json) | Stock | 2.07 (2.049–2.099) | 2.53 | 3.30 | 1.81 | 87.0 | 1,672.0 (24/24) | 253,701,389 | 9.28 |
| [retarget](testdata/bench/results/linux-amd64-v73-retarget.json) | Ownership | 1.23 (1.225–1.245) | 1.46 | 1.58 | 1.06 | 85.5 | 28.0 (24/24) | 424,660,001 | 9.64 |
| [guardpair](testdata/bench/results/linux-amd64-v73-guardpair.json) | Ordinary | 11.09 (11.046–11.130) | 12.61 | 13.63 | 10.76 | 97.1 | 3,108 (23/24) | 4,433,055 | 9.73 |
| [guardpair](testdata/bench/results/linux-amd64-v73-guardpair.json) | Stock | 11.15 (11.080–11.228) | 12.38 | 16.55 | 10.83 | 96.9 | 3,106.0 (24/24) | 4,409,455 | 10.45 |
| [guardpair](testdata/bench/results/linux-amd64-v73-guardpair.json) | Ownership | 1.81 (1.792–1.825) | 2.07 | 2.47 | 1.63 | 90.6 | 24.0 (24/24) | 27,194,023 | 10.15 |
| [guardtuple](testdata/bench/results/linux-amd64-v73-guardtuple.json) | Ordinary | 2.94 (2.920–2.972) | 3.55 | 5.27 | 2.68 | 90.8 | 1,656.0 (24/24) | 89,261,569 | 9.66 |
| [guardtuple](testdata/bench/results/linux-amd64-v73-guardtuple.json) | Stock | 2.94 (2.914–2.961) | 3.31 | 3.46 | 2.68 | 91.1 | 1,656.0 (24/24) | 89,208,047 | 10.04 |
| [guardtuple](testdata/bench/results/linux-amd64-v73-guardtuple.json) | Ownership | 1.60 (1.596–1.612) | 1.80 | 2.07 | 1.43 | 89.4 | 20.0 (24/24) | 163,400,860 | 9.70 |
| [deadlines](testdata/bench/results/linux-amd64-v73-deadlines.json) | Ordinary | 9.77 (9.469–10.425) | 13.63 | 16.78 | 3.15 | 31.2 | 1,820.0 (24/24) | 419,132 | 10.08 |
| [deadlines](testdata/bench/results/linux-amd64-v73-deadlines.json) | Stock | 9.99 (9.518–10.401) | 13.71 | 14.83 | 3.17 | 31.4 | 1,820.0 (24/24) | 410,048 | 10.41 |
| [deadlines](testdata/bench/results/linux-amd64-v73-deadlines.json) | Ownership | 2.74 (2.721–2.774) | 3.26 | 5.54 | 2.41 | 80.4 | 464.0 (24/24) | 1,494,364 | 10.12 |
| [forwardpipe](testdata/bench/results/linux-amd64-v73-forwardpipe.json) | Ordinary | 11.29 (11.242–11.359) | 12.60 | 15.22 | 10.94 | 97.0 | 2,740.0 (24/24) | 2,902,818 | 10.97 |
| [forwardpipe](testdata/bench/results/linux-amd64-v73-forwardpipe.json) | Stock | 11.36 (11.277–11.406) | 13.22 | 16.60 | 11.04 | 95.1 | 2,740 (23/24) | 2,883,670 | 11.19 |
| [forwardpipe](testdata/bench/results/linux-amd64-v73-forwardpipe.json) | Ownership | 6.22 (6.194–6.262) | 6.92 | 10.36 | 6.03 | 92.5 | 116.0 (24/24) | 5,269,021 | 11.13 |
| [fdwrite](testdata/bench/results/linux-amd64-v73-fdwrite.json) | Ordinary | 2.61 (2.604–2.625) | 2.89 | 2.99 | 2.36 | 90.3 | 1,656.0 (24/24) | 1,605,010,456 | 10.33 |
| [fdwrite](testdata/bench/results/linux-amd64-v73-fdwrite.json) | Stock | 2.62 (2.601–2.631) | 2.83 | 2.99 | 2.36 | 90.2 | 1,656.0 (24/24) | 1,603,151,337 | 10.26 |
| [fdwrite](testdata/bench/results/linux-amd64-v73-fdwrite.json) | Ownership | 1.56 (1.548–1.568) | 1.73 | 1.94 | 1.38 | 88.9 | 48.0 (24/24) | 2,692,512,223 | 9.75 |
| [searchfn](testdata/bench/results/linux-amd64-v73-searchfn.json) | Ordinary | 4.06 (4.019–4.079) | 4.54 | 6.35 | 3.79 | 93.2 | 1,668.0 (24/24) | 64,502,516 | 9.41 |
| [searchfn](testdata/bench/results/linux-amd64-v73-searchfn.json) | Stock | 4.12 (4.063–4.173) | 5.11 | 6.36 | 3.84 | 93.1 | 1,668.0 (24/24) | 63,691,634 | 9.73 |
| [searchfn](testdata/bench/results/linux-amd64-v73-searchfn.json) | Ownership | 3.27 (3.254–3.289) | 3.66 | 5.26 | 3.08 | 93.8 | 48.0 (24/24) | 80,146,324 | 9.56 |
| [parallel4](testdata/bench/results/linux-amd64-v73-parallel4.json) | Ordinary | 38.31 (38.163–38.435) | 44.41 | 74.62 | 37.87 | 96.9 | 1,664.0 (24/24) | 1,670,743,019 | 9.17 |
| [parallel4](testdata/bench/results/linux-amd64-v73-parallel4.json) | Stock | 38.21 (38.097–38.356) | 44.32 | 49.37 | 37.79 | 98.7 | 1,664.0 (24/24) | 1,675,044,200 | 9.74 |
| [parallel4](testdata/bench/results/linux-amd64-v73-parallel4.json) | Ownership | 18.54 (18.442–18.634) | 21.00 | 40.07 | 18.33 | 95.8 | 124.0 (24/24) | 3,452,685,384 | 9.34 |
| [threadrelay](testdata/bench/results/linux-amd64-v73-threadrelay.json) | Ordinary | 6.00 (5.981–6.031) | 6.57 | 8.32 | 5.72 | 95.4 | 1,664.0 (24/24) | 21,849,430 | 10.07 |
| [threadrelay](testdata/bench/results/linux-amd64-v73-threadrelay.json) | Stock | 5.98 (5.969–6.015) | 6.52 | 8.25 | 5.71 | 94.5 | 1,664.0 (24/24) | 21,910,936 | 10.26 |
| [threadrelay](testdata/bench/results/linux-amd64-v73-threadrelay.json) | Ownership | 3.18 (3.172–3.198) | 3.55 | 4.01 | 3.00 | 92.6 | 128.0 (24/24) | 41,215,433 | 10.71 |

All ten v73 workloads used less median CPU time and finished sooner at the median and p99 in ownership mode. Median elapsed time fell by 19% to 84%. The largest drop was in guardpair, from 11.09 to 1.81 ms. For deadlines the median fell from 9.77 to 2.74 ms, including time spent asleep. Median CPU time for deadlines fell from 3.15 to 2.41 ms.

Median sampled peak RSS fell for all ten workloads. The sampler recorded at least 23 of 24 runs for each workload and mode. Sampling can miss brief peaks. Nine checked compilations took longer, with the largest increase of 7.8% for retarget. All ten checked links finished sooner and produced smaller executables with the restricted runtime.

With ownership disabled the executable bytes matched stock Go. Median compile times ranged from 9.1% lower to 0.7% higher and link times from 5.0% lower to 0.6% higher. Median peak memory was 1.6% to 5.5% higher in the ordinary compiler. The linker ranged from 1.5% lower to 2.7% higher. The compiler memory increase remains open.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| catalog | Ordinary | 9.17 | 8.74 | 20,638.0 | 62.26 | 61.02 | 43,634.0 | 1,891,762 |
| catalog | Stock | 10.09 | 9.58 | 19,730.0 | 62.79 | 61.46 | 44,310.0 | 1,891,762 |
| catalog | Ownership | 9.83 | 9.33 | 21,984.0 | 22.85 | 21.76 | 32,492.0 | 55,005 |
| retarget | Ordinary | 8.94 | 8.49 | 20,344.0 | 61.31 | 60.18 | 44,324.0 | 1,891,905 |
| retarget | Stock | 9.28 | 8.77 | 19,874.0 | 61.85 | 60.42 | 43,912.0 | 1,891,905 |
| retarget | Ownership | 9.64 | 9.16 | 22,394.0 | 22.91 | 21.87 | 32,254.0 | 51,074 |
| guardpair | Ordinary | 9.73 | 9.33 | 20,816.0 | 58.62 | 57.46 | 44,172.0 | 1,892,486 |
| guardpair | Stock | 10.45 | 9.95 | 20,092 | 61.68 | 60.41 | 43,460.0 | 1,892,486 |
| guardpair | Ownership | 10.15 | 9.72 | 22,312.0 | 22.32 | 21.33 | 32,432.0 | 50,520 |
| guardtuple | Ordinary | 9.66 | 9.26 | 20,980.0 | 59.79 | 58.33 | 44,270.0 | 1,892,084 |
| guardtuple | Stock | 10.04 | 9.55 | 20,194.0 | 62.26 | 60.87 | 44,130.0 | 1,892,084 |
| guardtuple | Ownership | 9.70 | 9.25 | 22,142.0 | 22.25 | 21.28 | 31,852.0 | 42,434 |
| deadlines | Ordinary | 10.08 | 9.58 | 21,396.0 | 66.05 | 64.59 | 49,442.0 | 1,953,093 |
| deadlines | Stock | 10.41 | 9.91 | 20,282.0 | 66.81 | 65.26 | 48,506.0 | 1,953,093 |
| deadlines | Ownership | 10.12 | 9.57 | 22,408.0 | 24.40 | 23.46 | 33,194.0 | 115,532 |
| forwardpipe | Ordinary | 10.97 | 10.44 | 20,740 | 60.64 | 59.32 | 43,984.0 | 1,896,994 |
| forwardpipe | Stock | 11.19 | 10.61 | 20,072.0 | 60.28 | 59.12 | 44,054.0 | 1,896,994 |
| forwardpipe | Ownership | 11.13 | 10.56 | 22,264.0 | 24.59 | 23.64 | 33,294.0 | 115,160 |
| fdwrite | Ordinary | 10.33 | 9.91 | 21,882.0 | 65.27 | 63.90 | 48,576.0 | 1,949,887 |
| fdwrite | Stock | 10.26 | 9.75 | 21,508.0 | 66.16 | 64.71 | 47,296.0 | 1,949,887 |
| fdwrite | Ownership | 9.75 | 9.29 | 22,828.0 | 22.67 | 21.67 | 32,686.0 | 128,382 |
| searchfn | Ordinary | 9.41 | 8.98 | 20,690.0 | 59.03 | 57.80 | 45,504.0 | 1,893,727 |
| searchfn | Stock | 9.73 | 9.23 | 20,360.0 | 59.20 | 57.83 | 45,458.0 | 1,893,727 |
| searchfn | Ownership | 9.56 | 9.09 | 22,012.0 | 22.12 | 21.19 | 32,498.0 | 55,544 |
| parallel4 | Ordinary | 9.17 | 8.70 | 20,364.0 | 59.63 | 58.37 | 44,186.0 | 1,891,939 |
| parallel4 | Stock | 9.74 | 9.18 | 19,628.0 | 60.07 | 58.87 | 43,414.0 | 1,891,939 |
| parallel4 | Ownership | 9.34 | 8.82 | 21,804.0 | 24.56 | 23.52 | 33,458.0 | 110,634 |
| threadrelay | Ordinary | 10.07 | 9.66 | 20,648.0 | 60.45 | 59.16 | 44,614.0 | 1,892,597 |
| threadrelay | Stock | 10.26 | 9.79 | 19,856.0 | 61.44 | 60.20 | 44,142.0 | 1,892,597 |
| threadrelay | Ownership | 10.71 | 10.26 | 22,476.0 | 24.29 | 23.22 | 33,488.0 | 116,129 |

```sh
for w in catalog retarget guardpair guardtuple deadlines forwardpipe fdwrite searchfn parallel4 threadrelay
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204 --sampler-cpu 1
done
```

### Resident memory during repeated work on v74

The [sustained benchmark](testdata/bench/steady.py) measures [replacement](testdata/bench/steady/replace.go) in batches of one million operations, [map churn](testdata/bench/steady/churn.go) in batches of 131,072 operations at two working set sizes and [task groups](testdata/bench/steady/workers.go) in batches of 8,192 jobs at two group widths. Each case uses 12 fresh processes per mode and measurement, four warm-up batches and 24 measured batches. Both ordinary builds must match the stock binaries byte for byte. One and four CPUs refer to the process affinity mask and GOMAXPROCS.

Throughput uses the median time for 24 batches. Latency percentiles pool 288 checkpoint intervals and include pipe and scheduling overhead. CPU time covers the entire child process, including startup and warm-up operations. A separate run blocks the child at each checkpoint while the parent reads Linux `smaps_rollup`. RSS is the median of per-process medians. It includes stacks and retained pages. It can miss peaks within a batch.

For each process, fit a line to the 24 resident sizes and report the fitted change over all 23 intervals. The upper limit uses a one-sided 95% sign bound on the median of 12 fitted changes, assuming independent runs. The preselected budget is one 4 KiB page over the measured window. The bound applies to each case separately. A short flat window cannot establish that memory stays bounded indefinitely. The allocation ledger independently checks logical lifetimes.

| Case | CPUs | Mode | Operations/s | CPU ns/op | Batch p50 ms | p95 ms | p99 ms | RSS KiB | Change KiB | Upper KiB | Budget |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| [replace-1](testdata/bench/results/linux-amd64-v74-steady-1.json) | 1 | ordinary | 100,602,948 | 10.14 | 9.867 | 12.641 | 15.795 | 6,462.0 | 3.44 | 15.12 | over |
| [replace-1](testdata/bench/results/linux-amd64-v74-steady-1.json) | 1 | stock | 99,593,037 | 10.18 | 9.942 | 14.028 | 38.300 | 6,442.0 | 4.06 | 73.60 | over |
| [replace-1](testdata/bench/results/linux-amd64-v74-steady-1.json) | 1 | ownership | 118,034,066 | 8.46 | 8.422 | 21.624 | 25.733 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v74-steady-1.json) | 1 | ordinary | 45,301,576 | 22.58 | 2.884 | 3.172 | 5.996 | 1,660.0 | 0.00 | 1.84 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v74-steady-1.json) | 1 | stock | 45,418,294 | 22.50 | 2.878 | 3.330 | 5.754 | 1,660.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v74-steady-1.json) | 1 | ownership | 70,828,949 | 14.21 | 1.836 | 2.108 | 3.703 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v74-steady-1.json) | 1 | ordinary | 36,864,727 | 27.76 | 3.530 | 3.736 | 3.970 | 1,936.0 | 0.00 | 2.52 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v74-steady-1.json) | 1 | stock | 36,946,019 | 27.87 | 3.539 | 5.302 | 17.484 | 1,940.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v74-steady-1.json) | 1 | ownership | 48,861,897 | 20.80 | 2.641 | 3.036 | 5.114 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v74-steady-1.json) | 1 | ordinary | 5,002,749 | 212.44 | 1.484 | 3.460 | 3.829 | 6,204.0 | 1421.32 | 1535.08 | over |
| [workers-8](testdata/bench/results/linux-amd64-v74-steady-1.json) | 1 | stock | 4,878,732 | 209.82 | 1.480 | 3.491 | 4.056 | 6,176.0 | 1389.78 | 1518.12 | over |
| [workers-8](testdata/bench/results/linux-amd64-v74-steady-1.json) | 1 | ownership | 8,302,668 | 123.14 | 0.847 | 1.886 | 2.931 | 112.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v74-steady-1.json) | 1 | ordinary | 5,750,349 | 181.38 | 1.377 | 1.819 | 2.497 | 6,511.0 | 1503.20 | 1612.08 | over |
| [workers-128](testdata/bench/results/linux-amd64-v74-steady-1.json) | 1 | stock | 5,823,413 | 179.28 | 1.346 | 1.791 | 2.922 | 6,394.0 | 1493.42 | 1896.24 | over |
| [workers-128](testdata/bench/results/linux-amd64-v74-steady-1.json) | 1 | ownership | 9,945,374 | 100.56 | 0.808 | 0.941 | 1.148 | 226.0 | 0.00 | 0.00 | pass |
| [replace-1](testdata/bench/results/linux-amd64-v74-steady-4.json) | 4 | ordinary | 96,272,383 | 11.54 | 10.089 | 12.823 | 17.036 | 7,039.0 | 79.08 | 175.08 | over |
| [replace-1](testdata/bench/results/linux-amd64-v74-steady-4.json) | 4 | stock | 98,269,515 | 11.64 | 10.115 | 14.151 | 20.264 | 7,043.0 | 46.38 | 261.96 | over |
| [replace-1](testdata/bench/results/linux-amd64-v74-steady-4.json) | 4 | ownership | 117,306,076 | 8.49 | 8.390 | 10.082 | 13.486 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v74-steady-4.json) | 4 | ordinary | 43,734,680 | 24.13 | 2.952 | 3.747 | 4.873 | 1,796.0 | 3.42 | 10.04 | over |
| [churn-256](testdata/bench/results/linux-amd64-v74-steady-4.json) | 4 | stock | 44,423,272 | 23.60 | 2.947 | 3.790 | 5.772 | 1,782.0 | 2.16 | 5.60 | over |
| [churn-256](testdata/bench/results/linux-amd64-v74-steady-4.json) | 4 | ownership | 68,934,535 | 14.63 | 1.874 | 2.102 | 2.280 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v74-steady-4.json) | 4 | ordinary | 36,182,712 | 28.72 | 3.572 | 3.965 | 4.433 | 2,076.0 | 5.66 | 8.92 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v74-steady-4.json) | 4 | stock | 36,290,569 | 28.69 | 3.558 | 4.772 | 6.131 | 2,068.0 | 3.50 | 8.80 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v74-steady-4.json) | 4 | ownership | 47,308,466 | 21.30 | 2.692 | 3.291 | 3.677 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v74-steady-4.json) | 4 | ordinary | 3,295,727 | 424.84 | 2.433 | 3.412 | 3.739 | 6,944.0 | 1710.22 | 1886.32 | over |
| [workers-8](testdata/bench/results/linux-amd64-v74-steady-4.json) | 4 | stock | 3,546,880 | 388.06 | 2.363 | 3.263 | 5.754 | 6,897.0 | 1820.58 | 2102.24 | over |
| [workers-8](testdata/bench/results/linux-amd64-v74-steady-4.json) | 4 | ownership | 9,564,369 | 105.92 | 0.848 | 0.999 | 1.193 | 112.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v74-steady-4.json) | 4 | ordinary | 3,630,345 | 428.15 | 1.995 | 4.386 | 5.900 | 7,336.0 | 1927.56 | 2112.96 | over |
| [workers-128](testdata/bench/results/linux-amd64-v74-steady-4.json) | 4 | stock | 3,601,296 | 445.04 | 2.298 | 5.208 | 6.551 | 7,330.0 | 1865.10 | 2152.64 | over |
| [workers-128](testdata/bench/results/linux-amd64-v74-steady-4.json) | 4 | ownership | 10,043,845 | 101.12 | 0.808 | 0.885 | 1.031 | 224.0 | 0.00 | 0.00 | pass |

All ten v74 ownership cases met the 4 KiB growth budget. The upper bound on measured growth was zero in each case. Median resident memory ranged from 40 to 228 KiB. Ordinary and stock Go both met this budget for churn with 256 and 4,096 keys on one CPU. Exceeding the budget alone does not establish a leak.

Compared with ordinary Go, ownership throughput increased by 17% to 190% and CPU time per operation fell by 17% to 76%. Eight batch p99 times fell. On one CPU, single-object replacement rose from 15.795 to 25.733 ms and churn with 4,096 keys rose from 3.970 to 5.114 ms.

The [second](testdata/bench/results/linux-amd64-v74-repeat-2.json) and [third](testdata/bench/results/linux-amd64-v74-repeat-3.json) runs repeated the full one-CPU measurement. Pooling all 864 measured batches per mode and case, the nearest-rank p99 for replacement was 23.688 ms in ownership mode and 15.795 ms in ordinary Go. The increase occurred in two of three runs and remains open. For churn with 4,096 keys the increase did not recur. Its pooled p99 was 5.774 ms in ownership mode and 7.311 ms in ordinary Go. The table retains the initial measurements.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
```

### Whole process and build costs on v74

The [launch workload](testdata/bench/launchsum/main.go) passes a scalar to a helper. Its worker sums 1,048,576 terms using read-only package fields and sends one result. The [list workload](testdata/bench/prefixinit/main.go) checks 65,536 initialized elements.

The [catalog workload](testdata/bench/catalog/main.go) counts keys built from two immutable package tables. The allocation ledger checks the contents of all 65,536 generated strings and confirms that each iteration releases its own key.

The [acquisition workload](testdata/bench/guardpair/main.go) counts calls that replace two owners. Each round includes a successful replacement and a failure at each of the two acquisitions.

The [deadline workload](testdata/bench/deadlines/main.go) counts 4,096 sleeps and channel transfers across 64 workers. Each worker requests one to seven microseconds. The receiver checks each worker's sequence independently of the order in which timers expire. The elapsed time includes kernel wakeups and scheduler delays.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. After each spawn the sampler moves to CPU 1 while the child stays on CPU 4. Earlier runs with both processes pinned to the same CPU could observe only the launch of a short workload. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [launchsum](testdata/bench/results/linux-amd64-v74-launchsum.json) | Ordinary | 1.74 (1.720–1.751) | 2.09 | 3.88 | 1.48 | 84.7 | 1,656.0 (24/24) | 604,300,568 | 9.59 |
| [launchsum](testdata/bench/results/linux-amd64-v74-launchsum.json) | Stock | 1.73 (1.720–1.751) | 2.12 | 2.87 | 1.48 | 85.0 | 1,656.0 (24/24) | 604,618,174 | 9.91 |
| [launchsum](testdata/bench/results/linux-amd64-v74-launchsum.json) | Ownership | 1.04 (1.033–1.045) | 1.19 | 1.83 | 0.86 | 82.3 | 92 (23/24) | 1,009,346,729 | 9.41 |
| [prefixinit](testdata/bench/results/linux-amd64-v74-prefixinit.json) | Ordinary | 1.04 (1.037–1.057) | 1.42 | 2.90 | 0.79 | 75.4 | 1,656.0 (24/24) | 62,791,479 | 8.99 |
| [prefixinit](testdata/bench/results/linux-amd64-v74-prefixinit.json) | Stock | 1.05 (1.038–1.055) | 1.29 | 1.66 | 0.79 | 75.4 | 1,656.0 (24/24) | 62,511,356 | 9.46 |
| [prefixinit](testdata/bench/results/linux-amd64-v74-prefixinit.json) | Ownership | 0.33 (0.323–0.329) | 0.41 | 0.54 | 0.15 | 45.6 | 20 (21/24) | 201,031,598 | 9.80 |
| [catalog](testdata/bench/results/linux-amd64-v74-catalog.json) | Ordinary | 2.31 (2.291–2.328) | 2.63 | 3.51 | 2.05 | 88.8 | 1,660.0 (24/24) | 28,380,988 | 9.47 |
| [catalog](testdata/bench/results/linux-amd64-v74-catalog.json) | Stock | 2.32 (2.307–2.346) | 2.78 | 3.64 | 2.06 | 89.0 | 1,660.0 (24/24) | 28,210,192 | 9.99 |
| [catalog](testdata/bench/results/linux-amd64-v74-catalog.json) | Ownership | 1.40 (1.393–1.409) | 1.58 | 1.85 | 1.23 | 87.7 | 36.0 (24/24) | 46,902,117 | 9.47 |
| [guardpair](testdata/bench/results/linux-amd64-v74-guardpair.json) | Ordinary | 11.26 (11.193–11.342) | 12.61 | 13.63 | 10.93 | 96.8 | 3,106.0 (24/24) | 4,364,662 | 10.14 |
| [guardpair](testdata/bench/results/linux-amd64-v74-guardpair.json) | Stock | 11.28 (11.167–11.346) | 13.37 | 16.18 | 10.95 | 96.6 | 3,104.0 (24/24) | 4,356,201 | 10.73 |
| [guardpair](testdata/bench/results/linux-amd64-v74-guardpair.json) | Ownership | 1.82 (1.808–1.840) | 2.16 | 3.12 | 1.64 | 86.6 | 24.0 (24/24) | 26,974,817 | 10.30 |
| [deadlines](testdata/bench/results/linux-amd64-v74-deadlines.json) | Ordinary | 10.19 (9.662–10.479) | 13.61 | 14.16 | 3.18 | 31.6 | 1,820.0 (24/24) | 402,139 | 9.93 |
| [deadlines](testdata/bench/results/linux-amd64-v74-deadlines.json) | Stock | 10.36 (10.044–10.538) | 13.87 | 16.98 | 3.17 | 29.1 | 1,822.0 (24/24) | 395,436 | 10.40 |
| [deadlines](testdata/bench/results/linux-amd64-v74-deadlines.json) | Ownership | 2.77 (2.756–2.805) | 3.22 | 4.98 | 2.45 | 86.3 | 464.0 (24/24) | 1,476,465 | 10.39 |
| [forwardpipe](testdata/bench/results/linux-amd64-v74-forwardpipe.json) | Ordinary | 11.30 (11.224–11.378) | 12.76 | 21.77 | 10.95 | 95.6 | 2,740.0 (24/24) | 2,899,689 | 10.69 |
| [forwardpipe](testdata/bench/results/linux-amd64-v74-forwardpipe.json) | Stock | 11.50 (11.416–11.576) | 12.92 | 14.63 | 11.17 | 96.3 | 2,740.0 (24/24) | 2,850,054 | 11.14 |
| [forwardpipe](testdata/bench/results/linux-amd64-v74-forwardpipe.json) | Ownership | 6.25 (6.217–6.292) | 6.88 | 7.92 | 6.05 | 96.0 | 116.0 (24/24) | 5,243,630 | 10.91 |
| [fdwrite](testdata/bench/results/linux-amd64-v74-fdwrite.json) | Ordinary | 2.61 (2.600–2.631) | 2.82 | 3.16 | 2.35 | 89.8 | 1,656.0 (24/24) | 1,604,378,707 | 9.93 |
| [fdwrite](testdata/bench/results/linux-amd64-v74-fdwrite.json) | Stock | 2.61 (2.596–2.627) | 2.90 | 3.29 | 2.35 | 90.2 | 1,656.0 (24/24) | 1,607,672,424 | 10.37 |
| [fdwrite](testdata/bench/results/linux-amd64-v74-fdwrite.json) | Ownership | 1.55 (1.539–1.565) | 1.72 | 1.98 | 1.38 | 88.9 | 48.0 (24/24) | 2,709,988,021 | 9.86 |
| [searchfn](testdata/bench/results/linux-amd64-v74-searchfn.json) | Ordinary | 4.06 (4.011–4.094) | 4.60 | 9.00 | 3.77 | 88.0 | 1,668.0 (24/24) | 64,570,788 | 9.27 |
| [searchfn](testdata/bench/results/linux-amd64-v74-searchfn.json) | Stock | 4.09 (4.054–4.117) | 4.82 | 8.33 | 3.81 | 90.7 | 1,668.0 (24/24) | 64,093,942 | 9.77 |
| [searchfn](testdata/bench/results/linux-amd64-v74-searchfn.json) | Ownership | 3.25 (3.231–3.260) | 3.69 | 4.95 | 3.06 | 94.2 | 48.0 (24/24) | 80,783,378 | 9.36 |
| [parallel4](testdata/bench/results/linux-amd64-v74-parallel4.json) | Ordinary | 38.53 (38.414–38.704) | 40.21 | 44.77 | 38.12 | 98.0 | 1,664 (23/24) | 1,661,023,426 | 9.32 |
| [parallel4](testdata/bench/results/linux-amd64-v74-parallel4.json) | Stock | 38.52 (38.380–38.641) | 41.11 | 61.38 | 38.09 | 98.4 | 1,664.0 (24/24) | 1,661,386,529 | 9.77 |
| [parallel4](testdata/bench/results/linux-amd64-v74-parallel4.json) | Ownership | 18.62 (18.545–18.723) | 20.08 | 33.16 | 18.41 | 96.3 | 124.0 (24/24) | 3,436,705,866 | 9.15 |
| [threadrelay](testdata/bench/results/linux-amd64-v74-threadrelay.json) | Ordinary | 6.03 (6.004–6.055) | 6.54 | 8.43 | 5.76 | 91.9 | 1,664.0 (24/24) | 21,749,290 | 9.90 |
| [threadrelay](testdata/bench/results/linux-amd64-v74-threadrelay.json) | Stock | 6.03 (6.001–6.065) | 7.01 | 8.79 | 5.75 | 95.4 | 1,664.0 (24/24) | 21,751,958 | 10.40 |
| [threadrelay](testdata/bench/results/linux-amd64-v74-threadrelay.json) | Ownership | 3.17 (3.159–3.185) | 3.60 | 4.10 | 2.99 | 94.2 | 128.0 (24/24) | 41,304,089 | 10.62 |

Across the ten v74 workloads, median wall time fell by 20% to 84% and median CPU time fell by 19% to 85% in ownership mode. All ten p99 times fell. For guardpair, median wall time fell from 11.26 to 1.82 ms. Compiling the main package took longer in six cases. The largest increase was for prefixinit, from 8.99 to 9.80 ms. All ten checked links finished sooner and produced smaller executables. Median sampled peak RSS was lower on all ten workloads. The sampler observed at least 21 of 24 launches for each workload and mode.

With ownership disabled, ordinary executables matched stock Go byte for byte. The fork's ordinary compiler used 1.6% to 2.9% more memory at the median sampled peak. Median compilation times fell by 3.2% to 5.5%. These small, warm compilations do not establish performance for an application build. The compiler memory increase remains a cost to investigate.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| launchsum | Ordinary | 9.59 | 9.24 | 20,096.0 | 59.13 | 57.84 | 44,338.0 | 1,892,218 |
| launchsum | Stock | 9.91 | 9.43 | 19,588.0 | 59.39 | 58.33 | 44,036.0 | 1,892,218 |
| launchsum | Ownership | 9.41 | 9.00 | 21,664.0 | 24.01 | 23.05 | 33,464.0 | 110,876 |
| prefixinit | Ordinary | 8.99 | 8.59 | 20,232.0 | 61.13 | 59.67 | 43,824.0 | 1,891,760 |
| prefixinit | Stock | 9.46 | 8.98 | 19,788.0 | 61.66 | 60.50 | 44,120.0 | 1,891,760 |
| prefixinit | Ownership | 9.80 | 9.40 | 22,054.0 | 22.61 | 21.60 | 31,884.0 | 48,233 |
| catalog | Ordinary | 9.47 | 9.14 | 20,288.0 | 61.30 | 60.00 | 44,568.0 | 1,891,762 |
| catalog | Stock | 9.99 | 9.49 | 19,724.0 | 62.03 | 60.58 | 44,238.0 | 1,891,762 |
| catalog | Ownership | 9.47 | 9.10 | 21,972.0 | 22.09 | 21.19 | 32,094.0 | 55,126 |
| guardpair | Ordinary | 10.14 | 9.75 | 20,532.0 | 60.35 | 59.08 | 44,284.0 | 1,892,486 |
| guardpair | Stock | 10.73 | 10.20 | 20,096.0 | 62.87 | 61.35 | 44,156.0 | 1,892,486 |
| guardpair | Ownership | 10.30 | 9.81 | 22,148.0 | 22.63 | 21.67 | 32,408.0 | 50,609 |
| deadlines | Ordinary | 9.93 | 9.53 | 20,776.0 | 66.03 | 64.58 | 49,416.0 | 1,953,093 |
| deadlines | Stock | 10.40 | 9.89 | 20,264.0 | 66.25 | 64.77 | 48,342.0 | 1,953,093 |
| deadlines | Ownership | 10.39 | 9.96 | 22,188.0 | 24.44 | 23.51 | 33,362.0 | 115,541 |
| forwardpipe | Ordinary | 10.69 | 10.29 | 20,460.0 | 59.57 | 58.48 | 44,090.0 | 1,896,994 |
| forwardpipe | Stock | 11.14 | 10.62 | 20,092.0 | 60.12 | 58.77 | 43,998.0 | 1,896,994 |
| forwardpipe | Ownership | 10.91 | 10.43 | 22,362.0 | 24.21 | 23.31 | 33,460.0 | 115,377 |
| fdwrite | Ordinary | 9.93 | 9.51 | 21,948.0 | 65.97 | 64.73 | 47,578.0 | 1,949,887 |
| fdwrite | Stock | 10.37 | 9.85 | 21,506.0 | 67.02 | 65.64 | 47,284.0 | 1,949,887 |
| fdwrite | Ownership | 9.86 | 9.42 | 23,044.0 | 22.89 | 21.91 | 32,652.0 | 128,335 |
| searchfn | Ordinary | 9.27 | 8.92 | 20,708.0 | 58.86 | 57.66 | 45,620.0 | 1,893,727 |
| searchfn | Stock | 9.77 | 9.29 | 20,386.0 | 59.55 | 58.17 | 45,346.0 | 1,893,727 |
| searchfn | Ownership | 9.36 | 8.95 | 22,252.0 | 22.20 | 21.28 | 32,546.0 | 55,689 |
| parallel4 | Ordinary | 9.32 | 8.94 | 20,064.0 | 59.13 | 57.95 | 44,230.0 | 1,891,939 |
| parallel4 | Stock | 9.77 | 9.26 | 19,628.0 | 60.02 | 58.64 | 43,962.0 | 1,891,939 |
| parallel4 | Ownership | 9.15 | 8.76 | 21,792.0 | 24.18 | 23.18 | 33,298.0 | 110,723 |
| threadrelay | Ordinary | 9.90 | 9.54 | 20,416.0 | 60.67 | 59.36 | 44,178.0 | 1,892,597 |
| threadrelay | Stock | 10.40 | 9.93 | 19,856 | 61.72 | 60.30 | 43,864.0 | 1,892,597 |
| threadrelay | Ownership | 10.62 | 10.19 | 22,642.0 | 24.19 | 23.18 | 33,480.0 | 116,058 |

```sh
for w in launchsum prefixinit catalog guardpair deadlines forwardpipe fdwrite searchfn parallel4 threadrelay
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204 --sampler-cpu 1
done
```

### Resident memory during repeated work on v75

The [sustained benchmark](testdata/bench/steady.py) measures [replacement](testdata/bench/steady/replace.go) in batches of one million operations, [map churn](testdata/bench/steady/churn.go) in batches of 131,072 operations at two working set sizes and [task groups](testdata/bench/steady/workers.go) in batches of 8,192 jobs at two group widths. Each case uses 12 fresh processes per mode and measurement, four warm-up batches and 24 measured batches. Both ordinary builds must match the stock binaries byte for byte. One and four CPUs refer to the process affinity mask and GOMAXPROCS.

Throughput uses the median time for 24 batches. Latency percentiles pool 288 checkpoint intervals and include pipe and scheduling overhead. CPU time covers the entire child process, including startup and warm-up operations. A separate run blocks the child at each checkpoint while the parent reads Linux `smaps_rollup`. RSS is the median of per-process medians. It includes stacks and retained pages. It can miss peaks within a batch.

For each process, fit a line to the 24 resident sizes and report the fitted change over all 23 intervals. The upper limit uses a one-sided 95% sign bound on the median of 12 fitted changes, assuming independent runs. The preselected budget is one 4 KiB page over the measured window. The bound applies to each case separately. A short flat window cannot establish that memory stays bounded indefinitely. The allocation ledger independently checks logical lifetimes.

| Case | CPUs | Mode | Operations/s | CPU ns/op | Batch p50 ms | p95 ms | p99 ms | RSS KiB | Change KiB | Upper KiB | Budget |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| [replace-1](testdata/bench/results/linux-amd64-v75-steady-1.json) | 1 | ordinary | 99,853,228 | 10.15 | 9.892 | 11.124 | 30.602 | 6,510.0 | 10.84 | 43.76 | over |
| [replace-1](testdata/bench/results/linux-amd64-v75-steady-1.json) | 1 | stock | 98,025,745 | 10.30 | 10.061 | 11.642 | 15.306 | 6,468.0 | 5.96 | 40.80 | over |
| [replace-1](testdata/bench/results/linux-amd64-v75-steady-1.json) | 1 | ownership | 118,288,518 | 8.46 | 8.389 | 11.706 | 29.534 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v75-steady-1.json) | 1 | ordinary | 44,362,133 | 23.05 | 2.892 | 3.535 | 5.810 | 1,656.0 | 0.00 | 8.64 | over |
| [churn-256](testdata/bench/results/linux-amd64-v75-steady-1.json) | 1 | stock | 43,987,474 | 23.21 | 2.957 | 3.330 | 5.105 | 1,656.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v75-steady-1.json) | 1 | ownership | 70,474,229 | 14.31 | 1.854 | 2.227 | 2.567 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v75-steady-1.json) | 1 | ordinary | 36,585,057 | 28.13 | 3.542 | 4.213 | 7.016 | 1,940.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v75-steady-1.json) | 1 | stock | 36,601,881 | 27.95 | 3.548 | 3.861 | 4.831 | 1,940.0 | 3.16 | 5.40 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v75-steady-1.json) | 1 | ownership | 49,541,159 | 20.44 | 2.616 | 3.108 | 4.909 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v75-steady-1.json) | 1 | ordinary | 5,148,838 | 203.04 | 1.548 | 1.956 | 3.238 | 6,202.0 | 1412.98 | 1497.08 | over |
| [workers-8](testdata/bench/results/linux-amd64-v75-steady-1.json) | 1 | stock | 5,157,900 | 201.67 | 1.551 | 2.024 | 3.725 | 6,192.0 | 1411.72 | 1835.88 | over |
| [workers-8](testdata/bench/results/linux-amd64-v75-steady-1.json) | 1 | ownership | 9,061,967 | 109.58 | 0.868 | 1.052 | 1.512 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v75-steady-1.json) | 1 | ordinary | 5,620,632 | 183.64 | 1.376 | 1.884 | 3.296 | 6,405.0 | 1489.58 | 1920.28 | over |
| [workers-128](testdata/bench/results/linux-amd64-v75-steady-1.json) | 1 | stock | 5,595,659 | 187.40 | 1.393 | 1.993 | 3.118 | 6,391.0 | 1474.00 | 1908.96 | over |
| [workers-128](testdata/bench/results/linux-amd64-v75-steady-1.json) | 1 | ownership | 9,970,640 | 100.78 | 0.808 | 1.141 | 1.738 | 228.0 | 0.00 | 0.00 | pass |
| [replace-1](testdata/bench/results/linux-amd64-v75-steady-4.json) | 4 | ordinary | 94,730,369 | 11.75 | 10.268 | 14.039 | 26.584 | 7,014.0 | 81.48 | 285.52 | over |
| [replace-1](testdata/bench/results/linux-amd64-v75-steady-4.json) | 4 | stock | 92,889,161 | 11.99 | 10.217 | 15.835 | 21.707 | 7,040.0 | 109.54 | 302.56 | over |
| [replace-1](testdata/bench/results/linux-amd64-v75-steady-4.json) | 4 | ownership | 118,163,841 | 8.47 | 8.374 | 9.137 | 10.513 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v75-steady-4.json) | 4 | ordinary | 43,726,198 | 23.69 | 2.948 | 3.534 | 5.910 | 1,786.0 | 0.00 | 4.76 | over |
| [churn-256](testdata/bench/results/linux-amd64-v75-steady-4.json) | 4 | stock | 43,841,354 | 23.33 | 2.945 | 3.454 | 9.094 | 1,794.0 | 4.94 | 10.16 | over |
| [churn-256](testdata/bench/results/linux-amd64-v75-steady-4.json) | 4 | ownership | 68,222,015 | 14.72 | 1.872 | 2.328 | 3.002 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v75-steady-4.json) | 4 | ordinary | 35,748,267 | 29.42 | 3.627 | 4.071 | 6.198 | 2,080.0 | 3.80 | 9.52 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v75-steady-4.json) | 4 | stock | 34,606,433 | 29.59 | 3.689 | 4.942 | 6.287 | 2,092.0 | 4.86 | 7.92 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v75-steady-4.json) | 4 | ownership | 47,411,583 | 21.73 | 2.660 | 3.433 | 3.980 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v75-steady-4.json) | 4 | ordinary | 3,358,201 | 401.26 | 2.373 | 3.442 | 4.341 | 6,928.0 | 1719.16 | 1959.24 | over |
| [workers-8](testdata/bench/results/linux-amd64-v75-steady-4.json) | 4 | stock | 3,251,119 | 408.48 | 2.657 | 3.718 | 6.477 | 6,923.0 | 1798.76 | 2015.28 | over |
| [workers-8](testdata/bench/results/linux-amd64-v75-steady-4.json) | 4 | ownership | 9,491,796 | 106.55 | 0.852 | 0.955 | 1.090 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v75-steady-4.json) | 4 | ordinary | 3,818,896 | 396.32 | 1.861 | 4.227 | 5.283 | 7,349.0 | 1566.58 | 1755.20 | over |
| [workers-128](testdata/bench/results/linux-amd64-v75-steady-4.json) | 4 | stock | 3,847,902 | 374.42 | 1.776 | 4.283 | 4.902 | 7,286.0 | 1678.20 | 1786.36 | over |
| [workers-128](testdata/bench/results/linux-amd64-v75-steady-4.json) | 4 | ownership | 10,086,812 | 100.43 | 0.796 | 0.928 | 1.466 | 228.0 | 0.00 | 0.00 | pass |

All ten v75 ownership cases met the 4 KiB growth budget. The measured upper bound on growth was zero in each case. Median resident memory ranged from 40 to 228 KiB. Ordinary Go met the growth budget on one CPU for churn with 4,096 keys and stock Go for churn with 256 keys. Exceeding the budget alone does not establish a leak.

Compared with ordinary Go, ownership throughput rose by 18.5% to 182.6% and CPU time per operation fell by 16.6% to 74.7%. All ten batch p99 times fell. On one CPU, replacement p99 was 29.534 ms in ownership mode, 30.602 ms in ordinary mode and 15.306 ms for stock Go. The ordinary and stock binaries were identical. The variation in that control and the earlier v74 results warrant further measurements of this tail.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
```

### Whole process and build costs on v75

The [record workload](testdata/bench/treeleaf/main.go) constructs two owners in each of 65,536 calls and returns one. The [transfer workload](testdata/bench/treepipe/main.go) sends 32,768 owners extracted from nested records. The [stack workload](testdata/bench/stackpause/main.go) runs 32 workers through two descents each, checking an interior pointer on return. The [reader-writer workload](testdata/bench/rwmutex/main.go) checks 196,608 snapshots against 65,536 updates. On the pinned CPU the measurements include scheduling and synchronization overhead. The native thread tests exercise the contended paths separately.

The [acquisition workload](testdata/bench/guardpair/main.go) counts calls that replace two owners. Each round includes a successful replacement and a failure at each of the two acquisitions.

The [deadline workload](testdata/bench/deadlines/main.go) counts 4,096 sleeps and channel transfers across 64 workers. Each worker requests one to seven microseconds. The receiver checks each worker's sequence independently of the order in which timers expire. The elapsed time includes kernel wakeups and scheduler delays.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. After each spawn the sampler moves to CPU 1 while the child stays on CPU 4. Earlier runs with both processes pinned to the same CPU could observe only the launch of a short workload. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [treeleaf](testdata/bench/results/linux-amd64-v75-treeleaf.json) | Ordinary | 2.22 (2.206–2.250) | 2.98 | 11.86 | 1.95 | 82.1 | 2,684.0 (24/24) | 29,498,982 | 8.97 |
| [treeleaf](testdata/bench/results/linux-amd64-v75-treeleaf.json) | Stock | 2.22 (2.206–2.251) | 2.74 | 5.58 | 1.94 | 86.8 | 2,682.0 (24/24) | 29,555,069 | 9.69 |
| [treeleaf](testdata/bench/results/linux-amd64-v75-treeleaf.json) | Ownership | 0.93 (0.919–0.947) | 1.14 | 1.34 | 0.76 | 81.2 | 20.0 (24/24) | 70,583,192 | 8.08 |
| [treepipe](testdata/bench/results/linux-amd64-v75-treepipe.json) | Ordinary | 4.16 (4.076–4.237) | 4.73 | 4.97 | 3.86 | 91.3 | 2,184.0 (24/24) | 7,877,100 | 10.00 |
| [treepipe](testdata/bench/results/linux-amd64-v75-treepipe.json) | Stock | 4.16 (4.073–4.232) | 4.70 | 5.62 | 3.88 | 93.4 | 2,184.0 (24/24) | 7,882,812 | 10.76 |
| [treepipe](testdata/bench/results/linux-amd64-v75-treepipe.json) | Ownership | 2.29 (2.279–2.301) | 2.60 | 3.30 | 2.10 | 85.8 | 96.0 (24/24) | 14,323,466 | 9.28 |
| [stackpause](testdata/bench/results/linux-amd64-v75-stackpause.json) | Ordinary | 21.58 (21.492–21.762) | 23.88 | 27.88 | 20.12 | 93.4 | 37,956.0 (24/24) | 2,966 | 9.36 |
| [stackpause](testdata/bench/results/linux-amd64-v75-stackpause.json) | Stock | 21.49 (21.359–21.660) | 24.00 | 77.45 | 20.05 | 89.2 | 37,940.0 (24/24) | 2,978 | 10.18 |
| [stackpause](testdata/bench/results/linux-amd64-v75-stackpause.json) | Ownership | 14.66 (14.557–14.759) | 17.07 | 26.11 | 14.46 | 95.6 | 2,324 (23/24) | 4,367 | 10.24 |
| [rwmutex](testdata/bench/results/linux-amd64-v75-rwmutex.json) | Ordinary | 4.79 (4.764–4.827) | 5.49 | 9.42 | 4.51 | 94.0 | 1,684.0 (24/24) | 54,708,166 | 10.18 |
| [rwmutex](testdata/bench/results/linux-amd64-v75-rwmutex.json) | Stock | 4.77 (4.747–4.802) | 5.31 | 5.90 | 4.49 | 94.3 | 1,680.0 (24/24) | 54,929,055 | 11.00 |
| [rwmutex](testdata/bench/results/linux-amd64-v75-rwmutex.json) | Ownership | 4.13 (4.106–4.152) | 4.59 | 8.19 | 3.94 | 95.7 | 128.0 (24/24) | 63,518,678 | 9.74 |
| [guardpair](testdata/bench/results/linux-amd64-v75-guardpair.json) | Ordinary | 11.12 (11.072–11.214) | 12.96 | 27.63 | 10.81 | 92.6 | 3,104.0 (24/24) | 4,419,059 | 9.65 |
| [guardpair](testdata/bench/results/linux-amd64-v75-guardpair.json) | Stock | 11.10 (11.046–11.140) | 12.32 | 17.63 | 10.76 | 95.8 | 3,106.0 (24/24) | 4,429,629 | 10.53 |
| [guardpair](testdata/bench/results/linux-amd64-v75-guardpair.json) | Ownership | 1.82 (1.805–1.838) | 2.10 | 2.85 | 1.64 | 89.8 | 24.0 (24/24) | 27,029,933 | 9.59 |
| [deadlines](testdata/bench/results/linux-amd64-v75-deadlines.json) | Ordinary | 9.92 (9.522–10.383) | 13.67 | 14.84 | 3.17 | 31.4 | 1,820.0 (24/24) | 413,041 | 9.57 |
| [deadlines](testdata/bench/results/linux-amd64-v75-deadlines.json) | Stock | 10.10 (9.502–10.271) | 13.64 | 14.97 | 3.16 | 31.8 | 1,820.0 (24/24) | 405,421 | 10.40 |
| [deadlines](testdata/bench/results/linux-amd64-v75-deadlines.json) | Ownership | 2.75 (2.730–2.768) | 3.09 | 3.75 | 2.41 | 88.3 | 464.0 (24/24) | 1,490,062 | 10.04 |
| [forwardpipe](testdata/bench/results/linux-amd64-v75-forwardpipe.json) | Ordinary | 11.26 (11.181–11.357) | 12.42 | 14.36 | 10.94 | 95.1 | 2,732.0 (24/24) | 2,911,001 | 10.37 |
| [forwardpipe](testdata/bench/results/linux-amd64-v75-forwardpipe.json) | Stock | 11.41 (11.363–11.501) | 12.74 | 17.17 | 11.09 | 95.8 | 2,744.0 (24/24) | 2,871,909 | 11.05 |
| [forwardpipe](testdata/bench/results/linux-amd64-v75-forwardpipe.json) | Ownership | 6.27 (6.245–6.317) | 6.71 | 7.22 | 6.08 | 96.9 | 116.0 (24/24) | 5,227,966 | 10.44 |
| [fdwrite](testdata/bench/results/linux-amd64-v75-fdwrite.json) | Ordinary | 2.66 (2.642–2.673) | 3.22 | 4.09 | 2.39 | 89.8 | 1,656.0 (24/24) | 1,577,886,806 | 9.88 |
| [fdwrite](testdata/bench/results/linux-amd64-v75-fdwrite.json) | Stock | 2.66 (2.638–2.695) | 3.03 | 3.82 | 2.39 | 90.1 | 1,656.0 (24/24) | 1,574,525,908 | 10.59 |
| [fdwrite](testdata/bench/results/linux-amd64-v75-fdwrite.json) | Ownership | 1.56 (1.556–1.584) | 1.87 | 3.49 | 1.38 | 84.3 | 48.0 (24/24) | 2,680,088,722 | 9.67 |
| [searchfn](testdata/bench/results/linux-amd64-v75-searchfn.json) | Ordinary | 4.10 (4.080–4.153) | 4.80 | 8.01 | 3.84 | 92.7 | 1,668.0 (24/24) | 63,869,345 | 8.97 |
| [searchfn](testdata/bench/results/linux-amd64-v75-searchfn.json) | Stock | 4.08 (4.066–4.114) | 5.35 | 9.65 | 3.82 | 87.1 | 1,668.0 (24/24) | 64,196,406 | 9.73 |
| [searchfn](testdata/bench/results/linux-amd64-v75-searchfn.json) | Ownership | 3.27 (3.253–3.280) | 3.70 | 5.24 | 3.08 | 94.1 | 48 (23/24) | 80,236,365 | 9.05 |
| [parallel4](testdata/bench/results/linux-amd64-v75-parallel4.json) | Ordinary | 38.65 (38.510–38.818) | 42.66 | 58.62 | 38.22 | 97.7 | 1,664.0 (24/24) | 1,656,033,123 | 9.05 |
| [parallel4](testdata/bench/results/linux-amd64-v75-parallel4.json) | Stock | 38.46 (38.373–38.638) | 41.67 | 46.72 | 38.05 | 97.8 | 1,664.0 (24/24) | 1,664,179,953 | 9.82 |
| [parallel4](testdata/bench/results/linux-amd64-v75-parallel4.json) | Ownership | 18.72 (18.625–18.827) | 20.86 | 38.29 | 18.51 | 96.2 | 128.0 (24/24) | 3,418,426,240 | 8.79 |

Across the ten v75 workloads, median wall time fell by 14% to 84% and median CPU time fell by 13% to 85% in ownership mode compared with ordinary Go. All ten p99 times fell. The guardpair median fell from 11.12 to 1.82 ms. For rwmutex the change was smaller, from 4.79 to 4.13 ms. All ten sampled peak RSS medians fell. At least 23 of 24 launches produced an RSS reading in every mode. These whole-process measurements include startup and use one CPU.

Compiling the main package took longer in four cases. The largest increase was for stackpause, from 9.36 to 10.24 ms. All ten checked links took less time and produced smaller executables. With ownership disabled, all ten executables matched stock Go byte for byte. The fork's ordinary compiler used 1.3% to 2.7% more memory at the median sampled peak. Median compilation times fell by 6.2% to 8.4%. The memory increase remains a cost to investigate. These warm measurements cover small main packages and cannot establish build performance for a large application.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| treeleaf | Ordinary | 8.97 | 8.68 | 20,456.0 | 60.48 | 59.31 | 44,280.0 | 1,891,722 |
| treeleaf | Stock | 9.69 | 9.24 | 19,980.0 | 60.48 | 59.26 | 44,004.0 | 1,891,722 |
| treeleaf | Ownership | 8.08 | 7.76 | 21,640.0 | 22.39 | 21.47 | 32,544.0 | 50,002 |
| treepipe | Ordinary | 10.00 | 9.67 | 20,420.0 | 59.39 | 58.21 | 43,810.0 | 1,892,457 |
| treepipe | Stock | 10.76 | 10.28 | 19,892.0 | 59.79 | 58.45 | 43,680.0 | 1,892,457 |
| treepipe | Ownership | 9.28 | 8.96 | 21,858.0 | 24.00 | 23.08 | 33,556.0 | 115,612 |
| stackpause | Ordinary | 9.36 | 8.99 | 20,436 | 59.02 | 58.01 | 44,336.0 | 1,892,387 |
| stackpause | Stock | 10.18 | 9.62 | 19,898.0 | 61.97 | 60.54 | 44,230.0 | 1,892,387 |
| stackpause | Ownership | 10.24 | 9.82 | 22,556.0 | 24.19 | 23.32 | 33,532.0 | 116,249 |
| rwmutex | Ordinary | 10.18 | 9.87 | 21,000.0 | 59.76 | 58.48 | 45,718.0 | 1,905,494 |
| rwmutex | Stock | 11.00 | 10.47 | 20,740.0 | 59.95 | 58.63 | 45,448.0 | 1,905,494 |
| rwmutex | Ownership | 9.74 | 9.42 | 22,196.0 | 24.15 | 23.26 | 33,392.0 | 117,337 |
| guardpair | Ordinary | 9.65 | 9.35 | 20,504.0 | 58.00 | 57.00 | 44,468.0 | 1,892,486 |
| guardpair | Stock | 10.53 | 10.02 | 20,096.0 | 61.57 | 60.28 | 44,144.0 | 1,892,486 |
| guardpair | Ownership | 9.59 | 9.22 | 22,174.0 | 22.04 | 21.20 | 32,516.0 | 50,673 |
| deadlines | Ordinary | 9.57 | 9.21 | 20,746.0 | 65.58 | 64.31 | 49,462.0 | 1,953,093 |
| deadlines | Stock | 10.40 | 9.85 | 20,312.0 | 66.66 | 65.21 | 48,744.0 | 1,953,093 |
| deadlines | Ownership | 10.04 | 9.70 | 22,184.0 | 24.32 | 23.39 | 33,350.0 | 116,087 |
| forwardpipe | Ordinary | 10.37 | 10.00 | 20,428.0 | 59.80 | 58.70 | 44,330.0 | 1,896,994 |
| forwardpipe | Stock | 11.05 | 10.50 | 20,088.0 | 60.39 | 59.00 | 44,040.0 | 1,896,994 |
| forwardpipe | Ownership | 10.44 | 10.08 | 22,194.0 | 24.43 | 23.51 | 33,552.0 | 115,979 |
| fdwrite | Ordinary | 9.88 | 9.50 | 21,788.0 | 67.16 | 65.77 | 47,998.0 | 1,949,887 |
| fdwrite | Stock | 10.59 | 10.02 | 21,496.0 | 68.12 | 66.76 | 47,456.0 | 1,949,887 |
| fdwrite | Ownership | 9.67 | 9.31 | 22,902.0 | 23.16 | 22.28 | 32,586.0 | 128,423 |
| searchfn | Ordinary | 8.97 | 8.66 | 20,700.0 | 59.33 | 58.07 | 45,628.0 | 1,893,727 |
| searchfn | Stock | 9.73 | 9.25 | 20,354.0 | 59.58 | 58.25 | 45,276.0 | 1,893,727 |
| searchfn | Ownership | 9.05 | 8.78 | 22,090.0 | 22.38 | 21.52 | 32,086.0 | 55,721 |
| parallel4 | Ordinary | 9.05 | 8.70 | 20,040.0 | 59.91 | 58.64 | 44,378.0 | 1,891,939 |
| parallel4 | Stock | 9.82 | 9.30 | 19,624.0 | 59.88 | 58.64 | 43,944.0 | 1,891,939 |
| parallel4 | Ownership | 8.79 | 8.44 | 21,720.0 | 24.32 | 23.34 | 33,508.0 | 115,341 |

```sh
for w in treeleaf treepipe stackpause rwmutex guardpair deadlines forwardpipe fdwrite searchfn parallel4
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204 --sampler-cpu 1
done
```

### Stack pages across suspensions

The [paired comparison](testdata/bench/results/linux-amd64-v75-stack-comparison.json) uses the v75 [stack workload](testdata/bench/stackpause/main.go) with both checked toolchains. The first 32 descents end with workers waiting to resume. Every worker must then grow its stack again. Both builds check the result of all 64 descents. The workload has no explicit memory-management calls.

| Checked toolchain | Sampled peak RSS KiB, median | Median ms | p99 ms | Median CPU ms |
| --- | ---: | ---: | ---: | ---: |
| v74 | 34,068.0 (24/24) | 16.01 | 88.45 | 15.76 |
| v75 | 2,324.0 (24/24) | 14.58 | 30.71 | 14.36 |

Over 204 runs per build, the median paired change from v74 to v75 was -1.461 ms (95% interval -1.553 to -1.243 ms) for wall time and -1.405 ms (95% interval -1.520 to -1.229 ms) for CPU time. These estimates compare complete toolchains and include startup. The shorter memory-sampling pass may miss brief peaks. [Page residency tests](../../../../runtime/ownership_stack_linux_amd64_test.go) and [system call traces](shrink_linux_amd64_test.go) check reclamation independently.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload stackpause --baseline-ownership-go "$PREVIOUS/bin/go" --samples 204 --sampler-cpu 1
```

### Resident memory during repeated work on v76

The [sustained benchmark](testdata/bench/steady.py) measures [replacement](testdata/bench/steady/replace.go) in batches of one million operations, [map churn](testdata/bench/steady/churn.go) in batches of 131,072 operations at two working set sizes and [task groups](testdata/bench/steady/workers.go) in batches of 8,192 jobs at two group widths. Each case uses 12 fresh processes per mode and measurement, four warm-up batches and 24 measured batches. Both ordinary builds must match the stock binaries byte for byte. One and four CPUs refer to the process affinity mask and GOMAXPROCS.

Throughput uses the median time for 24 batches. Latency percentiles pool 288 checkpoint intervals and include pipe and scheduling overhead. CPU time covers the entire child process, including startup and warm-up operations. A separate run blocks the child at each checkpoint while the parent reads Linux `smaps_rollup`. RSS is the median of per-process medians. It includes stacks and retained pages. It can miss peaks within a batch.

For each process, fit a line to the 24 resident sizes and report the fitted change over all 23 intervals. The upper limit uses a one-sided 95% sign bound on the median of 12 fitted changes, assuming independent runs. The preselected budget is one 4 KiB page over the measured window. The bound applies to each case separately. A short flat window cannot establish that memory stays bounded indefinitely. The allocation ledger independently checks logical lifetimes.

| Case | CPUs | Mode | Operations/s | CPU ns/op | Batch p50 ms | p95 ms | p99 ms | RSS KiB | Change KiB | Upper KiB | Budget |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| [replace-1](testdata/bench/results/linux-amd64-v76-steady-1.json) | 1 | ordinary | 96,926,439 | 10.36 | 10.224 | 12.062 | 29.943 | 6,409.0 | 3.94 | 55.96 | over |
| [replace-1](testdata/bench/results/linux-amd64-v76-steady-1.json) | 1 | stock | 96,710,064 | 10.41 | 10.221 | 11.785 | 13.987 | 6,382.0 | 8.56 | 80.48 | over |
| [replace-1](testdata/bench/results/linux-amd64-v76-steady-1.json) | 1 | ownership | 138,113,712 | 7.26 | 7.121 | 9.415 | 20.194 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v76-steady-1.json) | 1 | ordinary | 44,872,375 | 22.78 | 2.892 | 3.189 | 4.201 | 1,658.0 | 0.00 | 6.40 | over |
| [churn-256](testdata/bench/results/linux-amd64-v76-steady-1.json) | 1 | stock | 44,611,753 | 22.92 | 2.908 | 3.411 | 14.127 | 1,660.0 | 0.00 | 7.60 | over |
| [churn-256](testdata/bench/results/linux-amd64-v76-steady-1.json) | 1 | ownership | 68,895,549 | 14.54 | 1.898 | 2.360 | 3.986 | 82.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v76-steady-1.json) | 1 | ordinary | 35,777,961 | 28.46 | 3.607 | 4.150 | 5.493 | 1,938.0 | 0.00 | 3.80 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v76-steady-1.json) | 1 | stock | 36,189,048 | 28.36 | 3.608 | 4.093 | 6.380 | 1,938.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v76-steady-1.json) | 1 | ownership | 48,128,312 | 21.08 | 2.622 | 3.192 | 3.713 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v76-steady-1.json) | 1 | ordinary | 5,300,270 | 197.10 | 1.494 | 2.232 | 5.062 | 6,196.0 | 1418.12 | 1836.84 | over |
| [workers-8](testdata/bench/results/linux-amd64-v76-steady-1.json) | 1 | stock | 5,294,430 | 199.29 | 1.512 | 1.895 | 2.160 | 6,170.0 | 1363.72 | 1856.04 | over |
| [workers-8](testdata/bench/results/linux-amd64-v76-steady-1.json) | 1 | ownership | 9,411,762 | 106.32 | 0.850 | 0.971 | 1.239 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v76-steady-1.json) | 1 | ordinary | 5,542,952 | 190.62 | 1.424 | 1.952 | 3.213 | 6,467.0 | 1512.62 | 1890.48 | over |
| [workers-128](testdata/bench/results/linux-amd64-v76-steady-1.json) | 1 | stock | 5,415,282 | 195.46 | 1.445 | 2.124 | 4.058 | 6,389.0 | 1540.30 | 1914.84 | over |
| [workers-128](testdata/bench/results/linux-amd64-v76-steady-1.json) | 1 | ownership | 9,410,574 | 106.72 | 0.838 | 1.110 | 1.665 | 228.0 | 0.00 | 0.00 | pass |
| [replace-1](testdata/bench/results/linux-amd64-v76-steady-4.json) | 4 | ordinary | 96,397,373 | 11.64 | 10.257 | 13.215 | 15.576 | 7,042.0 | 50.02 | 160.80 | over |
| [replace-1](testdata/bench/results/linux-amd64-v76-steady-4.json) | 4 | stock | 92,556,576 | 12.13 | 10.414 | 15.984 | 25.526 | 7,016.0 | 22.52 | 105.96 | over |
| [replace-1](testdata/bench/results/linux-amd64-v76-steady-4.json) | 4 | ownership | 136,159,752 | 7.35 | 7.143 | 8.264 | 10.647 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v76-steady-4.json) | 4 | ordinary | 41,816,179 | 24.19 | 2.993 | 4.104 | 9.635 | 1,790.0 | 4.94 | 9.56 | over |
| [churn-256](testdata/bench/results/linux-amd64-v76-steady-4.json) | 4 | stock | 43,164,163 | 24.13 | 2.997 | 3.744 | 7.236 | 1,790.0 | 2.16 | 7.16 | over |
| [churn-256](testdata/bench/results/linux-amd64-v76-steady-4.json) | 4 | ownership | 65,662,444 | 15.29 | 1.907 | 2.244 | 4.333 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v76-steady-4.json) | 4 | ordinary | 33,189,120 | 31.39 | 3.738 | 5.348 | 7.693 | 2,082.0 | 3.50 | 8.80 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v76-steady-4.json) | 4 | stock | 34,077,901 | 30.36 | 3.711 | 4.933 | 7.008 | 2,072.0 | 1.90 | 8.60 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v76-steady-4.json) | 4 | ownership | 44,525,319 | 23.55 | 2.734 | 4.185 | 7.292 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v76-steady-4.json) | 4 | ordinary | 3,265,154 | 405.61 | 2.360 | 3.450 | 5.715 | 6,932.0 | 1748.46 | 2008.80 | over |
| [workers-8](testdata/bench/results/linux-amd64-v76-steady-4.json) | 4 | stock | 3,404,811 | 387.95 | 2.351 | 3.681 | 6.855 | 7,001.0 | 1805.68 | 2093.92 | over |
| [workers-8](testdata/bench/results/linux-amd64-v76-steady-4.json) | 4 | ownership | 9,346,747 | 108.75 | 0.863 | 1.041 | 1.127 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v76-steady-4.json) | 4 | ordinary | 4,655,222 | 317.03 | 1.711 | 2.948 | 3.661 | 7,387.0 | 1689.24 | 1844.28 | over |
| [workers-128](testdata/bench/results/linux-amd64-v76-steady-4.json) | 4 | stock | 4,514,690 | 322.56 | 1.841 | 3.189 | 4.333 | 7,324.0 | 1632.48 | 1942.60 | over |
| [workers-128](testdata/bench/results/linux-amd64-v76-steady-4.json) | 4 | ownership | 9,837,453 | 103.07 | 0.820 | 0.947 | 1.099 | 230.0 | 0.00 | 0.00 | pass |

All ten v76 ownership cases met the 4 KiB growth budget. The upper bound on growth was zero in each case. Median resident memory ranged from 40 to 230 KiB. Both ordinary and stock Go met the growth budget only on one CPU with 4,096 keys. Exceeding the budget alone does not establish a leak.

Compared with ordinary Go, ownership throughput rose by 34.2% to 186.3% and CPU time per operation fell by 25.0% to 73.2%. All ten batch p99 times fell. For replacement on one CPU, ownership p99 was 20.194 ms, between the 29.943 ms for ordinary Go and 13.987 ms for stock Go. The two control executables were identical. The separate replacement runs below show how much the tail varies.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
```

### Pool updates on one thread

The [first](testdata/bench/results/linux-amd64-v76-pool-1.json), [second](testdata/bench/results/linux-amd64-v76-pool-2.json) and [third](testdata/bench/results/linux-amd64-v76-pool-3.json) comparisons add ownership v75 to the one-CPU replacement test. Each revision built its own executable. The [pool test](pool_linux_amd64_test.go) checks that a direct executable takes the serial path. Both revisions include other compiler changes, so these measurements compare complete revisions.

Latency uses nearest ranks across 864 post-warmup batches per mode. Each batch replaces one million owners. CPU and RSS are medians over 36 processes per mode, using separate launches for timing and memory. The baseline argument should name the v75 go command.

| Mode | Batch p50 ms | p95 ms | p99 ms | CPU ns/op | RSS KiB |
| --- | ---: | ---: | ---: | ---: | ---: |
| Ordinary | 9.984 | 11.183 | 14.921 | 10.214 | 6,408.0 |
| Go 1.27.5 | 9.983 | 11.089 | 29.009 | 10.236 | 6,415.0 |
| Ownership v75 | 8.411 | 10.918 | 21.346 | 8.505 | 40.0 |
| Ownership v76 | 7.023 | 9.875 | 13.709 | 7.084 | 40.0 |

Median CPU cost fell from 8.505 to 7.084 ns per replacement and was lower in all three comparisons. The pooled p99 fell from 21.346 to 13.709 ms. Individual p99 times were 115.379, 12.593 and 12.560 ms for v75 and 12.361, 16.432 and 22.264 ms for v76. Two of three comparisons favored v75 at p99. The pooled improvement does not establish a repeatable reduction in tail latency.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go" --workload replace --baseline-ownership-go "$GO_V75/bin/go"
```

### Whole process and build costs on v76

The [staging workload](testdata/bench/recordstage/main.go) runs 262,144 parallel assignments with nested records, fresh literals and repeated destinations. The [sleep workload](testdata/bench/sleepresult/main.go) forwards two results through 64 recursive calls for each of 2,048 waits. The [text workload](testdata/bench/buildtext/main.go) builds 131,072 labels and checks that each snapshot survives a reset and overwrite. The [replacement workload](testdata/bench/replace/main.go) measures one million owner replacements on a single thread.

The [acquisition workload](testdata/bench/guardpair/main.go) counts calls that replace two owners. Each round includes a successful replacement and a failure at each of the two acquisitions.

The [deadline workload](testdata/bench/deadlines/main.go) counts 4,096 sleeps and channel transfers across 64 workers. Each worker requests one to seven microseconds. The receiver checks each worker's sequence independently of the order in which timers expire. The elapsed time includes kernel wakeups and scheduler delays.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. After each spawn the sampler moves to CPU 1 while the child stays on CPU 4. Earlier runs with both processes pinned to the same CPU could observe only the launch of a short workload. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [recordstage](testdata/bench/results/linux-amd64-v76-recordstage.json) | Ordinary | 12.96 (12.807–13.112) | 16.22 | 37.85 | 12.49 | 96.1 | 6,466.0 (24/24) | 20,224,584 | 8.99 |
| [recordstage](testdata/bench/results/linux-amd64-v76-recordstage.json) | Stock | 13.06 (12.859–13.161) | 17.53 | 53.26 | 12.55 | 94.5 | 6,568.0 (24/24) | 20,072,766 | 9.76 |
| [recordstage](testdata/bench/results/linux-amd64-v76-recordstage.json) | Ownership | 0.80 (0.797–0.815) | 1.16 | 3.69 | 0.62 | 77.4 | 20.0 (24/24) | 326,227,677 | 8.79 |
| [sleepresult](testdata/bench/results/linux-amd64-v76-sleepresult.json) | Ordinary | 2.57 (2.535–2.611) | 3.03 | 4.08 | 2.30 | 85.9 | 1,796.0 (24/24) | 797,727 | 9.09 |
| [sleepresult](testdata/bench/results/linux-amd64-v76-sleepresult.json) | Stock | 2.53 (2.491–2.586) | 3.00 | 5.37 | 2.25 | 89.0 | 1,796.0 (24/24) | 808,554 | 9.99 |
| [sleepresult](testdata/bench/results/linux-amd64-v76-sleepresult.json) | Ownership | 2.15 (2.130–2.170) | 2.66 | 4.21 | 1.96 | 85.0 | 404.0 (24/24) | 953,756 | 9.59 |
| [buildtext](testdata/bench/results/linux-amd64-v76-buildtext.json) | Ordinary | 10.28 (10.196–10.367) | 12.24 | 28.60 | 9.87 | 93.9 | 5,884.0 (24/24) | 12,756,034 | 11.51 |
| [buildtext](testdata/bench/results/linux-amd64-v76-buildtext.json) | Stock | 10.21 (10.160–10.287) | 12.43 | 31.88 | 9.81 | 94.2 | 5,884.0 (24/24) | 12,832,931 | 12.61 |
| [buildtext](testdata/bench/results/linux-amd64-v76-buildtext.json) | Ownership | 3.50 (3.472–3.522) | 4.03 | 5.56 | 3.30 | 94.5 | 248.0 (24/24) | 37,492,774 | 12.65 |
| [replace](testdata/bench/results/linux-amd64-v76-replace.json) | Ordinary | 11.73 (11.581–11.884) | 15.88 | 18.43 | 11.26 | 93.8 | 5,996.0 (24/24) | 85,264,180 | 7.43 |
| [replace](testdata/bench/results/linux-amd64-v76-replace.json) | Stock | 11.69 (11.571–11.782) | 14.70 | 20.21 | 11.22 | 95.9 | 6,194.0 (24/24) | 85,571,993 | 8.38 |
| [replace](testdata/bench/results/linux-amd64-v76-replace.json) | Ownership | 7.33 (7.261–7.358) | 8.70 | 14.88 | 7.08 | 97.2 | 24.0 (24/24) | 136,514,159 | 8.39 |
| [guardpair](testdata/bench/results/linux-amd64-v76-guardpair.json) | Ordinary | 11.52 (11.386–11.582) | 14.69 | 17.33 | 11.13 | 96.8 | 3,106.0 (24/24) | 4,267,559 | 10.03 |
| [guardpair](testdata/bench/results/linux-amd64-v76-guardpair.json) | Stock | 11.47 (11.413–11.619) | 13.39 | 17.54 | 11.11 | 96.6 | 3,112.0 (24/24) | 4,286,032 | 11.25 |
| [guardpair](testdata/bench/results/linux-amd64-v76-guardpair.json) | Ownership | 1.62 (1.605–1.632) | 2.23 | 3.73 | 1.42 | 87.8 | 24.0 (24/24) | 30,301,611 | 9.92 |
| [deadlines](testdata/bench/results/linux-amd64-v76-deadlines.json) | Ordinary | 10.41 (10.126–10.644) | 13.35 | 14.96 | 3.23 | 31.3 | 1,820.0 (24/24) | 393,446 | 9.76 |
| [deadlines](testdata/bench/results/linux-amd64-v76-deadlines.json) | Stock | 9.75 (9.584–10.470) | 13.36 | 17.19 | 3.23 | 31.1 | 1,820.0 (24/24) | 419,906 | 10.80 |
| [deadlines](testdata/bench/results/linux-amd64-v76-deadlines.json) | Ownership | 2.80 (2.777–2.826) | 3.45 | 4.24 | 2.46 | 84.0 | 464.0 (24/24) | 1,462,476 | 9.98 |
| [forwardpipe](testdata/bench/results/linux-amd64-v76-forwardpipe.json) | Ordinary | 11.34 (11.251–11.453) | 12.87 | 16.22 | 11.02 | 97.0 | 2,740.0 (24/24) | 2,890,054 | 10.29 |
| [forwardpipe](testdata/bench/results/linux-amd64-v76-forwardpipe.json) | Stock | 11.39 (11.347–11.454) | 12.53 | 13.53 | 11.06 | 95.1 | 2,738.0 (24/24) | 2,877,099 | 11.31 |
| [forwardpipe](testdata/bench/results/linux-amd64-v76-forwardpipe.json) | Ownership | 6.26 (6.236–6.301) | 7.10 | 9.74 | 6.07 | 96.8 | 116.0 (24/24) | 5,234,974 | 10.32 |
| [fdwrite](testdata/bench/results/linux-amd64-v76-fdwrite.json) | Ordinary | 2.66 (2.641–2.690) | 3.15 | 4.12 | 2.40 | 90.0 | 1,656 (23/24) | 1,577,097,129 | 9.88 |
| [fdwrite](testdata/bench/results/linux-amd64-v76-fdwrite.json) | Stock | 2.67 (2.649–2.699) | 3.05 | 3.43 | 2.40 | 90.2 | 1,656.0 (24/24) | 1,568,332,303 | 10.76 |
| [fdwrite](testdata/bench/results/linux-amd64-v76-fdwrite.json) | Ownership | 1.60 (1.573–1.613) | 1.88 | 2.67 | 1.40 | 88.5 | 48.0 (24/24) | 2,628,071,772 | 9.53 |
| [searchfn](testdata/bench/results/linux-amd64-v76-searchfn.json) | Ordinary | 4.21 (4.171–4.290) | 4.85 | 7.51 | 3.93 | 93.0 | 1,668.0 (24/24) | 62,313,822 | 9.09 |
| [searchfn](testdata/bench/results/linux-amd64-v76-searchfn.json) | Stock | 4.23 (4.170–4.272) | 5.25 | 7.91 | 3.95 | 92.9 | 1,668.0 (24/24) | 61,956,370 | 10.12 |
| [searchfn](testdata/bench/results/linux-amd64-v76-searchfn.json) | Ownership | 3.33 (3.308–3.352) | 4.04 | 5.67 | 3.14 | 92.6 | 48.0 (24/24) | 78,691,391 | 9.06 |
| [parallel4](testdata/bench/results/linux-amd64-v76-parallel4.json) | Ordinary | 38.70 (38.574–38.823) | 42.92 | 66.22 | 38.28 | 97.8 | 1,668.0 (24/24) | 1,653,853,052 | 9.05 |
| [parallel4](testdata/bench/results/linux-amd64-v76-parallel4.json) | Stock | 38.69 (38.598–38.849) | 41.84 | 50.33 | 38.26 | 98.8 | 1,668.0 (24/24) | 1,654,135,877 | 9.96 |
| [parallel4](testdata/bench/results/linux-amd64-v76-parallel4.json) | Ownership | 18.73 (18.655–18.849) | 21.87 | 24.60 | 18.50 | 98.2 | 128.0 (24/24) | 3,417,189,927 | 8.78 |

Across the ten v76 workloads, ownership reduced median wall time by 16% to 94% and median CPU time by 15% to 95% relative to ordinary Go. The largest change was for recordstage, where median wall time fell from 12.96 to 0.80 ms. Nine p99 times fell. For sleepresult, the median fell from 2.57 to 2.15 ms while p99 rose from 4.08 to 4.21 ms. Sampled peak RSS medians fell for all ten workloads, with at least 23 of 24 launches observed in every mode. These measurements include process startup on one CPU.

The checked compiler took longer on five main packages. The largest relative increase was for replace, from 7.43 to 8.39 ms. All ten checked executables were smaller and linked faster. With ownership disabled, the ten executables were byte-identical to stock Go. The fork's ordinary compiler took 7.9% to 11.3% less time and used 0.8% to 3.0% more memory at the median sampled peak. The memory increase remains an open issue. These warm main-package measurements cannot establish costs for a clean build of a large application.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| recordstage | Ordinary | 8.99 | 8.68 | 20,166.0 | 63.23 | 62.14 | 44,180.0 | 1,891,919 |
| recordstage | Stock | 9.76 | 9.21 | 19,796.0 | 64.11 | 62.81 | 43,970.0 | 1,891,919 |
| recordstage | Ownership | 8.79 | 8.46 | 21,604.0 | 22.80 | 21.89 | 31,774.0 | 42,342 |
| sleepresult | Ordinary | 9.09 | 8.78 | 20,534.0 | 67.15 | 65.75 | 49,300.0 | 1,953,185 |
| sleepresult | Stock | 9.99 | 9.47 | 20,100.0 | 67.77 | 66.17 | 49,068.0 | 1,953,185 |
| sleepresult | Ownership | 9.59 | 9.31 | 22,424.0 | 24.86 | 23.84 | 33,444.0 | 116,783 |
| buildtext | Ordinary | 11.51 | 11.16 | 21,404.0 | 66.74 | 65.38 | 48,002.0 | 1,912,107 |
| buildtext | Stock | 12.61 | 11.94 | 21,244.0 | 66.92 | 65.31 | 47,752.0 | 1,912,107 |
| buildtext | Ownership | 12.65 | 12.24 | 22,654.0 | 25.43 | 24.44 | 33,342.0 | 124,047 |
| replace | Ordinary | 7.43 | 7.09 | 19,552.0 | 65.89 | 64.56 | 43,580.0 | 1,891,570 |
| replace | Stock | 8.38 | 7.78 | 18,988.0 | 66.40 | 64.74 | 43,898.0 | 1,891,570 |
| replace | Ownership | 8.39 | 8.01 | 21,584.0 | 24.29 | 23.29 | 32,586.0 | 50,026 |
| guardpair | Ordinary | 10.03 | 9.70 | 20,500.0 | 63.37 | 62.14 | 44,438.0 | 1,892,486 |
| guardpair | Stock | 11.25 | 10.58 | 20,084.0 | 67.28 | 65.83 | 44,232.0 | 1,892,486 |
| guardpair | Ownership | 9.92 | 9.50 | 22,232.0 | 23.40 | 22.40 | 32,566.0 | 50,745 |
| deadlines | Ordinary | 9.76 | 9.43 | 20,706.0 | 69.26 | 67.94 | 49,340.0 | 1,953,093 |
| deadlines | Stock | 10.80 | 10.12 | 20,274.0 | 70.51 | 69.01 | 48,554.0 | 1,953,093 |
| deadlines | Ownership | 9.98 | 9.65 | 22,116 | 25.77 | 24.75 | 33,426.0 | 116,023 |
| forwardpipe | Ordinary | 10.29 | 9.99 | 20,432.0 | 60.98 | 59.73 | 44,332.0 | 1,896,994 |
| forwardpipe | Stock | 11.31 | 10.67 | 20,094.0 | 62.02 | 60.91 | 43,864.0 | 1,896,994 |
| forwardpipe | Ownership | 10.32 | 10.00 | 22,220.0 | 24.73 | 23.80 | 33,326.0 | 116,083 |
| fdwrite | Ordinary | 9.88 | 9.57 | 21,804.0 | 69.53 | 68.20 | 48,680.0 | 1,949,887 |
| fdwrite | Stock | 10.76 | 10.14 | 21,500.0 | 70.87 | 69.35 | 47,484.0 | 1,949,887 |
| fdwrite | Ownership | 9.53 | 9.20 | 22,906.0 | 23.67 | 22.67 | 32,680.0 | 128,511 |
| searchfn | Ordinary | 9.09 | 8.81 | 20,612.0 | 61.38 | 60.26 | 45,720.0 | 1,893,727 |
| searchfn | Stock | 10.12 | 9.61 | 20,358.0 | 61.49 | 60.45 | 45,440.0 | 1,893,727 |
| searchfn | Ownership | 9.06 | 8.77 | 22,228.0 | 22.92 | 21.88 | 32,250.0 | 55,793 |
| parallel4 | Ordinary | 9.05 | 8.67 | 20,034.0 | 60.68 | 59.47 | 43,666.0 | 1,891,939 |
| parallel4 | Stock | 9.96 | 9.38 | 19,628.0 | 61.38 | 60.18 | 43,526.0 | 1,891,939 |
| parallel4 | Ownership | 8.78 | 8.43 | 21,820.0 | 24.75 | 23.75 | 33,452.0 | 115,373 |

```sh
for w in recordstage sleepresult buildtext replace guardpair deadlines forwardpipe fdwrite searchfn parallel4
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204 --sampler-cpu 1
done
```

### Resident memory during repeated work on v77

The [sustained benchmark](testdata/bench/steady.py) measures [replacement](testdata/bench/steady/replace.go) in batches of one million operations, [map churn](testdata/bench/steady/churn.go) in batches of 131,072 operations at two working set sizes and [task groups](testdata/bench/steady/workers.go) in batches of 8,192 jobs at two group widths. Each case uses 12 fresh processes per mode and measurement, four warm-up batches and 24 measured batches. Both ordinary builds must match the stock binaries byte for byte. One and four CPUs refer to the process affinity mask and GOMAXPROCS.

Throughput uses the median time for 24 batches. Latency percentiles pool 288 checkpoint intervals and include pipe and scheduling overhead. CPU time covers the entire child process, including startup and warm-up operations. A separate run blocks the child at each checkpoint while the parent reads Linux `smaps_rollup`. RSS is the median of per-process medians. It includes stacks and retained pages. It can miss peaks within a batch.

For each process, fit a line to the 24 resident sizes and report the fitted change over all 23 intervals. The upper limit uses a one-sided 95% sign bound on the median of 12 fitted changes, assuming independent runs. The preselected budget is one 4 KiB page over the measured window. The bound applies to each case separately. A short flat window cannot establish that memory stays bounded indefinitely. The allocation ledger independently checks logical lifetimes.

| Case | CPUs | Mode | Operations/s | CPU ns/op | Batch p50 ms | p95 ms | p99 ms | RSS KiB | Change KiB | Upper KiB | Budget |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| [replace-1](testdata/bench/results/linux-amd64-v77-steady-1.json) | 1 | ordinary | 96,734,459 | 10.41 | 10.153 | 13.031 | 31.285 | 6,350.0 | 6.58 | 63.88 | over |
| [replace-1](testdata/bench/results/linux-amd64-v77-steady-1.json) | 1 | stock | 97,005,089 | 10.45 | 10.122 | 12.277 | 17.376 | 6,460.0 | 0.00 | 16.56 | over |
| [replace-1](testdata/bench/results/linux-amd64-v77-steady-1.json) | 1 | ownership | 135,372,658 | 7.38 | 7.226 | 8.798 | 19.917 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v77-steady-1.json) | 1 | ordinary | 43,696,771 | 23.47 | 2.941 | 3.281 | 6.023 | 1,660.0 | 0.92 | 10.80 | over |
| [churn-256](testdata/bench/results/linux-amd64-v77-steady-1.json) | 1 | stock | 43,903,743 | 23.48 | 2.954 | 3.170 | 3.533 | 1,660.0 | 0.00 | 6.40 | over |
| [churn-256](testdata/bench/results/linux-amd64-v77-steady-1.json) | 1 | ownership | 68,605,855 | 14.58 | 1.919 | 2.324 | 2.410 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v77-steady-1.json) | 1 | ordinary | 35,690,433 | 28.76 | 3.619 | 4.286 | 6.230 | 1,936.0 | 0.00 | 2.52 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v77-steady-1.json) | 1 | stock | 35,648,844 | 28.90 | 3.628 | 5.118 | 7.833 | 1,940.0 | 0.00 | 1.76 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v77-steady-1.json) | 1 | ownership | 46,862,974 | 22.37 | 2.728 | 3.946 | 5.452 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v77-steady-1.json) | 1 | ordinary | 5,317,746 | 198.19 | 1.525 | 2.005 | 3.214 | 6,200.0 | 1424.52 | 1856.04 | over |
| [workers-8](testdata/bench/results/linux-amd64-v77-steady-1.json) | 1 | stock | 5,207,364 | 200.36 | 1.537 | 2.047 | 3.306 | 6,196.0 | 1470.80 | 1877.00 | over |
| [workers-8](testdata/bench/results/linux-amd64-v77-steady-1.json) | 1 | ownership | 8,887,198 | 112.89 | 0.905 | 1.166 | 2.233 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v77-steady-1.json) | 1 | ordinary | 5,570,034 | 188.81 | 1.419 | 2.121 | 2.971 | 6,483.0 | 1519.98 | 1619.56 | over |
| [workers-128](testdata/bench/results/linux-amd64-v77-steady-1.json) | 1 | stock | 5,611,794 | 187.23 | 1.404 | 1.999 | 2.988 | 6,380.0 | 1360.64 | 1551.72 | over |
| [workers-128](testdata/bench/results/linux-amd64-v77-steady-1.json) | 1 | ownership | 9,749,076 | 103.39 | 0.815 | 1.067 | 2.977 | 228.0 | 0.00 | 0.00 | pass |
| [replace-1](testdata/bench/results/linux-amd64-v77-steady-4.json) | 4 | ordinary | 90,915,357 | 12.35 | 10.811 | 16.591 | 41.554 | 7,045.0 | 21.30 | 211.36 | over |
| [replace-1](testdata/bench/results/linux-amd64-v77-steady-4.json) | 4 | stock | 91,874,162 | 12.22 | 10.578 | 14.019 | 20.521 | 7,080.0 | 124.14 | 208.48 | over |
| [replace-1](testdata/bench/results/linux-amd64-v77-steady-4.json) | 4 | ownership | 134,298,692 | 7.47 | 7.276 | 9.571 | 16.172 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v77-steady-4.json) | 4 | ordinary | 41,349,148 | 26.03 | 3.068 | 3.991 | 5.886 | 1,794.0 | 4.76 | 5.76 | over |
| [churn-256](testdata/bench/results/linux-amd64-v77-steady-4.json) | 4 | stock | 42,135,805 | 25.33 | 3.041 | 5.492 | 18.752 | 1,794.0 | 0.88 | 5.24 | over |
| [churn-256](testdata/bench/results/linux-amd64-v77-steady-4.json) | 4 | ownership | 61,284,929 | 16.42 | 1.993 | 2.970 | 4.465 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v77-steady-4.json) | 4 | ordinary | 33,307,720 | 31.05 | 3.835 | 5.296 | 7.794 | 2,074.0 | 3.16 | 9.40 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v77-steady-4.json) | 4 | stock | 33,333,799 | 31.04 | 3.747 | 5.289 | 7.909 | 2,078.0 | 9.40 | 10.04 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v77-steady-4.json) | 4 | ownership | 44,544,474 | 23.05 | 2.837 | 4.372 | 6.901 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v77-steady-4.json) | 4 | ordinary | 3,275,562 | 399.99 | 2.452 | 3.430 | 5.799 | 6,915.0 | 1670.36 | 1858.28 | over |
| [workers-8](testdata/bench/results/linux-amd64-v77-steady-4.json) | 4 | stock | 3,517,308 | 383.27 | 2.280 | 3.191 | 5.228 | 6,962.0 | 1773.18 | 1927.72 | over |
| [workers-8](testdata/bench/results/linux-amd64-v77-steady-4.json) | 4 | ownership | 9,280,431 | 108.64 | 0.852 | 1.092 | 1.492 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v77-steady-4.json) | 4 | ordinary | 4,255,253 | 311.53 | 1.876 | 4.403 | 10.157 | 7,329.0 | 1667.50 | 2156.92 | over |
| [workers-128](testdata/bench/results/linux-amd64-v77-steady-4.json) | 4 | stock | 4,367,125 | 322.97 | 1.768 | 3.163 | 6.596 | 7,328.0 | 1804.02 | 1955.40 | over |
| [workers-128](testdata/bench/results/linux-amd64-v77-steady-4.json) | 4 | ownership | 9,791,817 | 104.00 | 0.820 | 0.990 | 1.107 | 228.0 | 0.00 | 0.00 | pass |

All ten v77 ownership cases met the 4 KiB growth budget. The upper bound on growth was zero in each case. Median resident memory ranged from 40 to 228 KiB. Both ordinary and stock Go met the growth budget only on one CPU with 4,096 keys. Exceeding the budget alone does not establish a leak.

Compared with ordinary Go, ownership throughput rose by 31.3% to 183.3% and CPU time per operation fell by 22.2% to 72.8%. Nine batch p99 times fell. For groups of 128 workers on one CPU, p99 rose from 2.971 to 2.977 ms. For replacement on one CPU, ownership p99 was 19.917 ms, between the 31.285 ms for ordinary Go and 17.376 ms for stock Go. The two control executables were identical. The separate replacement runs below show how much the tail varies.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
```

### Whole process and build costs on v77

The [argument workload](testdata/bench/argtable/main.go) borrows a single-element prefix of the argument table for 2,097,152 calls. The [child workload](testdata/bench/childexit/main.go) launches 1,024 parents. Every child sends a result, half leave through a call to Goexit and the others send one more value. Each iteration counts one parent launch.

### Stack reuse in the child workload

In [204 paired launches](testdata/bench/results/linux-amd64-v77-stackcompare.json), the compiler, workload and runtime checks were fixed. A runtime overlay disabled admission to the cache for one executable. A retired stack has to be detached and cleared before another worker can use it. Separate [system call counts](testdata/bench/results/linux-amd64-v77-stacktraces.json) with matching executable hashes showed 1,025 calls each to mmap, mprotect and munmap for fresh stacks and two of each with reuse. The workload exchanges messages inside the launch loop. A burst in which every worker remains live needs separate storage for each stack.

| Stack policy | Median ms | p99 ms | CPU ms | Operations/s | Sampled peak KiB |
| --- | ---: | ---: | ---: | ---: | ---: |
| Fresh | 4.12 | 7.98 | 3.92 | 248,494 | 100.0 (24/24) |
| Reuse | 0.50 | 1.42 | 0.32 | 2,054,927 | 100.0 (24/24) |

The median paired change with reuse was -3.603 ms (95% interval -3.641 to -3.545) for wall time and -3.593 ms (95% interval -3.621 to -3.538) for CPU time. These estimates include process startup and shutdown.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload childexit --compare-stack-reuse --samples 204 --sampler-cpu 1
```

### Other workloads

The [staging workload](testdata/bench/recordstage/main.go) runs 262,144 parallel assignments with nested records, fresh literals and repeated destinations. The [sleep workload](testdata/bench/sleepresult/main.go) forwards two results through 64 recursive calls for each of 2,048 waits. The [text workload](testdata/bench/buildtext/main.go) builds 131,072 labels and checks that each snapshot survives a reset and overwrite. The [replacement workload](testdata/bench/replace/main.go) measures one million owner replacements on a single thread.

The [acquisition workload](testdata/bench/guardpair/main.go) counts calls that replace two owners. Each round includes a successful replacement and a failure at each of the two acquisitions.

The [deadline workload](testdata/bench/deadlines/main.go) counts 4,096 sleeps and channel transfers across 64 workers. Each worker requests one to seven microseconds. The receiver checks each worker's sequence independently of the order in which timers expire. The elapsed time includes kernel wakeups and scheduler delays.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. After each spawn the sampler moves to CPU 1 while the child stays on CPU 4. Earlier runs with both processes pinned to the same CPU could observe only the launch of a short workload. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [argtable](testdata/bench/results/linux-amd64-v77-argtable.json) | Ordinary | 6.38 (6.323–6.485) | 8.33 | 12.99 | 6.07 | 94.6 | 1,752.0 (24/24) | 328,503,003 | 8.92 |
| [argtable](testdata/bench/results/linux-amd64-v77-argtable.json) | Stock | 6.39 (6.335–6.496) | 7.71 | 12.93 | 6.10 | 94.6 | 1,752.0 (24/24) | 328,123,120 | 10.03 |
| [argtable](testdata/bench/results/linux-amd64-v77-argtable.json) | Ownership | 4.05 (3.987–4.088) | 5.50 | 10.96 | 3.83 | 94.7 | 24.0 (24/24) | 517,573,647 | 8.91 |
| [childexit](testdata/bench/results/linux-amd64-v77-childexit.json) | Ordinary | 2.47 (2.415–2.514) | 3.37 | 6.03 | 2.16 | 87.5 | 3,026.0 (24/24) | 414,435 | 10.42 |
| [childexit](testdata/bench/results/linux-amd64-v77-childexit.json) | Stock | 2.51 (2.444–2.536) | 3.45 | 11.75 | 2.19 | 79.4 | 3,006.0 (24/24) | 408,456 | 11.44 |
| [childexit](testdata/bench/results/linux-amd64-v77-childexit.json) | Ownership | 0.52 (0.510–0.528) | 0.79 | 2.41 | 0.33 | 48.4 | 104.0 (24/24) | 1,980,169 | 10.84 |
| [recordstage](testdata/bench/results/linux-amd64-v77-recordstage.json) | Ordinary | 13.12 (13.013–13.232) | 15.56 | 17.80 | 12.64 | 96.4 | 6,398.0 (24/24) | 19,980,306 | 9.04 |
| [recordstage](testdata/bench/results/linux-amd64-v77-recordstage.json) | Stock | 13.07 (12.916–13.165) | 15.50 | 30.79 | 12.59 | 93.8 | 6,426.0 (24/24) | 20,049,549 | 9.96 |
| [recordstage](testdata/bench/results/linux-amd64-v77-recordstage.json) | Ownership | 0.81 (0.801–0.828) | 1.04 | 1.64 | 0.63 | 77.2 | 20 (23/24) | 322,581,005 | 9.00 |
| [sleepresult](testdata/bench/results/linux-amd64-v77-sleepresult.json) | Ordinary | 2.68 (2.624–2.716) | 3.28 | 4.45 | 2.39 | 87.8 | 1,796.0 (24/24) | 764,010 | 9.34 |
| [sleepresult](testdata/bench/results/linux-amd64-v77-sleepresult.json) | Stock | 2.64 (2.612–2.676) | 3.57 | 5.39 | 2.35 | 88.9 | 1,796.0 (24/24) | 775,212 | 10.34 |
| [sleepresult](testdata/bench/results/linux-amd64-v77-sleepresult.json) | Ownership | 2.19 (2.170–2.219) | 2.74 | 3.11 | 2.00 | 91.0 | 404.0 (24/24) | 933,133 | 10.05 |
| [buildtext](testdata/bench/results/linux-amd64-v77-buildtext.json) | Ordinary | 10.82 (10.699–10.913) | 14.83 | 28.93 | 10.34 | 94.5 | 5,884.0 (24/24) | 12,113,470 | 12.26 |
| [buildtext](testdata/bench/results/linux-amd64-v77-buildtext.json) | Stock | 10.70 (10.607–10.887) | 14.64 | 44.19 | 10.23 | 92.6 | 5,884.0 (24/24) | 12,254,505 | 13.48 |
| [buildtext](testdata/bench/results/linux-amd64-v77-buildtext.json) | Ownership | 3.67 (3.631–3.702) | 4.85 | 6.56 | 3.46 | 93.8 | 248.0 (24/24) | 35,706,697 | 13.68 |
| [replace](testdata/bench/results/linux-amd64-v77-replace.json) | Ordinary | 11.46 (11.345–11.649) | 13.32 | 15.07 | 11.02 | 95.0 | 6,128.0 (24/24) | 87,262,426 | 7.26 |
| [replace](testdata/bench/results/linux-amd64-v77-replace.json) | Stock | 11.43 (11.333–11.537) | 14.03 | 19.96 | 10.99 | 93.2 | 6,116 (23/24) | 87,506,956 | 8.12 |
| [replace](testdata/bench/results/linux-amd64-v77-replace.json) | Ownership | 7.29 (7.231–7.352) | 8.66 | 15.07 | 7.07 | 95.8 | 24.0 (24/24) | 137,129,292 | 8.11 |
| [guardpair](testdata/bench/results/linux-amd64-v77-guardpair.json) | Ordinary | 11.64 (11.562–11.831) | 14.01 | 16.68 | 11.28 | 96.2 | 3,106.0 (24/24) | 4,221,088 | 10.18 |
| [guardpair](testdata/bench/results/linux-amd64-v77-guardpair.json) | Stock | 11.70 (11.575–11.789) | 14.35 | 17.55 | 11.34 | 96.8 | 3,104.0 (24/24) | 4,201,940 | 11.17 |
| [guardpair](testdata/bench/results/linux-amd64-v77-guardpair.json) | Ownership | 1.65 (1.619–1.662) | 2.05 | 3.21 | 1.44 | 88.2 | 24.0 (24/24) | 29,792,567 | 10.13 |
| [deadlines](testdata/bench/results/linux-amd64-v77-deadlines.json) | Ordinary | 9.81 (9.645–10.400) | 12.87 | 14.88 | 3.30 | 32.8 | 1,820.0 (24/24) | 417,735 | 9.91 |
| [deadlines](testdata/bench/results/linux-amd64-v77-deadlines.json) | Stock | 10.10 (9.646–10.577) | 13.51 | 15.42 | 3.31 | 32.7 | 1,820.0 (24/24) | 405,454 | 11.17 |
| [deadlines](testdata/bench/results/linux-amd64-v77-deadlines.json) | Ownership | 2.87 (2.838–2.892) | 3.45 | 5.08 | 2.51 | 84.6 | 464.0 (24/24) | 1,429,114 | 10.21 |
| [forwardpipe](testdata/bench/results/linux-amd64-v77-forwardpipe.json) | Ordinary | 11.96 (11.802–12.052) | 14.30 | 16.50 | 11.58 | 96.3 | 2,740.0 (24/24) | 2,740,209 | 10.77 |
| [forwardpipe](testdata/bench/results/linux-amd64-v77-forwardpipe.json) | Stock | 11.98 (11.854–12.075) | 14.28 | 16.14 | 11.62 | 92.9 | 2,740.0 (24/24) | 2,735,756 | 11.82 |
| [forwardpipe](testdata/bench/results/linux-amd64-v77-forwardpipe.json) | Ownership | 6.52 (6.477–6.579) | 7.79 | 10.70 | 6.32 | 95.5 | 116.0 (24/24) | 5,022,548 | 10.88 |
| [parallel4](testdata/bench/results/linux-amd64-v77-parallel4.json) | Ordinary | 40.11 (39.755–40.479) | 48.58 | 92.10 | 39.60 | 96.4 | 1,668.0 (24/24) | 1,595,554,048 | 9.30 |
| [parallel4](testdata/bench/results/linux-amd64-v77-parallel4.json) | Stock | 40.01 (39.763–40.413) | 45.73 | 77.60 | 39.54 | 97.3 | 1,664.0 (24/24) | 1,599,561,760 | 10.53 |
| [parallel4](testdata/bench/results/linux-amd64-v77-parallel4.json) | Ownership | 19.36 (19.200–19.568) | 21.61 | 27.75 | 19.08 | 98.3 | 128.0 (24/24) | 3,305,812,103 | 9.17 |

Across the ten v77 workloads, ownership reduced median wall time by 18% to 94% and median CPU time by 16% to 95% relative to ordinary Go. The largest change was for recordstage, where median wall time fell from 13.12 to 0.81 ms. Nine p99 times fell. For replace, the median fell from 11.46 to 7.29 ms while p99 stayed at 15.07 ms. Sampled peak RSS medians fell for all ten workloads, with at least 23 of 24 launches observed in every mode. These measurements include process startup on one CPU.

The checked compiler took longer on six main packages. The largest relative increase was for replace, from 7.26 to 8.11 ms. All ten checked executables were smaller and linked faster. With ownership disabled, the ten executables were byte-identical to stock Go. The fork's ordinary compiler took 8.9% to 11.7% less time and used 1.2% to 3.3% more memory at the median sampled peak. The memory increase remains an open issue. These warm main-package measurements cannot establish costs for a clean build of a large application.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| argtable | Ordinary | 8.92 | 8.52 | 20,712.0 | 79.52 | 78.23 | 54,726.0 | 2,025,634 |
| argtable | Stock | 10.03 | 9.34 | 20,468.0 | 79.45 | 77.96 | 54,456.0 | 2,025,634 |
| argtable | Ownership | 8.91 | 8.54 | 21,760.0 | 24.62 | 23.53 | 31,948.0 | 48,534 |
| childexit | Ordinary | 10.42 | 10.04 | 21,382.0 | 67.25 | 65.90 | 43,436.0 | 1,893,244 |
| childexit | Stock | 11.44 | 10.77 | 21,040.0 | 68.00 | 66.51 | 43,458.0 | 1,893,244 |
| childexit | Ownership | 10.84 | 10.42 | 22,852.0 | 26.51 | 25.45 | 33,270.0 | 115,417 |
| recordstage | Ordinary | 9.04 | 8.67 | 20,162.0 | 64.69 | 63.41 | 43,964.0 | 1,891,919 |
| recordstage | Stock | 9.96 | 9.33 | 19,824.0 | 64.46 | 63.05 | 43,202.0 | 1,891,919 |
| recordstage | Ownership | 9.00 | 8.62 | 21,646.0 | 23.66 | 22.66 | 31,748.0 | 42,342 |
| sleepresult | Ordinary | 9.34 | 9.02 | 20,634.0 | 70.89 | 69.47 | 49,400.0 | 1,953,185 |
| sleepresult | Stock | 10.34 | 9.75 | 20,148.0 | 71.46 | 70.02 | 49,038.0 | 1,953,185 |
| sleepresult | Ownership | 10.05 | 9.69 | 22,460.0 | 26.34 | 25.24 | 33,296.0 | 116,783 |
| buildtext | Ordinary | 12.26 | 11.85 | 21,480.0 | 72.12 | 70.94 | 47,988.0 | 1,912,107 |
| buildtext | Stock | 13.48 | 12.69 | 21,130.0 | 72.73 | 70.99 | 47,888.0 | 1,912,107 |
| buildtext | Ownership | 13.68 | 13.22 | 22,906.0 | 27.64 | 26.56 | 33,620.0 | 124,007 |
| replace | Ordinary | 7.26 | 6.92 | 19,624.0 | 64.02 | 62.70 | 43,510.0 | 1,891,570 |
| replace | Stock | 8.12 | 7.55 | 18,988.0 | 64.49 | 63.16 | 43,344.0 | 1,891,570 |
| replace | Ownership | 8.11 | 7.76 | 21,708 | 23.57 | 22.54 | 32,278.0 | 50,042 |
| guardpair | Ordinary | 10.18 | 9.87 | 20,560.0 | 64.83 | 63.55 | 43,770.0 | 1,892,486 |
| guardpair | Stock | 11.17 | 10.58 | 20,088.0 | 67.08 | 65.55 | 43,422.0 | 1,892,486 |
| guardpair | Ownership | 10.13 | 9.76 | 22,398.0 | 24.11 | 23.01 | 32,420.0 | 50,745 |
| deadlines | Ordinary | 9.91 | 9.60 | 20,802.0 | 70.27 | 69.02 | 49,268.0 | 1,953,093 |
| deadlines | Stock | 11.17 | 10.48 | 20,284.0 | 70.74 | 69.28 | 48,348.0 | 1,953,093 |
| deadlines | Ownership | 10.21 | 9.80 | 22,268.0 | 26.05 | 25.04 | 33,326.0 | 116,047 |
| forwardpipe | Ordinary | 10.77 | 10.42 | 20,514.0 | 65.62 | 64.23 | 44,034.0 | 1,896,994 |
| forwardpipe | Stock | 11.82 | 11.12 | 20,086.0 | 64.98 | 63.86 | 43,438.0 | 1,896,994 |
| forwardpipe | Ownership | 10.88 | 10.46 | 22,390.0 | 26.06 | 25.12 | 33,486.0 | 116,067 |
| parallel4 | Ordinary | 9.30 | 8.93 | 20,112.0 | 65.03 | 63.67 | 43,604.0 | 1,891,939 |
| parallel4 | Stock | 10.53 | 9.81 | 19,628.0 | 64.61 | 63.44 | 43,248.0 | 1,891,939 |
| parallel4 | Ownership | 9.17 | 8.77 | 21,980.0 | 26.12 | 24.95 | 33,408.0 | 115,389 |

```sh
for w in argtable childexit recordstage sleepresult buildtext replace guardpair deadlines forwardpipe parallel4
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204 --sampler-cpu 1
done
```

### Resident memory during repeated work on v79

The [sustained benchmark](testdata/bench/steady.py) measures [replacement](testdata/bench/steady/replace.go) in batches of one million operations, [map churn](testdata/bench/steady/churn.go) in batches of 131,072 operations at two working set sizes and [task groups](testdata/bench/steady/workers.go) in batches of 8,192 jobs at two group widths. Each case uses 12 fresh processes per mode and measurement, four warm-up batches and 24 measured batches. Both ordinary builds must match the stock binaries byte for byte. One and four CPUs refer to the process affinity mask and GOMAXPROCS.

Throughput uses the median time for 24 batches. Latency percentiles pool 288 checkpoint intervals and include pipe and scheduling overhead. CPU time covers the entire child process, including startup and warm-up operations. A separate run blocks the child at each checkpoint while the parent reads Linux `smaps_rollup`. RSS is the median of per-process medians. It includes stacks and retained pages. It can miss peaks within a batch.

For each process, fit a line to the 24 resident sizes and report the fitted change over all 23 intervals. The upper limit uses a one-sided 95% sign bound on the median of 12 fitted changes, assuming independent runs. The preselected budget is one 4 KiB page over the measured window. The bound applies to each case separately. A short flat window cannot establish that memory stays bounded indefinitely. The allocation ledger independently checks logical lifetimes.

| Case | CPUs | Mode | Operations/s | CPU ns/op | Batch p50 ms | p95 ms | p99 ms | RSS KiB | Change KiB | Upper KiB | Budget |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| [replace-1](testdata/bench/results/linux-amd64-v79-steady-1.json) | 1 | ordinary | 92,592,871 | 10.96 | 10.489 | 15.386 | 24.384 | 6,356.0 | 10.20 | 45.88 | over |
| [replace-1](testdata/bench/results/linux-amd64-v79-steady-1.json) | 1 | stock | 94,916,783 | 10.74 | 10.366 | 13.164 | 14.870 | 6,472.0 | 6.98 | 133.04 | over |
| [replace-1](testdata/bench/results/linux-amd64-v79-steady-1.json) | 1 | ownership | 133,709,327 | 7.52 | 7.331 | 9.680 | 28.166 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v79-steady-1.json) | 1 | ordinary | 40,257,679 | 25.06 | 3.098 | 5.016 | 6.515 | 1,660.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v79-steady-1.json) | 1 | stock | 40,120,405 | 26.16 | 3.123 | 5.444 | 14.137 | 1,664.0 | 0.00 | 6.40 | over |
| [churn-256](testdata/bench/results/linux-amd64-v79-steady-1.json) | 1 | ownership | 64,358,962 | 15.46 | 1.979 | 3.373 | 4.487 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v79-steady-1.json) | 1 | ordinary | 34,802,956 | 29.34 | 3.758 | 5.424 | 6.840 | 1,940.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v79-steady-1.json) | 1 | stock | 33,938,228 | 29.57 | 3.794 | 5.734 | 18.091 | 1,936.0 | 0.00 | 3.20 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v79-steady-1.json) | 1 | ownership | 45,505,659 | 22.44 | 2.922 | 5.254 | 6.548 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v79-steady-1.json) | 1 | ordinary | 5,304,436 | 198.44 | 1.512 | 2.021 | 3.740 | 6,198.0 | 1500.00 | 1864.20 | over |
| [workers-8](testdata/bench/results/linux-amd64-v79-steady-1.json) | 1 | stock | 5,203,484 | 201.03 | 1.523 | 2.288 | 6.106 | 6,194.0 | 1383.38 | 1832.00 | over |
| [workers-8](testdata/bench/results/linux-amd64-v79-steady-1.json) | 1 | ownership | 9,322,624 | 107.62 | 0.854 | 1.072 | 1.990 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v79-steady-1.json) | 1 | ordinary | 5,110,517 | 205.38 | 1.529 | 2.165 | 2.404 | 6,429.0 | 1448.32 | 1906.76 | over |
| [workers-128](testdata/bench/results/linux-amd64-v79-steady-1.json) | 1 | stock | 5,064,560 | 206.21 | 1.528 | 2.494 | 3.207 | 6,397.0 | 1399.14 | 1513.32 | over |
| [workers-128](testdata/bench/results/linux-amd64-v79-steady-1.json) | 1 | ownership | 8,868,328 | 113.15 | 0.883 | 1.180 | 1.720 | 228.0 | 0.00 | 0.00 | pass |
| [replace-1](testdata/bench/results/linux-amd64-v79-steady-4.json) | 4 | ordinary | 93,388,918 | 11.93 | 10.550 | 13.167 | 15.442 | 7,054.0 | -65.08 | 146.32 | over |
| [replace-1](testdata/bench/results/linux-amd64-v79-steady-4.json) | 4 | stock | 90,674,855 | 12.66 | 10.736 | 16.493 | 23.841 | 7,045.0 | 193.90 | 374.80 | over |
| [replace-1](testdata/bench/results/linux-amd64-v79-steady-4.json) | 4 | ownership | 131,089,196 | 7.62 | 7.352 | 9.504 | 11.730 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v79-steady-4.json) | 4 | ordinary | 43,166,293 | 24.71 | 2.976 | 3.502 | 5.011 | 1,794.0 | 4.32 | 10.04 | over |
| [churn-256](testdata/bench/results/linux-amd64-v79-steady-4.json) | 4 | stock | 43,325,970 | 23.79 | 2.971 | 3.937 | 10.540 | 1,792.0 | 4.54 | 8.12 | over |
| [churn-256](testdata/bench/results/linux-amd64-v79-steady-4.json) | 4 | ownership | 66,364,058 | 15.11 | 1.948 | 2.648 | 6.149 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v79-steady-4.json) | 4 | ordinary | 34,491,523 | 30.25 | 3.735 | 4.503 | 6.679 | 2,068.0 | 2.86 | 6.88 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v79-steady-4.json) | 4 | stock | 34,928,287 | 30.09 | 3.705 | 5.307 | 7.289 | 2,074.0 | 3.20 | 6.32 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v79-steady-4.json) | 4 | ownership | 43,865,909 | 23.12 | 2.749 | 3.867 | 5.401 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v79-steady-4.json) | 4 | ordinary | 3,056,487 | 448.47 | 2.584 | 3.645 | 6.592 | 6,977.0 | 1893.12 | 2362.84 | over |
| [workers-8](testdata/bench/results/linux-amd64-v79-steady-4.json) | 4 | stock | 3,388,893 | 383.69 | 2.320 | 3.537 | 4.452 | 6,943.0 | 1816.06 | 2179.44 | over |
| [workers-8](testdata/bench/results/linux-amd64-v79-steady-4.json) | 4 | ownership | 9,138,841 | 110.28 | 0.865 | 1.159 | 1.665 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v79-steady-4.json) | 4 | ordinary | 4,468,736 | 312.58 | 1.761 | 3.805 | 4.658 | 7,292.0 | 1639.42 | 2059.32 | over |
| [workers-128](testdata/bench/results/linux-amd64-v79-steady-4.json) | 4 | stock | 4,034,471 | 404.53 | 1.950 | 4.018 | 5.861 | 7,326.0 | 1713.14 | 1893.60 | over |
| [workers-128](testdata/bench/results/linux-amd64-v79-steady-4.json) | 4 | ownership | 9,578,557 | 106.28 | 0.831 | 1.155 | 1.581 | 228.0 | 0.00 | 0.00 | pass |

All ten v79 ownership cases met the 4 KiB growth budget. The upper bound on growth was zero in each case. Median resident memory ranged from 40 to 228 KiB. Ordinary Go met the same budget in the one-CPU runs with 256 and 4,096 keys. Stock Go met it only with 4,096 keys on one CPU. A result over budget alone does not establish a leak.

Relative to ordinary Go, ownership throughput rose by 27.2% to 199.0% and CPU time per operation fell by 23.5% to 75.4%. Batch p99 times fell in eight cases. Replacement on one CPU took 28.166 ms at p99, compared with 24.384 ms for ordinary Go and 14.870 ms for its byte-identical stock counterpart. With 256 keys on four CPUs, p99 rose from 5.011 to 6.149 ms. Tail latency needs further investigation. The separate replacement runs below show how much it varies.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
```

### Whole process and build costs on v79

The [field return workload](testdata/bench/fieldreturn/main.go) calls two functions that borrow different array elements from a 16 KiB owner. Each of the million iterations updates both totals through the returned pointers.

The [nested borrow workload](testdata/bench/nestedborrow/main.go) makes a million calls. Each call borrows array elements in a loop, updates two counters through methods and selects a counter by branch. The [task matrix workload](testdata/bench/taskmatrix/main.go) computes 4,097 results from two rows of a heap allocation and one stack element. Workers receive the selected scalar values. Each result counts as one iteration.

The [staging workload](testdata/bench/recordstage/main.go) runs 262,144 parallel assignments with nested records, fresh literals and repeated destinations. The [sleep workload](testdata/bench/sleepresult/main.go) forwards two results through 64 recursive calls for each of 2,048 waits. The [text workload](testdata/bench/buildtext/main.go) builds 131,072 labels and checks that each snapshot survives a reset and overwrite. The [replacement workload](testdata/bench/replace/main.go) measures one million owner replacements on a single thread.

The [acquisition workload](testdata/bench/guardpair/main.go) counts calls that replace two owners. Each round includes a successful replacement and a failure at each of the two acquisitions.

The [deadline workload](testdata/bench/deadlines/main.go) counts 4,096 sleeps and channel transfers across 64 workers. Each worker requests one to seven microseconds. The receiver checks each worker's sequence independently of the order in which timers expire. The elapsed time includes kernel wakeups and scheduler delays.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. After each spawn the sampler moves to CPU 1 while the child stays on CPU 4. Earlier runs with both processes pinned to the same CPU could observe only the launch of a short workload. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [fieldreturn](testdata/bench/results/linux-amd64-v79-fieldreturn.json) | Ordinary | 6.01 (5.951–6.065) | 6.93 | 11.76 | 5.70 | 93.4 | 1,664.0 (24/24) | 166,440,058 | 9.02 |
| [fieldreturn](testdata/bench/results/linux-amd64-v79-fieldreturn.json) | Stock | 6.01 (5.975–6.052) | 6.85 | 9.53 | 5.73 | 94.4 | 1,664.0 (24/24) | 166,502,384 | 9.28 |
| [fieldreturn](testdata/bench/results/linux-amd64-v79-fieldreturn.json) | Ownership | 4.33 (4.289–4.369) | 4.79 | 7.08 | 4.15 | 95.3 | 28.0 (24/24) | 230,970,192 | 9.61 |
| [nestedborrow](testdata/bench/results/linux-amd64-v79-nestedborrow.json) | Ordinary | 7.13 (7.078–7.210) | 8.33 | 10.59 | 6.85 | 95.5 | 1,656.0 (24/24) | 140,180,035 | 10.44 |
| [nestedborrow](testdata/bench/results/linux-amd64-v79-nestedborrow.json) | Stock | 7.16 (7.085–7.237) | 8.25 | 9.44 | 6.86 | 92.8 | 1,656.0 (24/24) | 139,720,156 | 10.81 |
| [nestedborrow](testdata/bench/results/linux-amd64-v79-nestedborrow.json) | Ownership | 5.85 (5.795–5.904) | 7.44 | 15.92 | 5.63 | 96.6 | 20.0 (24/24) | 170,963,185 | 11.08 |
| [taskmatrix](testdata/bench/results/linux-amd64-v79-taskmatrix.json) | Ordinary | 6.85 (6.722–6.944) | 8.23 | 16.08 | 6.27 | 91.4 | 12,552.0 (24/24) | 597,995 | 10.22 |
| [taskmatrix](testdata/bench/results/linux-amd64-v79-taskmatrix.json) | Stock | 6.82 (6.685–6.900) | 8.76 | 10.57 | 6.25 | 91.9 | 12,552.0 (24/24) | 601,146 | 10.70 |
| [taskmatrix](testdata/bench/results/linux-amd64-v79-taskmatrix.json) | Ownership | 0.83 (0.817–0.843) | 1.03 | 1.36 | 0.64 | 77.8 | 264.0 (24/24) | 4,940,281 | 12.40 |
| [recordstage](testdata/bench/results/linux-amd64-v79-recordstage.json) | Ordinary | 12.92 (12.794–13.146) | 15.12 | 21.15 | 12.43 | 94.7 | 6,540.0 (24/24) | 20,289,157 | 9.71 |
| [recordstage](testdata/bench/results/linux-amd64-v79-recordstage.json) | Stock | 13.09 (12.927–13.262) | 16.29 | 36.63 | 12.61 | 93.0 | 6,424.0 (24/24) | 20,026,533 | 9.87 |
| [recordstage](testdata/bench/results/linux-amd64-v79-recordstage.json) | Ownership | 0.81 (0.800–0.826) | 1.11 | 1.46 | 0.62 | 76.6 | 20.0 (24/24) | 322,979,043 | 9.53 |
| [sleepresult](testdata/bench/results/linux-amd64-v79-sleepresult.json) | Ordinary | 2.58 (2.535–2.630) | 3.47 | 7.19 | 2.31 | 81.2 | 1,796.0 (24/24) | 794,743 | 9.84 |
| [sleepresult](testdata/bench/results/linux-amd64-v79-sleepresult.json) | Stock | 2.58 (2.520–2.615) | 3.23 | 4.89 | 2.30 | 89.4 | 1,796.0 (24/24) | 794,151 | 10.21 |
| [sleepresult](testdata/bench/results/linux-amd64-v79-sleepresult.json) | Ownership | 2.17 (2.145–2.188) | 2.43 | 3.01 | 1.97 | 91.1 | 404.0 (24/24) | 944,435 | 10.56 |
| [buildtext](testdata/bench/results/linux-amd64-v79-buildtext.json) | Ordinary | 10.54 (10.434–10.686) | 15.53 | 61.93 | 10.13 | 90.7 | 5,884.0 (24/24) | 12,439,407 | 12.77 |
| [buildtext](testdata/bench/results/linux-amd64-v79-buildtext.json) | Stock | 10.53 (10.447–10.609) | 12.11 | 18.65 | 10.10 | 95.7 | 5,884.0 (24/24) | 12,450,684 | 13.30 |
| [buildtext](testdata/bench/results/linux-amd64-v79-buildtext.json) | Ownership | 3.59 (3.552–3.625) | 4.51 | 8.56 | 3.39 | 93.6 | 248.0 (24/24) | 36,510,093 | 14.02 |
| [replace](testdata/bench/results/linux-amd64-v79-replace.json) | Ordinary | 11.94 (11.863–12.058) | 15.67 | 17.78 | 11.47 | 95.9 | 6,066.0 (24/24) | 83,768,756 | 8.24 |
| [replace](testdata/bench/results/linux-amd64-v79-replace.json) | Stock | 11.94 (11.848–12.077) | 14.11 | 16.94 | 11.46 | 94.3 | 6,110.0 (24/24) | 83,728,823 | 8.60 |
| [replace](testdata/bench/results/linux-amd64-v79-replace.json) | Ownership | 7.60 (7.484–7.690) | 8.53 | 11.35 | 7.38 | 94.1 | 24.0 (24/24) | 131,555,804 | 9.23 |
| [guardpair](testdata/bench/results/linux-amd64-v79-guardpair.json) | Ordinary | 11.63 (11.534–11.777) | 14.30 | 18.01 | 11.25 | 94.8 | 3,100.0 (24/24) | 4,226,698 | 10.73 |
| [guardpair](testdata/bench/results/linux-amd64-v79-guardpair.json) | Stock | 11.56 (11.417–11.667) | 13.96 | 54.22 | 11.20 | 90.6 | 3,112.0 (24/24) | 4,252,566 | 11.26 |
| [guardpair](testdata/bench/results/linux-amd64-v79-guardpair.json) | Ownership | 1.63 (1.605–1.646) | 1.97 | 3.67 | 1.42 | 87.8 | 24.0 (24/24) | 30,238,797 | 10.77 |
| [deadlines](testdata/bench/results/linux-amd64-v79-deadlines.json) | Ordinary | 10.13 (9.543–10.392) | 13.35 | 20.84 | 3.20 | 31.0 | 1,820.0 (24/24) | 404,462 | 10.31 |
| [deadlines](testdata/bench/results/linux-amd64-v79-deadlines.json) | Stock | 9.83 (9.551–10.320) | 13.61 | 15.34 | 3.20 | 31.8 | 1,820.0 (24/24) | 416,627 | 10.64 |
| [deadlines](testdata/bench/results/linux-amd64-v79-deadlines.json) | Ownership | 2.77 (2.751–2.795) | 3.23 | 5.47 | 2.44 | 80.6 | 464.0 (24/24) | 1,477,894 | 10.59 |
| [forwardpipe](testdata/bench/results/linux-amd64-v79-forwardpipe.json) | Ordinary | 11.45 (11.374–11.536) | 13.81 | 17.21 | 11.07 | 96.6 | 2,740.0 (24/24) | 2,862,346 | 11.36 |
| [forwardpipe](testdata/bench/results/linux-amd64-v79-forwardpipe.json) | Stock | 11.56 (11.451–11.655) | 13.22 | 15.58 | 11.21 | 96.7 | 2,742.0 (24/24) | 2,834,567 | 11.69 |
| [forwardpipe](testdata/bench/results/linux-amd64-v79-forwardpipe.json) | Ownership | 6.38 (6.335–6.454) | 7.83 | 19.13 | 6.18 | 93.3 | 116 (23/24) | 5,134,449 | 11.59 |
| [parallel4](testdata/bench/results/linux-amd64-v79-parallel4.json) | Ordinary | 40.18 (39.719–40.471) | 51.71 | 89.42 | 39.64 | 97.0 | 1,672.0 (24/24) | 1,593,012,272 | 10.14 |
| [parallel4](testdata/bench/results/linux-amd64-v79-parallel4.json) | Stock | 39.97 (39.677–40.350) | 48.44 | 87.27 | 39.44 | 96.5 | 1,668.0 (24/24) | 1,601,123,048 | 10.71 |
| [parallel4](testdata/bench/results/linux-amd64-v79-parallel4.json) | Ownership | 19.20 (19.084–19.331) | 24.44 | 39.29 | 18.93 | 97.3 | 128.0 (24/24) | 3,333,054,277 | 9.96 |

Across the eleven v79 workloads, median wall time fell by 16% to 94% and median CPU time by 14% to 95% relative to ordinary Go. For recordstage, median wall time fell from 12.92 to 0.81 ms. The p99 fell on nine workloads. It rose from 10.59 to 15.92 ms for nestedborrow and from 17.21 to 19.13 ms for forwardpipe. The median sampled peak RSS fell in all eleven cases. The sampler observed at least 23 of 24 launches in each mode. These whole-process measurements include startup on a single CPU.

The checked compiler took longer on nine main packages. The largest relative increase was for taskmatrix, from 10.22 to 12.40 ms. All eleven checked executables were smaller and linked faster. With ownership disabled, all eleven matched stock Go byte for byte. Compared with stock Go, the fork's ordinary compiler took 1.6% to 5.3% less time but used 1.6% to 4.3% more memory at the median sampled peak. That increase is an open issue. Warm builds of these main packages cannot establish the cost of a full application build.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| fieldreturn | Ordinary | 9.02 | 8.63 | 20,456.0 | 64.03 | 62.67 | 44,368.0 | 1,891,931 |
| fieldreturn | Stock | 9.28 | 8.76 | 19,622.0 | 63.88 | 62.56 | 43,890.0 | 1,891,931 |
| fieldreturn | Ownership | 9.61 | 9.16 | 22,014.0 | 23.17 | 22.20 | 32,154.0 | 50,387 |
| nestedborrow | Ordinary | 10.44 | 9.99 | 20,418.0 | 63.66 | 62.49 | 43,608.0 | 1,892,137 |
| nestedborrow | Stock | 10.81 | 10.18 | 19,858.0 | 64.79 | 63.61 | 43,470.0 | 1,892,137 |
| nestedborrow | Ownership | 11.08 | 10.55 | 22,330.0 | 23.55 | 22.49 | 31,506.0 | 42,273 |
| taskmatrix | Ordinary | 10.22 | 9.73 | 21,236.0 | 65.36 | 63.82 | 45,664.0 | 1,910,117 |
| taskmatrix | Stock | 10.70 | 10.05 | 20,858.0 | 64.90 | 63.47 | 45,416.0 | 1,910,117 |
| taskmatrix | Ownership | 12.40 | 11.73 | 22,808.0 | 25.66 | 24.65 | 33,242.0 | 116,024 |
| recordstage | Ordinary | 9.71 | 9.26 | 20,500.0 | 63.60 | 62.26 | 44,046.0 | 1,891,919 |
| recordstage | Stock | 9.87 | 9.25 | 19,796.0 | 64.10 | 62.79 | 43,924.0 | 1,891,919 |
| recordstage | Ownership | 9.53 | 8.98 | 21,932.0 | 23.41 | 22.32 | 31,736.0 | 42,342 |
| sleepresult | Ordinary | 9.84 | 9.34 | 20,846.0 | 68.63 | 67.37 | 49,376.0 | 1,953,185 |
| sleepresult | Stock | 10.21 | 9.67 | 20,054.0 | 68.68 | 67.40 | 49,174.0 | 1,953,185 |
| sleepresult | Ownership | 10.56 | 10.08 | 22,646.0 | 25.61 | 24.62 | 33,388.0 | 116,783 |
| buildtext | Ordinary | 12.77 | 12.11 | 21,520.0 | 69.56 | 68.01 | 48,016.0 | 1,912,107 |
| buildtext | Stock | 13.30 | 12.51 | 21,178.0 | 70.84 | 69.35 | 48,036.0 | 1,912,107 |
| buildtext | Ownership | 14.02 | 13.36 | 22,914.0 | 26.85 | 25.70 | 33,604.0 | 124,007 |
| replace | Ordinary | 8.24 | 7.73 | 19,776.0 | 67.15 | 65.70 | 43,902.0 | 1,891,570 |
| replace | Stock | 8.60 | 7.97 | 18,986.0 | 67.88 | 66.35 | 43,226.0 | 1,891,570 |
| replace | Ownership | 9.23 | 8.61 | 21,872.0 | 24.81 | 23.77 | 32,292.0 | 50,042 |
| guardpair | Ordinary | 10.73 | 10.18 | 20,722.0 | 64.43 | 63.02 | 43,694.0 | 1,892,486 |
| guardpair | Stock | 11.26 | 10.54 | 20,092.0 | 67.52 | 65.95 | 43,482.0 | 1,892,486 |
| guardpair | Ownership | 10.77 | 10.18 | 22,428.0 | 24.13 | 23.07 | 32,304.0 | 50,745 |
| deadlines | Ordinary | 10.31 | 9.81 | 20,978.0 | 67.57 | 66.17 | 49,266.0 | 1,953,093 |
| deadlines | Stock | 10.64 | 10.04 | 20,278.0 | 67.97 | 66.63 | 48,368.0 | 1,953,093 |
| deadlines | Ownership | 10.59 | 10.05 | 22,488.0 | 25.24 | 24.15 | 33,320.0 | 116,047 |
| forwardpipe | Ordinary | 11.36 | 10.81 | 20,682.0 | 65.11 | 63.76 | 43,554.0 | 1,896,994 |
| forwardpipe | Stock | 11.69 | 11.02 | 20,114.0 | 65.37 | 64.03 | 43,688.0 | 1,896,994 |
| forwardpipe | Ownership | 11.59 | 10.94 | 22,570.0 | 26.28 | 25.28 | 33,464.0 | 116,067 |
| parallel4 | Ordinary | 10.14 | 9.54 | 20,260.0 | 64.98 | 63.57 | 44,188.0 | 1,891,939 |
| parallel4 | Stock | 10.71 | 9.97 | 19,628.0 | 65.59 | 64.07 | 43,418.0 | 1,891,939 |
| parallel4 | Ownership | 9.96 | 9.32 | 22,006.0 | 26.58 | 25.47 | 33,178.0 | 115,389 |

The sampler records the anonymous component at the first observed maximum RSS of each compiler and linker run. The other component is that sample's RSS minus its anonymous pages. Anonymous memory includes stacks and allocator pages. Neither component directly measures the Go heap. The two medians can add up to a different number than the median RSS. Counts show how many of the 24 samples contained both counters.

| Workload | Mode | Compiler anonymous KiB | Compiler other KiB | Runs | Linker anonymous KiB | Linker other KiB | Runs |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| fieldreturn | Ordinary | 3,136.0 | 17,308.0 | 24 | 21,332.0 | 23,088.0 | 24 |
| fieldreturn | Stock | 3,120.0 | 16,484.0 | 24 | 21,304.0 | 22,894.0 | 24 |
| fieldreturn | Ownership | 3,236.0 | 18,780.0 | 24 | 15,332.0 | 16,846.0 | 24 |
| nestedborrow | Ordinary | 3,214.0 | 17,180.0 | 24 | 20,488.0 | 23,098.0 | 24 |
| nestedborrow | Stock | 3,222.0 | 16,612.0 | 24 | 20,574.0 | 22,900.0 | 24 |
| nestedborrow | Ownership | 3,422.0 | 18,906.0 | 24 | 15,154.0 | 16,332.0 | 24 |
| taskmatrix | Ordinary | 3,568.0 | 17,666.0 | 24 | 21,432.0 | 24,202.0 | 24 |
| taskmatrix | Stock | 3,546.0 | 17,256.0 | 24 | 21,454.0 | 23,998.0 | 24 |
| taskmatrix | Ownership | 3,898.0 | 18,908.0 | 24 | 15,670.0 | 17,580.0 | 24 |
| recordstage | Ordinary | 3,198.0 | 17,308.0 | 24 | 21,020.0 | 23,078.0 | 24 |
| recordstage | Stock | 3,164.0 | 16,608.0 | 24 | 21,012.0 | 22,900.0 | 24 |
| recordstage | Ownership | 3,212.0 | 18,716.0 | 24 | 15,218.0 | 16,522.0 | 24 |
| sleepresult | Ordinary | 3,438.0 | 17,408.0 | 24 | 22,356.0 | 27,028.0 | 24 |
| sleepresult | Stock | 3,408.0 | 16,648.0 | 24 | 22,330.0 | 26,806.0 | 24 |
| sleepresult | Ownership | 3,372.0 | 19,294.0 | 24 | 15,856.0 | 17,534.0 | 24 |
| buildtext | Ordinary | 4,176.0 | 17,344.0 | 24 | 22,008.0 | 26,086.0 | 24 |
| buildtext | Stock | 4,184.0 | 17,026.0 | 24 | 22,140.0 | 25,854.0 | 24 |
| buildtext | Ownership | 4,476.0 | 18,436.0 | 24 | 15,998.0 | 17,606.0 | 24 |
| replace | Ordinary | 2,400.0 | 17,376.0 | 24 | 20,834.0 | 23,080.0 | 24 |
| replace | Stock | 2,370.0 | 16,616.0 | 24 | 20,314.0 | 22,890.0 | 24 |
| replace | Ownership | 3,024.0 | 18,848.0 | 24 | 15,342.0 | 16,954.0 | 24 |
| guardpair | Ordinary | 3,346.0 | 17,372.0 | 24 | 20,624.0 | 23,086.0 | 24 |
| guardpair | Stock | 3,356.0 | 16,740.0 | 24 | 20,570.0 | 22,902.0 | 24 |
| guardpair | Ownership | 3,422.0 | 19,092.0 | 24 | 15,264.0 | 16,992.0 | 24 |
| deadlines | Ordinary | 3,484.0 | 17,468.0 | 24 | 22,266.0 | 26,980.0 | 24 |
| deadlines | Stock | 3,498.0 | 16,776.0 | 24 | 21,618.0 | 26,798.0 | 24 |
| deadlines | Ownership | 3,410.0 | 19,040.0 | 24 | 15,720.0 | 17,536.0 | 24 |
| forwardpipe | Ordinary | 3,420.0 | 17,240.0 | 24 | 20,430.0 | 23,110.0 | 24 |
| forwardpipe | Stock | 3,414.0 | 16,676.0 | 24 | 20,766.0 | 22,914.0 | 24 |
| forwardpipe | Ownership | 3,586.0 | 19,000.0 | 24 | 15,952.0 | 17,546.0 | 24 |
| parallel4 | Ordinary | 3,144.0 | 17,116.0 | 24 | 21,122.0 | 23,088.0 | 24 |
| parallel4 | Stock | 3,144.0 | 16,486.0 | 24 | 20,452.0 | 22,876.0 | 24 |
| parallel4 | Ownership | 3,124.0 | 18,912.0 | 24 | 15,608.0 | 17,540.0 | 24 |

```sh
for w in fieldreturn nestedborrow taskmatrix recordstage sleepresult buildtext replace guardpair deadlines forwardpipe parallel4
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204 --sampler-cpu 1
done
```

### Resident memory during repeated work on v88

The [sustained benchmark](testdata/bench/steady.py) measures [replacement](testdata/bench/steady/replace.go) in batches of one million operations, [map churn](testdata/bench/steady/churn.go) in batches of 131,072 operations at two working set sizes and [task groups](testdata/bench/steady/workers.go) in batches of 8,192 jobs at two group widths. Each case uses 12 fresh processes per mode and measurement, four warm-up batches and 24 measured batches. Both ordinary builds must match the stock binaries byte for byte. One and four CPUs refer to the process affinity mask and GOMAXPROCS.

Throughput uses the median time for 24 batches. Latency percentiles pool 288 checkpoint intervals and include pipe and scheduling overhead. CPU time covers the entire child process, including startup and warm-up operations. A separate run blocks the child at each checkpoint while the parent reads Linux `smaps_rollup`. RSS is the median of per-process medians. It includes stacks and retained pages. It can miss peaks within a batch.

For each process, fit a line to the 24 resident sizes and report the fitted change over all 23 intervals. The upper limit uses a one-sided 95% sign bound on the median of 12 fitted changes, assuming independent runs. The preselected budget is one 4 KiB page over the measured window. The bound applies to each case separately. A short flat window cannot establish that memory stays bounded indefinitely. The allocation ledger independently checks logical lifetimes.

| Case | CPUs | Mode | Operations/s | CPU ns/op | Batch p50 ms | p95 ms | p99 ms | RSS KiB | Change KiB | Upper KiB | Budget |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| [replace-1](testdata/bench/results/linux-amd64-v88-steady-1.json) | 1 | ordinary | 95,486,488 | 10.58 | 10.227 | 12.482 | 25.785 | 6,376.0 | 5.50 | 14.72 | over |
| [replace-1](testdata/bench/results/linux-amd64-v88-steady-1.json) | 1 | stock | 94,461,699 | 10.70 | 10.441 | 14.658 | 38.949 | 6,332.0 | 3.08 | 24.80 | over |
| [replace-1](testdata/bench/results/linux-amd64-v88-steady-1.json) | 1 | ownership | 136,028,690 | 7.38 | 7.261 | 9.471 | 18.541 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v88-steady-1.json) | 1 | ordinary | 41,894,724 | 24.45 | 3.070 | 4.857 | 6.186 | 1,656.0 | 0.00 | 6.40 | over |
| [churn-256](testdata/bench/results/linux-amd64-v88-steady-1.json) | 1 | stock | 42,264,787 | 24.40 | 3.004 | 3.807 | 5.849 | 1,658.0 | 0.00 | 8.64 | over |
| [churn-256](testdata/bench/results/linux-amd64-v88-steady-1.json) | 1 | ownership | 65,064,544 | 15.44 | 1.971 | 2.958 | 3.969 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v88-steady-1.json) | 1 | ordinary | 34,508,347 | 29.49 | 3.652 | 5.460 | 7.861 | 1,936.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v88-steady-1.json) | 1 | stock | 35,879,948 | 28.55 | 3.591 | 4.261 | 5.842 | 1,940.0 | 0.00 | 4.32 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v88-steady-1.json) | 1 | ownership | 48,646,276 | 20.99 | 2.640 | 3.539 | 6.269 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v88-steady-1.json) | 1 | ordinary | 5,070,044 | 207.08 | 1.588 | 2.241 | 5.455 | 6,196.0 | 1639.46 | 1889.80 | over |
| [workers-8](testdata/bench/results/linux-amd64-v88-steady-1.json) | 1 | stock | 5,002,569 | 209.01 | 1.571 | 2.087 | 2.953 | 6,195.0 | 1423.98 | 1559.52 | over |
| [workers-8](testdata/bench/results/linux-amd64-v88-steady-1.json) | 1 | ownership | 9,070,682 | 110.96 | 0.864 | 1.109 | 1.335 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v88-steady-1.json) | 1 | ordinary | 5,032,452 | 211.43 | 1.535 | 2.503 | 4.519 | 6,414.0 | 1431.40 | 1887.52 | over |
| [workers-128](testdata/bench/results/linux-amd64-v88-steady-1.json) | 1 | stock | 5,125,184 | 204.16 | 1.524 | 2.356 | 3.418 | 6,387.0 | 1457.22 | 1622.56 | over |
| [workers-128](testdata/bench/results/linux-amd64-v88-steady-1.json) | 1 | ownership | 8,842,731 | 114.11 | 0.874 | 1.710 | 2.889 | 228.0 | 0.00 | 0.00 | pass |
| [replace-1](testdata/bench/results/linux-amd64-v88-steady-4.json) | 4 | ordinary | 92,264,636 | 12.75 | 10.757 | 15.558 | 35.581 | 7,037.0 | 73.38 | 276.80 | over |
| [replace-1](testdata/bench/results/linux-amd64-v88-steady-4.json) | 4 | stock | 91,139,237 | 12.35 | 10.528 | 17.275 | 35.427 | 6,990.0 | 69.48 | 221.20 | over |
| [replace-1](testdata/bench/results/linux-amd64-v88-steady-4.json) | 4 | ownership | 130,047,157 | 7.75 | 7.314 | 10.219 | 12.757 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v88-steady-4.json) | 4 | ordinary | 38,423,090 | 27.16 | 3.329 | 4.932 | 18.159 | 1,790.0 | 4.76 | 10.48 | over |
| [churn-256](testdata/bench/results/linux-amd64-v88-steady-4.json) | 4 | stock | 38,669,815 | 26.93 | 3.272 | 4.291 | 6.492 | 1,790.0 | 4.06 | 8.64 | over |
| [churn-256](testdata/bench/results/linux-amd64-v88-steady-4.json) | 4 | ownership | 61,548,111 | 16.38 | 2.058 | 3.289 | 6.153 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v88-steady-4.json) | 4 | ordinary | 30,664,942 | 34.58 | 4.149 | 6.446 | 10.539 | 2,078.0 | 2.86 | 7.28 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v88-steady-4.json) | 4 | stock | 29,506,478 | 35.24 | 4.190 | 5.882 | 7.492 | 2,076.0 | 6.90 | 10.84 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v88-steady-4.json) | 4 | ownership | 33,072,182 | 31.01 | 3.751 | 5.524 | 7.305 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v88-steady-4.json) | 4 | ordinary | 2,831,036 | 454.34 | 2.846 | 4.997 | 11.325 | 6,929.0 | 1811.06 | 1926.36 | over |
| [workers-8](testdata/bench/results/linux-amd64-v88-steady-4.json) | 4 | stock | 2,808,475 | 475.46 | 2.872 | 4.471 | 7.121 | 6,965.0 | 1764.56 | 1978.92 | over |
| [workers-8](testdata/bench/results/linux-amd64-v88-steady-4.json) | 4 | ownership | 8,343,589 | 120.62 | 0.938 | 1.280 | 1.664 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v88-steady-4.json) | 4 | ordinary | 3,760,891 | 394.72 | 2.139 | 4.509 | 8.727 | 7,328.0 | 1678.56 | 1767.84 | over |
| [workers-128](testdata/bench/results/linux-amd64-v88-steady-4.json) | 4 | stock | 3,905,724 | 399.44 | 1.987 | 4.435 | 7.737 | 7,300.0 | 1525.94 | 1759.96 | over |
| [workers-128](testdata/bench/results/linux-amd64-v88-steady-4.json) | 4 | ownership | 8,590,232 | 118.41 | 0.908 | 1.297 | 2.094 | 228.0 | 0.00 | 0.00 | pass |

All ten v88 ownership cases met the 4 KiB growth budget. The upper bound on growth was zero in each case. Median resident memory ranged from 40 to 228 KiB. Only one ordinary run, with 4,096 keys on one CPU, met the same budget. None of the stock runs did. The ordinary and stock executables were byte-identical. A result over budget does not establish a leak.

Relative to ordinary Go, ownership throughput rose by 7.9% to 194.7% and CPU time per operation fell by 10.3% to 73.5%. Batch p99 times fell in all ten cases. The workers in these cases repeatedly join. The separate branchworkers program below measures a burst of parents launching children. It had higher latency and CPU costs.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
```

### Whole process and build costs on v88

The [deferred read workload](testdata/bench/retain/main.go) replaces a pointer one million times. Two deferred calls check the values saved before and halfway through the loop. The [conditional launch workload](testdata/bench/branchworkers/main.go) starts 192 parents. Each starts a child and half start a second child. Each of the 288 children allocates a distinct payload, waits at a barrier and transfers the pointer to main. Throughput counts completed transfers.

The [recovery map workload](testdata/bench/recoverymap/main.go) registers a handler, adds 4,096 entries, then raises one panic. The handler recovers, checks every entry and clears the map. The reported rate counts entries checked.

The [byte reader](testdata/bench/lendbytes/main.go) sums all 4,096 bytes of an owned string once per operation. The string is built once for 32,768 calls. The allocation ledger checks that the calls need no extra heap storage.

The [worker histogram](testdata/bench/framehist/main.go) allocates a fresh 256-entry table per batch. An operation comprises 16 input exchanges, counting equal pairs and one result exchange. The [ledger](ledger_linux_amd64_test.go) checks that the worker releases each table before acquiring the next.

The [normalization workload](testdata/bench/maptrim/main.go) repairs malformed UTF-8, trims with a stateful predicate and maps the remaining runes. One operation covers all three calls and checks their results. The ledger records three allocations per iteration, at most two live at once.

The [field return workload](testdata/bench/fieldreturn/main.go) calls two functions that borrow different array elements from a 16 KiB owner. Each of the million iterations updates both totals through the returned pointers.

The [nested borrow workload](testdata/bench/nestedborrow/main.go) makes a million calls. Each call borrows array elements in a loop, updates two counters through methods and selects a counter by branch. The [task matrix workload](testdata/bench/taskmatrix/main.go) computes 4,097 results from two rows of a heap allocation and one stack element. Workers receive the selected scalar values. Each result counts as one iteration.

The [staging workload](testdata/bench/recordstage/main.go) runs 262,144 parallel assignments with nested records, fresh literals and repeated destinations. The [sleep workload](testdata/bench/sleepresult/main.go) forwards two results through 64 recursive calls for each of 2,048 waits. The [text workload](testdata/bench/buildtext/main.go) builds 131,072 labels and checks that each snapshot survives a reset and overwrite. The [replacement workload](testdata/bench/replace/main.go) measures one million owner replacements on a single thread.

The [acquisition workload](testdata/bench/guardpair/main.go) counts calls that replace two owners. Each round includes a successful replacement and a failure at each of the two acquisitions.

The [deadline workload](testdata/bench/deadlines/main.go) counts 4,096 sleeps and channel transfers across 64 workers. Each worker requests one to seven microseconds. The receiver checks each worker's sequence independently of the order in which timers expire. The elapsed time includes kernel wakeups and scheduler delays.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. After each spawn the sampler moves to CPU 1 while the child stays on CPU 4. Earlier runs with both processes pinned to the same CPU could observe only the launch of a short workload. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [retain](testdata/bench/results/linux-amd64-v88-retain.json) | Ordinary | 11.64 (11.526–11.758) | 14.16 | 41.89 | 11.18 | 93.3 | 6,090.0 (24/24) | 85,883,733 | 10.98 |
| [retain](testdata/bench/results/linux-amd64-v88-retain.json) | Stock | 11.73 (11.620–11.848) | 14.87 | 37.67 | 11.28 | 92.2 | 6,088.0 (24/24) | 85,243,832 | 11.11 |
| [retain](testdata/bench/results/linux-amd64-v88-retain.json) | Ownership | 8.10 (8.039–8.179) | 10.48 | 24.56 | 7.89 | 93.1 | 24.0 (24/24) | 123,406,018 | 10.62 |
| [branchworkers](testdata/bench/results/linux-amd64-v88-branchworkers.json) | Ordinary | 1.72 (1.678–1.751) | 2.25 | 2.72 | 1.42 | 82.9 | 2,480.0 (24/24) | 167,714 | 12.25 |
| [branchworkers](testdata/bench/results/linux-amd64-v88-branchworkers.json) | Stock | 1.69 (1.662–1.722) | 2.19 | 3.58 | 1.40 | 80.5 | 2,480.0 (24/24) | 170,425 | 12.41 |
| [branchworkers](testdata/bench/results/linux-amd64-v88-branchworkers.json) | Ownership | 2.96 (2.921–3.032) | 3.89 | 5.71 | 2.74 | 93.1 | 2,184.0 (24/24) | 97,369 | 12.72 |
| [recoverymap](testdata/bench/results/linux-amd64-v88-recoverymap.json) | Ordinary | 1.48 (1.457–1.511) | 2.00 | 3.57 | 1.19 | 81.5 | 1,968.0 (24/24) | 2,767,173 | 10.44 |
| [recoverymap](testdata/bench/results/linux-amd64-v88-recoverymap.json) | Stock | 1.49 (1.467–1.510) | 2.08 | 3.39 | 1.21 | 77.3 | 1,986.0 (24/24) | 2,747,846 | 10.53 |
| [recoverymap](testdata/bench/results/linux-amd64-v88-recoverymap.json) | Ownership | 0.59 (0.585–0.603) | 0.84 | 1.50 | 0.40 | 68.4 | 208.0 (24/24) | 6,909,821 | 9.69 |
| [maptrim](testdata/bench/results/linux-amd64-v88-maptrim.json) | Ordinary | 8.71 (8.611–8.814) | 10.54 | 13.21 | 8.33 | 95.5 | 3,286.0 (24/24) | 7,523,610 | 10.18 |
| [maptrim](testdata/bench/results/linux-amd64-v88-maptrim.json) | Stock | 8.77 (8.670–8.874) | 11.00 | 16.75 | 8.40 | 93.2 | 3,290.0 (24/24) | 7,475,462 | 10.26 |
| [maptrim](testdata/bench/results/linux-amd64-v88-maptrim.json) | Ownership | 6.39 (6.352–6.476) | 7.76 | 10.08 | 6.17 | 95.7 | 44.0 (24/24) | 10,249,817 | 14.91 |
| [framehist](testdata/bench/results/linux-amd64-v88-framehist.json) | Ordinary | 15.29 (15.153–15.493) | 20.88 | 40.58 | 14.75 | 92.6 | 6,438.0 (24/24) | 535,758 | 10.96 |
| [framehist](testdata/bench/results/linux-amd64-v88-framehist.json) | Stock | 15.28 (15.077–15.427) | 20.10 | 50.29 | 14.80 | 92.1 | 6,358.0 (24/24) | 536,035 | 10.99 |
| [framehist](testdata/bench/results/linux-amd64-v88-framehist.json) | Ownership | 8.29 (8.196–8.382) | 10.76 | 29.30 | 8.06 | 90.7 | 104.0 (24/24) | 988,609 | 10.78 |
| [lendbytes](testdata/bench/results/linux-amd64-v88-lendbytes.json) | Ordinary | 50.35 (50.013–50.830) | 62.65 | 85.10 | 49.82 | 97.1 | 1,708.0 (24/24) | 650,849 | 10.11 |
| [lendbytes](testdata/bench/results/linux-amd64-v88-lendbytes.json) | Stock | 50.43 (50.076–50.929) | 59.04 | 101.22 | 49.93 | 97.3 | 1,708.0 (24/24) | 649,774 | 10.17 |
| [lendbytes](testdata/bench/results/linux-amd64-v88-lendbytes.json) | Ownership | 48.10 (47.705–48.504) | 56.76 | 82.59 | 47.70 | 98.2 | 48.0 (24/24) | 681,312 | 10.66 |
| [fieldreturn](testdata/bench/results/linux-amd64-v88-fieldreturn.json) | Ordinary | 6.08 (6.045–6.151) | 7.19 | 22.77 | 5.79 | 86.9 | 1,664.0 (24/24) | 164,530,729 | 9.52 |
| [fieldreturn](testdata/bench/results/linux-amd64-v88-fieldreturn.json) | Stock | 6.15 (6.086–6.217) | 8.05 | 12.20 | 5.85 | 90.8 | 1,664.0 (24/24) | 162,481,271 | 9.63 |
| [fieldreturn](testdata/bench/results/linux-amd64-v88-fieldreturn.json) | Ownership | 4.39 (4.344–4.438) | 5.08 | 8.32 | 4.18 | 95.0 | 28.0 (24/24) | 227,549,173 | 10.26 |
| [nestedborrow](testdata/bench/results/linux-amd64-v88-nestedborrow.json) | Ordinary | 7.23 (7.152–7.322) | 9.07 | 11.24 | 6.90 | 91.6 | 1,656.0 (24/24) | 138,229,945 | 11.02 |
| [nestedborrow](testdata/bench/results/linux-amd64-v88-nestedborrow.json) | Stock | 7.37 (7.292–7.446) | 8.09 | 9.16 | 7.04 | 95.5 | 1,656.0 (24/24) | 135,718,063 | 11.27 |
| [nestedborrow](testdata/bench/results/linux-amd64-v88-nestedborrow.json) | Ownership | 5.95 (5.911–6.009) | 6.72 | 9.29 | 5.73 | 96.4 | 20.0 (24/24) | 168,019,080 | 11.69 |
| [taskmatrix](testdata/bench/results/linux-amd64-v88-taskmatrix.json) | Ordinary | 6.79 (6.701–6.913) | 8.29 | 15.91 | 6.22 | 91.0 | 12,552.0 (24/24) | 603,398 | 10.64 |
| [taskmatrix](testdata/bench/results/linux-amd64-v88-taskmatrix.json) | Stock | 6.76 (6.665–6.829) | 8.50 | 10.70 | 6.22 | 91.8 | 12,554.0 (24/24) | 606,274 | 10.74 |
| [taskmatrix](testdata/bench/results/linux-amd64-v88-taskmatrix.json) | Ownership | 0.83 (0.817–0.835) | 1.10 | 1.44 | 0.64 | 77.3 | 264.0 (24/24) | 4,960,136 | 12.77 |
| [recordstage](testdata/bench/results/linux-amd64-v88-recordstage.json) | Ordinary | 13.28 (13.111–13.544) | 17.41 | 32.02 | 12.77 | 95.5 | 6,576.0 (24/24) | 19,736,506 | 10.37 |
| [recordstage](testdata/bench/results/linux-amd64-v88-recordstage.json) | Stock | 13.41 (13.319–13.551) | 17.20 | 21.03 | 12.88 | 94.0 | 6,512.0 (24/24) | 19,541,779 | 10.37 |
| [recordstage](testdata/bench/results/linux-amd64-v88-recordstage.json) | Ownership | 0.82 (0.813–0.829) | 1.14 | 2.88 | 0.63 | 72.9 | 20.0 (24/24) | 319,950,982 | 10.35 |
| [sleepresult](testdata/bench/results/linux-amd64-v88-sleepresult.json) | Ordinary | 2.63 (2.592–2.680) | 3.30 | 4.82 | 2.36 | 89.2 | 1,796 (23/24) | 777,472 | 10.34 |
| [sleepresult](testdata/bench/results/linux-amd64-v88-sleepresult.json) | Stock | 2.65 (2.611–2.716) | 3.60 | 4.73 | 2.38 | 89.1 | 1,796.0 (24/24) | 771,398 | 10.52 |
| [sleepresult](testdata/bench/results/linux-amd64-v88-sleepresult.json) | Ownership | 2.21 (2.170–2.238) | 2.67 | 3.41 | 2.01 | 91.1 | 404.0 (24/24) | 927,216 | 11.06 |
| [buildtext](testdata/bench/results/linux-amd64-v88-buildtext.json) | Ordinary | 10.76 (10.656–10.865) | 13.20 | 16.02 | 10.26 | 95.4 | 5,884.0 (24/24) | 12,178,519 | 13.62 |
| [buildtext](testdata/bench/results/linux-amd64-v88-buildtext.json) | Stock | 10.69 (10.538–10.874) | 13.70 | 16.62 | 10.16 | 93.2 | 5,884.0 (24/24) | 12,263,466 | 13.78 |
| [buildtext](testdata/bench/results/linux-amd64-v88-buildtext.json) | Ownership | 3.64 (3.585–3.699) | 5.45 | 7.83 | 3.41 | 93.4 | 248.0 (24/24) | 36,023,903 | 15.07 |
| [replace](testdata/bench/results/linux-amd64-v88-replace.json) | Ordinary | 11.88 (11.725–12.013) | 15.81 | 18.70 | 11.29 | 90.7 | 6,078.0 (24/24) | 84,192,086 | 8.64 |
| [replace](testdata/bench/results/linux-amd64-v88-replace.json) | Stock | 11.85 (11.718–11.991) | 15.43 | 24.10 | 11.34 | 93.4 | 6,176.0 (24/24) | 84,372,778 | 8.67 |
| [replace](testdata/bench/results/linux-amd64-v88-replace.json) | Ownership | 7.41 (7.352–7.518) | 10.46 | 19.46 | 7.18 | 93.4 | 24.0 (24/24) | 134,887,880 | 9.74 |
| [guardpair](testdata/bench/results/linux-amd64-v88-guardpair.json) | Ordinary | 11.74 (11.587–11.938) | 15.02 | 17.43 | 11.35 | 96.4 | 3,112.0 (24/24) | 4,186,088 | 11.51 |
| [guardpair](testdata/bench/results/linux-amd64-v88-guardpair.json) | Stock | 11.77 (11.649–11.989) | 15.27 | 18.37 | 11.37 | 96.3 | 3,102.0 (24/24) | 4,174,335 | 11.66 |
| [guardpair](testdata/bench/results/linux-amd64-v88-guardpair.json) | Ownership | 1.65 (1.635–1.674) | 2.26 | 3.64 | 1.44 | 87.3 | 24.0 (24/24) | 29,750,118 | 11.28 |
| [deadlines](testdata/bench/results/linux-amd64-v88-deadlines.json) | Ordinary | 10.17 (9.815–10.477) | 13.89 | 27.00 | 3.31 | 31.7 | 1,820.0 (24/24) | 402,888 | 11.27 |
| [deadlines](testdata/bench/results/linux-amd64-v88-deadlines.json) | Stock | 9.88 (9.649–10.421) | 13.14 | 14.04 | 3.32 | 33.3 | 1,820.0 (24/24) | 414,388 | 11.41 |
| [deadlines](testdata/bench/results/linux-amd64-v88-deadlines.json) | Ownership | 2.88 (2.839–2.904) | 3.79 | 4.46 | 2.52 | 87.8 | 464.0 (24/24) | 1,423,810 | 11.27 |
| [forwardpipe](testdata/bench/results/linux-amd64-v88-forwardpipe.json) | Ordinary | 11.76 (11.576–11.889) | 14.63 | 16.76 | 11.39 | 96.5 | 2,740.0 (24/24) | 2,786,268 | 11.96 |
| [forwardpipe](testdata/bench/results/linux-amd64-v88-forwardpipe.json) | Stock | 11.87 (11.724–12.073) | 14.29 | 20.96 | 11.49 | 95.0 | 2,740 (23/24) | 2,760,154 | 12.00 |
| [forwardpipe](testdata/bench/results/linux-amd64-v88-forwardpipe.json) | Ownership | 6.53 (6.459–6.608) | 8.06 | 12.92 | 6.31 | 95.0 | 116.0 (24/24) | 5,020,802 | 12.07 |
| [parallel4](testdata/bench/results/linux-amd64-v88-parallel4.json) | Ordinary | 39.98 (39.817–40.415) | 46.55 | 69.23 | 39.47 | 97.8 | 1,668.0 (24/24) | 1,600,646,321 | 10.44 |
| [parallel4](testdata/bench/results/linux-amd64-v88-parallel4.json) | Stock | 39.74 (39.562–40.027) | 46.23 | 59.39 | 39.27 | 97.5 | 1,668.0 (24/24) | 1,610,552,136 | 10.65 |
| [parallel4](testdata/bench/results/linux-amd64-v88-parallel4.json) | Ownership | 19.26 (19.106–19.375) | 25.03 | 27.44 | 18.98 | 98.7 | 128.0 (24/24) | 3,322,902,706 | 10.66 |

Across the 17 v88 workloads, the ownership build used less CPU time and finished sooner at the median in 16 cases. Its sampled median peak RSS was lower in all 17. Each mode had at least 23 observations in 24 launches. These measurements include process startup on one CPU.

The exception was branchworkers. Median elapsed time rose from 1.72 to 2.96 ms, median CPU time from 1.42 to 2.74 ms and p99 elapsed time from 2.72 to 5.71 ms. The p99 also rose for replace, from 18.70 to 19.46 ms, despite a lower median. The other 15 workloads had lower p99 times in ownership mode.

I traced [branchworkers](testdata/bench/branchworkers/main.go) separately from the timed samples. With 192 parents and 288 children I counted 481 calls to `mprotect`, 43 to `mmap` and 207 to `munmap` in the ownership build. Ordinary Go issued 22 calls to `mmap` and none to the other two. With 32, 64, 128, 256 and 512 parents the checked counts for `mprotect` were 81, 161, 321, 641 and 1,281. This is one per worker plus main. The [stack allocator](../../../../runtime/ownership_stackrun_linux_amd64.go) can reserve memory for multiple stacks in one call, but still opens each writable stack separately. These counts identify a cost that scales with launches. They do not isolate its share of elapsed time.

```sh
export GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1
d=$(mktemp -d)
for n in 32 64 128 192 256 512
do
    sed "s/^const parents = 192$/const parents = $n/" testdata/bench/branchworkers/main.go > "$d/main.go"
    for mode in "" "-ownership"
    do
        "$GOROOT/bin/go" build $mode -o "$d/app" "$d/main.go"
        taskset -c 4 strace -f -c -e trace=mmap,mprotect,munmap "$d/app"
    done
done
```

Compiling the main package in ownership mode took longer for 11 workloads. The largest relative increase was maptrim, from 10.18 to 14.91 ms. All 17 checked executables were smaller and linked faster. With ownership disabled, the fork produced byte-identical executables to stock Go. Its median compiler time ranged from unchanged to 2.2% lower, but its median sampled compiler peak RSS was 1.8% to 4.4% higher. This increase remains an open issue. The build measurements cover warm main packages.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| retain | Ordinary | 10.98 | 10.32 | 20,760.0 | 66.37 | 64.89 | 43,766.0 | 1,892,162 |
| retain | Stock | 11.11 | 10.34 | 20,026.0 | 66.30 | 64.70 | 43,262.0 | 1,892,162 |
| retain | Ownership | 10.62 | 9.90 | 22,190.0 | 24.50 | 23.41 | 32,338.0 | 50,338 |
| branchworkers | Ordinary | 12.25 | 11.60 | 20,894.0 | 65.37 | 63.90 | 43,498.0 | 1,897,110 |
| branchworkers | Stock | 12.41 | 11.73 | 20,270.0 | 65.15 | 63.70 | 43,274.0 | 1,897,110 |
| branchworkers | Ownership | 12.72 | 12.08 | 22,896.0 | 26.62 | 25.51 | 33,308.0 | 121,634 |
| recoverymap | Ordinary | 10.44 | 9.84 | 20,406.0 | 67.67 | 66.30 | 43,724.0 | 1,902,224 |
| recoverymap | Stock | 10.53 | 9.98 | 19,812.0 | 68.25 | 66.89 | 43,400.0 | 1,902,224 |
| recoverymap | Ownership | 9.69 | 9.12 | 21,922.0 | 24.83 | 23.65 | 32,300.0 | 63,148 |
| maptrim | Ordinary | 10.18 | 9.58 | 20,740.0 | 72.78 | 71.34 | 48,020.0 | 1,924,778 |
| maptrim | Stock | 10.26 | 9.55 | 20,104.0 | 72.54 | 70.91 | 47,694.0 | 1,924,778 |
| maptrim | Ownership | 14.91 | 14.12 | 23,256.0 | 25.92 | 24.76 | 33,082.0 | 70,537 |
| framehist | Ordinary | 10.96 | 10.32 | 20,604.0 | 68.34 | 67.07 | 44,116.0 | 1,892,404 |
| framehist | Stock | 10.99 | 10.30 | 19,854.0 | 68.94 | 67.38 | 43,434.0 | 1,892,404 |
| framehist | Ownership | 10.78 | 10.10 | 22,164.0 | 26.87 | 25.74 | 33,478.0 | 115,512 |
| lendbytes | Ordinary | 10.11 | 9.34 | 20,738.0 | 71.34 | 69.93 | 48,102.0 | 1,914,758 |
| lendbytes | Stock | 10.17 | 9.48 | 20,048.0 | 72.92 | 71.49 | 47,900.0 | 1,914,758 |
| lendbytes | Ownership | 10.66 | 9.92 | 22,136.0 | 25.56 | 24.47 | 32,812.0 | 67,713 |
| fieldreturn | Ordinary | 9.52 | 8.97 | 20,476.0 | 66.61 | 65.47 | 43,576.0 | 1,891,931 |
| fieldreturn | Stock | 9.63 | 9.02 | 19,616.0 | 67.12 | 65.64 | 43,566.0 | 1,891,931 |
| fieldreturn | Ownership | 10.26 | 9.63 | 22,060.0 | 23.94 | 22.86 | 32,080.0 | 50,387 |
| nestedborrow | Ordinary | 11.02 | 10.36 | 20,508.0 | 66.91 | 65.59 | 43,618.0 | 1,892,137 |
| nestedborrow | Stock | 11.27 | 10.49 | 19,878.0 | 67.88 | 66.76 | 43,400.0 | 1,892,137 |
| nestedborrow | Ownership | 11.69 | 10.89 | 22,410.0 | 24.76 | 23.53 | 31,562.0 | 42,273 |
| taskmatrix | Ordinary | 10.64 | 10.03 | 21,234.0 | 65.06 | 63.69 | 45,722.0 | 1,910,117 |
| taskmatrix | Stock | 10.74 | 10.03 | 20,814.0 | 65.27 | 63.65 | 45,640.0 | 1,910,117 |
| taskmatrix | Ownership | 12.77 | 12.03 | 22,808.0 | 26.15 | 25.10 | 33,288.0 | 116,016 |
| recordstage | Ordinary | 10.37 | 9.67 | 20,344.0 | 68.58 | 67.35 | 43,696.0 | 1,891,919 |
| recordstage | Stock | 10.37 | 9.71 | 19,810.0 | 68.39 | 66.91 | 43,340.0 | 1,891,919 |
| recordstage | Ownership | 10.35 | 9.62 | 21,828.0 | 24.66 | 23.58 | 31,744.0 | 42,342 |
| sleepresult | Ordinary | 10.34 | 9.77 | 20,826.0 | 71.85 | 69.94 | 49,308.0 | 1,953,185 |
| sleepresult | Stock | 10.52 | 9.88 | 20,038.0 | 71.60 | 69.97 | 49,092.0 | 1,953,185 |
| sleepresult | Ownership | 11.06 | 10.43 | 22,428.0 | 26.41 | 25.39 | 33,382.0 | 116,783 |
| buildtext | Ordinary | 13.62 | 12.86 | 21,600.0 | 74.84 | 73.47 | 47,978.0 | 1,912,107 |
| buildtext | Stock | 13.78 | 12.96 | 21,208.0 | 75.66 | 74.01 | 47,756.0 | 1,912,107 |
| buildtext | Ownership | 15.07 | 14.10 | 23,542.0 | 28.74 | 27.40 | 33,634.0 | 124,015 |
| replace | Ordinary | 8.64 | 7.95 | 19,816.0 | 69.65 | 68.17 | 43,852.0 | 1,891,570 |
| replace | Stock | 8.67 | 7.97 | 18,980.0 | 68.79 | 67.36 | 43,496.0 | 1,891,570 |
| replace | Ownership | 9.74 | 8.89 | 21,896.0 | 25.87 | 24.63 | 32,314.0 | 50,042 |
| guardpair | Ordinary | 11.51 | 10.72 | 20,758.0 | 68.45 | 66.87 | 43,596.0 | 1,892,486 |
| guardpair | Stock | 11.66 | 10.88 | 20,096.0 | 70.15 | 68.70 | 43,428.0 | 1,892,486 |
| guardpair | Ownership | 11.28 | 10.51 | 22,292.0 | 25.31 | 24.13 | 32,408.0 | 50,745 |
| deadlines | Ordinary | 11.27 | 10.52 | 20,958.0 | 74.96 | 73.44 | 49,474.0 | 1,953,093 |
| deadlines | Stock | 11.41 | 10.57 | 20,268.0 | 75.62 | 74.14 | 48,566.0 | 1,953,093 |
| deadlines | Ownership | 11.27 | 10.55 | 22,456.0 | 27.70 | 26.49 | 33,496.0 | 116,055 |
| forwardpipe | Ordinary | 11.96 | 11.24 | 20,690.0 | 66.96 | 65.49 | 43,846.0 | 1,896,994 |
| forwardpipe | Stock | 12.00 | 11.22 | 20,084.0 | 67.65 | 65.91 | 43,276.0 | 1,896,994 |
| forwardpipe | Ownership | 12.07 | 11.28 | 22,452.0 | 27.05 | 25.87 | 33,436.0 | 116,067 |
| parallel4 | Ordinary | 10.44 | 9.76 | 20,298.0 | 65.79 | 64.35 | 43,554.0 | 1,891,939 |
| parallel4 | Stock | 10.65 | 9.95 | 19,626.0 | 66.17 | 64.68 | 43,608.0 | 1,891,939 |
| parallel4 | Ownership | 10.66 | 9.90 | 22,116.0 | 26.54 | 25.48 | 33,412.0 | 115,397 |

The sampler records the anonymous component at the first observed maximum RSS of each compiler and linker run. The other component is that sample's RSS minus its anonymous pages. Anonymous memory includes stacks and allocator pages. Neither component directly measures the Go heap. The two medians can add up to a different number than the median RSS. Counts show how many of the 24 samples contained both counters.

| Workload | Mode | Compiler anonymous KiB | Compiler other KiB | Runs | Linker anonymous KiB | Linker other KiB | Runs |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| retain | Ordinary | 3,276.0 | 17,476.0 | 24 | 20,588.0 | 23,134.0 | 24 |
| retain | Stock | 3,286.0 | 16,740.0 | 24 | 20,430.0 | 22,868.0 | 24 |
| retain | Ownership | 3,242.0 | 18,948.0 | 24 | 15,330.0 | 16,926.0 | 24 |
| branchworkers | Ordinary | 3,612.0 | 17,280.0 | 24 | 20,340.0 | 23,158.0 | 24 |
| branchworkers | Stock | 3,588.0 | 16,672.0 | 24 | 20,346.0 | 22,944.0 | 24 |
| branchworkers | Ownership | 3,728.0 | 19,138.0 | 24 | 15,772.0 | 17,576.0 | 24 |
| recoverymap | Ordinary | 3,254.0 | 17,152.0 | 24 | 20,532.0 | 23,100.0 | 24 |
| recoverymap | Stock | 3,264.0 | 16,548.0 | 24 | 20,544.0 | 22,904.0 | 24 |
| recoverymap | Ownership | 3,200.0 | 18,722.0 | 24 | 15,414.0 | 16,876.0 | 24 |
| maptrim | Ordinary | 3,462.0 | 17,260.0 | 24 | 21,910.0 | 26,082.0 | 24 |
| maptrim | Stock | 3,456.0 | 16,652.0 | 24 | 21,802.0 | 25,864.0 | 24 |
| maptrim | Ownership | 4,234.0 | 19,022.0 | 24 | 15,844.0 | 17,288.0 | 24 |
| framehist | Ordinary | 3,252.0 | 17,348.0 | 24 | 21,046.0 | 23,108.0 | 24 |
| framehist | Stock | 3,216.0 | 16,612.0 | 24 | 20,606.0 | 22,892.0 | 24 |
| framehist | Ownership | 3,282.0 | 18,886.0 | 24 | 15,892.0 | 17,534.0 | 24 |
| lendbytes | Ordinary | 3,272.0 | 17,456.0 | 24 | 22,058.0 | 26,068.0 | 24 |
| lendbytes | Stock | 3,256.0 | 16,780.0 | 24 | 22,042.0 | 25,824.0 | 24 |
| lendbytes | Ownership | 3,236.0 | 18,900.0 | 24 | 15,810.0 | 16,966.0 | 24 |
| fieldreturn | Ordinary | 3,100.0 | 17,350.0 | 24 | 20,494.0 | 23,106.0 | 24 |
| fieldreturn | Stock | 3,122.0 | 16,488.0 | 24 | 20,652.0 | 22,900.0 | 24 |
| fieldreturn | Ownership | 3,236.0 | 18,820.0 | 24 | 15,306.0 | 16,860.0 | 24 |
| nestedborrow | Ordinary | 3,224.0 | 17,280.0 | 24 | 20,404.0 | 23,132.0 | 24 |
| nestedborrow | Stock | 3,264.0 | 16,612.0 | 24 | 20,520.0 | 22,872.0 | 24 |
| nestedborrow | Ownership | 3,412.0 | 19,012.0 | 24 | 15,156.0 | 16,390.0 | 24 |
| taskmatrix | Ordinary | 3,554.0 | 17,672.0 | 24 | 21,494.0 | 24,232.0 | 24 |
| taskmatrix | Stock | 3,558.0 | 17,256.0 | 24 | 21,568.0 | 24,014.0 | 24 |
| taskmatrix | Ownership | 3,856.0 | 18,948.0 | 24 | 15,674.0 | 17,638.0 | 24 |
| recordstage | Ordinary | 3,212.0 | 17,152.0 | 24 | 20,564.0 | 23,116.0 | 24 |
| recordstage | Stock | 3,180.0 | 16,612.0 | 24 | 20,448.0 | 22,866.0 | 24 |
| recordstage | Ownership | 3,200.0 | 18,624.0 | 24 | 15,176.0 | 16,544.0 | 24 |
| sleepresult | Ordinary | 3,414.0 | 17,384.0 | 24 | 22,152.0 | 27,022.0 | 24 |
| sleepresult | Stock | 3,394.0 | 16,648.0 | 24 | 22,304.0 | 26,834.0 | 24 |
| sleepresult | Ownership | 3,358.0 | 19,080.0 | 24 | 15,786.0 | 17,566.0 | 24 |
| buildtext | Ordinary | 4,174.0 | 17,440.0 | 24 | 21,890.0 | 26,072.0 | 24 |
| buildtext | Stock | 4,192.0 | 16,998.0 | 24 | 21,902.0 | 25,898.0 | 24 |
| buildtext | Ownership | 4,440.0 | 19,110.0 | 24 | 15,992.0 | 17,634.0 | 24 |
| replace | Ordinary | 2,404.0 | 17,412.0 | 24 | 20,652.0 | 23,126.0 | 24 |
| replace | Stock | 2,364.0 | 16,616.0 | 24 | 20,700.0 | 22,870.0 | 24 |
| replace | Ownership | 3,008.0 | 18,888.0 | 24 | 15,370.0 | 16,938.0 | 24 |
| guardpair | Ordinary | 3,346.0 | 17,408.0 | 24 | 20,474.0 | 23,128.0 | 24 |
| guardpair | Stock | 3,356.0 | 16,740.0 | 24 | 20,480.0 | 22,862.0 | 24 |
| guardpair | Ownership | 3,400.0 | 18,884.0 | 24 | 15,354.0 | 17,052.0 | 24 |
| deadlines | Ordinary | 3,504.0 | 17,444.0 | 24 | 22,364.0 | 27,068.0 | 24 |
| deadlines | Stock | 3,496.0 | 16,772.0 | 24 | 21,774.0 | 26,806.0 | 24 |
| deadlines | Ownership | 3,392.0 | 19,016.0 | 24 | 15,904.0 | 17,566.0 | 24 |
| forwardpipe | Ordinary | 3,410.0 | 17,280.0 | 24 | 20,654.0 | 23,144.0 | 24 |
| forwardpipe | Stock | 3,416.0 | 16,668.0 | 24 | 20,360.0 | 22,906.0 | 24 |
| forwardpipe | Ownership | 3,574.0 | 18,882.0 | 24 | 15,940.0 | 17,550.0 | 24 |
| parallel4 | Ordinary | 3,144.0 | 17,156.0 | 24 | 20,400.0 | 23,126.0 | 24 |
| parallel4 | Stock | 3,144.0 | 16,484.0 | 24 | 20,640.0 | 22,898.0 | 24 |
| parallel4 | Ownership | 3,160.0 | 18,884.0 | 24 | 15,852.0 | 17,548.0 | 24 |

```sh
for w in retain branchworkers recoverymap maptrim framehist lendbytes fieldreturn nestedborrow taskmatrix recordstage sleepresult buildtext replace guardpair deadlines forwardpipe parallel4
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204 --sampler-cpu 1
done
```

### Resident memory during repeated work on v96

The [sustained benchmark](testdata/bench/steady.py) measures [replacement](testdata/bench/steady/replace.go) in batches of one million operations, [map churn](testdata/bench/steady/churn.go) in batches of 131,072 operations at two working set sizes and [task groups](testdata/bench/steady/workers.go) in batches of 8,192 jobs at two group widths. Each case uses 12 fresh processes per mode and measurement, four warm-up batches and 24 measured batches. Both ordinary builds must match the stock binaries byte for byte. One and four CPUs refer to the process affinity mask and GOMAXPROCS.

Throughput uses the median time for 24 batches. Latency percentiles pool 288 checkpoint intervals and include pipe and scheduling overhead. CPU time covers the entire child process, including startup and warm-up operations. A separate run blocks the child at each checkpoint while the parent reads Linux `smaps_rollup`. RSS is the median of per-process medians. It includes stacks and retained pages. It can miss peaks within a batch.

For each process, fit a line to the 24 resident sizes and report the fitted change over all 23 intervals. The upper limit uses a one-sided 95% sign bound on the median of 12 fitted changes, assuming independent runs. The preselected budget is one 4 KiB page over the measured window. The bound applies to each case separately. A short flat window cannot establish that memory stays bounded indefinitely. The allocation ledger independently checks logical lifetimes.

| Case | CPUs | Mode | Operations/s | CPU ns/op | Batch p50 ms | p95 ms | p99 ms | RSS KiB | Change KiB | Upper KiB | Budget |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| [replace-1](testdata/bench/results/linux-amd64-v96-steady-1.json) | 1 | ordinary | 94,981,976 | 10.64 | 10.323 | 13.015 | 29.047 | 6,424.0 | 5.04 | 32.40 | over |
| [replace-1](testdata/bench/results/linux-amd64-v96-steady-1.json) | 1 | stock | 91,729,994 | 11.29 | 10.536 | 13.720 | 21.766 | 6,386.0 | 8.96 | 30.72 | over |
| [replace-1](testdata/bench/results/linux-amd64-v96-steady-1.json) | 1 | ownership | 133,986,068 | 7.45 | 7.282 | 9.562 | 12.907 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v96-steady-1.json) | 1 | ordinary | 41,030,019 | 24.82 | 3.089 | 4.758 | 5.947 | 1,656.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v96-steady-1.json) | 1 | stock | 41,495,517 | 24.84 | 3.141 | 4.716 | 5.801 | 1,662.0 | 0.00 | 9.52 | over |
| [churn-256](testdata/bench/results/linux-amd64-v96-steady-1.json) | 1 | ownership | 64,082,760 | 15.58 | 1.993 | 3.237 | 6.689 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v96-steady-1.json) | 1 | ordinary | 33,105,139 | 30.91 | 3.896 | 4.959 | 7.144 | 1,938.0 | 0.00 | 1.76 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v96-steady-1.json) | 1 | stock | 33,060,311 | 30.72 | 3.900 | 6.581 | 21.282 | 1,936.0 | 0.88 | 4.76 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v96-steady-1.json) | 1 | ownership | 35,001,854 | 28.53 | 3.617 | 4.832 | 6.818 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v96-steady-1.json) | 1 | ordinary | 4,983,067 | 210.89 | 1.586 | 3.233 | 9.151 | 6,195.0 | 1659.06 | 1900.84 | over |
| [workers-8](testdata/bench/results/linux-amd64-v96-steady-1.json) | 1 | stock | 4,889,349 | 215.84 | 1.626 | 2.389 | 3.545 | 6,243.0 | 1459.74 | 1510.56 | over |
| [workers-8](testdata/bench/results/linux-amd64-v96-steady-1.json) | 1 | ownership | 8,903,924 | 112.03 | 0.896 | 1.118 | 1.432 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v96-steady-1.json) | 1 | ordinary | 5,160,389 | 201.05 | 1.481 | 2.346 | 3.583 | 6,424.0 | 1453.10 | 1874.12 | over |
| [workers-128](testdata/bench/results/linux-amd64-v96-steady-1.json) | 1 | stock | 5,323,387 | 196.13 | 1.445 | 2.366 | 8.955 | 6,397.0 | 1534.84 | 1916.24 | over |
| [workers-128](testdata/bench/results/linux-amd64-v96-steady-1.json) | 1 | ownership | 9,138,151 | 108.66 | 0.840 | 1.335 | 4.863 | 228.0 | 0.00 | 0.00 | pass |
| [replace-1](testdata/bench/results/linux-amd64-v96-steady-4.json) | 4 | ordinary | 92,420,697 | 12.41 | 10.662 | 15.610 | 26.730 | 7,089.0 | -66.30 | 454.16 | over |
| [replace-1](testdata/bench/results/linux-amd64-v96-steady-4.json) | 4 | stock | 91,604,830 | 12.43 | 10.571 | 15.587 | 23.282 | 7,067.0 | 197.66 | 386.08 | over |
| [replace-1](testdata/bench/results/linux-amd64-v96-steady-4.json) | 4 | ownership | 134,116,266 | 7.53 | 7.274 | 9.434 | 12.978 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v96-steady-4.json) | 4 | ordinary | 41,594,707 | 25.37 | 3.041 | 4.424 | 6.917 | 1,802.0 | 4.96 | 9.52 | over |
| [churn-256](testdata/bench/results/linux-amd64-v96-steady-4.json) | 4 | stock | 42,091,563 | 25.11 | 3.068 | 3.685 | 6.343 | 1,792.0 | 4.54 | 10.36 | over |
| [churn-256](testdata/bench/results/linux-amd64-v96-steady-4.json) | 4 | ownership | 65,572,507 | 15.36 | 1.956 | 2.465 | 3.455 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v96-steady-4.json) | 4 | ordinary | 32,443,487 | 32.80 | 3.926 | 4.995 | 7.289 | 2,078.0 | 1.26 | 5.40 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v96-steady-4.json) | 4 | stock | 32,840,509 | 32.29 | 3.946 | 4.899 | 8.645 | 2,074.0 | 3.50 | 5.72 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v96-steady-4.json) | 4 | ownership | 37,676,308 | 27.10 | 3.324 | 5.068 | 8.206 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v96-steady-4.json) | 4 | ordinary | 3,252,554 | 425.03 | 2.694 | 3.886 | 6.202 | 6,959.0 | 1731.52 | 1891.44 | over |
| [workers-8](testdata/bench/results/linux-amd64-v96-steady-4.json) | 4 | stock | 3,272,904 | 421.59 | 2.544 | 3.767 | 6.451 | 6,932.0 | 1662.08 | 1924.68 | over |
| [workers-8](testdata/bench/results/linux-amd64-v96-steady-4.json) | 4 | ownership | 9,070,268 | 111.85 | 0.876 | 1.136 | 1.692 | 116.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v96-steady-4.json) | 4 | ordinary | 3,915,165 | 411.54 | 2.000 | 3.734 | 6.374 | 7,331.0 | 1821.38 | 2082.20 | over |
| [workers-128](testdata/bench/results/linux-amd64-v96-steady-4.json) | 4 | stock | 4,157,488 | 355.95 | 1.804 | 4.475 | 9.017 | 7,346.0 | 1745.00 | 2046.64 | over |
| [workers-128](testdata/bench/results/linux-amd64-v96-steady-4.json) | 4 | ownership | 8,783,035 | 117.20 | 0.868 | 1.198 | 2.588 | 228.0 | 0.00 | 0.00 | pass |

All ten v96 ownership cases met the 4 KiB growth budget. The upper bound was zero for each case over the measured window. Median resident memory ranged from 40 to 228 KiB. The ordinary build met the budget in the two one-CPU map cases. The stock build exceeded it in all ten cases. Exceeding the budget alone does not establish a leak.

Compared with ordinary Go, ownership throughput rose by 5.7% to 178.9% and CPU time per operation fell by 7.7% to 73.7%. Batch p99 time fell in seven cases. With one CPU it rose from 5.947 to 6.689 ms for churn-256 and from 3.583 to 4.863 ms for workers-128. With four CPUs it rose from 7.289 to 8.206 ms for churn-4096.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
```

### Whole process and build costs on v96

The [loop workload](testdata/bench/guardloop/main.go) runs 262,144 scans. Half recover from a failure on one of four calls. The rest finish normally, including the case where the length test skips the failing call.

The [retirement workload](testdata/bench/retire/main.go) replaces a child record and deletes a map entry. Each of the two old payloads may be read again during return. Every four operations cover all combinations of deferred reads.

The [deferred slice workload](testdata/bench/defergrowth/main.go) grows through three arrays and varies which earlier arrays have a deferred reader. The [view workload](testdata/bench/viewgrowth/main.go) instead keeps two windows on the first array and one on the second. It checks which readers observe a write after the final growth.

The [deferred read workload](testdata/bench/retain/main.go) replaces a pointer one million times. Two deferred calls check the values saved before and halfway through the loop. The [conditional launch workload](testdata/bench/branchworkers/main.go) starts 192 parents. Each starts a child and half start a second child. Each of the 288 children allocates a distinct payload, waits at a barrier and transfers the pointer to main. Throughput counts completed transfers.

The [recovery map workload](testdata/bench/recoverymap/main.go) registers a handler, adds 4,096 entries, then raises one panic. The handler recovers, checks every entry and clears the map. The reported rate counts entries checked.

The [byte reader](testdata/bench/lendbytes/main.go) sums all 4,096 bytes of an owned string once per operation. The string is built once for 32,768 calls. The allocation ledger checks that the calls need no extra heap storage.

The [worker histogram](testdata/bench/framehist/main.go) allocates a fresh 256-entry table per batch. An operation comprises 16 input exchanges, counting equal pairs and one result exchange. The [ledger](ledger_linux_amd64_test.go) checks that the worker releases each table before acquiring the next.

The [normalization workload](testdata/bench/maptrim/main.go) repairs malformed UTF-8, trims with a stateful predicate and maps the remaining runes. One operation covers all three calls and checks their results. The ledger records three allocations per iteration, at most two live at once.

The [field return workload](testdata/bench/fieldreturn/main.go) calls two functions that borrow different array elements from a 16 KiB owner. Each of the million iterations updates both totals through the returned pointers.

The [nested borrow workload](testdata/bench/nestedborrow/main.go) makes a million calls. Each call borrows array elements in a loop, updates two counters through methods and selects a counter by branch. The [task matrix workload](testdata/bench/taskmatrix/main.go) computes 4,097 results from two rows of a heap allocation and one stack element. Workers receive the selected scalar values. Each result counts as one iteration.

The [staging workload](testdata/bench/recordstage/main.go) runs 262,144 parallel assignments with nested records, fresh literals and repeated destinations. The [sleep workload](testdata/bench/sleepresult/main.go) forwards two results through 64 recursive calls for each of 2,048 waits. The [text workload](testdata/bench/buildtext/main.go) builds 131,072 labels and checks that each snapshot survives a reset and overwrite. The [replacement workload](testdata/bench/replace/main.go) measures one million owner replacements on a single thread.

The [acquisition workload](testdata/bench/guardpair/main.go) counts calls that replace two owners. Each round includes a successful replacement and a failure at each of the two acquisitions.

The [deadline workload](testdata/bench/deadlines/main.go) counts 4,096 sleeps and channel transfers across 64 workers. Each worker requests one to seven microseconds. The receiver checks each worker's sequence independently of the order in which timers expire. The elapsed time includes kernel wakeups and scheduler delays.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. After each spawn the sampler moves to CPU 1 while the child stays on CPU 4. Earlier runs with both processes pinned to the same CPU could observe only the launch of a short workload. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [guardloop](testdata/bench/results/linux-amd64-v96-guardloop.json) | Ordinary | 29.62 (29.173–29.973) | 38.97 | 82.82 | 29.07 | 94.8 | 1,660.0 (24/24) | 8,849,020 | 10.74 |
| [guardloop](testdata/bench/results/linux-amd64-v96-guardloop.json) | Stock | 29.61 (29.351–30.489) | 45.95 | 83.99 | 29.13 | 96.6 | 1,660.0 (24/24) | 8,852,011 | 11.28 |
| [guardloop](testdata/bench/results/linux-amd64-v96-guardloop.json) | Ownership | 2.63 (2.598–2.675) | 3.55 | 6.02 | 2.42 | 88.5 | 20.0 (24/24) | 99,852,132 | 10.88 |
| [retire](testdata/bench/results/linux-amd64-v96-retire.json) | Ordinary | 12.79 (12.685–12.919) | 16.55 | 24.10 | 12.29 | 94.1 | 5,376.0 (24/24) | 10,244,799 | 11.61 |
| [retire](testdata/bench/results/linux-amd64-v96-retire.json) | Stock | 12.78 (12.682–12.968) | 16.49 | 29.11 | 12.30 | 92.8 | 5,376.0 (24/24) | 10,257,778 | 11.94 |
| [retire](testdata/bench/results/linux-amd64-v96-retire.json) | Ownership | 3.63 (3.595–3.668) | 4.79 | 8.47 | 3.41 | 93.7 | 24.0 (24/24) | 36,099,630 | 11.04 |
| [defergrowth](testdata/bench/results/linux-amd64-v96-defergrowth.json) | Ordinary | 9.90 (9.798–10.034) | 13.50 | 16.92 | 9.44 | 92.6 | 6,518.0 (24/24) | 6,620,435 | 11.47 |
| [defergrowth](testdata/bench/results/linux-amd64-v96-defergrowth.json) | Stock | 9.96 (9.837–10.116) | 13.27 | 27.99 | 9.46 | 94.6 | 6,540.0 (24/24) | 6,582,139 | 12.25 |
| [defergrowth](testdata/bench/results/linux-amd64-v96-defergrowth.json) | Ownership | 5.67 (5.627–5.713) | 7.74 | 10.87 | 5.46 | 96.1 | 36.0 (24/24) | 11,552,081 | 11.47 |
| [viewgrowth](testdata/bench/results/linux-amd64-v96-viewgrowth.json) | Ordinary | 9.81 (9.663–9.972) | 14.17 | 26.62 | 9.29 | 92.1 | 6,522.0 (24/24) | 6,679,225 | 10.59 |
| [viewgrowth](testdata/bench/results/linux-amd64-v96-viewgrowth.json) | Stock | 9.84 (9.691–10.017) | 11.84 | 16.29 | 9.35 | 95.0 | 6,490.0 (24/24) | 6,663,300 | 10.76 |
| [viewgrowth](testdata/bench/results/linux-amd64-v96-viewgrowth.json) | Ownership | 5.48 (5.416–5.550) | 7.06 | 11.71 | 5.25 | 92.1 | 36.0 (24/24) | 11,967,789 | 11.37 |
| [retain](testdata/bench/results/linux-amd64-v96-retain.json) | Ordinary | 11.81 (11.734–11.926) | 14.22 | 17.61 | 11.33 | 93.7 | 6,096.0 (24/24) | 84,701,205 | 10.90 |
| [retain](testdata/bench/results/linux-amd64-v96-retain.json) | Stock | 11.71 (11.616–11.874) | 13.97 | 21.29 | 11.24 | 95.3 | 6,158.0 (24/24) | 85,384,045 | 11.15 |
| [retain](testdata/bench/results/linux-amd64-v96-retain.json) | Ownership | 8.13 (8.058–8.224) | 9.87 | 12.13 | 7.90 | 96.9 | 24.0 (24/24) | 123,007,184 | 10.63 |
| [branchworkers](testdata/bench/results/linux-amd64-v96-branchworkers.json) | Ordinary | 1.73 (1.701–1.753) | 2.33 | 4.32 | 1.43 | 72.8 | 2,480.0 (24/24) | 166,914 | 12.35 |
| [branchworkers](testdata/bench/results/linux-amd64-v96-branchworkers.json) | Stock | 1.74 (1.708–1.763) | 2.18 | 3.07 | 1.44 | 83.4 | 2,480.0 (24/24) | 165,917 | 12.59 |
| [branchworkers](testdata/bench/results/linux-amd64-v96-branchworkers.json) | Ownership | 3.01 (2.979–3.063) | 4.16 | 5.17 | 2.81 | 92.8 | 2,184.0 (24/24) | 95,574 | 12.84 |
| [recoverymap](testdata/bench/results/linux-amd64-v96-recoverymap.json) | Ordinary | 1.50 (1.480–1.518) | 2.06 | 2.92 | 1.22 | 81.2 | 1,988.0 (24/24) | 2,736,283 | 10.42 |
| [recoverymap](testdata/bench/results/linux-amd64-v96-recoverymap.json) | Stock | 1.51 (1.482–1.536) | 2.04 | 5.64 | 1.22 | 80.4 | 1,988.0 (24/24) | 2,718,053 | 10.75 |
| [recoverymap](testdata/bench/results/linux-amd64-v96-recoverymap.json) | Ownership | 0.60 (0.591–0.615) | 0.89 | 2.69 | 0.41 | 68.8 | 208.0 (24/24) | 6,831,232 | 9.84 |
| [maptrim](testdata/bench/results/linux-amd64-v96-maptrim.json) | Ordinary | 8.85 (8.744–8.993) | 11.10 | 16.92 | 8.45 | 95.4 | 3,288 (23/24) | 7,405,042 | 10.33 |
| [maptrim](testdata/bench/results/linux-amd64-v96-maptrim.json) | Stock | 8.86 (8.768–8.971) | 10.56 | 18.73 | 8.47 | 95.2 | 3,282.0 (24/24) | 7,397,104 | 10.61 |
| [maptrim](testdata/bench/results/linux-amd64-v96-maptrim.json) | Ownership | 6.47 (6.396–6.550) | 8.46 | 11.04 | 6.24 | 96.4 | 44.0 (24/24) | 10,131,251 | 15.18 |
| [framehist](testdata/bench/results/linux-amd64-v96-framehist.json) | Ordinary | 15.40 (15.183–15.622) | 19.00 | 30.88 | 14.85 | 94.8 | 6,386.0 (24/24) | 531,844 | 10.92 |
| [framehist](testdata/bench/results/linux-amd64-v96-framehist.json) | Stock | 15.61 (15.488–15.912) | 20.89 | 29.04 | 15.15 | 93.2 | 6,364.0 (24/24) | 524,638 | 11.11 |
| [framehist](testdata/bench/results/linux-amd64-v96-framehist.json) | Ownership | 8.40 (8.304–8.488) | 10.86 | 15.73 | 8.18 | 95.5 | 104.0 (24/24) | 975,016 | 10.86 |
| [lendbytes](testdata/bench/results/linux-amd64-v96-lendbytes.json) | Ordinary | 51.19 (50.916–51.547) | 60.57 | 116.95 | 50.68 | 97.8 | 1,708.0 (24/24) | 640,107 | 10.27 |
| [lendbytes](testdata/bench/results/linux-amd64-v96-lendbytes.json) | Stock | 51.28 (51.009–51.871) | 60.67 | 95.73 | 50.73 | 97.1 | 1,708.0 (24/24) | 638,948 | 10.39 |
| [lendbytes](testdata/bench/results/linux-amd64-v96-lendbytes.json) | Ownership | 49.36 (48.970–49.819) | 61.41 | 106.86 | 48.97 | 97.1 | 48.0 (24/24) | 663,893 | 10.84 |
| [fieldreturn](testdata/bench/results/linux-amd64-v96-fieldreturn.json) | Ordinary | 6.39 (6.309–6.512) | 8.88 | 12.94 | 6.09 | 88.6 | 1,664.0 (24/24) | 156,390,421 | 10.14 |
| [fieldreturn](testdata/bench/results/linux-amd64-v96-fieldreturn.json) | Stock | 6.36 (6.256–6.515) | 8.45 | 10.37 | 6.03 | 94.2 | 1,664.0 (24/24) | 157,253,807 | 10.39 |
| [fieldreturn](testdata/bench/results/linux-amd64-v96-fieldreturn.json) | Ownership | 4.51 (4.449–4.590) | 5.64 | 6.97 | 4.30 | 94.2 | 28.0 (24/24) | 221,619,810 | 10.86 |
| [nestedborrow](testdata/bench/results/linux-amd64-v96-nestedborrow.json) | Ordinary | 7.54 (7.417–7.605) | 9.34 | 11.32 | 7.15 | 91.7 | 1,656.0 (24/24) | 132,659,881 | 11.22 |
| [nestedborrow](testdata/bench/results/linux-amd64-v96-nestedborrow.json) | Stock | 7.53 (7.449–7.591) | 9.06 | 12.25 | 7.16 | 95.4 | 1,656.0 (24/24) | 132,803,509 | 11.48 |
| [nestedborrow](testdata/bench/results/linux-amd64-v96-nestedborrow.json) | Ownership | 6.04 (5.972–6.137) | 8.08 | 14.46 | 5.81 | 93.4 | 20.0 (24/24) | 165,536,960 | 11.81 |
| [taskmatrix](testdata/bench/results/linux-amd64-v96-taskmatrix.json) | Ordinary | 7.09 (6.953–7.217) | 9.53 | 12.69 | 6.50 | 91.7 | 12,552.0 (24/24) | 577,950 | 10.68 |
| [taskmatrix](testdata/bench/results/linux-amd64-v96-taskmatrix.json) | Stock | 6.96 (6.829–7.092) | 9.86 | 18.54 | 6.41 | 88.3 | 12,552.0 (24/24) | 588,330 | 11.12 |
| [taskmatrix](testdata/bench/results/linux-amd64-v96-taskmatrix.json) | Ownership | 0.85 (0.837–0.875) | 1.13 | 1.49 | 0.65 | 62.4 | 264.0 (24/24) | 4,814,944 | 13.00 |
| [recordstage](testdata/bench/results/linux-amd64-v96-recordstage.json) | Ordinary | 13.39 (13.212–13.588) | 22.23 | 51.11 | 12.83 | 94.2 | 6,416.0 (24/24) | 19,584,140 | 10.23 |
| [recordstage](testdata/bench/results/linux-amd64-v96-recordstage.json) | Stock | 13.46 (13.349–13.600) | 16.47 | 26.12 | 12.95 | 95.4 | 6,480.0 (24/24) | 19,474,070 | 10.31 |
| [recordstage](testdata/bench/results/linux-amd64-v96-recordstage.json) | Ownership | 0.82 (0.812–0.842) | 1.12 | 3.01 | 0.63 | 66.1 | 20.0 (24/24) | 318,713,981 | 10.19 |
| [sleepresult](testdata/bench/results/linux-amd64-v96-sleepresult.json) | Ordinary | 2.66 (2.600–2.718) | 3.42 | 4.80 | 2.36 | 88.9 | 1,796.0 (24/24) | 770,032 | 10.60 |
| [sleepresult](testdata/bench/results/linux-amd64-v96-sleepresult.json) | Stock | 2.65 (2.609–2.698) | 4.27 | 6.83 | 2.36 | 89.5 | 1,796.0 (24/24) | 773,629 | 10.66 |
| [sleepresult](testdata/bench/results/linux-amd64-v96-sleepresult.json) | Ownership | 2.23 (2.207–2.250) | 2.93 | 4.27 | 2.03 | 91.1 | 404.0 (24/24) | 918,512 | 11.53 |
| [buildtext](testdata/bench/results/linux-amd64-v96-buildtext.json) | Ordinary | 10.74 (10.633–10.859) | 14.94 | 19.78 | 10.28 | 95.4 | 5,884.0 (24/24) | 12,207,375 | 13.16 |
| [buildtext](testdata/bench/results/linux-amd64-v96-buildtext.json) | Stock | 10.66 (10.571–10.857) | 13.46 | 19.15 | 10.19 | 95.2 | 5,884.0 (24/24) | 12,293,246 | 13.66 |
| [buildtext](testdata/bench/results/linux-amd64-v96-buildtext.json) | Ownership | 3.50 (3.463–3.545) | 4.54 | 5.01 | 3.28 | 93.8 | 252.0 (24/24) | 37,492,452 | 14.72 |
| [replace](testdata/bench/results/linux-amd64-v96-replace.json) | Ordinary | 11.61 (11.491–11.743) | 14.03 | 17.45 | 11.15 | 96.1 | 6,134.0 (24/24) | 86,164,130 | 8.15 |
| [replace](testdata/bench/results/linux-amd64-v96-replace.json) | Stock | 12.11 (11.976–12.215) | 14.39 | 31.34 | 11.67 | 94.2 | 6,032.0 (24/24) | 82,569,701 | 8.40 |
| [replace](testdata/bench/results/linux-amd64-v96-replace.json) | Ownership | 7.30 (7.228–7.396) | 9.03 | 11.10 | 7.09 | 97.0 | 24.0 (24/24) | 136,984,162 | 9.15 |
| [guardpair](testdata/bench/results/linux-amd64-v96-guardpair.json) | Ordinary | 11.86 (11.721–11.944) | 15.47 | 31.43 | 11.48 | 94.5 | 3,116.0 (24/24) | 4,145,588 | 11.49 |
| [guardpair](testdata/bench/results/linux-amd64-v96-guardpair.json) | Stock | 11.89 (11.767–12.012) | 14.90 | 58.37 | 11.45 | 90.7 | 3,112.0 (24/24) | 4,132,945 | 11.82 |
| [guardpair](testdata/bench/results/linux-amd64-v96-guardpair.json) | Ownership | 1.67 (1.652–1.692) | 2.07 | 3.19 | 1.47 | 86.7 | 24.0 (24/24) | 29,396,426 | 11.30 |
| [deadlines](testdata/bench/results/linux-amd64-v96-deadlines.json) | Ordinary | 10.51 (9.967–10.630) | 13.78 | 15.18 | 3.37 | 33.3 | 1,820.0 (24/24) | 389,906 | 11.13 |
| [deadlines](testdata/bench/results/linux-amd64-v96-deadlines.json) | Stock | 10.23 (9.806–10.606) | 13.60 | 17.10 | 3.33 | 32.9 | 1,820.0 (24/24) | 400,260 | 11.46 |
| [deadlines](testdata/bench/results/linux-amd64-v96-deadlines.json) | Ownership | 2.85 (2.810–2.895) | 3.49 | 4.11 | 2.50 | 88.1 | 464.0 (24/24) | 1,438,326 | 11.46 |
| [forwardpipe](testdata/bench/results/linux-amd64-v96-forwardpipe.json) | Ordinary | 11.93 (11.845–12.022) | 13.99 | 19.89 | 11.54 | 95.2 | 2,740.0 (24/24) | 2,746,700 | 11.90 |
| [forwardpipe](testdata/bench/results/linux-amd64-v96-forwardpipe.json) | Stock | 12.03 (11.898–12.126) | 14.61 | 20.49 | 11.61 | 94.8 | 2,742.0 (24/24) | 2,724,728 | 12.12 |
| [forwardpipe](testdata/bench/results/linux-amd64-v96-forwardpipe.json) | Ownership | 6.53 (6.460–6.616) | 7.67 | 9.49 | 6.31 | 96.6 | 116.0 (24/24) | 5,019,950 | 12.01 |
| [parallel4](testdata/bench/results/linux-amd64-v96-parallel4.json) | Ordinary | 40.18 (39.745–40.730) | 49.42 | 88.30 | 39.68 | 95.8 | 1,668.0 (24/24) | 1,592,940,426 | 10.34 |
| [parallel4](testdata/bench/results/linux-amd64-v96-parallel4.json) | Stock | 40.06 (39.730–40.299) | 45.39 | 48.92 | 39.56 | 98.1 | 1,668.0 (24/24) | 1,597,426,486 | 10.71 |
| [parallel4](testdata/bench/results/linux-amd64-v96-parallel4.json) | Ownership | 19.29 (19.100–19.500) | 23.12 | 36.83 | 19.02 | 95.7 | 128.0 (24/24) | 3,317,027,120 | 10.57 |

Across the 21 v96 workloads, ownership mode had lower median elapsed and CPU times in 20 cases. The sampled median peak RSS was lower in all 21, with at least 23 of 24 launches observed in every mode. These single-CPU results include process startup.

The exception was branchworkers. Median elapsed time rose from 1.73 to 3.01 ms and median CPU time from 1.43 to 2.81 ms. The p99 elapsed time rose from 4.32 to 5.17 ms. The nestedborrow workload also had higher p99 latency, from 11.32 to 14.46 ms, despite a lower median. The other 19 workloads had lower p99 times.

Compiling the main package with warm dependencies took longer in ownership mode in 14 cases, tied at the reported precision in one and took less time in six. The largest relative increase was maptrim, from 10.33 to 15.18 ms. All 21 checked executables were smaller and linked faster.

With ownership disabled, every executable matched stock Go 1.27.5 byte for byte. The ordinary compiler had 0.6% to 6.4% lower median elapsed times in this run. Its sampled median peak RSS exceeded stock Go on 20 workloads. The median difference across the 21 workloads was +1.7%, ranging from −1.2% to +3.2%. The extra compiler memory remains an open issue.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| guardloop | Ordinary | 10.74 | 10.05 | 20,286.0 | 70.85 | 69.33 | 43,474.0 | 1,891,802 |
| guardloop | Stock | 11.28 | 10.39 | 19,996.0 | 70.26 | 69.12 | 43,278.0 | 1,891,802 |
| guardloop | Ownership | 10.88 | 10.10 | 21,840.0 | 25.36 | 24.02 | 31,530.0 | 42,233 |
| retire | Ordinary | 11.61 | 10.99 | 20,424.0 | 68.80 | 67.44 | 44,102.0 | 1,903,678 |
| retire | Stock | 11.94 | 11.15 | 20,328.0 | 67.97 | 66.46 | 43,286.0 | 1,903,678 |
| retire | Ownership | 11.04 | 10.31 | 22,014.0 | 25.20 | 24.11 | 32,192.0 | 50,386 |
| defergrowth | Ordinary | 11.47 | 10.80 | 20,300.0 | 68.21 | 66.75 | 43,744.0 | 1,892,327 |
| defergrowth | Stock | 12.25 | 11.50 | 20,542.0 | 68.63 | 67.22 | 43,294.0 | 1,892,327 |
| defergrowth | Ownership | 11.47 | 10.78 | 22,450.0 | 24.86 | 23.58 | 32,260.0 | 61,875 |
| viewgrowth | Ordinary | 10.59 | 9.91 | 20,240.0 | 67.97 | 66.64 | 43,724.0 | 1,891,897 |
| viewgrowth | Stock | 10.76 | 10.04 | 19,848.0 | 68.41 | 67.06 | 43,432.0 | 1,891,897 |
| viewgrowth | Ownership | 11.37 | 10.61 | 22,056.0 | 25.66 | 24.49 | 32,194.0 | 57,695 |
| retain | Ordinary | 10.90 | 10.22 | 20,456.0 | 66.95 | 65.49 | 43,532.0 | 1,892,162 |
| retain | Stock | 11.15 | 10.47 | 20,020.0 | 66.91 | 65.32 | 43,416.0 | 1,892,162 |
| retain | Ownership | 10.63 | 9.91 | 21,952.0 | 24.89 | 23.72 | 32,190.0 | 50,338 |
| branchworkers | Ordinary | 12.35 | 11.66 | 20,584.0 | 66.97 | 65.49 | 43,752.0 | 1,897,110 |
| branchworkers | Stock | 12.59 | 11.84 | 20,268.0 | 67.56 | 66.02 | 43,486.0 | 1,897,110 |
| branchworkers | Ownership | 12.84 | 12.15 | 22,766.0 | 27.46 | 26.36 | 33,432.0 | 121,634 |
| recoverymap | Ordinary | 10.42 | 9.83 | 20,112.0 | 69.62 | 68.14 | 43,524.0 | 1,902,224 |
| recoverymap | Stock | 10.75 | 10.09 | 19,816.0 | 70.04 | 68.48 | 43,324.0 | 1,902,224 |
| recoverymap | Ownership | 9.84 | 9.28 | 21,662.0 | 25.39 | 24.21 | 32,246.0 | 63,148 |
| maptrim | Ordinary | 10.33 | 9.72 | 20,562.0 | 74.51 | 73.23 | 47,826.0 | 1,924,778 |
| maptrim | Stock | 10.61 | 9.86 | 20,160.0 | 75.45 | 73.94 | 47,770.0 | 1,924,778 |
| maptrim | Ownership | 15.18 | 14.38 | 23,134.0 | 26.87 | 25.67 | 33,114.0 | 70,545 |
| framehist | Ordinary | 10.92 | 10.25 | 20,300.0 | 69.01 | 67.43 | 43,506.0 | 1,892,404 |
| framehist | Stock | 11.11 | 10.39 | 19,832.0 | 69.62 | 68.04 | 43,464.0 | 1,892,404 |
| framehist | Ownership | 10.86 | 10.19 | 21,864.0 | 27.22 | 25.97 | 33,398.0 | 115,512 |
| lendbytes | Ordinary | 10.27 | 9.54 | 20,414.0 | 74.64 | 73.12 | 48,020.0 | 1,914,758 |
| lendbytes | Stock | 10.39 | 9.55 | 20,078.0 | 75.24 | 73.50 | 47,976.0 | 1,914,758 |
| lendbytes | Ownership | 10.84 | 10.06 | 21,898.0 | 26.20 | 24.96 | 32,558.0 | 67,649 |
| fieldreturn | Ordinary | 10.14 | 9.55 | 20,244.0 | 72.64 | 70.92 | 43,430.0 | 1,891,931 |
| fieldreturn | Stock | 10.39 | 9.69 | 19,614.0 | 72.43 | 70.85 | 43,394.0 | 1,891,931 |
| fieldreturn | Ownership | 10.86 | 10.14 | 21,888.0 | 25.83 | 24.68 | 32,174.0 | 50,387 |
| nestedborrow | Ordinary | 11.22 | 10.60 | 20,170.0 | 68.07 | 66.66 | 43,598.0 | 1,892,137 |
| nestedborrow | Stock | 11.48 | 10.79 | 19,940.0 | 69.28 | 67.78 | 43,348.0 | 1,892,137 |
| nestedborrow | Ownership | 11.81 | 11.02 | 22,208.0 | 24.75 | 23.63 | 31,476.0 | 42,273 |
| taskmatrix | Ordinary | 10.68 | 10.14 | 20,886.0 | 67.21 | 65.75 | 45,722.0 | 1,910,117 |
| taskmatrix | Stock | 11.12 | 10.36 | 20,870.0 | 68.06 | 66.35 | 45,492.0 | 1,910,117 |
| taskmatrix | Ownership | 13.00 | 12.22 | 22,604.0 | 27.02 | 25.77 | 33,216.0 | 116,016 |
| recordstage | Ordinary | 10.23 | 9.56 | 20,122.0 | 68.11 | 66.70 | 43,708.0 | 1,891,919 |
| recordstage | Stock | 10.31 | 9.62 | 19,790.0 | 68.49 | 66.94 | 43,498.0 | 1,891,919 |
| recordstage | Ownership | 10.19 | 9.48 | 21,592.0 | 25.00 | 23.87 | 31,708.0 | 42,342 |
| sleepresult | Ordinary | 10.60 | 9.87 | 20,632.0 | 75.41 | 73.67 | 49,216.0 | 1,953,185 |
| sleepresult | Stock | 10.66 | 9.99 | 20,092.0 | 75.41 | 73.74 | 49,028.0 | 1,953,185 |
| sleepresult | Ownership | 11.53 | 10.78 | 22,274.0 | 27.75 | 26.47 | 33,476.0 | 116,791 |
| buildtext | Ordinary | 13.16 | 12.51 | 21,308.0 | 72.97 | 71.86 | 47,926.0 | 1,912,107 |
| buildtext | Stock | 13.66 | 12.69 | 21,180.0 | 73.20 | 71.64 | 47,804.0 | 1,912,107 |
| buildtext | Ownership | 14.72 | 13.88 | 23,382.0 | 28.21 | 26.84 | 33,588.0 | 128,063 |
| replace | Ordinary | 8.15 | 7.63 | 19,512.0 | 66.09 | 64.64 | 43,574.0 | 1,891,570 |
| replace | Stock | 8.40 | 7.77 | 18,988.0 | 66.32 | 64.92 | 43,840.0 | 1,891,570 |
| replace | Ownership | 9.15 | 8.50 | 21,646.0 | 24.46 | 23.25 | 32,388.0 | 50,042 |
| guardpair | Ordinary | 11.49 | 10.88 | 20,456.0 | 67.91 | 66.38 | 43,684.0 | 1,892,486 |
| guardpair | Stock | 11.82 | 10.97 | 20,092.0 | 69.95 | 68.51 | 43,356.0 | 1,892,486 |
| guardpair | Ownership | 11.30 | 10.51 | 22,060.0 | 25.37 | 24.10 | 32,334.0 | 50,745 |
| deadlines | Ordinary | 11.13 | 10.53 | 20,786.0 | 74.07 | 72.56 | 49,346.0 | 1,953,093 |
| deadlines | Stock | 11.46 | 10.70 | 20,290.0 | 76.13 | 74.54 | 48,568.0 | 1,953,093 |
| deadlines | Ownership | 11.46 | 10.70 | 22,316.0 | 27.30 | 26.07 | 33,348.0 | 116,055 |
| forwardpipe | Ordinary | 11.90 | 11.25 | 20,398.0 | 67.35 | 65.79 | 43,608.0 | 1,896,994 |
| forwardpipe | Stock | 12.12 | 11.34 | 20,088.0 | 66.96 | 65.46 | 43,394.0 | 1,896,994 |
| forwardpipe | Ownership | 12.01 | 11.25 | 22,264.0 | 27.06 | 25.89 | 33,152.0 | 116,067 |
| parallel4 | Ordinary | 10.34 | 9.68 | 19,992.0 | 66.37 | 64.92 | 43,524.0 | 1,891,939 |
| parallel4 | Stock | 10.71 | 9.93 | 19,626.0 | 66.41 | 65.11 | 43,982.0 | 1,891,939 |
| parallel4 | Ownership | 10.57 | 9.89 | 21,810.0 | 26.61 | 25.39 | 33,524.0 | 115,397 |

The sampler records the anonymous component at the first observed maximum RSS of each compiler and linker run. The other component is that sample's RSS minus its anonymous pages. Anonymous memory includes stacks and allocator pages. Neither component directly measures the Go heap. The two medians can add up to a different number than the median RSS. Counts show how many of the 24 samples contained both counters.

| Workload | Mode | Compiler anonymous KiB | Compiler other KiB | Runs | Linker anonymous KiB | Linker other KiB | Runs |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| guardloop | Ordinary | 3,176.0 | 17,108.0 | 24 | 20,386.0 | 23,102.0 | 24 |
| guardloop | Stock | 3,194.0 | 16,804.0 | 24 | 20,352.0 | 22,890.0 | 24 |
| guardloop | Ownership | 3,198.0 | 18,646.0 | 24 | 15,136.0 | 16,378.0 | 24 |
| retire | Ordinary | 3,344.0 | 17,072.0 | 24 | 20,926.0 | 23,138.0 | 24 |
| retire | Stock | 3,340.0 | 16,986.0 | 24 | 20,366.0 | 22,938.0 | 24 |
| retire | Ownership | 3,414.0 | 18,580.0 | 24 | 15,332.0 | 16,834.0 | 24 |
| defergrowth | Ordinary | 3,388.0 | 16,912.0 | 24 | 20,608.0 | 23,102.0 | 24 |
| defergrowth | Stock | 3,414.0 | 16,932.0 | 24 | 20,334.0 | 22,886.0 | 24 |
| defergrowth | Ownership | 3,556.0 | 18,896.0 | 24 | 15,366.0 | 16,832.0 | 24 |
| viewgrowth | Ordinary | 3,324.0 | 16,916.0 | 24 | 20,620.0 | 23,090.0 | 24 |
| viewgrowth | Stock | 3,298.0 | 16,552.0 | 24 | 20,558.0 | 22,884.0 | 24 |
| viewgrowth | Ownership | 3,540.0 | 18,516.0 | 24 | 15,328.0 | 16,894.0 | 24 |
| retain | Ordinary | 3,246.0 | 17,172.0 | 24 | 20,470.0 | 23,098.0 | 24 |
| retain | Stock | 3,278.0 | 16,740.0 | 24 | 20,524.0 | 22,872.0 | 24 |
| retain | Ownership | 3,244.0 | 18,708.0 | 24 | 15,308.0 | 16,896.0 | 24 |
| branchworkers | Ordinary | 3,602.0 | 16,976.0 | 24 | 20,598.0 | 23,124.0 | 24 |
| branchworkers | Stock | 3,594.0 | 16,676.0 | 24 | 20,542.0 | 22,948.0 | 24 |
| branchworkers | Ownership | 3,740.0 | 19,024.0 | 24 | 15,806.0 | 17,522.0 | 24 |
| recoverymap | Ordinary | 3,260.0 | 16,852.0 | 24 | 20,410.0 | 23,088.0 | 24 |
| recoverymap | Stock | 3,268.0 | 16,544.0 | 24 | 20,440.0 | 22,910.0 | 24 |
| recoverymap | Ownership | 3,208.0 | 18,448.0 | 24 | 15,364.0 | 16,898.0 | 24 |
| maptrim | Ordinary | 3,396.0 | 17,148.0 | 24 | 21,858.0 | 26,070.0 | 24 |
| maptrim | Stock | 3,488.0 | 16,652.0 | 24 | 21,882.0 | 25,860.0 | 24 |
| maptrim | Ownership | 4,228.0 | 18,908.0 | 24 | 15,762.0 | 17,312.0 | 24 |
| framehist | Ordinary | 3,256.0 | 17,042.0 | 24 | 20,370.0 | 23,090.0 | 24 |
| framehist | Stock | 3,222.0 | 16,612.0 | 24 | 20,562.0 | 22,896.0 | 24 |
| framehist | Ownership | 3,292.0 | 18,580.0 | 24 | 15,870.0 | 17,476.0 | 24 |
| lendbytes | Ordinary | 3,258.0 | 17,148.0 | 24 | 21,896.0 | 26,086.0 | 24 |
| lendbytes | Stock | 3,290.0 | 16,784.0 | 24 | 22,092.0 | 25,894.0 | 24 |
| lendbytes | Ownership | 3,240.0 | 18,656.0 | 24 | 15,686.0 | 16,932.0 | 24 |
| fieldreturn | Ordinary | 3,134.0 | 17,108.0 | 24 | 20,316.0 | 23,104.0 | 24 |
| fieldreturn | Stock | 3,112.0 | 16,488.0 | 24 | 20,478.0 | 22,902.0 | 24 |
| fieldreturn | Ownership | 3,240.0 | 18,646.0 | 24 | 15,366.0 | 16,856.0 | 24 |
| nestedborrow | Ordinary | 3,254.0 | 16,916.0 | 24 | 20,456.0 | 23,094.0 | 24 |
| nestedborrow | Stock | 3,314.0 | 16,612.0 | 24 | 20,502.0 | 22,906.0 | 24 |
| nestedborrow | Ownership | 3,426.0 | 18,800.0 | 24 | 15,146.0 | 16,350.0 | 24 |
| taskmatrix | Ordinary | 3,578.0 | 17,300.0 | 24 | 21,478.0 | 24,172.0 | 24 |
| taskmatrix | Stock | 3,628.0 | 17,254.0 | 24 | 21,506.0 | 23,982.0 | 24 |
| taskmatrix | Ownership | 3,888.0 | 18,708.0 | 24 | 15,622.0 | 17,568.0 | 24 |
| recordstage | Ordinary | 3,224.0 | 16,972.0 | 24 | 20,530.0 | 23,106.0 | 24 |
| recordstage | Stock | 3,162.0 | 16,608.0 | 24 | 20,586.0 | 22,862.0 | 24 |
| recordstage | Ownership | 3,204.0 | 18,388.0 | 24 | 15,232.0 | 16,522.0 | 24 |
| sleepresult | Ordinary | 3,428.0 | 17,208.0 | 24 | 22,204.0 | 26,992.0 | 24 |
| sleepresult | Stock | 3,430.0 | 16,648.0 | 24 | 22,180.0 | 26,798.0 | 24 |
| sleepresult | Ownership | 3,370.0 | 18,902.0 | 24 | 15,928.0 | 17,518.0 | 24 |
| buildtext | Ordinary | 4,166.0 | 17,144.0 | 24 | 21,890.0 | 26,084.0 | 24 |
| buildtext | Stock | 4,204.0 | 16,970.0 | 24 | 21,958.0 | 25,860.0 | 24 |
| buildtext | Ownership | 4,438.0 | 18,940.0 | 24 | 16,046.0 | 17,596.0 | 24 |
| replace | Ordinary | 2,404.0 | 17,112.0 | 24 | 20,476.0 | 23,094.0 | 24 |
| replace | Stock | 2,376.0 | 16,616.0 | 24 | 20,958.0 | 22,890.0 | 24 |
| replace | Ownership | 3,002.0 | 18,648.0 | 24 | 15,364.0 | 16,896.0 | 24 |
| guardpair | Ordinary | 3,352.0 | 17,104.0 | 24 | 20,652.0 | 23,080.0 | 24 |
| guardpair | Stock | 3,354.0 | 16,740.0 | 24 | 20,448.0 | 22,870.0 | 24 |
| guardpair | Ownership | 3,412.0 | 18,644.0 | 24 | 15,324.0 | 17,010.0 | 24 |
| deadlines | Ordinary | 3,482.0 | 17,272.0 | 24 | 22,304.0 | 27,044.0 | 24 |
| deadlines | Stock | 3,494.0 | 16,776.0 | 24 | 21,692.0 | 26,800.0 | 24 |
| deadlines | Ownership | 3,390.0 | 18,904.0 | 24 | 15,770.0 | 17,520.0 | 24 |
| forwardpipe | Ordinary | 3,412.0 | 16,976.0 | 24 | 20,490.0 | 23,116.0 | 24 |
| forwardpipe | Stock | 3,414.0 | 16,672.0 | 24 | 20,512.0 | 22,914.0 | 24 |
| forwardpipe | Ownership | 3,566.0 | 18,640.0 | 24 | 15,780.0 | 17,528.0 | 24 |
| parallel4 | Ordinary | 3,140.0 | 16,852.0 | 24 | 20,412.0 | 23,080.0 | 24 |
| parallel4 | Stock | 3,144.0 | 16,484.0 | 24 | 21,070.0 | 22,882.0 | 24 |
| parallel4 | Ownership | 3,158.0 | 18,644.0 | 24 | 15,958.0 | 17,552.0 | 24 |

```sh
for w in guardloop retire defergrowth viewgrowth retain branchworkers recoverymap maptrim framehist lendbytes fieldreturn nestedborrow taskmatrix recordstage sleepresult buildtext replace guardpair deadlines forwardpipe parallel4
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204 --sampler-cpu 1
done
```

### Resident memory during repeated work on v103

The [sustained benchmark](testdata/bench/steady.py) measures [replacement](testdata/bench/steady/replace.go) in batches of one million operations, [map churn](testdata/bench/steady/churn.go) in batches of 131,072 operations at two working set sizes and [task groups](testdata/bench/steady/workers.go) in batches of 8,192 jobs at two group widths. Each case uses 12 fresh processes per mode and measurement, four warm-up batches and 24 measured batches. Both ordinary builds must match the stock binaries byte for byte. One and four CPUs refer to the process affinity mask and GOMAXPROCS.

Throughput uses the median time for 24 batches. Latency percentiles pool 288 checkpoint intervals and include pipe and scheduling overhead. CPU time covers the entire child process, including startup and warm-up operations. A separate run blocks the child at each checkpoint while the parent reads Linux `smaps_rollup`. RSS is the median of per-process medians. It includes stacks and retained pages. It can miss peaks within a batch.

For each process, fit a line to the 24 resident sizes and report the fitted change over all 23 intervals. The upper limit uses a one-sided 95% sign bound on the median of 12 fitted changes, assuming independent runs. The preselected budget is one 4 KiB page over the measured window. The bound applies to each case separately. A short flat window cannot establish that memory stays bounded indefinitely. The allocation ledger independently checks logical lifetimes.

| Case | CPUs | Mode | Operations/s | CPU ns/op | Batch p50 ms | p95 ms | p99 ms | RSS KiB | Change KiB | Upper KiB | Budget |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| [replace-1](testdata/bench/results/linux-amd64-v103-steady-1.json) | 1 | ordinary | 87,828,383 | 11.56 | 10.938 | 14.929 | 31.686 | 6,398.0 | 7.76 | 159.80 | over |
| [replace-1](testdata/bench/results/linux-amd64-v103-steady-1.json) | 1 | stock | 88,889,156 | 11.40 | 10.760 | 16.764 | 31.496 | 6,394.0 | 2.16 | 19.04 | over |
| [replace-1](testdata/bench/results/linux-amd64-v103-steady-1.json) | 1 | ownership | 127,512,811 | 7.85 | 7.611 | 9.896 | 13.160 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v103-steady-1.json) | 1 | ordinary | 41,013,751 | 25.24 | 3.077 | 5.855 | 8.152 | 1,656.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v103-steady-1.json) | 1 | stock | 41,271,064 | 25.13 | 3.065 | 5.942 | 11.817 | 1,656.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v103-steady-1.json) | 1 | ownership | 67,497,038 | 14.76 | 1.930 | 3.979 | 6.985 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v103-steady-1.json) | 1 | ordinary | 34,032,127 | 30.29 | 3.798 | 5.315 | 8.200 | 1,940.0 | 0.46 | 4.32 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v103-steady-1.json) | 1 | stock | 33,260,945 | 30.83 | 3.875 | 4.821 | 6.841 | 1,938.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v103-steady-1.json) | 1 | ownership | 41,709,921 | 24.41 | 3.083 | 4.917 | 6.910 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v103-steady-1.json) | 1 | ordinary | 4,898,892 | 210.94 | 1.637 | 2.523 | 3.585 | 6,196.0 | 1440.52 | 1533.36 | over |
| [workers-8](testdata/bench/results/linux-amd64-v103-steady-1.json) | 1 | stock | 4,689,886 | 221.25 | 1.651 | 3.746 | 10.389 | 6,228.0 | 1424.54 | 1468.64 | over |
| [workers-8](testdata/bench/results/linux-amd64-v103-steady-1.json) | 1 | ownership | 8,075,606 | 122.55 | 0.902 | 1.591 | 3.427 | 120.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v103-steady-1.json) | 1 | ordinary | 5,504,217 | 189.76 | 1.430 | 2.033 | 3.306 | 6,415.0 | 1465.04 | 1832.84 | over |
| [workers-128](testdata/bench/results/linux-amd64-v103-steady-1.json) | 1 | stock | 5,544,302 | 192.75 | 1.406 | 2.119 | 4.238 | 6,372.0 | 1473.94 | 1626.88 | over |
| [workers-128](testdata/bench/results/linux-amd64-v103-steady-1.json) | 1 | ownership | 9,683,855 | 103.73 | 0.805 | 1.023 | 1.432 | 232.0 | 0.00 | 0.00 | pass |
| [replace-1](testdata/bench/results/linux-amd64-v103-steady-4.json) | 4 | ordinary | 91,345,894 | 12.52 | 10.672 | 14.353 | 17.354 | 7,045.0 | 122.58 | 229.32 | over |
| [replace-1](testdata/bench/results/linux-amd64-v103-steady-4.json) | 4 | stock | 88,574,091 | 12.63 | 10.713 | 16.593 | 31.039 | 7,019.0 | 47.02 | 214.76 | over |
| [replace-1](testdata/bench/results/linux-amd64-v103-steady-4.json) | 4 | ownership | 129,012,689 | 7.65 | 7.426 | 9.658 | 20.215 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v103-steady-4.json) | 4 | ordinary | 40,647,241 | 26.83 | 3.132 | 4.832 | 5.885 | 1,794.0 | 4.54 | 10.04 | over |
| [churn-256](testdata/bench/results/linux-amd64-v103-steady-4.json) | 4 | stock | 39,415,765 | 26.38 | 3.177 | 5.830 | 9.420 | 1,792.0 | 0.00 | 4.76 | over |
| [churn-256](testdata/bench/results/linux-amd64-v103-steady-4.json) | 4 | ownership | 63,321,770 | 15.81 | 1.964 | 2.690 | 6.856 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v103-steady-4.json) | 4 | ordinary | 33,102,223 | 32.39 | 3.888 | 4.888 | 6.976 | 2,076.0 | 4.28 | 5.40 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v103-steady-4.json) | 4 | stock | 32,033,673 | 32.50 | 3.915 | 5.776 | 9.678 | 2,078.0 | 4.16 | 7.28 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v103-steady-4.json) | 4 | ownership | 37,181,344 | 28.16 | 3.503 | 4.815 | 16.762 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v103-steady-4.json) | 4 | ordinary | 2,991,986 | 439.96 | 2.740 | 4.322 | 7.347 | 6,977.0 | 1754.18 | 2245.00 | over |
| [workers-8](testdata/bench/results/linux-amd64-v103-steady-4.json) | 4 | stock | 3,111,353 | 427.31 | 2.648 | 4.043 | 6.039 | 6,897.0 | 1601.58 | 1842.76 | over |
| [workers-8](testdata/bench/results/linux-amd64-v103-steady-4.json) | 4 | ownership | 9,460,951 | 107.04 | 0.841 | 1.012 | 1.407 | 120.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v103-steady-4.json) | 4 | ordinary | 4,206,168 | 346.34 | 1.999 | 4.705 | 15.172 | 7,290.0 | 1752.24 | 1947.92 | over |
| [workers-128](testdata/bench/results/linux-amd64-v103-steady-4.json) | 4 | stock | 3,796,952 | 366.73 | 2.009 | 3.883 | 6.360 | 7,333.0 | 1798.86 | 1942.84 | over |
| [workers-128](testdata/bench/results/linux-amd64-v103-steady-4.json) | 4 | ownership | 9,351,803 | 108.62 | 0.824 | 1.280 | 2.904 | 232.0 | 0.00 | 0.00 | pass |

All ten v103 ownership cases met the 4 KiB growth budget. Each measured upper bound was zero. Median resident memory ranged from 40 to 232 KiB. The ordinary fork met the budget in churn-256 on one CPU. Stock Go met it in both one-CPU churn cases. Exceeding the budget alone does not establish a leak.

Compared with ordinary Go, ownership throughput rose by 12.3% to 216.2% and CPU time per operation fell by 13.1% to 75.7%. Batch p99 latency fell in seven cases. All three increases occurred with four CPUs. It rose from 17.354 to 20.215 ms for replacement, 5.885 to 6.856 ms for churn-256 and 6.976 to 16.762 ms for churn-4096.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
```

### Matched ordinary compiler builds on v103

The distribution compiler and a locally bootstrapped compiler can differ in build settings. This [separate comparison](testdata/bench/ordinary.py) builds both compilers with the official Go 1.27.5 tools and the same flags. Both compile each workload without ownership, using the same source path, imports and command line. All 23 pairs of object files matched byte for byte. The [raw results](testdata/bench/results/linux-amd64-v103-ordinary.json) include the compiler and object hashes.

Each workload has 48 alternating pairs per measurement. Timing, peak RSS and compiler mappings use separate runs. The table compares the fork median with the stock median for each workload. Time changes are relative to stock. Memory changes are differences in KiB. Positive changes indicate higher cost. Each workload has equal weight.

| Measure | Minimum | Median | Maximum | Higher in fork out of 23 |
| --- | ---: | ---: | ---: | ---: |
| Elapsed time (%) | -4.57 | -1.71 | +1.06 | 6 |
| CPU time (%) | -3.79 | -1.27 | +1.11 | 4 |
| Peak RSS (KiB) | +422.00 | +608.00 | +758.00 | 23 |
| Anonymous at peak (KiB) | -100.00 | +0.00 | +28.00 | 9 |
| Other at peak (KiB) | +424.00 | +620.00 | +874.00 | 23 |
| Executable mapping (KiB) | -116.00 | +12.00 | +76.00 | 14 |
| Writable mapping (KiB) | +88.00 | +92.00 | +156.00 | 23 |
| Read-only mapping (KiB) | +264.00 | +520.00 | +712.00 | 23 |

The ordinary compiler's peak RSS rose in every workload. The median increase across workloads was 608 KiB. The median change in anonymous memory at peak was zero. In the separate mapping measurements, resident file-backed pages increased by 520 KiB for read-only data, 92 KiB for writable data and 12 KiB for executable code at the median. A [test](testdata/bench/test_ordinary.py) checks that the sampler excludes anonymous pages, unrelated mappings and incomplete readings. The extra memory remains a release issue even though the median elapsed and CPU costs fell by 1.71% and 1.27% respectively.

The sampler takes anonymous and other RSS from the same peak sample. It reads the compiler's own file mappings separately from Linux smaps, subtracts anonymous pages and reports the sample with the largest sum across mapping types. These samples can miss short peaks. The mapping measurements exclude dependencies and cannot be added to the peak measurements. This experiment covers direct compiler invocations. It cannot establish the cost of a full application build or rule out regressions on other inputs.

Run from the fork root with `GOROOT_BOOTSTRAP` pointing to the official release. Choose two available CPUs for the compiler and sampler.

```bash
set -eu
stock=$GOROOT_BOOTSTRAP
scratch=$(mktemp -d)
export GOMAXPROCS=2 GOAMD64=v1 CGO_ENABLED=0 GOTOOLCHAIN=local GOFLAGS=-buildvcs=false GOPROXY=off
export GOCACHE="$scratch/cache"
mkdir "$scratch/fork"
for path in bin pkg lib VERSION
do
    ln -s "$stock/$path" "$scratch/fork/$path"
done
ln -s "$PWD/src" "$scratch/fork/src"
for tree in stock fork
do
    root=$stock
    if test "$tree" = fork
    then
        root="$scratch/fork"
    fi
    (cd "$root/src" && GOROOT="$root" "$stock/bin/go" build -trimpath -gcflags='cmd/...=-dwarf=false' -o "$scratch/$tree.tool" cmd/compile)
done
unset GOROOT
cd src/cmd/compile/internal/ownership/testdata/bench
GOMAXPROCS=1 taskset -c 4 python3 ordinary.py "$stock/bin/go" "$scratch/stock.tool" "$scratch/fork.tool" --samples 48 --sampler-cpu 1 {listborrow,splitwork,guardloop,retire,defergrowth,viewgrowth,retain,branchworkers,recoverymap,maptrim,framehist,lendbytes,fieldreturn,nestedborrow,taskmatrix,recordstage,sleepresult,buildtext,replace,guardpair,deadlines,forwardpipe,parallel4}/main.go
```

### Whole process and build costs on v103

The [list workload](testdata/bench/listborrow/main.go) builds a chain of 262,144 nodes with an imported generic constructor. It updates each payload through an alias, checks it during removal and counts nodes processed.

The [split workload](testdata/bench/splitwork/main.go) launches 128 parents with two children each. The parent changes a bound between launches. Each child transfers one owned pointer after a barrier. The receiver checks all 256 identities.

The [loop workload](testdata/bench/guardloop/main.go) runs 262,144 scans. Half recover from a failure on one of four calls. The rest finish normally, including the case where the length test skips the failing call.

The [retirement workload](testdata/bench/retire/main.go) replaces a child record and deletes a map entry. Each of the two old payloads may be read again during return. Every four operations cover all combinations of deferred reads.

The [deferred slice workload](testdata/bench/defergrowth/main.go) grows through three arrays and varies which earlier arrays have a deferred reader. The [view workload](testdata/bench/viewgrowth/main.go) instead keeps two windows on the first array and one on the second. It checks which readers observe a write after the final growth.

The [deferred read workload](testdata/bench/retain/main.go) replaces a pointer one million times. Two deferred calls check the values saved before and halfway through the loop. The [conditional launch workload](testdata/bench/branchworkers/main.go) starts 192 parents. Each starts a child and half start a second child. Each of the 288 children allocates a distinct payload, waits at a barrier and transfers the pointer to main. Throughput counts completed transfers.

The [recovery map workload](testdata/bench/recoverymap/main.go) registers a handler, adds 4,096 entries, then raises one panic. The handler recovers, checks every entry and clears the map. The reported rate counts entries checked.

The [byte reader](testdata/bench/lendbytes/main.go) sums all 4,096 bytes of an owned string once per operation. The string is built once for 32,768 calls. The allocation ledger checks that the calls need no extra heap storage.

The [worker histogram](testdata/bench/framehist/main.go) allocates a fresh 256-entry table per batch. An operation comprises 16 input exchanges, counting equal pairs and one result exchange. The [ledger](ledger_linux_amd64_test.go) checks that the worker releases each table before acquiring the next.

The [normalization workload](testdata/bench/maptrim/main.go) repairs malformed UTF-8, trims with a stateful predicate and maps the remaining runes. One operation covers all three calls and checks their results. The ledger records three allocations per iteration, at most two live at once.

The [field return workload](testdata/bench/fieldreturn/main.go) calls two functions that borrow different array elements from a 16 KiB owner. Each of the million iterations updates both totals through the returned pointers.

The [nested borrow workload](testdata/bench/nestedborrow/main.go) makes a million calls. Each call borrows array elements in a loop, updates two counters through methods and selects a counter by branch. The [task matrix workload](testdata/bench/taskmatrix/main.go) computes 4,097 results from two rows of a heap allocation and one stack element. Workers receive the selected scalar values. Each result counts as one iteration.

The [staging workload](testdata/bench/recordstage/main.go) runs 262,144 parallel assignments with nested records, fresh literals and repeated destinations. The [sleep workload](testdata/bench/sleepresult/main.go) forwards two results through 64 recursive calls for each of 2,048 waits. The [text workload](testdata/bench/buildtext/main.go) builds 131,072 labels and checks that each snapshot survives a reset and overwrite. The [replacement workload](testdata/bench/replace/main.go) measures one million owner replacements on a single thread.

The [acquisition workload](testdata/bench/guardpair/main.go) counts calls that replace two owners. Each round includes a successful replacement and a failure at each of the two acquisitions.

The [deadline workload](testdata/bench/deadlines/main.go) counts 4,096 sleeps and channel transfers across 64 workers. Each worker requests one to seven microseconds. The receiver checks each worker's sequence independently of the order in which timers expire. The elapsed time includes kernel wakeups and scheduler delays.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. After each spawn the sampler moves to CPU 1 while the child stays on CPU 4. Earlier runs with both processes pinned to the same CPU could observe only the launch of a short workload. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [listborrow](testdata/bench/results/linux-amd64-v103-listborrow.json) | Ordinary | 8.26 (8.173–8.378) | 11.01 | 18.04 | 7.79 | 94.1 | 6,040.0 (24/24) | 31,747,418 | 10.52 |
| [listborrow](testdata/bench/results/linux-amd64-v103-listborrow.json) | Stock | 8.31 (8.245–8.469) | 11.17 | 63.36 | 7.84 | 90.3 | 6,038.0 (24/24) | 31,558,068 | 10.61 |
| [listborrow](testdata/bench/results/linux-amd64-v103-listborrow.json) | Ownership | 1.30 (1.283–1.311) | 1.72 | 3.28 | 1.10 | 85.0 | 2,152.0 (24/24) | 202,108,718 | 11.56 |
| [splitwork](testdata/bench/results/linux-amd64-v103-splitwork.json) | Ordinary | 1.61 (1.582–1.628) | 2.36 | 5.27 | 1.31 | 77.5 | 2,388.0 (24/24) | 158,945 | 12.26 |
| [splitwork](testdata/bench/results/linux-amd64-v103-splitwork.json) | Stock | 1.61 (1.570–1.646) | 2.09 | 3.13 | 1.31 | 82.0 | 2,388.0 (24/24) | 159,051 | 12.25 |
| [splitwork](testdata/bench/results/linux-amd64-v103-splitwork.json) | Ownership | 1.86 (1.841–1.913) | 2.63 | 3.71 | 1.66 | 86.5 | 1,870.0 (24/24) | 137,299 | 12.35 |
| [guardloop](testdata/bench/results/linux-amd64-v103-guardloop.json) | Ordinary | 28.88 (28.514–29.182) | 34.31 | 46.30 | 28.39 | 97.4 | 1,660.0 (24/24) | 9,077,847 | 10.54 |
| [guardloop](testdata/bench/results/linux-amd64-v103-guardloop.json) | Stock | 28.70 (28.433–28.960) | 34.94 | 44.99 | 28.25 | 97.7 | 1,660.0 (24/24) | 9,133,414 | 10.69 |
| [guardloop](testdata/bench/results/linux-amd64-v103-guardloop.json) | Ownership | 2.58 (2.568–2.612) | 3.10 | 4.49 | 2.38 | 83.8 | 20.0 (24/24) | 101,494,047 | 10.62 |
| [retire](testdata/bench/results/linux-amd64-v103-retire.json) | Ordinary | 12.54 (12.421–12.604) | 16.48 | 28.70 | 12.05 | 96.1 | 5,376.0 (24/24) | 10,453,013 | 11.65 |
| [retire](testdata/bench/results/linux-amd64-v103-retire.json) | Stock | 12.50 (12.368–12.658) | 15.61 | 17.05 | 12.03 | 96.2 | 5,376.0 (24/24) | 10,481,752 | 11.56 |
| [retire](testdata/bench/results/linux-amd64-v103-retire.json) | Ownership | 3.58 (3.545–3.613) | 4.32 | 4.92 | 3.36 | 94.2 | 24.0 (24/24) | 36,659,825 | 11.11 |
| [defergrowth](testdata/bench/results/linux-amd64-v103-defergrowth.json) | Ordinary | 10.12 (9.990–10.294) | 14.84 | 21.88 | 9.62 | 94.9 | 6,492.0 (24/24) | 6,477,151 | 11.94 |
| [defergrowth](testdata/bench/results/linux-amd64-v103-defergrowth.json) | Stock | 10.27 (10.116–10.461) | 13.71 | 17.05 | 9.72 | 94.9 | 6,560 (23/24) | 6,378,705 | 12.45 |
| [defergrowth](testdata/bench/results/linux-amd64-v103-defergrowth.json) | Ownership | 5.70 (5.635–5.770) | 7.05 | 8.87 | 5.49 | 92.5 | 36.0 (24/24) | 11,503,575 | 12.08 |
| [viewgrowth](testdata/bench/results/linux-amd64-v103-viewgrowth.json) | Ordinary | 9.66 (9.489–9.778) | 12.82 | 18.06 | 9.12 | 92.6 | 6,466.0 (24/24) | 6,787,221 | 10.64 |
| [viewgrowth](testdata/bench/results/linux-amd64-v103-viewgrowth.json) | Stock | 9.59 (9.460–9.787) | 13.51 | 18.10 | 9.11 | 94.7 | 6,568.0 (24/24) | 6,834,325 | 10.62 |
| [viewgrowth](testdata/bench/results/linux-amd64-v103-viewgrowth.json) | Ownership | 5.25 (5.191–5.314) | 6.66 | 7.56 | 5.04 | 95.8 | 36.0 (24/24) | 12,473,309 | 11.48 |
| [retain](testdata/bench/results/linux-amd64-v103-retain.json) | Ordinary | 11.77 (11.626–11.981) | 15.31 | 19.19 | 11.32 | 95.9 | 6,154.0 (24/24) | 84,960,562 | 11.26 |
| [retain](testdata/bench/results/linux-amd64-v103-retain.json) | Stock | 11.77 (11.627–11.914) | 14.26 | 18.46 | 11.26 | 93.5 | 6,196.0 (24/24) | 84,960,024 | 11.32 |
| [retain](testdata/bench/results/linux-amd64-v103-retain.json) | Ownership | 8.17 (8.031–8.248) | 9.99 | 11.21 | 7.94 | 96.1 | 24.0 (24/24) | 122,456,802 | 10.86 |
| [branchworkers](testdata/bench/results/linux-amd64-v103-branchworkers.json) | Ordinary | 1.73 (1.699–1.755) | 2.22 | 3.23 | 1.42 | 83.0 | 2,480.0 (24/24) | 166,440 | 12.79 |
| [branchworkers](testdata/bench/results/linux-amd64-v103-branchworkers.json) | Stock | 1.76 (1.719–1.794) | 2.42 | 3.74 | 1.44 | 83.3 | 2,480.0 (24/24) | 163,988 | 12.65 |
| [branchworkers](testdata/bench/results/linux-amd64-v103-branchworkers.json) | Ownership | 2.00 (1.960–2.024) | 2.85 | 4.12 | 1.78 | 89.6 | 1,820.0 (24/24) | 143,641 | 13.15 |
| [recoverymap](testdata/bench/results/linux-amd64-v103-recoverymap.json) | Ordinary | 1.53 (1.496–1.581) | 2.20 | 3.21 | 1.24 | 81.8 | 1,988.0 (24/24) | 2,669,470 | 10.68 |
| [recoverymap](testdata/bench/results/linux-amd64-v103-recoverymap.json) | Stock | 1.52 (1.491–1.551) | 2.17 | 3.59 | 1.23 | 80.8 | 1,988.0 (24/24) | 2,689,033 | 10.80 |
| [recoverymap](testdata/bench/results/linux-amd64-v103-recoverymap.json) | Ownership | 0.61 (0.598–0.619) | 0.85 | 2.09 | 0.41 | 66.9 | 208.0 (24/24) | 6,736,266 | 10.10 |
| [maptrim](testdata/bench/results/linux-amd64-v103-maptrim.json) | Ordinary | 8.88 (8.781–8.991) | 10.90 | 12.79 | 8.46 | 95.3 | 3,280.0 (24/24) | 7,383,999 | 10.61 |
| [maptrim](testdata/bench/results/linux-amd64-v103-maptrim.json) | Stock | 8.84 (8.756–8.930) | 11.76 | 16.09 | 8.46 | 95.2 | 3,280.0 (24/24) | 7,413,520 | 10.69 |
| [maptrim](testdata/bench/results/linux-amd64-v103-maptrim.json) | Ownership | 6.46 (6.413–6.511) | 8.39 | 10.25 | 6.24 | 96.6 | 44.0 (24/24) | 10,151,086 | 15.55 |
| [framehist](testdata/bench/results/linux-amd64-v103-framehist.json) | Ordinary | 14.99 (14.861–15.133) | 17.55 | 18.86 | 14.47 | 94.9 | 6,370.0 (24/24) | 546,566 | 10.89 |
| [framehist](testdata/bench/results/linux-amd64-v103-framehist.json) | Stock | 15.00 (14.794–15.127) | 18.20 | 26.40 | 14.48 | 95.1 | 6,364.0 (24/24) | 546,300 | 10.85 |
| [framehist](testdata/bench/results/linux-amd64-v103-framehist.json) | Ownership | 8.36 (8.272–8.419) | 9.39 | 14.63 | 8.15 | 94.7 | 104.0 (24/24) | 980,202 | 10.83 |
| [lendbytes](testdata/bench/results/linux-amd64-v103-lendbytes.json) | Ordinary | 50.42 (49.972–51.029) | 59.16 | 99.16 | 49.98 | 97.6 | 1,708.0 (24/24) | 649,844 | 10.10 |
| [lendbytes](testdata/bench/results/linux-amd64-v103-lendbytes.json) | Stock | 50.37 (49.976–50.955) | 58.39 | 82.49 | 49.85 | 97.6 | 1,708.0 (24/24) | 650,545 | 10.21 |
| [lendbytes](testdata/bench/results/linux-amd64-v103-lendbytes.json) | Ownership | 48.39 (47.962–48.833) | 55.03 | 92.34 | 48.05 | 98.1 | 48.0 (24/24) | 677,233 | 10.74 |
| [fieldreturn](testdata/bench/results/linux-amd64-v103-fieldreturn.json) | Ordinary | 6.18 (6.143–6.238) | 7.43 | 11.01 | 5.87 | 94.7 | 1,664.0 (24/24) | 161,732,779 | 9.76 |
| [fieldreturn](testdata/bench/results/linux-amd64-v103-fieldreturn.json) | Stock | 6.17 (6.123–6.261) | 7.36 | 9.10 | 5.86 | 94.8 | 1,664.0 (24/24) | 162,065,111 | 9.94 |
| [fieldreturn](testdata/bench/results/linux-amd64-v103-fieldreturn.json) | Ownership | 4.36 (4.326–4.414) | 4.93 | 6.25 | 4.16 | 95.4 | 28.0 (24/24) | 229,540,852 | 10.60 |
| [nestedborrow](testdata/bench/results/linux-amd64-v103-nestedborrow.json) | Ordinary | 7.53 (7.466–7.652) | 9.78 | 13.42 | 7.17 | 91.4 | 1,656.0 (24/24) | 132,786,016 | 11.38 |
| [nestedborrow](testdata/bench/results/linux-amd64-v103-nestedborrow.json) | Stock | 7.36 (7.268–7.440) | 9.02 | 12.94 | 7.02 | 93.4 | 1,656.0 (24/24) | 135,948,179 | 11.51 |
| [nestedborrow](testdata/bench/results/linux-amd64-v103-nestedborrow.json) | Ownership | 5.95 (5.892–6.031) | 7.47 | 17.51 | 5.75 | 94.5 | 20.0 (24/24) | 167,963,965 | 12.09 |
| [taskmatrix](testdata/bench/results/linux-amd64-v103-taskmatrix.json) | Ordinary | 6.83 (6.728–6.888) | 8.21 | 14.55 | 6.27 | 91.8 | 12,548.0 (24/24) | 599,597 | 10.76 |
| [taskmatrix](testdata/bench/results/linux-amd64-v103-taskmatrix.json) | Stock | 6.84 (6.734–6.934) | 8.62 | 10.10 | 6.32 | 91.9 | 12,552.0 (24/24) | 598,945 | 10.85 |
| [taskmatrix](testdata/bench/results/linux-amd64-v103-taskmatrix.json) | Ownership | 0.82 (0.812–0.828) | 1.06 | 1.45 | 0.64 | 76.3 | 264.0 (24/24) | 4,998,100 | 12.93 |
| [recordstage](testdata/bench/results/linux-amd64-v103-recordstage.json) | Ordinary | 13.43 (13.276–13.661) | 16.61 | 20.17 | 12.89 | 96.0 | 6,594.0 (24/24) | 19,514,431 | 10.38 |
| [recordstage](testdata/bench/results/linux-amd64-v103-recordstage.json) | Stock | 13.41 (13.273–13.622) | 16.41 | 18.88 | 12.86 | 94.5 | 6,384.0 (24/24) | 19,545,541 | 10.33 |
| [recordstage](testdata/bench/results/linux-amd64-v103-recordstage.json) | Ownership | 0.82 (0.811–0.837) | 1.06 | 1.46 | 0.63 | 77.1 | 20.0 (24/24) | 319,560,372 | 10.34 |
| [sleepresult](testdata/bench/results/linux-amd64-v103-sleepresult.json) | Ordinary | 2.65 (2.603–2.682) | 3.22 | 4.72 | 2.36 | 88.8 | 1,796.0 (24/24) | 772,314 | 10.53 |
| [sleepresult](testdata/bench/results/linux-amd64-v103-sleepresult.json) | Stock | 2.63 (2.590–2.673) | 3.29 | 3.97 | 2.35 | 89.4 | 1,796.0 (24/24) | 777,984 | 10.49 |
| [sleepresult](testdata/bench/results/linux-amd64-v103-sleepresult.json) | Ownership | 2.03 (2.007–2.045) | 2.43 | 2.81 | 1.83 | 89.9 | 416 (23/24) | 1,010,486 | 11.24 |
| [buildtext](testdata/bench/results/linux-amd64-v103-buildtext.json) | Ordinary | 10.52 (10.413–10.661) | 12.93 | 16.00 | 10.10 | 93.8 | 5,884.0 (24/24) | 12,460,961 | 13.25 |
| [buildtext](testdata/bench/results/linux-amd64-v103-buildtext.json) | Stock | 10.54 (10.446–10.631) | 13.09 | 57.26 | 10.08 | 90.4 | 5,884.0 (24/24) | 12,431,376 | 13.19 |
| [buildtext](testdata/bench/results/linux-amd64-v103-buildtext.json) | Ownership | 3.44 (3.397–3.485) | 4.15 | 5.05 | 3.23 | 94.4 | 256.0 (24/24) | 38,142,264 | 14.73 |
| [replace](testdata/bench/results/linux-amd64-v103-replace.json) | Ordinary | 11.61 (11.509–11.797) | 15.60 | 21.64 | 11.15 | 95.3 | 6,074.0 (24/24) | 86,118,306 | 8.44 |
| [replace](testdata/bench/results/linux-amd64-v103-replace.json) | Stock | 11.56 (11.490–11.649) | 13.41 | 14.42 | 11.09 | 95.9 | 6,172.0 (24/24) | 86,499,114 | 8.29 |
| [replace](testdata/bench/results/linux-amd64-v103-replace.json) | Ownership | 7.36 (7.282–7.425) | 8.56 | 16.80 | 7.14 | 94.1 | 24.0 (24/24) | 135,892,128 | 9.45 |
| [guardpair](testdata/bench/results/linux-amd64-v103-guardpair.json) | Ordinary | 11.54 (11.407–11.688) | 13.99 | 25.64 | 11.17 | 94.5 | 3,108.0 (24/24) | 4,257,874 | 11.27 |
| [guardpair](testdata/bench/results/linux-amd64-v103-guardpair.json) | Stock | 11.54 (11.416–11.748) | 13.58 | 18.80 | 11.15 | 95.1 | 3,108.0 (24/24) | 4,260,419 | 11.28 |
| [guardpair](testdata/bench/results/linux-amd64-v103-guardpair.json) | Ownership | 1.63 (1.603–1.653) | 1.98 | 3.35 | 1.43 | 88.1 | 24.0 (24/24) | 30,204,170 | 11.03 |
| [deadlines](testdata/bench/results/linux-amd64-v103-deadlines.json) | Ordinary | 10.20 (9.655–10.565) | 13.39 | 16.43 | 3.31 | 33.5 | 1,820.0 (24/24) | 401,712 | 11.51 |
| [deadlines](testdata/bench/results/linux-amd64-v103-deadlines.json) | Stock | 10.31 (9.896–10.642) | 13.70 | 15.83 | 3.36 | 33.9 | 1,820.0 (24/24) | 397,300 | 11.39 |
| [deadlines](testdata/bench/results/linux-amd64-v103-deadlines.json) | Ownership | 2.90 (2.862–2.960) | 3.74 | 9.31 | 2.55 | 81.7 | 468.0 (24/24) | 1,410,484 | 11.45 |
| [forwardpipe](testdata/bench/results/linux-amd64-v103-forwardpipe.json) | Ordinary | 12.41 (12.217–12.574) | 15.13 | 19.85 | 11.98 | 95.0 | 2,740.0 (24/24) | 2,641,070 | 12.53 |
| [forwardpipe](testdata/bench/results/linux-amd64-v103-forwardpipe.json) | Stock | 12.25 (12.076–12.380) | 15.23 | 20.16 | 11.84 | 96.6 | 2,742.0 (24/24) | 2,675,020 | 12.55 |
| [forwardpipe](testdata/bench/results/linux-amd64-v103-forwardpipe.json) | Ownership | 6.95 (6.889–7.026) | 8.60 | 14.63 | 6.71 | 93.5 | 120.0 (24/24) | 4,712,622 | 12.72 |
| [parallel4](testdata/bench/results/linux-amd64-v103-parallel4.json) | Ordinary | 40.65 (40.319–41.098) | 48.50 | 73.45 | 40.14 | 97.3 | 1,676.0 (24/24) | 1,574,300,605 | 10.69 |
| [parallel4](testdata/bench/results/linux-amd64-v103-parallel4.json) | Stock | 40.81 (40.293–41.245) | 48.53 | 81.58 | 40.28 | 97.3 | 1,676.0 (24/24) | 1,568,052,326 | 10.86 |
| [parallel4](testdata/bench/results/linux-amd64-v103-parallel4.json) | Ownership | 19.57 (19.390–19.771) | 25.30 | 81.33 | 19.28 | 93.3 | 128.0 (24/24) | 3,269,501,092 | 11.08 |

Across the 23 v103 workloads, ownership mode used less median CPU time and elapsed time than the ordinary fork in 21. All 23 had lower sampled median peak RSS. The sampler observed at least 23 of the 24 runs in every mode. These measurements include startup on one CPU.

Both nested worker groups took longer. Median elapsed time rose from 1.61 to 1.86 ms for splitwork and from 1.73 to 2.00 ms for branchworkers. The latter also had higher p99 latency, from 3.23 to 4.12 ms. The other p99 increases were nestedborrow (13.42 to 17.51 ms) and parallel4 (73.45 to 81.33 ms).

Ownership mode took longer to compile the main package in 16 workloads. The largest relative increase was maptrim, from 10.61 to 15.55 ms. All 23 checked binaries were smaller and linked faster.

With ownership disabled, all 23 executables matched stock Go 1.27.5 byte for byte. Across the workloads, the median relative change in compile time was −0.2% and the median relative change in compiler peak RSS was +2.2%. The [matched compiler comparison](#matched-ordinary-compiler-builds-on-v103) examines the memory cost separately.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| listborrow | Ordinary | 10.52 | 9.79 | 20,240.0 | 68.54 | 67.27 | 43,618.0 | 1,892,748 |
| listborrow | Stock | 10.61 | 9.84 | 19,856.0 | 69.28 | 67.89 | 43,478.0 | 1,892,748 |
| listborrow | Ownership | 11.56 | 10.65 | 22,086.0 | 25.84 | 24.53 | 32,470.0 | 61,700 |
| splitwork | Ordinary | 12.26 | 11.59 | 20,846.0 | 66.19 | 64.68 | 43,686.0 | 1,896,973 |
| splitwork | Stock | 12.25 | 11.56 | 20,544.0 | 66.06 | 64.71 | 43,360.0 | 1,896,973 |
| splitwork | Ownership | 12.35 | 11.67 | 22,430.0 | 27.15 | 25.84 | 33,206.0 | 122,278 |
| guardloop | Ordinary | 10.54 | 9.86 | 20,272.0 | 67.14 | 65.67 | 43,500.0 | 1,891,802 |
| guardloop | Stock | 10.69 | 10.02 | 19,996.0 | 67.73 | 66.34 | 43,418.0 | 1,891,802 |
| guardloop | Ownership | 10.62 | 9.83 | 21,824.0 | 24.30 | 23.02 | 31,316.0 | 42,233 |
| retire | Ordinary | 11.65 | 10.94 | 20,532.0 | 66.60 | 65.10 | 43,750.0 | 1,903,678 |
| retire | Stock | 11.56 | 10.87 | 20,348.0 | 66.87 | 65.54 | 43,448.0 | 1,903,678 |
| retire | Ownership | 11.11 | 10.35 | 22,140.0 | 25.10 | 23.82 | 32,046.0 | 50,386 |
| defergrowth | Ordinary | 11.94 | 11.19 | 20,426.0 | 70.18 | 68.81 | 43,498.0 | 1,892,327 |
| defergrowth | Stock | 12.45 | 11.67 | 20,548.0 | 70.89 | 69.17 | 43,396.0 | 1,892,327 |
| defergrowth | Ownership | 12.08 | 11.26 | 22,486.0 | 25.78 | 24.57 | 32,190.0 | 61,883 |
| viewgrowth | Ordinary | 10.64 | 9.94 | 20,292.0 | 67.77 | 66.36 | 43,606.0 | 1,891,897 |
| viewgrowth | Stock | 10.62 | 9.79 | 19,848 | 67.57 | 66.07 | 43,390.0 | 1,891,897 |
| viewgrowth | Ownership | 11.48 | 10.60 | 22,122.0 | 25.41 | 24.07 | 32,148.0 | 57,703 |
| retain | Ordinary | 11.26 | 10.56 | 20,530.0 | 69.24 | 67.64 | 43,296.0 | 1,892,162 |
| retain | Stock | 11.32 | 10.51 | 20,020.0 | 68.18 | 66.69 | 43,934.0 | 1,892,162 |
| retain | Ownership | 10.86 | 10.05 | 22,132.0 | 25.29 | 24.13 | 31,972.0 | 50,330 |
| branchworkers | Ordinary | 12.79 | 12.02 | 20,694.0 | 69.01 | 67.51 | 43,516.0 | 1,897,110 |
| branchworkers | Stock | 12.65 | 11.93 | 20,280.0 | 68.98 | 67.57 | 43,256.0 | 1,897,110 |
| branchworkers | Ownership | 13.15 | 12.34 | 22,872.0 | 27.45 | 26.24 | 33,244.0 | 121,554 |
| recoverymap | Ordinary | 10.68 | 10.08 | 20,160.0 | 69.29 | 67.85 | 43,706.0 | 1,902,224 |
| recoverymap | Stock | 10.80 | 10.13 | 19,820.0 | 70.27 | 68.79 | 43,588.0 | 1,902,224 |
| recoverymap | Ownership | 10.10 | 9.50 | 21,660.0 | 25.43 | 24.28 | 32,076.0 | 63,084 |
| maptrim | Ordinary | 10.61 | 9.88 | 20,574.0 | 76.34 | 74.70 | 47,782.0 | 1,924,778 |
| maptrim | Stock | 10.69 | 9.89 | 20,140.0 | 76.14 | 74.36 | 47,942.0 | 1,924,778 |
| maptrim | Ownership | 15.55 | 14.58 | 23,082.0 | 27.02 | 25.90 | 33,108.0 | 70,537 |
| framehist | Ordinary | 10.89 | 10.23 | 20,412.0 | 67.27 | 65.86 | 43,988.0 | 1,892,404 |
| framehist | Stock | 10.85 | 10.16 | 19,844.0 | 67.07 | 65.77 | 44,170.0 | 1,892,404 |
| framehist | Ownership | 10.83 | 10.07 | 22,050.0 | 27.06 | 25.73 | 33,274.0 | 116,177 |
| lendbytes | Ordinary | 10.10 | 9.40 | 20,510.0 | 71.40 | 70.06 | 48,048.0 | 1,914,758 |
| lendbytes | Stock | 10.21 | 9.45 | 20,054.0 | 71.79 | 69.96 | 47,908.0 | 1,914,758 |
| lendbytes | Ownership | 10.74 | 9.99 | 22,012.0 | 25.40 | 24.29 | 32,694.0 | 67,665 |
| fieldreturn | Ordinary | 9.76 | 9.09 | 20,262.0 | 69.60 | 67.97 | 43,512.0 | 1,891,931 |
| fieldreturn | Stock | 9.94 | 9.27 | 19,610.0 | 68.97 | 67.60 | 43,344.0 | 1,891,931 |
| fieldreturn | Ownership | 10.60 | 9.88 | 21,930.0 | 25.07 | 23.91 | 32,010.0 | 50,395 |
| nestedborrow | Ordinary | 11.38 | 10.59 | 20,184.0 | 70.05 | 68.54 | 44,082.0 | 1,892,137 |
| nestedborrow | Stock | 11.51 | 10.71 | 19,868.0 | 69.93 | 68.60 | 43,510.0 | 1,892,137 |
| nestedborrow | Ownership | 12.09 | 11.20 | 21,974.0 | 25.43 | 24.21 | 31,380.0 | 42,273 |
| taskmatrix | Ordinary | 10.76 | 10.14 | 20,958.0 | 65.29 | 63.95 | 45,772.0 | 1,910,117 |
| taskmatrix | Stock | 10.85 | 10.18 | 20,838.0 | 65.73 | 64.15 | 45,354.0 | 1,910,117 |
| taskmatrix | Ownership | 12.93 | 12.13 | 22,654.0 | 26.56 | 25.32 | 33,046.0 | 116,321 |
| recordstage | Ordinary | 10.38 | 9.71 | 20,212.0 | 67.65 | 66.07 | 43,474.0 | 1,891,919 |
| recordstage | Stock | 10.33 | 9.62 | 19,818.0 | 67.71 | 66.24 | 43,434.0 | 1,891,919 |
| recordstage | Ownership | 10.34 | 9.54 | 21,696.0 | 25.05 | 23.87 | 31,592.0 | 42,342 |
| sleepresult | Ordinary | 10.53 | 9.90 | 20,744.0 | 73.00 | 71.71 | 49,192.0 | 1,953,185 |
| sleepresult | Stock | 10.49 | 9.86 | 20,090.0 | 72.20 | 70.83 | 49,142.0 | 1,953,185 |
| sleepresult | Ownership | 11.24 | 10.54 | 22,276.0 | 26.95 | 25.73 | 33,300.0 | 121,472 |
| buildtext | Ordinary | 13.25 | 12.49 | 21,430.0 | 71.73 | 70.24 | 47,854.0 | 1,912,107 |
| buildtext | Stock | 13.19 | 12.34 | 21,230.0 | 71.39 | 69.73 | 47,762.0 | 1,912,107 |
| buildtext | Ownership | 14.73 | 13.81 | 23,404.0 | 27.86 | 26.63 | 33,992.0 | 128,760 |
| replace | Ordinary | 8.44 | 7.85 | 19,626.0 | 65.88 | 64.51 | 43,764.0 | 1,891,570 |
| replace | Stock | 8.29 | 7.68 | 18,988.0 | 66.14 | 64.79 | 43,268.0 | 1,891,570 |
| replace | Ownership | 9.45 | 8.74 | 21,764.0 | 24.70 | 23.46 | 32,156.0 | 50,042 |
| guardpair | Ordinary | 11.27 | 10.59 | 20,572.0 | 65.50 | 64.35 | 43,742.0 | 1,892,486 |
| guardpair | Stock | 11.28 | 10.63 | 20,092.0 | 68.04 | 66.87 | 43,364.0 | 1,892,486 |
| guardpair | Ownership | 11.03 | 10.22 | 22,148.0 | 24.55 | 23.50 | 32,124.0 | 50,737 |
| deadlines | Ordinary | 11.51 | 10.75 | 20,804.0 | 74.62 | 73.11 | 49,096.0 | 1,953,093 |
| deadlines | Stock | 11.39 | 10.60 | 20,268.0 | 74.76 | 73.25 | 48,364.0 | 1,953,093 |
| deadlines | Ownership | 11.45 | 10.69 | 22,374.0 | 27.80 | 26.45 | 33,216.0 | 116,760 |
| forwardpipe | Ordinary | 12.53 | 11.65 | 20,526.0 | 70.25 | 68.62 | 43,902.0 | 1,896,994 |
| forwardpipe | Stock | 12.55 | 11.68 | 20,088.0 | 69.14 | 67.49 | 43,346.0 | 1,896,994 |
| forwardpipe | Ownership | 12.72 | 11.80 | 22,440.0 | 28.00 | 26.80 | 33,072.0 | 116,380 |
| parallel4 | Ordinary | 10.69 | 9.88 | 20,108.0 | 68.14 | 66.49 | 43,462.0 | 1,891,939 |
| parallel4 | Stock | 10.86 | 10.06 | 19,624.0 | 68.74 | 67.50 | 43,336.0 | 1,891,939 |
| parallel4 | Ownership | 11.08 | 10.32 | 21,990.0 | 27.71 | 26.43 | 32,654.0 | 116,078 |

The sampler records the anonymous component at the first observed maximum RSS of each compiler and linker run. The other component is that sample's RSS minus its anonymous pages. Anonymous memory includes stacks and allocator pages. Neither component directly measures the Go heap. The two medians can add up to a different number than the median RSS. Counts show how many of the 24 samples contained both counters.

| Workload | Mode | Compiler anonymous KiB | Compiler other KiB | Runs | Linker anonymous KiB | Linker other KiB | Runs |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| listborrow | Ordinary | 3,212.0 | 17,032.0 | 24 | 20,590.0 | 23,028.0 | 24 |
| listborrow | Stock | 3,216.0 | 16,616.0 | 24 | 20,710.0 | 22,880.0 | 24 |
| listborrow | Ownership | 3,402.0 | 18,692.0 | 24 | 15,504.0 | 16,968.0 | 24 |
| splitwork | Ordinary | 3,614.0 | 17,216.0 | 24 | 20,548.0 | 23,066.0 | 24 |
| splitwork | Stock | 3,614.0 | 16,930.0 | 24 | 20,364.0 | 22,948.0 | 24 |
| splitwork | Ownership | 3,616.0 | 18,816.0 | 24 | 15,936.0 | 17,442.0 | 24 |
| guardloop | Ordinary | 3,180.0 | 17,088.0 | 24 | 20,456.0 | 23,034.0 | 24 |
| guardloop | Stock | 3,192.0 | 16,804.0 | 24 | 20,552.0 | 22,896.0 | 24 |
| guardloop | Ownership | 3,196.0 | 18,628.0 | 24 | 15,158.0 | 16,094.0 | 24 |
| retire | Ordinary | 3,348.0 | 17,180.0 | 24 | 20,668.0 | 23,054.0 | 24 |
| retire | Stock | 3,360.0 | 16,990.0 | 24 | 20,548.0 | 22,942.0 | 24 |
| retire | Ownership | 3,454.0 | 18,688.0 | 24 | 15,318.0 | 16,684.0 | 24 |
| defergrowth | Ordinary | 3,392.0 | 17,024.0 | 24 | 20,436.0 | 23,034.0 | 24 |
| defergrowth | Stock | 3,528.0 | 16,930.0 | 24 | 20,442.0 | 22,896.0 | 24 |
| defergrowth | Ownership | 3,566.0 | 18,940.0 | 24 | 15,410.0 | 16,730.0 | 24 |
| viewgrowth | Ordinary | 3,328.0 | 16,964.0 | 24 | 20,636.0 | 23,014.0 | 24 |
| viewgrowth | Stock | 3,300 | 16,552 | 23 | 20,534.0 | 22,882.0 | 24 |
| viewgrowth | Ownership | 3,552.0 | 18,564.0 | 24 | 15,370.0 | 16,712.0 | 24 |
| retain | Ordinary | 3,246.0 | 17,284.0 | 24 | 20,312.0 | 23,042.0 | 24 |
| retain | Stock | 3,282.0 | 16,736.0 | 24 | 21,066.0 | 22,892.0 | 24 |
| retain | Ownership | 3,296.0 | 18,822.0 | 24 | 15,312.0 | 16,688.0 | 24 |
| branchworkers | Ordinary | 3,604.0 | 17,088.0 | 24 | 20,458.0 | 23,060.0 | 24 |
| branchworkers | Stock | 3,602.0 | 16,672.0 | 24 | 20,300.0 | 22,930.0 | 24 |
| branchworkers | Ownership | 3,738.0 | 19,132.0 | 24 | 15,900.0 | 17,396.0 | 24 |
| recoverymap | Ordinary | 3,254.0 | 16,904.0 | 24 | 20,674.0 | 23,030.0 | 24 |
| recoverymap | Stock | 3,258.0 | 16,548.0 | 24 | 20,664.0 | 22,908.0 | 24 |
| recoverymap | Ownership | 3,210.0 | 18,440.0 | 24 | 15,402.0 | 16,676.0 | 24 |
| maptrim | Ordinary | 3,466.0 | 17,068.0 | 24 | 21,822.0 | 26,038.0 | 24 |
| maptrim | Stock | 3,486.0 | 16,652.0 | 24 | 22,078.0 | 25,880.0 | 24 |
| maptrim | Ownership | 4,250.0 | 18,830.0 | 24 | 15,758.0 | 17,338.0 | 24 |
| framehist | Ordinary | 3,252.0 | 17,156.0 | 24 | 21,006.0 | 23,024.0 | 24 |
| framehist | Stock | 3,236.0 | 16,612.0 | 24 | 21,320.0 | 22,894.0 | 24 |
| framehist | Ownership | 3,314.0 | 18,696.0 | 24 | 15,868.0 | 17,448.0 | 24 |
| lendbytes | Ordinary | 3,250.0 | 17,262.0 | 24 | 22,060.0 | 26,040.0 | 24 |
| lendbytes | Stock | 3,260.0 | 16,784.0 | 24 | 22,078.0 | 25,874.0 | 24 |
| lendbytes | Ownership | 3,240.0 | 18,770.0 | 24 | 15,742.0 | 16,982.0 | 24 |
| fieldreturn | Ordinary | 3,104.0 | 17,156.0 | 24 | 20,396.0 | 23,012.0 | 24 |
| fieldreturn | Stock | 3,122.0 | 16,486.0 | 24 | 20,438.0 | 22,908.0 | 24 |
| fieldreturn | Ownership | 3,236.0 | 18,692.0 | 24 | 15,342.0 | 16,664.0 | 24 |
| nestedborrow | Ordinary | 3,264.0 | 16,900.0 | 24 | 21,084.0 | 23,026.0 | 24 |
| nestedborrow | Stock | 3,248.0 | 16,612.0 | 24 | 20,586.0 | 22,852.0 | 24 |
| nestedborrow | Ownership | 3,416.0 | 18,502.0 | 24 | 15,128.0 | 16,196.0 | 24 |
| taskmatrix | Ordinary | 3,578.0 | 17,356.0 | 24 | 21,664.0 | 24,128.0 | 24 |
| taskmatrix | Stock | 3,590.0 | 17,256.0 | 24 | 21,348.0 | 24,012.0 | 24 |
| taskmatrix | Ownership | 3,858.0 | 18,820.0 | 24 | 15,530.0 | 17,494.0 | 24 |
| recordstage | Ordinary | 3,158.0 | 17,022.0 | 24 | 20,456.0 | 23,028.0 | 24 |
| recordstage | Stock | 3,174.0 | 16,642.0 | 24 | 20,534.0 | 22,888.0 | 24 |
| recordstage | Ownership | 3,200.0 | 18,500.0 | 24 | 15,212.0 | 16,306.0 | 24 |
| sleepresult | Ordinary | 3,472.0 | 17,256.0 | 24 | 22,214.0 | 26,926.0 | 24 |
| sleepresult | Stock | 3,434.0 | 16,648.0 | 24 | 22,322.0 | 26,800.0 | 24 |
| sleepresult | Ownership | 3,392.0 | 18,888.0 | 24 | 15,886.0 | 17,406.0 | 24 |
| buildtext | Ordinary | 4,172.0 | 17,256.0 | 24 | 21,838.0 | 26,020.0 | 24 |
| buildtext | Stock | 4,196.0 | 17,060.0 | 24 | 21,900.0 | 25,870.0 | 24 |
| buildtext | Ownership | 4,440.0 | 18,956.0 | 24 | 16,414.0 | 17,600.0 | 24 |
| replace | Ordinary | 2,402.0 | 17,224.0 | 24 | 20,738.0 | 23,002.0 | 24 |
| replace | Stock | 2,374.0 | 16,616.0 | 24 | 20,360.0 | 22,904.0 | 24 |
| replace | Ownership | 3,004.0 | 18,760.0 | 24 | 15,556.0 | 16,676.0 | 24 |
| guardpair | Ordinary | 3,352.0 | 17,220.0 | 24 | 20,730.0 | 23,026.0 | 24 |
| guardpair | Stock | 3,352.0 | 16,740.0 | 24 | 20,470.0 | 22,892.0 | 24 |
| guardpair | Ownership | 3,392.0 | 18,754.0 | 24 | 15,336.0 | 16,834.0 | 24 |
| deadlines | Ordinary | 3,482.0 | 17,320.0 | 24 | 22,150.0 | 26,926.0 | 24 |
| deadlines | Stock | 3,484.0 | 16,776.0 | 24 | 21,562.0 | 26,800.0 | 24 |
| deadlines | Ownership | 3,398.0 | 18,952.0 | 24 | 15,782.0 | 17,460.0 | 24 |
| forwardpipe | Ordinary | 3,434.0 | 17,088.0 | 24 | 20,810.0 | 23,068.0 | 24 |
| forwardpipe | Stock | 3,416.0 | 16,670.0 | 24 | 20,386.0 | 22,934.0 | 24 |
| forwardpipe | Ownership | 3,610.0 | 18,786.0 | 24 | 15,724.0 | 17,418.0 | 24 |
| parallel4 | Ordinary | 3,146.0 | 16,960.0 | 24 | 20,400.0 | 23,018.0 | 24 |
| parallel4 | Stock | 3,140.0 | 16,488.0 | 24 | 20,390.0 | 22,912.0 | 24 |
| parallel4 | Ownership | 3,230.0 | 18,756.0 | 24 | 15,236.0 | 17,406.0 | 24 |

```sh
for w in listborrow splitwork guardloop retire defergrowth viewgrowth retain branchworkers recoverymap maptrim framehist lendbytes fieldreturn nestedborrow taskmatrix recordstage sleepresult buildtext replace guardpair deadlines forwardpipe parallel4
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204 --sampler-cpu 1
done
```

### Resident memory during repeated work on v116

The [sustained benchmark](testdata/bench/steady.py) measures [replacement](testdata/bench/steady/replace.go) in batches of one million operations, [map churn](testdata/bench/steady/churn.go) in batches of 131,072 operations at two working set sizes and [task groups](testdata/bench/steady/workers.go) in batches of 8,192 jobs at two group widths. Each case uses 12 fresh processes per mode and measurement, four warm-up batches and 24 measured batches. Both ordinary builds must match the stock binaries byte for byte. One and four CPUs refer to the process affinity mask and GOMAXPROCS.

Throughput uses the median time for 24 batches. Latency percentiles pool 288 checkpoint intervals and include pipe and scheduling overhead. CPU time covers the entire child process, including startup and warm-up operations. A separate run blocks the child at each checkpoint while the parent reads Linux `smaps_rollup`. RSS is the median of per-process medians. It includes stacks and retained pages. It can miss peaks within a batch.

For each process, fit a line to the 24 resident sizes and report the fitted change over all 23 intervals. The upper limit uses a one-sided 95% sign bound on the median of 12 fitted changes, assuming independent runs. The preselected budget is one 4 KiB page over the measured window. The bound applies to each case separately. A short flat window cannot establish that memory stays bounded indefinitely. The allocation ledger independently checks logical lifetimes.

| Case | CPUs | Mode | Operations/s | CPU ns/op | Batch p50 ms | p95 ms | p99 ms | RSS KiB | Change KiB | Upper KiB | Budget |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| [replace-1](testdata/bench/results/linux-amd64-v116-steady-1.json) | 1 | ordinary | 87,781,531 | 11.35 | 10.845 | 14.029 | 22.413 | 6,462.0 | 20.74 | 93.32 | over |
| [replace-1](testdata/bench/results/linux-amd64-v116-steady-1.json) | 1 | stock | 56,656,647 | 17.45 | 16.821 | 21.134 | 55.430 | 6,416.0 | 8.26 | 21.20 | over |
| [replace-1](testdata/bench/results/linux-amd64-v116-steady-1.json) | 1 | ownership | 131,639,964 | 7.64 | 7.661 | 9.132 | 10.323 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v116-steady-1.json) | 1 | ordinary | 42,609,803 | 24.07 | 3.031 | 3.580 | 5.894 | 1,656.0 | 0.00 | 10.80 | over |
| [churn-256](testdata/bench/results/linux-amd64-v116-steady-1.json) | 1 | stock | 42,393,367 | 24.14 | 3.054 | 3.620 | 6.409 | 1,658.0 | 0.00 | 5.04 | over |
| [churn-256](testdata/bench/results/linux-amd64-v116-steady-1.json) | 1 | ownership | 65,459,118 | 15.22 | 1.964 | 2.395 | 3.469 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v116-steady-1.json) | 1 | ordinary | 32,667,137 | 32.45 | 3.855 | 6.037 | 6.906 | 1,936.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v116-steady-1.json) | 1 | stock | 33,881,906 | 30.65 | 3.761 | 5.678 | 7.827 | 1,936.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v116-steady-1.json) | 1 | ownership | 44,546,688 | 23.20 | 2.857 | 5.567 | 9.528 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v116-steady-1.json) | 1 | ordinary | 4,591,891 | 228.26 | 1.680 | 3.283 | 4.712 | 6,198.0 | 1427.76 | 1874.44 | over |
| [workers-8](testdata/bench/results/linux-amd64-v116-steady-1.json) | 1 | stock | 4,555,385 | 233.29 | 1.751 | 3.377 | 4.088 | 6,202.0 | 1661.80 | 1879.72 | over |
| [workers-8](testdata/bench/results/linux-amd64-v116-steady-1.json) | 1 | ownership | 8,034,786 | 122.90 | 0.936 | 1.913 | 3.873 | 120.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v116-steady-1.json) | 1 | ordinary | 5,200,782 | 203.92 | 1.481 | 2.428 | 3.945 | 6,409.0 | 1397.60 | 1472.72 | over |
| [workers-128](testdata/bench/results/linux-amd64-v116-steady-1.json) | 1 | stock | 4,548,262 | 223.71 | 1.575 | 3.192 | 5.808 | 6,422.0 | 1487.12 | 1835.20 | over |
| [workers-128](testdata/bench/results/linux-amd64-v116-steady-1.json) | 1 | ownership | 9,102,494 | 109.55 | 0.818 | 1.682 | 9.005 | 236.0 | 0.00 | 0.00 | pass |
| [replace-1](testdata/bench/results/linux-amd64-v116-steady-4.json) | 4 | ordinary | 86,435,721 | 13.05 | 10.974 | 18.618 | 24.100 | 6,984.0 | 82.74 | 258.52 | over |
| [replace-1](testdata/bench/results/linux-amd64-v116-steady-4.json) | 4 | stock | 82,910,327 | 13.88 | 11.051 | 19.427 | 36.871 | 7,103.0 | 99.74 | 205.36 | over |
| [replace-1](testdata/bench/results/linux-amd64-v116-steady-4.json) | 4 | ownership | 125,590,463 | 8.00 | 7.526 | 10.779 | 15.406 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v116-steady-4.json) | 4 | ordinary | 42,114,705 | 24.83 | 3.033 | 3.829 | 4.998 | 1,790.0 | 4.76 | 5.76 | over |
| [churn-256](testdata/bench/results/linux-amd64-v116-steady-4.json) | 4 | stock | 42,518,049 | 24.33 | 3.031 | 3.675 | 5.842 | 1,794.0 | 0.00 | 5.72 | over |
| [churn-256](testdata/bench/results/linux-amd64-v116-steady-4.json) | 4 | ownership | 65,882,350 | 15.24 | 1.937 | 2.345 | 2.945 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v116-steady-4.json) | 4 | ordinary | 31,487,376 | 32.26 | 4.027 | 6.034 | 9.210 | 2,078.0 | 6.82 | 8.60 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v116-steady-4.json) | 4 | stock | 31,631,552 | 32.91 | 3.953 | 5.286 | 7.439 | 2,083.0 | 2.48 | 8.32 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v116-steady-4.json) | 4 | ownership | 37,597,575 | 26.63 | 3.172 | 5.775 | 8.164 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v116-steady-4.json) | 4 | ordinary | 3,263,431 | 422.99 | 2.464 | 3.539 | 5.061 | 6,945.0 | 1804.44 | 2053.40 | over |
| [workers-8](testdata/bench/results/linux-amd64-v116-steady-4.json) | 4 | stock | 3,164,670 | 410.16 | 2.622 | 3.628 | 6.003 | 6,975.0 | 1648.14 | 2014.84 | over |
| [workers-8](testdata/bench/results/linux-amd64-v116-steady-4.json) | 4 | ownership | 8,955,469 | 112.17 | 0.867 | 1.238 | 1.640 | 120.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v116-steady-4.json) | 4 | ordinary | 4,224,863 | 335.17 | 1.796 | 3.343 | 7.636 | 7,369.0 | 1681.70 | 2079.36 | over |
| [workers-128](testdata/bench/results/linux-amd64-v116-steady-4.json) | 4 | stock | 4,228,092 | 331.35 | 1.857 | 2.997 | 4.668 | 7,325.0 | 1700.54 | 1761.72 | over |
| [workers-128](testdata/bench/results/linux-amd64-v116-steady-4.json) | 4 | ownership | 9,179,110 | 110.10 | 0.828 | 1.174 | 1.813 | 236.0 | 0.00 | 0.00 | pass |

All ten v116 ownership cases met the 4 KiB growth budget. Each measured upper bound was zero. Median resident memory ranged from 40 to 236 KiB. Both ordinary builds met the budget only in churn-4096 on one CPU. Exceeding the budget alone does not establish a leak.

Compared with the ordinary fork, ownership throughput rose by 19.4% to 174.4% and CPU time per operation fell by 17.5% to 73.5%. Batch p99 latency fell in eight cases. On one CPU it rose from 6.906 to 9.528 ms for churn-4096 and from 3.945 to 9.005 ms for workers-128.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
```

### Matched ordinary compiler builds on v116

The distribution compiler and a locally bootstrapped compiler can differ in build settings. This [separate comparison](testdata/bench/ordinary.py) builds both compilers with the official Go 1.27.5 tools and the same flags. Both compile each workload without ownership, using the same source path, imports and command line. All 25 pairs of object files matched byte for byte. The [raw results](testdata/bench/results/linux-amd64-v116-ordinary.json) include the compiler and object hashes.

Each workload has 48 alternating pairs per measurement. Timing, peak RSS and compiler mappings use separate runs. The table compares the fork median with the stock median for each workload. Time changes are relative to stock. Memory changes are differences in KiB. Positive changes indicate higher cost. Each workload has equal weight.

| Measure | Minimum | Median | Maximum | Higher in fork out of 25 |
| --- | ---: | ---: | ---: | ---: |
| Elapsed time (%) | -7.76 | -1.29 | +3.10 | 10 |
| CPU time (%) | -7.31 | -0.75 | +2.96 | 9 |
| Peak RSS (KiB) | +50.00 | +336.00 | +540.00 | 25 |
| Anonymous at peak (KiB) | -112.00 | -4.00 | +24.00 | 9 |
| Other at peak (KiB) | +40.00 | +356.00 | +552.00 | 25 |
| Executable mapping (KiB) | -100.00 | +28.00 | +92.00 | 15 |
| Writable mapping (KiB) | -76.00 | -72.00 | -70.00 | 0 |
| Read-only mapping (KiB) | +84.00 | +404.00 | +628.00 | 25 |

The fork used more peak RSS for all 25 ordinary compiler inputs. The median increase was 336 KiB across the 25 workloads. Anonymous memory at peak fell by 4 KiB at the median. In separate mapping samples, read-only pages rose by 404 KiB, executable pages rose by 28 KiB and writable pages fell by 72 KiB at the median. These numbers come from separate runs and need not add up to the change in peak RSS.

Elapsed time fell by 1.29% and CPU time fell by 0.75% at the median across workloads. Ten workloads took longer to compile and nine used more CPU time. The ordinary compiler memory increase remains a release issue.

The sampler takes anonymous and other RSS from the same peak sample. It reads the compiler's own file mappings separately from Linux smaps, subtracts anonymous pages and reports the sample with the largest sum across mapping types. These samples can miss short peaks. The mapping measurements exclude dependencies and cannot be added to the peak measurements. This experiment covers direct compiler invocations. It cannot establish the cost of a full application build or rule out regressions on other inputs.

Run from the fork root with `GOROOT_BOOTSTRAP` pointing to the official release. Choose two available CPUs for the compiler and sampler.

```bash
set -eu
stock=$GOROOT_BOOTSTRAP
scratch=$(mktemp -d)
export GOMAXPROCS=2 GOAMD64=v1 CGO_ENABLED=0 GOTOOLCHAIN=local GOFLAGS=-buildvcs=false GOPROXY=off
export GOCACHE="$scratch/cache"
mkdir "$scratch/fork"
for path in bin pkg lib VERSION
do
    ln -s "$stock/$path" "$scratch/fork/$path"
done
ln -s "$PWD/src" "$scratch/fork/src"
for tree in stock fork
do
    root=$stock
    if test "$tree" = fork
    then
        root="$scratch/fork"
    fi
    (cd "$root/src" && GOROOT="$root" "$stock/bin/go" build -trimpath -gcflags='cmd/...=-dwarf=false' -o "$scratch/$tree.tool" cmd/compile)
done
unset GOROOT
cd src/cmd/compile/internal/ownership/testdata/bench
GOMAXPROCS=1 taskset -c 4 python3 ordinary.py "$stock/bin/go" "$scratch/stock.tool" "$scratch/fork.tool" --samples 48 --sampler-cpu 1 {launchbatch,seedhist,listborrow,splitwork,guardloop,retire,defergrowth,viewgrowth,retain,branchworkers,recoverymap,maptrim,framehist,lendbytes,fieldreturn,nestedborrow,taskmatrix,recordstage,sleepresult,buildtext,replace,guardpair,deadlines,forwardpipe,parallel4}/main.go
```

### Whole process and build costs on v116

The [four page workload](testdata/bench/launchbatch/main.go) has four workers. Each performs 1,048,576 updates in a private 16 KiB page, then transfers it back to main. Two pages start with data, the other two start empty. Main checks the final value at every position.

The [histogram workload](testdata/bench/seedhist/main.go) launches 64 workers from a loop. Each receives its own index and storage, counts 65,536 samples and sends a histogram to main. Main checks every bin and verifies that every worker reported exactly once.

The [list workload](testdata/bench/listborrow/main.go) builds a chain of 262,144 nodes with an imported generic constructor. It updates each payload through an alias, checks it during removal and counts nodes processed.

The [split workload](testdata/bench/splitwork/main.go) launches 128 parents with two children each. The parent changes a bound between launches. Each child transfers one owned pointer after a barrier. The receiver checks all 256 identities.

The [loop workload](testdata/bench/guardloop/main.go) runs 262,144 scans. Half recover from a failure on one of four calls. The rest finish normally, including the case where the length test skips the failing call.

The [retirement workload](testdata/bench/retire/main.go) replaces a child record and deletes a map entry. Each of the two old payloads may be read again during return. Every four operations cover all combinations of deferred reads.

The [deferred slice workload](testdata/bench/defergrowth/main.go) grows through three arrays and varies which earlier arrays have a deferred reader. The [view workload](testdata/bench/viewgrowth/main.go) instead keeps two windows on the first array and one on the second. It checks which readers observe a write after the final growth.

The [deferred read workload](testdata/bench/retain/main.go) replaces a pointer one million times. Two deferred calls check the values saved before and halfway through the loop. The [conditional launch workload](testdata/bench/branchworkers/main.go) starts 192 parents. Each starts a child and half start a second child. Each of the 288 children allocates a distinct payload, waits at a barrier and transfers the pointer to main. Throughput counts completed transfers.

The [recovery map workload](testdata/bench/recoverymap/main.go) registers a handler, adds 4,096 entries, then raises one panic. The handler recovers, checks every entry and clears the map. The reported rate counts entries checked.

The [byte reader](testdata/bench/lendbytes/main.go) sums all 4,096 bytes of an owned string once per operation. The string is built once for 32,768 calls. The allocation ledger checks that the calls need no extra heap storage.

The [worker histogram](testdata/bench/framehist/main.go) allocates a fresh 256-entry table per batch. An operation comprises 16 input exchanges, counting equal pairs and one result exchange. The [ledger](ledger_linux_amd64_test.go) checks that the worker releases each table before acquiring the next.

The [normalization workload](testdata/bench/maptrim/main.go) repairs malformed UTF-8, trims with a stateful predicate and maps the remaining runes. One operation covers all three calls and checks their results. The ledger records three allocations per iteration, at most two live at once.

The [field return workload](testdata/bench/fieldreturn/main.go) calls two functions that borrow different array elements from a 16 KiB owner. Each of the million iterations updates both totals through the returned pointers.

The [nested borrow workload](testdata/bench/nestedborrow/main.go) makes a million calls. Each call borrows array elements in a loop, updates two counters through methods and selects a counter by branch. The [task matrix workload](testdata/bench/taskmatrix/main.go) computes 4,097 results from two rows of a heap allocation and one stack element. Workers receive the selected scalar values. Each result counts as one iteration.

The [staging workload](testdata/bench/recordstage/main.go) runs 262,144 parallel assignments with nested records, fresh literals and repeated destinations. The [sleep workload](testdata/bench/sleepresult/main.go) forwards two results through 64 recursive calls for each of 2,048 waits. The [text workload](testdata/bench/buildtext/main.go) builds 131,072 labels and checks that each snapshot survives a reset and overwrite. The [replacement workload](testdata/bench/replace/main.go) measures one million owner replacements on a single thread.

The [acquisition workload](testdata/bench/guardpair/main.go) counts calls that replace two owners. Each round includes a successful replacement and a failure at each of the two acquisitions.

The [deadline workload](testdata/bench/deadlines/main.go) counts 4,096 sleeps and channel transfers across 64 workers. Each worker requests one to seven microseconds. The receiver checks each worker's sequence independently of the order in which timers expire. The elapsed time includes kernel wakeups and scheduler delays.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. After each spawn the sampler moves to CPU 1 while the child stays on CPU 4. Earlier runs with both processes pinned to the same CPU could observe only the launch of a short workload. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [launchbatch](testdata/bench/results/linux-amd64-v116-launchbatch.json) | Ordinary | 4.54 (4.462–4.622) | 6.49 | 14.13 | 4.22 | 89.8 | 1,744.0 (24/24) | 923,026,109 | 13.57 |
| [launchbatch](testdata/bench/results/linux-amd64-v116-launchbatch.json) | Stock | 4.50 (4.417–4.585) | 6.53 | 7.96 | 4.18 | 91.4 | 1,744.0 (24/24) | 932,659,277 | 13.78 |
| [launchbatch](testdata/bench/results/linux-amd64-v116-launchbatch.json) | Ownership | 3.71 (3.647–3.773) | 5.39 | 6.65 | 3.48 | 92.5 | 212.0 (24/24) | 1,129,441,770 | 14.53 |
| [seedhist](testdata/bench/results/linux-amd64-v116-seedhist.json) | Ordinary | 4.70 (4.619–4.794) | 7.26 | 10.18 | 4.35 | 92.3 | 1,988.0 (24/24) | 892,535,094 | 11.49 |
| [seedhist](testdata/bench/results/linux-amd64-v116-seedhist.json) | Stock | 4.58 (4.530–4.647) | 6.70 | 7.81 | 4.26 | 92.4 | 1,988.0 (24/24) | 914,826,031 | 11.48 |
| [seedhist](testdata/bench/results/linux-amd64-v116-seedhist.json) | Ownership | 3.32 (3.277–3.368) | 4.42 | 7.35 | 3.11 | 92.0 | 962.0 (24/24) | 1,265,190,346 | 12.52 |
| [listborrow](testdata/bench/results/linux-amd64-v116-listborrow.json) | Ordinary | 8.58 (8.390–8.761) | 11.57 | 16.66 | 8.08 | 94.2 | 6,036.0 (24/24) | 30,536,553 | 10.88 |
| [listborrow](testdata/bench/results/linux-amd64-v116-listborrow.json) | Stock | 8.66 (8.529–8.809) | 11.52 | 17.32 | 8.17 | 92.0 | 6,040.0 (24/24) | 30,261,824 | 11.27 |
| [listborrow](testdata/bench/results/linux-amd64-v116-listborrow.json) | Ownership | 1.36 (1.333–1.392) | 1.87 | 2.28 | 1.14 | 84.5 | 2,152.0 (24/24) | 193,147,048 | 12.23 |
| [splitwork](testdata/bench/results/linux-amd64-v116-splitwork.json) | Ordinary | 1.73 (1.695–1.752) | 2.69 | 5.26 | 1.40 | 82.2 | 2,388.0 (24/24) | 148,112 | 13.63 |
| [splitwork](testdata/bench/results/linux-amd64-v116-splitwork.json) | Stock | 1.70 (1.655–1.739) | 2.90 | 4.60 | 1.39 | 81.7 | 2,390.0 (24/24) | 150,876 | 13.43 |
| [splitwork](testdata/bench/results/linux-amd64-v116-splitwork.json) | Ownership | 2.03 (1.975–2.077) | 3.17 | 5.21 | 1.80 | 90.1 | 1,868.0 (24/24) | 126,223 | 13.57 |
| [guardloop](testdata/bench/results/linux-amd64-v116-guardloop.json) | Ordinary | 30.53 (30.134–31.183) | 40.33 | 49.22 | 30.01 | 98.0 | 1,660.0 (24/24) | 8,587,135 | 11.61 |
| [guardloop](testdata/bench/results/linux-amd64-v116-guardloop.json) | Stock | 30.47 (30.056–30.970) | 40.05 | 59.74 | 29.96 | 98.3 | 1,660.0 (24/24) | 8,603,439 | 11.62 |
| [guardloop](testdata/bench/results/linux-amd64-v116-guardloop.json) | Ownership | 2.71 (2.670–2.754) | 4.42 | 5.59 | 2.47 | 91.7 | 20.0 (24/24) | 96,728,641 | 11.48 |
| [retire](testdata/bench/results/linux-amd64-v116-retire.json) | Ordinary | 13.51 (13.123–13.750) | 17.07 | 26.04 | 12.97 | 95.8 | 5,380.0 (24/24) | 9,701,241 | 13.08 |
| [retire](testdata/bench/results/linux-amd64-v116-retire.json) | Stock | 13.56 (13.294–13.901) | 19.44 | 31.53 | 13.03 | 92.2 | 5,376.0 (24/24) | 9,665,525 | 12.78 |
| [retire](testdata/bench/results/linux-amd64-v116-retire.json) | Ownership | 3.78 (3.736–3.874) | 5.37 | 11.39 | 3.55 | 88.5 | 24.0 (24/24) | 34,649,709 | 12.13 |
| [defergrowth](testdata/bench/results/linux-amd64-v116-defergrowth.json) | Ordinary | 10.96 (10.841–11.384) | 16.61 | 19.82 | 10.45 | 94.5 | 6,454.0 (24/24) | 5,979,097 | 13.55 |
| [defergrowth](testdata/bench/results/linux-amd64-v116-defergrowth.json) | Stock | 10.99 (10.823–11.424) | 15.85 | 19.74 | 10.47 | 93.4 | 6,440.0 (24/24) | 5,963,218 | 13.76 |
| [defergrowth](testdata/bench/results/linux-amd64-v116-defergrowth.json) | Ownership | 6.14 (6.064–6.299) | 8.92 | 11.08 | 5.92 | 93.7 | 36.0 (24/24) | 10,677,628 | 13.26 |
| [viewgrowth](testdata/bench/results/linux-amd64-v116-viewgrowth.json) | Ordinary | 9.84 (9.716–10.042) | 13.15 | 14.81 | 9.35 | 94.7 | 6,566.0 (24/24) | 6,657,165 | 10.90 |
| [viewgrowth](testdata/bench/results/linux-amd64-v116-viewgrowth.json) | Stock | 9.93 (9.754–10.116) | 13.35 | 16.97 | 9.42 | 94.3 | 6,588.0 (24/24) | 6,601,525 | 10.79 |
| [viewgrowth](testdata/bench/results/linux-amd64-v116-viewgrowth.json) | Ownership | 5.41 (5.342–5.504) | 7.70 | 9.12 | 5.20 | 95.9 | 36.0 (24/24) | 12,123,993 | 11.56 |
| [retain](testdata/bench/results/linux-amd64-v116-retain.json) | Ordinary | 11.98 (11.808–12.122) | 15.44 | 19.19 | 11.46 | 96.1 | 6,104 (23/24) | 83,443,890 | 11.35 |
| [retain](testdata/bench/results/linux-amd64-v116-retain.json) | Stock | 12.00 (11.879–12.143) | 15.21 | 35.44 | 11.52 | 93.1 | 6,158.0 (24/24) | 83,328,851 | 11.42 |
| [retain](testdata/bench/results/linux-amd64-v116-retain.json) | Ownership | 8.22 (8.123–8.309) | 11.22 | 19.86 | 7.99 | 92.0 | 24.0 (24/24) | 121,599,826 | 11.09 |
| [branchworkers](testdata/bench/results/linux-amd64-v116-branchworkers.json) | Ordinary | 1.73 (1.696–1.768) | 2.49 | 4.33 | 1.42 | 78.3 | 2,480.0 (24/24) | 166,712 | 12.69 |
| [branchworkers](testdata/bench/results/linux-amd64-v116-branchworkers.json) | Stock | 1.72 (1.701–1.773) | 2.26 | 3.23 | 1.42 | 83.2 | 2,480.0 (24/24) | 167,119 | 12.70 |
| [branchworkers](testdata/bench/results/linux-amd64-v116-branchworkers.json) | Ownership | 1.99 (1.935–2.033) | 2.64 | 3.93 | 1.78 | 89.6 | 1,816.0 (24/24) | 144,603 | 13.20 |
| [recoverymap](testdata/bench/results/linux-amd64-v116-recoverymap.json) | Ordinary | 1.53 (1.486–1.562) | 2.22 | 4.37 | 1.24 | 81.6 | 1,988.0 (24/24) | 2,679,290 | 10.74 |
| [recoverymap](testdata/bench/results/linux-amd64-v116-recoverymap.json) | Stock | 1.52 (1.487–1.538) | 2.05 | 3.55 | 1.23 | 81.2 | 1,988 (23/24) | 2,696,744 | 10.73 |
| [recoverymap](testdata/bench/results/linux-amd64-v116-recoverymap.json) | Ownership | 0.61 (0.597–0.616) | 0.86 | 1.68 | 0.41 | 68.3 | 188 (23/24) | 6,750,999 | 10.14 |
| [maptrim](testdata/bench/results/linux-amd64-v116-maptrim.json) | Ordinary | 8.87 (8.776–9.009) | 10.87 | 17.97 | 8.49 | 95.3 | 3,288.0 (24/24) | 7,389,922 | 10.74 |
| [maptrim](testdata/bench/results/linux-amd64-v116-maptrim.json) | Stock | 8.89 (8.820–8.963) | 11.82 | 19.68 | 8.48 | 94.1 | 3,284.0 (24/24) | 7,370,546 | 10.48 |
| [maptrim](testdata/bench/results/linux-amd64-v116-maptrim.json) | Ownership | 6.42 (6.367–6.484) | 8.10 | 10.16 | 6.20 | 96.3 | 44.0 (24/24) | 10,207,251 | 15.59 |
| [framehist](testdata/bench/results/linux-amd64-v116-framehist.json) | Ordinary | 15.48 (15.245–15.687) | 20.09 | 30.38 | 14.93 | 93.7 | 6,462.0 (24/24) | 529,222 | 11.20 |
| [framehist](testdata/bench/results/linux-amd64-v116-framehist.json) | Stock | 15.14 (14.952–15.298) | 18.46 | 26.26 | 14.62 | 96.3 | 6,378.0 (24/24) | 541,156 | 10.94 |
| [framehist](testdata/bench/results/linux-amd64-v116-framehist.json) | Ownership | 8.28 (8.208–8.371) | 10.21 | 11.37 | 8.07 | 94.6 | 104.0 (24/24) | 989,860 | 10.86 |
| [lendbytes](testdata/bench/results/linux-amd64-v116-lendbytes.json) | Ordinary | 52.88 (52.042–53.594) | 65.43 | 86.05 | 52.24 | 97.7 | 1,708.0 (24/24) | 619,652 | 10.64 |
| [lendbytes](testdata/bench/results/linux-amd64-v116-lendbytes.json) | Stock | 52.49 (51.639–53.354) | 64.06 | 109.50 | 51.97 | 97.4 | 1,708.0 (24/24) | 624,325 | 10.64 |
| [lendbytes](testdata/bench/results/linux-amd64-v116-lendbytes.json) | Ownership | 50.34 (49.482–51.008) | 61.03 | 87.67 | 49.83 | 98.7 | 48.0 (24/24) | 650,963 | 11.44 |
| [fieldreturn](testdata/bench/results/linux-amd64-v116-fieldreturn.json) | Ordinary | 6.29 (6.239–6.368) | 8.11 | 9.88 | 5.94 | 94.4 | 1,664.0 (24/24) | 158,986,998 | 10.43 |
| [fieldreturn](testdata/bench/results/linux-amd64-v116-fieldreturn.json) | Stock | 6.35 (6.265–6.434) | 8.31 | 9.50 | 6.02 | 94.7 | 1,664.0 (24/24) | 157,409,047 | 10.22 |
| [fieldreturn](testdata/bench/results/linux-amd64-v116-fieldreturn.json) | Ownership | 4.51 (4.453–4.558) | 6.01 | 6.87 | 4.27 | 95.1 | 28.0 (24/24) | 221,956,147 | 11.08 |
| [nestedborrow](testdata/bench/results/linux-amd64-v116-nestedborrow.json) | Ordinary | 7.59 (7.495–7.704) | 10.09 | 12.34 | 7.23 | 92.6 | 1,656.0 (24/24) | 131,782,986 | 11.92 |
| [nestedborrow](testdata/bench/results/linux-amd64-v116-nestedborrow.json) | Stock | 7.62 (7.500–7.724) | 11.46 | 16.47 | 7.22 | 90.5 | 1,656.0 (24/24) | 131,153,260 | 11.82 |
| [nestedborrow](testdata/bench/results/linux-amd64-v116-nestedborrow.json) | Ownership | 6.10 (6.055–6.231) | 8.85 | 17.85 | 5.89 | 96.5 | 20.0 (24/24) | 163,895,293 | 12.41 |
| [taskmatrix](testdata/bench/results/linux-amd64-v116-taskmatrix.json) | Ordinary | 6.86 (6.782–6.981) | 10.57 | 19.38 | 6.30 | 86.7 | 12,552.0 (24/24) | 597,409 | 10.91 |
| [taskmatrix](testdata/bench/results/linux-amd64-v116-taskmatrix.json) | Stock | 6.88 (6.771–6.970) | 8.88 | 9.78 | 6.30 | 92.0 | 12,552.0 (24/24) | 595,869 | 10.88 |
| [taskmatrix](testdata/bench/results/linux-amd64-v116-taskmatrix.json) | Ownership | 0.83 (0.814–0.856) | 1.12 | 1.41 | 0.64 | 77.3 | 268.0 (24/24) | 4,938,403 | 13.04 |
| [recordstage](testdata/bench/results/linux-amd64-v116-recordstage.json) | Ordinary | 13.20 (12.998–13.446) | 17.57 | 25.12 | 12.69 | 95.8 | 6,498.0 (24/24) | 19,864,044 | 10.19 |
| [recordstage](testdata/bench/results/linux-amd64-v116-recordstage.json) | Stock | 13.27 (13.149–13.451) | 16.99 | 27.11 | 12.76 | 95.7 | 6,434.0 (24/24) | 19,756,187 | 10.19 |
| [recordstage](testdata/bench/results/linux-amd64-v116-recordstage.json) | Ownership | 0.81 (0.802–0.823) | 1.10 | 1.66 | 0.62 | 78.1 | 20.0 (24/24) | 323,629,976 | 10.05 |
| [sleepresult](testdata/bench/results/linux-amd64-v116-sleepresult.json) | Ordinary | 2.72 (2.675–2.748) | 3.72 | 4.63 | 2.42 | 89.4 | 1,796.0 (24/24) | 754,204 | 10.80 |
| [sleepresult](testdata/bench/results/linux-amd64-v116-sleepresult.json) | Stock | 2.68 (2.647–2.714) | 4.27 | 6.42 | 2.39 | 89.9 | 1,796.0 (24/24) | 762,877 | 10.82 |
| [sleepresult](testdata/bench/results/linux-amd64-v116-sleepresult.json) | Ownership | 2.13 (2.099–2.150) | 2.55 | 3.58 | 1.93 | 90.3 | 416.0 (24/24) | 963,194 | 11.47 |
| [buildtext](testdata/bench/results/linux-amd64-v116-buildtext.json) | Ordinary | 10.82 (10.724–10.974) | 13.84 | 23.20 | 10.35 | 95.0 | 5,884.0 (24/24) | 12,110,570 | 13.74 |
| [buildtext](testdata/bench/results/linux-amd64-v116-buildtext.json) | Stock | 10.85 (10.707–11.036) | 13.87 | 18.45 | 10.35 | 93.4 | 5,884.0 (24/24) | 12,081,112 | 13.74 |
| [buildtext](testdata/bench/results/linux-amd64-v116-buildtext.json) | Ownership | 3.55 (3.490–3.597) | 4.42 | 5.64 | 3.31 | 94.0 | 260.0 (24/24) | 36,936,678 | 15.06 |
| [replace](testdata/bench/results/linux-amd64-v116-replace.json) | Ordinary | 11.80 (11.694–11.987) | 15.33 | 20.37 | 11.31 | 94.4 | 6,116.0 (24/24) | 84,716,801 | 8.50 |
| [replace](testdata/bench/results/linux-amd64-v116-replace.json) | Stock | 11.72 (11.599–11.910) | 14.27 | 17.27 | 11.26 | 95.5 | 6,028.0 (24/24) | 85,309,845 | 8.37 |
| [replace](testdata/bench/results/linux-amd64-v116-replace.json) | Ownership | 7.38 (7.310–7.471) | 9.68 | 12.68 | 7.18 | 96.0 | 24.0 (24/24) | 135,535,395 | 9.38 |
| [guardpair](testdata/bench/results/linux-amd64-v116-guardpair.json) | Ordinary | 11.94 (11.809–12.069) | 15.40 | 18.64 | 11.57 | 93.0 | 3,106.0 (24/24) | 4,117,327 | 11.67 |
| [guardpair](testdata/bench/results/linux-amd64-v116-guardpair.json) | Stock | 11.86 (11.725–12.078) | 14.79 | 16.53 | 11.46 | 96.6 | 3,104.0 (24/24) | 4,145,089 | 11.68 |
| [guardpair](testdata/bench/results/linux-amd64-v116-guardpair.json) | Ownership | 1.67 (1.648–1.698) | 2.09 | 3.23 | 1.47 | 87.9 | 24.0 (24/24) | 29,444,563 | 11.45 |
| [deadlines](testdata/bench/results/linux-amd64-v116-deadlines.json) | Ordinary | 10.30 (9.997–10.518) | 13.63 | 16.82 | 3.25 | 31.7 | 1,820.0 (24/24) | 397,572 | 11.41 |
| [deadlines](testdata/bench/results/linux-amd64-v116-deadlines.json) | Stock | 10.47 (10.009–10.745) | 13.79 | 15.30 | 3.29 | 32.1 | 1,820.0 (24/24) | 391,387 | 11.36 |
| [deadlines](testdata/bench/results/linux-amd64-v116-deadlines.json) | Ownership | 2.86 (2.812–2.908) | 3.51 | 4.23 | 2.51 | 88.3 | 472.0 (24/24) | 1,433,409 | 11.40 |
| [forwardpipe](testdata/bench/results/linux-amd64-v116-forwardpipe.json) | Ordinary | 11.74 (11.520–11.883) | 14.28 | 20.90 | 11.34 | 94.7 | 2,742.0 (24/24) | 2,790,231 | 11.97 |
| [forwardpipe](testdata/bench/results/linux-amd64-v116-forwardpipe.json) | Stock | 11.66 (11.583–11.875) | 14.91 | 21.04 | 11.30 | 94.9 | 2,740.0 (24/24) | 2,810,783 | 12.12 |
| [forwardpipe](testdata/bench/results/linux-amd64-v116-forwardpipe.json) | Ownership | 6.55 (6.472–6.609) | 8.04 | 10.35 | 6.33 | 96.8 | 124.0 (24/24) | 5,002,299 | 12.23 |
| [parallel4](testdata/bench/results/linux-amd64-v116-parallel4.json) | Ordinary | 41.88 (41.215–42.265) | 50.65 | 53.75 | 41.33 | 98.1 | 1,672.0 (24/24) | 1,528,145,071 | 11.29 |
| [parallel4](testdata/bench/results/linux-amd64-v116-parallel4.json) | Stock | 41.95 (41.427–42.477) | 52.28 | 90.06 | 41.39 | 96.4 | 1,676.0 (24/24) | 1,525,496,287 | 11.28 |
| [parallel4](testdata/bench/results/linux-amd64-v116-parallel4.json) | Ownership | 20.19 (19.948–20.466) | 24.57 | 66.73 | 19.87 | 95.5 | 128.0 (24/24) | 3,170,169,888 | 11.58 |

Across the 25 v116 workloads, ownership mode used less median CPU time and elapsed time than the ordinary fork in 23. All 25 had lower sampled median peak RSS. The sampler observed at least 23 of the 24 runs in every mode. These measurements include startup on one CPU.

Both nested worker groups took longer. Median elapsed time rose from 1.73 to 2.03 ms for splitwork and from 1.73 to 1.99 ms for branchworkers. Four workloads had higher p99 latency. These were retain (19.19 to 19.86 ms), lendbytes (86.05 to 87.67 ms), nestedborrow (12.34 to 17.85 ms) and parallel4 (53.75 to 66.73 ms).

Ownership mode took longer to compile the main package in 15 workloads. The largest relative increase was maptrim, from 10.74 to 15.59 ms. All 25 checked binaries were smaller and linked faster.

With ownership disabled, all 25 executables matched stock Go 1.27.5 byte for byte. Across the workloads, the median relative change in compile time was +0.1% and the median relative change in compiler peak RSS was +3.3%. The [matched compiler comparison](#matched-ordinary-compiler-builds-on-v116) examines the memory cost separately.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| launchbatch | Ordinary | 13.57 | 12.69 | 20,960.0 | 72.21 | 70.88 | 43,740.0 | 1,896,632 |
| launchbatch | Stock | 13.78 | 12.88 | 20,212.0 | 72.62 | 70.95 | 43,438.0 | 1,896,632 |
| launchbatch | Ownership | 14.53 | 13.62 | 23,496.0 | 29.31 | 27.89 | 33,486.0 | 121,144 |
| seedhist | Ordinary | 11.49 | 10.74 | 20,612.0 | 72.51 | 71.21 | 43,476.0 | 1,892,317 |
| seedhist | Stock | 11.48 | 10.65 | 19,946.0 | 72.77 | 71.10 | 43,352.0 | 1,892,317 |
| seedhist | Ownership | 12.52 | 11.69 | 22,580.0 | 28.77 | 27.33 | 33,324.0 | 116,570 |
| listborrow | Ordinary | 10.88 | 10.14 | 20,450.0 | 74.28 | 72.94 | 43,338.0 | 1,892,748 |
| listborrow | Stock | 11.27 | 10.43 | 19,822.0 | 73.37 | 71.98 | 43,324.0 | 1,892,748 |
| listborrow | Ownership | 12.23 | 11.29 | 22,366.0 | 27.81 | 26.49 | 32,720.0 | 61,700 |
| splitwork | Ordinary | 13.63 | 12.68 | 21,138.0 | 76.59 | 74.96 | 43,514.0 | 1,896,973 |
| splitwork | Stock | 13.43 | 12.60 | 20,506.0 | 76.94 | 75.08 | 43,394.0 | 1,896,973 |
| splitwork | Ownership | 13.57 | 12.61 | 22,802.0 | 30.33 | 28.99 | 33,470.0 | 122,763 |
| guardloop | Ordinary | 11.61 | 10.78 | 20,648 | 74.70 | 73.44 | 43,456.0 | 1,891,802 |
| guardloop | Stock | 11.62 | 10.74 | 19,996.0 | 75.06 | 73.63 | 43,178.0 | 1,891,802 |
| guardloop | Ownership | 11.48 | 10.53 | 22,200.0 | 26.88 | 25.62 | 30,916.0 | 42,233 |
| retire | Ordinary | 13.08 | 12.21 | 20,730.0 | 75.05 | 73.22 | 43,592.0 | 1,903,678 |
| retire | Stock | 12.78 | 11.94 | 20,320.0 | 76.66 | 75.06 | 43,326.0 | 1,903,678 |
| retire | Ownership | 12.13 | 11.21 | 22,334.0 | 27.92 | 26.62 | 32,066.0 | 50,386 |
| defergrowth | Ordinary | 13.55 | 12.60 | 20,604.0 | 77.14 | 75.31 | 43,304.0 | 1,892,327 |
| defergrowth | Stock | 13.76 | 12.91 | 20,558.0 | 78.34 | 76.73 | 43,250.0 | 1,892,327 |
| defergrowth | Ownership | 13.26 | 12.29 | 23,020.0 | 28.62 | 27.30 | 32,162.0 | 61,883 |
| viewgrowth | Ordinary | 10.90 | 10.15 | 20,472.0 | 70.65 | 69.18 | 43,484.0 | 1,891,897 |
| viewgrowth | Stock | 10.79 | 10.01 | 19,848.0 | 70.51 | 69.08 | 43,438.0 | 1,891,897 |
| viewgrowth | Ownership | 11.56 | 10.64 | 22,318.0 | 25.98 | 24.72 | 32,258.0 | 57,703 |
| retain | Ordinary | 11.35 | 10.66 | 20,704.0 | 68.37 | 66.81 | 43,364.0 | 1,892,162 |
| retain | Stock | 11.42 | 10.62 | 19,990.0 | 69.05 | 67.34 | 43,298.0 | 1,892,162 |
| retain | Ownership | 11.09 | 10.33 | 22,332.0 | 25.50 | 24.38 | 32,212.0 | 50,330 |
| branchworkers | Ordinary | 12.69 | 11.90 | 20,898.0 | 68.46 | 66.88 | 43,600.0 | 1,897,110 |
| branchworkers | Stock | 12.70 | 11.91 | 20,286.0 | 68.45 | 66.86 | 43,552.0 | 1,897,110 |
| branchworkers | Ownership | 13.20 | 12.39 | 23,040.0 | 27.70 | 26.62 | 33,548.0 | 122,055 |
| recoverymap | Ordinary | 10.74 | 10.10 | 20,408.0 | 70.40 | 68.80 | 43,412.0 | 1,902,224 |
| recoverymap | Stock | 10.73 | 10.11 | 19,816.0 | 69.60 | 67.96 | 43,496.0 | 1,902,224 |
| recoverymap | Ownership | 10.14 | 9.46 | 21,932.0 | 25.75 | 24.62 | 32,022.0 | 63,084 |
| maptrim | Ordinary | 10.74 | 9.95 | 20,952.0 | 75.75 | 74.45 | 47,776.0 | 1,924,778 |
| maptrim | Stock | 10.48 | 9.76 | 20,104.0 | 75.27 | 74.02 | 47,736.0 | 1,924,778 |
| maptrim | Ownership | 15.59 | 14.61 | 23,380.0 | 27.12 | 25.77 | 32,920.0 | 70,537 |
| framehist | Ordinary | 11.20 | 10.52 | 20,580.0 | 68.85 | 67.39 | 44,260.0 | 1,892,404 |
| framehist | Stock | 10.94 | 10.24 | 19,852.0 | 68.11 | 66.65 | 43,826.0 | 1,892,404 |
| framehist | Ownership | 10.86 | 10.19 | 22,158.0 | 27.12 | 25.92 | 33,462.0 | 116,734 |
| lendbytes | Ordinary | 10.64 | 9.76 | 20,724.0 | 79.24 | 77.55 | 47,964.0 | 1,914,758 |
| lendbytes | Stock | 10.64 | 9.76 | 20,060.0 | 77.92 | 76.25 | 47,806.0 | 1,914,758 |
| lendbytes | Ownership | 11.44 | 10.50 | 22,192.0 | 28.14 | 26.65 | 32,352.0 | 67,665 |
| fieldreturn | Ordinary | 10.43 | 9.76 | 20,552.0 | 73.10 | 71.70 | 43,324.0 | 1,891,931 |
| fieldreturn | Stock | 10.22 | 9.51 | 19,610.0 | 73.43 | 71.71 | 43,352.0 | 1,891,931 |
| fieldreturn | Ownership | 11.08 | 10.32 | 22,192.0 | 26.62 | 25.27 | 32,046.0 | 50,395 |
| nestedborrow | Ordinary | 11.92 | 11.06 | 20,540.0 | 72.65 | 71.12 | 43,516.0 | 1,892,137 |
| nestedborrow | Stock | 11.82 | 11.00 | 19,870.0 | 72.13 | 70.34 | 43,530.0 | 1,892,137 |
| nestedborrow | Ownership | 12.41 | 11.50 | 22,456.0 | 26.63 | 25.54 | 31,310.0 | 42,273 |
| taskmatrix | Ordinary | 10.91 | 10.35 | 21,278.0 | 66.94 | 65.43 | 45,610.0 | 1,910,117 |
| taskmatrix | Stock | 10.88 | 10.21 | 20,878.0 | 66.41 | 65.08 | 45,372.0 | 1,910,117 |
| taskmatrix | Ownership | 13.04 | 12.27 | 22,990.0 | 26.94 | 25.69 | 33,220.0 | 120,886 |
| recordstage | Ordinary | 10.19 | 9.60 | 20,344.0 | 65.45 | 63.82 | 44,020.0 | 1,891,919 |
| recordstage | Stock | 10.19 | 9.52 | 19,806.0 | 66.41 | 64.99 | 43,498.0 | 1,891,919 |
| recordstage | Ownership | 10.05 | 9.46 | 21,954.0 | 24.16 | 23.01 | 31,504.0 | 42,342 |
| sleepresult | Ordinary | 10.80 | 10.16 | 20,902.0 | 74.67 | 73.26 | 49,254.0 | 1,953,185 |
| sleepresult | Stock | 10.82 | 10.12 | 20,096.0 | 75.37 | 73.87 | 48,984.0 | 1,953,185 |
| sleepresult | Ownership | 11.47 | 10.72 | 22,476.0 | 27.60 | 26.36 | 33,360.0 | 121,973 |
| buildtext | Ordinary | 13.74 | 12.92 | 21,594.0 | 75.16 | 73.42 | 47,868.0 | 1,912,107 |
| buildtext | Stock | 13.74 | 12.89 | 21,258.0 | 74.93 | 73.25 | 47,870.0 | 1,912,107 |
| buildtext | Ownership | 15.06 | 14.09 | 23,622.0 | 28.71 | 27.46 | 33,802.0 | 133,461 |
| replace | Ordinary | 8.50 | 7.86 | 19,808.0 | 67.03 | 65.43 | 43,294.0 | 1,891,570 |
| replace | Stock | 8.37 | 7.75 | 18,988.0 | 66.87 | 65.66 | 43,394.0 | 1,891,570 |
| replace | Ownership | 9.38 | 8.75 | 21,948.0 | 24.73 | 23.56 | 32,214.0 | 50,042 |
| guardpair | Ordinary | 11.67 | 10.98 | 20,744.0 | 67.61 | 66.27 | 43,636.0 | 1,892,486 |
| guardpair | Stock | 11.68 | 10.89 | 20,088.0 | 69.57 | 67.94 | 43,472.0 | 1,892,486 |
| guardpair | Ownership | 11.45 | 10.64 | 22,338.0 | 25.47 | 24.33 | 32,250.0 | 50,737 |
| deadlines | Ordinary | 11.41 | 10.67 | 20,998.0 | 73.45 | 71.89 | 49,182.0 | 1,953,093 |
| deadlines | Stock | 11.36 | 10.64 | 20,292.0 | 73.21 | 71.55 | 48,466.0 | 1,953,093 |
| deadlines | Ownership | 11.40 | 10.63 | 22,528.0 | 27.15 | 25.86 | 33,180.0 | 121,309 |
| forwardpipe | Ordinary | 11.97 | 11.27 | 20,682.0 | 67.11 | 65.62 | 43,756.0 | 1,896,994 |
| forwardpipe | Stock | 12.12 | 11.35 | 20,094.0 | 66.98 | 65.71 | 43,410.0 | 1,896,994 |
| forwardpipe | Ownership | 12.23 | 11.43 | 22,460.0 | 27.55 | 26.25 | 33,512.0 | 121,081 |
| parallel4 | Ordinary | 11.29 | 10.32 | 20,290.0 | 72.79 | 71.14 | 43,574.0 | 1,891,939 |
| parallel4 | Stock | 11.28 | 10.37 | 19,624.0 | 71.63 | 70.24 | 43,272.0 | 1,891,939 |
| parallel4 | Ownership | 11.58 | 10.61 | 22,176.0 | 29.29 | 27.96 | 33,306.0 | 116,483 |

The sampler records the anonymous component at the first observed maximum RSS of each compiler and linker run. The other component is that sample's RSS minus its anonymous pages. Anonymous memory includes stacks and allocator pages. Neither component directly measures the Go heap. The two medians can add up to a different number than the median RSS. Counts show how many of the 24 samples contained both counters.

| Workload | Mode | Compiler anonymous KiB | Compiler other KiB | Runs | Linker anonymous KiB | Linker other KiB | Runs |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| launchbatch | Ordinary | 3,522.0 | 17,424.0 | 24 | 20,666.0 | 23,062.0 | 24 |
| launchbatch | Stock | 3,528.0 | 16,664.0 | 24 | 20,486.0 | 22,934.0 | 24 |
| launchbatch | Ownership | 4,100.0 | 19,384.0 | 24 | 15,998.0 | 17,510.0 | 24 |
| seedhist | Ordinary | 3,232.0 | 17,344.0 | 24 | 20,420.0 | 23,026.0 | 24 |
| seedhist | Stock | 3,260.0 | 16,676.0 | 24 | 20,458.0 | 22,892.0 | 24 |
| seedhist | Ownership | 3,576.0 | 19,000.0 | 24 | 15,880.0 | 17,534.0 | 24 |
| listborrow | Ordinary | 3,232.0 | 17,216.0 | 24 | 20,298.0 | 23,036.0 | 24 |
| listborrow | Stock | 3,210.0 | 16,616.0 | 24 | 20,350.0 | 22,912.0 | 24 |
| listborrow | Ownership | 3,418.0 | 18,942.0 | 24 | 15,768.0 | 16,984.0 | 24 |
| splitwork | Ordinary | 3,614.0 | 17,522.0 | 24 | 20,394.0 | 23,064.0 | 24 |
| splitwork | Stock | 3,614.0 | 16,896.0 | 24 | 20,412.0 | 22,952.0 | 24 |
| splitwork | Ownership | 3,620.0 | 19,124.0 | 24 | 15,878.0 | 17,512.0 | 24 |
| guardloop | Ordinary | 3,180 | 17,468 | 23 | 20,446.0 | 23,040.0 | 24 |
| guardloop | Stock | 3,192.0 | 16,804.0 | 24 | 20,280.0 | 22,900.0 | 24 |
| guardloop | Ownership | 3,196.0 | 19,004.0 | 24 | 14,808.0 | 16,120.0 | 24 |
| retire | Ordinary | 3,360.0 | 17,336.0 | 24 | 20,552.0 | 23,072.0 | 24 |
| retire | Stock | 3,344.0 | 16,918.0 | 24 | 20,412.0 | 22,916.0 | 24 |
| retire | Ownership | 3,442.0 | 18,876.0 | 24 | 15,338.0 | 16,688.0 | 24 |
| defergrowth | Ordinary | 3,396.0 | 17,208.0 | 24 | 20,276.0 | 23,026.0 | 24 |
| defergrowth | Stock | 3,620.0 | 16,928.0 | 24 | 20,352.0 | 22,908.0 | 24 |
| defergrowth | Ownership | 3,570.0 | 19,450.0 | 24 | 15,382.0 | 16,752.0 | 24 |
| viewgrowth | Ordinary | 3,318.0 | 17,150.0 | 24 | 20,390.0 | 23,024.0 | 24 |
| viewgrowth | Stock | 3,296.0 | 16,548.0 | 24 | 20,546.0 | 22,892.0 | 24 |
| viewgrowth | Ownership | 3,546.0 | 18,748.0 | 24 | 15,490.0 | 16,796.0 | 24 |
| retain | Ordinary | 3,234.0 | 17,468.0 | 24 | 20,326.0 | 23,034.0 | 24 |
| retain | Stock | 3,248.0 | 16,740.0 | 24 | 20,356.0 | 22,882.0 | 24 |
| retain | Ownership | 3,320.0 | 19,004.0 | 24 | 15,374.0 | 16,664.0 | 24 |
| branchworkers | Ordinary | 3,606.0 | 17,278.0 | 24 | 20,498.0 | 23,064.0 | 24 |
| branchworkers | Stock | 3,602.0 | 16,674.0 | 24 | 20,582.0 | 22,946.0 | 24 |
| branchworkers | Ownership | 3,744.0 | 19,320.0 | 24 | 16,076.0 | 17,476.0 | 24 |
| recoverymap | Ordinary | 3,262.0 | 17,148.0 | 24 | 20,374.0 | 23,052.0 | 24 |
| recoverymap | Stock | 3,268.0 | 16,548.0 | 24 | 20,502.0 | 22,924.0 | 24 |
| recoverymap | Ownership | 3,224.0 | 18,744.0 | 24 | 15,288.0 | 16,722.0 | 24 |
| maptrim | Ordinary | 3,430.0 | 17,444.0 | 24 | 21,830.0 | 25,992.0 | 24 |
| maptrim | Stock | 3,430.0 | 16,654.0 | 24 | 21,870.0 | 25,856.0 | 24 |
| maptrim | Ownership | 4,242.0 | 19,134.0 | 24 | 15,794.0 | 17,208.0 | 24 |
| framehist | Ordinary | 3,236.0 | 17,340.0 | 24 | 21,256.0 | 23,028.0 | 24 |
| framehist | Stock | 3,224.0 | 16,612.0 | 24 | 20,936.0 | 22,904.0 | 24 |
| framehist | Ownership | 3,290.0 | 18,844.0 | 24 | 15,954.0 | 17,450.0 | 24 |
| lendbytes | Ordinary | 3,258.0 | 17,446.0 | 24 | 21,966.0 | 25,990.0 | 24 |
| lendbytes | Stock | 3,272.0 | 16,780.0 | 24 | 21,884.0 | 25,892.0 | 24 |
| lendbytes | Ownership | 3,240.0 | 18,952.0 | 24 | 15,462.0 | 16,878.0 | 24 |
| fieldreturn | Ordinary | 3,120.0 | 17,408.0 | 24 | 20,292.0 | 23,042.0 | 24 |
| fieldreturn | Stock | 3,122.0 | 16,484.0 | 24 | 20,390.0 | 22,904.0 | 24 |
| fieldreturn | Ownership | 3,250.0 | 18,940.0 | 24 | 15,346.0 | 16,728.0 | 24 |
| nestedborrow | Ordinary | 3,258.0 | 17,276.0 | 24 | 20,468.0 | 23,040.0 | 24 |
| nestedborrow | Stock | 3,252.0 | 16,612.0 | 24 | 20,694.0 | 22,862.0 | 24 |
| nestedborrow | Ownership | 3,404.0 | 19,008.0 | 24 | 15,162.0 | 16,090.0 | 24 |
| taskmatrix | Ordinary | 3,628.0 | 17,662.0 | 24 | 21,490.0 | 24,106.0 | 24 |
| taskmatrix | Stock | 3,552.0 | 17,262.0 | 24 | 21,410.0 | 24,012.0 | 24 |
| taskmatrix | Ownership | 3,818.0 | 19,134.0 | 24 | 15,730.0 | 17,520.0 | 24 |
| recordstage | Ordinary | 3,208.0 | 17,144.0 | 24 | 21,010.0 | 23,032.0 | 24 |
| recordstage | Stock | 3,196.0 | 16,666.0 | 24 | 20,584.0 | 22,912.0 | 24 |
| recordstage | Ownership | 3,208.0 | 18,748.0 | 24 | 15,202.0 | 16,282.0 | 24 |
| sleepresult | Ordinary | 3,448.0 | 17,440.0 | 24 | 22,270.0 | 26,988.0 | 24 |
| sleepresult | Stock | 3,430.0 | 16,650.0 | 24 | 22,140.0 | 26,798.0 | 24 |
| sleepresult | Ownership | 3,404.0 | 19,072.0 | 24 | 15,958.0 | 17,454.0 | 24 |
| buildtext | Ordinary | 4,176.0 | 17,432.0 | 24 | 21,848.0 | 26,012.0 | 24 |
| buildtext | Stock | 4,196.0 | 17,026.0 | 24 | 22,060.0 | 25,844.0 | 24 |
| buildtext | Ownership | 4,450.0 | 19,198.0 | 24 | 16,168.0 | 17,516.0 | 24 |
| replace | Ordinary | 2,400.0 | 17,408.0 | 24 | 20,294.0 | 23,028.0 | 24 |
| replace | Stock | 2,372.0 | 16,612.0 | 24 | 20,454.0 | 22,912.0 | 24 |
| replace | Ownership | 3,002.0 | 18,944.0 | 24 | 15,418.0 | 16,718.0 | 24 |
| guardpair | Ordinary | 3,342.0 | 17,400.0 | 24 | 20,616.0 | 23,040.0 | 24 |
| guardpair | Stock | 3,348.0 | 16,740.0 | 24 | 20,446.0 | 22,878.0 | 24 |
| guardpair | Ownership | 3,398.0 | 18,940.0 | 24 | 15,348.0 | 16,834.0 | 24 |
| deadlines | Ordinary | 3,484.0 | 17,504.0 | 24 | 22,284.0 | 26,962.0 | 24 |
| deadlines | Stock | 3,516.0 | 16,776.0 | 24 | 21,580.0 | 26,808.0 | 24 |
| deadlines | Ownership | 3,388.0 | 19,132.0 | 24 | 15,662.0 | 17,496.0 | 24 |
| forwardpipe | Ordinary | 3,408.0 | 17,270.0 | 24 | 20,724.0 | 23,058.0 | 24 |
| forwardpipe | Stock | 3,418.0 | 16,672.0 | 24 | 20,496.0 | 22,916.0 | 24 |
| forwardpipe | Ownership | 3,604.0 | 18,842.0 | 24 | 16,020.0 | 17,474.0 | 24 |
| parallel4 | Ordinary | 3,144.0 | 17,148.0 | 24 | 20,500.0 | 23,002.0 | 24 |
| parallel4 | Stock | 3,140.0 | 16,488.0 | 24 | 20,362.0 | 22,898.0 | 24 |
| parallel4 | Ownership | 3,230.0 | 18,940.0 | 24 | 15,850.0 | 17,464.0 | 24 |

```sh
for w in launchbatch seedhist listborrow splitwork guardloop retire defergrowth viewgrowth retain branchworkers recoverymap maptrim framehist lendbytes fieldreturn nestedborrow taskmatrix recordstage sleepresult buildtext replace guardpair deadlines forwardpipe parallel4
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204 --sampler-cpu 1
done
```

### Resident memory during repeated work on v125

The [sustained benchmark](testdata/bench/steady.py) measures [replacement](testdata/bench/steady/replace.go) in batches of one million operations, [map churn](testdata/bench/steady/churn.go) in batches of 131,072 operations at two working set sizes and [task groups](testdata/bench/steady/workers.go) in batches of 8,192 jobs at two group widths. Each case uses 12 fresh processes per mode and measurement, four warm-up batches and 24 measured batches. Both ordinary builds must match the stock binaries byte for byte. One and four CPUs refer to the process affinity mask and GOMAXPROCS.

Throughput uses the median time for 24 batches. Latency percentiles pool 288 checkpoint intervals and include pipe and scheduling overhead. CPU time covers the entire child process, including startup and warm-up operations. A separate run blocks the child at each checkpoint while the parent reads Linux `smaps_rollup`. RSS is the median of per-process medians. It includes stacks and retained pages. It can miss peaks within a batch.

For each process, fit a line to the 24 resident sizes and report the fitted change over all 23 intervals. The upper limit uses a one-sided 95% sign bound on the median of 12 fitted changes, assuming independent runs. The preselected budget is one 4 KiB page over the measured window. The bound applies to each case separately. A short flat window cannot establish that memory stays bounded indefinitely. The allocation ledger independently checks logical lifetimes.

| Case | CPUs | Mode | Operations/s | CPU ns/op | Batch p50 ms | p95 ms | p99 ms | RSS KiB | Change KiB | Upper KiB | Budget |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| [replace-1](testdata/bench/results/linux-amd64-v125-steady-1.json) | 1 | ordinary | 96,988,973 | 10.43 | 10.165 | 11.610 | 14.270 | 6,440.0 | 0.92 | 15.24 | over |
| [replace-1](testdata/bench/results/linux-amd64-v125-steady-1.json) | 1 | stock | 95,734,786 | 10.60 | 10.294 | 12.279 | 17.138 | 6,504.0 | 1.76 | 13.32 | over |
| [replace-1](testdata/bench/results/linux-amd64-v125-steady-1.json) | 1 | ownership | 139,053,996 | 7.24 | 7.147 | 9.731 | 13.588 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v125-steady-1.json) | 1 | ordinary | 43,174,779 | 23.56 | 2.966 | 3.786 | 5.421 | 1,656.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v125-steady-1.json) | 1 | stock | 42,356,243 | 24.36 | 3.018 | 3.688 | 5.398 | 1,656.0 | 0.00 | 8.64 | over |
| [churn-256](testdata/bench/results/linux-amd64-v125-steady-1.json) | 1 | ownership | 66,598,465 | 15.05 | 1.928 | 2.492 | 4.600 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v125-steady-1.json) | 1 | ordinary | 36,610,472 | 28.14 | 3.552 | 3.967 | 5.651 | 1,936.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v125-steady-1.json) | 1 | stock | 36,278,807 | 28.24 | 3.545 | 4.022 | 6.518 | 1,940.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v125-steady-1.json) | 1 | ownership | 48,483,432 | 20.90 | 2.646 | 3.457 | 12.783 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v125-steady-1.json) | 1 | ordinary | 5,041,084 | 206.47 | 1.520 | 3.450 | 13.817 | 6,115.0 | 1319.82 | 1459.72 | over |
| [workers-8](testdata/bench/results/linux-amd64-v125-steady-1.json) | 1 | stock | 5,157,682 | 202.64 | 1.541 | 2.000 | 3.656 | 6,196.0 | 1485.78 | 1862.44 | over |
| [workers-8](testdata/bench/results/linux-amd64-v125-steady-1.json) | 1 | ownership | 9,434,211 | 106.08 | 0.843 | 1.009 | 2.385 | 108.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v125-steady-1.json) | 1 | ordinary | 5,386,341 | 195.87 | 1.454 | 2.152 | 3.206 | 6,393.0 | 1443.50 | 1906.48 | over |
| [workers-128](testdata/bench/results/linux-amd64-v125-steady-1.json) | 1 | stock | 5,427,719 | 197.27 | 1.461 | 2.019 | 3.525 | 6,390.0 | 1483.78 | 1839.12 | over |
| [workers-128](testdata/bench/results/linux-amd64-v125-steady-1.json) | 1 | ownership | 9,504,378 | 104.81 | 0.831 | 1.115 | 1.330 | 152.0 | 0.00 | 0.00 | pass |
| [replace-1](testdata/bench/results/linux-amd64-v125-steady-4.json) | 4 | ordinary | 92,119,380 | 11.98 | 10.588 | 14.884 | 29.775 | 6,969.0 | 84.60 | 225.32 | over |
| [replace-1](testdata/bench/results/linux-amd64-v125-steady-4.json) | 4 | stock | 91,390,251 | 12.63 | 10.404 | 15.432 | 24.478 | 7,079.0 | -40.32 | 131.56 | over |
| [replace-1](testdata/bench/results/linux-amd64-v125-steady-4.json) | 4 | ownership | 132,640,236 | 7.48 | 7.246 | 8.928 | 9.917 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v125-steady-4.json) | 4 | ordinary | 44,129,447 | 23.79 | 2.936 | 3.578 | 4.909 | 1,789.0 | 9.00 | 10.36 | over |
| [churn-256](testdata/bench/results/linux-amd64-v125-steady-4.json) | 4 | stock | 42,728,717 | 24.50 | 3.016 | 3.552 | 5.128 | 1,789.0 | 5.26 | 10.04 | over |
| [churn-256](testdata/bench/results/linux-amd64-v125-steady-4.json) | 4 | ownership | 66,620,514 | 15.18 | 1.938 | 2.376 | 4.684 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v125-steady-4.json) | 4 | ordinary | 35,375,898 | 29.34 | 3.674 | 4.149 | 6.881 | 2,068.0 | 4.06 | 8.80 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v125-steady-4.json) | 4 | stock | 35,256,895 | 29.33 | 3.686 | 4.313 | 6.263 | 2,074.0 | 4.86 | 8.80 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v125-steady-4.json) | 4 | ownership | 43,644,452 | 23.06 | 3.017 | 3.720 | 4.281 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v125-steady-4.json) | 4 | ordinary | 3,072,628 | 407.78 | 2.588 | 3.820 | 5.020 | 6,957.0 | 1828.28 | 2214.24 | over |
| [workers-8](testdata/bench/results/linux-amd64-v125-steady-4.json) | 4 | stock | 3,007,301 | 441.91 | 2.739 | 5.384 | 6.798 | 6,944.0 | 1767.46 | 2133.80 | over |
| [workers-8](testdata/bench/results/linux-amd64-v125-steady-4.json) | 4 | ownership | 9,052,243 | 112.32 | 0.874 | 1.321 | 3.325 | 108.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v125-steady-4.json) | 4 | ordinary | 4,283,744 | 333.91 | 1.827 | 3.713 | 4.950 | 7,342.0 | 1683.78 | 1922.76 | over |
| [workers-128](testdata/bench/results/linux-amd64-v125-steady-4.json) | 4 | stock | 4,330,320 | 367.34 | 1.844 | 3.503 | 4.544 | 7,358.0 | 1790.06 | 2050.52 | over |
| [workers-128](testdata/bench/results/linux-amd64-v125-steady-4.json) | 4 | ownership | 10,245,598 | 98.78 | 0.790 | 0.888 | 1.001 | 152.0 | 0.00 | 0.00 | pass |

All ten v125 ownership cases met the 4 KiB growth budget. Each measured upper bound was zero. Median resident memory ranged from 40 to 228 KiB. On one CPU, the ordinary fork met the budget in churn-256 and churn-4096. Stock Go met it in churn-4096. Exceeding the budget alone does not establish a leak.

Compared with the ordinary fork, ownership throughput rose by 23.4% to 194.6% and CPU time per operation fell by 21.4% to 72.5%. Batch p99 latency fell in nine cases. On one CPU it rose from 5.651 to 12.783 ms for churn-4096.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
```

### Matched ordinary compiler builds on v125

The distribution compiler and a locally bootstrapped compiler can differ in build settings. This [separate comparison](testdata/bench/ordinary.py) builds both compilers with the official Go 1.27.5 tools and the same flags. Both compile each workload without ownership, using the same source path, imports and command line. All 27 pairs of object files matched byte for byte. The [raw results](testdata/bench/results/linux-amd64-v125-ordinary.json) include the compiler and object hashes.

Each workload has 48 alternating pairs per measurement. Timing, peak RSS and compiler mappings use separate runs. The table compares the fork median with the stock median for each workload. Time changes are relative to stock. Memory changes are differences in KiB. Positive changes indicate higher cost. Each workload has equal weight.

| Measure | Minimum | Median | Maximum | Higher in fork out of 27 |
| --- | ---: | ---: | ---: | ---: |
| Elapsed time (%) | -2.21 | +0.63 | +2.73 | 16 |
| CPU time (%) | -1.91 | +0.47 | +3.30 | 16 |
| Peak RSS (KiB) | -14.00 | +334.00 | +612.00 | 26 |
| Anonymous at peak (KiB) | -86.00 | -6.00 | +28.00 | 9 |
| Other at peak (KiB) | -12.00 | +316.00 | +628.00 | 26 |
| Executable mapping (KiB) | -96.00 | +32.00 | +96.00 | 18 |
| Writable mapping (KiB) | -68.00 | -64.00 | -64.00 | 0 |
| Read-only mapping (KiB) | +24.00 | +408.00 | +664.00 | 27 |

Peak RSS was higher for 26 of the 27 ordinary compiler inputs. The median increase was 334 KiB across these 27 workloads. Anonymous memory at peak fell by 6 KiB at the median. In separate samples of the compiler mappings, read-only pages rose by 408 KiB, executable pages rose by 32 KiB and writable pages fell by 64 KiB at the median. The mapping samples come from separate runs and need not add up to the change in peak RSS.

The median of the per-workload changes was a 0.63% increase in elapsed time and a 0.47% increase in CPU time. Sixteen workloads took longer and sixteen used more CPU time. Identical object files establish output compatibility on these inputs. The cost of ordinary compilation remains a release issue.

The sampler takes anonymous and other RSS from the same peak sample. It reads the compiler's own file mappings separately from Linux smaps, subtracts anonymous pages and reports the sample with the largest sum across mapping types. These samples can miss short peaks. The mapping measurements exclude dependencies and cannot be added to the peak measurements. This experiment covers direct compiler invocations. It cannot establish the cost of a full application build or rule out regressions on other inputs.

Run from the fork root with `GOROOT_BOOTSTRAP` pointing to the official release. Choose two available CPUs for the compiler and sampler.

```bash
set -eu
stock=$GOROOT_BOOTSTRAP
scratch=$(mktemp -d)
export GOMAXPROCS=2 GOAMD64=v1 CGO_ENABLED=0 GOTOOLCHAIN=local GOFLAGS=-buildvcs=false GOPROXY=off
export GOCACHE="$scratch/cache"
mkdir "$scratch/fork"
for path in bin pkg lib VERSION
do
    ln -s "$stock/$path" "$scratch/fork/$path"
done
ln -s "$PWD/src" "$scratch/fork/src"
for tree in stock fork
do
    root=$stock
    if test "$tree" = fork
    then
        root="$scratch/fork"
    fi
    (cd "$root/src" && GOROOT="$root" "$stock/bin/go" build -trimpath -gcflags='cmd/...=-dwarf=false' -o "$scratch/$tree.tool" cmd/compile)
done
unset GOROOT
cd src/cmd/compile/internal/ownership/testdata/bench
GOMAXPROCS=1 taskset -c 4 python3 ordinary.py "$stock/bin/go" "$scratch/stock.tool" "$scratch/fork.tool" --samples 48 --sampler-cpu 1 {pairqueue,guardstream,launchbatch,seedhist,listborrow,splitwork,guardloop,retire,defergrowth,viewgrowth,retain,branchworkers,recoverymap,maptrim,framehist,lendbytes,fieldreturn,nestedborrow,taskmatrix,recordstage,sleepresult,buildtext,replace,guardpair,deadlines,forwardpipe,parallel4}/main.go
```

### Whole process and build costs on v125

The [paired queue workload](testdata/bench/pairqueue/main.go) replaces three owners in each of 16,384 iterations. It receives two messages from a worker and calls an allocation helper between them. The program checks all three results before the next iteration.

The [guarded stream workload](testdata/bench/guardstream/main.go) receives 32,768 records and verifies their indices, checksums and total. The sender closes the channel. The last receive must avoid both field reads.

The [four page workload](testdata/bench/launchbatch/main.go) has four workers. Each performs 1,048,576 updates in a private 16 KiB page, then transfers it back to main. Two pages start with data, the other two start empty. Main checks the final value at every position.

The [histogram workload](testdata/bench/seedhist/main.go) launches 64 workers from a loop. Each receives its own index and storage, counts 65,536 samples and sends a histogram to main. Main checks every bin and verifies that every worker reported exactly once.

The [list workload](testdata/bench/listborrow/main.go) builds a chain of 262,144 nodes with an imported generic constructor. It updates each payload through an alias, checks it during removal and counts nodes processed.

The [split workload](testdata/bench/splitwork/main.go) launches 128 parents with two children each. The parent changes a bound between launches. Each child transfers one owned pointer after a barrier. The receiver checks all 256 identities.

The [loop workload](testdata/bench/guardloop/main.go) runs 262,144 scans. Half recover from a failure on one of four calls. The rest finish normally, including the case where the length test skips the failing call.

The [retirement workload](testdata/bench/retire/main.go) replaces a child record and deletes a map entry. Each of the two old payloads may be read again during return. Every four operations cover all combinations of deferred reads.

The [deferred slice workload](testdata/bench/defergrowth/main.go) grows through three arrays and varies which earlier arrays have a deferred reader. The [view workload](testdata/bench/viewgrowth/main.go) instead keeps two windows on the first array and one on the second. It checks which readers observe a write after the final growth.

The [deferred read workload](testdata/bench/retain/main.go) replaces a pointer one million times. Two deferred calls check the values saved before and halfway through the loop. The [conditional launch workload](testdata/bench/branchworkers/main.go) starts 192 parents. Each starts a child and half start a second child. Each of the 288 children allocates a distinct payload, waits at a barrier and transfers the pointer to main. Throughput counts completed transfers.

The [recovery map workload](testdata/bench/recoverymap/main.go) registers a handler, adds 4,096 entries, then raises one panic. The handler recovers, checks every entry and clears the map. The reported rate counts entries checked.

The [byte reader](testdata/bench/lendbytes/main.go) sums all 4,096 bytes of an owned string once per operation. The string is built once for 32,768 calls. The allocation ledger checks that the calls need no extra heap storage.

The [worker histogram](testdata/bench/framehist/main.go) allocates a fresh 256-entry table per batch. An operation comprises 16 input exchanges, counting equal pairs and one result exchange. The [ledger](ledger_linux_amd64_test.go) checks that the worker releases each table before acquiring the next.

The [normalization workload](testdata/bench/maptrim/main.go) repairs malformed UTF-8, trims with a stateful predicate and maps the remaining runes. One operation covers all three calls and checks their results. The ledger records three allocations per iteration, at most two live at once.

The [field return workload](testdata/bench/fieldreturn/main.go) calls two functions that borrow different array elements from a 16 KiB owner. Each of the million iterations updates both totals through the returned pointers.

The [nested borrow workload](testdata/bench/nestedborrow/main.go) makes a million calls. Each call borrows array elements in a loop, updates two counters through methods and selects a counter by branch. The [task matrix workload](testdata/bench/taskmatrix/main.go) computes 4,097 results from two rows of a heap allocation and one stack element. Workers receive the selected scalar values. Each result counts as one iteration.

The [staging workload](testdata/bench/recordstage/main.go) runs 262,144 parallel assignments with nested records, fresh literals and repeated destinations. The [sleep workload](testdata/bench/sleepresult/main.go) forwards two results through 64 recursive calls for each of 2,048 waits. The [text workload](testdata/bench/buildtext/main.go) builds 131,072 labels and checks that each snapshot survives a reset and overwrite. The [replacement workload](testdata/bench/replace/main.go) measures one million owner replacements on a single thread.

The [acquisition workload](testdata/bench/guardpair/main.go) counts calls that replace two owners. Each round includes a successful replacement and a failure at each of the two acquisitions.

The [deadline workload](testdata/bench/deadlines/main.go) counts 4,096 sleeps and channel transfers across 64 workers. Each worker requests one to seven microseconds. The receiver checks each worker's sequence independently of the order in which timers expire. The elapsed time includes kernel wakeups and scheduler delays.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. After each spawn the sampler moves to CPU 1 while the child stays on CPU 4. Earlier runs with both processes pinned to the same CPU could observe only the launch of a short workload. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [pairqueue](testdata/bench/results/linux-amd64-v125-pairqueue.json) | Ordinary | 5.26 (5.178–5.424) | 6.67 | 8.80 | 4.98 | 94.0 | 2,052.0 (24/24) | 3,113,533 | 10.74 |
| [pairqueue](testdata/bench/results/linux-amd64-v125-pairqueue.json) | Stock | 5.34 (5.279–5.480) | 6.69 | 12.14 | 5.04 | 93.4 | 2,052.0 (24/24) | 3,069,921 | 11.01 |
| [pairqueue](testdata/bench/results/linux-amd64-v125-pairqueue.json) | Ownership | 2.96 (2.928–2.997) | 4.19 | 7.39 | 2.76 | 90.9 | 96.0 (24/24) | 5,538,804 | 11.33 |
| [guardstream](testdata/bench/results/linux-amd64-v125-guardstream.json) | Ordinary | 3.29 (3.255–3.315) | 4.54 | 6.06 | 3.01 | 90.7 | 2,176.0 (24/24) | 9,959,175 | 10.62 |
| [guardstream](testdata/bench/results/linux-amd64-v125-guardstream.json) | Stock | 3.30 (3.272–3.348) | 4.62 | 5.22 | 3.02 | 89.2 | 2,188.0 (24/24) | 9,922,886 | 10.94 |
| [guardstream](testdata/bench/results/linux-amd64-v125-guardstream.json) | Ownership | 2.03 (1.998–2.053) | 2.56 | 3.55 | 1.82 | 90.1 | 96.0 (24/24) | 16,142,611 | 10.54 |
| [launchbatch](testdata/bench/results/linux-amd64-v125-launchbatch.json) | Ordinary | 4.24 (4.203–4.295) | 5.99 | 7.78 | 3.94 | 87.5 | 1,744.0 (24/24) | 989,785,933 | 12.29 |
| [launchbatch](testdata/bench/results/linux-amd64-v125-launchbatch.json) | Stock | 4.28 (4.236–4.354) | 5.37 | 6.20 | 3.99 | 93.0 | 1,744.0 (24/24) | 979,303,728 | 12.55 |
| [launchbatch](testdata/bench/results/linux-amd64-v125-launchbatch.json) | Ownership | 3.54 (3.494–3.571) | 4.43 | 5.48 | 3.31 | 89.1 | 208.0 (24/24) | 1,186,309,165 | 13.16 |
| [seedhist](testdata/bench/results/linux-amd64-v125-seedhist.json) | Ordinary | 4.43 (4.381–4.490) | 6.48 | 14.30 | 4.13 | 92.1 | 1,986.0 (24/24) | 946,007,715 | 10.36 |
| [seedhist](testdata/bench/results/linux-amd64-v125-seedhist.json) | Stock | 4.41 (4.335–4.489) | 5.15 | 6.58 | 4.11 | 93.1 | 1,988.0 (24/24) | 951,144,773 | 10.60 |
| [seedhist](testdata/bench/results/linux-amd64-v125-seedhist.json) | Ownership | 3.20 (3.153–3.239) | 4.17 | 5.69 | 3.00 | 93.3 | 882.0 (24/24) | 1,310,702,182 | 11.41 |
| [listborrow](testdata/bench/results/linux-amd64-v125-listborrow.json) | Ordinary | 7.97 (7.917–8.088) | 9.48 | 11.46 | 7.56 | 94.7 | 6,036.0 (24/24) | 32,872,751 | 9.78 |
| [listborrow](testdata/bench/results/linux-amd64-v125-listborrow.json) | Stock | 7.98 (7.903–8.076) | 9.63 | 17.20 | 7.54 | 93.9 | 6,040.0 (24/24) | 32,849,251 | 10.10 |
| [listborrow](testdata/bench/results/linux-amd64-v125-listborrow.json) | Ownership | 1.27 (1.261–1.299) | 1.56 | 2.28 | 1.07 | 84.4 | 2,152.0 (24/24) | 205,747,484 | 10.68 |
| [splitwork](testdata/bench/results/linux-amd64-v125-splitwork.json) | Ordinary | 1.62 (1.592–1.641) | 2.14 | 3.29 | 1.32 | 82.8 | 2,388.0 (24/24) | 158,420 | 12.05 |
| [splitwork](testdata/bench/results/linux-amd64-v125-splitwork.json) | Stock | 1.62 (1.599–1.651) | 2.03 | 3.96 | 1.34 | 81.1 | 2,388.0 (24/24) | 158,031 | 12.36 |
| [splitwork](testdata/bench/results/linux-amd64-v125-splitwork.json) | Ownership | 1.73 (1.707–1.774) | 2.44 | 3.04 | 1.53 | 87.7 | 1,376.0 (24/24) | 147,782 | 12.06 |
| [guardloop](testdata/bench/results/linux-amd64-v125-guardloop.json) | Ordinary | 28.69 (28.555–28.990) | 32.75 | 37.20 | 28.22 | 97.8 | 1,660.0 (24/24) | 9,135,533 | 10.20 |
| [guardloop](testdata/bench/results/linux-amd64-v125-guardloop.json) | Stock | 28.77 (28.401–28.950) | 33.16 | 69.80 | 28.31 | 96.0 | 1,660.0 (24/24) | 9,112,247 | 10.68 |
| [guardloop](testdata/bench/results/linux-amd64-v125-guardloop.json) | Ownership | 2.59 (2.568–2.609) | 3.00 | 4.80 | 2.39 | 92.5 | 20.0 (24/24) | 101,236,668 | 10.14 |
| [retire](testdata/bench/results/linux-amd64-v125-retire.json) | Ordinary | 12.55 (12.443–12.649) | 15.10 | 19.20 | 12.09 | 96.4 | 5,374.0 (24/24) | 10,447,286 | 11.33 |
| [retire](testdata/bench/results/linux-amd64-v125-retire.json) | Stock | 12.64 (12.525–12.774) | 15.71 | 25.42 | 12.17 | 93.7 | 5,378.0 (24/24) | 10,366,509 | 11.67 |
| [retire](testdata/bench/results/linux-amd64-v125-retire.json) | Ownership | 3.62 (3.590–3.660) | 4.47 | 5.58 | 3.42 | 94.3 | 24.0 (24/24) | 36,179,551 | 10.80 |
| [defergrowth](testdata/bench/results/linux-amd64-v125-defergrowth.json) | Ordinary | 10.33 (10.159–10.517) | 13.81 | 17.91 | 9.84 | 92.6 | 6,518.0 (24/24) | 6,344,364 | 12.11 |
| [defergrowth](testdata/bench/results/linux-amd64-v125-defergrowth.json) | Stock | 10.25 (10.098–10.411) | 14.30 | 25.64 | 9.73 | 93.1 | 6,478.0 (24/24) | 6,396,545 | 12.75 |
| [defergrowth](testdata/bench/results/linux-amd64-v125-defergrowth.json) | Ownership | 5.77 (5.715–5.865) | 8.22 | 11.96 | 5.57 | 94.2 | 36.0 (24/24) | 11,348,533 | 12.05 |
| [viewgrowth](testdata/bench/results/linux-amd64-v125-viewgrowth.json) | Ordinary | 9.44 (9.278–9.542) | 12.97 | 15.03 | 8.94 | 95.2 | 6,476.0 (24/24) | 6,945,803 | 10.22 |
| [viewgrowth](testdata/bench/results/linux-amd64-v125-viewgrowth.json) | Stock | 9.56 (9.427–9.703) | 12.74 | 50.98 | 9.09 | 89.1 | 6,472.0 (24/24) | 6,857,695 | 10.30 |
| [viewgrowth](testdata/bench/results/linux-amd64-v125-viewgrowth.json) | Ownership | 5.31 (5.221–5.362) | 7.26 | 9.26 | 5.07 | 92.0 | 38.0 (24/24) | 12,332,159 | 10.58 |
| [retain](testdata/bench/results/linux-amd64-v125-retain.json) | Ordinary | 11.49 (11.409–11.622) | 13.19 | 15.10 | 11.04 | 96.1 | 6,022.0 (24/24) | 87,042,917 | 10.52 |
| [retain](testdata/bench/results/linux-amd64-v125-retain.json) | Stock | 11.59 (11.481–11.714) | 13.76 | 16.20 | 11.16 | 96.2 | 6,144.0 (24/24) | 86,262,372 | 10.72 |
| [retain](testdata/bench/results/linux-amd64-v125-retain.json) | Ownership | 7.98 (7.933–8.020) | 8.90 | 10.84 | 7.77 | 96.7 | 24.0 (24/24) | 125,330,496 | 10.20 |
| [branchworkers](testdata/bench/results/linux-amd64-v125-branchworkers.json) | Ordinary | 1.64 (1.614–1.672) | 1.97 | 2.29 | 1.35 | 82.7 | 2,484.0 (24/24) | 175,315 | 11.79 |
| [branchworkers](testdata/bench/results/linux-amd64-v125-branchworkers.json) | Stock | 1.67 (1.656–1.690) | 2.03 | 2.76 | 1.39 | 83.3 | 2,480.0 (24/24) | 172,303 | 12.02 |
| [branchworkers](testdata/bench/results/linux-amd64-v125-branchworkers.json) | Ownership | 1.81 (1.777–1.832) | 2.32 | 3.89 | 1.60 | 86.8 | 1,448.0 (24/24) | 159,466 | 12.27 |
| [recoverymap](testdata/bench/results/linux-amd64-v125-recoverymap.json) | Ordinary | 1.47 (1.445–1.512) | 1.85 | 3.22 | 1.20 | 81.7 | 1,988.0 (24/24) | 2,793,739 | 10.14 |
| [recoverymap](testdata/bench/results/linux-amd64-v125-recoverymap.json) | Stock | 1.46 (1.440–1.483) | 1.91 | 2.99 | 1.18 | 75.1 | 1,988.0 (24/24) | 2,814,096 | 10.37 |
| [recoverymap](testdata/bench/results/linux-amd64-v125-recoverymap.json) | Ownership | 0.59 (0.587–0.600) | 0.84 | 1.09 | 0.40 | 67.9 | 200.0 (24/24) | 6,935,713 | 9.54 |
| [maptrim](testdata/bench/results/linux-amd64-v125-maptrim.json) | Ordinary | 8.67 (8.573–8.745) | 10.38 | 13.89 | 8.30 | 95.4 | 3,292.0 (24/24) | 7,558,582 | 10.05 |
| [maptrim](testdata/bench/results/linux-amd64-v125-maptrim.json) | Stock | 8.66 (8.564–8.748) | 10.62 | 19.55 | 8.26 | 95.3 | 3,288.0 (24/24) | 7,564,183 | 10.28 |
| [maptrim](testdata/bench/results/linux-amd64-v125-maptrim.json) | Ownership | 6.40 (6.316–6.464) | 7.76 | 10.99 | 6.15 | 95.8 | 44.0 (24/24) | 10,238,982 | 14.88 |
| [framehist](testdata/bench/results/linux-amd64-v125-framehist.json) | Ordinary | 14.87 (14.690–15.046) | 17.46 | 29.24 | 14.32 | 93.8 | 6,354.0 (24/24) | 550,727 | 10.46 |
| [framehist](testdata/bench/results/linux-amd64-v125-framehist.json) | Stock | 14.93 (14.789–15.063) | 17.06 | 22.40 | 14.39 | 96.3 | 6,436.0 (24/24) | 548,775 | 10.62 |
| [framehist](testdata/bench/results/linux-amd64-v125-framehist.json) | Ownership | 8.14 (8.086–8.188) | 9.37 | 14.43 | 7.92 | 93.9 | 104.0 (24/24) | 1,006,519 | 10.28 |
| [lendbytes](testdata/bench/results/linux-amd64-v125-lendbytes.json) | Ordinary | 49.95 (49.731–50.242) | 55.19 | 65.21 | 49.45 | 98.1 | 1,708.0 (24/24) | 656,015 | 9.75 |
| [lendbytes](testdata/bench/results/linux-amd64-v125-lendbytes.json) | Stock | 50.06 (49.683–50.310) | 55.69 | 66.48 | 49.54 | 98.1 | 1,708.0 (24/24) | 654,613 | 9.97 |
| [lendbytes](testdata/bench/results/linux-amd64-v125-lendbytes.json) | Ownership | 47.71 (47.379–47.947) | 52.08 | 65.62 | 47.41 | 98.5 | 48.0 (24/24) | 686,816 | 10.36 |
| [fieldreturn](testdata/bench/results/linux-amd64-v125-fieldreturn.json) | Ordinary | 6.11 (6.057–6.165) | 7.40 | 10.05 | 5.80 | 94.6 | 1,664.0 (24/24) | 163,645,284 | 9.43 |
| [fieldreturn](testdata/bench/results/linux-amd64-v125-fieldreturn.json) | Stock | 6.13 (6.093–6.199) | 7.61 | 10.16 | 5.82 | 94.7 | 1,668.0 (24/24) | 163,060,861 | 9.62 |
| [fieldreturn](testdata/bench/results/linux-amd64-v125-fieldreturn.json) | Ownership | 4.35 (4.321–4.382) | 5.48 | 7.77 | 4.16 | 95.3 | 28.0 (24/24) | 229,630,248 | 10.23 |
| [nestedborrow](testdata/bench/results/linux-amd64-v125-nestedborrow.json) | Ordinary | 7.50 (7.431–7.601) | 11.21 | 15.13 | 7.15 | 92.8 | 1,656.0 (24/24) | 133,287,083 | 10.95 |
| [nestedborrow](testdata/bench/results/linux-amd64-v125-nestedborrow.json) | Stock | 7.46 (7.402–7.551) | 9.05 | 10.44 | 7.13 | 95.3 | 1,656.0 (24/24) | 134,024,785 | 11.40 |
| [nestedborrow](testdata/bench/results/linux-amd64-v125-nestedborrow.json) | Ownership | 5.94 (5.873–6.021) | 7.77 | 16.18 | 5.73 | 96.2 | 20.0 (24/24) | 168,299,579 | 11.75 |
| [taskmatrix](testdata/bench/results/linux-amd64-v125-taskmatrix.json) | Ordinary | 6.83 (6.722–6.942) | 8.25 | 10.37 | 6.29 | 91.7 | 12,552.0 (24/24) | 599,758 | 10.48 |
| [taskmatrix](testdata/bench/results/linux-amd64-v125-taskmatrix.json) | Stock | 6.86 (6.742–6.974) | 9.50 | 19.03 | 6.31 | 88.8 | 12,552.0 (24/24) | 597,440 | 10.75 |
| [taskmatrix](testdata/bench/results/linux-amd64-v125-taskmatrix.json) | Ownership | 0.80 (0.792–0.814) | 1.04 | 1.11 | 0.61 | 76.2 | 192.0 (24/24) | 5,107,998 | 12.57 |
| [recordstage](testdata/bench/results/linux-amd64-v125-recordstage.json) | Ordinary | 12.95 (12.852–13.144) | 15.53 | 17.84 | 12.51 | 96.3 | 6,506.0 (24/24) | 20,237,554 | 9.75 |
| [recordstage](testdata/bench/results/linux-amd64-v125-recordstage.json) | Stock | 13.13 (12.895–13.247) | 16.47 | 18.77 | 12.67 | 96.3 | 6,438.0 (24/24) | 19,960,565 | 9.88 |
| [recordstage](testdata/bench/results/linux-amd64-v125-recordstage.json) | Ownership | 0.80 (0.795–0.812) | 1.00 | 1.23 | 0.62 | 75.3 | 20.0 (24/24) | 326,977,207 | 9.78 |
| [sleepresult](testdata/bench/results/linux-amd64-v125-sleepresult.json) | Ordinary | 2.68 (2.639–2.734) | 3.64 | 4.83 | 2.39 | 89.1 | 1,796.0 (24/24) | 764,160 | 10.32 |
| [sleepresult](testdata/bench/results/linux-amd64-v125-sleepresult.json) | Stock | 2.69 (2.641–2.731) | 3.35 | 4.16 | 2.41 | 87.7 | 1,796.0 (24/24) | 762,499 | 10.74 |
| [sleepresult](testdata/bench/results/linux-amd64-v125-sleepresult.json) | Ownership | 2.11 (2.084–2.142) | 2.59 | 3.86 | 1.91 | 90.7 | 372.0 (24/24) | 971,882 | 11.03 |
| [buildtext](testdata/bench/results/linux-amd64-v125-buildtext.json) | Ordinary | 10.39 (10.300–10.453) | 12.84 | 22.74 | 9.95 | 94.2 | 5,884.0 (24/24) | 12,613,868 | 12.50 |
| [buildtext](testdata/bench/results/linux-amd64-v125-buildtext.json) | Stock | 10.42 (10.358–10.507) | 12.70 | 22.90 | 9.98 | 94.4 | 5,884.0 (24/24) | 12,577,200 | 12.94 |
| [buildtext](testdata/bench/results/linux-amd64-v125-buildtext.json) | Ownership | 3.42 (3.388–3.446) | 3.99 | 7.31 | 3.22 | 94.3 | 220.0 (24/24) | 38,269,583 | 13.87 |
| [replace](testdata/bench/results/linux-amd64-v125-replace.json) | Ordinary | 11.46 (11.327–11.606) | 13.43 | 18.59 | 11.03 | 95.7 | 6,124.0 (24/24) | 87,260,435 | 7.90 |
| [replace](testdata/bench/results/linux-amd64-v125-replace.json) | Stock | 11.50 (11.395–11.580) | 14.02 | 29.75 | 11.05 | 94.0 | 6,220.0 (24/24) | 86,978,970 | 8.14 |
| [replace](testdata/bench/results/linux-amd64-v125-replace.json) | Ownership | 7.26 (7.215–7.302) | 8.18 | 11.41 | 7.06 | 96.3 | 24.0 (24/24) | 137,685,470 | 8.90 |
| [guardpair](testdata/bench/results/linux-amd64-v125-guardpair.json) | Ordinary | 11.75 (11.529–11.886) | 15.59 | 30.33 | 11.31 | 93.9 | 3,110.0 (24/24) | 4,184,448 | 10.97 |
| [guardpair](testdata/bench/results/linux-amd64-v125-guardpair.json) | Stock | 11.65 (11.528–11.757) | 13.87 | 16.52 | 11.27 | 96.5 | 3,104.0 (24/24) | 4,219,901 | 11.21 |
| [guardpair](testdata/bench/results/linux-amd64-v125-guardpair.json) | Ownership | 1.61 (1.593–1.637) | 2.15 | 2.61 | 1.42 | 87.5 | 24.0 (24/24) | 30,514,229 | 10.79 |
| [deadlines](testdata/bench/results/linux-amd64-v125-deadlines.json) | Ordinary | 10.16 (9.650–10.627) | 14.02 | 15.24 | 3.30 | 33.6 | 1,820.0 (24/24) | 403,223 | 10.77 |
| [deadlines](testdata/bench/results/linux-amd64-v125-deadlines.json) | Stock | 9.80 (9.581–10.274) | 12.93 | 14.44 | 3.32 | 34.0 | 1,820.0 (24/24) | 417,868 | 11.23 |
| [deadlines](testdata/bench/results/linux-amd64-v125-deadlines.json) | Ownership | 2.83 (2.801–2.867) | 3.43 | 4.38 | 2.49 | 83.4 | 392.0 (24/24) | 1,447,348 | 10.82 |
| [forwardpipe](testdata/bench/results/linux-amd64-v125-forwardpipe.json) | Ordinary | 11.97 (11.843–12.082) | 14.38 | 32.08 | 11.58 | 93.9 | 2,740.0 (24/24) | 2,736,665 | 11.53 |
| [forwardpipe](testdata/bench/results/linux-amd64-v125-forwardpipe.json) | Stock | 11.68 (11.588–11.774) | 13.93 | 17.31 | 11.32 | 96.6 | 2,740.0 (24/24) | 2,805,495 | 11.77 |
| [forwardpipe](testdata/bench/results/linux-amd64-v125-forwardpipe.json) | Ownership | 6.45 (6.420–6.535) | 7.87 | 8.94 | 6.25 | 96.8 | 116.0 (24/24) | 5,076,979 | 11.52 |
| [parallel4](testdata/bench/results/linux-amd64-v125-parallel4.json) | Ordinary | 39.89 (39.583–40.110) | 45.42 | 55.41 | 39.32 | 97.6 | 1,668.0 (24/24) | 1,604,602,018 | 10.26 |
| [parallel4](testdata/bench/results/linux-amd64-v125-parallel4.json) | Stock | 39.83 (39.561–40.036) | 46.44 | 54.75 | 39.33 | 98.3 | 1,668.0 (24/24) | 1,606,828,701 | 10.53 |
| [parallel4](testdata/bench/results/linux-amd64-v125-parallel4.json) | Ownership | 19.22 (19.124–19.362) | 22.98 | 33.04 | 18.97 | 97.5 | 124.0 (24/24) | 3,329,598,374 | 10.54 |

Across the 27 v125 workloads, ownership mode used less median CPU time and elapsed time than the ordinary fork in 25. Sampled median peak RSS was lower in all 27. The sampler observed all 24 runs in every mode. The measurements include process startup on one CPU.

The new paired receive workload fell from 5.26 to 2.96 ms and guarded receives fell from 3.29 to 2.03 ms. The two nested worker groups still took longer. Median elapsed time rose from 1.62 to 1.73 ms for splitwork and from 1.64 to 1.81 ms for branchworkers. The p99 latency rose in branchworkers (2.29 to 3.89 ms), lendbytes (65.21 to 65.62 ms) and nestedborrow (15.13 to 16.18 ms).

Ownership mode took longer to compile the main package in 18 cases. The largest relative increase was maptrim, from 10.05 to 14.88 ms. All 27 ownership executables were smaller and linked faster.

With ownership disabled, all 27 executables matched stock Go 1.27.5 byte for byte. Across workloads, the median relative change in compilation time was −2.5% and the median relative change in compiler peak RSS was +3.1%. The [matched compiler comparison](#matched-ordinary-compiler-builds-on-v125) controls for the compiler build settings and shows a small increase in elapsed time.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| pairqueue | Ordinary | 10.74 | 10.10 | 20,398.0 | 69.61 | 68.17 | 43,602.0 | 1,892,430 |
| pairqueue | Stock | 11.01 | 10.28 | 19,792.0 | 70.03 | 68.55 | 43,356.0 | 1,892,430 |
| pairqueue | Ownership | 11.33 | 10.62 | 22,410.0 | 27.02 | 25.85 | 33,480.0 | 116,493 |
| guardstream | Ordinary | 10.62 | 10.03 | 20,448.0 | 68.44 | 67.03 | 43,448.0 | 1,892,902 |
| guardstream | Stock | 10.94 | 10.25 | 19,778.0 | 68.70 | 67.14 | 43,346.0 | 1,892,902 |
| guardstream | Ownership | 10.54 | 9.88 | 22,652.0 | 26.76 | 25.60 | 33,452.0 | 116,839 |
| launchbatch | Ordinary | 12.29 | 11.68 | 20,880.0 | 65.49 | 64.21 | 43,766.0 | 1,896,632 |
| launchbatch | Stock | 12.55 | 11.84 | 20,146.0 | 65.93 | 64.46 | 43,382.0 | 1,896,632 |
| launchbatch | Ownership | 13.16 | 12.49 | 23,412.0 | 26.70 | 25.56 | 32,960.0 | 121,256 |
| seedhist | Ordinary | 10.36 | 9.78 | 20,612.0 | 65.45 | 63.98 | 43,590.0 | 1,892,317 |
| seedhist | Stock | 10.60 | 9.96 | 19,964.0 | 66.52 | 65.07 | 43,268.0 | 1,892,317 |
| seedhist | Ownership | 11.41 | 10.84 | 22,536.0 | 26.05 | 24.84 | 33,538.0 | 116,690 |
| listborrow | Ordinary | 9.78 | 9.23 | 20,494.0 | 64.29 | 63.14 | 43,398.0 | 1,892,748 |
| listborrow | Stock | 10.10 | 9.44 | 19,830.0 | 64.74 | 63.55 | 43,886.0 | 1,892,748 |
| listborrow | Ownership | 10.68 | 10.05 | 22,406.0 | 24.63 | 23.42 | 32,644.0 | 61,692 |
| splitwork | Ordinary | 12.05 | 11.44 | 21,122.0 | 65.36 | 64.18 | 43,380.0 | 1,896,973 |
| splitwork | Stock | 12.36 | 11.69 | 20,388.0 | 66.47 | 65.04 | 44,128.0 | 1,896,973 |
| splitwork | Ownership | 12.06 | 11.41 | 22,702.0 | 26.79 | 25.66 | 33,330.0 | 123,179 |
| guardloop | Ordinary | 10.20 | 9.71 | 20,596.0 | 66.42 | 65.09 | 43,558.0 | 1,891,802 |
| guardloop | Stock | 10.68 | 9.99 | 19,996.0 | 67.72 | 66.36 | 43,222.0 | 1,891,802 |
| guardloop | Ownership | 10.14 | 9.46 | 22,144.0 | 23.88 | 22.82 | 31,314.0 | 42,233 |
| retire | Ordinary | 11.33 | 10.71 | 20,826.0 | 65.57 | 64.27 | 43,492.0 | 1,903,678 |
| retire | Stock | 11.67 | 10.98 | 20,314.0 | 67.66 | 65.95 | 43,200.0 | 1,903,678 |
| retire | Ownership | 10.80 | 10.15 | 22,292.0 | 24.52 | 23.36 | 31,992.0 | 50,378 |
| defergrowth | Ordinary | 12.11 | 11.39 | 20,698.0 | 71.64 | 70.00 | 43,884.0 | 1,892,327 |
| defergrowth | Stock | 12.75 | 11.77 | 20,470.0 | 70.82 | 69.29 | 43,564.0 | 1,892,327 |
| defergrowth | Ownership | 12.05 | 11.21 | 23,024.0 | 25.68 | 24.52 | 32,438.0 | 61,899 |
| viewgrowth | Ordinary | 10.22 | 9.58 | 20,540.0 | 64.69 | 63.44 | 43,472.0 | 1,891,897 |
| viewgrowth | Stock | 10.30 | 9.67 | 19,852.0 | 65.47 | 64.02 | 43,890.0 | 1,891,897 |
| viewgrowth | Ownership | 10.58 | 9.94 | 22,396.0 | 24.29 | 23.09 | 32,378.0 | 57,775 |
| retain | Ordinary | 10.52 | 9.97 | 20,698.0 | 63.78 | 62.44 | 44,020.0 | 1,892,162 |
| retain | Stock | 10.72 | 10.10 | 20,018.0 | 64.19 | 62.47 | 43,946.0 | 1,892,162 |
| retain | Ownership | 10.20 | 9.58 | 22,246.0 | 23.91 | 22.81 | 32,076.0 | 50,330 |
| branchworkers | Ordinary | 11.79 | 11.27 | 20,824.0 | 64.20 | 62.84 | 44,180.0 | 1,897,110 |
| branchworkers | Stock | 12.02 | 11.37 | 20,270.0 | 64.65 | 63.41 | 43,508.0 | 1,897,110 |
| branchworkers | Ownership | 12.27 | 11.71 | 23,106.0 | 26.03 | 24.82 | 32,978.0 | 122,367 |
| recoverymap | Ordinary | 10.14 | 9.58 | 20,412.0 | 67.20 | 66.01 | 43,574.0 | 1,902,224 |
| recoverymap | Stock | 10.37 | 9.79 | 19,820.0 | 67.51 | 66.22 | 43,446.0 | 1,902,224 |
| recoverymap | Ownership | 9.54 | 8.97 | 21,960.0 | 24.74 | 23.57 | 31,728.0 | 63,196 |
| maptrim | Ordinary | 10.05 | 9.46 | 20,812.0 | 71.85 | 70.48 | 48,010.0 | 1,924,778 |
| maptrim | Stock | 10.28 | 9.66 | 20,090.0 | 72.76 | 71.40 | 47,890.0 | 1,924,778 |
| maptrim | Ownership | 14.88 | 14.00 | 23,204.0 | 26.09 | 24.81 | 33,184.0 | 70,521 |
| framehist | Ordinary | 10.46 | 9.95 | 20,530.0 | 66.15 | 64.87 | 43,660.0 | 1,892,404 |
| framehist | Stock | 10.62 | 10.00 | 19,852.0 | 66.66 | 65.22 | 43,760.0 | 1,892,404 |
| framehist | Ownership | 10.28 | 9.70 | 22,182.0 | 26.12 | 25.01 | 33,480.0 | 116,582 |
| lendbytes | Ordinary | 9.75 | 9.08 | 20,640.0 | 70.33 | 68.83 | 47,898.0 | 1,914,758 |
| lendbytes | Stock | 9.97 | 9.29 | 20,066.0 | 70.53 | 68.92 | 47,956.0 | 1,914,758 |
| lendbytes | Ownership | 10.36 | 9.66 | 22,140.0 | 25.17 | 23.97 | 32,588.0 | 67,681 |
| fieldreturn | Ordinary | 9.43 | 8.87 | 20,496.0 | 67.64 | 66.29 | 43,964.0 | 1,891,931 |
| fieldreturn | Stock | 9.62 | 9.03 | 19,604.0 | 67.82 | 66.39 | 43,342.0 | 1,891,931 |
| fieldreturn | Ownership | 10.23 | 9.58 | 22,146.0 | 24.52 | 23.40 | 32,104.0 | 50,395 |
| nestedborrow | Ordinary | 10.95 | 10.36 | 20,444.0 | 68.95 | 67.52 | 43,604.0 | 1,892,137 |
| nestedborrow | Stock | 11.40 | 10.65 | 19,924.0 | 68.63 | 67.30 | 43,458.0 | 1,892,137 |
| nestedborrow | Ownership | 11.75 | 11.01 | 22,454.0 | 25.20 | 24.00 | 31,248.0 | 42,329 |
| taskmatrix | Ordinary | 10.48 | 9.97 | 21,258.0 | 65.36 | 63.96 | 45,514.0 | 1,910,117 |
| taskmatrix | Stock | 10.75 | 10.08 | 20,858.0 | 65.62 | 64.20 | 45,490.0 | 1,910,117 |
| taskmatrix | Ownership | 12.57 | 11.89 | 22,882.0 | 26.05 | 24.88 | 33,222.0 | 121,062 |
| recordstage | Ordinary | 9.75 | 9.22 | 20,398.0 | 64.32 | 62.92 | 43,534.0 | 1,891,919 |
| recordstage | Stock | 9.88 | 9.30 | 19,820.0 | 63.91 | 62.70 | 43,452.0 | 1,891,919 |
| recordstage | Ownership | 9.78 | 9.15 | 21,892.0 | 23.67 | 22.60 | 31,450.0 | 42,382 |
| sleepresult | Ordinary | 10.32 | 9.75 | 20,832.0 | 73.97 | 72.38 | 49,224.0 | 1,953,185 |
| sleepresult | Stock | 10.74 | 10.03 | 20,096.0 | 73.12 | 71.39 | 48,972.0 | 1,953,185 |
| sleepresult | Ownership | 11.03 | 10.42 | 22,416.0 | 26.92 | 25.61 | 33,136.0 | 122,013 |
| buildtext | Ordinary | 12.50 | 11.90 | 21,618.0 | 68.50 | 67.19 | 47,906.0 | 1,912,107 |
| buildtext | Stock | 12.94 | 12.15 | 21,198.0 | 68.79 | 67.24 | 47,702.0 | 1,912,107 |
| buildtext | Ownership | 13.87 | 13.23 | 23,768.0 | 26.66 | 25.53 | 33,804.0 | 133,293 |
| replace | Ordinary | 7.90 | 7.44 | 19,756.0 | 64.73 | 63.42 | 44,168.0 | 1,891,570 |
| replace | Stock | 8.14 | 7.54 | 18,988.0 | 63.79 | 62.29 | 44,070.0 | 1,891,570 |
| replace | Ownership | 8.90 | 8.30 | 21,896.0 | 24.05 | 22.81 | 32,130.0 | 50,010 |
| guardpair | Ordinary | 10.97 | 10.39 | 20,694.0 | 65.24 | 64.15 | 43,400.0 | 1,892,486 |
| guardpair | Stock | 11.21 | 10.55 | 20,096.0 | 67.34 | 65.93 | 43,736.0 | 1,892,486 |
| guardpair | Ownership | 10.79 | 10.13 | 22,336.0 | 24.26 | 23.14 | 32,236.0 | 50,729 |
| deadlines | Ordinary | 10.77 | 10.20 | 20,938.0 | 73.28 | 71.92 | 49,234.0 | 1,953,093 |
| deadlines | Stock | 11.23 | 10.54 | 20,310.0 | 72.26 | 70.73 | 48,378.0 | 1,953,093 |
| deadlines | Ownership | 10.82 | 10.20 | 22,458.0 | 26.75 | 25.51 | 33,198.0 | 121,341 |
| forwardpipe | Ordinary | 11.53 | 10.91 | 20,632.0 | 64.93 | 63.36 | 43,516.0 | 1,896,994 |
| forwardpipe | Stock | 11.77 | 11.03 | 20,088.0 | 64.10 | 62.56 | 43,526.0 | 1,896,994 |
| forwardpipe | Ownership | 11.52 | 10.87 | 22,546.0 | 26.03 | 24.90 | 33,244.0 | 121,137 |
| parallel4 | Ordinary | 10.26 | 9.59 | 20,236.0 | 65.40 | 64.07 | 44,076.0 | 1,891,939 |
| parallel4 | Stock | 10.53 | 9.80 | 19,624.0 | 66.06 | 64.54 | 43,538.0 | 1,891,939 |
| parallel4 | Ownership | 10.54 | 9.84 | 22,120.0 | 26.58 | 25.51 | 33,334.0 | 116,507 |

The sampler records the anonymous component at the first observed maximum RSS of each compiler and linker run. The other component is that sample's RSS minus its anonymous pages. Anonymous memory includes stacks and allocator pages. Neither component directly measures the Go heap. The two medians can add up to a different number than the median RSS. Counts show how many of the 24 samples contained both counters.

| Workload | Mode | Compiler anonymous KiB | Compiler other KiB | Runs | Linker anonymous KiB | Linker other KiB | Runs |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| pairqueue | Ordinary | 3,244.0 | 17,156.0 | 24 | 20,540.0 | 23,008.0 | 24 |
| pairqueue | Stock | 3,244.0 | 16,548.0 | 24 | 20,470.0 | 22,904.0 | 24 |
| pairqueue | Ownership | 3,496.0 | 18,886.0 | 24 | 15,982.0 | 17,534.0 | 24 |
| guardstream | Ordinary | 3,226.0 | 17,220.0 | 24 | 20,434.0 | 22,982.0 | 24 |
| guardstream | Stock | 3,228.0 | 16,550.0 | 24 | 20,480.0 | 22,896.0 | 24 |
| guardstream | Ownership | 3,318.0 | 19,332.0 | 24 | 15,998.0 | 17,486.0 | 24 |
| launchbatch | Ordinary | 3,518.0 | 17,342.0 | 24 | 20,766.0 | 22,994.0 | 24 |
| launchbatch | Stock | 3,532.0 | 16,614.0 | 24 | 20,456.0 | 22,938.0 | 24 |
| launchbatch | Ownership | 4,082.0 | 19,332.0 | 24 | 15,458.0 | 17,482.0 | 24 |
| seedhist | Ordinary | 3,242.0 | 17,348.0 | 24 | 20,582.0 | 23,012.0 | 24 |
| seedhist | Stock | 3,300.0 | 16,614.0 | 24 | 20,362.0 | 22,900.0 | 24 |
| seedhist | Ownership | 3,588.0 | 18,946.0 | 24 | 16,034.0 | 17,510.0 | 24 |
| listborrow | Ordinary | 3,206.0 | 17,288.0 | 24 | 20,346.0 | 23,012.0 | 24 |
| listborrow | Stock | 3,212.0 | 16,616.0 | 24 | 20,970.0 | 22,898.0 | 24 |
| listborrow | Ownership | 3,374.0 | 19,016.0 | 24 | 15,654.0 | 17,018.0 | 24 |
| splitwork | Ordinary | 3,600.0 | 17,536.0 | 24 | 20,336.0 | 23,040.0 | 24 |
| splitwork | Stock | 3,608.0 | 16,740.0 | 24 | 21,118.0 | 22,958.0 | 24 |
| splitwork | Ownership | 3,618.0 | 19,074.0 | 24 | 15,846.0 | 17,492.0 | 24 |
| guardloop | Ordinary | 3,176.0 | 17,416.0 | 24 | 20,442.0 | 22,996.0 | 24 |
| guardloop | Stock | 3,190.0 | 16,804.0 | 24 | 20,310.0 | 22,898.0 | 24 |
| guardloop | Ownership | 3,196.0 | 18,948.0 | 24 | 15,154.0 | 16,078.0 | 24 |
| retire | Ordinary | 3,368.0 | 17,438.0 | 24 | 20,422.0 | 23,002.0 | 24 |
| retire | Stock | 3,344.0 | 16,986.0 | 24 | 20,306.0 | 22,942.0 | 24 |
| retire | Ownership | 3,442.0 | 18,820.0 | 24 | 15,290.0 | 16,752.0 | 24 |
| defergrowth | Ordinary | 3,408.0 | 17,280.0 | 24 | 20,952.0 | 23,012.0 | 24 |
| defergrowth | Stock | 3,434.0 | 16,932.0 | 24 | 20,650.0 | 22,888.0 | 24 |
| defergrowth | Ownership | 3,566.0 | 19,428.0 | 24 | 15,484.0 | 16,846.0 | 24 |
| viewgrowth | Ordinary | 3,316.0 | 17,220.0 | 24 | 20,482.0 | 23,008.0 | 24 |
| viewgrowth | Stock | 3,300.0 | 16,548.0 | 24 | 20,966.0 | 22,900.0 | 24 |
| viewgrowth | Ownership | 3,572.0 | 18,818.0 | 24 | 15,522.0 | 16,858.0 | 24 |
| retain | Ordinary | 3,248.0 | 17,412.0 | 24 | 20,990.0 | 23,008.0 | 24 |
| retain | Stock | 3,274.0 | 16,740.0 | 24 | 20,992.0 | 22,898.0 | 24 |
| retain | Ownership | 3,276.0 | 18,948.0 | 24 | 15,322.0 | 16,750.0 | 24 |
| branchworkers | Ordinary | 3,596.0 | 17,218.0 | 24 | 21,084.0 | 23,036.0 | 24 |
| branchworkers | Stock | 3,598.0 | 16,672.0 | 24 | 20,596.0 | 22,886.0 | 24 |
| branchworkers | Ownership | 3,744.0 | 19,332.0 | 24 | 15,534.0 | 17,496.0 | 24 |
| recoverymap | Ordinary | 3,254.0 | 17,156.0 | 24 | 20,514.0 | 23,010.0 | 24 |
| recoverymap | Stock | 3,272.0 | 16,548.0 | 24 | 20,514.0 | 22,916.0 | 24 |
| recoverymap | Ownership | 3,224.0 | 18,726.0 | 24 | 14,914.0 | 16,772.0 | 24 |
| maptrim | Ordinary | 3,400.0 | 17,388.0 | 24 | 21,994.0 | 25,956.0 | 24 |
| maptrim | Stock | 3,440.0 | 16,652.0 | 24 | 21,956.0 | 25,856.0 | 24 |
| maptrim | Ownership | 4,240.0 | 18,960.0 | 24 | 15,822.0 | 17,316.0 | 24 |
| framehist | Ordinary | 3,242.0 | 17,284.0 | 24 | 20,672.0 | 22,988.0 | 24 |
| framehist | Stock | 3,238.0 | 16,612.0 | 24 | 20,910.0 | 22,898.0 | 24 |
| framehist | Ownership | 3,302.0 | 18,884.0 | 24 | 15,916.0 | 17,476.0 | 24 |
| lendbytes | Ordinary | 3,248.0 | 17,388.0 | 24 | 21,950.0 | 25,974.0 | 24 |
| lendbytes | Stock | 3,270.0 | 16,784.0 | 24 | 22,072.0 | 25,864.0 | 24 |
| lendbytes | Ownership | 3,240.0 | 18,898.0 | 24 | 15,722.0 | 16,910.0 | 24 |
| fieldreturn | Ordinary | 3,136.0 | 17,352.0 | 24 | 20,968.0 | 22,996.0 | 24 |
| fieldreturn | Stock | 3,100.0 | 16,486.0 | 24 | 20,484.0 | 22,874.0 | 24 |
| fieldreturn | Ownership | 3,242.0 | 18,888.0 | 24 | 15,344.0 | 16,746.0 | 24 |
| nestedborrow | Ordinary | 3,214.0 | 17,220.0 | 24 | 20,618.0 | 22,994.0 | 24 |
| nestedborrow | Stock | 3,276.0 | 16,612.0 | 24 | 20,496.0 | 22,910.0 | 24 |
| nestedborrow | Ownership | 3,446.0 | 19,036.0 | 24 | 15,160.0 | 16,060.0 | 24 |
| taskmatrix | Ordinary | 3,590.0 | 17,614.0 | 24 | 21,410.0 | 24,092.0 | 24 |
| taskmatrix | Stock | 3,594.0 | 17,258.0 | 24 | 21,560.0 | 23,976.0 | 24 |
| taskmatrix | Ownership | 3,806.0 | 19,080.0 | 24 | 15,604.0 | 17,556.0 | 24 |
| recordstage | Ordinary | 3,182.0 | 17,216.0 | 24 | 20,504.0 | 22,984.0 | 24 |
| recordstage | Stock | 3,170.0 | 16,674.0 | 24 | 20,548.0 | 22,876.0 | 24 |
| recordstage | Ownership | 3,200.0 | 18,692.0 | 24 | 15,188.0 | 16,200.0 | 24 |
| sleepresult | Ordinary | 3,428.0 | 17,382.0 | 24 | 22,276.0 | 26,934.0 | 24 |
| sleepresult | Stock | 3,440.0 | 16,648.0 | 24 | 22,198.0 | 26,794.0 | 24 |
| sleepresult | Ownership | 3,404.0 | 19,016.0 | 24 | 15,570.0 | 17,482.0 | 24 |
| buildtext | Ordinary | 4,178.0 | 17,440.0 | 24 | 21,900.0 | 25,968.0 | 24 |
| buildtext | Stock | 4,194.0 | 17,028.0 | 24 | 21,836.0 | 25,844.0 | 24 |
| buildtext | Ownership | 4,438.0 | 19,334.0 | 24 | 16,148.0 | 17,672.0 | 24 |
| replace | Ordinary | 2,404.0 | 17,352.0 | 24 | 21,168.0 | 22,948.0 | 24 |
| replace | Stock | 2,372.0 | 16,616.0 | 24 | 21,144.0 | 22,912.0 | 24 |
| replace | Ownership | 3,008.0 | 18,888.0 | 24 | 15,390.0 | 16,744.0 | 24 |
| guardpair | Ordinary | 3,336.0 | 17,346.0 | 24 | 20,418.0 | 22,974.0 | 24 |
| guardpair | Stock | 3,356.0 | 16,740.0 | 24 | 20,842.0 | 22,864.0 | 24 |
| guardpair | Ownership | 3,444.0 | 18,884.0 | 24 | 15,350.0 | 16,902.0 | 24 |
| deadlines | Ordinary | 3,488.0 | 17,444.0 | 24 | 22,356.0 | 26,896.0 | 24 |
| deadlines | Stock | 3,516.0 | 16,776.0 | 24 | 21,530.0 | 26,796.0 | 24 |
| deadlines | Ownership | 3,368.0 | 19,080.0 | 24 | 15,630.0 | 17,552.0 | 24 |
| forwardpipe | Ordinary | 3,412.0 | 17,216.0 | 24 | 20,466.0 | 23,032.0 | 24 |
| forwardpipe | Stock | 3,412.0 | 16,672.0 | 24 | 20,596.0 | 22,932.0 | 24 |
| forwardpipe | Ownership | 3,572.0 | 18,944.0 | 24 | 15,594.0 | 17,548.0 | 24 |
| parallel4 | Ordinary | 3,144.0 | 17,096.0 | 24 | 21,088.0 | 23,004.0 | 24 |
| parallel4 | Stock | 3,140.0 | 16,486.0 | 24 | 20,664.0 | 22,896.0 | 24 |
| parallel4 | Ownership | 3,236.0 | 18,884.0 | 24 | 15,946.0 | 17,482.0 | 24 |

```sh
for w in pairqueue guardstream launchbatch seedhist listborrow splitwork guardloop retire defergrowth viewgrowth retain branchworkers recoverymap maptrim framehist lendbytes fieldreturn nestedborrow taskmatrix recordstage sleepresult buildtext replace guardpair deadlines forwardpipe parallel4
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204 --sampler-cpu 1
done
```

### Resident memory during repeated work on v132

The [sustained benchmark](testdata/bench/steady.py) measures [replacement](testdata/bench/steady/replace.go) in batches of one million operations, [map churn](testdata/bench/steady/churn.go) in batches of 131,072 operations at two working set sizes and [task groups](testdata/bench/steady/workers.go) in batches of 8,192 jobs at two group widths. Each case uses 12 fresh processes per mode and measurement, four warm-up batches and 24 measured batches. Both ordinary builds must match the stock binaries byte for byte. One and four CPUs refer to the process affinity mask and GOMAXPROCS.

Throughput uses the median time for 24 batches. Latency percentiles pool 288 checkpoint intervals and include pipe and scheduling overhead. CPU time covers the entire child process, including startup and warm-up operations. A separate run blocks the child at each checkpoint while the parent reads Linux `smaps_rollup`. RSS is the median of per-process medians. It includes stacks and retained pages. It can miss peaks within a batch.

For each process, fit a line to the 24 resident sizes and report the fitted change over all 23 intervals. The upper limit uses a one-sided 95% sign bound on the median of 12 fitted changes, assuming independent runs. The preselected budget is one 4 KiB page over the measured window. The bound applies to each case separately. A short flat window cannot establish that memory stays bounded indefinitely. The allocation ledger independently checks logical lifetimes.

| Case | CPUs | Mode | Operations/s | CPU ns/op | Batch p50 ms | p95 ms | p99 ms | RSS KiB | Change KiB | Upper KiB | Budget |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| [replace-1](testdata/bench/results/linux-amd64-v132-steady-1.json) | 1 | ordinary | 97,583,125 | 10.39 | 10.133 | 11.962 | 16.546 | 6,341.0 | 10.52 | 17.56 | over |
| [replace-1](testdata/bench/results/linux-amd64-v132-steady-1.json) | 1 | stock | 98,666,656 | 10.27 | 10.007 | 12.847 | 41.727 | 6,418.0 | 10.16 | 57.56 | over |
| [replace-1](testdata/bench/results/linux-amd64-v132-steady-1.json) | 1 | ownership | 138,974,136 | 7.20 | 7.049 | 8.724 | 10.783 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v132-steady-1.json) | 1 | ordinary | 43,257,380 | 23.55 | 2.957 | 3.462 | 5.032 | 1,660.0 | 0.00 | 1.84 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v132-steady-1.json) | 1 | stock | 43,671,954 | 23.50 | 2.957 | 3.542 | 4.900 | 1,656.0 | 0.00 | 7.60 | over |
| [churn-256](testdata/bench/results/linux-amd64-v132-steady-1.json) | 1 | ownership | 64,874,263 | 15.32 | 1.937 | 2.458 | 4.318 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v132-steady-1.json) | 1 | ordinary | 35,433,858 | 28.98 | 3.611 | 4.330 | 7.380 | 1,940.0 | 0.00 | 3.20 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v132-steady-1.json) | 1 | stock | 35,629,694 | 29.13 | 3.627 | 4.156 | 5.882 | 1,940.0 | 0.00 | 2.52 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v132-steady-1.json) | 1 | ownership | 48,344,895 | 21.35 | 2.678 | 3.236 | 6.143 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v132-steady-1.json) | 1 | ordinary | 4,932,213 | 211.32 | 1.572 | 2.760 | 6.771 | 6,196.0 | 1414.18 | 1866.28 | over |
| [workers-8](testdata/bench/results/linux-amd64-v132-steady-1.json) | 1 | stock | 5,111,542 | 204.17 | 1.529 | 2.064 | 3.279 | 6,198.0 | 1456.62 | 1878.92 | over |
| [workers-8](testdata/bench/results/linux-amd64-v132-steady-1.json) | 1 | ownership | 8,933,640 | 111.62 | 0.850 | 1.329 | 2.273 | 112.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v132-steady-1.json) | 1 | ordinary | 5,179,635 | 201.64 | 1.513 | 3.315 | 5.465 | 6,407.0 | 1538.52 | 1918.04 | over |
| [workers-128](testdata/bench/results/linux-amd64-v132-steady-1.json) | 1 | stock | 5,069,451 | 204.86 | 1.470 | 2.531 | 3.833 | 6,404.0 | 1483.36 | 1921.92 | over |
| [workers-128](testdata/bench/results/linux-amd64-v132-steady-1.json) | 1 | ownership | 9,547,152 | 104.86 | 0.816 | 1.113 | 1.696 | 152.0 | 0.00 | 0.00 | pass |
| [replace-1](testdata/bench/results/linux-amd64-v132-steady-4.json) | 4 | ordinary | 90,855,100 | 12.32 | 10.686 | 14.424 | 16.804 | 7,040.0 | -50.08 | 105.24 | over |
| [replace-1](testdata/bench/results/linux-amd64-v132-steady-4.json) | 4 | stock | 89,001,955 | 12.87 | 10.689 | 15.653 | 24.989 | 7,036.0 | 67.46 | 184.32 | over |
| [replace-1](testdata/bench/results/linux-amd64-v132-steady-4.json) | 4 | ownership | 127,541,867 | 7.86 | 7.304 | 10.046 | 18.154 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v132-steady-4.json) | 4 | ordinary | 41,832,619 | 24.68 | 3.024 | 4.306 | 6.437 | 1,792.0 | 9.78 | 10.36 | over |
| [churn-256](testdata/bench/results/linux-amd64-v132-steady-4.json) | 4 | stock | 42,536,748 | 23.79 | 2.962 | 4.953 | 9.631 | 1,793.0 | 4.32 | 5.76 | over |
| [churn-256](testdata/bench/results/linux-amd64-v132-steady-4.json) | 4 | ownership | 67,727,895 | 14.79 | 1.903 | 2.253 | 2.881 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v132-steady-4.json) | 4 | ordinary | 34,019,770 | 30.77 | 3.719 | 6.391 | 8.601 | 2,076.0 | 3.50 | 8.60 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v132-steady-4.json) | 4 | stock | 34,679,585 | 30.21 | 3.656 | 4.749 | 7.836 | 2,078.0 | 3.80 | 8.60 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v132-steady-4.json) | 4 | ownership | 45,411,571 | 23.13 | 2.751 | 4.277 | 6.284 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v132-steady-4.json) | 4 | ordinary | 3,182,218 | 408.99 | 2.553 | 5.333 | 7.428 | 6,961.0 | 1704.18 | 1857.52 | over |
| [workers-8](testdata/bench/results/linux-amd64-v132-steady-4.json) | 4 | stock | 3,114,279 | 419.53 | 2.565 | 3.938 | 6.612 | 6,882.0 | 1898.16 | 2147.72 | over |
| [workers-8](testdata/bench/results/linux-amd64-v132-steady-4.json) | 4 | ownership | 9,405,048 | 106.66 | 0.853 | 1.034 | 1.822 | 108.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v132-steady-4.json) | 4 | ordinary | 4,499,001 | 320.86 | 1.783 | 3.379 | 5.146 | 7,364.0 | 1761.66 | 2065.40 | over |
| [workers-128](testdata/bench/results/linux-amd64-v132-steady-4.json) | 4 | stock | 4,692,754 | 313.85 | 1.697 | 2.811 | 3.250 | 7,294.0 | 1670.96 | 2062.92 | over |
| [workers-128](testdata/bench/results/linux-amd64-v132-steady-4.json) | 4 | ownership | 9,973,742 | 102.03 | 0.800 | 0.968 | 1.179 | 154.0 | 0.00 | 0.00 | pass |

All ten v132 ownership cases met the 4 KiB growth budget. Each measured upper bound was zero. Median resident memory ranged from 40 to 228 KiB. On one CPU, the ordinary fork met the budget in churn-256 and churn-4096. Stock Go met it in churn-4096. Exceeding the budget alone does not establish a leak.

Compared with the ordinary fork, ownership throughput rose by 33.5% to 195.6% and CPU time per operation fell by 24.8% to 73.9%. Batch p99 latency fell in nine cases. On four CPUs it rose from 16.804 to 18.154 ms for replace-1.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
```

### Matched ordinary compiler builds on v132

The distribution compiler and a locally bootstrapped compiler can differ in build settings. This [separate comparison](testdata/bench/ordinary.py) builds both compilers with the official Go 1.27.5 tools and the same flags. Both compile each workload without ownership, using the same source path, imports and command line. All 28 pairs of object files matched byte for byte. The [raw results](testdata/bench/results/linux-amd64-v132-ordinary.json) include the compiler and object hashes.

Each workload has 48 alternating pairs per measurement. Timing, peak RSS and compiler mappings use separate runs. The table compares the fork median with the stock median for each workload. Time changes are relative to stock. Memory changes are differences in KiB. Positive changes indicate higher cost. Each workload has equal weight.

| Measure | Minimum | Median | Maximum | Higher in fork out of 28 |
| --- | ---: | ---: | ---: | ---: |
| Elapsed time (%) | -3.48 | +0.23 | +5.20 | 17 |
| CPU time (%) | -3.64 | -0.10 | +5.30 | 13 |
| Peak RSS (KiB) | +138.00 | +516.00 | +764.00 | 28 |
| Anonymous at peak (KiB) | -98.00 | -2.00 | +50.00 | 7 |
| Other at peak (KiB) | +132.00 | +520.00 | +780.00 | 28 |
| Executable mapping (KiB) | -92.00 | +36.00 | +100.00 | 18 |
| Writable mapping (KiB) | +4.00 | +8.00 | +8.00 | 28 |
| Read-only mapping (KiB) | +92.00 | +476.00 | +668.00 | 28 |

Peak RSS was higher for all 28 ordinary compiler inputs. The median increase was 516 KiB across these 28 workloads. Anonymous memory at peak fell by 2 KiB at the median. In separate samples of the compiler mappings, read-only pages rose by 476 KiB, executable pages rose by 36 KiB and writable pages rose by 8 KiB at the median. The mapping samples come from separate runs and need not add up to the change in peak RSS.

The median of the per-workload changes was a 0.23% increase in elapsed time and a 0.10% decrease in CPU time. Seventeen workloads took longer and thirteen used more CPU time. Identical object files establish output compatibility on these inputs. The cost of ordinary compilation remains a release issue.

The sampler takes anonymous and other RSS from the same peak sample. It reads the compiler's own file mappings separately from Linux smaps, subtracts anonymous pages and reports the sample with the largest sum across mapping types. These samples can miss short peaks. The mapping measurements exclude dependencies and cannot be added to the peak measurements. This experiment covers direct compiler invocations. It cannot establish the cost of a full application build or rule out regressions on other inputs.

Run from the fork root with `GOROOT_BOOTSTRAP` pointing to the official release. Choose two available CPUs for the compiler and sampler.

```bash
set -eu
stock=$GOROOT_BOOTSTRAP
scratch=$(mktemp -d)
export GOMAXPROCS=2 GOAMD64=v1 CGO_ENABLED=0 GOTOOLCHAIN=local GOFLAGS=-buildvcs=false GOPROXY=off
export GOCACHE="$scratch/cache"
mkdir "$scratch/fork"
for path in bin pkg lib VERSION
do
    ln -s "$stock/$path" "$scratch/fork/$path"
done
ln -s "$PWD/src" "$scratch/fork/src"
for tree in stock fork
do
    root=$stock
    if test "$tree" = fork
    then
        root="$scratch/fork"
    fi
    (cd "$root/src" && GOROOT="$root" "$stock/bin/go" build -trimpath -gcflags='cmd/...=-dwarf=false' -o "$scratch/$tree.tool" cmd/compile)
done
unset GOROOT
cd src/cmd/compile/internal/ownership/testdata/bench
GOMAXPROCS=1 taskset -c 4 python3 ordinary.py "$stock/bin/go" "$scratch/stock.tool" "$scratch/fork.tool" --samples 48 --sampler-cpu 1 {loanstream,pairqueue,guardstream,launchbatch,seedhist,listborrow,splitwork,guardloop,retire,defergrowth,viewgrowth,retain,branchworkers,recoverymap,maptrim,framehist,lendbytes,fieldreturn,nestedborrow,taskmatrix,recordstage,sleepresult,buildtext,replace,guardpair,deadlines,forwardpipe,parallel4}/main.go
```

### Whole process and build costs on v132

The [reading stream](testdata/bench/loanstream/main.go) sends 32,768 readings to a consumer. The consumer increments the sequence number while a second field remains borrowed. One branch reads through the owner and a pointer copy. The other writes through the copy. The final receive checks that the channel closed at the expected count.

The [paired queue workload](testdata/bench/pairqueue/main.go) replaces three owners in each of 16,384 iterations. It receives two messages from a worker and calls an allocation helper between them. The program checks all three results before the next iteration.

The [guarded stream workload](testdata/bench/guardstream/main.go) receives 32,768 records and verifies their indices, checksums and total. The sender closes the channel. The last receive must avoid both field reads.

The [four page workload](testdata/bench/launchbatch/main.go) has four workers. Each performs 1,048,576 updates in a private 16 KiB page, then transfers it back to main. Two pages start with data, the other two start empty. Main checks the final value at every position.

The [histogram workload](testdata/bench/seedhist/main.go) launches 64 workers from a loop. Each receives its own index and storage, counts 65,536 samples and sends a histogram to main. Main checks every bin and verifies that every worker reported exactly once.

The [list workload](testdata/bench/listborrow/main.go) builds a chain of 262,144 nodes with an imported generic constructor. It updates each payload through an alias, checks it during removal and counts nodes processed.

The [split workload](testdata/bench/splitwork/main.go) launches 128 parents with two children each. The parent changes a bound between launches. Each child transfers one owned pointer after a barrier. The receiver checks all 256 identities.

The [loop workload](testdata/bench/guardloop/main.go) runs 262,144 scans. Half recover from a failure on one of four calls. The rest finish normally, including the case where the length test skips the failing call.

The [retirement workload](testdata/bench/retire/main.go) replaces a child record and deletes a map entry. Each of the two old payloads may be read again during return. Every four operations cover all combinations of deferred reads.

The [deferred slice workload](testdata/bench/defergrowth/main.go) grows through three arrays and varies which earlier arrays have a deferred reader. The [view workload](testdata/bench/viewgrowth/main.go) instead keeps two windows on the first array and one on the second. It checks which readers observe a write after the final growth.

The [deferred read workload](testdata/bench/retain/main.go) replaces a pointer one million times. Two deferred calls check the values saved before and halfway through the loop. The [conditional launch workload](testdata/bench/branchworkers/main.go) starts 192 parents. Each starts a child and half start a second child. Each of the 288 children allocates a distinct payload, waits at a barrier and transfers the pointer to main. Throughput counts completed transfers.

The [recovery map workload](testdata/bench/recoverymap/main.go) registers a handler, adds 4,096 entries, then raises one panic. The handler recovers, checks every entry and clears the map. The reported rate counts entries checked.

The [byte reader](testdata/bench/lendbytes/main.go) sums all 4,096 bytes of an owned string once per operation. The string is built once for 32,768 calls. The allocation ledger checks that the calls need no extra heap storage.

The [worker histogram](testdata/bench/framehist/main.go) allocates a fresh 256-entry table per batch. An operation comprises 16 input exchanges, counting equal pairs and one result exchange. The [ledger](ledger_linux_amd64_test.go) checks that the worker releases each table before acquiring the next.

The [normalization workload](testdata/bench/maptrim/main.go) repairs malformed UTF-8, trims with a stateful predicate and maps the remaining runes. One operation covers all three calls and checks their results. The ledger records three allocations per iteration, at most two live at once.

The [field return workload](testdata/bench/fieldreturn/main.go) calls two functions that borrow different array elements from a 16 KiB owner. Each of the million iterations updates both totals through the returned pointers.

The [nested borrow workload](testdata/bench/nestedborrow/main.go) makes a million calls. Each call borrows array elements in a loop, updates two counters through methods and selects a counter by branch. The [task matrix workload](testdata/bench/taskmatrix/main.go) computes 4,097 results from two rows of a heap allocation and one stack element. Workers receive the selected scalar values. Each result counts as one iteration.

The [staging workload](testdata/bench/recordstage/main.go) runs 262,144 parallel assignments with nested records, fresh literals and repeated destinations. The [sleep workload](testdata/bench/sleepresult/main.go) forwards two results through 64 recursive calls for each of 2,048 waits. The [text workload](testdata/bench/buildtext/main.go) builds 131,072 labels and checks that each snapshot survives a reset and overwrite. The [replacement workload](testdata/bench/replace/main.go) measures one million owner replacements on a single thread.

The [acquisition workload](testdata/bench/guardpair/main.go) counts calls that replace two owners. Each round includes a successful replacement and a failure at each of the two acquisitions.

The [deadline workload](testdata/bench/deadlines/main.go) counts 4,096 sleeps and channel transfers across 64 workers. Each worker requests one to seven microseconds. The receiver checks each worker's sequence independently of the order in which timers expire. The elapsed time includes kernel wakeups and scheduler delays.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. After each spawn the sampler moves to CPU 1 while the child stays on CPU 4. Earlier runs with both processes pinned to the same CPU could observe only the launch of a short workload. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [loanstream](testdata/bench/results/linux-amd64-v132-loanstream.json) | Ordinary | 3.48 (3.424–3.519) | 4.46 | 6.70 | 3.17 | 90.5 | 2,194.0 (24/24) | 9,417,223 | 10.44 |
| [loanstream](testdata/bench/results/linux-amd64-v132-loanstream.json) | Stock | 3.46 (3.413–3.512) | 4.40 | 6.46 | 3.16 | 90.8 | 2,182.0 (24/24) | 9,462,335 | 11.37 |
| [loanstream](testdata/bench/results/linux-amd64-v132-loanstream.json) | Ownership | 2.07 (2.051–2.098) | 2.92 | 4.94 | 1.87 | 88.9 | 102.0 (24/24) | 15,814,260 | 11.29 |
| [pairqueue](testdata/bench/results/linux-amd64-v132-pairqueue.json) | Ordinary | 5.55 (5.466–5.636) | 7.24 | 8.33 | 5.23 | 91.2 | 2,050.0 (24/24) | 2,953,727 | 10.31 |
| [pairqueue](testdata/bench/results/linux-amd64-v132-pairqueue.json) | Stock | 5.54 (5.470–5.615) | 7.36 | 8.34 | 5.24 | 94.2 | 2,044.0 (24/24) | 2,956,840 | 11.17 |
| [pairqueue](testdata/bench/results/linux-amd64-v132-pairqueue.json) | Ownership | 2.97 (2.919–3.004) | 3.54 | 4.38 | 2.74 | 92.9 | 96.0 (24/24) | 5,516,748 | 10.92 |
| [guardstream](testdata/bench/results/linux-amd64-v132-guardstream.json) | Ordinary | 3.29 (3.254–3.333) | 4.38 | 5.88 | 2.98 | 90.7 | 2,184.0 (24/24) | 9,945,675 | 10.22 |
| [guardstream](testdata/bench/results/linux-amd64-v132-guardstream.json) | Stock | 3.28 (3.238–3.340) | 4.08 | 6.33 | 2.99 | 90.7 | 2,188.0 (24/24) | 10,000,267 | 10.95 |
| [guardstream](testdata/bench/results/linux-amd64-v132-guardstream.json) | Ownership | 2.03 (2.007–2.064) | 2.57 | 3.63 | 1.83 | 90.6 | 96.0 (24/24) | 16,127,254 | 10.06 |
| [launchbatch](testdata/bench/results/linux-amd64-v132-launchbatch.json) | Ordinary | 4.30 (4.244–4.357) | 5.16 | 6.62 | 4.02 | 93.3 | 1,744.0 (24/24) | 975,643,370 | 11.78 |
| [launchbatch](testdata/bench/results/linux-amd64-v132-launchbatch.json) | Stock | 4.30 (4.249–4.367) | 5.64 | 8.06 | 4.01 | 93.2 | 1,744.0 (24/24) | 974,718,191 | 12.51 |
| [launchbatch](testdata/bench/results/linux-amd64-v132-launchbatch.json) | Ownership | 3.52 (3.491–3.541) | 4.03 | 4.25 | 3.32 | 94.4 | 208.0 (24/24) | 1,192,638,539 | 12.70 |
| [seedhist](testdata/bench/results/linux-amd64-v132-seedhist.json) | Ordinary | 4.40 (4.362–4.494) | 6.20 | 10.26 | 4.11 | 92.0 | 1,984.0 (24/24) | 953,365,205 | 9.96 |
| [seedhist](testdata/bench/results/linux-amd64-v132-seedhist.json) | Stock | 4.42 (4.375–4.463) | 5.45 | 6.76 | 4.12 | 93.3 | 1,986.0 (24/24) | 949,090,657 | 10.58 |
| [seedhist](testdata/bench/results/linux-amd64-v132-seedhist.json) | Ownership | 3.19 (3.142–3.212) | 4.04 | 5.52 | 2.99 | 88.1 | 880.0 (24/24) | 1,313,164,332 | 11.04 |
| [listborrow](testdata/bench/results/linux-amd64-v132-listborrow.json) | Ordinary | 7.99 (7.937–8.060) | 9.25 | 12.00 | 7.57 | 94.5 | 6,038.0 (24/24) | 32,790,207 | 9.34 |
| [listborrow](testdata/bench/results/linux-amd64-v132-listborrow.json) | Stock | 7.99 (7.919–8.071) | 10.20 | 16.56 | 7.58 | 92.3 | 6,036.0 (24/24) | 32,810,802 | 10.05 |
| [listborrow](testdata/bench/results/linux-amd64-v132-listborrow.json) | Ownership | 1.28 (1.254–1.299) | 1.58 | 1.82 | 1.08 | 84.8 | 2,152.0 (24/24) | 205,318,185 | 10.36 |
| [splitwork](testdata/bench/results/linux-amd64-v132-splitwork.json) | Ordinary | 1.59 (1.564–1.608) | 1.97 | 3.17 | 1.30 | 81.9 | 2,388.0 (24/24) | 161,468 | 11.44 |
| [splitwork](testdata/bench/results/linux-amd64-v132-splitwork.json) | Stock | 1.57 (1.557–1.598) | 2.29 | 3.85 | 1.30 | 72.7 | 2,388.0 (24/24) | 162,665 | 12.07 |
| [splitwork](testdata/bench/results/linux-amd64-v132-splitwork.json) | Ownership | 1.71 (1.688–1.736) | 2.38 | 3.77 | 1.51 | 88.7 | 1,376.0 (24/24) | 150,026 | 11.44 |
| [guardloop](testdata/bench/results/linux-amd64-v132-guardloop.json) | Ordinary | 29.63 (29.279–29.925) | 36.49 | 53.78 | 29.15 | 97.4 | 1,662.0 (24/24) | 8,847,550 | 10.10 |
| [guardloop](testdata/bench/results/linux-amd64-v132-guardloop.json) | Stock | 29.92 (29.510–30.298) | 36.42 | 42.76 | 29.44 | 96.8 | 1,660.0 (24/24) | 8,761,506 | 11.02 |
| [guardloop](testdata/bench/results/linux-amd64-v132-guardloop.json) | Ownership | 2.66 (2.620–2.698) | 3.53 | 5.39 | 2.46 | 92.5 | 20.0 (24/24) | 98,462,093 | 10.12 |
| [retire](testdata/bench/results/linux-amd64-v132-retire.json) | Ordinary | 12.28 (12.177–12.429) | 14.28 | 18.92 | 11.87 | 96.5 | 5,372.0 (24/24) | 10,670,875 | 10.54 |
| [retire](testdata/bench/results/linux-amd64-v132-retire.json) | Stock | 12.47 (12.309–12.607) | 14.48 | 26.11 | 12.05 | 94.6 | 5,380.0 (24/24) | 10,507,318 | 11.28 |
| [retire](testdata/bench/results/linux-amd64-v132-retire.json) | Ownership | 3.59 (3.554–3.639) | 4.35 | 5.63 | 3.39 | 94.5 | 24.0 (24/24) | 36,514,624 | 9.95 |
| [defergrowth](testdata/bench/results/linux-amd64-v132-defergrowth.json) | Ordinary | 9.67 (9.591–9.763) | 11.18 | 12.72 | 9.23 | 95.4 | 6,490.0 (24/24) | 6,778,069 | 10.53 |
| [defergrowth](testdata/bench/results/linux-amd64-v132-defergrowth.json) | Stock | 9.71 (9.594–9.843) | 11.36 | 14.88 | 9.25 | 95.3 | 6,552.0 (24/24) | 6,750,788 | 11.52 |
| [defergrowth](testdata/bench/results/linux-amd64-v132-defergrowth.json) | Ownership | 5.61 (5.560–5.649) | 6.34 | 7.08 | 5.39 | 96.3 | 36.0 (24/24) | 11,689,888 | 10.56 |
| [viewgrowth](testdata/bench/results/linux-amd64-v132-viewgrowth.json) | Ordinary | 9.24 (9.141–9.334) | 10.67 | 11.39 | 8.81 | 95.4 | 6,520.0 (24/24) | 7,095,548 | 9.35 |
| [viewgrowth](testdata/bench/results/linux-amd64-v132-viewgrowth.json) | Stock | 9.24 (9.084–9.306) | 11.86 | 15.01 | 8.82 | 94.7 | 6,552.0 (24/24) | 7,090,148 | 9.85 |
| [viewgrowth](testdata/bench/results/linux-amd64-v132-viewgrowth.json) | Ownership | 5.15 (5.131–5.185) | 6.12 | 7.84 | 4.96 | 96.2 | 36.0 (24/24) | 12,720,006 | 9.98 |
| [retain](testdata/bench/results/linux-amd64-v132-retain.json) | Ordinary | 11.54 (11.441–11.627) | 14.39 | 17.81 | 11.08 | 96.1 | 5,980.0 (24/24) | 86,652,954 | 10.25 |
| [retain](testdata/bench/results/linux-amd64-v132-retain.json) | Stock | 11.46 (11.378–11.606) | 14.79 | 18.78 | 11.02 | 95.9 | 6,124.0 (24/24) | 87,257,762 | 10.88 |
| [retain](testdata/bench/results/linux-amd64-v132-retain.json) | Ownership | 7.98 (7.907–8.039) | 9.94 | 17.21 | 7.77 | 96.6 | 24.0 (24/24) | 125,290,730 | 9.76 |
| [branchworkers](testdata/bench/results/linux-amd64-v132-branchworkers.json) | Ordinary | 1.63 (1.603–1.650) | 2.08 | 2.73 | 1.35 | 82.9 | 2,480.0 (24/24) | 177,006 | 11.04 |
| [branchworkers](testdata/bench/results/linux-amd64-v132-branchworkers.json) | Stock | 1.61 (1.597–1.638) | 2.05 | 2.93 | 1.33 | 82.4 | 2,480.0 (24/24) | 178,867 | 11.85 |
| [branchworkers](testdata/bench/results/linux-amd64-v132-branchworkers.json) | Ownership | 1.76 (1.740–1.775) | 2.02 | 2.72 | 1.56 | 89.3 | 1,448 (23/24) | 163,868 | 11.48 |
| [recoverymap](testdata/bench/results/linux-amd64-v132-recoverymap.json) | Ordinary | 1.41 (1.394–1.424) | 1.69 | 2.02 | 1.14 | 72.9 | 1,988.0 (24/24) | 2,913,465 | 9.18 |
| [recoverymap](testdata/bench/results/linux-amd64-v132-recoverymap.json) | Stock | 1.40 (1.391–1.416) | 1.65 | 1.79 | 1.14 | 81.3 | 1,988.0 (24/24) | 2,923,628 | 9.94 |
| [recoverymap](testdata/bench/results/linux-amd64-v132-recoverymap.json) | Ownership | 0.57 (0.568–0.583) | 0.71 | 0.84 | 0.40 | 68.5 | 208.0 (24/24) | 7,158,974 | 8.70 |
| [maptrim](testdata/bench/results/linux-amd64-v132-maptrim.json) | Ordinary | 8.57 (8.508–8.636) | 9.95 | 14.30 | 8.22 | 93.5 | 3,288.0 (24/24) | 7,644,088 | 9.24 |
| [maptrim](testdata/bench/results/linux-amd64-v132-maptrim.json) | Stock | 8.55 (8.488–8.627) | 9.67 | 15.56 | 8.22 | 94.9 | 3,276.0 (24/24) | 7,664,304 | 9.84 |
| [maptrim](testdata/bench/results/linux-amd64-v132-maptrim.json) | Ownership | 6.31 (6.256–6.352) | 8.92 | 10.02 | 6.11 | 96.2 | 44.0 (24/24) | 10,389,444 | 13.60 |
| [framehist](testdata/bench/results/linux-amd64-v132-framehist.json) | Ordinary | 14.70 (14.567–14.796) | 17.88 | 22.13 | 14.20 | 96.7 | 6,368.0 (24/24) | 557,329 | 9.91 |
| [framehist](testdata/bench/results/linux-amd64-v132-framehist.json) | Stock | 14.61 (14.499–14.790) | 18.78 | 41.40 | 14.11 | 95.0 | 6,328.0 (24/24) | 560,706 | 10.45 |
| [framehist](testdata/bench/results/linux-amd64-v132-framehist.json) | Ownership | 8.10 (8.051–8.166) | 9.68 | 12.37 | 7.89 | 95.0 | 104.0 (24/24) | 1,010,962 | 9.68 |
| [lendbytes](testdata/bench/results/linux-amd64-v132-lendbytes.json) | Ordinary | 49.33 (49.066–49.638) | 57.21 | 106.38 | 48.88 | 97.6 | 1,708.0 (24/24) | 664,320 | 8.96 |
| [lendbytes](testdata/bench/results/linux-amd64-v132-lendbytes.json) | Stock | 49.10 (48.824–49.522) | 54.66 | 60.10 | 48.59 | 98.7 | 1,708.0 (24/24) | 667,381 | 9.62 |
| [lendbytes](testdata/bench/results/linux-amd64-v132-lendbytes.json) | Ownership | 47.12 (46.944–47.476) | 54.26 | 88.66 | 46.88 | 98.6 | 48.0 (24/24) | 695,472 | 9.52 |
| [fieldreturn](testdata/bench/results/linux-amd64-v132-fieldreturn.json) | Ordinary | 6.13 (6.045–6.198) | 7.93 | 10.84 | 5.81 | 94.6 | 1,664.0 (24/24) | 163,178,402 | 8.97 |
| [fieldreturn](testdata/bench/results/linux-amd64-v132-fieldreturn.json) | Stock | 6.13 (6.048–6.184) | 8.27 | 10.06 | 5.78 | 90.6 | 1,664.0 (24/24) | 163,205,752 | 9.68 |
| [fieldreturn](testdata/bench/results/linux-amd64-v132-fieldreturn.json) | Ownership | 4.33 (4.307–4.369) | 4.96 | 6.55 | 4.12 | 95.4 | 28.0 (24/24) | 230,685,483 | 9.79 |
| [nestedborrow](testdata/bench/results/linux-amd64-v132-nestedborrow.json) | Ordinary | 7.09 (7.024–7.144) | 9.07 | 14.11 | 6.76 | 90.2 | 1,656.0 (24/24) | 141,072,923 | 10.06 |
| [nestedborrow](testdata/bench/results/linux-amd64-v132-nestedborrow.json) | Stock | 7.23 (7.184–7.286) | 8.33 | 9.79 | 6.93 | 95.6 | 1,656.0 (24/24) | 138,255,755 | 10.83 |
| [nestedborrow](testdata/bench/results/linux-amd64-v132-nestedborrow.json) | Ownership | 5.81 (5.756–5.867) | 6.87 | 16.51 | 5.59 | 93.6 | 20.0 (24/24) | 172,069,728 | 10.68 |
| [taskmatrix](testdata/bench/results/linux-amd64-v132-taskmatrix.json) | Ordinary | 6.73 (6.665–6.848) | 8.23 | 12.44 | 6.20 | 89.6 | 12,552.0 (24/24) | 608,923 | 9.92 |
| [taskmatrix](testdata/bench/results/linux-amd64-v132-taskmatrix.json) | Stock | 6.80 (6.718–6.883) | 7.72 | 9.06 | 6.25 | 91.7 | 12,552.0 (24/24) | 602,745 | 10.61 |
| [taskmatrix](testdata/bench/results/linux-amd64-v132-taskmatrix.json) | Ownership | 0.79 (0.785–0.801) | 0.96 | 1.18 | 0.60 | 76.3 | 192.0 (24/24) | 5,180,938 | 11.82 |
| [recordstage](testdata/bench/results/linux-amd64-v132-recordstage.json) | Ordinary | 13.16 (13.000–13.270) | 15.47 | 21.56 | 12.65 | 96.1 | 6,480.0 (24/24) | 19,914,436 | 9.33 |
| [recordstage](testdata/bench/results/linux-amd64-v132-recordstage.json) | Stock | 12.95 (12.834–13.158) | 15.26 | 17.70 | 12.48 | 96.3 | 6,454.0 (24/24) | 20,238,548 | 9.93 |
| [recordstage](testdata/bench/results/linux-amd64-v132-recordstage.json) | Ownership | 0.81 (0.807–0.829) | 1.04 | 1.63 | 0.62 | 77.6 | 20.0 (24/24) | 322,132,278 | 9.38 |
| [sleepresult](testdata/bench/results/linux-amd64-v132-sleepresult.json) | Ordinary | 2.73 (2.674–2.774) | 3.31 | 4.07 | 2.45 | 89.5 | 1,796.0 (24/24) | 750,520 | 9.75 |
| [sleepresult](testdata/bench/results/linux-amd64-v132-sleepresult.json) | Stock | 2.66 (2.620–2.708) | 3.27 | 4.35 | 2.37 | 89.2 | 1,796.0 (24/24) | 768,561 | 10.58 |
| [sleepresult](testdata/bench/results/linux-amd64-v132-sleepresult.json) | Ownership | 2.15 (2.109–2.196) | 2.63 | 4.26 | 1.95 | 90.9 | 372.0 (24/24) | 954,396 | 10.39 |
| [buildtext](testdata/bench/results/linux-amd64-v132-buildtext.json) | Ordinary | 10.38 (10.324–10.472) | 11.64 | 16.01 | 9.92 | 95.6 | 5,884.0 (24/24) | 12,631,864 | 12.03 |
| [buildtext](testdata/bench/results/linux-amd64-v132-buildtext.json) | Stock | 10.41 (10.340–10.474) | 12.38 | 18.11 | 9.95 | 93.4 | 5,884.0 (24/24) | 12,592,660 | 13.01 |
| [buildtext](testdata/bench/results/linux-amd64-v132-buildtext.json) | Ownership | 3.39 (3.368–3.421) | 4.00 | 5.21 | 3.19 | 94.0 | 220.0 (24/24) | 38,647,018 | 13.45 |
| [replace](testdata/bench/results/linux-amd64-v132-replace.json) | Ordinary | 11.15 (11.091–11.209) | 12.35 | 15.97 | 10.73 | 93.1 | 6,088.0 (24/24) | 89,698,206 | 7.25 |
| [replace](testdata/bench/results/linux-amd64-v132-replace.json) | Stock | 11.16 (11.106–11.212) | 12.32 | 25.32 | 10.76 | 93.9 | 6,074.0 (24/24) | 89,623,921 | 7.85 |
| [replace](testdata/bench/results/linux-amd64-v132-replace.json) | Ownership | 7.10 (7.067–7.137) | 7.67 | 11.33 | 6.92 | 92.7 | 24.0 (24/24) | 140,851,052 | 8.11 |
| [guardpair](testdata/bench/results/linux-amd64-v132-guardpair.json) | Ordinary | 11.37 (11.303–11.477) | 12.74 | 15.49 | 11.03 | 95.3 | 3,100.0 (24/24) | 4,322,263 | 10.22 |
| [guardpair](testdata/bench/results/linux-amd64-v132-guardpair.json) | Stock | 11.34 (11.248–11.430) | 13.02 | 23.39 | 11.02 | 93.6 | 3,102.0 (24/24) | 4,334,732 | 11.04 |
| [guardpair](testdata/bench/results/linux-amd64-v132-guardpair.json) | Ownership | 1.59 (1.584–1.611) | 1.87 | 2.16 | 1.40 | 88.2 | 24.0 (24/24) | 30,832,345 | 9.98 |
| [deadlines](testdata/bench/results/linux-amd64-v132-deadlines.json) | Ordinary | 9.76 (9.594–10.201) | 13.74 | 21.61 | 3.22 | 32.6 | 1,820.0 (24/24) | 419,500 | 10.11 |
| [deadlines](testdata/bench/results/linux-amd64-v132-deadlines.json) | Stock | 9.92 (9.595–10.309) | 13.68 | 15.63 | 3.19 | 32.7 | 1,820.0 (24/24) | 412,880 | 10.85 |
| [deadlines](testdata/bench/results/linux-amd64-v132-deadlines.json) | Ownership | 2.76 (2.730–2.783) | 3.24 | 4.96 | 2.42 | 81.9 | 392.0 (24/24) | 1,485,435 | 10.25 |
| [forwardpipe](testdata/bench/results/linux-amd64-v132-forwardpipe.json) | Ordinary | 11.79 (11.667–11.889) | 14.52 | 17.01 | 11.38 | 96.2 | 2,740.0 (24/24) | 2,779,990 | 11.35 |
| [forwardpipe](testdata/bench/results/linux-amd64-v132-forwardpipe.json) | Stock | 11.82 (11.717–12.028) | 14.87 | 18.59 | 11.43 | 94.9 | 2,740.0 (24/24) | 2,772,505 | 12.16 |
| [forwardpipe](testdata/bench/results/linux-amd64-v132-forwardpipe.json) | Ownership | 6.57 (6.490–6.630) | 7.64 | 8.58 | 6.33 | 96.6 | 116.0 (24/24) | 4,986,586 | 11.56 |
| [parallel4](testdata/bench/results/linux-amd64-v132-parallel4.json) | Ordinary | 39.30 (39.042–39.738) | 49.11 | 82.51 | 38.79 | 97.0 | 1,668.0 (24/24) | 1,628,455,467 | 9.68 |
| [parallel4](testdata/bench/results/linux-amd64-v132-parallel4.json) | Stock | 39.37 (39.081–39.656) | 48.32 | 69.82 | 38.88 | 98.0 | 1,664.0 (24/24) | 1,625,715,878 | 10.31 |
| [parallel4](testdata/bench/results/linux-amd64-v132-parallel4.json) | Ownership | 18.90 (18.783–19.029) | 25.55 | 53.29 | 18.63 | 95.2 | 124.0 (24/24) | 3,386,900,068 | 9.86 |

Across the 28 v132 workloads, ownership mode used less median CPU time and elapsed time than the ordinary fork in 26. Sampled median peak RSS was lower in all 28. The sampler observed at least 23 of 24 runs in each configuration. The measurements include process startup on one CPU.

The reading stream took 2.07 ms with ownership and 3.48 ms in ordinary mode. Sampled median peak RSS fell from 2,194 to 102 KiB. Both nested worker groups still took longer. Median elapsed time rose from 1.59 to 1.71 ms for splitwork and from 1.63 to 1.76 ms for branchworkers. The p99 latency increased in splitwork (3.17 to 3.77 ms), nestedborrow (14.11 to 16.51 ms) and sleepresult (4.07 to 4.26 ms).

Compiling the main package took longer in 21 cases, less time in six and the same time to the reported precision in one. The largest relative increase was maptrim, from 9.24 to 13.60 ms. All 28 ownership executables were smaller and linked faster.

With ownership disabled, all 28 executables matched stock Go 1.27.5 byte for byte. Compared with the distribution toolchain, the median relative change in compilation time was −6.8% and the median relative change in compiler peak RSS was +2.4%. The [matched compiler comparison](#matched-ordinary-compiler-builds-on-v132) controls for compiler build settings.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| loanstream | Ordinary | 10.44 | 9.97 | 20,478.0 | 68.30 | 67.11 | 43,400.0 | 1,892,678 |
| loanstream | Stock | 11.37 | 10.65 | 19,920.0 | 67.91 | 66.56 | 43,524.0 | 1,892,678 |
| loanstream | Ownership | 11.29 | 10.74 | 22,356.0 | 27.16 | 25.95 | 33,358.0 | 121,047 |
| pairqueue | Ordinary | 10.31 | 9.93 | 20,228.0 | 68.28 | 67.05 | 43,836.0 | 1,892,430 |
| pairqueue | Stock | 11.17 | 10.49 | 19,792.0 | 68.70 | 67.32 | 43,782.0 | 1,892,430 |
| pairqueue | Ownership | 10.92 | 10.47 | 22,318.0 | 26.80 | 25.61 | 33,324.0 | 116,493 |
| guardstream | Ordinary | 10.22 | 9.76 | 20,274.0 | 67.52 | 66.25 | 43,442.0 | 1,892,902 |
| guardstream | Stock | 10.95 | 10.32 | 19,776.0 | 68.23 | 66.86 | 43,240.0 | 1,892,902 |
| guardstream | Ownership | 10.06 | 9.57 | 22,536.0 | 26.25 | 25.25 | 33,218.0 | 116,839 |
| launchbatch | Ordinary | 11.78 | 11.36 | 20,782.0 | 64.98 | 63.89 | 43,634.0 | 1,896,632 |
| launchbatch | Stock | 12.51 | 11.84 | 20,318.0 | 66.26 | 64.83 | 43,286.0 | 1,896,632 |
| launchbatch | Ownership | 12.70 | 12.19 | 23,336.0 | 26.18 | 24.99 | 32,986.0 | 121,256 |
| seedhist | Ordinary | 9.96 | 9.52 | 20,414.0 | 66.46 | 65.25 | 43,540.0 | 1,892,317 |
| seedhist | Stock | 10.58 | 9.92 | 19,936.0 | 67.78 | 66.34 | 44,302.0 | 1,892,317 |
| seedhist | Ownership | 11.04 | 10.53 | 22,364.0 | 26.15 | 25.16 | 33,458.0 | 116,690 |
| listborrow | Ordinary | 9.34 | 8.94 | 20,348.0 | 64.11 | 62.93 | 43,416.0 | 1,892,748 |
| listborrow | Stock | 10.05 | 9.44 | 19,880.0 | 65.18 | 63.70 | 44,042.0 | 1,892,748 |
| listborrow | Ownership | 10.36 | 9.88 | 22,314.0 | 24.07 | 23.05 | 32,470.0 | 61,692 |
| splitwork | Ordinary | 11.44 | 11.00 | 21,036.0 | 64.05 | 62.91 | 43,548.0 | 1,896,973 |
| splitwork | Stock | 12.07 | 11.44 | 20,456.0 | 65.60 | 64.45 | 44,068.0 | 1,896,973 |
| splitwork | Ownership | 11.44 | 11.02 | 22,692.0 | 26.37 | 25.44 | 33,024.0 | 123,179 |
| guardloop | Ordinary | 10.10 | 9.68 | 20,488.0 | 69.11 | 67.97 | 43,680.0 | 1,891,802 |
| guardloop | Stock | 11.02 | 10.22 | 19,996.0 | 70.96 | 69.50 | 43,448.0 | 1,891,802 |
| guardloop | Ownership | 10.12 | 9.55 | 22,044.0 | 24.75 | 23.71 | 31,326.0 | 42,233 |
| retire | Ordinary | 10.54 | 10.08 | 20,552.0 | 63.33 | 62.00 | 43,368.0 | 1,903,678 |
| retire | Stock | 11.28 | 10.65 | 20,308.0 | 64.12 | 62.83 | 43,404.0 | 1,903,678 |
| retire | Ownership | 9.95 | 9.54 | 22,124.0 | 23.47 | 22.46 | 32,056.0 | 50,378 |
| defergrowth | Ordinary | 10.53 | 10.10 | 20,638.0 | 65.41 | 63.94 | 43,416.0 | 1,892,327 |
| defergrowth | Stock | 11.52 | 10.84 | 20,534.0 | 65.74 | 64.43 | 43,216.0 | 1,892,327 |
| defergrowth | Ownership | 10.56 | 10.07 | 22,764.0 | 23.69 | 22.68 | 32,272.0 | 61,899 |
| viewgrowth | Ordinary | 9.35 | 9.00 | 20,376.0 | 61.70 | 60.59 | 43,284.0 | 1,891,897 |
| viewgrowth | Stock | 9.85 | 9.32 | 19,850.0 | 62.27 | 60.72 | 43,526.0 | 1,891,897 |
| viewgrowth | Ownership | 9.98 | 9.57 | 22,214.0 | 23.02 | 22.12 | 32,306.0 | 57,775 |
| retain | Ordinary | 10.25 | 9.74 | 20,546.0 | 63.99 | 63.01 | 44,148.0 | 1,892,162 |
| retain | Stock | 10.88 | 10.16 | 20,024.0 | 64.96 | 63.60 | 43,866.0 | 1,892,162 |
| retain | Ownership | 9.76 | 9.31 | 22,108.0 | 23.60 | 22.68 | 32,062.0 | 50,330 |
| branchworkers | Ordinary | 11.04 | 10.64 | 20,658.0 | 62.31 | 60.93 | 43,822.0 | 1,897,110 |
| branchworkers | Stock | 11.85 | 11.26 | 20,280.0 | 62.34 | 61.09 | 43,738.0 | 1,897,110 |
| branchworkers | Ownership | 11.48 | 11.05 | 22,966.0 | 25.17 | 24.15 | 33,134.0 | 122,367 |
| recoverymap | Ordinary | 9.18 | 8.85 | 20,248.0 | 62.76 | 61.48 | 43,630.0 | 1,902,224 |
| recoverymap | Stock | 9.94 | 9.45 | 19,812.0 | 63.52 | 62.23 | 43,320.0 | 1,902,224 |
| recoverymap | Ownership | 8.70 | 8.37 | 21,768.0 | 22.88 | 21.96 | 32,154.0 | 63,196 |
| maptrim | Ordinary | 9.24 | 8.84 | 20,788.0 | 68.37 | 66.97 | 47,960.0 | 1,924,778 |
| maptrim | Stock | 9.84 | 9.27 | 20,122.0 | 69.18 | 67.69 | 47,768.0 | 1,924,778 |
| maptrim | Ownership | 13.60 | 13.09 | 23,176.0 | 24.52 | 23.54 | 32,996.0 | 70,521 |
| framehist | Ordinary | 9.91 | 9.54 | 20,372.0 | 64.26 | 63.10 | 44,246.0 | 1,892,404 |
| framehist | Stock | 10.45 | 9.81 | 19,844.0 | 65.41 | 64.34 | 44,206.0 | 1,892,404 |
| framehist | Ownership | 9.68 | 9.24 | 22,042.0 | 25.63 | 24.59 | 33,402.0 | 116,582 |
| lendbytes | Ordinary | 8.96 | 8.55 | 20,546.0 | 67.12 | 65.94 | 48,126.0 | 1,914,758 |
| lendbytes | Stock | 9.62 | 9.00 | 20,068.0 | 67.43 | 65.89 | 48,014.0 | 1,914,758 |
| lendbytes | Ownership | 9.52 | 9.04 | 22,036.0 | 24.13 | 23.09 | 32,582.0 | 67,681 |
| fieldreturn | Ordinary | 8.97 | 8.55 | 20,378.0 | 67.07 | 65.69 | 44,288.0 | 1,891,931 |
| fieldreturn | Stock | 9.68 | 9.02 | 19,610.0 | 68.48 | 67.14 | 44,252.0 | 1,891,931 |
| fieldreturn | Ownership | 9.79 | 9.26 | 22,046.0 | 24.32 | 23.26 | 32,050.0 | 50,395 |
| nestedborrow | Ordinary | 10.06 | 9.61 | 20,312.0 | 64.72 | 63.45 | 43,762.0 | 1,892,137 |
| nestedborrow | Stock | 10.83 | 10.12 | 19,890.0 | 65.13 | 63.88 | 43,578.0 | 1,892,137 |
| nestedborrow | Ownership | 10.68 | 10.14 | 22,264.0 | 23.54 | 22.53 | 31,208.0 | 42,329 |
| taskmatrix | Ordinary | 9.92 | 9.47 | 21,206.0 | 64.05 | 62.78 | 45,678.0 | 1,910,117 |
| taskmatrix | Stock | 10.61 | 9.93 | 20,808.0 | 64.86 | 63.35 | 45,434.0 | 1,910,117 |
| taskmatrix | Ownership | 11.82 | 11.28 | 22,778.0 | 26.03 | 24.92 | 33,334.0 | 121,062 |
| recordstage | Ordinary | 9.33 | 8.92 | 20,240.0 | 65.55 | 64.20 | 44,102.0 | 1,891,919 |
| recordstage | Stock | 9.93 | 9.25 | 19,816.0 | 66.24 | 64.85 | 44,030.0 | 1,891,919 |
| recordstage | Ownership | 9.38 | 8.87 | 21,728.0 | 23.84 | 22.76 | 31,462.0 | 42,382 |
| sleepresult | Ordinary | 9.75 | 9.30 | 20,776.0 | 71.43 | 70.20 | 49,330.0 | 1,953,185 |
| sleepresult | Stock | 10.58 | 9.92 | 20,082.0 | 72.55 | 71.09 | 49,080.0 | 1,953,185 |
| sleepresult | Ownership | 10.39 | 9.92 | 22,356.0 | 26.40 | 25.27 | 33,090.0 | 122,013 |
| buildtext | Ordinary | 12.03 | 11.58 | 21,572.0 | 69.22 | 67.79 | 47,984.0 | 1,912,107 |
| buildtext | Stock | 13.01 | 12.27 | 21,126.0 | 68.51 | 66.88 | 47,892.0 | 1,912,107 |
| buildtext | Ownership | 13.45 | 12.94 | 23,482.0 | 26.49 | 25.48 | 33,636.0 | 133,293 |
| replace | Ordinary | 7.25 | 6.95 | 19,642.0 | 59.96 | 58.81 | 43,758.0 | 1,891,570 |
| replace | Stock | 7.85 | 7.36 | 18,988.0 | 60.80 | 59.58 | 43,214.0 | 1,891,570 |
| replace | Ownership | 8.11 | 7.74 | 21,788.0 | 22.58 | 21.63 | 32,190.0 | 50,010 |
| guardpair | Ordinary | 10.22 | 9.81 | 20,596.0 | 62.14 | 60.77 | 43,652.0 | 1,892,486 |
| guardpair | Stock | 11.04 | 10.42 | 20,088.0 | 65.34 | 63.87 | 43,506.0 | 1,892,486 |
| guardpair | Ownership | 9.98 | 9.48 | 22,188.0 | 23.38 | 22.32 | 32,158.0 | 50,729 |
| deadlines | Ordinary | 10.11 | 9.71 | 20,828.0 | 69.51 | 68.28 | 49,134.0 | 1,953,093 |
| deadlines | Stock | 10.85 | 10.27 | 20,294.0 | 69.78 | 68.41 | 48,950.0 | 1,953,093 |
| deadlines | Ownership | 10.25 | 9.74 | 22,360.0 | 25.63 | 24.63 | 33,318.0 | 121,341 |
| forwardpipe | Ordinary | 11.35 | 10.81 | 20,476.0 | 67.27 | 65.83 | 43,660.0 | 1,896,994 |
| forwardpipe | Stock | 12.16 | 11.40 | 20,088.0 | 68.55 | 67.05 | 44,020.0 | 1,896,994 |
| forwardpipe | Ownership | 11.56 | 11.00 | 22,336.0 | 26.82 | 25.78 | 32,976.0 | 121,137 |
| parallel4 | Ordinary | 9.68 | 9.19 | 20,066.0 | 64.50 | 63.04 | 43,850.0 | 1,891,939 |
| parallel4 | Stock | 10.31 | 9.64 | 19,628.0 | 65.19 | 63.80 | 43,366.0 | 1,891,939 |
| parallel4 | Ownership | 9.86 | 9.36 | 21,954.0 | 25.75 | 24.74 | 33,320.0 | 116,507 |

The sampler records the anonymous component at the first observed maximum RSS of each compiler and linker run. The other component is that sample's RSS minus its anonymous pages. Anonymous memory includes stacks and allocator pages. Neither component directly measures the Go heap. The two medians can add up to a different number than the median RSS. Counts show how many of the 24 samples contained both counters.

| Workload | Mode | Compiler anonymous KiB | Compiler other KiB | Runs | Linker anonymous KiB | Linker other KiB | Runs |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| loanstream | Ordinary | 3,294.0 | 17,178.0 | 24 | 20,380.0 | 22,992.0 | 24 |
| loanstream | Stock | 3,296.0 | 16,612.0 | 24 | 20,510.0 | 22,900.0 | 24 |
| loanstream | Ownership | 3,464.0 | 18,718.0 | 24 | 15,896.0 | 17,492.0 | 24 |
| pairqueue | Ordinary | 3,240.0 | 16,988.0 | 24 | 20,886.0 | 22,962.0 | 24 |
| pairqueue | Stock | 3,240.0 | 16,548.0 | 24 | 20,940.0 | 22,880.0 | 24 |
| pairqueue | Ownership | 3,508.0 | 18,808.0 | 24 | 15,780.0 | 17,512.0 | 24 |
| guardstream | Ordinary | 3,226.0 | 17,052.0 | 24 | 20,474.0 | 22,992.0 | 24 |
| guardstream | Stock | 3,224.0 | 16,548.0 | 24 | 20,420.0 | 22,880.0 | 24 |
| guardstream | Ownership | 3,318.0 | 19,228.0 | 24 | 15,738.0 | 17,508.0 | 24 |
| launchbatch | Ordinary | 3,520.0 | 17,232.0 | 24 | 20,556.0 | 23,036.0 | 24 |
| launchbatch | Stock | 3,538.0 | 16,796.0 | 24 | 20,328.0 | 22,932.0 | 24 |
| launchbatch | Ownership | 4,084.0 | 19,256.0 | 24 | 15,486.0 | 17,486.0 | 24 |
| seedhist | Ordinary | 3,260.0 | 17,116.0 | 24 | 20,490.0 | 22,994.0 | 24 |
| seedhist | Stock | 3,288.0 | 16,668.0 | 24 | 21,382.0 | 22,910.0 | 24 |
| seedhist | Ownership | 3,584.0 | 18,780.0 | 24 | 15,992.0 | 17,490.0 | 24 |
| listborrow | Ordinary | 3,164.0 | 17,184.0 | 24 | 20,392.0 | 22,998.0 | 24 |
| listborrow | Stock | 3,214.0 | 16,616.0 | 24 | 21,166.0 | 22,898.0 | 24 |
| listborrow | Ownership | 3,392.0 | 18,912.0 | 24 | 15,444.0 | 17,042.0 | 24 |
| splitwork | Ordinary | 3,616.0 | 17,436.0 | 24 | 20,484.0 | 23,024.0 | 24 |
| splitwork | Stock | 3,612.0 | 16,834.0 | 24 | 21,144.0 | 22,926.0 | 24 |
| splitwork | Ownership | 3,620.0 | 19,034.0 | 24 | 15,528.0 | 17,530.0 | 24 |
| guardloop | Ordinary | 3,180.0 | 17,308.0 | 24 | 20,678.0 | 22,998.0 | 24 |
| guardloop | Stock | 3,192.0 | 16,804.0 | 24 | 20,446.0 | 22,912.0 | 24 |
| guardloop | Ownership | 3,200.0 | 18,844.0 | 24 | 15,228.0 | 16,106.0 | 24 |
| retire | Ordinary | 3,344.0 | 17,182.0 | 24 | 20,380.0 | 23,016.0 | 24 |
| retire | Stock | 3,362.0 | 16,932.0 | 24 | 20,452.0 | 22,930.0 | 24 |
| retire | Ownership | 3,462.0 | 18,652.0 | 24 | 15,330.0 | 16,748.0 | 24 |
| defergrowth | Ordinary | 3,400.0 | 17,140.0 | 24 | 20,412.0 | 22,994.0 | 24 |
| defergrowth | Stock | 3,440.0 | 16,932.0 | 24 | 20,342.0 | 22,886.0 | 24 |
| defergrowth | Ownership | 3,556.0 | 19,164.0 | 24 | 15,374.0 | 16,842.0 | 24 |
| viewgrowth | Ordinary | 3,324.0 | 17,054.0 | 24 | 20,302.0 | 22,962.0 | 24 |
| viewgrowth | Stock | 3,300.0 | 16,548.0 | 24 | 20,660.0 | 22,896.0 | 24 |
| viewgrowth | Ownership | 3,552.0 | 18,652.0 | 24 | 15,412.0 | 16,852.0 | 24 |
| retain | Ordinary | 3,234.0 | 17,308.0 | 24 | 21,136.0 | 22,974.0 | 24 |
| retain | Stock | 3,282.0 | 16,740.0 | 24 | 21,006.0 | 22,896.0 | 24 |
| retain | Ownership | 3,254.0 | 18,844.0 | 24 | 15,338.0 | 16,712.0 | 24 |
| branchworkers | Ordinary | 3,606.0 | 17,048.0 | 24 | 20,738.0 | 23,016.0 | 24 |
| branchworkers | Stock | 3,600.0 | 16,676.0 | 24 | 20,754.0 | 22,946.0 | 24 |
| branchworkers | Ownership | 3,744.0 | 19,224.0 | 24 | 15,722.0 | 17,508.0 | 24 |
| recoverymap | Ordinary | 3,256.0 | 16,988.0 | 24 | 20,672.0 | 23,024.0 | 24 |
| recoverymap | Stock | 3,266.0 | 16,548.0 | 24 | 20,432.0 | 22,910.0 | 24 |
| recoverymap | Ownership | 3,226.0 | 18,558.0 | 24 | 15,400.0 | 16,734.0 | 24 |
| maptrim | Ordinary | 3,450.0 | 17,284.0 | 24 | 22,054.0 | 25,960.0 | 24 |
| maptrim | Stock | 3,444.0 | 16,652.0 | 24 | 21,916.0 | 25,860.0 | 24 |
| maptrim | Ownership | 4,244.0 | 18,920.0 | 24 | 15,730.0 | 17,240.0 | 24 |
| framehist | Ordinary | 3,248.0 | 17,116.0 | 24 | 21,268.0 | 23,002.0 | 24 |
| framehist | Stock | 3,222.0 | 16,612.0 | 24 | 21,318.0 | 22,896.0 | 24 |
| framehist | Ownership | 3,302.0 | 18,776.0 | 24 | 15,894.0 | 17,484.0 | 24 |
| lendbytes | Ordinary | 3,248.0 | 17,284.0 | 24 | 22,124.0 | 25,996.0 | 24 |
| lendbytes | Stock | 3,280.0 | 16,784.0 | 24 | 22,150.0 | 25,846.0 | 24 |
| lendbytes | Ownership | 3,242.0 | 18,792.0 | 24 | 15,746.0 | 16,876.0 | 24 |
| fieldreturn | Ordinary | 3,132.0 | 17,244.0 | 24 | 21,318.0 | 22,966.0 | 24 |
| fieldreturn | Stock | 3,108.0 | 16,488.0 | 24 | 21,374.0 | 22,900.0 | 24 |
| fieldreturn | Ownership | 3,248.0 | 18,780.0 | 24 | 15,346.0 | 16,698.0 | 24 |
| nestedborrow | Ordinary | 3,248.0 | 17,052.0 | 24 | 20,786.0 | 23,004.0 | 24 |
| nestedborrow | Stock | 3,262.0 | 16,612.0 | 24 | 20,676.0 | 22,858.0 | 24 |
| nestedborrow | Ownership | 3,398.0 | 18,784.0 | 24 | 15,140.0 | 16,056.0 | 24 |
| taskmatrix | Ordinary | 3,568.0 | 17,628.0 | 24 | 21,582.0 | 24,108.0 | 24 |
| taskmatrix | Stock | 3,542.0 | 17,228.0 | 24 | 21,462.0 | 23,982.0 | 24 |
| taskmatrix | Ownership | 3,826.0 | 18,908.0 | 24 | 15,852.0 | 17,546.0 | 24 |
| recordstage | Ordinary | 3,202.0 | 17,048.0 | 24 | 21,116.0 | 23,008.0 | 24 |
| recordstage | Stock | 3,206.0 | 16,612.0 | 24 | 21,036.0 | 22,896.0 | 24 |
| recordstage | Ownership | 3,204.0 | 18,524.0 | 24 | 15,220.0 | 16,224.0 | 24 |
| sleepresult | Ordinary | 3,488.0 | 17,280.0 | 24 | 22,460.0 | 26,896.0 | 24 |
| sleepresult | Stock | 3,430.0 | 16,648.0 | 24 | 22,258.0 | 26,800.0 | 24 |
| sleepresult | Ownership | 3,386.0 | 18,912.0 | 24 | 15,566.0 | 17,524.0 | 24 |
| buildtext | Ordinary | 4,168.0 | 17,404.0 | 24 | 22,082.0 | 25,924.0 | 24 |
| buildtext | Stock | 4,190.0 | 16,934.0 | 24 | 21,942.0 | 25,898.0 | 24 |
| buildtext | Ownership | 4,442.0 | 19,044.0 | 24 | 16,036.0 | 17,692.0 | 24 |
| replace | Ordinary | 2,398.0 | 17,248.0 | 24 | 20,778.0 | 22,984.0 | 24 |
| replace | Stock | 2,372.0 | 16,612.0 | 24 | 20,314.0 | 22,898.0 | 24 |
| replace | Ownership | 3,000.0 | 18,784.0 | 24 | 15,386.0 | 16,702.0 | 24 |
| guardpair | Ordinary | 3,354.0 | 17,244.0 | 24 | 20,640.0 | 23,008.0 | 24 |
| guardpair | Stock | 3,348.0 | 16,740.0 | 24 | 20,550.0 | 22,852.0 | 24 |
| guardpair | Ownership | 3,400.0 | 18,780.0 | 24 | 15,324.0 | 16,902.0 | 24 |
| deadlines | Ordinary | 3,490.0 | 17,342.0 | 24 | 22,194.0 | 26,898.0 | 24 |
| deadlines | Stock | 3,504.0 | 16,776.0 | 24 | 22,084.0 | 26,820.0 | 24 |
| deadlines | Ownership | 3,380.0 | 18,976.0 | 24 | 15,634.0 | 17,506.0 | 24 |
| forwardpipe | Ordinary | 3,424.0 | 17,048.0 | 24 | 20,538.0 | 23,018.0 | 24 |
| forwardpipe | Stock | 3,412.0 | 16,672.0 | 24 | 21,118.0 | 22,924.0 | 24 |
| forwardpipe | Ownership | 3,570.0 | 18,742.0 | 24 | 15,496.0 | 17,500.0 | 24 |
| parallel4 | Ordinary | 3,142.0 | 16,924.0 | 24 | 20,838.0 | 22,974.0 | 24 |
| parallel4 | Stock | 3,144.0 | 16,484.0 | 24 | 20,484.0 | 22,884.0 | 24 |
| parallel4 | Ownership | 3,226.0 | 18,720.0 | 24 | 15,832.0 | 17,508.0 | 24 |

```sh
for w in loanstream pairqueue guardstream launchbatch seedhist listborrow splitwork guardloop retire defergrowth viewgrowth retain branchworkers recoverymap maptrim framehist lendbytes fieldreturn nestedborrow taskmatrix recordstage sleepresult buildtext replace guardpair deadlines forwardpipe parallel4
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204 --sampler-cpu 1
done
```

### Resident memory during repeated work on v135

The [sustained benchmark](testdata/bench/steady.py) measures [replacement](testdata/bench/steady/replace.go) in batches of one million operations, [map churn](testdata/bench/steady/churn.go) in batches of 131,072 operations at two working set sizes and [task groups](testdata/bench/steady/workers.go) in batches of 8,192 jobs at two group widths. Each case uses 12 fresh processes per mode and measurement, four warm-up batches and 24 measured batches. Both ordinary builds must match the stock binaries byte for byte. One and four CPUs refer to the process affinity mask and GOMAXPROCS.

Throughput uses the median time for 24 batches. Latency percentiles pool 288 checkpoint intervals and include pipe and scheduling overhead. CPU time covers the entire child process, including startup and warm-up operations. A separate run blocks the child at each checkpoint while the parent reads Linux `smaps_rollup`. RSS is the median of per-process medians. It includes stacks and retained pages. It can miss peaks within a batch.

For each process, fit a line to the 24 resident sizes and report the fitted change over all 23 intervals. The upper limit uses a one-sided 95% sign bound on the median of 12 fitted changes, assuming independent runs. The preselected budget is one 4 KiB page over the measured window. The bound applies to each case separately. A short flat window cannot establish that memory stays bounded indefinitely. The allocation ledger independently checks logical lifetimes.

| Case | CPUs | Mode | Operations/s | CPU ns/op | Batch p50 ms | p95 ms | p99 ms | RSS KiB | Change KiB | Upper KiB | Budget |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| [replace-1](testdata/bench/results/linux-amd64-v135-steady-1.json) | 1 | ordinary | 93,395,588 | 10.85 | 10.394 | 12.949 | 31.108 | 6,417.0 | 14.50 | 67.16 | over |
| [replace-1](testdata/bench/results/linux-amd64-v135-steady-1.json) | 1 | stock | 95,243,558 | 10.73 | 10.490 | 14.059 | 37.594 | 6,351.0 | 0.00 | 10.80 | over |
| [replace-1](testdata/bench/results/linux-amd64-v135-steady-1.json) | 1 | ownership | 131,591,076 | 7.49 | 7.351 | 9.676 | 15.106 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v135-steady-1.json) | 1 | ordinary | 41,532,530 | 25.07 | 3.055 | 4.035 | 5.968 | 1,656.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v135-steady-1.json) | 1 | stock | 40,979,844 | 24.82 | 3.055 | 4.330 | 6.267 | 1,660.0 | 0.00 | 5.04 | over |
| [churn-256](testdata/bench/results/linux-amd64-v135-steady-1.json) | 1 | ownership | 63,820,087 | 15.54 | 1.938 | 2.670 | 5.063 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v135-steady-1.json) | 1 | ordinary | 35,201,620 | 29.42 | 3.689 | 4.145 | 6.017 | 1,940.0 | 0.00 | 4.32 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v135-steady-1.json) | 1 | stock | 35,206,885 | 29.28 | 3.653 | 4.525 | 7.706 | 1,940.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v135-steady-1.json) | 1 | ownership | 46,835,325 | 22.17 | 2.735 | 3.749 | 5.270 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v135-steady-1.json) | 1 | ordinary | 5,217,778 | 200.91 | 1.526 | 2.060 | 5.124 | 6,196.0 | 1845.94 | 1877.00 | over |
| [workers-8](testdata/bench/results/linux-amd64-v135-steady-1.json) | 1 | stock | 5,225,917 | 198.99 | 1.522 | 2.040 | 7.502 | 6,196.0 | 1435.00 | 1863.36 | over |
| [workers-8](testdata/bench/results/linux-amd64-v135-steady-1.json) | 1 | ownership | 9,458,209 | 105.83 | 0.851 | 0.975 | 3.465 | 108.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v135-steady-1.json) | 1 | ordinary | 5,294,249 | 197.46 | 1.452 | 2.847 | 4.363 | 6,499.0 | 1472.06 | 1557.52 | over |
| [workers-128](testdata/bench/results/linux-amd64-v135-steady-1.json) | 1 | stock | 5,476,072 | 190.72 | 1.415 | 2.700 | 4.256 | 6,415.0 | 1689.12 | 1949.68 | over |
| [workers-128](testdata/bench/results/linux-amd64-v135-steady-1.json) | 1 | ownership | 9,469,331 | 106.22 | 0.806 | 1.314 | 3.005 | 154.0 | 0.00 | 0.00 | pass |
| [replace-1](testdata/bench/results/linux-amd64-v135-steady-4.json) | 4 | ordinary | 95,244,496 | 11.74 | 10.208 | 13.993 | 19.757 | 7,011.0 | 14.70 | 227.00 | over |
| [replace-1](testdata/bench/results/linux-amd64-v135-steady-4.json) | 4 | stock | 95,723,556 | 11.76 | 10.258 | 13.265 | 30.139 | 7,050.0 | -74.28 | 117.92 | over |
| [replace-1](testdata/bench/results/linux-amd64-v135-steady-4.json) | 4 | ownership | 138,881,819 | 7.26 | 7.066 | 8.071 | 10.890 | 40.0 | 0.00 | 0.00 | pass |
| [churn-256](testdata/bench/results/linux-amd64-v135-steady-4.json) | 4 | ordinary | 43,846,408 | 23.33 | 2.942 | 3.689 | 6.098 | 1,796.0 | 5.08 | 5.76 | over |
| [churn-256](testdata/bench/results/linux-amd64-v135-steady-4.json) | 4 | stock | 43,831,085 | 24.24 | 2.953 | 3.594 | 5.875 | 1,796.0 | 5.18 | 7.92 | over |
| [churn-256](testdata/bench/results/linux-amd64-v135-steady-4.json) | 4 | ownership | 69,047,456 | 14.93 | 1.861 | 2.200 | 3.428 | 80.0 | 0.00 | 0.00 | pass |
| [churn-4096](testdata/bench/results/linux-amd64-v135-steady-4.json) | 4 | ordinary | 32,439,702 | 32.16 | 3.898 | 5.939 | 7.992 | 2,080.0 | 3.50 | 8.60 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v135-steady-4.json) | 4 | stock | 31,959,589 | 34.09 | 3.948 | 6.129 | 9.340 | 2,080.0 | 5.32 | 8.80 | over |
| [churn-4096](testdata/bench/results/linux-amd64-v135-steady-4.json) | 4 | ownership | 35,824,338 | 28.91 | 3.528 | 4.945 | 8.695 | 228.0 | 0.00 | 0.00 | pass |
| [workers-8](testdata/bench/results/linux-amd64-v135-steady-4.json) | 4 | ordinary | 3,043,811 | 443.13 | 2.772 | 3.816 | 5.347 | 6,910.0 | 1448.74 | 1706.04 | over |
| [workers-8](testdata/bench/results/linux-amd64-v135-steady-4.json) | 4 | stock | 2,940,697 | 453.58 | 2.772 | 4.597 | 8.059 | 6,998.0 | 1839.14 | 1983.12 | over |
| [workers-8](testdata/bench/results/linux-amd64-v135-steady-4.json) | 4 | ownership | 9,034,848 | 111.98 | 0.877 | 1.111 | 1.250 | 110.0 | 0.00 | 0.00 | pass |
| [workers-128](testdata/bench/results/linux-amd64-v135-steady-4.json) | 4 | ordinary | 4,398,447 | 304.43 | 1.713 | 3.434 | 5.057 | 7,344.0 | 1685.38 | 1926.76 | over |
| [workers-128](testdata/bench/results/linux-amd64-v135-steady-4.json) | 4 | stock | 4,404,774 | 342.69 | 1.733 | 3.124 | 4.785 | 7,337.0 | 1384.64 | 1743.28 | over |
| [workers-128](testdata/bench/results/linux-amd64-v135-steady-4.json) | 4 | ownership | 9,599,342 | 104.70 | 0.828 | 1.043 | 1.340 | 152.0 | 0.00 | 0.00 | pass |

All ten v135 ownership cases met the 4 KiB growth budget. Each measured upper bound was zero. Median resident memory ranged from 40 to 228 KiB. On one CPU, the ordinary fork met the budget in churn-256. Stock Go met it in churn-4096. Exceeding the budget alone does not establish a leak.

Compared with the ordinary fork, ownership throughput rose by 10.4% to 196.8% and CPU time per operation fell by 10.1% to 74.7%. Batch p99 latency fell in nine cases. On four CPUs it rose from 7.992 to 8.695 ms for churn-4096.

```sh
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=4 taskset -c 1-4 python3 testdata/bench/steady.py "$GOROOT/bin/go" "$GOROOT_BOOTSTRAP/bin/go"
```

### Matched ordinary compiler builds on v135

The distribution compiler and a locally bootstrapped compiler can differ in build settings. This [separate comparison](testdata/bench/ordinary.py) builds both compilers with the official Go 1.27.5 tools and the same flags. Both compile each workload without ownership, using the same source path, imports and command line. All 29 pairs of object files matched byte for byte. The [raw results](testdata/bench/results/linux-amd64-v135-ordinary.json) include the compiler and object hashes.

Each workload has 48 alternating pairs per measurement. Timing, peak RSS and compiler mappings use separate runs. The table compares the fork median with the stock median for each workload. Time changes are relative to stock. Memory changes are differences in KiB. Positive changes indicate higher cost. Each workload has equal weight.

| Measure | Minimum | Median | Maximum | Higher in fork out of 29 |
| --- | ---: | ---: | ---: | ---: |
| Elapsed time (%) | -7.05 | -0.30 | +3.26 | 10 |
| CPU time (%) | -7.26 | -0.59 | +1.40 | 11 |
| Peak RSS (KiB) | +132.00 | +482.00 | +724.00 | 29 |
| Anonymous at peak (KiB) | -112.00 | -2.00 | +52.00 | 11 |
| Other at peak (KiB) | +148.00 | +476.00 | +724.00 | 29 |
| Executable mapping (KiB) | -152.00 | -24.00 | +40.00 | 5 |
| Writable mapping (KiB) | +8.00 | +16.00 | +20.00 | 29 |
| Read-only mapping (KiB) | +160.00 | +480.00 | +736.00 | 29 |

Peak RSS was higher for all 29 ordinary compiler inputs. The median increase was 482 KiB across these 29 workloads. Anonymous memory at peak fell by 2 KiB at the median. In separate samples of the compiler mappings, read-only pages rose by 480 KiB, executable pages fell by 24 KiB and writable pages rose by 16 KiB at the median. The mapping samples come from separate runs and need not add up to the change in peak RSS.

The median of the per-workload changes was a 0.30% decrease in elapsed time and a 0.59% decrease in CPU time. Ten workloads took longer and eleven used more CPU time. Identical object files establish output compatibility on these inputs. The cost of ordinary compilation remains a release issue.

The sampler takes anonymous and other RSS from the same peak sample. It reads the compiler's own file mappings separately from Linux smaps, subtracts anonymous pages and reports the sample with the largest sum across mapping types. These samples can miss short peaks. The mapping measurements exclude dependencies and cannot be added to the peak measurements. This experiment covers direct compiler invocations. It cannot establish the cost of a full application build or rule out regressions on other inputs.

Run from the fork root with `GOROOT_BOOTSTRAP` pointing to the official release. Choose two available CPUs for the compiler and sampler.

```bash
set -eu
stock=$GOROOT_BOOTSTRAP
scratch=$(mktemp -d)
export GOMAXPROCS=2 GOAMD64=v1 CGO_ENABLED=0 GOTOOLCHAIN=local GOFLAGS=-buildvcs=false GOPROXY=off
export GOCACHE="$scratch/cache"
mkdir "$scratch/fork"
for path in bin pkg lib VERSION
do
    ln -s "$stock/$path" "$scratch/fork/$path"
done
ln -s "$PWD/src" "$scratch/fork/src"
for tree in stock fork
do
    root=$stock
    if test "$tree" = fork
    then
        root="$scratch/fork"
    fi
    (cd "$root/src" && GOROOT="$root" "$stock/bin/go" build -trimpath -gcflags='cmd/...=-dwarf=false' -o "$scratch/$tree.tool" cmd/compile)
done
unset GOROOT
cd src/cmd/compile/internal/ownership/testdata/bench
GOMAXPROCS=1 taskset -c 4 python3 ordinary.py "$stock/bin/go" "$scratch/stock.tool" "$scratch/fork.tool" --samples 48 --sampler-cpu 1 {loopview,loanstream,pairqueue,guardstream,launchbatch,seedhist,listborrow,splitwork,guardloop,retire,defergrowth,viewgrowth,retain,branchworkers,recoverymap,maptrim,framehist,lendbytes,fieldreturn,nestedborrow,taskmatrix,recordstage,sleepresult,buildtext,replace,guardpair,deadlines,forwardpipe,parallel4}/main.go
```

### Whole process and build costs on v135

The [loop benchmark](testdata/bench/loopview/main.go) saves a view on each of 65,536 iterations. It checks whether a write after append is visible through the old header and sums earlier elements. The [allocation test](loopview_linux_amd64_test.go) checks the first word of every retired array, its storage size and the release order. The workload retains at most two live allocations.

The [reading stream](testdata/bench/loanstream/main.go) sends 32,768 readings to a consumer. The consumer increments the sequence number while a second field remains borrowed. One branch reads through the owner and a pointer copy. The other writes through the copy. The final receive checks that the channel closed at the expected count.

The [paired queue workload](testdata/bench/pairqueue/main.go) replaces three owners in each of 16,384 iterations. It receives two messages from a worker and calls an allocation helper between them. The program checks all three results before the next iteration.

The [guarded stream workload](testdata/bench/guardstream/main.go) receives 32,768 records and verifies their indices, checksums and total. The sender closes the channel. The last receive must avoid both field reads.

The [four page workload](testdata/bench/launchbatch/main.go) has four workers. Each performs 1,048,576 updates in a private 16 KiB page, then transfers it back to main. Two pages start with data, the other two start empty. Main checks the final value at every position.

The [histogram workload](testdata/bench/seedhist/main.go) launches 64 workers from a loop. Each receives its own index and storage, counts 65,536 samples and sends a histogram to main. Main checks every bin and verifies that every worker reported exactly once.

The [list workload](testdata/bench/listborrow/main.go) builds a chain of 262,144 nodes with an imported generic constructor. It updates each payload through an alias, checks it during removal and counts nodes processed.

The [split workload](testdata/bench/splitwork/main.go) launches 128 parents with two children each. The parent changes a bound between launches. Each child transfers one owned pointer after a barrier. The receiver checks all 256 identities.

The [loop workload](testdata/bench/guardloop/main.go) runs 262,144 scans. Half recover from a failure on one of four calls. The rest finish normally, including the case where the length test skips the failing call.

The [retirement workload](testdata/bench/retire/main.go) replaces a child record and deletes a map entry. Each of the two old payloads may be read again during return. Every four operations cover all combinations of deferred reads.

The [deferred slice workload](testdata/bench/defergrowth/main.go) grows through three arrays and varies which earlier arrays have a deferred reader. The [view workload](testdata/bench/viewgrowth/main.go) instead keeps two windows on the first array and one on the second. It checks which readers observe a write after the final growth.

The [deferred read workload](testdata/bench/retain/main.go) replaces a pointer one million times. Two deferred calls check the values saved before and halfway through the loop. The [conditional launch workload](testdata/bench/branchworkers/main.go) starts 192 parents. Each starts a child and half start a second child. Each of the 288 children allocates a distinct payload, waits at a barrier and transfers the pointer to main. Throughput counts completed transfers.

The [recovery map workload](testdata/bench/recoverymap/main.go) registers a handler, adds 4,096 entries, then raises one panic. The handler recovers, checks every entry and clears the map. The reported rate counts entries checked.

The [byte reader](testdata/bench/lendbytes/main.go) sums all 4,096 bytes of an owned string once per operation. The string is built once for 32,768 calls. The allocation ledger checks that the calls need no extra heap storage.

The [worker histogram](testdata/bench/framehist/main.go) allocates a fresh 256-entry table per batch. An operation comprises 16 input exchanges, counting equal pairs and one result exchange. The [ledger](ledger_linux_amd64_test.go) checks that the worker releases each table before acquiring the next.

The [normalization workload](testdata/bench/maptrim/main.go) repairs malformed UTF-8, trims with a stateful predicate and maps the remaining runes. One operation covers all three calls and checks their results. The ledger records three allocations per iteration, at most two live at once.

The [field return workload](testdata/bench/fieldreturn/main.go) calls two functions that borrow different array elements from a 16 KiB owner. Each of the million iterations updates both totals through the returned pointers.

The [nested borrow workload](testdata/bench/nestedborrow/main.go) makes a million calls. Each call borrows array elements in a loop, updates two counters through methods and selects a counter by branch. The [task matrix workload](testdata/bench/taskmatrix/main.go) computes 4,097 results from two rows of a heap allocation and one stack element. Workers receive the selected scalar values. Each result counts as one iteration.

The [staging workload](testdata/bench/recordstage/main.go) runs 262,144 parallel assignments with nested records, fresh literals and repeated destinations. The [sleep workload](testdata/bench/sleepresult/main.go) forwards two results through 64 recursive calls for each of 2,048 waits. The [text workload](testdata/bench/buildtext/main.go) builds 131,072 labels and checks that each snapshot survives a reset and overwrite. The [replacement workload](testdata/bench/replace/main.go) measures one million owner replacements on a single thread.

The [acquisition workload](testdata/bench/guardpair/main.go) counts calls that replace two owners. Each round includes a successful replacement and a failure at each of the two acquisitions.

The [deadline workload](testdata/bench/deadlines/main.go) counts 4,096 sleeps and channel transfers across 64 workers. Each worker requests one to seven microseconds. The receiver checks each worker's sequence independently of the order in which timers expire. The elapsed time includes kernel wakeups and scheduler delays.

The [harness](testdata/bench/measure.py) samples each mode 204 times with one CPU, cycling through all six orders. It requires identical ordinary and stock executables. These whole-process timings include startup and report 95% intervals for the median. Timing uses a blocking wait. Previous versions polled process status while timing, so latency measurements across the change are not directly comparable.

The memory results use 24 separate launches per mode and phase. After each spawn the sampler moves to CPU 1 while the child stays on CPU 4. Earlier runs with both processes pinned to the same CPU could observe only the launch of a short workload. The sampler reads the child's Linux `smaps_rollup` with a 100 µs pause between reads. It can miss brief peaks and may miss very short processes entirely. Parentheses count launches with a reading. The harness omits the median if at most half were observed. The [sampler tests](testdata/bench/test_measure.py) cover missing samples and verify that sampling never runs in the timing pass.

| Workload | Mode | Median wall ms (95% CI) | p95 ms | p99 ms | Median CPU ms | CPU % | Sampled RSS KiB (observed runs) | Iterations/s | Median compile ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [loopview](testdata/bench/results/linux-amd64-v135-loopview.json) | Ordinary | 2.30 (2.253–2.355) | 3.90 | 5.24 | 1.95 | 80.2 | 4,036.0 (24/24) | 28,435,015 | 9.41 |
| [loopview](testdata/bench/results/linux-amd64-v135-loopview.json) | Stock | 2.25 (2.209–2.308) | 4.31 | 13.78 | 1.91 | 84.4 | 4,020.0 (24/24) | 29,158,739 | 10.19 |
| [loopview](testdata/bench/results/linux-amd64-v135-loopview.json) | Ownership | 1.05 (1.030–1.067) | 1.44 | 2.75 | 0.84 | 79.5 | 836.0 (24/24) | 62,433,552 | 10.42 |
| [loanstream](testdata/bench/results/linux-amd64-v135-loanstream.json) | Ordinary | 3.55 (3.497–3.589) | 4.55 | 5.69 | 3.22 | 91.3 | 2,188.0 (24/24) | 9,219,428 | 10.71 |
| [loanstream](testdata/bench/results/linux-amd64-v135-loanstream.json) | Stock | 3.55 (3.490–3.616) | 5.54 | 7.53 | 3.25 | 88.9 | 2,188.0 (24/24) | 9,218,453 | 11.38 |
| [loanstream](testdata/bench/results/linux-amd64-v135-loanstream.json) | Ownership | 2.08 (2.064–2.118) | 2.80 | 4.05 | 1.89 | 90.5 | 100.0 (24/24) | 15,741,635 | 11.22 |
| [pairqueue](testdata/bench/results/linux-amd64-v135-pairqueue.json) | Ordinary | 5.46 (5.340–5.532) | 6.79 | 9.60 | 5.14 | 94.4 | 2,052.0 (24/24) | 3,003,412 | 10.16 |
| [pairqueue](testdata/bench/results/linux-amd64-v135-pairqueue.json) | Stock | 5.43 (5.339–5.491) | 6.38 | 7.00 | 5.12 | 90.9 | 2,050.0 (24/24) | 3,018,741 | 10.98 |
| [pairqueue](testdata/bench/results/linux-amd64-v135-pairqueue.json) | Ownership | 2.95 (2.904–2.967) | 3.56 | 6.86 | 2.74 | 85.8 | 96 (23/24) | 5,561,673 | 10.74 |
| [guardstream](testdata/bench/results/linux-amd64-v135-guardstream.json) | Ordinary | 3.33 (3.280–3.374) | 4.51 | 5.31 | 3.03 | 90.6 | 2,184.0 (24/24) | 9,841,456 | 10.38 |
| [guardstream](testdata/bench/results/linux-amd64-v135-guardstream.json) | Stock | 3.37 (3.284–3.434) | 4.73 | 5.58 | 3.04 | 89.0 | 2,188.0 (24/24) | 9,731,940 | 11.17 |
| [guardstream](testdata/bench/results/linux-amd64-v135-guardstream.json) | Ownership | 2.05 (2.025–2.077) | 2.64 | 3.39 | 1.84 | 90.4 | 96.0 (24/24) | 16,021,889 | 10.08 |
| [launchbatch](testdata/bench/results/linux-amd64-v135-launchbatch.json) | Ordinary | 4.36 (4.313–4.418) | 5.29 | 6.11 | 4.06 | 93.1 | 1,744.0 (24/24) | 961,210,606 | 11.91 |
| [launchbatch](testdata/bench/results/linux-amd64-v135-launchbatch.json) | Stock | 4.44 (4.330–4.467) | 5.53 | 7.43 | 4.12 | 92.9 | 1,744.0 (24/24) | 945,306,785 | 12.92 |
| [launchbatch](testdata/bench/results/linux-amd64-v135-launchbatch.json) | Ownership | 3.61 (3.571–3.644) | 4.36 | 5.01 | 3.40 | 94.2 | 208.0 (24/24) | 1,161,579,860 | 12.86 |
| [seedhist](testdata/bench/results/linux-amd64-v135-seedhist.json) | Ordinary | 4.59 (4.496–4.639) | 5.56 | 6.77 | 4.28 | 93.1 | 1,988.0 (24/24) | 914,776,353 | 10.18 |
| [seedhist](testdata/bench/results/linux-amd64-v135-seedhist.json) | Stock | 4.50 (4.450–4.545) | 6.09 | 8.42 | 4.19 | 91.8 | 1,984.0 (24/24) | 931,391,160 | 10.93 |
| [seedhist](testdata/bench/results/linux-amd64-v135-seedhist.json) | Ownership | 3.25 (3.215–3.286) | 4.25 | 5.85 | 3.04 | 93.9 | 886.0 (24/24) | 1,292,040,926 | 11.17 |
| [listborrow](testdata/bench/results/linux-amd64-v135-listborrow.json) | Ordinary | 8.39 (8.296–8.477) | 10.85 | 21.73 | 7.85 | 93.9 | 6,036.0 (24/24) | 31,258,781 | 9.99 |
| [listborrow](testdata/bench/results/linux-amd64-v135-listborrow.json) | Stock | 8.32 (8.206–8.423) | 9.70 | 11.91 | 7.80 | 93.9 | 6,036.0 (24/24) | 31,512,173 | 11.06 |
| [listborrow](testdata/bench/results/linux-amd64-v135-listborrow.json) | Ownership | 1.33 (1.324–1.357) | 1.68 | 2.37 | 1.13 | 84.1 | 2,152.0 (24/24) | 196,738,710 | 10.99 |
| [splitwork](testdata/bench/results/linux-amd64-v135-splitwork.json) | Ordinary | 1.70 (1.647–1.726) | 2.21 | 3.61 | 1.39 | 83.2 | 2,388.0 (24/24) | 150,679 | 12.18 |
| [splitwork](testdata/bench/results/linux-amd64-v135-splitwork.json) | Stock | 1.68 (1.658–1.722) | 2.48 | 4.04 | 1.38 | 76.8 | 2,388.0 (24/24) | 152,050 | 13.01 |
| [splitwork](testdata/bench/results/linux-amd64-v135-splitwork.json) | Ownership | 1.82 (1.797–1.866) | 2.48 | 3.85 | 1.60 | 87.1 | 1,376.0 (24/24) | 140,519 | 12.15 |
| [guardloop](testdata/bench/results/linux-amd64-v135-guardloop.json) | Ordinary | 29.78 (29.407–30.014) | 39.34 | 48.12 | 29.27 | 96.7 | 1,660.0 (24/24) | 8,802,897 | 10.34 |
| [guardloop](testdata/bench/results/linux-amd64-v135-guardloop.json) | Stock | 29.99 (29.533–30.359) | 37.95 | 42.09 | 29.49 | 97.8 | 1,660.0 (24/24) | 8,741,314 | 11.15 |
| [guardloop](testdata/bench/results/linux-amd64-v135-guardloop.json) | Ownership | 2.69 (2.655–2.732) | 3.61 | 4.95 | 2.47 | 91.9 | 20.0 (24/24) | 97,299,095 | 10.34 |
| [retire](testdata/bench/results/linux-amd64-v135-retire.json) | Ordinary | 13.12 (12.936–13.203) | 15.48 | 18.35 | 12.59 | 93.3 | 5,380.0 (24/24) | 9,989,371 | 11.28 |
| [retire](testdata/bench/results/linux-amd64-v135-retire.json) | Stock | 13.07 (12.907–13.265) | 15.51 | 18.92 | 12.60 | 96.4 | 5,376.0 (24/24) | 10,026,838 | 12.13 |
| [retire](testdata/bench/results/linux-amd64-v135-retire.json) | Ownership | 3.76 (3.722–3.810) | 4.50 | 5.33 | 3.55 | 89.1 | 24.0 (24/24) | 34,884,481 | 10.65 |
| [defergrowth](testdata/bench/results/linux-amd64-v135-defergrowth.json) | Ordinary | 10.26 (10.171–10.421) | 12.69 | 15.33 | 9.77 | 95.1 | 6,446.0 (24/24) | 6,389,941 | 11.38 |
| [defergrowth](testdata/bench/results/linux-amd64-v135-defergrowth.json) | Stock | 10.36 (10.286–10.465) | 13.58 | 18.70 | 9.88 | 93.5 | 6,534.0 (24/24) | 6,328,709 | 12.63 |
| [defergrowth](testdata/bench/results/linux-amd64-v135-defergrowth.json) | Ownership | 5.88 (5.801–5.950) | 7.96 | 11.38 | 5.66 | 96.3 | 36.0 (24/24) | 11,141,034 | 11.38 |
| [viewgrowth](testdata/bench/results/linux-amd64-v135-viewgrowth.json) | Ordinary | 10.14 (10.023–10.323) | 13.75 | 16.21 | 9.67 | 95.0 | 6,538.0 (24/24) | 6,461,004 | 10.52 |
| [viewgrowth](testdata/bench/results/linux-amd64-v135-viewgrowth.json) | Stock | 10.30 (10.063–10.488) | 13.26 | 15.46 | 9.77 | 94.9 | 6,474.0 (24/24) | 6,361,445 | 11.28 |
| [viewgrowth](testdata/bench/results/linux-amd64-v135-viewgrowth.json) | Ownership | 5.61 (5.531–5.678) | 7.10 | 8.83 | 5.38 | 96.0 | 36.0 (24/24) | 11,672,685 | 11.10 |
| [retain](testdata/bench/results/linux-amd64-v135-retain.json) | Ordinary | 11.85 (11.750–12.000) | 15.07 | 19.59 | 11.38 | 94.3 | 6,112.0 (24/24) | 84,415,042 | 10.76 |
| [retain](testdata/bench/results/linux-amd64-v135-retain.json) | Stock | 12.15 (11.924–12.312) | 15.97 | 20.49 | 11.60 | 95.9 | 6,112.0 (24/24) | 82,321,177 | 11.50 |
| [retain](testdata/bench/results/linux-amd64-v135-retain.json) | Ownership | 8.21 (8.095–8.351) | 10.75 | 12.51 | 7.99 | 97.2 | 24.0 (24/24) | 121,876,667 | 10.12 |
| [branchworkers](testdata/bench/results/linux-amd64-v135-branchworkers.json) | Ordinary | 1.68 (1.655–1.692) | 2.20 | 2.95 | 1.39 | 83.2 | 2,480.0 (24/24) | 171,726 | 11.61 |
| [branchworkers](testdata/bench/results/linux-amd64-v135-branchworkers.json) | Stock | 1.69 (1.676–1.712) | 2.18 | 3.18 | 1.40 | 83.0 | 2,480.0 (24/24) | 170,149 | 12.66 |
| [branchworkers](testdata/bench/results/linux-amd64-v135-branchworkers.json) | Ownership | 1.83 (1.802–1.854) | 2.41 | 4.51 | 1.62 | 89.3 | 1,448.0 (24/24) | 157,248 | 12.14 |
| [recoverymap](testdata/bench/results/linux-amd64-v135-recoverymap.json) | Ordinary | 1.54 (1.517–1.583) | 2.38 | 4.03 | 1.26 | 81.2 | 1,988.0 (24/24) | 2,657,935 | 10.01 |
| [recoverymap](testdata/bench/results/linux-amd64-v135-recoverymap.json) | Stock | 1.53 (1.510–1.559) | 2.03 | 2.82 | 1.23 | 81.2 | 1,988.0 (24/24) | 2,673,039 | 10.85 |
| [recoverymap](testdata/bench/results/linux-amd64-v135-recoverymap.json) | Ownership | 0.61 (0.595–0.619) | 0.91 | 2.33 | 0.41 | 68.2 | 192 (23/24) | 6,754,172 | 9.34 |
| [maptrim](testdata/bench/results/linux-amd64-v135-maptrim.json) | Ordinary | 8.84 (8.776–8.950) | 10.39 | 18.34 | 8.48 | 95.5 | 3,292.0 (24/24) | 7,409,457 | 9.67 |
| [maptrim](testdata/bench/results/linux-amd64-v135-maptrim.json) | Stock | 8.95 (8.857–9.027) | 11.04 | 16.39 | 8.58 | 95.6 | 3,292.0 (24/24) | 7,325,845 | 10.43 |
| [maptrim](testdata/bench/results/linux-amd64-v135-maptrim.json) | Ownership | 6.58 (6.506–6.629) | 7.73 | 8.95 | 6.36 | 96.5 | 44.0 (24/24) | 9,962,444 | 14.40 |
| [framehist](testdata/bench/results/linux-amd64-v135-framehist.json) | Ordinary | 15.57 (15.436–15.741) | 18.45 | 24.22 | 15.04 | 95.4 | 6,408.0 (24/24) | 526,240 | 10.28 |
| [framehist](testdata/bench/results/linux-amd64-v135-framehist.json) | Stock | 15.41 (15.338–15.601) | 17.55 | 20.47 | 14.92 | 96.6 | 6,360.0 (24/24) | 531,589 | 10.92 |
| [framehist](testdata/bench/results/linux-amd64-v135-framehist.json) | Ownership | 8.31 (8.258–8.378) | 9.58 | 10.40 | 8.10 | 97.5 | 104.0 (24/24) | 985,870 | 10.10 |
| [lendbytes](testdata/bench/results/linux-amd64-v135-lendbytes.json) | Ordinary | 50.85 (50.376–51.304) | 60.26 | 101.28 | 50.39 | 96.7 | 1,708.0 (24/24) | 644,444 | 9.28 |
| [lendbytes](testdata/bench/results/linux-amd64-v135-lendbytes.json) | Stock | 50.75 (50.323–51.041) | 58.19 | 107.82 | 50.25 | 97.1 | 1,708.0 (24/24) | 645,624 | 10.10 |
| [lendbytes](testdata/bench/results/linux-amd64-v135-lendbytes.json) | Ownership | 48.65 (48.315–49.035) | 52.68 | 56.88 | 48.30 | 99.0 | 48.0 (24/24) | 673,569 | 9.94 |
| [fieldreturn](testdata/bench/results/linux-amd64-v135-fieldreturn.json) | Ordinary | 6.11 (6.062–6.156) | 7.32 | 9.93 | 5.78 | 94.9 | 1,664.0 (24/24) | 163,540,789 | 8.96 |
| [fieldreturn](testdata/bench/results/linux-amd64-v135-fieldreturn.json) | Stock | 6.10 (6.046–6.161) | 7.20 | 9.13 | 5.78 | 94.7 | 1,666.0 (24/24) | 163,900,518 | 9.70 |
| [fieldreturn](testdata/bench/results/linux-amd64-v135-fieldreturn.json) | Ownership | 4.42 (4.376–4.473) | 5.27 | 7.19 | 4.20 | 90.9 | 28.0 (24/24) | 226,343,945 | 9.70 |
| [nestedborrow](testdata/bench/results/linux-amd64-v135-nestedborrow.json) | Ordinary | 7.40 (7.361–7.492) | 8.43 | 10.06 | 7.10 | 95.5 | 1,656.0 (24/24) | 135,053,820 | 10.31 |
| [nestedborrow](testdata/bench/results/linux-amd64-v135-nestedborrow.json) | Stock | 7.47 (7.363–7.542) | 8.59 | 10.63 | 7.15 | 94.7 | 1,656.0 (24/24) | 133,866,775 | 11.06 |
| [nestedborrow](testdata/bench/results/linux-amd64-v135-nestedborrow.json) | Ownership | 5.96 (5.901–6.002) | 6.62 | 14.32 | 5.75 | 96.5 | 20.0 (24/24) | 167,917,794 | 10.83 |
| [taskmatrix](testdata/bench/results/linux-amd64-v135-taskmatrix.json) | Ordinary | 7.04 (6.899–7.182) | 8.74 | 11.34 | 6.45 | 91.7 | 12,552.0 (24/24) | 582,009 | 10.43 |
| [taskmatrix](testdata/bench/results/linux-amd64-v135-taskmatrix.json) | Stock | 6.90 (6.803–7.079) | 9.31 | 11.68 | 6.35 | 91.8 | 12,552.0 (24/24) | 593,714 | 11.20 |
| [taskmatrix](testdata/bench/results/linux-amd64-v135-taskmatrix.json) | Ownership | 0.83 (0.808–0.845) | 1.09 | 1.41 | 0.63 | 76.1 | 192.0 (24/24) | 4,916,175 | 12.57 |
| [recordstage](testdata/bench/results/linux-amd64-v135-recordstage.json) | Ordinary | 13.03 (12.896–13.215) | 16.02 | 22.11 | 12.57 | 93.2 | 6,424.0 (24/24) | 20,123,423 | 9.40 |
| [recordstage](testdata/bench/results/linux-amd64-v135-recordstage.json) | Stock | 13.16 (13.063–13.288) | 15.67 | 23.51 | 12.66 | 94.8 | 6,508.0 (24/24) | 19,919,335 | 10.02 |
| [recordstage](testdata/bench/results/linux-amd64-v135-recordstage.json) | Ownership | 0.81 (0.801–0.829) | 1.07 | 1.58 | 0.62 | 77.6 | 20.0 (24/24) | 325,226,169 | 9.29 |
| [sleepresult](testdata/bench/results/linux-amd64-v135-sleepresult.json) | Ordinary | 2.67 (2.628–2.703) | 3.37 | 4.50 | 2.39 | 89.1 | 1,796.0 (24/24) | 766,802 | 9.80 |
| [sleepresult](testdata/bench/results/linux-amd64-v135-sleepresult.json) | Stock | 2.65 (2.606–2.703) | 3.26 | 5.58 | 2.37 | 87.3 | 1,796.0 (24/24) | 773,233 | 10.68 |
| [sleepresult](testdata/bench/results/linux-amd64-v135-sleepresult.json) | Ownership | 2.14 (2.107–2.166) | 2.51 | 2.83 | 1.94 | 90.9 | 372.0 (24/24) | 956,050 | 10.53 |
| [buildtext](testdata/bench/results/linux-amd64-v135-buildtext.json) | Ordinary | 10.67 (10.582–10.787) | 12.50 | 15.79 | 10.24 | 95.8 | 5,884.0 (24/24) | 12,283,553 | 12.55 |
| [buildtext](testdata/bench/results/linux-amd64-v135-buildtext.json) | Stock | 10.75 (10.644–10.849) | 12.49 | 14.02 | 10.27 | 95.3 | 5,884.0 (24/24) | 12,193,543 | 13.36 |
| [buildtext](testdata/bench/results/linux-amd64-v135-buildtext.json) | Ownership | 3.51 (3.482–3.566) | 4.34 | 5.94 | 3.30 | 93.5 | 220.0 (24/24) | 37,348,329 | 14.03 |
| [replace](testdata/bench/results/linux-amd64-v135-replace.json) | Ordinary | 11.86 (11.730–11.996) | 13.20 | 15.96 | 11.39 | 95.6 | 6,070.0 (24/24) | 84,286,022 | 7.79 |
| [replace](testdata/bench/results/linux-amd64-v135-replace.json) | Stock | 11.88 (11.789–11.960) | 13.29 | 18.56 | 11.40 | 93.0 | 6,060.0 (24/24) | 84,161,061 | 8.41 |
| [replace](testdata/bench/results/linux-amd64-v135-replace.json) | Ownership | 7.54 (7.478–7.643) | 8.84 | 10.37 | 7.31 | 95.6 | 24.0 (24/24) | 132,616,365 | 8.70 |
| [guardpair](testdata/bench/results/linux-amd64-v135-guardpair.json) | Ordinary | 11.64 (11.522–11.824) | 13.78 | 17.35 | 11.29 | 96.8 | 3,108.0 (24/24) | 4,222,562 | 10.51 |
| [guardpair](testdata/bench/results/linux-amd64-v135-guardpair.json) | Stock | 11.61 (11.480–11.767) | 13.87 | 18.35 | 11.24 | 96.8 | 3,104.0 (24/24) | 4,232,422 | 11.37 |
| [guardpair](testdata/bench/results/linux-amd64-v135-guardpair.json) | Ownership | 1.64 (1.625–1.651) | 2.16 | 3.15 | 1.44 | 88.5 | 24 (23/24) | 30,002,829 | 10.24 |
| [deadlines](testdata/bench/results/linux-amd64-v135-deadlines.json) | Ordinary | 9.77 (9.561–10.198) | 13.31 | 16.29 | 3.22 | 32.7 | 1,820.0 (24/24) | 419,448 | 10.03 |
| [deadlines](testdata/bench/results/linux-amd64-v135-deadlines.json) | Stock | 10.38 (9.921–10.680) | 14.05 | 16.36 | 3.23 | 31.8 | 1,820.0 (24/24) | 394,522 | 10.99 |
| [deadlines](testdata/bench/results/linux-amd64-v135-deadlines.json) | Ownership | 2.79 (2.757–2.810) | 3.26 | 14.66 | 2.42 | 76.0 | 392.0 (24/24) | 1,470,048 | 10.22 |
| [forwardpipe](testdata/bench/results/linux-amd64-v135-forwardpipe.json) | Ordinary | 11.68 (11.555–11.778) | 14.88 | 19.89 | 11.31 | 96.8 | 2,740.0 (24/24) | 2,806,003 | 10.88 |
| [forwardpipe](testdata/bench/results/linux-amd64-v135-forwardpipe.json) | Stock | 11.43 (11.343–11.607) | 13.74 | 17.02 | 11.07 | 96.8 | 2,740.0 (24/24) | 2,865,878 | 11.52 |
| [forwardpipe](testdata/bench/results/linux-amd64-v135-forwardpipe.json) | Ownership | 6.42 (6.387–6.478) | 8.23 | 8.68 | 6.22 | 96.7 | 116.0 (24/24) | 5,100,804 | 11.01 |
| [parallel4](testdata/bench/results/linux-amd64-v135-parallel4.json) | Ordinary | 39.72 (39.536–39.941) | 45.22 | 52.70 | 39.20 | 98.2 | 1,668 (23/24) | 1,611,173,731 | 9.67 |
| [parallel4](testdata/bench/results/linux-amd64-v135-parallel4.json) | Stock | 39.87 (39.487–40.163) | 49.51 | 88.27 | 39.40 | 97.0 | 1,664.0 (24/24) | 1,605,386,575 | 10.45 |
| [parallel4](testdata/bench/results/linux-amd64-v135-parallel4.json) | Ownership | 19.19 (19.066–19.325) | 23.31 | 49.77 | 18.90 | 96.3 | 124.0 (24/24) | 3,334,677,624 | 9.92 |

Across the 29 v135 workloads, ownership mode used less median CPU time and elapsed time than the ordinary fork in 27. Sampled median peak RSS was lower in all 29. The sampler observed at least 23 of 24 runs in each configuration. The measurements include process startup on one CPU.

In loopview, median elapsed time fell from 2.30 to 1.05 ms and sampled median peak RSS fell from 4,036 to 836 KiB. Compiling the main package took 10.42 ms with ownership and 9.41 ms without it.

Both nested worker groups took longer. Median elapsed time rose from 1.70 to 1.82 ms for splitwork and from 1.68 to 1.83 ms for branchworkers. The p99 latency increased in splitwork (3.61 to 3.85 ms), branchworkers (2.95 to 4.51 ms) and nestedborrow (10.06 to 14.32 ms).

Compiling the main package took longer in 19 cases, less time in eight and the same time to the reported precision in two. The largest relative increase was maptrim, from 9.67 to 14.40 ms. All 29 ownership executables were smaller and linked faster.

With ownership disabled, all 29 executables matched stock Go 1.27.5 byte for byte. Compared with the distribution toolchain, the median relative change in compilation time was −7.3% and the median relative change in compiler peak RSS was +2.3%. The [matched compiler comparison](#matched-ordinary-compiler-builds-on-v135) controls for compiler build settings.

Compilation covers the main package with dependencies already built. The direct linker uses the same package graph, and the harness runs its output before sampling. Each reported build metric is a median. These are warm measurements. A clean bootstrap and a full rebuild have different costs.

| Workload | Mode | Compile ms | Compiler CPU ms | Compiler KiB | Link ms | Linker CPU ms | Linker KiB | Binary bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| loopview | Ordinary | 9.41 | 8.99 | 20,480.0 | 70.95 | 69.46 | 43,334.0 | 1,891,736 |
| loopview | Stock | 10.19 | 9.50 | 19,772.0 | 69.93 | 68.58 | 43,602.0 | 1,891,736 |
| loopview | Ownership | 10.42 | 9.89 | 22,354.0 | 26.32 | 25.36 | 32,398.0 | 57,081 |
| loanstream | Ordinary | 10.71 | 10.25 | 20,482.0 | 68.02 | 66.96 | 43,326.0 | 1,892,678 |
| loanstream | Stock | 11.38 | 10.69 | 19,912.0 | 68.83 | 67.46 | 43,360.0 | 1,892,678 |
| loanstream | Ownership | 11.22 | 10.65 | 22,418.0 | 27.08 | 25.92 | 33,242.0 | 121,047 |
| pairqueue | Ordinary | 10.16 | 9.70 | 20,234.0 | 68.69 | 67.28 | 43,360.0 | 1,892,430 |
| pairqueue | Stock | 10.98 | 10.24 | 19,792.0 | 69.02 | 67.62 | 43,308.0 | 1,892,430 |
| pairqueue | Ownership | 10.74 | 10.21 | 22,322.0 | 26.72 | 25.61 | 33,568.0 | 116,493 |
| guardstream | Ordinary | 10.38 | 9.93 | 20,278.0 | 69.97 | 68.69 | 43,456.0 | 1,892,902 |
| guardstream | Stock | 11.17 | 10.48 | 19,780.0 | 70.63 | 69.05 | 43,532.0 | 1,892,902 |
| guardstream | Ownership | 10.08 | 9.60 | 22,614.0 | 27.44 | 26.37 | 33,318.0 | 116,839 |
| launchbatch | Ordinary | 11.91 | 11.50 | 20,768.0 | 65.79 | 64.45 | 43,728.0 | 1,896,632 |
| launchbatch | Stock | 12.92 | 12.18 | 20,318.0 | 66.88 | 65.52 | 43,466.0 | 1,896,632 |
| launchbatch | Ownership | 12.86 | 12.35 | 23,380.0 | 26.61 | 25.56 | 33,416.0 | 121,256 |
| seedhist | Ordinary | 10.18 | 9.71 | 20,392.0 | 68.70 | 67.41 | 43,546.0 | 1,892,317 |
| seedhist | Stock | 10.93 | 10.30 | 19,996.0 | 69.07 | 67.71 | 43,304.0 | 1,892,317 |
| seedhist | Ownership | 11.17 | 10.59 | 22,372.0 | 26.78 | 25.63 | 33,164.0 | 116,690 |
| listborrow | Ordinary | 9.99 | 9.39 | 20,342.0 | 72.41 | 70.88 | 43,426.0 | 1,892,748 |
| listborrow | Stock | 11.06 | 10.12 | 19,878.0 | 73.31 | 71.69 | 43,376.0 | 1,892,748 |
| listborrow | Ownership | 10.99 | 10.31 | 22,356.0 | 27.08 | 25.98 | 32,814.0 | 61,692 |
| splitwork | Ordinary | 12.18 | 11.61 | 21,052.0 | 69.57 | 68.06 | 43,618.0 | 1,896,973 |
| splitwork | Stock | 13.01 | 12.19 | 20,394.0 | 70.47 | 68.90 | 43,414.0 | 1,896,973 |
| splitwork | Ownership | 12.15 | 11.66 | 22,654.0 | 27.68 | 26.67 | 33,354.0 | 123,179 |
| guardloop | Ordinary | 10.34 | 9.82 | 20,360.0 | 71.38 | 70.09 | 43,576.0 | 1,891,802 |
| guardloop | Stock | 11.15 | 10.38 | 19,996.0 | 71.70 | 70.26 | 43,246.0 | 1,891,802 |
| guardloop | Ownership | 10.34 | 9.74 | 21,984.0 | 25.17 | 24.15 | 31,400.0 | 42,233 |
| retire | Ordinary | 11.28 | 10.81 | 20,796.0 | 68.70 | 67.24 | 43,766.0 | 1,903,678 |
| retire | Stock | 12.13 | 11.41 | 20,282.0 | 69.55 | 68.06 | 43,336.0 | 1,903,678 |
| retire | Ownership | 10.65 | 10.13 | 22,176.0 | 25.50 | 24.35 | 32,064.0 | 50,378 |
| defergrowth | Ordinary | 11.38 | 10.76 | 20,590.0 | 71.55 | 70.22 | 43,440.0 | 1,892,327 |
| defergrowth | Stock | 12.63 | 11.88 | 20,556.0 | 70.79 | 69.30 | 43,220.0 | 1,892,327 |
| defergrowth | Ownership | 11.38 | 10.80 | 22,854.0 | 25.89 | 24.70 | 32,346.0 | 61,899 |
| viewgrowth | Ordinary | 10.52 | 9.90 | 20,380.0 | 72.63 | 71.35 | 43,326.0 | 1,891,897 |
| viewgrowth | Stock | 11.28 | 10.53 | 19,848.0 | 73.29 | 71.78 | 43,272.0 | 1,891,897 |
| viewgrowth | Ownership | 11.10 | 10.47 | 22,292.0 | 26.60 | 25.45 | 32,302.0 | 57,775 |
| retain | Ordinary | 10.76 | 10.16 | 20,508.0 | 69.34 | 68.00 | 43,382.0 | 1,892,162 |
| retain | Stock | 11.50 | 10.67 | 20,024.0 | 69.69 | 68.09 | 43,256.0 | 1,892,162 |
| retain | Ownership | 10.12 | 9.61 | 22,178.0 | 25.03 | 23.84 | 32,268.0 | 50,330 |
| branchworkers | Ordinary | 11.61 | 11.17 | 20,658.0 | 66.67 | 65.50 | 43,472.0 | 1,897,110 |
| branchworkers | Stock | 12.66 | 11.90 | 20,272.0 | 68.06 | 66.74 | 43,354.0 | 1,897,110 |
| branchworkers | Ownership | 12.14 | 11.63 | 23,144.0 | 27.23 | 26.28 | 33,368.0 | 122,367 |
| recoverymap | Ordinary | 10.01 | 9.52 | 20,254.0 | 68.92 | 67.68 | 43,640.0 | 1,902,224 |
| recoverymap | Stock | 10.85 | 10.11 | 19,816.0 | 69.64 | 68.30 | 43,320.0 | 1,902,224 |
| recoverymap | Ownership | 9.34 | 8.92 | 22,000.0 | 25.00 | 24.01 | 32,120.0 | 63,196 |
| maptrim | Ordinary | 9.67 | 9.21 | 20,600.0 | 72.47 | 71.03 | 47,996.0 | 1,924,778 |
| maptrim | Stock | 10.43 | 9.75 | 20,074.0 | 73.99 | 72.32 | 47,776.0 | 1,924,778 |
| maptrim | Ownership | 14.40 | 13.79 | 23,288.0 | 25.99 | 24.95 | 32,876.0 | 70,521 |
| framehist | Ordinary | 10.28 | 9.83 | 20,372.0 | 68.06 | 66.89 | 43,394.0 | 1,892,404 |
| framehist | Stock | 10.92 | 10.24 | 19,828.0 | 68.34 | 67.02 | 43,412.0 | 1,892,404 |
| framehist | Ownership | 10.10 | 9.57 | 22,260.0 | 26.41 | 25.38 | 33,596.0 | 116,582 |
| lendbytes | Ordinary | 9.28 | 8.79 | 20,484.0 | 71.06 | 69.46 | 47,968.0 | 1,914,758 |
| lendbytes | Stock | 10.10 | 9.43 | 20,054.0 | 72.33 | 70.74 | 47,956.0 | 1,914,758 |
| lendbytes | Ownership | 9.94 | 9.37 | 22,048.0 | 25.45 | 24.35 | 32,558.0 | 67,681 |
| fieldreturn | Ordinary | 8.96 | 8.56 | 20,242.0 | 67.31 | 65.92 | 43,464.0 | 1,891,931 |
| fieldreturn | Stock | 9.70 | 9.07 | 19,634.0 | 68.04 | 66.78 | 43,252.0 | 1,891,931 |
| fieldreturn | Ownership | 9.70 | 9.28 | 21,998.0 | 24.15 | 23.06 | 32,162.0 | 50,395 |
| nestedborrow | Ordinary | 10.31 | 9.88 | 20,380.0 | 65.58 | 64.17 | 43,466.0 | 1,892,137 |
| nestedborrow | Stock | 11.06 | 10.33 | 19,904.0 | 65.72 | 64.22 | 43,180.0 | 1,892,137 |
| nestedborrow | Ownership | 10.83 | 10.32 | 22,354.0 | 24.18 | 23.05 | 31,242.0 | 42,329 |
| taskmatrix | Ordinary | 10.43 | 9.96 | 21,198.0 | 67.43 | 66.11 | 45,382.0 | 1,910,117 |
| taskmatrix | Stock | 11.20 | 10.53 | 20,778.0 | 68.61 | 66.94 | 45,528.0 | 1,910,117 |
| taskmatrix | Ownership | 12.57 | 11.97 | 22,784.0 | 26.81 | 25.69 | 33,180.0 | 121,062 |
| recordstage | Ordinary | 9.40 | 8.97 | 20,252.0 | 64.48 | 63.21 | 43,322.0 | 1,891,919 |
| recordstage | Stock | 10.02 | 9.41 | 19,872.0 | 64.87 | 63.37 | 43,176.0 | 1,891,919 |
| recordstage | Ownership | 9.29 | 8.84 | 21,796.0 | 23.31 | 22.29 | 31,462.0 | 42,382 |
| sleepresult | Ordinary | 9.80 | 9.41 | 20,674.0 | 72.59 | 71.23 | 49,156.0 | 1,953,185 |
| sleepresult | Stock | 10.68 | 10.03 | 20,082.0 | 73.33 | 71.70 | 48,720.0 | 1,953,185 |
| sleepresult | Ownership | 10.53 | 10.06 | 22,330.0 | 26.44 | 25.38 | 33,176.0 | 122,013 |
| buildtext | Ordinary | 12.55 | 12.08 | 21,518.0 | 70.95 | 69.49 | 48,086.0 | 1,912,107 |
| buildtext | Stock | 13.36 | 12.64 | 21,138.0 | 71.84 | 70.40 | 47,914.0 | 1,912,107 |
| buildtext | Ownership | 14.03 | 13.44 | 23,608.0 | 27.59 | 26.77 | 33,884.0 | 133,293 |
| replace | Ordinary | 7.79 | 7.39 | 19,588.0 | 66.46 | 65.31 | 43,444.0 | 1,891,570 |
| replace | Stock | 8.41 | 7.85 | 18,988.0 | 66.75 | 65.25 | 43,118.0 | 1,891,570 |
| replace | Ownership | 8.70 | 8.24 | 21,800.0 | 24.40 | 23.38 | 32,314.0 | 50,010 |
| guardpair | Ordinary | 10.51 | 10.08 | 20,512.0 | 65.73 | 64.44 | 43,980.0 | 1,892,486 |
| guardpair | Stock | 11.37 | 10.67 | 20,096.0 | 67.44 | 66.33 | 43,602.0 | 1,892,486 |
| guardpair | Ownership | 10.24 | 9.73 | 22,180.0 | 23.91 | 22.91 | 32,274.0 | 50,729 |
| deadlines | Ordinary | 10.03 | 9.64 | 20,738.0 | 69.87 | 69.03 | 49,128.0 | 1,953,093 |
| deadlines | Stock | 10.99 | 10.20 | 20,272.0 | 70.74 | 69.69 | 48,392.0 | 1,953,093 |
| deadlines | Ownership | 10.22 | 9.70 | 22,374.0 | 25.91 | 24.84 | 33,126.0 | 121,341 |
| forwardpipe | Ordinary | 10.88 | 10.39 | 20,454.0 | 63.40 | 62.11 | 43,916.0 | 1,896,994 |
| forwardpipe | Stock | 11.52 | 10.88 | 20,088.0 | 63.93 | 62.31 | 44,118.0 | 1,896,994 |
| forwardpipe | Ownership | 11.01 | 10.54 | 22,492.0 | 25.53 | 24.48 | 33,328.0 | 121,137 |
| parallel4 | Ordinary | 9.67 | 9.15 | 20,072.0 | 64.64 | 63.32 | 43,684.0 | 1,891,939 |
| parallel4 | Stock | 10.45 | 9.74 | 19,624.0 | 65.75 | 63.93 | 43,986.0 | 1,891,939 |
| parallel4 | Ownership | 9.92 | 9.39 | 22,016.0 | 26.15 | 25.19 | 33,372.0 | 116,507 |

The sampler records the anonymous component at the first observed maximum RSS of each compiler and linker run. The other component is that sample's RSS minus its anonymous pages. Anonymous memory includes stacks and allocator pages. Neither component directly measures the Go heap. The two medians can add up to a different number than the median RSS. Counts show how many of the 24 samples contained both counters.

| Workload | Mode | Compiler anonymous KiB | Compiler other KiB | Runs | Linker anonymous KiB | Linker other KiB | Runs |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| loopview | Ordinary | 3,164.0 | 17,314.0 | 24 | 20,358.0 | 22,994.0 | 24 |
| loopview | Stock | 3,160.0 | 16,612.0 | 24 | 20,720.0 | 22,894.0 | 24 |
| loopview | Ownership | 3,424.0 | 18,912.0 | 24 | 15,498.0 | 16,844.0 | 24 |
| loanstream | Ordinary | 3,292.0 | 17,184.0 | 24 | 20,290.0 | 22,992.0 | 24 |
| loanstream | Stock | 3,284.0 | 16,612.0 | 24 | 20,412.0 | 22,900.0 | 24 |
| loanstream | Ownership | 3,468.0 | 18,782.0 | 24 | 15,720.0 | 17,518.0 | 24 |
| pairqueue | Ordinary | 3,244.0 | 16,992.0 | 24 | 20,390.0 | 22,992.0 | 24 |
| pairqueue | Stock | 3,244.0 | 16,548.0 | 24 | 20,394.0 | 22,896.0 | 24 |
| pairqueue | Ownership | 3,500.0 | 18,754.0 | 24 | 15,932.0 | 17,518.0 | 24 |
| guardstream | Ordinary | 3,224.0 | 17,056.0 | 24 | 20,436.0 | 22,996.0 | 24 |
| guardstream | Stock | 3,232.0 | 16,548.0 | 24 | 20,568.0 | 22,910.0 | 24 |
| guardstream | Ownership | 3,348.0 | 19,292.0 | 24 | 15,790.0 | 17,484.0 | 24 |
| launchbatch | Ordinary | 3,528.0 | 17,236.0 | 24 | 20,716.0 | 23,028.0 | 24 |
| launchbatch | Stock | 3,524.0 | 16,800.0 | 24 | 20,534.0 | 22,936.0 | 24 |
| launchbatch | Ownership | 4,084.0 | 19,294.0 | 24 | 15,862.0 | 17,548.0 | 24 |
| seedhist | Ordinary | 3,246.0 | 17,122.0 | 24 | 20,560.0 | 23,012.0 | 24 |
| seedhist | Stock | 3,244.0 | 16,740.0 | 24 | 20,458.0 | 22,900.0 | 24 |
| seedhist | Ownership | 3,588.0 | 18,784.0 | 24 | 15,556.0 | 17,518.0 | 24 |
| listborrow | Ordinary | 3,204.0 | 17,124.0 | 24 | 20,422.0 | 22,974.0 | 24 |
| listborrow | Stock | 3,248.0 | 16,616.0 | 24 | 20,462.0 | 22,896.0 | 24 |
| listborrow | Ownership | 3,392.0 | 18,912.0 | 24 | 15,776.0 | 17,044.0 | 24 |
| splitwork | Ordinary | 3,616.0 | 17,440.0 | 24 | 20,580.0 | 23,034.0 | 24 |
| splitwork | Stock | 3,614.0 | 16,774.0 | 24 | 20,468.0 | 22,944.0 | 24 |
| splitwork | Ownership | 3,620.0 | 19,030.0 | 24 | 15,834.0 | 17,540.0 | 24 |
| guardloop | Ordinary | 3,176.0 | 17,184.0 | 24 | 20,566.0 | 23,008.0 | 24 |
| guardloop | Stock | 3,192.0 | 16,804.0 | 24 | 20,354.0 | 22,890.0 | 24 |
| guardloop | Ownership | 3,196.0 | 18,788.0 | 24 | 15,296.0 | 16,116.0 | 24 |
| retire | Ordinary | 3,376.0 | 17,396.0 | 24 | 20,576.0 | 23,044.0 | 24 |
| retire | Stock | 3,340.0 | 16,928.0 | 24 | 20,432.0 | 22,928.0 | 24 |
| retire | Ownership | 3,454.0 | 18,720.0 | 24 | 15,328.0 | 16,722.0 | 24 |
| defergrowth | Ordinary | 3,390.0 | 17,180.0 | 24 | 20,388.0 | 22,996.0 | 24 |
| defergrowth | Stock | 3,624.0 | 16,930.0 | 24 | 20,328.0 | 22,896.0 | 24 |
| defergrowth | Ownership | 3,562.0 | 19,294.0 | 24 | 15,490.0 | 16,854.0 | 24 |
| viewgrowth | Ordinary | 3,328.0 | 17,056.0 | 24 | 20,358.0 | 22,994.0 | 24 |
| viewgrowth | Stock | 3,300.0 | 16,548.0 | 24 | 20,326.0 | 22,898.0 | 24 |
| viewgrowth | Ownership | 3,548.0 | 18,720.0 | 24 | 15,462.0 | 16,864.0 | 24 |
| retain | Ordinary | 3,240.0 | 17,248.0 | 24 | 20,416.0 | 22,996.0 | 24 |
| retain | Stock | 3,256.0 | 16,740.0 | 24 | 20,362.0 | 22,900.0 | 24 |
| retain | Ownership | 3,256.0 | 18,848.0 | 24 | 15,514.0 | 16,740.0 | 24 |
| branchworkers | Ordinary | 3,604.0 | 17,052.0 | 24 | 20,384.0 | 23,034.0 | 24 |
| branchworkers | Stock | 3,604.0 | 16,672.0 | 24 | 20,384.0 | 22,950.0 | 24 |
| branchworkers | Ownership | 3,750.0 | 19,360.0 | 24 | 15,890.0 | 17,530.0 | 24 |
| recoverymap | Ordinary | 3,258.0 | 16,992.0 | 24 | 20,640.0 | 22,978.0 | 24 |
| recoverymap | Stock | 3,268.0 | 16,548.0 | 24 | 20,364.0 | 22,912.0 | 24 |
| recoverymap | Ownership | 3,208.0 | 18,784.0 | 24 | 15,376.0 | 16,754.0 | 24 |
| maptrim | Ordinary | 3,444.0 | 17,160.0 | 24 | 22,068.0 | 25,952.0 | 24 |
| maptrim | Stock | 3,412.0 | 16,652.0 | 24 | 21,904.0 | 25,886.0 | 24 |
| maptrim | Ownership | 4,250.0 | 19,048.0 | 24 | 15,712.0 | 17,210.0 | 24 |
| framehist | Ordinary | 3,244.0 | 17,120.0 | 24 | 20,388.0 | 22,948.0 | 24 |
| framehist | Stock | 3,218.0 | 16,612.0 | 24 | 20,512.0 | 22,892.0 | 24 |
| framehist | Ownership | 3,278.0 | 18,916.0 | 24 | 16,104.0 | 17,510.0 | 24 |
| lendbytes | Ordinary | 3,252.0 | 17,224.0 | 24 | 21,936.0 | 25,966.0 | 24 |
| lendbytes | Stock | 3,268.0 | 16,784.0 | 24 | 22,026.0 | 25,908.0 | 24 |
| lendbytes | Ownership | 3,248.0 | 18,800.0 | 24 | 15,744.0 | 16,896.0 | 24 |
| fieldreturn | Ordinary | 3,110.0 | 17,120.0 | 24 | 20,418.0 | 23,006.0 | 24 |
| fieldreturn | Stock | 3,132.0 | 16,488.0 | 24 | 20,342.0 | 22,906.0 | 24 |
| fieldreturn | Ownership | 3,256.0 | 18,724.0 | 24 | 15,370.0 | 16,814.0 | 24 |
| nestedborrow | Ordinary | 3,252.0 | 17,120.0 | 24 | 20,458.0 | 23,006.0 | 24 |
| nestedborrow | Stock | 3,258.0 | 16,612.0 | 24 | 20,338.0 | 22,878.0 | 24 |
| nestedborrow | Ownership | 3,414.0 | 18,910.0 | 24 | 15,236.0 | 16,068.0 | 24 |
| taskmatrix | Ordinary | 3,580.0 | 17,604.0 | 24 | 21,358.0 | 24,108.0 | 24 |
| taskmatrix | Stock | 3,536.0 | 17,254.0 | 24 | 21,488.0 | 24,020.0 | 24 |
| taskmatrix | Ownership | 3,812.0 | 18,976.0 | 24 | 15,570.0 | 17,572.0 | 24 |
| recordstage | Ordinary | 3,204.0 | 17,116.0 | 24 | 20,362.0 | 22,992.0 | 24 |
| recordstage | Stock | 3,168.0 | 16,676.0 | 24 | 20,288.0 | 22,908.0 | 24 |
| recordstage | Ownership | 3,204.0 | 18,588.0 | 24 | 15,184.0 | 16,258.0 | 24 |
| sleepresult | Ordinary | 3,440.0 | 17,220.0 | 24 | 22,172.0 | 26,944.0 | 24 |
| sleepresult | Stock | 3,434.0 | 16,650.0 | 24 | 21,970.0 | 26,800.0 | 24 |
| sleepresult | Ownership | 3,402.0 | 18,916.0 | 24 | 15,552.0 | 17,486.0 | 24 |
| buildtext | Ordinary | 4,180.0 | 17,344.0 | 24 | 22,090.0 | 25,960.0 | 24 |
| buildtext | Stock | 4,194.0 | 16,962.0 | 24 | 21,980.0 | 25,850.0 | 24 |
| buildtext | Ownership | 4,436.0 | 19,176.0 | 24 | 16,248.0 | 17,684.0 | 24 |
| replace | Ordinary | 2,404.0 | 17,184.0 | 24 | 20,414.0 | 22,992.0 | 24 |
| replace | Stock | 2,372.0 | 16,614.0 | 24 | 20,264.0 | 22,916.0 | 24 |
| replace | Ownership | 3,010.0 | 18,788.0 | 24 | 15,602.0 | 16,760.0 | 24 |
| guardpair | Ordinary | 3,328.0 | 17,184.0 | 24 | 20,966.0 | 22,956.0 | 24 |
| guardpair | Stock | 3,360.0 | 16,740.0 | 24 | 20,636.0 | 22,882.0 | 24 |
| guardpair | Ownership | 3,394.0 | 18,784.0 | 24 | 15,366.0 | 16,896.0 | 24 |
| deadlines | Ordinary | 3,454.0 | 17,284.0 | 24 | 22,258.0 | 26,900.0 | 24 |
| deadlines | Stock | 3,466.0 | 16,776.0 | 24 | 21,568.0 | 26,798.0 | 24 |
| deadlines | Ownership | 3,376.0 | 18,980.0 | 24 | 15,564.0 | 17,548.0 | 24 |
| forwardpipe | Ordinary | 3,406.0 | 17,052.0 | 24 | 20,694.0 | 23,032.0 | 24 |
| forwardpipe | Stock | 3,410.0 | 16,672.0 | 24 | 21,196.0 | 22,930.0 | 24 |
| forwardpipe | Ownership | 3,578.0 | 18,912.0 | 24 | 15,840.0 | 17,522.0 | 24 |
| parallel4 | Ordinary | 3,144.0 | 16,928.0 | 24 | 20,704.0 | 22,962.0 | 24 |
| parallel4 | Stock | 3,144.0 | 16,484.0 | 24 | 21,098.0 | 22,890.0 | 24 |
| parallel4 | Ownership | 3,228.0 | 18,788.0 | 24 | 15,830.0 | 17,514.0 | 24 |

```sh
for w in loopview loanstream pairqueue guardstream launchbatch seedhist listborrow splitwork guardloop retire defergrowth viewgrowth retain branchworkers recoverymap maptrim framehist lendbytes fieldreturn nestedborrow taskmatrix recordstage sleepresult buildtext replace guardpair deadlines forwardpipe parallel4
do
    GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1 taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --stock-go "$GOROOT_BOOTSTRAP/bin/go" --samples 204 --sampler-cpu 1
done
```

### Guarding compound assignments

The [generator](testdata/bench/measure_local_borrows.py) creates 1,000 functions with recovery handlers. Each function evaluates `sum += 42 / *p + step(p)` ten times. The helper increments the divisor. The equivalent control calls `step` first, then saves `*p` and uses both values in the compound assignment. In a one-function sample, the [previous compiler](https://github.com/yaseralnajjar/go/commit/be95580b668ced31a8db884a092d6da8928ff710) emitted references to `runtime.panicdivide` for the direct form, which the ownership linker rejects. Only the control was timed with that compiler.

| Compiler and arguments | Median CPU (ms) | Median elapsed (ms) | Median peak RSS (KiB) |
| --- | ---: | ---: | ---: |
| Before, named | 3,162 | 5,599 | 145,072 |
| After, named | 3,034 | 6,061 | 144,304 |
| After, direct | 2,851 | 5,450 | 153,396 |

The [raw samples](testdata/bench/results/expression-faults.json) cover 15 randomized rounds after one warmup. The two named rows compare the same source. On unchanged source, median CPU time fell by 4.0% and peak RSS fell by 768 KiB. With the revised compiler the direct form took 6.0% less CPU time and 9,092 KiB more peak memory than the named form. Other tests ran concurrently, so elapsed time includes contention. These measurements cover compilation only.

Build the previous compiler under `BASE` and this one under `GOROOT`. Choose an available CPU.

```sh
cd "$GOROOT"
taskset -c 2 python3 src/cmd/compile/internal/ownership/testdata/bench/measure_local_borrows.py \
    "$BASE/pkg/tool/linux_amd64/compile" "$GOROOT/pkg/tool/linux_amd64/compile" \
    --expression-faults --samples 15
```

### Guarding a divisor changed by a later call

The [generator](testdata/bench/measure_local_borrows.py) creates 1,000 functions with recovery handlers. Each function calls `pair(42 / *p, new(step(p)))` ten times. The helper increments the divisor. The equivalent control saves the second argument first, then loads the divisor and computes the quotient in separate statements. In a one-function sample, the [previous compiler](https://github.com/yaseralnajjar/go/commit/39a926536862d7335e2c8b3a5e2584650e31b556) emitted references to `runtime.panicdivide` for the direct form, which the ownership linker rejects. Only the control was timed with that compiler.

| Compiler and arguments | Median CPU (ms) | Median elapsed (ms) | Median peak RSS (KiB) |
| --- | ---: | ---: | ---: |
| Before, named | 4,514 | 6,772 | 193,892 |
| After, named | 4,492 | 7,512 | 196,924 |
| After, direct | 4,070 | 6,681 | 174,800 |

The [raw samples](testdata/bench/results/argument-faults.json) cover 15 randomized rounds after one warmup. The two named rows compare the same source. On unchanged source, median CPU time fell by 0.5% and peak RSS rose by 3,032 KiB. With the revised compiler, the direct form took 9.4% less CPU time and 22,124 KiB less peak memory than the named form. It also has fewer declarations. Other tests ran concurrently, so elapsed time includes contention. These measurements cover compilation only.

Build the previous compiler under `BASE` and this one under `GOROOT`. Choose an available CPU.

```sh
cd "$GOROOT"
taskset -c 2 python3 src/cmd/compile/internal/ownership/testdata/bench/measure_local_borrows.py \
    "$BASE/pkg/tool/linux_amd64/compile" "$GOROOT/pkg/tool/linux_amd64/compile" \
    --argument-faults --samples 15
```

### Evaluating a fallible second argument

The [generator](testdata/bench/measure_local_borrows.py) creates 1,000 functions with ten calls apiece. Each call saves a value through `p`, then increments that value in a helper that can panic. The function has a recovery handler. The control names both temporary pointers before passing them to the function. The second form passes both directly, as in `pair(new(*p), new(step(p, fail)))`. The [previous compiler](https://github.com/yaseralnajjar/go/commit/e005eb078e4b17b8ec70042d820932894e1bc013) rejects the second form.

| Compiler and arguments | Median CPU (ms) | Median elapsed (ms) | Median peak RSS (KiB) |
| --- | ---: | ---: | ---: |
| Before, named | 5,041 | 7,729 | 220,384 |
| After, named | 5,113 | 7,076 | 218,552 |
| After, direct | 4,772 | 6,986 | 202,512 |

For unchanged source, median CPU time increased by 1.4% and peak RSS fell by 1,832 KiB. With the revised compiler the direct form took 6.7% less CPU time and 16,040 KiB less peak memory than the named form. The direct form also has fewer declarations to analyze. The [raw samples](testdata/bench/results/argument-order.json) cover 15 randomized compilation rounds after one warmup. Other work ran on this host during the measurement, so elapsed time includes contention.

Build the previous compiler under `BASE` and this one under `GOROOT`. Choose an available CPU.

```sh
cd "$GOROOT"
taskset -c 2 python3 src/cmd/compile/internal/ownership/testdata/bench/measure_local_borrows.py \
    "$BASE/pkg/tool/linux_amd64/compile" "$GOROOT/pkg/tool/linux_amd64/compile" \
    --argument-order --samples 15
```

### Passing fresh pointers directly to calls

The [generator](testdata/bench/measure_local_borrows.py) creates 1,000 functions with ten calls to a read-only function apiece. For each call it either names the pointer first, as in `p := new(x)` followed by `read(p)`, or passes `read(new(x))` directly. The [previous compiler](https://github.com/yaseralnajjar/go/commit/647ebefa4b45223433cde7cf28d789a73a8d5aa2) rejects the direct form.

| Compiler and argument | Median CPU (ms) | Median elapsed (ms) | Median peak RSS (KiB) |
| --- | ---: | ---: | ---: |
| Before, named | 1,856 | 3,397 | 98,392 |
| After, named | 1,748 | 3,085 | 99,724 |
| After, direct | 1,307 | 2,273 | 78,580 |

On the unchanged input median CPU time fell 5.8% and median peak RSS rose by 1,332 KiB. Within the revised compiler, compiling direct arguments used 25.2% less CPU time and 21,144 KiB less peak memory. The direct form also has fewer local declarations to analyze. These numbers measure compiler cost on generated source and say nothing about application speed.

The [raw samples](testdata/bench/results/temporary-calls.json) cover 15 randomized rounds after one warmup. Other jobs ran concurrently on this host. Build the earlier compiler under `BASE` and this compiler under `GOROOT`. Choose an available CPU.

```sh
cd "$GOROOT"
taskset -c 2 python3 src/cmd/compile/internal/ownership/testdata/bench/measure_local_borrows.py \
    "$BASE/pkg/tool/linux_amd64/compile" "$GOROOT/pkg/tool/linux_amd64/compile" \
    --temporary-calls --samples 15
```

### Calls through shared pointer copies

The [generator](testdata/bench/measure_local_borrows.py) creates 1,000 functions, each with ten pairs of calls to a read-only function. For each pair, `q` copies `p`. The second pointer `r` copies either `q` (a chain) or `p` (two copies of the same pointer). The earlier compiler at [4533a090](https://github.com/yaseralnajjar/go/commit/4533a0902bf03a881b9085cdf3fa1d6b1682707c) rejects the second form.

| Compiler and source | Median CPU (ms) | Median elapsed (ms) | Median peak RSS (KiB) |
| --- | ---: | ---: | ---: |
| Before, chain | 2,913 | 4,788 | 133,996 |
| After, chain | 2,956 | 5,015 | 132,928 |
| After, same pointer | 2,915 | 4,812 | 134,404 |

For the unchanged chain, median CPU time increased by 1.5% and median peak RSS fell by 1,068 KiB. With the new compiler the two copies of the same pointer took 1.4% less CPU time and 1,476 KiB more peak memory than the chain. The [raw samples](testdata/bench/results/shared-calls.json) cover 15 randomized rounds after one warmup. The host ran other tests concurrently, so elapsed times include contention. These measurements cover compilation only.

Build the earlier compiler under `BASE` and the revised one under `GOROOT`. Choose an available CPU.

```sh
cd "$GOROOT"
taskset -c 2 python3 src/cmd/compile/internal/ownership/testdata/bench/measure_local_borrows.py \
    "$BASE/pkg/tool/linux_amd64/compile" "$GOROOT/pkg/tool/linux_amd64/compile" \
    --shared-calls --samples 15
```

### Parallel declarations of local borrows

The [generator](testdata/bench/measure_local_borrows.py) creates 1,000 functions with ten address and scalar pairs each. It changes only whether the pointer and scalar are bound in one declaration or two. The compiler at [bd5421cb](https://github.com/yaseralnajjar/go/commit/bd5421cb84730791b20d24f356e9194cbef8bf05) rejected the parallel form.

| Compiler and binding | Median CPU (ms) | Median elapsed (ms) | Median peak RSS (KiB) |
| --- | ---: | ---: | ---: |
| Before, separate | 1,918 | 2,426 | 115,260 |
| After, separate | 1,975 | 3,046 | 115,936 |
| After, parallel | 1,905 | 2,595 | 116,144 |

On the unchanged input median CPU time rose 3.0% and peak RSS rose 676 KiB. Within the revised compiler the parallel form used 3.6% less CPU time and 208 KiB more peak memory than separate declarations. The [raw samples](testdata/bench/results/parallel-declarations.json) come from 15 randomized rounds after one warmup, with memory sampled in separate runs. Other jobs ran on the host. These compilation measurements cannot establish an application speedup.

Build the previous compiler under `BASE` and this compiler under `GOROOT`. Choose an available CPU.

```sh
cd "$GOROOT"
taskset -c 2 python3 src/cmd/compile/internal/ownership/testdata/bench/measure_local_borrows.py \
    "$BASE/pkg/tool/linux_amd64/compile" "$GOROOT/pkg/tool/linux_amd64/compile" \
    --declarations --samples 15
```

### Borrowing from disjoint index ranges

The [compiler comparison](testdata/bench/measure_local_borrows.py) generates 1,000 functions with ten calls each. Each call takes one pointer from the first half of a four-record array and another from the second half. The two-field case also uses different fields in each record. The one-field case requires the compiler to prove that the row indices cannot coincide. The [earlier v142 compiler](https://github.com/yaseralnajjar/go/commit/e6e8f44ead51484f2f2ef7434b1d2a199e139b8a) rejects the one-field case.

| Compiler and workload | Median CPU (ms) | Median elapsed (ms) | Median peak RSS (KiB) |
| --- | ---: | ---: | ---: |
| Before, two fields | 5,383 | 6,427 | 306,468 |
| After, two fields | 5,302 | 6,641 | 305,064 |
| After, one field | 5,401 | 6,502 | 289,372 |

On the revised compiler, the one-field case used 1.9% more CPU time and 5.1% less peak resident memory than the two-field case. The [15 samples per configuration](testdata/bench/results/index-intervals.json) followed a warmup. The script shuffled the order each round and sampled memory in separate invocations. Other tests ran concurrently. This measures compilation, including code generation. It cannot isolate time spent in the analysis or establish a change in application performance.

To reproduce, build the earlier v142 compiler under `BASE` and the revised compiler under `GOROOT`. Choose an available CPU.

```sh
cd "$GOROOT"
taskset -c 2 python3 src/cmd/compile/internal/ownership/testdata/bench/measure_local_borrows.py \
    "$BASE/pkg/tool/linux_amd64/compile" "$GOROOT/pkg/tool/linux_amd64/compile" \
    --intervals --samples 15
```

### Measuring the cost of ownership traversal

The [compiler benchmark](testdata/bench/measure_local_borrows.py) builds identical inputs with both compilers. It checks object bytes after each memory run, including warmup. Each input has 1,000 functions with ten operations per function. The cases cover scalar expressions, writes to two halves of an array, interleaved writes and call arguments that can fail. Timing runs and peak memory runs are separate. The benchmark randomizes their order by compiler and input within each round.

Use [930f5242](https://github.com/yaseralnajjar/go/commit/930f52426afac5b1829ea594bc837e1fd8a88f50) as `BASE` and the revised tree as `GOROOT`. Run from this directory on an idle machine with an available logical CPU.

```sh
taskset -c 2 python3 testdata/bench/measure_local_borrows.py \
    "$BASE/pkg/tool/linux_amd64/compile" "$GOROOT/pkg/tool/linux_amd64/compile" \
    --traversal --samples 21
```

To locate allocation sites, generate one input and profile each compiler separately. The allocation profile estimates cumulative allocated bytes. Use the benchmark above for peak resident memory and timing.

```sh
PYTHONPATH=testdata/bench python3 -c 'from measure_local_borrows import source; print(source("interleaved"))' > /tmp/ownership-walk.go
GOMAXPROCS=1 "$GOROOT/pkg/tool/linux_amd64/compile" -c 1 -ownership -complete -p scale \
    -o /tmp/ownership-walk.a -memprofile /tmp/ownership-walk.mem -memprofilerate=65536 /tmp/ownership-walk.go
"$GOROOT/bin/go" tool pprof -top -alloc_space "$GOROOT/pkg/tool/linux_amd64/compile" /tmp/ownership-walk.mem
```

### Compiling borrows of interleaved elements

The [compiler benchmark](testdata/bench/measure_local_borrows.py) generates 1,000 functions with ten pairs of writes each. Both variants use two pointers to a 16-element array. The control accesses the lower and upper halves. The second variant uses even and odd elements. Both return the same sum.

Use [9ab9e859](https://github.com/yaseralnajjar/go/commit/9ab9e8593d1f7964649f0999285a6a49b988afdd) as `BASE` and the revised tree as `GOROOT`. Choose an available CPU on an idle machine.

```sh
taskset -c 2 python3 testdata/bench/measure_local_borrows.py \
    "$BASE/pkg/tool/linux_amd64/compile" "$GOROOT/pkg/tool/linux_amd64/compile" \
    --interleaved --samples 21
```

Compare the halves across revisions, then compare both layouts on the revised compiler. Each sample measures compile time, CPU time and peak resident memory.

### Compiling borrows with saved indices

The [compiler benchmark](testdata/bench/measure_local_borrows.py) generates 1,000 functions with ten pairs of writes each. Both programs compute `l := x & 7`. The control computes the second index as `8 + (x & 7)`. The other form uses `8 + l`. The array, pointers, writes and final reads are identical.

Use [6cb0e2aa](https://github.com/yaseralnajjar/go/commit/6cb0e2aa2b87db628d252e98c49dc193bb74b0ad) as `BASE` and the revised tree as `GOROOT`. Choose an available CPU on an idle machine.

```sh
taskset -c 2 python3 testdata/bench/measure_local_borrows.py \
    "$BASE/pkg/tool/linux_amd64/compile" "$GOROOT/pkg/tool/linux_amd64/compile" \
    --saved-indices --samples 21
```

Compare the repeated mask across compilers and then both forms on the revised compiler. The benchmark measures compiler wall time, CPU time and peak resident memory.

### Compiling array borrows in range loops

The [compiler benchmark](testdata/bench/measure_local_borrows.py) generates 1,000 functions with ten loops each. Every loop fills the lower and upper halves of a 16-element array through separate pointers. The control masks the loop key with `i & 7`. The second program uses `i` directly. Both visit the same elements because the loop runs over `range 8`.

Use [63dce8a9](https://github.com/yaseralnajjar/go/commit/63dce8a9604caefacb767bc73063a15ada6887db) as `BASE` and the revised checkout as `GOROOT`. Choose an available CPU on an idle machine.

```sh
taskset -c 2 python3 testdata/bench/measure_local_borrows.py \
    "$BASE/pkg/tool/linux_amd64/compile" "$GOROOT/pkg/tool/linux_amd64/compile" \
    --range-keys --samples 21
```

Compare the two compilers on the masked loop to measure the effect on previously accepted programs. Compare both loop forms on the revised compiler to measure the cost of using the original keys. These measurements cover compilation time, compiler CPU use and peak resident memory. They do not measure executable performance.

### Compiling bounded array borrows

The [compiler benchmark](testdata/bench/measure_local_borrows.py) builds 1,000 functions with ten pairs of writes each. Each pair of pointers shares a 16-element array. Both programs compute the same sum. The control uses elements 0 and 8. The second program uses `x & 7` and `8 + (x & 7)`, which require the compiler to track a range of indices per pointer.

Use [6a72ab90](https://github.com/yaseralnajjar/go/commit/6a72ab90cfe04cc342491dc105ed755ea0207a94) as `BASE` and the revised checkout as `GOROOT`. Choose an available CPU on an idle machine. The first compiler only runs the control. Compare the control across builds and then the two programs on the revised compiler.

```sh
taskset -c 2 python3 testdata/bench/measure_local_borrows.py \
    "$BASE/pkg/tool/linux_amd64/compile" "$GOROOT/pkg/tool/linux_amd64/compile" \
    --array-ranges --samples 21
```

### Compiling writes through separate copies

The [local borrow benchmark](testdata/bench/measure_local_borrows.py) generates 1,000 functions with ten three-element arrays each. Both forms update the first element through the original pointer and the others through two local pointers. The control takes explicit element addresses. The new form copies the array pointer twice. The allocation, stored values and final reads stay the same.

Use [429871f0](https://github.com/yaseralnajjar/go/commit/429871f0703d5c12a32b27186dc521f11bc13103) as `BASE` and the revised checkout as `GOROOT`. Run from this directory on an idle machine with a CPU available for the benchmark.

```sh
taskset -c 2 python3 testdata/bench/measure_local_borrows.py \
    "$BASE/pkg/tool/linux_amd64/compile" "$GOROOT/pkg/tool/linux_amd64/compile" \
    --projection-copies --samples 21
```

Compare the control on both compilers to measure the change for existing programs. Compare the two forms on the revised compiler to measure the cost of each spelling. The earlier compiler rejects the second form. The script randomizes the order within each round, discards a warm-up round and reports wall time, CPU time and peak RSS.

The following medians are from 21 samples per case. The earlier compiler is [429871f0](https://github.com/yaseralnajjar/go/commit/429871f0703d5c12a32b27186dc521f11bc13103) and the revised compiler is [6a72ab90](https://github.com/yaseralnajjar/go/commit/6a72ab90cfe04cc342491dc105ed755ea0207a94).

| Compiler and source | Wall time (ms) | CPU time (ms) | Peak RSS (KiB) |
| --- | ---: | ---: | ---: |
| Earlier, element addresses | 3,061 | 3,030 | 228,880 |
| Revised, element addresses | 3,024 | 2,992 | 226,048 |
| Revised, array pointer copies | 2,695 | 2,665 | 210,992 |

The pointer-copy form compiled 10.9% faster than explicit addresses on the revised compiler and used 6.7% less peak memory. The comparison measures compilation of these two programs only.

### Borrowing fields at variable indices on v142

The [compiler benchmark](testdata/bench/measure_local_borrows.py) generates 1,000 functions with ten calls each. Each call updates the first field of one record using the second field of another selection from the same array. Both versions compute two masked indices, create two record pointers and pass pointers to their fields. Only the subscripts differ. The fixed case uses rows zero and one. The variable case can select the same row twice. The v141 compiler rejects the latter call because it cannot prove that the fields are separate.

| Compiler and indices | Median CPU (ms) | Median elapsed (ms) | Median peak RSS (KiB) |
| --- | ---: | ---: | ---: |
| v141 fixed | 5,069 | 7,936 | 283,148 |
| v142 fixed | 5,006 | 7,566 | 275,464 |
| v142 variable | 5,266 | 7,835 | 290,640 |

On v142, the variable case took 5.2% more compiler CPU time and 5.5% more peak memory than the fixed case. The [raw measurements](testdata/bench/results/stack-cells-v142.json) contain 15 samples per configuration after a warmup. The script randomized the order in each round. Separate compiler invocations measured timing and peak memory on one logical CPU. Concurrent tests on this host affected elapsed times. This measures the entire compilation, including code generation for variable indices.

To reproduce, set `BASE` to the [v141 checkout](https://github.com/yaseralnajjar/go/commit/83ea676c6ab42c44761786b99593d7915039a33c) and `GOROOT` to the v142 checkout. Build both toolchains and choose an available CPU.

```sh
cd "$GOROOT"
taskset -c 2 python3 src/cmd/compile/internal/ownership/testdata/bench/measure_local_borrows.py \
    "$BASE/pkg/tool/linux_amd64/compile" "$GOROOT/pkg/tool/linux_amd64/compile" \
    --rows --samples 15
```

### Ordinary builds with shared pointer copies

The [matched ordinary compiler comparison](testdata/bench/results/ordinary-shared-copies.json) used [48 pairs per input](#matched-ordinary-compiler-builds-on-v135). All 29 ordinary objects matched stock Go 1.27.5 byte for byte. These measurements compare the entire fork with stock Go. They cannot attribute a change to a specific compiler pass.

| Measure | Minimum | Median | Maximum | Higher in fork out of 29 |
| --- | ---: | ---: | ---: | ---: |
| Elapsed time (%) | −24.85 | −1.88 | +23.24 | 13 |
| CPU time (%) | −4.56 | −0.77 | +8.46 | 11 |
| Peak RSS (KiB) | +164 | +534 | +1,012 | 29 |
| Anonymous at peak (KiB) | −80 | −8 | +206 | 12 |
| Other at peak (KiB) | +198 | +520 | +716 | 29 |
| Executable mapping (KiB) | −120 | −56 | +72 | 10 |
| Writable mapping (KiB) | +4 | +8 | +12 | 29 |
| Read-only mapping (KiB) | +184 | +504 | +760 | 29 |

The median difference in peak memory was 534 KiB, with higher read-only residency on all inputs. Other tests were running on the host. The spread in elapsed time limits conclusions about speed. The memory increase remains a release issue.

### Ordinary builds with the index range analysis

The [ordinary compiler comparison](testdata/bench/results/ordinary-index-intervals.json) used the [same procedure](#matched-ordinary-compiler-builds-on-v135) as the earlier v142 run. For each measure and input, 48 pairs alternated which compiler ran first. All 29 ordinary objects matched stock Go 1.27.5 byte for byte.

| Measure | Minimum | Median | Maximum | Higher in fork out of 29 |
| --- | ---: | ---: | ---: | ---: |
| Elapsed time (%) | −8.65 | −3.12 | +8.53 | 10 |
| CPU time (%) | −7.90 | −2.06 | +5.32 | 8 |
| Peak RSS (KiB) | +182 | +416 | +692 | 29 |
| Anonymous at peak (KiB) | −48 | −4 | +50 | 10 |
| Other at peak (KiB) | +188 | +436 | +696 | 29 |
| Executable mapping (KiB) | −156 | −60 | +4 | 6 |
| Writable mapping (KiB) | −68 | −64 | −62 | 0 |
| Read-only mapping (KiB) | +308 | +500 | +820 | 29 |

The measurements compare the entire fork against stock. The direction of the median CPU change differs from the [earlier run](#matched-ordinary-compiler-builds-on-v142). Concurrent tests varied the load on the host, so neither run establishes a consistent speedup. Peak memory increased on every input in this run. Separate mapping samples also showed more read-only pages on every input.

### Matched ordinary compiler builds on v142

All 29 ordinary object files matched stock Go 1.27.5 byte for byte. The [raw observations](testdata/bench/results/linux-amd64-v142-ordinary.json) use the [v135 procedure and commands](#matched-ordinary-compiler-builds-on-v135) with the v142 sources. For each workload and measure, 48 pairs alternated which compiler ran first. The table summarizes the change from stock to the fork across the 29 workload medians.

| Measure | Minimum | Median | Maximum | Higher in fork out of 29 |
| --- | ---: | ---: | ---: | ---: |
| Elapsed time (%) | −28.28 | +1.14 | +55.80 | 16 |
| CPU time (%) | −7.65 | +3.55 | +8.60 | 21 |
| Peak RSS (KiB) | −8 | +410 | +602 | 28 |
| Anonymous at peak (KiB) | −50 | 0 | +150 | 13 |
| Other at peak (KiB) | +176 | +434 | +696 | 29 |
| Executable mapping (KiB) | −188 | −124 | +4 | 3 |
| Writable mapping (KiB) | −68 | −64 | −62 | 0 |
| Read-only mapping (KiB) | +308 | +500 | +820 | 29 |

The median increase in compiler CPU time and the higher peak resident memory on 28 inputs remain release concerns. The largest CPU increase was on `nestedborrow`. Read-only pages increased on all inputs in the separate mapping samples. Those samples cannot be added to the peak measurements. Other tests ran concurrently, so elapsed times include substantial scheduling noise. These observations cover the full fork with ownership disabled. They cannot attribute a cost to any one analysis.

### Sharing index checks within basic blocks

The [width benchmark](indexwidth_internal_test.go) compares two functions that perform the same operations. Each defines separate index variables, uses each one once and then overwrites it. One groups the three statements for each index. The other puts all definitions first, then all uses, then all replacements. The [repeated access benchmark](indexflow_internal_test.go) uses a single index for every store.

| Access pattern | Before (bytes/op) | After (bytes/op) | Before (allocations/op) | After (allocations/op) |
| --- | ---: | ---: | ---: | ---: |
| 32 separated | 251,840 | 68,496 | 2,996 | 1,083 |
| 128 separated | 3,477,408 | 274,768 | 36,450 | 4,089 |
| 512 separated | 53,286,784 | 1,117,984 | 540,286 | 16,032 |
| 512 adjacent | 918,352 | 918,352 | 14,969 | 14,969 |
| 1,024 repeated | 924,912 | 774,032 | 12,422 | 10,372 |

The [eight alternating pairs](testdata/bench/results/array-index-blocks.json) compare [4e83b4e4](https://github.com/yaseralnajjar/go/commit/4e83b4e42847f2b0d13061d69ee766bd9b4eba09) with the block optimization. Each operation analyzes a single function. The new check avoids allocating a proof for each intervening statement and variable. For 512 separated uses, median elapsed time fell from 411 ms to 4.46 ms. The slower version completed only one operation in some samples. The repeated case at 1,024 uses took 3.30 ms versus 3.02 ms before. Other tests ran concurrently, so these timings are sensitive to host scheduling. This experiment does not measure program execution. Joins can still require separate checks for every incoming definition.

To repeat, use the original v141 checkout under `BASE` and the optimized checkout under `GOROOT`. Copy the new benchmark file into the original checkout or use a Go build overlay. Build once per checkout, then run the binaries eight times on one available CPU, alternating which runs first.

```sh
pkg=cmd/compile/internal/ownership
for root in "$BASE" "$GOROOT"
do
    GOROOT="$root" "$root/bin/go" test -c -o "$root/index.test" "$pkg"
    GOMAXPROCS=1 taskset -c 1 "$root/index.test" -test.run '^$' \
        -test.bench '^BenchmarkArrayIndex(Flow|Width)$' -test.benchmem -test.benchtime=250ms
done
```

### Reassigning indices on v141

This comparison and the matched ordinary build comparison below used [4e83b4e4](https://github.com/yaseralnajjar/go/commit/4e83b4e42847f2b0d13061d69ee766bd9b4eba09) before the basic block optimization.

The [compiler benchmark](testdata/bench/measure_local_borrows.py) generates 1,000 functions with ten array borrows each. Each borrow uses `k := x & 1`, `i := k` and `i = 1 - i` after address selection. Only the subscript changes. The stable case takes `&v[k]` and the reassigned case takes `&v[i]`. The v140 compiler rejects the latter.

| Compiler and source | Median CPU (ms) | Median elapsed (ms) | Median peak (KiB) |
| --- | ---: | ---: | ---: |
| v140 stable | 3,275 | 5,026 | 176,436 |
| v141 stable | 3,188 | 4,598 | 175,264 |
| v141 reassigned | 3,397 | 4,906 | 174,292 |

On v141 the reassigned form used 6.6% more compiler CPU time and 0.6% less sampled peak memory than the stable form. The [15 samples per configuration](testdata/bench/results/array-index-v141.json) followed a warmup. The benchmark shuffled the order and ran on one logical CPU while other tests ran on the host. Peak memory and timing used separate invocations. These numbers measure compilation only.

The [analysis benchmark](indexflow_internal_test.go) repeats assignments to elements selected by one index before a final assignment to that index. Eight runs measured 14,384 bytes per operation for 16 uses, 114,352 for 128 and 924,912 for 1,024. Each operation checks one function. Separate indices can need different proofs at the same point, so this result does not predict the cost of tracking many independent variables.

Use the [v140 compiler](https://github.com/yaseralnajjar/go/commit/537dbd12c0c8d433b5c92b67c1106821c4d44c20) under `BASE` and v141 under `GOROOT`. Choose available CPUs.

```sh
taskset -c 2 python3 src/cmd/compile/internal/ownership/testdata/bench/measure_local_borrows.py \
    "$BASE/pkg/tool/linux_amd64/compile" "$GOROOT/pkg/tool/linux_amd64/compile" --indices --samples 15
GOMAXPROCS=1 taskset -c 1 "$GOROOT/bin/go" test -run '^$' -count=8 -bench '^BenchmarkArrayIndexFlow$' \
    -benchtime=400ms -benchmem cmd/compile/internal/ownership
```

### Matched ordinary compiler builds on v141

All 29 ordinary object files matched stock Go 1.27.5 byte for byte. The [raw samples](testdata/bench/results/linux-amd64-v141-ordinary.json) use the [v135 procedure and commands](#matched-ordinary-compiler-builds-on-v135) with the v141 checkout. The comparison uses the same official bootstrap tools, import archives and build flags for both compilers. Each workload contributed 48 alternating pairs per measure. The table summarizes the change in the workload medians from stock to the fork.

| Measure | Minimum | Median | Maximum | Higher in fork out of 29 |
| --- | ---: | ---: | ---: | ---: |
| Elapsed time (%) | -19.79 | +0.64 | +40.14 | 18 |
| CPU time (%) | -3.61 | +2.15 | +8.72 | 21 |
| Peak RSS (KiB) | +326 | +556 | +784 | 29 |
| Anonymous at peak (KiB) | -42 | -2 | +56 | 14 |
| Other at peak (KiB) | +342 | +540 | +786 | 29 |
| Executable mapping (KiB) | -132 | -68 | +60 | 3 |
| Writable mapping (KiB) | -20 | -16 | -16 | 0 |
| Read-only mapping (KiB) | +364 | +588 | +812 | 29 |

Ordinary compiler peak memory increased on every input. Separate samples showed a median increase of 588 KiB in read-only compiler mappings. Those samples cannot be added to the peak measurements. CPU time increased most on `listborrow`. Concurrent test workloads on the host make elapsed times particularly sensitive to scheduling. This comparison covers the entire fork and cannot isolate the effect of a single change.

### Selecting a field through a pointer on v140

The [compiler benchmark](testdata/bench/measure_local_borrows.py) generates 1,000 functions, each with ten local two-field records. The direct form uses `p := &v.b` followed by `q := p`. The second form uses `p := &v` followed by `q := &p.b`. Both pass `q` to the same reader. The v139 compiler rejects the second form.

| Compiler and source | Median CPU (ms) | Median elapsed (ms) | Median peak (KiB) |
| --- | ---: | ---: | ---: |
| v139 direct | 2,120 | 2,577 | 142,888 |
| v140 direct | 2,023 | 2,626 | 142,168 |
| v140 through a pointer | 2,202 | 2,711 | 138,800 |

On v140, selecting the field through a pointer took 8.9% more compiler CPU time and used 2.4% less peak resident memory than taking the field address directly. The [15 samples](testdata/bench/results/local-field-v140.json) per configuration followed a warmup. They ran in randomized order on one logical CPU. Other tests ran concurrently on the host. Timing and memory sampling used separate invocations. These results measure compilation only.

To repeat, use [v139](https://github.com/yaseralnajjar/go/commit/58d5ae2adf457e1d56c210a39203354215104be8) under `BASE` and v140 under `GOROOT`. Select an available logical CPU.

```sh
taskset -c 2 python3 src/cmd/compile/internal/ownership/testdata/bench/measure_local_borrows.py \
    "$BASE/pkg/tool/linux_amd64/compile" "$GOROOT/pkg/tool/linux_amd64/compile" --projections --samples 15
```

### Compiling copies of local addresses on v139

The [source generator](testdata/bench/measure_local_borrows.py) compiles 1,000 functions with ten operations each. Each function uses scalar values, passes each address directly to a reader, saves it in a local before the call, or copies that local once before the call. The last form requires v139. This test measures the compiler. It does not run the compiled code.

The [15 samples per configuration](testdata/bench/results/local-copy-v139.json) followed one warmup in randomized order. Each timing used one logical CPU. A separate run sampled peak resident memory. Other tests ran on the host, so wall times are especially sensitive to contention.

| Source | v138 median CPU (ms) | v139 median CPU (ms) | v138 median peak (KiB) | v139 median peak (KiB) |
| --- | ---: | ---: | ---: | ---: |
| Scalars | 389 | 397 | 55,108 | 55,196 |
| Direct addresses | 1,112 | 1,058 | 80,856 | 79,940 |
| Saved addresses | 1,278 | 1,286 | 97,820 | 99,060 |
| Saved addresses with one extra copy | Rejected | 1,473 | Rejected | 112,152 |

On v139 the additional 10,000 bindings cost 14.5% more CPU time and 13.2% more peak resident memory than the saved addresses alone. This includes parsing and compiling the extra declarations. The three controls show mixed changes between versions.

To repeat, use the compiler from [v138](https://github.com/yaseralnajjar/go/commit/d080bdd2d5a1a7bbd8fb7674353e358fa311ec37) under `BASE` and the v139 compiler under `GOROOT`. Choose an available logical CPU for `taskset`.

```sh
taskset -c 2 python3 src/cmd/compile/internal/ownership/testdata/bench/measure_local_borrows.py \
    "$BASE/pkg/tool/linux_amd64/compile" "$GOROOT/pkg/tool/linux_amd64/compile" --copies --samples 15
```

### Checking pointer copies on v138

The [compiler benchmark](borrowstore_bench_test.go) builds a chain of pointer copies. One branch reads through the chain and the other writes through the final copy. It exercises the graph traversal shared by direct stores and helper calls. It measures inference on prepared IR and excludes parsing, code generation and program execution.

The [ten pairs](testdata/bench/results/borrow-store-v138.csv) used one logical CPU. Each row below gives medians. Other tests ran on the host during sampling, with substantial variation in elapsed time. These measurements do not establish a speedup. The new traversal allocated fewer objects at every depth. At depth eight it used 184 extra bytes.

| Copies | v137 µs/op | v138 µs/op | v137 B/op | v138 B/op | v137 allocs/op | v138 allocs/op |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 8 | 76.6 | 71.0 | 19,360 | 19,544 | 361 | 359 |
| 32 | 601.8 | 525.7 | 88,320 | 87,928 | 1,317 | 1,313 |
| 128 | 6,622.6 | 4,855.5 | 348,416 | 347,512 | 4,994 | 4,989 |
| 512 | 89,306.1 | 68,015.3 | 1,406,256 | 1,400,616 | 19,621 | 19,614 |

To repeat, set `BASE` to a built [v137](https://github.com/yaseralnajjar/go/commit/fed44c568b27c38a940a0065cef75a22412e580a) tree and `GOROOT` to v138. Choose an available CPU for `taskset`.

```sh
d=$(mktemp -d)
export GOMAXPROCS=1
GOROOT="$BASE" "$BASE/bin/go" test -c -o "$d/137" cmd/compile/internal/ownership
"$GOROOT/bin/go" test -c -o "$d/138" cmd/compile/internal/ownership
for i in $(seq 1 10); do
    order="138 137"
    if [ $((i % 2)) = 0 ]; then order="137 138"; fi
    for revision in $order; do
        for sample in 8:8000 32:1024 128:128 512:10; do
            taskset -c 4 "$d/$revision" -test.cpu=1 -test.run '^$' -test.benchmem \
                -test.bench "^BenchmarkBorrowStore$/^${sample%:*}$" -test.benchtime="${sample#*:}x"
        done
    done
done
```

### Worker launches on v137

The [branch workload](testdata/bench/branchworkers/main.go) launches 288 children. In the optimized build the compiler folds the parent launches into main. Reserving the final 32 stacks together reduced the number of mmap calls for the whole process from 40 to 9 in a syscall trace. Both runs made 289 mprotect calls. In [splitwork](testdata/bench/splitwork/main.go), the 128 parents execute and each passes new bounds to two children. Only the second launch ends the parent. Publishing the last child on return saves a yield. Both builds made eight mmap calls and 257 mprotect calls.

Each workload link opens a paired comparison against [v136](https://github.com/yaseralnajjar/go/commit/2b716a4e112ec5c65623c1c090699db03dfae36b). The [harness](testdata/bench/measure.py) alternated execution order over 408 pairs on one CPU. The table shows whole-process results for those runs. CPU and elapsed times are medians. Throughput counts payloads received. Each RSS median uses 24 separate samples. Compile time covers the main package with warm dependencies.

| Workload | Version | Wall ms | p99 ms | CPU ms | Payloads/s | Peak KiB | Compile ms | Link ms | Bytes |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [branchworkers](testdata/bench/results/worker-launch-v137/branchworkers.json) | [v136](testdata/bench/results/worker-launch-v137/branchworkers-v136.json) | 1.95 | 5.05 | 1.7285 | 147,965 | 1,448 | 12.72 | 28.89 | 122,367 |
| [branchworkers](testdata/bench/results/worker-launch-v137/branchworkers.json) | [v137](testdata/bench/results/worker-launch-v137/branchworkers-v137.json) | 1.93 | 4.43 | 1.7115 | 149,356 | 1,448 | 13.81 | 29.60 | 122,215 |
| [splitwork](testdata/bench/results/worker-launch-v137/splitwork.json) | [v136](testdata/bench/results/worker-launch-v137/splitwork-v136.json) | 1.72 | 3.25 | 1.5250 | 148,458 | 1,372 | 11.39 | 26.49 | 123,179 |
| [splitwork](testdata/bench/results/worker-launch-v137/splitwork.json) | [v137](testdata/bench/results/worker-launch-v137/splitwork-v137.json) | 1.72 | 3.31 | 1.5125 | 149,171 | 1,314 | 12.31 | 27.00 | 123,051 |

For branchworkers the median paired change in elapsed time was −26.7 µs (95% interval −49.8 to −7.6 µs). For splitwork it was −17.5 µs (−35.3 to +0.2 µs). That interval includes zero. The median paired CPU changes were −15 and −22 µs respectively. The p99 for splitwork rose from 3.25 to 3.31 ms. Both main packages took longer to compile.

The version links open separate 204-run comparisons with ordinary and stock Go. All ordinary executables matched stock Go. Both workloads remained slower in ownership mode. The v137 splitwork run took 1.87 ms with ownership and 1.70 ms without it. In the separate v136 run those times were 1.72 and 1.61 ms. Compare versions within the paired run because the ordinary timings also varied between runs.

To repeat from the ownership directory, set `BASE` to the v136 toolchain root and `STOCK` to the Go 1.27.5 distribution. Use a separate v137 root in `GOROOT`.

```sh
export GOAMD64=v1 GOFLAGS=-buildvcs=false GOMAXPROCS=1
for w in branchworkers splitwork
do
    taskset -c 4 python3 testdata/bench/measure.py "$GOROOT/bin/go" --workload "$w" --samples 408 --sampler-cpu 1 --baseline-ownership-go "$BASE/bin/go"
    for root in "$GOROOT" "$BASE"
    do
        taskset -c 4 python3 testdata/bench/measure.py "$root/bin/go" --workload "$w" --samples 204 --sampler-cpu 1 --stock-go "$STOCK/bin/go"
    done
done
```

The mapping counts come from separate builds of each benchmark directory. Count only successful calls for the named executable.

```sh
out=$(mktemp -d)
for w in branchworkers splitwork
do
    for root in "$BASE" "$GOROOT"
    do
        (cd "testdata/bench/$w" && GOROOT="$root" "$root/bin/go" build -ownership -trimpath -ldflags=-buildid= -o "$out/worker" .)
        taskset -c 4 strace -c -e trace=mmap,mprotect,munmap "$out/worker"
    done
done
```

## Validation and measurement

Run from the repository root with the fork's toolchain. For the native lifetime tests, enable tracing of child processes and install `strace`. Set `GO_TEST_OWNERSHIP_STOCK_LINK` to the absolute path of the upstream linker to exercise mixed-toolchain rejection.

```sh
bin/go test -count=1 -timeout=90m cmd/compile/internal/ownership cmd/compile/internal/noder cmd/compile/internal/walk
bin/go test -count=1 -timeout=90m '-gcflags=cmd/compile/...=-N -l' cmd/compile/internal/ownership cmd/compile/internal/noder cmd/compile/internal/walk
bin/go test -tags=goownership -count=1 -run '^TestOwnership|^FuzzOwnership' runtime
bin/go test -race -tags=goownership -count=1 -run '^TestOwnership|^FuzzOwnership' runtime
GO111MODULE=off bin/go test -count=1 cmd/link/internal/ld/testdata/ownershipsched
```

The second command disables optimization and inlining for the compiler packages being tested. Tests that build example programs choose their own flags for each program. The counts in the [release history](ROADMAP.md#implementation-history) include subtests and fuzz seeds. Separate fuzz runs exercise the targets beyond their initial corpus. Run each fuzzer from its module directory.

The v76 development runs used 500,000 executions of each target below. [Entry and descent](descent_internal_test.go) cover signed initial arguments and arithmetic on recursive edges. The [record tests](recordvalue_internal_test.go) compare moves and drops with independent models. The remaining targets exercise [template decoding](interfacetemplate_internal_test.go) and the [method directory](methodsummary_test.go).

```sh
(
    set -e
    root="$PWD"
    export GOMAXPROCS=2
    cd "$root/src/cmd/compile/internal/ownership"
    for f in FuzzRecursionEntry FuzzRecursionDescent FuzzRecordForest FuzzRecordPermutation FuzzReadTemplate FuzzOptionalMethodDirectory
    do
        "$root/bin/go" test -vet=off -run '^$' -fuzz "^$f$" -fuzztime=500000x .
    done
)
```

The v75 development runs used 500,000 executions of each of eight compiler targets and two runtime targets. The [allocation ledger](ledger_linux_amd64_test.go) compares interval ownership against a byte map. The runtime targets cover the stack retention calculation and the ordering of timers.

```sh
(
    set -e
    root="$PWD"
    export GOMAXPROCS=2
    cd "$root/src/cmd/compile/internal/ownership"
    for f in FuzzLiveRanges FuzzPacketLoan FuzzJoinedLoans FuzzFlowLiveness FuzzFrameUnwind FuzzBufferLoans FuzzProtectedHelpers FuzzChannelJoins
    do
        "$root/bin/go" test -run '^$' -fuzz "^$f$" -fuzztime=500000x .
    done
    cd "$root/src/runtime"
    for f in FuzzOwnershipStackRetain FuzzOwnershipTimerOrder
    do
        "$root/bin/go" test -tags=goownership -run '^$' -fuzz "^$f$" -fuzztime=500000x .
    done
)
```

The v74 checks used 500,000 executions per target for local words, prefix endpoints, table widths, list results and three imported method directories.

```sh
(
    set -e
    go="$PWD/bin/go"
    export GOMAXPROCS=2
    cd src/cmd/compile/internal/ownership
    for f in FuzzLocalWord FuzzPrefixEnd FuzzTableWidth FuzzListResultAudit FuzzErrorMethodDirectory FuzzOptionalMethodDirectory FuzzSliceMethodDirectory
    do
        "$go" test -run '^$' -fuzz "^$f$" -fuzztime=500000x .
    done
)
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

The [channel transfer tests](channelmoves_linux_amd64_test.go) follow each fixed-size payload through its allocating goroutine, mailbox slots and final release. The test overlay adds a goroutine identity to the allocation records. It records puts, takes and full-buffer rotations at the runtime operations that change the slots. Each transfer record fits in one pipe write. The parent checks that the sending goroutine owns the payload, the destination slot is free and the receiver takes the exact published value. A rotation must exchange two occupied slots. A goroutine can release only an object it currently owns.

These tests cover repeated selection, a parallel queue, a deferred close and cancellation with undelivered pointers or slices. Deliberately incorrect traces keep the allocation and release counts balanced. They exercise wrong owners, duplicate publication, missing transfers, slot substitution and address reuse. The optional format is for flat fixed-size objects in these programs. It does not observe arbitrary loads, nested payload ownership, or every possible schedule. Neither trace changes the installed runtime.

The [allocation ledger](ledger_linux_amd64_test.go) keeps live address ranges in order. A new or resized range must fit between its neighbors without wrapping. Adjacent allocations may touch and a retired address may be reused. Tests supply truncated logs, duplicate releases and ranges that overlap only at one byte. The range fuzzer compares insertion and removal with an independent byte map.


The [allocation ledger](ledger_linux_amd64_test.go) uses a test overlay to record acquisitions, successful resizes and releases in the native executable. The parent tracks live addresses, requested sizes and allocation numbers. A moved mapping keeps its allocation number. A reused address receives a new number. The overlay checks zeroed bytes, records a payload word on release and overwrites the retired bytes before returning storage to the pool. It adds no hooks to a normal compiler or runtime build.

The nine workloads cover replacement, maps, pointer transfers, owned slices, string results, recovery, growth and cancellation. Three check released payloads against input sequences. Replacement must retire 1,000,001 generations and use at most two live eight-byte allocations. A worker exchanging a pointer 100,000 times must use a single allocation. Separate tests feed the ledger invalid traces. The log covers allocator operations. It cannot observe every ordinary load or distinguish stale reads that leave results unchanged. System call traces separately cover stack and backing mappings.

```sh
go test -count=1 -v -run '^Test(OwnershipLedger|LedgerReject|ChannelMoveLedger|ChannelMoveReject|DeferredCloseCancellation|SliceTransferCancellation|WorkerSliceCancellation)$' .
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

A zero map can be read, compared with nil, ranged over or passed for reading. Direct delete and clear are harmless on a nil local. An incoming nil borrow uses the runtime's read-only zero value as a descriptor so a nil test distinguishes it from an initialized empty table. A call that might write through a nil map is rejected. A [local alias](stablealias.go) such as `a := m` retains the identity of the source when both names keep the same header. The checker sees reads and writes through either name, including uses under a shadowing declaration. Aliases with a captured or reassigned header are unsupported.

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
