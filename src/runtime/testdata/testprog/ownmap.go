// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build unix && goownership.nogc && goownership.heap

package main

import (
	"fmt"
	"internal/abi"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"reflect"
	"strconv"
	"unsafe"
)

func init() {
	register("OwnMapModel", OwnMapModel)
	register("OwnMapBound", OwnMapBound)
	register("OwnMapForms", OwnMapForms)
	ownInvalid["DoubleMap"] = func() {
		m := ownNewMap[int, int](100)
		ownreleaseany(m)
		ownreleaseany(m)
	}
	ownInvalid["DoubleFrameMap"] = func() {
		m := make(map[int]int, 100)
		ownreleaseany(m)
		ownreleaseany(m)
	}
}

//go:linkname ownreleaseany runtime.ownreleaseany
//go:noescape
func ownreleaseany(x any)

//go:noinline
func ownNewMap[K comparable, V any](hint int) map[K]V { return make(map[K]V, hint) }

// ownMapModel is what a map from K to V should contain. It has an entry for each
// key, which is given by a number.
type ownMapModel[K comparable, V any] struct {
	m      map[K]V
	key    func(i int) K
	number func(k K) int
	elem   func(x int) V
	value  func(v V) int

	n       int           // number of keys that are equal to themselves
	entries []ownMapEntry // the others follow, and are used only once before a clear
	wide    bool          // keys are not stored in the groups
	clears  int
	resets  int // number of times that the map got empty
	births  int
	rand    *rand.Rand
	steps   int
	depth   int
	seen    [4][]int // for each active iteration, the last birth it has returned, by key
}

type ownMapEntry struct {
	birth int // or 0 if it is not in the map
	value int
}

func (o *ownMapModel[K, V]) put() {
	i := o.rand.IntN(o.n)
	if len(o.entries) < cap(o.entries) && o.rand.IntN(8) == 0 {
		i = len(o.entries)
		o.entries = append(o.entries, ownMapEntry{})
	}
	o.set(i)
}

func (o *ownMapModel[K, V]) set(i int) {
	x := o.rand.IntN(1000)
	o.m[o.key(i)] = o.elem(x)
	e := &o.entries[i]
	e.value = x
	if e.birth == 0 {
		o.births++
		e.birth = o.births
	}
}

func (o *ownMapModel[K, V]) delete() {
	i := o.rand.IntN(o.n)
	delete(o.m, o.key(i))
	o.entries[i].birth = 0
	if len(o.m) == 0 {
		o.resets++
	}
}

func (o *ownMapModel[K, V]) clear() {
	clear(o.m)
	o.clears++
	o.resets++
	clear(o.entries)
	o.entries = o.entries[:o.n]
}

// step does something to the map, and perhaps iterates over it.
func (o *ownMapModel[K, V]) step() {
	o.steps--
	switch r := o.rand.IntN(1000); {
	case r < 2:
		o.clear()
	case r < 12:
		// Many of one kind, so that the map grows or gets empty.
		f := o.put
		if r < 6 {
			f = o.delete
		}
		for range o.rand.IntN(2 * o.n) {
			f()
		}
	case r < 22:
		if o.depth < len(o.seen) {
			o.iterate()
		}
	case r < 600:
		o.put()
	case r < 900:
		o.delete()
	default:
		i := o.rand.IntN(o.n)
		v, ok := o.m[o.key(i)]
		if e := o.entries[i]; ok != (e.birth != 0) || ok && o.value(v) != o.want(e) {
			ownFail("m[%d] is %d, %t, want %+v", i, o.value(v), ok, e)
		}
	}
}

func (o *ownMapModel[K, V]) want(e ownMapEntry) int { return o.value(o.elem(e.value)) }

// iterate changes the map while it iterates over it. It checks that it gets each
// entry at most once, with the value that it has then, and that it gets all
// entries that are there the whole time.
//
// Any Go program can get an entry twice if the map has several tables, grows, and
// then gets empty during the iteration, since that changes the hash of the keys.
// For keys that are not stored in the groups, mayReturn in internal/runtime/maps
// prevents that.
func (o *ownMapModel[K, V]) iterate() {
	seen := o.seen[o.depth]
	clear(seen)
	o.depth++
	defer func() { o.depth-- }()
	first, clears, resets := o.births, o.clears, o.resets
	leave := o.rand.IntN(4) == 0
	busy := o.rand.IntN(3) != 0
	for k, v := range o.m {
		i := o.number(k)
		if i >= len(o.entries) || o.entries[i].birth == 0 {
			ownFail("range returned key %d, which is not in the map", i)
		}
		e := o.entries[i]
		if o.value(v) != o.want(e) {
			ownFail("range returned value %d for key %d, want %+v", o.value(v), i, e)
		}
		if seen[i] == e.birth && (o.wide || o.resets == resets) {
			ownFail("range returned key %d twice", i)
		}
		seen[i] = e.birth
		if busy && o.steps > 0 {
			for range o.rand.IntN(4) {
				o.step()
			}
		}
		if leave && o.rand.IntN(100) == 0 {
			return
		}
	}
	if o.clears != clears {
		return
	}
	for i, e := range o.entries {
		if e.birth != 0 && e.birth <= first && seen[i] != e.birth {
			ownFail("range did not return key %d", i)
		}
	}
}

func (o *ownMapModel[K, V]) check() {
	n := 0
	for i, e := range o.entries {
		if e.birth != 0 {
			n++
		}
		if i < o.n {
			if _, ok := o.m[o.key(i)]; ok != (e.birth != 0) {
				ownFail("key %d is in the map: %t", i, ok)
			}
		}
	}
	if len(o.m) != n {
		ownFail("len is %d, want %d", len(o.m), n)
	}
	o.iterate()
}

type (
	ownWide struct {
		i   int
		pad [20]int
	}
	// An ownFloat is not equal to itself if f is not a number.
	ownFloat struct {
		f float64
		i int
	}
	ownWideFloat struct {
		ownFloat
		pad [20]int
	}
)

func ownWideOf(i int) ownWide      { return ownWide{i, [20]int{19: ^i}} }
func (w ownWide) number() int      { return ownSame(w.i, ^w.pad[19]) }
func (f ownFloat) number() int     { return f.i }
func (w ownWideFloat) number() int { return ownSame(w.i, ^w.pad[19]) }

func ownSame(i, j int) int {
	if i != j {
		ownFail("a large key or element has parts of %d and %d", i, j)
	}
	return i
}

func ownFloatOf(i, n int) ownFloat {
	if i >= n {
		return ownFloat{math.NaN(), i}
	}
	return ownFloat{float64(i), i}
}

func ownInt(i int) int { return i }

var (
	ownMapSeed    = uint64(1)
	ownMapStrings []string
	ownMapInts    [1000]int
)

// ownTryMap applies random operations to a map with up to n keys, and as many
// that are not equal to themselves if there are some. It checks that nothing is
// left after the map is released.
func ownTryMap[K comparable, V any](name string, n int, nan bool, key func(i int) K, number func(K) int, elem func(int) V, value func(V) int) {
	// Use many maps, because a map only grows while it is young.
	for round := range 30 {
		size := n
		if nan {
			size = 2 * n
		}
		o := &ownMapModel[K, V]{
			key: key, number: number, elem: elem, value: value,
			n: n, entries: make([]ownMapEntry, n, size),
			rand: rand.New(rand.NewPCG(ownMapSeed, uint64(round))), steps: 12*n + 1000,
			wide: unsafe.Sizeof(*new(K)) > abi.MapMaxKeyBytes,
		}
		for i := range o.seen {
			o.seen[i] = make([]int, size)
		}
		ignored := readOwnIgnored()
		objects0, bytes0 := ownlive()
		hint := 0
		if round%3 == 1 {
			hint = o.rand.IntN(2 * n)
		}
		o.m = ownNewMap[K, V](hint)
		for o.steps > 0 {
			o.step()
		}
		o.check()

		objects1, _ := ownlive()
		c := maps.Clone(o.m)
		m := o.m
		for i := range n {
			if v, ok := c[key(i)]; ok != (o.entries[i].birth != 0) || ok && value(v) != o.want(o.entries[i]) {
				ownFail("%s: the copy has %d, %t for key %d", name, value(v), ok, i)
			}
		}
		o.m = c
		for range 1000 {
			o.steps = 1
			if o.rand.IntN(2) == 0 {
				o.put()
			} else {
				o.delete()
			}
		}
		ownreleaseany(c)
		if objects2, _ := ownlive(); objects2 != objects1 {
			ownFail("%s: %d objects are left of the copy", name, objects2-objects1)
		}
		ownreleaseany(m)
		if objects2, bytes2 := ownlive(); objects2 != objects0 || bytes2 != bytes0 {
			ownFail("%s: %d objects with %d bytes are left", name, objects2-objects0, bytes2-bytes0)
		}
		if got := readOwnIgnored(); got != ignored {
			ownFail("%s: ignored releases %+v, then %+v", name, ignored, got)
		}
	}
	fmt.Println(name, n)
}

// OwnMapModel compares maps with a model.
func OwnMapModel() {
	ownLimitTime()
	if s := os.Getenv("OWNMAP_SEED"); s != "" {
		seed, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			ownFail("%v", err)
		}
		ownMapSeed = seed
	}
	sizes := []int{6, 60, 700, 3000}
	if os.Getenv("RUNTIME_TEST_SHORT") != "" {
		sizes = sizes[:3]
	}
	for i := range 2 * sizes[len(sizes)-1] {
		ownMapStrings = append(ownMapStrings, "key "+strconv.Itoa(i))
	}
	for i := range ownMapInts {
		ownMapInts[i] = i
	}
	for _, n := range sizes {
		ownTryMap("int", n, false, ownInt, ownInt, ownInt, ownInt)
		ownTryMap("int32 to nothing", n, false,
			func(i int) int32 { return int32(i) }, func(k int32) int { return int(k) },
			func(int) struct{} { return struct{}{} }, func(struct{}) int { return 0 })
		ownTryMap("string to pointer", n, false,
			func(i int) string { return ownMapStrings[i] },
			func(k string) int { i, _ := strconv.Atoi(k[len("key "):]); return i },
			func(x int) *int { return &ownMapInts[x] }, func(p *int) int {
				if p == nil {
					return -1
				}
				return *p
			})
		ownTryMap("wide key", n, false, ownWideOf, ownWide.number, ownInt, ownInt)
		ownTryMap("wide element", n, false, ownInt, ownInt, ownWideOf, ownWide.number)
		ownTryMap("both wide", n, false, ownWideOf, ownWide.number, ownWideOf, ownWide.number)
		ownTryMap("NaN", n, true, func(i int) ownFloat { return ownFloatOf(i, n) }, ownFloat.number, ownInt, ownInt)
		wideFloat := func(i int) ownWideFloat { return ownWideFloat{ownFloatOf(i, n), [20]int{19: ^i}} }
		ownTryMap("NaN, wide key", n, true, wideFloat, ownWideFloat.number, ownInt, ownInt)
		ownTryMap("NaN, both wide", n, true, wideFloat, ownWideFloat.number, ownWideOf, ownWide.number)
	}
	for range 100 {
		ownTryNaN()
	}
	fmt.Println("OK")
}

// ownTryNaN adds keys that are not equal to themselves while an iterator is at a
// table whose keys have all been deleted, after the table was replaced. The new
// keys must not use the memory of those keys. See keyMemory in
// internal/runtime/maps.
func ownTryNaN() {
	const n = 50
	key := func(i int) ownWideFloat { return ownWideFloat{ownFloatOf(i, 2*n), [20]int{19: ^i}} }
	m := ownNewMap[ownWideFloat, int](0)
	for i := range n {
		m[key(i)] = i
	}
	first := true
	var seen [3 * n]bool
	for k, v := range m {
		i := k.number()
		if v != i {
			ownFail("range returned value %d for key %d", v, i)
		}
		if seen[i] {
			ownFail("range returned key %d twice", i)
		}
		seen[i] = true
		if first {
			first = false
			for i := range 2 * n {
				m[key(i)] = i
			}
			for i := range n {
				delete(m, key(i))
			}
			for i := 2 * n; i < 3*n; i++ {
				m[key(i)] = i
			}
		}
	}
	ownreleaseany(m)
}

// ownMapObjects returns the number and size of the objects of a map in which
// fill does something.
func ownMapObjects[K comparable, V any](fill func(m map[K]V)) (objects, bytes int64) {
	objects0, bytes0 := ownlive()
	m := ownNewMap[K, V](0)
	fill(m)
	objects1, bytes1 := ownlive()
	ownreleaseany(m)
	if objects2, bytes2 := ownlive(); objects2 != objects0 || bytes2 != bytes0 {
		ownFail("%T: %d objects with %d bytes are left of a map", m, objects2-objects0, bytes2-bytes0)
	}
	return objects1 - objects0, bytes1 - bytes0
}

// ownBound checks what a map needs that has had at most n entries at a time.
func ownBound[K comparable, V any](name string, n int, key func(i int) K) {
	var zero V
	// Compare with a copy, in which nothing waits for the release.
	var live, bytes int64
	ownMapObjects(func(m map[K]V) {
		for i := range n {
			m[key(i)] = zero
		}
		objects0, bytes0 := ownlive()
		c := maps.Clone(m)
		objects1, bytes1 := ownlive()
		ownreleaseany(c)
		live, bytes = objects1-objects0, bytes1-bytes0
	})

	report := func(what string, objects, size int64, factor float64) {
		fmt.Printf("%s, %d keys, %s: %d objects with %d bytes, the copy has %d with %d\n", name, n, what, objects, size, live, bytes)
		// The lists and the headers of the tables come on top.
		if float64(size) > factor*float64(bytes)+1000 {
			ownFail("this is too much")
		}
	}
	objects, size := ownMapObjects(func(m map[K]V) {
		for i := range n {
			m[key(i)] = zero
		}
	})
	report("filled once", objects, size, 2.2)
	objects, size = ownMapObjects(func(m map[K]V) {
		for range 50 {
			for i := range n {
				m[key(i)] = zero
			}
			clear(m)
		}
	})
	report("filled and cleared 50 times", objects, size, 2.2)
	objects, size = ownMapObjects(func(m map[K]V) {
		for i := range n {
			m[key(i)] = zero
		}
		for i := range 50 * n {
			delete(m, key(i))
			m[key(i+n)] = zero
		}
	})
	// The tables can grow because of deleted entries, as in any program.
	report("replaced 50 times", objects, size, 4.4)
}

// OwnMapBound checks that a map does not need more and more memory.
func OwnMapBound() {
	ownLimitTime()
	for _, n := range []int{5, 8, 9, 100, 1000, 5000} {
		ownBound[int, int]("int", n, ownInt)
		ownBound[int, [40]int]("wide element", n, ownInt)
		ownBound[ownWide, int]("wide key", n, ownWideOf)
	}
	fmt.Println("OK")
}

// OwnMapForms checks that the parts of a map that are not from ownalloc, and maps
// made in other ways, can be released.
func OwnMapForms() {
	ownLimitTime()
	fill := func(m map[int]ownWide, n int) {
		for i := range n {
			m[i] = ownWideOf(i)
		}
	}
	type wrapped struct {
		_ struct{}
		m [1]map[int]ownWide
	}
	for _, f := range []struct {
		name string
		do   func(n int)
	}{
		{"in the frame", func(n int) {
			m := make(map[int]ownWide)
			fill(m, n)
			ownreleaseany(m)
		}},
		{"in the frame with a hint", func(n int) {
			m := make(map[int]ownWide, n)
			fill(m, n)
			ownreleaseany(m)
		}},
		{"copy", func(n int) {
			m := make(map[int]ownWide)
			fill(m, n)
			c := maps.Clone(m)
			ownreleaseany(m)
			fill(c, 2*n)
			ownreleaseany(c)
		}},
		{"copies during an iteration", func(n int) {
			// The map also has memory of deleted entries.
			m := ownNewMap[ownWide, ownWide](0)
			for i := range n {
				m[ownWideOf(i)] = ownWideOf(i)
			}
			for i := 0; i < n; i += 3 {
				delete(m, ownWideOf(i))
			}
			var copies [3]map[ownWide]ownWide
			for k := range m {
				if i := k.i % 3; copies[i] == nil {
					copies[i] = maps.Clone(m)
				}
				if k.i < n {
					delete(m, k)
					m[ownWideOf(k.i+n)] = ownWideOf(k.i)
				}
			}
			ownreleaseany(m)
			for j, c := range copies {
				if c == nil {
					continue
				}
				for i := range n {
					c[ownWideOf(i)] = ownWideOf(i + j)
				}
				for i := range n {
					if e := c[ownWideOf(i)]; e.number() != i+j {
						ownFail("copy %d has %d for key %d", j, e.i, i)
					}
				}
				ownreleaseany(c)
			}
		}},
		{"in a struct", func(n int) {
			m := ownNewMap[int, ownWide](0)
			fill(m, n)
			w := wrapped{m: [1]map[int]ownWide{m}}
			ownreleaseany(w)
		}},
		{"reflect", func(n int) {
			m := reflect.MakeMap(reflect.TypeFor[map[int]ownWide]()).Interface().(map[int]ownWide)
			fill(m, n)
			ownreleaseany(m)
		}},
		{"nil", func(n int) {
			var m map[int]ownWide
			ownreleaseany(m)
			ownreleaseany(nil)
		}},
		{"stack moves", func(n int) {
			m := make(map[int]ownWide)
			fill(m, 3)
			ownDeep(100)
			fill(m, n)
			ownreleaseany(m)
		}},
	} {
		for _, n := range []int{0, 1, 8, 9, 100, 3000} {
			f.do(n) // for what the runtime allocates once
			objects0, bytes0 := ownlive()
			done := make(chan bool, 1)
			go func() { f.do(n); done <- true }()
			<-done
			ownReleaseChan(done)
			f.do(n)
			// The goroutine and its closure are left.
			objects1, bytes1 := ownlive()
			if objects1-objects0 > 1 {
				ownFail("%s, %d entries: %d objects with %d bytes are left", f.name, n, objects1-objects0, bytes1-bytes0)
			}
		}
	}
	// A map that existed when the packages were initialized is permanent.
	objects0, _ := ownlive()
	ownreleaseany(ownInvalid)
	if ownInvalid["Double"] == nil {
		ownFail("a permanent map was released")
	}
	if objects1, _ := ownlive(); objects1 != objects0 {
		ownFail("%d objects after the release of a permanent map, %d before", objects1, objects0)
	}
	ownMapCopies()
	fmt.Println("OK")
}

// ownMapCopies checks that the release of something that only looks like a map
// leaves the tables to the map that they belong to.
func ownMapCopies() {
	type header [6]uint64 // of a map
	type large struct {
		before uint64
		header
		after [20]uint64
	}
	for _, n := range []int{0, 1, 8, 9, 100, 3000} {
		m := ownNewMap[int, ownWide](0)
		for i := range n {
			m[i] = ownWideOf(i)
		}
		h := *(**header)(unsafe.Pointer(&m))
		same, wide, part := new(header), new([8]uint64), new(large)
		*same = *h
		copy(wide[:], unsafe.Slice(&h[0], len(wide))) // the whole object
		part.header = *h
		objects0, _ := ownlive()
		for _, p := range []unsafe.Pointer{unsafe.Pointer(same), unsafe.Pointer(wide), unsafe.Pointer(&part.header)} {
			ownreleaseany(*(*map[int]ownWide)(unsafe.Pointer(&p)))
		}
		if objects1, _ := ownlive(); objects0-objects1 != 3 {
			ownFail("the release of 3 copies of a map with %d entries frees %d objects", n, objects0-objects1)
		}
		for i := range n {
			if e := m[i]; e.number() != i {
				ownFail("a map with %d entries has %d for key %d after the release of copies", n, e.number(), i)
			}
		}
		ownreleaseany(m)
	}
}

//go:noinline
func ownDeep(n int) (sum int) {
	var frame [128]int
	if n > 0 {
		sum = ownDeep(n - 1)
	}
	return sum + frame[n&127]
}
