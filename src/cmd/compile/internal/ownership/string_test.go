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

func checkProfiles(t *testing.T, dir, want string) {
	t.Helper()
	compareOutputs(t, dir, want)
	for _, flag := range []string{"-gcflags=all=-l", "-gcflags=all=-N -l"} {
		if out, err := build(t, dir, "-ownership", flag); err != nil {
			t.Fatalf("build %q: %v\n%s", flag, err, out)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != want {
			t.Fatalf("run %q: %v %q", flag, err, out)
		}
	}
}

func TestStaticString(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type Text string
func Size(s string)int{return len(s)}
func Drop(s string) string {defer func(){if recover()!=nil{}}();return s[1:]}
func Compare(s,t string)int{if s==t{return 0};if s<t{return -1};return 1}
func Head(s string)byte{defer func(){if recover()!=nil{}}();return s[0]}
func Pair(s Text)(string,int){return string(s),len(s)}
func Identity[T ~string](x T)T{return x}
func Name(i int)(x string){if i>0 {x="yes"}; return}
func Print(s string){println(s)}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	var empty string
	a,n:=leaf.Pair("aπ\x00b")
	if leaf.Head(a)!='a'||n!=5||n!=leaf.Size(a){return}
	b:=leaf.Drop(a)
	if b!="π\x00b"||leaf.Head(b)!=0xcf||leaf.Drop(empty)!=""{return}
	a,b=b,a
	if leaf.Compare(a,b)!=1||leaf.Compare(b,a)!=-1||leaf.Compare(a,a)!=0{return}
	if leaf.Identity("hello")!="hello"||leaf.Name(0)!=""||leaf.Identity(leaf.Text("x"))!="x"{return}
	switch leaf.Name(1){case "yes":defer leaf.Print(a);default:return}
	a="changed"
	print(b);println(empty)
}`)
	checkProfiles(t, dir, "aπ\x00b\nπ\x00b\n")
}

func TestStaticStringWorker(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func compare(x,y string)bool{return x!=y&&x<y}
func w(c chan int){
	x:="123456789012345678901234567890123456789012345678901234567890abc"
	y:="123456789012345678901234567890123456789012345678901234567890abd"
	if compare(x,y){c<-1}else{c<-0}
}
func main(){c:=make(chan int);go w(c);n:=<-c;if n==1{println("pass")}}`)
	checkProfiles(t, dir, "pass\n")
}

func TestStaticStringReject(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"append", "s:=\"a\";s+=\"b\";println(s)"},
		{"rune", "x:='x';println(string(x))"},
		{"stored pointer", "s:=\"a\";p:=&s;println(*p)"},
		{"map", "m:=make(map[int]string);m[0]=\"a\";println(m[0])"},
		{"channel", "c:=make(chan string,1);c<-\"a\";s:=<-c;println(s)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc main(){"+tc.code+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v\n%s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want ownership rejection: %v\n%s", err, out)
			}
		})
	}
}

func TestDeferredStrings(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Text string
func echo(s Text){println(s)}
func status()string{println("evaluated");return "failure"}
func main(){
	s:=Text("first")
	defer println(s)
	if len(s)>0 { defer echo(s) }
	for i:=range 2{
		if i==1{s="second"}
		defer println(s)
		defer echo(s)
	}
	s="changed"
	defer func(){if recover()!=nil{println("caught")}}()
	panic(status())
}`)
	checkProfiles(t, dir, "evaluated\ncaught\nsecond\nsecond\nfirst\nfirst\nfirst\nfirst\n")
}

func TestPackageText(t *testing.T) {
	const leaf = `package leaf
type Label string
var Caption Label="Go"+"!"
var Empty string
var greeting="hello"
func Greeting() string{return greeting}
func Emit(c chan int){ c<-len(Caption)+len(greeting) }
`
	for _, tc := range []struct{ name, src, want string }{
		{"import", `import "example.org/check/leaf"
func main(){println(leaf.Caption, len(leaf.Empty),leaf.Greeting())}`, "Go! 0 hello\n"},
		{"local", `var tag="go"
var empty string
func read() string {return tag}
func main(){s:=read();println(s,len(empty))}`, "go 0\n"},
		{"worker", `import "example.org/check/leaf"
func count(c chan int){c<-len(leaf.Caption)+len(leaf.Empty)}
func main(){c:=make(chan int);go count(c);go leaf.Emit(c);a:=<-c;b:=<-c;println(a+b)}`, "11\n"},
		{"init", `import "example.org/check/leaf"
var number=len(leaf.Caption)
func init(){println(leaf.Caption)}
func main(){println(number)}`, "Go!\n3\n"},
		{"table", `var msg="ok"
var table=[]uint8{1,2,3}
func main(){println(msg,table[1])}`, "ok 2\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", leaf)
			write(t, dir, "main.go", "package main\n"+tc.src)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestPackageTextReject(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"init write", `var T string;func init(){T="b"};func main(){println(T)}`},
		{"address", `var T="a";func main(){p:=&T;println(*p)}`},
		{"tuple", `var T="a";func main(){x:="b";T,x=x,T;println(x)}`},
		{"dynamic", `func text()string{return "s"};var T=text();func main(){println(T)}`},
		{"owned", `var T string;func main(){b:=[]byte{1,2};T=string(b);println(T)}`},
		{"imported write", `import "example.org/check/leaf"
func main(){leaf.T="b"}`},
		{"imported address", `import "example.org/check/leaf"
func main(){p:=&leaf.T;*p="b"}`},
		{"imported worker", `import "example.org/check/leaf"
func run(c chan int){leaf.T="b";c<-1}
func main(){c:=make(chan int);go run(c);<-c}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf;var T="a"`)
			write(t, dir, "main.go", "package main\n"+tc.src)
			rejectProfiles(t, dir)
		})
	}
}
