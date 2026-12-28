// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Weak checks that an object with weak pointers dies with its last claim, that
// they are nil from then on, and that nothing of them stays behind.
package main

import (
	"fmt"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unique"
	"unsafe"
	"weak"

	"progs/live"
)

// An item is valid if b is ^a. The size keeps items apart from most other objects.
type item struct {
	a, b int
	next *item
	self weak.Pointer[item]
	_    [8]int
}

type large [5000]item // has its own span

var (
	strong *item // the only claim on an item, where a test says so
	static item

	claims bool // an object dies with its last claim
	reused int  // new items at the address of an old one
)

//go:noinline
func newItem(a int) *item { return &item{a: a, b: ^a} }

func (p *item) valid() bool { return p.b == ^p.a }

// gone reports whether w is nil. Without claims, the collector has to run first.
func gone[T any](w weak.Pointer[T]) bool {
	for i := 0; w.Value() != nil; i++ {
		if claims || i == 10 {
			return false
		}
		runtime.GC()
	}
	return true
}

// eventually waits for something that another goroutine does.
func eventually(ok func() bool) bool {
	for start := time.Now(); !ok(); time.Sleep(20 * time.Microsecond) {
		if time.Since(start) > 10*time.Second {
			return false
		}
		if !claims {
			runtime.GC()
		}
	}
	return true
}

//go:noinline
func use(w weak.Pointer[item], a int) {
	p := w.Value()
	strong = nil // p has the only claim now
	live.Churn()
	live.Check(p != nil && p.a == a && p.valid(), "value")
	live.Check(w.Value() == p, "second value")
	live.Check(weak.Make(p) == w, "weak pointer from the value")
}

func basic(i int) {
	strong = newItem(i)
	w := weak.Make(strong)
	live.Check(w.Value() == strong, "value of a live object")
	live.Check(w == weak.Make(strong), "equal weak pointers")
	strong.self = w // no cycle, since it has no claim on the object
	use(w, i)
	live.Check(gone(w), "nil after the last claim")
	live.Churn()
	live.Check(w.Value() == nil, "still nil")

	var zero weak.Pointer[item]
	live.Check(zero.Value() == nil && zero == weak.Make[item](nil) && w != zero, "zero value")
	s := weak.Make(&static)
	live.Check(s.Value() == &static && s == weak.Make(&static), "static variable")
}

var saved uintptr

// save sets saved to the address of the item. In a variable of the function that
// compares it, the address would keep the item until then.
//
//go:noinline
func save() { saved = uintptr(unsafe.Pointer(strong)) }

// again uses the memory of an object for another one while there is a weak pointer
// to the old one.
func again(i int) {
	strong = newItem(i)
	save()
	addr := saved
	old, same := weak.Make(strong), weak.Make(strong)
	strong = nil
	live.Check(gone(old), "nil after the last claim")
	strong = newItem(i + 1)
	if uintptr(unsafe.Pointer(strong)) == addr {
		reused++
	}
	live.Check(old.Value() == nil, "weak pointer to the old object")
	w := weak.Make(strong)
	live.Check(w != old && old == same, "weak pointers to two generations")
	live.Check(w.Value() == strong && old.Value() == nil, "values of two generations")
	strong = nil
	live.Check(gone(w) && w != old && old == same, "both objects are dead")
}

//go:noinline
func useField(w weak.Pointer[int], b int) {
	p := w.Value()
	strong = nil // the pointer to the field has the only claim now
	live.Churn()
	live.Check(p != nil && *p == b, "value of a field")
}

func fields(i int) {
	strong = newItem(i)
	w, a, b := weak.Make(strong), weak.Make(&strong.a), weak.Make(&strong.b)
	live.Check(a != b && b == weak.Make(&strong.b), "weak pointers to fields")
	live.Check(a.Value() == &strong.a && b.Value() == &strong.b, "values of fields")
	useField(b, ^i)
	live.Check(gone(w) && gone(a) && gone(b) && a != b, "all are nil at once")

	s := make([]int, 10)
	first, last := weak.Make(&s[0]), weak.Make(&s[9])
	live.Check(first != last && last.Value() == &s[9], "elements")
	s = nil
	live.Check(gone(first) && gone(last), "elements of a dead array")
}

// others has objects that the runtime frees in another way.
func others(i int) {
	if i%16 == 0 {
		l := new(large)
		l[4999].a = i
		w, last := weak.Make(l), weak.Make(&l[4999])
		live.Check(w.Value() == l && last.Value().a == i, "large object")
		runtime.KeepAlive(l)
		l = nil
		live.Check(gone(w) && gone(last), "dead large object")
	}
	t := time.NewTimer(time.Hour)
	w := weak.Make(t)
	live.Check(w.Value() == t, "timer")
	t.Stop()
	t = nil
	live.Check(gone(w), "dead timer")
}

type result struct {
	p *item
	w weak.Pointer[item]
}

// isBack checks the object that a finalizer has sent. Its frame has a claim until it
// returns.
//
//go:noinline
func isBack(back chan result, cleaned chan bool, old weak.Pointer[item], i int) weak.Pointer[item] {
	r := <-back
	live.Churn()
	live.Check(len(cleaned) == 0, "cleanup of an object that is back")
	live.Check(r.p.a == i && r.p.valid() && r.w.Value() == r.p, "object that is back")
	live.Check(old.Value() == nil && weak.Make(r.p) == r.w, "old weak pointer")
	return r.w
}

// finalized has an object that dies twice. Only the second time is it free, and
// only then the cleanup runs.
func finalized(i int) {
	back := make(chan result, 1)
	cleaned := make(chan bool, 1)
	strong = newItem(i)
	old := weak.Make(strong)
	field := weak.Make(&strong.b)
	runtime.AddCleanup(strong, func(w weak.Pointer[item]) {
		cleaned <- w.Value() == nil
	}, old)
	runtime.SetFinalizer(strong, func(p *item) {
		live.Check(old.Value() == nil && field.Value() == nil, "nil before the finalizer")
		w := weak.Make(p)
		live.Check(w != old && w.Value() == p, "weak pointer after the finalizer")
		back <- result{p, w}
	})
	strong = nil
	live.Check(gone(old) && gone(field), "nil as soon as the finalizer is queued")
	w := isBack(back, cleaned, old, i)
	live.Check(eventually(func() bool { return w.Value() == nil }), "dead again")
	if claims {
		live.Check(<-cleaned, "weak pointer in a cleanup")
	}
}

// The cache is the example in the documentation of AddCleanup and package weak.
var (
	cache   sync.Map // map[int]weak.Pointer[item]
	created atomic.Int64
)

func cached(key int) *item {
	var fresh *item
	for {
		value, ok := cache.Load(key)
		if !ok {
			if fresh == nil {
				fresh = newItem(key)
				created.Add(1)
			}
			w := weak.Make(fresh)
			value, ok = cache.LoadOrStore(key, w)
			if !ok {
				runtime.AddCleanup(fresh, func(key int) { cache.CompareAndDelete(key, w) }, key)
				return fresh
			}
		}
		if p := value.(weak.Pointer[item]).Value(); p != nil {
			return p
		}
		// The cleanup has not run yet.
		cache.CompareAndDelete(key, value)
	}
}

func caches(i int) {
	p := cached(i % 7)
	live.Check(p == cached(i%7) && p.a == i%7 && p.valid(), "cached item")
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			q := cached(i%7 + 1)
			live.Check(q.a == i%7+1 && q.valid(), "item from several goroutines")
		})
	}
	wg.Wait()
	runtime.KeepAlive(p)
}

func uniques(i int) {
	for j := range 10 {
		s := fmt.Sprint("value ", i, j)
		u, v := unique.Make(s), unique.Make(s)
		live.Check(u == v && u.Value() == s, "unique string")
	}
	type key struct {
		a int
		s string
	}
	u := unique.Make(key{i, "x"})
	live.Churn()
	live.Check(u == unique.Make(key{i, "x"}) && u != unique.Make(key{i + 1, "x"}), "unique struct")

	// The cleanup of each link leaves the next one without a handle.
	chain := link{a: i}
	for j := range 5 {
		chain = link{unique.Make(chain), i + j}
	}
	live.Churn()
	n := 0
	for l := chain; l.next != (unique.Handle[link]{}); l = l.next.Value() {
		n++
	}
	live.Check(n == 5, "chain of handles")
}

type link struct {
	next unique.Handle[link]
	a    int
}

// together makes weak pointers to one object in several goroutines, which then
// race the last claim.
func together(i int) {
	p := newItem(i)
	var made [3]weak.Pointer[item]
	var start, wg sync.WaitGroup
	start.Add(1)
	for j := range made {
		wg.Go(func() {
			start.Wait()
			made[j] = weak.Make(p)
		})
	}
	start.Done()
	wg.Wait()
	live.Check(made[0] == made[1] && made[1] == made[2] && made[0].Value() == p, "weak pointers from several goroutines")
}

func round(i int) {
	basic(i)
	again(i)
	fields(i)
	others(i)
	finalized(i)
	caches(i)
	uniques(i)
	together(i)
}

// duel lets goroutines call Value at the moment when another one gives up the last
// claim.
func duel[T any](d time.Duration, fresh func(int) *T, valid func(*T, int) bool) {
	const readers = 3
	var (
		round, ready, done atomic.Int64
		alive, dead        atomic.Int64
		w                  weak.Pointer[T] // written before round
		wg                 sync.WaitGroup
	)
	for r := range readers {
		wg.Go(func() {
			for n := int64(1); ; n++ {
				for round.Load() != n {
					if round.Load() < 0 {
						return
					}
					runtime.Gosched()
				}
				ready.Add(1)
				for range int(n) % 50 * (r + 1) {
					ready.Load()
				}
				if p := w.Value(); p == nil {
					dead.Add(1)
				} else {
					live.Check(valid(p, int(n)), "value in a race")
					live.Check(weak.Make(p) == w, "weak pointer in a race")
					live.Check(valid(p, int(n)), "value after that")
					alive.Add(1)
				}
				done.Add(1)
			}
		})
	}
	n := 0
	for start := time.Now(); time.Since(start) < d; {
		n++
		p := fresh(n)
		w = weak.Make(p)
		ready.Store(0)
		done.Store(0)
		round.Store(int64(n))
		for ready.Load() < readers {
			runtime.Gosched()
		}
		live.Check(valid(p, n), "value before the last claim") // which ends here
		for done.Load() < readers {
			runtime.Gosched()
		}
		live.Check(!claims || w.Value() == nil, "nil after the race")
	}
	round.Store(-1)
	wg.Wait()
	fmt.Printf("weak: %d races, values %d, nil %d\n", n, alive.Load(), dead.Load())
	live.Check(!claims || alive.Load() > 0 && dead.Load() > 0, "both results in the races")
}

// storm lets goroutines replace items while others use the weak pointers to them, so
// that memory is in use again at once.
func storm(d time.Duration) {
	var slots [8]struct {
		sync.Mutex
		w weak.Pointer[item]
		a int // of the item
	}
	var alive, dead atomic.Int64
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Go(func() {
			start := time.Now()
			for n := g; n%256 != 0 || time.Since(start) < d; n++ {
				p := newItem(n)
				s := &slots[(n*7+g)%len(slots)]
				s.Lock()
				s.w, s.a = weak.Make(p), n
				s.Unlock()
				for j := range slots {
					s := &slots[j]
					s.Lock()
					w, a := s.w, s.a
					s.Unlock()
					if q := w.Value(); q == nil {
						dead.Add(1)
					} else {
						// A new item at the same address has another number.
						live.Check(q.a == a && q.valid(), "value in the storm")
						alive.Add(1)
					}
				}
				live.Check(p.a == n && p.valid(), "own item in the storm")
			}
		})
	}
	wg.Wait()
	for i := range slots {
		live.Check(gone(slots[i].w), "nil after the storm")
	}
	fmt.Printf("weak: storm, values %d, nil %d\n", alive.Load(), dead.Load())
}

func main() {
	w := weak.Make(newItem(0))
	claims = w.Value() == nil

	procs := runtime.GOMAXPROCS(4)
	duel(2*time.Second, newItem, func(p *item, n int) bool { return p.a == n && p.valid() })
	duel(time.Second, func(n int) *large {
		l := new(large)
		l[0], l[4999] = item{a: n}, item{a: n}
		return l
	}, func(l *large, n int) bool { return l[0].a == n && l[4999].a == n })
	storm(2 * time.Second)
	runtime.GOMAXPROCS(procs)

	live.Main("weak", round)
	if claims && reused == 0 {
		fmt.Println("weak: FAIL: no memory was used again")
		os.Exit(1)
	}
	fmt.Printf("weak: claims %t, %d items at an old address, %d cached\n", claims, reused, created.Load())
}
