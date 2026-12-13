// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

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
