// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"cmd/internal/goobj"
	"cmd/internal/objabi"
	"internal/abi/ownershipabi"
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise the complete byte domain, including the reset to the maximum
// inner measure. The last activation would run out of stack if the linker
// charged the two ranks independently. The worker uses a different proof.
func TestRecursiveBudgets(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Count(i,j uint8, p *int) int {
	x:=*p
	if j>0 { return Count(i,j-1,&x)+*p }
	if i>0 { return Count(i-1,255,&x)+*p }
	return 1
}
func Bits(n uint64, p *int) int {
	x:=*p
	if n==0 { return 0 }
	return Bits(n>>1,&x)+*p
}
func Linear(n int, p *int) int {
	x:=*p
	if n<=0 { return 0 }
	return Linear(n-1,&x)+*p
}
func Even(n uint8) int { if n==0{return 0};return odd(n)+1 }
func odd(n uint8) int { if n==0{return 0};return Even(n-1)+1 }
`)
	for _, tc := range []struct {
		name, main, worker       string
		mainFrames, workerFrames uint64
	}{
		{"reset", "leaf.Count(255,255,&x)==65536", "leaf.Bits(^uint64(0),&x)", 256 * 256, 65},
		{"mutual", "leaf.Even(255)==510", "leaf.Linear(64,&x)", 2 * 256, 0},
		{"mixed", "leaf.Bits(7,&x)+leaf.Linear(5,&x)==8", "leaf.Bits(^uint64(0),&x)", 0, 65},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func task(c chan int){x:=1;c<-`+tc.worker+`}
func main(){
	c:=make(chan int)
	go task(c)
	x:=1;_=x;ok:=`+tc.main+`
	if <-c==64 && ok {println("pass")}
}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				path := filepath.Join(dir, "app")
				stacks, _ := readStackBudgets(t, path)
				for i, n := range []uint64{tc.mainFrames, tc.workerFrames} {
					b := stacks[i]
					limit := uint64(ownershipabi.MaxStackGrowth)
					if n != 0 {
						need := b[0] + n*b[1]
						for limit/2 >= max(ownershipabi.MinStackGrowth, need) {
							limit /= 2
						}
					}
					if b[2] != limit {
						t.Fatalf("%v stack %d: got %v, want limit %d", flags, i, b, limit)
					}
				}
				if out, err := testenv.Command(t, path).CombinedOutput(); err != nil || string(out) != "pass\n" {
					t.Fatalf("%v: %v %q", flags, err, out)
				}
			}
		})
	}
}

// Check the compiler's frame counts independently of the linker's
// rounding. In particular the minimum reservation can hide an error
// of hundreds of small frames.
func TestRecursiveDepthObject(t *testing.T) {
	dir := setup(t)
	goTool := testenv.GoToolPath(t)
	run, must := archiveCommands(t, dir)
	write(t, dir, "main.go", recursiveStack+`
func halve(n int,p *int)int{
	if n<=0{return 0}
	x:=*p
	return halve((n-1)/2,&x)+*p
}
func pair(i,j uint8,p *int)int{
	x:=*p
	if j>0{return pair(i,j-1,&x)+*p}
	if i>0{return pair(i-1,255,&x)+*p}
	return *p
}
func main(){x:=1; println(halve(15,&x),pair(1,0,&x),walk(1,&x))}
`)
	must(goTool, "tool", "compile", "-p", "main", "-complete", "-ownership", "-linkobj", "machine.a", "-o", "exports.a", "main.go")
	cfg := must(goTool, "list", "-export", "-deps", "-tags=goownership", "-f", "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}", "runtime")
	write(t, dir, "cfg", cfg)
	link := []string{"tool", "link", "-importcfg", "cfg", "-o", "app", "machine.a"}
	must(goTool, link...)
	b, err := os.ReadFile(filepath.Join(dir, "machine.a"))
	if err != nil {
		t.Fatal(err)
	}
	start := bytes.Index(b, []byte(goobj.Magic))
	if start < 0 {
		t.Fatal("missing object header")
	}
	r := goobj.NewReaderFromBytes(b[start:], false)
	want := map[string]int64{"main.halve": 65, "main.pair": 256 * 256}
	var record *goobj.Reloc
	for i := range uint32(r.NSym()) {
		for j := range r.NReloc(i) {
			m := r.Reloc(i, j)
			if m.Type() != uint16(objabi.R_OWNERSHIPDEPTH) {
				continue
			}
			name := r.Sym(i).Name(r)
			if m.Add() == 0 || m.Add() != want[name] {
				t.Fatalf("%s depth %d, want %d", name, m.Add(), want[name])
			}
			delete(want, name)
			record = m
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing records %v", want)
	}
	for _, n := range []int64{-1, 0, ownershipabi.MaxStackGrowth + 1} {
		record.SetAdd(n)
		write(t, dir, "machine.a", string(b))
		if out, err := run(goTool, link...); err == nil || !strings.Contains(out, "invalid recursion depth") {
			t.Fatalf("depth %d: %v %s", n, err, out)
		}
	}
}
