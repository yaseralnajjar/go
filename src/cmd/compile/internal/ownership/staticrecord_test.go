// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const staticRecordLeaf = `package leaf
type Config struct { N int; Pair [2]int }
var Default = &Config{N: 20, Pair: [2]int{1, 21}}
var Empty = &Config{}
func (c *Config) Sum() int {return c.N+c.Pair[0]+c.Pair[1]}
func (c *Config) Set(n int){c.N=n}
func Set(c *Config){c.Set(7)}
`

func TestStaticRecord(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", staticRecordLeaf)
	write(t, dir, "bridge/bridge.go", `package bridge
import "example.org/check/leaf"
type counter interface{Sum() int}
func Total(v counter)int{return v.Sum()}
func Empty()int{return leaf.Empty.Sum()}`)
	write(t, dir, "main.go", `package main
import("example.org/check/bridge";"example.org/check/leaf")
func worker(out chan int){out<-bridge.Total(leaf.Default)+bridge.Empty()}
func main(){
 c:=make(chan int)
 go worker(c)
 go worker(c)
 n:=leaf.Default.N+leaf.Default.Pair[1]+leaf.Default.Pair[0]
 a,b:=<-c,<-c
 println(n,a,b)
}`)
	checkProfiles(t, dir, "42 42 42\n")
}

func TestStaticRecordReject(t *testing.T) {
	const prelude = `package main
import "example.org/check/leaf"
type setter interface{Set(int)}
func change(v setter){v.Set(2)}
func indirect(v *leaf.Config){leaf.Set(v)}
func take(v *leaf.Config)*leaf.Config{return v}
`
	for _, tc := range []struct{ name, body string }{
		{"field", "leaf.Default.N++"},
		{"element", "leaf.Default.Pair[1]=0"},
		{"dereference", "*leaf.Default=leaf.Config{}"},
		{"replace", "leaf.Default=leaf.Empty"},
		{"swap", "leaf.Empty,leaf.Default=leaf.Default,leaf.Empty"},
		{"address", "p:=&leaf.Default;*p=leaf.Empty"},
		{"alias", "p:=leaf.Default;p.N=2"},
		{"subfield", "p:=&leaf.Default.N;*p=2"},
		{"view", "p:=leaf.Default.Pair[:];p[0]=3"},
		{"method", "leaf.Default.Set(2)"},
		{"import", "leaf.Set(leaf.Default)"},
		{"indirect", "indirect(leaf.Default)"},
		{"interface", "change(leaf.Default)"},
		{"saved interface", "var s setter=leaf.Default;s.Set(2)"},
		{"forwarded interface", "var s setter=leaf.Default;change(s)"},
		{"copied alias", "p:=leaf.Default;q:=p;q.N++"},
		{"returned", "take(leaf.Default).N=1"},
		{"closure", "f:=func(){leaf.Default.N=1};f()"},
		{"worker", "go change(leaf.Default)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", staticRecordLeaf)
			write(t, dir, "main.go", prelude+"func main(){"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestStaticRecordAddress(t *testing.T) {
	d := setup(t)
	write(t, d, "main.go", `package main
type scale struct {bits uint;bias int}
var small=scale{23,-127}
var large=scale{52,-1023}
var other=scale{23,-127}
var shifts=[]uint{2,4,7}
func score(f *scale, i int)int{
 n:=int(f.bits)
 if &small==f {n++}
 if i>=0 && i<len(shifts){n+=int(shifts[i])}
 return n
}
func main(){println(score(&large,2),score(&small,0),score(&other,0),large.bias)}`)
	checkProfiles(t, d, "59 26 25 -1023\n")
}

func TestStaticRecordAddressReject(t *testing.T) {
	for _, tc := range []struct{ name, stmt string }{
		{"direct", "small.bits=0"},
		{"whole", "small=scale{}"},
		{"alias", "p:=&small;p.bits=1"},
		{"call", "change(&small)"},
		{"forward", "forward(&small)"},
		{"field", "set(&small.bits)"},
		{"late", "defer change(&small)"},
		{"worker", "go change(&small)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "main.go", `package main
type scale struct{bits int}
var small=scale{23}
func set(p *int){*p=0}
func change(p *scale){p.bits++}
func forward(p *scale){change(p)}
func read(p *scale)int{return p.bits}
func main(){println(read(&small));`+tc.stmt+`}`)
			rejectProfilesWith(t, d, "ownership:")
		})
	}
}

const initializedHandle = `package leaf
type Handle struct { key int }
var A = &Handle{key: 7}
var B = &Handle{key: 13}
func (h *Handle) Key() int {
 if h.key == 0 { panic("uninitialized") }
 return h.key
}
`

func TestStaticHandle(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", initializedHandle)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func key(h *leaf.Handle) int { return h.Key() }
func forward(h *leaf.Handle) int { return key(h) }
type handle interface{ Key() int }
func main(){
 var h handle=leaf.A
 p:=leaf.B
 q:=p
 println(h.Key(),forward(leaf.A),forward(q))
}`)
	checkProfiles(t, dir, "7 7 13\n")
}

func TestStaticHandleReject(t *testing.T) {
	for _, tc := range []struct{ name, leaf, decl, use string }{
		{"uninitialized", "", "", "var h leaf.Handle; println(h.Key())"},
		{"foreign", "", "var C = &leaf.Handle{}", "println(C.Key())"},
		{"foreign through helper", "", "var C = &leaf.Handle{}", "println(key(leaf.A),key(C))"},
		{"reassigned", "", "", "p:=leaf.A;var h leaf.Handle;p=&h;println(key(p))"},
		{"mutating", `func (h *Handle) Change(){if h.key==0{panic("zero")};h.key++}`, "", "leaf.A.Change()"},
		{"dynamic text", `func (h *Handle) Text() string {if h.key==0{panic("zero")};p:=make([]byte,1);return string(p)}`, "", "println(leaf.A.Text())"},
		{"missing field", "var C = &Handle{}", "", "println(leaf.C.Key())"},
		{"zero", "var C = &Handle{key:0}", "", "println(leaf.C.Key())"},
		{"one bad caller", "", "", "var h leaf.Handle;println(key(leaf.A),key(&h))"},
		{"interface", "", "type I interface{ Key() int };func get(i I) int {return i.Key()}", "var h leaf.Handle;println(get(&h))"},
		{"rebind", "", "", "leaf.A=leaf.B;println(leaf.A.Key())"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", initializedHandle+tc.leaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func key(h *leaf.Handle) int{return h.Key()}
`+tc.decl+"\nfunc main(){"+tc.use+"}")
			rejectProfiles(t, dir)
		})
	}
}
