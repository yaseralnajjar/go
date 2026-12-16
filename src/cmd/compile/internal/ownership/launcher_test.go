// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestEntryLauncher(t *testing.T) {
	const start = `package main
func send(c chan int){c<-42}
func launch(c chan int){go send(c)}
`
	for _, tc := range []struct{ name, src string }{
		{"direct", `func run(){c:=make(chan int);go send(c);n:=<-c;if n==42{println("ok")}}
func main(){run()}`},
		{"returned receive", `func run()int{c:=make(chan int);go launch(c);return <-c}
func main(){if run()==42{println("ok")}}`},
		{"returned name", `func run()int{c:=make(chan int);go launch(c);i:=<-c;return i}
func main(){if run()!=42{println("bad")}else{i:="ok";println(i)}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", start+tc.src)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestEntryLauncherReject(t *testing.T) {
	const before = `package main
func send(c chan int){c<-42}
func run()int{c:=make(chan int);go send(c);return <-c}
`
	for _, tc := range []struct{ name, src string }{
		{"repeated", `func main(){run();run()}`},
		{"loop", `func main(){for range 2{run()}}`},
		{"alias", `func main(){f:=run;println(f())}`},
		{"deferred", `func main(){defer run()}`},
		{"recursive main", `func main(){if run()==42{main()}}`},
		{"second reference", `func main(){if run()==42{run()}}`},
		{"nested call", `func main(){if run()==42{f()}};func f(){run()}`},
		{"indirect use", `func main(){if run()==42{f:=run;println(f())}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", before+tc.src)
			rejectProfiles(t, dir)
		})
	}
}

func TestBooleanLauncher(t *testing.T) {
	for _, tc := range []struct{ name, result string }{
		{"receive", "return <-a==42"},
		{"test", "x:=<-a; return x!=41 && x==42"},
		{"disjunction", "x:=<-a; return x==41 || x==42"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func send(a chan int){a<-42}
func run() bool {a:=make(chan int); go send(a); `+tc.result+`}
func main(){if (run()){println("ok")}}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestLauncherParameters(t *testing.T) {
	const helper = `package main
func send(c chan int, n int){c<-n}
func run(a,b int)int {
 a++
 c:=make(chan int)
 go send(c,a+b)
 return <-c
}
`
	for _, tc := range []struct{ name, source string }{
		{"condition", `if run(20,21)==42{println("ok")}`},
		{"new local", `n:=run(20,21);if n==42{println("ok")}`},
		{"reused local", `n:=20;n=run(n,n+1);if n==42{println("ok")}`},
		{"copies", `n:=21;v:=run(n,n);if v==43&&n==21{println("ok")}`},
		{"shadow", `a,b:=20,21;c:=run(a,b);if c==42&&a==20&&b==21{println("ok")}`},
		{"postlude", `n:=20;if run(n,21)!=42{return};println("ok")`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", helper+"func main(){"+tc.source+"}")
			checkProfiles(t, dir, "ok\n")
		})
	}
}
func TestLauncherParametersReject(t *testing.T) {
	const helper = `package main
func send(c chan int,n int){c<-n}
func run(n int)int{c:=make(chan int);go send(c,n);return <-c}
func effect() int{println("effect");return 42}
`
	for _, tc := range []struct{ name, source string }{
		{"loop", `for range 2 {v:=run(7);println(v)}`},
		{"branch", `if effect()==42{v:=run(1);println(v)}`},
		{"repeated", `v:=run(1);w:=run(2);println(v,w)`},
		{"address", `n:=42;p:=&n;v:=run(n);println(v,*p)`},
		{"jump", `n:=2;again:v:=run(n);n--;if n>0{goto again};println(v)`},
		{"closure", `f:=func(){println("f")};v:=run(1);f();println(v)`},
		{"defer", `defer println(42);v:=run(1);println(v)`},
		{"call argument", `v:=run(effect());println(v)`},
		{"alias", `f:=run;v:=f(1);println(v)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", helper+"func main(){"+tc.source+"}")
			rejectProfiles(t, dir)
		})
	}
}
