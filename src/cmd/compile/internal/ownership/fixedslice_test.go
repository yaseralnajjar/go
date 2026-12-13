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
func New() []Word { return make([]Word, 7, 8201) }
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

func TestFixedSliceRejections(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/factory.go", fixedLeaf)
	for _, tc := range []struct{ name, decl, body, want string }{
		{"ifInit", "", "if s:=leaf.New();len(s)>0 {}", "top-level local"},
		{"forInit", "", "for s:=leaf.New();len(s)>0; {break}", "slice assignment requires a local owner"},
		{"switchInit", "", "switch s:=leaf.New();len(s){case 1:}", "slice assignment requires a local owner"},
		{"callArgument", "", "_=leaf.Sum(leaf.New())", "expected a borrow"},
		{"rangeCall", "", "for range leaf.New(){}", "expected a borrow"},
		{"spawnFactory", "", "go leaf.New()", "goroutine"},
		{"indirect", "", "f:=leaf.New;s:=f();_=len(s)", "unsupported local type"},
		{"gotoHost", "", "s:=leaf.New();goto L;L:_=len(s)", "top-level local"},
		{"method", "type V int;func (V) F()[]byte{return make([]byte,1)}", "", "unsupported function declaration"},
		{"extraStatement", "func F()[]byte{println(1);return make([]byte,1)}", "", "cannot return a slice borrow"},
		{"nonconstant", "func C()int{return 1};func F()[]byte{return make([]byte,C())}", "", "cannot return a slice borrow"},
		{"pointerElement", "func F()[]*int{return make([]*int,1)}", "", "unsupported parameter or result type"},
		{"bare", "", "leaf.New()", "defining local assignment"},
		{"deferred", "", "defer leaf.New()", "defining local assignment"},
		{"blank", "", "_=leaf.New()", "expected a scalar"},
		{"readTemporary", "", "_=len(leaf.New())", "expected a borrow"},
		{"forward", "func F()[]leaf.Word{return leaf.New()}", "", "cannot return a slice borrow"},
		{"borrow", "func F(s []byte)[]byte{return s}", "", "cannot return a slice borrow"},
		{"shortCap", "func F()[]byte{s:=make([]byte,6);return s[:1:1]}", "", "cannot return a slice borrow"},
		{"namedSlice", "type S []byte;func F()S{return make(S,1)}", "", "cannot return a slice borrow"},
		{"namedResult", "func F()(s []byte){return make([]byte,1)}", "", "cannot return a slice borrow"},
		{"parameter", "func F(n int)[]byte{return make([]byte,1)}", "", "cannot return a slice borrow"},
		{"zero", "func F()[]byte{return make([]byte,0)}", "", "cannot return a slice borrow"},
		{"tooLarge", "func F()[]uint64{return make([]uint64,1<<46)}", "", "cannot return a slice borrow"},
		{"element", "func F()[]struct{}{return make([]struct{},2)}", "", "cannot return a slice borrow"},
		{"deferInHost", "func note(){}", "s:=leaf.New();defer note();_=len(s)", "top-level local"},
		{"nested", "", "if true { x:=leaf.New();_=len(x) }", "top-level local"},
		{"loop", "", "for range 2 { x:=leaf.New();_=len(x) }", "top-level local"},
		{"rebind", "", "s:=leaf.New();s=leaf.New();_=len(s)", "top-level local"},
		{"append", "", "s:=leaf.New();s=append(s,1);_=len(s)", "cannot grow"},
		{"mixedOwner", "func makeInt()*int{return new(int)}", "s:=leaf.New();p:=makeInt();_=len(s)+*p", "incorrect fixed slice release address, order or size"},
		{"reslicedBorrow", "", "s:=leaf.New();_=leaf.Sum(s[:0])", "unsupported use of a fixed slice owner"},
		{"copyHeader", "", "s:=leaf.New();t:=s;_=len(t)", "fresh constant-size"},
		{"mutateHeader", "func reset(p *[]leaf.Word){ *p=nil }", "s:=leaf.New();reset(&s)", "fixed slice result requires a top-level local"},
		{"closure", "", "s:=leaf.New();func(){_=len(s)}()", "top-level local"},
		{"global", "var s=leaf.New()", "_=len(s)", "package variables"},
		{"worker", "func worker(ch chan int){s:=leaf.New();ch<-len(s)}", "c:=make(chan int);go worker(c);_= <-c", "top-level local"},
		{"genericFactory", "func F[T ~int]()[]T{return make([]T,2)}", "s:=F[int]();_=len(s)", "cannot return a slice borrow"},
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
	want := []byte("GoOB\x03\x00\x02\x09\x02")
	if bytes.Count(obj, want) != 1 {
		t.Fatal("missing unique fixed slice summary")
	}
	args := []string{"tool", "compile", "-complete", "-ownership", "-p", "caller", "-importcfg", "importcfg", "-o", "caller.o", "caller.go"}
	must(goTool, args...)
	if err := os.Remove(filepath.Join(dir, "caller.o")); err != nil {
		t.Fatal(err)
	}
	changed := bytes.Clone(want)
	changed[len(changed)-2] = 8
	write(t, dir, "leaf.a", string(bytes.Replace(obj, want, changed, 1)))
	if msg, err := run(goTool, args...); err == nil || !strings.Contains(msg, "export data fingerprint mismatch") {
		t.Fatalf("changed allocation size: %v, %s", err, msg)
	}
	if _, err := os.Stat(filepath.Join(dir, "caller.o")); !os.IsNotExist(err) {
		t.Fatalf("changed capacity produced an object: %v", err)
	}
	for _, tc := range []struct{ record, diagnostic string }{
		{"GoOB\x02\x00\x02\x09\x02", "no fixed slice certificate for leaf.F"},
		{"GoOB\x03\x00\x01\x09\x02", "invalid bitmap length"},
		{"GoOB\x03\x00\x02\x00\x02", "invalid slice allocation size"},
		{"GoOB\x03\x00\x02\x09\x01", "result kind does not match signature"},
		{"GoOB\x03\x00\x02\x09\x00", "invalid slice allocation size"},
		{"GoOB\x03\x00\x02\x09\x03", "invalid slice allocation size"},
		{"GoOB\x03\x00\x02\x89\x00", "invalid slice capacity"},
	} {
		modified := bytes.Replace(obj, want, []byte(tc.record), 1)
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

	for _, capacity := range []int{64, 65, 4096} {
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
