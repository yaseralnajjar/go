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
		{"variable", "func Wait(){for{}}", "f:=leaf.Wait;fp:=&f;(*fp)()"},
		{"aliased arguments", "func Wait(p,q *int)int{for *p>0{*p--};return *q}", "n:=1;x:=leaf.Wait(&n,&n);println(x)"},
		{"package state", "var n int;func Wait(){for n==0{}}", "leaf.Wait()"},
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

func TestPollExpressions(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", "package leaf; func Wait()int{for{}}")
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func x()(v int){for{}}
func w(c chan int){println(1+x());println(leaf.Wait()+1);c<-1}
func main(){c:=make(chan int);go w(c);<-c}`)
	checkPolledHelper(t, dir)
}

func TestSuspendingExpressions(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"parallel", "a,b:=delay(1),delay(2);a,b=b+delay(a),a+delay(b);println(a,b)", "1\n2\n1\n2\n3 3\n"},
		{"nested", "println(note(1)+delay(note(2)+delay(3)),note(4))", "1\n2\n3\n5\n4\n6 4\n"},
		{"short circuit", "if delay(1)==1 && !(delay(2)==2 || delay(3)==3){println(9)};println(delay(4)==0 && delay(5)>0)", "1\n2\n4\nfalse\n"},
		{"loop", "sum:=0;outer:for i:=0;delay(i)<3;i++{if i==1{continue outer};sum+=delay(i)+1};println(sum)", "0\n0\n1\n2\n2\n3\n4\n"},
		{"return", "x,y:=pair();println(x,y)", "1\n2\n3\n3 4\n"},
		{"load after call", "x:=2;println(x+step(&x))", "1\n"},
		{"fault after calls", "guarded(2);guarded(0)", "3\n4\n25\n3\n4\nfault\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "time"
func note(n int)int{println(n);return n}
func delay(n int)int{time.Sleep(1);return note(n)}
func step(p *int)int{time.Sleep(1);*p=1;return 0}
func guarded(n int){
 defer func(){if recover()!=nil{println("fault")}}()
 v:=delay(3)+36/n+delay(4)
 println(v)
}
func pair()(int,int){return delay(1)+delay(2),delay(3)+1}
func work(c chan int){`+tc.body+`;c<-1}
func main(){c:=make(chan int);go work(c);<-c}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

// Cancellation shares the ordinary Go result slots. A recovered panic
// and a bare return both expose the last committed values after defers.
func TestNamedSuspensionResults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "time"
func Wait()(n int){time.Sleep(1);return 1}
func Pair(n int)(a,b int){a,b=n,n+1;time.Sleep(1);return}`)
	write(t, dir, "main.go", `package main
import (
 "time"
 "example.org/check/leaf"
)
func add(n *int){*n+=2}
func run(n int)(a,b int){
 defer add(&b)
 defer func(){recover()}()
 a,b=leaf.Pair(n)
 time.Sleep(1)
 if n==0 {panic(1)}
 if n==1 {return}
 return b,a
}
func work(c chan int){
 a,b:=run(0);println(a,b)
 a,b=run(1);println(a,b)
 a,b=run(2);println(a,b)
 c<-leaf.Wait()+41
}
func main(){c:=make(chan int);go work(c);println(<-c)}`)
	checkProfiles(t, dir, "0 3\n1 4\n3 4\n42\n")
}
