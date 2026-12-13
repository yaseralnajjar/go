// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestLocalRecovery(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func next(p *int) int { *p++; return *p }
func report(p *int) { if *p == 1 { println("evaluated") } }
func inner() {
	defer func() { if recover()!=nil { println("inner") } }()
	panic(false)
}
func f(i int) {
	n:=0
	defer report(&n)
	defer func() { if recover()!=nil { println("wrong") } }()
	defer println("after")
	defer func() { if recover()!=nil { println("caught") } }()
	defer inner()
	if i==1 { panic(next(&n)) }
	if i==2 { panic("value") }
	println("normal")
}
func main(){ f(0); f(1); f(2) }`)
	compareOutputs(t, dir, "normal\ninner\nafter\ninner\ncaught\nafter\nevaluated\ninner\ncaught\nafter\n")
}

func TestLocalRecoveryReject(t *testing.T) {
	const guard = `defer func(){ if recover()!=nil { println("caught") } }();`
	for _, tc := range []struct{ name, code, want string }{
		{"unhandled callee", "func fail(){panic(1)};func main(){" + guard + "fail()}", "panic requires"},
		{"late", "func main(){panic(1);" + guard + "}", "panic requires"},
		{"conditional", "func main(){b:=true;if b{" + guard + "};panic(1)}", "panic requires"},
		{"owner payload", "func main(){" + guard + "p:=new(int); panic(p)}", "scalar or constant string"},
		{"nil payload", "func main(){" + guard + "panic(nil)}", "scalar or constant string"},
		{"result", "func f()int{" + guard + "panic(1)};func main(){_=f()}", "panic requires"},
		{"handler can panic", "func main(){defer func(){ if recover()!=nil {panic(2)} }();panic(1)}", "panic requires"},
		{"captures", "func main(){x:=0;defer func(){if recover()!=nil{x++}}();panic(1)}", "defer requires a named function"},
		{"else effects", "func main(){defer func(){if recover()!=nil{}else{println(1)}}();panic(1)}", "defer requires a named function"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.code)
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want %q: %v\n%s", tc.want, err, out)
			}
		})
	}
}

func TestEmptyRecovery(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func f() {
	defer func(){ if recover()!=nil {println("wrong")} }()
	defer func(){ if recover()!=nil {} }()
	panic(true)
}
func main(){ f(); println("pass") }`)
	compareOutputs(t, dir, "pass\n")
}

func TestRecoveryDrainsRange(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func report(n int) { if n==1 {println("one")}; if n==0 {println("zero")} }
func main() {
	defer func(){ if recover()!=nil { println("caught") } }()
	for i:=range 3 {
		defer report(i)
		if i==1 { panic(i) }
	}
}`)
	compareOutputs(t, dir, "one\nzero\ncaught\n")
}
