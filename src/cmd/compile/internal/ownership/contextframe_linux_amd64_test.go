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
