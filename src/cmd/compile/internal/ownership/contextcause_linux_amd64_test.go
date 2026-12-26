// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestContextCauses(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"first wins", `
 parent,stop:=context.WithCancelCause(context.Background())
 child,cancel:=context.WithCancelCause(parent)
 sibling,end:=context.WithCancel(parent)
 before:=context.Cause(parent)
 cancel(second)
 stop(first)
 cancel(nil)
 end()
 after:=context.Cause(child)
 println(before==nil,after==second,after!=first,child.Err()==context.Canceled)
 println(context.Cause(parent)==first,context.Cause(sibling)==first,sibling.Err()!=first)
 late,done:=context.WithTimeoutCause(parent,-time.Second,second)
 defer done()
 println(late.Err()==context.Canceled,context.Cause(late)==first)`, "true true true true\ntrue true true\ntrue true\n"},
		{"distinct events", `
 manual,stop:=context.WithCancelCause(context.Background())
 stop(context.DeadlineExceeded)
 expired,end:=context.WithDeadlineCause(context.TODO(),time.Now(),context.Canceled)
 end()
 println(manual.Err()==context.Canceled,context.Cause(manual)==context.DeadlineExceeded)
 println(expired.Err()==context.DeadlineExceeded,context.Cause(expired)==context.Canceled)
 child,cancel:=context.WithTimeoutCause(expired,0,second)
 defer cancel()
 println(context.Cause(child)==context.Canceled,child.Err()==context.DeadlineExceeded)`, "true true\ntrue true\ntrue true\n"},
		{"nil and early stop", `
 a,stop:=context.WithCancelCause(context.Background())
 defer stop(second)
 stop(nil)
 b,end:=context.WithTimeoutCause(context.Background(),0,nil)
 defer end()
 c,cancel:=context.WithTimeoutCause(context.Background(),time.Hour,first)
 cancel()
 println(context.Cause(a)==a.Err(),context.Cause(b)==context.DeadlineExceeded,context.Cause(c)==context.Canceled)`, "true true true\n"},
		{"detached", `
 parent,stop:=context.WithTimeoutCause(context.Background(),-time.Second,second)
 defer stop()
 request:=context.WithValue(parent,"id",42)
 detached:=context.WithoutCancel(request)
 _,ok:=detached.Deadline()
 id,found:=detached.Value("id").(int)
 println(ok,id,found,detached.Done()==nil,detached.Err()==nil,context.Cause(detached)==nil)
 child,end:=context.WithCancelCause(context.WithoutCancel(request))
 end(first)
 n,has:=child.Value("id").(int)
 println(n,has,context.Cause(child)==first,context.Cause(request)==second)`, "false 42 true true true true\n42 true true true\n"},
		{"shared controller", `
 ctx,stop:=context.WithCancelCause(context.Background())
 defer stop(nil)
 go func(){defer stop(first)}()
 <-ctx.Done()
 stop(second)
 println(context.Cause(ctx)==first,ctx.Err()==context.Canceled)
 child,cancel:=context.WithTimeoutCause(ctx,time.Hour,second)
 defer cancel()
 println(context.Cause(child)==first)`, "true true\ntrue\n"},
		{"private deadline", `
 parent,cancel:=context.WithTimeoutCause(context.Background(),time.Millisecond,first)
 defer cancel()
 child,end:=context.WithTimeoutCause(parent,time.Hour,second)
 defer end()
 <-child.Done()
 end()
 println(context.Cause(child)==first,child.Err()==context.DeadlineExceeded)`, "true true\n"},
		{"worker", `
 parent,stop:=context.WithCancelCause(context.Background())
 child,end:=context.WithTimeoutCause(parent,time.Hour,second)
 defer end()
 done:=make(chan bool)
 go func(){
   <-child.Done()
   nested,cancel:=context.WithTimeoutCause(child,0,second)
   defer cancel()
   done<-context.Cause(nested)==first && nested.Err()==context.Canceled
 }()
 go stop(first)
 ok:=<-done
 println(ok,context.Cause(parent)==first,context.Cause(child)==first)`, "true true true\n"},
		{"timer", `
 parent,end:=context.WithTimeoutCause(context.Background(),time.Millisecond,first)
 defer end()
 child,cancel:=context.WithTimeoutCause(parent,time.Hour,second)
 defer cancel()
 done:=make(chan bool)
 go func(){<-child.Done();done<-context.Cause(child)==first && child.Err()==context.DeadlineExceeded}()
 ok:=<-done
 println(ok,context.Cause(parent)==first)
 late,stop:=context.WithCancelCause(parent)
 stop(second)
 println(context.Cause(late)==first)`, "true true\ntrue\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import("context";"errors";"time")
var first=errors.New("same")
var second=errors.New("same")
func main(){
`+tc.body+`
}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestContextCauseReject(t *testing.T) {
	for _, body := range []string{
		"cancel(context.Canceled);context.Canceled=nil",
		"cause:=context.Cause(ctx);cause=context.Canceled;cancel(cause)",
		"cancel(dynamic())",
		"defer cancel(dynamic())",
		"go cancel(dynamic())",
		"cause:=context.Cause(ctx);println(&cause)",
		"other:=cancel;other(nil)",
		"other:=context.WithoutCancel(dynamicContext());println(other.Done()==nil)",
		"child,stop:=context.WithTimeoutCause(ctx,0,dynamic());stop();println(child.Err()==nil)",
	} {
		t.Run(body, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "context"
func dynamic()error{println("called");return context.Canceled}
func dynamicContext()context.Context{println("called");return context.Background()}
func main(){
 ctx,cancel:=context.WithCancelCause(context.Background())
 defer cancel(nil)
 println(context.Cause(ctx)==nil)
 `+body+`
}`)
			rejectProfilesWith(t, dir, "ownership:")
		})
	}
}

func TestContextCauseFrames(t *testing.T) {
	dir := setup(t)
	write(t, dir, "handler/handler.go", `package handler
import("context";"errors")
var Stopped=errors.New("stopped")
func Check(parent context.Context) bool {
 child,stop:=context.WithCancelCause(parent)
 defer stop(nil)
 stop(Stopped)
 return context.Cause(child)==Stopped && child.Err()==context.Canceled
}`)
	write(t, dir, "main.go", `package main
import("context";"example.org/check/handler")
var alias=handler.Stopped
func main(){
 ctx,stop:=context.WithCancelCause(context.Background())
 ok:=handler.Check(ctx)
 println(ok,context.Cause(ctx)==nil)
 stop(alias)
 inherited:=handler.Check(ctx)
 println(inherited,context.Cause(ctx)==handler.Stopped)
}`)
	checkProfiles(t, dir, "true true\ntrue true\n")
}
