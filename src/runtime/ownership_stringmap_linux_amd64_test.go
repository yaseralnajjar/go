// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime_test

import (
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

// Test word loads at both boundaries of a readable page. The copy
// stored in the map may have a different alignment from the lookup key.
func TestOwnershipStringMapBoundaries(t *testing.T) {
	page := syscall.Getpagesize()
	mem, err := syscall.Mmap(-1, 0, 3*page, syscall.PROT_NONE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := syscall.Munmap(mem); err != nil {
			t.Error(err)
		}
	}()
	data := mem[page : 2*page]
	if err := syscall.Mprotect(data, syscall.PROT_READ|syscall.PROT_WRITE); err != nil {
		t.Fatal(err)
	}
	for i := range data {
		data[i] = byte(31*i + 7)
	}
	var m runtime.OwnershipTestStringMap
	defer runtime.OwnershipStringMapClear(&m)
	for n := 0; n <= page; n++ {
		for _, start := range []int{0, page - n} {
			key := unsafe.String(&data[0], len(data))[start : start+n]
			copyKey := strings.Clone(key)
			if runtime.OwnershipStringHash(key) != runtime.OwnershipStringHash(copyKey) {
				t.Fatalf("hash depends on storage for [%d:%d]", start, start+n)
			}
			runtime.OwnershipStringMapStore(&m, key, uint64(n), false)
			if v, ok := runtime.OwnershipStringMapLoad(&m, key); !ok || v != uint64(n) {
				t.Fatalf("lookup [%d:%d]: got %d, %v", start, start+n, v, ok)
			}
			runtime.OwnershipStringMapDelete(&m, copyKey)
			if used, _, _ := m.Snapshot(); used != 0 {
				t.Fatalf("delete [%d:%d] left %d entries", start, start+n, used)
			}
		}
	}
}

func TestOwnershipStringMapCluster(t *testing.T) {
	// Start every search at the last bucket and wrap. Check all small
	// deletion sets, including gaps at both ends and in the middle.
	var keys []string
	for i := 1000; len(keys) < 6; i++ {
		k := strconv.Itoa(i)
		if runtime.OwnershipStringHash(k)&7 == 7 {
			keys = append(keys, k)
		}
	}
	defer func() { runtime.KeepAlive(keys) }()
	var m runtime.OwnershipTestStringMap
	defer runtime.OwnershipStringMapClear(&m)
	for mask := range 1 << len(keys) {
		for i, k := range keys {
			runtime.OwnershipStringMapStore(&m, k, uint64(i+1), false)
		}
		for i, k := range keys {
			if mask&(1<<i) != 0 {
				runtime.OwnershipStringMapDelete(&m, k)
			}
		}
		for i, k := range keys {
			want := mask&(1<<i) == 0
			if v, ok := runtime.OwnershipStringMapLoad(&m, strings.Clone(k)); ok != want || ok && v != uint64(i+1) || !ok && v != 0 {
				t.Fatalf("delete mask %b, key %q: got %d, %v", mask, k, v, ok)
			}
		}
		runtime.OwnershipStringMapClear(&m)
	}
	runtime.OwnershipStringMapStore(&m, keys[0], 1, false)
	m.ForceCollision(keys[0], keys[1])
	if _, ok := runtime.OwnershipStringMapLoad(&m, keys[1]); ok {
		t.Fatal("hash equality treated as key equality")
	}
	runtime.OwnershipStringMapStore(&m, keys[1], 2, false)
	if n, _, _ := m.Snapshot(); n != 2 {
		t.Fatal("colliding keys merged")
	}
}

func FuzzOwnershipStringMap(f *testing.F) {
	f.Add([]byte{0, 1, 4, 8, 12, 16, 20, 24, 28, 32, 0, 1, 2, 5, 3, 0xff})
	f.Add([]byte{255, 254, 253, 252, 0, 0, 0, 4, 2, 6})
	f.Fuzz(func(t *testing.T, ops []byte) {
		var m runtime.OwnershipTestStringMap
		defer runtime.OwnershipStringMapClear(&m)
		var keys [64]string
		defer func() { runtime.KeepAlive(keys) }()
		keys[1], keys[2], keys[3] = "\x00", "\xff\xc0", strings.Repeat("a", 2048)
		for i := 4; i < len(keys); i++ {
			keys[i] = strings.Repeat("k", i) + strconv.Itoa(i)
		}
		ref := make(map[string]uint64)
		for i, b := range ops[:min(len(ops), 4096)] {
			k := keys[b>>2]
			switch b & 3 {
			case 1:
				ref[k] += uint64(i)
				runtime.OwnershipStringMapAdd(&m, k, uint64(i), false)
			case 0:
				ref[k] = uint64(i)
				runtime.OwnershipStringMapStore(&m, k, uint64(i), false)
			case 2:
				delete(ref, k)
				runtime.OwnershipStringMapDelete(&m, k)
			case 3:
				if b == 255 {
					clear(ref)
					runtime.OwnershipStringMapClear(&m)
				}
			}
			want, present := ref[k]
			if v, ok := runtime.OwnershipStringMapLoad(&m, k); v != want || ok != present {
				t.Fatalf("op %d, key %q: got %d,%v want %d,%v", i, k, v, ok, want, present)
			}
			if n, c, allocated := m.Snapshot(); int(n) != len(ref) || n > c-c/4 || allocated != (c != 0) {
				t.Fatalf("op %d: unexpected map state %d/%d", i, n, c)
			}
		}
		checkOwnershipIteration(t, &m, ref, runtime.OwnershipStringMapNext)
		for _, k := range keys {
			want, present := ref[k]
			if v, ok := runtime.OwnershipStringMapLoad(&m, k); v != want || ok != present {
				t.Fatalf("final key %q: got %d,%v want %d,%v", k, v, ok, want, present)
			}
		}
		runtime.OwnershipStringMapClear(&m)
		if n, c, allocated := m.Snapshot(); n != 0 || c != 0 || allocated {
			t.Fatal("retained storage after clear")
		}
	})
}

func TestOwnershipStringMapStorage(t *testing.T) {
	var m runtime.OwnershipTestStringMap
	defer runtime.OwnershipStringMapClear(&m)
	const key = "an immutable key"
	check := func(want int) {
		t.Helper()
		if got := m.CopiedBytes(); got != want {
			t.Fatalf("key bytes: got %d, want %d", got, want)
		}
	}
	runtime.OwnershipStringMapStore(&m, key, 1, true)
	runtime.OwnershipStringMapAdd(&m, strings.Clone(key), 1, false)
	runtime.OwnershipStringMapStore(&m, "", 1, false)
	check(0)
	runtime.OwnershipStringMapDelete(&m, key)
	runtime.OwnershipStringMapAdd(&m, strings.Clone(key), 1, false)
	runtime.OwnershipStringMapStore(&m, key, 3, true)
	check(len(key))
	// Grow the table several times and then compact each probe chain.
	total := len(key)
	for i := range 128 {
		s := strconv.Itoa(i)
		runtime.OwnershipStringMapStore(&m, s, uint64(i), false)
		total += len(s)
		check(total)
	}
	for i := range 128 {
		s := strconv.Itoa((37 * i) % 128)
		runtime.OwnershipStringMapDelete(&m, s)
		total -= len(s)
		check(total)
	}
	if v, ok := runtime.OwnershipStringMapLoad(&m, key); !ok || v != 3 {
		t.Fatalf("lost key: %d %v", v, ok)
	}
	runtime.OwnershipStringMapClear(&m)
	check(0)
}

// Vary the input alignment independently of the length and compare each
// lookup against a freshly allocated key. Exercise overlapping final
// words, growth and deletion.
func TestOwnershipStringMapOffsets(t *testing.T) {
	var m runtime.OwnershipTestStringMap
	defer runtime.OwnershipStringMapClear(&m)
	s := strings.Repeat("abcdefgh", 512)
	for off := range 8 {
		for n := range 65 {
			key := s[off : off+n]
			k := strings.Clone(key)
			if runtime.OwnershipStringHash(k) != runtime.OwnershipStringHash(key) {
				t.Fatalf("hash depends on address at offset %d length %d", off, n)
			}
			runtime.OwnershipStringMapStore(&m, key, uint64(n), false)
			if v, ok := runtime.OwnershipStringMapLoad(&m, k); !ok || v != uint64(n) {
				t.Fatalf("offset %d length %d: got %d %v", off, n, v, ok)
			}
		}
	}
	for off := range 8 {
		for n := 1; n <= 64; n++ {
			key := s[off : off+n]
			if v, ok := runtime.OwnershipStringMapLoad(&m, key); !ok || v != uint64(n) {
				t.Fatalf("lost offset %d length %d: got %d %v", off, n, v, ok)
			}
			runtime.OwnershipStringMapDelete(&m, key)
		}
	}
	if n, _, _ := m.Snapshot(); n != 1 || m.CopiedBytes() != 0 {
		t.Fatalf("expected only the empty key, got %d keys and %d bytes", n, m.CopiedBytes())
	}
}
