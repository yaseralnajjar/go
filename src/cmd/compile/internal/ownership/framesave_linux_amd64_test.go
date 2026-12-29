// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"testing"
)

// Each saved array must survive its last reader. Use allocations larger
// than a pooled span so both the address and release size are observable.
func TestFrameSliceSaveTrace(t *testing.T) {
	for _, tc := range []struct {
		name, body, events string
		sizes              []int
	}{
		{"fixed", "s:=leaf.New();s[0]=1;defer show(s)", "1 write -1", []int{131072}},
		{"conditional", "s:=leaf.New();s[0]=1;if yes{defer show(s)};s=append(s,0);s[0]=2", "1 2 write -1 -2", []int{131072, 172032}},
		{"nested", "s:=leaf.New();s[0]=1;if yes{defer show(s);s=append(s,0);s[0]=2;return}", "1 2 write -1 -2", []int{131072, 172032}},
		{"failure", "defer func(){recover()}();s:=leaf.New();s[0]=1;defer show(s);s=append(s,0);s[0]=2;panic(1)", "1 2 write -1 -2", []int{131072, 172032}},
		{"sized", "a:=leaf.Large();b:=make([]byte,len(a));if len(b)>0{b[0]=1};defer show(b);b=append(b,0);if len(b)>0{b[0]=2}", "1 2 -1 3 write -2 -3", []int{131073, 131073, 172032}},
		{"clone", "a:=leaf.New();a[0]=1;b:=append([]byte(nil),a...);defer show(b);b=append(b,0);if len(b)>0{b[0]=2}", "1 2 -1 3 write -2 -3", []int{131072, 131072, 172032}},
		{"branch view", "s:=leaf.New();s[0]=1;if yes{v:=s;s=append(s,0);s[0]=2;show(v)}", "1 2 write -1 -2", []int{131072, 172032}},
		{"skipped view", "s:=leaf.New();s[0]=1;if !yes{v:=s;s=append(s,0);s[0]=2;show(v)};show(s)", "1 write -1", []int{131072}},
		{"returned view", "s:=leaf.New();s[0]=1;v:=leaf.Head(s);s=append(s,0);s[0]=2;show(v)", "1 2 write -1 -2", []int{131072, 172032}},
		{"converted view", "type data []byte;s:=leaf.New();s[0]=1;v:=data(s);s=append(s,0);s[0]=2;show(v)", "1 2 write -1 -2", []int{131072, 172032}},
		{"converted recovery", "type data []byte;defer func(){recover()}();s:=leaf.New();s[0]=1;v:=data(s);w:=[]byte(v);s=append(s,0);s[0]=2;show(w);panic(1)", "1 2 write -1 -2", []int{131072, 172032}},
		{"recovered view", "defer func(){recover()}();s:=leaf.New();s[0]=1;if yes{v:=s[:1];s=append(s,0);s[0]=2;show(v);panic(1)}", "1 2 write -1 -2", []int{131072, 172032}},
		{"two frames", "s:=leaf.New();s[0]=1;if yes{v:=s;a:=leaf.New();a[0]=2;s=append(s,0);s[0]=a[0];show(v)}", "1 2 3 -2 write -1 -3", []int{131072, 131072, 172032}},
		{"exit before refresh", "s:=leaf.New();s[0]=1;for i:=range 3{if i==1{return};v:=s;s=append(s,s...);show(v)}", "1 2 write -1 -2", []int{131072, 327680}},
		{"panic before refresh", "defer func(){recover()}();s:=leaf.New();s[0]=1;for i:=range 3{if i==1{panic(1)};v:=s;s=append(s,s...);show(v)}", "1 2 write -1 -2", []int{131072, 327680}},
		{"refresh", "s:=leaf.New();s[0]=1;for range 2{v:=s;s=append(s,s...);show(v)}", "1 2 write -1 3 write -2 -3", []int{131072, 327680, 647168}},
		{"keep shared", "s:=leaf.New();s[0]=1;for range 3{v:=s;s=append(s,0);show(v)}", "1 2 write -1 write write -2", []int{131072, 172032}},
		{"skip rebind", "s:=leaf.New();s[0]=1;for i:=range 3{if i==1{continue};v:=s;s=append(s,s...);show(v)}", "1 2 write -1 3 write -2 -3", []int{131072, 327680, 647168}},
		{"recover after refresh", "defer func(){recover()}();s:=leaf.New();s[0]=1;for i:=range 3{v:=s;s=append(s,s...);show(v);if i==1{panic(1)}}", "1 2 write -1 3 write -2 -3", []int{131072, 327680, 647168}},
		{"sibling views", "s:=leaf.New();s[0]=1;for range 2{a:=s;b:=s[:1];s=append(s,s...);show(a);show(b)}", "1 2 write write -1 3 write write -2 -3", []int{131072, 327680, 647168}},
		{"last reader", "s:=leaf.New();s[0]=1;for range 1{a:=s;s=append(s,s...);show(a);b:=s;s=append(s,s...);show(b)}", "1 2 write -1 3 write -2 -3", []int{131072, 327680, 647168}},
		{"alternating readers", "s:=leaf.New();s[0]=1;for i:=range 3{if i==1{a:=s;s=append(s,0);show(a)}else{b:=s;s=append(s,0);show(b)}}", "1 2 write -1 write write -2", []int{131072, 172032}},
		{"panic between readers", "defer func(){recover()}();s:=leaf.New();s[0]=1;for i:=range 2{a:=s;s=append(s,s...);show(a);if i==0{panic(1)};b:=s;s=append(s,s...);show(b)}", "1 2 write -1 -2", []int{131072, 327680}},
		{"successive", "s:=leaf.New();s[0]=1;defer show(s);s=append(s,s...);defer show(s);s=append(s,s...);s[0]=2", "1 2 3 write write -2 -1 -3", []int{131072, 327680, 647168}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/main.go", `package leaf
//go:noinline
func New()[]byte{return make([]byte,131072)}
//go:noinline
func Large()[]byte{return make([]byte,131073)}
func Head(b []byte)[]byte{return b[:1:1]}`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func show(s []byte){if len(s)>0&&s[0]==1{println("pass")}}
func run(yes bool){`+tc.body+`}
func main(){run(true)}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.events, tc.sizes...)
			}
		})
	}
}
