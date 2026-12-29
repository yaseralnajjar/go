// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const streamRecord = `
type stream struct { Source io.Reader; Buf []byte; Err error }
type pipeline struct { Stage stream }
`

func TestStoredReceiver(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"pointer copy", `p:=new(Cursor);p.N=4
 var src io.Reader=p
 s:=stream{Source:src}
 dst:=s.Source
 n,e:=dst.Read(b);if n!=1||e!=nil||b[0]!=4||p.N!=3{return}`},
		{"pointer reassignment", `p:=new(Cursor);p.N=1
 s:=stream{Source:p}
 s.Source=Source(2)
 n,e:=s.Source.Read(b);if n!=1||e!=nil||b[0]!=2||p.N!=1{return}`},
		{"saved pointer", `p:=new(Cursor);p.N=1
 s:=stream{Source:p}
 q:=s.Source
 s.Source=Other(0)
 n,e:=q.Read(b);if n!=1||e!=nil||b[0]!=1{return}
 m,f:=s.Source.Read(b);if m!=0||f!=io.EOF{return}`},
		{"tagged snapshot", `var r io.Reader=Source(24)
 var q io.Reader=Other(9)
 for i:=range 30{
  if i%2==0{r=Other(i)}else{r=Source(i)}
  s:=stream{Source:r}
  q=s.Source
  s.Source=Source(42)
  n,e:=q.Read(b)
  if i%2==0{if n!=0||e!=io.EOF{return}}else if n!=1||e!=nil||int(b[0])!=i{return}
  m,x:=s.Source.Read(b);if m!=1||x!=nil||b[0]!=42{return}
 }`},
		{"field", `s:=stream{Source:Source(17),Buf:make([]byte,4)}
 n,e:=s.Source.Read(s.Buf);if e!=nil||n!=1||s.Buf[0]!=17{return}`},
		{"first store", `var s stream
 s.Source=Source(7)
 n,e:=s.Source.Read(b);if e!=nil||n!=1||b[0]!=7{return}`},
		{"indexed", `r:=[3]io.Reader{2:Source(29),0:Other(0)}
 n,e:=r[2].Read(b);if n!=1||e!=nil||b[0]!=29{return}
 m,x:=r[0].Read(b);if m!=0||x!=io.EOF{return}`},
		{"loan", `p:=new(Cursor);p.N=9
 s:=stream{Source:p}
 n,e:=s.Source.Read(b);if n!=1||e!=nil||b[0]!=9||p.N!=8{return}`},
		{"retire", `p:=new(Cursor);p.N=3
 s:=stream{Source:p}
 n,e:=s.Source.Read(b);if n!=1||e!=nil||b[0]!=3{return}
 s=stream{Source:Source(11)}
 m,x:=s.Source.Read(b);if x!=nil||m!=1||b[0]!=11{return}`},
		{"branch", `s:=stream{Source:Source(1)}
 for i:=range 10{
  if i%2==0{s.Source=Other(i)}else{s.Source=Source(i)}
  n,e:=s.Source.Read(b);s.Err=e
  if i%2==0{if n!=0||s.Err!=io.EOF{return}}else if n!=1||s.Err!=nil||int(b[0])!=i{return}
 }`},
		{"nested transfer", `p:=pipeline{Stage:stream{Source:Source(19),Buf:b}}
 s:=p.Stage
 n,e:=s.Source.Read(s.Buf);if n!=1||e!=nil||s.Buf[0]!=19{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+readerMethods+streamRecord+"func main(){b:=make([]byte,1);if len(b)==0{return};"+tc.body+`;println("ok")}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestStoredReceiverForward(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "io"
type Pipeline struct{ Inputs [2]io.Reader }
func Forward(r io.Reader,b []byte)(int,error){return r.Read(b)}`)
	write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+readerMethods+`
func main(){
 p:=new(Cursor);p.N=42
 s:=leaf.Pipeline{Inputs:[2]io.Reader{Source(1),p}}
 b:=make([]byte,1)
 input:=s.Inputs[1];n,e:=leaf.Forward(input,b);if n!=1||e!=nil||b[0]!=42{return}
 m,x:=s.Inputs[0].Read(b);if m!=1||x!=nil||b[0]!=1||p.N!=41{return}
 println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestStoredReceiverReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"copy after transfer", "s:=stream{Source:p};q:=s.Source;c:=make(chan *Cursor,1);c<-p;q.Read(b)"},
		{"write through old owner", "s:=stream{Source:p};q:=s.Source;s.Source=Other(0);p.N=2;q.Read(b)"},
		{"send old owner", "s:=stream{Source:p};q:=s.Source;s.Source=Other(0);c:=make(chan *Cursor,1);c<-p;q.Read(b)"},
		{"send new owner", "s:=stream{Source:p};other:=new(Cursor);s.Source=other;c:=make(chan *Cursor,1);c<-other;s.Source.Read(b)"},
		{"tagged pointer copy", "s:=stream{Source:p};var x io.Reader=Other(1);x=s.Source;x.Read(b)"},
		{"uninitialized", "var s stream;s.Source.Read(b)"},
		{"conditional first write", "var s stream;if p.N>0{s.Source=p};s.Source.Read(b)"},
		{"nil", "s:=stream{Source:p};s.Source=nil;s.Source.Read(b)"},
		{"conditional reassignment", "s:=stream{Source:p};if p.N==0{s.Source=Source(2)};s.Source.Read(b)"},
		{"jump over reassignment", "s:=stream{Source:p};if p.N>0{goto Done};s.Source=Source(2);Done:s.Source.Read(b)"},
		{"same pointer sent", "s:=stream{Source:p};c:=make(chan *Cursor,1);c<-p;s.Source.Read(b)"},
		{"sent before store", "c:=make(chan *Cursor,1);c<-p;s:=stream{Source:p};s.Source.Read(b)"},
		{"borrow conflict", "s:=stream{Source:p};p.N=2;s.Source.Read(b)"},
		{"capture", "s:=stream{Source:p};f:=func(){s.Source.Read(b)};f()"},
		{"address escapes", "s:=stream{Source:p};v:=&s.Source;(*v).Read(b)"},
		{"after move", "s:=stream{Source:p};t:=s;t.Source.Read(b);s.Source.Read(b)"},
		{"deferred receiver", "s:=stream{Source:p};defer s.Source.Read(b)"},
		{"dynamic index", "a:=[1]io.Reader{p};a[p.N].Read(b)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+readerMethods+streamRecord+"func main(){b:=make([]byte,1);p:=new(Cursor);p.N=1;"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestReceiverCopies(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type I interface{M()int}
type N int
func(n N)M()int{return int(n)}
type P struct{X int}
func(p P)M()int{return -p.X}
func next(n *int)N{*n++;return N(*n)}
func main(){
 count:=0
 var x I=next(&count)
 y:=x
 var z I=P{7}
 for i:=range 12{
  z=y
  y=x
  if i%2==0{x=P{i+2}}else{x=N(i+2)}
  if i>1{
   if i%2==0&&z.M()!=-i || i%2!=0&&z.M()!=i{return}
  }
 }
 if count!=1||x.M()!=13||y.M()!=-12||z.M()!=11{return}
 x=z
 y=x
 if y.M()==11{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// Both the worker and the template that receives its stream are
// dependencies. The compiler must resolve the field before it has read
// main, then independently check every load and store after splitting.
func TestStoredReceiverDependency(t *testing.T) {
	for _, tc := range []struct{ name, change string }{
		{"keyed and implicit", ""},
		{"replaced after selection", "group.Inputs[2]=Other(7)"},
		{"moved after selection", "owners:=make(chan *Cursor,1);owners<-p"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
import "io"
type Pipeline struct{ Inputs [4]io.Reader }
func Forward(r io.Reader,b []byte)(int,error){return r.Read(b)}`)
			write(t, dir, "stage/stage.go", "package stage\nimport \"example.org/check/leaf\"\n"+readerMethods+`
func worker(c chan int){
 p:=new(Cursor);p.N=42
 group:=leaf.Pipeline{Inputs:[4]io.Reader{1:Source(7),p}}
 b:=make([]byte,1)
 input:=group.Inputs[2]
 `+tc.change+`
 n,e:=leaf.Forward(input,b)
 if n==1&&e==nil&&b[0]==42&&p.N==41{c<-1}else{c<-0}
}
func Start(c chan int){go worker(c)}
`)
			write(t, dir, "main.go", `package main
import "example.org/check/stage"
func main(){c:=make(chan int);stage.Start(c);println(<-c)}`)
			if tc.change != "" {
				rejectProfiles(t, dir)
			} else {
				checkProfiles(t, dir, "1\n")
			}
		})
	}
}

// Two fields passed to the same imported helper need separate
// specializations, even when their declarations share a statement.
func TestStoredReceiverGroups(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type Value interface{ Get() int }
type Packet struct{ Payload Value }
func Apply(v Value) int { return v.Get() }`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type Plus int
type Minus int
func(p Plus)Get()int{return int(p)+1}
func(m Minus)Get()int{return int(m)-1}
func main(){
 a,b:=leaf.Packet{Payload:Plus(40)},leaf.Packet{Payload:Minus(43)}
 x:=leaf.Apply(a.Payload)
 y:=leaf.Apply(b.Payload)
 println(x,y)
}`)
	checkProfiles(t, dir, "41 42\n")
}

// The importer specializes both receiver types before main is read.
// Those choices cannot discharge a loan or permit a later move.
func TestStoredReceiverGroupLoans(t *testing.T) {
	for _, tc := range []struct{ name, change string }{
		{"forward", ""},
		{"move", "owners:=make(chan *Cursor,1);owners<-p"},
		{"replace", "b.Inputs[1]=Source(2)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
import "io"
type Batch struct {Inputs [2]io.Reader}
func Forward(r io.Reader,b []byte)(int,error){return r.Read(b)}`)
			write(t, dir, "stage/stage.go", "package stage\nimport \"example.org/check/leaf\"\n"+readerMethods+`
func worker(c chan int){
 p:=new(Cursor);p.N=42
 a,b:=leaf.Batch{Inputs:[2]io.Reader{Source(7)}},leaf.Batch{Inputs:[2]io.Reader{1:p}}
 buf:=make([]byte,1)
 input:=b.Inputs[1]
 `+tc.change+`
 n,err:=leaf.Forward(a.Inputs[0],buf)
 if n!=1||err!=nil||buf[0]!=7{c<-0;return}
 m,e:=leaf.Forward(input,buf)
 if m!=1||e!=nil||buf[0]!=42||p.N!=41{c<-0;return}
 c<-1
}
func Start(c chan int){go worker(c)}
`)
			write(t, dir, "main.go", `package main
import "example.org/check/stage"
func main(){c:=make(chan int);stage.Start(c);println(<-c)}`)
			if tc.change != "" {
				rejectProfiles(t, dir)
			} else {
				checkProfiles(t, dir, "1\n")
			}
		})
	}
}

// Specialize both calls in the importing worker. Each constructor
// borrows a different backing value for the lifetime of its slot.
func TestStoredBorrowedReaders(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "io"
type Source struct{ Input io.Reader }
func Read(r io.Reader,b []byte)(int,error){return r.Read(b)}`)
	write(t, dir, "stage/stage.go", `package stage
import ("bytes";"strings";"example.org/check/leaf")
func worker(c chan int){
 data:=[]byte("BC")
 a,b:=leaf.Source{Input:strings.NewReader("A")},leaf.Source{Input:bytes.NewReader(data)}
 buf:=make([]byte,1)
 n,e:=leaf.Read(a.Input,buf)
 if n!=1||e!=nil||buf[0]!='A'{c<-0;return}
 m,f:=leaf.Read(b.Input,buf)
 if m!=1||f!=nil||buf[0]!='B'{c<-0;return}
 k,g:=leaf.Read(b.Input,buf)
 if k!=1||g!=nil||buf[0]!='C'{c<-0;return}
 data[0]++
 c<-int(data[0])
}
func Start(c chan int){go worker(c)}`)
	write(t, dir, "main.go", `package main
import "example.org/check/stage"
func main(){c:=make(chan int);stage.Start(c);println(<-c)}`)
	checkProfiles(t, dir, "67\n")
}
