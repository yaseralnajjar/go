// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/abi/ownershipabi"
	"strings"
	"testing"
)

func TestPackageInit(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
var a=b+1
var b=seed()
func seed()int{println("seed");return 1}
func init(){a++;println("leaf")}
func init(){a*=2}
func Get()int{return a}`)
	write(t, dir, "a/a.go", `package a
import "example.org/check/leaf"
var valid=leaf.Get()==6
func init(){if valid{println("a")}}`)
	write(t, dir, "b/b.go", `package b
import "example.org/check/leaf"
func init(){println("b")}
func Get()int{return leaf.Get()}`)
	write(t, dir, "main.go", `package main
import "example.org/check/b"
import _ "example.org/check/a"
type N int
func(n N) M()N{return n+1}
func f()N{return N(1).M()}
var x=N(1).M()
var y=f()
var n=b.Get()
func init(){n++;println("init")}
func main(){if n==7 && x==2 && y==2{println("pass")}}`)
	checkProfiles(t, dir, "seed\nleaf\na\nb\ninit\npass\n")
}

func TestPackageInitWorker(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
var n int
var f float32
func Float(){f++}
func init(){n=4}
func Get()int{return n}
func Set(){n++}`)
	const src = `package main
import "example.org/check/leaf"
var f float64
func main(){c:=make(chan int);go worker(c);c<-leaf.Get();y:=<-c;if y==4{println("pass")}}
`
	write(t, dir, "main.go", src+"func worker(c chan int){x:=<-c;c<-x}")
	checkProfiles(t, dir, "pass\n")
	for _, code := range []string{"c<-leaf.Get()", "leaf.Set();c<-4", "f++;c<-4", "leaf.Float();c<-4"} {
		write(t, dir, "main.go", src+"func worker(c chan int){<-c;"+code+"}")
		for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
			if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "worker reaches package state") {
				t.Fatalf("%s: %v\n%s", code, err, out)
			}
		}
	}
}

// The runtime dispatches these calls from the checked main stack. The
// largest initializer must fit, even if all the other targets are tiny.
func TestPackageInitStack(t *testing.T) {
	dir := setup(t)
	for _, width := range []int{1024, 4096, 65536, ownershipabi.MaxStackSize / 4} {
		src := strings.Replace(ownedStackFixture(5, width), "func main()", "func init()", 1)
		write(t, dir, "main.go", "package main\nfunc init(){}\n"+strings.TrimPrefix(src, "package main\n")+"\nfunc init(){print(\"\")}\nfunc main(){}")
		if width < ownershipabi.MaxStackSize/4 {
			checkProfiles(t, dir, "pass\n")
			continue
		}
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "exceeds the 1048576-byte main stack") || !strings.Contains(out, "calls main.init.") {
			t.Fatalf("expected stack diagnostic through initializer: %v\n%s", err, out)
		}
	}
}
