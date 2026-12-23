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

const rangeLeaf = `package leaf
func Encode(n uint64,base int)string {
 if base<2||base>512 {panic("invalid base")}
 b:=make([]byte,1)
 b[0]=byte(n%uint64(base))
 return string(b)
}
`

func TestForwardInterval(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", rangeLeaf)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Relay(base int, n uint64) string{return leaf.Encode(n,base)}
func Narrow(base int, n uint64) string{
 if base<10||base>16{panic("invalid base")}
 return Relay(base,n)
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/mid"
func main(){
 x:=512
 a:=mid.Relay(x,577)
 b:=mid.Relay(2,3)
 c:=mid.Narrow(16,66)
 if a=="A" && b=="\x01" && c=="\x02" {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRejectInterval(t *testing.T) {
	for _, tc := range []struct{ name, extra, body, want string }{
		{"below", "", "println(leaf.Encode(7,1))", "cannot prove required integer"},
		{"above", "", "println(leaf.Encode(7,513))", "cannot prove required integer"},
		{"negative", "", "println(leaf.Encode(7,-1))", "cannot prove required integer"},
		{"zero", "", "var b int; println(leaf.Encode(7,b))", "cannot prove required integer"},
		{"changed", "", "b:=36;b=1;println(leaf.Encode(7,b))", "cannot prove required integer"},
		{"dynamic", "func use(b int){println(leaf.Encode(7,b))}", "use(3)", "cannot prove required integer"},
		{"weaker", `func use(b int)string{if b<1||b>36{panic("bad")};return leaf.Encode(7,b)}`, "println(use(3))", "cannot prove required integer"},
		{"indirect", "", "f:=leaf.Encode;fp:=&f;println((*fp)(7,2))", "ownership:"},
		{"deferred", "", "defer leaf.Encode(7,2)", "ownership:"},
		{"truncated", `func use(b int)string{if b<2||b>512{panic("bad")};v:=make([]byte,1);v[0]=7%byte(b);return string(v)}`, "println(leaf.Encode(7,2));println(use(256))", "panicdivide"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", rangeLeaf)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+tc.extra+"\nfunc main(){"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}

func TestIntervalRecord(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	write(t, dir, "leaf.go", rangeLeaf)
	write(t, dir, "use.go", "package use\nimport \"leaf\"\nfunc F()string{return leaf.Encode(43,2)}")
	write(t, dir, "cfg", "packagefile leaf=fixture.a\n")
	must(goTool, "tool", "compile", "-ownership", "-complete", "-pack", "-p", "leaf", "-o", "leaf.a", "leaf.go")
	data, err := os.ReadFile(filepath.Join(dir, "leaf.a"))
	if err != nil {
		t.Fatal(err)
	}
	head := summaryPrefix + "\x02\x07"
	proof := head + "\x01\x02\x80\x04\x00"
	if bytes.Count(data, []byte(proof)) != 1 {
		t.Fatal("missing unique interval")
	}
	for _, tc := range []struct{ name, tail, want string }{
		{"valid", "\x01\x02\x80\x04\x00", ""},
		{"missing formal", "\x02\x02\x80\x04\x00", "invalid integer parameter interval"},
		{"wrong type", "\x00\x02\x80\x04\x00", "result kind does not match signature"},
		{"zero", "\x01\x00\x80\x04\x00", "invalid integer parameter interval"},
		{"reversed", "\x01\x80\x04\x02\x00", "invalid integer parameter interval"},
		{"overlong", "\x01\x02\x88\x00\x00", "invalid integer parameter interval"},
		{"stronger", "\x01\x03\x80\x04\x00", "cannot prove required integer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "fixture.a", string(bytes.Replace(data, []byte(proof), []byte(head+tc.tail), 1)))
			out, err := run(goTool, "tool", "compile", "-complete", "-ownership", "-p", "use", "-importcfg", "cfg", "-o", "use.a", "use.go")
			if (err == nil) != (tc.want == "") || !strings.Contains(out, tc.want) {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}

func TestNonzeroDivisors(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Offset int16
func signed(d int)int{if 0==d{return 0};return 30/d}
func wide(d Offset)int64{if d!=0{return 17%int64(d)};return 0}
func positive(d uint64)uint64{if d==0{return 0};return 62/d}
func negative(d int)int{if d>=0{return 0};return 48/d}
func ok(d int)bool{return d==0 || 18/d==6}
func main(){
 if signed(-3)==-10 && signed(0)==0 && wide(-5)==2 && wide(0)==0 &&
 positive(2)==31 && positive(0)==0 && negative(-8)==-6 && negative(0)==0 &&
 ok(0) && ok(3) && !ok(1) {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRejectZeroDivisors(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"zero assignment", "switch {case d>0: case d==0:d=0; default:return 1};return 8/d"},
		{"missed case", "switch {case d>1: case d<0:d=1};return 8/d"},
		{"second write", "if d==0{d=2};d=0;return 8/d"},
		{"backedge", "for i:=range 2{if i==0 && d==0{d=3};_=8/d;d=0};return 0"},
		{"truncation", "if d==0{d=1};return int(8/int8(d))"},
		{"address", "if d==0{d=1};zero(&d);return 8/d"},
		{"wrong edge", "if d!=0{return 1};return 8/d"},
		{"joined", "if d!=0{_=8/d};return 8/d"},
		{"disjunction", "if d!=0 || d==0{return 8/d};return 0"},
		{"short circuit", "if d!=0 || 8/d==1{return 1};return 0"},
		{"reassigned", "if d==0{return 0};d--;return 8/d"},
		{"shadow", "if d==0{return 0};{d:=d-1;return 8/d}"},
		{"narrowed", "if d==0{return 0};return int(8%int8(d))"},
		{"indirect", "if d==0{return 0};zero(&d);return 8/d"},
		{"loop", "for i:=0;i<d;i++{if d==0{return 0}};return 8/d"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc zero(p *int){*p=0}\nfunc div(d int)int{"+tc.body+"}\nfunc main(){_=div(256)}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership", "-gcflags=all=-N -l"); err == nil || !strings.Contains(out, "panicdivide") {
				t.Fatalf("expected an unproved division: %v %s", err, out)
			}
		})
	}
}

func TestRangeCountProof(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"guarded", `if n>510{return};for i:=range n{text:=leaf.Encode(9,i+2);if len(text)!=1{return}}`, true},
		{"nested", `if n>511{return};for j:=range n{for i:=range j{text:=leaf.Encode(9,i+2);if len(text)!=1{return}}}`, true},
		{"array and slice", `if n>4{return};var a [4]int;s:=make([]int,4);for i:=range n{a[i]=i;s[i]=a[i];if s[i]!=i{return}};text:=leaf.Encode(9,2);if len(text)!=1{return}`, true},
		{"too many", `if n>512{return};for i:=range n{text:=leaf.Encode(9,i+2);if len(text)!=1{return}}`, false},
		{"changed key", `if n>8{return};for i:=range n{i=511;text:=leaf.Encode(9,i+2);if len(text)!=1{return}}`, false},
		{"body guard", `for i:=range n{n=8;if n>8{return};text:=leaf.Encode(9,i+2);if len(text)!=1{return}}`, false},
		{"prior count", `if n>8{return};n=512;for i:=range n{text:=leaf.Encode(9,i+2);if len(text)!=1{return}}`, false},
		{"outer key", `if n>8{return};var i int;for i=range n{};i=511;text:=leaf.Encode(9,i+2);if len(text)!=1{return}`, false},
		{"unbounded", `for i:=range n{text:=leaf.Encode(9,i+2);if len(text)!=1{return}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", rangeLeaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
//go:noinline
func size()int{return 4}
func main(){n:=size();`+tc.body+`;println("ok")}`)
			if tc.valid {
				checkProfiles(t, dir, "ok\n")
				return
			}
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "cannot prove required integer") {
					t.Fatalf("expected range rejection %v: %v %s", flags, err, out)
				}
			}
		})
	}
}

// Unsigned comparisons supply the lower bound implicitly. Include values
// outside int64 and both sides of each upper bound.
func TestUnsignedIndex(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
var table=[...]int{2,3,5,7}
func read(i uint64)int{
    if i>=4 || table[i]==2{return -1}
    return table[i]
}
func narrow(i uint16)int{
    if uint64(i)<=3{return table[i]}
    return -1
}
func update(i uint)int{
    var seen [4]bool
    if 4<=i{return -1}
    seen[i]=true
    if seen[i]{return table[i]}
    return -2
}
func main(){
    if read(0)==-1 && read(1)==3 && read(3)==7 && read(4)==-1 && read(1<<63)==-1 &&
        read(^uint64(0))==-1 && narrow(3)==7 && narrow(65535)==-1 &&
        update(2)==5 && update(4)==-1 && update(^uint(0))==-1 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestUnsignedIndexReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"narrow", "if uint8(i)<4{return table[i]}"},
		{"signed", "if int64(i)<4{return table[i]}"},
		{"upper", "if i<=4{return table[i]}"},
		{"lower", "if i>=1{return table[i]}"},
		{"offset", "if i<4{return table[i+1]}"},
		{"negated", "if !(i<4){return table[i]}"},
		{"reassigned", "if i<4{i+=4;return table[i]}"},
		{"init", "if i<4{if i=4;i>0{return table[i]}}"},
		{"next_iteration", "for i<4{i++;return table[i]}"},
		{"overflow", "if i+1<=4{return table[i]}"},
		{"large", "if i<1<<63{return table[i]}"},
		{"join", "if i<4 && i!=2{return 0};return table[i]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
var table=[...]int{2,3,5,7}
//go:noinline
func read(i uint64)int{`+tc.body+`;return -1}
func main(){println(read(^uint64(0)))}
`)
			rejectProfiles(t, dir)
		})
	}
}
