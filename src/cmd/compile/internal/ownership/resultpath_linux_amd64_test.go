// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"internal/testenv"
	"path/filepath"
	"testing"
)

func TestResultPath(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Encode(dst []byte, b byte, extend bool) (d []byte,s string) {
 var pair [2]byte
 pair[0],pair[1]=b,b+1
 if extend {
  d=append(dst,pair[:]...)
  return
 }
 s=string(pair[:])
 return
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func selectOne(dst []byte,x byte,text bool)([]byte,string){
 if !text {return append(dst,x),""}
 var a [1]byte
 a[0]=x
 return nil,string(a[:])
}
func main(){
 var p []byte
 _,a:=leaf.Encode(nil,'x',false)
 for i:=range 3 {p,_=leaf.Encode(p,byte('a'+2*i),true)}
 p,_=selectOne(p,'g',false)
 _,b:=selectOne(nil,'z',true)
 println(a,string(p),b)
}`)
	checkPlacement(t, dir, "xy abcdefg z\n", 2)
}

func TestResultPathReject(t *testing.T) {
	for _, tc := range []struct{ name, change, discard, body string }{
		{"runtime", "", "nil", `_,s:=leaf.Emit(nil,flag);println(s)`},
		{"mutation", "flag=!flag", "nil", `_,s:=leaf.Emit(nil,false);println(s)`},
		{"effect", "", "side()", `_,s:=leaf.Emit(nil,false);println(s)`},
		{"two results", "", "nil", `p,s:=leaf.Emit(nil,false);println(len(p),s)`},
		{"capacity", "", "nil", `var p []byte;p,_=leaf.Emit(p,true);println(cap(p))`},
		{"borrow after uncertain growth", "", "nil", `var p []byte;p=append(p,1,2,3,4,5,6,7,8);v:=p[:];p,_=leaf.Emit(p,true);println(v[0])`},
		{"capacity through alias", "", "nil", `var p []byte;p,_=leaf.Emit(p,true);v:=p[:];println(cap(v))`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
func side()[]byte{println("side");return nil}
func Emit(p []byte, flag bool)([]byte,string){
 `+tc.change+`
 if flag {return append(p,1),""}
 var a [1]byte
 return `+tc.discard+`,string(a[:])
}`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(flag bool){`+tc.body+`}
func main(){run(false)}`)
			rejectProfiles(t, dir)
		})
	}
}

// An append beyond cap must keep the old generation alive for the
// remaining view, and must not make the new storage alias it.
func TestResultPathView(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Emit(p []int, extend bool)([]int,string){
 if extend{return append(p,42),""}
 return nil,"empty"
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 p:=make([]int,8)
 p[0]=11
 v:=p[:]
 p,_=leaf.Emit(p,true)
 p[0]=17
 println(v[0],p[0],p[8])
}`)
	// The original fixed-size array can stay in the stack frame.
	checkPlacement(t, dir, "11 17 42\n", 1)
}

func TestIndexCall(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func pair(i int)string{
 if i<2 {return "ab"[i:i+1]}
 return "00112233"[i*2:i*2+2]
}
func Render(i int)string{return format(i,2)}
func format(i,mode int)string{
 if mode==2 {
  if 0<=i && i<4{return pair(i)}
  var a [1]byte
  a[0]='?'
  return string(a[:])
 }
 panic("bad mode")
}`)
	write(t, dir, "main.go", `package main
import ("math/bits";"example.org/check/leaf")
func bit[T ~int](b bool)T{if b{return 1};return 0}
func scale(x int)int{return (x*78913)>>18}
func width(x uint64)int{return scale(bits.Len64(x))+bit[int](x>9)}
func fill(b []byte){
 n:=len(b)
 for n>=3 {b[n-1],b[n-2],b[n-3]='a','b','c';n-=3}
 if 2<=n {b[n-1],b[n-2]='y','z';n-=2}
 if n>0 {b[0]='x'}
}
func field(x uint64)string{
 var buf [21]byte
 n:=width(x)
 fill(buf[1:1+n])
 return string(buf[1:1+n])
}
func main(){
 println(leaf.Render(-1),leaf.Render(0),leaf.Render(1),leaf.Render(2),leaf.Render(3),leaf.Render(4))
 a:=field(0)
 b:=field(^uint64(0))
 println(len(a),b)
}`)
	checkProfiles(t, dir, "? a b 22 33 ?\n0 zycbacbacbacbacbacba\n")
}

func TestIndexCallReject(t *testing.T) {
	for _, tc := range []struct{ name, expr string }{
		{"negative", "if x==0{return -1};return 0"},
		{"wide arm", "if x==0{return 7};return 9"},
		{"overwrite", "x=8;return x"},
		{"overflow", "return x+1<<62+1<<62-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func offset(x int)int{`+tc.expr+`}
func read(x int)string{
 var b [8]byte
 n:=offset(x&7)
 return string(b[n:])
}
func main(){for i:=range 8{s:=read(i);println(s)}}`)
			rejectProfiles(t, dir)
		})
	}
}

// Build in the standard tree so the program can import the actual
// internal formatter. Compare every line, including the signed extremes.
func TestIndexCallDecimal(t *testing.T) {
	dir := setup(t)
	const pkg = "cmd/compile/internal/ownership/testdata/decimal"
	var want []byte
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, append(flags, pkg)...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil {
			t.Fatalf("run %v: %v", flags, err)
		}
		if len(flags) == 0 {
			want = out
			if n := bytes.Count(out, []byte{'\n'}); n != 37058 {
				t.Fatalf("got %d decimal lines", n)
			}
			continue
		}
		if !bytes.Equal(out, want) {
			for i := 0; i < min(len(out), len(want)); i++ {
				if out[i] != want[i] {
					t.Fatalf("%v: first mismatch at byte %d", flags, i)
				}
			}
			t.Fatalf("%v: got %d bytes, want %d", flags, len(out), len(want))
		}
	}
}
