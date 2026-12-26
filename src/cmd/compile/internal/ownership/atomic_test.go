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

func TestAtomicDeclarations(t *testing.T) {
	cmd := testenv.Command(t, testenv.GoToolPath(t), "run", "genownership.go", "-check")
	cmd.Dir = filepath.Join(testenv.GOROOT(t), "src", "sync", "atomic")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated atomic package: %v %s", err, out)
	}
}

func TestAtomicIntegers(t *testing.T) {
	dir := setup(t)
	const code = `
func checkT() bool {
 var n word
 atomic.StoreT(&n, 5)
 if atomic.LoadT(&n)!=5 || atomic.SwapT(&n,10)!=5 {return false}
 if atomic.CompareAndSwapT(&n,5,0)||!atomic.CompareAndSwapT(&n,10,3) {return false}
 if atomic.OrT(&n,8)!=3 || atomic.AndT(&n,9)!=11 {return false}
 atomic.StoreT(&n,^word(0))
 return atomic.AddT(&n,1)==0 && n==0
}
`
	var src strings.Builder
	src.WriteString("package main\nimport \"sync/atomic\"\n")
	for _, typ := range []string{"Int32", "Uint32", "Int64", "Uint64", "Uintptr"} {
		src.WriteString(strings.NewReplacer("T(", typ+"(", "word", strings.ToLower(typ)).Replace(code))
	}
	src.WriteString(`func main(){
 if checkInt32()&&checkUint32()&&checkInt64()&&checkUint64()&&checkUintptr(){println("ok")}
}`)
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, "ok\n")
}

func TestAtomicEffects(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "sync/atomic"
func Read(p,q *uint64)uint64{return atomic.LoadUint64(p)+atomic.LoadUint64(q)}
func Add(p,q *uint64)uint64{return atomic.AddUint64(p,*q)}
`)
	const start = `package main
import "example.org/check/leaf"
func main(){
 p:=new(uint64)
 *p=7
`
	write(t, dir, "main.go", start+`if leaf.Read(p,p)==14{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
	write(t, dir, "main.go", start+`_=leaf.Add(p,p)}`)
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "overlapping exclusive borrows") {
		t.Fatalf("missing atomic write effect: %v %s", err, out)
	}
}

func TestAtomicInvalidDeclaration(t *testing.T) {
	dir := setup(t)
	run, _ := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	for _, src := range []string{
		"func LoadUint32(p *uint64) uint32",
		"func SwapInt32(p *int32,v int32) uint32",
		"func AddUint64(p *uint64) uint64",
		"func StoreInt32(p *int32,v uint32)",
		"func CompareAndSwapInt64(p *int64,old,new int64) int64",
		"func LoadUintptr(p *uintptr,v uintptr)uintptr",
		"func OrUint64(p *uint64,v uint64)(uint64,bool)",
	} {
		write(t, dir, "invalid.go", "package atomic\n//go:noescape\n"+src+"\n")
		out, err := run(goTool, "tool", "compile", "-ownership", "-std", "-complete", "-p", "sync/atomic", "-o", "invalid.a", "invalid.go")
		if err == nil || !strings.Contains(out, "expected a compiler intrinsic") || strings.Contains(out, "internal compiler error") {
			t.Errorf("%s: %v %s", src, err, out)
		}
	}
}

func TestAtomicPrivateState(t *testing.T) {
	const header = `package main
import "sync/atomic"
var hits uint64
func address(p *uint64){*p++}
func main(){
 atomic.StoreUint64(&hits,1)
`
	dir := setup(t)
	for _, body := range []string{
		"hits++",
		"_=hits",
		"address(&hits)",
		"p:=&hits;_=atomic.LoadUint64(p)",
		"defer atomic.StoreUint64(&hits,0)",
		"atomic.AddUint64(&hits,hits)",
		"var x = func() uint64{return hits};_=x()",
	} {
		write(t, dir, "main.go", header+body+"}")
		if out, err := build(t, dir); err != nil {
			t.Fatalf("ordinary %s: %v %s", body, err, out)
		}
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
			t.Errorf("accepted mixed access %s: %v %s", body, err, out)
		}
	}
}

func TestAtomicDisabled(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync/atomic"
func main(){
 p:=new(uint64)
 atomic.AddUint64(p,1)
}`)
	for _, tc := range []struct{ flags, want string }{
		{"-gcflags=sync/atomic=-d=ssa/intrinsics/off", "missing function body"},
		{"-gcflags=-d=ssa/intrinsics/off", "requires an integer atomic intrinsic"},
	} {
		out, err := build(t, dir, "-ownership", tc.flags)
		if err == nil || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
			t.Errorf("disabled %q: %v %s", tc.flags, err, out)
		}
	}
}

func TestAtomicMethods(t *testing.T) {
	dir := setup(t)
	const code = `
func checkT() bool {
 var x atomic.T
 x.Store(5)
 if x.Load()!=5 || x.Swap(10)!=5 || x.CompareAndSwap(5,0)||!x.CompareAndSwap(10,3) {return false}
 if x.Or(8)!=3 || x.And(9)!=11 {return false}
 x.Store(^word(0))
 return x.Add(1)==0 && x.Load()==0
}
`
	var src strings.Builder
	src.WriteString("package main\nimport \"sync/atomic\"\n")
	for _, typ := range []string{"Int32", "Uint32", "Int64", "Uint64", "Uintptr"} {
		src.WriteString(strings.NewReplacer("T", typ, "word", strings.ToLower(typ)).Replace(code))
	}
	src.WriteString(`func main(){
 var b atomic.Bool
 b.Store(true)
 if !b.Load()||!b.Swap(false)||!b.CompareAndSwap(false,true)||!b.Load(){return}
 if checkInt32()&&checkUint32()&&checkInt64()&&checkUint64()&&checkUintptr(){println("ok")}
}`)
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, "ok\n")
}

func TestAtomicCopy(t *testing.T) {
	const header = `package main
import "sync/atomic"
var hits atomic.Uint64
func main(){
 hits.Add(1)
`
	dir := setup(t)
	for _, body := range []string{
		"x:=hits;_=x.Load()",
		"var x atomic.Uint64;x.Add(1);hits=x",
		"var x atomic.Uint64;x.Store(1);y:=x;_=y.Load()",
		"p:=&hits;p.Add(1)",
		"var p *atomic.Uint64;p=&hits;p.Add(1)",
		"defer hits.Store(0)",
		"var x [1]atomic.Uint64;x[0].Add(1);y:=x;_=y[0].Load()",
		"f:=hits.Add;f(1)",
	} {
		write(t, dir, "main.go", header+body+"}")
		if out, err := build(t, dir); err != nil {
			t.Fatalf("ordinary %s: %v %s", body, err, out)
		}
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
			t.Errorf("expected rejection for %s: %v %s", body, err, out)
		}
	}
}
