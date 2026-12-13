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
		{"commit", "leaf.New(2),leaf.New(3)", "1 2 3 write -1 -3 -2", 2},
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
