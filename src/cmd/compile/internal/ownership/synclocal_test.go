// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestLocalSyncReceivers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", syncCounter+`
func(c *counter) twice(n int)int { c.add(n);c.add(n);return c.count() }
func work(n int,done chan int) {
 var a counter
 b:=&counter{n:n}
 a.add(1)
 x:=b.twice(n)
 done<-a.count()+x
}
func main(){
 done:=make(chan int)
 for i:=range 16{
  n:=i+1
  if n<0{return}
  go work(n,done)
 }
 total:=0
 for range 16{n:=<-done;total+=n}
 println(total)
}`)
	checkProfiles(t, dir, "424\n")
}

func TestLocalSyncReceiverReject(t *testing.T) {
	for _, tc := range []struct{ name, method, body string }{
		{"escape", "func(c *counter) expose()*counter{return c}", "a.add(1);p:=a.expose();println(p.n)"},
		{"copy", "", "a.add(1);b:=*a;println(b.n)"},
		{"copy lock", "", "a.add(1);m:=a.mu;_ = m"},
		{"publish", "", "a.add(1);go a.add(2)"},
		{"closure", "", "a.add(1);f:=func(){println(a.n)};f()"},
		{"replace", "", "a.add(1);a=&counter{};a.add(2)"},
		{"method value", "", "a.add(1);f:=a.add;f(1)"},
		{"unbalanced", "func(c *counter) bad(){c.mu.Lock();c.n++}", "a.bad()"},
		{"wrong field", "func(c *counter) bad(){c.mu.Lock();c.other.Unlock()}", "a.bad()"},
		{"recursive lock", "func(c *counter) bad(){c.mu.Lock();c.add(2);c.mu.Unlock()}", "a.bad()"},
		{"change receiver", "func(c *counter) bad(){c=new(counter);c.add(1)}", "a.bad()"},
		{"overwrite lock", "func(c *counter) bad(){c.mu=sync.Mutex{}}", "a.bad()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			source := strings.Replace(syncCounter, "mu sync.Mutex", "mu,other sync.Mutex", 1) + tc.method + "\nfunc work(){a:=new(counter);" + tc.body + "}\nfunc main(){work()}"
			write(t, dir, "main.go", source)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected checked rejection: %v %s", err, out)
			}
		})
	}
}

func TestWorkerLaunchInputsReject(t *testing.T) {
	for _, body := range []string{"i=0", "p:=&i;*p=0", "if i==1{continue}", "if i==1{break}"} {
		t.Run(body, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func work(n int,done chan int){done<-n}
func main(){done:=make(chan int,4);for i:=range 4{`+body+`;go work(i,done)}}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected checked rejection: %v %s", err, out)
			}
		})
	}
}
