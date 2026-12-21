// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const exportingFactory = `package leaf
func makeCell(n int)*int{
	p:=new(int)
	*p=n
	if n==0 {panic("empty")}
	return p
}
func Cell(n int)*int{
	p:=makeCell(n)
	*p++
	return p
}`
const forwardingFactory = `package mid
import "example.org/check/leaf"
func Next(n int)*int{
	p:=leaf.Cell(n)
	*p++
	return p
}`

func TestImportedAcquisition(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", exportingFactory)
	write(t, dir, "mid/mid.go", forwardingFactory)
	write(t, dir, "main.go", `package main
import ("example.org/check/leaf";"example.org/check/mid")
func cell(i int)*int{p:=new(int);*p=i;return p}
func run(n int)(status int){
	p,q:=cell(11),cell(23)
	defer func(){if recover()!=nil && *p==11 && *q==23 {status=42}}()
	p,q=leaf.Cell(n),mid.Next(n-1)
	if *p==3 && *q==3{status=23}
	return
}
func main(){
	for range 1000{
		if run(0)!=42||run(1)!=42||run(2)!=23{return}
	}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRejectImportedAcquisition(t *testing.T) {
	rejectImportedCalls(t, exportingFactory, []invalidImportCall{

		{"unprotected", "p:=leaf.Cell(1);_=*p"},
		{"late", "p:=leaf.Cell(1);defer func(){if recover()!=nil{}}();_=*p"},
		{"stored", "defer func(){if recover()!=nil{}}();f:=leaf.Cell;fp:=&f;p:=(*fp)(1);_=*p"},
		{"deferred", "defer func(){if recover()!=nil{}}();defer leaf.Cell(1)"},
		{"discard before handler", "leaf.Cell(1);defer func(){if recover()!=nil{}}()"},
		{"spawn", "go leaf.Cell(1)"},
	})
}

type invalidImportCall struct{ name, code string }

func TestRejectImportedValues(t *testing.T) {
	const guarded = "defer func(){if recover()!=nil{}}();"
	rejectImportedCalls(t, exportingValues, []invalidImportCall{
		{"unprotected", "leaf.Check(1)"},
		{"ignored", "leaf.Pair(1)"},
		{"late", "x:=leaf.Next(1);" + guarded + "_=x"},
		{"stored", guarded + "f:=leaf.Next;fp:=&f;_=(*fp)(1)"},
		{"deferred result", guarded + "defer leaf.Next(1)"},
		{"spawn", guarded + "go leaf.Check(1)"},
		{"late conditional", "n:=1;_=n==0 && leaf.Next(1)>0;" + guarded},
	})
}

func rejectImportedCalls(t *testing.T, library string, cases []invalidImportCall) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", library)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\nfunc main(){"+tc.code+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want a checked call rejection: %v %s", err, out)
			}
		})
	}
}

// A successful call looks identical in source. A caller compiled before
// the failure edge was introduced has no rollback path for that edge.
func TestStaleFactoryEffect(t *testing.T) {
	const start = "//go:noinline\nfunc New(n int)*int{"
	const end = "p:=new(int);*p=n;return p}"
	checkStaleEffect(t, start+end, start+"if n==0{panic(1)};"+end, "p:=leaf.New(0); if *p==0", "recovery handler")
}

func TestStaleValuesEffect(t *testing.T) {
	const start = "//go:noinline\nfunc Next(n int)int{"
	const end = "return n+1}"
	checkStaleEffect(t, start+end, start+"if n==0{panic(1)};"+end, "v:=leaf.Next(0); if v==1", "recovery handler")
}

const exportingValues = `package leaf
func Check(n int){if n==0{panic("zero")}}
func Next(n int) (x int){Check(n);x=n+1;return}
func Pair(n int)(int,bool){x:=Next(n);return x,x>0}
`

func TestImportedFailureResults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", exportingValues)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Forward(n int)(int,bool){x,ok:=leaf.Pair(n);return x,ok}
func Check(n int){leaf.Check(n)}
func Next(n int)int{return leaf.Next(n)}
`)
	write(t, dir, "main.go", `package main
import ("example.org/check/leaf";"example.org/check/mid")
func run(n int)(status int){
	x,ok:=7,false
	defer func(){if recover()!=nil && x==7 && !ok{status=42}}()
	mid.Check(n)
	leaf.Next(n-1)
	v:=mid.Next(leaf.Next(n-2))
	x,ok=mid.Forward(n-3)
	if ok && v==n && x==n-2{status=23}
	return
}
func main(){
	for range 1000{
		if run(0)!=42 || run(1)!=42 || run(2)!=42 || run(3)!=42 || run(4)!=23{return}
	}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

const exportingBorrow = `package leaf
func Read(p,q *int,ok bool)int{
	if !ok{panic("read")}
	return *p+*q
}
func Store(p,q *int,ok bool){
	*p=*q+1
	if !ok{panic("write")}
}
func First(s string,b []byte)int{
	if len(s)==0 || len(b)==0{panic("empty")}
	return int(s[0])+int(b[0])
}`

func TestImportedFailureBorrows(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", exportingBorrow)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Read(p,q *int,ok bool)int{return leaf.Read(p,q,ok)}
func Store(p,q *int,ok bool){leaf.Store(p,q,ok)}
`)
	write(t, dir, "main.go", `package main
import ("example.org/check/leaf";"example.org/check/mid")
func run(n int) (status int){
	p,q:=new(int),new(int)
	*p,*q=3,9
	defer func(){if recover()!=nil && *q==9{
		if n==0 && *p==3{status=30}
		if n!=0 && *p==10{status=40}
	}}()
	x:=mid.Read(p,p,n!=0)
	mid.Store(p,q,n!=1)
	b:=make([]byte,1)
	b[0]=3
	if n==2{leaf.First("",b)}
	y:=leaf.First("A",b)
	*p++
	return x+y+*p
}
func main(){
	if run(0)==30 && run(1)==40 && run(2)==40 && run(3)==85{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

const sharedFailureLibrary = exportingBorrow + `
//go:noinline
func Fresh(n int)*int{p:=new(int);*p=n;return p}
`

// Both argument positions borrow the same owner. Only the original
// binding must be dropped on the normal and recovered paths.
const sharedFailure = `func run(ok bool)(status int){
	p:=leaf.Fresh(21)
	defer func(){if recover()!=nil{status=7}}()
	q:=p
	return leaf.Read(p,q,ok)
}
func main(){if run(true)==42&&run(false)==7{println("pass")}}`

func TestSharedFailureBorrows(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", sharedFailureLibrary)
	write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+sharedFailure)
	checkProfiles(t, dir, "pass\n")
}

func TestRejectImportedFailureBorrows(t *testing.T) {
	const prefix = "p:=new(int);defer func(){if recover()!=nil{}}();"
	rejectImportedCalls(t, exportingBorrow, []invalidImportCall{
		{"alias", prefix + "leaf.Store(p,p,true)"},
		{"write before read", prefix + "q:=p;*p=21;_=leaf.Read(p,q,false)"},
		{"overlapping store", prefix + "q:=p;leaf.Store(p,q,false)"},
		{"moved", prefix + "ch:=make(chan *int,1);ch<-p;_=leaf.Read(p,p,false)"},
		{"deferred", prefix + "defer leaf.Read(p,p,true)"},
	})
}

const exportingFaults = `package leaf
func Div(d int)int{return 30/d}
func Mod(n,d int)int{n%=d;return n}
func Shift(n int)int{return 3<<n}
func Byte(s string,i int)byte{return s[i]}
func Read(b []byte)byte{return b[0]}
func Slot(p *[2]int,i int)int{return p[i]}
func Safe(d int)int{if d==0{return 5};return 30/d}
`

func TestImportedFaults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", exportingFaults)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(n int)(status int){
	defer func(){if recover()!=nil{status=42}}()
	a:=leaf.Div(n)
	b:=leaf.Mod(5,n-1)
	c:=leaf.Shift(n-3)
	d:=leaf.Byte("abcde",n-4)
	buf:=make([]byte,1)
	if n==4{leaf.Read(buf[:0])}
	e:=leaf.Read(buf)
	var pair [2]int
	f:=leaf.Slot(&pair,n-6)
	return a+b+c+int(d)+int(e)+f
}
func main(){
	for i:=0;i<6;i++{if run(i)!=42{return}}
	if run(6)==128 && run(9)==42 && leaf.Safe(0)==5{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestUnprotectedImportedFault(t *testing.T) {
	rejectImportedCalls(t, exportingFaults, []invalidImportCall{
		{"discard", "leaf.Read(nil)"},
		{"arithmetic", "v:=leaf.Div(1);_=v"},
	})
}
