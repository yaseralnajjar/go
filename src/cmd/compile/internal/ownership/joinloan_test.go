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

// The call returns a copied string and can mutate the selected window.
// The header still supplies a bounds fact, even for an empty window.
func TestJoinedWindowResult(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/label.go", `package leaf
func Label(b []byte) string {
	if len(b)==0{return "empty"}
	b[0]++
	return "ok"
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func choose(flag bool) {
	a:=[]byte{1,2}
	b:=[]byte{3,4}
	s:=a
	if flag{s=b}
	println(leaf.Label(s[:0]),leaf.Label(s[1:2]),s[1])
}
func main(){choose(true);choose(false)}`)
	checkProfiles(t, dir, "empty ok 5\nempty ok 3\n")
}

func TestJoinedSliceReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"old length", "s=a;n:=len(s);if flag{s=b};if n>2{s[2]=9}"},
		{"old capacity", "s=a;if cap(s)>2{s=b;s[2]=9}"},
		{"range header", "s=a;for i:=range s{s=b;s[i]=1}"},
		{"unguarded empty", "if flag{s=a}else if len(b)>1{s=b};s[0]++"},
		{"later_header", "if flag{s=a}else{s=b};if len(s)>2{s=b;s[2]=1}"},
		{"loop_header", "for i:=range 2{if i==0{s=a}else{s=b};if len(s)>2{touch(s);s=b;s[2]=9}}"},
		{"growth", "if flag{s=a}else{s=b};a=append(a,9);touch(s)"},
		{"range_growth", "if flag{s=a}else{s=b};for _,v:=range s{b=append(b,v)}"},
		{"alias", "t:=a;if flag{s=a}else{s=b};touch(t);touch(s)"},
		{"overlap", "if flag{s=a}else{s=b};touch(a);touch(s)"},
		{"same_statement", "if flag{s=a}else{s=b};both(a,s)"},
		{"overlapping projections", "if flag{s=a}else{s=b};both(a[:1],s[:1])"},
		{"deferred projection", "if flag{s=a}else{s=b};defer touch(s[:])"},
		{"worker projection", "if flag{s=a}else{s=b};go touch(s[:])"},
		{"window result overlap", "if flag{s=a}else{s=b};touch(a);println(label(s[:1]))"},
		{"window result rebound", "s=a;if len(s)>2{println(label(s[:0]));s=b;s[2]=1}"},
		{"lost capacity", "if flag{s=a}else{s=b};touch(s[:3])"},
		{"address", "p:=&a[0];if flag{s=a}else{s=b};*p=32;touch(s)"},
		{"nested conflict", "if flag{s=a}else{s=b};t:=s;touch(a);touch(t)"},
		{"nested sibling", "if flag{s=a}else{s=b};t:=s;u:=s;touch(t);touch(u)"},
		{"nested growth", "if flag{s=a}else{s=b};t:=s;u:=t;a=append(a,4);touch(u)"},
		{"nested escape", "if flag{s=a}else{s=b};t:=s;defer touch(t)"},
		{"nested stale", "if flag{s=a}else{s=b};t:=s;if len(t)>1{s=b;touch(t)}"},
		{"deferred", "if flag{s=a}else{s=b};defer touch(s)"},
		{"capture", "if flag{s=a}else{s=b};f:=func(){touch(s)};f()"},
		{"worker", "if flag{s=a}else{s=b};go touch(s)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func touch(s []int){if len(s)>0{s[0]++}}
func both(a,b []int){touch(a);touch(b)}
func label(s []int)string{touch(s);return "ok"}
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

// A completed call can modify the elements but cannot change the
// caller's header. The next binding need not have the same length.
func TestRebindAfterCall(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"branch", `s=a;touch(s);if flip{s=b};touch(s);return a[0]*10+b[0]`},
		{"loop", `for i:=range 2{if i==0||!flip{s=a}else{s=b};touch(s)};return a[0]*10+b[0]`},
		{"import", `s=a;leaf.Touch(s);if flip{s=b};leaf.Touch(s);return a[0]*10+b[0]`},
		{"result", `s=a;if leaf.Bump(s)!=2{return 0};if flip{s=b};if leaf.Bump(s)==0{return 0};return a[0]*10+b[0]`},
		{"backedge", `s=a;for i:=range 2{touch(s);if flip&&i==0{s=b;continue};s=a};return a[0]*10+b[0]`},
		{"clear", `s=a;clear(s);touch(s);touch(s);if flip{s=b};touch(s);return a[0]*10+b[0]`},
		{"end", `s=a;touch(s);a[1]=7;if flip{s=b}else{s=a};touch(s);return a[0]*10+b[0]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
func Touch(s []int){if len(s)>0{s[0]++}}
func Bump(s []int)int{if len(s)==0{return 0};s[0]++;return s[0]}`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func touch(s []int){leaf.Touch(s)}
func test(flip bool)int{
 a:=[]int{1,2,3}
 b:=[]int{4}
 var s []int
 `+tc.body+`
}
func main(){if test(true)==25&&test(false)==34{println("ok")}}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

// A fresh binding kills the old bounds. A completed traversal doesn't
// keep the previous header live on the next iteration.
func TestSliceGenerations(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Accumulate[T ~int](a,b []T) T {
	var s []T
	var sum T
	for i:=range 6 {
		if i&1==0{s=a}else{s=b}
		if len(s)>0{s[0]++}
		for _,v:=range s{sum+=v}
	}
	return sum
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func change(a,b []int, flag bool) int {
	s:=a
	n:=len(s)
	if n>0 && len(s)>0{s[0]++}
	if flag{s=b}
	if len(s)>1{s[1]++}
	return n+len(s)
}
func main(){
	a:=[]int{2,3}
	b:=[]int{5}
	s:=a
	t:=s[:1]
	u:=t
	u[0]++
	s=b
	s[0]++
	println(leaf.Accumulate(a,b),a[0],b[0])
	println(leaf.Accumulate(nil,b),b[0])
	println(change(a,b,true),change(a,b,false),a[0],a[1])
}`)
	for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
		compareAppendOutput(t, dir, flags...)
	}
}

// The shortest possible source for the whole function has one element.
// The accesses at index two require the actual reaching definitions.
func TestJoinedProjectionBounds(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func update(s []int){if len(s)>0{s[0]++}}
func run(flag bool) int {
	a:=[]int{1,2,3}
	b:=[]int{4}
	s:=a
	s[2]++
	for i:=range 4{
		if i&1==0{s=b}else{s=a}
		s[0]++
		if flag{s=a}else{s=a}
		update(s[2:3:3])
		s[2]++
	}
	s=b
	return a[2]+s[0]
}
func main(){println(run(true),run(false))}`)
	checkProfiles(t, dir, "18 18\n")
}

func TestRebindRetainsConflict(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"read after write", "s=a;touch(s);a[0]++;if flag{s=b};touch(s)"},
		{"append", "s=a;touch(s);a=append(a,4);if flag{s=b};touch(s)"},
		{"length before call", "s=a;if len(s)>2{touch(s);s=b;s[2]++}"},
		{"saved length", "s=a;n:=len(s);touch(s);s=b;if n>2{s[2]++}"},
		{"ambiguous source", "s=a;s[2]++;if flag{s=b};s[2]++"},
		{"ambiguous window", "s=a;touch(s[:3]);if flag{s=b};touch(s[:3])"},
		{"mixed backedge", "s=a;for range 2{s[2]++;s=b}"},
		{"branch join", "s=a;if len(s)>2{if flag{s=b};s[2]++}"},
		{"surviving guard", "s=a;if len(s)<3{return}else{s=b};s[2]++"},
		{"switch break", "s=a;if len(s)>2{switch{case flag:s=b;break};s[2]++}"},
		{"loop backedge", "s=a;if len(s)>2{for range 2{s[2]++;s=b}}"},
		{"loop exit", "s=a;if len(s)>2{for range 2{s=b;break};s[2]++}"},
		{"old window", "s=a;if len(s)>2{s=b;touch(s[:3:3])}"},
		{"old suffix", "s=a;if len(s)>2{s=b;touch(s[2:])}"},
		{"live descendant", "s=a;t:=s;u:=t;if flag{s=b};touch(u)"},
		{"live window", "s=a;t:=s[:1];s=b;touch(t)"},
		{"copied backedge", "s=a;t:=s;for range 2{touch(t);s=b}"},
		{"range before call", "s=a;for i:=range s{touch(s);s=b;s[i]++}"},
		{"hidden range use", "s=a;for _,v:=range s{touch(s);s=b;a=append(a,v)}"},
		{"later use after clear", "s=a;if len(s)>2{clear(s);s=b;s[2]++}"},
		{"exclusive", "s=a;touch(s);if flag{s=b};both(a,s)"},
		{"deferred", "s=a;defer touch(s);s=b;touch(s)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func touch(s []int){if len(s)>0{s[0]++}}
func both(a,b []int){touch(a);touch(b)}
func test(flag bool){
 a:=[]int{1,2,3}
 b:=[]int{4}
 var s []int
 `+tc.body+`
}
func main(){test(true)}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestSuccessiveLoans(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"slice", "p:=a;if flag{p=b};touch(p);q:=a;if !flag{q=b};touch(q)"},
		{"slots", "p:=&x;if flag{p=&y};*p++;q:=&x;if !flag{q=&y};*q++"},
		{"alternating", "var p []int;var q []int;for range 3{if flag{p=a}else{p=b};touch(p);if flag{q=b}else{q=a};touch(q)}"},
		{"branch", "p:=&x;if flag{p=&y};if len(a)>0{add(p,2);q:=&x;if !flag{q=&y};add(q,1)}else{add(p,3)}"},
		{"disjoint arms", "p:=a;if flag{p=b};q:=a;if !flag{q=b};touch(q);if x>0{p=b}else{p=a};touch(p)"},
		{"grow", "p:=a;if flag{p=b};touch(p);a=append(a,9);q:=b;if flag{q=a};touch(q)"},
		{"fields", "d:=new(pair);p:=&d.x;if flag{p=&d.y};*p++;q:=&d.y;if flag{q=&d.x};*q++;x=d.x;y=d.y"},
		{"elements", "p:=&a[0];if flag{p=&a[1]};*p++;q:=&a[1];if flag{q=&a[0]};*q++"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", sequenceProgram(tc.body))
			for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
				compareAppendOutput(t, dir, flags...)
			}
		})
	}
}

func sequenceProgram(body string) string {
	return loanHelpers + `
type pair struct{x,y int}
func touch(s []int){if len(s)>0{s[0]++}}
func test(flag bool){
 x:=1;y:=2
 a:=[]int{3,4};b:=[]int{5}
 ` + body + `
 println(x,y,a[0],a[1],b[0])
}
func main(){test(true);test(false)}`
}

func TestSuccessiveLoanOverlap(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"slice", "p:=a;if flag{p=b};q:=b;if !flag{q=a};touch(p);touch(q)"},
		{"slots", "p:=&x;if flag{p=&y};q:=&y;if !flag{q=&x};*p++;*q++"},
		{"branch", "p:=a;if flag{p=b};if x>0{q:=a;if flag{q=b};touch(q)};touch(p)"},
		{"backedge", "p:=a;if flag{p=b};for range 3{touch(p);q:=a;if flag{q=b};touch(q)}"},
		{"range", "p:=a;if flag{p=b};for _,v:=range p{q:=b;if flag{q=a};touch(q);x+=v}"},
		{"old borrow", "q:=a;p:=a;if flag{p=b};touch(q);touch(p)"},
		{"capture", "p:=&x;if flag{p=&y};q:=&y;if !flag{q=&x};f:=func(){*p++};f();*q++"},
		{"stale after append", "p:=a;if flag{p=b};q:=b;if flag{q=a};a=append(a,7);touch(q);touch(p)"},
		{"hidden", "z:=a[:];p:=a;if flag{p=b};touch(p);q:=a;if flag{q=b};touch(z);touch(q)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", sequenceProgram(tc.body))
			rejectProfiles(t, dir)
		})
	}
}

func TestFrameSelections(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"copies", "p:=a;if flag{p=b};q:=p;r:=q;touch(r);touch(q);touch(p)"},
		{"short", "p:=a;if flag{p=b};touch(p);q:=a;if !flag{q=b};touch(q)"},
		{"local", "for i:=range 2{p:=a;if i==0{p=b};touch(p)}"},
		{"rebind", "p:=a;touch(p);if flag{p=b};touch(p)"},
		{"empty", "var p []int;if flag{p=b}else{p=a};clear(p);p=b;touch(p)"},
		{"early exit", "p:=a;if flag{p=b};touch(p);if flag{return b[0]}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", frameSelection(tc.body))
			for _, flags := range [][]string{nil, {"-gcflags=all=-l"}, {"-gcflags=all=-N -l"}} {
				compareAppendOutput(t, dir, flags...)
			}
		})
	}
}

func frameSelection(body string) string {
	return `package main
//go:noinline
func touch(p []int){if len(p)>0{p[0]++}}
func run(flag bool)int{
 a:=make([]int,8193)
 b:=make([]int,10241)
 a[0]=3;b[0]=5
 ` + body + `
 return a[0]*10+b[0]
}
func main(){println(run(true),run(false))}`
}

func TestFrameSelectionReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"alias", "p:=a;if flag{p=b};q:=a;if !flag{q=b};touch(p);touch(q)"},
		{"growth", "p:=a;if flag{p=b};a=append(a,7);touch(p)"},
		{"old capacity", "p:=b;if len(p)>10000{touch(p);p=a;p[10000]=1}"},
		{"short root", "p:=a;if flag{c:=make([]int,10001);p=c};touch(p)"},
		{"carry", "p:=a;for range 2{c:=make([]int,10001);p=c;touch(p)};touch(p)"},
		{"element", "q:=&a[0];p:=a;if flag{p=b};*q++;touch(p)"},
		{"saved range", "p:=a;if flag{p=b};for i:=range p{p=a;p[i]=0}"},
		{"capture", "p:=a;if flag{p=b};defer touch(p)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", frameSelection(tc.body))
			rejectProfiles(t, dir)
		})
	}
}

func TestJoinedCopies(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"chain", "p:=a;if flag{p=b};q:=p;r:=q;add(r,2);*q++;*p++"},
		{"loop", "p:=a;for i:=range 4{if i&1==0{p=b}else{p=a};q:=p;r:=q;*r++}"},
		{"branch", "p:=a;if flag{p=b};q:=p;if flag{r:=q;*r++}else{s:=q;add(s,2)};*p++"},
		{"disjoint", "var p *int;if flag{p=b;*a++}else{p=a;*b++};q:=p;r:=q;*r++"},
		{"sibling", "p:=a;if flag{p=b};q:=p;*q++;r:=p;*r++"},
		{"root reuse", "p:=a;if flag{p=b};q:=p;*q++;a=cell(4);p=b;add(p,1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", loanHelpers+"func run(flag bool)int{a:=cell(1);b:=cell(2);"+tc.body+";return *a*100+*b}\nfunc main(){println(run(true),run(false))}")
			compareAppendOutput(t, dir)
			compareAppendOutput(t, dir, "-gcflags=all=-N -l")
		})
	}
}

func TestJoinedCopyReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"replace", "a=cell(3);*r++"},
		{"write", "add(b,2);add(r,3)"},
		{"rebind", "p=b;*r++"},
		{"parent", "*q++;*r++"},
		{"backedge", "for range 2{*r++;*a++}"},
		{"sibling", "s:=p;*s++;*r++"},
		{"defer", "defer add(r,3)"},
		{"capture", "f:=func(){*r++};f()"},
		{"simultaneous", "*r+=*a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", loanHelpers+"func run(flag bool)int{a:=cell(1);b:=cell(2);p:=a;if flag{p=b};q:=p;r:=q;"+tc.body+";return *a+*b}\nfunc main(){println(run(true))}")
			rejectProfiles(t, dir)
		})
	}
}

func TestJoinedCopyEffects(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Add(a,b *int,flag bool){
 p:=a;if flag{p=b};q:=p;r:=q;*r++
}
func Fill(a,b []int,flag bool){
 p:=a;if flag{p=b};q:=p;r:=q;if len(r)>0{r[0]++}
}
func Read[T ~int](a,b *T,flag bool)T{
 p:=a;if flag{p=b};q:=p;r:=q;return *r
}`)
	const src = `package main
import "example.org/check/leaf"
func main(){
 x:=new(int);y:=new(int)
 a:=[]int{2};b:=[]int{3}
 leaf.Add(x,y,true);leaf.Fill(a,b,false)
 if leaf.Read(y,y,false)!=1||a[0]!=3||b[0]!=3{return}
 `
	write(t, dir, "main.go", src+`println("pass")}`)
	checkProfiles(t, dir, "pass\n")
	for _, call := range []string{"leaf.Add(x,x,true)", "leaf.Fill(a,a,false)"} {
		write(t, dir, "main.go", src+call+"}")
		rejectJoined(t, dir, call, "overlapping exclusive borrows")
	}
}

// A nil header and a valid zero-length window have different identity
// and capacity. Neither owns its backing store.
func TestJoinedWindow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf

type Buffer struct {
	A, B []byte
	Err error
}
func (b *Buffer) Window(n int) ([]byte, error) {
	if n < 0 {
		return nil, b.Err
	}
	if n == 0 {
		return b.A[1:1:4], nil
	}
	return b.B[:3], nil
}
`)
	write(t, dir, "main.go", `package main
import ("example.org/check/leaf"; "io")

func read(n int) {
	b := leaf.Buffer{A: make([]byte,16), B: make([]byte,8), Err: io.EOF}
	p, err := b.Window(n)
	println(p == nil, len(p), cap(p), err == io.EOF)
	if len(p)>0 { p[0] = 42 }
	println(b.B[0])
}
func main(){read(-1);read(0);read(1)}`)
	checkProfiles(t, dir, "true 0 0 true\n0\nfalse 0 3 false\n0\nfalse 3 8 false\n42\n")
}

func TestJoinedWindowReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"short capacity", "i:=2;if flag{p=a[1:3:i]}else{p=b[:1]};println(len(p))"},
		{"past end", "if flag{p=a[1:3]}else{p=b[:2]};println(len(p))"},
		{"stale length", "p=a[:2];if len(p)>1{p=b[:1];p[1]=1}"},
		{"stale copy", "p=a[1:3];q:=p;p=b[:1];println(len(q))"},
		{"lost origin", "if flag{p=a[1:3]}else{p=b[:1]};clear(a);println(len(p))"},
		{"nil does not restore loan", "if flag{p=a[1:3];clear(a)};println(len(p))"},
		{"invalidated by copy", "p=a[1:3];copy(a[1:],b);println(len(p))"},
		{"window alias", "if flag{p=a[:2]}else{p=b[:1]};q:=a[1:2];clear(q);clear(p)"},
		{"old index", "if flag{p=a[1:3]};if len(p)>0{p=b[:0];p[0]=1}"},
		{"window capture", "p=a[1:3];f:=func(){println(len(p))};p=b[:1];f()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func run(a,b []byte, flag bool) {
	if len(a)<3 || len(b)!=1 {return}
	var p []byte
	`+tc.body+`
}
func main(){a:=make([]byte,3);b:=make([]byte,1);run(a,b,true);run(a,b,false)}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestJoinedEmptyHeader(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func touch(s []int){if len(s)>0{s[0]++}}
func choose(flag bool, b []int){
	a:=[]int{1,2,3}
	var s []int
	if flag{s=a}else if len(b)>0{s=b}
	touch(s)
	println(s==nil,len(s),a[0])
}
func main(){
	b:=[]int{4}
	choose(true,b)
	choose(false,b)
	choose(false,nil)
	println(b[0])
}`)
	checkProfiles(t, dir, "false 3 2\nfalse 1 1\ntrue 0 1\n5\n")
}

// A cursor moves a private header. Neither the caller's bounds nor
// the lifetime of an earlier copy may follow its new position.
func TestJoinedCursor(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func main(){
 a:=make([]byte,50000); b:=make([]byte,40000)
 a[0]=9;b[0]=39
 for i:=range 2 {
  var s []byte
  if i==0{s=a[:1]}else{s=b[:2]}
  q:=s
  for len(q)>0{println(q[0]);q=q[1:]}
  println(len(s))
 }
}
`)
	checkProfiles(t, dir, "9\n1\n39\n0\n2\n")
}

func TestJoinedCursorReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"stale bound", "if len(q)>0{q=q[1:];println(q[0])}"},
		{"unproved displacement", "q=q[1:];println(len(q))"},
		{"stale descendant", "if len(q)>0{child:=q;q=q[1:];clear(child)}"},
		{"rebound parent", "if len(q)>0{q=q[1:];s=b;clear(q)}"},
		{"overwritten origin", "if len(q)>0{q=q[1:];clear(a);clear(q)}"},
		{"captured header", "f:=func(){clear(q)};if len(q)>0{q=q[1:]};f()"},
		{"growth", "q=append(q,3);println(len(q))"},
		{"different storage", "if len(b)>0{q=b[1:]};clear(q)"},
		{"stale offset", "if len(q)>0{n:=len(q);q=q[1:];q=q[n:]}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func visit(a,b []byte,flag bool){
	var s []byte
	if flag{s=a}else{s=b}
	q:=s
	`+tc.body+`
}
func main(){a:=[]byte{1};b:=[]byte{};visit(a,b,true);visit(a,b,false)}`)
			rejectProfiles(t, dir)
		})
	}
}
