// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestLaunchOwners(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"no public channel", `func work(p *int){*p++}
func main(){go work(new(7));println("ok")}`},
		{"separate sites", `
func pass(p *int, plus int, out chan<- *int){
    *p+=plus
    out<-p
}
func main(){
    out:=make(chan *int)
    p:=new(19)
    q:=new(20)
    go pass(p,1,out)
    go pass(q,2,out)
    x:=<-out
    y:=<-out
    if *x+*y==42 {println("ok")}
}`},
		{"read either side", `
func adjust(before int,p *int,after int,out chan<- int){
    *p++
    out<-before+*p+after
}
func main(){
    p:=new(14)
    out:=make(chan int)
    go adjust(*p,p,*p,out)
    if <-out==43{println("ok")}
}`},
		{"projected reads", `
type batch struct{ a [2]int }
func adjust(before int,p *batch,q *int,after int,out chan<- int){
    p.a[1]=0
    *q=0
    out<-before+after
}
func main(){
    p:=new(batch)
    p.a[1]=18
    q:=new(24)
    out:=make(chan int)
    go adjust(*q,p,q,p.a[1],out)
    if <-out==42{println("ok")}
}`},
		{"fresh pair", `
func add(a,b *int,out chan<- int){out<-*a+*b}
func main(){out:=make(chan int);go add(new(42),new(int),out);if <-out==42{println("ok")}}
`},
		{"record literal", `
type point struct{x,y int}
func sum(p *point,out chan<- int){out<-p.x+p.y}
func main(){out:=make(chan int);n:=17;go sum(&point{y:n,x:25},out);if <-out==42{println("ok")}}
`},
		{"factory", `
func cell(n int)*int{return new(n)}
func add(a,b *int,out chan<- int){out<-*a+*b}
func main(){out:=make(chan int);go add(cell(40),cell(2),out);if <-out==42{println("ok")}}
`},
		{"ordered", `
func cell(n int)*int{println(n);return new(n)}
func add(a,b *int,out chan<- int){out<-*a+*b}
func main(){out:=make(chan int);go add(cell(40),cell(2),out);if <-out==42{println("ok")}}
`},
		{"pair", `
type data struct{ n int }
func combine(a *data,out chan<- int,b *data){out<-a.n+b.n}
func main(){
    out:=make(chan int)
    a:=new(data)
    b:=new(data)
    a.n=17
    b.n=25
    go combine(a,out,b)
    if <-out==42{println("ok")}
}`},
		{"literal", `
func main(){
    out:=make(chan int)
    p:=new(41)
    go func(v *int){*v++;out<-*v}(p)
    if <-out==42{println("ok")}
}`},
		{"defer", `
import "runtime"
func report(p *int){if *p==42{println("ok")}}
func adjust(p *int,out chan<- int){
    defer close(out)
    defer report(p)
    *p++
    runtime.Goexit()
    out<-1
}
func main(){
    out:=make(chan int)
    p:=new(41)
    go adjust(p,out)
    if _,ok:=<-out;ok{println("wrong")}
}
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.code)
			want := "ok\n"
			if tc.name == "ordered" {
				want = "40\n2\nok\n"
			}
			checkProfiles(t, dir, want)
		})
	}
}

func TestLaunchField(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"sibling", "r:=pair{new(40),new(1)};go work(r.a,out);*r.b++;n:=<-out;if n+*r.b==42{println(\"ok\")}"},
		{"replace", "r:=pair{a:new(40)};go work(r.a,out);r.a=new(2);n:=<-out;if n+*r.a==42{println(\"ok\")}"},
		{"two", "r:=pair{new(40),new(2)};go work(r.a,out);go work(r.b,out);a:=<-out;b:=<-out;if a+b==42{println(\"ok\")}"},
		{"array", "r:=[2]*int{new(40),new(2)};go work(r[1],out);n:=<-out;if n+*r[0]==42{println(\"ok\")}"},
		{"nested", "r:=new(row);r.values[1]=new(42);go work(r.values[1],out);if <-out==42{println(\"ok\")}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type pair struct{a,b *int}
type row struct{values [2]*int}
func work(p *int,out chan<- int){out<-*p}
func main(){out:=make(chan int);`+tc.body+`}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestLaunchOwnerReject(t *testing.T) {
	const pre = `package main
type slots struct{a,b *int}
func identity(p *int)*int{return p}
func use(p *int){*p++}
func both(p,q *int){*p+=*q}
func get(p *int)int{return *p}
func add(p *int,n int){*p+=n}
func mutate(s []byte){s[0]++}
func combine(s,t []byte){s[0]+=t[0]}
func bump(s []byte,n int){s[0]+=byte(n)}
`
	for _, tc := range []struct{ name, body string }{
		{"read after launch", "p:=new(1);go use(p);println(*p)"},
		{"write after launch", "p:=new(1);go use(p);*p=2"},
		{"second launch", "p:=new(1);go use(p);go use(p)"},
		{"same argument twice", "p:=new(1);go both(p,p)"},
		{"live alias", "p:=new(1);q:=p;go use(q);println(*p)"},
		{"stack address", "x:=1;go use(&x)"},
		{"stack borrow", "x:=1;p:=&x;go use(p)"},
		{"deferred use", "p:=new(1);defer use(p);go use(p)"},
		{"mixed calls", "p:=new(1);use(p);go use(p)"},
		{"unrelated read", "p:=new(1);q:=new(2);go add(p,*q)"},
		{"call observes owner", "p:=new(1);go add(p,get(p))"},
		{"repeated launch", "p:=new(1);for range 2 {go use(p)}"},
		{"indirect", "p:=new(1);f:=use;fp:=&f;go (*fp)(p)"},
		{"borrow return", "x:=1;go use(identity(&x))"},
		{"expression changes binding", "p:=new(2);go both(p,new(func()int{p=new(4);return 3}()))"},
		{"slice spare capacity", "s:=make([]byte,1,2);go bump(s,int(s[1]))"},
		{"slice bad header", "s:=make([]byte,1,2);s=s[:0];go bump(s,int(s[0]))"},
		{"slice other", "s:=make([]byte,1);t:=make([]byte,1);go bump(s,int(t[0]))"},
		{"slice other header", "s:=make([]byte,1);t:=make([]byte,1);go bump(s,cap(t))"},
		{"field duplicate", "r:=slots{new(1),new(2)};go both(r.a,r.a)"},
		{"field after move", "r:=slots{new(1),new(2)};go use(r.a);println(*r.a)"},
		{"field other worker", "r:=slots{new(1),new(2)};go use(r.a);go use(r.a)"},
		{"field deferred", "r:=slots{new(1),new(2)};defer use(r.a);go use(r.a)"},
		{"field alias", "r:=slots{new(1),new(2)};q:=r.a;go use(r.a);println(*q)"},
		{"field absent", "r:=slots{a:new(1)};go use(r.b)"},
		{"array duplicate", "r:=[2]*int{new(1),new(2)};go both(r[0],r[0])"},
		{"array moved", "r:=[2]*int{new(1),new(2)};go use(r[1]);println(*r[1])"},
		{"array side effect", "r:=[2]*int{new(1),new(2)};go use(r[get(r[0])])"},
		{"slice duplicate", "s:=make([]byte,2);go combine(s,s)"},
		{"slice read", "s:=make([]byte,2);go mutate(s);println(s[0])"},
		{"slice write", "s:=make([]byte,2);go mutate(s);s[0]++"},
		{"slice view", "s:=make([]byte,2);b:=s[1:];go mutate(s);println(b[0])"},
		{"slice element", "s:=make([]byte,2);b:=&s[1];go mutate(s);println(*b)"},
		{"slice deferred", "s:=make([]byte,2);defer mutate(s);go mutate(s)"},
		{"slice incompatible layouts", "a:=make([]byte,1,2);b:=make([]byte,2);go mutate(a);go mutate(b)"},
		{"slice loop", "s:=make([]byte,2);for range 2{go mutate(s)}"},
		{"slice stack", "var a [2]byte;go mutate(a[:])"},
		{"slice resliced", "s:=make([]byte,2);s=s[:1];go mutate(s)"},
		{"slice mixed calls", "s:=make([]byte,2);mutate(s);go mutate(s)"},
		{"nil", "var p *int;go use(p)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", pre+"func main(){"+tc.body+"}\n")
			rejectProfiles(t, dir)
		})
	}
}

func TestLaunchSlice(t *testing.T) {
	for _, tc := range []struct{ name, worker, body string }{
		{"named", "func use(x []byte,out chan<- int){x=append(x,1,2,0);out<-int(x[0]+x[1]+x[2])}", "x:=make([]byte,1,3);x[0]=39;go use(x,out)"},
		{"fresh", "func zero(x []byte,out chan<- int){out<-int(x[0])+len(x)+cap(x)+38}", "go zero(make([]byte,1,3),out)"},
		{"captured", "", "x:=make([]byte,1,3);x[0]=39;go func(){x[0]++;out<-int(x[0])+cap(x)-len(x)}()"},
		{"literal", "", "x:=make([]byte,1,3);x[0]=39;go func(s []byte){s[0]++;out<-int(s[0])+cap(s)-len(s)}(x)"},
		{"two", "func pair(x,y []byte,out chan<- int){out<-int(x[0])+len(y)+len(x)}", "x:=make([]byte,1,3);x[0]=39;go pair(x,make([]byte,2),out)"},
		{"mixed", "func both(p *int,x []byte,out chan<- int){out<-*p+int(x[0])}", "x:=make([]byte,1,3);x[0]=39;go both(new(3),x,out)"},
		{"read before and after", "func use(n int,x []byte,b int,k int,out chan<- int){x[0]=0;out<-n+b+k}", "x:=make([]byte,1,3);x[0]=38;go use(len(x),x,int(x[0]),cap(x),out)"},
		{"read two", "func use(n int,x,y []int,m int,out chan<- int){x[0]=0;y[1]=0;out<-m+n}", "x:=make([]int,1);y:=make([]int,2);x[0]=40;y[1]=2;go use(y[1],x,y,x[0],out)"},
		{"forward", "func pass(x []byte,c chan<- []byte){c<-x}", "in:=make(chan []byte,1);x:=make([]byte,1,3);x[0]=39;go pass(x,in);s:=<-in;out<-int(s[0])+cap(s)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
`+tc.worker+`
func main(){
 out:=make(chan int,1)
 `+tc.body+`
 n:=<-out
 if n==42{println("ok")}
}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestReinitializeReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"rhs", "p:=new(7);q:=p;p=new(*p);println(*p+*q)"},
		{"mixed", "p:=new(7);q:=p;p,q=new(2),p;println(*p+*q)"},
		{"read before store", "p:=new(7);q:=p;println(*p);p=new(2);println(*p+*q)"},
		{"bypass", "p:=new(7);q:=p;if *q==7{p=new(2)};println(*p+*q)"},
		{"loop", "p:=new(7);q:=p;for i:=0;i<*q;i++{p=new(2)};println(*p)"},
		{"defer", "p:=new(7);defer use(p);q:=p;p=new(2);println(*p+*q)"},
		{"field rhs", "r:=row{new(7)};q:=r.p;r.p=new(*r.p);println(*r.p+*q)"},
		{"second move", "p:=new(7);q:=p;r:=p;p=new(2);println(*p+*q+*r)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type row struct{p *int}
func use(x *int){println(*x)}
func main(){`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}

// Pairing a seed with its ordinal distinguishes correct per-launch
// capture from a queue that lets two workers exchange arguments.
func TestLaunchSeed(t *testing.T) {
	for _, tc := range []struct{ name, worker, body string }{
		{"record", "type job struct{n,delta int};func work(p *job,out chan<- int){p.n+=p.delta;out<-p.n}", "for i:=range 129{go work(&job{i,1},out)}"},
		{"array", "func work(p *[2]int,out chan<- int){p[0]+=p[1];out<-p[0]}", "for i:=range 129{go work(&[2]int{i,1},out)}"},
		{"empty record", "type job struct{n int};func work(p *job,i int,out chan<- int){p.n+=i+1;out<-p.n}", "for i:=range 129{go work(new(job),i,out)}"},
		{"large", "type page [2048]int;func work(a *page,out chan<- int,p *int,b *page){a[0]=*p;b[0]++;out<-a[0]+b[0]}", "for i:=range 129{go work(new(page),out,new(i),new(page))}"},
		{"repeated", "func work(p *int,id int,out chan<- int){if *p!=id{out<-0;return};*p++;out<-*p}", "for i:=range 129{go work(new(i),i,out)}"},
		{"literal", "", "for i:=range 129{go func(p *int){if *p!=i{out<-0;return};*p++;out<-*p}(new(i))}"},
		{"two owners", "func work(a,b *int,out chan<- int){*a++;*b+=*a;out<-*b}", "for i:=range 129{go work(new(i),new(int),out)}"},
		{"multiple sites", "func work(p *int,out chan<- int){out<-*p}", "go work(new(129),out);for i:=range 128{go work(new(i+1),out)}"},
		{"named integer", "type count int;func work(p *count,out chan<- int){out<-int(*p)+1}", "for i:=range count(129){go work(new(i),out)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
`+tc.worker+`
func main(){
 out:=make(chan int,3)
 `+tc.body+`
 var seen [129]bool
 for range 129{
    v:=<-out
    if v<1||v>len(seen)||seen[v-1]{return}
    seen[v-1]=true
 }
 println("ok")
}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}
