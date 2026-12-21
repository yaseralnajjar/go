// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"debug/elf"
	"path/filepath"
	"testing"
)

// Deliberately stalled loops are safe to build only with a verified
// suspension. Inspect the linked program instead of waiting for a hang.
func checkPolledHelper(t *testing.T, dir string) {
	t.Helper()
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		checkLoopPoll(t, dir, true)
	}
}

func checkLoopPoll(t *testing.T, dir string, want bool) {
	t.Helper()
	f, err := elf.Open(filepath.Join(dir, "app"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	syms, err := f.Symbols()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, sym := range syms {
		if sym.Name == "runtime.ownershipYield" {
			found = true
			break
		}
	}
	if found != want {
		t.Fatalf("loop poll present = %v, want %v", found, want)
	}
}

func TestPollHelperParent(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func w(c chan int){println("worker started")}
func spin(){for{}}
func main(){c:=make(chan int);go w(c);spin()}`)
	checkPolledHelper(t, dir)
}

func TestPollHelperReject(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"exported parent", "func Public(){spin()};func wait(){Public()}"},
		{"mixed callers", "func Public(){spin()};func wait(){spin();Public()}"},
		{"deferred call", "func wait(){defer spin()}"},
		{"nested", "func x()int{for{}};func wait(){println(1+x())}"},
		{"named result", "func x()(v int){for{}};func wait(){v:=x();println(v)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func spin(){for{}}
`+tc.code+`
func w(c chan int){wait();c<-1}
func main(){c:=make(chan int);go w(c);<-c}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestImportedSuspensionReject(t *testing.T) {
	for _, tc := range []struct{ name, leaf, caller string }{
		{"defer", "func Wait(){for{}}", "defer leaf.Wait()"},
		{"expression", "func Wait()int{for{}}", "println(leaf.Wait()+1)"},
		{"variable", "func Wait(){for{}}", "f:=leaf.Wait;f()"},
		{"aliased arguments", "func Wait(p,q *int)int{for *p>0{*p--};return *q}", "n:=1;x:=leaf.Wait(&n,&n);println(x)"},
		{"package state", "var n int;func Wait(){for n==0{}}", "leaf.Wait()"},
		{"timer result", `import "time"
func Wait()(n int){time.Sleep(1);return 1}`, "v:=leaf.Wait();println(v)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", "package leaf\n"+tc.leaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func worker(c chan int){`+tc.caller+`;c<-1}
func main(){c:=make(chan int);go worker(c);<-c}`)
			rejectProfiles(t, dir)
		})
	}
}
