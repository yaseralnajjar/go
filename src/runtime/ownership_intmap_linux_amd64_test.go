// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime_test

import (
	"math/rand/v2"
	"runtime"
	"slices"
	"testing"
)

func checkOwnershipMap(t *testing.T, m *runtime.OwnershipTestIntMap, want map[uint64]uint64) {
	t.Helper()
	length, capacity, root, free, slots := m.Snapshot()
	if int(length) != len(want) || length > capacity {
		t.Fatalf("len=%d cap=%d, want %d keys", length, capacity, len(want))
	}
	for k, v := range want {
		if got, ok := runtime.OwnershipIntMapLoad(m, k); !ok || got != v {
			t.Fatalf("lookup %#x = %#x, %v; want %#x", k, got, ok, v)
		}
	}
	if slots == nil {
		return
	}
	seen := make([]bool, len(slots))
	claim := func(i uintptr) [3]uint64 {
		t.Helper()
		if i == 0 || i >= uintptr(len(slots)) || seen[i] {
			t.Fatalf("invalid or repeated node %d of %d", i, len(slots))
		}
		seen[i] = true
		return slots[i]
	}
	var keys []uint64
	var walk func(uintptr, uint64, uint64)
	walk = func(i uintptr, path, prefix uint64) {
		n := claim(i)
		mask := n[2]
		if mask == 0 {
			key, value := n[0], n[1]
			if v, ok := want[key]; !ok || v != value || key&path != prefix {
				t.Fatalf("leaf %#x:%#x violates prefix %#x/%#x or reference map", key, value, prefix, path)
			}
			keys = append(keys, key)
			return
		}
		if mask&(mask-1) != 0 || path != 0 && mask >= path&-path {
			t.Fatalf("split %#x out of order below %#x", mask, path)
		}
		walk(uintptr(n[0]), path|mask, prefix)
		walk(uintptr(n[1]), path|mask, prefix|mask)
	}
	if root != 0 {
		walk(root, 0, 0)
	}
	if len(keys) != len(want) || !slices.IsSorted(keys) {
		t.Fatalf("unexpected leaf order: %x", keys)
	}
	for free != 0 {
		n := claim(free)
		if n[2] != ^uint64(0) {
			t.Fatalf("free slot %d retains live mask %#x", free, n[2])
		}
		free = uintptr(n[0])
	}
	if slices.Contains(seen[1:], false) {
		t.Fatal("initialized slot belongs to neither tree nor free list")
	}
}

func TestOwnershipMapBranches(t *testing.T) {
	var m runtime.OwnershipTestIntMap
	defer runtime.OwnershipIntMapClear(&m)
	ref := make(map[uint64]uint64)
	keys := []uint64{0}
	for bit := range 64 {
		keys = append(keys, uint64(1)<<bit)
	}
	keys = append(keys, ^uint64(0))
	rng := rand.New(rand.NewPCG(1, 2))
	for pass := range 4 {
		for i, k := range keys {
			runtime.OwnershipIntMapStore(&m, k, uint64(i))
			ref[k] = uint64(i)
			checkOwnershipMap(t, &m, ref)
		}
		for _, k := range keys {
			runtime.OwnershipIntMapStore(&m, k, 0)
			ref[k] = 0
			checkOwnershipMap(t, &m, ref)
		}
		if pass%2 == 0 {
			slices.Reverse(keys)
		} else {
			rng.Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })
		}
		for i, k := range keys {
			runtime.OwnershipIntMapDelete(&m, k)
			delete(ref, k)
			runtime.OwnershipIntMapDelete(&m, k)
			if _, ok := runtime.OwnershipIntMapLoad(&m, k); ok {
				t.Fatalf("deleted key %#x still present", k)
			}
			checkOwnershipMap(t, &m, ref)
			keys[i] = ^k
		}
	}
}

// Grow across pool and private mapping boundaries with leading and trailing
// bit differences. Replacing a full table's values or reusing freed slots
// must preserve its capacity.
func TestOwnershipMapGrowth(t *testing.T) {
	var m runtime.OwnershipTestIntMap
	defer runtime.OwnershipIntMapClear(&m)
	ref := make(map[uint64]uint64)
	for i := range uint64(4097) {
		key := (i << 51) | i
		runtime.OwnershipIntMapStore(&m, key, i)
		ref[key] = i
		if i&(i-1) == 0 || (i+1)&i == 0 {
			checkOwnershipMap(t, &m, ref)
		}
		if (i+1)&i == 0 {
			_, before, _, _, _ := m.Snapshot()
			runtime.OwnershipIntMapStore(&m, key, 0)
			runtime.OwnershipIntMapDelete(&m, key)
			runtime.OwnershipIntMapStore(&m, key, i)
			_, after, _, _, _ := m.Snapshot()
			if before != after {
				t.Fatalf("update or reinsertion grew capacity %d to %d", before, after)
			}
		}
	}
	checkOwnershipMap(t, &m, ref)
	runtime.OwnershipIntMapClear(&m)
	clear(ref)
	checkOwnershipMap(t, &m, ref)
	if _, cap, _, _, _ := m.Snapshot(); cap != 0 {
		t.Fatalf("clear retained capacity %d", cap)
	}
}
