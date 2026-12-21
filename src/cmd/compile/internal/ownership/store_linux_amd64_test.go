// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"testing"
)

func TestStoreTrace(t *testing.T) {
	for _, tc := range []struct {
		name, operands, events string
		visible                int
	}{
		{"first", "fail(),leaf.New(3)", "1 2 -2 write -1", 1},
		{"second", "leaf.New(2),fail()", "1 2 3 -3 write -2 -1", 1},
		// The handler saves a[0] at registration, before either RHS.
		// The uncommitted RHS dies first, then the saved generation
		// and finally the new value in p's original cleanup slot.
		{"commit", "leaf.New(2),leaf.New(3)", "1 2 3 -3 write -1 -2", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			var helper string
			if tc.visible == 1 {
				helper = `func fail()*leaf.Page {
	p:=leaf.New(9)
	if p[0]==9 {panic(1)}
	return p
}`
			}
			write(t, dir, "main.go", fmt.Sprintf(`package main
import "example.org/check/leaf"
%s
func main(){
	p:=leaf.New(1)
	a:=[]*leaf.Page{p}
	i:=len(a)
	defer func(){if recover()!=nil && p[0]==%d && a[0][0]==1 {println("pass")}}()
	p,a[i]=%s
}`, helper, tc.visible, tc.operands))
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.events)
		})
	}
	t.Run("dequeue", func(t *testing.T) {
		dir := setup(t)
		write(t, dir, "leaf/leaf.go", relayLibrary)
		write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	c:=make(chan *leaf.Page,2)
	c<-leaf.New(7)
	c<-leaf.New(8)
	var a [1]*leaf.Page
	i:=len(a)
	defer func(){if recover()!=nil && len(c)==1 && a[0]==nil {println("pass")}}()
	select{case a[i]=<-c:default:}
}`)
		compareOutputs(t, dir, "pass\n")
		// A move within this block keeps its original drop slot.
		checkUnwindTrace(t, dir, "1 2 write -2 -1")
	})
}

// The first store always commits. The handler observes a snapshot
// of a, so the indexed RHS dies before the final operand. Only on
// success does q transfer its old value into a saved argument slot.
func TestStoreDynamicTrace(t *testing.T) {
	for _, tc := range []struct{ name, index, events string }{
		{"underflow", "-1", "1 2 3 4 -4 5 write -5 -1 -2 -3"},
		{"success", "0", "1 2 3 4 -4 5 write -2 -1 -5 -3"},
		{"overflow", "2", "1 2 3 4 -4 5 write -5 -1 -2 -3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func commit(i int) {
 p:=leaf.New(1)
 q:=leaf.New(2)
 a:=[]*leaf.Page{p,q}
 defer func(){
    if recover()!=nil && a[0][0]==1 && a[1][0]==2 && p[0]==3 && q[0]==2 {
     println("pass")
    } else if p[0]==3 && q[0]==5 {println("pass")}
 }()
 p,a[i],q=leaf.New(3),leaf.New(4),leaf.New(5)
}
func main(){commit(`+tc.index+`)}`)
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}

func TestStorePartialTrace(t *testing.T) {
	for _, tc := range []struct{ name, index, middle, observe, events string }{
		{"acquisition", "0", "acquire(true)", "slots[0]==nil && slots[1]==nil", "1 -1 2 -2 write"},
		{"first", "-1", "acquire(false)", "slots[0]==nil && slots[1]==nil", "1 -1 2 3 -3 write -2"},
		{"last", "1", "acquire(false)", "slots[0]!=nil && slots[1]!=nil", "1 -1 2 3 -3 write -2"},
		{"repeat", "0", "acquire(false)", "slots[0]!=nil && slots[1]==nil", "1 -1 2 3 -3 write -2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", fmt.Sprintf(`package main
import "example.org/check/leaf"
func acquire(fail bool)*leaf.Page{
 p:=leaf.New(8)
 if fail{panic(1)}
 return p
}
func store(i int) {
 var slots [2]*leaf.Page
 j:=len(slots)
 defer func(){if recover()!=nil && %s {println("pass")}}()
 slots[i],slots[0],slots[j]=leaf.New(1),%s,leaf.New(3)
}
func main(){store(%s)}`, tc.observe, tc.middle, tc.index))
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}

func TestProjectedResultTrace(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main

import "example.org/check/leaf"

func pair(stop bool) (int, int) {
	p := leaf.New(2)
	if stop && p[0] == 2 { panic(1) }
	return 5, 6
}
func run(stop bool, want int) {
	p := leaf.New(1)
	a := [2]int{7, 8}
	i := len(a)
	defer func() {
		if recover() != nil && p[0] == 1 && a[0] == want && a[1] == 8 { println("pass") }
	}()
	a[0], a[i] = pair(stop)
}
func main() {
	run(true, 7)
	run(false, 5)
}`)
	compareOutputs(t, dir, "pass\npass\n")
	checkUnwindTrace(t, dir, "1 2 -2 write -1 3 4 -4 write -3")
}
