// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"strings"
	"testing"
)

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
		{"folded reference", `func main(){run();if false{run()}}`},
		{"recursive wrapper", `func f(){run();f()};func main(){f()}`},
		{"named result", `func f()(x int){x=run();return};func main(){f()}`},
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
		{"conditional second call", `v:=run(1);if v>0{w:=run(2);println(v,w)}`},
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

// The same leaf can have several direct callers and each caller can be
// executed more than once. Locals, argument snapshots and results belong
// to one invocation. A discarded result must still perform its receive.
func TestLaunchGraph(t *testing.T) {
	const start = `package main
func send(c chan int,n int){c<-n}
`
	const launch = start + `func launch(c chan int,n int){go send(c,n)}
`
	const run = launch + `func run(n int)int{n++;c:=make(chan int);launch(c,n);return <-c}
`
	for _, tc := range []struct{ name, code, want string }{
		{"shared callee", run + `
func left(n int)int{return run(n)}
func right(n int)int{x:=run(n+1);return x+1}
func main(){x:=left(1);y:=right(x);z:=left(y);println(x,y,z)}`, "2 5 6\n"},
		{"discarded", launch + `
func run(n int)int{c:=make(chan int);launch(c,n);x:=<-c;println(x);return x}
func twice(n int){run(n);run(n+1)}
func main(){twice(1);twice(3)}`, "1\n2\n3\n4\n"},
		{"separate frames", start + `
func f(){c:=make(chan int);go send(c,42);println(<-c)}
func main(){f();f()}`, "42\n42\n"},
		{"reuse", launch + `
func main(){c:=make(chan int);launch(c,3);n:=<-c;launch(c,n+1);println(n,<-c)}`, "3 4\n"},
		{"continuations", run + `
func main(){x:=run(1);if run(x)==3 {println(x)};y:=run(0);println(y)}`, "2\n1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tc.code)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestLaunchGraphBudget(t *testing.T) {
	dir := setup(t)
	var b strings.Builder
	b.WriteString(`package main
func send(c chan int){c<-42}
func f0(){c:=make(chan int);go send(c);<-c}
`)
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&b, "func f%d(){f%d();f%d()}\n", i, i-1, i-1)
	}
	b.WriteString("func main(){f40()}")
	write(t, dir, "main.go", b.String())
	rejectProfilesWith(t, dir, "launch call graph exceeds the checked expansion budget")
}

func TestLaunchImported(t *testing.T) {
	dir := setup(t)
	write(t, dir, "work/work.go", `package work
func send(c chan int,n int){c<-n}
func next(n int)int{return n+1}
func Launch(c chan int,n int){go send(c,next(n))}
`)
	write(t, dir, "stage/stage.go", `package stage
import "example.org/check/work"
func Run(n int)int{c:=make(chan int);work.Launch(c,n);return <-c}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/stage"
func wrap(n int)int{return stage.Run(n)}
func main(){a:=wrap(3);b:=wrap(a+1);println(a,b)}`)
	checkProfiles(t, dir, "4 6\n")
}

func TestLaunchImportedReject(t *testing.T) {
	for _, tc := range []struct{ name, source, body string }{
		{"alias", "func Start(a,b chan int){go send(a);b<-1}", "work.Start(c,c)"},
		{"reassign", "func Start(a,b chan int){a=b;go send(a)}", "d:=make(chan int);work.Start(c,d)"},
		{"close", "func Start(a chan int){go send(a)}", "close(c);work.Start(c)"},
		{"function value", "func Start(a chan int){go send(a)}", "f:=work.Start;p:=&f;(*p)(c)"},
		{"defer", "func Start(a chan int){go send(a)}", "defer work.Start(c)"},
		{"branch", "func Start(a chan int){go send(a)}", "if len(c)==0{work.Start(c)}"},
		{"worker", "func Start(a chan int){go send(a)}", "go work.Start(c)"},
		{"recursive", "func Start(a chan int){go send(a);Start(a)}", "work.Start(c)"},
		{"package state", "var x int;func Start(a chan int){x++;go send(a)}", "work.Start(c)"},
		{"hidden transfer", "func Start(a chan int,p *int){go send(a);*p++}", "x:=1;work.Start(c,&x)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "work/work.go", `package work
func send(c chan int){c<-1}
`+tc.source)
			write(t, dir, "main.go", `package main
import "example.org/check/work"
func main(){c:=make(chan int);`+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestLaunchImportedPolling(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", "package leaf; func Wait() {for{}}")
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func send(c chan int){leaf.Wait();c<-42}
func start(c chan int){go send(c)}
func run(){c:=make(chan int);start(c);<-c}
func main(){run();run()}`)
	checkPolledHelper(t, dir)
}

// A selected dependency can export an obligation to check a body.
// It cannot supply a machine-code entry for the launcher. In particular,
// the same signature must not authorize use as a worker.
func TestLaunchArchive(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	tool := testenv.GoToolPath(t)
	write(t, dir, "leaf.go", `package leaf
func send(c chan int,n int){c<-n}
func Start(c chan int,n int){go send(c,n)}`)
	write(t, dir, "roots", "ownershiproots Start\n")
	write(t, dir, "imports", "packagefile leaf=leaf.a\n")
	if out, err := run(tool, "tool", "compile", "-complete", "-ownership", "-p", "leaf", "leaf.go"); err == nil || !strings.Contains(out, "ownership: goroutines are unsupported") {
		t.Fatalf("unchecked standalone launcher: %v\n%s", err, out)
	}
	must(tool, "tool", "compile", "-complete", "-ownership", "-p", "leaf", "-importcfg", "roots", "-o", "leaf.a", "leaf.go")
	if out := must(tool, "tool", "nm", "leaf.a"); strings.Contains(out, "leaf.Start") || !strings.Contains(out, " T leaf.send") {
		t.Fatalf("unexpected launch archive symbols:\n%s", out)
	}
	write(t, dir, "main.go", `package main
import "leaf"
func main(){c:=make(chan int);go leaf.Start(c,1);println(<-c)}`)
	if out, err := run(tool, "tool", "compile", "-complete", "-ownership", "-p", "main", "-importcfg", "imports", "main.go"); err == nil || !strings.Contains(out, "launch helper requires a synchronous call") {
		t.Fatalf("called launch template directly: %v\n%s", err, out)
	}
}

func TestGuardedEntry(t *testing.T) {
	const common = `package main
func probe(i int)int{println(i);return i}
func run(x int,c chan int){c<-x}
func finish(){println("done")}
`
	const launch = `c:=make(chan int);go run(n,c);println(<-c)`
	for _, tc := range []struct{ name, body, want string }{
		{"then", "if n:=probe(1); n>0{" + launch + "}", "1\n1\n"},
		{"else", "if n:=probe(2); n<0{println(0)}else{" + launch + "}", "2\n2\n"},
		{"skip", "if n:=probe(3); n<0{" + launch + "}else{println(0)}", "3\n0\n"},
		{"stop", "if n:=probe(4); n>0{return}else{" + launch + "}", "4\n"},
		{"nested", "if probe(5)>0{if n:=probe(6);n>0{" + launch + "}}", "5\n6\n6\n"},
		{"chain", "if probe(7)<0{return}else if n:=probe(8);n>0{" + launch + "}", "7\n8\n8\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", common+"func main(){defer finish();"+tc.body+"}")
			checkProfiles(t, dir, tc.want+"done\n")
		})
	}
}

func TestGuardedEntryReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"continuation", "if check(){go run(c)};println(<-c)"},
		{"loop", "for check(){if check(){go run(c)}}"},
		{"multiple arms", "if check(){go run(c)}else{go run(c)}"},
		{"closed channel", "close(c);if check(){go run(c)}"},
		{"competing closes", "go finish(c);if check(){go finish(c)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func check()bool{return true}
func run(c chan int){c<-1}
func finish(c chan int){close(c)}
func main(){c:=make(chan int);`+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}
