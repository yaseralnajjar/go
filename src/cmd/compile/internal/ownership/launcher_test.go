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
