// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"os"
	"path/filepath"
	"testing"
)

// A forwarded literal error has no dynamic payload. Any ownership
// allocation, resize or free adds a binary record to the result marker.
func TestErrorFlowLedger(t *testing.T) {
	for _, name := range []string{"errorflow", "readloop", "readfull", "interfaceparams", "mixedread"} {
		t.Run(name, func(t *testing.T) { checkStaticErrors(t, name) })
	}
}

func checkStaticErrors(t *testing.T, name string) {
	dir := setup(t)
	src, err := os.ReadFile(filepath.Join("testdata", "bench", name, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "main.go", string(src))
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "ok\n" {
			t.Fatalf("unexpected result or allocation: %v %q", err, out[:min(len(out), 128)])
		}
	}
}

// Replacing a record retires its old page and clears the old error.
// The second page stays live through the check of the imported result.
func TestErrorRecordRetirement(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "reader/reader.go", `package reader
import "errors"
//go:noinline
func Read(n int)(int,error){
 var r struct { n int; err error }
 r.n=n
 if n<0 {r.err=errors.New("negative")}
 return r.n,r.err
}`)
	write(t, dir, "main.go", `package main
import (
 "example.org/check/leaf"
 "example.org/check/reader"
)
type state struct { page *leaf.Page; count int; err error }
func main(){
 s:=state{page:leaf.New(1)}
 s.count,s.err=reader.Read(-1)
 if s.err==nil || s.err.Error()!="negative" || s.page[0]!=1{return}
 s=state{page:leaf.New(2)}
 if s.err!=nil{return}
 s.count,s.err=reader.Read(2)
 if s.err==nil && s.count==s.page[0]{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 2 -1 write -2")
}

// Updating a record through an imported method leaves its sibling
// owner intact. Replacing the record retires the old allocation.
// A fault in a later argument must still retire the replacement.
func TestRecordInputRetirement(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary+`
type State struct{ Page *Page; Count int; Err error }
func(s *State) Record(n int, e error){s.Count,s.Err=n,e}
`)
	write(t, dir, "main.go", `package main
import("example.org/check/leaf";"io")
func read(n int)(int,error){
	if n<0{println("pass");panic("bad length")}
	return n,io.EOF
}
func main(){
	defer func(){if recover()!=nil{println("pass")}}()
	s:=leaf.State{Page:leaf.New(1)}
	s.Record(read(1))
	if s.Err!=io.EOF||s.Count!=s.Page[0]{return}
	s=leaf.State{Page:leaf.New(2)}
	if s.Err!=nil||s.Count!=0||s.Page[0]!=2{return}
	s.Record(read(-1))
	println("bad",s.Page[0])
}`)
	compareOutputs(t, dir, "pass\npass\n")
	checkUnwindTrace(t, dir, "1 2 -1 write write -2")
}
