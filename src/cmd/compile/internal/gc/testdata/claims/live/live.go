// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package live runs the rounds of a test program and checks that they leave no
// objects behind.
//
// With the build tag goownership.claims it asks the runtime for the number of
// live objects. Without the tag the counts are 0, and only the results that a
// program checks itself matter.
package live

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"time"
)

// Slack is the number of objects that may stay behind after many rounds. It is
// for caches that fill up late, such as the part of a sync.Pool that belongs to
// a P which has not run the program before. One object in every round is far more.
const Slack = 20

// Main runs round again and again, and fails if objects stay behind.
func Main(name string, round func(i int)) { run(name, "", round) }

// Open is like Main, but only reports what stays behind, because the design
// leaves the case open. The results must be right nevertheless.
func Open(name, why string, round func(i int)) { run(name, why, round) }

func run(name, open string, round func(i int)) {
	rounds := func(n int) int64 {
		for i := range n {
			round(i)
		}
		return settle()
	}
	permanent, _ = ownkept()
	start := rounds(10) // fills the caches
	few := rounds(10)
	fmt.Printf("%s: %d objects, %+d after 10 rounds", name, start, few-start)
	var growth int64
	for range 6 {
		before := profile()
		many := rounds(1000)
		growth = many - few
		few = many
		fmt.Printf(", %+d after 1000 more", growth)
		if growth <= Slack {
			break // and what there was before was a cache
		}
		printGrowth(before, profile())
	}
	fmt.Println()
	switch {
	case !counts():
		fmt.Printf("%s: FAIL: the number of live objects is wrong\n", name)
		os.Exit(1)
	case growth <= Slack:
		fmt.Printf("%s: ok\n", name)
	case open != "":
		fmt.Printf("%s: objects stay behind, as expected: %s\n", name, open)
	default:
		fmt.Printf("%s: FAIL: objects stay behind\n", name)
		os.Exit(1)
	}
}

// settle waits for goroutines that are about to end and for storage that is
// released with a delay, and returns the number of live objects.
func settle() int64 {
	for range 5 {
		runtime.Gosched()
		time.Sleep(time.Millisecond)
		debug.FreeOSMemory() // also gives up what waits for a grace period
	}
	objects, _ := ownlive()
	kept, _ := ownkept() // a round must not make objects permanent either
	return objects + kept - permanent
}

var permanent int64 // number of permanent objects when run is called

// counts reports whether ownlive notices objects that the program keeps.
func counts() bool {
	if !counting {
		return true
	}
	const n = 1000
	before := settle()
	keep(n)
	with := settle()
	kept = nil
	without := settle()
	return with-before > n-Slack && with-without > n-Slack
}

var kept *cell

// keep makes the program keep n more objects. It is a function of its own
// because without optimization the frame that allocates them has a temporary
// variable that also refers to the last one, and so to all of them.
//
//go:noinline
func keep(n int) {
	for range n {
		kept = &cell{next: kept}
	}
}

// profile returns the number of objects in use for each stack that allocated
// some, if the program runs with GODEBUG=memprofilerate=1.
func profile() map[[32]uintptr]int64 {
	if runtime.MemProfileRate != 1 {
		return nil
	}
	n, _ := runtime.MemProfile(nil, false)
	records := make([]runtime.MemProfileRecord, n+100)
	n, _ = runtime.MemProfile(records, false)
	m := make(map[[32]uintptr]int64)
	for _, r := range records[:n] {
		m[r.Stack0] += r.InUseObjects()
	}
	return m
}

// printGrowth prints the stacks with more objects in use than before.
func printGrowth(before, after map[[32]uintptr]int64) {
	for stack, n := range after {
		if n -= before[stack]; n < Slack/2 {
			continue
		}
		fmt.Printf("\n%d objects from\n", n)
		r := runtime.MemProfileRecord{Stack0: stack}
		frames := runtime.CallersFrames(r.Stack())
		for {
			f, more := frames.Next()
			fmt.Printf("\t%s %s:%d\n", f.Function, filepath.Base(f.File), f.Line)
			if !more {
				break
			}
		}
	}
}

// Check ends the program if ok is false.
func Check(ok bool, what string) {
	if !ok {
		_, file, line, _ := runtime.Caller(1)
		fmt.Printf("FAIL: %s:%d: %s\n", file, line, what)
		os.Exit(1)
	}
}

type cell struct {
	next *cell
	word [3]uintptr
}

var (
	bytes [8][]byte
	cells [8]*cell
	other = new(int)
	ptrs  [8][]*int
)

// Churn allocates objects of many sizes and fills them, so that memory which has
// been released too early does not keep its contents.
//
//go:noinline
func Churn() {
	for i := range bytes {
		for size := 8; size <= 256; size += 8 {
			b := make([]byte, size)
			for j := range b {
				b[j] = 0xa5
			}
			bytes[i] = b
			if size%32 == 0 {
				p := make([]*int, size/8)
				for j := range p {
					p[j] = other
				}
				ptrs[i] = p
			}
		}
		cells[i] = &cell{word: [3]uintptr{1, 2, 3}}
	}
	clear(bytes[:])
	clear(ptrs[:])
	clear(cells[:])
}
