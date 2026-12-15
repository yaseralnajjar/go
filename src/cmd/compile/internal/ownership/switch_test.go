// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

const switchProgram = `package main
import "example.org/check/leaf"

func work() int {
	n := 0
	for outer := leaf.NewPage(); n < 4; {
		n++
		switch s := leaf.New(); n {
		case 1:
			t := leaf.Spare()
			if cap(t) == 8193 { continue }
		default:
			return n + len(s) + int(outer[0])
		case 2, 3:
			p := leaf.NewPage()
			p[0] = byte(n)
			if n == 2 { break }
			for range 2 {
				t := leaf.Spare()
				if cap(t) > 0 { break }
			}
			outer[0] = p[0]
		}
	}
	return -1
}

func main() { if work() == 14 { println("pass") } }
`

func TestSwitchScopes(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", mixedLeaf)
	for _, source := range []string{switchProgram, `package main
func step(p *int) int { *p++; return *p }
func cell() *int { return new(int) }
func pick(n int) int {
	p := cell()
	*p = 8
	switch n {
	case 1:
		q := p
		return *q
	case 2:
		break
	}
	return *p
}
func main() {
	x := 1
	for p:=&x; *p<2; *p++ {}
	for m:=make(map[int]int); m[0]<3; m[0]++ { x++; continue }
	for s:=make([]int,1); len(s)<3; { s=append(s,1); x++ }
	switch {
	case x == 7:
		switch step(&x) {
		default: return
		case step(&x), 8, step(&x):
			if x==9 && pick(1)+pick(2)+pick(3)==24 {println("pass")}
		}
	}
}`} {
		write(t, dir, "main.go", source)
		for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
			if msg, err := build(t, dir, flags...); err != nil {
				t.Fatalf("build %v: %v\n%s", flags, err, msg)
			}
			if got, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(got) != "pass\n" {
				t.Fatalf("run %v: %v, %q", flags, err, got)
			}
		}
	}
}

func TestSwitchRejections(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct{ name, body, want string }{
		{"join", "switch n {case 1:q:=p;c:=make(chan *int,1);c<-q};_=*p", "expected a live owner"},
		{"break", "switch n {case 1:q:=p;c:=make(chan *int,1);c<-q;if n>0 {break};return;default:return};_=*p", "expected a live owner"},
		{"fallthrough move", "switch n {case 1:q:=p;c:=make(chan *int,1);c<-q;fallthrough;case 2:_=*p}", "expected a live owner"},
		{"fallthrough chain", "switch n {case 1:q:=p;c:=make(chan *int,1);c<-q;fallthrough;default:fallthrough;case 3:_=*p}", "expected a live owner"},
		{"fallthrough defer", "switch n {case 1:defer inc(p);fallthrough;case 2:q:=p;_=*q}", "borrowed by defer"},
		{"defer", "switch n{case 1:defer inc(p);break};q:=p;_=*q", "borrowed by defer"},
		{"backedge", "for ;n>0;n--{switch n{case 1:q:=p;c:=make(chan *int,1);c<-q;continue}}", "loop backedge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", "package main\nfunc inc(p *int){*p++}\nfunc work(n int){p:=new(int);_=*p;"+tc.body+"}\nfunc main(){work(1)}")
			if msg, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v\n%s", err, msg)
			}
			if msg, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(msg, tc.want) || strings.Contains(msg, "internal compiler error") {
				t.Fatalf("want %q, got %v\n%s", tc.want, err, msg)
			}
		})
	}
}

func TestSwitchFallthrough(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"direct", `switch n{case 1:fallthrough;case 2:return *p};return 0`},
		{"default", `switch n{case 1:*p++;fallthrough;default:*p--;fallthrough;case 2:return *p}`},
		{"empty", `switch n{case 1:fallthrough;case 2:fallthrough;case 3:return *p};return 0`},
		{"skip test", `switch n{case 1:fallthrough;case step(p):return *p};if n==2{return *p-1};return 0`},
		{"break", `switch n{case 1:if *p==42{break};*p++;fallthrough;case 2:break};return *p`},
		{"outer continue", `for i:=range 2{switch n{case 1:fallthrough;case 2:if i==0{continue};return *p}};return 0`},
		{"nested", `switch n{case 1: switch *p{case 42:fallthrough;case 1:break};fallthrough;case 2:return *p};return 0`},
		{"last borrow", `q:=p;switch n{case 1:_=*q;fallthrough;case 2:*p=42};return *p`},
		{"fixed", `switch n{case 1:s:=leaf.New();if len(s)!=7{return 0};fallthrough;case 2:t:=leaf.Spare();if cap(t)==8193{return *p}};return 0`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", mixedLeaf)
			prefix := "package main\n"
			if tc.name == "fixed" {
				prefix += "import \"example.org/check/leaf\"\n"
			}
			write(t, dir, "main.go", prefix+`func step(p *int)int{*p++;return 3}
func test(n int)int{p:=new(42);`+tc.body+`}
func main(){if test(1)==42&&test(2)==42{println("ok")}}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}
