// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const counterPackage = `package state
import "sync"

type Counter struct {
	mu sync.RWMutex
	N int
}

func (c *Counter) Add(n int) {
	c.mu.Lock()
	c.N += n
	c.mu.Unlock()
}
func (c *Counter) Value() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.N
}
`

func TestImportedSyncMethods(t *testing.T) {
	for _, tc := range []struct{ name, methods, body, want string }{
		{"bindings", `
func (c *Counter) increment(){c.Add(1)}
func (c *Counter) Inc(){c.increment()}`, `
a,b:=new(state.Counter),new(state.Counter)
a.N=13
b.N=7
var wg sync.WaitGroup
for range 32 { wg.Go(a.Inc); wg.Go(func(){b.Add(2)}) }
wg.Wait()
println(a.Value(),b.Value())`, "45 71"},
		{"initial value", "", `
c:=&state.Counter{N:11}
var wg sync.WaitGroup
for range 31 {wg.Go(func(){c.Add(1)})}
wg.Wait()
println(c.Value())`, "42"},
		{"child launches", `
func(c *Counter) handle(done chan int,n int){c.Add(n);done<-n}
func(c *Counter) Dispatch(done chan int,n int){
	for i:=range n {go c.handle(done,i)}
}`, `
c:=new(state.Counter)
done:=make(chan int)
go c.Dispatch(done,128)
for range 128 {<-done}
println(c.Value())`, "8128"},
		{"notification", `
type Result struct { Counter Counter; Ready chan struct{} }
func(r *Result) Publish(){r.Counter.Add(42); close(r.Ready)}
func(r *Result) Wait(){<-r.Ready}`, `
r:=&state.Result{Ready:make(chan struct{})}
go r.Publish()
r.Wait()
r.Wait()
println(r.Counter.Value())`, "42"},
		{"disjoint paths", `
type Pair struct{Left,Right Counter}
func(p *Pair) Change(){
	f:=p.Left.Add
	f(3)
	p.Right.Add(4)
}`, `
var h struct{Rows [2]state.Pair}
var wg sync.WaitGroup
for range 10 {
	wg.Go(h.Rows[0].Change)
	wg.Go(func(){h.Rows[1].Right.Add(5)})
}
wg.Wait()
println(h.Rows[0].Left.Value(),h.Rows[0].Right.Value(),h.Rows[1].Right.Value())`, "30 40 50"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "state/state.go", counterPackage+tc.methods)
			imports := `import "example.org/check/state"`
			if strings.Contains(tc.body, "sync.") {
				imports += "\n" + `import "sync"`
			}
			write(t, dir, "main.go", "package main\n"+imports+"\nfunc main(){"+tc.body+"}")
			checkProfiles(t, dir, tc.want+"\n")
		})
	}
}

// The exported signature is identical in all three builds. An importer
// must see changes in the private helper, including an unguarded write.
func TestImportedSyncRebuild(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "example.org/check/state"
func main(){c:=new(state.Counter);c.Update();println(c.Value())}`)
	for _, tc := range []struct{ update, want string }{
		{"c.Add(41)", "41\n"},
		{"c.N++", ""},
		{"c.Add(42)", "42\n"},
	} {
		write(t, dir, "state/state.go", counterPackage+`
func(c *Counter) Update(){ c.update() }
func(c *Counter) update(){`+tc.update+`}`)
		if tc.want == "" {
			rejectProfilesWith(t, dir, "outside its critical section")
		} else {
			checkProfiles(t, dir, tc.want)
		}
	}
}

func TestImportedSyncReject(t *testing.T) {
	for _, tc := range []struct{ name, methods, body string }{
		{"late store", "", "a.Add(1); a.N=42; println(a.Value())"},
		{"published store", "", "var w sync.WaitGroup; w.Go(func(){a.Add(1)}); a.N=42; w.Wait()"},
		{"hidden launch", "", "var w sync.WaitGroup; if a.N==0 {w.Go(func(){a.Add(1)})}; a.N=42; w.Wait()"},
		{"wrong root", `
type Pair struct{L,R Counter}
func(p *Pair) Change(){p.L.mu.Lock();p.R.N++;p.L.mu.Unlock()}`,
			"var p state.Pair; p.Change(); println(p.R.Value(), a.Value())"},
		{"dynamic index", "", "var s [2]state.Counter;i:=a.Value();s[i].Add(1)"},
		{"pointer field", "", "var s struct{ P *state.Counter };s.P=a;s.P.Add(1)"},
		{"mutation through alias", "func(c *Counter) Set(){p:=&c.N; *p=42}", "a.Set();println(a.Value())"},
		{"unjoined receiver", "", "var w sync.WaitGroup;w.Go(func(){a.Add(1)});a=new(state.Counter);w.Wait()"},
		{"return", "func(c *Counter) Self()*Counter{return c}", "a.Self().Add(1)"},
		{"unresolved launch", "func(c *Counter) Spawn(n int){go c.Add(n)}", "a.Spawn(1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "state/state.go", counterPackage+tc.methods)
			imports := `import "example.org/check/state"`
			if strings.Contains(tc.body, "sync.") {
				imports += "\n" + `import "sync"`
			}
			write(t, dir, "main.go", "package main\n"+imports+"\nfunc main(){a:=new(state.Counter);"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}
