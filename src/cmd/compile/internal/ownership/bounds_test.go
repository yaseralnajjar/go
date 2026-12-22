// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestRecoverBounds(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func read(i int8)(out int){
	s:=make([]int,2)
	s[1]=12
	out=31
	defer func(){if recover()!=nil{out++}}()
	out=s[i]
	return
}
func wide(i uint64)(v int){
	var a [4]int
	a[3]=7
	defer func(){if recover()!=nil{v=9}}()
	return a[i]
}
func part(s string,i,j int)(v string){
	defer func(){if recover()!=nil{println("caught")}}()
	return s[i:j]
}
func main(){
	if read(1)!=12||read(-1)!=32||read(2)!=32||read(127)!=32{return}
	if wide(3)!=7||wide(^uint64(0))!=9||wide(4)!=9{return}
	if part("abc",0,3)!="abc"||part("abc",1,1)!=""{return}
	if part("abc",-1,2)!=""||part("abc",1,-1)!=""||part("abc",2,1)!=""||part("abc",0,4)!=""{return}
	defer func(){if recover()!=nil{println("pass")}}()
	s:=make([]int,1)
	i:=2
	_=s[i]
	println("bad")
}`)
	checkProfiles(t, dir, "caught\ncaught\ncaught\ncaught\npass\n")
}

func TestExtentScope(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"range truncation", "a:=make([]int,2);for i:=range a{a=a[:0];_=a[i]}"},
		{"range backedge", "a:=make([]int,2);for i:=range len(a){_=a[i];a=a[:0]}"},
		{"false conjunction", "if len(s)==0&&len(t)==0{return};_=s[0]"},
		{"true disjunction", "if len(s)>0||len(t)>0{_=s[0]}"},
		{"negated disjunction", "if !(len(s)>0||len(t)>0){return};_=s[0]"},
		{"mixed short circuit", "if len(s)>0&&(len(s)>1||len(t)>0){_=s[1]}"},
		{"repeated after join", "if len(s)>0&&len(s)>2{s[2]=1};_=s[0]"},
		{"shortened", "a:=make([]int,2);if len(a)>0&&len(t)>0{a=a[:0]};_=a[0]"},
		{"after guard", "if len(s)>0{s[0]=1};_=s[0]"},
		{"other branch", "if len(s)>0{s[0]=1}else{_=s[0]}"},
		{"not enough", "if len(s)>=1{_=s[1]}"},
		{"wrong name", "if len(t)>0{_=s[0]}"},
		{"range may be empty", "for i:=range t{_=t[i]};_=t[0]"},
		{"shortened in range", "v:=make([]int,1);for i:=range v{v=v[:0];_=v[0];_=i}"},
		{"other arm append", "var a []int;if len(t)>0{a=append(a,1)}else{_=a[0]}"},
		{"outer arm append", "var a []int;if len(s)>0{if len(t)>0{a=append(a,1)};_=a[0]}"},
		{"loop append", "var a []int;for range t{a=append(a,1)};_=a[0]"},
		{"append and shorten", "a:=make([]int,1);if len(s)>0{a=append(a,1);a=a[:0]};_=a[0]"},
		{"append twice", "var a []int;if len(t)>0{a=append(a,1);if len(s)>0{a=append(a,2)};_=a[1]}"},
		{"append source", "var a []int;if len(t)>0{a=append(a,s...);_=a[0]}"},
		{"conditional append", "var a []int;if len(t)>0{a=append(a,1)};_=a[0]"},
		{"append reset append", "a:=make([]int,3);if len(s)>0{a=append(a,4);a=a[:0];a=append(a,1)};_=a[1]"},
		{"nested reset", "a:=make([]int,2);if len(s)>0{a=append(a,1);if len(t)>0{a=a[:0];a=append(a,1)}};_=a[1]"},
		{"skipped refill", "a:=make([]int,2);if len(s)>0{a=a[:0];if len(t)>0{a=append(a,1)};_=a[0]}"},
		{"break before refill", "a:=make([]int,1);for range s{a=append(a,1);if len(t)>0{a=a[:0];break};a=append(a,2)};_=a[0]"},
		{"switch break", "a:=make([]int,1);switch{case len(t)>0:a=append(a,1);if len(s)>0{a=a[:0];break};a=append(a,2)};_=a[0]"},
		{"continue across reset", "a:=make([]int,1);for range s{if len(t)>0{a=a[:0];continue};_=a[0];a=append(a,2)}"},
		{"nested guard reset", "a:=make([]int,1);for range s{if len(a)==0{return};a=a[:0];_=a[0]}"},
		{"surviving arm reset", "a:=make([]int,1);for range s{if len(a)==0{return}else{a=a[:0]};_=a[0]}"},
		{"guard skips refill", "a:=make([]int,1);for range s{if len(a)==0{return};a=a[:0];if len(t)>0{a=append(a,2)}};_=a[0]"},
		{"capacity not length", "a:=make([]int,1,2);b:=a[:1];_=b[1]"},
		{"reduced capacity", "a:=make([]int,2);b:=a[:1:1];_=b[1]"},
		{"narrowed slice", "a:=make([]int,2);b:=a[1:];_=b[1]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func f(s,t []int){`+tc.body+`}
func main(){var x,y []int;f(x,y)}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v\n%s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected rejection: %v\n%s", err, out)
				}
			}
		})
	}
}

func TestRecoverStoreAndArithmetic(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Count int8
func store(s []int,i int64,x int)(ok bool){
	defer func(){if recover()!=nil{ok=false}}()
	ok=true
	s[i]=x
	return
}
func set(i uint64)(v int) {
	var a [2]int
	defer func(){if recover()!=nil{v=13}}()
	a[i]=42
	return a[0]
}
func div(x,y int64)(z int64) {
	z=11
	defer func(){if recover()!=nil{z++}}()
	z=x/y
	return
}
func rem(x,y uint8)(z uint8) {
	defer func(){if recover()!=nil{z=89}}()
	return x%y
}
func update(x int,n int)(z int) {
	z=x
	defer func(){if recover()!=nil{z++}}()
	z/=n
	z<<=n
	return
}
func left(n Count)(z int32) {
	defer func(){if recover()!=nil{z=17}}()
	return 2<<n
}
func right(x int16,n int64)(z int16) {
	defer func(){if recover()!=nil{z=18}}()
	return x>>n
}
func main(){
	s:=make([]int,2)
	if !store(s,1,4)||store(s,-1,5)||store(s,2,6)||s[0]!=0||s[1]!=4{return}
	if set(0)!=42||set(1)!=0||set(^uint64(0))!=13{return}
	if div(16,3)!=5||div(9,0)!=12||div(-1<<63,-1)!=-1<<63{return}
	if rem(8,3)!=2||rem(8,0)!=89{return}
	if update(8,0)!=9||update(8,2)!=16||update(8,-1)!=-7{return}
	if left(-128)!=17||left(2)!=8||left(32)!=0||left(127)!=0{return}
	if right(-100,-1)!=18||right(-100,3)!=-13||right(-100,1<<62)!=-1{return}
	println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestStringExtent(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func head(s string) byte{
	if len(s)==0{return 0}
	return s[0]
}
func tail(s string) string{
	if len(s)<2{return ""}
	return s[1:2]
}
func otherwise(s string)byte{
	if len(s)<=1{return 0}else{return s[1]}
}
func point(s []int)int{
	if len(s)>=2 {return s[1]}
	return 0
}
func main(){
	if head("")==0 && head("ab")=='a' && tail("a")=="" && tail("ab")=="b" &&
		otherwise("a")==0 && otherwise("ab")=='b' && point([]int{1,2})==2 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestStringExtentReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"rebound", `if len(s)!=0{s="";return s[0]};return 0`},
		{"rebound after guard", `if len(s)==0{return 0};s="";return s[0]`},
		{"short", `if len(s)<1{return 0};return s[1]`},
		{"join", `if len(s)>0{_=s[0]};return s[0]`},
		{"inner guard", `if enabled{if len(s)==0{return 0}};return s[0]`},
		{"loop", `for enabled{if len(s)==0{return 0};break};return s[0]`},
		{"else", `if len(s)>=1{return 0}else{return s[0]}`},
		{"narrow", `if len(s)==0{return 0};return s[1:2][0]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
//go:noinline
func unsafeRead(s string,enabled bool)byte{`+tc.body+`}
func main(){if unsafeRead("",false)==0{println("bad")}}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected ownership rejection: %v %s", err, out)
				}
			}
		})
	}
}

func TestRangeIndex(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func dot(s []int)int{
	sum:=0
	for i:=range s {
		for j:=range len(s) {sum+=s[i]*s[j]}
	}
	return sum
}
func check(s string) byte {
	var b byte
	for i:=range len(s) {b+=s[i]}
	return b
}
func main(){
	a:=[2]int{1,2}
	for i:=range a {a[i]++}
	if a[1]==3 && dot([]int{1,2,3})==36 && check("ab")==195 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRangeIndexReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"negative remainder", `for i:=range s{i=-1;_="ab"[i%2]}`},
		{"excess modulus", `for i:=range s{_="ab"[i%3]}`},
		{"changed key", `for i:=range s{_,i=i,-1;_="ab"[i%2]}`},
		{"unknown sign", `i:=len(t)-len(s);_="ab"[i%2]`},
		{"variable divisor", `_="ab"[uint(len(s))%uint(len(t))]`},
		{"excess trip count", "var a [2]int;for i:=range 3{_=a[i]}"},
		{"short array", "var a [1]int;var b [2]int;for i:=range b{_=a[i]}"},
		{"increment", "for i:=range s{i++;_=s[i]}"},
		{"assignment", "for i:=range s{i=len(s);_=s[i]}"},
		{"address", "for i:=range s{inc(&i);_=s[i]}"},
		{"parallel", "for i:=range s{_,i=i,len(s);_=s[i]}"},
		{"nested", "for i:=range s{for i=range 3{};_=s[i]}"},
		{"wrong direction", "if len(s)<len(t){return};for i:=range s{_=t[i]}"},
		{"wrong edge", "if len(s)!=len(t){for i:=range s{_=t[i]}}"},
		{"shorter after test", "v:=make([]int,1);if len(s)!=len(v){return};v=v[:0];for i:=range s{_=v[i]}"},
		{"longer after test", "var v []int;if len(v)!=len(t){return};v=append(v,1);for i:=range v{_=t[i]}"},
		{"sibling", "if len(s)==len(t){for i:=range s{_=t[i]}}else{for i:=range s{_=t[i]}}"},
		{"nested exit", "if len(s)>1{if len(s)!=len(t){return}};for i:=range s{_=t[i]}"},
		{"range may be empty", "for i:=range t{_=t[i]};_=t[0]"},
		{"shortened in range", "v:=make([]int,1);for i:=range v{v=v[:0];_=v[0];_=i}"},
		{"other arm append", "var a []int;if len(t)>0{a=append(a,1)}else{_=a[0]}"},
		{"outer arm append", "var a []int;if len(s)>0{if len(t)>0{a=append(a,1)};_=a[0]}"},
		{"loop append", "var a []int;for range t{a=append(a,1)};_=a[0]"},
		{"append and shorten", "a:=make([]int,1);if len(s)>0{a=append(a,1);a=a[:0]};_=a[0]"},
		{"append twice", "var a []int;if len(t)>0{a=append(a,1);if len(s)>0{a=append(a,2)};_=a[1]}"},
		{"append source", "var a []int;if len(t)>0{a=append(a,s...);_=a[0]}"},
		{"conditional append", "for i:=range 2{var v []int;if i==1{v=append(v,1)};_=v[0]}"},
		{"different header", "for i:=range s{_=t[i]}"},
		{"short view", "v:=s[:0];for i:=range s{_=v[i]}"},
		{"shadow", "for i:=range s{if i:=len(s);i>0{_=s[i]};_=i}"},
		{"modified string", `for i:=range len(k){k="";_=k[i]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func inc(p *int){*p++}
//go:noinline
func f(s,t []int,k string){`+tc.body+`}
func main(){a:=make([]int,1);var b []int;f(a,b,"x")}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected ownership rejection: %v %s", err, out)
				}
			}
		})
	}
}

func TestPlainLiterals(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Pair struct{x,y int}
func next(p *int)int{*p++;return *p}
func main(){
	i:=0
	a:=[4]Pair{3:{y:next(&i),x:next(&i)},0:{next(&i),next(&i)}}
	if a[3].y!=1 || a[3].x!=2 || a[0].x!=3 || a[0].y!=4 || a[1].x!=0 {return}
	a[3]=Pair{y:a[0].x,x:a[3].y}
	if i==4 && a[3].y==3 && a[3].x==1 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRangeLengthOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "slices"
func prefix(a,b []int)bool{
	if len(a)>len(b){return false}
	for i:=range a{if a[i]!=b[i]{return false}}
	return true
}
func startsWith(a,b string)bool{
	if len(b)>=len(a) {
		for i:=range len(a){if a[i]!=b[i]{return false}}
		return true
	}
	return false
}
func main(){
	a:=make([]int,2)
	b:=slices.Clone(a)
	if !slices.Equal(a,b){return}
	a[1]=3
	if slices.Equal(a,b)||!prefix(a[:1],b)||prefix(a,b[:1])||!startsWith("hi","hit"){return}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestGuardedIndex(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "slices"
func read(s []int,i int)int{
	if i<0||i>=len(s){return -1}
	return s[i]
}
func at(s string,i int)bool{return 0<=i&&len(s)>i&&s[i]=='b'}
func main(){
	a:=make([]int,2)
	b:=make([]int,3)
	a[1]=7
	if slices.Compare(a,b)!=1||read(a,1)!=7||read(a,-1)!=-1||read(a,2)!=-1{return}
	b[1]=7
	if slices.Compare(b,a)!=1||slices.Compare(a,b)!=-1||slices.Compare(a,a)!=0{return}
	if at("abc",1)&&!at("",0)&&!at("abc",-1){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestIndexGuardReject(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"difference below", "var a [4]int;if i<=4{_=a[i-1]}"},
		{"difference above", "var a [4]int;if i>=1{_=a[i-1]}"},
		{"difference zero", "var a [4]int;if i>=0&&i<=4{_=a[i-1]}"},
		{"difference past", "var a [4]int;if i>=1&&i<=5{_=a[i-1]}"},
		{"difference changed", "var a [4]int;if i<1||i>4{return};i--;_=a[i-1]"},
		{"difference alias", "var a [4]int;if i<1||i>4{return};inc(&i);_=a[i-1]"},
		{"negative", "if i<len(s){_=s[i]}"},
		{"exclude equality", "if i>=0&&i!=len(s){_=s[i]}"},
		{"closed plus one", "if i>=0&&i<=len(s){_=s[:i+1]}"},
		{"different generations", "if i<0{return};i=j;if i<len(s){_=s[i]}"},
		{"upper overwritten", "if len(s)<=i{return};i=j;if i>=0{_=s[i]}"},
		{"stale lower", "if i<0{return};for i<len(s){_=s[i];i--}"},
		{"stale upper", "if i>=len(s){return};for i>=0{_=s[i];i++}"},
		{"header replaced", "a:=make([]int,1);if len(a)<=i{return};a=a[:0];if i>=0{_=a[i]}"},
		{"preceding zero", "if i>=0&&len(s)>=i{_=s[i-1]}"},
		{"one past", "if i>=0&&i<=len(s){_=s[i]}"},
		{"wrong header", "if i>=0&&i<len(t){_=s[i]}"},
		{"wrong index", "if i>=0&&i<len(s){_=s[j]}"},
		{"disjunction", "if i>=0||i<len(s){_=s[i]}"},
		{"reassigned", "if i<0||i>=len(s){return};i++;_=s[i]"},
		{"alias", "if i<0||i>=len(s){return};inc(&i);_=s[i]"},
		{"sibling branch", "if i>=0&&i<len(s){_=s[i]}else{_=s[i]}"},
		{"range join", "for k:=range t{if k<len(s){_=s[k]};_=s[k]}"},
		{"range backedge", "for k:=range t{if k<len(s){_=s[k];continue};_=s[k]}"},
		{"range write", "for k:=range t{if k<len(s){k++;_=s[k]}}"},
		{"shorten", "a:=make([]int,1);if i>=0&&i<len(a){a=a[:0];_=a[i]}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func inc(x *int){*x++}
//go:noinline
func check(s,t []int,i,j int){`+tc.code+`}
func main(){s:=make([]int,1);t:=make([]int,2);check(s,t,0,1)}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership", "-gcflags=all=-N -l"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected bounds rejection: %v %s", err, out)
			}
		})
	}
}

func TestRecoverArrayBorrow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func read(p *[2]int, i int64, d int)(out int){
	defer func(){if recover()!=nil{out=-1}}()
	return p[i]/d
}
func write(p *[2]int,i uint64,v int)(ok bool){
	defer func(){if recover()!=nil{ok=false}}()
	p[i]=v
	return true
}
func main(){
	var a [2]int
	if !write(&a,1,42)||write(&a,1<<64-1,7){return}
	if read(&a,1,2)==21&&read(&a,-1,2)==-1&&read(&a,2,1)==-1&&read(&a,1,0)==-1&&a[1]==42{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRemainderIndex(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func last(i uint64)byte{return "abc"[i%3]}
func main(){
 a:=[3]int{7,8,9}
 total:=0
 for i:=range 12{total+=a[i%3]}
 println(total,last(1<<64-1),last(5))
}`)
	checkProfiles(t, dir, "96 97 99\n")
}

func TestNestedAppendLength(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func count(n int)int{
 var a []int
 total:=0
 for i:=range n{
  a=append(a,i+1)
  total+=a[0]
  if i>0{
   a=append(a,2)
   if i>1{
    a=append(a,3,4)
    total+=a[3]
   }
   total+=a[1]
  }
 }
 return total
}
func main(){if count(0)==0&&count(1)==1&&count(2)==4&&count(3)==10{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestPrecedingIndex(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func last(data []byte,i int)byte{
 if i<=0||i>len(data){return 0}
 return data[i-1]
}
func prior(s string,i int)byte{
 n:=len(s)
 if i>=1&&i<=n{return s[i-1]}
 return 0
}
func main(){
 b:=make([]byte,2,4)
 b[0]=9
 b[1]=5
 if last(b,0)==0&&last(b,-1)==0&&last(b,1)==9&&last(b,2)==5&&last(b,3)==0&&
    prior("ab",2)=='b'&&prior("ab",0)==0&&prior("ab",3)==0&&prior("ab",-1<<63)==0{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestPrecedingIndexReject(t *testing.T) {
	for _, tc := range []struct{ name, check string }{
		{"zero", "if i<0||i>len(a){return 0}"},
		{"capacity", "if i<=0||i>cap(a){return 0}"},
		{"other", "if i<=0||i>len(b){return 0}"},
		{"rebind", "if i<=0||i>len(a){return 0};a=b"},
		{"reassign", "if i<=0||i>len(a){return 0};i=0"},
		{"narrow", "if int8(i)<=0||i>len(a){return 0}"},
		{"sibling", "if i>0&&i<=len(a){return 0}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func at(a,b []byte,i int)byte{
 `+tc.check+`
 return a[i-1]
}
func main(){a:=make([]byte,1,4);b:=make([]byte,2);println(at(a,b,2))}`)
			rejectProfiles(t, dir)
		})
	}
}

// Extracting a pure subscript into a temporary can hide the proof of
// its range. Keep it visible in branches and in calls, including when
// a sibling operation has to be evaluated first.
func TestOperandIndexProof(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func add(v,w int)int{return v+w}
func inc(p *int)int{*p++;return *p}
func at(i uint8)int{
 a:=[4]int{7,8,9,10}
 j:=0
 x:=add(a[i%4],inc(&j))
 if a[i>>6]==10{x+=a[(i/2)%4]}
 return x
}
func main(){println(at(0),at(255),at(192))}
`)
	checkProfiles(t, dir, "8 21 15\n")
}

// The dividend can be negative. The constant divisor makes it safe
// to repeat the remainder operation, but its result still needs a
// bounds check. A changing operand must be evaluated exactly once.
func TestOperandIndexGuard(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func inc(p *int)int{*p++;print("inc/");return *p}
func at(i int)(v int){
 defer func(){if recover()!=nil{v=-1}}()
 a:=[3]int{10,20,30}
 return a[i%3]+a[inc(&i)%3]
}
func main(){println(at(-2));println(at(-1));println(at(0));println(at(1))}
`)
	checkProfiles(t, dir, "inc/-1\ninc/20\ninc/40\ninc/60\n")
}

func TestDerivedShiftCount(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type count int8
func split(x uint64) uint64 {
	var b [8]byte
	for i := range b {
		b[i] = byte(x >> (8*i))
	}
	var y uint64
	for i := range b {
		n := count(i*8)
		y |= uint64(b[i]) << n
	}
	return y
}
func wide(x int64) int64 {
	var y int64
	for i := range 3 {
		v := x
		v >>= 64+i
		y += v
	}
	return y
}
func main() {
	const x = 0xfedcba9876543210
	if split(x) == x && wide(-2) == -3 && wide(2) == 0 {
		println("ok")
	}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestDerivedShiftPanic(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func overflow() {
	defer func(){ if recover() != nil { println("overflow") } }()
	for i := range 17 {
		n := int8(i)*8
		_ = 1 << n
	}
}
func change() {
	defer func(){ if recover() != nil { println("changed") } }()
	for i := range 2 {
		n := 8*i
		if i != 0 { n = -1 }
		_ = 1 >> n
	}
}
func main(){overflow(); change()}`)
	checkProfiles(t, dir, "overflow\nchanged\n")
}
