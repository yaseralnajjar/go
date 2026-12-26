// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestContextData(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "context"
type key struct{}
type other struct{}
type role int
type label string
func trace(v int)int{println(v);return v}
func main(){
 root:=context.Background()
 a:=context.WithValue(root,key{},trace(17))
 b:=context.WithValue(a,"id",5)
 c:=context.WithValue(b,key{},role(28))
 d:=context.WithValue(c,key{},nil)
 e:=context.WithValue(d,label("id"),trace(6))
 x,ok:=c.Value(key{}).(int)
 y,present:=c.Value("id").(int)
 z,empty:=d.Value(key{}).(role)
 println(a.Value(key{}).(int),c.Value(key{}).(role),x,ok,y,present)
 println(z,empty,e.Value(key{})==nil,e.Value(other{})==nil)
 println(e.Value(label("id")).(int),e.Value("id").(int),c.Value(key{})!=nil)
}`)
	checkProfiles(t, dir, "17\n6\n17 28 0 false 5 true\n0 false true true\n6 5 true\n")
}

func TestContextRequest(t *testing.T) {
	dir := setup(t)
	write(t, dir, "handler/handler.go", `package handler
import("context";"time")
type Key struct{}
type Request struct{Parent,Other context.Context; Offset int}
func read(ctx context.Context) int {
 id,ok:=ctx.Value(Key{}).(int)
 if !ok{return -1}
 return id
}
func(r *Request) Wait()int{
 ctx,cancel:=context.WithTimeout(r.Parent,time.Hour)
 defer cancel()
 <-ctx.Done()
 if ctx.Err()!=context.Canceled{return -1}
 id:=read(ctx)
 old:=read(r.Other)
 return id-old+r.Offset
}`)
	write(t, dir, "main.go", `package main
import("context";"example.org/check/handler")
func main(){
 p,stop:=context.WithCancel(context.Background())
 n:=12
 a:=context.WithValue(p,handler.Key{},n)
 n+=40
 b:=context.WithValue(a,handler.Key{},n)
 n=2
 done:=make(chan int)
 go func(){
  r:=&handler.Request{Parent:b,Other:a,Offset:n}
  done<-r.Wait()
 }()
 stop()
 println(<-done)
}`)
	checkProfiles(t, dir, "42\n")
}

func TestContextDataReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"nil key", "q:=context.WithValue(p,nil,1);println(q.Err()==nil)"},
		{"slice key", "q:=context.WithValue(p,[]int{1},1);println(q.Err()==nil)"},
		{"alias", "n:=1;q:=context.WithValue(p,key{},&n);go func(){println(*q.Value(key{}).(*int))}();n++"},
		{"assertion", "q:=context.WithValue(p,key{},1);println(q.Value(key{}).(bool))"},
		{"absent", "println(p.Value(key{}).(int))"},
		{"rebind", "q:=context.WithValue(p,key{},1);q=p;println(q.Value(key{})==nil)"},
		{"field store", "r:=&request{ctx:p};r.ctx=context.Background();println(r.ctx.Err()==nil)"},
		{"field alias", "r:=&request{ctx:p};v:=&r.ctx;*v=context.Background();println(r.ctx.Err()==nil)"},
		{"observable key", "q:=context.WithValue(p,effect(),1);println(q.Value(key{})==nil)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "context"
type key struct{}
type request struct{ctx context.Context}
func effect()key{println(1);return key{}}
func main(){
 p,stop:=context.WithCancel(context.Background())
 defer stop()
 `+tc.body+`
}`)
			rejectProfilesWith(t, dir, "ownership:")
		})
	}
}

// Both arms return through the same frame. Consume the buffered value
// before cancellation, so the test never depends on select order.
func TestContextSelectReturns(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "context"
type key struct{}
type request struct{ctx context.Context; delta int}
func (r *request) wait(ch <-chan int) int {
 select{
 case v:=<-ch:
  return r.delta+v
 case <-r.ctx.Done():
  return r.ctx.Value(key{}).(int)
 }
}
func main(){
 p,stop:=context.WithCancel(context.Background())
 a:=context.WithValue(p,key{},42)
 ch:=make(chan int,1)
 ch<-40
 ready:=make(chan int)
 done:=make(chan int)
 go func(){
  r:=&request{ctx:a,delta:2}
  ready<-r.wait(ch)
  done<-r.wait(ch)
 }()
 x:=<-ready
 stop()
 println(x,<-done)
}`)
	checkProfiles(t, dir, "42 42\n")
}

// An implementation cannot silently replace the checked declaration
// and contribute unexamined side effects.
func TestContextValueDeclaration(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "context"
func main(){
 ctx:=context.WithValue(context.Background(),"id",42)
 println(ctx.Value("id").(int))
}`)
	const decl = "func WithValue(parent Context, key, val any) Context"
	overlay := packageSourceOverlay(t, "context", "ownership.go", [2]string{decl, decl + " {println(key);return parent}"})
	if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "ownership: invalid context operation declaration") {
		t.Fatalf("expected invalid context declaration: %v %s", err, out)
	}
}
