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

func TestBinaryByteOrder(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"read and write", `
func main(){
 b:=make([]byte,8)
 binary.BigEndian.PutUint64(b,0x0123456789abcdef)
 if binary.BigEndian.Uint16(b)!=0x0123 || binary.LittleEndian.Uint32(b)!=0x67452301{return}
 if binary.LittleEndian.Uint64(b)!=0xefcdab8967452301{return}
 binary.LittleEndian.PutUint16(b[2:4],0x9080)
 if binary.BigEndian.Uint32(b)!=0x01238090{return}
 binary.LittleEndian.PutUint32(b[4:],0x10203040)
 if binary.BigEndian.Uint64(b)!=0x0123809040302010{return}
 binary.LittleEndian.PutUint64(b,0x0f1e2d3c4b5a6978)
 binary.BigEndian.PutUint32(b,0x12345678)
 binary.BigEndian.PutUint16(b[4:],0x9abc)
 if binary.LittleEndian.Uint16(b)==0x3412&&binary.BigEndian.Uint64(b)==0x123456789abc1e0f{println("pass")}
}`},
		{"guarded", `
func word(b []byte)uint32{if len(b)<4{return 0};return binary.BigEndian.Uint32(b)}
func main(){if word(nil)==0&&word([]byte{1,2,3})==0&&word([]byte{0,0,1,2})==258{println("pass")}}`},
		{"native", `
func main(){if binary.NativeEndian.Uint32([]byte{2,1,0,0})==258{println("pass")}}`},
		{"varint", `
func main(){
 v,n:=binary.Uvarint([]byte{0xac,0x02})
 if v==300&&n==2{println("pass")}
}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"encoding/binary\"\n"+tc.src)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestBinaryByteOrderReject(t *testing.T) {
	for _, body := range []string{
		"_=binary.BigEndian.Uint16([]byte{1})",
		"a:=make([]byte,0,4);binary.LittleEndian.PutUint32(a,42)",
		"a:=make([]byte,8);_=binary.BigEndian.Uint64(a[1:])",
	} {
		dir := setup(t)
		write(t, dir, "main.go", "package main\nimport \"encoding/binary\"\nfunc main(){"+body+"}")
		if out, err := build(t, dir); err != nil {
			t.Fatalf("ordinary: %v %s", err, out)
		}
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "cannot prove required slice length") || strings.Contains(out, "internal compiler error") {
			t.Fatalf("%s: want length rejection: %v %s", body, err, out)
		}
	}
}

func TestBinaryCheckedSource(t *testing.T) {
	cmd := testenv.Command(t, testenv.GoToolPath(t), "run", "genownership.go", "-check")
	cmd.Dir = filepath.Join(testenv.GOROOT(t), "src", "encoding", "binary")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated binary package: %v %s", err, out)
	}
}
