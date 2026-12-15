// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// The last element of the large allocation must remain addressable.
// A partial make still owns every byte up to capacity on every exit.
func TestLargeSliceRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func work(s string, fail bool)int{
    b:=make([]byte,65537)
    copy(b,s)
    if b[65536]!=0{return 0}
    q:=make([]uint16,2,65543)
    q[1]=uint16(b[1])
    if fail{panic("stop")}
    if len(q)!=2||cap(q)!=65543{return 0}
    return int(q[1])
}
func run(){
    defer func(){if recover()!=nil{println("pass")}}()
    if work("ab",false)==98{work("cd",true)}
}
func main(){run()}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 -2 -1 3 4 -4 -3 write", 65537, 131086, 65537, 131086)
	}
}

func TestVariableSliceRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func run(n,m int,fail bool)int{
 if n<1||n>m||m>40000{return 0}
 a:=make([]uint16,n,m)
 a[0]=42
 if fail{panic("stop")}
 if len(a)!=n||cap(a)!=m{return 0}
 return int(a[0])
}
func handle(){
 defer func(){if recover()!=nil{println("pass")}}()
 if run(1,32801,false)==42{run(32802,32802,true)}
}
func main(){handle()}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 -1 2 -2 write", 65602, 65604)
	}
}

// With 64 pages the first 32 two-page allocations fit in the pool.
// Hold them all live and require exactly two private mappings. On a
// second invocation every pool slot must be available again.
func TestSizedSpanPressure(t *testing.T) {
	var src strings.Builder
	src.WriteString(`package main
//go:noinline
func fill(n int)bool{
    if n<1||n>65536{return false}
`)
	for i := range 34 {
		fmt.Fprintf(&src, "b%d:=make([]byte,n);b%d[0]=%d\n", i, i, i+1)
	}
	for i := range 34 {
		fmt.Fprintf(&src, "if b%d[0]!=%d{return false}\n", i, i+1)
	}
	src.WriteString(`return true}
func main(){if fill(8193)&&fill(8193){println("pass")}}`)
	dir := setup(t)
	write(t, dir, "main.go", src.String())
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "A 1 2 -2 -1 3 4 -4 -3 write -A", 8193, 8193, 8193, 8193)
	}
}

func TestReaderBufferRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bytes"
//go:noinline
func work(fail bool)int{
 b:=make([]byte,65537)
 b[0]=77
 b[65536]=25
 r:=bytes.NewReader(b)
 c,e:=r.ReadByte()
 if e!=nil || c!=77{return 0}
 if fail{panic("abort")}
 buf:=make([]byte,1)
 n,err:=r.ReadAt(buf,65536)
 if n!=1||err!=nil||r.Len()!=65536{return 0}
 b[0]=14
 return int(b[0])+int(buf[0])
}
func run(){
 defer func(){if recover()!=nil{println("pass")}}()
 if work(false)==39{work(true)}
}
func main(){run()}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 -1 2 -2 write", 65537, 65537)
	}
}
