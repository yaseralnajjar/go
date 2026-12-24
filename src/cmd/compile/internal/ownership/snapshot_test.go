// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestStringSnapshot(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Check(a,b string)int{
	first:=a+b
	second:=first+a
	if first==a && len(b)!=0{return -1}
	if len(first)>0 && first[0]!='a'{return -2}
	return len(second)
}
func Capture(b []byte)bool{
	if len(b)==0{return false}
	s:=string(b)
	b[0]='x'
	return s=="abc"
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	b:=make([]byte,3)
	b[0]='a';b[1]='b';b[2]='c'
	a:=string(b)
	if !leaf.Capture(b) || b[0]!='x'{return}
	b[1]=0
	x:=string(b)
	y:=x+a
	b[2]='z'
	if a!="abc" || x!="x\x00c" || y!="x\x00cabc" || len(y)!=6 || x[2]!='c'{return}
	var z []byte
	empty:=string(z)
	again:=empty+empty
	left:=empty+a
	right:=a+empty
	if empty!="" || again!="" || left!=a||right!=a{return}
	many:=a+empty+"-"+x+"-"+left+right
	if many!="abc-x\x00c-abcabc"{return}
	if leaf.Check("a","bc")!=4 || leaf.Check("","")!=0{return}
	println(a)
	println("ok")
}`)
	checkProfiles(t, dir, "abc\nok\n")
}

func TestStringSnapshotReject(t *testing.T) {
	dir := setup(t)
	const prefix = `package main
func keep(s string)string{return s}
func run(x string)string{
	s:=x+x
	_=len(s)
`
	for _, op := range []string{
		"t:=s[:1];return t", "t:=s;t=x;return t", "t:=s;defer println(t);return x",
		"t:=s;f:=func(){println(t)};f();return x", "t:=s;return *(&t)", "var t string;t=s;v:=t[:];if len(x)!=0{t=x};println(v);return t",
		"return s[:1]", "return keep(s[:1])", "s=x;return x", "s+=x;return s",
		"defer println(s);return x", "f:=func(){println(s)};f();return x",
		"p:=&s;return *p", "s,x=x,s;return x", "c:=make(chan string,1);c<-s;return <-c",
	} {
		write(t, dir, "main.go", prefix+op+`
}
func main(){println(run("x"))}`)
		if out, err := build(t, dir); err != nil {
			t.Fatalf("ordinary %s: %v %s", op, err, out)
		}
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
			t.Fatalf("expected ownership rejection of %s: %v %s", op, err, out)
		}
	}
}

// A length fact on the left of && or || holds only while checking
// the corresponding right operand. It must not reach the join.
func TestShortCircuitLength(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func check(s string,b []byte)bool{
	a:=len(s)>0 && s[0]=='a' && len(s)>1 && s[1]=='b' && s[0]=='a'
	c:=len(b)==0 || len(s)==0 || (s[0]=='a' && b[0]=='c')
	d:=len(s)!=2 || s[1]=='b'
	return a && c && d
}
func main(){
	var empty []byte
	b:=make([]byte,1)
	b[0]='c'
	if !check("",empty)&&check("ab",empty)&&check("ab",b){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
	for _, expr := range []string{
		"return (len(s)>0 || len(s)==0) && s[0]=='a'",
		"return (len(s)==0 && len(s)>1) || s[0]=='a'",
		"_=len(s)>0 && len(s)>1 && s[1]=='b';return s[0]=='a'",
		"return len(s)>0 || s[0]=='a'",
		"return len(s)==0 && s[0]=='a'",
		"return len(s)>0 && s[1]=='b'",
		"_=len(s)>0 && s[0]=='a';return s[0]=='a'",
		"_=len(s)>0 && s[0]=='a';s=\"\";return s[0]=='a'",
	} {
		write(t, dir, "main.go", "package main\nfunc check(s string)bool{"+expr+"}\nfunc main(){if check(\"ab\"){println(\"ok\")}}")
		for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
			if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("unguarded %s %v: %v %s", expr, flags, err, out)
			}
		}
	}
}

func TestStringSnapshotOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func next(n *int,s string)string{
	*n++
	if *n==1{return s}
	if *n==2{return "-"}
	return "last"
}
func main(){
	i:=0
	s:=next(&i,"first")+next(&i,"unused")+next(&i,"unused")
	if i==3 && s=="first-last"{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestStringSnapshotViews(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type label string
func main(){
	b:=make([]byte,3)
	b[0]='a';b[1]='b';b[2]='c'
	a:=string(b)
	x:=a
	l:=label(x)
	y:=l[1:]
	b[1]='z'
	if y[0]!='b' || y!="bc" {return}
	z:=y[:1]
	if z!="b" || z[0]!='b'{return}
	for range 3{
		part:=x[1:2]
		q:=part+x+part
		w:=q
		if w!="babcb"{return}
	}
	s:="a";t:=s+s
	if t=="aa"{println(y)}
}`)
	checkProfiles(t, dir, "bc\n")
}

func TestStringSnapshotBorrow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Reader(s string) int { a:=s;return len(a) }
func Forward(s string) int { return Reader(s) }
func First(a,b string) string { if len(b)==0 { return "" }; return a }
type Index int
func (i Index) Check(s string)bool{return len(s)==int(i)}
func Same(s string)bool{return s=="xxxx"}`)
	const prefix = `package main
import "example.org/check/leaf"
func local(x string)bool{return leaf.Same(x) && later(x)}
func later(x string)bool{return leaf.Forward(x)==4}
func keep(s string)string{return s}
func relay(s string)string{v:=s;return keep(v)}
func main(){
	x:="xx"
	s:=x+x
`
	write(t, dir, "main.go", prefix+`
	var i leaf.Index=4
	if len(s)>=2 && keep(s)==s && len(keep(s))==4 && local(s) && i.Check(s) && leaf.Same(s[:]) && leaf.First("ok",s[:2])=="ok" && leaf.First("ok",s)=="ok"{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
	const later = "\nfunc laterCopy(s string)string{a:=s;b:=a[:];return b}"
	write(t, dir, "main.go", prefix+"println(laterCopy(s))}"+later)
	checkProfiles(t, dir, "xxxx\n")
	for _, use := range []string{"relay(s)", "leaf.First(s,x)", "leaf.First(s,s)", "leaf.First(s[:2],s)", "leaf.First(s[:],s[:])", "laterCopy(s[1:])"} {
		write(t, dir, "main.go", prefix+"println("+use+")}"+later)
		if out, err := build(t, dir); err != nil {
			t.Fatalf("%s: %v %s", use, err, out)
		}
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "owned string cannot") || strings.Contains(out, "internal compiler error") {
			t.Fatalf("expected borrow rejection of %s: %v %s", use, err, out)
		}
	}
}

func TestSnapshotMinMax(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Clamp[T ~int | ~uint64](x, lo, hi T) T {return max(lo, min(x,hi))}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type Word uint64
func next(p *int) int {*p++; return *p}
func size(s string) int {
    a:=s+s
    x:=0
    n:=min(len(a),next(&x),next(&x),len(a))
    if x!=2 || n!=1 {return -1}
    return leaf.Clamp(len(a),-1,10)
}
func main(){
    p:=new(int)
    q:=p
    if max(*q, min(0,*p))!=0{return}
    if size("abc")==6 && size("abcdef")==10 && leaf.Clamp(Word(1<<63),0,1<<63+1)==1<<63 {println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestMinMaxAfterMove(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func main(){
    p:=new(int)
    c:=make(chan *int,1)
    c<-p
    q:=<-c
    x:=max(*q, min(0,*p))
    if x==0{println("bad")}
}`)
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "expected a live owner") {
		t.Fatalf("expected rejected operand: %v\n%s", err, out)
	}
}

func TestStringWindowCopy(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Last(b []byte) string {
	for i:=range b {
		j:=len(b)-1-i
		if b[j]!=0{
			return string(b[j:])
		}
	}
	return ""
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	b:=[]byte{'a', 'b', 'c', 0}
	middle:=string(b[1:3:3])
	end:=leaf.Last(b)
	b[1]='X'
	b[2]='Y'
	empty:=string(b[3:3])
	var none []byte
	other:=leaf.Last(none)
	if middle=="bc" && end=="c\x00" && empty=="" && other=="" {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRejectStringWindowCopy(t *testing.T) {
	for _, body := range []string{
		"return string(b[1:])",
		"for i:=range b{j:=len(b)-1-i;j--;return string(b[j:])};return string(b)",
		"for i:=range b{j:=len(b)-1-i;return string(a[j:])};return string(b)",
		"for i:=range b{j:=len(b)-1-i;b=b[:0];return string(b[j:])};return string(b)",
	} {
		dir := setup(t)
		write(t, dir, "main.go", "package main\nfunc take(a,b []byte) string{"+body+"}\nfunc main(){a:=make([]byte,1);b:=make([]byte,3);println(take(a,b))}")
		if out, err := build(t, dir); err != nil {
			t.Fatalf("ordinary build: %v %s", err, out)
		}
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
			t.Fatalf("accepted %s: %v %s", body, err, out)
		}
	}
}
