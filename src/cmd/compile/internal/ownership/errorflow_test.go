// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestErrorFlow(t *testing.T) {
	for _, tc := range []struct{ name, wrap string }{
		{"direct", `func wrap(n int)(int,error){return read(n)}`},
		{"binding", `func wrap(n int)(int,error){v,err:=read(n);return v,err}`},
		{"branch", `func wrap(n int)(int,error){v,err:=read(n);if err!=nil{return v,err};return v,nil}`},
		{"repeated", `func wrap(n int)(int,error){v,err:=read(n);if n<0{return 2,err};return v,err}`},
		{"chain", `func wrap(n int)(int,error){if n==0{return one(n)};return two(n)}
        func two(n int)(int,error){return one(n)}
        func one(n int)(int,error){return read(n)}`},
		{"single", `func check(n int)error{return validate(n)}
        func verify(n int)error{e:=check(n);return e}
        func wrap(n int)(int,error){if e:=verify(n);e!=nil{if e.Error()!="invalid"{return 0,e}};return read(n)}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", readWithError+tc.wrap+`
func main(){
    a,x:=wrap(0)
    if a!=1 || x==nil || x.Error()!=""{return}
    b,y:=wrap(-1)
    if b!=2 || y==nil || y.Error()!="negative"{return}
    c,z:=wrap(42)
    if c==42 && z==nil && calls==3{println("pass")}
}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestErrorFlowImports(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", exportedErrors)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Decode(s string)(leaf.ID,error){return leaf.Parse(s)}
func Count(a,b *int)(int,error){n,e:=leaf.Count(a,b);if e!=nil{return 0,e};return n,nil}
func Validate(n int)error{return leaf.Validate(n)}
`)
	write(t, dir, "main.go", `package main
import("example.org/check/mid";"example.org/check/leaf")
func parse(s string)(leaf.ID,error){return mid.Decode(s)}
func main(){
    a,e:=parse("abcdefghijklmnop")
    if e!=nil||a[15]!='p'{return}
    b,f:=parse("x")
    if f==nil||f.Error()!="length"||b!=(leaf.ID{}){return}
    p:=2
    n,g:=mid.Count(&p,&p)
    if g!=nil||n!=4{return}
    if h:=mid.Validate(-1);h!=nil&&h.Error()==""{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestErrorFlowReject(t *testing.T) {
	for _, tc := range []struct{ name, wrap string }{
		{"reassigned cycle", `func wrap(n int)(int,error){v,e:=read(n);if n>0{v,e=wrap(n-1)};return v,e}`},
		{"reassigned unknown", `func wrap(n int)(int,error){v,e:=read(n);e=dynamic("bad");return v,e}
        func dynamic(s string)error{return errors.New(s)}`},
		{"reassigned guard", `func wrap(n int)(int,error){v,e:=read(n);if e!=nil{_,e=read(1);println(e.Error())};return v,e}`},
		{"reassigned loop", `func wrap(n int)(int,error){v,e:=read(n);if e!=nil{for range 2{println(e.Error());e=nil}};return v,e}`},
		{"reassigned branch", `func wrap(n int)(int,error){v,e:=read(n);if e==nil{return v,nil};if n==0{e=nil};println(e.Error());return v,e}`},
		{"address", `func wrap(n int)(int,error){v,e:=read(n);p:=&e;*p=nil;return v,e}`},
		{"capture", `func wrap(n int)(int,error){v,e:=read(n);f:=func(){e=nil};f();return v,e}`},
		{"indirect", `func wrap(n int)(int,error){f:=read;if n<0{f=nil};return f(n)}`},
		{"cycle", `func wrap(n int)(int,error){if n==0{return read(n)};return again(n-1)}
        func again(n int)(int,error){return wrap(n)}`},
		{"dynamic", `func wrap(n int)(int,error){if n==0{return read(n)};return n,dynamic("error")}
        func dynamic(s string)error{return errors.New(s)}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", readWithError+tc.wrap+`
func main(){a,e:=wrap(0);if a==1&&e==nil{println("ok")}}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, args := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, args...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected ownership rejection: %v %s", err, out)
				}
			}
		})
	}
}

func TestErrorGuards(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{"both", `if e!=nil && f!=nil {return e.Error()==f.Error()};return false`, true},
		{"both false", `if e==nil || f==nil{return false};return e.Error()==f.Error()`, true},
		{"false else", `if e==nil || f==nil{return false}else{return e.Error()==f.Error()}`, true},
		{"negated", `if !(e==nil || f==nil){return e.Error()==f.Error()};return false`, true},
		{"negated return", `if !(e!=nil&&f!=nil){return false};return e.Error()==f.Error()`, true},
		{"conditional", `return e!=nil && f!=nil && e.Error()==f.Error()`, true},
		{"mixed", `return e!=nil && (f==nil || e.Error()!=f.Error())==false`, true},
		{"shadow", `if e==nil{return false};if e!=nil&&f!=nil{if f.Error()!=e.Error(){return false}};return f!=nil && f.Error()==e.Error()`, true},
		{"independent branches", `if i<0{if e==nil{return false}}else{if e==nil{return false}};return f!=nil && e.Error()==f.Error()`, true},
		{"switch exits", `switch{case e==nil:return false;case f==nil:return false};return e.Error()==f.Error()`, true},
		{"switch body", `switch{case e!=nil && f!=nil:return e.Error()==f.Error()};return false`, true},
		{"reset exits", `if e==nil{return false};if f==nil{e=nil;return false};return e.Error()==f.Error()`, true},
		{"guarded break", `for{if e==nil{return false};break};return f!=nil && e.Error()==f.Error()`, true},
		{"unguarded join", `if i<0{if e==nil{return false}};return f!=nil&&e.Error()==""`, false},
		{"unguarded break", `for{if i==0{break};if e==nil{return false};break};return f!=nil&&e.Error()==""`, false},
		{"fallthrough", `switch{case i==0:fallthrough;case e!=nil:return f!=nil&&e.Error()==""};return false`, false},
		{"tuple reset", `if e==nil{return false};if j<0{_,e=read(1)};return f!=nil&&e.Error()==""`, false},
		{"wrong conjunction", `if e==nil&&f==nil{return false};return e.Error()==f.Error()`, false},
		{"wrong disjunction", `if e!=nil||f!=nil{return e.Error()==f.Error()};return false`, false},
		{"wrong negation", `if !(e!=nil&&f!=nil){return e.Error()==f.Error()};return false`, false},
		{"not dominated", `if e!=nil&&f!=nil{if e.Error()==f.Error(){return true}};return e.Error()==f.Error()`, false},
		{"escaped proof", `if e!=nil&&f!=nil&&e.Error()!=f.Error(){return false};return e.Error()==f.Error()`, false},
		{"partial proof", `if e!=nil&&f!=nil||e!=nil{return e.Error()==f.Error()};return false`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", readWithError+`
func same(i,j int)bool{
    _,e:=read(i)
    _,f:=read(j)
`+tc.body+`
}
func main(){
    for i:=range 3{for j:=range 3{
        if same(i-1,j-1)!=(i==j&&i!=2){return}
    }}
    println("pass")
}`)
			if tc.want {
				checkProfiles(t, dir, "pass\n")
				return
			}
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, args := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, args...); err == nil || !strings.Contains(out, "error result requires a nil test") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected missing presence proof: %v %s", err, out)
				}
			}
		})
	}
}

func TestErrorDiscards(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", readWithError+`
func wrap(n int)(int,error){return read(n)}
func main(){
    validate(1)
    _=validate(-1)
    read(1)
    wrap(-1)
    v,_:=wrap(2)
    if v!=2{return}
    v,_=wrap(0)
    if v!=1{return}
    _,_=wrap(1)
    _,err:=wrap(-1)
    _=err
    if calls==6{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestErrorDiscardImports(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", exportedErrors)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
    a,b:=2,3
    leaf.Change(&a,&b)
    if a!=4{return}
    leaf.Validate(-1)
    id,e:=leaf.Parse("")
    _=id
    _=e
    v,_:=leaf.Count(&a,&b)
    if v==7{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestErrorLoopGuards(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"continue", `for i:=range 5{_,e:=read(i-1);if e==nil{continue};if e.Error()=="negative"{found++}}`},
		{"break", `for i:=0;i<6;i++{_,e:=read(i-1);if e==nil{break};if e.Error()=="negative"{found++}}`},
		{"condition", `for i:=range 4{_,e:=read(i-1);for j:=0;e!=nil&&j<1;j++{if e.Error()=="negative"{found++}}}`},
		{"nested", `for i:=range 5{_,e:=read(i-1);if e==nil{continue};for j:=range 4{_,f:=read(j-1);if f==nil{break};if f.Error()!=e.Error(){continue};if e.Error()=="negative"{found++}}}`},
		{"block", `{_,e:=read(-1);if e==nil{return};if e.Error()=="negative"{found++}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", readWithError+"func main(){found:=0;"+tc.body+`;if found==1{println("pass")}}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestErrorLoopGuardReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"after loop", `for range 2{if e==nil{break}};if e.Error()==""{return}`},
		{"nested break", `for range 2{for range 3{if e==nil{break}};if e.Error()==""{return}}`},
		{"wrong continue", `for range 2{if e!=nil{continue};if e.Error()==""{return}}`},
		{"unrelated exit", `for i:=range 2{if i==0&&e==nil{break};if e.Error()==""{return}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", readWithError+"func main(){_,e:=read(1);"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "error result requires a nil test") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected missing presence proof: %v %s", err, out)
			}
		})
	}
}

func TestErrorReuse(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"parallel", `v,e:=read(1);if e!=nil{return 0,e};v,e=read(i);return v,e`},
		{"short declaration", `v,e:=read(1);if e!=nil||v!=1{return 0,e};w,e:=read(i);return w,e`},
		{"alternate", `e:=validate(-1);e=nil;if e!=nil{return 0,e};v,e:=read(i);return v,e`},
		{"reset", `v,e:=read(i);if i>0{e=errors.New("other");e=nil};return v,e`},
		{"new guard", `v,e:=read(2);v,e=read(i);if e!=nil&&e.Error()=="negative"{return 2,e};return v,e`},
		{"loop", `v,e:=read(1);for j:=range 3{v,e=read(i+2-j);if e==nil{continue};if e.Error()=="negative"{break}};return v,e`},
		{"nested binding", `v,e:=read(i);if e!=nil{if _,e:=read(-1);e==nil||e.Error()!="negative"{return 0,e}};return v,e`},
		{"independent guards", `v,e:=read(i);f:=validate(-1);if f!=nil{e=nil;v,e=read(i);if f.Error()!="invalid"{return 0,f}};return v,e`},
		{"read before reset", `v,e:=read(i);if e!=nil{if e.Error()=="wrong"{return 0,nil};e=nil;v,e=read(i)};return v,e`},
		{"read before next call", `v,e:=read(i);if e==nil{return v,nil};if e.Error()=="wrong"{return 0,nil};v,e=read(i);return v,e`},
		{"named reuse", `v,e:=read(1);v,e=read(i);return v,e`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			sig := "(int,error)"
			if tc.name == "named reuse" {
				sig = "(n int,err error)"
			}
			write(t, dir, "main.go", readWithError+"func wrap(i int)"+sig+"{"+tc.body+`}
func main(){
    a,e:=wrap(3)
    if e!=nil||a!=3{return}
    b,f:=wrap(-1)
    if f==nil||f.Error()!="negative"||b!=2{return}
    c,g:=wrap(0)
    if g!=nil&&g.Error()==""&&c==1{println("pass")}
}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

const errorRecord = readWithError + `
type result struct { n int; err error }
`

func TestErrorRecord(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"parallel declarations", `a,b:=result{n:1,err:errors.New("before")},result{n:2}
old,a:=a,b
a.n,a.err=read(3)
if a.err!=nil||a.n!=3||old.n!=1||old.err==nil||old.err.Error()!="before"{return}`},
		{"nested tuple", `var r struct{ rows [3]result }
r.rows[2].n,r.rows[2].err=read(-1)
if r.rows[2].err==nil{return}
r.rows[0].n,r.rows[0].err=read(3)
if r.rows[0].err!=nil||r.rows[0].n!=3||r.rows[2].n!=2||r.rows[2].err.Error()!="negative"{return}`},
		{"loop zero", `for i:=range 3 {
 var r result
 if r.err!=nil{return}
 r.n,r.err=read(-i)
 if r.err==nil{return}
 if i==0&&r.err.Error()!=""{return}
}`},
		{"array", `var a [9]error
a[7]=validate(-1)
if a[7]==nil{return}
a[3]=nil
if a[7].Error()!="invalid"||a[3]!=nil{return}`},
		{"heap", `r:=new(result)
r.n,r.err=read(0)
if r.err==nil||r.err.Error()!=""||r.n!=1{return}`},
		{"owners", `type state struct{r result; p *int; b []byte}
s:=state{r:result{n:3,err:errors.New("before")},p:new(int),b:make([]byte,4)}
if s.r.err==nil||s.r.err.Error()!="before"{return}
*s.p=s.r.n
s.b[0]=9
s.r.n,s.r.err=read(-1)
if s.r.err==nil||s.r.err.Error()!="negative"||*s.p!=3||s.b[0]!=9{return}`},
		{"move", `var r result
r.n,r.err=read(-1)
s:=r
if s.err==nil||s.err.Error()!="negative"||s.n!=2{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", errorRecord+"func main(){"+tc.body+`
println("pass")}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestErrorRecordReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"other element", `if a[0].err!=nil{println(a[1].err.Error())}`},
		{"tuple kill", `if a[0].err!=nil{a[0].n,a[0].err=read(1);println(a[0].err.Error())}`},
		{"loop kill", `if a[0].err!=nil{for range 2{println(a[0].err.Error());a[0].err=nil}}`},
		{"address", `p:=&a[0].err;if a[0].err!=nil{*p=nil;println(a[0].err.Error())}`},
		{"index", `i:=calls%2;if a[0].err!=nil{a[i].err=nil;println(a[0].err.Error())}`},
		{"capture", `f:=func(){a[0].err=nil};if a[0].err!=nil{f();println(a[0].err.Error())}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", errorRecord+"func main(){var a [2]result;a[0].n,a[0].err=read(-1);"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}
