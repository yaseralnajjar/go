// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"testing"
)

func TestFrameMapRelease(t *testing.T) {
	t.Run("factory", func(t *testing.T) { testFrameMapRelease(t, "leaf.New(42)") })
	t.Run("direct", func(t *testing.T) { testFrameMapRelease(t, "new(leaf.Page)") })
}

func testFrameMapRelease(t *testing.T, init string) {
	d := setup(t)
	write(t, d, "leaf/leaf.go", relayLibrary)
	write(t, d, "main.go", `package main
import "example.org/check/leaf"
func use(m map[*leaf.Page]int,n int){
	p:=`+init+`
	p[0]=42
	m[p]=p[0]
	if m[p]==42{println("pass")}
	delete(m,p)
	b:=make([]byte,n)
	if len(b)==131073{println("pass")}
}
func run(m map[*leaf.Page]int){
	defer func(){if recover()!=nil{println("pass")}}()
	use(m,131073)
	use(m,-1)
}
func main(){m:=make(map[*leaf.Page]int);run(m);if len(m)!=0{println("stale")}}`)
	checkProfiles(t, d, "pass\npass\npass\npass\n")
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, d, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(d, "app"), "1 write 2 write -2 -1 3 write -3 write", 16384, 131073, 16384)
	}
}
