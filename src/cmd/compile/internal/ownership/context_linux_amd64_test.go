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
		{"worker control", "go cancel()"},
		{"capture control", "go func(){cancel()}()"},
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
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("context";"time")
//go:noinline
func cell(v int)*int{return new(v)}
func main(){
 ctx,cancel:=context.WithTimeout(context.Background(),time.Hour)
 defer cancel()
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
 cancel()
 sum:=0
 for range 65{n:=<-done;sum+=n}
 if sum==2145{println("ok")}
}`)
	checkSuspendedOwners(t, dir, 8)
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
