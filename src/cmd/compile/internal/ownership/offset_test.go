// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestOffsetWindow(t *testing.T) {
	dir := setup(t)
	const src = `package main
import "encoding/binary"
//go:noinline
func check(b []byte,off,n int)bool{
 if len(b)!=n||cap(b)!=40-off{return false}
 for j:=range b{if b[j]!=byte(j+off){return false}}
 return true
}
func main(){
 b:=make([]byte,40)
 for i:=range b{b[i]=byte(i)}
 for i:=range 9{
  for n:=range 33{
   if !check(b[i:i+n],i,n)||!check(b[i:n+i],i,n){return}
  }
  x:=binary.LittleEndian.Uint32(b[i:i+4])
  if x!=0x03020100+uint32(i)*0x01010101{return}
 }
 println("ok")
}`
	for _, storage := range []string{"b:=make([]byte,40)", "var b [40]byte"} {
		write(t, dir, "main.go", strings.Replace(src, "b:=make([]byte,40)", storage, 1))
		checkProfiles(t, dir, "ok\n")
	}
}

func TestOffsetWindowReject(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct{ name, stmt string }{
		{"sum", "for i:=range 9{for n:=range 34{use(b[i:i+n])}}"},
		{"overflow", "for i:=range 9{for n:=range 1<<63-1{use(b[i:i+n])}}"},
		{"reassigned", "for i:=range 9{i+=32;use(b[i:i+4])}"},
		{"width", "for i:=range 9{for n:=range 33{n++;use(b[i:n+i])}}"},
		{"narrow", "for i:=range int8(121){use(b[i:i+16])}"},
		{"three", "for i:=range 9{use(b[i:i+4:10])}"},
		{"reversed", "for i:=range 9{for j:=range 4{use(b[i:j+4])}}"},
		{"short", "for i:=range 9{use(b[i:i+33])}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", `package main
//go:noinline
func use(b []byte){if len(b)>0{b[0]++}}
func main(){b:=make([]byte,40);`+tc.stmt+`}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership", "-gcflags=all=-N -l"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("%v %s", err, out)
			}
		})
	}
}
