// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

func TestSharedTrySelect(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func next(p *int) int { *p++; return *p }
func idle(c chan int) {}
func main() {
	c := make(chan int, 1)
	go idle(c)
	n, total := 0, 0
	for range 100 {
		select {case c <- next(&n): default: return}
		select {default: break; case c <- next(&n): return}
		select {case v := <-c: total += v; default: return}
		select {case <-c: return; default:}
	}
	c <- 2
	select {case v := <-c: if total == 10000 && v == 2 && n == 200 { println("pass") }; default:}
}`)
	compareOutputs(t, dir, "pass\n")
}

func TestSharedTrySelectWorker(t *testing.T) {
	// In the cooperative runtime main always parks before its worker
	// runs. Check that a rendezvous with a queued peer is ready even
	// though len(c) is zero.
	for _, tc := range []struct{ name, worker, main string }{
		{"sender", "select {case c<-7: default: println(\"wrong\")}", "n:=<-c; if n==7 {println(\"pass\")}"},
		{"receiver", "select {case n:=<-c: if n==7 {println(\"pass\")}; default: println(\"wrong\")}", "c<-7"},
		{"unready", "c<-7", "select{case c<-9: println(\"wrong\");default:};n:=<-c;if n==7 {println(\"pass\")}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc w(c chan int){"+tc.worker+"}\nfunc main(){c:=make(chan int);go w(c);"+tc.main+"}")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v\n%s", flags, err, out)
				}
				if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "pass\n" {
					t.Fatalf("run %v: %v %q", flags, err, out)
				}
			}
		})
	}
}

func TestSharedTrySelectReject(t *testing.T) {
	for _, tc := range []struct{ name, kind, code, want string }{
		{"pointer", "*int", "p:=new(int);select{case c<-p:default:}", "unsupported statement SELECT"},
		{"moved", "int", "p:=new(int);select{case c<-0:q:=p;d:=make(chan *int,1);d<-q;default:};_=*p", "expected a live owner"},
		{"private", "int", "q:=make(chan int,1);select{case q<-0:default:}", "direct send on the shared channel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc w(c chan "+tc.kind+"){}\nfunc main(){c:=make(chan "+tc.kind+");go w(c);"+tc.code+"}")
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want %q: %v\n%s", tc.want, err, out)
			}
		})
	}
}

func TestSharedTrySelectBranches(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func idle(c chan int) {}
func main() {
	c:=make(chan int,1)
	go idle(c)
	total:=0
	for i:=range 6 {
		c<-i
		switch {
		case i<5:
			select {
			case v:=<-c:
				switch v {
				case 1: continue
				case 2: break
				}
				total+=v
				break
			default: return
			}
			total+=10
		default: <-c
		}
		total++
	}
	if total==54 {println("pass")}
}`)
	compareOutputs(t, dir, "pass\n")
}

// Neither a nonblocking select nor a send followed by a receive from the
// same buffer establishes progress for a cooperative scheduler.
func TestWorkerProgress(t *testing.T) {
	for _, tc := range []struct{ name, code, want string }{
		{"poll", `func w(c chan int){c<-1}
func main(){c:=make(chan int);go w(c);for {select{case <-c:return;default:}}}`, "main reaches potentially unbounded function"},
		{"cycle", `func w(c chan int){c<-1;for{c<-2;<-c}}
func main(){c:=make(chan int,1);go w(c);<-c}`, "worker reaches potentially unbounded function"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.code)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, tc.want) {
					t.Fatalf("want %q: %v\n%s", tc.want, err, out)
				}
			}
		})
	}
}

// The end condition looks constant, but each default arm reverses the
// increment. Treat every three-clause for as potentially unbounded even
// if the update is hidden in a closure or a call.
func TestWorkerPollingLoop(t *testing.T) {
	for _, update := range []string{"i--", "dec(&i)", "func(){i--}()"} {
		t.Run(update, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func w(c chan int){c<-1}
func dec(p *int){*p--}
func main(){
	c:=make(chan int)
	go w(c)
	for i:=0;i<1;i++ {
		select {case <-c: return; default: `+update+` }
	}
}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "main reaches potentially unbounded function") {
					t.Fatalf("%v: expected unbounded main: %v\n%s", flags, err, out)
				}
			}
		})
	}
}

func TestMultiSelect(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func next(p *int) int { *p++;return *p }
func idle(a,b chan int){}
func main(){
    a:=make(chan int,1)
    b:=make(chan int,1)
    go idle(a,b)
    a<-91
    x:=0
    select{
        case a<-next(&x):return
        default:return
        case b<-next(&x):
        case a<-next(&x):return
    }
    if x!=3||len(a)!=1||len(b)!=1{return}
    select{
        case a<-next(&x):return
        case b<-next(&x):return
        default:
    }
    if x!=5{return}
    for range 2 {
        select{
            case v:=<-a:
                if v!=91{return}
                continue
            default:return
            case v,ok:=<-b:
                if !ok||v!=2{return}
                break
        }
    }
    if len(a)+len(b)!=0{return}
    select{
        case <-a:return
        case <-b:return
        default:
    }
    println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestMultiSelectDuplicate(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func idle(c chan int){}
func main(){
    c:=make(chan int,1)
    go idle(c)
    for range 300 {
        chosen:=0
        select{
            case c<-1:chosen=1
            case c<-2:chosen=2
            case c<-3:chosen=3
            default:return
        }
        if len(c)!=1{return}
        select {
            case v:=<-c:if v!=chosen{return}
            case v,ok:=<-c:if v!=chosen||!ok{return}
            case c<-0:return
            default:return
        }
        if len(c)!=0{return}
    }
    println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestMultiSelectWorker(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func w(a,b,out chan int){
    a<-5
    b<-6
    select{
        case x:=<-a:out<-x
        case y:=<-b:out<-y
        default:out<-0
    }
    <-out
}
func main(){
    a:=make(chan int,1)
    b:=make(chan int,1)
    out:=make(chan int)
    go w(a,b,out)
    n:=<-out
    if n==5&&len(a)==0&&len(b)==1 || n==6&&len(a)==1&&len(b)==0{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestMultiSelectWidth(t *testing.T) {
	dir := setup(t)
	for _, width := range []int{64, 65} {
		var src strings.Builder
		src.WriteString(`package main
func idle(a,b chan int){}
func main(){
    a:=make(chan int,1)
    b:=make(chan int,1)
    go idle(a,b)
    b<-42
    select{
    default:return
`)
		for i := 1; i < width; i++ {
			fmt.Fprintf(&src, "case <-a:println(\"wrong %d\")\n", i)
		}
		src.WriteString(`case x:=<-b:if x==42{println("pass")}
    }
}`)
		write(t, dir, "main.go", src.String())
		if width == 64 {
			checkProfiles(t, dir, "pass\n")
		} else if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "up to 64") {
			t.Fatalf("expected select limit: %v %s", err, out)
		}
	}
}

func TestBlockingMultiSelect(t *testing.T) {
	for _, tc := range []struct{ name, channels, worker, main string }{
		{"receive", "a,b chan int", "b<-17", `select{case <-a:return;case v,ok:=<-b:if ok&&v==17{println("pass")}}`},
		{"send", "a,b chan int", `v:=<-b;if v==17{a<-9}`, `select{case a<-0:return;case b<-17:x:=<-a;if x==9{println("pass")}}`},
		{"peer", "a,b chan int", `select{case a<-7:case b<-8:}`, `select{case x:=<-a:if x==7{println("pass")};case x:=<-b:if x==8{println("pass")}}`},
		{"mixed", "a,b chan int", `select{case x:=<-a:if x==7{b<-1};case b<-8:}`, `select{case a<-7:if <-b==1{println("pass")};case x:=<-b:if x==8{println("pass")}}`},
		{"close", "a,b chan int", `close(b)`, `select{case <-a:return;case x,ok:=<-b:if !ok&&x==0{println("pass")}}`},
		{"duplicate", "a,b chan int", `x:=<-b;a<-x`, `x:=0;select{case b<-1:x=1;case b<-2:x=2};if <-a==x{println("pass")}`},
		{"both directions", "a,b chan int", `b<-9`, `select{case b<-7:return;case x:=<-b:if x==9{println("pass")}}`},
		{"single", "a,b chan int", `select{case a<-3:}`, `select{case x:=<-a:if x==3{println("pass")}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc w("+tc.channels+"){"+tc.worker+"}\nfunc main(){a:=make(chan int);b:=make(chan int);go w(a,b);"+tc.main+"}")
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestSelectBufferedFIFO(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func w(a,b,done chan int) {
    first:=<-a
    second:=<-a
    done<-first*10+second
}
func main(){
    a:=make(chan int,1)
    b:=make(chan int,1)
    done:=make(chan int)
    go w(a,b,done)
    a<-1
    b<-2
    select {
        case a<-3:
        case b<-4:return
    }
    result:=<-done
    left:=<-b
    if result==13&&left==2{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestSelectGenerations(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func w(a,b chan int) {
    for i:=range 4096 {
        select{
            case a<-i:
            case b<-i:
        }
    }
}
func main(){
    a:=make(chan int)
    b:=make(chan int)
    go w(a,b)
    for i:=range 4096 {
        select {
            case x:=<-a:if x!=i{return}
            case x,ok:=<-b:if !ok||x!=i{return}
        }
    }
    println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestSelectGroup(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func w(a,b chan int,i int) {
    select {
        case a<-i:
        case b<-i:
    }
}
func main(){
    a:=make(chan int)
    b:=make(chan int)
    for i:=range 64{go w(a,b,i)}
    var seen uint64
    for range 64 {
        select {
            case x:=<-a:seen|=uint64(1)<<uint(x)
            case y:=<-b:seen|=uint64(1)<<uint(y)
        }
    }
    if seen==^uint64(0){println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestSelectBool(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type flag bool
func w(a,b chan flag){
    v:=<-b
    a<-v
}
func main(){
    a:=make(chan flag)
    b:=make(chan flag)
    go w(a,b)
    select{
    case a<-false:return
    case b<-true:
        v,ok:=<-a
        if bool(v)&&ok {println("pass")}
    }
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestSelectNoDefaultReject(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"moved after join", `p:=new(int)
            select{
            case <-a:q:=make(chan *int,1);x:=p;q<-x
            case <-b:
            }
            _=*p`, "expected a live owner"},
		{"moved send value", `p:=new(int);q:=make(chan *int,1);q<-p
            select{case a<-1:case b<-*p:}`, "expected a live owner"},
		{"borrowed destination", `p:=new(int)
            select{case *p=<-a:case <-b:}`, "named destination"},
		{"untracked channel", `c:=make(chan int,1)
            select{case <-a:case c<-2:}`, "direct send on the shared channel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func w(a,b chan int){}
func main(){a:=make(chan int);b:=make(chan int);go w(a,b);
`+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}

func TestSelectDefaultOnly(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func size(s string) int {
    select {
    default:
        x:=s+s
        return len(x)
    }
}
func main(){
    n:=0
    for range 3{
        select{
        default:
            n++
            break
        }
    }
    if n==3&&size("hi")==4{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}
