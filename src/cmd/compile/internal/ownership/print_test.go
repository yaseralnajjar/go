// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWordOutput(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"limits", `
type id uint64
type flag bool
func emit(a int8,b int64,c id,d flag){
 print(a);print(":");println(b)
 println(c);print(d);println(!d)
}
func main(){
 emit(-128,-1<<63,1<<64-1,true)
 emit(0,9223372036854775807,0,false)
 println(uintptr(34));print(-5);print(true);println()
}`, "-128:-9223372036854775808\n18446744073709551615\ntruefalse\n0:9223372036854775807\n0\nfalsetrue\n34\n-5true\n"},
		{"evaluate", `
func next(x *int)int{*x++;return *x}
func main(){x:=0;println(next(&x));println(next(&x)==2);println(x)}
`, "1\ntrue\n2\n"},
		{"generic", `
func show[T ~int16|~uint32](n T){println(n)}
func main(){show(int16(-32768));show(uint32(4294967295))}
`, "-32768\n4294967295\n"},
		{"worker", `
func worker(c chan int,v int){println(v);c<-v+1}
func main(){c:=make(chan int);go worker(c,41);v:=<-c;println(v)}
`, "41\n42\n"},
		{"heap", `
type block [2049]int
func alloc(v int)*block{p:=new(block);p[0]=v;return p}
func main(){
 p:=alloc(-5)
 println(p[0])
 p=alloc(6)
 println(p[0])
}
`, "-5\n6\n"},
		{"dynamic", `
func output(n int){
 if n<0||n>4096{return}
 b:=make([]int,n)
 if len(b)>0{b[0]=43;println(b[0])}
 println(len(b))
}
func main(){output(2049)}
`, "43\n2049\n"},
		{"borrow", `
func cell(n int)*int{return new(n)}
func main(){p:=cell(41);println(*p);*p++;println(*p)}
`, "41\n42\n"},
		{"slice", `
func main(){s:=make([]int,2048);s[2000]=1;println(s[2000]);println(len(s))}
`, "1\n2048\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.body)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestPrintBytes(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func main(){
 for i:=range 256{
  print(int8(i))
  print("/")
  println(uint8(i))
 }
}`)
	var want strings.Builder
	for i := range 256 {
		fmt.Fprintf(&want, "%d/%d\n", int8(i), uint8(i))
	}
	checkProfiles(t, dir, want.String())
}

func TestWordOutputDefer(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"capture", `
func next(p *int)int{*p++;return *p}
func run(ok bool){
 x:=8
 defer println()
 defer print(x)
 if ok{defer print(next(&x))}
 defer print(ok)
 x=99
}
func main(){run(false);run(true)}
`, "false8\ntrue98\n"},
		{"replace", `
func cell(n int)*int{return new(n)}
func main(){p:=cell(42);defer println(*p);p=cell(5);println(*p)}
`, "5\n42\n"},
		{"range", `
type id int8
func main(){
 for i:=range 4 {
  defer println(id(i-2))
  if i!=1{defer print(i&1==1)}
  defer print(uint64(1<<64-1))
 }
}
`, "18446744073709551615true1\n18446744073709551615false0\n18446744073709551615-1\n18446744073709551615false-2\n"},
		{"unwind", `
func run(){
 defer func(){if recover()!=nil{println("!")}}()
 for i:=range 8{
  defer print(i)
  if i==3{panic(1)}
 }
}
func main(){run()}
`, "3210!\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.body)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestPrintValues(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"arguments", `
func next(x *int)int{*x++;print("[",*x,"]");return *x}
func main(){
 x:=0
 println("got",next(&x),false,next(&x),":",next(&x)==3)
 print()
 println()
}
`, "[1][2][3]got 1 false 2 : true\n\n"},
		{"borrow", `
func show(x string,n uint64){
 s:=x+"!"
 println("key",s,n,s[0:1],n!=0)
}
func main(){show("a",1<<64-1)}
`, "key a! 18446744073709551615 a true\n"},
		{"defer", `
type code int16
func run(s string,n code){
 defer println("first",s,n,false)
 for i:=range 4{
  defer println("line",i,"code",n,i==2,s)
  n++
 }
}
func main(){run("x",-3)}
`, "line 3 code 0 false x\nline 2 code -1 true x\nline 1 code -2 false x\nline 0 code -3 false x\nfirst x -3 false\n"},
		{"minimum", `
func run(s string){
 v:="λ"+s+"!"
 defer println("length",len(v))
 println(v[:3],v[1:2])
}
func main(){run("")}
`, "λ! \xbb\nlength 3\n"},
		{"named", `
type word uint16
type text string
type flag bool
func run(n word,s text,b flag){defer println(n,s,b);print(n,s,b);println()}
func main(){run(65535,"=",true)}
`, "65535=true\n65535 = true\n"},
		{"multiple", `
func main(){
 for i:=range 10{
  println(i,int8(i-7),int16(i-12),int32(i-60),uint64(i),i!=0)
 }
}
`, wordRows()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.body)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func wordRows() string {
	var b strings.Builder
	for i := range 10 {
		fmt.Fprintln(&b, i, int8(i-7), int16(i-12), int32(i-60), uint64(i), i != 0)
	}
	return b.String()
}

func TestPrintRows(t *testing.T) {
	root := filepath.Join("testdata", "bench", "printrows")
	read := func(file string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	var b strings.Builder
	for i := range 1024 {
		fmt.Fprintln(&b, "entry", i, i-512, i&1 == 0, ^uint64(i))
	}
	if got, want := fmt.Sprintf("%x\n", sha256.Sum256([]byte(b.String()))), read("stderr.sha256"); got != want {
		t.Fatalf("digest %q, want %q", got, want)
	}
	dir := setup(t)
	write(t, dir, "main.go", read("main.go"))
	checkProfiles(t, dir, b.String())
}
