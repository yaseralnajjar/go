// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// A copied slice header keeps the old length and capacity. Only
// an append past that capacity separates the two backing arrays.
func TestDeferredSliceGrowth(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"nil", "var s []int;defer show(s);s=append(s,1);show(s)", "1 1\nnil\n"},
		{"empty spread", "var s []int;defer show(s);s=append(s,s...)", "nil\n"},
		{"empty make", "s:=make([]int,0);defer show(s);s=append(s,1)", "empty\n"},
		{"literal", "s:=[]int{1};defer show(s);s=append(s,2);s[0]=7;show(s)", "2 7\n1 1\n"},
		{"element", "s:=make([]int,1);s[0]=1;if len(s)>0{defer read(&s[0])};s=append(s,2);s[0]=7", "1\n"},
		{"shared", "s:=make([]int,1,4);defer show(s);s=append(s,2);s[0]=7", "1 7\n"},
		{"truncate", "s:=[]int{1,2,3};defer show(s);s=s[:0];s=append(s,7);s=append(s,2,3,4);s[0]=9", "3 7\n"},
		{"spread", "s:=[]int{1};s=append(s,2,3,4,5,6,7,8);defer show(s);s=append(s,s...);s[0]=9;show(s)", "16 9\n8 1\n"},
		{"repeated", "s:=[]int{1};s=append(s,2,3,4,5,6,7,8);defer show(s);defer bump(s);s=append(s,9);s[0]=7", "8 2\n"},
		{"generations", "s:=[]int{1};s=append(s,2,3,4,5,6,7,8);defer show(s);s=append(s,s...);s[0]=2;defer show(s);s=append(s,s...);s[0]=9;show(s)", "32 9\n16 2\n8 1\n"},
		{"recovery", "s:=[]int{1};defer func(x []int){recover();show(x)}(s);s=append(s,2);s[0]=9;panic(1)", "1 1\n"},
		{"return", "s:=[]int{1};s=append(s,2,3,4,5,6,7,8);if len(s)>0{defer show(s);s=append(s,9);s[0]=7;return}", "8 1\n"},
		{"snapshot", "b:=[]byte{65};b=append(b,66,67,68,69,70,71,72);defer text(b);x:=string(b);println(x)", "ABCDEFGH\n65\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func read(p *int){println(*p)}
func text(b []byte){if len(b)>0{println(b[0])}}
func bump(s []int){if len(s)>0{s[0]++}}
func show(s []int){
 if s==nil{println("nil")}else if len(s)>0{println(len(s),s[0])}else{println("empty")}
}
func main(){`+tc.body+`}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestDeferredSliceCapacity(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func show(s []int){if len(s)>0{println(len(s),cap(s),s[0])}}
//go:noinline
func early(){var s []int;s=append(s,1);defer show(s);s=append(s,2);s[0]=2;show(s)}
//go:noinline
func middle(){var s []int;s=append(s,1);s=append(s,2);defer show(s);s=append(s,3);s[0]=2;show(s)}
//go:noinline
func late(){var s []int;s=append(s,1);s=append(s,2);s=append(s,3);defer show(s);s=append(s,4);s[0]=2;show(s)}
//go:noinline
func literal(){s:=[]int{1};s=append(s,2);s=append(s,3);defer show(s);s=append(s,4);s[0]=2;show(s)}
func main(){early();middle();late();literal()}`)
	for _, flags := range [][]string{nil, {"-gcflags=all=-l"}, {"-gcflags=all=-N -l"}} {
		compareAppendOutput(t, dir, flags...)
	}
}

func TestDeferredSliceField(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", sliceRecordDecl+`
func show(b []byte){println(len(b),head(b))}
func main(){
 p:=&Item{Data:[]byte{1}}
 defer show(p.Data)
 p.Data=append(p.Data,2,3,4,5,6,7,8)
 p.Data[0]=2
 defer show(p.Data)
 p=new(Item)
}`)
	checkProfiles(t, dir, "8 2\n1 1\n")
}

func TestDeferredSliceWorker(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func done(s []int){if len(s)>0{println(s[0])}else{println(0)}}
func work(out chan<- int){
 defer close(out)
 var s []int
 if len(s)==0{defer done(s)}
 s=append(s,1,2,3,4,5,6,7,8)
 defer done(s)
 s=append(s,s...)
 s[0]=9
}
func main(){out:=make(chan int);go work(out);for range out{}}`)
	checkProfiles(t, dir, "1\n0\n")
}
