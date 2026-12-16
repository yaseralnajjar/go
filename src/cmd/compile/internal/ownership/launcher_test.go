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

func TestLauncherBranches(t *testing.T) {
	for _, tc := range []struct{ name, tail, main string }{
		{"guard", "if n<0{return 0};return <-c+1", "if run(41)==42 && mark(){println(42)}"},
		{"taken", "if n>0{return <-c};return <-c+1", "if run(42)>=42 && mark(){println(42)}"},
		{"both", "if n==42{return <-c}else{return 0}", "if !(run(42)<42) && mark(){println(42)}"},
		{"nested", "if n<1{return 0}else if n<42{return <-c+1}else{return 2}", "if run(41)!=42||!mark(){return};println(42)"},
		{"dead return", "return <-c;return n", "if run(42)==42&&mark(){println(42)}"},
		{"scope", "{x:=<-c;if x<42{return 0};return x}", "if run(42)==42&&mark(){println(42)}"},
		{"guard chain", "if n<0{return 0};if n==42{return <-c};return 1", "if run(42)==42&&mark(){println(42)}"},
		{"sequence", "x:=<-c;if x<0{return 1};if x>0{return x};return 2", "x:=run(42);if x==42&&mark(){println(x)}"},
		{"rebind", "if n<0{return 0};n=<-c;if n==42{return n};return 1", "n:=42;if run(n)==n&&mark(){println(n)}"},
		{"early", "if n==42{return <-c};x:=<-c;return x-1", "if run(42)!=0||mark(){println(42)}"},
		{"skip", "if <-c==42{return n};return 0", "if run(42)<0&&mark(){return};println(42)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func send(c chan int,n int){c<-n}
func run(n int) int{c:=make(chan int);go send(c,n);`+tc.tail+`}
func mark()bool{println("mark");return true}
func main(){`+tc.main+`}`)
			want := "mark\n42\n"
			if tc.name == "early" || tc.name == "skip" {
				want = "42\n"
			}
			checkProfiles(t, dir, want)
		})
	}
}

func TestLauncherBranchesReject(t *testing.T) {
	const checkResult = "if run(42)==42{println(1)}"
	for _, tc := range []struct{ name, tail, main string }{
		{"right conjunction", "return <-c", "if check() && run(42)==42{println(1)}"},
		{"right disjunction", "return <-c", "if !check() || run(42)==42{println(1)}"},
		{"right comparison", "return <-c", "if value()==run(42){println(1)}"},
		{"loop", "for range n{if n>0{return <-c}};return 0", checkResult},
		{"defer", "if n==42{defer println(1);return <-c};return 2", checkResult},
		{"nested exit", "if n>1{if n==42{return <-c}};return 2", checkResult},
		{"fallible", "if n>0{return <-c/n};return n", checkResult},
		{"second use", "return <-c", "if run(42)==42 && run(43)==43{println(1)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func send(c chan int,n int){c<-n}
func run(n int) int{c:=make(chan int);go send(c,n);`+tc.tail+`}
func check()bool{println("check");return false}
func value()int{println("check");return 42}
func main(){`+tc.main+`}`)
			rejectProfiles(t, dir)
		})
	}
}
