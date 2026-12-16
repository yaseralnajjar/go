// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const loanHelpers = `package main
//go:noinline
func cell(v int)*int{p:=new(int);*p=v;return p}
func add(p *int,v int){*p+=v}
`

func TestJoinedLoans(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"branch", `
func read(b bool)int{
 a:=cell(1);bptr:=cell(2)
 var q *int
 if b{q=a}else{q=bptr}
 add(q,10)
 return *a*100+*bptr
}
func main(){if read(true)==1102&&read(false)==112{println("ok")}}`},
		{"update", `
func read(b bool)int{
 a:=new(int);bptr:=new(int)
 q:=a
 if b{q=bptr}
 *q=3
 *a++
 return *a*10+*bptr
}
func main(){if read(true)==13&&read(false)==40{println("ok")}}`},
		{"loop", `
func main(){
 a:=cell(1);b:=cell(2)
 q:=a
 for i:=range 8{
  *q++
  if i%2==0{q=b;continue}
  q=a
 }
 if *q==5&&*a==5&&*b==6{println("ok")}
}`},
		{"switch", `
func read(i int)int{
 a:=new(int);b:=new(int);c:=new(int)
 var q *int
 switch i{case 0:q=a;case 1:q=b;default:q=c}
 *q=9
 return *a*100+*b*10+*c
}
func main(){if read(0)==900&&read(1)==90&&read(2)==9{println("ok")}}`},
		{"field", `
type pair struct{x,y int}
func f(b bool)int{
 a:=new(pair);c:=new(pair)
 q:=a
 if b{q=c}
 q.y=4
 q.x=q.y+1
 return a.x+c.y
}
func main(){if f(true)==4&&f(false)==5{println("ok")}}`},
		{"rebind", `
func main(){
 a:=cell(1);b:=cell(2)
 q:=a;*q++
 a=cell(3)
 q=b;*q++
 if *a==3&&*b==3{println("ok")}
}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", loanHelpers+tc.src)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestJoinedLoanReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"uninitialized", "var q *int;if flag{q=a}else if *a==1{q=b};*q++"},
		{"replace", "q:=a;if flag{q=b};a=cell(3);*q++"},
		{"overlap", "q:=a;if flag{q=b};add(a,1);add(q,1)"},
		{"same statement", "q:=a;if flag{q=b};*q+=*a"},
		{"loop", "q:=a;for i:=range 3{if i==1{q=b};*q++;b=cell(i)}"},
		{"alias", "q:=a;if flag{q=b};r:=a;add(r,1);*q++"},
		{"second loan", "q:=a;if flag{q=b};r:=b;if flag{r=a};*q++;*r++"},
		{"capture", "q:=a;if flag{q=b};f:=func(){*q++};f()"},
		{"defer", "q:=a;if flag{q=b};defer add(q,1)"},
		{"go", "q:=a;if flag{q=b};go add(q,1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", loanHelpers+"func read(flag bool)int{a:=cell(1);b:=cell(2);"+tc.body+";return *a+*b}\nfunc main(){_=read(false)}")
			rejectJoined(t, dir, tc.body, "ownership:")
		})
	}
}

func TestJoinedLoanEffects(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Read(a,b *int,left bool)int{
 q:=a
 if !left{q=b}
 return *q
}
func Write(a,b *int,left bool){
 var q *int
 if left{q=a}else{q=b}
 change(q)
}
func change(p *int){*p++}
`)
	const body = `package main
import "example.org/check/leaf"
func wrapper(a,b *int,left bool){leaf.Write(a,b,left)}
func choose[T ~int](p,q *T,flag bool){
 a:=p
 if flag {a=q}
 *a+=2
}
func main(){
 x:=new(int)
 y:=new(int)
`
	write(t, dir, "main.go", body+`
 wrapper(x,y,true)
 wrapper(x,y,false)
 choose(x,y,false)
 if leaf.Read(x,x,false)==3&&leaf.Read(y,y,true)==1{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
	for _, call := range []string{"leaf.Write(x,x,false)", "wrapper(y,y,true)", "choose(x,x,false)"} {
		write(t, dir, "main.go", body+"*x=0;*y=0;"+call+"}")
		rejectJoined(t, dir, call, "overlapping exclusive borrows")
	}
}

func TestJoinedPlaces(t *testing.T) {
	const header = `package main
type node struct{a,b,c int}
func add(v *int){*v++}
`
	dir := setup(t)
	write(t, dir, "main.go", header+`
func pick(p *node,flag bool)int{
 q:=&p.a
 if flag{q=&p.b}
 p.c=7
 add(q)
 return p.a+p.b*2+p.c
}
func array(flag bool)int{
 p:=new([3]int)
 q:=&p[0]
 if flag{q=&p[1]}
 p[2]=10
 *q=2
 return p[0]+3*p[1]+p[2]
}
func main(){
 x:=new(node)
 if pick(x,true)==9&&pick(x,false)==10&&array(true)==16&&array(false)==12{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
	for _, body := range []string{
		"q:=&p.a;if flag{q=&p.b};p.b++;*q++",
		"q:=&p.a;if flag{q=&p.b};*q=p.a",
		"q:=&p.a;if flag{q=&p.b};r:=&p.b;add(q);add(r)",
		"a:=new([3]int);q:=&a[0];if flag{q=&a[1]};a[1]++;add(q)",
		"a:=new([3]int);q:=&a[0];if flag{q=&a[1]};a[i]++;add(q)",
	} {
		write(t, dir, "main.go", header+"func f(p *node,flag bool,i int){"+body+"}\nfunc main(){p:=new(node);f(p,true,1)}")
		rejectJoined(t, dir, body, "ownership:")
	}
}

func TestJoinedSliceElements(t *testing.T) {
	const header = `package main
func add(p *int){*p++}
`
	dir := setup(t)
	write(t, dir, "main.go", header+`
func update(s []int, second bool){
 if len(s)<3{return}
 q:=&s[0]
 if second{q=&s[1]}
 s[2]++
 add(q)
}
func run(second bool)int{
 s:=make([]int,3)
 var q *int
 if second{q=&s[1]}else{q=&s[0]}
 s[2]=4
 *q=2
 update(s,!second)
 return 100*s[2]+10*s[1]+s[0]
}
func main(){if run(false)==512&&run(true)==521{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
	for _, body := range []string{
		"q:=&s[0];if flag{q=&s[1]};s[1]++;add(q)",
		"q:=&s[0];if flag{q=&s[1]};s[i]++;add(q)",
		"q:=&s[0];if flag{q=&s[1]};s=append(s,1);add(q)",
		"v:=s[:];q:=&s[0];if flag{q=&s[1]};v[1]++;add(q)",
		"r:=&s[0];q:=&s[0];if flag{q=&s[1]};*r++;add(q)",
		"q:=&s[0];if flag{q=&s[1]};clear(s);add(q)",
	} {
		write(t, dir, "main.go", header+"func f(flag bool,i int){s:=make([]int,3);"+body+"}\nfunc main(){f(true,1)}")
		rejectJoined(t, dir, body, "ownership:")
	}
}

func TestJoinedStackSlots(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", loanHelpers+`
func first(flag bool)int{
 x:=1;y:=2
 p:=&x
 if flag{p=&y}
 add(p,10)
 return x*100+y
}
func loop()int{
 var x,y int
 var p *int
 for i:=range 9{
  if i%2==0{p=&x}else{p=&y}
  *p++
 }
 return x*10+y
}
func mixed(flag bool)int{
 x:=1
 y:=cell(2)
 p:=&x
 if flag{p=y}
 *p++
 return x+*y
}
func main(){
 x:=1;y:=2;p:=&x;p=&y;*p++
 if *p==3&&first(true)==112&&first(false)==1102&&loop()==54&&mixed(true)==4&&mixed(false)==4{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestJoinedPointerSlice(t *testing.T) {
	const start = `
func f(flag bool)int{
 var s []*int
 s=append(s,cell(1))
 s=append(s,cell(2))
 s=append(s,cell(3))
`
	dir := setup(t)
	write(t, dir, "main.go", loanHelpers+start+`
 q:=s[0]
 if flag{q=s[1]}
 s=append(s,cell(4))
 s[2]=cell(9)
 add(q,5)
 q=s[2]
 s[0]=cell(7)
 *q++
 return *s[0]*100+*s[1]*10+*s[2]
}
func main(){if f(false)==730&&f(true)==780{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
	for _, body := range []string{
		"q:=s[0];if flag{q=s[1]};s[1]=cell(4);*q++",
		"q:=s[0];if flag{q=s[1]};s=s[:1];add(q,1)",
		"var q *int;if flag{q=s[0]}else{q=s[1]};s[0]=new(int);*q++",
		"q:=s[0];for _,v:=range s{q=s[1];*q+=*v}",
	} {
		write(t, dir, "main.go", loanHelpers+start+body+";return *s[0]}\nfunc main(){_=f(true)}")
		rejectJoined(t, dir, body, "ownership:")
	}
}

func rejectJoined(t *testing.T, dir, body, want string) {
	t.Helper()
	if out, err := build(t, dir); err != nil {
		t.Fatalf("ordinary %s: %v %s", body, err, out)
	}
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, want) || strings.Contains(out, "internal compiler error") {
		t.Errorf("%s: want %q: %v %s", body, want, err, out)
	}
}

const sliceSelector = `package leaf
func Select(a,b []int, pick bool)int {
 var s []int
 if pick{s=a}else{s=b}
 sum:=0
 for i,v:=range s{
  s[i]=v+1
  sum+=v
 }
 return sum
}
`

func TestJoinedSlice(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", sliceSelector)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func choose(i int)int{
 a:=[]int{10,20}
 b:=[]int{30}
 c:=[]int{40,50,60}
 var s []int
 switch i{case 0:s=a;case 1:s=b;default:s=c}
 if len(s)>1{s[1]++}
 n:=len(s)
 a[0]=11
 return n*100+a[1]+c[1]
}
func main(){
 a:=[]int{1,2}
 b:=[]int{3,4,5}
 if leaf.Select(a,b,true)!=3||a[0]!=2||b[0]!=3{return}
 if leaf.Select(a,b,false)!=12||a[1]!=3||b[0]!=4||b[2]!=6{return}
 if leaf.Select(nil,b,true)!=0{return}
 if choose(0)==271&&choose(1)==170&&choose(2)==371{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestJoinedSliceReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"old length", "s=a;n:=len(s);if flag{s=b};if n>2{s[2]=9}"},
		{"old capacity", "s=a;if cap(s)>2{s=b;s[2]=9}"},
		{"range header", "s=a;for i:=range s{s=b;s[i]=1}"},
		{"empty", "if flag{s=a}else if len(b)>0{s=b};touch(s)"},
		{"later_header", "if flag{s=a}else{s=b};if len(s)>2{s=b;s[2]=1}"},
		{"loop_header", "for i:=range 2{if i==0{s=a}else{s=b};touch(s)}"},
		{"growth", "if flag{s=a}else{s=b};a=append(a,9);touch(s)"},
		{"range_growth", "if flag{s=a}else{s=b};for _,v:=range s{b=append(b,v)}"},
		{"alias", "t:=a;if flag{s=a}else{s=b};touch(t);touch(s)"},
		{"overlap", "if flag{s=a}else{s=b};touch(a);touch(s)"},
		{"same_statement", "if flag{s=a}else{s=b};both(a,s)"},
		{"address", "p:=&a[0];if flag{s=a}else{s=b};*p=32;touch(s)"},
		{"nested", "if flag{s=a}else{s=b};t:=s;touch(t)"},
		{"deferred", "if flag{s=a}else{s=b};defer touch(s)"},
		{"capture", "if flag{s=a}else{s=b};f:=func(){touch(s)};f()"},
		{"worker", "if flag{s=a}else{s=b};go touch(s)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func touch(s []int){if len(s)>0{s[0]++}}
func both(a,b []int){touch(a);touch(b)}
func choose(flag bool){
 a:=[]int{1,2,3}
 b:=[]int{4}
 var s []int
 `+tc.body+`
}
func main(){choose(true)}`)
			rejectProfiles(t, dir)
		})
	}
	t.Run("exported write", func(t *testing.T) {
		dir := setup(t)
		write(t, dir, "leaf/leaf.go", sliceSelector)
		write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){a:=[]int{1,2,3};println(leaf.Select(a,a,true))}`)
		rejectProfiles(t, dir)
	})
}

func TestJoinedSliceDefault(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "slices"
func Reverse[T ~int](a,b []T, flag bool) int {
 s:=a
 if flag{s=b}
 slices.Reverse(s)
 return len(s)
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(n int) int {
 a:=[]int{1,2,3}
 b:=[]int{4}
 c:=[]int{6,7}
 var s []int
 s=a
 for i:=range n {
  if i==0 {s=b;continue}
  s=c
 }
 if len(s)>1{s[1]++}
 return a[1]*100+b[0]*10+c[1]
}
func main(){
 a:=[]int{1,2,3}
 b:=[]int{4,5}
 if leaf.Reverse(a,b,true)!=2||b[0]!=5||a[0]!=1{return}
 if leaf.Reverse(a,b,false)!=3||a[0]!=3||b[0]!=5{return}
 if leaf.Reverse(a,nil,true)!=0{return}
 if run(0)==347&&run(1)==247&&run(2)==248 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// A direct method call through a selected view must be checked against
// every possible backing array. The receiver is argument zero.
func TestJoinedMethod(t *testing.T) {
	const source = `package main
type codec int
func (k codec) put(b []byte) { if len(b)>0 {b[0]=byte(k)} }
func (k codec) pair(b,c []byte) {if len(b)>0&&len(c)>0{b[0]=byte(k);c[0]++}}
func run(flag bool)int{
 left:=make([]byte,1)
 right:=make([]byte,1)
 var dst []byte
 if flag{dst=left}else{dst=right}
 `
	for _, tc := range []struct{ name, body string }{
		{"write", "codec(42).put(dst)"},
		{"aliases first", "codec(42).pair(dst,left)"},
		{"aliases second", "codec(42).pair(dst,right)"},
		{"defer", "defer codec(42).put(dst)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", source+tc.body+`
 return int(left[0])+int(right[0])
}
func main(){if run(true)==42&&run(false)==42{println("ok")}}`)
			if tc.name == "write" {
				checkProfiles(t, dir, "ok\n")
			} else {
				rejectProfiles(t, dir)
			}
		})
	}
}

// A selector declared in a loop has no prior binding on its next
// execution. Both owners can be local to the same iteration.
func TestIterationLoans(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"same scope", `sum:=0
		for i:=range 12{a:=cell(i);b:=cell(-i);q:=a;if i%2==0{q=b};add(q,1);sum+=*q}
		println(sum)`},
		{"nested scope", `sum:=0
		for i:=range 12{a,b:=cell(i),cell(i+1);if i%3!=0{q:=a;if i%2==0{q=b};sum+=*q}}
		println(sum)`},
		{"different scopes", `a:=cell(1)
		for i:=range 12{b:=cell(i);for j:=range 3{q:=a;if i%3==j{q=b};add(q,1)};*a+=*b}
		println(*a)`},
		{"local slices", `sum:=0
		for i:=range 12{a:=[]int{i,i+1};b:=[]int{i+2};s:=a;if i%2==0{s=b};for _,x:=range s{sum+=x}}
		println(sum)`},
		{"local slots", `sum:=0
		for i:=range 12{a,b:=i,i+1;q:=&a;if i%2==0{q=&b};*q++;sum+=a+2*b}
		println(sum)`},
		{"conditional", `a:=cell(10);b:=cell(20)
		for i:=range 12{if i>1{q:=a;if i%2==0{q=b};add(q,i)}}
		println(*a,*b)`},
		{"switch", `a:=cell(10);b:=cell(20)
		for i:=range 12{switch i%3{case 0,1:var q *int;if i>4{q=b}else{q=a};*q++}}
		println(*a,*b)`},
		{"local", `a,b:=1,2
		for i:=range 12{q:=&a;if i%2==0{q=&b};*q++}
		println(a,b)`},
		{"elements", `a:=[]int{10,20}
		for i:=range 12{q:=&a[0];if i%2==0{q=&a[1]};*q++}
		println(a[0],a[1])`},
		{"length", `a:=[]int{10,20};b:=[]int{30}
		for i:=range 12{s:=a;if i%2==0{s=b};if len(s)>1{s[1]++}else if len(s)>0{s[0]++}}
		println(a[1],b[0])`},
		{"empty", `a:=[]int{10,20};b:=[]int{}
		for i:=range 12{var s []int;if i%2==0{s=b}else{s=a};if len(s)==0{continue};if len(s)>0{s[0]++}}
		println(a[0])`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", loanHelpers+"func main(){"+tc.body+"}")
			for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
				compareAppendOutput(t, dir, flags...)
			}
		})
	}
}

func TestIterationLoanReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"short owner", `p:=a;if i!=0{c:=cell(i);p=c};*p++`},
		{"short slot", `p:=a;if i!=0{c:=i;p=&c};*p++`},
		{"short slice", `s:=x;if i!=0{c:=[]int{i};s=c};if len(s)>0{s[0]++}`},
		{"short element", `p:=a;if i!=0{c:=[]int{i};p=&c[0]};*p++`},
		{"carry to next iteration", `p:=a;for j:=range 3{c:=cell(j);if i==j{p=c};*p++}`},
		{"missing", `var p *int;if i==0{p=a}else if i==1{p=b};*p++`},
		{"aliased", `p:=a;if i==1{p=b};add(b,2);*p++`},
		{"nested", `p:=a;if i==1{p=b};if i>0{q:=b;if i==2{q=a};*q++};*p++`},
		{"old length", `s:=x;if i>0{s=y};if len(s)>1{s=y;s[1]=0}`},
		{"old capacity", `s:=x;if i>0{s=y};if cap(s)>1{s=y;s[1]=0}`},
		{"captured", `p:=a;if i==1{p=b};defer add(p,i)`},
		{"escape", `p:=a;if i==1{p=b};go add(p,i)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", loanHelpers+`func main(){
				a:=cell(1);b:=cell(2);x:=[]int{1,2};y:=[]int{}
				for i:=range 4{`+tc.body+`}
				println(*a,*b,len(x),len(y))
			}`)
			rejectJoined(t, dir, tc.body, "ownership:")
		})
	}
}
