// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"encoding/binary"
	"encoding/hex"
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
		{"append varint", `
func main(){
    var b []byte
    b=binary.AppendUvarint(b,300)
    b=binary.AppendVarint(b,-1<<63)
    if len(b)!=12{return}
    v,n:=binary.Uvarint(b)
    w,m:=binary.Varint(b[2:])
    if v==300&&n==2&&w== -1<<63&&m==10{println("pass")}
}`},
		{"put varint", `
func main(){
    b:=make([]byte,binary.MaxVarintLen64)
    n:=binary.PutUvarint(b,1<<64-1)
    if n!=10||b[9]!=1{return}
    m:=binary.PutVarint(b,-1)
    if m==1&&b[0]==1&&b[1]==255{println("pass")}
}`},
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
		"b:=make([]byte,9,10);_=binary.PutUvarint(b,1)",
		"b:=make([]byte,10);_=binary.PutVarint(b[1:],-1)",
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

// Compare all powers of two and their neighbors with the ordinary
// library. Include every change in encoded length and both extrema.
func TestAppendVarintBoundaries(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("encoding/binary";"encoding/hex")
func main(){
    var b []byte
    for i:=range 64{
        bit:=uint64(1)<<uint(i)
        for j:=range 3{
            v:=bit-1+uint64(j)
            b=binary.AppendUvarint(b,v)
            b=binary.AppendVarint(b,int64(v))
            b=binary.AppendVarint(b,-int64(v))
        }
    }
    b=binary.AppendUvarint(b,1<<64-1)
    s:=hex.EncodeToString(b)
    println(s)
}`)
	var want []byte
	for i := range 64 {
		bit := uint64(1) << i
		for _, v := range []uint64{bit - 1, bit, bit + 1} {
			want = binary.AppendUvarint(want, v)
			want = binary.AppendVarint(want, int64(v))
			want = binary.AppendVarint(want, -int64(v))
		}
	}
	want = binary.AppendUvarint(want, 1<<64-1)
	checkProfiles(t, dir, hex.EncodeToString(want)+"\n")
}

// Exercise the short inline writes and the wider bulk copy, including
// growth with a nonempty prefix and a promoted native byte order.
func TestBinaryAppendMethods(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("encoding/binary";"encoding/hex")
func main(){
	b:=[]byte{42}
	for i:=range 64{
		bit:=uint64(1)<<uint(i)
		for j:=range 3{
			v:=bit-1+uint64(j)
			b=binary.LittleEndian.AppendUint16(b,uint16(v))
			b=binary.BigEndian.AppendUint16(b,uint16(v))
			b=binary.LittleEndian.AppendUint32(b,uint32(v))
			b=binary.BigEndian.AppendUint32(b,uint32(v))
			b=binary.LittleEndian.AppendUint64(b,v)
			b=binary.BigEndian.AppendUint64(b,v)
			b=binary.NativeEndian.AppendUint64(b,v)
		}
	}
	println(hex.EncodeToString(b))
}`)
	want := []byte{42}
	for i := range 64 {
		bit := uint64(1) << i
		for _, v := range []uint64{bit - 1, bit, bit + 1} {
			for _, width := range []int{2, 4, 8} {
				for j := range width {
					want = append(want, byte(v>>(8*j)))
				}
				for j := range width {
					want = append(want, byte(v>>(8*(width-1-j))))
				}
			}
			want = binary.NativeEndian.AppendUint64(want, v)
		}
	}
	checkProfiles(t, dir, hex.EncodeToString(want)+"\n")
}
