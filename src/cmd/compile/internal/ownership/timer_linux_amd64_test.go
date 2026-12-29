// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestPrivateTimers(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"nested update", `
func duration(ok bool)time.Duration{if ok{return time.Hour};return 0}
func main(){
	t:=time.NewTimer(time.Hour)
	if t.Reset(duration(t.Stop())) || !t.Stop(){return}
	println("ok")
}`},
		{"deferred stop", `
func main(){
	t:=time.NewTimer(0)
	defer t.Stop()
	<-t.C
	if t.Reset(time.Hour){return}
	println("ok")
}`},
		{"stored channel", `
func main(){
	ch:=time.After(0)
	if len(ch)!=0 || cap(ch)!=0{return}
	<-ch
	select{case <-ch:return;default:}
	println("ok")
}`},
		{"state", `
func main(){
	t:=time.NewTimer(time.Hour)
	if !t.Stop() || t.Stop() || t.Reset(0) {return}
	<-t.C
	if t.Stop() || t.Reset(time.Hour) || !t.Reset(-1<<63){return}
	<-t.C
	if t.Stop(){return}
	println("ok")
}`},
		{"live until received", `
func main(){
	t:=time.NewTimer(-1)
	time.Sleep(time.Millisecond)
	if !t.Reset(time.Hour){return}
	select{case <-t.C:return;default:}
	if !t.Stop(){return}
	select{case <-t.C:return;default:}
	t.Reset(0)
	select{case <-t.C: default:return}
	select{case <-t.C:return;default:}
	println("ok")
}`},
		{"operands", `
func duration(n *int) time.Duration{*n++;return 0}
func main(){
	n:=0
	t:=time.NewTimer(duration(&n))
	if n==0 && t.Stop(){return}
	if n!=1 || !t.Reset(duration(&n)) || n!=2{return}
	<-t.C
	if t.Reset(1<<63-1) || !t.Stop(){return}
	println("ok")
}`},
		{"withdrawal", `
func worker(c chan int){ for i:=range 256{c<-i} }
func main(){
	c:=make(chan int)
	go worker(c)
	t:=time.NewTimer(time.Hour)
	for i:=range 256{
		select{case <-t.C:return;case n:= <-c:if n!=i{return}}
		if !t.Reset(time.Hour){return}
	}
	if !t.Stop(){return}
	println("ok")
}`},
		{"expiry", `
func worker(c,out chan int){
	t:=time.NewTimer(time.Millisecond)
	select{case <-c:out<-0;case <-t.C:if t.Stop(){out<-0;return}}
	t.Reset(time.Millisecond)
	<-t.C
	out<-42
}
func main(){c:=make(chan int);out:=make(chan int);go worker(c,out);if <-out==42{println("ok")}}`},
		{"disabled", `
func worker(c chan int){ time.Sleep(time.Millisecond);c<-42 }
func main(){
	c:=make(chan int)
	go worker(c)
	t:=time.NewTimer(0)
	if !t.Stop(){return}
	select{case <-t.C:return;case n:= <-c:if n!=42{return}}
	println("ok")
}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"time\"\n"+tc.body)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestPrivateTimersReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"alias", "other:=t;println(other.Stop())"},
		{"channel escape", "ch:=t.C; <-ch"},
		{"replace", "t=time.NewTimer(time.Hour);t.Stop()"},
		{"capture", "go func(){t.Stop()}()"},
		{"channel overwrite", "t.C=nil;t.Stop()"},
		{"uninitialized", "var t time.Timer;t.Stop()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			start := "t:=time.NewTimer(time.Millisecond);"
			if tc.name == "uninitialized" {
				start = ""
			}
			write(t, dir, "main.go", "package main\nimport \"time\"\nfunc main(){"+start+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

// Include a mix of registered deadlines and receivers disabled by
// Stop. Shutdown must reach both sets without waiting for an expiry.
func TestPrivateTimersShutdown(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
//go:noinline
func cell(n int)*int{return new(n)}
func worker(ready chan<- int,i int){
	p:=cell(i+1)
	t:=time.NewTimer(time.Hour)
	defer t.Stop()
	if i%2==0{t.Stop()}
	ready<-1
	<-t.C
	println(*p)
}
func main(){
	ready:=make(chan int,65)
	for i:=range 65{go worker(ready,i)}
	for range 65{<-ready}
	time.Sleep(time.Millisecond)
	println("ok")
}`)
	checkSuspendedOwners(t, dir, 8)
}

// A library replacement cannot supply a callable body in place
// of a compiler operation, even when its signature still matches.
func TestPrivateTimerDeclarations(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
func main(){t:=time.NewTimer(time.Hour);t.Reset(time.Hour);println(t.Stop())}`)
	for _, tc := range []struct{ decl, body string }{
		{"func NewTimer(d Duration) *Timer", "return nil"},
		{"func (t *Timer) Stop() bool", "return false"},
		{"func (t *Timer) Reset(d Duration) bool", "return false"},
	} {
		overlay := packageSourceOverlay(t, "time", "ownership_linux_amd64.go",
			[2]string{"//go:noescape\n" + tc.decl, tc.decl + " { " + tc.body + " }"})
		if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "ownership: invalid time.") {
			t.Fatalf("expected invalid timer declaration for %s: %v %s", tc.decl, err, out)
		}
	}
}

func TestPrivateTimerModel(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import "time"

// Three states suffice for synchronous timers with private receivers.
// State 0 has no pending delivery, 1 is far in the future and 2 is due.
func main() {
	t := time.NewTimer(time.Hour)
	defer t.Stop()
	state := 1
	random := uint32(1)
	for range 100000 {
		random = random*1664525 + 1013904223
		active := state != 0
		switch random >> 29 {
		case 0, 1:
			if t.Stop() != active {
				return
			}
			state = 0
		case 2, 3:
			if t.Reset(time.Hour) != active {
				return
			}
			state = 1
		case 4, 5:
			if t.Reset(0) != active {
				return
			}
			state = 2
		case 6:
			if state == 2 {
				<-t.C
				state = 0
			}
		default:
			select {
			case <-t.C:
				if state != 2 {
					return
				}
				state = 0
			default:
				if state == 2 {
					return
				}
			}
		}
	}
	println("ok")
}
`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		// No ledger event may precede or follow the completion marker.
		out, err := io.ReadAll(io.LimitReader(r, 4))
		if err == nil && string(out) != "ok\n" {
			return fmt.Errorf("expected completion without allocation events, got %q", out)
		}
		return err
	})
}
