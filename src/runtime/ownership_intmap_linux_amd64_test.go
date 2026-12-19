// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime_test

import (
	"math/bits"
	"math/rand/v2"
	"runtime"
	"slices"
	"testing"
)

// Invert the runtime permutation independently to check the original keys.
// The multipliers are the modular inverses of the odd forward multipliers.
func ownershipOriginalKey(x uint64) uint64 {
	x ^= x>>31 ^ x>>62
	x *= 0x319642b2d24d8ec3
	x ^= x>>27 ^ x>>54
	x *= 0x96de1b173f119089
	return x ^ x>>30 ^ x>>60
}

func checkOwnershipMap(t *testing.T, m *runtime.OwnershipTestIntMap, want map[uint64]uint64) {
	t.Helper()
	length, capacity, roots, free, slots := m.Snapshot()
	if int(length) != len(want) || length > capacity {
		t.Fatalf("len=%d cap=%d, want %d keys", length, capacity, len(want))
	}
	for k, v := range want {
		if got, ok := runtime.OwnershipIntMapLoad(m, k); !ok || got != v {
			t.Fatalf("lookup %#x = %#x, %v; want %#x", k, got, ok, v)
		}
	}
	checkOwnershipIteration(t, m, want, runtime.OwnershipIntMapNext)
	if slots == nil {
		return
	}
	if length == 0 && len(slots) != 1 {
		t.Fatalf("empty directory retains %d initialized slots", len(slots)-1)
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
			if v, ok := want[ownershipOriginalKey(key)]; !ok || v != value || key&path != prefix {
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
	shift := uint(64 - bits.Len64(uint64(capacity-1)))
	for i, root := range roots {
		if root != 0 {
			walk(root, ^uint64(0)<<shift, uint64(i)<<shift)
		}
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
		keys = append(keys, ownershipOriginalKey(uint64(1)<<bit))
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

// Place both singletons and nontrivial siblings in selected prefix buckets.
// Some roots split on doubling, others move intact into the odd or even
// successor. Delete and refill across both changes in representation.
func TestOwnershipMapBucketSplit(t *testing.T) {
	var m runtime.OwnershipTestIntMap
	defer runtime.OwnershipIntMapClear(&m)
	ref := make(map[uint64]uint64)
	var keys []uint64
	for _, prefix := range []uint64{0x00, 0x08, 0x11, 0x12, 0x28, 0x29, 0xff} {
		for i := range uint64(38) {
			key := ownershipOriginalKey(prefix<<56 | i)
			ref[key] = i + 1
			keys = append(keys, key)
			runtime.OwnershipIntMapStore(&m, key, i+1)
			checkOwnershipMap(t, &m, ref)
		}
	}
	for _, key := range keys {
		runtime.OwnershipIntMapDelete(&m, key)
		delete(ref, key)
		checkOwnershipMap(t, &m, ref)
	}
	for _, key := range keys {
		runtime.OwnershipIntMapStore(&m, ^key, key)
		ref[^key] = key
	}
	checkOwnershipMap(t, &m, ref)
}

func FuzzOwnershipMap(f *testing.F) {
	f.Add([]byte{0, 12, 1, 0, 12, 2, 1, 12, 3})
	var growth []byte
	for i := range byte(128) {
		growth = append(growth, 3, i, i*7)
	}
	for i := range byte(128) {
		growth = append(growth, 1, i, 0, 3, 255-i, i)
	}
	f.Add(growth)
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 4096 {
			data = data[:4096]
		}
		var m runtime.OwnershipTestIntMap
		defer runtime.OwnershipIntMapClear(&m)
		ref := make(map[uint64]uint64)
		for len(data) >= 3 {
			op, id, value := data[0], uint64(data[1]), uint64(data[2])
			data = data[3:]
			// Bits at both ends, with deliberate collisions in the directory.
			key := ownershipOriginalKey(id<<60 | id)
			switch op % 8 {
			case 0, 1:
				runtime.OwnershipIntMapDelete(&m, key)
				delete(ref, key)
			case 2:
				runtime.OwnershipIntMapClear(&m)
				clear(ref)
			default:
				runtime.OwnershipIntMapStore(&m, key, value)
				ref[key] = value
			}
			got, ok := runtime.OwnershipIntMapLoad(&m, key)
			if want, found := ref[key]; got != want || ok != found {
				t.Fatalf("lookup %#x = %#x, %v; want %#x, %v", key, got, ok, want, found)
			}
			checkOwnershipMap(t, &m, ref)
		}
	})
}

// One occupied bucket uses every available node when the map is full.
// Grow it with and without promoting its root. The old final slot must
// survive the copy, even when a value is overwritten at full capacity.
func TestOwnershipMapFullBucket(t *testing.T) {
	for capacity := 16; capacity <= 4096; capacity *= 2 {
		for _, promote := range []bool{false, true} {
			var m runtime.OwnershipTestIntMap
			ref := make(map[uint64]uint64)
			nextBit := uint64(1) << uint(63-bits.TrailingZeros(uint(capacity)))
			for i := range capacity {
				mixed := uint64(i)
				if promote && i%2 != 0 {
					mixed |= nextBit
				}
				k := ownershipOriginalKey(mixed)
				runtime.OwnershipIntMapStore(&m, k, uint64(i))
				ref[k] = uint64(i)
			}
			runtime.OwnershipIntMapStore(&m, 0, 11)
			ref[0] = 11
			runtime.OwnershipIntMapDelete(&m, ownershipOriginalKey(uint64(capacity+1)))
			runtime.OwnershipIntMapDelete(&m, ownershipOriginalKey(^uint64(0)))
			_, gotCap, roots, _, slots := m.Snapshot()
			if gotCap != uintptr(capacity) || len(slots) != 2*capacity || roots[0] == 0 {
				t.Fatalf("capacity %d: populated directory uses %d slots at capacity %d", capacity, len(slots), gotCap)
			}
			k := ownershipOriginalKey(^uint64(0))
			runtime.OwnershipIntMapStore(&m, k, 17)
			ref[k] = 17
			checkOwnershipMap(t, &m, ref)
			runtime.OwnershipIntMapClear(&m)
		}
	}
}

func TestOwnershipMapRefill(t *testing.T) {
	var m runtime.OwnershipTestIntMap
	defer runtime.OwnershipIntMapClear(&m)
	for i := range uint64(64) {
		runtime.OwnershipIntMapStore(&m, i, i)
	}
	for i := range uint64(64) {
		runtime.OwnershipIntMapDelete(&m, i)
	}
	ref := make(map[uint64]uint64)
	checkOwnershipMap(t, &m, ref)
	for i := range uint64(129) {
		runtime.OwnershipIntMapStore(&m, ^i, i)
		ref[^i] = i
	}
	checkOwnershipMap(t, &m, ref)
	// SplitMix64's known output for its first nonzero Weyl increment.
	if ownershipOriginalKey(0xe220a8397b1dcdaf) != 0x9e3779b97f4a7c15 {
		t.Fatal("incorrect inverse key permutation")
	}
}

// Alternate deletions, insertions and updates without clearing the table.
// Half the keys share a prefix, so the same history exercises both a long
// collision tree and reuse of slots across different directory buckets.
func TestOwnershipMapResidentChurn(t *testing.T) {
	var m runtime.OwnershipTestIntMap
	defer runtime.OwnershipIntMapClear(&m)
	ref := make(map[uint64]uint64)
	key := func(i uint64) uint64 {
		if i%2 == 0 {
			return ownershipOriginalKey(i)
		}
		return ownershipOriginalKey(i<<48 | i)
	}
	for i := range uint64(4096) {
		k := key(i)
		ref[k] = i
		runtime.OwnershipIntMapStore(&m, k, i)
	}
	rng := rand.New(rand.NewPCG(37, 11))
	for step := range 1 << 16 {
		k := key(rng.Uint64N(8192))
		if rng.Uint32N(2) == 0 {
			delete(ref, k)
			runtime.OwnershipIntMapDelete(&m, k)
		} else {
			v := rng.Uint64()
			ref[k] = v
			runtime.OwnershipIntMapStore(&m, k, v)
		}
		got, ok := runtime.OwnershipIntMapLoad(&m, k)
		if want, found := ref[k]; got != want || ok != found {
			t.Fatalf("step %d: lookup %#x = %#x, %v; want %#x, %v", step, k, got, ok, want, found)
		}
		if (step+1)%1024 == 0 {
			checkOwnershipMap(t, &m, ref)
		}
	}
}

func checkOwnershipIteration[M any, K comparable](t *testing.T, m *M, want map[K]uint64, next func(*M, uintptr) (uintptr, K, uint64)) {
	t.Helper()
	seen := make(map[K]bool, len(want))
	var cursor uintptr
	for range len(want) {
		end, k, v := next(m, cursor)
		if w, ok := want[k]; !ok || seen[k] || w != v || end <= cursor {
			t.Fatalf("iteration at %d returned (%d, %v, %d), want unseen key and value %d", cursor, end, k, v, w)
		}
		seen[k] = true
		cursor = end
	}
}

// Copy must give the destination independent buckets, including
// after deletion has left holes in the source tree. Check both the
// free list and iteration before and after releasing the source.
func TestOwnershipMapCopy(t *testing.T) {
	for _, size := range []int{0, 1, 2, 8, 9, 16, 17, 33, 512} {
		for _, remove := range []int{0, size / 4, size / 2, max(0, size-1)} {
			for _, initial := range []int{0, 1, size, size + 1} {
				var src, dst runtime.OwnershipTestIntMap
				want := make(map[uint64]uint64)
				for i := range size {
					key := ownershipOriginalKey(uint64(i))
					runtime.OwnershipIntMapStore(&src, key, uint64(i))
					want[key] = uint64(i)
				}
				for i := range remove {
					key := ownershipOriginalKey(uint64(i))
					runtime.OwnershipIntMapDelete(&src, key)
					delete(want, key)
				}
				for i := range initial {
					runtime.OwnershipIntMapStore(&dst, uint64(i), 42)
				}
				for i := range initial {
					runtime.OwnershipIntMapDelete(&dst, uint64(i))
				}
				runtime.OwnershipIntMapCopy(&dst, &src)
				checkOwnershipMap(t, &src, want)
				checkOwnershipMap(t, &dst, want)
				if initial == 0 {
					_, capacity, _, _, _ := dst.Snapshot()
					if n := len(want); capacity != 0 && capacity >= 2*uintptr(n) {
						t.Fatalf("copied sparse table: length %d capacity %d", n, capacity)
					}
				}
				runtime.OwnershipIntMapStore(&src, 0, 99)
				checkOwnershipMap(t, &dst, want)
				runtime.OwnershipIntMapClear(&src)
				runtime.OwnershipIntMapStore(&dst, 42, 77)
				want[42] = 77
				runtime.OwnershipIntMapCopy(&dst, &dst)
				checkOwnershipMap(t, &dst, want)
				checkOwnershipIteration(t, &dst, want, runtime.OwnershipIntMapNext)
				runtime.OwnershipIntMapClear(&dst)
			}
		}
	}
}

// Use two ordinary maps as the oracle for sequences of copies in
// either direction, including merges, replacement and early clear.
func FuzzOwnershipMapCopy(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 0x42, 0xa0, 0x60, 0x21, 0x80})
	f.Add([]byte{0xa0, 0, 1, 0x21, 0x22, 0x80, 0x60, 0xa0})
	f.Fuzz(func(t *testing.T, ops []byte) {
		var tables [2]runtime.OwnershipTestIntMap
		ref := [2]map[uint64]uint64{{}, {}}
		defer runtime.OwnershipIntMapClear(&tables[0])
		defer runtime.OwnershipIntMapClear(&tables[1])
		for j, op := range ops[:min(len(ops), 256)] {
			i := int(op >> 5 & 1)
			k := uint64(op & 31)
			if k&1 != 0 {
				k = ownershipOriginalKey(k)
			}
			m := &tables[i]
			switch op >> 6 {
			case 0:
				runtime.OwnershipIntMapStore(m, k, uint64(j))
				ref[i][k] = uint64(j)
			case 1:
				runtime.OwnershipIntMapDelete(m, k)
				delete(ref[i], k)
			case 2:
				runtime.OwnershipIntMapCopy(m, &tables[i^1])
				for k, v := range ref[i^1] {
					ref[i][k] = v
				}
			case 3:
				runtime.OwnershipIntMapClear(m)
				clear(ref[i])
			}
		}
		for i := range tables {
			checkOwnershipMap(t, &tables[i], ref[i])
			checkOwnershipIteration(t, &tables[i], ref[i], runtime.OwnershipIntMapNext)
		}
	})
}
