// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"testing"
)

// Dynamic snapshots of either argument would require a second
// mapping. A temporary view must leave only the original owner.
func TestByteViewMappings(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("bytes";"strings";"unicode/utf8")
func main(){
	b:=make([]byte,1<<20)
	b[8192]=0xff
	for i:=range 8{
		b[0]=byte(i)
		if string(b)!=string(b)||string(b[:8192])>=string(b){return}
		if !bytes.Equal(b,b)||!strings.HasPrefix(string(b),string(b[:8192])){return}
		if bytes.IndexRune(b,utf8.RuneError)!=8192||utf8.RuneCount(b)!=len(b){return}
	}
	println("pass")
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 -1 write", 1<<20)
	}
}
