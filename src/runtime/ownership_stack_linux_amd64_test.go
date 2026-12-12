// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime_test

import (
	"fmt"
	"internal/abi/ownershipabi"
	"internal/testenv"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"testing"
	"unsafe"
)

func TestOwnershipGuardedStacks(t *testing.T) {
	const n = 4
	var stacks [n]runtime.OwnershipTestStack
	var data [n][]byte
	var pipe [2]int
	if err := syscall.Pipe(pipe[:]); err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(pipe[0])
	defer syscall.Close(pipe[1])
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for i := range stacks {
		b := stacks[i].Alloc()
		if len(b) != ownershipabi.StackSize {
			t.Fatalf("stack %d has %d usable bytes", i, len(b))
		}
		lo := uintptr(unsafe.Pointer(&b[0]))
		guard := lo - uintptr(len(b))
		hi := lo + uintptr(len(b))
		for _, other := range data[:i] {
			start := uintptr(unsafe.Pointer(&other[0]))
			if guard < start+uintptr(len(other)) && start-uintptr(len(other)) < hi {
				t.Fatalf("overlapping live stacks at %#x and %#x", lo, start)
			}
		}
		for _, addr := range []uintptr{guard, lo - 1} {
			// A pipe write makes the kernel read the protected byte.
			_, _, errno := syscall.Syscall(syscall.SYS_WRITE, uintptr(pipe[1]), addr, 1)
			if errno != syscall.EFAULT {
				t.Fatalf("read at guard address %#x: %v", addr, errno)
			}
		}
		b[0], b[len(b)-1] = byte(i+1), byte(n-i)
		data[i] = b
		if i%2 == 0 {
			stacks[i].SaveContext()
		}
	}
	// The allocating thread stays pinned and blocked until the other
	// thread has retired and reused every descriptor.
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		for _, i := range []int{2, 0, 3, 1} {
			b := data[i]
			if b[0] != byte(i+1) || b[len(b)-1] != byte(n-i) {
				t.Errorf("stack %d lost its contents", i)
			}
			data[i] = nil
			s := &stacks[i]
			s.Free()
			if !s.Retired() {
				t.Errorf("retired stack %d retains a saved context", i)
			}
			b = s.Alloc()
			if b[0] != 0 || b[len(b)-1] != 0 {
				t.Errorf("reacquired stack %d was not zeroed", i)
			}
			s.Free()
		}
	}()
	<-done
}

// Keep every mapping live until all workers have initialized both ends.
// Releases may race with each other, but each descriptor has one owner.
func TestOwnershipConcurrentStackLifetimes(t *testing.T) {
	const n = 8
	var stacks [n]runtime.OwnershipTestStack
	var data [n][]byte
	start, release := make(chan struct{}), make(chan struct{})
	var ready, done sync.WaitGroup
	ready.Add(n)
	for i := range stacks {
		done.Go(func() {
			<-start
			b := stacks[i].Alloc()
			b[0], b[len(b)-1] = byte(i+1), byte(n-i)
			data[i] = b
			ready.Done()
			<-release
			stacks[i].Free()
		})
	}
	close(start)
	ready.Wait()
	for i, b := range data {
		if b[0] != byte(i+1) || b[len(b)-1] != byte(n-i) {
			t.Errorf("concurrent stack %d lost its contents", i)
		}
		data[i] = nil
	}
	close(release)
	done.Wait()
}

func TestOwnershipStackInvalidLifetime(t *testing.T) {
	const key = "GO_TEST_OWNERSHIP_STACK_INVALID"
	if kind := os.Getenv(key); kind != "" {
		var s runtime.OwnershipTestStack
		data := s.Alloc()
		fmt.Fprintln(os.Stderr, "armed")
		s.InvalidLifetime(kind, data)
		return
	}
	for _, kind := range []string{
		"allocate twice", "release twice", "allocate attached", "allocate on user stack",
		"stale sp", "stale pc", "stale g", "stale ctxt", "stale lr", "stale bp",
		"allocate dead", "runnable", "running", "parked", "scan", "dead with resume SP", "idle with saved BP",
		"live context", "attached", "user stack", "waiting", "linked", "deferred call",
		"panic frame", "pending value", "syscall stack", "syscall frame", "wrong extent",
	} {
		t.Run(kind, func(t *testing.T) {
			cmd := testenv.Command(t, os.Args[0], "-test.run=^TestOwnershipStackInvalidLifetime$")
			cmd.Env = append(os.Environ(), key+"="+kind)
			out, err := cmd.CombinedOutput()
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 || string(out) != "armed\n" {
				t.Fatalf("want ownership fatal exit: %v, %q", err, out)
			}
		})
	}
}

// Each pair includes entering g0 for allocation and release, and the
// three kernel calls to map, protect, and unmap the stack.
func BenchmarkOwnershipGuardedStack(b *testing.B) {
	var s runtime.OwnershipTestStack
	b.ReportAllocs()
	for b.Loop() {
		s.Alloc()
		s.Free()
	}
}
