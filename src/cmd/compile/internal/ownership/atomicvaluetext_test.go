// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestPublishedText(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"zero", `
s,ok:=v.Load().(string)
v.Store("")
after,loaded:=v.Load().(string)
println(len(s),ok,len(after),loaded)`, "0 false 0 true\n"},
		{"order", `
v.Store("a")
println(v.Swap("b").(string),v.Swap("c").(string),v.Load().(string))`, "a b c\n"},
		{"constant", `
type Method string
v.Store(Method("GET"))
println(v.CompareAndSwap(Method("G"+"ET"),Method("POST")),v.Load().(Method))`, "true POST\n"},
		{"bytes", `
v.Store("\x00\xff")
println(v.CompareAndSwap("","X"),v.CompareAndSwap("\x00\xff","Y"),v.Load().(string))`, "false true Y\n"},
		{"record", `
v.Store(Status{200,"OK"})
r:=v.Load().(Status)
saved:=v.Load()
v.Store(Status{404,"Missing"})
println(r.Code,r.Text,saved.(Status).Text,v.Load().(Status).Text)`, "200 OK OK Missing\n"},
		{"update", `
v.Store(Status{})
for range 10{v.Store(Status{v.Load().(Status).Code+1,"waiting"})}
println(v.CompareAndSwap(Status{10,"waiting"},Status{200,"OK"}),v.Load().(Status).Code)`, "true 200\n"},
		{"workers", `
v.Store("ready")
c:=make(chan bool)
for range 8{go func(){c<-v.CompareAndSwap("ready","taken")}()}
n:=0
for range 8{if <-c{n++}}
println(n,v.Load().(string))`, "1 taken\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync/atomic"
type Status struct{Code int;Text string}
func main(){
 var v atomic.Value
`+tc.body+"}")
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestPublishedMessage(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("errors";"sync/atomic")
func main(){
 var v atomic.Value
 e:=errors.New("pending")
 v.Store(e)
 before:=v.Load().(error)
 c:=make(chan bool)
 go func(){v.Store(errors.New("closed"));c<-true}()
 <-c
 old:=v.Swap(errors.New("done"))
 println(before.Error(),old.(error).Error(),v.Load().(error).Error())
}`)
	checkProfiles(t, dir, "pending closed done\n")
}

func TestPublishedTextReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"dynamic", `s:="x";s+="y";v.Store(s)`},
		{"dynamic field", `v.Store(Status{string([]byte{1,2})})`},
		{"retained address", `v.Store(Status{"ok"});s:=v.Load().(Status);p:=&s.Text;println(*p)`},
		{"overwrite", `v.Store(Status{"ok"});s:=v.Load().(Status);s.Text="changed";println(s.Text)`},
		{"escape", `v.Store(Status{"ok"});s:=v.Load().(Status);go func(){println(s.Text)}()`},
		{"mixed", `v.Store(errors.New("cancel"));v.Store("cancel")`},
		{"wrong assertion", `v.Store(errors.New("cancel"));println(v.Load().(string))`},
		{"missing method", `v.Store("cancel");println(v.Load().(error).Error())`},
		{"error equality", `e:=errors.New("same");v.Store(e);println(v.Load().(error)==e)`},
		{"error CAS", `e:=errors.New("same");v.Store(e);println(v.CompareAndSwap(e,errors.New("new")))`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			imports := `"sync/atomic"`
			if strings.Contains(tc.body, "errors.") {
				imports += `;"errors"`
			}
			write(t, dir, "main.go", `package main
import(`+imports+`)
type Status struct{Text string}
func main(){
 var v atomic.Value

`+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

// The final close publishes the reason and service state to all waiting
// readers, including workers launched before the deadline was registered.
func TestPublishedCancellation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("errors";"sync/atomic";"time")
type Status struct {Code int;Text string}
type Policy struct{Revision int}
func main(){
var phase,cause,published,done atomic.Value
ch:=make(chan struct{})
done.Store((<-chan struct{})(ch))
phase.Store(Status{200,"serving"})
published.Store(&Policy{1})
original:=published.Load().(*Policy)
out:=make(chan int,8)
for range 32{
 go func(){
  select{
  case <-done.Load().(<-chan struct{}):
    status:=phase.Load().(Status)
    current:=published.Load().(*Policy)
    if reason:=cause.Load();reason!=nil{
      if status.Code==503 && status.Text=="draining" && current.Revision==2 && reason.(error).Error()=="deadline"{
       out<-1
       return
      }
    }
    out<-0
  case <-time.After(5*time.Second):out<-0
  }
 }()
}
timer:=time.AfterFunc(time.Millisecond,func(){
 published.Store(&Policy{2})
 phase.Store(Status{503,"draining"})
 cause.Store(errors.New("deadline"))
 close(ch)
})
n:=0
for range 32{n+=<-out}
println(n,original.Revision,timer.Stop())
}`)
	checkProfiles(t, dir, "32 1 false\n")
}
