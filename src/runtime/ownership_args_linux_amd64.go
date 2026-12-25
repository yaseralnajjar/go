// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import "unsafe"

// The linker binds only the tables used by checked code. The backing
// arrays belong to the process, never to a goroutine.
var ownershipArgTarget, ownershipEnvTarget *slice

// Linux places argv, envp and the auxiliary vector above the initial SP.
// No ownership stack grows into that memory.
//
//go:nosplit
func ownershipInitArgs(argv **byte) {
	// Match os.NewFile. Only streams inherited in nonblocking mode
	// are pollable. A later SetNonblock must not turn a plain read
	// returning EAGAIN into an indefinite wait for readiness.
	const getfl = 3 // F_GETFL on Linux/amd64
	for fd := range 3 {
		flags := ownershipSysFcntl(fd, getfl, 0)
		if flags >= 0 && flags&_O_NONBLOCK != 0 {
			ownershipProcess.nonblock |= 1 << uint(fd)
		}
	}
	if ownershipArgTarget == nil && ownershipEnvTarget == nil {
		return
	}
	n := ownershipProcess.argc
	// Linux limits argc to a signed int. Check before sizing the map.
	if n > 1<<31-1 {
		ownershipFatal()
		return
	}
	if ownershipArgTarget != nil && n != 0 {
		// os_runtime_args clones with append([]string{}, argslice...).
		// Preserve the observable capacity in whole headers.
		const width = unsafe.Sizeof(stringStruct{})
		capacity := ownershipRoundSlice(n*width, true) / width
		ownershipStartTable(ownershipArgTarget, argv, n, capacity, false)
	}
	if ownershipEnvTarget != nil {
		envp := (**byte)(add(unsafe.Pointer(argv), (n+1)*unsafe.Sizeof(*argv)))
		count, secure := ownershipEnvSize(envp)
		capacity := count
		if secure {
			capacity++
		}
		ownershipStartTable(ownershipEnvTarget, envp, count, capacity, secure)
	}
}

//go:nosplit
//go:noinline
func ownershipStandardPollable(fd int) bool {
	return uint(fd) < 3 && ownershipProcess.nonblock&(1<<uint(fd)) != 0
}

// Each pointer vector ends with a nil word. The auxiliary vector follows
// envp and ends with an AT_NULL pair, as in runtime.sysargs.
//
//go:nosplit
//go:noinline
func ownershipEnvSize(envp **byte) (uintptr, bool) {
	const word = unsafe.Sizeof(*envp)
	p := unsafe.Pointer(envp)
	var n uintptr
	for *(**byte)(p) != nil {
		if n == 1<<31-1 {
			ownershipFatal()
			return 0, false
		}
		p = add(p, word)
		n++
	}
	for p = add(p, word); *(*uintptr)(p) != _AT_NULL; p = add(p, 2*word) {
		if *(*uintptr)(p) == _AT_SECURE {
			return n, *(*uintptr)(add(p, word)) == 1
		}
	}
	return n, false
}

// Borrow the NUL-terminated bytes in place. Empty strings and non-UTF-8
// arguments need no special treatment.
//
//go:nosplit
//go:noinline
func ownershipStartTable(dst *slice, argv **byte, n, capacity uintptr, secure bool) {
	if capacity == 0 {
		return
	}
	const width = unsafe.Sizeof(stringStruct{})
	args := slice{ownershipMap(capacity * width), int(n), int(capacity)}
	next := args.array
	if secure {
		// Match secureEnv. Only LookupEnv can see this table, and
		// its first match wins even if the key occurs more than once.
		forced := "GOTRACEBACK=none"
		memmove(next, unsafe.Pointer(&forced), width)
		next = add(next, width)
		args.len++
	}
	for i := range n {
		p := *(**byte)(add(unsafe.Pointer(argv), i*unsafe.Sizeof(*argv)))
		if p == nil {
			ownershipFatal()
			return
		}
		s := stringStruct{str: unsafe.Pointer(p)}
		for *(*byte)(add(s.str, uintptr(s.len))) != 0 {
			s.len++
		}
		memmove(add(next, i*width), unsafe.Pointer(&s), width)
	}
	memmove(unsafe.Pointer(dst), unsafe.Pointer(&args), unsafe.Sizeof(args))
}

// The entry calls this after all checked code has stopped.
//
//go:nosplit
func ownershipReleaseArgs() {
	ownershipDropTable(ownershipEnvTarget)
	ownershipDropTable(ownershipArgTarget)
}

//go:nosplit
//go:noinline
func ownershipDropTable(dst *slice) {
	if dst != nil && dst.array != nil {
		base, size := uintptr(dst.array), uintptr(dst.cap)*unsafe.Sizeof(stringStruct{})
		memclrNoHeapPointers(unsafe.Pointer(dst), unsafe.Sizeof(*dst))
		ownershipUnmap(base, size)
	}
}
