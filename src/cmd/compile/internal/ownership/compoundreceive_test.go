// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

// Use an explicit two-statement receive as an oracle for each operator.
// Each input is typed so arithmetic wraps at the width of the channel element.
func TestCompoundReceiveIntegers(t *testing.T) {
	dir := setup(t)
	var source, calls strings.Builder
	source.WriteString("package main\n")
	for i, typ := range []string{"byte", "rune", "int8", "uint8", "int16", "uint16", "int32", "uint32", "int64", "uint64", "int", "uint", "uintptr"} {
		fmt.Fprintf(&source, "type W%d %s\nfunc f%d(x W%d) bool {\n", i, typ, i, i)
		fmt.Fprintf(&source, "a:=make(chan W%d,2);b:=make(chan W%d,2); want:=x;\n", i, i)
		for _, op := range []string{"+", "-", "*", "&", "|", "^", "&^"} {
			for _, operand := range []string{"^x", "x | 3"} {
				fmt.Fprintf(&source, "a<-%s;b<-%s;(x)%s=(<-(a));{v:=<-b;want%s=v};if x!=want{return false}\n", operand, operand, op, op)
			}
		}
		source.WriteString("a<-7;close(a);x=3;x*=<-a;if x!=21{return false};x*=<-a;return x==0}\n")
		fmt.Fprintf(&calls, "if !f%d(93) || !f%d(1){return}\n", i, i)
	}
	fmt.Fprintf(&source, "func main(){%sprintln(\"pass\")}\n", calls.String())
	write(t, dir, "main.go", source.String())
	compareOutputs(t, dir, "pass\n")
}

func TestCompoundReceiveHandoff(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

type word int8

func worker(c chan word, x word) {
	read := func() word { return x }
	for i := range 3 {
		if x += <-c; i == 1 {
			c <- read()
			continue
		}
		x &^= <-c
		c <- read()
	}
}
func main() {
	ch := make(chan word)
	go worker(ch, 126)
	var x word = 1
	for i := range 3 {
		ch <- 3
		if i != 1 {
			ch <- 2
		}
		x *= <-ch
	}
	if x == -108 {
		println("pass")
	}
}
`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		if len(flags) != 0 {
			checkHandoffSymbols(t, filepath.Join(dir, "app"), "runtime.ownershipExchangeCore")
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil || string(out) != "pass\n" {
			t.Fatalf("run %v: %v %q", flags, err, out)
		}
	}
}

func TestCompoundReceiveControlFlow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

type input chan int

func buffered() (x int) {
	ch := make(input, 2)
	ch <- 7
	ch <- 3
	close(ch)
	x = 5
	x -= <-ch
	{
		x := 4
		x &^= <-ch
		if x != 4 {
			return 0
		}
	}
	return x
}
func worker(ch chan<- int) {
	for i := range 3 {
		ch <- i + 1
	}
}
func main() {
	x := buffered()
	ch := make(chan int)
	go worker(ch)
	for range 3 {
		x += <-ch
		continue
	}
	if x == 4 {
		println("pass")
	}
}
`)
	compareOutputs(t, dir, "pass\n")
}

func TestCompoundReceiveReject(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"division", "x:=1;x/=<-ch", "unsupported compound receive operator"},
		{"remainder", "x:=1;x%=<-ch", "unsupported compound receive operator"},
		{"left shift", "x:=1;x<<=<-ch", "unsupported compound receive operator"},
		{"right shift", "x:=1;x>>=<-ch", "unsupported compound receive operator"},
		{"field", "var x struct{v int};x.v+=<-ch", "requires a named local integer"},
		{"pointer", "x:=new(int);*x+=<-ch", "requires a named local integer"},
		{"indexed", "var x [1]int;x[0]+=<-ch", "requires a named local integer"},
		{"map", "x:=make(map[int]int);x[0]+=<-ch", "requires a named local integer"},
		{"faulting sibling", "x:=1;x+=x/x + <-ch", "unsupported expression RECV"},
		{"empty", "x:=1;<-ch;x+=<-ch", "channel receive may block"},
		{"conditional private", "x:=1;if x>0{x+=<-ch}", "direct statement in the defining block"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc main(){ch:=make(chan int,1);ch<-3;"+tc.body+"}")
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.want) {
				t.Fatalf("want %q: %v\n%s", tc.want, err, out)
			}
		})
	}
}
