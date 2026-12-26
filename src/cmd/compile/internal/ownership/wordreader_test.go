// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise both receiver and function summaries across two package
// boundaries. The input starts at an unaligned offset.
func TestWordReader(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "encoding/binary"
func Load(b []byte) uint64 {return binary.LittleEndian.Uint64(b)}
func Read(b []byte) uint16 { _=b[1];return uint16(b[1])|uint16(b[0])<<8 }
`)
	write(t, dir, "main.go", `package main
import "encoding/binary"
import "example.org/check/leaf"
func word(b []byte)uint64{return leaf.Load(b)}
//go:noinline
func scan(b []byte)bool{
 if len(b)<9{return false}
 a:=binary.LittleEndian.Uint16(b[1:])
 c:=leaf.Read(b[1:])
 d:=binary.LittleEndian.Uint32(b[1:])
 e:=binary.BigEndian.Uint32(b[1:])
 var f uint64
 f+=word(b[1:])
 g:=binary.BigEndian.Uint64(b[1:])
 return a==0x2301 && c==0x0123 && d==0x67452301 && e==0x01234567 && f==0xefcdab8967452301 && g==0x0123456789abcdef
}
func main(){
 b:=[]byte{255,1,35,69,103,137,171,205,239}
 if scan(b)&&!scan(b[:8]){println("ok")}
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		app := filepath.Join(dir, "app")
		if out, err := testenv.Command(t, app).CombinedOutput(); err != nil || string(out) != "ok\n" {
			t.Fatalf("run %v: %v %q", flags, err, out)
		}
		if len(flags) == 0 {
			continue
		}
		dump, err := testenv.Command(t, testenv.GoToolPath(t), "tool", "objdump", "-s", "^main.scan$", app).CombinedOutput()
		if err != nil || len(dump) == 0 {
			t.Fatalf("disassemble %v: %v\n%s", flags, err, dump)
		}
		for _, target := range []string{"Uint16(SB)", "leaf.Read(SB)", "Uint32(SB)", "main.word(SB)", "Uint64(SB)"} {
			if strings.Contains(string(dump), target) != (len(flags) > 1) {
				t.Fatalf("unexpected call to %s with %v\n%s", target, flags, dump)
			}
		}
	}
}

// Prefix guards alone say nothing about the result or effects of a call.
func TestWordReaderNearMiss(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", prefixLeaf+`
func Repeat(b []byte)uint16{_=b[1];return uint16(b[0])|uint16(b[0])<<8}
func Shift(b []byte)uint16{_=b[1];return uint16(b[0])|uint16(b[1])<<7}
func Mask(b []byte)uint16{_=b[1];return uint16(b[0])|uint16(b[1]&15)<<8}
func Mutate(b []byte)uint16{_=b[1];b[1]++;return uint16(b[0])|uint16(b[1])<<8}
func Extra(b []byte)uint16{_=b[2];return uint16(b[0])|uint16(b[2])<<8}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 b:=[]byte{2,35,69}
 a:=leaf.Word(b)
 c:=leaf.Repeat(b)
 d:=leaf.Shift(b)
 e:=leaf.Mask(b)
 f:=leaf.Mutate(b)
 g:=leaf.Extra(b)
 if a==0x223 && c==0x202 && d==0x1182 && e==0x302 && f==0x2402 && g==0x4502 && b[1]==36{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	dump, err := testenv.Command(t, testenv.GoToolPath(t), "tool", "objdump", "-s", "^main.main$", filepath.Join(dir, "app")).CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Word", "Repeat", "Shift", "Mask", "Mutate", "Extra"} {
		if !strings.Contains(string(dump), "leaf."+name+"(SB)") {
			t.Fatalf("missing call to %s\n%s", name, dump)
		}
	}
}
