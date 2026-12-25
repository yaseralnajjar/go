// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// A relay never imports the concrete clock package. The leaf sees
// cancellation only after publishing its first observation.
func TestContextForwarding(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "context"
func stopped(ctx context.Context)bool{return ctx.Err()!=nil}
func Status(ctx context.Context)int{
 if stopped(ctx){return 2}
 d,ok:=ctx.Deadline()
 if ok&&!d.IsZero(){return 1}
 return 0
}
func Observe(ctx context.Context,ready chan<- int)bool{
 ready<-1
 <-ctx.Done()
 return ctx.Err()==context.Canceled
}`)
	write(t, dir, "relay/relay.go", `package relay
import("context";"example.org/check/leaf")
func Status(ctx context.Context)int{return leaf.Status(ctx)}
func Observe(ctx context.Context,ready chan<- int)bool{return leaf.Observe(ctx,ready)}`)
	write(t, dir, "main.go", `package main
import("context";"time";"example.org/check/relay")
func main(){
 root:=context.Background()
 ctx,cancel:=context.WithTimeout(root,time.Hour)
 alias:=ctx
 ready:=make(chan int)
 done:=make(chan bool)
 go func(){
  success:=relay.Observe(alias,ready)
  done<-success
 }()
 <-ready
 a:=relay.Status(root)
 b:=relay.Status(ctx)
 cancel()
 c:=relay.Status(alias)
 ok:=<-done
 println(a,b,c,ok)
}`)
	checkProfiles(t, dir, "0 1 2 true\n")
}

func TestContextWorker(t *testing.T) {
	dir := setup(t)
	write(t, dir, "watch/watch.go", `package watch
import "context"
func Wait(ctx context.Context, n int, done chan<- int){
 <-ctx.Done()
 if ctx.Err()==context.Canceled{done<-n}else{done<-0}
}`)
	write(t, dir, "main.go", `package main
import("context";"example.org/check/watch")
func main(){
 ctx,cancel:=context.WithCancel(context.Background())
 other:=ctx
 done:=make(chan int)
 n:=42
 go watch.Wait(other,n,done)
 n++
 cancel()
 v:=<-done
 println(v,n)
}`)
	checkProfiles(t, dir, "42 43\n")
}

func TestContextResults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "context"
func same(a,b context.Context)bool{
 if a.Err()==nil{return b.Err()==nil}
 return b.Err()!=nil
}
func main(){
 root:=context.Background()
 a,stop:=context.WithCancel(root)
 b,end:=context.WithCancel(a)
 defer end()
 if !same(a,b){return}
 end()
 println(same(a,b))
 stop()
 for range 2 {
  ok:=same(b,a)
  println(ok)
 }
 compare:=same
 println(compare(context.TODO(),root))
}`)
	checkProfiles(t, dir, "false\ntrue\ntrue\ntrue\n")
}

func TestContextFrameReject(t *testing.T) {
	for _, tc := range []struct{ name, helper, body string }{
		{"rebind", "ctx=context.TODO();return ctx.Err()!=nil", "println(use(ctx))"},
		{"address", "println(&ctx);return true", "println(use(ctx))"},
		{"store", "saved=ctx;return true", "println(use(ctx))"},
		{"recursive", "return use(ctx)", "println(use(ctx))"},
		{"defer", "return ctx.Err()!=nil", "defer use(ctx)"},
		{"indirect call", "return ctx.Err()!=nil", "f:=use;p:=&f;println((*p)(ctx))"},
		{"unverified", "return ctx.Err()!=nil", "println(use(saved))"},
		{"saved handle", "ch:=ctx.Done();return ch!=nil", "println(use(ctx))"},
		{"worker rebind", "return ctx.Err()!=nil", "go use(ctx);ctx=context.TODO()"},
		{"conditional", "return ctx.Err()!=nil", "if ctx.Err()!=nil && use(ctx){println(1)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			global := ""
			if tc.name == "store" || tc.name == "unverified" {
				global = "var saved context.Context"
			}
			write(t, dir, "main.go", `package main
import "context"
`+global+`
func use(ctx context.Context)bool{`+tc.helper+`}
func main(){
 ctx,cancel:=context.WithCancel(context.Background())
 defer cancel()
 println(ctx.Err()==nil)
 `+tc.body+`
}`)
			rejectProfilesWith(t, dir, "ownership:")
		})
	}
}

// The goroutine borrows the signal, while the payload belongs to the
// worker. Cancellation must not lose the payload or release it twice.
func TestContextWorkerLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "jobs/jobs.go", `package jobs
import "context"
//go:noinline
func cell(v int)*int{return new(v)}
func Work(ctx context.Context,n int,ready,done chan<- int){
 p:=cell(n)
 ready<-1
 <-ctx.Done()
 if ctx.Err()==context.Canceled{done<-*p}
}`)
	write(t, dir, "main.go", `package main
import("context";"time";"example.org/check/jobs")
func main(){
 parent,stop:=context.WithTimeout(context.Background(),time.Hour)
 child,end:=context.WithCancel(parent)
 defer end()
 ready:=make(chan int,65)
 done:=make(chan int,65)
 for i:=range 65{go jobs.Work(child,i+1,ready,done)}
 for range 65{<-ready}
 stop()
 sum:=0
 for range 65{n:=<-done;sum+=n}
 if sum==2145{println("ok")}
}`)
	checkSuspendedOwners(t, dir, 8)
}

// The parent is a scheduler signal. Each worker has a separate timer,
// and each wait must withdraw both registrations before slot reuse.
func TestContextBorrowedLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("context";"time")
//go:noinline
func cell(n int)*int{return new(n)}
func main(){
 p,stop:=context.WithCancel(context.Background())
 ready:=make(chan int,65)
 done:=make(chan int,65)
 changed:=make(chan int)
 for i:=range 65{
  go func(){
   x:=cell(i+1)
   a,finish:=context.WithTimeout(p,time.Hour)
   defer finish()
   b,drop:=context.WithCancel(a)
   defer drop()
   ready<-1
   select{case <-changed:println("unexpected update");case <-b.Done():}
   <-a.Done()
   select{case <-b.Done():default:println("lost cancellation")}
   if b.Err()==context.Canceled && p.Err()==context.Canceled{done<-*x}else{done<-0}
  }()
 }
 for range 65{<-ready}
 stop()
 sum:=0
 for range 65{n:=<-done;sum+=n}
 if sum==2145{println("ok")}
}`)
	checkSuspendedOwners(t, dir, 8)
}

func TestContextBorrowedForwarding(t *testing.T) {
	dir := setup(t)
	write(t, dir, "request/wait.go", `package request
import("context";"time")
type Status struct{Changed,Expired,Canceled bool}
func Wait(p context.Context,d time.Duration,changed <-chan int)Status{
 ctx,c:=context.WithTimeout(p,d)
 defer c()
 var s Status
 select{
 case <-changed:s.Changed=true
 case <-ctx.Done():
  s.Canceled=ctx.Err()==context.Canceled
  s.Expired=ctx.Err()==context.DeadlineExceeded
 }
 return s
}`)
	write(t, dir, "main.go", `package main
import("context";"example.org/check/request";"time")
func main(){
 p,stop:=context.WithCancel(context.Background())
 changed:=make(chan int,1)
 events:=make(chan bool)
 changed<-1
 go func(){
  a:=request.Wait(p,time.Hour,changed)
  b:=request.Wait(p,time.Millisecond,changed)
  events<-a.Changed&&b.Expired&&p.Err()==nil
  c:=request.Wait(p,time.Hour,changed)
  events<-c.Canceled
 }()
 println(<-events)
 stop()
 println(<-events)
}`)
	checkProfiles(t, dir, "true\ntrue\n")
}

func TestContextBorrowedOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("context";"time")
func main(){
 root,stop:=context.WithTimeout(context.Background(),time.Hour)
 ack:=make(chan bool)
 go func(){
  a,end:=context.WithTimeout(root,2*time.Hour)
  defer end()
  x,yes:=a.Deadline()
  y,ok:=root.Deadline()
  b,closeB:=context.WithTimeout(a,-time.Second)
  manual,cancel:=context.WithTimeout(a,time.Minute)
  saved:=manual.Err()
  cancel()
  <-manual.Done()
  ack<-x==y&&yes&&ok&&a.Err()==nil
  <-a.Done()
  closeB()
  late,c:=context.WithTimeout(a,0)
  defer c()
  <-late.Done()
  ack<-saved==nil&&manual.Err()==context.Canceled&&b.Err()==context.DeadlineExceeded&&late.Err()==context.Canceled
 }()
 println(<-ack)
 stop()
 println(<-ack)
}`)
	checkProfiles(t, dir, "true\ntrue\n")
}

// Shutdown while a worker is waiting on the parent and a distant
// timeout must first unlink the selection, then drop the payload.
func TestContextBorrowedShutdown(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("context";"time")
//go:noinline
func cell(n int)*int{return new(n)}
func main(){
 root,stop:=context.WithCancel(context.Background())
 ready:=make(chan int,1)
 go func(){
  p:=cell(1)
  ctx,c:=context.WithTimeout(root,time.Hour)
  defer c()
  ready<-1
  <-ctx.Done()
  println(*p)
 }()
 <-ready
 if root.Err()!=nil{stop()}
 println("ok")
}`)
	checkSuspendedFrames(t, dir, 1, func(id uint64) uint64 { return id })
}

func TestContextBorrowedReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"arbitrary defer", "defer println(1)"},
		{"aliased cancel", "alias:=c;defer alias()"},
		{"return signal", "ch:=ctx.Done();<-ch"},
		{"rebound context", "ctx=p"},
		{"worker capture", "go func(){<-ctx.Done()}()"},
		{"exposed receive", "_,ok:=<-ctx.Done();println(ok)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "context"
func work(p context.Context){
 ctx,c:=context.WithTimeout(p,0)
 defer c()
 `+tc.body+`
 println(ctx.Err()==nil)
}
func main(){
 p,stop:=context.WithCancel(context.Background())
 defer stop()
 go work(p)
}`)
			rejectProfilesWith(t, dir, "ownership:")
		})
	}
}
