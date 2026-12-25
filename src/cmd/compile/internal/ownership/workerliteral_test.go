// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestWorkerLiterals(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"buffered", `c:=make(chan int,1);go func(){c<-1}();if <-c==1{println("pass")}`},
		{"noncapturing", `c:=make(chan int,1);go func(c chan int){c<-1}(c);if <-c==1{println("pass")}`},
		{"record", `c:=make(chan int);x:=pair{40,2};go func(){c<-x.a+x.b}();if <-c==42{println("pass")}`},
		{"by value", `c:=make(chan int);x:=pair{2,40};go func(v pair){v.a++;c<-v.a+v.b}(x);x.b=1;if <-c==43&&x.a==2{println("pass")}`},
		{"named", `c:=make(chan int);go worker(c,pair{2,40});if <-c==42{println("pass")}`},
		{"array", `c:=make(chan int);x:=[2]int{40,2};go func(){c<-x[0]+x[1]}();if <-c==42{println("pass")}`},
		{"aggregate group", `c:=make(chan int);for i:=range 16{go func(v pair){c<-v.a+v.b}(pair{i,1})};sum:=0;for range 16{x:=<-c;sum+=x};if sum==136{println("pass")}`},
		{"close", `c:=make(chan int);go func(){c<-42;close(c)}();n:=0;for v:=range c{n+=v};if n==42{println("pass")}`},
		{"published", `c:=make(chan int);x:=2;x+=40;go func(){c<-x}();go func(){c<-x}();a:=<-c;b:=<-c;if a==42&&b==42{println("pass")}`},
		{"two captures", `c:=make(chan int);x:=40;y:=2;go func(){c<-x}();go func(){c<-y}();a:=<-c;b:=<-c;if a+b==42{println("pass")}`},
		{"channel", "c:=make(chan int);go func(){c<-42}();if <-c==42{println(\"pass\")}"},
		{"explicit", "c:=make(chan int);go func(c chan<- int,x int){c<-x}(c,42);if <-c==42{println(\"pass\")}"},
		{"snapshot", "c:=make(chan int);x:=40;go func(y int){c<-x+y}(2);if <-c==42{println(\"pass\")}"},
		{"range", "c:=make(chan int);for i:=range 8{go func(){c<-i}()};sum:=0;for range 8{x:=<-c;sum+=x};if sum==28{println(\"pass\")}"},
		{"multi", "c:=make(chan int);d:=make(chan int);x:=40;go func(){y:=<-c;d<-x+y}();c<-2;if <-d==42{println(\"pass\")}"},
		{"fresh argument", `c:=make(chan int);go func(p *int){c<-*p}(new(int));if <-c==0{println("pass")}`},
		{"moved capture", `c:=make(chan int);x:=new(int);go func(){c<-*x}();if <-c==0{println("pass")}`},
		{"modified capture", `c:=make(chan *int);x:=new(41);go func(){*x++;c<-x}();y:=<-c;if *y==42{println("pass")}`},
		{"arguments and capture", `c:=make(chan int);x:=new(21);go func(n int){c<-*x+n}(*x);if <-c==42{println("pass")}`},
		{"pair of captures", `c:=make(chan int);x:=new(13);y:=new(29);go func(){c<-*x+*y}();if <-c==42{println("pass")}`},
		{"owner", "c:=make(chan *int);x:=42;go func(){p:=new(int);*p=x;c<-p}();q:=<-c;if *q==42{println(\"pass\")}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\ntype pair struct{a,b int}\nfunc worker(c chan int,v pair){c<-v.a+v.b}\nfunc main(){"+tc.body+"}")
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestWorkerLiteralReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"before and after", "x:=1;x++;go func(){c<-x}();x++"},
		{"concurrent write", "x:=1;x++;go func(){c<-x}();go func(){x++;c<-x}()"},
		{"write in launch loop", "x:=1;for range 2{x++;go func(){c<-x}()}"},
		{"read after mutation", "x:=2;go func(){c<-x}();x=3"},
		{"mutating worker", "x:=2;go func(){x++;c<-x}()"},
		{"address", "x:=2;p:=&x;go func(){c<-x}();*p=3"},
		{"worker address", "x:=2;go func(){inc(&x);c<-x}()"},
		{"other closure", "x:=2;go func(){c<-x}();func(){x++}()"},
		{"other worker", "x:=2;go func(){c<-x}();go func(){x=1;c<-x}()"},
		{"pointer reused", "x:=new(int);go func(){c<-*x}();println(*x)"},
		{"pointer rebound", "x:=new(int);go func(){c<-*x}();x=new(int)"},
		{"pointer rebound in worker", "x:=new(int);go func(){x=new(int);c<-*x}()"},
		{"pointer shared", "x:=new(int);go func(){c<-*x}();go func(){c<-*x}()"},
		{"pointer deferred", "x:=new(int);defer inc(x);go func(){c<-*x}()"},
		{"pointer captured twice", "x:=new(int);go func(y *int){c<-*x+*y}(x)"},
		{"borrowed pointer", "x:=2;p:=&x;go func(){c<-*p}()"},
		{"pointer field", "x:=struct{p *int}{new(int)};go func(){c<-*x.p}()"},
		{"slice reused", "x:=make([]int,1);go func(){c<-x[0]}();println(x[0])"},
		{"slice rebound", "x:=make([]int,1);go func(){c<-x[0]}();x=make([]int,2)"},
		{"slice shared", "x:=make([]int,1);go func(){c<-x[0]}();go func(){c<-x[0]}()"},
		{"record write", "x:=pair{1,2};go func(){c<-x.a}();x.b=3"},
		{"record address", "x:=pair{1,2};go func(){c<-x.a}();inc(&x.a)"},
		{"array write", "x:=[2]int{1,2};go func(){c<-x[0]}();x[0]++"},
		{"array alias", "x:=[2]int{1,2};p:=x[:];go func(){c<-x[0]}();p[0]++"},
		{"large array", "x:=[129]byte{};go func(){c<-int(x[1])}()"},
		{"range mutation", "for i:=range 2{go func(){i++;c<-i}()}"},
		{"channel alias", "d:=c;go func(){d<-1}();close(c)"},
		{"late channel", "go func(){c<-1}();c=make(chan int)"},
		{"stack argument", "x:=41;go func(p *int){c<-*p}(&x)"},
		{"nested", "x:=3;go func(){c<-func()int{return x}()}()"},
		{"function value", "f:=func(){c<-2};go f()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\ntype pair struct{a,b int}\nfunc inc(p *int){*p++}\nfunc main(){c:=make(chan int);"+tc.body+";_=len(c)}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}
