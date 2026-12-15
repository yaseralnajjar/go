// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/abi/ownershipabi"
	"path/filepath"
	"strings"
	"testing"
)

func TestDecreasingRecursion(t *testing.T) {
	for _, tc := range []struct{ name, code, check string }{
		{"stride", `func walk(seed int,n uint8)int{if n<3{return seed};return walk(seed+1,n-3)}`, `walk(1,255)==86&&walk(2,2)==2`},
		{"signed", `func walk(n int8)int{if n<=1{return int(n)};return 1+walk(n-2)}`, `walk(-128)==-128&&walk(127)==64`},
		{"shift", `func depth(n uint64)int{if n==0{return 0};return 1+depth(n>>1)}`, `depth(0)==0&&depth(^uint64(0))==64`},
		{"divide", `func digits(base int,n int)int{if n<10{return base};return digits(base+1,n/10)}`, `digits(1,1234567)==7&&digits(1,0)==1`},
		{"binary tree", `func leaves(n int)int{if n<=1{return 1};return leaves(n/2)+leaves(n>>1)}`, `leaves(4096)==4096`},
		{"different positions", `func first(sum,n uint)uint{if n<2{return sum};return second(n-2,sum+1)}
		func second(n,sum uint)uint{if n==0{return sum};return first(sum+1,n>>1)}`, `first(0,10)==4`},
		{"two edges", `func fib(n uint)uint{if n<2{return n};return fib(n-1)+fib(n-2)}`, `fib(20)==6765`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.code+"\nfunc main(){if "+tc.check+`{println("ok")}}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRejectNonDecreasing(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"underflow", `if n<2{return 0};return walk(a,n-3)`},
		{"zero stride", `if n<2{return 0};return walk(a,n-0)`},
		{"zero shift", `if n<2{return 0};return walk(a,n>>0)`},
		{"unit divisor", `if n<2{return 0};return walk(a,n/1)`},
		{"variable shift", `if n<2{return 0};return walk(a,n>>a)`},
		{"wrong parameter", `if n<2{return 0};return walk(n-1,a)`},
		{"write", `if n<2{return 0};n=a;return walk(a,n-2)`},
		{"base call", `if n<2{return walk(a,n-2)};return walk(a,n/2)`},
		{"second edge", `if n<2{return 0};return walk(a,n/2)+walk(a,n-3)`},
		{"zero guard", `if n<1{return 0};return walk(a,n-2)`},
		{"different source", `if n<2{return 0};return walk(a,a/2)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc walk(a,n uint)uint{"+tc.code+"}\nfunc main(){_=walk(1,42)}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "unbounded call chain") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("missing descent rejection: %v %s", err, out)
				}
			}
		})
	}
}

func TestRecursiveStrideRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func sum(total int,n uint)int{
 if n<2{return total}
 p:=leaf.New(int(n))
 v:=sum(total,n-2)
 return v+p[0]
}
func main(){if sum(1,9)==25{println("pass")}}`)
	const page = 2048 * 8
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 3 4 5 -5 -4 -3 -2 write -1", ownershipabi.MaxStackGrowth+ownershipabi.MaxStackSize, page, page, page, page)
	}
}

func TestRecursiveStrideWorker(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func walk(p *int,n int)int{
 if n<2{return *p}
 var frame [128]int
 frame[37]=n
 v:=walk(&frame[37],n-2)
 return v+*p+frame[37]
}
func worker(c chan int){x:=0;c<-walk(&x,800)}
func main(){c:=make(chan int);go worker(c);if <-c==320800{println("pass")}}`)
	checkProfiles(t, dir, "pass\n")
}
