// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

// Enumerate length-four histories. The operations distinguish absent,
// present with zero, overwrite, read-modify-write and deletion. Each
// prefix contributes its two values, presence bits and length.
func TestBoolMapHistories(t *testing.T) {
	dir := setup(t)
	var digest uint32
	for sequence := range 6561 { // 9^4
		type slot struct{ value, present int }
		var slots [2]slot
		n := sequence
		for step := range 4 {
			op := n % 9
			n /= 9
			s := &slots[op%2]
			switch op / 2 {
			case 0:
				*s = slot{0, 1}
			case 1:
				*s = slot{step + 3, 1}
			case 2:
				s.value++
				s.present = 1
			case 3:
				*s = slot{}
			case 4:
				slots = [2]slot{}
			}
			left, right := slots[0], slots[1]
			value := left.value + 8*right.value + 64*left.present + 128*right.present + 256*(left.present+right.present)
			digest = digest*16777619 + uint32(value)
		}
	}
	src := `package main
type Key bool
type Value int16
func main(){
	var digest uint32
	for n:=range 6561 {
		m:=make(map[Key]Value)
		for step:=range 4 {
			op:=n%9;n/=9;k:=Key(op%2!=0)
			if op<2 {m[k]=0} else if op<4 {m[k]=Value(step+3)} else if op<6 {m[k]++} else if op<8 {delete(m,k)} else {clear(m)}
			left,l:=m[false];right,r:=m[true]
			v:=int(left)+8*int(right)+256*len(m)
			if l{v+=64};if r{v+=128}
			digest=16777619*digest+uint32(v)
		}
	}
	if digest==WANT{println("pass")}
}`
	write(t, dir, "main.go", strings.Replace(src, "WANT", fmt.Sprint(digest), 1))
	compareOutputs(t, dir, "pass\n")
	mustTool := testenv.Command(t, testenv.GoToolPath(t), "tool", "nm", filepath.Join(dir, "app"))
	out, err := mustTool.CombinedOutput()
	if err != nil {
		t.Fatalf("nm: %v\n%s", err, out)
	}
	for _, sym := range []string{" T runtime.makemap", " T runtime.mapaccess", " T runtime.mapassign", " T internal/runtime/maps.", " T runtime.mallocgc", " T runtime.ownershipAlloc"} {
		if strings.Contains(string(out), sym) {
			t.Fatalf("unexpected map or allocation routine %s", sym)
		}
	}
}

func TestBoolMapEvaluation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
//go:noinline
func Flip(p *bool)int{*p=!*p;return 7}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type Bits map[bool]bool
func save(p *int,n int){*p=n}
func deferred()(out int){m:=make(map[bool]int);m[true]=3;defer save(&out,m[true]);m[true]=4;return 0}
func main(){
	m:=make(map[bool]int);b:=false
	m[b]=leaf.Flip(&b)
	if m[true]!=7{return}
	clear(m);b=false;m[!b]=leaf.Flip(&b)
	if m[true]!=7{return}
	m[false]=m[!b]+1
	if m[false]!=1 || len(m)!=2{return}
	t:=make(Bits,0)
	t[false]=false
	b,ok:=t[b];if ok || b{return}
	b,ok=t[b];if !ok || b{return}
	if a,ok:=t[true];ok || a{return}
	if false && leaf.Flip(&b)==7{return}
	if false && t[leaf.Flip(&b)==7]{return}
	if b || deferred()!=3{return}
	if true {m:=make(map[bool]int);m[true]=9;if m[true]!=9{return}}
	if m[true]==7{println("pass")}
}`)
	compareOutputs(t, dir, "pass\n")
}

func TestBoolMapCompoundAndBlankResults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type B bool
type U uint8
func toggle(p *B) B {*p=!*p;return *p}
func main(){
 m:=make(map[B]U)
 n:=make(map[B]B)
 var k B
 m[toggle(&k)]--
 if m[true]!=255 || !k{return}
 m[k] /= 3
 m[k] %= 10
 if m[true]!=5{return}
 m[n[k]]=m[k]
 n[n[k]]=true
 _,ok:=n[k]
 if ok{return}
 var v B;v,_=n[!k]
 if !v{return}
 var b B
 b,b=n[b]
 if !b{return}
 m[n[k]] <<= 1
 if m[false]!=10{return}
 delete(m,n[k])
 if _,ok:=m[false];ok{return}
 for i:=range 4{
  if a:=make(map[B]uint8); i&1==1 {a[k]--;if a[k]!=255{return}} else if len(a)!=0{return}
 }
 println("ok")
}
`)
	compareOutputs(t, dir, "ok\n")
}

func TestBoolMapFunctionBoundaries(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Parity[T ~int](input T) int {
	i:=int(input)
	m:=make(map[bool]int)
	m[i&1!=0]=i
	m[i&1==0]++
	return m[true]+8*m[false]+64*len(m)
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func local[T ~int](i T) int {
	m:=make(map[bool]int)
	m[i>2]=int(i)
	delete(m,i>5)
	return len(m)
}
func mixed(i int) int {
	m:=make(map[bool]int)
	m[true]=local(i)
	return m[true]+leaf.Parity(i)
}
func main(){
	v:=0
	func(){m:=make(map[bool]int);m[true]=7;var ok bool;v,ok=m[true];if !ok{v=0}}()
	if v==7 && local(3)==1 && local(9)==0 && mixed(3)==140 && leaf.Parity(2)==145{println("pass")}
}
`)
	compareOutputs(t, dir, "pass\n")
}

func TestBoolMapLoopOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func show(v int,ok bool){if ok && v==2{println("hit")}else{println("miss")}}
func main(){
	m:=make(map[bool]int)
	m[true]=len(m)
	m[false]+=len(m)
	if m[true]!=0 || m[false]!=1{return}
	i:=0
	for ;m[i>1]<6;m[i>1]++{i++}
	if i!=7 || m[true]!=6 || m[false]!=2{return}
	for j:=range 6 {
		s:=make(map[bool]int)
		if j%2==0{s[true]=j+1;continue}
		if len(s)!=0 || s[true]!=0{return}
	}
	for j:=range 4{
		s:=make(map[bool]int)
		s[j%2==0]=j
		v,ok:=s[true]
		defer show(v,ok)
	}
}`)
	compareOutputs(t, dir, "miss\nhit\nmiss\nmiss\n")
}

func TestBoolMapIntegerWidths(t *testing.T) {
	dir := setup(t)
	var src, calls strings.Builder
	src.WriteString("package main\n")
	for _, typ := range strings.Fields("int int8 int16 int32 int64 uint uint8 uint16 uint32 uint64 uintptr") {
		fmt.Fprintf(&src, `func check%s(k bool) bool {
			m:=make(map[bool]%s)
			m[k]--
			m[k]+=2
			v,ok:=m[k]
			return ok && v==1 && len(m)==1 && m[!k]==0
		}
`, typ, typ)
		fmt.Fprintf(&calls, "if !check%s(false) || !check%s(true){return}\n", typ, typ)
	}
	write(t, dir, "main.go", src.String()+"func main(){"+calls.String()+"println(\"pass\")}\n")
	compareOutputs(t, dir, "pass\n")
	if out, err := build(t, dir, "-ownership", "-gcflags=-N"); err != nil {
		t.Fatalf("unoptimized build: %v\n%s", err, out)
	}
	if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "pass\n" {
		t.Fatalf("unoptimized run: %v %q", err, out)
	}
}

func TestBoolMapBorrowedKey(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func key()*bool{return new(bool)}
func increment(p *bool)int{*p=true;return 1}
func main(){
	p:=key()
	m:=make(map[bool]int)
	m[*p]=increment(p)
	m[*p]+=increment(p)
	if m[*p]+increment(p)==3 && m[false]==0 && len(m)==1{println("pass")}
}`)
	compareOutputs(t, dir, "pass\n")
}

func TestBoolMapDeferredRead(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func main(){
	m:=make(map[bool]int)
	m[true]=1
	defer func(){println(m[true])}()
	m[true]=3
}`)
	checkProfiles(t, dir, "3\n")
}

func TestBoolMapRejections(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct{ name, code, diagnostic string }{
		{"nil", "func main(){var m map[bool]int;m[true]=1}", "cannot store into a nil map"},
		{"copy", "func main(){m:=make(map[bool]int);n:=m;n=m;_=len(n)}", "map requires a fresh local make"},
		{"reinitialize", "func main(){m:=make(map[bool]int);m=make(map[bool]int);_=len(m)}", "map requires a fresh local make"},
		{"capture", "func main(){m:=make(map[bool]int);func(){m[true]=1}()}", "unsupported closure capture"},
		{"parameter_body", "func f(m map[bool]int)int{for range m{m[true]=1};return len(m)};func main(){}", "map mutation during iteration"},
		{"blank_capture", "func main(){m:=make(map[bool]int);m[true]=1;func(){_=m}()}", "unsupported closure capture"},
		{"deferred_capture", "func main(){m:=make(map[bool]int);m[true]=1;defer func(){m=nil}()}", "unsupported closure capture"},
		{"deferred_blank_copy", "func main(){m:=make(map[bool]int);m[true]=1;defer func(){_=m}()}", "expected a scalar value"},
		{"blank_copy", "func main(){m:=make(map[bool]int);_=m}", "expected a scalar value"},
		{"param", "func f(m map[bool]int){clear(m)};func main(){m:=make(map[bool]int);for range m{f(m)}}", "overlapping exclusive borrows"},
		{"return", "func f() map[bool]int{m:=make(map[bool]int);return m};func main(){}", "unsupported parameter or result type"},
		{"range", "func main(){m:=make(map[bool]int);for k:=range m{m[k]++}}", "map mutation during iteration"},
		{"replace literal", "func main(){m:=make(map[bool]int);m=map[bool]int{true:1};_=len(m)}", "map requires a fresh local make"},
		{"nil payload", "func main(){m:=make(map[bool]*int);k:=true;m[k]=nil}", "owned entry requires"},
		{"key", "func main(){m:=make(map[float64]int);m[0]=1}", "unsupported local type"},
		{"parallel_target", "func main(){m:=make(map[bool]int);m[true],m[false]=1,2}", "unsupported statement AS2"},
		{"read_target", "func main(){m:=make(map[bool]int);var ok bool;m[true],ok=m[false];_=ok}", "unsupported statement AS2"},
		{"range_target", "func main(){m:=make(map[bool]int);var a [2]int;for _,m[true]=range a{}}", "unsupported storage location INDEXMAP"},
		{"address", "func main(){m:=make(map[bool]int);p:=&m;_=len(*p)}", "map requires a fresh local make"},
		{"deferred_delete", "func main(){m:=make(map[bool]int);defer delete(m,true)}", "unsupported deferred call"},
		{"moved_key", "func main(){p:=new(bool);q:=p;c:=make(chan *bool,1);c<-q;m:=make(map[bool]int);m[*p]=1}", "expected a live owner or borrowed parameter"},
		{"moved_value", "func main(){p:=new(int);q:=p;c:=make(chan *int,1);c<-q;m:=make(map[bool]int);m[true]=*p}", "expected a live owner or borrowed parameter"},
		{"moved_delete_key", "func main(){p:=new(bool);q:=p;c:=make(chan *bool,1);c<-q;m:=make(map[bool]int);delete(m,*p)}", "expected a live owner or borrowed parameter"},
		{"moved_read_key", "func main(){p:=new(bool);q:=p;c:=make(chan *bool,1);c<-q;m:=make(map[bool]int);_=m[*p]}", "expected a live owner or borrowed parameter"},
		{"moved_commaok_key", "func main(){p:=new(bool);q:=p;c:=make(chan *bool,1);c<-q;m:=make(map[bool]int);_,ok:=m[*p];_=ok}", "expected a live owner or borrowed parameter"},
		{"moved_inc_key", "func main(){p:=new(bool);q:=p;c:=make(chan *bool,1);c<-q;m:=make(map[bool]int);m[*p]++}", "expected a live owner or borrowed parameter"},
		{"moved_op_value", "func main(){p:=new(int);q:=p;c:=make(chan *int,1);c<-q;m:=make(map[bool]int);m[true]+=*p}", "expected a live owner or borrowed parameter"},
		{"moved_cond_key", "func main(){p:=new(bool);q:=p;c:=make(chan *bool,1);c<-q;m:=make(map[bool]int);for m[*p]<0{}}", "expected a live owner or borrowed parameter"},
		{"nil_compare", "func main(){m:=make(map[bool]int);m=nil;if m==nil{return}}", "map requires a fresh local make"},
		{"moved_hint", "func main(){p:=new(int);q:=p;c:=make(chan *int,1);c<-q;m:=make(map[bool]int,*p);_=len(m)}", "expected a live owner or borrowed parameter"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", "package main\n"+tc.code)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary fixture: %v\n%s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership: "+tc.diagnostic) {
				t.Fatalf("expected %q: %v\n%s", tc.diagnostic, err, out)
			}
		})
	}
}
