// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Panics and Goexit in deferred functions that a return runs, one in the other,
// with stacks that grow in between.
package main

import (
	"iter"
	"runtime"

	lib "progs/ru_lib"
)

func grow(n int) int {
	var a [100]int
	a[n%100] = n
	if n > 0 {
		return grow(n-1) + a[(n+1)%100]
	}
	return a[0]
}

// level has deferred functions that call level, and the last one calls end.
//
//go:noinline
func level(d, size int, x *lib.Item, end func()) (r *lib.Item) {
	for i := range 2 {
		y := lib.New(d*10 + i)
		y.Next = x
		defer func() {
			if d == 0 {
				if i == 0 {
					grow(size)
					end()
				}
			} else {
				r = level(d-1, size, y, end)
			}
			lib.Use(y)
		}()
	}
	return x
}

//go:noinline
func catches(d, size int, x *lib.Item, end func()) (r *lib.Item) {
	for i := range 3 {
		y := lib.New(d + i)
		y.Next = x
		defer func() {
			if i == 1 {
				if e, ok := recover().(*lib.Item); ok {
					r = lib.New(e.V + y.V)
				}
			}
			if i > 1 || d == 0 {
				r = level(d, size, y, end)
			}
		}()
	}
	return x
}

func fails() { panic(lib.New(100)) }

//go:noinline
func seq(v int, end func()) iter.Seq[*lib.Item] {
	return func(yield func(*lib.Item) bool) {
		x := lib.New(v)
		for range 2 {
			defer func() { lib.Use(x) }()
		}
		if yield(x) {
			level(1, 20, x, end)
		}
	}
}

func pulls(v int, end func()) (n int) {
	next, stop := iter.Pull(seq(v, end))
	x, _ := next()
	n = x.V
	lib.Caught(func() {
		_, ok := next()
		if ok {
			n = -1
		}
	})
	stop()
	return n
}

func main() {
	var cases []lib.Case
	add := func(name string, f func(v int) bool) { cases = append(cases, lib.Case{Name: name, F: f}) }
	for _, size := range []int{0, 60} {
		for d := range 4 {
			name := string(rune('0'+d)) + string(rune('0'+size/10))
			add("panic "+name, func(v int) bool {
				return lib.Panics(func() { level(d, size, lib.New(v), fails) })
			})
			add("panic, new stack "+name, func(v int) (ok bool) {
				lib.Go(func() { ok = lib.Panics(func() { level(d, size, lib.New(v), fails) }) })
				return ok
			})
			add("goexit "+name, func(v int) bool {
				back := false
				lib.Go(func() { level(d, size, lib.New(v), runtime.Goexit); back = true })
				return !back
			})
			add("return "+name, func(v int) bool {
				return level(d, size, lib.New(v), func() {}) != nil
			})
			add("caught inside "+name, func(v int) bool {
				ok := false
				lib.Go(func() { lib.Caught(func() { catches(d, size, lib.New(v), fails) }); ok = true })
				return ok
			})
			add("panic, then goexit "+name, func(v int) bool {
				back := false
				lib.Go(func() {
					defer lib.Use(lib.New(v))
					lib.Caught(func() {
						catches(d, size, lib.New(v), func() { defer runtime.Goexit(); fails() })
					})
					back = true
				})
				return !back
			})
			add("goexit, then panic "+name, func(v int) bool {
				back := false
				lib.Go(func() {
					lib.Caught(func() {
						catches(d, size, lib.New(v), func() {
							defer func() { recover() }()
							defer fails()
							runtime.Goexit()
						})
					})
					back = true
				})
				return !back
			})
		}
	}
	add("pull", func(v int) bool { return pulls(v, func() {}) == v })
	add("pull, panic", func(v int) bool { return pulls(v, fails) == v })
	add("pull, goexit", func(v int) (ok bool) {
		lib.Go(func() {
			ok = true
			pulls(v, runtime.Goexit)
			ok = false
		})
		return ok
	})
	lib.Run("ru_returns", cases)
}
