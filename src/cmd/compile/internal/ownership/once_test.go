// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"strings"
	"testing"
)

func TestOnce(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"first caller", `o:=sync.Once{}; n:=0; o.Do(func(){v:=21;if v>0{n+=2*v}}); o.Do(func(){n++}); println(n)`, "42"},
		{"empty", `var o sync.Once; n:=0; o.Do(func(){}); o.Do(func(){n++}); println(n)`, "0"},
		{"new declaration", `n:=0; for range 7{var o sync.Once; for range 6{o.Do(func(){n++})}}; println(n)`, "7"},
		{"concurrent", `var o sync.Once; var w sync.WaitGroup; n:=0; for range 16{w.Go(func(){o.Do(func(){n++})})}; w.Wait(); println(n)`, "1"},
		{"published results", `var o sync.Once; var w sync.WaitGroup; n:=0; var a [8]int; for i:=range 8{w.Go(func(){o.Do(func(){n++});a[i]=n})};w.Wait();println(a[0],a[7],n)`, "1 1 1"},
		{"captured input", `var o sync.Once; var w sync.WaitGroup; n:=0; for i:=range 16{w.Go(func(){o.Do(func(){n=i+1})})}; w.Wait(); println(n>0 && n<=16)`, "true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"sync\"\nfunc main(){"+tc.body+"}")
			checkProfiles(t, dir, tc.want+"\n")
		})
	}
}

func TestOncePublication(t *testing.T) {
	dir := setup(t)
	write(t, dir, "config/config.go", `package config
import "sync"

type settings struct{ factor, limit int }
var once sync.Once
var cache settings

func Limit() int {
	once.Do(func() {
		cache.factor++
		cache.limit = 42
	})
	return cache.factor * cache.limit
}`)
	write(t, dir, "main.go", `package main
import (
	"example.org/check/config"
	"sync"
)

func main() {
	var wg sync.WaitGroup
	var values [16]int
	for i := range values {
		wg.Go(func(){ values[i] = config.Limit() })
	}
	wg.Wait()
	for _, v := range values {
		if v != 42 { println("invalid value") }
	}
	println(config.Limit())
}`)
	checkProfiles(t, dir, "42\n")
}

func TestOnceWorkerReads(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("sync"; "sync/atomic")

func main() {
	var o sync.Once
	var wg sync.WaitGroup
	var sum atomic.Int64
	n := 0
	for range 16 {
		wg.Go(func() {
			o.Do(func(){ n++ })
			sum.Add(int64(n))
		})
	}
	wg.Wait()
	println(sum.Load(), n)
}`)
	checkProfiles(t, dir, "16 1\n")
}

func TestOnceIndependent(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"

var a, b sync.Once
var x, y int
func main() {
	a.Do(func(){ x=5 })
	b.Do(func(){ y=7 })
	a.Do(func(){ x=8 })
	for range 3 { a.Do(func(){ x++ }); println(x,y) }
}`)
	checkProfiles(t, dir, "5 7\n5 7\n5 7\n")
}

func TestOnceReject(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"copy", `p:=o; p.Do(func(){})`, "stable private declaration"},
		{"alias", `p:=&o; p.Do(func(){})`, "stable private declaration"},
		{"defer", `defer o.Do(func(){})`, "stable private declaration"},
		{"launch", `go o.Do(func(){})`, "stable private declaration"},
		{"recursive", `o.Do(func(){o.Do(func(){})})`, "Once"},
		{"return", `o.Do(func(){return})`, "synchronous initializer"},
		{"panic", `o.Do(func(){panic(42)})`, "critical section"},
		{"channel", `c:=make(chan int,1); o.Do(func(){c<-42})`, "critical section"},
		{"read before", `println(n); o.Do(func(){n=42}); println(n)`, "outside its critical section"},
		{"conditional", `if n==0{o.Do(func(){n=42})}; println(n)`, "outside its critical section"},
		{"different guard", `o.Do(func(){n=42}); other.Do(func(){n++}); println(n)`, "critical section"},
		{"mutable", `o.Do(func(){n=42}); n++; println(n)`, "outside its critical section"},
		{"address", `o.Do(func(){n=42}); p:=&n; *p=7; println(n)`, "critical section"},
		{"outside worker", `var wg sync.WaitGroup; v:=0; for range 8{wg.Go(func(){o.Do(func(){v++});v++})};wg.Wait();println(v)`, "outside its critical section"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync"
var o, other sync.Once
var n int
func main(){`+tc.body+"}")
			rejectProfilesWith(t, dir, tc.want)
		})
	}
}

func TestOnceDeclaration(t *testing.T) {
	dir := setup(t)
	run, _ := archiveCommands(t, dir)
	for _, tc := range []struct{ fields, method string }{
		{"done uint32; m Mutex", "Do(f func(int))"},
		{"done uint32; m Mutex", "Do(f func() int)"},
		{"done uint32; m Mutex", "Do(f func()) {}"},
		{"done uint32; m Mutex", "Go(f func())"},
		{"done uint32", "Do(f func())"},
		{"done *int; m Mutex", "Do(f func())"},
		{"done uint32; m uint32", "Do(f func())"},
	} {
		write(t, dir, "invalid.go", "package sync\ntype Mutex struct{state uint32; _ uint32}\ntype Once struct{"+tc.fields+"}\nfunc(o *Once) "+tc.method+"\n")
		out, err := run(testenv.GoToolPath(t), "tool", "compile", "-ownership", "-std", "-complete", "-p", "sync", "-o", "invalid.a", "invalid.go")
		if err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
			t.Errorf("%s, %s: %v %s", tc.fields, tc.method, err, out)
		}
	}
}

func TestOnceFunc(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"call sites", `n:=0;f:=sync.OnceFunc(func(){k:=21;if k>0{n+=2*k}});g:=f; if n!=0{f()};g();f();println(n)`, "42"},
		{"per declaration", `n:=0;for range 7{f:=sync.OnceFunc(func(){n++});g:=f;g();f()};println(n)`, "7"},
		{"independent", `x,y:=0,0; f:=sync.OnceFunc(func(){x++});g:=sync.OnceFunc(func(){y++});f();g();f();g();println(x,y)`, "1 1"},
		{"captured at use", `n,k:=0,1;f:=sync.OnceFunc(func(){n=k});k=42;f();k++;f();println(n)`, "42"},
		{"worker argument", `n:=0;f:=sync.OnceFunc(func(){i:=41;n+=i+1}); g:=f; var w sync.WaitGroup;for range 32{w.Go(g)};w.Wait();f();println(n)`, "42"},
		{"worker capture", `n:=0;f:=sync.OnceFunc(func(){n++});var w sync.WaitGroup;var a [8]int;for i:=range a{w.Go(func(){f();a[i]=n})};w.Wait();println(a[0],a[7],n)`, "1 1 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"sync\"\nfunc main(){"+tc.body+"}")
			checkProfiles(t, dir, tc.want+"\n")
		})
	}
}

func TestOnceFuncPublication(t *testing.T) {
	dir := setup(t)
	write(t, dir, "config/config.go", `package config
import "sync"

var count int
var load = sync.OnceFunc(func(){count++})
var other = load

func Read() int { load(); return count }
func ReadAgain() int { other(); return count }
`)
	write(t, dir, "main.go", `package main
import (
 "example.org/check/config"
 "sync"
)
func main(){
 var w sync.WaitGroup
 var values [16]int
 for i:=range values{
  w.Go(func(){values[i]=config.Read()})
 }
 w.Wait()
 println(config.ReadAgain(),values[0],values[15])
}`)
	checkProfiles(t, dir, "1 1 1\n")
}

func TestOnceFuncReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"replace", `f:=sync.OnceFunc(func(){n++});f=func(){n--};f()`},
		{"replace copy", `f:=sync.OnceFunc(func(){n++});g:=f;g=f;g()`},
		{"saved address", `f:=sync.OnceFunc(func(){n++});p:=&f;(*p)()`},
		{"defer", `f:=sync.OnceFunc(func(){n++});defer f()`},
		{"panic", `f:=sync.OnceFunc(func(){panic(n)});f()`},
		{"indirect fault", `f:=sync.OnceFunc(func(){n=10/n});f()`},
		{"blocking", `c:=make(chan int);f:=sync.OnceFunc(func(){c<-n});f()`},
		{"outside guard", `f:=sync.OnceFunc(func(){n++});var wg sync.WaitGroup;for range 8{wg.Go(func(){f();n++})};wg.Wait()`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"sync\"\nfunc main(){n:=0;"+tc.body+";println(n)}")
			rejectProfiles(t, dir)
		})
	}
}

func TestOnceNamedActions(t *testing.T) {
	for _, init := range []struct{ name, decl, call string }{
		{"factory", "var load=sync.OnceFunc(fill)", "load()"},
		{"method", "var cell sync.Once", "cell.Do(fill)"},
	} {
		t.Run(init.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "config/config.go", `package config
import "sync"
var n int
func fill(){x:=21;n+=2*x}
`+init.decl+`
func Get()int{`+init.call+`;return n}
func Again()int{`+init.call+`;return n}
`)
			write(t, dir, "main.go", `package main
import "example.org/check/config"
func main(){println(config.Get(),config.Again())}`)
			checkProfiles(t, dir, "42 42\n")
		})
	}
}

func TestOnceHelperOutsideGuard(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"
var n int
func fill(){n++}
var load = sync.OnceFunc(fill)
func main(){load();fill();println(n)}`)
	rejectProfiles(t, dir)
}
