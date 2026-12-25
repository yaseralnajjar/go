// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ld

import (
	"cmd/internal/objabi"
	"cmd/link/internal/loader"
	"cmd/link/internal/sym"
	"encoding/binary"
	"strings"
)

// A direct-entry program can link the dormant scheduler branch in
// either file suspension point. Only the scheduler enables that branch.
// Apply the same private call checks to Park and gogo on every entry.
func (ctxt *Link) ownershipCanPark() bool {
	if ownershipUserStacks() {
		return true
	}
	for _, name := range [...]string{"runtime.ownershipWaitFile", "runtime.ownershipEndFile"} {
		s := ctxt.loader.Lookup(name, sym.SymVerABIInternal)
		if s != 0 && ctxt.loader.AttrReachable(s) {
			return true
		}
	}
	return false
}

// ownershipPaths checks direct calls to private runtime operations in
// relocation order. Each reachable caller must consume its whole list.
type ownershipPaths struct {
	ldr     *loader.Loader
	kind    string
	private map[loader.Sym]bool
	shared  map[[2]loader.Sym]bool
	calls   map[loader.Sym][]loader.Sym
}

func (ctxt *Link) ownershipPaths(kind string) ownershipPaths {
	return ownershipPaths{
		ldr: ctxt.loader, kind: kind,
		private: make(map[loader.Sym]bool),
		shared:  make(map[[2]loader.Sym]bool),
		calls:   make(map[loader.Sym][]loader.Sym),
	}
}

func (p ownershipPaths) add(caller string, targets ...string) {
	p.record(caller, true, targets...)
}

// Shared runtime operations can have unrelated callers. Check every
// occurrence in this wrapper, including duplicates after its last call.
func (p ownershipPaths) share(caller string, targets ...string) {
	p.record(caller, false, targets...)
}

func (p ownershipPaths) tracks(from, to loader.Sym) bool {
	return p.private[to] || p.shared[[2]loader.Sym{from, to}]
}

func (p ownershipPaths) record(caller string, private bool, targets ...string) {
	ldr := p.ldr
	fn := ldr.Lookup(caller, sym.SymVerABIInternal)
	for _, name := range targets {
		abi := sym.SymVerABIInternal
		switch name {
		case "runtime.exit", "runtime.rt_sigaction", "runtime.sched_getaffinity", "internal/cpu.cpuid", "internal/cpu.xgetbv", "internal/cpu.getGOAMD64level":
			abi = sym.SymVerABI0
		}
		target := ldr.Lookup(name, abi)
		if target != 0 && private {
			p.private[target] = true
		}
		if fn != 0 && ldr.AttrReachable(fn) {
			if target == 0 {
				Exitf("ownership: missing %s operation %s in %s", p.kind, name, caller)
			}
			if !private {
				p.shared[[2]loader.Sym{fn, target}] = true
			}
			p.calls[fn] = append(p.calls[fn], target)
		}
	}
}

func (p ownershipPaths) finish() {
	for fn, remaining := range p.calls {
		if len(remaining) > 0 {
			Exitf("ownership: missing %s operation %s in %s", p.kind, p.ldr.SymName(remaining[0]), p.ldr.SymName(fn))
		}
	}
}

// Recognize only the runtime entry for a declared syscall. The path
// audit below checks who can call each one.
func ownershipFileEntry(name string) *objabi.OwnershipFD {
	symbol, ok := strings.CutPrefix(name, "runtime.")
	if !ok {
		return nil
	}
	return objabi.OwnershipFDEntry(symbol)
}

// Keep the nonblocking set in sync with the Linux/amd64 syscall
// generator. Readiness waits decide at run time from their timeout.
// Every other operation must park before entering the kernel.
func ownershipFileStart(op string) string {
	switch op {
	case "Recv", "Send", "Getpgid", "Getrusage", "Getrlimit", "Setrlimit", "Sysinfo", "Uname", "EpollCreate1", "EpollCtl", "Pipe2", "Socket", "Socketpair", "Getpeername", "Getsockname":
		return "runtime.ownershipImmediateFile"
	case "EpollWait", "Select":
		return "runtime.ownershipWaitPoll"
	}
	return "runtime.ownershipWaitFile"
}

// Check the exact sequence of file runtime calls in each reachable
// wrapper. The raw operations must follow the wait and pass through the
// result check. Main and workers share these same checked wrappers.
func (ctxt *Link) ownershipFilePaths() ownershipPaths {
	p := ctxt.ownershipPaths("file")
	for _, fd := range objabi.OwnershipFDs {
		op := fd.Op
		wrapper := "runtime." + fd.Runtime()
		p.add(fd.Package()+"."+fd.Name, wrapper)
		if fd.Result == objabi.FDRawInt {
			continue
		}
		if op == "Open" {
			p.share(wrapper, "runtime.ownershipAlloc", "runtime.memmove")
		}
		if op == "EpollWait" || op == "Select" {
			p.add(wrapper, "runtime.ownershipPollSlot")
		}
		if op == "Select" {
			p.add(wrapper, "runtime.ownershipPollMasks", "runtime.ownershipCopySets")
		}
		p.add(wrapper, ownershipFileStart(op))
		switch op {
		case "Write", "Sendfile", "Splice", "Tee":
			p.add(wrapper, "runtime.ownershipIgnorePipe")
		}
		p.add(wrapper, "runtime.ownershipSys"+op)
		if op == "Select" {
			p.add(wrapper, "runtime.ownershipCopySets")
		}
		p.add(wrapper, "runtime.ownershipEndFile")
		if op == "Open" {
			p.share(wrapper, "runtime.ownershipFree")
		}
		p.add(wrapper, "runtime.ownershipFileResult")
		if fd.Result == objabi.FDSocketInfo || fd.Result == objabi.FDAddress {
			p.add(wrapper, "runtime.ownershipSocketAddress")
		}
	}
	p.add("syscall.Exit", "runtime.exit")
	p.add("runtime.ownershipInitArgs", "runtime.ownershipSysFcntl")
	p.add("internal/poll.standardPollable", "runtime.ownershipStandardPollable")
	p.add("internal/poll.pollTicket", "runtime.ownershipPollTicket")
	p.add("internal/poll.pollWait", "runtime.ownershipPollWait")
	p.add("internal/poll.pollNotify", "runtime.ownershipPollNotify")
	p.add("runtime.ownershipPollWait", "runtime.ownershipPollMode", "runtime.ownershipSysPpoll", "runtime.ownershipPollSlot", "runtime.ownershipImmediateFile", "runtime.ownershipEndFile")
	p.add("runtime.ownershipPollNotify", "runtime.ownershipPollSlot", "runtime.ownershipPollMode", "runtime.ownershipImmediateFile", "runtime.ownershipEndFile")
	p.add("runtime.ownershipSchedule", "runtime.ownershipPollFiles", "runtime.ownershipPollSlot", "runtime.ownershipPollSubmit")
	p.add("runtime.ownershipPollSubmit", "runtime.ownershipPollSlot")
	p.add("runtime.ownershipPollFiles",
		"runtime.ownershipPollSlot", "runtime.ownershipPollMasks", "runtime.ownershipPollGroup", "runtime.ownershipPollIndex",
		"runtime.ownershipSysPpoll",
		"runtime.ownershipPollSlot", "runtime.ownershipPollProject", "runtime.ownershipPollMasks", "runtime.ownershipPollMatch")
	p.add("runtime.ownershipPollGroup", "runtime.ownershipPollIndex")
	p.add("runtime.ownershipIgnorePipe", "runtime.rt_sigaction")
	p.add("os.raiseSigpipe", "runtime.ownershipSigpipe")
	p.add("runtime.ownershipSigpipe", "runtime.rt_sigaction", "runtime.ownershipSysRaisePipe")
	p.add("runtime.ownershipInitPollWake", "runtime.rt_sigaction", "runtime.ownershipSysBlockPoll",
		"runtime.ownershipSysPollPID", "runtime.ownershipSysNotifyPoll", "runtime.rt_sigaction")
	p.add("runtime.ownershipFinishFile", "runtime.ownershipSysNotifyPoll")
	p.add("runtime.ownershipWaitMixed", "runtime.ownershipSysWaitPoll")
	p.add("syscall.errnoText", "runtime.ownershipErrnoText")
	p.add("runtime.ownershipErrnoText", "runtime.ownershipFileResult")
	p.add("runtime.ownershipWaitPoll", "runtime.ownershipImmediateFile", "runtime.ownershipWaitFile")
	p.share("runtime.ownershipWaitFile", "runtime.ownershipPark")
	p.share("runtime.ownershipEndFile", "runtime.ownershipPark")
	return p
}

// Clock access is private to the checked time and timer operations.
// The scheduler can wait for a deadline, but the blocking time.Sleep
// wrapper must never run while another goroutine can make progress.
func (ctxt *Link) ownershipTimerPaths() ownershipPaths {
	p := ctxt.ownershipPaths("timer")
	// A discarded one-shot receive also lowers to a direct delay in
	// serial programs. Scheduled binaries reject Delay altogether.
	p.share("time.Sleep", "runtime.ownershipDelay")
	p.add("time.readMonotonic", "runtime.ownershipNow")
	p.add(objabi.OwnershipClockSymbol, "runtime.ownershipNow")
	p.add("time.readTime", "runtime.ownershipReadTime")
	p.add("runtime.ownershipReadTime", "runtime.ownershipWall", "runtime.ownershipNow")
	p.add("runtime.ownershipDeadline", "runtime.ownershipNow")
	p.add("runtime.ownershipLocalCause", "runtime.ownershipNow")
	p.add("runtime.ownershipSelectPeer", "runtime.ownershipFindSelector", "runtime.ownershipPopTimer", "runtime.ownershipClaimSelection")
	p.add("runtime.ownershipAwait", "runtime.ownershipSetTimer")
	// Check the two registrations before suspension. Withdrawal and
	// expiry lead to different continuations whose block order may vary.
	p.share("runtime.ownershipTimerWait", "runtime.ownershipLookupChannel",
		"runtime.ownershipRegister", "runtime.ownershipRegister", "runtime.ownershipAwait")
	p.share("runtime.ownershipSignalLink", "runtime.ownershipLookupChannel", "runtime.ownershipLookupChannel", "runtime.ownershipTimerClaim")
	p.share("runtime.ownershipSignalDeadline", "runtime.ownershipNow", "runtime.ownershipLookupChannel", "runtime.ownershipTimerClaim")
	p.share("runtime.ownershipSignalCause", "runtime.ownershipLookupChannel")
	p.share("runtime.ownershipChildCause", "runtime.ownershipLookupChannel", "runtime.ownershipNow")
	p.share("runtime.ownershipTimerClaim", "runtime.ownershipLookupChannel", "runtime.ownershipNow", "runtime.ownershipClose")
	p.add("runtime.ownershipDelay", "runtime.ownershipNow", "runtime.ownershipWaitUntil")
	p.add("runtime.ownershipNow", "runtime.ownershipClock")
	p.add("runtime.ownershipPollFiles", "runtime.ownershipNow", "runtime.ownershipNow", "runtime.ownershipNow")
	p.add("runtime.ownershipSelectFD", "runtime.ownershipNow", "runtime.ownershipNow", "runtime.ownershipNow")
	p.add("runtime.ownershipPollWait", "runtime.ownershipNow")
	p.add("runtime.ownershipEpollWaitFD", "runtime.ownershipNow", "runtime.ownershipNow")
	p.add("runtime.ownershipFileReady", "runtime.ownershipNow")
	p.add("runtime.ownershipWaitMixed", "runtime.ownershipNow")
	p.add("runtime.ownershipWaitUntil", "runtime.ownershipClockSleep")
	p.add("runtime.ownershipSleep", "runtime.ownershipNow", "runtime.ownershipSetTimer")
	p.add("runtime.ownershipSchedule", "runtime.ownershipWakeTimers")
	p.add("runtime.ownershipWakeTimers", "runtime.ownershipWaitUntil", "runtime.ownershipNow", "runtime.ownershipPopTimer")
	return p
}

func (f ownershipPaths) consume(from, to loader.Sym) bool {
	want := f.calls[from]
	if len(want) == 0 || want[0] != to {
		return false
	}
	f.calls[from] = want[1:]
	return true
}

// Each clock leaf passes a two-word stack buffer to Linux. Require
// the exact frame, clock ID, syscall and result handling, including
// the error branch that skips reading an unwritten buffer.
func ownershipClockLeafAMD64(name string, code []byte) bool {
	const (
		enter = "\x55\x48\x89\xe5\x48\x83\xec\x10" // allocate timespec
		leave = "\x48\x83\xc4\x10\x5d\xc3"
		mono  = "\xbf\x01\x00\x00\x00"                     // CLOCK_MONOTONIC
		read  = "\x48\x89\xe6\xb8\xe4\x00\x00\x00\x0f\x05" // clock_gettime
		test  = "\x48\x85\xc0\x75"                         // TESTQ AX, AX followed by JNE
		sec   = "\x48\x8b\x04\x24"
	)
	switch name {
	case "runtime.ownershipWall":
		return string(code) == enter+"\x31\xff"+read+"\x48\x89\xc3"+test+"\x09"+
			sec+"\x48\x8b\x5c\x24\x08"+leave
	case "runtime.ownershipClock":
		return string(code) == enter+mono+read+test+"\x10"+
			sec+"\x48\x69\xc0\x00\xca\x9a\x3b\x48\x03\x44\x24\x08"+leave
	case "runtime.ownershipClockSleep":
		return string(code) == enter+"\x48\x89\x04\x24\x48\x89\x5c\x24\x08"+
			mono+"\xbe\x01\x00\x00\x00\x48\x89\xe2\x45\x31\xd2\xb8\xe6\x00\x00\x00\x0f\x05"+leave
	}
	return false
}

// ownershipFileLeafAMD64 verifies the entire Linux kernel entry. A
// relocation-free leaf alone does not establish the size or direction
// of a kernel write. In particular, moving a slice capacity in place
// of its length or passing a pointer as a size would invalidate the
// lifetime proof in the caller. Use target encodings even on other hosts.
func ownershipFileLeafAMD64(op string, code []byte) bool {
	const (
		noArgs     = "\x31\xff\x31\xf6\x31\xd2"                 // Zero DI, SI and DX as in rawSyscallNoError.
		prlimit    = "\x49\x89\xda\x48\x89\xc6\x31\xff\x31\xd2" // old in R10, resource in SI, zero pid and new.
		one        = "\x48\x89\xc7"                             // MOVQ AX, DI
		two        = one + "\x48\x89\xde"                       // MOVQ BX, SI
		three      = two + "\x48\x89\xca"                       // MOVQ CX, DX
		four       = "\x49\x89\xfa" + three                     // MOVQ DI, R10 before overwriting DI
		five       = "\x49\x89\xf0" + four                      // MOVQ SI, R8
		six        = "\x4d\x89\xc1" + five                      // MOVQ R8, R9
		socklen    = "\xc7\x01\x70\x00\x00\x00"                 // MOVL $112, (CX)
		inet4      = two + "\xba\x10\x00\x00\x00"               // MOVL $16, DX
		inet6      = two + "\xba\x1c\x00\x00\x00"               // MOVL $28, DX
		buffer     = three + "\x48\x85\xd2\x48\x0f\x44\xf4"     // TESTQ DX, DX; CMOVQEQ SP, SI
		positioned = "\x49\x89\xf2" + buffer                    // MOVQ SI, R10
	)
	var args string
	var number uint32
	switch op {
	case "Getpid":
		args, number = noArgs, 39
	case "Getppid":
		args, number = noArgs, 110
	case "Gettid":
		args, number = noArgs, 186
	case "Getuid":
		args, number = noArgs, 102
	case "Geteuid":
		args, number = noArgs, 107
	case "Getgid":
		args, number = noArgs, 104
	case "Getegid":
		args, number = noArgs, 108
	case "Getpgid":
		args, number = one, 121
	case "Getpriority":
		args, number = two, 140
	case "Getrlimit":
		args, number = prlimit, 302
	case "Setrlimit":
		// new in DX, resource in SI, zero pid and old.
		args, number = "\x48\x89\xda\x48\x89\xc6\x31\xff\x45\x31\xd2", 302
	case "Getrusage":
		args, number = two, 98
	case "Sysinfo":
		args, number = one, 99
	case "Uname":
		args, number = one, 63
	case "Read":
		args = buffer
	case "Write":
		args, number = buffer, 1
	case "Close":
		args, number = one, 3
	case "Fstat":
		args, number = two, 5
	case "Pread":
		args, number = positioned, 17
	case "Pwrite":
		args, number = positioned, 18
	case "Seek":
		args, number = three, 8
	case "Sendfile":
		args, number = four, 40
	case "Fsync":
		args, number = one, 74
	case "Fdatasync":
		args, number = one, 75
	case "Ftruncate":
		args, number = two, 77
	case "Splice":
		args, number = six, 275
	case "Tee":
		args, number = four, 276
	case "SyncFileRange":
		args, number = four, 277
	case "Fallocate":
		args, number = four, 285
	case "Pipe2":
		args, number = two, 293
	case "EpollCreate1":
		args, number = one, 291
	case "EpollCtl":
		args, number = four, 233
	case "EpollWait":
		args, number = positioned, 232
	case "PollPID":
		number = 39
	case "PollInterrupt":
		return string(code) == "\xc3" // RET to the Linux signal restorer
	case "RaisePipe":
		// rt_sigprocmask(SIG_UNBLOCK, mask, nil, 8), then
		// tkill(gettid(), SIGPIPE). All three operations must be adjacent.
		args = "\xbf\x01\x00\x00\x00\x48\x89\xc6\x31\xd2\x41\xba\x08\x00\x00\x00" +
			"\xb8\x0e\x00\x00\x00\x0f\x05\xb8\xba\x00\x00\x00\x0f\x05\x89\xc7\xbe\x0d\x00\x00\x00"
		number = 200
	case "BlockPoll":
		args, number = "\x31\xff\x48\x89\xc6\x48\x89\xda\x41\xba\x08\x00\x00\x00", 14
	case "NotifyPoll":
		args, number = "\x89\xc7\x89\xc6\xba\x17\x00\x00\x00", 234
	case "WaitPoll":
		args, number = four+"\x41\xb8\x08\x00\x00\x00", 271
	case "Ppoll":
		args, number = three+"\x45\x31\xd2\x45\x31\xc0", 271 // clear R10 and R8
	case "Select":
		args, number = five, 23
	case "SetsockoptTimeval":
		args, number = "\x41\xb8\x10\x00\x00\x00"+four, 54 // MOVL $16, R8
	case "Dup":
		args, number = one, 32
	case "Dup2":
		args, number = two, 33
	case "Socket":
		args, number = three, 41
	case "Shutdown":
		args, number = two, 48
	case "BindInet4":
		args, number = inet4, 49
	case "ConnectInet4":
		args, number = inet4, 42
	case "BindInet6":
		args, number = inet6, 49
	case "ConnectInet6":
		args, number = inet6, 42
	case "Fcntl":
		args, number = three, 72
	case "Recv", "Send":
		// MSG_DONTWAIT on both paths, plus MSG_NOSIGNAL on send.
		// No address or length pointer may reach the kernel.
		flags := "\x41\xba\x40\x00\x00\x00"
		number = 45
		if op == "Send" {
			flags, number = "\x41\xba\x40\x40\x00\x00", 44
		}
		args = buffer + flags + "\x45\x31\xc0\x45\x31\xc9"
	case "Recvfrom":
		// R8 holds the address. R9 points to the input/output length.
		args, number = "\x41\xc7\x01\x70\x00\x00\x00"+positioned, 45
	case "Accept4":
		args, number = socklen+four, 288
	case "Getsockname":
		args, number = socklen+three, 51
	case "Getpeername":
		args, number = socklen+three, 52
	case "Listen":
		args, number = two, 50
	case "Socketpair":
		args, number = four, 53
	case "SetsockoptInt":
		args, number = "\x41\xb8\x04\x00\x00\x00"+four, 54 // MOVL $4, R8
	case "GetsockoptInt":
		args, number = five, 55
	case "Open":
		args, number = "\x41\x89\xfa"+three, 257 // MOVL DI, R10
	case "Dup3":
		args, number = three, 292
	default:
		return false
	}
	if len(code) < len(args) || string(code[:len(args)]) != args {
		return false
	}
	code = code[len(args):]
	const exit = "\x0f\x05\xc3" // SYSCALL; RET
	if number == 0 {
		return string(code) == "\x31\xc0"+exit // XORL AX, AX
	}
	// MOVL $number, AX
	return len(code) == 5+len(exit) && code[0] == 0xb8 &&
		binary.LittleEndian.Uint32(code[1:]) == number && string(code[5:]) == exit
}
