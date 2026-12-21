// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const nestedInputs = `package main
//go:noinline
func cell(n int)*int{p:=new(int);*p=n;return p}
//go:noinline
func next(n *int)*int{*n++;p:=new(int);*p=*n;return p}
//go:noinline
func step(n *int)int{*n++;return *n}
//go:noinline
func digit(p *int)int{return *p}
//go:noinline
func mix(a int,b *int,c int,d *int)int{return a*1000+*b*100+c*10+*d}
//go:noinline
func pair(a,b int)int{return a*10+b}
func data()[]byte{return make([]byte,2)}
func text()string{b:=[]byte{65,66};return string(b)}
`

func TestNestedOwnerInputs(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"shared reads", `func both(a,b,c *int)int{*a++;return *b+*c};func main(){p:=cell(2);n:=both(cell(1),p,p);*p++;if n==4&&*p==3{println("pass")}}`},
		{"local reborrow", `func inc(p *int)int{q:=p;*q++;return *p};func main(){n:=pair(inc(cell(1)),digit(cell(2)));if n==22{println("pass")}}`},
		{"leading scalar", `func main(){i:=0;x:=mix(step(&i),next(&i),step(&i),next(&i));if i==4 && x==1234{println("pass")}}`},
		{"literal", `func main(){i:=0;x:=mix(4,next(&i),2,next(&i));if i==2 && x==4122{println("pass")}}`},
		{"ordinary read", `func main(){i:=0;x:=mix(i,next(&i),i,next(&i));if i==2 && x==2122{println("pass")}}`},
		{"outer owner", `func main(){i:=0;x:=mix(1,next(&i),digit(next(&i)),next(&i));if i==3 && x==1123{println("pass")}}`},
		{"nested readers", `func main(){i:=0;x:=pair(digit(next(&i)),digit(next(&i)));if i==2 && x==12{println("pass")}}`},
		{"binary", `func main(){i:=0;x:=*next(&i)*10+*next(&i);if i==2 && x==12{println("pass")}}`},
		{"nested binary", `func main(){i:=0;x:=pair(digit(next(&i))+step(&i),*next(&i)+step(&i));if i==4 && x==37{println("pass")}}`},
		{"return", `func sum(i *int)int{return digit(next(i))*10+step(i)};func main(){n:=0;if sum(&n)==12 && n==2{println("pass")}}`},
		{"if", `func main(){n:=0;if pair(digit(next(&n)),*next(&n))==12{println("pass")}}`},
		{"types", `func main(){x:=int64(len(text())+cap(data()))+int64(*cell(38));if x==42{println("pass")}}`},
		{"loop", `func main(){i,x:=0,0;for range 16{x=pair(*next(&i),digit(next(&i)))};if i==32 && x==342{println("pass")}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", nestedInputs+tc.body)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestNestedParallel(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"short declaration", `func main(){i:=0;a,b,c:=step(&i),digit(next(&i)),*next(&i);if a==1&&b==2&&c==3&&i==3{println("pass")}}`},
		{"assignment", `func main(){i:=0;var a,b int;a,b=step(&i),digit(next(&i));if a==1&&b==2&&i==2{println("pass")}}`},
		{"same destination", `func main(){i:=0;a:=0;a,_,a=digit(next(&i)),step(&i),*next(&i);if a==3&&i==3{println("pass")}}`},
		{"capture read", `func main(){i:=0;a,b:=i,digit(next(&i));if a==1&&b==1&&i==1{println("pass")}}`},
		{"return", `func values(i *int)(int,int){return step(i),digit(next(i))};func main(){i:=0;a,b:=values(&i);if a==1&&b==2&&i==2{println("pass")}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", nestedInputs+tc.body)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestNestedLogical(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"and", `func main(){i:=0;ok:=digit(next(&i))==2&&digit(next(&i))==2;if !ok&&i==1{println("pass")}}`},
		{"or", `func main(){i:=0;ok:=digit(next(&i))==1||digit(next(&i))==2;if ok&&i==1{println("pass")}}`},
		{"both", `func main(){i:=0;ok:=digit(next(&i))==1&&digit(next(&i))==2;if ok&&i==2{println("pass")}}`},
		{"nested", `func main(){i:=0;if (step(&i)==1||digit(next(&i))==4) && (digit(next(&i))==3||digit(next(&i))==3){if i==3{println("pass")}}}`},
		{"return", `func test(n *int)bool{return digit(next(n))==1&&*next(n)==2};func main(){i:=0;if test(&i)&&i==2{println("pass")}}`},
		{"defined", `type B bool;func test(p *int)B{return *p>0};func main(){i:=0;var ok B;ok=test(next(&i))||test(next(&i));if ok{if i==1{println("pass")}}}`},
		{"assignment", `func main(){i:=0;ok:=true;ok=digit(next(&i))==0||ok;if ok&&i==1{println("pass")}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", nestedInputs+tc.body)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestNestedOwnerReject(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"moved owner", `func main(){p:=cell(1);c:=make(chan *int,1);c<-p;n:=pair(digit(cell(2)),
        digit(p))
        if n==21{println("ok")}}`, "live owner"},
		{"move from borrow", `func pass(p *int)int{q:=p;*q=1;c:=make(chan *int,1);c<-q;return 4};func main(){n:=pair(pass(cell(1)),digit(cell(2)));if n==42{println("ok")}}`, "cannot move"},
		{"escape", `var saved *int;func keep(p *int)int{saved=p;return *p};func main(){n:=pair(keep(cell(1)),digit(cell(2)));if n==12&&*saved==1{println("ok")}}`, "package variable saved of type *int"},
		{"alias write", `func both(a,b,c *int)int{*b++;return *a+*c};func main(){p:=cell(2);n:=both(cell(1),p,p);if n>0{println("ok")}}`, "overlapping exclusive borrows in call"},
		{"mutable return", `var target int;func alias(n int)*int{target=n;return &target};func main(){n:=pair(digit(alias(1)),digit(cell(2)));if n>0{println("ok")}}`, "cannot return a borrow or stack owner"},
		{"closure capture", `func retain(p *int)func()int{return func()int{*p++;return *p}};func main(){f:=retain(cell(1));if f()>0{println("ok")}}`, "borrowed closure argument requires a stable local or constant"},
		{"deferred argument", `func show(p *int){if *p>0{println("ok")}};func main(){defer show(cell(1))}`, "expected a borrow of live storage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", nestedInputs+tc.body)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, args := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				out, err := build(t, dir, args...)
				if tc.name == "moved owner" && !strings.Contains(out, "main.go:17:") {
					t.Errorf("diagnostic missed inner call: %s", out)
				}
				if err == nil || !strings.Contains(out, "ownership:") || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
					t.Errorf("expected ownership rejection %q: %v %s", tc.want, err, out)
				}
			}
		})
	}
}

func TestOwnedStringComparison(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Copy(x string)string{return x+x}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func next(p *int)string{
 *p++
 if *p==1{return leaf.Copy("a")}
 return leaf.Copy("b")
}
func main(){
 i:=0
 if next(&i)>=next(&i)||i!=2{return}
 if i==2&&leaf.Copy("a")=="aa"||next(&i)=="bb"{
  if i!=2{return}
 }
 a,b:=leaf.Copy("x")=="xx","bb"==leaf.Copy("b")
 if !a||!b||i!=2{return}
 if leaf.Copy("a")==leaf.Copy("b"){return}
 println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}
