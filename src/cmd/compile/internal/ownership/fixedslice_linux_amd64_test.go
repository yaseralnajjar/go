// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"testing"
)

func TestFixedSliceReleasePaths(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/factory.go", fixedLeaf)
	for _, tc := range []struct {
		name, main, events string
		sizes              []int
	}{
		{"normal", fixedMain, "1 -1 2 3 -3 -2 write", []int{16402, 16402, 8193}},
		{"worker", `package main
import "example.org/check/leaf"
func work() int { s:=leaf.New(); return len(s) }
func worker(c chan int){ n:=work(); c<-n; c<-8 }
func main(){ c:=make(chan int);go worker(c);n:= <-c;if n==7 {println("pass")} }`, "A B 1 -1 write -B -A", []int{16402}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", tc.main)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v\n%s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.events, tc.sizes...)
			}
		})
	}
}

func TestFixedSlicePools(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func cell() []byte { return make([]byte,0,64) }
func page() []byte { return make([]byte,1,65) }
func full() []uint64 { return make([]uint64,512) }
func mapped() []byte { return make([]byte,0,4097) }
func main(){
	a:=cell();b:=page();c:=full();d:=mapped()
	if len(a)==0 && cap(a)==64 && len(b)==1 && cap(b)==65 && len(c)==512 && cap(d)==4097 {println("pass")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		checkWorkerPools(t, filepath.Join(dir, "app"), 1, 2)
	}
}

func TestMixedAllocationReleasePaths(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/factory.go", mixedLeaf)
	const prefix = `package main
import "example.org/check/leaf"
func host(k int)int{p:=leaf.NewPage();s:=leaf.New();q:=leaf.NewPage()
	p[0]=1;q[4096]=2;if k==0{return int(p[0])};return len(s)+int(q[4096])}
`
	for _, tc := range []struct {
		name, body, events string
		sizes              []int
	}{
		{"returns", `func main(){if host(0)==1 && host(1)==9{println("pass")}}`, "1 2 3 -3 -2 -1 4 5 6 -6 -5 -4 write", []int{4097, 16402, 4097, 4097, 16402, 4097}},
		{"worker", `func worker(c chan int){n:=host(1);c<-n;c<-8}
func main(){c:=make(chan int);go worker(c);n:= <-c;if n==9{println("pass")}}`, "A B 1 2 3 -3 -2 -1 write -B -A", []int{4097, 16402, 4097}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", prefix+tc.body)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if msg, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v\n%s", flags, err, msg)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.events, tc.sizes...)
			}
		})
	}
}
