// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestContextSignals(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"private", `
 root := context.TODO()
 println(root.Done()==nil,context.Background().Err()==nil)
 ctx,cancel:=context.WithCancel(root)
 defer cancel()
 saved:=ctx.Err()
 cancel()
 cancel()
 println(saved==nil,ctx.Done()!=nil,context.Canceled==ctx.Err())`, "true true\ntrue true true\n"},
		{"publication", `
 ctx,cancel:=context.WithCancel(context.Background())
 done:=make(chan bool)
 go func(){
  <-ctx.Done()
  done<-ctx.Err()==context.Canceled
 }()
 cancel()
 println(<-done)`, "true\n"},
		{"withdraw", `
 ctx,cancel:=context.WithTimeout(context.Background(),time.Hour)
 defer cancel()
 done:=make(chan bool)
 go func(){<-ctx.Done();done<-ctx.Err()==context.Canceled}()
 go func(){<-ctx.Done();done<-ctx.Err()==context.Canceled}()
 saved:=ctx.Err()
 time.Sleep(time.Millisecond)
 cancel()
 cancel()
 a:=<-done
 b:=<-done
 println(saved==nil,a,b,ctx.Err()!=context.DeadlineExceeded)`, "true true true true\n"},
		{"expiry", `
 ctx,cancel:=context.WithTimeout(context.Background(),time.Millisecond)
 defer cancel()
 done:=make(chan bool)
 go func(){<-ctx.Done();done<-ctx.Err()==context.DeadlineExceeded}()
 println(<-done)
 cancel()
 println(ctx.Err()==context.DeadlineExceeded)`, "true\ntrue\n"},
		{"already expired", `
 n:=0
 ctx,cancel:=context.WithTimeout(context.Background(),duration(&n))
 println(n,ctx.Err()==context.DeadlineExceeded)
 cancel()
 select{case <-ctx.Done():println(ctx.Err()!=context.Canceled);default:println("late")}`, "1 true\ntrue\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import("context";"time")
func duration(n *int) time.Duration{*n++;return -time.Second}
func main(){
`+tc.body+`
}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestContextReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"address", "println(&ctx)"},
		{"reassignment", "ctx=context.TODO()"},
		{"escape", "other:=cancel;other()"},
		{"worker alias", "go func(){other:=cancel;other()}()"},
		{"reassign control", "go func(){cancel=func(){}}()"},
		{"method value", "f:=ctx.Err;println(f()==nil)"},
		{"replace identity", "context.Canceled=nil"},
		{"saved escape", "e:=ctx.Err();println(&e)"},
		{"alias channel", "c:=ctx.Done();println(c==nil)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "context"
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

func TestContextTransitions(t *testing.T) {
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"omit expiry", "if !ownershipTimerClaim(gate, true) {", "if false {", "missing timer operation runtime.ownershipTimerClaim"},
		{"duplicate expiry", "if !ownershipTimerClaim(gate, true) {", "ownershipTimerClaim(gate,true);if !ownershipTimerClaim(gate,true){", "unexpected timer operation runtime.ownershipTimerClaim"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import("context";"time")
func main(){ctx,cancel:=context.WithTimeout(context.Background(),time.Second);defer cancel();<-ctx.Done()}`)
			overlay := runtimeSourceOverlay(t, "ownership_timer_linux_amd64.go", [2]string{tc.old, tc.replacement})
			if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "ownership: "+tc.want) {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}

// Hold a distinct allocation in every worker across the wait. The
// controller cancels after publication, while the timer is still live.
// Every payload must be delivered and released exactly once.
func TestContextLedger(t *testing.T) {
	for _, tc := range []struct{ name, start, cancel string }{
		{"direct", "ctx,cancel:=context.WithTimeout(context.Background(),time.Hour);defer cancel()", "cancel()"},
		{"absolute", "p,stop:=context.WithDeadline(context.Background(),time.Now().Add(time.Hour));ctx,cancel:=context.WithTimeout(p,2*time.Hour);defer cancel()", "go stop()"},
		{"worker", "p,stop:=context.WithCancel(context.Background());ctx,cancel:=context.WithTimeout(p,time.Hour);defer cancel()", "go stop()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import("context";"time")
//go:noinline
func cell(v int)*int{return new(v)}
func main(){
 `+tc.start+`
 ready:=make(chan int,65)
 done:=make(chan int,65)
 for i:=range 65{
  go func(){
   p:=cell(i+1)
   ready<-1
   <-ctx.Done()
   if ctx.Err()==context.Canceled{done<-*p}
  }()
 }
 for range 65{<-ready}
 `+tc.cancel+`
 sum:=0
 for range 65{n:=<-done;sum+=n}
 if sum==2145{println("ok")}
}`)
			checkSuspendedOwners(t, dir, 8)
		})
	}
}

// Either cancellation or the deadline can win. Each reader must see
// the same winner as the controller, even after another call to cancel.
func TestContextRace(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("context";"time")
func main(){
 ctx,cancel:=context.WithTimeout(context.Background(),time.Microsecond)
 defer cancel()
 done:=make(chan bool,8)
 for range 8{
  go func(){
   <-ctx.Done()
   saved:=ctx.Err()
   if saved==context.Canceled{done<-true}else if saved==context.DeadlineExceeded{done<-false}else{println("missing cause")}
  }()
 }
 time.Sleep(time.Microsecond)
 cancel()
 explicit:=ctx.Err()==context.Canceled
 for range 8{
  v:=<-done
  if v!=explicit{println("inconsistent cause")}
 }
 println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestContextDeclaration(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "context"
func main(){ctx,cancel:=context.WithCancel(context.Background());cancel();println(ctx.Err()!=nil)}`)
	const decl = "func WithCancel(parent Context) (Context, CancelFunc)"
	overlay := packageSourceOverlay(t, "context", "ownership.go", [2]string{decl, decl + " {return parent,nil}"})
	if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "ownership: invalid context operation declaration") {
		t.Fatalf("expected invalid context declaration: %v %s", err, out)
	}
}

// Cancellation flows down a tree. An earlier decision in a subtree
// survives later cancellation of its parent. The tests cover the local
// and scheduler representations as well as children created after close.
func TestContextTree(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"local", `
 p,stop:=context.WithCancel(context.Background())
 a,left:=context.WithCancel(p)
 b,right:=context.WithCancel(p)
 defer right()
 c,end:=context.WithCancel(a)
 defer end()
 saved:=c.Err()
 left()
 println(saved==nil,c.Err()==context.Canceled,p.Err()==nil,b.Err()==nil)
 stop()
 println(b.Err()==context.Canceled)`, "true true true true\ntrue\n"},
		{"branch", `
 root,stop:=context.WithCancel(context.Background())
 a,left:=context.WithCancel(root)
 b,right:=context.WithTimeout(root,time.Hour)
 defer right()
 c,end:=context.WithCancel(a)
 defer end()
 d,expire:=context.WithTimeout(root,0)
 defer expire()
 left()
 println(c.Err()==context.Canceled,b.Err()==nil,root.Err()==nil)
 stop()
 <-b.Done()
 println(b.Err()==context.Canceled,d.Err()==context.DeadlineExceeded)`, "true true true\ntrue true\n"},
		{"late", `
 p,stop:=context.WithCancel(context.Background())
 stop()
 a,end:=context.WithTimeout(p,-1)
 defer end()
 <-a.Done()
 println(a.Err()==context.Canceled)`, "true\n"},
		{"inherited", `
 p,stop:=context.WithTimeout(context.Background(),time.Millisecond)
 defer stop()
 a,cancel:=context.WithCancel(p)
 defer cancel()
 b,end:=context.WithTimeout(a,time.Hour)
 defer end()
 <-b.Done()
 println(p.Err()==context.DeadlineExceeded,a.Err()==context.DeadlineExceeded,b.Err()==context.DeadlineExceeded)`, "true true true\n"},
		{"independent", `
 p,stop:=context.WithTimeout(context.Background(),time.Hour)
 defer stop()
 a,end:=context.WithTimeout(p,time.Millisecond)
 defer end()
 <-a.Done()
 println(a.Err()==context.DeadlineExceeded,p.Err()==nil)
 stop()
 println(a.Err()==context.DeadlineExceeded,p.Err()==context.Canceled)`, "true true\ntrue true\n"},
		{"concurrent", `
 p,stop:=context.WithTimeout(context.Background(),time.Hour)
 defer stop()
 a,end:=context.WithCancel(p)
 defer end()
 done:=make(chan bool)
 go func(){stop();<-p.Done();done<-p.Err()==context.Canceled}()
 go stop()
 <-a.Done()
 x:=<-done
 println(x,a.Err()==context.Canceled)`, "true true\n"},
		{"worker exit", `
 p,stop:=context.WithCancel(context.Background())
 go func(){defer stop()}()
 <-p.Done()
 println(p.Err()==context.Canceled)`, "true\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import("context";"time")
const _=time.Second
func main(){
`+tc.body+`
}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestContextLinkTransitions(t *testing.T) {
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"omit inheritance", "if !ownershipTimerClaim(child, from.state.expired) {", "if false {", "missing timer operation runtime.ownershipTimerClaim"},
		{"duplicate parent lookup", "p, from := ownershipLookupChannel(parent)", "ownershipLookupChannel(parent);p,from:=ownershipLookupChannel(parent)", "unexpected timer operation runtime.ownershipLookupChannel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import("context";"time")
func main(){
 p,stop:=context.WithCancel(context.Background())
 a,cancel:=context.WithTimeout(p,time.Hour)
 defer cancel()
 stop()
 <-a.Done()
}`)
			overlay := runtimeSourceOverlay(t, "ownership_timer_linux_amd64.go", [2]string{tc.old, tc.replacement})
			if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "ownership: "+tc.want) {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}

// Compare complete timestamps. Equal instants can have distinct locations
// or monotonic readings, and the second result distinguishes a real zero
// deadline from the absence of a deadline.
func TestContextDeadline(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"zero", `
 d,ok:=context.TODO().Deadline()
 root,cancel:=context.WithCancel(context.Background())
 defer cancel()
 r,present:=root.Deadline()
 println(d.IsZero(),ok,r.IsZero(),present)
 ctx,stop:=context.WithDeadline(root,time.Time{})
 defer stop()
 d,ok=ctx.Deadline()
 println(d.IsZero(),ok,ctx.Err()==context.DeadlineExceeded)`, "true false true false\ntrue true true\n"},
		{"capture", `
 calls:=0
 ctx,stop:=context.WithDeadline(context.Background(),instant(&calls))
 defer stop()
 d,ok:=ctx.Deadline()
 println(calls,ok,d.Unix(),ctx.Err()==context.DeadlineExceeded)`, "1 true 42 true\n"},
		{"manual", `
 d:=time.Now().Add(time.Hour)
 saved:=d
 p,stop:=context.WithDeadline(context.Background(),d)
 ctx,cancel:=context.WithCancel(p)
 defer cancel()
 d=d.Add(-time.Hour)
 stop()
 v,ok:=ctx.Deadline()
 println(ok,v==saved,ctx.Err()==context.Canceled)`, "true true true\n"},
		{"equal", `
 d:=time.Now().Add(time.Hour)
 p,stop:=context.WithDeadline(context.Background(),d)
 defer stop()
 ctx,cancel:=context.WithDeadline(p,d.UTC())
 defer cancel()
 v,ok:=ctx.Deadline()
 println(ok,v==d.UTC(),v==d)`, "true true false\n"},
		{"earlier", `
 p,stop:=context.WithTimeout(context.Background(),time.Hour)
 defer stop()
 d:=time.Now().Add(time.Millisecond)
 ctx,cancel:=context.WithDeadline(p,d)
 defer cancel()
 <-ctx.Done()
 v,ok:=ctx.Deadline()
 println(ok,v==d,p.Err()==nil,ctx.Err()==context.DeadlineExceeded)`, "true true true true\n"},
		{"later", `
 d:=time.Now().Add(time.Millisecond)
 p,stop:=context.WithDeadline(context.Background(),d)
 defer stop()
 ctx,cancel:=context.WithTimeout(p,time.Hour)
 defer cancel()
 done:=make(chan bool)
 go func(){
  v,ok:=ctx.Deadline()
  <-ctx.Done()
  done<-ok && v==d && ctx.Err()==context.DeadlineExceeded
 }()
 success:=<-done
 println(success,p.Err()==context.DeadlineExceeded)`, "true true\n"},
		{"canceled", `
 p,stop:=context.WithTimeout(context.Background(),time.Hour)
 stop()
 ctx,cancel:=context.WithDeadline(p,time.Unix(0,0))
 defer cancel()
 d,ok:=ctx.Deadline()
 println(ok,d.Unix(),ctx.Err()==context.Canceled)`, "true 0 true\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import("context";"time")
func instant(n *int)time.Time{*n++;return time.Unix(42,0)}
func main(){
`+tc.body+`
}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

// The only path to time.Time and its methods goes through the results
// of an interface in a different archive.
func TestContextDeadlineResult(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "context"
func main(){
 d,ok:=context.Background().Deadline()
 println(d.IsZero(),ok)
 ctx,cancel:=context.WithTimeout(context.Background(),0)
 defer cancel()
 v,present:=ctx.Deadline()
 println(v.IsZero(),present)
}`)
	checkProfiles(t, dir, "true false\nfalse true\n")
}

// Keep a request buffer live across a blocking read. Only the deadline
// worker can finish the stream. It must run even with a single processor.
func TestContextSocketDeadline(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("context";"encoding/json";"syscall";"time")
func main(){
 pair,e:=syscall.Socketpair(syscall.AF_UNIX,syscall.SOCK_STREAM,0)
 if e!=nil{return}
 defer syscall.Close(pair[0])
 defer syscall.Close(pair[1])
 writer:=pair[1]
 msg:=[]byte{'{','"','i','d','"',':','4','2','}'}
 if n,err:=syscall.Write(writer,msg);n!=len(msg)||err!=nil{return}
 p,stop:=context.WithDeadline(context.Background(),time.Now().Add(5*time.Millisecond))
 defer stop()
 ctx,cancel:=context.WithTimeout(p,time.Hour)
 defer cancel()
 finished:=make(chan bool)
 go func(){
  d,ok:=ctx.Deadline()
  <-ctx.Done()
  err:=syscall.Shutdown(writer,syscall.SHUT_WR)
  finished<-err==nil && ok && time.Until(d)<=0 && ctx.Err()==context.DeadlineExceeded
 }()
 size:=read(pair[0])
 expired:=<-finished
 println(expired,size)
}
func read(fd int)int{
 buf:=make([]byte,65537)
 used:=0
 for used<len(buf){
  n,err:=syscall.Read(fd,buf[used:])
  if err==syscall.EINTR{continue}
  if err!=nil||n<0||n>len(buf)-used{return -1}
  if n==0{break}
  used+=n
 }
 if json.Valid(buf[:used]){return used}
 return -2
}`)
	t.Setenv("GOMAXPROCS", "1")
	checkProfiles(t, dir, "true 9\n")
}

func TestContextClockContract(t *testing.T) {
	for _, tc := range []struct{ name, before, after string }{
		{"deadline", "func (d Duration) deadline() Time  { return Now().Add(d) }", "func (d Duration) deadline() int { return 0 }"},
		{"remaining", "remaining() Duration { return Until(t) }", "remaining() int64 { return 0 }"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "context"
func main(){ctx,cancel:=context.WithTimeout(context.Background(),1);defer cancel();<-ctx.Done()}`)
			overlay := packageSourceOverlay(t, "time", "ownership_linux_amd64.go", [2]string{tc.before, tc.after})
			if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "ownership: missing or invalid checked clock method "+tc.name) {
				t.Fatalf("want clock signature rejection: %v %s", err, out)
			}
		})
	}
}
