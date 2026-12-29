// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"os"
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

// Changing only the branch limit can introduce a new exceptional edge.
// A caller compiled against the earlier contract cannot handle it.
func TestStaleIntervalEffect(t *testing.T) {
	const start = "//go:noinline\nfunc Size(i int)int{if i>=0&&i<"
	const end = `{return len("abc"[:i])};return 0}`
	checkStaleEffect(t, start+"4"+end, start+"5"+end, "n:=leaf.Size(2);if n==2", "recovery handler")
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

// Reaching a fault depends on both the incoming value and the path
// through the callee. Use the same arithmetic on success and failure
// and exercise both outcomes through a second package.
func TestImportedFaultPaths(t *testing.T) {
	const source = `package leaf
import "io"
func Read(i int) (int,error) {
	if i<0 {
		q:=i+1
		return 48/q,io.EOF
	}
	return i,nil
}
func Rem(i int8) int8 {
	k:=i+1
	if i>=0 && k<0 {
		d:=k-(-128)
		i%=d
	}
	return i
}
func Shift(i int) int {
	if i>=0||i< -2 {return 3}
	return 7>>(1+i)
}
func Byte(i int) byte{
	if i<=0||i>3{return 0}
	n:=2-i
	return "ab"[n]
}
func Distance(i uint64) uint64{
	if i!=0&&i-1>i{return 0}
	if i>1{return 42/(^i)}
	return i
}
func Slot(i int) int {
	if i<1{return i}
	j,k:=2-i,12
	return k/j
}
`
	dir := setup(t)
	write(t, dir, "leaf/read.go", source)
	write(t, dir, "mid/forward.go", `package mid
import "example.org/check/leaf"
func Forward(i int)(int,error){return leaf.Read(i)}`)
	write(t, dir, "main.go", `package main
import("example.org/check/leaf";"example.org/check/mid";"io")
func run(i int) (r int){
	defer func(){if recover()!=nil{r=42}}()
	if i==0{n,e:=mid.Forward(-1);if e==io.EOF{return n}}
	if i==1{return int(leaf.Rem(127))}
	if i==2{return leaf.Shift(-2)}
	if i==3{return int(leaf.Byte(3))}
	if i==4{return int(leaf.Distance(^uint64(0)))}
	if i==5{return leaf.Slot(2)}
	n,e:=mid.Forward(-3)
	if e!=io.EOF||n!= -24{return -1}
	if leaf.Rem(1)!=1||leaf.Shift(-1)!=7||leaf.Byte(1)!='b'||leaf.Distance(0)!=0||leaf.Slot(1)!=12{return -1}
	return 23
}
func main(){
	for range 64{
		for i:=range 6{if run(i)!=42{return}}
		if run(6)!=23{return}
	}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
	rejectImportedCalls(t, source, []invalidImportCall{
		{"unprotected", "n,e:=leaf.Read(2);println(n,e==nil)"},
		{"discard", "leaf.Shift(1)"},
		{"late handler", "leaf.Slot(0);defer func(){recover()}()"},
	})
}

// Excluding the exceptional input should keep the original calling
// convention. A caller without a handler must still be able to link.
func TestImportedExcludedFault(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/check.go", `package leaf
func Div(n int)int{
	d:=n+1
	if d==0{return 0}
	return 6/d
}
func Mod(n int)int{
	if n==0||n>10 {return 0}
	return 9%n
}
func Shift(i int)int{
	if i<0{return 0}
	return 4>>i
}
func Prefix(i int)int{
	if i>=0&&i<=3{return len("aé"[:i])}
	return 0
}
func Reflected(n int)int{
	d:=5-n
	if d!=0{return 8/d}
	return 0
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	if leaf.Prefix(3)==3&&leaf.Prefix(4)==0&&leaf.Div(-1)==0&&leaf.Div(2)==2&&leaf.Mod(2)==1&&leaf.Shift(1)==2&&leaf.Reflected(3)==4{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// The failing inputs are intervals. Some exclude both zero and -1,
// and some depend on the order of two moving endpoints.
func TestImportedFaultIntervals(t *testing.T) {
	const source = `package leaf
func Shift(n int8)int{
	if n>120{return 7>>(n+12)}
	return 7
}
func Byte(i uint64)int{
	if i>=3&&i<9{return int("abc"[i])}
	return 3
}
func At(i int)int{
	a:=[4]int{1,2,3,4}
	if i>0&&i<6{return a[i]}
	return 0
}
func Span(i int)int{
	if i>=0&&i<4{return len("abcdef"[i:5-i])}
	return 0
}
func Trim(i int)int{
	b:=make([]byte,5)
	if i>=0&&i<4{return len(b[:2:i])}
	return 0
}
func Buffer(i int)int{
	if i>=0&&i<7{
		k:=6-i
		b:=make([]byte,i,k)
		return len(b)
	}
	return 0
}
func Reserve(i int)int{
	if i<0{return 0}
	b:=make([]uint64,i)
	return len(b)
}`
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", source)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(i int)(r int){
	defer func(){if recover()!=nil{r=42}}()
	if i==0{return leaf.Shift(123)}
	if i==1{return leaf.Byte(7)}
	if i==2{return leaf.At(4)}
	if i==3{return leaf.Span(3)}
	if i==4{return leaf.Trim(1)}
	if i==5{return leaf.Buffer(4)}
	if i==6{return leaf.Reserve(1<<47)}
	if leaf.Shift(120)!=7||leaf.Byte(9)!=3||leaf.At(3)!=4{return -1}
	if leaf.Span(2)!=1||leaf.Trim(2)!=2||leaf.Buffer(3)!=3||leaf.Reserve(1)!=1{return -1}
	return 23
}
func main(){
	for range 32{
		for i:=range 7{if run(i)!=42{return}}
		if run(7)!=23{return}
	}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
	rejectImportedCalls(t, source, []invalidImportCall{
		{"discard", "leaf.Byte(7)"},
		{"late", "leaf.Span(3);defer func(){recover()}()"},
		{"unprotected", "println(leaf.Buffer(4))"},
	})
}

// The predicate and the checked operation can depend on different
// parameters. A write kills only the facts for its own destination.
func TestImportedInputFaults(t *testing.T) {
	const source = `package leaf
func Scale(enabled bool, divisor int) int {
	if enabled {return 12/divisor}
	return 12
}
func Read(data []byte, i int) int {
	if i>=0 && i<=len(data) {return int(data[i])}
	return 0
}
func Prefix(s string, n int) int {
	if n>0 {return len(s[:n])}
	return 0
}
func Size(n,k int) int {
	if n>=0 && k>=0 && n<7 && k<8 {
		c:=7-k
		b:=make([]byte,n,c)
		return len(b)
	}
	return 0
}
func Span(i,j int) int {
	if i>=0 && i<4 && j>0 && j<5 {return len("abcd"[i:j])}
	return 0
}
func Offset(i,j,k int) int {
	i,j=j,i
	if k>2 {return (i+j)/(k-4)}
	return 0
}
func Peek(s string) int {
	if len(s)>0 {return int(s[1])}
	return 0
}`
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", source)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(i int)(r int){
	data:=make([]byte,4)
	data[0]=7
	defer func(){if recover()!=nil{r=42}}()
	if i==0{return leaf.Scale(true,0)}
	if i==1{return leaf.Read(data,4)}
	if i==2{return leaf.Prefix("ab",3)}
	if i==3{return leaf.Size(4,5)}
	if i==4{return leaf.Span(3,2)}
	if i==5{return leaf.Offset(1,2,4)}
	if i==6{return leaf.Peek("a")}
	if leaf.Scale(false,0)!=12||leaf.Scale(true,4)!=3||leaf.Read(data,0)!=7{return -1}
	if leaf.Prefix("ab",2)!=2||leaf.Size(2,2)!=2||leaf.Span(1,3)!=2{return -1}
	if leaf.Offset(1,2,5)!=3||leaf.Peek("ab")!='b'{return -1}
	return 23
}
func main(){
	for range 32{
		for i:=range 7{if run(i)!=42{return}}
		if run(7)!=23{return}
	}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
	rejectImportedCalls(t, source, []invalidImportCall{
		{"unprotected", "leaf.Scale(true,0)"},
		{"discard", "leaf.Prefix(\"x\",2)"},
		{"late", "leaf.Size(4,5);defer func(){recover()}()"},
	})
}

// Strict index and size guards exclude every failure. Keep the
// ordinary ABI so a caller without a recovery handler can link.
func TestImportedInputGuards(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Read(s []byte, i int)int{
	if i>=0&&i<len(s){return int(s[i])}
	return 0
}
func Size(n,k int)int{
	if n>=0&&k>=0&&k<7&&n<=k {
		b:=make([]byte,n,k)
		return len(b)
	}
	return 0
}
func Pick(s string)int{
	if len(s)>0{return int(s[0])}
	return 0
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	b:=make([]byte,3)
	b[2]=7
	if leaf.Read(b,2)==7&&leaf.Read(b,3)==0&&leaf.Size(2,4)==2&&leaf.Size(4,3)==0&&leaf.Pick("a")=='a'&&leaf.Pick("")==0{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// A header can have spare capacity. The same endpoint is then valid
// for reslicing but out of bounds for indexing. Both operations read
// the incoming header, including when the slice has a zero length.
func TestImportedHeaderFaults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Spare(s []byte)int{
	if len(s)<cap(s){return int(s[len(s)])}
	return 11
}
func Extend(s []byte,i int)int{
	if len(s)<cap(s)&&i>=cap(s){return len(s[:i])}
	return 11
}
func Within(s []byte,i int)int{
	if i>=len(s)&&i<cap(s){return int(s[i])}
	return 11
}
func Tail(s []byte)int{
	if len(s)<cap(s){return int(s[cap(s)-1])}
	return 11
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(i int)(r int){
	b:=make([]byte,4)
	defer func(){if recover()!=nil{r=42}}()
	if i==0{return leaf.Spare(b[:0])}
	if i==1{return leaf.Extend(b[:2],5)}
	if i==2{return leaf.Within(b[:1],2)}
	if i==3{return leaf.Tail(b[:3])}
	if leaf.Spare(b)!=11||leaf.Tail(b[:2:2])!=11{return -1}
	if leaf.Within(b[:2],1)!=11||leaf.Extend(b[:2],4)!=4{return -1}
	return 23
}
func main(){
	for i:=range 4{if run(i)!=42{return}}
	if run(4)==23{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// Only two reads of the same header can use the built-in ordering.
// Strict inequalities in the other direction depend on spare capacity.
func TestHeaderOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Size(s []byte)int{
	if len(s)>cap(s){return int(s[len(s)])}
	if cap(s)<len(s){return int(s[cap(s)])}
	if len(s)<cap(s){return 1}
	if len(s)==cap(s){return 2}
	return 3
}
func Larger(a,b []byte)bool{
	if len(a)>cap(b){return true}
	return false
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	a:=make([]byte,4)
	b:=make([]byte,2)
	if leaf.Size(a[:2])==1&&leaf.Size(a)==2&&leaf.Larger(a,b)&&!leaf.Larger(b,a){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// Both high and the data length can advance through the whole index
// domain. The search must still reach a reversed pair of endpoints.
// Each worker must resume reading after recovering in its own frame.
func TestImportedFrameInputs(t *testing.T) {
	dir := setup(t)
	for _, file := range []string{"main.go", "report/report.go"} {
		data, err := os.ReadFile("testdata/frames/" + file)
		if err != nil {
			t.Fatal(err)
		}
		write(t, dir, file, string(data))
	}
	// Each scan adds the bytes in "abc" and "123456" (603).
	checkProfiles(t, dir, "19759104\n")
}
