// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.claims

// Lk_grace checks that objects which wait because an atomic pointer referred to
// them are freed without anybody asking for a grace period, also when the program does
// nothing any more, and that few wait meanwhile.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync/atomic"
	"time"
	_ "unsafe"

	"progs/live"
)

//go:linkname ownlive runtime.ownlive
func ownlive() (objects, bytes int64)

// maxWaiting is the number of objects that may wait: 256 chunks with 62 pointers
// (ownOldsLimit in the runtime), each of which keeps two objects here. The rest is
// for chunks that are not full.
const maxWaiting = 2 * 62 * (256 + 16)

type item struct {
	buf *[1024]byte
}

var (
	slot atomic.Pointer[item]
	dir  string
)

func swap() { slot.Store(&item{new([1024]byte)}) }

func readDir() {
	entries, err := os.ReadDir(dir)
	live.Check(err == nil && len(entries) == 1, "ReadDir")
}

func tree() {
	name := filepath.Join(dir, "x", "y")
	live.Check(os.MkdirAll(name, 0o777) == nil, "MkdirAll")
	live.Check(os.RemoveAll(filepath.Join(dir, "x")) == nil, "RemoveAll")
}

func settle() (objects, bytes int64) {
	for range 5 {
		time.Sleep(time.Millisecond)
		debug.FreeOSMemory()
	}
	return ownlive()
}

func measure(name string, n int, f func()) {
	for range 10 {
		f()
	}
	n0, b0 := settle()
	for range n {
		f()
	}
	n1, b1 := ownlive()
	start := time.Now()
	n2, b2 := n1, b1
	for n2-n0 >= live.Slack && time.Since(start) < 5*time.Second {
		time.Sleep(10 * time.Millisecond)
		n2, b2 = ownlive()
	}
	fmt.Printf("%-8s %6d rounds: %+d objects %+d bytes, %+d objects %+d bytes later\n", name, n, n1-n0, b1-b0, n2-n0, b2-b0)
	live.Check(n1-n0 < maxWaiting, "waiting objects")
	live.Check(n2-n0 < live.Slack, "objects of an idle program")
}

func round(i int) {
	swap()
	live.Churn()
}

func main() {
	var err error
	dir, err = os.MkdirTemp("", "grace")
	live.Check(err == nil, "MkdirTemp")
	defer os.RemoveAll(dir)
	live.Check(os.WriteFile(filepath.Join(dir, "a"), nil, 0o666) == nil, "WriteFile")
	for _, n := range []int{100, 400, 2000} {
		measure("swap", n, swap)
		measure("readdir", n, readDir)
		measure("tree", n, tree)
	}
	measure("swap", 2*maxWaiting, swap)
	live.Main("lk_grace", round)
}
