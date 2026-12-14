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
