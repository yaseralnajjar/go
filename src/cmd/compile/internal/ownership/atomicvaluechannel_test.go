// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// Each reader can observe either channel. Closing the old channel must
// still wake readers that retained it after publication of its successor.
func TestPublishedNotification(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("sync/atomic"; "time")
func main(){
 var done atomic.Value
 old:=make(chan struct{})
 next:=make(chan struct{})
 done.Store((<-chan struct{})(old))
 out:=make(chan int,8)
 for range 32{
  go func(){
   select{
   case <-done.Load().(<-chan struct{}):out<-1
   case <-time.After(5*time.Second):out<-0
   }
  }()
 }
 t:=time.AfterFunc(time.Millisecond,func(){close(old)})
 u:=time.AfterFunc(2*time.Millisecond,func(){close(next)})
 done.Store((<-chan struct{})(next))
 n:=0
 for range 32{n+=<-out}
 <-old
 <-next
 println(n,t.Stop(),u.Stop())
}`)
	checkProfiles(t, dir, "32 false false\n")
}

func TestPublishedChannel(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"reader", `
ch:=make(chan struct{})
v.Store(ch)
go func(){close(ch)}()
<-v.Load().(chan struct{})
println(true)`, "true\n"},
		{"identity", `
a:=make(chan int)
b:=make(chan int)
v.Store(a)
go func(){a<-1}()
go func(){b<-2}()
println(v.CompareAndSwap(b,b),v.CompareAndSwap(a,b))
println(<-v.Load().(chan int))
println(<-a)`, "false true\n2\n1\n"},
		{"generations", `
a:=make(chan int)
b:=make(chan int)
v.Store(a)
go func(){a<-1}()
go func(){b<-2}()
saved:=v.Swap(b).(chan int)
current:=v.Load().(chan int)
println(<-saved,<-current)`, "1 2\n"},
		{"order", `
a:=make(chan int)
b:=make(chan int)
v.Store(a)
go func(){a<-1}()
go func(){b<-2}()
println(<-v.Swap(b).(chan int),<-v.Load().(chan int))`, "1 2\n"},
		{"send", `
a:=make(chan int,1)
b:=make(chan int,1)
v.Store(a)
finished:=make(chan int)
go func(){v.Load().(chan int)<-42;finished<-1}()
v.Store(b)
<-finished
println(len(a)+len(b))`, "1\n"},
		{"readiness", `
a:=make(chan struct{})
b:=make(chan struct{})
out:=make(chan int)
v.Store(a)
close(a)
go func(){select{case <-v.Load().(chan struct{}):out<-1;default:out<-0}}()
println(<-out)
v.Store(b)
go func(){select{case <-v.Load().(chan struct{}):out<-1;default:out<-0}}()
println(<-out)`, "1\n0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync/atomic"
func main(){
 var v atomic.Value
`+tc.body+`
}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestPublishedChannelReject(t *testing.T) {
	for _, tc := range []struct{ name, body, reason string }{
		{"typed nil", `var ch chan int;v.Store(ch)`, "stable creation"},
		{"change direction", `a:=make(chan int);v.Store(a);v.Store((<-chan int)(a))`, "one concrete type"},
		{"uninitialized", `a:=make(chan int);println(<-v.Load().(chan int));v.Store(a)`, "published value"},
		{"future channel", `a:=make(chan int);v.Store(a);go func(){println(<-v.Load().(chan int))}();b:=make(chan int);v.Store(b);b<-1`, "live entry handles"},
		{"escape", `a:=make(chan int);v.Store(a);println(v.Load().(chan int))`, "atomic.Value"},
		{"saved escape", `a:=make(chan int);v.Store(a);x:=v.Load().(chan int);println(x)`, "checked operation"},
		{"duplicate close", `a:=make(chan int);v.Store(a);go func(){<-a}();close(a);close(v.Load().(chan int))`, "exclusive close"},
		{"send after close", `a:=make(chan int);v.Store(a);go func(){<-a}();close(a);v.Load().(chan int)<-3`, "exclusive close"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync/atomic"
func main(){
 var v atomic.Value
`+tc.body+`
}`)
			rejectProfilesWith(t, dir, tc.reason)
		})
	}
}

func TestReceiveProjection(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type result struct{ Data [2]int32 }
func main(){
 c:=make(chan result)
 go func(){
  c<-result{[2]int32{4,5}}
  c<-result{[2]int32{6,7}}
 }()
 println((<-c).Data[1],(<-c).Data[0])
}`)
	checkProfiles(t, dir, "5 6\n")
}
