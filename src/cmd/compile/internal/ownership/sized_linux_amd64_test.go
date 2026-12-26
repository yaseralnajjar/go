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
    b:=make([]byte,131073)
    copy(b,s)
    if b[131072]!=0{return 0}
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
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 -1 -2 3 4 -3 -4 write", 131073, 131086, 131073, 131086)
	}
}

func TestVariableSliceRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func run(n,m int,fail bool)int{
 if n<1||n>m||m>80000{return 0}
 a:=make([]uint16,n,m)
 a[0]=42
 if fail{panic("stop")}
 if len(a)!=n||cap(a)!=m{return 0}
 return int(a[0])
}
func handle(){
 defer func(){if recover()!=nil{println("pass")}}()
 if run(1,65569,false)==42{run(65570,65570,true)}
}
func main(){handle()}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 -1 2 -2 write", 131138, 131140)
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
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "A 1 2 -1 -2 3 4 -3 -4 write -A", 8193, 8193, 8193, 8193)
	}
}

// Count live pages at the call and require an empty pool at exit. A
// partial last page counts in full. The first size beyond the maximum
// must have its own mapping, even when every pool slot is available.
func TestSizedSpanBoundary(t *testing.T) {
	for _, tc := range []struct {
		size, pages int
	}{
		{65536, 8},
		{65537, 9},
		{131071, 16},
		{131072, 16},
		{131073, 0},
	} {
		t.Run(fmt.Sprint(tc.size), func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(`package main
//go:noinline
func use(b []byte) {
	if len(b)>0 && b[len(b)-1]==0 {
		println("pass")
		b[0]=1
	}
}
//go:noinline
func run(n int) {
	if n<1 || n>131073 {return}
	b:=make([]byte,n)
	use(b)
}
func main(){run(%d)}`, tc.size))
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				app := filepath.Join(dir, "app")
				checkWorkerPools(t, app, 0, tc.pages)
				if tc.pages == 0 {
					checkOwnershipMappingTrace(t, app, "1 write -1", tc.size)
				} else {
					checkOwnershipMappingTrace(t, app, "write")
				}
			}
		})
	}
}

// A failed call must retire its entire argument list. Four maximum
// spans fill the pool. Only the fifth argument should need a mapping,
// both on the failed call and on the successful call that follows.
func TestTemporarySpanUnwind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
const n = 131072
//go:noinline
func use(a,b,c,d,e []byte, fail bool) {
	if fail {panic(1)}
	println("pass")
	if len(a)+len(b)+len(c)+len(d)+len(e)!=5*n {println("bad")}
}
func run(fail bool) {
	defer func(){recover()}()
	use(make([]byte,n),make([]byte,n),make([]byte,n),make([]byte,n),make([]byte,n),fail)
}
func main(){run(true);run(false)}`)
	checkProfiles(t, dir, "pass\n")
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		app := filepath.Join(dir, "app")
		checkWorkerPools(t, app, 0, 64)
		checkOwnershipMappingTrace(t, app, "1 -1 2 write -2", 131072, 131072)
	}
}

func TestReaderBufferRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bytes"
//go:noinline
func work(fail bool)int{
 b:=make([]byte,131073)
 b[0]=77
 b[131072]=25
 r:=bytes.NewReader(b)
 c,e:=r.ReadByte()
 if e!=nil || c!=77{return 0}
 if fail{panic("abort")}
 buf:=make([]byte,1)
 n,err:=r.ReadAt(buf,131072)
 if n!=1||err!=nil||r.Len()!=131072{return 0}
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
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 -1 2 -2 write", 131073, 131073)
	}
}
