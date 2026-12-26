// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// Slice formation precedes a later call, but ordinary arithmetic
// follows it. Print a marker to check both order and multiplicity.
func TestArgumentOrder(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"bound", "use(a[:step(&i)])", "step/1\nstep/caught\nstep/0\n"},
		{"string", `println(len("ab"[:step(&i)]))`, "step/1\nstep/caught\nstep/0\n"},
		{"bound division", "use(a[1/i:step(&i)])", "caught\nstep/caught\nstep/caught\n"},
		{"measured bound", "println(len(a[:step(&i)]))", "step/1\nstep/caught\nstep/0\n"},
		{"index", "println(a[step(&i)])", "step/21\nstep/caught\nstep/42\n"},
		{"after load", "println(42/i,step(&i))", "step/42 1\nstep/14 3\nstep/caught\n"},
		{"before load", "println(step(&i),42/i)", "step/1 42\nstep/3 14\nstep/caught\n"},
		{"later mutation", "show(a[:i],step(&i))", "step/0 1\nstep/2 3\ncaught\n"},
		{"two calls", "show(a[:step(&i)],step(&i))", "step/step/1 2\nstep/caught\nstep/step/0 1\n"},
		{"three bounds", "use(a[step(&i):step(&i):step(&i)])", "step/step/step/caught\nstep/step/step/caught\nstep/step/step/1\n"},
		{"named low", "use(a[i:step(&i)])", "step/0\nstep/caught\nstep/0\n"},
		{"computed low", "use(a[i-1+1:step(&i)])", "step/1\nstep/caught\nstep/caught\n"},
		{"index after call", "println(a[i],step(&i))", "step/21 1\nstep/caught\nstep/42 0\n"},
		{"length before call", "println(len(a[:i]),step(&i))", "step/0 1\nstep/2 3\ncaught\n"},
		{"late division", "println(42/i,len(a[:step(&i)]))", "step/42 1\nstep/caught\nstep/caught\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "main.go", `package main
//go:noinline
func step(i *int)int{*i++;print("step/");return *i}
//go:noinline
func use(a []int){println(len(a))}
//go:noinline
func show(a []int, i int){println(len(a),i)}
func run(i int){
 a:=make([]int,2)
 a[0]=42;a[1]=21
 defer func(){if recover()!=nil{println("caught")}}()
 `+tc.body+`
}
func main(){run(0);run(2);run(-1)}`)
			checkProfiles(t, d, tc.want)
		})
	}
}
