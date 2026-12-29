// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime_test

import (
	"fmt"
	"math/bits"
	"runtime"
	"syscall"
	"testing"
)

// Measure steady-state operations independently of executable startup.
// Each pair sees the same existing keys, values, misses and access order.
func BenchmarkOwnershipIntMap(b *testing.B) {
	for _, size := range []int{256, 1024, 2048, 4096, 8192} {
		for _, shape := range []string{"dense", "high", "permuted"} {
			keys := make([]uint64, size*2)
			for i := range keys {
				key := uint64(i)
				switch shape {
				case "high":
					key = bits.Reverse64(key)
				case "permuted":
					key = bits.RotateLeft64(key*0x9e3779b97f4a7c15, 23)
				}
				keys[i] = key
			}
			for _, op := range []string{"hit", "miss", "update", "churn", "build"} {
				for _, mode := range []string{"ordinary", "ownership"} {
					b.Run(fmt.Sprintf("%d/%s/%s/%s", size, shape, op, mode), func(b *testing.B) {
						benchmarkOwnershipIntMap(b, keys, size, op, mode == "ownership")
					})
				}
			}
		}
	}
}

func benchmarkOwnershipIntMap(b *testing.B, keys []uint64, size int, op string, ownership bool) {
	if op == "build" {
		defer reportOwnershipMapCPU(b)()
		if ownership {
			for b.Loop() {
				var m runtime.OwnershipTestIntMap
				for i, key := range keys[:size] {
					runtime.OwnershipIntMapStore(&m, key, uint64(i))
				}
				runtime.OwnershipIntMapClear(&m)
			}
		} else {
			for b.Loop() {
				m := make(map[uint64]uint64)
				for i, key := range keys[:size] {
					m[key] = uint64(i)
				}
				runtime.KeepAlive(m)
			}
		}
		return
	}
	var checked runtime.OwnershipTestIntMap
	defer runtime.OwnershipIntMapClear(&checked)
	ordinary := make(map[uint64]uint64)
	for i, key := range keys[:size] {
		if ownership {
			runtime.OwnershipIntMapStore(&checked, key, uint64(i))
		} else {
			ordinary[key] = uint64(i)
		}
	}
	defer reportOwnershipMapCPU(b)()
	i, mask := 0, size-1
	var sum uint64
	switch op {
	case "hit", "miss":
		if op == "miss" {
			keys = keys[size:]
		}
		if ownership {
			for b.Loop() {
				i = (i + 37) & mask
				value, _ := runtime.OwnershipIntMapLoad(&checked, keys[i])
				sum += value
			}
		} else {
			for b.Loop() {
				i = (i + 37) & mask
				sum += ordinary[keys[i]]
			}
		}
	case "update":
		if ownership {
			for b.Loop() {
				i = (i + 37) & mask
				k := keys[i]
				v, _ := runtime.OwnershipIntMapLoad(&checked, k)
				runtime.OwnershipIntMapStore(&checked, k, v+1)
			}
		} else {
			for b.Loop() {
				i = (i + 37) & mask
				ordinary[keys[i]]++
			}
		}
	case "churn":
		// Alternate the two disjoint key sets. Every delete hits and
		// every insert creates an absent key without changing the peak size.
		old, fresh := keys[:size], keys[size:]
		if ownership {
			for b.Loop() {
				runtime.OwnershipIntMapDelete(&checked, old[i])
				runtime.OwnershipIntMapStore(&checked, fresh[i], uint64(i))
				i = (i + 37) & mask
				if i == 0 {
					old, fresh = fresh, old
				}
			}
		} else {
			for b.Loop() {
				delete(ordinary, old[i])
				ordinary[fresh[i]] = uint64(i)
				i = (i + 37) & mask
				if i == 0 {
					old, fresh = fresh, old
				}
			}
		}
	}
	runtime.KeepAlive(sum)
}

// Record process CPU separately from testing.B's elapsed time, so CPU
// contention on the benchmark host is visible in the recorded samples.
func reportOwnershipMapCPU(b *testing.B) func() {
	cpuTime := func() int64 {
		var usage syscall.Rusage
		if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
			b.Fatal(err)
		}
		return usage.Utime.Nano() + usage.Stime.Nano()
	}
	start := cpuTime()
	return func() {
		b.ReportMetric(float64(cpuTime()-start)/float64(b.N), "cpu-ns/op")
	}
}
