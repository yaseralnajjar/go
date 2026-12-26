// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strings"
	"testing"
)

func TestChildLaunch(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func child(c chan int,i int){c<-i}
func parent(c chan int,i int){go child(c,i);c<-i}
func main(){
 c:=make(chan int,7)
 for i:=range 97{go parent(c,i)}
 sum:=0
 for range 194{sum+=<-c}
 if sum==97*96{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestChildCapture(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"after_send", `
func child(c chan int){c<-2}
func parent(c chan int){c<-1;go child(c)}
func main(){
 c:=make(chan int)
 go parent(c)
 x:=<-c
 y:=<-c
 if x==1&&y==2{println("ok")}
}`},
		{"multiple_handles", `
func child(c,d chan int,n int){v:=<-c;d<-n+v}
func parent(c,d chan int,n int){go child(c,d,n);c<-n}
func main(){
 c:=make(chan int)
 d:=make(chan int)
 go parent(c,d,17)
 x:=<-d
 go parent(c,d,23)
 y:=<-d
 if x==34&&y==46{println("ok")}
}`},
		{"capture_order", `
func next(x *int)int{*x++;return *x}
func leaf(a int,c chan<- int,b int,d chan<- int,z int){c<-a*100+b*10+z;d<-b}
func middle(a int,c chan<- int,b int,d chan<- int,z int){go leaf(a,c,b,d,z)}
func parent(a int,c chan<- int,b int,d chan<- int,z int){go middle(a,c,b,d,z)}
func main(){
 x:=0
 c:=make(chan int)
 d:=make(chan int)
 go parent(next(&x),c,next(&x),d,next(&x))
 if x!=3{return}
 x=99
 a:=<-c
 b:=<-d
 if a==123&&b==2&&x==99{println("ok")}
}`},
		{"pointer", `
func child(c chan *int){p:=new(int);*p=42;c<-p}
func parent(c chan *int){go child(c)}
func main(){
 c:=make(chan *int,1)
 go parent(c)
 p:=<-c
 if *p==42{println("ok")}
}`},
		{"interleave", `
func child(c chan int,n int){c<-n}
func parent(c chan int,n int){go child(c,n)}
func other(c chan int,n int){c<-n}
func main(){
 n:=119
 c:=make(chan int)
 for i:=range n{go parent(c,i)}
 total:=<-c
 go other(c,100)
 for range n{v:=<-c;total+=v}
 if total==100+n*(n-1)/2{println("ok")}
}

`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.body)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestChildLaunchReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"substitute channel", "d:=make(chan int);go child(d,n)"},
		{"changed channel", "c=make(chan int);go child(c,n)"},
		{"sibling_cycle", "go child(c,n);go parent(c,n)"},
		{"indirect", "f:=child;fp:=&f;go (*fp)(c,n)"},
		{"recursive", "go parent(c,n)"},
		{"stream close", "for range n{go child(c,n)};close(c)"},
		{"reassigned key", "for i:=range 2{i=0;if i==0{go child(c,n)}}"},
		{"reused key", "var i int;for i=range 2{go child(c,i)}"},
		{"stream cycle", "if n>0{for range n{go parent(c,n)}}"},
		{"loop cycle", "for range 2{go parent(c,n)}"},
		{"nested overflow", "for range 65536{for range 65536{go child(c,n)}}"},
		{"descendant overflow", "for range 1073741823{go other(c,n)}"},
		{"conditional cycle", "if n>0{go child(c,n)}else{go parent(c,n)}"},
		{"conditional close", "if n>0{go child(c,n)};close(c)"},
		{"sync_call", "other(c,n)"},
		{"close", "go child(c,n);close(c)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func child(c chan int,n int){c<-n}
func other(c chan int,n int){go child(c,n)}
func parent(c chan int,n int){`+tc.body+`}
func main(){c:=make(chan int);go parent(c,9);x:=<-c;if x==9{println("ok")}}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestChildChain(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func leaf(c chan int,n int){c<-n}
func step(c chan int,n int){go leaf(c,n);c<-n+100}
func parent(c chan int,n int){go step(c,n);c<-n+200}
func root(c chan int,n int){go parent(c,n);c<-n+300}
func main(){
 c:=make(chan int,3)
 for i:=range 70{go root(c,i)}
 go step(c,90)
 go parent(c,91)
 var seen [400]bool
 for range 285{
  n:=<-c
  if n<0||n>=400||seen[n]{return}
  seen[n]=true
 }
 for i:=range seen{
  if seen[i]!=(i%100<70 || i%100==90&&i<200 || i%100==91&&i<300){return}
 }
 println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestChildCycle(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func first(c chan int){go second(c)}
func second(c chan int){go third(c)}
func third(c chan int){go second(c)}
func main(){c:=make(chan int);go first(c)}`)
	rejectProfiles(t, dir)
}

func TestChildSiblings(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"snapshot", `
func next(x *int)int{*x++;return *x}
func left(a int,c chan int,b int){c<-100*a+b}
func right(a int,c chan int,b int){c<-100*b+a}
func parent(a int,c chan int,b int){go left(a,c,b);go right(a,c,b);go left(a,c,b)}
func main(){
    c:=make(chan int)
    i:=0
    go parent(next(&i),c,next(&i))
    if i!=2{return}
    i=9
    total:=0
    for range 3{x:=<-c;total+=x}
    if total==405{println("ok")}
}
`},
		{"narrow", `
func first(c chan int,n int){c<-n}
func second(c chan int,n int){c<-n+100}
func parent(c chan int,n int){go first(c,n);go second(c,n)}
func main(){
    c:=make(chan int)
    for i:=range uint8(37){go parent(c,int(i))}
    total:=0
    for range 74{v:=<-c;total+=v}
    if total==37*136{println("ok")}
}
`},
		{"interleaved", `
func first(c chan int,n int){c<-n}
func second(c chan int,n int){c<-n+100}
func parent(c chan int,n int){go first(c,n);go second(c,n);go second(c,n)}
func main(){
    c:=make(chan int)
    for i:=range 37{go parent(c,i)}
    total:=<-c
    go first(c,9)
    go parent(c,7)
    for range 114{v:=<-c;total+=v}
    if total==37*(3*18+200)+9+221{println("ok")}
}
`},
		{"channels_only", `
func leaf(c chan int){c<-14}
func parent(c chan int){go leaf(c);go leaf(c);go leaf(c)}
func main(){
    c:=make(chan int)
    go parent(c)
    total:=0
    for range 3{v:=<-c;total+=v}
    if total==42{println("ok")}
}
`},
		{"twins", `
func leaf(c chan int,n int){c<-n}
func parent(c chan int,n int){go leaf(c,n);go leaf(c,n)}
func main(){c:=make(chan int);go parent(c,21);a:=<-c;b:=<-c;if a+b==42{println("ok")}}
`},
		{"diamond", `
func leaf(c chan int,n int){c<-n}
func left(c chan int,n int){go leaf(c,n);c<-n+1}
func right(c chan int,n int){c<-n+2;go leaf(c,n)}
func parent(c chan int,n int){go left(c,n);go right(c,n);go leaf(c,n)}
func main(){
 c:=make(chan int,7)
 for i:=range 97{go parent(c,i)}
 total:=0
 for range 5*97{total+=<-c}
 if total==97*(5*48+3){println("ok")}
}
`},
		{"order", `
func first(a,b chan int,n int){a<-n}
func second(a,b chan int,n int){b<-n+1}
func parent(a,b chan int,n int){go first(a,b,n);a<-n+10;if n==0{return};go second(a,b,n)}
func main(){
 a:=make(chan int,4)
 b:=make(chan int)
 go parent(a,b,0)
 go parent(a,b,7)
 total:=0
 for range 4{total+=<-a}
 x:=<-b
 if x==8 && total==34{println("ok")}
}
`},
		{"owners", `
func leaf(c chan *int,n int){p:=new(n);c<-p}
func parent(c chan *int,n int){go leaf(c,n);go leaf(c,n)}
func main(){
 c:=make(chan *int,4)
 for i:=range 80{go parent(c,i)}
 total:=0
 for range 160{p:=<-c;total+=*p}
 if total==80*79{println("ok")}
}
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.body)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

// At depth 29 the tree has 2^30-1 workers. Two trees fit exactly,
// but a third root or another level cannot be represented. Every
// root returns immediately so these are also safe to execute.
func TestChildBudget(t *testing.T) {
	for _, tc := range []struct {
		depth, roots int
		valid        bool
	}{{29, 2, true}, {29, 3, false}, {30, 1, false}} {
		t.Run(fmt.Sprintf("depth%d_roots%d", tc.depth, tc.roots), func(t *testing.T) {
			var src strings.Builder
			fmt.Fprintln(&src, "package main")
			fmt.Fprintln(&src, "func f0(c chan int,n int){c<-n}")
			for i := 1; i <= tc.depth; i++ {
				fmt.Fprintf(&src, "func f%d(c chan int,n int){if n==0{return};go f%d(c,n);go f%d(c,n)}\n", i, i-1, i-1)
			}
			fmt.Fprintln(&src, "func main(){c:=make(chan int)")
			for range tc.roots {
				fmt.Fprintf(&src, "go f%d(c,0)\n", tc.depth)
			}
			fmt.Fprintln(&src, `println("ok")}`)
			dir := setup(t)
			write(t, dir, "main.go", src.String())
			if tc.valid {
				checkProfiles(t, dir, "ok\n")
			} else {
				rejectProfiles(t, dir)
			}
		})
	}
}

// Skipping a launch site leaves a gap in the source ordinals. Exercise
// both sides, an early return, a fallthrough, and a common final launch.
// Check the set of deliveries independently of their schedule.
func TestConditionalChildren(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func even(c chan int,n int){c<-n}
func odd(c chan int,n int){c<-128+n}
func extra(c chan int,n int){c<-256+n}
func last(c chan int,n int){c<-384+n}
func branch(c chan int,n int){
    if n&1==0{
        go even(c,n)
    }else if n&3==1{
        go odd(c,n)
    }else{
        go odd(c,n)
        return
    }
    switch n&3{
    case 0:
        go extra(c,n)
        fallthrough
    case 1:
        go last(c,n)
    default:
        go extra(c,n)
        go last(c,n)
    }
}
func root(c chan int,n int){
    if n<64{go branch(c,n)}else{go branch(c,n)}
}
func main(){
    c:=make(chan int,5)
    for i:=range 128{go root(c,i)}
    var got [512]bool
    for range 288 {
        n:=<-c
        if n<0||n>=512||got[n]{return}
        got[n]=true
    }
    for i:=range 128{
        if got[i]!=(i&1==0)||got[128+i]!=(i&1==1)||got[256+i]!=(i&1==0)||got[384+i]!=(i&3!=3){return}
    }
    println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestChildAfterBranch(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func reply(c chan int,n int){c<-n}
func parent(c chan int,n int){
    if n>1 {
        if n>2{go reply(c,n)}
        go reply(c,n)
    }
    go reply(c,n)
}
func main(){
    c:=make(chan int)
    for i:=range 4{go parent(c,i)}
    n:=0
    for range 7{v:=<-c;n+=v}
    if n==14{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestChildRanges(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		count, sum int
	}{
		{"counted", "for i:=0;i<5;i++{go child(c,i)}", 5, 10},
		{"counted nested", "for i:=0;i<3;i++{for j:=0;j<4;j++{go child(c,10*i+j)}}", 12, 138},
		{"counted continue", "for i:=0;i<8;i++{if i%2==0{continue};go child(c,i)}", 4, 16},
		{"index free", "for range 2{go child(c,n)}", 2, 18},
		{"branch", "if n>0{for range 2{go child(c,n)}}", 2, 18},
		{"key", "for i:=range 5{go child(c,i)}", 5, 10},
		{"snapshot", "for i:=range 64{go child(c,n+i)}", 64, 2592},
		{"typed", "for i:=range uint8(7){go child(c,n+int(i))}", 7, 84},
		{"gaps", "for i:=range 8{if i==0{go child(c,n)};if i%2==0{continue};go child(c,i)}", 5, 25},
		{"break", "for i:=range 9{if i>2{break};go child(c,i)};go child(c,n)", 4, 12},
		{"nested", "for i:=range 3{go child(c,i);for j:=range 4{go child(c,10*i+j)};go child(c,n)};go child(c,n)", 19, 177},
		{"array", "var a [4]int;for i,v:=range a{go child(c,i+v)}", 4, 6},
		{"slice", "a:=[]int{2,3,5,7};for _,v:=range a{go child(c,v)}", 4, 17},
		{"clamp", "for i:=range min(n,4){go child(c,i)}", 4, 6},
		{"narrow", "for i:=range uint8(n){go child(c,int(i))}", 9, 36},
		{"mask", "for i:=range n&7{go child(c,i)};go child(c,n)", 2, 9},
		{"dependent", "for i:=range 6{for j:=range min(i,3){go child(c,j)}}", 12, 10},
		{"negative", "for i:=range min(n-10,8){go child(c,i)};go child(c,n)", 1, 9},
		{"chain", "for i:=range 4{go relay(c,i)}", 8, 16},
		{"zero", "for range 0{go child(c,n)};go child(c,n)", 1, 9},
		{"switch", "for i:=range 4{switch i{case 0:go child(c,10);fallthrough;case 1:go child(c,i);default:go child(c,2*i)}}", 5, 21},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(`package main
func child(c chan int,n int){c<-n}
func relay(c chan int,n int){for i:=range 2{go child(c,n+i)}}
func parent(c chan int,n int){%s}
func main(){c:=make(chan int,3);go parent(c,9);s:=0;for range %d{s+= <-c};println(s)}`, tc.body, tc.count))
			checkProfiles(t, dir, fmt.Sprintf("%d\n", tc.sum))
		})
	}
}

// Each source interval can run repeatedly, skip its last site and
// terminate early. The launches outside an interval remain ordered.
func TestChildStream(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"input", "for i:=range n{go leaf(c,i)}"},
		{"condition", "i:=0;for i<n{go leaf(c,i);i++}"},
		{"branch", "if n>0{for i:=range n{go leaf(c,i)}}"},
		{"continue", "go leaf(c,0);for i:=range n{if i==0||i==n-1{continue};if i&1==0{go leaf(c,i)}else{go leaf(c,i)}};go leaf(c,n-1)"},
		{"outer", "for i:=range n/4{for j:=range 4{go leaf(c,4*i+j)}}"},
		{"inner", "for i:=range 4{for j:=range n/4{go leaf(c,4*j+i)}}"},
		{"sequential", "for i:=range n/2{go leaf(c,i)};i:=n/2;for {if i==n{break};go leaf(c,i);i++}"},
		{"descendant", "go relay(c,n)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func leaf(c chan int,i int){c<-i}
func relay(c chan int,n int){for i:=range n{go leaf(c,i)}}
func parent(c chan int,n int){`+tc.body+`}
func main(){
 c:=make(chan int)
 go parent(c,260)
 var seen [260]bool
 for range 260 {i:=<-c;if i<0||i>=260||seen[i]{return};seen[i]=true}
 println("ok")
}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

// The number of lexical sites in a streaming subtree cannot justify
// closing a channel that a later invocation might still send on.
func TestStreamSignalsReject(t *testing.T) {
	for _, target := range []string{"stream", "relay"} {
		t.Run(target, func(t *testing.T) {
			dir := setup(t)
			wait := 2
			if target == "relay" {
				wait++
			}
			write(t, dir, "main.go", fmt.Sprintf(`package main
func leaf(out,done chan int){out<-1;done<-1}
func stream(out,done chan int,n int){for range n{go leaf(out,done)};done<-1}
func relay(out,done chan int,n int){go stream(out,done,n);done<-1}
func main(){
 out:=make(chan int,8)
 done:=make(chan int,8)
 go %s(out,done,5)
 for range %d{<-done}
 close(out)
}`, target, wait))
			rejectProfilesWith(t, dir, "cannot prove exclusive close")
		})
	}
}
