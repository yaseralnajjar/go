// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestLiveViewGrowth(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"copy", "v:=s;s=append(s,9);s[0]=7;show(v);show(s)", "8 1\n9 7\n"},
		{"spread", "v:=s;s=append(s,v...);v[0]=9;show(v);show(s)", "8 9\n16 1\n"},
		{"reslice", "v:=s[2:5];s=append(s,9);s[2]=10;show(v)", "3 3\n"},
		{"projection", "v:=s[1:6:7];w:=v[1:4];s=append(s,9);s[2]=10;show(w)", "3 3\n"},
		{"late projection", "v:=s[1:6:7];s=append(s,9);w:=v[1:4];s[2]=10;show(w)", "3 3\n"},
		{"capacity", "v:=s;s=s[:0];s=append(s,9);show(v);show(s)", "8 9\n1 9\n"},
		{"two readers", "v:=s;w:=s[1:];s=append(s,s...);v[1]=10;show(w);show(v)", "7 10\n8 1\n"},
		{"two generations", "v:=s;s=append(s,v...);s[0]=2;w:=s;s=append(s,w...);s[0]=3;show(v);show(w);show(s)", "8 1\n16 2\n32 3\n"},
		{"loop", "v:=s;for range 4{s=append(s,v...);s[0]++};show(v);show(s)", "8 1\n40 5\n"},
		{"join", "v:=s;if len(v)>0{s=append(s,9);s[0]=4};show(v)", "8 1\n"},
		{"defer", "v:=s;defer show(s);s=append(s,9);v[0]=6;show(s)", "9 1\n8 6\n"},
		{"unwind", "defer func(){recover()}();v:=s;s=append(s,9);s[0]=7;show(v);panic(1)", "8 1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
//go:noinline
func show(a []int){if len(a)>0{println(len(a),a[0])}}
func main(){
 var s []int
 s=append(s,1,2,3,4,5,6,7,8)
 `+tc.body+`
}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestLiveFrameViewGrowth(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"repeated header", "s:=leaf.New();for range 2{t:=s;s=append(s,1);println(len(t))}", "7\n8\n"},
		{"repeated empty", "s:=leaf.New();for range 2{v:=s[:0];s=append(s,1);println(leaf.Sum(v))}", "0\n0\n"},
		{"same allocation", "s:=leaf.New();v:=s;s=append(s,9);s[0]=7;show(v)", "7 7\n"},
		{"spare capacity", "s:=leaf.New();v:=s[:0];s=append(s,9);println(leaf.Sum(v))", "0\n"},
		{"full allocation", "s:=leaf.Full();s[0]=1;v:=s;s=append(s,9);s[0]=7;show(v)", "8 1\n"},
		{"loop", "s:=leaf.Full();s[0]=1;v:=s;for range 2{show(v);s=append(s,9);s[0]=7}", "8 1\n8 1\n"},
		{"clone", "s:=leaf.Full();s[0]=1;b:=leaf.Clone(s);v:=b[:];b=append(b,2);b[0]=7;show(v)", "8 1\n"},
		{"multiple", "s:=leaf.Full();s[0]=1;v:=s[:4];w:=s;s=append(s,2);s[0]=7;show(w);show(v)", "8 1\n4 1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/main.go", fixedLeaf+`
//go:noinline
func Full()[]Word{return make([]Word,8)}
func Clone(s []Word)[]Word{return append([]Word(nil),s...)}
`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
//go:noinline
func show(s []leaf.Word){if len(s)>0{println(len(s),s[0])}}
func main(){`+tc.body+`}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestLiveViewOperations(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"large", "s:=make([]byte,65537);v:=s[:];s=append(s,1);s[0]=9;println(v[0])", "0\n"},
		{"branch snapshot", "var b []byte;b=append(b,65);if len(b)>0{v:=b[:];b=append(b,7);s:=string(v);println(s)}", "A\n"},
		{"snapshot", "var b []byte;b=append(b,65);v:=b[:];b=append(b,7);s:=string(v);println(s)", "A\n"},
		{"snapshot loop", "var b []byte;b=append(b,65);v:=b[:];for range 3{s:=string(v);println(s);b=append(b,7)}", "A\nA\nA\n"},
		{"aggregate", "var r record;a:=input();a[0].x=42;v:=a[:];a=append(a,r);a[0].x=7;if len(v)>0{println(v[0].x)}", "42\n"},
		{"repeated record", "var r record;a:=input();for range 2{v:=a[:];a=append(a,r);a[0].x++;if len(v)>0{println(v[0].x)}}", "0\n2\n"},
		{"repeated large", "s:=make([]byte,65537);for range 2{v:=s[:];s=append(s,1);s[0]++;println(v[0])}", "0\n2\n"},
		{"repeated snapshot", "var b []byte;b=append(b,65);for range 2{if len(b)>0{v:=b[:];b=append(b,66);s:=string(v);println(s)}}", "A\nAB\n"},
		{"nested snapshot", "var b []byte;b=append(b,65);for range 2{v:=b[:];for range 3{s:=string(v);println(s);b=append(b,66)}}", "A\nA\nA\nABBB\nABBB\nABBB\n"},
		{"repeated clone", "b:=clone([]int{7});for range 2{v:=b;b=append(b,2);println(v[0])}", "7\n7\n"},
		{"repeated clone view", "b:=clone([]int{7});for range 2{v:=b[:];b=append(b,2);println(v[0])}", "7\n7\n"},
		{"nested clone", "b:=clone([]int{7});for range 2{v:=b[:];for range 2{println(v[0]);b=append(b,2)}}", "7\n7\n7\n7\n"},
		{"repeated copy to view", "var s []byte;s=append(s,1);for range 2{v:=s[:];s=append(s,2);println(copy(v,s))}", "1\n2\n"},
		{"repeated copy from view", "var s []byte;s=append(s,1);for range 2{v:=s[:];s=append(s,2);println(copy(s,v))}", "1\n2\n"},
		{"repeated clear", "var s []byte;s=append(s,1);for range 2{v:=s[:];s=append(s,2);clear(v);println(v[0])}", "0\n0\n"},
		{"clone header", "b:=clone([]int{7});v:=b;b=append(b,2);b[0]=42;println(v[0])", "7\n"},
		{"clone slice", "b:=clone([]int{7});v:=b[:];b=append(b,2);b[0]=42;println(v[0])", "7\n"},
		{"clone loop", "b:=clone([]int{7});v:=b[:];for range 2{println(v[0]);b=append(b,2);b[0]++}", "7\n7\n"},
		{"copy to view", "var s []byte;s=append(s,1);v:=s[:];s=append(s,2);copy(v,s[1:]);println(v[0])", "2\n"},
		{"copy from view", "var s []byte;s=append(s,1);v:=s[:];s=append(s,2);copy(s[1:],v);println(s[1])", "1\n"},
		{"clear", "var s []byte;s=append(s,1);v:=s[:];s=append(s,2);clear(v);println(v[0])", "0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type record struct{x,y,z int32}
func input()[]record{return make([]record,1024)}
func clone(s []int)[]int{return append([]int{},s...)}
func main(){`+tc.body+`}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

// A conversion can reserve more capacity than make([]byte,len(s)).
// The first write can reach a previously saved alias even if neither
// the reader nor the writer ever calls cap.
func TestPrivateGrowthReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"converted", "v:=b[:];b=append(b,2);if len(b)>0{b[0]=66};if len(v)>0{println(v[0])}"},
		{"spread", "v:=b;b=append(b,b...);if len(b)>0{b[0]=66};show(v)"},
		{"deferred", "defer show(b);b=append(b,2);if len(b)>0{b[0]=66}"},
		{"conditional", "if yes{defer show(b)};b=append(b,2);if len(b)>0{b[0]=66}"},
		{"joined", "v:=b;if yes{b=append(b,2);if len(b)>0{b[0]=66}};show(v)"},
		{"repeated", "v:=b;for range 2{b=append(b,2);if len(b)>0{b[0]=66};show(v)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
//go:noinline
func show(b []byte){if len(b)>0{println(b[0])}}
//go:noinline
func f(s string,yes bool){b:=[]byte(s);`+tc.body+`}
func main(){f("a",true)}`)
			rejectProfilesWith(t, dir, "capacity affected by slice lowering")
		})
	}
}

func TestPrivateGrowthLastUse(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func show(b []byte){if len(b)>0{println(b[0])}}
//go:noinline
func f(s string){
 b:=[]byte(s)
 v:=b[:]
 show(v)
 b=append(b,2)
 if len(b)>0{b[0]=66}
 defer show(b)
}
func main(){f("a")}`)
	checkProfiles(t, dir, "97\n66\n")
}

// The view declaration and the growth may take different edges.
// A path that bypasses either must not acquire a second obligation.
func TestBranchViewGrowth(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"early", "if yes{v:=s;s=append(s,2);s[0]=8;show(v);return};show(s)", "1\n1\n"},
		{"joined", "if yes{v:=s;s=append(s,2);s[0]=8;show(v)};show(s)", "1\n8\n1\n"},
		{"both", "if yes{v:=s;s=append(s,2);s[0]=8;show(v)}else{v:=s[1:];s=append(s,4);s[1]=7;show(v)}", "1\n2\n"},
		{"switch", "switch yes{case true:v:=s;s=append(s,2);s[0]=8;show(v);default:show(s)}", "1\n1\n"},
		{"late", "if yes{v:=s;s=append(s,2);show(v)};w:=s;s=append(s,s...);s[0]=7;show(w)", "1\n1\n1\n"},
		{"recovery", "defer func(){recover()}();if yes{v:=s;s=append(s,2);s[0]=7;show(v);panic(2)};show(s)", "1\n1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
//go:noinline
func show(s []int){if len(s)>0{println(s[0])}}
//go:noinline
func run(yes bool){
 var s []int
 s=append(s,1,2,3,4,5,6,7,8)
 `+tc.body+`
}
func main(){run(true);run(false)}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestReturnedViewGrowth(t *testing.T) {
	for _, tc := range []struct{ name, leaf, body, want string }{
		{"fixed", viewLibrary, "s:=leaf.Buffer();v:=leaf.Left(s);s=append(s,1);s[0]=42;show(v)", "1 42\n"},
		{"backedge", viewLibrary, "s:=leaf.Buffer();v:=leaf.Left(s);for range 2{show(v);s=append(s,1);s[0]++}", "1 0\n1 1\n"},
		{"derived", viewLibrary, "s:=leaf.Buffer();v:=leaf.All(s);w:=v[1:];s=append(s,1);s[1]=42;show(w)", "1 42\n"},
		{"forwarded", viewWindows + "\nfunc Project(s []int)[]int{return Tail(s,1)}", "s:=leaf.Buffer();v:=leaf.Project(s);s=append(s,3);s[1]=42;show(v)", "3 42\n"},
		{"dynamic loop", viewWindows, "s:=leaf.Buffer();v:=leaf.Tail(s,1);for range 2{show(v);s=append(s,1);s[1]++}", "3 0\n3 1\n"},
		{"dynamic", viewWindows, "s:=leaf.Buffer();v:=leaf.Window(s,0,2);s=append(s,3);s[0]=42;show(v)", "2 42\n"},
		{"none", viewWindows, "s:=leaf.Buffer();v:=leaf.Window(s,-1,2);s=append(s,3);if v==nil{println(1)}", "1\n"},
		{"generic", genericViewLib, "s:=leaf.Buffer();v:=leaf.Tail(s,1);s=append(s,4);s[1]=42;show(v)", "5 42\n"},
		{"generic wrapper", genericViewLib, "s:=leaf.Buffer();v:=leaf.Trim(s,1,3);s=append(s,4);s[1]=42;show(v)", "2 42\n"},
		{"repeated fixed", viewLibrary, "s:=leaf.Buffer();for range 2{v:=leaf.Left(s);s=append(s,1);s[0]++;show(v)}", "1 1\n1 2\n"},
		{"nested fixed", viewLibrary, "s:=leaf.Buffer();for range 2{v:=leaf.Left(s);for range 2{show(v);s=append(s,1);s[0]++}}", "1 0\n1 1\n1 2\n1 3\n"},
		{"repeated wrapper", viewWindows + "\nfunc Project(s []int)[]int{return Tail(s,1)}", "s:=leaf.Buffer();for range 2{v:=leaf.Project(s);s=append(s,3);s[1]++;show(v)}", "3 1\n4 2\n"},
		{"repeated window", viewWindows, "s:=leaf.Buffer();for range 2{v:=leaf.Window(s,0,2);s=append(s,3);s[0]++;show(v)}", "2 1\n2 2\n"},
		{"nested dynamic", viewWindows, "s:=leaf.Buffer();for range 2{v:=leaf.Tail(s,1);for range 2{show(v);s=append(s,1);s[1]++}}", "3 0\n3 1\n5 2\n5 3\n"},
		{"repeated generic", genericViewLib, "s:=leaf.Buffer();for range 2{v:=leaf.Tail(s,1);s=append(s,4);s[1]++;show(v)}", "5 1\n6 2\n"},
		{"repeated generic wrapper", genericViewLib, "s:=leaf.Buffer();for range 2{v:=leaf.Trim(s,1,3);s=append(s,4);s[1]++;show(v)}", "2 1\n2 2\n"},
		{"new array", genericViewLib, "s:=make([]int,16384);s[1]=42;v:=leaf.Tail(s,1);s=append(s,4);s[1]=3;show(v)", "16383 42\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", tc.leaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
//go:noinline
func show(s []int){if len(s)>0{println(len(s),s[0])}}
func main(){`+tc.body+`}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}
