// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"testing"
)

func TestFallibleRollback(t *testing.T) {
	for _, tc := range []struct{ name, operands, events string }{
		{"first", "fail(),leaf.New(4),leaf.New(5)", "1 2 3 4 -4 write -3 -2 -1"},
		{"middle", "leaf.New(4),fail(),leaf.New(5)", "1 2 3 4 5 -5 -4 write -3 -2 -1"},
		{"last", "leaf.New(4),leaf.New(5),fail()", "1 2 3 4 5 6 -6 -5 -4 write -3 -2 -1"},
		{"pending transfer", "q,leaf.New(5),fail()", "1 2 3 4 5 -5 -4 write -3 -2 -1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", fmt.Sprintf(`package main
import "example.org/check/leaf"
func fail()*leaf.Page{
	temp:=leaf.New(9)
	if temp[0]==9{panic(1)}
	return temp
}
func main(){
	p,q,r:=leaf.New(1),leaf.New(2),leaf.New(3)
	defer func(){if recover()!=nil&&p[0]==1&&q[0]==2&&r[0]==3{println("pass")}}()
	p,q,r=%s
	println("bad")
}`, tc.operands))
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}
