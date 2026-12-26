// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestPrivateSendTrace(t *testing.T) {
	for _, tc := range []struct{ name, third, events string }{
		{"all operands", "leaf.New(3)", "1 -1 2 3 -3 write -2"},
		{"late panic", "fail()", "1 -1 2 3 -3 write -2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			src := `package main
import "example.org/check/leaf"
func main(){
	var a,b chan *leaf.Page
	c:=make(chan *leaf.Page,1)
	defer func(){if recover()!=nil{println("pass")}}()
	select{
	case a<-leaf.New(1):
	case c<-leaf.New(2):
		v:=<-c
		if v[0]==2{println("pass")}
	case b<-` + tc.third + `:
	}
}`
			if tc.third == "fail()" {
				src += `
func fail()*leaf.Page{q:=leaf.New(3);if q[0]==3{panic(1)};return q}
`
			}
			write(t, dir, "main.go", src)
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}
