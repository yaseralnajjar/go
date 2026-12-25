// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

func TestCallbackTimer(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"immediate", `
c:=make(chan int)
n:=42
t:=time.AfterFunc(-1,func(){c<-n})
got:=<-c
println(got,t.Stop(),t.Stop())`, "42 false false\n"},
		{"stopped", `
t:=time.AfterFunc(time.Hour,func(){println("bad")})
b:=false
println(b&&t.Stop(),t.Stop(),t.Stop())`, "false true false\n"},
		{"blocked callback", `
started:=make(chan int)
done:=make(chan int)
t:=time.AfterFunc(0,func(){started<-1;done<-42})
<-started
println(t.Stop(),<-done)`, "false 42\n"},
		{"pending shutdown", `
out:=make(chan int)
time.AfterFunc(time.Hour,func(){out<-1})
time.AfterFunc(time.Millisecond,func(){out<-2})
println(<-out)`, "2\n"},
		{"withdraw", `
t:=time.AfterFunc(time.Hour,func(){println("bad")})
time.Sleep(time.Millisecond)
println(t.Stop())
time.Sleep(time.Millisecond)`, "true\n"},
		{"deferred", `
t:=time.AfterFunc(time.Hour,named)
defer t.Stop()
println("ok")`, "ok\n"},
		{"argument once", `
n:=0
c:=make(chan int)
time.AfterFunc(duration(&n),func(){c<-42})
v:=<-c
println(n,v)`, "1 42\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "time"
func named(){println("bad")}
func duration(n *int)time.Duration{*n++;return time.Millisecond}
func main(){
`+tc.body+`
}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

// Either the controller prevents the callback from starting or the
// callback wins and is joined by the receiver. Never require one
// particular winner on the deadline boundary.
func TestCallbackTimerClaim(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
func main(){
 done:=make(chan int,1)
 t:=time.AfterFunc(time.Millisecond,func(){done<-42})
 time.Sleep(time.Millisecond)
 if !t.Stop(){ if <-done!=42{return} }
 time.Sleep(time.Millisecond)
 println(len(done),t.Stop())
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		for i := range 16 {
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Env = append(cmd.Environ(), "GOMAXPROCS="+[]string{"1", "2", "4", "8"}[i%4])
			if out, err := cmd.CombinedOutput(); err != nil || string(out) != "0 false\n" {
				t.Fatalf("trial %d %v: %v %q", i, flags, err, out)
			}
		}
	}
}

func TestCallbackTimerReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"reset", "t.Reset(time.Second)"},
		{"timer channel", "println(len(t.C))"},
		{"alias", "x:=t;println(x.Stop())"},
		{"other controller", "go func(){println(t.Stop())}()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "time"
func main(){
 t:=time.AfterFunc(time.Hour,func(){println(1)})
 `+tc.body+`
}`)
			rejectProfilesWith(t, dir, "time.AfterFunc")
		})
	}
}

func TestCallbackTimerDeclaration(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
func main(){time.AfterFunc(time.Hour,func(){println(1)})}`)
	const decl = "func AfterFunc(d Duration, f func()) *Timer"
	overlay := packageSourceOverlay(t, "time", "ownership_linux_amd64.go", [2]string{decl, decl + " { return nil }"})
	if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "ownership: invalid time.") {
		t.Fatalf("expected invalid timer callback declaration: %v %s", err, out)
	}
}

// Alter one transition at a time, independently of the compiler's
// acceptance of the original source. A missing claim must never turn
// expiry into an unconditional call of a stopped function.
func TestCallbackTimerTransitions(t *testing.T) {
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"signal", "ownershipRegister(signal, 0, false, 0, nil)", "", "unexpected timer operation runtime.ownershipAwait"},
		{"deadline", "ownershipRegister(nil, 1, false, deadline, nil)", "", "unexpected timer operation runtime.ownershipAwait"},
		{"claim", "return ownershipTimerClaim(signal, slot.signal.outcome)", "return true", "missing scheduler call from runtime.ownershipTimerWait"},
		{"close", "ownershipClose(unsafe.Pointer(slot), false)", "", "missing timer operation runtime.ownershipClose"},
		{"duplicate", "ownershipClose(unsafe.Pointer(slot), false)", "ownershipClose(unsafe.Pointer(slot), false);ownershipClose(unsafe.Pointer(slot), false)", "unexpected timer operation runtime.ownershipClose"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "time"
func main(){t:=time.AfterFunc(time.Hour,func(){println("bad")});println(t.Stop())}`)
			overlay := runtimeSourceOverlay(t, "ownership_timer_linux_amd64.go", [2]string{tc.old, tc.replacement})
			if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "ownership: "+tc.want) {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}
