// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const appendLeaf = `package leaf
func Put(p []byte,x int)[]byte{
	if x==0{return append(p,byte(1))}
	return put(p,x)
}
func put(p []byte,x int)[]byte{
	switch x{
	case 1:return append(p,2,3)
	default:return append(p,4,5,6,7)
	}
}
`

func TestAppendWriter(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", appendLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	var b []byte
	for i:=range 3{b=leaf.Put(b,i)}
	if len(b)!=7{return}
	for i,v:=range b{if int(v)!=i+1{return}}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestAppendWriterRune(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "unicode/utf8"
func main(){
	buf:=make([]byte,0,1)
	buf=utf8.AppendRune(buf,'A')
	buf=utf8.AppendRune(buf,'ß')
	buf=utf8.AppendRune(buf,'届')
	buf=utf8.AppendRune(buf,'🕓')
	buf=utf8.AppendRune(buf,-1)
	buf=utf8.AppendRune(buf,0xd800)
	buf=utf8.AppendRune(buf,0x110000)
	s:=string(buf)
	if s=="Aß届🕓���"{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// A view taken before the first append keeps its stack backing even
// if a writer replaces the owner's storage. An in-place append, in
// contrast, must leave the view sharing the original bytes.
func TestAppendWriterStackView(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", appendLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func read(x int){
	b:=make([]byte,1,2)
	b[0]=7
	v:=b[:]
	b=leaf.Put(b,x)
	b[0]=9
	println(len(v),v[0])
}
func main(){read(0);read(1);read(2)}`)
	checkProfiles(t, dir, "1 9\n1 7\n1 7\n")
}

func TestAppendWriterReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"capacity", "b=leaf.Put(b,0);println(cap(b))"},
		{"slice beyond length", "b=leaf.Put(b,0);println(len(b[:2]))"},
		{"indirect", "f:=leaf.Put;fp:=&f;b=(*fp)(b,0)"},
		{"discard", "leaf.Put(b,1)"},
		{"defer", "defer leaf.Put(b,1)"},
		{"goroutine", "go leaf.Put(b,1)"},
		{"new owner", "a:=leaf.Put(b,1);println(len(a))"},
		{"different owner", "var a []byte;a=leaf.Put(b,1);println(len(a))"},
		{"live view", "b=leaf.Put(b,1);v:=b[:];b=leaf.Put(b,2);println(len(v))"},
		{"live element", "b=leaf.Put(b,1);v:=b[:];b=leaf.Put(b,2);if len(v)>0{println(v[0])}"},
		{"during range", "for range b{b=leaf.Put(b,1)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", appendLeaf)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\nfunc main(){b:=make([]byte,1,2);"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

func TestAppendWriterArchive(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf.go", `package leaf
func Put(p []uint64,v uint64)[]uint64{return append(p,1,2,v)}`)
	write(t, dir, "use.go", `package use
import "leaf"
func last()uint64{var b []uint64;b=leaf.Put(b,3);if len(b)==3{return b[2]};return 0}`)
	proof := summaryPrefix + "\x02\x0c\x03\x00"
	checkWriterArchive(t, dir, proof, []writerArchiveCase{
		{"valid", proof, ""},
		{"zero", summaryPrefix + "\x02\x0c\x00\x00", "invalid append writer width"},
		{"oversized", summaryPrefix + "\x02\x0c\x11\x00", "invalid append writer signature"},
		{"shared", summaryPrefix + "\x02\x0c\x03\x01", "invalid append writer signature"},
		{"wrong parameter", summaryPrefix + "\x02\x0c\x03\x02", "invalid append writer signature"},
	})
}

func TestAppendWriterRangeArchive(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf.go", `package leaf
func Put(p []byte,v uint64,neg bool,base int)[]byte{
    if base<2||base>36{panic("invalid base")}
    if neg{return append(p,'-',byte(v%uint64(base)))}
    return append(p,byte(v%uint64(base)))
}`)
	write(t, dir, "use.go", `package use
import "leaf"
func last()int{var b []byte;b=leaf.Put(b,3,true,36);return len(b)}`)
	tag := summaryPrefix + "\x04\x14"
	proof := tag + "\x03\x02\x24\x02\x00"
	checkWriterArchive(t, dir, proof, []writerArchiveCase{
		{"valid", proof, ""},
		{"slice", tag + "\x00\x02\x24\x02\x00", "invalid append writer signature"},
		{"unsigned", tag + "\x01\x02\x24\x02\x00", "invalid append writer signature"},
		{"boolean", tag + "\x02\x02\x24\x02\x00", "invalid append writer signature"},
		{"ordinal", tag + "\x04\x02\x24\x02\x00", "invalid integer parameter interval"},
		{"zero", tag + "\x03\x00\x24\x02\x00", "invalid integer parameter interval"},
		{"reversed", tag + "\x03\x25\x24\x02\x00", "invalid integer parameter interval"},
		{"narrow", tag + "\x03\x02\x23\x02\x00", "cannot prove required integer"},
		{"width", tag + "\x03\x02\x24\x00\x00", "invalid append writer width"},
		{"shared", tag + "\x03\x02\x24\x02\x01", "invalid append writer signature"},
	})
}

type writerArchiveCase struct{ name, wire, want string }

func checkWriterArchive(t *testing.T, dir, proof string, cases []writerArchiveCase) {
	t.Helper()
	run, must := archiveCommands(t, dir)
	tool := testenv.GoToolPath(t)
	write(t, dir, "cfg", "packagefile leaf=fixture.a\n")
	must(tool, "tool", "compile", "-ownership", "-complete", "-pack", "-p", "leaf", "-o", "leaf.a", "leaf.go")
	archive, err := os.ReadFile(filepath.Join(dir, "leaf.a"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(archive, []byte(proof)) != 1 {
		t.Fatal("missing unique append summary")
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "fixture.a", string(bytes.Replace(archive, []byte(proof), []byte(tc.wire), 1)))
			out, err := run(tool, "tool", "compile", "-ownership", "-complete", "-p", "use", "-importcfg", "cfg", "-o", "use.a", "use.go")
			if (err == nil) != (tc.want == "") || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}

func TestAppendWriterInputReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"length", "return append(p,byte(len(p)))"},
		{"element", "return append(p,p[0])"},
		{"projection", "return append(p,p[:]...)"},
		{"dynamic", "s:=make([]byte,x);return append(p,s...)"},
		{"rebound", "s:=make([]byte,1);s=make([]byte,3);return append(p,s...)"},
		{"oversized", "return append(p,\"" + strings.Repeat("x", 129) + "\"...)"},
		{"size from input", "s:=make([]byte,8);return append(p,s[len(p):]...)"},
		{"alias", "s:=p;return append(p,s...)"},
		{"before", "p[0]++;return append(p,1)"},
		{"test", "if p==nil{return append(p,1)};return append(p,2)"},
		{"reorder", "return append(p,x,bump(&x))"},
		{"reassign", "p=nil;return append(p,1)"},
		{"early return", "if x>0{return p};return append(p,1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func bump(x *byte)byte{*x++;return *x}
func put(p []byte,x byte)[]byte{`+tc.body+`}
func main(){p:=make([]byte,1);p=put(p,1);println(len(p))}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

// Exercise every short prefix, a wider writer and a wider element.
// The same writer must work across a growth and with spare capacity.
func TestAppendWriterLengths(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Short(b []uint16,n int)[]uint16{
    switch n {
    case 1: return append(b,257)
    case 2: return append(b,257,258)
    case 3: return append(b,257,258,259)
    default: return append(b,257,258,259,260)
    }
}
func Long(b []uint16,n int)[]uint16{
    if n==1{return append(b,257)}
    return append(b,257,258,259,260,261)
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
    var a []uint16
    b:=make([]uint16,0,10)
    for i:=range 4{
        a=leaf.Short(a,i+1)
        b=leaf.Short(b,i+1)
    }
    if len(a)!=10||len(b)!=10{return}
    for i,x:=range a{
        if i>=len(b)||b[i]!=x||x<257||x>260{return}
    }
    if a[5]!=259||b[9]!=260{return}
    a=leaf.Long(a,1)
    a=leaf.Long(a,5)
    if len(a)==16&&a[10]==257&&a[11]==257&&a[15]==261{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestAppendWriterText(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "strconv"
func Flag(b []byte,x bool)[]byte{return strconv.AppendBool(b,x)}
func Payload(b []byte,n int)[]byte{
	switch n {
	case 0:return append(b,"\x00\xffΣ"...)
	case 1:return append(b,0x01)
	default:return append(b,"`+strings.Repeat("x", 128)+`"...)
	}
}`)
	write(t, dir, "main.go", `package main
import("strconv";"example.org/check/leaf")
func main(){
	var b []byte
	b=strconv.AppendBool(b,false)
	b=leaf.Flag(b,true)
	b=leaf.Payload(b,0)
	b=leaf.Payload(b,1)
	s:=string(b)
	b=leaf.Payload(b,2)
	if s=="falsetrue\x00\xffΣ\x01" && len(b)==142 && b[14]=='x' && b[141]=='x' {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// A zero count must preserve nilness. A source resliced past len
// can publish up to its full capacity, including zero-filled bytes.
func TestAppendWriterBulk(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func write(b []byte,which int)[]byte{
    a:=make([]byte,2,6)
    a[1]=42
    switch which{
    case 0:return append(b,""...)
    case 1:return append(b,a[1:1]...)
    case 2:return append(b,a[:6]...)
    default:return append(b,a[1:]...)
    }
}
func main(){
    var b []byte
    b=write(b,0)
    if b!=nil{return}
    b=write(b,1)
    if b!=nil{return}
    b=write(b,2)
    b=write(b,3)
    if len(b)==7&&b[1]==42&&b[5]==0&&b[6]==42{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestAppendWriterReset(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		ok         bool
	}{
		{"zero", `b=b[:0];if len(b)==0{println("ok")}`, true},
		{"capacity", `b=b[:0];println(cap(b))`, false},
		{"past end", `b=b[:5];println(len(b))`, false},
		{"reveal", `b=b[:0];s:=b[:cap(b)];println(len(s))`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "unicode/utf8"
func main(){var b []byte;b=utf8.AppendRune(b,'π');`+tc.code+`}`)
			if tc.ok {
				checkProfiles(t, dir, "ok\n")
			} else {
				rejectProfiles(t, dir)
			}
		})
	}
}

const appendMethodLeaf = `package leaf
type Mask byte
func (m Mask) Put(dst []byte, v byte) []byte {
 if v==0{return append(dst,byte(m))}
 return append(dst,byte(m)^v,v)
}
func Pair(dst []byte, v byte) []byte {return Mask(10).Put(dst,v)}
`

func TestAppendMethod(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", appendMethodLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func mask()leaf.Mask{println("receiver");return 4}
func value()byte{println("value");return 10}
func main(){
 var b []byte
 b=leaf.Mask(4).Put(b,0)
 b=mask().Put(b,value())
 b=leaf.Pair(b,3)
 for _,v:=range b{println(v)}
}`)
	checkProfiles(t, dir, "receiver\nvalue\n4\n14\n10\n9\n3\n")
}

func TestRejectAppendMethod(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"saved", "f:=m.Put;b=f(b,2)"},
		{"address", "p:=&m;b=p.Put(b,2)"},
		{"defer", "defer m.Put(b,1)"},
		{"goroutine", "go m.Put(b,1)"},
		{"alias", "b=m.Put(b,0);v:=b[:];b=m.Put(b,2);println(v[0])"},
		{"different", "var a []byte;a=m.Put(b,0);println(len(a))"},
		{"discard", "m.Put(b,1)"},
		{"capacity", "b=m.Put(b,1);println(cap(b))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", appendMethodLeaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){var b []byte;m:=leaf.Mask(7);`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}
