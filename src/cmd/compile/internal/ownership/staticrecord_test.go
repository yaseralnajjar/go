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
