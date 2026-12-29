// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const readWithError = `package main
import "errors"

var calls int
//go:noinline
func read(i int)(int,error){
 calls++
 if i==0{return 1,errors.New("")}
 if i<0{return 2,errors.New("negative")}
 return i,nil
}
func validate(i int)error{
 if i<0{return errors.New("invalid")}
 return nil
}
`

func TestPrivateErrorResult(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", readWithError+`
func main(){
 n,e:=read(0)
 if e==nil||e.Error()!=""||n!=1{return}
 k,f:=read(-1)
 if f!=nil{if f.Error()!="negative"||k!=2{return}}else{return}
 if m,g:=read(4);m!=4||g!=nil{return}
 if err:=validate(-1);nil!=err{if err.Error()!="invalid"{return}}else{return}
 if calls!=3{return}
 for i:=range 10 {
  v,err:=read(i-5)
  if nil==err{if v!=i-5{return}}else{if v==2&&err.Error()!="negative"{return}}
 }
 _,bad:=read(-1)
 if bad==nil{return}
 saved:=bad
 bad=nil
 if saved!=nil&&saved.Error()=="negative"&&calls==14{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestPrivateNilError(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func read()(int,error){return 7,nil}
func main(){if n,err:=read();err==nil&&n==7{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestPrivateErrorReject(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct{ name, src string }{
		{"unchecked", "func main(){_,e:=read(1);println(e.Error())}"},
		{"escaped arm", "func main(){_,e:=read(1);if e!=nil{println(e.Error())};println(e.Error())}"},
		{"conditional exit", "func main(){_,e:=read(1);if e==nil{if calls==5{return}};println(e.Error())}"},
		{"wrong arm", "func main(){_,e:=read(1);if e==nil{println(e.Error())}}"},
		{"wrong condition", "func main(){_,e:=read(1);if e!=nil||e.Error()==\"\"{println(\"bad\")}}"},
		{"wrong error", "func main(){_,e:=read(-1);_,f:=read(1);if e!=nil{println(f.Error())}}"},
		{"reassigned", "func main(){_,e:=read(1);if e!=nil{e=nil;println(e.Error())}}"},
		{"escape", "func main(){_,e:=read(1);p:=&e;_=p}"},
		{"unguarded copy", "func main(){_,e:=read(1);f:=e;println(f.Error())}"},
		{"defer", "func main(){_,e:=read(-1);if e!=nil{defer e.Error()}}"},
		{"capture", "func main(){_,e:=read(1);f:=func()bool{return e!=nil};_=f()}"},
		{"alias unguarded", "func main(){f:=read;_,e:=f(1);println(e.Error())}"},
		{"exported generic", "func Escape[T any](x T)error{return validate(3)};func main(){}"},
		{"discard through variable", "func main(){f:=read;fp:=&f;(*fp)(1)}"},
		{"forward stale guard", "func wrap()(int,error){n,e:=read(1);f:=e;return n,f};func main(){_,e:=wrap();if e!=nil{e=nil;println(e.Error())}}"},
		{"dynamic", "func wrap(s string)error{return errors.New(s)};func main(){e:=wrap(\"test\");_=e}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", readWithError+tc.src)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			want := "ownership:"
			if tc.name == "exported generic" {
				want = "cannot appear in package export data"
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("%v %s", err, out)
			}
		})
	}
}

const exportedErrors = `package leaf
import "errors"
type ID [16]byte
func Parse(s string)(ID,error){
	var id ID
	if len(s)!=16{return id,errors.New("length")}
	for i:=range 16{id[i]=s[i]}
	return id,nil
}
func Validate(v int)error{
	if v<0{return errors.New("")}
	return nil
}
func Count(a,b *int)(int,error){
	if *a<0{return 0,errors.New("negative")}
	return *a+*b,nil
}
func Change(a,b *int)(int,error){
	*a=*b+1
	if *a==0{return 0,errors.New("zero")}
	return *a,nil
}`

func TestImportedErrorResult(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", exportedErrors)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Decode(s string)(leaf.ID,bool){
	id,err:=leaf.Parse(s)
	return id,err==nil
}
func Sum(a,b *int)int{
	n,e:=leaf.Count(a,b)
	if e!=nil{return -1}
	return n
}`)
	write(t, dir, "main.go", `package main
import ("example.org/check/leaf";"example.org/check/mid")
func main(){
	id,err:=leaf.Parse("abcdefghijklmnop")
	if err!=nil || id[0]!='a' || id[15]!='p'{return}
	bad,e:=leaf.Parse("short")
	saved:=e
 e=nil
 if saved==nil || saved.Error()!="length" || bad!=(leaf.ID{}){return}
	if v:=leaf.Validate(-1);v==nil || v.Error()!=""{return}
	if ok:=leaf.Validate(0);ok!=nil{return}
	a,b:=2,-1
	if mid.Sum(&a,&a)!=4{return}
	x,c:=leaf.Change(&a,&b)
	if c==nil || c.Error()!="zero" || x!=0 || a!=0{return}
	val,ok:=mid.Decode("abcdefghijklmnop")
	if ok && val==id{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRejectImportedErrorResult(t *testing.T) {
	rejectImportedCalls(t, exportedErrors, []invalidImportCall{
		{"unguarded", "e:=leaf.Validate(1);println(e.Error())"},
		{"escape", "e:=leaf.Validate(1);_= &e"},
		{"wrong branch", "e:=leaf.Validate(1);if e==nil{println(e.Error())}"},
		{"indirect", "f:=leaf.Validate;fp:=&f;e:=(*fp)(0);if e!=nil{return}"},
		{"indirect defer", "f:=leaf.Validate;fp:=&f;defer (*fp)(-1)"},
		{"deferred overlap", "a:=1;defer leaf.Change(&a,&a)"},
		{"overlap", "a:=1;_,e:=leaf.Change(&a,&a);if e!=nil{return}"},
		{"copied address", "id,e:=leaf.Parse(\"\");_=id;f:=e;_=&f"},
	})
}

// A source error and an escaping panic are independent outcomes. The
// caller must observe all successful values, including a non-nil error,
// and none of a failed tuple. Check both edges through a forwarder.
func TestErrorUnwind(t *testing.T) {
	const read = `
func Read(n int)(int,error){
	if n<0{panic("bad length")}
	if n==0{return 0,io.EOF}
	return n,nil
}
`
	for _, tc := range []struct{ name, decl, call string }{
		{"imported", "import \"example.org/check/leaf\"\n", "leaf.Read"},
		{"forwarded", "import \"example.org/check/leaf\"\nfunc next(n int)(int,error){return leaf.Read(n)}\n", "next"},
		{"generic", "func next[T ~int](n T)(T,error){if n<0{panic(1)};if n==0{return 0,io.EOF};return n,nil}\n", "next[int]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/read.go", "package leaf\nimport \"io\"\n"+read)
			write(t, dir, "main.go", `package main
import "io"
`+tc.decl+`
func main(){
	defer func(){if recover()!=nil{println("recovered")}}()
	n,e:=`+tc.call+`(4)
	if n!=4||e!=nil{return}
	n,e=`+tc.call+`(0)
	if n!=0||e!=io.EOF{return}
	println("before")
	n,e=`+tc.call+`(-1)
	println("bad",n,e==nil)
}`)
			checkProfiles(t, dir, "before\nrecovered\n")
		})
	}
	for _, body := range []string{
		"n,e:=leaf.Read(-1);println(n,e==nil)",
		"f:=leaf.Read;n,e:=f(-1);defer func(){recover()}();println(n,e==nil)",
		"if false{defer func(){recover()}()};n,e:=leaf.Read(-1);println(n,e==nil)",
	} {
		dir := setup(t)
		write(t, dir, "leaf/read.go", "package leaf\nimport \"io\"\n"+read)
		write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\nfunc main(){"+body+"}")
		rejectProfiles(t, dir)
	}
}

// Only the operands are evaluated at registration. On each exit the
// static error slots and pointer-free results can be discarded without a drop.
func TestDeferredErrorResults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", exportedErrors+`
func Note(i int)(int,error){
 println(i)
 return i,Validate(i)
}
func NoteID(i int)(ID,error){
 println("id",i)
 var id ID
 id[0]=byte(i)
 return id,Validate(i)
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(fail bool){
 defer func(){if recover()!=nil{println("recovered")}}()
 i:=-1
 defer leaf.Validate(i)
 defer leaf.Note(i)
 defer leaf.Parse("")
 defer leaf.NoteID(i)
 i=2
 if fail {defer leaf.Note(i);panic(3)}
 for j:=range 3{defer leaf.Note(j)}
}
func main(){run(false);run(true)}`)
	checkProfiles(t, dir, "2\n1\n0\nid -1\n-1\n2\nid -1\n-1\nrecovered\n")
}
