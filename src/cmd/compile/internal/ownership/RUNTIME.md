# Code generation and runtime

[Ownership mode](README.md) · [Checks](CHECKING.md) · [Measurements](MEASUREMENTS.md)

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

## Process arguments and environment

The [checked os package](../../../../os/ownership_linux_amd64.go) provides `Args`, `Getenv` and `LookupEnv`. It supports read-only access in initializers, main and workers. The program cannot change either table. A length check is necessary before indexing or removing the program name.

```go
func main() {
	if len(os.Args) < 2 {
		return
	}
	for _, arg := range os.Args[1:] {
		key, value, ok := strings.Cut(arg, "=")
		if ok {
			println(key, value)
		}
	}
}
```

The [driver](../../../go/internal/load/ownership.go) selects checked source for the standard package and includes process startup calls only in builds that need `os`. The [linker](../../../link/internal/ld/ownershipinit.go) binds each reachable table after dead-code elimination. The [entry checks](../../../link/internal/ld/ownership.go) verify the order of initialization, execution and shutdown. A command that only reads arguments never scans the environment. A worker can read a process table alongside [published globals](../../../link/internal/ld/ownershipglobal.go). Only the bound slice headers qualify. Each other global still needs its own read certificate, including when another package writes it.

Linux supplies both pointer vectors and immutable bytes above the initial stack pointer. The [runtime](../../../../runtime/ownership_args_linux_amd64.go) borrows those bytes in place. Each nonempty table owns one mapping for the Go string headers. The argument slice preserves the capacity of Go's copy via append, including rounding for pointer-bearing elements. Workers finish or are cancelled before shutdown unmaps the tables in reverse order.

Environment lookup scans entries in order and matches a nonempty key before the first equals sign. The first occurrence wins. A present empty value has a true status. Secure startup gives `GOTRACEBACK=none` priority, matching the ordinary runtime's [secure environment policy](../../../../runtime/security_unix.go). Reads take linear time in the environment size. The checked package has no setter, enumerator or hash index.

[Argument tests](processargs_linux_amd64_test.go) compare byte sequences, capacity, worker reads and errors at mapping and release. [Environment tests](processenv_linux_amd64_test.go) supply synthetic vectors and simulate the secure startup indication. They trace all four combinations of reachable tables.

## Process and resource queries

The [kernel operation table](../../../internal/objabi/ownershipfd.go)
specifies a result convention and the direction of each buffer borrow.
The compiler checks the public declaration before lowering the call.
The linker checks the exact path to a [Linux/amd64 entry](../../../../runtime/ownership_system_linux_amd64.s),
including the argument registers and system call number.

A parameterless process, thread or user ID query returns the raw integer
on the current thread. It borrows no storage, does not decode an errno
and cannot establish scheduler progress. The other queries use the
[checked wrappers](../../../../runtime/ownership_system_linux_amd64.go).
As in the upstream syscall bindings, Getpriority can release the
processor. The remaining queries use immediate calls.

For Uname, Sysinfo, Getrusage and Getrlimit, the [record check](system.go)
matches the generated target fields, including arrays, nested time
values and padding. The caller lends a writable record for the duration
of the call. The private resource limit setter reads its argument.
Both prlimit64 entries fix the process argument to zero and clear the
unused pointer register. Initialization follows [syscall/rlimit.go](../../../../syscall/rlimit.go)
for open files. A soft limit below the hard limit minus one is raised to
that value if the kernel permits. Launching child processes and restoring
their previous limits remain unsupported.

[Tests](system_linux_amd64_test.go) compare a child process's observations
with its parent's, check limits at startup and exercise failed calls and
concurrent readers. The [linker tests](../../../link/internal/ld/ownershipfile_test.go)
compare scheduling conventions with the upstream syscall generator
output and reject altered entry code.

## File descriptor I/O

On Linux/amd64 the checked [syscall package](../../../../syscall/ownership_linux_amd64.go) supports Open, Openat, Fstat, Close, Read, Write, Pread, Pwrite, Dup, Dup2 and Dup3. The [compiler](fileio.go) verifies the raw declarations and records their effects before checking Go wrappers. Open delegates to Openat. A descriptor is an ordinary integer. Programs coordinate its use and closure explicitly, including when several workers share it. The [filelines command](testdata/filelines/main.go) uses `defer syscall.Close(fd)` and one reusable buffer per file.

Listen, Shutdown, GetsockoptInt and SetsockoptInt use the blocking protocol. The [socket wrappers](../../../../runtime/ownership_socket_linux_amd64.go) pass integers and private fixed-size storage on the calling goroutine's stack. Linux writes a pair of 32-bit descriptors. The caller only receives the converted pair on success. The [frame audit](fixedslice.go) accepts a copied, pointer-free aggregate alongside a verified static error. A constant Errno returned from the checked syscall package and the same error from the kernel have identical target messages and numeric tags.

`syscall.Bind` and `syscall.Connect` specialize the sealed `Sockaddr` interface at a concrete IPv4 or IPv6 pointer. The private method performs the operation while the receiver is borrowed. It checks the port, updates the receiver's raw address including the network byte order port and IPv6 scope, and lends that record to the kernel for one call. No raw pointer returns through the interface. The compiler verifies the target record and the linker checks the 16-byte or 28-byte kernel argument. The [descriptor table](../../../internal/objabi/ownershipfd.go) gives each parameter a Go layout and an access mode. Ownership and escape analysis consult the same parameter order. The linker checks the actual instruction sequence, including all six syscall argument registers for splice.

[File transfers](../../../../runtime/ownership_transfer_linux_amd64.go) use the same suspension protocol. Sendfile and Splice borrow each non-nil offset exclusively until the caller resumes. A nil offset uses the file description's position where applicable. Tee leaves the input pipe intact. The wrapper returns the kernel's count and leaves offset updates in place, including on short transfers. Retrying is up to the caller. Pipe and Pipe2 copy both file descriptors from a private pair of 32-bit kernel values only on success. [Transfer tests](transfer_linux_amd64_test.go) cover blocked workers, overlapping offset loans, wide seeks, EOF and closed pipes.

A worker can multiplex a set of descriptors with `syscall.EpollCreate`, `EpollCreate1`, `EpollCtl` and `EpollWait`. Linux copies the event mask and both data words during registration. Delivery borrows a writable slice until the wait returns. The compiler verifies the three fields and twelve-byte stride on Linux/amd64. The [runtime](../../../../runtime/ownership_epoll_linux_amd64.go) uses the target event type from Go's network poller. The linker checks that the wait passes the element count from the slice length. The [transfer test](socket_linux_amd64_test.go) sends a short result through a channel and verifies release of the original allocation. These operations do not register Go's ordinary `net.Conn` values with the scheduler.

The [linker](../../../link/internal/ld/ownershipfile.go) checks the scheduling boundary of each descriptor wrapper. For the operations Go marks `//sysnb`, the running M keeps its processor until the kernel returns. These include Pipe2, Socket, Socketpair, Getsockname, Getpeername, EpollCreate1 and EpollCtl. The [ABI test](../../../link/internal/ld/ownershipfile_test.go) compares this set with the generated Linux/amd64 syscall wrappers. The same rule applies to the return path on failure.

A zero timeout on `EpollWait` or a non-nil, zero `Timeval` on `Select` requests an immediate readiness check. The [wrapper](../../../../runtime/ownership_file_linux_amd64.go) runs the syscall on the current thread. With a scheduler, the G records this choice before the call because the kernel can overwrite the timeout. The G parks after the call, even on error. The frame still owns the borrowed storage. After detachment the scheduler or helper clears the marker exactly once. A helper must return its processor at this park. It may resume the G only on a fresh loan. There is no pending call to reissue. Positive timeouts on `Select` and a nil timeout retain the pre-call scheduling boundary.

A blocking `EpollWait` can share a [scheduler wait](../../../../runtime/ownership_readiness_linux_amd64.go). The caller first probes its epoll instance. This validates the arguments even for an empty interest list. If the probe finds no events, the G publishes the descriptor number and any absolute deadline. The scheduler links the detached G into a FIFO and waits for readable epoll descriptors with Linux `ppoll`. It polls without blocking if another G can run and otherwise sleeps at most until the earliest timer or descriptor deadline. No private descriptor is inserted into the process descriptor table.

The scheduler sends one `pollfd` per distinct descriptor to Linux in first-arrival order. Waiters keep their own deadlines, output slices and queue positions. While packing the vector the scheduler looks up each descriptor in a digital search tree. Each edge consumes one bit of a nonnegative Linux descriptor, so a lookup descends at most 31 edges even when many descriptors have the same low bits. The tree uses indices into the vector. It keeps no pointers to goroutines or kernel objects.

A scheduled [Select](../../../../runtime/ownership_socket_linux_amd64.go) uses the same queue for read, write and exceptional conditions. It saves the input words in the waiting G's private scalar storage. Channel selection and descriptor waits cannot overlap on one G. A worker with space for a channel selection reuses its scalar case words for the descriptor masks. No pointer to a suspended frame enters the queue. An empty probe restores the whole final input word. The sparse walk ignores bits beyond the supplied width. Only Linux `select` writes the final sets and count, even after an idle timeout or a race with another reader.

While building the vector the scheduler keeps the union of the input masks in the packed prefix. It clips each caller's last word before adding it. Otherwise an ignored bit could suppress a real registration from a wider caller. For each descriptor, only the first request for each class needs a tree lookup. This bounds the select contribution to three lookups per descriptor across all packed waiters, plus a scan of at most 16 words per waiter. Epoll registrations still look up their own vector indices.

The union has the lifetime of the packed prefix. A miss keeps both for later arrivals. Changing the scratch vector or removing a waiter invalidates both. After discarding the prefix, the scheduler can reuse the same bitmap storage for results. A fresh pack starts with no active words. No waiter reads the union as a readiness notification.

The [readiness dispatcher](../../../../runtime/ownership_readiness_linux_amd64.go) processes a successful poll once for all select waiters. It walks the vector until it has seen the number of nonempty results reported by Linux. This count includes epoll descriptors above the select limit. For descriptors below the limit it records read, write, exceptional and terminal events in separate masks. A bitmap marks which words belong to this poll. The scheduler clears a word before its first use in each dispatch and never reads an inactive word. The result occupies 520 bytes in the scheduler on AMD64 and contains no pointers.

Each select waiter intersects its own interests with the active words in increasing descriptor order. The last word is clipped to the caller's width. Linux counts hangups as readable and errors as both readable and writable. Any matching class across the caller's sets requests an immediate private probe, even if an earlier descriptor had a terminal event. Dispatch costs one pass over the returned prefix and at most 16 word checks per select waiter. Epoll waiters still use their own saved positions. A timeout with no events needs no projection. The [linker](../../../link/internal/ld/ownershipfile.go) checks the calls to project and match separately.

The scheduler merges the requested events for each descriptor across both APIs. A wake checks the caller's own event classes. An error, hangup or invalid descriptor can wake `ppoll` even when the caller wants only exceptional events. When a terminal event is the only reason to wake that caller, it returns to Linux `select` with the unspent timeout, avoiding repeated false wakes. Negative, unnormalized or unrepresentable durations go directly to Linux. Finite queued waits use a single monotonic deadline. A positive remainder rounds up to microseconds before a blocking call and down when returning time to the application.

After dead code elimination the [linker](../../../link/internal/ld/ownership.go) records which operations can put a worker to sleep. It checks the runtime defaults, restricts access to the scheduler and seals the result in read-only data. The decision applies to the entire executable. A program with one selectable worker can still reserve selection storage for other workers.

Launch order and storage order are independent. The scheduler puts requested launches in a FIFO and takes free slots before growing the directory. A worker keeps the same address and ID while queued, running or suspended. The dispatcher reads the compiler's entry number from that slot. Reusing an ID cannot change the captured arguments or select a different call target.

[Retirement](../../../../runtime/ownership_handoff_linux_amd64.go) detaches the stack, argument tail, waits and selection before releasing the slot. An unjoined root retains its slot until its last descendant exits. Timer heap cells are indexed separately from worker identity and can hold a different worker's deadline. Retirement leaves those cells intact. The directory keeps its peak capacity until the group drains. The [allocation test](workerlayout_linux_amd64_test.go) checks 4,096 consecutive child launches with one root and no overflow block.

The [worker directory](../../../../runtime/ownership_workers_linux_amd64.go) keeps the first 64 slots inline. Each overflow mapping starts with a dense array of worker records at stable addresses. The next array, when needed, holds one of the following per worker.

| Reachable operations | Additional bytes per worker on Linux AMD64 |
| --- | ---: |
| Channel selection, with or without descriptor waits | 1,344 |
| Descriptor masks without channel selection | 384 |
| Neither, including epoll alone | 0 |

Each epoll waiter can add one descriptor. The union of descriptor masks can add at most 1,024 descriptors. The inline vector and index each hold 2,049 entries. Masks alone always fit. Epoll alone spills at 2,050 waiters. When both are reachable the first possible spill is at 1,026 waiters.

For N waiters at least N−1 workers have launched. The overflow block holding zero-based slot N−2 starts at a power of two W and has W slots. It covers at most 2W+1 waiters including main. If this upper bound needs overflow poll storage, the tail holds 2W+1 entries for epoll and another 1,024 when masks are reachable, followed by the same number of pairs of child indices. No vector or index pointer survives dispatch. [Runtime layout checks](../../../../runtime/ownership_waitq_linux_amd64_test.go) verify addresses on both sides of each transition. The [allocation ledger](workerlayout_linux_amd64_test.go) checks actual block sizes and retirement against the linked binary.

A parked G cannot change its descriptor or interest. Linux overwrites only the result mask on successful probes. The scheduler remembers the number of packed waiters, the last G in that prefix and the number of distinct entries. It indexes just the suffix on arrival. Crossing a storage boundary requires rebuilding from the head. The scheduler invalidates the prefix before unlinking any waiter, including on error or shutdown. It checks each returned slot against that waiter's descriptor before reusing its readiness result. A new tree initializes entries as it adds them, so stale links cannot survive a rebuild. [Index oracle](../../../../runtime/ownership_readiness_linux_amd64_test.go) · [Regrouping and deadline tests](poll_linux_amd64_test.go)

An empty nonblocking probe of a large set still costs a kernel scan. While there is runnable work, the scheduler spreads that cost over one turn per eight distinct descriptors in the last probe, rounded up and capped at 16 turns. New arrivals have each just missed a private probe. They can use the remaining turns without restarting the interval. It checks the monotonic clock before skipping a probe. It retries at the first scheduling opportunity after 16 microseconds or the earliest finite deadline, whichever comes first. This bounds skipped opportunities, not the time taken by a running goroutine. The clock check uses the current earliest deadline, including new arrivals. The scheduler checks helper completions independently on every turn and always probes before sleeping. The two bounds use 16 bytes per scheduler. [Clock and turn checks](../../../../runtime/ownership_readiness_linux_amd64_test.go) and [progress under load](poll_linux_amd64_test.go) exercise both limits.

### Explicit process exit

The [os package](../../../../os/ownership_linux_amd64.go) delegates Exit
to syscall.Exit. The [declaration check](fileio.go) requires the exact
one-integer, no-result ABI. The [linker](../../../link/internal/ld/ownershipfile.go)
requires the upstream [runtime wrapper](../../../../runtime/runtime.go)
to call [runtime.exit](../../../../runtime/sys_linux_amd64.s) and checks
the whole exit_group leaf. The status reaches Linux from the calling
frame. A per-thread exit would leave the process running.

Process termination ends all remaining lifetimes together. Linux tears
down the address space. The compiler must neither run pending user
defers nor wait for other goroutines. Resources requiring orderly
cleanup must be released before Exit. This differs from a normal return,
a recoverable panic and runtime.Goexit. The checked test driver lacks
the hosted PanicOnExit0 hook, so the linker rejects a reachable
syscall.Exit in that driver. [Tests](processexit_linux_amd64_test.go)
exercise exit status and deferred calls from both main and workers,
and reject altered declarations and termination paths.

### Standard streams

The checked [os package](../../../../os/ownership_linux_amd64.go) borrows
the process descriptors through os.Stdin, os.Stdout and os.Stderr.
The [compiler](CHECKING.md#requiring-an-initialized-handle) verifies
initialized receivers. These handles support Read, Write, WriteString,
Name and Fd. File creation, replacing the bindings and closing the
handles through File.Close require further lifetime support.

[Startup](../../../../runtime/ownership_args_linux_amd64.go) records
which descriptors were inherited with O_NONBLOCK. The
[poller](../../../../internal/poll/ownership_linux_amd64.go) can wait
for readiness on those streams. If a program sets nonblocking mode on
a previously blocking descriptor, a read can instead return EAGAIN.
A lock bit covers a complete transfer, including retries and partial
writes. Read and write directions are independent. Waiters take a poll
ticket before inspecting the lock, and the last transfer wakes waiters
after releasing it. The mutex protects only the bit sets. Neither the
kernel nor the scheduler waits while holding it.

After EPIPE on standard output or standard error, File.Write restores
the default disposition, unblocks SIGPIPE and signals the writing
thread. The [linker](../../../link/internal/ld/ownershipfile.go) checks
the private wrapper path and the entire Linux/amd64 leaf. The
[stream tests](stdio_linux_amd64_test.go) compare the terminating signal,
EOF, wrapped errors and concurrent writes with ordinary Go. They also
read buffered lines and encode JSON through the standard streams.
General signal handling and management of dynamically opened files
remain open.

### Interruptible descriptor operations

[The checked FD](../../../../internal/poll/ownership_linux_amd64.go) retains
a descriptor from the start of a read, write or accept through its deferred release.
The caller sets nonblocking mode before publishing a pollable descriptor.
One reader and one writer can run concurrently. Additional callers park on
the operation lock. No caller holds the state mutex across a system call
or a wait. Close prevents new acquisitions, wakes pending operations and
waits for both directions to release the descriptor before closing it.
For a blocking file the last active caller performs the close.

[Accept](testdata/netpoll/listener.go) shares the read lock and deadline.
It retries interrupted calls and aborted connections, and waits for read
readiness on a pollable listener after `EAGAIN`. The listening socket must
stay nonblocking, including through duplicate descriptors. The flags in
`accept4` apply to the new socket. They set nonblocking and close-on-exec
atomically. The caller owns the new descriptor on success.

The compiler projects the peer address into a private result slot. Only
the kernel or an explicit nil can supply that slot. A checked assertion
materializes one local address per family. A materialized address cannot
be forwarded as a new result. Operation names in the poller are static
strings. A panic in `syscall.Accept4` must reach a verified recovery
handler. The poller releases its lock before the handler runs. The
[tests](netpoll_linux_amd64_test.go) inject a panic on a nonblocking retry
and exercise deadline changes and close with queued callers.

Managed stream sockets use [single transfers](../../../../runtime/ownership_file_linux_amd64.s)
with `MSG_DONTWAIT`. A duplicated descriptor can share file status flags.
The per-call flag keeps the kernel from waiting for readiness even if
another user changes those flags. Sends also set `MSG_NOSIGNAL`, so a
[disconnected peer](testdata/netpoll/disconnect.go) returns `EPIPE`.
The [linker](../../../link/internal/ld/ownershipfile.go) verifies the
declaring package, the wrapper's calls, the exact flags, the slice length
and the absence of socket address arguments. The worker keeps its buffer
through the completion park. On `EAGAIN` the caller enters the readiness
protocol below. Blocking descriptors, files and datagrams retain their
original syscall paths.

Both transfer directions use the [target error table](fileio.go) from
the checked syscall archive. Its private export data contains ordered
number and message pairs. The compiler rejects invalid record counts,
ordering, sizes and trailing data. Only descriptor packages construct
the full runtime offset table. Direct importers can also return constant
`syscall.Errno` values with the target message and numeric identity.

[Registration](../../../../runtime/ownership_netpoll_linux_amd64.go) uses
a scheduler generation. A waiter samples it before inspecting the descriptor.
The scheduler serializes registration with notifications. A notification
that won the race makes the ticket stale, so the waiter checks its state
again. After registration only a matching descriptor and direction can
invalidate the wait. Close also invalidates lock waits. A generation
change on an unrelated descriptor can cause an extra retry during
registration. Each notification scans the current queue.

The scheduler merges read and write interests with select masks and
epoll descriptors in its existing readiness vector. Lock waits need no
kernel entry. The queue holds no pointer into a caller's data. Readiness
and interruption both require a fresh state check. An expired deadline
takes effect even if another caller consumed a previous readiness event.
The caller retains the original absolute deadline across retries.

The [compiler](netpoll.go) checks the three private scalar declarations.
A worker wait returns through the scheduler even if its ticket was stale
or its arguments were invalid. Only that unconditional handoff can discharge
a loop progress obligation. The [linker](../../../link/internal/ld/ownershipfile.go)
verifies the wrapper and runtime calls. A serial program uses a direct
bounded or indefinite kernel wait.

The [tests](netpoll_linux_amd64_test.go) cover inherited sockets and
a server that accepts its own connections. Each [handler](testdata/netpoll/workers.go)
borrows an independent descriptor in its frame, sets a deadline and
defers close until its I/O loop returns. Returning a live descriptor
from its owner, dynamic network error types and the public listener path
remain open. Raw syscall callers must still coordinate descriptor reuse.

### Waiting for descriptor readiness and blocking calls together

The scheduler probes the [readiness vector](../../../../runtime/ownership_readiness_linux_amd64.go)
before collecting [blocking file jobs](../../../../runtime/ownership_filewait_linux_amd64.go).
A blocking call from main runs on a helper if a readiness waiter depends
on it. Both paths use the earliest application timer or descriptor deadline.

If the probe found no events, the idle scheduler can wait for either
kind of work in one `ppoll`. It snapshots the vector before offering
processors to helpers. Only the scheduler can edit the queue, rebuild
the vector or release its storage. A wake recalls the offer and joins
outstanding borrowers. The scheduler probes again before using a result.
Each waiter still checks its own descriptor. Applications must synchronize
concurrent close and descriptor reuse.

The [notification protocol](../../../../runtime/ownership_pollwake_linux_amd64.go)
uses the same signal as Go's asynchronous preemption. Before starting
helpers, the initial thread blocks `SIGURG` and checks directed delivery.
Every helper inherits the blocked mask. Only the scheduler temporarily
restores the inherited mask, atomically with entering `ppoll`. The handler
returns directly through the Linux signal restorer on the initial thread's
system stack. The [linker](../../../link/internal/ld/ownership.go) checks
both entry points, the installation site and the private syscall paths.

The scheduler publishes its thread ID and then checks the completion
word. A helper publishes the last processor return before loading the ID.
An earlier completion prevents sleep. A later notification either remains
pending until the mask changes or interrupts the wait. After disarming,
the scheduler checks the word again before a futex wait. A late or
unrelated signal can cause an extra probe. It cannot complete a call,
restart a deadline or change a returned event.

Without descriptors, the scheduler sleeps directly on the completion
word. A timed futex wait uses the absolute monotonic deadline with
`FUTEX_WAIT_BITSET_PRIVATE`. Untimed waits use `FUTEX_WAIT_PRIVATE`.
If the inherited signal policy or the host prevents directed wakeups,
the scheduler also uses that futex for mixed waits. Empty idle probes
then back off from 16 microseconds to one millisecond. Readiness, a
membership change or runnable work resets the interval. The interval
does not bound dispatch latency. A borrowed processor must still reach
its next scheduling point. [Tests for both wake orders](poll_linux_amd64_test.go)
keep one side blocked until the other reports completion.

A positive timeout becomes one monotonic deadline before the initial probe. A stale wake never resets it. A waiter reaching its deadline makes one final nonblocking probe so an event racing the timeout can still be delivered. If a helper takes over, it computes the remaining milliseconds after acquiring the call and rounds up a partial millisecond. The [timeout trace](poll_linux_amd64_test.go) checks nine overlapping deadlines on a single epoll instance.

The scheduler never drains an epoll instance. Every interested caller retries its own nonblocking probe when the instance becomes readable. This preserves exclusive access to the event slice when multiple callers race for a single notification. An unready caller keeps its queue position. A failed scheduler wait also returns the calls to the kernel individually. For example, Linux can reject a vector with more entries than the process file limit. Serial programs use the direct path. Blocking helpers can still consume one thread per call. General deadlines, cancellation and coordination with concurrent close remain open.

[Trace tests](poll_linux_amd64_test.go) check the number of kernel calls and helper threads. [Mixed I/O tests](workerfile_linux_amd64_test.go) exercise a probe while a helper holds the processor. The scheduling boundary also matters for liveness. A loop containing only immediate probes must let another goroutine make the descriptor ready.

`syscall.Select` borrows up to three distinct descriptor sets and a timeout for the duration of one kernel wait. A nil pointer omits a record. The checker verifies the Linux/amd64 field layouts and requires the descriptor count to fit the 1,024-bit sets. A ready descriptor can contribute once per set. The kernel can update all four records, including the remaining timeout. The worker keeps the exclusive loans until it returns to the scheduler.

`syscall.SetsockoptTimeval` borrows a timeout for reading. Its checked controls permit only `SOL_SOCKET` with `SO_RCVTIMEO` or `SO_SNDTIMEO`. Other option layouts could interpret stored integers as addresses. The [contract audit](prefixcontract.go) checks the original operation and control operands after lowering. Both runtime wrappers repeat the numerical limits before entering the kernel.

The [operation table](../../../internal/objabi/ownershipfd.go) connects declaration checks to the linker's private paths. For every reachable kernel entry the linker also checks the Linux/amd64 register moves, buffer length handling, syscall number and return instructions. A [cross-host test](../../../link/internal/ld/ownershipfile_test.go) assembles the target code and checks the rejection of altered entries. These checks constrain the assembly boundary. They do not verify the Linux implementation or the entire control flow of Go wrappers.

The [socket relay](socket_linux_amd64_test.go) moves a borrowed read buffer to a receiver only after the read completes. The [TCP tests](workerfile_linux_amd64_test.go) configure send timeouts, wait for incoming data, echo streams and half-close before recording joined results. The worker connection tests create, bind and connect sockets on IPv4 and IPv6 loopback. The streaming tests inherit accepted connections from a host listener. The listener tests instead create both endpoints in the checked process, accept while the dialing worker sleeps, and compare ephemeral ports across packages. A blocking wait occupies a helper thread. High-level dialing, integrated network polling, Go deadlines and cancellation remain open.

### Receiving datagrams

The [UDP collector](testdata/udpcollect/main.go) registers a Linux
datagram socket and its input pipe with epoll. The controller waits
for a receipt for each submitted packet before closing the pipe.
The worker validates complete messages and reports truncated messages
without slicing beyond the receive buffer. Closing the pipe wakes an
idle worker. Main waits for its final count before closing the socket.
This exercise uses the standard syscall API directly. It does not
provide the deadline or close semantics of `net.PacketConn`.

The [compiler](fileio.go) accepts the scalar fcntl commands used by
`syscall.SetNonblock` and `syscall.CloseOnExec` on Linux/amd64.
A different command could interpret an integer as an address. Every
call must prove its command belongs to the interval from `F_SETFD`
through `F_SETFL`, which also contains `F_GETFL`. Nonblocking mode
belongs to the open file description. A duplicate descriptor can
change it, so reads and receives still use the blocking call protocol.

`syscall.Recvfrom` lends a writable slice and a separate 112-byte
address buffer to the kernel. The linker verifies the slice length,
address size, syscall number and scheduling boundaries. The original
family distinguishes a connected receive without a source address
from a family the syscall package cannot decode. Neither case changes
the byte count. No slice-length bound is exported for this operation.
[Tests](datagram_linux_amd64_test.go) cover peeking, empty messages,
truncation, unsupported control operands and exactly-once release.

### Returning socket addresses

The [socket operations](../../../../runtime/ownership_socket_linux_amd64.go) give Linux a private zeroed 112-byte address and a length word for each call. The [linker](../../../link/internal/ld/ownershipfile.go) verifies the write limit in each assembly leaf. The kernel has finished using both when the goroutine resumes. The family distinguishes a nil result from each of the five families recognized by Linux Go. As in ordinary Go, a failed conversion after a successful accept closes the new descriptor and returns zero with EAFNOSUPPORT. A syscall failure returns the original error and descriptor result. The upstream oversized-address panic means Accept and Accept4 require a checked recovery path.

The [compiler](socketresult.go) carries the address as a pointer-free value alongside the checked error. Callers can discard the address, compare it with nil, or forward it before materialization. A guarded assertion such as `if ip, ok := sa.(*syscall.SockaddrInet4); ok { port = ip.Port }` borrows a [typed local](socketguard.go) only in the successful arm. The same rule covers SockaddrInet6. Repeated assertions see updates to the same object. Independent results have independent storage. The compiler rejects uses outside the proof, including forwarding after materialization, capturing an address, comparing two interface values and projecting other families.

`syscall.Fstat` borrows a `syscall.Stat_t` exclusively for a single kernel write. The compiler checks the Linux/amd64 record size, integer fields, three timestamps and reserved tail. The [linker](../../../link/internal/ld/ownershipfile.go) checks the same wait, system call, resume and result sequence as for the other descriptor operations. The [descriptor tests](descriptor_linux_amd64_test.go) reject overlapping arguments, a substituted operation and altered layouts, including an equal-size array of booleans.

[os.ReadFile](../../../../os/ownership_linux_amd64.go) reads a file through the checked descriptor operations. It retries interrupted opens and reads, defers one close after a successful open and keeps any bytes read before a read failure. The initial buffer uses a positive file size as a hint, capped at 8 MiB plus 512 bytes for the final read. A failed status call or unknown size uses 8 KiB plus that same allowance. The read loop always checks for EOF and grows as necessary, including for pipes. Each read borrows the unused suffix of the result. The [cursor proof](savedlength_test.go) keeps the offset in bounds when the slice grows. Short reads reuse the remaining space while at least 512 bytes are available. A failed open returns a nil slice. An empty file returns a non-nil empty slice. The result owns its bytes. The compiler rejects capacity observations because the buffer can grow differently from ordinary Go.

The returned `*os.PathError` is subject to the [error observation checks](CHECKING.md#local-error-messages). Checked `os.PathError` and `fs.PathError` share a definition in `internal/oserror`. Callers can forward the error, test for success and match a known cause. For example, when opening a missing file, `errors.Is(err, fs.ErrNotExist)` succeeds while `err == fs.ErrNotExist` is false. The [file tests](readfile_linux_amd64_test.go) compare contents, descriptor reuse and error paths and check allocation lifetimes.

Read and Pread borrow the buffer exclusively. Write and Pwrite borrow the bytes for reading. Each accepts a zero length and issues one system call, preserving short counts and interruptions. The positional operations take an int64 offset and leave the file position unchanged. A successful read at EOF returns zero and a nil error. Only a successful buffer operation proves a count within the original buffer. The [runtime](../../../../runtime/ownership_file_linux_amd64.go) checks the result and returns immutable error text and a numeric tag from the target's system error table.

Openat checks the entire name for embedded NUL bytes. A conversion failure returns descriptor zero and EINVAL. Otherwise the caller lends the kernel a private NUL-terminated copy of up to the first 4096 bytes. Linux can reject flags before inspecting the name and reports ENAMETOOLONG if it finds no terminator in that prefix. The caller releases the copy after reacquiring the P, whether the call succeeds or fails. Close makes one attempt even on interruption because another goroutine can already have reused the descriptor. The [descriptor tests](descriptor_linux_amd64_test.go) check the path allocation lifetime, relative opens, concurrent reads, offset handling, compiler effects, linker transitions and deferred cleanup.

A raw syscall write to a closed pipe reports EPIPE, including on stdout.
The runtime ignores SIGPIPE before Write, Sendfile, Splice or Tee can
signal. The first writer installs this policy before releasing other
writers. This prevents a late installer from overwriting the default
action during a broken standard stream write.

Before a potentially blocking operation both main and workers park at the call boundary in a scheduled program. The scheduler finishes any parallel batch before deciding which M will execute the system call. The buffer stays in the caller’s ownership through the entire call. Without the P, a helper runs only the syscall and its setup. The G parks again before it can process results or expose the buffer to another goroutine. A program without a scheduler still executes directly.

Main can make the call directly if every other goroutine has exited or blocked on a channel. For overlap with a compute batch, main can borrow the first [compute slot](../../../../runtime/ownership_parallel_linux_amd64.go). The scheduler reserves that slot until it consumes the completion. A blocked read or write does not reduce the computation budget. While the call is active, computation uses the following slots. The scheduler keeps the same slot numbers through the batch join even if the call completes in the meantime. It keeps the original call pending if an optional helper cannot start. A timer, polling worker or outstanding worker descriptor requires independent progress and makes the helper mandatory.

The [scheduler](../../../../runtime/ownership_handoff_linux_amd64.go) also runs a worker’s system call directly when it is the only possible source of progress. It checks for unprocessed batch entries, new launches, runnable goroutines, pending main I/O, active worker calls and timers. An empty P ring excludes queued overflow because each dequeue refills a free position before returning. A direct call still parks at the end of the syscall before the scheduler publishes the continuation.

A worker can block indefinitely while another worker is about to produce its input. When other work is possible, the [descriptor pool](../../../../runtime/ownership_filewait_linux_amd64.go) needs one M per simultaneous worker call. The scheduler reserves the first compute slot for main or computation. A worker waiting for main to write must never occupy that slot. Worker calls prefer a running, idle M in one of the other three static slots, then a cached descriptor M. If neither is available the scheduler uses a vacant static slot, or requests a mapped helper.

[Mapped helpers](../../../../runtime/ownership_parallel_linux_amd64.go) can switch between computation and blocking calls. Both paths first take an idle descriptor M. A worker needing a descriptor M can also take the first mapped compute slot if its last result has been consumed. Checking only the front of the mapped list keeps a burst of submissions linear. An empty job word is insufficient. A pending compute result still belongs to the batch, and a completed system call still owns its slot until the scheduler detaches its completion link. Only the scheduler changes list membership and accounting. The linker requires one call to the common acquisition function from each dispatch path.

The [mixed workload](workerfile_linux_amd64_test.go) alternates eight computations with eight blocking reads. At eight processors the first compute phase creates seven helper threads. The reserved slot leaves six available for reads, so the first read phase creates two more. Subsequent rounds reuse those nine helpers.

A static slot on loan counts as active until the scheduler consumes its completion link. It stays in the compute inventory and never enters the descriptor free list. As workers retire, the pool keeps enough capacity for the remaining workers or up to three mapped descriptor Ms in addition to any static loans, whichever is larger. Each running M costs a thread and a system stack. At shutdown the scheduler joins idle helpers and releases their stacks. Failure to start a required helper is fatal before entering the syscall.

Before assigning a helper to main, the scheduler collects completed
worker calls. While main has a pending call this poll cannot sleep.
Main may need to write the data that another worker is waiting for.
If a worker begins another call while main waits, the scheduler
reserves a helper for main even when the new call finishes immediately.
This keeps a stream of short calls from postponing main indefinitely.

### Submitting descriptor calls

A worker that parks for a system call has already lent its frame to
the runtime. The scheduler reserves a helper for that G. A new thread
starts immediately. When more work is already runnable, the scheduler
can reserve several existing helpers before waking them. Each slot is
busy from reservation through collection. A reserved slot cannot run
a compute job or be trimmed, and its G cannot be dispatched elsewhere.

The first reservation records the number of runnable entries in the
P's ring. Only a worker returning from descriptor I/O can take one of
these turns. Neither a new arrival nor an immediate probe replenishes
the count. The scheduler submits all reserved calls before dispatching
main, starting a compute batch or sleeping. A pending batch or retry
that could bypass this check requires immediate submission.

If the ring drains, the scheduler can offer processors before signaling
the helpers. A short syscall can then return directly to its caller
even while other helpers are still waking up. Each unsubmitted slot
is private. The scheduler removes it from the list before publishing
the job and never reads it again until acknowledgment. A concurrent
completion closes admission. An expired deadline prevents an offer
without losing a submission. The [linker tests](runqueue_linux_amd64_test.go)
remove and duplicate the publication to check that the linker requires
exactly one call site.

### Borrowing the idle P

When runnable work, pending dispatches and earlier completions have drained, the scheduler can [offer its processor budget to descriptor helpers](../../../../runtime/ownership_filewait_linux_amd64.go). A worker finishing a blocking call can then resume on the same M. A call waiting to start on main prevents an offer. Main itself never borrows a processor.

The budget includes the primary M and uses the same GOMAXPROCS or CPU affinity limit as compute batches. When at most one worker can borrow, it has exclusive access to the P and the usual loop budget. Otherwise the scheduler publishes the compute batch restrictions before opening admission. Each borrower runs only its own G. Workers can use concurrent buffered operations, but must park before accessing shared scheduler queues, changing timers, starting children or spending the P's loop budget. Even a single worker in this group follows these rules until the whole group returns.

An aligned eight-byte atomic holds the completion list head in its high half. The low half serves as the futex word on little-endian Linux/amd64. Bit zero opens admission and the remaining bits count borrowers. Every transition compares both halves together.

| Event | Condition and effect |
| --- | --- |
| Offer | Only the scheduler opens an empty word. It waits until the earliest timer deadline if one exists. |
| Borrow | Require open admission, an empty list and spare capacity. If capacity alone is exhausted, retry for at most the runtime mutex spin budget, rechecking the entire word after every pause. Increment the count before accessing scheduler state. |
| Reenter the kernel | Return one processor before entering the syscall. Require open admission, an empty list, no new work, an unchanged first deadline and no pending stack trim. |
| Resume an immediate call | Apply the same checks as for kernel reentry and return the processor. Clear the marker and attempt a new borrow. If admission closed, publish the completed call to the scheduler. |
| Recall | When a timed wait ends, close admission. A nonempty list already bars both borrowing and reentry. Leave all outstanding processors with their borrowers. |
| Publish | Acknowledge the helper job, link the completion and return any borrowed processor in one list update. Wake the scheduler when the low word becomes zero. |
| Collect | Only the scheduler detaches the list, and only with a zero low word. |

Once the scheduler has signaled the reserved helpers it waits for outstanding loans without inspecting mutable worker or queue state. A pending completion prevents a stream of short syscalls from delaying collection. The last borrower must publish its park, including after a deadline. An interrupted wait retains its original absolute deadline. The linker restricts access to the completion word and checks the private admission, reentry and recall calls.

The scheduler verifies every acknowledgment before reusing the corresponding helper. Ordinary completions enter the runnable queue. Workers that already dispatched use their detached G links to return their parks in publication order. The scheduler processes those parks before taking new work. A queue operation that stopped at the batch boundary resumes on the primary M. A new blocking call cannot occupy the last scheduler thread while a peer's park still awaits processing. The kernel must clear the thread ID before the runtime releases a helper's mappings.

The [runtime tests](../../../../runtime/ownership_schedule_linux_amd64_test.go) enumerate completion orders, check mixed lists and race admission, return, publication and recall. [Worker tests](workerfile_linux_amd64_test.go) trace alternating probes and writes on the reader M, require timer progress while a pipe is full and release twelve readers together across four processor budgets. Each reader transfers its own buffer back to main.

Returning from main cannot wait for input or resume user code. The scheduler cancels other parked exchanges normally. A G still in a descriptor call remains a live process root with its stack and buffer until Linux terminates the process. Active helpers also retain their G records. The runtime does not interrupt a syscall or synthesize a result to run cleanup.

The [linker](../../../link/internal/ld/ownershipfile.go) checks the ordered transitions into and out of each descriptor operation. The [worker tests](workerfile_linux_amd64_test.go) withhold input across a timer and a write in another package, check shutdown with blocked readers and trace helper reuse, mapping release and thread creation failure. TestWorkerTCP passes eight connected loopback sockets from the host to a child, delays traffic until a timer fires and checks concurrent replies, half-close and EOF. The child uses checked descriptor operations. Each worker updates byte and completion counts through an alias into a private record in a separate package. The descriptor selects the bucket. After receiving all results the child reads both buckets under a read lock, checks each completion count and compares the combined byte count with the sum received from the workers. TestWorkerTCPSequence repeats this protocol with a call to another package in each worker. The worker prepends its result to a [shared list](CHECKING.md#publishing-sequences-from-workers) after the helper returns. The parent verifies all eight descriptors and each byte count after a complete wait. TestWorkerTCPReborrow selects a row in the parent and a column in each child. The child holds a [field path](CHECKING.md#extending-a-shared-path-in-a-worker) across a call to the stream package. Main checks the descriptor and byte count of each connection after the join. Socket creation through the net package remains outside the checked runtime.

### Progress across descriptor calls

A loop in main or a worker can process an input of unknown size when every path back to its header reaches the scheduler. The [progress check](progress.go) follows the final control-flow graph through branches, continues and the loop post. All checked descriptor operations qualify even on error. Since checked archive version 179, Open and Openat pass through the scheduler even when an embedded NUL prevents the system call. A wrapper that can return before the operation still needs a poll. A channel operation may finish immediately, so it cannot establish this guarantee. The linker still checks every reachable callee and the runtime path from each descriptor operation to the scheduler.

Checked error-returning functions and methods can export independent facts about scheduler progress, access to spare capacity and the relationship between a count and an input buffer. A reader can modify visible elements without observing spare capacity. None of these facts implies termination, a full read or a full write. A method can certify progress only when every reachable return passes a scheduling point. A return before the call, even on an error path, prevents the proof. Checked archive version 163 carries this guarantee across package boundaries.

In [io.ReadAll](../../../../io/ownership.go), each pass through the outer loop performs at least one read. The [cursor proof](readcount.go) checks each returned count against the remaining slice before the caller advances. If the reader requires a nonempty buffer for its count bound, the initial allocation must supply an element and every backedge must preserve a strict upper bound on the cursor. A zero count with a nil error can leave the cursor unchanged. The [worker test](readall_linux_amd64_test.go) withholds input until another goroutine runs.

For a certified call returning `n, err`, every normal return satisfies `n <= len(p)` using the original header. Success also guarantees `n >= 0`. The [compiler](countwindow.go) verifies all return paths of a forwarding function and tracks the count and its matching error through the lowered tuple. It permits `p[:n]` and `p[n:]` after every incoming path has established success or a nonnegative count. A write to the header invalidates the relationship. Advancing a borrowed parameter changes only its local copy. The [advance check](advance.go) repeats the proof after lowering and discards any previous minimum length. A variable advance cannot establish progress through a loop.

The [csvstat command](testdata/csvstat/main.go) passes exactly the bytes read to a [streaming parser](testdata/csvstat/csv/csv.go) in a second package. It reports rows and columns, including any header row. Run `go build -ownership -o /tmp/csvstat .` in `testdata/csvstat` and pipe comma-separated input to the result. The parser retains counters and quoting state across reads. The [tests](countwindow_linux_amd64_test.go) compare it with the ordinary Go CSV reader, including multiline fields, split quotes, CRLF and malformed records.

The [numstat command](testdata/numstat/main.go) totals insertions, deletions and binary files in line-oriented Git statistics. From this directory, run `go build -ownership -o /tmp/numstat ./testdata/numstat` and pipe `git diff --numstat` into `/tmp/numstat`. It processes the borrowed prefix of each block read by `io.ReadFull`, including a final partial block. It reuses a line buffer, takes one string snapshot per record and borrows both numeric fields through successive splits. Memory use depends on the longest record. The [tests](countwindow_linux_amd64_test.go) cover read boundaries, a final unterminated line, invalid counts and overflow. NUL-delimited output is unsupported.

The [logstat command](testdata/logstat/main.go) classifies the first whitespace-delimited word of each line on standard input. It prints counts for `ERROR`, `WARN` and all other nonempty records. Build it with `go build -ownership -o /tmp/logstat ./testdata/logstat`. Main transfers input blocks to a worker. The worker assembles one line at a time, uses `bufio.ScanWords` and returns the owned totals. Memory for the line grows with the longest record. The [tests](progress_linux_amd64_test.go) compare against `strings.Fields` and track releases on EOF and read failure.

The [streamwc command](testdata/streamwc/main.go) reads standard input in blocks and sends ownership to a counting goroutine. It counts lines, words and bytes using the six ASCII whitespace bytes as separators. From this directory, run `go build -ownership -o /tmp/streamwc ./testdata/streamwc` with the fork toolchain. Compare its output with `LC_ALL=C POSIXLY_CORRECT=1 wc -lwc` on the same input.

The [bytefreq command](testdata/bytefreq/main.go) counts every byte value in a binary stream. A reader goroutine sends 8 KiB blocks to four workers. They take ownership of the blocks and return separate histograms. On a read error the reader closes the cancellation channel, leaves the loop and closes the input. Main collects all four histograms before reporting the error. The [allocation test](bytefreq_linux_amd64_test.go) checks both exits and bounds the number of live objects by the queue capacity, worker count and reader slot. Coverage includes empty input, NUL bytes and a short final block.

[Integration tests](fileio_linux_amd64_test.go) delay input until a worker has printed a readiness message, account for 65 live messages on cancellation and check release of the original copy buffer at EOF and at read and write failures. The tests also remove, replace and duplicate individual runtime calls to check the linker diagnostics.

## Lifetimes and code generation

The checker runs on typed IR before inlining. It follows declarations backwards from pointer returns, sends and replaceable slots to identify `new` expressions that need heap storage. A forward walk tracks definitely live owners. At an `if` or scalar `switch`, the checker intersects the live sets from branches that can continue. A heap move into an inner scope transfers cleanup to the new binding and clears the original pointer. The outer cleanup tests that pointer only at sites that may need a conditional release. Stack moves and moves into new declarations at the same depth need no runtime flag. Moving into an existing slot clears the source unless the assignment replenishes it. Local allocations can use Go's existing stack placement. A returned allocation uses an explicit allocation call. The caller releases any remaining owners in reverse slot order at an exit from the owning IR block, including loop backedges, break, continue and early return. A return expression is evaluated before surrounding owners are released. Moving the returned owner removes it from that exit's cleanup list. This stage uses lexical lifetimes and can retain an object beyond its last read.

For a self-append, Go evaluates the operands and reuses capacity or its compiler-provided stack buffer as usual. When the slice needs more memory, the runtime uses Go's capacity growth rule and pointer-free size classes. Large private mappings can grow with Linux `mremap`. When resizing is unavailable, the runtime copies the live elements and releases the previous allocation. A two-word stack record holds the allocation address and size for the next growth or scope exit. A zero record covers nil slices and compiler-provided storage. The checker rejects unproven aliases, spread appends, growth of borrowed parameters and growth during a range or pending defer that borrows the backing array. Iteration over `len(s)` holds only the count and permits growth.

A supported `defer` saves its argument values at the point of registration. Each conditional site has a local registration flag. A normal exit replays these sites in reverse source order. For a supported range loop, the caller saves scalar arguments and checked addresses of outer stack slots in fixed-size stack arrays and marks the iterations in which each site ran. Frames containing pointers are zeroed before any registration. The replay code can use a static type dictionary directly. One generated function per loop drains its registrations in reverse iteration and site order. This preserves the order even when a later iteration returns above an earlier registration. The linker checks the resulting stack bound. An explicit return assigns its result before running the calls, so a deferred write to a named result is visible to the caller. When a saved argument refers to an owner, that owner must stay live until the deferred call. An `if` joins pending borrows from paths that reach the next statement. The checker permits transferring a returned owner to the caller after its pending calls finish.

A [saved release record](CHECKING.md#keeping-a-view-across-append) also prevents the runtime from growing a live reader's allocation in place. Growth with an empty current record obtains separate storage. The [backend](../ssagen/ssa.go) keeps the ordinary capacity limit even when a previous view prevents reuse of its stack buffer. The trade-off is a longer lifetime for saved generations. The [local view](testdata/bench/viewgrowth/main.go) and [deferred read](testdata/bench/defergrowth/main.go) workloads exercise this trade-off.

Ordinary Go can choose different small capacities when it inlines a function that grows or borrows a slice. A capacity query, a view with an explicit upper bound or a call that receives the slice can expose that difference. A checked truncation within the current length cannot expose it. For a growing owner that can use the small buffer, the checked compiler accepts these observations in the main entry or a `//go:noinline` function, with any slice borrowers also declared `//go:noinline`. Compiling the owner with `-l` also establishes a stable frame. The mode uses the default stack-buffer tuning. For unoptimized cross-package builds, use `-gcflags='all=-N -l'`. [Capacity checking](slicecap.go) · [Capacity and allocation tests](worker_slice_linux_amd64_test.go)

Borrow checking uses byte ranges relative to each storage root. A slice grants access up to its capacity, including elements beyond its current length. A zero-capacity slice grants no access. Unknown offsets and zero-sized fields are handled conservatively. Writes through parameters propagate back through the direct call graph. Overlapping arguments can share a root when every overlapping access is read-only. A checked package records which formals of each eligible function can only read borrowed storage during the call. An importing compiler uses that information when checking both the call and its own exported functions. Converting between named pointer or slice types with identical elements preserves the borrowed storage range.

A local pointer can borrow a non-temporary scalar, array or struct on the same function’s stack. A [borrowed aggregate](localaggregate_test.go) must be pointer-free and occupy 1 to 128 bytes. A pointer to a struct can access scalar fields directly. An exclusive call through the pointer excludes overlapping arguments rooted in the original variable. For example, after `p := &x`, both `*p++` and `read(p)` access `x`. Two such pointers to the same variable can be passed to a read-only function. Passing them to a function that can write through either pointer is rejected. Direct accesses to `x` observe writes through `p`. The checker preserves the original Go expressions and verifies after escape analysis that the pointer has a single definition and the original variable stays on the stack.

This form supports block and if-initializer declarations. The pointer can be dereferenced or passed as an immediate argument to a direct function whose result does not alias an argument. The pointer and its root must be uncaptured after any checked task loads have been lifted. Copying, returning, sending or deferring this pointer is rejected. Rebinding is checked separately as described below. An evaluated scalar such as `*p` can still be saved by a defer. Parameters, named results and functions compiled over generic shapes are outside this binding rule. See [nested fields and arrays](CHECKING.md#borrowing-nested-fields-and-array-elements) for local projections. Calling a scalar value method through an implicit pointer dereference is also rejected.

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

A [lexical scope](statement.go) can introduce a selection in a branch, switch arm or loop body. Each local source must be declared in that scope or an enclosing one. A backedge through the declaration starts another lifetime. An inner allocation cannot supply an outer selection. The checker verifies containment again against cleanup depth. Sources can include incoming pointers, independent owners, stack slots, fields and array elements, directly indexed slice storage and objects held in private pointer slices. The checker follows borrowers of the same stack region together. Each selected slot must stay on the stack through escape analysis. A copied slice header can obscure a conflicting write, so the checker requires a direct header. Growing a slice of values invalidates element addresses. Growing a slice of pointers preserves the objects, but replacing or releasing an object invalidates its borrows. The [element audit](pointersliceaudit.go) tracks this distinction independently. Captures, transfers, multiple assignment and deferred uses of the selected pointer are excluded.

### Releasing the source of a field borrow

A [returned field](CHECKING.md#returning-a-borrow-of-a-field) creates no new allocation or release. [Native traces](fieldresult_linux_amd64_test.go) follow a 16 KiB array through a normal return, loop exits, a recovered panic and cancellation of a suspended worker. For a simple replacement after the last use, the old array retires before the next statement. With a deferred read, the old array survives until after that call. This uses the existing check for an unconditional replacement at function scope. A conditional replacement with that outstanding deferred borrow is rejected.

### Returning a parameter

A private concrete function can return a borrowed pointer when every return names the same parameter and the single result is unnamed and has exactly that parameter's type. The caller preserves the identity of the original storage. For a live owner `p`, `q := identity(p)` moves the existing cleanup obligation to `q`. A call used as a temporary borrow, such as `use(identity(&cell.field))`, retains the original field range. Discarding the result or assigning it back to the same live owner preserves the owner and still executes the call. A returned local `new` is placed on the heap when its path to the result passes through one of these functions.

A directly imported non-generic function with an unnamed pointer result may return a named parameter of exactly that type when every return names that parameter and it is never reassigned. [Mutating the pointee](importrelay_test.go) is permitted if the call has exclusive access. For example, `func Keep(p *Cell) *Cell { return p }` preserves the caller's stack borrow when used as `read(leaf.Keep(&x))`. Passing a heap owner in `next := leaf.Keep(owner)` moves its cleanup obligation to `next`. A separate factory with the same signature can allocate a new owner. The caller distinguishes these contracts using the checked function's export data. Forwarding another call, returning different parameters on different paths, and returning a subfield borrow remain outside the exported rule.

A [pointer-free array or record](aggregateresult_test.go) of 1 to 128 bytes can cross a checked call boundary in either direction. Returning a value copies it before deferred writes and storage release. Direct callers can compare comparable results, pass them onward or receive them alongside a Boolean or a checked error. A pointer-containing record still needs ownership tracking for each component.

Named functions can return multiple scalars and small pointer-free values, including named types and eligible generic instantiations. Direct calls can be assigned to variables or blanks, or forwarded by `return pair(x)`. The compiler checks arguments even if every destination is blank. It retains simultaneous assignment, including swaps and repeated destinations. Return operands are assigned simultaneously before deferred calls and releases. Named results remain visible to deferred calls. [Examples and tests](results_test.go)

A direct call returning several scalars can be an expression statement. The compiler checks its arguments even though no values are stored. A deferred call still requires a zero-result helper. Ordinary archives cannot supply checked calls.

Checked archives record the formal count, result origin and read-only parameter bitmap. The result tag identifies scalar results, a fresh pointer, a fixed slice allocation, a returned slice view or a pointer returned from one of the formal parameters. A fixed slice certificate carries the original capacity and element width. Its caller embeds the exact allocation size in the release. The linker checks package fingerprints across import edges, including re-exports. A static view certificate carries the low, high and maximum bounds, including omitted indices. A dynamic one identifies a borrowed input and records whether the result always preserves its length and whether the call can write through the input. The first input stays out of the read-only bitmap because a view may retain it after the function returns. Rebuild checked archives and their callers together when the version changes. Ordinary Go tools retain access to the standard export header.

The checker rejects storing the returned address of a borrowed stack slot in an owner, moving a pinned owner, borrowing a temporary allocation this way, and sibling computations that reuse the root of a returned pointer while another argument still borrows it. A scalar copied from that pointer carries no borrow into the outer call. The export linker rejects a private function with this return contract if another package could see it through exported generic code.

Methods and generic instantiations do not publish this summary. A malformed record for the current version is a compilation error. Missing or unknown records supply no proof to an importing caller. The low-level compiler debug setting `-d=syncframes` must be consistently enabled or disabled across checked packages because the export linker copies referenced data verbatim. Different frame counts are supported when markers are enabled.

Inlining is disabled in this mode because the inliner can reload the original body from unified IR, before cleanup insertion. Normal escape analysis, SSA optimization, bounds-check elimination, machine code generation and the linker's nosplit stack checks still run. An ownership link starts reachability at a dedicated process entry. It rejects reachable executable code outside checked packages and a small list of runtime functions. This catches hidden allocator and panic calls introduced by lowering. The linker bounds each supported call chain. Small programs use the Linux initial stack. Larger programs use the guarded main stack described below. The compiler rejects disabled bounds checks.

The ownership allocator uses 1,024 slots of 64 bytes and 64 slots of 8 KiB for objects from 65 bytes through 8 KiB. It zeroes at least the requested prefix on acquisition and releases it as soon as its owner leaves scope. The fixed backing storage totals 576 KiB plus occupancy metadata. [Sized slices](CHECKING.md#reusing-adjacent-pool-pages) can claim up to sixteen contiguous pages. Append growth can reserve eight pages. Larger objects and allocations that overflow the page pool receive private anonymous mappings that are unmapped on release. [Small objects that overflow the static cells](../../../../runtime/ownership_cell_linux_amd64.go) share mappings of 16 Linux pages. Each page has 63 cells and one header. The occupancy bitmap protects live objects and reserves one bit for publishing or claiming the page. The first header counts pages that still have claims. Returning the last claim unmaps the entire group. A single long-lived object can keep up to 64 KiB mapped. An idle group with no claims cannot stay cached. The small pool uses 16 occupancy words of 64 bits each. The page pool uses one. Most small live sets need only the first word. Acquiring a slot claims its bit before zeroing the payload. The [direct and stack entry points](../../../../runtime/ownership_linux_amd64.s) select plain stores before the first allocation. Only those two entry points guarantee one thread for the entire program. The [worker entry](pool_linux_amd64_test.go) keeps the atomic compare-and-swap path active throughout execution, even before the first launch. Releasing the bit is the last operation on the slot. A receiver can release an allocation on a different worker. The compiler must still prove a unique owner, including after an address is reused. An overflow mapping is released using its original base and byte count.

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

### Remaining runtime work

The review covers this link boundary and the documented single-threaded subset. A general production release still requires defined ownership for concurrent and exceptional control flow, conformance tests for those paths, and GC-free execution of representative standard-library and application workloads.

The checked scheduler grows its worker table on demand. A general scheduler must give goroutine stacks, channel buffers and queued values defined owners across blocking calls, wakeups, select cancellation and channel close. The ordinary channel implementation can retain a pointer into a blocked sender's stack. A call-scoped borrow is insufficient to justify that lifetime. Panic unwinding, deferred closures, retaining borrows from a loop, and unbounded defer registration still require support. These are open requirements for a general mode. [Channel implementation](../../../../runtime/chan.go) · [Stack management](../../../../runtime/stack.go) · [Panic and defer](../../../../runtime/panic.go)

#### Bootstrap for native scheduling

On Linux/amd64 the ownership entry sets up Go’s bootstrap goroutine (`g0`) and initial OS thread (`m0`) before calling checked `main`. The runtime stores their mutual references, puts `g0` in R14 and thread-local storage, and records the initial stack window and guards. Checked call chains that fit the ordinary nosplit budget run on the process stack. Larger statically bounded chains use the owned main stack described below. Executables with a worker use a separate entry that allocates guarded user stacks. [Ownership entry](../../../../runtime/ownership_linux_amd64.s) · [Upstream bootstrap](../../../../runtime/asm_amd64.s)

For a scheduled program the [entry stub](../../../../runtime/ownership_handoff_linux_amd64.s) calls the dispatcher and shutdown in sequence on g0. Dispatch joins the compute helpers, detaches waiters and returns a deadlock indication. Its stack frame is gone before shutdown drains channel buffers, frees worker storage when no file call still needs it, and releases the main stack. Shutdown reports a deadlock only after cleanup. The [linker](../../../link/internal/ld/ownership.go) checks the order of entry calls, including argument setup and release when present. It requires separate worker storage release sites for batch reset and process shutdown. Rebuild checked archives with ownership v209 for this entry contract.

When GOAMD64 is v2, v3 or v4, the first instruction at each checked entry calls a [CPU probe](../../../../runtime/ownership_cpu_linux_amd64.s) derived from the same release's runtime startup. It checks processor features and OS support for extended register state before package initialization. An unsupported target emits the ordinary startup diagnostic and exits with status 1. The linker checks the entry call. The v1 entry needs no probe. [Tests](cpu_linux_amd64_test.go) cover all three entry points, missing probes, unsupported CPUs and drift from upstream assembly. To regenerate the probe, run `go run mkownershipcpu.go` in `src/runtime`.

After setting up TLS, all four AMD64 levels run [feature detection](../../../../internal/cpu/ownership_linux_amd64.go) on g0. The [generator](../../../../runtime/mkownershipcpu.go) takes the detector and option groups from the release's `internal/cpu/cpu_x86.go`. It emits static option storage and a direct call target for computing derived flags. Run `go run mkownershipcpu.go -check` in `src/runtime` to check both generated files.

[Startup](../../../../runtime/ownership_cpu_linux_amd64.go) borrows the kernel environment to process `GODEBUG=cpu.*` before publishing the results. It needs no heap or argument table. Disabled features stay disabled during checked execution. The compiler checks writes and address taking before folding and audits reads in the lowered program. The [linker](../../../link/internal/ld/ownershipcpu.go) checks the private startup calls, ABI0 instruction sequences and stack offsets. Checked code can only load published data directly. This boundary depends on the trusted compiler's read-only access checks.

Startup now requires Linux syscall filters to allow `arch_prctl(ARCH_SET_FS)`, as in ordinary Go on this target. Only the runtime entry can reference the TLS setup routine and the two bootstrap globals from executable code or mapped data. A native test single-steps the unmodified executable to `main`, reads the registers and memory, and checks the links and stack bounds using Go’s DWARF type descriptions. [Linux TLS setup](../../../../runtime/sys_linux_amd64.s) · [Link checks](../../../link/internal/ld/ownership.go) · [Bootstrap test](bootstrap_linux_amd64_test.go)

On one Linux/amd64 CPU, 101 alternating batches of 25 empty checked processes had median times of 120.06 microseconds per process before the change and 120.53 after it. The corresponding p95 batch averages were 220.58 and 260.38 microseconds. These measurements include process creation and exit. Run the native benchmark to compare empty ordinary and checked executables.

```sh
bin/go test -run '^$' -bench '^BenchmarkBootstrap$' -count=15 cmd/compile/internal/ownership
```

#### Guarded main and worker stacks

A [forwarding worker](child.go) can consist of one direct `go` statement passing exactly its own unchanged parameters to the next worker. In optimized builds the launch in main skips such workers until a body has another statement or a `//go:noinline` directive. The original chain still counts against the launch limit. Arguments evaluate once in main. Disabling inlining or optimization retains every launch. [Cancellation traces](child_linux_amd64_test.go) cover both paths.

For interleaved parent and child exits, the [runtime](../../../../runtime/ownership_stackrun_linux_amd64.go) tracks two disjoint release ranges. A second range starts only after a single isolated retirement. A longer run ends at a gap so the next full reservation can be released together. Each worker drops its objects and detaches before its stack enters either range. Together the ranges hold at most 64 retired stack slots. Reservation failure and shutdown flush both ranges. Main normally flushes them on resumption. The [trace tests](workergrowth_linux_amd64_test.go) check each slot and both halves of its mapping.

A newly dispatched worker can take a retired fixed stack after its previous owner has detached. The [scheduler](../../../../runtime/ownership_stackrun_linux_amd64.go) first counts the still unopened slots in the current reservation. Only excess launches can reuse a retired slot. Reuse removes one slot from the release range and clears the portion that the linker's stack bound allows the worker to touch. The guard remains inaccessible. [Trace tests](workergrowth_linux_amd64_test.go) track individual slots when parent and child exits alternate. The [range tests](../../../../runtime/ownership_stack_linux_amd64_test.go) also check that taking the last slot promotes the other range.

When at least 64 workers with minimum-size fixed stacks are waiting for their first dispatch, the scheduler can [reserve 64 fixed stacks](../../../../runtime/ownership_stackrun_linux_amd64.go) in one inaccessible mapping. After the first such reservation, a final group of 2 to 63 queued workers can share a smaller reservation sized to that group. A lone worker uses an individual mapping. Each worker still receives an independent guard. Only the usable half of its slot is opened. If a reservation is refused, the scheduler can still obtain individual stacks. Recursive stacks, larger stacks and the cleared cache for repeated joined loops keep their separate paths.

A worker that enters a loop containing child launches sets a private flag. The scheduler reads that flag when it regains the worker and can then reuse individually mapped fixed stacks across handoffs to main. A producer can have only one child outstanding at a time and still launch thousands of children. The same two ranges hold at most 2 MiB including guards, even when the queue never fills a reservation. All fixed workers in one executable share a linker-proved stack size. Both retirement and dispatch use twice this size as the distance between slots. A larger fixed stack reduces the number of slots that fit. Slots exceeding the byte budget are unmapped on retirement. Growing stacks stay outside these ranges. The scheduler resets the flag on slot reuse and resumes flushing on dispatch to main when the group drains. Shutdown also releases any unopened tail.

[TestWorkerStreamStacks](workergrowth_linux_amd64_test.go) sends 4,096 acknowledgments through main and requires exactly three guarded stacks over the entire run at each of 16, 20 and 68 KiB per stack. Main and the producer keep their stacks while subsequent children reuse the detached third stack. [Syscall tests](workergrowth_linux_amd64_test.go) reconstruct the individual slots from observed protection and release intervals, including repeated reservation failures, cancellation and deadlock. At the 64-worker boundary the tests require one reservation for the workers and one for main. With two such groups, 128 workers need three reservations including main.

The [linker](../../../link/internal/ld/ownership.go) measures the machine-code call graph after selecting a checked entry point. A small program without workers can still run on the initial stack without mapping a new stack. For larger programs it measures main, including all package initializers, and the worker trampoline separately. Every worker uses the maximum over the worker entry points. Runtime helpers retain the ordinary nosplit bound. If Go’s 16-bit stack height counter saturates, the ownership check revisits the affected calls with a wider counter. Unverified cycles, missing stack metadata and unverified stack-pointer changes fail the link.

The [large-frame test](recursion_linux_amd64_test.go) reads both budgets from the linked executable, checks the reserved and released ranges and forces allocation failures down to the last legal retry. The [stack checks](mainstack_test.go) compare a chain filling the entire budget with one exceeding it by an amd64 return address. A larger limit also allows larger explicitly declared locals. Reserving a large frame for one worker may raise the initial size for every worker in that program.

The terminal return slot counts toward each reservation. Initial sizes round up to a 4 KiB page with a 16 KiB floor and an 8 MiB ceiling. The linker writes the initial size and recursion budget for each kind of stack to a read-only table. Explicit frame locals can use the larger budget. Implicit allocations, variadic packs and individual private channels still have separate limits. All stack addresses remain stable until the goroutine exits.

For [direct and mutual recursion](recursion.go), the compiler chooses an immutable integer parameter or the length of an immutable string or slice header. It follows each incoming call argument back to its source parameter. All paths to the same function must agree on that parameter, which can occupy a different position in each function. Each call must preserve or decrease the measure. An unchanged argument or a borrowed suffix starting at a dynamic offset can therefore cross a call boundary if every path back makes progress.

A call that decreases this measure may reset other arguments. The [component analysis](recursiongraph.go) removes these calls and looks for cycles among the remaining calls. Each remaining cycle needs another measure. For example, the [run decoder](testdata/tcpbench/codec/run.go) passes a shorter slice when it loads a run and decrements a counter while consuming the run. A chain of calls cannot shorten the slice indefinitely. Once the slice length stops changing, the counter bounds all remaining calls. The analysis works on individual call sites so a reset from the same function still needs a fresh proof of any signed entry condition. A shared generic body cannot assume anything about callers in other packages.

The [graph tests](descent_internal_test.go) compare every partition with transitive closure on all directed graphs of three functions and fuzz graphs of eight functions. A [release trace](recursion_linux_amd64_test.go) checks a panic after two counter resets. The caller observes recovery only after each of four owning frames has released its page in reverse order.

The [control-flow graph](flow.go) propagates the lowest possible value of each immutable measure. It tracks separately whether a signed input may be negative. A comparison can exclude the current minimum. For example, after returning for zero and then for one, an unsigned counter can safely decrease by two. Excluding zero and two still leaves one possible. At a join or loop backedge, the weakest incoming bound wins. The [graph oracle](descent_internal_test.go) follows each concrete signed byte through generated branches and cycles and checks the inferred bound at every visited node. The [guard tests](guardedrecursion_test.go) include partial exclusions, copies, short-circuit expressions and comparisons reached after a call.

A signed zero test can establish positivity only under a nonnegative entry condition. The compiler follows unchanged arguments backwards through the component, stopping at a proven lower bound or a strictly decreasing step with a nonnegative result. Every remaining entry must be a direct checked call into a private helper of the main package. The proof covers nonnegative constants, lengths, capacities, a mask with its sign bit clear, and conversion from a strictly narrower unsigned type. The entry and descent checks follow immutable local copies of the argument, its source and a constant step. They stop at a reassignment, an address-taken variable or a conversion. The entry proof checks the conversion itself before accepting it. An unknown argument or an indirect reference prevents that proof. The [reduction pass](reduction.go) checks the same condition before replacing a signed countdown with a loop. The compiler verifies every recursive edge against the bound. Subtraction by a positive constant must stay nonnegative. Division by a constant greater than one and a right shift by a positive constant also prove progress. For a sequence of these operations the compiler works backwards from a nonnegative result. For example, `(n-1)/2` needs `n >= 1`, but `n/2-1` needs `n >= 2`. It checks each intermediate bound against the guard before computing the next one. [Tests](descent_linux_amd64_test.go) include branching recursion, signed minima and unsigned maxima. For example, this function needs to unwind the subtraction in order.

```go
func visit(n int) int {
	if n <= 0 {
		return 7
	}
	return n - visit(n-1)
}
```

For slices and strings a guard such as `if len(p) == 0 { return 0 }` establishes a positive length on the recursive path. A suffix of `p[1:]` stays strictly shorter than `p`. A split at `len(p)/2` shortens both halves when the recursive path requires at least two elements. A high endpoint based on spare capacity gives no such guarantee. The borrow and bounds checks apply independently of the termination proof.

The [JSON validator](testdata/jsoncheck/main.go) reads a document with `io.ReadAll` and passes borrowed suffixes between the value and container parsers. Entering a container consumes the opening delimiter. Its first child can start at offset zero in the remaining input. For a cursor access such as `q[i]`, the [reaching proof](reaching.go) tracks both `i >= 0` and `i < len(q)` on incoming paths. A changed header or index invalidates the corresponding evidence. The [capacity check](slicecap.go) follows projected headers and checks recursive forwarding as a group before publishing a result. An observation of spare capacity in a callee invalidates callers that rely on it. The [test](descent_linux_amd64_test.go) uses ordinary Go's `encoding/json.Valid` as an external reference and checks allocation lifetimes for valid and malformed inputs. The command buffers one document and uses the same 10,000-container nesting limit as the reference.

After checking the original call graph, borrows and exits, the compiler can [reuse one frame](tail.go) for direct self calls. Every recursive return must pass its result through unchanged or combine it with a total integer expression using the same associative, commutative operation. The loop carries the accumulated value and combines it with the actual leaf result. Addition and multiplication preserve Go's fixed-width overflow behavior. Bitwise AND starts with every bit set. OR and XOR start at zero.

Each jump assigns all parameters at once, including the hidden dictionary of an instantiated function. In the [run decoder](testdata/tcpbench/codec/run.go), the next run count still reads the first element of the old slice while the next slice skips it. The borrowed data stays in the caller throughout. The transformation excludes frame addresses, aliased writes, other calls, pending drops and explicit scheduler operations. A generated backedge corresponds to one already proved recursive call. The [linked budget test](tail_linux_amd64_test.go) checks that both worker and main use fixed stacks. The [placement test](descent_linux_amd64_test.go) forces the slow path for remaining recursive calls, including a subtraction that must run on return.

The compiler normally inserts a check at function entry. A [branching recursive function](recursion.go) with at least two self calls can return constants or scalar arguments directly from its base case. In that case the check follows the base case, saving one check per leaf. A call, a conversion involving computation or any cleanup before the return keeps the check at entry. The linker verifies that it is the first call and that the recursive calls have the same stack depth. It measures the stack needed by one invocation, including its callees, the check itself and the return address, without following another checked entry. It follows those edges separately to determine the largest next frame, including functions reachable only through a recursive call. At entry the current invocation already fits. Before it can recurse, the check ensures that one more invocation will fit. Main and worker stacks use separate maxima. In a mutually recursive group every entry needs the same integer type and every call within the group must decrease it. If one member fails the proof, none receives a growth check. Recursion through a recovery helper remains unsupported.

The [amd64 stack check](../amd64/ownership.go) compares the current stack pointer with the lowest address that still leaves room for that next invocation. Checked user goroutines never execute system-stack functions. Their second guard word stores this limit. A fixed stack keeps the limit at the maximum address so an unexpected recursive call cannot skip the runtime check. The [runtime](../../../../runtime/ownership_linux_amd64.go) updates the limit after opening more pages. The [linker](../../../link/internal/ld/ownership.go) verifies that the branch skips exactly one direct call, including any alignment padding before the call. [Tests](descent_linux_amd64_test.go) count slow calls on both shallow and repeated deep traversals.

### Bounding recursive stack reservations

The [descent proof](recursion.go) also bounds the number of simultaneously live activations of a function. A decreasing byte has at most 256 values. A measure that loses at least one bit at every strict step allows at most the word width plus one runs, including zero. Calls that preserve the measure can visit each acyclic component only once per run. Inside a cycle of such calls the next measure gives a separate bound. Multiply the bounds because a strict outer step can reset the inner measure. Unknown or excessive products require the full reservation.

The [backend](../amd64/ownership.go) emits an `R_OWNERSHIPDEPTH` record only with an actual guard. This excludes calls already converted to loops. The [linker](../../../link/internal/ld/ownership.go) checks the record against the guard and measures the machine call graph independently for main and workers. For each root it adds the initial chain to the largest recursive step times the sum of the reachable functions' frame bounds. This covers the deepest guard's lookahead even if that call returns without recursing. The usable reservation rounds up to a power of two between 1 MiB and 1 GiB. A missing bound keeps the 1 GiB maximum for that root. The record can only change the initial address reservation. It never removes a runtime check or authorizes a call.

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

### Returning unused stack pages

The scheduler may [shrink a recursive stack](../../../../runtime/ownership_shrink_linux_amd64.go) after the goroutine parks and the thread that ran it has detached. The live frames stay at their original addresses. The scheduler reserves enough space below the saved stack pointer for the larger of the initial call budget and a recursive step. If the frames and reserve occupy less than one quarter of the stack, it keeps twice their size, rounded up to whole pages. Fixed stacks keep their full budget.

A goroutine can finish a deep recursion and then keep yielding without blocking. The scheduler checks for unused pages after joining the dispatch batch and before publishing the detached continuation. After an attempted trim it skips the next 1,024 runnable dispatches with a stack larger than four minimum stacks. This lets a short burst of deep calls reuse its pages and limits retries after an unsuccessful protection change. A blocking wait bypasses the delay. The delay belongs to one goroutine and is cleared before worker reuse. See the [repeated descent measurements](MEASUREMENTS.md#repeated-recursion-on-a-runnable-worker).

The scheduler protects the unused pages before asking Linux to discard their contents. If protection fails, the old stack remains available. If discard fails, the guard still moves. The next descent must reopen the protected pages either way after successful protection. [Tests](shrink_linux_amd64_test.go) inject both failures and check that a pointer into a caller's array survives repeated descent. A [runtime test](../../../../runtime/ownership_stack_linux_amd64_test.go) checks page residency directly. The virtual reservation stays in place until the goroutine exits.

A descriptor call may resume soon enough to use the same pages for another recursive descent. For a detached stack no larger than twice the minimum recursive reservation, the scheduler uses Linux MADV_FREE after protection. Linux may retain the pages until memory pressure or reuse. The pages remain inaccessible until an explicit growth operation and regrowth makes no assumption about their contents. Measuring from the fixed stack top bounds the entire lazy range to 2 MiB per live recursive stack, even across repeated trims. The runtime unmaps the whole reservation on exit. Other waits, larger stacks and a rejected MADV_FREE use MADV_DONTNEED. [Descriptor tests](shrink_linux_amd64_test.go) verify protection before advice, inject a failed request and exercise both sides of the size limit. See [the memory and throughput trade-off](MEASUREMENTS.md#recursive-tcp-decoding).

### Sleep and cancellation

[Checked durations](../../../../time/ownership_linux_amd64.go) support the integer and floating-point unit conversions, `Abs`, `Truncate` and `Round`. The [arithmetic tests](sleep_linux_amd64_test.go) use the ordinary library as an oracle, including the minimum signed input, halfway values, overflow and nonpositive rounding units.

The standard library also exposes a signed monotonic reading through
a runtime-linked declaration. The [compiler](../noder/ownership.go)
checks the original declaration and gives the checked entry its own
link name. The [linker](../../../link/internal/ld/ownershipfile.go)
requires one direct call to the same nonnegative clock as
`time.readMonotonic`. The [contract tests](address_test.go) change
the signature, supply a body, redirect the link and add a second linked
function. Each change must fail the build.

[Clock reads](clock_linux_amd64_test.go) use the Linux realtime and monotonic clocks in that order. The [compiler](sleep.go) checks the private signatures against the runtime declarations. The [linker](../../../link/internal/ld/ownershipfile.go) checks the call paths and the complete clock syscall bodies, including the stack buffers and error branches. Neither read parks the worker or retains a reference. A failed read terminates execution before exposing an invalid timestamp.

Checked `time.Time` uses the wall and monotonic encoding from [time.go](../../../../time/time.go). The location tag distinguishes UTC and local time. Named locations, zone rules and calendar formatting remain open. When both operands have monotonic readings, comparison and subtraction use their private monotonic values. Otherwise they use wall time. `Since` and `Until` read only the scheduler clock for a monotonic operand. `UTC` and `Local` strip the reading. `Add` also strips it when a packed second or a monotonic nanosecond would overflow.

A positive [time.Sleep](sleep.go) computes one absolute deadline from CLOCK_MONOTONIC. The sum of two positive signed 64-bit counts fits in an unsigned 64-bit word. Retrying clock_nanosleep after an interruption uses the same deadline. A nonpositive duration returns without reading the clock. A program without scheduled workers waits directly in the calling thread.

When a [context tree](contextlocal.go) stays in one frame, its state
lives in that frame. A manual tree needs one bit per scope. In a timed
tree each scope also stores an absolute tick. A child inherits the earlier
pending tick and its own copy of the parent's cancellation bit. Explicit
cancellation reads the clock once for all live descendants. It sets the
bit and clears the tick only in pending scopes. An earlier timeout keeps
its original cause. Children created later inherit the outcome.

A discarded receive waits on that tick through the same operation as a
timer. A select takes a copy so committing a receive leaves the original
signal ready. No worker, timer registration or channel allocation is
needed at construction. Only an actual wait can suspend. When the frame
exits there is no outstanding timer or escaping observer to cancel.

Shared [context cancellation](COMPATIBILITY.md#cancellation-and-timeouts) and
callback timers use the same scheduler operation to claim a signal.
The operation joins any active parallel batch before checking the
channel. With exclusive access it records the first cause and closes
the channel before another observer can run. Later attempts leave the
cause unchanged. Reading the cause uses the same synchronization.
A timeout at or below zero claims the signal before returning to the
caller. A positive timeout gives the worker an absolute deadline,
so time spent waiting for its first scheduling turn counts toward it.
The scheduler owns each shared signal until all workers have retired.

For a shared [derived context](context.go), the compiler assigns a channel
slot to the parent before the child, even when no worker directly
captures the parent. The [handle audit](context_internal_test.go) and
[scheduler](../../../../runtime/ownership_timer_linux_amd64.go)
both require increasing indices. Each child can be linked only once.
A closed parent passes on its cause immediately.

A timed context snapshots its argument once. For a relative timeout,
the [time package](../../../../time/ownership_linux_amd64.go) first adds
the duration to the current time. The compiler compares timestamps with
`Time.Before` before converting the effective deadline to a scheduler
tick. A monotonic time already contains that tick. For a wall time
one paired clock reading both measures the delay and anchors it to
the monotonic clock. Only a strictly earlier parent suppresses the child timer. Equal
instants may have different locations or monotonic readings. The child
keeps its own representation in that case.

A worker reading `Deadline` receives a copy of the selected time. A
worker responsible for expiry receives a scheduler tick or a disabled
timer for an inherited deadline. A disabled timer requires a linked
child and never enters the timer heap. A nonpositive delay on a live
context with its own deadline closes the signal during registration.

When a worker borrows a shared context, it can derive private children
without publishing pointers into its frame. A discarded receive on a
child's Done channel has one case number and two possible wakeups.
The [selector](../../../../runtime/ownership_select_linux_amd64.go)
can register the same bit for the ancestor channel and a local timer.
The winner withdraws both registrations. A closed parent contributes
no payload. A select therefore never counts a child twice, even when
both events are ready.

Each shared channel slot reserves sixteen bytes for the cancellation
tick and two one-based indices. The scheduler stamps the whole tree
with one tick. A worker resuming after both events compares the close
tick with its private deadline to recover the first cause. A child
created after cancellation inherits the parent's cause immediately.

The indices describe the cancellation tree. A parent points to its first child, and each
child points to the next sibling. On cancellation the scheduler detaches
child lists and uses the sibling links as an iterative work list. It
leaves the original root's sibling link intact. Already closed children
retain their causes and have no pending descendants. The walk takes
constant stack space and one visit per affected edge. Channel storage
is reclaimed with the rest of the scheduler table on shutdown.

For [time.AfterFunc](callbacktimer.go) the caller evaluates the duration
once and passes an absolute deadline and a private signal to a checked
worker. Stop and callback entry compete to close that signal under the
scheduler's exclusive control. Only the winner can change the pending
state. If Stop wins before registration, the worker sees the closed
signal on entry. If it wins during the wait, the selected receive
withdraws the timer. Expiry alone makes the worker runnable. It must
still claim the signal before running the callback. After that claim,
Stop returns false without waiting for the callback to finish.

[Tests](callbacktimer_linux_amd64_test.go) exercise cancellation,
callback entry, deferred Stop and shutdown. They also change the
runtime call sequence and require the linker to reject missing or
duplicated transitions. The timer controller stays in the entry frame.
Reset would need a new generation and a proof for overlapping callbacks.

A [single receive](channel.go) that discards the timestamp of a fresh `time.After` follows the same suspension and cancellation paths as Sleep. For a stored `time.After` channel or a `time.NewTimer` result, the [compiler](timer.go) tracks a private deadline in the owning frame. It evaluates the duration once when the timer starts. The source binding must have a single definition and no escaping aliases. After lowering, any residual use of the binding invalidates the proof.

A synchronous timer stays pending even after its deadline passes until a receive commits, Stop succeeds or Reset replaces it. Stop and Reset report the previous pending bit. Reset evaluates its argument before reading that bit, including any nested updates. A losing select arm leaves the timer alone. A committed receive or Stop disables it. The disabled value is the one unsigned word above the sum of two maximum signed 64-bit values. A disabled receiver can still be cancelled during shutdown without occupying a timer heap entry. No registration outlives a wait and no other frame can observe the timer. This makes frame exit sufficient for a deferred Stop.

A [select](select.go) starts each fresh timer during operand evaluation and reuses the deadline of a stored timer. [Staged sends](sendoperand.go) and durations keep their relative source order. Once channel probes have returned the worker to the scheduler thread, one clock read determines which deadlines contribute bits to the ready mask. A default case needs no registration. A blocking select with shared communications registers its earliest deadline, keeping a bit for every case tied at that instant. This bounds the number of heap entries to one per parked goroutine.

With scheduled workers, main and a worker can each suspend at a direct call. A [binary heap](../../../../runtime/ownership_timer_linux_amd64.go) orders sleepers by deadline. The scheduler thread owns it. A parallel worker yields before modifying it, just as it does before entering a channel wait queue. Between batches the scheduler publishes every sleeper due at the time of the clock check. It blocks for the next deadline only when there is no runnable work.

Each suspended call stores its deadline in the scalar mailbox word. The heap itself contains only integer IDs. Main provides the root cell. The worker directory provides one more cell for every possible sleeper. A cell may name a different worker from the one that supplies its storage, so retirement cannot release individual cells. When the final worker retires, only main can remain asleep and its cell stays valid. Insertion and removal take logarithmic time and require no allocation per call.

The mailbox records its heap position in the channel index while parked on a timer. A [channel claim](../../../../runtime/ownership_select_linux_amd64.go) unlinks the entire selection and removes its timer before installing the winning payload. Removal moves the tail up or down to restore heap order and updates the reverse index of every displaced node. Expiry instead removes the timer and withdraws every communication before publishing the winner. The suspended frame retains all losing owners and releases any descriptors it offered. [Allocation tests](sleep_linux_amd64_test.go) check transfer, expiry and shutdown separately. A slice header that [remains live](packetroute.go) on a losing path keeps its descriptor so that only the winning send moves the array.

On shutdown the scheduler discards the heap before resuming cancelled workers into the same cleanup paths used by channel waits. A resumed wait must preserve its cancellation state until the scheduler verifies termination. The [shutdown test](sleep_linux_amd64_test.go) verifies that 65 workers holding distinct owners release them exactly once without waiting for the maximum duration.

A [private helper](cancellation.go) in package main can suspend on behalf of a worker or main. It keeps scalar and small pointer-free record and array results, including named results, and returns a final private cancellation flag. Normal returns and locally recovered panics let deferred calls read or change named results before the caller resumes. Shutdown drops each frame's live owners, bypasses user defers and returns zero values with the flag set. A helper that also needs to forward a panic or a goroutine exit requires another way to distinguish those outcomes and is rejected.

The caller collects the [results](cancelresult.go) in distinct private temporaries. Panic and cancellation use the same [guard verification](unwindvalue.go). The flag must control an immediate exit before the caller can read any result. Only the successful path can assign a destination, forward results or send a value on an unaliased local channel. The [store planner](CHECKING.md#checking-indexed-writes) can separate an indexed destination from a scalar call. Calls that cannot be reduced to direct statements with a verified evaluation order are rejected.

A helper returning [fresh slices](sliceresult.go) can also suspend.
The compiler establishes the transfer contract before deciding which
helpers can poll. A synchronous call must initialize new locals. The
[slice guard](unwindslice.go) keeps the simultaneous assignment and
checks the stop bit before adopting any storage. An ordinary return
transfers each backing allocation once. On interruption the callee
releases those allocations and returns inert nil headers. A nil slice
on success has the stop bit clear. Error results remain separate from
the scheduler signal. The [frame audit](fixedaudit.go) and the
[cancellation audit](cancellation.go) verify the same guarded call.

The [TCP echo test](testdata/netpoll/collected.go) collects each frame
through `io.ReadAll(io.LimitReader(f, 1024))`. A separate
[worker test](readall_linux_amd64_test.go) supplies a reader that can
return zero bytes without blocking. The compiler must insert a poll
even when other paths reach a syscall. It must still reject an
unbounded path through a caller whose ABI cannot propagate shutdown.
[Shutdown tests](cancelslice_linux_amd64_test.go) track simultaneous
owners across caller and callee during sleep and active polling.

For example, in `a[0], a[0] = 7, pause()`, shutdown during `pause` leaves the original element untouched. Both writes follow the cancellation check. If the helper returns normally, the second write leaves its result in the element. [Shutdown tests](sleep_linux_amd64_test.go) inspect the element at release for single, compound and parallel assignments.

The compiler checks the lowered calls, cleanup arms and results. A [second check](workerexitaudit_test.go) requires the correct number, order, types and frame of the result slots and rejects shared storage. The [linker](../../../link/internal/ld/ownership.go) restricts calls to marked helpers and the scheduler sleep and yield operations to checked entries and their helper chains. The [timer checks](../../../link/internal/ld/ownershipfile.go) exclude blocking sleep wrappers and combinations with blocking file operations that could prevent servicing deadlines. A [recursive test](sleep_linux_amd64_test.go) verifies that 1,024 frames release their owners in reverse order when main exits.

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

A single receive can supply the right operand of `+=`, `-=`, `*=`, `&=`, `|=`, `^=` or `&^=` on a local integer, including a parameter or named result. For example, `sum += <-ch` receives once and updates `sum` after the receive completes. It uses the same channel checks as a standalone receive. A closed and drained private channel supplies zero. When main exits with the worker parked, the worker releases its owners without executing the pending update. Projected destinations, nested receive expressions and operators that can panic require a separate receive statement. [Differential tests](compoundreceive_test.go) · [Worker lifetime tests](worker_cleanup_linux_amd64_test.go)

#### Guarding a final group of launches

A final conditional in main can guard the rest of a launch sequence.
For example, the [collector](testdata/udpcollect/main.go) starts its
receiver only after the type assertion on the bound address succeeds.
The syntax pass counts sites before folding. After projecting results
the [typed planner](launcher.go) keeps the initializer and condition
in evaluation order and returns from the arm without launches. This
exposes one ordered sequence to the usual channel, capture, progress
and cleanup checks. A nested guard can end the sequence at any of
several points. A join with further work or launches in competing
arms still needs a more general plan.

#### Launching from helpers

The [launch planner](launcher.go) follows synchronous calls from main. A private helper can be called more than once, and different helpers can call the same launcher. Each invocation gets separate local variables, argument snapshots, launch records and cancellation edges. Each channel argument must name a distinct stable handle in the caller.

```go
func send(c chan int, n int) { c <- n }

func start(c chan int, n int) { go send(c, n) }

func run(n int) int {
    c := make(chan int)
    start(c, n)
    return <-c
}

func main() {
    a := run(3)
    b := run(a + 1)
    println(a, b)
}
```

A selected [dependency](launchtemplate.go) can export a typed body for a launcher or a forwarding function. Its [archive](launcher_test.go) contains no callable symbol for the launcher. The executable checks each invocation before specializing calls that can suspend. A call to a transitive dependency must still name the original function and have a checked summary. A standalone library build lacks the entry graph needed for this analysis.

The compiler counts references before folding and checks the typed graph separately. It walks the graph from callees to callers to identify launchers, then in reverse to count the invocations of each body. It rejects cycles, hidden references and expansions larger than eight times the source IR of the candidate graph. It checks every expanded launch against the same channel, stack and cancellation rules as a direct launch in main.

A call can discard its result, assign a scalar, forward a return or supply the first operand of a comparison or short-circuit condition. Evaluation saves the result before the caller continues. A local owner cannot cross that continuation. Launch calls in loops, conditional arms and right operands that might be skipped are outside this rule.

A guard after launch can return a scalar, as can both arms of a final conditional. The compiler verifies every return before rewriting the helper. It places each suffix in the opposite arm of its guard and preserves explicit blocks. Each path assigns one result and resumes at the original call site. A [fuzz test](launcher_internal_test.go) checks that the first true guard wins even after the caller appends its continuation. A return inside a loop, an unstructured jump, a deferred call or a closure in the helper still prevents this transformation.

#### Conditional child launches

```go
func launch(i int, out chan<- int) {
    if i&1 == 0 {
        go extra(i, out)
    }
    go regular(i, out)
}
```

The compiler reserves capacity in the launch count for both sides of a conditional. Only executed launches acquire worker slots. The [plan](child.go) records the interval of launch sites in each block, `if` arm and expression-switch case. A fallthrough can reach a later interval. The [second check](workeraudit.go) matches guards against the original lists and counts runtime calls through hidden operands as well. The runtime requires source ordinals to increase, allowing gaps for skipped branches.

The [conditional workload](testdata/bench/branchworkers/main.go) creates 192 parents and 288 children. Each child acquires a different payload. The [cancellation test](ledger_linux_amd64_test.go) checks for one release per payload when children are waiting for a start signal, blocked on a send or using a buffered channel. [Exit tests](workerexit_test.go) check that a child calling Goexit does not stop its parent.

A [local worker](child.go) can launch several children directly or inside checked branches. The child receives the same channel handles in order. Scalar parameters can change position, type and number independently of these handles. With identical signatures and unchanged arguments, the child can read the original capture. For example, two launches of the same function may both reach a common consumer through a shared channel. Each invocation receives a separate stack, mailbox and ownership obligations. The only shared argument storage is the original immutable record, which outlives the parent stack.

A parent normally yields to publish a new child. After checking the launch arguments and cancellation path, the [compiler](childsnapshot.go) marks a launch that ends the parent's lowered body. This includes the end of a final branch or switch case. A fallthrough, loop backedge or pending cleanup prevents this optimization. For a marked launch, the parent's return transfers control to the [scheduler](../../../../runtime/ownership_handoff_linux_amd64.go) directly. The worker directory stays live until every requested child has run or been cancelled, including children waiting for publication when their parent exits.

With optimization enabled, a parent that only launches two or more leaf workers can use the original capture to start them directly. Each child still gets its own physical slot. The [adapter check](workeraudit.go) verifies the order and target of every sibling before code generation. The [runtime](../../../../runtime/ownership_handoff_linux_amd64.go) checks the launch ordinal and capture. A noinline parent, extra statement, deferred call or further descendant retains the parent frame.

A conditional forwarding group can have up to 63 launch sites with at least one unconditional launch. Each optional site has one total Boolean guard over immutable integer or Boolean captures. The [compiler](workergroup.go) evaluates the guards against the saved arguments and sets one bit per selected child. The [audit](workeraudit.go) checks every operand and ordinal. The runtime assigns slots only for set bits in source order. Other checked parent bodies retain a frame. [Boundary tests](workergrowth_linux_amd64_test.go) cover groups on both sides of the limit.

#### Private child arguments

```go
func split(lo, hi int, out chan<- int) {
    mid := lo + 1
    go send(lo, mid, out)
    lo = mid
    go send(lo, hi, out)
}
```

When arguments change, each child gets a private [snapshot](childsnapshot.go). It inherits the same channel handles. The parent evaluates the arguments at the launch. Calls to the same target use the same layout, even if they arrive through different paths. The compiler propagates the requirement to descendants so that forwarding never reverts to an older argument. [Dispatch tests](childsnapshot_test.go) check signed integers, Boolean values, negative zero and NaN.

A child can take an immutable record or array parameter of up to 128 bytes, including a [republished snapshot](CHECKING.md#atomic-publication). The [layout](childvalue.go) uses one word per scalar leaf in declaration order. The parent reads only the fields, skipping padding. No pointer into a caller's frame crosses the launch. Expanding a call expression could repeat side effects, so only a stable parameter can supply a composite operand. The compiler checks the original byte interval of every leaf and separately verifies the field keys, slot numbers and total width in the reconstructed argument. [Mutation tests](childsnapshot_internal_test.go) include swapped fields of equal type and a read from a different record.

The [worker descriptor](../../../../runtime/ownership_workers_linux_amd64.go) stores the first two words inline. The compiler packs additional words into a fresh slice literal and checks the count, order and conversions against the original arguments. The runtime copies those words into private storage before a parent can park. Each adapter read checks the target arity and index. The scheduler releases the copy when the worker retires. Shutdown releases any remaining copies, including those belonging to children that never started. A slot must be empty before reuse. [Lifetime tests](child_linux_amd64_test.go) measure live storage while a child is blocked and at shutdown.

The [split workload](testdata/bench/splitwork/main.go) starts 128 parents. [Cancellation tests](ledger_linux_amd64_test.go) check each of the 256 payloads with receivers, senders and buffered values pending.

Before shortening a chain the compiler checks every descendant path, including repeated paths to the same target. The [runtime](../../../../runtime/ownership_workers_linux_amd64.go) publishes each new worker from the scheduler thread. A target tag selects a [verified dispatch arm](workeraudit.go) within the original capture range. An ordinal checks source order even for repeated launches. [Tests](child_test.go) cover siblings, repeated targets, shared descendants and overflow. Recursive launch graphs remain excluded. A private WaitGroup join has its own contract.

#### Bounded child launches

A worker can launch children in nested integer, array and slice ranges with a proven iteration limit. The [compiler](childrange.go) assigns each loop a stride equal to the maximum number of launch positions in one iteration. Each site adds its enclosing indices times their strides to its initial position. The index must be fresh and unchanged. The compiler supplies a private index when the program omits it. Integer types, masks and clamps can bound a runtime count.

A short range, `continue`, `break` or return can leave positions unused. Skipped launches consume no worker slots. Each actual launch takes its own argument snapshot when needed. The compiler checks the full descendant count against the worker ID limit, then checks the emitted arithmetic against the loop structure and the dispatch table against the count. [Cancellation tests](ledger_linux_amd64_test.go) trace each child's payload through blocked receives, queued sends and buffered channels.

#### Open-ended child launches

A named worker can launch a child on each trip through a loop without a
static trip count. The [TCP acceptor](testdata/tcpbench/handlers.go) passes
a descriptor and peer port by value and forwards the same channel handle.
Each handler reports completion after flushing and closing its connection.
The acceptor counts successful launches. EOF on stdin triggers shutdown of
the listener. Main waits for the acceptor's count, the shutdown result and
all outstanding handler results, in any order.

The [compiler](childstream.go) numbers the launch sites in the function
once. Each loop containing launches gets an interval from the first site
in its body to the last, including any nested loops. On each body entry
the worker resets its private ordinal to just before that interval.
A nested reset cannot rewind a preceding sibling. Every launch must
advance the ordinal. Branches may skip sites. A continue takes the reset
again on the next trip. The [audit](workeraudit.go) reconstructs the
intervals from the lowered guards, verifies their positions and arguments
and counts resets even inside hidden operands.

This reset controls only the order of launches. It never reclaims a slot,
transfers a channel or ends a loan. Concurrent children retain their own
arguments and worker records through retirement. The scheduler checks the
limit on simultaneously occupied slots when it allocates them. Programs
that admit new work faster than it completes still need backpressure.

The compiler propagates the absence of a fixed execution count through
the dispatch graph. A finite number of receives cannot establish a
[completion proof](signaljoin.go) for such a subtree. A counted
WaitGroup and a shared sequence with fixed capacity also require separate
proofs. Direct launches from main still require bounded capture storage.

#### Joining a tree of workers

A worker launched with `WaitGroup.Go` can register more tasks on the same group. A parent may finish before any of its children starts. In a [fixed tree](tasktree.go), each task sends its own private signal on exit, after defers. The optimizer keeps intermediate workers that owe a signal. No child borrows the stack of an earlier generation.

For a tree with two parents and four children per parent, Wait must observe ten exits. The compiler counts all registrations before constructing the private queue. After lifting closures it checks the actual targets, captured handles, loop counts, exit signals and drain against the worker plan. This check also runs when main never closes a channel. The [TCP test](workerfile_linux_amd64_test.go) passes both indices to each child and reads the shared counters and buffered results after Wait. The [allocation ledger](joinedclose_linux_amd64_test.go) checks both drained and unread buffers.

The root range may use a [bounded, immutable count](waitgroup.go). If each root contributes five exits and the bound is eight roots, the queue reserves forty entries. A run with two roots waits for ten signals. A zero or negative count starts no workers. The compiler clamps the count at zero before widening it to `int`, then multiplies by the tree size. This order handles even the minimum signed value and avoids overflow in a narrow range key. The [join audit](channeljoin.go) checks the operand, conversion and multiplier. A [delegated wait](waiter_linux_amd64_test.go) must use the parameter that receives the same count. Only the waiter acquires the right to close the output.

When control flow determines which descendants start, the compiler uses two counts. A static upper bound covers every launch site and its enclosing range limits, including mutually exclusive branches. This bound must fit the worker budget. The wait and completion buffer count only roots. The compiler checks that every registration belongs to the same group, that its lifted target and repetition bound agree with the worker plan, and that only the root owes a signal. [Argument snapshots](#private-child-arguments) and shared access checks still apply to every potential child. A task cannot wait on itself.

The [scheduler](../../../../runtime/ownership_join_linux_amd64.go) stores a root ID and a live descendant count in each worker record. Registration and retirement run on the scheduler thread, after any parallel batch. A new child inherits the root ID and increments the count before dispatch. A retiring child drops its arguments and decrements the count. The directory survives the intermediate workers' stacks, so a grandchild can register even after its parent's parent has finished its body.

After user defers, a root with live descendants sets the high bit of the count and parks, retaining its stack. Only the last retirement wakes it. A root with no live descendants can signal immediately. Both paths publish exactly one completion through the same private channel. On process exit a cancelled join runs cleanup without signalling. [Tests](workerfile_linux_amd64_test.go) delay the final registration and block the last worker on input. [Mutation tests](channeljoin_internal_test.go) change counts, handles, calls and exit paths. The [linker checks](runqueue_linux_amd64_test.go) cover missing and duplicate scheduler transitions.

#### Closing after completion signals

Main can close a shared output once it has received one completion signal per producer on a fresh private channel. For example, each producer below sends at most one buffer and then signals completion.

```go
out := make(chan []byte, 64)
done := make(chan struct{})
for i := range 64 {
    go produce(i, out, done)
}
for range 64 {
    <-done
}
close(out)
for b := range out {
    consume(b)
}
```

The [close analysis](signaljoin.go) accounts for every reference to the signal channel. A launch or a discarded receive can stand alone in main or be the sole operation of a range with a known trip count. All launches must precede the waits. In each producer, a backward walk from operations that require an open channel rules out any signal that can reach another such operation, including another signal on a loop backedge. Mutually exclusive branches may signal separately.

This proves an ordering only if the wait completes. A missing signal can still block the program. A signal gives no permission to reuse a worker stack, release borrowed memory or assume that defers have run. In a worker tree, a signal from the parent alone leaves all child requirements outstanding. A complete drain can discharge them when each worker forwards the same handle to every child and all send at most one terminal signal. The drain must cover the upper bound including every descendant. Any skipped launch leaves it incomplete. [Tests](signaljoin_linux_amd64_test.go) exercise buffered and unbuffered signals, transferred buffers, branching producers and invalid waits.

#### Closing a channel shared with descendants

A child can outlive the worker that launched it. The [close analysis](closeflow.go) visits the launch graph from leaves to parents. It follows each handle through the same position among channel arguments at every launch, including through conditional and repeated sites. A send or a receive that assumes a non-nil owner requires the channel to stay open. Joining the parent alone cannot discharge that requirement.

Main or a single direct worker can close an input used by descendants that check for closure. The [tests](closeflow_test.go) cover a parent closing an input immediately after launch or in a defer, and reject an outstanding send through a grandchild. A nested launch cannot itself take the right to close. The [byte frequency test](bytefreq_linux_amd64_test.go) traces all input blocks and four result histograms through both end of input and a read error.

#### Channel handles and buffer lifetimes

The compiler assigns a distinct slot to each shared channel in main, including internal completion handles. The [dispatch verifier](workeraudit.go) checks that the constructors agree on the size and that a worker lookup cannot initialize a slot. The count must fit a signed 32-bit integer. Memory and other compiler and linker limits apply well before that maximum.

The [runtime](../../../../runtime/ownership_channels_linux_amd64.go) keeps up to four slots inline. Larger programs allocate one table on the first shared make. Neither a handle nor a wait queue moves during execution. Before reading a handle the runtime checks membership, alignment and initialization. At shutdown it detaches workers, drops any undelivered messages and releases the remaining buffers before the table. An early return can leave unused slots.

The handle and the [message buffer](../../../../runtime/ownership_buffer_linux_amd64.go)
have different lifetimes. A closed, empty channel still has its
original capacity. Receives return the zero value and a false status,
and a receive case in a select is ready. None of these operations needs
access to the ring.

The scheduler releases an allocated ring when it closes an empty
channel or after the last receive from a closed channel. A reservation
alone cannot release the ring. Its last slot still holds the word or
the only owning pointer until the receiver takes it. A transfer between
two waiting goroutines has no slot to retire. Concurrent buffer
operations finish before close and cannot claim a closed queue.
The inline slots belong to the scheduler and require no allocation.

The [linker](../../../link/internal/ld/ownership.go) requires a single
retirement call site in each reachable close, word exchange and pointer
exchange routine. At shutdown a closed, empty channel must have no
allocated ring. The [lifetime tests](buffer_linux_amd64_test.go) retain
an old handle across a second creation and check that the allocations
do not overlap in time. Reusing a handle slot itself would require a
separate proof covering all references, waiters and select arms.

Main can start a named worker with a statement such as `go leaf.Worker(c, next(&seed), next(&seed))`. The compiler evaluates both calls in the parent, stores their results in typed static fields and emits a direct call to publish the worker. A compiler-generated function passes the saved values and channel handles to the original Go function on the worker’s stack. Either direction of channel narrowing is supported. The worker receives no references to parent storage. [Compiler lowering](handoff.go) · [Cross-package example](testdata/handoff/main.go)

A [local worker](valueworker.go) can also take no arguments or just
pointer-free snapshots. For example, `go serve(fd)` copies an integer
descriptor into the launch record. The copy does not extend the lifetime
of the underlying file. The application remains responsible for closing
it after the last operation. A [socket test](valueworker_linux_amd64_test.go)
passes a record to a child after its parent returns.

A worker may exit on a cancellation edge. An ordinary caller must never
resume after such an exit. Without channel parameters the signature alone
cannot identify a worker, so the compiler checks every reference, including
hidden operands. Each must be a direct launch. The object writer records
that proof in a previously unused byte of `FuncInfo`. Ordinary objects
retain the zero byte. For a launch with zero channel handles, the linker
requires exactly one in the worker marker and zero in the channel count.
[Object tests](linkheader_test.go) withdraw and corrupt the marker.

The [compiler](workerrange.go) can bound an integer launch range by a dominating comparison, a minimum or a nonnegative mask. It reserves a separate interval of argument slots for each site. The scheduler records the logical slot of each actual launch. For example, after `for i := range min(n, 8) { go send(c, i) }`, a later launch uses slot nine even when the loop ran only twice. An [independent check](workeraudit.go) compares the generated worker function, channel numbers, unsigned interval guard and argument loads with this layout. [Mutation tests](workeraudit_test.go) alter these instructions and require rejection.

A launch can be the first statement of a bounded range with ordinary statements after it. The compiler snapshots the index before evaluating arguments. It reserves all possible slots even if some iterations break or return. A receive does not establish that a worker finished. If the loop communicates after the launch, the scheduler can reuse a retired worker stack. It detaches the stack from the previous worker and clears it before assigning it to a new worker. The capture slots and logical identities remain distinct. In the [cancellation trace](multiworker_linux_amd64_test.go), each iteration receives and releases one page while the sender continues to own another page until shutdown. The [range tests](workerrange_test.go) cover delayed receives, changed indices and per-iteration closures. Another launch in the same body or a statement before the launch still requires a different proof.

A [direct launch](handoff.go) accepts distinct channels and snapshots of scalars or small pointer-free records and arrays in any order. The compiler saves values in source order and builds the call using the declared parameter positions. The [adapter check](workeraudit.go) verifies the channel number and capture slot separately. [Tests](workerparams_test.go) cover imported, generic and nested workers and the effect of closing a channel passed after a scalar. A worker can receive on one channel and send on another. Different workers can share one or more of those channels. The compiler numbers channels by their first launch argument and requires each handle to come from a direct top-level make in main before its first launch. A worker receives only handles for its declared channels.

#### Moving an owner into a worker

```go
out := make(chan *int)
p := new(19)
go pass(p, *p, out)
q := <-out
```

For a private `func pass(p *int, n int, out chan<- *int)` that adds `n` to `*p` and sends `p`, the caller receives 38 through `q`. The [launch rewrite](launchowner.go) reads the integer in main. It stages all constructors and scalar reads before the first move. If a constructor panics, earlier arguments are still owned by main and later constructors have not run. The caller cannot use `p` again, even after receiving the result. A deferred read of `p` also conflicts with the move.

Each transfer of an existing owner uses a private, one-place channel. The compiler replaces the parameter with its handle and introduces the original name as a local initialized by the first receive. Ordinary send checks require a live heap owner with no remaining loan. The queue is empty and unpublished at the send. Shutdown releases the queued owner if the worker never runs. After receipt the worker can release it or transfer it again. [Allocation traces](launchowner_linux_amd64_test.go) distinguish shutdown before dispatch, a parked sender, delivery and failure while evaluating arguments. This representation costs a channel slot per owner and counts toward the seven channel parameters per worker.

The [supported launches](launchowner_test.go) are direct statements in main or a bounded range with fresh arguments. Every reference to the private function must be an eligible launch. An ordinary call to the same function would require its original borrowing convention. A [worker literal](workerliteral.go) may capture a single-definition owner outside a loop. The compiler checks the move at the launch, including when the literal only reads through the pointer.

A field or constant array element can move when [record splitting](aggregate.go) gives it a distinct owner slot. For example, after `go work(r.left, out)`, main can still use `r.right`. Two uses of the same field require an intervening [replacement](CHECKING.md#replacing-an-owned-pointer). A dynamic subscript cannot identify an independent slot.

Slices use the existing [packet layout](packetslice.go). Every sender must establish the same scalar element type, constant length and positive capacity for a given input. Main can pass a fresh make or a local slice with its original header. A length, capacity or in-bounds constant element can travel alongside the moved slice as a scalar. Changing the header before the move, keeping an alias or passing two copies of one backing store fails checking. The receiver may grow its local slice or forward an unchanged packet.

For `for i := range n { go work(new(i), out) }`, main stores the value of `i` in the same launch record as the worker's other arguments. The worker creates its own storage before the first user statement. Even a worker starting out of order observes its own value. If the worker never starts, there is no allocation to drop. Small, pointer-free literals can travel in the record. A large `new(T)` needs no input bytes. The [histogram benchmark](testdata/bench/seedhist/main.go) combines both forms in 64 workers. Workers with no explicit channel keep the private inbox representation. A loop cannot repeatedly move an existing owner or rely on one shared inbox to associate arguments with workers.

The [four-worker benchmark](testdata/bench/launchbatch/main.go) transfers two initialized pages and two fresh pages. Each worker overwrites the seed slot and updates the page before sending it back. The caller checks every element and rejects duplicate results regardless of completion order.

The runtime keeps separate buffers and wait queues for each channel. A goroutine can wait on at most one queue at a time. Its mailbox identifies the channel during matching and cancellation. Shutdown detaches waiters from their own queues before releasing blocked transfers and undelivered messages. A worker must have exclusive send rights on every channel it closes, including when the same worker function is used at several stages. See the [pipeline tests](pipeline_test.go) and [transfer traces](pipeline_linux_amd64_test.go).

The [pipeline](testdata/bench/pipeline/main.go) sends 50,000 values through three workers on four unbuffered channels. The [handoff](testdata/bench/handoff/main.go) makes 100,000 round trips on a single channel. Both perform 200,000 transfers. These are 51 alternating samples per mode pinned to one CPU with `GOMAXPROCS=1`. They measure cooperative scheduling on this machine. They do not measure parallel speedup.

| Workload | Build | Compile ms | Wall ms | p95 ms | CPU ms | Peak KiB | Transfers/s |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| [Pipeline](testdata/bench/results/linux-amd64-v7-pipeline.json) | Ordinary | 10.60 | 29.35 | 34.80 | 27.27 | 1,660 | 6,814,699 |
| Pipeline | Ownership | 10.12 | 14.47 | 17.31 | 13.10 | 84 | 13,817,923 |
| [Handoff](testdata/bench/results/linux-amd64-v7-handoff.json) | Ordinary | 9.84 | 29.16 | 35.19 | 26.92 | 1,664 | 6,859,720 |
| Handoff | Ownership | 9.34 | 14.98 | 17.31 | 13.33 | 60 | 13,346,990 |

Direct launches in main may target different functions. A top-level integer range with a positive constant bound and just one launch in the loop body can start a batch. The total launch count is bounded statically. The compiler assigns consecutive dispatch entries to each site, with a separate scalar snapshot for each iteration. It saves the iteration index before evaluating arguments, including any calls that can modify that index. A generated adapter selects a direct call by entry number. The linker checks every target. One example is [the fan-in benchmark](testdata/bench/fanin/main.go).

```go
c := make(chan int, 3)
for i := range 64 {
	go send(c, i)
}
```

#### Task groups and results

A local [sync.WaitGroup](../../../../sync/ownership.go) in main can join named tasks and direct literals. Main can issue a constant positive `Add` before launching tasks that begin with `defer wg.Done()`. An unconditional final `wg.Done()` also works if no return, jump, nested launch or deferred call can bypass the completion or run after it. It can also put `wg.Add(1)` immediately before a repeated launch. A completed group can start another batch. Waiting on an empty group returns immediately.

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

The [launch analysis](launchrange.go) recognizes equivalent counted loops such as `for i := 0; i < n; i++`. It shares the [counter proof](counter.go) used for worker progress. The key must be a new integer variable with a distinct binding on each iteration. The comparison must be strict, the upper bound constant or an unchanged local, and the step exactly one. The compiler checks for counter writes inside the body and through every captured copy. This preserves the original sequence of values without repeating a call or freezing a changing limit. Languages before Go 1.22 can share the counter with a closure and cannot use this conversion.

The same launch count then drives capture storage, child budgets and completion checks. A runtime bound still needs a proof that it fits the available slots. The [channel test](channelmoves_linux_amd64_test.go) queues a distinct pointer from each counted launch, waits before receiving, then checks all 64 values and the ownership trace through close and drain.

The [compiler](waitgroup.go) checks that each explicit task has a prior registration and each registration has a task. Direct `Go` calls register their own tasks. A phase with at least one launch uses one private channel with a slot for each outstanding completion. Each private completion channel counts toward the program limit. A full join permits reuse of worker slots. A task signals after its [deferred calls](defer.go), including when it returns early. The normal worker cancellation path applies if main exits before waiting. There is no implicit wait on process exit. A group cannot be copied or passed through an alias. A nested task can register a descendant only under the [worker tree rules](#joining-a-tree-of-workers). The compiler rejects unbalanced or unproven registrations.

A range can contain [several consecutive launches](waitgroup_test.go). Each iteration must execute all of them. The calls can register with different groups. Main must wait for every group that can still access shared storage. Within that launch range, an assignment, branch or early exit between sites prevents this analysis. A partial batch drain cannot release these captures.

An [outer range](taskcycle.go) can repeat the launch and wait together. In this form all sites must register with the same group and use a private completion channel. Before the next iteration, the root counts, the worker trees and the actual completion drain must agree. A group that cannot split into independent batches uses the growable worker directory, including when a sender depends on a later receiver beyond the inline slots. The [handoff planner](handoff.go) subtracts each site's independently reconstructed signal count from the available completions. It permits reuse only after the last site accounts for the exact remainder. [Tests](taskcycle_internal_test.go) perturb the drain, registration, tree size and site identity.

The parent can perform [checked work](taskcycle_test.go) between registrations and before the wait. In the [queued TCP service](testdata/tcpbench/queued.go), the parent reads a progress counter under the same mutex as the workers. After the join, the parent can compare that sample with the final count through a different alias.

Each stretch of parent work stays in one block in the active interval. This preserves its position even when a field access expands into a conditional operation. The [schedule checker](taskcycle.go) checks the entire block using the nonblocking rules for [critical sections](mutex.go). Local computations, fixed value copies, bounded integer ranges and branches can proceed if every path falls through without a fault. Each block starts and finishes unlocked. A call that could block, a launch in a branch, a jump past the drain or a reference to a completion channel invalidates the schedule. Channel and publication checks preserve the offending statement when parent work fails verification. The [publication check](sharedcapture.go) still redirects all aliases of a shared local during this interval, and the package guard audit checks the parent together with all the workers.

[Data channels](channeljoin.go) can outlive a repeated group. Main constructs each handle before the outer range and never reassigns it. The compiler verifies that no private completion handle is used for data. After each wait the scheduler can reuse captures and worker slots. A buffered owner remains in the queue until a receive transfers it or shutdown drops it. The [scheduler model](../../../../runtime/ownership_schedule_linux_amd64_test.go) reuses four worker slots and distinguishes messages from consecutive groups even when the sender has the same ID.

The drain orders later statements only after the entire outer range exits. It cannot authorize a close in the same iteration. A later close must also account for every other sender, including descendants. If optimization removes every launch, the linker permits the missing directory growth edge only when neither the launcher nor the growth helper is reachable.

For a registration such as `wg.Add(int(n))` followed by `for range n`, the compiler checks the original integer binding. The count must be nonnegative and fit both the registration budget and an `int`. A conversion that truncates the source before registration cannot establish the count. The reservation records the immutable count at `Add`. The next launch must consume it with the same range operand and checked upper bound, even if the parent has performed other work in between.

```go
var wg sync.WaitGroup
ch := make(chan int, 20)
for i := range 10 {
    wg.Go(func() { ch <- i })
    wg.Go(func() { ch <- 2 * i })
}
wg.Wait()
close(ch)
```

The [compiler](handoff.go) keeps the range and preserves launch order. With two sites the first gets IDs 1, 3, 5 and so on, and the second gets 2, 4, 6 and so on. Each site has its own typed capture array. An [independent check](workeraudit.go) verifies the full reservation, including unused slots, then checks the interval and remainder test that selects each worker and the quotient that selects its capture. Descendants retain the original root ID in their entry.

For a variable bound the compiler counts completion signals per iteration separately for each group. It sizes the channel for the largest possible count. The [join check](channeljoin.go) walks the lowered launches again and verifies the drain against the original trip count. A negative signed count produces no signals. Multiplication takes place after conversion to int so a narrow key cannot truncate the count.

A variable group can use an immutable local integer `n` with a proven upper bound. Use `wg.Go`, `wg.Add(1)` with a matching task in each iteration, or a preceding `wg.Add(n)` with a nonnegative count. The same phase may include direct launches, fixed ranges and several independently bounded ranges. Each variable registration must match its own range operand. The operand must remain immutable through the wait. Other groups can run concurrently. Main can wait for them in either order or launch a [separate waiter](waiter_linux_amd64_test.go) that starts by waiting on those groups. Only an immediate wait in main qualifies for the capture, result and batching optimizations below. The generated wait receives exactly as many completions as the original range produced. [Examples](workerlimit_linux_amd64_test.go) include empty and partially filled result arrays.

The compiler builds a [completion count](completion.go) in launch order. For example, the following group expects one signal plus twice the positive part of `n` plus the positive part of `m`.

```go
wg.Go(start)
for range n {
    wg.Go(read)
    wg.Go(write)
}
for range m {
    wg.Go(flush)
}
wg.Wait()
```

With `n == -2` and `m == 3`, four workers must finish. Clamping after addition could allow a premature return. The compiler clamps each count before converting it to `int` and multiplying by the number of signals. It checks the maximum sum before reserving storage. A balanced sum keeps the expression depth logarithmic in the number of ranges. After lifting the closures, [join verification](channeljoin.go) checks the actual operands, multipliers and receive count before restoring access to the parent or ordering a channel close.

When no previous launch is outstanding, an [isolated range](taskbatch.go) followed immediately by its wait can reuse worker slots in batches. The maximum task count must fit the signed 32-bit group counter. The compiler preserves the input range and the original result index, and drains the private completion channel every 64 launches. It receives any remainder at the source wait. Empty ranges perform no receives. The [launch verifier](workeraudit.go) checks that the saved slot used for each capture also selects the worker and triggers the drain.

When the task's final assignment to a private result becomes a [result message](taskresult.go), its send also signals completion. To authorize a later close the [join check](channeljoin.go) requires exactly one use of the lifted completion parameter, an unconditional final send. An early return, a defer, or a nested launch invalidates that proof. The receiver must restore the original destinations in declaration order or write the original indexed output. The [tests](channeljoin_internal_test.go) change the order, inject a hidden alias, and redirect or discard the result. Ordinary task completions still run after deferred calls.

A single task followed immediately by its wait can take [private copies](taskcapture.go) of mutable scalars and small pointer-free records or arrays. The parent cannot observe the mutations until the join. The worker receives the original values, can update fields or assign several variables together, and returns the final values in one message.

```go
var wg sync.WaitGroup
state := struct{ completed, pending int }{pending: 1}
wg.Go(func() {
    state.completed++
    state.pending--
})
wg.Wait()
println(state.completed, state.pending)
```

One word travels directly. A wider result uses the existing owned pointer transfer and release protocol. The [drain check](taskcycle.go) verifies every destination and field identity, even when two fields have the same type. Each successive worker needs a complete join. Addresses, competing captures, delayed user callbacks and pointer-bearing results require different lifetime proofs. A parent holding a slice of a captured array, for example, cannot use this transfer.

A [joined task](taskread.go) can read scalars through an owner or a fixed stack borrow. A read may traverse nested pointer-free records and constant array indices. Use a direct closure with no parameters and an immediate wait. The compiler checks the owner at launch, copies each distinct field once and passes the value to the task. The closure cannot write through the pointer, take an address, pass the pointer to a function or retain it. This also works in independent task batches.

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

The [matrix workload](testdata/bench/taskmatrix/main.go) borrows a local array element and four coefficients from two rows of a 16,400-byte allocation. The compiler passes each distinct scalar once per task. Repeating the same field in different rows must produce distinct loads. A dynamic index inside the worker, a write to the borrowed location or a parent mutation before the wait prevents this transformation. The [allocation ledger](ledger_linux_amd64_test.go) verifies that all 4,097 result objects retire before the parent releases the matrix. Both compiler profiles reached 65 tracked objects and 17,424 bytes at peak. Those counts cover the instrumented allocations, excluding stacks and runtime metadata.

Before introducing a batch boundary, the compiler checks that none of the first tasks can depend on a later launch. The [batch tests](taskbatch_test.go) cover finite ranges, direct local helpers, checked atomic operations, channel dependencies, aliasing and unbounded loops. An isolated range inside a repeated phase can use the same batching proof. A group that needs a user channel keeps one slot per launch until the source wait. This also applies when a one-time group overlaps another group.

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

The outer range can use integers, strings or scalar arrays and slices. Each iteration may run a sequence of joined groups, with parent work before, between and after them. A parent can read a request, reject it, inspect earlier results or update guarded storage before publication. Once registration starts, all launches and the unconditional wait must follow on the same group with no intervening parent work. A branch may skip the entire group. It must never skip part of the group.

The compiler assigns a private completion channel to each launch group. Each wait drains exactly the registrations in that group. The [schedule](taskcycle.go) records the positions of the launches and drains in the lowered loop. The [capture planner](sharedcapture.go) publishes shared values just before launch and returns them to the parent just after the corresponding wait. A later group publishes the updated values again. An early exit between groups leaves no outstanding worker loans.

A user channel can outlive every group. For example, a producer can move a buffer into a buffered channel and a later group can receive it. The first wait returns the worker slots to the scheduler. The channel still owns the queued buffer. [Tests](taskcycle_linux_amd64_test.go) trace the original backing allocation through a clipped slice and its eventual release. As in ordinary Go, the first group must be able to finish before the second group starts. Joining a blocked sender before starting its receiver can deadlock.

The [planner](taskcycle.go) scopes integer guards to the launch they dominate. A fresh range binding can supply the count if the reassignment oracle confirms that only the range writes it. The compiler checks the same bound during channel accounting, capture layout and lowering. For example, this loop takes a different number of snapshots on each iteration.

```go
var wg sync.WaitGroup
for _, n := range []int{3, 0, 5, 2} {
    if n > 4 {
        continue
    }
    for i := range n {
        wg.Go(func() { println(i) })
    }
    wg.Wait()
}
```

[Shared captures](sharedcapture.go) publish after the parent finishes its preparation and return to the parent after the drain. The [output check](taskresult.go) allows direct reads and scalar updates on either side of the group. It rejects retained aliases and changes to the slice header even before launch.

When an independent flat range exceeds 64 tasks, each full batch drains before the next launch. The final wait drains the remainder before the parent can inspect results. One stack pool serves the entire outer loop. No other launch may be outstanding. Workers can use the private completion handle. Sharing an additional channel with the next iteration requires a separate lifetime proof and is currently rejected. A runtime count of zero needs no worker stack. If the only launch disappears during constant folding, the linker can still reject the program for having no reachable worker launch.

A cycle can also join [worker trees](#joining-a-tree-of-workers) with bounded root and descendant counts. The capture array has one slot per possible root. The completion buffer and wait count cover every signal, even when more than 64 workers can run in one generation. No batch boundary splits the tree. The compiler checks the source counts, the lifted child calls and the actual receive loop before allowing reuse. The private signal proves completion at the loop backedge. It grants no right to close a channel inside that iteration. The root count can change between iterations, including from or to zero. Each iteration must use the same immutable count for registration, launch and drain. Each root can choose a different set of children on every iteration, including none.

After the wait, the [parent](taskcycle_test.go) can check results, change individual elements, continue, break or return. It can start another group using the same WaitGroup or a different one. Retaining an alias of the output or changing its slice header is still rejected. A [release test](ledger_linux_amd64_test.go) checks a parent allocation spanning the launch together with a second allocation acquired after the drain, including on early exits. [Stack traces](taskcycle_linux_amd64_test.go) check that a return still releases the cached worker stacks.

The [compiler check](taskcycle.go) matches the launch, drain, registration and channel capacity before it lets a backedge reuse any storage. A dynamic launch bound has to be the same immutable name at the wait. The [range proof](extent.go) also carries incoming integer limits into reads through a fresh, unmodified range key. [Tests](rangecontract_test.go) cover nested induction variables, oversized counts and assignments that invalidate a bound.

The [scheduler](../../../../runtime/ownership_handoff_linux_amd64.go) can retain up to one inline batch of 64 cleared 16 KiB worker stacks for the duration of this loop. Each keeps a 16 KiB inaccessible guard. Workers acquire stacks on demand. Even on one processor, a channel can park an entire batch. The cache can hold at most 1 MiB of writable memory and 1 MiB of guards. The runtime detaches the descriptor and clears every cache line reachable from the worker trampoline, including the initial return slot. The [linker](../../../link/internal/ld/ownership.go) computes the maximum over every worker target, rounds it up to 64 bytes and seals the bound in the reservation table. The mapping and guard still use whole pages. The unreachable prefix stays untouched. Recursive workers cannot use this cache. A [test runtime](bootstrap_linux_amd64_test.go) protects whole pages and checks a byte pattern in the rest of the unused prefix across 512 launches at each of three depths. It unmaps larger stacks directly. Leaving the loop releases cached mappings, with a separate drain on scheduler shutdown. [Syscall tests](taskcycle_linux_amd64_test.go) verify release before the next print. [Runtime tests](../../../../runtime/ownership_stack_linux_amd64_test.go) exercise overflow, guard protection and every byte on reacquisition.

When the next statement is the matching `Wait`, a task can read an unaliased scalar that main modifies before launching or after waiting. The [result check](taskresult.go) also accepts a final assignment to a private scalar or to the iteration's own element of an array or slice. The destination must have enough storage and be unobserved before delivery. The task cannot return early or register another deferred call on this path. A range with at most one iteration needs only the scalar because its only possible index is zero. Larger groups can pack a small integer or Boolean and its index into one word. Otherwise the task transfers an owned pair. The caller checks the delivered index and releases each owned message. Workers keep no address into main's frame. A [ledger test](ledger_linux_amd64_test.go) checks each of the four result indices independently.

A [worker loop](workerrange.go) can range over a bounded integer, a local scalar array or a slice of scalars. For a fixed slice, use a literal or a constant-length `make` and a stable header. The length determines the number of launches even when capacity is larger. Each launch receives its own copy of the range value. Capturing a shared loop variable from an older Go language version is rejected.

A [prefix](workerlimit_linux_amd64_test.go) such as `buf[:n]` can also supply the launch count. Use an immutable local integer with a proven upper bound. A saved prefix must retain its original header. The compiler checks the slice access, keeps the backing storage live for the loop and uses the upper bound to reserve capture slots. Each wait accounts for exactly `n` workers, including zero. In a batch the last wait accounts for the remainder. A nonzero starting offset changes the length and cannot use this proof.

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

A [direct literal](workerliteral.go) can capture a channel handle and immutable values. A loop must use per-iteration variables. The compiler lifts the literal to a direct entry, passes the channel handles, preserves explicit argument order and copies the remaining values into the launch record. Rebinding a captured variable in another closure or taking its address fails the [capture checks](workerliteral_test.go). A pointer-free record or array must fit the same 128-byte limit as a value argument.

A literal with no arguments can call a local worker directly as its only statement. For example, in a range with a fresh `i`, `wg.Go(func() { produce(out, i+1) })` can use `produce` as the worker entry. The [compiler](workerforward.go) forwards captured handles, immutable values and integer expressions it can evaluate safely at launch. Reading the current channel length, calling another function to compute an argument or evaluating a division that might panic would change what the parent does. Those calls remain unsupported.

A joined worker receives the private completion handle for its own launch. The compiler checks all uses of the function before adding that parameter. The [hash pipeline](testdata/compat/joinedhash.go) uses the same producer for two independent groups. The [lifetime tests](workerforward_linux_amd64_test.go) cover normal delivery and cancellation with a pending send.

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

#### Scheduling long computations

A termination proof puts no useful upper bound on the time until the next timer or descriptor completion. The [loop planner](quantum.go) identifies large and input-dependent loops in main, workers and eligible private helpers. For a nest of short computational loops it divides the remaining budget by the upper bound on each trip count. An integer range over a masked value can have a small upper bound even if its exact length varies. The same bound limits [work under a mutex](mutex.go). A cancellation return between lock and unlock would strand the guard, so the checker also inspects the final body for scheduler calls. This avoids overflowing a product. A possible communication starts a new estimate for nested work. The planner leaves launch registration and channel ranges to their existing protocols.

The compiler gives each participating frame a private counter. At entry to a charged loop body, before any iteration-local acquisitions, it checks for exhaustion, refills after a successful suspension and charges one iteration. A labeled continue reaches the same code on reentry. The counter starts at the dispatch threshold of 1,048,576 iterations. Short computations can finish without another scheduling decision. The estimate is a scheduling heuristic. A conditional pause never satisfies the mandatory progress proof for a potentially unbounded loop.

The final progress check runs after inserting the budget. It verifies the private counter, exhaustion test, cancellation return, refill and decrement before matching the continuing path against the original loop structure. This lets [binary searches](bisection.go) and [finite reads](finitestream.go) retain their termination proofs. Write and escape checks still inspect the whole function. A conditional suspension cannot justify a backedge that otherwise lacks a progress proof. The [mutation tests](workerexitaudit_test.go) vary the counter, step, continuation, return and hidden operands.

[The scheduler](../../../../runtime/ownership_handoff_linux_amd64.go) distinguishes two runnable states after joining a helper. A worker retrying a channel operation runs on the primary thread. A worker paused at a computation boundary already has a complete continuation. The scheduler publishes it once in batch order and can dispatch it on another helper. Main always resumes on the primary thread. Between batches the scheduler can collect completed calls, wake timers and run other ready goroutines.

If main exits, the [cancellation check](cancellation.go) and [allocation audit](frameexchange.go) require a helper to drop its owners and return inert results with its cancellation signal set. The caller must continue cleanup without resuming user code. [Tests](quantum_linux_amd64_test.go) retain eight allocations across four workers and their callees, wake a timer and pipe reader under compute load, and remove or duplicate the runtime park operation. The linker requires exactly one park in the reachable runtime entry.

This is cooperative scheduling. The budget measures selected loop entries, with no wall-clock guarantee. A long straight-line sequence or a call that cannot propagate cancellation may still delay other work. Native asynchronous preemption, integration with the upstream scheduler and a general netpoll implementation remain open.

#### Parallel computation and communication

At startup the [scheduler](../../../../runtime/ownership_procs_linux_amd64.go) reads `GOMAXPROCS` from the original environment. A positive decimal int32 sets the compute budget, including the scheduler thread. Otherwise a Linux affinity query supplies the CPU count. If the query fails, computation stays on the scheduler thread. The compute ceiling is 10,000 including the scheduler, following the initial thread limit in Go’s schedinit. This ceiling does not budget descriptor threads. A large setting reserves no threads or stacks up front. Blocking descriptor jobs use their own scheduling protocol and can still run when the compute budget is one.

The [linker](../../../link/internal/ld/ownership.go) checks the startup call sequence and confines access to the affinity mask. [Thread traces](parallel_linux_amd64_test.go) check explicit limits, the affinity default, invalid settings and a failed query. The ownership runtime still lacks dynamic `runtime.GOMAXPROCS` changes, CPU quota tracking and periodic updates to the default.

The [compiler](compute.go) estimates the work between possible suspensions in a worker. It multiplies loop body costs by estimated trip counts for integer and array ranges and simple unit counters. Each iteration costs at least one unit. Arithmetic, comparisons and direct calls add to that estimate. Both the estimate and the dispatch threshold saturate at 1,048,576 units. Branches and early exits can make the estimate inaccurate.

The [control-flow graph](flow.go) identifies the first heavy computation on each path from worker entry or a possible suspension. Besides channel operations, the planner recognizes launches, scheduled sleep, file operations, cancellable callees and imported scheduling summaries. A loop with a fairness poll can leave its helper thread on any trip. The planner marks its header, including backedges from labeled continues. This can request a dispatch after a loop that ran zero times. A scheduling estimate never proves that a goroutine must yield. A channel range has one receive per step. Explicit receives inside counted loops and conditional arms use the same rule. A dispatch precedes the statement and its initializers, so cancellation releases previously received owners and skips all new acquisitions. A [graph comparison](compute_test.go) checks the decision independently. [Native traces](parallel_linux_amd64_test.go) cover repeated dispatch, cancellation and thread creation failures.

A suspension on an exit path cannot interrupt later iterations of the same loop. For an expensive loop containing a possible suspension, the [planner](compute.go) walks backward from the header up to the one-time entry. It can batch the loop when a path returns to the header and no such path crosses a scheduling boundary. Polling headers and repeated channel operations remain boundaries. An exit keeps its original suspension and cancellation handling. The [graph test](compute_test.go) compares this decision with forward reachability.

The [record workload](testdata/bench/guardcopy/main.go) publishes a new value and reads a snapshot under a separate lock acquisition. A failed check sends a message and returns. On 6e6e3a12 that send prevented dispatch for every iteration. The [thread test](mutex_linux_amd64_test.go) requires all eleven helpers to start at a budget of twelve in both optimized and debug builds.

The [fitting workload](testdata/bench/fit/main.go) computes four least-squares estimates by repeated passes over generated observations. Each worker stops when its residual is small enough. The fairness poll remains in the outer loop. Each long pass can now run on a helper after the poll. A [shutdown test](parallel_linux_amd64_test.go) interrupts a worker holding a received allocation between a poll and its queued computation.

On one Linux/amd64 host with CPUs 0–3 and `GOMAXPROCS=4`, 18 runs per binary in rotating order gave the following process medians. These include process startup. The previous compiler used the same workload with [the earlier scheduler analysis](https://github.com/yaseralnajjar/go/blob/22dba98b/src/cmd/compile/internal/ownership/compute.go).

| Fitting workload | Wall time | Total CPU time |
| --- | ---: | ---: |
| Previous ownership | 84.9 ms | 84.5 ms |
| Parallel passes | 35.4 ms | 109.1 ms |
| Ordinary Go | 37.3 ms | 101.0 ms |

The new dispatches reduced elapsed time at a cost in total CPU. With the same three binaries restricted to CPU 0, the ownership versions used 87.0 and 87.9 ms of CPU respectively. On CPUs 1–4 with four processors the parallel version used 95.3 ms. CPU placement affected the cost. These measurements do not isolate the sources of overhead. The [benchmark driver](testdata/bench/measure.py) includes `fit` for further comparisons.

A bottom-up pass carries these estimates through helpers and across packages. Only functions with independently checked ownership summaries can export a scheduling hint. The hint cannot prove termination, establish an argument lifetime or authorize a launch. [Thread traces](parallel_linux_amd64_test.go) check the dispatch threshold across two imports and verify the same results when the kernel refuses every helper thread.

For a recursive group, the [planner](compute.go) uses the leading parameter selected by the [termination proof](recursion.go). It estimates one unit per input element if all calls within the group pass this measure unchanged, subtract one or pass the suffix after the first element. A reset of a secondary counter has no effect on this estimate. Halving an integer can take only a few steps even when the integer is large, so it receives no linear estimate. A scheduling boundary in the group also prevents this estimate. No function feeds its own cost back into the analysis.

The [dispatch tests](computeinput_linux_amd64_test.go) follow the input through a generic function, a hidden dictionary and two changes of parameter order. The scheduler uses three helpers at the threshold on four processors, no helpers one element below it and no helpers when thread creation fails. A separate trace checks that cancellation before a recursive call drops an owner received from a channel.

Workers often learn the size of a job only after a receive. The [input analysis](computeinput.go) can use a private integer or the length of a private string or slice header at the start of a range, a unit counter or a direct call. It compares the input to the dispatch threshold divided by the per-iteration cost, rounded up. The comparison preserves signedness and avoids multiplying a runtime count. A failed comparison leaves the next dispatch opportunity on that path intact. The check reads no backing storage and evaluates no argument early.

Version 183 carries a fixed estimate and at most one input per function or method, counting the receiver first. Only unchanged parameters can supply an exported input. An intermediate caller can map the input back to a different parameter. The importer checks the position, type and cost before installing the summary. [Worker traces](computeinput_linux_amd64_test.go) cover method calls through two imports, both sides of the threshold, failed helper creation and shutdown while a received object remains live.

The [progress check](counter.go) accepts ascending and descending integer loops with a positive constant step, provided the post statement cannot wrap and the body cannot reset the counter. A strict comparison with a variable bound allows a unit step. This proof alone cannot justify removing an index check. A conventional zero-based counted loop can receive the same scheduling hint as an integer range.

When a compute thread cannot start, the scheduler keeps the job in order and runs it on the primary thread. The next request can retry immediately. Consecutive failures then skip 1, 3, 7 and eventually up to 255 opportunities per slot. A required descriptor operation always tries immediately. In a renderer run with every thread start denied, the kernel saw 8 failed attempts instead of 192. The [batch tests](parallel_linux_amd64_test.go) check eventual recovery and the number of attempts with partial and persistent failures.

The first large computation before communication can run in parallel at launch. The first one after a channel operation can queue another parallel dispatch, including once per received message inside a channel range. A scheduling point precedes argument evaluation and the creation of any new owners. The continuation retains its stack and existing allocations. If main exits before dispatch, generated cleanup drops those owners without starting the computation. A worker already on a helper thread continues directly.

[Scalar receives](receiveexpr.go) in unconditional arithmetic, parallel assignments, returns, printing, ordinary direct calls and sends to another channel are evaluated from left to right. Each receive has a separate cancellation exit. The compiler leaves short-circuit conditions to their existing branch checks and rejects lifting across a possible fault, an effectful call or an unsupported destination.

The [scheduler](../../../../runtime/ownership_handoff_linux_amd64.go) takes consecutive eligible workers in FIFO order up to the processor budget and runs the first itself. Each [helper](../../../../runtime/ownership_parallel_linux_amd64.go) has a stable M, TLS, g0 and system stack. Four slots live in static storage. A blocking descriptor call from main can borrow the first. Further slots are mapped individually so adding a thread cannot move an active stack or a kernel join word.

Only the scheduler touches the inventory and the separate list of jobs submitted to a batch. It skips any slot with an outstanding descriptor call, including a completed call awaiting collection. Each submitted slot records one G through acknowledgment until the scheduler consumes its result in submission order. The [mixed workload test](workerfile_linux_amd64_test.go) traces one helper across computation, a blocked read and another computation while a batch runs around the occupied slot.

If Linux refuses a launch, the scheduler stops extending the batch and preserves the dequeued worker for dispatch after the successful submissions. Main remains suspended through the join. Helpers can serve successive batches. When the last worker retires or the scheduler shuts down, it stops each overflow thread and waits for Linux to clear its thread ID before unmapping the slot. A failed clone leaves a mapping to release but no thread to join.

The [overlap test](fileio_linux_amd64_test.go) holds input back until eight computations report completion. It traces the reader and computing threads separately with processor budgets of one, two, three, four and eight. Failure to start the final helper must still allow the reader and the pending computation to finish.

Each helper has one atomic job word. The scheduler publishes a worker ID, and the helper resets the word to zero after switching back to its own g0. This transfers exclusive access to the worker and its guarded stack. Before sleeping, the peer marks the high bit of the current value. The publisher wakes it only when replacing a marked value. The kernel checks the marked word before sleeping, so an earlier publication cannot be missed. A reply can already carry the next wait bit before its reader observes it. The helper parks a worker before a channel operation reaches shared scheduler state. The scheduler waits for every acknowledgment, processes the batch in queue order and releases finished stacks. Shutdown uses a separate stop value and waits for Linux to clear each stopped thread ID before releasing its storage. A thread still in a descriptor call remains live until process exit.

[Native tests](parallel_linux_amd64_test.go) check the thread IDs across two batches and verify cleanup when the second computation is cancelled. The batch cases inject thread creation failures and check FIFO delivery and release of transferred pages with up to 260 workers. The generation test checks all mapping addresses and sizes at each join, including failed starts after exhausting the inline pool. [Linker tests](runqueue_linux_amd64_test.go) remove the wait, acknowledgment, shutdown, join and channel handoff independently and check rejection. Work stealing, parallel channel mutation, asynchronous preemption and general GOMAXPROCS control remain open.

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

A worker makes only one attempt. If the ring is busy, the operation would block, a sender or receiver is waiting, or a selector is registered on this channel, the worker yields. This applies to the first worker on the scheduler thread too. The scheduler joins every helper before it resumes the operation. This prevents a new transfer from bypassing a waiting goroutine. [Thread traces](parallelbuffer_linux_amd64_test.go) exercise both paths.

A parked [selection](../../../../runtime/ownership_select_linux_amd64.go) increments a counter on each participating channel, once per active case. Removing it subtracts the same counts, including repeated cases. The scheduler changes these counters only outside a parallel batch. A waiter on one channel therefore leaves unrelated rings available to helpers. Capacity is immutable after publication. Reading the length takes the same exclusive claim as a transfer, with a return to the scheduler on contention. The [independent queue model](../../../../runtime/ownership_waitq_linux_amd64_test.go) checks the counts and membership as selections enter and leave.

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

#### Cooperative loop scheduling

A nonblocking select can miss forever. A goroutine can also cycle messages through a buffered channel without parking. In a scheduled program the [compiler](stmt.go) inserts a poll at the start of each trip through a general `for` in main, a worker entry or a checked private helper when it cannot establish a bound or an existing scheduling point. The [final control-flow check](progress.go) follows every path back to the header after loop-variable rewriting. A continue that bypasses the poll invalidates this proof. The linker still rejects reachable helpers without a progress proof.

The [call graph](pollhelper.go) identifies helpers that can suspend. An unsupported reference prevents changing the calling convention of that function and propagates the restriction to its callees. From main and worker entries the compiler then finds loops that may require polling. Their callers use the [same cancellation result](cancellation.go) as a sleeping helper. The compiler decides whether a poll is needed after checking the loop body and post statement. A counter that wraps or a conditional slice advance may require polling even if the source resembles a bounded loop.

The [expression planner](canceloperand.go) uses the same evaluation order as arithmetic and bounds checks. It can separate suspending calls in scalar expressions, arguments, assignments, returns, sends, branch conditions and loop tests. The caller evaluates each call into private storage and checks cancellation before continuing. Logical operands keep their short-circuit branches. A loop evaluates its test after the initializer and after each completed post statement. A call through a function value, an unverified argument order or an unstable send destination still prevents this transformation.

The [counter analysis](counter.go) checks that each path to an integer update rules out overflow. Tests can appear on separate branches or in the loop condition. A fixed equality exit also works if a unit step approaches the same endpoint on every path, the initial value is known and no other assignment can change the counter. This proves progress alone. Indexing still needs an independent bounds proof.

A library can expose a checked function with its usual calling convention and retain its [typed source body](../noder/ownershippoll.go) for a scheduled application. The export pass starts with calls to `time.Sleep` and functions whose loops lack a progress proof. It follows direct callers through private helpers and intermediate packages. A private dependency that cannot cross the package boundary excludes its callers. A loop with a progress proof needs no extra body on its own.

A main package that launches goroutines can instantiate one local copy per eligible function, including an imported worker entry. The compiler checks the copy from the beginning, including argument aliases, writes, cleanup, suspension and caller result stores. An indirect dependency needs a checked declaration for the referenced source call. A missing body leaves the original call subject to the linker's progress and timer checks. Processes without launches use the library implementation directly.

This covers direct functions with scalar results or no results. The body cannot introduce a closure or launch, refer directly to package variables or require a generic dictionary. Calls through function values and deferred invocations do not qualify. The [import tests](pollhelper_test.go) include an aliased write, package state, nested expressions and a timer returning a named result.

The [helper tests](progress_linux_amd64_test.go) exercise both ways out of a suspension. Main and a worker exchange atomic signals from inside helpers and commit two scalar results on normal return. In the shutdown case three frames retain separate owners. Cancellation releases them in reverse order without executing user defers or continuing the interrupted assignment.

The [poll](../../../../runtime/ownership_parallel_linux_amd64.go) first finishes a parallel batch, if any. The scheduler requeues the goroutine once, behind its runnable peers. The queued goroutine retains its stack and owns no pending channel operation. At shutdown the scheduler resumes a cancelled worker directly into [checked cleanup](cancellation.go), without running user defers. [Tests](progress_linux_amd64_test.go) cover cancellation with live and moved owners, parallel dispatch, and missing or duplicated suspension calls.

A new worker starts with a zero poll budget. Its first poll yields.
Successful resumption grants the next 63 polls across all
callees and nested loops. Publishing a runnable peer clears the balance,
even if a channel operation completes without parking. The linker restricts
access to the scheduler, queue publisher, descriptor continuation and poll.
The [tests](progress_linux_amd64_test.go) count suspensions across calls
and after a wakeup, and check rejection of an unrelated writer.

A [descriptor continuation](../../../../runtime/ownership_filewait_linux_amd64.go)
can run on a borrowed processor or return through the runnable queue.
Both paths grant one interval because the worker already parked for I/O.
On the queued path the scheduler grants it only after removing the
completed worker from the queue. A retry after joining a compute batch
cannot inherit the interval. A sole borrower uses the processor's
counter. Concurrent borrowers use separate thread-local counters that expire
on return from dispatch. No compute job can spend this allowance. A new
system call needs a new loan before the worker can resume, so a pending
completion or a deadline recall stops renewal. The [trace
test](workerfile_linux_amd64_test.go) runs two blocked reads with one and
four processors. It verifies that 63 polls fit between writes and the
64th hands control back.

The [Mandelbrot renderer](testdata/mandelbrot/main.go) distributes rows to four workers that call a second package to compute pixel values. Each completed row transfers to main. Run `go build -ownership -o /tmp/mandelbrot .` from `testdata/mandelbrot` and redirect the executable's output to a PGM file. The test compares the entire image with ordinary Go. In a local Linux/amd64 comparison with 12 alternating runs per executable, median process time was 491 ms on 38a6afc8, 81 ms on f02d8d47 with the budget and 21 ms on stock Go 1.27.5. Repeating the comparison after proving the inner loop finite gave 75 ms on f02d8d47, 38 ms with the proof and 16 ms on stock Go. The nested work estimate lets this program use three helper threads. Two subsequent comparisons gave 38 and 40 ms on a25e4871, 19 and 28 ms with parallel dispatch, and 15 and 19 ms on stock Go. This measures one application including output through a pipe. The checked build still trails stock Go.

This is cooperative scheduling. Finite loops can still run until completion or a blocking operation. There is no latency bound or asynchronous preemption guarantee. [Selection](select.go) · [Tests](select_test.go)

A worker with sole send access can register `defer close(out)` on its immutable channel parameter. The [close check](drain.go) accepts a single direct registration in the function body. Main can register a close on a local shared handle once all other senders have joined. A possible early exit before a join makes an earlier registration unsafe. A deferred close can follow sends at execution time even when it precedes them in source order. [Tests](drain_test.go) cover repeated launches, reordered registration and competing closes.

Each shared channel has [one closer](drain.go). Main can close the channel itself or launch a local worker that takes over closing it. Every other worker that can send or needs a non-nil one-value pointer receive must finish before the close. Ordinarily the closer can run as soon as it launches. A verified wait at the start of its body can establish the required ordering inside the closer. Even if it defers the close, main loses the right to send as soon as it launches that worker.

The [control-flow check](closeflow.go) allows the closer to choose among several direct closes, including a close on a loop exit. Starting just before every send, unchecked pointer receive and direct close, it follows predecessors looking for a close of the same channel. A path back to the same close fails this check. A guarded receive or a discarded result can still observe closure. All required joins must precede the earliest top-level statement containing a close or the launch that transfers the right to close. The check permits a path with no close and gives no guarantee of communication progress. [Path tests](closeflow_test.go)

```go
package main

import "sync"

func finish(out chan<- int) {
	defer close(out)
	out <- 3
}

func main() {
	out := make(chan int, 3)
	out <- 1
	var writers sync.WaitGroup
	writers.Go(func() { out <- 2 })
	writers.Wait()
	go finish(out)
	for v := range out {
		println(v)
	}
}
```

This prints 1, 2 and 3 in order. Moving the wait below the launch would allow the closer to run before the second send. The compiler rejects that ordering, a second closer, a repeated closing launch and a send in a later select. A distinct channel can still be used. A guarded pointer receive or range can drain the closed channel. An unguarded receive that expects a non-nil owner cannot.

The [handoff tests](closehandoff_linux_amd64_test.go) follow a stream from main to a group of writers and a final producer. The [protocol fuzzer](closehandoff_internal_test.go) compares the compiler with a model of sends, receives, waits and launches. Opaque worker bodies retain every capability their parameter types allow.

For a group of senders, [check the join](channeljoin.go) before granting main the right to close. Each group phase has its own private channel. A worker signals completion after its final defer. The compiler checks which argument carries the signal, counts the actual launches, and verifies an unconditional receive for each of them. A bounded variable range must reuse the exact immutable count at the wait. Direct launches outside the group, a wait on another group, and a wait from an earlier phase cannot end the sender's access.

Main can drain an unbuffered stream while a separate goroutine waits for the producers.

```go
var wg sync.WaitGroup
out := make(chan int)
for i := range 4 {
    wg.Go(func() { out <- i })
}
go func() {
    wg.Wait()
    close(out)
}()
sum := 0
for v := range out {
    sum += v
}
```

The [waiter](waitgroup.go) must be a direct goroutine literal launched once in main. It can start with one or more consecutive calls to `Wait` on distinct local groups. Each group needs a known or bounded number of launches and a matching launch for every registration. The group cannot be reused or waited on elsewhere. A cancellation during any wait bypasses the remaining statements.

For example, when two groups send to the same output, `go func() { a.Wait(); b.Wait(); close(out) }()` can close the channel after both groups finish. The waits can occur in either order. Splitting the waits across two goroutines does not establish that either one has seen both groups finish.

A [delegated wait](waiter_linux_amd64_test.go) captures each variable range count by value. Each input must match its own immutable launch operand, even when several loops have the same upper bound. For example, after `if n < 0 || n > 129 { return }`, the loop above can use `for i := range n`. The waiter drains exactly the signals for this run, including zero when no workers start. The upper bound determines storage capacity only. An explicit `wg.Add(n)` also needs a nonnegative count.

Only the waiter observes completion. Launching it gives main no permission to close the channel or reuse worker storage. The [join check](channeljoin.go) matches each private signal to a parameter at every launch, then verifies the position, receiver and exact count of each wait loop before the first user operation. A producer outside these groups still needs a separate join before the waiter launches. [Tests](waiter_linux_amd64_test.go) cover concurrent drains, multiple groups, buffered transfers, cancellation and incorrect closes.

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

In `case p, ok := <-ch:`, the checker verifies the temporary receive and the assignment to the two user variables together. The first use in the selected arm follows the same rule as a standalone receive. A [separate check](selectaudit.go) on a registered pointer receive verifies the selected channel, destination, cancellation cleanup and assignment of the status from that same pointer. If close wins, no owner is acquired. A subsequent unchecked pointer receive still requires proof that the channel is open.

A [pointer range](pointerdrain_linux_amd64_test.go) declares a fresh owner for each successful receive. With `p, ok := <-c`, the [first statement in the block that uses either variable](optionalreceive.go) must be an if statement that tests the status. Other statements, including independent receives, can intervene. Cleanup starts at the receive, so returning before the test releases any delivered pointer. An if initializer can use the same test. Only the successful edge supplies an owner. Testing the Boolean again cannot restore an owner that has moved. To permit close, the checker inspects all users of the channel. An unchecked single-result pointer receive must precede the close in main or occur in a worker that main has already joined before closing. A worker that closes cannot establish that order with other receivers.

A test may continue with `ok && pred(p)` or `!ok || !pred(p)`. For both channel receives and map lookups, the [short-circuit check](logical.go) establishes that the predicate can run only on success. A false result of `ok && pred(p)` leaves the owner unavailable for reading, since the channel may have closed. The [guard tests](pointerdrain_linux_amd64_test.go) exercise closed channels, nested expressions and a failed predicate after delivery.

The compiler evaluates the guard for a failed operation. It allows negations, Boolean comparisons and a comparison of a map value with nil in either order. Every other operand must be skipped on failure. In `if !(ok && p.seq == i) || p.value != i+1`, failure skips both field reads and takes the first branch. Replacing the outer `||` with `&&` would evaluate the second field on failure. The [generated conditions](statusguard_internal_test.go) also check the order of the operands that remain on success.

The [reading stream](testdata/bench/loanstream/main.go) sends 32,768 objects. The consumer increments one field while a copy of a pointer borrows another. Even-numbered records take a shared read path and odd-numbered records take a write path. The [allocation check](pointercopy_linux_amd64_test.go) requires retirement in sequence with at most 16 records in the buffer and one at each endpoint.

Close preserves matched values, wakes blocked receivers and leaves buffered values in FIFO order. A receive on a closed, drained channel is ready and returns the zero value with a false status. The range loop exits before assigning that zero to the destination. A checked channel range requires a receive-only worker or a main receiver with a verified close. The body cannot send on the same channel. Every iteration must consume a message, park or exit. [Behavior tests](drain_test.go) · [Worker cleanup at close](drain_linux_amd64_test.go)

Main returning cancels suspended workers. A deadlock also cancels main. The runtime removes unmatched waiters, resumes each suspended exchange once into its cleanup branch, drains remaining channel owners and releases all stacks. A matched goroutine is already runnable. Queued workers that never started own no stack and execute no user code. Cancellation skips user defers. A deadlock prints the diagnostic and exits with status 2. The checked runtime omits the usual goroutine stack dump. [Runtime protocol](../../../../runtime/ownership_handoff_linux_amd64.go) · [Lifetime tests](multiworker_linux_amd64_test.go)

The Rust standard library separates [rendezvous](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/library/std/src/sync/mpmc/zero.rs) from [buffered delivery](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/library/std/src/sync/mpmc/array.rs). Both designs have a precise point at which responsibility for a value changes hands. Here the checked runtime can perform that move while the peer is parked, using Go’s existing wait queues.

The linker checks the worker call graph, including separately compiled packages. Main and workers can retain independent heap allocations and local borrows across word exchanges, selects and checked child launches. The [frame verifier](frameexchange.go) distinguishes handles bound by main from channel parameters passed to workers. It checks that the runtime entry matches the caller and that cancellation immediately releases the live owners and returns. The [lifetime test](worker_slice_linux_amd64_test.go) tracks buffers held by three generations of goroutines across a select, timer and loop poll.

A private helper can suspend at a sleep or loop poll and propagate shutdown through each intervening frame. The linker verifies the entry used at each call site and checks for missing cancellation paths. A loop must have a progress proof, which may establish a finite bound or a scheduling point. A long finite computation can delay a runnable peer. The linker independently checks the stack bound for both trampolines and verifies the direct calls that publish and enter the worker.

Rust records locals live at suspension and elaborates drops when a coroutine is destroyed. The checked Go worker already retains its stack at each exchange, so its cancellation branch can reuse the same conditional drops as a lexical scope exit. Native tests trace the order and addresses of mapped releases and inspect both allocator bitmaps at process exit. [Heap cleanup tests](worker_cleanup_linux_amd64_test.go) [Linker checks](../../../link/internal/ld/ownership.go) · [Rust coroutine layout](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_transform/src/coroutine/layout.rs) · [Rust coroutine drop](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/compiler/rustc_mir_transform/src/coroutine/drop.rs)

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

The [compiler](packet.go) checks every sender, worker launch and receiver before changing a type. A record channel must have a single checked factory for a named record with one fixed slice allocation and otherwise scalar fields. The factory can [initialize scalar fields](recordfields.go) from arguments, including across packages. The initial backing array travels inside the record. One owned pointer therefore accounts for the record and its data during queuing, delivery and cancellation.

```go
p := frame.New(i, i == count-1)
data := p.Data
binary.LittleEndian.PutUint16(data, uint16(i))
select {
case a <- p:
case b <- p:
}
```

A sender can lend the data to a synchronous call, copy or clear elements, or iterate over them. A local view borrows the array through its capacity, even when the length is zero. Writing a disjoint scalar field is still possible. The [borrow check](joinloan.go) and [independent audit](joinloanaudit.go) both require the last use of the view to precede a transfer. A send in either arm of the [example](testdata/bench/packetselect/main.go) consumes the same owner exactly once.

Main and private workers can [receive](packetreceive.go) into a fresh local in a range, a direct receive or a select. For a single-result receive the channel protocol must rule out a closed channel. For a two-result receive, use the record inside `if ok` or after `if !ok` exits the current path. Only a successful receive creates the array view. The compiler verifies the owner, field, length and capacity against the factory. Growth acquires separate backing storage. Cleanup releases that storage before the enclosing record.

[Release traces](packet_linux_amd64_test.go) cover queued records, cancellation after growth and recovery during construction. [Selection tests](packetreceive_linux_amd64_test.go) exercise closure, conflicting views and a worker blocked after receiving. [Verifier tests](packet_test.go) change the receiver, field and allocation facts independently. Retaining a live alias across a send, mixing factories and passing a worker as a function value remain unsupported.

### Forwarding slices and records

A channel can carry an unnamed slice made with constant length and positive constant capacity. All sends must agree on the element type and both dimensions. The [slice representation](packetslice.go) places the scalar array in a single owned allocation. The runtime already knows how to reclaim that allocation while it is queued or held by a parked sender. A zero length preserves a non-nil header and access to the original capacity.

```go
func advance(in <-chan []uint64, out chan<- []uint64) {
	defer close(out)
	for s := range in {
		s[0]++
		s[1]++
		out <- s
	}
}
```

The [digest comparison](testdata/compat/digest.go) forwards 1,024 buffers after computing xxhash.Sum64. The [progress proof](induction.go) permits a positive cut such as `b = b[32:len(b):len(b)]` at the end of a worker loop when its length test covers the cut. No other write to the parameter or jump around the cut is allowed. The [tests](advance_test.go) distinguish this case from a post statement, which still runs on continue.

A worker can use a [private fixed-size buffer](packetslice.go) too large for the stack. The compiler gives the array its own owner and lends the local slice header a view. The declaration must bind a new local of an unnamed slice type with scalar elements, a constant length and a constant capacity. The backing array survives suspension and is released at scope exit or cancellation. [Allocation tests](ledger_linux_amd64_test.go) check reuse, including the first and last bytes, and a blocked sender holding one private array and one pending send.

A [slice field](packet_linux_amd64_test.go) can move out of a local record. The compiler first recognizes channels that carry whole records, then splits local records into independent fields before checking slice channels. A send moves exactly one backing array. Reading its length, sending it again or retaining a view across the send is invalid. An [example with two channels](testdata/compat/packets.go) imports a constructor, sends each of its two buffers separately and forwards the processed buffers after hashing them with xxhash.

The [pipeline](testdata/bench/forwardpipe/main.go) launches this worker twice, connecting three queues. Its producer always makes slices with length two and capacity four. [Layout inference](packetroute.go) follows launches and transfers from a known allocation. Every send and every call site must independently match the proposed layout. Launch order does not affect the proof.

On the fixed-layout path a forwarder may modify the elements. Its slice header must still refer to the original array at transfer, and every borrow must end before that transfer. The final receiver can append and take responsibility for separate storage on growth. The same distinction applies to records. A failed loan check cannot grant final-receiver access. [Rejection tests](packetslice_linux_amd64_test.go) cover later reads and writes, competing sends, retained aliases and premature closure. The [shutdown test](ledger_linux_amd64_test.go) varies both queue capacities from zero to two and checks which payloads reached the forwarder before cancellation.

### Sending variable-length slices

A [slice channel](slicemessage.go) can move an exclusive local allocation
between scheduler frames when the elements contain no pointers. The
sender gives up the backing array and every view into it. A receiver
can read, grow or forward the slice. A direct receive, comma-ok declaration or
channel range acquires a fresh owner. [Receive lowering](slicereceive.go)
makes each iteration a separate scope. Breaking or continuing releases
the current message. A discarded message is released at the receive.

A receive can also [replace a local](slicestore_linux_amd64_test.go).
For `buf, ok = <-in`, the receiver holds the incoming allocation and
status privately until the cancellation check succeeds. It then replaces
the old buffer and publishes the status. On a closed, drained channel
the new buffer is nil and the status is false. A losing select arm
changes neither local. In a [short declaration](optionalreceive.go)
either result can reuse an independent local in the same block. A new
name shadows an outer variable. Only the declarations actually present
in the statement start a new lifetime. The status may also be discarded.

A [select](sliceselect_linux_amd64_test.go) can send a named owner or
a fresh value and receive into a new or existing local, with an optional
status. The same owner may
appear in several cases. Only the winning send consumes it. A default
case never parks. If a blocking select must wait, each slice send
borrows its array through a separate 40-byte descriptor. A match moves
the winning descriptor to the receiver. On resumption or cancellation
the scheduler frees the losing descriptors. The sender retains their
arrays unless another case transferred the same owner.

The [runtime](../../../../runtime/ownership_slicemsg_linux_amd64.go) moves
the array without copying its elements. Each send allocates a 40-byte
descriptor on linux/amd64. It carries the visible header and the original
allocation base and size, including any private growth reserve.
A nil slice has a descriptor too. A closed, empty channel has none.
The fixed-layout packet path avoids this extra allocation when every
sender agrees on both dimensions and each receiver has a verified
[binding site](packetreceive.go) for the array view. A mismatch, a
reassigned header or a receive outside those sites requires descriptors
for the entire connected pipeline. This includes other callers of a
shared worker and every forwarding edge. Forwarding a nil result after
closure is a [successful send](slicemessage_linux_amd64_test.go). The
downstream receiver can distinguish that message from closure of its
own channel.

The [operand pass](sendoperand.go) gives each fresh array, checked
factory result, nil slice or received message a private owner slot.
For `case out <- <-in`, the input receive takes place on entry to the
select, even if another arm wins. The compiler stages operands in
source order. Cancellation during a later receive releases earlier
values. An array borrowed from a caller cannot supply a fresh slot.

A [synchronous channel helper](channelcall.go) shares its caller's
scheduler entry. The compiler expands private, nonrecursive calls in
the main package before checking channel transfers and close permissions.
Each call evaluates scalar arguments once, binds distinct stable channel
handles and gets fresh locals in the caller's frame. Cancellation then
uses the same cleanup records as an ordinary block. The expansion budget
is eight times the original scheduler bodies' combined IR node count.
[Tests](channelcall_linux_amd64_test.go) cover nested calls, early exits,
panic, cancellation and conflicting access.

The [stream multiplexer](testdata/streammux/main.go) reads standard
input and descriptor 3 concurrently. The first available chunk can
reach standard output while the other input is idle. After one input
closes, a range loop drains the other. Its [integration test](streammux_linux_amd64_test.go)
reconstructs both binary streams and checks peak live allocation
size against the space for eight 32 KiB buffers.

The [number command](testdata/number/main.go) sends `chunks <- b[:n]`
after a successful read. The compiler checks that the count belongs to
this buffer on every incoming path. The prefix keeps the base and full
capacity, so sending it transfers the whole allocation. An intervening
truncation invalidates the count proof. The same count can supply
both bounds in `b[:n:n]`.

A receiver may inspect the capacity of an unchanged slice header when
the [channel analysis](messagecap.go) accounts for every use of a fresh
handle and proves that every producer preserves capacity. It follows
the handle into local workers and checks ordinary makes, full slices
and checked results through immutable header copies. A producer that
can change the growth policy invalidates this proof for the whole
channel. The [tests](slicemessage_linux_amd64_test.go) include several
senders and a forwarded handle.

For a [slice window](sliceprojection.go) such as `b[1:4:4]`, each
operand saves its own header before the select probes readiness.
The winner consumes the whole allocation. A lost offer leaves the
original header untouched. On receipt, growth uses the visible
elements and releases the original base. Forwarding, cancellation
and queue destruction preserve that distinction. The [tests](sliceprojection_linux_amd64_test.go)
also cover a zero-capacity window and an overlapping append.
Rebuild checked archives made before v167.

A sender can choose between channels in different arms of an `if` or
`switch`. [Liveness analysis](flow.go) follows each use back to its
acquisition and rejects a transfer on any intervening path, including
a loop backedge. The [view audit](frameview.go) also invalidates loans
on the path that sends the array. An arm that keeps the array retains
its normal cleanup obligation.

Before parking, the sender clears its own cleanup record. A matched
receiver installs the record before checking cancellation. An unmatched
sender recovers its record on cancellation. Queue destruction releases
unread arrays and descriptors. The [tests](slicemessage_linux_amd64_test.go)
trace these transfers and compare the output of [streamcmp](testdata/streamcmp/main.go)
with ordinary Go while both input pipes are active.

The [comm command](testdata/comm/main.go) merges two independently
readable, bytewise-sorted inputs. To compare files, build the example
and pass the second file on descriptor 3.

```sh
go build -ownership -o /tmp/comm ./testdata/comm
/tmp/comm <left 3<right
```

Each reader transfers complete lines through an eight-slot channel.
The consumer calls `bytes.Compare` on the two current lines, then
replaces one or both by receiving into the same locals. A nil slice
with a successful receive represents an empty line. A failed receive
ends that input. The command assumes sorted input and omits command-line
options and sort checking. Independent streams are important because
a full queue can block its producer until the other stream advances.

The [integration test](comm_linux_amd64_test.go) checks duplicate
counts, binary lines, partial final records, draining either side and
cleanup after descriptor errors. Live storage depends on the largest
records in flight, the queue capacities and the I/O buffers. It need
not grow with the total number of lines.

### Transferring a heap owner over a channel

The [operand pass](sendoperand.go) gives direct sends such as `ch <- new(42)` a private owner slot. It also handles nonempty pointer-free composite literals and checked factories. In a select, all send values are evaluated before probing readiness. A send that wins transfers its slot. The other slots are released when control leaves the select, including default, break, return, panic and cancellation. Receive destinations stay on the selected path. The [tests](pointerselect_linux_amd64_test.go) cover mixed scalar and pointer evaluation order, duplicate channels and a worker cancelled immediately after a match.

A shared `chan *T` can transfer a named owner. For `p := new(T); c <- p`, the compiler follows the send back to the allocation and places it on the ownership heap. This also works through local moves and checked pointer relays. A factory result or an owner received on the channel can be sent the same way. A receiver can declare a fresh name with `q := <-c`, replace a live owner or refill a moved slot with `p = <-c`. In `case p = <-c:`, the assignment runs only if that case wins. The sender relinquishes its name at `c <- p`. Using it again or sending it while a deferred call retains a borrow is a compile-time error. The pointee must have positive size and contain no pointers. The send operand identifies the local slot that takes the payload back on cancellation. The checker rejects borrowed addresses and nil. [Compiler checking](handoff.go) · [Native transfer tests](pointer_channel_linux_amd64_test.go)

An ignored receive transfers ownership too. For `<-c`, `_ = <-c`, `_, ok := <-c` and `for range c`, the compiler uses a private temporary until it can distinguish cancellation, delivery and close. The [verifier](discardreceive.go) checks the slot, cancellation branch, status and guarded releases. A matched value is released before entering a range or select body. A closed empty channel contributes no owner. [Syscall traces](pointerdrain_linux_amd64_test.go) check the order of releases and the disposition of any unconsumed tail.

A suspended operation keeps an undelivered object in the waiting goroutine's mailbox. Taking a payload clears that slot. If main returns while the worker is suspended, the exchange returns any still-owned payload to the worker's local variable before the compiler-generated cleanup runs. This covers both a send that never matched and a receive that matched just before shutdown. Deadlock and process-fatal exits terminate the process. [Runtime](../../../../runtime/ownership_handoff_linux_amd64.go) · [Rust zero-capacity channel](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/library/std/src/sync/mpmc/zero.rs)

In a [pointer select](pointerselect_linux_amd64_test.go), cases can offer the same local owner on multiple channels. The offer borrows the payload while the sender is parked. Claiming a case unlinks the registration and clears every borrowed pointer before waking the selected goroutine. Only the winner transfers ownership. A matched worker cancelled before resumption completes the transfer into or out of its drop slot before taking the cleanup exit. It never executes the user case. The [lowering audit](selectaudit.go) checks that registration, selection, transfer and cancellation agree. The [queue model](../../../../runtime/ownership_waitq_linux_amd64_test.go) checks competing scalar and pointer offers, including the highest case bit. The order of claiming and waking follows the same principle as Rust’s [channel waker](https://github.com/rust-lang/rust/blob/26ea3e3a208cb505e3e070165ac6ce744dbd37b5/library/std/src/sync/mpmc/waker.rs).

A [loop-carried owner](loopowner_test.go) is live on first entry, on every continue and at the end of each iteration. A break contributes to the join after the loop. A path that breaks with an empty slot prevents reads after the loop. The zero-iteration path cannot supply an owner first acquired inside the loop. While receiving into a slot after a conditional move, cancellation can own both the incoming object and the old object. The [transfer audit](selectaudit.go) checks the incoming slot, and a [scope check](cleanupaudit.go) walks each generated cleanup sequence in reverse to match the outstanding owners. A range borrow prevents replacement. A deferred pointer argument can keep the earlier generation alive in a separate slot until the call runs.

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

### Holding a buffer during a channel operation

The [histogram worker](testdata/bench/framehist/main.go) acquires a fresh slice from a factory, receives sixteen bytes, sends a count and releases the slice before the next batch. Its word channels carry no addresses. The worker retains the entire backing allocation through each exchange, even if the scheduler parks it. A worker can also allocate a buffer of checked dynamic length. Sending an interior pointer or keeping a view beyond a growth operation is rejected.

The [exchange audit](frameexchange.go) distinguishes a closed receive from cancellation. A closed receive continues with the zero value and false status. Cancellation releases the live owners and returns before writing either destination. When both results name one variable, an ordinary receive still commits both stores in order.

The [select audit](framewait.go) checks the contiguous registration list, directions, indices and payloads. A slice offer must name the same channel, owner and storage as its winning send. The audit checks every label and the first transfer in each slice arm before allowing user code to run. Only an empty readiness mask permits a wait. Both paths must deliver the case number to the same temporary. The [frame audit](fixedaudit.go) independently follows the cancellation edge to check each release. [Native traces](worker_slice_linux_amd64_test.go) cover cancellation while waiting and after matching but before resumption. A [hash worker](testdata/compat/selecthash.go) retains its buffers across both receive and send selection.

A single selection can combine word channels and [owned slices](#sending-variable-length-slices). The compiler rejects a read through any alias after a possible transfer.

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

The guard establishes presence before the first scalar read. A nil test also works. A loan cannot be captured, retained or moved out. Reading the table length is always allowed. The exclusive pointer permits scalar field and element updates.

A [constant key](entrykey.go) can distinguish two entries in the same table. The keys must be unequal after conversion to the map's integer, Boolean or string key type. The compiler can then permit a second lookup, deletion or assignment at the other key while a loan is live. An unknown key, an equal key or a clear still conflicts with a live loan.

A local key can stand for a constant, including through copies. The [reassignment analysis](../ir/reassignment.go) follows each definition back to a literal of the key type. Taking the address of a binding or assigning to it again anywhere in the function prevents that proof, even if the assignment is inside a closure. Range variables have no fixed key. The compiler keeps the original assignments and their evaluation order.

```go
if p, ok := m[1]; ok {
    m[2] = new(5)
    if q := m[2]; q != nil {
        *p += *q
    }
}
```

Inserting another key can move the slots. A pointer into an inline slot would then dangle. The [forward audit](entryaudit.go) first tries the existing representation. If the proof succeeds only with a stable address, the compiler requests a pin for that exact lookup. It checks the source key before ordering converts it and checks the lookup and table again during [lowering](../walk/ownershipmap.go). A missing key still returns nil. For a present key the [runtime](../../../../runtime/ownership_pointermap_linux_amd64.go) copies the inline payload into a separate allocation once. The table owns it until replacement, deletion, clear or scope exit. This costs one extra allocation per promoted value. Existing external payloads already have stable addresses. [Allocation tests](ledger_linux_amd64_test.go) check that a loan ending before a store needs no promotion and successive pins reuse the allocation.

A guarded lookup or range iteration can lend its entry to an immediate call. For example, `add(v, 1)` can update the value through a checked pointer parameter. A helper that reads both arguments can accept `sum(v, v)`. If either argument may write overlapping storage, the [call checker](effects.go) rejects the alias. The compiler checks the exact target and each argument position again after lowering, including a method receiver. Results must be pointer-free. Calls that return the loan, retain it as a map key or pass it to a deferred call or goroutine are unsupported. [Call tests](pointermap_test.go) cover forwarding and imported methods.

The [flow graph](flow.go) checks the last projection on each path, including loop backedges and switch fallthrough. A single replacement or deletion can use the old value while evaluating its operands. For example, a guarded lookup may end in `m[k] = cell(*p + 1)` if `cell` returns a fresh pointer and the old `p` cannot be used again. Parallel assignments do not get this exception. After lowering, the [forward audit](entryaudit.go) follows the edge a missing key would take at the first test. Every path from that edge or a conflicting table access to a projection must cross a fresh binding. The audit also checks that no intervening statement reads or changes the results before the test. [Tests of the lowered graph](entryaudit_internal_test.go) change the branch direction, status and placement of reads independently of the source checks.

The guard can follow a separate lookup in the same block. The lookup evaluates the key once, at the original statement. Intervening statements may change the key variable, read `len(m)` or access a provably distinct entry. Neither result can be read, overwritten or captured before the guard. A delayed test requires fresh local bindings.

```go
p, ok := m[k]
k++
if ok {
	println(*p) // the entry for the previous key
}
clear(m)
```

If neither result is used after the guard, the entry borrow can end at the join. The next statement can then delete, clear or replace entries. If the guard exits on a missing key with return, break or continue, the remaining statements can instead use the entry on the successful path. The guard may be inverted, including a condition such as `!ok || *p < 0` where the pointer is available in the else arm. The [runtime](../../../../runtime/ownership_pointermap_linux_amd64.go) uses the scalar index to find a numbered payload slot. Payloads up to one machine word initially move into that slot because their pointer identity cannot be observed. Larger values stay in their original allocations. Deletion recycles a slot. Clear and scope exit release occupied slots and both storage arrays.

[Compiler tests](pointermap_test.go) cover missing keys, invalid transfers, short-circuit order, reuse and growth. [Native tests](pointermap_linux_amd64_test.go) trace releases on replacement, recovery, a failed acquisition and worker cancellation. A separate test processes 192 MiB of payloads under a 32 MiB address-space limit. The [runtime fuzzer](../../../../runtime/ownership_pointermap_linux_amd64_test.go) compares values against ordinary maps and checks the free list, external pointer identities and pool occupancy.

The [benchmark](testdata/bench/pointermap/main.go) performs 65,536 updates across 256 integer keys and checks each remaining value before deletion. In [51 alternating runs](testdata/bench/results/linux-amd64-v7-pointermap.json) pinned to one CPU, median elapsed time was 2.04 ms checked and 2.67 ms ordinary. The p95 was 2.70 ms versus 4.52 ms. An earlier run had a higher checked p95, so these short runs do not establish a general tail latency improvement. Median sampled high-water RSS was 64 KiB versus 2,108 KiB. Sampling can miss the peak in short-lived processes. These measurements include process startup and cover a one-word payload. Larger objects can exhaust the small-object pool and require individual mappings.

### String-key maps

A local map can store literal keys, dynamic strings, named strings and substrings. The compiler can retain the bytes of a literal or a direct indexed read from a checked [package table](texttable.go), including `os.Args`. It checks the actual operand after expression ordering. A local string or a parameter has no such guarantee. Every other nonempty key is copied on first insertion. A subsequent assignment to an equal key reuses the first key's storage. Lookup and deletion only borrow the argument. Empty keys retain no pointer. This allows a key to survive the scope of the original bytes, including a substring whose source allocation has been released. Values can be scalars or empty structs. Pointer values follow the [entry lifetime rules](#maps-of-owners).

The sign of the entry length distinguishes a private copy from program-lifetime storage without changing the entry width. A negative length records an owned copy. Growth and probe-chain repair move the entire entry, transferring its obligation. Deletion frees the removed key before closing the gap. Clearing releases all remaining copies. [Lifetime tests](stringkey_linux_amd64_test.go) trace the original and copied keys across overwrite, deletion, recovery and worker cancellation. The frontend preserves explicit block boundaries in checked mode so that an inner local ends at its closing brace. [Bounds](extent.go) inferred from an early exit in a nested block expire there as well.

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

### Borrowed pointer keys

A [local map](mapkey.go) can use an unmodified pointer parameter or nil as a key. For example, this function returns one when both arguments identify the same object and two when they are distinct.

```go
func count(a, b *int) int {
	seen := map[*int]struct{}{a: {}, b: {}}
	return len(seen)
}
```

The map dies before the caller can release either object. A key confers no right to read, change or free that object. The table stores the entire address for equality, including zero for nil. Existing [escape analysis](../escape/assign.go) still requires addresses used by a store to remain stable. A caller that would need an unsupported heap allocation is rejected. The [lowering pass](../walk/ownershipintmap.go) rechecks the original binding underneath the conversion introduced by ordering. It never converts an integer back to a pointer.

A map can retain a local pointer when its owner outlives the map. For example, the change to the value stored at `p` leaves its identity intact.

```go
func local() int {
	p := new(int)
	seen := map[*int]int{p: 42}
	*p = 1
	return seen[p]
}
```

The [storage pass](keyaddress.go) follows direct calls and imported escape information to place a named allocation on the ownership heap when it needs a stable address. A checked factory returning a fresh pointer can also supply the owner. The [lifetime check](mapkeyaudit.go) verifies that the table and its keys are live at each access. It checks release order across branches, loop edges and exits, then repeats the check after ordering. The checker rejects moved or reassigned owners.

A key may have a shorter lifetime than its table. For example, the next iteration can safely reuse the address of `p` here.

```go
func sum(n int) int {
	m := make(map[*int]int)
	total := 0
	for i := 0; i < n; i++ {
		p := new(int)
		m[p] = i
		total += m[p]
		delete(m, p)
	}
	return total
}
```

The [removal check](keyremoval.go) walks back from every release of `p`. Each path to a possible insertion must first cross a deletion of that key from the same table or a clear of the table. A later insertion creates a new obligation. A return, panic or loop exit that can bypass removal makes the store invalid. A lookup alone never extends the lifetime. See the [local key examples](mapkeylocal_test.go), [cleanup tests](mapkeyaudit_test.go) and [iteration tests](keyremoval_test.go).

The same proof applies when a helper inserts a fresh local key in a [borrowed table](keyborrow_test.go). The caller keeps the table live across the call. The helper must remove its local key on every path to release, including any [exceptional exit](keyborrow_linux_amd64_test.go). It may clear the table explicitly, with the usual observable effects on the caller's other entries. The compiler never inserts a deletion or clear to make a borrow safe.

A function can also borrow a table while owning a slice. The [frame audit](containers.go) distinguishes borrowed and nil tables from local storage. The [key check](frame.go) requires the same table, pointer and operation recorded for the loan. A lookup cannot authorize a later insertion.

```go
func count(m map[*int]int, n int) int {
	p := new(int)
	m[p]++
	v := m[p]
	delete(m, p)
	b := make([]byte, n)
	return v + len(b)
}
```

The compiler gives this key a stable address. The [allocation check](frame.go) verifies the exact typed allocator and byte count. A checked factory returning a fresh owner also works. The caller must handle an invalid size. Moving the deletion below `make` would let a failed allocation bypass it and leave the caller with a dangling key. [Tests](framemap_test.go) check the caller's other entries and the timing of reads around calls. [Native traces](framemap_linux_amd64_test.go) check release on both exits.

The pointee must have positive size and contain no pointers. The value must fit the copyable map representation. Range can count entries and copy values. It cannot materialize pointer keys. The owner can delete entries or clear the table, including with a loop that only deletes every key.

A direct call can borrow the table across packages. The compiler tracks which inputs each table can retain. For example, the table below can retain `key`. It copies the value at `delta`, so `delta` may point to a temporary local in the caller.

```go
func add(m map[*int]int, key, delta *int) {
	m[key] += *delta
}
```

The [effect analysis](keyeffect.go) follows each stored key through forwarding calls, including permutations of the arguments. At the function that owns the table, the key must be nil, an unmodified pointer parameter or a verified local owner. A helper that stores a key and deletes it before returning still reports the store. Looking up or deleting a key needs the address only for that operation. For example, a loop can query an older map with a new local pointer on each iteration, even when the map belongs to a caller. An update such as `m[p]++` can insert a missing key and therefore counts as a store. Reading, clearing and inserting nil introduce no lifetime dependency on a pointer argument.

Each [writer summary](keysummary.go) lists the arguments that a map may retain. A reader needs only its read-only bit. The importer checks the indices, types and access modes. After ordering, [map lowering](../walk/ownershipmap.go) checks stores and calls against the recorded effects. A deferred writer sees the same table and pointer value at registration and replay. Both remain live through the call, including during panic recovery. A table that outlives its owner or is shared between workers still requires a separate lifetime proof.

[Behavior and rejection tests](mapkey_test.go) cover aliasing, growth, deletion and forwarding. [Native tests](keyeffect_linux_amd64_test.go) check deferred writes, stale callers and malformed archives. [Verifier tests](keyeffect_internal_test.go) compare inferred key dependencies with graph reachability and check that ordering preserves them.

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

For pointer elements, each send transfers a live owner to a fresh compiler temporary. The original name becomes unusable. A receive moves the oldest pending temporary into a new or existing local owner. Closing a queue leaves its entries intact. Unreceived entries remain in the scope’s cleanup list, including during worker cancellation. A discarded receive retires the oldest owner before the next statement. An empty closed queue yields false for `_, ok := <-q`. Receiving a named owner from an empty queue, sending a borrow or reusing a moved pointer is rejected. [Ownership transfer tests](pointer_channel_linux_amd64_test.go)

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
