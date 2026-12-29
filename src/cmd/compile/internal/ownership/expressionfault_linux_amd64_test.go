// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"path/filepath"
	"testing"
)

func TestExpressionFaultRelease(t *testing.T) {
	const src = `package main
//go:noinline
func page(i int)*[2048]int{p:=new([2048]int);p[0]=i;return p}
func run(i,j,d int,skip bool){
 a:=page(1)
 b:=page(2)
 s:="AB"
 defer func(){if recover()!=nil{println("pass")}}()
 if skip || s[i]==65 && (int(s[j])+1)/d>0 {
  if a[0]+b[0]==3{println("pass")}
 }
}
`
	for _, tc := range []struct{ name, args string }{
		{"skip", "9,9,0,true"},
		{"first", "-1,9,0,false"},
		{"second", "0,2,0,false"},
		{"third", "0,1,0,false"},
		{"success", "0,1,1,false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", src+"func main(){run("+tc.args+")}")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 write -2 -1")
			}
		})
	}
}

// Verify that the live owner is released once, with exactly the writes
// performed before each exit. run(1) succeeds and run(0) fails.
func TestOperandOrderRelease(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		normal, failed   uint64
	}{
		{"late load", "return 42/(*p-20)+leaf.Next(p)", "63", 21, 20},
		{"loaded divisor", "return 42/(*p-19)", "42", 20, 19},
		{"remainder", "return 42%(leaf.Next(p)-20)", "0", 21, 20},
		{"index", "return a[leaf.Next(p)-21]", "7", 21, 20},
		{"nested index", "return a[1/(leaf.Next(p)-20)]", "9", 21, 20},
		{"parallel", "x,y:=leaf.Next(p),42/(*p-20);return x+y", "63", 21, 20},
		{"shift", "x:=2;x<<=leaf.Next(p)-21;return x", "2", 21, 20},
		{"compound", "x:=42;x/=leaf.Next(p)-20;return x", "42", 21, 20},
		{"conditional", "if n>0||42/(leaf.Next(p)-20)>0{return *p};return 0", "20", 20, 20},
		{"logical", "if n==0&&a[leaf.Next(p)-21]!=0{return 0};return *p", "20", 20, 20},
		{"callee", "return 42/leaf.Add(p,n==0)+leaf.Next(p)", "23", 21, 19},
		{"later failure", "return 42/(leaf.Next(p)-20)+leaf.Add(p,n==0)", "64", 21, 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", newLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(n int)int{
 p:=leaf.Cell(19+n)
 a:=[2]int{7,9}
 _=a
 `+tc.body+`
}
func main(){
 defer func(){if recover()!=nil{println("ok")}}()
 x:=run(1)
 if x==`+tc.want+`{run(0)}
}`)
			checkReplacementLedger(t, dir, 8, []uint64{tc.normal, tc.failed}, 1)
		})
	}
}

// Record the destination itself at release. A failed store leaves the
// previous value live. Failure of a later store keeps the earlier write.
func TestOrderedStoreRelease(t *testing.T) {
	for _, tc := range []struct {
		name, body     string
		normal, failed uint64
	}{
		{"index", "a[step(&n)-2]=15", 15, 12},
		{"source", "a[n-2]=step(&n)", 2, 12},
		{"increment", "a[n-1]++", 13, 12},
		{"compound", "a[step(&n)-2]+=n", 14, 12},
		{"divide", "a[0]/=2*(step(&n)-1)", 6, 12},
		{"shift", "a[0]<<=2*n-1", 24, 12},
		{"first", "a[n-1],a[0]=7,8", 8, 12},
		{"second", "a[0],a[n-1]=7,8", 8, 7},
		{"late divide", "a[0],a[0]=7,6/n", 6, 7},
		{"late remainder", "a[0],a[0]=7,6%n", 0, 7},
		{"late shift", "a[0],a[0]=7,2<<(n-1)", 2, 7},
		{"late index", "a[0],a[1/n-1]=7,8", 8, 7},
		{"two writes", "a[0],a[0],a[0]=7,8,6/n", 6, 8},
		{"saved read", "a[0],a[0]=7,a[n-1]+1", 13, 12},
		{"saved index", "a[0],a[a[n-1]-12]=7,8", 8, 12},
		{"addressed", "a[0],a[0]=step(&n),6/(n-1)", 6, 12},
		{"saved divisor", "a[0],n,a[0]=7,9,6/n", 6, 12},
		{"first fault", "a[0],a[0],a[0]=7,6/n,a[n-1]", 12, 12},
		{"before stores", "a[0],a[0]=7,checked(n)", 1, 12},
		{"after calls", "a[0],a[n-2]=step(&n),n+2", 4, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
//go:noinline
func cell()*[1]int{a:=new([1]int);a[0]=12;return a}
func step(i *int)int{*i++;return *i}
func checked(n int)int{return 1/n}
func run(n int)int{
 a:=cell()
 `+tc.body+`
 return a[0]
}
func main(){
 defer func(){if recover()!=nil{println("ok")}}()
 x:=run(1)
 if x==`+fmt.Sprint(tc.normal)+`{run(0)}
}`)
			checkReplacementLedger(t, dir, 8, []uint64{tc.normal, tc.failed}, 1)
		})
	}
}
