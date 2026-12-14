// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime_test

import (
	"runtime"
	"strconv"
	"testing"
	"unsafe"
)

// Check both directions. Every index value names the expected owner and
// each empty slot occurs exactly once in the free list.
func checkPointerSlots(t *testing.T, m *runtime.OwnershipTestPointerMap, want map[int]unsafe.Pointer) {
	t.Helper()
	n, head, owners, links := m.Snapshot()
	if n != uintptr(len(want)) {
		t.Fatalf("got %d entries, want %d", n, len(want))
	}
	free := make([]bool, len(owners))
	for i := head; i != 0; i = links[i] {
		if i >= uintptr(len(owners)) || free[i] || owners[i] != nil {
			t.Fatalf("invalid free list at %d", i)
		}
		free[i] = true
	}
	seen := make(map[unsafe.Pointer]bool)
	for i := 1; i < len(owners); i++ {
		if free[i] {
			continue
		}
		p := owners[i]
		if p == nil || seen[p] || links[i] != 0 {
			t.Fatalf("bad slot %d", i)
		}
		seen[p] = true
	}
	if len(seen) != len(want) {
		t.Fatalf("%d occupied slots, want %d", len(seen), len(want))
	}
	for k, p := range want {
		if !seen[p] {
			t.Fatalf("lost slot for key %d", k)
		}
	}
}

func FuzzOwnershipPointerMap(f *testing.F) {
	var grow []byte
	for i := range 64 {
		grow = append(grow, byte(i*4))
	}
	f.Add(grow)
	f.Add([]byte{0, 4, 8, 12, 0, 1, 2, 2, 8, 42, 60, 255, 4})
	f.Fuzz(func(t *testing.T, ops []byte) {
		var keys [64]string
		for i := 1; i < len(keys); i++ {
			keys[i] = strconv.Itoa(i)
		}
		defer func() { runtime.KeepAlive(keys) }()
		beforeCells, beforePages := runtime.OwnershipPoolBits()
		for _, text := range []bool{false, true} {
			for _, size := range []uintptr{8, 16} {
				var m runtime.OwnershipTestPointerMap
				want := make(map[int]uint64)
				stable := make(map[int]unsafe.Pointer)
				load := func(k int) unsafe.Pointer {
					if text {
						return runtime.OwnershipStringPointerMapLoad(&m, keys[k])
					}
					return runtime.OwnershipIntPointerMapLoad(&m, uint64(k))
				}
				match := func(p unsafe.Pointer, v uint64, ok bool, addr unsafe.Pointer) bool {
					if !ok {
						return p == nil
					}
					return p != nil && *(*uint64)(p) == v && (addr == nil || p == addr)
				}
				reset := func() {
					if text {
						runtime.OwnershipStringPointerMapClear(&m, size)
					} else {
						runtime.OwnershipIntPointerMapClear(&m, size)
					}
					clear(want)
					clear(stable)
				}
				for i, b := range ops[:min(len(ops), 2048)] {
					k := int(b >> 2)
					switch b & 3 {
					case 0, 1:
						p := runtime.OwnershipAlloc(size)
						v := uint64(i) * 0x9e3779b97f4a7c15
						*(*uint64)(p) = v
						if text {
							runtime.OwnershipStringPointerMapStore(&m, keys[k], p, false, size)
						} else {
							runtime.OwnershipIntPointerMapStore(&m, uint64(k), p, size)
						}
						want[k] = v
						if size > 8 {
							stable[k] = p
						}
					case 2:
						if text {
							runtime.OwnershipStringPointerMapDelete(&m, keys[k], size)
						} else {
							runtime.OwnershipIntPointerMapDelete(&m, uint64(k), size)
						}
						delete(want, k)
						delete(stable, k)
					case 3:
						if b == 255 {
							reset()
						}
					}
					if v, ok := want[k]; !match(load(k), v, ok, stable[k]) {
						t.Fatalf("lost key %d after op %d", k, i)
					}
				}
				addresses := make(map[int]unsafe.Pointer)
				for k := range keys {
					p := load(k)
					if p != nil {
						addresses[k] = p
					}
					if v, ok := want[k]; !match(p, v, ok, stable[k]) {
						t.Fatalf("incorrect final payload at %d", k)
					}
				}
				checkPointerSlots(t, &m, addresses)
				reset()
				reset()
				checkPointerSlots(t, &m, nil)
				if a, b := runtime.OwnershipPoolBits(); a != beforeCells || b != beforePages {
					t.Fatalf("pool occupancy changed: %x,%x to %x,%x", beforeCells, beforePages, a, b)
				}
			}
		}
	})
}
