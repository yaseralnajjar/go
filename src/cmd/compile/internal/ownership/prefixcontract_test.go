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

func TestPrefixByteOrder(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "app")
	for _, args := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		flags := append([]string{"build", "-o", exe}, args...)
		if out, err := testenv.Command(t, testenv.GoToolPath(t), append(flags, "cmd/compile/internal/ownership/testdata/prefix")...).CombinedOutput(); err != nil {
			t.Fatalf("build %v: %v %s", args, err, out)
		}
		if out, err := testenv.Command(t, exe).CombinedOutput(); err != nil || string(out) != "pass\n" {
			t.Fatalf("run %v: %v %q", args, err, out)
		}
	}
}

const prefixLeaf = `package leaf
//go:noinline
func Word(b []byte)uint16{
 _=b[1]
 return uint16(b[0])<<8|uint16(b[1])
}
//go:noinline
func Put(b []byte, v uint16){
 _=b[1]
 b[0]=byte(v>>8)
 b[1]=byte(v)
}
`

func TestPrefixContract(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", prefixLeaf)
	write(t, dir, "middle/m.go", `package middle
import "example.org/check/leaf"
func Load(b []byte)uint16{_=b[1];return leaf.Word(b)}
func Safe(b []byte)uint16{if len(b)<2{return 0};return leaf.Word(b)}`)
	write(t, dir, "main.go", `package main
import "example.org/check/middle"
import "example.org/check/leaf"
func main(){
 b:=make([]byte,4)
 leaf.Put(b[2:],42)
 if middle.Load(b[2:])==42&&middle.Safe(b[:1])==0&&middle.Safe(b[2:])==42&&leaf.Word([]byte{0,42})==42{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestPrefixContractReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"nil", "_=leaf.Word(nil)"},
		{"short literal", "_=leaf.Word([]byte{1})"},
		{"capacity", "b:=make([]byte,1,4);leaf.Put(b,42)"},
		{"resliced", "b:=make([]byte,2);b=b[:1];_=leaf.Word(b)"},
		{"shifted", "b:=make([]byte,2);_=leaf.Word(b[1:])"},
		{"conditional", "var b []byte;if ok {b=append(b,1,2)};_=leaf.Word(b)"},
		{"unrelated", "b:=make([]byte,2);var a []byte;if len(b)>=2{_=leaf.Word(a)}"},
		{"shortening loop", "b:=make([]byte,2);for range 2{_=leaf.Word(b);b=b[:1]}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", prefixLeaf)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\nfunc run(ok bool){"+tc.body+"}\nfunc main(){run(false)}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "cannot prove required slice length") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want length rejection: %v %s", err, out)
			}
		})
	}
}

func TestPrefixArchive(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	write(t, dir, "leaf.go", prefixLeaf)
	write(t, dir, "use.go", "package use\nimport \"leaf\"\nfunc Load()uint16{return leaf.Word([]byte{12,34})}")
	write(t, dir, "cfg", "packagefile leaf=fixture.a\n")
	must(goTool, "tool", "compile", "-ownership", "-complete", "-pack", "-p", "leaf", "-o", "leaf.a", "leaf.go")
	archive, err := os.ReadFile(filepath.Join(dir, "leaf.a"))
	if err != nil {
		t.Fatal(err)
	}
	const proof = summaryPrefix + "\x01\x04\x02\x00\x01"
	if bytes.Count(archive, []byte(proof)) != 1 {
		t.Fatal("missing unique minimum length record")
	}
	for _, tc := range []struct{ name, wire, want string }{
		{"valid", proof, ""},
		{"unknown order", summaryPrefix + "\x01\x04\x02\x03\x01", "invalid word order"},
		{"wrong width", summaryPrefix + "\x01\x04\x04\x02\x01", "result kind does not match signature"},
		{"writable", summaryPrefix + "\x01\x04\x02\x01\x00", "result kind does not match signature"},
		{"longer", summaryPrefix + "\x01\x04\x03\x00\x01", "cannot prove required slice length"},
		{"zero", summaryPrefix + "\x01\x04\x00\x00\x01", "invalid minimum slice length"},
		{"overlong", summaryPrefix + "\x01\x04\x82\x00\x00", "invalid minimum slice length"},
		{"old version", "GoOB\x14\x01\x04\x02\x00\x01", "missing ownership summary"},
		{"missing length", summaryPrefix + "\x01\x00\x02\x00\x01", "invalid bitmap length"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "fixture.a", string(bytes.Replace(archive, []byte(proof), []byte(tc.wire), 1)))
			out, err := run(goTool, "tool", "compile", "-complete", "-ownership", "-p", "use", "-importcfg", "cfg", "-o", "use.a", "use.go")
			if (err == nil) != (tc.want == "") || !strings.Contains(out, tc.want) {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}

const prefixMethods = `package leaf
type order struct{}
var Order order
func (order) Word(b []byte)uint16{
 _=b[1]
 return uint16(b[0])<<8|uint16(b[1])
}
func (order) Put(b []byte,n uint16){
 _=b[1]
 b[0]=byte(n>>8);b[1]=byte(n)
}
func (order) Arbitrary(b []byte)int{return len(b)}
`

func TestPrefixMethod(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", prefixMethods)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 b:=make([]byte,2)
 leaf.Order.Put(b,0x1234)
 if leaf.Order.Arbitrary(nil)==0&&leaf.Order.Word(b)==0x1234&&leaf.Order.Word([]byte{0,42})==42{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}
func TestPrefixMethodReject(t *testing.T) {
	for _, tc := range []struct{ name, stmt string }{
		{"short", "_=leaf.Order.Word([]byte{1})"},
		{"wrong argument", "leaf.Order.Put(nil,65535)"},
		{"alias", "p:=&leaf.Order;_=p.Word([]byte{0,1})"},
		{"function value", "f:=leaf.Order.Word;_=f(nil)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", prefixMethods)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\nfunc main(){"+tc.stmt+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

const ownerDecoder = prefixLeaf + `
type Header struct{Start,End uint16}
//go:noinline
func Decode(b []byte)*Header{
	return &Header{End:Word(b[4:]),Start:Word(b)}
}
`

func TestPrefixOwner(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", ownerDecoder)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Load(b []byte)*leaf.Header{return leaf.Decode(b[1:])}
func Pair(b []byte)*[2]uint16{return &[2]uint16{leaf.Word(b[3:]),leaf.Word(b)}}
func Guard(b []byte)*leaf.Header{
	if len(b)<6{return &leaf.Header{}}
	return leaf.Decode(b)
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/mid"
func main(){
	b:=[]byte{0,0,42,0,0,0,9}
	p:=mid.Load(b)
	q:=mid.Pair(b[2:])
	b[6]=17
	if p.Start!=42||p.End!=9||q[0]!=9||q[1]!=10752{return}
	r:=mid.Guard(b[:3])
	if r.Start==0&&r.End==0{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestPrefixOwnerReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"short", `p:=leaf.Decode([]byte{1,2,3,4,5});_=p.End`},
		{"capacity", `b:=make([]byte,5,8);p:=leaf.Decode(b);_=p.End`},
		{"suffix", `b:=make([]byte,6);p:=leaf.Decode(b[1:]);_=p.End`},
		{"indirect", `f:=leaf.Decode;p:=f([]byte{1,2,3,4,5});_=p.End`},
		{"moved", `b:=make([]byte,6);p:=leaf.Decode(b);c:=make(chan *leaf.Header,1);c<-p;_=p.End`},
		{"replacement", `b:=make([]byte,6);p:=leaf.Decode(b);q:=p;p=leaf.Decode(b[1:]);_=q.End`},
		{"forwarded", `b:=make([]byte,6);p:=decode(b);_=p.End`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", ownerDecoder)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func decode(b []byte)*leaf.Header{return leaf.Decode(b[1:])}
func main(){`+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestPrefixOwnerArchive(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	write(t, dir, "leaf.go", ownerDecoder)
	write(t, dir, "use.go", `package use
import "leaf"
func Read()uint16{p:=leaf.Decode([]byte{0,1,2,3,4,5});return p.End}`)
	write(t, dir, "cfg", "packagefile leaf=fixture.a\n")
	must(goTool, "tool", "compile", "-ownership", "-complete", "-pack", "-p", "leaf", "-o", "leaf.a", "leaf.go")
	data, err := os.ReadFile(filepath.Join(dir, "leaf.a"))
	if err != nil {
		t.Fatal(err)
	}
	const proof = summaryPrefix + "\x01\x11\x06\x00\x01"
	if bytes.Count(data, []byte(proof)) != 1 {
		t.Fatal("missing unique owner prefix")
	}
	for _, tc := range []struct{ name, wire, want string }{
		{"valid", proof, ""},
		{"scalar result", summaryPrefix + "\x01\x04\x06\x00\x01", "result kind does not match signature"},
		{"word order", summaryPrefix + "\x01\x11\x06\x01\x01", "invalid word order"},
		{"zero", summaryPrefix + "\x01\x11\x00\x00\x01", "invalid minimum slice length"},
		{"overlong", summaryPrefix + "\x01\x11\x86\x00\x01", "invalid minimum slice length"},
		{"longer", summaryPrefix + "\x01\x11\x07\x00\x01", "cannot prove required slice length"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "fixture.a", string(bytes.Replace(data, []byte(proof), []byte(tc.wire), 1)))
			out, err := run(goTool, "tool", "compile", "-ownership", "-complete", "-p", "use", "-importcfg", "cfg", "-o", "use.a", "use.go")
			if (err == nil) != (tc.want == "") || !strings.Contains(out, tc.want) {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}

const forwardWriter = `package forward
import (
 "encoding/binary"
 "example.org/check/leaf"
)
//go:noinline
func Put(b []byte,v uint16){put(b,v)}
func put(b []byte,v uint16){leaf.Put(b,v)}
func Short(b []byte,v uint16){if len(b)>=2{Put(b,v)}}
func Wide(b []byte,v uint64){binary.LittleEndian.PutUint64(b,v)}
func Both(b []byte,v uint16){
 if v==0{b[0]=0}else{Put(b,v)}
}
`

func TestPrefixWriterForward(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", prefixLeaf)
	write(t, dir, "forward/f.go", forwardWriter)
	write(t, dir, "main.go", `package main
import "example.org/check/forward"
func main(){
 b:=make([]byte,12)
 forward.Wide(b[2:],0x0201)
 forward.Both(b[10:],0x0304)
 forward.Put(b,0x0506)
 forward.Short(b[:1],0)
 if b[0]==5 && b[1]==6 && b[2]==1 && b[3]==2 && b[10]==3 && b[11]==4 {println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestPrefixWriterForwardReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"short", "forward.Put(b[:1],1)"},
		{"method", "forward.Wide(b[1:],2)"},
		{"max", "forward.Both(b[7:],3)"},
		{"shrunk", "b=b[:1];forward.Put(b,4)"},
		{"nil", "_=b;forward.Put(nil,5)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", prefixLeaf)
			write(t, dir, "forward/f.go", forwardWriter)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/forward\"\nfunc main(){b:=make([]byte,8);"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "main.go:") || !strings.Contains(out, "cannot prove required slice length") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want caller length rejection: %v %s", err, out)
			}
		})
	}
}

func TestPrefixWriterRecover(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", prefixLeaf)
	write(t, dir, "forward/f.go", forwardWriter+`
func Guard(b []byte,v uint16){
 b[0]=0
 if len(b)>=2{Put(b,v)}
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/forward"
func run(b []byte)(failed bool){
 defer func(){if recover()!=nil{failed=true}}()
 forward.Guard(b,0x0102)
 return false
}
func main(){
 b:=make([]byte,2)
 b[0]=7
 if !run(b[:0])||b[0]!=7{return}
 if run(b[:1])||b[0]!=0{return}
 if !run(b)&&b[0]==1&&b[1]==2{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}
