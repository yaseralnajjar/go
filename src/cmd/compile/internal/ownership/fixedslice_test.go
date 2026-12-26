// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"fmt"
	"internal/exportdata"
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fixedLeaf = `package leaf

type Word uint16

// Keep physical storage for the release trace tests.
//go:noinline
func New() []Word { return make([]Word, 7, 8201) }

//go:noinline
func Spare() []byte { return make([]byte, 0, 8193) }
func Sum(s []Word) Word {
	var n Word
	for _, v := range s { n += v }
	return n
}
`

const fixedMain = `package main
import "example.org/check/leaf"

func work(stage int) int {
	if stage < 0 { return -1 }
	s := leaf.New()
	if len(s) != 7 || cap(s) != 8201 || leaf.Sum(s) != 0 { return 9 }
	if stage == 0 { return 0 }
	t := leaf.Spare()
	if len(t) != 0 || cap(t) != 8193 || t == nil { return 9 }
	return stage
}
func main() {
	if work(-1) == -1 && work(0) == 0 && work(1) == 1 { println("pass") }
}
`

func TestFixedSliceResults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/factory.go", fixedLeaf)
	write(t, dir, "main.go", fixedMain)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if msg, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, msg)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil || string(out) != "pass\n" {
			t.Fatalf("run %v: %v, %q", flags, err, out)
		}
	}
}

func TestImportedSliceFactoryParameters(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Sized(n int) []byte {return make([]byte,0,64)}
func Many(a,b,c,d,e,f,g,h int, last bool) []int {return make([]int,1,4)}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func inc(n *int)int{*n++;return *n}
func main(){
	n:=0
	s:=leaf.Sized(inc(&n))
	t:=leaf.Many(1,2,3,4,5,6,7,inc(&n),true)
	if n==2 && len(s)==0 && cap(s)==64 && len(t)==1 && cap(t)==4 {println("pass")}
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if msg, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, msg)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "pass\n" {
			t.Fatalf("run %v: %v, %q", flags, err, out)
		}
	}
}

func TestFixedSliceOperands(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/factory.go", fixedLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(skip bool)bool{
    _=false && len(leaf.New())>0
    n:=leaf.Sum(leaf.New())+1
    return n==1 && (skip || len(leaf.New())==7)
}
func main(){if run(false)&&run(true){println("pass")}}`)
	checkProfiles(t, dir, "pass\n")
}

func TestDirectSliceReturns(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/factory.go", fixedLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func forward()[]leaf.Word {return leaf.New()}
func empty()[]byte{return make([]byte,0)}
func zeros(s []byte)[]byte {return allocate(s)}
func allocate(s []byte)[]byte {println("allocate");return make([]byte,len(s))}
func main(){
	a:=forward()
	b:=empty()
	src:=[]byte{1,2,3}
	c:=zeros(src)
	if len(a)==7&&b!=nil&&len(b)==0&&len(c)==3&&c[2]==0{println("pass")}
}`)
	checkProfiles(t, dir, "allocate\npass\n")
}

func TestFixedSliceRejections(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/factory.go", fixedLeaf)
	for _, tc := range []struct{ name, decl, body, want string }{
		{"nestedArgument", "", "_=leaf.Sum(leaf.New()[1:])+1", "expected a borrow"},
		{"rangeCall", "", "for range leaf.New(){}", "expected a borrow"},
		{"spawnFactory", "", "go leaf.New()", "goroutine"},
		{"indirect", "", "f:=leaf.New;fp:=&f;s:=(*fp)();_=len(s)", "unsupported local type"},
		{"backedgeHost", "", "s:=leaf.New();L:if len(s)==0{goto L}", "local declaration"},
		{"method", "type V int;func (V) F()[]byte{return make([]byte,1)}", "", "unsupported function declaration"},
		{"nonconstant", "func C()int{return 1};func F()[]byte{return make([]byte,C())}", "", "cannot return a slice borrow"},
		{"pointerElement", "func F()[]*int{return make([]*int,1)}", "", "unsupported parameter or result type"},
		{"barePost", "", "for i:=0;i<1;leaf.New(){i++}", "defining local assignment"},
		{"deferred", "", "defer leaf.New()", "defining local assignment"},
		{"blankPost", "", "for i:=0;i<1;_=leaf.New(){i++}", "expected a scalar"},
		{"conditionalTemporary", "", "_=false && len(leaf.New()[1:])>0", "expected a borrow"},
		{"borrow", "func F(s []byte,i int)[]byte{return s[i:]}", "", "cannot return a slice borrow"},
		{"unproved clip", "func F(s []byte,i int)[]byte{return s[i:1:1]}", "", "cannot return a slice borrow"},
		{"namedSlice", "type S []byte;func F()S{return make(S,1)}", "", "cannot return a slice borrow"},
		{"namedResult", "func F()(s []byte){return make([]byte,1)}", "", "cannot return a slice borrow"},
		{"parameter", "func F(n *int,b []byte)[]byte{if *n==0{return b};return make([]byte,1)}", "", "cannot return a slice borrow"},
		{"tooLarge", "func F()[]uint64{return make([]uint64,1<<46)}", "", "cannot return a slice borrow"},
		{"element", "func F()[]struct{}{return make([]struct{},2)}", "", "cannot return a slice borrow"},
		{"deferElement", "func note(p *leaf.Word){*p++}", "s:=leaf.New();defer note(&s[0])", "local declaration"},
		{"deferInBlock", "func note(s []leaf.Word){}", "if true{s:=leaf.New();defer note(s);_=len(s)}", "outlive"},
		{"stale view", "", "s:=leaf.New();v:=s[:];s=leaf.New();_=len(v)", "slice view used outside its backing allocation lifetime"},
		{"appendDuringRange", "", "s:=leaf.New();for range s {s=append(s,1)}", "cannot grow a slice borrowed by range"},
		{"mutateHeader", "func reset(p *[]leaf.Word){ *p=nil }", "s:=leaf.New();reset(&s)", "fixed slice result requires a local declaration"},
		{"closure", "", "s:=leaf.New();func(){_=len(s)}()", "local declaration"},
		{"global", "var s=leaf.New()", "_=len(s)", "package variable s of type []leaf.Word"},
		{"worker interior send", "func worker(ch chan *leaf.Word){s:=leaf.New();ch<-&s[0]}", "c:=make(chan *leaf.Word);go worker(c);_= <-c", "local declaration"},
		{"genericFactory", "func F[T ~int]()[]T{return make([]T,2)}", "s:=F[int]();_=cap(s)", "cannot observe a capacity"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\ntype word = leaf.Word\n"+tc.decl+"\nfunc main(){"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v\n%s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				out, err := build(t, dir, flags...)
				matched := false
				for line := range strings.Lines(out) {
					pos, message, ok := strings.Cut(line, ": ownership: ")
					if ok && strings.Contains(pos, "main.go:") && strings.Contains(message, tc.want) {
						matched = true
						break
					}
				}
				if err == nil || !matched || strings.Contains(out, "internal compiler error") {
					t.Fatalf("%v: want %q, got %v\n%s", flags, tc.want, err, out)
				}
			}
		})
	}
}

func TestFixedSliceSummary(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	write(t, dir, "leaf.go", "package leaf\nfunc F()[]uint16{return make([]uint16,1,9)}")
	write(t, dir, "caller.go", "package caller\nimport \"leaf\"\nfunc F()int{s:=leaf.F();return cap(s)}")
	write(t, dir, "importcfg", "packagefile leaf=leaf.a\n")
	must(goTool, "tool", "compile", "-complete", "-ownership", "-p", "leaf", "-o", "leaf.a", "leaf.go")
	obj, err := os.ReadFile(filepath.Join(dir, "leaf.a"))
	if err != nil {
		t.Fatal(err)
	}
	want := []byte(summaryPrefix + "\x00\x02\x09\x02\x01")
	if bytes.Count(obj, want) != 1 {
		t.Fatal("missing unique fixed slice summary")
	}
	args := []string{"tool", "compile", "-complete", "-ownership", "-p", "caller", "-importcfg", "importcfg", "-o", "caller.o", "caller.go"}
	must(goTool, args...)
	if err := os.Remove(filepath.Join(dir, "caller.o")); err != nil {
		t.Fatal(err)
	}
	changed := bytes.Clone(want)
	changed[len(changed)-3] = 8
	write(t, dir, "leaf.a", string(bytes.Replace(obj, want, changed, 1)))
	if msg, err := run(goTool, args...); err == nil || !strings.Contains(msg, "export data fingerprint mismatch") {
		t.Fatalf("changed allocation size: %v, %s", err, msg)
	}
	if _, err := os.Stat(filepath.Join(dir, "caller.o")); !os.IsNotExist(err) {
		t.Fatalf("changed capacity produced an object: %v", err)
	}
	for _, tc := range []struct{ record, diagnostic string }{
		{summaryPrefix + "\x00\x02\x09\x02\x0a", "invalid slice length"},
		{summaryPrefix + "\x00\x02\x09\x02\x80", "invalid slice length"},
		{"GoOB\x02\x00\x02\x09\x02\x01", "no fixed slice certificate for leaf.F"},
		{summaryPrefix + "\x00\x01\x09\x02\x01", "invalid bitmap length"},
		{summaryPrefix + "\x00\x02\x00\x02\x01", "invalid slice allocation size"},
		{summaryPrefix + "\x00\x02\x09\x01\x01", "result kind does not match signature"},
		{summaryPrefix + "\x00\x02\x09\x00\x01", "invalid slice allocation size"},
		{summaryPrefix + "\x00\x02\x09\x03\x01", "result kind does not match signature"},
		{summaryPrefix + "\x00\x02\x89\x00\x01", "invalid slice capacity"},
	} {
		modified := bytes.Replace(obj, want, []byte(tc.record), 1)
		refreshExportFingerprint(t, modified)
		write(t, dir, "leaf.a", string(modified))
		msg, err := run(goTool, args...)
		if err == nil || !strings.Contains(msg, tc.diagnostic) || strings.Contains(msg, "fingerprint mismatch") {
			t.Fatalf("%x: want %q, got %v, %s", tc.record, tc.diagnostic, err, msg)
		}
		if _, err := os.Stat(filepath.Join(dir, "caller.o")); !os.IsNotExist(err) {
			t.Fatalf("%x produced an object: %v", tc.record, err)
		}
	}
}

func refreshExportFingerprint(t *testing.T, modified []byte) {
	t.Helper()
	// Supply a consistent package fingerprint so that only the
	// independent summary decoder can reject the modified proof.
	data, err := exportdata.ReadUnified(bufio.NewReader(bytes.NewReader(modified)))
	if err != nil {
		t.Fatal(err)
	}
	offset := bytes.Index(modified, data)
	if offset < 0 || len(data) < 8 {
		t.Fatal("missing unified export data")
	}
	end := offset + len(data)
	digest := sha256.Sum256(modified[offset : end-8])
	copy(modified[end-8:end], digest[:8])
}

func TestFixedSliceReuse(t *testing.T) {
	dir := setup(t)
	const program = `package main
const size = %d
func factory() []byte {return make([]byte,size)}
func dirty(s []byte){for i:=range s{s[i]=37}}
func use() bool {
	s:=factory()
	total:=0
	for _,v:=range s {total+=int(v)}
	dirty(s)
	return total==0
}
func main(){for range 10000 {if !use(){return}}; println("ok")}`
	// Constant indices on a pointer to an array need no dynamic bounds
	// checks, even with -N. Dirty the same allocation class before the
	// next fixed slice acquires and reads the entire slot.
	const arrayWriter = `package main
const size = %d
func array() *[size]byte { return new([size]byte) }
func dirty() { p:=array(); p[0]=37; p[size-1]=91 }
func factory() []byte {return make([]byte,size)}
func clean() bool {
	s:=factory()
	for _,v:=range s {if v!=0{return false}}
	return true
}
func main(){for range 10000 {dirty();if !clean(){return}}; println("ok")}`

	for _, capacity := range []int{64, 65, 256, 257, 4096, 4097, 8192} {
		for _, tc := range []struct {
			source string
			flags  []string
		}{
			{program, nil}, {program, []string{"-ownership"}},
			{arrayWriter, []string{"-gcflags=all=-N -l"}}, {arrayWriter, []string{"-ownership", "-gcflags=all=-N -l"}},
		} {
			write(t, dir, "main.go", fmt.Sprintf(tc.source, capacity))
			if out, err := build(t, dir, tc.flags...); err != nil {
				t.Fatalf("capacity %d, build %v: %v\n%s", capacity, tc.flags, err, out)
			}
			out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
			if err != nil || string(out) != "ok\n" {
				t.Fatalf("capacity %d, %v: %v, %q", capacity, tc.flags, err, out)
			}
		}
	}
}

// BenchmarkFixedSliceAcquisitions includes all compiler passes on a single
// function. Every slice stays live through the final scalar computation.
func BenchmarkFixedSliceAcquisitions(b *testing.B) {
	dir := setup(b)
	goTool := testenv.GoToolPath(b)
	for _, count := range []int{1, 128, 512, 1024} {
		var source strings.Builder
		source.WriteString("package p\nfunc factory() []byte { return make([]byte, 1, 65) }\nfunc sum() int {\n")
		for i := range count {
			fmt.Fprintf(&source, "s%d := factory()\n", i)
		}
		source.WriteString("total := 0\n")
		for i := range count {
			fmt.Fprintf(&source, "total += len(s%d)\n", i)
		}
		source.WriteString("return total\n}\n")
		write(b, dir, "bench.go", source.String())
		for _, mode := range []string{"ordinary", "ownership"} {
			b.Run(fmt.Sprintf("%s/%d", mode, count), func(b *testing.B) {
				args := []string{"tool", "compile", "-complete", "-c", "1", "-p", "p", "-o", "bench.a"}
				if mode == "ownership" {
					args = append(args, "-ownership")
				}
				args = append(args, "bench.go")
				for b.Loop() {
					cmd := testenv.Command(b, goTool, args...)
					cmd.Dir = dir
					cmd.Env = append(cmd.Environ(), "GOMAXPROCS=1", "GOAMD64=v1", "GOFLAGS=")
					if out, err := cmd.CombinedOutput(); err != nil {
						b.Fatalf("compile: %v\n%s", err, out)
					}
				}
			})
		}
	}
}

func TestFactoryAppend(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", fixedLeaf+`
func Small() []uint64 {return make([]uint64,0,1)}
func Room() []byte {return make([]byte,0,8193)}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func work(k int) int {
	s:=leaf.Small()
	if k==0{return cap(s)}
	for i:=range k {s=append(s,uint64(i))}
	total:=0
	for _,v:=range s{total+=int(v)}
	return total
}
func loop(limit int)int{
	total:=0
	for i:=range limit{
		p:=leaf.Room()
		if i==0 {continue}
		m:=make(map[int]int)
		m[i]=i
		p=append(p,1,2)
		t:=leaf.New()
		t=append(t,4)
		if i==3 {break}
		total+=len(p)+len(t)+m[i]
	}
	return total
}
func main(){
	if work(0)!=1 || work(1)!=0 || work(4096)!=4096*4095/2 || loop(4)!=23 {return}
	println("pass")
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if msg, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, msg)
		}
		if got, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(got) != "pass\n" {
			t.Fatalf("run %v: %v, %q", flags, err, got)
		}
	}
}

// Capacity is a storage bound, never evidence of an initialized length.
// In the absence of a proof, the bounds check must survive to the linker.
func TestFixedSliceIndexPastLength(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/factory.go", fixedLeaf)
	for _, tc := range []struct{ name, body string }{
		{"empty", "s:=empty();s[0]=1"},
		{"pastEnd", "s:=short();s[1]=1"},
		{"imported", "s:=leaf.Spare();s[0]=1"},
		{"spare capacity", "s:=leaf.New();s[7]=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type word = leaf.Word
func empty() []byte { return make([]byte,0,100) }
func short() []byte { return make([]byte,1,100) }
func main(){`+tc.body+"}")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "runtime.panicBounds") {
					t.Fatalf("build %v: expected an unproved bounds check, got %v\n%s", flags, err, out)
				}
			}
		})
	}
}

func TestRangeDeferWithOwners(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", fixedLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func note(n int){if n==0{println("zero")}else{println("one")}}
func work(last int) int{
	s:=leaf.New()
	for i:=range 2 {
		p:=leaf.Spare()
		defer note(i)
		if i==last {return cap(p)+len(s)}
	}
	return len(s)
}
func main(){if work(0)==8200 && work(1)==8200 && work(3)==7 {println("pass")}}
`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if msg, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, msg)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "zero\none\nzero\none\nzero\npass\n" {
			t.Fatalf("run %v: %v, %q", flags, err, out)
		}
	}
}

func TestReturnedSliceViews(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", fixedLeaf)
	write(t, dir, "main.go", `package main
import (
	"example.org/check/leaf"
	"slices"
)
func test()bool{
	s:=leaf.New()
	if len(s)!=7{return false}
	s[2]=11
	full:=s
	v:=s[1:4]
	if leaf.Sum(v)!=11||len(full)!=7{return false}
	b:=slices.Clone(v)
	x:=b[1:]
	clear(s)
	if len(x)!=2||x[0]!=11{return false}
	b=append(b,x...)
	s=append(s,b...)
	return len(s)==12&&s[10]==11
}
func loop()bool{
	a:=leaf.New()
	if len(a)<2{return false}
	for i:=range 6{
		v:=a[:2]
		if i==0{continue}
		v[1]++
		a=append(a,v...)
	}
	return a[1]==5
}
func main(){if test()&&loop(){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

// An earlier caller can elide an index check. Even when the backing
// allocation is identical, a shorter result must invalidate that caller.
func TestFixedLengthChange(t *testing.T) {
	const start = "//go:noinline\nfunc New()[]byte{return make([]byte,"
	checkStaleEffect(t, start+"8,9000)}", start+"7,9000)}",
		"s:=leaf.New();s[7]=42;if s[7]==42", "runtime.panicBounds")
}

func TestTemporarySliceArgument(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/factory.go", fixedLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	leaf.New()
	_=leaf.New()
	_=leaf.Sum(leaf.New())
	for range 16{
		n:=leaf.Sum(leaf.New())
		l:=len(leaf.New())
		c:=cap(leaf.New())
		if n!=0||l!=7||c!=8201{return}
	}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}
