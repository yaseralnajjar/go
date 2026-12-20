// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"testing"
)

func TestRecordSliceRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/factory.go", fixedLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type Item struct {
	Data []leaf.Word
	Next *Item
	Extra []byte
}
func run()int{
	x:=&Item{Data:leaf.New(),Next:&Item{Extra:leaf.Spare()}}
	x.Data[1]=42
	p:=x.Next
	y:=x
	p.Extra=append(p.Extra,1)
	if len(p.Extra)!=1{return 0}
	return int(leaf.Sum(y.Data))
}
func main(){if run()==42{println("pass")}}`)
	checkProfiles(t, dir, "pass\n")
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 -2 -1 write", 16402, 8193)
	}
}

func TestRecordFactoryStorage(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/factory.go", recordFactory+`
func Buf() []byte { return make([]byte, 2, 8211) }
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(i int) int{
	p:=leaf.New()
	s:=leaf.Buf()
	if p.Data[1]!=0 || s[0]!=0 {return -1}
	p.Data[1]=byte(i)
	s[0]=p.Data[1]+7
	if len(p.Data)!=3 || cap(s)!=8211{return -1}
	return int(s[0])+int(p.Data[1])
}
func main(){if run(17)==41{println("pass")}}
`)
	checkProfiles(t, dir, "pass\n")
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		app := filepath.Join(dir, "app")
		if len(flags) == 1 {
			checkOwnershipMappingTrace(t, app, "write")
		} else {
			checkOwnershipMappingTrace(t, app, "1 2 -2 -1 write", 8213, 8211)
		}
	}
}

func TestRecordFactoryBorrow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/item.go", recordFactory)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func read(s []byte)int{if len(s)>2{return int(s[2])};return -1}
func run()int{
	p:=leaf.New()
	p.Data[2]=42
	return read(p.Data)
}
func main(){if run()==42{println("pass")}}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 -1 write", 8213)
	}
}

// The first buffer belongs to a declaration before the second one.
// Replacing its parent retires it while both newer buffers remain live.
func TestRecordFactoryReplacement(t *testing.T) {
	for _, tc := range []struct {
		name, body, events string
		sizes              []int
	}{
		{"middle", `p:=&Item{Data:leaf.New()};p.Data[1]=17
	q:=leaf.New();q[2]=9
	p=&Item{Data:leaf.New(),Value:int(leaf.Sum(p.Data))}
	p.Data[1]=16
	return p.Value+int(leaf.Sum(p.Data))+int(leaf.Sum(q))`, "1 2 3 -1 -3 -2 write", []int{16402, 16402, 16402}},
		{"growing", `p:=&Item{Buf:leaf.Spare()};p.Buf=append(p.Buf,42)
	p=&Item{Value:int(p.Buf[0]),Data:leaf.New()}
	return p.Value+int(leaf.Sum(p.Data))`, "1 2 -1 -2 write", []int{8193, 16402}},
		{"promote", `p:=&Item{Data:leaf.New(),Next:&Item{Data:leaf.New()}}
	p.Next.Data[0]=42;p=p.Next;return int(leaf.Sum(p.Data))`, "1 2 -1 -2 write", []int{16402, 16402}},
		{"several", `p:=&Item{Data:leaf.New(),Next:&Item{Buf:leaf.Spare()}}
	p=&Item{Data:leaf.New()};p.Data[1]=42;return int(leaf.Sum(p.Data))`, "1 2 3 -2 -1 -3 write", []int{16402, 8193, 16402}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/factory.go", fixedLeaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type Item struct{Data []leaf.Word;Next *Item;Buf []byte;Value int}
func run()int{
	`+tc.body+`
}
func main(){if run()==42{println("pass")}}`)
			checkProfiles(t, dir, "pass\n")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.events, tc.sizes...)
			}
		})
	}
}

func TestRecordViewRelease(t *testing.T) {
	for _, tc := range []struct {
		name, body, events string
		sizes              []int
	}{
		{"return", "return p.View[0]", "1 -1 write", []int{16402}},
		{"retire", "n := p.View[0]; p = leaf.Pair[leaf.Word]{}; if n == 42 { println(\"pass\") }; return 0", "1 -1 write", []int{16402}},
		{"replace", "p = leaf.Pair[leaf.Word]{Data: leaf.New()}; p.Data[1] = 42; return p.Data[1]", "1 2 -1 -2 write", []int{16402, 16402}},
		{"panic", "if p.View[0] == 42 { panic(1) }; return 0", "1 -1 write", []int{16402}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", fixedLeaf+recordViews)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func work() leaf.Word {
	var p leaf.Pair[leaf.Word]
	p.Data = leaf.New()
	p.Data[1] = 40
	p.View = leaf.Tail(p.Data)
	if len(p.View) == 0 { return 0 }
	p.View[0] += 2
	`+tc.body+`
}
func main() {
	defer func(){ if recover() != nil { println("pass") } }()
	if work() == 42 { println("pass") }
}`)
			checkProfiles(t, dir, "pass\n")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v\n%s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.events, tc.sizes...)
			}
		})
	}
}
