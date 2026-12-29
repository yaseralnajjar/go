// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.nogc

package main

import (
	"bytes"
	"fmt"
	"internal/synctest"
	"math"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"runtime/pprof"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

func init() {
	register("NoGCTrim", NoGCTrim)
	register("NoGCShrink", NoGCShrink)
	register("NoGCIdle", NoGCIdle)
	register("NoGCRecords", NoGCRecords)
	register("NoGCThreads", NoGCThreads)
	register("NoGCBubble", NoGCBubble)
	register("NoGCScavenge", NoGCScavenge)
	register("NoGCProfile", NoGCProfile)
}

// noGCMem is what a program without a garbage collector uses, in KiB.
type noGCMem struct {
	stacks   uint64 // in stacks and in the caches for them
	retained uint64 // obtained from the operating system and not returned
	rss      uint64 // resident, according to the operating system
}

func readNoGCMem() noGCMem {
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		panic(err)
	}
	_, rss, _ := bytes.Cut(status, []byte("VmRSS:"))
	rss, _, _ = bytes.Cut(rss, []byte("kB"))
	kb, err := strconv.ParseUint(string(bytes.TrimSpace(rss)), 10, 64)
	if err != nil {
		panic(err)
	}
	return noGCMem{stats.StackInuse >> 10, (stats.Sys - stats.HeapReleased) >> 10, kb}
}

func (m noGCMem) String() string {
	return fmt.Sprintf("stacks %d KiB, retained %d KiB, resident %d KiB", m.stacks, m.retained, m.rss)
}

// waitNoGC waits for periodic trims until done returns true for the memory in
// use, which it returns.
func waitNoGC(done func(noGCMem) bool) noGCMem {
	deadline := time.Now().Add(2 * time.Minute)
	for {
		m := readNoGCMem()
		if done(m) {
			return m
		}
		if time.Now().After(deadline) {
			fmt.Println("timed out:", m)
			os.Exit(1)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// NoGCTrim checks that memory for goroutines returns to the operating system
// when they exit, and that it does not grow if there are as many of them again.
func NoGCTrim() {
	const goroutines = 50000
	start := readNoGCMem()
	fmt.Println("start:", start)
	var first noGCMem
	for round := range 3 {
		var ready, done sync.WaitGroup
		exit := make(chan struct{})
		ready.Add(goroutines)
		done.Add(goroutines)
		for range goroutines {
			go func() {
				defer done.Done()
				useStack(4 << 10)
				ready.Done()
				<-exit
			}()
		}
		ready.Wait()
		peak := readNoGCMem()
		fmt.Println("peak: ", peak)
		// Every trim considers each of the goroutines.
		begin := time.Now()
		runtime.GC()
		fmt.Printf("trimmed in %.1fms\n", time.Since(begin).Seconds()*1e3)
		if round == 0 {
			first = peak
		} else if peak.rss > first.rss+first.rss/4 {
			fmt.Println("memory grows")
			os.Exit(1)
		}
		close(exit)
		done.Wait()

		begin = time.Now()
		m := waitNoGC(func(m noGCMem) bool {
			return m.stacks < start.stacks+peak.stacks/50 && m.rss < start.rss+peak.rss/5
		})
		fmt.Printf("after %.1fs: %v\n", time.Since(begin).Seconds(), m)
	}
	fmt.Println("OK")
}

// useStack makes the stack grow to more than n bytes.
//
//go:noinline
func useStack(n int) byte {
	var frame [512]byte
	frame[n%len(frame)] = 1
	if n > len(frame) {
		return useStack(n-len(frame)) + frame[0]
	}
	return frame[0]
}

// NoGCShrink checks that the stacks of blocked goroutines shrink.
func NoGCShrink() {
	const goroutines = 100
	var ready sync.WaitGroup
	ready.Add(goroutines)
	exit := make(chan struct{})
	result := make(chan int)
	for i := range goroutines {
		go func() {
			// Have the channel operation use a variable on the stack.
			local := i
			useStack(256 << 10)
			ready.Done()
			select {
			case <-exit:
			case result <- local:
			}
		}()
	}
	ready.Wait()
	peak := readNoGCMem()
	fmt.Println("peak: ", peak)
	m := waitNoGC(func(m noGCMem) bool { return m.stacks < peak.stacks/10 })
	fmt.Println("after:", m)

	seen := make(map[int]bool)
	for range goroutines {
		seen[<-result] = true
	}
	if len(seen) != goroutines {
		fmt.Println("received", len(seen), "different values")
		os.Exit(1)
	}
	fmt.Println("OK")
}

// NoGCIdle checks that a program that has nothing to do does not keep waking up
// to trim.
func NoGCIdle() {
	// Leave something behind to trim.
	var wg sync.WaitGroup
	for range 1000 {
		wg.Go(func() { useStack(32 << 10) })
	}
	wg.Wait()
	switches := func() int64 {
		var ru syscall.Rusage
		if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
			panic(err)
		}
		return ru.Nvcsw + ru.Nivcsw
	}
	const interval = 10 * time.Second
	for range 5 {
		before := switches()
		time.Sleep(interval)
		n := switches() - before
		fmt.Printf("%d context switches in %v\n", n, interval)
		if n <= 20 {
			fmt.Println("OK")
			return
		}
	}
	fmt.Println("the program does not become idle")
	os.Exit(1)
}

// NoGCRecords checks that the runtime reuses or frees its own records, so that
// a program does not grow by doing the same thing again.
func NoGCRecords() {
	tests := []struct {
		name string
		n    int
		op   func()
		// What an operation may add to the heap, and to the other memory of
		// the runtime, in bytes. The latter changes by whole spans.
		heap, other float64
	}{
		// To see that this finds a record of 16 bytes.
		{"control", 10000, func() { noGCSink = new([2]uint64) }, 0, 0},
		{"exit", 10000, func() { noGCRun(func() {}) }, 1, 16},
		{"sleep", 10000, func() { noGCRun(func() { time.Sleep(1) }) }, 1, 16},
		{"recover", 10000, noGCRecover, 1, 16},
		{"pinner", 10000, noGCPin, 1, 16},
		{"thread", 2000, func() { noGCRun(runtime.LockOSThread) }, 4, 200},
		{"GOMAXPROCS", 1000, noGCProcs, 8, 500},
	}
	failed := false
	for _, tt := range tests {
		// Something that leaks does so in each round, whereas more records
		// than before may be in use at the same time in any one of them.
		// There, records of the heap are never freed, so look for the round
		// that adds the least. Other memory goes up and down by many spans,
		// as those with a single stack in use remain. Its lowest level is
		// stable, so compare that of the first and the last rounds.
		const rounds = 4
		noGCMemory(tt.n, tt.op) // fill the caches
		last, _ := noGCMemory(tt.n, tt.op)
		leastHeap := math.Inf(1)
		var lowest [2]float64
		for i := range lowest {
			lowest[i] = math.Inf(1)
			for range rounds {
				heap, other := noGCMemory(tt.n, tt.op)
				fmt.Printf("%s: %.0f bytes in the heap, %.0f bytes elsewhere\n", tt.name, heap, other)
				leastHeap = min(leastHeap, (heap-last)/float64(tt.n))
				lowest[i] = min(lowest[i], other)
				last = heap
			}
		}
		other := (lowest[1] - lowest[0]) / float64(rounds*tt.n)
		fmt.Printf("%s: each adds %.1f bytes to the heap, %.1f bytes elsewhere\n", tt.name, leastHeap, other)
		if tt.name == "control" {
			if leastHeap < 16 {
				fmt.Println("does not find memory that is not freed")
				failed = true
			}
		} else if leastHeap > tt.heap || other > tt.other {
			fmt.Println(tt.name + ": memory grows")
			failed = true
		}
	}
	if !failed {
		fmt.Println("OK")
	}
}

var (
	noGCSink *[2]uint64
	noGCDone = make(chan bool)
)

// noGCMemory returns how much memory is in use after n calls of op.
func noGCMemory(n int, op func()) (heap, other float64) {
	for range n {
		op()
	}
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return float64(m.HeapAlloc), float64(m.StackInuse + m.MSpanInuse + m.MCacheInuse + m.GCSys + m.OtherSys)
}

// noGCRun runs f, which must not be a closure, in a new goroutine.
func noGCRun(f func()) {
	noGCFunc = f
	go noGCCall()
	<-noGCDone
}

var noGCFunc func()

func noGCCall() {
	noGCFunc()
	noGCDone <- true
}

// noGCRecover recovers from a panic while there are more deferred functions.
//
//go:noinline
func noGCRecover() {
	defer func() {}()
	defer func() { recover() }()
	panic(noGCDone)
}

// noGCPin pins more objects than a pinner has room for at first.
func noGCPin() {
	for range 20 {
		noGCPinner.Pin(noGCSink)
	}
	noGCPinner.Unpin()
}

var noGCPinner runtime.Pinner

// noGCProcs changes the number of Ps when they have cached various records.
func noGCProcs() {
	const procs, goroutines = 8, 64
	runtime.GOMAXPROCS(procs)
	for range goroutines {
		go noGCDefers()
	}
	for range goroutines {
		<-noGCDone
	}
	runtime.GOMAXPROCS(1)
}

func noGCDefers() {
	for range 4 {
		defer runtime.Gosched()
	}
	time.Sleep(1)
	noGCDone <- true
}

// NoGCThreads checks that a new thread can use the records of one that has
// exited, while others look at all threads and preempt goroutines.
func NoGCThreads() {
	const threads = 5000
	var stop atomic.Bool
	var wg sync.WaitGroup

	// Every walk over all threads must find those that do not exit.
	const permanent = 50
	var ready sync.WaitGroup
	exit := make(chan bool)
	ready.Add(permanent)
	for range permanent {
		wg.Go(func() {
			runtime.LockOSThread()
			ready.Done()
			<-exit
		})
	}
	ready.Wait()

	var loops sync.WaitGroup
	loop := func(f func()) {
		loops.Go(func() {
			for !stop.Load() {
				f()
			}
		})
	}
	create := pprof.Lookup("threadcreate")
	samples := []metrics.Sample{{Name: "/sync/mutex/wait/total:seconds"}, {Name: "/cgo/go-to-c-calls:calls"}}
	loop(func() {
		// This allocates, so don't do it too often.
		time.Sleep(time.Millisecond)
		if n := create.Count(); n < permanent || n > 1000 {
			panic(fmt.Sprintf("%d threads", n))
		}
		var b bytes.Buffer
		if err := create.WriteTo(&b, 1); err != nil {
			panic(err)
		}
	})
	loop(func() {
		metrics.Read(samples)
		runtime.NumCgoCall()
	})
	loop(func() {
		// Keep a P busy, so that a goroutine that shares it is preempted.
		for start := time.Now(); time.Since(start) < 20*time.Millisecond; {
		}
	})
	loop(runtime.GC)

	runtime.GOMAXPROCS(4)
	done := make(chan bool)
	for i := range threads {
		go func() {
			runtime.LockOSThread()
			if i%16 == 0 {
				// Let sysmon and trims stop this goroutine by a signal.
				// There is no call in the loop, so nothing else can.
				for n := range 200000 {
					noGCSpin[i%len(noGCSpin)] = n
				}
			}
			done <- true
		}()
		if i%8 == 7 {
			for range 8 {
				<-done
			}
		}
	}
	stop.Store(true)
	loops.Wait() // they expect the permanent threads
	close(exit)
	wg.Wait()
	fmt.Println("OK")
}

var noGCSpin [64 * 16]int

// NoGCBubble checks that a sleep takes the right time if the goroutine reuses
// the timer of one that was in a synctest bubble, and the other way around.
func NoGCBubble() {
	runtime.GOMAXPROCS(1) // so that the next goroutine uses the same g
	var wg sync.WaitGroup
	sleep := func() {
		wg.Go(func() {
			start := time.Now()
			time.Sleep(10 * time.Millisecond)
			if d := time.Since(start); d < 10*time.Millisecond {
				panic(fmt.Sprintf("slept for %v", d))
			}
		})
		wg.Wait()
	}
	bubble := func() {
		wg.Go(func() {
			start := time.Now()
			synctest.Run(func() {
				inside := time.Now()
				time.Sleep(time.Hour)
				if d := time.Since(inside); d != time.Hour {
					panic(fmt.Sprintf("slept for %v in a bubble", d))
				}
			})
			if d := time.Since(start); d > time.Minute {
				panic(fmt.Sprintf("a bubble took %v", d))
			}
		})
		wg.Wait()
	}
	for range 10 {
		sleep()
		bubble()
		bubble()
	}
	fmt.Println("OK")
}

// NoGCScavenge checks that a trim leaves some free memory to the program, and
// that a memory limit makes it return that too.
func NoGCScavenge() {
	live := make([]byte, 64<<20)
	for i := range live {
		live[i] = 1
	}
	for _, limited := range []bool{false, true, false} {
		limit := int64(math.MaxInt64)
		if limited {
			limit = int64(len(live))
		}
		debug.SetMemoryLimit(limit)

		// Use as much again, and free it.
		var ready, done sync.WaitGroup
		exit := make(chan struct{})
		ready.Add(1000)
		for range 1000 {
			done.Go(func() {
				useStack(48 << 10)
				ready.Done()
				<-exit
			})
		}
		ready.Wait()
		close(exit)
		done.Wait()
		runtime.GC()

		// Without a limit, this is about a tenth of the memory in use.
		wantLeast, wantMost := uint64(2<<20), uint64(16<<20)
		if limited {
			wantLeast, wantMost = 0, 1<<20
		}
		var free uint64
		deadline := time.Now().Add(time.Minute)
		for stable := 0; stable < 20; {
			time.Sleep(100 * time.Millisecond)
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			free = m.HeapIdle - m.HeapReleased
			if free <= wantMost {
				stable++
			} else {
				stable = 0
			}
			if time.Now().After(deadline) {
				break
			}
		}
		fmt.Printf("limited: %v, free memory: %d KiB\n", limited, free>>10)
		if free < wantLeast || free > wantMost {
			fmt.Printf("want %d to %d KiB\n", wantLeast>>10, wantMost>>10)
			os.Exit(1)
		}
	}
	runtime.KeepAlive(live)
	fmt.Println("OK")
}

// NoGCProfile checks that profiles, which an ordinary runtime updates in a GC
// cycle, are correct or fail.
func NoGCProfile() {
	runtime.MemProfileRate = 1
	records := make([]runtime.MemProfileRecord, 10000)
	const size = 1024
	for i := range int64(4) {
		for range 100 {
			noGCAlloc(size)
		}
		n, ok := runtime.MemProfile(records, true)
		if !ok {
			panic("too many records")
		}
		var objects int64
		for _, r := range records[:n] {
			for _, pc := range r.Stack() {
				if runtime.FuncForPC(pc-1).Name() == "main.noGCAlloc" {
					objects += r.InUseObjects()
				}
			}
		}
		if want := (i + 1) * 100; objects != want {
			fmt.Printf("heap profile has %d objects, want %d\n", objects, want)
			os.Exit(1)
		}
	}

	for level := range 3 {
		var b bytes.Buffer
		if err := pprof.Lookup("goroutineleak").WriteTo(&b, level); err == nil || b.Len() != 0 {
			fmt.Printf("goroutineleak profile with debug=%d: error %v, %d bytes\n", level, err, b.Len())
			os.Exit(1)
		}
	}

	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	if m.EnableGC {
		fmt.Println("EnableGC is true")
		os.Exit(1)
	}
	fmt.Println("OK")
}

var noGCBytes []byte

//go:noinline
func noGCAlloc(size int) { noGCBytes = make([]byte, size) }
