// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// A shutdown must stop before any result can be adopted or user code
// resumed. The callee owns two slices and a pointer until return.
func TestCancelSliceFrames(t *testing.T) {
	for _, tc := range []struct{ name, suspend string }{
		{"sleep", "time.Sleep(1<<63-1)"},
		{"loop", "for n>0 {n+=0}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "time"
//go:noinline
func alloc(v uint64)[]uint64{
 b:=make([]uint64,1);b[0]=v;return b
}
func report(){println("unexpected defer")}
//go:noinline
func cell(n int)*int{return new(n)}
func fetch(n int)([]uint64,int,[]uint64){
 a:=alloc(2); b:=alloc(3); p:=cell(4)
 `+tc.suspend+`
 return a,n+*p,b
}
func run(ready chan int){
 p:=alloc(1)
 defer report()
 ready<-1
 a,n,b:=fetch(42)
 println(n,len(a),len(b),len(p))
}
func main(){ready:=make(chan int,1);go run(ready);<-ready;time.Sleep(time.Millisecond);println("ok")}`)
			checkSuspendedFrames(t, dir, 4, func(id uint64) uint64 { return id })
		})
	}
}

// A send cannot adopt a suspended result. An earlier select operand
// remains owned by the caller until selection and must also be released.
func TestCancelSliceSend(t *testing.T) {
	// Let the worker run through to its wait before the parent exits.
	t.Setenv("GOMAXPROCS", "1")
	for _, tc := range []struct {
		name, body string
		owners     uint64
	}{
		{"direct", "out<-fetch(1)", 1},
		{"select", "select {case out<-alloc(1):case out<-fetch(2):}", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "time"
//go:noinline
func alloc(n uint64)[]uint64{
 a:=make([]uint64,1)
 a[0]=n
 return a
}
func fetch(n uint64)[]uint64{
 a:=alloc(n)
 time.Sleep(1<<63-1)
 return a
}
func run(out chan<- []uint64,ready chan<- int){
 ready<-1
 `+tc.body+`
 println("unexpected send")
}
func main(){
 out:=make(chan []uint64)
 ready:=make(chan int,1)
 go run(out,ready)
 <-ready
 time.Sleep(time.Millisecond)
 println("ok")
}`)
			checkSuspendedFrames(t, dir, tc.owners, func(id uint64) uint64 { return id })
		})
	}
}

func TestCancelSliceComplete(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("time";"io")
func fetch(n int)([]byte,error){
 b:=make([]byte,3)
 time.Sleep(time.Millisecond)
 if n<0{return nil,io.ErrClosedPipe}
 b[0]=byte(n)
 return b,nil
}
func run(c chan int){
 b,e:=fetch(42)
 empty,f:=fetch(-1)
 if e==nil && len(b)>0 && empty==nil && f==io.ErrClosedPipe {c<-int(b[0]);return}
 c<-0
}
func main(){c:=make(chan int);go run(c);println(<-c)}`)
	checkProfiles(t, dir, "42\n")
}

func TestCancelSliceReject(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"repeated owner", "func take()([]byte,[]byte){b:=make([]byte,8);time.Sleep(1);return b,b}", "x,y:=take();println(len(x),len(y))"},
		{"borrow", "func take(p []byte)[]byte{time.Sleep(1);return p}", "b:=make([]byte,8);x:=take(b);println(len(x))"},
		{"defer", "func take()[]byte{time.Sleep(1);return make([]byte,8)}", "defer take()"},
		{"ignored", "func take()[]byte{time.Sleep(1);return make([]byte,8)}", "take()"},
		{"condition", "func take()[]byte{time.Sleep(1);return make([]byte,8)}", "if len(take())==8 {println(1)}"},
		{"exported", "func Take()[]byte{time.Sleep(1);return make([]byte,8)}", "x:=Take();println(len(x))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "time"
`+tc.decl+`
func run(c chan int){`+tc.body+`;c<-1}
func main(){c:=make(chan int);go run(c);println(<-c)}`)
			rejectProfiles(t, dir)
		})
	}
}
