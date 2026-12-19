// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const receiverLibrary = `package leaf
type Bytes []byte
func (b Bytes) Sum()int{
 s:=0
 for _,v:=range b{s+=int(v)}
 return s
}
func (b Bytes) Put(x byte){if len(b)>0{b[0]=x}}
func (b Bytes) Copy(a []byte)int{return copy(b,a)}
func (b Bytes) Same(a []byte)bool{
 if len(b)==0||len(a)==0{return false}
 return b[0]==a[0]
}
type Word string
func(w Word) Count(x byte)int{
 n:=0
 for i:=0;i<len(w);i++{if w[i]==x{n++}}
 return n
}
func(w Word) Last(x byte)bool{
 s:=w
 return len(s)!=0&&s[len(s)-1]==x
}
`

func TestNamedReceiver(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"slice", `b:=leaf.Bytes{10,20,30};b.Put(7);if b.Sum()!=57||leaf.Bytes.Sum(b)!=57{return}`},
		{"retained view", `b:=make(leaf.Bytes,1,2);b[0]=1;x:=b[:];b=append(b,2);if x.Sum()!=1||b.Sum()!=3{return}`},
		{"view", `b:=make(leaf.Bytes,4);v:=b[1:3];v.Put(7);if b[1]!=7||b.Sum()!=7{return}`},
		{"copy", `b:=leaf.Bytes{10,20,30,40};d:=b[:2:2];if d.Copy(b[2:])!=2||b[0]!=30||b[1]!=40{return}`},
		{"read", `b:=leaf.Bytes{10,20,30};if !b.Same(b){return}`},
		{"nil", `var b leaf.Bytes;b.Put(7);if b.Sum()!=0||b.Same(b){return}`},
		{"grow", `b:=make(leaf.Bytes,0);for i:=range 64{b=append(b,byte(i))};b.Put(1);if b.Sum()!=2017{return}`},
		{"string", `w:=leaf.Word("abba");if w.Count('b')!=2||!w.Last('a'){return}`},
		{"snapshot", `b:=[]byte{'a','b','a'};w:=leaf.Word(b);b[0]='b';if w.Count('a')!=2||!w.Last('a'){return}`},
		{"substring", `b:=[]byte{'a','b','a'};w:=leaf.Word(b);s:=w[1:];if s.Count('a')!=1||!s.Last('a'){return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", receiverLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){`+tc.body+`;println("ok")}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestNamedReceiverReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"same", `b:=leaf.Bytes{1,2};b.Copy(b)`},
		{"overlap", `b:=leaf.Bytes{1,2};v:=b[1:];v.Copy(b)`},
		{"overlap after append", `b:=make(leaf.Bytes,0);b=append(b,1);x:=b[:];b=append(b,2);x.Copy(b)`},
		{"defer", `b:=leaf.Bytes{1,2};defer b.Put(3)`},
		{"worker", `b:=leaf.Bytes{1,2};go b.Put(3)`},
		{"method value", `b:=leaf.Bytes{1,2};f:=b.Sum;b=append(b,3);_=f()`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", receiverLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}

// An inlined borrower can change the ordinary compiler's stack buffer
// choice. Follow both explicit and forwarded observations of capacity.
func TestNamedReceiverAppend(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", receiverLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 b:=make(leaf.Bytes,0)
 b=append(b,1)
 x:=b[:]
 b=append(b,2)
 println(x.Sum())
}`)
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "slice capacity depends on inlining") {
		t.Fatalf("missing capacity rejection: %v %s", err, out)
	}
	for _, flag := range []string{"-gcflags=all=-l", "-gcflags=all=-N -l"} {
		if got := compareAppendOutput(t, dir, flag); got != "1\n" {
			t.Fatalf("%s: got %q", flag, got)
		}
	}
}

func TestNamedReceiverCapacity(t *testing.T) {
	for _, use := range []string{"cap(b)", "inspect(b)", "b.limit()"} {
		t.Run(use, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
type Bytes []byte
func inspect(b Bytes)int{return cap(b)}
func(b Bytes) limit()int{return cap(b)}
func(b Bytes) Size()int{return `+use+`}`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){var b leaf.Bytes;b=append(b,9);println(b.Size())}`)
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "slice capacity depends on inlining") {
				t.Fatalf("missing capacity rejection: %v %s", err, out)
			}
			compareAppendOutput(t, dir, "-gcflags=all=-l")
		})
	}
}

func TestNamedReceiverEscape(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"slice result", `type B []byte
func(b B) View()[]byte{return b}
func main(){b:=B{1};_=b.View()}`},
		{"string field", `type W string
var sink W
func(w W) Save(){sink=w}
func main(){b:=[]byte{1};w:=W(b);w.Save()}`},
		{"string capture", `type W string
func(w W) Save()func()int{return func()int{return len(w)}}
func main(){b:=[]byte{1};w:=W(b);f:=w.Save();_=f()}`},
		{"pointer elements", `type B []*int
func(b B) Put(x *int){if len(b)>0{b[0]=x}}
func main(){b:=B{new(int)};b.Put(new(int))}`},
		{"slice pointer", `type B []byte
func(b *B) Push(x byte){*b=append(*b,x)}
func main(){b:=B{1};b.Push(2)}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.source)
			rejectProfiles(t, dir)
		})
	}
}

func TestNamedReceiverConversion(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "strings"
type Line string
func(s Line) Tagged()bool{return strings.HasPrefix(string(s),"name=")}
func Both(x,y string)bool{return x==y}
func First(x,y string)string{if len(y)==0{return ""};return x}
func Print(s string){println(s)}`)
	const prefix = `package main
import "example.org/check/leaf"
func main(){
 b:=[]byte("name=value")
 w:=leaf.Line(b)
 b[0]='X'
`
	write(t, dir, "main.go", prefix+`
 if w.Tagged()&&!w[1:].Tagged()&&leaf.Both(string(w),string(w)){
  println(string(w))
 }
}`)
	checkProfiles(t, dir, "name=value\n")
	for _, body := range []string{
		`s:=leaf.First(string(w),"y");println(s)`,
		`s:=leaf.First(string(w),string(w));println(s)`,
		`defer leaf.Print(string(w))`,
		`defer println(string(w))`,
		`go leaf.Print(string(w))`,
	} {
		write(t, dir, "main.go", prefix+body+"}")
		rejectProfiles(t, dir)
	}
}

const headerInterfaces = `
type Measure interface{ Size() int }
type Sink interface{ Put(byte) }
func Sum(a,b Measure) int { return a.Size()+b.Size() }
func Forward(a,b Measure) int { return Sum(b,a) }
func Fill(d Sink,v byte) { d.Put(v) }
func (b Bytes) Size()int{return len(b)}
func (s Word) Size()int{return len(s)}
`

func TestNamedReceiverInterface(t *testing.T) {
	const fill = `func fill(s leaf.Sink,n byte){s.Put(n)}`
	const conflict = `func conflict(s leaf.Sink,b []byte){s.Put(1);if len(b)>0{b[0]=7}}`
	const capture = `func capture(s leaf.Sink)func(){return func(){s.Put(1)}}`
	for _, tc := range []struct {
		name, decl, body string
		reject           bool
	}{
		{"private", fill, `b:=leaf.Bytes{1,2,3};fill(b,7);if b[0]!=7{return}`, false},
		{"imported", "", `b:=leaf.Bytes{1,2,3};leaf.Fill(b,7);if b[0]!=7{return}`, false},
		{"views", "", `b:=leaf.Bytes{1,2,3};v:=b[1:];leaf.Fill(v,9);if b[1]!=9||leaf.Sum(v,b)!=5{return}`, false},
		{"typed nil", "", `var b leaf.Bytes;leaf.Fill(b,1);if leaf.Sum(b,b)!=0{return}`, false},
		{"snapshot", "", `b:=[]byte("abc");s:=leaf.Word(b);v:=s[1:];if leaf.Sum(s,v)!=5{return}`, false},
		{"forward", "", `b:=leaf.Bytes{1,2};s:=leaf.Word(b);x:=s[1:];if leaf.Forward(b,x)!=3||leaf.Forward(s,b)!=4{return}`, false},
		{"store", "", `b:=leaf.Bytes{1,2};var v leaf.Sink=b;v.Put(7)`, true},
		{"string store", "", `b:=[]byte("xyz");w:=leaf.Word(b);var v leaf.Measure=w;_=v.Size()`, true},
		{"escape", capture, `b:=leaf.Bytes{1,2};c:=capture(b);c()`, true},
		{"overlap", conflict, `b:=leaf.Bytes{1,2};conflict(b,b)`, true},
		{"view overlap", conflict, `b:=leaf.Bytes{1,2};v:=b[:1];conflict(v,b)`, true},
		{"retained view", "", `b:=make(leaf.Bytes,0);b=append(b,1);v:=b[:];b=append(b,2);leaf.Fill(v,9);if v[0]!=9||b[0]!=9{return}`, false},
		{"moved allocation", "", `b:=make(leaf.Bytes,8);b[0]=1;v:=b[:];b=append(b,b...);leaf.Fill(v,9);if v[0]!=9||b[0]!=1{return}`, false},
		{"defer", "", `b:=leaf.Bytes{1,2};defer leaf.Fill(b,9)`, true},
		{"worker", "", `b:=leaf.Bytes{1,2};go leaf.Fill(b,9)`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", receiverLibrary+headerInterfaces)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
`+tc.decl+`
func main(){`+tc.body+`;println("ok")}`)
			if tc.reject {
				rejectProfiles(t, dir)
			} else {
				checkProfiles(t, dir, "ok\n")
			}
		})
	}
}
