// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"path/filepath"
	"testing"
)

func TestForwardingRange(t *testing.T) {
	for _, tc := range []struct{ name, decl, body, want string }{
		{"named", `func seq(yield func(int)bool){for i:=range 4{if !yield(i){return}}}`, `
 for j:=range seq{if j==1{continue};defer println(j);if j==2{break}}
 for j:=range seq{print(j)}
 println("!")`, "0123!\n2\n0\n"},
		{"array", "", `a:=[3]int{10,20,30}
 for v:=range func(yield func(int)bool){for _,n:=range a{if !yield(n){break}}}{
  defer println(v)
  a[2]=90
 }`, "30\n20\n10\n"},
		{"slice", "", `a:=[]int{10,20,30}
 for v:=range func(yield func(int)bool){for _,n:=range a{if !yield(n){return}}}{
  defer println(v)
  a[2]=90
 }`, "90\n20\n10\n"},
		{"pair", "", `a:=[2]int{10,20}
 for i,v:=range func(y func(int,int)bool){for j,n:=range a{if !y(j,n){return}}}{
  defer println(i,v)
 }`, "1 20\n0 10\n"},
		{"discard", "", `a:=[2]int{41,42}
 for i,_:=range func(y func(int,int)bool){for k,v:=range a{if !y(k,v){return}}}{println(i)}`, "0\n1\n"},
		{"index", "", `a:=[2]int{41,42}
 for i:=range func(y func(int)bool){for k,_:=range a{if !y(k){return}}}{defer println(i)}`, "1\n0\n"},
		{"zero", `func ticks(next func()bool){for range 3{if !next(){return}}}`, `
 for range ticks{defer print("x")}
 print("!")`, "!xxx"},
		{"negative", "", `n:=-2
 for i:=range func(y func(int)bool){for k:=range n{if !y(k){return}}}{println(i)}
 println("done")`, "done\n"},
		{"shadow", "", `n:=3
 for n:=range func(y func(int)bool){for n:=range n{if !y(n){return}}}{defer println(n)}
 println(n)`, "3\n2\n1\n0\n"},
		{"change source", "", `n:=3
 for i:=range func(y func(int)bool){for k:=range n{if !y(k){return}}}{n=0;print(i)}
 println(n)`, "0120\n"},
		{"replay", `
 func seq(next func(int)bool){for i:=range 5{if !next(i){return}}}
 func show(n int){print(n);if n==2{panic(2)}}
 func run(){
  defer func(){if recover()!=nil{println("!")}}()
  for i:=range seq{defer show(i);if i==3{panic(1)}}
 }`, "run()", "3210!\n"},
		{"return", `
 func seq(next func(int)bool){for i:=range 4{if !next(i){return}}}
 func run()int{
  for i:=range seq{defer print(i);if i==2{return i+40}}
  return 0
 }`, "println(run())", "21042\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			if tc.decl != "" {
				write(t, dir, "seq.go", "package main\n"+tc.decl)
			}
			write(t, dir, "main.go", "package main\nfunc main(){"+tc.body+"}")
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestForwardingRangeReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"ignored stop", `for i:=range func(y func(int)bool){for n:=range 3{y(n)}}{defer println(i);break}`},
		{"continue", `for i:=range func(y func(int)bool){for n:=range 3{if !y(n){continue}}}{defer println(i)}`},
		{"inverted", `for i:=range func(y func(int)bool){for n:=range 3{if y(n){return}}}{defer println(i)}`},
		{"update", `for i:=range func(y func(int)bool){for n:=range 3{if !y(n+1){return}}}{defer println(i)}`},
		{"same name", `for i:=range func(y func(int)bool){for n:=range 3{if n:=n+1;!y(n){return}}}{defer println(i)}`},
		{"side effect", `for i:=range func(y func(int)bool){for n:=range 3{if !y(n){return}else{println(n)}}}{defer println(i)}`},
		{"defer", `for i:=range func(y func(int)bool){defer println(0);for n:=range 3{if !y(n){return}}}{defer println(i)}`},
		{"duplicate", `for i,j:=range func(y func(int,int)bool){for n:=range 3{if !y(n,n){return}}}{defer println(i,j)}`},
		{"swap", `a:=[2]int{3,4};for i,j:=range func(y func(int,int)bool){for k,v:=range a{if !y(v,k){return}}}{defer println(i,j)}`},
		{"assignment", `var v int;for i:=range func(y func(int)bool){for v=range 3{if !y(v){return}}}{defer println(i)};println(v)`},
		{"yield alias", `for i:=range func(y func(int)bool){call:=y;for n:=range 3{if !call(n){return}}}{defer println(i)}`},
		{"indirect", `seq:=func(y func(int)bool){for n:=range 3{if !y(n){return}}};for i:=range seq{defer println(i)}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc main(){"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

// The type of the callback disappears during fusion. Its references
// still have to satisfy the same source restrictions as any other type.
func TestForwardingRangeSource(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `
package main
import ("runtime";"sync")
func main(){
 var wg sync.WaitGroup
 wg.Go(func(){runtime.Goexit()})
 wg.Wait()
 var a [1][5]int
 for v:=range func(y func([len(runtime.GOARCH)]int)bool){
  for _,r:=range a{if !y(r){return}}
 }{println(v[0])}
}
`)
	rejectProfilesWith(t, dir, "runtime.GOARCH is unsupported")
}

// Fusion must preserve both the element read and the frame in which
// recover runs. Each ordinary program exposes a change in either one.
func TestForwardingRangeFrame(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"nil array", `package main
func main(){
 defer func(){if recover()!=nil{println("caught")}}()
 var a *[1]int
 for i,_:=range func(y func(int,int)bool){
  for k,v:=range a {if !y(k,v){return}}
 }{println("miss",i)}
}
`, "caught\n"},
		{"recover", `package main
func main(){
 defer func(){if recover()!=nil{println("outer")}}()
 defer func(){for i:=range func(y func(int)bool){for k:=range 1{if !y(k){return}}}{
  if recover()!=nil{println("inner",i)}
 }}()
 panic(3)
}
`, "outer\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tc.src)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != tc.want {
				t.Fatalf("ordinary run: %v %q, want %q", err, out, tc.want)
			}
			rejectProfiles(t, dir)
		})
	}
}
