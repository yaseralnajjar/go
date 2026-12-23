// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const genericBlock = `package leaf
type Block[T any] struct{ID T; P *T; Q *T; Left,Right []T}
func New[T any](v T)*Block[T]{
 return &Block[T]{ID:v,P:new(v),Q:new(T),Left:make([]T,4101),Right:make([]T,4101)}
}
`

func TestGenericRecordTree(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		size       uint64
		arrays     int
	}{
		{"independent", `
type digit byte
func main(){
 a:=leaf.New(digit(20))
 b:=leaf.New(byte(22))
 a.Left[0]=a.ID
 b.Right[0]=*b.P
 *a.Q=2
 if byte(a.Left[0])+b.Right[0]==42&&*a.P==20&&*a.Q==2&&*b.Q==0{println("ok")}
}`, 0, 0},
		{"partial move", `
func emit(out chan<- []byte){
 defer close(out)
 for i:=range 64 {
  a:=leaf.New(byte(i))
  a.Left[0]=*a.P
  out<-a.Left
  if i%2==0{continue}
  a.Right[0]=a.ID
  out<-a.Right
 }
}
func main(){
 out:=make(chan []byte,3)
 go emit(out)
 n,sum:=0,0
 for b:=range out{sum+=int(b[0]);n++}
 if n==96&&sum==3040{println("ok")}
}`, 4101, 128},
		{"panic", `
func argument(i int)byte{if i==0{panic(1)};return byte(i)}
func try(i int)(ret int){
 defer func(){if recover()!=nil{ret=1}}()
 a:=leaf.New(argument(i))
 a.Left=append(a.Left,*a.P)
 if i==1{panic(2)}
 return int(a.Left[4101])
}
func main(){if try(0)==1&&try(1)==1&&try(2)==2{println("ok")}}
`, 5376, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", genericBlock)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+tc.body)
			if tc.arrays == 0 {
				checkProfiles(t, dir, "ok\n")
			} else {
				checkProjection(t, dir, tc.size, tc.arrays)
			}
		})
	}
}

func TestGenericRecordPath(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", genericBlock+`
type Tree[T any] struct{ Children [2]*Block[T] }
func Pair[T any](x,y T)*Tree[T]{
 return &Tree[T]{Children:[2]*Block[T]{1:{P:new(y)},0:{P:new(x)}}}
}
func Value[T ~int](x T)T{
 b:=New(x)
 b.Left[0]=*b.P
 return b.Left[0]
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type count int
func main(){
 a:=leaf.Pair(count(11),count(30))
 p:=a.Children[1]
 *p.P++
 if *a.Children[0].P+*p.P==42&&leaf.Value(count(42))==42{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRejectGenericRecordTree(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"moved", "out<-a.Left;println(a.Left[0])", "cannot prove slice borrow ends before transfer"},
		{"duplicate", "out<-a.Left;out<-a.Left", "cannot move a borrow or a moved owner"},
		{"borrow", "q:=a.Left[:];out<-a.Left;println(q[0])", "slice sender must preserve the original header"},
		{"alias", "p:=&a.Left[0];out<-a.Left;println(*p)", "slice sender must preserve the original header"},
		{"pointer shape", "p:=new(byte);b:=leaf.New(p);println(**b.P);out<-a.Left", "unsupported parameter or result type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", genericBlock)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func emit(out chan<- []byte){
 defer close(out)
 a:=leaf.New(byte(42))
 _=a.ID
 `+tc.body+`
}
func main(){out:=make(chan []byte,2);go emit(out);for b:=range out{println(b[0])}}`)
			rejectProfilesWith(t, dir, tc.want)
		})
	}
}

// The compiler keeps different type nodes for rune and int32, and for
// byte and uint8, even when the calls share a generic instantiation.
func TestGenericRecordAliases(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", genericBlock)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 a:=leaf.New(int32(5))
 b:=leaf.New(rune(7))
 c:=leaf.New(uint8(10))
 d:=leaf.New(byte(20))
 *a.P+=*b.P
 *c.P+=*d.P
 if *a.P+int32(*c.P)==42 && *b.P==7 && *d.P==20{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// Each worker keeps its source across suspension. Only the fresh output
// becomes the receiver's responsibility, even if main stops early.
func TestRecordRoleTransfer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", roleSource)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func emit(c chan []byte){
 defer close(c)
 p:=make([]byte,2)
 for i:=range 64{
  p[0]=byte(i)
  b:=leaf.New(p,i)
  b.Result[0]=b.Source[0]
  c<-b.Result
  if int(b.Source[0])!=*b.Count{println("bad")}
 }
}
func main(){
 c:=make(chan []byte,3)
 go emit(c)
 total:=0
 for p:=range c{total+=int(p[0])}
 if total==2016{println("ok")}
}`)
	checkProjection(t, dir, 4097, 64)
}

// A queued output and an unfinished send have different owners. The
// worker still needs its input after the second send, so cancellation
// must retire the in-flight result without releasing a borrowed view.
func TestRecordRoleCancellation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", roleSource)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func emit(out chan []byte, ready chan int){
 p:=make([]byte,2)
 p[0]=21
 for i:=range 2{
  b:=leaf.New(p,i)
  b.Result[0]=b.Source[0]
  if i==1{ready<-len(out)}
  out<-b.Result
  if int(b.Source[0])!=21{println("bad")}
 }
 println("unexpected")
}
func main(){
 out:=make(chan []byte,1)
 ready:=make(chan int)
 go emit(out,ready)
 if <-ready==1{println("ok")}
}`)
	checkProjection(t, dir, 4097, 2)
}
