// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strings"
	"testing"
)

const stringViews = `package leaf
func Tail(s string) string {
 if len(s)>0{return s[1:]}
 return s
}
func Short(s string)string{return s[:0]}
func Strip(s,t string)string{
 if len(t)<=len(s)&&s[:len(t)]==t{return s[len(t):]}
 return s
}
`

func TestStringViews(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", stringViews)
	write(t, dir, "main.go", `package main
import (
 "example.org/check/leaf"
 "strings"
)
func tail(s string) string{
 if len(s)>=2{return s[2:]}
 return s
}
func main(){
 x:="λ"
 prefix:=x+x
 s:=prefix+"π"+prefix
 left:=strings.TrimPrefix(s,prefix)
 right:=strings.TrimSuffix(left,prefix)
 if right!="π"||strings.TrimPrefix(s,"x")!=s||strings.TrimSuffix(s,"")!=s{return}
 if leaf.Strip(s,prefix)!=left||leaf.Strip(s,s)!=""||leaf.Tail("")!=""{return}
 for range 3{
  v:=tail(left)
  w:=leaf.Tail(v)
  if v!="λλ"||len(w)!=3||leaf.Short(w)!=""{return}
 }
 if strings.Index(left,"π")==0&&strings.LastIndex(s,prefix)==6{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

// A view of a local allocation can leave the function after copying
// the projected bytes. Check direct, named and instantiated views
// along with a whole-header relay.
func TestStringViewProjection(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", stringViews+genericStringViews)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func keep(s string) string { return s }
func whole(x string)string{s:=x+x;_=len(s);return keep(s)}
func named(x string)string{s:=x+x;y:=leaf.Tail(s);return y}
func direct(x string)string{y:=x+x;return leaf.Tail(y)}
func generic(x string)string{s:=x+x;v:=leaf.Skip(s,1);return v}
func main(){
 x:=leaf.Tail("ab")
 println(whole("x"),named("hi"),direct("ab"),generic(x))
 println(len(named("")),len(direct("")),len(generic("")))
}`)
	checkProfiles(t, dir, "xx ihi bab b\n0 0 0\n")
}

func TestStringViewReject(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"escape", `func main(){x:="hi";var dst string;{s:=x+x;dst=leaf.Tail(s)};println(dst)}`},
		{"capture", `func main(){x:="hi";s:=x+x;y:=leaf.Tail(s);f:=func(){println(y)};f()}`},
		{"replace", `func main(){x:="hi";s:=x+x;y:=leaf.Tail(s);y=x;println(y)}`},
		{"length", `func main(){b:=make([]byte,8);s:=string(b);v:=leaf.Short(s);if v[0]==0{println("wrong")}}`},
		{"other parameter", `func f(x,y string)string{if len(x)>1{return x[1:]};return y};func main(){x:="a";s:=x+x;v:=f("",s);println(leaf.Tail(v))}`},
		{"forward escapes", `func f(x,y string)string{return leaf.Tail(y)};func main(){x:="a";var v string;{s:=x+x;v=f("",s)};println(v)}`},
		{"reassign", `func f(x,y string)string{x=y;return leaf.Tail(x)};func main(){x:="a";s:=x+x;v:=f("",s);println(v)}`},
		{"borrow after scope", `func f(s string)string{return leaf.Tail(s)};func main(){var v string;{x:="a";s:=x+x;v=f(s)};println(v)}`},
		{"defer", `func main(){x:="hi";s:=x+x;defer leaf.Tail(s)}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", stringViews)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+tc.src)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flag := range []string{"-gcflags=all=-N -l", "-gcflags=all=-l"} {
				if out, err := build(t, dir, "-ownership", flag); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("%s: want rejection: %v %s", flag, err, out)
				}
			}
		})
	}
}

// The wrappers deliberately precede their callees. A view may be
// forwarded across packages, but neither the cutset nor a local copy
// may become the source of the result.
func TestTrimStringViews(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "strings"
func Trim(s,t string)string{return trim(s,t)}
func trim(s,t string)string{return strings.Trim(s,t)}
func Space(s string)string{return strings.TrimSpace(s)}
`)
	var src strings.Builder
	src.WriteString(`package main
import ("strings";"example.org/check/leaf")
//go:noinline
func check(s,t,left,right,both,space string) bool {
    a:=strings.TrimLeft(s,t)
    b:=strings.TrimRight(s,t)
    c:=leaf.Trim(s,t)
    d:=leaf.Space(s)
    return a==left && b==right && c==both && d==space
}
func main(){
    x:="π"
    input:=x+"abc"+x
    cut:=x+"k"
    if leaf.Trim(input,cut)!="abc" {return}
`)
	for _, s := range []string{"", "a", "aaaa", " a b ", "a価a", "価a価", "\x00a\x00", "\xffa\x80", "\xffa�", "�ab\x80\xc0", "\u0085\u2002X\t\r\n", "\u00a0\u3000\u2028", "\t\r\n\v\f\x00 ", "\u200b a \u200b"} {
		for _, cut := range []string{"", "a", " 価a", "価", "�", "\xff", "\x00", "\t\r\n "} {
			fmt.Fprintf(&src, "if !check(%q,%q,%q,%q,%q,%q){return}\n", s, cut, strings.TrimLeft(s, cut), strings.TrimRight(s, cut), strings.Trim(s, cut), strings.TrimSpace(s))
		}
	}
	src.WriteString("println(\"pass\")}")
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, "pass\n")
}

func TestArraySnapshots(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strings"
//go:noinline
func slice(a [4]byte)string{
    return string(a[1:3:3])
}
func main(){
    var a [4]byte
    a[0]=' '
    a[1]='a'
    a[2]='b'
    a[3]=' '
    full:=string(a[:])
    short:=slice(a)
    v:=a[1:3]
    named:=string(v)
    empty:=string(a[2:2])
    a[1]='c'
    out:=strings.TrimSpace(full)
    if out=="ab"&&short==out&&named==out&&full==" ab "&&empty==""&&a[1]=='c'{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// A stack array stays live through sequential writes and growth. The
// snapshot observes earlier writes, but no write after the conversion.
func TestStackSnapshots(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func main(){
    var a [2]byte
    v:=a[:]
    a[0]='a'
    v[1]='b'
    s:=string(v)
    t:=string(a[:])
    v[0]='c'
    if s!="ab"||t!="ab"||a[0]!='c'{return}
    b:=make([]byte,1)
    b[0]='x'
    x:=b[:]
    b=append(b,'y')
    u:=string(x)
    if u=="x" && len(b)==2{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// Include every pair of adjacent bytes at both ends. A malformed
// sequence may border an encoded RuneError, an incomplete lead byte
// or a valid four-byte rune that starts at the edge of the search.
func TestTrimBytePairs(t *testing.T) {
	const cut = " \x00�\u0085\u00a0\u3000🕓"
	var want uint64
	for i := range 1 << 16 {
		x, y := byte(i), byte(i>>8)
		s := string([]byte{x, y}) + "🕓�a�🕓" + string([]byte{x, y})
		want = want*257 + uint64(len(strings.TrimLeft(s, cut)))
		want = want*257 + uint64(len(strings.TrimRight(s, cut)))
		want = want*257 + uint64(len(strings.Trim(s, cut)))
		want = want*257 + uint64(len(strings.TrimSpace(s)))
	}
	dir := setup(t)
	write(t, dir, "main.go", fmt.Sprintf(`package main
import "strings"
func main(){
    const cut=%q
    b:=make([]byte,2)
    var sum uint64
    for i:=range 1<<16 {
        b[0]=byte(i)
        b[1]=byte(i>>8)
        edge:=string(b)
        s:=edge+"🕓�a�🕓"+edge
        a:=strings.TrimLeft(s,cut)
        c:=strings.TrimRight(s,cut)
        d:=strings.Trim(s,cut)
        e:=strings.TrimSpace(s)
        sum=sum*257+uint64(len(a))
        sum=sum*257+uint64(len(c))
        sum=sum*257+uint64(len(d))
        sum=sum*257+uint64(len(e))
    }
    if sum==%d{println("ok")}
}`, cut, want))
	checkProfiles(t, dir, "ok\n")
}

func TestCutViews(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strings"
func main(){
    x:="π"
    sep:=x+x
    s:="begin"+sep+"end"
    left,right,ok:=strings.Cut(s,sep)
    if !ok||left!="begin"||right!="end"{return}
    suffix,a:=strings.CutPrefix(right,"e")
    prefix,b:=strings.CutSuffix(left,"in")
    if !a||!b||suffix!="nd"||prefix!="beg"{return}
    whole,none,c:=strings.Cut(s,"missing")
    if c||whole!=s||none!=""{return}
    empty,rest,d:=strings.Cut(s,"")
    if !d||empty!=""||rest!=s{return}
    _,last,e:=strings.Cut(s,"begin")
    if e&&len(last)==7&&right=="end"{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestCutViewReject(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"mixed local roots", `func f(s,t string)(string,string,bool){a,_,ok:=strings.Cut(s,".");_,b,_:=strings.Cut(t,".");return a,b,ok};func main(){x:=".";s:=x+x;_,b,_:=f(x,s);println(b)}`},
		{"rebound local", `func f(s,t string)string{a,_,_:=strings.Cut(s,".");a=t;return a};func main(){x:=".";s:=x+x;v:=f(x,s);println(v)}`},
		{"borrow after scope", `func f(s string)string{_,b,_:=strings.Cut(s,".");return b};func main(){var v string;{x:=".";s:=x+x;v=f(s)};println(v)}`},
		{"local result", `func f(x string)string{s:=x+x;l,_,_:=strings.Cut(s,".");return l};func main(){println(f("a."))}`},
		{"escape suffix", `func main(){x:="a.";var v string;{s:=x+x;_,w,_:=strings.Cut(s,".");v=w};println(v)}`},
		{"existing name", `func main(){x:="a.";var l string;{s:=x+x;var ok bool;l,_,ok=strings.Cut(s,".");println(ok)};println(l)}`},
		{"reassigned", `func main(){x:="a.";s:=x+x;l,r,_:=strings.Cut(s,".");l=r;println(l)}`},
		{"capture", `func main(){x:="a.";s:=x+x;_,r,_:=strings.Cut(s,".");f:=func(){println(r)};f()}`},
		{"unknown length", `func main(){x:="a.";s:=x+x;l,_,_:=strings.Cut(s,"");println(l[0])}`},
		{"mixed sources", `func f(x,y string)(string,string,bool){return x[:0],y[:0],true};func main(){x:=".";s:=x+x;_,r,_:=f(x,s);println(strings.TrimSpace(r))}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"strings\"\n"+tc.src)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, opt := range []string{"-l", "-N -l"} {
				if out, err := build(t, dir, "-ownership", "-gcflags=all="+opt); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("%s: want rejection: %v %s", opt, err, out)
				}
			}
		})
	}
}

const genericStringViews = `
func Skip[T ~string](s T, n int) T {
	if n>=0 && n<=len(s) {return s[n:]}
	return s
}
func Split[T ~string](s T)(T,T,bool){
	if len(s)>0 {return s[:1],s[1:],true}
	return s,s,false
}
`

func TestGenericStringView(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", stringViews+genericStringViews)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type title string
func last[T ~string](s T) T {return leaf.Skip(s,2)}
func tail(s string) string {return leaf.Skip(s,1)}
func main(){
	b:=make([]byte,4)
	b[0]='a'
	b[1]='b'
	b[2]='c'
	b[3]='d'
	s:=string(b)
	x:=title(s)
	b[0]='z'
	for range 3 {
		v:=last(x)
		a,c,ok:=leaf.Split(x)
		if v!="cd" || a!="a" || c!="bcd" || !ok || tail(s)!="bcd" {return}
		_,d,ok:=leaf.Split(c)
		if !ok || d!=v {return}
	}
	e:=leaf.Skip(s,len(s))
	l,r,ok:=leaf.Split(e)
	if !ok && l=="" && r=="" {println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestGenericStringViewReject(t *testing.T) {
	for _, tc := range []struct{ name, helper, body string }{
		{"escape", "", `var v string;{s:=x+x;v=leaf.Skip(s,1)};println(v)`},
		{"defer", "", `s:=x+x;defer println(leaf.Skip(s,1))`},
		{"overwrite", "", `s:=x+x;_,v,_:=leaf.Split(s);v="";println(v)`},
		{"retained tuple", "", `s:=x+x;_,v,_:=leaf.Split(s);f:=func(){println(v)};f()`},
		{"source", `func other[T ~string](a,b T) T {if len(b)>0{return b[1:]};return a}`, `s:=x+x;v:=other(x,s);println(v)`},
		{"mixed tuple", `func pair[T ~string](a,b T)(T,T,bool){return a[:0],b,true}`, `s:=x+x;_,v,_:=pair(x,s);println(v)`},
		{"changed input", `func changed[T ~string](a,b T) T {a=b;return a[:0]}`, `s:=x+x;v:=changed(x,s);println(v)`},
		{"stored", `var sink string;func store[T ~string](s T) T {sink=string(s);return s[:0]}`, `s:=x+x;v:=store(s);println(v,sink)`},
		{"bounds", "", `s:=x+x;v:=leaf.Skip(s,len(s));println(v[0])`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", stringViews+genericStringViews)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
`+tc.helper+`
func main(){x:=leaf.Tail("ab");`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestEndWindow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Trim[T ~string](s T) T {
	if len(s)>=3 { return s[1:len(s)-2] }
	return s
}
func Last(s string) string {
	if len(s)>=3 { return s[len(s)-3:len(s)-1] }
	return s
}
func Copy(p []byte) string {
	if len(p)>=3 { return string(p[len(p)-3:]) }
	return ""
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type label string
func main(){
	b:=make([]byte,5,8)
	copy(b,"abcde")
	s:=string(b)
	x:=label(s)
	t:=leaf.Trim(x)
	u:=leaf.Last(s)
	v:=leaf.Copy(b)
	b[2]='X'
	if t=="bc" && u=="cd" && v=="cde" && leaf.Trim("abc")=="" && leaf.Trim("ab")=="ab" && leaf.Last("")=="" {
		println("pass")
	}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestEndWindowReject(t *testing.T) {
	for _, tc := range []struct{ name, expr string }{
		{"too short", "s[2:len(s)-2]"},
		{"reversed", "s[len(s)-1:len(s)-2]"},
		{"negative", "s[len(s)-4:]"},
		{"different header", "s[:len(t)-1]"},
		{"overflow", "s[1:len(s)-9223372036854775807]"},
		{"narrowed", "s[:int8(len(s))-1]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func bad(s,t string)int {
	if len(s)>=3 { return len(`+tc.expr+`) }
	return 0
}
func main(){println(bad("abc",""))}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestReorderedStringView(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", stringViews+`
//go:noinline
func After(prefix, text string)string{return Strip(text,prefix)}
func Parts(i int, text string)(string,string,bool){
 if i<0 || i>len(text){return text,text[:0],false}
 return text[:i],text[i:],true
}
func Trim[T ~string](n int, text T)T{
 if n>=0 && n<=len(text){return text[n:]}
 return text
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func tail(x,y string)string{return leaf.Tail(y)}
func check(x string)bool{
 s:=x+x
 v:=tail("",s)
 p:=x+"a"
 text:=p+s
 q:=leaf.After(p,text)
 a,b,ok:=leaf.Parts(3,q)
 r:=leaf.Trim(1,b)
 return v=="bcabc" && ok && a==x && b==x && r=="bc"
}
func main(){
 if check("abc"){println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestReturnedStringChain(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "strings"
func Header(delimiter,line string)(string,string,bool) {
	trimmed:=strings.TrimSpace(line)
	key,value,ok:=strings.Cut(trimmed,delimiter)
	return key,strings.TrimSpace(value),ok
}
func Field[T ~string](s T) T {
	if len(s)==0{return s}
	t:=s[1:]
	u:=t
	return u
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type Label string
func main(){
	prefix:="  Status"
	line:=prefix+":  λπ  "
	key,v,ok:=leaf.Header(":",line)
	if !ok || key!="Status" || v!="λπ" {return}
	n:=Label(key)
	w:=leaf.Field(n)
	if w!="tatus"{return}
	k,b,found:=leaf.Header(".",v)
	if k=="λπ" && b=="" && !found {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}
