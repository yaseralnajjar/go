// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"io"
	"strings"
	"testing"
)

func TestDeferredGenerationTrace(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	p:=leaf.New(1)
	defer func(){if recover()!=nil{}}()
	defer func(saved *leaf.Page){
		if saved[0]==1&&p[0]==3{println("pass")}
	}(p)
	p=leaf.New(2)
	p=leaf.New(3)
	panic(1)
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 2 3 -2 write -1 -3")
}

// An earlier exit can follow a later store on a loop backedge. Each
// deferred read checks the generation it observed at registration.
func TestConditionalDeferredGeneration(t *testing.T) {
	for _, tc := range []struct{ name, body, events string }{
		{"index in loop", "for range 2{p=leaf.New(2);q:=p;q[0]++};if p[0]!=3{println(\"bad\")}", "1 2 3 -2 write -1 -3"},
		{"reborrow in loop", "for range 2{p=leaf.New(2);q:=p;bump(q)};if p[0]!=3{println(\"bad\")}", "1 2 3 -2 write -1 -3"},
		{"nested defer", "if p[0]==1{defer report(p,1);p=leaf.New(2)}", "1 2 write write -1 -2"},
		{"nested generation", "if p[0]==1{p=leaf.New(2);defer report(p,2);p=leaf.New(3)}", "1 2 3 write write -2 -1 -3"},
		{"nested return", "if p[0]==1{defer report(p,1);p=leaf.New(2);return}", "1 2 write write -1 -2"},
		{"nested panic", "if p[0]==1{defer report(p,1);p=leaf.New(2);panic(1)}", "1 2 write write -1 -2"},
		{"nested break", "switch p[0]{case 1:defer report(p,1);p=leaf.New(2);break};p=leaf.New(3)", "1 2 3 -2 write write -1 -3"},
		{"nested loop", "if p[0]==1{defer report(p,1);for i:=range 3{if i==1{return};p=leaf.New(2)}}", "1 2 write write -1 -2"},
		{"nested loop break", "if p[0]==1{defer report(p,1);for range 3{p=leaf.New(2);break};p=leaf.New(3)}", "1 2 3 -2 write write -1 -3"},
		{"nested sibling", "if p[0]==1{p=leaf.New(2)}else{defer report(p,1);p=leaf.New(3)};p=leaf.New(4)", "1 2 3 -2 write -1 -3"},
		{"nested bypass", "if p[0]==2{p=leaf.New(2);defer report(p,2);p=leaf.New(3)};p=leaf.New(4)", "1 2 write -1 -2"},
		{"branch", "if p[0]==1 {p=leaf.New(2)}", "1 2 write -1 -2"},
		{"untaken", "if p[0]!=1 {p=leaf.New(2)}", "1 write -1"},
		{"both arms", "if p[0]==1 {p=leaf.New(2)} else {p=leaf.New(3)};p=leaf.New(4)", "1 2 3 -2 write -1 -3"},
		{"switch", "switch p[0]{case 1:p=leaf.New(2);fallthrough;case 2:p=leaf.New(3)}", "1 2 3 -2 write -1 -3"},
		{"loop", "for range 2 {p=leaf.New(2)}", "1 2 3 -2 write -1 -3"},
		{"return", "for i:=range 3 {if i==1{return};p=leaf.New(2)}", "1 2 write -1 -2"},
		{"post", "for ;p[0]<3;p=leaf.New(p[0]+1){continue}", "1 2 3 -2 write -1 -3"},
		{"break", "for i:=range 4{if i==0{continue};p=leaf.New(i);if i==2{break}}", "1 2 3 -2 write -1 -3"},
		{"recovery", "for i:=range 3{if i==1{panic(1)};p=leaf.New(2)}", "1 2 write -1 -2"},
		{"two calls", "defer report(p,1);if p[0]==1{p=leaf.New(2)}", "1 2 write write -1 -2"},
		{"two generations", "if p[0]==1{p=leaf.New(2)};defer report(p,2);for range 2{p=leaf.New(3)}", "1 2 3 4 -3 write write -2 -1 -4"},
		{"same generation", "if p[0]!=1{p=leaf.New(2)};defer report(p,1);for range 2{p=leaf.New(3)}", "1 2 3 -2 write write -1 -3"},
		{"repeated destination", "if p[0]==1{p,p=leaf.New(2),leaf.New(3)}", "1 2 3 -2 write -1 -3"},
		{"two owners", "q:=leaf.New(2);defer report(q,2);if p[0]==1{p,q=leaf.New(3),leaf.New(4)}", "1 2 3 4 write write -2 -4 -1 -3"},
		{"direct pair", "q:=leaf.New(2);defer report(q,2);p,q=leaf.New(3),leaf.New(4)", "1 2 3 4 write write -2 -4 -1 -3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func bump(p *leaf.Page){p[0]++}
func report(p *leaf.Page, n int){if p[0]==n{println("pass")}}
func main(){
 defer func(){if recover()!=nil{}}()
 p:=leaf.New(1)
 defer report(p,1)
 `+tc.body+"\n}")
			compareOutputs(t, dir, strings.Repeat("pass\n", strings.Count(tc.events, "write")))
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}

// Rollback must leave the retention slots alone. Exercise the first
// store with both slots empty and a second store with both occupied.
// Inside the conditional the slots still belong to pending defers.
// At top level the same slots have joined the ordinary drop stack.
func TestDeferredGenerationRollback(t *testing.T) {
	const program = `package main
import "example.org/check/leaf"
func check(p *leaf.Page,n int){if p[0]!=n{println("bad")}}
func next(i int)*leaf.Page{
 p:=leaf.New(4)
 var a [1]int
 p[1]=a[i]
 return p
}
func main(){
 p,q:=leaf.New(1),leaf.New(2)
 defer func(){if recover()!=nil && p[0]==current && q[0]==current+1{println("pass")}}()
 stores
 println("bad")
}`
	const stores = `defer check(p,1)
 defer check(q,2)
 for i:=range 2{p,q=leaf.New(3),next(index)}`
	for _, tc := range []struct{ name, index, current, events string }{
		{"first", "i+1", "1", "1 2 3 4 -4 -3 write -2 -1"},
		{"second", "i", "3", "1 2 3 4 5 6 -6 -5 write -2 -1 -4 -3"},
	} {
		for _, scope := range []struct{ name, body string }{
			{"frame", stores},
			{"pending", "if p[0]==1{" + stores + "}"},
		} {
			t.Run(tc.name+"/"+scope.name, func(t *testing.T) {
				dir := setup(t)
				write(t, dir, "leaf/leaf.go", relayLibrary)
				src := strings.Replace(program, "stores", scope.body, 1)
				write(t, dir, "main.go", strings.NewReplacer("current", tc.current, "index", tc.index).Replace(src))
				compareOutputs(t, dir, "pass\n")
				checkUnwindTrace(t, dir, tc.events)
			})
		}
	}
}

// Goexit runs the saved reader before releasing the stack. Exiting main
// instead cancels parked workers without running any further Go code.
func TestDeferredGenerationWorker(t *testing.T) {
	const update = `
 p:=leaf.New(42)
 defer check(p)
 for i:=range 2{p=leaf.New(i)}
`
	for _, tc := range []struct{ name, src, events string }{
		{"goexit", `
import ("runtime";"sync")
func task(){` + update + `
 runtime.Goexit()
 println("bad")
}
func main(){var wg sync.WaitGroup;wg.Go(task);wg.Wait()}`, "A B 1 2 3 -2 write -1 -3 -B -A"},
		{"cancel", `
func worker(c chan int){` + update + `
 c<-p[0]
 <-c
 println("bad")
}
func main(){c:=make(chan int);go worker(c);if <-c==1{println("pass")}}`, "A B 1 2 3 -2 write -1 -3 -B -A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
`+tc.src+`
func check(p *leaf.Page){if p[0]==42{println("pass")}}`)
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}

// With no registration, a replacement must release its old owner
// before the following statement, even after a control-flow join.
func TestDeferredGenerationActivation(t *testing.T) {
	for _, tc := range []struct{ name, body, events string }{
		{"absent", "if p[0]==2{defer check(p)};p=leaf.New(2);println(\"pass\")", "1 2 -1 write -2"},
		{"present", "if p[0]==1{defer check(p)};p=leaf.New(2)", "1 2 write -1 -2"},
		{"absent loop", "if p[0]==2{defer check(p)};for range 2{p=leaf.New(2)};println(\"pass\")", "1 2 -1 3 -2 write -3"},
		{"present loop", "if p[0]==1{defer check(p)};for range 2{p=leaf.New(2)}", "1 2 3 -2 write -1 -3"},
		{"new reader skipped", "defer check(p);p=leaf.New(2);if p[0]==1{defer check(p)};p=leaf.New(3)", "1 2 3 -2 write -1 -3"},
		{"reader joins", "if p[0]==1{defer check(p)}else{defer check(p);p=leaf.New(3)};p=leaf.New(2)", "1 2 write -1 -2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func check(p *leaf.Page){if p[0]==1{println("pass")}}
func main(){
 p:=leaf.New(1)
 `+tc.body+"\n}")
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}

// Every handler reads the original allocation through its argument.
// A captured pointer instead sees the last committed replacement.
func TestRecoveryPointerRelease(t *testing.T) {
	for _, tc := range []struct{ name, body, events string }{
		{"panic", `func main(){
 p:=leaf.New(1)
 defer func(saved *leaf.Page){
    if recover()!=nil && saved[0]==1 && p[0]==3{println("pass")}
 }(p)
 p=leaf.New(2)
 p=leaf.New(3)
 panic(1)
}`, "1 2 3 -2 write -1 -3"},
		{"rollback", `func fail()*leaf.Page{panic(1)}
func main(){
 p,q:=leaf.New(1),leaf.New(2)
 defer func(a,b *leaf.Page){
    if recover()!=nil && a[0]==1 && b[0]==2 && p[0]==3 && q[0]==4{println("pass")}
 }(p,q)
 p,q=leaf.New(3),leaf.New(4)
 p,q=leaf.New(5),fail()
}`, "1 2 3 4 5 -5 write -2 -1 -4 -3"},
		{"goexit", `import("runtime";"sync")
func task(){
 p:=leaf.New(1)
 defer func(saved *leaf.Page){
    if recover()==nil && saved[0]==1{println("pass")}
 }(p)
 p=leaf.New(2)
 runtime.Goexit()
}
func main(){var wg sync.WaitGroup;wg.Go(task);wg.Wait()}`, "A B 1 2 write -1 -2 -B -A"},
		{"cancel", `func worker(c chan int){
 p:=leaf.New(1)
 defer func(saved *leaf.Page){recover();if saved[0]==1{println("late")}}(p)
 p=leaf.New(2)
 c<-p[0]
 <-c
}
func main(){c:=make(chan int);go worker(c);if <-c==2{println("pass")}}`, "A B 1 2 write -1 -2 -B -A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+tc.body)
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}

// A branch may leave an unborrowed value, a value needed by a pending
// call, or an empty slot. Distinguish the generations by their final
// contents, including the mutation performed by the deferred call.
func TestDeferredOwnerJoins(t *testing.T) {
	for _, tc := range []struct {
		name, body, calls string
		values            []uint64
	}{
		{"three predecessors", `
			p:=cell(1)
			switch n {
			case 0: defer bump(p)
			case 1: q:=cell(2);q=p;*q+=20
			}
			p=cell(3)
			*p+=30`, "run(0);run(1);run(2)", []uint64{11, 33, 21, 2, 33, 1, 33}},
		{"first store", `
			var p *int
			if n>0 {p=cell(1);defer bump(p)}
			p=cell(2)
			*p+=20`, "run(0);run(1)", []uint64{22, 11, 22}},
		{"call after first store", `
   var p *int
   if n>0 {p=cell(1);defer bump(p)}
   p=cell(2)
   bump(p)`, "run(0);run(1)", []uint64{12, 11, 12}},
		{"move replacement", `
			p:=cell(1)
			defer bump(p)
			if n>0 {p=cell(2);q:=cell(3);q=p;*q+=20}
			p,p=cell(4),cell(5)
			*p+=30`, "run(0);run(1)", []uint64{11, 4, 35, 11, 22, 3, 4, 35}},
		{"both arms replace", `
			p:=cell(1)
			defer bump(p)
			if n>0 {p=cell(2)} else {p=cell(3)}
			q:=cell(4)
			q=p
			*q+=20`, "run(0);run(1)", []uint64{11, 23, 4, 11, 22, 4}},
		{"transfer after first store", `
			p,q:=cell(1),cell(2)
			defer bump(p)
			for i:=range n {
				p=cell(3+i)
				q=p
			}
			*q+=20`, "run(0);run(2)", []uint64{11, 22, 11, 2, 3, 24}},
		{"loop generations", `
			p:=cell(1)
			defer bump(p)
			for i:=range n{
				p=cell(i+2)
				q:=cell(4)
				q=p
				*q+=20
				p=cell(5)
			}
			*p+=30`, "run(0);run(2)", []uint64{41, 11, 22, 4, 5, 23, 4, 35}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+cellFactory+`
func bump(p *int){*p+=10}
func run(n int){`+tc.body+`}
func main(){`+tc.calls+`;println("ok")}`)
			checkReplacementLedger(t, dir, 8, tc.values, 0)
		})
	}
}

func TestDeferredOwnerJoinRollback(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", "package main\n"+cellFactory+`
func bump(p *int){*p+=10}
func fail(i int)*int{p:=cell(3);if i>=0{panic(1)};return p}
func run(n int){
	defer func(){recover()}()
	p:=cell(1)
	if n>0 {defer bump(p)} else {q:=cell(2);q=p;*q+=20}
	p=fail(n)
	*p+=30
}
func main(){run(0);run(1);println("ok")}`)
	checkReplacementLedger(t, dir, 8, []uint64{21, 2, 3, 11, 3}, 2)
}

// Save an explicit argument at registration, read the current owner
// at exit and observe writes through two stable container bindings.
// The first use of the slice precedes the first use of a late capture.
func TestDeferredBindings(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func cell(n int)*int{p:=new(int);*p=n;return p}
func run(fail bool)(n int){
	p:=make([]int,4)
	m:=make(map[int]int)
	x:=cell(1)
	k:=3
	defer func(saved int){
		if recover()!=nil{n=100}
		n+=p[0]+*x+m[1]+saved+k
	}(k)
	defer func(){p[0]++;m[1]+=10}()
	p[0]=7
	m[1]=8
	x=cell(2)
	k=4
	if fail{panic(1)}
	return 0
}
func walk(p []byte){
	if len(p)==0{panic(1)}
	walk(p[1:])
}
func deep(){
	p:=make([]byte,4096)
	defer func(){if recover()!=nil&&p[0]==42{println("ok")}}()
	p[0]=42
	walk(p)
}
func main(){if run(false)==35&&run(true)==135{deep()}}`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		stats, err := readLedger(r, "ok\n", func(generation, uint64) {})
		if err == nil && stats.acquired == 0 {
			t.Error("missing allocation events")
		}
		return err
	})
}
